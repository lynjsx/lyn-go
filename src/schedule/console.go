package schedule

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/lynjsx/lyn-go/internal/activity"
	"github.com/lynjsx/lyn-go/lyn"
)

// The commands the app's binary runs as `./app schedule:work`; `lyn schedule:work` builds the app and does
// the same.
func init() {
	lyn.RegisterConsoleCommand("schedule:work", consoleWork)
	lyn.RegisterConsoleCommand("schedule:list", consoleList)
	lyn.RegisterConsoleCommand("schedule:run", consoleRun)
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func consoleList(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	asJSON := false
	for _, a := range args {
		if a == "--json" {
			asJSON = true
		}
	}
	tasks := Default.Tasks()
	if asJSON {
		type taskOut struct {
			Name        string `json:"name"`
			Expr        string `json:"expr"`
			Description string `json:"description,omitempty"`
			NoOverlap   bool   `json:"noOverlap"`
			LastError   string `json:"lastError,omitempty"`
			ConfigError string `json:"configError,omitempty"`
		}
		out := make([]taskOut, 0, len(tasks))
		for _, t := range tasks {
			_, lastError := t.Last()
			out = append(out, taskOut{
				Name:        t.Name,
				Expr:        t.Expr,
				Description: t.Description,
				NoOverlap:   t.NoOverlap,
				LastError:   lastError,
				ConfigError: errString(t.Err()),
			})
		}
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(out)
		return 0
	}
	if len(tasks) == 0 {
		fmt.Fprintln(stdout, "No scheduled tasks registered.")
		return 0
	}
	for _, t := range tasks {
		lock := ""
		if t.NoOverlap {
			lock = " [no-overlap]"
		}
		desc := ""
		if t.Description != "" {
			desc = " — " + t.Description
		}
		invalid := ""
		if err := t.Err(); err != nil {
			invalid = " [DISABLED: " + err.Error() + "]"
		}
		fmt.Fprintf(stdout, "  %-15s %-22s%s%s%s\n", t.Expr, t.Name, lock, desc, invalid)
	}
	return 0
}

func consoleRun(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 1 {
		if file, ok := strings.CutPrefix(args[0], "--studio="); ok {
			return runNow(ctx, file, stderr)
		}
	}
	fs := flag.NewFlagSet("schedule:run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	at := fs.String("at", "", "the minute to run, as RFC 3339 (default: now)")
	if err := fs.Parse(args); err != nil {
		return 1
	}
	now := time.Now()
	if *at != "" {
		t, err := time.Parse(time.RFC3339, *at)
		if err != nil {
			fmt.Fprintf(stderr, "Error: --at: %v\n", err)
			return 1
		}
		now = t.Local()
	}
	tasks := Default.Tasks()
	var dueNames []string
	for _, t := range tasks {
		if t.IsDue(now) {
			dueNames = append(dueNames, t.Name)
		}
	}
	if len(dueNames) == 0 {
		fmt.Fprintln(stdout, "No scheduled tasks are due.")
		return 0
	}
	errs := Default.RunDue(ctx, now)
	for _, name := range dueNames {
		if err, failed := errs[name]; failed {
			fmt.Fprintf(stderr, "[FAIL] %s: %v\n", name, err)
		} else {
			fmt.Fprintf(stdout, "[OK]   %s\n", name)
		}
	}
	if len(errs) > 0 {
		return 1
	}
	return 0
}

func consoleWork(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fmt.Fprintln(stdout, "Starting Lyn scheduler...")
	Default.run(ctx)
	return 0
}

// NowRequest is what Lyn Studio's Run now writes to the file it starts `schedule:run --studio=<file>` with, and
// NowResult what it finds there afterwards. A file, because what the task prints goes to the server's log.
type (
	NowRequest struct {
		ID    string `json:"id"`
		Cache string `json:"cache"` // the project's cache folder
	}
	NowResult struct {
		Status     string   `json:"status"` // ran, failed or skipped
		DurationMs *float64 `json:"durationMs"`
		Error      *string  `json:"error"`
		// The task holds its lock against overlapping. Without a status its process ended with it (Task.GiveBackLock).
		Locked bool `json:"locked,omitempty"`
	}
)

// runNow runs one task for Studio in this process of its own: a task that calls os.Exit or crashes doesn't take the
// server along, and a long one goes on when Studio has stopped waiting.
func runNow(ctx context.Context, file string, stderr io.Writer) int {
	var req NowRequest
	raw, err := os.ReadFile(file)
	if err == nil {
		err = json.Unmarshal(raw, &req)
	}
	if err != nil {
		fmt.Fprintf(stderr, "Error: --studio: %v\n", err)
		return 1
	}
	write := func(res NowResult) {
		// Not made again when Studio has stopped waiting and deleted it
		if f, err := os.OpenFile(file, os.O_WRONLY|os.O_TRUNC, 0); err == nil {
			_ = json.NewEncoder(f).Encode(res)
			_ = f.Close()
		}
	}
	answer := func(res NowResult) int {
		write(res)
		if res.Status == "failed" {
			return 1
		}
		return 0
	}
	refused := func(status, why string) int { return answer(NowResult{Status: status, Error: &why}) }

	activity.KeepIn(req.Cache)
	tasks := Default.Tasks()
	for i, t := range tasks {
		if activity.TaskID(i, t.Name) != req.ID {
			continue
		}
		_, key := t.keys()
		// One Run now of a task at a time, also of a task that may overlap: a second click is a mistake
		release, ok := activity.Once(req.Cache, key)
		if !ok {
			return refused("skipped", activity.StillRunning)
		}
		defer release() // (once more is harmless)
		started := time.Now()
		ran, err := t.runNow(ctx, func() { write(NowResult{Locked: true}) })
		release() // before Studio reads the answer, and somebody clicks again
		if !ran && err == nil {
			return refused("skipped", activity.StillRunning)
		}
		if !ran {
			return refused("failed", activity.Reason(err)) // the lock couldn't be asked for
		}
		last := activity.NewLastRun(started, err)
		return answer(NowResult{Status: last.Status, DurationMs: last.DurationMs, Error: last.Error})
	}
	return refused("failed", "`schedule:run` doesn't know this task: register it before the app's main reaches app.MustRun() or lyn.RunConsole()")
}
