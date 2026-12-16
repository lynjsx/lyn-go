package lyntest_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/lyn-framework/lyn-go/lyn"
	"github.com/lyn-framework/lyn-go/src/lyntest"
)

func buildBrowserTestHandler() http.Handler {
	app := lyn.NewApp()
	app.Routes = lyn.NewRouteTable()
	app.Server = lyn.NewServerRegistry()

	app.Server.Register("Roster.publish", lyn.ServerFuncMeta{
		Call: func(ctx context.Context, pos []json.RawMessage, _ map[string]json.RawMessage) (any, error) {
			var id string
			if len(pos) > 0 {
				_ = json.Unmarshal(pos[0], &id)
			}
			if id == "fail" {
				return nil, lyn.NewRpcError("cannot publish", http.StatusBadRequest)
			}
			return map[string]any{"published": id}, nil
		},
	})

	app.Server.Register("Roster.emptyErr", lyn.ServerFuncMeta{
		Call: func(ctx context.Context, _ []json.RawMessage, _ map[string]json.RawMessage) (any, error) {
			return nil, lyn.NewRpcError("", http.StatusTeapot)
		},
	})

	// SSR page rendered via lyn.App
	app.Routes.RegisterPage(lyn.PageRoute{
		Component: "HomePage",
		Pattern:   "/",
		Render: func(rc *lyn.RenderContext, _ map[string]string) lyn.Node {
			rc.PageTitle("ShiftGrid Home")
			return lyn.Element("div", []lyn.Attr{
				{Name: "data-pe-id", Value: "c0"},
				{Name: "data-pe-state", Value: `{"dept":"ER","count":3}`},
			},
				lyn.Element("h1", nil, lyn.Text("Welcome to ShiftGrid")),
				lyn.Element("a", []lyn.Attr{{Name: "href", Value: "/coverage?view=coverage"}, {Name: "class", Value: "nav-link primary"}}, lyn.Text("Coverage")),
				lyn.Element("button", []lyn.Attr{
					{Name: "id", Value: "er-btn"},
					{Name: "type", Value: "button"},
					{Name: "data-lyn-url", Value: "?dept=ER"},
					{Name: "data-lyn-title", Value: "ShiftGrid - ER"},
				}, lyn.Text("ER")),
				lyn.Element("button", []lyn.Attr{
					{Name: "id", Value: "forecast-btn"},
					{Name: "type", Value: "button"},
					{Name: "data-lyn-fetch", Value: "/api/roster/forecast"},
					{Name: "data-lyn-target", Value: "#forecast-box"},
				}, lyn.Text("Load Forecast")),
				lyn.Element("div", []lyn.Attr{{Name: "id", Value: "forecast-box"}}, lyn.Text("pending")),
				lyn.Element("button", []lyn.Attr{
					{Name: "id", Value: "pub-btn"},
					{Name: "type", Value: "button"},
					{Name: "data-lyn-rpc", Value: "Roster.publish"},
					{Name: "data-lyn-args", Value: `["2026-12-14"]`},
				}, lyn.Text("Publish Week")),
				lyn.Element("input", []lyn.Attr{
					{Name: "type", Value: "search"},
					{Name: "name", Value: "q"},
					{Name: "data-lyn-query", Value: "q"},
				}),
				lyn.Element("textarea", []lyn.Attr{{Name: "id", Value: "notes"}, {Name: "name", Value: "notes"}}, lyn.Text("init")),
				lyn.Element("div", []lyn.Attr{{Name: "role", Value: "dialog"}, {Name: "data-kind", Value: "modal,overlay"}}, lyn.Text("Shift Modal")),
			)
		},
	})

	app.Routes.RegisterPage(lyn.PageRoute{
		Component: "CoveragePage",
		Pattern:   "/coverage",
		Render: func(rc *lyn.RenderContext, _ map[string]string) lyn.Node {
			rc.PageTitle("Coverage Board")
			return lyn.Element("main", nil,
				lyn.Element("h2", nil, lyn.Text("Coverage Overview")),
				lyn.Element("ul", []lyn.Attr{{Name: "id", Value: "lanes"}},
					lyn.Element("li", []lyn.Attr{{Name: "id", Value: "lane-a"}, {Name: "class", Value: "lane"}},
						lyn.Element("div", []lyn.Attr{{Name: "id", Value: "card-1"}, {Name: "data-drag-id", Value: "shift-42"}, {Name: "draggable", Value: "true"}}, lyn.Text("Night Nurse")),
					),
					lyn.Element("li", []lyn.Attr{{Name: "id", Value: "lane-b"}, {Name: "class", Value: "lane"}, {Name: "data-lyn-rpc", Value: "Roster.publish"}}, lyn.Text("Assigned")),
				),
				lyn.Element("a", []lyn.Attr{{Name: "href", Value: "/"}}, lyn.Text("Back Home")),
			)
		},
	})

	mux := http.NewServeMux()
	mux.HandleFunc("/api/live-data", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"live":true}`))
	})
	mux.HandleFunc("/api/fail", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("boom"))
	})
	mux.HandleFunc("/redirect-start", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/coverage", http.StatusFound)
	})
	mux.HandleFunc("/redirect-loop", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/redirect-loop", http.StatusFound)
	})
	mux.HandleFunc("/forms", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<!DOCTYPE html><!-- comment --><?xml version="1.0"?>
<html><head><title>Forms &amp; Edge Cases</title><style>.x > .y { color: red; }</style></head>
<body>
<script>if (a < b && c > d) console.log("hidden-script-text");</script>
<div data-pe-id="empty-island"></div>
<p>Plain &lt;text&gt; < stray</p>
<br/><img src=/a.png alt=unquoted disabled>
<form action="/search" method="GET">
  <input id="q-in" name="q" value="abc" />
  <input id="cb" type="checkbox" name="active" value="yes" />
  <input id="rd" type="radio" name="tier" value="pro" checked />
  <textarea name="bio">hello</textarea>
  <select name="dept" value="ICU"></select>
  <button id="go-get" type="submit">Search Now</button>
</form>
<form action="/submit-post" method="POST">
  <input name="title" value="New Shift" />
  <button id="go-post">Post Form</button>
</form>
<form action="/submit-fail" method="POST">
  <button id="go-post-fail">Post Fail</button>
</form>
<form action="/submit-html" method="POST">
  <button id="go-post-html">Post HTML</button>
</form>
<form method="GET">
  <input name="self" value="1" />
  <button id="go-self-get" type="submit">Self Submit</button>
</form>
<button id="data-href-btn" type="button" data-lyn-href="/fragment">Go Fragment</button>
<button id="live-fetch-btn" type="button" data-lyn-fetch="/api/live-data" data-lyn-target="#out">Live Fetch</button>
<button id="fail-fetch-btn" type="button" data-lyn-fetch="/api/fail">Fail Fetch</button>
<button id="mock-fail-fetch-btn" type="button" data-lyn-fetch="/api/mock-err">Mock Fail Fetch</button>
<button id="live-rpc-btn" type="button" data-lyn-rpc="Roster.publish" data-lyn-args='["live-week"]'>Live RPC</button>
<button id="live-rpc-fail-btn" type="button" data-lyn-rpc="Roster.publish" data-lyn-args='["fail"]'>Live RPC Fail</button>
<button id="live-rpc-empty-err-btn" type="button" data-lyn-rpc="Roster.emptyErr">Live RPC Empty Err</button>
<button id="mock-rpc-fail-btn" type="button" data-lyn-rpc="Mock.fail">Mock RPC Fail</button>
<button id="mock-rpc-def-fail-btn" type="button" data-lyn-rpc="Mock.defFail">Mock RPC Def Fail</button>
<div id="out">initial</div>
<div id="no-drag" draggable="false">Locked</div>
<div class="plain-src">Plain Card</div>
<div id="id-src">ID Card</div>
<div id="drop-zone"><div id="drop-child">Child</div></div>
</body></html>`))
	})
	mux.HandleFunc("/search", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><head><title>Search</title></head><body><p>Query=` + r.URL.RawQuery + `</p></body></html>`))
	})
	mux.HandleFunc("/submit-post", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/coverage", http.StatusSeeOther)
	})
	mux.HandleFunc("/submit-fail", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`<html><body>Bad form</body></html>`))
	})
	mux.HandleFunc("/submit-html", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><head><title>Submitted</title></head><body>Form Saved</body></html>`))
	})
	mux.HandleFunc("/fragment", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<div>Fragment Body Only</div>`))
	})
	mux.HandleFunc("/bad-island", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<html><body><div data-pe-id="broken" data-pe-state='{bad-json}'>oops</div></body></html>`))
	})
	mux.HandleFunc("/malformed-html", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<div>ok</div><!-- unclosed`))
	})
	mux.HandleFunc("/malformed-doc", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<!DOCTYPE unclosed`))
	})
	mux.HandleFunc("/malformed-close", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<div>hi</div`))
	})
	mux.HandleFunc("/malformed-script", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<div>hi</div><script>unclosed`))
	})
	mux.HandleFunc("/malformed-attr", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<div a="1" b`))
	})
	mux.HandleFunc("/malformed-quote", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<div a="unclosed`))
	})
	mux.HandleFunc("/malformed-space", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<div `))
	})
	mux.HandleFunc("/broken-500", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`<html><body>Server Error</body></html>`))
	})
	mux.Handle("/", app)
	return mux
}

func TestBrowserSessionFullWorkflow(t *testing.T) {
	c := lyntest.New(t, buildBrowserTestHandler())

	// Inspect BodyText before Run()
	pre := c.Browser("")
	if pre.BodyText() != "" {
		t.Fatalf("expected empty BodyText before Run(), got %q", pre.BodyText())
	}

	sess := c.Browser("/", "/coverage", "/").
		MockFetch("/api/roster/forecast", `{"slots":12}`, "", 0).
		MockRPC("Roster.publish", map[string]any{"okWeek": "2026-12-14"}, true, "").
		Wait(-5).
		Wait(1).
		AssertTitle("ShiftGrid Home").
		AssertSee("Welcome to ShiftGrid").
		AssertDontSee("Coverage Overview").
		AssertExists(`[role="dialog"]`).
		AssertExists(`[data-kind="modal,overlay"]`).
		AssertExists(`div[data-pe-id^="c"]`).
		AssertExists(`a[href$="coverage"]`).
		AssertExists(`a[href*="view="]`).
		AssertExists(`a.nav-link.primary, button#er-btn`).
		AssertExists(`body > lyn-slot`).
		AssertExists(`body button#er-btn`).
		AssertExists(`*`).
		ClickText("ER").
		AssertURLContains("dept=ER").
		AssertTitle("ShiftGrid - ER").
		Type(`input[type="search"]`, "Elena").
		AssertURLContains("q=Elena").
		Type(`input[type="search"]`, "").
		Type("#notes", "Updated memo").
		AssertText("#notes", "Updated memo").
		Click("#forecast-btn").
		AssertText("#forecast-box", `{"slots":12}`).
		Click("#pub-btn").
		ClickText("Coverage").
		AssertURLContains("/coverage").
		AssertTitle("Coverage Board").
		AssertSee("Coverage Overview").
		DragAndDrop("#card-1", "#lane-b").
		AssertExists(`#lane-b > #card-1`).
		AssertExists(`#lane-b[data-dropped="shift-42"]`).
		Back().
		AssertURLContains("dept=ER").
		Navigate("/coverage").
		AssertTitle("Coverage Board").
		ClickText("Back Home", "a").
		AssertTitle("ShiftGrid Home").
		AssertNoErrors().
		Run()

	if sess.URL() != "/" || sess.Title() != "ShiftGrid Home" {
		t.Fatalf("unexpected final URL/Title: %q %q", sess.URL(), sess.Title())
	}
	if len(sess.Errors()) != 0 {
		t.Fatalf("expected 0 errors, got %v", sess.Errors())
	}
	islands := sess.IslandStates()
	if islands["c0"]["dept"] != "ER" {
		t.Fatalf("expected hydrated island state c0.dept=ER, got %+v", islands)
	}
	if sess.LastFetchBody() != `{"slots":12}` {
		t.Fatalf("unexpected LastFetchBody: %q", sess.LastFetchBody())
	}
	if m, ok := sess.LastRPCResult().(map[string]any); !ok || m["okWeek"] != "2026-12-14" {
		t.Fatalf("unexpected LastRPCResult: %#v", sess.LastRPCResult())
	}
}

func TestBrowserSessionFormsFetchesRPCsAndEdgeCases(t *testing.T) {
	c := lyntest.New(t, buildBrowserTestHandler())

	// Forms, checkboxes/radios, GET submit, POST redirect/HTML/400, live fetch/RPC, mocked fetch/RPC errors, drag fallbacks
	sess := c.Browser("/forms").
		MockFetch("/api/mock-err", "denied", "text/plain", http.StatusForbidden).
		MockRPC("Mock.fail", nil, false, "custom rpc failure").
		MockRPC("Mock.defFail", nil, false, "").
		AssertTitle("Forms & Edge Cases").
		AssertSee("Plain <text>").
		AssertDontSee("hidden-script-text").
		Click("#cb").
		Click("#rd").
		Click("#cb").
		Click("#cb").
		Click("#live-fetch-btn").
		AssertText("#out", `{"live":true}`).
		Click("#live-rpc-btn").
		DragAndDrop("#id-src", "#drop-zone").
		AssertExists(`#drop-zone[data-dropped="id-src"]`).
		DragAndDrop(".plain-src", "#drop-zone").
		AssertExists(`#drop-zone[data-dropped="Plain Card"]`).
		DragAndDrop("#drop-zone", "#drop-child").
		Click("#go-self-get").
		AssertURLContains("/forms?self=1").
		Back().
		ClickText("Search Now", "button").
		AssertURLContains("/search?").
		AssertSee("active=yes").
		AssertSee("bio=hello").
		AssertSee("dept=ICU").
		Back().
		Click("#go-post").
		AssertURLContains("/coverage").
		Back().
		Click("#go-post-html").
		AssertTitle("Submitted").
		AssertSee("Form Saved").
		Back().
		Click("#data-href-btn").
		AssertSee("Fragment Body Only").
		Back().
		Click("#go-post-fail").
		Back().
		Click("#fail-fetch-btn").
		Click("#mock-fail-fetch-btn").
		Click("#live-rpc-fail-btn").
		Click("#live-rpc-empty-err-btn").
		Click("#mock-rpc-fail-btn").
		Click("#mock-rpc-def-fail-btn").
		Run()

	errs := sess.Errors()
	if len(errs) != 7 {
		t.Fatalf("expected 7 recorded errors, got %d: %v", len(errs), errs)
	}
	if m, ok := sess.LastRPCResult().(map[string]any); !ok || m["published"] != "live-week" {
		t.Fatalf("expected live RPC result published=live-week, got %#v", sess.LastRPCResult())
	}

	// Start path redirect & mocked page navigation
	c.Browser("/redirect-start").
		AssertURLContains("/coverage").
		AssertTitle("Coverage Board").
		AssertNoErrors().
		Run()

	c.Browser("/mocked-page").
		MockFetch("/mocked-page", `<html><head><title>Mocked</title></head><body>Mock Page</body></html>`, "text/html", 200).
		AssertTitle("Mocked").
		AssertSee("Mock Page").
		AssertNoErrors().
		Run()

	// Redirect loop -> recorded as 508 error
	loopSess := c.Browser("/redirect-loop").Run()
	if len(loopSess.Errors()) == 0 || !strings.Contains(loopSess.Errors()[0], "508") {
		t.Fatalf("expected 508 redirect loop error, got %v", loopSess.Errors())
	}

	// Malformed island state JSON -> recorded error
	badIsland := c.Browser("/bad-island").Run()
	if len(badIsland.Errors()) == 0 || !strings.Contains(badIsland.Errors()[0], "data-pe-state") {
		t.Fatalf("expected data-pe-state error, got %v", badIsland.Errors())
	}

	// Malformed HTML edge cases never panic
	for _, p := range []string{"/malformed-html", "/malformed-doc", "/malformed-close", "/malformed-script", "/malformed-attr", "/malformed-quote", "/malformed-space"} {
		c.Browser(p).Run()
	}

	// Substring ClickText match + selector non-matching branches (id mismatch, class mismatch, attr op mismatches, child/descendant mismatches)
	c.Browser("/").
		ClickText("Forecast").
		AssertExists(`div[data-pe-id='c0']`).
		Run()
}

func TestBrowserSessionFailurePaths(t *testing.T) {
	h := buildBrowserTestHandler()

	expectFatal(t, "Back empty history", func(tb *mockTB) {
		lyntest.New(tb, h).Browser("/").Back().Run()
	})
	expectFatal(t, "Click missing element", func(tb *mockTB) {
		lyntest.New(tb, h).Browser("/").Click("#does-not-exist").Run()
	})
	expectFatal(t, "ClickText missing element", func(tb *mockTB) {
		lyntest.New(tb, h).Browser("/").ClickText("No Such Button").Run()
	})
	expectFatal(t, "Type missing element", func(tb *mockTB) {
		lyntest.New(tb, h).Browser("/").Type("#no-input", "abc").Run()
	})
	expectFatal(t, "DragAndDrop missing source", func(tb *mockTB) {
		lyntest.New(tb, h).Browser("/forms").DragAndDrop("#missing", "#drop-zone").Run()
	})
	expectFatal(t, "DragAndDrop missing target", func(tb *mockTB) {
		lyntest.New(tb, h).Browser("/forms").DragAndDrop(".plain-src", "#missing").Run()
	})
	expectFatal(t, "DragAndDrop non-draggable", func(tb *mockTB) {
		lyntest.New(tb, h).Browser("/forms").DragAndDrop("#no-drag", "#drop-zone").Run()
	})
	expectFatal(t, "AssertExists missing", func(tb *mockTB) {
		lyntest.New(tb, h).Browser("/").AssertExists("div > span.missing").Run()
	})
	expectFatal(t, "AssertExists direct child parent mismatch", func(tb *mockTB) {
		lyntest.New(tb, h).Browser("/").AssertExists("span > h1").Run()
	})
	expectFatal(t, "AssertExists exact attr mismatch", func(tb *mockTB) {
		lyntest.New(tb, h).Browser("/").AssertExists(`div[role="alert"]`).Run()
	})
	expectFatal(t, "AssertExists trailing combinator", func(tb *mockTB) {
		lyntest.New(tb, h).Browser("/").AssertExists("span > ").Run()
	})
	expectFatal(t, "AssertExists descendant mismatch", func(tb *mockTB) {
		lyntest.New(tb, h).Browser("/").AssertExists("footer button").Run()
	})
	expectFatal(t, "AssertExists attr mismatches", func(tb *mockTB) {
		lyntest.New(tb, h).Browser("/").AssertExists(`a[href^="https"]`).Run()
	})
	expectFatal(t, "AssertExists attr suffix mismatch", func(tb *mockTB) {
		lyntest.New(tb, h).Browser("/").AssertExists(`a[href$=".pdf"]`).Run()
	})
	expectFatal(t, "AssertExists attr contains mismatch", func(tb *mockTB) {
		lyntest.New(tb, h).Browser("/").AssertExists(`a[href*="nope"]`).Run()
	})
	expectFatal(t, "AssertExists empty selector", func(tb *mockTB) {
		lyntest.New(tb, h).Browser("/").AssertExists("   ").Run()
	})
	expectFatal(t, "AssertText missing element", func(tb *mockTB) {
		lyntest.New(tb, h).Browser("/").AssertText("#missing", "x").Run()
	})
	expectFatal(t, "AssertText mismatch", func(tb *mockTB) {
		lyntest.New(tb, h).Browser("/").AssertText("h1", "Wrong Heading").Run()
	})
	expectFatal(t, "AssertSee mismatch", func(tb *mockTB) {
		lyntest.New(tb, h).Browser("/").AssertSee("Definitely Absent").Run()
	})
	expectFatal(t, "AssertDontSee unexpected", func(tb *mockTB) {
		lyntest.New(tb, h).Browser("/").AssertDontSee("ShiftGrid").Run()
	})
	expectFatal(t, "AssertTitle mismatch", func(tb *mockTB) {
		lyntest.New(tb, h).Browser("/").AssertTitle("Other Title").Run()
	})
	expectFatal(t, "AssertURLContains mismatch", func(tb *mockTB) {
		lyntest.New(tb, h).Browser("/").AssertURLContains("missing=1").Run()
	})
	expectFatal(t, "AssertNoErrors in-step on 500", func(tb *mockTB) {
		lyntest.New(tb, h).Browser("/broken-500").AssertNoErrors().Run()
	})
	expectFatal(t, "AssertNoErrors post-step on later error", func(tb *mockTB) {
		lyntest.New(tb, h).Browser("/forms").AssertNoErrors().Click("#fail-fetch-btn").Run()
	})
}
