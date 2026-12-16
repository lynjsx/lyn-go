package storage

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
)

// ErrNotFound is returned when a stored object does not exist.
var ErrNotFound = errors.New("storage: object not found")

// ErrInvalidPath is returned when a path attempts directory traversal outside the disk root.
var ErrInvalidPath = errors.New("storage: invalid path")

// Disk is the unified file storage abstraction (Local, Memory/Fake, S3-compatible).
type Disk interface {
	Put(ctx context.Context, key string, data []byte) error
	Get(ctx context.Context, key string) ([]byte, error)
	Exists(ctx context.Context, key string) (bool, error)
	Delete(ctx context.Context, key string) error
	Copy(ctx context.Context, src, dst string) error
	Move(ctx context.Context, src, dst string) error
	List(ctx context.Context, prefix string) ([]string, error)
	Size(ctx context.Context, key string) (int64, error)
	URL(key string) string
}

// StreamPutter is implemented by disks that can store a stream without holding it in memory
// (LocalDisk and S3Disk). Use PutStream, which falls back to Put for other disks.
type StreamPutter interface {
	PutStream(ctx context.Context, key string, r io.Reader, size int64) error
}

// PutStream stores size bytes from r under key on d (size < 0: until EOF), streaming when d is a
// StreamPutter and reading r into memory otherwise. Store a large upload with
//
//	f, err := file.Open()
//	...
//	defer f.Close()
//	err = storage.PutStream(ctx, storage.Default(), key, f, file.Size)
func PutStream(ctx context.Context, d Disk, key string, r io.Reader, size int64) error {
	if sp, ok := d.(StreamPutter); ok {
		return sp.PutStream(ctx, key, r, size)
	}
	if size >= 0 {
		r = io.LimitReader(r, size)
	}
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	return d.Put(ctx, key, data)
}

var (
	diskMu  sync.RWMutex
	disks        = map[string]Disk{}
	defDisk Disk = NewLocalDisk("storage/app", "/storage")
	signKey []byte
	// signKeySet is true once SetSigningKey was called (the init key is a random per-process one).
	signKeySet bool
)

// ErrWeakSigningKey is returned by TemporaryURL in production (lyn.IsProduction) when
// SetSigningKey was never called or the key is shorter than lyn.MinSecretBytes. In that case
// VerifySignedURL / VerifySignedURLFor also reject every URL.
var ErrWeakSigningKey = errors.New("storage: call SetSigningKey with at least 32 random bytes in production")

// signingKeyUsable reports whether HMAC signed URLs may be issued and accepted.
func signingKeyUsable() bool {
	if !lyn.IsProduction() {
		return true
	}
	diskMu.RLock()
	defer diskMu.RUnlock()
	return signKeySet && len(signKey) >= lyn.MinSecretBytes
}

func init() {
	signKey = make([]byte, 32)
	_, _ = rand.Read(signKey)
	disks["local"] = defDisk
	disks["default"] = defDisk
}

// RegisterDisk registers a named storage Disk (use name="default" to change default).
func RegisterDisk(name string, d Disk) {
	diskMu.Lock()
	defer diskMu.Unlock()
	disks[name] = d
	if name == "default" {
		defDisk = d
	}
}

// DiskByName returns a registered Disk by name (falling back to default).
func DiskByName(name string) Disk {
	diskMu.RLock()
	defer diskMu.RUnlock()
	if d, ok := disks[name]; ok {
		return d
	}
	return defDisk
}

// Default returns the default storage Disk.
func Default() Disk { return DiskByName("default") }

// Fake replaces the default disk (or named disk) with an isolated in-memory disk for testing.
func Fake(name ...string) *MemoryDisk {
	md := NewMemoryDisk("/storage")
	n := "default"
	if len(name) > 0 && name[0] != "" {
		n = name[0]
	}
	RegisterDisk(n, md)
	return md
}

// SetSigningKey sets the HMAC secret used by SignedURL and VerifySignedURL.
func SetSigningKey(secret []byte) {
	diskMu.Lock()
	defer diskMu.Unlock()
	signKey = append([]byte(nil), secret...)
	signKeySet = len(secret) > 0
}

// SignedURL generates a time-limited HMAC-SHA256 signed GET download URL for key (not bound to a
// disk name). Verify it with VerifySignedURL. Key path segments are URL-escaped.
func SignedURL(baseURL, key string, ttl time.Duration) string {
	return SignedURLFor("", http.MethodGet, baseURL, key, ttl)
}

// SignedURLFor generates a time-limited signed URL bound to diskName and method (e.g. "PUT" for
// uploads). Verify it with VerifySignedURLFor using the same disk name and the request method.
func SignedURLFor(diskName, method, baseURL, key string, ttl time.Duration) string {
	exp := time.Now().Add(ttl).Unix()
	k := strings.TrimLeft(key, "/")
	sig := computeURLSig(diskName, normalizeMethod(method), k, exp)
	cleanBase := strings.TrimRight(baseURL, "/")
	return fmt.Sprintf("%s/%s?expires=%d&signature=%s", cleanBase, escapeKeyPath(k), exp, sig)
}

// TemporaryURL generates a time-limited URL for key on diskName (or "default" when empty).
// S3Disk uses AWS SigV4 query-string presigning (supporting GET and PUT); LocalDisk and
// MemoryDisk use HMAC-SHA256 SignedURLFor bound to diskName (as passed, "" when empty) and the
// method, so serve them with VerifySignedURLFor(diskName, r.Method, key, r.URL.Query()).
func TemporaryURL(_ context.Context, diskName, key string, ttl time.Duration, method ...string) (string, error) {
	ck, err := cleanKey(key)
	if err != nil {
		return "", err
	}
	name := diskName
	if name == "" {
		name = "default"
	}
	verb := http.MethodGet
	if len(method) > 0 {
		verb = normalizeMethod(method[0])
	}
	d := DiskByName(name)
	if _, isS3 := d.(*S3Disk); !isS3 && !signingKeyUsable() {
		if _, presigns := d.(interface {
			PresignedURL(key string, ttl time.Duration, method ...string) (string, error)
		}); !presigns {
			return "", ErrWeakSigningKey
		}
	}
	switch v := d.(type) {
	case *S3Disk:
		return v.PresignedURL(ck, ttl, method...)
	case *LocalDisk:
		return SignedURLFor(diskName, verb, v.BaseURL, ck, ttl), nil
	case *MemoryDisk:
		return SignedURLFor(diskName, verb, v.BaseURL, ck, ttl), nil
	default:
		if p, ok := d.(interface {
			PresignedURL(key string, ttl time.Duration, method ...string) (string, error)
		}); ok {
			return p.PresignedURL(ck, ttl, method...)
		}
		u := d.URL(ck)
		base := strings.TrimSuffix(u, "/"+escapeKeyPath(ck))
		base = strings.TrimSuffix(base, "/"+ck)
		return SignedURLFor(diskName, verb, base, ck, ttl), nil
	}
}

// VerifySignedURL validates a URL produced by SignedURL (GET, no disk binding): HMAC signature
// and expiration timestamp. key is the decoded object key (e.g. from r.URL.Path).
func VerifySignedURL(key string, query url.Values) bool {
	return VerifySignedURLFor("", http.MethodGet, key, query)
}

// VerifySignedURLFor validates a URL produced by SignedURLFor/TemporaryURL for diskName and method.
func VerifySignedURLFor(diskName, method, key string, query url.Values) bool {
	expStr := query.Get("expires")
	sig := query.Get("signature")
	if expStr == "" || sig == "" || !signingKeyUsable() {
		return false
	}
	exp, err := strconv.ParseInt(expStr, 10, 64)
	if err != nil || time.Now().Unix() > exp {
		return false
	}
	expected := computeURLSig(diskName, normalizeMethod(method), strings.TrimLeft(key, "/"), exp)
	return subtle.ConstantTimeCompare([]byte(sig), []byte(expected)) == 1
}

func normalizeMethod(m string) string {
	m = strings.ToUpper(strings.TrimSpace(m))
	if m == "" || m == http.MethodHead {
		return http.MethodGet // HEAD is a body-less GET
	}
	return m
}

// computeURLSig MACs an unambiguous, domain-separated encoding of (disk, method, key, exp).
func computeURLSig(diskName, method, key string, exp int64) string {
	diskMu.RLock()
	secret := signKey
	diskMu.RUnlock()
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte("lyn-signed-url.v2\n"))
	for _, part := range []string{diskName, method, key} {
		mac.Write([]byte(strconv.Itoa(len(part)) + ":" + part + "\n"))
	}
	mac.Write([]byte(strconv.FormatInt(exp, 10)))
	return hex.EncodeToString(mac.Sum(nil))
}

// escapeKeyPath percent-escapes each "/"-separated segment of key for use in a URL path.
func escapeKeyPath(key string) string {
	segs := strings.Split(key, "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	return strings.Join(segs, "/")
}

// cleanKey validates an object key. Keys are never normalised: a key containing "." or ".."
// segments, empty segments ("a//b", trailing "/"), NUL or control characters, "\\", "?" or "#"
// is rejected with ErrInvalidPath (names such as "..hidden" or "v1..2" are fine). A single
// leading "/" is tolerated and stripped.
func cleanKey(key string) (string, error) {
	k := strings.TrimLeft(key, "/")
	if k == "" || strings.ContainsAny(k, "\\?#") {
		return "", ErrInvalidPath
	}
	for _, r := range k {
		if r < 0x20 || r == 0x7f {
			return "", ErrInvalidPath
		}
	}
	for _, seg := range strings.Split(k, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", ErrInvalidPath
		}
	}
	return k, nil
}

// -----------------------------------------------------------------------------
// LocalDisk (path-traversal hardened local filesystem storage)

type LocalDisk struct {
	Root    string
	BaseURL string
	// FileMode and DirMode are the permissions of files and directories LocalDisk creates
	// (0 means 0600 and 0700: readable by the app's user only).
	FileMode os.FileMode
	DirMode  os.FileMode
}

func (l *LocalDisk) fileMode() os.FileMode {
	if l.FileMode != 0 {
		return l.FileMode
	}
	return 0o600
}

func (l *LocalDisk) dirMode() os.FileMode {
	if l.DirMode != 0 {
		return l.DirMode
	}
	return 0o700
}

// insideRealRoot reports whether full still lies inside absRoot once symlinks are resolved
// (checked on the deepest part of the path that exists), so a symlink placed under the root
// cannot redirect reads or writes elsewhere.
func insideRealRoot(absRoot, full string) bool {
	realRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return true // the root does not exist yet: nothing below it can be a symlink
	}
	p := full
	for {
		if _, err := os.Lstat(p); err == nil {
			break
		}
		if p == absRoot || filepath.Dir(p) == p {
			return true
		}
		p = filepath.Dir(p)
	}
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return false
	}
	return real == realRoot || strings.HasPrefix(real, realRoot+string(filepath.Separator))
}

func NewLocalDisk(root, baseURL string) *LocalDisk {
	return &LocalDisk{Root: root, BaseURL: strings.TrimRight(baseURL, "/")}
}

func (l *LocalDisk) resolve(key string) (string, error) {
	ck, err := cleanKey(key)
	if err != nil {
		return "", err
	}
	absRoot, err := filepath.Abs(l.Root)
	if err != nil {
		return "", err
	}
	full := filepath.Join(absRoot, filepath.FromSlash(ck))
	if !strings.HasPrefix(full, absRoot+string(filepath.Separator)) || !insideRealRoot(absRoot, full) {
		return "", ErrInvalidPath
	}
	return full, nil
}

func (l *LocalDisk) Put(_ context.Context, key string, data []byte) error {
	full, err := l.resolve(key)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(full), l.dirMode()); err != nil {
		return err
	}
	return os.WriteFile(full, data, l.fileMode())
}

// PutStream writes r (size bytes, or until EOF when size < 0) to key through a temporary file in
// the same directory, renamed into place once complete, so readers never see a partial file.
func (l *LocalDisk) PutStream(_ context.Context, key string, r io.Reader, size int64) error {
	full, err := l.resolve(key)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(full), l.dirMode()); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(full), ".lyn-put-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // no-op after the rename
	src := r
	if size >= 0 {
		src = io.LimitReader(r, size)
	}
	n, err := io.Copy(tmp, src)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil && size >= 0 && n != size {
		err = fmt.Errorf("storage: %s: got %d of %d bytes: %w", key, n, size, io.ErrUnexpectedEOF)
	}
	if err == nil {
		err = os.Chmod(tmp.Name(), l.fileMode())
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), full)
}

func (l *LocalDisk) Get(_ context.Context, key string) ([]byte, error) {
	full, err := l.resolve(key)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(full)
	if os.IsNotExist(err) {
		return nil, ErrNotFound
	}
	return b, err
}

func (l *LocalDisk) Exists(_ context.Context, key string) (bool, error) {
	full, err := l.resolve(key)
	if err != nil {
		return false, err
	}
	info, err := os.Stat(full)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return !info.IsDir(), nil
}

func (l *LocalDisk) Delete(_ context.Context, key string) error {
	full, err := l.resolve(key)
	if err != nil {
		return err
	}
	err = os.Remove(full)
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

func (l *LocalDisk) Copy(ctx context.Context, src, dst string) error {
	b, err := l.Get(ctx, src)
	if err != nil {
		return err
	}
	return l.Put(ctx, dst, b)
}

func (l *LocalDisk) Move(ctx context.Context, src, dst string) error {
	if err := l.Copy(ctx, src, dst); err != nil {
		return err
	}
	return l.Delete(ctx, src)
}

func (l *LocalDisk) List(_ context.Context, prefix string) ([]string, error) {
	absRoot, err := filepath.Abs(l.Root)
	if err != nil {
		return nil, err
	}
	cleanPref := strings.Trim(strings.ReplaceAll(prefix, "\\", "/"), "/")
	var out []string
	_ = filepath.WalkDir(absRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(absRoot, p)
		if err != nil {
			return nil
		}
		s := filepath.ToSlash(rel)
		if cleanPref == "" || strings.HasPrefix(s, cleanPref) {
			out = append(out, s)
		}
		return nil
	})
	sort.Strings(out)
	return out, nil
}

func (l *LocalDisk) Size(_ context.Context, key string) (int64, error) {
	full, err := l.resolve(key)
	if err != nil {
		return 0, err
	}
	info, err := os.Stat(full)
	if os.IsNotExist(err) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, err
	}
	return info.Size(), nil
}

func (l *LocalDisk) URL(key string) string {
	ck, err := cleanKey(key)
	if err != nil {
		return ""
	}
	return l.BaseURL + "/" + escapeKeyPath(ck)
}

// -----------------------------------------------------------------------------
// MemoryDisk (thread-safe in-memory / Fake disk for testing)

type MemoryDisk struct {
	mu      sync.RWMutex
	files   map[string][]byte
	BaseURL string
}

func NewMemoryDisk(baseURL string) *MemoryDisk {
	return &MemoryDisk{
		files:   make(map[string][]byte),
		BaseURL: strings.TrimRight(baseURL, "/"),
	}
}

func (m *MemoryDisk) Put(_ context.Context, key string, data []byte) error {
	ck, err := cleanKey(key)
	if err != nil {
		return err
	}
	cp := make([]byte, len(data))
	copy(cp, data)
	m.mu.Lock()
	m.files[ck] = cp
	m.mu.Unlock()
	return nil
}

func (m *MemoryDisk) Get(_ context.Context, key string) ([]byte, error) {
	ck, err := cleanKey(key)
	if err != nil {
		return nil, err
	}
	m.mu.RLock()
	b, ok := m.files[ck]
	m.mu.RUnlock()
	if !ok {
		return nil, ErrNotFound
	}
	cp := make([]byte, len(b))
	copy(cp, b)
	return cp, nil
}

func (m *MemoryDisk) Exists(_ context.Context, key string) (bool, error) {
	ck, err := cleanKey(key)
	if err != nil {
		return false, err
	}
	m.mu.RLock()
	_, ok := m.files[ck]
	m.mu.RUnlock()
	return ok, nil
}

func (m *MemoryDisk) Delete(_ context.Context, key string) error {
	ck, err := cleanKey(key)
	if err != nil {
		return err
	}
	m.mu.Lock()
	delete(m.files, ck)
	m.mu.Unlock()
	return nil
}

func (m *MemoryDisk) Copy(ctx context.Context, src, dst string) error {
	b, err := m.Get(ctx, src)
	if err != nil {
		return err
	}
	return m.Put(ctx, dst, b)
}

func (m *MemoryDisk) Move(ctx context.Context, src, dst string) error {
	if err := m.Copy(ctx, src, dst); err != nil {
		return err
	}
	return m.Delete(ctx, src)
}

func (m *MemoryDisk) List(_ context.Context, prefix string) ([]string, error) {
	cleanPref := strings.Trim(prefix, "/")
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []string
	for k := range m.files {
		if cleanPref == "" || strings.HasPrefix(k, cleanPref) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out, nil
}

func (m *MemoryDisk) Size(_ context.Context, key string) (int64, error) {
	ck, err := cleanKey(key)
	if err != nil {
		return 0, err
	}
	m.mu.RLock()
	b, ok := m.files[ck]
	m.mu.RUnlock()
	if !ok {
		return 0, ErrNotFound
	}
	return int64(len(b)), nil
}

func (m *MemoryDisk) URL(key string) string {
	ck, err := cleanKey(key)
	if err != nil {
		return ""
	}
	return m.BaseURL + "/" + escapeKeyPath(ck)
}
