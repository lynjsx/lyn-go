# Lyn Go docs-only challenge (2026-12-17)

Framework: `lyn-go v0.3.0 (v0.3.1-0.20261217040503-d78a55c0acaf)`, worktree commit `d78a55c` on branch `doc-challenge`.
Method: I built a hard app using only `docs/**`, `README.md`, `llms.txt` and `SECURITY.md`. I ran it as a built binary (`lyn build`, then `LYN_ADDR=127.0.0.1:9250 ./dist/app`) and drove it with curl and headless Chrome over CDP. I never read framework source, tests, examples, caches or the Go module cache.

The app source is in [`doc-challenge-2026-12-17/app/`](doc-challenge-2026-12-17/app/). The test drivers are in [`doc-challenge-2026-12-17/tests/`](doc-challenge-2026-12-17/tests/): `cdp.mjs` is the Chrome driver and the `t-*.mjs` files are the scenarios. In the copy, `go.mod` uses `replace github.com/lynjsx/lyn-go => ../../..`.

## 1. Summary

### What I built

`lyn-go-app`, scaffolded with `lyn new` and extended to these pages and endpoints:

| Area | Files | What it stresses |
|---|---|---|
| Deep nesting and recursion | `ui/components/nest.lyng`, `tree.lyng`, `ui/pages/deep.lyng` | 10 levels of children with an island at the bottom; a recursive tree of 1948 nodes at depth 60; an if/else-if chain; nested loops with `continue`/`break`; a 3-deep `lyn.Map`; edge values (nil pointer, -0, 2^53+1, int64 min/max, NaN/Inf) |
| Parsers | `parse/parse.go`, `ui/lib/parsers.lyng`, `ui/pages/parsing.lyng`, `ui/api/api.lyng` | CSV state machine, recursive-descent expression evaluator (depth limit), JSON inspector (`UseNumber`, depth, big numbers), mini Markdown with URL sanitising. Each runs as an RPC and as a JSON endpoint; there is also a CSV parser written in browser-run `.lyng` |
| Go/browser parity | `ui/pages/parity.lyng`, `mini.lyng`, `u32.lyng`, `nan.lyng`, `helper.lyng`, `shortcircuit.lyng` | 38 probe rows of strings, numbers, ints and maps, computed by SSR, then in the browser, then by RPC, and compared |
| Nested state | `ui/pages/board.lyng` | Kanban: lanes contain tasks, which contain tags. Covers add, edit, up, move, delete, tag, reverse and filter, a validation parser, and keyed lists |
| Tables | `ui/pages/table.lyng`, `clienttable.lyng` | 10k rows filtered, sorted and paged on the server (`lyn.Query`/`QueryInt`), and the same 10k rows in the browser |
| Auth | `main.go`, `users/users.go`, `ui/lib/account.lyng`, `ui/pages/login.lyng`, `secure.lyng` | Sessions, `//lyn:auth`, `//lyn:auth redirect=`, `//lyn:ratelimit`, a user name containing an XSS payload |
| Multi-step wizard | `ui/pages/wizard/wizard.lyng` | Session-backed steps, `validate`, redirect guards, back button |
| Live | `ui/pages/poll.lyng`, `main.go` | `lyn.LiveChannel`, `live.Publish`, a channel guard that denies access, concurrent votes |
| Uploads, endpoints, misc | `ui/api/api.lyng`, `ui/pages/misc.lyng` | `//lyn:route` endpoints, `*lyn.UploadedFile` with rules, `lyn.Call` with upload progress, variadic RPC, int64/uint64 extremes, repeated query keys, panics |
| XSS | `ui/pages/xss.lyng` | 13 payloads in text, attributes, `href`/`src`/`srcset`/`action`/`formaction`, style string and map, class map, textarea, iframe, `lyn.TrustedURL`, a 1 MB string |
| Errors and SPA | `ui/pages/boom.lyng`, `layout.lyng` | Panic, a custom status, `PageNotFound`, layout state kept across SPA navigation |

### Counts

| Category | High | Medium | Low | Total |
|---|---|---|---|---|
| Bug | 2 | 4 | 3 | 9 |
| Crash | 0 | 0 | 0 | 0 |
| Parity | 3 | 3 | 0 | 6 |
| Security | 0 | 1 | 2 | 3 |
| Perf | 0 | 0 | 0 | 0 |
| Doc gap | 0 | 1 | 4 | 5 |
| Doc wrong | 0 | 0 | 2 | 2 |
| **Total** | **5** | **9** | **11** | **25** |

### Top 5

1. **DC-05** (Bug, High): `{cond && <el>}` inside island markup is server-rendered, then removed at hydration, and never shown again whatever the state. The docs use this pattern.
2. **DC-01** (Parity, High): in the browser, strings are indexed and sliced by UTF-16 code unit, not by UTF-8 byte as the docs promise. A CSV parser written in `.lyng` turns `Zoë` into `Zo��` and `−4` into `���4`.
3. **DC-03** (Bug, High): a whole `float64` beyond 2^53 arrives as a string (as documented), but then `w + 0` concatenates strings, so `9007199254740993.0` becomes `90071992547409920` (10 times the value). Sending the value back to a `float64` server parameter fails with HTTP 400.
4. **DC-02** (Parity, High): 64-bit integer math and parsing are not exact, although the docs say they are. `int64(255)*1000003` squared ends in `…224` instead of `…225`, and `strconv.Atoi("9007199254740993")` fails with "value out of range".
5. **DC-04** (Parity, High): the very formatting functions the docs recommend "for text that must match" do not match. `fmt.Sprintf("%.2f", 0.125)` gives `0.13` (Go: `0.12`), `math.Round(-2.5)` gives `-2` (Go: `-3`), and `strconv.FormatFloat(x, 'e', 3, 64)` gives `0.3` (Go: `3.000e-01`).

DC-09 (Security, Medium) also deserves attention: an unexported helper that a handler calls becomes a public RPC that anyone can call.

## 2. Findings

Each finding has a "Repro" line that names the page or command. All pages are in `doc-challenge-2026-12-17/app/ui/pages/`. "Browser" means headless Chrome 159 after the page hydrated.

### DC-01: Browser strings index and slice by UTF-16 code unit, not UTF-8 byte

- Category: Parity. Severity: High.
- Doc: `docs/browser-code.md:611`: "Strings index and slice by **UTF-8 byte**, as in Go: `s[1]` is a byte, `s[1:3]` a byte range."
- Repro: `mini.lyng`:
  ```go
  s := "Zoë café" + strings.Repeat("", bump)
  bytes := ""
  for i := 0; i < len(s); i++ { bytes += s[i : i+1] }
  // markup: {strconv.Itoa(strings.Index(s, "é"))}  {bytes}
  ```
  Click `#bump` (`tests/t-mini.mjs`).
- Expected: the same as SSR, `8` and `Zoë café`.
- Actual (`node t-mini.mjs`):
  ```
  AFTER HYDRATION (no click):
    Index of é in "Zoë café": 8
    rebuilt from byte slices: Zoë café
  AFTER bump:
    Index of é in "Zoë café": 7
    rebuilt from byte slices: Zo�� caf��
  ```
- A browser CSV parser written with byte slicing (`parsing.lyng`, `clientCSV`) corrupts non-ASCII text. SSR gave `["Zoë","−4","multi\nline"]`; after a browser re-run it gave `["Zo��","���4","multi\nline"]`. The server copy of the same algorithm (`ServerCanonCSV`) stayed correct.
- Parity page (`parity.json`), Go (RPC) vs browser:
  - `idx=16,14` vs `idx=14,12` (`strings.Index`/`LastIndex`)
  - `s13="o\xc3"` vs `s13="o�"` (`strconv.Quote(s[1:3])`)
  - `%x` of `"Zoë, naïve café"`: `5a6fc3ab2c…` vs `5a6feb2c…`. That is UTF-16 code units, not UTF-8 bytes.
- Reproduced: mini 4 times, CSV page once, parity page 2 times. Deterministic.

### DC-02: 64-bit integer math and parsing are not exact in the browser

- Category: Parity. Severity: High.
- Doc: `docs/browser-code.md:604-609`: "arithmetic, unary minus, ordering and `int(x)` conversions on these types use exact 64-bit math (with Go's wrap-around) … Server functions accept the strings for `int`/`int64`/`uint`/`uint64` parameters". Also `:601-603`: "`int64`/`uint64` results beyond ±2^53 are exact decimal strings".
- Repro: `mini.lyng`:
  ```go
  n := 255 + bump*0
  b64 := int64(n) * 1000003
  sq := b64 * b64                                  // {strconv.FormatInt(sq, 10)}
  atoi, atoiErr := strconv.Atoi("9007199254740993" + strings.Repeat("", bump))
  ```
- Expected: `65025390150585225` and `9007199254740993`, as SSR shows.
- Actual after `#bump`:
  ```
    int64 255*1000003 squared: 65025390150585224
    Atoi 2^53+1: strconv.Atoi: parsing "9007199254740993": value out of range
  ```
- Parity page (`intProbe`), Go vs browser, for n = 9007199254740993 and n = -9223372036854775807:
  ```
  div3=-3074457345618258602   | div3=-3074457345618258400
  shr=-4611686018427387904    | shr=-4611686018427388000
  xor=-9223372036854775554    | xor=-9223372036854776000
  andnot=-9223372036854775808 | andnot=-9223372036854776000
  shl=72057594037927944       | shl=72057594037927940
  itoa=2gosa7pa2gx            | itoa=2gosa7pa2gw            (strconv.FormatInt(n, 36))
  pi=9007199254740994         | pi.err=strconv.ParseInt: parsing "9007199254740993": value out of range
  hex=20000000000001|…        | hex=39303037313939323534373430393933|…   (fmt.Sprintf("%x", n): hex of the ASCII digits)
  hex=-7fffffffffffffff|…     | hex=2d39323233333732303336383534373735383037|…
  ```
- Note: multiplication, division, shifts and bit operations on big values lose precision. `%x`/`%X`/`%o`/`%b` on a big int formats its decimal string. Parsing in the browser rejects anything past 2^53.
- Reproduced: mini 4 times, parity page 2 times.

### DC-03: Whole float64 beyond 2^53 becomes a string and breaks arithmetic and RPC

- Category: Bug. Severity: High.
- Doc: `docs/browser-code.md:644-645`: "An integer beyond ±2^53 in the server's JSON arrives as its exact decimal string; that also holds for a whole-number `float64` that large (`1e20`)."
- Doc: `docs/browser-code.md:609`: "Server functions accept the strings for `int`/`int64`/`uint`/`uint64` parameters". That covers integer types only. Nothing tells the user that float code then breaks.
- Repro: `mini.lyng`:
  ```go
  whole := []float64{9007199254740993.0}
  w := whole[0] + float64(bump)*0         // {strconv.FormatFloat(w, 'f', -1, 64)}
  // handler: r, err := EchoFloat(whole[0])   where func EchoFloat(x float64) (string, error)
  ```
- Expected: `9007199254740992`, and the echo returns the number.
- Actual after `#bump`:
  ```
    whole float 2^53+1 plus 0: 90071992547409920
  [console.warning] [Lyn] lyn-go-app/ui/pages.Mini: integer 9007199254740992 exceeds JavaScript number precision; it is kept as a string
  ```
  `+` concatenated `"9007199254740992"` and `"0"`, which silently gives 10 times the value. Clicking `#echo` (`t-echo.mjs`):
  ```
  {"echoed":"error: Invalid type for argument \"x\": json: cannot unmarshal string into Go value of type float64","rpc":["{\"fn\":\"lyn-go-app/ui/pages.EchoFloat\",\"args\":[\"9007199254740992\"]}"]}
  ```
- The parity page row for `9007199254740993` shows the same effect: `f2=90071992547409920.00`, `e=9.007199e+16`, `fe=90071992547409920` (Go: `9007199254740992.00`, `9.007199e+15`, `9.007e+15`).
- Reproduced: mini 4 times, echo 3 times, parity once.

### DC-04: Formatting and rounding the docs recommend for matching text don't match Go

- Category: Parity. Severity: High.
- Doc: `docs/browser-code.md:642-643`: "`fmt.Sprint` and `%v` write a float the JavaScript way … use `strconv.FormatFloat` or `fmt.Sprintf("%.2f", x)` for text that must match." `math.Round` and `strconv.FormatFloat` are in the function list at `:654-655`.
- Repro: `mini.lyng`, `{fmt.Sprintf("%.2f", f)}` with `f := 0.125`, and `{strconv.FormatFloat(math.Round(h), 'f', -1, 64)}` with `h := -2.5`.
- Expected: `0.12` and `-3`, Go's values. SSR shows these.
- Actual after `#bump`:
  ```
    sprintf %.2f of 0.125: 0.13
    math.Round(-2.5): -2
  ```
- Parity page (`numProbe`), Go vs browser:
  ```
  f2=123456789.12     | f2=123456789.13        Sprintf("%.2f")
  f0=-2 / f0=2        | f0=-3 / f0=3            Sprintf("%.0f", ±2.5)
  f2=1000000000000000000000.00 | f2=1e+21      Sprintf("%.2f", 1e21)
  f2=17976931348623157081452742…  | f2=1.7976931348623157e+308
  fe=3.000e-01        | fe=0.3                  strconv.FormatFloat(x, 'e', 3, 64), x a variable
  fe=1.235e+08        | fe=123456789.125
  fg=1e-07            | fg=1e-7                 strconv.FormatFloat(x, 'g', -1, 64)
  e=3.000000e-01      | e=3.000000e-1           Sprintf("%e")
  g=1.23456789125e+08 | g=123456789.125         Sprintf("%g")
  fmtnum=0.12         | fmtnum=0.13             lyn.FormatNumber(0.125, 2)
  ```
- With a constant argument, `strconv.FormatFloat(0.3, 'e', 3, 64)` matched (`3.000e-01` in mini). With a variable it is ignored (15 differing `fe` cells).
- Reproduced: mini 4 times, parity page 2 times.

### DC-05: `{cond && <el>}` in island markup disappears at hydration

- Category: Bug. Severity: High.
- Doc: `docs/components.md:1403`: `{is_allowed("catalog.export|catalog.admin") && <a href="/api/catalog">Export JSON</a>}`. The docs use `&&` for conditional markup.
- Repro: `shortcircuit.lyng`, with `n := lyn.State(-1)` and `<p id="and">[{n < 0 && <em>and-neg</em>}]</p>`.
- Expected: `[and-neg]` while `n < 0`.
- Actual: SSR has it:
  ```
  $ curl -s http://127.0.0.1:9250/shortcircuit | grep -o '<p id="and">.\{0,40\}'
  <p id="and">[<!--pe:b:0--><em>and-neg</em><!--/pe:b:
  ```
  After hydration it is gone for every value of `n` (`t-sc.mjs`; column 2 is `#and`, column 6 is `#andand`):
  ```
  SSR n=-1 ["-1","[]","[tern-neg]","[or-false]","[bit]","[]"]
  n=-3 ["-3","[]","[tern-neg]","[or-false]","[very]","[]"]
  n=0 ["0","[]","[]","[or-true]","[zero]","[]"]
  n=1 ["1","[]","[]","[or-true]","[pos]","[]"]
  ```
  The compiled JS sent to the browser converts the element to a bool:
  ```
  __pe.go.bool((__pe.go.i64cmp(__s.n,0)<0))&&__pe.go.bool(__pe.h("em",null,"and-neg"))
  ```
- The ternary form `{n < 0 ? <em>…</em> : nil}` works. `&&` also works in non-reactive (static) `lyn.Map` markup on `/deep`.
- Reproduced: `/shortcircuit` 4 times, and once in the 10-level nested `DeepCounter` island.

### DC-06: Hydration re-renders server text with browser values, with no interaction

- Category: Parity. Severity: Medium.
- Doc: `docs/browser-code.md:642-643` (see DC-04). The doc implies that differences only appear when the browser recomputes after a state change.
- Repro: `parity.lyng`: a `lyn.MapIndexed` list of probe strings that depend on `tick`.
- Expected: the DOM keeps the server HTML until state changes.
- Actual: the served HTML for row 16 says `v=0.125 ¦ pv=0.125 ¦ f2=0.12 ¦ f0=0 ¦ e=1.250000e-01 ¦ g=0.1`. The DOM right after load, with no click, shows `f2=0.13` (`t-hyd.mjs`). On this page every DC-01/02/04 difference shows on first paint. On `/mini`, which has no list, the text stays on the SSR values until `#bump` is clicked.
- Reproduced: 2 times (parity run and `t-hyd.mjs`, compared with curl).

### DC-07: Sized integer conversions don't wrap, and `uint32(x)` throws

- Category: Parity. Severity: Medium.
- Doc: `docs/browser-code.md:601-603`: "`^uint8(0)` is `255`, `int8` and `uint32` values wrap".
- Repro 1: `mini.lyng`, `var i8 int8 = int8(n)` with `n = 255`. SSR gives `-1`; after `#bump` the browser gives `int8(255): 255`.
- Repro 2: `u32.lyng`:
  ```go
  n := lyn.State(-1)
  u := uint32(n)
  // <p id="u">{strconv.FormatInt(int64(u), 10)}</p>
  ```
  `lyn check` and `lyn build` pass, and SSR shows `4294967295`. Clicking the button gives (`t-nan.mjs`):
  ```
  [console.error] [Lyn] <lyn-go-app/ui/pages.U32> updating text binding 0 failed: ReferenceError: uint32 is not defined
  ```
  The text stays stale.
- Reproduced: int8 4 times, uint32 3 times (`/u32` 2 times and the first parity version once).

### DC-08: A helper used by both reactive markup and a handler loses its browser copy

- Category: Bug. Severity: Medium.
- Doc: `docs/components.md:96`: "`pluralize` is not one [a server function], because the browser runs it itself." Doc: `docs/browser-code.md:490`: "Functions defined in a `.lyng` file become server functions: the handler calls them over HTTP".
- Repro: `helper.lyng`:
  ```go
  func shout(s string) string { return strings.ToUpper(s) + "!" }
  func label(s string) string { return "label:" + shout(s) }
  // <p id="live">{label(text)}</p>
  // <button id="go" onClick={() => last = shout(text)}>go</button>
  ```
- Expected: `#live` follows the input, browser-side, while the handler either runs `shout` locally or calls the RPC.
- Actual (`t-helper.mjs`, after typing "hey"): `#live` stays at `label:HI!`, and the console shows:
  ```
  [console.error] [Lyn] <lyn-go-app/ui/pages.Helper> updating text binding 0 failed: TypeError: __pe.fn.lyn_go_app_ui_pages_shout is not a function
      at window.__pe.fn.lyn_go_app_ui_pages_label (http:
  ```
  The button sends `{"fn":"lyn-go-app/ui/pages.shout","args":["hey"]}`. Because the handler calls `shout`, it became an RPC, and the browser copy that `label` needs was dropped. `lyn check` reports nothing.
- Reproduced: `/helper` 4 times, plus once in the board, where `parseTask` was used by `previewText` and by the add handler.

### DC-09: Unexported helpers become public, unauthenticated RPC endpoints

- Category: Security. Severity: Medium.
- Doc: `docs/browser-code.md:490` (above), and `docs/components.md:96`. Nothing says that lower-case, package-private helpers become callable by anyone.
- Repro: `lyn list` after building the app:
  ```
  Server RPC Functions:
    lyn-go-app/ui/pages.shout(s: string)
    …
    lyn-go-app/ui/pages.canonRows(rows: [][]string)
  ```
  ```
  $ curl -s -X POST -H 'Content-Type: application/json' -H 'X-Lyn-Rpc: 1' -H "Origin: http://127.0.0.1:9250" http://127.0.0.1:9250/_lyn/rpc -d '{"fn":"lyn-go-app/ui/pages.shout","args":["anyone"]}'
  {"ok":true,"result":"ANYONE!"}
  $ curl … -d '{"fn":"lyn-go-app/ui/pages.canonRows","args":[[["a","b"]]]}'
  {"ok":true,"result":"1:[\"a\",\"b\"]"}
  ```
  In the first board version, the unexported validator `parseTask` was exposed the same way.
- Why it matters: helpers that were written as internal, such as validators or formatters that touch data, can be called without a session. The CSRF checks hold (DC "What held up"), but there is no authentication unless a guard comment is added. An unexported Go function looks private to a Go developer. The docs should say so plainly, or `lyn check` should warn.
- Reproduced: curl 2 times; `lyn list` 2 times.

### DC-10: NaN or ±Inf in island state silently kills the island

- Category: Bug. Severity: Medium.
- Doc: none found on non-finite floats in state. `docs/browser-code.md` covers JSON for big integers only.
- Repro: `nan.lyng`, with `ratio := lyn.State(math.Inf(1))` and `n := lyn.State(0)`, plus a `+` button that runs `n++`.
- Expected: either a check/build error, or a working island.
- Actual: the page is 200 and SSR shows `+Inf`, but the island's state script is empty:
  ```
  $ curl -s http://127.0.0.1:9250/nan | grep -o '<script[^>]*data-pe-state[^>]*>[^<]\{0,80\}</script>'
  <script type="application/json" data-pe-state="pe-e92959-0"></script>
  ```
  Clicking `+` does nothing (`t-nan.mjs`):
  ```
  /nan {"before":"+\n\n0\n\n+Inf","after":"+\n\n0\n\n+Inf","logs":["[console.error] [Lyn] <lyn-go-app/ui/pages.Nan> reading the server state (the island stays static) failed: SyntaxError: Unexpected end of JSON input …"]}
  ```
- Reproduced: `/nan` 2 times, and once in the first parity page, which had NaN/Inf inputs as state.

### DC-11: An RPC or endpoint that returns +Inf answers 200 with an empty body

- Category: Bug. Severity: Medium.
- Doc: none on non-finite results. Errors normally come back as JSON (`{"ok":false,…}` or a 4xx/5xx).
- Repro: `ui/lib/parsers.lyng` has `EvalExpr(expr string) (float64, error)`; `ui/api/api.lyng` has `POST /api/expr`.
  ```
  $ curl -s -i -X POST -H 'Content-Type: application/json' -H 'X-Lyn-Rpc: 1' -H "Origin: http://127.0.0.1:9250" http://127.0.0.1:9250/_lyn/rpc -d '{"fn":"lyn-go-app/ui/lib.EvalExpr","args":["1e308*10"]}' | grep -i "content-length\|^HTTP"
  HTTP/1.1 200 OK
  Content-Length: 0
  $ curl … -d '{"fn":"lyn-go-app/ui/lib.EvalExpr","args":["2^10"]}'
  {"ok":true,"result":1024}
  ```
  `/api/expr` with `{"expr":"1e308*10"}` also returns `HTTP/1.1 200 OK` with `Content-Type: application/json` and no body. In the browser the handler's `err` reads `lyn-go-app/ui/lib.EvalExpr() failed (HTTP 200)`.
- Expected: a JSON error (5xx), or a clear encode error in the log.
- Reproduced: curl 3 times (RPC 2 times, endpoint once); browser once.

### DC-12: Handler code is not type-checked: an invalid expression passes and empties a list

- Category: Bug. Severity: Medium.
- Doc: `docs/browser-code.md:503`: "Code outside the subset below is usually a **compile error** that points at the statement."
- Repro: the first board version, with this handler:
  ```go
  <button class="rev" onClick={() => lanes[li].Tasks = slices.Reverse(slices.Clone(lanes[li].Tasks))}>reverse</button>
  ```
  In Go, `slices.Reverse` has no result, so this is not valid Go.
- Expected: a `lyn check` or `lyn build` error.
- Actual: `lyn check` and `lyn build` both succeed. Clicking reverse empties the lane:
  ```
  reversed Todo | 2 tasks, 0 done, 3.0h open, tags [x:1] | invalid: title required | err= None
      Todo(Todo (0)):
      Doing(Doing (1)): 3=Ship[]
  ```
  Changing the code to clone, then `slices.Reverse`, then assign gives the correct order.
- Reproduced: once.

### DC-13: strconv, strings and url functions differ from Go on edge inputs

- Category: Parity. Severity: Medium.
- Doc: `docs/browser-code.md:652-654` lists `strconv.ParseFloat`, `strconv.Quote`, `strings.ToUpper`/`ToLower`/`EqualFold` as browser functions, and `:514` says "two-value forms with Go-style errors". No caveats are given.
- Repro: parity page (`strProbe`). Go (RPC) vs browser:
  ```
  pf.err=strconv.ParseFloat: parsing "1e400": value out of range | pf=Infinity
  pf.err=strconv.ParseFloat: parsing "0x1F": invalid syntax      | pf=31
  pf=-0                                                           | pf=0          ("-0")
  quote="\x00\x01\x7f"                                            | quote="\u0000\u0001<DEL raw>"
  quote="👩‍👩‍👧 é שלום"                                | quote with raw ZWJ
  pe=%3Cb%3E&amp%3B%22%27%3C%2Fb%3E                               | pe=%3Cb%3E%26amp%3B%22%27%3C%2Fb%3E   (url.PathEscape)
  upper=ß Ǆ ﬁ İ                                                   | upper=SS Ǆ FI İ
  lower=ß ǆ ﬁ i                                                   | lower=ß ǆ ﬁ i̇
  fold=true                                                       | fold=false       (EqualFold)
  ```
  The first two are the most serious: input that Go rejects is accepted in the browser, so browser validation and server validation disagree.
- Reproduced: parity page 2 times.

### DC-14: Calling a multi-value user function is not allowed in derived (render) code, and the docs don't say so

- Category: Doc gap. Severity: Medium.
- Doc: `docs/browser-code.md:514-515` lists `n, err := strconv.Atoi(s)` and `res, err := ServerFunc(...)` as supported statements, with no restriction to handlers. Two-value `strconv` does work in the component body.
- Repro: the board, with `func parseTask(s string) (Task, error)` (plain Go), called in the body as `parsed, perr := parseTask(draft)`.
- Actual (`lyn check`):
  ```
  ui/pages/board.lyng:101:22: parseTask() returns 2 values; multi-value calls are only supported in event handlers
  ```
  Through a helper:
  ```
  ui/pages/board.lyng:65:11: function previewText is called from reactive markup of Board, so it must also run in the browser: parseTask() returns 2 values; multi-value calls are only supported in event handlers
  ```
  The workaround was to return a struct with an `Err` field. The error message is good, but the rule belongs in the Statements table.
- Reproduced: 2 times.

### DC-15: `lyn check` passes, then `lyn build` fails with Go's "declared and not used"

- Category: Bug. Severity: Low.
- Doc: `docs/browser-code.md:503` (compile errors point at the statement). `lyn check` is presented as the pre-build check.
- Repro: in the board body, `parsed := parseTask(draft)`, where `parsed` is read only inside an `onClick` handler.
- Actual: `lyn check` reports no problems, then the build fails:
  ```
  # lyn-go-app/ui/pages
  ui/pages/board.lyng:114: declared and not used: parsed
  go build failed: exit status 1
  ```
  `_ = parsed` fixes it. This is ordinary Go code in the source, used by a handler, so the server half should not count it as unused (or `check` should report it).
- Reproduced: once.

### DC-16: The two-value form `r, err := F()` requires F to return `(T, error)`, which the docs don't say

- Category: Doc gap. Severity: Low.
- Doc: `docs/browser-code.md:515`: "`res, err := ServerFunc(...)` | the RPC is awaited; a failure sets `err` instead of throwing".
- Repro: `func EchoFloat(x float64) string`, then in a handler `r, err := EchoFloat(whole[0])`.
- Actual (`lyn check`):
  ```
  ui/pages/mini.lyng:41:12: assignment mismatch: 2 variables but EchoFloat() returns 1 values
  ```
  The table reads as if the `err` comes from the RPC transport, for any server function. In fact the function must declare `error`.
- Reproduced: once.

### DC-17: Keyed rows keep their elements on reorder, but focus is lost

- Category: Bug. Severity: Low.
- Doc: `docs/components.md:287`: "With keys, the browser matches rows by key when rows are added, removed or reordered: each row keeps its own elements, including focus and text typed into an `<input>` in it."
- Repro: `board.lyng`, `<li key={t.ID}>` with an input `.title`. Focus row 1's input, then click the lane's reverse button with `element.click()` (which doesn't move focus). Script: `t-keys.mjs`.
- Actual:
  ```
  focus before: 1
  after up(2): ["2:m2/t2","1:m1/t1","3:m3/t3"] focus: 1
  after reverse: ["1:m1/t1","2:m2/t2","3:m3/t3"] focus: undefined
  ```
  The marks show the same DOM elements survived. `document.activeElement` is no longer inside any row after reverse, although moving one row with `up` kept focus.
- Reproduced: 3 times (`t-board.mjs` once, `t-keys.mjs` 2 times).

### DC-18: A browser update of `srcset` doesn't ignore embedded whitespace

- Category: Security. Severity: Low.
- Doc: `docs/browser-code.md:677-680`: URL attributes including `srcset` "refuse `javascript:`, `vbscript:` and `data:` URLs (ignoring embedded whitespace / control characters) both on the server and when the browser updates them".
- Repro: `xss.lyng` cycles payloads through state into `href`, `src`, `srcset`, `action` and `formaction` (`t-xss.mjs`). For payload step 4, `" jav\tascript:alert(5)"`:
  ```
  "h": "about:invalid#lyn-unsafe-url", "i": "about:invalid#lyn-unsafe-url", "srcset": " jav\tascript:alert(5)", "f": "about:invalid#lyn-unsafe-url", "fa": "about:invalid#lyn-unsafe-url"
  ```
  Plain `javascript:alert(4)` was refused in `srcset`. Modern browsers don't run `javascript:` from `srcset`, and no dialog fired, so this is defence in depth only.
- Reproduced: once.

### DC-19: `<iframe src>` accepts `data:image/svg+xml`

- Category: Security. Severity: Low.
- Doc: `docs/browser-code.md:679-680`: "`src`, `poster` and `srcset` allow `data:image/*`".
- Repro: `xss.lyng`, `<iframe src={custom}>`, where `custom` is typed by the user (`t-xss.mjs`):
  ```
  {"custom": "data:image/svg+xml,<svg onload=alert(1)>", "hc": "about:invalid#lyn-unsafe-url", "iframe": "data:image/svg+xml,<svg onload=alert(1)>", …}
  ```
  For `<img>`, `data:image/*` is harmless. In an `<iframe>`, an SVG document runs its script (in an opaque origin). No dialog fired in Chrome 159. This matches the doc's wording but is probably not intended: the `data:image/*` exception should apply to image-like elements only.
- Reproduced: once.

### DC-20: `lyn.FormatNumber(±Inf, 2)` gives `+,Inf` and `-+,Inf`

- Category: Bug. Severity: Low.
- Doc: `lyn.FormatNumber` is listed at `docs/browser-code.md:658`; the docs don't cover non-finite input.
- Repro: SSR of the first parity page, `lyn.FormatNumber(x, 2)` for `math.Inf(1)` and `math.Inf(-1)`:
  ```
  … ¦ pow=+Inf ¦ fmtnum=+,Inf</li><li>v=-Inf ¦ … ¦ fmtnum=-+,Inf</li><li>v=NaN ¦ … ¦ fmtnum=NaN
  ```
- Expected: `+Inf`/`-Inf` (or `∞`), as with NaN.
- Reproduced: once (server side).

### DC-21: `lyn.Query` inside a `//lyn:route` endpoint returns the default

- Category: Doc gap. Severity: Low.
- Doc: `lyn.Query`/`QueryInt` appear only in page examples (`docs/ui-kit.md:444`, `docs/db.md:250`, `docs/mail.md:446`). No doc says whether they work in endpoints.
- Repro: `ui/api/api.lyng`, `GetQuery`, `//lyn:route GET /api/query`, which returns `lyn.Query("tag", "none")` next to `lyn.Request(ctx).URL.Query()`:
  ```
  $ curl -s "http://127.0.0.1:9250/api/query?tag=a&tag=b"
  {"first":"none","joined":"a|b","keys":["tag"],"raw":"tag=a&tag=b","tags":["a","b"],"values":{"tag":["a","b"]}}
  ```
  `lyn.Query` silently returns the default (`none`) although `tag=a` is present. The one-argument form works on a page (`qone.lyng`). Either `lyn.Query` should work in endpoints, or the docs should say "pages only" and point to `lyn.Request(ctx)`.
- Reproduced: curl 3 times, `lyn.Call` from the browser once.

### DC-22: How `bool` and nil pointers render as text children is undocumented

- Category: Doc gap. Severity: Low.
- Repro: `deep.lyng`:
  ```
  $ curl -s http://127.0.0.1:9250/deep | grep -o '<li id="e-\(nilptr\|nil\|bool\)"[^<]*</li>'
  <li id="e-nilptr">nil ptr: [&lt;nil&gt;]</li>
  <li id="e-nil">nil: []</li>
  <li id="e-bool">bools:  </li>
  ```
  `{true}`/`{false}` render nothing (React-like), while a nil `*int` renders Go's `<nil>`. Both are reasonable, but neither is in components.md. A Go developer would expect `true`/`false`.
- Reproduced: curl 3 times.

### DC-23: llms.txt says never to reassign a `lyn.LiveChannel` variable, but live.md does it

- Category: Doc wrong. Severity: Low.
- Doc: `llms.txt:73`: "never reassign `lyn.Live` / `lyn.LiveChannel` variables directly". Doc: `docs/live.md:57-62`, in the quickstart: `total := lyn.LiveChannel("votes", start)` … `<button onClick={() => total = Vote()}>Vote</button>`.
- Repro: `poll.lyng` follows live.md (`total = Vote()` in the handler). It works: the clicking tab updates at once, and another tab updates within about 0.9 s through the channel (`t-live.mjs`). One of the two docs is wrong. An AI assistant given llms.txt would avoid the pattern the quickstart teaches.
- Reproduced: once (live test).

### DC-24: dev.md says panics aren't logged outside development, but they are

- Category: Doc wrong. Severity: Low.
- Doc: `docs/dev.md:433`: "Outside development Lyn does not write the panic to the log today, so reproduce the problem locally under `lyn serve`".
- Repro: the built binary with no `LYN_HOT` (`./dist/app`). Request `GET /api/panic` (writes to a nil map) and the `/boom` page in panic mode. The client gets a plain 500 as documented, but the server log has:
  ```
  2026/12/17 15:05:58 lyn: panic serving GET /api/panic: assignment to entry in nil map
  goroutine 276 [running]:
  runtime/debug.Stack()
  	/opt/homebrew/Cellar/go/1.27.5/libexec/src/runtime/debug/stack.go:26 +0x64
  …
  2026/12/17 15:09:52 lyn: panic serving GET /boom: runtime error: index out of range [3] with length 0
  ```
  5 panics were logged in total. The behaviour is better than the doc; the doc is out of date.
- Reproduced: 5 log entries (1 for `/api/panic`, 4 for `/boom`).

### DC-25: There is no comparator sort in browser code, and no guidance for sorting structs

- Category: Doc gap. Severity: Low.
- Doc: `docs/browser-code.md:656` lists `slices.Sort` and `slices.Sorted`; `sort.Slice` and `slices.SortFunc` are absent. No doc says how to sort a slice of structs by a field in reactive code. Sortable tables are a common need.
- Repro: `clienttable.lyng` needed a workaround: build `"key\x00id"` strings, run `slices.Sort` on them, then map back to rows. It works (10k rows sorted in about 80-95 ms), but a user would only discover the workaround by trial. A short "Sorting structs" recipe, or `slices.SortFunc` support, would close the gap.
- Reproduced: not applicable (design gap); the workaround was verified in every client-table run.

## 3. What held up

- **Deep nesting and recursion:** 10 levels of children with a reactive island at the bottom work. A recursive `Tree` of 1948 nodes at depth 60 renders in about 5 ms (176 KB). The if/else-if chain, nested loops with `continue`/`break`, and a 3-deep `lyn.Map` all match Go.
- **Server-side edge values:** NaN, ±Inf, -0, 2^53+1, and int64 min/max render as Go does in SSR (apart from DC-20).
- **The island's int64 state:** a big int64 state increments exactly, and `bigN++` wraps at MaxInt64 like Go.
- **Server table with 10k rows:** about 20-25 ms SSR (932 KB). Filters and sorts work. Bad `page`/`per` values are clamped, and `page=99999999999999999999` gives the default. An XSS payload in `q` is escaped.
- **Client table with 10k rows:**
  - Filter: 7-15 ms per keystroke; 19 keystrokes took 490 ms.
  - Sort or page change: 80-95 ms.
  - First load: 361 ms.
- **Kanban (nested state):**
  - Add, validation, edit, up, move, delete, tags and filter are all correct, with 0 RPCs.
  - Keys keep element identity (focus aside, DC-17).
  - 50 rapid clicks gave exactly 50 tags.
- **Wizard:**
  - The session is per browser; two isolated browsers ran concurrently without leaking state.
  - Validation messages work.
  - Opening `/wizard/step3` directly redirects to step 2.
  - The Done page escapes HTML, and the back button works.
  - A handler can chain an RPC, then `Summary`, then `lyn.Navigate`.
- **Auth:**
  - A guest gets `302` to `/login`, and wrong credentials show "Invalid credentials".
  - The session cookie is HttpOnly (`document.cookie` is empty).
  - A user name containing `<script>` is escaped.
  - A guest call to an `//lyn:auth` RPC gets 401 JSON. Logout works.
  - `//lyn:ratelimit 10 60` returns 429 on the 11th attempt.
- **RPC protections:**
  - These are rejected with 403: a missing `X-Lyn-Rpc` header, a mismatched `Origin`, and `Sec-Fetch-Site: cross-site`.
  - `text/plain` gets 415, and an unknown function gets 404.
  - These get 400: wrong types, a missing argument, too many arguments, malformed JSON.
  - Named arguments as a map work.
  - Variadic calls work: no arguments gives 0, three gives 6, and a spread slice gives 30.
- **Endpoints:**
  - A body over 1 MiB gets 413 (for both endpoints and RPC), and just under 1 MiB is accepted.
  - Control characters round-trip.
  - A struct nested 1000 deep is OK, and a 100k-deep one gets 413.
  - JSON nested 1000 deep parses in 1.2 ms, and 20000 deep gets 400 "exceeded max depth".
  - Validation errors are 422 with exactly the shapes in validate.md.
  - A cross-site endpoint call gets 403 unless an `Authorization` header is set.
  - A 100k URL gets 431, and a panic gets 500 JSON.
- **Uploads:**
  - The extension rule gives 422, the size rule gives 422, a 34 MB body gives 413, and a missing field gives 400.
  - A path-traversal filename is reduced to `passwd.csv`, a filename with control characters gives 400, and `....` falls back to `upload.bin`.
  - A PNG is sniffed as `image/png`.
  - A `lyn.Call` upload with `progress` works and shows the 422 message; `lyn.Call` GET autoload works.
- **Live:**
  - A second tab updates in about 0.9 s.
  - 40 concurrent votes ended with both tabs showing 45.
  - An unregistered channel and a channel the guard denies both get 403.
- **Performance:**
  - 200 parallel RPCs took 86 ms, and 200 serial ones 72 ms.
  - 200 parallel CSV parses of 120 KB took 648 ms.
- **XSS:**
  - All 13 payloads are escaped in text, attributes, `<title>`, and the state JSON (`<`).
  - `javascript:`, `vbscript:` and `data:` become `about:invalid#lyn-unsafe-url` in SSR and in browser updates, including tab-obfuscated `href` (srcset aside, DC-18).
  - The style map escapes `;{}`.
  - No dialog fired.
  - A 1 MB string state updated in 111 ms.
- **SPA navigation:**
  - Layout state survives navigation, and titles update.
  - The 404 page works through SPA navigation, and a panic falls back to a full 500 page.
  - Back and forward are correct.

## 4. Not tested

- `lyn serve`, HMR and Studio. Its inner app binds a random port, which would be outside my allowed range (9250-9259), so I used `lyn build` plus the binary with `LYN_ADDR`. Debug-mode behaviour (panic page, source maps) is untested.
- `lyn test` / `lyn cover`, and the db, queue, mail and storage packages.
- `USERGUIDE.md`. Many docs link to it, but it is not on the allowed reading list, so I did not open it. Anything documented only there was invisible to me.
- Intermediate upload progress values: on localhost the upload finishes too fast to see values between 0 and 100.
- Whether the `data:image/svg+xml` iframe (DC-19) or the `srcset` value (DC-18) can execute in any browser other than Chrome 159.
- Multi-instance or production deployment (TLS, a proxy, `Secure` cookies).

## 5. Environment

- macOS, Darwin 25.6.0, arm64.
- Go 1.27.5 (`/opt/homebrew/bin/go`).
- Node v24.11.0, used for the CDP test drivers.
- Google Chrome 159.0.8154.60, headless, with its debugging port on 9259.
- Lyn: `lyn-go v0.3.0 (v0.3.1-0.20261217040503-d78a55c0acaf) go1.27.5 darwin/arm64`. The CLI was built from the worktree with `go build -o … ./cmd/lyn`, as in the README quickstart.
- App: created with `lyn new lyn-go-app`, with `replace github.com/lynjsx/lyn-go => <worktree>` in `go.mod`. Built with `lyn check && lyn build --out=./dist/app` and run as `LYN_ADDR=127.0.0.1:9250 ./dist/app`.
- Ports used: 9250 (app) and 9259 (Chrome DevTools) only.

## 6. Reading log

Files opened, in order. Everything inside the worktree is on the allowed list.

1. `BRIEF.md` (the challenge brief, outside the worktree)
2. `README.md`
3. `llms.txt`
4. `SECURITY.md`
5. `docs/README.md`
6. `docs/tutorial.md`
7. `docs/browser-code.md`
8. `docs/components.md`
9. `docs/glossary.md`
10. `docs/validate.md`
11. A grep of headings over `docs/auth.md`, `docs/lyntest.md`, `docs/dev.md`, `docs/config.md`, `docs/live.md` and `docs/storage.md`
12. `docs/auth.md` lines 1-500 and 1188-1517
13. `docs/lyntest.md` lines 585-660 and 757-901
14. `docs/live.md` lines 1-100, 695-760 and 833-860
15. `docs/storage.md` lines 783-830
16. `docs/dev.md` lines 1-80 and 357-450
17. A grep of `docs/*.md` for `PageRedirect` and the `lyn.Query` helpers
18. `docs/ui-kit.md` lines 436-460
19. While writing this report, I re-read the quoted lines of `docs/browser-code.md`, `docs/components.md`, `docs/dev.md`, `docs/live.md` and `llms.txt` to quote them exactly.

I also ran `wc -l` and `find docs` over the docs, and `ls` of the worktree's top level. I did not open `USERGUIDE.md`, the worktree's `go.mod`, or anything under `cmd/`, `lyn/`, `src/`, `examples/`, `integration/`, `reports/` or `editors/`. I also did not open the app's `.lyn-cache` or the Go module cache. What I saw of the framework's internals came only from HTTP responses (served HTML and JS), console output and CLI messages.
