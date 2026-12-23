package dev

import (
	"bufio"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/compiler"
)

// A visitor who first sends all of a large body sees the development server's answer too: the app's behind the
// proxy, and its own while there is no app.
func TestDevServerAnswersALargeBody(t *testing.T) {
	child := httptest.NewServer(lyn.NewApp())
	defer child.Close()
	u, _ := url.Parse(child.URL)
	ds := &DevServer{hub: NewHMRHub("", "")}
	server := httptest.NewServer(ds)
	defer server.Close()
	ask := func(want int) {
		t.Helper()
		conn, err := net.Dial("tcp", strings.TrimPrefix(server.URL, "http://"))
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
		const size = 8 << 20
		fmt.Fprintf(conn, "POST /_lyn/rpc HTTP/1.1\r\nHost: localhost\r\nX-Lyn-Rpc: 1\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n", size)
		if _, err := conn.Write(make([]byte, size)); err != nil {
			t.Errorf("want %d, sending: %v", want, err)
			return
		}
		res, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil || res.StatusCode != want {
			t.Errorf("want %d: %v %v", want, res, err)
		}
	}
	ask(http.StatusServiceUnavailable)
	proxy := newDevProxy(u, ds.devProxySecret())
	ds.mu.Lock()
	ds.proxy = proxy
	ds.mu.Unlock()
	ask(http.StatusRequestEntityTooLarge)
	ds.mu.Lock()
	ds.compileErr = []*compiler.CompileError{{File: "x.lyng", Line: 1, Message: "bad"}}
	ds.mu.Unlock()
	ask(http.StatusInternalServerError)
}
