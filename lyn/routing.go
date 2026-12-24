package lyn

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"reflect"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/lynjsx/lyn-go/internal/mask"
	"github.com/lynjsx/lyn-go/src/jsonx"
)

// LayoutFunc wraps a child Node inside a layout component.
type LayoutFunc func(rc *RenderContext, children Node) Node

// PageRoute maps a URL pattern to a page component and its nested layouts.
type PageRoute struct {
	Component   string                                                     `json:"component"`
	SourceFile  string                                                     `json:"sourceFile,omitempty"`
	Pattern     string                                                     `json:"pattern"`
	Params      []ParamMeta                                                `json:"params,omitempty"`
	Layouts     []string                                                   `json:"layouts,omitempty"` // outermost -> innermost
	Auth        *AuthMeta                                                  `json:"auth,omitempty"`
	Permissions []PermissionMeta                                           `json:"permissions,omitempty"`
	RateLimit   *RateLimitMeta                                             `json:"rateLimit,omitempty"`
	Middleware  []string                                                   `json:"middleware,omitempty"`
	Render      func(rc *RenderContext, pathParams map[string]string) Node `json:"-"`
}

// Response lets JSON endpoints return custom HTTP status codes, headers, and bodies.
type Response struct {
	Status  int
	Headers http.Header
	Body    []byte
}

// JSONResponse builds a JSON Response.
func JSONResponse(status int, v any) *Response {
	b, err := jsonx.Marshal(v)
	if err != nil {
		log.Printf("lyn: can't encode the JSON response: %s", logError(err))
		status = http.StatusInternalServerError
		b, _ = jsonx.Marshal(map[string]any{"error": "Internal server error: the response can't be encoded as JSON"})
	}
	h := make(http.Header)
	h.Set("Content-Type", "application/json; charset=utf-8")
	return &Response{Status: status, Headers: h, Body: b}
}

// TextResponse builds a plain text Response.
func TextResponse(status int, text string) *Response {
	h := make(http.Header)
	h.Set("Content-Type", "text/plain; charset=utf-8")
	return &Response{Status: status, Headers: h, Body: []byte(text)}
}

// NoContentResponse builds a 204 No Content Response.
func NoContentResponse() *Response {
	return &Response{Status: http.StatusNoContent, Headers: make(http.Header)}
}

// EndpointRoute maps an HTTP method + URL pattern to a Go JSON endpoint function.
type EndpointRoute struct {
	Name        string                                                                                              `json:"name"`
	SourceFile  string                                                                                              `json:"sourceFile,omitempty"`
	Description string                                                                                              `json:"description,omitempty"`
	Method      string                                                                                              `json:"method"`
	Pattern     string                                                                                              `json:"pattern"`
	Params      []ParamMeta                                                                                         `json:"params,omitempty"`
	Auth        *AuthMeta                                                                                           `json:"auth,omitempty"`
	Permissions []PermissionMeta                                                                                    `json:"permissions,omitempty"`
	Admin       *AdminMeta                                                                                          `json:"admin,omitempty"`
	RateLimit   *RateLimitMeta                                                                                      `json:"rateLimit,omitempty"`
	Middleware  []string                                                                                            `json:"middleware,omitempty"`
	Handle      func(ctx context.Context, pathParams map[string]string, query url.Values, body []byte) (any, error) `json:"-"`
}

// RouteTable stores all registered pages, layouts, NotFound handler, and JSON endpoints.
type RouteTable struct {
	mu        sync.RWMutex
	pages     []PageRoute
	endpoints []EndpointRoute
	layouts   map[string]LayoutFunc
	notFound  *PageRoute
	version   string
}

// DefaultRoutes is the global RouteTable populated by generated `lyn_app_gen.go`.
var DefaultRoutes = NewRouteTable()

// NewRouteTable creates a new RouteTable.
func NewRouteTable() *RouteTable {
	return &RouteTable{
		layouts: make(map[string]LayoutFunc),
	}
}

// RegisterLayout registers a layout component by name on DefaultRoutes.
func RegisterLayout(name string, fn LayoutFunc) { DefaultRoutes.RegisterLayout(name, fn) }

// RegisterPage registers a page route on DefaultRoutes.
func RegisterPage(route PageRoute) { DefaultRoutes.RegisterPage(route) }

// RegisterNotFound registers the 404 NotFound page on DefaultRoutes.
func RegisterNotFound(route PageRoute) { DefaultRoutes.RegisterNotFound(route) }

// RegisterEndpoint registers a JSON API endpoint on DefaultRoutes.
func RegisterEndpoint(route EndpointRoute) { DefaultRoutes.RegisterEndpoint(route) }

func (rt *RouteTable) RegisterLayout(name string, fn LayoutFunc) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.layouts[name] = fn
}

func (rt *RouteTable) RegisterPage(route PageRoute) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	route.Pattern = normalizePattern(route.Pattern)
	rt.pages = append(rt.pages, route)
	sortPages(rt.pages)
	rt.recomputeVersionLocked()
}

func (rt *RouteTable) RegisterNotFound(route PageRoute) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.notFound = &route
}

func (rt *RouteTable) RegisterEndpoint(route EndpointRoute) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	route.Pattern = normalizePattern(route.Pattern)
	route.Method = strings.ToUpper(route.Method)
	if route.Method == "" {
		route.Method = http.MethodGet
	}
	rt.endpoints = append(rt.endpoints, route)
	sortEndpoints(rt.endpoints)
	rt.recomputeVersionLocked()
}

func (rt *RouteTable) recomputeVersionLocked() {
	h := sha256.New()
	for _, p := range rt.pages {
		h.Write([]byte(p.Component + ":" + p.Pattern + ";"))
	}
	for _, e := range rt.endpoints {
		h.Write([]byte(e.Method + ":" + e.Pattern + ";"))
	}
	rt.version = hex.EncodeToString(h.Sum(nil))[:12]
}

// Version returns the 12-char route/build fingerprint for `<meta name="lyn-version">`.
func (rt *RouteTable) Version() string {
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	if rt.version == "" {
		return "000000000000"
	}
	return rt.version
}

// Pages returns a copy of registered page routes.
func (rt *RouteTable) Pages() []PageRoute {
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	out := make([]PageRoute, len(rt.pages))
	copy(out, rt.pages)
	return out
}

// Endpoints returns a copy of registered JSON endpoints.
func (rt *RouteTable) Endpoints() []EndpointRoute {
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	out := make([]EndpointRoute, len(rt.endpoints))
	copy(out, rt.endpoints)
	return out
}

// MatchPage finds the first page route matching path, returning the route and extracted path params.
// reqPath is an escaped URL path (r.URL.EscapedPath()); every segment is unescaped exactly once.
func (rt *RouteTable) MatchPage(reqPath string) (*PageRoute, map[string]string, bool) {
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	norm := normalizePattern(reqPath)
	for i := range rt.pages {
		if params, ok := matchPattern(rt.pages[i].Pattern, norm); ok {
			p := rt.pages[i]
			return &p, params, true
		}
	}
	return nil, nil, false
}

// MatchEndpoint finds a JSON endpoint matching method and path, or reports allowed methods (for 405/OPTIONS).
// reqPath is an escaped URL path (r.URL.EscapedPath()); every segment is unescaped exactly once.
// HEAD requests match a GET endpoint when no explicit HEAD endpoint exists.
func (rt *RouteTable) MatchEndpoint(method, reqPath string) (*EndpointRoute, map[string]string, []string) {
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	norm := normalizePattern(reqPath)
	method = strings.ToUpper(method)
	var allowed []string
	var headFallback *EndpointRoute
	var headParams map[string]string
	for i := range rt.endpoints {
		params, ok := matchPattern(rt.endpoints[i].Pattern, norm)
		if !ok {
			continue
		}
		if rt.endpoints[i].Method == method {
			e := rt.endpoints[i]
			return &e, params, nil
		}
		if method == http.MethodHead && rt.endpoints[i].Method == http.MethodGet && headFallback == nil {
			e := rt.endpoints[i]
			headFallback, headParams = &e, params
		}
		allowed = append(allowed, rt.endpoints[i].Method)
	}
	if headFallback != nil {
		// HEAD is served by the GET endpoint (the body is discarded by ServeEndpointWith).
		return headFallback, headParams, nil
	}
	return nil, nil, allowed
}

// URL builds a URL for a named page component (matched by full name or short suffix e.g. "Product" or "Index").
func (rt *RouteTable) URL(component string, params map[string]any) string {
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	var matched *PageRoute
	for i := range rt.pages {
		c := rt.pages[i].Component
		if c == component || strings.HasSuffix(c, "."+component) || strings.HasSuffix(c, "/"+component) {
			matched = &rt.pages[i]
			break
		}
	}
	if matched == nil {
		return "/"
	}
	used := make(map[string]bool)
	segs := splitSegments(matched.Pattern)
	outSegs := make([]string, 0, len(segs))
	for _, seg := range segs {
		if strings.HasPrefix(seg, "{") && strings.HasSuffix(seg, "}") {
			name := seg[1 : len(seg)-1]
			used[name] = true
			val := ""
			if params != nil {
				if v, ok := params[name]; ok && v != nil {
					val = strVal(v)
				}
			}
			outSegs = append(outSegs, url.PathEscape(val))
		} else {
			outSegs = append(outSegs, seg)
		}
	}
	u := "/" + strings.Join(outSegs, "/")
	if len(params) > 0 {
		q := url.Values{}
		keys := make([]string, 0, len(params))
		for k := range params {
			if !used[k] {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		for _, k := range keys {
			v := params[k]
			if v == nil {
				continue
			}
			sv := strVal(v)
			if sv != "" {
				q.Set(k, sv)
			}
		}
		if encoded := q.Encode(); encoded != "" {
			u += "?" + encoded
		}
	}
	return u
}

// RenderPage renders a PageRoute (and its nested layouts) into a full HTML document.
func (rt *RouteTable) RenderPage(route *PageRoute, pathParams map[string]string, session *RenderSession, spa, hot, debug bool, nonce string) (status int, redirectURL string, htmlDoc string) {
	if route == nil {
		rt.mu.RLock()
		nf := rt.notFound
		rt.mu.RUnlock()
		if nf == nil {
			return http.StatusNotFound, "", "<!DOCTYPE html><html><head><meta charset=\"utf-8\"><title>Not Found</title></head><body><h1>404 Not Found</h1></body></html>"
		}
		session.Page.Status = http.StatusNotFound
		route = nf
	}

	var pageNode Node
	var redir *RedirectErr
	var notFound bool

	func() {
		defer func() {
			if rec := recover(); rec != nil {
				switch e := rec.(type) {
				case RedirectErr:
					redir = &e
				case *RedirectErr:
					redir = e
				case NotFoundErr:
					notFound = true
				case *NotFoundErr:
					notFound = true
				default:
					panic(rec)
				}
			}
		}()
		session.Page.Layer = 0
		rc := &RenderContext{Session: session, ComponentName: route.Component}
		pageNode = route.Render(rc, pathParams)
	}()

	if redir != nil {
		return redir.Status, redir.URL, ""
	}
	if notFound {
		rt.mu.RLock()
		nf := rt.notFound
		rt.mu.RUnlock()
		if nf != nil && nf.Component != route.Component {
			session.Page.Status = http.StatusNotFound
			return rt.RenderPage(nf, nil, session, spa, hot, debug, nonce)
		}
		return http.StatusNotFound, "", "<!DOCTYPE html><html><head><meta charset=\"utf-8\"><title>Not Found</title></head><body><h1>404 Not Found</h1></body></html>"
	}

	// Wrap inside-out through layouts (innermost -> outermost)
	body := pageNode
	rt.mu.RLock()
	layoutNames := make([]string, len(route.Layouts))
	copy(layoutNames, route.Layouts)
	layoutFns := make([]LayoutFunc, len(layoutNames))
	for i, name := range layoutNames {
		layoutFns[i] = rt.layouts[name]
	}
	rt.mu.RUnlock()

	for i := len(layoutNames) - 1; i >= 0; i-- {
		fn := layoutFns[i]
		if fn == nil {
			continue
		}
		name := layoutNames[i]
		slotWrapped := RawHTML(fmt.Sprintf(`<lyn-slot data-pe-slot="%s">%s</lyn-slot>`, EscapeAttr(name), Render(body)))
		session.Page.Layer = len(layoutNames) - i
		rc := &RenderContext{Session: session, ComponentName: name}
		body = fn(rc, slotWrapped)
	}

	bodyHTML := fmt.Sprintf(`<lyn-slot data-pe-slot="">%s</lyn-slot>`, Render(body))

	var head strings.Builder
	head.WriteString(`<meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">`)
	title := session.Page.Title
	if title == "" {
		title = "Lyn App"
	}
	head.WriteString("<title>")
	head.WriteString(Escape(title))
	head.WriteString("</title>")

	navMode := "ssr"
	if spa {
		navMode = "spa"
	}
	head.WriteString(fmt.Sprintf(`<meta name="lyn-navigation" content="%s">`, navMode))
	head.WriteString(fmt.Sprintf(`<meta name="lyn-layouts" content="%s">`, EscapeAttr(strings.Join(layoutNames, ","))))
	head.WriteString(fmt.Sprintf(`<meta name="lyn-version" content="%s">`, EscapeAttr(rt.Version())))
	head.WriteString(`<meta name="lyn-rpc" content="` + EscapeAttr(BasePath()) + `/_lyn/rpc">`)
	// Making the list reads the visitor's session and roles: only for a page whose browser code uses it.
	if session.asksForPermissions() && hasPermissionEvaluator() {
		perms := EffectivePermissions(session.Ctx)
		if perms == nil {
			perms = []string{}
		}
		if b, err := json.Marshal(perms); err == nil {
			head.WriteString(fmt.Sprintf(`<meta name="lyn-permissions" content="%s">`, EscapeAttr(string(b))))
		}
	}
	if hot {
		head.WriteString(`<meta name="lyn-hmr" content="` + EscapeAttr(BasePath()) + `/_lyn/hmr">`)
	}
	head.WriteString(`<style>lyn-slot{display:contents}</style>`)
	for _, h := range session.Page.Head {
		head.WriteString(h)
	}

	scripts := BuildScripts(session, spa, hot, debug, nonce)

	doc := "<!DOCTYPE html><html><head>" + head.String() + "</head><body>" + bodyHTML + scripts + "</body></html>"
	return session.Page.Status, "", doc
}

// EndpointOptions configures ServeEndpointWith.
type EndpointOptions struct {
	// Enforcer applies //lyn:auth, //lyn:ratelimit and //lyn:middleware directives.
	Enforcer PolicyEnforcer
	// Debug exposes internal error details in responses (development only).
	Debug bool
	// MaxBodyBytes caps JSON request bodies (0 = DefaultMaxRPCBodyBytes, 1 MiB). Larger bodies get 413.
	MaxBodyBytes int64
	// MaxUploadBytes caps multipart/form-data request bodies (0 = DefaultMaxUploadBytes, 32 MiB;
	// negative = unlimited). Larger bodies get 413.
	MaxUploadBytes int64
	// UploadMemoryLimit is the per-file in-memory threshold for uploads (0 =
	// DefaultUploadMemoryLimit, 8 MiB; negative = keep every file on disk). Larger files
	// stay in a temporary file (UploadedFile.Data == nil) removed when the request ends.
	UploadMemoryLimit int64
	// TrustedOrigins lists extra origins allowed to send unsafe-method requests ("*" = any).
	TrustedOrigins []string
}

// ServeEndpoint executes a matched EndpointRoute and writes its HTTP response
// using default body limits and same-origin CSRF protection.
func ServeEndpoint(w http.ResponseWriter, r *http.Request, ep *EndpointRoute, pathParams map[string]string, enforcer PolicyEnforcer, debug bool) {
	ServeEndpointWith(w, r, ep, pathParams, EndpointOptions{Enforcer: enforcer, Debug: debug})
}

// headResponseWriter drops the response body for HEAD requests served by GET endpoints.
type headResponseWriter struct{ http.ResponseWriter }

func (h headResponseWriter) Write(b []byte) (int, error) { return len(b), nil }

func (h headResponseWriter) Unwrap() http.ResponseWriter { return h.ResponseWriter }

// ServeEndpointWith executes a matched EndpointRoute with explicit options and writes its HTTP response.
func ServeEndpointWith(w http.ResponseWriter, r *http.Request, ep *EndpointRoute, pathParams map[string]string, opts EndpointOptions) {
	debug := tellsErrors(opts.Debug, r)
	if r.Method == http.MethodHead {
		w = headResponseWriter{w}
	}
	if msg := endpointCrossSiteError(r, opts.TrustedOrigins); msg != "" {
		writeEndpointError(w, NewRpcError(msg, http.StatusForbidden), debug)
		return
	}

	isBody := r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodPatch
	ct := strings.ToLower(strings.TrimSpace(strings.Split(r.Header.Get("Content-Type"), ";")[0]))
	isMultipart := isBody && ct == "multipart/form-data"
	if isMultipart {
		// Bound the body before any middleware/enforcer can read the form.
		if limit := uploadLimit(opts.MaxUploadBytes); limit > 0 {
			r.Body = http.MaxBytesReader(w, r.Body, limit)
		}
	}

	if err := enforcePolicy(opts.Enforcer, w, r, ep.Name, ep.Auth, ep.RateLimit, ep.Middleware); err != nil {
		writeEndpointError(w, err, debug)
		return
	}
	if len(ep.Permissions) > 0 {
		if err := EnforcePermissions(w, r, ep.Name, ep.Permissions); err != nil {
			writeEndpointError(w, err, debug)
			return
		}
	}

	var body []byte
	var uploads *lazyUploads
	if isMultipart {
		// Multipart bodies are parsed lazily, the first time the handler asks for an
		// uploaded file, so endpoints that never read uploads never buffer them.
		req := r
		uploads = &lazyUploads{load: func() (map[string][]*UploadedFile, error) {
			return parseUploads(req, uploadLimit(opts.MaxUploadBytes), uploadMemoryLimit(opts.UploadMemoryLimit))
		}}
		// Temporary files of spooled uploads are removed when the request ends, also
		// when the handler fails or panics.
		defer func() {
			if req.MultipartForm != nil {
				_ = req.MultipartForm.RemoveAll()
			}
		}()
		r = r.WithContext(WithHTTP(withLazyUploads(r.Context(), uploads), w, req))
	} else if isBody {
		if ct != "" && ct != "application/json" && !strings.HasSuffix(ct, "+json") {
			writeEndpointError(w, NewRpcError("Endpoint requires Content-Type: application/json", http.StatusUnsupportedMediaType), debug)
			return
		}
		limit := opts.MaxBodyBytes
		if limit <= 0 {
			limit = DefaultMaxRPCBodyBytes
		}
		var err error
		body, err = io.ReadAll(io.LimitReader(r.Body, limit+1))
		if err != nil {
			writeEndpointError(w, NewRpcError("Failed to read body", http.StatusBadRequest), debug)
			return
		}
		if int64(len(body)) > limit {
			writeEndpointError(w, NewRpcError("Request body too large", http.StatusRequestEntityTooLarge), debug)
			return
		}
		if !utf8.Valid(body) { // (see the same check in rpc.go)
			writeEndpointError(w, NewRpcError("Invalid JSON body: not valid UTF-8", http.StatusBadRequest), debug)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		r = r.WithContext(WithHTTP(r.Context(), w, r))
	} else if r.Method == http.MethodHead {
		r = r.WithContext(WithHTTP(r.Context(), w, r))
	}

	markPersonal(w.Header(), r, ep.Auth != nil || len(ep.Permissions) > 0)
	res, err := ep.Handle(r.Context(), pathParams, r.URL.Query(), body)
	if uploads != nil {
		if upErr := uploads.loadErr(); upErr != nil {
			writeEndpointError(w, uploadErrorResponse(upErr, debug), debug)
			return
		}
	}
	if err != nil {
		writeEndpointError(w, err, debug)
		return
	}
	if res == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if resp, ok := res.(*Response); ok {
		for k := range resp.Headers {
			if strings.EqualFold(k, "Cache-Control") && w.Header().Get("Cache-Control") == personalCacheControl {
				w.Header().Del("Cache-Control") // the handler's own replaces the default set above
			}
		}
		for k, vals := range resp.Headers {
			for _, v := range vals {
				w.Header().Add(k, v)
			}
		}
		status := resp.Status
		if status == 0 {
			status = http.StatusOK
		}
		w.WriteHeader(status)
		_, _ = w.Write(resp.Body)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	writeEndpointJSON(w, http.StatusOK, res)
}

// writeEndpointJSON writes an endpoint's JSON answer (jsonx: NaN and ±Inf as null). A value that can't be
// encoded is a 500 with {"error": ...}, never a 200 with an empty body.
func writeEndpointJSON(w http.ResponseWriter, status int, v any) {
	b, err := jsonx.Marshal(v)
	if err != nil {
		log.Printf("lyn: can't encode the endpoint's response as JSON: %s", logError(err))
		status = http.StatusInternalServerError
		b, _ = jsonx.Marshal(map[string]any{"error": "Internal server error: the response can't be encoded as JSON"})
	}
	w.WriteHeader(status)
	_, _ = w.Write(append(b, '\n'))
}

// InvalidBodyError converts a JSON decoding error for an endpoint body (or one of
// its fields; field may be "") into a client-safe 400 *RpcError. Unlike err.Error()
// it never mentions Go type or struct names. Generated endpoint code should use it.
func InvalidBodyError(field string, err error) *RpcError {
	var typeErr *json.UnmarshalTypeError
	if errors.As(err, &typeErr) {
		if typeErr.Field != "" {
			if field != "" {
				field += "." + typeErr.Field
			} else {
				field = typeErr.Field
			}
		}
		if field == "" {
			return NewRpcError("Invalid JSON body: expected "+jsonKindName(typeErr.Type), http.StatusBadRequest)
		}
		return NewRpcError(fmt.Sprintf("Invalid value for field %q: expected %s", field, jsonKindName(typeErr.Type)), http.StatusBadRequest)
	}
	if field != "" {
		return NewRpcError(fmt.Sprintf("Invalid value for field %q", field), http.StatusBadRequest)
	}
	return NewRpcError("Invalid JSON body", http.StatusBadRequest)
}

func jsonKindName(t reflect.Type) string {
	if t == nil {
		return "a different type"
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
		reflect.Float32, reflect.Float64:
		return "number"
	case reflect.String:
		return "string"
	case reflect.Bool:
		return "boolean"
	case reflect.Slice, reflect.Array:
		return "array"
	case reflect.Struct, reflect.Map:
		return "object"
	}
	return "a different type"
}

func writeEndpointError(w http.ResponseWriter, err error, debug bool) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	var rpcErr *RpcError
	if errors.As(err, &rpcErr) {
		status := rpcErr.Status
		if status == 0 {
			status = http.StatusBadRequest
		}
		payload := map[string]any{"error": rpcErr.Message}
		if rpcErr.Data != nil {
			payload["data"] = rpcErr.Data
		}
		writeEndpointJSON(w, status, payload)
		return
	}
	log.Printf("lyn: a request failed: %s", logError(err))
	msg := "Internal server error"
	if debug {
		msg = mask.Message(err.Error())
	}
	writeEndpointJSON(w, http.StatusInternalServerError, map[string]any{"error": msg})
}

func normalizePattern(p string) string {
	if p == "" {
		return "/"
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	if len(p) > 1 {
		p = strings.TrimRight(p, "/")
	}
	return p
}

func splitSegments(p string) []string {
	p = strings.Trim(p, "/")
	if p == "" {
		return nil
	}
	return strings.Split(p, "/")
}

func matchPattern(pattern, reqPath string) (map[string]string, bool) {
	pSegs := splitSegments(pattern)
	rSegs := splitSegments(reqPath)
	if len(pSegs) != len(rSegs) {
		return nil, false
	}
	var params map[string]string
	for i := range pSegs {
		ps := pSegs[i]
		// Request segments are escaped: decode each exactly once so "%2F" yields "/"
		// inside one segment while "%252F" stays "%2F" (never double-decoded).
		rs, err := url.PathUnescape(rSegs[i])
		if err != nil {
			rs = rSegs[i]
		}
		if strings.HasPrefix(ps, "{") && strings.HasSuffix(ps, "}") {
			if params == nil {
				params = make(map[string]string)
			}
			params[ps[1:len(ps)-1]] = rs
		} else if ps != rs {
			return nil, false
		}
	}
	return params, true
}

func patternPriority(pattern string) string {
	segs := splitSegments(pattern)
	var b strings.Builder
	for _, s := range segs {
		if strings.HasPrefix(s, "{") && strings.HasSuffix(s, "}") {
			b.WriteByte('1')
		} else {
			b.WriteByte('0')
		}
	}
	return b.String()
}

func sortPages(pages []PageRoute) {
	sort.SliceStable(pages, func(i, j int) bool {
		pi, pj := patternPriority(pages[i].Pattern), patternPriority(pages[j].Pattern)
		if pi != pj {
			return pi < pj
		}
		return pages[i].Pattern < pages[j].Pattern
	})
}

func sortEndpoints(eps []EndpointRoute) {
	sort.SliceStable(eps, func(i, j int) bool {
		pi, pj := patternPriority(eps[i].Pattern), patternPriority(eps[j].Pattern)
		if pi != pj {
			return pi < pj
		}
		if eps[i].Pattern != eps[j].Pattern {
			return eps[i].Pattern < eps[j].Pattern
		}
		return eps[i].Method < eps[j].Method
	})
}
