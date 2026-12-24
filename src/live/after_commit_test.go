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

// A transaction with thousands of writes tells the first 1,000, then each channel once, without a payload; the
// next transaction, and writes outside one, tell each again.
func TestManyWritesInOneTransaction(t *testing.T) {
	ctx := context.Background()
	conn, _ := newTestDB(t)
	t.Cleanup(func() { db.SetWriteHook(nil) })
	m := NewManager()
	m.Watch("orders")
	m.Watch("items", func(db.WriteEvent) []string { return []string{"items", "shop"} })
	write := func(ctx context.Context, orders, items int) error {
		for table, n := range map[string]int{"orders": orders, "items": items} {
			for range n {
				if _, err := conn.Table(table).Insert(ctx, map[string]any{"total": 1}); err != nil {
					return err
				}
			}
		}
		return nil
	}
	told := func(orders, items int) int64 {
		t.Helper()
		before := m.publishedCount.Load()
		if err := conn.Transaction(ctx, func(tx context.Context) error { return write(tx, orders, items) }); err != nil {
			t.Fatal(err)
		}
		return m.publishedCount.Load() - before
	}
	if n := told(1000, 0); n != 1000 {
		t.Errorf("1,000 writes: %d events", n)
	}
	if n := told(3000, 0); n != 1001 {
		t.Errorf("3,000 writes: %d events", n)
	}
	events, _, err := m.transport.EventsSince(ctx, []string{"orders"}, m.LatestCursor(ctx)-1)
	if err != nil || len(events) != 1 || events[0].Payload != nil {
		t.Errorf("the last one is %v (%v)", events, err)
	}
	before := m.publishedCount.Load()
	if err := write(ctx, 1200, 0); err != nil {
		t.Fatal(err)
	}
	if n := m.publishedCount.Load() - before; n != 1200 {
		t.Errorf("1,200 writes outside a transaction: %d events", n)
	}
	if n := told(1100, 600); n != 1003 { // (each of the three channels once behind the limit)
		t.Errorf("two tables: %d events", n)
	}
}
