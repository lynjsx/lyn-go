package dev

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// nonFlusherWriter implements http.ResponseWriter WITHOUT http.Flusher.
type nonFlusherWriter struct {
	header http.Header
	code   int
	body   bytes.Buffer
}

func (w *nonFlusherWriter) Header() http.Header {
	if w.header == nil {
		w.header = make(http.Header)
	}
	return w.header
}
func (w *nonFlusherWriter) Write(b []byte) (int, error) { return w.body.Write(b) }
func (w *nonFlusherWriter) WriteHeader(statusCode int)  { w.code = statusCode }

// syncFlusherWriter is a race-safe http.ResponseWriter + http.Flusher for SSE testing.
type syncFlusherWriter struct {
	mu      sync.Mutex
	header  http.Header
	buf     bytes.Buffer
	flushed chan struct{}
}

func newSyncFlusherWriter() *syncFlusherWriter {
	return &syncFlusherWriter{
		header:  make(http.Header),
		flushed: make(chan struct{}, 16),
	}
}

func (w *syncFlusherWriter) Header() http.Header { return w.header }
func (w *syncFlusherWriter) WriteHeader(int)     {}
func (w *syncFlusherWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}
func (w *syncFlusherWriter) Flush() {
	select {
	case w.flushed <- struct{}{}:
	default:
	}
}
func (w *syncFlusherWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

func TestHMRHubSSEBroadcastAndSlowClient(t *testing.T) {
	hub := NewHMRHub("code1", "css1")
	if cur := hub.Current(); cur.Code != "code1" || cur.CSS != "css1" {
		t.Fatalf("unexpected initial payload: %+v", cur)
	}

	// Non-SSE client receives JSON
	wJSON := httptest.NewRecorder()
	hub.ServeHTTP(wJSON, httptest.NewRequest("GET", "/_lyn/hmr", nil))
	if wJSON.Code != 200 || !strings.Contains(wJSON.Body.String(), `"code":"code1"`) {
		t.Fatalf("unexpected JSON response: %d %s", wJSON.Code, wJSON.Body.String())
	}

	// SSE Accept header with non-Flusher ResponseWriter falls back to JSON
	nf := &nonFlusherWriter{}
	reqNF := httptest.NewRequest("GET", "/_lyn/hmr", nil)
	reqNF.Header.Set("Accept", "text/event-stream")
	hub.ServeHTTP(nf, reqNF)
	if !strings.Contains(nf.body.String(), `"code":"code1"`) {
		t.Fatalf("expected non-flusher JSON fallback, got %s", nf.body.String())
	}

	// Real SSE streaming client
	ctx, cancel := context.WithCancel(context.Background())
	reqSSE := httptest.NewRequest("GET", "/_lyn/hmr", nil).WithContext(ctx)
	reqSSE.Header.Set("Accept", "text/event-stream")
	sw := newSyncFlusherWriter()

	done := make(chan struct{})
	go func() {
		hub.ServeHTTP(sw, reqSSE)
		close(done)
	}()

	// Wait for initial flush
	select {
	case <-sw.flushed:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for initial SSE flush")
	}

	// Broadcast update and wait for second flush
	hub.Broadcast(HMRPayload{Code: "code2", CSS: "css2", Changed: []string{"index.lyng"}})
	select {
	case <-sw.flushed:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for broadcast SSE flush")
	}

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("SSE handler did not exit on context cancel")
	}

	sseBody := sw.String()
	if !strings.Contains(sseBody, "retry: 1000") || !strings.Contains(sseBody, `"code":"code1"`) || !strings.Contains(sseBody, `"code":"code2"`) {
		t.Fatalf("unexpected SSE stream body:\n%s", sseBody)
	}

	// Slow client channel (full buffer) drops stale frame and keeps newest
	slowCh := make(chan []byte, 1)
	slowCh <- []byte(`{"stale":true}`)
	hub.mu.Lock()
	hub.clients[slowCh] = struct{}{}
	hub.mu.Unlock()

	hub.Broadcast(HMRPayload{Code: "code3", CSS: "css3"})

	hub.mu.Lock()
	delete(hub.clients, slowCh)
	hub.mu.Unlock()

	got := string(<-slowCh)
	if !strings.Contains(got, `"code":"code3"`) {
		t.Fatalf("expected slow client channel to hold latest payload, got %s", got)
	}

	// Unbuffered channel (cap 0) exercises inner default branches cleanly without blocking
	unbufCh := make(chan []byte)
	hub.mu.Lock()
	hub.clients[unbufCh] = struct{}{}
	hub.mu.Unlock()
	hub.Broadcast(HMRPayload{Code: "code4", CSS: "css4"})
	hub.mu.Lock()
	delete(hub.clients, unbufCh)
	hub.mu.Unlock()
}

func TestFingerprintFiles(t *testing.T) {
	dir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(dir, "ui"), 0o755)
	_ = os.MkdirAll(filepath.Join(dir, ".hidden"), 0o755)
	_ = os.MkdirAll(filepath.Join(dir, "node_modules"), 0o755)
	_ = os.MkdirAll(filepath.Join(dir, "vendor"), 0o755)
	locked := filepath.Join(dir, "locked")
	_ = os.MkdirAll(locked, 0o000)
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })

	lynPath := filepath.Join(dir, "ui", "home.lyng")
	_ = os.WriteFile(lynPath, []byte("package ui\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "lyn.json"), []byte(`{}`), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "ui", "home_lyn.go"), []byte("generated"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "lyn_app_gen.go"), []byte("generated"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, ".hidden", "a.lyng"), []byte("ignored"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "node_modules", "b.lyng"), []byte("ignored"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "vendor", "c.lyng"), []byte("ignored"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("ignored"), 0o644)

	hash1, mtimes1 := FingerprintFiles(dir, []string{".lyng", ".go"})
	if len(hash1) != 16 || len(mtimes1) != 2 {
		t.Fatalf("unexpected fingerprint: hash=%q len(mtimes)=%d", hash1, len(mtimes1))
	}

	// Modifying generated or ignored files does not change hash
	_ = os.WriteFile(filepath.Join(dir, "ui", "home_lyn.go"), []byte("generated v2"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("ignored v2"), 0o644)
	hash2, _ := FingerprintFiles(dir, []string{".lyng", ".go"})
	if hash2 != hash1 {
		t.Fatalf("ignored files changed fingerprint: %s != %s", hash2, hash1)
	}

	// Modifying tracked .lyng file changes hash
	_ = os.WriteFile(lynPath, []byte("package ui\n// updated\n"), 0o644)
	hash3, _ := FingerprintFiles(dir, []string{".lyng", ".go"})
	if hash3 == hash1 {
		t.Fatalf("expected fingerprint to change after editing .lyng file")
	}
}
