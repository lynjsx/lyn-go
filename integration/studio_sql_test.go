package integration

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/db"
	"github.com/lynjsx/lyn-go/src/dev"
)

// TestStudioSQLCannotWrite sends statements that hide a write from a lexer which disagrees with the
// server about comments and quotes. The connections accept several statements per query, as lib/pq and
// multiStatements=true do, so the read-only transaction alone does not stop them.
func TestStudioSQLCannotWrite(t *testing.T) {
	out := filepath.Join(os.TempDir(), "lyn_studio_"+time.Now().Format("150405.000000"))
	hide := map[string][]string{
		"postgres": {
			"SELECT 1 --\r; COMMIT; DROP TABLE it_studio",
			"SELECT 1 /* /* */ ' */ ; COMMIT; DROP TABLE it_studio; --'",
			"SELECT $$ ' $$ ; COMMIT; DROP TABLE it_studio; --'",
			"SELECT $a$ ' $a$ ; COMMIT; DROP TABLE it_studio; --'",
			"SELECT ARRAY['] '] ; COMMIT; DROP TABLE it_studio; --']",
			"SELECT (ARRAY[lo_create(424242)])[1]",
			`SELECT "setval"('it_studio_seq', 99)`,
			`SELECT U&"set!0076al" UESCAPE '!' ('it_studio_seq', 99)`,
			`SELECT "pg_read_file"('PG_VERSION')`,
			`SELECT U&"pg!005fread_file" UESCAPE '!' ('PG_VERSION')`,
			"SELECT (ARRAY[pg_read_file('PG_VERSION')])[1]",
			"SELECT pg_advisory_lock(7)",
		},
		"mysql": {
			"SELECT 1 --1 INTO OUTFILE '" + out + "a'",
			"SELECT 1.0INTO OUTFILE '" + out + "b'",
			"SELECT 1 # '\n INTO OUTFILE '" + out + "c' # '",
			`SELECT "a\" , " INTO OUTFILE '` + out + `d' -- "`,
			"SELECT 1 --\x01' \n, 2 INTO OUTFILE '" + out + "e' -- '",
			"SELECT 1 /*M! INTO OUTFILE '" + out + "f' */",
			"SELECT 1 --1 ; COMMIT; DROP TABLE it_studio",
			"SELECT GET_LOCK('x', 0)",
			"SELECT `load_file`('/etc/hosts')",
		},
	}
	forEachEngine(t, func(t *testing.T, e engine) {
		sep := "?"
		if strings.Contains(e.dsn, "?") {
			sep = "&"
		}
		e.dsn += sep + map[string]string{"postgres": "default_query_exec_mode=simple_protocol", "mysql": "multiStatements=true"}[e.name]
		conn := e.open(t)
		ctx := context.Background()
		for _, q := range hide[e.name] {
			reset := []string{"DROP TABLE IF EXISTS it_studio", "CREATE TABLE it_studio (id INT)"}
			if conn.Dialect == db.DialectPostgres {
				reset = append(reset, "DROP SEQUENCE IF EXISTS it_studio_seq", "CREATE SEQUENCE it_studio_seq")
			}
			for _, s := range reset {
				if _, err := conn.DB.ExecContext(ctx, s); err != nil {
					t.Fatal(err)
				}
			}
			app := lyn.NewApp()
			app.Hot = true
			st := dev.NewStudio(t.TempDir(), app)
			st.DB = conn
			payload, _ := json.Marshal(map[string]string{"sql": q})
			r := httptest.NewRequest("POST", "http://localhost/_lyn/studio/api/db/query", strings.NewReader(string(payload)))
			r.RemoteAddr = "127.0.0.1:1"
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("X-Lyn-Studio", "1")
			w := httptest.NewRecorder()
			st.ServeHTTP(w, r)
			if w.Code != 403 {
				t.Errorf("%q was sent to the server: %d", q, w.Code)
			}
			if _, err := conn.DB.ExecContext(ctx, "SELECT * FROM it_studio"); err != nil {
				t.Errorf("%q dropped the table: %v", q, err)
			}
		}
		files, _ := filepath.Glob(out + "*")
		for _, f := range files {
			t.Errorf("the server wrote %s", f)
			_ = os.Remove(f)
		}
	})
}

// An endless SELECT in the SQL Runner is stopped after ten seconds, and the app's connection works afterwards.
func TestStudioStopsAnEndlessSelect(t *testing.T) {
	t.Parallel()
	conn := openFile(t, filepath.Join(t.TempDir(), "app.sqlite"), "")
	app := lyn.NewApp()
	app.Hot = true
	st := dev.NewStudio(t.TempDir(), app)
	st.DB = conn
	r := httptest.NewRequest("POST", "http://localhost/_lyn/studio/api/db/query", strings.NewReader(`{"sql":"WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n) SELECT i FROM n"}`))
	r.RemoteAddr = "127.0.0.1:1"
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Lyn-Studio", "1")
	w := httptest.NewRecorder()
	start := time.Now()
	st.ServeHTTP(w, r)
	if took := time.Since(start); w.Code != 422 || !strings.Contains(w.Body.String(), "took longer than 10s") || took > 20*time.Second {
		t.Errorf("%d after %v: %s", w.Code, took, w.Body)
	}
	run(t, conn, "CREATE TABLE still_writable (id INT)")
}

// A write in the SQL Runner that begins a transaction and doesn't end it, or fails in one, leaves none open: the app's
// next writes would be part of it, and never be stored.
func TestStudioWriteLeavesNoTransactionOpen(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "app.sqlite")
	conn := openFile(t, path, "")
	run(t, conn, "CREATE TABLE notes (id INTEGER PRIMARY KEY)")
	other, err := sql.Open("sqlite", path) // as another process has it
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Close() }()
	app := lyn.NewApp()
	app.Hot = true
	st := dev.NewStudio(t.TempDir(), app)
	st.DB = conn
	for i, c := range []struct {
		sql, says string
		status    int
	}{
		{"BEGIN", "what it did since then was rolled back", 422},
		{"BEGIN IMMEDIATE; INSERT INTO notes VALUES (1)", "what it did since then was rolled back", 422},
		{"SAVEPOINT s; INSERT INTO notes VALUES (1)", "what it did since then was rolled back", 422},
		{"BEGIN; INSERT INTO notes VALUES (1); INSERT INTO notes VALUES (1)", "UNIQUE", 500},
		{"INSERT INTO notes VALUES (2)", `"affected":1`, 200},
		{"BEGIN; INSERT INTO notes VALUES (3); COMMIT", "statement", 200},
	} {
		payload, _ := json.Marshal(map[string]any{"sql": c.sql, "allowWrite": true})
		r := httptest.NewRequest("POST", "http://localhost/_lyn/studio/api/db/query", strings.NewReader(string(payload)))
		r.RemoteAddr = "127.0.0.1:1"
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Lyn-Studio", "1")
		w := httptest.NewRecorder()
		st.ServeHTTP(w, r)
		if w.Code != c.status || !strings.Contains(w.Body.String(), c.says) {
			t.Errorf("%s: %d %s", c.sql, w.Code, w.Body)
		}
		if _, err := conn.Exec(t.Context(), "INSERT INTO notes VALUES (?)", 100+i); err != nil {
			t.Errorf("%s: the app's next write: %v", c.sql, err)
		}
		var kept, lost int
		if err := other.QueryRow("SELECT COUNT(*) FILTER (WHERE id = ?), COUNT(*) FILTER (WHERE id = 1) FROM notes", 100+i).Scan(&kept, &lost); err != nil || kept != 1 || lost != 0 {
			t.Errorf("%s: another process sees %d of the app's row and %d of the typed one: %v", c.sql, kept, lost, err)
		}
	}
}
