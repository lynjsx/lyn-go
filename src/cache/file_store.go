package cache

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// FileStore keeps every entry in a file of its own under Dir, so the cache survives a restart and the processes
// of one machine share it, without a database. File names are hashes: a key can't choose a path.
type FileStore struct {
	Dir string
}

// DefaultFileStoreDir is where NewFileStore("") keeps its files.
const DefaultFileStoreDir = "storage/cache"

const (
	fileStoreExt  = ".cache"
	fileLockStale = 10 * time.Second // a lock older than this was left by a process that died
)

// NewFileStore creates a FileStore in dir (default DefaultFileStoreDir). The folder is created on first use and
// only its owner can read it. Keep it out of public folders.
func NewFileStore(dir string) *FileStore {
	if dir == "" {
		dir = DefaultFileStoreDir
	}
	return &FileStore{Dir: dir}
}

func (f *FileStore) path(key string) string {
	sum := sha256.Sum256([]byte(key))
	name := hex.EncodeToString(sum[:])
	return filepath.Join(f.Dir, name[:2], name+fileStoreExt)
}

// A file is: expiry (Unix milliseconds, 0 = never) and key length as 8-byte numbers, the key, the value.

func (f *FileStore) read(path, key string) (value []byte, exp int64, err error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, 0, ErrMiss
	}
	if err != nil {
		return nil, 0, err
	}
	if len(b) < 16 {
		return nil, 0, ErrMiss
	}
	exp = int64(binary.BigEndian.Uint64(b))
	n := binary.BigEndian.Uint64(b[8:])
	if n != uint64(len(key)) || uint64(len(b)-16) < n || string(b[16:16+n]) != key {
		return nil, 0, ErrMiss
	}
	if exp > 0 && time.Now().UnixMilli() >= exp {
		return nil, 0, ErrMiss
	}
	return b[16+n:], exp, nil
}

func (f *FileStore) write(path, key string, value []byte, exp int64) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	// A temporary file renamed into place: a reader sees the old value or the new one, never half of it.
	tmp, err := os.CreateTemp(filepath.Dir(path), "*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	b := make([]byte, 16, 16+len(key)+len(value))
	binary.BigEndian.PutUint64(b, uint64(exp))
	binary.BigEndian.PutUint64(b[8:], uint64(len(key)))
	b = append(append(b, key...), value...)
	_, err = tmp.Write(b)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func (f *FileStore) Get(_ context.Context, key string) ([]byte, error) {
	value, _, err := f.read(f.path(key), key)
	return value, err
}

func (f *FileStore) Put(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	var exp int64
	if ttl > 0 {
		exp = time.Now().Add(ttl).UnixMilli()
	}
	path := f.path(key)
	unlock, err := f.lock(ctx, path)
	if err != nil {
		return err
	}
	defer unlock()
	return f.write(path, key, value, exp)
}

func (f *FileStore) Delete(_ context.Context, key string) error {
	if err := os.Remove(f.path(key)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// Increment adds delta to the number at key under a lock that other processes respect too. A live key keeps
// its expiry.
func (f *FileStore) Increment(ctx context.Context, key string, delta int64) (int64, error) {
	path := f.path(key)
	unlock, err := f.lock(ctx, path)
	if err != nil {
		return 0, err
	}
	defer unlock()
	value, exp, err := f.read(path, key)
	if err != nil && !errors.Is(err, ErrMiss) {
		return 0, err
	}
	n, _ := strconv.ParseInt(string(value), 10, 64) // anything but a number counts as 0
	n += delta
	return n, f.write(path, key, []byte(strconv.FormatInt(n, 10)), exp)
}

// lock takes path's lock file, waiting for whoever holds it.
func (f *FileStore) lock(ctx context.Context, path string) (unlock func(), err error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	name := path + ".lock"
	for wait := time.Millisecond; ; wait = min(2*wait, 20*time.Millisecond) {
		l, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			_ = l.Close()
			return func() { _ = os.Remove(name) }, nil
		}
		// Windows reports a lock file that is being deleted as "access denied"
		if !errors.Is(err, fs.ErrExist) && !errors.Is(err, fs.ErrPermission) {
			return nil, err
		}
		info, serr := os.Stat(name)
		if serr == nil && time.Since(info.ModTime()) > fileLockStale {
			_ = os.Remove(name)
			continue
		}
		if serr != nil && !errors.Is(serr, fs.ErrNotExist) {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(wait):
		}
	}
}

// Flush deletes every entry. Files in Dir that aren't cache entries stay.
func (f *FileStore) Flush(ctx context.Context) error {
	_, err := f.sweep(ctx, func(string) bool { return true })
	return err
}

// PruneExpired deletes the entries that have expired and returns how many: reading an expired entry is a miss,
// but leaves its file.
func (f *FileStore) PruneExpired(ctx context.Context) (int, error) {
	now := time.Now().UnixMilli()
	return f.sweep(ctx, func(path string) bool {
		file, err := os.Open(path)
		if err != nil {
			return false
		}
		defer file.Close()
		var head [8]byte
		if _, err := file.Read(head[:]); err != nil {
			return false
		}
		exp := int64(binary.BigEndian.Uint64(head[:]))
		return exp > 0 && now >= exp
	})
}

func (f *FileStore) sweep(ctx context.Context, remove func(path string) bool) (int, error) {
	dirs, err := os.ReadDir(f.Dir)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	removed := 0
	for _, d := range dirs {
		if !d.IsDir() || len(d.Name()) != 2 {
			continue
		}
		if err := ctx.Err(); err != nil {
			return removed, err
		}
		files, err := os.ReadDir(filepath.Join(f.Dir, d.Name()))
		if err != nil {
			return removed, err
		}
		for _, e := range files {
			path := filepath.Join(f.Dir, d.Name(), e.Name())
			if !strings.HasSuffix(path, fileStoreExt) || len(e.Name()) != 2*sha256.Size+len(fileStoreExt) || !remove(path) {
				continue
			}
			if err := os.Remove(path); err == nil {
				removed++
			} else if !errors.Is(err, fs.ErrNotExist) {
				return removed, err
			}
		}
	}
	return removed, nil
}
