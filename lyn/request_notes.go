package lyn

import (
	"context"
	"encoding/json"
	"sync"
)

// What Studio's profiler shows about one request beyond its status and timing: the SQL it ran, the route it
// matched and the server function it called. The app collects these only while a profiler listens
// (App.OnRequest is set), so production pays nothing.

// QueryNote is one SQL statement a request ran.
type QueryNote struct {
	SQL        string  `json:"sql"`
	Bindings   []any   `json:"bindings"` // redacted to type placeholders unless the connection logs bindings
	Rows       int     `json:"rows"`     // rows read (SELECT) or affected (other statements), -1 when unknown
	DurationMs float64 `json:"durationMs"`
	Error      string  `json:"error,omitempty"`
}

// maxNotedQueries bounds the queries kept for one request (a loop over thousands of rows keeps the first ones).
const maxNotedQueries = 200

type requestNotes struct {
	mu      sync.Mutex
	queries []QueryNote
	dropped int
	totalMs float64
	rpcFn   string
	rpcArgs json.RawMessage
}

type requestNotesKey struct{}

func withRequestNotes(ctx context.Context) (context.Context, *requestNotes) {
	n := &requestNotes{}
	return context.WithValue(ctx, requestNotesKey{}, n), n
}

func notesFrom(ctx context.Context) *requestNotes {
	if ctx == nil {
		return nil
	}
	n, _ := ctx.Value(requestNotesKey{}).(*requestNotes)
	return n
}

// NoteQuery records a SQL statement for the profiler of the request ctx belongs to (src/db calls it). It does
// nothing outside a profiled request.
func NoteQuery(ctx context.Context, q QueryNote) {
	n := notesFrom(ctx)
	if n == nil {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.totalMs += q.DurationMs
	if len(n.queries) >= maxNotedQueries {
		n.dropped++
		return
	}
	n.queries = append(n.queries, q)
}

// NotingQueries reports whether ctx belongs to a request whose queries a profiler records.
func NotingQueries(ctx context.Context) bool { return notesFrom(ctx) != nil }

func noteRPC(ctx context.Context, fn string, args json.RawMessage) {
	if n := notesFrom(ctx); n != nil {
		n.mu.Lock()
		n.rpcFn, n.rpcArgs = fn, append(json.RawMessage(nil), args...)
		n.mu.Unlock()
	}
}

func (n *requestNotes) snapshot() (queries []QueryNote, count int, totalMs float64, fn string, args json.RawMessage) {
	if n == nil {
		return nil, 0, 0, "", nil
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]QueryNote(nil), n.queries...), len(n.queries) + n.dropped, n.totalMs, n.rpcFn, n.rpcArgs
}
