package lyn_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/lyn"
)

// The source maps in dev pages hold the .lyng files, server functions included: they are for the developer.
func TestSourceMapsAreForTheDeveloper(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	t.Setenv("LYN_STUDIO_HOSTS", "")
	t.Setenv("LYN_DEV_PROXY_SECRET", "")
	newApp := func(version string) *lyn.App {
		app := lyn.NewApp()
		app.SetHot(true)
		app.Routes, app.Components = lyn.NewRouteTable(), lyn.NewComponentRegistry()
		app.Components.Register("demo.Counter", "/* plain "+version+" */", "/* readable "+version+" */\n//# sourceMappingURL=data:x")
		page := func(rc *lyn.RenderContext, _ map[string]string) lyn.Node {
			rc = rc.BeginIsland("demo.Counter")
			n := lyn.RenderState(rc, "n", 0)
			return rc.FinishIsland(lyn.Element("p", nil, rc.ReactiveText(0, n)))
		}
		app.Routes.RegisterPage(lyn.PageRoute{Component: "demo.Index", Pattern: "/", Render: page})
		app.Routes.RegisterNotFound(lyn.PageRoute{Component: "demo.Missing", Render: page})
		app.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Cache-Control", "public, max-age=600") // as an app may do for its pages
				next.ServeHTTP(w, r)
			})
		})
		return app
	}
	get := func(app *lyn.App, version, path string, edit func(*http.Request), want bool, who string) {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.RemoteAddr, r.Host = "127.0.0.1:5000", "localhost:8080"
		if edit != nil {
			edit(r)
		}
		w := httptest.NewRecorder()
		app.ServeHTTP(w, r)
		body, code := w.Body.String(), "/* plain "+version+" */"
		if want {
			code = "/* readable " + version + " */"
		}
		if strings.Contains(body, "sourceMappingURL") != want || !strings.Contains(body, code) {
			t.Errorf("%s, %s: source map %v, want %v: %s", who, path, !want, want, body)
		}
		// Nothing may keep one visitor's page for the next
		if h := w.Header(); h.Get("Cache-Control") != "no-store" || h.Get("ETag") != "" || h.Get("Last-Modified") != "" {
			t.Errorf("%s, %s: a cache may keep the page: %v", who, path, h)
		}
		for _, part := range []string{"/_lyn/lyn.js?v=", "part=nav", "part=hmr", `name="lyn-hmr"`} {
			if !strings.Contains(body, part) {
				t.Errorf("%s, %s: no %s in the page", who, path, part)
			}
		}
	}
	header := func(name, value string) func(*http.Request) {
		return func(r *http.Request) { r.Header.Set(name, value) }
	}
	for _, version := range []string{"one", "two"} { // before and after an edit: a new process
		app := newApp(version)
		for _, path := range []string{"/", "/missing"} {
			elsewhere := func() {
				t.Helper()
				get(app, version, path, header("CF-Connecting-IP", "203.0.113.9"), false, "a tunnel's visitor")
				get(app, version, path, func(r *http.Request) { r.RemoteAddr = "192.168.1.20:5000" }, false, "the network")
				get(app, version, path, func(r *http.Request) { r.RemoteAddr = "" }, false, "no address")
				get(app, version, path, func(r *http.Request) { r.Host = "evil.example" }, false, "DNS rebinding")
				get(app, version, path, func(r *http.Request) {
					r.Header.Set("X-Forwarded-For", "203.0.113.9")
					r.Header.Set("X-Lyn-Navigate", "1")
				}, false, "a tunnel's visitor who follows a link")
			}
			elsewhere()
			get(app, version, path, nil, true, "the developer")
			get(app, version, path, header("X-Lyn-Navigate", "1"), true, "the developer who follows a link")
			elsewhere()
		}
	}

	// Behind `lyn serve`, which connects from this computer for everyone: the visitor it names decides
	t.Setenv("LYN_DEV_PROXY_SECRET", "sekret")
	app := newApp("one")
	for _, c := range []struct {
		client, secret string
		want           bool
	}{{"127.0.0.1", "sekret", true}, {"::1", "sekret", true}, {"192.168.1.20", "sekret", false}, {"unknown", "sekret", false}, {"", "sekret", false}, {"127.0.0.1", "guess", false}, {"127.0.0.1", "", false}} {
		get(app, "one", "/", func(r *http.Request) {
			r.Header.Set("X-Lyn-Dev-Client", c.client)
			r.Header.Set("X-Lyn-Dev-Secret", c.secret)
		}, c.want, "lyn serve for "+c.client+" with "+c.secret)
	}
}

// app.HMR is for the developer too, as `lyn serve`'s own hot reload.
func TestAppHotReloadIsForTheDeveloper(t *testing.T) {
	t.Setenv("LYN_DEV_PROXY_SECRET", "")
	app := lyn.NewApp()
	app.HMR = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {})
	for name, c := range map[string]struct {
		peer   string
		header http.Header
		want   int
	}{
		"the developer":      {"127.0.0.1:5000", http.Header{"Sec-Fetch-Site": {"same-origin"}}, 200},
		"another site":       {"127.0.0.1:5000", http.Header{"Sec-Fetch-Site": {"cross-site"}}, 403},
		"a tunnel's visitor": {"127.0.0.1:5000", http.Header{"True-Client-Ip": {"203.0.113.9"}}, 403},
		"the network":        {"192.168.1.20:5000", http.Header{}, 403},
	} {
		r := httptest.NewRequest(http.MethodGet, "/_lyn/hmr", nil)
		r.RemoteAddr, r.Host, r.Header = c.peer, "localhost", c.header
		w := httptest.NewRecorder()
		app.ServeHTTP(w, r)
		if w.Code != c.want {
			t.Errorf("%s: %d, want %d", name, w.Code, c.want)
		}
	}
}
