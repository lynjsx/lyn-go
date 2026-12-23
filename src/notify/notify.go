package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/lynjsx/lyn-go/internal/owntable"
	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/broadcast"
	"github.com/lynjsx/lyn-go/src/db"
	"github.com/lynjsx/lyn-go/src/mail"
)

// Recipient identifies who receives a Notification across channels.
type Recipient struct {
	UserID     string
	Email      string
	WebhookURL string
	Channel    string // Broadcast channel name (defaults to "private-user.<UserID>")
}

// Notification represents a multi-channel notification payload.
type Notification struct {
	Type  string `json:"type"`
	Title string `json:"title"`
	Body  string `json:"body"`
	HTML  string `json:"html,omitempty"`
	// Node is an optional component body (e.g. a `.lyn` mail template) rendered to HTML when HTML is
	// empty: the mail channel sends it as the HTML part, and the database/broadcast channels store or
	// publish the rendered HTML string.
	Node     lyn.Node       `json:"-"`
	Data     map[string]any `json:"data,omitempty"`
	Channels []string       `json:"channels"` // "mail", "database", "webhook", "broadcast"
}

// Dispatcher sends notifications across configured channels.
//
// Webhook deliveries are SSRF-hardened by default: with HTTPClient == nil a SafeHTTPClient is used
// (every dial is checked after DNS resolution, redirects re-validated and capped, env proxies ignored).
// With a caller-supplied HTTPClient the URL and every redirect target are resolved and checked before
// the request (best effort: prefer HTTPClient: SafeHTTPClient(...) or a transport wrapping it).
// Every delivery is bounded by WebhookTimeout (default 10s) even when the client has no timeout.
type Dispatcher struct {
	DB         *db.Connection
	HTTPClient *http.Client
	Hub        *broadcast.Hub

	// AllowPrivateWebhooks disables the public-address check so webhooks may target loopback,
	// private, link-local or CGNAT hosts (local development and tests only).
	AllowPrivateWebhooks bool
	// WebhookTimeout bounds each webhook delivery (default DefaultWebhookTimeout).
	WebhookTimeout time.Duration

	own        owntable.Table
	clientOnce sync.Once
	safeClient *http.Client
}

// Default is the package-level Dispatcher used by Send (SSRF-safe webhook client).
var Default = &Dispatcher{
	Hub: broadcast.Default,
}

// Send dispatches n to r across every channel listed in n.Channels.
func Send(ctx context.Context, r Recipient, n Notification) error {
	return Default.Send(ctx, r, n)
}

func (d *Dispatcher) Send(ctx context.Context, r Recipient, n Notification) error {
	if n.HTML == "" && n.Node != nil {
		n.HTML = lyn.Render(n.Node)
	}
	for _, ch := range n.Channels {
		switch ch {
		case "mail":
			if r.Email == "" {
				continue
			}
			msg := mail.New().AddTo(r.Email).SetSubject(n.Title).SetText(n.Body).SetHTML(n.HTML)
			if err := msg.Send(ctx); err != nil {
				return fmt.Errorf("notify mail: %w", err)
			}

		case "database":
			conn := d.DB
			if conn == nil {
				conn = db.Default()
			}
			if conn == nil {
				return fmt.Errorf("notify database: no db connection")
			}
			stored := map[string]any{"body": n.Body, "data": n.Data}
			if n.HTML != "" {
				stored["html"] = n.HTML
			}
			payload, _ := json.Marshal(stored)
			err := d.own.Use(ctx, conn, "_lyn_notifications", func(missing bool) error {
				if !missing {
					return nil
				}
				return conn.CreateTable(ctx, "_lyn_notifications", func(t *db.TableBlueprint) {
					t.ID()
					t.String("user_id")
					t.String("type")
					t.String("title")
					t.Text("data_json")
					t.Timestamp("read_at").SetNullable()
					t.Timestamp("created_at")
				})
			}, func() error {
				_, err := conn.Table("_lyn_notifications").Insert(ctx, map[string]any{
					"user_id":    r.UserID,
					"type":       n.Type,
					"title":      n.Title,
					"data_json":  string(payload),
					"created_at": time.Now().UTC().Format(time.RFC3339),
				})
				return err
			})
			if err != nil {
				return fmt.Errorf("notify database: %w", err)
			}

		case "webhook", "slack":
			if r.WebhookURL == "" {
				continue
			}
			body, _ := json.Marshal(map[string]any{
				"text":  fmt.Sprintf("*%s*\n%s", n.Title, n.Body),
				"type":  n.Type,
				"title": n.Title,
				"body":  n.Body,
				"data":  n.Data,
			})
			if err := d.postWebhook(ctx, r.WebhookURL, body); err != nil {
				return err
			}

		case "broadcast":
			hub := d.Hub
			if hub == nil {
				hub = broadcast.Default
			}
			chName := r.Channel
			if chName == "" && r.UserID != "" {
				chName = "private-user." + r.UserID
			}
			if chName != "" {
				hub.Publish(chName, "notification", n)
			}
		}
	}
	return nil
}

func (d *Dispatcher) webhookTimeout() time.Duration {
	if d.WebhookTimeout > 0 {
		return d.WebhookTimeout
	}
	return DefaultWebhookTimeout
}

func (d *Dispatcher) postWebhook(ctx context.Context, rawURL string, body []byte) error {
	ctx, cancel := context.WithTimeout(ctx, d.webhookTimeout())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("notify webhook: invalid URL: %w", withoutURL(err))
	}
	if err := checkScheme(req.URL); err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")

	client := d.HTTPClient
	switch {
	case client == nil && d.AllowPrivateWebhooks:
		client = &http.Client{Timeout: d.webhookTimeout(), CheckRedirect: checkRedirect(false)}
	case client == nil:
		d.clientOnce.Do(func() { d.safeClient = SafeHTTPClient(d.webhookTimeout()) })
		client = d.safeClient
	case !d.AllowPrivateWebhooks:
		if err := preflightHost(ctx, req.URL); err != nil {
			return err
		}
		cp := *client
		userCheck := client.CheckRedirect
		guard := checkRedirect(true)
		cp.CheckRedirect = func(r *http.Request, via []*http.Request) error {
			if err := guard(r, via); err != nil {
				return err
			}
			if userCheck != nil {
				return userCheck(r, via)
			}
			return nil
		}
		client = &cp
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("notify webhook: %w", withoutURL(err))
	}
	_ = resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("notify webhook returned HTTP %d", resp.StatusCode)
	}
	return nil
}
