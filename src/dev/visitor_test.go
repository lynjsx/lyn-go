package dev

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
)

// What visitors of a tunnel (or a proxy) on the developer's computer send: the tunnel's own name, or the Host
// rewritten to localhost, with each header it may name them in. The connection itself comes from 127.0.0.1.
var tunnelVisitors = map[string]map[string]string{
	"its own name":                       {"Host": "abc.example-tunnel.dev", "X-Forwarded-For": "203.0.113.9", "Origin": "https://abc.example-tunnel.dev"},
	"Host rewritten":                     {"X-Forwarded-For": "203.0.113.9"},
	"a visitor who says 127.0.0.1":       {"X-Forwarded-For": "127.0.0.1, 203.0.113.9"},
	"a tunnel in front of a local proxy": {"X-Forwarded-For": "203.0.113.9:4000, 127.0.0.1"},
	"IPv6":                               {"X-Forwarded-For": "2001:db8::7"},
	"X-Real-IP":                          {"X-Real-IP": "203.0.113.9"},
	"CF-Connecting-IP":                   {"CF-Connecting-IP": "203.0.113.9"},
	"True-Client-IP":                     {"True-Client-IP": "203.0.113.9"},
	"X-Client-IP":                        {"X-Client-IP": "203.0.113.9"},
	"X-Cluster-Client-IP":                {"X-Cluster-Client-IP": "203.0.113.9"},
	"Fly-Client-IP":                      {"Fly-Client-IP": "203.0.113.9"},
	"Forwarded":                          {"Forwarded": `for=127.0.0.1, for="[2001:db8::7]:4711";proto=https`},
	"Forwarded after a quote that is left open": {"Forwarded": `for="127.0.0.1:, for="203.0.113.9:4711";host="localhost:8080"`},
	"the same with a bracket":                   {"Forwarded": `for="[::1], for="[2001:db8::7]:4711"`},
	"the same without quotes of its own":        {"Forwarded": `for="127.0.0.1:, for=203.0.113.9`},
	"more than an address":                      {"X-Forwarded-For": "127.0.0.1:80 203.0.113.9"},
	"an address it hides":                       {"X-Forwarded-For": "unknown"},
	"only the name":                             {"X-Forwarded-Host": "abc.example-tunnel.dev"},
	"another spelling":                          {"X_Forwarded_For": "203.0.113.9"},
	"a third spelling":                          {"X.Forwarded.For": "203.0.113.9"},
	"both, the visitor's own one local":         {"X_Forwarded_For": "127.0.0.1", "X-Forwarded-For": "203.0.113.9"},
	"the other way around":                      {"X_Forwarded_For": "203.0.113.9", "X-Forwarded-For": "127.0.0.1"},
}

var localVisitors = map[string]map[string]string{
	"localhost":     {"Host": "localhost:8080", "Origin": "http://localhost:8080", "Sec-Fetch-Site": "same-origin"},
	"127.0.0.1":     {"Host": "127.0.0.1:8080"},
	"[::1]":         {"Host": "[::1]:8080"},
	"app.localhost": {"Host": "app.localhost"},
	"a local proxy": {"X-Forwarded-For": "127.0.0.1", "X-Forwarded-Host": "localhost:8080", "X-Forwarded-Proto": "http"},
	"another":       {"Forwarded": `for="[::1]:4711";proto=http`, "X-Real-IP": "::ffff:127.0.0.1", "X-Client-IP": "[::1]"},
}

func sendAs(headers map[string]string) func(*http.Request) {
	return func(r *http.Request) {
		r.Header.Del("Origin")
		r.Host = "localhost:8080"
		for name, v := range headers {
			if name == "Host" {
				r.Host = v
			} else {
				r.Header[http.CanonicalHeaderKey(name)] = []string{v}
			}
		}
	}
}

func TestWhoIsAtThisComputer(t *testing.T) {
	t.Setenv(EnvDevProxySecret, "")
	from := func(peer string, headers map[string]string) *http.Request {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = peer
		sendAs(headers)(r)
		return r
	}
	for name, headers := range tunnelVisitors {
		r := from("127.0.0.1:5000", headers)
		if isLocalClient(r) || visitor(r) == "127.0.0.1" || notLocalReason(r) == "" {
			t.Errorf("a tunnel's visitor counts as local: %s", name)
		}
	}
	for name, headers := range localVisitors {
		for peer, want := range map[string]string{"127.0.0.1:5000": "127.0.0.1", "[::1]:5000": "::1", "127.8.9.10:1": "127.8.9.10"} {
			if r := from(peer, headers); !isLocalClient(r) || visitor(r) != want || notLocalReason(r) != "" {
				t.Errorf("%s from %s isn't local (%s)", name, peer, visitor(r))
			}
		}
		// Headers never make someone who connects from elsewhere local
		if r := from("192.168.1.20:5000", headers); isLocalClient(r) || visitor(r) != "192.168.1.20" {
			t.Errorf("%s from the network is local (%s)", name, visitor(r))
		}
	}
	for want, headers := range map[string]map[string]string{
		"203.0.113.9": {"X-Forwarded-For": "198.51.100.1, 203.0.113.9:4711, 127.0.0.1"}, // the last one, which the proxy wrote
		"2001:db8::7": {"Forwarded": `for="[2001:db8::7]:4711"`},
		"unknown":     {"X-Forwarded-Host": "abc.example-tunnel.dev"},
	} {
		if got := visitor(from("127.0.0.1:1", headers)); got != want {
			t.Errorf("visitor of %v = %q, want %q", headers, got, want)
		}
	}
	// The name the app is known by, passed on by a local proxy
	if r := from("127.0.0.1:1", map[string]string{"Host": "myapp.test", "X-Forwarded-Host": "MyApp.test:443"}); !isLocalClient(r) {
		t.Error("a local proxy that passes on the name it was asked for")
	}
	if got := notLocalReason(from("127.0.0.1:1", map[string]string{"X-Forwarded-For": strings.Repeat("9", 5000)})); len(got) > 300 || !strings.Contains(got, "X-Forwarded-For: 999") {
		t.Errorf("reason: %s", got)
	}
}

// Studio and an Admin Console that nothing protects are for the developer, also at an allowed name.
func TestStudioAndTheOpenConsoleStayAtThisComputer(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	t.Setenv(EnvDevProxySecret, "")
	s := contractStudio(t)
	app := lyn.NewApp()
	app.SetHot(true)
	console := parityAdmin(t, AdminOptions{Auth: auth.NewManager(nil), AllowLoopbackDev: lyn.BoolPtr(true)}, app)
	studio := func(headers map[string]string) (int, string) {
		code, _, w := callStudio(t, s, "GET", "overview", "", sendAs(headers))
		return code, w.Body.String()
	}
	admin := func(headers map[string]string) (int, string) {
		r := mkAdminReq(http.MethodGet, "/_lyn/admin/api/schema", nil, true)
		sendAs(headers)(r)
		w := httptest.NewRecorder()
		console.ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
	for name, headers := range localVisitors {
		if code, body := studio(headers); code != 200 {
			t.Errorf("Studio, %s: %d %s", name, code, body)
		}
		if code, body := admin(headers); code != 200 {
			t.Errorf("console, %s: %d %s", name, code, body)
		}
	}
	for _, allowed := range []string{"", "abc.example-tunnel.dev,myapp.test"} {
		t.Setenv(EnvStudioHosts, allowed)
		t.Setenv(EnvAdminHosts, allowed)
		for name, headers := range tunnelVisitors {
			if code, _ := studio(headers); code != 403 {
				t.Errorf("Studio, %s (allowed %q): %d", name, allowed, code)
			}
			if code, _ := admin(headers); code != 403 {
				t.Errorf("console, %s (allowed %q): %d", name, allowed, code)
			}
		}
	}
	// It says why, and a name of the developer's own still works
	for name, ask := range map[string]func(map[string]string) (int, string){"Studio": studio, "console": admin} {
		if _, body := ask(tunnelVisitors["X-Real-IP"]); !strings.Contains(body, "X-Real-Ip: 203.0.113.9") || !strings.Contains(body, "open it at localhost") {
			t.Errorf("%s doesn't say why: %s", name, body)
		}
		if code, body := ask(map[string]string{"Host": "myapp.test", "X-Forwarded-For": "127.0.0.1", "X-Forwarded-Host": "myapp.test"}); code != 200 {
			t.Errorf("%s behind a local proxy: %d %s", name, code, body)
		}
	}
	// A guard decides on its own
	s.Guard = func(*http.Request) bool { return true }
	if code, body := studio(tunnelVisitors["its own name"]); code != 200 {
		t.Errorf("a guard that lets everyone in: %d %s", code, body)
	}
}

// A session that began without a password is good only where, and as long as, that is possible.
func TestQuickSignInSessionsStayHere(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	t.Setenv(EnvDevProxySecret, "")
	hash, err := auth.HashPassword("s3cret-pass")
	if err != nil {
		t.Fatal(err)
	}
	a := quickLoginAdmin(t, AdminOptions{})
	a.Auth.Provider = auth.NewMemoryUserProvider(&auth.User{ID: "1", Name: "Ada", Email: "ada@example.com", Role: "admin", PasswordHash: hash})
	signIn := func(action string, body map[string]any) []*http.Cookie {
		t.Helper()
		w := httptest.NewRecorder()
		a.ServeHTTP(w, mkAdminReq(http.MethodPost, "/_lyn/admin/api/"+action, body, true))
		if w.Code != 200 {
			t.Fatalf("%s: %d %s", action, w.Code, w.Body.String())
		}
		return w.Result().Cookies()
	}
	schema := func(cookies []*http.Cookie, headers map[string]string) int {
		r := mkAdminReq(http.MethodGet, "/_lyn/admin/api/schema", nil, true)
		sendAs(headers)(r)
		for _, c := range cookies {
			r.AddCookie(c)
		}
		w := httptest.NewRecorder()
		a.ServeHTTP(w, r)
		return w.Code
	}
	quick := signIn("dev-login", map[string]any{"id": "1"})
	password := signIn("login", map[string]any{"email": "ada@example.com", "password": "s3cret-pass"})
	if schema(quick, nil) != 200 || schema(password, nil) != 200 {
		t.Fatal("signed in, but not let in")
	}
	// The same cookie at a name that is only allowed, which may be the tunnel's: the password's session goes on
	t.Setenv(EnvAdminHosts, "myapp.test")
	if code := schema(quick, map[string]string{"Host": "myapp.test"}); code != 401 {
		t.Errorf("a quick session at another name: %d", code)
	}
	if code := schema(password, map[string]string{"Host": "myapp.test"}); code != 200 {
		t.Errorf("a password session at another name: %d", code)
	}
	if code := schema(quick, nil); code != 200 {
		t.Errorf("back at localhost: %d", code)
	}
	// A password was set since
	t.Setenv("LYN_ADMIN_PASSWORD", "supersecret")
	if code := schema(quick, nil); code != 401 {
		t.Errorf("a quick session after LYN_ADMIN_PASSWORD was set: %d", code)
	}
	t.Setenv("LYN_ADMIN_PASSWORD", "")

	// A stored session from before they said how they began: a visitor of a tunnel may have made it
	r := httptest.NewRequest("GET", "/", nil)
	for _, c := range quick {
		r.AddCookie(c)
	}
	sess := a.Auth.Sessions.Lookup(r)
	stored, _ := auth.SessionValue[adminSession](sess, adminSessionKey)
	if stored.Via != signedInQuickly {
		t.Fatalf("the session says %q", stored.Via)
	}
	b, _ := json.Marshal(stored)
	var old map[string]any
	_ = json.Unmarshal(b, &old)
	delete(old, "Via")
	sess.Set(adminSessionKey, old)
	if code := schema(quick, nil); code != 401 {
		t.Errorf("a session without a mark: %d", code)
	}
}

// rawRequest sends header lines as they are and returns the status line's code.
func rawRequest(t *testing.T, addr string, lines ...string) int {
	t.Helper()
	conn, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
	head := []string{"GET /_lyn/studio/api/overview HTTP/1.1", "X-Lyn-Studio: 1"}
	if !slices.ContainsFunc(lines, func(l string) bool { return strings.HasPrefix(l, "Host:") }) {
		head = append(head, "Host: localhost:8080")
	}
	_, _ = io.WriteString(conn, strings.Join(append(head, lines...), "\r\n")+"\r\n\r\n")
	res, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		return 0
	}
	defer res.Body.Close()
	return res.StatusCode
}

// Through the real `lyn serve`, open to the network, with what a client can write on the wire.
func TestLynServeTellsTheAppWhoVisits(t *testing.T) {
	dir := makeMinimalBuildableApp(t)
	mainGo := `package main

import (
	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/dev"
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
	ln, err := net.Listen("tcp4", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, ServeOptions{Target: dir, Host: "0.0.0.0", Listener: ln, Hot: true}) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	local := fmt.Sprintf("127.0.0.1:%d", port)
	if !waitHTTP(t, "http://"+local+"/_lyn/studio/api/overview", map[string]string{"X-Lyn-Studio": "1"}, func(c int, _ string) bool { return c == 200 }, 60*time.Second) {
		t.Fatal("the developer can't reach Studio")
	}
	for name, headers := range tunnelVisitors {
		var lines, names []string
		for _, h := range slices.Sorted(maps.Keys(headers)) {
			lines = append(lines, h+": "+headers[h])
			if h != "Host" {
				names = append(names, h)
			}
		}
		if code := rawRequest(t, local, append(lines, "Connection: close")...); code != 403 {
			t.Errorf("%s: %d", name, code)
		}
		// A visitor may ask in Connection that the tunnel's headers be dropped on the way to the app
		if code := rawRequest(t, local, append(lines, "Connection: close, "+strings.Join(names, ", "))...); code != 403 {
			t.Errorf("%s, named in Connection: %d", name, code)
		}
	}
	if code := rawRequest(t, local, "X-Forwarded-For: 203.0.113.9", "Connection: close, X-Forwarded-For, X-Lyn-Dev-Client, X-Lyn-Dev-Secret", "X-Lyn-Dev-Client: 127.0.0.1"); code != 403 {
		t.Errorf("the proxy's own headers named in Connection: %d", code)
	}
	for name, headers := range localVisitors {
		var lines []string
		for h, v := range headers {
			lines = append(lines, h+": "+strings.ReplaceAll(v, ":8080", fmt.Sprintf(":%d", port)))
		}
		if code := rawRequest(t, local, append(lines, "Connection: close")...); code != 200 {
			t.Errorf("%s: %d", name, code)
		}
	}

	// From the network, whatever the headers claim
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		ip, ok := a.(*net.IPNet)
		if !ok || ip.IP.IsLoopback() || ip.IP.To4() == nil || ip.IP.IsLinkLocalUnicast() {
			continue
		}
		lan := net.JoinHostPort(ip.IP.String(), fmt.Sprint(port))
		if c, err := net.DialTimeout("tcp", lan, time.Second); err != nil {
			continue // an interface that is down
		} else {
			c.Close()
		}
		for _, lines := range [][]string{
			{"X-A: b"}, {"X-Forwarded-For: 127.0.0.1"}, {"X_Forwarded_For: 127.0.0.1"}, {"X-Lyn-Dev-Client: 127.0.0.1"},
			{"X-Lyn-Dev-Client: 127.0.0.1", "Connection: close, X-Lyn-Dev-Client, X-Forwarded-For"},
			{"Host: " + lan},
		} {
			if code := rawRequest(t, lan, lines...); code != 403 {
				t.Errorf("from the network with %q: %d", lines, code)
			}
		}
		break
	}
}

// What `lyn serve` passes on is otherwise the request as it came.
func TestLynServePassesTheRequestAsItCame(t *testing.T) {
	var got *http.Request
	app := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = r }))
	defer app.Close()
	target, _ := http.NewRequest("GET", app.URL, nil)
	proxy := newDevProxy(target.URL, "sekret")
	r := httptest.NewRequest("GET", "http://shop.localhost/a%2Fb?x=1;y=2&z=%zz", nil)
	r.RemoteAddr = "127.0.0.1:5000"
	r.Header.Set("X-Forwarded-Proto", "https")
	r.Header.Add("X-Forwarded-For", "127.0.0.1")
	r.Header.Add("X-Forwarded-For", "127.0.0.2")
	proxy.ServeHTTP(httptest.NewRecorder(), r)
	if got == nil || got.Host != "shop.localhost" || got.RequestURI != "/a%2Fb?x=1;y=2&z=%zz" {
		t.Fatalf("%+v", got)
	}
	if got.Header.Get("X-Forwarded-Proto") != "https" || got.Header.Get("X-Forwarded-For") != "127.0.0.1, 127.0.0.2, 127.0.0.1" || len(got.Header.Values("X-Forwarded-For")) != 1 {
		t.Errorf("%v", got.Header)
	}
	if client := got.Header.Get(HeaderDevClient); client != "127.0.0.1" {
		t.Errorf("the developer is %q", client)
	}
	r.Header.Set("X-Real-IP", "203.0.113.9") // what the app logs and counts by is the visitor, not the tunnel
	proxy.ServeHTTP(httptest.NewRecorder(), r)
	if client := got.Header.Get(HeaderDevClient); client != "203.0.113.9" {
		t.Errorf("a tunnel's visitor is %q", client)
	}
}

// WebSockets go through `lyn serve` as before, and their visitor is known too.
func TestLynServePassesWebSocketsOn(t *testing.T) {
	seen := make(chan string, 1)
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- r.Header.Get("Upgrade") + " " + r.Header.Get(HeaderDevClient)
		conn, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
		_ = rw.Flush()
		line, _ := rw.ReadString('\n')
		_, _ = rw.WriteString("got " + line)
		_ = rw.Flush()
	}))
	defer app.Close()
	target, _ := http.NewRequest("GET", app.URL, nil)
	front := httptest.NewServer(newDevProxy(target.URL, "sekret"))
	defer front.Close()
	conn, err := net.Dial("tcp", front.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	_, _ = io.WriteString(conn, "GET /ws HTTP/1.1\r\nHost: localhost\r\nConnection: Upgrade, X-Real-IP\r\nUpgrade: websocket\r\nX-Real-IP: 203.0.113.9\r\n\r\n")
	in := bufio.NewReader(conn)
	res, err := http.ReadResponse(in, nil)
	if err != nil || res.StatusCode != 101 {
		t.Fatalf("%v %v", res, err)
	}
	_, _ = io.WriteString(conn, "hello\n")
	if line, err := in.ReadString('\n'); line != "got hello\n" {
		t.Errorf("%q %v", line, err)
	}
	if got := <-seen; got != "websocket 203.0.113.9" {
		t.Errorf("the app saw %q", got)
	}
}
