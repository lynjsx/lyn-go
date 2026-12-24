//go:build unix

package dev

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// What a demo started ends with it, whether the demo ran out of time or finished.
func TestDemoStepsEndTheirProcesses(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for mode, timeout := range map[string]time.Duration{"parent": 2 * time.Second, "leave": time.Minute} {
		dir := t.TempDir()
		start := time.Now()
		_, err := runDemoStep(context.Background(), timeout, dir, pickEnv(demoEnvNames, "LYN_TEST_DEMO="+mode), self, "-test.run=TestDemoChild")
		if mode == "parent" && (err == nil || !strings.Contains(err.Error(), "longer than")) {
			t.Errorf("%s: %v", mode, err)
		}
		if mode == "leave" && err != nil {
			t.Errorf("%s: %v", mode, err)
		}
		if time.Since(start) > 30*time.Second {
			t.Errorf("%s took %s", mode, time.Since(start))
		}
		b, err := os.ReadFile(filepath.Join(dir, "pid"))
		if err != nil {
			t.Fatalf("%s started nothing: %v", mode, err)
		}
		pid, _ := strconv.Atoi(string(b))
		gone := false
		for i := 0; i < 100 && !gone; i++ {
			if gone = syscall.Kill(pid, 0) != nil; !gone {
				time.Sleep(50 * time.Millisecond)
			}
		}
		if !gone {
			t.Errorf("%s: the process that the demo started (%d) is still running", mode, pid)
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
}
