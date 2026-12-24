# Dev server, Lyn Studio and debugging (`lyn serve`, `src/dev`)

```go
import "github.com/lynjsx/lyn-go/src/dev"
```

`lyn serve` runs your app while you work on it. It rebuilds the app every time you save a file and updates the open browser tab, it shows errors as a readable page that points to your `.lyng` line, and it adds Lyn Studio, a developer console at `/_lyn/studio` where you can see requests, SQL queries, routes and more. This page also shows how to stop your server code at a chosen line with a debugger. Use `lyn serve` every day while you build; use `lyn build` for production.

**Words used on this page**

- **Dev server**: a server for development only. `lyn serve` is one: it watches your files and restarts your app for you.
- **Hot reload ([HMR](glossary.md#hmr))**: after you save a file, the page in your browser updates by itself, without you pressing reload, and interactive parts keep their state.
- **Lyn Studio**: a web page at `/_lyn/studio`, only on your own machine, that shows what your app is doing.
- **Profiler**: the Studio view that records each request (path, status, time) and each SQL query.
- **Panic**: a Go run-time crash, such as reading past the end of a slice. A **stack trace** is the list of function calls that led to it, newest first.
- **Debugger**: a tool that pauses your program so you can look at variables and run it one line at a time. Go's debugger is [Delve](https://github.com/go-delve/delve) (`dlv`). A **breakpoint** is a line where the debugger pauses.
- **[Overlay](glossary.md#overlay)**: the file `.lyn-cache/overlay.json` that tells Go where the code generated from your `.lyng` files lives. Every Go command you run yourself needs `-overlay=.lyn-cache/overlay.json`.

## Quick start

You need an app made with `lyn new` (see [USERGUIDE.md](../USERGUIDE.md)). The steps use the `ui/pages/hello.lyng` page from the [testing quick start](lyntest.md#quick-start-your-first-test-from-zero-to-green).

**Step 1. Start the dev server.** In the project root:

```bash
lyn serve
```

```text
2026/12/16 12:35:52 Lyn listening on http://127.0.0.1:61004
2026/12/16 12:35:52 Lyn dev server running at http://127.0.0.1:8080 (Studio: http://127.0.0.1:8080/_lyn/studio)
2026/12/16 12:35:52 Lyn Admin UI:  http://127.0.0.1:8080/_lyn/admin
```

Open `http://127.0.0.1:8080/hello/Ada`. The first line is your app itself, on a random port; the dev server on port 8080 sits in front of it and passes requests through. Always use the 8080 address. If port 8080 is taken, pick another one: `lyn serve --port=3000`.

**Step 2. Edit and watch it reload.** In `ui/pages/hello.lyng`, change `"Hello, "` to `"Hi, "` and save. The terminal prints:

```text
2026/12/16 12:35:59 Lyn listening on http://127.0.0.1:61489
2026/12/16 12:35:59 [lyn] hot reloaded in 1102ms
```

The browser tab now shows `Hi, Ada!` without a reload. Change it back.

**Step 3. Open Studio (and jump to Admin).** Go to `http://127.0.0.1:8080/_lyn/studio`. The tabs are Overview, Routes & RPC (with an RPC Playground), Components (the component graph), Auth & Middleware, Database (tables, SQL Runner, migrations, queue), Activity (live hub, schedules, sent mail, workflows, traces), UI & Generator, Profiler and Diagnostics, plus an `Admin ↗` button in the topbar that opens the built-in Application Admin Console at `/_lyn/admin` (see [admin.md](admin.md)). Open **Profiler**: your `GET /hello/Ada` request is there with its status and time.

**Step 4. Cause an error and read it.** In `Greeting`, replace `return "Hello, " + name + "!"` with `return 42` and save. The terminal prints:

```text
2026/12/16 12:36:03 [lyn] rebuild error: go build failed: # app/ui/pages
ui/pages/hello.lyng:10: cannot use 42 (untyped int constant) as string value in return statement
```

The browser shows the same message on a red "Go Build Error" page or overlay. Read it as: file `ui/pages/hello.lyng`, line 10, the problem (`42` is a number, the function returns a `string`). Undo the change and save: the page updates by itself, and the terminal prints `hot reloaded`. Until you fix an error, every page shows it instead of your app.

**Step 5. Stop at a line with a debugger.** Install Delve once with `go install github.com/go-delve/delve/cmd/dlv@latest`. Stop `lyn serve` (Ctrl+C), then start your app under Delve:

```bash
lyn debug
```

```text
(dlv) break ui/pages/hello.lyng:10
(dlv) continue
```

Open `http://127.0.0.1:8080/hello/Ada`. Delve stops at line 10 of `hello.lyng`. Type `print name` to see `"Ada"`, then `continue` to let the request finish, and `exit` to quit. [Use case 3](#3-step-through-a-server-function-with-delve) explains each part. Prefer clicking in the margin? See [Debug in VS Code](#7-debug-in-vs-code).

## How `lyn serve` works

- It checks the project folder for changes to `.lyng`, `.go` and `.css` files every 120 ms. It skips folders whose name starts with `.` (such as `.lyn-cache` and `.git`), `node_modules` and `vendor`.
- When a `.lyng` or `.go` file changes, it compiles the `.lyng` files, runs `go build` with the overlay, starts the new binary on a free port, switches traffic to it, and stops the old one. Anything your app kept in memory (package-level variables, in-memory caches) starts empty again.
- The browser listens on `/_lyn/hmr`. After a code change it fetches the page again and swaps the body in place: [islands](glossary.md#island) keep their state (matched by component and position), and the scroll position stays. When only `.css` files change, it reloads just the stylesheets.
- If the build fails, every request gets an error page until the next good build. Lyn compile errors (bad JSX, unknown component) show a "Compile Error" page with the source lines around the error. Go errors (wrong types, unused variables) show a "Go Build Error" page with Go's message.
- The app runs with `LYN_HOT=1`, which sets `app.Hot` and `app.Debug`. That turns on Studio (when `main.go` calls `dev.NewStudio`), the detailed panic page and readable browser JavaScript with source maps.

## Use cases

### 1. Debug a panic in a component

Use this when a page shows "Runtime Panic" instead of your content. Here is a page with a bug, `ui/pages/cart.lyng`:

```go
package pages

import (
	"fmt"

	"github.com/lynjsx/lyn-go/lyn"
)

// CartTotal adds up the first `count` prices.
func CartTotal(prices []int, count int) int {
	sum := 0
	for i := 0; i < count; i++ {
		sum += prices[i]
	}
	return sum
}

func Cart() lyn.Node {
	prices := []int{450, 390}
	total := CartTotal(prices, 3) // bug: there are only 2 prices
	return <p>Total: {fmt.Sprint(total)}</p>
}
```

Under `lyn serve`, open `/cart`. The page shows the panic message and the stack trace:

```text
Runtime Panic
runtime error: index out of range [2] with length 2
...
app/ui/pages.CartTotal(...)
	/home/me/app/ui/pages/cart.lyng:13
app/ui/pages.Cart__lyn(0x60e28e84e190?)
	/home/me/app/ui/pages/cart.lyng:20 +0x168
main.init.0.func4(0x50?, 0x10389e598?)
	/home/me/app/lyn_app_gen.go:47 +0x1c
...
```

How to read it:

1. The message says what went wrong: index 2 was read from a slice of length 2 (valid indexes are 0 and 1).
2. Skip the lines from `runtime/` and `github.com/lynjsx/lyn-go/`. Find the first line from your own code: `CartTotal` at `cart.lyng:13`, the line `sum += prices[i]`.
3. The next line says who called it: `Cart__lyn` at `cart.lyng:20`. `Cart__lyn` is the generated render function of your `Cart` component; the line number is yours.
4. Fix the cause (here: pass `len(prices)`), save, and the page updates.

The panic also shows up in Studio under **Profiler → Errors (4xx/5xx)** as `GET /cart 500` with the message. The terminal prints it as well (`lyn: panic serving GET /cart: ...` with the stack), as it does every error of a server function or an API endpoint.

### 2. Fix a compile error shown in the browser

Use this when the browser shows "Compile Error" or "Go Build Error" after a save. There are two kinds.

A **Lyn compile error** comes from the `.lyng` compiler, for example a closing tag that does not match. With `return <h1>{Greeting(name)}</h2>` the terminal prints:

```text
[lyn] rebuild error: ui/pages/hello.lyng:16:29: mismatched closing tag </h2>; expected </h1>
```

and the browser page shows the source around line 16 with that line marked.

A **Go build error** comes from the Go compiler, for example a wrong type (see step 4 of the quick start). Thanks to `//line` directives it also names your `.lyng` file and line.

You can get both kinds without the dev server:

```bash
lyn check                                          # Lyn compile errors only
lyn compile . && go vet -overlay=.lyn-cache/overlay.json ./...   # adds Go type errors
```

`lyn check` and the editor diagnostics from `lyn lsp` report Lyn compile errors only. A folder that doesn't exist is an error in `lyn check`, `compile`, `build` and `serve`. Go type errors appear in `go build`, `go vet`, `lyn test` and `lyn serve`.

### 3. Step through a server function with Delve

Use this when a server function returns a wrong value and print statements are not enough. You pause at a line, look at the variables, and run one line at a time.

`lyn debug` does it in one step: it compiles the project and starts Delve with the overlay. `LYN_ADDR` picks the port (the default is 127.0.0.1:8080), and options after `--` go to Delve.

```bash
LYN_ADDR=127.0.0.1:8090 lyn debug
```

To keep the debug binary, or to choose the build flags, do the same by hand:

```bash
# 1. Generate the Go code and the overlay.
lyn compile .

# 2. Build without optimizations (-N) and without inlining (-l), so every variable and line is visible.
go build -gcflags='all=-N -l' -overlay=.lyn-cache/overlay.json -o /tmp/app-debug .

# 3. Start the binary under Delve. LYN_ADDR picks the port (the default is 127.0.0.1:8080).
LYN_ADDR=127.0.0.1:8090 dlv exec /tmp/app-debug
```

In Delve, set a breakpoint by `.lyng` file and line, relative to the project root. A condition makes it stop only when it matters:

```text
(dlv) break ui/pages/cart.lyng:13
Breakpoint 1 set at 0x10254e0bc for app/ui/pages.CartTotal() ./ui/pages/cart.lyng:13
(dlv) condition 1 i == 2
(dlv) continue
```

In a second terminal, send a request: `curl http://127.0.0.1:8090/cart`. Delve stops:

```text
> [Breakpoint 1] app/ui/pages.CartTotal() ./ui/pages/cart.lyng:13 (hits goroutine(35):1 total:1)
=>  13:			sum += prices[i]
(dlv) locals
sum = 840
i = 2
(dlv) args
prices = []int len: 2, cap: 2, [...]
count = 3
(dlv) stack 2
0  0x000000010254e0bc in app/ui/pages.CartTotal
   at ./ui/pages/cart.lyng:13
1  0x000000010254e198 in app/ui/pages.Cart__lyn
   at ./ui/pages/cart.lyng:20
2  0x000000010269ff80 in main.init.0.func4
   at ./lyn_app_gen.go:47
```

`i` is 2 but `prices` has only 2 items, so the next line panics. Commands you will use most:

| Command | What it does |
|---|---|
| `break <file.lyng>:<line>` (`b`) | Set a breakpoint. |
| `condition <id> <expr>` | Stop at breakpoint `<id>` only when `<expr>` is true. |
| `continue` (`c`) | Run until the next breakpoint. |
| `next` (`n`) | Run the current line and stop at the next one. |
| `step` (`s`) | Go into the function called on this line. |
| `stepout` | Finish the current function and stop in its caller. |
| `print <expr>` (`p`) | Show a value, for example `print prices[0]`. |
| `locals`, `args` | Show all local variables, or the function's arguments. |
| `stack` (`bt`) | Show the call stack. |
| `exit` | Quit (this also stops your app). |

Add `LYN_HOT=1` before `lyn debug` or `dlv exec` if you also want Studio and the detailed panic page in the debug binary.

### 4. Debug a failing test with Delve

Use this when a test fails and you want to pause inside the code it calls. `dlv test` builds the test for you (already without optimizations); pass the overlay through `--build-flags`:

```bash
lyn compile .
dlv test ./ui/pages --build-flags='-overlay=.lyn-cache/overlay.json' -- -test.run 'TestGreeting/with_a_name'
```

```text
(dlv) break ui/pages/hello.lyng:10
Breakpoint 1 set at 0x104b3d2c4 for app/ui/pages.Greeting() ./ui/pages/hello.lyng:10
(dlv) continue
> [Breakpoint 1] app/ui/pages.Greeting() ./ui/pages/hello.lyng:10 (hits goroutine(36):1 total:1)
=>  10:		return "Hello, " + name + "!"
(dlv) print name
"Ada"
```

Everything after `--` goes to the test binary: `-test.run` picks the test, like `-run` for `lyn test`. For feature tests in `package main`, use `dlv test .` and set breakpoints in any `.lyng` file the request reaches, for example `break ui/pages/hello.lyng:15` inside the `Hello` page.

If you prefer a binary: `go test -c -gcflags='all=-N -l' -overlay=.lyn-cache/overlay.json -o /tmp/ui.test ./ui/pages` and then `dlv exec /tmp/ui.test -- -test.run TestName`.

### 5. Use Studio to see slow SQL

Use this when a page feels slow and you suspect the database. The Studio profiler shows the SQL queries of each request with their times. It knows which request a query belongs to by its context, so pass the request's: `lyn.PageContext()` in a page or component, `ctx` in a server function or endpoint. A query run with `context.Background()` isn't shown. `main.go`:

```go
package main

import (
	"context"
	"log"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/db"
	"github.com/lynjsx/lyn-go/src/dev"
	_ "modernc.org/sqlite" // a pure-Go SQLite driver: go get modernc.org/sqlite
)

func main() {
	// 1. Connect the database first, so that Studio's Database tab finds it...
	conn, err := db.Connect("sqlite", "file:app.db")
	if err != nil {
		log.Fatal(err)
	}
	_, _ = conn.Exec(context.Background(), "CREATE TABLE IF NOT EXISTS teas (id INTEGER PRIMARY KEY, name TEXT)")

	app := lyn.FromConfig("lyn.json")
	if app.Hot {
		// 2. ...then create Studio.
		dev.NewStudio(".", app)
	}
	app.MustRun()
}
```

`ui/pages/teas.lyng`:

```go
package pages

import (
	"fmt"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/db"
)

func Teas() lyn.Node {
	rows, _ := db.Default().QueryRows(lyn.PageContext(), "SELECT id, name FROM teas WHERE name LIKE ?", "%tea%")
	return <p>{fmt.Sprint(len(rows))} teas</p>
}
```

Run `lyn serve`, open `/teas`, then **Studio → Profiler** and click the request. Each query it ran shows its SQL, its time in milliseconds, and its arguments with the values hidden (`<string>`), so passwords and tokens never show up. Look for queries with a high time or queries that repeat once per row, then add an index or load less data. The profiler keeps the last 80 requests, each with its first 200 queries.

### 6. Check what the dev server sees from the terminal

Use this when you want the profiler data in a script, or when a browser is not handy. Studio's JSON API needs the `X-Lyn-Studio: 1` header:

```bash
curl -H 'X-Lyn-Studio: 1' http://127.0.0.1:8080/_lyn/studio/api/profiler
```

```text
{"entries":[{"id":"req-1","method":"GET","uri":"/hello/Ada","path":"/hello/Ada","status":200,"durationMs":0.965,"kind":"page",...}]}
```

`/_lyn/studio/api/overview` gives counts of pages, endpoints, RPCs and components; `/_lyn/studio/api/diagnostics` gives the current `lyn check` errors (`{"files":9,"checked":[...],"problems":[]}` when there are none). The full list is in the [reference](#lyn-studio-endpoints-_lynstudio).

### 7. Debug in VS Code

Use this if you prefer clicking in the margin to typing Delve commands. You need the Go extension and Delve (`go install github.com/go-delve/delve/cmd/dlv@latest`) for server code, and Chrome for browser code.

`lyn new` writes the configuration to `.vscode/`. Click left of a line number in a `.lyng` file to set a breakpoint, open **Run and Debug**, choose an option and press F5:

| Option | Stops in | Port | Starts |
|---|---|---|---|
| **Lyn: full stack (server + browser)** | both | 8090 | your app under Delve, then Chrome |
| **Lyn: server only** | Go code: the page's first render, server functions | 8090 | your app under Delve; open the page yourself |
| **Lyn: browser only** | event handlers and what they update | 8080 | `lyn serve` (or the one that already runs), then Chrome |

Which side a line runs on:

```go
func Index() lyn.Node {
	count := lyn.State(0)
	level := lyn.State("low")
	add := func() {
		count = count + 1 // browser only, on a click
	}
	if count > 2 { // server for the first render, browser after each click
		level = "high"
	}
	return <button onClick={add}>{count} ({level})</button>
}
```

VS Code keeps one set of breakpoints per file. With full stack, a breakpoint on the `if` can therefore stop twice: once on the server and later in the browser. Choose **server only** or **browser only** to see one side. The **Variables** panel tells you where you are: the server has `__lyn`, the browser has `__s` (the state) and `__p` (the props).

`lyn serve` keeps running after you stop **browser only**, so the next start is quick. Close its terminal to stop it.

For a project that has no `.vscode/` yet, add these three files.

`.vscode/settings.json` (VS Code otherwise refuses breakpoints in `.lyng` files):

```json
{
  "debug.allowBreakpointsEverywhere": true
}
```

`.vscode/tasks.json`:

```json
{
  "version": "2.0.0",
  "tasks": [
    {
      "label": "lyn compile",
      "type": "shell",
      "command": "lyn compile .",
      "options": {
        "cwd": "${workspaceFolder}",
        "env": {
          "PATH": "${env:HOME}/go/bin:${env:PATH}"
        }
      },
      "problemMatcher": [],
      "presentation": {
        "reveal": "silent",
        "clear": true
      }
    },
    {
      "label": "lyn serve",
      "type": "shell",
      "command": "lyn serve --reuse",
      "options": {
        "cwd": "${workspaceFolder}",
        "env": {
          "PATH": "${env:HOME}/go/bin:${env:PATH}"
        }
      },
      "isBackground": true,
      "problemMatcher": {
        "owner": "lyn",
        "pattern": {
          "regexp": "^(__lyn_none__)(\\d+)(.*)$",
          "file": 1,
          "line": 2,
          "message": 3
        },
        "background": {
          "activeOnStart": true,
          "beginsPattern": "^__lyn_none__$",
          "endsPattern": "Lyn dev server (already )?running at"
        }
      }
    }
  ]
}
```

`.vscode/launch.json` (the last entry is hidden; full stack starts it):

```json
{
  "version": "0.2.0",
  "configurations": [
    {
      "name": "Lyn: full stack (server + browser)",
      "type": "go",
      "request": "launch",
      "mode": "debug",
      "program": "${workspaceFolder}",
      "cwd": "${workspaceFolder}",
      "buildFlags": "-overlay=${workspaceFolder}/.lyn-cache/overlay.json",
      "env": {
        "LYN_ADDR": "127.0.0.1:8090",
        "LYN_HOT": "1"
      },
      "preLaunchTask": "lyn compile",
      "serverReadyAction": {
        "pattern": "Lyn listening on (https?://\\S+)",
        "action": "startDebugging",
        "name": "Lyn: browser for full stack"
      }
    },
    {
      "name": "Lyn: server only",
      "type": "go",
      "request": "launch",
      "mode": "debug",
      "program": "${workspaceFolder}",
      "cwd": "${workspaceFolder}",
      "buildFlags": "-overlay=${workspaceFolder}/.lyn-cache/overlay.json",
      "env": {
        "LYN_ADDR": "127.0.0.1:8090",
        "LYN_HOT": "1"
      },
      "preLaunchTask": "lyn compile"
    },
    {
      "name": "Lyn: browser only",
      "type": "chrome",
      "request": "launch",
      "url": "http://127.0.0.1:8080",
      "webRoot": "${workspaceFolder}",
      "sourceMapPathOverrides": {
        "file://*": "${workspaceFolder}/*"
      },
      "preLaunchTask": "lyn serve",
      "skipFiles": [
        "**/_lyn/**"
      ]
    },
    {
      "name": "Lyn: browser for full stack",
      "type": "chrome",
      "request": "launch",
      "url": "http://127.0.0.1:8090",
      "webRoot": "${workspaceFolder}",
      "sourceMapPathOverrides": {
        "file://*": "${workspaceFolder}/*"
      },
      "presentation": {
        "hidden": true
      },
      "skipFiles": [
        "**/_lyn/**"
      ]
    }
  ]
}
```

To debug tests too, add this to `configurations`:

```json
{
  "name": "Debug ui/pages tests",
  "type": "go",
  "request": "launch",
  "mode": "test",
  "program": "${workspaceFolder}/ui/pages",
  "buildFlags": "-overlay=${workspaceFolder}/.lyn-cache/overlay.json",
  "preLaunchTask": "lyn compile"
}
```

### 8. See which component uses which (the component graph)

Use this to find your way around a project: which pages use a component, which props they pass, and who changes a shared value. Open **Studio → Components**.

- Every component is a box: pages (with their route), layouts and components, in columns from the pages to what they render. The `NotFound` page is a page without a route.
- **Renders**: an arrow from a component to each component it uses, labelled with the props it passes (`title, count, children`). Tags inside `{...}` count too, for example `<Card />` in a `lyn.Map` callback. A layout's dashed arrow points to the pages it wraps.
- **Contexts**: each `lyn.Context("cart", map[string]int{})` key is a round box. An orange arrow goes from each component that writes it (a handler assigns to the variable: `cart[sku]++`, `cart = ...`, `delete(cart, sku)`), and from the Go code that gives it its value on the server with `lyn.DefineContext("cart", ...)` (main.go, for example); a dotted one goes to each component that only reads it.
- Click a box for its details: the props with their Go types (`//lyn:optional` props, handlers and `children` are not required), what it renders and with which props, who renders it (and a required prop they leave out), the layouts around it, and its contexts. Clicking a context lists who writes and who reads it.
- The list on the left filters by name, route or file; scroll to zoom and drag to move. Components that nothing renders, and `.lyng` files that couldn't be parsed, are listed when nothing is selected.

The graph comes from the compiler itself (the same parse, symbol table and tag resolution as `lyn check`), so `<Card />` points to the component the compiler would call, in this package or the one other package that has it. The same data as JSON:

```bash
curl -H 'X-Lyn-Studio: 1' http://127.0.0.1:8080/_lyn/studio/api/graph
```

```text
{"components":[{"id":"site/ui/pages/products.Product","name":"Product","file":"ui/pages/products/product.lyng","line":11,
  "kind":"page","route":"/products/{sku}","layouts":["site/ui/pages.Layout"],
  "props":[{"name":"sku","type":"string","required":true,"default":null}],"renders":[],
  "contexts":[{"id":"client:cart","key":"cart","kind":"client","access":"write","variable":"cart"}]},...],
 "contexts":[{"id":"client:cart","key":"cart","kind":"client","default":"map[string]int{}",
  "readers":["site/ui/pages.Layout","site/ui/pages/products.Product"],"writers":["site/ui/pages/products.Product"]}],
 "problems":[]}
```

A component's `id` is its package's import path and its name. `renders` has `{component, tag, props, line}` per tag (`component` is `null` when the tag names no component of the project). Go parameters have no default values, so `default` is always `null`. Every Lyn port answers this shape and draws it with the same view.

## Common mistakes

**The port is taken.**
- Symptom: `Error: 127.0.0.1:8080 is already in use by another server: stop it, or choose another port with --port`.
- Cause: another program (often another `lyn serve`, or an app left over from a debug session) uses port 8080. On macOS and Linux, `lsof -nP -iTCP:8080 -sTCP:LISTEN` shows which one.
- Fix: stop the other program, or run `lyn serve --port=3000`. If it may be this project's own dev server, `lyn serve --reuse` accepts that.

**The browser doesn't show `.lyng` files, or a breakpoint in a handler never stops.**
- Cause: the page comes from an app that isn't in dev mode, so it has no source maps: a binary from `lyn build`, or one started without `LYN_HOT=1`. Or you opened it at another address than `localhost`, such as this computer's IP address ([why](#tunnels-and-proxies)).
- Fix: check what runs on the port (see above), and use `lyn serve` or set `LYN_HOT=1`.

**VS Code and the browser's DevTools both stop.**
- Cause: both are attached to the same page. Each has its own breakpoints, and each shows every pause.
- Fix: use one of them. With VS Code, close DevTools. For DevTools only, run `lyn serve` and open the page in your normal browser.

**The editor shows an error that `lyn check` doesn't.**
- Cause: the Lyn extension runs another copy of `lyn`, such as a `lyn-go` folder next to your project.
- Fix: set `"lyn.go.binPath"` in VS Code to the full path of your `lyn`, then run **Developer: Reload Window**.

**Studio answers 404.**
- Symptom: `/_lyn/studio` is a 404 page.
- Cause: Studio only switches on when `app.Hot` or `app.Debug` is set (as under `lyn serve`) or `LYN_STUDIO=1`, and only if `main.go` calls `dev.NewStudio`. A binary from `lyn build` has neither.
- Fix: use `lyn serve`. To get Studio in a binary you built yourself, start it with `LYN_HOT=1`.

**Studio's API answers 403.**
- Symptom: `{"error":"Missing X-Lyn-Studio header"}`.
- Fix: add `-H 'X-Lyn-Studio: 1'` to your `curl` command. Studio's own page sends it for you.

**Studio does not open from another machine.**
- Symptom: you open `http://192.168.1.20:8080/_lyn/studio` from a phone or a colleague's laptop and it is refused; error pages say only "Something went wrong" and that the details are in the terminal.
- Cause: Studio, the panic page and compile-error details are for loopback clients (your own machine) only. This is on purpose: they show source code, headers and SQL. The same goes for the text of a server function's or endpoint's error. Everybody gets the message of a `*lyn.RpcError`: you wrote it for them. Passwords in an error's text (`postgres://user:password@host`, `password=...`, the secrets of `.env`) are replaced by dots for you too.
- Fix: use Studio on the machine that runs `lyn serve`, or bring the port to yours with `ssh -L 8080:127.0.0.1:8080 <machine>`. When the answer names a header (`X-Forwarded-For: ...`), the request came through a proxy or tunnel: open Studio at `localhost`, on the port `lyn serve` shows. See the [access rules](#studio-access-rules).

**A request in the profiler has no SQL queries.**
- Symptom: the page reads the database, but its request shows `No SQL queries executed.`
- Cause: the queries ran with another context than the request's (for example `context.Background()`), so the profiler can't tell whose they are.
- Fix: pass `lyn.PageContext()` in a page or component and `ctx` in a server function, as in [use case 5](#5-use-studio-to-see-slow-sql).

**Delve says the location is not found.**
- Symptom: `Command failed: location "ui/pages/hello.lyng:10" not found`.
- Cause: the binary was built without `-overlay=.lyn-cache/overlay.json`, so it contains no code from `.lyng` files; or the path does not match.
- Fix: run `lyn compile .`, rebuild with the overlay, and write the path relative to the project root, as Delve prints it (`./ui/pages/hello.lyng`).

**The debugger stops at the wrong line, or shows old code.**
- Cause: the overlay is stale: you edited a `.lyng` file after the last `lyn compile .`.
- Fix: run `lyn compile .` and rebuild. If it still looks wrong, run `lyn clear` and then `lyn compile .`.

**Delve cannot show some variables, or steps jump around.**
- Cause: the binary was built with optimizations.
- Fix: build with `-gcflags='all=-N -l'` (`dlv test` and `dlv debug` do this for you).

**Data you created disappears after each save.**
- Cause: every code change starts a new process, so package-level variables start over.
- Fix: this is expected. Keep data you care about in a database or a file, not in memory.

**Changing `go.mod` or `.env` has no effect.**
- Cause: the watcher only reacts to `.lyng`, `.go` and `.css` files, and `.env` is read once at start-up.
- Fix: stop `lyn serve` with Ctrl+C and start it again.

**`lyn serve page.lyng` shows a build error.**
- Symptom: serving a single `.lyng` file fails with `package ui/pages is not in std` or `go.mod file not found`.
- Cause: known issue: single-file mode stages the file into `.lyn-cache/single` without a working module setup.
- Fix: create a project with `lyn new` and put the file in `ui/pages/`.

## FAQ

**Does hot reload keep my page state?**
In the browser, yes: islands keep their state values when the page is swapped. On the server, no: the app process restarts, so in-memory data starts over.

**Why is my component called `Cart__lyn` in stack traces, and what is `lyn_app_gen.go`?**
Lyn generates a render function named `<Component>__lyn` for each component, and a `lyn_app_gen.go` file that wires pages to routes. The line numbers next to `Cart__lyn` point into your `.lyng` file. Lines in `lyn_app_gen.go` are generated glue; skip them when you read a trace.

**Can I leave `dev.NewStudio(".", app)` in production code?**
Yes. Outside development it returns a disabled Studio that answers 404 and installs no hooks. The `main.go` from `lyn new` only calls it when `app.Hot` is set anyway.

**Is `lyn serve` fit for production?**
No. It rebuilds on file changes and runs extra development tools. Use `lyn build` and run the binary it produces.

**Which Lyn version am I running?**
Run `lyn version` (or `lyn --version`, `lyn -v`). It prints the Lyn-Go release, where the binary was built from, and your Go version and platform, for example `lyn-go v0.11.0 (...) go1.27.4 darwin/arm64`. Include this line when you report a bug.

**How do I turn hot reload off?**
`lyn serve --no-hot` serves the app without watching files.

**How do I debug code that runs in the browser?**
Under `lyn serve` (where `app.Debug` is set), pages ship readable component JavaScript with an inline source map to your `.lyng` lines. Open your browser's DevTools, find the `.lyng` file under **Sources** and click a line of an event handler to stop there, or put a `debugger` statement in it. This works at `localhost` or a name in `LYN_STUDIO_HOSTS`; visitors at [other computers](#tunnels-and-proxies) get code without source maps. In VS Code, use **Lyn: browser only** ([use case 7](#7-debug-in-vs-code)).

**What happens when a page panics in production?**
The visitor gets a plain 500 (`{"error":"Internal server error"}` or a short HTML message), without details. The server writes the panic and its stack to the log (`lyn: panic serving GET /path: ...`, through Go's `log` package, so on stderr unless you call `log.SetOutput`). Under `lyn serve` the panic page and Studio show the details instead.

## Reference

### `lyn serve` flags

| Flag | Meaning |
|---|---|
| `[target]` | Project folder to serve (default `.`). |
| `--host=<host>` | Address to listen on (default `127.0.0.1`). A non-loopback host logs a warning; Studio and error details still only answer local clients. |
| `--port=<n>` | Port to listen on (default `8080`). |
| `--no-hot` | Do not watch files or reload. |
| `--reuse` | If this project's dev server already runs on that address, say so and exit with success instead of failing. Editors use it to start the server only when needed. |
| `--split` | Start a gateway plus worker processes for `//lyn:service` functions (see below). |
| `--replicas=<n>` | Workers per service with `--split` (default 1). |
| `--service=<name>` | Run as a single isolated service node (`LYN_SERVICE=<name>`). |
| `--root=<Component>` | Root component when the target is a single `.lyng` file (see the known issue above). |

### API

```go
type ServeOptions struct {
    Target   string // Directory or single .lyng file
    Host     string
    Port     int
    RootComp string // Root component when serving a single .lyng file
    Hot      bool
    Split    bool   // Auto-spawn isolated microservice workers for //lyn:service RPCs
    Replicas int    // Number of replicas per split service (default 1)
    Service  string // Run as a single isolated microservice node (LYN_SERVICE=<name>)
    Reuse    bool   // Return without an error when this project's dev server already has the port
}

func Serve(ctx context.Context, opts ServeOptions) error
func NewStudio(rootDir string, app *lyn.App) *Studio       // disabled no-op outside Hot/Debug (or LYN_STUDIO=0); auto-mounts /_lyn/admin in local dev
func NewAdmin(rootDir string, app *lyn.App, opts ...AdminOptions) (*Admin, error) // mounts /_lyn/admin (dev + production; fail-closed in production)
func MustNewAdmin(rootDir string, app *lyn.App, opts ...AdminOptions) *Admin
func StudioEnabled(app *lyn.App) bool
func (s *Studio) Enabled() bool
func (s *Studio) Close()                                     // detach the SQL profiler hook
func IsLocalDevRequest(r *http.Request) bool
func IsLoopbackListenHost(host string) bool
func RedactURL(raw string) string
func NewProfiler() *Profiler
func NewHMRHub(codeHash, cssHash string) *HMRHub
func PanicHook(rootDir string) func(w http.ResponseWriter, r *http.Request, recovered any)
func RedactHeaders(h http.Header) map[string]string
func FingerprintFiles(dir string, exts []string) (string, map[string]time.Time)
func RenderErrorPage(w http.ResponseWriter, r *http.Request, title, message, sourceFile string, errLine int, extraTrace string, rootDir string)
func RenderCompileErrors(w http.ResponseWriter, r *http.Request, errs []*compiler.CompileError, rootDir string)
```

`Studio` has these public fields: `RootDir`, `App`, `Auth` (default `auth.Default`), `DB`, `Migrator`, `Profiler`, `Guard` and `AllowedHosts`. `Profiler` has `RecordRequest`, `RecordQuery`, `Snapshot` and `Clear`. `HMRHub` has `Broadcast`, `Current` and `ServeHTTP`.

Environment variables: `LYN_STUDIO` (`1`/`true`/`on`/`yes` forces Studio on, `0`/`false`/`off`/`no` forces it off), `LYN_STUDIO_HOSTS` (extra allowed `Host` names, comma-separated), `LYN_HOT=1` (sets `app.Hot` and `app.Debug`; `lyn serve` sets it for you), `LYN_ADDR` (listen address of `app.MustRun()`, default `127.0.0.1:8080`) and `LYN_DEV_PROXY_SECRET` (set by `lyn serve`, see below).

### Wiring Lyn Studio and panic pages

`dev.NewStudio(".", app)` automatically wires `app.Studio`, `app.OnRequest` (HTTP/SQL profiler) and `app.OnPanic` (`dev.PanicHook`), so you do **not** need to register `/_lyn/studio` yourself on an outer `ServeMux`. It attaches the SQL profiler to `db.Default()` if that connection exists when it runs.

Studio is only enabled when `app.Hot` or `app.Debug` is set (as under `lyn serve`), or when `LYN_STUDIO=1`; `LYN_STUDIO=0` forces it off. Otherwise `NewStudio` returns a disabled Studio (answers `404`, installs no hooks), so leaving the call in production code is safe:

```go
app := lyn.FromConfig("lyn.json")
studio := dev.NewStudio(".", app)
studio.Migrator = migrator // optional: enables Studio Migrations run/rollback UI
```

If you only want the rich `.lyng`-mapped panic error page without mounting Lyn Studio:

```go
app.OnPanic = dev.PanicHook(rootDir)
```

### Application Admin Console (`/_lyn/admin`)

When `dev.NewStudio(".", app)` runs in local development (`app.Hot` or `app.Debug` outside `APP_ENV=production`) and `app.Admin` is not already configured, Studio automatically mounts the built-in **Application Admin Console** at `/_lyn/admin` (with `AllowLoopbackDev: true`) and displays an `Admin ↗` button in the Studio topbar linking directly to it.

Unlike Studio (which is strictly development-only and loopback-only), `/_lyn/admin` is built for **both development and production** — providing 9 typed endpoint/RPC renderers, CSV import & export, built-in rate-limited Login + Localhost Dev Quick Admin Picker, SVG-only icons, a fixed 9-guide Docs dock, and a Granular RBAC **Access Control** tab (`/_lyn/admin#rbac/roles`). For production deployments or custom options, mount it explicitly with `dev.NewAdmin` or `dev.MustNewAdmin` (fail-closed in production unless `Ability`, `Authenticate`, `Guard`, or `LYN_ADMIN_PASSWORD*` is set). See [admin.md](admin.md) for the complete reference.

`app.OnPanic` (for example `dev.PanicHook`) only runs when `app.Debug` or `app.Hot` is set; `lyn.App` enforces that. Even then, the detailed page (panic message, stack trace, redacted headers, SQL log) is rendered only for local developer requests (`dev.IsLocalDevRequest`); other clients get a generic `500` and the details go to the server log. Sensitive headers (anything containing `auth`, `cookie`, `token`, `secret`, `key`, `password`, `session`, `csrf`, `xsrf`, `signature`, `credential`, ...) and sensitive query parameters (`token`, `key`, `secret`, `password`, `signature`, `code`, `state`, `otp`, `nonce`, ...) are masked.

### Lyn Studio endpoints (`/_lyn/studio`)

#### Studio access rules

Every Studio request must pass, in order:

1. **Host allow-list** (DNS-rebinding defence): `localhost`, `*.localhost`, `127.0.0.0/8`, `[::1]` (any port), plus `studio.AllowedHosts` / `LYN_STUDIO_HOSTS` (comma-separated).
2. **Origin**: if present it must equal the request's own host (`null` is refused). Of a header sent more than once, here and below, every value has to pass.
3. **Loopback client**: `RemoteAddr` must be loopback. Behind `lyn serve` the dev proxy strips client-supplied `X-Lyn-Dev-Client` / `X-Lyn-Dev-Secret`, sets the real client IP and authenticates it with a per-process secret passed to the app as `LYN_DEV_PROXY_SECRET`. A header in which a proxy or tunnel names a visitor elsewhere also denies access: see [Tunnels and proxies](#tunnels-and-proxies). `studio.Guard` can replace this check only (explicit opt-out); rules 1, 2 and 4 still apply.
4. **API calls** (`/_lyn/studio/api/*`, GETs included) need `X-Lyn-Studio: 1`, and `Sec-Fetch-Site`, when sent, must be `same-origin` or `none`. Actions that change something answer only `POST` (`405` with `Allow: POST` otherwise). A body that isn't a JSON object is `400`, a field of the wrong type `422` with its name. The one page Studio shows in its own iframe (`ui/remote/demo`) instead needs `Sec-Fetch-Site: same-origin` (also refused when the header is missing).

##### Tunnels and proxies

ngrok, cloudflared and reverse proxies on your computer connect to the dev server from `127.0.0.1` for visitors anywhere. Most say who they connect for in a header. Studio, hot reload (`/_lyn/hmr`), source maps, error details, the [Admin Console without a sign-in](admin.md#security-built-in-login--production-mode) and its quick sign-in are for you only. They answer when you connect from this computer and:

- every address in `X-Forwarded-For`, `Forwarded` (`for=`) and headers whose names end in `Forwarded-For`, `Real-IP`, `Client-IP` or `Connecting-IP` (`CF-Connecting-IP`, `Fastly-Client-IP`, `X-Azure-Real-IP`, ...) is this computer's. Anything that isn't exactly one address, such as `unknown`, counts as elsewhere, and so does a `Forwarded` header that can't be read to its end;
- `X-Forwarded-Host`, if sent, is a local name or the same as `Host`.

Everybody else gets your pages as usual, with the browser code of a production build: it has no source maps, which hold your whole `.lyng` files. Development pages are sent with `Cache-Control: no-store`, so that no cache mixes the two.

This also holds at a name in `LYN_STUDIO_HOSTS`. `lyn serve` passes these headers on to your app. They can only take access away: somebody who connects from elsewhere gets none by sending `X-Forwarded-For: 127.0.0.1`. `auth.SetTrustedProxies` changes nothing here: it says whose `X-Forwarded-For` counts for rate limits, not who the developer is.

**What passes on no address opens these tools to everyone it lets in**, because nothing tells its visitors from you. Never put one of these in front of a development server that others can reach:

- Raw TCP forwards on your computer: `ssh -R`, `ngrok tcp`, `socat` and the like, also when a port forwarded in a router leads to one.
- A proxy that isn't set to pass the address on, such as nginx with only `proxy_pass`.

A proxy on your own computer needs these lines, with the name you browse to in `LYN_STUDIO_HOSTS` and `LYN_ADMIN_HOSTS` (Apache passes the address on by itself; add `ProxyPreserveHost On`):

```nginx
proxy_set_header Host $host;
proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
```

To use Studio on a remote machine, bring its port to your own computer (`ssh -L 8080:127.0.0.1:8080 ...`) and open `http://localhost:8080/_lyn/studio`.

Middleware that writes a header's address into `r.RemoteAddr` hides who connected. Don't use it in development when the app listens on more than `127.0.0.1` without `lyn serve` in front.

Studio responses never carry `Access-Control-*` headers, even if app-wide CORS middleware set them. `lyn serve --host <non-loopback>` logs a warning; remote clients still cannot reach Studio or see compile-error details (they get a generic `503`).

Impersonation is per browser session (`auth.Manager.ImpersonateSession`), never process-wide.

The **SQL runner** runs one read-only statement (`SELECT` / `WITH` / `VALUES` / allow-listed read-only `PRAGMA`s; no `INTO`, DML/DDL or side-effect functions) in a read-only transaction that is always rolled back (`PRAGMA query_only` on SQLite), and shows at most 200 rows (`count` says how many there were). Comments and quotes are read the way the connected database reads them; spellings that databases read differently are refused: nested comments, backslashes in quotes, `$$` strings (PostgreSQL), and `#` or `--x` comments (MySQL). Anything else is not run: the answer is `403` "Not run, because ...". A statement that reads is stopped after 10 seconds, one with **Allow write queries** after a minute. Tick **Allow write queries** to run it anyway, as it is (`{"type":"statement","affected":n}`): it changes your database, so connect with a database account that can only read if the data matters. Studio shows the result as a table, one column per field (`NULL` marked, JSON values shown inline, long text cut with the full text on hover); switch to **JSON** to see the raw response.

The **Environment (.env)** view shows the variables loaded from `.env` files. The value of a sensitive key (the key rule of `config.MaskedEnv`, see [config.md](config.md#masking)) arrives with its middle hidden (`sk_l••••••••3f9a`; values under 8 characters are hidden whole), and a URL or DSN password in another value is hidden too. **Unmask** shows the full value and **Copy** copies any value; both fetch a hidden value then from `POST env/reveal`, which only Studio's own page can call and which only gives values loaded from `.env` files, not the process environment.

Studio's page and its JSON API are the same in every Lyn port: the page is lyn-php's `src/Dev/ui/studio.html` (and `studio-graph.js`), copied unchanged into `src/dev/ui/`, and the actions answer with the same JSON. The contract is lyn-php's [docs/studio-api.md](https://github.com/lynjsx/lyn-php/blob/main/docs/studio-api.md). The actions under `/_lyn/studio/api/`:

- `GET overview`: counts of pages, endpoints, server functions and components, the `.env` values as `config.PartlyMaskedEnv` gives them (`[{"key","value","masked"}]`, never a secret's full value), plus `framework` (`"id": "lyn-go"`, version, file extension), `features` (the Studio sections lyn-go has: all of them) and `text` (the hints Studio shows, in Go).
- `POST env/reveal` (`{"key": "..."}`): `{"key","value"}` with the full value of a variable loaded from a `.env` file; `404` for any other key, including one that is only in the process environment.
- `GET routes`: pages, JSON endpoints and server functions (powers the RPC Playground). `GET services`: the `service.Register` peers.
- `GET graph`: the component graph (components with props, what they render, layouts and the contexts they read or write; see [use case 8](#8-see-which-component-uses-which-the-component-graph)).
- `GET middlewares`: global middlewares (`app.Use`), the built-in ones, and pages, endpoints and server functions with their directives (the Middleware Audit).
- `GET impersonation`, `POST impersonation/start`, `POST impersonation/stop`: dev user impersonation for your own browser session. Stopping when nobody is impersonated signs that browser out.
- `GET db/connections`: the names and drivers of the app's connections (`db.Connect(driver, dsn, name)`), never their addresses. The actions of the next two lines take one of these names as `connection`; without it they use the default one.
- `GET db/tables`, `GET db/rows` (`table`, `page`, `perPage` up to 100), `POST db/query` (`{"sql", "allowWrite"}`): the database browser and SQL runner (see above).
- `GET migrations`, `POST migrations/run`, `POST migrations/rollback`: the Migrations panel (`studio.Migrator`, else lyn.json's `migrations` folder). Looking at it makes no table. On another connection than the default only migrations made of SQL can run (`"runnable"` in the answer): a migration written in Go may use `db.Default()` itself, so it is refused there.
- `GET queue`, `POST queue/work` (`{"maxJobs"}`), `POST queue/retry` and `POST queue/forget` (`{"id"}` or `{"all": true}`): jobs, failed jobs and live progress. A failed job has a number (`id`) made from its real id (`jobId`); both actions take either, and answer `404` when no failed job has it. Times are seconds since the epoch.
- `GET cache`, `POST cache/forget` (`{"key"}`), `POST cache/flush`: what the default cache store holds (memory and database stores list their entries).
- `GET profiler`, `POST profiler/clear`: the last 80 requests, each with its route, parameters (secrets hidden), response and SQL queries. The values of a query are hidden (`<string>`); with `conn.LogBindings = true` they show, except the ones for columns such as `password` or `api_token`.
- `GET ui/catalog`, `POST ui/add`, `POST ui/install`, `POST ui/export`: the UI kit; components go to lyn.json's `components` folder. `POST ui/crud` writes the page of `lyn make:crud`, never over a file that exists.
- `GET ui/remote`, `GET ui/remote/preview`, `GET ui/remote/demo`, `POST ui/remote/install`: the components repository on GitHub (`lynjsx/go-components` unless a `repo` is given), pinned to a commit in `lyn-ui.lock.json`. The demo builds the component and its demo as a small app with the project's `go.mod` and runs it once, so it runs that repository's code on your machine; Studio asks first for a repository other than the default one.
  - **What the code may use**: Go packages that only compute (`strings`, `fmt`, `time`, `encoding/json` and the like) and the part of `lyn` that components use. A demo that imports anything else (`os`, `net`, `net/http`, `os/exec`, `syscall`, `unsafe`, `reflect`, a module) or has a `//go:` line is built but never run, and the answer names it. So it can't read or write files, open connections, start programs or load native code.
  - **How it runs**: other processes translate, build and run it, one demo at a time, in a temporary folder that is its working and home folder and is removed afterwards. It gets none of your app's environment variables or `.env` values, 10 seconds, 512 MB of memory and 4 MB for its page, which it hands over through a pipe. Whatever it started ends with it.
  - **What the system adds**: on macOS its own sandbox (`sandbox-exec`: no network, no programs, no writing, no reading outside its folder and the system's own); on Linux (amd64 and arm64) a filter in the kernel (seccomp) that refuses to open any file, connection or program from before the demo's first line on. **Anywhere else, Windows included, a demo isn't run**, and the frame says so; its code, and installing it, work everywhere. It is a layer, not a container. Only open demos of repositories you trust.
  - **In the browser** the page is an origin of its own (`Content-Security-Policy: sandbox allow-scripts`), so it can't read or call your app.
- `GET diagnostics`: live `lyn check` diagnostics (`files`, `checked`: each file with its number of errors, `problems`).
- The **Activity** tab. `scope` in an answer says whose activity it is: `process` is only this server's, `shared` every process's of the app. Reading any of it changes nothing and makes no table.
  - `GET live`, `POST live/send` (`{"channel", "payload"}`, `payload` a JSON text of at most 64 KiB): the channels of `src/live` (and those of `src/broadcast` with listeners) and the last 50 events. **Send** publishes to everyone who follows the channel; `"registered": false` means that no `live.Channel` matches it, so no page can.
  - `GET schedules`, `POST schedules/run` (`{"id"}`): the tasks of `schedule.Default` with their next and last run. **Run now** starts the app's own binary once more for that one task, as `lyn schedule:run` does; its `main` has to reach `app.MustRun()` or `lyn.RunConsole()`. Studio waits 30 seconds for the end (`"status": "running"` after that, and the task goes on). `skipped` when the task still runs from an earlier click, or `WithoutOverlapping()` holds it.
  - `GET mail`, `GET mail/message` (`id`), `POST mail/clear`: what the app sent or tried to send, through any driver: the last 50 messages of the last 24 hours, 8 MB in all. They are files in the `studio/` folder of lyn.json's `cache` folder (`.lyn-cache/studio/`), readable by your user only, so mail of a queue worker shows too. Nothing is kept in production. The page shows a message's HTML in a frame without scripts or network.
  - `GET workflows`, `GET workflows/run` (`id`): the last 50 runs of `workflow.Default` and the steps of one. The journal keeps a step's name and result but no times or tries, so those are empty.
  - `GET traces`, `GET traces/trace` (`id`), `POST traces/clear`: the last 50 traces among the 1,000 spans that `src/trace` keeps in memory, and the spans of one. Studio's own requests aren't among them.
- lyn-go also keeps two older actions that the shared page doesn't use: `GET runtime` (mail, cache keys, broadcast channels) and `GET queues` / `POST queues/retry` (queue counts with schedules and workflow runs).

A password or token in an error message is masked everywhere here, also in the text of a `500`: addresses like `postgres://app:••••••••@db/shop`, `password=...`, `Bearer ...`, and the values of `.env`'s secrets.

### Split microservice dev server

When your `.lyng` files declare `//lyn:service <name>` RPCs, `lyn serve --split --replicas 2` (or `ServeOptions{Split: true, Replicas: 2}`) compiles your binary once and launches an authenticated local gateway plus isolated worker replicas (`LYN_SERVICE=<name>`, `LYN_SPLIT_SERVICES`, and an ephemeral `INTERNAL_SERVICE_KEY`), restarting them atomically on file saves. Pass `ServeOptions{Service: "billing"}` (`lyn serve --service=billing`) to run a single isolated service node directly. With `--split` and no `//lyn:service` functions, it logs a note and runs a single process.

### Dev server hygiene

Hot reloads remove the previous `lyn-dev-app-*` binary once the old process has exited; stale binaries from crashed sessions are removed on start and on shutdown. Compiler panics during rebuilds, Studio diagnostics or single-file staging are recovered and shown as build errors.

### Debugging server code

The generated Go in `.lyn-cache/gen/` carries `//line` directives, so the Go toolchain reports your `.lyng` files instead of the generated `_lyn.go` files. This covers `go build` and `go vet` errors (also the build errors shown by `lyn serve`), panics, stack traces, `runtime.Caller` and debuggers:

```text
ui/catalog.lyng:27: cannot use "oops" (untyped string constant) as int value in variable declaration

site/ui.Money(...)
	/home/me/site/ui/catalog.lyng:27
```

Every declaration and statement keeps its own line, including code after multi-line JSX, inside JSX expressions and in `lyn.Map` callbacks. Lines the compiler adds (registration in `init()`, RPC decoding) still point at the generated file.

To step through server code with [Delve](https://github.com/go-delve/delve), run `lyn debug`, or build with the overlay yourself, and set breakpoints by `.lyng` file and line:

```bash
lyn compile .
go build -gcflags='all=-N -l' -overlay=.lyn-cache/overlay.json -o /tmp/app-debug .
dlv exec /tmp/app-debug
(dlv) break ui/catalog.lyng:27
(dlv) continue
```

For tests, use `dlv test ./ui --build-flags='-overlay=.lyn-cache/overlay.json' -- -test.run TestName`, or `go test -c -gcflags='all=-N -l' -overlay=.lyn-cache/overlay.json -o /tmp/ui.test ./ui` and `dlv exec /tmp/ui.test -- -test.run TestName`. In VS Code (Go extension), projects from `lyn new` have launch configurations with the overlay (see [use case 7](#7-debug-in-vs-code)). Breakpoints in `.lyng` files need the `debug.allowBreakpointsEverywhere` setting.

Coverage works the same way: `lyn test -coverprofile=cover.out ./...` then `lyn cover -func=cover.out` or `lyn cover -html=cover.out -o cover.html` reports `.lyng` files and lines (see [lyntest.md](lyntest.md); plain `go test -cover` with an overlay fails because Go's cover tool does not read overlays).

Browser code has its own source maps: with `app.Debug` set (as under `lyn serve`), pages ship readable component JS with an inline source map to the `.lyng` lines, and a `debugger` statement in a handler stops in the browser's DevTools.
