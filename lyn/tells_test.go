package lyn_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/lyn"
)

// fromHere makes r a request of a browser on this computer.
func fromHere(r *http.Request) *http.Request {
	r.RemoteAddr, r.Host = "127.0.0.1:50000", "localhost:8000"
	return r
}

// logged returns what do writes to the log.
func logged(t *testing.T, do func()) string {
	t.Helper()
	var buf bytes.Buffer
	log.SetOutput(&buf)
	defer log.SetOutput(os.Stderr)
	do()
	return buf.String()
}

const (
	secretDetail = "dial postgres://shop:hunter2pass@db.internal/shop: refused"
	masked       = "dial postgres://••••••••@db.internal/shop: refused"
)

// The details of an error go to a visitor at this computer only, without passwords; the log always has them. An error
// that is meant for visitors is the same for everybody.
func TestErrorDetailsAreForTheDevelopersBrowser(t *testing.T) {
	broken := errors.New(secretDetail)
	refuse := broken
	app, rt, reg := newBaselineApp(t)
	app.Enforcer = enforcerFunc(func() error { return refuse })
	reg.Register("shop.Broken", lyn.ServerFuncMeta{Call: func(context.Context, []json.RawMessage, map[string]json.RawMessage) (any, error) {
		return nil, broken
	}})
	rt.RegisterEndpoint(lyn.EndpointRoute{Name: "api.Broken", Method: "GET", Pattern: "/api/broken",
		Handle: func(context.Context, map[string]string, url.Values, []byte) (any, error) { return nil, broken }})
	rt.RegisterPage(lyn.PageRoute{Component: "p.Guarded", Pattern: "/guarded", Auth: &lyn.AuthMeta{Required: true},
		Render: func(*lyn.RenderContext, map[string]string) lyn.Node { return nil }})
	rt.RegisterPage(lyn.PageRoute{Component: "p.Panics", Pattern: "/panics",
		Render: func(*lyn.RenderContext, map[string]string) lyn.Node { panic(broken) }})

	ask := func(path, accept string, change func(*http.Request)) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", path, nil)
		if path == "/_lyn/rpc" {
			r = httptest.NewRequest("POST", path, strings.NewReader(`{"fn":"shop.Broken","args":[]}`))
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("X-Lyn-Rpc", "1")
		}
		r.Header.Set("Accept", accept)
		change(fromHere(r))
		w := httptest.NewRecorder()
		app.ServeHTTP(w, r)
		return w
	}
	here := func(*http.Request) {}
	elsewhere := map[string]func(*http.Request){
		"another computer": func(r *http.Request) { r.RemoteAddr = "192.0.2.7:4000" },
		"a tunnel":         func(r *http.Request) { r.Header.Set("X-Forwarded-For", "192.0.2.7") },
		"a foreign host":   func(r *http.Request) { r.Host = "shop.example" },
	}
	for _, c := range []struct{ path, accept string }{
		{"/_lyn/rpc", "application/json"}, {"/api/broken", "application/json"},
		{"/guarded", "text/html"}, {"/guarded", "application/json"},
	} {
		name := c.path + " " + c.accept
		app.SetHot(true)
		var w *httptest.ResponseRecorder
		out := logged(t, func() { w = ask(c.path, c.accept, here) })
		if w.Code != 500 || !strings.Contains(w.Body.String(), masked) || strings.Count(out, masked) != 1 {
			t.Errorf("%s: the developer got %d %s\nlog: %s", name, w.Code, w.Body, out)
		}
		for who, change := range elsewhere {
			out = logged(t, func() { w = ask(c.path, c.accept, change) })
			if w.Code != 500 || strings.Contains(w.Body.String(), "db.internal") || strings.Count(out, masked) != 1 {
				t.Errorf("%s: %s got %d %s\nlog: %s", name, who, w.Code, w.Body, out)
			}
			if c.accept == "text/html" && !strings.Contains(w.Body.String(), "in the terminal of the development server") {
				t.Errorf("%s: %s isn't told where the details are: %s", name, who, w.Body)
			}
		}
		t.Setenv("APP_ENV", "production")
		out = logged(t, func() { w = ask(c.path, c.accept, here) })
		if body := w.Body.String(); w.Code != 500 || strings.Contains(body, "db.internal") || strings.Contains(body, "terminal") || strings.Count(out, masked) != 1 {
			t.Errorf("%s: production answered %d %s\nlog: %s", name, w.Code, body, out)
		}
		t.Setenv("APP_ENV", "test")
	}

	// A panic: the page is OnPanic's, the log is the app's
	refuse = nil
	shown := ""
	app.OnPanic = func(w http.ResponseWriter, _ *http.Request, v any) { shown = fmt.Sprint(v); w.WriteHeader(500) }
	if out := logged(t, func() { ask("/panics", "text/html", here) }); shown != secretDetail || strings.Count(out, masked) != 1 || !strings.Contains(out, "tells_test.go") {
		t.Errorf("a panic in the log: %s (shown: %q)", out, shown)
	}
	app.OnPanic = nil
	for accept, want := range map[string]string{"text/html": "in the terminal", "application/json": `{"error":"Internal server error"}`} {
		var w *httptest.ResponseRecorder
		out := logged(t, func() { w = ask("/panics", accept, here) })
		if w.Code != 500 || !strings.Contains(w.Body.String(), want) || strings.Contains(w.Body.String(), "db.internal") || strings.Count(out, "db.internal") != 1 {
			t.Errorf("a panic without a page of its own: %d %s\nlog: %s", w.Code, w.Body, out)
		}
	}

	// Meant for visitors: the same for everybody, and nothing in the log
	refuse = lyn.NewRpcError("Closed on Sundays", http.StatusForbidden)
	broken = refuse
	for _, path := range []string{"/_lyn/rpc", "/api/broken", "/guarded"} {
		for who, change := range elsewhere {
			var w *httptest.ResponseRecorder
			out := logged(t, func() { w = ask(path, "text/html", change) })
			if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "Closed on Sundays") || out != "" {
				t.Errorf("%s: %s got %d %s\nlog: %s", path, who, w.Code, w.Body, out)
			}
		}
	}
}
