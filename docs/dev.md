# `src/dev`

```go
import "github.com/lynjsx/lyn-go/src/dev"
```

Native Go live-reloading dev server (`lyn serve`, including split microservice orchestration), SSE HMR hub (`/_lyn/hmr`), HTTP/SQL request profiler, `.lyng`-mapped dark-mode panic & compile error pages, and Lyn Studio (`/_lyn/studio`) with Queue Progress and Live Subscriptions panels.

## API

```go
type ServeOptions struct {
    Target   string // Directory or single .lyng file
    Host     string
    Port     int
    RootComp string // Root component when serving a single .lyng file
    Hot      bool
    Split    bool   // Auto-spawn isolated microservice workers for //lyn:service RPCs
    Replicas int    // Number of replicas per split service (default 1)
    Service  string // Run as a single isolated microservice node (LYN_SERVICE=<name>)
}

func Serve(ctx context.Context, opts ServeOptions) error
func NewStudio(rootDir string, app *lyn.App) *Studio       // disabled no-op outside Hot/Debug (or LYN_STUDIO=0)
func StudioEnabled(app *lyn.App) bool
func (s *Studio) Enabled() bool
func (s *Studio) Close()                                     // detach the SQL profiler hook
func IsLocalDevRequest(r *http.Request) bool
func IsLoopbackListenHost(host string) bool
func RedactURL(raw string) string
func NewProfiler() *Profiler
func NewHMRHub(codeHash, cssHash string) *HMRHub
func PanicHook(rootDir string) func(w http.ResponseWriter, r *http.Request, recovered any)
func RedactHeaders(h http.Header) map[string]string
func FingerprintFiles(dir string, exts []string) (string, map[string]time.Time)
func RenderErrorPage(w http.ResponseWriter, r *http.Request, title, message, sourceFile string, errLine int, extraTrace string, rootDir string)
func RenderCompileErrors(w http.ResponseWriter, r *http.Request, errs []*compiler.CompileError, rootDir string)
```

## Wiring Lyn Studio & Panic Pages

`dev.NewStudio(".", app)` automatically wires `app.Studio`, `app.OnRequest` (HTTP/SQL profiler), and `app.OnPanic` (`dev.PanicHook`), so you do **not** need to register `/_lyn/studio` manually on an outer `ServeMux`.

Studio is only enabled when `app.Hot` or `app.Debug` is set (as under `lyn serve`), or when `LYN_STUDIO=1`; `LYN_STUDIO=0` forces it off. Otherwise `NewStudio` returns a disabled Studio (answers `404`, installs no hooks), so leaving the call in production code is safe:

```go
app := lyn.FromConfig("lyn.json")
studio := dev.NewStudio(".", app)
studio.Migrator = migrator // optional: enables Studio Migrations run/rollback UI
```

If you only want the rich `.lyng`-mapped panic error page without mounting Lyn Studio:

```go
app.OnPanic = dev.PanicHook(rootDir)
```

`app.OnPanic` (e.g. `dev.PanicHook`) only runs when `app.Debug` or `app.Hot` is set — `lyn.App` enforces that. Even then, the detailed page (stack trace, redacted headers, SQL log) is rendered only for local developer requests (`dev.IsLocalDevRequest`); other clients get a generic `500` and the details go to the server log. Sensitive headers (anything containing `auth`, `cookie`, `token`, `secret`, `key`, `session`, `csrf`, ...) and sensitive query parameters (`token`, `key`, `secret`, `password`, `signature`, `code`, `state`, ...) are masked.

## Lyn Studio Endpoints (`/_lyn/studio`)

### Studio access rules

Every Studio request must pass, in order:

1. **Host allow-list** (DNS-rebinding defence): `localhost`, `*.localhost`, `127.0.0.0/8`, `[::1]` (any port), plus `studio.AllowedHosts` / `LYN_STUDIO_HOSTS` (comma-separated).
2. **Origin**: if present it must equal the request's own host (`null` is refused).
3. **Loopback client**: `RemoteAddr` must be loopback. Behind `lyn serve` the dev proxy strips client-supplied `X-Lyn-Dev-Client` / `X-Lyn-Dev-Secret`, sets the real client IP and authenticates it with a per-process secret passed to the app as `LYN_DEV_PROXY_SECRET`. Any non-loopback hop in `X-Forwarded-For` / `X-Real-IP` / `Forwarded` (any same-host proxy) also denies access. `studio.Guard` can replace this check only (explicit opt-out); rules 1, 2 and 4 still apply.
4. **API calls** (`/_lyn/studio/api/*`, GETs included) need `X-Lyn-Studio: 1` and must not be `Sec-Fetch-Site: cross-site`.

Studio responses never carry `Access-Control-*` headers, even if app-wide CORS middleware set them. `lyn serve --host <non-loopback>` logs a warning; remote clients still cannot reach Studio or see compile-error details (they get a generic `503`).

Impersonation is per browser session (`auth.Manager.ImpersonateSession`), never process-wide. The SQL runner accepts exactly one read-only statement (`SELECT` / `WITH` / `VALUES` / allow-listed read-only `PRAGMA`s; no `INTO`, DML/DDL or side-effect functions) and runs it in a read-only transaction that is always rolled back (`PRAGMA query_only` on SQLite).

JSON APIs under `/_lyn/studio/api/`:

- `GET /_lyn/studio/api/overview` — counts of pages, endpoints, RPCs, components, Go version, and masked `.env` values.
- `GET /_lyn/studio/api/routes` — registered pages, JSON endpoints, and RPCs (powers the interactive RPC Playground).
- `GET /_lyn/studio/api/queues` — `stats` (`queue.QueueStats`), live job `progress` (`queue.Default.AllProgress()`), `pending`, `failed`, `schedules`, and `workflows`, plus `POST /_lyn/studio/api/queues/retry`.
- `GET /_lyn/studio/api/live` — realtime subscription diagnostics from `live.Default.Stats()` (`transport`, registered `channels`, `watchedTables`, active SSE `subscribers`, `published` count, `cursor`, `hubUrl`, `retentionSeconds`).
- `GET /_lyn/studio/api/db/tables`, `db/rows`, `POST db/query` — read-only SQL browser (see rules above) and Migrations panel.
- `GET /_lyn/studio/api/profiler`, `traces`, `runtime`, `diagnostics`, `impersonation` — request/SQL waterfall, OTel traces, Mail/Cache/Broadcast inspector, live `lyn check` diagnostics, and dev user impersonation.

## Split Microservice Dev Server

When your `.lyng` files declare `//lyn:service <name>` RPCs, `lyn serve --split --replicas 2` (or `ServeOptions{Split: true, Replicas: 2}`) compiles your binary once and launches an authenticated local gateway plus isolated worker replicas (`LYN_SERVICE=<name>`, `LYN_SPLIT_SERVICES`, and an ephemeral `INTERNAL_SERVICE_KEY`), restarting them atomically on file saves. Pass `ServeOptions{Service: "billing"}` (`lyn serve --service=billing`) to run a single isolated service node directly.

## Dev server hygiene

Hot reloads remove the previous `lyn-dev-app-*` binary once the old process has exited; stale binaries from crashed sessions are removed on start and on shutdown. Compiler panics during rebuilds, Studio diagnostics or single-file staging are recovered and shown as build errors.

## Debugging server code

The generated Go in `.lyn-cache/gen/` carries `//line` directives, so the Go toolchain reports your `.lyng` files instead of the generated `_lyn.go` files. This covers `go build` and `go vet` errors (also the build errors shown by `lyn serve`), panics, stack traces, `runtime.Caller` and debuggers:

```text
ui/catalog.lyng:27: cannot use "oops" (untyped string constant) as int value in variable declaration

site/ui.Money(...)
	/home/me/site/ui/catalog.lyng:27
```

Every declaration and statement keeps its own line, including code after multi-line JSX, inside JSX expressions and in `lyn.Map` callbacks. Lines the compiler adds (registration in `init()`, RPC decoding) still point at the generated file.

To step through server code with [Delve](https://github.com/go-delve/delve), build with the overlay and set breakpoints by `.lyng` file and line:

```bash
lyn compile .
go build -gcflags='all=-N -l' -overlay=.lyn-cache/overlay.json -o /tmp/app-debug .
dlv exec /tmp/app-debug
(dlv) break ui/catalog.lyng:27
(dlv) continue
```

For tests, use `go test -c -gcflags='all=-N -l' -overlay=.lyn-cache/overlay.json -o /tmp/ui.test ./ui` and `dlv exec /tmp/ui.test -- -test.run TestName`. In VS Code (Go extension), add `"buildFlags": "-overlay=${workspaceFolder}/.lyn-cache/overlay.json"` to the launch configuration. Breakpoints in `.lyng` files need the `debug.allowBreakpointsEverywhere` setting.

Coverage works the same way: `lyn test -coverprofile=cover.out ./...` then `lyn cover -func=cover.out` or `lyn cover -html=cover.out -o cover.html` reports `.lyng` files and lines (see the USERGUIDE testing section; plain `go test -cover` with an overlay fails because Go's cover tool does not read overlays).

Browser code has its own source maps: with `app.Debug` set (as under `lyn serve`), pages ship readable component JS with an inline source map to the `.lyng` lines, and a `debugger` statement in a handler stops in the browser's DevTools.
