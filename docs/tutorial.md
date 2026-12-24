# Tutorial: build a to-do app, step by step

This tutorial takes you from an empty folder to a tested, working to-do app in one binary. It is written for developers who know a little Go and HTML but are new to Lyn. Each step adds one idea, shows the complete file, and explains what happens and why. Allow about an hour.

**What you will learn:**

- how a `.lyng` page turns into a URL;
- how the server renders HTML and the browser takes over the interactive parts;
- reactive state (`lyn.State`), form handling, and server functions called from the browser;
- returning errors to the browser;
- testing pages and server functions, and measuring coverage;
- building one binary you can deploy.

**What you need:** Go 1.24 or newer (`go version`), git, and a terminal. No Node.js. macOS: `brew install go`. Ubuntu's own Go
is too old: [go.dev/doc/install](https://go.dev/doc/install) has the lines to copy.

Words that may be new are explained in the [glossary](glossary.md).

---

## Step 1: Install the `lyn` command and create an app

Get the Lyn-Go source and install its command-line tool:

```bash
git clone https://github.com/lynjsx/lyn-go.git
cd lyn-go
./setup
export PATH="$(go env GOPATH)/bin:$PATH"
lyn version
```

`./setup` installs `lyn` into Go's bin folder (it runs `go install ./cmd/lyn`), and the `export` line lets your shell find it there. That line only lasts for the current terminal: to keep it, add it to your shell's startup file (`~/.zshrc` or `~/.bashrc`). If you set `GOBIN`, use the line that `./setup` prints.

On Windows, run `go install ./cmd/lyn` instead of `./setup`. Go's installer normally puts that bin folder on your `PATH`.

Now create the app. Go back to the folder where you keep your projects (outside `lyn-go`):

```bash
cd ..
lyn new todo --minimal
cd todo
```

You get:

```text
todo/
├── dev               # starts the app: ./dev (dev.cmd is the same for Windows)
├── go.mod             # your Go module
├── lyn.json           # Lyn settings: folders, SPA navigation, database, port
├── .env               # APP_NAME, APP_ENV and a random APP_KEY (not committed)
├── main.go            # starts the web server
├── app/boot.go        # the bootstrap: .env, lyn.json, the database
├── public/site.css    # static files are served from public/
├── database/migrations/
└── ui/
    ├── pages/
    │   ├── index.lyng     # the page at /
    │   ├── layout.lyng    # the frame around every page (nav bar)
    │   └── not_found.lyng # the 404 page
    └── components/
        └── counter.lyng   # a small component the home page shows
```

This is the layout every Lyn port uses ([project-structure.md](project-structure.md)).

Open `go.mod`. It makes your app use the Lyn code your `lyn` command came from. If your checkout is exactly at a release, you see a `require` line with that release, which Go downloads. Otherwise a `replace` line points at your checkout.

## Step 2: Run it

```bash
./dev
```

`./dev` runs `lyn serve` with the Lyn version your app uses, so it also works for a teammate who has only Go installed. On Windows, run `.\dev`.

Open <http://127.0.0.1:8080>. You see a greeting page with a name box. Leave `lyn serve` running in its own terminal for the rest of the tutorial: every time you save a file, it rebuilds the app and reloads the browser tab.

Also open <http://127.0.0.1:8080/_lyn/studio>. That is **Studio**, a development dashboard: it lists your pages and server functions and shows every request. It only runs under `lyn serve`.

> **Port 8080 already in use?** Run `./dev --port=8090` and use that port instead.

## Step 3: A page that shows data from the server

Create `ui/pages/todos.lyng`:

```go
package pages

import (
	"sync"

	"github.com/lynjsx/lyn-go/lyn"
)

// Todo is one item on the list. The json tags name the fields the browser sees.
type Todo struct {
	ID    int    `json:"id"`
	Title string `json:"title"`
	Done  bool   `json:"done"`
}

// The list lives in memory: it is shared by every visitor and lost on restart.
// The mutex stops two requests from changing it at the same time.
var (
	mu     sync.Mutex
	todos  = []Todo{{ID: 1, Title: "Learn Lyn"}, {ID: 2, Title: "Build something"}}
	nextID = 3
)

// ListTodos returns a copy, so callers can't change the shared slice by accident.
func ListTodos() []Todo {
	mu.Lock()
	defer mu.Unlock()
	return append([]Todo(nil), todos...)
}

// Todos is the page at /todos (the URL comes from the function name).
func Todos() lyn.Node {
	lyn.PageTitle("To-do")
	return (
		<section>
			<h1>To-do</h1>
			<ul>
				{lyn.Map(ListTodos(), func(t Todo) lyn.Node {
					return <li key={t.ID}>{t.Title}</li>
				})}
			</ul>
		</section>
	)
}
```

Save, then open <http://127.0.0.1:8080/todos>. You see two items.

**What just happened:**

- **The URL comes from the function name.** `Todos` in `ui/pages/` becomes `/todos`. `Index` would be `/`, and `OrderHistory` would be `/order-history`. The file name doesn't matter.
- **A function that returns `lyn.Node` is UI.** The tags inside `return ( ... )` are JSX: HTML written inside Go. `{t.Title}` inserts a Go value, escaped so it is safe to show.
- **`lyn.Map` turns a slice into a list of elements.** `key={t.ID}` gives each item a stable identity, which the browser uses later when the list changes.
- **This page sends no JavaScript at all.** Nothing on it can change, so the server sends finished HTML. Use your browser's "View source" to check.
- **The `sync.Mutex` matters.** A Go web server handles many requests at once. Without the lock, two requests changing `todos` at the same moment could corrupt it.

## Step 4: Add items from a form

Now make the page interactive. Replace `ui/pages/todos.lyng` with:

```go
package pages

import (
	"net/http"
	"strings"
	"sync"

	"github.com/lynjsx/lyn-go/lyn"
)

// Todo is one item on the list. The json tags name the fields the browser sees.
type Todo struct {
	ID    int    `json:"id"`
	Title string `json:"title"`
	Done  bool   `json:"done"`
}

// The list lives in memory: it is shared by every visitor and lost on restart.
// The mutex stops two requests from changing it at the same time.
var (
	mu     sync.Mutex
	todos  []Todo
	nextID = 1
)

// ListTodos returns a copy, so callers can't change the shared slice by accident.
func ListTodos() []Todo {
	mu.Lock()
	defer mu.Unlock()
	return append([]Todo(nil), todos...)
}

// AddTodo runs on the server when the browser calls it. It returns an error for bad
// input; the browser receives it as the second return value.
func AddTodo(title string) ([]Todo, error) {
	title = strings.TrimSpace(title)
	if title == "" {
		return nil, lyn.NewRpcError("Please type something first.", http.StatusUnprocessableEntity)
	}
	if len(title) > 100 {
		return nil, lyn.NewRpcError("Keep it under 100 characters.", http.StatusUnprocessableEntity)
	}
	mu.Lock()
	todos = append(todos, Todo{ID: nextID, Title: title})
	nextID++
	mu.Unlock()
	return ListTodos(), nil
}

// Todos is the page at /todos.
func Todos() lyn.Node {
	lyn.PageTitle("To-do")
	list := lyn.State(ListTodos()) // filled on the server, then kept in the browser
	draft := lyn.State("")         // what the user is typing
	errMsg := lyn.State("")        // the last error from the server, if any

	return (
		<section>
			<h1>To-do</h1>
			<form onSubmit={(e) => {
				e.preventDefault() // stop the browser from reloading the page
				items, err := AddTodo(draft)
				if err != nil {
					errMsg = err.Error()
					return
				}
				list = items
				draft = ""
				errMsg = ""
			}}>
				<input value={draft} onInput={(e) => draft = e.target.value} placeholder="What needs doing?" />
				<button type="submit">Add</button>
			</form>
			{errMsg != "" ? <p class="error">{errMsg}</p> : nil}
			<ul>
				{lyn.Map(list, func(t Todo) lyn.Node {
					return <li key={t.ID}>{t.Title}</li>
				})}
			</ul>
		</section>
	)
}
```

Add a few items. Then try adding an empty one: you get "Please type something first."

**What just happened:**

- **`lyn.State` makes a variable reactive.** `draft := lyn.State("")` is a string you read like any other. When an event handler changes it, every place that shows it updates by itself. You never touch the page's HTML from code.
- **The page became an island.** Because it has state and handlers, Lyn sends a small script for this component, and only this component. The first paint is still server-rendered HTML.
- **Handlers run in the browser.** `onInput={(e) => draft = e.target.value}` copies each keystroke into `draft`. Lyn compiles this Go-like code to JavaScript.
- **`AddTodo(draft)` inside a handler is a server call.** `AddTodo` doesn't return `lyn.Node`, so it is server code. When a handler calls it, Lyn sends the arguments to the server (`POST /_lyn/rpc`), runs the function there, and returns the result. You write a normal function call.
- **Errors come back as the second value.** `lyn.NewRpcError(message, status)` sends the message and an HTTP status to the browser, and `items, err := AddTodo(draft)` receives it. Always check `err` before you use the result.
- **Validate on the server.** The browser can't be trusted: anyone can call `/_lyn/rpc` with any arguments. That is why `AddTodo` trims and checks `title` itself.
- **`e.preventDefault()`** stops the browser's default form behaviour, a full page reload, so your handler stays in charge. Pressing Enter in the input submits the form too.

## Step 5: Tick off and delete items

Replace `ui/pages/todos.lyng` with the final version:

```go
package pages

import (
	"net/http"
	"strings"
	"sync"

	"github.com/lynjsx/lyn-go/lyn"
)

// Todo is one item on the list. The json tags name the fields the browser sees.
type Todo struct {
	ID    int    `json:"id"`
	Title string `json:"title"`
	Done  bool   `json:"done"`
}

// The list lives in memory: it is shared by every visitor and lost on restart.
// The mutex stops two requests from changing it at the same time.
var (
	mu     sync.Mutex
	todos  []Todo
	nextID = 1
)

// ListTodos returns a copy, so callers can't change the shared slice by accident.
func ListTodos() []Todo {
	mu.Lock()
	defer mu.Unlock()
	return append([]Todo(nil), todos...)
}

// AddTodo runs on the server when the browser calls it. It returns an error for bad
// input; the browser receives it as the second return value.
func AddTodo(title string) ([]Todo, error) {
	title = strings.TrimSpace(title)
	if title == "" {
		return nil, lyn.NewRpcError("Please type something first.", http.StatusUnprocessableEntity)
	}
	if len(title) > 100 {
		return nil, lyn.NewRpcError("Keep it under 100 characters.", http.StatusUnprocessableEntity)
	}
	mu.Lock()
	todos = append(todos, Todo{ID: nextID, Title: title})
	nextID++
	mu.Unlock()
	return ListTodos(), nil
}

// ToggleTodo flips an item between done and not done.
func ToggleTodo(id int) []Todo {
	mu.Lock()
	for i := range todos {
		if todos[i].ID == id {
			todos[i].Done = !todos[i].Done
		}
	}
	mu.Unlock()
	return ListTodos()
}

// DeleteTodo removes an item.
func DeleteTodo(id int) []Todo {
	mu.Lock()
	kept := todos[:0]
	for _, t := range todos {
		if t.ID != id {
			kept = append(kept, t)
		}
	}
	todos = kept
	mu.Unlock()
	return ListTodos()
}

// Todos is the page at /todos.
func Todos() lyn.Node {
	lyn.PageTitle("To-do")
	list := lyn.State(ListTodos()) // filled on the server, then kept in the browser
	draft := lyn.State("")         // what the user is typing
	errMsg := lyn.State("")        // the last error from the server, if any
	left := len(lyn.Filter(list, func(t Todo) bool { return !t.Done }))

	return (
		<section>
			<h1>To-do ({left} left)</h1>
			<form onSubmit={(e) => {
				e.preventDefault()
				items, err := AddTodo(draft)
				if err != nil {
					errMsg = err.Error()
					return
				}
				list = items
				draft = ""
				errMsg = ""
			}}>
				<input value={draft} onInput={(e) => draft = e.target.value} placeholder="What needs doing?" />
				<button type="submit">Add</button>
			</form>
			{errMsg != "" ? <p class="error">{errMsg}</p> : nil}
			<ul>
				{lyn.Map(list, func(t Todo) lyn.Node {
					return (
						<li key={t.ID}>
							<label>
								<input type="checkbox" checked={t.Done} onChange={() => list = ToggleTodo(t.ID)} />
								{t.Done ? <s>{t.Title}</s> : t.Title}
							</label>
							<button onClick={() => list = DeleteTodo(t.ID)}>Delete</button>
						</li>
					)
				})}
			</ul>
			{len(list) == 0 ? <p>Nothing to do. Add your first item above.</p> : nil}
		</section>
	)
}
```

**What just happened:**

- **`left` is a derived value.** It is computed from `list`, so it updates whenever `list` changes. Event handlers never assign to it.
- **`lyn.Filter` keeps the items for which the function returns true.** Here that's the ones not done, and `len(...)` counts them.
- **Handlers inside `lyn.Map` can use the loop variable.** `onChange={() => list = ToggleTodo(t.ID)}` knows which item was clicked.
- **Server functions return the whole new list.** The browser simply replaces `list`. That keeps the code simple, and the server stays the source of truth.

Reload the page: your items are still there, because they live in the server's memory. Restart `lyn serve` and they are gone. To keep them, store them in a database ([db.md](db.md)).

## Step 6: Test it

Tests catch mistakes before your users do. You will write two kinds.

**Unit tests for the server functions.** They are plain Go functions, so test them directly. Create `ui/pages/todos_test.go`:

```go
package pages

import "testing"

// Server functions are plain Go, so you can test them like any Go function.
func TestAddTodo(t *testing.T) {
	cases := []struct {
		name    string
		title   string
		wantErr bool
	}{
		{"normal title", "Buy milk", false},
		{"spaces are trimmed away, leaving nothing", "   ", true},
		{"too long", string(make([]byte, 101)), true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := AddTodo(c.title)
			if (err != nil) != c.wantErr {
				t.Fatalf("AddTodo(%q) error = %v, want error: %v", c.title, err, c.wantErr)
			}
		})
	}
}

func TestToggleAndDelete(t *testing.T) {
	items, _ := AddTodo("Walk the dog")
	id := items[len(items)-1].ID

	items = ToggleTodo(id)
	if !items[len(items)-1].Done {
		t.Fatal("ToggleTodo should mark the item done")
	}
	for _, it := range DeleteTodo(id) {
		if it.ID == id {
			t.Fatal("DeleteTodo should remove the item")
		}
	}
}
```

**An app test that renders the page and calls the server function over HTTP**, all in memory. Create `main_test.go` next to `main.go`:

```go
package main

import (
	"testing"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/lyntest"
)

// This test runs the whole app in memory: no server, no browser.
func TestTodoPage(t *testing.T) {
	c := lyntest.New(t, lyn.FromConfig("lyn.json"))

	// The page renders on the server.
	c.Get("/todos").AssertOK().AssertSee("Nothing to do")

	// Call the server function the way the browser does (POST /_lyn/rpc).
	c.RPC("todo/ui/pages.AddTodo", []any{"Buy milk"}).AssertRPCOk()

	// An empty title is refused with HTTP 422 and our message.
	c.RPC("todo/ui/pages.AddTodo", []any{""}).AssertStatus(422).AssertSee("Please type something first.")

	// The new item is part of the page now. AssertSee searches the raw HTML, where values that
	// can change in the browser sit between invisible markers (To-do (<!--pe:t:0-->1<!--/pe:t:0--> left)),
	// so check plain text such as the item's title.
	c.Get("/todos").AssertSee("Buy milk")
}
```

The function's full name in `c.RPC` is `<module>/<folder>.<Function>`. `lyn list` prints the names of all your server functions.

Run all tests:

```bash
lyn test ./...
```

```text
ok  	todo	0.398s
ok  	todo/ui/pages	0.511s
```

> **Why `lyn test` and not `go test`?** Your pages are compiled into generated Go files that live in `.lyn-cache/`, not next to your `.lyng` files. `lyn test` compiles first, then tells `go test` where to find the generated files (the [overlay](glossary.md#overlay)). Plain `go test ./...` can't see your pages. Every `go test` flag works with `lyn test`, e.g. `lyn test -run TestAddTodo -v ./...`.

Two things to know about `AssertSee`: it searches the raw HTML of the response, and that HTML includes the page's script.

- Values that can change in the browser sit between invisible markers: the heading is really `To-do (<!--pe:t:0-->1<!--/pe:t:0--> left)`, so `AssertSee("To-do (1 left)")` fails.
- `AssertDontSee("Nothing to do")` fails too, because that text is inside the island's script, ready for when the list becomes empty.

Assert on plain text such as an item's title, or test the logic directly as in `todos_test.go`.

## Step 7: Find untested code

```bash
lyn test -coverpkg=./... -coverprofile=cover.out ./...
lyn cover -func=cover.out
```

Part of the output:

```text
todo/ui/pages/todos.lyng:27:	ListTodos	100.0%
todo/ui/pages/todos.lyng:35:	AddTodo		100.0%
todo/ui/pages/todos.lyng:51:	ToggleTodo	100.0%
todo/ui/pages/todos.lyng:63:	DeleteTodo	100.0%
todo/ui/pages/todos.lyng:77:	Todos		87.0%
```

Each line names the `.lyng` file, the line where the function starts, and how much of it the tests ran. For a visual view, run `lyn cover -html=cover.out -o cover.html` and open `cover.html`: covered lines are green, untested lines red.

`-coverpkg=./...` counts code in every package, including pages exercised by the app test in the root package. Without it, each package only counts its own tests.

## Step 8: Build one binary and run it

```bash
lyn build --out=./dist/todo
LYN_ADDR=127.0.0.1:8090 ./dist/todo
```

`dist/todo` is a single file that holds your whole app: server, pages, browser runtime, `public/` and the `.sql` migrations. It runs in production, unless `APP_ENV` says otherwise. Copy it to a server and run it; it doesn't need Go, Lyn or Node.js there. `LYN_ADDR` sets the address it listens on (the default is `:8080`).

---

## What you learned

| Idea | Where you used it |
|---|---|
| A function returning `lyn.Node` in `ui/pages/` is a page, and its name sets the URL | `Todos` → `/todos` |
| JSX with `{...}` for Go values | `<li>{t.Title}</li>` |
| `lyn.State` for values that change in the browser | `list`, `draft`, `errMsg` |
| Event handlers (`onSubmit`, `onInput`, `onChange`, `onClick`) | the form, checkbox and delete button |
| Calling a server function from a handler | `AddTodo(draft)` |
| Returning errors with `lyn.NewRpcError` | empty or too-long titles |
| Derived values | `left` |
| Testing with `lyn test`, `lyntest` and `lyn cover` | Steps 6 and 7 |

## Where to go next

- **Keep the data:** store todos in SQLite or Postgres. See [db.md](db.md).
- **Give each user their own list:** add sign-up and login. See [auth.md](auth.md).
- **Validate richer forms:** see [validate.md](validate.md).
- **Show changes from other users live:** see [live.md](live.md).
- **Build more interactive components** (tabs, modals, forms, drag and drop): see [components.md](components.md).
- **Start from ready-made components** (data table, paging, modal, 10,000-row list, CRUD panel): see [ui-kit.md](ui-kit.md).
- **Understand what runs in the browser:** see [browser-code.md](browser-code.md).
- **More features:** the "I want to ..." table in [docs/README.md](README.md).

## Troubleshooting

| Symptom | Cause and fix |
|---|---|
| `lyn: command not found` | Go's bin folder isn't on your `PATH`; see Step 1. |
| `missing go.sum entry for module providing package github.com/lynjsx/lyn-go/...` | Go hasn't downloaded lyn-go's checksums yet. Run `go mod tidy` in your app's folder, then `lyn serve` again. (`lyn new` from lyn v0.2.0 installed with `go install ...@v0.2.0` skips this step; later versions run it for you.) |
| `lyn serve` says the address is in use | Another program uses port 8080. Run `lyn serve --port=8090`. |
| `go test ./...` says `undefined: Todos` or finds no pages | Use `lyn test ./...`, which adds the overlay. |
| The page doesn't change after you save | Look at the `lyn serve` terminal for a compile error. Errors name your `.lyng` file and line. |
| `lyn check` reports an error | Read the message: it names the file and line, and often suggests a fix ("Did you mean ...?"). |
| Clicking "Add" reloads the whole page | The `e.preventDefault()` line is missing from `onSubmit`. |
| Your items disappear after a restart | Expected: they live in memory. Use a database ([db.md](db.md)). |
