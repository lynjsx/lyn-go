package live

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/db"
)

type secCtxKey string

func TestTrackReadsNoCrossRequestMisattribution(t *testing.T) {
	m := NewManager()
	m.Watch("orders")
	m.Watch("invoices")
	bg := context.Background()
	ctxA := context.WithValue(bg, secCtxKey("req"), "A")

	// While request A is tracking, an unrelated request reads "invoices" with its own context.
	// The old implementation fell back to "the last tracker" and leaked it into A.
	chs, _ := m.TrackReads(ctxA, func() {
		m.handleRead(context.WithValue(bg, secCtxKey("req"), "B"), db.ReadEvent{Table: "invoices"})
		m.handleRead(ctxA, db.ReadEvent{Table: "orders"})
		m.handleRead(nil, db.ReadEvent{Table: "orders"}) //nolint:staticcheck // nil ctx is ignored
	})
	if len(chs) != 1 || chs[0] != "orders" {
		t.Fatalf("expected only [orders] for request A, got %v", chs)
	}

	// TrackReadsContext: the tracker travels in the context, so derived contexts are exact.
	var stale context.Context
	chs, _ = m.TrackReadsContext(ctxA, func(ctx context.Context) {
		stale = ctx
		txCtx, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		m.handleRead(txCtx, db.ReadEvent{Table: "invoices"})
	})
	if len(chs) != 1 || chs[0] != "invoices" {
		t.Fatalf("expected derived-context read attributed, got %v", chs)
	}

	// A tracker context that outlived its TrackReadsContext call must not record anywhere.
	chs, _ = m.TrackReads(ctxA, func() {
		m.handleRead(context.WithValue(stale, secCtxKey("x"), 1), db.ReadEvent{Table: "invoices"})
	})
	if len(chs) != 0 {
		t.Fatalf("expected stale tracker read dropped, got %v", chs)
	}

	// Legacy TrackReads with a request context: derived contexts carrying the same
	// *http.Request are attributed; another request's context is not.
	reqA := httptest.NewRequest(http.MethodGet, "/a", nil)
	reqB := httptest.NewRequest(http.MethodGet, "/b", nil)
	rctxA := lyn.WithHTTP(bg, nil, reqA)
	rctxB := lyn.WithHTTP(bg, nil, reqB)
	chs, _ = m.TrackReads(rctxA, func() {
		m.handleRead(context.WithValue(rctxA, secCtxKey("tx"), 1), db.ReadEvent{Table: "orders"})
		m.handleRead(context.WithValue(rctxB, secCtxKey("tx"), 1), db.ReadEvent{Table: "invoices"})
	})
	if len(chs) != 1 || chs[0] != "orders" {
		t.Fatalf("expected request-scoped attribution [orders], got %v", chs)
	}

	// nil ctx passed to TrackReadsContext is tolerated.
	if chs, _ := m.TrackReadsContext(nil, func(context.Context) {}); len(chs) != 0 { //nolint:staticcheck
		t.Fatalf("unexpected channels %v", chs)
	}
}

func TestConcurrentTrackReadsContextIsolation(t *testing.T) {
	m := NewManager()
	m.Watch("orders")
	m.Watch("invoices")
	var wg sync.WaitGroup
	var bad atomic.Int32
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			table := "orders"
			if i%2 == 1 {
				table = "invoices"
			}
			chs, _ := m.TrackReadsContext(context.Background(), func(ctx context.Context) {
				for j := 0; j < 20; j++ {
					m.handleRead(context.WithValue(ctx, secCtxKey("j"), j), db.ReadEvent{Table: table})
				}
			})
			if len(chs) != 1 || chs[0] != table {
				bad.Add(1)
			}
		}(i)
	}
	wg.Wait()
	if bad.Load() != 0 {
		t.Fatalf("%d concurrent trackers saw foreign reads", bad.Load())
	}
}

// gatedWriter blocks Write calls while gated so the SSE loop stalls and the buffer overflows.
type gatedWriter struct {
	mu    sync.Mutex
	buf   bytes.Buffer
	hdr   http.Header
	gated atomic.Bool
	gate  chan struct{}
}

func (g *gatedWriter) Header() http.Header { return g.hdr }
func (g *gatedWriter) WriteHeader(int)     {}
func (g *gatedWriter) Flush()              {}
func (g *gatedWriter) Write(b []byte) (int, error) {
	if g.gated.Load() {
		<-g.gate
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.buf.Write(b)
}
func (g *gatedWriter) String() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.buf.String()
}

type flakyTransport struct {
	*MemoryTransport
	failAfter atomic.Int32
}

func (f *flakyTransport) EventsSince(ctx context.Context, chs []string, since int64) ([]Event, int64, error) {
	if f.failAfter.Add(-1) < 0 {
		return nil, since, errors.New("transport down")
	}
	return f.MemoryTransport.EventsSince(ctx, chs, since)
}

func runOverflowSSE(t *testing.T, m *Manager, publish int, waitFor string) string {
	t.Helper()
	m.Channel("orders", func(*http.Request, map[string]string) bool { return true }, false)
	gw := &gatedWriter{hdr: make(http.Header), gate: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := httptest.NewRequest(http.MethodGet, "/_lyn/live?channels=orders&stream=1", nil).WithContext(ctx)
	done := make(chan struct{})
	go func() { defer close(done); m.ServeHTTP(gw, req) }()

	deadline := time.Now().Add(3 * time.Second)
	for !strings.Contains(gw.String(), ": cursor") {
		if time.Now().After(deadline) {
			t.Fatal("SSE stream never started")
		}
		time.Sleep(2 * time.Millisecond)
	}
	gw.gated.Store(true)
	for i := 1; i <= publish; i++ {
		if _, err := m.Publish(context.Background(), "orders", map[string]any{"n": i}); err != nil {
			t.Fatal(err)
		}
	}
	close(gw.gate)
	for !strings.Contains(gw.String(), waitFor) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %q; got %d bytes", waitFor, len(gw.String()))
		}
		time.Sleep(2 * time.Millisecond)
	}
	cancel()
	<-done
	return gw.String()
}

func TestLiveSSEOverflowRefetchesInsteadOfSkipping(t *testing.T) {
	m := NewManager()
	const n, base = 300, 1 << 50 // (a number that the clock hasn't reached)
	m.transport.(*MemoryTransport).seq = base
	out := runOverflowSSE(t, m, n, fmt.Sprintf("id: %d\n", base+n))
	for i := 1; i <= n; i++ {
		if c := strings.Count(out, fmt.Sprintf("id: %d\n", base+i)); c != 1 {
			t.Fatalf("event %d delivered %d times (expected exactly once)", i, c)
		}
	}
}

func TestLiveSSEOverflowTransportErrorEmitsResync(t *testing.T) {
	m := NewManager()
	ft := &flakyTransport{MemoryTransport: NewMemoryTransport()}
	ft.failAfter.Store(1) // initial catch-up succeeds, overflow refetch fails
	m.UseTransport(ft)
	out := runOverflowSSE(t, m, 120, "event: resync")
	if !strings.Contains(out, "event: resync") {
		t.Fatal("expected resync event")
	}
}

func TestSentIDsBounded(t *testing.T) {
	s := newSentIDs(3)
	for i := int64(1); i <= 5; i++ {
		if !s.add(Event{ID: i}) {
			t.Fatalf("id %d should be new", i)
		}
	}
	if s.add(Event{ID: 5}) || !s.add(Event{ID: 1}) || len(s.seen) != 3 {
		t.Fatalf("unexpected sentIDs state: %+v", s)
	}
}

func TestLiveRejectsCrossSiteOriginBeforeGuards(t *testing.T) {
	m := NewManager()
	guardCalls := 0
	m.Channel("orders", func(*http.Request, map[string]string) bool { guardCalls++; return true }, false)

	req := httptest.NewRequest(http.MethodGet, "/_lyn/live?channels=orders", nil)
	req.Host = "app.example.com"
	req.Header.Set("Origin", "https://evil.example")
	rec := httptest.NewRecorder()
	m.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden || guardCalls != 0 {
		t.Fatalf("expected 403 before guard, got %d guardCalls=%d", rec.Code, guardCalls)
	}

	req.Header.Set("Origin", "https://app.example.com")
	rec = httptest.NewRecorder()
	m.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected same-origin 200, got %d", rec.Code)
	}

	m.SetAllowedOrigins("https://evil.example")
	req.Header.Set("Origin", "https://evil.example")
	rec = httptest.NewRecorder()
	m.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected explicitly allowed origin 200, got %d", rec.Code)
	}
	m.Reset()
	if m.allowedOrigins != nil {
		t.Fatal("Reset must clear allowed origins")
	}
}

func TestLiveSSEConnectionCaps(t *testing.T) {
	m := NewManager()
	m.Channel("orders", func(*http.Request, map[string]string) bool { return true }, false)
	m.SetConnectionLimits(-1, 1)
	srv := httptest.NewServer(m)
	defer srv.Close()

	resp1, err := http.Get(srv.URL + "/_lyn/live?channels=orders&stream=1")
	if err != nil {
		t.Fatal(err)
	}
	defer resp1.Body.Close()
	_, _ = bufio.NewReader(resp1.Body).ReadString('\n')

	resp2, err := http.Get(srv.URL + "/_lyn/live?channels=orders&stream=1")
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("expected 429 at per-IP cap, got %d", resp2.StatusCode)
	}
	// JSON polling is not capped.
	resp3, err := http.Get(srv.URL + "/_lyn/live?channels=orders")
	if err != nil {
		t.Fatal(err)
	}
	resp3.Body.Close()
	if resp3.StatusCode != http.StatusOK {
		t.Fatalf("expected JSON poll 200, got %d", resp3.StatusCode)
	}
}

func TestMemoryTransportChannelIndexPruned(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1700000000, 0)
	mt := NewMemoryTransport(2)
	mt.now = func() time.Time { return now }
	for i := 0; i < 100; i++ {
		if _, err := mt.Publish(ctx, fmt.Sprintf("ch-%d", i), "e", nil); err != nil {
			t.Fatal(err)
		}
	}
	if len(mt.chCursor) != 2 {
		t.Fatalf("expected chCursor bounded by retained events (2), got %d", len(mt.chCursor))
	}
	// A channel whose latest event is still retained keeps its index entry.
	_, _ = mt.Publish(ctx, "busy", "e", nil)
	_, _ = mt.Publish(ctx, "busy", "e", nil)
	_, _ = mt.Publish(ctx, "busy", "e", nil)
	if len(mt.chCursor) != 1 || mt.chCursor["busy"] != mt.seq {
		t.Fatalf("unexpected chCursor %v", mt.chCursor)
	}
	evs, _, _ := mt.EventsSince(ctx, []string{"busy"}, 0)
	if len(evs) != 2 {
		t.Fatalf("expected 2 retained busy events, got %d", len(evs))
	}
	now = now.Add(time.Hour)
	if n, _ := mt.Prune(ctx, time.Minute); n != 2 || len(mt.chCursor) != 0 {
		t.Fatalf("expected prune to clear chCursor, removed=%d chCursor=%v", n, mt.chCursor)
	}
}

func TestHubTokenDomainSeparation(t *testing.T) {
	now := time.Unix(1700000000, 0)
	secret := "shared-secret"
	// A token in the generic shape (as minted by auth bearer tokens / OAuth state with the
	// same secret) must not verify as a live hub token.
	payload, _ := json.Marshal(map[string]any{"channels": []string{"orders"}, "exp": now.Add(time.Hour).Unix(), "sub": "u1"})
	b64 := base64.RawURLEncoding.EncodeToString(payload)
	generic := b64 + "." + computeTestHMAC(b64, secret)
	if _, err := verifyHubToken(generic, secret, now); err == nil {
		t.Fatal("generic-shape token without domain separation must not verify")
	}
	// Even with the right MAC domain, a payload without typ is rejected.
	if _, err := verifyHubToken(b64+"."+hubTokenMAC(b64, secret), secret, now); err == nil || !strings.Contains(err.Error(), "wrong token type") {
		t.Fatalf("expected wrong token type error, got %v", err)
	}
	// And a real hub token does not verify under the generic (undomained) MAC.
	tok, err := signHubToken([]string{"orders"}, time.Minute, secret, now)
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.SplitN(tok, ".", 2)
	if computeTestHMAC(parts[0], secret) == parts[1] {
		t.Fatal("hub token MAC must differ from a generic HMAC over the payload")
	}
	raw, _ := base64.RawURLEncoding.DecodeString(parts[0])
	if !strings.Contains(string(raw), `"typ":"lyn-live-hub"`) {
		t.Fatalf("expected typ claim, got %s", raw)
	}
	if chs, err := verifyHubToken(tok, secret, now); err != nil || len(chs) != 1 {
		t.Fatalf("round trip failed: %v %v", chs, err)
	}
}

func TestRedisPublishIsSingleAtomicEval(t *testing.T) {
	ctx := context.Background()
	srv := startMockRedis(t, "")
	rt := NewRedisTransport(srv.addr(), "", 0, "atom", 1000, time.Minute)
	rt.now = func() time.Time { return time.Unix(0, 0) } // the numbers begin at 1
	defer rt.Close()

	var wg sync.WaitGroup
	for i := 0; i < 25; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if _, err := rt.Publish(ctx, "orders", "e", i); err != nil {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()

	srv.mu.Lock()
	for _, c := range srv.commands {
		switch strings.ToUpper(c[0]) {
		case "INCR", "ZADD", "PUBLISH", "ZREMRANGEBYRANK", "EXPIRE":
			srv.mu.Unlock()
			t.Fatalf("publish must not issue separate %s round-trips (race window)", c[0])
		case "EVAL":
			if c[2] != "3" || c[8] != "60" {
				srv.mu.Unlock()
				t.Fatalf("unexpected EVAL args %v", c[2:])
			}
		}
	}
	srv.mu.Unlock()

	evs, cur, err := rt.EventsSince(ctx, []string{"orders"}, 0)
	if err != nil || cur != 25 || len(evs) != 25 {
		t.Fatalf("expected 25 events, got %d cur=%d err=%v", len(evs), cur, err)
	}
	for i, ev := range evs {
		if ev.ID != int64(i+1) || ev.Channel != "orders" || ev.Event != "e" {
			t.Fatalf("unexpected event %d: %+v", i, ev)
		}
	}

	// Sub-second TTL rounds up to 1s; unmarshalable payload errors before any round-trip.
	rt2 := NewRedisTransport(srv.addr(), "", 0, "atom2", 10, 100*time.Millisecond)
	defer rt2.Close()
	if _, err := rt2.Publish(ctx, "x", "e", nil); err != nil {
		t.Fatal(err)
	}
	srv.mu.Lock()
	last := srv.commands[len(srv.commands)-1]
	srv.mu.Unlock()
	if last[8] != "1" {
		t.Fatalf("expected ttl rounded to 1s, got %q", last[8])
	}
	if _, err := rt2.Publish(ctx, "x", "e", make(chan int)); err == nil {
		t.Fatal("expected marshal error")
	}
}
