package storage

// Regression tests for the cross-port hardening baseline (reports/hardening-baseline.md).

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// H-30: a symlink under the root cannot redirect reads or writes outside it.
func TestBaselineLocalDiskSymlinkEscape(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("s3cret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(root, "file-link")); err != nil {
		t.Fatal(err)
	}
	d := NewLocalDisk(root, "/s")
	ctx := context.Background()
	if _, err := d.Get(ctx, "escape/secret.txt"); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("read through dir symlink: %v", err)
	}
	if _, err := d.Get(ctx, "file-link"); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("read through file symlink: %v", err)
	}
	if err := d.Put(ctx, "escape/new/planted.txt", []byte("x")); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("write through symlink: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outside, "new")); !os.IsNotExist(err) {
		t.Fatal("directory created outside the root")
	}
	if err := d.Put(ctx, "ok/file.txt", []byte("fine")); err != nil {
		t.Fatalf("normal write: %v", err)
	}
}

// H-30: files and directories LocalDisk creates are owner-only by default.
func TestBaselineLocalDiskPermissions(t *testing.T) {
	root := t.TempDir()
	d := NewLocalDisk(root, "/s")
	if err := d.Put(context.Background(), "a/b.txt", []byte("x")); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(filepath.Join(root, "a", "b.txt"))
	di, _ := os.Stat(filepath.Join(root, "a"))
	if fi.Mode().Perm() != 0o600 || di.Mode().Perm() != 0o700 {
		t.Fatalf("modes file=%v dir=%v, want 0600/0700", fi.Mode().Perm(), di.Mode().Perm())
	}
	d2 := &LocalDisk{Root: root, FileMode: 0o640, DirMode: 0o750}
	if err := d2.Put(context.Background(), "c/d.txt", []byte("x")); err != nil {
		t.Fatal(err)
	}
	fi, _ = os.Stat(filepath.Join(root, "c", "d.txt"))
	if fi.Mode().Perm() != 0o640 {
		t.Fatalf("FileMode override ignored: %v", fi.Mode().Perm())
	}
}

// H-03: in production, signed URLs need an explicitly configured key of at least 32 bytes.
func TestBaselineSigningKeyRequiredInProduction(t *testing.T) {
	diskMu.Lock()
	oldKey, oldSet := signKey, signKeySet
	signKeySet = false
	diskMu.Unlock()
	t.Cleanup(func() {
		diskMu.Lock()
		signKey, signKeySet = oldKey, oldSet
		diskMu.Unlock()
	})
	RegisterDisk("baseline", NewMemoryDisk("/m"))

	t.Setenv("LYN_ENV", "production")
	if _, err := TemporaryURL(context.Background(), "baseline", "a.txt", time.Minute); !errors.Is(err, ErrWeakSigningKey) {
		t.Fatalf("signed with the random fallback key in production: %v", err)
	}
	SetSigningKey([]byte("short"))
	if _, err := TemporaryURL(context.Background(), "baseline", "a.txt", time.Minute); !errors.Is(err, ErrWeakSigningKey) {
		t.Fatalf("short key accepted: %v", err)
	}
	SetSigningKey([]byte(strings.Repeat("k", 32)))
	raw, err := TemporaryURL(context.Background(), "baseline", "a.txt", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(raw)
	if !VerifySignedURLFor("baseline", http.MethodGet, "a.txt", u.Query()) {
		t.Fatal("valid URL rejected")
	}
	diskMu.Lock()
	signKeySet = false
	diskMu.Unlock()
	if VerifySignedURLFor("baseline", http.MethodGet, "a.txt", u.Query()) {
		t.Fatal("URL verified without a configured key in production")
	}
}
