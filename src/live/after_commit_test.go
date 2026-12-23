package live

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/lynjsx/lyn-go/src/db"
)

// Regression (ported from Lyn PHP's CI fixes): a write to a watched table inside a transaction published
// its notification at once, before COMMIT, and also when the transaction was rolled back. It now goes out
// once, after the outermost COMMIT, for transactions Lyn began with BEGIN, with its own BEGIN IMMEDIATE
// (SQLite) and through nested savepoints.
func TestWatchedTableWritesPublishAfterCommit(t *testing.T) {
	ctx := context.Background()
	conn, _ := newTestDB(t)
	t.Cleanup(func() { db.SetWriteHook(nil) })
	m := NewManager()
	m.Watch("orders")
	published := func() int64 { return m.publishedCount.Load() }

	for _, opts := range []db.TxOptions{{}, {Immediate: true}} {
		before := published()
		err := conn.TransactionWithOptions(ctx, opts, func(tx context.Context) error {
			if _, err := conn.Table("orders").Insert(tx, map[string]any{"total": 1}); err != nil {
				return err
			}
			return conn.Transaction(tx, func(sp context.Context) error {
				if _, err := conn.Table("orders").Insert(sp, map[string]any{"total": 2}); err != nil {
					return err
				}
				if n := published() - before; n != 0 {
					t.Errorf("immediate=%v: published %d inside the transaction, want 0", opts.Immediate, n)
				}
				return nil
			})
		})
		if err != nil {
			t.Fatal(err)
		}
		if n := published() - before; n != 2 {
			t.Fatalf("immediate=%v: published %d after COMMIT, want 2 (once per write)", opts.Immediate, n)
		}

		before = published()
		_ = conn.TransactionWithOptions(ctx, opts, func(tx context.Context) error {
			_, _ = conn.Table("orders").Insert(tx, map[string]any{"total": 3})
			return errors.New("roll back")
		})
		if n := published() - before; n != 0 {
			t.Fatalf("immediate=%v: published %d after ROLLBACK, want 0", opts.Immediate, n)
		}

		// A savepoint rolled back inside a committed transaction drops only its own writes
		before = published()
		_ = conn.TransactionWithOptions(ctx, opts, func(tx context.Context) error {
			_, _ = conn.Table("orders").Insert(tx, map[string]any{"total": 4})
			_ = conn.Transaction(tx, func(sp context.Context) error {
				_, _ = conn.Table("orders").Insert(sp, map[string]any{"total": 5})
				return errors.New("undo the savepoint")
			})
			return nil
		})
		if n := published() - before; n != 1 {
			t.Fatalf("immediate=%v: published %d with a rolled-back savepoint, want 1", opts.Immediate, n)
		}
	}

	// Outside a transaction: at once
	before := published()
	if _, err := conn.Table("orders").Insert(ctx, map[string]any{"total": 6}); err != nil {
		t.Fatal(err)
	}
	if n := published() - before; n != 1 {
		t.Fatalf("published %d for a write outside a transaction, want 1", n)
	}
}

// Regression: DatabaseTransport remembered its CREATE TABLE even when it ran inside a transaction that
// was then rolled back (SQLite and PostgreSQL DDL is transactional), so later publishes hit a missing table.
func TestDatabaseTransportEnsuresTableAgainAfterRollback(t *testing.T) {
	ctx := context.Background()
	conn, st := newTestDB(t)
	var mu sync.Mutex
	creates := 0
	st.failExec = func(q string) error {
		if strings.HasPrefix(q, "CREATE TABLE") && strings.Contains(q, EventsTable) {
			mu.Lock()
			creates++
			mu.Unlock()
		}
		return nil
	}
	createCount := func() int {
		mu.Lock()
		defer mu.Unlock()
		return creates
	}
	tr := NewDatabaseTransport(conn)

	_ = conn.Transaction(ctx, func(tx context.Context) error {
		if _, err := tr.Publish(tx, "orders", "change", nil); err != nil {
			t.Fatal(err)
		}
		return errors.New("roll back")
	})
	st.mu.Lock()
	st.made = false
	st.mu.Unlock()
	if createCount() != 1 {
		t.Fatalf("CREATE TABLE ran %d times inside the transaction, want 1", createCount())
	}
	if _, err := tr.Publish(ctx, "orders", "change", nil); err != nil {
		t.Fatal(err)
	}
	if createCount() != 2 {
		t.Fatalf("the rolled-back CREATE TABLE was remembered: %d CREATEs, want 2", createCount())
	}
	if _, err := tr.Publish(ctx, "orders", "change", nil); err != nil {
		t.Fatal(err)
	}
	if createCount() != 2 {
		t.Fatalf("a committed CREATE TABLE was not remembered: %d CREATEs, want 2", createCount())
	}
}

// Regression (the Go analogue of Lyn PHP's APCu cursor cache outliving Live::reset()): the cached cursor
// outlived a transport change, so a transport without its own cursor reported the old event store's.
func TestUseTransportDropsTheOldTransportsCursor(t *testing.T) {
	ctx := context.Background()
	m := NewManager()
	last := int64(0)
	for i := 0; i < 3; i++ {
		id, err := m.Publish(ctx, "orders", i)
		if err != nil {
			t.Fatal(err)
		}
		last = id
	}
	if cur := m.LatestCursor(ctx); cur != last {
		t.Fatalf("cursor = %d, want %d", cur, last)
	}
	tr := m.transport
	m.UseTransport(tr) // the same transport: the cursor stays
	if cur := m.LatestCursor(ctx); cur != last {
		t.Fatalf("cursor after re-selecting the same transport = %d, want %d", cur, last)
	}
	m.UseTransport(&errTransport{})
	if cur := m.LatestCursor(ctx); cur != 0 {
		t.Fatalf("cursor after a transport change = %d, want 0", cur)
	}
	if got := m.Stats()["cursor"]; got != int64(0) {
		t.Fatalf("Stats cursor after a transport change = %v, want 0", got)
	}

	m.UseMemory()
	if _, err := m.Publish(ctx, "orders", 1); err != nil {
		t.Fatal(err)
	}
	m.Reset()
	if n := m.lastCursor.Load(); n != 0 || m.transport.(*MemoryTransport).events != nil {
		t.Fatalf("after Reset: cursor %d, %v", n, m.transport)
	}
}
