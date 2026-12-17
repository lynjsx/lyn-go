# Lyn Go: fixes for the 2026-12-17 documentation challenge

Fixes for the 25 findings in [doc-challenge-2026-12-17.md](doc-challenge-2026-12-17.md). Each finding was
reproduced first. Every fix has a regression test that fails without it; browser behaviour is tested by
running the compiled JavaScript on the built runtime in node (the fake DOM in `src/runtime/testdata`), or by
the parity test, which runs the same Go code on the server and in the browser and compares the results
(`src/compiler/parity_test.go`, fixtures in `src/compiler/internal/parity`).

## Findings

| ID | Status | Reason | Files changed | Test |
|----|--------|--------|---------------|------|
| DC-01 | Fixed | Browser strings were UTF-16; now they behave as UTF-8 bytes: `len`, slicing, `Index`/`LastIndex` byte offsets, a cut character kept as its bytes (shown as U+FFFD, rejoined when concatenated, `\x..` in `%q`/`Quote`/`%x`) | `src/runtime/lyn.js`, `src/runtime/go.js`, `src/compiler/client_emitter.go` | parity `PStrProbe`, `PByteSlices`; `TestAudit3GoHelpersAndURLSafety` |
| DC-02 | Fixed | `strconv.Itoa`/`FormatInt`/`Atoi`/`ParseInt` and `%d %x %X %o %b %v` keep all 64 bits (BigInt), with Go's range errors and base prefixes | `src/runtime/go.js`, `src/compiler/client_emitter.go` | parity `PIntProbe` |
| DC-03 | Fixed | A whole `float64` beyond 2^53 is written in exponent form (`1e+20`) by a new encoder, so the browser keeps it a number | `src/jsonx/jsonx.go` (new), `lyn/component.go`, `lyn/rpc.go`, `lyn/routing.go`, `src/live/*.go` | `TestMarshalNumbersForTheBrowser`, parity `PBigFloats`, `TestRPCAndEndpointResultsWithNonFiniteFloats` |
| DC-04 | Fixed | `Sprintf` `%f %e %g` (width, precision, flags), `FormatFloat`, `math.Round` and `FormatNumber` now give Go's exact text, half-way cases and negatives included (exact decimal expansion) | `src/runtime/go.js` | parity `PNumProbe`, `PFmtFloat` |
| DC-05 | Fixed | `{cond && <el>}` compiled to `true && vnode` semantics that dropped the element at hydration; it now renders the element when `cond` holds | `src/compiler/client_stmt.go` | `TestDC05AndWithMarkup`, `TestDC05ConditionalElementSurvivesHydration` |
| DC-06 | Fixed | Hydration rewrote server text with the browser's; it now keeps the server's text (also in list rows and compiled templates) until the value changes | `src/runtime/blocks.js` | `TestDC06HydrationKeepsServerText` |
| DC-07 | Fixed | Sized integer conversions and arithmetic wrap (`int8`, `uint32`, ...); `uint32(x)` and the other conversions have a browser version | `src/compiler/client_emitter.go`, `src/compiler/client_stmt.go`, `src/runtime/go.js` | `TestDC07SizedIntegerConversions`, parity `PSizedIntWrap` |
| DC-08 | Fixed | Helpers called by a browser helper are compiled too (to a fixpoint), so a helper used by markup and a handler always has its browser copy | `src/compiler/go_emitter.go` | `TestDC08HelpersCalledByHelpersRunInTheBrowser` |
| DC-09 | Fixed | Security: only exported functions, or ones with a guard (`//lyn:auth`, `//lyn:permission`, `//lyn:ratelimit`, `//lyn:middleware`) or `//lyn:service`, are server functions; an unexported helper runs in the browser or is a compile error, and is never registered at `/_lyn/rpc` (handlers, markup and live refreshers alike) | `src/compiler/client_emitter.go`, `src/compiler/go_emitter.go`, docs | `TestDC09UnexportedHelpersAreNeverServerFunctions` |
| DC-10 | Fixed | NaN/±Inf in island state made the state script empty; they are now written as `null` | `src/jsonx/jsonx.go`, `lyn/component.go` | `TestIslandStateWithNonFiniteFloats`, parity `PNonFinite` |
| DC-11 | Fixed | An RPC or endpoint result with ±Inf gave 200 with an empty body; non-finite numbers are `null`, and a result that can't be encoded is a 500 with a JSON error | `lyn/rpc.go`, `lyn/routing.go`, `src/live/*.go` | `TestRPCAndEndpointResultsWithNonFiniteFloats` |
| DC-12 | Fixed | `x = slices.Reverse(...)` (and `Sort`, `SortFunc`, `delete`, user functions without results) used as a value is a compile error | `src/compiler/client_emitter.go`, `src/compiler/client_stmt.go`, `src/compiler/types.go` | `TestDC12NoResultCallsAsValues` |
| DC-13 | Fixed | `ParseFloat` (`1e400`, hex, `-0`, `inf`), `Quote` (`\x`, `\u`), `PathEscape`/`QueryEscape`, `ToUpper`/`ToLower` (`ß`, `ﬁ`, `İ`), `EqualFold`, `TrimSpace`/`Fields` now match Go | `src/runtime/go.js` | parity `PStrProbe`, `PNumProbe` |
| DC-14 | Doc fixed | Multi-value calls of your own functions work in handlers only, by design (derived values and markup are single expressions); the Statements table and Common mistakes say so | `docs/browser-code.md` | `TestDC14DC16MultiValueCalls` |
| DC-15 | Fixed | A derived local read only by a handler gets `_ = name` in the generated Go, so `lyn build` no longer fails after `lyn check` passed | `src/compiler/go_emitter.go` | `TestDC15DerivedLocalUsedOnlyByHandler` |
| DC-16 | Doc fixed | The two-value form needs a function returning `(T, error)`, as in Go; documented in the Statements table, the errors section and Common mistakes | `docs/browser-code.md` | `TestDC14DC16MultiValueCalls` |
| DC-17 | Fixed | A keyed reorder moved the focused row with `insertBefore`, which blurs it; focus and caret are restored after the moves (the same logic as `keepingFocus()` in the PHP runtime's `blocks.js`, scoped to the patched parent) | `src/runtime/blocks.js`, `src/runtime/testdata/fake-dom.js` (models the blur) | `TestDC17KeyedReorderKeepsFocus` |
| DC-18 | Fixed | Each `srcset`/`ping` candidate is also checked as a whole, whitespace ignored, on the server and in the browser (`" jav\tascript:..."`) | `lyn/node.go`, `src/runtime/lyn.js` | `TestSafeURLAndURLAttributes`, `TestDC18DC19URLAttributesInBrowserUpdates` |
| DC-19 | Fixed | `data:image/*` is allowed only on image elements (`img`, `picture`, `source`, `input`, `video`), never on `<iframe>`/`<embed>`, on the server and in the browser | `lyn/node.go`, `src/runtime/lyn.js`, docs | `TestSafeURLAndURLAttributes`, `TestDC18DC19URLAttributesInBrowserUpdates` |
| DC-20 | Fixed | `FormatNumber(±Inf)` gave `+,Inf`; it gives `+Inf`, `-Inf`, `NaN` on the server and in the browser | `lyn/node.go`, `src/runtime/go.js` | `TestCollectionAndFormattingHelpers` (FormatNumber cases), parity `PNonFinite` |
| DC-21 | Fixed | `lyn.Query` (and `QueryInt`, `QueryBool`, `PageCookie`, `PagePath`, `PageContext`) outside a component's body could only return its default; it is now a compile error pointing at endpoint parameters or `lyn.Request(ctx)`; documented with an endpoint example | `src/compiler/go_emitter.go`, `USERGUIDE.md`, `llms.txt` | `TestDC21PageOnlyCallsOutsideComponents` |
| DC-22 | Fixed | A nil pointer rendered `<nil>` on the server and nothing in the browser; it now renders nothing on both, other pointers their value; text rendering is documented in a table | `lyn/node.go`, `docs/components.md` | `TestTextOfBoolsAndPointers` |
| DC-23 | Doc fixed | llms.txt was wrong: a handler may assign a `lyn.Live`/`lyn.LiveChannel` variable (as live.md does) | `llms.txt` | none (doc only; live.md's quickstart was verified by the challenge) |
| DC-24 | Doc fixed | dev.md was wrong: outside development panics are logged with their stack | `docs/dev.md` | none (doc only; behaviour in `lyn/app.go` unchanged) |
| DC-25 | Fixed | `slices.SortFunc`, `slices.SortStableFunc`, `cmp.Compare`, `cmp.Less` run in the browser; "Sorting a slice of structs" recipe added | `src/runtime/go.js`, `src/compiler/client_emitter.go`, `src/compiler/types.go`, `docs/browser-code.md` | `TestDC25SortFuncRecipe` |

Counts: **Fixed 20**, **Doc fixed 5**, **Not a bug 0**, **Left open 0**.

Also done while fixing, following the cross-port decisions:

- Calls without a browser version (`strings.Title`, `time.Now`, `cap`, `copy`, `make`, `new`, ...) are compile
  errors with the file and line instead of a `ReferenceError` in the browser (`TestDCCallsWithoutBrowserVersionAreErrors`).
- Import aliases of standard packages (`myfmt "fmt"`) are resolved in browser code.
- Request bodies that are not valid UTF-8 are a 400 (`Invalid JSON payload: not valid UTF-8`) for server
  functions and JSON endpoints, instead of being changed quietly (`TestRequestBodiesMustBeUTF8`).
- Live events with NaN/±Inf in their payload are sent (with `null`) instead of being dropped.

## Upgrade notes

- **Unexported functions are no longer server functions (DC-09).** A handler or reactive markup that calls an
  unexported function now runs a browser copy of it. If the function can't run in the browser (database,
  files, package variables behind a mutex, ...), `lyn check` reports
  `name() is unexported, so it is not a server function, and it can't run in the browser either`: export it
  (and guard it if it needs a signed-in user), or add `//lyn:auth` / `//lyn:permission`. Functions with a
  guard or `//lyn:service` stay server functions. The same holds for the function a `lyn.Live(...)` value
  refreshes with. A client that called `/_lyn/rpc` with an unexported function's name gets a 404
  (`Unknown server function`).
- **`lyn.Query` & co. outside a component's body are compile errors (DC-21).** They used to return their
  default silently. In a GET endpoint declare the value as a parameter, or use `lyn.Request(ctx).URL.Query()`.
- **Calls without a browser version are compile errors** instead of failing in the browser.
- **JSON output:** NaN and ±Inf are written as `null` (state, server function and endpoint results, live
  events) instead of failing; a result that can't be encoded is a 500 with a JSON error instead of a 200 with
  an empty body. A whole `float64` beyond 2^53 is written in exponent form (`1e+20`), and arrives in the
  browser as a number instead of a string.
- **Request bodies** that are not valid UTF-8 are a 400 instead of having bytes replaced by U+FFFD.
- **Browser strings are UTF-8 bytes:** `strings.Index`/`LastIndex` return byte offsets, `len` counts bytes,
  and a slice that cuts a character keeps the byte (shown as U+FFFD) instead of becoming U+FFFD.
- **Formatting in the browser matches Go exactly:** `%.2f` of `2.675` is `2.67` (was `2.68`), `math.Round(-2.5)`
  is `-3`, `%e` and `FormatFloat(.., 'e', ..)` write Go's exponent (`1e+06`). `fmt.Sprint`/`%v` of a whole
  float below 1e21 still writes an integer.
- **Sized integers wrap** in the browser (`int8(200)` is `-56`, `uint32` arithmetic wraps).
- **Hydration keeps the server's text** until a value changes, so a page no longer flickers to the browser's
  formatting when it loads.
- **Text rendering:** a nil pointer renders nothing on the server (was `<nil>`), and a non-nil pointer its
  value (was an address), as the browser already did.
- **URL attributes:** `data:image/*` in `src`/`poster`/`srcset` is refused except on `img`, `picture`,
  `source`, `input` and `video`. `lyn.AttrHTML` doesn't know the element and keeps allowing it.

## Needs a shared runtime change

None. Lyn Go shares no runtime files with the PHP port: all of its runtime (`src/runtime/*.js`, rebuilt
into `src/runtime/dist`) was changed here.

## Left open

None.
