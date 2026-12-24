package cli

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// makeConsoleApp writes an app whose jobs live in files, so a second process can see them. Its main starts
// a worker and a scheduler of its own next to the web server, as docs/queue.md shows.
func makeConsoleApp(t *testing.T, mainBody string) string {
	t.Helper()
	dir := t.TempDir()
	if err := ScaffoldApp(dir, "minimal"); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"jobs/jobs.go": `package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/lynjsx/lyn-go/src/queue"
	"github.com/lynjsx/lyn-go/src/schedule"
)

type Greet struct{ Name string }

// Files keeps each job in jobs-data/<state>-<id>.json.
type Files struct{}

func list(state string) (out []string) {
	out, _ = filepath.Glob("jobs-data/" + state + "-*.json")
	return out
}
func write(state, id string, v any) error {
	b, _ := json.Marshal(v)
	_ = os.MkdirAll("jobs-data", 0o755)
	return os.WriteFile("jobs-data/"+state+"-"+id+".json", b, 0o644)
}
func (Files) Push(_ context.Context, e queue.Envelope) error { return write("pending", e.ID, e) }
func (Files) Pop(_ context.Context, q string) (*queue.Envelope, error) {
	for _, f := range list("pending") {
		var e queue.Envelope
		b, _ := os.ReadFile(f)
		if json.Unmarshal(b, &e) == nil && e.Queue == q && !e.AvailableAt.After(time.Now()) {
			return &e, os.Remove(f)
		}
	}
	return nil, nil
}
func (Files) Fail(_ context.Context, e queue.Envelope, err error) error { return write("failed", e.ID, e) }
func (Files) Pending(context.Context) (out []queue.Envelope, err error) {
	for _, f := range list("pending") {
		var e queue.Envelope
		b, _ := os.ReadFile(f)
		_ = json.Unmarshal(b, &e)
		out = append(out, e)
	}
	return out, nil
}
func (Files) Failed(context.Context) (out []queue.FailedJob, err error) {
	for _, f := range list("failed") {
		out = append(out, queue.FailedJob{Envelope: queue.Envelope{ID: strings.TrimSuffix(strings.TrimPrefix(filepath.Base(f), "failed-"), ".json")}})
	}
	return out, nil
}
func (Files) RetryFailed(_ context.Context, id string) error {
	return os.Rename("jobs-data/failed-"+id+".json", "jobs-data/pending-"+id+".json")
}

func init() {
	queue.UseDriver(Files{})
	queue.Register("greet", func(_ context.Context, j Greet) error {
		if j.Name == "" {
			return errors.New("nobody to greet")
		}
		fmt.Println("Hello,", j.Name)
		if j.Name == "slow" {
			time.Sleep(300 * time.Millisecond)
			fmt.Println("slow job finished")
		}
		return nil
	})
	schedule.Default.Call("tick", func(context.Context) error { fmt.Println("tick ran"); return nil }).EveryMinute()
	schedule.Default.Call("yearly", func(context.Context) error { fmt.Println("yearly ran"); return nil }).Cron("0 6 1 1 *")
}
`,
		"main.go": `package main

import (
	"context"
	"fmt"
	"os"

	"` + sanitizeModName(filepath.Base(dir)) + `/jobs"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/queue"
	"github.com/lynjsx/lyn-go/src/schedule"
)

var _ = fmt.Sprint
var _ = jobs.Greet{}

func main() {
	ctx := context.Background()
	if name, ok := os.LookupEnv("GREET"); ok {
		_, _ = queue.Dispatch(ctx, jobs.Greet{Name: name}, queue.OnQueue("hi"), queue.WithMaxTries(1))
	}
	app := lyn.FromConfig("lyn.json")
	go (&queue.Worker{Queues: []string{"hi"}}).Start(ctx)
	go schedule.Default.Start(ctx)
	` + mainBody + `
}
`,
	}
	for name, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestQueueAndScheduleCommandsRunTheAppsOwnJobs(t *testing.T) {
	dir := makeConsoleApp(t, "app.MustRun()")
	run := func(args ...string) (int, string, string) {
		t.Helper()
		var out, errBuf bytes.Buffer
		code := Run(append(args, "--app="+dir), &out, &errBuf)
		return code, out.String(), errBuf.String()
	}

	if code, out, errs := run("schedule:list"); code != 0 || !strings.Contains(out, "tick") || !strings.Contains(out, "yearly") {
		t.Fatalf("schedule:list: %d %q %q", code, out, errs)
	}
	if code, out, errs := run("schedule:run"); code != 0 || strings.Count(out, "tick ran") != 1 || strings.Contains(out, "yearly ran") {
		t.Fatalf("schedule:run: %d %q %q", code, out, errs)
	}
	if code, out, _ := run("schedule:run", "--at=2027-01-01T06:00:00"+time.Date(2027, 1, 1, 6, 0, 0, 0, time.Local).Format("Z07:00")); code != 0 || !strings.Contains(out, "yearly ran") {
		t.Fatalf("schedule:run --at: %d %q", code, out)
	}

	// The worker in main must not take the job while queue:status looks
	t.Setenv("GREET", "Ada")
	if code, out, errs := run("queue:status"); code != 0 || !strings.Contains(out, "Pending:          1") || strings.Contains(out, "Hello") {
		t.Fatalf("queue:status: %d %q %q", code, out, errs)
	}
	os.Unsetenv("GREET")
	if code, out, errs := run("queue:work", "--queue=hi", "--stop-when-empty"); code != 0 || !strings.Contains(out, "Hello, Ada") || !strings.Contains(out, "Processed 1 job(s)") {
		t.Fatalf("queue:work: %d %q %q", code, out, errs)
	}
	t.Setenv("GREET", "")
	if code, _, errs := run("queue:work", "--queue", "hi", "--stop-when-empty"); code != 0 || !strings.Contains(errs, "nobody to greet") {
		t.Fatalf("queue:work with a failing job: %d %q", code, errs)
	}
	os.Unsetenv("GREET")
	if _, out, _ := run("queue:failed"); !strings.Contains(out, "job_") {
		t.Fatalf("queue:failed: %q", out)
	}
	if code, out, _ := run("queue:retry", "--all"); code != 0 || !strings.Contains(out, "Re-queued 1") {
		t.Fatalf("queue:retry: %d %q", code, out)
	}
	if code, _, _ := run("queue:retry"); code != 1 {
		t.Fatalf("queue:retry without an id should return the app's exit code 1, got %d", code)
	}
	if code, _, errs := run("migrate"); code != 1 || !strings.Contains(errs, "no database connection") {
		t.Fatalf("migrate without a database: %d %q", code, errs)
	}

	// The built binary has the same commands, without the lyn CLI
	bin := filepath.Join(dir, "dist", "app")
	var out, errBuf bytes.Buffer
	if code := Run([]string{"build", dir, "--out=" + bin}, &out, &errBuf); code != 0 {
		t.Fatal(errBuf.String())
	}
	c := exec.Command(bin, "schedule:list", "--json")
	c.Dir = dir
	if b, err := c.Output(); err != nil || !strings.Contains(string(b), `"tick"`) {
		t.Fatalf("./app schedule:list: %v %s", err, b)
	}

	if left, _ := filepath.Glob(filepath.Join(dir, ".lyn-cache", "console-*")); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

func TestQueueWorkFinishesTheJobWhenStopped(t *testing.T) {
	dir := makeConsoleApp(t, "app.MustRun()")
	t.Setenv("GREET", "slow")
	out := &lockedBuffer{}
	ctx, cancel := context.WithCancel(context.Background())
	orig := newSignalContext
	newSignalContext = func() (context.Context, context.CancelFunc) { return ctx, func() {} }
	defer func() { newSignalContext = orig; cancel() }()
	done := make(chan int, 1)
	go func() { done <- Run([]string{"queue:work", "--queue=hi", "--app", dir}, out, out) }()
	for deadline := time.Now().Add(60 * time.Second); !strings.Contains(out.String(), "Hello, slow"); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the worker never ran the job: %s", out.String())
		}
	}
	cancel()
	if code := <-done; code != 0 || !strings.Contains(out.String(), "slow job finished") {
		t.Fatalf("stopped worker: %d %s", code, out.String())
	}
}

func TestConsoleCommandsExplainWhatIsWrong(t *testing.T) {
	var out, errBuf bytes.Buffer
	if code := Run([]string{"queue:work", "--app=" + t.TempDir()}, &out, &errBuf); code != 1 || !strings.Contains(errBuf.String(), "There is no lyn.json in ") {
		t.Fatalf("outside an app: %d %s", code, errBuf.String())
	}

	dir := makeConsoleApp(t, "_ = app")
	errBuf.Reset()
	if code := Run([]string{"schedule:list", "--app=" + dir}, &out, &errBuf); code != 1 || !strings.Contains(errBuf.String(), "must reach app.MustRun()") {
		t.Fatalf("main that returns: %d %s", code, errBuf.String())
	}

	plain := t.TempDir()
	if err := ScaffoldApp(plain, "minimal"); err != nil {
		t.Fatal(err)
	}
	// The default main imports src/dev, which brings the queue and the database
	mainGo := "package main\n\nimport \"github.com/lynjsx/lyn-go/lyn\"\n\nfunc main() { lyn.FromConfig(\"lyn.json\").MustRun() }\n"
	if err := os.WriteFile(filepath.Join(plain, "main.go"), []byte(mainGo), 0o644); err != nil {
		t.Fatal(err)
	}
	errBuf.Reset()
	if code := Run([]string{"queue:work", "--app=" + plain}, &out, &errBuf); code != 1 || !strings.Contains(errBuf.String(), "imports github.com/lynjsx/lyn-go/src/queue") {
		t.Fatalf("app without a queue: %d %s", code, errBuf.String())
	}

	if err := os.WriteFile(filepath.Join(plain, "main.go"), []byte("package main\n\nfunc main() { nope() }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	errBuf.Reset()
	if code := Run([]string{"queue:work", "--app=" + plain}, &out, &errBuf); code != 1 || !strings.Contains(errBuf.String(), "undefined: nope") {
		t.Fatalf("app that doesn't build: %d %s", code, errBuf.String())
	}
}

func TestConsoleHintsWhenTheAppServesInstead(t *testing.T) {
	// An app that starts its own server without lyn.RunConsole() never runs the command
	dir := makeConsoleApp(t, "_ = app; select {}")
	orig, origCtx := consoleHintAfter, newSignalContext
	consoleHintAfter = 50 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	newSignalContext = func() (context.Context, context.CancelFunc) { return ctx, func() {} }
	defer func() { consoleHintAfter, newSignalContext = orig, origCtx; cancel() }()
	out := &lockedBuffer{}
	done := make(chan int, 1)
	go func() { done <- Run([]string{"schedule:work", "--app=" + dir}, out, out) }()
	for deadline := time.Now().Add(60 * time.Second); !strings.Contains(out.String(), "lyn.RunConsole()"); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("no hint: %s", out.String())
		}
	}
	cancel()
	if code := <-done; code == 0 {
		t.Fatal("a command that never ran must not exit 0")
	}
}

// lockedBuffer is a bytes.Buffer two processes' output can be copied into while the test reads it.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}
