# Browser code in `.lyng` components

A `.lyng` component is a Go function that returns markup. The server runs it once per request and sends finished HTML ([SSR](glossary.md#ssr)). The parts that must react to the user — event handlers such as `onClick`, values shown with `{count}`, `class={...}`, and lists or conditions that depend on [reactive state](glossary.md#reactive-state) — are compiled from Go to a small JavaScript file that runs in the browser. This page explains which Go you can write in those parts, how it behaves, and what to do when something is not supported.

Use browser code for anything that should feel instant: typing, toggling, filtering, counting. Use a [server function (RPC)](glossary.md#server-function-rpc) for anything that needs the database, secrets or other users' data: the browser calls it, and it runs on the server.

New to components, `lyn.State` and props? Read [components.md](components.md) first. This page covers what happens to that code in the browser.

**Contents:** [Quick start](#quick-start) · [What runs where](#what-runs-where) · [Use cases](#use-cases) · [Common mistakes](#common-mistakes) · [FAQ](#faq) · [Reference](#reference)

## Quick start

A page with a text box that greets the user as they type. Create `ui/pages/hello.lyng` in your app (for example one made with `lyn new my-app`):

```go
package pages

import (
	"strings"

	"github.com/lynjsx/lyn-go/lyn"
)

func Hello() lyn.Node {
	name := lyn.State("") // reactive state: the page updates when it changes

	// A "derived value": computed from state, so the browser recomputes it on every change.
	greeting := "Hello, stranger!"
	if strings.TrimSpace(name) != "" {
		greeting = "Hello, " + strings.TrimSpace(name) + "!"
	}

	return (
		<main>
			<input value={name} onInput={(e) => name = e.target.value} placeholder="Your name" />
			<p>{greeting}</p>
			<p>{len(name)} characters</p>
		</main>
	)
}
```

Run it from the app folder:

```bash
lyn check          # finds most mistakes before you run anything
lyn serve          # dev server with live reload
```

Open `http://127.0.0.1:8080/hello` (or the port you passed with `--port`). The first paint is HTML from the server. As you type, the browser runs the compiled `onInput` handler, sets `name`, and recomputes `greeting` and `len(name)`. No request goes to the server.

## What runs where

| Code in a component | Runs on the server | Runs in the browser |
|---|---|---|
| The component body (everything before `return`) | yes, once per request | only the lines that read state ([derived values](glossary.md#derived-value)) |
| `{expr}` in markup | yes, for the first HTML | yes, again whenever `expr` reads state that changed |
| Event handlers (`onClick={() => ...}`) | no | yes, on every event |
| An **exported** Go function from a `.lyng` file that a handler calls (e.g. `Save(x)`) | yes, as an RPC | no: the browser sends a request to `POST /_lyn/rpc` and waits |
| An **unexported** function (e.g. `slugify(x)`) | yes, where Go code calls it | yes, as a copy compiled to JavaScript; never as an RPC |

A component that has state or handlers is an [island](glossary.md#island): its HTML carries its state, and the browser script takes over that part of the page ([hydration](glossary.md#hydration)). A component without state or handlers ships no JavaScript at all.

## Use cases

Each snippet is a complete file. Put pages in `ui/pages/` and shared components in `ui/components/`. Imports of your own packages start with the module name from your `go.mod` (`app` in these examples).

### Filter a list as the user types

Use this for search boxes over data you already send with the page (up to a few thousand rows).

`ui/pages/team.lyng`:

```go
package pages

import (
	"strings"

	"github.com/lynjsx/lyn-go/lyn"
)

type Member struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
	Role string `json:"role"`
}

// In a real app this would come from a database.
func listTeam() []Member {
	return []Member{
		{ID: 1, Name: "Ana Cruz", Role: "Designer"},
		{ID: 2, Name: "Ben Ito", Role: "Backend"},
		{ID: 3, Name: "Chloe Ng", Role: "Frontend"},
	}
}

func Team() lyn.Node {
	// Runs once on the server. Because browser code reads `people`, Lyn sends
	// its value to the browser with the page.
	people := listTeam()
	query := lyn.State("")

	// Recomputed in the browser on every keystroke, because it reads `query`.
	q := strings.ToLower(strings.TrimSpace(query))
	visible := lyn.Filter(people, func(m Member) bool {
		return q == "" || strings.Contains(strings.ToLower(m.Name), q) || strings.Contains(strings.ToLower(m.Role), q)
	})

	return (
		<main>
			<input type="search" placeholder="Search people..." value={query} onInput={(e) => query = e.target.value} />
			<p>{len(visible)} of {len(people)} people</p>
			<ul>
				{lyn.Map(visible, func(m Member) lyn.Node {
					return <li key={m.ID}><b>{m.Name}</b> ({m.Role})</li>
				})}
			</ul>
		</main>
	)
}
```

`key={m.ID}` lets the browser keep the right `<li>` when the list changes. Use a stable ID, not the position in the list.

### Validate a form, then save it on the server

Use this for sign-up, contact and settings forms: check the input in the browser for fast feedback, then let the server check again and save.

`ui/pages/signup.lyng`:

```go
package pages

import (
	"context"
	"net/http"
	"strings"

	"github.com/lynjsx/lyn-go/lyn"
)

// SaveSignup runs on the server. The browser calls it through POST /_lyn/rpc.
// ctx is filled in by Lyn; the browser only sends email.
func SaveSignup(ctx context.Context, email string) (string, error) {
	email = strings.TrimSpace(email)
	if !strings.Contains(email, "@") {
		// Always re-check on the server: browser checks can be skipped.
		return "", lyn.NewRpcError("Please enter a valid email", http.StatusUnprocessableEntity)
	}
	return "Thanks! We sent a link to " + email, nil
}

func Signup() lyn.Node {
	email := lyn.State("")
	errMsg := lyn.State("")
	okMsg := lyn.State("")
	saving := lyn.State(false)

	return (
		<form onSubmit={(e) => {
			e.preventDefault() // stop the browser from reloading the page
			errMsg = ""
			okMsg = ""
			if !strings.Contains(email, "@") {
				errMsg = "That doesn't look like an email address"
				return
			}
			saving = true
			msg, err := SaveSignup(email)
			saving = false
			if err != nil {
				errMsg = err.Error() // the message from lyn.NewRpcError
				return
			}
			okMsg = msg
			email = ""
		}}>
			<input type="email" value={email} onInput={(e) => email = e.target.value} placeholder="you@example.com" />
			<button type="submit" disabled={saving}>{saving ? "Saving..." : "Sign up"}</button>
			{errMsg != "" ? <p class="error">{errMsg}</p> : nil}
			{okMsg != "" ? <p class="ok">{okMsg}</p> : nil}
		</form>
	)
}
```

The handler waits for `SaveSignup` to answer. While it waits, the page shows `saving = true` ("Saving..." and a disabled button). With the two-value form `msg, err := ...`, a failed call sets `err` instead of stopping the handler.

### Turn text input into a number

Use `strconv` when a text box holds a number (prices, quantities). The two-value forms return a Go-style error for bad input.

`ui/pages/tip.lyng`:

```go
package pages

import (
	"fmt"
	"strconv"

	"github.com/lynjsx/lyn-go/lyn"
)

func Tip() lyn.Node {
	billText := lyn.State("50")
	percent := lyn.State(15)

	// Two-value ParseFloat works in the browser and returns a Go-style error.
	bill, err := strconv.ParseFloat(billText, 64)
	tip := 0.0
	if err == nil {
		tip = bill * float64(percent) / 100
	}

	return (
		<main>
			<label>Bill <input value={billText} onInput={(e) => billText = e.target.value} /></label>
			<select value={lyn.Str(percent)} onChange={(e) => percent = lyn.Int(e.target.value)}>
				<option value="10">10%</option>
				<option value="15">15%</option>
				<option value="20">20%</option>
			</select>
			{err != nil ? <p class="error">Enter a number, like 42.50</p> : <p>Tip: {fmt.Sprintf("%.2f", tip)}</p>}
		</main>
	)
}
```

DOM values such as `e.target.value` are always strings. `lyn.Int` and `lyn.Str` convert without an error value; use `strconv` when you need to know that the input was bad.

### Add an item when the user presses Enter

Use `onKeyDown` and `e.key` for keyboard shortcuts. A local handler (`add := func() {...}`) lets two events share the same code.

`ui/pages/checklist.lyng`:

```go
package pages

import (
	"slices"
	"strings"

	"github.com/lynjsx/lyn-go/lyn"
)

func Checklist() lyn.Node {
	items := lyn.State([]string{"Pack charger"})
	draft := lyn.State("")

	add := func() {
		text := strings.TrimSpace(draft)
		if text == "" {
			return
		}
		items = append(items, text)
		draft = ""
	}

	return (
		<main>
			<input
				value={draft}
				placeholder="Add an item and press Enter"
				onInput={(e) => draft = e.target.value}
				onKeyDown={(e) => {
					if e.key == "Enter" {
						add()
					}
				}}
			/>
			<button onClick={add}>Add</button>
			<ul>
				{lyn.MapIndexed(items, func(i int, text string) lyn.Node {
					return (
						<li key={i}>
							{text}
							<button onClick={() => items = slices.Concat(items[:i], items[i+1:])}>Remove</button>
						</li>
					)
				})}
			</ul>
		</main>
	)
}
```

`slices.Concat` builds a new slice without item `i`. `slices.Delete` has no browser version (see [the function list](#standard-library-and-lyn-helpers-in-the-browser)).

### Show totals for a shopping cart

Use derived values for anything computed from state: totals, counts, "free shipping" rules. Struct fields work as in Go.

`ui/pages/cart.lyng`:

```go
package pages

import (
	"fmt"

	"github.com/lynjsx/lyn-go/lyn"
)

type CartLine struct {
	SKU   string  `json:"sku"`
	Name  string  `json:"name"`
	Price float64 `json:"price"`
	Qty   int     `json:"qty"`
}

func Cart() lyn.Node {
	lines := lyn.State([]CartLine{
		{SKU: "TEA-1", Name: "Green tea", Price: 4.50, Qty: 1},
		{SKU: "MUG-2", Name: "Mug", Price: 12.00, Qty: 2},
	})

	// Derived values: recomputed in the browser whenever `lines` changes.
	subtotal := lyn.SumBy(lines, func(l CartLine) float64 { return l.Price * float64(l.Qty) })
	shipping := 5.0
	if subtotal >= 30 {
		shipping = 0 // free shipping over 30
	}
	total := subtotal + shipping

	return (
		<main>
			<ul>
				{lyn.MapIndexed(lines, func(i int, l CartLine) lyn.Node {
					return (
						<li key={l.SKU}>
							{l.Name} × {l.Qty}
							<button onClick={() => lines[i].Qty++}>+</button>
							<button onClick={() => lines[i].Qty = max(0, lines[i].Qty-1)}>−</button>
						</li>
					)
				})}
			</ul>
			<p>Subtotal: {fmt.Sprintf("$%.2f", subtotal)}</p>
			<p>Shipping: {shipping == 0 ? "free" : fmt.Sprintf("$%.2f", shipping)}</p>
			<p><b>Total: {fmt.Sprintf("$%.2f", total)}</b></p>
		</main>
	)
}
```

Changing a field inside state (`lines[i].Qty++`) updates the page, just as assigning a whole new slice would.

### Switch between tabs

Use `switch` in the component body to pick values by state. As in Go, cases don't fall through.

`ui/pages/plans.lyng`:

```go
package pages

import "github.com/lynjsx/lyn-go/lyn"

func Plans() lyn.Node {
	tab := lyn.State("monthly")

	price := 0
	note := ""
	switch tab {
	case "monthly":
		price = 12
		note = "Cancel any time"
	case "yearly":
		price = 120
		note = "Two months free"
	default:
		note = "Pick a plan"
	}

	return (
		<main>
			<nav>
				<button class={tab == "monthly" ? "active" : ""} onClick={() => tab = "monthly"}>Monthly</button>
				<button class={tab == "yearly" ? "active" : ""} onClick={() => tab = "yearly"}>Yearly</button>
			</nav>
			<p>${price} – {note}</p>
		</main>
	)
}
```

### Let a child component run the parent's handler

Use a `lyn.Handler` prop when a reusable component (a button, a dialog) must trigger code that belongs to the page. ([components.md](components.md) covers props in general.)

`ui/components/confirm_button.lyng`:

```go
package components

import "github.com/lynjsx/lyn-go/lyn"

// ConfirmButton asks "Are you sure?" before it runs the parent's handler.
// onConfirm is a lyn.Handler: an event handler written by the parent component.
func ConfirmButton(label string, onConfirm lyn.Handler) lyn.Node {
	asking := lyn.State(false)

	// Both parts are rendered once and shown or hidden, so the parent's handler
	// stays attached to the "Yes" button.
	return (
		<span>
			<button hidden={asking} onClick={() => asking = true}>{label}</button>
			<span hidden={!asking}>
				Are you sure?
				<button onClick={onConfirm}>Yes</button>
				<button onClick={() => asking = false}>No</button>
			</span>
		</span>
	)
}
```

`ui/pages/inbox.lyng`:

```go
package pages

import (
	"github.com/lynjsx/lyn-go/lyn"

	"app/ui/components"
)

func Inbox() lyn.Node {
	messages := lyn.State(3)

	return (
		<main>
			<p>{messages} messages</p>
			<components.ConfirmButton label="Delete all" onConfirm={() => messages = 0} />
		</main>
	)
}
```

The handler `() => messages = 0` still belongs to `Inbox`, so it changes `Inbox`'s state even though the child's button runs it.

## Common mistakes

**The browser console shows `ReferenceError: team is not defined`.**
Cause: browser code reads a package-level variable (`var team = ...`). Package variables are not sent to the browser, and `lyn check` doesn't catch this yet.
Fix: copy the value into a local in the component body (`people := team`, or `people := listTeam()`). Lyn sends the locals that browser code reads with the page.

**`lyn check` says `slices.Delete() has no browser version, so it can't run in browser code`.**
Cause: browser code calls a function that has no browser version, such as `slices.Delete`, `strings.Title`, `time.Now`, `cap` or `copy`.
Fix: use a function from [the list below](#standard-library-and-lyn-helpers-in-the-browser) (for example `slices.Concat(items[:i], items[i+1:])` instead of `slices.Delete`), or move the work into a server function.

**`lyn check` says `slugify() is unexported, so it is not a server function, and it can't run in the browser either`.**
Cause: a handler calls an unexported function that uses something the browser doesn't have (the database, `os`, a package without a browser version). Only exported functions are server functions; an unexported one is a helper that runs where it is called.
Fix: export it (`Slugify`) to make it a server function, and guard it (`//lyn:auth`, `//lyn:permission`) if it needs a signed-in user, since anyone can call a server function over HTTP. Or keep the helper to code the browser can run.

**`lyn check` says `assignment mismatch: 2 variables but EchoFloat() returns 1 values`.**
Cause: the two-value form `r, err := F(x)` needs `F` to return `(T, error)`, as in Go. The `err` is `F`'s own error result, which also carries a failed request.
Fix: declare `func EchoFloat(x float64) (string, error)`, or use the one-value form `r := EchoFloat(x)` (which throws when the call fails).

**`lyn check` says `parseTask() returns 2 values; multi-value calls are only supported in event handlers`.**
Cause: the component body or markup calls a function with two results (`parsed, err := parseTask(draft)`). Derived values and markup are expressions the browser recomputes; only handlers (and the two-value `strconv` calls) take several results.
Fix: return one value that carries the error, such as a struct with an `Err string` field, or call the function in a handler and keep the results in state.

**I assign a variable in a handler but the page doesn't change.**
Cause: the variable is a plain local (`label := "few"`), not state. Its value was written into the HTML once.
Fix: declare it with `lyn.State(...)`. Only state, and values derived from state, update the page.

**`lyn check` says `state variable "n" can only be modified inside an event handler`.**
Cause: the component body assigns a `lyn.Context`, `lyn.Live` or `lyn.Call` variable. Its value comes from other components or from the server, so the body can't compute it.
Fix: compute a new local instead (`shown := n + 1`), or move the change into a handler.

**`lyn check` says `state variable "n" is computed in the component body and also changed in an event handler`.**
Cause: both the body and a handler assign the same `lyn.State` variable. The body's statements run again on every change, so they would overwrite what the handler set.
Fix: let the handler change one variable and compute another from it (`shown := lyn.State(0)`, then `shown = n + 1` in the body).

**`lyn check` says `lyn.State() must be declared as a single assignment at the top level`.**
Cause: `lyn.State` (or `lyn.Context`, `lyn.Live`, `lyn.LiveChannel`, `lyn.Call`) is inside an `if`, a loop or a helper function.
Fix: declare all state at the top of the component function, then use it in conditions.

**`lyn build` fails with `undefined: n` although `lyn check` passed.**
Cause: an early `return` (for example after `lyn.PageRedirect`) comes before a `lyn.State` line.
Fix: declare every `lyn.State`, `lyn.Live` and `lyn.LiveChannel` before the first `return`.

**A text box only updates when it loses focus.**
Cause: `onChange` on a text `<input>` fires on blur, as in plain HTML.
Fix: use `onInput` for text boxes; keep `onChange` for `<select>` and checkboxes.

**`lyn check` says `event handler syntax error: expected "]", got ":"`.**
Cause: a three-index slice (`items[:i:i]`), which browser code doesn't support. `make(...)` is a compile error too.
Fix: use `slices.Concat`, `slices.Clone`, or a composite literal (`[]int{}`) with `append`.

**`lyn check` says `slices.Reverse() has no result ..., so it can't be used as a value`.**
Cause: `xs = slices.Reverse(xs)`. `slices.Reverse`, `slices.Sort`, `slices.SortFunc` and `delete` change their argument in place and return nothing, as in Go.
Fix: call it as a statement: `slices.Reverse(xs)`, then use `xs`.

**`lyn check` says `server function Check() can't be called inside the callback passed to lyn.Filter`.**
Cause: a server call takes time, but the `lyn.Filter` callback must answer at once.
Fix: call the server function first in the handler (`ok, err := Check(x)`), then use `ok` in the callback.

**A failed server call stops the whole handler.**
Cause: the single-result form `x := Save(name)` throws on failure. The island reports the error as a `lyn:error` event.
Fix: use the two-value form `x, err := Save(name)` and check `err`.

## FAQ

**Can I call any Go function from a handler?**
**Exported** functions defined in a `.lyng` file (`Save`) are server functions: the handler calls them over HTTP and waits for the answer. A function with a guard (`//lyn:auth`, `//lyn:permission`, `//lyn:ratelimit`, `//lyn:middleware`) or a `//lyn:service` directive is one too, exported or not, and always runs on the server, also when reactive markup such as `{Price(qty)}` uses it. Any other **unexported** function (`slugify`) is never a server function, so nobody can call it over HTTP: handlers and markup run a browser copy of it (and of the unexported functions it calls), and if it can't run in the browser that is a compile error. Standard library functions only run in the browser if they are in [the list below](#standard-library-and-lyn-helpers-in-the-browser).

**Can I use `time.Now()`, `math/rand` or goroutines in browser code?**
No. They are not in the browser subset, and `go`, channels and `select` are compile errors. Get the time or a random value from a server function, or compute it in the component body on the server.

**Can people see the data my browser code uses?**
Yes. Every value that browser code reads is in the page, where anyone can read it with "View source". Keep secrets and other users' data in server functions.

**How do I debug browser code?**
Open the browser's developer tools. Under `lyn serve` the scripts carry source maps that point at your `.lyng` lines, and failed handlers are reported as `lyn:error` events.

## Reference

Code outside the subset below is a **compile error** that points at the file and line, including calls to functions that are not in [the function list](#standard-library-and-lyn-helpers-in-the-browser). The known gap, which compiles but fails in the browser, is listed under [Common mistakes](#common-mistakes): package-level variables.

### Statements

| Go | Browser |
|----|---------|
| `x := v`, `x = v`, `x++`, `x--` | yes |
| `x op= v` for `+ - * / % & \| ^ << >> &^` | yes |
| `var x T`, `var a, b = 1, 2`, `const k = 3` | yes; `var x T` gets Go's zero value for `T` (structs get their JSON shape) |
| `a, b := b, a` / `a, b = b, a` | parallel assignment, like Go |
| `v, ok := m[k]` | comma-ok map lookup |
| `n, err := strconv.Atoi(s)` (also `ParseInt`, `ParseFloat`, `ParseBool`) | two-value forms with Go-style errors |
| `res, err := ServerFunc(...)` | in handlers, for a function that returns `(T, error)`: the RPC is awaited; a failure sets `err` instead of throwing (see below) |
| `a, b := f(...)` for your own function with several results | in handlers only; the component body and markup take one result per call (`strconv`'s two-value forms aside) |
| `if init; cond {}`, `for`, `for range xs`, `for range 10`, `for i, v := range xs` | yes |
| `switch`, `switch x := f(); x {}`, `case a, b:`, `default:` | yes (cases don't fall through, like Go) |
| `break`, `continue`, `return` | yes; **labelled** `break L`/`continue L` are rejected |
| `go`, `defer`, `select`, `goto`, `fallthrough`, channels, `type`, grouped `var ( ... )`, bare `{ }` blocks | compile error |
| `make(...)`, `cap`, `copy`, `new`, `close`, `recover`, `clear`, three-index slices `s[a:b:c]` | compile error; use a composite literal such as `[]int{}` with `append` |
| `panic(v)` | throws; the island reports it as a `lyn:error` event |
| `&x`, `*p` | `x` / `p` (JavaScript objects are already references) |

Statements end at a newline or `;`, as in Go. `x := 1 y := 2` on one line is an error.

Event handlers use the browser's own names for DOM values: `e.target.value`, `e.target.checked`, `e.key`, `e.preventDefault()`.

### Errors from server functions

```go
res, err := Save(name)
if err != nil {
    msg = err.Error()        // the server's message
    return
}
```

`err` is `nil` on success. On failure it is an object with `Error()`, `message`, `status` (HTTP status)
and `data` (the server error payload). The two-value form needs `Save` to return `(T, error)`, as in Go:
for `func Save(s string) string` write `x := Save(name)`. A single-result call still throws on failure
(the island reports it via `lyn:error`).

A **variadic** server function works as in Go: `Sum(label, 1, 2, 3)`, `Sum(label, xs...)` and
`Sum(label)` all call it. The browser sends the variadic arguments as one JSON array
(`["label",[1,2,3]]`), which is also the shape to use when calling it over HTTP; leaving that array
out means no values. (A `//lyn:route` endpoint can't be variadic: use a slice parameter.)

A server function can't be called inside a callback that must return synchronously
(`lyn.Filter(xs, func(x T) bool { return Check(x) })`): that is a compile error; call it in the
handler body first.

### Values computed from state ("derived values")

Locals of the component body that depend on state — including ones assigned under conditions or in
loops — are recomputed in the browser whenever state changes. So is the choice between several
`return`s, and `lyn.PageTitle`, `lyn.PageHead` and `lyn.PageRedirect` in branches
([Conditions: `if`](components.md#conditions-if)):

```go
label := "none"
if page > 1 {
    label = "some"
}
```

A `lyn.State` variable that the body assigns is one of these too. `label := lyn.State("none")` followed by the
same `if` compiles to the same code: `lyn.State` only gives the starting value. Handlers can't change it.

All derived locals of a component are computed together, once per state change (memoised), and every
binding reads the result. Side-effect-free calls in those statements (logging, etc.) stay
server-side. Restrictions, each reported at compile time (more in
[What can't be followed](components.md#what-cant-be-followed)):

- assigning a derived value from a handler (`d = 3`): make it a `lyn.State` that only handlers assign;
- a **parameter** reassigned depending on state (`if big { size = 2 }`): copy it into a new local;
- a `lyn.Node` value (e.g. `children`) can't be re-rendered by the browser: keep it outside reactive
  markup and toggle visibility (`hidden={!open}`) instead.

Locals that don't depend on state (`people := listTeam()`) are computed once, on the server. If browser code reads one, its value is sent with the page as JSON,
except when only a branch reads it that the server ruled out (`if isAdmin { label = secret }`).

### Local handlers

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

### Types and data

- Struct fields are accessed by their **JSON names**, resolved from the static type of the value
  (`json:"..."` tags, `json:"-"` excluded, embedded structs promoted). DOM values (`e.target.value`)
  are never renamed. Values whose type the compiler can't see fall back to a field name only when every
  struct in the project agrees on its JSON key.
- Composite literals zero omitted fields: `Item{}` is `{"id":0,"title":""}` in the browser.
- Integer `/` truncates (`7/2 == 3`), as do `/=`; `%` follows Go's sign rules.
- Bitwise operators `&`, `|`, `^`, `&^`, `<<`, `>>` and unary `^x` use Go's precedence and the
  integer width of the operand's type: `1 << 40` works, `^uint8(0)` is `255`, `>>` is arithmetic for
  signed types, and a negative shift count panics. Sized integers (`int8` ... `int32`, `uint8` ...
  `uint32`, `byte`, `rune`) wrap as in Go, in conversions (`int8(200)` is `-56`) and in `+ - * /`,
  `++`, `--` and `op=` on values of those types. `int64`/`uint64`
  results beyond ±2^53 are exact decimal strings, as with arithmetic.
- **64-bit integers** (`int`, `int64`, `uint`, `uint64`, `uintptr`): integers beyond JavaScript's
  exact range (±2^53) arrive from the server as exact decimal strings (a one-time console warning
  names the component), and arithmetic, unary minus, ordering and `int(x)` conversions on these types
  use exact 64-bit math (with Go's wrap-around), returning a number while the result fits and a
  decimal string otherwise. Integer literals beyond ±2^53 are compiled to such strings too. Server
  functions accept the strings for `int`/`int64`/`uint`/`uint64` parameters. `strconv.Itoa`,
  `FormatInt`, `Atoi`, `ParseInt` (with Go's range errors) and `fmt.Sprintf` verbs (`%d`, `%x`, `%v`)
  keep all 64 bits too. Sized types (`int32`, `uint8`, ...) can't exceed 2^53 and use plain
  JavaScript numbers.
- Strings are **UTF-8 bytes**, as in Go: `len(s)` counts bytes, `s[1]` is a byte, `s[1:3]` a byte
  range, and `strings.Index`/`LastIndex` return byte offsets. `for i, r := range s` yields byte offsets
  and runes. `<`, `>`, `slices.Sort` and `lyn.Keys` order strings by their bytes, as Go does
  (JavaScript's own order differs past U+FFFF, e.g. for emoji). A slice that cuts a character
  (`"é"[:1]`) keeps the bytes: `len` is 1, joining the halves gives `"é"` back, `%x` and
  `strconv.Quote` show the byte (`"\xc3"`), and the page shows it as `�` (U+FFFD), as a browser
  shows invalid UTF-8. When such a string goes to the server (state, a server function argument),
  each cut byte arrives as U+FFFD, because JSON can only carry whole characters. A string the server
  can't decode as UTF-8 is a 400.
- Maps are covered in [Maps and numbers](#maps-and-numbers) below.

### Maps and numbers

A Go map is a JavaScript object in the browser. What that changes, and what Lyn does about it
(the parity test in `src/compiler/parity_test.go` runs the same Go code both ways and compares):

- **Order.** Ranging over a map has no set order in Go (it changes from run to run). In the browser a
  map keeps the order its keys were added in, and a map from the server keeps the order the server
  wrote it in (`encoding/json` sorts a map's keys as strings: `"10"` before `"2"`), also through
  state, copies (`maps.Clone`) and JSON sent back. Where Go has an order, the browser has the same
  one: `lyn.Keys(m)` and `slices.Sorted(maps.Keys(m))` sort the keys (numbers by value, strings by
  their bytes), and `class={m}` / `style={m}` write the keys sorted, as the server does. To show a
  map in the same order on both sides, range over `lyn.Keys(m)`.
- **Key types.** A JavaScript object's keys are strings. For a `map[int]V` (any integer type),
  `map[float64]V` or `map[bool]V`, `for k, v := range m`, `maps.Keys` and `lyn.Keys` give keys of the
  map's type (`k + 1` is a sum, `k == 10` is true for key `10`), and `m[k]` finds the key whichever
  way it was written. The compiler needs to see the map's type for this: a key of a named type
  (`type ID int`) or of a map held in an `any` stays a string. An `int64` key beyond ±2^53 is its
  exact decimal string, like other such integers.
- **`maps.Keys(m)` and `maps.Values(m)`** are iterators in Go; in the browser they are slices.
  `for k := range maps.Keys(m)` gives the keys, as in Go.
- **Numbers.** JavaScript has one number type, so a whole `float64` and an `int` are the same value:
  `any(1) == any(1.0)` is false in Go and true in the browser. The compiler uses the static type
  where it matters: integer `/` truncates, `float64(7) / 2` is `3.5`, and arithmetic on number
  literals is done exactly, as Go does for constants (`0.1 + 0.2` is `0.3`). Arithmetic on named
  constants (`const k = 0.1`, then `k + 0.2`) is done in float64, so it can differ in the last digit.
  Markup writes a float as the server does (`1e21` as `1000000000000000000000`). `fmt.Sprintf`
  (`%f`, `%.2f`, `%e`, `%g`, width and flags), `strconv.FormatFloat`, `math.Round` and
  `lyn.FormatNumber` give Go's exact text, including half-way cases (`%.2f` of `2.675` is `2.67`,
  `math.Round(-2.5)` is `-3`). One difference stays: a whole `float64` and an `int` are the same
  value in the browser, so `fmt.Sprint(x)` and `%v` of a whole float below 1e21 write it as an
  integer (`1000000` where Go writes `1e+06`); use `%g`, `strconv.FormatFloat` or `%.2f` for text
  that must match.
- **Big numbers from the server.** An integer beyond ±2^53 in the server's JSON arrives as its exact
  decimal string. A whole-number `float64` that large (`1e20`) stays a number: the server writes it
  in exponent form (`1e+20`) so the browser doesn't take it for an integer.
- **NaN and infinities.** JSON has no NaN or ±Inf, so the server writes them as `null` in state,
  server function results, endpoint results and live events (as `JSON.stringify` does); they arrive
  as `0` in a `float64`. Compute them in the browser (`math.Inf(1)`, `math.NaN()`) if you need them,
  and test with `math.IsNaN`/`math.IsInf`. `lyn.FormatNumber` writes them as `NaN`, `+Inf`, `-Inf`.
  A result that can't be encoded as JSON at all (a channel, a func) is a 500 with a JSON error.

### Standard library and Lyn helpers in the browser

Only these calls have a browser version. Anything else can run only on the server.

- **Builtins:** `len`, `append`, `min`, `max`, `delete`, `panic`, and conversions such as `int(x)`, `int8(x)`, `uint32(x)`, `float64(x)`, `string(r)` (a rune) and `string(b)` (a byte slice). `cap`, `copy`, `make`, `new` and `recover` are not available (compile errors).
- **`fmt`:** `Sprintf` (verbs `%v %s %q %d %x %X %o %b %c %U %f %F %e %E %g %G %t %T %%`, with width, precision and flags), `Sprint`.
- **`strings`:** `ToLower`, `ToUpper`, `TrimSpace`, `Trim`, `TrimLeft`, `TrimRight`, `TrimPrefix`, `TrimSuffix`, `Contains`, `HasPrefix`, `HasSuffix`, `Index`, `LastIndex`, `Count`, `ReplaceAll`, `Replace`, `Split`, `Join`, `Fields`, `Repeat`, `EqualFold`, `Compare`.
- **`strconv`:** `Itoa`, `Atoi`, `FormatInt`, `FormatFloat`, `FormatBool`, `ParseFloat`, `ParseInt`, `ParseBool`, `Quote`.
- **`math`:** `Abs`, `Ceil`, `Floor`, `Round`, `Trunc`, `Min`, `Max`, `Pow`, `Sqrt`, `Mod`, `Log`, `Log10`, `Sin`, `Cos`, `Tan`, `Inf`, `NaN`, `IsNaN`, `IsInf`.
- **`slices`:** `Contains`, `Index`, `Clone`, `Reverse`, `Sort`, `SortFunc`, `SortStableFunc`, `Sorted`, `Collect`, `Concat`. **`maps`:** `Keys`, `Values`, `Clone`. **`cmp`:** `Compare`, `Less`.
- **`net/url`:** `QueryEscape`, `QueryUnescape`, `PathEscape`. **`unicode/utf8`:** `RuneCountInString`.
- **`lyn`:** `Map`, `MapIndexed`, `If`, `Filter`, `MapSlice`, `FindOr`, `Any`, `Count`, `Sum`, `SumSlice`, `SumBy`, `Keys`, `Values`, `FormatNumber`, `Float`, `Int`, `Str`, `Substr`, `Navigate`, `PagePath`, `PageTitle`, `PageHead`, `PageRedirect`, and the z-index helpers `ZIndex`, `ZIndexNext`, `ZIndexCurrent`, `ZIndexRelease` (see [ui.md](ui.md)).

### Sorting a slice of structs

`slices.SortFunc` and `slices.SortStableFunc` take a comparison function, as in Go, and run in the
browser; `cmp.Compare` orders numbers and strings (strings by their bytes, as Go does):

```go
import (
	"cmp"
	"slices"
)

type Row struct {
	Name  string  `json:"name"`
	Price float64 `json:"price"`
}

func Table(rows []Row) lyn.Node {
	list := lyn.State(rows)
	byPrice := func() {
		sorted := slices.Clone(list)
		slices.SortStableFunc(sorted, func(a, b Row) int { return cmp.Compare(a.Price, b.Price) })
		list = sorted // assign the state, so the page updates
	}
	return <div>
		<button onClick={byPrice}>Sort by price</button>
		<ul>{lyn.Map(list, func(r Row) lyn.Node { return <li key={r.Name}>{r.Name}: {r.Price}</li> })}</ul>
	</div>
}
```

Like `slices.Sort`, they sort in place and return nothing, so `list = slices.SortFunc(...)` is a
compile error. Sort descending with `cmp.Compare(b.Price, a.Price)`. To sort by several fields,
compare the next one when the first is equal:
`if c := cmp.Compare(a.Name, b.Name); c != 0 { return c }`, then `return cmp.Compare(a.Price, b.Price)`.

### Markup

- `{Badge(n)}` (a call of a `.lyng` component, or any `lyn.Node` value) renders as markup, also when
  it depends on state. A component re-rendered by the browser may have several returns, like any
  other ([Conditions: `if`](components.md#conditions-if)).
- A static `lyn.Map` whose items use the loop variable in a handler or in a state-dependent expression
  is rendered as a reactive block automatically (the iterated slice is shipped with the island).
  `rows := lyn.Map(...)` declared at the top of the component and used once as `{rows}` in the
  markup compiles exactly like the inline form. If moving it into the markup could change what Go
  computes (it is used twice or in Go code, or the slice it reads is assigned, changed in place,
  passed to a function or has its address taken before the markup), it is rejected; write it inline.
- Children an island passes to another island stay bound to the island that wrote them.
- `<style>` and `<script>` text is raw (`a > b` stays `a > b`); write CSS with braces as a string,
  `<style>{"p { color: red }"}</style>`, since `{` starts an expression in JSX.

### URL attributes and raw HTML

`href`, `src`, `action`, `formaction`, `xlink:href`, `poster`, `cite`, `background`, `ping`, `srcset`,
`longdesc`, `manifest`, `codebase`, `dynsrc`, `lowsrc` and `data` (`<object>`) refuse `javascript:`, `vbscript:` and `data:`
URLs (ignoring embedded whitespace / control characters) both on the server and when the browser
updates them. `src`, `poster` and `srcset` allow `data:image/*` on the elements that show them as an
image (`<img>`, `<picture>`, `<source>`, `<input>`, `<video>`); elsewhere (`<iframe>`, `<embed>`, ...)
a `data:` URL is refused, because an SVG document there runs its script. In `srcset` and `ping`, each
comma-separated candidate is checked as a whole too, so `" jav\tascript:x"` is refused. A refused
URL becomes `about:invalid#lyn-unsafe-url`. Client-side navigation refuses such URLs too.

`html={...}` sets `innerHTML` **without sanitising** — it is the explicit raw-HTML escape hatch; only
pass trusted or sanitised HTML. Island markers (`data-pe-*`) inside it are ignored.

SPA navigation swaps in pages only. A response with `Content-Disposition: attachment` or a CSP `sandbox` directive is
left to the browser, and when the new page's CSP header has nonces, only its scripts with one of them run.
