package dev

import (
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Ported from Lyn PHP's CI fixes (PHP 8.2's proc_open() forked first and reported a missing binary only as
// exit code 127): starting the app binary must fail at once with an error that names the path, whether
// the file is missing or not executable, instead of a bare exit code or a wait for the port.
func TestStartAppProcessNamesAMissingOrNonExecutableBinary(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "no-such-bin")
	notExec := filepath.Join(dir, "not-executable")
	if err := os.WriteFile(notExec, []byte("#!/bin/sh\nexit 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	bins := []string{missing}
	if runtime.GOOS != "windows" { // Windows has no executable bit
		bins = append(bins, notExec)
	}
	for _, bin := range bins {
		start := time.Now()
		cmd, err := startAppProcess(bin, dir, "127.0.0.1:1", nil, 5*time.Second)
		if err == nil {
			killProcesses(cmd)
			t.Fatalf("%s: started", bin)
		}
		if !strings.Contains(err.Error(), bin) {
			t.Errorf("error does not name the binary %s: %v", bin, err)
		}
		if d := time.Since(start); d > 2*time.Second {
			t.Errorf("%s: took %v to fail (waited for the port instead of failing to start)", bin, d)
		}
	}
}

// listenLocal reserves a loopback port for a Serve in a test. The listener goes to Serve
// (ServeOptions.Listener), so no other process can take the port between picking and binding it.
func listenLocal(t *testing.T) (net.Listener, int) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() }) // Serve closes it too; a second Close is harmless
	return ln, ln.Addr().(*net.TCPAddr).Port
}
