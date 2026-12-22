package activity

import (
	"errors"
	"os"
	"syscall"
)

// private: on Windows the project's folder has the owner's own rights already, and files have no owner or mode here.
func private(dir string) bool {
	fi, err := os.Lstat(dir)
	return err == nil && fi.IsDir()
}

// On Windows a file that is opened without sharing is its own lock: nobody else can open it, and the system closes it
// when the process ends.

func createLocked(file string) (*os.File, error) { return exclusive(file, syscall.CREATE_NEW) }

func openLocked(file string) (*os.File, error) { return exclusive(file, syscall.OPEN_ALWAYS) }

func exclusive(file string, how uint32) (*os.File, error) {
	name, err := syscall.UTF16PtrFromString(file)
	if err != nil {
		return nil, err
	}
	h, err := syscall.CreateFile(name, syscall.GENERIC_READ|syscall.GENERIC_WRITE, 0, nil, how, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(h), file), nil
}

const errorSharingViolation = syscall.Errno(32)

// lockHeld reports whether a process has file open, and the file's size when none has.
func lockHeld(file string) (held bool, size int64, err error) {
	f, err := exclusive(file, syscall.OPEN_EXISTING)
	if errors.Is(err, errorSharingViolation) {
		return true, 0, nil
	}
	if err != nil {
		return false, 0, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return false, 0, err
	}
	return false, fi.Size(), nil
}
