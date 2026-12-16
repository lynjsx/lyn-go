package dev_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lyn-framework/lyn-go/lyn"
	"github.com/lyn-framework/lyn-go/src/dev"
)

func TestHMRHubJSONFallbackAndStudioEndpoints(t *testing.T) {
	hub := dev.NewHMRHub("abc123", "def456")

	// Non-SSE client gets JSON fingerprint
	w := httptest.NewRecorder()
	hub.ServeHTTP(w, httptest.NewRequest("GET", "/_lyn/hmr", nil))
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"code":"abc123"`) {
		t.Fatalf("unexpected HMR JSON response: %d %s", w.Code, w.Body.String())
	}

	// Studio loopback guard & Overview/Profiler APIs
	app := lyn.NewApp()
	app.SetHot(true)
	studio := dev.NewStudio(".", app)

	// Non-loopback blocked with 403
	reqRemote := httptest.NewRequest("GET", "/_lyn/studio", nil)
	reqRemote.RemoteAddr = "203.0.113.5:1234"
	w = httptest.NewRecorder()
	studio.ServeHTTP(w, reqRemote)
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for remote Studio access, got %d", w.Code)
	}

	// Loopback Studio UI & API
	reqLocal := httptest.NewRequest("GET", "/_lyn/studio", nil)
	reqLocal.RemoteAddr = "127.0.0.1:4321"
	reqLocal.Host = "localhost:8080"
	w = httptest.NewRecorder()
	studio.ServeHTTP(w, reqLocal)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Lyn Studio") || w.Header().Get("X-Frame-Options") != "DENY" {
		t.Fatalf("unexpected Studio HTML: %d", w.Code)
	}

	// Record a request with sensitive header and verify redaction in Profiler API
	reqHit := httptest.NewRequest("GET", "/hello", nil)
	reqHit.Header.Set("Authorization", "Bearer top-secret")
	wHit := httptest.NewRecorder()
	app.ServeHTTP(wHit, reqHit)

	reqProf := httptest.NewRequest("GET", "/_lyn/studio/api/profiler", nil)
	reqProf.RemoteAddr = "127.0.0.1:4321"
	reqProf.Host = "localhost:8080"
	reqProf.Header.Set("X-Lyn-Studio", "1")
	w = httptest.NewRecorder()
	studio.ServeHTTP(w, reqProf)
	if w.Code != 200 {
		t.Fatalf("profiler API failed: %d", w.Code)
	}
	var profResp struct {
		Requests []dev.ProfiledRequest `json:"requests"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &profResp)
	if len(profResp.Requests) == 0 || profResp.Requests[0].Headers["Authorization"] != "••••••••" {
		t.Fatalf("expected redacted Authorization header in profiler, got: %+v", profResp.Requests)
	}
}
