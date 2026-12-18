package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
)

const (
	// DefaultMaxHops is the default forwarding hop limit enforced by Mesh to prevent RPC loops.
	DefaultMaxHops = 8

	// HeaderLynHops tracks how many service-mesh hops a forwarded RPC request has traversed.
	HeaderLynHops = "X-Lyn-Hops"
)

// Config registers a remote Lyn-Go service in the RPC Mesh.
type Config struct {
	Name     string
	URL      string        // single endpoint URL, e.g. "http://127.0.0.1:8081/_lyn/rpc"
	URLs     []string      // optional multi-replica URLs for round-robin load balancing + automatic failover
	Secret   string        // HMAC secret (falls back to INTERNAL_SERVICE_KEY)
	Prefixes []string      // RPC FQN prefixes routed to this service (e.g. "billing/")
	Timeout  time.Duration // defaults to 10s
	Retries  int           // transient retries on 5xx / transport error
}

// ServiceInfo describes a registered peer microservice with its secret redacted.
type ServiceInfo struct {
	Name     string        `json:"name"`
	URL      string        `json:"url"`
	URLs     []string      `json:"urls"`
	Replicas int           `json:"replicas"`
	Prefixes []string      `json:"prefixes,omitempty"`
	Timeout  time.Duration `json:"timeout"`
	Retries  int           `json:"retries"`
	Signed   bool          `json:"signed"`
}

// SplitWorker describes a single service replica process in a SplitPlanResult.
type SplitWorker struct {
	Service string `json:"service"`
	Replica int    `json:"replica"`
	Host    string `json:"host"`
	Port    int    `json:"port"`
	Addr    string `json:"addr"`
	URL     string `json:"url"`
	Command string `json:"command"`
}

// SplitPlanResult holds the deterministic split-service topology produced by SplitPlan.
type SplitPlanResult struct {
	BasePort          int                 `json:"basePort"`
	Replicas          int                 `json:"replicas"`
	Services          []string            `json:"services"`
	Workers           []SplitWorker       `json:"workers"`
	WorkerCommands    []string            `json:"workerCommands"`
	ReplicaURLs       map[string][]string `json:"replicaUrls"`
	SplitServicesJSON string              `json:"splitServicesJson"`
	GatewayEnv        map[string]string   `json:"gatewayEnv"`
}

// Mesh manages registered peer microservices and performs signed RPC calls across them.
type Mesh struct {
	mu        sync.RWMutex
	selfName  string
	isolated  bool
	services  map[string]Config
	rrCursors map[string]*atomic.Uint64
	MaxHops   int
	Client    *http.Client
	// ForwardUser resolves the end user forwarded (as a signed claim) with every CallRaw. Defaults to
	// auth.Default.User of the *http.Request bound to ctx; return nil to call anonymously.
	ForwardUser func(ctx context.Context) *auth.User
	// Logf receives transport-level failure details that are hidden from browsers (default log.Printf).
	Logf func(format string, args ...any)

	guarded     bool   // incoming RPCs must carry a valid service token (isolated workers)
	guardSecret string // secret used to verify them ("" -> INTERNAL_SERVICE_KEY, empty -> deny all)
}

// Default is the global service Mesh.
var Default = NewMesh("app")

// NewMesh constructs an isolated Mesh identified as selfName.
func NewMesh(selfName string) *Mesh {
	if strings.TrimSpace(selfName) == "" {
		selfName = "app"
	}
	return &Mesh{
		selfName:  strings.TrimSpace(selfName),
		services:  make(map[string]Config),
		rrCursors: make(map[string]*atomic.Uint64),
		MaxHops:   DefaultMaxHops,
	}
}

// Identify sets the local service identity on Default.
func Identify(name string) { Default.Identify(name) }

// SelfName returns Default's configured service name.
func SelfName() string { return Default.SelfName() }

// IsIsolated reports whether Default is running as an isolated split service node.
func IsIsolated() bool { return Default.IsIsolated() }

// Register adds a peer service to Default.
func Register(cfg Config) error { return Default.Register(cfg) }

// Has reports whether serviceName is registered on Default.
func Has(serviceName string) bool { return Default.Has(serviceName) }

// ResolveService looks up a registered service by name on Default.
func ResolveService(serviceName string) (Config, bool) { return Default.ResolveService(serviceName) }

// Services returns redacted metadata for all services registered on Default.
func Services() []ServiceInfo { return Default.Services() }

// BootFromEnv auto-configures Default and reg from LYN_SERVICE, INTERNAL_SERVICE_KEY, and LYN_SPLIT_SERVICES.
func BootFromEnv(reg *lyn.ServerRegistry) error { return Default.BootFromEnv(reg) }

// Call invokes fn on serviceName via Default and decodes the JSON result into T.
func Call[T any](ctx context.Context, serviceName, fn string, args ...any) (T, error) {
	return CallOn[T](ctx, Default, serviceName, fn, args...)
}

// CallOn invokes fn on serviceName via m and decodes the JSON result into T.
func CallOn[T any](ctx context.Context, m *Mesh, serviceName, fn string, args ...any) (T, error) {
	var zero T
	raw, err := m.CallRaw(ctx, serviceName, fn, args)
	if err != nil {
		return zero, err
	}
	if len(raw) == 0 || string(raw) == "null" {
		return zero, nil
	}
	var out T
	if err := json.Unmarshal(raw, &out); err != nil {
		return zero, fmt.Errorf("service: decode result of %s.%s: %w", serviceName, fn, err)
	}
	return out, nil
}

// WithHops attaches the current service-mesh hop count to ctx.
func WithHops(ctx context.Context, hops int) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if hops < 0 {
		hops = 0
	}
	return context.WithValue(ctx, ctxKeyServiceHops, hops)
}

// HopsFromRequest returns the mesh hop count of r: the signed hop claim when r carries verified
// service Claims (tamper-evident), otherwise the X-Lyn-Hops (or X-Lyn-Hop) header, 0 if absent or invalid.
func HopsFromRequest(r *http.Request) int {
	if r == nil {
		return 0
	}
	if c, ok := ClaimsFromRequest(r); ok && c.Hops > 0 {
		return c.Hops
	}
	raw := strings.TrimSpace(r.Header.Get(HeaderLynHops))
	if raw == "" {
		raw = strings.TrimSpace(r.Header.Get("X-Lyn-Hop"))
	}
	if raw == "" {
		return 0
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// HopsFromContext reads the current hop count from ctx or its bound *http.Request.
func HopsFromContext(ctx context.Context) int {
	if ctx == nil {
		return 0
	}
	if n, ok := ctx.Value(ctxKeyServiceHops).(int); ok && n >= 0 {
		return n
	}
	return HopsFromRequest(lyn.Request(ctx))
}

func normalizeURLs(single string, multi []string) []string {
	seen := make(map[string]bool)
	out := make([]string, 0, len(multi)+1)
	add := func(u string) {
		u = strings.TrimSpace(u)
		if u == "" || seen[u] {
			return
		}
		seen[u] = true
		out = append(out, u)
	}
	add(single)
	for _, u := range multi {
		add(u)
	}
	return out
}

func (m *Mesh) effectiveMaxHops() int {
	if m.MaxHops <= 0 {
		return DefaultMaxHops
	}
	return m.MaxHops
}

// Identify sets the local service identity on m.
func (m *Mesh) Identify(name string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s := strings.TrimSpace(name); s != "" {
		m.selfName = s
	}
}

// SelfName returns m's configured service name.
func (m *Mesh) SelfName() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.selfName
}

// IsIsolated reports whether m was booted as a dedicated isolated split service node.
func (m *Mesh) IsIsolated() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.isolated
}

// Register adds or updates a peer microservice in m, normalizing single URL and multi-replica URLs.
func (m *Mesh) Register(cfg Config) error {
	cfg.Name = strings.TrimSpace(cfg.Name)
	urls := normalizeURLs(cfg.URL, cfg.URLs)
	if cfg.Name == "" || len(urls) == 0 {
		return fmt.Errorf("service: Name and at least one URL are required")
	}
	cfg.URL = urls[0]
	cfg.URLs = urls
	if cfg.Timeout <= 0 {
		cfg.Timeout = 10 * time.Second
	}
	if cfg.Retries < 0 {
		cfg.Retries = 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.services == nil {
		m.services = make(map[string]Config)
	}
	if m.rrCursors == nil {
		m.rrCursors = make(map[string]*atomic.Uint64)
	}
	m.services[cfg.Name] = cfg
	m.rrCursors[cfg.Name] = &atomic.Uint64{}
	return nil
}

// Has reports whether serviceName is registered in m.
func (m *Mesh) Has(serviceName string) bool {
	_, ok := m.ResolveService(serviceName)
	return ok
}

// ResolveService returns the registered Config for serviceName, if present.
func (m *Mesh) ResolveService(serviceName string) (Config, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	cfg, ok := m.services[strings.TrimSpace(serviceName)]
	return cfg, ok
}

// ResolvePrefix finds the registered service whose Prefixes match fnName.
func (m *Mesh) ResolvePrefix(fnName string) (Config, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, cfg := range m.services {
		for _, p := range cfg.Prefixes {
			if p != "" && strings.HasPrefix(fnName, p) {
				return cfg, true
			}
		}
	}
	return Config{}, false
}

// Services returns deterministic, secret-redacted metadata for all registered peer services.
func (m *Mesh) Services() []ServiceInfo {
	m.mu.RLock()
	names := make([]string, 0, len(m.services))
	for name := range m.services {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]ServiceInfo, 0, len(names))
	for _, name := range names {
		cfg := m.services[name]
		urls := append([]string(nil), cfg.URLs...)
		prefixes := append([]string(nil), cfg.Prefixes...)
		out = append(out, ServiceInfo{
			Name:     cfg.Name,
			URL:      cfg.URL,
			URLs:     urls,
			Replicas: len(urls),
			Prefixes: prefixes,
			Timeout:  cfg.Timeout,
			Retries:  cfg.Retries,
			Signed:   resolveSecret(cfg.Secret) != "",
		})
	}
	m.mu.RUnlock()
	return out
}

// CheckHops validates that an incoming request's X-Lyn-Hops count does not exceed m.MaxHops.
// Returns a 508 Loop Detected *lyn.RpcError when exceeded.
func (m *Mesh) CheckHops(r *http.Request) *lyn.RpcError {
	maxHops := m.effectiveMaxHops()
	if hops := HopsFromRequest(r); hops > maxHops {
		return lyn.NewRpcError(
			fmt.Sprintf("Microservice forwarding loop detected (hop %d exceeds max %d)", hops, maxHops),
			http.StatusLoopDetected,
		)
	}
	return nil
}

// HopMiddleware rejects incoming forwarded requests whose X-Lyn-Hops header exceeds m.MaxHops
// with HTTP 508 Loop Detected.
func (m *Mesh) HopMiddleware() lyn.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if rpcErr := m.CheckHops(r); rpcErr != nil {
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.WriteHeader(rpcErr.Status)
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": rpcErr.Message})
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// CallRaw invokes fn on serviceName with round-robin replica selection, automatic failover on 5xx
// or transport errors, and X-Lyn-Hops loop protection, returning the raw JSON result payload.
func (m *Mesh) CallRaw(ctx context.Context, serviceName, fn string, args any) (json.RawMessage, error) {
	m.mu.RLock()
	cfg, ok := m.services[serviceName]
	cursor := m.rrCursors[serviceName]
	self := m.selfName
	httpClient := m.Client
	m.mu.RUnlock()
	if !ok {
		return nil, lyn.NewRpcError(fmt.Sprintf("Unknown mesh service %q", serviceName), http.StatusBadGateway)
	}

	maxHops := m.effectiveMaxHops()
	hops := HopsFromContext(ctx)
	if hops >= maxHops {
		return nil, lyn.NewRpcError(
			fmt.Sprintf("Microservice forwarding loop detected (max hops %d reached)", maxHops),
			http.StatusLoopDetected,
		)
	}
	nextHop := hops + 1

	if args == nil {
		args = []any{}
	}
	payloadBytes, err := json.Marshal(map[string]any{
		"fn":   fn,
		"args": args,
	})
	if err != nil {
		return nil, err
	}
	claims := Claims{
		Service:    self,
		Audience:   serviceName,
		Fn:         fn,
		Hops:       nextHop,
		User:       ForwardUserOf(m.forwardedUser(ctx)),
		BodySHA256: BodyHash(payloadBytes),
	}
	if ctx != nil {
		claims.Browser, _ = ctx.Value(ctxKeyForBrowser).(bool)
	}
	if _, err := SignClaims(claims, cfg.Secret, 60*time.Second); err != nil {
		return nil, err
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: cfg.Timeout}
	}

	urls := cfg.URLs
	startIdx := int(cursor.Add(1) - 1)
	attempts := cfg.Retries + 1
	if len(urls) > attempts {
		attempts = len(urls)
	}

	var lastErr error
	for attempt := 0; attempt < attempts; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Duration(attempt) * 25 * time.Millisecond):
			}
		}

		targetURL := urls[(startIdx+attempt)%len(urls)]
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(payloadBytes))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Lyn-Rpc", "1")
		req.Header.Set("X-Lyn-Service", self)
		req.Header.Set(HeaderLynHops, strconv.Itoa(nextHop))
		// A fresh token (new nonce) per attempt: workers accept each token only once.
		tok, err := SignClaims(claims, cfg.Secret, 60*time.Second)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+tok)

		resp, err := httpClient.Do(req)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			lastErr = m.hideTransportError(serviceName, targetURL, err)
			continue
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, lyn.DefaultMaxRPCBodyBytes))
		_ = resp.Body.Close()
		if readErr != nil {
			lastErr = m.hideTransportError(serviceName, targetURL, readErr)
			continue
		}
		if resp.StatusCode == http.StatusLoopDetected {
			msg := fmt.Sprintf("Microservice forwarding loop detected on %s", serviceName)
			var errEnv struct {
				Error string `json:"error"`
			}
			if json.Unmarshal(body, &errEnv) == nil && errEnv.Error != "" {
				msg = errEnv.Error
			}
			return nil, lyn.NewRpcError(msg, http.StatusLoopDetected)
		}
		if resp.StatusCode >= 500 {
			lastErr = lyn.NewRpcError(fmt.Sprintf("Upstream service %s returned HTTP %d", serviceName, resp.StatusCode), resp.StatusCode)
			continue
		}

		var env struct {
			OK     bool            `json:"ok"`
			Result json.RawMessage `json:"result"`
			Error  string          `json:"error"`
			Data   any             `json:"data"`
		}
		if err := json.Unmarshal(body, &env); err != nil {
			return nil, lyn.NewRpcError(fmt.Sprintf("Invalid JSON from service %s", serviceName), http.StatusBadGateway)
		}
		if !env.OK {
			status := resp.StatusCode
			if status == http.StatusOK {
				status = http.StatusBadRequest
			}
			return nil, lyn.NewRpcError(env.Error, status, env.Data)
		}
		return env.Result, nil
	}
	return nil, lastErr
}

func (m *Mesh) logf(format string, args ...any) {
	if m.Logf != nil {
		m.Logf(format, args...)
		return
	}
	log.Printf(format, args...)
}

// hideTransportError logs the real transport failure (which may contain internal IPs/ports) and
// returns a generic 502 safe to show to browsers.
func (m *Mesh) hideTransportError(serviceName, targetURL string, err error) *lyn.RpcError {
	m.logf("lyn/service: call to %s (%s) failed: %v", serviceName, targetURL, err)
	return lyn.NewRpcError(fmt.Sprintf("Upstream service %s is unavailable", serviceName), http.StatusBadGateway)
}

// upstreamRPCError maps any CallRaw error to an *lyn.RpcError, never exposing raw Go error text.
func (m *Mesh) upstreamRPCError(serviceName string, err error) *lyn.RpcError {
	var rpcErr *lyn.RpcError
	if errors.As(err, &rpcErr) {
		return rpcErr
	}
	m.logf("lyn/service: call to %s failed: %v", serviceName, err)
	return lyn.NewRpcError(fmt.Sprintf("Upstream service %s failed", serviceName), http.StatusBadGateway)
}

func (m *Mesh) forwardedUser(ctx context.Context) *auth.User {
	m.mu.RLock()
	fn := m.ForwardUser
	m.mu.RUnlock()
	if fn != nil {
		return fn(ctx)
	}
	if r := lyn.Request(ctx); r != nil && auth.Default != nil {
		return auth.Default.User(r)
	}
	return nil
}

// GuardRegistry makes reg accept only RPCs carrying a valid service token addressed to m
// (aud = m.SelfName(), fn-bound, signed hop count within MaxHops). It chains any existing
// reg.Guard and also protects the mesh Fallback forwarder. An empty secret (after falling back
// to INTERNAL_SERVICE_KEY) rejects every RPC: workers fail closed. Verified claims are attached
// to the request so ClaimsFromContext and auth (ForwardedUserFromRequest) can read them.
func (m *Mesh) GuardRegistry(reg *lyn.ServerRegistry, secret string) {
	m.mu.Lock()
	m.guarded = true
	m.guardSecret = secret
	m.mu.Unlock()
	if reg == nil {
		return
	}
	prev := reg.Guard
	reg.Guard = func(r *http.Request, fn string, args any) bool {
		if err := m.verifyIncoming(r, fn); err != nil {
			return false
		}
		return prev == nil || prev(r, fn, args)
	}
}

// verifyIncoming checks r against the worker guard (no-op when m is not guarded).
func (m *Mesh) verifyIncoming(r *http.Request, fn string) *lyn.RpcError {
	m.mu.RLock()
	guarded, secret, self := m.guarded, m.guardSecret, m.selfName
	m.mu.RUnlock()
	if !guarded {
		return nil
	}
	if resolveSecret(secret) == "" {
		return lyn.NewRpcError("Service RPC rejected: INTERNAL_SERVICE_KEY is not configured", http.StatusServiceUnavailable)
	}
	// Later items of the same (batched) request reuse the verified claims: the nonce was
	// consumed by the first item.
	if prev, ok := reqClaims.get(r); ok && prev.Audience == self && (prev.Fn == "" || prev.Fn == fn) && lyn.RPCRequestBody(r) != nil {
		return nil
	}
	c, err := VerifyRequestWith(r, secret, VerifyOptions{
		Audience: self, Fn: fn, MaxHops: m.effectiveMaxHops(),
		Body: lyn.RPCRequestBody(r), RequireBodyHash: true, RejectReplay: true,
	})
	if err != nil {
		ClearRequestClaims(r)
		var rpcErr *lyn.RpcError
		if errors.As(err, &rpcErr) {
			return rpcErr
		}
		return lyn.NewRpcError("Invalid service token", http.StatusUnauthorized)
	}
	reqClaims.put(r, c)
	return nil
}

// ParseSplitServices parses LYN_SPLIT_SERVICES from either JSON format
// (`{"billing":["http://10.0.0.11:8081/_lyn/rpc"]}`) or compact format
// (`billing=http://127.0.0.1:8081/_lyn/rpc,http://127.0.0.1:8082/_lyn/rpc;reports=http://127.0.0.1:8083/_lyn/rpc`).
func ParseSplitServices(raw string) (map[string][]string, error) {
	trimmed := strings.TrimSpace(raw)
	out := make(map[string][]string)
	if trimmed == "" {
		return out, nil
	}
	if strings.HasPrefix(trimmed, "{") {
		var rawMap map[string]json.RawMessage
		if err := json.Unmarshal([]byte(trimmed), &rawMap); err != nil {
			return nil, fmt.Errorf("service: invalid LYN_SPLIT_SERVICES JSON: %w", err)
		}
		for k, v := range rawMap {
			name := strings.TrimSpace(k)
			if name == "" {
				continue
			}
			var list []string
			if err := json.Unmarshal(v, &list); err != nil {
				var single string
				if err2 := json.Unmarshal(v, &single); err2 != nil {
					return nil, fmt.Errorf("service: invalid URL list for %q in LYN_SPLIT_SERVICES", name)
				}
				list = []string{single}
			}
			if urls := normalizeURLs("", list); len(urls) > 0 {
				out[name] = urls
			}
		}
		return out, nil
	}

	for _, entry := range strings.Split(trimmed, ";") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		k, v, ok := strings.Cut(entry, "=")
		if !ok {
			return nil, fmt.Errorf("service: invalid LYN_SPLIT_SERVICES entry %q (expected name=url1,url2)", entry)
		}
		name := strings.TrimSpace(k)
		if name == "" {
			return nil, fmt.Errorf("service: missing service name in LYN_SPLIT_SERVICES entry %q", entry)
		}
		if urls := normalizeURLs("", strings.Split(v, ",")); len(urls) > 0 {
			out[name] = urls
		}
	}
	return out, nil
}

// BootFromEnv auto-configures m (and optionally reg) from LYN_SERVICE, INTERNAL_SERVICE_KEY,
// and LYN_SPLIT_SERVICES environment variables.
//
// An isolated worker (LYN_SERVICE other than gateway/app/primary) only accepts RPCs carrying a
// valid service token addressed to it (see GuardRegistry) and trusts the end user forwarded in
// that token (auth.SetIdentitySource(ForwardedUserFromRequest)). If INTERNAL_SERVICE_KEY is empty
// the worker rejects every RPC and BootFromEnv returns an error.
func (m *Mesh) BootFromEnv(reg *lyn.ServerRegistry) error {
	secret := strings.TrimSpace(os.Getenv("INTERNAL_SERVICE_KEY"))
	var bootErr error
	svc := strings.TrimSpace(os.Getenv("LYN_SERVICE"))
	if svc != "" {
		m.Identify(svc)
		lower := strings.ToLower(svc)
		isolated := lower != "gateway" && lower != "app" && lower != "primary"
		m.mu.Lock()
		m.isolated = isolated
		m.mu.Unlock()
		if reg != nil {
			if isolated {
				reg.ActiveService = svc
			} else {
				reg.ActiveService = ""
			}
		}
		if isolated {
			m.GuardRegistry(reg, secret)
			auth.SetIdentitySource(ForwardedUserFromRequest)
			if secret == "" {
				bootErr = fmt.Errorf("service: isolated service %q requires INTERNAL_SERVICE_KEY; all RPCs will be rejected", svc)
			}
		}
	}

	rawSplit := strings.TrimSpace(os.Getenv("LYN_SPLIT_SERVICES"))
	if rawSplit == "" {
		if reg != nil && m.IsIsolated() {
			m.AttachForwarder(reg) // guarded Fallback: unknown functions are rejected, never forwarded unsigned
		}
		return bootErr
	}

	parsed, err := ParseSplitServices(rawSplit)
	if err != nil {
		return err
	}

	self := m.SelfName()
	names := make([]string, 0, len(parsed))
	for name := range parsed {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if name == self {
			continue
		}
		_ = m.Register(Config{
			Name:   name,
			URLs:   parsed[name],
			Secret: secret,
		})
	}

	if reg != nil {
		m.WrapRegistryForSplit(reg)
		m.AttachForwarder(reg)
	}
	return bootErr
}

// WrapRegistryForSplit replaces local Call closures on reg for any ServerFuncMeta whose meta.Service
// is non-empty, differs from m.SelfName(), and is registered in m, transparently forwarding those
// RPCs to the remote microservice via m.CallRaw.
func (m *Mesh) WrapRegistryForSplit(reg *lyn.ServerRegistry) {
	if reg == nil {
		return
	}
	self := m.SelfName()
	for _, meta := range reg.All() {
		target := strings.TrimSpace(meta.Service)
		if target == "" || target == self {
			continue
		}
		if _, ok := m.ResolveService(target); !ok {
			continue
		}
		fnName := meta.Name
		meta.Call = func(ctx context.Context, pos []json.RawMessage, named map[string]json.RawMessage) (any, error) {
			var forwardArgs any = []any{}
			if named != nil {
				forwardArgs = named
			} else if pos != nil {
				forwardArgs = pos
			}
			rawRes, err := m.CallRaw(ctx, target, fnName, forwardArgs)
			if err != nil {
				return nil, m.upstreamRPCError(target, err)
			}
			if len(rawRes) == 0 || string(rawRes) == "null" {
				return nil, nil
			}
			var out any
			_ = json.Unmarshal(rawRes, &out)
			return out, nil
		}
		reg.Register(fnName, meta)
	}
}

// AttachForwarder wires m onto reg.Fallback so browser RPC calls matching a registered
// service prefix are transparently proxied over signed service-to-service HTTP RPC
// with hop-limit loop protection.
func (m *Mesh) AttachForwarder(reg *lyn.ServerRegistry) {
	reg.Fallback = func(ctx context.Context, r *http.Request, fn string, rawArgs json.RawMessage) (any, *lyn.RpcError) {
		// On guarded (isolated) workers the Fallback runs before reg.Guard, so verify here too:
		// an unsigned browser call must never be re-signed and forwarded by the worker.
		if rpcErr := m.verifyIncoming(r, fn); rpcErr != nil {
			return nil, rpcErr
		}
		hops := HopsFromRequest(r)
		if ctxHops := HopsFromContext(ctx); ctxHops > hops {
			hops = ctxHops
		}
		maxHops := m.effectiveMaxHops()
		if hops >= maxHops {
			return nil, lyn.NewRpcError(
				fmt.Sprintf("Microservice forwarding loop detected (max hops %d reached)", maxHops),
				http.StatusLoopDetected,
			)
		}
		if hops > 0 {
			ctx = WithHops(ctx, hops)
		}

		cfg, ok := m.ResolvePrefix(fn)
		if !ok {
			return nil, lyn.NewRpcError(fmt.Sprintf("Unknown server function %q", fn), http.StatusNotFound)
		}
		var argsAny any = []any{}
		if len(rawArgs) > 0 && string(rawArgs) != "null" {
			_ = json.Unmarshal(rawArgs, &argsAny)
		}
		if c, ok := ClaimsFromRequest(r); !ok || c.Browser {
			ctx = context.WithValue(ctx, ctxKeyForBrowser, true)
		}
		rawRes, err := m.CallRaw(ctx, cfg.Name, fn, argsAny)
		if err != nil {
			return nil, m.upstreamRPCError(cfg.Name, err)
		}
		var out any
		if len(rawRes) > 0 {
			_ = json.Unmarshal(rawRes, &out)
		}
		return out, nil
	}
}

// DiscoverServices inspects reg and groups registered server functions by their declared meta.Service name.
func DiscoverServices(reg *lyn.ServerRegistry) map[string][]string {
	out := make(map[string][]string)
	if reg == nil {
		return out
	}
	for _, meta := range reg.All() {
		svc := strings.TrimSpace(meta.Service)
		if svc == "" {
			continue
		}
		out[svc] = append(out[svc], meta.Name)
	}
	for svc := range out {
		sort.Strings(out[svc])
	}
	return out
}

// SplitPlan generates deterministic worker commands, replica URL maps, and gateway
// LYN_SPLIT_SERVICES configuration for `lyn split:plan`.
func SplitPlan(services []string, replicas, basePort int) SplitPlanResult {
	if replicas < 1 {
		replicas = 1
	}
	if basePort <= 0 {
		basePort = 8080
	}

	seen := make(map[string]bool, len(services))
	clean := make([]string, 0, len(services))
	for _, s := range services {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		clean = append(clean, s)
	}
	sort.Strings(clean)

	workers := make([]SplitWorker, 0, len(clean)*replicas)
	cmds := make([]string, 0, len(clean)*replicas)
	replicaURLs := make(map[string][]string, len(clean))
	nextPort := basePort + 1

	for _, svc := range clean {
		urls := make([]string, 0, replicas)
		for r := 1; r <= replicas; r++ {
			port := nextPort
			nextPort++
			addr := fmt.Sprintf("127.0.0.1:%d", port)
			url := fmt.Sprintf("http://%s/_lyn/rpc", addr)
			cmd := fmt.Sprintf("LYN_SERVICE=%s LYN_ADDR=%s", svc, addr)
			workers = append(workers, SplitWorker{
				Service: svc,
				Replica: r,
				Host:    "127.0.0.1",
				Port:    port,
				Addr:    addr,
				URL:     url,
				Command: cmd,
			})
			cmds = append(cmds, cmd)
			urls = append(urls, url)
		}
		replicaURLs[svc] = urls
	}

	splitJSONBytes, _ := json.Marshal(replicaURLs)
	splitJSON := string(splitJSONBytes)

	return SplitPlanResult{
		BasePort:          basePort,
		Replicas:          replicas,
		Services:          clean,
		Workers:           workers,
		WorkerCommands:    cmds,
		ReplicaURLs:       replicaURLs,
		SplitServicesJSON: splitJSON,
		GatewayEnv: map[string]string{
			"LYN_SERVICE":        "gateway",
			"LYN_ADDR":           fmt.Sprintf("127.0.0.1:%d", basePort),
			"LYN_SPLIT_SERVICES": splitJSON,
		},
	}
}
