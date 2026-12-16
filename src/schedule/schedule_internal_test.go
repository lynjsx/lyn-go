package schedule

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestStartTicksAtBoundariesAndWaitsOnCancel(t *testing.T) {
	var logged atomic.Value
	origLog, origDelay := Logf, tickDelay
	Logf = func(format string, args ...any) { logged.Store(format) }
	tickDelay = func(time.Time) time.Duration { return 5 * time.Millisecond }
	defer func() { Logf, tickDelay = origLog, origDelay }()

	s := New()
	s.Call("bad", func(context.Context) error { return nil }).DailyAt("nope")
	var runs atomic.Int32
	finished := make(chan struct{})
	s.Call("every", func(ctx context.Context) error {
		if runs.Add(1) == 1 {
			<-ctx.Done()
			close(finished)
		}
		return nil
	}).EveryMinute()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.Start(ctx); close(done) }()
	deadline := time.Now().Add(2 * time.Second)
	for runs.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	cancel()
	<-done
	select {
	case <-finished:
	default:
		t.Fatal("Start returned before in-flight task finished")
	}
	if f, _ := logged.Load().(string); !strings.Contains(f, "disabled") && !strings.Contains(f, "schedule") {
		t.Fatalf("expected disabled-task log, got %q", f)
	}
}

func TestTickDelayAlignsToNextMinute(t *testing.T) {
	now := time.Date(2026, 1, 1, 10, 0, 45, 0, time.UTC)
	if d := tickDelay(now); d != 15*time.Second {
		t.Fatalf("tickDelay=%v", d)
	}
}
