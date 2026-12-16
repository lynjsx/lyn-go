# Lyn-Go Framework Feedback Report #2

- **Date:** 2026-12-16
- **Scope:** Test coverage, security hardening and edge cases across the whole framework (`lyn`, `src/*`, `cmd/lyn`), plus a re-check of every Feedback #1 item.
- **Method:** Five parallel audits: HTTP runtime; auth, service mesh and storage; Studio, live and broadcast; compiler and browser runtime; data, jobs and mail. Each finding marked **CONFIRMED** was reproduced by running code in a scratch copy of the repo (Go tests, raw HTTP requests, or a compile, render, jsdom hydrate and click harness for `.lyng`). **PLAUSIBLE** means it was found by reading the code.
- **Baseline before this iteration:**
  - `go build ./...`, `go vet ./...`: clean.
  - `go test ./...` and `go test -race ./...`: **PASS** (25 packages).
  - Statement coverage: 98.3–100% per package (`lyn` 99.3%, `src/compiler` 98.7%, `src/auth` 99.3%).
  - `lyn check` / `lyn build` / `go test` on `examples/site`, `examples/bank`, `examples/coop`: **PASS**.

---

## Executive Summary

Coverage is already about 99%, so line coverage is not the problem. The suite tests the happy path of each package very thoroughly. It does not test hostile input, concurrency, or the seams between packages. Every serious finding below sits in one of those three places:

- **Hostile input:** open redirects, `javascript:` URLs, header injection, SSRF, S3 sub-resource injection, double URL-decoding, unknown validation rules.
- **Concurrency:** queue double-claims, workflow steps running twice, interleaved WebSocket frames, live read-tracking crossing requests, non-atomic cache counters.
- **Seams:** OAuth state tokens accepted as bearer tokens; split-service workers that never verify the gateway's signature; Studio reachable through `lyn serve`'s own proxy and through app-wide CORS; the dev panic page served in production.

**Feedback #1:** 10 of 14 items were fixed during Iteration 1, and their fixes hold up under re-audit. Three were still open: F1-11 (Go-style RPC errors in handlers), F1-12 (derived values inlined repeatedly) and F1-14 (Modal children, `notify` node). F1-05 had two small gaps left. All four are closed in Iteration 2.

**Iteration 2 result:** all 82 findings are fixed, and the five documented limits were closed in a follow-up (see *Known limits, closed in the follow-up*). Every package passes `go test -race`, and all three examples pass `lyn check`, `lyn build` and `go test -race`.

## Feedback #1 status (re-verified)

| ID | Status at start of Iteration 2 | Notes |
|---|---|---|
| F1-01 Flusher/Hijacker stripped | **Fixed** | `statusRecorder` and `statusCapture` forward `Flush`, `Hijack` and `Unwrap`; tested through `http.NewResponseController`. |
| F1-02 cross-file component slicing | **Fixed** | `emitBrowserComponentDef` slices `comp.Unit`. |
| F1-03 json tags of plain `.go` structs | **Fixed, but see F2-50** | Plain `.go` structs are parsed. Fields are mapped by bare name across the whole project, which causes a new bug. |
| F1-04 static `lyn.Map` loop variables | **Fixed (diagnostic), but see F2-48** | It is a compile error only when the loop variable is captured. Handlers that don't capture it are still broken. |
| F1-05 cross-package endpoint params | **Mostly fixed** | Generic types and duplicate import aliases still fail to build (F2-58). |
| F1-06 body drained; struct wrapper | **Fixed** | The body is restored and flat JSON is accepted. One edge case remains (F2-58). |
| F1-07 session leak, Set-Cookie, locking, impersonation | **Fixed in `src/auth`** | Studio still calls the process-global `Impersonate` (F2-27). |
| F1-08 401/403/429 conflated | **Fixed** | Only 401 redirects. |
| F1-09 `<select value>` SSR | **Fixed** | `markSelectOptions`. |
| F1-10 service claims in ctx | **Fixed** | `reqClaims` carrier. |
| F1-11 `res, err := RPC()` in handlers | **Fixed in Iteration 2** | It was a syntax error; now compiles to try/catch (F2-59). |
| F1-12 derived locals macro-inlined | **Fixed in Iteration 2** | One memoised derive pass per state change; DataTable JS 8932 → 2246 bytes (F2-60). |
| F1-13 docs / SQL driver | **Fixed** | The phantom methods were removed from the docs. |
| F1-14 Modal children; `notify` node | **Fixed in Iteration 2** | Modal takes children; `notify.Notification.Node` (F2-61). |

---

## Findings

Severity: **P0** exploitable remotely with serious impact; **P1** security bug or data loss under realistic conditions; **P2** a real defect with limited reach; **P3** hardening and edge cases.

### A. HTTP runtime (`lyn/`)

| ID | Sev | Finding | Location | Evidence |
|---|---|---|---|---|
| F2-01 | P1 | **Open redirect via trailing-slash canonicalisation.** Raw `GET //evil.com/` returns `308 Location: //evil.com`. `GET /\evil.com/` returns `Location: /\evil.com`, which browsers treat as `//evil.com`. | `lyn/app.go` trailing-slash redirect | CONFIRMED |
| F2-02 | P1 | **Dev panic page served in production.** `App` calls `OnPanic` whatever the Debug/Hot setting, and `dev.NewStudio` always installs `PanicHook`. A remote client gets the panic message, the goroutine stack, request headers and the SQL log. JSON callers get `{"error":"<panic text>"}`. | `lyn/app.go` recover; `src/dev/errorpage.go` | CONFIRMED |
| F2-03 | P1 | **Multipart uploads are unbounded and read fully into RAM.** No `MaxBytesReader`, and `io.ReadAll` per file. Any POST endpoint, including unauthenticated ones, accepts multipart. An 80 MiB request was accepted. | `lyn/routing.go`, `lyn/upload.go` | CONFIRMED |
| F2-04 | P2 | **Endpoints have no cross-site protection,** unlike `/_lyn/rpc`. An empty or multipart Content-Type with `Sec-Fetch-Site: cross-site` is processed. SameSite=Lax limits the damage but does not stop same-site subdomains. | `lyn/routing.go` ServeEndpoint | CONFIRMED |
| F2-05 | P2 | **Path params are URL-decoded twice.** `/files/a/..%252F..%252F.env` gives `name=../../.env`. | `lyn/routing.go` (PathUnescape of an already-decoded path) | CONFIRMED |
| F2-06 | P2 | **A page and a POST endpoint on the same path:** `GET` returns 405 instead of the page. | `lyn/app.go` dispatch | CONFIRMED |
| F2-07 | P2 | **`javascript:` URLs are rendered unchanged** in `href`, `src` and `action` by the SSR renderer and the browser attribute patcher, and are accepted by `Navigate` and `PageRedirect`. Any user-controlled link is stored XSS. | `lyn/node.go` writeAttr; `src/runtime/lyn.js` applyAttr, navigate | CONFIRMED |
| F2-08 | P2 | **The RPC Fallback (mesh forwarder) runs before Guard and Enforcer,** so unknown function names are forwarded with the gateway's signed token without any policy running. | `lyn/rpc.go` | PLAUSIBLE |
| F2-09 | P3 | **JSON endpoint bodies are silently truncated at 1 MiB.** There is no 413, and a valid body can turn into a different valid value. | `lyn/routing.go` | CONFIRMED |
| F2-10 | P3 | **Upload filename sanitising is incomplete:** `..`, `.` and backslash paths such as `..\..\win.ini` get through. | `lyn/upload.go` | CONFIRMED |
| F2-11 | P3 | **`HEAD` on a GET endpoint returns 405.** | `lyn/routing.go` | CONFIRMED |
| F2-12 | P3 | **Data race:** `Server.Enforcer` is assigned lazily on every RPC request. | `lyn/app.go` | CONFIRMED (`-race`) |
| F2-13 | P3 | **`lyn.Substr(s, 1, MaxInt)` panics** because `start+length` overflows. | `lyn/node.go` | CONFIRMED |
| F2-14 | P3 | **Internal error strings are echoed to clients** from endpoint and upload errors, for example `json: cannot unmarshal … Go struct field TransferInput.amount`. | `lyn/routing.go` | CONFIRMED |
| F2-15 | P3 | **`<style>` and `<script>` text children are HTML-escaped on the server** (`>` becomes `&gt;`, which breaks CSS), while the browser inserts the raw text. | `lyn/node.go` | CONFIRMED |
| F2-16 | P3 | **Seeded-call cache keys differ between Go and JS.** Go `json.Marshal` escapes `<>&`, so those args trigger a redundant RPC on hydration. | `lyn/component.go`, `src/runtime/server.js` | PLAUSIBLE |

### B. Auth, service mesh, storage, validation, config

| ID | Sev | Finding | Location | Evidence |
|---|---|---|---|---|
| F2-17 | **P0** | **An OAuth state cookie is accepted as a bearer token.** When `TokenSecret` is set to APP_KEY, as the docs recommend, anyone can take their own `_lyn_oauth_state` cookie and send it as `Authorization: Bearer`. `User()` returns `{ID:""}` and `Enforce(Required)` passes. Bearer tokens, OAuth state and live hub tokens all share one MAC format with no type field and no domain separation. | `src/auth/auth.go`, `src/auth/oauth.go`, `src/live/live.go` | CONFIRMED |
| F2-18 | **P0** | **Isolated split-service workers never verify service tokens.** With `LYN_SERVICE=billing` and `INTERNAL_SERVICE_KEY` set, an unsigned `POST {"fn":"billing/refundAll"}` returns 200. User identity is not forwarded either, so `//lyn:auth` RPCs return 401 on workers. The mesh forwarder also echoes `dial tcp 10.0.0.11:8081 …` to browsers. | `src/service/mesh.go` BootFromEnv, forwarder | CONFIRMED |
| F2-19 | P1 | **OAuth email verification is ignored.** Google's `email_verified` is not read. GitHub falls back to an unverified email. Microsoft's `mail`/UPN can be controlled by the tenant ("nOAuth"). `OAuthUser` has no `EmailVerified`, and the docs log users in with an unprefixed provider ID that can collide with local IDs. | `src/auth/oauth.go`, USERGUIDE | PLAUSIBLE |
| F2-20 | P2 | **Session and bearer users are never re-checked against the Provider.** A demoted admin keeps the admin role; a bearer token for a deleted user falls back to the role embedded in the token. There is no way to revoke tokens. | `src/auth/auth.go` | CONFIRMED |
| F2-21 | P2 | **CORS with credentials reflects any origin** (`ACAO: https://evil.example` together with `ACAC: true`). `Vary: Origin` is only sometimes added. Every OPTIONS request is short-circuited. | `src/auth/middleware.go` | CONFIRMED |
| F2-22 | P2 | **Storage normalises `..` instead of rejecting it.** `Get("users/u1/../u2/secret.txt")` returns u2's file, which bypasses key-prefix tenant isolation. | `src/storage/storage.go` | CONFIRMED |
| F2-23 | P2 | **S3 keys are not URI-encoded.** `Put("me.png?acl")` sets the object ACL, `Get("?list-type=2")` lists the bucket, `Delete("x#y")` deletes `x`, and presigned URLs get a double `?`. | `src/storage/s3.go` | CONFIRMED |
| F2-24 | P2 | **Validation fails open:** <br>• Unknown rules (including typos) are ignored. <br>• Wildcard rules are skipped on map parents. <br>• `numeric\|max:100` measures string length. <br>• `min`/`max` read 0 for `uint`/`int8`–`int32`/`float32`. <br>• `Struct()` does not recurse into embedded or nested structs. <br>• Tags like `in=a,b,c` are broken. <br>• Whitespace-only values skip every rule. | `src/validate` | CONFIRMED |
| F2-25 | P2 | **The rate-limiter windows map grows forever,** and there is no trusted-proxy support, so behind a proxy every user shares one bucket. | `src/auth/ratelimit.go` | CONFIRMED |
| F2-26 | P2 | **The session cookie has no `Secure` flag by default.** | `src/auth/session.go` | CONFIRMED |
| F2-27 | P2 | **Studio impersonation is still process-global.** After `impersonation/start`, *every* client resolves as the impersonated user, including bearer-token API calls. | `src/dev/studio.go` → `auth.Manager.Impersonate` | CONFIRMED |
| F2-28 | P2 | **`config.MaskedEnv` shows `DB_PASS`, `SMTP_PASS`, `STRIPE_SK` and the passwords inside `DATABASE_URL`** in Studio. | `src/config/config.go` | CONFIRMED |
| F2-29 | P3 | **`.env` parsing:** <br>• Single-quoted values are still expanded. <br>• An unterminated quote swallows later lines. <br>• `${VAR}` ignores the OS env override. | `src/config` | CONFIRMED |
| F2-30 | P3 | **`storage.SignedURL`:** keys are not escaped (`?` breaks verification), and the signature is not bound to the disk or method. | `src/storage` | CONFIRMED |
| F2-31 | P3 | **Service tokens are bound only to `svc`/`exp`.** There is no audience or function claim, and `X-Lyn-Hops` is unsigned. | `src/service/auth.go` | PLAUSIBLE |
| F2-32 | P3 | **Weak defaults:** <br>• PBKDF2 uses 210k iterations, below OWASP's 600k. <br>• `VerifyPassword` has no upper bound on iterations, a DoS risk. <br>• `SecurityHeaders` sends no CSP and no HSTS. <br>• There is an O(n) prune under the global lock on every new session. <br>• `cleanKey` rejects `..hidden`. | `src/auth`, `src/storage` | CONFIRMED |

### C. Studio, live, broadcast, LSP, CLI

| ID | Sev | Finding | Location | Evidence |
|---|---|---|---|---|
| F2-33 | P1 | **Studio has no Host allow-list.** DNS rebinding gets full Studio access: DB rows and queries, migrations, impersonation. `verifyMutate` only checks Origin == Host. | `src/dev/studio.go` | CONFIRMED |
| F2-34 | P1 | **The loopback guard is defeated behind `lyn serve --host 0.0.0.0` or any reverse proxy on the same host,** because the child app sees `RemoteAddr=127.0.0.1`. | `src/dev/studio.go`, `devserver.go` | CONFIRMED |
| F2-35 | P1 | **An app-wide `auth.CORS("*")` also applies to Studio,** so any website can read Studio JSON with `fetch`. `examples/bank` is configured this way. | `lyn/app.go` middleware order, `src/dev` | CONFIRMED |
| F2-36 | P1 | **`NewStudio` and `PanicHook` have no production or loopback gate.** `examples/bank` mounts Studio unconditionally. | `src/dev/studio.go`, `errorpage.go` | CONFIRMED |
| F2-37 | P1 | **Cross-site WebSocket hijacking.** The upgrade does not check Origin; the victim's cookie passes the Authorizer, so another site can read private channels. | `src/broadcast/broadcast.go` | CONFIRMED |
| F2-38 | P2 | **WebSocket frames are interleaved** by the reader (pong/close) and writer goroutines, which corrupts the stream (4/4 runs). There are no write deadlines. | `src/broadcast/broadcast.go` | CONFIRMED |
| F2-39 | P2 | **`live()` read tracking crosses requests.** A derived context falls back to the *last* tracker, so request A's channels are recorded on request B. | `src/live/live.go` | CONFIRMED |
| F2-40 | P2 | **The Studio SQL runner's "read-only" check is a prefix test:** `PRAGMA writable_schema=1`, `SELECT … INTO` and `SELECT 1; DROP TABLE` all pass. | `src/dev/studio.go` | PLAUSIBLE |
| F2-41 | P2 | **`RedisTransport.Publish` is not atomic** (INCR then ZADD), so a poller can skip an id and lose the event. | `src/broadcast/redis_transport.go` | PLAUSIBLE |
| F2-42 | P2 | **CLI scaffolding silently overwrites files and allows path traversal:** `lyn new` over an existing directory, and `make:model ../../x`. | `src/cli/scaffold.go` | CONFIRMED |
| F2-43 | P3 | **The LSP crashes on a huge `Content-Length`,** and on compiler panics from half-typed buffers. There is no recover. | `src/lsp` | CONFIRMED |
| F2-44 | P3 | **The WebSocket parser accepts unmasked client frames,** oversized and fragmented control frames, and RSV bits. | `src/broadcast` | CONFIRMED |
| F2-45 | P3 | **`RedactHeaders` misses `Proxy-Authorization`,** and sensitive query parameters are shown in the profiler and panic page. | `src/dev/profiler.go` | CONFIRMED |
| F2-46 | P3 | **Hot reload never deletes old `lyn-dev-app-*` binaries,** about 20 MB per save. | `src/dev/devserver.go` | CONFIRMED |
| F2-47 | P3 | **No connection caps on SSE, WebSocket or HMR; `chCursor` grows forever; live SSE loses events when a subscriber's buffer overflows.** | `src/broadcast`, `src/live` | PLAUSIBLE |

### D. Compiler, browser runtime, UI kit

| ID | Sev | Finding | Location | Evidence |
|---|---|---|---|---|
| F2-48 | P1 | **Handlers and reactive text inside a non-reactive `lyn.Map` work only on the last item.** Every item shares one `data-pe-e` and text slot. | `go_emitter.go`, `lyn.js` | CONFIRMED |
| F2-49 | P1 | **A Go `var` in a handler compiles to invalid JS** (`{var;s;int;…}`), and the `SyntaxError` breaks *every* island on the page. | `client_parser.go` | CONFIRMED |
| F2-50 | P1 | **JSON-tag mapping is resolved by bare field name across the whole project.** Adding an unrelated struct with an untagged `ID` turns `t.id` into `t.ID` (undefined), so list keys and deletes break. Loop variables named `e`/`ev`/`event`/`el` are never mapped. | `client_emitter.go`, `project.go` | CONFIRMED |
| F2-51 | P1 | **A derived local that is assigned under a condition is frozen at its SSR value.** This breaks the built-in `Pagination` ("Showing 1–10 of 95" never changes). | `analyzer.go` | CONFIRMED |
| F2-52 | P2 | **Inlined derived expressions are captured by closure parameters of the same name** (`count*2` becomes NaN). | `client_emitter.go` | CONFIRMED |
| F2-53 | P2 | **A reactive child that is a helper call returning `lyn.Node`** (`{Badge(count)}`) renders escaped markup on the server and throws `ReferenceError` in the browser. | `go_emitter.go` | CONFIRMED |
| F2-54 | P2 | **Integer division uses JS semantics** (`7/2` gives 3.5 in the browser and 3 on the server). | `client_emitter.go` | CONFIRMED |
| F2-55 | P2 | **`int64` values above 2^53 lose precision** in island state and props, and therefore in RPC arguments (the wrong record ID). | runtime, `lyn` RPC decode | CONFIRMED |
| F2-56 | P2 | **An RPC call inside a synchronous callback** (`lyn.Filter(…, func(x) bool { return Check(x) })`) compiles to an async predicate, which is always truthy. | `client_emitter.go` | CONFIRMED |
| F2-57 | P2 | **The compiler panics on a body-less `func Ext() lyn.Node`.** This was the only panic found in 40k fuzz iterations; it also takes down the LSP and dev server. | `go_emitter.go` | CONFIRMED |
| F2-58 | P3 | **Leftover F1-05/F1-06 gaps:** generic endpoint param types are not import-rewritten; a duplicate import alias is dropped; the struct-wrapper unwrap edge case. String indexing gives a byte on the server and a character in the browser. DataTable with `pageSize=5` leaves the per-page select blank. | `project.go`, emitters, `src/ui` | CONFIRMED |
| F2-59 | P2 | **F1-11 still open:** `res, err := Save(x)` in a handler is a syntax error. | `client_parser.go` | CONFIRMED |
| F2-60 | P2 | **F1-12 still open:** the DataTable `filter().some()` pipeline is emitted 17 times, about 14 passes over all rows per state change. | `client_emitter.go` | CONFIRMED |
| F2-61 | P3 | **F1-14 still open:** `Modal(triggerLabel, title, bodyText string)` takes no children; `notify.Notification` has no `Node`. | `src/ui`, `src/notify` | CONFIRMED |

### E. Data, jobs, mail, notify, trace

| ID | Sev | Finding | Location | Evidence |
|---|---|---|---|---|
| F2-62 | P1 | **A panic inside `Transaction` never rolls back.** The leaked `BEGIN IMMEDIATE`/`*sql.Tx` makes the uncommitted row visible and wedges the pool. | `src/db/db.go` | CONFIRMED |
| F2-63 | P1 | **A transaction context is reused by any `Connection`,** so writes meant for DB B land in, and commit with, DB A. | `src/db/db.go` executor | CONFIRMED |
| F2-64 | P1 | **Queue jobs are deleted before they run (at-most-once delivery).** A crash or deploy mid-job loses the job. A handler panic is unrecovered and kills the worker. Push and Fail errors are discarded. | `src/queue` | CONFIRMED |
| F2-65 | P1 | **Two workers can claim the same job** (SELECT then DELETE, no RowsAffected check). | `src/queue/db_driver.go` | PLAUSIBLE (Postgres/MySQL) |
| F2-66 | P1 | **Workflow steps run twice under concurrent Signal, Resume or Tick** (the `charge` step ran 2×). Last-writer-wins SaveRun can drop events. | `src/workflow` | CONFIRMED |
| F2-67 | P1 | **Notify webhooks allow SSRF.** Loopback, private and metadata IPs are reachable, redirects are followed, and there is no timeout with a nil client. The bank example stores webhook URLs per user. | `src/notify` | CONFIRMED |
| F2-68 | P2 | **Mail header injection** through CR/LF in Subject, ReplyTo and Headers. Notification titles flow into Subject. | `src/mail` | CONFIRMED |
| F2-69 | P2 | **SMTP ignores ctx and has no timeouts,** so a hung server blocks queue workers forever. There is no RequireTLS or implicit-TLS option. | `src/mail` | CONFIRMED |
| F2-70 | P2 | **Retry backoff `1<<(n-1)` seconds overflows.** At attempt 35 it goes negative and causes a hot retry loop. | `src/queue` | CONFIRMED |
| F2-71 | P2 | **Cache counters:** <br>• Memory `Increment` drops the TTL. <br>• DB `Increment` is non-atomic (20 concurrent increments end at 2), so the bank velocity limit can be bypassed. <br>• DB `Put` is Delete+Insert. | `src/cache` | CONFIRMED |
| F2-72 | P2 | **Redis `Flush` runs `FLUSHDB` and ignores `Prefix`,** wiping sessions and queues that share the database. | `src/cache/redis_store.go` | PLAUSIBLE |
| F2-73 | P2 | **The memory cache is unbounded and tag sets are never pruned.** `Get` has an expire-and-delete race. | `src/cache` | PLAUSIBLE / CONFIRMED |
| F2-74 | P2 | **Scheduler:** <br>• `DailyAt("0930")` runs every minute. <br>• One slow task blocks the others. <br>• On DST days tasks run twice or are skipped. <br>• Day-of-month and day-of-week are ANDed. <br>• Day-of-week `7` never matches. <br>• There is no overlap lock. | `src/schedule` | CONFIRMED |
| F2-75 | P2 | **The migrator splits on every `;`,** which breaks string literals, triggers and `$$` bodies. There is no migration lock. | `src/db/migrator.go` | CONFIRMED |
| F2-76 | P2 | **The query log keeps plaintext bound values,** passwords included, in production. `OnQuery` is a single slot, so trace and Studio overwrite each other. | `src/db/db.go` | CONFIRMED |
| F2-77 | P2 | **Trace exports `url.full` with userinfo and query** (`api_key=…`). One goroutine and POST per span, with no batching. | `src/trace` | CONFIRMED |
| F2-78 | P2 | **`Repo` allows mass assignment by default:** an empty `Fillable` lets `is_admin` and `id` through. | `src/db/model.go` | PLAUSIBLE |
| F2-79 | P3 | **Workflow `Signal` on a completed or failed run re-executes the body.** `DatabaseJournal.SaveRun` is Delete+Insert with no transaction. | `src/workflow` | CONFIRMED |
| F2-80 | P3 | **Queue retry issues:** <br>• `RetryFailed` drops MaxTries, priority and unique_key. <br>• Overflow payloads have a 24h TTL. <br>• The progress map is unbounded. <br>• DB `PushUnique` is racy. | `src/queue` | PLAUSIBLE |
| F2-81 | P3 | **Mail MIME:** the multipart boundary is fixed, so user HTML can forge parts. There is no CRLF or 998-byte line handling. | `src/mail` | CONFIRMED |
| F2-82 | P3 | **Unrecovered panics in `events.DispatchAsync` and scheduler goroutines** crash the process. | `src/events`, `src/schedule` | PLAUSIBLE |

---

## Areas checked and found sound

- **RPC CSRF:** POST plus JSON plus `X-Lyn-Rpc` plus `Sec-Fetch-Site`/Origin checks.
- **RPC body and input handling:** body limit returns 413; batch cap; argument count and type checks.
- **Escaping:** island state JSON in `<script>`; SSR text and attribute escaping; JSX spread is rejected.
- **Public file serving:** blocks `..`.
- **Rate-limit key:** uses `RemoteAddr`, not the spoofable `X-Forwarded-For`.
- **Sessions:** 256-bit IDs; CSRF tokens compared in constant time; single Set-Cookie on login; the session-leak fix holds.
- **Password and token checks:** constant-time comparisons; dummy hash on unknown users; `exp` enforced.
- **OAuth:** PKCE S256; state bound to the provider.
- **Service tokens:** the MAC is domain-separated with `lyn-svc.`.
- **`LocalDisk.resolve`:** blocks escapes from the storage root.
- **Live:** channel authorization is deny-by-default; SSE framing is all JSON.
- **SQL builder:** identifier quoting; operator and direction whitelists; placeholder numbering across dialects.
- **Decoding:** typed job and workflow decoding (no arbitrary types).
- **Trace:** does not export request headers or SQL args.
- **Compiler:** string escaping in generated JS; 20k-deep nesting; keyed-list operations.
- **Race detector:** clean on the existing suite.

---

## Iteration 2 fix status

All findings were fixed by five agents, each owning separate packages, then integrated and verified together. Every fix has a regression test. Where the test uses only APIs that already existed, it was run against the original code and failed there; tests of new APIs were checked against jsdom or HTTP reproductions instead.

### Verification after the fixes

- `go build ./...`, `go vet ./...`, `gofmt -l`: clean. `go.mod` still has zero dependencies.
- `go test -race -count=1 ./...`: **PASS** (25 packages).
- Coverage: `cmd/lyn` 100, `lyn` 99.5, auth 99.4, broadcast 100, cache 100, cli 99.2, compiler 99.1 (98.7 before Iteration 2), config 100, db 99.2, dev 98.4, events 100, live 98.6, lsp 98.8, lyntest 99.0, mail 99.8, notify 100, queue 100, runtime 100, schedule 100, service 99.5, storage 99.1, trace 99.7, ui 98.5, validate 100, workflow 100.
- `examples/site`, `examples/bank`, `examples/coop`: `lyn check` reports 0 problems, `lyn build` succeeds, and `go vet` passes. `go test -race` passes, including three consecutive clean runs of bank.

### Fixes by area

| Area | IDs | Status | How |
|---|---|---|---|
| HTTP runtime | F2-01–F2-16 | Fixed (F2-03, F2-16 partial) | • Redirect targets are built from the cleaned escaped path. <br>• `OnPanic` only runs in Debug/Hot; otherwise a generic 500. <br>• `App.MaxUploadBytes` (32 MiB) returns 413, multipart is parsed lazily, and at most 8 MiB is held in memory. <br>• Endpoint cross-site checks, configurable via `App.TrustedOrigins`. <br>• Path params decoded once. <br>• A page answers GET/HEAD when only a POST endpoint shares its path. <br>• `lyn.SafeURL`/`TrustedURL` with `about:invalid#lyn-unsafe-url`. <br>• Guard and Enforcer run before Fallback. <br>• 413 instead of truncation. <br>• Filename sanitising. <br>• HEAD support. <br>• Race-free enforcer. <br>• `Substr` overflow fixed. <br>• `lyn.InvalidBodyError`. <br>• Raw-text `<style>`/`<script>`. <br>• Unescaped seed keys. <br>• `DecodeArg` accepts integer strings. |
| Auth / service / storage / validate / config | F2-17–F2-32 | Fixed | • Domain-separated, `typ`-tagged MACs for bearer tokens, OAuth state and hub tokens; empty `sub` rejected. <br>• Isolated workers install `Mesh.GuardRegistry` (audience, fn and hop claims), fail closed without a key, and receive a forwarded signed user (`auth.SetIdentitySource`); generic 502. <br>• `OAuthUser.EmailVerified`/`Key()`/`OID`/`TenantID`. <br>• The Provider is re-checked per request, plus `RevokeUserTokens`/`RevocationStore`. <br>• CORS never sends a wildcard with credentials, and always sends `Vary: Origin`. <br>• Storage keys are rejected, not cleaned; S3 SigV4 per-segment encoding; `SignedURLFor` binds disk and method. <br>• Validation returns `RuleError` and recurses into structs; numeric min/max; wildcards on maps. <br>• Rate-limiter sweep and `MaxKeys`; `SetTrustedProxies`. <br>• `SecureMode` auto. <br>• `MaskCredentials`. <br>• `.env` quoting and precedence. <br>• 600k PBKDF2 with an iteration cap; `NeedsRehash`. <br>• CSP/HSTS in `SecurityHeaders`. <br>• Amortised session prune. |
| Studio / live / broadcast / LSP / CLI | F2-33–F2-47 | Fixed | • Studio: Host allow-list (`LYN_STUDIO_HOSTS`), real client from `lyn serve` via a per-process secret header, app CORS headers stripped, `X-Lyn-Studio` on every API call, off outside Hot/Debug unless `LYN_STUDIO=1`, local-only panic details, per-session impersonation, read-only SQL in a rolled-back read-only transaction. <br>• WebSocket: Origin check before auth, handshake validation, one mutex and a single Write per frame with deadlines, RFC 6455 frame rules. <br>• Live: `TrackReadsContext` (the LiveTracker hook now passes ctx). <br>• Atomic Redis `EVAL` publish. <br>• Scaffolding uses `O_EXCL` + `--force` (also `ui:add`/`ui:install`) and identifier validation. <br>• LSP 64 MiB cap and per-message recover; compiler panics become diagnostics in lsp, dev and cli. <br>• Header and URL redaction. <br>• Dev binary cleanup. <br>• `ConnLimiter` caps; SSE overflow refetch and `resync`. |
| Compiler / runtime / UI | F2-48–F2-61 | Fixed (F2-55 limit) | • Static `lyn.Map` with handlers or reactive slots is promoted to a reactive block, and the runtime binds every shared slot. <br>• Handler statements cover `var`/`const`/`switch`/multi-assign, with errors for unsupported ones. <br>• Field mapping by static type. <br>• Conditional derived locals go through one memoised derive pass. <br>• Node-returning calls render as blocks. <br>• Integer `/` truncates. <br>• int64 sent as exact strings with 64-bit math. <br>• Server calls in sync callbacks are a compile error. <br>• Body-less func gives a diagnostic, with recover at compiler entry points. <br>• Byte-wise string indexing. <br>• DataTable page size fixed. <br>• `res, err := RPC()`. <br>• Modal children and `//lyn:optional`. <br>• Generic and duplicate-alias endpoint imports. <br>• The wrapper unwrap is decided at compile time. <br>• New `docs/browser-code.md`. |
| Data / jobs / mail / notify / trace | F2-62–F2-82 | Fixed | • Transactions roll back on panic and are bound to their owning connection. <br>• Queue: at-least-once delivery with `reserved_at`/`reserved_by`, visibility timeout and heartbeat; atomic claim (200 jobs × 16 workers on real SQLite, each exactly once); recovered panics; capped jittered backoff. <br>• Workflow: per-run lease (`locked_until`, CAS), `ErrNotWaiting`, transactional SaveRun. <br>• `notify.SafeHTTPClient` (post-DNS IP checks, redirect re-validation, timeout, `AllowPrivateWebhooks`). <br>• Mail: header validation and RFC 2047; SMTP ctx, timeouts and `RequireTLS`/`ImplicitTLS`; random MIME boundaries and quoted-printable. <br>• Cache: atomic counters that keep their TTL, upsert `Put`, prefix-scoped Redis `Flush`, `SetMaxEntries`. <br>• Scheduler: spec validation (`Task.Err`), detached `Tick` with catch-up, Vixie DST/OR semantics, `OnOneServer`. <br>• `db.SplitSQL` and migration lock. <br>• Query args redacted (`LogBindings` to opt in), `AddQueryHook`. <br>• Trace: `RedactURL`, batch exporter (`Flush`/`Shutdown`). <br>• `Repo` Guarded/Unguarded with the PK always stripped. <br>• Recover in async events and scheduler tasks. |

### Known limits, closed in the follow-up

All five limits recorded at the end of Iteration 2 are now fixed.

- **F2-03, uploads held in memory:** a file over `App.UploadMemoryLimit` (default `lyn.DefaultUploadMemoryLimit`, 8 MiB per file; a negative value keeps every file on disk) is no longer read into RAM. It stays in the parser's temporary file with `Data == nil`, and the file is deleted when the request ends, including on errors and panics. New methods `Open`, `Bytes` and `SaveTo` read every upload, wherever it is stored. `Hash`, `Validate` and MIME detection never load the whole file. New `storage.PutStream` and the `StreamPutter` interface store a large upload without loading it. `LocalDisk` writes a temporary file and renames it into place. `S3Disk` hashes a seekable reader first so the request stays fully signed, and sends other readers with `UNSIGNED-PAYLOAD`. Tests: `lyn/upload_spool_test.go`, `lyn/upload_internal_test.go`, `src/storage/stream_internal_test.go`.
- **F2-16, seed cache key mismatches:** Go (`seedArgsKey`) and the browser (`server.js`) now build the same canonical key. Object keys are sorted byte-wise at every level: Go sorts map keys but keeps struct field order, and JavaScript lists integer-like keys first. Integers beyond ±2^53 are written as exact decimal strings and `-0` as `0`, and strings are escaped like `JSON.stringify`. `TestSeedArgsKeyMatchesBrowser` seeds Go keys into the real runtime in node and looks them up with the browser's values, also with object keys in a different order.
- **F2-48, `lyn.Map` assigned to a variable:** `rows := lyn.Map(...)` (also `MapIndexed`/`MapSlice`) declared at the top level and used once as `{rows}` is moved into the markup and compiles exactly like the inline form. It is not moved when that could change what Go computes: when `rows` is used twice or in Go code, or the slice it reads is assigned, changed in place, incremented, passed to a function, has a method called or its address taken before the markup. In those cases the existing diagnostic stays (`TestMapLocalInlinedIntoMarkup`).
- **F2-55, plain `int` beyond 2^53:** `int`, `uint` and `uintptr` now use the same exact 64-bit path as `int64`/`uint64`. That covers arithmetic, ordering, `x op= y`, `++`/`--`, unary minus, and `int(x)` conversions, where `go.intval` keeps big values as strings. Integer literals beyond ±2^53 compile to exact strings. Sized types (`int32`, `uint8`, ...) keep plain JS numbers (`TestPlainIntIs64BitInBrowser`, `TestSizedIntsStayNumbers`, `TestGoIntvalKeepsBigIntegers`).
- **F2-65, Postgres and MySQL never tested:** a new opt-in integration module, `integration/`, has its own `go.mod` so the root module stays dependency-free. It runs 13 tests against real servers, skipped unless `LYN_TEST_POSTGRES_DSN` or `LYN_TEST_MYSQL_DSN` is set. Tested: PostgreSQL 17.11 and MariaDB 12.3.3 (drivers pgx v5.12.0 and go-sql-driver/mysql v1.10.1), with 8 separate connection pools racing. They cover job claims (300 jobs, none claimed twice or lost), exactly-once processing, reservation expiry and redelivery, heartbeats, retry and dead-letter, workflow lease exclusivity and takeover, concurrent workflow engines, concurrent migrators, the migration lock, dialect SQL, schema upgrades, and concurrent `CreateTable` with indexes. The job claim itself was already correct, but the suite found four bugs, now fixed with unit tests:
  1. **Postgres:** concurrent `CREATE TABLE IF NOT EXISTS` fails for the losers with a catalog unique violation (23505), which broke the first start of the queue, the workflow journal and the migrator. The DDL is now retried once (`db.execDDL`).
  2. **MariaDB:** strict mode rejected the RFC 3339 `_lyn_migrations.ran_at`, so every migration failed. Non-SQLite databases now get UTC `YYYY-MM-DD HH:MM:SS`.
  3. **MariaDB:** MySQL reports *changed* rows, so a heartbeat in the same second as the claim reported `ErrReservationLost` by mistake. `Extend` now re-checks ownership when 0 rows are reported. Workers racing to create the unique index no longer log a misleading warning.
  4. **MySQL 8:** `CreateTable` with an index emitted `CREATE INDEX IF NOT EXISTS`, which only MariaDB accepts. MySQL now checks `information_schema.statistics` and runs a plain `CREATE INDEX`. Oracle MySQL 8 itself has not been run; the same path passes on MariaDB.
- **Coverage after the follow-up:** compiler 99.1%, ui 98.5%, `lyn` 99.6%, storage 99.2%, db 99.3%, runtime, queue and workflow 100%. The remaining compiler and ui gaps are file-system and JSON write failures and defensive branches that valid input can't reach. `src/mail` reads 99.5–99.8%: one of its two uncovered lines depends on whether an SMTP deadline fires before the context timer.

### Found while writing the coverage tests

- **Fixed:** a variadic `//lyn:route` endpoint parameter (`tags ...string`) generated invalid Go in `lyn_app_gen.go`. It is now a compile error that suggests `[]string` (`TestCI2EndpointVariadicParamRejected`).
- **Fixed (follow-up):** a variadic server function called from browser code (`func Sum(label string, xs ...int)`, then `Sum("t", 1, 2, 3)` in a handler) produced generated Go that failed to parse. The browser now sends the variadic arguments as one array (`["t",[1,2,3]]`; `xs...` passes the slice and no values send `[]`), and the wrapper decodes it into a slice, treating a missing argument as no values. Compiled browser helpers use the same shape. Covered by `TestVariadicServerFunctionCalls` and `TestVariadicBrowserHelpers`, and checked end to end through `/_lyn/rpc`.
- **Fixed (follow-up):** reassigning a local handler (`if n > 10 { h = g }`, or `h = g` in another handler or in markup) was silently ignored. It is now a compile error that suggests branching inside one handler. Identifiers are matched by their resolved Go object, so an inner `h := …` is not reported. An unconditional top-level `h = func() {…}` still replaces the handler, as in Go (`TestLocalHandlerReassignment`).
- **Fixed (follow-up):** browser code now supports `&`, `|`, `^`, `&^`, `<<`, `>>`, unary `^` and their compound assignments, plus the previously missing `%=`, all at Go's precedence. A new runtime helper, `__pe.go.bit`, follows the integer width of the operand's type: 64-bit `int`, wrap-around for sized types, arithmetic `>>`, exact int64 strings beyond 2^53, and a panic on a negative shift count (`TestBitwiseOperators`, `TestGoBitwiseHelper`).
- **Fixed (found during the end-to-end check):** a page parameter of a type the page wiring can't parse from the URL (`[]int`, structs) generated a `lyn_app_gen.go` that did not compile, while `lyn check` reported no problems. It is now a compile error (`TestPageParamTypeRejected`). Two older compiler tests used such pages only for convenience; their components moved out of `ui/pages`.

### Upgrade notes

- **Tokens and URLs:** existing bearer tokens, in-flight OAuth state cookies, signed storage URLs and live hub tokens stop verifying, because the formats are now domain-separated and bound to purpose.
- **Split mode:** workers need `INTERNAL_SERVICE_KEY`, and gateway and workers must be upgraded together.
- **Database queue:** jobs are delivered at least once, so make handlers idempotent. Existing tables gain columns automatically (`_lyn_jobs.reserved_at`/`reserved_by`, `_lyn_failed_jobs.priority`/`unique_key`/`attempts`/`max_tries`, `_lyn_workflow_runs.locked_until`/`locked_by`, new `_lyn_migration_lock`).
- **`Repo[T]`:** needs `Fillable`, `Guarded` or `Unguarded: true`.
- **Validation:** typos in rule names are now errors; nested structs and whitespace-only values are validated.
- **Studio:** off unless Hot/Debug or `LYN_STUDIO=1`. Only loopback hosts are accepted, and API calls need `X-Lyn-Studio: 1`. The panic page appears only in Hot/Debug.
- **Endpoints:** cross-site unsafe requests without `Authorization` get 403 (use `App.TrustedOrigins`). Bodies over the limits get 413.
- **WebSocket/SSE:** cross-origin pages must be listed in `Hub.AllowedOrigins` / `live.SetAllowedOrigins`.
- **Webhooks:** private addresses are blocked unless `AllowPrivateWebhooks`.
- **Schedule:** malformed times disable the task. Day-of-month and day-of-week restrictions are ORed. `Start` runs tasks detached.
- **Trace:** call `trace.Shutdown(ctx)` on graceful shutdown.
- **`.lyng` authors:** several silently-wrong constructs are now compile errors (see `docs/browser-code.md`). int64 values beyond 2^53 are strings in the browser.
- **CLI:** `lyn new`, `make:*`, `ui:add` and `ui:install` need `--force` to overwrite.

### Upgrade notes for the follow-up

- **Uploads:** a file over 8 MiB (`App.UploadMemoryLimit`) now has `Data == nil`. Read uploads with `Open`, `Bytes` or `SaveTo`. A file kept on disk is readable only until the request ends, so background jobs must copy it first. `UploadedFile` gained an unexported field, so struct literals without field names no longer compile. `DefaultMaxUploadMemory` is deprecated.
- **Browser integers:** `int`/`uint` arithmetic in browser code now goes through `__pe.go.i64`, and values beyond ±2^53 are decimal strings, as `int64` values already were. Hand-written JavaScript that reads such state should expect strings for very large values.
- **Variadic RPC over HTTP:** callers of a variadic server function send the variadic values as one array (`["label",[1,2,3]]`).
- **Seed keys:** island payloads use the new canonical call keys. This is transparent unless something outside Lyn parses `initial.calls` keys.

### Example and doc updates made during integration

- **`examples/bank/core/core_test.go`:** opts in to `AllowPrivateWebhooks` for its loopback webhook server.
- **`examples/bank/app_test.go`:** forces Studio on and sends a loopback Host and the `X-Lyn-Studio` header.
- **`examples/bank/core/engine.go`:** `Close()` now waits for the worker and scheduler loops. Without that, a following `Bootstrap` swapped `notify.Default` under a running job, which showed up as a data race under `-race`.
- **`examples/bank/main.go`:** corrected the stale F1-01 comment.
- **`src/cli`:** wires `--force` into `ui:add`/`ui:install`, with a test.
- **Docs:** `README.md`, `USERGUIDE.md` and `llms.txt` cover the new defaults: auth security, validation semantics, the DB transaction, migration and query-log changes, storage keys, at-least-once queue delivery, scheduler semantics, webhook SSRF, split-worker keys, Studio gating, the LiveTracker wiring and new Common Mistakes rows. The package docs in `docs/*.md` were updated by the fixing agents.
