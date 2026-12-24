package db_test

import (
	"bytes"
	"context"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/db"
)

// rememberMigrations makes mock keep the _lyn_migrations table; fail answers any other statement that has it.
func rememberMigrations(mock *mockInstance, fail string) {
	type ran struct {
		name  string
		batch int64
	}
	var table []ran
	mock.onExec = func(q string, args []any) (driver.Result, error) {
		switch {
		case fail != "" && strings.Contains(q, fail):
			return nil, errors.New("the database said no")
		case !strings.Contains(q, "_lyn_migrations"):
		case strings.HasPrefix(q, "INSERT"):
			r := ran{}
			for _, a := range args {
				switch v := a.(type) {
				case string:
					if strings.HasPrefix(v, "00") {
						r.name = v
					}
				case int64:
					r.batch = v
				}
			}
			table = append(table, r)
		case strings.HasPrefix(q, "DELETE"):
			table = slices.DeleteFunc(table, func(r ran) bool { return r.name == args[0] })
		}
		return mockResult{rowsAffected: 1}, nil
	}
	mock.onQuery = func(q string, _ []any) (driver.Rows, error) {
		var rows [][]driver.Value
		if strings.Contains(q, "_lyn_migrations") {
			for _, r := range slices.Backward(table) { // (the newest first, as the rollback asks)
				rows = append(rows, []driver.Value{r.name, r.batch, "2026-01-02T03:04:05Z"})
			}
		}
		return newMockRows([]string{"name", "batch", "ran_at"}, rows, nil), nil
	}
}

func console(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code, ok := lyn.RunConsoleCommand(context.Background(), args[0], args[1:], &out, &errOut)
	if !ok {
		t.Fatalf("%s is not registered", args[0])
	}
	return code, out.String(), errOut.String()
}

// `lyn migrate`, `migrate:rollback` and `migrate:status`, as the app runs them.
func TestMigrateCommandsRunTheProjectsMigrations(t *testing.T) {
	old := db.MigrationsDir
	t.Cleanup(func() { db.MigrationsDir = old })
	db.MigrationsDir = filepath.Join(t.TempDir(), "my migrations")
	_, mock := newMockConn(t, "lynmock_sqlite", "console_run")
	rememberMigrations(mock, "BROKEN")
	const on = "--database=console_run"

	// Nothing there yet
	for cmd, want := range map[string]string{"migrate": "Nothing to migrate.\n", "migrate:rollback": "Nothing to roll back.\n", "migrate:status": "No migrations in " + db.MigrationsDir + ".\n"} {
		if code, out, errs := console(t, cmd, on); code != 0 || out != want || errs != "" {
			t.Errorf("%s: %d %q %q", cmd, code, out, errs)
		}
	}

	write := func(name, up string) {
		t.Helper()
		if err := os.MkdirAll(db.MigrationsDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(db.MigrationsDir, name), []byte("-- up\r\n"+up+";\r\n-- down\r\nDROP TABLE x;\r\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("001_posts.sql", "CREATE TABLE posts (id INTEGER)")
	write("002_tags.sql", "CREATE TABLE tags (id INTEGER)")
	if code, out, errs := console(t, "migrate", on); code != 0 || out != "Migrated:    001_posts\nMigrated:    002_tags\n" || errs != "" {
		t.Errorf("migrate: %d %q %q", code, out, errs)
	}
	write("003_late.sql", "CREATE TABLE late (id INTEGER)")
	if code, out, _ := console(t, "migrate:status", on); code != 0 || out != "  ran (1)    001_posts\n  ran (1)    002_tags\n  pending    003_late\n" {
		t.Errorf("status: %d %q", code, out)
	}
	code, out, _ := console(t, "migrate:status", on, "--json")
	var list []struct {
		Name    string `json:"name"`
		Applied bool   `json:"applied"`
		Batch   int    `json:"batch"`
	}
	if err := json.Unmarshal([]byte(out), &list); err != nil || code != 0 || len(list) != 3 || !list[0].Applied || list[0].Batch != 1 || list[2].Applied {
		t.Errorf("status --json: %d %v %s", code, err, out)
	}

	// Undo the last batch only, or as many as --step says
	if code, out, _ := console(t, "migrate", on); code != 0 || out != "Migrated:    003_late\n" {
		t.Errorf("migrate again: %d %q", code, out)
	}
	if code, out, _ := console(t, "migrate:rollback", on); code != 0 || out != "Rolled back: 003_late\n" {
		t.Errorf("rollback: %d %q", code, out)
	}
	if code, out, _ := console(t, "migrate:rollback", on, "--step=5"); code != 0 || out != "Rolled back: 002_tags\nRolled back: 001_posts\n" {
		t.Errorf("rollback of more than there is: %d %q", code, out)
	}

	// One that fails says which did run, and exits with 1
	write("002_tags.sql", "CREATE BROKEN")
	if code, out, errs := console(t, "migrate", on); code != 1 || out != "Migrated:    001_posts\n" || !strings.Contains(errs, "002_tags") || !strings.Contains(errs, "the database said no") {
		t.Errorf("a broken one: %d %q %q", code, out, errs)
	}

	// A database that is gone
	mock.onExec = func(string, []any) (driver.Result, error) { return nil, errors.New("connection refused") }
	mock.onQuery = func(string, []any) (driver.Rows, error) { return nil, errors.New("connection refused") }
	for _, cmd := range []string{"migrate", "migrate:rollback", "migrate:status"} {
		if code, out, errs := console(t, cmd, on); code != 1 || out != "" || !strings.Contains(errs, "connection refused") {
			t.Errorf("%s without its database: %d %q %q", cmd, code, out, errs)
		}
	}
}

// `db:columns`, which `lyn make:crud` reads an existing table with.
func TestColumnsCommand(t *testing.T) {
	_, mock := newMockConn(t, "lynmock_mysql", "console_columns")
	var asked []any
	mock.onQuery = func(q string, args []any) (driver.Rows, error) {
		asked = args
		if fmt.Sprint(args) == "[locked]" {
			return nil, errors.New("access denied")
		}
		if fmt.Sprint(args) == "[missing]" {
			return newMockRows([]string{"name", "kind", "nullable", "def"}, nil, nil), nil
		}
		return newMockRows([]string{"name", "kind", "nullable", "def"}, [][]driver.Value{
			{[]byte("id"), []byte("bigint"), []byte("NO"), nil}, {[]byte("naïve \"name\""), []byte("varchar(80)"), []byte("YES"), nil},
		}, nil), nil
	}
	const on = "--database=console_columns"
	code, out, errs := console(t, "db:columns", on, "o'brien’s table")
	var cols []db.ColumnInfo
	if err := json.Unmarshal([]byte(out), &cols); err != nil || code != 0 || errs != "" || len(cols) != 2 || !cols[0].Required || cols[1].Name != "naïve \"name\"" || cols[1].Required {
		t.Errorf("%d %q %q", code, out, errs)
	}
	if fmt.Sprint(asked) != "[o'brien’s table]" {
		t.Errorf("the name isn't an argument: %v", asked)
	}

	file := filepath.Join(t.TempDir(), "columns.json")
	if code, out, _ := console(t, "db:columns", on, "--out="+file, "posts"); code != 0 || out != "" {
		t.Errorf("--out: %d %q", code, out)
	}
	if b, err := os.ReadFile(file); err != nil || !strings.HasPrefix(string(b), `[{"`) {
		t.Errorf("%s %v", b, err)
	}

	for want, args := range map[string][]string{
		`has no table "missing": name the columns to make one, --fields=`: {on, "missing"},
		"Usage: db:columns":                 {on},
		"no database connection \"nobody\"": {"--database=nobody", "posts"},
		"access denied":                     {on, "locked"},
		"invalid SQL identifier":            {on, "a\x00b"},
		"dir.json":                          {on, "--out=" + filepath.Join(t.TempDir(), "no", "dir.json"), "posts"},
		"flag provided but not defined":     {on, "--what", "posts"},
	} {
		if code, out, errs := console(t, append([]string{"db:columns"}, args...)...); code != 1 || out != "" || !strings.Contains(errs, want) {
			t.Errorf("%v: %d %q %q", args, code, out, errs)
		}
	}
}
