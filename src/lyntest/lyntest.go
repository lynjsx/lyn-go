package lyntest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
	"github.com/lynjsx/lyn-go/src/cache"
	"github.com/lynjsx/lyn-go/src/db"
	"github.com/lynjsx/lyn-go/src/events"
	"github.com/lynjsx/lyn-go/src/mail"
	"github.com/lynjsx/lyn-go/src/queue"
	"github.com/lynjsx/lyn-go/src/storage"
	"github.com/lynjsx/lyn-go/src/workflow"
)

const liveStreamTimeout = 50 * time.Millisecond

// Client is an idiomatic Laravel Go-style feature test client wrapping an http.Handler (e.g. *lyn.App).
type Client struct {
	t       testing.TB
	handler http.Handler
	headers http.Header
	cookies []*http.Cookie
	authMgr *auth.Manager
	token   string
}

// New creates a feature test Client for handler.
func New(t testing.TB, handler http.Handler) *Client {
	t.Helper()
	return &Client{
		t:       t,
		handler: handler,
		headers: make(http.Header),
		authMgr: auth.Default,
	}
}

// WithAuthManager binds a custom auth.Manager used by ActingAs.
func (c *Client) WithAuthManager(m *auth.Manager) *Client {
	c.authMgr = m
	return c
}

// ActingAs authenticates subsequent requests as user u using a signed stateless Bearer token.
func (c *Client) ActingAs(u *auth.User) *Client {
	c.t.Helper()
	tok, err := c.authMgr.IssueToken(u, time.Hour)
	if err != nil {
		c.t.Fatalf("lyntest.ActingAs failed: %v", err)
	}
	c.token = tok
	return c
}

// Guest clears any authenticated Bearer token set by ActingAs.
func (c *Client) Guest() *Client {
	c.token = ""
	return c
}

// WithHeader attaches a header to subsequent requests.
func (c *Client) WithHeader(k, v string) *Client {
	c.headers.Set(k, v)
	return c
}

// WithCookie attaches an HTTP cookie to subsequent requests.
func (c *Client) WithCookie(cookie *http.Cookie) *Client {
	if cookie != nil {
		c.cookies = append(c.cookies, cookie)
	}
	return c
}

// Get sends a GET request.
func (c *Client) Get(path string) *Response {
	c.t.Helper()
	return c.do(http.MethodGet, path, nil, "")
}

// PostJSON sends a POST request with a JSON-encoded body.
func (c *Client) PostJSON(path string, body any) *Response {
	c.t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		c.t.Fatalf("PostJSON marshal failed: %v", err)
	}
	return c.do(http.MethodPost, path, b, "application/json")
}

// PutJSON sends a PUT request with a JSON-encoded body.
func (c *Client) PutJSON(path string, body any) *Response {
	c.t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		c.t.Fatalf("PutJSON marshal failed: %v", err)
	}
	return c.do(http.MethodPut, path, b, "application/json")
}

// Delete sends a DELETE request.
func (c *Client) Delete(path string) *Response {
	c.t.Helper()
	return c.do(http.MethodDelete, path, nil, "")
}

var quoteEscaper = strings.NewReplacer("\\", "\\\\", `"`, `\"`)

// PostMultipart encodes an RFC 7578 multipart/form-data request containing files and form fields,
// attaches configured auth/headers/cookies, and dispatches POST to handler.
func (c *Client) PostMultipart(path string, files map[string]*lyn.UploadedFile, fields map[string]string) *Response {
	c.t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)

	fieldKeys := make([]string, 0, len(fields))
	for k := range fields {
		fieldKeys = append(fieldKeys, k)
	}
	sort.Strings(fieldKeys)
	for _, k := range fieldKeys {
		_ = mw.WriteField(k, fields[k])
	}

	fileKeys := make([]string, 0, len(files))
	for k := range files {
		fileKeys = append(fileKeys, k)
	}
	sort.Strings(fileKeys)
	for _, field := range fileKeys {
		f := files[field]
		if f == nil {
			continue
		}
		filename := f.Name
		if filename == "" {
			filename = "upload.bin"
		}
		mimeType := f.MIME
		if strings.TrimSpace(mimeType) == "" {
			mimeType = "application/octet-stream"
		}
		h := make(textproto.MIMEHeader)
		h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="%s"; filename="%s"`, quoteEscaper.Replace(field), quoteEscaper.Replace(filename)))
		h.Set("Content-Type", mimeType)
		part, _ := mw.CreatePart(h)
		// Open works for in-memory files and for files spooled to disk (Data == nil).
		if r, err := f.Open(); err == nil {
			_, _ = io.Copy(part, r)
			_ = r.Close()
		}
	}
	_ = mw.Close()

	return c.do(http.MethodPost, path, buf.Bytes(), mw.FormDataContentType())
}

// Live queries GET /_lyn/live for the given channels in JSON cursor-poll or SSE stream mode.
// When stream is true, Accept: text/event-stream is sent with a short cancellable timeout context
// so SSE handlers flush initial events and return without hanging tests.
func (c *Client) Live(channels []string, since int64, stream bool) *Response {
	c.t.Helper()
	qs := "channels=" + url.QueryEscape(strings.Join(channels, ",")) + "&since=" + strconv.FormatInt(since, 10)
	if stream {
		qs += "&stream=1"
	}
	req := httptest.NewRequest(http.MethodGet, "http://example.test/_lyn/live?"+qs, nil)
	req.Host = "example.test"
	c.applyHeaders(req)
	if stream {
		req.Header.Set("Accept", "text/event-stream")
		ctx, cancel := context.WithTimeout(req.Context(), liveStreamTimeout)
		defer cancel()
		req = req.WithContext(ctx)
	}
	w := httptest.NewRecorder()
	c.handler.ServeHTTP(w, req)
	return &Response{t: c.t, Rec: w}
}

// RPC invokes a Lyn server function at POST /_lyn/rpc with X-Lyn-Rpc: 1.
func (c *Client) RPC(fn string, args any) *Response {
	c.t.Helper()
	b, err := json.Marshal(map[string]any{"fn": fn, "args": args})
	if err != nil {
		c.t.Fatalf("RPC marshal failed: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "http://example.test/_lyn/rpc", bytes.NewReader(b))
	req.Host = "example.test"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Lyn-Rpc", "1")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("Origin", "http://example.test")
	c.applyHeaders(req)
	w := httptest.NewRecorder()
	c.handler.ServeHTTP(w, req)
	return &Response{t: c.t, Rec: w}
}

func (c *Client) do(method, path string, body []byte, contentType string) *Response {
	c.t.Helper()
	var req *http.Request
	if body != nil {
		req = httptest.NewRequest(method, "http://example.test"+path, bytes.NewReader(body))
	} else {
		req = httptest.NewRequest(method, "http://example.test"+path, nil)
	}
	req.Host = "example.test"
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	c.applyHeaders(req)
	w := httptest.NewRecorder()
	c.handler.ServeHTTP(w, req)
	return &Response{t: c.t, Rec: w}
}

func (c *Client) applyHeaders(req *http.Request) {
	for k, vals := range c.headers {
		for _, v := range vals {
			req.Header.Add(k, v)
		}
	}
	for _, ck := range c.cookies {
		req.AddCookie(ck)
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
}

// -----------------------------------------------------------------------------
// Fluent Response Assertions

type Response struct {
	t   testing.TB
	Rec *httptest.ResponseRecorder
}

func (r *Response) BodyString() string { return r.Rec.Body.String() }

func (r *Response) AssertStatus(code int) *Response {
	r.t.Helper()
	if r.Rec.Code != code {
		r.t.Fatalf("expected HTTP %d, got %d\nbody: %s", code, r.Rec.Code, r.BodyString())
	}
	return r
}

func (r *Response) AssertOK() *Response        { return r.AssertStatus(http.StatusOK) }
func (r *Response) AssertNotFound() *Response  { return r.AssertStatus(http.StatusNotFound) }
func (r *Response) AssertForbidden() *Response { return r.AssertStatus(http.StatusForbidden) }

func (r *Response) AssertRedirect(location string) *Response {
	r.t.Helper()
	if r.Rec.Code < 300 || r.Rec.Code >= 400 {
		r.t.Fatalf("expected 3xx redirect, got %d", r.Rec.Code)
	}
	if got := r.Rec.Header().Get("Location"); location != "" && got != location {
		r.t.Fatalf("expected Location %q, got %q", location, got)
	}
	return r
}

func (r *Response) AssertSee(substr string) *Response {
	r.t.Helper()
	if !strings.Contains(r.BodyString(), substr) {
		r.t.Fatalf("expected response body to contain %q, got:\n%s", substr, r.BodyString())
	}
	return r
}

func (r *Response) AssertDontSee(substr string) *Response {
	r.t.Helper()
	if strings.Contains(r.BodyString(), substr) {
		r.t.Fatalf("expected response body NOT to contain %q", substr)
	}
	return r
}

func (r *Response) AssertHeader(key, want string) *Response {
	r.t.Helper()
	if got := r.Rec.Header().Get(key); got != want {
		r.t.Fatalf("expected header %s=%q, got %q", key, want, got)
	}
	return r
}

func (r *Response) AssertHeaderContains(key, substr string) *Response {
	r.t.Helper()
	got := r.Rec.Header().Get(key)
	if !strings.Contains(got, substr) {
		r.t.Fatalf("expected header %s to contain %q, got %q", key, substr, got)
	}
	return r
}

func (r *Response) AssertJSON(key string, want any) *Response {
	r.t.Helper()
	var m map[string]any
	if err := json.Unmarshal(r.Rec.Body.Bytes(), &m); err != nil {
		r.t.Fatalf("expected JSON body, decode failed: %v\nbody: %s", err, r.BodyString())
	}
	if fmt.Sprint(m[key]) != fmt.Sprint(want) {
		r.t.Fatalf("expected JSON[%q]=%v, got %v (full: %s)", key, want, m[key], r.BodyString())
	}
	return r
}

func (r *Response) AssertRPCOk() *Response {
	r.t.Helper()
	r.AssertOK()
	return r.AssertJSON("ok", true)
}

func (r *Response) AssertRPCResult(want any) *Response {
	r.t.Helper()
	r.AssertOK()
	return r.AssertJSON("ok", true).AssertJSON("result", want)
}

func (r *Response) AssertValidationError(field string) *Response {
	r.t.Helper()
	r.AssertStatus(http.StatusUnprocessableEntity)
	var m map[string]any
	if err := json.Unmarshal(r.Rec.Body.Bytes(), &m); err != nil {
		r.t.Fatalf("expected JSON 422 body: %v", err)
	}
	data, _ := m["data"].(map[string]any)
	errs, _ := data["errors"].(map[string]any)
	if _, ok := errs[field]; !ok {
		r.t.Fatalf("expected validation error on field %q, got: %s", field, r.BodyString())
	}
	return r
}

// -----------------------------------------------------------------------------
// Subsystem Fakes & RefreshDatabase (matching Laravel Go's laraveltest helpers)

// Fakes bundles isolated in-memory test fakes for Cache, Queue, Mail, Storage, Events, and Workflow.
type Fakes struct {
	Cache    *cache.MemoryStore
	Queue    *queue.Manager
	Mail     *mail.MemoryMailer
	Storage  *storage.MemoryDisk
	Events   *events.Bus
	Workflow *workflow.Engine
}

// FakeAll isolates all stateful subsystems into fresh in-memory fakes for the duration of t.
func FakeAll(t testing.TB) *Fakes {
	t.Helper()
	prevCache := cache.Default()
	prevMail := mail.Default()
	prevDisk := storage.Default()
	prevQueueDrv := queue.Default.Driver()

	f := &Fakes{
		Cache:    cache.Fake(),
		Queue:    queue.Fake(),
		Mail:     mail.Fake(),
		Storage:  storage.Fake(),
		Events:   events.Fake(),
		Workflow: workflow.NewEngine(workflow.NewMemoryJournal()),
	}

	t.Cleanup(func() {
		cache.Use(prevCache)
		mail.Use(prevMail)
		storage.RegisterDisk("default", prevDisk)
		queue.UseDriver(prevQueueDrv)
		events.Default.Reset()
	})
	return f
}

// RefreshDatabase applies all migrations before the test and rolls them back on cleanup.
func RefreshDatabase(t testing.TB, migrator *db.Migrator) {
	t.Helper()
	ctx := context.Background()
	ran, err := migrator.Migrate(ctx)
	if err != nil {
		t.Fatalf("RefreshDatabase migrate failed: %v", err)
	}
	t.Cleanup(func() {
		if len(ran) > 0 {
			_, _ = migrator.Rollback(context.Background(), 1)
		}
	})
}
