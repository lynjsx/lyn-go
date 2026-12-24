package trace_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/src/db"
	"github.com/lynjsx/lyn-go/src/trace"
)

func TestKeptSpans(t *testing.T) {
	trace.Configure("shop", nil)
	trace.ClearRecent()
	defer trace.ClearRecent()
	ctx, parent := trace.Start(context.Background(), "parent")
	_, child := trace.Start(ctx, "child")
	child.End()
	parent.End()
	if spans, full := trace.Kept(); full || len(spans) != 2 || spans[0].Name != "child" {
		t.Errorf("%v %v", spans, full)
	}
	for range 1000 {
		_, sp := trace.Start(ctx, "more")
		sp.End()
	}
	if spans, full := trace.Kept(); !full || len(spans) != 1000 {
		t.Errorf("%d %v", len(spans), full)
	}
	trace.ClearRecent()
	if spans, full := trace.Kept(); full || len(spans) != 0 {
		t.Errorf("after clearing %d %v", len(spans), full)
	}
}

func TestQuietSpans(t *testing.T) {
	trace.Configure("shop", nil)
	trace.ClearRecent()
	defer trace.ClearRecent()
	quiet := trace.Quiet(context.Background(), true)
	_, tool := trace.Start(quiet, "tool")
	tool.End()
	_, again := trace.Start(trace.Quiet(quiet, false), "app")
	again.End()
	if spans, _ := trace.Kept(); len(spans) != 1 || spans[0].Name != "app" {
		t.Errorf("%v", spans)
	}
	trace.ClearRecent()
	h := trace.Middleware()(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	for _, path := range []string{"/_lyn/studio", "/_lyn/studio/api/live", "/_lyn/live", "/_lyn/hmr", "/_lyn/studios", "/_lyn/rpc", "/orders"} {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", path, nil))
	}
	spans, _ := trace.Kept()
	if len(spans) != 3 || spans[0].Name != "GET /_lyn/studios" || spans[1].Name != "GET /_lyn/rpc" || spans[2].Name != "GET /orders" {
		t.Errorf("%v", spans)
	}
}

// Attributes set after the end of a span don't race with who reads the kept one (run with -race).
func TestAttributesAfterTheEnd(t *testing.T) {
	trace.Configure("shop", nil)
	trace.ClearRecent()
	defer trace.ClearRecent()
	_, sp := trace.Start(context.Background(), "a", trace.Attr("n", 1))
	sp.End()
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := range 100 {
			sp.SetAttr("late", i)
		}
	}()
	for range 100 {
		spans, _ := trace.Kept()
		for name := range spans[0].Attributes {
			if name == "late" {
				t.Error("a kept span changes")
			}
		}
	}
	wg.Wait()
}

// A query belongs to the request it was made in, and lasts as long as it did.
func TestQueriesAreInTheirTrace(t *testing.T) {
	trace.Configure("shop", nil)
	conn, err := db.Connect("lyn_trace_stub", "slow")
	if err != nil {
		t.Fatal(err)
	}
	trace.InstrumentAll()
	defer trace.UninstrumentAll()
	trace.ClearRecent()
	defer trace.ClearRecent()
	ctx, sp := trace.Start(context.Background(), "GET /orders")
	before := time.Now()
	if _, err := conn.Exec(ctx, "SELECT slowly"); err != nil {
		t.Fatal(err)
	}
	took := time.Since(before)
	sp.End()
	spans, _ := trace.Kept()
	if len(spans) != 2 || spans[0].Name != "db.query" || spans[0].TraceID != spans[1].TraceID || spans[0].ParentSpanID != spans[1].SpanID {
		t.Fatalf("%+v", spans)
	}
	if q := spans[0]; q.DurationMs < 15 || q.DurationMs > float64(took.Milliseconds()+1) || q.StartTime.Before(before.Add(-time.Millisecond).UTC()) {
		t.Errorf("the query took %v of %v", q.DurationMs, took)
	}
}
