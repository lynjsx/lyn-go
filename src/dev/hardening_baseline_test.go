package dev

// Regression tests for the cross-port hardening baseline (reports/hardening-baseline.md).

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/lynjsx/lyn-go/lyn"
)

// H-01: /_lyn/hmr on the dev server is served to the local developer only.
func TestBaselineHMRLocalOnly(t *testing.T) {
	ds := &DevServer{hub: NewHMRHub("code", "css")}
	get := func(mut func(*http.Request)) int {
		req := localDevReq(http.MethodGet, "/_lyn/hmr")
		mut(req)
		rec := httptest.NewRecorder()
		ds.ServeHTTP(rec, req)
		return rec.Code
	}
	if code := get(func(*http.Request) {}); code != http.StatusOK {
		t.Fatalf("local HMR request refused: %d", code)
	}
	for name, mut := range map[string]func(*http.Request){
		"remote peer":        func(r *http.Request) { r.RemoteAddr = "203.0.113.9:4444" },
		"spoofed XFF":        func(r *http.Request) { r.RemoteAddr = "203.0.113.9:4444"; r.Header.Set("X-Forwarded-For", "127.0.0.1") },
		"DNS rebinding Host": func(r *http.Request) { r.Host = "evil.example:8080" },
		"cross-origin":       func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") },
		"cross-site fetch":   func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") },
		"proxied remote":     func(r *http.Request) { r.Header.Set("X-Forwarded-For", "198.51.100.7") },
	} {
		if code := get(mut); code != http.StatusForbidden {
			t.Errorf("%s: got %d, want 403", name, code)
		}
	}
}

// H-01/H-02: Studio is never enabled in production, even with LYN_STUDIO=1 and a Hot App.
func TestBaselineStudioOffInProduction(t *testing.T) {
	app := &lyn.App{Hot: true, Debug: true}
	t.Setenv(EnvStudio, "1")
	if !StudioEnabled(app) {
		t.Fatal("Studio should be on in dev with LYN_STUDIO=1")
	}
	t.Setenv("LYN_ENV", "production")
	if StudioEnabled(app) {
		t.Fatal("Studio enabled in production")
	}
	if s := NewStudio(t.TempDir(), app); s.Enabled() || app.OnPanic != nil {
		t.Fatal("NewStudio installed hooks in production")
	}
}
