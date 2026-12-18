package schedule

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"time"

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
			out = append(out, taskOut{
				Name:        t.Name,
				Expr:        t.Expr,
				Description: t.Description,
				NoOverlap:   t.NoOverlap,
				LastError:   t.LastError,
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
