package dev

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/compiler"
	"github.com/lynjsx/lyn-go/src/db"
)

func newEnabledStudio(t *testing.T) *Studio {
	t.Helper()
	app := lyn.NewApp()
	app.SetHot(true)
	return NewStudio("", app)
}

func apiReq(path string) *http.Request {
	r := localDevReq("GET", path)
	r.Header.Set("X-Lyn-Studio", "1")
	return r
}

func serve(h http.Handler, r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestStudioHostAllowListBlocksDNSRebinding(t *testing.T) {
	s := newEnabledStudio(t)
	for _, host := range []string{"evil.example:8080", "evil.example", "", "192.168.1.5:8080", "localhost.evil.example"} {
		r := apiReq("/_lyn/studio/api/overview")
		r.Host = host
		if w := serve(s, r); w.Code != http.StatusForbidden {
			t.Fatalf("Host %q: expected 403, got %d", host, w.Code)
		}
		m := apiReq("/_lyn/studio/api/profiler/clear")
		m.Method = http.MethodPost
		m.Host = host
		if w := serve(s, m); w.Code != http.StatusForbidden {
			t.Fatalf("Host %q mutation: expected 403, got %d", host, w.Code)
		}
	}
	for _, host := range []string{"localhost", "localhost:8080", "app.localhost:3000", "127.0.0.1:9", "127.0.0.2", "[::1]:8080", "LOCALHOST.:80"} {
		r := apiReq("/_lyn/studio/api/overview")
		r.Host = host
		if w := serve(s, r); w.Code != http.StatusOK {
			t.Fatalf("Host %q: expected 200, got %d %s", host, w.Code, w.Body.String())
		}
	}
	// Configurable extra hosts via field and env.
	r := apiReq("/_lyn/studio/api/overview")
	r.Host = "devbox:8080"
	if w := serve(s, r); w.Code != http.StatusForbidden {
		t.Fatalf("devbox should be refused by default, got %d", w.Code)
	}
	s.AllowedHosts = []string{"DevBox"}
	if w := serve(s, r); w.Code != http.StatusOK {
		t.Fatalf("AllowedHosts devbox: expected 200, got %d", w.Code)
	}
	s.AllowedHosts = nil
	t.Setenv(EnvStudioHosts, " other , devbox ")
	if w := serve(s, r); w.Code != http.StatusOK {
		t.Fatalf("LYN_STUDIO_HOSTS devbox: expected 200, got %d", w.Code)
	}
	// Guard override still cannot bypass the Host allow-list.
	t.Setenv(EnvStudioHosts, "")
	s.Guard = func(*http.Request) bool { return true }
	if w := serve(s, r); w.Code != http.StatusForbidden {
		t.Fatalf("Guard must not bypass Host check, got %d", w.Code)
	}
}

func TestStudioOriginAndHeaderRequirements(t *testing.T) {
	s := newEnabledStudio(t)
	for _, origin := range []string{"https://evil.example", "null", "http://localhost:3000", "file://", "%%"} {
		r := apiReq("/_lyn/studio/api/overview")
		r.Header.Set("Origin", origin)
		if w := serve(s, r); w.Code != http.StatusForbidden {
			t.Fatalf("Origin %q: expected 403, got %d", origin, w.Code)
		}
	}
	r := apiReq("/_lyn/studio/api/overview")
	r.Header.Set("Origin", "http://localhost:8080")
	if w := serve(s, r); w.Code != http.StatusOK {
		t.Fatalf("same-origin: expected 200, got %d", w.Code)
	}
	// API GETs need X-Lyn-Studio too (old code served them without it).
	r = localDevReq("GET", "/_lyn/studio/api/env")
	r.URL.Path = "/_lyn/studio/api/overview"
	if w := serve(s, r); w.Code != http.StatusForbidden {
		t.Fatalf("GET without X-Lyn-Studio: expected 403, got %d", w.Code)
	}
	r = apiReq("/_lyn/studio/api/overview")
	r.Header.Set("Sec-Fetch-Site", "cross-site")
	if w := serve(s, r); w.Code != http.StatusForbidden {
		t.Fatalf("cross-site fetch: expected 403, got %d", w.Code)
	}
	// The Studio UI sends the header on every API call.
	if !strings.Contains(studioPageFile, `'X-Lyn-Studio': '1'`) {
		t.Fatal("Studio UI must send X-Lyn-Studio on every request")
	}
}

func TestStudioStripsAppWideCORSHeaders(t *testing.T) {
	s := newEnabledStudio(t)
	cors := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Access-Control-Allow-Origin", "*")
			w.Header().Set("Access-Control-Allow-Credentials", "true")
			w.Header().Set("Vary", "Origin")
			next.ServeHTTP(w, r)
		})
	}
	for _, r := range []*http.Request{apiReq("/_lyn/studio/api/overview"), localDevReq("GET", "/_lyn/studio"), localDevReq("GET", "/_lyn/studio/api/overview")} {
		w := serve(cors(s), r)
		for k := range w.Header() {
			if strings.HasPrefix(k, "Access-Control-") {
				t.Fatalf("%s leaked CORS header %s (status %d)", r.URL.Path, k, w.Code)
			}
		}
		if w.Header().Get("Vary") != "Origin" || w.Header().Get("Cross-Origin-Resource-Policy") != "same-origin" {
			t.Fatalf("unexpected headers %v", w.Header())
		}
	}
	// Headers added between Studio's own setup and the first write are stripped too.
	late := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		nw := &noCORSWriter{ResponseWriter: w}
		nw.Header().Set("Access-Control-Allow-Origin", "*")
		_, _ = nw.Write([]byte("x"))
		nw.WriteHeader(http.StatusTeapot) // superfluous call is passed through
		if nw.Unwrap() != w {
			t.Fatal("Unwrap mismatch")
		}
	})
	if w := serve(late, localDevReq("GET", "/")); w.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatal("noCORSWriter must strip headers at first write")
	}
}

func TestStudioProxyClientAttribution(t *testing.T) {
	s := newEnabledStudio(t)
	t.Setenv(EnvDevProxySecret, "per-process-secret")

	viaProxy := func(client, secret string) *http.Request {
		r := apiReq("/_lyn/studio/api/overview")
		r.Header.Set(HeaderDevClient, client)
		r.Header.Set(HeaderDevSecret, secret)
		return r
	}
	if w := serve(s, viaProxy("203.0.113.9", "per-process-secret")); w.Code != http.StatusForbidden {
		t.Fatalf("remote client behind lyn serve: expected 403, got %d", w.Code)
	}
	if w := serve(s, viaProxy("127.0.0.1", "per-process-secret")); w.Code != http.StatusOK {
		t.Fatalf("local client behind lyn serve: expected 200, got %d", w.Code)
	}
	if w := serve(s, viaProxy("[::1]", "per-process-secret")); w.Code != http.StatusOK {
		t.Fatalf("local v6 client behind lyn serve: expected 200, got %d", w.Code)
	}
	if w := serve(s, viaProxy("127.0.0.1", "guess")); w.Code != http.StatusForbidden {
		t.Fatalf("forged attribution: expected 403, got %d", w.Code)
	}
	t.Setenv(EnvDevProxySecret, "")
	if w := serve(s, viaProxy("127.0.0.1", "")); w.Code != http.StatusForbidden {
		t.Fatalf("attribution header without a configured secret: expected 403, got %d", w.Code)
	}
	// Non-loopback RemoteAddr never trusts the header.
	r := viaProxy("127.0.0.1", "")
	r.RemoteAddr = "203.0.113.1:999"
	if w := serve(s, r); w.Code != http.StatusForbidden {
		t.Fatalf("remote RemoteAddr: expected 403, got %d", w.Code)
	}

	// Any same-host proxy: non-loopback forwarding hops deny access.
	for _, hdr := range [][2]string{
		{"X-Forwarded-For", "203.0.113.5"},
		{"X-Forwarded-For", "127.0.0.1, 10.0.0.8"},
		{"X-Real-Ip", "10.0.0.1"},
		{"Forwarded", `for="[2001:db8::1]:4711";proto=https`},
		{"Forwarded", "for=unknown"},
	} {
		r := apiReq("/_lyn/studio/api/overview")
		r.Header.Set(hdr[0], hdr[1])
		if w := serve(s, r); w.Code != http.StatusForbidden {
			t.Fatalf("%s: %s expected 403, got %d", hdr[0], hdr[1], w.Code)
		}
	}
	for _, hdr := range [][2]string{
		{"X-Forwarded-For", "127.0.0.1, ::1"},
		{"Forwarded", `for="[::1]:4711", for=127.0.0.1:80`},
	} {
		r := apiReq("/_lyn/studio/api/overview")
		r.Header.Set(hdr[0], hdr[1])
		if w := serve(s, r); w.Code != http.StatusOK {
			t.Fatalf("%s: %s expected 200, got %d", hdr[0], hdr[1], w.Code)
		}
	}
}

func TestDevProxyStripsAndSetsAttributionHeaders(t *testing.T) {
	var got http.Header
	var mu sync.Mutex
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = r.Header.Clone()
		mu.Unlock()
	}))
	defer backend.Close()
	u, _ := url.Parse(backend.URL)
	proxy := newDevProxy(u, "sekret")

	r := httptest.NewRequest("GET", "/x", nil)
	r.RemoteAddr = "203.0.113.7:5555"
	r.Header.Set(HeaderDevClient, "127.0.0.1")
	r.Header.Set(HeaderDevSecret, "forged")
	serve(proxy, r)
	mu.Lock()
	if got.Get(HeaderDevClient) != "203.0.113.7" || got.Get(HeaderDevSecret) != "sekret" || len(got.Values(HeaderDevClient)) != 1 {
		t.Fatalf("unexpected forwarded attribution headers: %v", got)
	}
	mu.Unlock()
	r2 := httptest.NewRequest("GET", "/x", nil)
	r2.RemoteAddr = "odd-addr"
	serve(proxy, r2)
	mu.Lock()
	defer mu.Unlock()
	if got.Get(HeaderDevClient) != "odd-addr" {
		t.Fatalf("expected raw RemoteAddr fallback, got %q", got.Get(HeaderDevClient))
	}

	ds := &DevServer{}
	if s1, s2 := ds.devProxySecret(), ds.devProxySecret(); s1 == "" || s1 != s2 {
		t.Fatal("expected a stable lazily generated proxy secret")
	}
}

func TestNewStudioDisabledOutsideDevelopment(t *testing.T) {
	t.Setenv(EnvStudio, "")
	app := lyn.NewApp()
	app.SetHot(false)
	s := NewStudio(".", app)
	if s.Enabled() || app.Studio != nil || app.OnPanic != nil || app.OnRequest != nil {
		t.Fatal("NewStudio must not attach anything in production")
	}
	if w := serve(s, apiReq("/_lyn/studio/api/overview")); w.Code != http.StatusNotFound {
		t.Fatalf("disabled Studio must 404, got %d", w.Code)
	}
	s.Migrator = nil // callers can still configure the returned Studio

	t.Setenv(EnvStudio, "1")
	app2 := lyn.NewApp()
	if s2 := NewStudio(".", app2); !s2.Enabled() || app2.Studio == nil {
		t.Fatal("LYN_STUDIO=1 must force-enable Studio")
	}
	t.Setenv(EnvStudio, "off")
	app3 := lyn.NewApp()
	app3.SetHot(true)
	if s3 := NewStudio(".", app3); s3.Enabled() {
		t.Fatal("LYN_STUDIO=off must force-disable Studio")
	}
	t.Setenv(EnvStudio, "bogus")
	app4 := lyn.NewApp()
	app4.Debug = true
	if !StudioEnabled(app4) || StudioEnabled(nil) {
		t.Fatal("Debug enables Studio; nil app does not")
	}
	var nilStudio *Studio
	if nilStudio.Enabled() {
		t.Fatal("nil Studio is not enabled")
	}
}

func TestPanicHookOnlyDetailsForLocalDevelopers(t *testing.T) {
	hook := PanicHook(t.TempDir())
	remote := httptest.NewRequest("GET", "/boom?token=abc", nil)
	remote.RemoteAddr = "203.0.113.4:1000"
	w := httptest.NewRecorder()
	hook(w, remote, "secret detail")
	body := w.Body.String()
	if w.Code != http.StatusInternalServerError || strings.Contains(body, "secret detail") || strings.Contains(body, "goroutine") {
		t.Fatalf("remote client must get a generic 500, got %d %s", w.Code, body)
	}
	rpc := httptest.NewRequest("POST", "/_lyn/rpc", nil)
	rpc.Header.Set("X-Lyn-Rpc", "1")
	w = httptest.NewRecorder()
	hook(w, rpc, "secret detail")
	if !strings.Contains(w.Body.String(), `"error":"Internal Server Error"`) || strings.Contains(w.Body.String(), "secret") {
		t.Fatalf("unexpected JSON generic error: %s", w.Body.String())
	}
	// DNS rebinding: loopback client but foreign Host.
	rebind := localDevReq("GET", "/")
	rebind.Host = "attacker.example"
	w = httptest.NewRecorder()
	hook(w, rebind, "secret detail")
	if strings.Contains(w.Body.String(), "secret detail") {
		t.Fatal("rebinding Host must not see panic details")
	}
	if IsLocalDevRequest(nil) {
		t.Fatal("nil request is never local")
	}
}

func TestDevServerHidesBuildErrorsFromRemoteClients(t *testing.T) {
	ds := &DevServer{projectDir: t.TempDir(), hub: NewHMRHub("a", "b")}
	ds.compileErr = []*compiler.CompileError{{File: "x.lyng", Line: 1, Message: "secret source"}}
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "198.51.100.3:4444"
	w := serve(ds, r)
	if w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), "secret source") || !strings.Contains(w.Body.String(), "in the terminal of the development server") {
		t.Fatalf("expected a plain 500 for remote client, got %d %s", w.Code, w.Body.String())
	}
	ds.compileErr = nil
	ds.buildErr = "go build: secret path"
	w = serve(ds, r)
	if strings.Contains(w.Body.String(), "secret path") {
		t.Fatal("build output leaked to remote client")
	}
}

func TestRedactHeadersAndURL(t *testing.T) {
	h := http.Header{}
	for _, k := range []string{"Authorization", "Proxy-Authorization", "X-Api-Key", "X-Auth-Token", "Cookie", "Set-Cookie", "X-Csrf-Token", "X-Session-Id", "X-Lyn-Dev-Secret"} {
		h.Set(k, "sensitive-value")
	}
	h.Set("Accept", "text/html")
	h.Set("Referer", "https://app.example/cb?code=abc&page=2")
	out := RedactHeaders(h)
	for k, v := range out {
		if strings.Contains(v, "sensitive-value") {
			t.Fatalf("header %s not redacted: %q", k, v)
		}
	}
	if out["Accept"] != "text/html" || out["Referer"] != "https://app.example/cb?code="+redacted+"&page=2" {
		t.Fatalf("unexpected redaction: %v", out)
	}

	cases := map[string]string{
		"/cb?code=abc&state=xyz&page=2#frag":    "/cb?code=" + redacted + "&state=" + redacted + "&page=2#frag",
		"/plain":                                "/plain",
		"/x?flag&api_key=1&Password=p":          "/x?flag&api_key=" + redacted + "&Password=" + redacted,
		"/x?%74oken=1&%zz=2":                    "/x?%74oken=" + redacted + "&%zz=2",
		"/x?signature=s&X-Amz-Signature=t&q=ok": "/x?signature=" + redacted + "&X-Amz-Signature=" + redacted + "&q=ok",
	}
	for in, want := range cases {
		if got := RedactURL(in); got != want {
			t.Errorf("RedactURL(%q) = %q, want %q", in, got, want)
		}
	}

	w := httptest.NewRecorder()
	r := localDevReq("GET", "/reset?token=supersecret&x=1")
	RenderErrorPage(w, r, "Err", "msg", "", 0, "", "")
	if strings.Contains(w.Body.String(), "supersecret") {
		t.Fatal("error page leaked a sensitive query parameter")
	}
	p := NewProfiler()
	p.RecordRequest(lyn.RequestRecord{Path: "/a?token=zzz", Timestamp: time.Now()})
	reqs, _ := p.Snapshot()
	if strings.Contains(reqs[0].Path, "zzz") {
		t.Fatal("profiler leaked a sensitive query parameter")
	}
}

func TestCheckReadOnlySQL(t *testing.T) {
	rejected := []string{
		"PRAGMA foreign_keys=OFF",
		"PRAGMA foreign_keys = OFF",
		"pragma main.user_version = 5",
		"PRAGMA user_version(5)",
		"PRAGMA wal_checkpoint",
		"PRAGMA",
		"PRAGMA main.",
		"PRAGMA 'x'",
		"PRAGMA table_info(users) extra",
		"SELECT * INTO backup FROM users",
		"SELECT 1; DROP TABLE users",
		"SELECT 1;DROP TABLE users",
		"SELECT 1; SELECT 2",
		"WITH d AS (DELETE FROM users RETURNING *) SELECT * FROM d",
		"select load_extension('x')",
		`SELECT 'a\'; DROP TABLE x; --'`,
		"SELECT 1 /*! INTO OUTFILE '/tmp/x' */",
		"SELECT 1 /*+ hint */",
		"/* unterminated",
		"SELECT 'unterminated",
		`SELECT "unterminated`,
		"",
		"   ;",
		"-- only a comment",
		"EXPLAIN ANALYZE DELETE FROM x",
		"ATTACH DATABASE 'x' AS y",
		"(SELECT 1)",
		"SELECT nextval('s')",
		"DELETE FROM users",
		"SELECT * FROM users FOR UPDATE",
		"SELECT pg_sleep(10)",
	}
	for _, q := range rejected {
		if _, err := checkReadOnlySQL(db.DialectSQLite, q); err == nil {
			t.Errorf("expected %q to be rejected", q)
		}
	}
	accepted := map[string]string{
		"SELECT * FROM users":                           "SELECT * FROM users",
		"select 1;":                                     "select 1",
		"SELECT 1; ;":                                   "SELECT 1",
		"SELECT 'a;b' AS x -- trailing; comment":        "SELECT 'a;b' AS x -- trailing; comment",
		`SELECT "update", "a""b" FROM t`:                `SELECT "update", "a""b" FROM t`,
		"PRAGMA table_info(users)":                      "PRAGMA table_info(users)",
		"PRAGMA main.table_info('users');":              "PRAGMA main.table_info('users')",
		"PRAGMA journal_mode":                           "PRAGMA journal_mode",
		"WITH x AS (SELECT 1) SELECT * FROM x":          "WITH x AS (SELECT 1) SELECT * FROM x",
		"VALUES (1)":                                    "VALUES (1)",
		"SELECT [x], `y` FROM t /* note */":             "SELECT [x], `y` FROM t /* note */",
		"SELECT 'it''s'":                                "SELECT 'it''s'",
		"SELECT replace(name, 'a', 'b') FROM users\n\t": "SELECT replace(name, 'a', 'b') FROM users",
		"SELECT naïve FROM t":                           "SELECT naïve FROM t",
		"select count(*) from t where a $1":             "select count(*) from t where a $1",
	}
	for q, want := range accepted {
		got, err := checkReadOnlySQL(db.DialectSQLite, q)
		if err != nil || got != want {
			t.Errorf("checkReadOnlySQL(%q) = %q, %v; want %q", q, got, err, want)
		}
	}
}

// --- read-only transaction recording driver ---

type roDriver struct {
	mu          sync.Mutex
	failRO      bool
	failBegin   bool
	failExec    bool
	failQuery   bool
	readOnly    []bool
	execs       []string
	rollbacks   int
	commits     int
	queryResult [][]driver.Value
	rowsErr     bool
}

type errRows struct{}

func (errRows) Columns() []string              { return []string{"n"} }
func (errRows) Close() error                   { return nil }
func (errRows) Next(dest []driver.Value) error { return errors.New("next failed") }

type roConn struct{ d *roDriver }
type roTx struct{ d *roDriver }

func (d *roDriver) Open(string) (driver.Conn, error)  { return &roConn{d}, nil }
func (c *roConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (c *roConn) Close() error                        { return nil }
func (c *roConn) Begin() (driver.Tx, error)           { return &roTx{c.d}, nil }
func (t *roTx) Commit() error                         { t.d.mu.Lock(); t.d.commits++; t.d.mu.Unlock(); return nil }
func (t *roTx) Rollback() error                       { t.d.mu.Lock(); t.d.rollbacks++; t.d.mu.Unlock(); return nil }
func (c *roConn) BeginTx(_ context.Context, o driver.TxOptions) (driver.Tx, error) {
	c.d.mu.Lock()
	defer c.d.mu.Unlock()
	if c.d.failBegin || (o.ReadOnly && c.d.failRO) {
		return nil, errors.New("begin failed")
	}
	c.d.readOnly = append(c.d.readOnly, o.ReadOnly)
	return &roTx{c.d}, nil
}
func (c *roConn) ExecContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Result, error) {
	c.d.mu.Lock()
	defer c.d.mu.Unlock()
	if c.d.failExec {
		return nil, errors.New("exec failed")
	}
	c.d.execs = append(c.d.execs, q)
	return driver.RowsAffected(0), nil
}
func (c *roConn) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	c.d.mu.Lock()
	defer c.d.mu.Unlock()
	if c.d.failQuery {
		return nil, errors.New("query failed")
	}
	if c.d.rowsErr {
		return errRows{}, nil
	}
	return &sliceRows{cols: []string{"n", "s"}, data: c.d.queryResult}, nil
}

// slowConn is a connection that database/sql keeps after a cancelled transaction (as SQLite's drivers have it
// do), with queries that last until they are cancelled.
type slowConn struct{ roConn }

func (c *slowConn) ResetSession(context.Context) error { return nil }
func (c *slowConn) IsValid() bool                      { return true }
func (c *slowConn) QueryContext(ctx context.Context, _ string, _ []driver.NamedValue) (driver.Rows, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

type slowDriver struct{ d *roDriver }

func (s slowDriver) Open(string) (driver.Conn, error) { return &slowConn{roConn{s.d}}, nil }

var slowShared = &roDriver{}

func init() { sql.Register("devroslow", slowDriver{slowShared}) }

// A slow query whose browser goes away must not leave the app's connection read-only.
func TestRunReadOnlyQueryEndsReadOnlyWhenCancelled(t *testing.T) {
	conn, err := db.Connect("devroslow", "x", "studio_ro_slow_test")
	if err != nil {
		t.Fatal(err)
	}
	conn.Dialect = db.DialectSQLite
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, _, err := runReadOnlyQuery(ctx, conn, "SELECT 1"); err == nil {
		t.Fatal("the query should have been cancelled")
	}
	slowShared.mu.Lock()
	defer slowShared.mu.Unlock()
	if e := slowShared.execs; len(e) < 2 || e[len(e)-2] != "PRAGMA query_only = ON" || e[len(e)-1] != "PRAGMA query_only = OFF" || slowShared.commits != 0 {
		t.Fatalf("statements %v, %d commits: the connection stays read-only", e, slowShared.commits)
	}
}

var roShared = &roDriver{}

func init() { sql.Register("devrotx", roShared) }

func TestRunReadOnlyQueryAlwaysRollsBack(t *testing.T) {
	conn, err := db.Connect("devrotx", "x", "studio_ro_test")
	if err != nil {
		t.Fatal(err)
	}
	conn.Dialect = db.DialectSQLite
	reset := func() {
		roShared.mu.Lock()
		roShared.failRO, roShared.failBegin, roShared.failExec, roShared.failQuery = false, false, false, false
		roShared.readOnly, roShared.execs, roShared.rollbacks, roShared.commits = nil, nil, 0, 0
		roShared.rowsErr = false
		roShared.queryResult = [][]driver.Value{{int64(1), []byte("b")}}
		roShared.mu.Unlock()
	}
	reset()
	rows, _, err := runReadOnlyQuery(context.Background(), conn, "SELECT 1")
	if err != nil || len(rows) != 1 || rows[0]["s"] != "b" {
		t.Fatalf("unexpected rows %v %v", rows, err)
	}
	roShared.mu.Lock()
	if len(roShared.readOnly) != 1 || !roShared.readOnly[0] || roShared.commits != 0 || roShared.rollbacks != 1 ||
		len(roShared.execs) != 2 || roShared.execs[0] != "PRAGMA query_only = ON" || roShared.execs[1] != "PRAGMA query_only = OFF" {
		t.Fatalf("unexpected tx usage: %+v", roShared)
	}
	roShared.mu.Unlock()

	// Driver without read-only support -> plain tx, still rolled back.
	reset()
	roShared.failRO = true
	conn.Dialect = db.DialectPostgres
	if _, _, err := runReadOnlyQuery(context.Background(), conn, "SELECT 1"); err != nil {
		t.Fatal(err)
	}
	if roShared.rollbacks != 1 || roShared.commits != 0 || len(roShared.execs) != 0 {
		t.Fatalf("fallback tx misuse: %+v", roShared)
	}
	// Error branches.
	reset()
	roShared.failBegin = true
	if _, _, err := runReadOnlyQuery(context.Background(), conn, "SELECT 1"); err == nil {
		t.Fatal("expected begin error")
	}
	reset()
	roShared.failQuery = true
	if _, _, err := runReadOnlyQuery(context.Background(), conn, "SELECT 1"); err == nil {
		t.Fatal("expected query error")
	}
	reset()
	roShared.failExec = true
	conn.Dialect = db.DialectSQLite
	if _, _, err := runReadOnlyQuery(context.Background(), conn, "SELECT 1"); err == nil {
		t.Fatal("expected query_only error")
	}
	reset()
	roShared.rowsErr = true
	if _, _, err := runReadOnlyQuery(context.Background(), conn, "SELECT 1"); err == nil {
		t.Fatal("expected rows iteration error")
	}

	// Through the Studio endpoint: stacked statements are refused before reaching the DB.
	reset()
	s := newEnabledStudio(t)
	s.DB = conn
	r := apiReq("/_lyn/studio/api/db/query")
	r.Method = http.MethodPost
	r.Body = io.NopCloser(strings.NewReader(`{"sql":"SELECT 1; DROP TABLE users"}`))
	if w := serve(s, r); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for stacked statement, got %d %s", w.Code, w.Body.String())
	}
	if len(roShared.readOnly) != 0 {
		t.Fatal("refused SQL must never reach the database")
	}
}

func TestCompilerPanicsAreRecovered(t *testing.T) {
	origC, origP := compileProjectFn, parseUnitFn
	t.Cleanup(func() { compileProjectFn, parseUnitFn = origC, origP })
	compileProjectFn = func(string, bool) (*compiler.ProjectResult, error) { panic("nil deref in emitter") }
	parseUnitFn = func(string, string, string) (*compiler.SourceUnit, error) { panic("parse boom") }

	if res, err := safeCompileProject(".", false); res != nil || err == nil || !strings.Contains(err.Error(), "nil deref") {
		t.Fatalf("expected recovered error, got %v %v", res, err)
	}
	ds := &DevServer{projectDir: t.TempDir(), hub: NewHMRHub("a", "b")}
	if err := ds.rebuild(true); err == nil || !strings.Contains(ds.buildErr, "internal compiler error") {
		t.Fatalf("expected rebuild to surface compiler panic, got %v / %q", err, ds.buildErr)
	}
	s := newEnabledStudio(t)
	s.RootDir = t.TempDir()
	if w := serve(s, apiReq("/_lyn/studio/api/diagnostics")); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "internal compiler error") {
		t.Fatalf("expected diagnostics to report the panic, got %d %s", w.Code, w.Body.String())
	}
	lynFile := filepath.Join(t.TempDir(), "x.lyng")
	_ = os.WriteFile(lynFile, []byte("package pages\nfunc Ext() lyn.Node\n"), 0o644)
	if _, err := stageSingleFileProject(lynFile, ""); err == nil {
		t.Fatal("expected staging to report parse panic")
	}
}

func TestCleanStaleDevBinaries(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"lyn-dev-app", "lyn-dev-app-1", "lyn-dev-app-2", "other"} {
		_ = os.WriteFile(filepath.Join(dir, n), []byte("x"), 0o755)
	}
	cleanStaleDevBinaries(dir, filepath.Join(dir, "lyn-dev-app-2"))
	entries, _ := os.ReadDir(dir)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if fmt.Sprint(names) != "[lyn-dev-app lyn-dev-app-2 other]" {
		t.Fatalf("unexpected remaining files: %v", names)
	}
	if !IsLoopbackListenHost("127.0.0.1") || !IsLoopbackListenHost("localhost") || IsLoopbackListenHost("0.0.0.0") || IsLoopbackListenHost("") {
		t.Fatal("unexpected IsLoopbackListenHost results")
	}
}
