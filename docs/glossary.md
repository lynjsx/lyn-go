# Glossary

Words you will meet in the Lyn-Go docs, explained in plain language. Each entry says what the word means in general, then how it shows up in Lyn. If a word in another page confuses you, it is probably here.

Jump to: [A–C](#cache) · [D–H](#dead-letter) · [I–M](#idempotent) · [N–R](#n1-query) · [S–Z](#server-function-rpc)

---

### Cache

A place to keep the result of slow work (a big SQL query, an API call) so the next request can reuse it instead of doing the work again. Cached data goes stale, so each entry usually has a **TTL** (time to live): after that many seconds it is thrown away and recomputed.

In Lyn: `src/cache`, for example `cache.Remember(ctx, "report", 5*time.Minute, buildReport)`. See [cache.md](cache.md).

### Component

A reusable piece of UI. In Lyn, a component is any Go function in a `.lyng` file that returns `lyn.Node`. You use it in markup like an HTML tag: `<ProductCard sku="mug" />`. Its parameters become the tag's attributes (called **props**).

See USERGUIDE §3.7 and [browser-code.md](browser-code.md).

### Context (`lyn.Context`)

Reactive state that several components share by name, for example a cart counter shown in the header and changed by a "Buy" button somewhere else on the page. Not to be confused with Go's `context.Context`, the request-scoped value passed as `ctx` to server functions.

See USERGUIDE §3.9.

### Coverage

The share of your code that your tests actually run, in percent. Low coverage in a file shows code no test touches. Run `lyn test -coverprofile=cover.out ./...`, then `lyn cover -html=cover.out -o cover.html` to see covered and uncovered `.lyng` lines in your browser.

See [lyntest.md](lyntest.md).

### Cron

A 5-field schedule format from Unix: `minute hour day-of-month month day-of-week`. For example, `0 2 * * *` means "every day at 02:00". `*` means "every". The scheduler checks the clock and runs the tasks that are due.

In Lyn: `src/schedule` and `lyn schedule:work`. See [schedule.md](schedule.md).

### CSRF

Cross-Site Request Forgery: another website tricks a logged-in user's browser into sending a request to your site (for example "transfer money"). The browser sends your cookies along, so without protection your server thinks the user meant it. The defence is a check that the request really came from your own pages: a secret token, or headers that only your pages can send.

In Lyn: RPC calls require the `X-Lyn-Rpc` header and a same-origin `Origin`/`Sec-Fetch-Site`, and `src/auth` provides CSRF tokens for forms. See [auth.md](auth.md).

### Dead letter

A job that failed on every retry. Instead of retrying forever, the queue moves it aside to a "failed" list, where you can inspect it and retry it by hand (`lyn queue:failed`, `lyn queue:retry`).

See [queue.md](queue.md).

### Derived value

A value computed from state, such as `total := price * qty`. When the state changes, the derived value is recomputed automatically in the browser. Event handlers never assign to it. A `lyn.State` variable that the component body assigns is a derived value too.

See USERGUIDE §3.4.

### DSN

Data Source Name: one string that tells a database driver where and how to connect, for example `postgres://app:secret@localhost:5432/shop?sslmode=disable` or `file:app.db` for SQLite. Keep it in an environment variable (`DATABASE_URL`), not in code, because it often contains a password.

See [db.md](db.md) and [config.md](config.md).

### Endpoint

A URL your server answers, such as `GET /api/products`. In Lyn you make one by putting `//lyn:route GET /api/products` above a plain Go function: its return value is sent as JSON.

See USERGUIDE §6.

### Environment variable

A named setting given to a program by the system that starts it (`PORT=8080`, `DATABASE_URL=...`). It lets the same binary run with different settings on your laptop and in production. A `.env` file lists them for local development. Never commit a real `.env` with secrets.

See [config.md](config.md).

### Event handler

Code that runs when the user does something: `onClick`, `onInput`, `onSubmit`, `onChange`. In Lyn, handlers are written as Go-like arrow functions, such as `onClick={() => count++}`, and compiled to JavaScript that runs in the browser.

See [browser-code.md](browser-code.md).

### Fake

A stand-in for a real service in tests: for example `mail.MemoryMailer` records emails instead of sending them, so a test can check "was a welcome email sent?" without a mail server. Lyn packages ship fakes such as `cache.Fake()`, `events.Fake()` and the in-memory queue and storage drivers.

See [lyntest.md](lyntest.md).

### HMR

Hot Module Reload: while you develop, saving a file updates the running app in the browser without a manual restart. `lyn serve` watches `.lyng`, `.go` and `.css` files: CSS changes apply instantly, and code changes rebuild and swap the server binary, then reload the page.

See [dev.md](dev.md).

### Hydration

Making server-rendered HTML interactive. The server sends finished HTML first (fast to show), then a small script attaches the event handlers and state to that HTML in the browser. In Lyn only the interactive parts are hydrated (see [Island](#island)).

### Idempotent

An operation that has the same effect whether it runs once or several times. "Set the order status to paid" is idempotent; "add $10 to the balance" is not. Queue jobs can run more than once (after a crash or a retry), so write them to be idempotent: check whether the work was already done, or use a unique key.

See [queue.md](queue.md).

### Island

An interactive part of an otherwise static page. A Lyn component with no state and no event handlers is plain HTML and ships **0 bytes** of JavaScript. A component that uses `lyn.State`, handlers and the like becomes an island: the server renders its HTML, and only the code for that island is sent to the browser.

See USERGUIDE §2 and [browser-code.md](browser-code.md).

### JSX

HTML-like tags written inside code, like `return <h1>Hello {name}</h1>`. It comes from React. In `.lyng` files you write JSX inside Go functions, and `{...}` holds a Go expression.

### Layout

A component that wraps every page with the same frame (header, navigation, footer). In Lyn it lives in `ui/pages/layout.lyng`, and the page is placed where the layout renders its children. With SPA navigation, the layout stays on screen while only the page part changes.

See USERGUIDE §3.8.

### `.lyn-cache`

The folder where Lyn writes the Go code it generates from your `.lyng` files (`.lyn-cache/gen/`) and the [overlay](#overlay) file. You never edit it, and it is safe to delete: `lyn clear` removes it, and the next `lyn compile`, `lyn build`, `lyn test` or `lyn serve` recreates it. Keep it out of git.

### `.lyng` file

A Go source file that may also contain JSX. Lyn compiles each one into ordinary Go for the server, plus JavaScript for its interactive parts. It is still Go: same packages, imports, types and tests.

### Line directive

A comment like `//line ui/catalog.lyng:27` in generated Go. It tells the Go compiler "the next line came from `ui/catalog.lyng`, line 27". Because Lyn writes these, compile errors, panics, stack traces and debuggers point at your `.lyng` files instead of the generated code.

See [dev.md](dev.md#debugging-server-code).

### LSP

Language Server Protocol: the standard way editors (VS Code, Neovim, Zed, Helix) get errors-as-you-type, autocomplete, hover help and go-to-definition from a language tool. `lyn lsp` is Lyn's language server.

See [lsp.md](lsp.md).

### Middleware

Code that runs before (and sometimes after) your handler for every matching request: logging, authentication checks, rate limiting, security headers. In Lyn you attach it with `//lyn:middleware`, `//lyn:auth` or `//lyn:ratelimit` above a route.

See [auth.md](auth.md).

### Migration

A versioned, ordered change to your database structure, such as "create the orders table" or "add an email column". Migrations run in order and are recorded in the database, so every environment (your laptop, CI, production) ends up with the same tables. You add new migrations; you don't edit old ones that already ran.

In Lyn: `db.Migrator` and `lyn make:migration`. See [db.md](db.md).

### N+1 query

A performance bug: you load a list of N rows with 1 query, then run 1 more query per row inside a loop (N more queries). 100 orders become 101 queries. The fix is to load the related rows in one batched query. Lyn's `Repo[T]` eager loaders do that.

See [db.md](db.md).

### OAuth

A standard that lets users sign in with an account they already have (GitHub, Google, ...). Your app never sees their password: the provider asks the user and sends back a code that your server exchanges for their identity. **PKCE** is an extra check that stops a stolen code from being used by someone else.

In Lyn: `src/auth` OAuth with PKCE. See [auth.md](auth.md).

### Overlay

A Go build feature (`go build -overlay=file.json`): a JSON file that says "pretend this file exists at this path, but read it from over there". Lyn writes its generated `_lyn.go` files into `.lyn-cache/gen/` and uses `.lyn-cache/overlay.json` to make Go see them next to your `.lyng` files. Your `ui/` folder stays free of generated code. That is why plain `go test ./...` can't see your components: use `lyn test ./...`, which adds the overlay.

See USERGUIDE §2 and [lyntest.md](lyntest.md).

### Page

A component in `ui/pages/` that answers a URL. The URL comes from the folder plus the component's name in kebab-case, not from the file name:

| Component | URL |
|---|---|
| `func Index()` in `ui/pages/` | `/` |
| `func About()` in `ui/pages/` | `/about` |
| `func OrderHistory()` in `ui/pages/` | `/order-history` |
| `func Index()` in `ui/pages/admin/` | `/admin` |
| `func Product(sku string)` in `ui/pages/shop/` | `/shop/product/{sku}` |

Page parameters become URL segments. A `//lyn:route /products/{sku}` comment above the function sets the path yourself. `Layout` and `NotFound` are special names: they wrap pages and render 404s instead of getting a URL.

See USERGUIDE §4.

### Pub/sub

Publish/subscribe: senders publish messages to a named channel, and everyone subscribed to that channel receives them, without the sender knowing who listens. It is used for chat, notifications and live dashboards.

In Lyn: `src/broadcast` and `lyn.LiveChannel`. See [broadcast.md](broadcast.md) and [live.md](live.md).

### Queue job

A piece of work your app does later, in the background, instead of during the user's request: sending an email, resizing an image, calling a slow API. The request puts the job on a queue and returns at once; a **worker** process takes jobs off the queue and runs them, retrying the ones that fail.

In Lyn: `src/queue` and `lyn queue:work`. See [queue.md](queue.md).

### Rate limit

A cap on how often one client may call something, such as "5 login attempts per minute". It slows down password guessing and abuse. In Lyn: `//lyn:ratelimit` above a route.

See [auth.md](auth.md).

### Reactive state

A variable whose changes automatically update the screen. In Lyn, `count := lyn.State(0)` declares one. Read it like any Go variable and change it in an event handler (`count++`), and every place in the markup that shows `count` updates. You don't touch the DOM yourself.

See USERGUIDE §3.2 and [browser-code.md](browser-code.md).

### Retry and backoff

Trying failed work again, waiting a bit longer each time (1s, 2s, 4s, ...) so a struggling service gets time to recover. After the last attempt, the job becomes a [dead letter](#dead-letter).

See [queue.md](queue.md).

### Route

The rule that connects a URL (and HTTP method) to the code that answers it. Lyn creates routes from `ui/pages/` file names and from `//lyn:route` comments.

### Server function (RPC)

RPC means Remote Procedure Call: calling a function that runs on another machine as if it were local. In Lyn, an **exported** plain Go function (one that does not return `lyn.Node`, such as `Save`) that browser code calls becomes a server function, as does one with a guard (`//lyn:auth`, `//lyn:permission`, ...) or `//lyn:service`, when browser code calls it: the browser sends the arguments as JSON to `POST /_lyn/rpc`, Go runs the function, and the result comes back. You write a normal function call. Lyn generates the endpoint and the fetch code. Anyone can call a server function over HTTP, so guard it when it needs a signed-in user. One that no browser code calls answers 404. An unexported function (`slugify`) is never a server function: browser code runs a JavaScript copy of it, or `lyn check` reports that it can't.

See USERGUIDE §5.

### Service

A part of your app that can run as its own process (a "microservice"), for example billing. With `//lyn:service billing` on server functions, Lyn can run them in a separate worker, locally with `lyn serve --split`, and route calls to it over an authenticated internal RPC. Most apps don't need this: start with one binary.

See [service.md](service.md).

### Session

How a server remembers who you are between requests. After login, the server stores your user ID under a random session ID and sends that ID to the browser in a cookie. Each request carries the cookie back. **HttpOnly** cookies can't be read by JavaScript, and **SameSite** cookies aren't sent with most cross-site requests. Both reduce theft and [CSRF](#csrf).

In Lyn: `src/auth`. See [auth.md](auth.md).

### Signed URL

A link that includes a cryptographic signature and an expiry time, so anyone holding it can download one specific file for a limited time without logging in. A **presigned URL** is the same idea, issued for an S3 bucket.

See [storage.md](storage.md).

### SPA navigation

Single-Page-App navigation: clicking a link fetches only the new page content and swaps it in, instead of reloading the whole browser page. The layout and its state stay put. It is **on by default**; set `"navigation": "mpa"` in `lyn.json` to make every link a full page load instead (the old name `"ssr"` still works).

See USERGUIDE §4.

### SSE

Server-Sent Events: a long-lived HTTP response through which the server pushes messages to the browser as they happen. It is one-way (server to browser) and simpler than WebSockets. Lyn uses it for HMR during `lyn serve`, for the broadcast package's `/_lyn/events` endpoint, and for `lyn.Live` updates when you connect an external push hub. Without a hub, `lyn.Live` **polls** `/_lyn/live` instead (every 1.5 s, slowing to 10 s when idle), which needs no extra server setup.

See [live.md](live.md) and [broadcast.md](broadcast.md).

### SSR

Server-Side Rendering: the server builds the HTML and sends a finished page, so users see content before any JavaScript runs, and search engines can read it. Every Lyn page is server-rendered first.

### Struct tag

Metadata after a Go struct field, in backticks, read by libraries at run time:

```go
type Signup struct {
	Email string `json:"email" validate:"required|email"`
}
```

Here `json` sets the JSON key, and `validate` lists the rules the value must pass.

See [validate.md](validate.md).

### Studio

Lyn's built-in development dashboard at `/_lyn/studio` (only under `lyn serve`, and only from your own machine). It has an RPC playground, a database browser, a request and SQL profiler, live events, scheduled tasks, sent mail, workflow runs, traces, queue progress and live diagnostics.

See [dev.md](dev.md).

### Trace and span

A **trace** follows one request through your system. It is made of **spans**, timed steps such as "HTTP GET /orders 120ms → SQL SELECT 95ms → cache GET 1ms". Traces show where time goes.

In Lyn: `src/trace`. See [trace.md](trace.md).

### Transaction

A group of database changes that succeed or fail together. If one statement fails, the others are rolled back, so you never end up with money taken from one account but not added to the other.

See [db.md](db.md).

### Webhook

An HTTP request one system sends to another when something happens ("payment succeeded"). Your app can receive webhooks through an endpoint, or send them as a notification channel.

See [notify.md](notify.md).

### WebSocket

A two-way connection between browser and server that stays open, so both sides can send messages at any time. It is used for chat and multiplayer features. Lyn's broadcast package speaks WebSocket at `/_lyn/ws` (and SSE at `/_lyn/events`).

See [broadcast.md](broadcast.md).

### Worker

A process that runs background work: `lyn queue:work` runs queued jobs, and `lyn schedule:work` runs scheduled tasks. Workers are separate from the web server so slow work never blocks a page.

See [queue.md](queue.md) and [schedule.md](schedule.md).

### Workflow

A business process with several steps that must all finish even if the server restarts halfway, such as "charge card → reserve stock → wait for shipping confirmation → email receipt". A **durable** workflow records each finished step in a journal, so after a crash it resumes where it stopped instead of charging the card twice.

In Lyn: `src/workflow`. See [workflow.md](workflow.md).
