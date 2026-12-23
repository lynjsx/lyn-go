package schedule_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/src/schedule"
)

func captureLogs(t *testing.T) func() string {
	t.Helper()
	var mu sync.Mutex
	var b strings.Builder
	orig := schedule.Logf
	schedule.Logf = func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		fmt.Fprintf(&b, format+"\n", args...)
	}
	t.Cleanup(func() { schedule.Logf = orig })
	return func() string {
		mu.Lock()
		defer mu.Unlock()
		return b.String()
	}
}

// Regression: DailyAt("0930") left "* * * * *" (ran every minute) and "9:3O" became 09:00.
func TestInvalidTimesDisableTaskAndAreReported(t *testing.T) {
	logs := captureLogs(t)
	s := schedule.New()
	var ran atomic.Int32
	fn := func(context.Context) error { ran.Add(1); return nil }
	bad := []*schedule.Task{
		s.Call("no-colon", fn).DailyAt("0930"),
		s.Call("letter-o", fn).DailyAt("9:3O"),
		s.Call("hour-range", fn).DailyAt("24:00"),
		s.Call("minute-range", fn).DailyAt("09:60"),
		s.Call("one-digit-minute", fn).DailyAt("9:3"),
		s.Call("empty", fn).DailyAt(""),
		s.Call("weekly-dow", fn).WeeklyOn(8, "09:00"),
		s.Call("weekly-time", fn).WeeklyOn(1, "9h30"),
		s.Call("bad-cron", fn).Cron("61 * * * *"),
	}
	for _, task := range bad {
		if task.Err() == nil {
			t.Fatalf("task %q: expected config error (expr %q)", task.Name, task.Expr)
		}
		for m := 0; m < 24*60; m++ {
			if task.IsDue(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(m) * time.Minute)) {
				t.Fatalf("task %q with invalid schedule must never be due", task.Name)
			}
		}
	}
	if errs := s.RunDue(context.Background(), time.Date(2026, 1, 1, 9, 30, 0, 0, time.UTC)); len(errs) != 0 || ran.Load() != 0 {
		t.Fatalf("invalid tasks must not run: errs=%v ran=%d", errs, ran.Load())
	}
	if got := s.Errors(); len(got) != len(bad) {
		t.Fatalf("Errors() = %d entries, want %d: %v", len(got), len(bad), got)
	}
	if err := s.Err(); err == nil || !strings.Contains(err.Error(), "0930") {
		t.Fatalf("Err() = %v", err)
	}
	if !strings.Contains(logs(), `"no-colon"`) {
		t.Fatalf("expected invalid schedule to be logged, got %q", logs())
	}

	// A later valid setter clears the recorded error.
	fixed := s.Call("fixed", fn).DailyAt("bad").DailyAt("9:05")
	if fixed.Err() != nil || fixed.Expr != "5 9 * * *" {
		t.Fatalf("valid DailyAt should clear error: expr=%q err=%v", fixed.Expr, fixed.Err())
	}
	ok := s.Call("sunday7", fn).WeeklyOn(7, "")
	if ok.Err() != nil || !ok.IsDue(time.Date(2026, 6, 7, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("WeeklyOn(7) should be Sunday: err=%v", ok.Err())
	}
	if schedule.New().Err() != nil || len(schedule.New().Errors()) != 0 {
		t.Fatal("empty scheduler should report no errors")
	}
}

func TestValidateCron(t *testing.T) {
	valid := []string{"* * * * *", "*/5 0-23/2 1,15 1-12 0-7", "0 9 * * 1-5", "59 23 31 12 7"}
	for _, e := range valid {
		if err := schedule.ValidateCron(e); err != nil {
			t.Fatalf("ValidateCron(%q) = %v", e, err)
		}
	}
	invalid := []string{"", "* * * *", "60 * * * *", "* 24 * * *", "* * 0 * *", "* * * 13 *", "* * * * 8",
		"*/0 * * * *", "*/x * * * *", "a * * * *", "5-1 * * * *", "1-x * * * *", "-1 * * * *"}
	for _, e := range invalid {
		if err := schedule.ValidateCron(e); err == nil {
			t.Fatalf("ValidateCron(%q) should fail", e)
		}
	}
}

// Regression: dom and dow were ANDed; dow 7 never matched Sunday.
func TestCronDomDowOrAndSunday7(t *testing.T) {
	mon := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC) // Monday, 1st
	wed := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC) // Wednesday, 1st
	thu := time.Date(2026, 7, 2, 0, 0, 0, 0, time.UTC) // Thursday, 2nd
	if !schedule.MatchCron("0 0 1 * 1", mon) || !schedule.MatchCron("0 0 1 * 1", wed) {
		t.Fatal("dom/dow both restricted must be ORed")
	}
	if schedule.MatchCron("0 0 1 * 1", thu) {
		t.Fatal("neither dom nor dow matches")
	}
	if schedule.MatchCron("0 0 * * 1", wed) || schedule.MatchCron("0 0 1 * *", thu) {
		t.Fatal("a wildcard dom/dow field must be ANDed")
	}
	sun := time.Date(2026, 6, 7, 0, 0, 0, 0, time.UTC)
	for _, e := range []string{"0 0 * * 7", "0 0 * * 5-7", "0 0 * * 6,7", "0 0 * * */2"} {
		if !schedule.MatchCron(e, sun) {
			t.Fatalf("%q should match Sunday", e)
		}
	}
	if schedule.MatchCron("0 0 * * 7", mon) {
		t.Fatal("dow 7 must not match Monday")
	}
}

// Regression: fall-back ran a fixed-time task twice; spring-forward skipped it.
func TestDSTFallBackOnceAndSpringForwardOnce(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatalf("America/New_York: %v", err) // time/tzdata is embedded (dst_test.go)
	}
	noop := func(context.Context) error { return nil }
	count := func(task *schedule.Task, day time.Time) int {
		n := 0
		start := time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, ny)
		end := start.AddDate(0, 0, 1)
		for at := start; at.Before(end); at = at.Add(time.Minute) {
			if task.IsDue(at) {
				n++
			}
		}
		return n
	}
	fall := time.Date(2026, 11, 1, 0, 0, 0, 0, ny)
	spring := time.Date(2026, 3, 8, 0, 0, 0, 0, ny)

	t1 := schedule.New().Call("x", noop).DailyAt("01:30").Timezone(ny)
	if !t1.IsDue(time.Date(2026, 11, 1, 5, 30, 0, 0, time.UTC)) || t1.IsDue(time.Date(2026, 11, 1, 6, 30, 0, 0, time.UTC)) {
		t.Fatal("fall-back: only the first 01:30 should be due")
	}
	if n := count(t1, fall); n != 1 {
		t.Fatalf("fall-back day: 01:30 due %d times, want 1", n)
	}
	t2 := schedule.New().Call("y", noop).DailyAt("02:30").Timezone(ny)
	if n := count(t2, spring); n != 1 {
		t.Fatalf("spring-forward day: 02:30 due %d times, want 1", n)
	}
	if !t2.IsDue(time.Date(2026, 3, 8, 3, 0, 0, 0, ny)) {
		t.Fatal("skipped 02:30 should run at 03:00 EDT")
	}
	// Normal days are unaffected.
	if n := count(t2, time.Date(2026, 3, 9, 0, 0, 0, 0, ny)); n != 1 {
		t.Fatalf("normal day: due %d times", n)
	}
	// Interval tasks follow the wall clock: the repeated hour runs again.
	t3 := schedule.New().Call("z", noop).Hourly().Timezone(ny)
	if n := count(t3, fall); n != 25 {
		t.Fatalf("hourly on fall-back day: %d runs, want 25", n)
	}
	if n := count(t3, spring); n != 23 {
		t.Fatalf("hourly on spring-forward day: %d runs, want 23", n)
	}
}

// Regression: RunDue/Start waited for every task, so a slow task blocked later minutes.
func TestTickRunsDetachedCatchesUpAndDedupes(t *testing.T) {
	captureLogs(t)
	s := schedule.New()
	release := make(chan struct{})
	var slow atomic.Int32
	s.Call("slow", func(ctx context.Context) error {
		slow.Add(1)
		<-release
		return nil
	}).EveryMinute()
	var mu sync.Mutex
	var fastAt []time.Time
	s.Call("fast", func(ctx context.Context) error {
		mu.Lock()
		fastAt = append(fastAt, time.Now())
		mu.Unlock()
		return nil
	}).EveryMinute()

	base := time.Date(2026, 1, 1, 10, 0, 30, 0, time.UTC)
	start := time.Now()
	s.Tick(context.Background(), base)
	s.Tick(context.Background(), base.Add(10*time.Second)) // same minute: deduped
	s.Tick(context.Background(), base.Add(-time.Minute))   // going back: ignored
	if d := time.Since(start); d > time.Second {
		t.Fatalf("Tick blocked for %v on a slow task", d)
	}
	// Skip 3 minutes: 10:01, 10:02, 10:03 are caught up.
	s.Tick(context.Background(), base.Add(3*time.Minute))
	close(release)
	s.Wait()
	if slow.Load() != 4 || len(fastAt) != 4 {
		t.Fatalf("expected 4 runs each (1 + 3 caught up), slow=%d fast=%d", slow.Load(), len(fastAt))
	}
}

func TestTickCatchUpIsBounded(t *testing.T) {
	logs := captureLogs(t)
	s := schedule.New()
	s.MaxCatchUp = 5
	var runs atomic.Int32
	s.Call("every", func(context.Context) error { runs.Add(1); return nil }).EveryMinute()
	base := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	s.Tick(context.Background(), base)
	s.Tick(context.Background(), base.Add(2*time.Hour))
	s.Wait()
	if runs.Load() != 6 {
		t.Fatalf("runs=%d, want 1 + MaxCatchUp(5)", runs.Load())
	}
	if !strings.Contains(logs(), "dropping") {
		t.Fatalf("expected dropped minutes to be logged: %q", logs())
	}
	// Default bound is 60 minutes.
	s2 := schedule.New()
	var runs2 atomic.Int32
	s2.Call("every", func(context.Context) error { runs2.Add(1); return nil }).EveryMinute()
	s2.Tick(context.Background(), base)
	s2.Tick(context.Background(), base.Add(5*time.Hour))
	s2.Wait()
	if runs2.Load() != 61 {
		t.Fatalf("runs2=%d, want 61", runs2.Load())
	}
}

// Regression: a panicking task crashed the scheduler goroutine/process.
func TestTaskPanicsAreRecovered(t *testing.T) {
	logs := captureLogs(t)
	s := schedule.New()
	task := s.Call("boom", func(context.Context) error { panic("kaboom") }).EveryMinute()
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	errs := s.RunDue(context.Background(), at)
	if errs["boom"] == nil || !strings.Contains(errs["boom"].Error(), "kaboom") || !strings.Contains(task.LastError, "kaboom") {
		t.Fatalf("expected recovered panic error, got %v / %q", errs, task.LastError)
	}
	s.Tick(context.Background(), at.Add(time.Minute))
	s.Wait()
	if !strings.Contains(logs(), "kaboom") || !strings.Contains(logs(), `task "boom" failed`) {
		t.Fatalf("expected panic to be logged, got %q", logs())
	}
}

type memLocker struct {
	mu        sync.Mutex
	held      map[string]time.Duration
	tryErr    error
	unlockErr error
	failKey   string
}

func (l *memLocker) TryLock(_ context.Context, key string, ttl time.Duration) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.tryErr != nil && (l.failKey == "" || strings.HasSuffix(key, l.failKey)) {
		return false, l.tryErr
	}
	if _, ok := l.held[key]; ok {
		return false, nil
	}
	if l.held == nil {
		l.held = map[string]time.Duration{}
	}
	l.held[key] = ttl
	return true, nil
}

func (l *memLocker) Unlock(_ context.Context, key string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.held, key)
	return l.unlockErr
}

func TestOnOneServerRunsOncePerMinuteAcrossInstances(t *testing.T) {
	logs := captureLogs(t)
	lock := &memLocker{}
	var runs atomic.Int32
	mk := func() *schedule.Scheduler {
		s := schedule.New()
		s.Call("report", func(context.Context) error { runs.Add(1); return nil }).EveryMinute().OnOneServer(lock)
		return s
	}
	a, b := mk(), mk()
	at := time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)
	a.Tick(context.Background(), at)
	b.Tick(context.Background(), at)
	a.Wait()
	b.Wait()
	if runs.Load() != 1 {
		t.Fatalf("OnOneServer: runs=%d, want 1", runs.Load())
	}
	if ttl := lock.held["lyn:schedule:report:202601010900"]; ttl != time.Hour {
		t.Fatalf("expected per-minute lock with 1h ttl, held=%v", lock.held)
	}
	if errs := b.RunDue(context.Background(), at.Add(time.Minute)); len(errs) != 0 || runs.Load() != 2 {
		t.Fatalf("next minute should run: runs=%d errs=%v", runs.Load(), errs)
	}

	// Lock backend error: the run failed, and says so.
	bad := &memLocker{tryErr: errors.New("redis down")}
	s := schedule.New()
	task := s.Call("x", func(context.Context) error { t.Fatal("must not run"); return nil }).OnOneServer(bad)
	errs := s.RunDue(context.Background(), at)
	if last := task.State().Last; !strings.Contains(task.LastError, "redis down") || errs["x"] == nil || last == nil || last.Status != "failed" {
		t.Fatalf("lock error not surfaced: %q %v %v", task.LastError, errs, last)
	}
	s.Tick(context.Background(), at.Add(time.Minute))
	s.Wait()
	if !strings.Contains(logs(), "redis down") {
		t.Fatalf("lock error not logged: %q", logs())
	}
}

func TestWithoutOverlappingAcrossInstances(t *testing.T) {
	logs := captureLogs(t)
	lock := &memLocker{}
	at := time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)
	started := make(chan struct{})
	release := make(chan struct{})
	var runs atomic.Int32
	a := schedule.New()
	ta := a.Call("sync", func(context.Context) error {
		runs.Add(1)
		close(started)
		<-release
		return nil
	}).EveryMinute().WithoutOverlapping().OnOneServer(lock)
	ta.OverlapTTL = 5 * time.Minute
	b := schedule.New()
	b.Call("sync", func(context.Context) error { runs.Add(1); return nil }).EveryMinute().WithoutOverlapping().OnOneServer(lock)

	a.Tick(context.Background(), at)
	<-started
	if ttl := lock.held["lyn:schedule:sync:overlap"]; ttl != 5*time.Minute {
		t.Fatalf("overlap lock ttl=%v", ttl)
	}
	b.Tick(context.Background(), at.Add(time.Minute)) // other instance, next minute: still overlapping
	b.Wait()
	if runs.Load() != 1 {
		t.Fatalf("overlap across instances: runs=%d", runs.Load())
	}
	close(release)
	a.Wait()
	if _, held := lock.held["lyn:schedule:sync:overlap"]; held {
		t.Fatal("overlap lock must be released after the run")
	}
	// Default overlap TTL is 24h; unlock errors are logged.
	lock.unlockErr = errors.New("unlock failed")
	var ttlSeen time.Duration
	c := schedule.New()
	c.Call("sync", func(context.Context) error {
		ttlSeen = lock.held["lyn:schedule:sync:overlap"]
		return nil
	}).WithoutOverlapping().OnOneServer(lock)
	c.RunDue(context.Background(), at.Add(2*time.Minute))
	if ttlSeen != 24*time.Hour || !strings.Contains(logs(), "unlock failed") {
		t.Fatalf("default ttl=%v logs=%q", ttlSeen, logs())
	}
	// Overlap lock backend error: the run failed, and the lock in this process is free again.
	errLock := &memLocker{tryErr: errors.New("overlap backend down"), failKey: ":overlap"}
	d := schedule.New()
	d.Call("sync", func(context.Context) error { t.Fatal("must not run"); return nil }).WithoutOverlapping().OnOneServer(errLock)
	for range 2 {
		at = at.Add(time.Minute)
		if errs := d.RunDue(context.Background(), at); errs["sync"] == nil || !strings.Contains(errs["sync"].Error(), "overlap backend down") {
			t.Fatalf("overlap lock error not told: %v", errs)
		}
	}
}

// watchedLocker tells what a task's state is when its lock is given back.
type watchedLocker struct {
	memLocker
	unlocked func()
}

func (l *watchedLocker) Unlock(ctx context.Context, key string) error {
	l.unlocked()
	return l.memLocker.Unlock(ctx, key)
}

// The locks are free before the run shows as ended: who sees that it has ended may start the next one.
func TestTheLockIsFreeBeforeTheRunShowsAsEnded(t *testing.T) {
	captureLogs(t)
	s, lock := schedule.New(), &watchedLocker{}
	runs := 0
	task := s.Call("sync", func(context.Context) error {
		if runs++; runs == 2 {
			panic("no")
		}
		return nil
	}).WithoutOverlapping().OnOneServer(lock)
	unlocks := 0
	lock.unlocked = func() {
		unlocks++
		if state := task.State(); !state.Running || state.Last != nil && unlocks == 1 {
			t.Errorf("run %d shows as ended before its lock is free: %+v", unlocks, state)
		}
	}
	for n := range 3 {
		if ran, err := task.RunNow(context.Background()); !ran || (err != nil) != (n == 1) {
			t.Errorf("run %d: %v %v", n+1, ran, err)
		}
	}
	if state := task.State(); unlocks != 3 || state.Running || state.Last.Status != "ran" {
		t.Errorf("%d unlocks, then %+v", unlocks, state)
	}
}

func TestLogfNilIsSilent(t *testing.T) {
	orig := schedule.Logf
	schedule.Logf = nil
	defer func() { schedule.Logf = orig }()
	task := schedule.New().Call("quiet", func(context.Context) error { return nil }).DailyAt("bad")
	if task.Err() == nil {
		t.Fatal("expected error")
	}
}
