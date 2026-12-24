# Components, state and server functions

A **component** is a piece of a web page written as a Go function. It returns markup (HTML written inside Go, called [JSX](glossary.md#jsx)), and you use it like an HTML tag: `<Badge label="New" />`. This page shows how to write components in `.lyng` files: how to make them react to clicks and typing, how they talk to the server, and how to build lists, forms, dialogs and uploads with them.

Read it after [USERGUIDE §3](../USERGUIDE.md#3-tiny-ui-examples-one-concept-at-a-time) (or the [tutorial](tutorial.md)). For the exact Go you can write inside event handlers, see [browser-code.md](browser-code.md).

Every snippet below is a complete file. Put pages in `ui/pages/`, shared components in `ui/components/`, and JSON endpoints in `ui/api/`. Imports of your own packages start with the module name from your `go.mod`; it is `app` here (as in an app made with `lyn new app`).

**Contents:** [The rules](#the-rules) · [A full example](#a-full-example) · [What reaches the browser](#what-reaches-the-browser) · [Go functions the browser can't run](#go-functions-the-browser-cant-run) · [Conditions](#conditions) · [Conditions: `if`](#conditions-if) · [Lists and keys](#lists-and-keys) · [Components inside re-rendered markup](#components-inside-re-rendered-markup) · [Attribute values](#attribute-values) · [Trusted HTML](#trusted-html-html) · [onMount](#when-an-element-appears-onmount) · [Local handler functions](#local-handler-functions) · [Derived values](#derived-values) · [Passing state to child components](#passing-state-to-child-components) · [Children and optional props](#children-and-optional-props) · [Forms](#controlled-forms-text-select-checkbox-submit) · [List state patterns](#list-state-patterns-add-toggle-filter-remove) · [Tabs and stacked modals](#tabs-and-stacked-modals) · [Context](#context-state-shared-between-components) · [lyn.Call](#calling-apis-and-uploading-files-lyncall) · [Drag and drop](#drag-and-drop) · [Permission-gated UI](#permission-gated-ui-permission-isallowed--is_allowed-lynpermission) · [Pre-built components](#using-the-pre-built-components) · [Not available in Go yet](#not-available-in-go-yet)

## The rules

- **A function that returns `lyn.Node` is a component.** Start its name with a capital letter. `func Badge(label string) lyn.Node` is used as `<Badge label="New" />`, in its own package and in any other package of the app: Lyn finds the package and imports it. When two packages have a component of the same name, `lyn check` asks which one you mean: write `<components.Badge ... />`. Its parameters are the tag's attributes, called **props**.
- **Any other function is plain Go.** `func pluralize(n int, word string) string` stays a normal function you can call anywhere. When browser code calls it, an **unexported** function like this one runs as a copy compiled to JavaScript; only **exported** functions (and ones with a guard such as `//lyn:auth`) are server functions, which the browser calls over HTTP.
- **`lyn.State(...)` makes a value reactive.** `count := lyn.State(0)` renders `0` on the server. When an event handler changes `count`, every place on the page that shows it updates. See [reactive state](glossary.md#reactive-state).
- **The component body runs on the server.** It runs once per request, so you can query the database, read files or call any Go package there to build the HTML and the first value of your state.
- **Event handlers run in the browser.** `onClick={() => count++}` is compiled to JavaScript. If a handler calls one of your Go functions that needs the server (`status = SaveNote(text)`), Lyn sends the arguments to the server, runs the function there and waits for the answer. You don't write `async`, `await` or an API route. Such a function is a [server function (RPC)](glossary.md#server-function-rpc).
- **Event attributes are written `onClick`, `onInput`, `onSubmit`**: `on` plus a capital letter. `onclick={...}` is a compile error.
- **Markup that reads state is re-computed in the browser.** `{pluralize(count, "click")}` runs on the server for the first HTML, then again in the browser each time `count` changes.
- **A component with no state and no event handlers ships no JavaScript.** It is plain HTML. A component that uses `lyn.State`, `lyn.Context`, `lyn.Call` or an event handler becomes an [island](glossary.md#island): an interactive part of the page with a small script of its own.
- **`lyn.Context("cart", ...)` is state that several components share by name.** When one changes it, the others update. See [Context](#context-state-shared-between-components).
- **A component in `ui/pages/` is a page.** `func Notes()` in `ui/pages/notes.lyng` answers `/notes`. See [USERGUIDE §4](../USERGUIDE.md#4-pages-routes-params-navigation--cookies).

## A full example

A page with a click counter, a text box and a Save button that stores the text on the server.

`ui/pages/notes.lyng`:

```go
package pages

import (
	"strings"
	"sync"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
)

var (
	noteMu    sync.Mutex
	savedNote string
)

// SaveNote is a server function: it doesn't return lyn.Node, and a handler calls it.
func SaveNote(text string) string {
	noteMu.Lock()
	defer noteMu.Unlock()
	savedNote = strings.TrimSpace(text)
	return "Saved at " + time.Now().Format("15:04:05")
}

// pluralize is a plain helper. It only uses Go the browser can run,
// so Lyn also compiles it to JavaScript.
func pluralize(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return lyn.Str(n) + " " + word + "s"
}

func Notes() lyn.Node {
	initial := 0
	count := lyn.State(initial)
	text := lyn.State("")
	status := lyn.State("")

	return (
		<div class="notes">
			<p>{pluralize(count, "click")}</p>
			<button onClick={() => count++}>+</button>
			<button onClick={() => count = initial}>Reset</button>

			<input value={text} onInput={(e) => text = e.target.value} />
			<button onClick={() => status = SaveNote(text)} disabled={strings.TrimSpace(text) == ""}>Save</button>
			<p>{status}</p>
		</div>
	)
}
```

Run `lyn serve` and open `/notes`. You see "0 clicks", two buttons, a text box and a greyed-out Save button. Click **+** twice: the text says "2 clicks" at once, with no request to the server. **Reset** sets it back to "0 clicks". Type in the box and Save becomes clickable; click it and "Saved at 14:03:27" appears below after the server answers.

What happens to each piece:

| Code | Where it runs |
| --- | --- |
| The body of `Notes` (everything before `return`) | Once per request, on the server, to produce the HTML |
| `{pluralize(count, "click")}` | On the server for the first HTML, then in the browser each time `count` changes |
| `onClick={() => count++}` | In the browser |
| `SaveNote(text)` inside a handler | On the server: the browser sends `text` to `POST /_lyn/rpc` and the handler waits for the result |
| `initial` inside a handler | Its server value is sent with the page, because the handler reads it |
| `disabled={strings.TrimSpace(text) == ""}` | On the server first, then in the browser when `text` changes |

Run `lyn list` to see which functions became server functions: here only `SaveNote`. `pluralize` is not one, because the browser runs it itself.

**Common mistake:** assigning a plain local in a handler (`label = "many"` where `label := "few"`). It compiles, but nothing changes on screen: the value was written into the HTML once. Declare it with `lyn.State(...)`.

## What reaches the browser

An island needs some data in the browser to work. Lyn puts it in the page as JSON, in a `<script type="application/json" data-pe-state>` tag next to the island. Anyone who loads the page can read it with "View source". It holds:

- the value of each `lyn.State`, `lyn.Context` and `lyn.Call` variable;
- every local variable or parameter that browser code reads (event handlers, and markup that updates in the browser), such as `initial` above. What only a branch reads that the server ruled out is not sent ([Branches for some visitors only](#branches-for-some-visitors-only)).

**The whole value is sent**, not only the fields the code uses. Fields tagged `json:"-"` are left out, because Lyn uses `encoding/json` rules.

`ui/pages/users.lyng`:

```go
package pages

import "github.com/lynjsx/lyn-go/lyn"

type User struct {
	ID           int    `json:"id"`
	Name         string `json:"name"`
	Email        string `json:"email"`
	PasswordHash string `json:"-"` // never sent to the browser
}

func loadUsers() []User {
	return []User{
		{ID: 1, Name: "Ana", Email: "ana@example.com", PasswordHash: "secret-hash-1"},
		{ID: 2, Name: "Ben", Email: "ben@example.com", PasswordHash: "secret-hash-2"},
	}
}

func Users() lyn.Node {
	rows := loadUsers()
	selected := lyn.State(0)

	return (
		<div>
			<ul>
				{lyn.Map(rows, func(u User) lyn.Node {
					return <li key={u.ID} class={u.ID == selected ? "on" : ""} onClick={() => selected = u.ID}>{u.Name}</li>
				})}
			</ul>
			<p>Selected: {selected}</p>
		</div>
	)
}
```

The click handler reads `rows`, so the page carries this JSON:

```json
{"component":"app/ui/pages.Users","state":{"selected":0},"props":{"rows":[{"id":1,"name":"Ana","email":"ana@example.com"},{"id":2,"name":"Ben","email":"ben@example.com"}]}}
```

`email` is in the page even though the markup only shows names. `PasswordHash` is not, thanks to `json:"-"`. Click "Ben" and the text below says "Selected: 2".

To send less, give browser code a smaller value: select only the columns you need, or copy the rows into a smaller struct first (`lyn.MapSlice(rows, func(u User) UserRow { ... })`).

**Common mistake:** reading a secret (an API key, a token, a value from `config.Env`) in a handler or in reactive markup. It is then in every page. Read secrets only inside a server function, which runs on the server.

## Go functions the browser can't run

Markup that updates in the browser can call functions from your `.lyng` files. Lyn looks at the function:

- If it only uses [Go the browser can run](browser-code.md#standard-library-and-lyn-helpers-in-the-browser) (like `pluralize` above), it is compiled to JavaScript and updates at once.
- Otherwise (it reads the database, a file, a package-level variable, `time.Now()`, ...), it must be a server function: **exported** (`StockOf`), or guarded with `//lyn:auth` / `//lyn:permission`. It runs on the server, and the browser asks the server for its value.
- An **unexported** function the browser can't run is a compile error (`stockOf() is unexported, so it is not a server function, and it can't run in the browser either`). Lyn never makes an unexported function callable over HTTP, so a helper you didn't mean to publish stays private. The same rule holds for functions event handlers call.

`ui/pages/stock.lyng`:

```go
package pages

import (
	"sync"

	"github.com/lynjsx/lyn-go/lyn"
)

var (
	stockMu sync.Mutex
	stock   = map[int]int{7: 3}
)

// StockOf reads shared server data, so the browser can't run it: it is exported, which makes it a
// server function the browser calls.
func StockOf(productID int) int {
	stockMu.Lock()
	defer stockMu.Unlock()
	return stock[productID]
}

func Stock() lyn.Node {
	productID := 7
	qty := lyn.State(1)

	return (
		<div>
			<input type="number" value={qty} onInput={(e) => qty = lyn.Int(e.target.value)} />
			<p>{StockOf(productID) >= qty ? "In stock" : "Only " + lyn.Str(StockOf(productID)) + " left"}</p>
		</div>
	)
}
```

Open `/stock`: it says "In stock". Type 5 in the box: after a short moment it says "Only 3 left". Type 2: "In stock" again.

- The first HTML is computed on the server, so the page shows the right text straight away.
- When state changes and the markup needs a value the browser doesn't have yet (a call with new arguments), the browser asks the server, and the text updates when the answer arrives. The calls of one update go out in one request.
- A value is asked for once per set of arguments while the page is open: `StockOf(7)` is not asked for again, even if the stock changes on the server. To refresh it, keep it in state and set it from a handler.
- A call that fails shows nothing and is reported in the browser console (a `lyn:error` event).
- Like the functions handlers call, these functions can be called over HTTP by anyone who can load the page, with any arguments. Check permissions inside them (see [auth.md](auth.md)).

## Text values

`{expr}` between tags shows `expr` as text, escaped, the same on the server and in the browser:

| Value | Shows |
| --- | --- |
| `nil`, a nil pointer, `true`, `false` | nothing (as in React): write `{lyn.Str(ok)}` or `{ok ? "yes" : "no"}` to show a boolean |
| a string, an integer | its text |
| a `float64` | Go's shortest text without an exponent: `0.1`, `1000000`, `1e21` as `1000000000000000000000` |
| a pointer to a value | the value (`*int` pointing at 7 shows `7`), not an address |
| a slice | its items one after another, each by these rules |
| a `lyn.Node` (markup, a component) | that markup |
| anything else | `fmt.Sprint`'s text |

## Conditions

Choose what to show with `cond ? a : b` inside the markup, or with `if` in the body ([next section](#conditions-if)). Use `nil` to show nothing. Values you compute with `if` in the body are [derived values](glossary.md#derived-value): the browser recomputes them when the state they read changes.

`ui/pages/inbox.lyng`:

```go
package pages

import "github.com/lynjsx/lyn-go/lyn"

type Message struct {
	ID      int    `json:"id"`
	Subject string `json:"subject"`
	Body    string `json:"body"`
}

func loadMessages() []Message {
	return []Message{
		{ID: 1, Subject: "Welcome", Body: "Thanks for joining."},
		{ID: 2, Subject: "Invoice", Body: "Your invoice is ready."},
	}
}

func Inbox() lyn.Node {
	messages := lyn.State(loadMessages())
	open := lyn.State(-1) // -1 means "no message open"

	// A derived value: recomputed in the browser when messages changes.
	label := "No messages"
	if len(messages) > 9 {
		label = "Lots of messages"
	} else if len(messages) > 0 {
		label = lyn.Str(len(messages)) + " messages"
	}

	return (
		<div>
			{open >= 0 ? (
				<article>
					<button onClick={() => open = -1}>Back</button>
					<p>{messages[open].Body}</p>
				</article>
			) : (
				<section>
					<h2>{label}</h2>
					<ul>
						{lyn.MapIndexed(messages, func(i int, m Message) lyn.Node {
							return <li key={m.ID} onClick={() => open = i}>{m.Subject}</li>
						})}
					</ul>
				</section>
			)}
		</div>
	)
}
```

The page shows "2 messages" and a list. Click "Invoice": the list is replaced by "Your invoice is ready." and a Back button. Back shows the list again.

`lyn.If(cond, a, b)` does the same as `cond ? a : b` and also works inside Go expressions.

**Common mistake:** `? :` inside a Go literal. `class={[]string{"row", on ? "on" : ""}}` fails with "generated Go code syntax error ... illegal character U+003F '?'". Use `lyn.If(on, "on", "")` there.

## Conditions: `if`

An `if` (or `switch`) that reads state works the way it reads. Values assigned in its branches update in the browser, and so does the markup the component returns from them. The inbox above, with two returns:

```go
func Inbox() lyn.Node {
	messages := lyn.State(loadMessages())
	open := lyn.State(-1) // -1 means "no message open"

	label := "No messages"
	if len(messages) > 9 {
		label = "Lots of messages"
	} else if len(messages) > 0 {
		label = lyn.Str(len(messages)) + " messages"
	}
	lyn.PageTitle(label)

	if open >= 0 {
		lyn.PageTitle(messages[open].Subject)
		return <article><button onClick={() => open = -1}>Back</button><p>{messages[open].Body}</p></article>
	}
	return (
		<section>
			<h2>{label}</h2>
			<ul>
				{lyn.MapIndexed(messages, func(i int, m Message) lyn.Node {
					return <li key={m.ID} onClick={() => open = i}>{m.Subject}</li>
				})}
			</ul>
		</section>
	)
}
```

When `open` changes, the browser renders the markup of the return that now applies; `return nil` shows nothing. `else if`, `if x := f(open); x > 0`, loops, `+=` and returns in the cases of a `switch` work too. `lyn.PageTitle`, `lyn.PageHead` and `lyn.PageRedirect` follow the same paths: after `if open >= 0 { return ... }`, a title applies only while that return doesn't. A component that the browser renders itself (in a `? :` or a list that depends on state) follows the same rules.

### Branches for some visitors only

The server decides a condition that reads no state. The browser gets the answer, and the page carries nothing that only the other branch reads:

```go
func Salaries(isAdmin bool) lyn.Node {
	open := lyn.State(false)
	if !isAdmin {
		return <p onClick={() => open = !open}>{open ? "Ask your manager for access." : "Not for you"}</p>
	}
	rows := loadSalaries()
	if open {
		return <ul>{lyn.Map(rows, func(r Salary) lyn.Node { return <li key={r.Name}>{r.Name}: {r.Amount}</li> })}</ul>
	}
	return <button onClick={() => open = true}>Show salaries</button>
}
```

A visitor who isn't an admin gets no `rows`. The same goes for:

- values assigned in branches (`if isAdmin { label = secret }`), and calls of server functions there;
- the part of a condition that reads no state (`if open && isAdmin`, in either order), in the body and in markup (`{open && isAdmin ? secret : ""}`);
- a state condition asked twice: after `if open && !isAdmin { return denied }`, a later `if open` is only reached by an admin;
- a local that holds the condition, set in one step (`show := open && isAdmin`) or in several (`show := open`, then `if !isAdmin { show = false }`), also when it is compared: `show == true`, `note != ""`, `user != nil`.

The server decides conditions that read no state, and values of the branches it rules out aren't sent; the markup's own text and code in every branch is still in the page's JavaScript, so a secret doesn't belong in it as a literal.

In these places the browser decides, so it gets every value they read:

- a condition that a function works out from state (`if canSee(open, isAdmin)`), or one held in a struct field or a map. Put `if isAdmin` around it;
- a local that a loop gives new values: the server knows that `if role == "guest" { ok = false }` and `ok = ok && role != "guest"` rule it out, and otherwise assumes it may be as it was before the loop;
- event handlers: what a handler on the page reads is sent, whatever `if` is inside it;
- the props of a component the browser renders.

The server decides once, when it renders the page. A condition behind an `if` on state is decided then too, even when the page doesn't show that branch yet.

### What can't be followed

The browser runs these statements again when state changes. `lyn check` reports what it can't, with the line, when the browser needs the result:

- Reading a local between two of its assignments, when the browser only has its last value: `"a" is read here and assigned again later`. Use a new variable for the later value.
- A value only the server can compute, after a return that depends on state: `"rows" is computed after a return that depends on state, so the browser has to compute it, and it can't`. Move it above that return. (A condition is fine there: the server decides it.)
- `lyn.State` and the other reactive declarations after a return.
- Type switches, `select`, labels, `goto` and `fallthrough`.
- `for i = range xs` over a variable declared before the loop, and `lyn.PageHead` in a loop.
- A local changed through a function or a pointer (`set()`, `*p = 2`). Assign it directly.
- Conditions so many and so tangled that the compiler can't tell which values a visitor may get. Split the component.
- Markup the server made (`children`, a component written in plain Go) inside a return that depends on state.

## Lists and keys

`lyn.Map(items, func(item T) lyn.Node { ... })` renders one piece of markup per item. `lyn.MapIndexed` also gives you the position. When the list is state (or computed from state), the browser re-renders it when it changes.

Give each row a `key` that identifies it, such as an ID from the database:

```go
<ul>{lyn.Map(todos, func(t Todo) lyn.Node { return <li key={t.ID}>{t.Title}</li> })}</ul>
```

With keys, the browser matches rows by key when rows are added, removed or reordered: each row keeps its own elements, including focus and text typed into an `<input>` in it. Without keys (or with `key={i}`, the position), rows are matched by position, so typed text can end up in the wrong row after a removal.

Keys must be unique in the list. Use a stable ID, not the position.

## Components inside re-rendered markup

Rows of a list over state, and markup a `? :` chooses, can contain your components. The browser renders them with their bodies compiled to JavaScript, and re-renders a component when its props change.

`ui/components/status_pill.lyng`:

```go
package components

import "github.com/lynjsx/lyn-go/lyn"

// StatusPill only shows its props: no state, no handlers.
func StatusPill(done bool) lyn.Node {
	return <span class={done ? "pill pill-done" : "pill"}>{done ? "done" : "open"}</span>
}
```

`ui/pages/chores.lyng`:

```go
package pages

import (
	"github.com/lynjsx/lyn-go/lyn"

)

type Chore struct {
	ID    int    `json:"id"`
	Title string `json:"title"`
	Done  bool   `json:"done"`
}

func Chores() lyn.Node {
	chores := lyn.State([]Chore{
		{ID: 1, Title: "Dishes"},
		{ID: 2, Title: "Laundry", Done: true},
	})

	return (
		<ul>
			{lyn.Map(chores, func(c Chore) lyn.Node {
				return (
					<li key={c.ID}>
						<button onClick={() => chores = lyn.MapSlice(chores, func(x Chore) Chore {
							if x.ID == c.ID {
								x.Done = !x.Done
							}
							return x
						})}>{c.Title}</button>
						<StatusPill done={c.Done} />
					</li>
				)
			})}
		</ul>
	)
}
```

The page shows "Dishes open" and "Laundry done". Click "Dishes" and its pill changes to "done".

- **The server sends plain HTML** for the first render, and the browser takes it over without rendering it again.
- **Keep row data in the list itself** (here `Done` in `Chore`) and write the row's handlers in the parent, on the row's own elements, as above. State declared inside a child component in a browser-rendered list (`lyn.State`) follows the row's position, not its `key` (see [Not available in Go yet](#not-available-in-go-yet)).
- **The component must be a `.lyng` component of your project.** Otherwise `lyn check` says "`<X>` is re-rendered in the browser here, but it isn't a .lyng component of this project".

## Attribute values

An attribute's value is escaped, and the server and the browser render it the same way.

| Value | Renders as |
| --- | --- |
| `nil`, `false` | no attribute |
| `true` | the attribute alone: `required={true}` gives `<input required>` |
| `true` / `false` on `disabled`, `checked`, `selected`, `readonly`, `required`, `multiple`, `hidden`, `open`, `autofocus`, `novalidate` | the attribute alone / no attribute |
| a `[]string` on `class` | the non-empty strings, separated by spaces: `class={[]string{"row", lyn.If(on, "on", "")}}` |
| a `map[string]bool` on `class` | the keys whose value is `true`: `class={map[string]bool{"row": true, "on": on}}` gives `class="row on"` when `on` is true |
| a `map[string]string` on `style` | declarations: `style={map[string]string{"color": color}}` gives `style="color:red"`. A `;`, `{` or `}` in a value is escaped, so it can't add another declaration; a style given as one string is written as it is |
| anything else | its text, as `fmt.Sprint` would write it |

`className` and `htmlFor` are accepted as `class` and `for`. On `<select>`, `value={role}` marks the matching `<option>` as selected in the server's HTML. On `<textarea>`, `value={text}` becomes its content. `value={true}` is the text `true`.

What a visitor typed or chose in an `<input>` or `<textarea>` before the page's JavaScript ran, or what the browser filled in after a reload, stays when the page starts, if the server wrote the field for the same value. A handler (`onInput`, `onChange`) sees it with the next event; the next re-render of the block shows the state again.

**`aria-*` and other "true"/"false" attributes.** `aria-expanded={open}` writes a bare `aria-expanded` when true and nothing when false, which screen readers don't read as "true"/"false". Pass the word: `aria-expanded={lyn.Str(open)}` gives `aria-expanded="true"` or `"false"`. The same goes for `spellcheck`, `draggable` and `contenteditable`.

**URLs.** `href`, `src`, `action`, `formaction`, `poster`, `cite` and the other URL attributes refuse `javascript:`, `vbscript:` and `data:` URLs (`src`, `poster` and `srcset` allow `data:image/...` on `<img>`, `<picture>`, `<source>`, `<input>` and `<video>`, never on an `<iframe>` or `<embed>`). A refused URL becomes `about:invalid#lyn-unsafe-url`, on the server and when the browser updates the attribute. So a profile's "website" field can't run script on your page. For a URL you wrote yourself and really want, wrap it: `href={lyn.TrustedURL("javascript:void(0)")}` (better: use a `<button>` for actions).

## Trusted HTML: `html={...}`

`{text}` is always escaped: `<b>` shows up as the characters `<b>`, not as bold text. To show HTML you made or cleaned on the server (rendered Markdown, a sanitized rich-text field), give it to an element's `html` attribute.

`ui/pages/rich.lyng`:

```go
package pages

import (
	"html"
	"strings"

	"github.com/lynjsx/lyn-go/lyn"
)

// renderMarkdown is a stand-in for a real Markdown renderer.
// It escapes the input first, so user text can't add its own tags.
func renderMarkdown(src string) string {
	safe := html.EscapeString(src)
	return "<p>" + strings.ReplaceAll(safe, "**", "<b>") + "</p>"
}

func Rich() lyn.Node {
	body := renderMarkdown("Hello **world")
	draft := lyn.State("")
	preview := lyn.State("")

	return (
		<div>
			<article class="post" html={body}></article>
			<textarea onInput={(e) => {
				draft = e.target.value
				preview = renderMarkdown(draft)
			}}></textarea>
			<div class="preview" html={preview}></div>
		</div>
	)
}
```

The article shows "Hello **world**" with "world" in bold. Type `<i>x</i> **bold` in the text box: the preview shows the `<i>` tags as text and "bold" in bold. `renderMarkdown` uses `html.EscapeString`, which the browser can't run, so the handler calls it on the server.

`html=` also works on list rows: `<li key={p.ID} html={p.HTML}></li>` inside `lyn.Map`. The element can't also have children.

**Common mistake:** passing unchecked user input to `html=`. The string becomes the element's content as it is, so a `<script>` or `onerror=` in it runs. Escape or sanitize user input. Search your code for `html={` to find every place a page outputs raw HTML.

Lyn's own `data-pe-*` attributes and comments inside the HTML do nothing: Lyn marks the element with `data-pe-html`, and the browser leaves everything in it alone. So a component rendered to a string and shown with `html=` is not interactive; write `<Counter />` in the markup instead. `lyn.RawHTML(s)` has no element to mark and no such protection: use it only for HTML your own code made, never for HTML from users.

## When an element appears: `onMount`

`onMount` runs in the browser once, when its element appears: after the page loads, or when markup the browser re-renders adds it. It receives the element. Use it to focus a field, read `localStorage` or start a timer.

`ui/pages/clock.lyng`:

```go
package pages

import "github.com/lynjsx/lyn-go/lyn"

func Clock() lyn.Node {
	seconds := lyn.State(0)
	running := lyn.State(true)

	return (
		<div>
			<input placeholder="Focused on load" onMount={(el) => el.focus()} />
			<button onClick={() => running = !running}>{running ? "Stop" : "Start"}</button>
			{running ? (
				<p onMount={(el) => {
					id := setInterval(func() { seconds++ }, 1000)
					return func() { clearInterval(id) }
				}}>Running</p>
			) : nil}
			<p>{seconds} seconds</p>
		</div>
	)
}
```

The text box has the cursor in it when the page loads, and the counter goes up once a second. Click **Stop**: the "Running" paragraph is removed and the counter stops. **Start** adds the paragraph again, its `onMount` runs again, and counting resumes.

A function that `onMount` returns runs when the element goes away: removed by a re-render, or replaced when the next page is swapped in with [SPA navigation](glossary.md#spa-navigation). Return one to stop what you started, so timers and listeners don't outlive the element. Like other handlers, `onMount` can change state and call server functions.

Inside an inline handler (`(el) => ...`) you can use browser globals such as `setInterval`, `localStorage`, `document` and `navigator`.

## Local handler functions

Instead of writing a long handler inside the markup, declare it in the component body with `name := func() { ... }` and pass it by name: `onClick={reset}`. A local handler can call other local handlers and server functions; the browser waits for the server, with no `async` or `await`.

`ui/pages/counter.lyng`:

```go
package pages

import "github.com/lynjsx/lyn-go/lyn"

func Counter() lyn.Node {
	step := 5
	current := lyn.State(0)
	double := current * 2

	increase := func() {
		current += step
	}
	reset := func() {
		current = 0
	}
	increaseTwice := func() {
		increase()
		increase()
	}

	return (
		<section>
			<p>Current: <strong>{current}</strong> · Double: {double}</p>
			<button onClick={increase}>+{step}</button>
			<button onClick={increaseTwice}>+{step * 2}</button>
			<button onClick={reset}>Reset</button>
		</section>
	)
}
```

The page shows "Current: 0 · Double: 0". **+5** makes it "Current: 5 · Double: 10", **+10** adds ten more, **Reset** goes back to 0.

A local handler can also be called from an inline handler, for example to share code between a button and the Enter key:

`ui/pages/greet.lyng`:

```go
package pages

import (
	"strings"

	"github.com/lynjsx/lyn-go/lyn"
)

// Shout runs on the server when send() calls it.
func Shout(text string) string {
	return strings.ToUpper(text) + "!"
}

func Greet() lyn.Node {
	draft := lyn.State("hi")
	reply := lyn.State("")

	send := func() {
		reply = Shout(draft)
		draft = ""
	}

	return (
		<div>
			<input value={draft} onInput={(e) => draft = e.target.value} onKeyDown={(e) => {
				if e.key == "Enter" {
					send()
				}
			}} />
			<button onClick={send}>Send</button>
			<p>{reply}</p>
		</div>
	)
}
```

Click **Send** (or press Enter in the box): "HI!" appears and the box empties.

**Common mistakes:** a local handler is compiled twice: to JavaScript for the browser, and as ordinary Go, which must type-check. So:

- **It can't use the event.** `func(e lyn.Event) { e.PreventDefault() }` builds, but fails in the browser (`e.PreventDefault is not a function`); `e.preventDefault()` doesn't build. Handle the event in an inline arrow (`onSubmit={(e) => { e.preventDefault(); save() }}`) and keep the local handler without parameters.
- **It can't use browser globals** (`setInterval`, `localStorage`): Go doesn't know them. Use them in inline arrows.
- **Reassigning a local handler** (`if n > 10 { h = reset }`) is a compile error, because the browser would keep running the first one. Branch inside one handler instead.

## Derived values

A local computed from state (a [derived value](glossary.md#derived-value)) is plain Go in the component body. The browser recomputes it whenever the state it reads changes. Event handlers never assign it.

`ui/pages/cart_summary.lyng`:

```go
package pages

import (
	"fmt"

	"github.com/lynjsx/lyn-go/lyn"
)

type LineItem struct {
	Name  string  `json:"name"`
	Price float64 `json:"price"`
	Qty   int     `json:"qty"`
}

func CartSummary() lyn.Node {
	taxRate := 0.08
	items := lyn.State([]LineItem{
		{Name: "Coffee", Price: 14.50, Qty: 2},
		{Name: "Mug", Price: 18.00, Qty: 1},
	})

	// Derived values: plain Go, recomputed in the browser when items changes.
	subtotal := lyn.SumBy(items, func(i LineItem) float64 { return i.Price * float64(i.Qty) })
	tax := subtotal * taxRate
	total := subtotal + tax

	return (
		<aside>
			<button onClick={() => items[0].Qty++}>One more coffee</button>
			<p>Subtotal: {fmt.Sprintf("$%.2f", subtotal)}</p>
			<p>Tax: {fmt.Sprintf("$%.2f", tax)}</p>
			<p><strong>Total: {fmt.Sprintf("$%.2f", total)}</strong></p>
		</aside>
	)
}
```

Open `/cart-summary`: "Subtotal: $47.00", "Tax: $3.76", "Total: $50.76". Click **One more coffee**: the subtotal becomes $61.50 and the tax and total follow. Changing a field inside state (`items[0].Qty++`) updates the page like assigning a new slice would.

When the body chooses the value with `if`, you can declare the variable with `lyn.State` to show readers that it changes on the page:

```go
count := lyn.State(0)
level := lyn.State("low")
if count > 2 {
	level = "high"
}
```

`level` starts at `"low"` and follows `count`. Because the body assigns it, it is a derived value and works exactly like `level := "low"`. If nothing it reads is state, it is computed once, on the server.

**Common mistake:** changing one variable in both places. If the body computes it, a handler can't set it (`total = 0`): the next state change would overwrite what the handler set. `lyn check` rejects it. Let handlers change one `lyn.State` variable, and compute a second variable from it.

## Passing state to child components

Pass state, or values derived from it, as ordinary props. When the parent's state changes, the child re-renders with the new props.

`ui/components/counter_badge.lyng`:

```go
package components

import "github.com/lynjsx/lyn-go/lyn"

// CounterBadge has no state of its own: it shows the props it is given.
func CounterBadge(label string, count int, double int) lyn.Node {
	return (
		<span class="badge">
			{label}: <strong>{count}</strong> (2× = {double})
		</span>
	)
}
```

`ui/pages/dashboard.lyng`:

```go
package pages

import (
	"github.com/lynjsx/lyn-go/lyn"

)

func Dashboard() lyn.Node {
	current := lyn.State(0)
	double := current * 2

	return (
		<div>
			<button onClick={() => current++}>Increment</button>
			<CounterBadge label="Clicks" count={current} double={double} />
		</div>
	)
}
```

The badge says "Clicks: 0 (2× = 0)". Each click on **Increment** updates it: "Clicks: 1 (2× = 2)".

A child can also have state of its own. It keeps that state when the parent passes new props:

`ui/components/stepper.lyng`:

```go
package components

import "github.com/lynjsx/lyn-go/lyn"

// Stepper has its own state (clicks) and also shows a prop from its parent (total).
func Stepper(total int) lyn.Node {
	clicks := lyn.State(0)
	return <p class="stepper">Parent total {total}, my clicks {clicks} <button onClick={() => clicks++}>mine</button></p>
}
```

Use it as `<Stepper total={total} />` in a page that has `total := lyn.State(0)` (the page in the next section does). Click "mine" and then the parent's button: the text shows "Parent total 1, my clicks 1".

To let a child run code that belongs to the parent (a "Delete" button inside a reusable dialog), give it a `lyn.Handler` prop. See [Let a child component run the parent's handler](browser-code.md#let-a-child-component-run-the-parents-handler).

## Children and optional props

A component can wrap other markup, like a `<div>` does. Add a parameter `children lyn.Node`: whatever you write between the opening and closing tags arrives there.

A comment `//lyn:optional name, ...` right above the function lets callers leave those props out. A left-out prop gets Go's zero value (`""`, `0`, `false`, `nil`). `children` and `lyn.Handler` props are always optional.

`ui/components/panel.lyng`:

```go
package components

import "github.com/lynjsx/lyn-go/lyn"

// Panel wraps whatever you put between <Panel> and </Panel>.
// note is optional: callers may leave it out, and it is then "".
//
//lyn:optional note
func Panel(title string, note string, children lyn.Node) lyn.Node {
	return (
		<section class="panel">
			<h2>{title}</h2>
			{note != "" ? <p class="note">{note}</p> : nil}
			<div class="panel-body">{children}</div>
		</section>
	)
}
```

`ui/components/drawer.lyng`:

```go
package components

import "github.com/lynjsx/lyn-go/lyn"

// Drawer shows or hides its children. children is rendered once, on the server,
// so it is hidden with the hidden attribute instead of being removed.
func Drawer(title string, children lyn.Node) lyn.Node {
	open := lyn.State(false)
	return (
		<div class="drawer">
			<button onClick={() => open = !open}>{open ? "Hide " + title : "Show " + title}</button>
			<div hidden={!open}>{children}</div>
		</div>
	)
}
```

`ui/pages/settings.lyng`:

```go
package pages

import (
	"github.com/lynjsx/lyn-go/lyn"

)

func Settings() lyn.Node {
	dark := lyn.State(false)
	total := lyn.State(0)

	return (
		<main>
			<Panel title="Profile">
				<p>Signed in as Ana.</p>
			</Panel>

			<Panel title="Appearance" note="Saved in this browser only.">
				<button onClick={() => dark = !dark}>{dark ? "Use light theme" : "Use dark theme"}</button>
			</Panel>

			<Drawer title="shipping info">
				<p>We ship within 2 days.</p>
			</Drawer>

			<button onClick={() => total++}>Parent +1</button>
			<Stepper total={total} />
		</main>
	)
}
```

You see two panels; only the second has a note. The theme button inside the second panel works: its handler belongs to `Settings`, which wrote it, even though `Panel` places it. "Show shipping info" reveals the paragraph and turns into "Hide shipping info".

`Panel` has no state, so it ships no JavaScript: a page made only of such components (no state, no handlers) has no component script at all. (With `"navigation": "spa"` in `lyn.json` the page still loads Lyn's small shared script, which makes links swap pages in place.)

**Common mistake:** showing `children` with a condition that reads state, such as `{open ? <div>{children}</div> : nil}`. `lyn check` says `"children" is server-rendered markup (lyn.Node), so it can't be re-rendered by browser code`. Render it once and toggle `hidden={!open}`, as `Drawer` does.

## Controlled forms: text, select, checkbox, submit

A "controlled" field shows a state value and updates it as the user types: `value={name}` plus `onInput={(e) => name = e.target.value}`. For a `<select>` use `onChange` with `e.target.value`; for a checkbox, `checked={...}` and `onChange` with `e.target.checked`. In `onSubmit`, call `e.preventDefault()` so the browser doesn't reload the page.

`ui/pages/profile.lyng`:

```go
package pages

import (
	"context"
	"net/http"
	"strings"

	"github.com/lynjsx/lyn-go/lyn"
)

// SaveProfile runs on the server. Lyn fills in ctx; the browser sends the other three values.
func SaveProfile(ctx context.Context, name string, role string, newsletter bool) (string, error) {
	name = strings.TrimSpace(name)
	if len(name) < 2 {
		return "", lyn.NewRpcError("Name must be at least 2 characters", http.StatusUnprocessableEntity)
	}
	if role != "member" && role != "staff" && role != "admin" {
		return "", lyn.NewRpcError("Unknown role", http.StatusUnprocessableEntity)
	}
	// ... save to the database here ...
	return name, nil
}

func Profile() lyn.Node {
	name := lyn.State("")
	role := lyn.State("member")
	newsletter := lyn.State(true)
	saving := lyn.State(false)
	errMsg := lyn.State("")
	notice := lyn.State("")

	return (
		<form onSubmit={(e) => {
			e.preventDefault() // stop the browser from reloading the page
			saving = true
			errMsg = ""
			notice = ""
			saved, err := SaveProfile(name, role, newsletter)
			saving = false
			if err != nil {
				errMsg = err.Error()
				return
			}
			notice = "Saved profile for " + saved
		}}>
			<label>
				Name
				<input type="text" value={name} onInput={(e) => name = e.target.value} />
			</label>

			<label>
				Role
				<select value={role} onChange={(e) => role = e.target.value}>
					<option value="member">Member</option>
					<option value="staff">Staff</option>
					<option value="admin">Admin</option>
				</select>
			</label>

			<label>
				<input type="checkbox" checked={newsletter} onChange={(e) => newsletter = e.target.checked} />
				Subscribe to updates
			</label>

			<button type="submit" disabled={saving}>{saving ? "Saving..." : "Save changes"}</button>

			{errMsg != "" ? <p class="error">{errMsg}</p> : nil}
			{notice != "" ? <p class="ok">{notice}</p> : nil}
			<p>Preview: {name} / {role} / {newsletter ? "subscribed" : "not subscribed"}</p>
		</form>
	)
}
```

Type "A" and press Enter: "Name must be at least 2 characters" appears and the page doesn't reload. Pick "Staff" and untick the box: the preview line follows. Type "Ana" and click **Save changes**: the error goes away and "Saved profile for Ana" appears.

With the two-value form `saved, err := SaveProfile(...)`, a failed call sets `err` instead of stopping the handler; `err.Error()` is the message you gave `lyn.NewRpcError`. Always check input again on the server: browser checks can be skipped. See [validate.md](validate.md) for rule-based checks.

**Common mistake:** `onChange` on a text `<input>`. It only fires when the field loses focus, as in plain HTML. Use `onInput` for text boxes.

## List state patterns: add, toggle, filter, remove

Slices in state are changed by assigning a new slice (or changing an item in place). The `lyn` helpers run in the browser too:

- **add:** `tasks = append(tasks, Task{...})`
- **toggle or edit one item:** `tasks = lyn.MapSlice(tasks, func(x Task) Task { ...; return x })`
- **remove:** `tasks = lyn.Filter(tasks, func(x Task) bool { return x.ID != id })`
- **show a filtered view:** a derived `visible := lyn.Filter(tasks, ...)`; count with `lyn.Count`
- **render:** `lyn.Map(visible, func(t Task) lyn.Node { ... })`

`ui/pages/tasks.lyng`:

```go
package pages

import (
	"strings"

	"github.com/lynjsx/lyn-go/lyn"
)

type Task struct {
	ID    int    `json:"id"`
	Title string `json:"title"`
	Done  bool   `json:"done"`
}

func Tasks() lyn.Node {
	tasks := lyn.State([]Task{
		{ID: 1, Title: "Write tests", Done: true},
		{ID: 2, Title: "Deploy", Done: false},
	})
	nextID := lyn.State(3)
	draft := lyn.State("")
	filter := lyn.State("all") // "all", "open" or "done"

	// Derived: the tasks the current filter shows.
	visible := lyn.Filter(tasks, func(t Task) bool {
		if filter == "open" {
			return !t.Done
		}
		if filter == "done" {
			return t.Done
		}
		return true
	})
	left := lyn.Count(tasks, func(t Task) bool { return !t.Done })

	return (
		<section>
			<form onSubmit={(e) => {
				e.preventDefault()
				title := strings.TrimSpace(draft)
				if title == "" {
					return
				}
				tasks = append(tasks, Task{ID: nextID, Title: title})
				nextID++
				draft = ""
			}}>
				<input value={draft} onInput={(e) => draft = e.target.value} placeholder="New task..." />
				<button type="submit">Add</button>
			</form>

			<p>
				<button onClick={() => filter = "all"}>All</button>
				<button onClick={() => filter = "open"}>Open</button>
				<button onClick={() => filter = "done"}>Done</button>
				{left} left
			</p>

			<ul>
				{lyn.Map(visible, func(t Task) lyn.Node {
					return (
						<li key={t.ID}>
							<input
								type="checkbox"
								checked={t.Done}
								onChange={() => tasks = lyn.MapSlice(tasks, func(x Task) Task {
									if x.ID == t.ID {
										x.Done = !x.Done
									}
									return x
								})}
							/>
							<span>{t.Title}</span>
							<button onClick={() => tasks = lyn.Filter(tasks, func(x Task) bool { return x.ID != t.ID })}>×</button>
						</li>
					)
				})}
			</ul>
		</section>
	)
}
```

Type "Write docs" and press Enter: it is added and the box empties ("2 left"). An empty box adds nothing. Tick "Deploy": "1 left". **Open** shows only unfinished tasks, **Done** only finished ones; × removes a task in any view.

**Common mistakes:**

- **Changing the full list by the position in a filtered list.** In `lyn.MapIndexed(visible, func(i int, t Task) ...)`, `tasks[i]` is not the same task as `visible[i]` once a filter is on. Find items by ID, as above.
- **New IDs from `len(tasks) + 1`.** After a removal two tasks can get the same ID, and keys must be unique. Keep a counter in state (`nextID`) or let the server assign IDs.
- **`slices.Delete`, `make` or `copy` in a handler.** They have no browser version. Use `lyn.Filter`, `slices.Concat` or a literal such as `[]Task{}` (see [the function list](browser-code.md#standard-library-and-lyn-helpers-in-the-browser)).

## Tabs and stacked modals

A tab bar is a state string and a `? :`. For dialogs, use Lyn's z-index manager so a dialog opened from another dialog sits on top of it, without guessing numbers like `z-index: 9999`:

- `lyn.ZIndexNext("modal")` reserves the next z-index on the `modal` layer (501, then 502, ...).
- `lyn.ZIndexRelease("modal", z)` gives it back when the dialog closes.
- `lyn.ZIndex("overlay")` is a layer's base value. The layers are `base` 0, `sticky` 100, `dropdown` 200, `overlay` 300, `drawer` 400, `modal` 500, `popover` 600, `toast` 700, `tooltip` 800 (see [ui.md](ui.md)).

They work on the server and in the browser.

`ui/pages/tabs.lyng`:

```go
package pages

import "github.com/lynjsx/lyn-go/lyn"

func Tabs() lyn.Node {
	tab := lyn.State("details")
	confirmZ := lyn.State(0) // 0 means "closed"; otherwise the dialog's z-index
	helpZ := lyn.State(0)

	return (
		<div>
			<nav>
				<button class={tab == "details" ? "active" : ""} onClick={() => tab = "details"}>Details</button>
				<button class={tab == "activity" ? "active" : ""} onClick={() => tab = "activity"}>Activity</button>
				<button onClick={() => confirmZ = lyn.ZIndexNext("modal")}>Delete...</button>
			</nav>

			{tab == "details" ? <p>Overview and specification details.</p> : <p>Recent activity.</p>}

			{confirmZ > 0 ? (
				<div class="backdrop" style={"position:fixed; inset:0; background:rgba(0,0,0,.4); z-index:" + lyn.Str(confirmZ)}>
					<div class="dialog" role="dialog" aria-modal="true">
						<h3>Delete this item?</h3>
						<button onClick={() => helpZ = lyn.ZIndexNext("modal")}>What happens?</button>
						<button onClick={() => {
							lyn.ZIndexRelease("modal", confirmZ)
							confirmZ = 0
						}}>Cancel</button>
					</div>
				</div>
			) : nil}

			{helpZ > 0 ? (
				<div class="backdrop" style={"position:fixed; inset:0; background:rgba(0,0,0,.4); z-index:" + lyn.Str(helpZ)}>
					<div class="dialog" role="dialog" aria-modal="true">
						<p>The item moves to the trash for 30 days.</p>
						<button onClick={() => {
							lyn.ZIndexRelease("modal", helpZ)
							helpZ = 0
						}}>Got it</button>
					</div>
				</div>
			) : nil}
		</div>
	)
}
```

**Activity** switches the text and moves the `active` class. **Delete...** opens a dialog at z-index 501; **What happens?** opens a second one at 502, on top of the first. **Got it** and **Cancel** close them and release their numbers, so the next dialog gets 501 again.

For a ready-made dialog, see the `Modal` component in [Using the pre-built components](#using-the-pre-built-components).

## Context: state shared between components

Two separate components can share state by name with `lyn.Context("key", initial)`. Both get the same value; when one changes it, the other updates. Use it for things like a cart badge in the header and "Add to cart" buttons further down. See [Context](glossary.md#context-lyncontext) in the glossary.

`ui/components/cart_badge.lyng`:

```go
package components

import "github.com/lynjsx/lyn-go/lyn"

// CartBadge shows the shared "cart" context.
func CartBadge() lyn.Node {
	cart := lyn.Context("cart", []string{})
	return <span class="pill">Cart ({len(cart)})</span>
}
```

`ui/components/add_to_cart.lyng`:

```go
package components

import "github.com/lynjsx/lyn-go/lyn"

// AddToCart changes the same "cart" context, so every CartBadge on the page updates.
func AddToCart(sku string) lyn.Node {
	cart := lyn.Context("cart", []string{})
	return <button onClick={() => cart = append(cart, sku)}>Add {sku}</button>
}
```

`ui/pages/shop.lyng`:

```go
package pages

import (
	"github.com/lynjsx/lyn-go/lyn"

)

func Shop() lyn.Node {
	return (
		<main>
			<header><CartBadge /></header>
			<AddToCart sku="TEA-1" />
			<AddToCart sku="MUG-2" />
		</main>
	)
}
```

The badge says "Cart (0)". Each **Add** button adds one: "Cart (1)", "Cart (2)".

Put the badge in your [layout](glossary.md#layout) and, with `"navigation": "spa"`, the count survives as the user follows links (see `examples/site/ui/pages/layout.lyng`). Use the same key and the same initial value everywhere. Don't confuse `lyn.Context` with Go's `context.Context` (the `ctx` of server functions).

## Calling APIs and uploading files: `lyn.Call`

Handlers already call your server functions directly. `lyn.Call` is for the rest: JSON endpoints and external APIs, browser APIs that return a Promise, and file uploads. It gives you reactive variables for the result and its progress, so you don't track "loading" and "error" by hand.

```go
data, status, errMsg, loading, run, progress := lyn.Call[T](target, options...)
```

| Variable | On the server | In the browser |
| --- | --- | --- |
| `data` (type `T`) | zero value | the parsed JSON (or text, or the callback's result) |
| `status` | `"idle"` | `"idle"`, `"loading"`, `"success"` or `"error"` |
| `errMsg` | `""` | the error message, or `""` |
| `loading` | `false` | `true` while the call runs |
| `run` | does nothing | starts the call: `onClick={run}` or `run(payload)` in a handler |
| `progress` (optional 6th) | `0` | upload progress, 0 to 100 |

Write `_` for the ones you don't need. Declare `lyn.Call` at the top level of the component, like `lyn.State`. `target` is a URL or a Go `func` literal. Options: `lyn.CallMethod("POST")`, `lyn.CallLazy(true)`, `lyn.CallBody(...)`, `lyn.CallHeaders(map[string]string{...})`, `lyn.CallCredentials("include")`.

A call never runs on the server: the first HTML shows the zero values, and the browser runs the call after the page loads. If a new call starts before the last one finished, the old one is cancelled, and calls stop when the component leaves the page. Pages that don't use `lyn.Call` don't load its code.

These examples use the JSON endpoints in this file:

`ui/api/api.lyng`:

```go
package api

import (
	"context"
	"net/http"
	"strings"

	"github.com/lynjsx/lyn-go/lyn"
)

type Item struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

//lyn:route GET /api/items
func ListItems(ctx context.Context) []Item {
	return []Item{{ID: 1, Name: "Green tea"}, {ID: 2, Name: "Mug"}}
}

//lyn:route POST /api/tickets
func CreateTicket(ctx context.Context, title string) (map[string]any, error) {
	title = strings.TrimSpace(title)
	if title == "" {
		return nil, lyn.NewRpcError("Title is required", http.StatusUnprocessableEntity)
	}
	return map[string]any{"id": 42, "title": title}, nil
}

//lyn:route POST /api/avatar
func UploadAvatar(ctx context.Context, file *lyn.UploadedFile) (map[string]any, error) {
	if err := file.Validate(lyn.UploadRules{MaxBytes: 2 << 20, AllowedMIMEs: []string{"image/*"}}); err != nil {
		return nil, err
	}
	// ... store it, e.g. with src/storage ...
	return map[string]any{"name": file.Name, "size": file.Size}, nil
}
```

### Fetch JSON (GET)

A `GET` runs by itself as soon as the page has loaded.

`ui/pages/items.lyng`:

```go
package pages

import "github.com/lynjsx/lyn-go/lyn"

type ShopItem struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

func Items() lyn.Node {
	// Runs in the browser after the page loads (a GET runs at once).
	items, _, errMsg, loading, reload := lyn.Call[[]ShopItem]("/api/items")

	return (
		<section>
			<button onClick={reload} disabled={loading}>{loading ? "Loading..." : "Refresh"}</button>
			{errMsg != "" ? <p class="error">{errMsg}</p> : nil}
			<ul>
				{lyn.Map(items, func(it ShopItem) lyn.Node {
					return <li key={it.ID}>{it.Name}</li>
				})}
			</ul>
		</section>
	)
}
```

The list fills in with "Green tea" and "Mug" right after the page appears. **Refresh** fetches it again.

The same works for an external API (`lyn.Call[[]Repo]("https://api.example.com/repos")`), as long as that API allows requests from your site (CORS). Don't put API keys in `lyn.CallHeaders`: they would be in the page. Call such APIs from a server function instead.

### Send a POST

A call with another method (`POST`, `PUT`, `DELETE`) waits until you call `run`. Pass a map or struct and it is sent as JSON; the endpoint's parameters are filled from its fields.

`ui/pages/ticket.lyng`:

```go
package pages

import "github.com/lynjsx/lyn-go/lyn"

type NewTicket struct {
	ID    int    `json:"id"`
	Title string `json:"title"`
}

func Ticket() lyn.Node {
	title := lyn.State("")
	// A POST waits until you call submit(...).
	created, status, errMsg, sending, submit := lyn.Call[NewTicket]("/api/tickets", lyn.CallMethod("POST"))

	return (
		<form onSubmit={(e) => {
			e.preventDefault()
			submit(map[string]any{"title": title})
		}}>
			<input value={title} onInput={(e) => title = e.target.value} />
			<button type="submit" disabled={sending}>{sending ? "Sending..." : "Create ticket"}</button>
			{status == "success" ? <p>Created #{created.ID}: {created.Title}</p> : nil}
			{errMsg != "" ? <p class="error">{errMsg}</p> : nil}
		</form>
	)
}
```

Submit an empty form: "Title is required" (the endpoint's message). Type "Broken tap" and submit: "Created #42: Broken tap", and the error disappears.

**Common mistake:** `submit(title)` with a plain string. A single string argument is taken as a new URL, not as the body. Wrap it: `submit(map[string]any{"title": title})`.

### Wrap a server function or a browser Promise API

`target` can be a `func` literal. Inside it you can call your server functions or browser APIs that return a Promise (such as `navigator.clipboard.readText()`); Lyn waits for the result and fills in the variables. A callback with parameters waits until you call `run(...)`; one without parameters runs on load unless you add `lyn.CallLazy(true)`.

`ui/pages/quick.lyng`:

```go
package pages

import (
	"context"
	"strings"

	"github.com/lynjsx/lyn-go/lyn"
)

// StoreNote is a server function; Lyn fills in ctx.
func StoreNote(ctx context.Context, text string) (string, error) {
	return "Stored: " + strings.TrimSpace(text), nil
}

func Quick() lyn.Node {
	draft := lyn.State("")

	// A callback that takes arguments waits until you call save(...).
	saved, status, errMsg, saving, save := lyn.Call[string](func(text string) string {
		return StoreNote(text)
	})

	// A browser Promise API. CallLazy(true): only when the user clicks.
	pasted, _, clipErr, _, paste := lyn.Call[string](func() any {
		return navigator.clipboard.readText()
	}, lyn.CallLazy(true))

	return (
		<section>
			<input value={draft} onInput={(e) => draft = e.target.value} />
			<button onClick={() => save(draft)} disabled={saving}>{saving ? "Saving..." : "Save"}</button>
			<button onClick={paste}>Paste</button>
			{status == "success" ? <p>{saved}</p> : nil}
			{errMsg != "" ? <p class="error">{errMsg}</p> : nil}
			{pasted != "" ? <p>Clipboard: {pasted}</p> : nil}
			{clipErr != "" ? <p class="error">{clipErr}</p> : nil}
		</section>
	)
}
```

Type " hello " and click **Save**: "Stored: hello". **Paste** shows the clipboard text, or, if the browser refuses (for example because the page doesn't have focus), its error message.

### Upload a file with progress

Declare all six variables. Pass a file from `e.target.files` to `run`: Lyn sends it as `multipart/form-data` under the field name `file` and updates `progress` from 0 to 100 while it uploads. On the server, a `*lyn.UploadedFile` parameter named `file` receives it.

`ui/pages/avatar.lyng`:

```go
package pages

import "github.com/lynjsx/lyn-go/lyn"

type UploadResult struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
}

func Avatar() lyn.Node {
	// Six variables: the last one is the upload progress, 0 to 100.
	uploaded, status, errMsg, uploading, upload, progress := lyn.Call[UploadResult](
		"/api/avatar",
		lyn.CallMethod("POST"),
	)

	return (
		<div>
			<input type="file" accept="image/*" disabled={uploading} onChange={(e) => {
				if e.target.files.length > 0 {
					upload(e.target.files[0])
				}
			}} />
			{uploading ? <progress max="100" value={progress}>{progress}%</progress> : nil}
			{status == "success" ? <p>Uploaded {uploaded.Name} ({uploaded.Size} bytes)</p> : nil}
			{errMsg != "" ? <p class="error">{errMsg}</p> : nil}
		</div>
	)
}
```

Pick an image: a progress bar fills while it uploads, then "Uploaded photo.png (48213 bytes)" with your file's name and size. Pick a text file: the endpoint's validation error, "Unsupported file type 'text/plain'.", appears instead. To keep the file, see [storage.md](storage.md) and [USERGUIDE §6.4](../USERGUIDE.md#64-multipart-file-uploads-lynuploadedfile).

## Drag and drop

The HTML5 drag events work as handlers like any other: `onDragStart`, `onDragOver`, `onDragEnter`, `onDragLeave`, `onDrop`, `onDragEnd`. Mark the element you can pick up with `draggable="true"`, and call `e.preventDefault()` in `onDragOver` so the browser allows a drop there. `e.dataTransfer` is the browser's own object.

`ui/pages/board.lyng`:

```go
package pages

import "github.com/lynjsx/lyn-go/lyn"

type Card struct {
	ID    int    `json:"id"`
	Title string `json:"title"`
	Col   string `json:"col"`
}

func Board() lyn.Node {
	columns := []string{"todo", "done"}
	cards := lyn.State([]Card{
		{ID: 1, Title: "Ship v1", Col: "todo"},
		{ID: 2, Title: "Write docs", Col: "done"},
	})
	dragging := lyn.State(0) // ID of the card being dragged, 0 = none
	overCol := lyn.State("")  // column under the pointer

	return (
		<div class="board">
			{lyn.Map(columns, func(col string) lyn.Node {
				return (
					<section
						key={col}
						class={overCol == col ? "col drop-active" : "col"}
						onDragOver={(e) => {
							e.preventDefault() // allow dropping here
							overCol = col
						}}
						onDragLeave={() => overCol = ""}
						onDrop={(e) => {
							e.preventDefault()
							overCol = ""
							if dragging != 0 {
								cards = lyn.MapSlice(cards, func(c Card) Card {
									if c.ID == dragging {
										c.Col = col
									}
									return c
								})
								dragging = 0
							}
						}}
					>
						<h3>{col}</h3>
						{lyn.Map(lyn.Filter(cards, func(c Card) bool { return c.Col == col }), func(c Card) lyn.Node {
							return (
								<article
									key={c.ID}
									draggable="true"
									onDragStart={(e) => {
										dragging = c.ID
										e.dataTransfer.effectAllowed = "move"
									}}
									onDragEnd={() => {
										dragging = 0
										overCol = ""
									}}
								>
									{c.Title}
								</article>
							)
						})}
					</section>
				)
			})}
		</div>
	)
}
```

Drag "Ship v1" over the "done" column: the column gets the `drop-active` class (style it in your CSS). Drop it there: the card moves to "done". To save the move, call a server function in `onDrop` (`cards = MoveCard(dragging, col)`).

## Permission-gated UI (`permission`, `isAllowed` / `is_allowed`, `//lyn:permission`)

You can gate HTML elements, child components, and whole components or server endpoints with **Granular RBAC Permission Objects** directly inside `.lyng` files:

- **JSX `permission="..."` attribute**: works on any HTML element or component tag. The `.lyng` compiler guards rendering on both SSR and compiled browser JS and **strips the `permission` attribute** so it never appears in the DOM:
  ```go
  <div permission="catalog.manage" class="admin-tools">
  	<a href="/_lyn/admin#catalog">Manage Catalog</a>
  </div>
  <PricingEditor permission="catalog.pricing" />
  ```
- **`isAllowed("key")` / `is_allowed("key")` (or `lyn.IsAllowed("key")`)**: check permissions in component bodies and inline JSX expressions (supports OR expressions like `"catalog.export|catalog.admin"` and wildcards like `"catalog.*"`). A page whose browser code asks for a permission also carries `<meta name="lyn-permissions" content='[...]'>`, so browser updates evaluate the same grants:
  ```go
  func ProductsToolbar() lyn.Node {
  	canManage := isAllowed("catalog.manage")
  	return (
  		<section>
  			{canManage ? <a href="/_lyn/admin#catalog">Edit</a> : nil}
  			{is_allowed("catalog.export|catalog.admin") && <a href="/api/catalog">Export JSON</a>}
  		</section>
  	)
  }
  ```
- **Component & endpoint directive (`//lyn:permission`)**: put `//lyn:permission` above a component to hide it (or render fallback HTML) when denied, or above a `//lyn:route` endpoint / RPC to enforce HTTP `401` (signed out) / `403` (forbidden) on the server:
  ```go
  // Hides the component (or renders fallback HTML) when denied:
  //lyn:permission billing.view label="View Billing" group="Billing" fallback="<p>Upgrade plan</p>"
  func BillingCard() lyn.Node { ... }

  // Enforces HTTP 401/403 on the server:
  //lyn:permission catalog.manage
  //lyn:route POST /api/admin/products
  func AdminCreateProduct(...) ...
  ```

Always guard mutating endpoints and RPCs on the server with `//lyn:permission` or `//lyn:auth` — hiding a button in JSX only affects the UI. All declared permission keys are automatically discovered and managed through Roles and User Groups in `/_lyn/admin#rbac/roles` (see [admin.md](admin.md#granular-rbac--permission-objects) and [auth.md](auth.md#granular-rbac-permission-objects-roles--user-groups)).

## Using the pre-built components

Need a data table, pagination, a dialog or a create/edit/delete panel? Lyn ships ready-made components that you copy into your app and then own like your own code:

```bash
lyn ui:list            # DataTable, Pagination, Modal, CrudPanel
lyn ui:add Modal .     # copies it to ui/components/modal.lyng
```

See [ui-kit.md](ui-kit.md) for each component's props and examples.

## Not available in Go yet

The PHP version of Lyn has a few things the Go version doesn't (yet). Until it does, use the workaround:

- **Sending only the fields browser code reads.** Go sends the whole value; exclude fields with `json:"-"` or pass a smaller struct ([What reaches the browser](#what-reaches-the-browser)).
- **`key` on a component in a browser-rendered list.** The key is ignored for the component's own state, which then follows the row's position. Keep row data in the parent's list ([Components inside re-rendered markup](#components-inside-re-rendered-markup)).
- **Automatic `"true"`/`"false"` on `aria-*`, `spellcheck`, `draggable` and `contenteditable`.** Pass `lyn.Str(open)` ([Attribute values](#attribute-values)).
- **Using the event in a local handler function**, or browser globals in one. Use an inline arrow handler ([Local handler functions](#local-handler-functions)).
- **Clear errors for some mistakes.** A lowercase `onclick={...}` or a `? :` inside a Go literal is reported as "generated Go code syntax error" followed by generated code; look at the line of your `.lyng` file it names.
