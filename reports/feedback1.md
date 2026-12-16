# Lyn-Go Framework Feedback Report #1

- **Date:** 2026-12-12
- **Reference App Built:** Meridian Core Bank (`examples/bank`) — multi-role banking system (3 Customers, 2 Clerks/Tellers, 1 Branch Manager)
- **Backend Features Exercised:** `lyn`, `src/auth`, `src/validate`, `src/db`, `src/cache`, `src/storage`, `src/queue`, `src/workflow`, `src/schedule`, `src/mail`, `src/notify`, `src/events`, `src/broadcast`, `src/trace`, `src/service`, `src/ui` (Z-Index + UI Kit), `src/config`, `src/dev` (Lyn Studio), `src/lyntest`
- **Verification Results:**
  - `lyn check --format=json examples/bank`: **0 errors**
  - `go test -race -overlay=.lyn-cache/overlay.json ./...` (`examples/bank`): **PASS**
  - `bank/core` unit statement coverage: **97.5%** (`-race`)
  - Live Chrome multi-role E2E (Customer → Clerk → Manager): **PASS** (0 JS runtime errors, 23/23 app HTTP/RPC/SSE requests 200 OK)

---

## Executive Summary

Building a full multi-role banking system that wires nearly every `lyn-go` backend package simultaneously proved the core architecture works well — durable step-journaled workflows (`wire_approval`, `loan_origination`), background queues, `.lyng` HTML emails, HMAC-authenticated service mesh forwarding, signed storage URLs, RBAC directives, and Lyn Studio all worked end-to-end with zero external Go dependencies.

However, real-world integration uncovered **14 concrete bugs, compiler defects, architectural gaps, and documentation mismatches** that isolated unit tests did not catch.

| ID | Severity | Area | Summary | Status in Iteration 1 |
|---|---|---|---|---|
| **F1-01** | **P0 Critical** | Runtime / HTTP / Trace | `statusRecorder` & `trace.statusCapture` strip `http.Flusher` & `http.Hijacker`, breaking SSE/WS/HMR inside `lyn.App` | Worked around via outer `http.ServeMux` |
| **F1-02** | **P0 Critical** | Compiler (`go_emitter.go`) | Cross-file reactive child component slices caller's source buffer with callee's byte offsets (`emitBrowserComponentDef`) | Worked around via static prop on `<Modal>` |
| **F1-03** | **P0 Critical** | Compiler (`project.go` / JS emitter) | Plain `.go` struct `json:"..."` tags are ignored by JS emitter (`u.Role` vs `u.role` → `undefined` in browser) | Worked around by omitting camelCase tags on view structs |
| **F1-04** | **P0 Critical** | Compiler (`go_emitter.go` / `client_emitter.go`) | Event handlers inside static `lyn.Map(serverSlice, ...)` emit unbound JS loop variable (`ReferenceError`) | Worked around by wrapping slice in `lyn.State(...)` |
| **F1-05** | **P0 Critical** | Compiler (`project.go`) | `//lyn:route POST` endpoints with cross-package struct params fail `go build` (`undefined: pkg` in `lyn_app_gen.go`) while `lyn check` passes | Worked around with flat scalar endpoint params |
| **F1-06** | **P1 High** | Runtime (`lyn/routing.go`) | `ServeEndpoint` drains `r.Body` without restoring it, breaking `validate.DecodeAndValidate[T](r)` inside endpoints; struct binding wraps under param name | Worked around via scalar params + `validate.Struct` |
| **F1-07** | **P1 High** | Auth (`src/auth`) | `SessionStore.Get(nil, r)` leaks memory on every anonymous request; `Login` emits duplicate `Set-Cookie`; `Session.Values` lacks lock; `Impersonate` is process-global | Documented for Iteration 2 |
| **F1-08** | **P1 High** | Runtime (`lyn/app.go`) | Page `//lyn:auth ... redirect=/login` redirects 403 Forbidden and 429 RateLimit to `/login`; without `redirect=`, returns raw JSON on browser page requests | Documented for Iteration 2 |
| **F1-09** | **P1 High** | SSR / Hydration (`lyn/node.go`) | `<select value={x}>` does not emit `selected` on matching `<option>` during SSR (snaps only on first client re-render) | Documented for Iteration 2 |
| **F1-10** | **P2 Medium** | Service Mesh (`src/service`) | `service.RouteMiddleware` cannot propagate verified `*service.Claims` to `r.Context()` | Worked around using `service.Middleware(...)` |
| **F1-11** | **P2 Medium** | Client DX / RPC Errors | No Go-idiomatic way to catch RPC errors (`res, err := MyRPC()`) inside `.lyng` event handlers to populate UI error state | Documented for Iteration 2 |
| **F1-12** | **P2 Medium** | Compiler Perf / Code Size | Derived reactive locals (`DataTable` `filtered`/`safePage`) are macro-inlined repeatedly into JS instead of bound once | Documented for Iteration 2 |
| **F1-13** | **P2 Medium** | Docs & Zero-Dep SQL Gap | Several `docs/*.md` examples reference non-existent methods/undocumented structs; `src/db` has no built-in pure-Go SQL driver | Worked around with embedded `core/memdriver.go` |
| **F1-14** | **P3 Low** | UI Kit & Notify DX | `Modal` UI Kit accepts only `bodyText string` (not `children lyn.Node`); `notify.Notification` lacks `Node lyn.Node` | Hand-rolled AML modal; queued `.lyng` receipts |

---

## Detailed Findings

### F1-01 — `lyn.App` and `trace.Middleware()` Break SSE, WebSockets, and HMR (`Flusher`/`Hijacker` Stripped)
- **Severity:** P0 Critical
- **Locations:**
  - `lyn/app.go:130-143` (`statusRecorder`)
  - `src/trace/trace.go:210, 222-230` (`statusCapture`)
- **Reproduction:**
  1. Wire `app.Broadcast = broadcast.Default` (and optionally `app.Use(trace.Middleware())`).
  2. Request `GET /_lyn/events?channel=bank-feed` or `GET /_lyn/ws?channel=bank-feed` with `Upgrade: websocket`.
  3. Verified directly in `examples/bank/app_test.go` (`rawAppSrv`): `GET /_lyn/events?channel=bank-feed` returns **HTTP 500 `streaming unsupported`**, and `/_lyn/ws` returns **HTTP 500 `websocket hijack unsupported`**.
- **Root Cause:** Neither `statusRecorder` nor `statusCapture` implements `Flush()`, `Hijack()`, or `Unwrap() http.ResponseWriter`. Therefore `w.(http.Flusher)` in `src/broadcast/broadcast.go:147` and `w.(http.Hijacker)` in `src/broadcast/broadcast.go:191` always return `!ok`. (Same issue affects `dev.HMRHub` SSE fallback.)
- **Workaround Used:** Mounted `/_lyn/events` and `/_lyn/ws` on an outer `http.ServeMux` in `examples/bank/main.go` bypassing `app` and `trace.Middleware()`.
- **Recommended Fix:** Implement `Flush()`, `Hijack()`, and `Unwrap() http.ResponseWriter` on both `lyn.statusRecorder` and `trace.statusCapture`, and prefer `http.NewResponseController(w)` in `broadcast.Hub` and `dev.HMRHub`.

---

### F1-02 — Cross-File Reactive Child Component Corrupted by Wrong Source Buffer Slicing
- **Severity:** P0 Critical
- **Location:** `src/compiler/go_emitter.go:725-768` (`emitBrowserComponentDef`), specifically lines 737–739.
- **Reproduction:**
  1. Install `Modal` into `ui/components/modal.lyng` via `lyn ui:add Modal`.
  2. In another file (`ui/components/CustomerPortal.lyng`), pass a reactive prop: `<Modal triggerLabel="Policy" title="Policy" bodyText={"Limit $" + lyn.Str(dash.WireDualLimit)} />`.
  3. Inspect `.lyn-cache/gen/ui/components/CustomerPortal_lyn.go`:
     ```js
     window.__pe.fn.bank_ui_components_Modal={name:"bank/ui/components.Modal",init:(__p)=>({"modalZ":0}),render:(__s,__p)=>(PreviewTran)};
     ```
- **Root Cause:** `emitBrowserComponentDef(comp)` slices `e.unit.Extracted.GoSource` using `e.unit.Fset` (the **caller's** file `CustomerPortal.lyng`) with `comp.FuncDecl.Body` AST offsets that belong to the **callee's** file (`modal.lyng`)! Bytes `[185..196]` of `CustomerPortal.lyng` happened to be `"PreviewTran"` (from `PreviewTransferRiskRPC`).
- **Workaround Used:** Passed a static server-rendered string (`fmt.Sprintf(..., initial.WireDualLimit)`) to `<Modal>`, avoiding browser-side component emission.
- **Recommended Fix:** Store the owning `*ParsedUnit` (or `Extracted` + `Fset`) on `ComponentInfo`, and pass `comp.Unit` (not `e.unit`) into `sliceNode(...)` and `ClientCompileContext{Unit: comp.Unit}` inside `emitBrowserComponentDef`.

---

### F1-03 — Plain `.go` Struct `json:"..."` Tags Ignored by `.lyng` JS Emitter
- **Severity:** P0 Critical
- **Location:** `src/compiler/project.go` (`ProjectSymbolTable` struct-field collection) and `src/compiler/client_emitter.go` (member field resolution).
- **Reproduction:**
  1. Define a standard Go struct in a plain `.go` package (`bank/core/types.go`):
     ```go
     type BankUser struct {
         Role string `json:"role"`
     }
     ```
  2. Access `u.Role` inside a `.lyng` reactive expression or event handler (`if u.Role == "manager"`).
  3. `encoding/json` serializes `{"role":"manager"}` during island hydration and RPC responses, while the JS emitter outputs `u.Role` → `undefined` in the browser!
- **Root Cause:** `ProjectSymbolTable` only scans `.lyng` files for struct definitions and `json:"..."` tags; it never parses plain `.go` files in the module's packages (`bank/core`, etc.).
- **Workaround Used:** Omitted camelCase `json:"..."` tags on view/state structs in `examples/bank/core/types.go` so Go's `encoding/json` serializes PascalCase keys matching JS output.
- **Recommended Fix:** During `CompileProject`, also parse non-test `.go` files inside the module (using `go/parser` with `parser.SkipObjectResolution` — zero external deps!) to populate `StructJSONFields` for all imported local packages.

---

### F1-04 — Static `lyn.Map(serverSlice, ...)` Event Handlers Emit Unbound Loop Variables
- **Severity:** P0 Critical
- **Location:** `src/compiler/go_emitter.go` / `src/compiler/client_emitter.go`
- **Reproduction:**
  1. In `Login.lyng`, iterate over a non-state server slice:
     ```go
     users := core.Default().ListBankUsers()
     // ...
     {lyn.Map(users, func(u core.BankUser) lyn.Node {
         return <button onClick={() => lib.QuickSignIn(u.Email)}>Sign In</button>
     })}
     ```
  2. Generated JS emits:
     ```js
     {el:3, event:"click", fn:async(__s,__p,__e)=>{(await window.__lyn.callServer("bank/ui/lib.QuickSignIn",[u.Email]));}}
     ```
  3. Every rendered button shares `data-pe-e="3"`, and clicking any button throws `ReferenceError: u is not defined`.
- **Root Cause:** Static server-rendered `lyn.Map` loops do not compile as dynamic JS blocks, yet nested event handlers are still extracted into top-level `events:[...]` without capturing per-iteration closure variables (e.g., via `data-pe-arg-*` or automatic promotion to a reactive/captured block).
- **Workaround Used:** Wrapped `allUsers := lyn.State(core.Default().ListBankUsers())` in `Login.lyng` so the `lyn.Map` renders as a dynamic block where `(u) => ...` is lexically bound in JS.
- **Recommended Fix:** Either (a) detect loop-variable capture inside static `lyn.Map` event handlers and emit a compiler error suggesting `lyn.State(...)`, or (b) serialize captured loop-iteration arguments onto each rendered element (e.g. `data-pe-args='[...]'`) and unpack them in the event dispatcher.

---

### F1-05 — `//lyn:route POST` Endpoints with Cross-Package Struct Params Fail `go build` (`lyn check` Passes!)
- **Severity:** P0 Critical
- **Location:** `src/compiler/project.go:640-670` (`lyn_app_gen.go` generator)
- **Reproduction:**
  1. Declare `//lyn:route POST /api/v1/transfers` on `func CreateTransferAPI(ctx context.Context, body core.TransferInput)` in `ui/api/endpoints.lyng`.
  2. Run `lyn check --format=json` → returns `{"ok": true, "errors": null}`!
  3. Run `go build -overlay=.lyn-cache/overlay.json .` → fails with:
     `./.lyn-cache/gen/lyn_app_gen.go:160:11: undefined: core`
- **Root Cause:** `project.go` copies the raw parameter type string `core.TransferInput` into `lyn_app_gen.go` (`package main`) without collecting or importing `"bank/core"` into `lyn_app_gen.go`'s import block.
- **Workaround Used:** Changed `POST /api/v1/tokens` and `POST /api/v1/transfers` to flat scalar parameters (`email string, password string`, etc.) and constructed the typed struct inside the endpoint function.
- **Recommended Fix:** Resolve any package-qualified parameter types on endpoints against the defining `.lyng` file's imports and emit aliased imports in `lyn_app_gen.go` (or generate the endpoint wrapper inside the defining package's `*_lyn.go` where the import already exists!).

---

### F1-06 — `ServeEndpoint` Drains `r.Body` (Breaking `validate.DecodeAndValidate`) & Wraps Struct Params
- **Severity:** P1 High
- **Locations:** `lyn/routing.go:401` (`ServeEndpoint`) and `src/compiler/project.go:645-660`
- **Details:**
  1. `ServeEndpoint` reads `body, err = io.ReadAll(io.LimitReader(r.Body, DefaultMaxRPCBodyBytes))` without restoring `r.Body = io.NopCloser(bytes.NewReader(body))`. Any endpoint calling `validate.DecodeAndValidate[T](lyn.Request(ctx))` reads `io.EOF` and returns HTTP 400!
  2. For `func Create(ctx context.Context, req CreateOrder)` on `POST /api/orders`, `lyn_app_gen.go` unmarshals into `bodyMap map[string]json.RawMessage` and reads `bodyMap["req"]`, requiring callers to send `{"req": {"email": "..."}}` instead of standard flat REST JSON `{"email": "..."}`.
- **Recommended Fix:**
  1. Restore `r.Body = io.NopCloser(bytes.NewReader(body))` in `ServeEndpoint` after reading `body`.
  2. When a `POST|PUT|PATCH` endpoint has a single non-path, non-`context.Context` struct parameter, unmarshal `body` directly into that struct (rather than expecting a nested wrapper key).

---

### F1-07 — `src/auth` Session Memory Leak, Duplicate `Set-Cookie`, Concurrency & Global Impersonation
- **Severity:** P1 High
- **Locations:** `src/auth/session.go:50-93`, `src/auth/auth.go:146-190, 224-243`
- **Details:**
  1. **Unbounded memory leak:** `auth.Manager.User(r)` calls `m.Sessions.Get(nil, r)`. When `r` has no cookie, `SessionStore.Get` STILL allocates a new `*Session` and inserts it into `s.sessions[sess.ID]` even though `w == nil` (no cookie is sent to the client), and expired sessions are never evicted. Every anonymous page load or health check permanently leaks a session entry in RAM.
  2. **Duplicate `Set-Cookie`:** `Login(w, r, u)` calls `Get(w, r)` (writes `Set-Cookie: lyn_session=<id1>`) and immediately calls `Regenerate(w, sess)` (writes a second `Set-Cookie: lyn_session=<id2>` on the same response).
  3. **Map race risk:** `Session.Values` is read/written in `Login`/`User` outside `SessionStore.mu` without a per-session lock.
  4. **Process-global impersonation:** `Manager.impersonated` is a single global pointer — if a Branch Manager starts impersonating Alice, *every* concurrent user/tab on the server temporarily resolves as Alice.
- **Recommended Fix:**
  1. Add a read-only `SessionStore.Lookup(r)` (or skip creating/storing a session when `w == nil`). Add periodic/opportunistic expired-session cleanup.
  2. In `Login(w, r, u)`, call `Get(nil, r)` first (or rotate in one step) so only one `Set-Cookie` header is emitted.
  3. Guard `Session.Values` with a `sync.RWMutex` or accessor methods.
  4. Store impersonation state inside the manager's HTTP session (`sess.Values["impersonated_user_id"]`) with a fallback to the dev-only global override for Lyn Studio.

---

### F1-08 — Page Policy Enforcement Conflates 401/403/429 & Returns JSON on Browser Pages
- **Severity:** P1 High
- **Location:** `lyn/app.go:259-269`
- **Details:**
  - When a page has `//lyn:auth clerk redirect=/login`, if an **already-authenticated customer** requests `/clerk` (403 Forbidden), or if `//lyn:ratelimit` fires (429 Too Many Requests), `lyn/app.go` checks only `route.Auth != nil && route.Auth.Redirect != ""` and issues a `302 Found → /login` instead of distinguishing 401 (unauthenticated → redirect) from 403 (forbidden) and 429 (rate-limited).
  - Conversely, when `Redirect == ""`, `writeEndpointError` returns `Content-Type: application/json` (`{"error": "..."}`) on a browser `GET` page request instead of an HTML error view.
- **Recommended Fix:** Check the `*lyn.RpcError` status code: only redirect on `401 Unauthorized`; render a styled HTML 403/429 page (or call an `App.OnAuthError` hook) when `Accept` prefers `text/html`.

---

### F1-09 — `<select value={...}>` Initial SSR Mismatch Until First Client Re-Render
- **Severity:** P1 High
- **Locations:** `lyn/node.go` (`Element`) and `src/runtime/hydrate.js` / `blocks.js`
- **Reproduction:** Observed live in Chrome on `/accounts` (`Destination Account Number`, bound to `MCB-2001-CHK`) and `/clerk` (`Account Type`, bound to `savings`): on initial SSR load, the browser displays the first `<option>` (`MCB-1001-CHK` / `checking`), then snaps to the actual state value only after the first reactive patch!
- **Root Cause:** HTML `<select>` ignores `value="..."` attributes in raw HTML and only honors `selected` on child `<option>` elements. `lyn/node.go` already special-cases `<textarea value={...}>`, but does not propagate `<select value={...}>` to child `<option>` `selected` attributes during SSR or sync `.value` during initial client hydration.
- **Recommended Fix:** Special-case `<select value={v}>` in `lyn/node.go` (or sync bound `value` attrs on `<select>` elements during `hydrate()` in `src/runtime`).

---

### F1-10 — `service.RouteMiddleware` Cannot Propagate Verified `*service.Claims` to `ctx`
- **Severity:** P2 Medium
- **Location:** `src/service/auth.go:153-158` and `src/auth/auth.go:33` (`type RouteMiddleware func(w http.ResponseWriter, r *http.Request) error`)
- **Details:** `service.RouteMiddleware` verifies the HMAC token and discards the returned `*Claims` because `auth.RouteMiddleware` cannot replace `r` in the caller (`lyn/rpc.go`). Consequently `service.ClaimsFromContext(ctx)` always returns `(nil, false)` when guarded by `//lyn:middleware` rather than global `service.Middleware`.
- **Workaround Used:** Mounted `service.Middleware(secret, "meridian-bank")` directly on the `fraud-engine` HTTP handler.
- **Recommended Fix:** Either attach a mutable context carrier/claims slot in `lyn.WithHTTP` or allow `RouteMiddleware` to wrap/return `(*http.Request, error)` (or set a verified-claims pointer stored in `r.Context()`).

---

### F1-11 — No Idiomatic Client-Side RPC Error Handling in `.lyng` Event Handlers
- **Severity:** P2 Medium
- **Location:** `src/compiler/client_emitter.go` and `src/runtime/server.js`
- **Details:** Server RPC functions idiomatically return `(T, error)` (e.g., HTTP 422 `*validate.ValidationError` or HTTP 403 `*lyn.RpcError`). However, inside `.lyng` event handlers (`onClick={() => { dash = SubmitTransferRPC(...) }}`), there is no syntax to bind `(res, err)` or catch RPC errors in Go-style syntax — failed RPCs reject the JS promise without populating component error state (`errMsg`).
- **Recommended Fix:** Support Go two-value assignment `res, err := MyRPC(...)` in `.lyng` client event handlers (emitting `let res, err = null; try { res = await callServer(...); } catch (_e) { err = _e; }`), exposing `err.message`, `err.status`, and `err.data` (field validation errors)!

---

### F1-12 — Repeated Macro-Inlining of Derived Locals Inflates Generated JS
- **Severity:** P2 Medium
- **Location:** `src/compiler/client_emitter.go` / `src/compiler/js_emitter.go`
- **Observation:** In the built-in `ui/components/data_table.lyng` (60 lines of `.lyng`), derived locals (`q`, `filtered`, `totalPages`, `safePage`, `start`, `end`, `visible`) were macro-substituted into every event, text, attr, and block closure — repeating the entire `.filter(...).some(...)` pipeline **21 times** (~14 KB of duplicated JS for one small component).
- **Recommended Fix:** Emit shared derived reactive getters as helper functions on the registered component (or memoized per-render locals) instead of recursively substituting derived ASTs at every use site.

---

### F1-13 — Documentation Mismatches & Zero-Dependency `database/sql` Driver Gap
- **Severity:** P2 Medium
- **Details:**
  1. `docs/auth.md:78` shows `app.SetPolicyEnforcer(auth.Default)` — method does not exist (`app.Enforcer = auth.Default`). Also `auth.CORSOptions` struct fields (`AllowOrigins`, `AllowMethods`, `AllowHeaders`, `AllowCredentials`) are omitted.
  2. `docs/dev.md:34-37` shows `app.SetErrorPageHook(...)` (does not exist — field is `app.OnPanic`) and manual `mux.Handle("/_lyn/studio", ...)` (whereas `dev.NewStudio(".", app)` already assigns `app.Studio`, `app.OnRequest`, and `app.OnPanic`).
  3. `docs/cache.md:30` mentions `PutTagged` / `FlushTag` without their signatures (`FlushTag(tag string)` takes no `context.Context`, unlike `Store` methods).
  4. `docs/db.md:24` omits `db.QueryLogEntry` field names (`DurationMs`, not `Duration`).
  5. **Zero-dep SQL story:** `src/db`, `src/notify` (`"database"`), `src/queue` (`DatabaseDriver`), `src/cache` (`DatabaseStore`), and `src/workflow` (`DatabaseJournal`) all require a `database/sql` driver, which Go stdlib does not ship. For tutorials/examples/testing, `lyn-go` had to rely on custom mock drivers (we built `examples/bank/core/memdriver.go`). Shipping an optional built-in lightweight dev/test driver or documenting exact `modernc.org/sqlite` / `pgx` setup recipes in `docs/db.md` would remove significant onboarding friction.

---

### F1-14 — UI Kit `Modal` & `src/notify` Ergonomic Improvements
- **Severity:** P3 Low
- **Details:**
  1. `src/ui/components/Modal.lyng` only accepts `bodyText string` rather than `children lyn.Node`, preventing interactive forms (like our Clerk "Flag Suspicious Activity" dialog) from reusing the built-in `Modal`.
  2. `src/notify.Notification` accepts `HTML string` but not `Node lyn.Node`, whereas `src/mail.Message` supports `.SetNode(n lyn.Node)` directly. Adding `Node lyn.Node` to `notify.Notification` lets multi-channel notifications render `.lyng` email templates natively.
  3. Default `lyn.App` logs a browser `404` on `/favicon.ico` unless an app manually drops a favicon in `public/`.

---

## Backend Feature Coverage Matrix (`examples/bank`)

| Package | Integration in Meridian Core Bank | Result |
|---|---|---|
| `src/config` | `.env` loading + runtime policy threshold updates (`wire_limit`, `savings_apr`) | Smooth |
| `src/validate` | Struct-tag validation (`TransferInput`, `CashDeskInput`, `KYCSubmitInput`, `LoanApplyInput`, `BankPolicyInput`, `TokenRequestInput`) returning HTTP 422 | Smooth (except F1-06 `DecodeAndValidate`) |
| `src/auth` | PBKDF2-SHA256 passwords, `UserProvider`, sessions, HMAC Bearer tokens, RBAC gates (`customer`/`clerk`/`manager`), `//lyn:auth`, `//lyn:ratelimit`, `//lyn:middleware AuditTrail`, CORS, SecurityHeaders, Impersonation | Works; logged F1-07, F1-08, F1-13 |
| `src/db` | Embedded pure-Go SQL driver (`meridian_mem`), `Migrator` (`001_create_ledger_entries`, `002_create_audit_logs`), `Table().Insert`, `Tables`, `QueryLog`, Studio DB browser | Works with custom driver (F1-13) |
| `src/cache` | `cache.Remember` branch vault KPIs, `FlushTag("branch")` invalidation, `cache.Increment` 24h transfer velocity caps | Smooth (minor doc gap F1-13) |
| `src/storage` | `LocalDisk` KYC packets & CSV statements + `SignedURL` / `VerifySignedURL` (403 on tamper) | Smooth |
| `src/queue` | `GenerateStatementJob`, `SendReceiptEmailJob`, `ComplianceScreenJob`, background `Worker`, Dead-Letter simulation & `RetryFailed` | Smooth |
| `src/workflow` | Durable `wire_approval` (`reserve-funds` → `aml-screen` → `clerk_reviewed` → `manager_decided` → `settle-wire`) & `loan_origination` (`underwrite-credit` → `clerk_underwritten` → `manager_approved` → `disburse-loan`) | Smooth |
| `src/schedule` | `eod-savings-interest`, `reconcile-branch-vault`, `tick-sleeping-workflows` + Manager on-demand `RunDue` | Smooth |
| `src/mail` | `.lyng` `ReceiptEmailNode` rendered via `mail.New().SetNode(...)`, `SentHistory()` outbox inspector | Smooth |
| `src/notify` | Multi-channel dispatch (`database` → `_lyn_notifications`, `broadcast`, `mail`, `webhook`) | Smooth (F1-14 enhancement) |
| `src/events` | 7 typed domain events decoupling ledger mutations from cache, mail, compliance queue, notifications & SSE | Smooth |
| `src/broadcast` | Authorized private channels (`private-user.<id>`, `private-clerks`, `private-managers`) + live SSE `bank-feed` pill | Blocked by F1-01 inside `lyn.App`; works via outer mux |
| `src/trace` | `Configure`, `InstrumentAll()`, `Middleware()`, `HTTPClient`, explicit spans + Manager Trace Waterfall | Works, except F1-01 `statusCapture` |
| `src/service` | Live loopback `fraud-engine` RPC server (`fraud.ScoreTransfer`, `fraud.CheckSanctions`), HMAC auth, `AttachForwarder` | Works; logged F1-10 |
| `src/ui` | Semantic Z-Index layers (`sticky`, `overlay`, `modal`, `toast`), `ZIndexCSSVars()`, `lyn ui:add Modal` & `DataTable` | Works; uncovered F1-02, F1-12, F1-14 |
| `src/dev` | Lyn Studio (`/_lyn/studio`, DB tables, Migrator, Profiler, PanicHook) | Smooth |
| `src/lyntest` | Feature HTTP/RPC assertions in `app_test.go` | Smooth |

---

## Prioritized Backlog for Iteration 2

1. **[P0]** Fix `Flusher`/`Hijacker`/`Unwrap` forwarding in `lyn/app.go` (`statusRecorder`) and `src/trace/trace.go` (`statusCapture`) — closes **F1-01**.
2. **[P0]** Fix `emitBrowserComponentDef` in `src/compiler/go_emitter.go` to slice the callee component's own `Unit` source/fset — closes **F1-02**.
3. **[P0]** Parse plain `.go` module packages in `ProjectSymbolTable` so `json:"..."` tags propagate to `.lyng` JS codegen — closes **F1-03**.
4. **[P0]** Handle or diagnose loop-variable captures inside static `lyn.Map` event handlers — closes **F1-04**.
5. **[P0]** Emit required package imports in `lyn_app_gen.go` for cross-package endpoint parameter types, unmarshal single struct params directly, and restore `r.Body` in `ServeEndpoint` — closes **F1-05** & **F1-06**.
6. **[P1]** Fix `SessionStore.Get(nil, r)` leak, duplicate `Set-Cookie`, session locking, and per-session impersonation in `src/auth` — closes **F1-07**.
7. **[P1]** Separate 401/403/429 handling on page routes in `lyn/app.go` and fix `<select value={...}>` SSR/hydration in `lyn/node.go` — closes **F1-08** & **F1-09**.
8. **[P2]** Add Go-style `res, err := MyRPC(...)` error handling in client event handlers, deduplicate derived reactive locals, fix `service.RouteMiddleware` claims propagation, and update `docs/*.md` — closes **F1-10** through **F1-14**.
