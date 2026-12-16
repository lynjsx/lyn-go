# `src/notify`

```go
import "github.com/lyn-framework/lyn-go/src/notify"
```

Multi-channel notification dispatcher routing a single `Notification` across `"mail"`, `"database"`, `"webhook"`, and `"broadcast"` channels.

## API

```go
var Default = &Dispatcher{Hub: broadcast.Default} // SSRF-safe webhook client

func Send(ctx context.Context, r Recipient, n Notification) error

type Dispatcher struct {
    DB                   *db.Connection
    HTTPClient           *http.Client  // nil: SafeHTTPClient(WebhookTimeout)
    Hub                  *broadcast.Hub
    AllowPrivateWebhooks bool          // dev/tests only: permit loopback/private webhook targets
    WebhookTimeout       time.Duration // default DefaultWebhookTimeout (10s), applied even to custom clients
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
    Channels []string       `json:"channels"` // "mail", "database", "webhook", "broadcast"
}
```

When `Node` is set (for example a `.lyn` mail component) and `HTML` is empty, it is rendered once with
`lyn.Render`: the mail channel sends it as the HTML part (like `mail.Message.SetNode`), the database
channel stores it as `html` in `data_json`, and the broadcast channel publishes it in the `html` field.

## Example

```go
err := notify.Send(ctx,
    notify.Recipient{UserID: "u1", Email: "ada@example.com"},
    notify.Notification{
        Type:     "order.shipped",
        Title:    "Order shipped",
        Body:     "Tracking #1Z999",
        Channels: []string{"mail", "broadcast"},
    },
)
```

## Webhook SSRF protection

Webhook URLs are often user-supplied, so deliveries only reach public addresses unless `AllowPrivateWebhooks` is set:

- With `HTTPClient == nil` the dispatcher uses `SafeHTTPClient`: every dial is checked **after DNS resolution**
  (defeating DNS rebinding and redirects to internal hosts), environment proxies are ignored, redirects are capped
  at 5 and limited to `http`/`https`.
- Blocked ranges: loopback, RFC 1918 and `fc00::/7` private, link-local (`169.254/16`, `fe80::/10`, incl. cloud
  metadata), unspecified, multicast, CGNAT `100.64/10`, `0/8`, `192.0.0/24`, `198.18/15`, `240/4`, documentation
  and NAT64 addresses embedding a blocked IPv4. Errors wrap `ErrBlockedWebhookAddress`.
- With a caller-supplied `HTTPClient`, the URL host and every redirect target are resolved and checked before the
  request (best effort; there is a DNS time-of-check gap). Prefer wrapping the safe client, e.g.
  `HTTPClient: trace.HTTPClient(notify.SafeHTTPClient(5*time.Second))`.
- Every delivery is bounded by `WebhookTimeout` (default 10s), even when the client has no `Timeout`.

```go
// Local development / tests posting to httptest servers:
notify.Default.AllowPrivateWebhooks = true
```
