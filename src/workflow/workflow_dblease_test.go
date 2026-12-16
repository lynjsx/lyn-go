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

func registerCharge(e *workflow.Engine, charges *int32, gate <-chan struct{}) {
	workflow.RegisterOn(e, "dbpay", func(wf *workflow.Run, _ emptyIn) error {
		if _, err := workflow.AwaitEvent[bool](wf, "go"); err != nil {
			return err
		}
		_, err := workflow.Step(wf, "charge", func(context.Context) (int, error) {
			atomic.AddInt32(charges, 1)
			if gate != nil {
				<-gate
			}
			return 1, nil
		})
		return err
	})
}

// Two engines (= two processes) sharing a DatabaseJournal: the DB lease admits one executor.
func TestDatabaseJournalLeaseAcrossEngines(t *testing.T) {
	ctx := context.Background()
	conn, stub := openWFStubConn(t, "lease_engines")
	dj := workflow.NewDatabaseJournal(conn)
	engA, engB := workflow.NewEngine(dj), workflow.NewEngine(workflow.NewDatabaseJournal(conn))
	engB.LeaseWait = 40 * time.Millisecond
	var charges int32
	gate, entered := make(chan struct{}), make(chan struct{})
	registerCharge(engA, &charges, nil)
	workflow.RegisterOn(engA, "dbpay", func(wf *workflow.Run, _ emptyIn) error {
		if _, err := workflow.AwaitEvent[bool](wf, "go"); err != nil {
			return err
		}
		_, err := workflow.Step(wf, "charge", func(context.Context) (int, error) {
			atomic.AddInt32(&charges, 1)
			close(entered)
			<-gate
			return 1, nil
		})
		return err
	})
	registerCharge(engB, &charges, nil)

	st, err := engA.Start(ctx, "dbpay", emptyIn{})
	if err != nil || st.Status != workflow.StatusWaitingEvent {
		t.Fatalf("start: %v %+v", err, st)
	}
	if stub.alters != 2 {
		t.Fatalf("expected lease columns to be added to the legacy table, alters=%d", stub.alters)
	}
	done := make(chan error, 1)
	go func() { _, err := engA.Signal(ctx, st.ID, "go", true); done <- err }()
	<-entered
	if _, err := engB.Signal(ctx, st.ID, "go", true); !errors.Is(err, workflow.ErrRunLocked) {
		t.Fatalf("engine B must not run a leased run, got %v", err)
	}
	if _, err := engB.Resume(ctx, st.ID); !errors.Is(err, workflow.ErrRunLocked) {
		t.Fatalf("engine B Resume must not run a leased run, got %v", err)
	}
	close(gate)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := engB.Signal(ctx, st.ID, "go", true); !errors.Is(err, workflow.ErrNotWaiting) {
		t.Fatalf("expected ErrNotWaiting after completion, got %v", err)
	}
	if charges != 1 {
		t.Fatalf("charge executed %d times", charges)
	}
	stub.mu.Lock()
	row := stub.rows[st.ID]
	stub.mu.Unlock()
	if row.lockedBy != "" || row.status != string(workflow.StatusCompleted) {
		t.Fatalf("lease not released / wrong status: %+v", row)
	}
}

// Concurrent signals from two engines: exactly one executes the step; the other waits then is refused.
func TestDatabaseJournalConcurrentSignals(t *testing.T) {
	for _, drv := range []string{"wfstub", "wfstub_postgres", "wfstub_mysql", "wfstub_sqlsrv"} {
		t.Run(drv, func(t *testing.T) {
			ctx := context.Background()
			conn, _ := openWFStubConnDriver(t, drv, "conc_"+drv)
			var charges int32
			engA := workflow.NewEngine(workflow.NewDatabaseJournal(conn))
			engB := workflow.NewEngine(workflow.NewDatabaseJournal(conn))
			registerCharge(engA, &charges, nil)
			registerCharge(engB, &charges, nil)
			st, err := engA.Start(ctx, "dbpay", emptyIn{})
			if err != nil {
				t.Fatal(err)
			}
			var wg sync.WaitGroup
			var ok, refused int32
			for _, e := range []*workflow.Engine{engA, engB, engA, engB} {
				wg.Add(1)
				go func(e *workflow.Engine) {
					defer wg.Done()
					_, err := e.Signal(ctx, st.ID, "go", true)
					switch {
					case err == nil:
						atomic.AddInt32(&ok, 1)
					case errors.Is(err, workflow.ErrNotWaiting):
						atomic.AddInt32(&refused, 1)
					default:
						t.Errorf("unexpected %v", err)
					}
				}(e)
			}
			wg.Wait()
			if charges != 1 || ok != 1 || refused != 3 {
				t.Fatalf("charges=%d ok=%d refused=%d", charges, ok, refused)
			}
		})
	}
}

func TestDatabaseJournalLeaseExpiryTickAndCancel(t *testing.T) {
	ctx := context.Background()
	conn, stub := openWFStubConn(t, "lease_expiry")
	dj := workflow.NewDatabaseJournal(conn)
	now := time.Now()
	e := workflow.NewEngine(dj)
	e.NowFunc = func() time.Time { return now }
	e.LeaseTTL = 3 * time.Millisecond // heartbeat renews every 1ms while executing
	workflow.RegisterOn(e, "nap", func(wf *workflow.Run, _ emptyIn) error {
		if err := wf.Sleep("s", time.Minute); err != nil {
			return err
		}
		_, err := workflow.Step(wf, "slow", func(context.Context) (bool, error) {
			time.Sleep(15 * time.Millisecond)
			return true, nil
		})
		return err
	})
	st, err := e.Start(ctx, "nap", emptyIn{})
	if err != nil || st.Status != workflow.StatusSleeping {
		t.Fatalf("start: %v %+v", err, st)
	}
	now = now.Add(time.Hour)

	// Another process holds the lease: Tick skips, a waiting Resume honours ctx.
	if ok, err := dj.AcquireRun(ctx, st.ID, "other", time.Hour); !ok || err != nil {
		t.Fatalf("acquire: %v %v", ok, err)
	}
	if n, _ := e.Tick(ctx); n != 0 {
		t.Fatalf("Tick must skip leased run, resumed %d", n)
	}
	cctx, cancel := context.WithTimeout(ctx, 30*time.Millisecond)
	defer cancel()
	if _, err := e.Resume(cctx, st.ID); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected deadline, got %v", err)
	}
	// The other process "crashes": its lease expires and we take over.
	_ = dj.ReleaseRun(ctx, st.ID, "other")
	if ok, _ := dj.AcquireRun(ctx, st.ID, "dead", time.Millisecond); !ok {
		t.Fatal("dead owner acquire")
	}
	time.Sleep(3 * time.Millisecond)
	before := stub.acquireCalls
	if n, err := e.Tick(ctx); err != nil || n != 1 {
		t.Fatalf("expected takeover by Tick, got %d %v", n, err)
	}
	if stub.acquireCalls-before < 3 {
		t.Fatalf("expected heartbeat renewals during the slow step, got %d acquire calls", stub.acquireCalls-before)
	}
	if _, err := e.Resume(ctx, "wf_missing"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("expected not found, got %v", err)
	}
}

// Fencing: an executor whose lease was stolen gets ErrLeaseLost instead of clobbering the row.
func TestDatabaseJournalFencedSaveRun(t *testing.T) {
	ctx := context.Background()
	conn, stub := openWFStubConn(t, "fence")
	e := workflow.NewEngine(workflow.NewDatabaseJournal(conn))
	workflow.RegisterOn(e, "f", func(wf *workflow.Run, _ emptyIn) error {
		_, err := workflow.Step(wf, "s", func(context.Context) (int, error) {
			stub.mu.Lock()
			r := stub.rows[wf.ID]
			r.lockedBy, r.lockedUntil = "thief", time.Now().Add(time.Hour).UnixMilli()
			r.stateJSON = `{"id":"` + wf.ID + `","name":"f","status":"running","note":"thief"}`
			stub.rows[wf.ID] = r
			stub.mu.Unlock()
			return 1, nil
		})
		return err
	})
	st, err := e.Start(ctx, "f", emptyIn{})
	if !errors.Is(err, workflow.ErrLeaseLost) {
		t.Fatalf("expected ErrLeaseLost, got %v %+v", err, st)
	}
	stub.mu.Lock()
	defer stub.mu.Unlock()
	if r := stub.rows[st.ID]; !strings.Contains(r.stateJSON, "thief") || r.lockedBy != "thief" {
		t.Fatalf("stale executor overwrote the run: %+v", r)
	}
}

// MySQL reports 0 affected rows for unchanged UPDATEs; leases and saves must still work.
func TestDatabaseJournalZeroAffectedRows(t *testing.T) {
	ctx := context.Background()
	conn, stub := openWFStubConnDriver(t, "wfstub_mysql", "zero")
	stub.zeroAffected = true
	dj := workflow.NewDatabaseJournal(conn)
	var charges int32
	e := workflow.NewEngine(dj)
	registerCharge(e, &charges, nil)
	st, err := e.Start(ctx, "dbpay", emptyIn{})
	if err != nil {
		t.Fatal(err)
	}
	if st, err = e.Signal(ctx, st.ID, "go", true); err != nil || st.Status != workflow.StatusCompleted || charges != 1 {
		t.Fatalf("zero-affected lifecycle: %v %+v", err, st)
	}
	if ok, _ := dj.AcquireRun(ctx, st.ID, "x", time.Hour); !ok {
		t.Fatal("x acquire")
	}
	if ok, err := dj.AcquireRun(ctx, st.ID, "y", time.Hour); ok || err != nil {
		t.Fatalf("y must not acquire: %v %v", ok, err)
	}
	stub.zeroAffected, stub.affectedErr = false, true
	if ok, _ := dj.AcquireRun(ctx, st.ID, "x", time.Hour); !ok {
		t.Fatal("x renew with RowsAffected error")
	}
}

func TestDatabaseJournalEnsureAndQueryErrors(t *testing.T) {
	ctx := context.Background()
	conn, stub := openWFStubConn(t, "ensure_err")
	dj := workflow.NewDatabaseJournal(conn)
	stub.createErr = errors.New("create failed")
	if _, err := dj.LoadRun(ctx, "x"); err == nil {
		t.Fatal("LoadRun must surface ensure error")
	}
	if _, err := dj.ListRuns(ctx); err == nil {
		t.Fatal("ListRuns ensure error")
	}
	if _, err := dj.DueSleeping(ctx, time.Now()); err == nil {
		t.Fatal("DueSleeping ensure error")
	}
	if err := dj.SaveRun(ctx, workflow.RunState{ID: "x"}); err == nil {
		t.Fatal("SaveRun ensure error")
	}
	if _, err := dj.AcquireRun(ctx, "x", "o", time.Minute); err == nil {
		t.Fatal("AcquireRun ensure error")
	}
	if err := dj.ReleaseRun(ctx, "x", "o"); err == nil {
		t.Fatal("ReleaseRun ensure error")
	}
	stub.createErr = nil
	stub.alterErr = errors.New("alter denied")
	if err := dj.SaveRun(ctx, workflow.RunState{ID: "x"}); err == nil || !strings.Contains(err.Error(), "lease columns") {
		t.Fatalf("expected lease column error, got %v", err)
	}
	stub.alterErr = nil
	if err := dj.SaveRun(ctx, workflow.RunState{ID: "x"}); err != nil {
		t.Fatal(err)
	}
	// A second journal on an already-upgraded table does not ALTER again.
	alters := stub.alters
	if _, err := workflow.NewDatabaseJournal(conn).LoadRun(ctx, "x"); err != nil || stub.alters != alters {
		t.Fatalf("re-ensure: %v alters %d->%d", err, alters, stub.alters)
	}

	// Lock holder query errors.
	if ok, _ := dj.AcquireRun(ctx, "x", "holder", time.Hour); !ok {
		t.Fatal("holder acquire")
	}
	stub.queryErr = errors.New("query failed")
	if _, err := dj.AcquireRun(ctx, "x", "other", time.Hour); err == nil {
		t.Fatal("expected holder query error in AcquireRun")
	}
	if err := dj.SaveRun(ctx, workflow.RunState{ID: "new"}); err == nil {
		t.Fatal("expected holder query error in SaveRun")
	}
	stub.queryErr = nil
	stub.execErr = errors.New("exec failed")
	if _, err := dj.AcquireRun(ctx, "x", "other", time.Hour); err == nil {
		t.Fatal("expected exec error in AcquireRun")
	}
	stub.execErr = nil
	if _, err := dj.AcquireRun(ctx, "missing", "o", time.Hour); err == nil {
		t.Fatal("expected not found")
	}
}
