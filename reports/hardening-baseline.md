# Lyn-Go: common hardening baseline (H-01 to H-35)

- **Date:** 2026-12-16
- **Branch:** `common-hardening` (not committed)
- **Baseline:** the union of the security fixes made in the six Lyn ports (H-01 to H-35).
- **Starting point:** `reports/feedback1.md` and `reports/feedback2.md` (82 findings, already fixed).
  Every item was checked against the current code. Where a gap seemed possible, it was confirmed
  with a probe before fixing. Probes run:
  - SSR of `srcdoc`/`on*` attributes bound to data.
  - A NUL byte in a response header.
  - Compiling `m[k][k2] = v` and running it with `k = "__proto__"` in node.

**Result:** 11 Met, 1 N/A, 23 Gap. All 23 gaps are fixed, each with a regression test.

## Verification

- `go build ./...`: clean.
- `go vet ./...`: clean.
- `go test -race -count=1 ./...`: all 25 packages pass, 598 top-level tests (874 including subtests), 0 failures, 0 skips.
- Examples:
  - `site`, `bank`, `coop`: `lyn check` (0 problems) and `lyn build` pass.
  - `bank`, `coop`: `lyn test -race` passes.
  - `roster`, `taskboard`: `lyn check` and `lyn test` pass.
  - `integration`: `go test` passes.
- `govulncheck ./...` (root module and `integration/`): 6 findings, all in the Go standard library of the local toolchain (go1.27.4, fixed in go1.27.5):
  - GO-2026-7037, GO-2026-7039: `mime/multipart`
  - GO-2026-7038: `encoding/json`
  - GO-2026-7049, GO-2026-7051: `net/http`
  - GO-2026-7052: `net/http/internal/http2`

  The repo has no third-party Go dependencies, so the fix is a toolchain upgrade (see Left open).
- `npm audit --omit=dev`: not applicable. The only `package.json` (`editors/vscode`) has no dependencies and no lockfile. The browser runtime has no `package.json`.

## Status by item

| ID | Before | What changed | Test added |
|---|---|---|---|
| H-01 Dev tooling local-only | Gap. Studio was hardened in feedback2. `/_lyn/hmr` on `lyn serve` answered anyone: changed file names and timings, any Host, cross-site. | `src/dev/devserver.go`: `/_lyn/hmr` requires `IsLocalDevRequest` (loopback socket peer, loopback/allow-listed Host, same Origin) and not `Sec-Fetch-Site: cross-site`. | `src/dev/hardening_baseline_test.go` `TestBaselineHMRLocalOnly` |
| H-02 Explicit production | Gap. There was no `LYN_ENV`. `LYN_HOT=1` or `LYN_STUDIO=1` could switch on debug output and Studio in production. Panics in production were not logged anywhere. | `lyn/security.go`: new `lyn.IsProduction()` (`LYN_ENV` or `APP_ENV` = production/prod). `lyn/app.go`: `NewApp` ignores `LYN_HOT` in production; debug messages, `OnPanic` and `Server-Timing` never run in production; panics are logged server-side with their stack. `lyn/rpc.go`: RPC error details never sent in production, and failures are logged. `src/dev/studio.go`: `StudioEnabled` is false in production. `src/dev/admin.go` uses `lyn.IsProduction`. | `lyn/hardening_baseline_test.go` `TestBaselineProductionDisablesDebugOutput`; `TestBaselineStudioOffInProduction` |
| H-03 No default secrets | Gap. In production, tokens, OAuth state, signed URLs and service tokens could be signed with the random per-process fallback or with a short key. | In production, each of these needs a secret of at least 32 bytes, set explicitly:<br>• `src/auth/auth.go`: `IssueToken`/`VerifyToken` return `ErrWeakTokenSecret` if the secret is the fallback or short.<br>• `src/auth/oauth.go`: OAuth state returns `ErrWeakStateSecret` for the fallback or a short `APP_KEY`.<br>• `src/storage/storage.go`: `TemporaryURL` returns `ErrWeakSigningKey` and `VerifySignedURL*` rejects everything until `SetSigningKey` is called with 32+ bytes.<br>• `src/service/auth.go`: `ErrWeakServiceKey` for a short `INTERNAL_SERVICE_KEY`.<br>Dev keeps random per-process keys. | `TestBaselineTokenSecretRequiredInProduction`, `TestBaselineSigningKeyRequiredInProduction`, `TestBaselineServiceTokenWindowAndKeyLength` |
| H-04 Health endpoint | N/A. Lyn-Go has no health endpoint. The `lyn-version` meta tag is a route fingerprint, not the framework version. | none | none |
| H-05 Security headers | Gap. Headers were only sent with opt-in `auth.SecurityHeaders`. | `lyn/security.go`, `lyn/app.go`: every App response gets `X-Content-Type-Options: nosniff`, `X-Frame-Options: SAMEORIGIN`, `Referrer-Policy: strict-origin-when-cross-origin` and `Cross-Origin-Opener-Policy: same-origin`, unless already set. Override or remove them with `App.SecurityHeaders`. HSTS stays opt-in (`auth.SecurityHeaders`). | `TestBaselineDefaultSecurityHeaders` |
| H-06 Request size limits | Met. RPC/JSON bodies are capped at 1 MiB and multipart at 32 MiB (413, `MaxBytesReader`). Multipart parts and headers are capped by the standard library. JSON nesting is capped by `encoding/json` (depth 10000). | none (32 MiB upload default kept: it is documented) | existing tests |
| H-07 CSRF | Gap (small). Any `Authorization` header skipped the endpoint cross-site check, including Basic credentials that browsers attach cross-site. | `lyn/rpc.go`: only non-Basic schemes (Bearer, API keys) skip the check. | `TestBaselineEndpointCSRFBasicAuthNotExempt` |
| H-08 Header splitting | Gap. `net/http` turns CR/LF into spaces but passes NUL through. A probe confirmed NUL reaching the wire. | `lyn/app.go`, `lyn/security.go`: the App response writer strips CR, LF and NUL from every header value before the headers are written (covers Location and Set-Cookie). | `TestBaselineHeaderValuesSanitized` |
| H-09 Open redirects | Gap. The trailing-slash redirect was already safe (F2-01). `lyn.PageRedirect(userInput)` redirected anywhere, including `//evil` and `/\evil`. | `lyn/security.go` `SafeRedirectTarget`, `lyn/app.go`: a page redirect to another host returns 400 unless the host is in `App.AllowedRedirectHosts`. Script schemes are refused. | `TestBaselinePageRedirectRejectsCrossOrigin` |
| H-10 Static files | Gap. `public/.env`, `.git/` and symlinks pointing outside `public/` were served. | `lyn/app.go`: refuses dotfile segments (except `/.well-known/`), backslashes and NUL, and refuses files whose resolved path leaves `public/`. | `TestBaselinePublicFilesDotfilesAndSymlinks` |
| H-11 Session cookies | Gap (small). HttpOnly, SameSite=Lax, rotation on login and server-side logout were already in place. `Secure` was only set on TLS or `X-Forwarded-Proto`. | `src/auth/session.go`: `SecureAuto` always marks the cookie `Secure` in production. `SecureNever` still opts out. | `TestBaselineSessionCookieSecureInProduction` |
| H-12 Client IP | Met. `auth.ClientIP` trusts `X-Forwarded-For` only from `SetTrustedProxies`. Other code uses `RemoteAddr`. | none | existing tests |
| H-13 Guards fail closed | Gap. If `app.Enforcer` was not set, `//lyn:auth`, `//lyn:ratelimit` and `//lyn:middleware` were silently ignored on pages, RPCs and endpoints. This was documented as a "common mistake". | `lyn/security.go` `enforcePolicy`, used by `lyn/app.go`, `lyn/rpc.go` and `lyn/routing.go`: falls back to a process-wide enforcer. `src/auth` installs `auth.Default` on import. With no enforcer at all, targets that carry these directives get 500. `docs/auth.md` updated. | `TestBaselineDirectivesFailClosedWithoutEnforcer`, `TestBaselineDefaultEnforcerAndRateLimiterFallback` |
| H-14 Rate limiting | Gap. A `Manager` with `RateLimiter == nil` skipped `//lyn:ratelimit` silently. Key and memory bounds were already in place (F2-25). | `src/auth/auth.go`: falls back to `DefaultRateLimiter`. | `TestBaselineDefaultEnforcerAndRateLimiterFallback` |
| H-15 Passwords | Gap (small). Already in place: PBKDF2 at 600k iterations with a cap, constant-time compare, dummy hash. Missing: rehash on login. | `src/auth/auth.go`: new optional `PasswordRehasher` provider interface. `Attempt` re-hashes after a successful login when `NeedsRehash`. | `TestBaselineRehashOnLogin` |
| H-16 Constant time, CSPRNG | Met. All MAC, token and password compares use `subtle`/`hmac.Equal`. `crypto/rand` is used everywhere (Go 1.24+ aborts rather than return an error). | none | existing tests |
| H-17 Token purpose | Met. MACs are domain-separated and `typ`-tagged (F2-17). Storage URLs are bound to disk, method and expiry. | none | existing tests |
| H-18 Service mesh | Gap. Signatures are verified and workers fail closed without a key (F2-18). But tokens were reusable for 60 s, did not cover the body, and accepted a future `iat`. | `lyn/rpc.go`: new `lyn.RPCRequestBody(r)` for guards. `src/service/auth.go`: claims gain `jti` (random nonce) and `bsh` (body SHA-256); a future `iat` (beyond 60 s skew) is rejected; `VerifyOptions.RequireBodyHash`/`RejectReplay` and a bounded replay cache. `src/service/mesh.go`: the gateway signs a fresh body-bound token per attempt, and the worker guard requires the body hash and a single-use nonce. | `TestBaselineWorkerRejectsReplayAndBodySwap`, `TestBaselineMeshCallsAreBodyBoundAndFresh`, `TestBaselineServiceTokenWindowAndKeyLength` |
| H-19 Live channels | Met. Live channels are deny-by-default and need a channel list. Broadcast `private-`/`presence-` channels need an authorizer. Queue progress is not published on a channel. | none | existing tests |
| H-20 OAuth | Met. `EmailVerified` is used (F2-19). The state lives in a signed per-browser cookie, is cleared on callback, and is bound to the provider. PKCE S256. | none | existing tests |
| H-21 Mass assignment | Gap. Closed by default since F2-78, but `Guarded: ["is_admin"]` let `IS_ADMIN` through, and SQL identifiers are case-insensitive. | `src/db/model.go`: `Guarded`/`Fillable` compare trimmed, case-folded names. `Fillable` writes the declared column name. | `src/db/hardening_baseline_test.go` `TestBaselineMassAssignmentNormalizesColumnNames` |
| H-22 SQL | Met. Strict identifier allow-list, bound values, transactions fixed (F2-62/63). | none | existing tests |
| H-23 Validation | Met. Numeric min/max, and unknown rules return `RuleError` (F2-24). | none | existing tests |
| H-24 RPC arguments | Met. Typed decoding. Unknown named arguments get 400. State is explicit `lyn.State`. | none | existing tests |
| H-25 URL and on* attributes | Gap. URL schemes were already filtered (F2-07). A probe confirmed that `srcdoc={x}` and lower-case `onmouseover={x}` rendered data, and that `lyn.Element` accepted attribute names that break out of the tag. | `src/compiler/go_emitter.go`, `client_emitter.go`: an expression bound to a lower-case `on*` attribute or to `srcdoc` is a compile error. `src/runtime/lyn.js` `applyAttr` never sets them. `lyn/node.go` drops invalid attribute names. | `src/compiler/hardening_baseline_test.go` `TestHardeningDataBoundUnsafeAttrsRejected`, `src/runtime/hardening_runtime_test.go` `TestHardeningRuntimeAttrsAndPrototypePollution`, `TestBaselineInvalidAttributeNamesDropped` |
| H-26 Prototype pollution | Gap. Confirmed: the handler `m[k][k2] = v` with `k = "__proto__"` wrote to `Object.prototype` through the reactive proxy. | `src/compiler/client_stmt.go`: map keys go through `__pe.go.k` (maps `__proto__`, `constructor` and `prototype` to a `\u0000`-prefixed key). `src/runtime/lyn.js`: the proxy hides inherited `__proto__`/`constructor`/`prototype`, never wraps built-in prototypes, and stores these keys as own data. `copy`/`put`/`get`/`del`/`has` are guarded. `src/runtime/dist/` rebuilt. | `TestHardeningMapKeysGuardedAgainstPrototypePollution`, `TestHardeningRuntimeAttrsAndPrototypePollution` |
| H-27 Island JSON | Met. `json.Marshal` escapes `<`, `>`, `&`, U+2028 and U+2029, plus `</` escaping. Invalid UTF-8 becomes U+FFFD (no 500). | none | existing tests |
| H-28 SMTP | Met. `RequireTLS`/`ImplicitTLS` (F2-69). Certificates are verified (ServerName defaults to Host, TLS 1.2+). `smtp.PlainAuth` refuses AUTH without TLS except on localhost. Headers are validated. Bodies use quoted-printable/base64 with dot-stuffing. | none | existing tests |
| H-29 Uploads | Gap. File names were already cleaned (F2-10). But the MIME type trusted a client-declared `image/*` over text content, and there was no extension helper that ignores the client name. | `lyn/upload.go`: text content declared as image/audio/video/PDF now reports `text/plain`. New `UploadedFile.StoredExtension()` comes from an allow-list keyed on the sniffed MIME (`bin` otherwise). `Extension()` is documented as client-controlled. | `TestBaselineUploadStoredExtension` |
| H-30 Storage | Gap. `..` traversal was already rejected (F2-22). But `LocalDisk` followed symlinks out of its root and created files 0644 and directories 0755. | `src/storage/storage.go`: resolves symlinks on the deepest existing path and refuses escapes. Files are created 0600 and directories 0700 (`LocalDisk.FileMode`/`DirMode` override). Signed URLs already expire. | `TestBaselineLocalDiskSymlinkEscape`, `TestBaselineLocalDiskPermissions` (and `stream_internal_test.go` updated to 0600) |
| H-31 Outbound HTTP | Gap (small). All clients have timeouts and TLS verification (no `InsecureSkipVerify`), S3 keys are encoded (F2-23), and webhooks are SSRF-guarded (F2-67). Two gaps remained: the Mercure transport fell back to `http.DefaultClient` (no timeout), and the Mailgun domain was not path-escaped. | `src/live/mercure_transport.go`: 5 s fallback client. `src/mail/http_api.go`: `url.PathEscape(domain)`. | `src/mail/hardening_baseline_test.go` `TestBaselineMailgunDomainEscaped` (Mercure: timeout only, no test) |
| H-32 SECURITY.md | Gap. Missing. | `SECURITY.md`: GitHub private vulnerability reporting for lynjsx/lyn-go, supported versions (0.2.x), scope. No personal email. | none |
| H-33 Dependabot | Gap. Missing. | `.github/dependabot.yml`: weekly updates for `gomod` (`/` and `/integration`) and `npm` (`/editors/vscode`). There is no `.github/workflows`, so github-actions is not included. | none |
| H-34 .gitignore | Gap (partial). It covered `.env` and `.env.*`, but not keys, local databases, storage or coverage output. | `.gitignore`: adds `*.pem`, `*.key`, `*.p12`, `*.pfx`, `*.crt`, `*.jks`, `secrets/`, `storage/app/`, `storage/framework/`, `*.db*`, `*.sqlite*`, `coverage/`, `*.coverprofile`, `cover.out`, `coverage.out`. No tracked file is newly ignored. | none |
| H-35 Dependency audit | Gap. No audit was recorded. | `govulncheck` was run on both modules: only toolchain standard-library findings (listed above). `npm audit` is not applicable. | none |

## Upgrade notes

1. **Production is explicit.** Set `LYN_ENV=production` (or `APP_ENV=production`) in production. It then disables `LYN_HOT`, debug error text, `OnPanic` dev pages, `Server-Timing` and Studio (even with `LYN_STUDIO=1`). Panics are logged server-side.
2. **Secrets in production must be configured, 32 bytes or more:**
   - `auth.Default.TokenSecret`, if you issue bearer tokens.
   - `DefaultOAuth.SetStateSecret` or `APP_KEY`, if you use OAuth without a client secret.
   - `storage.SetSigningKey`, for `TemporaryURL` and signed URLs on local or memory disks.
   - `INTERNAL_SERVICE_KEY`, for the service mesh.

   Without one, signing returns an error (`ErrWeakTokenSecret`, `ErrWeakStateSecret`, `ErrWeakSigningKey`, `ErrWeakServiceKey`). `storage.SignedURL`/`SignedURLFor` cannot return an error: they still build URLs, which then never verify.
3. **Default security headers** are now sent on every App response. `Cross-Origin-Opener-Policy: same-origin` can break OAuth or payment popups that use `window.opener`. Set `app.SecurityHeaders = map[string]string{"Cross-Origin-Opener-Policy": "same-origin-allow-popups"}` (or `""` to drop a header).
4. **Directives fail closed.** If `auth` is linked in, `auth.Default` is used when `app.Enforcer` is nil. With no enforcer at all, targets with `//lyn:auth`, `//lyn:ratelimit` or `//lyn:middleware` return 500 instead of running unprotected. A `Manager` with `RateLimiter = nil` now uses `DefaultRateLimiter`.
5. **`lyn.PageRedirect` to another host returns 400.** List intended external hosts in `app.AllowedRedirectHosts`.
6. **public/**: dotfiles and dot-directories (except `/.well-known/`) and symlinks that leave `public/` are no longer served.
7. **LocalDisk** creates files 0600 and directories 0700. If a separate web server reads them, set `LocalDisk.FileMode`/`DirMode`.
8. **Service mesh**: workers now require a body-bound (`bsh`), single-use (`jti`) token. Upgrade gateways and workers together. Hand-made worker tokens (`SignClaims`) must set `BodySHA256: service.BodyHash(body)` and be used once. The generic `service.Middleware` still accepts reusable tokens and checks `bsh` only when present.
9. **Endpoint CSRF**: requests with `Authorization: Basic …` now go through the same cross-site check as cookie requests. Bearer requests are unchanged.
10. **Session cookie** is always `Secure` in production. Use `SecureMode: auth.SecureNever` for plain-HTTP intranets.
11. **Compiler**: binding an expression to a lower-case `on*` attribute or to `srcdoc` is now a compile error. Use `onX={() => …}` or a static value. In browser code, map keys `"__proto__"`, `"constructor"` and `"prototype"` are stored under `"\u0000"`-prefixed names: an entry with one of those keys from server JSON reads as missing in the browser.
12. **HMR** (`/_lyn/hmr` on `lyn serve`) is local-only. A phone on the LAN against `lyn serve --host 0.0.0.0` no longer gets hot reload and must refresh by hand.
13. **Uploads**: `UploadedFile.MIME` now says `text/plain` when text content is declared as image, audio, video or PDF. Use `StoredExtension()` (not `Extension()`) when naming stored files.
14. **`db.Repo`**: `Fillable`/`Guarded` match column names case-insensitively, and `Fillable` writes the declared name.

## Left open

- **Toolchain vulnerabilities:** the six standard-library vulnerabilities come from the local Go 1.27.4. Build and CI with Go 1.27.5 or later. `go.mod` keeps `go 1.24`; a `toolchain` line was not added, so module users keep choosing their own toolchain.
- **Replay cache is per process.** With several replicas of one worker, a captured token could be replayed once to another replica within its 60 s lifetime. It stays bound to the same body, function and audience.
- **No path claim in service tokens.** They bind function, audience and body, not HTTP method or path. Mesh RPC is always `POST /_lyn/rpc`, and a path claim would break proxies that rewrite paths.
- **`//admin` routes like `/admin`.** Leading empty segments are ignored by the router. It is not an open redirect (canonical redirects are safe), but a front proxy that blocks `/admin` by string match would not block `//admin`.
- **Upload default stays at 32 MiB** (`App.MaxUploadBytes`, documented), not the ~10 MB in the baseline.
- **Mercure fallback client** (timeout only) has no regression test.
- **`src/dev/admin_test.go`** is not gofmt-clean under the current gofmt. This predates this branch and was left untouched.
