package lyn

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"sort"
	"strings"
	"sync"
	"syscall"
)

// Environment the `lyn` CLI uses to start an app for one command instead of its web server.
const (
	// EnvConsole holds the command and its arguments as a JSON array: ["queue:work","--queue=emails"].
	EnvConsole = "LYN_CONSOLE"
	// EnvConsoleReady names a file RunConsole creates, so the CLI knows the app understood EnvConsole.
	EnvConsoleReady = "LYN_CONSOLE_READY"
)

// ConsoleFunc runs a console command with its arguments and returns the process exit code. ctx is
// canceled on Ctrl+C and SIGTERM.
type ConsoleFunc func(ctx context.Context, args []string, stdout, stderr io.Writer) int

var (
	consoleMu       sync.RWMutex
	consoleCommands = map[string]ConsoleFunc{}

	consoleEnv, consoleReady = takeConsoleEnv()

	consoleExit = os.Exit // a variable for tests
	consoleArgv = func() []string { return os.Args[1:] }
)

// consolePackages names the package that brings each family of built-in commands.
var consolePackages = map[string]string{"queue": "queue", "schedule": "schedule", "migrate": "db", "db": "db"}

// takeConsoleEnv reads the CLI's environment once and removes it, so programs the app starts (which may
// be Lyn apps too) don't inherit it.
func takeConsoleEnv() (args []string, ready string) {
	raw := os.Getenv(EnvConsole)
	ready = os.Getenv(EnvConsoleReady)
	_ = os.Unsetenv(EnvConsole)
	_ = os.Unsetenv(EnvConsoleReady)
	if raw == "" {
		return nil, ""
	}
	if err := json.Unmarshal([]byte(raw), &args); err != nil || len(args) == 0 {
		log.Printf("lyn: ignoring %s: it must be a JSON array with a command", EnvConsole)
		return nil, ""
	}
	return args, ready
}

// RegisterConsoleCommand adds a command that the app's own binary can run instead of its web server:
//
//	./app queue:work --queue=emails
//
// Call it from an init function. Importing src/queue, src/schedule and src/db registers queue:*,
// schedule:* and migrate*; the `lyn` commands of the same names build the app and run it this way.
func RegisterConsoleCommand(name string, run ConsoleFunc) {
	consoleMu.Lock()
	defer consoleMu.Unlock()
	consoleCommands[name] = run
}

// ConsoleCommands lists the registered command names, sorted.
func ConsoleCommands() []string {
	consoleMu.RLock()
	defer consoleMu.RUnlock()
	out := make([]string, 0, len(consoleCommands))
	for name := range consoleCommands {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// RunConsoleCommand runs a registered command in this process. ok is false when there is no such command.
func RunConsoleCommand(ctx context.Context, name string, args []string, stdout, stderr io.Writer) (code int, ok bool) {
	consoleMu.RLock()
	run := consoleCommands[name]
	consoleMu.RUnlock()
	if run == nil {
		return 1, false
	}
	return run(ctx, args, stdout, stderr), true
}

// ConsoleArgs returns the command this process was started for and its arguments, or nil when it is a
// web server (or any other program).
func ConsoleArgs() []string {
	if len(consoleEnv) > 0 {
		return consoleEnv
	}
	argv := consoleArgv()
	if len(argv) == 0 {
		return nil
	}
	consoleMu.RLock()
	defer consoleMu.RUnlock()
	if consoleCommands[argv[0]] == nil {
		return nil
	}
	return argv
}

// InConsole reports whether this process runs a console command (queue:work, schedule:run, migrate...)
// instead of the web server. Use it to skip work in main that only the server needs.
func InConsole() bool { return len(ConsoleArgs()) > 0 }

// RunConsole runs the console command this process was started for, then exits with its code. It returns
// at once in a process that should serve the web. App.MustRun and App.ListenAndServe call it; call it
// yourself, after registering jobs, tasks and databases, when you start your own http.Server.
func RunConsole() {
	args := ConsoleArgs()
	if len(args) == 0 {
		return
	}
	if consoleReady != "" {
		if f, err := os.Create(consoleReady); err == nil {
			_ = f.Close()
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code, ok := RunConsoleCommand(ctx, args[0], args[1:], os.Stdout, os.Stderr)
	stop()
	if !ok {
		if none := emptyList(args); none != "" {
			fmt.Println(none)
			code = 0
		} else {
			fmt.Fprintln(os.Stderr, unknownConsoleCommand(args[0]))
		}
	}
	consoleExit(code)
}

// emptyList answers a command that lists tasks or jobs, in an app that doesn't import the package which has them.
func emptyList(args []string) string {
	none := map[string]string{"schedule:list": "No scheduled tasks.", "queue:failed": "No failed jobs."}[args[0]]
	if none != "" && len(args) > 1 && args[1] == "--json" {
		return "[]"
	}
	return none
}

func unknownConsoleCommand(name string) string {
	family, _, _ := strings.Cut(name, ":")
	if pkg, ok := consolePackages[family]; ok {
		return fmt.Sprintf("Error: this app has no %s command, because nothing in it imports github.com/lynjsx/lyn-go/src/%s.", name, pkg)
	}
	return fmt.Sprintf("Error: this app has no %s command. It has: %s", name, strings.Join(ConsoleCommands(), ", "))
}
