// Package activity is what Lyn Studio keeps itself so that its Activity pages have something to show: the last mails,
// and the last run of each scheduled task. In files in the cache folder (.lyn-cache/studio), because mail is mostly
// sent by `lyn queue:work` and tasks run in `lyn schedule:work`, which are other processes than the dev server.
//
// Mails hold sign-in and reset links and people's addresses, so nothing is kept unless all of this is so:
//
//   - it isn't production;
//   - on.json says so, for this machine and a time that isn't over. The dev server writes it when it starts, and each
//     request that Studio answers makes it last 24 hours from then. A process without LYN_ENV can't tell where it is,
//     and a folder copied to a server would go on collecting mail there;
//   - the process serves Studio or is one of the `lyn` commands, not a test run.
//
// Keeping never changes what the app does: every failure here is silent, and no lock is waited for longer than half a second.
package activity

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/lynjsx/lyn-go/internal/mask"
	"github.com/lynjsx/lyn-go/lyn"
)

const (
	keepFor      = 24 * time.Hour
	maxMails     = 50
	maxMailBytes = 8 << 20
	maxBody      = 256 << 10
	maxText      = 1000
	maxItems     = 100
	maxMark      = 64 << 10 // of the file of one run
)

// Store is the folder `studio` in a project's cache folder.
type Store struct{ dir string }

// New is the store in cacheDir. Nothing is made until something is kept.
func New(cacheDir string) *Store { return &Store{dir: filepath.Join(cacheDir, "studio")} }

var (
	keepMu  sync.RWMutex
	keepDir *Store

	// Variables for tests.
	hostname = os.Hostname
	now      = time.Now
	testRun  = func() bool { return flag.Lookup("test.v") != nil }

	// The folder this process started in: that of the project for the `lyn` commands.
	startDir, _ = os.Getwd()
)

// KeepIn makes this process keep mails and runs in cacheDir, as long as Keeping finds that it may.
func KeepIn(cacheDir string) {
	keepMu.Lock()
	defer keepMu.Unlock()
	keepDir = New(cacheDir)
}

// ForTest makes a test run keep in cacheDir, and returns what ends that.
func ForTest(cacheDir string) (end func()) {
	keepMu.Lock()
	defer keepMu.Unlock()
	dir, run := keepDir, testRun
	keepDir, testRun = New(cacheDir), func() bool { return false }
	return func() {
		keepMu.Lock()
		defer keepMu.Unlock()
		keepDir, testRun = dir, run
	}
}

// Keeping is the store of this process, or nil when it keeps nothing (which includes: any more).
func Keeping() *Store {
	keepMu.RLock()
	s, inTest := keepDir, testRun()
	keepMu.RUnlock()
	if inTest || lyn.IsProduction() {
		return nil
	}
	if s == nil {
		if !lyn.InConsole() {
			return nil
		}
		s = New(CacheDir(startDir))
	}
	on, ok := s.on()
	if !ok {
		return nil
	}
	if on.Until <= now().Unix() {
		s.ClearMails() // nobody looks at them any more
		return nil
	}
	if host, err := hostname(); err != nil || host != on.Machine || !private(s.dir) {
		return nil
	}
	return s
}

// CacheDir is the cache folder of the project in root: lyn.json's "cache", default .lyn-cache.
func CacheDir(root string) string {
	cfg, _ := lyn.ReadProjectConfig(filepath.Join(root, "lyn.json"))
	dir := cfg.Cache
	if dir == "" {
		dir = ".lyn-cache"
	}
	if filepath.IsAbs(dir) {
		return dir
	}
	return filepath.Join(root, dir)
}

type onFile struct {
	Machine string `json:"machine"`
	Until   int64  `json:"until"`
}

func (s *Store) on() (onFile, bool) {
	var on onFile
	return on, readJSON(filepath.Join(s.dir, "on.json"), &on) && on.Until > 0
}

// Renew says that Studio is in use here, for the next 24 hours.
func (s *Store) Renew() {
	keepMu.RLock()
	inTest := testRun()
	keepMu.RUnlock()
	host, err := hostname()
	if err != nil || inTest || lyn.IsProduction() {
		return
	}
	until := now().Add(keepFor).Unix()
	if on, ok := s.on(); ok && on.Machine == host && max(on.Until-until, until-on.Until) < 60 {
		return // (a page of Studio makes several requests)
	}
	if s.folder("") != "" {
		write(filepath.Join(s.dir, "on.json"), onFile{Machine: host, Until: until})
	}
}

// ----------------------------------------------------------------------------------------------------------- mails

// Header is one header of a mail.
type Header struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// Attachment is what is kept of an attachment: never its content.
type Attachment struct {
	Name  string  `json:"name"`
	Type  *string `json:"type"`
	Bytes *int    `json:"bytes"`
}

// Mail is a message the app's mailer handed to its transport, as Studio's API answers it (docs/studio-api.md).
type Mail struct {
	ID          string       `json:"id"`
	SentAt      int64        `json:"sentAt"`
	From        *string      `json:"from"`
	ReplyTo     *string      `json:"replyTo"`
	To          []string     `json:"to"`
	CC          []string     `json:"cc"`
	BCC         []string     `json:"bcc"`
	Recipients  int          `json:"recipients"`
	Subject     string       `json:"subject"`
	Transport   string       `json:"transport"`
	Status      string       `json:"status"` // sent, logged or failed
	Error       *string      `json:"error"`
	Text        *string      `json:"text"`
	HTML        *string      `json:"html"`
	Cut         bool         `json:"cut"`
	Headers     []Header     `json:"headers"`
	Attachments []Attachment `json:"attachments"`
}

func orNil(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// short is at most 1,000 characters of a text of any size, made valid UTF-8.
func short(s string) string {
	s, _ = mask.Start(s, 4*maxText) // (4 bytes at most for each)
	return mask.Cut(s, maxText)
}

func shortAll(list []string) []string {
	out := make([]string, 0, min(len(list), maxItems))
	for _, s := range list[:min(len(list), maxItems)] {
		out = append(out, short(s))
	}
	return out
}

func shortPtr(s *string) *string {
	if s == nil {
		return nil
	}
	return orNil(short(*s))
}

// AddMail keeps a mail that was handed over at at. It cuts and masks what it is given.
func (s *Store) AddMail(m Mail, at time.Time) {
	dir := s.folder("mail")
	if dir == "" {
		return
	}
	body := func(p *string) *string {
		if p == nil {
			return nil
		}
		text, cut := mask.Start(*p, maxBody)
		m.Cut = m.Cut || cut
		return orNil(text)
	}
	m.ID = ""
	m.SentAt = at.Unix()
	m.Recipients = len(m.To) + len(m.CC) + len(m.BCC)
	m.From, m.ReplyTo, m.Subject, m.Transport = shortPtr(m.From), shortPtr(m.ReplyTo), short(m.Subject), short(m.Transport)
	m.To, m.CC, m.BCC = shortAll(m.To), shortAll(m.CC), shortAll(m.BCC)
	m.Text, m.HTML = body(m.Text), body(m.HTML)
	if m.Error != nil {
		text := mask.Message(*m.Error)
		if text == "" {
			text = "The mail wasn't sent"
		}
		m.Error = &text
	}
	headers := []Header{}
	for _, h := range m.Headers[:min(len(m.Headers), maxItems)] {
		headers = append(headers, Header{Name: short(h.Name), Value: short(h.Value)})
	}
	attachments := []Attachment{}
	for _, a := range m.Attachments[:min(len(m.Attachments), maxItems)] {
		attachments = append(attachments, Attachment{Name: short(a.Name), Type: shortPtr(a.Type), Bytes: a.Bytes})
	}
	m.Headers, m.Attachments = headers, attachments
	write(filepath.Join(dir, stamp(at)+".json"), m)
	s.PruneMails()
}

// Mails lists the kept mails, newest first, after those that are too old are gone.
func (s *Store) Mails() []Mail {
	out := []Mail{}
	for _, file := range s.PruneMails() {
		var m Mail
		if !readJSON(file, &m) || m.SentAt == 0 || m.To == nil || m.CC == nil || m.BCC == nil || m.Headers == nil ||
			m.Attachments == nil || !slices.Contains([]string{"sent", "logged", "failed"}, m.Status) {
			continue // not one that this version wrote
		}
		m.ID = strings.TrimSuffix(filepath.Base(file), ".json")
		out = append(out, m)
	}
	return out
}

// ClearMails empties the list.
func (s *Store) ClearMails() {
	for _, end := range []string{".json", ".tmp"} {
		for _, file := range files(filepath.Join(s.dir, "mail"), end) {
			_ = os.Remove(file)
		}
	}
}

// PruneMails deletes the mails that are too old or too many, and lists the files that stay, newest first.
func (s *Store) PruneMails() []string {
	dir := filepath.Join(s.dir, "mail")
	for _, file := range files(dir, ".tmp") {
		if fi, err := os.Stat(file); err == nil && fi.ModTime().Before(now().Add(-time.Minute)) {
			_ = os.Remove(file) // of a process that died while it wrote
		}
	}
	var keep []string
	size := int64(0)
	oldest := fmt.Sprintf("%016d-", now().Add(-keepFor).UnixMicro())
	all := files(dir, ".json")
	slices.Reverse(all)
	for _, file := range all {
		if fi, err := os.Stat(file); err == nil {
			size += fi.Size()
		}
		if len(keep) >= maxMails || size > maxMailBytes || filepath.Base(file) < oldest {
			_ = os.Remove(file)
		} else {
			keep = append(keep, file)
		}
	}
	return keep
}

// ----------------------------------------------------------------------------------------------------------- files

// folder is a folder of the store that only this user can open, made if needed; "" when there can't be one.
func (s *Store) folder(name string) string {
	dir := s.dir
	for _, d := range []string{s.dir, filepath.Join(s.dir, name)} {
		if _, err := os.Lstat(d); err != nil {
			_ = os.MkdirAll(filepath.Dir(d), 0o755)
			_ = os.Mkdir(d, 0o700)
		}
		if fi, err := os.Lstat(d); err == nil && fi.IsDir() && fi.Mode().Perm()&0o077 != 0 {
			_ = os.Chmod(d, 0o700)
		}
		if !private(d) {
			return ""
		}
		dir = d
	}
	return dir
}

// stamp is a name that sorts by time: 16 digits of microseconds, and something that no other has.
func stamp(at time.Time) string {
	return fmt.Sprintf("%016d-%s", at.UnixMicro(), random(4))
}

func random(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

var stamped = regexp.MustCompile(`^[0-9]{16}-`)

// files lists the files of a folder with this ending, oldest first. The cache folder can be one of the app's: a .json that
// doesn't begin with a time is somebody else's.
func files(dir, end string) []string {
	entries, _ := os.ReadDir(dir)
	var out []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), end) && (end != ".json" || stamped.MatchString(e.Name())) {
			out = append(out, filepath.Join(dir, e.Name()))
		}
	}
	return out
}

func readJSON(file string, v any) bool {
	if fi, err := os.Lstat(file); err != nil || !fi.Mode().IsRegular() {
		return false // (a pipe or a link that somebody put there isn't read)
	}
	b, err := os.ReadFile(file)
	return err == nil && json.Unmarshal(b, v) == nil
}

// write puts v in file under another name first, so that nobody reads half of it; only this user can read it from its
// first byte. It reports whether that worked.
func write(file string, v any) bool {
	b, err := json.Marshal(v)
	if err != nil {
		return false
	}
	next := filepath.Join(filepath.Dir(file), random(6)+".tmp")
	f, err := os.OpenFile(next, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return false
	}
	_, err = f.Write(b)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(next, file)
	}
	if err != nil {
		_ = os.Remove(next)
	}
	return err == nil
}
