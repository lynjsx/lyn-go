package lyn_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/lyn"
)

// mountedApp has /, /cart, /shop (named as its own folder) and /account, which sends guests to /login.
func mountedApp(t *testing.T, base string) *lyn.App {
	t.Helper()
	a := lyn.NewApp()
	a.Routes, a.SPA, a.Debug = lyn.NewRouteTable(), true, false
	a.Enforcer = guestEnforcer{}
	t.Cleanup(func() { a.Mount("") })
	a.Mount(base)
	page := func(name, pattern string, auth *lyn.AuthMeta) {
		a.Routes.RegisterPage(lyn.PageRoute{Component: "pages." + name, Pattern: pattern, Auth: auth, Render: func(rc *lyn.RenderContext, _ map[string]string) lyn.Node {
			return lyn.Element("p", nil, lyn.Text(name+" at "+rc.PagePath()+" cart="+rc.PageURL("pages.Cart")+" shop="+rc.PageURL("pages.Shop")+" home="+lyn.URL("/")))
		}})
	}
	page("Home", "/", nil)
	page("Cart", "/cart", nil)
	page("Shop", "/shop", nil)
	page("Login", "/login", nil)
	page("Account", "/account", &lyn.AuthMeta{Required: true, Redirect: "/login"})
	page("Host", "/host", &lyn.AuthMeta{Required: true, Redirect: "/hostlogin"})
	return a
}

// guestEnforcer is the enforcer of src/auth for a visitor who isn't signed in.
type guestEnforcer struct{}

func (guestEnforcer) Enforce(_ http.ResponseWriter, _ *http.Request, _ string, auth *lyn.AuthMeta, _ *lyn.RateLimitMeta, _ []string) error {
	if auth != nil && auth.Required {
		return lyn.NewRpcError("Unauthenticated", http.StatusUnauthorized)
	}
	return nil
}

func mountedGet(h http.Handler, target string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", target, nil)
	r.Header.Set("Accept", "text/html")
	h.ServeHTTP(w, r)
	return w
}

func TestMountServesTheAppInAFolder(t *testing.T) {
	a := mountedApp(t, "/shop/")
	var seen []string
	a.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			seen = append(seen, r.URL.Path)
			next.ServeHTTP(w, r)
		})
	})
	// The router around it: its own pages, and Lyn below /shop
	mux := http.NewServeMux()
	mux.HandleFunc("/cart", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("host cart")) })
	mux.Handle("/shop", a)
	mux.Handle("/shop/", a)

	for target, want := range map[string]string{
		"/shop":      "Home at / cart=/shop/cart shop=/shop/shop home=/shop<",
		"/shop/":     "Home at / ",
		"/shop/cart": "Cart at /cart ",
		"/shop/shop": "Shop at /shop ",
		"/cart":      "host cart",
	} {
		if w := mountedGet(mux, target); w.Code != 200 || !strings.Contains(w.Body.String()+"<", want) {
			t.Errorf("GET %s = %d, want %q in\n%s", target, w.Code, want, w.Body)
		}
	}
	for _, p := range seen {
		if strings.HasPrefix(p, "/shop/") {
			t.Errorf("middleware saw %q, want the app's own path", p)
		}
	}

	body := mountedGet(mux, "/shop/cart").Body.String()
	for _, want := range []string{`<meta name="lyn-rpc" content="/shop/_lyn/rpc">`, `src="/shop/_lyn/lyn.js?v=`, `src="/shop/_lyn/lyn.js?part=nav`} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %s:\n%s", want, body)
		}
	}
	if w := mountedGet(mux, "/shop/_lyn/lyn.js"); w.Code != 200 {
		t.Errorf("runtime script = %d", w.Code)
	}

	// Redirects keep the folder; one to a page of the site around the app is left alone
	for target, want := range map[string]string{
		"/shop/cart/?a=1": "/shop/cart?a=1",
		"/shop//cart":     "/shop/cart",
		"/shop/account":   "/shop/login",
		"/shop/host":      "/hostlogin",
	} {
		if w := mountedGet(a, target); w.Header().Get("Location") != want {
			t.Errorf("GET %s = %d to %q, want %q", target, w.Code, w.Header().Get("Location"), want)
		}
	}
	// Outside the folder nothing is served, whatever the router around it lets through
	for _, target := range []string{"/", "/cart", "/shopping", "/shopping/cart", "/_lyn/lyn.js", "/_lyn/rpc", "/%73hop/cart"} {
		if w := mountedGet(a, target); w.Code != 404 {
			t.Errorf("GET %s = %d %s, want 404", target, w.Code, w.Body)
		}
	}
}

func TestURLAddsTheFolderOnce(t *testing.T) {
	a := mountedApp(t, "/shop")
	for in, want := range map[string]string{
		"/": "/shop", "/cart": "/shop/cart", "/cart?x=1#y": "/shop/cart?x=1#y", "/?q=1": "/shop/?q=1",
		"/shop": "/shop", "/shop/cart": "/shop/cart", "/shop?x=1": "/shop?x=1", "/shopping": "/shop/shopping",
		"https://example.com/": "https://example.com/", "//example.com/x": "//example.com/x", `/\example.com`: `/\example.com`,
		"#top": "#top", "?page=2": "?page=2", "cart": "cart", "": "",
	} {
		if got := lyn.URL(in); got != want {
			t.Errorf("URL(%q) = %q, want %q", in, got, want)
		}
	}
	a.Mount("")
	if lyn.URL("/cart") != "/cart" || lyn.BasePath() != "" {
		t.Error("an app at the root has no folder")
	}
}

func TestMountRefusesOddPaths(t *testing.T) {
	a := mountedApp(t, "")
	for _, base := range []string{"shop", "//shop", "/a//b", "/a/../b", `/a\b`, "/a b", "/a?b", "/a#b", "/<x>", "https://example.com/shop"} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("Mount(%q) didn't panic", base)
				}
			}()
			a.Mount(base)
		}()
	}
}

func TestBasePathFromConfig(t *testing.T) {
	file := filepath.Join(t.TempDir(), "lyn.json")
	if err := os.WriteFile(file, []byte(`{"basePath": "/shop"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	a := lyn.FromConfig(file)
	defer a.Mount("")
	if lyn.BasePath() != "/shop" {
		t.Fatalf("BasePath() = %q", lyn.BasePath())
	}
}

// notFoundWriter is a writer whose status is 404 until somebody writes one, like the one Gin gives NoRoute.
type notFoundWriter struct {
	http.ResponseWriter
	wrote bool
}

func (w *notFoundWriter) WriteHeader(code int) { w.wrote = true; w.ResponseWriter.WriteHeader(code) }
func (w *notFoundWriter) Write(b []byte) (int, error) {
	if !w.wrote {
		w.WriteHeader(http.StatusNotFound)
	}
	return w.ResponseWriter.Write(b)
}

func TestStatusIsWrittenForTheRouterAround(t *testing.T) {
	a := mountedApp(t, "")
	a.Routes.RegisterEndpoint(lyn.EndpointRoute{Method: "GET", Pattern: "/raw", Name: "raw", Handle: func(context.Context, map[string]string, url.Values, []byte) (any, error) {
		return map[string]int{"n": 1}, nil
	}})
	for _, target := range []string{"/", "/raw", "/_lyn/lyn.js"} {
		w := httptest.NewRecorder()
		a.ServeHTTP(&notFoundWriter{ResponseWriter: w}, httptest.NewRequest("GET", target, nil))
		if w.Code != 200 {
			t.Errorf("GET %s = %d, want 200", target, w.Code)
		}
	}
}
