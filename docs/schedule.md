# `src/schedule`

```go
import "github.com/lyn-framework/lyn-go/src/schedule"
```

In-process 5-field cron task scheduler supporting Go callbacks, queued background jobs (`Job`), OS/shell commands (`Command`), human-readable descriptions (`Describe`), weekday/weekend/weekly helpers, timezone support, and overlap prevention.

## API

```go
var Default = New()

func New() *Scheduler
func MatchCron(expr string, t time.Time) bool
func ValidateCron(expr string) error
var Logf = log.Printf // diagnostics sink; nil silences

// Distributed lock hook (TryLock = atomic add-if-absent with TTL, Unlock = delete)
type Locker interface {
    TryLock(ctx context.Context, key string, ttl time.Duration) (bool, error)
    Unlock(ctx context.Context, key string) error
}

// Registering scheduled tasks
func (s *Scheduler) Call(name string, fn func(ctx context.Context) error) *Task
func (s *Scheduler) Job(name string, job any, opts ...queue.DispatchOption) *Task
func (s *Scheduler) Command(name string, bin string, args ...string) *Task
func (s *Scheduler) Tasks() []*Task
func (s *Scheduler) RunDue(ctx context.Context, now time.Time) map[string]error // synchronous, waits
func (s *Scheduler) Tick(ctx context.Context, now time.Time)                  // detached + catch-up
func (s *Scheduler) Wait()
func (s *Scheduler) Start(ctx context.Context)
func (s *Scheduler) Errors() map[string]error // tasks with invalid schedules
func (s *Scheduler) Err() error
// Scheduler.MaxCatchUp int (default 60 minutes)

// Task fluent configuration
func (t *Task) Describe(desc string) *Task
func (t *Task) Cron(expr string) *Task
func (t *Task) EveryMinute() *Task
func (t *Task) EveryFiveMinutes() *Task
func (t *Task) EveryTenMinutes() *Task
func (t *Task) EveryFifteenMinutes() *Task
func (t *Task) Hourly() *Task
func (t *Task) Daily() *Task
func (t *Task) DailyAt(hhmm string) *Task         // 24-hour "HH:MM"
func (t *Task) Weekly() *Task
func (t *Task) WeeklyOn(dow int, hhmm string) *Task // dow: 0=Sunday..6=Saturday (7=Sunday), "HH:MM"
func (t *Task) Weekdays() *Task                     // sets dow field to 1-5 (Mon-Fri)
func (t *Task) Weekends() *Task                     // sets dow field to 0,6 (Sun,Sat)
func (t *Task) Timezone(loc *time.Location) *Task
func (t *Task) WithoutOverlapping() *Task
func (t *Task) OnOneServer(l Locker) *Task
func (t *Task) Err() error
func (t *Task) IsDue(at time.Time) bool
// Task.OverlapTTL time.Duration (cross-instance WithoutOverlapping lock TTL, default 24h)
```

## Semantics

- **Invalid schedules never run.** `DailyAt`/`WeeklyOn` accept strict 24-hour `H:MM`/`HH:MM`
  (`"0930"`, `"9:3O"`, `"24:00"` are rejected); `Cron` expressions are validated by `ValidateCron`.
  The error is recorded on the task (`Task.Err()`), logged via `Logf`, aggregated by
  `Scheduler.Errors()`/`Err()`, and the task is never due. A later valid setter clears it.
  Fluent calls never panic.
- **Cron fields:** minute 0-59, hour 0-23, day-of-month 1-31, month 1-12, day-of-week 0-7
  (0 and 7 are Sunday). As in Vixie cron, when *both* day-of-month and day-of-week are
  restricted (neither starts with `*`) a day matches if **either** matches; otherwise both must.
- **`Start` / `Tick`** tick at each minute boundary and launch due tasks in detached goroutines,
  so a slow task never delays later minutes. Every absolute minute is processed once per
  Scheduler; minutes missed while the process stalled are caught up (at most `MaxCatchUp`,
  default 60; older ones are dropped and logged). On cancellation `Start` waits for running
  tasks, which receive the canceled context. Task panics are recovered, logged and recorded
  in `LastError`.
- **`RunDue`** (used by `lyn schedule:run` from system cron) runs the tasks due at `now`
  synchronously and returns their errors, as before.
- **Daylight saving (Vixie cron semantics):** for tasks with a fixed hour (hour field not
  starting with `*`), a local time repeated by a fall-back transition runs only at its first
  occurrence, and local times skipped by a spring-forward transition run once at the first
  minute after the gap (e.g. `DailyAt("02:30")` in America/New_York runs at 03:00 EDT on the
  spring-forward day). Interval tasks (`EveryMinute`, `Hourly`, `*/n` hours) follow the wall clock.
- **Overlap / one server:** `WithoutOverlapping` prevents overlap within the process.
  `OnOneServer(locker)` takes a per-minute lock (`lyn:schedule:<name>:<yyyymmddhhmm>`, TTL 1h,
  never released) so only one instance runs each scheduled minute; combined with
  `WithoutOverlapping` it also takes `lyn:schedule:<name>:overlap` (TTL `OverlapTTL`) for the
  duration of the run. Lock backend errors skip the run and are logged/recorded.

## CLI Commands

```bash
lyn schedule:list [--json]
lyn schedule:run
lyn schedule:work
```

## Example

```go
schedule.Default.Call("cleanup-tokens", purgeExpiredTokens).
    Describe("Remove expired password-reset tokens").
    DailyAt("03:00").
    Weekdays().
    WithoutOverlapping()

schedule.Default.Job("weekly-digest", SendDigestJob{Team: "all"}, queue.OnQueue("emails")).
    Describe("Dispatch Monday morning digest").
    WeeklyOn(1, "08:30")

schedule.Default.Command("db-backup", "pg_dump", "--format=custom", "mydb").
    Describe("Weekend database snapshot").
    DailyAt("02:00").
    Weekends()

if err := schedule.Default.Err(); err != nil {
    log.Fatal(err) // fail fast on a typo like DailyAt("0930")
}
go schedule.Default.Start(ctx)
```

### Locker adapters

`Locker` is deliberately tiny so any shared store can back it: `TryLock` must be an atomic
add-if-absent with expiry (Redis `SET key 1 NX PX ttl`, an `INSERT` into a table with a
unique key and an `expires_at` column, ...), `Unlock` a delete.

```go
type redisLocker struct{ rdb *redis.Client }

func (l redisLocker) TryLock(ctx context.Context, key string, ttl time.Duration) (bool, error) {
    return l.rdb.SetNX(ctx, key, "1", ttl).Result()
}
func (l redisLocker) Unlock(ctx context.Context, key string) error { return l.rdb.Del(ctx, key).Err() }

schedule.Default.Call("nightly-report", sendReport).DailyAt("02:00").OnOneServer(redisLocker{rdb})
```
