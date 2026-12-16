package workflow_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lyn-framework/lyn-go/src/db"
	"github.com/lyn-framework/lyn-go/src/workflow"
)

func TestDurableWorkflowJournalingSleepAndEventSignal(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)

	eng := workflow.NewEngine(workflow.NewMemoryJournal())
	eng.NowFunc = func() time.Time { return now }

	var stepEvents []string
	eng.OnStep = func(_ context.Context, _, _, stepName string, replayed bool, _ time.Duration, err error) {
		stepEvents = append(stepEvents, fmt.Sprintf("%s:replay=%v:err=%v", stepName, replayed, err != nil))
	}

	var step1Runs, step2Runs, step3Runs atomic.Int32

	type OrderInput struct {
		OrderID string `json:"orderId"`
	}
	var finalResult string
	var suspendMsg string

	workflow.RegisterOn(eng, "OrderFulfillment", func(wf *workflow.Run, in OrderInput) error {
		chargeID, err := workflow.Step(wf, "charge-card", func(context.Context) (string, error) {
			step1Runs.Add(1)
			return "ch_" + in.OrderID, nil
		})
		if err != nil {
			return err
		}
		if err := wf.Sleep("cooling-period", 24*time.Hour); err != nil {
			suspendMsg = err.Error()
			return err
		}
		approved, err := workflow.AwaitEvent[bool](wf, "warehouse.packed")
		if err != nil {
			return err
		}
		shipCode, err := workflow.Step(wf, "create-shipment", func(context.Context) (string, error) {
			step2Runs.Add(1)
			if approved {
				return "ship_" + chargeID, nil
			}
			return "cancelled", nil
		})
		if err != nil {
			return err
		}
		_, err = workflow.Step(wf, "notify", func(context.Context) (bool, error) {
			step3Runs.Add(1)
			finalResult = shipCode
			return true, nil
		})
		return err
	})

	// 1. Start -> executes step 1, suspends at 24h Sleep
	st, err := eng.Start(ctx, "OrderFulfillment", OrderInput{OrderID: "42"})
	if err != nil || st.Status != workflow.StatusSleeping {
		t.Fatalf("expected StatusSleeping, got %v %+v", err, st)
	}
	if !strings.Contains(suspendMsg, "sleeping") {
		t.Fatalf("expected suspendSignal.Error() to contain sleeping, got %q", suspendMsg)
	}
	if step1Runs.Load() != 1 || step2Runs.Load() != 0 {
		t.Fatalf("unexpected step counts after start: %d %d", step1Runs.Load(), step2Runs.Load())
	}

	// 1b. Resume BEFORE wakeAt -> replays step 1, stays sleeping
	stEarly, err := eng.Resume(ctx, st.ID)
	if err != nil || stEarly.Status != workflow.StatusSleeping {
		t.Fatalf("expected still sleeping on early Resume, got %v %+v", err, stEarly)
	}
	if step1Runs.Load() != 1 {
		t.Fatalf("step 1 must not re-run on early Resume, got %d", step1Runs.Load())
	}

	// 2. Advance clock 25h and Tick -> replays step 1 from journal, suspends waiting for event
	now = now.Add(25 * time.Hour)
	resumed, err := eng.Tick(ctx)
	if err != nil || resumed != 1 {
		t.Fatalf("expected 1 resumed workflow, got %d %v", resumed, err)
	}
	st, _ = eng.Store.LoadRun(ctx, st.ID)
	if st.Status != workflow.StatusWaitingEvent || st.WaitingEvent != "warehouse.packed" {
		t.Fatalf("expected waiting for warehouse.packed, got %+v", st)
	}
	if step1Runs.Load() != 1 {
		t.Fatalf("journaled step 1 must NOT re-execute on resume! ran %d times", step1Runs.Load())
	}

	// 3. Deliver external webhook event -> finishes steps 2 & 3 cleanly
	st, err = eng.Signal(ctx, st.ID, "warehouse.packed", true)
	if err != nil || st.Status != workflow.StatusCompleted {
		t.Fatalf("expected StatusCompleted, got %v %+v", err, st)
	}
	if step1Runs.Load() != 1 || step2Runs.Load() != 1 || step3Runs.Load() != 1 || finalResult != "ship_ch_42" {
		t.Fatalf("unexpected final workflow execution: runs=(%d,%d,%d) result=%q",
			step1Runs.Load(), step2Runs.Load(), step3Runs.Load(), finalResult)
	}

	// 4. Resume on already-completed run is a no-op returning StatusCompleted
	stDone, err := eng.Resume(ctx, st.ID)
	if err != nil || stDone.Status != workflow.StatusCompleted {
		t.Fatalf("expected Resume on completed run to return StatusCompleted, got %v %+v", err, stDone)
	}

	// 5. ListRuns on MemoryJournal
	runs, err := eng.Store.ListRuns(ctx)
	if err != nil || len(runs) != 1 || runs[0].ID != st.ID {
		t.Fatalf("unexpected ListRuns: %+v %v", runs, err)
	}
	// Verify StepHook saw both fresh & replayed steps
	joined := strings.Join(stepEvents, ",")
	if !strings.Contains(joined, "charge-card:replay=false") || !strings.Contains(joined, "charge-card:replay=true") {
		t.Fatalf("expected both fresh and replayed step hook events, got %s", joined)
	}
}

// Configurable failing/wrapping JournalStore for error branch coverage
type wrapJournalStore struct {
	base           workflow.JournalStore
	saveErrAt      int // 1-based call index to fail SaveRun (0 = never)
	saveCalls      int
	loadErr        error
	dueErr         error
	stripEventsNil bool
}

func (w *wrapJournalStore) SaveRun(ctx context.Context, st workflow.RunState) error {
	w.saveCalls++
	if w.saveErrAt > 0 && w.saveCalls == w.saveErrAt {
		return errors.New("save failed")
	}
	return w.base.SaveRun(ctx, st)
}

func (w *wrapJournalStore) LoadRun(ctx context.Context, id string) (*workflow.RunState, error) {
	if w.loadErr != nil {
		return nil, w.loadErr
	}
	st, err := w.base.LoadRun(ctx, id)
	if err == nil && st != nil && w.stripEventsNil {
		w.stripEventsNil = false
		st.Events = nil
	}
	return st, err
}

func (w *wrapJournalStore) ListRuns(ctx context.Context) ([]workflow.RunState, error) {
	return w.base.ListRuns(ctx)
}

func (w *wrapJournalStore) DueSleeping(ctx context.Context, now time.Time) ([]workflow.RunState, error) {
	if w.dueErr != nil {
		return nil, w.dueErr
	}
	return w.base.DueSleeping(ctx, now)
}

func TestWorkflowEngineEdgeCasesAndErrors(t *testing.T) {
	ctx := context.Background()

	// Default Register & NewEngine(nil) + default NowFunc (nil -> time.Now())
	workflow.Register("DefaultWF", func(_ *workflow.Run, in string) error {
		if in != "ok" {
			return errors.New("unexpected input")
		}
		return nil
	})
	stDef, err := workflow.Default.Start(ctx, "DefaultWF", "ok")
	if err != nil || stDef.Status != workflow.StatusCompleted {
		t.Fatalf("Default workflow failed: %v %+v", err, stDef)
	}

	eng := workflow.NewEngine(nil) // nil store defaults to MemoryJournal

	// Unregistered workflow
	if _, err := eng.Start(ctx, "NoSuchWorkflow", nil); err == nil {
		t.Fatal("expected error for unregistered workflow")
	}
	// Start input json.Marshal error
	if _, err := eng.Start(ctx, "NoSuchWorkflow", make(chan int)); err == nil {
		t.Fatal("expected marshal error on Start")
	}
	// Resume & Signal unknown runID
	if _, err := eng.Resume(ctx, "wf_unknown"); err == nil {
		t.Fatal("expected LoadRun error on Resume")
	}
	if _, err := eng.Signal(ctx, "wf_unknown", "ev", 1); err == nil {
		t.Fatal("expected LoadRun error on Signal")
	}

	// Input decode error in RegisterOn
	type NumInput struct {
		Count int `json:"count"`
	}
	workflow.RegisterOn(eng, "NumWF", func(_ *workflow.Run, _ NumInput) error { return nil })
	stBadIn, err := eng.Start(ctx, "NumWF", "not-an-object")
	if err == nil || stBadIn.Status != workflow.StatusFailed {
		t.Fatalf("expected input decode failure, got err=%v st=%+v", err, stBadIn)
	}

	// Step returns error -> StatusFailed
	workflow.RegisterOn(eng, "StepErrWF", func(wf *workflow.Run, _ any) error {
		_, err := workflow.Step(wf, "boom", func(context.Context) (string, error) {
			return "", errors.New("step failed")
		})
		return err
	})
	stStepErr, err := eng.Start(ctx, "StepErrWF", nil)
	if err == nil || stStepErr.Status != workflow.StatusFailed || stStepErr.Error != "step failed" {
		t.Fatalf("expected step failure, got err=%v st=%+v", err, stStepErr)
	}

	// Step returns unmarshalable value (chan int) -> json.Marshal error
	workflow.RegisterOn(eng, "StepMarshalErrWF", func(wf *workflow.Run, _ any) error {
		_, err := workflow.Step(wf, "bad-marshal", func(context.Context) (chan int, error) {
			return make(chan int), nil
		})
		return err
	})
	if st, err := eng.Start(ctx, "StepMarshalErrWF", nil); err == nil || st.Status != workflow.StatusFailed {
		t.Fatalf("expected step marshal error, got err=%v st=%+v", err, st)
	}

	// Step journal decode error (corrupted/mismatched journal entry)
	workflow.RegisterOn(eng, "CorruptJournalWF", func(wf *workflow.Run, _ any) error {
		_, err := workflow.Step[int](wf, "s1", func(context.Context) (int, error) { return 1, nil })
		return err
	})
	_ = eng.Store.SaveRun(ctx, workflow.RunState{
		ID:      "wf_corrupt",
		Name:    "CorruptJournalWF",
		Status:  workflow.StatusRunning,
		Journal: map[string]json.RawMessage{"s1": json.RawMessage(`"not-an-int"`)},
		Events:  map[string]json.RawMessage{},
	})
	if st, err := eng.Resume(ctx, "wf_corrupt"); err == nil || st.Status != workflow.StatusFailed {
		t.Fatalf("expected journal decode error, got err=%v st=%+v", err, st)
	}

	// AwaitEvent decode error & Signal marshal error
	workflow.RegisterOn(eng, "EventDecodeWF", func(wf *workflow.Run, _ any) error {
		_, err := workflow.AwaitEvent[int](wf, "num.event")
		return err
	})
	stWait, err := eng.Start(ctx, "EventDecodeWF", nil)
	if err != nil || stWait.Status != workflow.StatusWaitingEvent {
		t.Fatalf("expected waiting event, got %v %+v", err, stWait)
	}
	if _, err := eng.Signal(ctx, stWait.ID, "num.event", make(chan int)); err == nil {
		t.Fatal("expected Signal marshal error")
	}
	if st, err := eng.Signal(ctx, stWait.ID, "num.event", "not-an-int"); err == nil || st.Status != workflow.StatusFailed {
		t.Fatalf("expected AwaitEvent decode error, got err=%v st=%+v", err, st)
	}

	// Wrapped store error branches: Start SaveRun err, Step SaveRun err, Sleep SaveRun err, Signal nil Events & SaveRun err, Tick DueSleeping err
	ws := &wrapJournalStore{base: workflow.NewMemoryJournal(), saveErrAt: 1}
	engW := workflow.NewEngine(ws)
	workflow.RegisterOn(engW, "Simple", func(wf *workflow.Run, _ any) error {
		_, err := workflow.Step(wf, "s", func(context.Context) (string, error) { return "ok", nil })
		return err
	})
	workflow.RegisterOn(engW, "Sleeper", func(wf *workflow.Run, _ any) error {
		return wf.Sleep("nap", time.Minute)
	})
	workflow.RegisterOn(engW, "Waiter", func(wf *workflow.Run, _ any) error {
		_, err := workflow.AwaitEvent[string](wf, "go")
		return err
	})

	// Start SaveRun error (call 1)
	if _, err := engW.Start(ctx, "Simple", nil); err == nil {
		t.Fatal("expected Start SaveRun error")
	}
	// Step SaveRun error (call 1 succeeds for Start, call 2 fails inside Step)
	ws.saveCalls = 0
	ws.saveErrAt = 2
	if st, err := engW.Start(ctx, "Simple", nil); err == nil || st.Status != workflow.StatusFailed {
		t.Fatalf("expected Step SaveRun error, got err=%v st=%+v", err, st)
	}
	// Sleep SaveRun error (call 1 succeeds for Start, call 2 fails inside Sleep)
	ws.saveCalls = 0
	ws.saveErrAt = 2
	if st, err := engW.Start(ctx, "Sleeper", nil); err == nil || st.Status != workflow.StatusFailed {
		t.Fatalf("expected Sleep SaveRun error, got err=%v st=%+v", err, st)
	}
	// Signal with nil Events map + SaveRun error
	ws.saveCalls = 0
	ws.saveErrAt = 0
	stW, err := engW.Start(ctx, "Waiter", nil)
	if err != nil || stW.Status != workflow.StatusWaitingEvent {
		t.Fatalf("expected Waiter waiting, got %v %+v", err, stW)
	}
	ws.stripEventsNil = true
	ws.saveCalls = 0
	ws.saveErrAt = 1 // fail inside Signal SaveRun
	if _, err := engW.Signal(ctx, stW.ID, "go", "payload"); err == nil {
		t.Fatal("expected Signal SaveRun error")
	}
	// Signal with nil Events succeeding
	ws.saveCalls = 0
	ws.saveErrAt = 0
	if st, err := engW.Signal(ctx, stW.ID, "go", "payload"); err != nil || st.Status != workflow.StatusCompleted {
		t.Fatalf("expected Waiter completed with nil Events init, got err=%v st=%+v", err, st)
	}
	// Tick DueSleeping error
	ws.dueErr = errors.New("due query failed")
	if _, err := engW.Tick(ctx); err == nil {
		t.Fatal("expected Tick DueSleeping error")
	}
}

// -----------------------------------------------------------------------------
// Pure-Go in-memory stub database/sql/driver for testing DatabaseJournal.
// It understands the statements DatabaseJournal issues (dialect quoting/placeholders are normalized)
// and emulates RowsAffected for the compare-and-set lease and fenced SaveRun UPDATEs.

type wfStubRow struct {
	id          string
	name        string
	status      string
	stateJSON   string
	wakeAt      int64
	updatedAt   int64
	lockedBy    string
	lockedUntil int64
}

type wfStubDB struct {
	mu            sync.Mutex
	rows          map[string]wfStubRow
	execErr       error
	queryErr      error
	createErr     error
	alterErr      error // ALTER TABLE fails and lease columns never appear
	leaseCols     bool  // false emulates a table created by an older version
	alters        int
	zeroAffected  bool // MySQL-style: report 0 rows for UPDATEs
	affectedErr   bool // RowsAffected() returns an error
	acquireCalls  int
	holderQueries int
}

var (
	wfStubOnce  sync.Once
	wfStubMapMu sync.Mutex
	wfStubMap   = map[string]*wfStubDB{}
	wfPlaceRe   = regexp.MustCompile(`\$\d+|@p\d+`)
)

func openWFStubConn(t *testing.T, name string) (*db.Connection, *wfStubDB) {
	return openWFStubConnDriver(t, "wfstub", name)
}

func openWFStubConnDriver(t *testing.T, driverName, name string) (*db.Connection, *wfStubDB) {
	t.Helper()
	wfStubOnce.Do(func() {
		for _, n := range []string{"wfstub", "wfstub_postgres", "wfstub_mysql", "wfstub_sqlsrv"} {
			sql.Register(n, &wfStubDriver{})
		}
	})
	st := &wfStubDB{rows: map[string]wfStubRow{}}
	wfStubMapMu.Lock()
	wfStubMap[name] = st
	wfStubMapMu.Unlock()
	t.Cleanup(func() {
		wfStubMapMu.Lock()
		delete(wfStubMap, name)
		wfStubMapMu.Unlock()
	})
	conn, err := db.Connect(driverName, name, "wf_test_"+name)
	if err != nil {
		t.Fatal(err)
	}
	return conn, st
}

type wfStubDriver struct{}

func (d *wfStubDriver) Open(dsn string) (driver.Conn, error) {
	wfStubMapMu.Lock()
	st := wfStubMap[dsn]
	wfStubMapMu.Unlock()
	if st == nil {
		return nil, fmt.Errorf("unknown wf stub dsn %q", dsn)
	}
	return &wfStubConn{st: st}, nil
}

type wfStubConn struct{ st *wfStubDB }

func (c *wfStubConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (c *wfStubConn) Close() error                        { return nil }
func (c *wfStubConn) Begin() (driver.Tx, error)           { return wfStubTx{}, nil }

type wfStubTx struct{}

func (wfStubTx) Commit() error   { return nil }
func (wfStubTx) Rollback() error { return nil }

type wfStubResult struct {
	n   int64
	err bool
}

func (r wfStubResult) LastInsertId() (int64, error) { return 0, nil }
func (r wfStubResult) RowsAffected() (int64, error) {
	if r.err {
		return 0, errors.New("rows affected unsupported")
	}
	return r.n, nil
}

func normalizeSQL(q string) string {
	q = strings.NewReplacer("[", `"`, "]", `"`, "`", `"`).Replace(q)
	return wfPlaceRe.ReplaceAllString(q, "?")
}

func argStr(a []driver.NamedValue, i int) string { return fmt.Sprint(a[i].Value) }
func argInt(a []driver.NamedValue, i int) int64  { v, _ := a[i].Value.(int64); return v }

func (c *wfStubConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	c.st.mu.Lock()
	defer c.st.mu.Unlock()
	query = normalizeSQL(query)
	switch {
	case strings.HasPrefix(query, "PRAGMA"), strings.HasPrefix(query, "SAVEPOINT"), strings.HasPrefix(query, "RELEASE"):
		return driver.RowsAffected(0), nil
	case strings.Contains(query, "CREATE TABLE"):
		return driver.RowsAffected(0), c.st.createErr
	case strings.HasPrefix(query, "ALTER TABLE"):
		c.st.alters++
		if c.st.alterErr != nil {
			return nil, c.st.alterErr
		}
		if c.st.leaseCols {
			return nil, errors.New("duplicate column name")
		}
		if strings.Contains(query, `"locked_by"`) {
			c.st.leaseCols = true
		}
		return driver.RowsAffected(0), nil
	}
	if c.st.execErr != nil {
		return nil, c.st.execErr
	}
	res := func(n int64) driver.Result {
		if c.st.zeroAffected {
			n = 0
		}
		return wfStubResult{n: n, err: c.st.affectedErr}
	}
	switch {
	case strings.HasPrefix(query, `UPDATE "_lyn_workflow_runs" SET "locked_by" = ?, "locked_until" = ? WHERE "id" = ? AND ("locked_until" < ? OR "locked_by" = ?)`):
		c.st.acquireCalls++
		r, ok := c.st.rows[argStr(args, 2)]
		if !ok || !(r.lockedUntil < argInt(args, 3) || r.lockedBy == argStr(args, 4)) {
			return res(0), nil
		}
		r.lockedBy, r.lockedUntil = argStr(args, 0), argInt(args, 1)
		c.st.rows[r.id] = r
		return res(1), nil
	case strings.HasPrefix(query, `UPDATE "_lyn_workflow_runs" SET "locked_by" = ?, "locked_until" = ? WHERE "id" = ? AND "locked_by" = ?`):
		r, ok := c.st.rows[argStr(args, 2)]
		if !ok || r.lockedBy != argStr(args, 3) {
			return res(0), nil
		}
		r.lockedBy, r.lockedUntil = argStr(args, 0), argInt(args, 1)
		c.st.rows[r.id] = r
		return res(1), nil
	case strings.HasPrefix(query, `UPDATE "_lyn_workflow_runs" SET "name" = ?`):
		r, ok := c.st.rows[argStr(args, 5)]
		if !ok {
			return res(0), nil
		}
		if len(args) == 8 && !(r.lockedBy == argStr(args, 6) || r.lockedUntil < argInt(args, 7)) {
			return res(0), nil
		}
		r.name, r.status, r.stateJSON = argStr(args, 0), argStr(args, 1), argStr(args, 2)
		r.wakeAt, r.updatedAt = argInt(args, 3), argInt(args, 4)
		c.st.rows[r.id] = r
		return res(1), nil
	case strings.HasPrefix(query, "INSERT INTO"):
		// Sorted columns: id, name, state_json, status, updated_at, wake_at
		id := argStr(args, 0)
		if _, dup := c.st.rows[id]; dup {
			return nil, errors.New("UNIQUE constraint failed")
		}
		c.st.rows[id] = wfStubRow{
			id:        id,
			name:      argStr(args, 1),
			stateJSON: argStr(args, 2),
			status:    argStr(args, 3),
			updatedAt: argInt(args, 4),
			wakeAt:    argInt(args, 5),
		}
		return res(1), nil
	}
	return nil, fmt.Errorf("wfstub: unexpected exec %q", query)
}

func (c *wfStubConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	c.st.mu.Lock()
	defer c.st.mu.Unlock()
	query = normalizeSQL(query)
	if strings.HasPrefix(query, `SELECT locked_until, locked_by FROM`) {
		if !c.st.leaseCols {
			return nil, errors.New("no such column: locked_until")
		}
		return &wfStubRows{cols: []string{"locked_until", "locked_by"}}, nil
	}
	if c.st.queryErr != nil {
		return nil, c.st.queryErr
	}
	if strings.HasPrefix(query, `SELECT "locked_by", "locked_until" FROM`) {
		c.st.holderQueries++
		out := &wfStubRows{cols: []string{"locked_by", "locked_until"}}
		if r, ok := c.st.rows[argStr(args, 0)]; ok {
			out.vals = append(out.vals, []driver.Value{r.lockedBy, r.lockedUntil})
		}
		return out, nil
	}
	var out []wfStubRow
	switch {
	case strings.Contains(query, `"id" = ?`) && len(args) == 1:
		if r, ok := c.st.rows[argStr(args, 0)]; ok {
			out = append(out, r)
		}
	case strings.Contains(query, `"status" = ?`) && len(args) == 2:
		status := argStr(args, 0)
		nowUnix := argInt(args, 1)
		for _, r := range c.st.rows {
			if r.status == status && r.wakeAt <= nowUnix {
				out = append(out, r)
			}
		}
	default:
		for _, r := range c.st.rows {
			out = append(out, r)
		}
		sort.Slice(out, func(i, j int) bool { return out[i].updatedAt > out[j].updatedAt })
	}
	rows := &wfStubRows{cols: []string{"id", "name", "status", "state_json", "wake_at", "updated_at", "locked_by", "locked_until"}}
	for _, r := range out {
		rows.vals = append(rows.vals, []driver.Value{r.id, r.name, r.status, r.stateJSON, r.wakeAt, r.updatedAt, r.lockedBy, r.lockedUntil})
	}
	return rows, nil
}

type wfStubRows struct {
	cols []string
	vals [][]driver.Value
	idx  int
}

func (r *wfStubRows) Columns() []string { return r.cols }
func (r *wfStubRows) Close() error      { return nil }
func (r *wfStubRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.vals) {
		return io.EOF
	}
	copy(dest, r.vals[r.idx])
	r.idx++
	return nil
}

func TestDatabaseJournalFullLifecycleAndErrors(t *testing.T) {
	ctx := context.Background()
	conn, stub := openWFStubConn(t, "db_journal")
	dj := workflow.NewDatabaseJournal(conn)

	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	eng := workflow.NewEngine(dj)
	eng.NowFunc = func() time.Time { return now }

	workflow.RegisterOn(eng, "DBOrder", func(wf *workflow.Run, in string) error {
		v, err := workflow.Step(wf, "init", func(context.Context) (string, error) {
			return "init:" + in, nil
		})
		if err != nil {
			return err
		}
		if err := wf.Sleep("wait", time.Hour); err != nil {
			return err
		}
		ev, err := workflow.AwaitEvent[string](wf, "confirm")
		if err != nil {
			return err
		}
		_, err = workflow.Step(wf, "finish", func(context.Context) (string, error) {
			return v + ":" + ev, nil
		})
		return err
	})

	// Start -> Sleeping
	st, err := eng.Start(ctx, "DBOrder", "ord1")
	if err != nil || st.Status != workflow.StatusSleeping {
		t.Fatalf("expected sleeping, got %v %+v", err, st)
	}

	// DueSleeping before wakeAt returns empty
	due, err := dj.DueSleeping(ctx, now)
	if err != nil || len(due) != 0 {
		t.Fatalf("expected 0 due sleeping before wakeAt, got %d %v", len(due), err)
	}

	// Advance clock -> Tick wakes it -> WaitingEvent
	now = now.Add(2 * time.Hour)
	n, err := eng.Tick(ctx)
	if err != nil || n != 1 {
		t.Fatalf("expected 1 resumed by Tick, got %d %v", n, err)
	}

	// Signal -> Completed
	st, err = eng.Signal(ctx, st.ID, "confirm", "yes")
	if err != nil || st.Status != workflow.StatusCompleted {
		t.Fatalf("expected completed, got %v %+v", err, st)
	}

	// ListRuns & LoadRun
	runs, err := dj.ListRuns(ctx)
	if err != nil || len(runs) != 1 || runs[0].ID != st.ID {
		t.Fatalf("unexpected DB ListRuns: %+v %v", runs, err)
	}
	if _, err := dj.LoadRun(ctx, "nonexistent"); err == nil {
		t.Fatal("expected LoadRun not found error")
	}

	// SaveRun json.Marshal error (malformed json.RawMessage in Input)
	if err := dj.SaveRun(ctx, workflow.RunState{
		ID:    "bad_raw",
		Input: json.RawMessage(`{invalid`),
	}); err == nil {
		t.Fatal("expected SaveRun json.Marshal error")
	}

	// Corrupt state_json row in DB exercises LoadRun unmarshal error & ListRuns/DueSleeping skip
	stub.mu.Lock()
	stub.rows["corrupt"] = wfStubRow{
		id:        "corrupt",
		name:      "x",
		status:    string(workflow.StatusSleeping),
		stateJSON: "{not-json",
		wakeAt:    now.Unix() - 10,
		updatedAt: now.Unix(),
	}
	stub.mu.Unlock()
	if _, err := dj.LoadRun(ctx, "corrupt"); err == nil {
		t.Fatal("expected LoadRun JSON decode error")
	}
	if list, err := dj.ListRuns(ctx); err != nil || len(list) != 1 {
		t.Fatalf("expected ListRuns to skip corrupt row, got %d %v", len(list), err)
	}
	if due, err := dj.DueSleeping(ctx, now); err != nil || len(due) != 0 {
		t.Fatalf("expected DueSleeping to skip corrupt row, got %d %v", len(due), err)
	}

	// Query error paths on LoadRun, ListRuns, DueSleeping
	stub.mu.Lock()
	stub.queryErr = errors.New("db query fail")
	stub.mu.Unlock()
	if _, err := dj.LoadRun(ctx, st.ID); err == nil {
		t.Fatal("expected LoadRun query error")
	}
	if _, err := dj.ListRuns(ctx); err == nil {
		t.Fatal("expected ListRuns query error")
	}
	if _, err := dj.DueSleeping(ctx, now); err == nil {
		t.Fatal("expected DueSleeping query error")
	}

	// Exec error path on SaveRun
	stub.mu.Lock()
	stub.queryErr = nil
	stub.execErr = errors.New("db insert fail")
	stub.mu.Unlock()
	if err := dj.SaveRun(ctx, workflow.RunState{ID: "x", Name: "n", Status: workflow.StatusRunning}); err == nil {
		t.Fatal("expected SaveRun exec error")
	}
}
