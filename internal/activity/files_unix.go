//go:build unix

package activity

import (
	"io"
	"os"
	"syscall"
	"time"
)

// private reports whether dir is a folder of this account's (not a link) that no other account can write to.
func private(dir string) bool {
	fi, err := os.Lstat(dir)
	if err != nil || !fi.IsDir() || fi.Mode().Perm()&0o022 != 0 {
		return false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Geteuid()
}

// createLocked makes file, which must not be there, and locks it. The lock ends with the process at the latest;
// programs that it starts don't get the file (O_CLOEXEC, as with every file Go opens).
func createLocked(file string) (*os.File, error) {
	f, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	for try := 0; ; try++ {
		if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
			return f, nil
		}
		if try == 20 {
			break
		}
		time.Sleep(time.Millisecond) // (Studio looks at the file just now: lockHeld)
	}
	_ = f.Close()
	_ = os.Remove(file)
	return nil, err
}

// openLocked opens or makes file and locks it, or fails at once when somebody else has it.
func openLocked(file string) (*os.File, error) {
	f, err := os.OpenFile(file, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

// lockHeld reports whether a process has file locked, and what is in it when none has.
func lockHeld(file string) (held bool, text []byte, err error) {
	f, err := os.OpenFile(file, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return false, nil, err
	}
	defer f.Close()
	if syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB) != nil {
		return true, nil, nil
	}
	if text, err = io.ReadAll(io.LimitReader(f, maxMark)); err != nil {
		return false, nil, err
	}
	if _, err := os.Lstat(file); err != nil { // taken away between opening and locking it
		return false, nil, err
	}
	return false, text, nil
}
