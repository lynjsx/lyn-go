package dev

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/lyn-framework/lyn-go/lyn"
	"github.com/lyn-framework/lyn-go/src/db"
)

const maxProfilerEntries = 80

// ProfiledRequest pairs an HTTP RequestRecord with redacted headers.
type ProfiledRequest struct {
	ID         string            `json:"id"`
	Method     string            `json:"method"`
	Path       string            `json:"path"`
	Status     int               `json:"status"`
	DurationMs float64           `json:"durationMs"`
	Kind       string            `json:"kind"`
	Timestamp  string            `json:"timestamp"`
	Headers    map[string]string `json:"headers,omitempty"`
	Error      string            `json:"error,omitempty"`
}

// Profiler maintains a thread-safe 80-entry ring buffer of HTTP requests and SQL queries for Lyn Studio.
type Profiler struct {
	mu       sync.RWMutex
	requests []ProfiledRequest
	queries  []db.QueryLogEntry
	seq      atomic.Uint64
}

// NewProfiler creates a new Profiler instance.
func NewProfiler() *Profiler {
	return &Profiler{}
}

// RecordRequest records an HTTP request with sensitive headers redacted.
func (p *Profiler) RecordRequest(rec lyn.RequestRecord) {
	id := fmt.Sprintf("req-%d", p.seq.Add(1))
	entry := ProfiledRequest{
		ID:         id,
		Method:     rec.Method,
		Path:       RedactURL(rec.Path),
		Status:     rec.Status,
		DurationMs: rec.DurationMs,
		Kind:       rec.Kind,
		Timestamp:  rec.Timestamp.UTC().Format("15:04:05.000"),
		Headers:    RedactHeaders(rec.Headers),
		Error:      rec.Error,
	}
	p.mu.Lock()
	p.requests = append(p.requests, entry)
	if len(p.requests) > maxProfilerEntries {
		p.requests = p.requests[len(p.requests)-maxProfilerEntries:]
	}
	p.mu.Unlock()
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
