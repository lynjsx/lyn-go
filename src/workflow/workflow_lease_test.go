package workflow_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lyn-framework/lyn-go/src/workflow"
)

type emptyIn struct{}

// Finding 5: two concurrent Signals of the same event must execute the step exactly once.
func TestConcurrentSignalExecutesStepOnce(t *testing.T) {
	ctx := context.Background()
	e := workflow.NewEngine(workflow.NewMemoryJournal())
	var charges int32
	gate := make(chan struct{})
	workflow.RegisterOn(e, "pay", func(wf *workflow.Run, _ emptyIn) error {
		if _, err := workflow.AwaitEvent[bool](wf, "approved"); err != nil {
			return err
		}
		_, err := workflow.Step(wf, "charge", func(context.Context) (int, error) {
			atomic.AddInt32(&charges, 1)
			<-gate
			return 1, nil
		})
		return err
	})
	st, err := e.Start(ctx, "pay", emptyIn{})
	if err != nil || st.Status != workflow.StatusWaitingEvent {
		t.Fatalf("start: %v %+v", err, st)
	}
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) { defer wg.Done(); _, errs[i] = e.Signal(ctx, st.ID, "approved", true) }(i)
	}
	time.Sleep(50 * time.Millisecond)
	close(gate)
	wg.Wait()
	if n := atomic.LoadInt32(&charges); n != 1 {
		t.Fatalf("charge step executed %d times, want 1", n)
	}
	ok, refused := 0, 0
	for _, err := range errs {
		switch {
		case err == nil:
			ok++
		case errors.Is(err, workflow.ErrNotWaiting):
			refused++
		default:
			t.Fatalf("unexpected signal error %v", err)
		}
	}
	if ok != 1 || refused != 1 {
		t.Fatalf("want one delivered and one refused signal, got ok=%d refused=%d", ok, refused)
	}
	final, _ := e.Store.LoadRun(ctx, st.ID)
	if final.Status != workflow.StatusCompleted {
		t.Fatalf("expected completed, got %+v", final)
	}
}

// Finding 18: Signal on a completed/failed run, or a duplicate event, must not re-run the body.
func TestSignalRefusesFinishedRunsAndDuplicates(t *testing.T) {
	ctx := context.Background()
	e := workflow.NewEngine(workflow.NewMemoryJournal())
	var bodyRuns int32
	workflow.RegisterOn(e, "w", func(wf *workflow.Run, _ emptyIn) error {
		atomic.AddInt32(&bodyRuns, 1)
		_, err := workflow.Step(wf, "s", func(context.Context) (int, error) { return 1, nil })
		return err
	})
	st, err := e.Start(ctx, "w", emptyIn{})
	if err != nil || st.Status != workflow.StatusCompleted {
		t.Fatalf("start: %v %+v", err, st)
	}
	st2, err := e.Signal(ctx, st.ID, "anything", 1)
	if !errors.Is(err, workflow.ErrNotWaiting) || st2.Status != workflow.StatusCompleted {
		t.Fatalf("expected ErrNotWaiting on completed run, got %v %+v", err, st2)
	}
	if n := atomic.LoadInt32(&bodyRuns); n != 1 {
		t.Fatalf("body re-ran on Signal of completed run: %d", n)
	}
	if loaded, _ := e.Store.LoadRun(ctx, st.ID); loaded.Status != workflow.StatusCompleted || len(loaded.Events) != 0 {
		t.Fatalf("completed run mutated by refused signal: %+v", loaded)
	}

	workflow.RegisterOn(e, "fails", func(wf *workflow.Run, _ emptyIn) error { return errors.New("boom") })
	stF, err := e.Start(ctx, "fails", emptyIn{})
	if err == nil || stF.Status != workflow.StatusFailed {
		t.Fatalf("expected failed run, got %v %+v", err, stF)
	}
	if _, err := e.Signal(ctx, stF.ID, "x", 1); !errors.Is(err, workflow.ErrNotWaiting) {
		t.Fatalf("expected ErrNotWaiting on failed run, got %v", err)
	}

	workflow.RegisterOn(e, "two", func(wf *workflow.Run, _ emptyIn) error {
		if _, err := workflow.AwaitEvent[int](wf, "a"); err != nil {
			return err
		}
		_, err := workflow.AwaitEvent[int](wf, "b")
		return err
	})
	stT, _ := e.Start(ctx, "two", emptyIn{})
	if stT, err = e.Signal(ctx, stT.ID, "a", 1); err != nil || stT.WaitingEvent != "b" {
		t.Fatalf("expected waiting for b, got %v %+v", err, stT)
	}
	if _, err := e.Signal(ctx, stT.ID, "a", 2); !errors.Is(err, workflow.ErrNotWaiting) || !strings.Contains(err.Error(), "already delivered") {
		t.Fatalf("expected duplicate-event refusal, got %v", err)
	}
}

// Events arriving before the workflow awaits them are buffered, not lost and not executed early.
func TestSignalBuffersEarlyEvents(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	e := workflow.NewEngine(workflow.NewMemoryJournal())
	e.NowFunc = func() time.Time { return now }
	var bodyRuns int32
	workflow.RegisterOn(e, "buf", func(wf *workflow.Run, _ emptyIn) error {
		atomic.AddInt32(&bodyRuns, 1)
		if err := wf.Sleep("nap", time.Hour); err != nil {
			return err
		}
		if _, err := workflow.AwaitEvent[string](wf, "a"); err != nil {
			return err
		}
		_, err := workflow.AwaitEvent[string](wf, "b")
		return err
	})
	st, _ := e.Start(ctx, "buf", emptyIn{})
	got, err := e.Signal(ctx, st.ID, "b", "early-b")
	if err != nil || got.Status != workflow.StatusSleeping || atomic.LoadInt32(&bodyRuns) != 1 {
		t.Fatalf("expected buffered event on sleeping run, got %v %+v runs=%d", err, got, bodyRuns)
	}
	now = now.Add(2 * time.Hour)
	if n, err := e.Tick(ctx); err != nil || n != 1 {
		t.Fatalf("tick: %d %v", n, err)
	}
	if got, _ = e.Store.LoadRun(ctx, st.ID); got.WaitingEvent != "a" {
		t.Fatalf("expected waiting for a, got %+v", got)
	}
	got, err = e.Signal(ctx, st.ID, "a", "x")
	if err != nil || got.Status != workflow.StatusCompleted {
		t.Fatalf("expected completion consuming buffered b, got %v %+v", err, got)
	}
}

// A run left "running" by a crashed executor is resumed by a Signal holding its lease.
func TestSignalResumesInterruptedRun(t *testing.T) {
	ctx := context.Background()
	e := workflow.NewEngine(workflow.NewMemoryJournal())
	workflow.RegisterOn(e, "crashy", func(wf *workflow.Run, _ emptyIn) error {
		_, err := workflow.AwaitEvent[int](wf, "go")
		return err
	})
	_ = e.Store.SaveRun(ctx, workflow.RunState{ID: "wf_crashed", Name: "crashy", Status: workflow.StatusRunning})
	st, err := e.Signal(ctx, "wf_crashed", "go", 1)
	if err != nil || st.Status != workflow.StatusCompleted {
		t.Fatalf("expected interrupted run to complete, got %v %+v", err, st)
	}
}

// Concurrent Tick/Resume on a due sleeping run execute the post-sleep step once.
func TestConcurrentTickAndResumeExecuteOnce(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	e := workflow.NewEngine(workflow.NewMemoryJournal())
	e.NowFunc = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	var after int32
	workflow.RegisterOn(e, "sleepy", func(wf *workflow.Run, _ emptyIn) error {
		if err := wf.Sleep("nap", time.Minute); err != nil {
			return err
		}
		_, err := workflow.Step(wf, "after", func(context.Context) (bool, error) {
			atomic.AddInt32(&after, 1)
			time.Sleep(10 * time.Millisecond)
			return true, nil
		})
		return err
	})
	st, _ := e.Start(ctx, "sleepy", emptyIn{})
	mu.Lock()
	now = now.Add(time.Hour)
	mu.Unlock()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() { defer wg.Done(); _, _ = e.Tick(ctx) }()
		go func() { defer wg.Done(); _, _ = e.Resume(ctx, st.ID) }()
	}
	wg.Wait()
	if n := atomic.LoadInt32(&after); n != 1 {
		t.Fatalf("post-sleep step executed %d times, want 1", n)
	}
}

// While one executor runs a run: Tick skips it and a waiting Resume honours ctx cancellation.
func TestLocalLeaseSkipsAndCancels(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	e := workflow.NewEngine(workflow.NewMemoryJournal())
	e.NowFunc = func() time.Time { return now }
	gate, entered := make(chan struct{}), make(chan struct{})
	workflow.RegisterOn(e, "block", func(wf *workflow.Run, _ emptyIn) error {
		if err := wf.Sleep("nap", time.Minute); err != nil {
			return err
		}
		_, err := workflow.Step(wf, "slow", func(context.Context) (bool, error) {
			close(entered)
			<-gate
			return true, nil
		})
		return err
	})
	st, _ := e.Start(ctx, "block", emptyIn{})
	now = now.Add(time.Hour)
	done := make(chan error, 1)
	go func() { _, err := e.Resume(ctx, st.ID); done <- err }()
	<-entered
	if n, err := e.Tick(ctx); err != nil || n != 0 {
		t.Fatalf("Tick must skip a leased run, got %d %v", n, err)
	}
	cctx, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	if _, err := e.Resume(cctx, st.ID); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected ctx deadline while waiting for lease, got %v", err)
	}
	close(gate)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// Final SaveRun errors are no longer swallowed.
func TestExecuteReturnsFinalSaveErrors(t *testing.T) {
	ctx := context.Background()
	ws := &wrapJournalStore{base: workflow.NewMemoryJournal()}
	e := workflow.NewEngine(ws)
	workflow.RegisterOn(e, "ok", func(*workflow.Run, emptyIn) error { return nil })
	workflow.RegisterOn(e, "wait", func(wf *workflow.Run, _ emptyIn) error {
		_, err := workflow.AwaitEvent[int](wf, "x")
		return err
	})
	workflow.RegisterOn(e, "bad", func(*workflow.Run, emptyIn) error { return errors.New("bad body") })
	for _, name := range []string{"ok", "wait", "bad"} {
		ws.saveCalls, ws.saveErrAt = 0, 2
		_, err := e.Start(ctx, name, emptyIn{})
		if err == nil || !strings.Contains(err.Error(), "save failed") {
			t.Fatalf("%s: expected final save error, got %v", name, err)
		}
	}
}

// MemoryJournal lease primitives.
func TestMemoryJournalLeases(t *testing.T) {
	ctx := context.Background()
	m := workflow.NewMemoryJournal()
	if _, err := m.AcquireRun(ctx, "missing", "a", time.Minute); err == nil {
		t.Fatal("expected not found")
	}
	_ = m.SaveRun(ctx, workflow.RunState{ID: "r"})
	if ok, _ := m.AcquireRun(ctx, "r", "a", time.Minute); !ok {
		t.Fatal("a should acquire")
	}
	if ok, _ := m.AcquireRun(ctx, "r", "b", time.Minute); ok {
		t.Fatal("b must not acquire a held lease")
	}
	if ok, _ := m.AcquireRun(ctx, "r", "a", time.Minute); !ok {
		t.Fatal("a should renew")
	}
	_ = m.ReleaseRun(ctx, "r", "b") // not the owner: no-op
	if ok, _ := m.AcquireRun(ctx, "r", "b", time.Minute); ok {
		t.Fatal("release by non-owner must not free the lease")
	}
	_ = m.ReleaseRun(ctx, "r", "a")
	if ok, _ := m.AcquireRun(ctx, "r", "b", time.Millisecond); !ok {
		t.Fatal("b should acquire after release")
	}
	time.Sleep(3 * time.Millisecond)
	if ok, _ := m.AcquireRun(ctx, "r", "c", time.Minute); !ok {
		t.Fatal("c should take over an expired lease")
	}
	if workflow.LeaseOwner(ctx) != "" {
		t.Fatal("LeaseOwner outside execution must be empty")
	}
}

type failLocker struct {
	*workflow.MemoryJournal
	err     error
	loadErr error
	stale   []workflow.RunState
}

func (f *failLocker) AcquireRun(ctx context.Context, id, owner string, ttl time.Duration) (bool, error) {
	if f.err != nil {
		return false, f.err
	}
	return f.MemoryJournal.AcquireRun(ctx, id, owner, ttl)
}

func (f *failLocker) LoadRun(ctx context.Context, id string) (*workflow.RunState, error) {
	if f.loadErr != nil {
		return nil, f.loadErr
	}
	return f.MemoryJournal.LoadRun(ctx, id)
}

func (f *failLocker) DueSleeping(ctx context.Context, now time.Time) ([]workflow.RunState, error) {
	if f.stale != nil {
		return f.stale, nil
	}
	return f.MemoryJournal.DueSleeping(ctx, now)
}

func TestLeaseAndLoadErrorsPropagate(t *testing.T) {
	ctx := context.Background()
	fl := &failLocker{MemoryJournal: workflow.NewMemoryJournal()}
	e := workflow.NewEngine(fl)
	workflow.RegisterOn(e, "w", func(wf *workflow.Run, _ emptyIn) error {
		_, err := workflow.AwaitEvent[int](wf, "x")
		return err
	})
	st, err := e.Start(ctx, "w", emptyIn{})
	if err != nil {
		t.Fatal(err)
	}
	fl.loadErr = errors.New("load failed")
	if _, err := e.Resume(ctx, st.ID); err == nil {
		t.Fatal("Resume must surface LoadRun error")
	}
	if _, err := e.Signal(ctx, st.ID, "x", 1); err == nil {
		t.Fatal("Signal must surface LoadRun error")
	}
	fl.loadErr = nil
	fl.err = errors.New("lease store down")
	if _, err := e.Start(ctx, "w", emptyIn{}); !errors.Is(err, fl.err) {
		t.Fatalf("Start must surface lease error, got %v", err)
	}
	if _, err := e.Signal(ctx, st.ID, "x", 1); !errors.Is(err, fl.err) {
		t.Fatalf("Signal must surface lease error, got %v", err)
	}
	fl.err = nil
	// Tick re-checks status under the lease: a stale "due" snapshot of a waiting run is skipped.
	fl.stale = []workflow.RunState{*st}
	if n, err := e.Tick(ctx); err != nil || n != 0 {
		t.Fatalf("stale due run must be skipped, got %d %v", n, err)
	}
	if _, err := fl.MemoryJournal.LoadRun(ctx, "missing"); err == nil {
		t.Fatal("expected not found")
	}
}

// A journal row whose state has no step map (e.g. hand-written/legacy JSON) must not panic in Step.
func TestDatabaseJournalNilJournalResume(t *testing.T) {
	ctx := context.Background()
	conn, stub := openWFStubConn(t, "niljournal")
	dj := workflow.NewDatabaseJournal(conn)
	e := workflow.NewEngine(dj)
	workflow.RegisterOn(e, "legacy", func(wf *workflow.Run, _ emptyIn) error {
		_, err := workflow.Step(wf, "s", func(context.Context) (int, error) { return 1, nil })
		return err
	})
	if err := dj.SaveRun(ctx, workflow.RunState{ID: "wf_legacy", Name: "legacy", Status: workflow.StatusRunning}); err != nil {
		t.Fatal(err)
	}
	stub.mu.Lock()
	r := stub.rows["wf_legacy"]
	r.stateJSON = `{"id":"wf_legacy","name":"legacy","status":"running"}`
	stub.rows["wf_legacy"] = r
	stub.mu.Unlock()
	st, err := e.Resume(ctx, "wf_legacy")
	if err != nil || st.Status != workflow.StatusCompleted {
		t.Fatalf("expected completion, got %v %+v", err, st)
	}
}

// The in-process wait is bounded by LeaseWait too (e.g. a workflow body signalling its own run).
func TestLocalLeaseWaitBounded(t *testing.T) {
	ctx := context.Background()
	e := workflow.NewEngine(&wrapJournalStore{base: workflow.NewMemoryJournal()}) // no RunLocker
	e.LeaseWait = 20 * time.Millisecond
	var inner error
	workflow.RegisterOn(e, "self", func(wf *workflow.Run, _ emptyIn) error {
		_, inner = e.Signal(ctx, wf.ID, "x", 1)
		return nil
	})
	if _, err := e.Start(ctx, "self", emptyIn{}); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(inner, workflow.ErrRunLocked) {
		t.Fatalf("expected ErrRunLocked for self-signal, got %v", inner)
	}
}
