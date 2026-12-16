package integration

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/src/db"
	"github.com/lynjsx/lyn-go/src/queue"
	"github.com/lynjsx/lyn-go/src/workflow"
)

// TestDialectSchemaAndQueries exercises the SQL the framework generates on each engine: CREATE TABLE for
// every column kind, quoted identifiers, numbered/positional placeholders, the three Upsert forms,
// LockForUpdate, nested SAVEPOINT transactions and value round-trips.
func TestDialectSchemaAndQueries(t *testing.T) {
	forEachEngine(t, func(t *testing.T, e engine) {
		conn := e.open(t)
		reset(t, conn, "it_kinds")
		ctx := ctxT(t, time.Minute)

		create := func() error {
			return conn.CreateTable(ctx, "it_kinds", func(t *db.TableBlueprint) {
				t.ID()
				t.String("code", 32).SetUnique()
				t.String("label")
				t.Text("body").SetNullable()
				t.Integer("qty").SetDefault("0")
				t.BigInteger("big")
				t.Float("ratio").SetNullable()
				t.Boolean("flag").SetDefault("false")
				t.Timestamps()
				t.Index("label")
			})
		}
		if err := create(); err != nil {
			t.Fatalf("create table: %v", err)
		}
		if err := create(); err != nil { // IF NOT EXISTS (table and index) must be idempotent
			t.Fatalf("re-create table: %v", err)
		}
		if tables, err := conn.Tables(ctx); err != nil || !slices.Contains(tables, "it_kinds") {
			t.Fatalf("Tables() = %v, %v", tables, err)
		}

		tbl := conn.Table("it_kinds")
		if _, err := tbl.Insert(ctx, map[string]any{"code": "a", "label": "x", "body": "it's \"quoted\"", "qty": 2, "big": int64(1) << 40, "ratio": 0.5, "flag": true}); err != nil {
			t.Fatalf("insert: %v", err)
		}
		if _, err := tbl.Insert(ctx, map[string]any{"code": "a", "label": "dup", "big": 1}); err == nil {
			t.Fatal("unique constraint not enforced")
		}
		// Upsert: update all non-conflict columns, explicit columns, and DO NOTHING.
		if _, err := tbl.Upsert(ctx, map[string]any{"code": "a", "label": "y", "qty": 3, "big": 5}, []string{"code"}, nil); err != nil {
			t.Fatalf("upsert all: %v", err)
		}
		if _, err := tbl.Upsert(ctx, map[string]any{"code": "a", "label": "ignored", "qty": 9, "big": 6}, []string{"code"}, []string{"qty"}); err != nil {
			t.Fatalf("upsert cols: %v", err)
		}
		if _, err := tbl.Upsert(ctx, map[string]any{"code": "a", "label": "nothing", "qty": 100, "big": 7}, []string{"code"}, []string{}); err != nil {
			t.Fatalf("upsert do-nothing: %v", err)
		}
		if _, err := tbl.Upsert(ctx, map[string]any{"code": "b", "label": "new", "qty": 1, "big": 8}, []string{"code"}, nil); err != nil {
			t.Fatalf("upsert insert: %v", err)
		}
		row, err := tbl.WhereEq("code", "a").First(ctx)
		if err != nil || row == nil {
			t.Fatalf("first: %v, %v", row, err)
		}
		if row["label"] != "y" || fmt.Sprint(row["qty"]) != "9" || fmt.Sprint(row["big"]) != "5" || row["body"] != "it's \"quoted\"" {
			t.Fatalf("after upserts row = %v", row)
		}
		if _, ok := row["qty"].(int64); !ok {
			t.Errorf("INTEGER column scanned as %T, want int64", row["qty"])
		}
		n, err := tbl.WhereIn("code", []any{"a", "b", "zz"}).Where("qty", ">=", 1).Count(ctx)
		if err != nil || n != 2 {
			t.Fatalf("count = %d, %v", n, err)
		}

		// LockForUpdate + nested savepoints: the inner rollback keeps the outer write.
		errInner := errors.New("inner")
		err = conn.Transaction(ctx, func(tx context.Context) error {
			locked, err := conn.Table("it_kinds").WhereEq("code", "a").LockForUpdate().First(tx)
			if err != nil || locked == nil {
				return fmt.Errorf("lock for update: %v, %v", locked, err)
			}
			if _, err := conn.Table("it_kinds").WhereEq("code", "a").Update(tx, map[string]any{"qty": 10}); err != nil {
				return err
			}
			if err := conn.Transaction(tx, func(tx2 context.Context) error {
				if _, err := conn.Table("it_kinds").WhereEq("code", "b").Update(tx2, map[string]any{"qty": 99}); err != nil {
					return err
				}
				return errInner
			}); !errors.Is(err, errInner) {
				return fmt.Errorf("savepoint: %v", err)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("transaction: %v", err)
		}
		rows, err := conn.Table("it_kinds").OrderBy("code", "ASC").Get(ctx)
		if err != nil || len(rows) != 2 || fmt.Sprint(rows[0]["qty"]) != "10" || fmt.Sprint(rows[1]["qty"]) != "1" {
			t.Fatalf("after savepoint rollback rows = %v, %v", rows, err)
		}
		if _, err := conn.Table("it_kinds").WhereEq("code", "b").Delete(ctx); err != nil {
			t.Fatal(err)
		}
	})
}

// TestQueueAndWorkflowSchemaUpgrade creates the pre-v0.8 `_lyn_jobs`, `_lyn_failed_jobs` and
// `_lyn_workflow_runs` layouts (no reservation/lease columns, empty-string unique keys) and checks that the drivers
// upgrade them in place on each engine and that every envelope field round-trips.
func TestQueueAndWorkflowSchemaUpgrade(t *testing.T) {
	forEachEngine(t, func(t *testing.T, e engine) {
		conn := e.open(t)
		reset(t, conn)
		ctx := ctxT(t, time.Minute)
		mustCreate := func(name string, build func(*db.TableBlueprint)) {
			if err := conn.CreateTable(ctx, name, build); err != nil {
				t.Fatalf("legacy %s: %v", name, err)
			}
		}
		mustCreate("_lyn_jobs", func(t *db.TableBlueprint) {
			t.String("id").SetUnique()
			t.String("name")
			t.String("queue")
			t.Text("payload")
			t.String("overflow_key").SetNullable()
			t.Integer("priority").SetDefault("0")
			t.String("unique_key").SetNullable()
			t.Integer("attempts")
			t.Integer("max_tries")
			t.Integer("available_at")
			t.Integer("created_at")
		})
		mustCreate("_lyn_failed_jobs", func(t *db.TableBlueprint) {
			t.String("id").SetUnique()
			t.String("name")
			t.String("queue")
			t.Text("payload")
			t.String("overflow_key").SetNullable()
			t.Text("error")
			t.Integer("failed_at")
		})
		mustCreate("_lyn_workflow_runs", func(t *db.TableBlueprint) {
			t.String("id").SetUnique()
			t.String("name")
			t.String("status")
			t.Text("state_json")
			t.Integer("wake_at")
			t.Integer("updated_at")
		})
		past := time.Now().Add(-time.Minute).Unix()
		for _, id := range []string{"legacy-1", "legacy-2"} {
			if _, err := conn.Table("_lyn_jobs").Insert(ctx, map[string]any{"id": id, "name": "it.job", "queue": "default",
				"payload": `{"n":1}`, "priority": 0, "unique_key": "", "attempts": 0, "max_tries": 3, "available_at": past, "created_at": past}); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := conn.Table("_lyn_failed_jobs").Insert(ctx, map[string]any{"id": "old-dead", "name": "it.job", "queue": "default",
			"payload": `{}`, "error": "old", "failed_at": past}); err != nil {
			t.Fatal(err)
		}

		drv := queue.NewDatabaseDriver(conn)
		pending, err := drv.Pending(ctx)
		if err != nil || len(pending) != 2 {
			t.Fatalf("pending after upgrade = %v, %v", pending, err)
		}
		for _, p := range pending {
			if p.UniqueKey != "" || p.ReservedBy != "" {
				t.Errorf("legacy row %+v not normalized", p)
			}
		}
		// The unique index exists now: two jobs with one key cannot coexist.
		now := time.Now().Add(-time.Second)
		env := queue.Envelope{ID: "u1", Name: "it.job", Queue: "q2", Payload: []byte(`{"n":42,"s":"é"}`), Priority: 5,
			UniqueKey: "k", MaxTries: 4, AvailableAt: now, CreatedAt: now}
		if id, err := drv.PushUnique(ctx, env); err != nil || id != "u1" {
			t.Fatalf("push unique = %q, %v", id, err)
		}
		dup := env
		dup.ID = "u2"
		if _, err := conn.Table("_lyn_jobs").Insert(ctx, map[string]any{"id": "u2", "name": "x", "queue": "q2", "payload": "{}",
			"unique_key": "k", "attempts": 0, "max_tries": 1, "available_at": past, "created_at": past}); err == nil {
			t.Fatal("unique index on (queue, unique_key) missing")
		}
		if id, err := drv.PushUnique(ctx, dup); err != nil || id != "u1" {
			t.Fatalf("dedup push = %q, %v", id, err)
		}
		got, err := drv.Pop(ctx, "q2")
		if err != nil || got == nil {
			t.Fatalf("pop = %v, %v", got, err)
		}
		if got.ID != "u1" || string(got.Payload) != `{"n":42,"s":"é"}` || got.Priority != 5 || got.UniqueKey != "k" ||
			got.MaxTries != 4 || got.AvailableAt.Unix() != now.Unix() || got.CreatedAt.Unix() != now.Unix() {
			t.Fatalf("round-trip envelope = %+v", got)
		}
		got.Attempts = 1
		if err := drv.Fail(ctx, *got, errors.New("final")); err != nil {
			t.Fatal(err)
		}
		if err := drv.RetryFailed(ctx, "old-dead"); err != nil { // legacy dead letter without max_tries
			t.Fatal(err)
		}
		if err := drv.RetryFailed(ctx, "old-dead"); err == nil {
			t.Fatal("retrying a missing failed job should fail")
		}
		failed, err := drv.Failed(ctx)
		if err != nil || len(failed) != 1 || failed[0].ID != "u1" || failed[0].Error != "final" || failed[0].MaxTries != 4 {
			t.Fatalf("failed = %+v, %v", failed, err)
		}
		requeued, err := conn.Table("_lyn_jobs").WhereEq("id", "old-dead").First(ctx)
		if err != nil || requeued == nil || fmt.Sprint(requeued["max_tries"]) != "3" {
			t.Fatalf("legacy dead letter requeued as %v, %v", requeued, err)
		}

		// Workflow journal: lease columns added to the legacy table, then a full run works.
		j := workflow.NewDatabaseJournal(conn)
		eng := workflow.NewEngine(j)
		workflow.RegisterOn(eng, "it.upgrade", func(wf *workflow.Run, in string) error {
			_, err := workflow.Step(wf, "echo", func(context.Context) (string, error) { return in + "!", nil })
			return err
		})
		st, err := eng.Start(ctx, "it.upgrade", "hi")
		if err != nil || st.Status != workflow.StatusCompleted {
			t.Fatalf("workflow on upgraded table = %+v, %v", st, err)
		}
		loaded, err := j.LoadRun(ctx, st.ID)
		if err != nil || string(loaded.Journal["echo"]) != `"hi!"` {
			t.Fatalf("loaded = %+v, %v", loaded, err)
		}
		// SaveRun of unchanged state (MySQL: 0 changed rows) must not insert a duplicate.
		if err := j.SaveRun(ctx, *loaded); err != nil {
			t.Fatal(err)
		}
		if err := j.SaveRun(ctx, *loaded); err != nil {
			t.Fatal(err)
		}
		if n, err := conn.Table("_lyn_workflow_runs").WhereEq("id", st.ID).Count(ctx); err != nil || n != 1 {
			t.Fatalf("run rows = %d, %v", n, err)
		}
	})
}

// TestConcurrentCreateTableWithIndex starts 8 processes' worth of CreateTable (table plus a secondary
// index) at the same moment, as on a first deploy: all succeed and the index exists once. On MySQL this
// uses the information_schema check, since MySQL 8 has no CREATE INDEX IF NOT EXISTS.
func TestConcurrentCreateTableWithIndex(t *testing.T) {
	forEachEngine(t, func(t *testing.T, e engine) {
		pools := e.openN(t, 8)
		reset(t, pools[0], "it_race")
		ctx := ctxT(t, time.Minute)
		start := make(chan struct{})
		errs := make(chan error, len(pools))
		for _, c := range pools {
			go func(c *db.Connection) {
				<-start
				errs <- c.CreateTable(ctx, "it_race", func(t *db.TableBlueprint) {
					t.ID()
					t.String("queue")
					t.Integer("priority")
					t.Index("queue", "priority")
				})
			}(c)
		}
		close(start)
		for range pools {
			if err := <-errs; err != nil {
				t.Errorf("concurrent CreateTable: %v", err)
			}
		}
		if _, err := pools[0].Table("it_race").Insert(ctx, map[string]any{"queue": "q", "priority": 1}); err != nil {
			t.Fatalf("insert: %v", err)
		}
	})
}
