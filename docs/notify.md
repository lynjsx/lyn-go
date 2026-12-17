# `src/notify`: one notification, many channels

```go
import "github.com/lynjsx/lyn-go/src/notify"
```

`src/notify` sends one message ("Your order shipped") to several places with one call: an **email**
(through [`src/mail`](mail.md)), a row in a **database** table for an in-app inbox, a POST to a
**[webhook](glossary.md#webhook)** such as a Slack channel, and a live **broadcast** to the browser tabs
the user has open (through [`src/broadcast`](broadcast.md)).

Use it when the same event should reach a person in more than one way, or when you want all your
notifications in one place in the code. To send just one email, [`src/mail`](mail.md) is simpler. To
push live data that isn't a notification (a price ticker, a progress bar), use
[`src/live`](live.md) or [`src/broadcast`](broadcast.md) directly.

**Contents:** [Words you'll meet](#words-youll-meet) · [Quick start](#quick-start) ·
[Use cases](#use-cases) · [Common mistakes](#common-mistakes) · [FAQ](#faq) · [Reference](#reference)

## Words you'll meet

| Word | Plain meaning |
|---|---|
| **Channel** | Where a notification goes: `"mail"`, `"database"`, `"webhook"` (alias `"slack"`) or `"broadcast"`. You list them in `Notification.Channels`. |
| **Recipient** | Who gets it: a user ID (for database and broadcast), an email address, and/or a webhook URL. A channel without its address is skipped. |
| **[Webhook](glossary.md#webhook)** | A URL on another system that accepts a POST when something happens. Slack "incoming webhooks" are one example. |
| **SSRF** | Server-side request forgery: tricking your server into calling an address only it can reach, such as `http://localhost/admin` or the cloud metadata service. `src/notify` blocks this for webhooks. |
| **Broadcast / [pub/sub](glossary.md#pubsub)** | Your server publishes a message on a named channel (`private-user.42`); every browser tab subscribed to that channel receives it at once, over [SSE](glossary.md#sse) or WebSocket. |

## Quick start

Notify a signed-in user in the open app **and** by email. This builds on the `users` store and sign-in
pages from the [auth Quick start](auth.md#quick-start). The module name is `app`.

**File: `main.go`**

```go
package main

import (
	"net/http"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
	"github.com/lynjsx/lyn-go/src/broadcast"
	"github.com/lynjsx/lyn-go/src/config"
	"github.com/lynjsx/lyn-go/src/dev"
	"github.com/lynjsx/lyn-go/src/mail"

	"app/users"
)

func main() {
	_ = config.LoadEnv(".env")
	auth.Default.Provider = users.Default
	mail.Use(mail.NewLogMailer()) // development; see docs/mail.md for SMTP

	// Who may listen to which live channel. Channels starting with "private-"
	// are refused unless this function says yes.
	broadcast.Default.Auth = func(r *http.Request, channel string) bool {
		u := auth.Default.User(r)
		// Each user may only listen to their own channel, never to another user's.
		return u != nil && channel == "private-user."+u.ID
	}

	app := lyn.FromConfig("lyn.json")
	app.Enforcer = auth.Default
	app.Broadcast = broadcast.Default // serves /_lyn/events (SSE) and /_lyn/ws
	app.Use(auth.SecurityHeaders())
	if app.Hot {
		dev.NewStudio(".", app)
	}
	app.MustRun()
}
```

**File: `notifications/orders.go`** keeps each notification in one function.

```go
// Package notifications holds the app's notifications, one function each.
package notifications

import (
	"context"

	"github.com/lynjsx/lyn-go/src/auth"
	"github.com/lynjsx/lyn-go/src/notify"
)

// OrderShipped tells a customer, in the open app and by email, that an order shipped.
func OrderShipped(ctx context.Context, u *auth.User, orderNo, tracking string) error {
	return notify.Send(ctx,
		notify.Recipient{
			UserID: u.ID,    // "broadcast" publishes to "private-user.<UserID>"
			Email:  u.Email, // "mail" sends here (skipped when empty)
		},
		notify.Notification{
			Type:  "order.shipped",
			Title: "Order " + orderNo + " has shipped", // email subject
			Body:  "Tracking number: " + tracking,      // email text
			Data:  map[string]any{"order": orderNo, "tracking": tracking},
			// Channels run in this order and stop at the first error, so put
			// the one that can't fail (broadcast) before the one that can (mail).
			Channels: []string{"broadcast", "mail"},
		},
	)
}
```

**File: `ui/lib/inbox.lyng`**

```go
package lib

import (
	"context"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"

	"app/notifications"
)

// SendTestNotification notifies the signed-in user, to try the whole path.
//
//lyn:auth
//lyn:ratelimit 5 60
func SendTestNotification(ctx context.Context) (bool, error) {
	u := auth.Default.User(lyn.Request(ctx))
	if err := notifications.OrderShipped(ctx, u, "A-1001", "1Z999AA10123456784"); err != nil {
		return false, err
	}
	return true, nil
}
```

**File: `ui/pages/Inbox.lyng`** (URL `/inbox`) listens for the user's notifications with a few lines of
browser JavaScript.

```go
package pages

import (
	"encoding/json"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"

	"app/ui/lib"
)

//lyn:auth redirect=/login
func Inbox() lyn.Node {
	sent := lyn.State(false) // declare state before any early "return"
	u := auth.Default.User(lyn.Request(lyn.PageContext()))
	if u == nil {
		lyn.PageRedirect("/login")
		return nil
	}
	// json.Marshal makes a safe JavaScript string (it escapes quotes and "<").
	streamURL, _ := json.Marshal("/_lyn/events?channel=private-user." + u.ID)

	lyn.PageHead(`<script>
(function () {
  var es = new EventSource(` + string(streamURL) + `);
  es.onmessage = function (ev) {
    var msg = JSON.parse(ev.data); // {channel, event, data}
    var list = document.getElementById("live-notifications");
    if (msg.event !== "notification" || !list) return; // the user may be on another page
    var li = document.createElement("li");
    // textContent shows text as text. Never use innerHTML with message data.
    li.textContent = msg.data.title + " - " + msg.data.body;
    list.prepend(li);
  };
})();
</script>`)

	return (
		<main>
			<h1>Notifications</h1>
			<button onClick={() => {
				lib.SendTestNotification()
				sent = true
			}}>Send me a test notification</button>
			{sent ? <p>Sent. It appears below and in your email.</p> : nil}
			<ul id="live-notifications"></ul>
		</main>
	)
}
```

Run `lyn serve`, sign in, open `/inbox` and press the button. The notification appears in the list at
once, and the terminal shows the email (`[lyn mail] To=... Subject="Order A-1001 has shipped"`). Each
message on the stream looks like this:

```json
{"channel":"private-user.1","event":"notification","data":{"type":"order.shipped","title":"Order A-1001 has shipped","body":"Tracking number: 1Z999AA10123456784","data":{"order":"A-1001","tracking":"1Z999AA10123456784"},"channels":["broadcast","mail"]}}
```

The broadcast only reaches tabs that are open right now. To keep notifications for later, add the
`"database"` channel (next use case).

## Use cases

### Keep an in-app inbox in the database

Use the `"database"` channel for a bell icon or an "Unread" page that survives a reload. It needs a
database connection (see [db.md](db.md)); the `_lyn_notifications` table is created on first use.

**File: `notifications/inbox.go`**

```go
package notifications

import (
	"context"
	"encoding/json"
	"time"

	"github.com/lynjsx/lyn-go/src/db"
	"github.com/lynjsx/lyn-go/src/notify"
)

// CommentAdded stores an in-app notification and pushes it to open tabs.
func CommentAdded(ctx context.Context, userID, postTitle, author string) error {
	return notify.Send(ctx,
		notify.Recipient{UserID: userID},
		notify.Notification{
			Type:  "comment.added",
			Title: author + " commented on " + postTitle,
			Body:  "Open the post to read and answer.",
			// "database" adds a row to the _lyn_notifications table (created on
			// first use) in db.Default(), or in notify.Default.DB when set.
			Channels: []string{"database", "broadcast"},
		},
	)
}

// InboxItem is one row of the user's notification list.
type InboxItem struct {
	ID        int64  `json:"id"`
	Title     string `json:"title"`
	Body      string `json:"body"`
	CreatedAt string `json:"createdAt"`
}

// Unread returns the user's unread notifications, newest first.
func Unread(ctx context.Context, userID string) ([]InboxItem, error) {
	rows, err := db.Default().Table("_lyn_notifications").
		WhereEq("user_id", userID).
		WhereNull("read_at").
		OrderBy("id", "desc").
		Limit(50).
		Get(ctx)
	if err != nil {
		return nil, err
	}
	items := make([]InboxItem, 0, len(rows))
	for _, r := range rows {
		// body, data and html are stored together as JSON in data_json.
		var stored struct {
			Body string `json:"body"`
		}
		raw, _ := r["data_json"].(string)
		_ = json.Unmarshal([]byte(raw), &stored)
		id, _ := r["id"].(int64) // SQLite and Postgres drivers return int64
		title, _ := r["title"].(string)
		created, _ := r["created_at"].(string)
		items = append(items, InboxItem{ID: id, Title: title, Body: stored.Body, CreatedAt: created})
	}
	return items, nil
}

// MarkRead marks one notification as read. The user_id condition makes sure
// people can only touch their own notifications.
func MarkRead(ctx context.Context, userID string, id int64) error {
	_, err := db.Default().Table("_lyn_notifications").
		WhereEq("id", id).
		WhereEq("user_id", userID).
		Update(ctx, map[string]any{"read_at": time.Now().UTC().Format(time.RFC3339)})
	return err
}
```

**File: `ui/lib/unread.lyng`**

```go
package lib

import (
	"context"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"

	"app/notifications"
)

// MarkNotificationRead is called by the "Mark as read" button.
//
//lyn:auth
func MarkNotificationRead(ctx context.Context, id int64) (bool, error) {
	u := auth.Default.User(lyn.Request(ctx)) // the user from the session, never from the browser
	if err := notifications.MarkRead(ctx, u.ID, id); err != nil {
		return false, err
	}
	return true, nil
}
```

**File: `ui/pages/Notifications.lyng`** (URL `/notifications`)

```go
package pages

import (
	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"

	"app/notifications"
	"app/ui/lib"
)

//lyn:auth redirect=/login
func Notifications() lyn.Node {
	u := auth.Default.User(lyn.Request(lyn.PageContext()))
	var unread []notifications.InboxItem
	if u != nil {
		unread, _ = notifications.Unread(lyn.PageContext(), u.ID)
	}
	// Declare state before any early "return".
	items := lyn.State(unread)
	if u == nil {
		lyn.PageRedirect("/login")
		return nil
	}

	return (
		<main>
			<h1>Unread notifications</h1>
			{len(items) == 0 ? <p>You're all caught up.</p> : nil}
			<ul>
				{lyn.Map(items, func(n notifications.InboxItem) lyn.Node {
					return (
						<li key={n.ID}>
							<strong>{n.Title}</strong> {n.Body}
							<button onClick={() => {
								lib.MarkNotificationRead(n.ID)
								items = lyn.Filter(items, func(x notifications.InboxItem) bool { return x.ID != n.ID })
							}}>Mark as read</button>
						</li>
					)
				})}
			</ul>
		</main>
	)
}
```

### Post to a Slack channel when something happens

Use the `"webhook"` channel to tell your team about events: a failed payment, a full disk, a big order.

**File: `notifications/ops.go`**

```go
package notifications

import (
	"context"

	"github.com/lynjsx/lyn-go/src/config"
	"github.com/lynjsx/lyn-go/src/notify"
)

// AlertOps posts a message to the team's Slack channel.
func AlertOps(ctx context.Context, title, body string) error {
	return notify.Send(ctx,
		notify.Recipient{
			// A Slack "incoming webhook" URL. Anyone who has it can post to your
			// channel, so keep it in .env like a password.
			WebhookURL: config.Env("SLACK_WEBHOOK_URL"),
		},
		notify.Notification{
			Type:     "ops.alert",
			Title:    title,
			Body:     body,
			Channels: []string{"webhook"}, // Slack shows the "text" field: *title* + body
		},
	)
}
```

The webhook receives a JSON POST with `text` (`"*<Title>*\n<Body>"`, which Slack shows), plus `type`,
`title`, `body` and `data` for other systems. A non-2xx answer is returned as an error.

### Let customers register their own webhook

Use this when customers give you a URL to call. Treat that URL as hostile: it could point at your own
internal servers.

**File: `ui/lib/webhooks.lyng`**

```go
package lib

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"sync"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
	"github.com/lynjsx/lyn-go/src/notify"
)

var (
	hooksMu sync.Mutex
	hooks   = map[string]string{} // user ID -> webhook URL (use your database)
)

// SaveWebhook checks a customer's webhook URL with a test delivery, then saves it.
//
//lyn:auth
//lyn:ratelimit 10 60
func SaveWebhook(ctx context.Context, rawURL string) (bool, error) {
	u := auth.Default.User(lyn.Request(ctx))

	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
		return false, lyn.NewRpcError("Enter an https:// URL", http.StatusUnprocessableEntity)
	}

	// The test delivery goes through notify's SSRF guard: URLs that point at
	// your own servers (localhost, 10.x, 192.168.x, the cloud metadata address
	// 169.254.169.254, ...) are refused, even if a public name resolves to them.
	err = notify.Send(ctx,
		notify.Recipient{WebhookURL: rawURL},
		notify.Notification{Type: "webhook.test", Title: "Test", Body: "Your webhook works.", Channels: []string{"webhook"}},
	)
	if errors.Is(err, notify.ErrBlockedWebhookAddress) {
		return false, lyn.NewRpcError("This address is not allowed", http.StatusUnprocessableEntity)
	}
	if err != nil {
		return false, lyn.NewRpcError("The test delivery failed: "+err.Error(), http.StatusUnprocessableEntity)
	}

	hooksMu.Lock()
	hooks[u.ID] = rawURL
	hooksMu.Unlock()
	return true, nil
}
```

**File: `ui/pages/Webhooks.lyng`** (URL `/webhooks`)

```go
package pages

import (
	"github.com/lynjsx/lyn-go/lyn"

	"app/ui/lib"
)

//lyn:auth redirect=/login
func Webhooks() lyn.Node {
	hookURL := lyn.State("")
	msg := lyn.State("")

	return (
		<form onSubmit={(e) => {
			e.preventDefault()
			_, err := lib.SaveWebhook(hookURL)
			if err != nil {
				msg = err.Error()
				return
			}
			msg = "Saved. We sent a test message."
		}}>
			<input type="url" value={hookURL} onInput={(e) => hookURL = e.target.value} placeholder="https://example.com/hooks/orders" />
			<button type="submit">Save webhook</button>
			{msg != "" ? <p role="status">{msg}</p> : nil}
		</form>
	)
}
```

The guard runs on every delivery, not only on save, because a domain can later be pointed at a private
address. The check happens after the DNS lookup, so that trick doesn't work either.

### Use a `.lyng` component for the email

Use `Node` when the email should look designed. Keep `Body` as the plain-text version.

**File: `ui/emails/Shipped.lyng`**

```go
package emails

import "github.com/lynjsx/lyn-go/lyn"

func Shipped(name string, orderNo string, trackingURL string) lyn.Node {
	return (
		<div style="font-family:Arial,sans-serif;font-size:16px;color:#1f2937;">
			<p>Hi {name},</p>
			<p>Good news: order <strong>{orderNo}</strong> is on its way.</p>
			<p><a href={trackingURL} style="color:#2563eb;">Track your parcel</a></p>
		</div>
	)
}
```

**File: `notifications/shipped_html.go`**

```go
package notifications

import (
	"context"
	"net/url"

	"github.com/lynjsx/lyn-go/src/auth"
	"github.com/lynjsx/lyn-go/src/notify"

	"app/ui/emails"
)

// OrderShippedHTML is OrderShipped with a designed HTML email.
func OrderShippedHTML(ctx context.Context, u *auth.User, orderNo, tracking string) error {
	trackingURL := "https://track.example.com/?n=" + url.QueryEscape(tracking)
	return notify.Send(ctx,
		notify.Recipient{UserID: u.ID, Email: u.Email},
		notify.Notification{
			Type:  "order.shipped",
			Title: "Order " + orderNo + " has shipped",
			Body:  "Track your parcel: " + trackingURL, // the plain-text part
			// Rendered to HTML once: the HTML part of the email, the "html" field
			// of the broadcast, and the "html" key stored by the database channel.
			Node:     emails.Shipped(u.Name, orderNo, trackingURL),
			Channels: []string{"broadcast", "mail"},
		},
	)
}
```

The component escapes `{values}`, so the rendered `html` is safe to insert into a page. HTML you
build by joining strings yourself (`HTML: "<b>" + name + "</b>"`) is not; prefer `Node`.

### Send notifications in the background

Use a [queue job](glossary.md#queue-job) when a notification calls slow services (mail servers,
webhooks) and the user shouldn't wait, or when failures should be retried.

**File: `notifications/background.go`**

```go
package notifications

import (
	"context"

	"github.com/lynjsx/lyn-go/src/notify"
	"github.com/lynjsx/lyn-go/src/queue"
)

// ShippedJob is the data the background job needs. It must survive JSON,
// so it holds plain values (not *auth.User or a lyn.Node).
type ShippedJob struct {
	UserID   string `json:"userId"`
	Email    string `json:"email"`
	OrderNo  string `json:"orderNo"`
	Tracking string `json:"tracking"`
}

func init() {
	// The worker calls this for every ShippedJob. A returned error means
	// "try again later" (up to the job's MaxTries, 3 by default).
	queue.Register("notify.order-shipped", func(ctx context.Context, j ShippedJob) error {
		return notify.Send(ctx,
			notify.Recipient{UserID: j.UserID, Email: j.Email},
			notify.Notification{
				Type:     "order.shipped",
				Title:    "Order " + j.OrderNo + " has shipped",
				Body:     "Tracking number: " + j.Tracking,
				Channels: []string{"mail"},
			},
		)
	})
}

// QueueOrderShipped returns at once; a queue worker sends the notification.
func QueueOrderShipped(ctx context.Context, j ShippedJob) error {
	_, err := queue.Dispatch(ctx, j, queue.OnQueue("notifications"))
	return err
}
```

Start a worker that listens on the `"notifications"` queue, as shown in
[mail.md](mail.md#send-a-welcome-email-in-the-background). A retry runs **all** channels of the job
again, so give a job a single channel, or only channels where a duplicate does no harm.

### Notify every admin

Use a shared channel for the live message and one email per person.

**File: `notifications/admins.go`**

```go
package notifications

import (
	"context"

	"github.com/lynjsx/lyn-go/src/notify"

	"app/users"
)

// LargeOrder tells every admin about a big order: one shared live message,
// then one email per admin.
func LargeOrder(ctx context.Context, orderNo string, total string) error {
	n := notify.Notification{
		Type:  "order.large",
		Title: "Large order " + orderNo,
		Body:  "Total: " + total,
	}

	// One live message for every admin who has the app open.
	n.Channels = []string{"broadcast"}
	if err := notify.Send(ctx, notify.Recipient{Channel: "private-admins"}, n); err != nil {
		return err
	}

	// One email each. A failure for one admin doesn't stop the others.
	all, err := users.Default.ListUsers()
	if err != nil {
		return err
	}
	n.Channels = []string{"mail"}
	var firstErr error
	for _, u := range all {
		if u.Role != "admin" {
			continue
		}
		if err := notify.Send(ctx, notify.Recipient{Email: u.Email}, n); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}
```

Then let admins (and only admins) subscribe to `private-admins`. **Replace the `broadcast.Default.Auth`
function in `main.go` with:**

```go
broadcast.Default.Auth = func(r *http.Request, channel string) bool {
	u := auth.Default.User(r)
	if u == nil {
		return false // guests get no private channels
	}
	switch {
	case channel == "private-user."+u.ID:
		return true // their own notifications
	case channel == "private-admins":
		return auth.Default.Can(u, "admin")
	default:
		return false // deny everything else
	}
}
```

### Test notifications without sending anything

Use fakes so tests never email or post to real people.

**File: `notifications/orders_test.go`**

```go
package notifications

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/lynjsx/lyn-go/src/auth"
	"github.com/lynjsx/lyn-go/src/broadcast"
	"github.com/lynjsx/lyn-go/src/mail"
	"github.com/lynjsx/lyn-go/src/notify"
)

func TestOrderShipped(t *testing.T) {
	fakeMail := mail.Fake()

	// A test dispatcher with its own hub, so the test can't reach real users.
	old := notify.Default
	notify.Default = &notify.Dispatcher{Hub: broadcast.NewHub()}
	t.Cleanup(func() { notify.Default = old })

	u := &auth.User{ID: "7", Email: "ada@example.com", Name: "Ada"}
	if err := OrderShipped(context.Background(), u, "A-1001", "1Z999"); err != nil {
		t.Fatal(err)
	}

	if !fakeMail.AssertSent(func(m mail.Message) bool {
		return m.To[0] == "ada@example.com" && m.Subject == "Order A-1001 has shipped"
	}) {
		t.Fatalf("no shipping email, sent: %+v", fakeMail.Sent())
	}
}

func TestAlertOpsPostsToWebhook(t *testing.T) {
	// A local stand-in for Slack.
	var got map[string]any
	slack := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
	}))
	defer slack.Close()
	t.Setenv("SLACK_WEBHOOK_URL", slack.URL)

	old := notify.Default
	// httptest listens on 127.0.0.1, which the SSRF guard blocks. Allow it in
	// this test only; never set AllowPrivateWebhooks in production.
	notify.Default = &notify.Dispatcher{AllowPrivateWebhooks: true}
	t.Cleanup(func() { notify.Default = old })

	if err := AlertOps(context.Background(), "Disk almost full", "db-1 is at 91%"); err != nil {
		t.Fatal(err)
	}
	if got["text"] != "*Disk almost full*\ndb-1 is at 91%" {
		t.Fatalf("Slack got %v", got)
	}
}
```

Run them with `lyn test ./...`.

## Common mistakes

| Symptom | Cause | Fix |
|---|---|---|
| Nothing happens and `Send` returns `nil` | A typo in `Channels` (`"email"`, `"db"`, `"sse"`): unknown names are ignored | Use exactly `"mail"`, `"database"`, `"webhook"` (or `"slack"`), `"broadcast"`. |
| No email, no error | `Recipient.Email` is empty, so the mail channel is skipped; or no `mail.Use(...)` (see [mail.md](mail.md#common-mistakes)) | Fill `Email`, and choose a mailer in `main.go`. |
| `notify database: no db connection` | No default database connection | Connect one (see [db.md](db.md)), or set `notify.Default.DB`. |
| The browser never receives the broadcast | `app.Broadcast` is not set, or the page subscribes to another channel name | Set `app.Broadcast = broadcast.Default` and subscribe to `private-user.<the same UserID>`. |
| `GET /_lyn/events?channel=private-user.1` answers `403 forbidden channel` | `broadcast.Default.Auth` is nil (private channels are denied by default) or says no | Set `broadcast.Default.Auth` as in the Quick start. |
| One user sees another user's notifications | The authorizer allows any signed-in user on any `private-` channel | Compare the channel with the user's own ID, as in the Quick start. |
| Webhook to `http://localhost:...` fails with `destination address is not public` in development | The SSRF guard blocks private addresses (`ErrBlockedWebhookAddress`) | Use a public test endpoint, or set `notify.Default.AllowPrivateWebhooks = true` in development and tests only. |
| The email went out but the database row is missing | Channels stop at the first error; a later channel failed or an earlier one failed first | Put channels that can't fail first, check the returned error, and log which channel failed. |
| A queued notification sends the same email twice | A retry repeats every channel of the job | One channel per job, or channels where duplicates are harmless. |
| A notification shows HTML tags, or runs a script | Message text was put into the page with `innerHTML` | Use `textContent` in browser code, and `Node` (escaped) instead of hand-built `HTML`. |
| The live list stops updating after a server restart in development | The `EventSource` reconnects by itself; in-flight messages during the restart are lost | Expected. Load missed notifications from the database channel. |

## FAQ

### What does each channel need from the Recipient?

| Channel | Needs | Skipped when |
|---|---|---|
| `"mail"` | `Email` | `Email` is empty |
| `"database"` | `UserID` (stored as `user_id`) and a DB connection | never (errors without a connection) |
| `"webhook"` / `"slack"` | `WebhookURL` | `WebhookURL` is empty |
| `"broadcast"` | `Channel`, or `UserID` (channel `private-user.<UserID>`) | both are empty |

### Do I have to use `notify` for live updates?

No. `notify` is for messages to people. For live data on a page, `lyn.Live` and `lyn.LiveChannel`
(see [live.md](live.md)) update component state directly, without any JavaScript of your own.

### Is the mail channel sent in the background?

No. `Send` runs every channel before it returns, including the email (an SMTP delivery may take up to
30 seconds by default) and the webhook (up to 10 seconds). Use a queue job ([use case above](#send-notifications-in-the-background)) when that is
too slow.

### Can I read notifications back without the `db` query builder?

The table is plain SQL: `_lyn_notifications(id, user_id, type, title, data_json, read_at, created_at)`.
`data_json` holds `{"body": ..., "data": ..., "html": ...}`. Query it any way you like.

## Reference

```go
var Default = &Dispatcher{Hub: broadcast.Default} // SSRF-safe webhook client

func Send(ctx context.Context, r Recipient, n Notification) error

type Dispatcher struct {
    DB                   *db.Connection // nil: db.Default()
    HTTPClient           *http.Client   // nil: SafeHTTPClient(WebhookTimeout)
    Hub                  *broadcast.Hub // nil: broadcast.Default
    AllowPrivateWebhooks bool           // dev/tests only: permit loopback/private webhook targets
    WebhookTimeout       time.Duration  // default DefaultWebhookTimeout (10s), applied even to custom clients
}

func SafeHTTPClient(timeout time.Duration) *http.Client
func IsPublicIP(ip net.IP) bool
var ErrBlockedWebhookAddress error
const DefaultWebhookTimeout = 10 * time.Second
func (d *Dispatcher) Send(ctx context.Context, r Recipient, n Notification) error

type Recipient struct {
    UserID     string
    Email      string
    WebhookURL string
    Channel    string // defaults to "private-user.<UserID>"
}

type Notification struct {
    Type     string         `json:"type"`
    Title    string         `json:"title"`
    Body     string         `json:"body"`
    HTML     string         `json:"html,omitempty"`
    Node     lyn.Node       `json:"-"` // rendered into HTML when HTML is empty
    Data     map[string]any `json:"data,omitempty"`
    Channels []string       `json:"channels"` // "mail", "database", "webhook" (or "slack"), "broadcast"
}
```

### What each channel does

| Channel | What it does |
|---|---|
| `"mail"` | `mail.New().AddTo(Email).SetSubject(Title).SetText(Body).SetHTML(HTML).Send(ctx)` through the default mailer. `Data` is not used. Errors are wrapped as `notify mail: ...`. |
| `"database"` | Creates `_lyn_notifications` once per `Dispatcher` (`id`, `user_id`, `type`, `title`, `data_json`, nullable `read_at`, `created_at`) and inserts a row. `data_json` is `{"body", "data", "html"}` (`html` only when set); `created_at` is an RFC 3339 UTC string. Errors are wrapped as `notify database: ...`. |
| `"webhook"`, `"slack"` | POSTs JSON `{"text": "*Title*\nBody", "type", "title", "body", "data"}` to `WebhookURL`. Any status ≥ 300 is an error (`notify webhook returned HTTP <code>`). |
| `"broadcast"` | `Hub.Publish(channel, "notification", n)`: subscribers receive `{"channel", "event": "notification", "data": <Notification JSON>}`. `Node` is not serialised; the rendered `html` is. |

Channels run in the order listed and `Send` returns at the first error, so later channels are not
attempted. Unknown channel names are ignored.

When `Node` is set (for example a `.lyng` mail component) and `HTML` is empty, it is rendered once with
`lyn.Render`: the mail channel sends it as the HTML part (like `mail.Message.SetNode`), the database
channel stores it as `html` in `data_json`, and the broadcast channel publishes it in the `html` field.

### Webhook SSRF protection

Webhook URLs are often user-supplied, so deliveries only reach public addresses unless `AllowPrivateWebhooks` is set:

- With `HTTPClient == nil` the dispatcher uses `SafeHTTPClient`: every dial is checked **after DNS resolution**
  (defeating DNS rebinding and redirects to internal hosts), environment proxies are ignored, redirects are capped
  at 5 and limited to `http`/`https`.
- Blocked ranges: loopback, RFC 1918 and `fc00::/7` private, link-local (`169.254/16`, `fe80::/10`, incl. cloud
  metadata), unspecified, multicast, CGNAT `100.64/10`, `0/8`, `192.0.0/24`, `198.18/15`, `240/4`, documentation
  and NAT64 addresses embedding a blocked IPv4, and IPv6 ranges that tunnel to IPv4 (6to4, Teredo). Errors wrap
  `ErrBlockedWebhookAddress`.
- Errors never contain the webhook URL, because it usually holds the secret.
- With a caller-supplied `HTTPClient`, the URL host and every redirect target are resolved and checked before the
  request (best effort; there is a DNS time-of-check gap). Prefer wrapping the safe client, e.g.
  `HTTPClient: trace.HTTPClient(notify.SafeHTTPClient(5*time.Second))`.
- Every delivery is bounded by `WebhookTimeout` (default 10s), even when the client has no `Timeout`.

```go
// Local development / tests posting to httptest servers:
notify.Default.AllowPrivateWebhooks = true
```
