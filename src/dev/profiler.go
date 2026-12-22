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
	Route      *ProfiledRoute    `json:"route"` // null when the request reached no page, endpoint or server function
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

// ProfiledParams are a request's inputs: query, path parameters, body and server function calls (redacted).
// For a call, body and rpc are both {fn, args}, or {batch: [{fn, args}, ...]}.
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
	// ParamsOf names a server function's parameters, in order. A browser sends arguments by position, so
	// the names say which of them are secrets.
	ParamsOf func(fn string) (names []string, ok bool)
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
	if rec.Handler != "" || rec.Pattern != "" {
		entry.Route = &ProfiledRoute{Kind: rec.Kind, Pattern: rec.Pattern, Handler: rec.Handler, Params: nonNilStrings(rec.RouteParams)}
	}
	if entry.Queries == nil {
		entry.Queries = []lyn.QueryNote{}
	}
	switch {
	case len(rec.RPC) > 0:
		calls := make([]any, len(rec.RPC))
		for i, c := range rec.RPC {
			calls[i] = map[string]any{"fn": c.Fn, "args": p.redactedArgs(c)}
		}
		if rec.RPCBatch {
			entry.Params.RPC = map[string]any{"batch": calls}
		} else {
			entry.Params.RPC = calls[0]
		}
		entry.Params.Body = entry.Params.RPC
	case rec.Body != "":
		entry.Params.Body = redactedBody(rec.Body, rec.Headers.Get("Content-Type"))
	}
	if rec.ResponsePreview != "" {
		entry.Response.Preview = redactedPreview(rec.ResponsePreview, rec.ResponseHeaders.Get("Content-Type"))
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

// redactedArgs is the arguments of a call with its secrets masked: by the parameter's name for arguments sent
// by position, and every string of a function whose parameters are unknown.
func (p *Profiler) redactedArgs(call lyn.RPCNote) any {
	var args any
	if len(call.Args) == 0 || json.Unmarshal(call.Args, &args) != nil {
		return []any{}
	}
	list, ok := args.([]any)
	if !ok {
		return RedactValue(args)
	}
	var names []string
	known := false
	if p.ParamsOf != nil {
		names, known = p.ParamsOf(call.Fn)
	}
	out := make([]any, len(list))
	for i, v := range list {
		switch {
		case !known || i >= len(names):
			out[i] = maskStrings(v)
		case sensitiveKey(names[i]):
			out[i] = redacted
		default:
			out[i] = RedactValue(v)
		}
	}
	return out
}

// maskStrings masks every string in decoded JSON.
func maskStrings(v any) any {
	switch t := v.(type) {
	case string:
		return redacted
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			out[k] = maskStrings(val)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, val := range t {
			out[i] = maskStrings(val)
		}
		return out
	}
	return v
}

// maxPreviewBytes is how much of a body Studio shows.
const maxPreviewBytes = 4096

// redactedBody is a JSON or form request body as decoded values, secrets masked. One that can't be decoded
// (it was cut, or isn't what it says) isn't shown: a secret in it couldn't be found.
func redactedBody(body, contentType string) any {
	if strings.HasPrefix(strings.ToLower(contentType), "application/x-www-form-urlencoded") {
		if len(body) >= lyn.ProfiledBodyBytes {
			return fmt.Sprintf("(a form of %d KB or more: not shown)", lyn.ProfiledBodyBytes>>10)
		}
		return redactedQuery("?" + body)
	}
	return redactedJSON(body)
}

// redactedPreview is what Studio shows of an answer: decoded JSON with its secrets masked, or plain text.
func redactedPreview(preview, contentType string) any {
	if !strings.Contains(strings.ToLower(contentType), "json") {
		return cutText(preview)
	}
	v := redactedJSON(preview)
	if b, err := json.Marshal(v); err == nil && len(b) > maxPreviewBytes {
		return cutText(string(b))
	}
	return v
}

func redactedJSON(text string) any {
	var v any
	if err := json.Unmarshal([]byte(text), &v); err != nil {
		if len(text) >= lyn.ProfiledBodyBytes {
			return fmt.Sprintf("(JSON of %d KB or more: not shown)", lyn.ProfiledBodyBytes>>10)
		}
		return "(not valid JSON: not shown)"
	}
	return RedactValue(v)
}

func cutText(s string) string {
	if len(s) <= maxPreviewBytes {
		return s
	}
	return strings.ToValidUTF8(s[:maxPreviewBytes], "") + "…"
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
		case containsAny(strings.ToLower(k), sensitiveQueryParts), sensitiveKey(k):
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
			if sensitiveKey(k) {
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

// sensitiveKey reports whether a JSON key or a parameter of this name holds a secret.
func sensitiveKey(name string) bool {
	k := strings.ToLower(name)
	switch k {
	case "pass", "pin", "otp", "cvv", "cvc", "ssn":
		return true
	}
	return containsAny(k, sensitiveHeaderParts) || containsAny(k, sensitiveKeyParts)
}

// sensitiveKeyParts: besides sensitiveHeaderParts, what a secret's name in a JSON body or a parameter list contains.
var sensitiveKeyParts = []string{"pwd", "passphrase", "passcode", "creditcard", "credit_card", "cardnumber", "card_number"}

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
