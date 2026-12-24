//go:build !unix

package dev

import (
	"os/exec"
	"strconv"
)

// ownProcessGroup makes cmd's time limit end the processes that cmd started too (Windows: taskkill /T; it has no
// process groups to signal).
func ownProcessGroup(cmd *exec.Cmd) {
	cmd.Cancel = func() error {
		if exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(cmd.Process.Pid)).Run() == nil {
			return nil
		}
		return cmd.Process.Kill()
	}
}

func killProcessGroup(*exec.Cmd) {}
