# `src/events`

```go
import "github.com/lynjsx/lyn-go/src/events"
```

`src/events` lets one part of your app announce that something happened ("an order was paid") without knowing which other parts react to it (send a receipt, update the sales report, notify the warehouse). The announcement is an **event**: a plain Go struct. Code that reacts is a **listener**: a function registered for that struct type. `events.Dispatch` calls every listener for the event's type.

Use it to keep your core code short when one action has several side effects, and to add new reactions later without touching the code that triggers them. Everything runs inside your Go process: events don't reach the browser (use [live.md](live.md) or [broadcast.md](broadcast.md) for that), don't survive a restart, and aren't shared between servers (use a [queue](queue.md) for work that must not be lost).

**Contents:** [Quick start](#quick-start) · [Use cases](#use-cases) · [Common mistakes](#common-mistakes) · [FAQ](#faq) · [Reference](#reference)

## Quick start

When an order is paid, send a receipt and update the sales report. Three files; `app` is the module name from your `go.mod`.

`shop/events.go`:

```go
package shop

import (
	"context"
	"log"

	"github.com/lynjsx/lyn-go/src/events"
)

// OrderPaid is an event: a plain struct that describes something that happened.
type OrderPaid struct {
	OrderID int
	Email   string
	Total   float64
}

// RegisterListeners connects the reactions to the event. Call it once at startup.
func RegisterListeners() {
	events.Listen(func(ctx context.Context, e OrderPaid) error {
		log.Printf("send receipt for order %d to %s", e.OrderID, e.Email)
		return nil
	})
	events.Listen(func(ctx context.Context, e OrderPaid) error {
		log.Printf("add order %d (%.2f) to the sales report", e.OrderID, e.Total)
		return nil
	})
}
```

`ui/pages/checkout.lyng`:

```go
package pages

import (
	"context"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/events"

	"app/shop"
)

// PayOrder runs on the server. It does the payment, then announces it.
// It doesn't need to know who reacts to the event.
func PayOrder(ctx context.Context, orderID int) (string, error) {
	// ... charge the card and mark the order as paid ...
	err := events.Dispatch(ctx, shop.OrderPaid{OrderID: orderID, Email: "ana@example.com", Total: 42.50})
	if err != nil {
		return "", err
	}
	return "Paid!", nil
}

func Checkout() lyn.Node {
	msg := lyn.State("")
	return (
		<main>
			<button onClick={() => {
				res, err := PayOrder(1001)
				if err != nil {
					msg = err.Error()
					return
				}
				msg = res
			}}>Pay</button>
			<p>{msg}</p>
		</main>
	)
}
```

`main.go`:

```go
package main

import (
	"github.com/lynjsx/lyn-go/lyn"

	"app/shop"
)

func main() {
	shop.RegisterListeners() // before the app starts serving requests

	app := lyn.FromConfig("lyn.json")
	app.MustRun()
}
```

Run `lyn serve`, open `http://127.0.0.1:8080/checkout` and click **Pay**. The terminal shows both log lines, in the order the listeners were registered, and the page shows "Paid!".

## Use cases

### Let a listener stop the action

`Dispatch` runs listeners one after another and stops at the first error, which it returns. Use this for checks that other modules own, such as stock limits.

```go
package more

import (
	"context"
	"errors"
	"fmt"
	"log"

	"github.com/lynjsx/lyn-go/src/events"
)

type ItemAddedToCart struct {
	SKU string
	Qty int
}

var stock = map[string]int{"MUG": 2}

var ErrOutOfStock = errors.New("out of stock")

// Listeners run in the order they were registered. Dispatch stops at the
// first error and returns it, so a check listener can veto the action.
func RegisterCartListeners() {
	events.Listen(func(ctx context.Context, e ItemAddedToCart) error {
		if stock[e.SKU] < e.Qty {
			return fmt.Errorf("%s: %w", e.SKU, ErrOutOfStock)
		}
		return nil
	})
	events.Listen(func(ctx context.Context, e ItemAddedToCart) error {
		log.Printf("reserve %d × %s", e.Qty, e.SKU) // only runs if the check passed
		return nil
	})
}

func AddToCart(ctx context.Context, sku string, qty int) error {
	if err := events.Dispatch(ctx, ItemAddedToCart{SKU: sku, Qty: qty}); err != nil {
		return err // errors.Is(err, ErrOutOfStock) works
	}
	// ... save the cart ...
	return nil
}
```

Listeners that already ran are not undone when a later one fails. Put checks first, or run the whole action in a [database transaction](db.md) and pass its `ctx` to `Dispatch`.

### Do slow work without making the user wait

`DispatchAsync` returns at once and runs each listener in its own goroutine. Use it for emails, webhooks and other slow calls whose result the user doesn't need to see.

```go
package more

import (
	"context"
	"log"
	"time"

	"github.com/lynjsx/lyn-go/src/events"
)

type UserSignedUp struct {
	UserID string
	Email  string
}

func RegisterSignupListeners() {
	events.Listen(func(ctx context.Context, e UserSignedUp) error {
		time.Sleep(2 * time.Second) // pretend: call a slow email API
		log.Printf("welcome email sent to %s", e.Email)
		return nil
	})

	// Errors and panics from async listeners can't reach the caller, so they come here.
	events.Default.OnAsyncError(func(ctx context.Context, event any, err error) {
		log.Printf("async listener failed for %T: %v", event, err)
	})
}

func SignUp(ctx context.Context, userID, email string) {
	// ... create the user ...

	// Returns at once; each listener runs in its own goroutine.
	// WithoutCancel: the request's ctx is cancelled when the response is sent,
	// but the listeners may still be running then.
	events.Default.DispatchAsync(context.WithoutCancel(ctx), UserSignedUp{UserID: userID, Email: email})
}
```

Async listeners run in no particular order and are lost if the process stops. For work that must survive a restart or be retried, dispatch a [queue job](queue.md) from the listener instead.

### Turn domain events into realtime updates

Keep realtime code out of your business logic: the code that closes a ticket only dispatches `TicketClosed`, and listeners push the change to open pages.

```go
package more

import (
	"context"
	"fmt"

	"github.com/lynjsx/lyn-go/src/broadcast"
	"github.com/lynjsx/lyn-go/src/events"
	"github.com/lynjsx/lyn-go/src/live"
)

type TicketClosed struct {
	TicketID int
	AgentID  string
}

// The code that closes tickets only dispatches TicketClosed. These listeners
// turn it into realtime updates for open pages.
func RegisterTicketListeners() {
	events.Listen(func(ctx context.Context, e TicketClosed) error {
		// Pages with lyn.LiveChannel("ticket:7", ...) update themselves.
		_, err := live.Publish(ctx, fmt.Sprintf("ticket:%d", e.TicketID), map[string]any{"status": "closed"})
		return err
	})
	events.Listen(func(ctx context.Context, e TicketClosed) error {
		// Hand-written JS on the support dashboard listens on this channel.
		broadcast.Publish("private-support", "ticket.closed", e)
		return nil
	})
}
```

The channels still need to be allowed: see [live.md](live.md#show-the-progress-of-a-background-job) and [broadcast.md](broadcast.md#alert-staff-when-an-order-arrives-private-channel).

### Keep one module's events separate

`events.NewBus()` creates an independent bus. Use it for a module that should not see (or be affected by) the app's listeners, or for tests that must not touch `events.Default`.

```go
package more

import (
	"context"
	"log"

	"github.com/lynjsx/lyn-go/src/events"
)

type InvoiceSent struct{ Number string }

// Billing has its own bus, so its listeners never mix with the app's.
var Billing = events.NewBus()

func RegisterBillingListeners() {
	events.ListenOn(Billing, func(ctx context.Context, e InvoiceSent) error {
		log.Printf("invoice %s sent", e.Number)
		return nil
	})
}

func SendInvoice(ctx context.Context, number string) error {
	return Billing.Dispatch(ctx, InvoiceSent{Number: number})
}
```

### Test that an action dispatches an event

`events.Fake()` switches the default bus to recording mode: `Dispatch` stores events instead of running listeners, and `events.DispatchedOf[T]` returns the stored events of type `T`. Put this in `checkout_test.go` next to `main.go` and run `lyn test ./...`:

```go
package main

import (
	"context"
	"testing"

	"github.com/lynjsx/lyn-go/src/events"

	"app/shop"
	"app/ui/pages"
)

func TestPayOrderDispatchesOrderPaid(t *testing.T) {
	bus := events.Fake()            // record events instead of running listeners
	t.Cleanup(events.Default.Reset) // turn fake mode off (this also removes all listeners)

	if _, err := pages.PayOrder(context.Background(), 1001); err != nil {
		t.Fatal(err)
	}

	paid := events.DispatchedOf[shop.OrderPaid](bus)
	if len(paid) != 1 || paid[0].OrderID != 1001 {
		t.Fatalf("expected one OrderPaid for order 1001, got %+v", paid)
	}
}
```

### Test the whole request with `lyntest`

[`lyntest.FakeAll`](lyntest.md) fakes events together with mail, queue, cache, storage and workflows, and cleans up after the test.

```go
func TestCheckoutRPC(t *testing.T) {
	fakes := lyntest.FakeAll(t) // fakes events, mail, queue, cache, storage, workflow
	c := lyntest.New(t, lyn.FromConfig("lyn.json"))

	c.RPC("app/ui/pages.PayOrder", []any{1001}).AssertRPCOk().AssertRPCResult("Paid!")

	if got := events.DispatchedOf[shop.OrderPaid](fakes.Events); len(got) != 1 {
		t.Fatalf("expected 1 OrderPaid, got %d", len(got))
	}
}
```

(Same file as above, plus the imports `github.com/lynjsx/lyn-go/lyn` and `github.com/lynjsx/lyn-go/src/lyntest`.)

## Common mistakes

**`Dispatch` returns nil but no listener runs.**
Cause: the listener's type and the dispatched value's type differ. Listeners are matched by exact type: a listener for `OrderPaid` doesn't run for `&OrderPaid{}` (a pointer), and a listener for an interface type never runs.
Fix: dispatch the same type you listen for, for example always the struct value `OrderPaid{...}`.

**Every listener runs twice (or more).**
Cause: `events.Listen` was called inside a request handler or a page, so each request added another copy.
Fix: register listeners once at startup, as `RegisterListeners()` in `main()` does.

**Async listeners fail with `context canceled`.**
Cause: they received the request's `ctx`, which is cancelled when the response has been sent.
Fix: pass `context.WithoutCancel(ctx)` to `DispatchAsync` (it keeps the values, such as trace IDs, but not the cancellation).

**A later listener didn't run after an earlier one returned an error.**
Cause: `Dispatch` stops at the first error.
Fix: return `nil` from listeners whose failure shouldn't block the rest (log the error instead), or use `DispatchAsync` for independent side effects.

**Async errors disappear.**
Cause: `DispatchAsync` can't return errors to the caller; by default they are only written to the log.
Fix: set `events.Default.OnAsyncError(...)` to report them, for example to your error tracker.

**Listeners stop working in tests after another test used `events.Fake()` or `lyntest.FakeAll`.**
Cause: `Reset()` (which their cleanup calls) turns fake mode off *and* removes every listener.
Fix: register listeners in a function such as `shop.RegisterListeners()` and call it again in tests that need real listeners.

## FAQ

**Are listeners called in order?**
With `Dispatch`, yes: in the order they were registered, in the caller's goroutine. With `DispatchAsync`, each runs in its own goroutine, in no particular order.

**Can a listener dispatch another event?**
Yes. `Dispatch` doesn't hold a lock while listeners run.

**Is it safe to dispatch from many goroutines?**
Yes. The bus is guarded by a mutex. Register listeners before you dispatch, though, so every event sees the full set.

**Do events reach other servers or the browser?**
No. They stay in the process. Publish to [src/live](live.md) or [src/broadcast](broadcast.md) from a listener to reach browsers, and use a [queue](queue.md) or [workflow](workflow.md) for work across servers or restarts.

## Reference

Type-safe generic in-process domain event bus supporting sync dispatch, async goroutine dispatch, and test fakes.

### API

```go
var Default = NewBus()

func Listen[E any](fn func(ctx context.Context, event E) error)
func ListenOn[E any](b *Bus, fn func(ctx context.Context, event E) error)
func Dispatch(ctx context.Context, event any) error
func DispatchedOf[E any](b *Bus) []E
func Fake() *Bus

func NewBus() *Bus
func (b *Bus) Dispatch(ctx context.Context, event any) error
func (b *Bus) DispatchAsync(ctx context.Context, event any)
func (b *Bus) OnAsyncError(fn func(ctx context.Context, event any, err error))
func (b *Bus) EnableFake()
func (b *Bus) Reset()
```

- **Matching:** listeners are stored by the exact dynamic type of the event (`reflect.TypeOf`). Pointer and value types are different; interface type parameters never match.
- **`Dispatch`** runs the listeners registered for the event's type, synchronously and in registration order, and returns the first error (the remaining listeners don't run). With no listeners it returns `nil`.
- **`DispatchAsync`** runs each listener in its own goroutine and returns at once.
- **Panics:** a panic in a listener run by `Dispatch` is not recovered; it reaches the caller like any panic (for an RPC, Lyn turns it into a 500 response). Panics in async listeners are recovered (see below).
- **`Fake()`** enables fake mode on `Default` and returns it. In fake mode, `Dispatch` and `DispatchAsync` record the event and run no listeners. `EnableFake()` does the same on any bus and clears earlier recordings. `DispatchedOf[E](b)` returns the recorded events of type `E`, in order.
- **`Reset()`** turns fake mode off, clears recordings and removes all listeners.
- **`OnAsyncError(nil)`** restores the default (logging).

`DispatchAsync` runs each listener in its own goroutine. A listener panic is recovered
(it never crashes the process); panics and returned errors go to the `OnAsyncError`
handler, or are logged with `log.Printf` when none is set.

### Example

```go
type OrderPaid struct { OrderID int }

events.Listen(func(ctx context.Context, e OrderPaid) error {
    log.Printf("paid order %d", e.OrderID)
    return nil
})
_ = events.Dispatch(ctx, OrderPaid{OrderID: 7})
```
