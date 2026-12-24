package lyn

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"
)

// The binary of `lyn build` alone: lyn.json and public/ come from it, and files on the disk win.
func TestEmbeddedFiles(t *testing.T) {
	dir := t.TempDir()
	config := filepath.Join(dir, "lyn.json")
	pub := filepath.Join(dir, "public")
	if _, ok := EmbeddedDir(pub); ok {
		t.Fatal("nothing is embedded yet")
	}
	Embed(fstest.MapFS{
		"lyn.json":                       {Data: []byte(`{"name": "Shop", "navigation": "mpa", "port": 9001}`)},
		"public/site.css":                {Data: []byte("body{}")},
		"public/img/a b.txt":             {Data: []byte("hello")},
		"public/.env":                    {Data: []byte("secret")},
		"database/migrations/2026_x.sql": {Data: []byte("-- up")},
	})
	t.Cleanup(func() { Embed(nil) })

	app := FromConfig(config)
	if app.Config.Name != "Shop" || app.SPA || app.Config.Port != 9001 {
		t.Errorf("%+v", app.Config)
	}
	get := func(method, path, tag string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://example.test"+path, nil)
		r.Header.Set("If-None-Match", tag)
		w := httptest.NewRecorder()
		app.ServeHTTP(w, r)
		return w
	}
	first := get("GET", "/site.css", "")
	if first.Code != 200 || first.Body.String() != "body{}" || first.Header().Get("Content-Type") != "text/css; charset=utf-8" {
		t.Errorf("%d %q %v", first.Code, first.Body, first.Header())
	}
	if w := get("GET", "/site.css", first.Header().Get("Etag")); w.Code != http.StatusNotModified {
		t.Errorf("the same file again: %d", w.Code)
	}
	for path, want := range map[string]int{"/img/a%20b.txt": 200, "/img": 404, "/.env": 404, "/%2e%2e/lyn.json": 404, "/lyn.json": 404, "/nope": 404} {
		if w := get("GET", path, ""); w.Code != want {
			t.Errorf("%s: %d, want %d: %s", path, w.Code, want, w.Body)
		}
	}
	if files, ok := EmbeddedDir(app.MigrationsDir()); !ok {
		t.Error("no migrations")
	} else if _, err := files.Open("2026_x.sql"); err != nil {
		t.Error(err)
	}
	for _, missing := range []string{filepath.Join(dir, "nothing"), filepath.Join(dir, "lyn.json"), filepath.Dir(dir) + "-other"} {
		if _, ok := EmbeddedDir(missing); ok {
			t.Errorf("%s has files", missing)
		}
	}

	// On the disk: these count, and only these
	if err := os.MkdirAll(pub, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(pub, "own.css"), []byte("own"), 0o644)
	_ = os.WriteFile(config, []byte(`{"name": "Here"}`), 0o644)
	if app = FromConfig(config); app.Config.Name != "Here" || get("GET", "/own.css", "").Code != 200 || get("GET", "/site.css", "").Code != 404 {
		t.Errorf("%+v", app.Config)
	}
	Embed(fstest.MapFS{}) // without a lyn.json, by a relative path
	if app = FromConfig("no-such-lyn.json"); app.Config.Name != "" {
		t.Errorf("%+v", app.Config)
	}
	Embed(fstest.MapFS{"public/x.txt": {Data: []byte("x")}})
	if _, ok := EmbeddedDir("public"); !ok {
		t.Error("the current folder is the app's when nothing says otherwise")
	}
}

func TestBuiltAppRunsInProduction(t *testing.T) {
	t.Setenv("APP_ENV", "")
	t.Setenv("LYN_ENV", "")
	if IsProduction() {
		t.Fatal("development by default")
	}
	builtFor = "production"
	t.Cleanup(func() { builtFor = "" })
	if !IsProduction() {
		t.Error("a built app is for production")
	}
	t.Setenv("APP_ENV", "local")
	if IsProduction() {
		t.Error("APP_ENV says otherwise")
	}
}

func TestEmptyLists(t *testing.T) {
	for want, args := range map[string][]string{
		"No scheduled tasks.": {"schedule:list"}, "No failed jobs.": {"queue:failed"}, "[]": {"queue:failed", "--json"}, "": {"queue:work"},
	} {
		if got := emptyList(args); got != want {
			t.Errorf("%v: %q", args, got)
		}
	}
}
