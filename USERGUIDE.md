# Lyn-Go Developer User Guide

> **A spoon-feeding, tiny-example cookbook for building full-stack interactive web apps in plain Go.**
> Every section gives you the exact file path, the smallest working snippet, the exact command to run, and what happens when you click or curl it. No Node.js, no npm, no third-party Go dependencies.

> **New to Lyn or to web development?** Build the [step-by-step to-do tutorial](docs/tutorial.md) first (about an hour), then read this guide from the top, keep the **[glossary](docs/glossary.md)** open for unfamiliar words (island, RPC, overlay, SSE, ...), and use **[docs/README.md](docs/README.md)** for a first-week learning path and an "I want to ..." index. Each page in [`docs/`](docs/) goes deeper on one feature, with a quick start, real use cases and common mistakes.

---

## Table of Contents

1. [Zero to Running App in 60 Seconds](#1-zero-to-running-app-in-60-seconds)
2. [How `.lyng` Works (30-Second Mental Model)](#2-how-lyng-works-30-second-mental-model)
3. [Tiny UI Examples (One Concept at a Time)](#3-tiny-ui-examples-one-concept-at-a-time)
   - [3.1 Hello World (0 Bytes of JS)](#31-hello-world-0-bytes-of-js)
   - [3.2 Click Counter (`lyn.State`)](#32-click-counter-lynstate)
   - [3.3 Live Text Input (`onInput`)](#33-live-text-input-oninput)
   - [3.4 Computed / Derived Values](#34-computed--derived-values)
   - [3.5 Conditional Rendering (`? :` and `lyn.If`)](#35-conditional-rendering---and-lynif)
   - [3.6 Rendering & Filtering Lists (`lyn.Map`, `lyn.Filter`)](#36-rendering--filtering-lists-lynmap-lynfilter)
   - [3.7 Reusable Child Components](#37-reusable-child-components)
   - [3.8 Shared Layout & Custom 404 Page](#38-shared-layout--custom-404-page)
   - [3.9 Shared Cross-Component State (`lyn.Context`)](#39-shared-cross-component-state-lyncontext)
   - [3.10 Go Stdlib That Runs Right in the Browser](#310-go-stdlib-that-runs-right-in-the-browser)
   - [3.11 Reactive API Fetch & File Upload Progress (`lyn.Call`)](#311-reactive-api-fetch--file-upload-progress-lyncall)
   - [3.12 Realtime Auto-Updating Data (`lyn.Live` & `lyn.LiveChannel`)](#312-realtime-auto-updating-data-lynlive--lynlivechannel)
4. [Pages, Routes, Params, Navigation & Cookies](#4-pages-routes-params-navigation--cookies)
   - [4.1 File-Based Routing](#41-file-based-routing)
   - [4.2 Dynamic URL Parameters (`//lyn:route`)](#42-dynamic-url-parameters-lynroute)
   - [4.3 Query Strings, Reactive `PageTitle`, Redirects & Shallow Navigation](#43-query-strings-reactive-pagetitle-redirects--shallow-navigation)
   - [4.4 Reading & Writing Cookies](#44-reading--writing-cookies)
   - [4.5 Run the App in a Folder of a Site](#45-run-the-app-in-a-folder-of-a-site)
5. [Calling Go Server Functions from Buttons (Automatic RPC)](#5-calling-go-server-functions-from-buttons-automatic-rpc)
   - [5.1 Tiny Server RPC](#51-tiny-server-rpc)
   - [5.2 Returning Typed HTTP Errors (`lyn.NewRpcError`)](#52-returning-typed-http-errors-lynnewrpcerror)
6. [REST JSON, File Uploads & Custom Downloads](#6-rest-json-file-uploads--custom-downloads)
   - [6.1 `GET` JSON Endpoint](#61-get-json-endpoint)
   - [6.2 `POST` Endpoint with Parameters & Validation](#62-post-endpoint-with-parameters--validation)
   - [6.3 Custom Status, Headers, or CSV/File Downloads (`*lyn.Response`)](#63-custom-status-headers-or-csvfile-downloads-lynresponse)
   - [6.4 Multipart File Uploads (`*lyn.UploadedFile`)](#64-multipart-file-uploads-lynuploadedfile)
7. [Full-Stack Backend Batteries (Tiny Copy-Paste Recipes)](#7-full-stack-backend-batteries-tiny-copy-paste-recipes)
   - [7.1 Config & `.env` (`src/config`)](#71-config--env-srcconfig)
   - [7.2 Validation & HTTP 422 (`src/validate`)](#72-validation--http-422-srcvalidate)
   - [7.3 Auth, Passwords, Sessions, Bearer Tokens, Gates & OAuth 2.0 PKCE (`src/auth`)](#73-auth-passwords-sessions-bearer-tokens-gates--oauth-20-pkce-srcauth)
   - [7.4 Route Directives (`//lyn:auth`, `//lyn:permission`, `//lyn:admin`, `//lyn:ratelimit`, `//lyn:middleware`)](#74-route-directives-lynauth-lynpermission-lynadmin-lynratelimit-lynmiddleware)
   - [7.5 Database, Query Builder, `Repo[T]` & Migrations (`src/db`)](#75-database-query-builder-repot--migrations-srcdb)
   - [7.6 Caching & Tags (`src/cache`)](#76-caching--tags-srccache)
   - [7.7 File Storage & Signed Temporary URLs (`src/storage`)](#77-file-storage--signed-temporary-urls-srcstorage)
   - [7.8 Background Jobs & Worker Pool (`src/queue`)](#78-background-jobs--worker-pool-srcqueue)
   - [7.9 Cron Task Scheduler (`src/schedule`)](#79-cron-task-scheduler-srcschedule)
   - [7.10 Durable Multi-Step Workflows (`src/workflow`)](#710-durable-multi-step-workflows-srcworkflow)
   - [7.11 HTML Emails & Resend/Postmark/Mailgun (`src/mail`)](#711-html-emails--resendpostmarkmailgun-srcmail)
   - [7.12 Multi-Channel Notifications (`src/notify`)](#712-multi-channel-notifications-srcnotify)
   - [7.13 In-Process Domain Events (`src/events`)](#713-in-process-domain-events-srcevents)
   - [7.14 Real-Time SSE & WebSockets (`src/broadcast`)](#714-real-time-sse--websockets-srcbroadcast)
   - [7.15 OpenTelemetry Tracing (`src/trace`)](#715-opentelemetry-tracing-srctrace)
   - [7.16 Microservice RPC Mesh, `//lyn:service` & `lyn split:plan` (`src/service`)](#716-microservice-rpc-mesh-lynservice--lyn-splitplan-srcservice)
   - [7.17 Z-Index Manager & UI Kit Components (`src/ui`)](#717-z-index-manager--ui-kit-components-srcui)
   - [7.18 Application Admin Console (`/_lyn/admin`) & Granular RBAC](#718-application-admin-console-_lynadmin--granular-rbac)
8. [Testing Your App & Pure-Go `BrowserSession` (`src/lyntest`)](#8-testing-your-app--pure-go-browsersession-srclyntest)
9. [Lyn Studio, `lyn lsp`, VS Code Extension & CLI Cheat Sheet](#9-lyn-studio-lyn-lsp-vs-code-extension--cli-cheat-sheet)
10. [Common Mistakes & Quick Fixes](#10-common-mistakes--quick-fixes)

---

## 1. Zero to Running App in 60 Seconds

### Step 1: Install Go and the `lyn` command (once)

**What the machine needs:** Go 1.24 or newer and git. macOS: `brew install go`. Ubuntu and Debian have an old Go: take the
one from [go.dev/dl](https://go.dev/dl/) (for ARM, `arm64` instead of `amd64`):

```bash
curl -LO https://go.dev/dl/go1.27.5.linux-amd64.tar.gz
sudo rm -rf /usr/local/go && sudo tar -C /usr/local -xzf go1.27.5.linux-amd64.tar.gz
echo 'export PATH=$PATH:/usr/local/go/bin' >> ~/.profile && . ~/.profile
```

Then `lyn`, with a line that lets the shell find Go's folder of programs:

```bash
go install github.com/lynjsx/lyn-go/cmd/lyn@latest
echo 'export PATH="$PATH:$(go env GOPATH)/bin"' >> ~/.profile && . ~/.profile   # macOS: ~/.zshrc
```

### Step 2: Scaffold a brand-new app

```bash
lyn new hello-lyn
cd hello-lyn
```

What gets created:

```text
hello-lyn/
├── dev                   # starts the app: ./dev (dev.cmd is the same for Windows)
├── go.mod
├── lyn.json              # the project's settings: folders, navigation, database, port
├── .env                  # APP_NAME, APP_ENV, a random APP_KEY (never committed)
├── .gitignore
├── main.go               # starts the HTTP server: app.Boot(), Studio in development
├── app/
│   ├── boot.go           # the bootstrap: .env, lyn.json, the database, auth
│   └── users/users.go    # the accounts, in the users table
├── public/               # static files (CSS, images)
├── database/
│   └── migrations/       # SQL migrations (lyn migrate)
└── ui/
    ├── pages/
    │   ├── index.lyng     # homepage at "/"
    │   ├── account.lyng   # /login and /register, with the functions behind them
    │   ├── dashboard.lyng # /dashboard, for people who are signed in
    │   ├── layout.lyng    # shared HTML wrapper
    │   └── not_found.lyng # the 404 page
    └── components/
        └── counter.lyng   # a component the pages use
```

Every Lyn port uses this layout and these `lyn.json` keys: see [docs/project-structure.md](docs/project-structure.md).

### Step 3: Run the live-reloading dev server

`lyn new` printed these steps. The first two add a driver for SQLite, which is your app's own choice, as lyn-go has no dependencies:

```bash
printf 'package app\n\nimport _ "modernc.org/sqlite"\n' > app/sqlite.go
go get modernc.org/sqlite
./dev migrate
./dev
```

`./dev` runs `lyn serve` with the Lyn version your app uses (on Windows: `.\dev`). If port 8080 is taken, run `./dev --port=8090`. Other `lyn` commands work too, such as `./dev check`.

Open **http://127.0.0.1:8080** in your browser, and make your account at **http://127.0.0.1:8080/register**.
Open **http://127.0.0.1:8080/_lyn/studio** for the built-in developer console (routes, RPC playground, profiler, DB browser, live events, schedules, sent mail, workflows, traces).
Open **http://127.0.0.1:8080/_lyn/admin** for the built-in Application Admin Console (typed endpoint/RPC panels, CSV import/export, built-in 9-guide Docs dock, and Granular RBAC Access Control).

### Step 4: Check, compile, and build a single binary

1. Catch JSX, state, route and type errors:

   ```bash
   ./dev check
   ```

2. Generate Go code into `.lyn-cache/gen/` and `.lyn-cache/overlay.json` (this keeps `ui/` clean):

   ```bash
   ./dev compile .
   ```

3. Build a single native standalone executable and run it:

   ```bash
   ./dev build --out=./dist/app
   ./dist/app
   ```

   The file has `lyn.json`, `public/` and the `.sql` migrations in it: copy it to a server, run `./app migrate` and `./app` there.
   It runs in production, unless `APP_ENV` says otherwise; give it an `APP_KEY` of its own, in the environment or in a `.env` beside it.

---

## 2. How `.lyng` Works (30-Second Mental Model)

Inside any `.lyng` file, there are only **two kinds of functions**:

1. **Returns `lyn.Node`** → **UI Component** (renders HTML on the server; reactive parts compile to tiny JS).
2. **Returns anything else** → **Plain Go / Server Function** (if a button's `onClick` calls it, Lyn automatically exposes it as a typed JSON RPC at `POST /_lyn/rpc`).

```go
// Plain Go server function (runs ONLY on the Go server)
func Greet(name string) string {
    return "Hello from Go, " + name + "!"
}

// UI Component (renders HTML on server + hydrates reactive clicks in browser)
func Index() lyn.Node {
    msg := lyn.State("")
    return <button onClick={() => msg = Greet("World")}>{msg == "" ? "Click me" : msg}</button>
}
```

**Leaving out `lyn.`:** a file may import lyn with a dot, as Go allows, and then write lyn's names bare:

```go
package pages

import . "github.com/lynjsx/lyn-go/lyn"

func Index() Node {
    count := State(0)
    req := PageRequest()
    return <button onClick={() => count++}>{count} clicks from {req.RemoteAddr}</button>
}
```

It works per file and means exactly what `lyn.State`, `lyn.Node` and `lyn.PageRequest` mean. Your own names come first: a variable or parameter of the file, and a function, type, variable or constant of the package (in any `.lyng` or `.go` file of it) keep their meaning even when lyn has the same name. For example, if your package has an `AdminStats` type, a bare `AdminStats` is yours; to use lyn's in that file, import lyn by name too and write `lyn.AdminStats`.

**Important:** Generated `*_lyn.go` files NEVER pollute your `ui/` directory. They live strictly in `.lyn-cache/gen/` and are transparently mapped using Go's `-overlay=.lyn-cache/overlay.json` flag.

---

## 3. Tiny UI Examples (One Concept at a Time)

### 3.1 Hello World (0 Bytes of JS)

A component with no `lyn.State` and no `onClick` ships **zero JavaScript** to the browser.

**File:** `ui/pages/Index.lyng`
```go
package pages

import "github.com/lynjsx/lyn-go/lyn"

func Index() lyn.Node {
	lyn.PageTitle("Hello Lyn")
	return (
		<main>
			<h1>Hello, Lyn-Go!</h1>
			<p>Pure server-rendered HTML with 0 bytes of JavaScript.</p>
		</main>
	)
}
```

**What happens:** Visit `http://127.0.0.1:8080/` → instant HTML, zero `<script>` tags.

---

### 3.2 Click Counter (`lyn.State`)

`lyn.State(initialValue)` declares reactive state. Read it like a normal Go variable; assign to it inside event handlers (`onClick`, `onInput`, etc.).

**File:** `ui/pages/Counter.lyng` (auto-routed to `/counter`)
```go
package pages

import "github.com/lynjsx/lyn-go/lyn"

func Counter() lyn.Node {
	count := lyn.State(0)

	return (
		<main>
			<h1>Count: {count}</h1>
			<button onClick={() => count--}>-</button>
			<button onClick={() => count++}>+</button>
			<button onClick={() => count = 0}>Reset</button>
		</main>
	)
}
```

**What happens:** Visit `/counter`. Clicking `+`, `-`, and `Reset` updates the DOM immediately in the browser without hitting the server.

---

### 3.3 Live Text Input (`onInput`)

Use `onInput={(e) => name = e.target.value}` for keystroke-by-keystroke updates (and `onChange` for `<select>` / checkboxes).

**File:** `ui/pages/Greeter.lyng` (auto-routed to `/greeter`)
```go
package pages

import "github.com/lynjsx/lyn-go/lyn"

func Greeter() lyn.Node {
	name := lyn.State("")

	return (
		<main>
			<input
				type="text"
				placeholder="Type your name..."
				value={name}
				onInput={(e) => name = e.target.value}
			/>
			<p>Hello, {name == "" ? "stranger" : name}!</p>
		</main>
	)
}
```

---

### 3.4 Computed / Derived Values

Plain Go variables computed from state update automatically in the browser whenever state changes.

**File:** `ui/pages/PriceCalc.lyng` (auto-routed to `/price-calc`)
```go
package pages

import (
	"fmt"
	"github.com/lynjsx/lyn-go/lyn"
)

func PriceCalc() lyn.Node {
	qty := lyn.State(1)
	unitPrice := 19.50
	subtotal := float64(qty) * unitPrice
	tax := subtotal * 0.10
	total := subtotal + tax

	return (
		<main>
			<p>Qty: {qty} <button onClick={() => qty++}>+1</button></p>
			<p>Subtotal: {fmt.Sprintf("$%.2f", subtotal)}</p>
			<p>Total (+10% tax): <strong>{fmt.Sprintf("$%.2f", total)}</strong></p>
		</main>
	)
}
```

A variable that the body assigns with `if` works the same way, and you may declare it with `lyn.State`:

```go
count := lyn.State(0)
level := lyn.State("low")
if count > 2 {
	level = "high" // recomputed in the browser whenever count changes
}
```

Assign a `lyn.State` variable either in the body or in event handlers, not in both: `lyn check` reports that.

---

### 3.5 Conditional Rendering (`? :` and `lyn.If`)

Use Go-friendly ternary `{cond ? <A /> : <B />}` (or `nil` to render nothing), or `lyn.If(cond, a, b)`.

An `if` in the body works too, with its own `return` (`if open { return <A /> }`), and so do values assigned in its branches: the browser follows them when state changes. See [Conditions: `if`](docs/components.md#conditions-if).

```go
func SecretBox() lyn.Node {
	open := lyn.State(false)

	return (
		<div>
			<button onClick={() => open = !open}>
				{open ? "Hide Secret" : "Show Secret"}
			</button>
			{open ? <p class="box">The secret code is 42.</p> : nil}
		</div>
	)
}
```

---

### 3.6 Rendering & Filtering Lists (`lyn.Map`, `lyn.Filter`)

Use `lyn.Map(slice, func(item T) lyn.Node { ... })` with a `key={...}` attribute.

**File:** `ui/pages/Todos.lyng` (auto-routed to `/todos`)
```go
package pages

import (
	"strings"
	"github.com/lynjsx/lyn-go/lyn"
)

func Todos() lyn.Node {
	items := lyn.State([]string{"Buy milk", "Ship Go app", "Write tests"})
	draft := lyn.State("")
	query := lyn.State("")

	visible := lyn.Filter(items, func(t string) bool {
		return strings.Contains(strings.ToLower(t), strings.ToLower(query))
	})

	return (
		<main>
			<input placeholder="Filter..." value={query} onInput={(e) => query = e.target.value} />
			<div>
				<input placeholder="New todo..." value={draft} onInput={(e) => draft = e.target.value} />
				<button onClick={() => {
					if strings.TrimSpace(draft) != "" {
						items = append(items, strings.TrimSpace(draft))
						draft = ""
					}
				}}>Add</button>
			</div>
			<ul>
				{lyn.MapIndexed(visible, func(i int, text string) lyn.Node {
					return <li key={i}>{text}</li>
				})}
			</ul>
		</main>
	)
}
```

---

### 3.7 Reusable Child Components

Put reusable components in `ui/components/` and call them using JSX tags `<Badge ... />`.

**File 1:** `ui/components/Badge.lyng`
```go
package components

import "github.com/lynjsx/lyn-go/lyn"

func Badge(label string, color string) lyn.Node {
	return <span style={"padding:2px 8px;border-radius:99px;color:#fff;background:" + color}>{label}</span>
}
```

**File 2:** `ui/pages/Status.lyng`
```go
package pages

import (
	"github.com/lynjsx/lyn-go/lyn"
)

func Status() lyn.Node {
	return (
		<main>
			<h1>System Status</h1>
			<Badge label="Online" color="#059669" />
		</main>
	)
}
```

---

### 3.8 Shared Layout & Custom 404 Page

Any `Layout(children lyn.Node)` inside `ui/pages/` automatically wraps all pages in that folder and subfolders. In SPA mode, navigating between pages swaps only `{children}` while keeping the layout alive.

**File 1:** `ui/pages/Layout.lyng`
```go
package pages

import "github.com/lynjsx/lyn-go/lyn"

func Layout(children lyn.Node) lyn.Node {
	lyn.PageHead(`<link rel="stylesheet" href="/app.css" />`)
	return (
		<div>
			<nav>
				<a href="/">Home</a> | <a href="/counter">Counter</a> | <a href="/todos">Todos</a>
			</nav>
			<section>{children}</section>
		</div>
	)
}
```

**File 2:** `ui/pages/NotFound.lyng`
```go
package pages

import "github.com/lynjsx/lyn-go/lyn"

func NotFound() lyn.Node {
	lyn.PageTitle("404 Not Found")
	lyn.PageStatus(404)
	return <main><h1>Page Not Found</h1><a href="/">Go Home</a></main>
}
```

---

### 3.9 Shared Cross-Component State (`lyn.Context`)

Use `lyn.Context("key", initialValue)` to share reactive state across separate components (for example, a Cart button on a product page and a Cart badge in the header layout).

```go
// In ui/components/HeaderCart.lyng
func HeaderCart() lyn.Node {
	cartCount := lyn.Context("cart_count", 0)
	return <span>Cart ({cartCount})</span>
}

// In ui/components/BuyButton.lyng
func BuyButton() lyn.Node {
	cartCount := lyn.Context("cart_count", 0)
	return <button onClick={() => cartCount++}>Add to Cart</button>
}
```

**What happens:** Clicking `BuyButton` updates `HeaderCart` live — and because SPA navigation (the default; `"navigation": "spa"`) preserves layout islands, the count stays intact as you click links!

---

### 3.10 Go Stdlib That Runs Right in the Browser

These standard Go functions compile straight into tiny tree-shaken JS (`__pe.go.*`):

- **Builtins:** `len`, `append`, `min`, `max`, `delete`, `int(...)`, `float64(...)`, `string(...)`
- **Strings / Formatting:** `fmt.Sprintf`, `fmt.Sprint`, `strings.*`, `strconv.*`, `url.QueryEscape`, `utf8.RuneCountInString`
- **Math & Collections:** `math.*`, `slices.*`, `maps.*`
- **Lyn Helpers:** `lyn.Filter`, `lyn.MapSlice`, `lyn.FindOr`, `lyn.Any`, `lyn.Count`, `lyn.Sum`, `lyn.SumBy`, `lyn.FormatNumber`, `lyn.Float`, `lyn.Int`, `lyn.Str`, `lyn.Substr`

```go
total := lyn.SumBy(items, func(x LineItem) float64 { return x.Price })
label := fmt.Sprintf("Total: $%s", lyn.FormatNumber(total, 2))
```

---

### 3.11 Reactive API Fetch & File Upload Progress (`lyn.Call`)

`lyn.Call` wraps browser `fetch` / XHR calls with reactive `data`, `status`, `errMsg`, `loading`, a `run` trigger, and an optional 6th `progress` (`0`–`100`) slot — with latest-wins race protection and `AbortController` cleanup built in:

```go
package pages

import "github.com/lynjsx/lyn-go/lyn"

func FilesPage() lyn.Node {
	// 1. Auto-fetch JSON on mount (use _ to skip slots you don't need)
	stats, _, fetchErr, fetching, refresh := lyn.Call[map[string]any]("/api/v1/ping")

	// 2. Lazy multipart file upload with live 0-100% XHR progress
	uploaded, upStatus, upErr, uploading, upload, progress := lyn.Call[map[string]any](
		"/api/v1/upload",
		lyn.CallMethod("POST"),
		lyn.CallLazy(true),
	)

	return (
		<main>
			<p>{fetching ? "Loading..." : stats["service"]} {fetchErr}</p>
			<button onClick={refresh}>Refresh</button>

			<hr />
			<input type="file" onChange={(e) => upload(e.target.files[0])} />
			{uploading ? <p>Uploading: {progress}%</p> : nil}
			{upErr != "" ? <p class="error">{upErr}</p> : nil}
			{upStatus == "success" ? <p>Saved {uploaded["name"]}!</p> : nil}
		</main>
	)
}
```

**What happens:** Passing a `File`/`Blob` into `upload(...)` wraps it in `FormData` under `"file"` and streams XHR upload progress into `progress` (`0` → `100`).

---

### 3.12 Realtime Auto-Updating Data (`lyn.Live` & `lyn.LiveChannel`)

Turn any SSR query or channel into live-updating state with **one line** — `live.js` ships only on pages that use it.

**1. Wire `src/live` once in `main.go`:**
```go
import (
	"context"
	"net/http"
	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
	"github.com/lynjsx/lyn-go/src/live"
)

app.Live = live.Default // importing src/live also installs lyn.LiveTracker (per-request read tracking)

// Deny-by-default: authorize channels (table patterns auto-watch DB writes!)
live.Channel("orders", func(r *http.Request, _ map[string]string) bool {
	return auth.Default.User(r) != nil
})
live.Channel("job:{id}", func(r *http.Request, _ map[string]string) bool {
	return auth.Default.User(r) != nil
})
```

**2. Subscribe in `.lyng`:**
```go
func LiveOrders(jobID string) lyn.Node {
	// 1-arg: auto-tracks watched DB table reads and re-runs ListOrders on writes
	orders := lyn.Live(ListOrders(lyn.PageContext()))

	// 2-arg: subscribes directly to an explicit channel fed by live.Publish(...)
	jobStatus := lyn.LiveChannel("job:"+jobID, map[string]any{"percent": 0, "message": "Queued"})

	return (
		<main>
			<p>Job: {jobStatus["message"]} ({jobStatus["percent"]}%)</p>
			<p>Live orders: {len(orders)}</p>
		</main>
	)
}
```

*(See [`docs/live.md`](docs/live.md) for SQL Database, RESP2 Redis, Mercure Hub, and Push Hub transports.)*

---

## 4. Pages, Routes, Params, Navigation & Cookies

### 4.1 File-Based Routing

| File & Function | URL |
|---|---|
| `ui/pages/Index.lyng` → `func Index()` | `/` |
| `ui/pages/About.lyng` → `func About()` | `/about` |
| `ui/pages/PriceCalc.lyng` → `func PriceCalc()` | `/price-calc` |
| `ui/pages/admin/Users.lyng` → `func Users()` | `/admin/users` |

Run `lyn list` anytime to see every discovered route, endpoint, component, and RPC.

---

### 4.2 Dynamic URL Parameters (`//lyn:route`)

Use a Go doc comment `//lyn:route /path/{param}`. Parameter types (`string`, `int`, `int64`, `float64`, `bool`) are parsed automatically! Every page parameter comes from the URL path, so other types (slices, structs) are a compile error: parse them inside the page, or read query values with `lyn.Query` / `lyn.QueryInt`.

**File:** `ui/pages/Product.lyng`
```go
package pages

import "github.com/lynjsx/lyn-go/lyn"

//lyn:route /products/{id}
func Product(id int) lyn.Node {
	lyn.PageTitle("Product #" + lyn.Str(id))
	return (
		<main>
			<h1>Viewing Product #{id}</h1>
			<a href="/products/42">Jump to #42</a>
		</main>
	)
}
```

---

### 4.3 Query Strings, Reactive `PageTitle`, Redirects & Shallow Navigation

`lyn.PageTitle(...)` and `lyn.PageHead(...)` run on the server **and** update the browser's `<title>` / `<head>` reactively whenever referenced state changes. Use `lyn.WithShallow()` + `lyn.WithTitle(...)` to update the URL bar without refetching HTML:

```go
package pages

import "github.com/lynjsx/lyn-go/lyn"

func Search() lyn.Node {
	// Read ?q=tea&page=2&debug=true on the server
	q := lyn.Query("q", "")
	page := lyn.QueryInt("page", 1)
	debug := lyn.QueryBool("debug", false)
	tab := lyn.State(lyn.Query("tab", "all"))

	if page < 1 {
		lyn.PageRedirect("/search?page=1") // HTTP 302 redirect during SSR
		return nil
	}

	// Reactive title: updates both SSR <title> and browser document.title as `tab` changes!
	lyn.PageTitle("Search (" + tab + "): " + q)

	return (
		<main>
			<p>Path: {lyn.PagePath()} · Query: {q} (page {page}, debug={debug ? "on" : "off"})</p>
			<button onClick={() => {
				tab = "tea"
				lyn.Navigate("?tab=tea", lyn.WithShallow(), lyn.WithTitle("Search (tea)"))
			}}>Filter Tea (Shallow URL)</button>
			<button onClick={() => lyn.Navigate("/search?q=coffee&page=1")}>
				Navigate to Coffee (SPA)
			</button>
		</main>
	)
}
```

`lyn.Query`, `lyn.QueryInt`, `lyn.QueryBool`, `lyn.PageCookie`, `lyn.PagePath`, `lyn.PageRequest` (the `*http.Request` itself) and `lyn.PageContext` read the request of the page being rendered, so they work in a component's body only. Anywhere else (a `//lyn:route` endpoint, a server function, a helper) they are a compile error, since they could only return their default. In a GET endpoint, declare the query value as a parameter, or read all of them from the request:

```go
package api

import (
	"context"

	"github.com/lynjsx/lyn-go/lyn"
)

//lyn:route GET /api/search
func Search(ctx context.Context, q string, page int) map[string]any { // ?q=tea&page=2
	tags := lyn.Request(ctx).URL.Query()["tag"] // ?tag=a&tag=b gives [a b]
	return map[string]any{"q": q, "page": page, "tags": tags}
}
```

---

### 4.4 Reading & Writing Cookies

Inside any RPC or endpoint (or page via `lyn.PageCookie(name)`, or `lyn.PageRequest()` for the whole request):

```go
package lib

import (
	"context"
	"net/http"
	"github.com/lynjsx/lyn-go/lyn"
)

func SetTheme(ctx context.Context, theme string) string {
	lyn.SetCookie(ctx, &http.Cookie{
		Name:     "theme",
		Value:    theme,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
	return theme
}

func GetTheme(ctx context.Context) string {
	if v := lyn.Cookie(ctx, "theme"); v != "" {
		return v
	}
	return "light"
}
```

### 4.5 Run the App in a Folder of a Site

```json
{ "basePath": "/shop" }
```

In `lyn.json`, or `app.Mount("/shop")` in `main.go`. Write links as `href={lyn.URL("/cart")}`; chi, Gin and Echo examples are in [docs/host-app.md](docs/host-app.md).

---

## 5. Calling Go Server Functions from Buttons (Automatic RPC)

### 5.1 Tiny Server RPC

Write a plain Go function in the same `.lyng` file (or any imported `.lyng` package) and call it from `onClick`. Lyn generates the `POST /_lyn/rpc` endpoint and browser `fetch` call automatically.

**File:** `ui/pages/Notes.lyng`
```go
package pages

import (
	"strings"
	"sync"
	"github.com/lynjsx/lyn-go/lyn"
)

var (
	noteMu sync.Mutex
	notes  = []string{"First server note"}
)

// Plain Go function -> automatically exposed at POST /_lyn/rpc
func AddNote(text string) []string {
	noteMu.Lock()
	defer noteMu.Unlock()
	if s := strings.TrimSpace(text); s != "" {
		notes = append(notes, s)
	}
	return append([]string(nil), notes...)
}

func Notes() lyn.Node {
	list := lyn.State(notes)
	draft := lyn.State("")

	return (
		<main>
			<input value={draft} onInput={(e) => draft = e.target.value} placeholder="Write a note..." />
			<button onClick={() => {
				list = AddNote(draft)
				draft = ""
			}}>Save to Server</button>
			<ul>
				{lyn.MapIndexed(list, func(i int, n string) lyn.Node {
					return <li key={i}>{n}</li>
				})}
			</ul>
		</main>
	)
}
```

---

### 5.2 Returning Typed HTTP Errors (`lyn.NewRpcError`)

Add `ctx context.Context` as the first parameter (auto-injected by Lyn — don't pass it from the browser!) and return `(T, error)`:

```go
func Withdraw(ctx context.Context, amount float64) (float64, error) {
	if amount <= 0 {
		return 0, lyn.NewRpcError("Amount must be positive", http.StatusUnprocessableEntity)
	}
	return 1000 - amount, nil
}
```

> **Note:** Never pass `chan`, `func`, `*http.Request`, `io.Reader`, or `*sql.DB` as RPC parameters. Only `context.Context` is auto-injected; all other arguments/returns must be JSON-serializable.

---

## 6. REST JSON, File Uploads & Custom Downloads

Put `//lyn:route <METHOD> /path` above any plain Go function inside `ui/api/*.lyng`.

### 6.1 `GET` JSON Endpoint

**File:** `ui/api/endpoints.lyng`
```go
package api

import "context"

//lyn:route GET /api/v1/ping
func Ping(ctx context.Context) map[string]any {
	return map[string]any{"ok": true, "service": "hello-lyn"}
}
```

Test it:
```bash
curl http://127.0.0.1:8080/api/v1/ping
```

```text
{"ok":true,"service":"hello-lyn"}
```

---

### 6.2 `POST` Endpoint with Parameters & Validation

```go
//lyn:route POST /api/v1/orders
func CreateOrder(ctx context.Context, email string, qty int) (map[string]any, error) {
	if err := validate.Struct(struct {
		Email string `json:"email" validate:"required|email"`
		Qty   int    `json:"qty"   validate:"required|int|min:1|max:50"`
	}{Email: email, Qty: qty}); err != nil {
		return nil, err // automatically becomes HTTP 422 JSON with field errors!
	}
	return map[string]any{"created": true, "email": email, "qty": qty}, nil
}
```

Test it:
```bash
curl -X POST http://127.0.0.1:8080/api/v1/orders \
  -H "Content-Type: application/json" \
  -d '{"email":"ada@example.com","qty":3}'
```

---

### 6.3 Custom Status, Headers, or CSV/File Downloads (`*lyn.Response`)

Return `*lyn.Response` when you want CSV, plain text, binary bytes, or custom HTTP headers:

```go
//lyn:route GET /export/users.csv
func ExportUsersCSV(ctx context.Context) *lyn.Response {
	csv := "id,name\n1,Alice\n2,Bob\n"
	return &lyn.Response{
		Status: http.StatusOK,
		Headers: http.Header{
			"Content-Type":        {"text/csv; charset=utf-8"},
			"Content-Disposition": {`attachment; filename="users.csv"`},
		},
		Body: []byte(csv),
	}
}
```

---

### 6.4 Multipart File Uploads (`*lyn.UploadedFile`)

Accept `*lyn.UploadedFile` directly on any `//lyn:route POST` endpoint (bound automatically from the matching `multipart/form-data` field name):

```go
//lyn:route POST /api/v1/upload
func UploadDocument(ctx context.Context, file *lyn.UploadedFile) (map[string]any, error) {
	if err := file.Validate(lyn.UploadRules{
		MaxBytes:          5 << 20, // 5 MiB
		AllowedMIMEs:      []string{"image/*", "application/pdf"},
		AllowedExtensions: []string{"png", "jpg", "pdf"},
	}); err != nil {
		return nil, err // automatically returns HTTP 422 JSON with field errors
	}
	data, err := file.Bytes() // works whether the file is in memory or spooled to disk
	if err != nil {
		return nil, err
	}
	key := "uploads/" + file.Hash()[:16] + "." + file.Extension()
	if err := storage.Default().Put(ctx, key, data); err != nil {
		return nil, err
	}
	return map[string]any{"name": file.Name, "size": file.Size, "key": key}, nil
}
```

Test it:
```bash
curl -X POST http://127.0.0.1:8080/api/v1/upload -F "file=@./photo.png"
```

**Large files stay on disk.** A file up to `app.UploadMemoryLimit` (default `lyn.DefaultUploadMemoryLimit`, 8 MiB) is read into `file.Data`. A larger file is never loaded into RAM: `file.Data` is `nil`, `file.Size` holds its length, and the content sits in a temporary file that Lyn deletes when the request ends (also on errors and panics). Read content the same way for both kinds:

```go
r, err := file.Open()                       // multipart.File (Read/ReadAt/Seek), Close it when done
b, err := file.Bytes()                      // whole content ([]byte); loads a spooled file into memory
err = file.SaveTo("/var/app/videos/a.mp4")  // streams to disk, creates parent directories
sum := file.Hash()                          // streamed SHA-256
```

To put a large upload on a storage disk without loading it, stream it (`LocalDisk` writes a temp file and renames it into place; `S3Disk` hashes then streams, so the request stays signed):

```go
f, err := file.Open()
if err != nil {
	return err
}
defer f.Close()
err = storage.PutStream(ctx, storage.Default(), "videos/"+file.Hash()+file.Extension(), f, file.Size)
```

`Validate`, `MIME`, `Size` and `Hash` never load a spooled file (the MIME type is sniffed from its first 512 bytes). Copy or `SaveTo` the content before the handler returns: the temporary file is gone afterwards. Set `app.UploadMemoryLimit = -1` to keep every file on disk, or raise it to keep more in memory. The whole request body stays capped by `app.MaxUploadBytes` (default 32 MiB, `413` above it).

---

## 7. Full-Stack Backend Batteries (Tiny Copy-Paste Recipes)

Every package lives under `github.com/lynjsx/lyn-go/src/<pkg>` with **zero external Go dependencies**.

### 7.1 Config & `.env` (`src/config`)

**File:** `.env`
```env
APP_NAME="Acme Bank"
PORT=8080
APP_DEBUG=true
```

**File:** `main.go`
```go
import "github.com/lynjsx/lyn-go/src/config"

_ = config.LoadEnv(".env")
name  := config.Env("APP_NAME", "Lyn App")
port  := config.EnvInt("PORT", 8080)
debug := config.EnvBool("APP_DEBUG", false)

// Dot-notation runtime settings
config.Set("billing.currency", "USD")
cur := config.String("billing.currency", "USD")
```

---

### 7.2 Validation & HTTP 422 (`src/validate`)

**Struct tags:**
```go
import "github.com/lynjsx/lyn-go/src/validate"

type Signup struct {
	Email    string `json:"email"    validate:"required|email|max:120"`
	Age      int    `json:"age"      validate:"required|int|min:18|max:120"`
	Role     string `json:"role"     validate:"required|in:member,clerk,manager"`
}

if err := validate.Struct(Signup{Email: "bad", Age: 12, Role: "boss"}); err != nil {
	return err // Lyn RPC & endpoints auto-unwrap this into HTTP 422 JSON!
}
```

**Map validation:**
```go
clean, err := validate.Validate(
	map[string]any{"code": "AB12"},
	map[string]string{"code": "required|alpha_num|min:4|max:8"},
)
```

Supported rules: `required`, `nullable`, `sometimes`, `string`, `int`/`integer`, `numeric`, `bool`/`boolean`, `email`, `url`, `date`, `alpha_num`, `uuid`, `min:n`, `max:n`, `array`, `in:a,b,c`, `regex:pat`, `confirmed`.

Validation fails closed:
- An unknown rule (including a typo like `requried`) or a bad parameter (`min:abc`) makes `Validate`/`Struct` return a `*validate.RuleError` instead of validating; RPCs and endpoints report it as HTTP 500, so the mistake shows up at once.
- With `numeric` or `int`, `min`/`max` compare the number (`"99999"` fails `numeric|max:100`); otherwise they measure length. Every Go int, uint and float kind is supported.
- `Struct` recurses into nested structs, embedded structs and slices of structs; errors are keyed `address.city` and `items.0.qty`.
- Wildcards (`items.*.qty`) apply to slices and maps, `required` on the parent is honoured, and the validated output keeps slices as slices.
- Whitespace-only strings and empty slices are still checked by the other rules on the field.

---

### 7.3 Auth, Passwords, Sessions, Bearer Tokens, Gates & OAuth 2.0 PKCE (`src/auth`)

**1. Hash & verify passwords (PBKDF2-SHA256):**
```go
import "github.com/lynjsx/lyn-go/src/auth"

hash, _ := auth.HashPassword("s3cr3t!")
ok := auth.VerifyPassword("s3cr3t!", hash) // true
```

**2. Wire `auth.Default` in `main.go`:**
```go
auth.Default.Provider = myUserProvider // implements FindByEmail, FindByID, ListUsers
auth.Default.TokenSecret = []byte(config.Env("APP_KEY", "dev-secret"))
auth.Default.DefineGate("manager", func(u *auth.User) bool {
	return u != nil && u.Role == "manager"
})

app := lyn.FromConfig("lyn.json")
app.Enforcer = auth.Default // enables //lyn:auth, //lyn:ratelimit, //lyn:middleware!
app.Use(
	auth.SecurityHeaders(),
	auth.CORS(auth.CORSOptions{AllowOrigins: []string{"*"}}),
)
```

**3. Login, Logout, Current User & Bearer Tokens inside an RPC:**
```go
func SignIn(ctx context.Context, email string, password string) (*auth.User, error) {
	return auth.Default.Attempt(lyn.ResponseWriter(ctx), lyn.Request(ctx), email, password)
}

func SignOut(ctx context.Context) bool {
	auth.Default.Logout(lyn.ResponseWriter(ctx), lyn.Request(ctx))
	return true
}

func WhoAmI(ctx context.Context) *auth.User {
	return auth.Default.User(lyn.Request(ctx)) // Bearer token -> session (dev impersonation is per session)
}

func MintToken(ctx context.Context) (string, error) {
	u := auth.Default.User(lyn.Request(ctx))
	return auth.Default.IssueToken(u, 24*time.Hour)
}
```

**4. Social Login with OAuth 2.0 PKCE (S256) (`github`, `google`, `discord`, `microsoft`):**
```go
// Configure once in main.go
_ = auth.ConfigureOAuth(auth.OAuthConfig{
	Provider:     "github",
	ClientID:     config.Env("GITHUB_CLIENT_ID"),
	ClientSecret: config.Env("GITHUB_CLIENT_SECRET"),
	RedirectURI:  "http://127.0.0.1:8080/auth/github/callback",
	PKCE:         true,
})

// Redirect handler: GET /auth/github
func StartGitHubLogin(w http.ResponseWriter, r *http.Request) {
	_ = auth.OAuthRedirect(w, r, "github", nil, nil)
}

// Callback handler: GET /auth/github/callback
func FinishGitHubLogin(w http.ResponseWriter, r *http.Request) {
	profile, err := auth.HandleOAuthCallback(r.Context(), w, r, "github")
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}
	// Key() is provider-prefixed ("github:123"), so it can never collide with a local user ID.
	// Only link to an existing account by email when the provider verified it (profile.EmailVerified):
	// GitHub returns a primary+verified address or none, Google honours email_verified, and
	// Microsoft addresses are never treated as verified (use profile.OID / profile.TenantID).
	auth.Default.Login(w, r, &auth.User{ID: profile.Key(), Email: profile.Email, Name: profile.Name})
	http.Redirect(w, r, "/", http.StatusFound)
}
```

**5. Sessions that survive a restart and work on every server process:**
```go
auth.DefaultSessions.Backend = cache.NewDatabaseStore(conn, "_lyn_sessions") // or NewRedisStore, NewFileStore
```

More choices, and tokens for one purpose or one API: [docs/auth.md](docs/auth.md#keep-sessions-in-a-database-redis-or-the-cookie).

**6. Security defaults worth knowing:**
- Bearer tokens, OAuth state cookies and live hub tokens are each signed with their own domain-separated MAC and a `typ` claim, so one kind can never be replayed as another even when they share `APP_KEY`.
- With a `Provider` configured, `User()` re-loads the user by ID on every request, so a demoted or deleted user loses access at once. `auth.Default.RevokeUserTokens(id)` invalidates that user's existing tokens and sessions (call it on logout-everywhere and on password changes).
- New password hashes use 600k PBKDF2 iterations; old hashes still verify. Re-hash at login with `if auth.NeedsRehash(u.PasswordHash) { ... }`.
- The session cookie gets `Secure` automatically on HTTPS (`Sessions.SecureMode` overrides it). `auth.SecurityHeaders()` sends a baseline CSP (`base-uri 'self'; object-src 'none'; frame-ancestors 'self'`) and HSTS on HTTPS only.
- `auth.CORS` never sends `Access-Control-Allow-Credentials` together with a wildcard origin: list exact origins (or `AllowOriginFunc`) when cookies must cross origins.
- Behind a reverse proxy, call `auth.SetTrustedProxies("10.0.0.0/8")` so rate limits key on the real client IP from `X-Forwarded-For`; without it only `RemoteAddr` is used.

---

### 7.4 Route Directives (`//lyn:auth`, `//lyn:permission`, `//lyn:admin`, `//lyn:ratelimit`, `//lyn:middleware`)

Add doc-comment directives on any page, component, endpoint, or RPC function:

```go
// Register a named middleware once in main.go
auth.RegisterMiddleware("AuditLog", func(w http.ResponseWriter, r *http.Request) error {
	log.Printf("AUDIT %s %s", r.Method, r.URL.Path)
	return nil
})
```

```go
// On a page (redirects unauthenticated users to /login)
//lyn:auth manager redirect=/login
func ManagerDashboard() lyn.Node { ... }

// On an RPC or JSON endpoint (60 requests per 60s + auth + granular permission + admin table panel + custom middleware)
//lyn:route POST /api/v1/wires
//lyn:auth manager
//lyn:permission wires.approve
//lyn:admin group=Operations type=action title="Approve Wire" confirm="Approve this wire?"
//lyn:ratelimit 60 60
//lyn:middleware AuditLog
func ApproveWire(ctx context.Context, wireID string) (string, error) { ... }
```

*(See [§7.18](#718-application-admin-console-_lynadmin--granular-rbac) and [`docs/admin.md`](docs/admin.md) for all `//lyn:admin` and `//lyn:permission` options.)*

---

### 7.5 Database, Query Builder, `Repo[T]` & Migrations (`src/db`)

Works with any Go `database/sql` driver (SQLite, Postgres, MySQL). Lyn ships no driver itself, so add one
first, e.g. `go get modernc.org/sqlite` (pure Go, no C compiler); see the driver table in [docs/db.md](docs/db.md):

```go
import (
	"github.com/lynjsx/lyn-go/src/db"
	_ "modernc.org/sqlite" // registers the "sqlite" driver
)

conn, err := db.Connect("sqlite", "file:app.db") // auto-registered as db.Default()

// 1. Run code or .sql migrations
mig := db.NewMigrator(conn, "migrations", db.Migration{
	Name: "001_create_notes",
	Up: func(ctx context.Context, c *db.Connection) error {
		return c.CreateTable(ctx, "notes", func(t *db.TableBlueprint) {
			t.ID()
			t.String("title")
			t.Boolean("done").SetDefault("0")
			t.Timestamps()
		})
	},
	Down: func(ctx context.Context, c *db.Connection) error {
		return c.DropTableIfExists(ctx, "notes")
	},
})
_, _ = mig.Migrate(ctx)

// 2. Fluent injection-hardened Query Builder
_, _ = conn.Table("notes").Insert(ctx, map[string]any{"title": "Ship v1", "done": false})
rows, _ := conn.Table("notes").WhereEq("done", false).OrderBy("id", "DESC").Limit(10).Get(ctx)
total, _ := conn.Table("notes").Count(ctx)
perState, _ := conn.Table("notes").Select("done", "COUNT(*) AS n").GroupBy("done").Get(ctx)

// 3. Nested Transactions (automatic SAVEPOINTs)
_ = conn.Transaction(ctx, func(txCtx context.Context) error {
	_, err := conn.Table("notes").WhereEq("id", 1).Update(txCtx, map[string]any{"done": true})
	return err
})

// 4. Generic Typed Repo[T]
type Note struct {
	ID    int64  `json:"id"`
	Title string `json:"title"`
}
repo := db.NewRepo[Note](conn, "notes")
note, err := repo.FindOrFail(ctx, 1) // returns HTTP 404 *lyn.RpcError if missing!
repo.Fillable = []string{"title"}    // Create/Update need Fillable, Guarded or Unguarded: true (else ErrMassAssignment)

// 5. Change one row: Save writes only the changed columns
edit, err := repo.Edit(ctx, 1)
edit.Value.Title = "Ship v2"
err = edit.Save(ctx)
```

Relations (`HasMany`, `BelongsTo`, ... loaded with `With`) are in [docs/db.md](docs/db.md). From the terminal:

```bash
lyn migrate
lyn make:crud Task --fields=title:string,done:boolean
```

`lyn migrate` runs your app's migrations on its own database. `lyn make:crud` writes a page to edit a table, behind sign-in, and the table's migration: run `lyn migrate` again after it. The command ends with who may open the page, and how to become one of them.

Good to know:
- A panic inside `Transaction` rolls the transaction back and re-panics; a transaction context only applies to the `Connection` that opened it.
- Migrations: `.sql` files are split with `db.SplitSQL`, which respects quotes, comments, `$$` bodies and trigger `BEGIN…END` blocks. `Migrate` and `Rollback` hold a `_lyn_migration_lock` row, so concurrent deploys run each migration once.
- The query log and query hooks redact bound values by default (`"<string>"`); set `conn.LogBindings = true` in development to see them. Register extra hooks with `remove := conn.AddQueryHook(fn)`.

---

### 7.6 Caching & Tags (`src/cache`)

```go
import "github.com/lynjsx/lyn-go/src/cache"

// 1. Cache-aside Remember[T] (default in-memory store works out of the box)
rates, err := cache.Remember(ctx, "fx:rates", 5*time.Minute, func(ctx context.Context) (map[string]float64, error) {
	return map[string]float64{"USD": 1.0, "EUR": 0.92}, nil
})

// 2. Atomic counter (great for daily velocity limits)
used, _ := cache.Increment(ctx, "daily:user-1", 500)

// 3. Tagged invalidation on MemoryStore
mem := cache.NewMemoryStore()
cache.Use(mem)
_ = mem.PutTagged(ctx, "branch:summary", []byte(`{"ok":true}`), time.Minute, "branch")
mem.FlushTag("branch") // clears every key tagged "branch"

// 4. Files: survives a restart without a database
// cache.Use(cache.NewFileStore("storage/cache"))

// 5. Pure-Go Redis (zero external deps!)
// cache.Use(cache.NewRedisStore("127.0.0.1:6379", "", 0, "myapp:"))
```

---

### 7.7 File Storage & Signed Temporary URLs (`src/storage`)

```go
import "github.com/lynjsx/lyn-go/src/storage"

// 1. Configure Local disk (or storage.NewS3Disk for S3/R2/MinIO)
disk := storage.NewLocalDisk("./uploads", "/files")
storage.RegisterDisk("default", disk)
storage.SetSigningKey([]byte(config.Env("APP_KEY", "dev-signing-key")))

// 2. Save a file and generate an expiring HMAC-signed download URL
_ = storage.Default().Put(ctx, "statements/jan.csv", []byte("id,amount\n1,500\n"))
downloadURL := storage.SignedURL("/files", "statements/jan.csv", 15*time.Minute)
// storage.SignedURLFor(diskName, "GET", baseURL, key, ttl) also binds the link to a disk and HTTP method.
// Keys containing "..", ".", empty segments, "\\", "?", "#" or control characters are rejected
// with storage.ErrInvalidPath (never silently cleaned), so key prefixes are a safe tenant boundary.

// 3. Verify the signed URL in your download endpoint
//lyn:route GET /files/{folder}/{name}
func DownloadFile(ctx context.Context, folder string, name string) (*lyn.Response, error) {
	key := folder + "/" + name
	if !storage.VerifySignedURL(key, lyn.Request(ctx).URL.Query()) {
		return nil, lyn.NewRpcError("Link expired or tampered", http.StatusForbidden)
	}
	b, err := storage.Default().Get(ctx, key)
	if err != nil {
		return nil, lyn.NewRpcError("Not found", http.StatusNotFound)
	}
	return &lyn.Response{Status: 200, Headers: http.Header{"Content-Type": {"text/csv"}}, Body: b}, nil
}
```

---

### 7.8 Background Jobs & Worker Pool (`src/queue`)

```go
import "github.com/lynjsx/lyn-go/src/queue"

// 1. Define a typed job struct
type SendInvoiceJob struct {
	OrderID int    `json:"orderId"`
	Email   string `json:"email"`
}

// 2. Register handler at startup (main.go)
queue.Register("send_invoice", func(ctx context.Context, j SendInvoiceJob) error {
	log.Printf("Sending invoice #%d to %s", j.OrderID, j.Email)
	return nil
})

// 3. Start concurrent background worker
go (&queue.Worker{
	Manager:      queue.Default,
	Queues:       []string{"default", "emails"},
	Concurrency:  2,
	PollInterval: 100 * time.Millisecond,
}).Start(ctx)

// 4. Dispatch from any RPC or endpoint
jobID, err := queue.Dispatch(ctx, SendInvoiceJob{OrderID: 42, Email: "ada@example.com"},
	queue.OnQueue("emails"),
	queue.WithDelay(5*time.Second),
	queue.WithMaxTries(3),
)
```

The database driver delivers **at least once**: a job is reserved (with a visibility timeout and heartbeat) and deleted only after its handler succeeds, so a crash or deploy mid-job re-runs it instead of losing it. Make handlers idempotent. A handler panic is recovered and retried like an error; retries back off exponentially with jitter, capped by `MaxBackoff` (default 1h).

---

### 7.9 Cron Task Scheduler (`src/schedule`)

```go
import "github.com/lynjsx/lyn-go/src/schedule"

schedule.Default.Call("nightly-interest", func(ctx context.Context) error {
	log.Println("Accruing daily savings interest...")
	return nil
}).DailyAt("23:55").WithoutOverlapping()

schedule.Default.Call("health-ping", func(ctx context.Context) error {
	return nil
}).EveryFiveMinutes()

go schedule.Default.Start(ctx)

// A malformed time ("0930", "9:3O") or cron spec disables the task instead of running it every minute:
for name, err := range schedule.Default.Errors() {
	log.Printf("schedule %s disabled: %v", name, err)
}
```

`Start` runs due tasks in the background (one slow task no longer delays the others), catches up missed minutes (up to an hour), follows cron DST semantics and ORs day-of-month with day-of-week like Vixie cron. With several replicas, add `.OnOneServer(locker)` so each run happens on one server only.

---

### 7.10 Durable Multi-Step Workflows (`src/workflow`)

Steps are journaled — if the server crashes or suspends on `Sleep` / `AwaitEvent`, already-completed steps replay from the journal without running twice!

```go
import "github.com/lynjsx/lyn-go/src/workflow"

type WireInput struct { WireID string }
type Approval  struct { Approved bool; By string }

// 1. Register workflow once at startup
workflow.Register("wire_approval", func(wf *workflow.Run, in WireInput) error {
	// Step 1: runs once and journals result
	_, err := workflow.Step(wf, "hold-funds", func(ctx context.Context) (bool, error) {
		return true, reserveFunds(in.WireID)
	})
	if err != nil {
		return err
	}

	// Suspend until a manager sends the "manager_decided" signal!
	dec, err := workflow.AwaitEvent[Approval](wf, "manager_decided")
	if err != nil {
		return err
	}
	if !dec.Approved {
		return releaseFunds(in.WireID)
	}

	// Step 2: runs only after approval arrives
	_, err = workflow.Step(wf, "settle-wire", func(ctx context.Context) (bool, error) {
		return true, settleWire(in.WireID)
	})
	return err
})

// 2. Start the workflow when customer submits a wire
run, _ := workflow.Default.Start(ctx, "wire_approval", WireInput{WireID: "W-101"})
// run.Status == workflow.StatusWaitingEvent, run.WaitingEvent == "manager_decided"

// 3. Later (seconds or days later), Manager clicks "Approve"
run, _ = workflow.Default.Signal(ctx, run.ID, "manager_decided", Approval{Approved: true, By: "Elena"})
// run.Status == workflow.StatusCompleted
```

---

### 7.11 HTML Emails & Resend/Postmark/Mailgun (`src/mail`)

Render a normal `.lyng` component straight into an HTML MIME email!

**File:** `ui/components/ReceiptEmail.lyng`
```go
package components

import "github.com/lynjsx/lyn-go/lyn"

func ReceiptEmail(customer string, total string) lyn.Node {
	return (
		<div style="font-family:sans-serif;padding:20px;">
			<h2>Thanks, {customer}!</h2>
			<p>Your payment of <strong>{total}</strong> has settled.</p>
		</div>
	)
}
```

**Send immediately or queue in background:**
```go
import "github.com/lynjsx/lyn-go/src/mail"

// Development: mail.Use(mail.NewLogMailer()) or mail.NewMemoryMailer()
// Production:  SMTP, Resend, Postmark, or Mailgun (all zero external deps!)
//   mail.Use(mail.NewSMTPMailer(mail.SMTPConfig{Host: "smtp.mailgun.org", Port: 587, ...}))
//   mail.Use(mail.NewResendMailer(config.Env("RESEND_API_KEY"), "billing@acme.test"))
//   mail.Use(mail.NewPostmarkMailer(config.Env("POSTMARK_TOKEN"), "billing@acme.test"))
//   mail.Use(mail.NewMailgunMailer(config.Env("MAILGUN_KEY"), "mg.acme.test", "billing@acme.test"))

err := mail.New().
	SetFrom("billing@acme.test").
	AddTo("alice@example.com").
	SetSubject("Your Receipt").
	SetText("Thanks Alice! Your payment of $49.00 has settled.").
	SetNode(components.ReceiptEmail("Alice", "$49.00")).
	AttachData("receipt.pdf", "application/pdf", pdfBytes).
	Send(ctx) // or .Queue(ctx, queue.OnQueue("emails"))
```

---

### 7.12 Multi-Channel Notifications (`src/notify`)

Send one notification across `"mail"`, `"database"`, `"webhook"`, and `"broadcast"` at the same time:

```go
import "github.com/lynjsx/lyn-go/src/notify"

err := notify.Send(ctx,
	notify.Recipient{
		UserID:     "u-alice",
		Email:      "alice@example.com",
		WebhookURL: "https://hooks.slack.com/services/...", // optional
	},
	notify.Notification{
		Type:     "wire.settled",
		Title:    "Wire Settled",
		Body:     "Wire #W-101 ($7,500.00) has settled.",
		Channels: []string{"mail", "broadcast"}, // add "database" if db.Default() is connected
		// Node: ReceiptEmail(order), // optional .lyng node, rendered once for mail/database/broadcast
	},
)
```

Webhooks only reach public addresses: loopback, private, link-local and CGNAT targets are refused after DNS resolution, redirects are re-checked, and every delivery has a timeout. For local development or tests, set `notify.Default.AllowPrivateWebhooks = true`.

---

### 7.13 In-Process Domain Events (`src/events`)

Decouple side effects (audit logs, emails, cache flushes) from your core business logic:

```go
import "github.com/lynjsx/lyn-go/src/events"

type TransferPosted struct {
	From   string
	To     string
	Amount float64
}

// Subscribe at startup
events.Listen(func(ctx context.Context, ev TransferPosted) error {
	log.Printf("Transferred $%.2f from %s to %s", ev.Amount, ev.From, ev.To)
	return nil
})

// Publish anywhere
_ = events.Dispatch(ctx, TransferPosted{From: "Alice", To: "Bob", Amount: 250})
// Or fire-and-forget in background goroutines:
events.Default.DispatchAsync(ctx, TransferPosted{From: "Alice", To: "Bob", Amount: 250})
```

---

### 7.14 Real-Time SSE & WebSockets (`src/broadcast`)

**Server (`main.go`):**
```go
import "github.com/lynjsx/lyn-go/src/broadcast"

// Authorize private channels. Auth is asked only about channels named "private-..." or
// "presence-..."; any other channel (e.g. "news") is public: anyone can subscribe without a check.
broadcast.Default.Auth = func(r *http.Request, channel string) bool {
	u := auth.Default.User(r)
	// Check that this user may join this channel, not just that someone is signed in;
	// otherwise any user could subscribe to "private-user.<someone else>".
	return u != nil && channel == "private-user."+u.ID
}

// Mount directly onto lyn.App (statusRecorder forwards http.Flusher & http.Hijacker)
app.Broadcast = broadcast.Default
```

**Push from any Go function:**
```go
broadcast.Publish("ticker", "price.updated", map[string]any{"symbol": "LYN", "price": 124.50})
```

**Listen in the browser (SSE — 4 lines of JS):**
```js
const es = new EventSource("/_lyn/events?channel=ticker");
es.onmessage = (e) => console.log("Live event:", JSON.parse(e.data));
```

---

### 7.15 OpenTelemetry Tracing (`src/trace`)

```go
import "github.com/lynjsx/lyn-go/src/trace"

// Configure once in main.go (pass nil exporter for Studio-only local traces)
trace.Configure("acme-bank", nil) // or trace.NewOTLPExporter("http://localhost:4318/v1/traces", "acme-bank", nil)
trace.InstrumentAll()             // auto-traces DB, Cache, Queue, Workflow!
app.Use(trace.Middleware())       // W3C traceparent on every HTTP request

// Add a custom span inside any slow operation
ctx, sp := trace.Start(ctx, "fraud.score", trace.Attr("amount", 5000))
defer sp.End()
```

---

### 7.16 Microservice RPC Mesh, `//lyn:service` & `lyn split:plan` (`src/service`)

Annotate server RPC functions with `//lyn:service <name>` to split them out into replicated microservices with zero code changes:

```go
// In ui/lib/billing.lyng
//lyn:service billing
func ChargeCard(ctx context.Context, userID string, cents int) (map[string]any, error) {
	return map[string]any{"charged": cents, "user": userID}, nil
}
```

In `main.go`, call `service.BootFromEnv(app.Server)` (and attach `service.Default.HopMiddleware()` for `X-Lyn-Hops` loop protection). In monolith mode it is a no-op; in split mode it automatically forwards `billing` RPCs across replicas with round-robin + failover:

```go
import "github.com/lynjsx/lyn-go/src/service"

if err := service.BootFromEnv(app.Server); err != nil {
	log.Fatal(err) // e.g. an isolated worker without INTERNAL_SERVICE_KEY
}
app.Use(service.Default.HopMiddleware())
```

Every split worker verifies the gateway's signed service token (audience = the worker's service, plus the function name and hop count) and rejects unsigned calls, so `INTERNAL_SERVICE_KEY` is required for split mode; a worker without it refuses all RPCs. The gateway also forwards the signed-in user inside the signed token, and `BootFromEnv` installs `service.ForwardedUserFromRequest` as the worker's auth identity source, so `//lyn:auth` RPCs see the same user. Upgrade the gateway and workers together.

Inspect the deterministic cluster topology or run a local split cluster with hot reload:

```bash
lyn split:plan --replicas=2 --port=8080
lyn serve --split --replicas=2
```

`lyn split:plan` shows the `//lyn:service` groups it found, the worker commands and `LYN_SPLIT_SERVICES`. `lyn serve --split` runs the gateway and 2 replicas of each service locally, with hot reload.

Or register external services manually with multi-replica `URLs []string` and HMAC auth:

```go
service.Identify("bank-gateway")
_ = service.Register(service.Config{
	Name:     "fraud-engine",
	URLs:     []string{"http://127.0.0.1:8081/_lyn/rpc", "http://127.0.0.1:8082/_lyn/rpc"},
	Secret:   config.Env("INTERNAL_SERVICE_KEY"),
	Prefixes: []string{"fraud."},
	Retries:  2,
})
service.Default.AttachForwarder(app.Server)

score, err := service.Call[RiskScore](ctx, "fraud-engine", "fraud.ScoreTransfer", 7500.0, "wire")
```

The function name is whatever name the receiving app registered. Here the fraud engine registers
`"fraud.ScoreTransfer"` by hand (see `examples/bank/core/fraud_service.go`). For a server function written
in a `.lyng` file, the name is its Go **import path**, a dot, then the function, e.g.
`"app/ui/billing.ChargeCard"` (not `"billing.ChargeCard"`). Run `lyn list` in that app to see the exact names. A plain Go call to a
`//lyn:service` function always runs locally; only `service.Call` and browser RPCs are forwarded.

**On the receiving microservice (`:8081`):**
```go
rpcHandler := service.Middleware(os.Getenv("INTERNAL_SERVICE_KEY"), "bank-gateway")(app)
```

---

### 7.17 Z-Index Manager & UI Kit Components (`src/ui`)

Never fight `z-index: 99999` again. Default layers: `base: 0`, `sticky: 100`, `dropdown: 200`, `overlay: 300`, `drawer: 400`, `modal: 500`, `popover: 600`, `toast: 700`, `tooltip: 800`.

**In any `.lyng` component (works in both Go SSR and browser JS!):**
```go
func QuickModal() lyn.Node {
	z := lyn.State(0)

	return (
		<div>
			<button onClick={() => z = lyn.ZIndexNext("modal")}>Open Modal</button>
			{z > 0 ? (
				<div style={"position:fixed;inset:0;background:rgba(0,0,0,0.5);z-index:" + lyn.Str(lyn.ZIndex("overlay"))}>
					<div style={"background:#fff;padding:20px;z-index:" + lyn.Str(z)}>
						<h3>Stacked Modal (z-index: {z})</h3>
						<button onClick={() => {
							lyn.ZIndexRelease("modal", z)
							z = 0
						}}>Close</button>
					</div>
				</div>
			) : nil}
		</div>
	)
}
```

**Install ready-made UI Kit components via CLI:**
```bash
lyn ui:list
lyn ui:add DataTable .
lyn ui:add Modal .
```

`ui:list` shows the components ([docs/ui-kit.md](docs/ui-kit.md)). `ui:add` copies one into `ui/components/`, such as `data_table.lyng` or `modal.lyng`.

---

### 7.18 Application Admin Console (`/_lyn/admin`) & Granular RBAC

Mount `/_lyn/admin` to give your team a zero-dependency admin UI with 9 typed renderers (`stats`, `table`, `chart`, `log`, `detail`, `form`, `import`, `action`, `custom`), CSV import/export, rate-limited built-in Login + Localhost Dev Quick Admin Picker, SVG-only icons, a fixed 9-guide Docs dock, and an interactive **Access Control** tab (`/_lyn/admin#rbac/roles`). In development `dev.NewStudio(".", app)` auto-mounts `/_lyn/admin`; for production or custom options call `dev.MustNewAdmin` (fail-closed unless `Ability`, `Authenticate`, `Guard`, or `LYN_ADMIN_PASSWORD*` is set):

**1. Mount in `main.go` and configure group tabs / RBAC roles:**
```go
lyn.AdminGroup("Catalog", "database", 10, "Products and bulk CSV import")

_ = auth.DefinePermission("catalog.manage", "Manage Catalog", "Catalog", "Create or edit products")
role, _ := auth.CreateRole(ctx, "Catalog Manager", "catalog_manager", "Catalog access", []string{"catalog.*"})
_, _ = auth.CreateUserGroup(ctx, "Merchandising", "merchandising", "Merch team", []int64{role.ID}, []string{"2"})

dev.MustNewAdmin(".", app, dev.AdminOptions{
	Title:        "Store Admin",
	Ability:      "admin.access",
	AllowedHosts: []string{"admin.example.com"},
})
```

**2. Annotate endpoints/functions with `//lyn:admin` and gate UI with Granular RBAC Permission Objects in `.lyng`:**
```go
//lyn:admin group=Catalog type=table title="Products" order=10 columns=sku,name,price
//lyn:permission catalog.view
//lyn:route GET /api/admin/products
func AdminListProducts(search string) map[string]any {
	return map[string]any{"items": loadProducts(search)}
}

//lyn:permission billing.view fallback="<p>Upgrade plan</p>"
func BillingSummary() lyn.Node {
	return <p>Active billing summary</p>
}

func CatalogToolbar() lyn.Node {
	canManage := isAllowed("catalog.manage")
	return (
		<section>
			<div permission="catalog.manage" class="admin-tools">
				<a href="/_lyn/admin#catalog">Manage Catalog</a>
			</div>
			<PricingEditor permission="catalog.pricing" />
			{canManage ? <span>Admin controls enabled</span> : nil}
			{is_allowed("catalog.export|catalog.admin") && <a href="/api/catalog">Export JSON</a>}
		</section>
	)
}
```

Permission attributes (`permission="..."`) are enforced in both SSR and browser JS and stripped from the DOM, while `<meta name="lyn-permissions" content='[...]'>` (on pages whose browser code asks for a permission) keeps browser `isAllowed` / `is_allowed` checks synced with server RBAC. Roles, User Groups, and custom Permission Objects persist automatically to 7 `lyn_*` SQL tables when a database is connected (or fall back to a thread-safe in-memory store). Full guide: [`docs/admin.md`](docs/admin.md).

---

## 8. Testing Your App & Pure-Go `BrowserSession` (`src/lyntest`)

Test SSR pages, redirects, JSON endpoints, multipart uploads, `/_lyn/live` streams, RPCs, auth gates, emails, queues, workflows, and multi-page browser journeys in milliseconds with zero external dependencies!

**File:** `app_test.go`
```go
package main

import (
	"testing"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
	"github.com/lynjsx/lyn-go/src/lyntest"
)

func TestAppFlows(t *testing.T) {
	fakes := lyntest.FakeAll(t) // isolates Cache, Queue, Mail, Storage, Events, Workflow!

	app := lyn.FromConfig("lyn.json")
	app.Enforcer = auth.Default

	// 1. Anonymous endpoint check
	c := lyntest.New(t, app)
	c.Get("/api/v1/ping").AssertOK().AssertJSON("ok", true)

	// 2. Act as an authenticated user and call a typed RPC
	authed := c.ActingAs(&auth.User{ID: "u-1", Email: "alice@example.com", Role: "manager"})
	authed.Get("/").AssertOK().AssertSee("Hello")
	authed.RPC("hello-lyn/ui/pages.AddNote", []any{"Shipped tests!"}).AssertRPCOk().AssertSee("Shipped tests!")

	// 3. Pure-Go headless BrowserSession (no Chromium/Node required!). End with RunJS() instead of Run() to run
	// the page's onClick handlers, lyn.State and server function calls too (needs node; skipped without it)
	sess := authed.Browser("/", "/counter").
		AssertTitle("Hello").
		ClickText("Counter").
		AssertURLContains("/counter").
		AssertExists("[data-pe-id]").
		Back().
		AssertURLContains("/").
		AssertNoErrors().
		Run()
	_ = sess.IslandStates()

	// 4. Assert zero stray emails
	if fakes.Mail.AssertSent(nil) {
		t.Fatalf("unexpected emails: %d", len(fakes.Mail.Sent()))
	}
}
```

**Run tests against compiled `.lyng` files:**
```bash
lyn test -race ./...
```

This is the same as `lyn compile . && go test -overlay=.lyn-cache/overlay.json -race ./...`.

**Coverage, with `.lyng` files and lines:**
```bash
lyn test -coverpkg=./... -coverprofile=cover.out ./...
lyn cover -func=cover.out
lyn cover -html=cover.out -o cover.html
```

`-func` prints a line per function, such as `ui/components/Cart.lyng:12:  AddItem  87.5%`.

`lyn test` passes any `go test` flag through. Plain `go test -cover -overlay=...` fails, because Go's cover tool does not read build overlays (it reports `open .../ui/x_lyn.go: no such file or directory`). `lyn test` adds `-toolexec="lyn toolexec"`, which hands the cover tool the generated files in `.lyn-cache/gen/`; add that flag yourself when you run `go test` directly. Use `lyn cover` rather than `go tool cover`: the profile names `.lyng` files with lines of the generated code, and `lyn cover` translates them back to `.lyng` lines.

---

## 9. Lyn Studio, `lyn lsp`, VS Code Extension & CLI Cheat Sheet

### Enable Lyn Studio (`/_lyn/studio`) in 3 Lines

```go
app := lyn.FromConfig("lyn.json")
dev.NewStudio(".", app) // Studio, Profiler & dev panic page; a no-op unless app.Hot / app.Debug (or LYN_STUDIO=1)
app.MustRun()
```

Studio only answers loopback clients whose `Host` is `localhost`, `*.localhost`, `127.0.0.0/8` or `[::1]` (add names with `LYN_STUDIO_HOSTS`), which blocks DNS-rebinding attacks. Visitors of a tunnel or proxy are refused when it names them in a header; `ssh -R`, `ngrok tcp` and nginx with only `proxy_pass` don't ([details](docs/dev.md#tunnels-and-proxies)). Its API requires the `X-Lyn-Studio: 1` header, ignores your app's CORS headers, impersonates per browser session only, and runs SQL in a read-only transaction. The detailed panic page is likewise only shown in Hot/Debug mode; production gets a plain 500.

In local development, `dev.NewStudio(".", app)` also auto-mounts `/_lyn/admin` (if `app.Admin` is not already configured) and shows an `Admin ↗` button in Studio's topbar. For production deployments, mount `/_lyn/admin` explicitly with `dev.NewAdmin` or `dev.MustNewAdmin` (see [`docs/admin.md`](docs/admin.md)).

### Debugging Server Code at `.lyng` Lines

Generated Go carries `//line` directives: compile and vet errors, panics, stack traces and Delve all name your `.lyng` file and line (`ui/catalog.lyng:27`), not `.lyn-cache/gen/..._lyn.go`. Run `lyn debug` to stop at a `.lyng` line of the server code, or use the VS Code options that `lyn new` writes to `.vscode/` ([docs/dev.md](docs/dev.md#7-debug-in-vs-code)). By hand: Debug with `go build -gcflags='all=-N -l' -overlay=.lyn-cache/overlay.json -o /tmp/app-debug .` then `dlv exec /tmp/app-debug` and `break ui/catalog.lyng:27` (details in [`docs/dev.md`](docs/dev.md#debugging-server-code)).

### Language Server (`lyn lsp`) for Neovim, Zed, Helix & VS Code

Lyn ships a built-in **LSP 3.17** stdio language server (`lyn lsp`) with live diagnostics, completions, Markdown hover, cross-file Go to Definition, and document symbols (full configs in [`docs/lsp.md`](docs/lsp.md)):

```lua
-- Neovim (0.11+)
vim.filetype.add({ extension = { lyng = 'lyng' } })
vim.lsp.config('lyn', { cmd = { 'lyn', 'lsp' }, filetypes = { 'lyng' }, root_markers = { 'lyn.json', 'go.mod' } })
vim.lsp.enable('lyn')
```

### Install the VS Code Extension

Download the `.vsix` of the latest `vscode-v…` release of [lynjsx/lyn-editors](https://github.com/lynjsx/lyn-editors/releases?q=vscode-v&expanded=true) and run "Extensions: Install from VSIX" (or `code --install-extension lyn-vscode-<version>.vsix`).

It works in VS Code, Cursor, Windsurf and VSCodium, and includes light/dark `.lyng` file icons, highlighting, snippets, hover and go to definition across packages, and live diagnostics from `lyn lsp`. Plugins for other editors are in the same repository.

### CLI Command Quick Reference

| Goal | Command |
|---|---|
| Create new app | `lyn new myapp` (`--minimal`, `--api`, `--saas`, `--ext=lgo`) |
| Start dev server + HMR + Studio | `lyn serve --port=8080` (`--split --replicas=2`, `--service=billing`) |
| Plan split microservice topology | `lyn split:plan --replicas=2 --port=8080` (`--json`) |
| Start LSP 3.17 language server | `lyn lsp` |
| Static-check `.lyng` files | `lyn check` (`--format=json` for CI/agents) |
| List all pages, APIs, RPCs | `lyn list` (`--json`) |
| Compile `.lyng` to `.lyn-cache/` | `lyn compile .` |
| Debug server code at `.lyng` lines | `lyn debug` (needs Delve) |
| Build standalone single binary | `lyn build --out=./dist/app` |
| Run tests / coverage | `lyn test ./...`, `lyn test -coverprofile=cover.out ./...`, `lyn cover -func=cover.out`, `lyn cover -html=cover.out -o cover.html` |
| Run & inspect queues | `lyn queue:status`, `lyn queue:failed`, `lyn queue:retry --all`, `lyn queue:work --queue=default,emails --stop-when-empty` |
| Run & inspect cron schedules | `lyn schedule:list`, `lyn schedule:run`, `lyn schedule:work` |
| Run migrations | `lyn migrate`, `lyn migrate:rollback --step=1`, `lyn migrate:status` |
| Make a page to edit a table | `lyn make:crud Task --fields=title:string,done:boolean` (asks for sign-in; `--ability=x`, `--public`) |
| Scaffold a page/island/backend file | `lyn make:page About`, `lyn make:component Card --island`, `lyn make:model Order`, `lyn make:migration create_orders`, `lyn make:job SendEmail`, `lyn make:workflow Checkout`, `lyn make:mail Welcome` |
| Install UI Kit component | `lyn ui:list`, `lyn ui:add DataTable .` |
| Clear build cache | `lyn clear` |

---

## 10. Common Mistakes & Quick Fixes

| Mistake | Fix |
|---|---|
| Using `className` or `onChange` on text `<input>` | Use standard HTML `class="..."` and `onInput={(e) => x = e.target.value}` for live typing (`onChange` is for `<select>` / checkboxes). |
| Calling `lyn.State()` inside `if`, `for`, or helper funcs | Declare `x := lyn.State(init)` and `c := lyn.Context(key, init)` **only at the top level** of a component function. |
| Mutating state during render (`count++` outside handler) | Only mutate state variables inside event handlers (`onClick`, `onInput`, `onSubmit`, etc.). |
| Running `go test ./...` without `-overlay` | Run `lyn test ./...` (it compiles, then runs `go test` with the overlay), or `lyn compile .` then `go test -overlay=.lyn-cache/overlay.json ./...`. |
| `go test -cover` fails with `open .../ui/x_lyn.go: no such file or directory` | Use `lyn test -cover ./...` (or add `-toolexec="lyn toolexec"`), and `lyn cover -func=` / `-html=` for reports. |
| Building a list with `rows := lyn.Map(...)`, using it more than once, then changing the slice before the markup | `rows := lyn.Map(...)` used once as `{rows}` works like the inline form; otherwise write `{lyn.Map(items, ...)}` inline in the JSX, where items that use the loop variable in a handler or in reactive text become a reactive block automatically. |
| Reading `err` after a server call in a handler | Use Go's two-value form: `res, err := Save(x)` then `if err != nil { msg = err.Error() }` (`err.status` and `err.data` carry the HTTP status and 422 field errors). |
| Expecting `href={user.Website}` to accept any URL | `javascript:`, `vbscript:` and `data:` URLs render as `about:invalid#lyn-unsafe-url`; use `lyn.TrustedURL(...)` only for URLs you control. |
| Getting a 403 from a `//lyn:route POST` endpoint called from another site | Cross-site browser calls need an `Authorization` header or an entry in `app.TrustedOrigins`. |
| Swapping a local handler (`if n > 10 { h = reset }`) | Local handlers are compiled once, so reassigning one is a compile error: branch inside a single handler instead. |
| Expecting `for k, v := range m` to list a map in the same order on the server and in the browser | Go's map order is random. Range over `lyn.Keys(m)` (or `slices.Sorted(maps.Keys(m))`): both sort the keys the same way in Go and in the browser. See [Maps and numbers](docs/browser-code.md#maps-and-numbers). |
| Writing `flags & 1` in browser code and expecting JavaScript's 32-bit behaviour | Bitwise operators follow Go: 64-bit `int`, and wrap-around for `uint8`, `int32` and other sized types. |
| Giving a page a `[]int` or struct parameter | Page parameters come from the URL path: use `string`, `int`, `int64`, `float64` or `bool`. |
| Passing `*http.Request` or `*sql.DB` to an RPC function | Pass `ctx context.Context` as the first param and read `lyn.Request(ctx)` / `lyn.ResponseWriter(ctx)` inside the Go function. |

---

## Explore Complete Real-World Examples in This Repo

- **Tea Shop Starter (`examples/site`)**: Clean multi-page storefront, layout cart context, and JSON API (`./bin/lyn serve examples/site`).
- **BayaniCoop Cooperative Portal (`examples/coop`)**: 14 pages, 36 RPCs, savings/loans/store/raffles/board workflows (`./bin/lyn serve examples/coop`).
- **Meridian Core Bank (`examples/bank`)**: Multi-role banking system (Customers, Clerks/Tellers, Branch Manager) exercising nearly every `src/*` package — durable workflows, background jobs, cron schedules, `.lyng` HTML emails, signed storage URLs, HMAC fraud microservice mesh, SSE live feed, and OpenTelemetry tracing (`./bin/lyn serve examples/bank`).
