package db_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/lyn-framework/lyn-go/src/db"
)

func TestSQLServerDialectQuotingPaginationLockingAndSchema(t *testing.T) {
	ctx := context.Background()

	// Dialect detection for sqlsrv, mssql, sqlserver
	for _, drv := range []string{"sqlsrv", "go-mssqldb", "SQLServer"} {
		c := db.RegisterDB(drv, &sql.DB{}, "detect_"+drv)
		if c.Dialect != db.DialectSQLServer {
			t.Fatalf("expected DialectSQLServer for %q, got %s", drv, c.Dialect)
		}
	}

	ms, msMock := newMockConn(t, "lynmock_sqlsrv", "sqlsrv_main")
	if ms.Dialect != db.DialectSQLServer {
		t.Fatalf("expected DialectSQLServer, got %s", ms.Dialect)
	}

	// Identifier quoting with [...]
	if q, err := ms.QuoteIdent("orders.user_id"); err != nil || q != "[orders].[user_id]" {
		t.Fatalf("unexpected sqlsrv QuoteIdent: %q %v", q, err)
	}
	if q, err := ms.QuoteIdent("orders.*"); err != nil || q != "[orders].*" {
		t.Fatalf("unexpected sqlsrv QuoteIdent wildcard: %q %v", q, err)
	}

	// TOP N when offset == 0 (or unset), @p1 @p2 placeholders, WITH (UPDLOCK, ROWLOCK)
	sqlTop, argsTop, err := ms.Table("orders").
		Select("id", "total").
		WhereEq("status", "pending").
		Where("total", ">", 100).
		OrderBy("id", "DESC").
		Limit(10).
		LockForUpdate().
		ToSelectSQL()
	if err != nil {
		t.Fatalf("ToSelectSQL TOP failed: %v", err)
	}
	wantTop := "SELECT TOP 10 [id], [total] FROM [orders] WITH (UPDLOCK, ROWLOCK) WHERE [status] = @p1 AND [total] > @p2 ORDER BY [id] DESC"
	if sqlTop != wantTop || len(argsTop) != 2 {
		t.Fatalf("unexpected sqlsrv TOP SQL:\n got: %s\nwant: %s\nargs: %v", sqlTop, wantTop, argsTop)
	}

	// Limit + explicit Offset(0) still uses TOP N
	sqlTopZero, _, err := ms.Table("orders").Limit(5).Offset(0).ToSelectSQL()
	if err != nil || sqlTopZero != "SELECT TOP 5 * FROM [orders]" {
		t.Fatalf("unexpected sqlsrv TOP with offset 0: %q %v", sqlTopZero, err)
	}

	// Offset > 0 with ORDER BY -> OFFSET N ROWS FETCH NEXT M ROWS ONLY
	sqlPage, _, err := ms.Table("orders").OrderBy("id", "ASC").Limit(25).Offset(50).ToSelectSQL()
	if err != nil {
		t.Fatalf("ToSelectSQL OFFSET/FETCH failed: %v", err)
	}
	wantPage := "SELECT * FROM [orders] ORDER BY [id] ASC OFFSET 50 ROWS FETCH NEXT 25 ROWS ONLY"
	if sqlPage != wantPage {
		t.Fatalf("unexpected sqlsrv page SQL:\n got: %s\nwant: %s", sqlPage, wantPage)
	}

	// Offset > 0 without ORDER BY -> injects ORDER BY (SELECT NULL)
	sqlNoOrder, _, err := ms.Table("orders").Limit(10).Offset(20).ToSelectSQL()
	if err != nil || sqlNoOrder != "SELECT * FROM [orders] ORDER BY (SELECT NULL) OFFSET 20 ROWS FETCH NEXT 10 ROWS ONLY" {
		t.Fatalf("unexpected sqlsrv offset without order: %q %v", sqlNoOrder, err)
	}

	// Offset only (no limit)
	sqlOffOnly, _, err := ms.Table("orders").Offset(15).ToSelectSQL()
	if err != nil || sqlOffOnly != "SELECT * FROM [orders] ORDER BY (SELECT NULL) OFFSET 15 ROWS" {
		t.Fatalf("unexpected sqlsrv offset-only SQL: %q %v", sqlOffOnly, err)
	}

	// Schema DDL types & Tables()
	msMock.reset()
	err = ms.CreateTable(ctx, "invoices", func(tb *db.TableBlueprint) {
		tb.ID()
		tb.String("code")
		tb.String("short_code", 16).SetUnique()
		tb.Text("notes").SetNullable()
		tb.Integer("cents")
		tb.Float("rate")
		tb.Boolean("paid")
		tb.Timestamp("issued_at")
		tb.Index("code")
	})
	if err != nil {
		t.Fatalf("sqlsrv CreateTable failed: %v", err)
	}
	rec := msMock.recorded()
	if len(rec) != 2 {
		t.Fatalf("expected 2 DDL statements, got %d: %+v", len(rec), rec)
	}
	ddl := rec[0].Query
	for _, want := range []string{
		"IF OBJECT_ID(N'invoices', N'U') IS NULL CREATE TABLE [invoices]",
		"[id] BIGINT IDENTITY(1,1) PRIMARY KEY",
		"[code] NVARCHAR(255) NOT NULL",
		"[short_code] NVARCHAR(16) NOT NULL UNIQUE",
		"[notes] NVARCHAR(MAX)",
		"[cents] INTEGER NOT NULL",
		"[rate] FLOAT NOT NULL",
		"[paid] BIT NOT NULL",
		"[issued_at] DATETIME2 NOT NULL",
	} {
		if !strings.Contains(ddl, want) {
			t.Errorf("sqlsrv DDL missing %q:\n%s", want, ddl)
		}
	}
	if !strings.Contains(rec[1].Query, "sys.indexes") || !strings.Contains(rec[1].Query, "CREATE INDEX [idx_invoices_code] ON [invoices] ([code])") {
		t.Fatalf("unexpected sqlsrv index DDL: %s", rec[1].Query)
	}

	// Tables() on SQL Server
	msMock.reset()
	msMock.onQuery = func(string, []any) (driver.Rows, error) {
		return newMockRows([]string{"TABLE_NAME"}, [][]driver.Value{{"invoices"}, {"users"}}, nil), nil
	}
	tables, err := ms.Tables(ctx)
	if err != nil || len(tables) != 2 || tables[0] != "invoices" {
		t.Fatalf("unexpected sqlsrv Tables(): %+v %v", tables, err)
	}
	if q := msMock.recorded()[0].Query; !strings.Contains(q, "SELECT TABLE_NAME FROM INFORMATION_SCHEMA.TABLES WHERE TABLE_TYPE = 'BASE TABLE'") {
		t.Fatalf("unexpected sqlsrv Tables query: %s", q)
	}

	// SQL Server nested savepoints (SAVE TRANSACTION / ROLLBACK TRANSACTION)
	msMock.reset()
	err = ms.Transaction(ctx, func(txCtx context.Context) error {
		if err := ms.Transaction(txCtx, func(sp1 context.Context) error {
			_, _ = ms.Exec(sp1, "SELECT 1")
			return nil
		}); err != nil {
			return err
		}
		_ = ms.Transaction(txCtx, func(sp2 context.Context) error {
			return errors.New("rollback sp2")
		})
		return nil
	})
	if err != nil {
		t.Fatalf("sqlsrv nested tx failed: %v", err)
	}
	var sqls []string
	for _, r := range msMock.recorded() {
		sqls = append(sqls, r.Query)
	}
	joined := strings.Join(sqls, "\n")
	if !strings.Contains(joined, "SAVE TRANSACTION lyn_sp_1") || !strings.Contains(joined, "ROLLBACK TRANSACTION lyn_sp_1") {
		t.Fatalf("expected SQL Server SAVE/ROLLBACK TRANSACTION, got:\n%s", joined)
	}
	if strings.Contains(joined, "RELEASE SAVEPOINT") {
		t.Fatalf("SQL Server must not emit RELEASE SAVEPOINT:\n%s", joined)
	}
}

func TestLockForUpdateAllDialects(t *testing.T) {
	pg, _ := newMockConn(t, "lynmock_postgres", "lock_pg")
	my, _ := newMockConn(t, "lynmock_mysql", "lock_my")
	sq, _ := newMockConn(t, "lynmock_sqlite", "lock_sq")
	ms, _ := newMockConn(t, "lynmock_sqlsrv", "lock_ms")

	if s, _, err := pg.Table("jobs").WhereEq("id", 1).LockForUpdate().ToSelectSQL(); err != nil || !strings.HasSuffix(s, " FOR UPDATE") {
		t.Fatalf("postgres LockForUpdate failed: %q %v", s, err)
	}
	if s, _, err := my.Table("jobs").WhereEq("id", 1).LockForUpdate().ToSelectSQL(); err != nil || !strings.HasSuffix(s, " FOR UPDATE") {
		t.Fatalf("mysql LockForUpdate failed: %q %v", s, err)
	}
	if s, _, err := sq.Table("jobs").WhereEq("id", 1).LockForUpdate().ToSelectSQL(); err != nil || strings.Contains(s, "FOR UPDATE") || strings.Contains(s, "UPDLOCK") {
		t.Fatalf("sqlite LockForUpdate should be ignored: %q %v", s, err)
	}
	if s, _, err := ms.Table("jobs").WhereEq("id", 1).LockForUpdate().ToSelectSQL(); err != nil || !strings.Contains(s, "FROM [jobs] WITH (UPDLOCK, ROWLOCK)") {
		t.Fatalf("sqlsrv LockForUpdate failed: %q %v", s, err)
	}
}

func TestLazyRegisterIsConnectedAndEnableWAL(t *testing.T) {
	ensureMockDriversRegistered()
	ctx := context.Background()

	// Helper to create a registered mock DSN without opening it yet
	dsn := fmt.Sprintf("lazy_dsn_%d", atomic.AddInt64(&mockSeq, 1))
	inst := &mockInstance{}
	mockMu.Lock()
	mockReg[dsn] = inst
	mockMu.Unlock()
	t.Cleanup(func() {
		mockMu.Lock()
		delete(mockReg, dsn)
		mockMu.Unlock()
	})

	db.Register("lynmock_sqlite", dsn, "lazy_conn")
	if db.IsConnected("lazy_conn") {
		t.Fatal("lazy connection must not be connected before Get()")
	}

	// Concurrent Get() should open lazily exactly once without races
	var wg sync.WaitGroup
	results := make([]*db.Connection, 8)
	for i := range results {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			results[idx] = db.Get("lazy_conn")
		}(i)
	}
	wg.Wait()

	first := results[0]
	if first == nil {
		t.Fatal("expected lazy connection to open on Get()")
	}
	t.Cleanup(func() { _ = first.DB.Close() })
	for i, c := range results {
		if c != first {
			t.Fatalf("goroutine %d got different connection pointer", i)
		}
	}
	if !db.IsConnected("lazy_conn") {
		t.Fatal("expected IsConnected to be true after Get()")
	}

	// Lazy registration for default connection
	prevDef := db.Default()
	t.Cleanup(func() {
		if prevDef != nil {
			db.RegisterDB("lynmock_sqlite", prevDef.DB)
		}
	})
	db.Register("lynmock_sqlite", dsn)
	if db.IsConnected() {
		t.Fatal("default lazy connection must not be connected before Default()")
	}
	defConn := db.Default()
	if defConn == nil || !db.IsConnected() {
		t.Fatal("expected Default() to open lazy default connection")
	}
	t.Cleanup(func() { _ = defConn.DB.Close() })

	// Lazy registration with invalid driver returns nil on Get()
	db.Register("no_such_driver_lazy", "dsn", "bad_lazy")
	if db.IsConnected("bad_lazy") {
		t.Fatal("bad_lazy should not be connected")
	}
	if c := db.Get("bad_lazy"); c != nil {
		t.Fatalf("expected nil for invalid lazy driver, got %v", c)
	}

	// EnableWAL on SQLite executes journal_mode=WAL and synchronous=NORMAL
	inst.reset()
	if err := first.EnableWAL(ctx); err != nil {
		t.Fatalf("EnableWAL failed: %v", err)
	}
	rec := inst.recorded()
	if len(rec) != 2 || rec[0].Query != "PRAGMA journal_mode=WAL" || rec[1].Query != "PRAGMA synchronous=NORMAL" {
		t.Fatalf("unexpected EnableWAL queries: %+v", rec)
	}

	// EnableWAL error on first pragma and second pragma
	inst.onExec = func(q string, _ []any) (driver.Result, error) {
		if strings.Contains(q, "journal_mode") {
			return nil, errors.New("wal fail")
		}
		return mockResult{}, nil
	}
	if err := first.EnableWAL(ctx); err == nil {
		t.Fatal("expected EnableWAL error on journal_mode")
	}
	inst.onExec = func(q string, _ []any) (driver.Result, error) {
		if strings.Contains(q, "synchronous") {
			return nil, errors.New("sync fail")
		}
		return mockResult{}, nil
	}
	if err := first.EnableWAL(ctx); err == nil {
		t.Fatal("expected EnableWAL error on synchronous")
	}
	inst.onExec = nil

	// EnableWAL is a no-op on Postgres/MySQL/SQL Server
	pg, pgMock := newMockConn(t, "lynmock_postgres", "wal_pg")
	pgMock.reset()
	if err := pg.EnableWAL(ctx); err != nil {
		t.Fatalf("EnableWAL on postgres should be no-op: %v", err)
	}
	if len(pgMock.recorded()) != 0 {
		t.Fatalf("expected 0 queries for EnableWAL on postgres, got %+v", pgMock.recorded())
	}
}

func TestTransactionWithOptionsImmediate(t *testing.T) {
	ctx := context.Background()
	sq, sqMock := newMockConn(t, "lynmock_sqlite", "imm_sq")

	// Immediate: true on SQLite -> BEGIN IMMEDIATE ... COMMIT + nested savepoint works on pinned conn
	sqMock.reset()
	err := sq.TransactionWithOptions(ctx, db.TxOptions{Immediate: true}, func(txCtx context.Context) error {
		if _, err := sq.Exec(txCtx, "INSERT INTO items VALUES (1)"); err != nil {
			return err
		}
		return sq.Transaction(txCtx, func(spCtx context.Context) error {
			_, err := sq.Exec(spCtx, "INSERT INTO items VALUES (2)")
			return err
		})
	})
	if err != nil {
		t.Fatalf("Immediate tx failed: %v", err)
	}
	var sqls []string
	for _, r := range sqMock.recorded() {
		sqls = append(sqls, r.Query)
	}
	joined := strings.Join(sqls, " | ")
	for _, want := range []string{"BEGIN IMMEDIATE", "SAVEPOINT lyn_sp_1", "RELEASE SAVEPOINT lyn_sp_1", "COMMIT"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected %q in immediate tx SQL: %s", want, joined)
		}
	}

	// Immediate: true rollback on error
	sqMock.reset()
	err = sq.TransactionWithOptions(ctx, db.TxOptions{Immediate: true}, func(txCtx context.Context) error {
		_, _ = sq.Exec(txCtx, "INSERT INTO items VALUES (3)")
		return errors.New("abort immediate")
	})
	if err == nil {
		t.Fatal("expected error from rolled back immediate tx")
	}
	sqls = nil
	for _, r := range sqMock.recorded() {
		sqls = append(sqls, r.Query)
	}
	joined = strings.Join(sqls, " | ")
	if !strings.Contains(joined, "BEGIN IMMEDIATE") || !strings.Contains(joined, "ROLLBACK") {
		t.Fatalf("expected BEGIN IMMEDIATE + ROLLBACK, got: %s", joined)
	}

	// BEGIN IMMEDIATE exec error
	sqMock.onExec = func(q string, _ []any) (driver.Result, error) {
		if q == "BEGIN IMMEDIATE" {
			return nil, errors.New("busy locked")
		}
		return mockResult{}, nil
	}
	if err := sq.TransactionWithOptions(ctx, db.TxOptions{Immediate: true}, func(context.Context) error { return nil }); err == nil {
		t.Fatal("expected BEGIN IMMEDIATE error")
	}
	sqMock.onExec = nil

	// DB.Conn error (canceled context or closed DB)
	closedConn, _ := newMockConn(t, "lynmock_sqlite", "imm_closed")
	_ = closedConn.DB.Close()
	if err := closedConn.TransactionWithOptions(ctx, db.TxOptions{Immediate: true}, func(context.Context) error { return nil }); err == nil {
		t.Fatal("expected Conn error on closed DB")
	}

	// Immediate: true on Postgres uses standard BeginTx (not BEGIN IMMEDIATE)
	pg, pgMock := newMockConn(t, "lynmock_postgres", "imm_pg")
	pgMock.reset()
	if err := pg.TransactionWithOptions(ctx, db.TxOptions{Immediate: true}, func(txCtx context.Context) error {
		_, err := pg.Exec(txCtx, "SELECT 1")
		return err
	}); err != nil {
		t.Fatalf("postgres TransactionWithOptions failed: %v", err)
	}
	for _, r := range pgMock.recorded() {
		if r.Query == "BEGIN IMMEDIATE" {
			t.Fatal("postgres must not execute BEGIN IMMEDIATE")
		}
	}
}

func TestUpsertAllDialectsAndErrors(t *testing.T) {
	ctx := context.Background()

	// SQLite: default updateCols + explicit updateCols + DO NOTHING (empty updateCols)
	sq, sqMock := newMockConn(t, "lynmock_sqlite", "up_sq")
	sqMock.reset()
	if _, err := sq.Table("settings").Upsert(ctx, map[string]any{"k": "theme", "v": "dark"}, []string{"k"}, nil); err != nil {
		t.Fatalf("sqlite Upsert failed: %v", err)
	}
	wantSQ := `INSERT INTO "settings" ("k", "v") VALUES (?, ?) ON CONFLICT ("k") DO UPDATE SET "v" = EXCLUDED."v"`
	if got := sqMock.recorded()[0].Query; got != wantSQ {
		t.Fatalf("sqlite Upsert SQL:\n got: %s\nwant: %s", got, wantSQ)
	}

	sqMock.reset()
	if _, err := sq.Table("settings").Upsert(ctx, map[string]any{"k": "theme"}, []string{"k"}, []string{}); err != nil {
		t.Fatalf("sqlite Upsert DO NOTHING failed: %v", err)
	}
	wantSQNothing := `INSERT INTO "settings" ("k") VALUES (?) ON CONFLICT ("k") DO NOTHING`
	if got := sqMock.recorded()[0].Query; got != wantSQNothing {
		t.Fatalf("sqlite Upsert DO NOTHING SQL:\n got: %s\nwant: %s", got, wantSQNothing)
	}

	// Postgres: $1, $2 placeholders + explicit updateCols
	pg, pgMock := newMockConn(t, "lynmock_postgres", "up_pg")
	pgMock.reset()
	if _, err := pg.Table("users").Upsert(ctx, map[string]any{"email": "a@b.c", "name": "Ada", "role": "admin"}, []string{"email"}, []string{"name"}); err != nil {
		t.Fatalf("postgres Upsert failed: %v", err)
	}
	wantPG := `INSERT INTO "users" ("email", "name", "role") VALUES ($1, $2, $3) ON CONFLICT ("email") DO UPDATE SET "name" = EXCLUDED."name"`
	if got := pgMock.recorded()[0].Query; got != wantPG {
		t.Fatalf("postgres Upsert SQL:\n got: %s\nwant: %s", got, wantPG)
	}

	// MySQL: ON DUPLICATE KEY UPDATE + empty updateCols fallback
	my, myMock := newMockConn(t, "lynmock_mysql", "up_my")
	myMock.reset()
	if _, err := my.Table("settings").Upsert(ctx, map[string]any{"k": "theme", "v": "dark"}, []string{"k"}, nil); err != nil {
		t.Fatalf("mysql Upsert failed: %v", err)
	}
	wantMY := "INSERT INTO `settings` (`k`, `v`) VALUES (?, ?) ON DUPLICATE KEY UPDATE `v` = VALUES(`v`)"
	if got := myMock.recorded()[0].Query; got != wantMY {
		t.Fatalf("mysql Upsert SQL:\n got: %s\nwant: %s", got, wantMY)
	}

	myMock.reset()
	if _, err := my.Table("settings").Upsert(ctx, map[string]any{"k": "theme"}, []string{"k"}, []string{}); err != nil {
		t.Fatalf("mysql Upsert noop update failed: %v", err)
	}
	wantMYNoop := "INSERT INTO `settings` (`k`) VALUES (?) ON DUPLICATE KEY UPDATE `k` = `k`"
	if got := myMock.recorded()[0].Query; got != wantMYNoop {
		t.Fatalf("mysql Upsert noop SQL:\n got: %s\nwant: %s", got, wantMYNoop)
	}

	// SQL Server: MERGE with and without WHEN MATCHED
	ms, msMock := newMockConn(t, "lynmock_sqlsrv", "up_ms")
	msMock.reset()
	if _, err := ms.Table("settings").Upsert(ctx, map[string]any{"k": "theme", "v": "dark"}, []string{"k"}, nil); err != nil {
		t.Fatalf("sqlsrv Upsert failed: %v", err)
	}
	wantMS := "MERGE INTO [settings] WITH (HOLDLOCK) AS [t] USING (SELECT @p1 AS [k], @p2 AS [v]) AS [s] ON ([t].[k] = [s].[k]) WHEN MATCHED THEN UPDATE SET [t].[v] = [s].[v] WHEN NOT MATCHED THEN INSERT ([k], [v]) VALUES ([s].[k], [s].[v]);"
	if got := msMock.recorded()[0].Query; got != wantMS {
		t.Fatalf("sqlsrv Upsert SQL:\n got: %s\nwant: %s", got, wantMS)
	}

	msMock.reset()
	if _, err := ms.Table("settings").Upsert(ctx, map[string]any{"k": "theme"}, []string{"k"}, []string{}); err != nil {
		t.Fatalf("sqlsrv Upsert insert-only failed: %v", err)
	}
	if got := msMock.recorded()[0].Query; strings.Contains(got, "WHEN MATCHED") || !strings.Contains(got, "WHEN NOT MATCHED THEN INSERT") {
		t.Fatalf("unexpected sqlsrv insert-only MERGE: %s", got)
	}

	// Error paths
	var nilQ db.Query
	if _, err := nilQ.Upsert(ctx, map[string]any{"a": 1}, []string{"a"}, nil); err == nil {
		t.Fatal("expected nil conn error")
	}
	if _, err := sq.Table("t").Upsert(ctx, nil, []string{"a"}, nil); err == nil {
		t.Fatal("expected empty values error")
	}
	if _, err := sq.Table("t").Upsert(ctx, map[string]any{"a": 1}, nil, nil); err == nil {
		t.Fatal("expected empty conflictCols error")
	}
	if _, err := sq.Table("bad tbl").Upsert(ctx, map[string]any{"a": 1}, []string{"a"}, nil); err == nil {
		t.Fatal("expected bad table error")
	}
	if _, err := sq.Table("t").Upsert(ctx, map[string]any{"bad col": 1}, []string{"a"}, nil); err == nil {
		t.Fatal("expected bad value column error")
	}
	if _, err := sq.Table("t").Upsert(ctx, map[string]any{"a": 1}, []string{"bad col"}, nil); err == nil {
		t.Fatal("expected bad conflict column error")
	}
	if _, err := sq.Table("t").Upsert(ctx, map[string]any{"a": 1}, []string{"a"}, []string{"bad col"}); err == nil {
		t.Fatal("expected bad update column error")
	}
	sqMock.onExec = func(string, []any) (driver.Result, error) { return nil, errors.New("upsert boom") }
	if _, err := sq.Table("t").Upsert(ctx, map[string]any{"a": 1, "b": 2}, []string{"a"}, nil); err == nil {
		t.Fatal("expected upsert exec error")
	}
}

func TestReadAndWriteTrackingHooks(t *testing.T) {
	ctx := context.Background()
	conn, mock := newMockConn(t, "lynmock_sqlite", "hooks_test")
	t.Cleanup(func() {
		db.SetReadHook(nil)
		db.SetWriteHook(nil)
	})

	var mu sync.Mutex
	var reads []db.ReadEvent
	var writes []db.WriteEvent

	db.SetReadHook(func(_ context.Context, ev db.ReadEvent) {
		mu.Lock()
		reads = append(reads, ev)
		mu.Unlock()
	})
	db.SetWriteHook(func(_ context.Context, ev db.WriteEvent) {
		mu.Lock()
		writes = append(writes, ev)
		mu.Unlock()
	})

	// Get with qualified equality where + OR/non-equality clauses (only simple AND = recorded)
	mock.onQuery = func(string, []any) (driver.Rows, error) {
		return newMockRows([]string{"id"}, [][]driver.Value{{int64(42)}}, nil), nil
	}
	if _, err := conn.Table("orders").WhereEq("orders.id", 42).Where("total", ">", 10).OrWhere("status", "=", "vip").Get(ctx); err != nil {
		t.Fatal(err)
	}
	// First invokes read hook once
	if _, err := conn.Table("orders").WhereEq("id", 7).First(ctx); err != nil {
		t.Fatal(err)
	}
	// Count invokes read hook once
	mock.onQuery = func(string, []any) (driver.Rows, error) {
		return newMockRows([]string{"cnt"}, [][]driver.Value{{int64(3)}}, nil), nil
	}
	if _, err := conn.Table("orders").WhereEq("status", "open").Count(ctx); err != nil {
		t.Fatal(err)
	}

	// Insert (id from LastInsertId), Update (id from WHERE & from values), Delete (id from WHERE), Upsert (id from LastInsertId & values)
	mock.onExec = func(string, []any) (driver.Result, error) {
		return mockResult{lastID: 99, rowsAffected: 1}, nil
	}
	if _, err := conn.Table("orders").Insert(ctx, map[string]any{"total": 500}); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Table("orders").WhereEq("id", 99).Update(ctx, map[string]any{"status": "paid"}); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Table("orders").Update(ctx, map[string]any{"id": 100, "status": "shipped"}); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Table("orders").WhereEq("id", 99).Delete(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Table("orders").Upsert(ctx, map[string]any{"code": "X1", "total": 10}, []string{"code"}, nil); err != nil {
		t.Fatal(err)
	}

	// Failed queries/mutations must NOT invoke hooks
	mock.onQuery = func(string, []any) (driver.Rows, error) { return nil, errors.New("q fail") }
	mock.onExec = func(string, []any) (driver.Result, error) { return nil, errors.New("e fail") }
	_, _ = conn.Table("orders").Get(ctx)
	_, _ = conn.Table("orders").Insert(ctx, map[string]any{"a": 1})
	_, _ = conn.Table("orders").Update(ctx, map[string]any{"a": 1})
	_, _ = conn.Table("orders").Delete(ctx)
	_, _ = conn.Table("orders").Upsert(ctx, map[string]any{"a": 1}, []string{"a"}, nil)

	mu.Lock()
	defer mu.Unlock()
	if len(reads) != 3 {
		t.Fatalf("expected 3 read events, got %d: %+v", len(reads), reads)
	}
	if reads[0].Table != "orders" || reads[0].Where["id"] != 42 || len(reads[0].Where) != 1 {
		t.Fatalf("unexpected read[0]: %+v", reads[0])
	}
	if reads[1].Where["id"] != 7 {
		t.Fatalf("unexpected read[1]: %+v", reads[1])
	}
	if reads[2].Where["status"] != "open" {
		t.Fatalf("unexpected read[2]: %+v", reads[2])
	}

	if len(writes) != 5 {
		t.Fatalf("expected 5 write events, got %d: %+v", len(writes), writes)
	}
	if writes[0].Action != "insert" || writes[0].ID != int64(99) {
		t.Fatalf("unexpected write[0]: %+v", writes[0])
	}
	if writes[1].Action != "update" || writes[1].ID != 99 {
		t.Fatalf("unexpected write[1]: %+v", writes[1])
	}
	if writes[2].Action != "update" || writes[2].ID != 100 {
		t.Fatalf("unexpected write[2]: %+v", writes[2])
	}
	if writes[3].Action != "delete" || writes[3].ID != 99 || writes[3].Values != nil {
		t.Fatalf("unexpected write[3]: %+v", writes[3])
	}
	if writes[4].Action != "upsert" || writes[4].ID != int64(99) {
		t.Fatalf("unexpected write[4]: %+v", writes[4])
	}

	// Clearing hooks stops invocations
	db.SetReadHook(nil)
	db.SetWriteHook(nil)
	mock.onQuery = nil
	mock.onExec = nil
	_, _ = conn.Table("orders").Get(ctx)
	_, _ = conn.Table("orders").Insert(ctx, map[string]any{"total": 1})
	if len(reads) != 3 || len(writes) != 5 {
		t.Fatalf("hooks fired after clearing: reads=%d writes=%d", len(reads), len(writes))
	}
}
