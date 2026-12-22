package trace

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/cache"
	"github.com/lynjsx/lyn-go/src/db"
	"github.com/lynjsx/lyn-go/src/queue"
	"github.com/lynjsx/lyn-go/src/workflow"
)

// SpanData is the completed immutable OpenTelemetry-compatible span record.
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

// Exporter exports finished spans (e.g. OTLP/HTTP to Grafana Tempo, Jaeger, Sentry, Honeycomb).
type Exporter interface {
	Export(ctx context.Context, spans []SpanData) error
}

// Span represents an active in-flight trace span.
type Span struct {
	mu    sync.Mutex
	data  SpanData
	done  bool
	quiet bool // not for the Studio buffer
}

type (
	spanCtxKey  struct{}
	quietCtxKey struct{}
)

// KV is a typed span attribute key-value pair.
type KV struct {
	Key   string
	Value any
}

func Attr(k string, v any) KV { return KV{Key: k, Value: v} }

// A page with thirty queries has more than thirty spans: this is some dozens of requests.
const maxRecentSpans = 1000

var (
	trMu        sync.RWMutex
	serviceName = "lyn-go"
	exporter    Exporter
	batcher     *batchProcessor
	recent      []SpanData
	forgotten   bool // recent was full: it doesn't have every span since it was empty
	dropped     atomic.Uint64
	exportErrs  atomic.Uint64
)

// BatchConfig tunes the background batch span processor used by Configure.
type BatchConfig struct {
	// MaxQueue bounds the spans buffered for export (default 2048). When full, new spans are
	// dropped and counted (see DroppedSpans) instead of blocking request goroutines.
	MaxQueue int
	// MaxBatch is the maximum number of spans per Export call (default 512).
	MaxBatch int
	// Interval is the periodic flush interval (default 2s).
	Interval time.Duration
	// ExportTimeout bounds each Export call (default 10s).
	ExportTimeout time.Duration
}

func (c BatchConfig) withDefaults() BatchConfig {
	if c.MaxQueue <= 0 {
		c.MaxQueue = 2048
	}
	if c.MaxBatch <= 0 {
		c.MaxBatch = 512
	}
	if c.MaxBatch > c.MaxQueue {
		c.MaxBatch = c.MaxQueue
	}
	if c.Interval <= 0 {
		c.Interval = 2 * time.Second
	}
	if c.ExportTimeout <= 0 {
		c.ExportTimeout = 10 * time.Second
	}
	return c
}

// Configure sets the OpenTelemetry service name and optional span Exporter. Finished spans are
// exported asynchronously in batches by a single background goroutine (see ConfigureBatch for
// tuning, Flush and Shutdown for draining). Replacing or clearing the exporter flushes and stops
// the previous processor.
func Configure(svcName string, exp Exporter) {
	ConfigureBatch(svcName, exp, BatchConfig{})
}

// ConfigureBatch is Configure with explicit batch processor settings.
func ConfigureBatch(svcName string, exp Exporter, cfg BatchConfig) {
	var next *batchProcessor
	if exp != nil {
		next = newBatchProcessor(exp, cfg.withDefaults())
	}
	trMu.Lock()
	if svcName != "" {
		serviceName = svcName
	}
	exporter = exp
	old := batcher
	batcher = next
	trMu.Unlock()
	if old != nil {
		ctx, cancel := context.WithTimeout(context.Background(), old.cfg.ExportTimeout)
		defer cancel()
		_ = old.shutdown(ctx)
	}
}

// Flush exports every span buffered so far and waits until done (or ctx expires).
func Flush(ctx context.Context) error {
	trMu.RLock()
	b := batcher
	trMu.RUnlock()
	if b == nil {
		return nil
	}
	return b.flush(ctx)
}

// Shutdown flushes buffered spans, stops the background exporter and clears it. Call it on
// graceful shutdown so the last spans are not lost.
func Shutdown(ctx context.Context) error {
	trMu.Lock()
	b := batcher
	batcher = nil
	exporter = nil
	trMu.Unlock()
	if b == nil {
		return nil
	}
	return b.shutdown(ctx)
}

// DroppedSpans reports how many finished spans were dropped because the export queue was full.
func DroppedSpans() uint64 { return dropped.Load() }

// ExportErrors reports how many batch Export calls returned an error.
func ExportErrors() uint64 { return exportErrs.Load() }

type batchProcessor struct {
	exp    Exporter
	cfg    BatchConfig
	mu     sync.Mutex
	queue  []SpanData
	kick   chan struct{}
	flushC chan chan struct{}
	stop   chan struct{}
	done   chan struct{}
	once   sync.Once
}

func newBatchProcessor(exp Exporter, cfg BatchConfig) *batchProcessor {
	b := &batchProcessor{
		exp:    exp,
		cfg:    cfg,
		kick:   make(chan struct{}, 1),
		flushC: make(chan chan struct{}),
		stop:   make(chan struct{}),
		done:   make(chan struct{}),
	}
	go b.loop()
	return b
}

func (b *batchProcessor) enqueue(sp SpanData) {
	b.mu.Lock()
	if len(b.queue) >= b.cfg.MaxQueue {
		b.mu.Unlock()
		dropped.Add(1)
		return
	}
	b.queue = append(b.queue, sp)
	full := len(b.queue) >= b.cfg.MaxBatch
	b.mu.Unlock()
	if full {
		select {
		case b.kick <- struct{}{}:
		default:
		}
	}
}

func (b *batchProcessor) loop() {
	defer close(b.done)
	tick := time.NewTicker(b.cfg.Interval)
	defer tick.Stop()
	for {
		select {
		case <-tick.C:
			b.exportAll(false)
		case <-b.kick:
			b.exportAll(true)
		case reply := <-b.flushC:
			b.exportAll(false)
			close(reply)
		case <-b.stop:
			b.exportAll(false)
			return
		}
	}
}

// exportAll exports the queue in MaxBatch chunks; with fullOnly it stops at the first partial batch
// (left for the next tick or Flush) so a burst of spans is sent in as few calls as possible.
func (b *batchProcessor) exportAll(fullOnly bool) {
	for {
		b.mu.Lock()
		n := len(b.queue)
		if n == 0 || (fullOnly && n < b.cfg.MaxBatch) {
			b.mu.Unlock()
			return
		}
		if n > b.cfg.MaxBatch {
			n = b.cfg.MaxBatch
		}
		batch := make([]SpanData, n)
		copy(batch, b.queue[:n])
		b.queue = append(b.queue[:0], b.queue[n:]...)
		b.mu.Unlock()
		b.export(batch)
	}
}

func (b *batchProcessor) export(batch []SpanData) {
	defer func() {
		if r := recover(); r != nil {
			exportErrs.Add(1)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), b.cfg.ExportTimeout)
	defer cancel()
	if err := b.exp.Export(ctx, batch); err != nil {
		exportErrs.Add(1)
	}
}

func (b *batchProcessor) flush(ctx context.Context) error {
	reply := make(chan struct{})
	select {
	case b.flushC <- reply:
	case <-b.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case <-reply:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (b *batchProcessor) shutdown(ctx context.Context) error {
	b.once.Do(func() { close(b.stop) })
	select {
	case <-b.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// RecentSpans returns recently completed spans (newest first, for Lyn Studio Trace Waterfall).
func RecentSpans() []SpanData {
	trMu.RLock()
	defer trMu.RUnlock()
	out := make([]SpanData, len(recent))
	for i := range recent {
		out[len(recent)-1-i] = recent[i]
	}
	return out
}

// Kept returns the spans of the in-memory buffer in the order they ended, and whether it was full: it then lacks the
// older spans of traces that are still in it.
func Kept() (spans []SpanData, full bool) {
	trMu.RLock()
	defer trMu.RUnlock()
	return append([]SpanData(nil), recent...), forgotten
}

// ClearRecent empties the in-memory span buffer.
func ClearRecent() {
	trMu.Lock()
	recent = nil
	forgotten = false
	trMu.Unlock()
}

// Quiet returns a context whose spans aren't kept for Lyn Studio (quiet: those of the development tools themselves), or
// are again. An exporter gets them all the same.
func Quiet(ctx context.Context, quiet bool) context.Context {
	return context.WithValue(ctx, quietCtxKey{}, quiet)
}

// quietPath reports whether a request to path is one of Studio's or of live()'s own, which would crowd out the app's.
func quietPath(path string) bool {
	path = strings.TrimPrefix(path, lyn.BasePath())
	for _, own := range []string{"/_lyn/studio", "/_lyn/live", "/_lyn/events", "/_lyn/ws", "/_lyn/hmr"} {
		if path == own || strings.HasPrefix(path, own+"/") {
			return true
		}
	}
	return false
}

// Start begins a child span (or root span if ctx has no active span) and returns (newCtx, span).
func Start(ctx context.Context, name string, attrs ...KV) (context.Context, *Span) {
	if ctx == nil {
		ctx = context.Background()
	}
	var traceID, parentID string
	if parent := FromContext(ctx); parent != nil {
		traceID = parent.data.TraceID
		parentID = parent.data.SpanID
	} else {
		traceID = randHex(16)
	}
	attrMap := make(map[string]any, len(attrs))
	for _, kv := range attrs {
		attrMap[kv.Key] = kv.Value
	}
	sp := &Span{
		quiet: ctx.Value(quietCtxKey{}) == true,
		data: SpanData{
			TraceID:      traceID,
			SpanID:       randHex(8),
			ParentSpanID: parentID,
			Name:         name,
			Kind:         "internal",
			StartTime:    time.Now().UTC(),
			Status:       "ok",
			Attributes:   attrMap,
		},
	}
	return context.WithValue(ctx, spanCtxKey{}, sp), sp
}

// FromContext returns the active *Span in ctx, if any.
func FromContext(ctx context.Context) *Span {
	if ctx == nil {
		return nil
	}
	sp, _ := ctx.Value(spanCtxKey{}).(*Span)
	return sp
}

func (s *Span) SetKind(kind string) {
	s.mu.Lock()
	s.data.Kind = kind
	s.mu.Unlock()
}

func (s *Span) SetAttr(k string, v any) {
	s.mu.Lock()
	if s.data.Attributes == nil {
		s.data.Attributes = make(map[string]any)
	}
	s.data.Attributes[k] = v
	s.mu.Unlock()
}

func (s *Span) RecordError(err error) {
	if err == nil {
		return
	}
	s.mu.Lock()
	s.data.Status = "error"
	s.data.Error = err.Error()
	s.mu.Unlock()
}

func (s *Span) Traceparent() string {
	return fmt.Sprintf("00-%s-%s-01", s.data.TraceID, s.data.SpanID)
}

// End finalizes the span, records it in the Studio buffer, and forwards to any configured OTLP Exporter.
func (s *Span) End() {
	s.mu.Lock()
	if s.done {
		s.mu.Unlock()
		return
	}
	s.done = true
	s.data.EndTime = time.Now().UTC()
	s.data.DurationMs = float64(s.data.EndTime.Sub(s.data.StartTime).Microseconds()) / 1000.0
	snap := s.data
	snap.Attributes = maps.Clone(s.data.Attributes) // SetAttr after End must not write to a map that is being read
	s.mu.Unlock()

	trMu.Lock()
	if !s.quiet {
		recent = append(recent, snap)
	}
	if len(recent) > maxRecentSpans {
		recent = recent[len(recent)-maxRecentSpans:]
		forgotten = true
	}
	b := batcher
	trMu.Unlock()

	if b != nil {
		b.enqueue(snap)
	}
}

// -----------------------------------------------------------------------------
// Automatic HTTP, Outgoing HTTP, DB, Cache, Queue & Workflow Instrumentation

// Middleware automatically wraps every incoming HTTP request in a W3C-traceparent OpenTelemetry span.
func Middleware() lyn.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := extractTraceparent(r.Context(), r.Header.Get("traceparent"))
			if quietPath(r.URL.Path) {
				ctx = Quiet(ctx, true)
			}
			ctx, sp := Start(ctx, r.Method+" "+r.URL.Path,
				Attr("http.method", r.Method),
				Attr("http.route", r.URL.Path),
			)
			sp.SetKind("server")
			w.Header().Set("traceparent", sp.Traceparent())

			rec := &statusCapture{ResponseWriter: w, status: http.StatusOK}
			next.ServeHTTP(rec, r.WithContext(ctx))

			sp.SetAttr("http.status_code", rec.status)
			if rec.status >= 500 {
				sp.RecordError(fmt.Errorf("HTTP %d", rec.status))
			}
			sp.End()
		})
	}
}

type statusCapture struct {
	http.ResponseWriter
	status int
}

func (s *statusCapture) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusCapture) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (s *statusCapture) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if h, ok := s.ResponseWriter.(http.Hijacker); ok {
		return h.Hijack()
	}
	return nil, nil, http.ErrNotSupported
}

func (s *statusCapture) Unwrap() http.ResponseWriter {
	return s.ResponseWriter
}

// HTTPClient returns an *http.Client that automatically records outgoing client spans and propagates `traceparent`.
func HTTPClient(base *http.Client) *http.Client {
	if base == nil {
		base = &http.Client{Timeout: 15 * time.Second}
	}
	rt := base.Transport
	if rt == nil {
		rt = http.DefaultTransport
	}
	cp := *base
	cp.Transport = &tracedRoundTripper{base: rt}
	return &cp
}

type tracedRoundTripper struct {
	base http.RoundTripper
}

func (t *tracedRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx, sp := Start(req.Context(), "HTTP "+req.Method+" "+req.URL.Host,
		Attr("http.method", req.Method),
		Attr("url.full", RedactURL(req.URL)),
	)
	sp.SetKind("client")
	defer sp.End()

	r2 := req.Clone(ctx)
	r2.Header.Set("traceparent", sp.Traceparent())
	resp, err := t.base.RoundTrip(r2)
	if err != nil {
		sp.RecordError(err)
		return nil, err
	}
	sp.SetAttr("http.status_code", resp.StatusCode)
	return resp, nil
}

// RedactURL renders u for span attributes without credentials: userinfo is removed, every
// query parameter value is replaced by "REDACTED" (names are kept) and the fragment is dropped.
func RedactURL(u *url.URL) string {
	if u == nil {
		return ""
	}
	cp := *u
	cp.User = nil
	cp.Fragment = ""
	cp.RawFragment = ""
	if cp.RawQuery != "" {
		q, err := url.ParseQuery(cp.RawQuery)
		if err != nil || len(q) == 0 {
			cp.RawQuery = "REDACTED"
		} else {
			for k := range q {
				q[k] = []string{"REDACTED"}
			}
			cp.RawQuery = q.Encode()
		}
	}
	cp.ForceQuery = false
	return cp.String()
}

var (
	instrMu      sync.Mutex
	removeDBHook func()
)

// InstrumentAll wires automatic OpenTelemetry span recording onto Cache, Queue, Workflow, and DB subsystems.
// The DB hook is added with db.Connection.AddQueryHook, so it coexists with the Studio profiler and
// other listeners; calling InstrumentAll again replaces (never duplicates) it. Bound arguments are
// never recorded on spans.
func InstrumentAll() {
	cache.SetOpHook(func(ctx context.Context, op, key string, hit bool, dur time.Duration) {
		_, sp := Start(ctx, "cache."+op, Attr("cache.key", key), Attr("cache.hit", hit))
		sp.data.StartTime = time.Now().UTC().Add(-dur)
		sp.End()
	})
	queue.Default.OnExecute = func(ctx context.Context, env queue.Envelope, dur time.Duration, err error) {
		_, sp := Start(ctx, "queue.job."+env.Name, Attr("queue.name", env.Queue), Attr("job.id", env.ID))
		sp.SetKind("consumer")
		sp.data.StartTime = time.Now().UTC().Add(-dur)
		sp.RecordError(err)
		sp.End()
	}
	workflow.Default.OnStep = func(ctx context.Context, runID, wfName, stepName string, replayed bool, dur time.Duration, err error) {
		_, sp := Start(ctx, "workflow."+wfName+"."+stepName,
			Attr("workflow.run_id", runID),
			Attr("workflow.replayed", replayed),
		)
		sp.data.StartTime = time.Now().UTC().Add(-dur)
		sp.RecordError(err)
		sp.End()
	}
	instrMu.Lock()
	defer instrMu.Unlock()
	if removeDBHook != nil {
		removeDBHook()
		removeDBHook = nil
	}
	if conn := db.Default(); conn != nil {
		removeDBHook = conn.AddQueryHook(func(q db.QueryLogEntry) {
			_, sp := Start(q.Ctx, "db.query", Attr("db.statement", q.SQL))
			sp.SetKind("client")
			sp.data.StartTime = q.Timestamp.UTC().Add(-time.Duration(q.DurationMs * float64(time.Millisecond))) // (Timestamp is its end)
			if q.Error != "" {
				sp.data.Status = "error"
				sp.data.Error = q.Error
			}
			sp.End()
		})
	}
}

// UninstrumentAll removes the hooks installed by InstrumentAll.
func UninstrumentAll() {
	cache.SetOpHook(nil)
	queue.Default.OnExecute = nil
	workflow.Default.OnStep = nil
	instrMu.Lock()
	defer instrMu.Unlock()
	if removeDBHook != nil {
		removeDBHook()
		removeDBHook = nil
	}
}

func extractTraceparent(ctx context.Context, hdr string) context.Context {
	parts := strings.Split(strings.TrimSpace(hdr), "-")
	if len(parts) != 4 || !validTraceID(parts[1], 32) || !validTraceID(parts[2], 16) {
		return ctx
	}
	return context.WithValue(ctx, spanCtxKey{}, &Span{
		data: SpanData{TraceID: parts[1], SpanID: parts[2]},
	})
}

// validTraceID reports whether id is n lower-case hex digits, not all zero (W3C Trace Context).
func validTraceID(id string, n int) bool {
	if len(id) != n {
		return false
	}
	nonZero := false
	for i := 0; i < n; i++ {
		c := id[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
		nonZero = nonZero || c != '0'
	}
	return nonZero
}

func randHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// -----------------------------------------------------------------------------
// Zero-Dependency OTLP/HTTP JSON Exporter (compatible with Grafana Tempo, Jaeger, Sentry, Honeycomb)

type OTLPExporter struct {
	Endpoint    string // e.g. "http://127.0.0.1:4318/v1/traces"
	ServiceName string
	Headers     map[string]string
	Client      *http.Client
}

func NewOTLPExporter(endpoint, svcName string, headers map[string]string) *OTLPExporter {
	if svcName == "" {
		svcName = serviceName
	}
	return &OTLPExporter{
		Endpoint:    endpoint,
		ServiceName: svcName,
		Headers:     headers,
		Client:      &http.Client{Timeout: 5 * time.Second},
	}
}

func (o *OTLPExporter) Export(ctx context.Context, spans []SpanData) error {
	if o.Endpoint == "" || len(spans) == 0 {
		return nil
	}
	otlpSpans := make([]map[string]any, len(spans))
	for i, s := range spans {
		attrs := make([]map[string]any, 0, len(s.Attributes))
		for k, v := range s.Attributes {
			attrs = append(attrs, map[string]any{
				"key":   k,
				"value": map[string]any{"stringValue": fmt.Sprint(v)},
			})
		}
		statusCode := 1 // STATUS_CODE_OK
		if s.Status == "error" {
			statusCode = 2 // STATUS_CODE_ERROR
		}
		otlpSpans[i] = map[string]any{
			"traceId":           s.TraceID,
			"spanId":            s.SpanID,
			"parentSpanId":      s.ParentSpanID,
			"name":              s.Name,
			"kind":              otlpKind(s.Kind),
			"startTimeUnixNano": fmt.Sprintf("%d", s.StartTime.UnixNano()),
			"endTimeUnixNano":   fmt.Sprintf("%d", s.EndTime.UnixNano()),
			"attributes":        attrs,
			"status":            map[string]any{"code": statusCode, "message": s.Error},
		}
	}
	payload := map[string]any{
		"resourceSpans": []map[string]any{
			{
				"resource": map[string]any{
					"attributes": []map[string]any{
						{"key": "service.name", "value": map[string]any{"stringValue": o.ServiceName}},
					},
				},
				"scopeSpans": []map[string]any{
					{
						"scope": map[string]any{"name": "lyn-go"},
						"spans": otlpSpans,
					},
				},
			},
		},
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.Endpoint, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range o.Headers {
		req.Header.Set(k, v)
	}
	resp, err := o.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("otlp export returned HTTP %d", resp.StatusCode)
	}
	return nil
}

func otlpKind(k string) int {
	switch k {
	case "server":
		return 2
	case "client":
		return 3
	case "producer":
		return 4
	case "consumer":
		return 5
	default:
		return 1
	}
}
