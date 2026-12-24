package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
)

// consoleHintAfter is how long an app may take to reach its console before runInApp explains what may be
// wrong (a variable for tests).
var consoleHintAfter = 20 * time.Second

// runInApp builds the app in --app (default: the current folder) and runs one of its console commands.
// Jobs, tasks, migrations and database drivers are registered by the app's own main, so only the app's
// binary knows them.
func runInApp(cmd string, args []string, stdout, stderr io.Writer) int {
	dir := "."
	pass := []string{cmd}
	for i := 0; i < len(args); i++ {
		if v, next, ok := parseFlagValue(args, i, "--app"); ok {
			dir = v
			i = next
			continue
		}
		pass = append(pass, args[i])
	}
	if cmd == "schedule:run" && len(pass) == 1 {
		// The minute cron started this command in, even when the build crosses into the next one.
		pass = append(pass, "--at="+time.Now().Format(time.RFC3339))
	}
	dir, err := appFolder(dir)
	absDir, aerr := filepath.Abs(dir)
	if err = errors.Join(err, aerr); err != nil {
		return failWith(stderr, err)
	}
	if _, err := os.Stat(filepath.Join(absDir, "go.mod")); err != nil {
		fmt.Fprintf(stderr, "Error: no go.mod in %s: run lyn %s in your app's folder, or pass --app=<folder>.\n", absDir, cmd)
		return 1
	}

	ctx, stop := newSignalContext()
	defer stop()
	work, bin, code := buildForConsole(ctx, absDir, stderr)
	if work != "" {
		defer os.RemoveAll(work)
	}
	if bin == "" {
		return code
	}

	spec, _ := json.Marshal(pass)
	ready := filepath.Join(work, "ready")
	c := exec.Command(bin)
	c.Dir = absDir
	c.Env = append(os.Environ(), lyn.EnvConsole+"="+string(spec), lyn.EnvConsoleReady+"="+ready)
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, stdout, stderr
	if err := c.Start(); err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	exited := make(chan error, 1)
	go func() { exited <- c.Wait() }()

	hint := time.NewTimer(consoleHintAfter)
	defer hint.Stop()
	done := ctx.Done()
	for {
		select {
		case err := <-exited:
			if _, serr := os.Stat(ready); serr != nil && err == nil {
				fmt.Fprintf(stderr, "Error: the app ended without running %s: its main must reach app.MustRun() (or call lyn.RunConsole()).\n", cmd)
				return 1
			}
			return exitCode(err, stderr)
		case <-done:
			done = nil
			// The app finishes the jobs it is running, then exits.
			if runtime.GOOS == "windows" || c.Process.Signal(syscall.SIGTERM) != nil {
				_ = c.Process.Kill()
			}
		case <-hint.C:
			if _, err := os.Stat(ready); err != nil {
				fmt.Fprintf(stderr, "Still waiting for the app to run %s. Its main must reach app.MustRun(), or call lyn.RunConsole() before it starts its own http.Server; and its go.mod needs a lyn-go with these commands (v%s or newer).\n", cmd, lyn.Version)
			}
		}
	}
}

// buildForConsole compiles the project into a folder of its own under .lyn-cache, so a running worker and
// a later build don't share a file. bin is empty when the build failed, with the exit code in code.
func buildForConsole(ctx context.Context, absDir string, stderr io.Writer) (work, bin string, code int) {
	res, err := safeCompileProject(absDir, true)
	if res != nil && len(res.Errors) > 0 {
		return "", "", PrintCheck(stderr, res, "text")
	}
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return "", "", 1
	}
	cache := filepath.Join(absDir, ".lyn-cache")
	if err := os.MkdirAll(cache, 0o755); err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return "", "", 1
	}
	if work, err = os.MkdirTemp(cache, "console-"); err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return "", "", 1
	}
	bin = filepath.Join(work, "app")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	buildArgs := []string{"build"}
	if res.OverlayPath != "" {
		buildArgs = append(buildArgs, "-overlay="+res.OverlayPath)
	}
	c := exec.CommandContext(ctx, "go", append(buildArgs, "-o", bin, ".")...)
	c.Dir = absDir
	if out, err := c.CombinedOutput(); err != nil {
		fmt.Fprintf(stderr, "go build failed: %v\n%s\n", err, strings.TrimSpace(string(out)))
		return work, "", 1
	}
	return work, bin, 0
}

// exitCode turns the app's exit into this command's: its own code, or 1 when a signal ended it.
func exitCode(err error, stderr io.Writer) int {
	var ee *exec.ExitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &ee) && ee.ExitCode() >= 0:
		return ee.ExitCode()
	}
	fmt.Fprintf(stderr, "Error: %v\n", err)
	return 1
}
