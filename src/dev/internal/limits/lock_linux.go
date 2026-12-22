package limits

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"syscall"
	"unsafe"
)

func lock() error {
	m, ok := machines[runtime.GOARCH]
	if !ok {
		return errors.New("there is no filter for " + runtime.GOARCH + " processors")
	}
	ops := m.filter(uint32(os.Getpid()))
	program := struct { // struct sock_fprog
		length uint16
		filter *instruction
	}{uint16(len(ops)), &ops[0]}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	const noNewPrivs, setFilter, allThreads = 38, 1, 1
	if _, _, errno := syscall.RawSyscall6(syscall.SYS_PRCTL, noNewPrivs, 1, 0, 0, 0, 0); errno != 0 {
		return fmt.Errorf("prctl: %w", errno)
	}
	if r, _, errno := syscall.RawSyscall(m.seccomp, setFilter, allThreads, uintptr(unsafe.Pointer(&program))); errno != 0 {
		return fmt.Errorf("seccomp: %w", errno)
	} else if r != 0 {
		return fmt.Errorf("seccomp: thread %d can't have the filter", r)
	}
	// A last look: whether opening a folder that everybody may open is refused now
	f, err := os.Open("/")
	if err == nil {
		_ = f.Close()
		return errors.New("the filter does nothing")
	}
	if !errors.Is(err, syscall.EPERM) {
		return err
	}
	return nil
}
