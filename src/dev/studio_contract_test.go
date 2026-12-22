package dev

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
	"github.com/lynjsx/lyn-go/src/cache"
	"github.com/lynjsx/lyn-go/src/db"
	"github.com/lynjsx/lyn-go/src/queue"
	"github.com/lynjsx/lyn-go/src/ui"
)

// docs/studio-api.md: the shared files, and every Studio action's guard and JSON shape.

// The SHA-256 of lyn-php's src/Dev/ui files (branch studio-pages). When lyn-php changes one, copy it here again
// and update its hash: never edit the copies.
var lynPHPSharedUI = map[string]string{
	"studio.html":          "1af507295f019ce5d2013dccbcea52c4df0565350ab44c1b7bfd67b395355c7c",
	"studio-graph.js":      "7fa92d536a4584e9d39c6a51505d993c2cf44e47338fc7f1133c532c4e035125",
	"admin.html":           "f9b534977f4673dbffa9e72bfd425f4fba7b3fb0e84acf7d586c30bf368269ec",
	"admin-login.html":     "5220f7b6c6574481085bf999c6433bf12d7172de22af5c00d9eecd8f4c4ddc14",
	"admin-forbidden.html": "0bed1b8ecdfe8ff33415ce8d042afc007ca486075eadeed1a5bd02b8ab32e16a",
}

func TestSharedUIFilesAreLynPHPs(t *testing.T) {
	for name, want := range lynPHPSharedUI {
		b, err := sharedUI.ReadFile("ui/" + name)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(b)
		if got := hex.EncodeToString(sum[:]); got != want {
			t.Errorf("ui/%s: sha256 %s, lyn-php's is %s: copy lyn-php's file again", name, got, want)
		}
	}
	entries, _ := sharedUI.ReadDir("ui")
	if len(entries) != len(lynPHPSharedUI) {
		t.Errorf("ui/ has %d files, want the %d shared ones", len(entries), len(lynPHPSharedUI))
	}
}

func TestFillPlaceholdersIsOnePass(t *testing.T) {
	got := fillPlaceholders("a __X__ b __Y__ c __Z__", map[string]string{"__X__": "__Y__", "__Y__": "y"})
	if got != "a __Y__ b y c __Z__" {
		t.Fatalf("got %q", got)
	}
	if got := scriptJSON(`</script><b x='1'>&"`); got != `"\u003C/script\u003E\u003Cb x=\u00271\u0027\u003E\u0026\u0022"` {
		t.Fatalf("scriptJSON = %s", got)
	}
}

// contractStub is a database whose table "big" has 250 rows.
type contractStub struct {
	mu    sync.Mutex
	execs []string
}

var theContractStub = &contractStub{}

func init() { sql.Register("devcontractstub", theContractStub) }

func (d *contractStub) Open(string) (driver.Conn, error) { return &contractConn{d}, nil }

type contractConn struct{ d *contractStub }

func (c *contractConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (c *contractConn) Close() error                        { return nil }
func (c *contractConn) Begin() (driver.Tx, error)           { return &studioStubTx{}, nil }

func (c *contractConn) ExecContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Result, error) {
	c.d.mu.Lock()
	c.d.execs = append(c.d.execs, q)
	c.d.mu.Unlock()
	return driver.RowsAffected(3), nil
}

var reLimit = regexp.MustCompile(`LIMIT (\d+)(?: OFFSET (\d+))?`)

func (c *contractConn) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	switch {
	case strings.Contains(q, "sqlite_master"):
		return &sliceRows{cols: []string{"name"}, data: [][]driver.Value{{"big"}}}, nil
	case strings.Contains(q, "PRAGMA table_info"):
		return &sliceRows{cols: []string{"cid", "name", "type", "notnull", "dflt_value", "pk"}, data: [][]driver.Value{
			{int64(0), "id", "INTEGER", int64(1), nil, int64(1)}, {int64(1), "name", "TEXT", int64(0), nil, int64(0)},
		}}, nil
	case strings.Contains(strings.ToUpper(q), "COUNT("):
		return &sliceRows{cols: []string{"cnt"}, data: [][]driver.Value{{int64(250)}}}, nil
	case strings.Contains(q, "_lyn_migrations"):
		return &sliceRows{cols: []string{"name", "batch", "ran_at"}}, nil
	}
	from, n := 0, 250
	if m := reLimit.FindStringSubmatch(q); m != nil {
		n, _ = strconv.Atoi(m[1])
		from, _ = strconv.Atoi(m[2])
	}
	var data [][]driver.Value
	for i := from; i < from+n && i < 250; i++ {
		data = append(data, []driver.Value{int64(i + 1), fmt.Sprintf("row %d", i+1)})
	}
	return &sliceRows{cols: []string{"id", "name"}, data: data}, nil
}

func contractStudio(t *testing.T) *Studio {
	t.Helper()
	origDefaultDB := defaultDB
	defaultDB = func() *db.Connection { return nil }
	t.Cleanup(func() { defaultDB = origDefaultDB })
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module contractapp\n\ngo 1.24\n"), 0o644)
	_ = os.MkdirAll(filepath.Join(dir, "ui", "pages"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "ui", "pages", "index.lyng"), []byte("package pages\n\nimport \"github.com/lynjsx/lyn-go/lyn\"\n\n// Save is a server function.\nfunc Save(name string) string { return name }\n\nfunc Index() lyn.Node {\n\tcount := lyn.State(0)\n\treturn (<button onClick={() => count++}>{count}</button>)\n}\n"), 0o644)
	app := lyn.NewApp()
	app.SetHot(true)
	app.Routes = lyn.NewRouteTable()
	app.Server = lyn.NewServerRegistry()
	app.Routes.RegisterPage(lyn.PageRoute{Component: "pages.Index", Pattern: "/", Auth: &lyn.AuthMeta{Required: true}})
	app.Server.Register("pages.Save", lyn.ServerFuncMeta{SourceFile: "ui/pages/index.lyng", Params: []lyn.ParamMeta{{Name: "name", Type: "string"}}})
	s := NewStudio(dir, app)
	mgr := auth.NewManager(&testUserProvider{users: []*auth.User{{ID: "7", Email: "ada@example.com", Name: "Ada", Role: "admin"}}})
	mgr.Sessions = auth.NewSessionStore()
	s.Auth = mgr
	return s
}

func callStudio(t *testing.T, s *Studio, method, action, body string, edit func(*http.Request)) (int, map[string]any, *httptest.ResponseRecorder) {
	t.Helper()
	r := studioReq(method, "/_lyn/studio/api/"+action, body, true)
	if edit != nil {
		edit(r)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	checkShape(t, action, w, nil)
	var m map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &m)
	return w.Code, m, w
}

// Every action of the contract exists, with its guard.
func TestStudioContractGuards(t *testing.T) {
	s := contractStudio(t)
	reads := []string{"overview", "routes", "graph", "services", "middlewares", "impersonation", "db/tables", "db/rows",
		"migrations", "queue", "cache", "profiler", "ui/catalog", "ui/remote", "ui/remote/preview", "diagnostics",
		"db/connections", "live", "schedules", "mail", "mail/message", "workflows", "workflows/run", "traces", "traces/trace"}
	mutations := []string{"impersonation/start", "impersonation/stop", "env/reveal", "db/query", "migrations/run",
		"migrations/rollback", "queue/work", "queue/retry", "queue/forget", "cache/forget", "cache/flush",
		"profiler/clear", "ui/remote/install", "ui/add", "ui/crud", "ui/export", "ui/install",
		"live/send", "schedules/run", "mail/clear", "traces/clear"}
	for _, a := range append(append([]string{}, reads...), mutations...) {
		if _, ok := studioActions[a]; !ok {
			t.Errorf("action %s is missing", a)
		}
	}
	if studioActions["ui/remote/demo"] != guardFrame {
		t.Error("ui/remote/demo must be a frame")
	}
	for _, a := range mutations {
		if studioActions[a] != guardMutation {
			t.Errorf("%s must be a mutation", a)
		}
		if code, m, w := callStudio(t, s, "GET", a, "", nil); code != 405 || w.Header().Get("Allow") != "POST" || m["error"] == nil {
			t.Errorf("GET %s = %d %v, want 405 with Allow: POST", a, code, m)
		}
	}
	for _, a := range append(append([]string{}, reads...), mutations...) {
		for name, edit := range map[string]func(*http.Request){
			"no X-Lyn-Studio":    func(r *http.Request) { r.Header.Del("X-Lyn-Studio") },
			"cross-site":         func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") },
			"same-site":          func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "same-site") },
			"foreign Origin":     func(r *http.Request) { r.Header.Set("Origin", "http://evil.example") },
			"rebinding Host":     func(r *http.Request) { r.Host = "evil.example" },
			"remote peer":        func(r *http.Request) { r.RemoteAddr = "203.0.113.9:1234" },
			"forwarded for peer": func(r *http.Request) { r.Header.Set("X-Forwarded-For", "203.0.113.9") },
		} {
			if code, m, _ := callStudio(t, s, "POST", a, "{}", edit); code != 403 || m["error"] == nil {
				t.Errorf("%s with %s = %d %v, want 403 {error}", a, name, code, m)
			}
		}
	}
	if code, m, _ := callStudio(t, s, "GET", "nope", "", nil); code != 404 || m["error"] != "Unknown studio endpoint" {
		t.Errorf("unknown action = %d %v", code, m)
	}
	// The frame needs Sec-Fetch-Site: same-origin, also when the header is missing
	for _, site := range []string{"", "none", "cross-site"} {
		code, _, w := callStudio(t, s, "GET", "ui/remote/demo?file=a.lyng&demo=b.lyng", "", func(r *http.Request) {
			r.Header.Del("Sec-Fetch-Site")
			if site != "" {
				r.Header.Set("Sec-Fetch-Site", site)
			}
		})
		// cross-site is refused before (as JSON, like every call); the frame's own refusal is text
		if code != 403 || (site != "cross-site" && !strings.HasPrefix(w.Header().Get("Content-Type"), "text/plain")) {
			t.Errorf("demo with Sec-Fetch-Site %q = %d %s", site, code, w.Header().Get("Content-Type"))
		}
	}
	// A guard replaces the loopback check; only exactly true lets in
	s.Guard = func(*http.Request) bool { return false }
	if code, m, _ := callStudio(t, s, "GET", "overview", "", nil); code != 403 || m["error"] != "Forbidden" {
		t.Errorf("guard false = %d %v", code, m)
	}
	s.Guard = func(*http.Request) bool { return true }
	if code, _, _ := callStudio(t, s, "GET", "overview", "", func(r *http.Request) { r.RemoteAddr = "203.0.113.9:1" }); code != 200 {
		t.Errorf("guard true from afar = %d", code)
	}
}

func TestStudioPageHeadersAndFile(t *testing.T) {
	s := contractStudio(t)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, studioReq("GET", "/_lyn/studio", "", false))
	if w.Code != 200 || w.Body.String() != strings.Replace(studioPageFile, "__STUDIO_GRAPH_JS__", studioGraphJS, 1) {
		t.Fatalf("page = %d, not studio.html with the graph view in it", w.Code)
	}
	for k, v := range map[string]string{"Content-Type": "text/html; charset=utf-8", "Cache-Control": "no-store",
		"X-Content-Type-Options": "nosniff", "X-Frame-Options": "DENY", "Referrer-Policy": "no-referrer"} {
		if got := w.Header().Get(k); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
	w = httptest.NewRecorder()
	s.ServeHTTP(w, studioReq("POST", "/_lyn/studio", "", false))
	if w.Code != 405 {
		t.Errorf("POST page = %d", w.Code)
	}
}

func keysOf(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func mustHave(t *testing.T, label string, m map[string]any, keys ...string) {
	t.Helper()
	for _, k := range keys {
		if _, ok := m[k]; !ok {
			t.Errorf("%s: no %q in %v", label, k, keysOf(m))
		}
	}
}

func TestStudioContractShapes(t *testing.T) {
	s := contractStudio(t)

	// overview: framework, every feature, every text, in Go
	code, m, _ := callStudio(t, s, "GET", "overview", "", nil)
	if code != 200 {
		t.Fatalf("overview %d", code)
	}
	mustHave(t, "overview", m, "root", "navigation", "filesCount", "componentsCount", "interactiveComponentsCount",
		"staticComponentsCount", "pagesCount", "endpointsCount", "serverFunctionsCount", "dbConnected", "dbDriver",
		"tablesCount", "recentRequests", "recentErrors", "lastCompile", "refreshMs", "env", "framework", "features", "text")
	if m["filesCount"] != 1.0 || m["interactiveComponentsCount"] != 1.0 || m["pagesCount"] != 1.0 || m["serverFunctionsCount"] != 1.0 {
		t.Errorf("counts: %v", m)
	}
	fw := m["framework"].(map[string]any)
	mustHave(t, "framework", fw, "name", "id", "lang", "version", "fileExt", "runtime", "runtimeVersion", "componentsRepo", "keywords")
	if fw["id"] != "lyn-go" || fw["lang"] != "go" || fw["fileExt"] != ".lyng" || fw["runtime"] != "Go" {
		t.Errorf("framework %v", fw)
	}
	for _, k := range fw["keywords"].([]any) {
		if !regexp.MustCompile(`^[A-Za-z0-9_]+$`).MatchString(k.(string)) {
			t.Errorf("keyword %q", k)
		}
	}
	var features []string
	for _, f := range m["features"].([]any) {
		features = append(features, f.(string))
	}
	if want := strings.Fields(`overview.summary overview.env overview.cache routes.pages routes.endpoints routes.rpc
		routes.services routes.playground graph auth.impersonation auth.matrix auth.global auth.builtin db.tables db.sql
		db.migrations db.queue db.connections activity.live activity.schedules activity.mail activity.workflows activity.traces
		ui.catalog ui.remote ui.crud ui.export ui.install profiler diagnostics diagnostics.files`); !slices.Equal(features, want) {
		t.Errorf("features = %v, want all 31", features)
	}
	text := m["text"].(map[string]any)
	for _, k := range strings.Fields("envEmpty cacheEmpty servicesEmpty rpcPlaceholder middlewareEmpty accountsEmpty dbNotConnected queueEmpty queueProgressEmpty liveEmpty liveEventsEmpty schedulesEmpty schedulesNote mailEmpty workflowsEmpty tracesEmpty crudAuthLabel bundlePlaceholder") {
		if s, _ := text[k].(string); s == "" {
			t.Errorf("text.%s missing", k)
		} else if strings.Contains(s, "#[") || strings.Contains(s, "<?php") || strings.Contains(s, "::") || strings.Contains(s, "$") {
			t.Errorf("text.%s is PHP: %s", k, s)
		}
	}

	// routes
	_, m, _ = callStudio(t, s, "GET", "routes", "", nil)
	page := m["pages"].([]any)[0].(map[string]any)
	if page["method"] != "GET" || page["path"] != "/" || page["component"] != "pages.Index" || page["attributes"].([]any)[0] != "//lyn:auth" {
		t.Errorf("page %v", page)
	}
	fn := m["serverFunctions"].([]any)[0].(map[string]any)
	mustHave(t, "serverFunction", fn, "function", "path", "line", "callers", "params", "signature", "attributes")
	if fn["signature"] != "pages.Save(name string)" || fn["path"] != "ui/pages/index.lyng" {
		t.Errorf("server function %v", fn)
	}

	// middlewares
	_, m, _ = callStudio(t, s, "GET", "middlewares", "", nil)
	mustHave(t, "middlewares", m, "global", "builtin", "routes")
	route := m["routes"].([]any)[0].(map[string]any)
	if route["kind"] != "page" || route["protected"] != true {
		t.Errorf("matrix %v", route)
	}

	// services
	_, m, _ = callStudio(t, s, "GET", "services", "", nil)
	mustHave(t, "services", m, "self", "services")

	// impersonation, start, stop
	_, m, _ = callStudio(t, s, "GET", "impersonation", "", nil)
	mustHave(t, "impersonation", m, "currentUser", "isImpersonating", "impersonatorId", "accounts")
	if code, _, _ := callStudio(t, s, "POST", "impersonation/start", `{}`, nil); code != 400 {
		t.Errorf("start without id or email = %d", code)
	}
	code, m, w := callStudio(t, s, "POST", "impersonation/start", `{"email":"ada@example.com"}`, nil)
	if code != 200 || m["ok"] != true || m["isImpersonating"] != true || m["currentUser"].(map[string]any)["id"] != "7" {
		t.Fatalf("start = %d %v", code, m)
	}
	cookies := w.Result().Cookies()
	code, m, _ = callStudio(t, s, "POST", "impersonation/stop", ``, func(r *http.Request) {
		for _, c := range cookies {
			r.AddCookie(c)
		}
	})
	if code != 200 || m["ok"] != true || m["isImpersonating"] != false {
		t.Errorf("stop = %d %v", code, m)
	}

	// no database
	_, m, _ = callStudio(t, s, "GET", "db/tables", "", nil)
	if m["connected"] != false {
		t.Errorf("tables without a db %v", m)
	}
	if code, _, _ := callStudio(t, s, "POST", "db/query", `{"sql":"SELECT 1"}`, nil); code != 400 {
		t.Errorf("query without a db = %d", code)
	}
	_, m, _ = callStudio(t, s, "GET", "migrations", "", nil)
	if m["connected"] != false {
		t.Errorf("migrations without a db %v", m)
	}

	// with a database
	conn, err := db.Connect("devcontractstub", "x", "contract")
	if err != nil {
		t.Fatal(err)
	}
	s.DB = conn
	_, m, _ = callStudio(t, s, "GET", "db/tables", "", nil)
	tbl := m["tables"].([]any)[0].(map[string]any)
	if m["connected"] != true || m["driver"] != "sqlite" || tbl["name"] != "big" || tbl["rows"] != 250.0 || len(tbl["columns"].([]any)) != 2 {
		t.Errorf("tables %v", m)
	}
	if code, _, _ := callStudio(t, s, "GET", "db/rows?table=nope", "", nil); code != 404 {
		t.Errorf("unknown table = %d", code)
	}
	_, m, _ = callStudio(t, s, "GET", "db/rows?table=big&page=2&perPage=500", "", nil)
	if m["total"] != 250.0 || m["page"] != 2.0 || m["perPage"] != 100.0 || len(m["items"].([]any)) != 100 || m["columns"] == nil {
		t.Errorf("rows %v", keysOf(m))
	}

	// the SQL Runner: reads run read-only and give at most 200 rows; anything else needs allowWrite
	code, m, _ = callStudio(t, s, "POST", "db/query", `{"sql":"SELECT * FROM big"}`, nil)
	if code != 200 || m["type"] != "select" || m["count"] != 250.0 || len(m["rows"].([]any)) != 200 || m["durationMs"] == nil {
		t.Errorf("select = %d type=%v count=%v", code, m["type"], m["count"])
	}
	code, m, _ = callStudio(t, s, "POST", "db/query", `{"sql":"DELETE FROM big"}`, nil)
	if msg, _ := m["error"].(string); code != 403 || !strings.HasPrefix(msg, "Not run, because ") || !strings.HasSuffix(msg, `To run it anyway, enable "Allow write queries"`) {
		t.Errorf("write without allowWrite = %d %v", code, m)
	}
	theContractStub.mu.Lock()
	theContractStub.execs = nil
	theContractStub.mu.Unlock()
	code, m, _ = callStudio(t, s, "POST", "db/query", `{"sql":"DELETE FROM big","allowWrite":true}`, nil)
	if code != 200 || m["type"] != "statement" || m["affected"] != 3.0 || m["durationMs"] == nil {
		t.Errorf("write with allowWrite = %d %v", code, m)
	}
	theContractStub.mu.Lock()
	ran := slices.Contains(theContractStub.execs, "DELETE FROM big")
	theContractStub.mu.Unlock()
	if !ran {
		t.Error("the statement didn't run")
	}
	if code, _, _ := callStudio(t, s, "POST", "db/query", `{"sql":"SELECT 1; DELETE FROM big"}`, nil); code != 403 {
		t.Errorf("two statements = %d", code)
	}
	if code, _, _ := callStudio(t, s, "POST", "db/query", `{"sql":" "}`, nil); code != 400 {
		t.Errorf("empty sql = %d", code)
	}

	// migrations
	s.Migrator = db.NewMigrator(conn, "", db.Migration{Name: "001_a", UpSQL: "CREATE TABLE a (id INT)", DownSQL: "DROP TABLE a"})
	_, m, _ = callStudio(t, s, "GET", "migrations", "", nil)
	mig := m["migrations"].([]any)[0].(map[string]any)
	if m["connected"] != true || m["directory"] == nil || mig["migration"] != "001_a" || mig["status"] != "pending" {
		t.Errorf("migrations %v", m)
	}
	mustHave(t, "migration", mig, "batch", "ran_at")
	_, m, _ = callStudio(t, s, "POST", "migrations/run", "", nil)
	mustHave(t, "migrations/run", m, "ok", "applied", "migrations")
	_, m, _ = callStudio(t, s, "POST", "migrations/rollback", "", nil)
	mustHave(t, "migrations/rollback", m, "ok", "rolledBack", "migrations")
}

func TestStudioQueueAndCacheShapes(t *testing.T) {
	s := contractStudio(t)
	mem := queue.NewMemoryDriver()
	orig := queue.Default.Driver()
	queue.UseDriver(mem)
	t.Cleanup(func() { queue.UseDriver(orig) })
	ran := 0
	queue.Register("contract_job", func(context.Context, map[string]any) error { ran++; return nil })
	ctx := context.Background()
	_ = mem.Push(ctx, queue.Envelope{ID: "j1", Name: "contract_job", Queue: "default", Payload: json.RawMessage(`{"a":1}`), MaxTries: 3, CreatedAt: time.Now()})
	_ = mem.Fail(ctx, queue.Envelope{ID: "f1", Name: "contract_job", Queue: "mail"}, errors.New("boom"))
	_ = mem.Fail(ctx, queue.Envelope{ID: "f2", Name: "contract_job", Queue: "mail"}, errors.New("bang"))

	_, m, _ := callStudio(t, s, "GET", "queue", "", nil)
	mustHave(t, "queue", m, "connected", "initialized", "stats", "jobs", "failed", "progress")
	mustHave(t, "queue.stats", m["stats"].(map[string]any), "pending", "delayed", "reserved", "failed", "queues")
	job := m["jobs"].([]any)[0].(map[string]any)
	mustHave(t, "job", job, "id", "queue", "name", "payload", "attempts", "maxAttempts", "priority", "availableAt",
		"reservedAt", "reservedBy", "uniqueKey", "lastError", "createdAt")
	failed := m["failed"].([]any)[0].(map[string]any)
	mustHave(t, "failed", failed, "id", "queue", "name", "payload", "exception_class", "error_message")

	code, m, _ := callStudio(t, s, "POST", "queue/work", `{"maxJobs":500}`, nil)
	if code != 200 || m["ok"] != true || m["processed"] != 1.0 || ran != 1 {
		t.Errorf("work = %d %v (ran %d)", code, m, ran)
	}
	if code, _, _ := callStudio(t, s, "POST", "queue/retry", `{}`, nil); code != 400 {
		t.Errorf("retry nothing = %d", code)
	}
	code, m, _ = callStudio(t, s, "POST", "queue/retry", `{"id":"f1"}`, nil)
	if code != 200 || m["retried"] != 1.0 || m["jobId"] != "f1" || m["stats"] == nil {
		t.Errorf("retry = %d %v", code, m)
	}
	code, m, _ = callStudio(t, s, "POST", "queue/forget", `{"id":"f2"}`, nil)
	if code != 200 || m["ok"] != true || m["removed"] != 1.0 {
		t.Errorf("forget = %d %v", code, m)
	}
	_ = mem.Fail(ctx, queue.Envelope{ID: "f3", Name: "x"}, errors.New("x"))
	code, m, _ = callStudio(t, s, "POST", "queue/forget", `{"all":true}`, nil)
	if code != 200 || m["removed"] != 1.0 {
		t.Errorf("forget all = %d %v", code, m)
	}

	// cache: keys, sizes and expiry, never values
	store := cache.NewMemoryStore()
	origStore := cache.Default()
	cache.Use(store)
	t.Cleanup(func() { cache.Use(origStore) })
	_ = store.Put(ctx, "user:1", []byte("secret-value"), time.Minute)
	_ = store.Put(ctx, "forever", []byte("x"), 0)
	code, m, w := callStudio(t, s, "GET", "cache", "", nil)
	if code != 200 || m["store"] != "MemoryStore" || m["listed"] != true || strings.Contains(w.Body.String(), "secret-value") {
		t.Fatalf("cache = %d %s", code, w.Body.String())
	}
	mustHave(t, "cache", m, "now", "error")
	entries := m["entries"].([]any)
	if len(entries) != 2 || entries[0].(map[string]any)["key"] != "forever" || entries[0].(map[string]any)["expiresAt"] != nil ||
		entries[1].(map[string]any)["bytes"] != 12.0 || entries[1].(map[string]any)["expiresAt"] == nil {
		t.Errorf("entries %v", entries)
	}
	if code, _, _ := callStudio(t, s, "POST", "cache/forget", `{}`, nil); code != 422 {
		t.Errorf("forget without key = %d", code)
	}
	if _, m, _ := callStudio(t, s, "POST", "cache/forget", `{"key":"user:1"}`, nil); m["ok"] != true {
		t.Errorf("forget %v", m)
	}
	if _, m, _ := callStudio(t, s, "POST", "cache/flush", ``, nil); m["ok"] != true || len(store.Keys()) != 0 {
		t.Errorf("flush %v", m)
	}

	// env/reveal: only what .env loaded
	if code, _, _ := callStudio(t, s, "POST", "env/reveal", `{"key":"PATH"}`, nil); code != 404 {
		t.Errorf("reveal PATH = %d", code)
	}
}

func TestStudioProfilerEntryShape(t *testing.T) {
	s := contractStudio(t)
	app := s.App
	app.Routes.RegisterEndpoint(lyn.EndpointRoute{Name: "api.Echo", Method: "GET", Pattern: "/api/echo/{id}",
		Handle: func(context.Context, map[string]string, url.Values, []byte) (any, error) {
			return map[string]any{"ok": true, "password": "hunter2"}, nil
		}})
	r := httptest.NewRequest("GET", "/api/echo/5?q=1&token=abc", nil)
	r.RemoteAddr = "127.0.0.1:5555"
	r.Header.Set("Authorization", "Bearer x")
	app.ServeHTTP(httptest.NewRecorder(), r)
	_, m, w := callStudio(t, s, "GET", "profiler", "", nil)
	e := m["entries"].([]any)[0].(map[string]any)
	mustHave(t, "entry", e, "id", "time", "timestamp", "method", "uri", "path", "ip", "status", "durationMs", "memoryMb",
		"route", "params", "headers", "context", "response", "queryCount", "totalSqlMs", "queries", "error")
	rt := e["route"].(map[string]any)
	if rt["kind"] != "endpoint" || rt["pattern"] != "/api/echo/{id}" || rt["handler"] != "api.Echo" || e["ip"] != "127.0.0.1" {
		t.Errorf("route %v ip %v", rt, e["ip"])
	}
	if strings.Contains(w.Body.String(), "hunter2") || strings.Contains(w.Body.String(), "abc") || strings.Contains(w.Body.String(), "Bearer x") {
		t.Errorf("profiler leaks secrets: %s", w.Body.String())
	}
	resp := e["response"].(map[string]any)
	mustHave(t, "response", resp, "status", "size", "headers", "preview")
	if resp["size"].(float64) <= 0 {
		t.Errorf("response %v", resp)
	}
	if params := e["params"].(map[string]any); params["query"].(map[string]any)["q"] != "1" || params["route"].(map[string]any)["id"] != "5" {
		t.Errorf("params %v", params)
	}
}

func TestStudioUiKitActions(t *testing.T) {
	s := contractStudio(t)
	_, m, _ := callStudio(t, s, "GET", "ui/catalog", "", nil)
	mustHave(t, "ui/catalog", m, "catalog", "componentsDir", "componentsNamespace", "tables", "files")
	if m["componentsDir"] != "ui/components" || m["componentsNamespace"] != "components" || len(m["files"].([]any)) != 1 {
		t.Errorf("catalog %v", m)
	}
	if code, _, _ := callStudio(t, s, "POST", "ui/add", `{}`, nil); code != 400 {
		t.Errorf("add without name = %d", code)
	}
	code, m, _ := callStudio(t, s, "POST", "ui/add", `{"name":"Modal"}`, nil)
	if code != 200 || m["ok"] != true || m["path"] != "ui/components/modal.lyng" || m["namespace"] != "components" {
		t.Fatalf("add = %d %v", code, m)
	}
	if code, _, _ := callStudio(t, s, "POST", "ui/add", `{"name":"Modal"}`, nil); code != 422 {
		t.Errorf("add twice = %d", code)
	}
	_, m, _ = callStudio(t, s, "GET", "ui/catalog", "", nil)
	for _, it := range m["catalog"].([]any) {
		if it := it.(map[string]any); it["name"] == "Modal" && it["installed"] != true {
			t.Error("Modal isn't installed")
		}
	}

	// export: only the project's .lyng files
	for _, bad := range []string{`{"file":"../go.mod"}`, `{"file":"go.mod"}`, `{"file":"/etc/passwd"}`} {
		if code, _, _ := callStudio(t, s, "POST", "ui/export", bad, nil); code != 400 && code != 404 {
			t.Errorf("export %s = %d", bad, code)
		}
	}
	code, m, _ = callStudio(t, s, "POST", "ui/export", `{"file":"ui/components/modal.lyng","author":"Ada","description":"A modal"}`, nil)
	if code != 200 || m["ok"] != true {
		t.Fatalf("export = %d %v", code, m)
	}
	bundle := m["bundle"].(map[string]any)
	if bundle["schema"] != "lyn-ui/v1" || bundle["name"] != "Modal" || bundle["version"] != "1.0.0" || bundle["author"] != "Ada" || bundle["source"] == "" {
		t.Errorf("bundle %v", keysOf(bundle))
	}

	// install the bundle under another name
	bundle["name"] = "MyModal"
	raw, _ := json.Marshal(bundle)
	body, _ := json.Marshal(map[string]any{"bundle": string(raw)})
	code, m, _ = callStudio(t, s, "POST", "ui/install", string(body), nil)
	if code != 200 || m["path"] != "ui/components/my_modal.lyng" || m["namespace"] != "components" {
		t.Errorf("install = %d %v", code, m)
	}
	if code, _, _ := callStudio(t, s, "POST", "ui/install", `{"bundle":"{\"schema\":\"nope\"}"}`, nil); code != 422 {
		t.Errorf("bad bundle = %d", code)
	}
}

// The Online Explorer against a fake GitHub: a registry.json listing, a preview and a pinned install with a
// lock file.
func TestStudioRemoteExplorer(t *testing.T) {
	s := contractStudio(t)
	const sha = "0123456789abcdef0123456789abcdef01234567"
	component := "package whatever\n\nimport \"github.com/lynjsx/lyn-go/lyn\"\n\nfunc Badge(label string) lyn.Node {\n\treturn (<span class=\"badge\">{label}</span>)\n}\n"
	ui.RemoteFetcher = func(u string) (int, []byte, error) {
		switch u {
		case "https://api.github.com/repos/acme/kit/commits/main":
			return 200, []byte(`{"sha":"` + sha + `"}`), nil
		case "https://raw.githubusercontent.com/acme/kit/" + sha + "/registry.json":
			return 200, []byte(`{"components":[{"name":"Badge","file":"components/Badge/component/Badge.lyng","demo":"components/Badge/demo/Demo.lyng","category":"Display","tags":["badge"],"contributor":{"name":"Ada","website":"javascript:alert(1)"}},{"name":"Evil","file":"../../etc/passwd"}]}`), nil
		case "https://raw.githubusercontent.com/acme/kit/" + sha + "/components/Badge/component/Badge.lyng":
			return 200, []byte(component), nil
		}
		return 404, nil, nil
	}
	ui.ResetRemote()
	t.Cleanup(func() { ui.RemoteFetcher = nil; ui.ResetRemote() })

	code, m, _ := callStudio(t, s, "GET", "ui/remote?repo=acme/kit&branch=main&refresh=1", "", nil)
	if code != 200 {
		t.Fatalf("remote = %d %v", code, m)
	}
	mustHave(t, "ui/remote", m, "repo", "branch", "commit", "source", "empty", "cached", "categories", "tags", "items", "componentsDir", "componentsNamespace")
	items := m["items"].([]any)
	if len(items) != 1 || m["commit"] != sha || m["source"] != "registry.json" {
		t.Fatalf("items %v", m)
	}
	it := items[0].(map[string]any)
	mustHave(t, "item", it, "name", "version", "description", "category", "author", "website", "contributedAt", "tags", "file", "demo", "docs", "faq", "image", "imageUrl", "kind", "installed")
	if it["website"] != nil || it["author"] != "Ada" || it["kind"] != "lyn" || it["installed"] != false {
		t.Errorf("item %v", it)
	}
	_, m, _ = callStudio(t, s, "GET", "ui/remote?repo=acme/kit&branch=main", "", nil)
	if m["cached"] != true {
		t.Error("the second listing isn't cached")
	}
	if code, _, _ := callStudio(t, s, "GET", "ui/remote?repo=../x", "", nil); code < 400 {
		t.Errorf("bad repo = %d", code)
	}
	code, m, _ = callStudio(t, s, "GET", "ui/remote/preview?repo=acme/kit&file=components/Badge/component/Badge.lyng", "", nil)
	if code != 200 || m["kind"] != "lyn" || m["source"] != component || m["commit"] != sha {
		t.Errorf("preview = %d %v", code, m)
	}
	code, m, _ = callStudio(t, s, "POST", "ui/remote/install", `{"repo":"acme/kit","file":"components/Badge/component/Badge.lyng","commit":"`+sha+`"}`, nil)
	if code != 200 || m["ok"] != true || m["path"] != "ui/components/badge.lyng" || m["commit"] != sha || len(m["sha256"].(string)) != 64 {
		t.Fatalf("install = %d %v", code, m)
	}
	installed, _ := os.ReadFile(filepath.Join(s.RootDir, "ui", "components", "badge.lyng"))
	if !strings.HasPrefix(string(installed), "package components\n") {
		t.Errorf("installed file keeps its package: %s", installed)
	}
	lock, err := os.ReadFile(filepath.Join(s.RootDir, ui.LockFile))
	if err != nil || !strings.Contains(string(lock), sha) || !strings.Contains(string(lock), `"ui/components/badge.lyng"`) {
		t.Errorf("lock file: %v %s", err, lock)
	}
	if code, _, _ := callStudio(t, s, "POST", "ui/remote/install", `{"repo":"acme/kit","file":"../x.lyng"}`, nil); code != 422 {
		t.Errorf("unsafe file = %d", code)
	}
}

func TestStudioOtherActionShapes(t *testing.T) {
	s := contractStudio(t)
	_, m, _ := callStudio(t, s, "GET", "diagnostics", "", nil)
	if m["files"] != 1.0 || len(m["problems"].([]any)) != 0 {
		t.Errorf("diagnostics %v", m)
	}
	_ = os.WriteFile(filepath.Join(s.RootDir, "ui", "pages", "broken.lyng"), []byte("package pages\n\nfunc Broken() lyn.Node {\n\treturn (<div>\n}\n"), 0o644)
	_, m, _ = callStudio(t, s, "GET", "diagnostics", "", nil)
	if p := m["problems"].([]any); len(p) == 0 {
		t.Errorf("no problems for a broken file: %v", m)
	} else {
		mustHave(t, "problem", p[0].(map[string]any), "message", "file", "line", "column")
	}
	_ = os.Remove(filepath.Join(s.RootDir, "ui", "pages", "broken.lyng"))
	code, m, _ := callStudio(t, s, "GET", "graph", "", nil)
	if code != 200 {
		t.Fatalf("graph %d", code)
	}
	mustHave(t, "graph", m, "components", "contexts", "problems")
	if _, m, _ := callStudio(t, s, "POST", "profiler/clear", "", nil); m["ok"] != true {
		t.Errorf("clear %v", m)
	}
	// Read actions answer any method (as lyn-php's), with the header
	if code, _, _ := callStudio(t, s, "POST", "services", "", nil); code != 200 {
		t.Errorf("POST services = %d", code)
	}
	_ = io.Discard
}
