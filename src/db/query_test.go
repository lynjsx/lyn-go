package db_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/src/db"
)

func TestConnectionRegistryDialectsAndQueryLogging(t *testing.T) {
	// Unknown driver returns error from Connect
	if _, err := db.Connect("no_such_sql_driver_xyz", "dsn"); err == nil {
		t.Fatal("expected error for unknown driver")
	}

	// Default connection registration & lookup
	defConn, defMock := newMockConn(t, "lynmock_sqlite")
	if db.Default() != defConn {
		t.Fatalf("expected Default() to return registered default connection")
	}
	if db.Get("nonexistent_conn_name") != nil {
		t.Fatalf("expected nil for unregistered connection name")
	}
	if defConn.Dialect != db.DialectSQLite {
		t.Fatalf("expected sqlite dialect, got %s", defConn.Dialect)
	}

	// Package-level Table() uses Default()
	sqlStr, _, err := db.Table("items").ToSelectSQL()
	if err != nil || sqlStr != `SELECT * FROM "items"` {
		t.Fatalf("unexpected default Table SQL: %q err=%v", sqlStr, err)
	}

	// Dialect detection for pgx, postgres, mysql
	pgxConn := db.RegisterDB("pgx", &sql.DB{}, "pgx_named")
	if pgxConn.Dialect != db.DialectPostgres || db.Get("pgx_named") != pgxConn {
		t.Fatalf("expected pgx -> postgres dialect")
	}
	myConn, _ := newMockConn(t, "lynmock_mysql", "mysql_named")
	if myConn.Dialect != db.DialectMySQL || db.Get("mysql_named") != myConn {
		t.Fatalf("expected mysql dialect")
	}

	// OnQuery listener, QueryLog copy, ClearQueryLog, error logging, and 200-entry ring cap
	var hookCount int
	var lastErr string
	defConn.OnQuery(func(e db.QueryLogEntry) {
		hookCount++
		if e.Error != "" {
			lastErr = e.Error
		}
	})
	defConn.ClearQueryLog()
	if len(defConn.QueryLog()) != 0 {
		t.Fatal("expected empty query log after ClearQueryLog")
	}

	ctx := context.Background()
	defMock.onExec = func(q string, _ []any) (driver.Result, error) {
		if strings.Contains(q, "FAIL") {
			return nil, errors.New("boom exec")
		}
		return mockResult{lastID: 1, rowsAffected: 1}, nil
	}

	if _, err := defConn.Exec(ctx, "INSERT FAIL"); err == nil {
		t.Fatal("expected Exec error")
	}
	if lastErr != "boom exec" {
		t.Fatalf("expected hook to record error, got %q", lastErr)
	}

	// Exceed maxLog (200) to exercise log truncation
	for i := 0; i < 205; i++ {
		if _, err := defConn.Exec(ctx, "SELECT 1", i); err != nil {
			t.Fatalf("unexpected exec err: %v", err)
		}
	}
	entries := defConn.QueryLog()
	if len(entries) != 200 {
		t.Fatalf("expected query log capped at 200, got %d", len(entries))
	}
	if hookCount < 205 {
		t.Fatalf("expected hook invoked for all queries, got %d", hookCount)
	}
}

func TestConnectionTransactionsAndQueryRows(t *testing.T) {
	conn, mock := newMockConn(t, "lynmock_sqlite", "tx_test")
	ctx := context.Background()

	// BeginTx failure
	mock.onBegin = func() error { return errors.New("begin failed") }
	if err := conn.Transaction(ctx, func(context.Context) error { return nil }); err == nil {
		t.Fatal("expected begin error")
	}
	mock.onBegin = nil

	// Top-level rollback when fn returns error
	rolledBack := false
	mock.onRollback = func() error { rolledBack = true; return nil }
	err := conn.Transaction(ctx, func(txCtx context.Context) error {
		_, _ = conn.Exec(txCtx, "INSERT INTO t VALUES (1)")
		return errors.New("abort outer")
	})
	if err == nil || !rolledBack {
		t.Fatalf("expected rollback on outer error: err=%v rolledBack=%v", err, rolledBack)
	}
	mock.onRollback = nil

	// Nested savepoint commit (RELEASE SAVEPOINT) and double nesting
	mock.reset()
	err = conn.Transaction(ctx, func(txCtx context.Context) error {
		return conn.Transaction(txCtx, func(sp1 context.Context) error {
			if _, err := conn.Exec(sp1, "UPDATE t SET a = 1"); err != nil {
				return err
			}
			// Nested inside nested: rollback sp2, then release sp1
			_ = conn.Transaction(sp1, func(sp2 context.Context) error {
				return errors.New("sp2 fail")
			})
			return nil
		})
	})
	if err != nil {
		t.Fatalf("expected nested tx success, got %v", err)
	}
	var sqls []string
	for _, r := range mock.recorded() {
		sqls = append(sqls, r.Query)
	}
	joined := strings.Join(sqls, "\n")
	for _, want := range []string{
		"SAVEPOINT lyn_sp_1",
		"SAVEPOINT lyn_sp_2",
		"ROLLBACK TO SAVEPOINT lyn_sp_2",
		"RELEASE SAVEPOINT lyn_sp_1",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected %q in executed SQL:\n%s", want, joined)
		}
	}

	// Nested SAVEPOINT exec error
	mock.onExec = func(q string, _ []any) (driver.Result, error) {
		if strings.HasPrefix(q, "SAVEPOINT ") {
			return nil, errors.New("savepoint unsupported")
		}
		return mockResult{}, nil
	}
	err = conn.Transaction(ctx, func(txCtx context.Context) error {
		return conn.Transaction(txCtx, func(context.Context) error { return nil })
	})
	if err == nil || !strings.Contains(err.Error(), "savepoint unsupported") {
		t.Fatalf("expected savepoint error, got %v", err)
	}
	mock.onExec = nil

	// QueryRows: bytes -> string conversion, plain values, query error, rows.Err() error
	mock.onQuery = func(string, []any) (driver.Rows, error) {
		return newMockRows(
			[]string{"id", "raw_name", "flag", "empty"},
			[][]driver.Value{
				{int64(7), []byte("alice"), true, nil},
			},
			nil,
		), nil
	}
	rows, err := conn.QueryRows(ctx, "SELECT * FROM users")
	if err != nil || len(rows) != 1 {
		t.Fatalf("unexpected QueryRows result: %+v err=%v", rows, err)
	}
	if rows[0]["raw_name"] != "alice" || rows[0]["id"] != int64(7) || rows[0]["flag"] != true || rows[0]["empty"] != nil {
		t.Fatalf("unexpected decoded row: %+v", rows[0])
	}

	// QueryRows query error
	mock.onQuery = func(string, []any) (driver.Rows, error) {
		return nil, errors.New("query boom")
	}
	if _, err := conn.QueryRows(ctx, "SELECT bad"); err == nil {
		t.Fatal("expected QueryRows query error")
	}

	// QueryRows rows.Err() error
	mock.onQuery = func(string, []any) (driver.Rows, error) {
		return newMockRows([]string{"id"}, nil, errors.New("stream broken")), nil
	}
	if _, err := conn.QueryRows(ctx, "SELECT stream"); err == nil || !strings.Contains(err.Error(), "stream broken") {
		t.Fatalf("expected rows.Err error, got %v", err)
	}
}

func TestQuoteIdentValidation(t *testing.T) {
	pg, _ := newMockConn(t, "lynmock_postgres", "qi_pg")
	my, _ := newMockConn(t, "lynmock_mysql", "qi_my")

	validCases := []struct {
		conn *db.Connection
		in   string
		want string
	}{
		{pg, "*", "*"},
		{pg, "users.*", `"users".*`},
		{pg, "users.user_id_1", `"users"."user_id_1"`},
		{pg, "_lyn_migrations", `"_lyn_migrations"`},
		{my, "posts.*", "`posts`.*"},
		{my, "posts.title", "`posts`.`title`"},
	}
	for _, tc := range validCases {
		got, err := tc.conn.QuoteIdent(tc.in)
		if err != nil || got != tc.want {
			t.Errorf("QuoteIdent(%q) = %q, %v; want %q", tc.in, got, err, tc.want)
		}
	}

	invalidCases := []string{
		"",
		"a.b.c",
		"1starts_with_digit",
		"users.1bad",
		"bad-hyphen",
		"users; DROP TABLE users",
		"*.col",
		"users.",
	}
	for _, bad := range invalidCases {
		if _, err := pg.QuoteIdent(bad); err == nil {
			t.Errorf("expected QuoteIdent(%q) to fail", bad)
		}
	}
}

func TestQueryBuilderCompleteAndErrorPaths(t *testing.T) {
	pg, pgMock := newMockConn(t, "lynmock_postgres", "qb_pg")
	ctx := context.Background()

	// Immutability check + Join, OrWhere, WhereIn (empty & non-empty), WhereNull, WhereNotNull, OrderBy (default ASC + DESC)
	base := pg.Table("users")
	q1 := base.Select("users.*", "orders.total").
		Join("orders", "orders.user_id", "users.id").
		LeftJoin("profiles", "profiles.user_id", "users.id").
		WhereEq("users.active", true).
		OrWhere("users.role", "=", "owner").
		WhereIn("users.tag", nil).
		WhereNotNull("users.verified_at").
		WhereNull("users.deleted_at").
		OrderBy("users.name", "").
		OrderBy("users.id", "DESC").
		Limit(10).
		Offset(5)

	sql1, args1, err := q1.ToSelectSQL()
	if err != nil {
		t.Fatalf("ToSelectSQL failed: %v", err)
	}
	want1 := `SELECT "users".*, "orders"."total" FROM "users" INNER JOIN "orders" ON "orders"."user_id" = "users"."id" LEFT JOIN "profiles" ON "profiles"."user_id" = "users"."id" WHERE "users"."active" = $1 OR "users"."role" = $2 AND 1 = 0 AND "users"."verified_at" IS NOT NULL AND "users"."deleted_at" IS NULL ORDER BY "users"."name" ASC, "users"."id" DESC LIMIT 10 OFFSET 5`
	if sql1 != want1 || len(args1) != 2 {
		t.Fatalf("unexpected SQL:\n got: %s\nwant: %s\nargs: %v", sql1, want1, args1)
	}

	// Base query must remain unmodified
	baseSQL, baseArgs, err := base.ToSelectSQL()
	if err != nil || baseSQL != `SELECT * FROM "users"` || len(baseArgs) != 0 {
		t.Fatalf("base query was mutated: %s %v %v", baseSQL, baseArgs, err)
	}

	// ToSelectSQL error paths
	var nilQuery db.Query
	if _, _, err := nilQuery.ToSelectSQL(); err == nil {
		t.Fatal("expected nil conn error")
	}
	if _, _, err := pg.Table("bad table").ToSelectSQL(); err == nil {
		t.Fatal("expected bad table error")
	}
	if _, _, err := pg.Table("users").Select("bad col").ToSelectSQL(); err == nil {
		t.Fatal("expected bad select col error")
	}
	if _, _, err := pg.Table("users").Join("bad tbl", "a.b", "c.d").ToSelectSQL(); err == nil {
		t.Fatal("expected bad join table error")
	}
	if _, _, err := pg.Table("users").Join("orders", "bad left", "c.d").ToSelectSQL(); err == nil {
		t.Fatal("expected bad join left error")
	}
	if _, _, err := pg.Table("users").Join("orders", "orders.uid", "bad right").ToSelectSQL(); err == nil {
		t.Fatal("expected bad join right error")
	}
	if _, _, err := pg.Table("users").Where("bad col", "=", 1).ToSelectSQL(); err == nil {
		t.Fatal("expected bad where col error")
	}
	if _, _, err := pg.Table("users").Where("id", "DROP", 1).ToSelectSQL(); err == nil {
		t.Fatal("expected disallowed op error")
	}
	if _, _, err := pg.Table("users").OrderBy("bad col", "ASC").ToSelectSQL(); err == nil {
		t.Fatal("expected bad order col error")
	}

	// Get & First error propagation and success
	if _, err := pg.Table("bad tbl").Get(ctx); err == nil {
		t.Fatal("expected Get error on invalid table")
	}
	if _, err := pg.Table("bad tbl").First(ctx); err == nil {
		t.Fatal("expected First error on invalid table")
	}

	pgMock.onQuery = func(string, []any) (driver.Rows, error) {
		return newMockRows([]string{"id", "name"}, [][]driver.Value{{int64(1), "Ada"}}, nil), nil
	}
	row, err := pg.Table("users").WhereEq("id", 1).First(ctx)
	if err != nil || row["name"] != "Ada" {
		t.Fatalf("unexpected First row: %+v err=%v", row, err)
	}
	pgMock.onQuery = func(string, []any) (driver.Rows, error) {
		return newMockRows([]string{"id"}, nil, nil), nil
	}
	emptyRow, err := pg.Table("users").First(ctx)
	if err != nil || emptyRow != nil {
		t.Fatalf("expected nil row for empty First, got %+v err=%v", emptyRow, err)
	}

	// Count: error paths + 0 rows + int64 + non-numeric fallback + with WHERE
	if _, err := nilQuery.Count(ctx); err == nil {
		t.Fatal("expected Count nil conn error")
	}
	if _, err := pg.Table("bad tbl").Count(ctx); err == nil {
		t.Fatal("expected Count bad table error")
	}
	if _, err := pg.Table("users").Where("bad col", "=", 1).Count(ctx); err == nil {
		t.Fatal("expected Count bad where error")
	}
	pgMock.onQuery = func(string, []any) (driver.Rows, error) {
		return nil, errors.New("count query err")
	}
	if _, err := pg.Table("users").Count(ctx); err == nil {
		t.Fatal("expected Count QueryRows error")
	}
	pgMock.onQuery = func(string, []any) (driver.Rows, error) {
		return newMockRows([]string{"cnt"}, nil, nil), nil
	}
	if n, err := pg.Table("users").Count(ctx); err != nil || n != 0 {
		t.Fatalf("expected 0 for empty count rows, got %d %v", n, err)
	}
	pgMock.onQuery = func(string, []any) (driver.Rows, error) {
		return newMockRows([]string{"cnt"}, [][]driver.Value{{int64(42)}}, nil), nil
	}
	if n, err := pg.Table("users").WhereEq("active", true).Count(ctx); err != nil || n != 42 {
		t.Fatalf("expected 42, got %d %v", n, err)
	}
	pgMock.onQuery = func(string, []any) (driver.Rows, error) {
		return newMockRows([]string{"cnt"}, [][]driver.Value{{"unexpected"}}, nil), nil
	}
	if n, err := pg.Table("users").Count(ctx); err != nil || n != 0 {
		t.Fatalf("expected 0 for non-int cnt, got %d %v", n, err)
	}

	// Insert: error paths + valid postgres insert
	if _, err := nilQuery.Insert(ctx, map[string]any{"a": 1}); err == nil {
		t.Fatal("expected Insert nil conn error")
	}
	if _, err := pg.Table("users").Insert(ctx, nil); err == nil {
		t.Fatal("expected Insert empty map error")
	}
	if _, err := pg.Table("bad tbl").Insert(ctx, map[string]any{"a": 1}); err == nil {
		t.Fatal("expected Insert bad table error")
	}
	if _, err := pg.Table("users").Insert(ctx, map[string]any{"bad col": 1}); err == nil {
		t.Fatal("expected Insert bad column error")
	}
	pgMock.reset()
	if _, err := pg.Table("users").Insert(ctx, map[string]any{"name": "Ada", "age": 30}); err != nil {
		t.Fatalf("Insert failed: %v", err)
	}
	rec := pgMock.recorded()
	if len(rec) != 1 || rec[0].Query != `INSERT INTO "users" ("age", "name") VALUES ($1, $2)` {
		t.Fatalf("unexpected insert SQL: %+v", rec)
	}

	// Update: error paths + valid postgres update with and without WHERE
	if _, err := nilQuery.Update(ctx, map[string]any{"a": 1}); err == nil {
		t.Fatal("expected Update nil conn error")
	}
	if _, err := pg.Table("users").Update(ctx, nil); err == nil {
		t.Fatal("expected Update empty map error")
	}
	if _, err := pg.Table("bad tbl").Update(ctx, map[string]any{"a": 1}); err == nil {
		t.Fatal("expected Update bad table error")
	}
	if _, err := pg.Table("users").Update(ctx, map[string]any{"bad col": 1}); err == nil {
		t.Fatal("expected Update bad column error")
	}
	if _, err := pg.Table("users").Where("bad col", "=", 1).Update(ctx, map[string]any{"name": "A"}); err == nil {
		t.Fatal("expected Update bad where error")
	}
	pgMock.reset()
	if _, err := pg.Table("users").WhereEq("id", 7).Update(ctx, map[string]any{"name": "Grace"}); err != nil {
		t.Fatalf("Update failed: %v", err)
	}
	rec = pgMock.recorded()
	if len(rec) != 1 || rec[0].Query != `UPDATE "users" SET "name" = $1 WHERE "id" = $2` {
		t.Fatalf("unexpected update SQL: %+v", rec)
	}

	// Delete: error paths + valid delete with and without WHERE
	if _, err := nilQuery.Delete(ctx); err == nil {
		t.Fatal("expected Delete nil conn error")
	}
	if _, err := pg.Table("bad tbl").Delete(ctx); err == nil {
		t.Fatal("expected Delete bad table error")
	}
	if _, err := pg.Table("users").Where("bad col", "=", 1).Delete(ctx); err == nil {
		t.Fatal("expected Delete bad where error")
	}
	pgMock.reset()
	if _, err := pg.Table("users").WhereEq("id", 7).Delete(ctx); err != nil {
		t.Fatalf("Delete with WHERE failed: %v", err)
	}
	if _, err := pg.Table("users").Delete(ctx); err != nil {
		t.Fatalf("Delete without WHERE failed: %v", err)
	}
	rec = pgMock.recorded()
	if len(rec) != 2 || rec[0].Query != `DELETE FROM "users" WHERE "id" = $1` || rec[1].Query != `DELETE FROM "users"` {
		t.Fatalf("unexpected delete SQLs: %+v", rec)
	}
}

// An UPDATE or DELETE has no LIMIT, OFFSET, JOIN or GROUP BY: leaving one out would change more rows than meant.
func TestUpdateAndDeleteRefuseWhatTheyWouldLeaveOut(t *testing.T) {
	pg, mock := newMockConn(t, "lynmock_postgres", "only_wheres")
	ctx := context.Background()
	q := pg.Table("notes").WhereEq("done", 1)
	for part, query := range map[string]*db.Query{
		"Limit": q.Limit(1), "Limit(0)": q.Limit(0), "Offset": q.Offset(1), "Offset(0)": q.Offset(0),
		"Join": q.Join("users", "users.id", "notes.user_id"), "LeftJoin": q.LeftJoin("users", "users.id", "notes.user_id"),
		"GroupBy": q.GroupBy("user_id"), "Having": q.Having("COUNT(*)", ">", 1),
	} {
		_, errUpdate := query.Update(ctx, map[string]any{"title": "x"})
		_, errDelete := query.Delete(ctx)
		named := strings.TrimPrefix(strings.SplitN(part, "(", 2)[0], "Left")
		for what, err := range map[string]error{"Update": errUpdate, "Delete": errDelete} {
			if err == nil || !strings.Contains(err.Error(), what+" can't follow "+named) || !strings.Contains(err.Error(), "WhereIn(") {
				t.Errorf("%s after %s: %v", what, part, err)
			}
		}
	}
	if sent := mock.recorded(); len(sent) != 0 {
		t.Fatalf("sent to the database: %v", sent)
	}
	if _, err := q.OrderBy("id", "DESC").Update(ctx, map[string]any{"title": "x"}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Delete(ctx); err != nil {
		t.Fatal(err)
	}
}
