package trace_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lyn-framework/lyn-go/src/db"
	"github.com/lyn-framework/lyn-go/src/trace"
)

// Finding 16a: outgoing client spans must not carry credentials.
func TestHTTPClientSpanRedactsCredentials(t *testing.T) {
	trace.Configure("lyn-go", nil)
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	trace.ClearRecent()
	u := strings.Replace(srv.URL, "http://", "http://svc:s3cretPW@", 1) + "/v1/items?api_key=SECRET123&page=2#frag"
	resp, err := trace.HTTPClient(nil).Get(u)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	spans := trace.RecentSpans()
	if len(spans) == 0 {
		t.Fatal("no client span recorded")
	}
	full, _ := spans[0].Attributes["url.full"].(string)
	for _, secret := range []string{"s3cretPW", "SECRET123", "svc@", "frag"} {
		if strings.Contains(full, secret) {
			t.Fatalf("url.full leaks %q: %s", secret, full)
		}
	}
	if !strings.Contains(full, "/v1/items?") || !strings.Contains(full, "api_key=REDACTED") || !strings.Contains(full, "page=REDACTED") {
		t.Fatalf("unexpected redacted url: %s", full)
	}
}

func TestRedactURL(t *testing.T) {
	if trace.RedactURL(nil) != "" {
		t.Fatal("nil URL")
	}
	for in, want := range map[string]string{
		"https://u:p@h/x":        "https://h/x",
		"https://h/x?":           "https://h/x",
		"https://h/x?a=1&a=2":    "https://h/x?a=REDACTED",
		"https://h/x?%zz=bad":    "https://h/x?REDACTED",
		"https://h/x?&":          "https://h/x?REDACTED",
		"https://h/path#section": "https://h/path",
	} {
		u, err := url.Parse(in)
		if err != nil {
			t.Fatal(err)
		}
		if got := trace.RedactURL(u); got != want {
			t.Errorf("RedactURL(%q) = %q, want %q", in, got, want)
		}
	}
}

type countingExporter struct {
	mu      sync.Mutex
	calls   int
	spans   int
	block   chan struct{}
	fail    bool
	doPanic bool
}

func (c *countingExporter) Export(ctx context.Context, spans []trace.SpanData) error {
	if c.block != nil {
		select {
		case <-c.block:
		case <-ctx.Done():
		}
	}
	c.mu.Lock()
	c.calls++
	c.spans += len(spans)
	c.mu.Unlock()
	if c.doPanic {
		panic("exporter bug")
	}
	if c.fail {
		return errors.New("collector down")
	}
	return nil
}

func (c *countingExporter) counts() (int, int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls, c.spans
}

func endSpans(n int) {
	for i := 0; i < n; i++ {
		_, sp := trace.Start(context.Background(), "s")
		sp.End()
	}
}

// Finding 16b: spans are exported in bounded batches by one goroutine, not one POST per span.
func TestBatchExporterBatchesFlushesAndShutsDown(t *testing.T) {
	exp := &countingExporter{}
	trace.ConfigureBatch("svc", exp, trace.BatchConfig{MaxQueue: 1000, MaxBatch: 100, Interval: time.Hour})
	defer trace.Configure("lyn-go", nil)
	endSpans(250)
	if err := trace.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	calls, spans := exp.counts()
	if spans != 250 || calls > 3 || calls < 3 {
		t.Fatalf("want 250 spans in 3 batches, got %d spans in %d calls", spans, calls)
	}

	// Periodic flush without an explicit Flush.
	trace.ConfigureBatch("svc", exp, trace.BatchConfig{Interval: 10 * time.Millisecond})
	endSpans(1)
	for i := 0; i < 200; i++ {
		if _, s := exp.counts(); s == 251 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, s := exp.counts(); s != 251 {
		t.Fatalf("periodic flush did not export, spans=%d", s)
	}

	// Shutdown drains what is left and detaches the exporter.
	trace.ConfigureBatch("svc", exp, trace.BatchConfig{Interval: time.Hour})
	endSpans(5)
	if err := trace.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, s := exp.counts(); s != 256 {
		t.Fatalf("Shutdown must drain the queue, spans=%d", s)
	}
	endSpans(3) // no exporter: only recorded locally
	if err := trace.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := trace.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, s := exp.counts(); s != 256 {
		t.Fatalf("spans exported after Shutdown: %d", s)
	}
}

func TestBatchExporterDropsWhenFullAndSurvivesExporterFailures(t *testing.T) {
	block := make(chan struct{})
	exp := &countingExporter{block: block}
	trace.ConfigureBatch("svc", exp, trace.BatchConfig{MaxQueue: 10, MaxBatch: 20, Interval: time.Hour, ExportTimeout: time.Minute})
	defer trace.Configure("lyn-go", nil)
	before := trace.DroppedSpans()

	endSpans(10) // fills the queue and kicks an export that blocks
	for i := 0; i < 200; i++ {
		if c, _ := exp.counts(); c == 0 {
			time.Sleep(2 * time.Millisecond)
		}
	}
	endSpans(10) // exporter is stuck; queue holds at most 10 more
	start := time.Now()
	endSpans(25)
	if time.Since(start) > time.Second {
		t.Fatal("End must never block on a slow exporter")
	}
	if d := trace.DroppedSpans() - before; d < 25 {
		t.Fatalf("expected >= 25 dropped spans, got %d", d)
	}

	// Flush/Shutdown honour ctx while the exporter is stuck.
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := trace.Flush(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Flush must time out while exporter blocks, got %v", err)
	}
	ctx2, cancel2 := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel2()
	if err := trace.Shutdown(ctx2); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Shutdown must time out while exporter blocks, got %v", err)
	}
	close(block)

	// Failing and panicking exporters are counted, never crash the process.
	errsBefore := trace.ExportErrors()
	failing := &countingExporter{fail: true}
	trace.ConfigureBatch("svc", failing, trace.BatchConfig{Interval: time.Hour})
	endSpans(1)
	_ = trace.Flush(context.Background())
	panicking := &countingExporter{doPanic: true}
	trace.ConfigureBatch("svc", panicking, trace.BatchConfig{MaxQueue: 1, MaxBatch: 5, Interval: time.Hour})
	endSpans(1)
	_ = trace.Flush(context.Background())
	if trace.ExportErrors()-errsBefore != 2 {
		t.Fatalf("expected 2 export errors, got %d", trace.ExportErrors()-errsBefore)
	}

	trace.Configure("lyn-go", nil)
}

// InstrumentAll's DB hook coexists with other query hooks (Studio) and is not duplicated.
func TestInstrumentAllUsesAdditiveQueryHook(t *testing.T) {
	trace.Configure("lyn-go", nil)
	conn, err := db.Connect("lyn_trace_stub", "mem")
	if err != nil {
		t.Fatal(err)
	}
	var studio atomic.Int32
	conn.OnQuery(func(db.QueryLogEntry) { studio.Add(1) })
	defer conn.OnQuery(nil)
	trace.InstrumentAll()
	trace.InstrumentAll()
	defer trace.UninstrumentAll()

	trace.ClearRecent()
	if _, err := conn.Exec(context.Background(), "SELECT ?", "hunter2"); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, sp := range trace.RecentSpans() {
		if sp.Name == "db.query" {
			n++
		}
	}
	if studio.Load() != 1 || n != 1 {
		t.Fatalf("studio hook calls=%d db spans=%d, want 1/1", studio.Load(), n)
	}
	trace.UninstrumentAll()
	trace.ClearRecent()
	_, _ = conn.Exec(context.Background(), "SELECT 2")
	if len(trace.RecentSpans()) != 0 || studio.Load() != 2 {
		t.Fatalf("UninstrumentAll must remove only trace's hook: spans=%d studio=%d", len(trace.RecentSpans()), studio.Load())
	}
}
