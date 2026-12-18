# Testing your app (`src/lyntest`, `lyn test`, `lyn cover`)

```go
import "github.com/lynjsx/lyn-go/src/lyntest"
```

A test is a small Go function that runs your code and checks the result, so you find out a page or a server function broke before your users do. `src/lyntest` gives you a test client that sends requests straight to your app (no server, no port, no browser), plus short checks such as `AssertOK()` and `AssertSee("Hello")`. `lyn test` runs your tests with the Go code that your `.lyng` files compile to, and `lyn cover` shows which `.lyng` lines your tests ran. Use them for every page, server function and JSON endpoint you write.

**Words used on this page**

- **Test**: a Go function named `TestXxx(t *testing.T)` in a file whose name ends in `_test.go`. Plain Go runs it with `go test`; in a Lyn project you run it with `lyn test`.
- **Assertion**: a check inside a test, such as "the status code is 200". When it fails, the test fails and prints what it expected and what it got.
- **Feature test**: a test that sends a request to the whole app (routing, auth, page rendering) and checks the response. Most tests on this page are feature tests.
- **Table-driven test**: one test that loops over a list ("table") of inputs and expected outputs. Adding a case means adding one line. See [use case 2](#2-test-a-plain-go-function-with-a-table-driven-test).
- **Fake**: a working, in-memory stand-in for a real service. A fake mailer keeps emails in a list instead of sending them, and your test reads the list. A **mock** is different: you tell it in advance what to answer, and it only replays that. `lyntest` gives you fakes (`FakeAll`) and two mocks for `BrowserSession` (`MockFetch`, `MockRPC`).
- **[Coverage](glossary.md#coverage)**: which lines of your code ran during the tests, as a percentage. Lines that never ran are untested.
- **[Overlay](glossary.md#overlay)**: Lyn writes the Go code generated from your `.lyng` files to `.lyn-cache/gen/` and lists it in `.lyn-cache/overlay.json`. Go's `-overlay` flag makes the compiler treat those files as if they sat next to your `.lyng` files. Without it, Go sees no code in `ui/`.

## Quick start: your first test, from zero to green

You need an app made with `lyn new` (see [USERGUIDE.md](../USERGUIDE.md)). Run every command in the project root, the folder that holds `lyn.json`.

**Step 1. Write a page.** Create `ui/pages/hello.lyng`:

```go
package pages

import "github.com/lynjsx/lyn-go/lyn"

// Greeting is plain Go. It runs on the server, so a test can call it directly.
func Greeting(name string) string {
	if name == "" {
		return "Hello, stranger!"
	}
	return "Hello, " + name + "!"
}

//lyn:route /hello/{name}
func Hello(name string) lyn.Node {
	lyn.PageTitle("Hello " + name)
	return <h1>{Greeting(name)}</h1>
}
```

**Step 2. Write a test.** Create `app_test.go` next to `main.go` (same folder, same `package main`):

```go
package main

import (
	"testing"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/lyntest"
)

func TestHelloPage(t *testing.T) {
	// Build the app the same way main.go does. lyn.json tells it where the pages are.
	app := lyn.FromConfig("lyn.json")

	// The test client sends requests straight to the app: no server, no port.
	c := lyntest.New(t, app)

	c.Get("/hello/Ada").
		AssertOK().              // the status code is 200
		AssertSee("Hello, Ada!") // the HTML contains this text
}
```

Feature tests live in `package main` because Lyn wires the page routes into that package (it generates a `lyn_app_gen.go` file for it).

**Step 3. Run it.**

```bash
lyn test ./...
```

```text
ok  	app	0.409s
?   	app/ui/pages	[no test files]
```

`ok` means every test in that package passed. `[no test files]` only says that `ui/pages` has no tests yet. Add `-v` to see each test by name:

```bash
lyn test -v ./...
```

```text
=== RUN   TestHelloPage
--- PASS: TestHelloPage (0.00s)
PASS
ok  	app	0.211s
```

**Step 4. Read a failure.** Change `"Hello, Ada!"` to `"Hello, Bob!"` in the test and run it again:

```text
--- FAIL: TestHelloPage (0.00s)
    app_test.go:19: expected response body to contain "Hello, Bob!", got:
        <!DOCTYPE html><html><head><meta charset="utf-8"> ... <h1>Hello, Ada!</h1> ...
FAIL
FAIL	app	0.417s
```

Read it from top to bottom: which test failed (`TestHelloPage`), where (`app_test.go:19`), what it expected (`"Hello, Bob!"`) and what the page really contained (`Hello, Ada!`). Change it back and the test is green again.

**Step 5. Measure coverage.**

```bash
lyn test -coverpkg=./... -coverprofile=cover.out ./...
lyn cover -func=cover.out
```

```text
app/lyn_app_gen.go:10:		init		77.8%
app/main.go:9:			main		0.0%
app/ui/pages/hello.lyng:6:	Greeting	66.7%
app/ui/pages/hello.lyng:14:	Hello		75.0%
app/ui/pages/index.lyng:8:	SaveName	0.0%
app/ui/pages/index.lyng:12:	Index		0.0%
...
total:				(statements)	35.3%
```

Each line is one function: the file and line where it starts, its name, and how much of it ran. `Greeting` is at 66.7% because no test used an empty name, so the `return "Hello, stranger!"` line never ran. [Use case 2](#2-test-a-plain-go-function-with-a-table-driven-test) fixes that. `-coverprofile=cover.out` saves the raw numbers to a file, and `-coverpkg=./...` counts every package of your app, not only the package the test lives in.

To see the lines in color, write an HTML report and open it in your browser:

```bash
lyn cover -html=cover.out -o cover.html
```

## How `lyn test` works

`lyn test [go test flags] [packages]` does two things:

1. It compiles every `.lyng` file in the current folder, like `lyn compile .`. If a `.lyng` file has an error, it prints the error and stops.
2. It runs `go test -overlay=.lyn-cache/overlay.json` with your flags and packages. Every `go test` flag works: `-v`, `-run`, `-race`, `-count`, `-cover`, and so on.

When you ask for coverage (`-cover`, `-coverprofile`, `-coverpkg` or `-covermode`), it also adds `-toolexec="lyn toolexec"`. Go's cover tool does not read overlays, so without this shim it fails to open the generated files. The shim hands the cover tool the real files in `.lyn-cache/gen/`.

The generated Go carries `//line` directives that point back to your `.lyng` files. That is why failures, panics and coverage name `ui/pages/hello.lyng:10` instead of a generated file.

## Use cases

The snippets below build on the quick start. They share one helper. Put it in `helpers_test.go` next to `main.go`:

```go
package main

import (
	"testing"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
)

// newTestApp builds the app for a test. Keep it in one place so every test gets the same setup.
func newTestApp(t *testing.T) *lyn.App {
	t.Helper()
	app := lyn.FromConfig("lyn.json")
	// The Enforcer checks //lyn:auth, //lyn:ratelimit and //lyn:middleware. Set it here and in main.go.
	app.Enforcer = auth.Default
	return app
}
```

### 1. Test that a page shows the signed-in user

Use this for any page behind a login: check what a member sees, and check that a guest is sent away.

`ui/pages/account.lyng`:

```go
package pages

import (
	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
)

//lyn:auth redirect=/login
func Account() lyn.Node {
	user := auth.Default.User(lyn.Request(lyn.PageContext()))
	if user == nil {
		lyn.PageRedirect("/login")
		return nil
	}
	return (
		<section>
			<h1>Your account</h1>
			<p>Signed in as {user.Email}</p>
		</section>
	)
}
```

`account_test.go`:

```go
package main

import (
	"testing"

	"github.com/lynjsx/lyn-go/src/auth"
	"github.com/lynjsx/lyn-go/src/lyntest"
)

func TestAccountShowsSignedInUser(t *testing.T) {
	// ActingAs signs every following request in as this user (with a Bearer token).
	c := lyntest.New(t, newTestApp(t)).
		ActingAs(&auth.User{ID: "u-1", Email: "ada@example.com", Role: "member"})

	c.Get("/account").
		AssertOK().
		AssertSee("Signed in as ada@example.com")

	// Guest() signs the client out again for the requests that follow.
	c.Guest().Get("/account").AssertRedirect("/login")
}

func TestAccountRedirectsGuests(t *testing.T) {
	c := lyntest.New(t, newTestApp(t))

	// A guest (no ActingAs) is sent to the login page.
	c.Get("/account").AssertRedirect("/login")
}
```

The token from `ActingAs` carries the user's `ID`, `Email`, `Role` and `Abilities`, but not `Name`. If your page shows `user.Name`, configure `auth.Default.Provider` (see [auth.md](auth.md)) so Lyn loads the full user by ID.

### 2. Test a plain Go function with a table-driven test

Use this for helpers, price calculations and validation rules: any function that takes input and returns output. It is the fastest kind of test.

Put the test next to the `.lyng` file, in the same package. `ui/pages/hello_test.go`:

```go
package pages

import "testing"

func TestGreeting(t *testing.T) {
	// Each row is one case: a name for the case, the input, and the output we expect.
	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "with a name", in: "Ada", want: "Hello, Ada!"},
		{name: "empty name", in: "", want: "Hello, stranger!"},
		{name: "name with spaces", in: "Ada Lovelace", want: "Hello, Ada Lovelace!"},
	}
	for _, tt := range tests {
		// t.Run gives each row its own name in the output, so you see which one failed.
		t.Run(tt.name, func(t *testing.T) {
			got := Greeting(tt.in)
			if got != tt.want {
				t.Errorf("Greeting(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}
```

```bash
lyn test -v ./ui/pages
```

```text
=== RUN   TestGreeting
=== RUN   TestGreeting/with_a_name
=== RUN   TestGreeting/empty_name
=== RUN   TestGreeting/name_with_spaces
--- PASS: TestGreeting (0.00s)
    --- PASS: TestGreeting/with_a_name (0.00s)
    --- PASS: TestGreeting/empty_name (0.00s)
    --- PASS: TestGreeting/name_with_spaces (0.00s)
PASS
ok  	app/ui/pages	0.391s
```

To run one row only, use `lyn test -run 'TestGreeting/empty' -v ./ui/pages` (spaces in row names become `_`). After this test, `lyn cover -func` shows `Greeting 100.0%`.

### 3. Test a server function through RPC, including validation errors

Use this when a button calls a server function. The test goes through the same `POST /_lyn/rpc` path as the browser, so it also checks argument decoding, `//lyn:auth` and validation. ([RPC](glossary.md#server-function-rpc), "remote procedure call", means the browser calls a Go function on the server.)

`ui/pages/todos.lyng`:

```go
package pages

import (
	"context"
	"strings"
	"sync"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/validate"
)

var (
	todoMu sync.Mutex
	todos  []string
)

// AddTodo runs on the server. The Add button calls it through RPC.
func AddTodo(ctx context.Context, title string) ([]string, error) {
	in := struct {
		Title string `json:"title" validate:"required|min:3|max:80"`
	}{Title: strings.TrimSpace(title)}
	if err := validate.Struct(in); err != nil {
		return nil, err // the browser (and your test) gets HTTP 422 with the field errors
	}
	todoMu.Lock()
	defer todoMu.Unlock()
	todos = append(todos, in.Title)
	return append([]string(nil), todos...), nil
}

func Todos() lyn.Node {
	list := lyn.State([]string{})
	draft := lyn.State("")
	return (
		<section>
			<input value={draft} onInput={(e) => draft = e.target.value} />
			<button onClick={() => {
				res, err := AddTodo(draft)
				if err == nil {
					list = res
					draft = ""
				}
			}}>Add</button>
			<p>{len(list)} todos</p>
		</section>
	)
}
```

`todos_test.go`:

```go
package main

import (
	"testing"

	"github.com/lynjsx/lyn-go/src/lyntest"
)

func TestAddTodo(t *testing.T) {
	c := lyntest.New(t, newTestApp(t))

	// The RPC name is "<import path>.<Func>". `lyn list` prints it under "Server RPC Functions".
	// Arguments go in a list, in order. Leave out ctx: Lyn passes it for you.
	c.RPC("app/ui/pages.AddTodo", []any{"Buy milk"}).
		AssertRPCOk().
		AssertSee("Buy milk")
}

func TestAddTodoRejectsShortTitles(t *testing.T) {
	c := lyntest.New(t, newTestApp(t))

	// "x" breaks the min:3 rule, so the answer is HTTP 422 with an error for "title".
	c.RPC("app/ui/pages.AddTodo", []any{"x"}).
		AssertValidationError("title").
		AssertSee("at least 3")
}
```

The 422 body looks like this: `{"data":{"errors":{"title":["The title field must be at least 3."]}},"error":"title: The title field must be at least 3.","ok":false}`. You can also pass arguments by parameter name: `c.RPC("app/ui/pages.AddTodo", map[string]any{"title": "Buy milk"})`.

You can also call `AddTodo(context.Background(), "x")` directly from a test in `package pages`. That is faster, but it skips the RPC layer (auth directives, JSON decoding).

### 4. Test a JSON endpoint and assert an email was sent

Use this for sign-up, password reset and order confirmation: anything that sends mail. `FakeAll` replaces the mailer with an in-memory fake, so no email leaves your machine and the test can read what was "sent".

`ui/api/signup.lyng`:

```go
package api

import (
	"context"

	"github.com/lynjsx/lyn-go/src/mail"
	"github.com/lynjsx/lyn-go/src/validate"
)

//lyn:route POST /api/signup
func Signup(ctx context.Context, email string, name string) (map[string]any, error) {
	if err := validate.Struct(struct {
		Email string `json:"email" validate:"required|email"`
		Name  string `json:"name"  validate:"required|max:60"`
	}{Email: email, Name: name}); err != nil {
		return nil, err
	}
	err := mail.New().
		SetFrom("hello@example.com").
		AddTo(email).
		SetSubject("Welcome, " + name).
		SetText("Thanks for signing up.").
		Send(ctx)
	if err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "email": email}, nil
}
```

`signup_test.go`:

```go
package main

import (
	"testing"

	"github.com/lynjsx/lyn-go/src/lyntest"
	"github.com/lynjsx/lyn-go/src/mail"
)

func TestSignupSendsWelcomeEmail(t *testing.T) {
	// FakeAll swaps mail, cache, queue, storage and events for in-memory fakes.
	// Nothing leaves your machine, and the fakes are reset when the test ends.
	fakes := lyntest.FakeAll(t)
	c := lyntest.New(t, newTestApp(t))

	// The JSON keys match the Go parameter names of Signup.
	c.PostJSON("/api/signup", map[string]any{"email": "ada@example.com", "name": "Ada"}).
		AssertOK().
		AssertJSON("ok", true)

	// AssertSent returns true when at least one sent message matches the check.
	sent := fakes.Mail.AssertSent(func(m mail.Message) bool {
		return len(m.To) == 1 && m.To[0] == "ada@example.com" && m.Subject == "Welcome, Ada"
	})
	if !sent {
		t.Fatalf("no welcome email; sent: %+v", fakes.Mail.Sent())
	}
}

func TestSignupRejectsBadEmail(t *testing.T) {
	fakes := lyntest.FakeAll(t)
	c := lyntest.New(t, newTestApp(t))

	c.PostJSON("/api/signup", map[string]any{"email": "not-an-email", "name": "Ada"}).
		AssertValidationError("email")

	// AssertSent(nil) is true when any email was sent. Here we expect none.
	if fakes.Mail.AssertSent(nil) {
		t.Fatalf("expected no email, got %d", len(fakes.Mail.Sent()))
	}
}
```

`fakes.Mail.AssertSent` returns a `bool` and does not fail the test by itself: you call `t.Fatal` when the answer is wrong.

### 5. Test a file upload

Use this for avatar, document or CSV uploads. `lyn.FakeUploadedFile` builds the file in memory, and `fakes.Storage` lets you check where it was saved.

`ui/api/avatar.lyng`:

```go
package api

import (
	"context"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/storage"
)

//lyn:route POST /api/avatar
func UploadAvatar(ctx context.Context, file *lyn.UploadedFile) (map[string]any, error) {
	if err := file.Validate(lyn.UploadRules{
		MaxBytes:          1 << 20, // 1 MiB
		AllowedExtensions: []string{"png", "jpg"},
	}); err != nil {
		return nil, err // HTTP 422
	}
	data, err := file.Bytes()
	if err != nil {
		return nil, err
	}
	key := "avatars/" + file.Name
	if err := storage.Default().Put(ctx, key, data); err != nil {
		return nil, err
	}
	return map[string]any{"key": key}, nil
}
```

`avatar_test.go`:

```go
package main

import (
	"context"
	"testing"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/lyntest"
)

func TestUploadAvatar(t *testing.T) {
	fakes := lyntest.FakeAll(t) // fakes.Storage is an in-memory disk
	c := lyntest.New(t, newTestApp(t))

	// FakeUploadedFile builds a file in memory. No real file on disk is needed.
	png := lyn.FakeUploadedFile("me.png", []byte("\x89PNG\r\n\x1a\nfake"), "image/png")

	// The map key ("file") must match the parameter name in UploadAvatar.
	c.PostMultipart("/api/avatar", map[string]*lyn.UploadedFile{"file": png}, nil).
		AssertOK().
		AssertJSON("key", "avatars/me.png")

	ok, _ := fakes.Storage.Exists(context.Background(), "avatars/me.png")
	if !ok {
		t.Fatal("expected the avatar on the storage disk")
	}
}

func TestUploadAvatarRejectsPDF(t *testing.T) {
	lyntest.FakeAll(t)
	c := lyntest.New(t, newTestApp(t))

	pdf := lyn.FakeUploadedFile("cv.pdf", []byte("%PDF-1.4"), "application/pdf")
	c.PostMultipart("/api/avatar", map[string]*lyn.UploadedFile{"file": pdf}, nil).
		AssertValidationError("file") // 422: "File extension '.pdf' is not allowed."
}
```

The last argument of `PostMultipart` holds plain form fields, for example `map[string]string{"label": "profile"}`.

### 6. Test a live channel (polling and SSE)

Use this when a page subscribes to realtime updates with `lyn.Live` or `lyn.LiveChannel` (see [live.md](live.md)). `c.Live` calls `GET /_lyn/live` the way the browser does.

`live_test.go`:

```go
package main

import (
	"net/http"
	"testing"

	"github.com/lynjsx/lyn-go/src/live"
	"github.com/lynjsx/lyn-go/src/lyntest"
)

func TestOrdersLiveChannel(t *testing.T) {
	app := newTestApp(t)
	app.Live = live.Default // turns on /_lyn/live (main.go needs this line too)

	c := lyntest.New(t, app)

	// Register the channel with a guard that lets everyone in (pick a real rule in your app).
	// Usually this line lives in main.go; registering it again in a test is harmless.
	live.Channel("orders", func(r *http.Request, _ map[string]string) bool { return true })

	// Channels are deny-by-default: a channel nobody registered answers 403.
	c.Live([]string{"payroll"}, 0, false).AssertForbidden()

	// Polling mode (stream=false) answers JSON; stream mode (stream=true) answers SSE.
	c.Live([]string{"orders"}, 0, false).
		AssertOK().
		AssertHeaderContains("Content-Type", "application/json").
		AssertJSON("cursor", 0)
	c.Live([]string{"orders"}, 0, true).
		AssertOK().
		AssertHeaderContains("Content-Type", "text/event-stream")
}
```

In stream mode the client stops reading after 50 ms, so the test does not hang on the open stream. Without `app.Live`, `/_lyn/live` answers 404.

### 7. Test a search form and links with `BrowserSession`

Use this to test a short journey across pages: fill in a form, follow a link, go back. `c.Browser(...)` is a small headless browser written in Go. It reads the HTML your server renders, follows links and submits `GET` forms. `Run()` does **not** run JavaScript; `RunJS()` does (use case 8).

`ui/pages/search.lyng`:

```go
package pages

import (
	"strings"

	"github.com/lynjsx/lyn-go/lyn"
)

var teas = []string{"Green tea", "Black tea", "Oolong", "White tea"}

func Search() lyn.Node {
	lyn.PageTitle("Search")
	q := lyn.Query("q", "")
	var hits []string
	for _, t := range teas {
		if q != "" && strings.Contains(strings.ToLower(t), strings.ToLower(q)) {
			hits = append(hits, t)
		}
	}
	return (
		<section>
			<form action="/search" method="get">
				<input name="q" value={q} />
				<button type="submit">Search</button>
			</form>
			<ul class="results">{lyn.Map(hits, func(h string) lyn.Node { return <li>{h}</li> })}</ul>
			<a href="/hello/Ada">Say hello</a>
		</section>
	)
}
```

`search_test.go`:

```go
package main

import (
	"testing"

	"github.com/lynjsx/lyn-go/src/lyntest"
)

func TestSearchJourney(t *testing.T) {
	c := lyntest.New(t, newTestApp(t))

	// Steps are queued first and run in order by Run().
	c.Browser("/search").
		Type("input[name=q]", "tea"). // fill in the form field
		Click("button[type=submit]"). // submit: loads /search?q=tea
		AssertURLContains("q=tea").
		AssertText(".results", "Green tea"). // text inside the element that matches the selector
		AssertDontSee("Oolong").
		ClickText("Say hello"). // follow a link by its text
		AssertTitle("Hello Ada").
		Back(). // like the browser's back button
		AssertURLContains("/search").
		AssertNoErrors(). // no 4xx/5xx page loads along the way
		Run()
}
```

Nothing happens until `Run()`. If you forget it, the test passes without checking anything.

### 8. Test clicks, state and server functions with `RunJS`

`ui/pages/counter.lyng`:

```go
package pages

import "github.com/lynjsx/lyn-go/lyn"

func Double(n int) (int, error) { return n * 2, nil }

func Counter() lyn.Node {
	n := lyn.State(1)
	return (
		<section>
			<p class="count">{n}</p>
			<button onClick={() => n++}>Add one</button>
			<button onClick={() => {
				v, err := Double(n)
				if err == nil {
					n = v
				}
			}}>Double</button>
		</section>
	)
}
```

`counter_test.go`:

```go
package main

import (
	"testing"

	"github.com/lynjsx/lyn-go/src/lyntest"
)

func TestCounter(t *testing.T) {
	lyntest.New(t, newTestApp(t)).Browser("/counter").
		ClickText("Add one").
		AssertText(".count", "2").
		ClickText("Double"). // calls Double in this process, through /_lyn/rpc
		AssertText(".count", "4").
		AssertNoErrors(). // no error in a handler either
		RunJS()
}
```

`RunJS()` takes the same steps as `Run()`, and runs the page's compiled browser code in Node.js 20 or later. Without a
`node` command the test is skipped with a message, so the rest of your tests need nothing extra.

```go
lyntest.New(t, newTestApp(t)).Browser("/counter").
	MockRPC("pages.Double", 100, true, ""). // the server function isn't called
	ClickText("Double").
	AssertText(".count", "100").
	RunJS()
```

### 9. Find untested code with `lyn cover -html`

Use this before a release, or when you inherit code and want to know where the gaps are.

```bash
lyn test -coverpkg=./... -coverprofile=cover.out ./...
lyn cover -html=cover.out -o cover.html
open cover.html        # macOS; use xdg-open on Linux, start on Windows
```

Pick a file in the drop-down at the top. Lines are green (ran), red (never ran) or yellow (partly ran: some of the code on that line ran, some did not). For the account page from use case 1 you see (`cov` = green, `miss` = red, `part` = yellow):

```text
part   9  func Account() lyn.Node {
part  10  	user := auth.Default.User(lyn.Request(lyn.PageContext()))
cov   11  	if user == nil {
miss  12  		lyn.PageRedirect("/login")
miss  13  		return nil
miss  14  	}
cov   15  	return (
```

Lines 12 to 14 are red because `//lyn:auth redirect=/login` already redirects guests before the page runs. Coverage shows you where to look; it does not mean every red line needs a test. To get the list per function instead, run `lyn cover -func=cover.out` and look for low numbers, such as `Todos 0.0%` when no test renders `/todos`.

## Common mistakes

**Running plain `go test`.**
- Symptom: `go test ./...` fails with `expected HTTP 200, got 404` for pages that work in the browser, or with `undefined: Greeting` in a test inside `ui/pages`.
- Cause: without the overlay, Go does not see the code generated from `.lyng` files, so there are no routes and no functions.
- Fix: run `lyn test ./...`. If you need plain `go test`, run `lyn compile .` first and add `-overlay=.lyn-cache/overlay.json`.

**Running `go test -cover` with the overlay.**
- Symptom: `cover: open /.../ui/pages/hello_lyn.go: no such file or directory` and `[build failed]`.
- Cause: Go's cover tool does not read build overlays.
- Fix: use `lyn test -cover ./...` (or `-coverprofile=...`). With plain `go test`, add `-toolexec="lyn toolexec"` yourself. A plain run can seem to work when Go reuses cached results from an earlier `lyn test`; it fails again once that cache is gone.

**Using `go tool cover` on the profile.**
- Symptom: `cover: open /.../lyn_app_gen.go: no such file or directory`.
- Fix: use `lyn cover -func=cover.out` or `lyn cover -html=cover.out -o cover.html`. They find the generated files and turn their lines back into `.lyng` lines.

**Running `lyn test` or `lyn cover` from a subfolder.**
- Symptom: `lyn test` run inside `ui/pages` reports `undefined: Greeting` and leaves a stray `ui/pages/.lyn-cache` folder. `lyn cover` run from a subfolder lists fewer functions, with wrong numbers.
- Cause: both commands look for `lyn.json` and `.lyn-cache` in the current folder only.
- Fix: run them from the project root, and pick packages with arguments instead: `lyn test ./ui/pages`. Delete the stray `.lyn-cache` folder.

**A coverage report that shows 0% for your `.lyng` files.**
- Symptom: `lyn test -cover ./...` prints `app/ui/pages coverage: 0.0% of statements` although feature tests render those pages.
- Cause: by default Go only counts lines in the package the test lives in, and feature tests live in `package main`.
- Fix: add `-coverpkg=./...` so every package of your app is counted.

**A guest test gets 200 instead of a redirect.**
- Symptom: `AssertRedirect("/login")` fails with `expected 3xx redirect, got 200` on a page marked `//lyn:auth`.
- Cause: the test is signed in (a user from `ActingAs`, or `auth.Default.Impersonate` left on by another test), or the app uses an `Enforcer` of its own that lets guests through.
- Fix: start the test with a fresh app and no user, and set `app.Enforcer = auth.Default` in your test helper and in `main.go`.

**Wrong RPC name.**
- Symptom: the RPC answers `404 {"error":"Unknown server function \"pages.AddTodo\"","ok":false}`.
- Cause: the name needs the full import path of the package.
- Fix: copy the name from `lyn list` (for example `app/ui/pages.AddTodo`).

**Forgetting `Run()` or `RunJS()` on a `BrowserSession`.**
- Symptom: a browser test passes even when the page is broken.
- Fix: end every chain with `.Run()` or `.RunJS()`.

**Tests that pass alone but fail together.**
- Symptom: `lyn test -run TestA ./...` passes, `lyn test ./...` fails.
- Cause: package-level variables (like `todos` in use case 3, or `auth.Default` and `live.Default`) are shared by every test in the package.
- Fix: check with "contains" instead of exact lists, reset shared state at the start of a test, and call `lyntest.FakeAll(t)` to get fresh fakes for mail, cache, queue, storage and events.

## FAQ

**Why do the failure lines point to `.lyng` files?**
The generated Go carries `//line` directives, so Go reports your `.lyng` file and line in failures, panics and coverage. A panic in a `.lyng` function shows up like this in the test output:

```text
app/ui/pages.CartTotal(...)
	/home/me/app/ui/pages/cart.lyng:13
app/ui/pages.TestCartTotal(0x32a89d8c488?)
	/home/me/app/ui/pages/cart_test.go:6 +0xac
```

To stop at that line in a debugger, see [Debug a failing test with Delve](dev.md#4-debug-a-failing-test-with-delve).

**Some coverage lines name `_lyn.go` files, such as `index_lyn.go:49: init`. Why?**
That code is added by the compiler (route and RPC registration), not written by you, so it has no `.lyng` line. You can ignore it.

**Can `BrowserSession` click a button that changes state, like a counter?**
Yes, with `RunJS()` instead of `Run()` ([use case 8](#8-test-clicks-state-and-server-functions-with-runjs)). `Run()` needs no Node.js, and is for server-rendered HTML, links, `GET` forms and history.

**Can `BrowserSession` submit a `POST` form to a `//lyn:route POST` endpoint?**
It sends the form as `application/x-www-form-urlencoded`, and Lyn endpoints only accept JSON (they answer `415 Endpoint requires Content-Type: application/json`). Test endpoints with `c.PostJSON(...)` instead.

**How do I run one test, or skip the test cache?**
`lyn test -run TestAddTodo ./...` runs only the tests whose name matches. `lyn test -count=1 ./...` runs everything again even if nothing changed. `lyn test -race ./...` also checks for data races.

**Do I need a database for these tests?**
No. None of the use cases above use one. If your app uses `src/db`, connect a test database in the test and call `lyntest.RefreshDatabase(t, migrator)` to run your migrations before the test and roll them back after it.

**Where do I put test files?**
Feature tests (requests to the app) go in the project root, in `package main`, next to `main.go`. Tests for plain functions go next to the `.lyng` file, in the same package (for example `ui/pages/hello_test.go` with `package pages`).

## Reference

### Commands

| Command | What it does |
|---|---|
| `lyn test [go test flags] [packages]` | Compiles the `.lyng` files in the current folder, then runs `go test -overlay=.lyn-cache/overlay.json`. With `-cover`, `-coverprofile`, `-coverpkg` or `-covermode` it also adds `-toolexec="lyn toolexec"` (unless you pass your own `-toolexec`). It sets `LYN_OVERLAY` for the shim and exits with `go test`'s exit code. |
| `lyn cover -func=<profile>` | Coverage per function, with `.lyng` files and lines, plus a total, like `go tool cover -func`. |
| `lyn cover -html=<profile> [-o file.html]` | One HTML page with every file, colored by line (covered, partly covered, not covered). Without `-o` it writes to standard output. |
| `lyn toolexec <tool> [args]` | The `-toolexec` shim. For the cover tool it swaps overlay paths for the generated files on disk; other tools run unchanged. Use it as `go test -toolexec="lyn toolexec" -overlay=.lyn-cache/overlay.json ...`. |

The same steps with plain Go commands:

```bash
lyn compile .
go test -overlay=.lyn-cache/overlay.json ./...
go test -overlay=.lyn-cache/overlay.json -toolexec="lyn toolexec" -coverpkg=./... -coverprofile=cover.out ./...
```

`lyn cover` finds the overlay through `LYN_OVERLAY` or `./.lyn-cache/overlay.json`. The coverage profile names `.lyng` files but holds lines of the generated code; `lyn cover` translates them back to `.lyng` lines. Blocks in purely generated code still count toward the total but have no `.lyng` line.

### Client and assertions API

```go
func New(t testing.TB, handler http.Handler) *Client
func FakeAll(t testing.TB) *Fakes
func RefreshDatabase(t testing.TB, migrator *db.Migrator)

type Fakes struct {
    Cache    *cache.MemoryStore
    Queue    *queue.Manager
    Mail     *mail.MemoryMailer
    Storage  *storage.MemoryDisk
    Events   *events.Bus
    Workflow *workflow.Engine
}

// Client configuration & requests
func (c *Client) WithAuthManager(m *auth.Manager) *Client
func (c *Client) ActingAs(u *auth.User) *Client
func (c *Client) Guest() *Client // clears ActingAs Bearer token
func (c *Client) WithHeader(k, v string) *Client
func (c *Client) WithCookie(cookie *http.Cookie) *Client
func (c *Client) Get(path string) *Response
func (c *Client) PostJSON(path string, body any) *Response
func (c *Client) PutJSON(path string, body any) *Response
func (c *Client) Delete(path string) *Response
func (c *Client) PostMultipart(path string, files map[string]*lyn.UploadedFile, fields map[string]string) *Response
func (c *Client) Live(channels []string, since int64, stream bool) *Response
func (c *Client) RPC(fn string, args any) *Response
func (c *Client) Browser(startPath string, extraPaths ...string) *BrowserSession

// Response assertions
type Response struct {
    Rec *httptest.ResponseRecorder // the raw response: Rec.Code, Rec.Header(), Rec.Body
}
func (r *Response) AssertOK() *Response
func (r *Response) AssertStatus(code int) *Response
func (r *Response) AssertRedirect(location string) *Response
func (r *Response) AssertForbidden() *Response
func (r *Response) AssertNotFound() *Response
func (r *Response) AssertHeader(key, want string) *Response
func (r *Response) AssertHeaderContains(key, substr string) *Response
func (r *Response) AssertSee(substr string) *Response
func (r *Response) AssertDontSee(substr string) *Response
func (r *Response) AssertJSON(key string, want any) *Response
func (r *Response) AssertRPCOk() *Response
func (r *Response) AssertRPCResult(want any) *Response
func (r *Response) AssertValidationError(field string) *Response
func (r *Response) BodyString() string
```

Details worth knowing:

- Requests go to `http://example.test` with `Host: example.test`. `RPC` adds `X-Lyn-Rpc: 1`, `Origin: http://example.test` and `Sec-Fetch-Site: same-origin`, so the RPC CSRF checks pass. `args` can be a list (by position) or a map (by parameter name).
- `ActingAs` signs a one-hour Bearer token with the client's auth manager (`auth.Default` unless you call `WithAuthManager`). `WithHeader` and `WithCookie` apply to every request that follows.
- Every `Assert*` method stops the test with `t.Fatalf` when it fails, and returns the response so you can chain more checks.
- `AssertRedirect("")` accepts any 3xx status without checking `Location`.
- `AssertJSON` decodes the body as a JSON object and compares `fmt.Sprint` of the value at `key`, so `AssertJSON("cursor", 0)` matches the JSON number `0`.
- `AssertRPCResult(want)` checks status 200, `"ok": true` and the `"result"` value the same way.
- `AssertValidationError(field)` checks status 422 and that `data.errors.<field>` exists in the body.
- `Live(channels, since, stream)` calls `GET /_lyn/live?channels=...&since=...`. With `stream` set to true it sends `Accept: text/event-stream` and stops reading after 50 ms.
- When `AssertOK`, `AssertNotFound` or `AssertForbidden` fails, the reported line is in `lyntest.go`, not in your test. Use the test name and the message to find the call.

### Fakes and `RefreshDatabase`

`FakeAll(t)` installs fresh in-memory fakes and restores the previous ones when the test ends:

- `Cache`: `cache.Fake()`, a new in-memory store installed as the default cache.
- `Queue`: `queue.Fake()`, which records dispatched jobs without running them. Read them with `fakes.Queue.Dispatched()` or `fakes.Queue.PushedCount(name)`.
- `Mail`: `mail.Fake()`, a `*mail.MemoryMailer`. Read `Sent()`, check with `AssertSent(func(mail.Message) bool) bool` (`nil` matches any message), and empty it with `Clear()`.
- `Storage`: `storage.Fake()`, an in-memory `default` disk with `Put`, `Get`, `Exists`, `Delete`, `List` and `Size`.
- `Events`: `events.Fake()`, which records dispatched events without calling listeners. `events.Default` is reset when the test ends.
- `Workflow`: a new `workflow.Engine` on a memory journal. It is not installed as a default; pass it to code that takes an engine.

`RefreshDatabase(t, migrator)` runs `migrator.Migrate` before the test (and fails the test on an error), then rolls back one batch when the test ends.

### Pure-Go `BrowserSession` (`c.Browser(...)`)

A zero-dependency headless browser session for testing server-rendered pages, CSS selectors, link and form navigation, `Back()` history, shallow URL updates and drag-and-drop, with no Chromium or Node.js required. `RunJS()` runs the same session with the page's browser code, in Node.js.

```go
// Actions & mocks (fluent, executed in order by Run())
func (b *BrowserSession) MockFetch(urlPrefix, body, contentType string, status int) *BrowserSession
func (b *BrowserSession) MockRPC(fnContains string, result any, ok bool, errMsg string) *BrowserSession
func (b *BrowserSession) Navigate(path string) *BrowserSession
func (b *BrowserSession) Back() *BrowserSession
func (b *BrowserSession) Click(selector string) *BrowserSession
func (b *BrowserSession) ClickText(text string, tag ...string) *BrowserSession
func (b *BrowserSession) Type(selector, value string) *BrowserSession
func (b *BrowserSession) DragAndDrop(sourceSelector, targetSelector string) *BrowserSession
func (b *BrowserSession) Wait(ms int) *BrowserSession

// Assertions & execution
func (b *BrowserSession) AssertExists(selector string) *BrowserSession
func (b *BrowserSession) AssertText(selector, contains string) *BrowserSession
func (b *BrowserSession) AssertSee(text string) *BrowserSession
func (b *BrowserSession) AssertDontSee(text string) *BrowserSession
func (b *BrowserSession) AssertTitle(contains string) *BrowserSession
func (b *BrowserSession) AssertURLContains(sub string) *BrowserSession
func (b *BrowserSession) AssertNoErrors() *BrowserSession
func (b *BrowserSession) Run() *BrowserSession
func (b *BrowserSession) RunJS() *BrowserSession // with the page's browser code, in Node.js

// Post-run inspection
func (b *BrowserSession) URL() string
func (b *BrowserSession) Title() string
func (b *BrowserSession) BodyText() string
func (b *BrowserSession) Errors() []string
func (b *BrowserSession) IslandStates() map[string]map[string]any
func (b *BrowserSession) LastRPCResult() any
func (b *BrowserSession) LastFetchBody() string
```

How each step behaves:

- `c.Browser(start, extra...)` renders `start` and each extra path once, up front. Page loads follow redirects (up to 5).
- `Click(selector)` and `ClickText(text, tag...)`: on a link (or inside one), they load its `href`; on a submit button inside a `<form>`, they submit the form. `GET` forms load `action?field=value`; other methods send `application/x-www-form-urlencoded`. A click on a checkbox or radio button toggles `checked`.
- `Type(selector, value)` sets the field's `value` (and a `<textarea>`'s text).
- `Navigate(path)` loads a path. `Back()` returns to the previous page and fails the test if there is none.
- `DragAndDrop(src, dst)` moves the source element into the target and sets `data-dropped` on the target (from the source's `data-drag-id`, `id` or text).
- `MockFetch(prefix, ...)` answers page loads and `data-lyn-fetch` clicks whose URL starts with `prefix`. `MockRPC(fnContains, ...)` answers `data-lyn-rpc` clicks whose function name contains `fnContains`. Lyn's compiler does not write `data-lyn-rpc` or `data-lyn-fetch` attributes, so these two only matter for markup you write by hand.
- `AssertNoErrors()` fails if a page load answered 4xx/5xx, an RPC (mocked or real) failed, or an island state could not be decoded. `Errors()` returns the same list after `Run()`.
- `IslandStates()` returns the state of each [island](glossary.md#island) (an element with `data-pe-id`): as the server rendered it after `Run()`, as it is at the end after `RunJS()`.

What is different with `RunJS()`:

- An assertion waits up to 2 seconds for what it expects, and a step waits for the requests it started.
- `Click` on a disabled button, and `Type` in a field that is disabled, read-only or a checkbox, fail the test. `Type` fires `input` and `change`; on a `<select>` it picks an option by value or text.
- `DragAndDrop` fires the drag events; the element moves only if your handlers move it.
- The session keeps the cookies the app sets, so you can sign in through your own login page.
- `MockRPC` and `MockFetch` answer the page's real calls. A request to another site fails unless `MockFetch` answers it.
- `Errors()` has errors thrown in handlers and page loads that answered 4xx/5xx. A refused server function call is not an error: check what the page shows.
- `confirm()` answers yes. There is no layout, so sizes and scroll positions are 0; test those in a real browser.

The use cases above cover everything the earlier combined example on this page showed: an RPC plus a mail assertion (use cases 3 and 4), a multipart upload (use case 5), `/_lyn/live` polling and SSE (use case 6), a browser journey with `ClickText`, `Back` and `AssertNoErrors` (use case 7), and switching back to a guest with `Guest()` (use case 1).
