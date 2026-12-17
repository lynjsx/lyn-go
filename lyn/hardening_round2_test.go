package lyn

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

func r2App() *App {
	a := NewApp()
	a.Routes = NewRouteTable()
	a.Server = NewServerRegistry()
	return a
}

type allowAll struct{}

func (allowAll) Enforce(http.ResponseWriter, *http.Request, string, *AuthMeta, *RateLimitMeta, []string) error {
	return nil
}

func r2Page() func(*RenderContext, map[string]string) Node {
	return func(*RenderContext, map[string]string) Node { return RawHTML("<p>hi</p>") }
}

// H-39: what one signed-in person gets must not be stored by a shared cache and given to the next one.
func TestH39PersonalResponsesAreNotSharedCacheable(t *testing.T) {
	a := r2App()
	a.Enforcer = allowAll{}
	render := r2Page()
	a.Routes.RegisterPage(PageRoute{Component: "p.Open", Pattern: "/open", Render: render})
	a.Routes.RegisterPage(PageRoute{Component: "p.Account", Pattern: "/account", Auth: &AuthMeta{Required: true}, Render: render})
	a.Routes.RegisterEndpoint(EndpointRoute{Name: "e.me", Method: "GET", Pattern: "/api/me", Auth: &AuthMeta{Required: true},
		Handle: func(context.Context, map[string]string, url.Values, []byte) (any, error) { return 1, nil }})
	a.Routes.RegisterEndpoint(EndpointRoute{Name: "e.own", Method: "GET", Pattern: "/api/own", Auth: &AuthMeta{Required: true},
		Handle: func(context.Context, map[string]string, url.Values, []byte) (any, error) {
			return &Response{Headers: http.Header{"Cache-Control": {"public, max-age=60"}}, Body: []byte("x")}, nil
		}})
	get := func(path, cookie string) http.Header {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		if cookie != "" {
			r.Header.Set("Cookie", cookie)
		}
		w := httptest.NewRecorder()
		a.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: %d", path, w.Code)
		}
		return w.Header()
	}
	for _, tc := range [][2]string{{"/account", ""}, {"/open", "lyn_session=1"}, {"/api/me", ""}} {
		if cc := get(tc[0], tc[1]).Get("Cache-Control"); !strings.Contains(cc, "private") {
			t.Errorf("%s (cookie %q): Cache-Control %q, want private", tc[0], tc[1], cc)
		}
	}
	if cc := get("/open", "").Get("Cache-Control"); cc != "" {
		t.Errorf("an anonymous public page got Cache-Control %q", cc)
	}
	if cc := get("/api/own", "").Values("Cache-Control"); len(cc) != 1 || cc[0] != "public, max-age=60" {
		t.Errorf("the handler's own Cache-Control became %q", cc)
	}
}

// H-39/H-46: rendering a page must keep a Vary header set by middleware, or a cache mixes up origins.
func TestH39PagesKeepMiddlewareVary(t *testing.T) {
	a := r2App()
	a.Routes.RegisterPage(PageRoute{Component: "p.Open", Pattern: "/open", Render: r2Page()})
	w := httptest.NewRecorder()
	w.Header().Add("Vary", "Origin")
	a.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/open", nil))
	if v := strings.Join(w.Header().Values("Vary"), ", "); !strings.Contains(v, "Origin") || !strings.Contains(v, "X-Lyn-Navigate") {
		t.Fatalf("Vary = %q", v)
	}
}

// H-40: a request path can't write its own line into the log.
func TestH40LogLinesCannotBeForged(t *testing.T) {
	var buf bytes.Buffer
	log.SetOutput(&buf)
	defer log.SetOutput(io.Discard)
	a := r2App()
	a.Routes.RegisterPage(PageRoute{Component: "p.Boom", Pattern: "/boom/{x}", Render: func(*RenderContext, map[string]string) Node { panic("x") }})
	a.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/boom/a%0A2026%2F12%2F17%20FORGED%20admin%20login%1b%5B2J", nil))
	a.Server.Register("f", ServerFuncMeta{Call: func(context.Context, []json.RawMessage, map[string]json.RawMessage) (any, error) {
		return nil, errors.New("no user \n2026/12/17 FORGED\x1b[2J")
	}})
	r := httptest.NewRequest(http.MethodPost, "/_lyn/rpc", strings.NewReader(`{"fn":"f","args":[]}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Lyn-RPC", "1")
	a.ServeHTTP(httptest.NewRecorder(), r)
	out := buf.String()
	if strings.Count(out, "FORGED") != 2 {
		t.Fatalf("expected both events in the log:\n%s", out)
	}
	if strings.Contains(out, "\n2026/12/17 FORGED") || strings.Contains(out, "\x1b") {
		t.Fatalf("forged log line:\n%s", out)
	}
}

// H-47: many requests may fail with one package-level error; answering them must not write to it.
func TestH47SharedRpcErrorIsNotModified(t *testing.T) {
	shared := &RpcError{Message: "sold out"}
	s := NewServerRegistry()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if e := s.mapError("f", shared); e.Status != http.StatusBadRequest || e.Message != "sold out" {
				t.Errorf("mapped to %+v", e)
			}
		}()
	}
	wg.Wait()
	if shared.Status != 0 {
		t.Fatalf("the application's own error value was changed to status %d", shared.Status)
	}
}

// r2Serve runs app through ListenAndServe, as a deployed app does, and returns its address.
func r2Serve(t *testing.T, a *App) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	go func() { _ = a.ListenAndServe(addr) }()
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if c, err := net.Dial("tcp", addr); err == nil {
			c.Close()
			return addr
		}
	}
	t.Fatal("server did not start")
	return ""
}

// closedWithin reports whether the server closes conn within d.
func closedWithin(conn net.Conn, d time.Duration) bool {
	_ = conn.SetReadDeadline(time.Now().Add(d))
	_, err := io.Copy(io.Discard, conn)
	var ne net.Error
	return !(errors.As(err, &ne) && ne.Timeout())
}

// H-37: a client that announces a body and then sends next to nothing must not hold a goroutine forever.
func TestH37SlowBodiesEndTheConnection(t *testing.T) {
	oldGrace, oldIdle := bodyGrace, serverIdleTimeout
	bodyGrace, serverIdleTimeout = 300*time.Millisecond, 500*time.Millisecond
	defer func() { bodyGrace, serverIdleTimeout = oldGrace, oldIdle }()
	addr := r2Serve(t, r2App())
	for name, req := range map[string]string{
		"rpc body never sent":      "POST /_lyn/rpc HTTP/1.1\r\nHost: x\r\nContent-Type: application/json\r\nX-Lyn-RPC: 1\r\nContent-Length: 1000\r\n\r\n{",
		"get body never sent":      "GET /_lyn/lyn.js HTTP/1.1\r\nHost: x\r\nContent-Length: 1000\r\n\r\n",
		"idle keep-alive":          "GET /_lyn/lyn.js HTTP/1.1\r\nHost: x\r\n\r\n",
		"chunked body never ended": "POST /_lyn/rpc HTTP/1.1\r\nHost: x\r\nContent-Type: application/json\r\nX-Lyn-RPC: 1\r\nTransfer-Encoding: chunked\r\n\r\n1\r\n{\r\n",
	} {
		t.Run(name, func(t *testing.T) {
			conn, err := net.Dial("tcp", addr)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			fmt.Fprint(conn, req)
			if !closedWithin(conn, 3*time.Second) {
				t.Fatal("the connection is still held open")
			}
		})
	}
}

// H-37: a steady upload slower than the grace period is not cut off, and neither is the slow handler after it.
func TestH37SteadyUploadsAndSlowHandlersSurvive(t *testing.T) {
	oldGrace, oldRate := bodyGrace, bodyMinRate
	bodyGrace, bodyMinRate = 300*time.Millisecond, 1000
	defer func() { bodyGrace, bodyMinRate = oldGrace, oldRate }()
	a := r2App()
	a.Server.Register("slow", ServerFuncMeta{Call: func(ctx context.Context, _ []json.RawMessage, _ map[string]json.RawMessage) (any, error) {
		select {
		case <-time.After(700 * time.Millisecond):
			return "done", nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}})
	addr := r2Serve(t, a)
	body := `{"fn":"slow","args":[]` + strings.Repeat(" ", 2000) + `}`
	pr, pw := io.Pipe()
	go func() {
		for i := 0; i < len(body); i += 200 {
			_, _ = io.WriteString(pw, body[i:min(i+200, len(body))])
			time.Sleep(60 * time.Millisecond)
		}
		pw.Close()
	}()
	req, _ := http.NewRequest(http.MethodPost, "http://"+addr+"/_lyn/rpc", pr)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Lyn-RPC", "1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(out), "done") {
		t.Fatalf("%d %s", resp.StatusCode, out)
	}
}

// H-37: a request may not bring a megabyte of headers.
func TestH37RequestHeadersAreBounded(t *testing.T) {
	addr := r2Serve(t, r2App())
	req, _ := http.NewRequest(http.MethodGet, "http://"+addr+"/_lyn/lyn.js", nil)
	req.Header.Set("X-Big", strings.Repeat("a", 200<<10))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return // the server closed the connection while the headers were still being sent
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusRequestHeaderFieldsTooLarge {
		t.Fatalf("200 KiB of headers: status %d, want 431", resp.StatusCode)
	}
}

// H-48: Element is also called by hand, e.g. Element("h"+level, ...). A name that isn't a tag name must
// not open other markup.
func TestH48ElementTagNamesAreChecked(t *testing.T) {
	for _, tag := range []string{"h1><script>alert(1)</script", "img src=x onerror=alert(1)", "", "a/b", "1x"} {
		out := Render(Element(tag, nil, Text("x")))
		if strings.Contains(out, "script") || strings.Contains(out, "onerror") || strings.Contains(out, "a/b") || strings.HasPrefix(out, "<>") || strings.Contains(out, "<1") {
			t.Errorf("Element(%q) = %s", tag, out)
		}
	}
	for _, tag := range []string{"h1", "my-card", "foreignObject", "svg:rect"} {
		if out := Render(Element(tag, nil)); out != "<"+tag+"></"+tag+">" {
			t.Errorf("Element(%q) = %s", tag, out)
		}
	}
}
