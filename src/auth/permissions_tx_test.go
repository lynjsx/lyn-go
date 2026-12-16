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
	rbacSQLMu.Lock()
	rbacSQLReg[dsn] = newRbacMockDB()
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
		t.Fatalf("a committed CREATE TABLE was not remembered: %d CREATEs, want 2", count())
	}
}
