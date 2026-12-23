package auth_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/lynjsx/lyn-go/src/auth"
	"github.com/lynjsx/lyn-go/src/db"
)

// Regression (ported from Lyn PHP's CI fixes): EnsureTables remembered its CREATE TABLEs even when they
// ran inside a transaction that was then rolled back (SQLite and PostgreSQL DDL is transactional).
func TestEnsureTablesAgainAfterRollback(t *testing.T) {
	rbacSQLOnce.Do(func() {
		sql.Register("lynrbac_sqlite", &rbacSQLDriver{})
	})
	dsn := fmt.Sprintf("rbac_dsn_%d", atomic.AddInt64(&rbacSQLSeq, 1))
	mock := newRbacMockDB()
	rbacSQLMu.Lock()
	rbacSQLReg[dsn] = mock
	rbacSQLMu.Unlock()
	t.Cleanup(func() {
		rbacSQLMu.Lock()
		delete(rbacSQLReg, dsn)
		rbacSQLMu.Unlock()
	})
	conn, err := db.Connect("lynrbac_sqlite", dsn, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.DB.Close() })
	var mu sync.Mutex
	creates := 0
	remove := conn.AddQueryHook(func(e db.QueryLogEntry) {
		if strings.Contains(e.SQL, "CREATE TABLE") && strings.Contains(e.SQL, `"`+auth.TableRoles+`"`) {
			mu.Lock()
			creates++
			mu.Unlock()
		}
	})
	t.Cleanup(remove)
	count := func() int {
		mu.Lock()
		defer mu.Unlock()
		return creates
	}

	ctx := context.Background()
	pm := auth.NewPermissionManager(auth.NewManager(nil))
	pm.SetDB(conn)
	_ = conn.Transaction(ctx, func(tx context.Context) error {
		if err := pm.EnsureTables(tx); err != nil {
			t.Fatal(err)
		}
		return errors.New("roll back")
	})
	noTables := func() {
		mock.mu.Lock()
		mock.tables = map[string]bool{}
		mock.mu.Unlock()
	}
	noTables() // (the mock doesn't take back what a transaction made)
	if count() != 1 {
		t.Fatalf("CREATE TABLE %s ran %d times inside the transaction, want 1", auth.TableRoles, count())
	}
	if err := pm.EnsureTables(ctx); err != nil {
		t.Fatal(err)
	}
	if count() != 2 {
		t.Fatalf("the rolled-back CREATE TABLE was remembered: %d CREATEs, want 2", count())
	}
	if err := pm.EnsureTables(ctx); err != nil {
		t.Fatal(err)
	}
	if count() != 2 {
		t.Fatalf("tables that are there are made again: %d CREATEs, want 2", count())
	}
	// the database's file was replaced by a new one while the server runs
	noTables()
	if _, err := pm.CreateRole(ctx, "Editor", "", "", nil); err != nil || count() != 3 {
		t.Fatalf("a role in a new database: %v, %d CREATEs, want 3", err, count())
	}
}

// newRbacConn is a connection to a new mock database.
func newRbacConn(t *testing.T) (*rbacMockDB, *db.Connection) {
	t.Helper()
	rbacSQLOnce.Do(func() { sql.Register("lynrbac_sqlite", &rbacSQLDriver{}) })
	dsn := fmt.Sprintf("rbac_dsn_%d", atomic.AddInt64(&rbacSQLSeq, 1))
	mock := newRbacMockDB()
	rbacSQLMu.Lock()
	rbacSQLReg[dsn] = mock
	rbacSQLMu.Unlock()
	conn, err := db.Connect("lynrbac_sqlite", dsn, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = conn.DB.Close()
		rbacSQLMu.Lock()
		delete(rbacSQLReg, dsn)
		rbacSQLMu.Unlock()
	})
	return mock, conn
}
