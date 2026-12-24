package trace_test

import (
	"bufio"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/src/cache"
	"github.com/lynjsx/lyn-go/src/db"
	"github.com/lynjsx/lyn-go/src/queue"
	"github.com/lynjsx/lyn-go/src/trace"
	"github.com/lynjsx/lyn-go/src/workflow"
)

type traceStubDriver struct {
	mu      sync.Mutex
	failSQL bool
}

var sharedTraceStub = &traceStubDriver{}

func init() {
	sql.Register("lyn_trace_stub", sharedTraceStub)
}

func (d *traceStubDriver) Open(string) (driver.Conn, error) {
	return &traceStubConn{d: d}, nil
}

type traceStubConn struct{ d *traceStubDriver }

func (c *traceStubConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (c *traceStubConn) Close() error                        { return nil }
func (c *traceStubConn) Begin() (driver.Tx, error)           { return &traceStubTx{}, nil }

func (c *traceStubConn) ExecContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Result, error) {
	if q == "SELECT slowly" {
		time.Sleep(20 * time.Millisecond)
	}
	c.d.mu.Lock()
	fail := c.d.failSQL
	c.d.mu.Unlock()
	if fail {
		return nil, errors.New("sql boom")
	}
	return driver.RowsAffected(1), nil
}

func (c *traceStubConn) QueryContext(_ context.Context, _ string, _ []driver.NamedValue) (driver.Rows, error) {
	c.d.mu.Lock()
	fail := c.d.failSQL
	c.d.mu.Unlock()
	if fail {
		return nil, errors.New("sql query boom")
	}
	return &traceEmptyRows{}, nil
}

type traceStubTx struct{}

func (t *traceStubTx) Commit() error   { return nil }
func (t *traceStubTx) Rollback() error { return nil }

type traceEmptyRows struct{}

func (e *traceEmptyRows) Columns() []string           { return []string{"id"} }
func (e *traceEmptyRows) Close() error                { return nil }
func (e *traceEmptyRows) Next(_ []driver.Value) error { return io.EOF }

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestOpenTelemetryMiddlewareTraceparentAndOTLPExport(t *testing.T) {
	trace.ClearRecent()
	var exported atomic.Int32
	var mu sync.Mutex
	var exportedBody string

	otlpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		exportedBody = string(b)
		mu.Unlock()
		exported.Add(1)
		w.WriteHeader(200)
	}))
	defer otlpSrv.Close()

	trace.Configure("shop-api", trace.NewOTLPExporter(otlpSrv.URL, "shop-api", nil))
	defer trace.Configure("lyn-go", nil)

	h := trace.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, child := trace.Start(r.Context(), "db.select_products", trace.Attr("table", "products"))
		child.End()
		w.WriteHeader(200)
	}))

	req := httptest.NewRequest("GET", "/products", nil)
	req.Header.Set("traceparent", "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	tp := w.Header().Get("traceparent")
	if !strings.HasPrefix(tp, "00-4bf92f3577b34da6a3ce929d0e0e4736-") {
		t.Fatalf("expected propagated W3C traceID in traceparent, got %q", tp)
	}

	spans := trace.RecentSpans()
	if len(spans) < 2 {
		t.Fatalf("expected >= 2 spans (server + child), got %d", len(spans))
	}

	// Spans are exported in batches by a background processor; Flush drains it.
	if err := trace.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 30 && exported.Load() == 0; i++ {
		time.Sleep(15 * time.Millisecond)
	}
	mu.Lock()
	body := exportedBody
	mu.Unlock()
	if exported.Load() == 0 || !strings.Contains(body, `"resourceSpans"`) || !strings.Contains(body, `"shop-api"`) {
		t.Fatalf("expected OTLP JSON export, count=%d body=%s", exported.Load(), body)
	}
}

func TestSpanLifecycleContextRingBufferAndMiddlewareErrors(t *testing.T) {
	trace.Configure("lyn-go", nil)
	trace.ClearRecent()

	// FromContext with nil and empty context
	if sp := trace.FromContext(nil); sp != nil {
		t.Fatalf("expected nil span from nil ctx, got %+v", sp)
	}
	if sp := trace.FromContext(context.Background()); sp != nil {
		t.Fatalf("expected nil span from background ctx, got %+v", sp)
	}

	// Start with nil context creates root span
	ctx, root := trace.Start(nil, "root.op", trace.Attr("k", "v"))
	if trace.FromContext(ctx) != root {
		t.Fatal("expected FromContext to return root span")
	}
	root.SetKind("producer")
	root.SetAttr("extra", 123)
	root.RecordError(nil) // nil error is no-op
	root.RecordError(errors.New("root err"))
	tp := root.Traceparent()
	if !strings.HasPrefix(tp, "00-") || !strings.HasSuffix(tp, "-01") {
		t.Fatalf("unexpected traceparent format: %q", tp)
	}
	root.End()
	root.End() // second End is idempotent

	spans := trace.RecentSpans()
	if len(spans) != 1 || spans[0].Status != "error" || spans[0].Error != "root err" || spans[0].Kind != "producer" {
		t.Fatalf("unexpected recorded root span: %+v", spans)
	}

	// Middleware without incoming traceparent and returning HTTP 500
	h := trace.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if trace.FromContext(r.Context()) == nil {
			t.Error("expected active span in middleware request context")
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	req := httptest.NewRequest(http.MethodPost, "/fail", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Header().Get("traceparent") == "" {
		t.Fatal("expected generated traceparent header on response")
	}
	spans = trace.RecentSpans()
	if len(spans) < 2 || spans[0].Status != "error" || spans[0].Error != "HTTP 500" {
		t.Fatalf("expected HTTP 500 error span, got %+v", spans[0])
	}

	// Exceed maxRecentSpans (1000) to exercise ring-buffer truncation.
	trace.ClearRecent()
	for i := 0; i < 1005; i++ {
		_, sp := trace.Start(context.Background(), "bulk")
		sp.End()
	}
	if got := len(trace.RecentSpans()); got != 1000 {
		t.Fatalf("expected RecentSpans capped at 1000, got %d", got)
	}
}

func TestHTTPClientTracePropagationAndErrors(t *testing.T) {
	trace.Configure("lyn-go", nil)
	trace.ClearRecent()

	var gotTP string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotTP = r.Header.Get("traceparent")
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()

	// HTTPClient(nil) uses default client and default transport
	client := trace.HTTPClient(nil)
	ctx, parent := trace.Start(context.Background(), "parent.req")
	defer parent.End()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/items", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("traced HTTPClient request failed: %v", err)
	}
	_ = resp.Body.Close()

	if !strings.HasPrefix(gotTP, "00-"+strings.Split(parent.Traceparent(), "-")[1]+"-") {
		t.Fatalf("expected traceID propagated in outgoing traceparent, got %q (parent %q)", gotTP, parent.Traceparent())
	}

	spans := trace.RecentSpans()
	if len(spans) == 0 || spans[0].Kind != "client" || spans[0].Attributes["http.status_code"] != http.StatusCreated {
		t.Fatalf("unexpected outgoing client span: %+v", spans)
	}

	// HTTPClient with custom Transport returning error
	errClient := trace.HTTPClient(&http.Client{
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("network unreachable")
		}),
	})
	req2, _ := http.NewRequestWithContext(ctx, http.MethodPost, "http://example.invalid/fail", nil)
	if _, err := errClient.Do(req2); err == nil || !strings.Contains(err.Error(), "network unreachable") {
		t.Fatalf("expected network error, got %v", err)
	}
	spans = trace.RecentSpans()
	if len(spans) == 0 || spans[0].Status != "error" || spans[0].Error != "network unreachable" {
		t.Fatalf("expected error client span, got %+v", spans[0])
	}
}

func TestInstrumentAllSubsystems(t *testing.T) {
	trace.Configure("lyn-go", nil)
	trace.ClearRecent()

	// Set up default stub DB BEFORE InstrumentAll so DB hook is wired.
	sharedTraceStub.mu.Lock()
	sharedTraceStub.failSQL = false
	sharedTraceStub.mu.Unlock()
	conn, err := db.Connect("lyn_trace_stub", "mem")
	if err != nil {
		t.Fatal(err)
	}

	trace.InstrumentAll()
	defer trace.UninstrumentAll()

	ctx := context.Background()

	// 1. Cache hook
	cache.Fake()
	if err := cache.PutValue(ctx, "trace-key", "val", time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := cache.GetValue[string](ctx, "trace-key"); err != nil || !ok {
		t.Fatalf("cache get failed: ok=%v err=%v", ok, err)
	}

	// 2. Queue hook
	type traceJob struct{ Msg string }
	queue.UseDriver(queue.NewMemoryDriver())
	queue.Register("trace:test:job", func(_ context.Context, _ traceJob) error {
		return nil
	})
	if _, err := queue.Dispatch(ctx, traceJob{Msg: "hi"}); err != nil {
		t.Fatal(err)
	}
	if ok, err := queue.Default.ProcessNext(ctx, "default"); !ok || err != nil {
		t.Fatalf("queue ProcessNext failed: ok=%v err=%v", ok, err)
	}

	// 3. Workflow hook
	workflow.Register("TraceTestWF", func(wf *workflow.Run, in string) error {
		_, err := workflow.Step(wf, "step-one", func(context.Context) (string, error) {
			return "done:" + in, nil
		})
		return err
	})
	st, err := workflow.Default.Start(ctx, "TraceTestWF", "payload")
	if err != nil || st.Status != workflow.StatusCompleted {
		t.Fatalf("workflow failed: %v %+v", err, st)
	}

	// 4. DB hook (success + error query)
	if _, err := conn.Exec(ctx, "SELECT 1"); err != nil {
		t.Fatal(err)
	}
	sharedTraceStub.mu.Lock()
	sharedTraceStub.failSQL = true
	sharedTraceStub.mu.Unlock()
	_, _ = conn.Exec(ctx, "SELECT fail")
	sharedTraceStub.mu.Lock()
	sharedTraceStub.failSQL = false
	sharedTraceStub.mu.Unlock()

	spans := trace.RecentSpans()
	seen := map[string]bool{}
	seenDBErr := false
	for _, s := range spans {
		seen[s.Name] = true
		if s.Name == "db.query" && s.Status == "error" && s.Error != "" {
			seenDBErr = true
		}
	}
	for _, want := range []string{"cache.put", "cache.get", "queue.job.trace:test:job", "workflow.TraceTestWF.step-one", "db.query"} {
		if !seen[want] {
			t.Fatalf("expected span %q from InstrumentAll, saw %v", want, seen)
		}
	}
	if !seenDBErr {
		t.Fatal("expected db.query span with error status")
	}
}

func TestOTLPExporterAllKindsHeadersAndErrors(t *testing.T) {
	ctx := context.Background()

	// Empty service name falls back to configured global serviceName.
	trace.Configure("fallback-svc", nil)
	defer trace.Configure("lyn-go", nil)

	var gotAuth string
	var gotBody map[string]any
	status := http.StatusOK

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("X-API-Key")
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &gotBody)
		w.WriteHeader(status)
	}))
	defer srv.Close()

	// Empty endpoint or empty spans -> nil (no-op)
	emptyExp := trace.NewOTLPExporter("", "", nil)
	if emptyExp.ServiceName != "fallback-svc" {
		t.Fatalf("expected fallback service name, got %q", emptyExp.ServiceName)
	}
	if err := emptyExp.Export(ctx, []trace.SpanData{{Name: "x"}}); err != nil {
		t.Fatalf("expected nil error for empty endpoint, got %v", err)
	}

	exp := trace.NewOTLPExporter(srv.URL, "", map[string]string{"X-API-Key": "secret-token"})
	if err := exp.Export(ctx, nil); err != nil {
		t.Fatalf("expected nil error for empty spans, got %v", err)
	}

	now := time.Now().UTC()
	allKindSpans := []trace.SpanData{
		{TraceID: "0123456789abcdef0123456789abcdef", SpanID: "0123456789abcdef", Name: "s1", Kind: "server", StartTime: now, EndTime: now, Status: "ok", Attributes: map[string]any{"a": 1}},
		{TraceID: "0123456789abcdef0123456789abcdef", SpanID: "0123456789abcde1", Name: "s2", Kind: "client", StartTime: now, EndTime: now, Status: "error", Error: "boom"},
		{TraceID: "0123456789abcdef0123456789abcdef", SpanID: "0123456789abcde2", Name: "s3", Kind: "producer", StartTime: now, EndTime: now, Status: "ok"},
		{TraceID: "0123456789abcdef0123456789abcdef", SpanID: "0123456789abcde3", Name: "s4", Kind: "consumer", StartTime: now, EndTime: now, Status: "ok"},
		{TraceID: "0123456789abcdef0123456789abcdef", SpanID: "0123456789abcde4", Name: "s5", Kind: "internal", StartTime: now, EndTime: now, Status: "ok"},
	}

	if err := exp.Export(ctx, allKindSpans); err != nil {
		t.Fatalf("expected 200 OTLP export, got %v", err)
	}
	if gotAuth != "secret-token" || gotBody == nil {
		t.Fatalf("expected custom header and JSON payload, auth=%q body=%v", gotAuth, gotBody)
	}

	// Non-2xx status error
	status = http.StatusServiceUnavailable
	if err := exp.Export(ctx, allKindSpans[:1]); err == nil || !strings.Contains(err.Error(), "HTTP 503") {
		t.Fatalf("expected HTTP 503 error, got %v", err)
	}

	// Invalid URL error
	badURLExp := trace.NewOTLPExporter("://invalid", "svc", nil)
	if err := badURLExp.Export(ctx, allKindSpans[:1]); err == nil {
		t.Fatal("expected invalid URL error")
	}

	// Transport error (closed server)
	closedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	closedURL := closedSrv.URL
	closedSrv.Close()
	downExp := trace.NewOTLPExporter(closedURL, "svc", nil)
	if err := downExp.Export(ctx, allKindSpans[:1]); err == nil {
		t.Fatal("expected transport error on closed OTLP server")
	}
}

type mockHijackFlusherWriter struct {
	header   http.Header
	status   int
	flushed  bool
	hijacked bool
	deadline time.Time
}

func (m *mockHijackFlusherWriter) Header() http.Header         { return m.header }
func (m *mockHijackFlusherWriter) Write(p []byte) (int, error) { return len(p), nil }
func (m *mockHijackFlusherWriter) WriteHeader(code int)        { m.status = code }
func (m *mockHijackFlusherWriter) Flush()                      { m.flushed = true }
func (m *mockHijackFlusherWriter) SetWriteDeadline(t time.Time) error {
	m.deadline = t
	return nil
}
func (m *mockHijackFlusherWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	m.hijacked = true
	c1, c2 := net.Pipe()
	_ = c2.Close()
	return c1, bufio.NewReadWriter(bufio.NewReader(c1), bufio.NewWriter(c1)), nil
}

func TestMiddlewareForwardsFlusherHijackerAndResponseController(t *testing.T) {
	trace.Configure("lyn-go", nil)
	trace.ClearRecent()

	// 1. Underlying writer supports Flusher, Hijacker, and SetWriteDeadline (via Unwrap)
	mockW := &mockHijackFlusherWriter{header: make(http.Header)}
	var unwrappedOK bool
	h := trace.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fl, ok := w.(http.Flusher)
		if !ok {
			t.Fatal("expected trace middleware ResponseWriter to implement http.Flusher")
		}
		fl.Flush()

		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Fatal("expected trace middleware ResponseWriter to implement http.Hijacker")
		}
		conn, rw, err := hj.Hijack()
		if err != nil || conn == nil || rw == nil {
			t.Fatalf("expected Hijack to succeed, got conn=%v rw=%v err=%v", conn, rw, err)
		}
		_ = conn.Close()

		// Verify http.NewResponseController works through Unwrap() & forwarding
		rc := http.NewResponseController(w)
		if err := rc.Flush(); err != nil {
			t.Fatalf("ResponseController.Flush failed: %v", err)
		}
		if err := rc.SetWriteDeadline(time.Now().Add(time.Second)); err != nil {
			t.Fatalf("ResponseController.SetWriteDeadline via Unwrap failed: %v", err)
		}
		if u, ok := w.(interface{ Unwrap() http.ResponseWriter }); ok && u.Unwrap() == mockW {
			unwrappedOK = true
		}
	}))

	h.ServeHTTP(mockW, httptest.NewRequest(http.MethodGet, "/_lyn/ws", nil))
	if !mockW.flushed || !mockW.hijacked || mockW.deadline.IsZero() || !unwrappedOK {
		t.Fatalf("expected Flush/Hijack/Unwrap forwarded: flushed=%v hijacked=%v deadline=%v unwrapped=%v",
			mockW.flushed, mockW.hijacked, mockW.deadline, unwrappedOK)
	}

	// 2. Underlying writer without Hijacker (httptest.ResponseRecorder) returns http.ErrNotSupported
	var hijackErr error
	h2 := trace.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rc := http.NewResponseController(w)
		if err := rc.Flush(); err != nil {
			t.Fatalf("expected Flush to succeed on ResponseRecorder, got %v", err)
		}
		_, _, hijackErr = rc.Hijack()
	}))
	rec := httptest.NewRecorder()
	h2.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/_lyn/events", nil))
	if !rec.Flushed {
		t.Fatal("expected ResponseRecorder to be flushed")
	}
	if !errors.Is(hijackErr, http.ErrNotSupported) {
		t.Fatalf("expected http.ErrNotSupported on non-hijacker writer, got %v", hijackErr)
	}
}
