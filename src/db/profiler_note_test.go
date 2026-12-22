package db_test

import (
	"context"
	"database/sql/driver"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/lyn"
)

// What a request asks the database is in its profile: the statement, how many rows, the error, and the bound values
// only when the connection logs them.
func TestQueriesOfAProfiledRequest(t *testing.T) {
	conn, inst := newMockConn(t, "lynmock_sqlite", "profiled")
	inst.onExec = func(q string, _ []any) (driver.Result, error) {
		if strings.Contains(q, "locked") {
			return nil, errors.New("database is locked")
		}
		return driver.RowsAffected(3), nil
	}
	inst.onQuery = func(q string, _ []any) (driver.Rows, error) {
		if strings.Contains(q, "nope") {
			return nil, errors.New("no such table: nope")
		}
		return newMockRows([]string{"id"}, [][]driver.Value{{int64(1)}, {int64(2)}}, nil), nil
	}
	run := func(ctx context.Context) {
		_, _ = conn.QueryRows(ctx, "SELECT id FROM t WHERE email = ?", "ada@example.com")
		_, _ = conn.QueryRows(ctx, "SELECT * FROM nope")
		_, _ = conn.Exec(ctx, "UPDATE t SET password = ?", "hunter2")
		_, _ = conn.Exec(ctx, "UPDATE locked SET a = 1")
	}
	app := lyn.NewApp()
	app.Routes = lyn.NewRouteTable()
	app.Routes.RegisterEndpoint(lyn.EndpointRoute{Method: http.MethodGet, Pattern: "/x", Name: "x",
		Handle: func(ctx context.Context, _ map[string]string, _ url.Values, _ []byte) (any, error) {
			run(ctx)
			return "ok", nil
		}})
	var rec lyn.RequestRecord
	app.OnRequest = func(r lyn.RequestRecord) { rec = r }
	get := func() []lyn.QueryNote {
		t.Helper()
		app.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/x", nil))
		if len(rec.Queries) != 4 || rec.QueryCount != 4 || rec.TotalSQLMs < 0 {
			t.Fatalf("%d queries noted, %d counted", len(rec.Queries), rec.QueryCount)
		}
		return rec.Queries
	}
	q := get()
	if q[0].SQL != "SELECT id FROM t WHERE email = ?" || q[0].Rows != 2 || len(q[0].Bindings) != 1 || q[0].Bindings[0] != "<string>" || q[0].Error != "" {
		t.Errorf("a select: %+v", q[0])
	}
	if q[1].Rows != -1 || q[1].Error != "no such table: nope" || q[1].Bindings == nil || len(q[1].Bindings) != 0 {
		t.Errorf("a select that fails: %+v", q[1])
	}
	if q[2].Rows != 3 || q[2].Bindings[0] != "<string>" {
		t.Errorf("an update: %+v", q[2])
	}
	if q[3].Rows != -1 || q[3].Error != "database is locked" {
		t.Errorf("an update that fails: %+v", q[3])
	}
	conn.LogBindings = true
	if q := get(); q[0].Bindings[0] != "ada@example.com" {
		t.Errorf("with LogBindings: %+v", q[0])
	}
	// Outside a profiled request nothing is kept
	rec = lyn.RequestRecord{}
	run(context.Background())
	if len(rec.Queries) != 0 {
		t.Errorf("noted %v", rec.Queries)
	}
}

// A name the database itself gave is quoted whatever it is; QuoteIdent, for names from code and requests, stays strict.
func TestQuoteName(t *testing.T) {
	const name = "a\"b`c]d [e] '😀'; --"
	for driverName, want := range map[string]string{
		"lynmock_sqlite":   "\"a\"\"b`c]d [e] '😀'; --\"",
		"lynmock_postgres": "\"a\"\"b`c]d [e] '😀'; --\"",
		"lynmock_mysql":    "`a\"b``c]d [e] '😀'; --`",
		"lynmock_sqlsrv":   "[a\"b`c]]d [e]] '😀'; --]",
	} {
		conn, inst := newMockConn(t, driverName, "quote_"+driverName)
		if got := conn.QuoteName(name); got != want {
			t.Errorf("%s: %s, want %s", driverName, got, want)
		}
		if _, err := conn.QuoteIdent(name); err == nil {
			t.Errorf("%s: QuoteIdent takes %s", driverName, name)
		}
		inst.reset()
		for _, bad := range []string{"", "a\x00b"} {
			if cols, err := conn.Columns(context.Background(), bad); err == nil {
				t.Errorf("%s: columns of %q = %v", driverName, bad, cols)
			}
		}
		if len(inst.recorded()) != 0 {
			t.Errorf("%s: asked %v", driverName, inst.recorded())
		}
	}
}
