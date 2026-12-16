package db_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/lynjsx/lyn-go/src/db"
)

// Regression (ported from Lyn PHP's CI fixes): work that must wait for COMMIT has to see every
// transaction Lyn opened, including the BEGIN IMMEDIATE it issues itself on SQLite and nested
// savepoints. AfterCommit runs after the outermost COMMIT and never after a rollback.
func TestAfterCommitWaitsForTheOutermostCommit(t *testing.T) {
	ctx := context.Background()
	conn, mock := newMockConn(t, "lynmock_sqlite", "after_commit_test")
	if conn.Dialect != db.DialectSQLite {
		t.Fatalf("dialect = %s, want sqlite", conn.Dialect)
	}
	var mu sync.Mutex
	var ran []string
	record := func(name string) func(context.Context) {
		return func(cbCtx context.Context) {
			if conn.InTransaction(cbCtx) {
				t.Errorf("%s: callback ran with a transaction context", name)
			}
			mu.Lock()
			ran = append(ran, name)
			mu.Unlock()
		}
	}
	take := func() []string {
		mu.Lock()
		defer mu.Unlock()
		out := ran
		ran = nil
		return out
	}
	same := func(label string, got []string, want ...string) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("%s: ran %v, want %v", label, got, want)
		}
		for i := range got {
			if got[i] != want[i] {
				t.Fatalf("%s: ran %v, want %v", label, got, want)
			}
		}
	}

	// Outside a transaction: at once
	conn.AfterCommit(ctx, record("now"))
	conn.AfterCommit(ctx, nil) // ignored
	same("no transaction", take(), "now")

	for _, opts := range []db.TxOptions{{}, {Immediate: true}} {
		label := "BEGIN"
		if opts.Immediate {
			label = "BEGIN IMMEDIATE"
		}
		// Committed: after the COMMIT, in order, including what a released savepoint registered
		err := conn.TransactionWithOptions(ctx, opts, func(tx context.Context) error {
			if !conn.InTransaction(tx) {
				t.Fatalf("%s: InTransaction = false inside the transaction", label)
			}
			conn.AfterCommit(tx, record("outer"))
			if err := conn.Transaction(tx, func(sp context.Context) error {
				conn.AfterCommit(sp, record("released savepoint"))
				return nil
			}); err != nil {
				return err
			}
			_ = conn.Transaction(tx, func(sp context.Context) error {
				conn.AfterCommit(sp, record("rolled-back savepoint"))
				return errors.New("undo the savepoint")
			})
			if got := take(); len(got) != 0 {
				t.Fatalf("%s: ran before COMMIT: %v", label, got)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		same(label+" committed", take(), "outer", "released savepoint")

		// Rolled back: never
		_ = conn.TransactionWithOptions(ctx, opts, func(tx context.Context) error {
			conn.AfterCommit(tx, record("rolled back"))
			_ = conn.Transaction(tx, func(sp context.Context) error {
				conn.AfterCommit(sp, record("savepoint of a rolled-back transaction"))
				return nil
			})
			return errors.New("roll back")
		})
		same(label+" rolled back", take())
	}

	// A failed COMMIT drops the callbacks too
	mock.onCommit = func() error { return errors.New("commit failed") }
	if err := conn.Transaction(ctx, func(tx context.Context) error {
		conn.AfterCommit(tx, record("failed commit"))
		return nil
	}); err == nil {
		t.Fatal("expected the COMMIT error")
	}
	mock.onCommit = nil
	same("failed COMMIT", take())

	// A transaction of another connection is not this connection's: at once
	other, _ := newMockConn(t, "lynmock_sqlite", "after_commit_other")
	_ = other.Transaction(ctx, func(tx context.Context) error {
		conn.AfterCommit(tx, record("other connection's transaction"))
		return nil
	})
	same("other connection", take(), "other connection's transaction")
}

// Regression: Live's table notifications come from the write hook, which reported writes inside a
// transaction straight away, before COMMIT (and even when the transaction was rolled back).
func TestWriteHookWaitsForCommit(t *testing.T) {
	ctx := context.Background()
	conn, _ := newMockConn(t, "lynmock_sqlite", "write_hook_commit_test")
	var mu sync.Mutex
	var writes []string
	db.SetWriteHook(func(_ context.Context, ev db.WriteEvent) {
		mu.Lock()
		writes = append(writes, ev.Action+" "+ev.Table)
		mu.Unlock()
	})
	t.Cleanup(func() { db.SetWriteHook(nil) })
	count := func() int {
		mu.Lock()
		defer mu.Unlock()
		return len(writes)
	}

	for _, opts := range []db.TxOptions{{}, {Immediate: true}} {
		before := count()
		err := conn.TransactionWithOptions(ctx, opts, func(tx context.Context) error {
			if _, err := conn.Table("orders").Insert(tx, map[string]any{"total": 1}); err != nil {
				return err
			}
			return conn.Transaction(tx, func(sp context.Context) error {
				_, err := conn.Table("orders").WhereEq("id", 1).Update(sp, map[string]any{"total": 2})
				if n := count(); n != before {
					t.Errorf("immediate=%v: %d write events before COMMIT", opts.Immediate, n-before)
				}
				return err
			})
		})
		if err != nil {
			t.Fatal(err)
		}
		if n := count() - before; n != 2 {
			t.Fatalf("immediate=%v: %d write events after COMMIT, want 2", opts.Immediate, n)
		}

		before = count()
		_ = conn.TransactionWithOptions(ctx, opts, func(tx context.Context) error {
			_, _ = conn.Table("orders").Insert(tx, map[string]any{"total": 3})
			return errors.New("roll back")
		})
		if n := count() - before; n != 0 {
			t.Fatalf("immediate=%v: %d write events after ROLLBACK, want 0", opts.Immediate, n)
		}
	}

	// Outside a transaction: at once
	before := count()
	if _, err := conn.Table("orders").Insert(ctx, map[string]any{"total": 4}); err != nil {
		t.Fatal(err)
	}
	if n := count() - before; n != 1 {
		t.Fatalf("%d write events for a write outside a transaction, want 1", n)
	}
}
