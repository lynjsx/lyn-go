package workflow

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lynjsx/lyn-go/internal/owntable"
	"github.com/lynjsx/lyn-go/src/db"
)

// Status describes the lifecycle state of a durable workflow run.
type Status string

const (
	StatusRunning      Status = "running"
	StatusSleeping     Status = "sleeping"
	StatusWaitingEvent Status = "waiting_event"
	StatusCompleted    Status = "completed"
	StatusFailed       Status = "failed"
)

// RunState persists the durable state & step journal of a single workflow execution.
type RunState struct {
	ID           string                     `json:"id"`
	Name         string                     `json:"name"`
	Input        json.RawMessage            `json:"input"`
	Status       Status                     `json:"status"`
	Journal      map[string]json.RawMessage `json:"journal"` // stepName -> JSON result
	Events       map[string]json.RawMessage `json:"events"`  // eventName -> JSON payload
	WaitingEvent string                     `json:"waitingEvent,omitempty"`
	WakeAt       *time.Time                 `json:"wakeAt,omitempty"`
	Error        string                     `json:"error,omitempty"`
	CreatedAt    time.Time                  `json:"createdAt"`
	UpdatedAt    time.Time                  `json:"updatedAt"`
}

// JournalStore persists durable workflow RunStates across restarts, sleeps, and webhooks.
type JournalStore interface {
	SaveRun(ctx context.Context, st RunState) error
	LoadRun(ctx context.Context, id string) (*RunState, error)
	ListRuns(ctx context.Context) ([]RunState, error)
	DueSleeping(ctx context.Context, now time.Time) ([]RunState, error)
}

// StepHook observes individual workflow step execution for OpenTelemetry tracing & Studio.
type StepHook func(ctx context.Context, runID, workflowName, stepName string, replayed bool, dur time.Duration, err error)

type suspendSignal struct {
	status       Status
	wakeAt       *time.Time
	waitingEvent string
}

func (s *suspendSignal) Error() string { return "workflow suspended: " + string(s.status) }

// Run is passed to a workflow's Run(wf *workflow.Run) method (matching Laravel Go's durable workflows).
type Run struct {
	ID     string
	Name   string
	Ctx    context.Context
	state  *RunState
	engine *Engine
}

// Step executes fn once and journals its result under stepName.
// On resume, replay, or crash recovery, previously journaled steps return their saved result without re-running fn!
func Step[T any](wf *Run, stepName string, fn func(ctx context.Context) (T, error)) (T, error) {
	var zero T
	if raw, recorded := wf.state.Journal[stepName]; recorded {
		var cached T
		if err := json.Unmarshal(raw, &cached); err != nil {
			return zero, fmt.Errorf("workflow %s step %q decode journal: %w", wf.Name, stepName, err)
		}
		if wf.engine.OnStep != nil {
			wf.engine.OnStep(wf.Ctx, wf.ID, wf.Name, stepName, true, 0, nil)
		}
		return cached, nil
	}

	start := time.Now()
	val, err := fn(wf.Ctx)
	if wf.engine.OnStep != nil {
		wf.engine.OnStep(wf.Ctx, wf.ID, wf.Name, stepName, false, time.Since(start), err)
	}
	if err != nil {
		return zero, err
	}

	b, err := json.Marshal(val)
	if err != nil {
		return zero, err
	}
	wf.state.Journal[stepName] = b
	wf.state.UpdatedAt = time.Now()
	if err := wf.engine.Store.SaveRun(wf.Ctx, *wf.state); err != nil {
		return zero, err
	}
	return val, nil
}

// Sleep durably pauses the workflow for d. If the wake time hasn't arrived yet, the workflow suspends
// cleanly (surviving process restarts) and skips the sleep once resumed after wakeAt.
func (wf *Run) Sleep(stepName string, d time.Duration) error {
	if raw, ok := wf.state.Journal["sleep:"+stepName]; ok {
		var wakeAt time.Time
		if json.Unmarshal(raw, &wakeAt) == nil {
			if !wf.engine.now().Before(wakeAt) {
				return nil // sleep elapsed!
			}
			return &suspendSignal{status: StatusSleeping, wakeAt: &wakeAt}
		}
	}
	wakeAt := wf.engine.now().Add(d)
	b, _ := json.Marshal(wakeAt)
	wf.state.Journal["sleep:"+stepName] = b
	wf.state.Status = StatusSleeping
	wf.state.WakeAt = &wakeAt
	wf.state.UpdatedAt = wf.engine.now()
	if err := wf.engine.Store.SaveRun(wf.Ctx, *wf.state); err != nil {
		return err
	}
	return &suspendSignal{status: StatusSleeping, wakeAt: &wakeAt}
}

// AwaitEvent durably pauses the workflow until an external Signal(runID, eventName, payload) arrives.
func AwaitEvent[T any](wf *Run, eventName string) (T, error) {
	var zero T
	if raw, ok := wf.state.Events[eventName]; ok {
		var val T
		if err := json.Unmarshal(raw, &val); err != nil {
			return zero, fmt.Errorf("workflow %s event %q decode: %w", wf.Name, eventName, err)
		}
		return val, nil
	}
	return zero, &suspendSignal{status: StatusWaitingEvent, waitingEvent: eventName}
}

type workflowRunner func(wf *Run, input json.RawMessage) error

// Engine registers, starts, signals, and resumes durable workflows.
//
// The Engine guarantees a single executor per run: an in-process lock per run ID plus, when the
// Store implements RunLocker (MemoryJournal and DatabaseJournal do), a renewable store lease, so
// concurrent Signal/Resume/Tick calls (even from several processes) never run a step twice.
type Engine struct {
	mu      sync.RWMutex
	Store   JournalStore
	OnStep  StepHook
	NowFunc func() time.Time
	// LeaseTTL is how long a run lease lasts before another executor may take over a crashed
	// executor's run (default 5m; renewed every LeaseTTL/3 while the run executes).
	LeaseTTL time.Duration
	// LeaseWait bounds how long Start/Resume/Signal wait for another executor's lease (default 30s);
	// Tick never waits and skips leased runs.
	LeaseWait time.Duration
	defs      map[string]workflowRunner
	locks     localLocks
}

// Default is the global durable workflow Engine (backed by MemoryJournal by default).
var Default = NewEngine(NewMemoryJournal())

func NewEngine(store JournalStore) *Engine {
	if store == nil {
		store = NewMemoryJournal()
	}
	return &Engine{
		Store: store,
		defs:  make(map[string]workflowRunner),
	}
}

func (e *Engine) now() time.Time {
	if e.NowFunc != nil {
		return e.NowFunc()
	}
	return time.Now()
}

// Register binds a durable workflow handler for input struct T on Default.
func Register[T any](name string, fn func(wf *Run, input T) error) {
	RegisterOn(Default, name, fn)
}

// RegisterOn binds a durable workflow handler on a specific Engine.
func RegisterOn[T any](e *Engine, name string, fn func(wf *Run, input T) error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.defs[name] = func(wf *Run, raw json.RawMessage) error {
		var input T
		if len(raw) > 0 && string(raw) != "null" {
			if err := json.Unmarshal(raw, &input); err != nil {
				return fmt.Errorf("workflow %s input decode: %w", name, err)
			}
		}
		return fn(wf, input)
	}
}

// Start creates a new durable workflow run and executes it until completion, suspension, or error.
func (e *Engine) Start(ctx context.Context, name string, input any) (*RunState, error) {
	raw, err := json.Marshal(input)
	if err != nil {
		return nil, err
	}
	now := e.now()
	st := RunState{
		ID:        newRunID(),
		Name:      name,
		Input:     raw,
		Status:    StatusRunning,
		Journal:   make(map[string]json.RawMessage),
		Events:    make(map[string]json.RawMessage),
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := e.Store.SaveRun(ctx, st); err != nil {
		return nil, err
	}
	l, err := e.acquire(ctx, st.ID, true)
	if err != nil {
		return nil, err
	}
	defer l.release()
	return e.execute(l.ctx, &st)
}

// Resume replays an existing durable workflow run from its saved journal (a no-op for completed runs;
// failed runs are retried). It waits up to LeaseWait for any other executor of the run to finish first.
func (e *Engine) Resume(ctx context.Context, runID string) (*RunState, error) {
	l, err := e.acquire(ctx, runID, true)
	if err != nil {
		return nil, err
	}
	defer l.release()
	st, err := e.Store.LoadRun(l.ctx, runID)
	if err != nil {
		return nil, err
	}
	if st.Status == StatusCompleted {
		return st, nil
	}
	return e.execute(l.ctx, st)
}

// Signal delivers an external event/webhook payload to a workflow run.
//
// If the run is waiting for eventName it resumes immediately. If the run is still sleeping or waiting
// for a different event, the payload is buffered and consumed when the workflow reaches
// AwaitEvent(eventName). Completed/failed runs and duplicate deliveries of an already recorded event
// are refused with an error wrapping ErrNotWaiting (the workflow body is never re-run).
// Signal holds the run's lease while it records the event, so concurrent signals never lose events
// nor execute steps twice.
func (e *Engine) Signal(ctx context.Context, runID, eventName string, payload any) (*RunState, error) {
	b, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	l, err := e.acquire(ctx, runID, true)
	if err != nil {
		return nil, err
	}
	defer l.release()
	ctx = l.ctx
	st, err := e.Store.LoadRun(ctx, runID)
	if err != nil {
		return nil, err
	}
	if st.Status == StatusCompleted || st.Status == StatusFailed {
		return st, fmt.Errorf("%w: run %s is %s", ErrNotWaiting, runID, st.Status)
	}
	if _, dup := st.Events[eventName]; dup {
		return st, fmt.Errorf("%w: event %q was already delivered to run %s", ErrNotWaiting, eventName, runID)
	}
	if st.Events == nil {
		st.Events = make(map[string]json.RawMessage)
	}
	st.Events[eventName] = b
	st.UpdatedAt = e.now()
	// A run left in "running" while we hold its lease was interrupted (crash): resume it too.
	resume := st.Status == StatusRunning || (st.Status == StatusWaitingEvent && st.WaitingEvent == eventName)
	if resume {
		st.Status = StatusRunning
		st.WaitingEvent = ""
	}
	if err := e.Store.SaveRun(ctx, *st); err != nil {
		return nil, err
	}
	if !resume {
		return st, nil // buffered until the workflow awaits it
	}
	return e.execute(ctx, st)
}

// Tick wakes and resumes all sleeping workflows whose WakeAt <= now. Runs currently leased by another
// executor, or whose state changed since DueSleeping was read, are skipped.
func (e *Engine) Tick(ctx context.Context) (int, error) {
	due, err := e.Store.DueSleeping(ctx, e.now())
	if err != nil {
		return 0, err
	}
	resumed := 0
	for _, cand := range due {
		if e.tickOne(ctx, cand.ID) {
			resumed++
		}
	}
	return resumed, nil
}

func (e *Engine) tickOne(ctx context.Context, runID string) bool {
	l, err := e.acquire(ctx, runID, false)
	if err != nil {
		return false
	}
	defer l.release()
	st, err := e.Store.LoadRun(l.ctx, runID)
	if err != nil || st.Status != StatusSleeping || st.WakeAt == nil || e.now().Before(*st.WakeAt) {
		return false
	}
	_, err = e.execute(l.ctx, st)
	return err == nil
}

// execute runs the workflow body for st; the caller must hold the run's lease.
func (e *Engine) execute(ctx context.Context, st *RunState) (*RunState, error) {
	e.mu.RLock()
	runner, ok := e.defs[st.Name]
	e.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("workflow %q not registered", st.Name)
	}
	if st.Journal == nil {
		st.Journal = make(map[string]json.RawMessage)
	}

	st.Status = StatusRunning
	st.Error = ""
	wf := &Run{ID: st.ID, Name: st.Name, Ctx: ctx, state: st, engine: e}
	runErr := runner(wf, st.Input)

	var susp *suspendSignal
	if errors.As(runErr, &susp) {
		st.Status = susp.status
		st.WakeAt = susp.wakeAt
		st.WaitingEvent = susp.waitingEvent
		st.UpdatedAt = e.now()
		if err := e.Store.SaveRun(ctx, *st); err != nil {
			return st, err
		}
		return st, nil
	}
	if runErr != nil {
		st.Status = StatusFailed
		st.Error = runErr.Error()
		st.UpdatedAt = e.now()
		if err := e.Store.SaveRun(ctx, *st); err != nil {
			return st, errors.Join(runErr, err)
		}
		return st, runErr
	}

	st.Status = StatusCompleted
	st.WakeAt = nil
	st.WaitingEvent = ""
	st.UpdatedAt = e.now()
	if err := e.Store.SaveRun(ctx, *st); err != nil {
		return st, err
	}
	return st, nil
}

func newRunID() string {
	return "wf_" + randHex(8)
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// -----------------------------------------------------------------------------
// Run leases (single executor per run)

var (
	// ErrNotWaiting is returned by Signal when the run is completed/failed or already received the event.
	ErrNotWaiting = errors.New("workflow: run is not waiting for this event")
	// ErrRunLocked is returned when another executor holds the run's lease beyond LeaseWait.
	ErrRunLocked = errors.New("workflow: run is locked by another executor")
	// ErrLeaseLost is returned by SaveRun when the caller's lease expired and another executor took over.
	ErrLeaseLost = errors.New("workflow: run lease lost to another executor")
)

const (
	defaultLeaseTTL  = 5 * time.Minute
	defaultLeaseWait = 30 * time.Second
)

// RunLocker is implemented by JournalStores that can lease a run to one executor at a time
// (across processes for DatabaseJournal). AcquireRun succeeds when the run is unleased, its lease
// expired, or owner already holds it (renewal). It returns an error when the run does not exist.
type RunLocker interface {
	AcquireRun(ctx context.Context, id, owner string, ttl time.Duration) (bool, error)
	ReleaseRun(ctx context.Context, id, owner string) error
}

type leaseOwnerKey struct{}

// LeaseOwner returns the lease token of the executor running in ctx ("" outside an execution).
// Custom JournalStores can use it to fence SaveRun writes from executors whose lease expired.
func LeaseOwner(ctx context.Context) string {
	s, _ := ctx.Value(leaseOwnerKey{}).(string)
	return s
}

// detachedCtx keeps cancellation but drops values (e.g. a caller's db transaction), so lease rows
// are always written on their own connection and committed immediately.
type detachedCtx struct{ context.Context }

func (detachedCtx) Value(any) any { return nil }

type runLease struct {
	ctx     context.Context
	release func()
}

type localLock struct {
	ch   chan struct{}
	refs int
}

type localLocks struct {
	mu sync.Mutex
	m  map[string]*localLock
}

// lock takes the in-process lock for id, waiting up to wait (0 = fail fast) or until ctx is done.
func (r *localLocks) lock(ctx context.Context, id string, wait time.Duration) (func(), error) {
	r.mu.Lock()
	if r.m == nil {
		r.m = make(map[string]*localLock)
	}
	l := r.m[id]
	if l == nil {
		l = &localLock{ch: make(chan struct{}, 1)}
		r.m[id] = l
	}
	l.refs++
	r.mu.Unlock()

	drop := func() {
		r.mu.Lock()
		l.refs--
		if l.refs == 0 {
			delete(r.m, id)
		}
		r.mu.Unlock()
	}
	select {
	case l.ch <- struct{}{}:
		return func() { <-l.ch; drop() }, nil
	default:
	}
	if wait > 0 {
		t := time.NewTimer(wait)
		defer t.Stop()
		select {
		case l.ch <- struct{}{}:
			return func() { <-l.ch; drop() }, nil
		case <-ctx.Done():
			drop()
			return nil, ctx.Err()
		case <-t.C:
		}
	}
	drop()
	return nil, fmt.Errorf("%w: %s", ErrRunLocked, id)
}

func (e *Engine) leaseTTL() time.Duration {
	if e.LeaseTTL > 0 {
		return e.LeaseTTL
	}
	return defaultLeaseTTL
}

func (e *Engine) leaseWait() time.Duration {
	if e.LeaseWait > 0 {
		return e.LeaseWait
	}
	return defaultLeaseWait
}

// acquire takes the in-process lock for runID and, when the store implements RunLocker, the store
// lease (renewed by a heartbeat until release). With wait=false it fails fast with ErrRunLocked.
func (e *Engine) acquire(ctx context.Context, runID string, wait bool) (*runLease, error) {
	start := time.Now()
	var localWait time.Duration
	if wait {
		localWait = e.leaseWait()
	}
	unlock, err := e.locks.lock(ctx, runID, localWait)
	if err != nil {
		return nil, err
	}
	locker, ok := e.Store.(RunLocker)
	if !ok {
		return &runLease{ctx: ctx, release: unlock}, nil
	}
	owner := "lease_" + randHex(12)
	ttl := e.leaseTTL()
	lctx := detachedCtx{ctx}
	deadline := start.Add(e.leaseWait())
	delay := 5 * time.Millisecond
	for {
		got, err := locker.AcquireRun(lctx, runID, owner, ttl)
		if err != nil {
			unlock()
			return nil, err
		}
		if got {
			break
		}
		if !wait || !time.Now().Before(deadline) {
			unlock()
			return nil, fmt.Errorf("%w: %s", ErrRunLocked, runID)
		}
		select {
		case <-ctx.Done():
			unlock()
			return nil, ctx.Err()
		case <-time.After(delay):
		}
		if delay < 250*time.Millisecond {
			delay *= 2
		}
	}

	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(max(ttl/3, time.Millisecond))
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				_, _ = locker.AcquireRun(context.Background(), runID, owner, ttl)
			}
		}
	}()
	return &runLease{
		ctx: context.WithValue(ctx, leaseOwnerKey{}, owner),
		release: func() {
			close(stop)
			<-done
			_ = locker.ReleaseRun(context.Background(), runID, owner)
			unlock()
		},
	}, nil
}

// -----------------------------------------------------------------------------
// MemoryJournal & DatabaseJournal

type memLease struct {
	owner string
	until time.Time
}

type MemoryJournal struct {
	mu     sync.RWMutex
	runs   map[string]RunState
	leases map[string]memLease
}

func NewMemoryJournal() *MemoryJournal {
	return &MemoryJournal{runs: make(map[string]RunState), leases: make(map[string]memLease)}
}

// AcquireRun leases run id to owner for ttl (in-process RunLocker shared by every Engine using this journal).
func (m *MemoryJournal) AcquireRun(_ context.Context, id, owner string, ttl time.Duration) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.runs[id]; !ok {
		return false, fmt.Errorf("workflow run %q not found", id)
	}
	now := time.Now()
	if l, ok := m.leases[id]; ok && l.owner != owner && now.Before(l.until) {
		return false, nil
	}
	m.leases[id] = memLease{owner: owner, until: now.Add(ttl)}
	return true, nil
}

// ReleaseRun releases the lease on id if owner still holds it.
func (m *MemoryJournal) ReleaseRun(_ context.Context, id, owner string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if l, ok := m.leases[id]; ok && l.owner == owner {
		delete(m.leases, id)
	}
	return nil
}

func (m *MemoryJournal) SaveRun(ctx context.Context, st RunState) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if owner := LeaseOwner(ctx); owner != "" {
		if l, ok := m.leases[st.ID]; ok && l.owner != owner && time.Now().Before(l.until) {
			return fmt.Errorf("%w: %s", ErrLeaseLost, st.ID)
		}
	}
	cp := st
	cp.Journal = copyRawMap(st.Journal)
	cp.Events = copyRawMap(st.Events)
	m.runs[st.ID] = cp
	return nil
}

func (m *MemoryJournal) LoadRun(_ context.Context, id string) (*RunState, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	st, ok := m.runs[id]
	if !ok {
		return nil, fmt.Errorf("workflow run %q not found", id)
	}
	cp := st
	cp.Journal = copyRawMap(st.Journal)
	cp.Events = copyRawMap(st.Events)
	return &cp, nil
}

func (m *MemoryJournal) ListRuns(_ context.Context) ([]RunState, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]RunState, 0, len(m.runs))
	for _, r := range m.runs {
		out = append(out, r)
	}
	return out, nil
}

func (m *MemoryJournal) DueSleeping(_ context.Context, now time.Time) ([]RunState, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []RunState
	for _, r := range m.runs {
		if r.Status == StatusSleeping && r.WakeAt != nil && !now.Before(*r.WakeAt) {
			out = append(out, r)
		}
	}
	return out, nil
}

const runsTable = "_lyn_workflow_runs"

// DatabaseJournal stores durable workflow states inside `_lyn_workflow_runs`.
//
// Each row carries a lease (`locked_by`, `locked_until` in unix milliseconds) so only one executor,
// in any process, runs a workflow at a time. The two lease columns are added automatically
// (ALTER TABLE ... ADD COLUMN) to tables created by earlier versions.
type DatabaseJournal struct {
	Conn *db.Connection

	own owntable.Table
}

func NewDatabaseJournal(conn *db.Connection) *DatabaseJournal {
	return &DatabaseJournal{Conn: conn}
}

// use runs do, which needs the table: it is made or brought up to date before that.
func (d *DatabaseJournal) use(ctx context.Context, do func() error) error {
	return d.own.Use(ctx, d.Conn, runsTable, func(missing bool) error {
		ctx := context.Background() // DDL never runs inside a caller's transaction
		if missing {
			if err := d.Conn.CreateTable(ctx, runsTable, func(t *db.TableBlueprint) {
				t.String("id").SetUnique()
				t.String("name")
				t.String("status")
				t.Text("state_json")
				t.Integer("wake_at")
				t.Integer("updated_at")
			}); err != nil {
				return err
			}
		}
		return d.ensureLeaseColumns(ctx)
	}, do)
}

func (d *DatabaseJournal) ensureLeaseColumns(ctx context.Context) error {
	// Unquoted on purpose: SQLite treats an unknown "quoted" identifier as a string literal.
	probe := `SELECT locked_until, locked_by FROM ` + runsTable + ` WHERE 1 = 0`
	if _, err := d.Conn.QueryRows(ctx, probe); err == nil {
		return nil
	}
	add, str := "ADD COLUMN", "VARCHAR(64)"
	switch d.Conn.Dialect {
	case db.DialectSQLServer:
		add, str = "ADD", "NVARCHAR(64)"
	case db.DialectSQLite:
		str = "TEXT"
	}
	// Each ALTER may fail with "duplicate column" when another process raced us; the re-probe decides.
	_, err1 := d.Conn.Exec(ctx, d.dialectSQL(`ALTER TABLE "`+runsTable+`" `+add+` "locked_until" BIGINT NOT NULL DEFAULT 0`))
	_, err2 := d.Conn.Exec(ctx, d.dialectSQL(`ALTER TABLE "`+runsTable+`" `+add+` "locked_by" `+str+` NOT NULL DEFAULT ''`))
	if _, err := d.Conn.QueryRows(ctx, probe); err != nil {
		return fmt.Errorf("workflow: add lease columns to %s: %w", runsTable, errors.Join(err1, err2, err))
	}
	return nil
}

// dialectSQL rewrites "ident" quoting and ? placeholders for the connection's dialect.
func (d *DatabaseJournal) dialectSQL(q string) string {
	openQ, closeQ := `"`, `"`
	switch d.Conn.Dialect {
	case db.DialectMySQL:
		openQ, closeQ = "`", "`"
	case db.DialectSQLServer:
		openQ, closeQ = "[", "]"
	}
	var b strings.Builder
	n, inIdent := 0, false
	for _, r := range q {
		switch r {
		case '"':
			if inIdent {
				b.WriteString(closeQ)
			} else {
				b.WriteString(openQ)
			}
			inIdent = !inIdent
		case '?':
			n++
			switch d.Conn.Dialect {
			case db.DialectPostgres:
				fmt.Fprintf(&b, "$%d", n)
			case db.DialectSQLServer:
				fmt.Fprintf(&b, "@p%d", n)
			default:
				b.WriteByte('?')
			}
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func rowsAffected(res sql.Result) int64 {
	n, err := res.RowsAffected()
	if err != nil {
		return 0
	}
	return n
}

// lockHolder returns the current lease of run id (found=false when the row does not exist).
func (d *DatabaseJournal) lockHolder(ctx context.Context, id string) (owner string, until int64, found bool, err error) {
	rows, err := d.Conn.QueryRows(ctx, d.dialectSQL(`SELECT "locked_by", "locked_until" FROM "`+runsTable+`" WHERE "id" = ?`), id)
	if err != nil || len(rows) == 0 {
		return "", 0, false, err
	}
	return fmt.Sprint(rows[0]["locked_by"]), toInt64(rows[0]["locked_until"]), true, nil
}

func toInt64(v any) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case int:
		return int64(n)
	case float64:
		return int64(n)
	case string:
		i, _ := strconv.ParseInt(n, 10, 64)
		return i
	}
	return 0
}

// AcquireRun leases run id to owner for ttl with a compare-and-set UPDATE (RowsAffected == 1), so
// concurrent engines in different processes never execute the same run at once.
func (d *DatabaseJournal) AcquireRun(ctx context.Context, id, owner string, ttl time.Duration) (got bool, err error) {
	err = d.use(ctx, func() (err error) {
		got, err = d.acquireRun(ctx, id, owner, ttl)
		return err
	})
	return got, err
}

func (d *DatabaseJournal) acquireRun(ctx context.Context, id, owner string, ttl time.Duration) (bool, error) {
	now := time.Now()
	res, err := d.Conn.Exec(ctx, d.dialectSQL(`UPDATE "`+runsTable+`" SET "locked_by" = ?, "locked_until" = ? WHERE "id" = ? AND ("locked_until" < ? OR "locked_by" = ?)`),
		owner, now.Add(ttl).UnixMilli(), id, now.UnixMilli(), owner)
	if err != nil {
		return false, err
	}
	if rowsAffected(res) == 1 {
		return true, nil
	}
	// 0 rows: held by someone else, missing, or (MySQL) a same-owner renewal that changed nothing.
	holder, _, found, err := d.lockHolder(ctx, id)
	if err != nil {
		return false, err
	}
	if !found {
		return false, fmt.Errorf("workflow run %q not found", id)
	}
	return holder == owner, nil
}

// ReleaseRun clears the lease on id if owner still holds it.
func (d *DatabaseJournal) ReleaseRun(ctx context.Context, id, owner string) error {
	return d.use(ctx, func() error {
		_, err := d.Conn.Exec(ctx, d.dialectSQL(`UPDATE "`+runsTable+`" SET "locked_by" = ?, "locked_until" = ? WHERE "id" = ? AND "locked_by" = ?`),
			"", int64(0), id, owner)
		return err
	})
}

// SaveRun upserts the run inside a transaction (UPDATE, INSERT when missing). When ctx carries an
// executor lease (LeaseOwner) the UPDATE is fenced: a stale executor gets ErrLeaseLost instead of
// overwriting the state written by the executor that took the run over.
func (d *DatabaseJournal) SaveRun(ctx context.Context, st RunState) error {
	return d.use(ctx, func() error { return d.saveRun(ctx, st) })
}

func (d *DatabaseJournal) saveRun(ctx context.Context, st RunState) error {
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	var wakeUnix int64
	if st.WakeAt != nil {
		wakeUnix = st.WakeAt.Unix()
	}
	owner := LeaseOwner(ctx)
	return d.Conn.Transaction(ctx, func(tx context.Context) error {
		q := `UPDATE "` + runsTable + `" SET "name" = ?, "status" = ?, "state_json" = ?, "wake_at" = ?, "updated_at" = ? WHERE "id" = ?`
		args := []any{st.Name, string(st.Status), string(b), wakeUnix, st.UpdatedAt.Unix(), st.ID}
		nowMs := time.Now().UnixMilli()
		if owner != "" {
			q += ` AND ("locked_by" = ? OR "locked_until" < ?)`
			args = append(args, owner, nowMs)
		}
		res, err := d.Conn.Exec(tx, d.dialectSQL(q), args...)
		if err != nil {
			return err
		}
		if rowsAffected(res) == 1 {
			return nil
		}
		holder, until, found, err := d.lockHolder(tx, st.ID)
		if err != nil {
			return err
		}
		if found {
			if owner != "" && holder != owner && until >= nowMs {
				return fmt.Errorf("%w: %s", ErrLeaseLost, st.ID)
			}
			return nil // MySQL reports 0 affected rows when nothing changed
		}
		_, err = d.Conn.Table(runsTable).Insert(tx, map[string]any{
			"id":         st.ID,
			"name":       st.Name,
			"status":     string(st.Status),
			"state_json": string(b),
			"wake_at":    wakeUnix,
			"updated_at": st.UpdatedAt.Unix(),
		})
		return err
	})
}

func (d *DatabaseJournal) LoadRun(ctx context.Context, id string) (*RunState, error) {
	var row map[string]any
	err := d.use(ctx, func() (err error) {
		row, err = d.Conn.Table(runsTable).WhereEq("id", id).First(ctx)
		return err
	})
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, fmt.Errorf("workflow run %q not found", id)
	}
	var st RunState
	if err := json.Unmarshal([]byte(fmt.Sprint(row["state_json"])), &st); err != nil {
		return nil, err
	}
	return &st, nil
}

func (d *DatabaseJournal) ListRuns(ctx context.Context) ([]RunState, error) {
	var rows []map[string]any
	err := d.use(ctx, func() (err error) {
		rows, err = d.Conn.Table(runsTable).OrderBy("updated_at", "DESC").Get(ctx)
		return err
	})
	if err != nil {
		return nil, err
	}
	var out []RunState
	for _, r := range rows {
		var st RunState
		if json.Unmarshal([]byte(fmt.Sprint(r["state_json"])), &st) == nil {
			out = append(out, st)
		}
	}
	return out, nil
}

func (d *DatabaseJournal) DueSleeping(ctx context.Context, now time.Time) ([]RunState, error) {
	var rows []map[string]any
	err := d.use(ctx, func() (err error) {
		rows, err = d.Conn.Table(runsTable).
			WhereEq("status", string(StatusSleeping)).
			Where("wake_at", "<=", now.Unix()).
			Get(ctx)
		return err
	})
	if err != nil {
		return nil, err
	}
	var out []RunState
	for _, r := range rows {
		var st RunState
		if json.Unmarshal([]byte(fmt.Sprint(r["state_json"])), &st) == nil {
			out = append(out, st)
		}
	}
	return out, nil
}

func copyRawMap(m map[string]json.RawMessage) map[string]json.RawMessage {
	out := make(map[string]json.RawMessage, len(m))
	for k, v := range m {
		cp := make(json.RawMessage, len(v))
		copy(cp, v)
		out[k] = cp
	}
	return out
}
