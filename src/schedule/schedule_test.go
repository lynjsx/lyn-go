package schedule_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lyn-framework/lyn-go/src/queue"
	"github.com/lyn-framework/lyn-go/src/schedule"
)

func TestCronMatchingAndSchedulerRunDue(t *testing.T) {
	at := time.Date(2026, 12, 12, 9, 30, 0, 0, time.UTC) // Saturday (6)
	if !schedule.MatchCron("30 9 * * *", at) {
		t.Fatal("expected 30 9 * * * to match 09:30")
	}
	if !schedule.MatchCron("*/5 * * * 6", at) {
		t.Fatal("expected */5 * * * 6 to match Saturday :30")
	}
	if schedule.MatchCron("0 10 * * *", at) {
		t.Fatal("expected 0 10 * * * NOT to match 09:30")
	}

	s := schedule.New()
	var ran atomic.Int32
	s.Call("daily-report", func(context.Context) error {
		ran.Add(1)
		return nil
	}).DailyAt("09:30").WithoutOverlapping()

	s.Call("midnight-cleanup", func(context.Context) error {
		ran.Add(100)
		return nil
	}).Daily()

	errs := s.RunDue(context.Background(), at)
	if len(errs) != 0 || ran.Load() != 1 {
		t.Fatalf("expected only daily-report to run once, ran=%d errs=%v", ran.Load(), errs)
	}
}

func TestMatchCronComprehensive(t *testing.T) {
	// 2026-06-15 14:20 UTC (Monday = 1, June = 6, Day = 15)
	at := time.Date(2026, 6, 15, 14, 20, 0, 0, time.UTC)

	tests := []struct {
		name string
		expr string
		want bool
	}{
		{"all wildcards", "* * * * *", true},
		{"exact match", "20 14 15 6 1", true},
		{"step match", "*/5 */2 * * *", true},
		{"step miss", "*/7 * * * *", false},
		{"range match", "10-25 12-16 1-20 1-6 1-5", true},
		{"range miss", "0-10 * * * *", false},
		{"range with step match", "10-30/5 * * * *", true},
		{"range with step miss", "11-30/5 * * * *", false},
		{"list match", "5,10,20 14 * * *", true},
		{"list match dow", "* * * * 1,3,5", true},
		{"list miss", "1,3,5 * * * *", false},
		{"combined list and range", "1,15-25,40 * * * *", true},
		{"dom step from minV=1", "* * */7 * *", true}, // (15-1)%7 == 0
		{"too few fields", "* * * *", false},
		{"too many fields", "* * * * * *", false},
		{"empty expr", "", false},
		{"invalid step non-int", "*/abc * * * *", false},
		{"invalid step zero", "*/0 * * * *", false},
		{"invalid step negative", "*/-5 * * * *", false},
		{"invalid range lo non-int", "a-10 * * * *", false},
		{"invalid range hi non-int", "1-b * * * *", false},
		{"range below minV", "* * 0-15 * *", false},
		{"range above maxV", "0-60 * * * *", false},
		{"non-integer literal", "foo * * * *", false},
		{"hour mismatch", "20 15 15 6 1", false},
		{"day mismatch", "20 14 16 6 *", false},
		{"month mismatch", "20 14 15 7 1", false},
		{"dow mismatch", "20 14 * 6 2", false},
		{"dom or dow: dow matches", "20 14 16 6 1", true},
		{"dom or dow: dom matches", "20 14 15 6 2", true},
		{"dom or dow: neither", "20 14 16 6 2", false},
		{"dow 7 is sunday (miss on monday)", "* * * * 7", false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := schedule.MatchCron(tc.expr, at); got != tc.want {
				t.Fatalf("MatchCron(%q) = %v, want %v", tc.expr, got, tc.want)
			}
		})
	}
}

func TestTaskFluentHelpersAndTimezone(t *testing.T) {
	s := schedule.New()
	noop := func(context.Context) error { return nil }

	t1 := s.Call("every-min", noop).EveryMinute()
	if t1.Expr != "* * * * *" {
		t.Fatalf("EveryMinute: got %q", t1.Expr)
	}
	t2 := s.Call("every-5", noop).EveryFiveMinutes()
	if t2.Expr != "*/5 * * * *" {
		t.Fatalf("EveryFiveMinutes: got %q", t2.Expr)
	}
	t3 := s.Call("every-10", noop).EveryTenMinutes()
	if t3.Expr != "*/10 * * * *" {
		t.Fatalf("EveryTenMinutes: got %q", t3.Expr)
	}
	t4 := s.Call("every-15", noop).EveryFifteenMinutes()
	if t4.Expr != "*/15 * * * *" {
		t.Fatalf("EveryFifteenMinutes: got %q", t4.Expr)
	}
	t5 := s.Call("hourly", noop).Hourly()
	if t5.Expr != "0 * * * *" {
		t.Fatalf("Hourly: got %q", t5.Expr)
	}
	t6 := s.Call("daily", noop).Daily()
	if t6.Expr != "0 0 * * *" {
		t.Fatalf("Daily: got %q", t6.Expr)
	}
	t7 := s.Call("weekly", noop).Weekly()
	if t7.Expr != "0 0 * * 0" {
		t.Fatalf("Weekly: got %q", t7.Expr)
	}
	t8 := s.Call("custom", noop).Cron("15 3 * * 1-5")
	if t8.Expr != "15 3 * * 1-5" {
		t.Fatalf("Cron: got %q", t8.Expr)
	}
	// DailyAt invalid format keeps existing Expr unchanged but disables the task
	t9 := s.Call("daily-at-bad", noop).Cron("1 2 * * *").DailyAt("invalid")
	if t9.Expr != "1 2 * * *" || t9.Err() == nil {
		t.Fatalf("DailyAt invalid should keep expr and record an error, got %q err=%v", t9.Expr, t9.Err())
	}

	// Timezone check: 14:00 UTC is 10:00 in UTC-4
	loc := time.FixedZone("UTC-4", -4*3600)
	tzTask := s.Call("tz-task", noop).DailyAt("10:00").Timezone(loc)
	utcTime := time.Date(2026, 6, 15, 14, 0, 0, 0, time.UTC)
	if !tzTask.IsDue(utcTime) {
		t.Fatal("expected tzTask to be due at 14:00 UTC (10:00 UTC-4)")
	}
	if tzTask.IsDue(utcTime.Add(time.Hour)) {
		t.Fatal("expected tzTask NOT to be due at 15:00 UTC (11:00 UTC-4)")
	}

	tasks := s.Tasks()
	if len(tasks) != 10 {
		t.Fatalf("expected 10 tasks, got %d", len(tasks))
	}
}

func TestSchedulerErrorsNoOverlapAndStart(t *testing.T) {
	s := schedule.New()
	now := time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC)

	// Task returning an error then succeeding
	var failFirst atomic.Bool
	failFirst.Store(true)
	errTask := s.Call("flaky", func(context.Context) error {
		if failFirst.Swap(false) {
			return errors.New("boom")
		}
		return nil
	}).EveryMinute()

	errs := s.RunDue(context.Background(), now)
	if len(errs) != 1 || errs["flaky"] == nil || errTask.LastError != "boom" {
		t.Fatalf("expected flaky error, got errs=%v LastError=%q", errs, errTask.LastError)
	}

	errs = s.RunDue(context.Background(), now)
	if len(errs) != 0 || errTask.LastError != "" {
		t.Fatalf("expected flaky recovery, got errs=%v LastError=%q", errs, errTask.LastError)
	}

	// Overlapping task test
	s2 := schedule.New()
	started := make(chan struct{})
	release := make(chan struct{})
	var runs atomic.Int32
	s2.Call("slow", func(context.Context) error {
		runs.Add(1)
		close(started)
		<-release
		return nil
	}).EveryMinute().WithoutOverlapping()

	done1 := make(chan map[string]error, 1)
	go func() {
		done1 <- s2.RunDue(context.Background(), now)
	}()

	<-started
	// Second RunDue while first is running must skip the NoOverlap task
	errs2 := s2.RunDue(context.Background(), now)
	if len(errs2) != 0 {
		t.Fatalf("unexpected errs2: %v", errs2)
	}
	if runs.Load() != 1 {
		t.Fatalf("expected slow task to run only once (no overlap), got %d", runs.Load())
	}
	close(release)
	<-done1

	// Start with cancellable context exits cleanly
	ctx, cancel := context.WithCancel(context.Background())
	startDone := make(chan struct{})
	go func() {
		s2.Start(ctx)
		close(startDone)
	}()
	cancel()
	select {
	case <-startDone:
	case <-time.After(time.Second):
		t.Fatal("Scheduler.Start did not exit on context cancel")
	}
}

func TestTaskJSONMarshal(t *testing.T) {
	s := schedule.New()
	task := s.Call("nightly", func(context.Context) error { return nil }).Daily().Describe("Nightly report")
	b, err := json.Marshal(task)
	if err != nil {
		t.Fatalf("json.Marshal(Task) failed: %v", err)
	}
	if !strings.Contains(string(b), "Nightly report") {
		t.Fatalf("expected Description in JSON, got %s", string(b))
	}
}

func TestDescribeWeekdaysWeekendsWeeklyOnJobAndCommand(t *testing.T) {
	s := schedule.New()
	noop := func(context.Context) error { return nil }

	// Describe + DailyAt + Weekdays (Monday-Friday)
	wd := s.Call("weekday-sync", noop).DailyAt("09:15").Weekdays().Describe("Sync on business days")
	if wd.Expr != "15 9 * * 1-5" || wd.Description != "Sync on business days" {
		t.Fatalf("unexpected Weekdays task: expr=%q desc=%q", wd.Expr, wd.Description)
	}
	mon := time.Date(2026, 6, 15, 9, 15, 0, 0, time.UTC) // Monday
	sat := time.Date(2026, 6, 13, 9, 15, 0, 0, time.UTC) // Saturday
	if !wd.IsDue(mon) || wd.IsDue(sat) {
		t.Fatalf("Weekdays due check failed: mon=%v sat=%v", wd.IsDue(mon), wd.IsDue(sat))
	}

	// Weekends (also exercise malformed Expr fallback in spliceField)
	we := s.Call("weekend-backup", noop).Cron("bad").Weekends()
	if we.Expr != "* * * * 0,6" {
		t.Fatalf("expected malformed expr reset to '* * * * 0,6', got %q", we.Expr)
	}
	if we.IsDue(mon) || !we.IsDue(sat) {
		t.Fatalf("Weekends due check failed: mon=%v sat=%v", we.IsDue(mon), we.IsDue(sat))
	}

	// WeeklyOn with HH:MM, empty time (defaults 00:00), and invalid time
	w1 := s.Call("mon-payroll", noop).WeeklyOn(1, "06:30")
	if w1.Expr != "30 6 * * 1" {
		t.Fatalf("WeeklyOn(1, 06:30) got %q", w1.Expr)
	}
	w2 := s.Call("sun-default", noop).WeeklyOn(0, "")
	if w2.Expr != "0 0 * * 0" {
		t.Fatalf("WeeklyOn(0, '') got %q", w2.Expr)
	}
	w3 := s.Call("weekly-invalid", noop).Cron("5 5 * * 5").WeeklyOn(2, "invalid")
	if w3.Expr != "5 5 * * 5" || w3.Err() == nil {
		t.Fatalf("WeeklyOn invalid should preserve expr and record an error, got %q err=%v", w3.Expr, w3.Err())
	}

	// Scheduler.Job dispatches onto queue.Default
	origDrv := queue.Default.Driver()
	t.Cleanup(func() { queue.UseDriver(origDrv) })
	queue.UseDriver(queue.NewMemoryDriver())

	type ScheduledInvoiceJob struct {
		Period string `json:"period"`
	}
	var gotPeriod string
	queue.Register("ScheduledInvoiceJob", func(_ context.Context, j ScheduledInvoiceJob) error {
		gotPeriod = j.Period
		return nil
	})

	sJob := schedule.New()
	jt := sJob.Job("dispatch-invoices", ScheduledInvoiceJob{Period: "2026-Q4"}, queue.OnQueue("billing"), queue.WithPriority(5)).EveryMinute()
	if jt.Description == "" {
		t.Fatal("expected default Description on Job task")
	}
	if errs := sJob.RunDue(context.Background(), mon); len(errs) != 0 {
		t.Fatalf("Job task RunDue failed: %v", errs)
	}
	if ok, err := queue.Default.ProcessNext(context.Background(), "billing"); !ok || err != nil || gotPeriod != "2026-Q4" {
		t.Fatalf("expected scheduled job processed from billing queue: ok=%v err=%v period=%q", ok, err, gotPeriod)
	}

	// Scheduler.Command: success, failure with output, and failure without output (missing binary)
	sCmd := schedule.New()
	okCmd := sCmd.Command("echo-ok", "sh", "-c", "echo hello").EveryMinute()
	if !strings.Contains(okCmd.Description, "sh -c") {
		t.Fatalf("unexpected Command description: %q", okCmd.Description)
	}
	sCmd.Command("fail-with-out", "sh", "-c", "echo bad-stuff >&2; exit 2").EveryMinute()
	sCmd.Command("fail-no-out", "nonexistent-lyn-binary-xyz-999").EveryMinute()

	cmdErrs := sCmd.RunDue(context.Background(), mon)
	if cmdErrs["echo-ok"] != nil {
		t.Fatalf("expected echo-ok to succeed, got %v", cmdErrs["echo-ok"])
	}
	if cmdErrs["fail-with-out"] == nil || !strings.Contains(cmdErrs["fail-with-out"].Error(), "bad-stuff") {
		t.Fatalf("expected stderr output in command error, got %v", cmdErrs["fail-with-out"])
	}
	if cmdErrs["fail-no-out"] == nil {
		t.Fatal("expected error for missing binary")
	}
}
