package dev

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func countReloadBinaries(t *testing.T, dir string) int {
	t.Helper()
	m, _ := filepath.Glob(filepath.Join(dir, ".lyn-cache", "lyn-dev-app-*"))
	return len(m)
}

func waitHTTP(t *testing.T, url string, hdr map[string]string, want func(int, string) bool, timeout time.Duration) bool {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		req, _ := http.NewRequest("GET", url, nil)
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		if resp, err := http.DefaultClient.Do(req); err == nil {
			b, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if want(resp.StatusCode, string(b)) {
				return true
			}
		}
		time.Sleep(60 * time.Millisecond)
	}
	return false
}

// End to end through `lyn serve`: the child app sees the real client via the authenticated
// attribution header, a forwarded remote hop is refused, and hot reloads do not leak binaries.
func TestDevServerE2EStudioAttributionAndBinaryCleanup(t *testing.T) {
	dir := makeMinimalBuildableApp(t)
	mainGo := `package main

import (
	"github.com/lyn-framework/lyn-go/lyn"
	"github.com/lyn-framework/lyn-go/src/dev"
)

func main() {
	app := lyn.FromConfig("lyn.json")
	dev.NewStudio(".", app)
	app.MustRun()
}
`
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(mainGo), 0o644); err != nil {
		t.Fatal(err)
	}
	cache := filepath.Join(dir, ".lyn-cache")
	_ = os.MkdirAll(cache, 0o755)
	stale := filepath.Join(cache, "lyn-dev-app-12345")
	_ = os.WriteFile(stale, []byte("old"), 0o755)

	port, err := pickFreePort()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errCh := make(chan error, 1)
	go func() {
		errCh <- Serve(ctx, ServeOptions{Target: dir, Host: "127.0.0.1", Port: port, Hot: true})
	}()
	base := fmt.Sprintf("http://127.0.0.1:%d", port)

	studioHdr := map[string]string{"X-Lyn-Studio": "1"}
	if !waitHTTP(t, base+"/_lyn/studio/api/overview", studioHdr, func(c int, b string) bool { return c == 200 && strings.Contains(b, `"goVersion"`) }, 30*time.Second) {
		t.Fatal("local developer could not reach Studio through lyn serve")
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatal("stale reload binary from a previous session was not cleaned")
	}
	forwarded := map[string]string{"X-Lyn-Studio": "1", "X-Forwarded-For": "203.0.113.5"}
	if !waitHTTP(t, base+"/_lyn/studio/api/overview", forwarded, func(c int, _ string) bool { return c == http.StatusForbidden }, 5*time.Second) {
		t.Fatal("forwarded remote client must be refused by Studio")
	}
	forged := map[string]string{"X-Lyn-Studio": "1", HeaderDevClient: "203.0.113.9", HeaderDevSecret: "guess"}
	if !waitHTTP(t, base+"/_lyn/studio/api/overview", forged, func(c int, _ string) bool { return c == 200 }, 5*time.Second) {
		t.Fatal("client-supplied attribution headers must be replaced by the proxy")
	}

	for i, v := range []string{"V2", "V3"} {
		src := "package pages\n\nimport \"github.com/lyn-framework/lyn-go/lyn\"\n\nfunc Index() lyn.Node {\n\treturn (<h1>DevServer " + v + "</h1>)\n}\n"
		if err := os.WriteFile(filepath.Join(dir, "ui", "pages", "index.lyng"), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
		if !waitHTTP(t, base+"/", nil, func(c int, b string) bool { return c == 200 && strings.Contains(b, "DevServer "+v) }, 30*time.Second) {
			t.Fatalf("reload %d (%s) never served", i+1, v)
		}
		if n := countReloadBinaries(t, dir); n > 1 {
			t.Fatalf("after reload %d expected at most 1 timestamped binary, found %d", i+1, n)
		}
	}

	cancel()
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Serve did not stop")
	}
	if n := countReloadBinaries(t, dir); n != 0 {
		t.Fatalf("expected reload binaries removed on shutdown, found %d", n)
	}
}
