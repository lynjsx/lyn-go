package cache

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestFileStore(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "cache")
	s := NewFileStore(dir)
	if _, err := s.Get(ctx, "a"); !errors.Is(err, ErrMiss) {
		t.Fatalf("an empty store: %v", err)
	}
	if err := s.Flush(ctx); err != nil {
		t.Fatalf("flush before the folder exists: %v", err)
	}
	for _, key := range []string{"a", "../../escape", "/etc/passwd", "", "with\x00nul", strings.Repeat("long", 500)} {
		if err := s.Put(ctx, key, []byte("v:"+key), 0); err != nil {
			t.Fatalf("%q: %v", key, err)
		}
		// another process, as after a restart
		if got, err := NewFileStore(dir).Get(ctx, key); err != nil || string(got) != "v:"+key {
			t.Errorf("%q: %q %v", key, got, err)
		}
	}
	// nothing was written next to the folder, and only its owner can read it
	if entries, _ := os.ReadDir(filepath.Dir(dir)); len(entries) != 1 {
		t.Errorf("files outside the store: %v", entries)
	}
	if runtime.GOOS != "windows" {
		_ = filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
			if err == nil && info.Mode().Perm()&0o077 != 0 {
				t.Errorf("%s is readable by others: %v", path, info.Mode())
			}
			return nil
		})
	}

	if err := s.Delete(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, "a"); err != nil {
		t.Errorf("deleting twice: %v", err)
	}
	if _, err := s.Get(ctx, "a"); !errors.Is(err, ErrMiss) {
		t.Errorf("deleted: %v", err)
	}

	// a file cut short by a full disk is a miss, not a crash
	_ = s.Put(ctx, "cut", []byte("value"), 0)
	if err := os.WriteFile(s.path("cut"), []byte("abc"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ctx, "cut"); !errors.Is(err, ErrMiss) {
		t.Errorf("a damaged file: %v", err)
	}

	keep := filepath.Join(dir, "README")
	_ = os.WriteFile(keep, []byte("mine"), 0o600)
	if err := s.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ctx, "/etc/passwd"); !errors.Is(err, ErrMiss) {
		t.Errorf("flushed: %v", err)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Errorf("Flush deleted a file that isn't the store's: %v", err)
	}
}

func TestFileStoreExpiryAndPrune(t *testing.T) {
	ctx := context.Background()
	s := NewFileStore(t.TempDir())
	_ = s.Put(ctx, "short", []byte("1"), time.Millisecond)
	_ = s.Put(ctx, "long", []byte("1"), time.Hour)
	_ = s.Put(ctx, "forever", []byte("1"), 0)
	time.Sleep(5 * time.Millisecond)
	if _, err := s.Get(ctx, "short"); !errors.Is(err, ErrMiss) {
		t.Errorf("expired: %v", err)
	}
	if n, err := s.PruneExpired(ctx); err != nil || n != 1 {
		t.Errorf("pruned %d, %v", n, err)
	}
	if n, err := s.Increment(ctx, "long", 4); err != nil || n != 5 {
		t.Errorf("increment: %d %v", n, err)
	}
	if _, exp, _ := s.read(s.path("long"), "long"); exp == 0 {
		t.Error("Increment dropped the expiry")
	}
}

func TestFileStoreIncrementIsAtomic(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s := NewFileStore(dir) // each as another process would
			for range 25 {
				if _, err := s.Increment(ctx, "n", 1); err != nil {
					t.Error(err)
				}
			}
		}()
	}
	wg.Wait()
	s := NewFileStore(dir)
	if got, _ := s.Get(ctx, "n"); string(got) != "200" {
		t.Errorf("200 increments gave %s", got)
	}

	// a lock left by a process that died doesn't block for ever; a held one gives up with the context
	lock := s.path("n") + ".lock"
	_ = os.WriteFile(lock, nil, 0o600)
	short, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	if _, err := s.Increment(short, "n", 1); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a held lock: %v", err)
	}
	old := time.Now().Add(-time.Minute)
	_ = os.Chtimes(lock, old, old)
	if n, err := s.Increment(ctx, "n", 1); err != nil || n != 201 {
		t.Errorf("a stale lock: %d %v", n, err)
	}
}
