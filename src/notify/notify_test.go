package notify_test

import (
	"bufio"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lyn-framework/lyn-go/lyn"
	"github.com/lyn-framework/lyn-go/src/broadcast"
	"github.com/lyn-framework/lyn-go/src/db"
	"github.com/lyn-framework/lyn-go/src/mail"
	"github.com/lyn-framework/lyn-go/src/notify"
)

type notifyStubDriver struct {
	mu         sync.Mutex
	queries    []string
	lastArgs   []driver.NamedValue
	failInsert bool
}

var sharedNotifyStub = &notifyStubDriver{}

func init() {
	sql.Register("lyn_notify_stub", sharedNotifyStub)
}

func (d *notifyStubDriver) Open(string) (driver.Conn, error) {
	return &notifyStubConn{d: d}, nil
}

type notifyStubConn struct{ d *notifyStubDriver }

func (c *notifyStubConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (c *notifyStubConn) Close() error                        { return nil }
func (c *notifyStubConn) Begin() (driver.Tx, error)           { return &notifyStubTx{}, nil }

func (c *notifyStubConn) ExecContext(_ context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	c.d.mu.Lock()
	c.d.queries = append(c.d.queries, q)
	c.d.lastArgs = args
	fail := c.d.failInsert && strings.HasPrefix(strings.ToUpper(strings.TrimSpace(q)), "INSERT")
	c.d.mu.Unlock()
	if fail {
		return nil, errors.New("stub insert failure")
	}
	return driver.RowsAffected(1), nil
}

func (c *notifyStubConn) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	c.d.mu.Lock()
	c.d.queries = append(c.d.queries, q)
	c.d.mu.Unlock()
	return &notifyEmptyRows{}, nil
}

type notifyStubTx struct{}

func (t *notifyStubTx) Commit() error   { return nil }
func (t *notifyStubTx) Rollback() error { return nil }

type notifyEmptyRows struct{}

func (e *notifyEmptyRows) Columns() []string           { return []string{"id"} }
func (e *notifyEmptyRows) Close() error                { return nil }
func (e *notifyEmptyRows) Next(_ []driver.Value) error { return io.EOF }

type errMailer struct{ err error }

func (e errMailer) Send(_ context.Context, _ mail.Message) error { return e.err }

func TestNotifyDatabaseNoDefaultConnection(t *testing.T) {
	// Must run before any default DB connection is registered.
	d := &notify.Dispatcher{}
	err := d.Send(context.Background(), notify.Recipient{UserID: "u1"}, notify.Notification{
		Type:     "order",
		Title:    "Order",
		Body:     "Created",
		Channels: []string{"database"},
	})
	if err == nil || !strings.Contains(err.Error(), "no db connection") {
		t.Fatalf("expected no db connection error, got %v", err)
	}
}

func TestNotifyMailChannel(t *testing.T) {
	ctx := context.Background()
	fakeMail := mail.Fake()
	defer mail.Fake()

	d := &notify.Dispatcher{}
	// Missing email is skipped cleanly.
	err := d.Send(ctx, notify.Recipient{}, notify.Notification{
		Title:    "Skipped",
		Body:     "No email",
		Channels: []string{"mail"},
	})
	if err != nil {
		t.Fatalf("expected nil when email empty, got %v", err)
	}
	if len(fakeMail.Sent()) != 0 {
		t.Fatalf("expected 0 sent emails, got %d", len(fakeMail.Sent()))
	}

	// Normal mail send via package-level notify.Send.
	err = notify.Send(ctx, notify.Recipient{Email: "ada@lyn.dev"}, notify.Notification{
		Type:     "welcome",
		Title:    "Welcome",
		Body:     "Hello Ada",
		HTML:     "<p>Hello Ada</p>",
		Channels: []string{"mail"},
	})
	if err != nil {
		t.Fatalf("unexpected mail notify error: %v", err)
	}
	sent := fakeMail.Sent()
	if len(sent) != 1 || sent[0].Subject != "Welcome" || sent[0].HTML != "<p>Hello Ada</p>" {
		t.Fatalf("unexpected sent mail: %+v", sent)
	}

	// Mailer error propagation.
	mail.Use(errMailer{err: errors.New("smtp down")})
	err = d.Send(ctx, notify.Recipient{Email: "ada@lyn.dev"}, notify.Notification{
		Title:    "Fail",
		Body:     "Boom",
		Channels: []string{"mail"},
	})
	if err == nil || !strings.Contains(err.Error(), "notify mail: smtp down") {
		t.Fatalf("expected wrapped mail error, got %v", err)
	}
}

func TestNotifyDatabaseChannel(t *testing.T) {
	ctx := context.Background()
	sharedNotifyStub.mu.Lock()
	sharedNotifyStub.queries = nil
	sharedNotifyStub.failInsert = false
	sharedNotifyStub.mu.Unlock()

	conn, err := db.Connect("lyn_notify_stub", "mem", "notify_named")
	if err != nil {
		t.Fatal(err)
	}
	d := &notify.Dispatcher{DB: conn}
	notif := notify.Notification{
		Type:     "invoice.paid",
		Title:    "Invoice Paid",
		Body:     "Paid $42",
		Data:     map[string]any{"amount": 42},
		Channels: []string{"database"},
	}

	if err := d.Send(ctx, notify.Recipient{UserID: "user-1"}, notif); err != nil {
		t.Fatalf("first database notify failed: %v", err)
	}
	// Second send should skip CreateTable via onceDB.
	if err := d.Send(ctx, notify.Recipient{UserID: "user-2"}, notif); err != nil {
		t.Fatalf("second database notify failed: %v", err)
	}

	sharedNotifyStub.mu.Lock()
	queries := append([]string(nil), sharedNotifyStub.queries...)
	sharedNotifyStub.mu.Unlock()

	createCount, insertCount := 0, 0
	for _, q := range queries {
		up := strings.ToUpper(strings.TrimSpace(q))
		if strings.HasPrefix(up, "CREATE TABLE") {
			createCount++
		}
		if strings.HasPrefix(up, "INSERT INTO") {
			insertCount++
		}
	}
	if createCount != 1 || insertCount != 2 {
		t.Fatalf("expected 1 CREATE TABLE and 2 INSERTs, got create=%d insert=%d queries=%v", createCount, insertCount, queries)
	}

	// Insert error propagation.
	sharedNotifyStub.mu.Lock()
	sharedNotifyStub.failInsert = true
	sharedNotifyStub.mu.Unlock()
	defer func() {
		sharedNotifyStub.mu.Lock()
		sharedNotifyStub.failInsert = false
		sharedNotifyStub.mu.Unlock()
	}()
	err = d.Send(ctx, notify.Recipient{UserID: "user-3"}, notif)
	if err == nil || !strings.Contains(err.Error(), "notify database:") {
		t.Fatalf("expected wrapped database error, got %v", err)
	}
}

func TestNotifyWebhookAndSlackChannels(t *testing.T) {
	ctx := context.Background()

	var mu sync.Mutex
	var gotPayloads []map[string]any
	var gotContentTypes []string
	statusCode := http.StatusOK

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var m map[string]any
		_ = json.Unmarshal(body, &m)
		mu.Lock()
		gotPayloads = append(gotPayloads, m)
		gotContentTypes = append(gotContentTypes, r.Header.Get("Content-Type"))
		code := statusCode
		mu.Unlock()
		w.WriteHeader(code)
	}))
	defer srv.Close()

	// Empty WebhookURL skipped cleanly.
	d := &notify.Dispatcher{AllowPrivateWebhooks: true} // HTTPClient == nil exercises the built-in client
	if err := d.Send(ctx, notify.Recipient{}, notify.Notification{
		Title:    "Skip",
		Body:     "No URL",
		Channels: []string{"webhook", "slack"},
	}); err != nil {
		t.Fatalf("expected empty webhook URL to skip, got %v", err)
	}

	// Valid webhook & slack channels.
	err := d.Send(ctx, notify.Recipient{WebhookURL: srv.URL}, notify.Notification{
		Type:     "alert",
		Title:    "Deploy",
		Body:     "v1.2 live",
		Data:     map[string]any{"env": "prod"},
		Channels: []string{"webhook", "slack"},
	})
	if err != nil {
		t.Fatalf("expected webhook/slack success, got %v", err)
	}

	mu.Lock()
	if len(gotPayloads) != 2 || gotContentTypes[0] != "application/json" || gotPayloads[0]["title"] != "Deploy" {
		mu.Unlock()
		t.Fatalf("unexpected webhook payloads: %+v %v", gotPayloads, gotContentTypes)
	}
	statusCode = http.StatusBadGateway
	mu.Unlock()

	// Non-2xx status error.
	dWithClient := &notify.Dispatcher{HTTPClient: srv.Client(), AllowPrivateWebhooks: true}
	err = dWithClient.Send(ctx, notify.Recipient{WebhookURL: srv.URL}, notify.Notification{
		Title:    "Deploy",
		Body:     "fail",
		Channels: []string{"webhook"},
	})
	if err == nil || !strings.Contains(err.Error(), "HTTP 502") {
		t.Fatalf("expected HTTP 502 error, got %v", err)
	}

	// Malformed URL error from http.NewRequestWithContext.
	err = dWithClient.Send(ctx, notify.Recipient{WebhookURL: "://invalid-url"}, notify.Notification{
		Title:    "BadURL",
		Channels: []string{"webhook"},
	})
	if err == nil {
		t.Fatal("expected invalid URL error")
	}

	// Transport/network error on closed server.
	closedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	closedURL := closedSrv.URL
	closedSrv.Close()
	err = dWithClient.Send(ctx, notify.Recipient{WebhookURL: closedURL}, notify.Notification{
		Title:    "Closed",
		Channels: []string{"webhook"},
	})
	if err == nil || !strings.Contains(err.Error(), "notify webhook:") {
		t.Fatalf("expected wrapped transport error, got %v", err)
	}
}

func TestNotifyBroadcastAndUnknownPartialChannels(t *testing.T) {
	ctx := context.Background()

	// Test broadcast on custom Hub with explicit channel via SSE listener.
	hub := broadcast.NewHub()
	srv := httptest.NewServer(hub)
	defer srv.Close()

	reqCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	req, _ := http.NewRequestWithContext(reqCtx, http.MethodGet, srv.URL+"?channel=alerts", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	rd := bufio.NewReader(resp.Body)
	// Read initial ": connected\n\n"
	if _, err := rd.ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	if _, err := rd.ReadString('\n'); err != nil {
		t.Fatal(err)
	}

	d := &notify.Dispatcher{Hub: hub}
	if err := d.Send(ctx, notify.Recipient{Channel: "alerts"}, notify.Notification{
		Type:     "ping",
		Title:    "Hello",
		Body:     "World",
		Channels: []string{"unknown-channel", "broadcast"},
	}); err != nil {
		t.Fatalf("broadcast notify failed: %v", err)
	}

	lineCh := make(chan string, 1)
	go func() {
		l, _ := rd.ReadString('\n')
		lineCh <- l
	}()
	select {
	case line := <-lineCh:
		if !strings.Contains(line, `"event":"notification"`) || !strings.Contains(line, `"title":"Hello"`) {
			t.Fatalf("unexpected broadcast SSE payload: %q", line)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for broadcast SSE notification")
	}

	// Broadcast with nil Hub (uses broadcast.Default) and UserID fallback ("private-user.<id>"),
	// plus empty Channel & UserID (no-op).
	dNilHub := &notify.Dispatcher{}
	if err := dNilHub.Send(ctx, notify.Recipient{UserID: "u99"}, notify.Notification{
		Title:    "Private",
		Channels: []string{"broadcast"},
	}); err != nil {
		t.Fatalf("default hub broadcast failed: %v", err)
	}
	if err := dNilHub.Send(ctx, notify.Recipient{}, notify.Notification{
		Title:    "NoTarget",
		Channels: []string{"broadcast"},
	}); err != nil {
		t.Fatalf("empty broadcast recipient failed: %v", err)
	}

	// Partial channel failure stops at failing channel and does not execute later channels.
	fakeMail := mail.Fake()
	defer mail.Fake()
	err = d.Send(ctx, notify.Recipient{
		Email:      "after@lyn.dev",
		WebhookURL: "://bad-url",
	}, notify.Notification{
		Title:    "Partial",
		Channels: []string{"unknown", "webhook", "mail"},
	})
	if err == nil {
		t.Fatal("expected webhook failure in partial multi-channel send")
	}
	if len(fakeMail.Sent()) != 0 {
		t.Fatal("mail channel after failed webhook channel should not have been sent")
	}
}

func TestNotifyNodeRenderedForMailAndDatabase(t *testing.T) {
	ctx := context.Background()
	fakeMail := mail.Fake()
	defer mail.Fake()
	conn, err := db.Connect("lyn_notify_stub", "mem", "notify_node")
	if err != nil {
		t.Fatal(err)
	}
	node := lyn.Element("p", nil, lyn.Text("Hi <Ada>"))
	want := lyn.Render(node)
	d := &notify.Dispatcher{DB: conn}
	n := notify.Notification{Type: "t", Title: "Node", Body: "plain", Node: node, Channels: []string{"mail", "database"}}
	if err := d.Send(ctx, notify.Recipient{UserID: "u", Email: "ada@lyn.dev"}, n); err != nil {
		t.Fatal(err)
	}
	sent := fakeMail.Sent()
	if len(sent) != 1 || sent[0].HTML != want || !strings.Contains(want, "&lt;Ada&gt;") {
		t.Fatalf("mail HTML = %+v, want %q", sent, want)
	}
	sharedNotifyStub.mu.Lock()
	args := sharedNotifyStub.lastArgs
	sharedNotifyStub.mu.Unlock()
	found := false
	for _, a := range args {
		if s, ok := a.Value.(string); ok && strings.HasPrefix(s, "{") {
			var m map[string]any
			_ = json.Unmarshal([]byte(s), &m)
			found = m["html"] == want
		}
	}
	if !found {
		t.Fatalf("database payload lacks rendered html: %v", args)
	}
	// Explicit HTML wins over Node; Node is never serialised.
	n.HTML = "<b>explicit</b>"
	n.Channels = []string{"mail"}
	if err := d.Send(ctx, notify.Recipient{Email: "ada@lyn.dev"}, n); err != nil {
		t.Fatal(err)
	}
	if got := fakeMail.Sent()[1].HTML; got != "<b>explicit</b>" {
		t.Fatalf("explicit HTML overridden: %q", got)
	}
	if b, _ := json.Marshal(n); strings.Contains(string(b), "Ada") {
		t.Fatalf("Node leaked into JSON: %s", b)
	}
}
