package queue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/lyn-framework/lyn-go/src/cache"
)

func TestToIntAndStringHelpers(t *testing.T) {
	if toInt(int64(42)) != 42 {
		t.Fatal("int64 failed")
	}
	if toInt(int(7)) != 7 {
		t.Fatal("int failed")
	}
	if toInt(float64(9.0)) != 9 {
		t.Fatal("float64 failed")
	}
	if toInt("unsupported") != 0 {
		t.Fatal("default failed")
	}
	if toString(nil) != "" || toString("abc") != "abc" {
		t.Fatal("toString failed")
	}
}

func TestFinalizeAndAllProgressTieBreak(t *testing.T) {
	m := NewManager(NewMemoryDriver())
	m.finalizeProgress("", "completed", "")
	now := time.Now().UTC()
	m.progress = map[string]ProgressInfo{
		"job_b": {JobID: "job_b", UpdatedAt: now},
		"job_a": {JobID: "job_a", UpdatedAt: now},
	}
	all := m.AllProgress()
	if len(all) != 2 || all[0].JobID != "job_a" || all[1].JobID != "job_b" {
		t.Fatalf("expected deterministic JobID tie-break, got %+v", all)
	}
}

func TestBackoffIsOverflowSafeAndCapped(t *testing.T) {
	m := NewManager(NewMemoryDriver())
	for _, a := range []int{1, 2, 10, 34, 35, 63, 64, 65, 1 << 30} {
		d := m.backoff(a)
		if d <= 0 || d > time.Hour {
			t.Fatalf("attempt %d: backoff %v out of range", a, d)
		}
	}
	if d := m.backoff(1); d < 500*time.Millisecond || d > time.Second {
		t.Fatalf("first backoff %v, want [0.5s, 1s]", d)
	}
	m.BaseBackoff, m.MaxBackoff = time.Hour, time.Minute // base above cap is clamped
	if d := m.backoff(1); d < 30*time.Second || d > time.Minute {
		t.Fatalf("clamped backoff %v", d)
	}
	m.BaseBackoff, m.MaxBackoff = time.Nanosecond, time.Duration(1<<62)
	if d := m.backoff(200); d <= 0 {
		t.Fatalf("huge MaxBackoff overflowed: %v", d)
	}
}

func TestOverflowTTLBounds(t *testing.T) {
	m := NewManager(NewMemoryDriver())
	week := 7 * 24 * time.Hour
	if got := m.overflowTTL(Envelope{MaxTries: 0}); got != week+time.Hour {
		t.Fatalf("MaxTries 0 -> %v", got)
	}
	if got := m.overflowTTL(Envelope{MaxTries: 1 << 30}); got != week+1000*time.Hour {
		t.Fatalf("huge MaxTries -> %v", got)
	}
}

func TestInlineOverflowGuards(t *testing.T) {
	m := NewManager(NewMemoryDriver())
	env := Envelope{OverflowKey: "k", Payload: json.RawMessage(`null`)}
	if got := m.inlineOverflow(context.Background(), env); got.OverflowKey != "k" {
		t.Fatal("nil cache must leave envelope untouched")
	}
	m.OverflowCache = cache.NewMemoryStore()
	if got := m.inlineOverflow(context.Background(), env); got.OverflowKey != "k" {
		t.Fatal("cache miss must leave envelope untouched")
	}
}

func TestProcessNextZeroMaxTriesRunsOnce(t *testing.T) {
	ctx := context.Background()
	mem := NewMemoryDriver()
	m := NewManager(mem)
	runs := 0
	RegisterOn(m, "j", func(context.Context, struct{}) error { runs++; return errors.New("x") })
	_ = mem.Push(ctx, Envelope{ID: "z", Name: "j", Queue: "default", Payload: json.RawMessage(`{}`)})
	if ok, err := m.ProcessNext(ctx, "default"); !ok || err == nil || runs != 1 {
		t.Fatalf("ok=%v err=%v runs=%d", ok, err, runs)
	}
	if f, _ := mem.Failed(ctx); len(f) != 1 {
		t.Fatal("expected dead-lettered after one attempt")
	}
}

func TestProgressMapIsPruned(t *testing.T) {
	m := NewManager(NewMemoryDriver())
	now := time.Now().UTC()
	m.progress = map[string]ProgressInfo{
		"done_old":    {JobID: "done_old", Status: "completed", UpdatedAt: now.Add(-2 * time.Hour)},
		"failed_new":  {JobID: "failed_new", Status: "failed", UpdatedAt: now.Add(-time.Minute)},
		"running_old": {JobID: "running_old", Status: "running", UpdatedAt: now.Add(-2 * time.Hour)},
		"stale":       {JobID: "stale", Status: "running", UpdatedAt: now.Add(-25 * time.Hour)},
	}
	m.ReportProgress("live", 10, "x")
	for id, want := range map[string]bool{"done_old": false, "failed_new": true, "running_old": true, "stale": false, "live": true} {
		if _, ok := m.progress[id]; ok != want {
			t.Fatalf("%s present=%v want %v", id, ok, want)
		}
	}
	// Cap: oldest entries evicted, even with age-based pruning disabled.
	m.ProgressRetention, m.MaxTrackedProgress = -1, 3
	for i := 0; i < 6; i++ {
		m.ReportProgress(fmt.Sprint("cap", i), 1, "")
		m.finalizeProgress(fmt.Sprint("cap", i), "completed", "")
	}
	if len(m.progress) != 3 {
		t.Fatalf("expected 3 entries after cap, got %d", len(m.progress))
	}
	if _, ok := m.progress["cap5"]; !ok {
		t.Fatal("newest entry must be kept")
	}
	// Without growth, pruning runs at most once a minute.
	m.ProgressRetention, m.MaxTrackedProgress = 0, 0
	m.progress["old"] = ProgressInfo{JobID: "old", Status: "completed", UpdatedAt: now.Add(-3 * time.Hour)}
	m.ReportProgress("cap5", 2, "")
	if _, ok := m.progress["old"]; !ok {
		t.Fatal("prune should be rate-limited")
	}
}
