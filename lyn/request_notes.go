package lyn

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"sync"
)

// What Studio's profiler shows about one request beyond its status and timing: the SQL it ran, the route it
// matched and the server function it called. The app collects these only while a profiler listens
// (App.OnRequest is set), so production pays nothing.

// QueryNote is one SQL statement a request ran.
type QueryNote struct {
	Connection string  `json:"connection"` // its name: "default"
	SQL        string  `json:"sql"`
	Bindings   []any   `json:"bindings"` // redacted to type placeholders unless the connection logs bindings
	Rows       int     `json:"rows"`     // rows read (SELECT) or affected (other statements), -1 when unknown
	DurationMs float64 `json:"durationMs"`
	Time       float64 `json:"time"` // when it had run, in seconds since the epoch
	Error      string  `json:"error,omitempty"`
}

// maxNotedQueries bounds the queries kept for one request (a loop over thousands of rows keeps the first ones).
const maxNotedQueries = 200

type requestNotes struct {
	mu      sync.Mutex
	queries []QueryNote
	dropped int
	totalMs float64
	rpc     []RPCNote
	batch   bool
}

// RPCNote is one call of a server function in a request, with its arguments as they were sent.
type RPCNote struct {
	Fn   string          `json:"fn"`
	Args json.RawMessage `json:"args,omitempty"`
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

func noteRPC(ctx context.Context, fn string, args json.RawMessage, batch bool) {
	if n := notesFrom(ctx); n != nil {
		n.mu.Lock()
		n.rpc = append(n.rpc, RPCNote{Fn: fn, Args: append(json.RawMessage(nil), args...)})
		n.batch = batch
		n.mu.Unlock()
	}
}

func (n *requestNotes) snapshot() (queries []QueryNote, count int, totalMs float64, rpc []RPCNote, batch bool) {
	if n == nil {
		return nil, 0, 0, nil, false
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]QueryNote(nil), n.queries...), len(n.queries) + n.dropped, n.totalMs, append([]RPCNote(nil), n.rpc...), n.batch
}

// bodyNote keeps the start of a request body while its handler reads it: the profiler never reads one itself.
type bodyNote struct {
	io.ReadCloser
	mu    sync.Mutex
	start []byte
}

func (b *bodyNote) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.mu.Lock()
	if room := ProfiledBodyBytes - len(b.start); room > 0 && n > 0 {
		b.start = append(b.start, p[:min(room, n)]...)
	}
	b.mu.Unlock()
	return n, err
}

func (b *bodyNote) String() string {
	if b == nil {
		return ""
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.start)
}

// notableBody reports whether a profiler may keep a request body of this content type: JSON and forms, not files.
func notableBody(contentType string) bool {
	ct := strings.ToLower(contentType)
	return strings.Contains(ct, "json") || strings.HasPrefix(ct, "application/x-www-form-urlencoded")
}
