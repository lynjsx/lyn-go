package lyn

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConsoleCommandsReplaceTheWebServer(t *testing.T) {
	oldEnv, oldReady, oldExit, oldArgv := consoleEnv, consoleReady, consoleExit, consoleArgv
	defer func() { consoleEnv, consoleReady, consoleExit, consoleArgv = oldEnv, oldReady, oldExit, oldArgv }()
	var got []string
	RegisterConsoleCommand("test:hello", func(ctx context.Context, args []string, stdout, stderr io.Writer) int {
		got = args
		return 3
	})
	defer delete(consoleCommands, "test:hello")
	type exited int
	consoleExit = func(code int) { panic(exited(code)) }
	start := func() (code any) {
		defer func() { code = recover() }()
		NewApp().MustRun()
		return nil
	}

	// ./app test:hello a b
	consoleArgv = func() []string { return []string{"test:hello", "a", "b"} }
	if !InConsole() {
		t.Fatal("a registered command in the arguments is a console process")
	}
	if code := start(); code != any(exited(3)) || fmt.Sprint(got) != "[a b]" {
		t.Fatalf("exit %v, args %v", code, got)
	}
	// Arguments an app uses for itself are left to the app
	for _, argv := range [][]string{nil, {"worker"}, {"--port=1"}} {
		consoleArgv = func() []string { return argv }
		if InConsole() {
			t.Fatalf("%v is not a console command", argv)
		}
		RunConsole() // returns
	}
	// What the lyn CLI passes
	consoleReady = filepath.Join(t.TempDir(), "ready")
	consoleEnv = []string{"test:nope"}
	if code := start(); code != any(exited(1)) {
		t.Fatalf("unknown command: exit %v", code)
	}
	consoleEnv = []string{"schedule:list"}
	if code := start(); code != any(exited(0)) {
		t.Fatalf("an app without the scheduler has no tasks, which is no mistake: exit %v", code)
	}
	if _, err := os.Stat(consoleReady); err != nil {
		t.Fatal("the CLI must learn that the app reached its console:", err)
	}
	if msg := unknownConsoleCommand("queue:work"); !strings.Contains(msg, "src/queue") {
		t.Fatal(msg)
	}
	if msg := unknownConsoleCommand("test:nope"); !strings.Contains(msg, "test:hello") {
		t.Fatal(msg)
	}
}

func TestConsoleEnvironmentIsReadOnceAndNotInherited(t *testing.T) {
	t.Setenv(EnvConsole, `["queue:work","--queue=a b"]`)
	t.Setenv(EnvConsoleReady, "/tmp/x")
	args, ready := takeConsoleEnv()
	if len(args) != 2 || args[1] != "--queue=a b" || ready != "/tmp/x" {
		t.Fatalf("%q %q", args, ready)
	}
	if os.Getenv(EnvConsole) != "" || os.Getenv(EnvConsoleReady) != "" {
		t.Fatal("programs the app starts must not inherit the command")
	}
	for _, bad := range []string{"queue:work", "[]"} {
		t.Setenv(EnvConsole, bad)
		if args, _ := takeConsoleEnv(); args != nil {
			t.Fatalf("%s: %v", bad, args)
		}
	}
}
