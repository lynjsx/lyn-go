package lyn

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf8"

	"github.com/lynjsx/lyn-go/internal/mask"
	"github.com/lynjsx/lyn-go/src/jsonx"
)

// MaxBatchCalls caps the number of calls in a single batched RPC request (matches runtime/server.js).
const MaxBatchCalls = 100

// DefaultMaxRPCBodyBytes is the default RPC request body size limit (1 MiB).
const DefaultMaxRPCBodyBytes = 1 << 20

// RpcError is an error whose message, HTTP status, and optional structured Data are returned to the browser.
type RpcError struct {
	Message string `json:"error"`
	Status  int    `json:"-"`
	Data    any    `json:"data,omitempty"`
}

func (e *RpcError) Error() string { return e.Message }

// NewRpcError constructs an RpcError with a message and HTTP status code.
func NewRpcError(message string, status int, data ...any) *RpcError {
	if status == 0 {
		status = http.StatusBadRequest
	}
	var d any
	if len(data) > 0 {
		d = data[0]
	}
	return &RpcError{Message: message, Status: status, Data: d}
}

// ParamMeta describes a parameter of a server function, page, or JSON endpoint.
type ParamMeta struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Optional bool   `json:"optional,omitempty"`
}

// RateLimitMeta describes a `//lyn:ratelimit` directive on a route or server function.
type RateLimitMeta struct {
	Max          int    `json:"max"`
	DecaySeconds int    `json:"decaySeconds"`
	Key          string `json:"key,omitempty"`
}

// AuthMeta describes a `//lyn:auth` directive on a route or server function.
type AuthMeta struct {
	Required bool   `json:"required"`
	Ability  string `json:"ability,omitempty"`
	Redirect string `json:"redirect,omitempty"`
}

// ServerFuncMeta registers a server function exposed to `/_lyn/rpc` (or `/_lyn/admin/api/invoke` for admin-only funcs).
type ServerFuncMeta struct {
	Name    string `json:"name"`
	Service string `json:"service,omitempty"`
	// ServiceOnly marks a //lyn:service function that no browser code calls: it answers other services, and is 404
	// for everyone else.
	ServiceOnly bool                                                                                                    `json:"serviceOnly,omitempty"`
	SourceFile  string                                                                                                  `json:"sourceFile,omitempty"`
	Description string                                                                                                  `json:"description,omitempty"`
	Params      []ParamMeta                                                                                             `json:"params"`
	Auth        *AuthMeta                                                                                               `json:"auth,omitempty"`
	Permissions []PermissionMeta                                                                                        `json:"permissions,omitempty"`
	Admin       *AdminMeta                                                                                              `json:"admin,omitempty"`
	RateLimit   *RateLimitMeta                                                                                          `json:"rateLimit,omitempty"`
	Middleware  []string                                                                                                `json:"middleware,omitempty"`
	Call        func(ctx context.Context, posArgs []json.RawMessage, namedArgs map[string]json.RawMessage) (any, error) `json:"-"`
}

// serviceCaller tells whether a request was verified as a call from another service (see SetServiceCallerCheck).
var serviceCaller atomic.Pointer[func(r *http.Request) bool]

// SetServiceCallerCheck installs how a ServiceOnly function recognises a call from another service. src/service
// sets it: a request whose service token was verified. Without it, no request is one.
func SetServiceCallerCheck(check func(r *http.Request) bool) { serviceCaller.Store(&check) }

func isServiceCaller(r *http.Request) bool {
	check := serviceCaller.Load()
	return check != nil && *check != nil && (*check)(r)
}

// PolicyEnforcer enforces Auth, RateLimit, and Middleware directives on RPC calls and routes.
type PolicyEnforcer interface {
	Enforce(w http.ResponseWriter, r *http.Request, name string, auth *AuthMeta, rl *RateLimitMeta, mw []string) error
}

// ServerRegistry holds all registered server RPC functions and RPC configuration.
type ServerRegistry struct {
	mu              sync.RWMutex
	funcs           map[string]ServerFuncMeta
	order           []string
	ActiveService   string
	Guard           func(r *http.Request, fn string, args any) bool
	ExceptionMapper func(err error) *RpcError
	Enforcer        PolicyEnforcer
	Fallback        func(ctx context.Context, r *http.Request, fn string, rawArgs json.RawMessage) (any, *RpcError)
	MaxBodyBytes    int64
	Debug           bool
}

// DefaultServer is the global RPC registry populated by generated `*_lyn.go` init() functions.
var DefaultServer = NewServerRegistry()

// NewServerRegistry creates a new ServerRegistry.
func NewServerRegistry() *ServerRegistry {
	return &ServerRegistry{
		funcs:        make(map[string]ServerFuncMeta),
		MaxBodyBytes: DefaultMaxRPCBodyBytes,
	}
}

// RegisterServerFunc registers a server RPC function on DefaultServer.
func RegisterServerFunc(name string, meta ServerFuncMeta) {
	DefaultServer.Register(name, meta)
}

// Register adds or replaces an RPC function.
func (s *ServerRegistry) Register(name string, meta ServerFuncMeta) {
	s.mu.Lock()
	defer s.mu.Unlock()
	meta.Name = name
	if _, exists := s.funcs[name]; !exists {
		s.order = append(s.order, name)
	}
	s.funcs[name] = meta
}

// Get returns a registered RPC function by name.
func (s *ServerRegistry) Get(name string) (ServerFuncMeta, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	m, ok := s.funcs[name]
	return m, ok
}

// All returns metadata for all registered RPC functions in registration order.
func (s *ServerRegistry) All() []ServerFuncMeta {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]ServerFuncMeta, 0, len(s.order))
	for _, n := range s.order {
		out = append(out, s.funcs[n])
	}
	return out
}

// DecodeArg extracts and JSON-unmarshals a positional or named RPC argument into dst.
func DecodeArg[T any](pos []json.RawMessage, named map[string]json.RawMessage, idx int, name string, dst *T) error {
	var raw json.RawMessage
	if named != nil {
		v, ok := named[name]
		if !ok {
			return NewRpcError(fmt.Sprintf("Missing required argument %q", name), http.StatusBadRequest)
		}
		raw = v
	} else {
		if idx >= len(pos) {
			return NewRpcError(fmt.Sprintf("Missing required argument %q at position %d", name, idx), http.StatusBadRequest)
		}
		raw = pos[idx]
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		if decodeStringInteger(raw, dst) {
			return nil
		}
		// ... and so are those inside a struct, a list or a map, such as the id of a row that a form sends back
		if exact, changed := exactIntegers(raw, reflect.TypeOf(dst).Elem(), 0); changed && json.Unmarshal(exact, dst) == nil {
			return nil
		}
		return NewRpcError(fmt.Sprintf("Invalid type for argument %q: %v", name, err), http.StatusBadRequest)
	}
	return nil
}

// decodeStringInteger accepts a JSON string holding a base-10 integer for 64-bit
// integer destinations (int, int64, uint, uint64), so browsers can send values
// beyond 2^53 without precision loss. It reports whether dst was set.
func decodeStringInteger(raw json.RawMessage, dst any) bool {
	var str string
	if json.Unmarshal(raw, &str) != nil {
		return false
	}
	str = strings.TrimSpace(str)
	rv := reflect.ValueOf(dst).Elem()
	switch rv.Kind() {
	case reflect.Int, reflect.Int64:
		n, err := strconv.ParseInt(str, 10, rv.Type().Bits())
		if err != nil {
			return false
		}
		rv.SetInt(n)
		return true
	case reflect.Uint, reflect.Uint64:
		n, err := strconv.ParseUint(str, 10, rv.Type().Bits())
		if err != nil {
			return false
		}
		rv.SetUint(n)
		return true
	}
	return false
}

// maxIntegerDepth is how deep exactIntegers looks: each level reads what is below it again, and a type that holds itself (a
// tree) goes as deep as the visitor likes.
const maxIntegerDepth = 32

var jsonUnmarshaler = reflect.TypeFor[json.Unmarshaler]()

// exactIntegers is raw with the integers beyond ±2^53 that the browser holds as decimal strings written as numbers, where
// a value of type t takes a 64-bit integer. Everything else stays as it is, also strings of digits that are meant as text.
func exactIntegers(raw json.RawMessage, t reflect.Type, depth int) (_ json.RawMessage, changed bool) {
	if depth > maxIntegerDepth {
		return raw, false
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Implements(jsonUnmarshaler) || reflect.PointerTo(t).Implements(jsonUnmarshaler) {
		return raw, false
	}
	switch t.Kind() {
	case reflect.Int, reflect.Int64, reflect.Uint, reflect.Uint64:
		n := reflect.New(t)
		if !decodeStringInteger(raw, n.Interface()) {
			return raw, false
		}
		text := fmt.Sprint(n.Elem().Interface())
		if len(strings.TrimPrefix(text, "-")) < len("9007199254740992") {
			return raw, false // the browser sends a number
		}
		return json.RawMessage(text), true
	case reflect.Slice, reflect.Array:
		var list []json.RawMessage
		if json.Unmarshal(raw, &list) != nil {
			return raw, false
		}
		for i := range list {
			var c bool
			list[i], c = exactIntegers(list[i], t.Elem(), depth+1)
			changed = changed || c
		}
		return again(raw, list, changed)
	case reflect.Map, reflect.Struct:
		var all map[string]json.RawMessage
		if json.Unmarshal(raw, &all) != nil {
			return raw, false
		}
		var fields []reflect.StructField
		if t.Kind() == reflect.Struct {
			fields = reflect.VisibleFields(t)
		}
		for key, value := range all {
			if t.Kind() == reflect.Map {
				var c bool
				all[key], c = exactIntegers(value, t.Elem(), depth+1)
				changed = changed || c
				continue
			}
			for _, f := range fields {
				name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
				if name == "" {
					name = f.Name
				}
				if f.IsExported() && strings.EqualFold(name, key) {
					var c bool
					all[key], c = exactIntegers(value, f.Type, depth+1)
					changed = changed || c
					break
				}
			}
		}
		return again(raw, all, changed)
	}
	return raw, false
}

// again is v as JSON when something in it changed, else raw.
func again(raw json.RawMessage, v any, changed bool) (json.RawMessage, bool) {
	if changed {
		if b, err := json.Marshal(v); err == nil {
			return b, true
		}
	}
	return raw, false
}

// CheckExactArgs ensures no unexpected extra positional or named arguments were passed.
func CheckExactArgs(pos []json.RawMessage, named map[string]json.RawMessage, expectedNames ...string) error {
	if named != nil {
		allowed := make(map[string]bool, len(expectedNames))
		for _, n := range expectedNames {
			allowed[n] = true
		}
		for k := range named {
			if !allowed[k] {
				return NewRpcError(fmt.Sprintf("Unknown argument %q", k), http.StatusBadRequest)
			}
		}
		return nil
	}
	if len(pos) > len(expectedNames) {
		return NewRpcError(fmt.Sprintf("Expected at most %d arguments, got %d", len(expectedNames), len(pos)), http.StatusBadRequest)
	}
	return nil
}

type rpcCallPayload struct {
	Fn   string          `json:"fn"`
	Args json.RawMessage `json:"args"`
}

type rpcEnvelope struct {
	Fn    string           `json:"fn"`
	Args  json.RawMessage  `json:"args"`
	Batch []rpcCallPayload `json:"batch"`
}

type rpcBodyCtxKey struct{}

// RPCRequestBody returns the raw JSON body of the /_lyn/rpc request r (nil outside RPC
// dispatch). Guards use it to check signatures that cover the request body.
func RPCRequestBody(r *http.Request) []byte {
	if r == nil {
		return nil
	}
	b, _ := r.Context().Value(rpcBodyCtxKey{}).([]byte)
	return b
}

// HandleHTTP serves POST /_lyn/rpc (single and batched server function invocations).
func (s *ServerRegistry) HandleHTTP(w http.ResponseWriter, r *http.Request) {
	s.handleHTTP(w, r, s.Enforcer)
}

// handleHTTP serves an RPC request using enforcer (which may differ from s.Enforcer,
// e.g. App.Enforcer) without mutating the shared registry.
func (s *ServerRegistry) handleHTTP(w http.ResponseWriter, r *http.Request, enforcer PolicyEnforcer) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")

	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		writeRPCError(w, http.StatusMethodNotAllowed, "RPC endpoint only accepts POST", nil)
		return
	}

	ct := r.Header.Get("Content-Type")
	baseCT := strings.ToLower(strings.TrimSpace(strings.Split(ct, ";")[0]))
	if baseCT != "application/json" {
		writeRPCError(w, http.StatusUnsupportedMediaType, "RPC requests require Content-Type: application/json", nil)
		return
	}

	if r.Header.Get("X-Lyn-Rpc") != "1" {
		writeRPCError(w, http.StatusForbidden, "Missing X-Lyn-Rpc header", nil)
		return
	}

	if msg := rpcCrossSiteError(r); msg != "" {
		writeRPCError(w, http.StatusForbidden, msg, nil)
		return
	}

	limit := s.MaxBodyBytes
	if limit <= 0 {
		limit = DefaultMaxRPCBodyBytes
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil {
		writeRPCError(w, http.StatusBadRequest, "Failed to read request body", nil)
		return
	}
	if int64(len(body)) > limit {
		writeRPCError(w, http.StatusRequestEntityTooLarge, "RPC payload too large", nil)
		return
	}
	// Go would quietly turn invalid UTF-8 into U+FFFD: refuse it instead, as invalid JSON. (A browser never
	// sends it: JSON.stringify writes a cut character as an escape, which arrives as U+FFFD.)
	if !utf8.Valid(body) {
		writeRPCError(w, http.StatusBadRequest, "Invalid JSON payload: not valid UTF-8", nil)
		return
	}

	var env rpcEnvelope
	if err := json.Unmarshal(body, &env); err != nil {
		writeRPCError(w, http.StatusBadRequest, "Invalid JSON payload", nil)
		return
	}
	// Guards (e.g. the service-mesh worker guard) can verify a signature over the exact body.
	r = r.WithContext(context.WithValue(r.Context(), rpcBodyCtxKey{}, body))

	if env.Batch != nil {
		if len(env.Batch) == 0 || len(env.Batch) > MaxBatchCalls {
			writeRPCError(w, http.StatusBadRequest, fmt.Sprintf("Batch must contain between 1 and %d calls", MaxBatchCalls), nil)
			return
		}
		results := make([]map[string]any, len(env.Batch))
		for i, item := range env.Batch {
			noteRPC(r.Context(), item.Fn, item.Args, true)
			res, rpcErr := s.invoke(w, r, enforcer, item.Fn, item.Args)
			if rpcErr != nil {
				entry := map[string]any{
					"ok":     false,
					"error":  rpcErr.Message,
					"status": rpcErr.Status,
				}
				if rpcErr.Data != nil {
					entry["data"] = rpcErr.Data
				}
				results[i] = entry
			} else {
				results[i] = map[string]any{
					"ok":     true,
					"result": res,
				}
			}
		}
		writeRPCJSON(w, http.StatusOK, map[string]any{"ok": true, "results": results})
		return
	}

	if env.Fn == "" {
		writeRPCError(w, http.StatusBadRequest, "Missing 'fn' field", nil)
		return
	}
	noteRPC(r.Context(), env.Fn, env.Args, false)
	res, rpcErr := s.invoke(w, r, enforcer, env.Fn, env.Args)
	if rpcErr != nil {
		writeRPCError(w, rpcErr.Status, rpcErr.Message, rpcErr.Data)
		return
	}
	writeRPCJSON(w, http.StatusOK, map[string]any{"ok": true, "result": res})
}

// writeRPCJSON writes v as the RPC answer (jsonx: NaN and ±Inf as null, as JSON.stringify writes them). A
// result that can't be encoded at all (a channel, a cycle, a failing MarshalJSON) is a 500 with the error
// shape, never a 200 with an empty body.
func writeRPCJSON(w http.ResponseWriter, status int, v any) {
	b, err := jsonx.Marshal(v)
	if err != nil {
		log.Printf("lyn: can't encode the server function's result as JSON: %s", logText(err))
		status = http.StatusInternalServerError
		b, _ = jsonx.Marshal(map[string]any{"ok": false, "error": "Internal server error: the result can't be encoded as JSON"})
	}
	w.WriteHeader(status)
	_, _ = w.Write(append(b, '\n'))
}

func (s *ServerRegistry) invoke(w http.ResponseWriter, r *http.Request, enforcer PolicyEnforcer, fnName string, rawArgs json.RawMessage) (any, *RpcError) {
	meta, ok := s.Get(fnName)
	unknown := func() *RpcError {
		return NewRpcError(fmt.Sprintf("Unknown server function %q", fnName), http.StatusNotFound)
	}
	if !ok && s.Fallback == nil {
		return nil, unknown()
	}

	if ok && s.ActiveService != "" && meta.Service != s.ActiveService {
		svc := meta.Service
		if svc == "" {
			svc = "default"
		}
		return nil, NewRpcError(
			fmt.Sprintf("Function belongs to service %s, not %s", svc, s.ActiveService),
			http.StatusForbidden,
		)
	}

	pos, named, parsedForGuard, parseErr := parseRPCArgs(rawArgs)
	if parseErr != nil {
		return nil, parseErr
	}

	if s.Guard != nil && !s.Guard(r, fnName, parsedForGuard) {
		return nil, NewRpcError("Forbidden", http.StatusForbidden)
	}

	// Guard verifies the service token on a worker. With middleware on the function, that may be what verifies it.
	if ok && meta.ServiceOnly && len(meta.Middleware) == 0 && !isServiceCaller(r) {
		return nil, unknown()
	}

	// Enforcer runs for local functions and for Fallback-forwarded (service mesh)
	// calls alike; forwarded calls have no local directives, so meta is empty.
	if err := enforcePolicy(enforcer, w, r, fnName, meta.Auth, meta.RateLimit, meta.Middleware); err != nil {
		return nil, s.mapError(r, fnName, err)
	}
	if ok && len(meta.Permissions) > 0 {
		if err := EnforcePermissions(w, r, fnName, meta.Permissions); err != nil {
			return nil, s.mapError(r, fnName, err)
		}
	}

	if !ok {
		return s.Fallback(r.Context(), r, fnName, rawArgs)
	}
	if meta.ServiceOnly && !isServiceCaller(r) {
		return nil, unknown()
	}

	res, err := meta.Call(r.Context(), pos, named)
	if err != nil {
		return nil, s.mapError(r, fnName, err)
	}
	return res, nil
}

// rpcCrossSiteError returns a non-empty message when an RPC request comes from
// another site (Sec-Fetch-Site) or another origin (Origin header).
func rpcCrossSiteError(r *http.Request) string {
	if sfs := strings.ToLower(r.Header.Get("Sec-Fetch-Site")); sfs != "" && sfs != "same-origin" && sfs != "none" {
		return "Cross-site RPC request blocked"
	}
	if origin := r.Header.Get("Origin"); origin != "" && origin != "null" && !sameOriginHost(origin, r.Host) {
		return "Origin mismatch"
	}
	return ""
}

// sameOriginHost reports whether the Origin header value names host.
func sameOriginHost(origin, host string) bool {
	u, err := url.Parse(origin)
	return err == nil && u.Host != "" && strings.EqualFold(u.Host, host)
}

// endpointCrossSiteError implements CSRF protection for unsafe-method //lyn:route
// endpoints. Requests with an Authorization header (bearer/basic APIs, which browsers
// never attach cross-site on their own) are allowed, as are same-origin requests and
// origins listed in trusted ("*" allows any origin). It returns "" when allowed.
func endpointCrossSiteError(r *http.Request, trusted []string) string {
	switch r.Method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
	default:
		return ""
	}
	// Bearer/API-key schemes are never attached by browsers on their own; Basic credentials
	// are (cached by the browser), so they get the same cross-site checks as cookies.
	if authz := strings.TrimSpace(r.Header.Get("Authorization")); authz != "" && !strings.HasPrefix(strings.ToLower(authz), "basic ") {
		return ""
	}
	origin := r.Header.Get("Origin")
	if isTrustedOrigin(origin, trusted) {
		return ""
	}
	if origin != "" {
		if origin == "null" || !sameOriginHost(origin, r.Host) {
			return "Cross-origin request blocked"
		}
		return ""
	}
	if strings.EqualFold(r.Header.Get("Sec-Fetch-Site"), "cross-site") {
		return "Cross-site request blocked"
	}
	return ""
}

func isTrustedOrigin(origin string, trusted []string) bool {
	for _, t := range trusted {
		t = strings.TrimRight(strings.TrimSpace(t), "/")
		if t == "*" || (origin != "" && strings.EqualFold(t, origin)) {
			return true
		}
	}
	return false
}

func parseRPCArgs(raw json.RawMessage) ([]json.RawMessage, map[string]json.RawMessage, any, *RpcError) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil, nil, []any{}, nil
	}
	if strings.HasPrefix(trimmed, "[") {
		var pos []json.RawMessage
		if err := json.Unmarshal(raw, &pos); err != nil {
			return nil, nil, nil, NewRpcError("Invalid positional args array", http.StatusBadRequest)
		}
		var generic []any
		_ = json.Unmarshal(raw, &generic)
		return pos, nil, generic, nil
	}
	if strings.HasPrefix(trimmed, "{") {
		var named map[string]json.RawMessage
		if err := json.Unmarshal(raw, &named); err != nil {
			return nil, nil, nil, NewRpcError("Invalid named args object", http.StatusBadRequest)
		}
		var generic map[string]any
		_ = json.Unmarshal(raw, &generic)
		return nil, named, generic, nil
	}
	return nil, nil, nil, NewRpcError("RPC 'args' must be a JSON array or object", http.StatusBadRequest)
}

func (s *ServerRegistry) mapError(r *http.Request, fnName string, err error) *RpcError {
	var rpcErr *RpcError
	if errors.As(err, &rpcErr) {
		if rpcErr.Status == 0 {
			// A copy: the application may return the same error value to many requests at once.
			cp := *rpcErr
			cp.Status = http.StatusBadRequest
			return &cp
		}
		return rpcErr
	}
	if s.ExceptionMapper != nil {
		if mapped := s.ExceptionMapper(err); mapped != nil {
			return mapped
		}
	}
	log.Printf("lyn: server function %s() failed: %s", fnName, logError(err))
	if tellsErrors(s.Debug, r) {
		return NewRpcError(mask.Message(fmt.Sprintf("%s() failed: %v", fnName, err)), http.StatusInternalServerError)
	}
	return NewRpcError(fmt.Sprintf("Server function %s() failed", fnName), http.StatusInternalServerError)
}

func writeRPCError(w http.ResponseWriter, status int, msg string, data any) {
	if status == 0 {
		status = http.StatusInternalServerError
	}
	payload := map[string]any{
		"ok":    false,
		"error": msg,
	}
	if data != nil {
		payload["data"] = data
	}
	writeRPCJSON(w, status, payload)
}
