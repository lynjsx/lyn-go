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
