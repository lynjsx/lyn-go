package lyn

import (
	"fmt"
	"os"
	"os/exec"
	"testing"
	"time"
)

// An app started by `lyn serve` ends when the pipe from it closes, and not before. Without the variable it
// doesn't look at its standard input.
func TestAppEndsWithLynServe(t *testing.T) {
	if os.Getenv("LYN_TEST_DEV_CHILD") == "1" {
		NewApp()
		fmt.Println("started", os.Getenv(envDevParent))
		time.Sleep(time.Minute)
		return
	}
	for _, watched := range []bool{true, false} {
		t.Run(fmt.Sprintf("watched=%v", watched), func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestAppEndsWithLynServe$")
			cmd.Env = append(os.Environ(), "LYN_TEST_DEV_CHILD=1")
			if watched {
				cmd.Env = append(cmd.Env, envDevParent+"=stdin")
			}
			stdin, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			stdout, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			line := make([]byte, 64)
			n, _ := stdout.Read(line) // the app is up
			if got := string(line[:n]); got != "started \n" {
				t.Fatalf("child printed %q", got)
			}
			exited := make(chan error, 1)
			go func() { exited <- cmd.Wait() }()
			defer func() { _ = cmd.Process.Kill() }()
			select {
			case err := <-exited:
				t.Fatalf("ended while lyn serve was running: %v", err)
			case <-time.After(200 * time.Millisecond):
			}
			_ = stdin.Close()
			if watched {
				select {
				case err := <-exited:
					if err != nil {
						t.Fatal(err)
					}
				case <-time.After(20 * time.Second):
					t.Fatal("still running after lyn serve ended")
				}
				return
			}
			select {
			case err := <-exited:
				t.Fatalf("an app on its own ended with its standard input: %v", err)
			case <-time.After(300 * time.Millisecond):
			}
		})
	}
}
