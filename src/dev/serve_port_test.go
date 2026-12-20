package dev

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A taken port is an error, except that --reuse accepts the dev server of the same project.
func TestServePortInUse(t *testing.T) {
	dir := t.TempDir()
	ds := &DevServer{projectDir: dir, hub: NewHMRHub("", "")}
	running := httptest.NewServer(ds)
	defer running.Close()
	other := httptest.NewServer(http.NotFoundHandler())
	defer other.Close()

	serve := func(srv *httptest.Server, target string, reuse bool) error {
		return Serve(t.Context(), ServeOptions{
			Target: target, Host: "127.0.0.1", Port: srv.Listener.Addr().(*net.TCPAddr).Port, Reuse: reuse,
		})
	}
	if err := serve(running, dir, true); err != nil {
		t.Errorf("--reuse with this project's server: %v", err)
	}
	for name, err := range map[string]error{
		"without --reuse": serve(running, dir, false),
		"another project": serve(running, t.TempDir(), true),
		"another program": serve(other, dir, true),
	} {
		if err == nil || !strings.Contains(err.Error(), "already in use") {
			t.Errorf("%s: got %v, want an \"already in use\" error", name, err)
		}
	}
}
