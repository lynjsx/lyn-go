# `src/service`: split your app into services

```go
import "github.com/lynjsx/lyn-go/src/service"
```

Most apps should start as one program (a *monolith*). As an app grows, you may want one part of it,
say billing, to run in its own processes: so it can have more copies than the rest, be deployed and
restarted on its own, or run on machines with access to the payment network. Each such part is a
[service](glossary.md#service) (people also say *microservice*). Lyn lets you mark functions with
`//lyn:service billing` and keep calling them as before. When you run the app in **split mode**, the
billing functions run only in the billing processes, and the main process (the **gateway**) forwards
calls to them over HTTP. That forwarding is a remote procedure call ([RPC](glossary.md#server-function-rpc)).

Don't split early. A split adds network hops, partial failures and a shared secret to manage. Split
when you have a concrete reason: one part needs to scale or deploy separately, or must be isolated
for security. You can mark functions with `//lyn:service` now and keep running one process: nothing
changes until you start split mode.

**Contents:** [How it works](#how-it-works) · [Quick start](#quick-start) · [Use cases](#use-cases) ·
[Common mistakes](#common-mistakes) · [FAQ](#faq) · [Reference](#reference)

## How it works

```text
One process (default)                     Split mode
─────────────────────                     ──────────
browser ──> app                           browser ──> gateway (LYN_SERVICE=gateway)
            └─ ChargeOrder runs here                  │  signed token, round-robin
                                                      ├──> billing #1 (LYN_SERVICE=billing) ─ ChargeOrder runs here
                                                      └──> billing #2 (LYN_SERVICE=billing)
```

Words used on this page:

- **Service**: a named group of server functions (`//lyn:service billing`).
- **Gateway**: the process browsers talk to. It runs everything that is not in a service and forwards
  service functions.
- **Replica**: one copy of a service process. Calls are spread over replicas in turn
  (**round-robin**); if one is down or answers with an HTTP 5xx error, the gateway tries the next
  (**failover**).
- **Function name**: every server function has a full name, `"<Go import path>.<FuncName>"`, such as
  `"app/ui/billing.ChargeOrder"`. `lyn list` prints them. You need it for `service.Call`.
- **Service token**: a short-lived proof (60 seconds) that a call comes from another part of your app,
  signed with a shared secret (`INTERNAL_SERVICE_KEY`) using HMAC-SHA256. Service processes reject calls
  without a valid token, so nobody on the network can call billing directly.
- **Hops**: how many times a call has been forwarded. If services call each other in a circle, the
  count grows; above 8 the call is stopped with HTTP 508 "Loop Detected".

## Quick start

**1. Mark a function**: `ui/billing/billing.lyng`

```go
package billing

import (
	"context"
	"fmt"
	"net/http"
	"os"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/service"
)

// ChargeOrder belongs to the "billing" service. In one process it is a normal
// function. In split mode it runs only in the billing processes, and the
// gateway forwards calls to them.
//
//lyn:service billing
func ChargeOrder(ctx context.Context, orderID string, cents int) (string, error) {
	if cents <= 0 {
		return "", lyn.NewRpcError("amount must be positive", http.StatusUnprocessableEntity)
	}
	caller := "browser"
	if c, ok := service.ClaimsFromContext(ctx); ok {
		caller = c.Service // the service that forwarded the call, e.g. "gateway"
	}
	// ... charge the card with idempotency key "order-"+orderID ...
	return fmt.Sprintf("charged %d cents for %s in %s (pid %d), called by %s",
		cents, orderID, service.SelfName(), os.Getpid(), caller), nil
}
```

**2. Call it from a page**: `ui/shop/checkout.lyng`

```go
package shop

import (
	"app/ui/billing"
	"github.com/lynjsx/lyn-go/lyn"
)

//lyn:route /checkout
func Checkout() lyn.Node {
	msg := lyn.State("")

	return (
		<main>
			<h1>Checkout</h1>
			<button onClick={() => msg = billing.ChargeOrder("order-42", 4900)}>Pay 49.00</button>
			<p>{msg}</p>
		</main>
	)
}
```

**3. Boot the mesh in `main.go`**

```go
package main

import (
	"log"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/dev"
	"github.com/lynjsx/lyn-go/src/service"
)

func main() {
	app := lyn.FromConfig("lyn.json")
	if app.Hot {
		dev.NewStudio(".", app)
	}

	// Reads LYN_SERVICE, LYN_SPLIT_SERVICES and INTERNAL_SERVICE_KEY. With none of
	// them set it does nothing, and every function runs in this one process.
	if err := service.BootFromEnv(app.Server); err != nil {
		log.Fatal(err) // e.g. a billing process started without INTERNAL_SERVICE_KEY
	}
	// Rejects requests that have bounced between services too often (HTTP 508).
	app.Use(service.Default.HopMiddleware())

	app.MustRun()
}
```

**4. Run it as one process, then split**

```bash
lyn serve --port=3000
```

Open http://127.0.0.1:3000/checkout and click **Pay**:

```text
charged 4900 cents for order-42 in app (pid 31020), called by browser
```

Now stop it and run the same code split, with 2 billing replicas:

```bash
lyn serve --split --replicas=2 --port=3000
```

Click **Pay** a few times. The calls now run in the billing processes, alternating between them:

```text
charged 4900 cents for order-42 in billing (pid 32957), called by gateway
charged 4900 cents for order-42 in billing (pid 32964), called by gateway
```

`lyn serve --split` starts the gateway and the replicas, makes up a secret for them, and rebuilds all
of them when you change code. To see what it would run, use `lyn split:plan`:

```bash
lyn split:plan --replicas=2 --port=3000
```

```text
Discovered services (1):
  worker: LYN_SERVICE=billing LYN_ADDR=127.0.0.1:3001  (http://127.0.0.1:3001/_lyn/rpc)
  worker: LYN_SERVICE=billing LYN_ADDR=127.0.0.1:3002  (http://127.0.0.1:3002/_lyn/rpc)
  functions (billing): app/ui/billing.ChargeOrder

Primary gateway env:
  LYN_SERVICE=gateway
  LYN_ADDR=127.0.0.1:3000
  LYN_SPLIT_SERVICES='{"billing":["http://127.0.0.1:3001/_lyn/rpc","http://127.0.0.1:3002/_lyn/rpc"]}'
```

## Use cases

### Split billing into its own service in production

Use this when you deploy the split yourself: the same binary, started several times with different
environment variables.

```bash
lyn build --out=./app

# One secret for the whole cluster. Keep it out of git; put it in your secret manager.
export INTERNAL_SERVICE_KEY=$(openssl rand -hex 32)

# Two billing replicas. They only answer calls signed with the secret.
LYN_SERVICE=billing LYN_ADDR=127.0.0.1:3001 ./app &
LYN_SERVICE=billing LYN_ADDR=127.0.0.1:3002 ./app &

# The gateway: browsers talk to this one. It knows where billing lives.
LYN_SERVICE=gateway LYN_ADDR=127.0.0.1:3000 \
LYN_SPLIT_SERVICES='billing=http://127.0.0.1:3001/_lyn/rpc,http://127.0.0.1:3002/_lyn/rpc' \
./app
```

`LYN_SPLIT_SERVICES` accepts the compact form above (`name=url1,url2;other=url3`) or the JSON that
`lyn split:plan` prints. In production the URLs are usually internal hostnames
(`http://billing-1.internal:3001/_lyn/rpc`). The commands that `split:plan` prints don't include
`INTERNAL_SERVICE_KEY`: add it to every process, or the billing processes refuse all calls and
`BootFromEnv` returns an error.

What each process does:

| Process | `LYN_SERVICE` | Serves |
|---|---|---|
| gateway | `gateway` (or `app`, `primary`, or unset) | pages, endpoints, all functions not in a service; forwards `billing` functions |
| billing replica | `billing` | only the functions marked `//lyn:service billing`; every call must carry a valid token addressed to `billing` |

### Call a service from Go code

Use this when server code (a job, an endpoint, another function), not the browser, needs a service.
A direct Go call such as `billing.ChargeOrder(ctx, ...)` always runs in the current process, even in
split mode. To reach the billing processes, use `service.Call`:

```go
package orders

import (
	"context"

	"app/ui/billing"
	"github.com/lynjsx/lyn-go/src/service"
)

// The full name of a server function is "<Go import path>.<FuncName>".
// `lyn list` prints it in the RPC section.
const chargeOrderFn = "app/ui/billing.ChargeOrder"

// Charge works in both modes. Go code that calls billing.ChargeOrder directly
// always runs it in the current process, even in split mode; only service.Call
// sends it to the billing processes.
func Charge(ctx context.Context, orderID string, cents int) (string, error) {
	if service.Has("billing") { // true in split mode, on the gateway
		return service.Call[string](ctx, "billing", chargeOrderFn, orderID, cents)
	}
	return billing.ChargeOrder(ctx, orderID, cents)
}
```

Arguments are sent as a JSON array in parameter order (without `ctx`), and the result is decoded into
the type you give `Call` (`string` here). An error from the function comes back as a `*lyn.RpcError`
with the status and message a browser would get (for example 422 "amount must be positive").

### Call a separate Lyn app over the mesh

Use this when the other service is a different program (another team's app, a legacy system rebuilt in
Lyn) rather than a split of your own. You register it by hand and protect it with
`service.Middleware`.

The calling app ("shop"):

```go
package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/lynjsx/lyn-go/src/service"
)

func main() {
	service.Identify("shop") // our name, sent in every token
	err := service.Register(service.Config{
		Name: "billing",
		URLs: []string{ // two copies; calls alternate and skip one that is down
			"http://127.0.0.1:3081/_lyn/rpc",
			"http://127.0.0.1:3082/_lyn/rpc",
		},
		Secret:  os.Getenv("INTERNAL_SERVICE_KEY"),
		Timeout: 5 * time.Second,
		Retries: 1,
	})
	if err != nil {
		log.Fatal(err)
	}

	ctx := context.Background()
	msg, err := service.Call[string](ctx, "billing", "app/ui/billing.ChargeOrder", "order-42", 4900)
	fmt.Println(msg, err)
}
```

The receiving app ("billing"), started with the same `INTERNAL_SERVICE_KEY`:

```go
package main

import (
	"log"
	"os"

	_ "app/ui/billing" // the functions this service offers

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/service"
)

func main() {
	secret := os.Getenv("INTERNAL_SERVICE_KEY")
	if secret == "" {
		log.Fatal("INTERNAL_SERVICE_KEY is required")
	}
	service.Identify("billing")

	app := lyn.FromConfig("lyn.json")
	// Every request must carry a valid, unexpired token signed with the shared
	// secret by the "shop" service. Anything else gets 401 or 403.
	app.Use(service.Middleware(secret, "shop"))
	app.MustRun()
}
```

Results:

```text
charged 4900 cents for order-42 in billing (pid 32069), called by shop <nil>   ← right secret
 Invalid or expired service token                                              ← wrong secret
{"error":"Missing service bearer token","ok":false}                            ← curl without a token
```

`service.Middleware` protects every route of that app. To protect only some functions, register
`service.RouteMiddleware(secret, "shop")` with `auth.RegisterMiddleware` and put `//lyn:middleware <name>`
on those functions (see [auth.md](auth.md)).

### Know who is calling, and for which user

Use this in a service function that must act for the signed-in user, or treat calls differently by
caller. The gateway puts the end user in the signed token, and service processes use it as the
signed-in user, so `//lyn:auth` and `auth.Default.User` work there too.

```go
package billing

import (
	"context"
	"fmt"
	"log"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
	"github.com/lynjsx/lyn-go/src/service"
)

// MyInvoices lists the signed-in user's invoices. //lyn:auth is checked on the
// gateway and again in the billing process, which trusts the user the gateway
// put in the signed token.
//
//lyn:service billing
//lyn:auth
func MyInvoices(ctx context.Context) ([]string, error) {
	user := auth.Default.User(lyn.Request(ctx)) // never take the user ID from the arguments
	if user == nil {
		return nil, lyn.NewRpcError("sign in first", 401)
	}

	if c, ok := service.ClaimsFromContext(ctx); ok {
		// Only present on calls that came through the mesh.
		log.Printf("MyInvoices for %s, forwarded by %s (hop %d)", user.ID, c.Service, c.Hops)
	}

	// ... SELECT * FROM invoices WHERE user_id = user.ID ...
	return []string{fmt.Sprintf("INV-1001 for %s", user.Email)}, nil
}
```

The forwarded user carries `ID`, `Email`, `Name`, `Role` and `Abilities`. If you configure
`auth.Manager.Provider`, the service process loads the user again by ID instead.

### Run the scheduler once, not once per process

Use this when your `main.go` also starts [scheduled tasks](schedule.md) or [queue workers](queue.md). In
split mode the same binary runs as the gateway *and* as every replica, so everything in `main` runs in
each of them.

```go
package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"

	_ "app/jobs"
	_ "app/tasks"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/queue"
	"github.com/lynjsx/lyn-go/src/schedule"
	"github.com/lynjsx/lyn-go/src/service"
)

func main() {
	app := lyn.FromConfig("lyn.json")
	if err := service.BootFromEnv(app.Server); err != nil {
		log.Fatal(err)
	}
	app.Use(service.Default.HopMiddleware())

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// In split mode the same binary runs as the gateway and as every service
	// process. Start the scheduler once, on the gateway (or in a normal
	// single-process run), or each task would run once per process.
	if !service.IsIsolated() {
		go schedule.Default.Start(ctx)
	}

	// Queue workers: with the in-memory driver each process has its own queue, so
	// every process that dispatches jobs needs its own worker. With the database
	// driver one set of workers can serve all processes.
	go (&queue.Worker{Queues: []string{"default"}}).Start(ctx)

	go app.MustRun()
	<-ctx.Done()
}
```

`service.IsIsolated()` is true in a service replica (any `LYN_SERVICE` other than `gateway`, `app` or
`primary`) and must be called after `BootFromEnv`. With several gateways, also use
[`OnOneServer`](schedule.md#run-a-task-on-only-one-server).

## Common mistakes

**Server code calls `billing.ChargeOrder(...)` and it runs in the gateway.**
Cause: a direct Go function call is a normal call in the current process. Only calls that arrive as
RPCs (from the browser) are forwarded automatically.
Fix: use `service.Call` ([use case](#call-a-service-from-go-code)).

**`Unknown server function "billing.ChargeOrder"` (404).**
Cause: the function name is wrong. Names are `"<Go import path>.<FuncName>"`, for example
`"app/ui/billing.ChargeOrder"`, not `"billing.ChargeOrder"`.
Fix: copy the name from `lyn list` or `lyn split:plan`.

**Every call to billing fails with `Forbidden`, and the billing process logs nothing useful.**
Cause: `INTERNAL_SERVICE_KEY` is missing or different between the gateway and the replicas, or the
gateway and replicas run different Lyn versions (replicas need the `aud` and `fn` token fields).
Fix: give every process the same key, and deploy the gateway and replicas together.

**`BootFromEnv` returns `isolated service "billing" requires INTERNAL_SERVICE_KEY`.**
Cause: a replica started without the secret. It would reject every call, so this is fatal on purpose.
Fix: set `INTERNAL_SERVICE_KEY` (the commands from `lyn split:plan` don't include it).

**`Function belongs to service default, not billing` (403).**
Cause: a request for a non-billing function reached a billing replica. Replicas only serve their own
functions.
Fix: send browsers to the gateway, never to replicas. Keep replica ports private.

**`Upstream service billing is unavailable` (502).**
Cause: no replica answered (all down, wrong URL in `LYN_SPLIT_SERVICES`, or a firewall). The real
error, with the address, is in the gateway log; browsers only see the generic message.
Fix: check the gateway log and the URLs.

**A customer is charged twice when a replica crashes.**
Cause: if a replica answers with HTTP 5xx or the connection breaks, the gateway tries the next replica
(and `Retries` adds more tries). The first replica may have charged the card before it failed.
Fix: make service functions [idempotent](glossary.md#idempotent): pass an idempotency key
(`"order-"+orderID`) to the payment provider, or check whether the work is already done.

**Scheduled tasks run three times in split mode.**
Cause: the scheduler starts in every process.
Fix: start it only when `!service.IsIsolated()` ([use case](#run-the-scheduler-once-not-once-per-process)).

**Anyone can call `ChargeOrder` with any order ID.**
Cause: a page calls it (`onClick={() => billing.ChargeOrder(...)}`), so it is a normal browser RPC on the gateway,
in both modes.
Fix: treat it like any RPC: add `//lyn:auth`, take the user from the session (not from arguments), and
check that the user may touch that order. A service function that no page calls answers 404 to browsers.

**`Unknown server function` (404) for a service function that exists.**
Cause: no page calls it, so it answers only requests with a verified service token.
Fix: call it with `service.Call`, and verify the token in the receiving app (`service.Middleware`, or
`service.BootFromEnv` with `LYN_SERVICE`).

**HTTP 508 `Microservice forwarding loop detected`.**
Cause: services call each other in a circle (billing calls orders, which calls billing...), more than
8 hops deep.
Fix: break the circle. Usually one of the calls should be a queue job or an event instead.

## FAQ

**Do I need Kubernetes or a service registry?** No. The gateway learns the replica URLs from
`LYN_SPLIT_SERVICES` (or `service.Register`). Any process manager works: systemd, Docker Compose,
Kubernetes.

**Can one function belong to two services?** No. One `//lyn:service` name per function.

**Can a service have pages?** Pages, endpoints and functions without `//lyn:service` are served by the
gateway. Replicas only answer RPCs for their own service.

**Is the traffic between services encrypted?** The token is signed, not encrypted, and the transport is
whatever URL you configure. Use `https://` URLs or a private network if calls carry sensitive data.

**How do I test split mode locally?** `lyn serve --split --replicas=2`. To call a replica by hand you
need a token: see `service.SignClaims` in the reference.

## Reference

Zero-dependency Microservice RPC Mesh with `//lyn:service <name>` compiler annotations, multi-replica
round-robin load balancing & automatic failover (`URLs []string`), `X-Lyn-Hops` forwarding loop detection
(`508 Loop Detected`), environment-driven split booting (`BootFromEnv`), deterministic split topology
planning (`SplitPlan`), and short-lived HMAC-SHA256 service-to-service authentication
(`INTERNAL_SERVICE_KEY`).

### Directive (`//lyn:service`)

Annotate server RPC functions in `.lyng` files with `//lyn:service <name>` so Lyn groups them into
logical services. A function with the directive is always registered as an RPC, even if no page calls
it. In monolith mode they execute in-process; in split mode (`BootFromEnv` / `lyn serve --split`), the
gateway transparently forwards calls to that service's replicas:

```go
//lyn:service billing
func ChargeCard(ctx context.Context, userID string, cents int) (map[string]any, error) {
    return map[string]any{"charged": cents, "user": userID}, nil
}
```

### Key types & constants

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
    Prefixes []string      // function-name prefixes routed to this service by AttachForwarder (e.g. "app/ui/billing.")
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

// Mesh fields
MaxHops     int                                   // default 8
Client      *http.Client                          // default: a client with Config.Timeout
ForwardUser func(ctx context.Context) *auth.User  // default: auth.Default.User of the request in ctx
Logf        func(format string, args ...any)      // transport errors hidden from browsers (default log.Printf)
```

### API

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
    Browser   bool           `json:"brw,omitempty"` // passed on for a browser by the gateway
    Hops      int            `json:"hop,omitempty"` // signed hop count
    User      *ForwardedUser `json:"usr,omitempty"` // end user (ID, Email, Name, Role, Abilities)
    IssuedAt, ExpiresAt int64
    Extra     map[string]any `json:"extra,omitempty"`
}
type VerifyOptions struct { AllowedServices []string; Audience, Fn string; MaxHops int }
func SignToken(serviceName, secret string, ttl time.Duration, extra ...map[string]any) (string, error)
func SignClaims(c Claims, secret string, ttl time.Duration) (string, error) // ttl <= 0 means 60s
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

- **Function names**: the `fn` argument of `Call`, `CallRaw` and `Prefixes` is the registered RPC name,
  `"<Go import path>.<FuncName>"` (for `ui/billing/billing.lyng` in module `app`:
  `"app/ui/billing.ChargeOrder"`).
- **Direct Go calls are local**: only RPCs received over HTTP are forwarded (`WrapRegistryForSplit`
  replaces the registry's call, not the Go function). Use `Call` from server code.
- **Multi-replica round-robin & failover**: Supply `URLs` (e.g. `[]string{"http://127.0.0.1:8081/_lyn/rpc", "http://127.0.0.1:8082/_lyn/rpc"}`) to distribute requests across replicas atomically and fail over automatically on transport errors or HTTP 5xx responses. A call makes `max(Retries+1, len(URLs))` attempts, with a short pause (25 ms × attempt) between them. Errors below 500 (such as 401, 403, 422) are returned at once.
- **Loop protection (`508 Loop Detected`)**: Every forwarded RPC increments `X-Lyn-Hops`. If incoming or outgoing hops exceed `Mesh.MaxHops` (default `8`), `CallRaw`, `AttachForwarder`, and `HopMiddleware()` return HTTP `508 Loop Detected`.
- **`BootFromEnv(app.Server)`**: Reads `LYN_SERVICE`, `INTERNAL_SERVICE_KEY`, and `LYN_SPLIT_SERVICES` (either JSON `{"billing":["http://127.0.0.1:8081/_lyn/rpc"]}` or compact `billing=url1,url2;reports=url3`). On non-gateway nodes (`LYN_SERVICE=billing`), sets `app.Server.ActiveService = "billing"` so the node only serves its own RPCs; on the gateway, wraps remote `//lyn:service` RPCs and attaches the fallback forwarder. Services from `LYN_SPLIT_SERVICES` are registered with the shared secret, no `Prefixes` and `Retries` 0 (failover across replicas still applies). With none of the variables set it does nothing.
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
- **Verified claims propagation**: Both `service.Middleware(...)` and `service.RouteMiddleware(...)` (used with `//lyn:middleware`) make verified `*service.Claims` accessible via `service.ClaimsFromContext(ctx)` and `service.ClaimsFromRequest(r)`. They check the signature, expiry and (if given) the caller's name, not the audience.
- **Tokens** are `base64url(JSON claims) + "." + base64url(HMAC-SHA256)`, valid for 60 seconds when
  minted by `CallRaw`, and sent as `Authorization: Bearer <token>`.

### Upgrade notes (feedback #3 security fixes)

- Gateway and workers must be upgraded together: workers now require `aud`/`fn` claims that older
  gateways do not send.
- Isolated workers (`LYN_SERVICE` other than `gateway`/`app`/`primary`) refuse all RPCs without
  `INTERNAL_SERVICE_KEY`; previously they accepted unsigned calls.
- `X-Lyn-Hops` on verified requests is read from the signed `hop` claim; the header is ignored.

### Split CLI commands

```bash
# Inspect discovered //lyn:service groups and print replica startup commands + LYN_SPLIT_SERVICES
lyn split:plan [target] [--replicas=2] [--port=8080] [--json]

# Launch local gateway + isolated microservice replicas with hot reload
lyn serve --split --replicas=2
```

`split:plan` gives the gateway `--port` and the replicas the following ports (`--port`+1, +2, ...).
Its commands leave out `INTERNAL_SERVICE_KEY`; add it to every process. `lyn serve --split` picks free
ports and generates a secret itself (or uses `INTERNAL_SERVICE_KEY` from the environment).

### Example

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
    Prefixes: []string{"app/ui/billing."},
    Retries:  2,
})
service.Default.AttachForwarder(app.Server)

// fn is the full RPC name: "<import path>.<FuncName>"
receipt, err := service.Call[map[string]any](ctx, "billing", "app/ui/billing.ChargeCard", "usr_1", 4900)
```
