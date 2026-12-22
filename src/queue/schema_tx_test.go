package queue_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/src/db"
	"github.com/lynjsx/lyn-go/src/queue"
)

// Regression (ported from Lyn PHP's CI fixes): the driver remembered its CREATE TABLEs even when they
// ran inside a caller's transaction (BEGIN, or Lyn's own BEGIN IMMEDIATE on SQLite) that was then rolled
// back. SQLite and PostgreSQL DDL is transactional, so later pushes hit missing tables.
func TestDatabaseDriverEnsuresTablesAgainAfterRollback(t *testing.T) {
	for _, opts := range []db.TxOptions{{}, {Immediate: true}} {
		ctx := context.Background()
		conn, st := openQueueStubConn(t, "schema_tx_"+map[bool]string{false: "begin", true: "immediate"}[opts.Immediate])
		drv := queue.NewDatabaseDriver(conn)
		creates := func() int {
			n := 0
			for _, s := range st.statements() {
				if strings.Contains(s, "CREATE TABLE") && strings.Contains(s, "_lyn_jobs") && !strings.Contains(s, "_lyn_failed_jobs") {
					n++
				}
			}
			return n
		}
		env := func(id string) queue.Envelope {
			return queue.Envelope{ID: id, Name: "j", Queue: "default", AvailableAt: time.Now(), CreatedAt: time.Now()}
		}

		_ = conn.TransactionWithOptions(ctx, opts, func(tx context.Context) error {
			if err := drv.Push(tx, env("a")); err != nil {
				t.Fatal(err)
			}
			// Nested: still inside the outer transaction
			_ = conn.Transaction(tx, func(sp context.Context) error {
				return drv.Push(sp, env("b"))
			})
			return errors.New("roll back")
		})
		inTx := creates()
		if inTx < 1 {
			t.Fatalf("immediate=%v: no CREATE TABLE inside the transaction", opts.Immediate)
		}
		if err := drv.Push(ctx, env("c")); err != nil {
			t.Fatal(err)
		}
		if creates() != inTx+1 {
			t.Fatalf("immediate=%v: the rolled-back CREATE TABLE was remembered (%d CREATEs, want %d)", opts.Immediate, creates(), inTx+1)
		}
		if err := drv.Push(ctx, env("d")); err != nil {
			t.Fatal(err)
		}
		if creates() != inTx+1 {
			t.Fatalf("immediate=%v: a committed CREATE TABLE was not remembered", opts.Immediate)
		}
	}
}

// A look at the queue makes no tables, but inside the app's transaction it does as every other call: on PostgreSQL a
// query of a table that isn't there would end that transaction.
func TestLookingAtTheQueueInATransaction(t *testing.T) {
	conn, st := openQueueStubConn(t, "look_tx")
	made := func() bool { return strings.Contains(strings.Join(st.statements(), "\n"), "CREATE TABLE") }
	look := func(ctx context.Context) {
		t.Helper()
		drv := queue.NewDatabaseDriver(conn)
		if _, err := drv.Pending(ctx); err != nil {
			t.Error(err)
		}
		if _, err := drv.Failed(ctx); err != nil {
			t.Error(err)
		}
	}
	if look(context.Background()); made() {
		t.Errorf("a look made tables: %q", st.statements())
	}
	if err := conn.Transaction(context.Background(), func(tx context.Context) error { look(tx); return nil }); err != nil || !made() {
		t.Errorf("in a transaction: %v %q", err, st.statements())
	}
}
