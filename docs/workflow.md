# `src/workflow`: durable multi-step processes

```go
import "github.com/lynjsx/lyn-go/src/workflow"
```

A [workflow](glossary.md#workflow) is a business process written as one ordinary Go function, where
some steps happen now and others happen hours or days later: "charge the card, reserve the stock,
and refund if the stock is gone", "send a welcome email, wait 3 days, send tips", "ask a manager to
approve this refund, then pay it". Lyn saves the result of every finished step in a **journal**. The
function can then pause (for days, or until a webhook arrives), survive a restart, and continue where
it stopped without running finished steps again.

Use a workflow when a process has several steps that must each happen exactly once, waits for time
or for outside events, or needs to undo earlier steps when a later one fails. For one piece of
background work with retries, a [queue job](queue.md) is simpler. For "every night at 2am", use
[`src/schedule`](schedule.md). For a plain database change that must be all-or-nothing, use a
[transaction](glossary.md#transaction).

**Contents:** [How it works](#how-it-works) · [Quick start](#quick-start) · [Use cases](#use-cases) ·
[Common mistakes](#common-mistakes) · [FAQ](#faq) · [Reference](#reference)

## How it works

```text
workflow.Default.Start(ctx, "onboarding", input)
   │
   ├─ Step "send-welcome"      runs → result saved in the journal
   ├─ Sleep "wait-before-tips" saves "wake at 10:42" → run status "sleeping" → Start returns
   │
   ...  (no goroutine waits; the process can restart)
   │
workflow.Default.Tick(ctx)     called by your timer: the wake time has passed
   │   the function runs again from the top:
   ├─ Step "send-welcome"      already in the journal → returns the saved result, does NOT send again
   ├─ Sleep "wait-before-tips" time is up → continues
   └─ Step "send-tips"         runs → saved → run status "completed"
```

Words used on this page:

- **Run**: one execution of a workflow for one input, with an ID such as `wf_3f9a...`. Each run has a
  status: `running`, `sleeping`, `waiting_event`, `completed` or `failed`.
- **Step**: `workflow.Step(wf, "name", fn)` runs `fn` once and saves its return value under `"name"`.
- **Journal**: the saved step results (and sleep times and events) of one run.
- **Replay**: running the function again from the top. Finished steps return their saved results
  instantly, so the code reaches the point where it stopped.
- **Sleep**: `wf.Sleep("name", d)` pauses the run until `d` has passed. You must call `Tick`
  regularly to wake sleeping runs.
- **Event / Signal**: `workflow.AwaitEvent[T](wf, "name")` pauses the run until your code calls
  `engine.Signal(ctx, runID, "name", payload)`, for example from a button or a
  [webhook](glossary.md#webhook).
- **Compensation**: a step that undoes an earlier step (a refund undoes a charge). Lyn has no
  automatic undo; you write compensation steps yourself, as in [use case 1](#run-a-checkout-that-charges-reserves-stock-and-refunds-on-failure).

## Quick start

A signup button starts an onboarding run: a welcome email now, tips 10 seconds later (in real life,
3 days later).

**1. The workflow**: `flows/onboarding.go`

```go
package flows

import (
	"context"
	"log"
	"time"

	"github.com/lynjsx/lyn-go/src/workflow"
)

type Onboarding struct {
	UserID string `json:"userId"`
	Email  string `json:"email"`
}

func init() {
	workflow.Register("onboarding", func(wf *workflow.Run, in Onboarding) error {
		// Step 1 runs once. Its result is saved in the run's journal, so when the
		// function runs again later, this step is skipped.
		_, err := workflow.Step(wf, "send-welcome", func(ctx context.Context) (bool, error) {
			log.Printf("welcome email to %s", in.Email)
			return true, nil
		})
		if err != nil {
			return err
		}

		// Pause. In a real app this would be days (72*time.Hour). The run is saved
		// as "sleeping"; no goroutine waits, and a restart does not lose it.
		if err := wf.Sleep("wait-before-tips", 10*time.Second); err != nil {
			return err // not a failure: this is how a run pauses. Always return it.
		}

		_, err = workflow.Step(wf, "send-tips", func(ctx context.Context) (bool, error) {
			log.Printf("tips email to %s", in.Email)
			return true, nil
		})
		return err
	})
}
```

**2. Start it from a page**: `ui/pages/signup.lyng`

```go
package pages

import (
	"context"
	"fmt"

	"app/flows"
	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/workflow"
)

// SignUp creates the user, then starts their onboarding workflow.
func SignUp(ctx context.Context, email string) (string, error) {
	// ... create the user in your database ...
	run, err := workflow.Default.Start(ctx, "onboarding", flows.Onboarding{UserID: "u_1", Email: email})
	if err != nil {
		return "", err
	}
	// Start returns when the run finishes or pauses: here, at the Sleep.
	return fmt.Sprintf("Run %s is %s", run.ID, run.Status), nil
}

func Signup() lyn.Node {
	email := lyn.State("ada@example.com")
	msg := lyn.State("")

	return (
		<main>
			<input value={email} onInput={(e) => email = e.target.value} />
			<button onClick={() => msg = SignUp(email)}>Sign up</button>
			<p>{msg}</p>
		</main>
	)
}
```

**3. Wake sleeping runs from `main.go`**

```go
package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	_ "app/flows" // runs flows' init(), which registers the workflows

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/dev"
	"github.com/lynjsx/lyn-go/src/workflow"
)

func main() {
	app := lyn.FromConfig("lyn.json")
	if app.Hot {
		dev.NewStudio(".", app)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Sleeping runs only wake up when Tick is called. Call it on a timer.
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if _, err := workflow.Default.Tick(ctx); err != nil {
					log.Printf("workflow tick: %v", err)
				}
			}
		}
	}()

	go app.MustRun()
	<-ctx.Done()
}
```

One second is fine for a demo with the in-memory journal. With sleeps measured in hours, ticking
every 30 seconds or every minute is enough (a [scheduled task](schedule.md#wake-sleeping-workflows-every-minute) works too).

**4. Run it**

```bash
lyn serve --port=3000
```

Open http://127.0.0.1:3000/signup and click **Sign up**. The page shows
`Run wf_... is sleeping`, and the terminal prints:

```text
welcome email to ada@example.com
tips email to ada@example.com      ← about 10 seconds later
```

The welcome email is printed only once, even though the function ran twice. While `lyn serve` runs,
**Activity → Workflows** in Studio (`http://127.0.0.1:3000/_lyn/studio`) lists the runs with their status; **Open** shows a run's
input, its steps with their results, and the event or time it waits for.

## Use cases

### Run a checkout that charges, reserves stock and refunds on failure

Use this when several systems must change together (payment provider, inventory, orders), and a
failure halfway must be undone. This pattern is often called a *saga*.

```go
package flows

import (
	"context"
	"errors"

	"github.com/lynjsx/lyn-go/src/workflow"
)

type Checkout struct {
	OrderID string         `json:"orderId"`
	Cents   int            `json:"cents"`
	Items   map[string]int `json:"items"` // SKU -> quantity
}

var ErrOutOfStock = errors.New("out of stock")

// Your payment and inventory code. The idempotency keys ("checkout-<order>") make
// a repeated call safe if a step runs again after a crash.
var (
	chargeCard = func(ctx context.Context, key string, cents int) (string, error) { return "ch_123", nil }
	refund     = func(ctx context.Context, key, chargeID string) error { return nil }
	reserve    = func(ctx context.Context, orderID string, items map[string]int) error { return nil }
	setStatus  = func(ctx context.Context, orderID, status string) error { return nil }
)

func init() {
	workflow.Register("checkout", func(wf *workflow.Run, in Checkout) error {
		// 1. Take the money. If this fails, nothing happened yet: just fail the run.
		chargeID, err := workflow.Step(wf, "charge-card", func(ctx context.Context) (string, error) {
			return chargeCard(ctx, "checkout-"+in.OrderID, in.Cents)
		})
		if err != nil {
			return err
		}

		// 2. Reserve the stock. "Out of stock" is an answer, not a crash, so the step
		// returns false (which is saved) instead of an error. A real error (database
		// down) fails the run, and Resume later tries this step again.
		reserved, err := workflow.Step(wf, "reserve-stock", func(ctx context.Context) (bool, error) {
			err := reserve(ctx, in.OrderID, in.Items)
			if errors.Is(err, ErrOutOfStock) {
				return false, nil
			}
			return err == nil, err
		})
		if err != nil {
			return err
		}

		if !reserved {
			// 3a. Compensate: undo step 1. Each undo is a step too, so it runs once.
			if _, err := workflow.Step(wf, "refund-card", func(ctx context.Context) (bool, error) {
				return true, refund(ctx, "refund-"+in.OrderID, chargeID)
			}); err != nil {
				return err
			}
			_, err := workflow.Step(wf, "mark-cancelled", func(ctx context.Context) (bool, error) {
				return true, setStatus(ctx, in.OrderID, "cancelled: out of stock")
			})
			return err
		}

		// 3b. Everything worked.
		_, err = workflow.Step(wf, "mark-paid", func(ctx context.Context) (bool, error) {
			return true, setStatus(ctx, in.OrderID, "paid")
		})
		return err
	})
}
```

Start it with `workflow.Default.Start(ctx, "checkout", flows.Checkout{...})`. What happens:

| Situation | Result |
|---|---|
| Everything works | `charge-card`, `reserve-stock`, `mark-paid` run; status `completed` |
| Out of stock | `charge-card`, `reserve-stock` (saved as `false`), `refund-card`, `mark-cancelled`; status `completed` |
| Inventory database is down | status `failed`, `run.Error` is the error. Later, `workflow.Default.Resume(ctx, runID)` skips `charge-card` (already saved, so the card is not charged again) and retries `reserve-stock` |

Why "out of stock" is saved as `false` and not returned as an error: a failed run can be resumed. If
"out of stock" failed the run, a later `Resume` would try `reserve-stock` again. If stock had arrived
in the meantime, the order would go through after the refund. Saving the answer makes every replay
take the same path.

### Send a three-part email course, one email per day

Use this for drip campaigns and reminders: a fixed series of actions with waits in between, which
stops early when something changes.

```go
package flows

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/lynjsx/lyn-go/src/workflow"
)

type EmailCourse struct {
	UserID string `json:"userId"`
	Email  string `json:"email"`
}

var lessons = []string{"Getting started", "Your first project", "Going live"}

// stillSubscribed asks the database whether the user unsubscribed meanwhile.
var stillSubscribed = func(ctx context.Context, userID string) (bool, error) { return true, nil }

func init() {
	workflow.Register("email-course", func(wf *workflow.Run, in EmailCourse) error {
		for i, title := range lessons {
			if i > 0 {
				// Every Sleep and Step needs its own name: "wait-1", "wait-2"...
				// Reusing a name returns the first saved result instead of running again.
				if err := wf.Sleep(fmt.Sprintf("wait-%d", i), 24*time.Hour); err != nil {
					return err
				}
			}

			// Read the database inside a Step. Code outside steps runs again every time
			// the run resumes, so it must give the same answer each time.
			subscribed, err := workflow.Step(wf, fmt.Sprintf("check-%d", i), func(ctx context.Context) (bool, error) {
				return stillSubscribed(ctx, in.UserID)
			})
			if err != nil {
				return err
			}
			if !subscribed {
				return nil // finish early: the run is "completed"
			}

			if _, err := workflow.Step(wf, fmt.Sprintf("lesson-%d", i), func(ctx context.Context) (bool, error) {
				log.Printf("lesson %d (%s) to %s", i+1, title, in.Email)
				return true, nil
			}); err != nil {
				return err
			}
		}
		return nil
	})
}
```

Changing `lessons` while runs are in progress changes what old runs do when they wake up. Add new
items at the end, or register the new version under a new name (`"email-course-v2"`) and let old runs
finish on the old one.

### Wait for a manager's approval, and reject automatically after 7 days

Use this when a person must decide before the process continues: refunds over a limit, account
closures, content moderation.

`flows/approval.go`:

```go
package flows

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/lynjsx/lyn-go/src/workflow"
)

type RefundRequest struct {
	OrderID string `json:"orderId"`
	Cents   int    `json:"cents"`
}

// Decision is the payload of the "decision" event.
type Decision struct {
	Approved bool   `json:"approved"`
	By       string `json:"by"`
}

func init() {
	workflow.Register("refund-approval", func(wf *workflow.Run, in RefundRequest) error {
		// Pause until someone calls Signal(runID, "decision", Decision{...}).
		// This can take minutes or weeks; nothing runs in the meantime.
		dec, err := workflow.AwaitEvent[Decision](wf, "decision")
		if err != nil {
			return err // the pause, as with Sleep: always return it
		}

		if !dec.Approved {
			_, err := workflow.Step(wf, "tell-customer-no", func(ctx context.Context) (bool, error) {
				log.Printf("refund for %s rejected by %s", in.OrderID, dec.By)
				return true, nil
			})
			return err
		}

		_, err = workflow.Step(wf, "issue-refund", func(ctx context.Context) (bool, error) {
			log.Printf("refunding %d cents for %s (approved by %s)", in.Cents, in.OrderID, dec.By)
			return true, nil // ... call the payment provider with key "refund-"+in.OrderID ...
		})
		return err
	})
}

// RequestRefund starts a run. Save run.ID with the order so the approval page can find it.
func RequestRefund(ctx context.Context, orderID string, cents int) (string, error) {
	run, err := workflow.Default.Start(ctx, "refund-approval", RefundRequest{OrderID: orderID, Cents: cents})
	if err != nil {
		return "", err
	}
	return run.ID, nil // run.Status == workflow.StatusWaitingEvent
}

// Decide is called by the manager's Approve / Reject buttons.
func Decide(ctx context.Context, runID string, approved bool, manager string) (string, error) {
	run, err := workflow.Default.Signal(ctx, runID, "decision", Decision{Approved: approved, By: manager})
	if err != nil {
		return "", err // ErrNotWaiting if it was already decided
	}
	return string(run.Status), nil // "completed"
}

// AutoReject is a scheduled task: requests nobody decided within 7 days are rejected.
// (AwaitEvent itself has no timeout.)
func AutoReject(ctx context.Context) error {
	runs, err := workflow.Default.Store.ListRuns(ctx)
	if err != nil {
		return err
	}
	for _, r := range runs {
		if r.Name == "refund-approval" && r.Status == workflow.StatusWaitingEvent &&
			time.Since(r.CreatedAt) > 7*24*time.Hour {
			if _, err := Decide(ctx, r.ID, false, "auto-timeout"); err != nil {
				log.Printf("auto-reject %s: %v", r.ID, err)
			}
		}
	}
	return nil
}

// Describe is used by the approval page.
func Describe(ctx context.Context, runID string) (string, error) {
	st, err := workflow.Default.Store.LoadRun(ctx, runID)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s is %s", st.ID, st.Status), nil
}
```

`ui/pages/approve.lyng`, the manager's page:

```go
package pages

import (
	"context"

	"app/flows"
	"github.com/lynjsx/lyn-go/lyn"
)

// Approve and Reject run on the server. In a real app, protect them with
// //lyn:auth manager (see auth.md) and take the manager's name from the session.
func Approve(ctx context.Context, runID string) (string, error) {
	return flows.Decide(ctx, runID, true, "manager")
}

func Reject(ctx context.Context, runID string) (string, error) {
	return flows.Decide(ctx, runID, false, "manager")
}

//lyn:route /refunds/{runID}/approve
func ApproveRefund(runID string) lyn.Node {
	status := lyn.State("waiting for your decision")

	return (
		<main>
			<h1>Refund request {runID}</h1>
			<button onClick={() => status = Approve(runID)}>Approve</button>
			<button onClick={() => status = Reject(runID)}>Reject</button>
			<p>Status: {status}</p>
		</main>
	)
}
```

Run `AutoReject` once an hour with `schedule.Default.Call("auto-reject-refunds", flows.AutoReject).Hourly()`.
A second click on **Approve** gets an error wrapping `workflow.ErrNotWaiting`, so a decision is never
applied twice.

### Continue an order when the payment webhook arrives

Use this when an outside system tells you, later and over HTTP, that something happened: a bank
transfer arrived, a parcel was delivered, a document was signed.

`flows/payment.go`:

```go
package flows

import (
	"context"
	"log"

	"github.com/lynjsx/lyn-go/src/workflow"
)

type BankTransferOrder struct {
	OrderID string `json:"orderId"`
	Cents   int    `json:"cents"`
}

// PaymentEvent is what our webhook passes on to the run.
type PaymentEvent struct {
	Status string `json:"status"` // "paid" or "failed"
	Ref    string `json:"ref"`
}

func init() {
	workflow.Register("bank-transfer-order", func(wf *workflow.Run, in BankTransferOrder) error {
		// Show the customer the bank details; then wait for the provider's webhook.
		if _, err := workflow.Step(wf, "email-bank-details", func(ctx context.Context) (bool, error) {
			log.Printf("order %s: please transfer %d cents", in.OrderID, in.Cents)
			return true, nil
		}); err != nil {
			return err
		}

		pay, err := workflow.AwaitEvent[PaymentEvent](wf, "payment")
		if err != nil {
			return err
		}

		_, err = workflow.Step(wf, "ship-or-cancel", func(ctx context.Context) (string, error) {
			if pay.Status != "paid" {
				log.Printf("order %s: payment failed, cancelling", in.OrderID)
				return "cancelled", nil
			}
			log.Printf("order %s: paid (ref %s), shipping", in.OrderID, pay.Ref)
			return "shipped", nil
		})
		return err
	})
}
```

`ui/api/webhooks.lyng`, the endpoint the provider calls:

```go
package api

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/http"
	"os"

	"app/flows"
	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/workflow"
)

// The payment provider calls this when a transfer arrives. When we created the
// payment we gave the provider the run ID as its reference, so it sends it back.
//
//lyn:route POST /webhooks/payments
func PaymentWebhook(ctx context.Context, runID string, status string, ref string) (map[string]any, error) {
	// Only the provider may call this. Check the secret it sends with every call.
	got := lyn.Request(ctx).Header.Get("X-Webhook-Token")
	want := os.Getenv("PAYMENT_WEBHOOK_TOKEN")
	if want == "" || subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
		return nil, lyn.NewRpcError("invalid webhook token", http.StatusUnauthorized)
	}

	_, err := workflow.Default.Signal(ctx, runID, "payment", flows.PaymentEvent{Status: status, Ref: ref})
	if errors.Is(err, workflow.ErrNotWaiting) {
		// Providers send the same webhook more than once. The first one already
		// counted, so answer 200 to stop the provider from retrying.
		return map[string]any{"ok": true, "duplicate": true}, nil
	}
	if err != nil {
		return nil, err
	}
	return map[string]any{"ok": true}, nil
}
```

Try it: start the app with `PAYMENT_WEBHOOK_TOKEN=s3cret`, start a run with
`workflow.Default.Start(ctx, "bank-transfer-order", ...)`, and send its ID:

```bash
curl -X POST http://127.0.0.1:3000/webhooks/payments \
  -H 'Content-Type: application/json' -H 'X-Webhook-Token: s3cret' \
  -d '{"runID":"wf_909556084e63afb2","status":"paid","ref":"tx9"}'
# {"ok":true}            the first time
# {"duplicate":true,"ok":true}   every time after that
```

If the webhook arrives *before* the run reaches `AwaitEvent` (for example while it is still sleeping),
`Signal` keeps the payload and the run uses it when it gets there.

### Keep runs across restarts with the database journal

Use this in production. The default `MemoryJournal` loses every run when the process stops; the
`DatabaseJournal` keeps them in the `_lyn_workflow_runs` table, shared by all your app processes.

```go
package flows

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/lynjsx/lyn-go/src/db"
	"github.com/lynjsx/lyn-go/src/workflow"
)

// UseDatabase stores runs in the _lyn_workflow_runs table (created on first use),
// so they survive restarts and every app process sees the same runs.
// Call it from main before you start, signal or tick any workflow.
func UseDatabase(conn *db.Connection) {
	workflow.Default.Store = workflow.NewDatabaseJournal(conn)
}

// ResumeInterrupted restarts runs that were in the middle of a step when a process
// crashed or was redeployed. Run it every few minutes (for example from src/schedule).
// Sleeping and waiting runs don't need it: Tick and Signal continue those.
func ResumeInterrupted(ctx context.Context) error {
	runs, err := workflow.Default.Store.ListRuns(ctx)
	if err != nil {
		return err
	}
	for _, r := range runs {
		// Recently updated "running" runs are probably still running somewhere.
		if r.Status != workflow.StatusRunning || time.Since(r.UpdatedAt) < 10*time.Minute {
			continue
		}
		_, err := workflow.Default.Resume(ctx, r.ID)
		switch {
		case errors.Is(err, workflow.ErrRunLocked):
			// Another process is still working on it. Leave it alone.
		case err != nil:
			log.Printf("resume %s (%s): %v", r.ID, r.Name, err)
		default:
			log.Printf("resumed %s (%s)", r.ID, r.Name)
		}
	}
	return nil
}
```

Set `workflow.Default.Store` rather than replacing `workflow.Default` with `workflow.NewEngine(...)`:
the workflows registered in `init()` belong to the existing engine. Nothing resumes an interrupted
`running` run by itself (`Tick` only wakes `sleeping` runs), which is why `ResumeInterrupted` exists.
Several processes can call `Tick`, `Signal` and `Resume` at the same time: a lease in the table makes
sure only one of them executes a given run at a time.

### Test a workflow without waiting three days

Use a fake clock (`Engine.NowFunc`) and call `Tick` yourself. Run with `lyn test ./...`.

```go
package flows

import (
	"context"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/src/workflow"
)

func TestOnboardingSendsTipsAfterTheSleep(t *testing.T) {
	ctx := context.Background()

	// A fake clock: the test decides what "now" is.
	now := time.Now()
	workflow.Default.NowFunc = func() time.Time { return now }
	t.Cleanup(func() { workflow.Default.NowFunc = nil })

	run, err := workflow.Default.Start(ctx, "onboarding", Onboarding{UserID: "u_1", Email: "ada@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != workflow.StatusSleeping {
		t.Fatalf("want sleeping, got %s", run.Status)
	}

	// Jump past the sleep and wake the run, as the ticker in main.go would.
	now = now.Add(11 * time.Second)
	if _, err := workflow.Default.Tick(ctx); err != nil {
		t.Fatal(err)
	}

	st, err := workflow.Default.Store.LoadRun(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if st.Status != workflow.StatusCompleted {
		t.Fatalf("want completed, got %s (%s)", st.Status, st.Error)
	}
	if _, sent := st.Journal["send-tips"]; !sent {
		t.Fatal("tips step did not run")
	}
}
```

## Common mistakes

**A sleeping run never wakes up.**
Cause: nothing calls `Tick`.
Fix: call `workflow.Default.Tick(ctx)` on a timer (quick start) or from a scheduled task.

**An email is sent twice, or a value changes between replays.**
Cause: the side effect (or `time.Now()`, `rand`, a database read) is outside a `Step`. Code outside
steps runs again on every replay.
Fix: put every side effect and every non-repeatable value inside a `Step`, and use the step's
return value.

**A step in a loop runs only once, and later iterations get the first result.**
Cause: every iteration uses the same step name. A name already in the journal returns its saved result.
Fix: make names unique and stable: `fmt.Sprintf("lesson-%d", i)`. Use IDs, not timestamps.

**The second `AwaitEvent` for the same name returns the first payload at once, and a second `Signal` fails with `ErrNotWaiting`.**
Cause: each event name is delivered once per run.
Fix: use a different name for each wait (`"reply-1"`, `"reply-2"`).

**The run fails with `workflow suspended: sleeping`, or the code after `Sleep` runs too early.**
Cause: the error from `wf.Sleep` or `AwaitEvent` was ignored or wrapped in a new error type. That
error is how the run pauses.
Fix: `if err := wf.Sleep(...); err != nil { return err }`. Return it unchanged; wrapping it with
`fmt.Errorf("...: %w", err)` is fine.

**All runs are gone after a restart.**
Cause: the default `MemoryJournal`.
Fix: `workflow.Default.Store = workflow.NewDatabaseJournal(conn)` ([use case 5](#keep-runs-across-restarts-with-the-database-journal)).

**`workflow "checkout" not registered`.**
Cause: the package with `workflow.Register` in `init()` is never imported, or you replaced
`workflow.Default` after registering.
Fix: import the package from `main.go` (`_ "app/flows"`) and change `workflow.Default.Store` instead of
`workflow.Default`.

**A failed run never retries.**
Cause: a step error marks the run `failed`. Workflows have no automatic retries.
Fix: call `workflow.Default.Resume(ctx, runID)` when the problem is fixed (finished steps are
skipped). For automatic retries of a flaky call, retry inside the step, or let the step dispatch a
[queue job](queue.md).

**The page that starts a workflow is slow.**
Cause: `Start` runs the steps before the first `Sleep` or `AwaitEvent` in the caller's goroutine,
so the request waits for them.
Fix: keep the first steps short, or start the workflow from a queue job.

**A panic in a step crashes the app.**
Cause: unlike queue handlers, workflow code is not protected by `recover`. A panic goes up to the
caller of `Start`, `Signal`, `Resume` or `Tick` (a `Tick` goroutine with a panic stops the whole
process), and the run stays `running`.
Fix: return errors instead of panicking; if a library you call can panic, recover inside the step
function and return an error.

**Old runs break after a deploy.**
Cause: steps were renamed, removed or reordered, or the input type changed. Old journals still
hold the old names.
Fix: only add steps at the end, keep names, or register a new version under a new workflow name.

## FAQ

**How is this different from a queue job?** A job is one unit of work with retries. A workflow is a
process of many steps, with waits and decisions between them, that remembers which steps are done.
A workflow step can dispatch jobs.

**What can a step return?** Any value that survives a JSON round-trip: structs with exported
fields, strings, numbers, slices, maps. The first run returns your value as is; a replay decodes it
from the journal's JSON, so a `map[string]any` gives back numbers as `float64`. Prefer a struct type.

**Can I see where a run is?** `workflow.Default.Store.LoadRun(ctx, id)` returns the `RunState`:
`Status`, `WaitingEvent`, `WakeAt`, `Error`, and the `Journal` keyed by step name. `ListRuns` returns
all runs, `workflow.Default.RecentRuns(ctx, 50)` the last changed ones. Studio's **Activity → Workflows** shows the last 50. With
the memory journal those are the runs of the server process only; with `NewDatabaseJournal` also a queue worker's.

**Can I cancel a run?** There is no cancel API. Send an event the workflow listens for (for example
a `"decision"` with `Approved: false`), or have the steps check a "cancelled" flag in your database.

**How precise is `Sleep`?** A run wakes on the first `Tick` after its wake time, so the delay is the
sleep plus up to one tick interval.

**Do I need one engine per workflow?** No. `workflow.Default` runs every registered workflow.
`NewEngine` and `RegisterOn` are for tests or for keeping a set of workflows separate.

## Reference

Durable step-journaled workflows surviving restarts, sleeps, and external webhook/event signals (backed
by Memory or SQL `_lyn_workflow_runs`).

### API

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
func (e *Engine) Resume(ctx context.Context, runID string) (*RunState, error) // no-op for completed runs; retries failed ones
func (e *Engine) Signal(ctx context.Context, runID, eventName string, payload any) (*RunState, error)
func (e *Engine) Tick(ctx context.Context) (int, error) // wakes due sleeping runs; returns how many it resumed without error

func (e *Engine) RecentRuns(ctx context.Context, limit int) ([]RunState, error) // the last changed first
func (e *Engine) FindRun(ctx context.Context, id string) (*RunState, error)      // nil when there is none

func (wf *Run) Sleep(stepName string, d time.Duration) error // journaled as "sleep:<stepName>"

// Engine fields
Store     JournalStore
OnStep    StepHook          // per step, replayed or not (set by trace.InstrumentAll)
NowFunc   func() time.Time  // clock used for sleeps (nil = time.Now); handy in tests
LeaseTTL  time.Duration // run lease lifetime, renewed every LeaseTTL/3 while executing (default 5m)
LeaseWait time.Duration // how long Start/Resume/Signal wait for another executor (default 30s)

// Run fields: ID, Name string; Ctx context.Context (the context passed to step functions)

var ErrNotWaiting error // Signal on a completed/failed run, or a duplicate event
var ErrRunLocked  error // another executor still holds the run after LeaseWait
var ErrLeaseLost  error // SaveRun from an executor whose lease expired and was taken over

type RunLocker interface { // implemented by MemoryJournal and DatabaseJournal
    AcquireRun(ctx context.Context, id, owner string, ttl time.Duration) (bool, error)
    ReleaseRun(ctx context.Context, id, owner string) error
}

// Optional for a store of your own: RecentRuns and FindRun, and so Studio, then read only what they show and create
// no table. Without it they use ListRuns and LoadRun.
type RunReader interface { // implemented by MemoryJournal and DatabaseJournal
    RecentRuns(ctx context.Context, limit int) ([]RunState, error)
    FindRun(ctx context.Context, id string) (*RunState, error)
}

func LeaseOwner(ctx context.Context) string // lease token of the executing run (for custom stores)
```

### Types

```go
type Status string

const (
    StatusRunning      Status = "running"
    StatusSleeping     Status = "sleeping"
    StatusWaitingEvent Status = "waiting_event"
    StatusCompleted    Status = "completed"
    StatusFailed       Status = "failed"
)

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

type JournalStore interface {
    SaveRun(ctx context.Context, st RunState) error
    LoadRun(ctx context.Context, id string) (*RunState, error)
    ListRuns(ctx context.Context) ([]RunState, error)
    DueSleeping(ctx context.Context, now time.Time) ([]RunState, error)
}

type StepHook func(ctx context.Context, runID, workflowName, stepName string, replayed bool, dur time.Duration, err error)
```

### Rules for workflow functions

- The function may run many times for one run (after each sleep, event, resume). It must reach the
  same steps in the same order each time, so keep side effects and non-repeatable values inside steps.
- A `Step` whose function returns an error is not saved; the run becomes `failed` with `Error` set, and
  `Start`/`Signal`/`Resume` return the error. `Resume` runs the function again and retries that step.
- A step name already in the journal returns the saved value without calling the function.
- `Sleep` and `AwaitEvent` return a special error the first time; return it so the run is saved as
  `sleeping` / `waiting_event`. `Start`, `Signal` and `Tick` return a nil error for a paused run.
- Panics in workflow code are not recovered.

### Concurrency & delivery semantics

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

### Schema

`_lyn_workflow_runs` gained two lease columns, `locked_until BIGINT NOT NULL DEFAULT 0` (unix ms) and
`locked_by VARCHAR(64) NOT NULL DEFAULT ''`. `DatabaseJournal` adds them automatically to tables created
by older versions (`ALTER TABLE ... ADD COLUMN`, `ADD` on SQL Server); the database user needs ALTER
permission once. `SaveRun` is an UPDATE-then-INSERT inside one transaction (no more Delete+Insert gap).

### Example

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
