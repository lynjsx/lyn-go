package integration

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/src/db"
	"github.com/lynjsx/lyn-go/src/live"
)

// liveEngines runs fn with each real server and with SQLite, which is always there. open gives another pool of the same
// database, as another process of the app has.
func liveEngines(t *testing.T, fn func(t *testing.T, open func() *db.Connection)) {
	t.Run("sqlite", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "app.sqlite")
		fn(t, func() *db.Connection {
			conn, err := db.Connect("sqlite", path+"?_pragma=busy_timeout(10000)", fmt.Sprintf("it_live_%d", connSeq.Add(1)))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = conn.DB.Close() })
			return conn
		})
	})
	t.Run("servers", func(t *testing.T) {
		forEachEngine(t, func(t *testing.T, e engine) {
			conn := e.open(t)
			clean := func() { reset(t, conn, live.EventsTable, "live_orders") }
			clean()
			t.Cleanup(clean)
			fn(t, func() *db.Connection { return e.open(t) })
		})
	})
}

// The table and the number it begins with are there in one step: a process that finds the table a moment after another one
// made it never gets a small number, which open pages would pass over.
func TestTheFirstLiveEventsOfSeveralProcesses(t *testing.T) {
	liveEngines(t, func(t *testing.T, open func() *db.Connection) {
		ctx := ctxT(t, time.Minute)
		owner := open()
		conns := []*db.Connection{open(), open(), open(), open()}
		for range 25 {
			if err := owner.DropTableIfExists(ctx, live.EventsTable); err != nil {
				t.Fatal(err)
			}
			start := time.Now().UnixMilli()
			made := make(chan struct{})
			var wg sync.WaitGroup
			for i, conn := range conns {
				wg.Add(1)
				go func() {
					defer wg.Done()
					tr := live.NewDatabaseTransport(conn)
					if i > 0 { // the others look until it is there
						<-made
						for {
							if tables, err := conn.Tables(ctx); err != nil || slices.Contains(tables, live.EventsTable) {
								break
							}
						}
					} else {
						close(made)
					}
					for range 3 {
						if id, err := tr.Publish(ctx, "orders", "change", nil); err != nil || id < start {
							t.Errorf("process %d: number %d (%v), the clock was at %d", i, id, err, start)
						}
					}
				}()
			}
			wg.Wait()
			if t.Failed() {
				return
			}
		}
	})
}

// A table that the last release made, or one whose maker died right after it: its numbers go on, whatever they are.
func TestLiveEventsInATableThatIsThere(t *testing.T) {
	liveEngines(t, func(t *testing.T, open func() *db.Connection) {
		ctx := ctxT(t, time.Minute)
		conn := open()
		if err := conn.CreateTable(ctx, live.EventsTable, func(t *db.TableBlueprint) { // as in v0.10.1, without its indexes
			t.ID()
			t.String("channel", 191)
			t.String("event", 64).SetDefault("'change'")
			t.Text("payload").SetNullable()
			t.Integer("created_at")
		}); err != nil {
			t.Fatal(err)
		}
		for range 3 {
			run(t, conn, "INSERT INTO "+live.EventsTable+" (channel, event, created_at) VALUES ('orders', 'change', 1)")
		}
		first, second := live.NewDatabaseTransport(conn), live.NewDatabaseTransport(open())
		last := int64(3) // what an open page has seen
		for range 3 {
			for _, tr := range []*live.DatabaseTransport{first, second} {
				id, err := tr.Publish(ctx, "orders", "change", nil)
				if err != nil || id <= last {
					t.Fatalf("number %d (%v) after %d", id, err, last)
				}
				events, cursor, err := second.EventsSince(ctx, []string{"orders"}, last)
				if err != nil || len(events) != 1 || cursor != id {
					t.Fatalf("a page that has seen %d gets %v up to %d (%v)", last, events, cursor, err)
				}
				last = id
			}
		}
	})
}

// Several processes publish the first events at once: the table is made once, each event has a number of its own that isn't
// below the clock's, and a page that asks for them gets every one.
func TestLiveEventsOfSeveralProcesses(t *testing.T) {
	liveEngines(t, func(t *testing.T, open func() *db.Connection) {
		ctx := ctxT(t, time.Minute)
		start := time.Now().UnixMilli()
		const processes, each = 6, 10
		var mu sync.Mutex
		var numbers []int64
		var wg sync.WaitGroup
		var transports []*live.DatabaseTransport
		for range processes {
			transports = append(transports, live.NewDatabaseTransport(open()))
		}
		for _, tr := range transports {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := range each {
					id, err := tr.Publish(ctx, "orders", "change", map[string]any{"n": i})
					if err != nil {
						t.Errorf("publish: %v", err)
						return
					}
					mu.Lock()
					numbers = append(numbers, id)
					mu.Unlock()
				}
			}()
		}
		wg.Wait()
		slices.Sort(numbers)
		if len(slices.Compact(slices.Clone(numbers))) != processes*each || numbers[0] < start {
			t.Fatalf("the numbers, from %d on: %v", start, numbers)
		}
		tr := transports[0]
		events, cursor, err := tr.EventsSince(ctx, []string{"orders"}, start-1)
		if err != nil || len(events) != processes*each || cursor != numbers[len(numbers)-1] {
			t.Fatalf("%d events up to %d (%v), want %d up to %d", len(events), cursor, err, processes*each, numbers[len(numbers)-1])
		}
		if newest, err := tr.LatestCursor(ctx); err != nil || newest != cursor {
			t.Fatalf("the newest number is %d (%v), want %d", newest, err, cursor)
		}
		// Old events go, and the numbers go on
		if n, err := tr.Prune(ctx, 0); err != nil || n != processes*each {
			t.Fatalf("removed %d (%v)", n, err)
		}
		if id, err := tr.Publish(ctx, "orders", "change", nil); err != nil || id <= cursor {
			t.Fatalf("after removing them all: number %d (%v), the last was %d", id, err, cursor)
		}
	})
}

// Reading makes no table, and nobody waits for a transaction that somebody else has open on the events' table.
func TestLiveEventsWaitForNobody(t *testing.T) {
	liveEngines(t, func(t *testing.T, open func() *db.Connection) {
		ctx := ctxT(t, 30*time.Second)
		conn := open()
		reader := live.NewDatabaseTransport(conn)
		if events, _, err := reader.EventsSince(ctx, []string{"orders"}, 0); err != nil || len(events) != 0 {
			t.Fatalf("without the table: %v %v", events, err)
		}
		if n, err := reader.LatestCursor(ctx); err != nil || n != 0 {
			t.Fatalf("without the table: %d %v", n, err)
		}
		if tables, err := conn.Tables(ctx); err != nil || slices.Contains(tables, live.EventsTable) {
			t.Fatalf("reading made the table: %v %v", tables, err)
		}
		if _, err := reader.Publish(ctx, "orders", "change", nil); err != nil {
			t.Fatal(err)
		}

		tx, err := conn.DB.BeginTx(ctx, nil) // begun on the driver itself
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback() }()
		if _, err := tx.ExecContext(ctx, "INSERT INTO "+live.EventsTable+" (channel, event, created_at) VALUES ('orders', 'change', 1)"); err != nil {
			t.Fatal(err)
		}
		short, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		other := live.NewDatabaseTransport(open()) // a process that starts now
		if events, _, err := other.EventsSince(short, []string{"orders"}, 0); err != nil || len(events) != 1 {
			t.Fatalf("reading beside an open transaction: %v %v", events, err)
		}
		if conn.Dialect == db.DialectSQLite {
			return // (one writer at a time: a write waits there)
		}
		if _, err := other.Publish(short, "orders", "change", nil); err != nil {
			t.Fatalf("publishing beside an open transaction: %v", err)
		}
	})
}

// A write in a transaction reaches the pages, whether they read from the same database connection or from another one: after
// the COMMIT, and not at all after a ROLLBACK.
func TestLiveEventsOfAnotherConnection(t *testing.T) {
	liveEngines(t, func(t *testing.T, open func() *db.Connection) {
		ctx := ctxT(t, 30*time.Second)
		shop, events := open(), open()
		if err := shop.CreateTable(ctx, "live_orders", func(t *db.TableBlueprint) { t.ID(); t.Integer("total") }); err != nil {
			t.Fatal(err)
		}
		defer db.SetWriteHook(nil)
		for name, conn := range map[string]*db.Connection{"the same": shop, "another": events} {
			m := live.NewManager()
			m.UseDatabase(conn)
			m.Watch("live_orders")
			tr := live.NewDatabaseTransport(events)
			for _, end := range []error{nil, errors.New("roll back")} {
				before := m.LatestCursor(ctx)
				_ = shop.Transaction(ctx, func(tx context.Context) error {
					if _, err := shop.Table("live_orders").Insert(tx, map[string]any{"total": 5}); err != nil {
						t.Fatal(err)
					}
					return end
				})
				got, _, err := tr.EventsSince(ctx, []string{"live_orders"}, before)
				if want := map[bool]int{true: 1, false: 0}[end == nil]; err != nil || len(got) != want {
					t.Errorf("%s connection, %v: %d events, want %d (%v)", name, end, len(got), want, err)
				}
			}
		}
	})
}

// A database user who may use the table but not make one publishes and reads.
func TestLiveEventsOfAUserWithoutTheCreateRight(t *testing.T) {
	forEachEngine(t, func(t *testing.T, e engine) {
		if e.name != "postgres" {
			return // (the test makes a role as PostgreSQL does)
		}
		ctx := ctxT(t, 30*time.Second)
		owner := e.open(t)
		reset(t, owner, live.EventsTable)
		if _, err := live.NewDatabaseTransport(owner).Publish(ctx, "orders", "change", nil); err != nil {
			t.Fatal(err)
		}
		run(t, owner, "DROP ROLE IF EXISTS lyn_it_app")
		run(t, owner, "CREATE ROLE lyn_it_app")
		t.Cleanup(func() {
			run(t, owner, "DROP OWNED BY lyn_it_app")
			run(t, owner, "DROP ROLE lyn_it_app")
			reset(t, owner, live.EventsTable)
		})
		run(t, owner, "GRANT SELECT, INSERT, DELETE ON "+live.EventsTable+" TO lyn_it_app")
		run(t, owner, "GRANT USAGE ON SEQUENCE "+live.EventsTable+"_id_seq TO lyn_it_app")
		app := e.open(t)
		app.DB.SetMaxOpenConns(1)
		app.DB.SetConnMaxLifetime(0)
		run(t, app, "SET ROLE lyn_it_app")
		if _, err := app.Exec(ctx, "CREATE TABLE "+live.EventsTable+"_x (id int)"); err == nil {
			run(t, app, "DROP TABLE "+live.EventsTable+"_x")
			t.Skip("everybody may create tables in this schema")
		}
		if _, err := live.NewDatabaseTransport(app).Publish(ctx, "orders", "change", nil); err != nil {
			t.Errorf("publishing without the CREATE right: %v", err)
		}
	})
}
