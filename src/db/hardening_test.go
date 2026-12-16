package db_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lyn-framework/lyn-go/src/db"
)

func countQueries(inst *mockInstance, exact string) int {
	n := 0
	for _, r := range inst.recorded() {
		if r.Query == exact {
			n++
		}
	}
	return n
}

// Finding 1: a panic inside a transaction must roll back (and release the pooled connection).
func TestTransactionPanicRollsBackAndRepanics(t *testing.T) {
	conn, mock := newMockConn(t, "lynmock_sqlite", "tx_panic")
	conn.DB.SetMaxOpenConns(1)
	var rollbacks, commits int32
	mock.onRollback = func() error { atomic.AddInt32(&rollbacks, 1); return nil }
	mock.onCommit = func() error { atomic.AddInt32(&commits, 1); return nil }
	ctx := context.Background()

	got := func() (r any) {
		defer func() { r = recover() }()
		_ = conn.Transaction(ctx, func(tx context.Context) error {
			_, _ = conn.Exec(tx, "INSERT INTO t VALUES (1)")
			panic("boom")
		})
		return nil
	}()
	if got != "boom" {
		t.Fatalf("panic must be re-raised, got %v", got)
	}
	if rollbacks != 1 || commits != 0 {
		t.Fatalf("rollbacks=%d commits=%d, want 1/0", rollbacks, commits)
	}
	// With a single pooled connection a leaked *sql.Tx would block every later query.
	tctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if _, err := conn.QueryRows(tctx, "SELECT 1"); err != nil {
		t.Fatalf("connection leaked after panic: %v", err)
	}

	// runtime.Goexit (e.g. t.FailNow inside fn) also rolls back.
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = conn.Transaction(ctx, func(context.Context) error { runtime.Goexit(); return nil })
	}()
	<-done
	if rollbacks != 2 {
		t.Fatalf("Goexit must roll back, rollbacks=%d", rollbacks)
	}
}

func TestImmediateTransactionPanicRollsBack(t *testing.T) {
	conn, mock := newMockConn(t, "lynmock_sqlite", "tx_imm_panic")
	conn.DB.SetMaxOpenConns(1)
	ctx := context.Background()
	func() {
		defer func() { _ = recover() }()
		_ = conn.TransactionWithOptions(ctx, db.TxOptions{Immediate: true}, func(tx context.Context) error {
			_, _ = conn.Exec(tx, "INSERT INTO t VALUES (1)")
			panic("boom")
		})
	}()
	if countQueries(mock, "ROLLBACK") != 1 || countQueries(mock, "COMMIT") != 0 {
		t.Fatalf("BEGIN IMMEDIATE left open after panic: %+v", mock.recorded())
	}
	// Error path still rolls back, success path commits.
	mock.reset()
	_ = conn.TransactionWithOptions(ctx, db.TxOptions{Immediate: true}, func(context.Context) error { return errors.New("x") })
	_ = conn.TransactionWithOptions(ctx, db.TxOptions{Immediate: true}, func(context.Context) error { return nil })
	if countQueries(mock, "ROLLBACK") != 1 || countQueries(mock, "COMMIT") != 1 {
		t.Fatalf("unexpected tx SQL: %+v", mock.recorded())
	}
}

func TestImmediateTransactionCommitAndRollbackFailures(t *testing.T) {
	conn, mock := newMockConn(t, "lynmock_sqlite", "tx_imm_fail")
	conn.DB.SetMaxOpenConns(1)
	ctx := context.Background()
	failRollback := false
	mock.onExec = func(q string, _ []any) (driver.Result, error) {
		switch {
		case q == "COMMIT":
			return nil, errors.New("database is locked")
		case q == "ROLLBACK" && failRollback:
			return nil, errors.New("rollback failed")
		}
		return mockResult{rowsAffected: 1}, nil
	}
	// A failed COMMIT must not leave the transaction open on the pooled connection.
	err := conn.TransactionWithOptions(ctx, db.TxOptions{Immediate: true}, func(context.Context) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "locked") {
		t.Fatalf("expected commit error, got %v", err)
	}
	if countQueries(mock, "ROLLBACK") != 1 {
		t.Fatalf("failed COMMIT must be followed by ROLLBACK: %+v", mock.recorded())
	}

	// When ROLLBACK itself fails the pinned connection is discarded rather than reused.
	failRollback = true
	before := mock.closedCount()
	_ = conn.TransactionWithOptions(ctx, db.TxOptions{Immediate: true}, func(context.Context) error { return errors.New("x") })
	if mock.closedCount() != before+1 {
		t.Fatalf("connection with unknown tx state must be closed, closes %d -> %d", before, mock.closedCount())
	}
	mock.onExec = nil
	if _, err := conn.Exec(ctx, "SELECT 1"); err != nil {
		t.Fatalf("pool must recover with a fresh connection: %v", err)
	}

	// BEGIN IMMEDIATE failure and pinned-conn failure surface as errors.
	mock.onExec = func(q string, _ []any) (driver.Result, error) {
		if q == "BEGIN IMMEDIATE" {
			return nil, errors.New("busy")
		}
		return mockResult{}, nil
	}
	if err := conn.TransactionWithOptions(ctx, db.TxOptions{Immediate: true}, func(context.Context) error { return nil }); err == nil {
		t.Fatal("expected BEGIN IMMEDIATE error")
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if err := conn.TransactionWithOptions(cctx, db.TxOptions{Immediate: true}, func(context.Context) error { return nil }); err == nil {
		t.Fatal("expected Conn error for cancelled ctx")
	}
}

func TestSavepointPanicRollsBackToSavepoint(t *testing.T) {
	for _, tc := range []struct {
		drv, rollback string
	}{
		{"lynmock_sqlite", "ROLLBACK TO SAVEPOINT lyn_sp_1"},
		{"lynmock_sqlsrv", "ROLLBACK TRANSACTION lyn_sp_1"},
	} {
		conn, mock := newMockConn(t, tc.drv, "sp_panic_"+tc.drv)
		var rollbacks int32
		mock.onRollback = func() error { atomic.AddInt32(&rollbacks, 1); return nil }
		ctx := context.Background()
		var outerErr error
		func() {
			defer func() { _ = recover() }()
			outerErr = conn.Transaction(ctx, func(tx context.Context) error {
				return conn.Transaction(tx, func(inner context.Context) error { panic("inner boom") })
			})
		}()
		if outerErr != nil || countQueries(mock, tc.rollback) != 1 || rollbacks != 1 {
			t.Fatalf("%s: savepoint/outer tx not rolled back on panic: rollbacks=%d sql=%+v", tc.drv, rollbacks, mock.recorded())
		}
	}
}

// Finding 2: a transaction context must only be used by the connection that owns it.
func TestTransactionContextIsBoundToItsConnection(t *testing.T) {
	a, mockA := newMockConn(t, "lynmock_sqlite", "tx_owner_a")
	b, mockB := newMockConn(t, "lynmock_sqlite", "tx_owner_b")
	ctx := context.Background()
	var beginsB int32
	mockB.onBegin = func() error { atomic.AddInt32(&beginsB, 1); return nil }

	err := a.Transaction(ctx, func(tx context.Context) error {
		if !a.InTransaction(tx) || b.InTransaction(tx) {
			t.Fatalf("InTransaction: a=%v b=%v", a.InTransaction(tx), b.InTransaction(tx))
		}
		if _, err := b.Exec(tx, "INSERT INTO only_in_b VALUES (1)"); err != nil {
			return err
		}
		// A transaction on b nested in a's context starts a real tx on b (not a savepoint on a)...
		return b.Transaction(tx, func(btx context.Context) error {
			// ...while a's transaction remains visible through the chained context.
			if !a.InTransaction(btx) || !b.InTransaction(btx) {
				t.Fatal("both transactions must be reachable from the inner context")
			}
			_, err := a.Exec(btx, "INSERT INTO only_in_a VALUES (2)")
			return err
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	if beginsB != 1 {
		t.Fatalf("b must begin its own transaction, begins=%d", beginsB)
	}
	for _, r := range mockA.recorded() {
		if strings.Contains(r.Query, "only_in_b") || strings.Contains(r.Query, "SAVEPOINT") {
			t.Fatalf("b's statement leaked into a's transaction: %+v", mockA.recorded())
		}
	}
	if countQueries(mockB, "INSERT INTO only_in_b VALUES (1)") != 1 || countQueries(mockA, "INSERT INTO only_in_a VALUES (2)") != 1 {
		t.Fatalf("statements routed to the wrong connection: a=%+v b=%+v", mockA.recorded(), mockB.recorded())
	}

	// A second Connection wrapping the same *sql.DB shares the transaction.
	alias := db.RegisterDB("sqlite", a.DB, "tx_owner_alias")
	_ = a.Transaction(ctx, func(tx context.Context) error {
		if !alias.InTransaction(tx) {
			t.Fatal("alias over the same *sql.DB must join the transaction")
		}
		return nil
	})
}

// Finding 15: bound args are redacted by default; LogBindings opts in; hooks compose.
func TestQueryLogRedactionAndHooks(t *testing.T) {
	conn, _ := newMockConn(t, "lynmock_sqlite", "qlog_redact")
	ctx := context.Background()
	var legacy, h1, h2 []db.QueryLogEntry
	var mu sync.Mutex
	conn.OnQuery(func(e db.QueryLogEntry) { mu.Lock(); legacy = append(legacy, e); mu.Unlock() })
	remove1 := conn.AddQueryHook(func(e db.QueryLogEntry) { mu.Lock(); h1 = append(h1, e); mu.Unlock() })
	remove2 := conn.AddQueryHook(func(e db.QueryLogEntry) { mu.Lock(); h2 = append(h2, e); mu.Unlock() })
	if noop := conn.AddQueryHook(nil); noop == nil {
		t.Fatal("nil hook must return a no-op remover")
	} else {
		noop()
	}

	if _, err := conn.Exec(ctx, "INSERT INTO users (email, password, n, x) VALUES (?, ?, ?, ?)", "a@b", "hunter2", 5, nil); err != nil {
		t.Fatal(err)
	}
	want := []any{"<string>", "<string>", "<int>", "<nil>"}
	log := conn.QueryLog()
	if len(log) != 1 || !reflect.DeepEqual(log[0].Args, want) {
		t.Fatalf("query log must redact args, got %#v", log)
	}
	if fmt.Sprint(log) != "" && strings.Contains(fmt.Sprint(log), "hunter2") {
		t.Fatal("plaintext secret in query log")
	}
	if len(legacy) != 1 || len(h1) != 1 || len(h2) != 1 || !reflect.DeepEqual(h1[0].Args, want) {
		t.Fatalf("all hooks must fire with redacted args: legacy=%d h1=%d h2=%d", len(legacy), len(h1), len(h2))
	}

	// Replacing the legacy OnQuery slot does not drop AddQueryHook listeners.
	conn.OnQuery(nil)
	remove1()
	remove1() // idempotent
	if _, err := conn.Exec(ctx, "SELECT 1"); err != nil {
		t.Fatal(err)
	}
	if len(legacy) != 1 || len(h1) != 1 || len(h2) != 2 || h2[1].Args != nil {
		t.Fatalf("after removal: legacy=%d h1=%d h2=%d args=%v", len(legacy), len(h1), len(h2), h2[1].Args)
	}
	remove2()

	conn.LogBindings = true
	conn.ClearQueryLog()
	args := []any{"hunter2"}
	_, _ = conn.Exec(ctx, "SELECT ?", args...)
	args[0] = "mutated"
	if got := conn.QueryLog(); len(got) != 1 || got[0].Args[0] != "hunter2" {
		t.Fatalf("LogBindings must keep a copy of plaintext args, got %#v", got)
	}
	if db.RedactArgs(nil) != nil {
		t.Fatal("RedactArgs(nil) must be nil")
	}
}

// Finding 17: mass assignment is deny-by-default and the primary key is never assignable.
func TestRepoMassAssignmentGuards(t *testing.T) {
	conn, mock := newMockConn(t, "lynmock_sqlite", "repo_guard")
	ctx := context.Background()
	type U struct {
		ID int64 `json:"id"`
	}
	insertCols := func() string {
		rec := mock.recorded()
		if len(rec) == 0 {
			return ""
		}
		return rec[len(rec)-1].Query
	}

	r := db.NewRepo[U](conn, "users")
	r.Timestamps = false
	if _, err := r.Create(ctx, map[string]any{"name": "x"}); !errors.Is(err, db.ErrMassAssignment) {
		t.Fatalf("empty Fillable must deny, got %v", err)
	}

	r.Unguarded = true
	mock.reset()
	if _, err := r.Create(ctx, map[string]any{"id": 1, "name": "x", "is_admin": true}); err != nil {
		t.Fatal(err)
	}
	if q := insertCols(); strings.Contains(q, `"id"`) || !strings.Contains(q, `"is_admin"`) {
		t.Fatalf("Unguarded must strip only the primary key: %s", q)
	}

	r.Unguarded = false
	r.Guarded = []string{"is_admin"}
	mock.reset()
	_, _ = r.Create(ctx, map[string]any{"id": 1, "name": "x", "is_admin": true})
	if q := insertCols(); strings.Contains(q, `"id"`) || strings.Contains(q, "is_admin") || !strings.Contains(q, `"name"`) {
		t.Fatalf("Guarded must strip guarded columns and the key: %s", q)
	}

	r.Fillable = []string{"name", "id", "is_admin"}
	mock.reset()
	_ = r.Update(ctx, 1, map[string]any{"id": 2, "name": "y", "is_admin": true})
	if q := insertCols(); strings.Contains(q, `SET "id"`) || strings.Contains(q, "is_admin") {
		t.Fatalf("primary key and Guarded override Fillable: %s", q)
	}

	r.Fillable = nil
	r.Guarded = []string{"*"}
	r.PrimaryKey = ""
	mock.reset()
	if err := r.Update(ctx, 1, map[string]any{"name": "y"}); err == nil {
		t.Fatal(`Guarded "*" leaves nothing to update and must fail`)
	}
}

// Finding 14: the migrator splits scripts safely and serialises concurrent migrators.
func TestSplitSQLRespectsLiteralsCommentsAndBodies(t *testing.T) {
	cases := []struct {
		name string
		d    db.Dialect
		in   string
		want []string
	}{
		{"literal", db.DialectSQLite, "CREATE TABLE s (v TEXT); INSERT INTO s VALUES ('a;b', 'it''s;')", []string{"CREATE TABLE s (v TEXT)", "INSERT INTO s VALUES ('a;b', 'it''s;')"}},
		{"comments", db.DialectSQLite, "-- a; b\nSELECT 1; /* x; y */ SELECT 2;\n-- trailing; only\n", []string{"-- a; b\nSELECT 1", "/* x; y */ SELECT 2"}},
		{"quoted idents", db.DialectSQLite, `SELECT "a;b" FROM t; SELECT 2`, []string{`SELECT "a;b" FROM t`, "SELECT 2"}},
		{"sqlite trigger", db.DialectSQLite, "CREATE TRIGGER trg AFTER INSERT ON t BEGIN UPDATE c SET n = n + 1; INSERT INTO log VALUES (CASE WHEN 1 THEN 'x;' ELSE 'y' END); END; SELECT 1",
			[]string{"CREATE TRIGGER trg AFTER INSERT ON t BEGIN UPDATE c SET n = n + 1; INSERT INTO log VALUES (CASE WHEN 1 THEN 'x;' ELSE 'y' END); END", "SELECT 1"}},
		{"plain begin is not a body", db.DialectSQLite, "BEGIN; SELECT 1; END;", []string{"BEGIN", "SELECT 1", "END"}},
		{"pg dollar", db.DialectPostgres, "CREATE FUNCTION f() RETURNS int AS $$ BEGIN RETURN 1; END; $$ LANGUAGE plpgsql; CREATE FUNCTION g() RETURNS text AS $body$ SELECT 'a;$$'; $body$ LANGUAGE sql; SELECT $1",
			[]string{"CREATE FUNCTION f() RETURNS int AS $$ BEGIN RETURN 1; END; $$ LANGUAGE plpgsql", "CREATE FUNCTION g() RETURNS text AS $body$ SELECT 'a;$$'; $body$ LANGUAGE sql", "SELECT $1"}},
		{"pg nested comment and E-string", db.DialectPostgres, "/* a /* b; */ c; */ SELECT E'x\\';y'; SELECT 'x\\'; SELECT 3", []string{"/* a /* b; */ c; */ SELECT E'x\\';y'", "SELECT 'x\\'", "SELECT 3"}},
		{"pg unterminated dollar", db.DialectPostgres, "SELECT $a$ never closed; x", []string{"SELECT $a$ never closed; x"}},
		{"dollar not a tag", db.DialectPostgres, "SELECT $ ; SELECT a$b; SELECT $9x$", []string{"SELECT $", "SELECT a$b", "SELECT $9x$"}},
		{"mysql", db.DialectMySQL, "# c; d\nINSERT INTO `a;b` VALUES ('x\\';y', \"q;\\\"\"); CREATE PROCEDURE p() BEGIN IF 1 THEN SELECT 1; END IF; WHILE 0 DO SELECT 2; END WHILE; CASE 1 WHEN 1 THEN SELECT 3; END CASE; LOOP LEAVE; END LOOP; REPEAT SELECT 4; UNTIL 1 END REPEAT; END; SELECT 5",
			[]string{"# c; d\nINSERT INTO `a;b` VALUES ('x\\';y', \"q;\\\"\")", "CREATE PROCEDURE p() BEGIN IF 1 THEN SELECT 1; END IF; WHILE 0 DO SELECT 2; END WHILE; CASE 1 WHEN 1 THEN SELECT 3; END CASE; LOOP LEAVE; END LOOP; REPEAT SELECT 4; UNTIL 1 END REPEAT; END", "SELECT 5"}},
		{"sqlsrv brackets", db.DialectSQLServer, "SELECT [a;]]b] FROM t; SELECT 2", []string{"SELECT [a;]]b] FROM t", "SELECT 2"}},
		{"unterminated block comment", db.DialectSQLite, "SELECT 1; /* open ; comment", []string{"SELECT 1"}},
		{"unterminated string", db.DialectSQLite, "SELECT 'x;", []string{"SELECT 'x;"}},
		{"line comment at eof", db.DialectSQLite, "SELECT 1 -- tail", []string{"SELECT 1 -- tail"}},
		{"non-ascii and empty", db.DialectSQLite, " ; ;\tSELECT 'é;' AS ü ;", []string{"SELECT 'é;' AS ü"}},
		{"non-pg comments do not nest", db.DialectSQLite, "SELECT 1 /* a /* b */; SELECT 2", []string{"SELECT 1 /* a /* b */", "SELECT 2"}},
		{"dollar at eof", db.DialectPostgres, "SELECT $abc", []string{"SELECT $abc"}},
		{"sqlite comment-like", db.DialectSQLite, "SELECT 1 - -1; SELECT 2 / 1; SELECT 3 # 1", []string{"SELECT 1 - -1", "SELECT 2 / 1", "SELECT 3 # 1"}},
	}
	for _, tc := range cases {
		got := db.SplitSQL(tc.in, tc.d)
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s:\n got %q\nwant %q", tc.name, got, tc.want)
		}
	}
}

func TestMigratorExecutesLiteralSemicolonsIntact(t *testing.T) {
	conn, mock := newMockConn(t, "lynmock_sqlite", "mig_literal")
	store := &migStore{}
	store.attach(mock)
	m := db.NewMigrator(conn, "", db.Migration{Name: "001_seed", UpSQL: "CREATE TABLE s (v TEXT); INSERT INTO s VALUES ('a;b')"})
	if _, err := m.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	if countQueries(mock, "INSERT INTO s VALUES ('a;b')") != 1 {
		t.Fatalf("literal split apart: %+v", mock.recorded())
	}
}

// lockStore emulates the `_lyn_migration_lock` row with unique lock_key semantics.
type lockStore struct {
	mu      sync.Mutex
	owner   string
	expires int64
	held    bool
	inserts int
	steals  int
	renews  int
	failOn  string
}

func (s *lockStore) attach(mock *mockInstance, base func(string, []any) (driver.Result, error)) {
	mock.onExec = func(q string, args []any) (driver.Result, error) {
		if !strings.Contains(q, "_lyn_migration_lock") {
			return base(q, args)
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.failOn != "" && strings.HasPrefix(q, s.failOn) {
			return nil, errors.New("lock store failure")
		}
		switch {
		case strings.HasPrefix(q, "INSERT"):
			s.inserts++
			if s.held {
				return nil, errors.New("UNIQUE constraint failed: _lyn_migration_lock.lock_key")
			}
			// columns sorted: expires_at, lock_key, owner
			s.held, s.expires, s.owner = true, args[0].(int64), args[2].(string)
			return mockResult{rowsAffected: 1}, nil
		case strings.HasPrefix(q, "UPDATE") && strings.Contains(q, `"expires_at" <`):
			// SET expires_at, owner WHERE lock_key = ? AND expires_at < ?
			if s.held && s.expires < args[3].(int64) {
				s.expires, s.owner = args[0].(int64), args[1].(string)
				s.steals++
				return mockResult{rowsAffected: 1}, nil
			}
			return mockResult{rowsAffected: 0}, nil
		case strings.HasPrefix(q, "UPDATE"):
			if s.held && s.owner == args[2].(string) {
				s.expires = args[0].(int64)
				s.renews++
			}
			return mockResult{rowsAffected: 1}, nil
		case strings.HasPrefix(q, "DELETE"):
			if s.held && s.owner == args[1].(string) {
				s.held = false
			}
			return mockResult{rowsAffected: 1}, nil
		}
		return mockResult{rowsAffected: 1}, nil
	}
}

func TestMigratorLockSerialisesConcurrentDeploys(t *testing.T) {
	db.SetLockPollForTest(t, 5*time.Millisecond)
	conn, mock := newMockConn(t, "lynmock_sqlite", "mig_lock")
	store := &migStore{}
	store.attach(mock)
	base := mock.onExec
	locks := &lockStore{}
	locks.attach(mock, base)
	ctx := context.Background()

	var inside, maxInside int32
	gate := make(chan struct{})
	var ran int32
	mig := db.Migration{Name: "001_slow", Up: func(context.Context, *db.Connection) error {
		n := atomic.AddInt32(&inside, 1)
		if n > atomic.LoadInt32(&maxInside) {
			atomic.StoreInt32(&maxInside, n)
		}
		atomic.AddInt32(&ran, 1)
		<-gate
		atomic.AddInt32(&inside, -1)
		return nil
	}}
	m1 := db.NewMigrator(conn, "", mig)
	m1.LockTTL = 30 * time.Millisecond // short TTL: the heartbeat must keep the lock alive
	m2 := db.NewMigrator(conn, "", mig)
	m2.LockWait = 2 * time.Second

	var wg sync.WaitGroup
	errs := make([]error, 2)
	wg.Add(1)
	go func() { defer wg.Done(); _, errs[0] = m1.Migrate(ctx) }()
	for atomic.LoadInt32(&ran) == 0 {
		time.Sleep(time.Millisecond)
	}
	wg.Add(1)
	go func() { defer wg.Done(); _, errs[1] = m2.Migrate(ctx) }()
	time.Sleep(120 * time.Millisecond) // > 3 TTLs: m2 must still be waiting thanks to renewals
	close(gate)
	wg.Wait()
	if errs[0] != nil || errs[1] != nil {
		t.Fatalf("migrate errors: %v", errs)
	}
	if ran != 1 || maxInside != 1 {
		t.Fatalf("migration ran %d times (max concurrent %d), want exactly once", ran, maxInside)
	}
	locks.mu.Lock()
	defer locks.mu.Unlock()
	if locks.held || locks.renews == 0 || locks.steals != 0 {
		t.Fatalf("lock state held=%v renews=%d steals=%d", locks.held, locks.renews, locks.steals)
	}
}

func TestMigratorLockTimeoutExpiryAndErrors(t *testing.T) {
	db.SetLockPollForTest(t, 2*time.Millisecond)
	conn, mock := newMockConn(t, "lynmock_sqlite", "mig_lock_err")
	store := &migStore{}
	store.attach(mock)
	base := mock.onExec
	locks := &lockStore{held: true, owner: "other", expires: time.Now().Add(time.Hour).UnixMilli()}
	locks.attach(mock, base)
	ctx := context.Background()

	m := db.NewMigrator(conn, "", db.Migration{Name: "001", UpSQL: "SELECT 1"})
	m.LockWait = -1
	if _, err := m.Migrate(ctx); !errors.Is(err, db.ErrMigrationLocked) {
		t.Fatalf("expected ErrMigrationLocked, got %v", err)
	}
	if _, err := m.Rollback(ctx, 1); !errors.Is(err, db.ErrMigrationLocked) {
		t.Fatalf("expected ErrMigrationLocked on Rollback, got %v", err)
	}
	m.LockWait = 20 * time.Millisecond
	if _, err := m.Migrate(ctx); !errors.Is(err, db.ErrMigrationLocked) {
		t.Fatalf("expected ErrMigrationLocked after waiting, got %v", err)
	}
	m.LockWait = time.Hour
	cctx, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	if _, err := m.Migrate(cctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected ctx error while waiting, got %v", err)
	}

	// An expired lock (crashed deploy) is taken over.
	locks.mu.Lock()
	locks.expires = time.Now().Add(-time.Second).UnixMilli()
	locks.mu.Unlock()
	if ran, err := m.Migrate(ctx); err != nil || len(ran) != 1 || locks.steals != 1 {
		t.Fatalf("expired lock not taken over: ran=%v err=%v steals=%d", ran, err, locks.steals)
	}

	// Lock table / takeover failures surface.
	locks.held = true
	locks.failOn = "UPDATE"
	if _, err := m.Migrate(ctx); err == nil || !strings.Contains(err.Error(), "lock store failure") {
		t.Fatalf("expected takeover error, got %v", err)
	}
	locks.failOn = "CREATE"
	if _, err := m.Migrate(ctx); err == nil {
		t.Fatal("expected lock table error")
	}
	locks.failOn = ""

	// DisableLock bypasses the lock entirely; LockWait 0 uses the default.
	m.DisableLock = true
	if _, err := m.Rollback(ctx, 1); err != nil {
		t.Fatalf("DisableLock rollback: %v", err)
	}
	m.DisableLock = false
	locks.held = false
	m.LockWait = 0
	m.LockTTL = 0
	if _, err := m.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
}

// BigInteger maps to BIGINT (INTEGER on SQLite).
func TestBigIntegerColumn(t *testing.T) {
	for drv, want := range map[string]string{"lynmock_sqlite": `"n" INTEGER NOT NULL`, "lynmock_postgres": `"n" BIGINT NOT NULL`} {
		conn, mock := newMockConn(t, drv, "bigint_"+drv)
		if err := conn.CreateTable(context.Background(), "t", func(b *db.TableBlueprint) { b.BigInteger("n") }); err != nil {
			t.Fatal(err)
		}
		if rec := mock.recorded(); len(rec) == 0 || !strings.Contains(rec[len(rec)-1].Query, want) {
			t.Fatalf("%s: %+v", drv, rec)
		}
	}
}

var _ = sql.ErrNoRows
