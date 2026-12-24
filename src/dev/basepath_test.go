package dev

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/lyn"
)

// Studio and the admin console of an app in a folder call their own addresses in that folder.
func TestStudioAndAdminInAFolder(t *testing.T) {
	app := lyn.NewApp()
	app.Routes, app.Hot = lyn.NewRouteTable(), true
	app.Mount("/shop")
	defer app.Mount("")
	NewStudio(t.TempDir(), app)
	for target, want := range map[string][]string{
		"/shop/_lyn/studio":      {`const API = '/shop/_lyn/studio/api/'`, `fetch('/shop/_lyn/rpc'`, `href="/shop/_lyn/admin"`},
		"/shop/_lyn/admin/login": {`"/shop/_lyn/admin"`},
	} {
		r := httptest.NewRequest("GET", "http://localhost"+target, nil)
		r.RemoteAddr = "127.0.0.1:1234"
		w := httptest.NewRecorder()
		app.ServeHTTP(w, r)
		for _, s := range want {
			if !strings.Contains(w.Body.String(), s) {
				t.Errorf("%s = %d, without %s", target, w.Code, s)
			}
		}
		for _, s := range []string{`const API = '/_lyn/`, `fetch('/_lyn/`, `"/_lyn/admin`, `"/_lyn/studio`} {
			if i := strings.Index(w.Body.String(), s); i >= 0 {
				t.Errorf("%s has an address outside the folder: %s", target, w.Body.String()[i:i+60])
			}
		}
	}
	r := httptest.NewRequest("GET", "http://localhost/shop/_lyn/admin/", nil)
	r.RemoteAddr = "127.0.0.1:1234"
	w := httptest.NewRecorder()
	app.ServeHTTP(w, r)
	if loc := w.Header().Get("Location"); loc != "" && !strings.HasPrefix(loc, "/shop/") {
		t.Errorf("redirect to %q", loc)
	}
}
