package lyn_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
)

func newSecApp(t *testing.T) (*lyn.App, *lyn.RouteTable) {
	t.Helper()
	rt := lyn.NewRouteTable()
	app := &lyn.App{
		BaseDir:    t.TempDir(),
		Routes:     rt,
		Server:     lyn.NewServerRegistry(),
		Components: lyn.NewComponentRegistry(),
		Contexts:   lyn.NewContextRegistry(),
	}
	return app, rt
}

func rawRequest(t *testing.T, method, rawURI string, body []byte) *http.Request {
	t.Helper()
	req := httptest.NewRequest(method, "/", bytes.NewReader(body))
	u, err := url.ParseRequestURI(rawURI)
	if err != nil {
		t.Fatalf("ParseRequestURI(%q): %v", rawURI, err)
	}
	req.URL = u
	req.RequestURI = rawURI
	return req
}

func TestTrailingSlashRedirectNeverLeavesOrigin(t *testing.T) {
	app, _ := newSecApp(t)
	cases := map[string]string{
		"//evil.com/":         "/evil.com",
		"/\\evil.com/":        "/%5Cevil.com",
		"///evil.com//":       "/evil.com",
		"/\\/evil.com/":       "/%5C/evil.com",
		"/a/b/?x=1":           "/a/b?x=1",
		"/%2F%2Fevil.com/":    "/%2F%2Fevil.com",
		"/a/../..//evil.com/": "/evil.com",
		"//":                  "/",
		"/%09/evil.com/":      "/%09/evil.com",
		"/%0A/evil.com/":      "/%0A/evil.com",
		"/%00/evil.com/":      "/%00/evil.com",
		"/%5C%5Cevil.com/":    "/%5C%5Cevil.com",
		"/%09%5Cevil.com/":    "/%09%5Cevil.com",
		"//%09/evil.com":      "/%09/evil.com",
		"/http:/evil.com/":    "/http:/evil.com",
	}
	for raw, want := range cases {
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, rawRequest(t, http.MethodGet, raw, nil))
		loc := rec.Header().Get("Location")
		if rec.Code != http.StatusPermanentRedirect || loc != want {
			t.Errorf("%q: got %d Location=%q, want 308 %q", raw, rec.Code, loc, want)
		}
		if strings.HasPrefix(loc, "//") || strings.HasPrefix(loc, "/\\") {
			t.Errorf("%q: open redirect Location=%q", raw, loc)
		}
	}
	// "/a%2F" decodes to a trailing slash but the escaped path has none: no redirect loop.
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, rawRequest(t, http.MethodGet, "/a%2F", nil))
	if rec.Code == http.StatusPermanentRedirect {
		t.Fatalf("unexpected redirect for /a%%2F: %q", rec.Header().Get("Location"))
	}
}

func TestPanicPageOnlyInDebug(t *testing.T) {
	app, rt := newSecApp(t)
	rt.RegisterPage(lyn.PageRoute{Component: "Boom", Pattern: "/boom", Render: func(*lyn.RenderContext, map[string]string) lyn.Node {
		panic("secret db password in panic")
	}})
	rt.RegisterPage(lyn.PageRoute{Component: "Abort", Pattern: "/abort", Render: func(*lyn.RenderContext, map[string]string) lyn.Node {
		panic(http.ErrAbortHandler)
	}})
	called := false
	app.OnPanic = func(w http.ResponseWriter, _ *http.Request, rec any) {
		called = true
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("rich page: " + rec.(string)))
	}

	// Production: plain JSON 500 by default, HTML with Accept: text/html, never the panic text.
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/boom", nil))
	if called || rec.Code != 500 || strings.Contains(rec.Body.String(), "secret") || !strings.Contains(rec.Header().Get("Content-Type"), "json") {
		t.Fatalf("production panic leaked/misrouted: called=%v %d %q", called, rec.Code, rec.Body.String())
	}
	req := httptest.NewRequest(http.MethodGet, "/boom", nil)
	req.Header.Set("Accept", "text/html")
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if called || rec.Code != 500 || strings.Contains(rec.Body.String(), "secret") || !strings.Contains(rec.Body.String(), "<h1>500") {
		t.Fatalf("production HTML panic page wrong: %d %q", rec.Code, rec.Body.String())
	}

	// Debug: the rich OnPanic page is used.
	app.Debug = true
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/boom", nil))
	if !called || !strings.Contains(rec.Body.String(), "rich page: secret") {
		t.Fatalf("debug OnPanic not used: %q", rec.Body.String())
	}

	// http.ErrAbortHandler is re-panicked so net/http aborts the connection.
	func() {
		defer func() {
			if r := recover(); r != http.ErrAbortHandler {
				t.Fatalf("expected ErrAbortHandler re-panic, got %v", r)
			}
		}()
		app.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/abort", nil))
	}()
}

func multipartBody(t *testing.T, field, filename string, data []byte) (*bytes.Buffer, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	part, err := mw.CreateFormFile(field, filename)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write(data)
	_ = mw.Close()
	return &buf, mw.FormDataContentType()
}

func TestEndpointUploadLimitsAndLazyParsing(t *testing.T) {
	app, rt := newSecApp(t)
	var sawName string
	rt.RegisterEndpoint(lyn.EndpointRoute{Name: "Upload", Method: http.MethodPost, Pattern: "/upload",
		Handle: func(ctx context.Context, _ map[string]string, _ url.Values, _ []byte) (any, error) {
			f, ok := lyn.UploadedFileFromContext(ctx, "file")
			if !ok {
				return nil, lyn.NewRpcError("Missing uploaded file", http.StatusBadRequest)
			}
			sawName = f.Name
			return map[string]any{"size": f.Size}, nil
		}})
	var parsed bool
	rt.RegisterEndpoint(lyn.EndpointRoute{Name: "NoUpload", Method: http.MethodPost, Pattern: "/noupload",
		Handle: func(ctx context.Context, _ map[string]string, _ url.Values, _ []byte) (any, error) {
			parsed = lyn.Request(ctx).MultipartForm != nil
			return "ok", nil
		}})

	post := func(path string, body *bytes.Buffer, ct string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, body)
		req.Header.Set("Content-Type", ct)
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, fromHere(req))
		return rec
	}

	app.MaxUploadBytes = 1024
	body, ct := multipartBody(t, "file", "big.bin", bytes.Repeat([]byte("x"), 4096))
	if rec := post("/upload", body, ct); rec.Code != http.StatusRequestEntityTooLarge || !strings.Contains(rec.Body.String(), "Upload too large") {
		t.Fatalf("oversized upload: %d %s", rec.Code, rec.Body.String())
	}

	body, ct = multipartBody(t, "file", "..\\..\\win.ini", []byte("small"))
	if rec := post("/upload", body, ct); rec.Code != 200 || sawName != "win.ini" {
		t.Fatalf("small upload: %d %s name=%q", rec.Code, rec.Body.String(), sawName)
	}

	// Endpoints that never ask for uploads never parse (or buffer) the multipart body.
	body, ct = multipartBody(t, "file", "a.txt", bytes.Repeat([]byte("x"), 4096))
	if rec := post("/noupload", body, ct); rec.Code != 200 || parsed {
		t.Fatalf("noupload: %d parsed=%v", rec.Code, parsed)
	}

	// Negative limit = unlimited.
	app.MaxUploadBytes = -1
	body, ct = multipartBody(t, "file", "big.bin", bytes.Repeat([]byte("x"), 4096))
	if rec := post("/upload", body, ct); rec.Code != 200 {
		t.Fatalf("unlimited upload: %d %s", rec.Code, rec.Body.String())
	}

	// Malformed multipart: generic message in production, details in debug.
	app.MaxUploadBytes = 0
	rec := post("/upload", bytes.NewBufferString("garbage"), "multipart/form-data; boundary=zzz")
	if rec.Code != 400 || strings.TrimSpace(rec.Body.String()) != `{"error":"Invalid multipart form"}` {
		t.Fatalf("malformed multipart (prod): %d %s", rec.Code, rec.Body.String())
	}
	app.Debug = true
	rec = post("/upload", bytes.NewBufferString("garbage"), "multipart/form-data; boundary=zzz")
	if rec.Code != 400 || !strings.Contains(rec.Body.String(), "Invalid multipart form: ") {
		t.Fatalf("malformed multipart (debug): %d %s", rec.Code, rec.Body.String())
	}
}

func TestEndpointCrossSiteProtection(t *testing.T) {
	app, rt := newSecApp(t)
	for _, m := range []string{http.MethodPost, http.MethodGet, http.MethodDelete} {
		rt.RegisterEndpoint(lyn.EndpointRoute{Name: "Transfer" + m, Method: m, Pattern: "/api/transfer",
			Handle: func(context.Context, map[string]string, url.Values, []byte) (any, error) { return "ok", nil }})
	}
	do := func(method string, hdr map[string]string) int {
		req := httptest.NewRequest(method, "http://bank.test/api/transfer", strings.NewReader(`{}`))
		req.Header.Set("Content-Type", "application/json")
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		return rec.Code
	}
	cases := []struct {
		method string
		hdr    map[string]string
		want   int
	}{
		{http.MethodPost, map[string]string{"Origin": "https://evil.test"}, 403},
		{http.MethodDelete, map[string]string{"Origin": "https://evil.test"}, 403},
		{http.MethodPost, map[string]string{"Origin": "null"}, 403},
		{http.MethodPost, map[string]string{"Sec-Fetch-Site": "cross-site"}, 403},
		{http.MethodPost, map[string]string{"Origin": "http://bank.test", "Sec-Fetch-Site": "same-origin"}, 200},
		{http.MethodPost, map[string]string{}, 200},
		{http.MethodPost, map[string]string{"Origin": "https://evil.test", "Authorization": "Bearer t"}, 200},
		{http.MethodGet, map[string]string{"Origin": "https://evil.test", "Sec-Fetch-Site": "cross-site"}, 200},
	}
	for i, c := range cases {
		if got := do(c.method, c.hdr); got != c.want {
			t.Errorf("case %d %s %v: got %d want %d", i, c.method, c.hdr, got, c.want)
		}
	}
	app.TrustedOrigins = []string{"https://admin.bank.test/"}
	if got := do(http.MethodPost, map[string]string{"Origin": "https://admin.bank.test", "Sec-Fetch-Site": "same-site"}); got != 200 {
		t.Fatalf("trusted origin rejected: %d", got)
	}
	if got := do(http.MethodPost, map[string]string{"Origin": "https://evil.test"}); got != 403 {
		t.Fatalf("untrusted origin accepted: %d", got)
	}
	app.TrustedOrigins = []string{"*"}
	if got := do(http.MethodPost, map[string]string{"Sec-Fetch-Site": "cross-site"}); got != 200 {
		t.Fatalf("wildcard opt-out rejected: %d", got)
	}
}

func TestPathParamsDecodedOnce(t *testing.T) {
	app, rt := newSecApp(t)
	var got string
	rt.RegisterEndpoint(lyn.EndpointRoute{Name: "File", Method: http.MethodGet, Pattern: "/files/{dir}/{name}",
		Handle: func(_ context.Context, p map[string]string, _ url.Values, _ []byte) (any, error) {
			got = p["name"]
			return "ok", nil
		}})
	var pageParam string
	rt.RegisterPage(lyn.PageRoute{Component: "Doc", Pattern: "/docs/{slug}", Render: func(_ *lyn.RenderContext, p map[string]string) lyn.Node {
		pageParam = p["slug"]
		return lyn.Text("doc")
	}})
	for raw, want := range map[string]string{
		"/files/a/..%252F..%252F.env": "..%2F..%2F.env",
		"/files/a/x%2Fy":              "x/y",
		"/files/a/hello%20world":      "hello world",
	} {
		got = ""
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, rawRequest(t, http.MethodGet, raw, nil))
		if rec.Code != 200 || got != want {
			t.Errorf("%s: %d name=%q want %q", raw, rec.Code, got, want)
		}
	}
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, rawRequest(t, http.MethodGet, "/docs/..%252Fsecret", nil))
	if rec.Code != 200 || pageParam != "..%2Fsecret" {
		t.Fatalf("page param double-decoded: %d %q", rec.Code, pageParam)
	}
}

func TestPageAndEndpointOnSamePath(t *testing.T) {
	app, rt := newSecApp(t)
	rt.RegisterPage(lyn.PageRoute{Component: "Login", Pattern: "/login", Render: func(*lyn.RenderContext, map[string]string) lyn.Node {
		return lyn.Element("h1", nil, lyn.Text("Login page"))
	}})
	rt.RegisterEndpoint(lyn.EndpointRoute{Name: "DoLogin", Method: http.MethodPost, Pattern: "/login",
		Handle: func(context.Context, map[string]string, url.Values, []byte) (any, error) { return "posted", nil }})

	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/login", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Login page") {
		t.Fatalf("GET /login: %d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodHead, "/login", nil))
	if rec.Code != 200 || rec.Body.Len() != 0 {
		t.Fatalf("HEAD /login: %d len=%d", rec.Code, rec.Body.Len())
	}
	req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(`{}`))
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "posted") {
		t.Fatalf("POST /login: %d %s", rec.Code, rec.Body.String())
	}
	for _, m := range []string{http.MethodOptions, http.MethodPut} {
		rec = httptest.NewRecorder()
		app.ServeHTTP(rec, httptest.NewRequest(m, "/login", nil))
		if allow := rec.Header().Get("Allow"); allow != "GET, HEAD, POST, OPTIONS" {
			t.Fatalf("%s /login Allow=%q (%d)", m, allow, rec.Code)
		}
	}
}

func TestHeadOnGetEndpoint(t *testing.T) {
	app, rt := newSecApp(t)
	rt.RegisterEndpoint(lyn.EndpointRoute{Name: "Items", Method: http.MethodGet, Pattern: "/api/items",
		Handle: func(ctx context.Context, _ map[string]string, _ url.Values, _ []byte) (any, error) {
			lyn.ResponseWriter(ctx).Header().Set("X-Total", "3")
			return []int{1, 2, 3}, nil
		}})
	rt.RegisterEndpoint(lyn.EndpointRoute{Name: "Create", Method: http.MethodPost, Pattern: "/api/create",
		Handle: func(context.Context, map[string]string, url.Values, []byte) (any, error) { return nil, nil }})
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodHead, "/api/items", nil))
	if rec.Code != 200 || rec.Body.Len() != 0 || rec.Header().Get("X-Total") != "3" {
		t.Fatalf("HEAD /api/items: %d len=%d hdr=%v", rec.Code, rec.Body.Len(), rec.Header())
	}
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/create", nil))
	if rec.Code != 405 || rec.Header().Get("Allow") != "POST, OPTIONS" {
		t.Fatalf("GET /api/create: %d Allow=%q", rec.Code, rec.Header().Get("Allow"))
	}
}

func TestEndpointJSONBodyLimit(t *testing.T) {
	app, rt := newSecApp(t)
	var gotLen int
	rt.RegisterEndpoint(lyn.EndpointRoute{Name: "Echo", Method: http.MethodPost, Pattern: "/echo",
		Handle: func(_ context.Context, _ map[string]string, _ url.Values, body []byte) (any, error) {
			gotLen = len(body)
			return "ok", nil
		}})
	post := func(n int) int {
		req := httptest.NewRequest(http.MethodPost, "/echo", strings.NewReader(strings.Repeat(" ", n)))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		return rec.Code
	}
	if code := post(lyn.DefaultMaxRPCBodyBytes + 1); code != http.StatusRequestEntityTooLarge {
		t.Fatalf("1 MiB + 1 body: %d (truncated len=%d)", code, gotLen)
	}
	if code := post(lyn.DefaultMaxRPCBodyBytes); code != 200 || gotLen != lyn.DefaultMaxRPCBodyBytes {
		t.Fatalf("1 MiB body: %d len=%d", code, gotLen)
	}
	app.Server.MaxBodyBytes = 10
	if code := post(11); code != http.StatusRequestEntityTooLarge {
		t.Fatalf("MaxBodyBytes not honoured: %d", code)
	}
}

type countingEnforcer struct {
	mu    sync.Mutex
	names []string
	err   error
}

func (e *countingEnforcer) Enforce(_ http.ResponseWriter, _ *http.Request, name string, _ *lyn.AuthMeta, _ *lyn.RateLimitMeta, _ []string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.names = append(e.names, name)
	return e.err
}

func rpcRequest(fn string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/_lyn/rpc", strings.NewReader(`{"fn":"`+fn+`","args":[1]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Lyn-Rpc", "1")
	return req
}

func TestRPCFallbackRunsGuardAndEnforcer(t *testing.T) {
	app, _ := newSecApp(t)
	forwarded := 0
	app.Server.Fallback = func(context.Context, *http.Request, string, json.RawMessage) (any, *lyn.RpcError) {
		forwarded++
		return "remote", nil
	}
	guardOK := false
	app.Server.Guard = func(_ *http.Request, fn string, args any) bool { return guardOK }
	enf := &countingEnforcer{}
	app.Enforcer = enf

	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, rpcRequest("billing.Charge"))
	if rec.Code != 403 || forwarded != 0 {
		t.Fatalf("guard bypassed: %d forwarded=%d", rec.Code, forwarded)
	}
	guardOK = true
	enf.err = lyn.NewRpcError("Unauthenticated", http.StatusUnauthorized)
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, rpcRequest("billing.Charge"))
	if rec.Code != 401 || forwarded != 0 || len(enf.names) != 1 || enf.names[0] != "billing.Charge" {
		t.Fatalf("enforcer bypassed: %d forwarded=%d names=%v", rec.Code, forwarded, enf.names)
	}
	enf.err = nil
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, rpcRequest("billing.Charge"))
	if rec.Code != 200 || forwarded != 1 || !strings.Contains(rec.Body.String(), "remote") {
		t.Fatalf("allowed fallback failed: %d %s", rec.Code, rec.Body.String())
	}
}

func TestRPCEnforcerNoRace(t *testing.T) {
	app, _ := newSecApp(t)
	app.Server.Register("app.Ping", lyn.ServerFuncMeta{Call: func(context.Context, []json.RawMessage, map[string]json.RawMessage) (any, error) {
		return "pong", nil
	}})
	enf := &countingEnforcer{}
	app.Enforcer = enf
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := httptest.NewRecorder()
			app.ServeHTTP(rec, rpcRequest("app.Ping"))
			if rec.Code != 200 {
				t.Errorf("rpc: %d %s", rec.Code, rec.Body.String())
			}
		}()
	}
	wg.Wait()
	if app.Server.Enforcer != nil || len(enf.names) != 16 {
		t.Fatalf("shared registry mutated or enforcer skipped: %v %d", app.Server.Enforcer, len(enf.names))
	}
	// An explicit Server.Enforcer still takes precedence over App.Enforcer.
	own := &countingEnforcer{}
	app.Server.Enforcer = own
	app.ServeHTTP(httptest.NewRecorder(), rpcRequest("app.Ping"))
	if len(own.names) != 1 || len(enf.names) != 16 {
		t.Fatalf("Server.Enforcer precedence broken: own=%d app=%d", len(own.names), len(enf.names))
	}
}

func TestSafeURLAndURLAttributes(t *testing.T) {
	unsafe := []string{
		"javascript:alert(1)", "JaVaScRiPt:alert(1)", " javascript:alert(1)", "java\tscript:alert(1)",
		"\x01javascript:alert(1)", "java\nscript:x", "vbscript:msgbox", "data:text/html,<script>x</script>",
		"DATA:image/svg+xml,<svg onload=alert(1)>", "data:image/png;base64,AAAA",
	}
	for _, u := range unsafe {
		if got := lyn.SafeURL(u); got != "about:invalid#lyn-unsafe-url" {
			t.Errorf("SafeURL(%q) = %q", u, got)
		}
	}
	safe := []string{"/a/b", "https://x.test/?q=javascript:1", "mailto:a@b.c", "#javascript:x", "./javascript:x", "?a=data:x", "relative", "", "averyveryverylongschemename:x"}
	for _, u := range safe {
		if got := lyn.SafeURL(u); got != u {
			t.Errorf("SafeURL(%q) = %q", u, got)
		}
	}

	render := func(tag string, attrs ...lyn.Attr) string { return lyn.Render(lyn.Element(tag, attrs)) }
	if got := render("a", lyn.Attr{Name: "href", Value: "javascript:alert(1)"}); !strings.Contains(got, `href="about:invalid#lyn-unsafe-url"`) {
		t.Fatalf("href not sanitised: %s", got)
	}
	if got := render("form", lyn.Attr{Name: "ACTION", Value: " vbscript:x"}); !strings.Contains(got, "about:invalid") {
		t.Fatalf("action not sanitised: %s", got)
	}
	if got := render("a", lyn.Attr{Name: "href", Value: "data:image/svg+xml,<svg>"}); !strings.Contains(got, "about:invalid") {
		t.Fatalf("data:image/svg+xml allowed in href: %s", got)
	}
	if got := render("img", lyn.Attr{Name: "src", Value: "data:image/png;base64,AAAA"}); !strings.Contains(got, `src="data:image/png;base64,AAAA"`) {
		t.Fatalf("data:image src rejected: %s", got)
	}
	if got := render("iframe", lyn.Attr{Name: "src", Value: "data:text/html,x"}); !strings.Contains(got, "about:invalid") {
		t.Fatalf("data:text/html src allowed: %s", got)
	}
	if got := render("img", lyn.Attr{Name: "srcset", Value: "a.png 1x, javascript:x 2x"}); !strings.Contains(got, `srcset="about:invalid#lyn-unsafe-url"`) {
		t.Fatalf("srcset not sanitised: %s", got)
	}
	if got := render("img", lyn.Attr{Name: "srcset", Value: "a.png 1x, b.png 2x"}); !strings.Contains(got, `srcset="a.png 1x, b.png 2x"`) {
		t.Fatalf("safe srcset changed: %s", got)
	}
	// DC-18: a srcset candidate with whitespace inside its scheme is refused, as one URL would be
	if got := render("img", lyn.Attr{Name: "srcset", Value: " jav\tascript:alert(5)"}); !strings.Contains(got, `srcset="about:invalid#lyn-unsafe-url"`) {
		t.Fatalf("srcset with an embedded tab not sanitised: %s", got)
	}
	// DC-19: data:image/* only where it loads as an image, never in a frame, where an SVG runs its script
	for _, tag := range []string{"iframe", "embed", "frame", "audio", "script"} {
		if got := render(tag, lyn.Attr{Name: "src", Value: "data:image/svg+xml,<svg onload=alert(1)>"}); !strings.Contains(got, `src="about:invalid#lyn-unsafe-url"`) {
			t.Errorf("data:image/svg+xml allowed in <%s src>: %s", tag, got)
		}
	}
	for _, tc := range [][2]string{{"img", "src"}, {"source", "srcset"}, {"input", "src"}, {"video", "poster"}} {
		if got := render(tc[0], lyn.Attr{Name: tc[1], Value: "data:image/png;base64,AAAA"}); !strings.Contains(got, `="data:image/png;base64,AAAA"`) {
			t.Errorf("data:image refused in <%s %s>: %s", tc[0], tc[1], got)
		}
	}
	if got := render("a", lyn.Attr{Name: "ping", Value: "/track javascript:x"}); !strings.Contains(got, "about:invalid") {
		t.Fatalf("ping not sanitised: %s", got)
	}
	if got := render("a", lyn.Attr{Name: "ping", Value: "/t1 /t2"}); !strings.Contains(got, `ping="/t1 /t2"`) {
		t.Fatalf("safe ping changed: %s", got)
	}
	if got := render("a", lyn.Attr{Name: "href", Value: lyn.TrustedURL("javascript:void(0)")}); !strings.Contains(got, `href="javascript:void(0)"`) {
		t.Fatalf("TrustedURL not honoured: %s", got)
	}
	if got := lyn.AttrHTML("title", "javascript:x"); got != ` title="javascript:x"` {
		t.Fatalf("non-URL attr changed: %s", got)
	}
}

func TestRawTextElements(t *testing.T) {
	css := ".a > .b{font-family:'X'}"
	if got := lyn.Render(lyn.Element("style", nil, lyn.Text(css))); got != "<style>"+css+"</style>" {
		t.Fatalf("style escaped: %s", got)
	}
	got := lyn.Render(lyn.Element("style", nil, lyn.Text("a{}</STYLE><script>alert(1)</script>")))
	if strings.Count(strings.ToLower(got), "</style") != 1 {
		t.Fatalf("style breakout: %s", got)
	}
	got = lyn.Render(lyn.Element("script", nil, lyn.Text(`var s = "</script><img onerror=x>"; // <!-- x`), lyn.RawHTML("/*raw*/"), nil))
	if strings.Count(strings.ToLower(got), "</script") != 1 || strings.Contains(got, "<!--") || !strings.Contains(got, `<\/script>`) || !strings.Contains(got, "/*raw*/") {
		t.Fatalf("script breakout: %s", got)
	}
	if got := lyn.Render(lyn.Element("script", nil, lyn.Text("if (a < b && c > d) {}"))); got != "<script>if (a < b && c > d) {}</script>" {
		t.Fatalf("script escaped: %s", got)
	}
	if got := lyn.Render(lyn.Element("div", nil, lyn.Text("<b>"))); got != "<div>&lt;b&gt;</div>" {
		t.Fatalf("div text not escaped: %s", got)
	}
}

func TestSubstrHugeLength(t *testing.T) {
	if got := lyn.Substr("héllo", 1, math.MaxInt); got != "éllo" {
		t.Fatalf("Substr(MaxInt) = %q", got)
	}
	if got := lyn.Substr("hello", -2, math.MaxInt); got != "lo" {
		t.Fatalf("Substr(-2, MaxInt) = %q", got)
	}
	if got := lyn.Substr("hello", 1, 2); got != "el" {
		t.Fatalf("Substr(1,2) = %q", got)
	}
}

func TestUploadNameSanitising(t *testing.T) {
	cases := map[string]string{
		"..\\..\\win.ini":     "win.ini",
		"../../etc/passwd":    "passwd",
		"..":                  "upload.bin",
		".":                   "upload.bin",
		"a/..":                "upload.bin",
		"":                    "upload.bin",
		"   ":                 "upload.bin",
		".htaccess":           "htaccess",
		"evil\x00.php\r\n":    "evil.php",
		"C:\\Users\\x\\a.png": "a.png",
		"report.pdf. . ":      "report.pdf",
		"photo.jpg":           "photo.jpg",
	}
	for in, want := range cases {
		if got := lyn.FakeUploadedFile(in, []byte("x"), "").Name; got != want {
			t.Errorf("FakeUploadedFile(%q).Name = %q, want %q", in, got, want)
		}
	}
	long := strings.Repeat("é", 300) + ".png"
	got := lyn.FakeUploadedFile(long, nil, "").Name
	if len(got) > 255 || !strings.HasSuffix(got, ".png") || !strings.HasPrefix(got, "é") {
		t.Fatalf("long name = %d bytes %q", len(got), got[len(got)-8:])
	}
	longExt := "a." + strings.Repeat("x", 300)
	if got := lyn.FakeUploadedFile(longExt, nil, "").Name; len(got) != 255 {
		t.Fatalf("long ext name = %d bytes", len(got))
	}
}

func TestInvalidBodyError(t *testing.T) {
	type TransferInput struct {
		Amount int `json:"amount"`
	}
	var in TransferInput
	err := json.Unmarshal([]byte(`{"amount":"lots"}`), &in)
	rpcErr := lyn.InvalidBodyError("", err)
	if rpcErr.Status != 400 || rpcErr.Message != `Invalid value for field "amount": expected number` || strings.Contains(rpcErr.Message, "TransferInput") {
		t.Fatalf("InvalidBodyError = %+v", rpcErr)
	}
	if got := lyn.InvalidBodyError("input", err).Message; got != `Invalid value for field "input.amount": expected number` {
		t.Fatalf("prefixed field: %s", got)
	}
	var n []string
	if got := lyn.InvalidBodyError("", json.Unmarshal([]byte(`{}`), &n)).Message; got != "Invalid JSON body: expected array" {
		t.Fatalf("top-level: %s", got)
	}
	var b struct {
		On  *bool          `json:"on"`
		S   string         `json:"s"`
		M   map[string]int `json:"m"`
		Ch  chan int       `json:"-"`
		Any any            `json:"any"`
	}
	for body, want := range map[string]string{
		`{"on":1}`: "boolean", `{"s":1}`: "string", `{"m":1}`: "object",
	} {
		if got := lyn.InvalidBodyError("", json.Unmarshal([]byte(body), &b)).Message; !strings.HasSuffix(got, want) {
			t.Errorf("%s: %s", body, got)
		}
	}
	if got := lyn.InvalidBodyError("x", errors.New("boom")).Message; got != `Invalid value for field "x"` {
		t.Fatalf("field generic: %s", got)
	}
	if got := lyn.InvalidBodyError("", json.Unmarshal([]byte(`{`), &b)).Message; got != "Invalid JSON body" {
		t.Fatalf("syntax: %s", got)
	}
}

// The browser holds an integer beyond 2^53 as a decimal string and sends it as one, also inside a struct, a list or a map.
func TestDecodeArgIntegersInside(t *testing.T) {
	type place struct {
		Shelf *int64 `json:"shelf"`
	}
	type own struct{ json.RawMessage }
	type row struct {
		place
		ID    int64             `json:"id"`
		Total uint64            `json:"total"`
		Code  string            `json:"code"`
		Seen  []int64           `json:"seen"`
		Stock map[string]int    `json:"stock"`
		Text  map[string]string `json:"text"`
		Next  *row              `json:"next"`
		Raw   json.RawMessage   `json:"raw"`
		Small int32             `json:"small"`
	}
	const big = "9007199254740993"
	in := `{"id":"` + big + `","total":"18446744073709551615","code":"` + big + `","seen":[1,"-` + big + `"],"stock":{"b":"` + big + `","a":2},` +
		`"text":{"x":"` + big + `"},"next":{"ID":"` + big + `","shelf":"` + big + `"},"raw":{"b":"` + big + `","a":1},"small":7}`
	var got row
	if err := lyn.DecodeArg([]json.RawMessage{json.RawMessage(in)}, nil, 0, "row", &got); err != nil {
		t.Fatal(err)
	}
	const n = 9007199254740993
	if got.ID != n || got.Total != math.MaxUint64 || got.Code != big || len(got.Seen) != 2 || got.Seen[0] != 1 || got.Seen[1] != -n || got.Stock["b"] != n || got.Stock["a"] != 2 ||
		got.Text["x"] != big || got.Next == nil || got.Next.ID != n || got.Next.Shelf == nil || *got.Next.Shelf != n || string(got.Raw) != `{"b":"`+big+`","a":1}` || got.Small != 7 {
		t.Errorf("%+v", got)
	}
	var list []row
	if err := lyn.DecodeArg(nil, map[string]json.RawMessage{"rows": json.RawMessage(`[{"id":1},{"id":"` + big + `"}]`)}, 0, "rows", &list); err != nil || len(list) != 2 || list[1].ID != n {
		t.Errorf("%v %+v", err, list)
	}
	// What the browser doesn't send stays an error
	for _, in := range []string{`{"id":"5"}`, `{"id":"x"}`, `{"id":"99999999999999999999"}`, `{"id":"` + big + `","small":"` + big + `"}`, `{"id":"` + big + `","seen":5}`, `[]`, `{"id":"` + big + `","stock":[1]}`} {
		if err := lyn.DecodeArg([]json.RawMessage{json.RawMessage(in)}, nil, 0, "row", new(row)); err == nil {
			t.Errorf("%s is accepted", in)
		}
	}
	if err := lyn.DecodeArg([]json.RawMessage{json.RawMessage(`"` + big + `"`)}, nil, 0, "own", new(own)); err != nil {
		t.Error(err)
	}
	// Levels without an end, over a large text, are given up soon (half a second, and ten times that with -race on CI; going on takes minutes)
	deep := strings.Repeat(`{"next":`, 9000) + `{"id":"x","code":"` + strings.Repeat("a", 1<<20) + `"}` + strings.Repeat("}", 9000)
	start := time.Now()
	if err := lyn.DecodeArg([]json.RawMessage{json.RawMessage(deep)}, nil, 0, "row", new(row)); err == nil || time.Since(start) > 15*time.Second {
		t.Errorf("%v after %v", err, time.Since(start))
	}
}

func TestDecodeArgStringIntegers(t *testing.T) {
	pos := []json.RawMessage{json.RawMessage(`"9007199254740993"`), json.RawMessage(`"18446744073709551615"`), json.RawMessage(`"abc"`), json.RawMessage(`" 42 "`)}
	var i64 int64
	if err := lyn.DecodeArg(pos, nil, 0, "id", &i64); err != nil || i64 != 9007199254740993 {
		t.Fatalf("int64 string: %v %d", err, i64)
	}
	var u64 uint64
	if err := lyn.DecodeArg(pos, nil, 1, "id", &u64); err != nil || u64 != math.MaxUint64 {
		t.Fatalf("uint64 string: %v %d", err, u64)
	}
	var n int
	if err := lyn.DecodeArg(pos, nil, 3, "n", &n); err != nil || n != 42 {
		t.Fatalf("int string: %v %d", err, n)
	}
	if err := lyn.DecodeArg(pos, nil, 2, "id", &i64); err == nil {
		t.Fatal("expected error for non-numeric string")
	}
	if err := lyn.DecodeArg(pos, nil, 2, "id", &u64); err == nil {
		t.Fatal("expected error for non-numeric string (uint)")
	}
	var f float64
	if err := lyn.DecodeArg(pos, nil, 0, "f", &f); err == nil {
		t.Fatal("float64 must not accept strings")
	}
	if err := lyn.DecodeArg([]json.RawMessage{json.RawMessage(`true`)}, nil, 0, "id", &i64); err == nil {
		t.Fatal("expected error for bool into int64")
	}
}

func TestRecordCallSeedKeyMatchesJSONStringify(t *testing.T) {
	rc := &lyn.RenderContext{IsIsland: true}
	rc.RecordCall("app.Search", []any{"<a & b>"}, 1)
	if _, ok := rc.Calls[`app.Search:["<a & b>"]`]; !ok {
		t.Fatalf("seed key mismatch: %v", rc.Calls)
	}
	rc.RecordCall("app.Bad", []any{func() {}}, 1)
	if len(rc.Calls) != 1 {
		t.Fatalf("unencodable args must not be seeded: %v", rc.Calls)
	}
}

// Browsers leave control characters in front of an address, and tabs and line breaks anywhere, out of it.
func TestRedirectTargets(t *testing.T) {
	for target, want := range map[string]bool{
		"/orders?page=2#top": true, "orders": true, "": true, "http://app.test/x": true, "https://pay.example/x": true,
		"//other.example": false, `/\other.example`: false, `\\other.example`: false, "\x01//other.example": false, "\x1f\x00//other.example": false,
		"/\t/other.example": false, "/\n/other.example": false, " //other.example": false, "ht\ntps://other.example": false,
		"https://other.example": false, "https:other.example": false, "javascript:alert(1)": false, "\x01javascript:alert(1)": false,
	} {
		if got := lyn.SafeRedirectTarget(target, "app.test", []string{"pay.example"}); got != want {
			t.Errorf("%q = %v", target, got)
		}
	}
}
