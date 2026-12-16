package dev

import (
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// listenerHelperSrc is a stand-in for an app binary: it listens on LYN_ADDR until killed. With
// HELPER_FAIL_ONCE set to a file path it first fails like a bind to a taken port (once, then the
// file exists); with HELPER_CRASH it exits at once without listening.
const listenerHelperSrc = `package main

import (
	"fmt"
	"net"
	"os"
)

func main() {
	addr := os.Getenv("LYN_ADDR")
	if os.Getenv("HELPER_CRASH") != "" {
		fmt.Fprintln(os.Stderr, "boom: config missing")
		os.Exit(2)
	}
	if marker := os.Getenv("HELPER_FAIL_ONCE"); marker != "" {
		if _, err := os.Stat(marker); err != nil {
			_ = os.WriteFile(marker, nil, 0o644)
			fmt.Fprintf(os.Stderr, "listen tcp %s: bind: address already in use\n", addr)
			os.Exit(1)
		}
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		_ = c.Close()
	}
}
`

// listenerHelper builds listenerHelperSrc into a temporary directory (the go build cache makes the
// later builds cheap).
func listenerHelper(t *testing.T) string {
	t.Helper()
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go toolchain not found")
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "main.go")
	if err := os.WriteFile(src, []byte(listenerHelperSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "helper")
	cmd := exec.Command(goBin, "build", "-o", bin, src)
	cmd.Env = append(os.Environ(), "GOFLAGS=", "GOWORK=off")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build helper: %v\n%s", err, out)
	}
	return bin
}

// pickPortsFirst makes pickFreePort return ports first, then free ports again.
func pickPortsFirst(t *testing.T, ports ...int) {
	t.Helper()
	orig := pickFreePort
	var mu sync.Mutex
	pickFreePort = func() (int, error) {
		mu.Lock()
		defer mu.Unlock()
		if len(ports) > 0 {
			p := ports[0]
			ports = ports[1:]
			return p, nil
		}
		return orig()
	}
	t.Cleanup(func() { pickFreePort = orig })
}

// Regression (CI, Go 1.24): a split worker was given a port another process had bound in the meantime,
// failed with "bind: address already in use", and the dev server waited out the full timeout and gave
// up. Now the worker is started again on a fresh port, and the gateway is pointed at the port it got.
func TestSplitWorkerComesUpWhenItsFirstPortIsTaken(t *testing.T) {
	bin := listenerHelper(t)
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()
	takenPort := occupied.Addr().(*net.TCPAddr).Port
	pickPortsFirst(t, takenPort)

	gwEnv, specs := buildSplitEnv([]string{"billing"}, 2, 0, "secret")
	workers, urls, err := startSplitWorkers(bin, t.TempDir(), specs, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer killProcesses(workers...)
	if len(workers) != 2 || len(urls["billing"]) != 2 {
		t.Fatalf("workers %d, urls %v", len(workers), urls)
	}
	for _, u := range urls["billing"] {
		addr := strings.TrimSuffix(strings.TrimPrefix(u, "http://"), "/_lyn/rpc")
		if strings.HasSuffix(addr, ":"+strconv.Itoa(takenPort)) {
			t.Fatalf("a worker was handed the taken port: %v", urls)
		}
		if !portInUse(addr) {
			t.Fatalf("worker at %s is not listening", addr)
		}
	}
	env := strings.Join(withSplitServices(gwEnv, urls), "\n")
	for _, u := range urls["billing"] {
		if !strings.Contains(env, u) {
			t.Fatalf("gateway env lacks %s:\n%s", u, env)
		}
	}
	if strings.Contains(env, ":8081") || strings.Contains(env, ":8082") {
		t.Fatalf("gateway env still has the plan's placeholder ports:\n%s", env)
	}
}

// A child that loses the race for its port after the check (it exits with the bind error) is started
// again on a fresh port, at once rather than after the timeout.
func TestStartOnFreePortRetriesAfterABindFailure(t *testing.T) {
	bin := listenerHelper(t)
	marker := filepath.Join(t.TempDir(), "failed-once")
	start := time.Now()
	cmd, addr, err := startOnFreePort(bin, t.TempDir(), func(addr string) []string {
		return []string{"LYN_ADDR=" + addr, "HELPER_FAIL_ONCE=" + marker}
	}, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer killProcesses(cmd)
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("the first attempt did not fail")
	}
	if !portInUse(addr) {
		t.Fatalf("child at %s is not listening", addr)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("took %v: waited for the timeout instead of retrying", d)
	}
}

// A child that exits without listening for another reason fails at once, without retries.
func TestStartAppProcessFailsFastWhenTheChildExits(t *testing.T) {
	bin := listenerHelper(t)
	var attempts int
	start := time.Now()
	_, _, err := startOnFreePort(bin, t.TempDir(), func(addr string) []string {
		attempts++
		return []string{"LYN_ADDR=" + addr, "HELPER_CRASH=1"}
	}, 10*time.Second)
	if !errors.Is(err, errChildExited) {
		t.Fatalf("err = %v, want errChildExited", err)
	}
	if attempts != 1 {
		t.Fatalf("%d attempts for a crash that has nothing to do with the port, want 1", attempts)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("took %v to report a child that exited at once", d)
	}
}
