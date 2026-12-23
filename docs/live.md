# `src/live`

```go
import "github.com/lynjsx/lyn-go/src/live"
```

`src/live` keeps a page up to date while it is open. When something changes on the server — a row is inserted, a background job makes progress, another user votes — the pages that show it update by themselves, without a reload. In a `.lyng` component you write `lyn.Live(...)` or `lyn.LiveChannel(...)` instead of `lyn.State(...)`, and the value becomes [reactive state](glossary.md#reactive-state) that the server can change.

It works with **channels**: named topics such as `"orders"` or `"job:42"`. The server *publishes* events to a channel, and every page *subscribed* to that channel receives them ([pub/sub](glossary.md#pubsub)). Use it for dashboards, progress bars, notifications, shared counters and lists that several people edit. You don't need it for changes the user makes on their own page (plain `lyn.State` does that), and for chat-like features where you write the browser JavaScript yourself, [broadcast.md](broadcast.md) may fit better.

**Contents:** [How it works](#how-it-works) · [Quick start](#quick-start) · [Use cases](#use-cases) · [Common mistakes](#common-mistakes) · [FAQ](#faq) · [Reference](#reference)

## How it works

1. **You allow each channel.** `live.Channel("orders", guard)` registers a channel and a guard function that decides who may listen. A channel you didn't register is refused (deny by default).
2. **The page subscribes.** `lyn.Live(...)` or `lyn.LiveChannel(...)` renders the first value on the server, like `lyn.State`, and records which channels the value depends on.
3. **The browser checks for news.** A small script (`live.js`, sent only to pages that use live values) asks `GET /_lyn/live` for new events: every 1.5 s while events arrive, slowing down to every 10 s when nothing happens, and pausing while the tab is hidden. All live values on a page share one request. This is called polling; it works behind any proxy.
4. **The server publishes.** `live.Publish(ctx, channel, payload)` adds an event, and writes to a watched database table publish one automatically.
5. **The value updates** in one of two ways:

| You wrote | When an event arrives on the channel |
|---|---|
| `lyn.LiveChannel("votes", start)` — the second argument is a value or variable | the value becomes the event's payload |
| `lyn.LiveChannel("scores", TopScores(ctx))` — the second argument calls a function from a `.lyng` file | the browser calls that function again (as a [server function](glossary.md#server-function-rpc)) and shows the result |
| `lyn.Live(ListOrders(ctx))` | the channels are found for you (the database tables the function read), and the browser calls the function again |

## Quick start

A vote counter that updates in every open tab. Two files in your app (for example one made with `lyn new my-app`).

`ui/pages/poll.lyng`:

```go
package pages

import (
	"context"
	"sync/atomic"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/live"
)

var votes atomic.Int64

// Vote runs on the server (the button calls it through /_lyn/rpc).
// It saves the vote, then tells every open page the new total.
func Vote(ctx context.Context) int64 {
	n := votes.Add(1)
	_, _ = live.Publish(ctx, "votes", n)
	return n
}

func Poll() lyn.Node {
	start := votes.Load()
	// Starts with the current total, then takes every value published on "votes".
	total := lyn.LiveChannel("votes", start)

	return (
		<main>
			<h1>{total} votes</h1>
			<button onClick={() => total = Vote()}>Vote</button>
		</main>
	)
}
```

`main.go`:

```go
package main

import (
	"net/http"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/live"
)

func main() {
	app := lyn.FromConfig("lyn.json")
	app.Live = live.Default // serves GET /_lyn/live

	// Every channel must be allowed explicitly (deny by default).
	// Anyone may watch the vote count. The `false` turns off database
	// auto-watching, because "votes" is not a database table.
	live.Channel("votes", func(r *http.Request, _ map[string]string) bool { return true }, false)

	app.MustRun()
}
```

Run it and open `http://127.0.0.1:8080/poll` in two browser tabs:

```bash
lyn serve
```

Click **Vote** in one tab. That tab updates at once (the button sets `total` from `Vote()`'s answer); the other tab updates on its next check, within a few seconds.

## Use cases

The snippets show the `.lyng` page and the lines to add to `main.go` (before `app.MustRun()`, after `app.Live = live.Default`). Imports of your own packages start with the module name from your `go.mod` (`app` here).

### Show the progress of a background job

Use this for exports, imports, report generation: anything that takes longer than a request should. A goroutine (or a [queue job](queue.md)) publishes progress to a channel that only the job's page listens to.

`ui/pages/reports.lyng`:

```go
package pages

import (
	"context"
	"crypto/rand"
	"fmt"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/live"
)

// ReportStatus is what the background job publishes. The json tags are the
// field names the browser sees.
type ReportStatus struct {
	Percent int    `json:"percent"`
	Message string `json:"message"`
	Done    bool   `json:"done"`
}

// StartReport starts the slow work in a goroutine and returns at once.
func StartReport(ctx context.Context) string {
	id := rand.Text() // random, so other users can't guess the channel name
	go buildReport(id)
	return id
}

func buildReport(id string) {
	// Don't use the request's ctx here: it ends when StartReport returns.
	ctx := context.Background()
	for step := 1; step <= 5; step++ {
		time.Sleep(time.Second) // pretend to work
		_, _ = live.Publish(ctx, "report:"+id, ReportStatus{
			Percent: step * 20,
			Message: fmt.Sprintf("Step %d of 5", step),
			Done:    step == 5,
		})
	}
}

// Reports is the page at /reports with the start button.
func Reports() lyn.Node {
	return (
		<main>
			<button onClick={() => {
				id := StartReport()
				lyn.Navigate("/reports/" + id)
			}}>Build report</button>
		</main>
	)
}

// Report shows the progress of one job.
//
//lyn:route /reports/{id}
func Report(id string) lyn.Node {
	status := lyn.LiveChannel("report:"+id, ReportStatus{Message: "Waiting to start..."})

	return (
		<main>
			<progress max="100" value={status.Percent}></progress>
			<p>{status.Message}</p>
			{status.Done ? <a href={"/download/" + id}>Download report</a> : nil}
		</main>
	)
}
```

In `main.go`:

```go
// {id} matches one channel-name segment. `false`: "report" is not a table.
live.Channel("report:{id}", func(r *http.Request, params map[string]string) bool {
	// The id is random and only shown to the user who started the job.
	// In a real app, also check that params["id"] belongs to the signed-in user.
	return params["id"] != ""
}, false)
```

The payload is a struct, so the page reads `status.Percent` as in Go; in the browser it arrives as JSON (`{"percent":40,...}`) and replaces the whole value.

### Keep a list in sync with a database table

Use `lyn.Live` for lists that other people change: orders, tickets, comments. You don't publish anything yourself: writes to the table do it.

`ui/pages/orders.lyng`:

```go
package pages

import (
	"context"
	"log"
	"net/http"
	"strings"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/db"
)

type Order struct {
	ID       int    `json:"id"`
	Customer string `json:"customer"`
	Status   string `json:"status"`
}

// ListOrders must read through src/db with the ctx it receives: that is how
// lyn.Live learns that this component depends on the "orders" table.
func ListOrders(ctx context.Context) []Order {
	var out []Order
	rows, err := db.Default().Table("orders").OrderBy("id", "desc").Limit(50).Get(ctx)
	if err != nil {
		log.Printf("list orders: %v", err)
		return out
	}
	for _, r := range rows {
		out = append(out, Order{
			ID:       lyn.Int(r["id"]),
			Customer: lyn.Str(r["customer"]),
			Status:   lyn.Str(r["status"]),
		})
	}
	return out
}

// AddOrder inserts a row. Because "orders" is watched, the insert publishes
// an event on the "orders" channel, and every open Orders page reloads its list.
func AddOrder(ctx context.Context, customer string) (bool, error) {
	customer = strings.TrimSpace(customer)
	if customer == "" {
		return false, lyn.NewRpcError("Enter a customer name", http.StatusUnprocessableEntity)
	}
	_, err := db.Default().Table("orders").Insert(ctx, map[string]any{
		"customer": customer,
		"status":   "new",
	})
	return err == nil, err
}

func Orders() lyn.Node {
	orders := lyn.Live(ListOrders(lyn.PageContext()))
	name := lyn.State("")
	errMsg := lyn.State("")

	return (
		<main>
			<h1>Orders ({len(orders)})</h1>
			<input value={name} onInput={(e) => name = e.target.value} placeholder="Customer" />
			<button onClick={() => {
				_, err := AddOrder(name)
				if err != nil {
					errMsg = err.Error()
					return
				}
				errMsg = ""
				name = ""
				// No need to update `orders` here: the insert triggers a refresh.
			}}>Add order</button>
			{errMsg != "" ? <p class="error">{errMsg}</p> : nil}
			<ul>
				{lyn.Map(orders, func(o Order) lyn.Node {
					return <li key={o.ID}>#{o.ID} {o.Customer} – {o.Status}</li>
				})}
			</ul>
		</main>
	)
}
```

`main.go` (complete, with a SQLite database; see [db.md](db.md) for other databases):

```go
package main

import (
	"context"
	"log"
	"net/http"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/db"
	"github.com/lynjsx/lyn-go/src/live"
	_ "modernc.org/sqlite" // any database/sql driver works; this one is pure Go
)

func main() {
	conn, err := db.Connect("sqlite", "file:app.db")
	if err != nil {
		log.Fatal(err)
	}
	err = conn.CreateTable(context.Background(), "orders", func(t *db.TableBlueprint) {
		t.ID()
		t.String("customer")
		t.String("status")
	})
	if err != nil {
		log.Fatal(err)
	}

	app := lyn.FromConfig("lyn.json")
	app.Live = live.Default

	// "orders" looks like a table name, so this also calls live.Watch("orders"):
	// every Insert/Update/Upsert/Delete on the table publishes to the "orders" channel.
	live.Channel("orders", func(r *http.Request, _ map[string]string) bool {
		return true // public demo; check the signed-in user in a real app
	})

	app.MustRun()
}
```

Lyn-Go itself has no dependencies, so add a driver to your module: `go get modernc.org/sqlite`.

### Refresh one record when its row changes

Use a row channel (`"orders:{id}"`) on detail pages, so a page only refreshes when *its* row changes, not on every write to the table.

`ui/pages/order.lyng` (uses `Order` from the previous example):

```go
package pages

import (
	"context"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/db"
)

// GetOrder reads one row with WhereEq("id", ...). Because the "orders:{id}"
// channel is registered, lyn.Live subscribes to "orders:<id>" instead of the
// whole table, so this page only refreshes when this order changes.
func GetOrder(ctx context.Context, id int) Order {
	// The browser can call GetOrder with any id: in a real app, check here
	// that the signed-in user may see this order.
	row, err := db.Default().Table("orders").WhereEq("id", id).First(ctx)
	if err != nil || row == nil {
		return Order{}
	}
	return Order{ID: lyn.Int(row["id"]), Customer: lyn.Str(row["customer"]), Status: lyn.Str(row["status"])}
}

// ShipOrder updates the row. The update publishes to "orders" and "orders:<id>".
func ShipOrder(ctx context.Context, id int) (bool, error) {
	_, err := db.Default().Table("orders").WhereEq("id", id).Update(ctx, map[string]any{"status": "shipped"})
	return err == nil, err
}

//lyn:route /orders/{id}
func OrderDetail(id int) lyn.Node {
	order := lyn.Live(GetOrder(lyn.PageContext(), id))

	return (
		<main>
			<h1>Order #{order.ID}</h1>
			<p>{order.Customer}: <b>{order.Status}</b></p>
			<button disabled={order.Status == "shipped"} onClick={() => {
				_, _ = ShipOrder(order.ID)
			}}>Mark as shipped</button>
		</main>
	)
}
```

In `main.go`:

```go
// Registering a row pattern makes reads like WhereEq("id", 7) subscribe to
// "orders:7", and writes to row 7 publish there too.
live.Channel("orders:{id}", func(r *http.Request, params map[string]string) bool {
	return true // check that the user may see order params["id"]
})
```

### Re-run a server function whenever something changes

Use this when the new value is easier to recompute than to send: leaderboards, totals, "top 10" lists. Publish an event with no payload, as a signal, and let each browser call the function again.

`ui/pages/scores.lyng`:

```go
package pages

import (
	"context"
	"slices"
	"sync"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/live"
)

type Score struct {
	Player string `json:"player"`
	Points int    `json:"points"`
}

var (
	scoresMu sync.Mutex
	scores   = map[string]int{}
)

// TopScores builds the scoreboard. lyn.LiveChannel below calls it again in
// every open browser (through /_lyn/rpc) each time "scores" gets an event.
func TopScores(ctx context.Context) []Score {
	scoresMu.Lock()
	defer scoresMu.Unlock()
	var out []Score
	for p, n := range scores {
		out = append(out, Score{Player: p, Points: n})
	}
	slices.SortFunc(out, func(a, b Score) int { return b.Points - a.Points })
	return out
}

// AddPoint changes the data, then publishes an empty event: it only says
// "something changed", and each browser re-runs TopScores.
func AddPoint(ctx context.Context, player string) bool {
	scoresMu.Lock()
	scores[player]++
	scoresMu.Unlock()
	_, _ = live.Publish(ctx, "scores", nil)
	return true
}

func Scoreboard() lyn.Node {
	board := lyn.LiveChannel("scores", TopScores(lyn.PageContext()))

	return (
		<main>
			<button onClick={() => { _ = AddPoint("red") }}>+1 Red</button>
			<button onClick={() => { _ = AddPoint("blue") }}>+1 Blue</button>
			<ol>
				{lyn.Map(board, func(s Score) lyn.Node {
					return <li key={s.Player}>{s.Player}: {s.Points}</li>
				})}
			</ol>
		</main>
	)
}
```

In `main.go`:

```go
live.Channel("scores", func(r *http.Request, _ map[string]string) bool { return true }, false)
```

Each open page makes one request per change, spread over 0–150 ms. For thousands of viewers, publish the new value as the payload instead.

### Send updates to one signed-in user only

Use a per-user channel for notification badges and inbox counters. The guard makes sure a user can only listen to their own channel. (Sign-in itself is covered in [auth.md](auth.md).)

`ui/pages/inbox.lyng`:

```go
package pages

import (
	"context"
	"sync"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
	"github.com/lynjsx/lyn-go/src/live"
)

var (
	unreadMu sync.Mutex
	unread   = map[string]int{} // user ID -> unread messages
)

func unreadFor(userID string) int {
	unreadMu.Lock()
	defer unreadMu.Unlock()
	return unread[userID]
}

// SendMessage could be called from anywhere: an RPC, a queue job, a webhook.
// It only publishes to the recipient's own channel.
func SendMessage(ctx context.Context, toUserID string) {
	unreadMu.Lock()
	unread[toUserID]++
	n := unread[toUserID]
	unreadMu.Unlock()
	_, _ = live.Publish(ctx, "user:"+toUserID, n)
}

func Inbox() lyn.Node {
	userID := ""
	if u := auth.Default.User(lyn.PageRequest()); u != nil {
		userID = u.ID
	}
	// A plain value (not a function call), so each event's payload becomes the new value.
	start := unreadFor(userID)
	count := lyn.LiveChannel("user:"+userID, start)

	// Early returns must come after every lyn.State / lyn.Live / lyn.LiveChannel line (a compile error otherwise).
	if userID == "" {
		lyn.PageRedirect("/login")
		return nil
	}

	return <p>You have {count} unread messages</p>
}
```

In `main.go` (import `github.com/lynjsx/lyn-go/src/auth`):

```go
// Only the user themself may listen on "user:<their id>".
// `false`: without it, "user:{id}" would also auto-watch a "user" table.
live.Channel("user:{id}", func(r *http.Request, params map[string]string) bool {
	u := auth.Default.User(r)
	return u != nil && u.ID == params["id"]
}, false)
```

`unreadFor(userID)` is stored in `start` first on purpose. Written directly as `lyn.LiveChannel("user:"+userID, unreadFor(userID))`, it would turn `unreadFor` into a server function that any browser could call with any user ID.

### Send table changes only to the team that owns the row

Use a `TableMapper` when one table holds data for many customers (tenants), and each change should only reach that customer's pages.

In `main.go` (imports `fmt`, `net/http`, `src/auth`, `src/db`, `src/live`):

```go
live.Channel("shop:{shop}:orders", func(r *http.Request, params map[string]string) bool {
	u := auth.Default.User(r)
	return u != nil && userWorksAtShop(u.ID, params["shop"])
}, false)

// A mapper replaces the default "orders" / "orders:<id>" channels, so list
// every channel you want this write to reach.
live.Watch("orders", func(ev db.WriteEvent) []string {
	chs := []string{"orders"} // keep pages that use lyn.Live on the whole table working
	if shop, ok := ev.Values["shop_id"]; ok {
		chs = append(chs, fmt.Sprintf("shop:%v:orders", shop))
	}
	return chs
})
```

```go
// userWorksAtShop is your own check, e.g. a lookup in a shop_members table.
func userWorksAtShop(userID, shopID string) bool {
	// Replace with your own lookup, e.g. in a shop_members table.
	return false
}
```

A page then listens with `lyn.LiveChannel("shop:"+shopID+":orders", ...)`. `ev.Values` holds the columns of an insert or update; a delete has no values, so it only reaches `"orders"`.

### Run several app servers

The default transport keeps events in the memory of one process (the last 2000 events). With two or more app servers behind a load balancer, a write on server A must reach a browser polling server B. Pick a shared transport in `main.go`:

```go
// Option 1: the database you already have. Every app server reads and
// writes events in the _lyn_live_events table.
live.UseDatabase(db.Default())
live.SetRetention(30 * time.Minute) // delete events older than this (default 1h)
```

```go
// Option 2: Redis. Arguments: address, password, db number, key prefix,
// max events kept, key TTL.
live.UseRedis(config.Env("REDIS_ADDR", "127.0.0.1:6379"), config.Env("REDIS_PASSWORD"), 0, "myapp:live", 1000, time.Hour)
```

Mercure and external push hubs are under [Publishing manually & scaling transports](#publishing-manually--scaling-transports).

### Read the live feed from a script or another service

`/_lyn/live` is plain HTTP, so you can watch a channel with `curl` while you debug, or from another program. The guard runs as for a browser, so the channel must allow the request.

```bash
# One JSON answer with every event after id 0:
curl 'http://127.0.0.1:8080/_lyn/live?channels=votes&since=0'
# {"cursor":1797395467013,"events":[{"id":1797395467008,"channel":"votes","event":"change","payload":1,"createdAt":1797395467}, ...]}

# A stream that stays open and prints each event as it happens (SSE):
curl -N 'http://127.0.0.1:8080/_lyn/live?channels=votes&stream=1'
# id: 3
# data: {"id":3,"channel":"votes","event":"change","payload":3,"createdAt":1797395470}
```

### Test a live page

Use [`src/lyntest`](lyntest.md) to check that a page subscribes to the right channel, that an action publishes, and that the guard refuses strangers. This test is for the quick start; put it in `app_test.go` next to `main.go` and run `lyn test ./...`.

```go
package main

import (
	"net/http"
	"testing"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/live"
	"github.com/lynjsx/lyn-go/src/lyntest"
)

func TestVotesArePublished(t *testing.T) {
	live.Reset() // clean channels and events for this test
	t.Cleanup(live.Reset)
	live.Channel("votes", func(r *http.Request, _ map[string]string) bool { return true }, false)

	app := lyn.FromConfig("lyn.json")
	app.Live = live.Default
	c := lyntest.New(t, app)

	// The page subscribes its `total` state to the "votes" channel.
	c.Get("/poll").AssertOK().AssertSee(`"channels":["votes"]`)

	// Voting publishes the new total...
	c.RPC("app/ui/pages.Vote", []any{}).AssertRPCOk().AssertRPCResult(1)

	// ...which a browser would receive on its next poll.
	c.Live([]string{"votes"}, 0, false).AssertOK().AssertSee(`"payload":1`)

	// Channels nobody registered are refused.
	c.Live([]string{"admin"}, 0, false).AssertForbidden()
}
```

## Common mistakes

**The value never changes, and the browser's network tab shows `/_lyn/live` returning 404.**
Cause: `app.Live` is not set, so nothing answers `/_lyn/live`.
Fix: add `app.Live = live.Default` in `main.go`.

**`/_lyn/live` returns 403 `Forbidden channel: ...`.**
Cause: the channel was never registered with `live.Channel`, or its guard returned false (for example, the user isn't signed in).
Fix: register the channel (with a `{param}` pattern for names like `"job:42"`), and check the guard's logic.

**`lyn.Live(ListOrders(...))` shows the first list but never updates.**
Cause: one of these: the table isn't watched (no `live.Channel("orders", ...)` or `live.Watch("orders")`); the function doesn't read through `src/db` (raw `database/sql` queries and `QueryRows` aren't tracked); or it reads with a context other than the `ctx` it was given (for example `context.Background()`).
Fix: register the table, query with the query builder (`db.Default().Table(...)...Get(ctx)`), and pass `lyn.PageContext()` down as `ctx`.

**After a database write, the value turns into `{"table":"orders","action":"insert","id":1}`.**
Cause: a table write publishes only that small notice, not the row. The component used a plain value (`lyn.LiveChannel("orders", start)`) or a function from a plain `.go` file, so the browser shows the notice itself.
Fix: use `lyn.Live(...)` or `lyn.LiveChannel(..., F(...))` with a function `F` defined in a `.lyng` file (any package), so the browser calls it again. Functions in plain `.go` files are not turned into server functions here.

**A guard lets the wrong user see data.**
Cause: in re-run mode the browser calls your function (for example `GetOrder(id)`) as a public server function, with whatever arguments it sends.
Fix: inside that function, check the signed-in user from `ctx`, as you would in any RPC. Don't trust an ID argument.

**Writes to a table I never meant to watch publish events (`"user"`, `"report"`).**
Cause: `live.Channel` auto-watches table-shaped patterns: `"name"` and `"name:{param}"` watch table `name` (except `"job:{id}"`).
Fix: pass `false` as the third argument for channels that aren't tables.

**`lyn build` fails with `undefined: count`.**
Cause: an early `return` comes before the `lyn.LiveChannel` line.
Fix: declare all live values first, then return early (see the Inbox example).

**Updates stop when I run two app servers.**
Cause: the default transport is in memory, so each server only sees its own events.
Fix: use `live.UseDatabase` or `live.UseRedis` ([see above](#run-several-app-servers)).

**`live.Publish` returns `live: channel must be 1..191 non-empty characters`.**
Cause: an empty channel name, a name over 191 bytes, or a control character in it.
Fix: build channel names from short IDs, such as `"report:" + id`.

## FAQ

**Does it use WebSockets or SSE?**
The browser polls `/_lyn/live` with normal HTTP requests and uses `ETag` / `304 Not Modified` so idle checks are cheap. It switches to an [SSE](glossary.md#sse) stream only when you configure a push hub ([Mercure or an external hub](#publishing-manually--scaling-transports)). `/_lyn/live?stream=1` also serves SSE for your own clients.

**How fast do updates arrive?**
Within about 1.5 s while events keep coming. After a quiet period the browser checks every 3, 5, then 10 s, so the first event after a pause can take up to about 10 s. A push hub delivers at once.

**What happens when the user switches tabs or goes offline?**
Polling pauses while the tab is hidden and resumes (with an immediate check) when it comes back. Tabs of the same site share events through `BroadcastChannel`, so ten open tabs don't make ten times the requests. Missed events are fetched from the last cursor, as long as the transport still keeps them.

**Can I send the browser a message without changing a value?**
Not with `src/live`: every event updates a live value. For "fire and forget" messages handled by your own JavaScript, use [broadcast.md](broadcast.md).

**How big can a payload be?**
Payloads are stored and sent as JSON, so keep them small (IDs, counts, a status). Send a signal (`nil` payload) and let the browser re-run a function when the data is large.

## Reference

Realtime reactive subscriptions for `.lyng` components (`lyn.Live(...)` and `lyn.LiveChannel(...)`) backed by deny-by-default channel authorization, opt-in SQL read/write tracking, multiplexed cursor polling with ETag `304 Not Modified`, native SSE (`?stream=1`), and pluggable Memory, SQL Database, pure-Go RESP2 Redis, Mercure Hub, and external Push Hub transports.

### Component Hooks (`lyn`)

```go
// 1-arg: auto-tracks watched DB tables read while computing initial (and re-runs the RPC on change)
items := lyn.Live(ListOrders(lyn.PageContext()))

// 2-arg: subscribes to an explicit channel and updates directly from published payloads (or RPC)
status := lyn.LiveChannel("job:" + jobID, initialStatus)
```

- Both must be declared at the top level of the component, like `lyn.State`, and before any early `return`.
- **`lyn.Live(F(args...))`**: `F` must be a function defined in a `.lyng` file that returns one value. Lyn runs it inside a read tracker; the watched tables it reads (or `table:<id>` row channels, when such a pattern is registered and the query has `WhereEq("id", ...)`) become the channels. On an event, the browser calls `F` again with the same arguments (a `context.Context` parameter is filled in by the server). If `F` reads no watched table, the value is never updated.
- **`lyn.LiveChannel(channel, initial)`**: the channel expression is evaluated on the server. If `initial` is a call to a `.lyng` function, the browser calls it again on each event (as above); otherwise the latest event's non-null payload replaces the value.
- Both register their function as a server function at `POST /_lyn/rpc`, callable by any client with any arguments.

> **Note:** On pages without `lyn.Live` / `lyn.LiveChannel`, zero bytes of `live.js` are shipped. On live pages, `live.js` multiplexes all subscribed channels on the page into a single `/_lyn/live` connection with adaptive backoff (`1.5s -> 3s -> 5s -> 10s`), ±15% jitter, `ETag`/`304`, `visibilitychange` pause/resume, `BroadcastChannel` cross-tab sharing, and automatic SSE upgrade when a hub connection is returned. Without a hub, the browser polls; it doesn't open `?stream=1` itself.

The browser runtime also exposes `window.__lyn.live.refresh()` (check now), `.resync()` (re-run every function-backed live value) and `.setIntervalMs(ms)` (fixed polling interval, minimum 200 ms) for hand-written scripts.

### App Wiring

Mount `live.Default` onto `app.Live` and wire `lyn.LiveTracker` so 1-arg `lyn.Live(...)` automatically records watched DB table reads during SSR:

```go
app.Live = live.Default
// Importing src/live installs this hook automatically; shown here for custom trackers.
lyn.LiveTracker = func(ctx context.Context, fn func(ctx context.Context)) lyn.LiveTrackResult {
    chs, cur := live.Default.TrackReadsContext(ctx, fn)
    return lyn.LiveTrackResult{Channels: chs, Cursor: cur}
}
```

Inside the tracked call, every `lyn.PageContext()` in the `lyn.Live(...)` argument is the derived
context that carries the read tracker, so pass it down to your queries:

```go
orders := lyn.Live(ListOrders(lyn.PageContext())) // reads are attributed to this component
```

### Key Types & Globals

```go
const (
    DefaultPath = "/_lyn/live"
    EventsTable = "_lyn_live_events"
)

var Default = NewManager()

type ChannelGuard func(r *http.Request, params map[string]string) bool
type TableMapper func(ev db.WriteEvent) []string

type Event struct {
    ID        int64  `json:"id"`
    Channel   string `json:"channel"`
    Event     string `json:"event"`
    Payload   any    `json:"payload,omitempty"`
    CreatedAt int64  `json:"createdAt"`
}

type HubConnection struct {
    Hub    string `json:"hub,omitempty"`
    Token  string `json:"token,omitempty"`
    HubURL string `json:"hubUrl,omitempty"`
}

type Transport interface {
    Publish(ctx context.Context, channel, event string, payload any) (int64, error)
    EventsSince(ctx context.Context, channels []string, since int64) ([]Event, int64, error)
    Prune(ctx context.Context, retention time.Duration) (int64, error)
    HubConnectionFor(channels []string, ttl time.Duration) *HubConnection
}
```

### API

Every top-level function delegates to `live.Default` (or call the same methods on an isolated `live.NewManager()`).

```go
// Authorization & DB table watching (deny-by-default)
func NewManager() *Manager
func Channel(pattern string, guard ChannelGuard, autoWatch ...bool)
func Authorize(r *http.Request, channel string) bool
func Watch(table string, mapper ...TableMapper)
func TrackReads(ctx context.Context, fn func()) ([]string, int64)

// Publishing & lifecycle
func Publish(ctx context.Context, channel string, payload any, event ...string) (int64, error)
func SetRetention(d time.Duration)
func Prune(ctx context.Context, retention time.Duration) (int64, error)
func ServeHTTP(w http.ResponseWriter, r *http.Request)
func Stats() map[string]any
func Reset()

// Transports & Push Hubs
func UseTransport(t Transport)
func UseMemory()
func UseDatabase(conn *db.Connection)
func UseHub(hubURL, secret string) error
func UseRedis(addr, password string, dbNum int, prefix string, maxEvents int, ttl time.Duration) *RedisTransport
func UseMercure(hubURL, pubKey, subKey, topicPrefix string, private bool) *MercureTransport

// Transport constructors & helpers
func NewMemoryTransport(maxEvents ...int) *MemoryTransport
func NewDatabaseTransport(conn *db.Connection) *DatabaseTransport
func NewRedisTransport(addr, password string, dbNum int, prefix string, maxEvents int, ttl time.Duration) *RedisTransport
func (r *RedisTransport) WithHub(hubURL, secret string) *RedisTransport
func (r *RedisTransport) Close() error
func NewMercureTransport(hubURL, pubKey, subKey, topicPrefix string, private bool) *MercureTransport
func (m *MercureTransport) TopicFor(channel string) string

// Read tracking, origin & connection limits (Manager methods)
func (m *Manager) TrackReadsContext(ctx context.Context, fn func(ctx context.Context)) ([]string, int64)
func (m *Manager) LatestCursor(ctx context.Context) int64
func (m *Manager) Overview(ctx context.Context, events int, others map[string]int) (Overview, error)
func (m *Manager) HasChannel(name string) bool              // a registered channel or pattern matches name
func CheckChannel(name string) error                         // the rule Publish has for names
func (m *Manager) HubConnectionFor(channels []string, ttl time.Duration) *HubConnection
func (m *Manager) SetAllowedOrigins(origins ...string)      // extra browser origins; "*" disables the check
func (m *Manager) SetConnectionLimits(total, perIP int)     // SSE caps (0 = default 10000 / 100, <0 = unlimited)

// Token & JWT helpers
func SignToken(channels []string, ttl time.Duration) (string, error)
func VerifyToken(token string) ([]string, error)
func SignJWT(claims map[string]any, secret string) (string, error)
func VerifyJWT(token, secret string) (map[string]any, error)
```

Details:

- **`Channel(pattern, guard, autoWatch...)`**: `{name}` placeholders match one segment without `/` or `:`; the guard receives them in `params`. Registering the same pattern again replaces its guard. The first matching pattern wins.
- **`Publish(ctx, channel, payload, event...)`**: the event name defaults to `"change"`. It returns the new event's number (its `id`, the cursor). With `UseDatabase`, an event published in a transaction of that database belongs to it: it is stored after the `COMMIT`, dropped by a rollback, and `Publish` returns 0. Channel names must be 1–191 bytes without control characters. Publishing also prunes events older than the retention, at most once a minute.
- **`Watch(table, mapper...)`**: without a mapper, a write publishes `{"table":..., "action":"insert"|"update"|"upsert"|"delete", "id":...}` to `"<table>"`, and to `"<table>:<id>"` when a matching row pattern is registered. With a mapper, only the channels it returns get the event.
- **`NewMemoryTransport()`** keeps the last 2000 events in memory (one process only). Every built-in transport returns at most 200 events per poll; the browser fetches the rest on its next poll.
- **`SetRetention(d)`**: default 1 hour; 0 turns automatic pruning off.
- **`Stats()`** returns `transport`, `channels`, `watchedTables`, `subscribers`, `published`, `cursor`, `hubUrl` and `retentionSeconds` (`retentionSeconds` and the others as numbers or text, for your own monitoring).
- **`Overview(ctx, events, others)`** is what Lyn Studio's **Activity → Live Hub** shows: the channels, with the streams this process has open, and the newest events. `Send` there publishes a test event. A transport of your own shows its events when it has `RecentEvents` (the optional interface `EventLister`), which must only read.

### HTTP Protocol (`GET /_lyn/live`)

- **Origin check first**: a browser `Origin` header must be same-origin (or listed via `SetAllowedOrigins`) before any channel guard runs, otherwise `403`. Requests without `Origin` (same-origin GETs, servers) pass.
- **Deny-by-default authorization**: Every channel requested via `?channels=orders,job:42` (max 32 channels) must match a registered `live.Channel(pattern, guard)` pattern and pass its `guard(r, params)` check; otherwise `/_lyn/live` returns `403 Forbidden`. No channels gives `400`; methods other than `GET` give `405`.
- **Open streams are checked again**: an SSE stream runs its channel guards again every minute and closes when one refuses. Change this with `live.Default.SetReauthorizeEvery(d)` (negative: only when subscribing).
- **Errors**: if the transport (Redis, the database, ...) fails, clients get "Live updates are unavailable" and the cause goes to the server log.
- **JSON cursor polling + ETag `304`**:
  - `GET /_lyn/live?channels=orders&since=12` returns `200 OK` with `{"cursor": 14, "events": [...]}` and a weak `ETag` (`Cache-Control: no-store`).
  - Sending `If-None-Match: <etag>` when no new events exist (and no push hub upgrade is configured) returns `304 Not Modified` with an empty body.
- **Native SSE streaming (`?stream=1`)**:
  - `GET /_lyn/live?channels=orders&since=12&stream=1` (or `Accept: text/event-stream`) replays missed events since `since` / `Last-Event-ID`, then streams live `id:` / `data:` frames over SSE with 25-second `: keepalive` comments.
  - SSE streams are capped per client IP (IPv6: per /64) and in total (`429` / `503` with `Retry-After`). A client that stops reading is disconnected after 10 seconds.
  - If a slow stream's in-process buffer overflows, the stream refetches from the transport (slightly behind its cursor, de-duplicated by event id) instead of silently skipping events; if the transport is unavailable it emits `event: resync`.

### Writes inside transactions

The events are stored on the live events' own connection, also when the write went to another database.

**Numbers never start over.** An event's number is one more than the last, or the clock in milliseconds when that is more; so a page that stays open while the app restarts, Redis loses its data or the database is made anew hears of the next change. (PostgreSQL and MySQL count on from the clock's number of the moment in which Lyn made the table.) A page begins with the number from before its first live value was read. When events that a page missed are no longer in memory, it gets one event without a payload per channel and loads its values again; a stream that missed more than about 1,000 events gets those and then one such event per channel. The writes of one transaction are told row by row up to 1,000; for the rest each channel gets one event without a payload.

A write to a watched table inside `conn.Transaction` (or `TransactionWithOptions`, nested savepoints included) publishes after the outermost `COMMIT`, once per write; a rollback publishes nothing. Changing the transport (`UseTransport`, `UseDatabase`, ...) drops the cached cursor, which belonged to the old event store.

### Read tracking

`TrackReads` attributes DB reads only to the call that made them (exact context, or a context carrying the same `*http.Request`); there is no "last tracker" fallback. Prefer `TrackReadsContext`, whose `fn` receives a context carrying the tracker, so reads through derived contexts (transactions, timeouts) are attributed exactly.

Only query-builder reads are tracked (`Table(...).Get`, `First`, `Count`, and `Repo[T]` methods built on them). Raw SQL through `Exec`, `QueryRows` or `conn.DB` is not.

### Hub tokens

Hub subscription tokens carry `"typ":"lyn-live-hub"` and their HMAC is domain-separated (`lyn-live-hub.v1.` prefix), so auth bearer tokens or OAuth state signed with the same secret can never be replayed as hub tokens. External hubs must verify with `live.VerifyToken` from the same release.

### Redis

`RedisTransport.Publish` allocates the id and appends the event in a single atomic `EVAL` Lua script (INCR + ZADD + trim + EXPIRE + PUBLISH), so a poller can never observe id N+1 before id N. Redis scripting (Redis ≥ 2.6) is required.

### Channel Authorization & Auto-Watching

When `autoWatch` is omitted or `true`, calling `live.Channel("orders", guard)` or `live.Channel("orders:{id}", guard)` automatically calls `live.Watch("orders")` (except `"job:{id}"` patterns). `live.Watch` attaches `db.SetWriteHook` so `Insert`, `Update`, `Upsert`, and `Delete` on that table automatically publish change events to `"<table>"` (and `"<table>:<id>"` when a matching row channel is registered).

Pass a custom `TableMapper` to `live.Watch` for tenant-scoped channels:

```go
live.Channel("orders", func(r *http.Request, _ map[string]string) bool {
    return auth.Default.User(r) != nil
})

live.Channel("orders:{id}", func(r *http.Request, params map[string]string) bool {
    u := auth.Default.User(r)
    return u != nil && ownsOrder(u.ID, params["id"])
})

live.Channel("job:{id}", func(r *http.Request, _ map[string]string) bool {
    return auth.Default.User(r) != nil
})

// Optional custom write-to-channel mapping
live.Watch("orders", func(ev db.WriteEvent) []string {
    chs := []string{"orders"}
    if ev.ID != nil {
        chs = append(chs, fmt.Sprintf("orders:%v", ev.ID))
    }
    return chs
})
```

### Publishing Manually & Scaling Transports

```go
// Manual publish (e.g. from a background job progress callback)
_, err := live.Publish(ctx, "job:"+jobID, map[string]any{
    "percent": 75,
    "message": "Generating PDF",
}, "progress")

// 1. SQL Database transport (multi-process persistence via _lyn_live_events)
live.UseDatabase(db.Default())

// 2. External Push Hub (HMAC-signed subscription token + POST /publish)
_ = live.UseHub("https://hub.example.com", config.Env("LIVE_HUB_SECRET"))

// 3. Pure-Go RESP2 Redis transport (sorted-set ring buffer + Pub/Sub)
live.UseRedis("127.0.0.1:6379", "", 0, "lyn:live", 500, time.Hour).
    WithHub("https://hub.example.com", config.Env("LIVE_HUB_SECRET"))

// 4. Pure-Go Mercure Hub transport (HS256 JWTs + direct EventSource upgrade)
live.UseMercure(
    "https://mercure.example.com/.well-known/mercure",
    config.Env("MERCURE_PUBLISHER_KEY"),
    config.Env("MERCURE_SUBSCRIBER_KEY"),
    "https://myapp.example.com/live/",
    true, // private topics
)
```

With a push hub configured, the poll answer also carries `hub` + `token` (or `hubUrl` for Mercure), and the browser switches to an `EventSource` on the hub; if the hub fails, it falls back to polling. `UseHub` posts every published event to `<hub>/publish` with an `X-Lyn-Live-Secret` header (500 ms timeout).
