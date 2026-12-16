package dev

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/lyn-framework/lyn-go/lyn"
	"github.com/lyn-framework/lyn-go/src/db"
)

func TestProfilerRingBufferSnapshotClearAndRedaction(t *testing.T) {
	p := NewProfiler()

	// Empty snapshot
	reqs, qs := p.Snapshot()
	if len(reqs) != 0 || len(qs) != 0 {
		t.Fatalf("expected empty snapshot, got reqs=%d qs=%d", len(reqs), len(qs))
	}

	// Record more than maxProfilerEntries (80) requests and queries to test ring buffer eviction
	now := time.Now().UTC()
	for i := 1; i <= maxProfilerEntries+10; i++ {
		h := http.Header{}
		h.Set("Authorization", "Bearer secret-token")
		h.Set("Cookie", "sid=abc")
		h.Set("Set-Cookie", "sid=def")
		h.Set("X-Session-Token", "tok")
		h.Set("X-Webhook-Secret", "sec")
		h.Set("X-Api-Key", "key123")
		h.Add("Accept", "text/html")
		h.Add("Accept", "application/json")

		p.RecordRequest(lyn.RequestRecord{
			Method:     "GET",
			Path:       fmt.Sprintf("/item/%d", i),
			Status:     200,
			DurationMs: float64(i) * 0.5,
			Kind:       "page",
			Timestamp:  now,
			Headers:    h,
		})
		p.RecordQuery(db.QueryLogEntry{
			SQL:        fmt.Sprintf("SELECT %d", i),
			DurationMs: 1.25,
			Timestamp:  now,
		})
	}

	reqs, qs = p.Snapshot()
	if len(reqs) != maxProfilerEntries {
		t.Fatalf("expected %d requests after eviction, got %d", maxProfilerEntries, len(reqs))
	}
	if len(qs) != maxProfilerEntries {
		t.Fatalf("expected %d queries after eviction, got %d", maxProfilerEntries, len(qs))
	}

	// Verify newest-first order
	wantFirstPath := fmt.Sprintf("/item/%d", maxProfilerEntries+10)
	if reqs[0].Path != wantFirstPath {
		t.Fatalf("expected newest request %s first, got %s", wantFirstPath, reqs[0].Path)
	}
	wantFirstSQL := fmt.Sprintf("SELECT %d", maxProfilerEntries+10)
	if qs[0].SQL != wantFirstSQL {
		t.Fatalf("expected newest query %s first, got %s", wantFirstSQL, qs[0].SQL)
	}

	// Verify header redaction
	hdrs := reqs[0].Headers
	for _, sensitive := range []string{"Authorization", "Cookie", "Set-Cookie", "X-Session-Token", "X-Webhook-Secret", "X-Api-Key"} {
		if hdrs[sensitive] != "••••••••" {
			t.Fatalf("expected %s to be redacted, got %q", sensitive, hdrs[sensitive])
		}
	}
	if hdrs["Accept"] != "text/html, application/json" {
		t.Fatalf("unexpected non-sensitive Accept header: %q", hdrs["Accept"])
	}

	// Clear resets both buffers
	p.Clear()
	reqs, qs = p.Snapshot()
	if len(reqs) != 0 || len(qs) != 0 {
		t.Fatalf("expected empty snapshot after Clear, got reqs=%d qs=%d", len(reqs), len(qs))
	}
}
