# `src/workflow`

```go
import "github.com/lynjsx/lyn-go/src/workflow"
```

Durable step-journaled workflows surviving restarts, sleeps, and external webhook/event signals (backed by Memory or SQL `_lyn_workflow_runs`).

## API

```go
var Default = NewEngine(NewMemoryJournal())

func Register[T any](name string, fn func(wf *Run, input T) error)
func RegisterOn[T any](e *Engine, name string, fn func(wf *Run, input T) error)
func Step[T any](wf *Run, stepName string, fn func(ctx context.Context) (T, error)) (T, error)
func AwaitEvent[T any](wf *Run, eventName string) (T, error)

func NewEngine(store JournalStore) *Engine
func NewMemoryJournal() *MemoryJournal
func NewDatabaseJournal(conn *db.Connection) *DatabaseJournal

func (e *Engine) Start(ctx context.Context, name string, input any) (*RunState, error)
func (e *Engine) Resume(ctx context.Context, runID string) (*RunState, error)
func (e *Engine) Signal(ctx context.Context, runID, eventName string, payload any) (*RunState, error)
func (e *Engine) Tick(ctx context.Context) (int, error) // wakes due sleeping runs

func (wf *Run) Sleep(stepName string, d time.Duration) error

// Engine fields
LeaseTTL  time.Duration // run lease lifetime, renewed every LeaseTTL/3 while executing (default 5m)
LeaseWait time.Duration // how long Start/Resume/Signal wait for another executor (default 30s)

var ErrNotWaiting error // Signal on a completed/failed run, or a duplicate event
var ErrRunLocked  error // another executor still holds the run after LeaseWait
var ErrLeaseLost  error // SaveRun from an executor whose lease expired and was taken over

type RunLocker interface { // implemented by MemoryJournal and DatabaseJournal
    AcquireRun(ctx context.Context, id, owner string, ttl time.Duration) (bool, error)
    ReleaseRun(ctx context.Context, id, owner string) error
}
func LeaseOwner(ctx context.Context) string // lease token of the executing run (for custom stores)
```

## Concurrency & delivery semantics

- **One executor per run.** Start, Resume, Signal and Tick hold a per-run lease while they run the
  workflow body: an in-process lock plus, when the store implements `RunLocker`, a store lease
  (`DatabaseJournal` uses a compare-and-set `UPDATE ... WHERE locked_until < now OR locked_by = me`,
  so engines in different processes are serialized too). Concurrent signals/ticks therefore never
  execute a step twice. A crashed executor's lease expires after `LeaseTTL`.
- **Tick** never waits: runs leased elsewhere are skipped, and each due run is re-checked under the
  lease (it must still be `sleeping` and due).
- **Signal** records the event under the lease:
  - waiting for that event (or interrupted while `running`) → resumes immediately;
  - sleeping / waiting for another event → the payload is **buffered** and consumed when the workflow
    reaches `AwaitEvent` for it;
  - completed/failed run, or event already delivered → error wrapping `ErrNotWaiting`; the body is
    not re-run. (Use `Resume` to retry a failed run.)
- **Fencing.** `DatabaseJournal.SaveRun` (and `MemoryJournal.SaveRun`) refuse writes from an executor
  whose lease was taken over (`ErrLeaseLost`) instead of overwriting newer state.
- Final journal writes are no longer ignored: a failing `SaveRun` is returned from Start/Resume/Signal.
- The `DatabaseJournal` lease (exclusive holder, same-owner renewal, expiry takeover) and concurrent
  Tick/Signal from 8 engines on separate pools are verified on real PostgreSQL and MySQL/MariaDB by the
  integration suite in [`integration/`](../integration/README.md).

## Schema

`_lyn_workflow_runs` gained two lease columns, `locked_until BIGINT NOT NULL DEFAULT 0` (unix ms) and
`locked_by VARCHAR(64) NOT NULL DEFAULT ''`. `DatabaseJournal` adds them automatically to tables created
by older versions (`ALTER TABLE ... ADD COLUMN`, `ADD` on SQL Server); the database user needs ALTER
permission once. `SaveRun` is an UPDATE-then-INSERT inside one transaction (no more Delete+Insert gap).

## Example

```go
type OnboardingInput struct { UserID string }

workflow.Register("onboarding", func(wf *workflow.Run, in OnboardingInput) error {
    _, err := workflow.Step(wf, "welcome-mail", func(ctx context.Context) (bool, error) {
        return true, sendWelcome(ctx, in.UserID)
    })
    if err != nil {
        return err
    }
    if err := wf.Sleep("wait-3d", 72*time.Hour); err != nil {
        return err
    }
    _, err = workflow.AwaitEvent[map[string]any](wf, "verified")
    return err
})
```
