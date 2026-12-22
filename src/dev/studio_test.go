package dev

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
	"github.com/lynjsx/lyn-go/src/broadcast"
	"github.com/lynjsx/lyn-go/src/cache"
	"github.com/lynjsx/lyn-go/src/config"
	"github.com/lynjsx/lyn-go/src/db"
	"github.com/lynjsx/lyn-go/src/live"
	"github.com/lynjsx/lyn-go/src/mail"
	"github.com/lynjsx/lyn-go/src/queue"
	"github.com/lynjsx/lyn-go/src/schedule"
	"github.com/lynjsx/lyn-go/src/trace"
	"github.com/lynjsx/lyn-go/src/workflow"
)

// --- Pure Go stdlib stub SQL driver for Studio DB & Migrator tests ---

type migRow struct {
	name  string
	batch int64
}

type studioStubDriver struct {
	mu              sync.Mutex
	failQuery       bool
	failExec        bool
	failQuerySubstr string
	failExecSubstr  string
	migs            []migRow
}

var sharedStudioStub = &studioStubDriver{}

func init() {
	sql.Register("devstudiostub", sharedStudioStub)
}

func (d *studioStubDriver) reset() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.failQuery = false
	d.failExec = false
	d.failQuerySubstr = ""
	d.failExecSubstr = ""
	d.migs = nil
}

func (d *studioStubDriver) Open(string) (driver.Conn, error) {
	return &studioStubConn{d: d}, nil
}

type studioStubConn struct{ d *studioStubDriver }

func (c *studioStubConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (c *studioStubConn) Close() error                        { return nil }
func (c *studioStubConn) Begin() (driver.Tx, error)           { return &studioStubTx{}, nil }

func (c *studioStubConn) ExecContext(_ context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	c.d.mu.Lock()
	defer c.d.mu.Unlock()
	if c.d.failExec || (c.d.failExecSubstr != "" && strings.Contains(q, c.d.failExecSubstr)) {
		return nil, errors.New("stub exec error")
	}
	if strings.Contains(q, `INSERT INTO "_lyn_migrations"`) {
		var name string
		var batch int64 = 1
		for _, a := range args {
			switch v := a.Value.(type) {
			case string:
				if name == "" && !strings.Contains(v, "T") {
					name = v
				}
			case int64:
				batch = v
			}
		}
		if name != "" {
			c.d.migs = append(c.d.migs, migRow{name: name, batch: batch})
		}
	} else if strings.Contains(q, `DELETE FROM "_lyn_migrations"`) && len(args) > 0 {
		if target, ok := args[0].Value.(string); ok {
			kept := c.d.migs[:0]
			for _, m := range c.d.migs {
				if m.name != target {
					kept = append(kept, m)
				}
			}
			c.d.migs = kept
		}
	}
	return driver.RowsAffected(1), nil
}

func (c *studioStubConn) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	c.d.mu.Lock()
	defer c.d.mu.Unlock()
	if c.d.failQuery || (c.d.failQuerySubstr != "" && strings.Contains(q, c.d.failQuerySubstr)) {
		return nil, errors.New("stub query error")
	}
	if strings.Contains(q, "sqlite_master") {
		return &sliceRows{
			cols: []string{"name"},
			data: [][]driver.Value{{"users"}, {"posts"}},
		}, nil
	}
	if strings.Contains(q, `"_lyn_migrations"`) {
		rows := make([][]driver.Value, len(c.d.migs))
		for i, m := range c.d.migs {
			rows[i] = []driver.Value{m.name, m.batch}
		}
		return &sliceRows{
			cols: []string{"name", "batch"},
			data: rows,
		}, nil
	}
	return &sliceRows{
		cols: []string{"id", "name"},
		data: [][]driver.Value{{int64(1), "alice"}},
	}, nil
}

type studioStubTx struct{}

func (*studioStubTx) Commit() error   { return nil }
func (*studioStubTx) Rollback() error { return nil }

type sliceRows struct {
	cols []string
	data [][]driver.Value
	idx  int
}

func (r *sliceRows) Columns() []string { return r.cols }
func (r *sliceRows) Close() error      { return nil }
func (r *sliceRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.data) {
		return io.EOF
	}
	copy(dest, r.data[r.idx])
	r.idx++
	return nil
}

// --- Test Auth UserProvider ---

type testUserProvider struct {
	users []*auth.User
}

func (p *testUserProvider) FindByEmail(email string) (*auth.User, error) {
	for _, u := range p.users {
		if u.Email == email {
			return u, nil
		}
	}
	return nil, errors.New("not found")
}

func (p *testUserProvider) FindByID(id string) (*auth.User, error) {
	for _, u := range p.users {
		if u.ID == id {
			return u, nil
		}
	}
	return nil, errors.New("not found")
}

func (p *testUserProvider) ListUsers() ([]*auth.User, error) {
	return p.users, nil
}

func studioReq(method, path, body string, mutate bool) *http.Request {
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, rdr)
	req.RemoteAddr = "127.0.0.1:54321"
	req.Host = "127.0.0.1:8080"
	// Every Studio API call (GET included) now requires X-Lyn-Studio; mutate is kept for
	// readability at call sites.
	_ = mutate
	req.Header.Set("X-Lyn-Studio", "1")
	return req
}

// localDevReq builds a request from a loopback client with a loopback Host header.
func localDevReq(method, path string) *http.Request {
	req := httptest.NewRequest(method, path, nil)
	req.RemoteAddr = "127.0.0.1:54321"
	req.Host = "localhost:8080"
	return req
}

func TestStudioGuardsRoutingAndAllEndpoints(t *testing.T) {
	dir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(dir, "ui", "pages"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "lyn.json"), []byte(`{"sources":{"ui":""}}`), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "ui", "pages", "index.lyng"), []byte("package pages\nimport \"github.com/lynjsx/lyn-go/lyn\"\nfunc Index() lyn.Node { return (<p>ok</p>) }\n"), 0o644)

	app := lyn.NewApp()
	app.SetHot(true)

	// NewStudio with nil app should not panic
	nilAppStudio := NewStudio("", nil)
	if nilAppStudio.Profiler == nil {
		t.Fatal("expected profiler on nilAppStudio")
	}

	s := NewStudio(dir, app)

	// Guard tests: remote blocked, loopback formats allowed, custom Guard override
	for _, addr := range []string{"127.0.0.1:1234", "[::1]:1234", "localhost:1234", "127.0.0.1"} {
		req := httptest.NewRequest("GET", "/_lyn/studio/", nil)
		req.Host = "localhost:8080"
		req.RemoteAddr = addr
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("expected 200 for RemoteAddr=%q, got %d", addr, w.Code)
		}
	}

	s.Guard = func(r *http.Request) bool { return r.Header.Get("X-Allow") == "yes" }
	w := httptest.NewRecorder()
	reqBlocked := httptest.NewRequest("GET", "/_lyn/studio", nil)
	reqBlocked.Host = "localhost"
	s.ServeHTTP(w, reqBlocked)
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 from custom Guard, got %d", w.Code)
	}
	w = httptest.NewRecorder()
	reqAllowed := httptest.NewRequest("GET", "/_lyn/studio", nil)
	reqAllowed.Host = "localhost"
	reqAllowed.Header.Set("X-Allow", "yes")
	s.ServeHTTP(w, reqAllowed)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 from custom Guard allow, got %d", w.Code)
	}
	s.Guard = nil

	// Unknown non-API path under Studio -> 404
	w = httptest.NewRecorder()
	s.ServeHTTP(w, studioReq("GET", "/_lyn/studio/other", "", false))
	if w.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for /_lyn/studio/other, got %d", w.Code)
	}

	// Unknown API endpoint -> 404 JSON
	w = httptest.NewRecorder()
	s.ServeHTTP(w, studioReq("GET", "/_lyn/studio/api/unknown-endpoint", "", false))
	if w.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown API endpoint, got %d", w.Code)
	}

	// verifyMutate edge cases: non-POST, missing X-Lyn-Studio, bad Origin, malformed Origin, matching Origin, null Origin
	w = httptest.NewRecorder()
	s.ServeHTTP(w, studioReq("GET", "/_lyn/studio/api/profiler/clear", "", true))
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for GET mutate, got %d", w.Code)
	}

	w = httptest.NewRecorder()
	noHdr := studioReq("POST", "/_lyn/studio/api/profiler/clear", "", false)
	noHdr.Header.Del("X-Lyn-Studio")
	s.ServeHTTP(w, noHdr)
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 without X-Lyn-Studio, got %d", w.Code)
	}

	reqBadOrigin := studioReq("POST", "/_lyn/studio/api/profiler/clear", "", true)
	reqBadOrigin.Header.Set("Origin", "https://evil.example")
	w = httptest.NewRecorder()
	s.ServeHTTP(w, reqBadOrigin)
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on mismatched Origin, got %d", w.Code)
	}

	reqMalformedOrigin := studioReq("POST", "/_lyn/studio/api/profiler/clear", "", true)
	reqMalformedOrigin.Header.Set("Origin", "://bad-origin")
	w = httptest.NewRecorder()
	s.ServeHTTP(w, reqMalformedOrigin)
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on malformed Origin, got %d", w.Code)
	}

	reqGoodOrigin := studioReq("POST", "/_lyn/studio/api/profiler/clear", "", true)
	reqGoodOrigin.Header.Set("Origin", "http://127.0.0.1:8080")
	w = httptest.NewRecorder()
	s.ServeHTTP(w, reqGoodOrigin)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 on matching Origin, got %d", w.Code)
	}

	// 1. overview, routes, middlewares
	auth.RegisterMiddleware("studio_test_mw", func(http.ResponseWriter, *http.Request) error { return nil })
	for _, ep := range []string{"overview", "routes", "middlewares"} {
		w = httptest.NewRecorder()
		s.ServeHTTP(w, studioReq("GET", "/_lyn/studio/api/"+ep, "", false))
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s failed: %d %s", ep, w.Code, w.Body.String())
		}
	}

	// 2. impersonation (without auth provider -> 400, then with provider -> list, 404, start, stop, verifyMutate failures)
	s.Auth = nil
	w = httptest.NewRecorder()
	s.ServeHTTP(w, studioReq("GET", "/_lyn/studio/api/impersonation", "", false))
	if w.Code != http.StatusOK {
		t.Fatalf("GET impersonation nil auth failed: %d", w.Code)
	}
	w = httptest.NewRecorder()
	s.ServeHTTP(w, studioReq("POST", "/_lyn/studio/api/impersonation/start", `{"id":"u1"}`, true))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when Auth nil, got %d", w.Code)
	}
	w = httptest.NewRecorder()
	s.ServeHTTP(w, studioReq("GET", "/_lyn/studio/api/impersonation/start", "", true))
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 on GET impersonation/start, got %d", w.Code)
	}
	w = httptest.NewRecorder()
	s.ServeHTTP(w, studioReq("GET", "/_lyn/studio/api/impersonation/stop", "", true))
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 on GET impersonation/stop, got %d", w.Code)
	}

	mgr := auth.NewManager(&testUserProvider{
		users: []*auth.User{{ID: "u1", Email: "alice@example.com", Name: "Alice"}},
	})
	s.Auth = mgr
	w = httptest.NewRecorder()
	s.ServeHTTP(w, studioReq("POST", "/_lyn/studio/api/impersonation/start", `{"id":"missing"}`, true))
	if w.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown user, got %d", w.Code)
	}
	w = httptest.NewRecorder()
	s.ServeHTTP(w, studioReq("POST", "/_lyn/studio/api/impersonation/start", `{"id":"u1"}`, true))
	if w.Code != http.StatusOK || mgr.ImpersonatedUser() != nil {
		t.Fatalf("impersonation/start failed or leaked process-wide: %d %s", w.Code, w.Body.String())
	}
	cookies := w.Result().Cookies()
	withSession := func(r *http.Request) *http.Request {
		for _, c := range cookies {
			r.AddCookie(c)
		}
		return r
	}
	w = httptest.NewRecorder()
	s.ServeHTTP(w, withSession(studioReq("GET", "/_lyn/studio/api/impersonation", "", false)))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"isImpersonating":true`) || !strings.Contains(w.Body.String(), "alice@example.com") {
		t.Fatalf("GET impersonation failed: %d %s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	s.ServeHTTP(w, withSession(studioReq("POST", "/_lyn/studio/api/impersonation/stop", "", true)))
	if w.Code != http.StatusOK || mgr.ImpersonatedUser() != nil {
		t.Fatalf("impersonation/stop failed: %d", w.Code)
	}
	w = httptest.NewRecorder()
	s.ServeHTTP(w, withSession(studioReq("GET", "/_lyn/studio/api/impersonation", "", false)))
	if !strings.Contains(w.Body.String(), `"isImpersonating":false`) {
		t.Fatalf("expected impersonation cleared for the session: %s", w.Body.String())
	}

	// 3. DB endpoints BEFORE DB is connected (db.Default() is still nil here!)
	s.DB = nil
	w = httptest.NewRecorder()
	s.ServeHTTP(w, studioReq("GET", "/_lyn/studio/api/db/tables", "", false))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"connected":false`) {
		t.Fatalf("expected connected:false, got %d %s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	s.ServeHTTP(w, studioReq("GET", "/_lyn/studio/api/db/rows?table=users", "", false))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for db/rows disconnected, got %d", w.Code)
	}
	w = httptest.NewRecorder()
	s.ServeHTTP(w, studioReq("GET", "/_lyn/studio/api/db/query", "", true))
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 on GET db/query, got %d", w.Code)
	}
	w = httptest.NewRecorder()
	s.ServeHTTP(w, studioReq("POST", "/_lyn/studio/api/db/query", `{"sql":"SELECT 1"}`, true))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for db/query disconnected, got %d", w.Code)
	}

	// Connect named stub DB (NOT "default", so we don't pollute db.Default() yet)
	sharedStudioStub.reset()
	conn, err := db.Connect("devstudiostub", "mem", "studio_named")
	if err != nil {
		t.Fatal(err)
	}
	s.DB = conn

	// db/tables success & error
	w = httptest.NewRecorder()
	s.ServeHTTP(w, studioReq("GET", "/_lyn/studio/api/db/tables", "", false))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"users"`) {
		t.Fatalf("db/tables failed: %d %s", w.Code, w.Body.String())
	}
	sharedStudioStub.mu.Lock()
	sharedStudioStub.failQuery = true
	sharedStudioStub.mu.Unlock()
	w = httptest.NewRecorder()
	s.ServeHTTP(w, studioReq("GET", "/_lyn/studio/api/db/tables", "", false))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 for db/tables error, got %d", w.Code)
	}
	sharedStudioStub.mu.Lock()
	sharedStudioStub.failQuery = false
	sharedStudioStub.mu.Unlock()

	// db/rows success & bad table name error
	w = httptest.NewRecorder()
	s.ServeHTTP(w, studioReq("GET", "/_lyn/studio/api/db/rows?table=users", "", false))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"alice"`) {
		t.Fatalf("db/rows failed: %d %s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	s.ServeHTTP(w, studioReq("GET", "/_lyn/studio/api/db/rows?table=users;DROP", "", false))
	if w.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for an unknown table, got %d", w.Code)
	}

	// db/query: write query blocked (403), SELECT & PRAGMA succeed, query error -> 400
	w = httptest.NewRecorder()
	s.ServeHTTP(w, studioReq("POST", "/_lyn/studio/api/db/query", `{"sql":"DELETE FROM users"}`, true))
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for DELETE query, got %d", w.Code)
	}
	w = httptest.NewRecorder()
	s.ServeHTTP(w, studioReq("POST", "/_lyn/studio/api/db/query", `{"sql":"SELECT * FROM users"}`, true))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"alice"`) {
		t.Fatalf("db/query SELECT failed: %d %s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	s.ServeHTTP(w, studioReq("POST", "/_lyn/studio/api/db/query", `{"sql":"PRAGMA table_info(users)"}`, true))
	if w.Code != http.StatusOK {
		t.Fatalf("db/query PRAGMA failed: %d %s", w.Code, w.Body.String())
	}
	sharedStudioStub.mu.Lock()
	sharedStudioStub.failQuery = true
	sharedStudioStub.mu.Unlock()
	w = httptest.NewRecorder()
	s.ServeHTTP(w, studioReq("POST", "/_lyn/studio/api/db/query", `{"sql":"SELECT 1"}`, true))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for db/query driver error, got %d", w.Code)
	}
	sharedStudioStub.mu.Lock()
	sharedStudioStub.failQuery = false
	sharedStudioStub.mu.Unlock()

	// 4. Migrations: the default migrator of the connection (no files yet), method checks, a migrator with
	// a migration, and errors
	w = httptest.NewRecorder()
	s.ServeHTTP(w, studioReq("GET", "/_lyn/studio/api/migrations", "", false))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"connected":true`) || !strings.Contains(w.Body.String(), `"migrations":[]`) {
		t.Fatalf("expected the default migrator, got %d %s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	s.ServeHTTP(w, studioReq("GET", "/_lyn/studio/api/migrations/run", "", true))
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 on GET migrations/run, got %d", w.Code)
	}
	w = httptest.NewRecorder()
	s.ServeHTTP(w, studioReq("POST", "/_lyn/studio/api/migrations/run", "", true))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"applied":[]`) {
		t.Fatalf("expected nothing to run, got %d %s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	s.ServeHTTP(w, studioReq("GET", "/_lyn/studio/api/migrations/rollback", "", true))
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 on GET migrations/rollback, got %d", w.Code)
	}
	w = httptest.NewRecorder()
	s.ServeHTTP(w, studioReq("POST", "/_lyn/studio/api/migrations/rollback", "", true))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"rolledBack":[]`) {
		t.Fatalf("expected nothing to roll back, got %d %s", w.Code, w.Body.String())
	}

	s.Migrator = db.NewMigrator(conn, "", db.Migration{
		Name:    "001_create_items",
		UpSQL:   "CREATE TABLE items (id INT)",
		DownSQL: "DROP TABLE items",
	})
	w = httptest.NewRecorder()
	s.ServeHTTP(w, studioReq("GET", "/_lyn/studio/api/migrations", "", false))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "001_create_items") {
		t.Fatalf("GET migrations failed: %d %s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	s.ServeHTTP(w, studioReq("POST", "/_lyn/studio/api/migrations/run", "", true))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "001_create_items") {
		t.Fatalf("POST migrations/run failed: %d %s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	s.ServeHTTP(w, studioReq("POST", "/_lyn/studio/api/migrations/rollback", "", true))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "001_create_items") {
		t.Fatalf("POST migrations/rollback failed: %d %s", w.Code, w.Body.String())
	}

	// Force migrator Status / Migrate / Rollback errors -> 500
	sharedStudioStub.mu.Lock()
	sharedStudioStub.failExec = true
	sharedStudioStub.mu.Unlock()
	for _, tc := range []struct {
		method string
		ep     string
	}{
		{"GET", "migrations"},
		{"POST", "migrations/run"},
		{"POST", "migrations/rollback"},
	} {
		w = httptest.NewRecorder()
		s.ServeHTTP(w, studioReq(tc.method, "/_lyn/studio/api/"+tc.ep, "", tc.method == "POST"))
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("expected 500 for failing %s, got %d", tc.ep, w.Code)
		}
	}
	sharedStudioStub.mu.Lock()
	sharedStudioStub.failExec = false
	sharedStudioStub.mu.Unlock()

	// 5. Profiler & profiler/clear
	s.Profiler.RecordRequest(lyn.RequestRecord{Method: "GET", Path: "/demo", Status: 200, Timestamp: time.Now()})
	w = httptest.NewRecorder()
	s.ServeHTTP(w, studioReq("GET", "/_lyn/studio/api/profiler", "", false))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "/demo") {
		t.Fatalf("GET profiler failed: %d %s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	s.ServeHTTP(w, studioReq("POST", "/_lyn/studio/api/profiler/clear", "", true))
	if w.Code != http.StatusOK {
		t.Fatalf("POST profiler/clear failed: %d", w.Code)
	}

	// 6. Diagnostics: with RootDir (clean & with errors) and with empty RootDir
	w = httptest.NewRecorder()
	s.ServeHTTP(w, studioReq("GET", "/_lyn/studio/api/diagnostics", "", false))
	if w.Code != http.StatusOK {
		t.Fatalf("GET diagnostics failed: %d", w.Code)
	}
	sEmptyRoot := &Studio{App: app, Profiler: s.Profiler}
	w = httptest.NewRecorder()
	sEmptyRoot.ServeHTTP(w, studioReq("GET", "/_lyn/studio/api/diagnostics", "", false))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"problems":[]`) {
		t.Fatalf("GET diagnostics empty root failed: %d %s", w.Code, w.Body.String())
	}

	// 7. Traces & traces/clear
	_, sp := trace.Start(context.Background(), "studio.test")
	sp.End()
	w = httptest.NewRecorder()
	s.ServeHTTP(w, studioReq("GET", "/_lyn/studio/api/traces", "", false))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "studio.test") {
		t.Fatalf("GET traces failed: %d %s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	s.ServeHTTP(w, studioReq("GET", "/_lyn/studio/api/traces/clear", "", true))
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 on GET traces/clear, got %d", w.Code)
	}
	w = httptest.NewRecorder()
	s.ServeHTTP(w, studioReq("POST", "/_lyn/studio/api/traces/clear", "", true))
	if w.Code != http.StatusOK {
		t.Fatalf("POST traces/clear failed: %d", w.Code)
	}

	// 8. Queues, Workflows, Schedule & queues/retry
	memQ := queue.NewMemoryDriver()
	origDriver := queue.Default.Driver()
	queue.UseDriver(memQ)
	t.Cleanup(func() { queue.UseDriver(origDriver) })
	_ = memQ.Push(context.Background(), queue.Envelope{ID: "job_p1", Name: "DemoJob", Queue: "default"})
	_ = memQ.Fail(context.Background(), queue.Envelope{ID: "job_f1", Name: "FailJob", Queue: "default"}, errors.New("boom"))
	_ = workflow.Default.Store.SaveRun(context.Background(), workflow.RunState{ID: "wf_1", Name: "TestWF", Status: workflow.StatusCompleted})

	w = httptest.NewRecorder()
	s.ServeHTTP(w, studioReq("GET", "/_lyn/studio/api/queues", "", false))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "job_f1") || !strings.Contains(w.Body.String(), "wf_1") {
		t.Fatalf("GET queues failed: %d %s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	s.ServeHTTP(w, studioReq("GET", "/_lyn/studio/api/queues/retry", "", true))
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 on GET queues/retry, got %d", w.Code)
	}
	w = httptest.NewRecorder()
	s.ServeHTTP(w, studioReq("POST", "/_lyn/studio/api/queues/retry", `{"id":"unknown"}`, true))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on unknown failed job retry, got %d", w.Code)
	}
	w = httptest.NewRecorder()
	s.ServeHTTP(w, studioReq("POST", "/_lyn/studio/api/queues/retry", `{"id":"job_f1"}`, true))
	if w.Code != http.StatusOK {
		t.Fatalf("POST queues/retry valid job failed: %d %s", w.Code, w.Body.String())
	}

	// 9. Runtime (mail, cache, broadcast)
	mail.Fake()
	_ = mail.New().AddTo("dev@example.com").SetSubject("Studio Test").SetText("hi").Send(context.Background())
	memCache := cache.Fake()
	_ = memCache.Put(context.Background(), "studio:key", []byte("val"), time.Minute)
	_ = broadcast.Default.Stats()

	w = httptest.NewRecorder()
	s.ServeHTTP(w, studioReq("GET", "/_lyn/studio/api/runtime", "", false))
	if w.Code != http.StatusOK {
		t.Fatalf("GET runtime failed: %d %s", w.Code, w.Body.String())
	}
	var rtResp struct {
		Mail      []mail.Message `json:"mail"`
		CacheKeys []string       `json:"cacheKeys"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &rtResp); err != nil || len(rtResp.Mail) == 0 || len(rtResp.CacheKeys) == 0 {
		t.Fatalf("unexpected runtime payload: %s", w.Body.String())
	}

	// 10. Enhanced Studio APIs: /api/queues stats+progress+schedules, /api/live, /api/overview live summary, and HTML views
	live.Default.Reset()
	t.Cleanup(live.Default.Reset)
	live.Default.Channel("orders", func(*http.Request, map[string]string) bool { return true }, false)
	_, _ = live.Default.Publish(context.Background(), "orders", map[string]any{"id": 1})

	queue.Default.ReportProgress("job_prog_1", 65, "Processing batch")
	origSched := schedule.Default
	schedule.Default = schedule.New()
	t.Cleanup(func() { schedule.Default = origSched })
	schedule.Default.Call("cleanup", func(context.Context) error { return nil }).Hourly().Describe("Hourly cleanup")

	w = httptest.NewRecorder()
	s.ServeHTTP(w, studioReq("GET", "/_lyn/studio/api/queues", "", false))
	var qResp map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &qResp); err != nil {
		t.Fatalf("invalid queues json: %v", err)
	}
	if _, ok := qResp["stats"]; !ok {
		t.Fatalf("expected stats in /api/queues: %s", w.Body.String())
	}
	if _, ok := qResp["progress"]; !ok || !strings.Contains(w.Body.String(), "job_prog_1") {
		t.Fatalf("expected progress in /api/queues: %s", w.Body.String())
	}
	if _, ok := qResp["schedules"]; !ok || !strings.Contains(w.Body.String(), "cleanup") {
		t.Fatalf("expected schedules in /api/queues: %s", w.Body.String())
	}

	w = httptest.NewRecorder()
	s.ServeHTTP(w, studioReq("GET", "/_lyn/studio/api/live", "", false))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"orders"`) || !strings.Contains(w.Body.String(), `"published":1`) {
		t.Fatalf("GET /api/live failed: %d %s", w.Code, w.Body.String())
	}

	w = httptest.NewRecorder()
	s.ServeHTTP(w, studioReq("POST", "/_lyn/studio/api/live/notify", `{"channel":"orders","payload":{"ping":true}}`, true))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"ok":true`) {
		t.Fatalf("POST /api/live/notify failed: %d %s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	s.ServeHTTP(w, studioReq("POST", "/_lyn/studio/api/live/notify", `{"channel":""}`, true))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for empty channel in /api/live/notify, got %d", w.Code)
	}

	w = httptest.NewRecorder()
	s.ServeHTTP(w, studioReq("GET", "/_lyn/studio/api/overview", "", false))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"live":`) {
		t.Fatalf("expected live summary in /api/overview: %d %s", w.Code, w.Body.String())
	}

	w = httptest.NewRecorder()
	s.ServeHTTP(w, studioReq("GET", "/_lyn/studio", "", false))
	html := w.Body.String()
	if html != renderStudioHTML() {
		t.Fatal("the Studio page is not ui/studio.html with its placeholder filled")
	}
	for _, want := range []string{`class="topbar"`, "toggle-theme", "toggle-sidebar", "window.LynGraph"} {
		if !strings.Contains(html, want) {
			t.Fatalf("expected %q in Studio HTML", want)
		}
	}
}

func TestStudioEnvPartlyMaskedAndReveal(t *testing.T) {
	const secret = "ghp_studio_reveal_full_secret_9z8y"
	envFile := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(envFile, []byte("LYN_ST_REVEAL_TOKEN="+secret+"\nLYN_ST_REVEAL_PLAIN=visible\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Unsetenv("LYN_ST_REVEAL_TOKEN"); _ = os.Unsetenv("LYN_ST_REVEAL_PLAIN") })
	if err := config.LoadEnv(envFile); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LYN_ST_PROCESS_ONLY_TOKEN", "process-only-value")

	app := lyn.NewApp()
	app.SetHot(true)
	s := NewStudio(t.TempDir(), app)
	defer s.Close()

	// The overview sends the masked value, never the full secret
	w := httptest.NewRecorder()
	s.ServeHTTP(w, studioReq("GET", "/_lyn/studio/api/overview", "", false))
	body := w.Body.String()
	if w.Code != http.StatusOK || strings.Contains(body, secret) {
		t.Fatalf("overview leaked the secret or failed: %d %s", w.Code, body)
	}
	if !strings.Contains(body, `{"key":"LYN_ST_REVEAL_TOKEN","value":"ghp_••••••••9z8y","masked":true}`) ||
		!strings.Contains(body, `{"key":"LYN_ST_REVEAL_PLAIN","value":"visible","masked":false}`) {
		t.Fatalf("overview env entries: %s", body)
	}

	reveal := func(method, body string, edit func(*http.Request)) *httptest.ResponseRecorder {
		req := studioReq(method, "/_lyn/studio/api/env/reveal", body, true)
		if edit != nil {
			edit(req)
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		return w
	}
	if w := reveal("POST", `{"key":"LYN_ST_REVEAL_TOKEN"}`, nil); w.Code != http.StatusOK ||
		!strings.Contains(w.Body.String(), `"value":"`+secret+`"`) {
		t.Fatalf("reveal: %d %s", w.Code, w.Body.String())
	}
	if w := reveal("GET", "", nil); w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET reveal: want 405, got %d", w.Code)
	}
	if w := reveal("POST", `{"key":"LYN_ST_REVEAL_TOKEN"}`, func(r *http.Request) { r.Header.Del("X-Lyn-Studio") }); w.Code != http.StatusForbidden || strings.Contains(w.Body.String(), secret) {
		t.Fatalf("reveal without header: want 403, got %d", w.Code)
	}
	if w := reveal("POST", `{"key":"LYN_ST_REVEAL_TOKEN"}`, func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") }); w.Code != http.StatusForbidden {
		t.Fatalf("cross-site reveal: want 403, got %d", w.Code)
	}
	if w := reveal("POST", `{"key":"LYN_ST_REVEAL_TOKEN"}`, func(r *http.Request) { r.Header.Set("Origin", "http://evil.example") }); w.Code != http.StatusForbidden {
		t.Fatalf("cross-origin reveal: want 403, got %d", w.Code)
	}
	for _, body := range []string{`{"key":"LYN_ST_PROCESS_ONLY_TOKEN"}`, `{"key":"PATH"}`, `{"key":"LYN_ST_NOPE"}`, `{}`} {
		if w := reveal("POST", body, nil); w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), "process-only-value") {
			t.Fatalf("reveal %s: want 404, got %d %s", body, w.Code, w.Body.String())
		}
	}
	if w := reveal("POST", `not json`, nil); w.Code != http.StatusBadRequest {
		t.Fatalf("reveal without JSON: want 400, got %d %s", w.Code, w.Body.String())
	}

	// The page has the new controls
	w = httptest.NewRecorder()
	s.ServeHTTP(w, studioReq("GET", "/_lyn/studio", "", false))
	for _, want := range []string{"env/reveal", "copyEnv", "toggleEnv", "isSecureContext", "execCommand('copy')", "showSqlResult", "sqlTable"} {
		if !strings.Contains(w.Body.String(), want) {
			t.Fatalf("expected %q in Studio HTML", want)
		}
	}
}
