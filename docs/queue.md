# `src/queue`

```go
import "github.com/lynjsx/lyn-go/src/queue"
```

Typed background job queue with Sync, Memory, and SQL Database (`_lyn_jobs` / `_lyn_failed_jobs`) drivers, priority ordering, unique-key deduplication, retries with exponential backoff, dead-letter tracking, oversized payload cache offloading, opt-in live job progress tracking, queue stats, and concurrent workers.

## Key Types & Globals

```go
var Default = NewManager(NewMemoryDriver())

type Envelope struct {
    ID          string          `json:"id"`
    Name        string          `json:"name"`
    Queue       string          `json:"queue"`
    Payload     json.RawMessage `json:"payload"`
    OverflowKey string          `json:"overflowKey,omitempty"`
    Priority    int             `json:"priority,omitempty"`
    UniqueKey   string          `json:"uniqueKey,omitempty"`
    Attempts    int             `json:"attempts"`
    MaxTries    int             `json:"maxTries"`
    AvailableAt time.Time       `json:"availableAt"`
    CreatedAt   time.Time       `json:"createdAt"`
    ReservedBy  string          `json:"reservedBy,omitempty"` // set while a worker holds the job (DatabaseDriver)
    ReservedAt  time.Time       `json:"reservedAt,omitzero"`
}

type ProgressInfo struct {
    JobID     string    `json:"jobId"`
    Status    string    `json:"status"`   // "running", "pending", "completed", "failed"
    Progress  int       `json:"progress"` // 0..100
    Message   string    `json:"message,omitempty"`
    Result    any       `json:"result,omitempty"`
    Error     string    `json:"error,omitempty"`
    UpdatedAt time.Time `json:"updatedAt"`
}

type QueueStats struct {
    Pending         int `json:"pending"`
    Reserved        int `json:"reserved"` // running (reserved) jobs, DatabaseDriver only
    Delayed         int `json:"delayed"`
    Failed          int `json:"failed"`
    TrackedProgress int `json:"trackedProgress"`
}
```

## API

```go
func Register[T any](name string, fn func(ctx context.Context, job T) error)
func RegisterOn[T any](m *Manager, name string, fn func(ctx context.Context, job T) error)
func Dispatch(ctx context.Context, job any, opts ...DispatchOption) (string, error)
func UseDriver(d Driver)
func Fake() *Manager

// Dispatch options
func OnQueue(name string) DispatchOption
func WithDelay(d time.Duration) DispatchOption
func WithMaxTries(n int) DispatchOption
func WithPriority(n int) DispatchOption   // higher priority pops first
func WithUniqueKey(k string) DispatchOption // deduplicates pending jobs on the same queue

// Opt-in Job Progress & Stats
func WithJobID(ctx context.Context, id string) context.Context
func JobIDFromContext(ctx context.Context) string
func ReportProgress(ctx context.Context, percent int, message string, result ...any)
func JobProgress(jobID string) (ProgressInfo, bool)

func (m *Manager) ReportProgress(jobID string, percent int, message string, result ...any)
func (m *Manager) Progress(jobID string) (ProgressInfo, bool)
func (m *Manager) AllProgress() []ProgressInfo // sorted most-recently-updated first
func (m *Manager) Stats(ctx context.Context) QueueStats
// Manager callback field:
//   m.OnProgress func(info ProgressInfo) // invoked on progress updates & completion/failure

// Drivers & Manager
func NewManager(driver Driver) *Manager
func NewSyncDriver() *SyncDriver
func NewMemoryDriver() *MemoryDriver
func NewDatabaseDriver(conn *db.Connection) *DatabaseDriver

func (m *Manager) Dispatch(ctx context.Context, job any, opts ...DispatchOption) (string, error)
func (m *Manager) ProcessNext(ctx context.Context, queueName string) (bool, error)
func (m *Manager) Driver() Driver
func (m *Manager) Dispatched() []Envelope
func (m *Manager) PushedCount(name string) int

// Concurrent worker pool
type Worker struct {
    Manager      *Manager
    Queues       []string
    Concurrency  int
    PollInterval time.Duration
}
func (w *Worker) Start(ctx context.Context)
```

## Delivery guarantees, retries & errors

- **At-least-once (DatabaseDriver).** `Pop` atomically *reserves* a job (`reserved_at` / `reserved_by` via a
  conditional `UPDATE ... WHERE (reserved_at IS NULL OR reserved_at < now - VisibilityTimeout)` that must
  affect exactly one row), so two workers can never claim the same job. The row is deleted only after the
  handler succeeds (`Ack`); a retry clears the reservation (`Release`); a final failure moves it to
  `_lyn_failed_jobs` in one transaction. While a job runs the Manager extends the reservation every
  `VisibilityTimeout/3` (default timeout 5m). If a worker dies, the job becomes claimable again after the
  timeout. Attempts are counted at claim time, so a job that keeps crashing its worker is dead-lettered with
  `ErrMaxAttemptsExceeded` once it has used `MaxTries`. **Handlers must be idempotent.**
  Drivers opt in by implementing `queue.ReservingDriver` (`Ack`, `Release`, `Extend`, `ReservationTimeout`).
  `Extend` treats "0 rows affected" as lost only when the row is really no longer reserved by this worker
  (MySQL/MariaDB count *changed* rows, so a heartbeat in the same second as the claim changes nothing).
  The claim and these guarantees are verified on real PostgreSQL and MySQL/MariaDB servers (8 concurrent
  pools) by the integration suite in [`integration/`](../integration/README.md).
- **Panics** in handlers are recovered into an error wrapping `queue.ErrJobPanicked` (with stack) and the job
  is retried / dead-lettered like any failure. `Worker` also recovers panics from drivers and hooks.
- **Backoff**: retry *n* waits `min(BaseBackoff·2^(n-1), MaxBackoff)` with jitter in `[d/2, d]`
  (defaults 1s / 1h; overflow-safe for any attempt count).
- **Errors that cannot be returned** (failed re-enqueue, dead-letter or ack writes, heartbeat failures, driver
  errors seen by `Worker`) go to `Manager.OnError` (default `log.Printf`). `ProcessNext` also returns them
  joined with the job error.
- **Unique keys**: the DB driver keeps a unique index on `(queue, unique_key)` (NULL = no key), so concurrent
  `PushUnique` calls can't enqueue duplicates. A key stays taken until the job succeeds or is dead-lettered
  (it is still reserved while running).
- **RetryFailed** keeps `MaxTries`, `Priority` and `UniqueKey` (rows dead-lettered by older versions get
  `MaxTries` 3).
- **Overflow payloads** are cached for the job's whole lifetime (delay + `MaxTries`·`MaxBackoff` + 7 days),
  deleted on success, and inlined into the dead-letter record on final failure so `RetryFailed` works later.
- **Progress** entries are pruned: completed/failed after `ProgressRetention` (default 1h), others after 24h,
  and at most `MaxTrackedProgress` (default 10000) are kept.

```go
type Manager struct {
    // ...
    OnError            func(err error)
    BaseBackoff        time.Duration // default 1s
    MaxBackoff         time.Duration // default 1h
    ProgressRetention  time.Duration // default 1h; negative = only the cap applies
    MaxTrackedProgress int           // default 10000
}
type DatabaseDriver struct {
    Conn              *db.Connection
    VisibilityTimeout time.Duration // default 5m
}
var ErrJobPanicked, ErrMaxAttemptsExceeded, ErrReservationLost error
```

### Schema upgrade (automatic)

On first use the DatabaseDriver adds, when missing: `_lyn_jobs.reserved_at` (BIGINT/INTEGER NULL),
`_lyn_jobs.reserved_by` (VARCHAR(255)/TEXT NULL), and `_lyn_failed_jobs.priority`, `unique_key`, `attempts`,
`max_tries`; it rewrites legacy `unique_key = ''` to NULL and creates the unique index
`_lyn_jobs_queue_unique_key` (partial `WHERE unique_key IS NOT NULL` on SQLite/Postgres/SQL Server). Works
on SQLite, Postgres, MySQL and SQL Server, and is safe when many workers start at once on an empty
database (a lost `CREATE TABLE`/`CREATE INDEX` race is retried). If old duplicate unique keys prevent the
index, a warning is logged and the queue keeps working. Run it once with a privileged DB user if your app user cannot `ALTER`.

## CLI Commands

```bash
lyn queue:work [--queue=default,emails] [--stop-when-empty]
lyn queue:status [--json]
lyn queue:failed [--json]
lyn queue:retry [--all|<id>]
```

## Example

```go
type ExportReport struct { AccountID string }

// Optionally forward progress updates to src/live channels!
queue.Default.OnProgress = func(info queue.ProgressInfo) {
    _, _ = live.Publish(context.Background(), "job:"+info.JobID, info, "progress")
}

queue.Register("export_report", func(ctx context.Context, j ExportReport) error {
    queue.ReportProgress(ctx, 25, "Querying ledger")
    // ... build CSV ...
    queue.ReportProgress(ctx, 100, "Done", map[string]string{"file": "report.csv"})
    return nil
})

jobID, err := queue.Dispatch(ctx, ExportReport{AccountID: "acct_1"},
    queue.OnQueue("exports"),
    queue.WithPriority(10),
    queue.WithUniqueKey("export:acct_1"),
    queue.WithMaxTries(3),
)
info, ok := queue.JobProgress(jobID)
stats := queue.Default.Stats(ctx)
```
