package lyn

import (
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
)

// basePath is the folder of the site the app lives in ("/shop"), or "". There is one per process, like the
// registries of pages and functions, so that URL works anywhere.
var basePath atomic.Value

// BasePath returns the path App.Mount set: "" or, for example, "/shop".
func BasePath() string {
	s, _ := basePath.Load().(string)
	return s
}

// URL turns a path of this app ("/cart") into the one the browser needs: with App.Mount("/shop"), "/shop/cart".
// Use it for links, forms and redirects to your own pages. A path that has the base already, and anything that
// isn't a path ("https://...", "#top", "?page=2"), stays as it is. It works in browser code too.
func URL(p string) string {
	base := BasePath()
	if base == "" || !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") || strings.HasPrefix(p, `/\`) || underBase(p, base) {
		return p
	}
	return addBase(p)
}

// addBase is URL for a path known to be the app's own, without the base: "/shop" in an app at /shop is /shop/shop.
func addBase(p string) string {
	base := BasePath()
	if base == "" || !strings.HasPrefix(p, "/") {
		return p
	}
	if p == "/" {
		return base
	}
	return base + p
}

func underBase(p, base string) bool {
	rest, ok := strings.CutPrefix(p, base)
	return ok && (rest == "" || rest[0] == '/' || rest[0] == '?' || rest[0] == '#')
}

// Mount puts the app in a folder of a site that another router serves: app.Mount("/shop"), and give the router the
// app for "/shop" and everything below it, without stripping the prefix. The app's own routes, middleware and
// lyn.PagePath() don't see the folder; links to its pages need lyn.URL. The same as "basePath" in lyn.json.
//
// It panics on a path that isn't a plain folder.
func (a *App) Mount(base string) *App {
	base = strings.TrimRight(base, "/")
	if base != "" {
		u, err := url.Parse(base)
		if err != nil || !strings.HasPrefix(base, "/") || strings.Contains(base, "//") || strings.Contains(base, `\`) ||
			u.Path != base || u.EscapedPath() != base || canonicalRedirectPath(base) != base {
			panic("lyn: Mount needs a plain path such as \"/shop\", not \"" + base + "\"")
		}
	}
	a.basePath = base
	basePath.Store(base)
	return a
}

// stripBase returns r with the base path taken off its URL, or nil when r is for another part of the site.
func (a *App) stripBase(r *http.Request) *http.Request {
	if a.basePath == "" {
		return r
	}
	cut := func(p string) (string, bool) {
		rest, ok := strings.CutPrefix(p, a.basePath)
		if !ok || (rest != "" && rest[0] != '/') {
			return "", false
		}
		if rest == "" {
			rest = "/"
		}
		return rest, true
	}
	p, ok := cut(r.URL.Path)
	if !ok {
		return nil
	}
	r2, u := *r, *r.URL
	u.Path = p
	if u.RawPath != "" {
		if u.RawPath, ok = cut(u.RawPath); !ok {
			return nil // part of the base written as %xx
		}
	}
	r2.URL = &u
	return &r2
}

// routeURL is for a path in a directive (//lyn:auth redirect=/login), where lyn.URL can't be called: one of the
// app's own pages gets the base path, a page of the site around it stays as written.
func (a *App) routeURL(target string) string {
	if a.basePath == "" {
		return target
	}
	path, _, _ := strings.Cut(target, "?")
	if _, _, ok := a.Routes.MatchPage(path); ok {
		return addBase(target)
	}
	return target
}
