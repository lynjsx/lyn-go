package lyn_test

// Regression tests for the cross-port hardening baseline (reports/hardening-baseline.md).

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/lyn"
)

func newBaselineApp(t *testing.T) (*lyn.App, *lyn.RouteTable, *lyn.ServerRegistry) {
	t.Helper()
	rt := lyn.NewRouteTable()
	srv := lyn.NewServerRegistry()
	app := &lyn.App{Routes: rt, Server: srv, Components: lyn.NewComponentRegistry(), Contexts: lyn.NewContextRegistry()}
	app.BaseDir = t.TempDir()
	return app, rt, srv
}

// H-02: production is detected explicitly and wins over Debug/Hot/LYN_HOT.
func TestBaselineProductionDisablesDebugOutput(t *testing.T) {
	t.Setenv("LYN_ENV", "production")
	if !lyn.IsProduction() {
		t.Fatal("LYN_ENV=production not detected")
	}
	t.Setenv("LYN_HOT", "1")
	if a := lyn.NewApp(); a.Hot || a.Debug {
		t.Fatal("LYN_HOT=1 must be ignored in production")
	}

	app, rt, srv := newBaselineApp(t)
	app.Debug, app.Hot = true, true
	hookCalled := false
	app.OnPanic = func(w http.ResponseWriter, _ *http.Request, _ any) { hookCalled = true; w.WriteHeader(599) }
	rt.RegisterPage(lyn.PageRoute{Component: "p.Boom", Pattern: "/boom", Render: func(*lyn.RenderContext, map[string]string) lyn.Node {
		panic("secret panic detail")
	}})
	srv.Debug = true
	srv.Register("app.Fail", lyn.ServerFuncMeta{Call: func(context.Context, []json.RawMessage, map[string]json.RawMessage) (any, error) {
		return nil, os.ErrPermission
	}})

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/boom", nil)
	req.Header.Set("Accept", "text/html")
	app.ServeHTTP(rec, req)
	if hookCalled || rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "secret panic detail") {
		t.Fatalf("production panic leaked: hook=%v %d %s", hookCalled, rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	rpc := httptest.NewRequest(http.MethodPost, "/_lyn/rpc", strings.NewReader(`{"fn":"app.Fail","args":[]}`))
	rpc.Header.Set("Content-Type", "application/json")
	rpc.Header.Set("X-Lyn-Rpc", "1")
	app.ServeHTTP(rec, rpc)
	if strings.Contains(rec.Body.String(), "permission denied") {
		t.Fatalf("production RPC error leaked details: %s", rec.Body.String())
	}

	t.Setenv("LYN_ENV", "")
	t.Setenv("APP_ENV", "Production")
	if !lyn.IsProduction() {
		t.Fatal("APP_ENV=Production not detected")
	}
	t.Setenv("APP_ENV", "staging")
	if lyn.IsProduction() {
		t.Fatal("staging detected as production")
	}
}

// H-05: default security headers, overridable per App, never overriding a handler's own.
func TestBaselineDefaultSecurityHeaders(t *testing.T) {
	app, rt, _ := newBaselineApp(t)
	rt.RegisterPage(lyn.PageRoute{Component: "p.Home", Pattern: "/", Render: func(*lyn.RenderContext, map[string]string) lyn.Node {
		return lyn.Element("p", nil, lyn.Text("hi"))
	}})
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	for k, v := range map[string]string{
		"X-Content-Type-Options":     "nosniff",
		"X-Frame-Options":            "SAMEORIGIN",
		"Referrer-Policy":            "strict-origin-when-cross-origin",
		"Cross-Origin-Opener-Policy": "same-origin",
	} {
		if got := rec.Header().Get(k); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
	if rec.Header().Get("Strict-Transport-Security") != "" {
		t.Error("HSTS must be opt-in")
	}

	app.SecurityHeaders = map[string]string{"X-Frame-Options": "", "Cross-Origin-Opener-Policy": "same-origin-allow-popups", "Permissions-Policy": "camera=()"}
	app.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Referrer-Policy", "no-referrer")
			next.ServeHTTP(w, r)
		})
	})
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	h := rec.Header()
	if h.Get("X-Frame-Options") != "" || h.Get("Cross-Origin-Opener-Policy") != "same-origin-allow-popups" ||
		h.Get("Permissions-Policy") != "camera=()" || h.Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("overrides not applied: %v", h)
	}
}

// H-07: cached Basic credentials do not exempt a cross-site endpoint POST from CSRF checks.
func TestBaselineEndpointCSRFBasicAuthNotExempt(t *testing.T) {
	app, rt, _ := newBaselineApp(t)
	ran := 0
	rt.RegisterEndpoint(lyn.EndpointRoute{Name: "api.Do", Method: http.MethodPost, Pattern: "/api/do",
		Handle: func(context.Context, map[string]string, url.Values, []byte) (any, error) { ran++; return "ok", nil }})
	post := func(authz string) int {
		req := httptest.NewRequest(http.MethodPost, "http://app.test/api/do", strings.NewReader(`{}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "https://evil.example")
		req.Header.Set("Authorization", authz)
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		return rec.Code
	}
	if code := post("Basic dXNlcjpwYXNz"); code != http.StatusForbidden {
		t.Fatalf("cross-site Basic-auth POST got %d, want 403", code)
	}
	if code := post("Bearer abc"); code != http.StatusOK {
		t.Fatalf("Bearer API call got %d, want 200", code)
	}
	if ran != 1 {
		t.Fatalf("handler ran %d times, want 1", ran)
	}
}

// H-08: CR, LF and NUL never reach the wire in headers set by handlers.
func TestBaselineHeaderValuesSanitized(t *testing.T) {
	app, rt, _ := newBaselineApp(t)
	rt.RegisterEndpoint(lyn.EndpointRoute{Name: "api.H", Method: http.MethodGet, Pattern: "/h",
		Handle: func(context.Context, map[string]string, url.Values, []byte) (any, error) {
			return &lyn.Response{Status: 200, Headers: http.Header{"X-Name": {"a\r\nSet-Cookie: evil=1\x00b"}}, Body: []byte("ok")}, nil
		}})
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/h", nil))
	if got := rec.Header().Get("X-Name"); got != "aSet-Cookie: evil=1b" {
		t.Fatalf("header not sanitized: %q", got)
	}
}

// H-09: PageRedirect cannot send users to another site unless the host is allow-listed.
func TestBaselinePageRedirectRejectsCrossOrigin(t *testing.T) {
	app, rt, _ := newBaselineApp(t)
	rt.RegisterPage(lyn.PageRoute{Component: "p.Go", Pattern: "/go", Render: func(rc *lyn.RenderContext, _ map[string]string) lyn.Node {
		rc.PageRedirect(rc.Session.Page.Query.Get("next"))
		return nil
	}})
	try := func(next string) (int, string) {
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://app.test/go?next="+url.QueryEscape(next), nil))
		return rec.Code, rec.Header().Get("Location")
	}
	for _, bad := range []string{"https://evil.example/x", "//evil.example/x", `/\evil.example`, " //evil.example", "javascript:alert(1)", "ftp://app.test/x",
		// What browsers leave out of an address, or read as a slash
		"/\t/evil.example", "/\n/evil.example", "\r\n//evil.example", "\x00//evil.example", "/\x00/evil.example", "\x1f/\t\\evil.example",
		`\\evil.example`, `\/evil.example`, "/\t\\evil.example", "///evil.example", "http:/evil.example", "http:evil.example", "https:///evil.example",
		"ht\ntp://evil.example", "http://app.test@evil.example", `http://evil.example\@app.test`, "http://app.test:80@evil.example", "\x7f//evil.example"} {
		if code, loc := try(bad); code != http.StatusBadRequest || loc != "" {
			t.Errorf("redirect to %q: got %d %q, want 400", bad, code, loc)
		}
	}
	for _, good := range []string{"/dashboard", "http://app.test/ok", "settings?tab=1"} {
		if code, _ := try(good); code != http.StatusFound {
			t.Errorf("redirect to %q: got %d, want 302", good, code)
		}
	}
	// Texts like these in a path of this site stay in it
	for next, want := range map[string]string{"/%09/evil.example": "/%09/evil.example", "/a//evil.example": "/a//evil.example", "/x\t/evil.example": "/x\t/evil.example", "/a/..//evil.example": "/evil.example"} {
		if code, loc := try(next); code != http.StatusFound || strings.ReplaceAll(loc, "//", "/") != strings.ReplaceAll(want, "//", "/") || strings.HasPrefix(loc, "//") {
			t.Errorf("redirect to %q: got %d %q", next, code, loc)
		}
	}
	app.AllowedRedirectHosts = []string{"accounts.example"}
	if code, loc := try("https://accounts.example/login"); code != http.StatusFound || loc != "https://accounts.example/login" {
		t.Fatalf("allow-listed host refused: %d %q", code, loc)
	}
}

// H-10: public/ never serves dotfiles or follows symlinks out of the directory.
func TestBaselinePublicFilesDotfilesAndSymlinks(t *testing.T) {
	app, _, _ := newBaselineApp(t)
	pub := filepath.Join(app.BaseDir, "public")
	outside := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(pub, ".git"), 0o755))
	must(os.MkdirAll(filepath.Join(pub, ".well-known"), 0o755))
	must(os.WriteFile(filepath.Join(pub, "app.css"), []byte("body{}"), 0o644))
	must(os.WriteFile(filepath.Join(pub, ".env"), []byte("APP_KEY=secret"), 0o644))
	must(os.WriteFile(filepath.Join(pub, ".git", "config"), []byte("[core]"), 0o644))
	must(os.WriteFile(filepath.Join(pub, ".well-known", "security.txt"), []byte("Contact: x"), 0o644))
	must(os.WriteFile(filepath.Join(outside, "passwd"), []byte("root:x"), 0o644))
	must(os.Symlink(filepath.Join(outside, "passwd"), filepath.Join(pub, "link.txt")))
	must(os.Symlink(outside, filepath.Join(pub, "dir")))

	get := func(p string) (int, string) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.URL.Path = p
		app.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	if code, body := get("/app.css"); code != http.StatusOK || body != "body{}" {
		t.Fatalf("regular file: %d %q", code, body)
	}
	if code, _ := get("/.well-known/security.txt"); code != http.StatusOK {
		t.Fatalf(".well-known not served: %d", code)
	}
	for _, p := range []string{"/.env", "/.git/config", "/link.txt", "/dir/passwd", "/a/../.env", `/..\.env`} {
		if _, body := get(p); strings.Contains(body, "secret") || strings.Contains(body, "[core]") || strings.Contains(body, "root:x") {
			t.Errorf("%s leaked: %q", p, body)
		}
	}
}

// H-13/H-14: directives fail closed when no PolicyEnforcer exists, and the process-wide
// default enforcer is used when the App has none.
func TestBaselineDirectivesFailClosedWithoutEnforcer(t *testing.T) {
	lyn.SetDefaultPolicyEnforcer(nil)
	app, rt, srv := newBaselineApp(t)
	rt.RegisterPage(lyn.PageRoute{Component: "p.Admin", Pattern: "/admin", Auth: &lyn.AuthMeta{Required: true},
		Render: func(*lyn.RenderContext, map[string]string) lyn.Node { return lyn.Text("admin data") }})
	rt.RegisterPage(lyn.PageRoute{Component: "p.Open", Pattern: "/open",
		Render: func(*lyn.RenderContext, map[string]string) lyn.Node { return lyn.Text("open") }})
	rt.RegisterEndpoint(lyn.EndpointRoute{Name: "api.Limited", Method: http.MethodGet, Pattern: "/api/limited", RateLimit: &lyn.RateLimitMeta{Max: 1, DecaySeconds: 60},
		Handle: func(context.Context, map[string]string, url.Values, []byte) (any, error) { return "limited data", nil }})
	srv.Register("app.Secret", lyn.ServerFuncMeta{Auth: &lyn.AuthMeta{Required: true},
		Call: func(context.Context, []json.RawMessage, map[string]json.RawMessage) (any, error) {
			return "rpc secret", nil
		}})

	do := func(req *http.Request) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		return rec
	}
	if rec := do(httptest.NewRequest(http.MethodGet, "/admin", nil)); rec.Code == http.StatusOK || strings.Contains(rec.Body.String(), "admin data") {
		t.Fatalf("auth page served without enforcer: %d", rec.Code)
	}
	if rec := do(httptest.NewRequest(http.MethodGet, "/api/limited", nil)); rec.Code == http.StatusOK {
		t.Fatalf("rate-limited endpoint served without enforcer: %d", rec.Code)
	}
	rpc := httptest.NewRequest(http.MethodPost, "/_lyn/rpc", strings.NewReader(`{"fn":"app.Secret","args":[]}`))
	rpc.Header.Set("Content-Type", "application/json")
	rpc.Header.Set("X-Lyn-Rpc", "1")
	if rec := do(rpc); strings.Contains(rec.Body.String(), "rpc secret") {
		t.Fatalf("auth RPC ran without enforcer: %s", rec.Body.String())
	}
	if rec := do(httptest.NewRequest(http.MethodGet, "/open", nil)); rec.Code != http.StatusOK {
		t.Fatalf("page without directives must still work: %d", rec.Code)
	}

	calls := 0
	lyn.SetDefaultPolicyEnforcer(enforcerFunc(func() error { calls++; return lyn.NewRpcError("nope", http.StatusUnauthorized) }))
	t.Cleanup(func() { lyn.SetDefaultPolicyEnforcer(nil) })
	if rec := do(httptest.NewRequest(http.MethodGet, "/admin", nil)); rec.Code != http.StatusUnauthorized || calls != 1 {
		t.Fatalf("default enforcer not used: %d calls=%d", rec.Code, calls)
	}
}

type enforcerFunc func() error

func (f enforcerFunc) Enforce(http.ResponseWriter, *http.Request, string, *lyn.AuthMeta, *lyn.RateLimitMeta, []string) error {
	return f()
}

// H-25: attribute names that would break out of the tag are dropped.
func TestBaselineInvalidAttributeNamesDropped(t *testing.T) {
	out := lyn.Render(lyn.Element("a", []lyn.Attr{{Name: `x" onload="alert(1)`, Value: "1"}, {Name: "a b", Value: "1"}, {Name: "data-ok", Value: "1"}}))
	if strings.Contains(out, "onload") || strings.Contains(out, "a b") || !strings.Contains(out, `data-ok="1"`) {
		t.Fatalf("unexpected attributes: %s", out)
	}
}

// H-29: stored extensions come from the sniffed content type, never the client name.
func TestBaselineUploadStoredExtension(t *testing.T) {
	png := append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 32)...)
	cases := []struct {
		name, mime string
		data       []byte
		wantMIME   string
		wantExt    string
	}{
		{"evil.html", "image/png", png, "image/png", "png"},
		{"photo.png", "image/png", []byte("just some text, not an image"), "text/plain", "txt"},
		{"x.png", "text/html", []byte("<html><script>alert(1)</script>"), "text/html", "bin"},
		{"x.svg", "image/svg+xml", []byte("<svg onload=alert(1)>"), "text/plain", "txt"},
		{"data.csv", "text/csv", []byte("a,b\n1,2\n"), "text/csv", "csv"},
	}
	for _, c := range cases {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		h := textproto.MIMEHeader{}
		h.Set("Content-Disposition", `form-data; name="f"; filename="`+c.name+`"`)
		h.Set("Content-Type", c.mime)
		pw, _ := mw.CreatePart(h)
		_, _ = pw.Write(c.data)
		_ = mw.Close()
		form, err := multipart.NewReader(&buf, mw.Boundary()).ReadForm(1 << 20)
		if err != nil {
			t.Fatal(err)
		}
		f, err := lyn.UploadedFileFromHeader("f", form.File["f"][0])
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(f.MIME, c.wantMIME) || f.StoredExtension() != c.wantExt {
			t.Errorf("%s: MIME %q ext %q, want %q %q", c.name, f.MIME, f.StoredExtension(), c.wantMIME, c.wantExt)
		}
	}
}
