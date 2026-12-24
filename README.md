# Lyn for Go (`lyn-go`)

**Interactive web apps in plain Go.** Write components as Go functions returning `lyn.Node` with JSX in `.lyng` files. Lyn renders them on the server with full static typing, compiles the reactive parts into tiny JavaScript on top of a **3.9 KB** gzipped runtime, turns the exported Go functions your event handlers call into typed RPC endpoints automatically (unexported helpers run in the browser and are never endpoints), and compiles the whole app into a **single native Go binary** with zero external dependencies and no Node.js required.

**[Lyn Go on lynjsx.com](https://lynjsx.com/go)** · [Guides](https://lynjsx.com/go/docs) · [Live demos](https://lynjsx.com/go/demo)

> New to Lyn-Go? Start with the step-by-step **[Developer User Guide (`USERGUIDE.md`)](USERGUIDE.md)** (tiny copy-paste examples for every feature), or build a complete app in the **[step-by-step tutorial](docs/tutorial.md)**, then use **[`docs/README.md`](docs/README.md)** (a first-week learning path and an "I want to ..." index per feature). Unfamiliar words are explained in the **[glossary](docs/glossary.md)**. For AI assistants: **[`llms.txt`](llms.txt)**.

```go
package counter

import (
    "fmt"
    "sync"

    "github.com/lynjsx/lyn-go/lyn"
)

var (
    mu   sync.Mutex
    cart = map[string]int{}
)

func AddToCart(sku string, qty int) int {
    mu.Lock()
    defer mu.Unlock()
    cart[sku] += qty
    total := 0
    for _, n := range cart {
        total += n
    }
    return total
}

func ProductCard(sku string, name string, price float64) lyn.Node {
    qty := lyn.State(1)
    inCart := lyn.State(0)

    return (
        <article>
            <h2>{name}</h2>
            <p>{qty} × {fmt.Sprintf("%.2f", price)} = <b>{fmt.Sprintf("%.2f", float64(qty)*price)}</b></p>
            <button onClick={() => qty = max(1, qty - 1)}>−</button>
            <button onClick={() => qty++}>+</button>
            <button onClick={() => inCart = AddToCart(sku, qty)}>Add to cart</button>
            {inCart > 0 ? <p>{inCart} in your cart</p> : nil}
        </article>
    )
}
```

That's the whole feature:

- **Finished HTML on first paint.** `ProductCard` renders on the server with Go's native performance and concurrency.
- **`+` and `−` never touch the server.** `qty`, `max()`, and `fmt.Sprintf("%.2f", ...)` compile to small JavaScript keeping Go's behavior.
- **"Add to cart" calls `AddToCart()` on the server.** Lyn sees that the handler calls it and generates a zero-reflection typed RPC wrapper at `POST /_lyn/rpc` with `X-Lyn-Rpc` / `Origin` / `Sec-Fetch-Site` protection built in.
- **Compiles to one Go binary, clean source tree.** `lyn build` compiles every `.lyng` file into `.lyn-cache/gen/` with a Go `-overlay` file (keeping `ui/` 100% pure `.lyng` files) and embeds the minified browser runtime via `//go:embed`, producing a single standalone executable.

## Why Lyn-Go

- **One language, one file, zero Node.js.** Markup, client reactivity, and server logic live side-by-side in Go with zero third-party Go dependencies in `go.mod`.
- **JavaScript only where it pays.** A component without state or handlers ships **0 bytes** of JS. Interactive islands run on a **3.9 KB** gzipped core runtime (`/_lyn/lyn.js`). Blocks, child components, shared context, RPC client, reactive `call.js`, realtime `live.js`, SPA navigation, and Go stdlib helpers (`fmt.Sprintf`, `strings.*`, `strconv.*`, `math.*`, `slices.*`, `url.QueryEscape`, etc.) are tree-shaken per page.
- **Reactive `lyn.Call` with Upload Progress.** `data, status, errMsg, loading, run, progress := lyn.Call[T](url, ...)` wraps external API fetches, callbacks, and multipart `File`/`Blob`/`FormData` uploads with live 0–100% XHR progress, latest-wins race protection, and `AbortController` cleanup.
- **Realtime `lyn.Live` & `lyn.LiveChannel` (`src/live`).** Subscribe component state to auto-tracked DB table reads (`lyn.Live(ListOrders())`) or explicit channels (`lyn.LiveChannel("job:"+id, init)`) with deny-by-default channel auth, multiplexed ETag `304` polling, native SSE (`?stream=1`), SQL Database, pure-Go RESP2 Redis, Mercure Hub, and external Push Hub transports.
- **File-based pages, reactive `Page`, & shallow SPA navigation.** `ui/pages/products/product.lyng` with `//lyn:route /products/{sku}` and `ui/pages/layout.lyng` render SSR first, swap only the deepest shared `<lyn-slot>` on navigation, keep `lyn.PageTitle`/`lyn.PageHead`/`lyn.PagePath` reactive in the browser, and support shallow URL updates (`lyn.Navigate("?tab="+tab, lyn.WithShallow(), lyn.WithTitle(...))`).
- **JSON & multipart upload endpoints from plain functions.** Put `//lyn:route POST /api/upload` on a Go function accepting `*lyn.UploadedFile` (with `Validate(lyn.UploadRules{...})`, `Hash()`, `Extension()`, `Open()`/`Bytes()`/`SaveTo()`; files over 8 MiB stream to a temp file instead of RAM) or flat JSON structs.
- **Static checks, `lyn lsp` (LSP 3.17), & the Lyn extension for VS Code.** `lyn check` reports JSX, reactivity, prop, and route errors with *"Did you mean ...?"* quick fixes (`--format=text|github|json`). `lyn lsp` delivers zero-dep LSP 3.17 intelligence to **Neovim, Zed, Helix, and VS Code**, alongside the Lyn extension for VS Code, Cursor, Windsurf and VSCodium from [lynjsx/lyn-editors](https://github.com/lynjsx/lyn-editors) (`.lyng` light/dark icons, highlighting, snippets, hover and go to definition across packages), which also has plugins for JetBrains IDEs, Neovim, Helix, Zed and more.
- **Native Go HMR, split clusters & Lyn Studio (`/_lyn/studio`).** `lyn serve` watches `.lyng`/`.go`/`.css` files, hot-reloads CSS immediately or rebuilds & atomically swaps the Go binary (or an entire `--split --replicas=N` microservice cluster) behind an in-process SSE hub. Built-in Lyn Studio provides an RPC Playground, a Component Graph (props, what renders what, and who reads or writes each `lyn.Context`), Auth Impersonation, Middleware Audit, DB Explorer & Migrations, Queue Progress, a UI Kit & CRUD Generator, Request/SQL Profiler, live Diagnostics, JSON for live subscriptions and OTel traces (`/_lyn/studio/api/live`, `/_lyn/studio/api/traces`), and an `Admin ↗` link to `/_lyn/admin`. Studio is development-only: it switches itself off outside `lyn serve` (unless `LYN_STUDIO=1`) and only answers loopback clients on a loopback `Host`.
- **Built-in Application Admin Console (`/_lyn/admin`) & Granular RBAC.** Unlike dev-only Studio, `/_lyn/admin` works in both development and production (fail-closed in production via `dev.NewAdmin` / `dev.MustNewAdmin`) with 9 typed renderers (`stats`, `table`, `chart`, `log`, `detail`, `form`, `import`, `action`, `custom`), CSV Import & Export, rate-limited built-in Login + Localhost Dev Quick Admin Picker, SVG-only icons, a fixed 9-guide Docs dock, and an interactive **Access Control** tab for **Granular RBAC Permission Objects** (`<div permission="key">`, `<Component permission="key" />`, `//lyn:permission`, `isAllowed`/`is_allowed`, Roles & User Groups across 7 SQL tables with in-memory fallback) — see [`docs/admin.md`](docs/admin.md).
- **Full-stack zero-dependency packages under `src/` (all batteries included — see [`docs/`](docs/)):**
  - `src/live` — realtime `lyn.Live(...)` & `lyn.LiveChannel(...)` subscriptions (`app.Live = live.Default`), deny-by-default `live.Channel`, `live.Watch`, ETag `304`, native SSE `?stream=1`, Memory/Database/RESP2 Redis/Mercure/Push Hub ([`docs/live.md`](docs/live.md))
  - `src/lsp` — zero-dep **LSP 3.17** JSON-RPC 2.0 language server over stdio (`lyn lsp`) for Neovim, Zed, Helix, and VS Code ([`docs/lsp.md`](docs/lsp.md))
  - `src/config` — `.env` parser (`export`, multiline quotes, `${VAR:-default}`, secret masking) & dot-notation config ([`docs/config.md`](docs/config.md))
  - `src/validate` — declarative `validate.Validate(data, rules)` AND type-safe struct validation (`validate.Struct(&req)`, `validate.DecodeAndValidate[T](r)`) returning HTTP 422 `*validate.ValidationError` ([`docs/validate.md`](docs/validate.md))
  - `src/auth` — HttpOnly/SameSite cookie sessions (`Lookup`, `PruneExpired`, mutex-safe `Set`/`GetValue`/`Delete`), CSRF, PBKDF2-SHA256, stateless HMAC-SHA256 tokens, **OAuth 2.0 PKCE S256** (`github`, `google`, `discord`, `microsoft`, custom providers), `//lyn:auth`, `//lyn:permission`, `//lyn:ratelimit`, `//lyn:middleware`, **Granular RBAC Permission Objects, Roles & User Groups** (`auth.DefaultPermissions`), `CORS`, `SecurityHeaders`, per-session & Studio impersonation ([`docs/auth.md`](docs/auth.md), [`docs/admin.md`](docs/admin.md))
  - `src/dev` — HMR dev server (`lyn serve`), dev-only **Lyn Studio** (`/_lyn/studio`, `dev.NewStudio`), and production-ready **Application Admin Console** (`/_lyn/admin`, `dev.NewAdmin` / `dev.MustNewAdmin`, `//lyn:admin`) ([`docs/dev.md`](docs/dev.md), [`docs/admin.md`](docs/admin.md))
  - `src/db` — `database/sql` manager (**SQLite / Postgres / MySQL / SQL Server `sqlsrv`**), lazy `db.Register` & `IsConnected`, `EnableWAL`, `TransactionWithOptions` (`BEGIN IMMEDIATE` + nested `SAVEPOINT` / `SAVE TRANSACTION`), `LockForUpdate`, dialect-aware `Upsert`, live `SetReadHook`/`SetWriteHook`, `Schema` DDL, `Migrator`, `Seeder`, generic `Repo[T]`, and N+1-free batched eager loaders ([`docs/db.md`](docs/db.md))
  - `src/cache` — unified `cache.Store` with **Memory** (TTL + `PutTagged`/`FlushTag`), **File**, **Database** (`_lyn_cache`), pure-Go **Redis RESP2** client, `cache.Remember[T]`, and `cache.Fake()` ([`docs/cache.md`](docs/cache.md))
  - `src/storage` — unified `storage.Disk` with path-hardened **Local**, **Memory/Fake**, pure-Go **S3 AWS SigV4** (`PutWithMeta`, GET/PUT `PresignedURL`), unified `TemporaryURL`, HMAC `SignedURL`, and multipart `*lyn.UploadedFile` ([`docs/storage.md`](docs/storage.md))
  - `src/queue` & `src/schedule` — typed background jobs with `WithPriority`, `WithUniqueKey`, opt-in live `ReportProgress`/`JobProgress`/`AllProgress`/`OnProgress`, `Stats`, cache payload overflow, `lyn queue:work|status|failed|retry`, plus a 5-field cron scheduler with `Job`, `Command`, `Describe`, `Weekdays`, `Weekends`, `WeeklyOn`, and `lyn schedule:list|run|work` ([`docs/queue.md`](docs/queue.md), [`docs/schedule.md`](docs/schedule.md))
  - `src/workflow` — **durable step-journaled workflows** (`workflow.Step[T]`, `wf.Sleep`, `workflow.AwaitEvent[T]`, `engine.Signal`) over Memory or Database journals ([`docs/workflow.md`](docs/workflow.md))
  - `src/mail` & `src/notify` — render `.lyng` components directly into HTML emails (`SetNode(lyn.Node)`), `AttachData`, SMTP, zero-dep HTTP APIs (**Resend**, **Postmark**, **Mailgun**), `MemoryMailer.AssertSent`, `.Queue(ctx)`, plus multi-channel notifications (`mail`, `database`, `webhook`, `broadcast`) ([`docs/mail.md`](docs/mail.md), [`docs/notify.md`](docs/notify.md))
  - `src/events` & `src/broadcast` — typed in-process domain event bus (`events.Listen[E]`, `events.Dispatch`, `events.Fake()`) + real-time pub/sub over pure-Go **RFC 6455 WebSockets (`/_lyn/ws`)** and **SSE (`/_lyn/events`)** ([`docs/events.md`](docs/events.md), [`docs/broadcast.md`](docs/broadcast.md))
  - `src/trace` — automatic **OpenTelemetry-compatible tracing** (W3C `traceparent`, HTTP/DB/Cache/Queue/Workflow spans, zero-dep OTLP/HTTP JSON exporter, live span viewer in Lyn Studio) ([`docs/trace.md`](docs/trace.md))
  - `src/lyntest` — feature testing toolkit (`lyntest.New(t, app)`, `ActingAs`, `Guest`, `WithCookie`, `PostMultipart`, `Live`, `RPC`, `AssertRPCOk`, `AssertHeaderContains`, `FakeAll`, `RefreshDatabase`, plus pure-Go headless **`BrowserSession`** via `c.Browser(...)`, and `.RunJS()` for clicks, state and server functions in Node.js) ([`docs/lyntest.md`](docs/lyntest.md))
  - `src/service` — zero-dependency **Microservice RPC Mesh** (`//lyn:service`, multi-replica `URLs []string` round-robin & failover, `X-Lyn-Hops` `508` loop protection, `BootFromEnv`, `SplitPlan`, `lyn serve --split --replicas=N`, `lyn split:plan`) & short-lived HMAC-SHA256 service auth ([`docs/service.md`](docs/service.md))
  - `app.Mount("/shop")` & `lyn.URL` — Lyn behind or inside a chi, Gin, Echo or `net/http` router ([`docs/host-app.md`](docs/host-app.md))
  - `src/ui` & `lyn.ZIndex*` — semantic Z-Index stacking manager (`base`..`tooltip`) + shareable **UI Component Kit** (`DataTable`, `Pagination`, `Modal`, `CrudPanel`, `VirtualList`, `.lyn-ui.json` bundles, `lyn ui:*`) ([`docs/ui.md`](docs/ui.md), [`docs/ui-kit.md`](docs/ui-kit.md))

## Quickstart

**What the machine needs:** Go 1.24 or newer and git. macOS: `brew install go`. Ubuntu and Debian have an old Go: take the
one from [go.dev/dl](https://go.dev/dl/) (for ARM, `arm64` instead of `amd64`):

```bash
curl -LO https://go.dev/dl/go1.27.5.linux-amd64.tar.gz
sudo rm -rf /usr/local/go && sudo tar -C /usr/local -xzf go1.27.5.linux-amd64.tar.gz
echo 'export PATH=$PATH:/usr/local/go/bin' >> ~/.profile && . ~/.profile
```

Create an app. `lyn new` prints the steps that follow, and you can copy them:

```bash
go run github.com/lynjsx/lyn-go/cmd/lyn@latest new my-app
cd my-app
printf 'package app\n\nimport _ "modernc.org/sqlite"\n' > app/sqlite.go
go get modernc.org/sqlite
./dev migrate
./dev
```

Open <http://127.0.0.1:8080>, and make your account at <http://127.0.0.1:8080/register>. (The first two lines add a driver for
SQLite, which is your app's own choice, as lyn-go has no dependencies. An app made with `--minimal` has no sign-in and needs only
`./dev`.) `./dev` is the app's own `lyn` command: `./dev check`, `./dev build`, `./dev make:page About`. On Windows it is `.\dev`.

To have `lyn` in every folder, install it, and let the shell find Go's folder of programs:

```bash
go install github.com/lynjsx/lyn-go/cmd/lyn@latest
echo 'export PATH="$PATH:$(go env GOPATH)/bin"' >> ~/.profile && . ~/.profile   # macOS: ~/.zshrc
```

The example apps are in the repository. Check one and list its routes:

```bash
git clone https://github.com/lynjsx/lyn-go.git
cd lyn-go
go build -o ./bin/lyn ./cmd/lyn
./bin/lyn check examples/site
./bin/lyn list examples/site
```

Start one with live reload, Lyn Studio (`/_lyn/studio`) and the Admin Console (`/_lyn/admin`):

```bash
./bin/lyn serve examples/site --port=8080
```

| Example | What it is |
|---|---|
| `examples/site` | Tea Shop |
| `examples/bank` | Meridian Core Bank, a full-stack showcase: multi-role banking, workflows, queues, mesh, SSE, OTel |
| `examples/coop` | BayaniCoop Cooperative Portal: 14 pages, 37 RPCs, 7 endpoints |

Build a standalone production binary:

```bash
./bin/lyn build examples/site
```

## CLI Commands

| Command | Description |
|---|---|
| `lyn new <dir>` | Scaffold a new Lyn-Go application (`--minimal`, `--api`, `--saas`; `--ext=lgo` for `.lgo` files; refuses a folder with files in it, unless you add `--force`) |
| `lyn serve [target]` | Start live HMR dev server + Lyn Studio (`/_lyn/studio`) & Admin Console (`/_lyn/admin`) (`--host`, `--port`, `--no-hot`, `--reuse`, `--split`, `--replicas=N`, `--service=name`) |
| `lyn split:plan [target]` | Inspect discovered `//lyn:service` groups and print worker commands + `LYN_SPLIT_SERVICES` (`--replicas=N`, `--port=P`, `--json`) |
| `lyn lsp` | Start built-in **LSP 3.17** JSON-RPC 2.0 language server over stdio |
| `lyn check [target]` | Run cross-file compiler & route diagnostics, and let Go check the types (`--format=text\|github\|json`) |
| `lyn list [target]` | List pages, JSON endpoints, components, and server RPC functions (`--json`) |
| `lyn compile <file\|dir>` | Compile `.lyng` to Go & JS (`--out-go`, `--out-js`) |
| `lyn debug [target] [-- dlv args]` | Run the app in the Delve debugger, with breakpoints on `.lyng` lines (see [docs/dev.md](docs/dev.md#3-step-through-a-server-function-with-delve)) |
| `lyn build [target]` | Compile all `.lyng` files and produce a single native Go binary (`--out`), with `lyn.json`, `public/` and the `.sql` migrations in it; it runs in production unless `APP_ENV` says otherwise |
| `lyn queue:status` / `queue:failed` / `queue:retry` / `queue:work` | Inspect queue stats & dead-lettered jobs, retry failed jobs (`--all\|<id>`), or run background worker(s) (`--queue=a,b`, `--concurrency=N`, `--stop-when-empty`), in your app's own binary |
| `lyn schedule:list` / `schedule:run` / `schedule:work` | List registered cron tasks (`--json`), run due tasks once, or start the foreground scheduler loop, in your app's own binary |
| `lyn migrate` / `migrate:rollback` / `migrate:status` | Run, undo or list migrations with your app's connection (`--database=name`, `--step=N`, `--json`) |
| `lyn make:crud <Model>` | Write a page to search, create, edit and delete a table's rows, behind sign-in, and the table's migration (`--fields=title:string,done:boolean`, `--ability=x`, `--public`) |
| `lyn make:page <Name>` / `make:component <Folder/Name>` | Scaffold a page, or a static or `--island` `.lyng` component (`lyn make` is the old name) |
| `lyn make:model` / `make:migration` / `make:seeder` / `make:job` / `make:workflow` / `make:mail` | Generate typed models, SQL migrations, seeders, queue jobs, durable workflows, and mailers (`--force` to overwrite) |
| `lyn ui:list` / `ui:add` / `ui:export` / `ui:install` | Browse, install, and bundle shareable `.lyng` UI Kit components |
| `lyn clear [target]` | Remove the cache folder and the Go files Lyn generated. A `cache` folder that holds something of the app is refused |

## License

MIT
