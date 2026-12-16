# `src/service`

```go
import "github.com/lyn-framework/lyn-go/src/service"
```

Zero-dependency Microservice RPC Mesh with `//lyn:service <name>` compiler annotations, multi-replica round-robin load balancing & automatic failover (`URLs []string`), `X-Lyn-Hops` forwarding loop detection (`508 Loop Detected`), environment-driven split booting (`BootFromEnv`), deterministic split topology planning (`SplitPlan`), and short-lived HMAC-SHA256 service-to-service authentication (`INTERNAL_SERVICE_KEY`).

## Directive (`//lyn:service`)

Annotate server RPC functions in `.lyng` files with `//lyn:service <name>` so Lyn groups them into logical services. In monolith mode they execute in-process; in split mode (`BootFromEnv` / `lyn serve --split`), the gateway transparently forwards calls to that service's replicas:

```go
//lyn:service billing
func ChargeCard(ctx context.Context, userID string, cents int) (map[string]any, error) {
    return map[string]any{"charged": cents, "user": userID}, nil
}
```

## Key Types & Constants

```go
const (
    DefaultMaxHops = 8
    HeaderLynHops  = "X-Lyn-Hops"
)

var Default = NewMesh("app")

type Config struct {
    Name     string
    URL      string        // single endpoint URL, e.g. "http://127.0.0.1:8081/_lyn/rpc"
    URLs     []string      // optional multi-replica URLs for round-robin + automatic failover
    Secret   string        // HMAC secret (falls back to INTERNAL_SERVICE_KEY)
    Prefixes []string      // RPC FQN prefixes routed to this service (e.g. "billing.")
    Timeout  time.Duration // defaults to 10s
    Retries  int           // transient retries on 5xx / transport error
}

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

type SplitWorker struct {
    Service string `json:"service"`
    Replica int    `json:"replica"`
    Host    string `json:"host"`
    Port    int    `json:"port"`
    Addr    string `json:"addr"`
    URL     string `json:"url"`
    Command string `json:"command"`
}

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
```

## API

```go
// Mesh registration & discovery (package wrappers delegate to Default)
func Identify(name string)
func SelfName() string
func IsIsolated() bool
func Register(cfg Config) error
func Has(serviceName string) bool
func ResolveService(serviceName string) (Config, bool)
func Services() []ServiceInfo
func BootFromEnv(reg *lyn.ServerRegistry) error
func DiscoverServices(reg *lyn.ServerRegistry) map[string][]string
func ParseSplitServices(raw string) (map[string][]string, error)
func SplitPlan(services []string, replicas, basePort int) SplitPlanResult
func Call[T any](ctx context.Context, serviceName, fn string, args ...any) (T, error)
func CallOn[T any](ctx context.Context, m *Mesh, serviceName, fn string, args ...any) (T, error)

// Mesh methods
func NewMesh(selfName string) *Mesh
func (m *Mesh) Identify(name string)
func (m *Mesh) SelfName() string
func (m *Mesh) IsIsolated() bool
func (m *Mesh) Register(cfg Config) error
func (m *Mesh) Has(serviceName string) bool
func (m *Mesh) ResolveService(serviceName string) (Config, bool)
func (m *Mesh) ResolvePrefix(fnName string) (Config, bool)
func (m *Mesh) Services() []ServiceInfo
func (m *Mesh) CallRaw(ctx context.Context, serviceName, fn string, args any) (json.RawMessage, error)
func (m *Mesh) BootFromEnv(reg *lyn.ServerRegistry) error
func (m *Mesh) WrapRegistryForSplit(reg *lyn.ServerRegistry)
func (m *Mesh) AttachForwarder(reg *lyn.ServerRegistry)

// Forwarding loop detection (HTTP 508 Loop Detected when X-Lyn-Hops > MaxHops)
func WithHops(ctx context.Context, hops int) context.Context
func HopsFromRequest(r *http.Request) int
func HopsFromContext(ctx context.Context) int
func (m *Mesh) CheckHops(r *http.Request) *lyn.RpcError
func (m *Mesh) HopMiddleware() lyn.Middleware

// Service-to-Service HMAC-SHA256 Auth
type Claims struct {
    Service   string         `json:"svc"`           // caller
    Audience  string         `json:"aud,omitempty"` // target service
    Fn        string         `json:"fn,omitempty"`  // RPC the token was minted for
    Hops      int            `json:"hop,omitempty"` // signed hop count
    User      *ForwardedUser `json:"usr,omitempty"` // end user (ID, Email, Name, Role, Abilities)
    IssuedAt, ExpiresAt int64
    Extra     map[string]any `json:"extra,omitempty"`
}
type VerifyOptions struct { AllowedServices []string; Audience, Fn string; MaxHops int }
func SignToken(serviceName, secret string, ttl time.Duration, extra ...map[string]any) (string, error)
func SignClaims(c Claims, secret string, ttl time.Duration) (string, error)
func VerifyToken(token, secret string) (*Claims, error)
func VerifyRequest(r *http.Request, secret string, allowedServices ...string) (*Claims, error)
func VerifyRequestWith(r *http.Request, secret string, opts VerifyOptions) (*Claims, error)
func ForwardUserOf(u *auth.User) *ForwardedUser
func (f *ForwardedUser) AuthUser() *auth.User
func ForwardedUserFromRequest(r *http.Request) (*auth.User, bool) // an auth.IdentitySource
func (m *Mesh) GuardRegistry(reg *lyn.ServerRegistry, secret string)
func ClaimsFromRequest(r *http.Request) (*Claims, bool)
func ClaimsFromContext(ctx context.Context) (*Claims, bool)
func ClearRequestClaims(r *http.Request)
func Middleware(secret string, allowedServices ...string) lyn.Middleware
func RouteMiddleware(secret string, allowedServices ...string) auth.RouteMiddleware
```

- **Multi-replica round-robin & failover**: Supply `URLs` (e.g. `[]string{"http://127.0.0.1:8081/_lyn/rpc", "http://127.0.0.1:8082/_lyn/rpc"}`) to distribute requests across replicas atomically and fail over automatically on transport errors or HTTP 5xx responses.
- **Loop protection (`508 Loop Detected`)**: Every forwarded RPC increments `X-Lyn-Hops`. If incoming or outgoing hops exceed `Mesh.MaxHops` (default `8`), `CallRaw`, `AttachForwarder`, and `HopMiddleware()` return HTTP `508 Loop Detected`.
- **`BootFromEnv(app.Server)`**: Reads `LYN_SERVICE`, `INTERNAL_SERVICE_KEY`, and `LYN_SPLIT_SERVICES` (either JSON `{"billing":["http://127.0.0.1:8081/_lyn/rpc"]}` or compact `billing=url1,url2;reports=url3`). On non-gateway nodes (`LYN_SERVICE=billing`), sets `app.Server.ActiveService = "billing"` so the node only serves its own RPCs; on the gateway, wraps remote `//lyn:service` RPCs and attaches the fallback forwarder.
- **Isolated workers verify every RPC**: on an isolated node `BootFromEnv` calls `GuardRegistry`, so
  `reg.Guard` (chained with any existing guard) and the mesh `Fallback` only accept a valid service
  token with `aud` = this service, a matching `fn` and a signed hop count `<= MaxHops`. If
  `INTERNAL_SERVICE_KEY` is empty the worker **fails closed**: every RPC is rejected and
  `BootFromEnv` returns an error (treat it as fatal). Unsigned calls are never re-signed and forwarded.
- **End-user identity**: `CallRaw` forwards the caller's user (default `auth.Default.User` of the
  request bound to `ctx`; override with `Mesh.ForwardUser`) as the signed `usr` claim. Isolated workers
  install `auth.SetIdentitySource(service.ForwardedUserFromRequest)`, so `//lyn:auth` / gates work on
  workers. With an `auth.Manager.Provider` configured the forwarded user is re-loaded by ID.
- **No internal details to browsers**: transport failures (`dial tcp 10.0.0.11:8081 ...`) are logged
  via `Mesh.Logf` (default `log.Printf`) and surface as a generic `502 Upstream service X is unavailable`.
- **Verified claims propagation**: Both `service.Middleware(...)` and `service.RouteMiddleware(...)` (used with `//lyn:middleware`) make verified `*service.Claims` accessible via `service.ClaimsFromContext(ctx)` and `service.ClaimsFromRequest(r)`.

## Upgrade notes (feedback #3 security fixes)

- Gateway and workers must be upgraded together: workers now require `aud`/`fn` claims that older
  gateways do not send.
- Isolated workers (`LYN_SERVICE` other than `gateway`/`app`/`primary`) refuse all RPCs without
  `INTERNAL_SERVICE_KEY`; previously they accepted unsigned calls.
- `X-Lyn-Hops` on verified requests is read from the signed `hop` claim; the header is ignored.

## Split CLI Commands

```bash
# Inspect discovered //lyn:service groups and print replica startup commands + LYN_SPLIT_SERVICES
lyn split:plan [target] [--replicas=2] [--port=8080] [--json]

# Launch local gateway + isolated microservice replicas with hot reload
lyn serve --split --replicas=2
```

## Example

```go
// Automatic split-mode boot (no-op in monolith mode unless LYN_SPLIT_SERVICES is set)
if err := service.BootFromEnv(app.Server); err != nil {
    log.Fatal(err)
}
app.Use(service.Default.HopMiddleware())

// Or register peer replicas manually
service.Identify("gateway")
_ = service.Register(service.Config{
    Name: "billing",
    URLs: []string{
        "http://127.0.0.1:8081/_lyn/rpc",
        "http://127.0.0.1:8082/_lyn/rpc",
    },
    Prefixes: []string{"billing."},
    Retries:  2,
})
service.Default.AttachForwarder(app.Server)

receipt, err := service.Call[map[string]any](ctx, "billing", "billing.ChargeCard", "usr_1", 4900)
```
