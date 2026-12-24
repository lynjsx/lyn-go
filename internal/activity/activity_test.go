package activity

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
)

// in makes this test program keep in a folder of its own, at a time the test sets.
func in(t *testing.T) (dir string, s *Store, clock *time.Time) {
	t.Helper()
	dir = t.TempDir()
	t.Cleanup(ForTest(dir))
	at := time.Now()
	now = func() time.Time { return at }
	t.Cleanup(func() { now = time.Now })
	return dir, New(dir), &at
}

func add(s *Store, subject string, at time.Time) {
	s.AddMail(Mail{To: []string{"ann@x.example"}, Subject: subject, Transport: "log", Status: "logged"}, at)
}

func subjects(s *Store) []string {
	out := []string{}
	for _, m := range s.Mails() {
		out = append(out, m.Subject)
	}
	return out
}

func write0(t *testing.T, file, text string) {
	t.Helper()
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func modes(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("no such modes, or a user they don't hold for")
	}
}

func TestWhenItKeeps(t *testing.T) {
	if Keeping() != nil {
		t.Fatal("a test run keeps mail")
	}
	inTest := New(t.TempDir())
	inTest.Renew()
	if _, on := inTest.on(); on {
		t.Error("a test run switches it on")
	}
	dir, s, _ := in(t)
	if Keeping() != nil || len(s.Mails()) != 0 || len(s.Runs()) != 0 {
		t.Error("nobody has looked at Studio")
	}
	s.ClearMails()
	if made, _ := os.ReadDir(dir); len(made) != 0 {
		t.Errorf("asking made %v", made)
	}
	s.Renew()
	if Keeping() == nil {
		t.Error("it doesn't keep")
	}
	t.Setenv("LYN_ENV", "production")
	if Keeping() != nil {
		t.Error("it keeps in production")
	}
	_ = os.Remove(filepath.Join(s.dir, "on.json"))
	s.Renew()
	if _, on := s.on(); on {
		t.Error("it is switched on in production")
	}
	t.Setenv("LYN_ENV", "")
	hostname = func() (string, error) { return "", errors.New("no name") }
	t.Cleanup(func() { hostname = os.Hostname })
	s.Renew()
	if _, on := s.on(); on {
		t.Error("on a machine without a name")
	}
}

// A process that Studio doesn't run in keeps when it is one of the `lyn` commands, in the folder it was started in.
func TestKeepingInACommand(t *testing.T) {
	dir, _, _ := in(t)
	keepMu.Lock()
	keepDir = nil
	keepMu.Unlock()
	oldArgs, oldDir := os.Args, startDir
	t.Cleanup(func() { os.Args, startDir = oldArgs, oldDir })
	startDir = dir
	New(CacheDir(dir)).Renew()
	if Keeping() != nil {
		t.Error("a web server without Studio keeps mail")
	}
	lyn.RegisterConsoleCommand("activity:test", nil)
	os.Args = []string{oldArgs[0], "activity:test"}
	if !lyn.InConsole() {
		t.Skip("this isn't how commands start")
	}
	if s := Keeping(); s == nil || s.dir != filepath.Join(dir, ".lyn-cache", "studio") {
		t.Errorf("a command keeps in %v", s)
	}
}

func TestCacheDir(t *testing.T) {
	dir := t.TempDir()
	if got := CacheDir(dir); got != filepath.Join(dir, ".lyn-cache") {
		t.Error(got)
	}
	write0(t, filepath.Join(dir, "lyn.json"), `{"cache":"var/cache"}`)
	if got := CacheDir(dir); got != filepath.Join(dir, "var", "cache") {
		t.Error(got)
	}
	elsewhere := filepath.ToSlash(t.TempDir())
	write0(t, filepath.Join(dir, "lyn.json"), `{"cache":"`+elsewhere+`"}`)
	if got := CacheDir(dir); filepath.ToSlash(got) != elsewhere {
		t.Error(got)
	}
}

func TestWhenTheTimeIsOver(t *testing.T) {
	_, s, clock := in(t)
	s.Renew()
	start, _ := s.on()
	if start.Until != clock.Add(24*time.Hour).Unix() {
		t.Errorf("until %d", start.Until)
	}
	// A page of Studio makes several requests: the file is written once a minute at most
	*clock = clock.Add(59 * time.Second)
	if s.Renew(); func() int64 { on, _ := s.on(); return on.Until }() != start.Until {
		t.Error("written again within a minute")
	}
	*clock = clock.Add(2 * time.Second)
	if s.Renew(); func() int64 { on, _ := s.on(); return on.Until }() != start.Until+61 {
		t.Error("not written again after a minute")
	}
	// Set far in the future (a clock that was wrong): the next request puts it right
	host, _ := os.Hostname()
	write0(t, filepath.Join(s.dir, "on.json"), fmt.Sprintf(`{"machine":%q,"until":%d}`, host, start.Until+9e6))
	if s.Renew(); func() int64 { on, _ := s.on(); return on.Until }() != start.Until+61 {
		t.Error("a time far in the future stays")
	}
	add(s, "old", clock.Add(-24*time.Hour-time.Second))
	add(s, "yesterday", clock.Add(-24*time.Hour+time.Minute))
	add(s, "tomorrow", clock.Add(time.Minute))
	if got := subjects(s); !slices.Equal(got, []string{"tomorrow", "yesterday"}) {
		t.Errorf("mails %v", got)
	}
	*clock = clock.Add(24 * time.Hour)
	if Keeping() != nil {
		t.Error("it keeps when nobody looks any more")
	}
	if left := files(filepath.Join(s.dir, "mail"), ""); len(left) != 0 {
		t.Errorf("the mails stay: %v", left)
	}
}

// The project's folder, cache included, copied to a server that has no LYN_ENV: nothing may be collected there.
func TestOnAnotherMachine(t *testing.T) {
	_, s, clock := in(t)
	s.Renew()
	add(s, "Hello", *clock)
	host, _ := os.Hostname()
	later := clock.Unix() + 1000
	for _, on := range []string{
		fmt.Sprintf(`{"machine":"another.example","until":%d}`, later), fmt.Sprintf(`{"until":%d}`, later), fmt.Sprintf(`{"machine":5,"until":%d}`, later),
		"", "x", "[]", "{}", "null", fmt.Sprintf(`{"machine":%q}`, host), fmt.Sprintf(`{"machine":%q,"until":"%d"}`, host, later),
	} {
		write0(t, filepath.Join(s.dir, "on.json"), on)
		if Keeping() != nil {
			t.Errorf("it keeps with %s", on)
		}
	}
	if got := subjects(s); len(got) != 1 {
		t.Errorf("their mails aren't its to delete: %v", got)
	}
	s.Renew()
	if Keeping() == nil {
		t.Error("a request of Studio on this machine doesn't switch it on again")
	}
}

func TestOnlyThisUserReads(t *testing.T) {
	modes(t)
	dir, _, clock := in(t)
	s := New(filepath.Join(dir, "new", "cache"))
	KeepIn(filepath.Join(dir, "new", "cache"))
	s.Renew()
	add(s, "Hello", *clock)
	key := TaskKeys([]string{"a"})[0]
	run := s.RunStarted(key)
	mode := func(path string) string {
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("%03o", fi.Mode().Perm())
	}
	check := func() {
		t.Helper()
		_ = filepath.WalkDir(s.dir, func(path string, d os.DirEntry, _ error) error {
			if want := map[bool]string{true: "700", false: "600"}[d.IsDir()]; mode(path) != want {
				t.Errorf("%s has the mode %s", path, mode(path))
			}
			return nil
		})
	}
	check()
	run.Ended(NewLastRun(*clock, nil), []string{key})
	check()
	// Opened up by somebody (a chmod -R, an archive): closed again before anything more is put in it
	_ = os.Chmod(s.dir, 0o777)
	_ = os.Chmod(filepath.Join(s.dir, "mail"), 0o755)
	if Keeping() != nil {
		t.Error("others could have changed on.json")
	}
	s.Renew()
	*clock = clock.Add(2 * time.Minute)
	s.Renew()
	add(s, "second", *clock)
	check()
	if Keeping() == nil || len(subjects(s)) != 2 {
		t.Error("it doesn't keep again")
	}
}

// A link in place of the folder could send the mails anywhere.
func TestLinksInPlaceOfFolders(t *testing.T) {
	modes(t)
	dir, s, clock := in(t)
	elsewhere := t.TempDir()
	if err := os.Symlink(elsewhere, s.dir); err != nil {
		t.Skip(err)
	}
	s.Renew()
	add(s, "x", *clock)
	if s.RunStarted(TaskKeys([]string{"a"})[0]) != nil {
		t.Error("a run is noted through a link")
	}
	if release, ok := Once(dir, "a"); !ok {
		t.Error("no folder, no lock to wait for")
	} else {
		release()
	}
	_ = os.Remove(s.dir)
	s.Renew()
	_ = os.Symlink(elsewhere, filepath.Join(s.dir, "mail"))
	add(s, "x", *clock)
	if got, _ := os.ReadDir(elsewhere); len(got) != 0 {
		t.Errorf("written through a link: %v", got)
	}
	_ = os.Remove(filepath.Join(s.dir, "on.json"))
	host, _ := os.Hostname()
	write0(t, filepath.Join(elsewhere, "on.json"), fmt.Sprintf(`{"machine":%q,"until":%d}`, host, clock.Unix()+1000))
	_ = os.Symlink(filepath.Join(elsewhere, "on.json"), filepath.Join(s.dir, "on.json"))
	if Keeping() != nil {
		t.Error("on.json is a link to somebody's file")
	}
}

// A cache folder that can't be written: the app doesn't notice.
func TestAFolderThatCannotBeWritten(t *testing.T) {
	dir, s, clock := in(t)
	key := TaskKeys([]string{"a"})[0]
	write0(t, filepath.Join(dir, "file"), "")
	for _, path := range []string{"file", "file/deeper"} {
		s := New(filepath.Join(dir, path))
		s.Renew()
		add(s, "x", *clock)
		s.RunStarted(key).Ended(NewLastRun(*clock, nil), []string{key})
		if len(s.Mails()) != 0 || len(s.Runs()) != 0 {
			t.Errorf("%s keeps something", path)
		}
	}
	modes(t)
	s.Renew()
	add(s, "first", *clock)
	s.RunStarted(key).Ended(NewLastRun(*clock, nil), []string{key})
	mails, runs := s.Mails(), s.Runs()
	folders := []string{filepath.Join(s.dir, "mail"), filepath.Join(s.dir, "runs"), s.dir}
	for _, d := range folders {
		_ = os.Chmod(d, 0o500)
	}
	t.Cleanup(func() {
		for _, d := range slices.Backward(folders) {
			_ = os.Chmod(d, 0o700)
		}
	})
	add(s, "second", *clock)
	s.RunStarted(key).Ended(NewLastRun(*clock, errors.New("x")), []string{key})
	s.ClearMails()
	*clock = clock.Add(2 * time.Minute)
	s.Renew()
	if !reflect.DeepEqual(s.Mails(), mails) || !reflect.DeepEqual(s.Runs(), runs) || Keeping() == nil {
		t.Errorf("not as it was: %v %v", subjects(s), s.Runs())
	}
	// No lock: the run is told from its own file
	_ = os.Chmod(s.dir, 0o700)
	_ = os.Chmod(filepath.Join(s.dir, "runs"), 0o700)
	_ = os.Chmod(filepath.Join(s.dir, "schedule.lock"), 0o400)
	s.RunStarted(key).Ended(NewLastRun(*clock, errors.New("x")), []string{key})
	if got := s.Runs()[key].Last; got.Status != "failed" || *got.Error != "x" {
		t.Errorf("without the lock: %+v", got)
	}
}

func TestWhatIsKeptOfAMail(t *testing.T) {
	_, s, clock := in(t)
	s.Renew()
	long, empty, size := strings.Repeat("ö", 2000), "", 5
	cut := strings.Repeat("ö", 1000) + "…"
	var to []string
	var headers []Header
	var attachments []Attachment
	for range 150 {
		to, headers, attachments = append(to, long), append(headers, Header{long, long}), append(attachments, Attachment{long, &long, &size})
	}
	html, text, failure := strings.Repeat("\xff", 12<<20), strings.Repeat("y", 256<<10), "redis://a:b@c "+long
	s.AddMail(Mail{ID: "../x", To: to, CC: []string{"c"}, Subject: long, From: &long, ReplyTo: &empty, HTML: &html, Text: &text, Headers: headers, Attachments: attachments,
		Error: &failure, Status: "failed", Transport: long}, *clock)
	m := s.Mails()[0]
	if len(m.To) != 100 || m.To[0] != cut || m.Recipients != 151 || m.Subject != cut || *m.From != cut || m.ReplyTo != nil || m.Transport != cut || len(m.Headers) != 100 || m.Headers[0] != (Header{cut, cut}) || len(m.Attachments) != 100 || *m.Attachments[0].Type != cut {
		t.Errorf("a mail with much of everything: %.500v", m)
	}
	if *m.HTML != "\uFFFD…" || *m.Text != text || !m.Cut || !strings.HasPrefix(*m.Error, "redis://••••••••@c ö") || m.ID == "../x" || m.BCC == nil {
		t.Errorf("its texts: %.60q %d %v %.40q %s", *m.HTML, len(*m.Text), m.Cut, *m.Error, m.ID)
	}
	s.ClearMails()
	s.AddMail(Mail{Status: "failed", Error: &empty}, *clock)
	if m := s.Mails()[0]; *m.Error != "The mail wasn't sent" || m.Text != nil || m.Cut || m.To == nil {
		t.Errorf("a mail with nothing: %+v", m)
	}
}

func TestLimitsOfTheList(t *testing.T) {
	_, s, clock := in(t)
	s.Renew()
	for i := range 60 {
		add(s, fmt.Sprint(i), clock.Add(time.Duration(i)*time.Millisecond))
	}
	if got := subjects(s); len(got) != 50 || got[0] != "59" || got[49] != "10" {
		t.Errorf("mails %v", got)
	}
	// 8 MB in all, and the newest are the ones that stay
	big := strings.Repeat("x", 200<<10)
	for i := range 45 {
		s.AddMail(Mail{Status: "sent", Subject: fmt.Sprint("big", i), HTML: &big}, clock.Add(time.Duration(i)*time.Second))
	}
	if got := subjects(s); len(got) != 40 || got[0] != "big44" {
		t.Errorf("%d mails, %v", len(got), got)
	}
	// Those that this version didn't write aren't shown, and what died while it wrote goes after a minute
	dir := filepath.Join(s.dir, "mail")
	s.ClearMails()
	for name, text := range map[string]string{"a": "{", "b": "{}", "c": `{"sentAt":1,"status":"lost","to":[],"cc":[],"bcc":[],"headers":[],"attachments":[]}`} {
		write0(t, filepath.Join(dir, stamp(*clock)+name+".json"), text)
	}
	write0(t, filepath.Join(dir, "new.tmp"), "")
	write0(t, filepath.Join(dir, "old.tmp"), "")
	write0(t, filepath.Join(dir, "readme.txt"), "")
	_ = os.Chtimes(filepath.Join(dir, "old.tmp"), clock.Add(-2*time.Minute), clock.Add(-2*time.Minute))
	if len(s.Mails()) != 0 {
		t.Errorf("shown: %v", s.Mails())
	}
	if left := files(dir, ".tmp"); len(left) != 1 || filepath.Base(left[0]) != "new.tmp" {
		t.Errorf("half-written files: %v", left)
	}
	s.ClearMails()
	if left := files(dir, ""); len(left) != 1 {
		t.Errorf("after clearing: %v", left)
	}
}

func TestRuns(t *testing.T) {
	_, s, clock := in(t)
	s.Renew()
	keys := TaskKeys([]string{"a", "a", "a\n2", "7"})
	if len(slices.Compact(slices.Sorted(slices.Values(keys)))) != 4 {
		t.Error("names that look like another task's number are mixed up")
	}
	a, odd, seven := keys[0], keys[2], keys[3]
	first := s.RunStarted(a)
	*clock = clock.Add(time.Second)
	again := s.RunStarted(a)
	if got := s.Runs()[a]; !got.Running || got.Last != nil {
		t.Errorf("while it runs: %+v", got)
	}
	ms := 12.35
	again.Ended(LastRun{Status: "ran", DurationMs: &ms}, keys)
	if got := s.Runs()[a]; !got.Running || got.Last.Status != "ran" || *got.Last.DurationMs != ms || got.Last.StartedAt != clock.Unix() {
		t.Errorf("one still goes on: %+v", got)
	}
	// The one that started first ends last: the last run is still the one that started last
	why := "late"
	first.Ended(LastRun{Status: "failed", Error: &why}, keys)
	if got := s.Runs()[a]; got.Running || got.Last.Status != "ran" {
		t.Errorf("the last run: %+v", got.Last)
	}
	s.RunStarted(seven).Ended(LastRun{Status: "ran"}, keys)
	s.RunStarted(odd).Ended(LastRun{Status: "ran"}, []string{odd, seven})
	if got := s.Runs(); len(got) != 2 || got[seven].Last == nil || got[odd].Last == nil {
		t.Errorf("a task that is gone isn't forgotten: %v", got)
	}
	// Files of processes that are gone, that are just starting, and of others
	runs := filepath.Join(s.dir, "runs")
	write0(t, filepath.Join(runs, stamp(clock.Add(time.Second))+"-"+a+".run"), "1")
	write0(t, filepath.Join(runs, stamp(*clock)+"-"+odd+".run"), "")
	write0(t, filepath.Join(runs, "x.run"), "1")
	if got := s.Runs(); len(got) != 3 || got[a].Running || got[a].Last.Status != "failed" || *got[a].Last.Error != "The task's process ended before it finished" || got[a].Last.DurationMs != nil || got[odd].Last.Status != "ran" {
		t.Errorf("a dead run: %+v", got[a].Last)
	}
	s.RunStarted(seven).Ended(LastRun{Status: "ran"}, keys)
	if left := files(runs, ".run"); len(left) != 2 {
		t.Errorf("left: %v", left)
	}
	if got := s.Runs()[a].Last; got == nil || got.Status != "failed" {
		t.Errorf("the dead run isn't known any more: %v", got)
	}
}

func TestBrokenRuns(t *testing.T) {
	_, s, _ := in(t)
	s.Renew()
	key := TaskKeys([]string{"a"})[0]
	file := filepath.Join(s.dir, "schedule.json")
	for _, text := range []string{"", "{", "null", "5", `"x"`, "[]"} {
		write0(t, file, text)
		if len(s.Runs()) != 0 {
			t.Errorf("%q: %v", text, s.Runs())
		}
	}
	good := `{"at":"1700000000000000-0a0a0a0a","status":"ran","durationMs":1.5,"error":null}`
	for _, wrong := range []string{`{}`, strings.Replace(good, "1700", "x", 1), strings.Replace(good, `"ran"`, `"running"`, 1), strings.Replace(good, `null`, `"x"`, 1), strings.Replace(good, `"ran"`, `"failed"`, 1)} {
		write0(t, file, `{"`+key+`":`+wrong+`,"ok":`+good+`}`)
		if got := s.Runs(); len(got) != 1 || got["ok"].Last.StartedAt != 1700000000 {
			t.Errorf("%s: %v", wrong, got)
		}
	}
	// Something that can't be replaced is in its place: what was to be written doesn't stay beside it, and the end stays in
	// the run's own file
	_ = os.Remove(file)
	_ = os.MkdirAll(filepath.Join(file, "x"), 0o700)
	s.RunStarted(key).Ended(LastRun{Status: "ran"}, []string{key})
	if left := files(s.dir, ".tmp"); len(left) != 0 || s.Runs()[key].Last == nil {
		t.Errorf("left: %v, runs: %v", left, s.Runs())
	}
}

// The list is held by somebody else, longer than a task waits for it: the end of a run is known all the same, with its time
// and its error, and gets into the list with the next one.
func TestTheEndOfARunIsntLost(t *testing.T) {
	_, s, clock := in(t)
	s.Renew()
	keys := TaskKeys([]string{"a", "b"})
	runs := filepath.Join(s.dir, "runs")
	hold := func() (free func()) {
		lock, err := openLocked(filepath.Join(s.dir, "schedule.lock"))
		if err != nil {
			t.Fatal(err)
		}
		return func() { _ = lock.Close() }
	}
	check := func(when, status, why string, ms float64, left int) {
		t.Helper()
		got := s.Runs()[keys[0]]
		if got.Running || got.Last == nil || got.Last.Status != status || got.Last.DurationMs == nil || *got.Last.DurationMs != ms ||
			(why == "") != (got.Last.Error == nil) || why != "" && *got.Last.Error != why || got.Last.StartedAt != clock.Unix() {
			t.Errorf("%s: %+v", when, got.Last)
		}
		if n := len(files(runs, ".run")); n != left {
			t.Errorf("%s: %d files of runs, want %d", when, n, left)
		}
	}
	free := hold()
	start := time.Now()
	ms, late := 12.5, 7.25
	why := "the \"till\" is closed ✓"
	s.RunStarted(keys[0]).Ended(LastRun{Status: "failed", DurationMs: &ms, Error: &why}, keys)
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("the task waited for %v", took)
	}
	check("the list is held", "failed", why, ms, 1)
	*clock = clock.Add(time.Minute)
	s.RunStarted(keys[0]).Ended(LastRun{Status: "ran", DurationMs: &late}, keys)
	check("... and still is", "ran", "", late, 1) // the file of the run before is gone
	free()
	s.RunStarted(keys[1]).Ended(NewLastRun(*clock, nil), keys)
	check("another task ended", "ran", "", late, 0)
	if s.Runs()[keys[1]].Last == nil {
		t.Error("the other task's own run")
	}
	// Held for a moment only: the end waits, and gets into the list at once
	free = hold()
	time.AfterFunc(200*time.Millisecond, free)
	*clock = clock.Add(time.Minute)
	s.RunStarted(keys[0]).Ended(LastRun{Status: "ran", DurationMs: &ms}, keys)
	check("the list was held for a moment", "ran", "", ms, 0)
	// Half an end (the disk was full): its process ended without one
	write0(t, filepath.Join(runs, stamp(clock.Add(time.Minute))+"-"+keys[0]+".run"), `{"at":"17`)
	if got := s.Runs()[keys[0]].Last; got.Status != "failed" || *got.Error != taskDied {
		t.Errorf("half an end: %+v", got)
	}
}

// Several that end a run in the same moment: none is lost, and none waits for long.
func TestRunsAtOnce(t *testing.T) {
	_, s, clock := in(t)
	s.Renew()
	names := []string{"a", "b", "c", "d", "e", "f"}
	keys := TaskKeys(names)
	var wg sync.WaitGroup
	for _, key := range keys {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 3 {
				s.RunStarted(key).Ended(NewLastRun(*clock, nil), keys)
				s.Runs()
			}
		}()
	}
	wg.Wait()
	if got := s.Runs(); len(got) != len(keys) {
		t.Errorf("%d runs", len(got))
	}
	// Held for good by one that hangs: the task isn't held up
	lock, err := openLocked(filepath.Join(s.dir, "schedule.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	start := time.Now()
	s.RunStarted(keys[0]).Ended(NewLastRun(*clock, errors.New("x")), keys)
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("took %v, %+v", took, s.Runs()[keys[0]].Last)
	}
}

func TestOnce(t *testing.T) {
	dir := t.TempDir()
	release, ok := Once(dir, "a")
	if !ok {
		t.Fatal("the first doesn't get it")
	}
	if _, ok := Once(dir, "a"); ok {
		t.Error("the second gets it too")
	}
	if other, ok := Once(dir, "b"); !ok {
		t.Error("another task waits for it")
	} else {
		other()
	}
	release()
	if release, ok = Once(dir, "a"); !ok {
		t.Error("it isn't given back")
	}
	release()
}

func TestHowARunWent(t *testing.T) {
	started := time.Now().Add(-1500 * time.Millisecond)
	if run := NewLastRun(started, nil); run.Status != "ran" || run.Error != nil || *run.DurationMs < 1500 || run.StartedAt != started.Unix() {
		t.Errorf("%+v", run)
	}
	if run := NewLastRun(started, errors.New("password=x")); run.Status != "failed" || *run.Error != "password=••••••••" {
		t.Errorf("%+v", run)
	}
	if got := Reason(errors.New("")); got != "The task failed" {
		t.Error(got)
	}
	if got := Milliseconds(1234567 * time.Nanosecond); got != 1.23 {
		t.Error(got)
	}
	if got := TaskID(3, "a\xff"); got != "3:a\uFFFD" {
		t.Error(got)
	}
}

// Studio looks at the runs whenever it likes, also just when one starts: that is noted all the same.
func TestRunsThatStartWhileStudioLooks(t *testing.T) {
	_, s, _ := in(t)
	s.Renew()
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case <-stop:
				return
			default:
				s.Runs()
			}
		}
	}()
	task := TaskKeys([]string{"often"})[0]
	for i := range 1500 {
		run := s.RunStarted(task)
		if run == nil {
			t.Errorf("run %d isn't noted", i)
			break
		}
		_ = run.lock.Close()
		_ = os.Remove(run.file)
	}
	close(stop)
	<-stopped
	if left := files(filepath.Join(s.dir, "runs"), ".run"); len(left) != 0 {
		t.Errorf("left: %v", left)
	}
}

// With "cache": "." in lyn.json the folder is the app's own studio/mail.
func TestClearMailsKeepsOtherFiles(t *testing.T) {
	dir := t.TempDir()
	folder := filepath.Join(dir, "studio", "mail")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"welcome.json", "1700000000000000-0a1b2c3d.json"} {
		if err := os.WriteFile(filepath.Join(folder, name), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	s := New(dir)
	s.PruneMails()
	s.ClearMails()
	if left := files(folder, ""); len(left) != 1 || filepath.Base(left[0]) != "welcome.json" {
		t.Errorf("left: %v", left)
	}
}
