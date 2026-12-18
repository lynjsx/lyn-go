package lyntest_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os/exec"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/compiler"
	"github.com/lynjsx/lyn-go/src/lyntest"
)

const jsTodoSource = `package demo

import "github.com/lynjsx/lyn-go/lyn"

func Todo() lyn.Node {
	text := lyn.State("")
	done := lyn.State(false)
	items := lyn.State([]string{})
	add := func() {
		if text == "" {
			return
		}
		items = append(items, text)
		text = ""
	}
	return <section>
		<form onSubmit={(e) => { e.preventDefault(); add() }}><input name="t" value={text} onInput={(e) => text = e.target.value} /><button type="submit">Add</button></form>
		<ul id="list">{lyn.Map(items, func(it string) lyn.Node { return <li key={it}>{it}</li> })}</ul>
		<label><input type="checkbox" checked={done} onChange={(e) => done = e.target.checked} />All done</label>
		{done && <p class="note">well done</p>}
		<p class="count">{len(items)} item(s)</p>
	</section>
}
`

// compiledPage serves the components of src (package demo) at /, rendered by render, with their compiled code.
func compiledPage(t *testing.T, src, component string, render func(rc *lyn.RenderContext) lyn.Node) *lyn.App {
	t.Helper()
	cf, err := compiler.CompileSingleFile("demo.lyng", "demo", src)
	if err != nil {
		t.Fatal(err)
	}
	a := lyn.NewApp()
	a.Routes, a.Server, a.Components = lyn.NewRouteTable(), lyn.NewServerRegistry(), lyn.NewComponentRegistry()
	a.SPA, a.Debug = true, false
	a.Components.Register(component, cf.ComponentJS[component], "")
	layout := func(_ *lyn.RenderContext, children lyn.Node) lyn.Node { return lyn.Element("main", nil, children) }
	a.Routes.RegisterLayout("L", layout)
	a.Routes.RegisterPage(lyn.PageRoute{Component: "home", Pattern: "/", Layouts: []string{"L"}, Render: func(rc *lyn.RenderContext, _ map[string]string) lyn.Node { return render(rc) }})
	return a
}

func needNode(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
}

const jsCounterSource = `package demo

import "github.com/lynjsx/lyn-go/lyn"

func Save(n int) (int, error) { return n * 2, nil }

func Counter() lyn.Node {
	n := lyn.State(0)
	saved := lyn.State("")
	save := func() {
		v, err := Save(n)
		if err != nil {
			saved = "failed: " + err.Error()
			return
		}
		saved = "saved " + lyn.Str(v)
	}
	return <div>
		<button class="inc" onClick={() => n++}>{n}</button>
		<button class="save" disabled={n == 0} onClick={save}>Save</button>
		<button class="boom" onClick={() => { var xs []int; n = xs[3] }}>Boom</button>
		<p class="saved">{saved}</p>
		<a href="/two">Two</a>
	</div>
}
`

func el(tag string, attrs map[string]any, children ...lyn.Node) lyn.Node {
	list := make([]lyn.Attr, 0, len(attrs))
	for _, name := range []string{"data-pe-e", "id", "class", "type", "name", "value", "checked", "disabled", "href", "action", "method", "draggable", "required", "for"} {
		if v, ok := attrs[name]; ok {
			list = append(list, lyn.Attr{Name: name, Value: v})
		}
	}
	return lyn.Element(tag, list, children...)
}

type at = map[string]any

// todoPage and counterPage render what the compiler makes of Todo and Counter (see the compiler's tests).
func todoPage(rc *lyn.RenderContext) lyn.Node {
	rc = rc.BeginIsland("demo.Todo")
	lyn.RenderState(rc, "text", "")
	lyn.RenderState(rc, "done", false)
	items := lyn.RenderState(rc, "items", []string{})
	return rc.FinishIsland(el("section", nil,
		el("form", at{"data-pe-e": "0"}, el("input", at{"data-pe-e": "1", "name": "t", "value": ""}), el("button", at{"type": "submit"}, lyn.Text("Add"))),
		el("ul", at{"id": "list"}, rc.ReactiveBlock(0, lyn.Map(items, func(it string) lyn.Node { return el("li", nil, lyn.Text(it)) }))),
		el("label", nil, el("input", at{"data-pe-e": "2", "type": "checkbox", "checked": false}), lyn.Text("All done")),
		rc.ReactiveBlock(1, nil),
		el("p", at{"class": "count"}, rc.ReactiveText(0, len(items)), lyn.Text(" item(s)"))))
}

func counterPage(rc *lyn.RenderContext) lyn.Node {
	rc = rc.BeginIsland("demo.Counter")
	n := lyn.RenderState(rc, "n", 0)
	saved := lyn.RenderState(rc, "saved", "")
	return rc.FinishIsland(el("div", nil,
		el("button", at{"data-pe-e": "0", "class": "inc"}, rc.ReactiveText(0, n)),
		el("button", at{"data-pe-e": "1", "class": "save", "disabled": true}, lyn.Text("Save")),
		el("button", at{"data-pe-e": "2", "class": "boom"}, lyn.Text("Boom")),
		el("p", at{"class": "saved"}, rc.ReactiveText(1, saved)),
		el("a", at{"href": "/two"}, lyn.Text("Two"))))
}

// counterApp is Counter with its server function, a second page, and forms that the browser sends itself.
func counterApp(t *testing.T) *lyn.App {
	a := compiledPage(t, jsCounterSource, "demo.Counter", counterPage)
	a.Server.Register("demo.Save", lyn.ServerFuncMeta{Params: []lyn.ParamMeta{{Name: "n", Type: "int"}}, Call: func(_ context.Context, pos []json.RawMessage, _ map[string]json.RawMessage) (any, error) {
		var n int
		if err := json.Unmarshal(pos[0], &n); err != nil {
			return nil, err
		}
		if n > 2 {
			return nil, lyn.NewRpcError("too many", http.StatusUnprocessableEntity)
		}
		return n * 2, nil
	}})
	a.Routes.RegisterPage(lyn.PageRoute{Component: "two", Pattern: "/two", Layouts: []string{"L"}, Render: func(rc *lyn.RenderContext, _ map[string]string) lyn.Node {
		rc.PageTitle("Page two")
		return lyn.Fragment(el("h1", nil, lyn.Text("Two "+rc.Query("q"))), el("form", at{"action": "/two"}, el("input", at{"name": "q", "required": true}), el("button", nil, lyn.Text("Search"))),
			el("form", at{"action": "/login", "method": "post"}, el("button", at{"name": "who", "value": "ada"}, lyn.Text("Sign in"))))
	}})
	a.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/login" && r.Method == "POST" {
				http.SetCookie(w, &http.Cookie{Name: "who", Value: r.FormValue("who"), Path: "/", HttpOnly: true})
				http.Redirect(w, r, "/me", http.StatusSeeOther)
				return
			}
			if r.URL.Path == "/me" {
				who := "nobody"
				if c, err := r.Cookie("who"); err == nil {
					who = c.Value
				}
				w.Header().Set("Content-Type", "text/html")
				_, _ = w.Write([]byte("<html><head><title>Me</title></head><body><p>you are " + who + "</p></body></html>"))
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	return a
}

func TestRunJSRunsHandlersAndState(t *testing.T) {
	needNode(t)
	c := lyntest.New(t, compiledPage(t, jsTodoSource, "demo.Todo", todoPage))
	b := c.Browser("/").
		AssertText(".count", "0 item").
		Type("input[name=t]", "milk").
		Click("form > button[type=submit]").
		AssertText("#list li", "milk").
		AssertText(".count", "1 item").
		Type("form input", "<b>tea</b>").
		ClickText("Add").
		AssertText("#list", "milk<b>tea</b>").
		AssertDontSee("well done").
		Click("label").
		AssertText(".note", "well done").
		AssertURLContains("/").
		AssertNoErrors().
		RunJS()
	for _, state := range b.IslandStates() {
		if state["done"] != true || len(state["items"].([]any)) != 2 || state["text"] != "" {
			t.Errorf("state = %v", state)
		}
	}
	if len(b.IslandStates()) != 1 || !strings.Contains(b.BodyText(), "2 item(s)") {
		t.Errorf("%v %q", b.IslandStates(), b.BodyText())
	}
}

func TestRunJSCallsServerFunctionsAndNavigates(t *testing.T) {
	needNode(t)
	b := lyntest.New(t, counterApp(t)).Browser("/").
		Click(".inc").
		Click(".save").
		AssertText(".saved", "saved 2").
		Click(".inc").Click(".inc").Click(".save").
		AssertText(".saved", "failed: too many").
		ClickText("Two"). // swapped in by the runtime
		AssertTitle("Page two").
		AssertURLContains("/two").
		Type("input[name=q]", "tea").
		ClickText("Search"). // a form without a handler: the browser sends it
		AssertText("h1", "Two tea").
		ClickText("Sign in"). // POST, a cookie, a redirect
		AssertSee("you are ada").
		Navigate("/two").
		Navigate("/me").
		AssertSee("you are ada").
		Back().
		Back().
		Back().
		AssertText("h1", "Two tea").
		Back().Back().
		AssertText(".inc", "0"). // a new document, with new state
		AssertNoErrors().
		RunJS()
	if b.URL() != "/" || b.LastRPCResult() != float64(2) {
		t.Errorf("url %q, last result %v", b.URL(), b.LastRPCResult())
	}
}

func TestRunJSMocksAndReportsErrors(t *testing.T) {
	needNode(t)
	b := lyntest.New(t, counterApp(t)).Browser("/").
		MockRPC("demo.Save", 42, true, "").
		Click(".inc").
		Click(".save").
		AssertText(".saved", "saved 42").
		Click(".boom").
		RunJS()
	if len(b.Errors()) == 0 || !strings.Contains(strings.Join(b.Errors(), " "), "demo.Counter") {
		t.Errorf("an error in a handler isn't reported: %q", b.Errors())
	}
}

// failingTB stands in for *testing.T where a session must fail: Fatal stops it, and the message is kept.
type failingTB struct {
	testing.TB
	failed, skipped string
}

type stopped struct{}

func (f *failingTB) Helper()           {}
func (f *failingTB) Fatal(args ...any) { f.failed = fmt.Sprint(args...); panic(stopped{}) }
func (f *failingTB) Fatalf(s string, args ...any) {
	f.failed = fmt.Sprintf(s, args...)
	panic(stopped{})
}
func (f *failingTB) Skip(args ...any) { f.skipped = fmt.Sprint(args...); panic(stopped{}) }

func failure(t *testing.T, a http.Handler, steps func(b *lyntest.BrowserSession) *lyntest.BrowserSession) *failingTB {
	t.Helper()
	f := &failingTB{TB: t}
	func() {
		defer func() {
			if r := recover(); r != nil {
				if _, ok := r.(stopped); !ok {
					panic(r)
				}
			}
		}()
		steps(lyntest.New(f, a).Browser("/")).RunJS()
	}()
	return f
}

func TestRunJSFailsWithAReason(t *testing.T) {
	needNode(t)
	for name, c := range map[string]struct {
		steps func(b *lyntest.BrowserSession) *lyntest.BrowserSession
		want  []string
	}{
		"text": {func(b *lyntest.BrowserSession) *lyntest.BrowserSession {
			return b.Click(".inc").AssertText(".inc", "7")
		}, []string{`AssertText(".inc")`, `expected "7" in "1"`}},
		"missing":  {func(b *lyntest.BrowserSession) *lyntest.BrowserSession { return b.Click("#nope") }, []string{`Click("#nope")`, "not found"}},
		"disabled": {func(b *lyntest.BrowserSession) *lyntest.BrowserSession { return b.Click(".save") }, []string{"disabled"}},
		"errors":   {func(b *lyntest.BrowserSession) *lyntest.BrowserSession { return b.Click(".boom").AssertNoErrors() }, []string{"AssertNoErrors", "demo.Counter"}},
		"required": {func(b *lyntest.BrowserSession) *lyntest.BrowserSession {
			return b.Navigate("/two").ClickText("Search").AssertURLContains("q=")
		}, []string{"AssertURLContains", "required and empty"}},
		"selector": {func(b *lyntest.BrowserSession) *lyntest.BrowserSession { return b.Click("a:hover") }, []string{"isn't supported"}},
		"back":     {func(b *lyntest.BrowserSession) *lyntest.BrowserSession { return b.Back() }, []string{"history stack is empty"}},
		"404":      {func(b *lyntest.BrowserSession) *lyntest.BrowserSession { return b.Navigate("/gone").AssertNoErrors() }, []string{"HTTP 404 on /gone"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel() // some wait 2 s for what never comes
			f := failure(t, counterApp(t), c.steps)
			for _, want := range c.want {
				if !strings.Contains(f.failed, want) {
					t.Errorf("message lacks %q:\n%s", want, f.failed)
				}
			}
		})
	}
}

func TestRunJSIsSkippedWithoutNode(t *testing.T) {
	a := counterApp(t)
	t.Setenv("PATH", t.TempDir())
	f := failure(t, a, func(b *lyntest.BrowserSession) *lyntest.BrowserSession { return b.Click("#nope") })
	if f.failed != "" || !strings.Contains(f.skipped, "Node.js") {
		t.Errorf("failed %q, skipped %q", f.failed, f.skipped)
	}
}

// Run, without Node, decodes the state that Lyn writes next to an island.
func TestRunReadsIslandStates(t *testing.T) {
	b := lyntest.New(t, counterApp(t)).Browser("/").AssertNoErrors().Run()
	for _, state := range b.IslandStates() {
		if state["n"] != float64(0) {
			t.Errorf("state = %v", state)
		}
	}
	if len(b.IslandStates()) != 1 {
		t.Errorf("islands = %v", b.IslandStates())
	}
}
