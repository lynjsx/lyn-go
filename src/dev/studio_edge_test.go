package dev

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
	"github.com/lynjsx/lyn-go/src/cache"
	"github.com/lynjsx/lyn-go/src/db"
	"github.com/lynjsx/lyn-go/src/queue"
	"github.com/lynjsx/lyn-go/src/service"
	"github.com/lynjsx/lyn-go/src/trace"
	"github.com/lynjsx/lyn-go/src/ui"
)

// Studio with what a real project has: tables with odd names and values, missing parts, broken bodies, two clicks at
// once and accounts that are gone.

// fnDB is a database whose answers a test decides: answer gets each statement (queries and others) and returns its
// rows.
type fnAnswer func(q string, args []driver.NamedValue) (cols []string, rows [][]driver.Value, err error)

type fnDriver struct{}

var fnAnswers sync.Map // by DSN

func init() {
	for _, name := range []string{"fnsqlite", "fnpostgres", "fnmysql", "fnsqlserver"} {
		sql.Register(name, fnDriver{})
	}
}

func (fnDriver) Open(dsn string) (driver.Conn, error) {
	a, ok := fnAnswers.Load(dsn)
	if !ok {
		return nil, errors.New("this database is gone")
	}
	return &fnConn{a.(fnAnswer)}, nil
}

type fnConn struct{ answer fnAnswer }

func (c *fnConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (c *fnConn) Close() error                        { return nil }
func (c *fnConn) Begin() (driver.Tx, error)           { return &studioStubTx{}, nil }

func (c *fnConn) ExecContext(_ context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	if _, _, err := c.answer(q, args); err != nil {
		return nil, err
	}
	return driver.RowsAffected(1), nil
}

func (c *fnConn) QueryContext(_ context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	cols, rows, err := c.answer(q, args)
	if err != nil {
		return nil, err
	}
	return &sliceRows{cols: cols, data: rows}, nil
}

func fnDB(t *testing.T, driverName string, answer fnAnswer) *db.Connection {
	t.Helper()
	dsn := t.Name() + "/" + driverName
	fnAnswers.Store(dsn, answer)
	conn, err := db.Connect(driverName, dsn, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.DB.Close(); fnAnswers.Delete(dsn) })
	return conn
}

func isTableList(q string) bool {
	return strings.Contains(q, "sqlite_master") || strings.Contains(q, "pg_tables") || strings.Contains(q, "SHOW TABLES") || strings.Contains(q, "INFORMATION_SCHEMA.TABLES")
}

// One table with an odd name, or one the account may not read, must not take the others away; each is quoted as its
// database wants it, and only names the database listed are read.
func TestStudioOddTableNames(t *testing.T) {
	names := []string{"order-items", `we"ird's ta]b` + "`le", "日本語 😀", "a\nb", "</script>", "secret"}
	quote := map[string]func(string) string{
		"fnsqlite":    func(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` },
		"fnpostgres":  func(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` },
		"fnmysql":     func(s string) string { return "`" + strings.ReplaceAll(s, "`", "``") + "`" },
		"fnsqlserver": func(s string) string { return "[" + strings.ReplaceAll(s, "]", "]]") + "]" },
	}
	for driverName, q := range quote {
		t.Run(driverName, func(t *testing.T) {
			var mu sync.Mutex
			var unknown []string
			s := contractStudio(t)
			s.DB = fnDB(t, driverName, func(stmt string, args []driver.NamedValue) ([]string, [][]driver.Value, error) {
				if isTableList(stmt) {
					var rows [][]driver.Value
					for _, n := range names {
						rows = append(rows, []driver.Value{n})
					}
					return []string{"name"}, rows, nil
				}
				if strings.Contains(stmt, "secret") || (len(args) == 1 && args[0].Value == "secret") {
					return nil, nil, errors.New("permission denied for table secret")
				}
				if strings.HasPrefix(stmt, "PRAGMA table_info(") {
					return []string{"cid", "name", "type", "notnull", "dflt_value", "pk"}, [][]driver.Value{
						{int64(0), "id", "INTEGER", int64(1), nil, int64(1)}, {int64(1), "note", "TEXT", int64(0), nil, int64(0)}, {int64(2), "n", "INTEGER", int64(1), "0", int64(0)},
					}, nil
				}
				if strings.Contains(stmt, "information_schema.columns") {
					if len(args) != 1 || !slices.Contains(names, args[0].Value.(string)) {
						t.Errorf("columns of %v", args)
					}
					var none driver.Value
					if driverName == "fnmysql" {
						none = "NULL" // MariaDB says it that way
					}
					return []string{"name", "kind", "nullable", "def"}, [][]driver.Value{{"id", "INTEGER", "NO", nil}, {"note", "TEXT", "YES", none}, {"n", "INTEGER", "no", "0"}}, nil
				}
				if strings.Contains(stmt, "AS name FROM information_schema.statistics") || strings.Contains(stmt, "pg_constraint") || strings.Contains(stmt, "information_schema.key_column_usage") {
					if len(args) != 1 || !slices.Contains(names, args[0].Value.(string)) || !strings.Contains(stmt, "'PRIMARY") && !strings.Contains(stmt, "contype = 'p'") {
						t.Errorf("keys of %v: %s", args, stmt)
					}
					return []string{"name"}, [][]driver.Value{{"id"}}, nil
				}
				for _, n := range names {
					switch {
					case stmt == "SELECT COUNT(*) AS cnt FROM "+q(n):
						return []string{"cnt"}, [][]driver.Value{{int64(1)}}, nil
					case strings.HasPrefix(stmt, "SELECT * FROM "+q(n)+" "):
						return []string{"id", "from"}, [][]driver.Value{{int64(1), n}}, nil
					}
				}
				mu.Lock()
				unknown = append(unknown, stmt)
				mu.Unlock()
				return nil, nil, nil
			})
			code, m, w := callStudio(t, s, "GET", "db/tables", "", nil)
			tables, _ := m["tables"].([]any)
			if code != 200 || len(tables) != len(names) {
				t.Fatalf("db/tables = %d %s", code, w.Body.String())
			}
			wantCols := `[{"default":null,"name":"id","nullable":false,"pk":true,"type":"INTEGER"},{"default":null,"name":"note","nullable":true,"pk":false,"type":"TEXT"},{"default":"0","name":"n","nullable":false,"pk":false,"type":"INTEGER"}]`
			for i, n := range names {
				table := tables[i].(map[string]any)
				cols := table["columns"].([]any)
				if n == "secret" {
					if table["rows"] != nil || len(cols) != 0 || table["error"] != "permission denied for table secret" {
						t.Errorf("secret = %v", table)
					}
					continue
				}
				if table["name"] != n || table["rows"] != 1.0 || string(mustJSON(t, cols)) != wantCols {
					t.Errorf("%q = %v", n, table)
				}
				code, m, w := callStudio(t, s, "GET", "db/rows?table="+url.QueryEscape(n), "", nil)
				if code != 200 || m["total"] != 1.0 || m["items"].([]any)[0].(map[string]any)["from"] != n || string(mustJSON(t, m["columns"])) != wantCols {
					t.Errorf("rows of %q = %d %s", n, code, w.Body.String())
				}
			}
			if code, m, _ := callStudio(t, s, "GET", "db/rows?table=secret", "", nil); code != 500 || !strings.Contains(m["error"].(string), "permission denied") {
				t.Errorf("a table that may not be read = %d %v", code, m)
			}
			for _, n := range []string{"", "nope", "ORDER-ITEMS", `secret"; DROP TABLE x; --`, "a\x00", "sqlite_master"} {
				if code, m, _ := callStudio(t, s, "GET", "db/rows?table="+url.QueryEscape(n), "", nil); code != 404 || m["error"] != "Unknown table" {
					t.Errorf("table %q = %d %v", n, code, m)
				}
			}
			for _, stmt := range unknown {
				if !strings.HasPrefix(stmt, "PRAGMA foreign_keys") && !strings.HasPrefix(stmt, "PRAGMA busy_timeout") {
					t.Errorf("ran %s", stmt)
				}
			}
		})
	}
}

// Every value a column can hold is one the page can show as it is: JSON hasn't got Infinity, and JavaScript rounds an
// integer beyond 2^53.
func TestStudioRowsOfEveryKind(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	cols := []string{"null", "binary", "inf", "minusinf", "nan", "big", "smallest", "exact", "text", "bool", "time", "float", "empty", "quo\"te"}
	row := []driver.Value{nil, []byte{0xff, 0x00, 'a'}, math.Inf(1), math.Inf(-1), math.NaN(), int64(1<<53 + 1), int64(math.MinInt64), int64(1<<53 - 1), "</script>\n\"ünï\" 😀\x00", true, at, 1.5, "", "x"}
	want := map[string]any{"null": nil, "binary": "binary, 3 bytes: 0xff0061", "inf": "Inf", "minusinf": "-Inf", "nan": "NaN", "big": "9007199254740993", "smallest": "-9223372036854775808",
		"exact": 9007199254740991.0, "text": "</script>\n\"ünï\" 😀\x00", "bool": true, "time": "2026-01-02T03:04:05Z", "float": 1.5, "empty": "", "quo\"te": "x"}
	s := contractStudio(t)
	s.DB = fnDB(t, "fnsqlite", func(q string, _ []driver.NamedValue) ([]string, [][]driver.Value, error) {
		switch {
		case isTableList(q):
			return []string{"name"}, [][]driver.Value{{"t"}}, nil
		case strings.Contains(q, "COUNT("):
			return []string{"cnt"}, [][]driver.Value{{int64(1)}}, nil
		case strings.HasPrefix(q, "SELECT"):
			return cols, [][]driver.Value{row}, nil
		}
		return nil, nil, nil // no columns: a table without any that are known
	})
	for action, get := range map[string]func() (int, map[string]any, *httptest.ResponseRecorder){
		"db/rows": func() (int, map[string]any, *httptest.ResponseRecorder) {
			return callStudio(t, s, "GET", "db/rows?table=t", "", nil)
		},
		"db/query": func() (int, map[string]any, *httptest.ResponseRecorder) {
			return callStudio(t, s, "POST", "db/query", `{"sql":"SELECT * FROM t"}`, nil)
		},
	} {
		code, m, w := get()
		if code != 200 || !json.Valid(w.Body.Bytes()) {
			t.Fatalf("%s = %d %q", action, code, w.Body.String())
		}
		key := "items"
		if action == "db/query" {
			key = "rows"
		} else if c, ok := m["columns"].([]any); !ok || len(c) != 0 {
			t.Errorf("columns of a table that has none known: %v", m["columns"])
		}
		got := m[key].([]any)[0].(map[string]any)
		for col, v := range want {
			if got[col] != v {
				t.Errorf("%s: %s = %#v, want %#v", action, col, got[col], v)
			}
		}
	}
	// Drivers give the other number types from rows they convert themselves
	got := shownRows([]map[string]any{{"a": uint64(math.MaxUint64), "b": float32(math.Inf(-1)), "c": uint64(7), "d": float32(1.5)}})[0]
	if got["a"] != "18446744073709551615" || got["b"] != "-Inf" || got["c"] != uint64(7) || got["d"] != float32(1.5) {
		t.Errorf("shownRows = %#v", got)
	}
	if b, _ := json.Marshal(shownRows(nil)); string(b) != "[]" {
		t.Errorf("no rows = %s", b)
	}
}

func TestStudioPagesOfRows(t *testing.T) {
	s := contractStudio(t)
	conn, err := db.Connect("devcontractstub", "x", "contract") // one table, big, of 250 rows
	if err != nil {
		t.Fatal(err)
	}
	s.DB = conn
	for q, want := range map[string][6]float64{ // items, page, perPage, lastPage, from, to
		"":                           {25, 1, 25, 10, 1, 25},
		"&page=3&perPage=100":        {50, 3, 100, 3, 201, 250},
		"&page=4&perPage=100":        {0, 4, 100, 3, 0, 0},
		"&page=1&perPage=1000":       {100, 1, 100, 3, 1, 100},
		"&page=0&perPage=0":          {25, 1, 25, 10, 1, 25},
		"&page=-5&perPage=-5":        {25, 1, 25, 10, 1, 25},
		"&page=x&perPage=1e3":        {25, 1, 25, 10, 1, 25},
		"&page=2&perPage=%00":        {25, 2, 25, 10, 26, 50},
		"&page[]=2&perPage=7&x=%zz1": {7, 1, 7, 36, 1, 7},
	} {
		code, m, w := callStudio(t, s, "GET", "db/rows?table=big"+q, "", nil)
		if code != 200 {
			t.Fatalf("%q = %d %s", q, code, w.Body.String())
		}
		got := [6]float64{float64(len(m["items"].([]any))), m["page"].(float64), m["perPage"].(float64), m["lastPage"].(float64), m["from"].(float64), m["to"].(float64)}
		if got != want || m["total"] != 250.0 || m["hasMore"] != (want[1] < want[3]) {
			t.Errorf("%q = %v, want %v", q, got, want)
		}
	}
	// The largest page there can be doesn't overflow into the first rows
	if _, m, _ := callStudio(t, s, "GET", "db/rows?table=big&page=9223372036854775807&perPage=100", "", nil); len(m["items"].([]any)) != 0 {
		t.Errorf("the last possible page has %d rows", len(m["items"].([]any)))
	}
	_, m, _ := callStudio(t, s, "POST", "db/query", `{"sql":"SELECT * FROM big"}`, nil)
	if len(m["rows"].([]any)) != maxSQLRows || m["count"] != 250.0 {
		t.Errorf("the SQL Runner gave %d rows and the count %v", len(m["rows"].([]any)), m["count"])
	}
}

// A database that fails is an error in words, on every tab that reads it, and the overview still works.
func TestStudioWithABrokenDatabase(t *testing.T) {
	s := contractStudio(t)
	s.DB = fnDB(t, "fnpostgres", func(string, []driver.NamedValue) ([]string, [][]driver.Value, error) {
		return nil, nil, errors.New(`FATAL: password authentication failed for user "shop"`)
	})
	for _, c := range [][3]string{
		{"GET", "db/tables"}, {"GET", "db/rows?table=t"}, {"GET", "migrations"}, {"POST", "migrations/run"}, {"POST", "migrations/rollback"},
		{"POST", "db/query", `{"sql":"SELECT 1"}`}, {"POST", "db/query", `{"sql":"DELETE FROM t","allowWrite":true}`},
	} {
		code, m, w := callStudio(t, s, c[0], c[1], c[2], nil)
		if msg, _ := m["error"].(string); code != 500 || !strings.Contains(msg, "password authentication failed") {
			t.Errorf("%s = %d %s", c[1], code, w.Body.String())
		}
	}
	if code, m, _ := callStudio(t, s, "GET", "overview", "", nil); code != 200 || m["dbConnected"] != false || m["tablesCount"] != 0.0 || m["dbDriver"] != "postgres" {
		t.Errorf("overview = %d %v %v %v", code, m["dbConnected"], m["tablesCount"], m["dbDriver"])
	}
	if code, m, _ := callStudio(t, s, "GET", "ui/catalog", "", nil); code != 200 || len(m["tables"].([]any)) != 0 {
		t.Errorf("ui/catalog = %d %v", code, m)
	}
	// The statement failed on its own: say so, don't run it another way
	s.DB = fnDB(t, "fnsqlite", func(q string, _ []driver.NamedValue) ([]string, [][]driver.Value, error) {
		if strings.HasPrefix(q, "PRAGMA query_only") {
			return nil, nil, nil
		}
		return nil, nil, errors.New("no such table: t")
	})
	if code, m, _ := callStudio(t, s, "POST", "db/query", `{"sql":"SELECT * FROM t"}`, nil); code != 500 || m["error"] != "no such table: t" {
		t.Errorf("db/query = %d %v", code, m)
	}
	s.DB = fnDB(t, "fnsqlite", func(q string, _ []driver.NamedValue) ([]string, [][]driver.Value, error) {
		return nil, nil, errors.New("disk I/O error")
	})
	if code, m, _ := callStudio(t, s, "POST", "db/query", `{"sql":"SELECT 1"}`, nil); code != 500 || m["error"] != "disk I/O error" {
		t.Errorf("a read without query_only = %d %v", code, m)
	}
}

// An app with no database, no accounts, no pages and no project folder: every tab answers, with empty lists.
func TestStudioWithNothing(t *testing.T) {
	origDefaultDB := defaultDB
	defaultDB = func() *db.Connection { return nil }
	defer func() { defaultDB = origDefaultDB }()
	for name, s := range map[string]*Studio{
		"no app":       {Profiler: NewProfiler()},
		"empty folder": {RootDir: t.TempDir(), Profiler: NewProfiler()},
	} {
		t.Run(name, func(t *testing.T) {
			for action, lists := range map[string][]string{
				"overview": {"env"}, "routes": {"pages", "endpoints", "serverFunctions"}, "graph": {"components", "contexts", "problems"},
				"services": {"services"}, "middlewares": {"global", "builtin", "routes"}, "impersonation": {"accounts"}, "db/tables": {"tables"},
				"migrations": {"migrations"}, "queue": {"jobs", "failed", "progress"}, "cache": {"entries"}, "profiler": {"entries"},
				"ui/catalog": {"catalog", "tables", "files"}, "diagnostics": {"problems"},
			} {
				code, m, w := callStudio(t, s, "GET", action, "", nil)
				if code != 200 {
					t.Errorf("%s = %d %s", action, code, w.Body.String())
					continue
				}
				for _, l := range lists {
					if _, ok := m[l].([]any); !ok {
						t.Errorf("%s: %s is %v, not a list", action, l, m[l])
					}
				}
			}
			for _, c := range [][3]string{
				{"POST", "db/query", `{"sql":"SELECT 1"}`}, {"GET", "db/rows?table=x", ""}, {"POST", "migrations/run", ""}, {"POST", "migrations/rollback", ""},
			} {
				if code, m, _ := callStudio(t, s, c[0], c[1], c[2], nil); code != 400 || m["error"] != "Database is not connected" {
					t.Errorf("%s = %d %v", c[1], code, m)
				}
			}
			if code, m, _ := callStudio(t, s, "POST", "impersonation/start", `{"id":1}`, nil); code != 400 {
				t.Errorf("impersonation/start = %d %v", code, m)
			}
			if code, m, _ := callStudio(t, s, "POST", "impersonation/stop", "", nil); code != 200 || m["currentUser"] != nil {
				t.Errorf("impersonation/stop = %d %v", code, m)
			}
		})
	}
}

// Whatever a request's body is, the answer is an error in JSON and nothing happens.
func TestStudioBodiesOfTheWrongKind(t *testing.T) {
	s := contractStudio(t)
	ran := []string{}
	s.DB = fnDB(t, "fnsqlite", func(q string, _ []driver.NamedValue) ([]string, [][]driver.Value, error) {
		if isTableList(q) {
			return []string{"name"}, nil, nil
		}
		if !strings.HasPrefix(q, "PRAGMA") {
			ran = append(ran, q)
		}
		return nil, nil, nil
	})
	orig := queue.Default.Driver()
	mem := queue.NewMemoryDriver()
	queue.UseDriver(mem)
	t.Cleanup(func() { queue.UseDriver(orig) })
	if err := mem.Fail(context.Background(), queue.Envelope{ID: "f1", Name: "x"}, errors.New("x")); err != nil {
		t.Fatal(err)
	}
	bodies := []string{
		"null", "[]", `"text"`, "7", "true", "{", "{}", "", "   ", `{"unknown":1}`, "\x00\xff", "a=1&b=2", `{"a":1}{"b":2}`,
		`{"id":null}`, `{"id":{}}`, `{"id":[1]}`, `{"id":true}`, `{"id":" "}`, `{"id":""}`, `{"all":"yes"}`, `{"all":1}`,
		`{"key":7}`, `{"key":null}`, `{"key":["a"]}`, `{"email":7}`, `{"email":" "}`,
		`{"sql":7}`, `{"sql":" \n"}`, `{"sql":["DELETE FROM t"],"allowWrite":true}`, `{"sql":"DELETE FROM t","allowWrite":"true"}`, `{"sql":"DELETE FROM t"}`,
		`{"name":7}`, `{"name":"../x"}`, `{"name":{}}`, `{"file":7}`, `{"file":"../../etc/passwd"}`, `{"file":"/etc/passwd"}`, `{"file":"lyn.json"}`, `{"file":"C:\\x.lyng"}`,
		`{"bundle":{}}`, `{"bundle":"x"}`, `{"bundle":" "}`, `{"bundle":"{\"$schema\":\"nope\"}"}`,
		`{"table":7}`, `{"table":"nope"}`, `{"model":["Task"]}`, `{"model":"Task","fields":[{"name":"a"}]}`, `{"model":"</script>"}`, `{"model":"Tâche 😀"}`,
		`{"file":"a.lyng","commit":7}`, `{"file":"a.lyng","commit":"main"}`, `{"channel":7}`, `{"channel":""}`,
	}
	actions := []string{"impersonation/start", "env/reveal", "db/query", "queue/retry", "queue/forget", "cache/forget", "ui/add", "ui/crud", "ui/export", "ui/install", "ui/remote/install", "live/send", "schedules/run", "queues/retry"}
	ui.RemoteFetcher = func(u string) (int, []byte, error) { t.Errorf("GitHub was asked for %s", u); return 404, nil, nil }
	ui.ResetRemote()
	t.Cleanup(func() { ui.RemoteFetcher = nil; ui.ResetRemote() })
	before := tree(t, s.RootDir)
	for _, action := range actions {
		for _, body := range bodies {
			code, m, w := callStudio(t, s, "POST", action, body, nil)
			if msg, _ := m["error"].(string); code < 400 || code >= 500 || msg == "" || strings.Contains(msg, "panic") {
				t.Errorf("%s with %q = %d %s", action, body, code, w.Body.String())
			}
		}
		// Too large to read: nobody needs 9 MB
		if code, m, _ := callStudio(t, s, "POST", action, `{"id":"`+strings.Repeat("x", 9<<20)+`"}`, nil); code != 413 && action != "env/reveal" {
			t.Errorf("%s with 9 MB = %d %v", action, code, m)
		}
	}
	if after := tree(t, s.RootDir); after != before {
		t.Errorf("files changed from\n%s\nto\n%s", before, after)
	}
	if len(ran) != 0 {
		t.Errorf("ran %q", ran)
	}
	if failed, _ := mem.Failed(context.Background()); len(failed) != 1 {
		t.Errorf("failed jobs %v", failed)
	}
	// A body that breaks off
	r := studioReq("POST", "/_lyn/studio/api/ui/add", "", true)
	r.Body = brokenBody{}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != 400 || !strings.Contains(w.Body.String(), "Failed to read the request") {
		t.Errorf("a body that breaks off = %d %s", w.Code, w.Body.String())
	}
}

type brokenBody struct{}

func (brokenBody) Read([]byte) (int, error) { return 0, errors.New("connection reset by peer") }
func (brokenBody) Close() error             { return nil }

func tree(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.Walk(dir, func(p string, fi os.FileInfo, err error) error {
		if err == nil && !fi.IsDir() {
			fmt.Fprintln(&b, p, fi.Size())
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// What goes wrong inside an action is an answer in JSON, not a broken connection.
func TestStudioAnswersAPanicWithJSON(t *testing.T) {
	s := contractStudio(t)
	s.Auth = auth.NewManager(panickyProvider{})
	s.Auth.Sessions = auth.NewSessionStore()
	code, m, w := callStudio(t, s, "GET", "impersonation", "", nil)
	if code != 500 || m["error"] != "the users API is down" {
		t.Errorf("= %d %s", code, w.Body.String())
	}
	// and what can't be written as JSON is an error, not a 200 without a body
	w = httptest.NewRecorder()
	writeStudioJSON(w, 200, map[string]any{"f": func() {}})
	if w.Code != 500 || !json.Valid(w.Body.Bytes()) || !strings.Contains(w.Body.String(), "can't be written as JSON") {
		t.Errorf("unencodable = %d %q", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	writeStudioJSON(w, 200, map[string]any{"n": math.NaN(), "m": 1})
	if w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"m":1,"n":null}` {
		t.Errorf("NaN = %d %q", w.Code, w.Body.String())
	}
}

type panickyProvider struct{}

func (panickyProvider) FindByID(string) (*auth.User, error)    { panic("the users API is down") }
func (panickyProvider) FindByEmail(string) (*auth.User, error) { panic("the users API is down") }
func (panickyProvider) ListUsers() ([]*auth.User, error)       { panic("the users API is down") }

// migrationsDB keeps the _lyn_migrations table, as a database would.
func migrationsDB(t *testing.T) *db.Connection {
	var mu sync.Mutex
	applied := map[string]int64{}
	return fnDB(t, "fnsqlite", func(q string, args []driver.NamedValue) ([]string, [][]driver.Value, error) {
		mu.Lock()
		defer mu.Unlock()
		if !strings.Contains(q, "_lyn_migrations") {
			return nil, nil, nil
		}
		switch {
		case strings.HasPrefix(q, "INSERT"):
			name, batch := "", int64(0)
			for _, a := range args {
				switch v := a.Value.(type) {
				case string:
					if strings.HasPrefix(v, "00") {
						name = v
					}
				case int64:
					batch = v
				}
			}
			applied[name] = batch
		case strings.HasPrefix(q, "DELETE"):
			delete(applied, args[0].Value.(string))
		case strings.HasPrefix(q, "SELECT"):
			var rows [][]driver.Value
			for name, batch := range applied {
				rows = append(rows, []driver.Value{name, batch, "2026-01-02T03:04:05Z"})
			}
			slices.SortFunc(rows, func(a, b []driver.Value) int {
				if a[1] != b[1] {
					return int(b[1].(int64) - a[1].(int64))
				}
				return strings.Compare(b[0].(string), a[0].(string))
			})
			return []string{"name", "batch", "ran_at"}, rows, nil
		}
		return nil, nil, nil
	})
}

// atOnce calls an action n times at the same moment and returns the statuses, sorted, and the answers.
func atOnce(t *testing.T, s *Studio, n int, action, body string) ([]int, []map[string]any) {
	t.Helper()
	codes, answers := make([]int, n), make([]map[string]any, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes[i], answers[i], _ = callStudio(t, s, "POST", action, body, nil)
		}()
	}
	wg.Wait()
	slices.Sort(codes)
	return codes, answers
}

// Two clicks on "Run migrations" (or two tabs) run each migration once, one after the other.
func TestStudioMigrationsAtOnce(t *testing.T) {
	s := contractStudio(t)
	conn := migrationsDB(t)
	var running, ups, downs atomic.Int32
	step := func(count *atomic.Int32) func(context.Context, *db.Connection) error {
		return func(context.Context, *db.Connection) error {
			if running.Add(1) > 1 {
				t.Error("two migrations run at the same time")
			}
			time.Sleep(20 * time.Millisecond)
			count.Add(1)
			running.Add(-1)
			return nil
		}
	}
	s.Migrator = db.NewMigrator(conn, "", db.Migration{Name: "001_a", Up: step(&ups), Down: step(&downs)}, db.Migration{Name: "002_b", Up: step(&ups), Down: step(&downs)})
	codes, answers := atOnce(t, s, 4, "migrations/run", "")
	if !slices.Equal(codes, []int{200, 200, 200, 200}) || ups.Load() != 2 {
		t.Fatalf("run = %v, %d ran: %v", codes, ups.Load(), answers)
	}
	applied := 0
	for _, a := range answers {
		applied += len(a["applied"].([]any))
		for _, m := range a["migrations"].([]any) {
			mustHave(t, "migration", m.(map[string]any), "migration", "status", "batch", "ran_at")
			if m.(map[string]any)["status"] != "ran" || m.(map[string]any)["batch"] != 1.0 || m.(map[string]any)["ran_at"] != "2026-01-02T03:04:05Z" {
				t.Errorf("after the run: %v", m)
			}
		}
	}
	if applied != 2 {
		t.Errorf("%d migrations reported as applied: %v", applied, answers)
	}
	codes, answers = atOnce(t, s, 3, "migrations/rollback", "")
	if !slices.Equal(codes, []int{200, 200, 200}) || downs.Load() != 2 {
		t.Fatalf("rollback = %v, %d undone: %v", codes, downs.Load(), answers)
	}
	for _, a := range answers {
		if a["rolledBack"] == nil {
			t.Errorf("rolledBack is null: %v", a)
		}
	}
}

// A failed migration is an error with its name, and the ones before it stay.
func TestStudioFailedMigration(t *testing.T) {
	s := contractStudio(t)
	s.Migrator = db.NewMigrator(migrationsDB(t), "",
		db.Migration{Name: "001_a", UpSQL: "CREATE TABLE a (id INT)"},
		db.Migration{Name: "002_b", Up: func(context.Context, *db.Connection) error { return errors.New("syntax error near </script>") }})
	code, m, _ := callStudio(t, s, "POST", "migrations/run", "", nil)
	if msg, _ := m["error"].(string); code != 500 || !strings.Contains(msg, "002_b") || !strings.Contains(msg, "syntax error near </script>") {
		t.Errorf("run = %d %v", code, m)
	}
	_, m, _ = callStudio(t, s, "GET", "migrations", "", nil)
	got := m["migrations"].([]any)
	if len(got) != 2 || got[0].(map[string]any)["status"] != "ran" || got[1].(map[string]any)["status"] != "pending" || got[1].(map[string]any)["batch"] != nil || got[1].(map[string]any)["ran_at"] != nil {
		t.Errorf("migrations = %v", got)
	}
}

// A double click installs once and says so the second time.
func TestStudioInstallsAtOnce(t *testing.T) {
	s := contractStudio(t)
	codes, answers := atOnce(t, s, 4, "ui/add", `{"name":"Modal"}`)
	if !slices.Equal(codes, []int{200, 422, 422, 422}) {
		t.Errorf("ui/add = %v %v", codes, answers)
	}
	codes, answers = atOnce(t, s, 3, "ui/crud", `{"model":"Task","fields":"title:string"}`)
	if !slices.Equal(codes, []int{200, 422, 422}) {
		t.Errorf("ui/crud = %v %v", codes, answers)
	}
	if migs, _ := filepath.Glob(filepath.Join(s.RootDir, "database", "migrations", "*")); len(migs) != 1 {
		t.Errorf("migrations %v", migs)
	}
	bundle, _ := json.Marshal(ui.Bundle{Schema: ui.BundleSchema, Name: "Hint", Source: "package x\n\nimport \"github.com/lynjsx/lyn-go/lyn\"\n\nfunc Hint() lyn.Node {\n\treturn (<b>hi</b>)\n}\n"})
	body, _ := json.Marshal(map[string]any{"bundle": string(bundle)})
	codes, answers = atOnce(t, s, 3, "ui/install", string(body))
	if !slices.Equal(codes, []int{200, 422, 422}) {
		t.Errorf("ui/install = %v %v", codes, answers)
	}
}

// The generator tells what it left out in a list, also when that is nothing.
func TestStudioCrudAnswerAndFailures(t *testing.T) {
	s := contractStudio(t)
	code, m, _ := callStudio(t, s, "POST", "ui/crud", `{"model":"Task","fields":"title:string"}`, nil)
	if l, ok := m["leftOut"].([]any); code != 200 || !ok || len(l) != 0 {
		t.Errorf("leftOut = %v (%d)", m["leftOut"], code)
	}
	// A project folder nothing can be written to: an error, and no page without its table
	s = contractStudio(t)
	if err := os.WriteFile(filepath.Join(s.RootDir, "database"), []byte("a file"), 0o644); err != nil {
		t.Fatal(err)
	}
	before := tree(t, s.RootDir)
	code, m, _ = callStudio(t, s, "POST", "ui/crud", `{"model":"Task","fields":"title:string"}`, nil)
	if code != 422 || m["error"] == "" {
		t.Errorf("crud without a place for the migration = %d %v", code, m)
	}
	if after := tree(t, s.RootDir); after != before {
		t.Errorf("left behind:\n%s", after)
	}
}

func TestStudioReadOnlyProject(t *testing.T) {
	if os.Getuid() <= 0 {
		t.Skip("file modes don't stop this user")
	}
	s := contractStudio(t)
	for _, d := range []string{"ui/components", "ui/pages", "ui", "."} {
		p := filepath.Join(s.RootDir, d)
		_ = os.MkdirAll(p, 0o755)
		if err := os.Chmod(p, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(p, 0o755) })
	}
	for _, c := range [][2]string{{"ui/add", `{"name":"Modal"}`}, {"ui/crud", `{"model":"Task","fields":"title:string"}`}} {
		code, m, _ := callStudio(t, s, "POST", c[0], c[1], nil)
		if msg, _ := m["error"].(string); code != 422 || !strings.Contains(msg, "permission denied") {
			t.Errorf("%s = %d %v", c[0], code, m)
		}
	}
	for _, action := range []string{"overview", "graph", "routes", "diagnostics", "ui/catalog"} {
		if code, _, w := callStudio(t, s, "GET", action, "", nil); code != 200 {
			t.Errorf("%s = %d %s", action, code, w.Body.String())
		}
	}
}

// Whoever is impersonated, and by whom, is right with every place a session can be kept, and an account that isn't
// there changes nothing.
func TestStudioImpersonationWithEverySessionStore(t *testing.T) {
	files := cache.NewFileStore(filepath.Join(t.TempDir(), "sessions"))
	for name, setup := range map[string]func(*auth.SessionStore){
		"memory":  func(*auth.SessionStore) {},
		"backend": func(st *auth.SessionStore) { st.Backend = cache.NewMemoryStore() },
		"files":   func(st *auth.SessionStore) { st.Backend = files },
		"cookies": func(st *auth.SessionStore) {
			if err := st.UseCookies(bytes.Repeat([]byte("k"), 32)); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := contractStudio(t)
			big := "9007199254740993" // more digits than a JavaScript number has
			s.Auth = auth.NewManager(&testUserProvider{users: []*auth.User{
				{ID: "7", Email: "ada@example.com", Name: "Ada", Role: "admin"}, {ID: big, Email: "bob@example.com", Name: "Bob </script>", Role: "user"}}})
			s.Auth.Sessions = auth.NewSessionStore()
			setup(s.Auth.Sessions)
			jar := map[string]*http.Cookie{}
			keep := func(w *httptest.ResponseRecorder) {
				for _, c := range w.Result().Cookies() {
					jar[c.Name] = c
				}
			}
			with := func(r *http.Request) {
				for _, c := range jar {
					r.AddCookie(c)
				}
			}
			do := func(method, action, body string) (int, map[string]any) {
				t.Helper()
				// Through the app, as a browser: that is what lets a session in a cookie change
				r := studioReq(method, "/_lyn/studio/api/"+action, body, true)
				with(r)
				w := httptest.NewRecorder()
				s.App.ServeHTTP(w, r)
				keep(w)
				return w.Code, parityJSON(t, w)
			}
			check := func(when, user string, impersonator any) {
				t.Helper()
				_, m := do("GET", "impersonation", "")
				current, _ := m["currentUser"].(map[string]any)
				if fmt.Sprint(current["id"]) != user || m["impersonatorId"] != impersonator || m["isImpersonating"] != (impersonator != nil) {
					t.Errorf("%s: %v impersonated by %v (%v), want %s by %v", when, current["id"], m["impersonatorId"], m["isImpersonating"], user, impersonator)
				}
			}
			w := httptest.NewRecorder()
			s.Auth.Login(w, httptest.NewRequest("GET", "/", nil), &auth.User{ID: "7", Email: "ada@example.com", Name: "Ada", Role: "admin"})
			keep(w)
			check("signed in", "7", nil)
			for _, body := range []string{`{"id":"nobody"}`, `{"id":8}`, `{"id":9007199254740992}`, `{"email":"x@example.com"}`} {
				if code, m := do("POST", "impersonation/start", body); code != 404 || m["error"] != "User not found" {
					t.Errorf("%s = %d %v", body, code, m)
				}
			}
			check("after accounts that aren't there", "7", nil)
			for _, body := range []string{`{"id":"` + big + `"}`, `{"id":` + big + `}`, `{"email":"bob@example.com"}`} {
				code, m := do("POST", "impersonation/start", body)
				if code != 200 || m["impersonatorId"] != "7" || m["currentUser"].(map[string]any)["id"] != big {
					t.Errorf("start %s = %d %v", body, code, m)
				}
				check("impersonating", big, "7")
			}
			if code, _ := do("POST", "impersonation/start", `{"id":"nobody"}`); code != 404 {
				t.Errorf("unknown = %d", code)
			}
			check("still impersonating", big, "7")
			if code, m := do("POST", "impersonation/stop", ""); code != 200 || m["currentUser"].(map[string]any)["id"] != "7" {
				t.Errorf("stop = %d %v", code, m)
			}
			check("stopped", "7", nil)
			// A changed session cookie is nobody's
			for n, c := range jar {
				c2 := *c
				first := "x"
				if c.Value[0] == 'x' { // (one time in 64)
					first = "y"
				}
				c2.Value = first + c.Value[1:]
				jar[n] = &c2
			}
			_, m := do("GET", "impersonation", "")
			if m["currentUser"] != nil || m["isImpersonating"] != false {
				t.Errorf("with a tampered cookie: %v", m)
			}
		})
	}
}

// Without an auth provider the accounts are the users table's.
func TestStudioAccountsFromTheUsersTable(t *testing.T) {
	s := contractStudio(t)
	s.Auth = auth.NewManager(nil)
	s.Auth.Sessions = auth.NewSessionStore()
	s.DB = fnDB(t, "fnsqlite", func(q string, _ []driver.NamedValue) ([]string, [][]driver.Value, error) {
		if isTableList(q) {
			return []string{"name"}, [][]driver.Value{{"users"}}, nil
		}
		if strings.HasPrefix(q, "SELECT") {
			return []string{"id", "name", "email", "password", "role"}, [][]driver.Value{
				{int64(1234567), "Ada", "ada@example.com", "$2a$hash", nil}, {"b-2", nil, []byte("bob@example.com"), nil, "admin"}}, nil
		}
		return nil, nil, nil
	})
	_, m, w := callStudio(t, s, "GET", "impersonation", "", nil)
	want := []any{
		map[string]any{"id": "1234567", "name": "Ada", "email": "ada@example.com", "role": ""},
		map[string]any{"id": "b-2", "name": "", "email": "bob@example.com", "role": "admin"},
	}
	if a, _ := json.Marshal(m["accounts"]); string(a) != string(mustJSON(t, want)) || strings.Contains(w.Body.String(), "hash") {
		t.Errorf("accounts %s", a)
	}
	for body, name := range map[string]string{`{"id":1234567}`: "Ada", `{"email":"BOB@example.com"}`: ""} {
		code, m, _ := callStudio(t, s, "POST", "impersonation/start", body, nil)
		if code != 200 || m["currentUser"].(map[string]any)["name"] != name || m["impersonatorId"] != nil {
			t.Errorf("%s = %d %v", body, code, m)
		}
	}
	if code, m, _ := callStudio(t, s, "POST", "impersonation/start", `{"id":"9"}`, nil); code != 404 {
		t.Errorf("unknown = %d %v", code, m)
	}
	// The page lists 50 accounts, not a million
	many := make([]*auth.User, 60)
	for i := range many {
		many[i] = &auth.User{ID: fmt.Sprint(i)}
	}
	s.Auth.Provider = &testUserProvider{users: many}
	if _, m, _ := callStudio(t, s, "GET", "impersonation", "", nil); len(m["accounts"].([]any)) != 50 {
		t.Errorf("%d accounts listed", len(m["accounts"].([]any)))
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Job ids go back exactly as the page got them, whatever they are, and a job is retried once.
func TestStudioQueueIDsAndRetries(t *testing.T) {
	s := contractStudio(t)
	orig := queue.Default.Driver()
	t.Cleanup(func() { queue.UseDriver(orig) })
	ctx := context.Background()
	mem := queue.NewMemoryDriver()
	queue.UseDriver(mem)
	ids := []string{"job_1f", "42", "9007199254740993", `we"ird </script>`, "日本 😀"}
	fail := func() {
		for _, id := range ids {
			if err := mem.Fail(ctx, queue.Envelope{ID: id, Name: "mail"}, errors.New("boom")); err != nil {
				t.Fatal(err)
			}
		}
	}
	fail()
	_, m, w := callStudio(t, s, "GET", "queue", "", nil)
	numbers := map[string]string{} // the id as the answer has it, digit for digit
	var raw struct {
		Failed []struct {
			ID    json.Number
			JobID string
		}
	}
	dec := json.NewDecoder(bytes.NewReader(w.Body.Bytes()))
	dec.UseNumber()
	if err := dec.Decode(&raw); err != nil {
		t.Fatal(err)
	}
	for _, f := range raw.Failed {
		numbers[f.JobID] = f.ID.String()
		if n, err := f.ID.Int64(); err != nil || n < 0 || n > 1<<53-1 {
			t.Errorf("the page can't send %s back exactly", f.ID)
		}
	}
	if len(numbers) != len(ids) || m["stats"].(map[string]any)["failed"] != 5.0 {
		t.Fatalf("failed jobs %v", raw.Failed)
	}
	for _, id := range ids {
		if code, m, _ := callStudio(t, s, "POST", "queue/retry", `{"id":`+numbers[id]+`}`, nil); code != 200 || m["jobId"] != id || m["retried"] != 1.0 {
			t.Errorf("retry %s = %d %v", id, code, m)
		}
		if code, _, _ := callStudio(t, s, "POST", "queue/retry", `{"id":`+numbers[id]+`}`, nil); code != 404 {
			t.Errorf("a second retry of %s = %d", id, code)
		}
	}
	fail()
	for _, id := range ids {
		if code, m, _ := callStudio(t, s, "POST", "queue/forget", string(mustJSON(t, map[string]any{"id": id})), nil); code != 200 || m["ok"] != true || m["removed"] != 1.0 {
			t.Errorf("forget %s = %d %v", id, code, m)
		}
		if code, m, _ := callStudio(t, s, "POST", "queue/forget", string(mustJSON(t, map[string]any{"id": id})), nil); code != 404 || !strings.Contains(m["error"].(string), "no failed job "+id) {
			t.Errorf("forget %s again = %d %v", id, code, m)
		}
	}
	fail()
	codes, answers := atOnce(t, s, 3, "queue/retry", `{"all":true}`)
	retried := 0.0
	for _, a := range answers {
		retried += a["retried"].(float64)
	}
	if !slices.Equal(codes, []int{200, 200, 200}) || retried != 5 {
		t.Errorf("retry all three times at once = %v, %v jobs", codes, retried)
	}
	if code, m, _ := callStudio(t, s, "POST", "queues/retry", `{"id":"nope"}`, nil); code != 400 {
		t.Errorf("queues/retry = %d %v", code, m)
	}
}

func TestIDText(t *testing.T) {
	for raw, want := range map[string]string{
		`7`: "7", `"7"`: "7", `" a "`: "a", `9007199254740993`: "9007199254740993", `1e6`: "1000000", `1.0`: "1", `-3`: "-3", `1.5`: "1.5",
		`123456789012345678901234567890`: "123456789012345680000000000000", `1e999`: "1e999",
		`null`: "", `true`: "", `{}`: "", `[1]`: "", ``: "", `{`: "",
	} {
		if got := idText(json.RawMessage(raw)); got != want {
			t.Errorf("%s = %q, want %q", raw, got, want)
		}
	}
}

// More jobs than a page shows, and a queue whose storage is down.
func TestStudioQueueLimitsAndErrors(t *testing.T) {
	s := contractStudio(t)
	orig := queue.Default.Driver()
	t.Cleanup(func() { queue.UseDriver(orig) })
	ctx := context.Background()
	mem := queue.NewMemoryDriver()
	queue.UseDriver(mem)
	ran := 0
	trace.ClearRecent()
	t.Cleanup(trace.ClearRecent)
	queue.Register("edge_job", func(ctx context.Context, _ map[string]any) error {
		_, sp := trace.Start(ctx, "a job of the app")
		sp.End()
		ran++
		return nil
	})
	for i := range 130 {
		if err := mem.Push(ctx, queue.Envelope{ID: fmt.Sprintf("j%03d", i), Name: "edge_job", Queue: []string{"default", "mail"}[i%2], Payload: json.RawMessage(`{"n":` + fmt.Sprint(i) + `}`), MaxTries: 1, CreatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
		if err := mem.Fail(ctx, queue.Envelope{ID: fmt.Sprintf("f%03d", i), Name: "x"}, errors.New("x")); err != nil {
			t.Fatal(err)
		}
	}
	if payloadOf(json.RawMessage("not json")) != "not json" || payloadOf(nil) != "" {
		t.Error("a payload that isn't JSON is shown as it is")
	}
	for i := range 30 {
		queue.Default.ReportProgress(fmt.Sprintf("p%d", i), 50, "half")
	}
	_, m, _ := callStudio(t, s, "GET", "queue", "", nil)
	jobs, failed := m["jobs"].([]any), m["failed"].([]any)
	if len(jobs) != 50 || len(failed) != 50 || len(m["progress"].([]any)) != 25 {
		t.Fatalf("%d jobs, %d failed, %d progress", len(jobs), len(failed), len(m["progress"].([]any)))
	}
	if failed[0].(map[string]any)["jobId"] != "f129" || jobs[0].(map[string]any)["payload"].(map[string]any)["n"] != 0.0 || jobs[0].(map[string]any)["queue"] != "default" {
		t.Errorf("newest failed job %v, first job %v", failed[0], jobs[0])
	}
	if q := m["stats"].(map[string]any)["queues"].(map[string]any); q["default"] != 65.0 || q["mail"] != 65.0 {
		t.Errorf("queues %v", q)
	}
	// 25 unless asked, never more than 100, only the named queues
	for _, c := range []struct {
		body string
		want float64
	}{{"", 25}, {`{"maxJobs":-1,"queue":" mail , "}`, 25}, {`{"maxJobs":100000}`, 80}, {`{"maxJobs":5}`, 0}} {
		if code, m, _ := callStudio(t, s, "POST", "queue/work", c.body, nil); code != 200 || m["processed"] != c.want {
			t.Errorf("work %s = %d %v, want %v", c.body, code, m["processed"], c.want)
		}
	}
	if ran != 130 {
		t.Errorf("%d jobs ran", ran)
	}
	if spans := trace.RecentSpans(); len(spans) != 130 { // the jobs' own, though Studio's aren't kept
		t.Errorf("%d spans kept", len(spans))
	}
	if code, m, _ := callStudio(t, s, "POST", "queue/work", `{"maxJobs":"many"}`, nil); code != 422 {
		t.Errorf("maxJobs as text = %d %v", code, m)
	}

	broken := &brokenQueue{Driver: mem, failedErr: errors.New("queue storage is down"), pendingErr: errors.New("queue storage is down")}
	queue.UseDriver(broken)
	for _, c := range [][3]string{{"GET", "queue"}, {"POST", "queue/retry", `{"all":true}`}, {"POST", "queue/forget", `{"all":true}`}, {"POST", "queue/forget", `{"id":"f1"}`}} {
		if code, m, _ := callStudio(t, s, c[0], c[1], c[2], nil); code != 500 || m["error"] != "queue storage is down" {
			t.Errorf("%s = %d %v", c[1], code, m)
		}
	}
	// A password in the reason of a refusal (here a 400) is masked as in that of a failure
	broken.failedErr = errors.New("redis://app:" + theSecret + "@cache.internal is down")
	if code, m, _ := callStudio(t, s, "POST", "queues/retry", `{"id":"f1"}`, nil); code != 400 || m["error"] != "redis://••••••••@cache.internal is down" {
		t.Errorf("queues/retry = %d %v", code, m)
	}
	broken.pendingErr = nil
	if code, m, _ := callStudio(t, s, "GET", "queue", "", nil); code != 500 {
		t.Errorf("queue without its failed jobs = %d %v", code, m)
	}
}

type brokenQueue struct {
	queue.Driver
	failedErr, pendingErr error
}

func (b *brokenQueue) Failed(ctx context.Context) ([]queue.FailedJob, error) { return nil, b.failedErr }
func (b *brokenQueue) Pending(ctx context.Context) ([]queue.Envelope, error) {
	if b.pendingErr != nil {
		return nil, b.pendingErr
	}
	return b.Driver.Pending(ctx)
}
func (b *brokenQueue) ForgetFailed(context.Context, string) (bool, error) { return false, b.failedErr }
func (b *brokenQueue) RetryFailed(context.Context, string) error          { return b.failedErr }
func (b *brokenQueue) FlushFailed(context.Context) (int, error)           { return 0, b.failedErr }

// Stores that can't list their keys, or fail at it, say so.
func TestStudioCacheStores(t *testing.T) {
	s := contractStudio(t)
	orig := cache.Default()
	t.Cleanup(func() { cache.Use(orig) })
	mem := cache.NewMemoryStore()
	odd := "a</script>\"\n😀\x00"
	if err := mem.Put(context.Background(), odd, []byte{0xff}, 0); err != nil {
		t.Fatal(err)
	}
	cache.Use(mem)
	_, m, _ := callStudio(t, s, "GET", "cache", "", nil)
	if e := m["entries"].([]any); len(e) != 1 || e[0].(map[string]any)["key"] != odd || e[0].(map[string]any)["bytes"] != 1.0 {
		t.Errorf("entries %v", m["entries"])
	}
	if _, m, _ := callStudio(t, s, "POST", "cache/forget", string(mustJSON(t, map[string]any{"key": odd})), nil); m["ok"] != true || len(mem.Keys()) != 0 {
		t.Errorf("forget %v, left %q", m, mem.Keys())
	}
	cache.Use(plainStore{mem})
	if _, m, _ := callStudio(t, s, "GET", "cache", "", nil); m["store"] != "plainStore" || m["listed"] != false || m["error"] != nil || len(m["entries"].([]any)) != 0 {
		t.Errorf("a store without a list: %v", m)
	}
	cache.Use(failingStore{mem})
	if code, m, _ := callStudio(t, s, "GET", "cache", "", nil); code != 200 || m["listed"] != true || m["error"] != "redis: connection refused" || len(m["entries"].([]any)) != 0 {
		t.Errorf("a store that fails: %d %v", code, m)
	}
	if _, m, _ := callStudio(t, s, "POST", "cache/flush", "", nil); m["ok"] != false {
		t.Errorf("a flush that failed: %v", m)
	}
}

type plainStore struct{ cache.Store }
type failingStore struct{ cache.Store }

func (failingStore) Entries(context.Context, int) ([]cache.Entry, error) {
	return nil, errors.New("redis: connection refused")
}
func (failingStore) Flush(context.Context) error { return errors.New("redis: connection refused") }

// Endpoints, services and middlewares as they are declared, with the defaults the framework uses.
func TestStudioListsEndpointsAndServices(t *testing.T) {
	s := contractStudio(t)
	s.App.SPA = false
	s.App.Routes.RegisterEndpoint(lyn.EndpointRoute{Method: "POST", Pattern: "/api/orders/{id}", Name: "pages.Order", Auth: &lyn.AuthMeta{Required: true},
		Params: []lyn.ParamMeta{{Name: "id", Type: "int"}, {Name: "note", Type: "string", Optional: true}}})
	_, m, _ := callStudio(t, s, "GET", "routes", "", nil)
	ep := m["endpoints"].([]any)[0].(map[string]any)
	mustHave(t, "endpoint", ep, "method", "path", "function", "params", "attributes")
	if ep["method"] != "POST" || ep["path"] != "/api/orders/{id}" || ep["function"] != "pages.Order" || len(ep["params"].([]any)) != 2 ||
		ep["params"].([]any)[1].(map[string]any)["optional"] != true || !strings.HasPrefix(ep["attributes"].([]any)[0].(string), "//lyn:auth") {
		t.Errorf("endpoint %v", ep)
	}
	if pages := m["pages"].([]any); pages[0].(map[string]any)["layouts"] == nil {
		t.Errorf("layouts of a page without one: %v", pages[0])
	}
	_, m, _ = callStudio(t, s, "GET", "middlewares", "", nil)
	kinds := map[string]map[string]any{}
	for _, r := range m["routes"].([]any) {
		kinds[r.(map[string]any)["kind"].(string)] = r.(map[string]any)
	}
	if kinds["endpoint"]["protected"] != true || kinds["endpoint"]["target"] != "/api/orders/{id}" || kinds["rpc"]["protected"] != false || kinds["rpc"]["target"] != "pages.Save()" || kinds["page"]["protected"] != true {
		t.Errorf("routes %v", kinds)
	}
	if _, m, _ := callStudio(t, s, "GET", "overview", "", nil); m["navigation"] != "mpa" || m["endpointsCount"] != 1.0 {
		t.Errorf("overview: %v, %v endpoints", m["navigation"], m["endpointsCount"])
	}

	orig := service.Default
	t.Cleanup(func() { service.Default = orig })
	service.Default = service.NewMesh("")
	for _, c := range []service.Config{
		{Name: "billing", URL: "http://user:pw@127.0.0.1:9001"},
		{Name: "search", URLs: []string{"http://127.0.0.1:9002", "http://127.0.0.1:9003"}, Prefixes: []string{"app/search."}, Timeout: 3 * time.Second, Retries: 2, Secret: strings.Repeat("s3cret-", 6)},
	} {
		if err := service.Register(c); err != nil {
			t.Fatal(err)
		}
	}
	_, m, w := callStudio(t, s, "GET", "services", "", nil)
	list := m["services"].([]any)
	if len(list) != 2 || strings.Contains(w.Body.String(), "s3cret") || strings.Contains(w.Body.String(), "pw@") {
		t.Fatalf("services %s", w.Body.String())
	}
	b, sr := list[0].(map[string]any), list[1].(map[string]any)
	mustHave(t, "service", b, "name", "url", "urls", "replicas", "prefixes", "timeoutSeconds", "retries", "signed")
	if b["name"] != "billing" || b["url"] != "http://user:••••••••@127.0.0.1:9001" || b["timeoutSeconds"] != 10.0 || len(b["urls"].([]any)) != 1 || b["replicas"] != 1.0 || len(b["prefixes"].([]any)) > 1 || b["signed"] != false {
		t.Errorf("billing %v", b)
	}
	if sr["timeoutSeconds"] != 3.0 || len(sr["urls"].([]any)) != 2 || sr["replicas"] != 2.0 || sr["retries"] != 2.0 || sr["signed"] != true {
		t.Errorf("search %v", sr)
	}
}

// The recent errors on the overview are the requests that failed.
func TestStudioCountsErrorsAndHidesWhatItCannotRead(t *testing.T) {
	s := contractStudio(t)
	form, jsonType := http.Header{"Content-Type": {"application/x-www-form-urlencoded"}}, http.Header{"Content-Type": {"application/json"}}
	long := strings.Repeat("x", lyn.ProfiledBodyBytes)
	s.Profiler.ParamsOf = func(fn string) ([]string, bool) { return []string{"name", "password"}, fn == "pages.Known" }
	for i, rec := range []lyn.RequestRecord{
		{Path: "/a", Status: 200, IP: "127.0.0.1"},
		{Path: "/b", Status: 503, IP: "[::1]:4711"},
		{Path: "/c", Status: 200, Error: "boom"},
		{Path: "/d", Status: 200, Headers: form, Body: "password=hunter2&name=ada&tag=a&tag=b"},
		{Path: "/e", Status: 200, Headers: form, Body: "password=hunter2&x=" + long},
		{Path: "/f", Status: 200, Headers: jsonType, Body: `{"password":"hunter2","list":[{"token":"hunter2"},7]}`},
		{Path: "/g", Status: 200, Headers: jsonType, Body: `{"password":"hunter2","x":"` + long},
		{Path: "/h", Status: 200, Headers: jsonType, Body: `{"password":"hunter2"`},
		{Path: "/i", Status: 200, RPC: []lyn.RPCNote{{Fn: "pages.Gone", Args: json.RawMessage(`["hunter2",{"a":"hunter2","n":1},["hunter2"],true]`)}}},
		{Path: "/j", Status: 200, RPC: []lyn.RPCNote{{Fn: "pages.Known", Args: json.RawMessage(`["ada","hunter2","hunter2"]`)}, {Fn: "pages.Known", Args: json.RawMessage(`{"password":"hunter2"}`)}, {Fn: "x", Args: json.RawMessage(`{`)}}, RPCBatch: true},
		{Path: "/k", Status: 200, ResponseHeaders: jsonType, ResponsePreview: `{"api_key":"hunter2","items":["` + strings.Repeat("é", 4096) + `"]}`},
		{Path: "/l", Status: 200, ResponseHeaders: http.Header{"Content-Type": {"text/plain"}}, ResponsePreview: strings.Repeat("é", 4096)},
	} {
		rec.Timestamp = time.Unix(int64(1000+i), 0)
		s.Profiler.RecordRequest(rec)
	}
	_, m, _ := callStudio(t, s, "GET", "overview", "", nil)
	if m["recentRequests"] != 12.0 || m["recentErrors"] != 2.0 {
		t.Errorf("%v requests, %v errors", m["recentRequests"], m["recentErrors"])
	}
	_, m, w := callStudio(t, s, "GET", "profiler", "", nil)
	if strings.Contains(w.Body.String(), "hunter2") {
		t.Errorf("a secret is shown: %s", w.Body.String())
	}
	by := map[string]map[string]any{}
	for _, e := range m["entries"].([]any) {
		by[e.(map[string]any)["path"].(string)] = e.(map[string]any)
	}
	body := func(p string) string {
		b, _ := json.Marshal(by[p]["params"].(map[string]any)["body"])
		return string(b)
	}
	if by["/a"]["ip"] != "127.0.0.1" || by["/b"]["ip"] != "::1" || by["/c"]["error"] != "boom" {
		t.Errorf("ip %v and %v, error %v", by["/a"]["ip"], by["/b"]["ip"], by["/c"]["error"])
	}
	for p, want := range map[string]string{
		"/d": `{"name":"ada","password":"` + redacted + `","tag":["a","b"]}`,
		"/e": `"(a form of 64 KB or more: not shown)"`,
		"/f": `{"list":[{"token":"` + redacted + `"},7],"password":"` + redacted + `"}`,
		"/g": `"(JSON of 64 KB or more: not shown)"`,
		"/h": `"(not valid JSON: not shown)"`,
		"/i": `{"args":["` + redacted + `",{"a":"` + redacted + `","n":1},["` + redacted + `"],true],"fn":"pages.Gone"}`,
		"/j": `{"batch":[{"args":["ada","` + redacted + `","` + redacted + `"],"fn":"pages.Known"},{"args":{"password":"` + redacted + `"},"fn":"pages.Known"},{"args":[],"fn":"x"}]}`,
	} {
		if got := body(p); strings.NewReplacer(`\u003c`, "<", `\u003e`, ">").Replace(got) != want {
			t.Errorf("%s = %s, want %s", p, got, want)
		}
	}
	for _, p := range []string{"/k", "/l"} {
		if pre, _ := by[p]["response"].(map[string]any)["preview"].(string); !strings.HasSuffix(pre, "…") || len(pre) > maxPreviewBytes+3 || strings.Contains(pre, "\ufffd") {
			t.Errorf("%s: a preview of %d bytes", p, len(pre))
		}
	}
}

// fullStore reads, but can't write any more.
type fullStore struct {
	cache.Store
	full bool
}

func (f *fullStore) Put(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	if f.full {
		return errors.New("no space left")
	}
	return f.Store.Put(ctx, key, value, ttl)
}

// "Stopped" is only said of an impersonation that has stopped.
func TestImpersonationThatCannotBeStopped(t *testing.T) {
	s := contractStudio(t)
	store := &fullStore{Store: cache.NewMemoryStore()}
	s.Auth = auth.NewManager(auth.NewMemoryUserProvider(&auth.User{ID: "7", Email: "ada@example.com"}))
	s.Auth.Sessions.Backend = store
	code, _, w := callStudio(t, s, "POST", "impersonation/start", `{"email":"ada@example.com"}`, nil)
	if code != 200 {
		t.Fatalf("start = %d", code)
	}
	stop := func() (int, map[string]any) {
		code, m, _ := callStudio(t, s, "POST", "impersonation/stop", "", func(r *http.Request) { r.AddCookie(w.Result().Cookies()[0]) })
		return code, m
	}
	store.full = true
	if code, m := stop(); code != 503 || !strings.Contains(fmt.Sprint(m["error"]), "couldn't be stopped") {
		t.Errorf("a store that is full: %d %v", code, m)
	}
	store.full = false
	if code, m := stop(); code != 200 || m["isImpersonating"] != false {
		t.Errorf("%d %v", code, m)
	}
}
