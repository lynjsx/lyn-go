package db_test

import (
	"context"
	"database/sql/driver"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/src/db"
)

func TestConnections(t *testing.T) {
	newMockConn(t, "lynmock_postgres", "zz_reports")
	newMockConn(t, "lynmock_sqlite") // the default
	db.Register("mysql", "app:secret@tcp(db.internal)/shop", "aa_later")
	list := db.Connections()
	if list[0] != (db.ConnectionInfo{Name: "default", Driver: "sqlite"}) {
		t.Errorf("the first is %v", list[0])
	}
	if !slices.Contains(list, db.ConnectionInfo{Name: "zz_reports", Driver: "postgres"}) || !slices.Contains(list, db.ConnectionInfo{Name: "aa_later", Driver: "mysql"}) {
		t.Errorf("connections %v", list)
	}
	if !slices.IsSortedFunc(list[1:], func(a, b db.ConnectionInfo) int { return strings.Compare(a.Name, b.Name) }) {
		t.Errorf("not by name: %v", list)
	}
}

func TestReadTable(t *testing.T) {
	conn, mock := newMockConn(t, "lynmock_sqlite", "read_table")
	tables := []driver.Value{"there"}
	var listErr error
	mock.onQuery = func(string, []any) (driver.Rows, error) {
		if listErr != nil {
			return nil, listErr
		}
		return &mockRows{cols: []string{"name"}, data: [][]driver.Value{tables}}, nil
	}
	broken := errors.New("syntax error")
	for _, c := range []struct {
		table string
		read  error
		list  error
		ok    bool
		err   error
	}{{"there", nil, nil, true, nil}, {"there", broken, nil, false, broken}, {"gone", broken, nil, false, nil}, {"gone", broken, errors.New("down"), false, broken}} {
		listErr = c.list
		if ok, err := conn.ReadTable(context.Background(), c.table, func() error { return c.read }); ok != c.ok || err != c.err {
			t.Errorf("%s with %v: %v %v", c.table, c.read, ok, err)
		}
	}
}

// The table is made by another process between a reading that fails and the look for it: the reading runs again.
func TestReadTableBesideAnotherProcess(t *testing.T) {
	conn, mock := newMockConn(t, "lynmock_sqlite", "read_table_raced")
	mock.onQuery = func(string, []any) (driver.Rows, error) {
		return &mockRows{cols: []string{"name"}, data: [][]driver.Value{{"_own"}}}, nil
	}
	missing := errors.New("no such table: _own")
	for _, c := range []struct {
		second error
		ok     bool
	}{{nil, true}, {errors.New("down"), false}} {
		runs := 0
		ok, err := conn.ReadTable(context.Background(), "_own", func() error {
			if runs++; runs == 1 {
				return missing
			}
			return c.second
		})
		if ok != c.ok || err != c.second || runs != 2 {
			t.Errorf("then %v: %v %v after %d", c.second, ok, err, runs)
		}
	}
}

func TestIsMissingTable(t *testing.T) {
	for text, want := range map[string]bool{
		"SQL logic error: no such table: _own (1)":                             true,
		`ERROR: relation "_own" does not exist (SQLSTATE 42P01)`:               true,
		`pq: relation "_own" does not exist`:                                   true,
		"FEHLER: Relation »_own« existiert nicht (SQLSTATE 42P01)":             true,
		"Error 1146 (42S02): Table 'app._own' doesn't exist":                   true,
		"mssql: Invalid object name '_own'.":                                   true,
		"no such table: other":                                                 false,
		"UNIQUE constraint failed: _own.id":                                    false,
		`ERROR: column "x" of relation "_own" is unknown (SQLSTATE 42703)`:     false,
		`ERROR: column "x" of relation "_own" does not exist (SQLSTATE 42703)`: false,
		"disk full": false,
	} {
		if got := db.IsMissingTable(errors.New(text), "_own"); got != want {
			t.Errorf("%s: %v", text, got)
		}
	}
	if db.IsMissingTable(nil, "_own") {
		t.Error("no error")
	}
}

// Looking at the migrations of a new database makes nothing in it.
func TestStatusMakesNoTable(t *testing.T) {
	conn, mock := newMockConn(t, "lynmock_sqlite", "status_new")
	mock.onQuery = func(q string, _ []any) (driver.Rows, error) {
		if strings.Contains(q, "_lyn_migrations") {
			return nil, errors.New("no such table: _lyn_migrations")
		}
		return &mockRows{cols: []string{"name"}}, nil
	}
	mock.reset()
	list, err := db.NewMigrator(conn, "", db.Migration{Name: "001_a", UpSQL: "CREATE TABLE a (id INT)"}).Status(context.Background())
	if err != nil || len(list) != 1 || list[0].Applied || list[0].RanAt != "" {
		t.Errorf("%+v %v", list, err)
	}
	for _, q := range mock.recorded() {
		if !strings.HasPrefix(strings.TrimSpace(q.Query), "SELECT") {
			t.Errorf("it wrote: %s", q.Query)
		}
	}
}

func TestQueryHooksGetTheContext(t *testing.T) {
	conn, _ := newMockConn(t, "lynmock_sqlite", "hook_ctx")
	type key struct{}
	var got []any
	remove := conn.AddQueryHook(func(e db.QueryLogEntry) { got = append(got, e.Ctx.Value(key{})) })
	defer remove()
	ctx := context.WithValue(context.Background(), key{}, "request")
	_, _ = conn.Exec(ctx, "UPDATE a SET b = 1")
	_, _ = conn.QueryRows(ctx, "SELECT 1")
	if len(got) != 2 || got[0] != "request" || got[1] != "request" {
		t.Errorf("%v", got)
	}
	for _, e := range conn.QueryLog() {
		if e.Ctx != nil {
			t.Error("the log holds on to contexts")
		}
	}
}
