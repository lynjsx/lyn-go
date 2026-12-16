package lyn_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/lyn-framework/lyn-go/lyn"
)

func TestHTMLAndIslandRendering(t *testing.T) {
	rc := lyn.NewRenderContext(context.Background())
	island := rc.BeginIsland("app.Counter")
	count := lyn.RenderState(island, "count", 3)
	island.Capture(map[string]any{"step": 2})

	node := island.FinishIsland(
		lyn.Element("div", []lyn.Attr{
			{Name: "class", Value: map[string]bool{"card": true, "hidden": false}},
			{Name: "disabled", Value: true},
		},
			lyn.Text("<script>alert(1)</script>"),
			island.ReactiveText(0, count),
		),
	)
	out := lyn.Render(node)

	for _, want := range []string{
		`data-pe-id="pe-`,
		`data-pe-comp="app.Counter"`,
		`class="card"`,
		` disabled>`,
		`&lt;script&gt;alert(1)&lt;/script&gt;`,
		`<!--pe:t:0-->3<!--/pe:t:0-->`,
		`<script type="application/json" data-pe-state="pe-`,
		`"count":3`,
		`"step":2`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("rendered HTML missing %q:\n%s", want, out)
		}
	}
}

func TestRPCProtocolSecuritySingleAndBatch(t *testing.T) {
	srv := lyn.NewServerRegistry()
	srv.Register("demo.Add", lyn.ServerFuncMeta{
		Params: []lyn.ParamMeta{{Name: "a", Type: "int"}, {Name: "b", Type: "int"}},
		Call: func(_ context.Context, pos []json.RawMessage, named map[string]json.RawMessage) (any, error) {
			if err := lyn.CheckExactArgs(pos, named, "a", "b"); err != nil {
				return nil, err
			}
			var a, b int
			if err := lyn.DecodeArg(pos, named, 0, "a", &a); err != nil {
				return nil, err
			}
			if err := lyn.DecodeArg(pos, named, 1, "b", &b); err != nil {
				return nil, err
			}
			return a + b, nil
		},
	})
	srv.Register("demo.Fail", lyn.ServerFuncMeta{
		Call: func(_ context.Context, _ []json.RawMessage, _ map[string]json.RawMessage) (any, error) {
			return nil, lyn.NewRpcError("not allowed", http.StatusUnprocessableEntity, map[string]any{"field": "x"})
		},
	})

	doReq := func(method, ct, rpcHdr, sfs, origin, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://example.test/_lyn/rpc", strings.NewReader(body))
		r.Host = "example.test"
		if ct != "" {
			r.Header.Set("Content-Type", ct)
		}
		if rpcHdr != "" {
			r.Header.Set("X-Lyn-Rpc", rpcHdr)
		}
		if sfs != "" {
			r.Header.Set("Sec-Fetch-Site", sfs)
		}
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		w := httptest.NewRecorder()
		srv.HandleHTTP(w, r)
		return w
	}

	// Security checks
	if w := doReq("GET", "application/json", "1", "", "", ""); w.Code != 405 {
		t.Errorf("expected 405 for GET, got %d", w.Code)
	}
	if w := doReq("POST", "text/plain", "1", "", "", `{}`); w.Code != 415 {
		t.Errorf("expected 415 for text/plain, got %d", w.Code)
	}
	if w := doReq("POST", "application/json", "", "", "", `{}`); w.Code != 403 {
		t.Errorf("expected 403 without X-Lyn-Rpc, got %d", w.Code)
	}
	if w := doReq("POST", "application/json", "1", "cross-site", "", `{}`); w.Code != 403 {
		t.Errorf("expected 403 for cross-site Sec-Fetch-Site, got %d", w.Code)
	}
	if w := doReq("POST", "application/json", "1", "same-origin", "https://evil.test", `{}`); w.Code != 403 {
		t.Errorf("expected 403 for mismatched Origin, got %d", w.Code)
	}

	// Single positional call
	w := doReq("POST", "application/json", "1", "same-origin", "http://example.test", `{"fn":"demo.Add","args":[4,7]}`)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"result":11`) {
		t.Fatalf("expected result 11, got %d %s", w.Code, w.Body.String())
	}

	// Single named call
	w = doReq("POST", "application/json", "1", "", "", `{"fn":"demo.Add","args":{"a":10,"b":5}}`)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"result":15`) {
		t.Fatalf("expected named result 15, got %d %s", w.Code, w.Body.String())
	}

	// Batch call with ok + RpcError
	w = doReq("POST", "application/json", "1", "", "", `{"batch":[{"fn":"demo.Add","args":[2,3]},{"fn":"demo.Fail","args":[]}]}`)
	if w.Code != 200 {
		t.Fatalf("expected 200 for batch, got %d %s", w.Code, w.Body.String())
	}
	var resp struct {
		OK      bool             `json:"ok"`
		Results []map[string]any `json:"results"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || !resp.OK || len(resp.Results) != 2 {
		t.Fatalf("unexpected batch response: %s", w.Body.String())
	}
	if resp.Results[0]["result"].(float64) != 5 || resp.Results[1]["status"].(float64) != 422 {
		t.Fatalf("unexpected batch items: %+v", resp.Results)
	}
}

func TestRoutingLayoutsSPAAndConcurrency(t *testing.T) {
	rt := lyn.NewRouteTable()
	comps := lyn.NewComponentRegistry()
	comps.Register("pages.Layout", `window.__lyn&&window.__lyn.register("pages.Layout",{});`, "")

	rt.RegisterLayout("pages.Layout", func(rc *lyn.RenderContext, children lyn.Node) lyn.Node {
		rc.PageTitle("Default Title")
		isl := rc.BeginIsland("pages.Layout")
		return isl.FinishIsland(lyn.Element("div", nil, children))
	})
	rt.RegisterPage(lyn.PageRoute{
		Component: "pages.Static",
		Pattern:   "/static",
		Render: func(rc *lyn.RenderContext, _ map[string]string) lyn.Node {
			rc.PageTitle("Static")
			return lyn.Element("p", nil, lyn.Text("No JS"))
		},
	})
	rt.RegisterPage(lyn.PageRoute{
		Component: "pages.Show",
		Pattern:   "/items/{id}",
		Layouts:   []string{"pages.Layout"},
		Render: func(rc *lyn.RenderContext, params map[string]string) lyn.Node {
			if params["id"] == "old" {
				rc.PageRedirect("/items/new")
			}
			if params["id"] == "missing" {
				rc.PageNotFound()
			}
			rc.PageTitle("Item " + params["id"])
			return lyn.Element("h1", nil, lyn.Text(params["id"]))
		},
	})
	rt.RegisterNotFound(lyn.PageRoute{
		Component: "pages.NotFound",
		Render: func(rc *lyn.RenderContext, _ map[string]string) lyn.Node {
			return lyn.Element("h1", nil, lyn.Text("404 "+rc.PagePath()))
		},
	})

	app := &lyn.App{
		Routes:     rt,
		Server:     lyn.NewServerRegistry(),
		Components: comps,
		Contexts:   lyn.NewContextRegistry(),
		SPA:        false,
	}

	// Static SSR page with SPA=false ships ZERO script tags!
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest("GET", "/static", nil))
	if rec.Code != 200 || strings.Contains(rec.Body.String(), "<script") {
		t.Errorf("static page should ship zero JS scripts, got %d:\n%s", rec.Code, rec.Body.String())
	}

	// Layout + page title precedence (page overrides layout default) + <lyn-slot>
	app.SPA = true
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest("GET", "/items/42", nil))
	body := rec.Body.String()
	if rec.Code != 200 || !strings.Contains(body, "<title>Item 42</title>") || !strings.Contains(body, `<lyn-slot data-pe-slot="pages.Layout">`) {
		t.Errorf("unexpected layout render: %d\n%s", rec.Code, body)
	}
	if rec.Header().Get("Vary") != "X-Lyn-Navigate" {
		t.Errorf("expected Vary: X-Lyn-Navigate")
	}

	// Redirect & NotFound
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest("GET", "/items/old", nil))
	if rec.Code != 302 || rec.Header().Get("Location") != "/items/new" {
		t.Errorf("expected 302 redirect, got %d %s", rec.Code, rec.Header().Get("Location"))
	}
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest("GET", "/items/missing", nil))
	if rec.Code != 404 || !strings.Contains(rec.Body.String(), "404 /items/missing") {
		t.Errorf("expected 404 NotFound, got %d %s", rec.Code, rec.Body.String())
	}

	// Runtime JS asset serving
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest("GET", "/_lyn/lyn.js", nil))
	if rec.Code != 200 || !bytes.Contains(rec.Body.Bytes(), []byte("__lyn")) {
		t.Errorf("expected embedded lyn.js, got %d", rec.Code)
	}

	// Concurrent requests race test
	var wg sync.WaitGroup
	for i := 0; i < 30; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w := httptest.NewRecorder()
			app.ServeHTTP(w, httptest.NewRequest("GET", "/items/concurrent", nil))
			if w.Code != 200 || !strings.Contains(w.Body.String(), "Item concurrent") {
				t.Errorf("concurrent render mismatch: %d", w.Code)
			}
		}()
	}
	wg.Wait()
}

func TestContextPolicies(t *testing.T) {
	reg := lyn.NewContextRegistry()
	reg.SetStrict(true)
	reg.Define("secret", func(context.Context) any { return "shh" }, lyn.ContextPolicy{ServerOnly: true})
	reg.Define("admin", func(context.Context) any { return true }, lyn.ContextPolicy{Allow: []string{"app/admin/*"}})

	store := lyn.NewContextStore(context.Background(), reg)
	if v := store.Use("admin", false, "app/admin/Panel"); v != true {
		t.Fatalf("expected allowed admin context, got %v", v)
	}

	// ServerOnly should panic with 403 RpcError
	func() {
		defer func() {
			r := recover()
			rpcErr, ok := r.(*lyn.RpcError)
			if !ok || rpcErr.Status != 403 {
				t.Fatalf("expected 403 RpcError for serverOnly, got %v", r)
			}
		}()
		store.Use("secret", "", "app/ui/Page")
	}()

	// Strict mode typo suggestion
	func() {
		defer func() {
			r := recover()
			rpcErr, ok := r.(*lyn.RpcError)
			if !ok || !strings.Contains(rpcErr.Message, `Did you mean "admin"?`) {
				t.Fatalf("expected strict mode typo suggestion, got %v", r)
			}
		}()
		store.Use("admn", nil, "app/ui/Page")
	}()
}
