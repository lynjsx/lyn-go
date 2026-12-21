package dev

import (
	"encoding/json"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/url"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/db"
)

const maxProfilerEntries = 80

// ProfiledRequest is one request as Studio's profiler shows it (the `entries` of the profiler action,
// docs/studio-api.md). Headers, query values and payloads are redacted.
type ProfiledRequest struct {
	ID         string            `json:"id"`
	Time       string            `json:"time"`      // 15:04:05.000
	Timestamp  float64           `json:"timestamp"` // seconds since the epoch
	Method     string            `json:"method"`
	URI        string            `json:"uri"`
	Path       string            `json:"path"`
	IP         string            `json:"ip"`
	Status     int               `json:"status"`
	DurationMs float64           `json:"durationMs"`
	MemoryMb   float64           `json:"memoryMb"`
	Kind       string            `json:"kind"`
	Route      ProfiledRoute     `json:"route"`
	Params     ProfiledParams    `json:"params"`
	Headers    map[string]string `json:"headers"`
	Context    ProfiledContext   `json:"context"`
	Response   ProfiledResponse  `json:"response"`
	QueryCount int               `json:"queryCount"`
	TotalSQLMs float64           `json:"totalSqlMs"`
	Queries    []lyn.QueryNote   `json:"queries"`
	Error      any               `json:"error"` // the message, or null
}

// ProfiledRoute is what a request matched.
type ProfiledRoute struct {
	Kind    string            `json:"kind"`
	Pattern string            `json:"pattern"`
	Handler string            `json:"handler"`
	Params  map[string]string `json:"params"`
}

// ProfiledParams are a request's inputs: query, path parameters and the RPC arguments (redacted).
type ProfiledParams struct {
	Query map[string]any    `json:"query"`
	Route map[string]string `json:"route"`
	Body  any               `json:"body"`
	RPC   any               `json:"rpc"`
}

// ProfiledContext is who made the request.
type ProfiledContext struct {
	User            map[string]any `json:"user"`
	IsImpersonating bool           `json:"isImpersonating"`
	Values          map[string]any `json:"values"`
}

// ProfiledResponse is what the app answered.
type ProfiledResponse struct {
	Status  int               `json:"status"`
	Size    int64             `json:"size"`
	Headers map[string]string `json:"headers"`
	Preview any               `json:"preview"`
}

// Profiler maintains a thread-safe 80-entry ring buffer of HTTP requests and SQL queries for Lyn Studio.
type Profiler struct {
	mu       sync.RWMutex
	requests []ProfiledRequest
	queries  []db.QueryLogEntry
	seq      atomic.Uint64
	// UserOf returns the signed-in user of a request (Studio sets it to its auth manager's)
	UserOf func(r *http.Request) (user map[string]any, impersonating bool)
}

// NewProfiler creates a new Profiler instance.
func NewProfiler() *Profiler {
	return &Profiler{}
}

// RecordRequest records an HTTP request with sensitive headers, query values and payloads redacted.
func (p *Profiler) RecordRequest(rec lyn.RequestRecord) {
	id := fmt.Sprintf("req-%d", p.seq.Add(1))
	uri := rec.URI
	if uri == "" {
		uri = rec.Path
	}
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	entry := ProfiledRequest{
		ID:         id,
		Time:       rec.Timestamp.Local().Format("15:04:05.000"),
		Timestamp:  float64(rec.Timestamp.UnixMicro()) / 1e6,
		Method:     rec.Method,
		URI:        RedactURL(uri),
		Path:       RedactURL(rec.Path),
		IP:         hostOnly(rec.IP),
		Status:     rec.Status,
		DurationMs: rec.DurationMs,
		MemoryMb:   math.Round(float64(mem.HeapAlloc)/1048576*10) / 10,
		Kind:       rec.Kind,
		Route: ProfiledRoute{
			Kind: rec.Kind, Pattern: rec.Pattern, Handler: rec.Handler, Params: nonNilStrings(rec.RouteParams),
		},
		Params: ProfiledParams{
			Query: redactedQuery(uri),
			Route: nonNilStrings(rec.RouteParams),
		},
		Headers: RedactHeaders(rec.Headers),
		Context: ProfiledContext{Values: map[string]any{}},
		Response: ProfiledResponse{
			Status:  rec.Status,
			Size:    rec.ResponseSize,
			Headers: RedactHeaders(rec.ResponseHeaders),
		},
		QueryCount: rec.QueryCount,
		TotalSQLMs: math.Round(rec.TotalSQLMs*100) / 100,
		Queries:    rec.Queries,
	}
	if entry.Queries == nil {
		entry.Queries = []lyn.QueryNote{}
	}
	if len(rec.RPCArgs) > 0 {
		var args any
		if json.Unmarshal(rec.RPCArgs, &args) == nil {
			args = RedactValue(args)
			entry.Params.Body = args
			entry.Params.RPC = map[string]any{"fn": rec.Handler, "args": args}
		}
	}
	if rec.ResponsePreview != "" {
		var v any
		if json.Unmarshal([]byte(rec.ResponsePreview), &v) == nil {
			entry.Response.Preview = RedactValue(v)
		} else {
			entry.Response.Preview = rec.ResponsePreview // a cut-off or text answer, as it is
		}
	}
	if rec.Error != "" {
		entry.Error = rec.Error
	}
	if p.UserOf != nil && rec.Request != nil {
		entry.Context.User, entry.Context.IsImpersonating = p.UserOf(rec.Request)
	}
	p.mu.Lock()
	p.requests = append(p.requests, entry)
	if len(p.requests) > maxProfilerEntries {
		p.requests = p.requests[len(p.requests)-maxProfilerEntries:]
	}
	p.mu.Unlock()
}

func hostOnly(addr string) string {
	if h, _, err := net.SplitHostPort(addr); err == nil {
		return h
	}
	return addr
}

func nonNilStrings(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}

// redactedQuery is the query string of uri as a map, sensitive values masked.
func redactedQuery(uri string) map[string]any {
	out := map[string]any{}
	_, q, ok := strings.Cut(uri, "?")
	if !ok {
		return out
	}
	vals, _ := url.ParseQuery(q)
	for k, v := range vals {
		switch {
		case containsAny(strings.ToLower(k), sensitiveQueryParts):
			out[k] = redacted
		case len(v) == 1:
			out[k] = v[0]
		default:
			out[k] = v
		}
	}
	return out
}

// RedactValue masks the values of sensitive keys (password, token, secret, ...) anywhere in decoded JSON.
func RedactValue(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			if containsAny(strings.ToLower(k), sensitiveHeaderParts) {
				out[k] = redacted
			} else {
				out[k] = RedactValue(val)
			}
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, val := range t {
			out[i] = RedactValue(val)
		}
		return out
	}
	return v
}

// RecordQuery records an SQL query execution.
func (p *Profiler) RecordQuery(q db.QueryLogEntry) {
	p.mu.Lock()
	p.queries = append(p.queries, q)
	if len(p.queries) > maxProfilerEntries {
		p.queries = p.queries[len(p.queries)-maxProfilerEntries:]
	}
	p.mu.Unlock()
}

// Snapshot returns recent requests (newest first) and recent SQL queries.
func (p *Profiler) Snapshot() ([]ProfiledRequest, []db.QueryLogEntry) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	reqs := make([]ProfiledRequest, len(p.requests))
	for i := range p.requests {
		reqs[len(p.requests)-1-i] = p.requests[i]
	}
	qs := make([]db.QueryLogEntry, len(p.queries))
	for i := range p.queries {
		qs[len(p.queries)-1-i] = p.queries[i]
	}
	return reqs, qs
}

// Entries returns the recorded requests, newest first.
func (p *Profiler) Entries() []ProfiledRequest {
	reqs, _ := p.Snapshot()
	return reqs
}

// Clear resets the recorded request and SQL query buffers.
func (p *Profiler) Clear() {
	p.mu.Lock()
	p.requests = nil
	p.queries = nil
	p.mu.Unlock()
}

const redacted = "••••••••"

// sensitiveHeaderParts: any header whose lower-cased name contains one of these is masked
// (Authorization, Proxy-Authorization, X-Auth-Token, Cookie, Set-Cookie, X-Api-Key, ...).
var sensitiveHeaderParts = []string{
	"auth", "cookie", "token", "secret", "key", "password", "passwd", "session",
	"csrf", "xsrf", "signature", "credential",
}

// sensitiveQueryParts: query parameters whose lower-cased name contains one of these are masked.
var sensitiveQueryParts = []string{
	"token", "key", "secret", "password", "passwd", "pwd", "signature", "sig", "code",
	"auth", "session", "credential", "state", "otp", "nonce",
}

func containsAny(s string, parts []string) bool {
	for _, p := range parts {
		if strings.Contains(s, p) {
			return true
		}
	}
	return false
}

// RedactHeaders masks sensitive HTTP headers before exposing them in Studio or error pages.
// URL-bearing headers (Referer, Location, Origin) get their sensitive query parameters masked.
func RedactHeaders(h http.Header) map[string]string {
	out := make(map[string]string, len(h))
	for k, vals := range h {
		lk := strings.ToLower(k)
		switch {
		case containsAny(lk, sensitiveHeaderParts):
			out[k] = redacted
		case lk == "referer" || lk == "location" || lk == "content-location":
			masked := make([]string, len(vals))
			for i, v := range vals {
				masked[i] = RedactURL(v)
			}
			out[k] = strings.Join(masked, ", ")
		default:
			out[k] = strings.Join(vals, ", ")
		}
	}
	return out
}

// RedactURL masks the values of sensitive query parameters (token, key, secret, password,
// signature, code, ...) in a URL or request URI, preserving everything else verbatim.
func RedactURL(raw string) string {
	base, query, ok := strings.Cut(raw, "?")
	if !ok {
		return raw
	}
	frag := ""
	if q, f, hasFrag := strings.Cut(query, "#"); hasFrag {
		query, frag = q, "#"+f
	}
	parts := strings.Split(query, "&")
	for i, part := range parts {
		name, _, hasVal := strings.Cut(part, "=")
		if !hasVal {
			continue
		}
		decoded, err := url.QueryUnescape(name)
		if err != nil {
			decoded = name
		}
		if containsAny(strings.ToLower(decoded), sensitiveQueryParts) {
			parts[i] = name + "=" + redacted
		}
	}
	return base + "?" + strings.Join(parts, "&") + frag
}
