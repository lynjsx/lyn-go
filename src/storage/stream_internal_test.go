package storage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// onlyReader hides io.Seeker so the unsigned streaming path is used.
type onlyReader struct{ r io.Reader }

func (o onlyReader) Read(p []byte) (int, error) { return o.r.Read(p) }

type failReader struct{}

func (failReader) Read([]byte) (int, error) { return 0, errors.New("read failed") }

// failSeeker fails its n-th Seek call (1-based) and reads from data otherwise.
type failSeeker struct {
	*bytes.Reader
	failAt, calls int
}

func (f *failSeeker) Seek(off int64, whence int) (int64, error) {
	f.calls++
	if f.calls == f.failAt {
		return 0, errors.New("seek failed")
	}
	return f.Reader.Seek(off, whence)
}

type readFailSeeker struct{ failReader }

func (readFailSeeker) Seek(int64, int) (int64, error) { return 0, nil }

func TestLocalDiskPutStream(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	d := NewLocalDisk(root, "/s")
	payload := bytes.Repeat([]byte("lyn"), 100_000)

	if err := PutStream(ctx, d, "a/b/big.bin", bytes.NewReader(payload), int64(len(payload))); err != nil {
		t.Fatal(err)
	}
	if got, _ := d.Get(ctx, "a/b/big.bin"); !bytes.Equal(got, payload) {
		t.Fatalf("stored %d bytes, want %d", len(got), len(payload))
	}
	if info, _ := os.Stat(filepath.Join(root, "a/b/big.bin")); info.Mode().Perm() != 0o600 {
		t.Errorf("mode %v, want 0600 (owner-only default)", info.Mode().Perm())
	}
	// size < 0 reads to EOF; size limits what is read
	if err := d.PutStream(ctx, "eof.txt", strings.NewReader("hello"), -1); err != nil {
		t.Fatal(err)
	}
	if err := d.PutStream(ctx, "cut.txt", strings.NewReader("hello world"), 5); err != nil {
		t.Fatal(err)
	}
	if got, _ := d.Get(ctx, "eof.txt"); string(got) != "hello" {
		t.Errorf("eof.txt = %q", got)
	}
	if got, _ := d.Get(ctx, "cut.txt"); string(got) != "hello" {
		t.Errorf("cut.txt = %q", got)
	}

	// a short or failing stream leaves neither the target nor a temp file, and keeps the old content
	if err := d.PutStream(ctx, "eof.txt", strings.NewReader("hi"), 10); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("expected a short-read error, got %v", err)
	}
	if err := d.PutStream(ctx, "new.txt", failReader{}, 3); err == nil {
		t.Fatal("expected the read error")
	}
	if got, _ := d.Get(ctx, "eof.txt"); string(got) != "hello" {
		t.Errorf("a failed put must keep the old content, got %q", got)
	}
	if ok, _ := d.Exists(ctx, "new.txt"); ok {
		t.Error("a failed put must not create the file")
	}
	entries, _ := os.ReadDir(root)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".lyn-put-") {
			t.Errorf("temp file left behind: %s", e.Name())
		}
	}

	// invalid keys and unwritable directories
	if err := d.PutStream(ctx, "../escape", strings.NewReader("x"), 1); !errors.Is(err, ErrInvalidPath) {
		t.Errorf("expected ErrInvalidPath, got %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "file"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := d.PutStream(ctx, "file/child", strings.NewReader("x"), 1); err == nil {
		t.Error("expected an error when the parent is a file")
	}
	if err := os.Chmod(filepath.Join(root, "a"), 0o555); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(filepath.Join(root, "a"), 0o755)
	if os.Geteuid() != 0 {
		if err := d.PutStream(ctx, "a/new.txt", strings.NewReader("x"), 1); err == nil {
			t.Error("expected an error in a read-only directory")
		}
	}
}

func TestPutStreamFallsBackToPut(t *testing.T) {
	ctx := context.Background()
	m := NewMemoryDisk("/m")
	if err := PutStream(ctx, m, "k", strings.NewReader("hello world"), 5); err != nil {
		t.Fatal(err)
	}
	if err := PutStream(ctx, m, "all", strings.NewReader("hello world"), -1); err != nil {
		t.Fatal(err)
	}
	if got, _ := m.Get(ctx, "k"); string(got) != "hello" {
		t.Errorf("k = %q", got)
	}
	if got, _ := m.Get(ctx, "all"); string(got) != "hello world" {
		t.Errorf("all = %q", got)
	}
	if err := PutStream(ctx, m, "bad", failReader{}, -1); err == nil {
		t.Error("expected the read error")
	}
}

func TestS3PutStream(t *testing.T) {
	ctx := context.Background()
	type put struct {
		hash, ctype string
		length      int64
		body        []byte
	}
	var mu sync.Mutex
	var puts []put
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		puts = append(puts, put{r.Header.Get("X-Amz-Content-Sha256"), r.Header.Get("Content-Type"), r.ContentLength, body})
		mu.Unlock()
		if !strings.Contains(r.Header.Get("Authorization"), "SignedHeaders=host;x-amz-content-sha256;x-amz-date") {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, "denied")
	}))
	defer srv.Close()
	d := NewS3Disk(S3Config{Endpoint: srv.URL, Bucket: "b", AccessKeyID: "AK", SecretAccessKey: "S"})
	png := append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{7}, 4096)...)
	sum := sha256.Sum256(png)

	// seekable: hashed first, fully signed, streamed from where the reader was
	rs := bytes.NewReader(append([]byte("skip"), png...))
	_, _ = rs.Seek(4, io.SeekStart)
	if err := PutStream(ctx, d, "img.png", rs, int64(len(png))); err != nil {
		t.Fatal(err)
	}
	// not seekable: unsigned payload
	if err := d.PutStream(ctx, "plain.txt", onlyReader{strings.NewReader("hello")}, 5); err != nil {
		t.Fatal(err)
	}
	// unknown size: buffered and sent with Put
	if err := d.PutStream(ctx, "all.txt", onlyReader{strings.NewReader("abc")}, -1); err != nil {
		t.Fatal(err)
	}
	if len(puts) != 3 {
		t.Fatalf("expected 3 PUTs, got %d", len(puts))
	}
	if p := puts[0]; p.hash != hex.EncodeToString(sum[:]) || p.ctype != "image/png" || p.length != int64(len(png)) || !bytes.Equal(p.body, png) {
		t.Errorf("seekable put: hash=%s type=%s len=%d body=%d bytes", p.hash, p.ctype, p.length, len(p.body))
	}
	if p := puts[1]; p.hash != "UNSIGNED-PAYLOAD" || !strings.HasPrefix(p.ctype, "text/plain") || string(p.body) != "hello" || p.length != 5 {
		t.Errorf("streamed put: %+v", p)
	}
	if p := puts[2]; string(p.body) != "abc" {
		t.Errorf("buffered put: %+v", p)
	}

	// errors
	if err := d.PutStream(ctx, "all.txt", failReader{}, -1); err == nil {
		t.Error("expected a read error for an unknown-size stream")
	}
	if err := d.PutStream(ctx, "../x", strings.NewReader("x"), 1); err == nil {
		t.Error("expected an invalid key error")
	}
	for i := 1; i <= 2; i++ {
		if err := d.PutStream(ctx, "k", &failSeeker{Reader: bytes.NewReader([]byte("x")), failAt: i}, 1); err == nil {
			t.Errorf("expected seek failure %d to be returned", i)
		}
	}
	if err := d.PutStream(ctx, "k", readFailSeeker{}, 1); err == nil {
		t.Error("expected the hashing read error")
	}
	status = http.StatusForbidden
	if err := d.PutStream(ctx, "k", strings.NewReader("x"), 1); err == nil || !strings.Contains(err.Error(), "denied") {
		t.Errorf("expected the S3 error, got %v", err)
	}
	var nilCtx context.Context
	if err := d.PutStream(nilCtx, "k", strings.NewReader("x"), 1); err == nil {
		t.Error("expected a request error")
	}
	srv.Close()
	if err := d.PutStream(ctx, "k", strings.NewReader("x"), 1); err == nil {
		t.Error("expected a transport error")
	}
}
