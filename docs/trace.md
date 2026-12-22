# `src/trace`: see where the time goes

```go
import "github.com/lynjsx/lyn-go/src/trace"
```

`src/trace` records [traces and spans](glossary.md#trace-and-span). A **span** is one timed step, such
as "search products, 12 ms". A **trace** is the tree of spans for one request, so you can see which
step made a page slow. Lyn shows recent spans in [Studio](glossary.md#studio) and can send them to
any OpenTelemetry tool (Jaeger, Grafana Tempo, Honeycomb, Sentry and others) over OTLP/HTTP JSON. It
has no dependencies: it is not the official OpenTelemetry SDK, but it speaks the same wire format and
the W3C `traceparent` header.

## Words you'll meet

| Word | Meaning |
|---|---|
| Span | One timed step: a name, a start and end time, a status (`ok` or `error`) and a few attributes. |
| Trace | All spans that share one trace ID. Spans point to their parent, which makes a tree. |
| Root span | A span with no parent. `trace.Middleware` makes one per incoming request. |
| Attribute | A key/value fact on a span, such as `search.results = 3`. |
| `traceparent` | The W3C header that carries the trace ID and parent span ID between services. |
| Exporter | The code that sends finished spans somewhere. `trace.NewOTLPExporter` is the built-in one. |
| Collector | The program that receives spans, for example the OpenTelemetry Collector, Jaeger or a hosted tool. |

## Quick start

Trace every request, add one span of your own, and look at the result in Studio. Nothing leaves your
machine yet.

`main.go`:

```go
package main

import (
	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/config"
	"github.com/lynjsx/lyn-go/src/dev"
	"github.com/lynjsx/lyn-go/src/trace"
)

func main() {
	_ = config.LoadEnv(".env")

	// Name your service. With a nil exporter, spans stay in memory and Lyn
	// Studio shows the last 1,000 of them. Nothing leaves the process.
	trace.Configure("shop", nil)
	// Record spans for cache calls, queue jobs, workflow steps and SQL queries.
	// Call it after your database connection is registered.
	trace.InstrumentAll()

	app := lyn.FromConfig("lyn.json")
	// One "server" span per request: pages, RPCs and endpoints.
	app.Use(trace.Middleware())
	if app.Hot {
		dev.NewStudio(".", app)
	}
	app.MustRun()
}
```

`shop/products.go`, plain Go business code with one span of its own:

```go
// Package shop holds the shop's business logic.
package shop

import (
	"context"
	"strings"

	"github.com/lynjsx/lyn-go/src/trace"
)

type Product struct {
	SKU   string  `json:"sku"`
	Name  string  `json:"name"`
	Price float64 `json:"price"`
}

var catalog = []Product{
	{"TEA-1", "Green tea", 4.5},
	{"TEA-2", "Black tea", 3.9},
	{"MUG-1", "Tea mug", 12},
}

// Search finds products whose name contains q.
func Search(ctx context.Context, q string) []Product {
	// Start a child span of the request span that ctx carries. Always End it:
	// "defer" makes sure that happens on every return path.
	_, span := trace.Start(ctx, "products.search", trace.Attr("search.query_length", len(q)))
	defer span.End()

	var out []Product
	for _, p := range catalog {
		if strings.Contains(strings.ToLower(p.Name), strings.ToLower(q)) {
			out = append(out, p)
		}
	}
	span.SetAttr("search.results", len(out)) // facts you'll want when reading the trace
	return out
}
```

`ui/lib/search.lyng`, the [server function](glossary.md#server-function-rpc) the page calls:

```go
package lib

import (
	"context"

	"app/shop"
)

// SearchProducts runs on the server. ctx carries the request's span, so the
// "products.search" span becomes its child.
func SearchProducts(ctx context.Context, q string) []shop.Product {
	return shop.Search(ctx, q)
}
```

`ui/pages/Search.lyng`:

```go
package pages

import (
	"github.com/lynjsx/lyn-go/lyn"

	"app/shop"
	"app/ui/lib"
)

func Search() lyn.Node {
	q := lyn.State("")
	results := lyn.State([]shop.Product{})

	return (
		<main>
			<input value={q} onInput={(e) => q = e.target.value} placeholder="Search tea" />
			<button onClick={() => results = lib.SearchProducts(q)}>Search</button>
			<ul>
				{lyn.Map(results, func(p shop.Product) lyn.Node {
					return <li key={p.SKU}>{p.Name}</li>
				})}
			</ul>
		</main>
	)
}
```

Run `lyn serve`, open `/search`, click **Search**, then ask Studio's API for the spans (with your app's port):

```bash
curl -H 'X-Lyn-Studio: 1' http://127.0.0.1:8080/_lyn/studio/api/traces
```

You see a `POST /_lyn/rpc` server span and, with the same trace ID, its
`products.search` child.

## Use cases

### Time a multi-step task and record failures

Use this when one action has several steps (reserve stock, charge the card) and you want to see which
step is slow or which one failed.

`shop/checkout.go`:

```go
package shop

import (
	"context"
	"fmt"

	"github.com/lynjsx/lyn-go/src/trace"
)

// Checkout reserves stock and charges the card, with one span per step.
func Checkout(ctx context.Context, orderID string, amountCents int64) (err error) {
	ctx, span := trace.Start(ctx, "checkout", trace.Attr("order.id", orderID))
	defer func() {
		span.RecordError(err) // marks the span as failed; a nil error is ignored
		span.End()
	}()

	if err := reserveStock(ctx, orderID); err != nil {
		return fmt.Errorf("reserve stock: %w", err)
	}
	if err := Charge(ctx, orderID, amountCents); err != nil {
		return fmt.Errorf("charge: %w", err)
	}
	return nil
}

func reserveStock(ctx context.Context, orderID string) error {
	_, span := trace.Start(ctx, "checkout.reserve_stock", trace.Attr("order.id", orderID))
	defer span.End()
	// ... update the stock rows in your database, passing ctx ...
	return nil
}
```

Two details matter here:

- `ctx, span := trace.Start(...)` **replaces** `ctx`. Pass the new `ctx` to the steps, so their spans
  become children of `checkout`. If you keep the old `ctx`, the steps become siblings instead.
- The named return `err` plus the deferred function records the error on every return path, including
  ones you add later.

Call it from a server function with the request `ctx`: `return shop.Checkout(ctx, id, total)`.

### Trace calls to another service

Use this when your app calls an HTTP API (payments, search, another of your services) and you want that
call in the trace, or you want the other service to continue the same trace.

`shop/payments.go`:

```go
package shop

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/lynjsx/lyn-go/src/config"
	"github.com/lynjsx/lyn-go/src/trace"
)

// paymentsClient records a "client" span for every call and adds a
// traceparent header, so a traced payment service continues the same trace.
var paymentsClient = trace.HTTPClient(&http.Client{Timeout: 10 * time.Second})

// Charge asks the payment service to charge an order.
func Charge(ctx context.Context, orderID string, amountCents int64) error {
	body, err := json.Marshal(map[string]any{"order_id": orderID, "amount_cents": amountCents})
	if err != nil {
		return err
	}
	// Pass ctx: that is how the client span finds its parent.
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, config.Env("PAYMENTS_URL")+"/charges", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	// Headers are never copied into spans, and query values in the URL are
	// recorded as REDACTED, so secrets stay out of your tracing tool.
	req.Header.Set("Authorization", "Bearer "+config.Env("PAYMENTS_API_KEY"))

	resp, err := paymentsClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("payment declined (HTTP %d)", resp.StatusCode)
	}
	return nil
}
```

The client span is named `HTTP POST <host>` and has `http.method`, `url.full` (redacted) and
`http.status_code`. A non-2xx status does **not** mark the client span as failed; only a network error
does. Return an error, as `Charge` does, and record it on your own span (the `checkout` span above).

On the receiving side, `trace.Middleware` reads the incoming `traceparent` and continues that trace, so
a Lyn service behind another Lyn service shows up in the same tree. `trace.HTTPClient(nil)` gives you a
client with a 15-second timeout.

### Find the database query that makes a page slow

Use this when a page or server function is slow and you suspect the database.

`shop/orders.go`:

```go
package shop

import (
	"context"

	"github.com/lynjsx/lyn-go/src/db"
	"github.com/lynjsx/lyn-go/src/trace"
)

// RecentOrders loads a customer's last orders. The span shows, inside the
// request's trace, how long this query took and how many rows it returned.
func RecentOrders(ctx context.Context, customerID string) ([]map[string]any, error) {
	ctx, span := trace.Start(ctx, "orders.recent", trace.Attr("customer.id", customerID))
	defer span.End()

	rows, err := db.Default().Table("orders").
		WhereEq("customer_id", customerID). // a placeholder, so the value never appears in SQL text
		OrderBy("created_at", "desc").
		Limit(20).
		Get(ctx)
	span.RecordError(err)
	span.SetAttr("db.rows", len(rows))
	return rows, err
}
```

Wrap each data-access function in its own span like this. Why not rely on the automatic `db.query`
spans from `trace.InstrumentAll`? Today they have two limits:

- They start a **new trace** for every query instead of joining the request's trace, because the
  database hook does not receive the request `ctx`.
- Their duration shows as about **0 ms**: the hook runs after the query ends and uses that moment as the
  start time.

So use `db.query` spans to see *which* SQL ran, and your own spans to see *how long* it took inside a
request. In development, Studio's **Profiler** tab also lists every query with its real duration (it
uses its own database hook). For many tiny queries in a loop, see
[N+1 query](glossary.md#n1-query) and [db.md](db.md).

### Send traces to Jaeger, Grafana Tempo or Honeycomb

Use this in staging and production, where you want traces stored and searchable.

`.env` (placeholders; real values go in your host's secret settings):

```sh
# Local Jaeger or an OpenTelemetry Collector listening for OTLP/HTTP:
OTEL_EXPORTER_OTLP_ENDPOINT=http://127.0.0.1:4318
# Hosted tools only:
OTEL_API_KEY=replace-me
OTEL_API_KEY_HEADER=x-honeycomb-team
```

`main.go`, with a clean shutdown so the last spans are not lost:

```go
package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os/signal"
	"syscall"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/config"
	"github.com/lynjsx/lyn-go/src/trace"
)

func main() {
	_ = config.LoadEnv(".env")

	// Send spans to an OpenTelemetry collector only when an endpoint is set.
	// Without one, spans stay in memory for Studio.
	var exporter trace.Exporter
	if endpoint := config.Env("OTEL_EXPORTER_OTLP_ENDPOINT"); endpoint != "" {
		headers := map[string]string{}
		if key := config.Env("OTEL_API_KEY"); key != "" {
			// Hosted tools want an API key header. Read it from the
			// environment; never write the key in code.
			headers[config.Env("OTEL_API_KEY_HEADER", "x-honeycomb-team")] = key
		}
		exporter = trace.NewOTLPExporter(endpoint+"/v1/traces", "shop", headers)
	}
	trace.Configure("shop", exporter)
	trace.InstrumentAll()

	app := lyn.FromConfig("lyn.json")
	app.Use(trace.Middleware())

	// Stop cleanly on Ctrl+C or when the platform sends SIGTERM on deploy.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	srv := lyn.HardenServer(&http.Server{ // the limits app.MustRun uses
		Addr:    config.Env("LYN_ADDR", "127.0.0.1:3000"),
		Handler: app,
	})
	go func() {
		log.Printf("listening on http://%s", srv.Addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatal(err)
		}
	}()

	<-ctx.Done() // wait for the stop signal

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// 1. Finish the requests in flight, so their spans end.
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Printf("http shutdown: %v", err)
	}
	// 2. Send the spans still in the queue. Without this, the last
	//    seconds of traces are lost on every deploy.
	if err := trace.Shutdown(shutdownCtx); err != nil {
		log.Printf("trace shutdown: %v", err)
	}
	log.Printf("traces: %d dropped, %d export errors", trace.DroppedSpans(), trace.ExportErrors())
}
```

To try it locally, run Jaeger in Docker
(`docker run --rm -p 16686:16686 -p 4318:4318 jaegertracing/all-in-one`) and open
`http://127.0.0.1:16686`. The endpoint you pass to `NewOTLPExporter` is the **full URL**, including
`/v1/traces`; the exporter does not add it. Check your vendor's docs for the exact URL and header name.

### Keep tracing healthy under heavy traffic

Use this when your service ends thousands of spans a second, or your collector is sometimes slow.

```go
package main

import (
	"context"
	"log"
	"time"

	"github.com/lynjsx/lyn-go/src/trace"
)

// configureBusyTracing is for a service that ends thousands of spans a second.
func configureBusyTracing(exporter trace.Exporter) {
	trace.ConfigureBatch("shop", exporter, trace.BatchConfig{
		MaxQueue:      8192,            // room for bursts; spans past this are dropped, never waited on
		MaxBatch:      1024,            // spans per request to the collector
		Interval:      5 * time.Second, // send at least this often
		ExportTimeout: 5 * time.Second, // give up on a slow collector
	})
}

// watchTracing logs a warning when spans start to go missing.
func watchTracing(ctx context.Context) {
	var lastDropped, lastErrors uint64
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			dropped, errs := trace.DroppedSpans(), trace.ExportErrors()
			if dropped > lastDropped || errs > lastErrors {
				log.Printf("tracing: %d spans dropped, %d failed exports in the last minute",
					dropped-lastDropped, errs-lastErrors)
			}
			lastDropped, lastErrors = dropped, errs
		}
	}
}
```

Tracing never slows a request down to wait for the collector: when the queue is full, new spans are
dropped and counted. Start `go watchTracing(ctx)` from `main` to notice when that happens. Zero values
in `BatchConfig` use the defaults listed in the [Reference](#reference).

### Test that your code records a span

Use this to make sure a span you rely on (for dashboards or alerts) stays in place.

`main_test.go`, for the quick start:

```go
package main

import (
	"testing"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/lyntest"
	"github.com/lynjsx/lyn-go/src/trace"
)

func TestSearchIsTraced(t *testing.T) {
	trace.ClearRecent() // start from an empty span buffer

	app := lyn.FromConfig("lyn.json")
	app.Use(trace.Middleware())
	lyntest.New(t, app).RPC("app/ui/lib.SearchProducts", []any{"tea"}).AssertRPCOk()

	spans := map[string]trace.SpanData{}
	for _, s := range trace.RecentSpans() {
		spans[s.Name] = s
	}
	search, ok := spans["products.search"]
	if !ok {
		t.Fatalf("no products.search span; got %v", spans)
	}
	server := spans["POST /_lyn/rpc"]
	if search.ParentSpanID != server.SpanID || search.TraceID != server.TraceID {
		t.Fatal("products.search is not a child of the request span")
	}
	if search.Attributes["search.results"] != 3 {
		t.Fatalf("results attribute = %v", search.Attributes["search.results"])
	}
}
```

`shop/checkout_test.go`, testing a failure path against a fake payment service (no real money, no
network beyond your machine):

```go
package shop

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/lynjsx/lyn-go/src/trace"
)

func TestDeclinedPaymentMarksSpanFailed(t *testing.T) {
	// A fake payment service that declines every charge.
	var gotTraceparent string
	payments := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotTraceparent = r.Header.Get("traceparent")
		w.WriteHeader(http.StatusPaymentRequired)
	}))
	defer payments.Close()
	t.Setenv("PAYMENTS_URL", payments.URL)
	trace.ClearRecent()

	err := Checkout(context.Background(), "A-1001", 4999)
	if err == nil {
		t.Fatal("expected a declined payment")
	}

	var checkout *trace.SpanData
	for _, s := range trace.RecentSpans() {
		if s.Name == "checkout" {
			checkout = &s
		}
	}
	if checkout == nil || checkout.Status != "error" {
		t.Fatalf("checkout span should be an error, got %+v", checkout)
	}
	if checkout.Error != "charge: payment declined (HTTP 402)" {
		t.Fatalf("error = %q", checkout.Error)
	}
	if gotTraceparent == "" {
		t.Fatal("the payment service got no traceparent header")
	}
}
```

Run with `lyn test ./...`. The span buffer is global, so don't mark tracing tests `t.Parallel()`.

## Common mistakes

| Symptom | Cause | Fix |
|---|---|---|
| Your span is a separate trace, not under the request | You passed `context.Background()` (or no request `ctx`) to `trace.Start` | Pass the `ctx` your server function or handler received, all the way down. |
| Child steps show as siblings, not nested | You kept the old `ctx` after `ctx, span := trace.Start(...)` | Use the `ctx` that `Start` returns for the steps inside the span. |
| A span never appears | `span.End()` was not called on some return path | Write `defer span.End()` right after `Start`. |
| No `db.query` spans at all | `trace.InstrumentAll()` ran before the database was registered | Call `db.Register`/`db.Connect` first, then `InstrumentAll`. |
| `db.query` spans show 0 ms and are not under the request | A current limit of the automatic database hook | Wrap data-access functions in your own spans (see [the use case](#find-the-database-query-that-makes-a-page-slow)). |
| Nothing arrives in Jaeger or Tempo | The endpoint lacks `/v1/traces`, or points at the gRPC port (4317) | Use the OTLP/HTTP URL, for example `http://127.0.0.1:4318/v1/traces`. Check `trace.ExportErrors()`. |
| The last spans before a deploy are missing | The process exited before the queue was sent | Call `trace.Shutdown(ctx)` on graceful shutdown, after `srv.Shutdown`. |
| Emails, tokens or card numbers in your tracing tool | You put them in span attributes or span names | Record IDs and counts, not personal data or secrets. Your tracing vendor stores whatever you send. |
| User data visible in SQL text on `db.query` spans | You built SQL by joining strings with values | Use `?` placeholders or the query builder. Bound arguments are never recorded; literals in the SQL text are. |
| Cache keys with emails show up in spans | `InstrumentAll` records `cache.key` | Build cache keys from IDs (`user:42`), not emails or tokens. |
| Studio shows only some spans | The in-memory buffer keeps the last 1,000 spans | `POST /_lyn/studio/api/traces/clear` (with the header `X-Lyn-Studio: 1`), then repeat the action; or send spans to a collector. |
| Every RPC shows as `POST /_lyn/rpc` | All server functions share one URL, and the request span is named after the path | Add your own span inside the server function, named after the action. |
| A queue job's span is not under the request that queued it | Jobs run later in a worker with their own `ctx` | Expected. Add an attribute (such as `order.id`) to both spans so you can find them together. |
| Your tracing tool shows numbers as text | The OTLP exporter sends every attribute value as a string | Filter with string values, or compare after converting in your tool. |

## FAQ

**Do I need a collector to use this?** No. With `trace.Configure("app", nil)` (or no `Configure` at
all), spans stay in memory and Studio shows them. Add an exporter when you want history and search.

**Does tracing slow my app down?** A little: each span is a few small allocations. `End` never waits on
the network; a single background goroutine sends batches. If the queue fills up, spans are dropped and
counted, not waited on.

**What is in the `traceparent` header on my responses?** `trace.Middleware` returns the request's
trace and span ID in a `traceparent` response header, so you can find a request in your tracing tool.
It contains random IDs only. The middleware also accepts a `traceparent` from any caller, so a client
can choose which trace its request joins. That's normal for W3C tracing; don't treat trace IDs as
trusted or secret.

**Can I use the official OpenTelemetry SDK instead?** Yes, nothing stops you, but you lose the zero
dependency setup and Studio's trace view. `src/trace` implements the `Exporter` interface, so you can
also write your own exporter (to a file, to a log) with one method:
`Export(ctx context.Context, spans []trace.SpanData) error`.

**Which span kinds exist?** `server` (incoming request), `client` (outgoing HTTP call or SQL query),
`internal` (the default for `trace.Start`), `producer` and `consumer` (queue jobs). Set one with
`span.SetKind("client")`.

## Reference

### API

```go
func Configure(svcName string, exp Exporter)
func ConfigureBatch(svcName string, exp Exporter, cfg BatchConfig)
func Flush(ctx context.Context) error    // export buffered spans now
func Shutdown(ctx context.Context) error // flush, stop and detach the exporter
func DroppedSpans() uint64               // spans dropped because the export queue was full
func ExportErrors() uint64
func InstrumentAll()   // hooks DB (via AddQueryHook), Cache, Queue, Workflow
func UninstrumentAll() // removes them
func RedactURL(u *url.URL) string

type BatchConfig struct {
    MaxQueue      int           // default 2048; spans beyond are dropped and counted
    MaxBatch      int           // default 512 spans per Export call
    Interval      time.Duration // default 2s periodic flush
    ExportTimeout time.Duration // default 10s per Export call
}
func Middleware() lyn.Middleware
func HTTPClient(base *http.Client) *http.Client
func RecentSpans() []SpanData
func ClearRecent()

func Attr(k string, v any) KV
func Start(ctx context.Context, name string, attrs ...KV) (context.Context, *Span)
func FromContext(ctx context.Context) *Span

func (s *Span) SetAttr(k string, v any)
func (s *Span) SetKind(kind string)
func (s *Span) RecordError(err error)
func (s *Span) Traceparent() string
func (s *Span) End()

func NewOTLPExporter(endpoint, svcName string, headers map[string]string) *OTLPExporter
```

### Types

```go
type SpanData struct {
    TraceID      string         `json:"traceId"`
    SpanID       string         `json:"spanId"`
    ParentSpanID string         `json:"parentSpanId,omitempty"`
    Name         string         `json:"name"`
    Kind         string         `json:"kind"` // "server", "client", "internal", "producer", "consumer"
    StartTime    time.Time      `json:"startTime"`
    EndTime      time.Time      `json:"endTime"`
    DurationMs   float64        `json:"durationMs"`
    Status       string         `json:"status"` // "ok" or "error"
    Error        string         `json:"error,omitempty"`
    Attributes   map[string]any `json:"attributes,omitempty"`
}

type Exporter interface {
    Export(ctx context.Context, spans []SpanData) error
}

type KV struct {
    Key   string
    Value any
}

type OTLPExporter struct {
    Endpoint    string // full URL, e.g. "http://127.0.0.1:4318/v1/traces"
    ServiceName string
    Headers     map[string]string
    Client      *http.Client // NewOTLPExporter sets a 5-second timeout
}
```

### Behaviour notes

- `Start` makes a child of the span in `ctx`, or a new root span (new trace ID) when `ctx` has none.
  New spans have kind `internal` and status `ok`.
- `End` is safe to call twice; the second call does nothing. Every ended span goes into the in-memory
  buffer that `RecentSpans` reads (newest first, last 1,000), whether or not an exporter is configured.
- `RecordError(nil)` does nothing. A non-nil error sets status `error` and the error text.
- `Configure` and `ConfigureBatch` replace the current exporter; the old one is flushed and stopped. An
  empty service name keeps the previous one (default `lyn-go`).
- `Middleware` names the span `<METHOD> <path>`, sets `http.method`, `http.route` (the raw path),
  `http.status_code` and kind `server`, and marks responses with status 500 or higher as errors. It
  continues an incoming `traceparent` when the header has four parts and 32/16-character IDs.
- `HTTPClient` copies the client you pass (or uses a 15-second-timeout client for `nil`), wraps its
  transport, names spans `HTTP <METHOD> <host>` and sets `traceparent` on the outgoing request.
- `InstrumentAll` records:

  | Span name | Kind | Attributes | Parent |
  |---|---|---|---|
  | `cache.<op>` | internal | `cache.key`, `cache.hit` | the `ctx` passed to the cache call |
  | `queue.job.<name>` | consumer | `queue.name`, `job.id` | the worker's `ctx` (a new trace) |
  | `workflow.<workflow>.<step>` | internal | `workflow.run_id`, `workflow.replayed` | the workflow's `ctx` |
  | `db.query` | client | `db.statement` (SQL text only) | none: always a new trace, duration about 0 ms |

  Calling `InstrumentAll` again replaces the hooks instead of adding a second set.
- The OTLP exporter posts JSON (`Content-Type: application/json`) with `service.name` as a resource
  attribute and scope name `lyn-go`. Attribute values are sent as strings. Any HTTP status of 300 or
  higher counts as an export error.

### Export & privacy

- Finished spans go to a bounded in-memory queue drained by a single background goroutine that calls
  `Exporter.Export` in batches (when a batch fills, every `Interval`, on `Flush` and on `Shutdown`).
  `Span.End` never blocks: when the queue is full the span is dropped and counted in `DroppedSpans`.
  Exporter errors and panics are counted in `ExportErrors`. Call `trace.Shutdown(ctx)` on graceful
  shutdown so the last spans are delivered.
- Outgoing client spans record `url.full` without userinfo or fragment and with every query value
  replaced by `REDACTED` (parameter names are kept). Request and response headers are never recorded.
- `db.query` spans carry the SQL text only, never bound arguments.
- Your own attributes are sent as you set them. Keep secrets and personal data out of them.

### Short example

```go
trace.Configure("shop-api", trace.NewOTLPExporter("http://localhost:4318/v1/traces", "shop-api", nil))
trace.InstrumentAll()
app.Use(trace.Middleware())
defer trace.Shutdown(context.Background())

ctx, sp := trace.Start(ctx, "charge.card", trace.Attr("order_id", 42))
defer sp.End()
```

Note: `defer` in `main` does not run when the process is stopped by a signal or by `log.Fatal` (which
`app.MustRun` uses). For deploys, use the graceful shutdown in
[Send traces to Jaeger, Grafana Tempo or Honeycomb](#send-traces-to-jaeger-grafana-tempo-or-honeycomb).

### See also

- [db.md](db.md): the query builder and placeholders.
- [dev.md](dev.md): Studio, including the Profiler.
- [queue.md](queue.md) and [workflow.md](workflow.md): what the queue and workflow spans measure.
