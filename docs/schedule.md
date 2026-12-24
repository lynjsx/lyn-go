# `src/schedule`: tasks that run on a timetable

```go
import "github.com/lynjsx/lyn-go/src/schedule"
```

The scheduler runs your Go functions at set times: "every night at 2am, delete expired sessions",
"every Monday at 8:30, send the weekly digest", "every 10 minutes during office hours, sync stock".
It is the same idea as the Unix [cron](glossary.md#cron) program, but built into your app, so the tasks
are plain Go functions that can use your database, mailer and queue.

Use it for work that repeats on the clock. Don't use it to do something once, later ("remind this user
in 3 days"): use a delayed [queue job](queue.md#send-a-follow-up-email-three-days-later) or a
[workflow](workflow.md). And don't use it for work triggered by a user action: dispatch a queue job
from that action instead.

**Contents:** [How it works](#how-it-works) · [Cron expressions](#cron-expressions-in-5-minutes) ·
[Quick start](#quick-start) · [Use cases](#use-cases) · [Common mistakes](#common-mistakes) ·
[FAQ](#faq) · [Reference](#reference)

## How it works

1. At startup you **register tasks**: a name, a function, and a timetable
   (`schedule.Default.Call("prune", fn).DailyAt("02:00")`).
2. You **start the scheduler** with `schedule.Default.Start(ctx)`. It wakes at every minute boundary
   (10:41:00, 10:42:00, ...) and asks each task "are you due this minute?".
3. Each due task runs in its own goroutine, so a slow task never delays the others.
4. A task that returns an error is logged and its `LastError` is set. It is **not** retried; it runs
   again at its next scheduled time. If you need retries, let the task dispatch a
   [queue job](#send-a-weekly-digest-every-monday-through-the-queue).

The scheduler works to the minute: there are no seconds in a timetable.

## Cron expressions in 5 minutes

Every timetable is stored as a **cron expression**: five fields separated by spaces.

```text
┌───────── minute        0-59
│ ┌─────── hour          0-23 (24-hour clock)
│ │ ┌───── day of month  1-31
│ │ │ ┌─── month         1-12
│ │ │ │ ┌─ day of week   0-7 (0 and 7 are Sunday, 1 is Monday ... 6 is Saturday)
│ │ │ │ │
* * * * *
```

In each field you can write:

| You write | It means | Example | Example means |
|---|---|---|---|
| `*` | every value | `*` in the hour field | every hour |
| a number | exactly that value | `30` in the minute field | at minute 30 |
| `a-b` | a range | `1-5` in the day-of-week field | Monday to Friday |
| `a,b,c` | a list | `1,15` in the day-of-month field | the 1st and the 15th |
| `*/n` | every n-th value | `*/15` in the minute field | minutes 0, 15, 30, 45 |
| `a-b/n` | every n-th value in a range | `9-17/2` in the hour field | 9, 11, 13, 15, 17 |

Common timetables:

| Cron | Helper method | Runs |
|---|---|---|
| `* * * * *` | `EveryMinute()` | every minute |
| `*/5 * * * *` | `EveryFiveMinutes()` | every 5 minutes |
| `*/15 * * * *` | `EveryFifteenMinutes()` | at :00, :15, :30, :45 |
| `0 * * * *` | `Hourly()` | at the start of every hour |
| `0 0 * * *` | `Daily()` | every day at midnight |
| `0 2 * * *` | `DailyAt("02:00")` | every day at 02:00 |
| `30 8 * * 1-5` | `DailyAt("08:30").Weekdays()` | 08:30, Monday to Friday |
| `0 10 * * 0,6` | `DailyAt("10:00").Weekends()` | 10:00, Saturday and Sunday |
| `0 0 * * 0` | `Weekly()` | Sunday at midnight |
| `30 8 * * 1` | `WeeklyOn(1, "08:30")` | Monday at 08:30 |
| `0 0 1 * *` | `Cron("0 0 1 * *")` | midnight on the 1st of every month |
| `0 9 1,15 * *` | `Cron("0 9 1,15 * *")` | 09:00 on the 1st and the 15th |
| `0 6 1 1 *` | `Cron("0 6 1 1 *")` | 06:00 on 1 January |

Not supported: names (`MON`, `JAN`), shortcuts (`@daily`, `@hourly`), seconds, and the `L`, `W`, `#`
and `?` characters some cron versions have. `Cron` rejects them and the task is disabled (see
[Common mistakes](#common-mistakes)).

**One trap:** if you restrict *both* the day of month and the day of week, a day matches when
*either* matches (this is how classic cron works). `0 9 13 * 5` runs on every 13th **and** every
Friday, not only on Friday the 13th.

## Quick start

**1. A task**: `tasks/hello.go`

```go
package tasks

import (
	"context"
	"log"
	"time"

	"github.com/lynjsx/lyn-go/src/schedule"
)

func init() {
	schedule.Default.Call("say-hello", func(ctx context.Context) error {
		log.Println("hello from the scheduler, the time is", time.Now().Format("15:04"))
		return nil
	}).Describe("Log a line every minute").EveryMinute()
}
```

**2. Start the scheduler in `main.go`**

```go
package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"

	_ "app/tasks" // runs tasks' init(), which registers the scheduled tasks

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/dev"
	"github.com/lynjsx/lyn-go/src/schedule"
)

func main() {
	app := lyn.FromConfig("lyn.json")
	if app.Hot {
		dev.NewStudio(".", app)
	}

	// Stop at startup if a schedule has a typo such as DailyAt("0930").
	// Otherwise that task would silently never run.
	if err := schedule.Default.Err(); err != nil {
		log.Fatal(err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// The scheduler wakes at every minute boundary and starts the tasks that are due.
	schedDone := make(chan struct{})
	go func() {
		schedule.Default.Start(ctx) // returns after ctx is canceled and running tasks have returned
		close(schedDone)
	}()

	go app.MustRun()

	<-ctx.Done()
	<-schedDone
}
```

Replace `app` in `"app/tasks"` with the module name from your `go.mod`.

**3. Run it**

```bash
lyn serve --port=3000
```

Within a minute (at the next `:00` seconds) the terminal prints:

```text
hello from the scheduler, the time is 10:42
```

and again every minute after that. While `lyn serve` runs, **Activity → Schedules** in Studio (`http://127.0.0.1:3000/_lyn/studio`)
lists the tasks with their timetable, next run, last run and last error. **Run now** runs one at once, whatever its timetable says.

> **The scheduler runs your app.** `lyn schedule:work`, `lyn schedule:run` and `lyn schedule:list` build your app and
> run its binary, so they know your tasks. `schedule.Default.Start(ctx)` in `main.go`, as above, needs no second process.

## Use cases

All use cases below are files in the same `tasks` package as the quick start. They share the `Manila`
timezone from the first one. Each task registers itself in `init()`; the scheduler started in `main.go`
runs them.

### Clean up expired sessions every night at 2am

Use this for housekeeping that should happen when traffic is low: expired sessions and tokens, old
temporary files, stale carts.

```go
package tasks

import (
	"context"
	"log"
	"time"
	_ "time/tzdata" // embeds the timezone database, so LoadLocation works in slim containers

	"github.com/lynjsx/lyn-go/src/auth"
	"github.com/lynjsx/lyn-go/src/db"
	"github.com/lynjsx/lyn-go/src/schedule"
)

// Manila is the business's timezone. Without .Timezone(...), "02:00" means 02:00
// in the server's local zone, which is often UTC.
var Manila = mustLoadLocation("Asia/Manila")

func mustLoadLocation(name string) *time.Location {
	loc, err := time.LoadLocation(name)
	if err != nil {
		panic(err)
	}
	return loc
}

func init() {
	schedule.Default.Call("prune-expired", func(ctx context.Context) error {
		// In-memory login sessions that have expired.
		n := auth.DefaultSessions.PruneExpired()

		// Password-reset tokens older than their expiry time.
		res, err := db.Default().Table("password_resets").
			Where("expires_at", "<", time.Now().Unix()).
			Delete(ctx)
		if err != nil {
			return err // logged, and shown as LastError in Studio
		}
		rows, _ := res.RowsAffected()
		log.Printf("prune-expired: %d sessions, %d reset tokens", n, rows)
		return nil
	}).
		Describe("Delete expired sessions and password-reset tokens").
		DailyAt("02:00").    // 2am...
		Timezone(Manila).    // ...Manila time
		WithoutOverlapping() // if last night's run is still going, skip this one
}
```

### Send a weekly digest every Monday through the queue

Use `Job` instead of `Call` when the work is slow or must be retried: the scheduler only puts a
[queue job](queue.md) on the queue, and a queue worker does the work with retries.

```go
package tasks

import (
	"context"

	"github.com/lynjsx/lyn-go/src/queue"
	"github.com/lynjsx/lyn-go/src/schedule"
)

// SendWeeklyDigest is a queue job. The scheduler only puts it on the queue;
// a queue worker does the slow part, with retries.
type SendWeeklyDigest struct {
	Audience string `json:"audience"`
}

func init() {
	queue.Register("send_weekly_digest", func(ctx context.Context, job SendWeeklyDigest) error {
		// ... load this week's posts, then dispatch one email job per subscriber ...
		return nil
	})

	schedule.Default.Job("weekly-digest", SendWeeklyDigest{Audience: "all"}, queue.OnQueue("emails")).
		Describe("Queue the Monday morning digest").
		WeeklyOn(1, "08:30"). // 1 = Monday (0 = Sunday ... 6 = Saturday)
		Timezone(Manila)
}
```

`Job` always uses the global `queue.Default`, so you need a queue worker listening on `"emails"`
(see the [queue quick start](queue.md#quick-start)).

### Sync stock every 10 minutes during office hours

Use `Cron` when the helper methods can't express the timetable.

```go
package tasks

import (
	"context"

	"github.com/lynjsx/lyn-go/src/schedule"
)

func syncInventory(ctx context.Context) error {
	// ... fetch stock levels from the warehouse API and update products ...
	return nil
}

func init() {
	// Cron fields: minute hour day-of-month month day-of-week
	//   */10   every 10 minutes
	//   9-17   from 09:00 to 17:59
	//   *      any day of the month
	//   *      any month
	//   1-5    Monday to Friday
	schedule.Default.Call("sync-inventory", syncInventory).
		Describe("Pull warehouse stock every 10 minutes in office hours").
		Cron("*/10 9-17 * * 1-5").
		Timezone(Manila).
		WithoutOverlapping() // a slow warehouse API must not cause two syncs at once
}
```

### Create invoices on the 1st of the month, and a report on the last day

Use this for billing cycles and month-end reports. Cron has no "last day of the month", so check the
date inside the task.

```go
package tasks

import (
	"context"
	"time"

	"github.com/lynjsx/lyn-go/src/schedule"
)

func closeMonth(ctx context.Context, month time.Month, year int) error {
	// ... total the month's usage and create invoices ...
	return nil
}

func init() {
	// Invoices at midnight on the 1st of every month, for the month that just ended.
	schedule.Default.Call("monthly-invoices", func(ctx context.Context) error {
		lastMonth := time.Now().In(Manila).AddDate(0, 0, -1) // the 1st minus one day
		return closeMonth(ctx, lastMonth.Month(), lastMonth.Year())
	}).
		Describe("Create last month's invoices").
		Cron("0 0 1 * *"). // minute 0, hour 0, day 1, every month, any weekday
		Timezone(Manila)

	// Cron has no "last day of the month". Run every day at 23:00 and
	// return early unless tomorrow is the 1st.
	schedule.Default.Call("month-end-report", func(ctx context.Context) error {
		now := time.Now().In(Manila)
		if now.AddDate(0, 0, 1).Day() != 1 {
			return nil // not the last day of the month
		}
		// ... send the month-end report ...
		return nil
	}).
		Describe("Month-end report on the last day of each month").
		DailyAt("23:00").
		Timezone(Manila)
}
```

### Back up the database with a shell command

Use `Command` to run an existing program (`pg_dump`, `rsync`, a script) on a timetable.

```go
package tasks

import (
	"github.com/lynjsx/lyn-go/src/schedule"
)

func init() {
	// Command runs a program directly, not through a shell: no pipes, no "> file",
	// no $VARS. Each argument is a separate string.
	schedule.Default.Command("db-backup",
		"pg_dump", "--format=custom", "--file=/backups/shop.dump", "shop").
		Describe("Nightly database backup").
		DailyAt("03:30").
		Timezone(Manila).
		WithoutOverlapping()

	// If you need shell features, run the shell yourself.
	schedule.Default.Command("prune-backups",
		"sh", "-c", "find /backups -name '*.dump' -mtime +14 -delete").
		Describe("Delete backups older than 14 days").
		Weekly(). // Sunday 00:00
		Timezone(Manila)
}
```

If the program exits with a non-zero code, the task's error includes the program's output, for
example `schedule command "pg_dump" failed: exit status 1: pg_dump: error: connection refused`.

### Wake sleeping workflows every minute

Use this when your app has [workflows](workflow.md) that call `wf.Sleep`: something must call `Tick`
to wake them.

```go
package tasks

import (
	"context"
	"log"

	"github.com/lynjsx/lyn-go/src/schedule"
	"github.com/lynjsx/lyn-go/src/workflow"
)

func init() {
	// Workflows that called wf.Sleep(...) only wake up when someone calls Tick.
	schedule.Default.Call("wake-workflows", func(ctx context.Context) error {
		n, err := workflow.Default.Tick(ctx)
		if n > 0 {
			log.Printf("woke %d sleeping workflow(s)", n)
		}
		return err
	}).
		Describe("Resume workflows whose sleep is over").
		EveryMinute().
		WithoutOverlapping()
}
```

### Run a task on only one server

Use this when you run several copies of your app (behind a load balancer, or `--replicas`). Each copy
has its own scheduler, so without a lock every copy sends the 7am report: the boss gets it three
times. `OnOneServer` takes a lock first; only the copy that gets it runs the task.

The lock needs storage that all copies share. This `Locker` uses a database table:

```go
package tasks

import (
	"context"
	"time"

	"github.com/lynjsx/lyn-go/src/db"
)

// DBLocker lets several copies of your app agree on who runs a task, using a
// table they all share:
//
//	CREATE TABLE schedule_locks (lock_key VARCHAR(255) PRIMARY KEY, expires_at BIGINT NOT NULL);
type DBLocker struct {
	Conn *db.Connection
}

// TryLock must be atomic: exactly one server gets true for the same key.
func (l DBLocker) TryLock(ctx context.Context, key string, ttl time.Duration) (bool, error) {
	now := time.Now().Unix()
	// Remove locks that have expired, so their keys can be taken again.
	if _, err := l.Conn.Table("schedule_locks").Where("expires_at", "<", now).Delete(ctx); err != nil {
		return false, err
	}
	// Insert the lock. If another server inserted it first, nothing is inserted
	// (ON CONFLICT DO NOTHING) and RowsAffected is 0.
	res, err := l.Conn.Table("schedule_locks").Upsert(ctx,
		map[string]any{"lock_key": key, "expires_at": now + int64(ttl/time.Second)},
		[]string{"lock_key"}, []string{})
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func (l DBLocker) Unlock(ctx context.Context, key string) error {
	_, err := l.Conn.Table("schedule_locks").WhereEq("lock_key", key).Delete(ctx)
	return err
}
```

Then register the task once the database is connected (for example from `main.go`):

```go
package reports

import (
	"context"
	"log"

	"app/tasks"
	"github.com/lynjsx/lyn-go/src/db"
	"github.com/lynjsx/lyn-go/src/schedule"
)

func sendDailyReport(ctx context.Context) error {
	log.Println("daily report sent")
	return nil
}

// Register is called from main after the database is connected.
func Register(conn *db.Connection) {
	// Three copies of the app run behind a load balancer. Without OnOneServer,
	// all three send the report at 07:00: the boss gets it three times.
	schedule.Default.Call("daily-report", sendDailyReport).
		Describe("Email the daily sales report").
		DailyAt("07:00").
		Timezone(tasks.Manila).
		OnOneServer(tasks.DBLocker{Conn: conn})
}
```

This locker relies on `ON CONFLICT DO NOTHING` reporting 0 affected rows, which is what SQLite and
Postgres do (and MySQL with the default `clientFoundRows=false`). On Redis, `SET key 1 NX PX ttl` does
the same job (see [Locker adapters](#locker-adapters)).

### Check your timetable in a test

Use `IsDue` to prove that a task runs when you think it does, including the timezone. Calling the task
function directly tests what it does. Run with `lyn test ./...`.

```go
package tasks

import (
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/src/schedule"
)

func findTask(name string) *schedule.Task {
	for _, t := range schedule.Default.Tasks() {
		if t.Name == name {
			return t
		}
	}
	return nil
}

func TestCleanupRunsAt2amManila(t *testing.T) {
	if err := schedule.Default.Err(); err != nil {
		t.Fatal(err) // catches typos such as DailyAt("0930")
	}
	task := findTask("prune-expired")

	twoAM := time.Date(2026, 12, 16, 2, 0, 0, 0, Manila)
	if !task.IsDue(twoAM) {
		t.Fatal("should run at 02:00 Manila")
	}
	if task.IsDue(twoAM.Add(time.Minute)) {
		t.Fatal("should not run at 02:01")
	}
	// The same moment in UTC is 18:00 the day before.
	if !task.IsDue(time.Date(2026, 12, 15, 18, 0, 0, 0, time.UTC)) {
		t.Fatal("should run at 18:00 UTC")
	}
}
```

`schedule.Default.RunDue(ctx, someTime)` runs every task due at `someTime` and waits for them, returning
their errors by task name. Use a separate `schedule.New()` in tests that should not touch your real tasks.

## Common mistakes

**Nothing runs.**
Cause: `schedule.Default.Start(ctx)` is never called, or the package that registers tasks is never
imported, so its `init()` never runs.
Fix: start the scheduler in `main.go` and import the tasks package (`_ "app/tasks"`).

**`lyn schedule:list` says "No scheduled tasks registered."**
Cause: nothing imports the package that registers the tasks.
Fix: import it in `main.go` (`_ "app/tasks"`), and register tasks before `app.MustRun()`.

**The 2am task runs at 10am (or 6pm).**
Cause: no `Timezone`, so the time is read in the server's local timezone. Servers and containers often
run in UTC.
Fix: `.Timezone(loc)` with `loc, _ := time.LoadLocation("Asia/Manila")`. Import `_ "time/tzdata"` so
`LoadLocation` also works in containers without timezone files.

**`DailyAt("03:00").Weekdays()` works, but `Weekdays().DailyAt("03:00")` runs every day.**
Cause: `DailyAt`, `WeeklyOn`, `Daily` and the other timetable methods replace the whole expression,
including the day-of-week field that `Weekdays()` set.
Fix: call `Weekdays()` / `Weekends()` last.

**A task runs every minute.**
Cause: `Call` without a timetable method. The default is `* * * * *`.
Fix: always add a timetable (`DailyAt`, `Hourly`, `Cron`...).

**A task never runs, and the log says `task will not run` or `disabled`.**
Cause: an invalid timetable: `DailyAt("0930")`, `DailyAt("24:00")`, `Cron("0 9 * * MON")`. The task is
disabled instead of running at a wrong time.
Fix: use `"09:30"` and numbers in cron. Check `schedule.Default.Err()` at startup (quick start) so the
app refuses to start with a typo.

**The report is sent three times.**
Cause: three copies of the app each run their own scheduler.
Fix: `.OnOneServer(locker)` ([use case](#run-a-task-on-only-one-server)), or start the scheduler in one
process only.

**A task runs twice at the same time.**
Cause: the run takes longer than the interval (a 10-minute sync scheduled every 5 minutes).
Fix: `.WithoutOverlapping()` skips a run while the previous one is still going.

**The 2am task didn't run last night.**
Cause: the app was stopped (or deploying) at 2am. The scheduler catches up minutes it missed while the
process was *running but stalled* (up to 60), but not minutes from before the process started.
Fix: make the task safe to run at another time and run it at startup too, or schedule it more often
(every hour) and let it skip work that is already done.

**A failing task is not retried.**
Cause: scheduled tasks run once per due time. An error is only logged and kept in `LastError`.
Fix: use `Job` so a queue job does the work with retries.

## FAQ

**Can a task run every 10 seconds?** No, the smallest unit is a minute. For a faster loop, use a
`time.Ticker` in a goroutine.

**Does the task start at exactly 02:00:00?** Shortly after. The scheduler wakes at the minute boundary
and starts the due tasks in goroutines.

**What happens on daylight-saving days?** Classic cron rules: a fixed-hour task in a skipped hour runs
once right after the gap; in a repeated hour it runs once, the first time. See
[Semantics](#semantics). (Asia/Manila has no daylight saving.)

**Where do I see the tasks and their last result?** `schedule.Default.Tasks()` returns them, with
`Expr`, `Description`, `LastRun` and `LastError`; use `Last()` for the last two while tasks may be running. In
development, Studio's **Activity → Schedules** shows them, also the runs of `lyn schedule:work` and `lyn schedule:run`.

**Can I add or remove tasks while the app runs?** You can add tasks with `Call` at any time; they are
picked up at the next minute. There is no method to remove a task. Use a flag checked inside the task
to switch it off.

## Reference

In-process 5-field cron task scheduler supporting Go callbacks, queued background jobs (`Job`),
OS/shell commands (`Command`), human-readable descriptions (`Describe`), weekday/weekend/weekly helpers,
timezone support, and overlap prevention.

### API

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
func (s *Scheduler) Call(name string, fn func(ctx context.Context) error) *Task // default timetable: every minute
func (s *Scheduler) Job(name string, job any, opts ...queue.DispatchOption) *Task // dispatches onto queue.Default
func (s *Scheduler) Command(name string, bin string, args ...string) *Task      // exec.CommandContext, no shell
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
func (t *Task) Weekly() *Task                       // Sunday 00:00
func (t *Task) WeeklyOn(dow int, hhmm string) *Task // dow: 0=Sunday..6=Saturday (7=Sunday), "HH:MM" ("" = 00:00)
func (t *Task) Weekdays() *Task                     // sets dow field to 1-5 (Mon-Fri)
func (t *Task) Weekends() *Task                     // sets dow field to 0,6 (Sun,Sat)
func (t *Task) Timezone(loc *time.Location) *Task
func (t *Task) WithoutOverlapping() *Task
func (t *Task) OnOneServer(l Locker) *Task
func (t *Task) Err() error
func (t *Task) IsDue(at time.Time) bool
func (t *Task) NextRun(from time.Time) (at time.Time, ok bool) // the next minute it is due; !ok: none within four years, or an invalid timetable
func (t *Task) RunNow(ctx context.Context) (ran bool, err error) // once, whatever the timetable says; !ran: WithoutOverlapping holds it
func (t *Task) GiveBackLock(ctx context.Context) error // after a run whose process crashed: ends its lock across instances before OverlapTTL does
func (t *Task) Last() (at time.Time, failed string)              // LastRun and LastError, safe to read while it runs
// Task.OverlapTTL time.Duration (cross-instance WithoutOverlapping lock TTL, default 24h)

type Task struct {
    Name        string
    Description string
    Expr        string // 5-field cron: min hour dom month dow
    Fn          func(ctx context.Context) error
    NoOverlap   bool
    Location    *time.Location
    LastRun     time.Time
    LastError   string
    OverlapTTL  time.Duration
    // ...
}
```

- `Cron`, `EveryMinute` ... `Weekly`, `DailyAt` and `WeeklyOn` replace the whole expression.
  `Weekdays` and `Weekends` only replace the day-of-week field, so call them last.
- `Job` sets the description to `Dispatch queue job <type>`; a later `Describe` overrides it.

### Semantics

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
  default 60; older ones are dropped and logged). The first `Tick` processes only the current
  minute, so runs due before the process started are not replayed. On cancellation `Start` waits
  for running tasks, which receive the canceled context. Task panics are recovered, logged and
  recorded in `LastError`.
- **`RunDue`** (used by `lyn schedule:run` from system cron) runs the tasks due at `now`
  synchronously and returns their errors, as before.
- **Errors** returned by a task are logged via `Logf` and stored in `LastError`; the task is not
  retried.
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

### CLI commands

```bash
lyn schedule:list [--json]
lyn schedule:run [--at=2026-12-18T09:30:00Z]
lyn schedule:work
* * * * * cd /srv/app && ./app schedule:run     # system cron, with the built binary
```

They run in your app's own binary, like the [queue commands](queue.md#cli-commands). `schedule:run` runs the tasks
that are due this minute and exits; `schedule:work` keeps running.

### Example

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
unique key and an `expires_at` column, ...), `Unlock` a delete. A database version is shown in
[Run a task on only one server](#run-a-task-on-only-one-server). With the third-party
[go-redis](https://github.com/redis/go-redis) client (`github.com/redis/go-redis/v9`):

```go
type redisLocker struct{ rdb *redis.Client }

func (l redisLocker) TryLock(ctx context.Context, key string, ttl time.Duration) (bool, error) {
    return l.rdb.SetNX(ctx, key, "1", ttl).Result()
}
func (l redisLocker) Unlock(ctx context.Context, key string) error { return l.rdb.Del(ctx, key).Err() }

schedule.Default.Call("nightly-report", sendReport).DailyAt("02:00").OnOneServer(redisLocker{rdb})
```
