package lyn

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// sendAll sends a request with a body of size bytes over a socket as many browsers do: all of it first, then it
// reads. It returns the answer's status and body.
func sendAll(t *testing.T, addr, head string, size int, pause time.Duration) (int, string) {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
	fmt.Fprintf(conn, "%sHost: %s\r\nContent-Length: %d\r\n\r\n", head, addr, size)
	chunk := []byte(strings.Repeat("a", 64<<10))
	for sent := 0; sent < size; sent += len(chunk) {
		if _, err := conn.Write(chunk); err != nil {
			return 0, "while sending: " + err.Error()
		}
		if sent == size/2/len(chunk)*len(chunk) {
			time.Sleep(pause)
		}
	}
	res, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		return 0, "while reading: " + err.Error()
	}
	body, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(body)
}

// The answer to a body that is too large reaches a visitor who first sends all of it, also a slow one.
func TestTooLargeReachesTheVisitor(t *testing.T) {
	app := NewApp()
	app.Routes = NewRouteTable()
	server := httptest.NewServer(app)
	defer server.Close()
	addr := strings.TrimPrefix(server.URL, "http://")
	refused := func(context.Context, map[string]string, url.Values, []byte) (any, error) { return "no", nil }
	for _, name := range []string{"small", "members"} {
		ep := EndpointRoute{Method: "POST", Pattern: "/bigbody/" + name, Name: "bigbody." + name, Handle: refused}
		if name == "members" {
			ep.Middleware = []string{"bigbody.no"} // (there is no middleware of this name)
		}
		app.Routes.RegisterEndpoint(ep)
	}
	for path, want := range map[string]int{"/bigbody/small": http.StatusRequestEntityTooLarge, "/bigbody/members": http.StatusInternalServerError, "/bigbody/none": http.StatusMethodNotAllowed} {
		for _, kind := range []string{"application/json", "multipart/form-data; boundary=x"} {
			if path == "/bigbody/small" && kind != "application/json" {
				continue // (nobody reads its uploads)
			}
			if status, body := sendAll(t, addr, "POST "+path+" HTTP/1.1\r\nContent-Type: "+kind+"\r\n", 8<<20, 0); status != want {
				t.Errorf("%s %s: %d %.200s", path, kind, status, body)
			}
		}
	}
	for _, pause := range []time.Duration{0, time.Second} {
		if status, body := sendAll(t, addr, "POST /_lyn/rpc HTTP/1.1\r\nContent-Type: application/json\r\nX-Lyn-Rpc: 1\r\n", 8<<20, pause); status != http.StatusRequestEntityTooLarge || !strings.Contains(body, "too large") {
			t.Errorf("after a pause of %v: %d %s", pause, status, body)
		}
	}
}
