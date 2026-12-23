package lyn_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/lynjsx/lyn-go/lyn"
)

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("read failed") }

func TestResponsesAndDefaultRouteRegistration(t *testing.T) {
	origRoutes := lyn.DefaultRoutes
	lyn.DefaultRoutes = lyn.NewRouteTable()
	t.Cleanup(func() { lyn.DefaultRoutes = origRoutes })

	// Empty route table Version
	if v := lyn.DefaultRoutes.Version(); v != "000000000000" {
		t.Fatalf("empty Version() = %q", v)
	}

	// Response builders
	jr := lyn.JSONResponse(http.StatusCreated, map[string]int{"id": 1})
	if jr.Status != http.StatusCreated || !strings.Contains(jr.Headers.Get("Content-Type"), "application/json") || string(jr.Body) != `{"id":1}` {
		t.Fatalf("JSONResponse mismatch: %+v", jr)
	}
	tr := lyn.TextResponse(http.StatusAccepted, "hello")
	if tr.Status != http.StatusAccepted || !strings.Contains(tr.Headers.Get("Content-Type"), "text/plain") || string(tr.Body) != "hello" {
		t.Fatalf("TextResponse mismatch: %+v", tr)
	}
	ncr := lyn.NoContentResponse()
	if ncr.Status != http.StatusNoContent || len(ncr.Body) != 0 {
		t.Fatalf("NoContentResponse mismatch: %+v", ncr)
	}

	// Package-level RegisterLayout / RegisterPage / RegisterNotFound / RegisterEndpoint
	lyn.RegisterLayout("MainLayout", func(_ *lyn.RenderContext, ch lyn.Node) lyn.Node {
		return lyn.Element("div", nil, ch)
	})
	lyn.RegisterPage(lyn.PageRoute{
		Component: "pages.Home",
		Pattern:   "", // exercises normalizePattern("") -> "/"
		Render:    func(_ *lyn.RenderContext, _ map[string]string) lyn.Node { return lyn.Text("home") },
	})
	lyn.RegisterPage(lyn.PageRoute{
		Component: "pages.Beta",
		Pattern:   "beta/", // exercises no leading slash + trailing slash
		Render:    func(_ *lyn.RenderContext, _ map[string]string) lyn.Node { return lyn.Text("beta") },
	})
	lyn.RegisterPage(lyn.PageRoute{
		Component: "pages.Alpha",
		Pattern:   "/alpha",
		Render:    func(_ *lyn.RenderContext, _ map[string]string) lyn.Node { return lyn.Text("alpha") },
	})
	lyn.RegisterNotFound(lyn.PageRoute{
		Component: "pages.NF",
		Render:    func(_ *lyn.RenderContext, _ map[string]string) lyn.Node { return lyn.Text("custom 404") },
	})
	lyn.RegisterEndpoint(lyn.EndpointRoute{
		Name:    "api.PostItem",
		Method:  "post",
		Pattern: "/api/items/{id}",
	})
	lyn.RegisterEndpoint(lyn.EndpointRoute{
		Name:    "api.GetItem",
		Method:  "", // defaults to GET
		Pattern: "/api/items/{id}",
	})
	lyn.RegisterEndpoint(lyn.EndpointRoute{
		Name:    "api.GetStatic",
		Method:  "GET",
		Pattern: "/api/items/special",
	})
	lyn.RegisterEndpoint(lyn.EndpointRoute{
		Name:    "api.GetOther",
		Method:  "GET",
		Pattern: "/api/alpha/special",
	})

	if len(lyn.DefaultRoutes.Pages()) != 3 {
		t.Fatalf("Pages() count = %d, want 3", len(lyn.DefaultRoutes.Pages()))
	}
	eps := lyn.DefaultRoutes.Endpoints()
	if len(eps) != 4 {
		t.Fatalf("Endpoints() count = %d, want 4", len(eps))
	}
	if v := lyn.DefaultRoutes.Version(); v == "000000000000" || len(v) != 12 {
		t.Fatalf("Version() = %q", v)
	}

	// Verify static endpoint beats param endpoint, and unmatched method returns allowed list
	ep, params, allowed := lyn.DefaultRoutes.MatchEndpoint("GET", "/api/items/special")
	if ep == nil || ep.Name != "api.GetStatic" || len(params) != 0 || len(allowed) != 0 {
		t.Fatalf("MatchEndpoint static failed: ep=%+v params=%v allowed=%v", ep, params, allowed)
	}
	ep, params, allowed = lyn.DefaultRoutes.MatchEndpoint("GET", "/api/items/hello%20world")
	if ep == nil || ep.Name != "api.GetItem" || params["id"] != "hello world" {
		t.Fatalf("MatchEndpoint unescape failed: ep=%+v params=%v", ep, params)
	}
	// Invalid percent-escape falls back to raw segment
	ep, params, _ = lyn.DefaultRoutes.MatchEndpoint("GET", "/api/items/%ZZ")
	if ep == nil || params["id"] != "%ZZ" {
		t.Fatalf("MatchEndpoint invalid percent escape failed: ep=%+v params=%v", ep, params)
	}
	ep, _, allowed = lyn.DefaultRoutes.MatchEndpoint("DELETE", "/api/items/42")
	if ep != nil || len(allowed) != 2 {
		t.Fatalf("MatchEndpoint allowed methods failed: ep=%v allowed=%v", ep, allowed)
	}
}

func TestRouteTableURLAndRenderPageEdgeCases(t *testing.T) {
	rt := lyn.NewRouteTable()
	rt.RegisterPage(lyn.PageRoute{
		Component: "app/pages.UserPost",
		Pattern:   "/users/{userId}/posts/{slug}",
		Layouts:   []string{"MissingLayout", "Outer", "Inner"},
		Render: func(rc *lyn.RenderContext, params map[string]string) lyn.Node {
			rc.PageHead(`<link rel="canonical" href="/x">`)
			return lyn.Element("article", nil, lyn.Text(params["slug"]))
		},
	})
	rt.RegisterPage(lyn.PageRoute{
		Component: "app/pages/About",
		Pattern:   "/about",
	})
	rt.RegisterLayout("Outer", func(_ *lyn.RenderContext, ch lyn.Node) lyn.Node {
		return lyn.Element("section", []lyn.Attr{{Name: "id", Value: "outer"}}, ch)
	})
	rt.RegisterLayout("Inner", func(_ *lyn.RenderContext, ch lyn.Node) lyn.Node {
		return lyn.Element("div", []lyn.Attr{{Name: "id", Value: "inner"}}, ch)
	})

	// URL building: full name, dot suffix, slash suffix, unknown, path params, query params (sorted, skip nil & empty)
	if u := rt.URL("UserPost", map[string]any{
		"userId": 42,
		"slug":   "hello world",
		"tab":    "comments",
		"page":   2,
		"empty":  "",
		"nilVal": nil,
	}); u != "/users/42/posts/hello%20world?page=2&tab=comments" {
		t.Fatalf("URL = %q", u)
	}
	if u := rt.URL("About", nil); u != "/about" {
		t.Fatalf("URL slash suffix = %q", u)
	}
	if u := rt.URL("app/pages/About", nil); u != "/about" {
		t.Fatalf("URL exact = %q", u)
	}
	if u := rt.URL("Missing", nil); u != "/" {
		t.Fatalf("URL missing = %q", u)
	}

	// RenderPage: nil route with no NotFound returns default 404
	sess := lyn.NewRenderSession(context.Background(), nil, rt, lyn.NewContextRegistry(), lyn.NewComponentRegistry())
	st, redir, doc := rt.RenderPage(nil, nil, sess, false, false, false, "")
	if st != http.StatusNotFound || redir != "" || !strings.Contains(doc, "404 Not Found") {
		t.Fatalf("nil route default 404 failed: %d %q %s", st, redir, doc)
	}

	// RenderPage: nested layouts + missing layout skipped + default title "Lyn App" + hot meta + head tag
	route, params, ok := rt.MatchPage("/users/7/posts/go-tips")
	if !ok {
		t.Fatal("expected MatchPage to succeed")
	}
	sess2 := lyn.NewRenderSession(context.Background(), nil, rt, lyn.NewContextRegistry(), lyn.NewComponentRegistry())
	st, redir, doc = rt.RenderPage(route, params, sess2, true, true, false, "")
	for _, want := range []string{
		"<title>Lyn App</title>",
		`<meta name="lyn-navigation" content="spa">`,
		`<meta name="lyn-hmr" content="/_lyn/hmr">`,
		`<link rel="canonical" href="/x">`,
		`<section id="outer">`,
		`<div id="inner">`,
		`<article>go-tips</article>`,
	} {
		if st != http.StatusOK || !strings.Contains(doc, want) {
			t.Errorf("RenderPage missing %q (status=%d):\n%s", want, st, doc)
		}
	}

	// RenderPage: *RedirectErr (pointer), *NotFoundErr (pointer), default 404 when no NotFound registered, NotFound self-loop, unknown panic re-thrown
	ptrRedirRoute := &lyn.PageRoute{
		Component: "PtrRedir",
		Render: func(_ *lyn.RenderContext, _ map[string]string) lyn.Node {
			panic(&lyn.RedirectErr{URL: "/ptr", Status: http.StatusTemporaryRedirect})
		},
	}
	st, redir, _ = rt.RenderPage(ptrRedirRoute, nil, lyn.NewRenderSession(context.Background(), nil, rt, nil, nil), false, false, false, "")
	if st != http.StatusTemporaryRedirect || redir != "/ptr" {
		t.Fatalf("*RedirectErr failed: %d %q", st, redir)
	}

	ptrNFRoute := &lyn.PageRoute{
		Component: "PtrNF",
		Render: func(_ *lyn.RenderContext, _ map[string]string) lyn.Node {
			panic(&lyn.NotFoundErr{})
		},
	}
	st, _, doc = rt.RenderPage(ptrNFRoute, nil, lyn.NewRenderSession(context.Background(), nil, rt, nil, nil), false, false, false, "")
	if st != http.StatusNotFound || !strings.Contains(doc, "404 Not Found") {
		t.Fatalf("*NotFoundErr without registered NotFound failed: %d %s", st, doc)
	}

	// Custom NotFound registered; route == nil renders custom NotFound; NotFound panicking NotFoundErr falls back to default 404 without infinite loop
	rt.RegisterNotFound(lyn.PageRoute{
		Component: "CustomNF",
		Render: func(_ *lyn.RenderContext, _ map[string]string) lyn.Node {
			return lyn.Text("custom-not-found")
		},
	})
	st, _, doc = rt.RenderPage(nil, nil, lyn.NewRenderSession(context.Background(), nil, rt, nil, nil), false, false, false, "")
	if st != http.StatusNotFound || !strings.Contains(doc, "custom-not-found") {
		t.Fatalf("nil route with custom NotFound failed: %d %s", st, doc)
	}
	rt.RegisterNotFound(lyn.PageRoute{
		Component: "LoopNF",
		Render: func(_ *lyn.RenderContext, _ map[string]string) lyn.Node {
			panic(lyn.NotFoundErr{})
		},
	})
	st, _, doc = rt.RenderPage(nil, nil, lyn.NewRenderSession(context.Background(), nil, rt, nil, nil), false, false, false, "")
	if st != http.StatusNotFound || !strings.Contains(doc, "404 Not Found") {
		t.Fatalf("NotFound loop guard failed: %d %s", st, doc)
	}

	// Arbitrary panic is re-panicked
	panicRoute := &lyn.PageRoute{
		Component: "PanicPage",
		Render: func(_ *lyn.RenderContext, _ map[string]string) lyn.Node {
			panic("fatal-err")
		},
	}
	func() {
		defer func() {
			if r := recover(); r != "fatal-err" {
				t.Fatalf("expected re-panic 'fatal-err', got %v", r)
			}
		}()
		rt.RenderPage(panicRoute, nil, lyn.NewRenderSession(context.Background(), nil, rt, nil, nil), false, false, false, "")
	}()
}

func TestServeEndpointAllBranches(t *testing.T) {
	// 1. Enforcer rejection
	ep := &lyn.EndpointRoute{
		Name: "api.Test",
		Handle: func(_ context.Context, _ map[string]string, _ url.Values, body []byte) (any, error) {
			return map[string]any{"len": len(body)}, nil
		},
	}
	rec := httptest.NewRecorder()
	lyn.ServeEndpoint(rec, httptest.NewRequest(http.MethodGet, "/api/test", nil), ep, nil, &stubEnforcer{
		err: lyn.NewRpcError("denied", http.StatusForbidden, map[string]string{"why": "auth"}),
	}, false)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), `"why":"auth"`) {
		t.Fatalf("enforcer error failed: %d %s", rec.Code, rec.Body.String())
	}

	// 2. POST/PUT/PATCH Content-Type validation
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch} {
		req := httptest.NewRequest(method, "/api/test", strings.NewReader(`{}`))
		req.Header.Set("Content-Type", "text/plain")
		rec = httptest.NewRecorder()
		lyn.ServeEndpoint(rec, req, ep, nil, nil, false)
		if rec.Code != http.StatusUnsupportedMediaType {
			t.Errorf("%s text/plain expected 415, got %d", method, rec.Code)
		}
	}
	// +json suffix accepted
	req := httptest.NewRequest(http.MethodPost, "/api/test", strings.NewReader(`{"a":1}`))
	req.Header.Set("Content-Type", "application/vnd.api+json; charset=utf-8")
	rec = httptest.NewRecorder()
	lyn.ServeEndpoint(rec, req, ep, nil, &stubEnforcer{}, false)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"len":7`) {
		t.Fatalf("+json content-type failed: %d %s", rec.Code, rec.Body.String())
	}

	// 3. Body read error -> 400
	badBodyReq := httptest.NewRequest(http.MethodPost, "/api/test", failingReader{})
	badBodyReq.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	lyn.ServeEndpoint(rec, badBodyReq, ep, nil, nil, false)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("failing body read expected 400, got %d", rec.Code)
	}

	// 4. Handler returns nil -> 204
	nilEP := &lyn.EndpointRoute{
		Handle: func(_ context.Context, _ map[string]string, _ url.Values, _ []byte) (any, error) {
			return nil, nil
		},
	}
	rec = httptest.NewRecorder()
	lyn.ServeEndpoint(rec, httptest.NewRequest(http.MethodGet, "/x", nil), nilEP, nil, nil, false)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("nil result expected 204, got %d", rec.Code)
	}

	// 5. Handler returns *Response (with Status 0 defaulting to 200, and custom headers/status)
	respEP := &lyn.EndpointRoute{
		Handle: func(_ context.Context, _ map[string]string, _ url.Values, _ []byte) (any, error) {
			h := make(http.Header)
			h.Add("X-Custom", "one")
			h.Add("X-Custom", "two")
			return &lyn.Response{Status: 0, Headers: h, Body: []byte("raw-body")}, nil
		},
	}
	rec = httptest.NewRecorder()
	lyn.ServeEndpoint(rec, httptest.NewRequest(http.MethodGet, "/x", nil), respEP, nil, nil, false)
	if rec.Code != http.StatusOK || rec.Body.String() != "raw-body" || len(rec.Header().Values("X-Custom")) != 2 {
		t.Fatalf("*Response handling failed: %d %q headers=%v", rec.Code, rec.Body.String(), rec.Header())
	}

	// 6. Handler returns errors: RpcError with Status 0, generic error with debug=false & debug=true
	errZeroStatusEP := &lyn.EndpointRoute{
		Handle: func(_ context.Context, _ map[string]string, _ url.Values, _ []byte) (any, error) {
			return nil, &lyn.RpcError{Message: "zero-status"}
		},
	}
	rec = httptest.NewRecorder()
	lyn.ServeEndpoint(rec, httptest.NewRequest(http.MethodGet, "/x", nil), errZeroStatusEP, nil, nil, false)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"zero-status"`) {
		t.Fatalf("RpcError status 0 failed: %d %s", rec.Code, rec.Body.String())
	}

	genericErrEP := &lyn.EndpointRoute{
		Handle: func(_ context.Context, _ map[string]string, _ url.Values, _ []byte) (any, error) {
			return nil, errors.New("db password leaked")
		},
	}
	rec = httptest.NewRecorder()
	lyn.ServeEndpoint(rec, httptest.NewRequest(http.MethodGet, "/x", nil), genericErrEP, nil, nil, false)
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "password") {
		t.Fatalf("non-debug should mask error: %d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	lyn.ServeEndpoint(rec, fromHere(httptest.NewRequest(http.MethodGet, "/x", nil)), genericErrEP, nil, nil, true)
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "db password leaked") {
		t.Fatalf("debug should expose error: %d %s", rec.Code, rec.Body.String())
	}
}

func TestRPCComprehensive(t *testing.T) {
	origServer := lyn.DefaultServer
	lyn.DefaultServer = lyn.NewServerRegistry()
	t.Cleanup(func() { lyn.DefaultServer = origServer })

	// RpcError.Error() & NewRpcError(status == 0)
	e0 := lyn.NewRpcError("bad input", 0)
	if e0.Status != http.StatusBadRequest || e0.Error() != "bad input" {
		t.Fatalf("NewRpcError(0) = %+v", e0)
	}

	// RegisterServerFunc, Register overwrite, All()
	lyn.RegisterServerFunc("fn.One", lyn.ServerFuncMeta{})
	lyn.RegisterServerFunc("fn.Two", lyn.ServerFuncMeta{})
	lyn.RegisterServerFunc("fn.One", lyn.ServerFuncMeta{SourceFile: "updated.go"})
	all := lyn.DefaultServer.All()
	if len(all) != 2 || all[0].Name != "fn.One" || all[0].SourceFile != "updated.go" || all[1].Name != "fn.Two" {
		t.Fatalf("ServerRegistry.All() = %+v", all)
	}

	// DecodeArg & CheckExactArgs edge cases
	var n int
	if err := lyn.DecodeArg(nil, map[string]json.RawMessage{}, 0, "a", &n); err == nil {
		t.Fatal("expected missing named arg error")
	}
	if err := lyn.DecodeArg([]json.RawMessage{}, nil, 0, "a", &n); err == nil {
		t.Fatal("expected missing positional arg error")
	}
	if err := lyn.DecodeArg([]json.RawMessage{json.RawMessage(`"not-an-int"`)}, nil, 0, "a", &n); err == nil {
		t.Fatal("expected invalid type error")
	}
	if err := lyn.CheckExactArgs(nil, map[string]json.RawMessage{"extra": json.RawMessage(`1`)}, "a"); err == nil {
		t.Fatal("expected unknown named arg error")
	}
	if err := lyn.CheckExactArgs([]json.RawMessage{json.RawMessage(`1`), json.RawMessage(`2`)}, nil, "a"); err == nil {
		t.Fatal("expected extra positional arg error")
	}

	// Full ServerRegistry HandleHTTP tests
	srv := lyn.NewServerRegistry()
	srv.Register("math.Echo", lyn.ServerFuncMeta{
		Call: func(_ context.Context, pos []json.RawMessage, named map[string]json.RawMessage) (any, error) {
			return map[string]any{"pos": len(pos), "named": len(named)}, nil
		},
	})
	srv.Register("err.Zero", lyn.ServerFuncMeta{
		Call: func(_ context.Context, _ []json.RawMessage, _ map[string]json.RawMessage) (any, error) {
			return nil, &lyn.RpcError{Message: "zero"}
		},
	})
	srv.Register("err.Generic", lyn.ServerFuncMeta{
		Call: func(_ context.Context, _ []json.RawMessage, _ map[string]json.RawMessage) (any, error) {
			return nil, errors.New("boom")
		},
	})

	post := func(body io.Reader, headers ...[2]string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "http://app.test/_lyn/rpc", body)
		r.Host = "app.test"
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Lyn-Rpc", "1")
		for _, h := range headers {
			r.Header.Set(h[0], h[1])
		}
		if srv.Debug {
			fromHere(r)
		}
		w := httptest.NewRecorder()
		srv.HandleHTTP(w, r)
		return w
	}

	// Origin: "null" allowed, matching host allowed, invalid Origin URL -> 403
	if w := post(strings.NewReader(`{"fn":"math.Echo"}`), [2]string{"Origin", "null"}, [2]string{"Sec-Fetch-Site", "none"}); w.Code != 200 {
		t.Fatalf("null origin + Sec-Fetch-Site none failed: %d %s", w.Code, w.Body.String())
	}
	if w := post(strings.NewReader(`{"fn":"math.Echo","args":null}`), [2]string{"Origin", "http://APP.TEST"}); w.Code != 200 {
		t.Fatalf("case-insensitive origin failed: %d %s", w.Code, w.Body.String())
	}
	if w := post(strings.NewReader(`{"fn":"math.Echo"}`), [2]string{"Origin", "://bad-url"}); w.Code != 403 {
		t.Fatalf("invalid origin URL expected 403, got %d", w.Code)
	}

	// MaxBodyBytes <= 0 falls back to default; small limit returns 413
	srv.MaxBodyBytes = 0
	if w := post(strings.NewReader(`{"fn":"math.Echo"}`)); w.Code != 200 {
		t.Fatalf("MaxBodyBytes=0 fallback failed: %d", w.Code)
	}
	srv.MaxBodyBytes = 10
	if w := post(strings.NewReader(`{"fn":"math.Echo","args":[1,2,3]}`)); w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body expected 413, got %d", w.Code)
	}
	srv.MaxBodyBytes = lyn.DefaultMaxRPCBodyBytes

	// Body read error -> 400
	if w := post(failingReader{}); w.Code != http.StatusBadRequest {
		t.Fatalf("body read error expected 400, got %d", w.Code)
	}

	// Invalid JSON -> 400
	if w := post(strings.NewReader(`{broken`)); w.Code != http.StatusBadRequest {
		t.Fatalf("invalid JSON expected 400, got %d", w.Code)
	}

	// Empty batch -> 400; Oversized batch (> MaxBatchCalls) -> 400
	if w := post(strings.NewReader(`{"batch":[]}`)); w.Code != http.StatusBadRequest {
		t.Fatalf("empty batch expected 400, got %d", w.Code)
	}
	bigItems := make([]string, lyn.MaxBatchCalls+1)
	for i := range bigItems {
		bigItems[i] = `{"fn":"math.Echo"}`
	}
	if w := post(strings.NewReader(`{"batch":[` + strings.Join(bigItems, ",") + `]}`)); w.Code != http.StatusBadRequest {
		t.Fatalf("oversized batch expected 400, got %d", w.Code)
	}

	// Missing fn -> 400
	if w := post(strings.NewReader(`{}`)); w.Code != http.StatusBadRequest {
		t.Fatalf("missing fn expected 400, got %d", w.Code)
	}

	// Unknown fn without Fallback -> 404
	if w := post(strings.NewReader(`{"fn":"unknown.Fn"}`)); w.Code != http.StatusNotFound {
		t.Fatalf("unknown fn expected 404, got %d", w.Code)
	}

	// Unknown fn WITH Fallback
	srv.Fallback = func(_ context.Context, _ *http.Request, fn string, _ json.RawMessage) (any, *lyn.RpcError) {
		return "fallback:" + fn, nil
	}
	if w := post(strings.NewReader(`{"fn":"unknown.Fn"}`)); w.Code != 200 || !strings.Contains(w.Body.String(), `"fallback:unknown.Fn"`) {
		t.Fatalf("fallback failed: %d %s", w.Code, w.Body.String())
	}
	srv.Fallback = nil

	// Non-array/non-object args -> 400
	if w := post(strings.NewReader(`{"fn":"math.Echo","args":123}`)); w.Code != http.StatusBadRequest {
		t.Fatalf("scalar args expected 400, got %d %s", w.Code, w.Body.String())
	}

	// Guard deny & allow
	srv.Guard = func(_ *http.Request, _ string, _ any) bool { return false }
	if w := post(strings.NewReader(`{"fn":"math.Echo"}`)); w.Code != http.StatusForbidden {
		t.Fatalf("Guard deny expected 403, got %d", w.Code)
	}
	srv.Guard = func(_ *http.Request, _ string, _ any) bool { return true }
	if w := post(strings.NewReader(`{"fn":"math.Echo"}`)); w.Code != http.StatusOK {
		t.Fatalf("Guard allow expected 200, got %d", w.Code)
	}
	srv.Guard = nil

	// Enforcer deny & allow
	enf := &stubEnforcer{err: lyn.NewRpcError("rate limited", http.StatusTooManyRequests)}
	srv.Enforcer = enf
	if w := post(strings.NewReader(`{"fn":"math.Echo"}`)); w.Code != http.StatusTooManyRequests {
		t.Fatalf("Enforcer deny expected 429, got %d", w.Code)
	}
	enf.err = nil
	if w := post(strings.NewReader(`{"fn":"math.Echo"}`)); w.Code != http.StatusOK {
		t.Fatalf("Enforcer allow expected 200, got %d", w.Code)
	}
	srv.Enforcer = nil

	// mapError: RpcError with Status 0 -> 400
	if w := post(strings.NewReader(`{"fn":"err.Zero"}`)); w.Code != http.StatusBadRequest {
		t.Fatalf("RpcError zero status expected 400, got %d", w.Code)
	}

	// mapError: ExceptionMapper returning mapped error vs nil
	srv.ExceptionMapper = func(err error) *lyn.RpcError {
		if err.Error() == "boom" {
			return lyn.NewRpcError("mapped boom", http.StatusConflict, map[string]string{"code": "E1"})
		}
		return nil
	}
	if w := post(strings.NewReader(`{"fn":"err.Generic"}`)); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"code":"E1"`) {
		t.Fatalf("ExceptionMapper failed: %d %s", w.Code, w.Body.String())
	}
	// Mapper returns nil -> falls back to Debug false vs Debug true
	srv.ExceptionMapper = func(error) *lyn.RpcError { return nil }
	srv.Debug = false
	if w := post(strings.NewReader(`{"fn":"err.Generic"}`)); w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), "boom") {
		t.Fatalf("non-debug generic error failed: %d %s", w.Code, w.Body.String())
	}
	srv.Debug = true
	if w := post(strings.NewReader(`{"fn":"err.Generic"}`)); w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "boom") {
		t.Fatalf("debug generic error failed: %d %s", w.Code, w.Body.String())
	}

	// Service isolation: ServerFuncMeta.Service + ServerRegistry.ActiveService
	srv.Register("orders.List", lyn.ServerFuncMeta{
		Service: "orders",
		Call: func(_ context.Context, _ []json.RawMessage, _ map[string]json.RawMessage) (any, error) {
			return []string{"o1"}, nil
		},
	})
	srv.Register("billing.Charge", lyn.ServerFuncMeta{
		Service: "billing",
		Call: func(_ context.Context, _ []json.RawMessage, _ map[string]json.RawMessage) (any, error) {
			return "charged", nil
		},
	})
	// ActiveService == "" allows all services
	if w := post(strings.NewReader(`{"fn":"billing.Charge"}`)); w.Code != http.StatusOK {
		t.Fatalf("monolith ActiveService='' expected 200, got %d", w.Code)
	}
	// ActiveService == "orders" allows orders.List, rejects billing.Charge & unannotated math.Echo with 403
	srv.ActiveService = "orders"
	if w := post(strings.NewReader(`{"fn":"orders.List"}`)); w.Code != http.StatusOK {
		t.Fatalf("matching ActiveService expected 200, got %d %s", w.Code, w.Body.String())
	}
	if w := post(strings.NewReader(`{"fn":"billing.Charge"}`)); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "Function belongs to service billing, not orders") {
		t.Fatalf("mismatched service expected 403, got %d %s", w.Code, w.Body.String())
	}
	if w := post(strings.NewReader(`{"fn":"math.Echo"}`)); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "Function belongs to service default, not orders") {
		t.Fatalf("default service mismatch expected 403, got %d %s", w.Code, w.Body.String())
	}
	srv.ActiveService = ""
}

func TestRegistriesConcurrency(t *testing.T) {
	lyn.ZIndexReset()
	t.Cleanup(lyn.ZIndexReset)

	rt := lyn.NewRouteTable()
	srv := lyn.NewServerRegistry()
	comps := lyn.NewComponentRegistry()
	ctxs := lyn.NewContextRegistry()

	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			rt.RegisterPage(lyn.PageRoute{Component: "P", Pattern: "/p"})
			rt.RegisterEndpoint(lyn.EndpointRoute{Name: "E", Method: http.MethodGet, Pattern: "/e"})
			_ = rt.Pages()
			_ = rt.Endpoints()
			_ = rt.Version()
			_, _, _ = rt.MatchPage("/p")
			_, _, _ = rt.MatchEndpoint(http.MethodGet, "/e")

			srv.Register("f", lyn.ServerFuncMeta{})
			_, _ = srv.Get("f")
			_ = srv.All()

			comps.Register("C", "js", "dbg")
			_, _ = comps.Get("C")
			_ = comps.All()

			ctxs.Define("k", func(context.Context) any { return id })
			_, _ = ctxs.Policies()
			st := lyn.NewContextStore(context.Background(), ctxs)
			_ = st.Use("k", 0, "C")

			z := lyn.ZIndexNext("modal")
			_ = lyn.ZIndexCurrent("modal")
			_ = lyn.ZIndexStack("modal")
			_ = lyn.ZIndexRelease("modal", z)
			_ = lyn.ZIndexCSSVars()
		}(i)
	}
	wg.Wait()
}
