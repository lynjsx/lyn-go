//go:build unix

package dev

import (
	"os/exec"
	"syscall"
)

// ownProcessGroup makes cmd the leader of a process group, which its time limit then ends as a whole: a demo may
// have started other processes, and killing only the demo would leave them running.
func ownProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
}

// killProcessGroup ends what cmd left behind after it exited.
func killProcessGroup(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}
