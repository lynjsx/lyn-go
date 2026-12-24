package lyn_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
	lynrt "github.com/lynjsx/lyn-go/src/runtime"
)

type stubEnforcer struct {
	err    error
	called int
	name   string
	auth   *lyn.AuthMeta
	rl     *lyn.RateLimitMeta
	mw     []string
}

func (e *stubEnforcer) Enforce(_ http.ResponseWriter, _ *http.Request, name string, auth *lyn.AuthMeta, rl *lyn.RateLimitMeta, mw []string) error {
	e.called++
	e.name = name
	e.auth = auth
	e.rl = rl
	e.mw = mw
	return e.err
}

func TestNewAppAndFromConfig(t *testing.T) {
	origServer := lyn.DefaultServer
	lyn.DefaultServer = lyn.NewServerRegistry()
	t.Cleanup(func() { lyn.DefaultServer = origServer })

	t.Setenv("LYN_HOT", "")
	app := lyn.NewApp()
	if !app.SPA || app.Hot || app.Debug || app.Server.Debug {
		t.Fatalf("unexpected default NewApp flags: SPA=%v Hot=%v Debug=%v Server.Debug=%v",
			app.SPA, app.Hot, app.Debug, app.Server.Debug)
	}

	t.Setenv("LYN_HOT", "1")
	hotApp := lyn.NewApp()
	if !hotApp.Hot || !hotApp.Debug || !hotApp.Server.Debug {
		t.Fatalf("expected LYN_HOT=1 to enable Hot & Debug")
	}

	hotApp.SetHot(false)
	if hotApp.Hot || hotApp.Debug || hotApp.Server.Debug {
		t.Fatalf("SetHot(false) failed")
	}
	hotApp.SetHot(true)
	if !hotApp.Hot || !hotApp.Debug || !hotApp.Server.Debug {
		t.Fatalf("SetHot(true) failed")
	}

	// FromConfig: missing file uses defaults
	t.Setenv("LYN_HOT", "")
	tmpDir := t.TempDir()
	missingCfg := lyn.FromConfig(filepath.Join(tmpDir, "missing.json"))
	if missingCfg.BaseDir != tmpDir || missingCfg.Config.PublicDir != "public" || !missingCfg.SPA {
		t.Fatalf("unexpected missing config app: baseDir=%q pub=%q spa=%v",
			missingCfg.BaseDir, missingCfg.Config.PublicDir, missingCfg.SPA)
	}

	// FromConfig: SSR navigation & custom public dir
	ssrPath := filepath.Join(tmpDir, "lyn-ssr.json")
	if err := os.WriteFile(ssrPath, []byte(`{"navigation":"ssr","public":"assets"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	ssrApp := lyn.FromConfig(ssrPath)
	if ssrApp.SPA || ssrApp.Config.PublicDir != "assets" {
		t.Fatalf("expected SPA=false and PublicDir=assets, got SPA=%v PublicDir=%q", ssrApp.SPA, ssrApp.Config.PublicDir)
	}

	// FromConfig: explicit SPA navigation & default public dir
	spaPath := filepath.Join(tmpDir, "lyn-spa.json")
	if err := os.WriteFile(spaPath, []byte(`{"navigation":"spa"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	spaApp := lyn.FromConfig(spaPath)
	if !spaApp.SPA || spaApp.Config.PublicDir != "public" {
		t.Fatalf("expected SPA=true and PublicDir=public, got SPA=%v PublicDir=%q", spaApp.SPA, spaApp.Config.PublicDir)
	}

	// FromConfig: invalid JSON keeps defaults
	badPath := filepath.Join(tmpDir, "bad.json")
	if err := os.WriteFile(badPath, []byte(`{not-json`), 0o600); err != nil {
		t.Fatal(err)
	}
	badApp := lyn.FromConfig(badPath)
	if !badApp.SPA || badApp.Config.PublicDir != "public" {
		t.Fatalf("invalid JSON should fall back to defaults")
	}
}

func TestAppMiddlewareAndDispatchRoutes(t *testing.T) {
	rt := lyn.NewRouteTable()
	srv := lyn.NewServerRegistry()
	comps := lyn.NewComponentRegistry()
	ctxs := lyn.NewContextRegistry()

	tmpDir := t.TempDir()
	pubDir := filepath.Join(tmpDir, "public")
	subDir := filepath.Join(pubDir, "sub")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pubDir, "hello.txt"), []byte("hello static"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmpDir, "secret.txt"), []byte("top secret"), 0o600); err != nil {
		t.Fatal(err)
	}

	srv.Register("app.Ping", lyn.ServerFuncMeta{
		Call: func(_ context.Context, _ []json.RawMessage, _ map[string]json.RawMessage) (any, error) {
			return "pong", nil
		},
	})

	rt.RegisterPage(lyn.PageRoute{
		Component: "pages.Home",
		Pattern:   "/",
		Render: func(rc *lyn.RenderContext, _ map[string]string) lyn.Node {
			rc.PageTitle("Home")
			return lyn.Element("main", nil, lyn.Text("Welcome"))
		},
	})
	rt.RegisterPage(lyn.PageRoute{
		Component: "pages.Admin",
		Pattern:   "/admin",
		Auth:      &lyn.AuthMeta{Required: true, Redirect: "/login"},
		Render: func(_ *lyn.RenderContext, _ map[string]string) lyn.Node {
			return lyn.Element("h1", nil, lyn.Text("Admin"))
		},
	})
	rt.RegisterPage(lyn.PageRoute{
		Component: "pages.ProtectedJSON",
		Pattern:   "/protected",
		Auth:      &lyn.AuthMeta{Required: true},
		Render: func(_ *lyn.RenderContext, _ map[string]string) lyn.Node {
			return lyn.Element("h1", nil, lyn.Text("Protected"))
		},
	})
	rt.RegisterPage(lyn.PageRoute{
		Component: "pages.Boom",
		Pattern:   "/boom",
		Render: func(_ *lyn.RenderContext, _ map[string]string) lyn.Node {
			panic("unexpected crash")
		},
	})
	rt.RegisterEndpoint(lyn.EndpointRoute{
		Name:    "api.Items",
		Method:  http.MethodGet,
		Pattern: "/api/items",
		Handle: func(_ context.Context, _ map[string]string, _ url.Values, _ []byte) (any, error) {
			return map[string]any{"ok": true}, nil
		},
	})

	var records []lyn.RequestRecord
	enforcer := &stubEnforcer{}
	app := &lyn.App{
		BaseDir:    tmpDir,
		Routes:     rt,
		Server:     srv,
		Components: comps,
		Contexts:   ctxs,
		Enforcer:   enforcer,
		SPA:        true,
		Hot:        true,
		Debug:      true,
		NonceFunc:  func(_ *http.Request) string { return "nonce-123" },
		HMR: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("hmr-ok"))
		}),
		Broadcast: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("broadcast:" + r.URL.Path))
		}),
		Live: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("live:" + r.URL.Path))
		}),
		Studio: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("studio:" + r.URL.Path))
		}),
		OnRequest: func(rec lyn.RequestRecord) {
			records = append(records, rec)
		},
	}

	// Middleware execution order (mw1 wraps mw2 wraps dispatch)
	var mwOrder []string
	app.Use(
		func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mwOrder = append(mwOrder, "mw1:before")
				next.ServeHTTP(w, r)
				mwOrder = append(mwOrder, "mw1:after")
			})
		},
		func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mwOrder = append(mwOrder, "mw2:before")
				next.ServeHTTP(w, r)
				mwOrder = append(mwOrder, "mw2:after")
			})
		},
	)

	// 1. Page GET with NonceFunc, Hot/Debug Server-Timing, and middleware order
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / status = %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `nonce="nonce-123"`) {
		t.Fatalf("expected nonce in page output: %s", rec.Body.String())
	}
	if st := rec.Header().Get("Server-Timing"); !strings.HasPrefix(st, "lyn-render;dur=") {
		t.Fatalf("expected Server-Timing header, got %q", st)
	}
	if strings.Join(mwOrder, ",") != "mw1:before,mw2:before,mw2:after,mw1:after" {
		t.Fatalf("unexpected middleware order: %v", mwOrder)
	}

	// 2. Page HEAD returns empty body with headers
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodHead, "/", nil))
	if rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Fatalf("HEAD / expected 200 with empty body, got %d len=%d", rec.Code, rec.Body.Len())
	}

	// 3. Page wrong method (POST on non-endpoint path) -> 405 with Allow: GET, HEAD
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/", nil))
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "GET, HEAD" {
		t.Fatalf("POST / expected 405 Allow=GET, HEAD, got %d %q", rec.Code, rec.Header().Get("Allow"))
	}

	// 4. RPC delegation wires app.Enforcer into app.Server.Enforcer when nil
	rpcReq := httptest.NewRequest(http.MethodPost, "/_lyn/rpc", strings.NewReader(`{"fn":"app.Ping","args":[]}`))
	rpcReq.Header.Set("Content-Type", "application/json")
	rpcReq.Header.Set("X-Lyn-Rpc", "1")
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, rpcReq)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"pong"`) {
		t.Fatalf("RPC delegation failed: %d %s", rec.Code, rec.Body.String())
	}
	if app.Server.Enforcer != nil || enforcer.name != "app.Ping" {
		t.Fatalf("expected app.Enforcer to run for RPC without mutating app.Server.Enforcer (name=%q)", enforcer.name)
	}

	// 5. HMR, Broadcast (/ws and /events), Studio (/studio and /studio/...)
	recordsBefore := len(records)
	for _, tc := range []struct {
		path       string
		wantBody   string
		shouldProf bool
	}{
		{"/_lyn/hmr", "hmr-ok", false},
		{"/_lyn/ws", "broadcast:/_lyn/ws", true},
		{"/_lyn/events", "broadcast:/_lyn/events", true},
		{"/_lyn/live", "live:/_lyn/live", true},
		{"/_lyn/studio", "studio:/_lyn/studio", false},
		{"/_lyn/studio/requests", "studio:/_lyn/studio/requests", false},
	} {
		rec = httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, tc.path, nil)
		r.RemoteAddr, r.Host = "127.0.0.1:5000", "localhost" // hot reload is for the developer
		app.ServeHTTP(rec, r)
		if rec.Code != http.StatusOK || rec.Body.String() != tc.wantBody {
			t.Errorf("%s: got %d %q, want 200 %q", tc.path, rec.Code, rec.Body.String(), tc.wantBody)
		}
	}
	// Only /_lyn/ws, /_lyn/events, and /_lyn/live should have been profiled among those 6
	if got := len(records) - recordsBefore; got != 3 {
		t.Fatalf("expected 3 profiled requests (ws, events, live), got %d", got)
	}

	// 6. Static public file serving (GET, HEAD, POST skipped, subdir skipped, traversal blocked, absolute dir)
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/hello.txt", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "hello static" {
		t.Fatalf("GET /hello.txt failed: %d %q", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodHead, "/hello.txt", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("HEAD /hello.txt failed: %d", rec.Code)
	}
	// POST to static file should NOT serve static file (falls through to 405)
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/hello.txt", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /hello.txt expected 405, got %d", rec.Code)
	}
	// Subdirectory inside public should not be served as static file (404)
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/sub", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("GET /sub expected 404, got %d", rec.Code)
	}
	// Path traversal blocked
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/../secret.txt", nil))
	if rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "top secret") {
		t.Fatalf("path traversal should be blocked: %d %q", rec.Code, rec.Body.String())
	}
	// Absolute PublicDir works even without BaseDir
	absApp := &lyn.App{
		Config:     lyn.ProjectConfig{PublicDir: pubDir},
		Routes:     rt,
		Server:     srv,
		Components: comps,
		Contexts:   ctxs,
	}
	rec = httptest.NewRecorder()
	absApp.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/hello.txt", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "hello static" {
		t.Fatalf("absolute PublicDir failed: %d %q", rec.Code, rec.Body.String())
	}

	// 7. Trailing slash 308 redirect (with & without query)
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/about/", nil))
	if rec.Code != http.StatusPermanentRedirect || rec.Header().Get("Location") != "/about" {
		t.Fatalf("trailing slash redirect failed: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/about/?a=1&b=2", nil))
	if rec.Code != http.StatusPermanentRedirect || rec.Header().Get("Location") != "/about?a=1&b=2" {
		t.Fatalf("trailing slash redirect with query failed: %d %q", rec.Code, rec.Header().Get("Location"))
	}

	// 8. JSON Endpoints: matched, OPTIONS -> 204, wrong method -> 405
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/items", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Fatalf("GET /api/items failed: %d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodOptions, "/api/items", nil))
	if rec.Code != http.StatusNoContent || rec.Header().Get("Allow") != "GET, HEAD, OPTIONS" {
		t.Fatalf("OPTIONS /api/items failed: %d Allow=%q", rec.Code, rec.Header().Get("Allow"))
	}
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/items", nil))
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "GET, HEAD, OPTIONS" {
		t.Fatalf("DELETE /api/items failed: %d Allow=%q %s", rec.Code, rec.Header().Get("Allow"), rec.Body.String())
	}

	// 9. Page Enforcer errors (F1-08): 401 redirects to Auth.Redirect; 403/429 never redirect; Accept HTML vs JSON
	enforcer.err = lyn.NewRpcError("Unauthorized", http.StatusUnauthorized)
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/admin", nil))
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/login" {
		t.Fatalf("expected 302 redirect to /login, got %d %q", rec.Code, rec.Header().Get("Location"))
	}
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/protected", nil))
	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), `"Unauthorized"`) {
		t.Fatalf("expected 401 JSON error, got %d %s", rec.Code, rec.Body.String())
	}

	// 403 Forbidden on /admin (has Auth.Redirect) must NOT redirect; HTML error when Accept prefers text/html
	enforcer.err = lyn.NewRpcError("Forbidden <admin>", http.StatusForbidden)
	req403HTML := httptest.NewRequest(http.MethodGet, "/admin", nil)
	req403HTML.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, req403HTML)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Header().Get("Content-Type"), "text/html") ||
		!strings.Contains(rec.Body.String(), "<h1>403 Forbidden</h1>") || !strings.Contains(rec.Body.String(), "Forbidden &lt;admin&gt;") {
		t.Fatalf("expected 403 HTML error page, got %d ct=%q body=%s", rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
	}

	// 429 Too Many Requests on /admin must NOT redirect; JSON when Accept prefers application/json or has no text/html
	enforcer.err = lyn.NewRpcError("Too many requests", http.StatusTooManyRequests)
	req429JSON := httptest.NewRequest(http.MethodGet, "/admin", nil)
	req429JSON.Header.Set("Accept", "application/json, text/html;q=0.5")
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, req429JSON)
	if rec.Code != http.StatusTooManyRequests || !strings.Contains(rec.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("expected 429 JSON error, got %d ct=%q body=%s", rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
	}
	req429OnlyJSON := httptest.NewRequest(http.MethodGet, "/admin", nil)
	req429OnlyJSON.Header.Set("Accept", "application/json")
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, req429OnlyJSON)
	if rec.Code != http.StatusTooManyRequests || !strings.Contains(rec.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("expected 429 JSON-only error, got %d ct=%q", rec.Code, rec.Header().Get("Content-Type"))
	}

	// Non-RpcError & RpcError with status 0 & Accept text/html (debug true & false)
	enforcer.err = &lyn.RpcError{Message: ""}
	reqZero := httptest.NewRequest(http.MethodGet, "/protected", nil)
	reqZero.Header.Set("Accept", "text/html")
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, reqZero)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "400 Bad Request") {
		t.Fatalf("expected 400 HTML error, got %d %s", rec.Code, rec.Body.String())
	}

	enforcer.err = errors.New("enforcer boom")
	reqErrHTML := httptest.NewRequest(http.MethodGet, "/protected", nil)
	reqErrHTML.Header.Set("Accept", "text/html")
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, fromHere(reqErrHTML))
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "enforcer boom") {
		t.Fatalf("expected 500 debug HTML error, got %d %s", rec.Code, rec.Body.String())
	}
	app.Debug = false
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, reqErrHTML)
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "enforcer boom") {
		t.Fatalf("expected 500 masked HTML error, got %d %s", rec.Code, rec.Body.String())
	}
	app.Debug = true
	enforcer.err = nil

	// 10. Panic recovery with OnPanic + OnRequest, and default 500 without OnPanic
	var gotPanic any
	app.OnPanic = func(w http.ResponseWriter, _ *http.Request, recovered any) {
		gotPanic = recovered
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("custom-error-page"))
	}
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/boom", nil))
	if rec.Code != http.StatusInternalServerError || rec.Body.String() != "custom-error-page" || gotPanic != "unexpected crash" {
		t.Fatalf("OnPanic hook failed: %d %q panic=%v", rec.Code, rec.Body.String(), gotPanic)
	}
	lastRec := records[len(records)-1]
	if lastRec.Status != http.StatusInternalServerError || lastRec.Error != "unexpected crash" {
		t.Fatalf("expected panic record in OnRequest, got %+v", lastRec)
	}

	// Default 500 without OnPanic or OnRequest
	app.OnPanic = nil
	app.OnRequest = nil
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/boom", nil))
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "Internal server error") {
		t.Fatalf("default panic handler failed: %d %q", rec.Code, rec.Body.String())
	}
}

func TestAppListenAndServeErrors(t *testing.T) {
	app := &lyn.App{
		Routes:     lyn.NewRouteTable(),
		Server:     lyn.NewServerRegistry(),
		Components: lyn.NewComponentRegistry(),
		Contexts:   lyn.NewContextRegistry(),
	}

	// (a server that starts all the same must not hold up the tests)
	start := func(addr string) error {
		ended := make(chan error, 1)
		go func() { ended <- app.ListenAndServe(addr) }()
		select {
		case err := <-ended:
			return err
		case <-time.After(20 * time.Second):
			return nil
		}
	}

	// Explicit invalid address returns immediately with error
	if err := start("127.0.0.1:-1"); err == nil {
		t.Fatal("expected error for invalid port")
	}

	// Empty addr uses LYN_ADDR
	t.Setenv("LYN_ADDR", "127.0.0.1:-1")
	if err := start(""); err == nil {
		t.Fatal("expected error for invalid LYN_ADDR")
	}

	// Empty addr and empty LYN_ADDR defaults to 127.0.0.1:8080; occupy port first so it fails deterministically
	t.Setenv("LYN_ADDR", "")
	ln, err := net.Listen("tcp", "127.0.0.1:8080")
	if err == nil {
		defer ln.Close()
		if err := start(""); err == nil {
			t.Fatal("expected address-in-use error on 127.0.0.1:8080")
		}
	}
}

func TestServeRuntimeAssetAndBuildScripts(t *testing.T) {
	lyn.ZIndexReset()
	t.Cleanup(lyn.ZIndexReset)

	// ServeRuntimeAsset: default (lyn), nav, hmr, call, live, invalid part, matching v hash vs missing v hash
	for _, part := range []string{"", "lyn", "nav", "hmr", lynrt.PartCall, lynrt.PartLive} {
		eff := part
		if eff == "" {
			eff = "lyn"
		}
		hash := lynrt.Hash(eff)

		// Without version hash -> no-cache
		u := "/_lyn/lyn.js"
		if part != "" {
			u += "?part=" + part
		}
		rec := httptest.NewRecorder()
		lyn.ServeRuntimeAsset(rec, httptest.NewRequest(http.MethodGet, u, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("part=%q status=%d", part, rec.Code)
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "no-cache" {
			t.Errorf("part=%q expected no-cache, got %q", part, cc)
		}
		if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("missing nosniff header")
		}

		// With matching version hash -> immutable
		uImmutable := "/_lyn/lyn.js?part=" + eff + "&v=" + hash
		rec = httptest.NewRecorder()
		lyn.ServeRuntimeAsset(rec, httptest.NewRequest(http.MethodGet, uImmutable, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("immutable part=%q status=%d", eff, rec.Code)
		}
		if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "immutable") {
			t.Errorf("part=%q expected immutable Cache-Control, got %q", eff, cc)
		}
	}

	// Invalid part -> 404
	rec := httptest.NewRecorder()
	lyn.ServeRuntimeAsset(rec, httptest.NewRequest(http.MethodGet, "/_lyn/lyn.js?part=evil", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("invalid part expected 404, got %d", rec.Code)
	}

	// BuildScripts: static page (no used, no spa, no hot) -> ""
	comps := lyn.NewComponentRegistry()
	sess := lyn.NewRenderSession(context.Background(), nil, lyn.NewRouteTable(), lyn.NewContextRegistry(), comps)
	if out := lyn.BuildScripts(sess, false, false, false, ""); out != "" {
		t.Fatalf("expected empty scripts for static page, got %q", out)
	}

	// SPA + Hot with nonce, no used components
	out := lyn.BuildScripts(sess, true, true, false, `abc"123`)
	for _, want := range []string{
		`nonce="abc&#34;123"`,
		`/_lyn/lyn.js?v=`,
		`/_lyn/lyn.js?part=nav&v=`,
		`/_lyn/lyn.js?part=hmr&v=`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("BuildScripts SPA+Hot missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "data-lyn-components") {
		t.Errorf("should not emit data-lyn-components when no components used")
	}

	// Used components that are missing or have empty JS -> returns runtime scripts only
	comps.Register("Empty", "", "")
	sessEmpty := lyn.NewRenderSession(context.Background(), nil, lyn.NewRouteTable(), lyn.NewContextRegistry(), comps)
	sessEmpty.MarkUsed("DoesNotExist")
	sessEmpty.MarkUsed("Empty")
	outEmpty := lyn.BuildScripts(sessEmpty, false, false, false, "")
	if !strings.Contains(outEmpty, "data-lyn-runtime") || strings.Contains(outEmpty, "data-lyn-components") {
		t.Fatalf("expected runtime only for missing/empty components, got:\n%s", outEmpty)
	}

	// Components with prelude (__pe.h + __pe.go.zIndex), </script> escaping, DebugJS vs JS
	comps.Register("Widget",
		`__pe.h("div");__pe.go.zIndex("modal");console.log("</script>");`,
		`/*debug*/__pe.h("div");__pe.go.zIndex("modal");console.log("</script>");`,
	)
	sessComp := lyn.NewRenderSession(context.Background(), nil, lyn.NewRouteTable(), lyn.NewContextRegistry(), comps)
	sessComp.MarkUsed("Widget")

	// Default z-index layers -> NO window.__lynZ bootstrap
	prodOut := lyn.BuildScripts(sessComp, false, false, false, "")
	if strings.Contains(prodOut, "window.__lynZ") {
		t.Fatalf("default z-index layers should not inject window.__lynZ")
	}
	if strings.Contains(prodOut, `console.log("</script>")`) {
		t.Fatalf("unescaped </script> leaked into inline JS")
	}
	if !strings.Contains(prodOut, `console.log("<\/script>")`) {
		t.Fatalf("expected escaped <\\/script> in inline JS")
	}

	// Custom z-index layers -> injects window.__lynZ bootstrap in both prod and debug modes
	if err := lyn.ZIndexConfigure(map[string]int{"banner": 150}); err != nil {
		t.Fatal(err)
	}
	prodCustom := lyn.BuildScripts(sessComp, false, false, false, "")
	if !strings.Contains(prodCustom, "window.__lynZ") || !strings.Contains(prodCustom, `"banner":150`) {
		t.Fatalf("expected zIndex bootstrap JS in prod output:\n%s", prodCustom)
	}

	// Debug mode: emits DebugJS and separate prelude + chunk script tags
	debugOut := lyn.BuildScripts(sessComp, false, false, true, "dbg")
	if !strings.Contains(debugOut, "/*debug*/") {
		t.Fatalf("expected DebugJS in debug mode:\n%s", debugOut)
	}
	if !strings.Contains(debugOut, "window.__lynZ") {
		t.Fatalf("expected zIndex bootstrap JS in debug prelude:\n%s", debugOut)
	}
	if strings.Count(debugOut, `data-lyn-components nonce="dbg"`) < 2 {
		t.Fatalf("expected separate prelude and component script tags in debug mode:\n%s", debugOut)
	}

	// BuildScripts with live session (with and without registered JS chunks) and call.js
	sessLiveNoJS := lyn.NewRenderSession(context.Background(), nil, lyn.NewRouteTable(), lyn.NewContextRegistry(), comps)
	sessLiveNoJS.MarkLive()
	outLiveNoJS := lyn.BuildScripts(sessLiveNoJS, false, false, false, "")
	if !strings.Contains(outLiveNoJS, "/_lyn/lyn.js?part=live&v=") {
		t.Fatalf("expected runtime part=live script when HasLive and no JS chunks:\n%s", outLiveNoJS)
	}

	comps.Register("LiveComp", `window.__lyn.register("LiveComp",{texts:{0:s=>s.x}});`, "")
	sessLiveWithJS := lyn.NewRenderSession(context.Background(), nil, lyn.NewRouteTable(), lyn.NewContextRegistry(), comps)
	sessLiveWithJS.MarkUsed("LiveComp")
	sessLiveWithJS.MarkLive()
	outLiveWithJS := lyn.BuildScripts(sessLiveWithJS, false, false, false, "")
	livePart, _ := lynrt.Part(lynrt.PartLive)
	if !strings.Contains(outLiveWithJS, livePart) {
		t.Fatalf("expected inline live.js prelude when HasLive and JS chunk present")
	}

	comps.Register("CallComp", `window.__lyn.register("CallComp",{calls:[{url:()=>"/api"}]});`, "")
	sessCall := lyn.NewRenderSession(context.Background(), nil, lyn.NewRouteTable(), lyn.NewContextRegistry(), comps)
	sessCall.MarkUsed("CallComp")
	outCall := lyn.BuildScripts(sessCall, false, false, false, "")
	callPart, _ := lynrt.Part(lynrt.PartCall)
	if !strings.Contains(outCall, callPart) {
		t.Fatalf("expected inline call.js prelude when component uses calls")
	}
}

type hijackFlushWriter struct {
	*httptest.ResponseRecorder
	flushed  bool
	hijacked bool
}

func (w *hijackFlushWriter) Flush() { w.flushed = true }
func (w *hijackFlushWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	w.hijacked = true
	return nil, nil, nil
}

func TestStatusRecorderFlushHijackUnwrap(t *testing.T) {
	var flushedOK, hijackedOK, unwrappedOK bool
	var nonHijackErr error

	app := &lyn.App{
		Routes:     lyn.NewRouteTable(),
		Server:     lyn.NewServerRegistry(),
		Components: lyn.NewComponentRegistry(),
		Contexts:   lyn.NewContextRegistry(),
		Broadcast: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("mode") == "hijack" {
				if f, ok := w.(http.Flusher); ok {
					f.Flush()
					flushedOK = true
				}
				if h, ok := w.(http.Hijacker); ok {
					_, _, err := h.Hijack()
					if err == nil {
						hijackedOK = true
					} else {
						nonHijackErr = err
					}
				}
				if u, ok := w.(interface{ Unwrap() http.ResponseWriter }); ok && u.Unwrap() != nil {
					unwrappedOK = true
				}
				rc := http.NewResponseController(w)
				if err := rc.Flush(); err != nil {
					unwrappedOK = false
				}
			}
			w.WriteHeader(http.StatusOK)
		}),
	}

	// Underlying writer supports Flush & Hijack
	hfw := &hijackFlushWriter{ResponseRecorder: httptest.NewRecorder()}
	app.ServeHTTP(hfw, httptest.NewRequest(http.MethodGet, "/_lyn/ws?mode=hijack", nil))
	if !flushedOK || !hfw.flushed || !hijackedOK || !hfw.hijacked || !unwrappedOK {
		t.Fatalf("Flush/Hijack/Unwrap failed: flushedOK=%v hfw.flushed=%v hijackedOK=%v hfw.hijacked=%v unwrappedOK=%v",
			flushedOK, hfw.flushed, hijackedOK, hfw.hijacked, unwrappedOK)
	}

	// Underlying writer (ResponseRecorder) does NOT support Hijack
	nonHijackErr = nil
	app.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/_lyn/ws?mode=hijack", nil))
	if nonHijackErr == nil {
		t.Fatal("expected error from Hijack() on non-hijackable ResponseWriter")
	}
}
