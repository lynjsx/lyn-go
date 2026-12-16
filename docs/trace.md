# `src/trace`

```go
import "github.com/lyn-framework/lyn-go/src/trace"
```

Zero-dependency OpenTelemetry-compatible tracing with W3C `traceparent` HTTP middleware, outgoing HTTP client instrumentation, subsystem hooks (DB, Cache, Queue, Workflow), Lyn Studio Trace Waterfall buffer, and OTLP/HTTP JSON exporter.

## API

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

## Export & privacy

- Finished spans go to a bounded in-memory queue drained by a single background goroutine that calls
  `Exporter.Export` in batches (when a batch fills, every `Interval`, on `Flush` and on `Shutdown`).
  `Span.End` never blocks: when the queue is full the span is dropped and counted in `DroppedSpans`.
  Exporter errors and panics are counted in `ExportErrors`. Call `trace.Shutdown(ctx)` on graceful
  shutdown so the last spans are delivered.
- Outgoing client spans record `url.full` without userinfo or fragment and with every query value
  replaced by `REDACTED` (parameter names are kept).
- `db.query` spans carry the SQL text only, never bound arguments.

## Example

```go
trace.Configure("shop-api", trace.NewOTLPExporter("http://localhost:4318/v1/traces", "shop-api", nil))
trace.InstrumentAll()
app.Use(trace.Middleware())
defer trace.Shutdown(context.Background())

ctx, sp := trace.Start(ctx, "charge.card", trace.Attr("order_id", 42))
defer sp.End()
```
