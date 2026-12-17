# Lyn-Go: hardening round 2 (H-36 to H-53)

- **Date:** 2026-12-17
- **Branch:** `hardening-round-2`, from v0.3.0 (`b3fba44`)
- **Starting point:** `reports/hardening-baseline.md` (H-01 to H-35). Those items were only checked again where code was
  added since.

Every fix has a test that failed on the code before it. The exceptions: CI pinning has none, and four tests
only check that a fix doesn't go too far or leave a gap of its own (`TestH45FullAdminManagesRbac`,
`TestH45EndedSessionBehindAGuardIsNotAnAdministrator`, `TestDocumentedDirectivesCompile`,
`TestH37SteadyUploadsAndSlowHandlersSurvive`).

## Findings

| Item | Finding | Fix | Test |
|---|---|---|---|
| **H-45 Impersonation** | `auth.Default.Impersonate(u)` is global: left on in production, every anonymous visitor was signed in as `u`. | Ignored in production (`src/auth/auth.go`). | `TestH45GlobalImpersonationIgnoredInProduction` |
| **H-45 Admin functions** | `//lyn:auth`, `//lyn:ratelimit` and `//lyn:middleware` on admin-only functions were skipped in the Admin Console when `app.Enforcer` was not set. | The console falls back to its own auth manager (`src/dev/admin.go`, `lyn.EnforcePolicy`). | `TestH45AdminFunctionGuardsRunWithoutAnEnforcer` |
| **H-45 RBAC escalation** | Anyone allowed into the console could give themselves a role with `*`, change or delete higher roles, or join an administrators' group. | Access Control needs an administrator or `admin.rbac`; with the latter nobody can grant, change or remove more than they hold (`src/dev/admin_rbac.go`). | `TestH45LimitedAdminCannotEscalateThroughRbac`, `TestH45RbacNeedsAnAdministratorOrAdminRbac`, `TestH45EndedSessionBehindAGuardIsNotAnAdministrator`, `TestH45FullAdminManagesRbac` |
| **H-45/H-51 Unconfigured console** | Without an `Ability` or other rule, a remote client with a forged `Host: localhost` got in (with `AllowLoopbackDev: false`), and any account of the app could sign in, customers included. | Local peers only, and only administrators (`src/dev/admin.go`). | `TestH51UnconfiguredConsoleRefusesRemoteClientsWithAForgedHost`, `TestH45OnlyAdministratorsEnterAnUnconfiguredConsole` |
| **H-45/H-53 Console sessions** | A console session went on after the account was demoted, deleted, revoked or given a new password. | The account is read again on every request. | `TestH45ConsoleSessionFollowsTheAccount`, `TestH53PasswordChangeEndsConsoleSessions` |
| H-45 Console sign-in | One account could be guessed at without limit from many addresses, and every address of an IPv6 /64 had its own limit. | 30 attempts per account per 10 minutes; IPv6 counted per /64, for `//lyn:ratelimit` too. | `TestH45AdminLoginIsLimitedPerAccount`, `TestH45RateLimitGroupsIPv6ByNetwork` |
| H-36 Console bodies | An anonymous sign-in request was read without limit (127 MiB in the test). | 1 MiB; function calls 32 MiB. | `TestH36AdminLoginBodyIsBounded` |
| H-44 CSV | Exported cells could be formulas. | They get a leading `'`; plain numbers don't (`src/dev/admin_ui.html`). | `TestH44CsvExportNeutralisesFormulas` (needs node) |
| **H-48 Bundle** | A guarded function used in reactive markup was compiled into browser JavaScript: the guard did not run, and anyone could read the body. | Functions with a guard, service, route or admin directive stay on the server (`src/compiler/client_emitter.go`). | `TestH48GuardedFunctionsAreNotCompiledIntoTheBrowser` |
| **H-13 Directives** | A misspelled, detached, misplaced or unreadable directive was dropped without a word, and the page or function was public. | Compile errors (`src/compiler/directives.go`). | `TestH13GuardsThatWouldBeIgnoredAreErrors` (14 cases), `TestDocumentedDirectivesCompile` |
| H-13 Rate limit | `//lyn:ratelimit key=login 5 600` meant 60 calls per 5 seconds. | Parsed as written. | `TestH13RateLimitKeyMayComeFirst` |
| H-53 Sessions | Signing in as another user in the same browser kept the first user's session values and impersonation. Sessions in use never ended. Impersonation outlived the impersonator's account. | Cleared on a change of user; `MaxLifetime` of 30 days; ends with the account (`src/auth/session.go`). | `TestH53LoginAsAnotherUserDropsPreviousSessionData`, `TestH53SessionHasAnAbsoluteLifetime`, `TestH53SessionImpersonationEndsWhenImpersonatorIsDeleted` |
| H-53 Open streams | A private channel or live stream stayed open after sign-out or a lost permission. | Guards run again every minute. | `TestH53PrivateChannelIsReauthorized` (SSE, WebSocket), `TestH53LiveStreamIsReauthorized` |
| H-49 Timing | Sign-in answered in under 1 µs for an account without a password (OAuth only), in 50 ms otherwise. | Same work for both. | `TestH49AttemptSpendsTheSameWorkWithoutAPasswordHash` |
| H-45 Lookup | With `MemoryUserProvider`, a user named like somebody's email address could be found in their place. | Emails match first. | `TestH45MemoryProviderNameCannotShadowAnEmail` |
| **H-37 Slow clients** | A request body sent a byte at a time, or a stream whose reader stopped, held its connection and slot for good. Headers could be 1 MiB. | Minimum body speed, write deadlines, 64 KiB of headers, idle timeout (`lyn/serve.go`, `broadcast.StreamWriter`). | `TestH37SlowBodiesEndTheConnection`, `TestH37SteadyUploadsAndSlowHandlersSurvive`, `TestH37RequestHeadersAreBounded`, `TestH37SSEClientThatStopsReadingIsDropped`, `TestH37LiveClientThatStopsReadingIsDropped`, `TestH37ConnLimiterGroupsIPv6ByNetwork` |
| H-36 WebSocket | A 14-byte frame header reserved 1 MiB. | Payloads are read and dropped in small pieces. | `TestH36WebSocketFrameHeaderDoesNotReserveMemory` |
| H-36 Redis | A reply with a huge length crashed the process (`makeslice: len out of range`). | Size and depth limits; memory follows the data. | `TestH36RedisReplySizesAreBounded` (cache, live) |
| **H-39 Caching** | Signed-in pages and endpoint answers had no `Cache-Control`, so a CDN could store them. Pages replaced a middleware's `Vary`. | `private, no-cache` by default; `Vary` is added to. | `TestH39PersonalResponsesAreNotSharedCacheable`, `TestH39PagesKeepMiddlewareVary` |
| H-40 Logs | Request text could write its own log lines (panics, redirects, RPC errors, the log mailer). | Control characters are escaped. | `TestH40LogLinesCannotBeForged`, `TestH40LogMailerQuotesAddresses` |
| H-40 Secrets | Live errors showed the Redis address to browsers. Job errors reached browsers through progress. Webhook errors held the webhook's URL, which is its secret. Studio showed passwords in URLs it could not parse. Production kept the last 50 mails in memory, or all of them with the default mailer. | General messages for browsers; no URL in errors; masked; nothing recorded in production. | `TestH40LiveErrorsDoNotLeakInfrastructure`, `TestH40JobErrorsStayOnTheServerInProduction`, `TestH40WebhookErrorsDoNotContainTheURL`, `TestH40CredentialsAreMaskedInUnusualURLs`, `TestH40ProductionKeepsNoSentMail` |
| H-40 Traces | A `traceparent` header that was not hex was passed on. One such request could make a collector refuse a whole batch of spans. | Checked as W3C Trace Context defines it (`src/trace/trace.go`). | `TestH40TraceparentMustBeHex` |
| H-38 Mail | `AddTo("me@x, other@y")` with the HTTP mail providers sent to both, so a form field could add recipients. | One address per entry (`src/mail/mime.go`). | `TestH38OneRecipientFieldIsOneRecipient` |
| Webhook guard | 6to4, Teredo, IPv4-compatible and site-local IPv6 addresses counted as public. | Blocked. Whether such an address reaches an internal host depends on the network; this was not tried. | `TestPublicIPRejectsTunnelledAddresses` |
| H-43 UI kit | Registry downloads followed redirects to any host, files over 2 MiB were cut off without an error, and `--force` wrote through a symbolic link. | Same host only; an error; the link is replaced (`src/ui/uikit.go`). | `TestH43RemoteFetchStaysOnItsHost`, `TestH43OversizedRemoteFileIsAnError`, `TestH43ForceDoesNotWriteThroughASymlink` |
| H-47 Race | Concurrent failures of one shared `*RpcError` raced and changed its status. | It is copied. | `TestH47SharedRpcErrorIsNotModified` |
| H-48 Element | `lyn.Element(tag, ...)` with a tag from data could open other markup. | Invalid names become `span` (`lyn/node.go`). | `TestH48ElementTagNamesAreChecked` |
| H-52 CI | Actions were pinned to tags, and checkout kept its token. | Pinned to commits, `persist-credentials: false`. | none |

## Cost with growing input (H-36)

Measured from 10 to 80 KB: email and URL validation, `<select>` option marking and root-element detection all grow in
line with the input, at most 4 ms for 80 KB. Go's regular expressions can't backtrack.

## Upgrade notes

1. **Admin Console, who may enter.** Without `Ability`, `Guard`, `Authenticate` or `LYN_ADMIN_PASSWORD*` it answers only
   local clients, and only accounts with an admin role (`admin`, `super`, `superadmin`, `super_admin`, `owner`) or `*`.
2. **Admin Console, Access Control.** Other accounts need the new permission `admin.rbac`, and can't manage what they
   don't hold. This includes accounts let in by `Guard` or returned by `Authenticate`: give those an admin role if they
   are administrators.
3. **Admin Console, the rest.** Admin functions apply their directives even without `app.Enforcer`. Sign-in is limited to
   30 attempts per account in 10 minutes. A password change ends console sessions. Bodies are limited to 1 MiB (calls:
   32 MiB). CSV text cells that look like formulas start with `'`.
4. **Compile errors for directives that did nothing.** `lyn check` names each one. Look at every page or function it
   reports: until now it was not protected.
5. **Guarded functions in reactive markup** are fetched from the server, so the value arrives a moment later, and not at
   all for visitors the guard refuses.
6. **Sessions** end 30 days after sign-in (`SessionStore.MaxLifetime`, 0 for no limit). Signing in as a different user
   clears the session's values.
7. **`Impersonate`** (the deprecated, global one) does nothing in production.
8. **Rate and connection limits** count an IPv6 /64 as one client.
9. **Server limits** for `app.MustRun`/`ListenAndServe`: 64 KiB of headers, 120 s idle, 8 KiB/s for bodies after 30 s. Use
   `lyn.HardenServer` with your own `http.Server`.
10. **`Cache-Control: private, no-cache`** is the default for guarded targets and for requests with a cookie or an
    `Authorization` header. A header set by the app wins.
11. **Streams.** Channel guards run again every minute. If yours accepts single-use tickets, set
    `Hub.ReauthorizeEvery` / `SetReauthorizeEvery` to a negative value. Clients that stop reading are dropped after 10 s.
12. **Mail.** Each To, Cc, Bcc, From and Reply-To entry must be one address. `SentHistory()` is empty in production.
13. **Job progress** as JSON says "The job failed" in production instead of the error text.

## Left open

- Style maps: a value with `;` adds further CSS declarations (`formatStyle` in `lyn/node.go` and `applyAttr` in the shared
  `lyn.js`). Both sides have to change together, so this waits for the shared runtime.
- Sessions, rate limits and the service mesh's replay cache are kept per process. With several processes, each counts for
  itself. A shared store needs an atomic "increment with expiry", which `cache.Store` doesn't have.
- App sessions (not the console's) go on after a password change unless the app calls `RevokeUserTokens`, as documented.
- `lyn.ZIndexNext` called while rendering on the server grows a process-wide list. The docs say to call it in handlers.
- Studio's SQL runner (development, local only) doesn't look for refused function names inside `[...]`, which is an array
  in PostgreSQL. The query still runs in a read-only transaction.
- Database errors in trace spans are the driver's own text, which can quote a value (MySQL's "Duplicate entry").
- Anonymous sessions have no limit in number. Service tokens don't name the path they are for. Uploads are 32 MiB by default.
- The Mercure fallback HTTP client has no test. `src/dev/admin_test.go` is not gofmt-clean. Both from round 1.

## Verification

- `go build ./... && go vet ./... && go test -race -count=1 ./...` with Go 1.27.5: all 25 packages pass, 666 top-level
  tests, no skips, no races. `go vet` and `go test ./...` also pass with Go 1.24.13.
- Examples with the `lyn` CLI of this branch: `site`, `bank`, `coop` pass `lyn check` and `lyn build`; `bank` and `coop`
  pass `lyn test -race`; `roster` and `taskboard` pass `lyn check` and `lyn test`.
- `govulncheck ./...`: no vulnerabilities (round 1's six toolchain findings are fixed in Go 1.27.5).
- Not run: the integration tests against real PostgreSQL and MariaDB servers (they skip without them; CI runs them), and
  the changed workflow file on GitHub.
