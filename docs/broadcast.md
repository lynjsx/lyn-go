# `src/broadcast`

```go
import "github.com/lynjsx/lyn-go/src/broadcast"
```

`src/broadcast` pushes messages from your Go code to browsers (or other programs) the moment they happen. Go code calls `broadcast.Publish("orders", "order.created", data)`, and every client connected to the `"orders"` channel receives it ([pub/sub](glossary.md#pubsub)). Clients connect with [Server-Sent Events (SSE)](glossary.md#sse) at `/_lyn/events` or with a [WebSocket](glossary.md#websocket) at `/_lyn/ws`, and handle messages in JavaScript you write.

Use it for instant notifications, activity feeds, tickers and other "fire and forget" messages, and for clients that are not Lyn pages (a mobile app, another service, a plain HTML widget). If you want a `.lyng` component's state to update, use [`lyn.LiveChannel` from src/live](live.md) instead: it needs no JavaScript and can replay missed events.

| | `src/broadcast` | [`src/live`](live.md) |
|---|---|---|
| Browser side | your own JavaScript (`EventSource` / `WebSocket`) | `lyn.Live` / `lyn.LiveChannel` in `.lyng`, no JavaScript |
| Delivery | instant, over an open connection | polling every 1.5–10 s (instant with a push hub) |
| Missed messages | lost (only connected clients get them) | replayed from the last cursor |
| Who may listen | anyone, except `private-*` / `presence-*` channels, which `Hub.Auth` checks | only registered channels whose guard passes |
| Several app servers | each server only reaches its own clients | shared transports (database, Redis, ...) |

**Contents:** [Quick start](#quick-start) · [Use cases](#use-cases) · [Common mistakes](#common-mistakes) · [FAQ](#faq) · [Reference](#reference)

## Quick start

Show the server's clock, updated every second. Three files in your app (for example one made with `lyn new my-app`).

`main.go`:

```go
package main

import (
	"time"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/broadcast"
)

func main() {
	app := lyn.FromConfig("lyn.json")
	app.Broadcast = broadcast.Default // serves /_lyn/events (SSE) and /_lyn/ws (WebSocket)

	// Push the server time to the public "clock" channel every second.
	go func() {
		for t := range time.Tick(time.Second) {
			broadcast.Publish("clock", "tick", map[string]string{"time": t.Format("15:04:05")})
		}
	}()

	app.MustRun()
}
```

`ui/pages/clock.lyng`:

```go
package pages

import "github.com/lynjsx/lyn-go/lyn"

func Clock() lyn.Node {
	// The script lives in public/js/clock.js. Loading it from <head> makes it run
	// on a full page load and after SPA navigation.
	lyn.PageHead(`<script src="/js/clock.js" defer></script>`)

	return <p>Server time: <span id="server-time">waiting...</span></p>
}
```

`public/js/clock.js`:

```js
// One connection to the "clock" channel. The browser reconnects by itself if it drops.
const clock = new EventSource("/_lyn/events?channel=clock");

clock.onmessage = (e) => {
  // Every message is JSON: {"channel": "clock", "event": "tick", "data": {...}}
  const msg = JSON.parse(e.data);
  const el = document.getElementById("server-time"); // look it up each time: the page may have changed
  if (el && msg.event === "tick") el.textContent = msg.data.time;
};
```

Run `lyn serve` and open `http://127.0.0.1:8080/clock`. You can also watch the raw stream:

```bash
curl -N 'http://127.0.0.1:8080/_lyn/events?channel=clock'
# : connected
#
# data: {"channel":"clock","event":"tick","data":{"time":"12:35:44"}}
```

## Use cases

### Alert staff when an order arrives (private channel)

Use a `private-` channel for anything that not everyone may see. The hub's `Auth` function decides who may connect.

`setup.go` (call `setupBroadcastAuth()` from `main()` before `app.MustRun()`):

```go
package main

import (
	"net/http"
	"strings"

	"github.com/lynjsx/lyn-go/src/auth"
	"github.com/lynjsx/lyn-go/src/broadcast"
)

func setupBroadcastAuth() {
	// The hub has one Auth function. It only runs for channels that start with
	// "private-" or "presence-"; every other channel is public.
	broadcast.Default.Auth = func(r *http.Request, channel string) bool {
		u := auth.Default.User(r)
		if u == nil {
			return false
		}
		switch {
		case channel == "private-staff":
			return u.Role == "staff"
		case strings.HasPrefix(channel, "private-user."):
			// "private-user.42" belongs to user 42 only.
			return channel == "private-user."+u.ID
		}
		return false // deny anything you didn't plan for
	}
}
```

`ui/pages/staff.lyng`:

```go
package pages

import (
	"context"
	"strings"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/broadcast"
)

type NewOrder struct {
	ID       int    `json:"id"`
	Customer string `json:"customer"`
}

var nextOrderID = 100

// PlaceOrder is called by the shop page. After saving, it alerts the staff.
func PlaceOrder(ctx context.Context, customer string) int {
	nextOrderID++ // a real app saves the order in the database here
	broadcast.Publish("private-staff", "order.created", NewOrder{
		ID:       nextOrderID,
		Customer: strings.TrimSpace(customer),
	})
	return nextOrderID
}

// Staff is the page staff keep open. It has no Lyn state, so the script below
// can change its DOM without Lyn redrawing it.
func Staff() lyn.Node {
	lyn.PageHead(`<script src="/js/staff-alerts.js" defer></script>`)
	return (
		<main>
			<h1>New orders</h1>
			<ul id="order-feed"></ul>
		</main>
	)
}
```

`public/js/staff-alerts.js`:

```js
const staffFeed = new EventSource("/_lyn/events?channel=private-staff");

staffFeed.onmessage = (e) => {
  const msg = JSON.parse(e.data);
  if (msg.event !== "order.created") return;
  const list = document.getElementById("order-feed");
  if (!list) return; // the user is on another page
  const li = document.createElement("li");
  // textContent, not innerHTML: customer names come from users.
  li.textContent = "#" + msg.data.id + " from " + msg.data.customer;
  list.prepend(li);
};

staffFeed.onerror = () => {
  // 403 (not staff) or the server restarted. EventSource retries by itself.
  console.warn("staff feed disconnected");
};
```

The browser sends the session cookie with `EventSource`, so `auth.Default.User(r)` sees the signed-in user (see [auth.md](auth.md)).

### Notify one user in all their open tabs

Use a `private-user.<id>` channel, allowed by the `Auth` function above. [`src/notify`](notify.md)'s `broadcast` channel publishes to the same name when you give it a user ID.

```go
// NotifyUser sends a message to every open tab of one user.
func NotifyUser(userID, text string) {
	broadcast.Publish("private-user."+userID, "notification", map[string]string{"text": text})
}
```

In the browser, connect to `/_lyn/events?channel=private-user.<id>` (render the id into the page from the server). Messages sent while the user has no tab open are not stored; keep them in your database if the user must see them later.

### Use a WebSocket instead of SSE

Use `/_lyn/ws` when your client library expects WebSockets. The channel and the message JSON are the same.

`public/js/ws-ticker.js`:

```js
// Same channels and messages as SSE, over a WebSocket.
function connectTicker() {
  const scheme = location.protocol === "https:" ? "wss://" : "ws://";
  const ws = new WebSocket(scheme + location.host + "/_lyn/ws?channel=prices");

  ws.onmessage = (e) => {
    const msg = JSON.parse(e.data); // {"channel":"prices","event":"price.updated","data":{...}}
    const el = document.getElementById("price-" + msg.data.symbol);
    if (el) el.textContent = msg.data.price.toFixed(2);
  };

  // Unlike EventSource, a WebSocket does not reconnect by itself.
  ws.onclose = () => setTimeout(connectTicker, 2000);
}
connectTicker();
```

The publisher, for example started from `main()`:

```go
go func() {
	for range time.Tick(2 * time.Second) {
		broadcast.Publish("prices", "price.updated", map[string]any{
			"symbol": "LYN",
			"price":  100 + rand.Float64()*10, // math/rand/v2
		})
	}
}()
```

The socket is one-way: the server ignores messages the browser sends on it. To send something to the server, call a server function or an endpoint.

### Listen from another Go program

Any HTTP client can read the SSE stream. This command prints every message on `clock`:

```go
// Command sse_client prints every message on a broadcast channel.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"

	"github.com/lynjsx/lyn-go/src/broadcast"
)

func main() {
	resp, err := http.Get("http://127.0.0.1:8080/_lyn/events?channel=clock")
	if err != nil {
		log.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		log.Fatalf("subscribe failed: %s", resp.Status)
	}
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "data: ") {
			continue // ": connected", ": ping" and blank lines
		}
		var msg broadcast.Message
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &msg); err != nil {
			continue
		}
		fmt.Println(msg.Event, msg.Data)
	}
}
```

Requests without an `Origin` header (servers, `curl`) pass the origin check; private channels still need credentials, for example an `Authorization: Bearer ...` header.

### Allow a front end on another domain

Browsers send an `Origin` header, and the hub refuses other sites by default (so a stranger's page can't use your users' cookies). Add trusted front ends in `main()`:

```go
// The page at https://admin.example.com may open SSE/WebSocket connections here.
// Same-origin pages are always allowed; leave out "*" unless every channel is public.
broadcast.Default.AllowedOrigins = []string{"https://admin.example.com"}
```

### Run behind a reverse proxy

The hub limits connections per client IP, using `r.RemoteAddr` and never `X-Forwarded-For` (which clients can fake). Behind a proxy, every visitor has the proxy's address, so the default limit of 100 per IP is reached quickly.

```go
// The hub counts connections per r.RemoteAddr and ignores X-Forwarded-For.
// Behind a proxy every visitor shares the proxy's address, so raise the
// per-IP cap (or set it to -1 for no cap) and rely on the total cap.
broadcast.Default.MaxConnectionsPerIP = -1
broadcast.Default.MaxConnections = 20000
broadcast.Default.WriteTimeout = 5 * time.Second
```

Also configure the proxy: pass the `Upgrade` and `Connection` headers for `/_lyn/ws`, and don't buffer `/_lyn/events` (the hub sends `X-Accel-Buffering: no` for nginx).

### Show how many clients are listening

`Stats()` returns the number of open connections per channel. `ui/api/listeners.lyng`:

```go
package api

import "github.com/lynjsx/lyn-go/src/broadcast"

// ListenerCount returns how many SSE + WebSocket connections are open on each channel.
//
//lyn:route GET /api/listeners
func ListenerCount() map[string]int {
	return broadcast.Default.Stats()
}
```

`GET /api/listeners` then answers `{"clock":3,"private-staff":1}`. Studio's **Activity → Live Hub** shows them
too, for the server process it runs in.

### Test that a message is delivered

SSE needs a real streaming connection, so start an `httptest.Server`. Wait for `: connected` before publishing: only connected clients receive messages.

```go
package main

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/broadcast"
)

func TestStaffAlert(t *testing.T) {
	app := lyn.FromConfig("lyn.json")
	app.Broadcast = broadcast.Default
	srv := httptest.NewServer(app) // a real server: SSE needs streaming
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+"/_lyn/events?channel=orders", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	lines := bufio.NewScanner(resp.Body)
	lines.Scan() // ": connected" means the subscription is active

	broadcast.Publish("orders", "order.created", map[string]int{"id": 7})

	for lines.Scan() {
		if strings.HasPrefix(lines.Text(), "data: ") {
			want := `data: {"channel":"orders","event":"order.created","data":{"id":7}}`
			if lines.Text() != want {
				t.Fatalf("got %s", lines.Text())
			}
			return
		}
	}
	t.Fatal("no message received")
}
```

Run it with `lyn test ./...`. To check a refused channel, `lyntest.New(t, app).Get("/_lyn/events?channel=private-staff").AssertForbidden()` is enough, because a refused request returns at once.

## Common mistakes

**`/_lyn/events` returns 404.**
Cause: the hub isn't mounted.
Fix: set `app.Broadcast = broadcast.Default`, or mount it on your own mux at both `/_lyn/events` and `/_lyn/ws`.

**Anyone can read my `orders` channel, although I set `Auth`.**
Cause: `Auth` only runs for channels named `private-...` or `presence-...`. Every other name is public.
Fix: rename sensitive channels, for example `private-orders`.

**Every private channel returns 403.**
Cause: `Auth` is nil (private channels are then always refused), or the request has no session: the user isn't signed in, or a cross-site page can't send the cookie.
Fix: set `broadcast.Default.Auth`, and check that the user is signed in on this site.

**My second `Auth` rule broke the first one.**
Cause: `Auth` is a single function; assigning it again replaces the earlier one.
Fix: put every rule in one function, as in [the example](#alert-staff-when-an-order-arrives-private-channel).

**Messages sent right after the page loads never arrive.**
Cause: the browser hadn't connected yet. The hub doesn't store messages; a client only gets what is published while it is connected.
Fix: render the current state into the page on the server and use messages only for changes, or use [src/live](live.md), which replays missed events.

**A busy client misses messages.**
Cause: each connection buffers 32 messages; when a client can't keep up, new messages for it are dropped.
Fix: publish less often (batch updates), or send a small "changed" signal and let the client fetch the data.

**`403 origin not allowed` from my other front end.**
Cause: the origin check refuses sites other than your own.
Fix: add the site to `broadcast.Default.AllowedOrigins`.

**`429 Too Many Requests` behind a load balancer.**
Cause: all visitors share the proxy's IP, and the per-IP limit (100) is reached.
Fix: raise `MaxConnectionsPerIP` or set it to `-1` ([see above](#run-behind-a-reverse-proxy)).

**My script runs on the first visit but not after clicking a link to the page.**
Cause: an inline `<script>` inside the page body is not run again after SPA navigation.
Fix: load the script with `lyn.PageHead(`<script src="..." defer></script>`)`, as in the examples, and look up elements when a message arrives.

**Messages published on server A don't reach clients connected to server B.**
Cause: each process has its own hub.
Fix: use [src/live](live.md) with a shared transport, or relay messages between servers yourself (for example with Redis pub/sub) and call `Publish` on each.

## FAQ

**SSE or WebSocket?**
Prefer SSE: it is plain HTTP, works through most proxies, and `EventSource` reconnects by itself. Both are one-way here (server to client), so WebSockets give you no extra features.

**Can a browser publish to a channel?**
No. Messages sent over the WebSocket are ignored. Call a server function or endpoint, which checks the user and then calls `broadcast.Publish`.

**Do `presence-` channels list who is online?**
No. `presence-` channels are checked by `Auth` like `private-` ones, but there is no member list. `Stats()` gives connection counts per channel.

**How many channels can one connection listen to?**
One: the `?channel=` parameter. Open one `EventSource` per channel, or publish related events to one channel and tell them apart by `event`.

**What happens to open connections when the server restarts?**
They close. `EventSource` reconnects by itself; for WebSockets, reconnect in `onclose` as in [the example](#use-a-websocket-instead-of-sse).

## Reference

Real-time pub/sub channels over zero-dependency RFC 6455 WebSockets (`/_lyn/ws`) and Server-Sent Events (`/_lyn/events`) with channel authorization.

### API

```go
var Default = NewHub()

func Publish(channel, event string, data any)

type Authorizer func(r *http.Request, channel string) bool

// Message is the JSON envelope every subscriber receives.
type Message struct {
    Channel string `json:"channel"`
    Event   string `json:"event"`
    Data    any    `json:"data"`
}

type Hub struct {
    Auth                Authorizer
    AllowedOrigins      []string      // extra browser origins; same-origin always allowed; "*" disables
    MaxConnections      int           // 0 = DefaultMaxConnections (10000), <0 = unlimited
    MaxConnectionsPerIP int           // 0 = DefaultMaxConnectionsPerIP (100), <0 = unlimited
    WriteTimeout        time.Duration // per-frame write deadline (WebSocket and SSE), 0 = 10s
    ReauthorizeEvery    time.Duration // how often Auth runs again on open streams, 0 = 1 minute, <0 = never
}

const (
    DefaultMaxConnections      = 10000
    DefaultMaxConnectionsPerIP = 100
    DefaultWriteTimeout        = 10 * time.Second
    DefaultReauthorizeEvery    = time.Minute
)

// Helpers shared with src/live
func OriginAllowed(r *http.Request, allowed []string) bool
func HeaderHasToken(h http.Header, name, token string) bool
func ClientIP(r *http.Request) string
func SplitHostPortLoose(hostport string) (string, string)
type ConnLimiter struct{ /* zero value ready */ }
func (l *ConnLimiter) Acquire(ip string, maxTotal, maxPerIP int) (release func(), status int)
func (l *ConnLimiter) Active() int
func NewHub() *Hub
func (h *Hub) Publish(channel, event string, data any)
func (h *Hub) ServeHTTP(w http.ResponseWriter, r *http.Request) // handles WS upgrade and SSE
func (h *Hub) Stats() map[string]int
```

### Behaviour

- **Endpoints:** `app.Broadcast = broadcast.Default` routes `/_lyn/ws` and `/_lyn/events` to the hub (the app's response wrapper forwards `Flush` and `Hijack`). `Hub.ServeHTTP` itself serves any path: a request with `Upgrade: websocket` becomes a WebSocket, anything else an SSE stream.
- **Channel:** one per connection, from `?channel=` (missing: `400`).
- **Who may subscribe:** channels starting with `private-` or `presence-` need `Auth(r, channel)` to return true (`Auth == nil` refuses them). All other channels are public.
- **Messages:** `Publish` marshals a `Message` to JSON (values that can't be marshalled are dropped silently) and hands it to every current subscriber of the channel. SSE frames are `data: <json>` with no `event:` or `id:` field, so use `onmessage` and read `msg.event`. WebSocket messages are text frames with the same JSON. Nothing is stored or replayed.
- **Slow clients:** each subscriber has a 32-message buffer; when it is full, new messages for that subscriber are dropped.
- **Keep-alive:** SSE sends `: connected` at once and `: ping` every 20 s. WebSockets get a ping frame every 25 s and are closed after about 60 s without any frame from the client.
- **Client frames:** text and binary messages from WebSocket clients are read and ignored; pings get pongs, and a close frame is echoed.

### Security

- **Open streams are checked again**: `Auth` runs once a minute for every open `private-` and `presence-` subscription, with the original request. When it returns false (the user signed out, was deleted or lost access), the stream is closed (WebSocket code `1008`). Set `ReauthorizeEvery` to change the interval, or to a negative value if `Auth` accepts single-use tickets.
- **Cross-site WebSocket hijacking**: the `Origin` header is checked *before* `Auth` runs; a cross-site page gets `403` even when the victim's cookies would authorize the channel. Add trusted cross-origin front-ends to `AllowedOrigins`. A request without `Origin` passes; the literal `null` origin is refused unless `"*"` is allowed.
- **Handshake**: upgrades require `GET`, `Connection: Upgrade`, `Sec-WebSocket-Version: 13` (else `426`) and a valid 16-byte `Sec-WebSocket-Key`.
- **Framing (RFC 6455)**: client frames must be masked; RSV bits, reserved opcodes, fragmented or >125-byte control frames and broken continuation sequences close the socket with `1002`; messages over 1 MiB close with `1009`.
- **Writes** are serialised through one mutex, each frame is a single `Write`, and every write has a deadline, so a client that stops reading cannot pin a goroutine. Idle sockets that stop answering pings are dropped.
- **Caps**: total and per-IP connection limits answer `503` / `429` with `Retry-After`. The client IP is the host part of `r.RemoteAddr` (IPv6 addresses count per /64 network); proxy headers are not trusted.

### Example

```go
// Auth runs only for "private-..." and "presence-..." channels. Check that THIS user may join
// THIS channel: "is signed in" alone would let any user read every other user's private channel.
broadcast.Default.Auth = func(r *http.Request, channel string) bool {
    u := auth.Default.User(r)
    return u != nil && channel == "private-user."+u.ID
}
mux.Handle("/_lyn/ws", broadcast.Default)
mux.Handle("/_lyn/events", broadcast.Default)

broadcast.Publish("orders", "created", map[string]any{"id": 42})
```
