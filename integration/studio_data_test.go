package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
	"github.com/lynjsx/lyn-go/src/cache"
	"github.com/lynjsx/lyn-go/src/db"
	"github.com/lynjsx/lyn-go/src/dev"
	"github.com/lynjsx/lyn-go/src/queue"
)

func studioOn(t *testing.T, conn *db.Connection) func(action, body string) (int, map[string]any) {
	t.Helper()
	app := lyn.NewApp()
	app.Hot = true
	st := dev.NewStudio(t.TempDir(), app)
	st.DB = conn
	return func(action, body string) (int, map[string]any) {
		t.Helper()
		method := http.MethodGet
		if body != "" {
			method = http.MethodPost
		}
		r := httptest.NewRequest(method, "http://localhost/_lyn/studio/api/"+action, strings.NewReader(body))
		r.RemoteAddr = "127.0.0.1:1"
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Lyn-Studio", "1")
		w := httptest.NewRecorder()
		st.ServeHTTP(w, r)
		var m map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
			t.Fatalf("%s: %d %q", action, w.Code, w.Body.String())
		}
		return w.Code, m
	}
}

// Studio's Database tab on tables whose names need quoting, without a primary key, with more rows than a page, and
// with every kind of value the server has.
func TestStudioBrowsesRealTables(t *testing.T) {
	names := []string{"it_order-items", `it_we"ird's t]b` + "`le", "it_日本語", "it_a.b", "it_UPPER case", "it_</script>"}
	forEachEngine(t, func(t *testing.T, e engine) {
		conn := e.open(t)
		ctx := ctxT(t, time.Minute)
		exec := func(q string) {
			t.Helper()
			if _, err := conn.DB.ExecContext(ctx, q); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
		}
		drop := func() {
			for _, n := range append([]string{"it_values", "it_many", "it_empty", "it_keys"}, names...) {
				_, _ = conn.DB.ExecContext(context.Background(), "DROP TABLE IF EXISTS "+conn.QuoteName(n))
			}
		}
		drop()
		t.Cleanup(drop)
		for i, n := range names {
			exec("CREATE TABLE " + conn.QuoteName(n) + " (" + conn.QuoteName("the id") + " INT NOT NULL, note VARCHAR(40))")
			exec(fmt.Sprintf("INSERT INTO %s VALUES (%d, 'it''s 😀')", conn.QuoteName(n), i))
		}
		blob := map[string]string{"postgres": "BYTEA", "mysql": "BLOB"}[e.name]
		exec("CREATE TABLE it_values (big BIGINT, price DECIMAL(20,4), data " + blob + ", at TIMESTAMP NULL, none INT, body TEXT)")
		if e.name == "postgres" {
			exec(`INSERT INTO it_values VALUES (9007199254740993, 12345678901234.5678, '\x00ff10', '2026-01-02 03:04:05', NULL, E'line\n</script>')`)
			exec(`INSERT INTO it_values VALUES (-1, 'NaN', NULL, 'infinity', NULL, '')`)
		} else {
			exec(`INSERT INTO it_values VALUES (9007199254740993, 12345678901234.5678, x'00ff10', '2026-01-02 03:04:05', NULL, 'line\n</script>')`)
		}
		exec("CREATE TABLE it_keys (shop INT NOT NULL, " + conn.QuoteName("the no") + " INT NOT NULL, code VARCHAR(20) NOT NULL UNIQUE, qty INT NOT NULL DEFAULT 5, note VARCHAR(20), PRIMARY KEY (shop, " + conn.QuoteName("the no") + "))")
		exec("CREATE TABLE it_empty (id INT)")
		exec("CREATE TABLE it_many (id INT)")
		var many []string
		for i := range 450 {
			many = append(many, fmt.Sprintf("(%d)", i))
		}
		exec("INSERT INTO it_many VALUES " + strings.Join(many, ","))

		call := studioOn(t, conn)
		code, m := call("db/tables", "")
		tables, _ := m["tables"].([]any)
		if code != 200 {
			t.Fatalf("db/tables: %d %v", code, m)
		}
		rowsOf := map[string]any{}
		columnsOf := map[string][]any{}
		for _, one := range tables {
			table := one.(map[string]any)
			rowsOf[table["name"].(string)] = table["rows"]
			columnsOf[table["name"].(string)], _ = table["columns"].([]any)
		}
		for i, n := range names {
			if cols := columnsOf[n]; rowsOf[n] != 1.0 || len(cols) != 2 || cols[0].(map[string]any)["name"] != "the id" {
				t.Errorf("%s in db/tables: %v rows, %v", n, rowsOf[n], cols)
			}
			code, m := call("db/rows?table="+url.QueryEscape(n), "")
			items, _ := m["items"].([]any)
			if code != 200 || m["total"] != 1.0 || len(items) != 1 {
				t.Errorf("rows of %s: %d %v", n, code, m)
			} else if row := items[0].(map[string]any); row["note"] != "it's 😀" || fmt.Sprint(row["the id"]) != fmt.Sprint(i) {
				t.Errorf("row of %s: %v", n, row)
			}
		}
		var keys []string
		for _, one := range columnsOf["it_keys"] {
			c := one.(map[string]any)
			keys = append(keys, fmt.Sprint(c["name"], " nullable=", c["nullable"], " default=", c["default"], " pk=", c["pk"]))
		}
		if got, want := strings.Join(keys, "; "), "shop nullable=false default=<nil> pk=true; the no nullable=false default=<nil> pk=true; "+
			"code nullable=false default=<nil> pk=false; qty nullable=false default=5 pk=false; note nullable=true default=<nil> pk=false"; got != want {
			t.Errorf("columns of it_keys:\n%s, want\n%s", got, want)
		}
		if rowsOf["it_empty"] != 0.0 || rowsOf["it_many"] != 450.0 {
			t.Errorf("counts: %v %v", rowsOf["it_empty"], rowsOf["it_many"])
		}
		if code, m := call("db/rows?table=it_empty", ""); code != 200 || m["total"] != 0.0 || m["items"] == nil || len(m["items"].([]any)) != 0 {
			t.Errorf("an empty table: %d %v", code, m)
		}

		// Values arrive whole: numbers past 2^53 and decimals as text, bytes named, times and NULL as they are
		code, m = call("db/rows?table=it_values", "")
		items, _ := m["items"].([]any)
		if code != 200 || len(items) == 0 {
			t.Fatalf("it_values: %d %v", code, m)
		}
		row := items[0].(map[string]any)
		if row["big"] != "9007199254740993" || !strings.HasPrefix(fmt.Sprint(row["price"]), "12345678901234.5678") || row["none"] != nil ||
			row["body"] != "line\n</script>" || !strings.HasPrefix(fmt.Sprint(row["at"]), "2026-01-02") || row["data"] != "binary, 3 bytes: 0x00ff10" {
			t.Errorf("values: %#v", row)
		}

		// Every row is on exactly one page
		seen := map[string]bool{}
		for page := 1; page <= 20; page++ {
			code, m := call(fmt.Sprintf("db/rows?table=it_many&page=%d&per_page=100", page), "")
			items, _ := m["items"].([]any)
			if code != 200 {
				t.Fatalf("page %d: %d %v", page, code, m)
			}
			if len(items) == 0 {
				break
			}
			for _, it := range items {
				seen[fmt.Sprint(it.(map[string]any)["id"])] = true
			}
		}
		if len(seen) != 450 {
			t.Errorf("%d of 450 rows seen on the pages", len(seen))
		}

		// The SQL Runner shows 200 of them and says there are more
		code, m = call("db/query", `{"sql":"SELECT id FROM it_many ORDER BY id"}`)
		if code != 200 || len(m["rows"].([]any)) != 200 {
			t.Errorf("SQL Runner: %d %d rows", code, len(m["rows"].([]any)))
		}
	})
}

// Two tabs (or two people) that press "Run migrations" at the same moment run each one once.
func TestStudioMigratesOnceOnARealDatabase(t *testing.T) {
	forEachEngine(t, func(t *testing.T, e engine) {
		conn := e.open(t)
		reset(t, conn, "it_studio_m")
		old := db.MigrationsDir
		t.Cleanup(func() { db.MigrationsDir = old })
		db.MigrationsDir = t.TempDir()
		// (a second run of the INSERT would leave two rows)
		if err := os.WriteFile(filepath.Join(db.MigrationsDir, "001_once.sql"), []byte("-- up\nCREATE TABLE it_studio_m (id INT);\nINSERT INTO it_studio_m VALUES (1);\n-- down\nDROP TABLE it_studio_m;\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		a, b := studioOn(t, conn), studioOn(t, e.open(t))
		var wg sync.WaitGroup
		for _, call := range []func(string, string) (int, map[string]any){a, b, a, b} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if code, m := call("migrations/run", "{}"); code != 200 {
					t.Errorf("run: %d %v", code, m)
				}
			}()
		}
		wg.Wait()
		if n := countRows(t, conn, "it_studio_m"); n != 1 {
			t.Errorf("the migration ran %d times", n)
		}
		code, m := a("migrations/rollback", "{}")
		if tables, err := conn.Tables(ctxT(t, time.Minute)); code != 200 || err != nil || slices.Contains(tables, "it_studio_m") {
			t.Errorf("rollback: %d %v, tables %v %v", code, m, tables, err)
		}
	})
}

// What Studio lists and deletes of the queue and the cache, on the servers' own SQL.
func TestStudioQueueAndCacheOnARealDatabase(t *testing.T) {
	forEachEngine(t, func(t *testing.T, e engine) {
		conn := e.open(t)
		reset(t, conn, "it_cache")
		ctx := ctxT(t, time.Minute)
		drv := queue.NewDatabaseDriver(conn)
		m := queue.NewManager(drv)
		for i := range 3 {
			env := queue.Envelope{ID: fmt.Sprintf("job-%d", i), Name: "it.job", Queue: "default", Payload: []byte(`{}`), MaxTries: 1, AvailableAt: time.Now().Add(-time.Second), CreatedAt: time.Now()}
			if err := drv.Push(ctx, env); err != nil {
				t.Fatal(err)
			}
			got, err := drv.Pop(ctx, "default")
			if err != nil || got == nil {
				t.Fatalf("pop: %v %v", got, err)
			}
			// (what a handler couldn't read may be in the text of its error)
			if err := drv.Fail(ctx, *got, fmt.Errorf("can't read %s", "\x00\xff\xfe 😀")); err != nil {
				t.Fatalf("put away: %v", err)
			}
		}
		if failed, err := drv.Failed(ctx); err != nil || len(failed) != 3 || failed[0].Error != "can't read \uFFFD 😀" {
			t.Errorf("failed jobs: %+v %v", failed, err)
		}
		if gone, err := m.ForgetFailed(ctx, "job-1"); err != nil || !gone {
			t.Errorf("forget: %v %v", gone, err)
		}
		if gone, err := m.ForgetFailed(ctx, "job-1"); err != nil || gone {
			t.Errorf("forget twice: %v %v", gone, err)
		}
		if n, err := m.FlushFailed(ctx); err != nil || n != 2 {
			t.Errorf("flush: %d %v", n, err)
		}

		store := cache.NewDatabaseStore(conn, "it_cache")
		if got, err := store.Entries(ctx, 5); err != nil || len(got) != 0 {
			t.Fatalf("an empty cache: %v %v", got, err)
		}
		for i := range 6 {
			if err := store.Put(ctx, fmt.Sprintf("a-expired-%d", i), []byte("x"), time.Second); err != nil {
				t.Fatal(err)
			}
		}
		for _, k := range []string{"z it's \"mine\" 😀", "z2", "z3"} {
			if err := store.Put(ctx, k, []byte("12345"), 0); err != nil {
				t.Fatal(err)
			}
		}
		// The six that expired sort first; they must not use up the limit
		var got []cache.Entry
		live := func(e cache.Entry) bool { return strings.HasPrefix(e.Key, "z") && e.Bytes == 5 && e.ExpiresAt == nil }
		for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
			var err error
			if got, err = store.Entries(ctx, 2); err != nil {
				t.Fatal(err)
			}
			if len(got) == 2 && live(got[0]) && live(got[1]) {
				break
			}
		}
		if len(got) != 2 || !live(got[0]) || !live(got[1]) {
			t.Errorf("two entries, after some expired: %+v", got)
		}
		// (whether a space comes before a digit is the database's own order)
		if got, err := store.Entries(ctx, 5); err != nil || len(got) != 3 || !slices.ContainsFunc(got, func(e cache.Entry) bool { return e.Key == "z it's \"mine\" 😀" && live(e) }) {
			t.Errorf("all that are left: %+v %v", got, err)
		}
	})
}

// Looking at a database that has none of the framework's tables shows nothing and makes none.
func TestLookingMakesNoTables(t *testing.T) {
	forEachEngine(t, func(t *testing.T, e engine) {
		conn := e.open(t)
		rbac := []string{auth.TablePermissionObjects, auth.TableRoles, auth.TableRolePermissions, auth.TableUserGroups, auth.TableGroupRoles, auth.TableUserGroupMembers, auth.TableUserRoles}
		reset(t, conn, append(rbac, "it_cache")...)
		ctx := ctxT(t, time.Minute)
		before, err := conn.Tables(ctx)
		if err != nil {
			t.Fatal(err)
		}
		drv := queue.NewDatabaseDriver(conn)
		if jobs, err := drv.Pending(ctx); err != nil || len(jobs) != 0 {
			t.Errorf("waiting jobs: %v %v", jobs, err)
		}
		if jobs, err := drv.Failed(ctx); err != nil || len(jobs) != 0 {
			t.Errorf("failed jobs: %v %v", jobs, err)
		}
		if entries, err := cache.NewDatabaseStore(conn, "it_cache").Entries(ctx, 5); err != nil || len(entries) != 0 {
			t.Errorf("cache: %v %v", entries, err)
		}
		pm := auth.NewPermissionManager(nil)
		pm.SetDB(conn)
		if roles, err := pm.ListRoles(ctx); err != nil || len(roles) != 0 {
			t.Errorf("roles: %v %v", roles, err)
		}
		if groups, err := pm.ListUserGroups(ctx); err != nil || len(groups) != 0 {
			t.Errorf("groups: %v %v", groups, err)
		}
		if after, err := conn.Tables(ctx); err != nil || !slices.Equal(before, after) {
			t.Errorf("tables before %v, after %v %v", before, after, err)
		}
	})
}

// A []byte field keeps its bytes through Save and the next read, whatever they are.
func TestRepoKeepsBytes(t *testing.T) {
	type file struct {
		ID   int64  `json:"id"`
		Data []byte `json:"data"`
	}
	forEachEngine(t, func(t *testing.T, e engine) {
		conn := e.open(t)
		reset(t, conn, "it_files")
		ctx := ctxT(t, time.Minute)
		if _, err := conn.DB.ExecContext(ctx, "CREATE TABLE it_files (id INT PRIMARY KEY, data "+map[string]string{"postgres": "BYTEA", "mysql": "BLOB"}[e.name]+")"); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.DB.ExecContext(ctx, "INSERT INTO it_files (id) VALUES (1)"); err != nil {
			t.Fatal(err)
		}
		repo := db.NewRepo[file](conn, "it_files")
		repo.Fillable, repo.Timestamps = []string{"data"}, false
		for _, want := range [][]byte{{0, 255, 16, 39, 92}, []byte("abcd"), []byte("it's text"), {}} {
			f, err := repo.Edit(ctx, 1)
			if err != nil {
				t.Fatalf("read before %q: %v", want, err)
			}
			f.Value.Data = want
			if err := f.Save(ctx); err != nil {
				t.Fatalf("save %q: %v", want, err)
			}
			got, ok, err := repo.Find(ctx, 1)
			if err != nil || !ok || string(got.Data) != string(want) {
				t.Errorf("saved %q, read %q %v", want, got.Data, err)
			}
		}
	})
}
