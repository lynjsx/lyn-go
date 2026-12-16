# Browser code in `.lyng` components

Event handlers, reactive markup (`{count}`, `class={...}`, conditional / `lyn.Map` blocks) and the
values they read are compiled from Go to JavaScript. This page lists what that Go subset supports and
how it maps to Go semantics. Anything outside the subset is a **compile error** pointing at the
statement; Lyn never emits JavaScript that silently behaves differently.

## Statements

| Go | Browser |
|----|---------|
| `x := v`, `x = v`, `x++`, `x--` | yes |
| `x op= v` for `+ - * / % & \| ^ << >> &^` | yes |
| `var x T`, `var a, b = 1, 2`, `const k = 3` | yes; `var x T` gets Go's zero value for `T` (structs get their JSON shape) |
| `a, b := b, a` / `a, b = b, a` | parallel assignment, like Go |
| `v, ok := m[k]` | comma-ok map lookup |
| `n, err := strconv.Atoi(s)` (also `ParseInt`, `ParseFloat`, `ParseBool`) | two-value forms with Go-style errors |
| `res, err := ServerFunc(...)` | the RPC is awaited; a failure sets `err` instead of throwing (see below) |
| `if init; cond {}`, `for`, `for range xs`, `for range 10`, `for i, v := range xs` | yes |
| `switch`, `switch x := f(); x {}`, `case a, b:`, `default:` | yes (cases don't fall through, like Go) |
| `break`, `continue`, `return` | yes; **labelled** `break L`/`continue L` are rejected |
| `go`, `defer`, `select`, `goto`, `fallthrough`, channels, `type`, grouped `var ( ... )`, bare `{ }` blocks | compile error |
| `&x`, `*p` | `x` / `p` (JavaScript objects are already references) |

Statements end at a newline or `;`, as in Go. `x := 1 y := 2` on one line is an error.

## Errors from server functions

```go
res, err := Save(name)
if err != nil {
    msg = err.Error()        // the server's message
    return
}
```

`err` is `nil` on success. On failure it is an object with `Error()`, `message`, `status` (HTTP status)
and `data` (the server error payload). A single-result call `x := Save(name)` still throws on failure
(the island reports it via `lyn:error`).

A **variadic** server function works as in Go: `Sum(label, 1, 2, 3)`, `Sum(label, xs...)` and
`Sum(label)` all call it. The browser sends the variadic arguments as one JSON array
(`["label",[1,2,3]]`), which is also the shape to use when calling it over HTTP; leaving that array
out means no values. (A `//lyn:route` endpoint can't be variadic: use a slice parameter.)

A server function can't be called inside a callback that must return synchronously
(`lyn.Filter(xs, func(x T) bool { return Check(x) })`): that is a compile error; call it in the
handler body first.

## Values computed from state ("derived values")

Locals of the component body that depend on state — including ones assigned under conditions or in
loops — are recomputed in the browser whenever state changes:

```go
label := "none"
if page > 1 {
    label = "some"
}
```

All derived locals of a component are computed together, once per state change (memoised), and every
binding reads the result. Side-effect-free calls in those statements (logging, etc.) stay
server-side. Restrictions, each reported at compile time:

- assigning a derived value from a handler (`d = 3`): make it a `lyn.State` instead;
- a **parameter** reassigned depending on state (`if big { size = 2 }`): copy it into a new local;
- a `lyn.Node` value (e.g. `children`) can't be re-rendered by the browser: keep it outside reactive
  markup and toggle visibility (`hidden={!open}`) instead.

## Local handlers

`h := func() { ... }` in the component body is compiled once, from that func literal. Reassigning it
(`if n > 10 { h = reset }`, or `h = g` in another handler) is a compile error, because the browser
would keep running the original; choose inside one handler instead:

```go
h := func() {
    if n > 10 {
        n = 0
    } else {
        n++
    }
}
```

An unconditional top-level `h = func() { ... }` simply replaces it (the markup sees the last one, as
in Go), and a new `h := ...` in an inner scope is a different variable.

## Types and data

- Struct fields are accessed by their **JSON names**, resolved from the static type of the value
  (`json:"..."` tags, `json:"-"` excluded, embedded structs promoted). DOM values (`e.target.value`)
  are never renamed. Values whose type the compiler can't see fall back to a field name only when every
  struct in the project agrees on its JSON key.
- Composite literals zero omitted fields: `Item{}` is `{"id":0,"title":""}` in the browser.
- Integer `/` truncates (`7/2 == 3`), as do `/=`; `%` follows Go's sign rules.
- Bitwise operators `&`, `|`, `^`, `&^`, `<<`, `>>` and unary `^x` use Go's precedence and the
  integer width of the operand's type: `1 << 40` works, `^uint8(0)` is `255`, `int8` and `uint32`
  values wrap, `>>` is arithmetic for signed types, and a negative shift count panics. `int64`/`uint64`
  results beyond ±2^53 are exact decimal strings, as with arithmetic.
- **64-bit integers** (`int`, `int64`, `uint`, `uint64`, `uintptr`): integers beyond JavaScript's
  exact range (±2^53) arrive from the server as exact decimal strings (a one-time console warning
  names the component), and arithmetic, unary minus, ordering and `int(x)` conversions on these types
  use exact 64-bit math (with Go's wrap-around), returning a number while the result fits and a
  decimal string otherwise. Integer literals beyond ±2^53 are compiled to such strings too. Server
  functions accept the strings for `int`/`int64`/`uint`/`uint64` parameters. Sized types (`int32`,
  `uint8`, ...) can't exceed 2^53 and use plain JavaScript numbers.
- Strings index and slice by **UTF-8 byte**, as in Go: `s[1]` is a byte, `s[1:3]` a byte range.
  `for i, r := range s` yields byte offsets and runes.

## Markup

- `{Badge(n)}` (a call of a `.lyng` component, or any `lyn.Node` value) renders as markup, also when
  it depends on state. A component re-rendered by the browser must end with a single
  `return <markup>`; early returns are rejected.
- A static `lyn.Map` whose items use the loop variable in a handler or in a state-dependent expression
  is rendered as a reactive block automatically (the iterated slice is shipped with the island).
  `rows := lyn.Map(...)` declared at the top of the component and used once as `{rows}` in the
  markup compiles exactly like the inline form. If moving it into the markup could change what Go
  computes (it is used twice or in Go code, or the slice it reads is assigned, changed in place,
  passed to a function or has its address taken before the markup), it is rejected; write it inline.
- Children an island passes to another island stay bound to the island that wrote them.
- `<style>` and `<script>` text is raw (`a > b` stays `a > b`); write CSS with braces as a string,
  `<style>{"p { color: red }"}</style>`, since `{` starts an expression in JSX.

## URL attributes and raw HTML

`href`, `src`, `action`, `formaction`, `xlink:href`, `poster`, `cite`, `background`, `ping`, `srcset`,
`longdesc`, `manifest`, `codebase`, `dynsrc` and `lowsrc` refuse `javascript:`, `vbscript:` and `data:`
URLs (ignoring embedded whitespace / control characters) both on the server and when the browser
updates them; `src`, `poster` and `srcset` allow `data:image/*`. A refused URL becomes
`about:invalid#lyn-unsafe-url`. Client-side navigation refuses such URLs too.

`html={...}` sets `innerHTML` **without sanitising** — it is the explicit raw-HTML escape hatch; only
pass trusted or sanitised HTML.
