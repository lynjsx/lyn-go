package integration

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"sync/atomic"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"
	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/lynjsx/lyn-go/src/db"
)

// engine is one real database server the suite runs against.
type engine struct {
	name   string // subtest name
	driver string // database/sql driver name (also drives lyn's dialect detection)
	dsn    string
}

// engines returns the configured servers; each test runs once per engine and skips when none is set.
func engines(t *testing.T) []engine {
	t.Helper()
	var out []engine
	if dsn := os.Getenv("LYN_TEST_POSTGRES_DSN"); dsn != "" {
		out = append(out, engine{name: "postgres", driver: "pgx", dsn: dsn})
	}
	if dsn := os.Getenv("LYN_TEST_MYSQL_DSN"); dsn != "" {
		out = append(out, engine{name: "mysql", driver: "mysql", dsn: dsn})
	}
	if len(out) == 0 {
		t.Skip("set LYN_TEST_POSTGRES_DSN and/or LYN_TEST_MYSQL_DSN to run the real-database integration tests")
	}
	return out
}

// forEachEngine runs fn as a subtest per configured engine.
func forEachEngine(t *testing.T, fn func(t *testing.T, e engine)) {
	for _, e := range engines(t) {
		t.Run(e.name, func(t *testing.T) { fn(t, e) })
	}
}

var connSeq atomic.Int64

// open returns a new *sql.DB pool (as a separate process would have) wrapped in a lyn Connection.
func (e engine) open(t *testing.T) *db.Connection {
	t.Helper()
	sqlDB, err := sql.Open(e.driver, e.dsn)
	if err != nil {
		t.Fatalf("open %s: %v", e.name, err)
	}
	sqlDB.SetMaxOpenConns(8)
	sqlDB.SetConnMaxLifetime(time.Minute)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := sqlDB.PingContext(ctx); err != nil {
		_ = sqlDB.Close()
		t.Fatalf("ping %s (%s): %v", e.name, e.driver, err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	conn := db.RegisterDB(e.driver, sqlDB, fmt.Sprintf("it_%s_%d", e.name, connSeq.Add(1)))
	if want := map[string]db.Dialect{"postgres": db.DialectPostgres, "mysql": db.DialectMySQL}[e.name]; conn.Dialect != want {
		t.Fatalf("driver %q detected as dialect %q, want %q", e.driver, conn.Dialect, want)
	}
	return conn
}

// openN opens n independent pools.
func (e engine) openN(t *testing.T, n int) []*db.Connection {
	out := make([]*db.Connection, n)
	for i := range out {
		out[i] = e.open(t)
	}
	return out
}

// reset drops the framework tables (and any test tables) so each test starts from an empty schema.
func reset(t *testing.T, conn *db.Connection, tables ...string) {
	t.Helper()
	all := append([]string{"_lyn_jobs", "_lyn_failed_jobs", "_lyn_workflow_runs", "_lyn_migrations", "_lyn_migration_lock"}, tables...)
	for _, tbl := range all {
		if err := conn.DropTableIfExists(context.Background(), tbl); err != nil {
			t.Fatalf("drop %s: %v", tbl, err)
		}
	}
}

func ctxT(t *testing.T, d time.Duration) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	t.Cleanup(cancel)
	return ctx
}

// waitFor polls cond until it is true or the timeout elapses.
func waitFor(t *testing.T, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out after %s waiting for %s", timeout, what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func countRows(t *testing.T, conn *db.Connection, table string) int64 {
	t.Helper()
	n, err := conn.Table(table).Count(context.Background())
	if err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}
