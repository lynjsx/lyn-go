package schedule

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/internal/activity"
)

type oneLock struct {
	taken map[string]bool
	err   error
}

func (l *oneLock) TryLock(_ context.Context, key string, _ time.Duration) (bool, error) {
	if l.err != nil || l.taken[key] {
		return false, l.err
	}
	l.taken[key] = true
	return true, nil
}
func (l *oneLock) Unlock(_ context.Context, key string) error { delete(l.taken, key); return l.err }

func TestRunNow(t *testing.T) {
	ctx := context.Background()
	s := New()
	ran := 0
	task := s.Call("a", func(context.Context) error { ran++; return nil }).Cron("0 0 31 2 *")
	if ok, err := task.RunNow(ctx); !ok || err != nil || ran != 1 {
		t.Errorf("%v %v %d", ok, err, ran)
	}
	if at, failed := task.Last(); at.IsZero() || failed != "" || task.State().Last.Status != "ran" || task.State().Running {
		t.Errorf("afterwards %v %q", at, failed)
	}
	// It doesn't count as the run of this minute, for the lock of OnOneServer either
	lock := &oneLock{taken: map[string]bool{}}
	server := s.Call("b", func(context.Context) error { ran++; return nil }).OnOneServer(lock).WithoutOverlapping()
	if ok, _ := server.RunNow(ctx); !ok || len(lock.taken) != 0 {
		t.Errorf("locks left: %v", lock.taken)
	}
	if errs := s.RunDue(ctx, time.Now()); len(errs) != 0 || ran != 3 {
		t.Errorf("the scheduler's own run: %v %d", errs, ran)
	}
	lock.taken["lyn:schedule:b:overlap"] = true // another server's run
	if ok, err := server.RunNow(ctx); ok || err != nil {
		t.Errorf("next to another server's: %v %v", ok, err)
	}
	lock.err = errors.New("the lock is down")
	if ok, err := server.RunNow(ctx); ok || err == nil || !strings.Contains(err.Error(), "the lock is down") {
		t.Errorf("without its lock: %v %v", ok, err)
	}
	if ran != 3 {
		t.Errorf("ran %d times", ran)
	}
	var inner bool
	var alone *Task
	alone = s.Call("c", func(ctx context.Context) error { inner, _ = alone.RunNow(ctx); return nil }).WithoutOverlapping()
	if ok, _ := alone.RunNow(ctx); !ok || inner {
		t.Errorf("within itself: %v", inner)
	}
}

func TestARunThatEndsItsGoroutine(t *testing.T) {
	task := New().Call("a", func(context.Context) error { runtime.Goexit(); return nil })
	done := make(chan struct{})
	go func() { defer close(done); _, _ = task.RunNow(context.Background()) }()
	<-done
	if _, failed := task.Last(); !strings.Contains(failed, "ended its goroutine") || task.State().Running {
		t.Errorf("%q", failed)
	}
}

func TestATaskOfNoScheduler(t *testing.T) {
	task := &Task{Name: "a", Expr: "* * * * *", Fn: func(context.Context) error { return errors.New("no") }}
	if ok, err := task.RunNow(context.Background()); !ok || err == nil {
		t.Errorf("%v %v", ok, err)
	}
	if task.State().Last.Status != "failed" {
		t.Errorf("%+v", task.State().Last)
	}
}

func TestNextRun(t *testing.T) {
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Skip(err)
	}
	from := time.Date(2026, 3, 28, 12, 0, 30, 0, time.UTC)
	for _, c := range []struct {
		expr string
		loc  *time.Location
		want string
	}{
		{"* * * * *", nil, "2026-03-28T12:01:00Z"}, {"0 12 * * *", nil, "2026-03-29T12:00:00Z"}, {"0 0 29 2 *", nil, "2028-02-29T00:00:00Z"},
		{"30 6 1 1 *", nil, "2027-01-01T06:30:00Z"}, {"0 0 * * 1", nil, "2026-03-30T00:00:00Z"}, {"0 0 31 2 *", nil, ""}, {"not a cron", nil, ""}, {"bad", nil, ""},
		{"30 2 * * *", berlin, "2026-03-29T03:00:00+02:00"}, // that hour isn't there: run once all the same, right after it
		{"0 1 * * *", berlin, "2026-03-29T01:00:00+01:00"}, {"0 4 1 4 *", berlin, "2026-04-01T04:00:00+02:00"},
	} {
		task := New().Call("a", nil).Cron(c.expr)
		if c.loc != nil {
			task.Timezone(c.loc)
		}
		at, ok := task.NextRun(from)
		if got := at.Format(time.RFC3339); ok != (c.want != "") || ok && got != c.want {
			t.Errorf("%s: %s %v, not %s", c.expr, got, ok, c.want)
		}
	}
	// The same minutes as asking IsDue for each of them, also where a change of the clocks is half an hour (Lord Howe) or
	// takes midnight away (Havana, Santiago, Beirut)
	for zone, changes := range map[string][]string{
		"Europe/Berlin": {"2026-03-26", "2026-10-22"}, "Australia/Lord_Howe": {"2026-04-02", "2026-10-01"}, "America/Havana": {"2026-03-05", "2026-10-29"},
		"America/Santiago": {"2026-04-02", "2026-09-03"}, "Asia/Beirut": {"2026-03-26", "2026-10-22"},
	} {
		loc, err := time.LoadLocation(zone)
		if err != nil {
			t.Fatal(err)
		}
		for _, expr := range []string{"*/45 2,3 * * *", "0 0 * * *", "15 2 * * *", "30 1,23 * * 0,7", "0 0 1 * 5"} {
			task := New().Call("a", nil).Cron(expr).Timezone(loc)
			for _, day := range changes {
				at, _ := time.ParseInLocation("2006-01-02 15:04:05", day+" 00:00:30", loc)
				for range 6 {
					next, ok := task.NextRun(at)
					slow := at.Truncate(time.Minute).Add(time.Minute)
					for ; !task.IsDue(slow); slow = slow.Add(time.Minute) {
					}
					if !ok || !next.Equal(slow) {
						t.Fatalf("%s %s after %v: %v, not %v", zone, expr, at, next, slow)
					}
					at = next
				}
			}
		}
	}
	// A step beyond any number of minutes is an error or the first one of the hour, never an endless loop
	for _, expr := range []string{"1/2147483647 * * * *", "0-59/9223372036854775807 * * * *"} {
		task := New().Call("a", nil).Cron(expr)
		if at, ok := task.NextRun(from); ok && at.Sub(from) > time.Hour || !ok && task.Err() == nil {
			t.Errorf("%s: %v %v %v", expr, at, ok, task.Err())
		}
	}
}

func TestRunForStudio(t *testing.T) {
	old := Default
	t.Cleanup(func() { Default = old })
	Default = New()
	cache := t.TempDir()
	t.Cleanup(activity.ForTest(cache))
	activity.New(cache).Renew()
	Default.Call("fine", func(context.Context) error { return nil })
	Default.Call("fails", func(context.Context) error { return errors.New("no paper") })
	lock := &oneLock{taken: map[string]bool{}}
	Default.Call("alone", func(context.Context) error { return nil }).OnOneServer(lock).WithoutOverlapping()
	file := filepath.Join(t.TempDir(), "run.json")
	run := func(id string) (int, NowResult) {
		t.Helper()
		b, _ := json.Marshal(NowRequest{ID: id, Cache: cache})
		if err := os.WriteFile(file, b, 0o600); err != nil {
			t.Fatal(err)
		}
		var stderr bytes.Buffer
		code := consoleRun(context.Background(), []string{"--studio=" + file}, &stderr, &stderr)
		var res NowResult
		b, _ = os.ReadFile(file)
		if err := json.Unmarshal(b, &res); err != nil {
			t.Fatalf("%s: %v %s", id, err, b)
		}
		return code, res
	}
	if code, res := run("0:fine"); code != 0 || res.Status != "ran" || res.Error != nil || res.DurationMs == nil {
		t.Errorf("%d %+v", code, res)
	}
	if code, res := run("1:fails"); code != 1 || res.Status != "failed" || *res.Error != "no paper" {
		t.Errorf("%d %+v", code, res)
	}
	if code, res := run("7:gone"); code != 1 || res.Status != "failed" || !strings.Contains(*res.Error, "doesn't know this task") {
		t.Errorf("%d %+v", code, res)
	}
	keys := activity.TaskKeys([]string{"fine", "fails", "alone"})
	release, _ := activity.Once(cache, keys[0])
	if code, res := run("0:fine"); code != 0 || res.Status != "skipped" || *res.Error != "Not run: it is still running" {
		t.Errorf("a second one: %d %+v", code, res)
	}
	release()
	lock.taken["lyn:schedule:alone:overlap"] = true
	if _, res := run("2:alone"); res.Status != "skipped" {
		t.Errorf("next to the scheduler's: %+v", res)
	}
	lock.err = errors.New("password=x is wrong")
	if _, res := run("2:alone"); res.Status != "failed" || !strings.Contains(*res.Error, "password=••••••••") {
		t.Errorf("without its lock: %+v", res)
	}
	runs := activity.New(cache).Runs()
	if runs[keys[0]].Last.Status != "ran" || *runs[keys[1]].Last.Error != "no paper" || runs[keys[2]].Last != nil {
		t.Errorf("runs %+v", runs)
	}
	var stderr bytes.Buffer
	if code := consoleRun(context.Background(), []string{"--studio=" + file + ".gone"}, &stderr, &stderr); code != 1 || !strings.Contains(stderr.String(), "--studio") {
		t.Errorf("no file: %d %s", code, stderr.String())
	}
}

// The lock of a run whose process has ended is given back, one of a run that goes on here isn't.
func TestGiveBackLock(t *testing.T) {
	ctx := context.Background()
	lock := &oneLock{taken: map[string]bool{"lyn:schedule:a:overlap": true}}
	s := New()
	task := s.Call("a", nil).OnOneServer(lock).WithoutOverlapping()
	task.running.Store(true)
	if err := task.GiveBackLock(ctx); err != nil || len(lock.taken) != 1 {
		t.Errorf("while it runs here: %v %v", err, lock.taken)
	}
	task.running.Store(false)
	if err := task.GiveBackLock(ctx); err != nil || len(lock.taken) != 0 || task.running.Load() {
		t.Errorf("afterwards: %v %v", err, lock.taken)
	}
	lock.err = errors.New("the lock is down")
	if err := task.GiveBackLock(ctx); err != lock.err {
		t.Errorf("the lock's error: %v", err)
	}
	// Without such a lock there is nothing to give back
	for _, task := range []*Task{s.Call("b", nil).OnOneServer(lock), s.Call("c", nil).WithoutOverlapping()} {
		if err := task.GiveBackLock(ctx); err != nil {
			t.Errorf("%s: %v", task.Name, err)
		}
	}
}
