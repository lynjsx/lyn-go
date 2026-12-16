package integration

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/src/db"
)

// itMigrations returns Go and SQL migrations whose Up/Down bodies count their executions.
func itMigrations(ups, downs *sync.Map, names ...string) []db.Migration {
	bump := func(m *sync.Map, k string) {
		v, _ := m.LoadOrStore(k, new(atomic.Int64))
		v.(*atomic.Int64).Add(1)
	}
	out := make([]db.Migration, 0, len(names))
	for _, n := range names {
		n := n
		out = append(out, db.Migration{
			Name: n,
			Up: func(ctx context.Context, c *db.Connection) error {
				bump(ups, n)
				time.Sleep(50 * time.Millisecond) // widen the race window
				return c.CreateTable(ctx, "it_"+n, func(t *db.TableBlueprint) {
					t.ID()
					t.String("label")
				})
			},
			Down: func(ctx context.Context, c *db.Connection) error {
				bump(downs, n)
				return c.DropTableIfExists(ctx, "it_"+n)
			},
		})
	}
	return out
}

func counter(m *sync.Map, k string) int64 {
	v, ok := m.Load(k)
	if !ok {
		return 0
	}
	return v.(*atomic.Int64).Load()
}

// TestMigrationLockConcurrentMigrators runs 8 migrators (separate pools, fresh database) at once, twice:
// every migration is applied exactly once, in one batch per round, and the lock row is released.
func TestMigrationLockConcurrentMigrators(t *testing.T) {
	forEachEngine(t, func(t *testing.T, e engine) {
		conns := e.openN(t, workers)
		reset(t, conns[0], "it_m001", "it_m002", "it_m003", "it_m004", "it_m005_sql")
		ctx := ctxT(t, 2*time.Minute)
		var ups, downs sync.Map

		round := func(names ...string) [][]string {
			results := make([][]string, workers)
			var wg sync.WaitGroup
			for i, c := range conns {
				wg.Add(1)
				go func(i int, c *db.Connection) {
					defer wg.Done()
					m := db.NewMigrator(c, "", itMigrations(&ups, &downs, names...)...)
					if len(names) > 3 {
						m.Migrations = append(m.Migrations, db.Migration{
							Name:    "m005_sql",
							UpSQL:   "CREATE TABLE it_m005_sql (id INT PRIMARY KEY, label VARCHAR(20));\nINSERT INTO it_m005_sql (id, label) VALUES (1, 'a; b');",
							DownSQL: "DROP TABLE it_m005_sql;",
						})
					}
					m.LockWait = time.Minute
					ran, err := m.Migrate(ctx)
					if err != nil {
						t.Errorf("migrator %d: %v", i, err)
					}
					results[i] = ran
				}(i, c)
			}
			wg.Wait()
			return results
		}

		first := round("m001", "m002", "m003")
		assertOneRan(t, first, 3)
		second := round("m001", "m002", "m003", "m004")
		assertOneRan(t, second, 2) // m004 + m005_sql
		for _, n := range []string{"m001", "m002", "m003", "m004"} {
			if got := counter(&ups, n); got != 1 {
				t.Errorf("migration %s Up ran %d times, want 1", n, got)
			}
		}
		if got := countRows(t, conns[0], "it_m005_sql"); got != 1 {
			t.Errorf("SQL migration inserted %d rows, want 1", got)
		}

		m := db.NewMigrator(conns[0], "", itMigrations(&ups, &downs, "m001", "m002", "m003", "m004")...)
		m.Migrations = append(m.Migrations, db.Migration{Name: "m005_sql", DownSQL: "DROP TABLE it_m005_sql;"})
		status, err := m.Status(ctx)
		if err != nil {
			t.Fatal(err)
		}
		wantBatch := map[string]int{"m001": 1, "m002": 1, "m003": 1, "m004": 2, "m005_sql": 2}
		for _, s := range status {
			if !s.Applied || s.Batch != wantBatch[s.Name] {
				t.Errorf("status %+v, want applied batch %d", s, wantBatch[s.Name])
			}
		}
		if got := countRows(t, conns[0], "_lyn_migration_lock"); got != 0 {
			t.Errorf("%d migration lock rows left after all migrators finished", got)
		}

		rolled, err := m.Rollback(ctx, 1)
		if err != nil || len(rolled) != 2 {
			t.Fatalf("rollback = %v, %v; want m005_sql and m004", rolled, err)
		}
		if counter(&downs, "m004") != 1 || counter(&downs, "m003") != 0 {
			t.Errorf("rollback ran the wrong Down bodies")
		}
		if got := countRows(t, conns[0], "_lyn_migrations"); got != 3 {
			t.Errorf("_lyn_migrations rows after rollback = %d, want 3", got)
		}
	})
}

func assertOneRan(t *testing.T, results [][]string, want int) {
	t.Helper()
	winners := 0
	for _, r := range results {
		switch len(r) {
		case 0:
		case want:
			winners++
		default:
			t.Errorf("a migrator applied a partial set %v (want 0 or %d)", r, want)
		}
	}
	if winners != 1 {
		t.Errorf("%d migrators applied migrations, want exactly 1 (results %v)", winners, results)
	}
}

// TestMigrationLockHeldAndStale checks that a live lock blocks a migrator (ErrMigrationLocked) while an
// expired lock left behind by a crashed migrator is taken over.
func TestMigrationLockHeldAndStale(t *testing.T) {
	forEachEngine(t, func(t *testing.T, e engine) {
		conn := e.open(t)
		reset(t, conn, "it_m100")
		ctx := ctxT(t, time.Minute)
		var ups, downs sync.Map

		// Create the lock table through a no-op run, then plant a live lock owned by another process.
		if _, err := db.NewMigrator(conn, "").Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Table("_lyn_migration_lock").Insert(ctx, map[string]any{
			"lock_key": "migrate", "owner": "other-host:1:abc", "expires_at": time.Now().Add(time.Hour).UnixMilli(),
		}); err != nil {
			t.Fatal(err)
		}
		m := db.NewMigrator(conn, "", itMigrations(&ups, &downs, "m100")...)
		m.LockWait = -1
		if _, err := m.Migrate(ctx); !errors.Is(err, db.ErrMigrationLocked) {
			t.Fatalf("migrate under a live lock = %v, want ErrMigrationLocked", err)
		}
		if counter(&ups, "m100") != 0 {
			t.Fatal("migration ran without the lock")
		}

		// The holder crashed: its lease expired.
		if _, err := conn.Table("_lyn_migration_lock").WhereEq("lock_key", "migrate").
			Update(ctx, map[string]any{"expires_at": time.Now().Add(-time.Minute).UnixMilli()}); err != nil {
			t.Fatal(err)
		}
		ran, err := m.Migrate(ctx)
		if err != nil || len(ran) != 1 || counter(&ups, "m100") != 1 {
			t.Fatalf("migrate after stale lock = %v, %v", ran, err)
		}
		if got := countRows(t, conn, "_lyn_migration_lock"); got != 0 {
			t.Errorf("lock not released: %d rows", got)
		}
	})
}
