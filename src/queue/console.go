package queue

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"strings"
	"sync"

	"github.com/lynjsx/lyn-go/lyn"
)

// The commands the app's binary runs as `./app queue:work`; `lyn queue:work` builds the app and does the same.
func init() {
	lyn.RegisterConsoleCommand("queue:work", consoleWork)
	lyn.RegisterConsoleCommand("queue:status", consoleStatus)
	lyn.RegisterConsoleCommand("queue:failed", consoleFailed)
	lyn.RegisterConsoleCommand("queue:retry", consoleRetry)
}

func consoleStatus(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	asJSON := false
	for _, a := range args {
		if a == "--json" {
			asJSON = true
		}
	}
	noteProcessLocal(stderr)
	if _, err := Default.Driver().Pending(ctx); err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	stats := Default.Stats(ctx)
	if asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(stats)
		return 0
	}
	fmt.Fprintln(stdout, "Lyn Queue Status:")
	fmt.Fprintf(stdout, "  Pending:          %d\n", stats.Pending)
	fmt.Fprintf(stdout, "  Delayed:          %d\n", stats.Delayed)
	fmt.Fprintf(stdout, "  Failed:           %d\n", stats.Failed)
	fmt.Fprintf(stdout, "  Tracked Progress: %d\n", stats.TrackedProgress)
	return 0
}

func consoleFailed(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	asJSON := false
	for _, a := range args {
		if a == "--json" {
			asJSON = true
		}
	}
	noteProcessLocal(stderr)
	failed, err := Default.Driver().Failed(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	if asJSON {
		if failed == nil {
			failed = []FailedJob{}
		}
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(failed)
		return 0
	}
	if len(failed) == 0 {
		fmt.Fprintln(stdout, "No failed jobs.")
		return 0
	}
	for _, f := range failed {
		fmt.Fprintf(stdout, "  %-20s [%-10s] %-24s %s\n", f.ID, f.Queue, f.Name, f.Error)
	}
	return 0
}

func consoleRetry(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	retryAll := false
	targetID := ""
	for _, a := range args {
		if a == "--all" || a == "all" {
			retryAll = true
		} else if !strings.HasPrefix(a, "-") && targetID == "" {
			targetID = a
		}
	}
	if !retryAll && targetID == "" {
		fmt.Fprintln(stderr, "Usage: lyn queue:retry [--all|<id>]")
		return 1
	}

	drv := Default.Driver()
	if retryAll {
		failed, err := drv.Failed(ctx)
		if err != nil {
			fmt.Fprintf(stderr, "Error: %v\n", err)
			return 1
		}
		count, code := 0, 0
		for _, fj := range failed {
			if err := drv.RetryFailed(ctx, fj.ID); err != nil { // the others go back all the same
				fmt.Fprintf(stderr, "Error retrying %s: %v\n", fj.ID, err)
				code = 1
				continue
			}
			count++
		}
		fmt.Fprintf(stdout, "Re-queued %d failed job(s).\n", count)
		return code
	}

	if err := drv.RetryFailed(ctx, targetID); err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "Re-queued failed job %s.\n", targetID)
	return 0
}

func consoleWork(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("queue:work", flag.ContinueOnError)
	fs.SetOutput(stderr)
	queueArg := fs.String("queue", "default", "comma-separated queues; earlier ones first")
	concurrency := fs.Int("concurrency", 1, "jobs to run at the same time")
	stopWhenEmpty := fs.Bool("stop-when-empty", false, "exit when no job is due")
	if err := fs.Parse(args); err != nil {
		return 1
	}
	noteProcessLocal(stderr)

	var queues []string
	for _, part := range strings.Split(*queueArg, ",") {
		if q := strings.TrimSpace(part); q != "" {
			queues = append(queues, q)
		}
	}
	if len(queues) == 0 {
		queues = []string{"default"}
	}

	if *stopWhenEmpty {
		processed, code := 0, 0
		var ends sync.WaitGroup // of jobs whose end the queue didn't take yet: they get a last try
		ctx, stop := context.WithCancel(context.WithValue(ctx, workerCtxKey{}, &ends))
		defer ends.Wait()
		defer stop()
		for didWork := true; didWork && ctx.Err() == nil; {
			didWork = false
			for _, q := range queues {
				ok, err := Default.ProcessNext(ctx, q)
				switch {
				case ok && err != nil:
					fmt.Fprintf(stderr, "[queue:%s] job error: %v\n", q, err)
				case err != nil:
					fmt.Fprintf(stderr, "[queue:%s] %v\n", q, err)
					code = 1
				}
				if ok {
					processed++
					didWork = true
					break // earlier queues go first
				}
			}
		}
		fmt.Fprintf(stdout, "Processed %d job(s) on queue(s): %s.\n", processed, strings.Join(queues, ","))
		return code
	}

	if *concurrency < 1 {
		*concurrency = 1
	}
	fmt.Fprintf(stdout, "Starting Lyn queue worker on queue(s): %s...\n", strings.Join(queues, ","))
	w := &Worker{Queues: queues, Concurrency: *concurrency}
	w.run(ctx)
	return 0
}

// noteProcessLocal warns when jobs dispatched by the web server can't reach this process.
func noteProcessLocal(stderr io.Writer) {
	switch Default.Driver().(type) {
	case *MemoryDriver, *SyncDriver:
		fmt.Fprintln(stderr, "Note: this app's queue keeps jobs in the memory of the process that dispatched them, so this command can't see the web server's jobs. Use queue.UseDriver(queue.NewDatabaseDriver(conn)).")
	}
}
