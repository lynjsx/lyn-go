package dev

import (
	"cmp"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"html"
	"maps"
	"math"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	masking "github.com/lynjsx/lyn-go/internal/mask"
	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/config"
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
	// PathParams are the route parameters in the (escaped) path of a page: the page a request came from had a path too.
	PathParams func(path string) map[string]string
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
	p.secretsOf(rec, uri).forget(&entry)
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

// secrets are the values one request sent under a name that says so. The request may repeat them where no name does:
// in its path (/reset/{token}), in the Referer of the next page, in an error or an answer.
type secrets map[string]bool

func (p *Profiler) secretsOf(rec lyn.RequestRecord, uri string) secrets {
	s := secrets{}
	for _, v := range config.SecretValues() { // an app may print its own settings
		if len(v) >= 8 { // (a page is full of the word "root")
			s[v] = true
		}
	}
	for name, v := range rec.RouteParams {
		s.find(name, v)
	}
	if p.PathParams != nil {
		for _, link := range []string{rec.Headers.Get("Referer"), rec.ResponseHeaders.Get("Location")} {
			if u, err := url.Parse(link); err == nil && u.Path != "" {
				for name, v := range p.PathParams(u.EscapedPath()) {
					s.find(name, v)
				}
			}
		}
	}
	query := func(q string) {
		values, _ := url.ParseQuery(q) // what it could read
		for name, list := range values {
			for _, v := range list {
				s.find(name, v)
			}
		}
	}
	_, q, _ := strings.Cut(uri, "?")
	query(q)
	if strings.HasPrefix(strings.ToLower(rec.Headers.Get("Content-Type")), "application/x-www-form-urlencoded") {
		query(rec.Body)
	}
	var body any
	if json.Unmarshal([]byte(rec.Body), &body) == nil {
		s.find("", body)
	}
	for _, call := range rec.RPC {
		var args any
		_ = json.Unmarshal(call.Args, &args)
		s.find("", args)
		if list, ok := args.([]any); ok && p.ParamsOf != nil {
			names, _ := p.ParamsOf(call.Fn)
			for i, v := range list[:min(len(list), len(names))] {
				s.find(names[i], v)
			}
		}
	}
	return s
}

// namesSecret is stricter than sensitiveKey: what such a name holds is masked everywhere, so ?key=title or
// ?author=Maya must not count.
func namesSecret(name string) bool {
	return containsAny(strings.NewReplacer("_", "", "-", "", " ", "").Replace(strings.ToLower(name)), []string{"password", "passwd", "pwd",
		"passphrase", "passcode", "secret", "token", "apikey", "accesskey", "privatekey", "credential", "authorization", "signature"})
}

// find adds the strings of v that a name says are secret. Ones so short that they are in every text are left.
func (s secrets) find(name string, v any) {
	switch t := v.(type) {
	case string:
		if len(t) >= 4 && namesSecret(name) {
			s[t] = true
		}
	case []any:
		for _, item := range t {
			s.find(name, item)
		}
	case map[string]any:
		for k, item := range t {
			if namesSecret(name) {
				k = name
			}
			s.find(k, item)
		}
	}
}

// mask replaces the secrets in a text, in each way that a URL, JSON or a page writes them.
func (s secrets) mask() func(text string) string {
	var pairs []string
	for _, v := range slices.SortedFunc(maps.Keys(s), func(a, b string) int { return cmp.Or(len(b)-len(a), strings.Compare(a, b)) }) {
		inJSON, _ := json.Marshal(v) // with \u003c for <, which others write as it is
		for _, written := range []string{v, url.PathEscape(v), url.QueryEscape(v), string(inJSON[1 : len(inJSON)-1]),
			strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(v), html.EscapeString(v)} {
			pairs = append(pairs, written, redacted)
		}
	}
	if len(pairs) == 0 {
		return func(text string) string { return reSecretText.ReplaceAllLiteralString(text, redacted) }
	}
	replace := strings.NewReplacer(pairs...)
	return func(text string) string { return reSecretText.ReplaceAllLiteralString(replace.Replace(text), redacted) }
}

// forget masks the secrets wherever else entry has them.
func (s secrets) forget(entry *ProfiledRequest) {
	mask := s.mask()
	entry.URI, entry.Path = mask(entry.URI), mask(entry.Path)
	entry.Params.Query, _ = maskText(entry.Params.Query, mask).(map[string]any)
	entry.Params.Body, entry.Params.RPC = maskText(entry.Params.Body, mask), maskText(entry.Params.RPC, mask)
	route := map[string]string{}
	for name, v := range entry.Params.Route {
		if namesSecret(name) {
			route[name] = redacted
		} else {
			route[name] = mask(v)
		}
	}
	entry.Params.Route = route
	if entry.Route != nil {
		entry.Route.Params = route
	}
	for _, headers := range []map[string]string{entry.Headers, entry.Response.Headers} {
		for name, v := range headers {
			headers[name] = mask(v)
		}
	}
	entry.Response.Preview = maskText(entry.Response.Preview, mask)
	if text, ok := entry.Error.(string); ok {
		entry.Error = masking.Secrets(mask(text))
	}
	entry.Queries = slices.Clone(entry.Queries)
	for i, q := range entry.Queries {
		if q.Bindings != nil {
			q.Bindings, _ = maskText(maskBindings(q.SQL, q.Bindings), mask).([]any)
		}
		q.SQL, q.Error = shortSQL(mask(q.SQL)), masking.Secrets(mask(q.Error))
		entry.Queries[i] = q
	}
}

// longestShownSQL is how many characters of a statement are kept.
const longestShownSQL = 100_000

// shortSQL is at most the start of a statement, which says so then. Its secrets are gone by then: half of one isn't found.
func shortSQL(text string) string {
	if short := masking.Cut(text, longestShownSQL); short != text {
		return short + " (cut at 100,000 characters)"
	}
	return text
}

// maskBindings shows a statement's values (db.Connection.LogBindings) without those of a secret column, and without
// texts whose column the statement doesn't tell.
func maskBindings(sqlText string, bindings []any) []any {
	out := make([]any, len(bindings))
	var positional []int // the bindings without a name
	for i, v := range bindings {
		if _, ok := v.(sql.NamedArg); !ok {
			positional = append(positional, i)
		}
	}
	byPosition, byName := placeholderColumns(sqlText, len(positional))
	show := func(v any, columns []string) any {
		value, err := driver.DefaultParameterConverter.ConvertValue(v) // of pointers, sql.NullString and the like
		if err != nil {
			return fmt.Sprintf("<%T>", v)
		}
		if b, ok := value.([]byte); ok {
			value = string(b)
		}
		_, text := value.(string)
		if value != nil && slices.ContainsFunc(columns, sensitiveKey) || text && slices.Contains(columns, unknownColumn) {
			return redacted
		}
		return value
	}
	for n, i := range positional {
		out[i] = show(bindings[i], byPosition[n])
	}
	for i, v := range bindings {
		if named, ok := v.(sql.NamedArg); ok {
			columns := append([]string{named.Name}, byName[named.Name]...)
			if byName == nil {
				columns = append(columns, unknownColumn)
			}
			out[i] = show(named.Value, columns)
		}
	}
	return out
}

// reSecretText is what is a secret wherever it stands: a JWT, a password's hash.
var reSecretText = regexp.MustCompile(`\beyJ[\w-]+\.[\w-]+\.[\w-]*|\$(?:2[abxy]|argon2id?|scrypt|pbkdf2[\w-]*)\$[^\s"'<>&]+`)

// maskText is mask of every string in decoded JSON.
func maskText(v any, mask func(string) string) any {
	switch t := v.(type) {
	case string:
		return mask(t)
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, item := range t {
			out[k] = maskText(item, mask)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, item := range t {
			out[i] = maskText(item, mask)
		}
		return out
	}
	return v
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
		case secretParam(k) || slices.ContainsFunc(v, holdsSecret):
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
	case string:
		if holdsSecret(t) && !strings.ContainsAny(t, " \n") { // an address
			if masked := RedactURL(t); masked != t {
				return masked
			}
			return redacted // (encoded as a whole)
		}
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

// secretParam reports whether a parameter of a URL or a form with this name holds a secret.
func secretParam(name string) bool {
	return containsAny(strings.ToLower(name), sensitiveQueryParts) || sensitiveKey(name)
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
// The sensitive parameters of URLs in the others (Referer, Location, Refresh, X-Forwarded-Uri, ...) are masked.
func RedactHeaders(h http.Header) map[string]string {
	out := make(map[string]string, len(h))
	for k, vals := range h {
		lk := strings.ToLower(k)
		if containsAny(lk, sensitiveHeaderParts) {
			out[k] = redacted
			continue
		}
		masked := make([]string, len(vals))
		for i, v := range vals {
			masked[i] = masking.Secrets(RedactURL(v))
		}
		out[k] = strings.Join(masked, ", ")
	}
	return out
}

// RedactURL masks the values of sensitive parameters (token, key, secret, password, signature, code, ...) in a URL or
// request URI, preserving everything else verbatim. A sign-in may hand its token over in the fragment (#access_token=...).
func RedactURL(raw string) string {
	base, frag, hasFrag := strings.Cut(raw, "#")
	base, query, hasQuery := strings.Cut(base, "?")
	if hasQuery {
		base += "?" + redactParams(query)
	}
	if hasFrag {
		base += "#" + redactParams(frag)
	}
	return base
}

// reParam is a parameter in the query of an address.
var reParam = regexp.MustCompile(`[?&;#]([^=&;?#\s]+)=[^&;#\s]`)

// holdsSecret reports whether a parameter's value is an address with a secret in its own query
// (/login?next=/reset?token=abc), however often it is encoded.
func holdsSecret(value string) bool {
	for range 4 {
		for _, m := range reParam.FindAllStringSubmatch(value, -1) {
			name, err := url.QueryUnescape(m[1])
			if err != nil {
				name = m[1]
			}
			if secretParam(name) {
				return true
			}
		}
		plain, err := url.PathUnescape(value)
		if err != nil || plain == value {
			return false
		}
		value = plain
	}
	return true // (encoded more often than any program does: what it says isn't known)
}

func redactParams(query string) string {
	parts := strings.Split(query, "&")
	for i, part := range parts {
		name, value, hasVal := strings.Cut(part, "=")
		if !hasVal {
			continue
		}
		decoded, err := url.QueryUnescape(name)
		if err != nil {
			decoded = name
		}
		if secretParam(decoded) || holdsSecret(value) {
			parts[i] = name + "=" + redacted
		}
	}
	return strings.Join(parts, "&")
}
