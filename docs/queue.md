# `src/queue`: background jobs

```go
import "github.com/lynjsx/lyn-go/src/queue"
```

A queue lets your app say "do this later" and answer the user right away. Sending an email can take
3 seconds; generating a PDF can take a minute. If you do that work inside the request, the user waits
and stares at a spinner. Instead, you put a small note on a queue (a [job](glossary.md#queue-job)), the
page responds at once, and a [worker](glossary.md#worker) running in the background picks the note up
and does the work. If the work fails, the queue tries again later ([retry and backoff](glossary.md#retry-and-backoff)).

Use a queue for slow or unreliable work the user does not need to wait for: emails, webhooks to other
services, reports, image resizing, calls to payment or shipping APIs. Don't use it when the user needs
the result in the same response (for example "is this coupon valid?"), for work that must run at a
fixed time every day (use [`src/schedule`](schedule.md)), or for a process with many steps that can
pause for days (use [`src/workflow`](workflow.md)).

**Contents:** [How it works](#how-it-works) · [Quick start](#quick-start) · [Use cases](#use-cases) ·
[Common mistakes](#common-mistakes) · [FAQ](#faq) · [Reference](#reference)

## How it works

```text
 browser ──click──> your RPC ──queue.Dispatch(job)──> queue storage ──> worker ──> your handler
          <──"done!"──┘  (returns in milliseconds)                        │
                                                                          ├─ returns nil   → job deleted
                                                                          ├─ returns error → tried again later
                                                                          └─ fails MaxTries times → failed-jobs list
```

Words used on this page:

- **Job**: a Go struct holding the data the work needs, such as `SendReceipt{OrderID: 42}`. Lyn saves it as JSON.
- **Handler**: the function that does the work for one kind of job. You link it to a name with `queue.Register`.
- **Dispatch**: put a job on the queue. It returns a job ID such as `job_1f3a...`.
- **Worker**: goroutines that take jobs off the queue and run their handlers (`queue.Worker`).
- **Driver**: where jobs are stored while they wait. Lyn has three:

| Driver | Where jobs wait | Survives a restart? | Use it for |
|---|---|---|---|
| `MemoryDriver` (the default) | in the memory of the current process | no | development, small apps, and when the worker runs in the same process as the web server |
| `DatabaseDriver` | the `_lyn_jobs` table | yes | production; workers in other processes or on other machines |
| `SyncDriver` | nowhere: `Dispatch` runs the handler at once and returns its error | n/a | tests and debugging |

- **Retry and backoff**: when a handler returns an error, the job runs again later. Each wait is about twice
  the previous one (1s, 2s, 4s...), so a struggling service gets time to recover.
- **Dead letter / failed jobs**: a job that failed on every try is moved to a separate list
  ([dead letter](glossary.md#dead-letter)) so a person can look at it and retry it.
- **Idempotent**: a handler is [idempotent](glossary.md#idempotent) when running it twice has the same
  effect as running it once. Queues can run a job more than once (see [below](#make-a-job-safe-to-run-twice)),
  so this matters.

## Quick start

This app has a "Place order" button. The click saves the order and returns at once; the receipt
email (a fake 3-second send) happens in the background.

**1. The job and its handler**: `jobs/receipt.go` (a plain Go file, not `.lyng`)

```go
package jobs

import (
	"context"
	"log"
	"time"

	"github.com/lynjsx/lyn-go/src/queue"
)

// SendReceipt is the job's data. Lyn stores it as JSON, so use exported fields
// and plain values (IDs, strings, numbers), not pointers or database rows.
type SendReceipt struct {
	OrderID int    `json:"orderId"`
	Email   string `json:"email"`
}

func init() {
	// "send_receipt" is saved with every queued job. Don't rename it while jobs are waiting.
	queue.Register("send_receipt", func(ctx context.Context, job SendReceipt) error {
		time.Sleep(3 * time.Second) // pretend the email provider is slow
		log.Printf("receipt for order %d sent to %s", job.OrderID, job.Email)
		return nil // nil means "done"; an error means "try again later"
	})
}
```

**2. The page that dispatches the job**: `ui/pages/index.lyng`

```go
package pages

import (
	"context"
	"fmt"
	"sync/atomic"

	"app/jobs"
	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/queue"
)

var lastOrderID atomic.Int64

// PlaceOrder runs on the server when the button is clicked.
func PlaceOrder(ctx context.Context, email string) (string, error) {
	orderID := int(lastOrderID.Add(1))
	// ... save the order in your database here ...

	// Queue the slow work and return at once. The worker sends the email a moment later.
	jobID, err := queue.Dispatch(ctx, jobs.SendReceipt{OrderID: orderID, Email: email})
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("Order %d placed. Receipt queued as %s.", orderID, jobID), nil
}

func Index() lyn.Node {
	email := lyn.State("ada@example.com")
	msg := lyn.State("")

	return (
		<main>
			<input value={email} onInput={(e) => email = e.target.value} />
			<button onClick={() => msg = PlaceOrder(email)}>Place order</button>
			<p>{msg}</p>
		</main>
	)
}
```

Replace `app` in `"app/jobs"` with the module name from your `go.mod`.

**3. Start a worker in `main.go`**

```go
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	_ "app/jobs" // runs jobs' init(), which registers the job handlers

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/dev"
	"github.com/lynjsx/lyn-go/src/queue"
)

func main() {
	app := lyn.FromConfig("lyn.json")
	if app.Hot {
		dev.NewStudio(".", app) // Lyn Studio at /_lyn/studio while `lyn serve` runs
	}

	// ctx is canceled when you press Ctrl+C or the process gets SIGTERM.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// The worker: 2 goroutines that take jobs off the "default" queue and run them.
	worker := &queue.Worker{Queues: []string{"default"}, Concurrency: 2}
	workerDone := make(chan struct{})
	go func() {
		worker.Start(ctx) // returns after ctx is canceled and running jobs have returned
		close(workerDone)
	}()

	go app.MustRun() // the web server

	<-ctx.Done() // wait for Ctrl+C
	<-workerDone // let jobs that are running finish
}
```

**4. Run it and watch the result**

```bash
lyn serve --port=3000
```

Open http://127.0.0.1:3000 and click **Place order**. The message appears at once. About 3 seconds
later the terminal prints:

```text
receipt for order 1 sent to ada@example.com
```

Open http://127.0.0.1:3000/_lyn/studio and choose **Database → Queue & Jobs** to see pending, delayed and failed
jobs, progress, and a retry button for failed jobs.

> **The worker runs your app.** `lyn queue:work` builds your app and runs its binary as a worker, so it has your
> handlers and your driver. With the default in-memory driver each process has a queue of its own: use
> [a database driver](#run-workers-in-their-own-process-with-the-database-driver) to see the web server's jobs.

## Use cases

Each use case is a complete file. They all use `queue.Default`, the global queue, and need a worker
running as in the [quick start](#quick-start).

### Retry a flaky payment API with backoff

Use this when an outside service sometimes times out or returns HTTP 503, and you want Lyn to keep
trying for a while instead of failing the order.

```go
package billing

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/lynjsx/lyn-go/src/queue"
)

type ChargeOrder struct {
	OrderID int `json:"orderId"`
	Cents   int `json:"cents"`
}

// ErrCardDeclined is a permanent error: trying again will not help.
var ErrCardDeclined = errors.New("card declined")

// chargeCard calls your payment provider. The idempotency key tells the provider
// "this is the same charge as before", so a retry never bills the customer twice.
var chargeCard = func(ctx context.Context, idempotencyKey string, cents int) error {
	// ... call the provider's API ...
	return nil
}

func init() {
	// First retry after about 5s, then about 10s, 20s, 40s... never more than 10 minutes apart.
	// Set these once at startup, before any worker starts.
	queue.Default.BaseBackoff = 5 * time.Second
	queue.Default.MaxBackoff = 10 * time.Minute

	queue.Register("charge_order", func(ctx context.Context, job ChargeOrder) error {
		// Don't let one hung HTTP call hold a worker forever.
		ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()

		err := chargeCard(ctx, fmt.Sprintf("order-%d", job.OrderID), job.Cents)
		if errors.Is(err, ErrCardDeclined) {
			// Retrying won't help. Record the outcome and return nil so the job ends here.
			log.Printf("order %d: card declined", job.OrderID)
			// ... mark the order "payment failed" and tell the customer ...
			return nil
		}
		// nil: done. Any other error (timeout, HTTP 503...): the queue runs the job
		// again after a backoff, and gives up after MaxTries runs.
		return err
	})
}

// QueueCharge is called by checkout.
func QueueCharge(ctx context.Context, orderID, cents int) (string, error) {
	return queue.Dispatch(ctx, ChargeOrder{OrderID: orderID, Cents: cents},
		queue.WithMaxTries(5), // 5 runs in total: the first try and up to 4 retries
	)
}
```

What happens when the provider is down: run 1 fails → wait 2.5–5s → run 2 fails → wait 5–10s → run 3
fails → wait 10–20s → run 4 fails → wait 20–40s → run 5 fails → the job moves to the failed-jobs list.
The waits are random within each range ("jitter") so that 1,000 failed jobs don't all retry in the same
second. Lyn has no special "don't retry" error: to stop early, handle the case and return `nil`, as
with `ErrCardDeclined` above.

### Make a job safe to run twice

Use this for any job whose effect the user would notice twice: emails, charges, stock changes,
webhooks. A job can run more than once: the `DatabaseDriver` runs it again if the worker crashed or was
deployed mid-job, and a retry runs the whole handler again, including the parts that already worked.

The pattern is **check, act, record**:

```go
package shipping

import (
	"context"
	"fmt"
	"time"

	"github.com/lynjsx/lyn-go/src/db"
	"github.com/lynjsx/lyn-go/src/mail"
	"github.com/lynjsx/lyn-go/src/queue"
)

type SendShippedEmail struct {
	OrderID int64 `json:"orderId"`
}

func init() {
	queue.Register("send_shipped_email", func(ctx context.Context, job SendShippedEmail) error {
		orders := db.Default().Table("orders")

		// 1. Check: did an earlier run already do this?
		order, err := orders.WhereEq("id", job.OrderID).First(ctx)
		if err != nil {
			return err // database hiccup: retry later
		}
		if order == nil || order["shipped_email_at"] != nil {
			return nil // order deleted, or email already sent: nothing to do
		}

		// 2. Act. If this fails we return the error, nothing was recorded, and the retry sends it.
		err = mail.New().
			AddTo(fmt.Sprint(order["email"])).
			SetSubject(fmt.Sprintf("Order #%d has shipped", job.OrderID)).
			SetText("Your parcel is on its way.").
			Send(ctx)
		if err != nil {
			return err
		}

		// 3. Record that it is done, so the next run (if any) stops at step 1.
		_, err = db.Default().Table("orders").
			WhereEq("id", job.OrderID).
			Update(ctx, map[string]any{"shipped_email_at": time.Now().Unix()})
		return err
	})
}
```

There is still a tiny window: if the process dies between step 2 and step 3, the email goes out twice.
For an email that is fine. For money it is not, so also pass an **idempotency key** to the payment
provider (as `chargeCard` does in the previous use case): the provider then refuses to run the same
charge twice.

### Show job progress in the page

Use this for jobs that take long enough that the user wants a progress bar: exports, imports, video
processing. The handler reports progress, Lyn publishes it on a [live](live.md) channel, and the page
updates itself.

`jobs/export.go`:

```go
package jobs

import (
	"context"
	"fmt"
	"time"

	"github.com/lynjsx/lyn-go/src/queue"
)

type ExportOrders struct {
	UserID string `json:"userId"`
}

func init() {
	queue.Register("export_orders", func(ctx context.Context, job ExportOrders) error {
		const pages = 5
		for page := 1; page <= pages; page++ {
			if err := ctx.Err(); err != nil {
				return err // the worker is shutting down; the job will run again later
			}
			time.Sleep(time.Second) // pretend to load and write one page of orders
			// ReportProgress finds the job ID in ctx. Percent is 0..100.
			queue.ReportProgress(ctx, page*100/pages, fmt.Sprintf("Wrote page %d of %d", page, pages))
		}
		// The last call can carry a result, such as the file name.
		queue.ReportProgress(ctx, 100, "Done", map[string]string{"file": "orders-" + job.UserID + ".csv"})
		return nil
	})
}
```

`ui/pages/exports/index.lyng` starts the job and opens its progress page:

```go
package exports

import (
	"context"

	"app/jobs"
	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/queue"
)

// StartExport queues the export and returns the job ID at once.
func StartExport(ctx context.Context) (string, error) {
	return queue.Dispatch(ctx, jobs.ExportOrders{UserID: "u_1"})
}

//lyn:route /exports
func Index() lyn.Node {
	return (
		<main>
			<button onClick={() => {
				id := StartExport()
				lyn.Navigate("/exports/" + id)
			}}>Export my orders</button>
		</main>
	)
}
```

`ui/pages/exports/show.lyng` shows the progress bar:

```go
package exports

import (
	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/queue"
)

// JobView is what the browser sees. Declare it here, in the .lyng file, so the
// browser code knows its JSON field names.
type JobView struct {
	Status   string `json:"status"`
	Progress int    `json:"progress"`
	Message  string `json:"message"`
}

// JobStatus reads the progress the worker reported. The browser calls it again
// every time something is published on the "job:<id>" channel.
func JobStatus(id string) JobView {
	info, ok := queue.JobProgress(id)
	if !ok {
		return JobView{Status: "pending", Message: "Waiting for a worker..."}
	}
	return JobView{Status: info.Status, Progress: info.Progress, Message: info.Message}
}

//lyn:route /exports/{id}
func Show(id string) lyn.Node {
	job := lyn.LiveChannel("job:"+id, JobStatus(id))

	return (
		<section>
			<h1>Exporting your orders</h1>
			<progress max="100" value={job.Progress}></progress>
			<p>{job.Progress}% {job.Message}</p>
			{job.Status == "completed" ? <a href="/downloads/orders.csv">Download</a> : nil}
			{job.Status == "failed" ? <p>The export failed. Please try again.</p> : nil}
		</section>
	)
}
```

Add this to `main.go`, before `app.MustRun()` (imports: `net/http`, `github.com/lynjsx/lyn-go/src/live`):

```go
	// Live updates: serve /_lyn/live and allow pages to subscribe to "job:<id>".
	app.Live = live.Default
	live.Channel("job:{id}", func(r *http.Request, params map[string]string) bool {
		// Deny by default. In a real app, check that the signed-in user started
		// job params["id"]. This demo lets everyone watch.
		return true
	})
	// Every progress update (and the final completed/failed status) is published
	// on "job:<id>", so pages watching that channel refresh.
	queue.Default.OnProgress = func(info queue.ProgressInfo) {
		_, _ = live.Publish(context.Background(), "job:"+info.JobID, info, "progress")
	}
```

Progress is kept in the memory of the process that runs the job. When `lyn queue:work` runs the jobs in another
process, share both the progress and the live channel:

```go
	store := cache.NewDatabaseStore(db.Default()) // or cache.NewRedisStore, cache.NewFileStore
	queue.Default.ProgressStore = store           // queue.JobProgress finds jobs of every process
	live.UseDatabase(db.Default())                // live.Publish reaches pages of every process
```

Put this in `main.go` before `app.MustRun()`: the worker runs the same `main`.

### Stop double-clicks from queueing the same report twice

Use this when a button starts expensive work and users click it again while they wait.

```go
package reports

import (
	"context"
	"time"

	"github.com/lynjsx/lyn-go/src/queue"
)

type BuildMonthlyReport struct {
	AccountID string `json:"accountId"`
	Month     string `json:"month"` // "2026-12"
}

func init() {
	queue.Register("build_monthly_report", func(ctx context.Context, job BuildMonthlyReport) error {
		// ... a slow query and a PDF ...
		return nil
	})
}

// RequestReport is the RPC behind the "Email me this month's report" button.
func RequestReport(ctx context.Context, accountID string) (string, error) {
	month := time.Now().Format("2006-01")
	// While a job with this key is waiting on the "reports" queue, Dispatch does not add
	// a second one: it returns the ID of the job that is already there.
	return queue.Dispatch(ctx, BuildMonthlyReport{AccountID: accountID, Month: month},
		queue.OnQueue("reports"),
		queue.WithUniqueKey("report:"+accountID+":"+month),
	)
}
```

How long the key blocks duplicates depends on the driver. With the `DatabaseDriver` the key stays taken
until the job succeeds or is moved to the failed list. With the `MemoryDriver` it is free again as soon
as a worker *starts* the job, so a click during the run queues a second report. A worker must also
listen on `"reports"` (`Queues: []string{"default", "reports"}`).

### Send a follow-up email three days later

Use this for "do it later, once": review requests, trial-ending reminders, "you left items in your
cart" emails.

```go
package followup

import (
	"context"
	"time"

	"github.com/lynjsx/lyn-go/src/mail"
	"github.com/lynjsx/lyn-go/src/queue"
)

type AskForReview struct {
	OrderID int    `json:"orderId"`
	Email   string `json:"email"`
}

func init() {
	queue.Register("ask_for_review", func(ctx context.Context, job AskForReview) error {
		// Three days have passed. Check the order is still worth asking about
		// (not refunded, not reviewed yet) before you email.
		return mail.New().
			AddTo(job.Email).
			SetSubject("How was your order?").
			SetText("Tell us what you think: https://example.com/review").
			Send(ctx)
	})
}

// OnDelivered runs when the courier marks the order as delivered.
func OnDelivered(ctx context.Context, orderID int, email string) error {
	_, err := queue.Dispatch(ctx, AskForReview{OrderID: orderID, Email: email},
		queue.WithDelay(72*time.Hour), // no worker picks it up before then
	)
	return err
}

// RemindAt runs a job at a clock time instead of after a duration.
func RemindAt(ctx context.Context, job AskForReview, at time.Time) error {
	_, err := queue.Dispatch(ctx, job, queue.WithDelay(time.Until(at)))
	return err
}
```

A delayed job waits in the driver. With the default `MemoryDriver` it is gone if the process restarts
during those three days, so use the `DatabaseDriver` for delays longer than a few minutes. For work that
repeats ("every Monday"), use [`src/schedule`](schedule.md) instead. For a long chain of waits and steps
("wait 3 days, email, wait for a reply, then..."), use [`src/workflow`](workflow.md).

### Keep urgent jobs ahead of bulk jobs

Use this when one kind of job (password resets) must never wait behind thousands of another kind
(newsletters).

```go
package urgent

import (
	"context"

	"github.com/lynjsx/lyn-go/src/queue"
)

type SendPasswordReset struct {
	Email string `json:"email"`
}

type SendNewsletter struct {
	Email   string `json:"email"`
	IssueID int    `json:"issueId"`
	VIP     bool   `json:"vip"`
}

func init() {
	queue.Register("send_password_reset", func(ctx context.Context, j SendPasswordReset) error { return nil })
	queue.Register("send_newsletter", func(ctx context.Context, j SendNewsletter) error { return nil })
}

func ResetPassword(ctx context.Context, email string) error {
	// The user is staring at "check your inbox". This must not wait behind a newsletter.
	_, err := queue.Dispatch(ctx, SendPasswordReset{Email: email}, queue.OnQueue("critical"))
	return err
}

func QueueNewsletter(ctx context.Context, email string, issue int, vip bool) error {
	opts := []queue.DispatchOption{queue.OnQueue("bulk")}
	if vip {
		// Inside one queue, a higher priority runs first (the default is 0).
		opts = append(opts, queue.WithPriority(10))
	}
	_, err := queue.Dispatch(ctx, SendNewsletter{Email: email, IssueID: issue, VIP: vip}, opts...)
	return err
}

// StartWorkers is called from main.
func StartWorkers(ctx context.Context) {
	// One worker checks its queues in order for each job it takes:
	// "bulk" only gets a turn when "critical" is empty.
	go (&queue.Worker{Queues: []string{"critical", "bulk"}, Concurrency: 4}).Start(ctx)

	// A second worker only for "critical", so password resets still run
	// while all 4 goroutines above are busy with slow newsletter jobs.
	go (&queue.Worker{Queues: []string{"critical"}, Concurrency: 1}).Start(ctx)
}
```

A job that names a queue no worker listens on just waits there forever. Check `Stats` (or Studio) if
jobs never run.

### Run workers in their own process with the database driver

Use this in production: jobs survive restarts and deploys, and you can run the web server and the
workers as separate processes (or on separate machines) that share one database.

`main.go`:

```go
package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"

	_ "app/jobs"                       // registers the job handlers
	_ "github.com/jackc/pgx/v5/stdlib" // the Postgres driver for database/sql (use your database's driver)

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/db"
	"github.com/lynjsx/lyn-go/src/queue"
)

func main() {
	conn, err := db.Connect("pgx", os.Getenv("DATABASE_URL"))
	if err != nil {
		log.Fatal(err)
	}
	// Jobs now live in the _lyn_jobs table (created on first use): every process
	// sees the same queue, and nothing is lost when a process restarts.
	queue.UseDriver(queue.NewDatabaseDriver(conn))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	mode := "all"
	if len(os.Args) > 1 {
		mode = os.Args[1] // "web", "worker" or nothing
	}

	workerDone := make(chan struct{})
	if mode == "all" || mode == "worker" {
		w := &queue.Worker{Queues: []string{"default", "emails"}, Concurrency: 4}
		go func() { w.Start(ctx); close(workerDone) }()
	} else {
		close(workerDone)
	}

	if mode == "all" || mode == "web" {
		app := lyn.FromConfig("lyn.json")
		go app.MustRun()
	}

	<-ctx.Done()
	<-workerDone // finish running jobs before exiting
}
```

Build once, run the same binary in different modes:

```bash
lyn build --out=./app
./app queue:work --queue=default,emails --concurrency=4   # built in: needs no mode of your own
./app web        # the web server: dispatches jobs
./app worker     # a worker: runs jobs (start as many as you need)
./app            # both in one process, handy in development (`lyn serve` runs this mode)
```

Two workers never get the same job: the driver *reserves* a job before running it. If a worker dies,
its job becomes available again after `VisibilityTimeout` (5 minutes by default) and another worker
runs it. That is why handlers must be [idempotent](#make-a-job-safe-to-run-twice).

To be alerted when a job gives up, and to retry failed jobs from your own code (or an admin page):

```go
package alerts

import (
	"context"
	"log"
	"time"

	"github.com/lynjsx/lyn-go/src/queue"
)

// WatchForGiveUps logs every job that failed its last try. Call it from main,
// after trace.InstrumentAll (if you use it), so that hook keeps working.
func WatchForGiveUps() {
	prev := queue.Default.OnExecute // keep any hook already installed (tracing, Studio)
	queue.Default.OnExecute = func(ctx context.Context, env queue.Envelope, took time.Duration, err error) {
		if prev != nil {
			prev(ctx, env, took, err)
		}
		// env.Attempts is the number of this run (1, 2, 3...).
		if err != nil && env.Attempts >= env.MaxTries {
			log.Printf("ALERT: job %s (%s) gave up after %d tries: %v", env.ID, env.Name, env.Attempts, err)
			// ... send to Slack, PagerDuty, Sentry ...
		}
	}
}

// RetryAllFailed puts every failed job back on its queue with a fresh set of tries.
// `lyn queue:retry --all` does the same from a terminal.
func RetryAllFailed(ctx context.Context) (int, error) {
	drv := queue.Default.Driver()
	failed, err := drv.Failed(ctx)
	if err != nil {
		return 0, err
	}
	for _, job := range failed {
		log.Printf("retrying %s (%s), last error: %s", job.ID, job.Name, job.Error)
		if err := drv.RetryFailed(ctx, job.ID); err != nil {
			return 0, err
		}
	}
	return len(failed), nil
}
```

### Test that checkout queues a receipt

Use `queue.Fake()` to check *that* a job was dispatched, without running it. Use the `SyncDriver` to run
a handler right inside `Dispatch`. Run tests with `lyn test ./...` so `.lyng` files are compiled first.

`ui/pages/index_test.go`:

```go
package pages

import (
	"context"
	"encoding/json"
	"testing"

	"app/jobs"
	"github.com/lynjsx/lyn-go/src/queue"
)

func TestPlaceOrderQueuesReceipt(t *testing.T) {
	// Record dispatched jobs instead of storing or running them.
	fake := queue.Fake()
	// UseDriver turns fake mode off again for the next test.
	t.Cleanup(func() { queue.UseDriver(queue.NewMemoryDriver()) })

	if _, err := PlaceOrder(context.Background(), "ada@example.com"); err != nil {
		t.Fatal(err)
	}

	if n := fake.PushedCount("send_receipt"); n != 1 {
		t.Fatalf("want 1 send_receipt job, got %d", n)
	}
	var job jobs.SendReceipt
	if err := json.Unmarshal(fake.Dispatched()[0].Payload, &job); err != nil {
		t.Fatal(err)
	}
	if job.Email != "ada@example.com" {
		t.Fatalf("receipt goes to %q", job.Email)
	}
}

func TestReceiptHandlerRuns(t *testing.T) {
	// SyncDriver runs the handler inside Dispatch and returns its error.
	queue.UseDriver(queue.NewSyncDriver())
	t.Cleanup(func() { queue.UseDriver(queue.NewMemoryDriver()) })

	if _, err := queue.Dispatch(context.Background(), jobs.SendReceipt{OrderID: 1, Email: "ada@example.com"}); err != nil {
		t.Fatal(err)
	}
}
```

`lyntest.FakeAll(t)` fakes the queue together with mail, cache and the rest, and restores them after
the test (see [lyntest.md](lyntest.md)).

## Common mistakes

**Jobs are dispatched but never run.**
Cause: no worker is running, or no worker listens on the job's queue (`OnQueue("emails")` but the
worker has `Queues: []string{"default"}`).
Fix: start a `queue.Worker` in your app and list every queue name you use. `queue.Default.Stats(ctx)`
(or Studio) shows the jobs piling up as `Pending`.

**`lyn queue:status` says there are no jobs, but the app has some.**
Cause: the app uses the default `MemoryDriver`, whose jobs live in the web server's memory.
Fix: use `queue.NewDatabaseDriver(conn)`, opened in `main` before `app.MustRun()`.

**The worker process never sees the jobs the web server dispatched.**
Cause: both use the default `MemoryDriver`, which lives in one process's memory.
Fix: use `queue.NewDatabaseDriver(conn)` in both processes.

**Jobs disappear after a restart or deploy.**
Cause: the `MemoryDriver` keeps jobs in memory only.
Fix: use the `DatabaseDriver` in production.

**`queue: unregistered job type jobs.SendReceipt (call queue.Register first)`.**
Cause: `Dispatch` ran before `Register`, or the package that calls `Register` in `init()` is never
imported, so its `init()` never runs.
Fix: import the jobs package from `main.go` (`_ "app/jobs"`). The worker process needs it too.

**Customers get two emails, or are charged twice.**
Cause: the handler is not idempotent, and the job ran twice (a retry, or a crash during the job).
Fix: check, act, record ([use case 2](#make-a-job-safe-to-run-twice)), and pass idempotency keys to
payment APIs.

**A job with a permanent problem retries over and over.**
Cause: every returned error causes a retry, even "card declined" or "user deleted".
Fix: handle permanent problems in the handler and return `nil`.

**Job fields arrive empty in the handler.**
Cause: the job is stored as JSON, and JSON skips unexported (lowercase) fields, channels and functions.
Fix: use exported fields with plain types. Pass IDs and load fresh data in the handler, because the
row may have changed while the job waited.

**The progress bar shows `undefined%`.**
Cause: the page keeps a `queue.ProgressInfo` (a struct from another Go package) in browser state. The
browser code reads its Go field names (`Progress`), but the JSON it gets uses the tag names (`progress`).
Fix: declare a small view struct in the `.lyng` file, as `JobView` in [use case 3](#show-job-progress-in-the-page).

**`queue.JobProgress(id)` returns `ok == false`.**
Cause: progress exists only for jobs whose handler called `ReportProgress`, only in the process that
ran the job, and only for about an hour after it finished.
Fix: call `ReportProgress` in the handler; with separate worker processes, set
[`queue.Default.ProgressStore`](#show-job-progress-in-the-page).

**Jobs stop or restart halfway when you deploy.**
Cause: the process was killed while a handler was running.
Fix: cancel the worker's context on SIGTERM and wait for `Worker.Start` to return (quick start), check
`ctx.Err()` in long loops, and keep handlers idempotent so a rerun is harmless.

**The page only gets "The job failed".**
Cause: the JSON of a `queue.ProgressInfo` never holds the text of an ordinary error, in development either: it can name
hosts, files or SQL. The terminal, Lyn Studio, `info.Error` in Go and the failed jobs have the full text.
Fix: for something the visitor should read, return `lyn.NewRpcError("The file has no rows", 422)` from the handler.

**A job fails with "it has no data".**
Cause: the stored job has no payload or `null`, for example because a row was changed by hand. Such a job isn't run, as
its handler would get empty values.
Fix: dispatch it again.

## FAQ

**How many times does a job run?** Up to `MaxTries` times, 3 by default. `WithMaxTries(1)` means "never
retry". `MaxTries` counts every run, including the first.

**How long between retries?** Retry *n* waits a random time between half and all of
`BaseBackoff × 2^(n-1)`, capped at `MaxBackoff`. With the defaults (1s, 1h): 0.5–1s, 1–2s, 2–4s, and so on.

**Do jobs run in the order I dispatch them?** Mostly, not strictly. Within a queue, higher `Priority`
goes first, then the job that became available earliest. With `Concurrency` above 1, several jobs run at
the same time and can finish in any order. If order matters, use one worker goroutine for that queue, or
one job that does the steps in order.

**Can I cancel a job that is waiting?** There is no cancel API. Make the handler check whether the work
is still wanted (for example "is the order still unpaid?") and return `nil` if not.

**Can a job dispatch another job?** Yes. Call `queue.Dispatch(ctx, ...)` inside the handler.

**Should I use `go func() { ... }()` instead?** A goroutine is fine for work you can afford to lose. It
has no retries, no record of failures, and is lost on restart. A queue job has all three.

**Is there a shortcut for emails?** Yes: `mail.New()...Queue(ctx)` dispatches the send as a job (see
[mail.md](mail.md)). You still need a running worker.

## Reference

Typed background job queue with Sync, Memory, and SQL Database (`_lyn_jobs` / `_lyn_failed_jobs`)
drivers, priority ordering, unique-key deduplication, retries with exponential backoff, dead-letter
tracking, oversized payload cache offloading, opt-in live job progress tracking, queue stats, and
concurrent workers.

### Key types & globals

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

type FailedJob struct { // an entry of the dead-letter list
    Envelope
    Error    string    `json:"error"`
    FailedAt time.Time `json:"failedAt"`
}

type ProgressInfo struct {
    JobID     string    `json:"jobId"`
    Status    string    `json:"status"`   // "running", "pending", "completed", "failed"
    Progress  int       `json:"progress"` // 0..100
    Message   string    `json:"message,omitempty"`
    Result    any       `json:"result,omitempty"`
    Error     string    `json:"error,omitempty"` // in JSON: PublicError, never the real text
    UpdatedAt time.Time `json:"updatedAt"`

    PublicError string // "The job failed", or the message of a lyn.NewRpcError
}

type QueueStats struct {
    Pending         int `json:"pending"`
    Reserved        int `json:"reserved"` // running (reserved) jobs, DatabaseDriver only
    Delayed         int `json:"delayed"`
    Failed          int `json:"failed"`
    TrackedProgress int `json:"trackedProgress"`
}

type JobHook func(ctx context.Context, env Envelope, dur time.Duration, err error)
```

Defaults set by `Dispatch`: queue `"default"`, `MaxTries` 3, priority 0, available now.

### API

```go
func Register[T any](name string, fn func(ctx context.Context, job T) error)
func RegisterOn[T any](m *Manager, name string, fn func(ctx context.Context, job T) error)
func Dispatch(ctx context.Context, job any, opts ...DispatchOption) (string, error)
func UseDriver(d Driver) // also turns fake mode off
func Fake() *Manager     // records dispatched jobs on Default instead of running them

// Dispatch options
func OnQueue(name string) DispatchOption
func WithDelay(d time.Duration) DispatchOption
func WithMaxTries(n int) DispatchOption
func WithPriority(n int) DispatchOption     // higher priority pops first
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

// Drivers & Manager
func NewManager(driver Driver) *Manager
func NewSyncDriver() *SyncDriver
func NewMemoryDriver() *MemoryDriver
func NewDatabaseDriver(conn *db.Connection) *DatabaseDriver

func (m *Manager) Dispatch(ctx context.Context, job any, opts ...DispatchOption) (string, error)
func (m *Manager) ProcessNext(ctx context.Context, queueName string) (bool, error)
func (m *Manager) ExecuteEnvelope(ctx context.Context, env Envelope) error
func (m *Manager) UseDriver(d Driver)
func (m *Manager) Driver() Driver
func (m *Manager) EnableFake()
func (m *Manager) Dispatched() []Envelope
func (m *Manager) PushedCount(name string) int

// Concurrent worker pool
type Worker struct {
    Manager      *Manager      // default: queue.Default
    Queues       []string      // checked in order for every job; default: ["default"]
    Concurrency  int           // goroutines; default 4
    PollInterval time.Duration // sleep when all queues are empty; default 100ms
}
func (w *Worker) Start(ctx context.Context) // blocks until ctx is canceled and running jobs return

// Storage
type Driver interface {
    Push(ctx context.Context, env Envelope) error
    Pop(ctx context.Context, queueName string) (*Envelope, error)
    Fail(ctx context.Context, env Envelope, jobErr error) error
    Pending(ctx context.Context) ([]Envelope, error)
    Failed(ctx context.Context) ([]FailedJob, error)
    RetryFailed(ctx context.Context, id string) error
}
type ReservingDriver interface { // at-least-once drivers (DatabaseDriver)
    Driver
    Ack(ctx context.Context, env Envelope) error
    Release(ctx context.Context, env Envelope) error
    Extend(ctx context.Context, env Envelope) error
    ReservationTimeout() time.Duration
}
```

- `Dispatch` finds the job name from the Go type passed to `Register` (a pointer to the struct works
  too). Registering the same struct type under two names keeps the last name.
- In fake mode `Dispatch` still needs the job type to be registered.
- With the `SyncDriver`, `Dispatch` runs the handler once and returns its error; there are no retries.
- In production, the JSON of a `ProgressInfo` says "The job failed" instead of the error text, because progress is
  usually sent to browsers. `info.Error` in Go and the failed-jobs list keep the full text.
- Progress exists only for jobs whose handler calls `ReportProgress`. `OnProgress` fires for those
  updates and for their final `completed` / `failed` status (or `pending` when a retry is scheduled).

### Delivery guarantees, retries & errors

- **At-least-once (DatabaseDriver).** `Pop` atomically *reserves* a job (`reserved_at` / `reserved_by` via a
  conditional `UPDATE ... WHERE (reserved_at IS NULL OR reserved_at < now - VisibilityTimeout)` that must
  affect exactly one row), so two workers can never claim the same job. The row is deleted only after the
  handler succeeds (`Ack`); a retry clears the reservation (`Release`); a final failure moves it to
  `_lyn_failed_jobs` in one transaction. While a job runs the Manager extends the reservation every
  `VisibilityTimeout/3` (default timeout 5m). If a worker dies, the job becomes claimable again after the
  timeout. Attempts are counted at claim time, so a job that keeps crashing its worker is dead-lettered with
  `ErrMaxAttemptsExceeded` once it has used `MaxTries`. **Handlers must be idempotent.**
  When the database is away at the moment a job ends, the worker keeps the end and stores it as soon as it can, for as
  long as it runs; it goes on with other jobs after 30 seconds. A worker that is asked to stop still stores the end of the
  job it finished (it waits 5 seconds at most for a database that doesn't answer). Once another worker has taken the job over, the end
  is no longer stored: `ErrReservationLost` in the log.
  Drivers opt in by implementing `queue.ReservingDriver` (`Ack`, `Release`, `Extend`, `ReservationTimeout`).
  `Extend` treats "0 rows affected" as lost only when the row is really no longer reserved by this worker
  (MySQL/MariaDB count *changed* rows, so a heartbeat in the same second as the claim changes nothing).
  The claim and these guarantees are verified on real PostgreSQL and MySQL/MariaDB servers (8 concurrent
  pools) by the integration suite in [`integration/`](../integration/README.md).
- **MemoryDriver** removes a job from memory when a worker takes it. A retry pushes it back; if the process
  stops, that job and every waiting job are lost.
- **Panics** in handlers are recovered into an error wrapping `queue.ErrJobPanicked` (with stack) and the job
  is retried / dead-lettered like any failure. `Worker` also recovers panics from drivers and hooks.
- **Backoff**: retry *n* waits `min(BaseBackoff·2^(n-1), MaxBackoff)` with jitter in `[d/2, d]`
  (defaults 1s / 1h; overflow-safe for any attempt count).
- **Errors that cannot be returned** (failed re-enqueue, dead-letter or ack writes, heartbeat failures, driver
  errors seen by `Worker`) go to `Manager.OnError` (default `log.Printf`). `ProcessNext` also returns them
  joined with the job error.
- **Unique keys**: the DB driver keeps a unique index on `(queue, unique_key)` (NULL = no key), so concurrent
  `PushUnique` calls can't enqueue duplicates. A key stays taken until the job succeeds or is dead-lettered
  (it is still reserved while running). The MemoryDriver only compares with jobs that are still waiting, so
  its key is free again once a worker takes the job.
- **RetryFailed** keeps `MaxTries`, `Priority` and `UniqueKey` and resets `Attempts` to 0 (rows
  dead-lettered by older versions get `MaxTries` 3).
- **Overflow payloads**: when `OverflowCache` is set and a payload is larger than `OverflowThreshold`
  (default 64 KiB), the payload goes to the cache and the job only keeps its key. It is cached for the
  job's whole lifetime (delay + `MaxTries`·`MaxBackoff` + 7 days), deleted on success, and inlined into the
  dead-letter record on final failure so `RetryFailed` works later.
- **Progress** entries are pruned: completed/failed after `ProgressRetention` (default 1h), others after 24h,
  and at most `MaxTrackedProgress` (default 10000) are kept.

```go
type Manager struct {
    // ...
    OverflowCache      cache.Store   // nil = payloads always stored inline
    OverflowThreshold  int           // bytes; default 64 KiB; 0 disables overflow
    OnExecute          JobHook       // after every run (set by trace.InstrumentAll; chain it, don't replace it)
    OnProgress         func(info ProgressInfo)
    OnError            func(err error)
    BaseBackoff        time.Duration // default 1s
    MaxBackoff         time.Duration // default 1h
    ProgressRetention  time.Duration // default 1h; negative = only the cap applies
    MaxTrackedProgress int           // default 10000
    ProgressStore      cache.Store   // shares progress between processes; nil = this process only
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

### CLI commands

```bash
lyn queue:work [--queue=default,emails] [--concurrency=4] [--stop-when-empty]
lyn queue:status [--json]
lyn queue:failed [--json]
lyn queue:retry [--all|<id>]
./app queue:work --queue=emails        # the same commands, on the server, without the lyn tool or Go
```

The `lyn` tool builds the app in the current folder (or `--app=<folder>`) and runs the command in its binary,
once `main` reaches `app.MustRun()`; no web server starts. An app with an `http.Server` of its own calls
`lyn.RunConsole()` before it listens:

```go
func main() {
	queue.UseDriver(queue.NewDatabaseDriver(conn))
	app := lyn.FromConfig("lyn.json")
	lyn.RunConsole() // runs the command and exits when there is one, else returns
	log.Fatal(http.ListenAndServe(":3000", app))
}
```

In such a process, workers and schedulers that `main` starts itself stay idle, so no job runs twice.

### Example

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
