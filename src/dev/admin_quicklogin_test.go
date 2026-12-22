package dev

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
)

// Signing in to the Admin Console without a password: only the developer, at this machine, and only while nothing
// says who may come in. The attacker in these tests is a visitor of a tunnel (or a reverse proxy) that runs on the
// developer's machine, so it connects from 127.0.0.1.

// testAdmin is a console without anything configured in the environment.
func testAdmin(t *testing.T, o AdminOptions, app *lyn.App) *Admin {
	t.Helper()
	for _, k := range []string{"LYN_ADMIN_EMAIL", "LYN_ADMIN_USER", "LYN_ADMIN_PASSWORD", "LYN_ADMIN_PASSWORD_HASH", EnvAdminHosts} {
		t.Setenv(k, "")
	}
	o.Permissions = auth.NewPermissionManager(o.Auth)
	a, err := NewAdmin(t.TempDir(), app, o)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func jsonBody(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatalf("not JSON (%d): %s", w.Code, w.Body.String())
	}
	return m
}

func quickLoginAdmin(t *testing.T, o AdminOptions) *Admin {
	t.Helper()
	mgr := auth.NewManager(auth.NewMemoryUserProvider(&auth.User{ID: "1", Name: "Ada", Email: "ada@example.com", Role: "admin"}))
	mgr.Sessions = auth.NewSessionStore()
	o.Auth = mgr
	o.AllowLoopbackDev = lyn.BoolPtr(true)
	app := lyn.NewApp()
	app.SetHot(true)
	return testAdmin(t, o, app)
}

// quickLogin asks a for a session without a password and for the login page, and fails when either gives anything
// away to a caller that must not have it (or doesn't, to one that must).
func quickLogin(t *testing.T, a http.Handler, label string, want bool, edit func(*http.Request)) {
	t.Helper()
	r := mkAdminReq(http.MethodPost, "/_lyn/admin/api/dev-login", map[string]any{"id": "1"}, true)
	page := mkAdminReq(http.MethodGet, "/_lyn/admin/login", nil, false)
	if edit != nil {
		edit(r)
		edit(page)
	}
	w := httptest.NewRecorder()
	a.ServeHTTP(w, r)
	if got := w.Code == http.StatusOK && len(w.Result().Cookies()) > 0; got != want {
		t.Errorf("%s: dev-login = %d with %d cookies, want let in = %v", label, w.Code, len(w.Result().Cookies()), want)
	}
	w = httptest.NewRecorder()
	a.ServeHTTP(w, page)
	if got := strings.Contains(w.Body.String(), "ada@example.com"); got != want {
		t.Errorf("%s: the login page lists the admin accounts = %v (%d), want %v", label, got, w.Code, want)
	}
}

func tunnel(host string) func(*http.Request) {
	return func(r *http.Request) {
		r.Host = host
		r.Header.Set("Origin", "https://"+host)
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		r.Header.Set("X-Forwarded-For", "203.0.113.9")
		r.Header.Set("X-Forwarded-Proto", "https")
	}
}

func TestQuickAdminSignInIsForTheDeveloperOnly(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	t.Setenv(EnvDevProxySecret, "")
	a := quickLoginAdmin(t, AdminOptions{})

	for _, host := range []string{"localhost:8080", "127.0.0.1:8080", "[::1]:8080", "shop.localhost", "LOCALHOST"} {
		quickLogin(t, a, "at "+host, true, func(r *http.Request) { r.Host = host })
	}
	quickLogin(t, a, "tunnel", false, tunnel("abc.trycloudflare.com"))
	quickLogin(t, a, "tunnel that rewrites the Host", false, func(r *http.Request) {
		tunnel("abc.ngrok.app")(r)
		r.Host = "localhost:8080"
		r.Header.Del("Origin")
	})
	// The rule is Studio's: one header that names a visitor elsewhere is enough, one with only this computer's
	// addresses comes from a proxy the developer runs here
	for _, h := range []string{"X-Forwarded-For", "X-Real-IP", "CF-Connecting-IP", "True-Client-IP", "X-Client-IP", "X-Cluster-Client-IP", "Fly-Client-IP", "X_Forwarded_For"} {
		quickLogin(t, a, h+" of a visitor", false, func(r *http.Request) { r.Header[h] = []string{"203.0.113.9"} })
		quickLogin(t, a, h+" of a list with a visitor", false, func(r *http.Request) { r.Header[h] = []string{"127.0.0.1, 203.0.113.9", "127.0.0.1"} })
		quickLogin(t, a, h+" of this computer", true, func(r *http.Request) { r.Header[h] = []string{"127.0.0.1, ::1"} })
	}
	quickLogin(t, a, "Forwarded for a visitor", false, func(r *http.Request) { r.Header.Set("Forwarded", "for=203.0.113.9;host=localhost") })
	quickLogin(t, a, "Forwarded for this computer", true, func(r *http.Request) { r.Header.Set("Forwarded", `for="[::1]:4711";host=localhost`) })
	quickLogin(t, a, "a visitor's name", false, func(r *http.Request) { r.Header.Set("X-Forwarded-Host", "abc.ngrok.app") })
	quickLogin(t, a, "this computer's name", true, func(r *http.Request) { r.Header.Set("X-Forwarded-Host", "localhost:9000") })
	quickLogin(t, a, "another machine", false, func(r *http.Request) { r.RemoteAddr = "192.168.1.9:5000" })
	quickLogin(t, a, "DNS rebinding", false, func(r *http.Request) { r.Host = "evil.example" })
	for _, host := range []string{"localhost.evil.example", "127.0.0.1.evil.example", "", "notlocalhost"} {
		quickLogin(t, a, "Host "+host, false, func(r *http.Request) { r.Host = host })
	}

	// The sign-in checks the visitor itself, not only the console before it
	r := mkAdminReq(http.MethodPost, "/_lyn/admin/api/dev-login", nil, true)
	if !a.isLocalDevQuickLoginAllowed(r) {
		t.Error("the developer may not sign in quickly")
	}
	r.Header.Set("X-Client-IP", "203.0.113.9")
	if a.isLocalDevQuickLoginAllowed(r) {
		t.Error("a visitor elsewhere may sign in quickly")
	}

	// An allowed host name lets the console answer to it, not anybody in without a password
	t.Setenv(EnvAdminHosts, "abc.trycloudflare.com")
	quickLogin(t, a, "allowed tunnel", false, tunnel("abc.trycloudflare.com"))
	quickLogin(t, a, "allowed name without a forwarding header", false, func(r *http.Request) { r.Host = "abc.trycloudflare.com" })
	quickLogin(t, a, "localhost next to an allowed name", true, nil)
	b := quickLoginAdmin(t, AdminOptions{AllowedHosts: []string{"abc.trycloudflare.com"}})
	quickLogin(t, b, "AllowedHosts", false, tunnel("abc.trycloudflare.com"))

	// Not a development server
	off := quickLoginAdmin(t, AdminOptions{})
	off.AllowLoopbackDev = false
	quickLogin(t, off, "AllowLoopbackDev off", false, nil)
	t.Setenv("APP_ENV", "production")
	quickLogin(t, a, "production", false, nil)
}

func TestQuickAdminSignInIsOffOnceSomethingIsConfigured(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	hash, err := auth.HashPassword("s3cret")
	if err != nil {
		t.Fatal(err)
	}
	for name, configure := range map[string]func() *Admin{
		"LYN_ADMIN_PASSWORD": func() *Admin {
			a := quickLoginAdmin(t, AdminOptions{})
			t.Setenv("LYN_ADMIN_PASSWORD", "s3cret")
			return a
		},
		"LYN_ADMIN_PASSWORD_HASH": func() *Admin {
			a := quickLoginAdmin(t, AdminOptions{})
			t.Setenv("LYN_ADMIN_PASSWORD_HASH", hash)
			return a
		},
		"Ability": func() *Admin { return quickLoginAdmin(t, AdminOptions{Ability: "admin.access"}) },
		"Guard": func() *Admin {
			return quickLoginAdmin(t, AdminOptions{Guard: func(*http.Request) bool { return true }})
		},
		"Authenticate": func() *Admin {
			return quickLoginAdmin(t, AdminOptions{Authenticate: func(string, string, *http.Request) (*auth.User, bool) { return nil, false }})
		},
	} {
		a := configure()
		quickLogin(t, a, name, false, nil)
		quickLogin(t, a, name+" through a tunnel", false, tunnel("abc.trycloudflare.com"))
	}
}

// A password must not switch off the Host check of a development server: the check is against pages of other sites
// that reach this machine through DNS rebinding, and those could guess the password from here.
func TestAdminPasswordKeepsTheHostCheckInDevelopment(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	a := quickLoginAdmin(t, AdminOptions{})
	t.Setenv("LYN_ADMIN_PASSWORD", "s3cret")
	login := func(edit func(*http.Request)) (int, map[string]any) {
		r := mkAdminReq(http.MethodPost, "/_lyn/admin/api/login", map[string]any{"email": "admin", "password": "s3cret"}, true)
		edit(r)
		w := httptest.NewRecorder()
		a.ServeHTTP(w, r)
		return w.Code, jsonBody(t, w)
	}
	if code, m := login(tunnel("evil.example")); code != 403 || !strings.Contains(m["error"].(string), "evil.example") {
		t.Errorf("password sign-in at a foreign Host = %d %v, want 403", code, m)
	}
	a.AllowLoopbackDev = false // the app is still being developed
	if code, _ := login(tunnel("evil.example")); code != 403 {
		t.Errorf("without AllowLoopbackDev: password sign-in at a foreign Host = %d, want 403", code)
	}
	a.AllowLoopbackDev = true
	if code, m := login(func(*http.Request) {}); code != 200 || m["ok"] != true {
		t.Errorf("password sign-in on localhost = %d %v", code, m)
	}
	// From the phone next to the computer: an IP address can't be rebound
	if code, m := login(func(r *http.Request) { r.Host = "192.168.1.5:8080"; r.RemoteAddr = "192.168.1.9:4000" }); code != 200 {
		t.Errorf("password sign-in at the computer's address = %d %v", code, m)
	}
	// The tunnel's own name works once it is allowed: with the password
	t.Setenv(EnvAdminHosts, "abc.trycloudflare.com")
	if code, m := login(tunnel("abc.trycloudflare.com")); code != 200 {
		t.Errorf("password sign-in at an allowed name = %d %v", code, m)
	}
	if code, _ := login(tunnel("evil.example")); code != 403 {
		t.Errorf("foreign Host with an allowed name set = %d, want 403", code)
	}
	// On a server (production) the console may be reached by any name the server answers to
	t.Setenv(EnvAdminHosts, "")
	t.Setenv("APP_ENV", "production")
	if code, m := login(func(r *http.Request) { r.Host = "shop.example.com" }); code != 200 {
		t.Errorf("password sign-in in production = %d %v", code, m)
	}
}

// `lyn serve` is a proxy too: the app behind it must tell what it adds from what a tunnel in front of it added.
func TestQuickAdminSignInBehindLynServe(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	a := quickLoginAdmin(t, AdminOptions{})
	t.Setenv(EnvDevProxySecret, "sekret")
	child := httptest.NewServer(a)
	defer child.Close()
	u, _ := url.Parse(child.URL)
	front := httptest.NewServer(newDevProxy(u, "sekret"))
	defer front.Close()
	ask := func(base string, edit func(*http.Request)) (int, string) {
		req, _ := http.NewRequest(http.MethodPost, base+"/_lyn/admin/api/dev-login", strings.NewReader(`{"id":1}`))
		req.Header.Set(AdminHeader, "1")
		if edit != nil {
			edit(req)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(b)
	}
	if code, body := ask(front.URL, nil); code != 200 {
		t.Fatalf("the developer, through lyn serve = %d %s", code, body)
	}
	for name, edit := range map[string]func(*http.Request){
		"tunnel in front": func(r *http.Request) {
			tunnel("abc.trycloudflare.com")(r)
			r.Host = "localhost"
			r.Header.Del("Origin")
		},
		"only CF-Connecting-IP": func(r *http.Request) { r.Header.Set("CF-Connecting-IP", "203.0.113.9") },
	} {
		if code, body := ask(front.URL, edit); code != 403 {
			t.Errorf("%s, through lyn serve = %d %s, want 403", name, code, body)
		}
	}
	if code, body := ask(front.URL, func(r *http.Request) { r.Header.Set("X-Forwarded-For", "127.0.0.1") }); code != 200 {
		t.Errorf("a proxy of the developer's in front of lyn serve = %d %s", code, body)
	}
	// Straight to the app's own port, claiming to be `lyn serve`
	if code, body := ask(child.URL, func(r *http.Request) {
		r.Header.Set("X-Forwarded-For", "127.0.0.1")
		r.Header.Set(HeaderDevClient, "127.0.0.1")
		r.Header.Set(HeaderDevSecret, "guess")
	}); code != 403 {
		t.Errorf("forged attribution = %d %s, want 403", code, body)
	}
}
