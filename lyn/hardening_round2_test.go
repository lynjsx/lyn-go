package lyn

import (
	"bufio"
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
	"os"
	"path/filepath"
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
			if e := s.mapError(nil, "f", shared); e.Status != http.StatusBadRequest || e.Message != "sold out" {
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

// H-38: a guard in App.Use compares r.URL.Path, so no other spelling of a path may be served as that path:
// "//admin" reached the page while the guard saw something that does not start with "/admin".
func TestH38PathSpellingsDoNotPassAGuard(t *testing.T) {
	a := r2App()
	a.BaseDir = t.TempDir()
	for _, f := range []string{"private/a.txt", "open.txt"} {
		p := filepath.Join(a.BaseDir, "public", filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("SECRET"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	secret := func(*RenderContext, map[string]string) Node { return RawHTML("SECRET") }
	for _, p := range []string{"/", "/admin", "/admin/users"} {
		a.Routes.RegisterPage(PageRoute{Component: "p" + p, Pattern: p, Render: secret})
	}
	a.Routes.RegisterEndpoint(EndpointRoute{Name: "e", Method: "POST", Pattern: "/admin/api",
		Handle: func(context.Context, map[string]string, url.Values, []byte) (any, error) { return "SECRET", nil }})
	a.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if p := r.URL.Path; p == "/" || p == "/admin" || strings.HasPrefix(p, "/admin/") || strings.HasPrefix(p, "/private/") {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	srv := httptest.NewServer(a)
	defer srv.Close()
	// Raw requests: Go's client would tidy the paths first.
	send := func(method, target string) (int, string, string) {
		c, err := net.Dial("tcp", srv.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		fmt.Fprintf(c, "%s %s HTTP/1.1\r\nHost: h\r\nContent-Length: 0\r\nConnection: close\r\n\r\n", method, target)
		res, err := http.ReadResponse(bufio.NewReader(c), nil)
		if err != nil {
			t.Fatalf("%s: %v", target, err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, res.Header.Get("Location"), string(b)
	}
	for _, target := range []string{
		"/", "/admin", "/admin/", "//admin", "///admin", "//admin/", "//admin/users", "/admin//users", "/%61dmin", "/%2Fadmin",
		"/admin%0A", "/admin%20", "/admin%00", "/admin%2F", "/admin;x", "/./admin", "/x/../admin", "/%2e/admin", "/%5Cadmin",
		"http://h", "http://h?x=1", "http://h//admin", "http://h/",
		"//private/a.txt", "/private//a.txt", "/%2Fprivate/a.txt", "/private/a.txt/", "/./private/a.txt", "/x/../private/a.txt",
	} {
		if code, _, body := send("GET", target); code == 200 || strings.Contains(body, "SECRET") {
			t.Errorf("GET %s passed the guard: %d %.40q", target, code, body)
		}
	}
	if code, _, body := send("POST", "//admin/api"); code == 200 || strings.Contains(body, "SECRET") {
		t.Errorf("POST //admin/api passed the guard: %d %.40q", code, body)
	}
	// The other spellings lead to the plain path, on this host.
	for target, want := range map[string]string{
		"//admin?a=1&b=%2F": "/admin?a=1&b=%2F", "//open.txt?v=2": "/open.txt?v=2", "//evil.com/%2e%2e": "/evil.com/%2e%2e",
		"//evil.com": "/evil.com", "///evil.com/x": "/evil.com/x", "//%5Cevil.com": "/%5Cevil.com",
	} {
		if code, loc, _ := send("GET", target); code != http.StatusPermanentRedirect || loc != want {
			t.Errorf("GET %s = %d to %q, want 308 to %q", target, code, loc, want)
		}
	}
	if code, _, body := send("GET", "/open.txt"); code != 200 || body != "SECRET" {
		t.Errorf("a plain static file: %d %q", code, body)
	}
}

// CORS adds Vary: Origin before the handler runs; a handler's own Vary must not replace it.
func TestH39HandlerVaryKeepsTheMiddlewares(t *testing.T) {
	a := r2App()
	a.Routes.RegisterEndpoint(EndpointRoute{Name: "e", Method: "GET", Pattern: "/api/x",
		Handle: func(context.Context, map[string]string, url.Values, []byte) (any, error) {
			return &Response{Headers: http.Header{"Vary": {"Accept"}}, Body: []byte("x")}, nil
		}})
	w := httptest.NewRecorder()
	w.Header().Add("Vary", "Origin")
	a.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/x", nil))
	if v := strings.Join(w.Header().Values("Vary"), ", "); !strings.Contains(v, "Origin") || !strings.Contains(v, "Accept") {
		t.Errorf("Vary = %q", v)
	}
}

// H-48: a value from data in a style map stays inside its property, on the server as in the browser
// (TestClassStyleMapParity checks that both write the same text).
func TestH48StyleMapValuesStayInTheirProperty(t *testing.T) {
	for _, tc := range []struct {
		v    any
		want string
	}{
		{map[string]string{"color": "red; position: fixed"}, `color:red\; position: fixed`},
		{map[string]any{"color": "red;position:fixed", "top": 0}, `color:red\;position:fixed;top:0`},
		{map[string]string{"color;position:fixed;x": "red"}, `color\;position:fixed\;x:red`},
		{map[string]string{"a": `x\; y`, "b": `x\\; y`, "c": `end\`}, `a:x\; y;b:x\\\; y;c:end\\`},
		{map[string]string{"color": "red", "width": "calc(1px + 2px)", "--x": `"a b"`}, `--x:"a b";color:red;width:calc(1px + 2px)`},
		{"color: red; top: 0", "color: red; top: 0"}, // a string is the author's whole style
	} {
		if got := formatStyle(tc.v); got != tc.want {
			t.Errorf("%v = %q, want %q", tc.v, got, tc.want)
		}
	}
}

// H-48: <object data="javascript:..."> runs like a link's href.
func TestH48ObjectDataIsAURL(t *testing.T) {
	for val, want := range map[any]string{
		"java\tscript:alert(1)":       ` data="` + UnsafeURLReplacement + `"`,
		"data:text/html,<script>":     ` data="` + UnsafeURLReplacement + `"`,
		"/files/a.pdf":                ` data="/files/a.pdf"`,
		`{"a":1}`:                     ` data="{&#34;a&#34;:1}"`,
		TrustedURL("data:text/html,"): ` data="data:text/html,"`,
	} {
		if got := AttrHTML("data", val); got != want {
			t.Errorf("data=%q: %s, want %s", val, got, want)
		}
	}
	if got := AttrHTML("data-id", "javascript:x"); got != ` data-id="javascript:x"` {
		t.Errorf("data-id: %s", got)
	}
}

// H-48: html={...} marks its element, so that the browser leaves the HTML alone (src/runtime tests).
func TestH48TrustedHTMLIsMarked(t *testing.T) {
	got := Render(Element("p", []Attr{{Name: "html", Value: "<b>x</b>"}, {Name: "class", Value: "c"}}))
	if got != `<p data-pe-html="" class="c"><b>x</b></p>` {
		t.Error(got)
	}
	if got := Render(Element("p", []Attr{{Name: "html", Value: nil}})); got != `<p data-pe-html=""></p>` {
		t.Error(got)
	}
}
