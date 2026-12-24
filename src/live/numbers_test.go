package live

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/db"
)

func since(t *testing.T, tr Transport, from int64, channels ...string) ([]Event, int64) {
	t.Helper()
	events, cursor, err := tr.EventsSince(context.Background(), channels, from)
	if err != nil {
		t.Fatal(err)
	}
	return events, cursor
}

// A number is never below the last one or the clock: a page that has seen the events of an earlier process, of a Redis
// that lost its data or of a database that was made anew hears of the next one.
func TestNumbersNeverStartOver(t *testing.T) {
	conn, st := newTestDB(t)
	srv := startMockRedis(t, "")
	redis := NewRedisTransport(srv.addr(), "", 0, "app", 100, time.Minute)
	t.Cleanup(func() { _ = redis.Close() })
	memory, database := NewMemoryTransport(), NewDatabaseTransport(conn)
	now := time.Now().Add(time.Second)
	clock := func() time.Time { return now }
	memory.now, database.now, redis.now = clock, clock, clock
	for name, tr := range map[string]Transport{"memory": memory, "database": database, "redis": redis} {
		var last int64
		for i, step := range []time.Duration{0, 0, time.Second, -time.Hour, 0} { // (a clock can be set back)
			now = now.Add(step)
			id, err := tr.Publish(context.Background(), "orders", "change", i)
			if err != nil {
				t.Fatal(err)
			}
			if want := max(last+1, now.UnixMilli()); id != want {
				t.Errorf("%s, event %d: number %d, want %d", name, i, id, want)
			}
			last = id
		}
		if cur, _ := tr.(cursorProvider).LatestCursor(context.Background()); cur != last {
			t.Errorf("%s: the newest number is %d, want %d", name, cur, last)
		}
		// The store starts anew
		now = now.Add(2 * time.Hour)
		switch name {
		case "memory":
			tr = NewMemoryTransport()
			tr.(*MemoryTransport).now = clock
		case "redis":
			srv.mu.Lock()
			srv.seq, srv.zsets = 0, map[string][]zsetItem{}
			srv.mu.Unlock()
		case "database": // the file was replaced: no table, and its counter begins at 1
			st.mu.Lock()
			st.rows, st.nextID, st.made = nil, 0, false
			st.mu.Unlock()
		}
		id, err := tr.Publish(context.Background(), "orders", "change", "after")
		if err != nil || id <= last {
			t.Fatalf("%s: after a new beginning the number is %d (%v), before it was %d", name, id, err, last)
		}
		events, cursor := since(t, tr, last, "orders")
		if len(events) != 1 || cursor != id {
			t.Errorf("%s: a page that has seen %d gets %v up to %d", name, last, events, cursor)
		}
		if name == "database" { // another process makes the table in the new file at the same moment
			st.mu.Lock()
			st.rows, st.made, st.raced = nil, false, true
			st.mu.Unlock()
			if next, err := tr.Publish(context.Background(), "orders", "change", "beside"); err != nil || next <= id || len(st.rows) != 1 {
				t.Errorf("beside another process: %d after %d, %v", next, id, err)
			}
			st.raced = false
		}
	}
}

// Events that are gone from memory: the page is told once that each of its channels changed.
func TestMemoryTellsAPageThatItMissedEvents(t *testing.T) {
	tr := NewMemoryTransport(3)
	first := tr.seq
	if events, cursor := since(t, tr, first, "a", "b"); len(events) != 0 || cursor != first {
		t.Fatalf("nothing happened: %v %d", events, cursor)
	}
	for i := range 3 {
		publish(t, tr, "a", "change", i)
	}
	if events, _ := since(t, tr, first, "a", "b"); len(events) != 3 || events[0].Payload != 0 {
		t.Fatalf("all are kept: %v", events)
	}
	publish(t, tr, "b", "change", "x") // the first one is gone
	events, cursor := since(t, tr, first, "a", "b")
	if len(events) != 2 || cursor != tr.seq || events[0].Channel != "a" || events[1].Channel != "b" ||
		events[0].Payload != nil || events[0].ID != cursor || events[1].ID != cursor || events[0].Event != "change" {
		t.Fatalf("events are gone: %+v %d", events, cursor)
	}
	if events, again := since(t, tr, cursor, "a", "b"); len(events) != 0 || again != cursor {
		t.Fatalf("it is told once: %v", events)
	}
	// A page of an earlier process, and a page that never got a number
	if events, _ := since(t, tr, 40, "a"); len(events) != 1 || events[0].Payload != nil {
		t.Fatalf("a page of an earlier process: %v", events)
	}
	if events, _ := since(t, tr, 0, "a"); len(events) != 2 || events[1].Payload != 2 {
		t.Fatalf("everything that is kept: %v", events)
	}
	// A quiet channel keeps up with the others, so that it isn't told for nothing
	_, cursor = since(t, tr, tr.seq-1, "quiet")
	for i := range 3 {
		publish(t, tr, "a", "change", i)
	}
	if cursor < tr.floor {
		t.Fatalf("a quiet channel fell behind: %d, gone up to %d", cursor, tr.floor)
	}
	// ... and with a limit, the next question begins at the last event given
	tr = NewMemoryTransport()
	for i := range defaultSinceLimit + 5 {
		publish(t, tr, "a", "change", i)
	}
	events, cursor = since(t, tr, 0, "a")
	if len(events) != defaultSinceLimit || cursor != events[len(events)-1].ID {
		t.Fatalf("%d events up to %d, the last is %d", len(events), cursor, events[len(events)-1].ID)
	}
	if events, cursor = since(t, tr, cursor, "a"); len(events) != 5 || cursor != tr.seq {
		t.Fatalf("the rest: %d events up to %d", len(events), cursor)
	}
}

// Redis: the channels are read one after the other. An event that comes meanwhile isn't passed over.
func TestRedisReadsNothingAboveTheNewestNumber(t *testing.T) {
	srv := startMockRedis(t, "")
	tr := NewRedisTransport(srv.addr(), "", 0, "app", 1000, time.Minute)
	tr.now = func() time.Time { return time.Unix(0, 0) }
	defer tr.Close()
	publish(t, tr, "a", "change", 1)
	srv.mu.Lock()
	srv.zsets["app:ch:b"] = []zsetItem{{score: 2, member: `{"id":2,"channel":"b","event":"change"}`}} // came later
	srv.mu.Unlock()
	if events, cursor := since(t, tr, 0, "a", "b"); len(events) != 1 || cursor != 1 {
		t.Fatalf("%v up to %d", events, cursor)
	}
	if events, cursor := since(t, tr, 7, "a", "b"); len(events) != 0 || cursor != 7 {
		t.Fatalf("a Redis that is behind the page: %v up to %d", events, cursor)
	}
	srv.mu.Lock()
	srv.seq = 1000
	srv.zsets = map[string][]zsetItem{}
	for i := range int64(defaultSinceLimit) {
		srv.zsets["app:ch:a"] = append(srv.zsets["app:ch:a"], zsetItem{score: 10 + i, member: fmt.Sprintf(`{"id":%d,"channel":"a","event":"change"}`, 10+i)})
	}
	srv.mu.Unlock()
	if events, cursor := since(t, tr, 0, "a"); len(events) != defaultSinceLimit || cursor != 10+defaultSinceLimit-1 {
		t.Fatalf("%d events up to %d", len(events), cursor)
	}
	srv.mu.Lock()
	srv.failCommand = map[string]string{"GET": "ERR down"}
	srv.mu.Unlock()
	if _, _, err := tr.EventsSince(context.Background(), []string{"a"}, 0); err == nil {
		t.Fatal("a Redis that is down says nothing")
	}
}

// A stream begins with about 1,000 of the events that it missed, and then says once per channel that there are more.
func TestAStreamBeginsWithSomeOfWhatItMissed(t *testing.T) {
	m := NewManager()
	tr := NewMemoryTransport(10_000)
	m.UseTransport(tr)
	from := tr.seq
	for i := range 2500 {
		publish(t, tr, []string{"a", "b"}[i%2], "change", i)
	}
	events, cursor, err := m.missed(context.Background(), tr, []string{"a", "b"}, from)
	if err != nil || len(events) != maxMissed+2 || cursor != tr.seq {
		t.Fatalf("%d events up to %d (%v), the newest is %d", len(events), cursor, err, tr.seq)
	}
	for i, ev := range events[maxMissed:] {
		if ev.Channel != []string{"a", "b"}[i] || ev.Payload != nil || ev.ID != tr.seq {
			t.Errorf("the rest: %+v", ev)
		}
	}
	if events, _, _ = m.missed(context.Background(), tr, []string{"a"}, tr.seq-500); len(events) != 250 {
		t.Fatalf("%d of 250 events", len(events))
	}
	if _, _, err = m.missed(context.Background(), &errTransport{}, []string{"a"}, 1); err == nil {
		t.Fatal("no error")
	}

	// Both events with the same number reach the page
	m.Channel("a", func(*http.Request, map[string]string) bool { return true }, false)
	m.Channel("b", func(*http.Request, map[string]string) bool { return true }, false)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	// (an EventSource that connects again keeps the since of its address)
	r := httptest.NewRequest("GET", "/_lyn/live?channels=a,b&stream=1&since=1", nil).WithContext(ctx)
	r.Header.Set("Last-Event-ID", strconv.FormatInt(tr.seq-1200, 10))
	w := httptest.NewRecorder()
	m.ServeHTTP(w, r)
	if n := strings.Count(w.Body.String(), "\ndata: "); n != maxMissed+2 || strings.Count(w.Body.String(), fmt.Sprintf("id: %d\n", tr.seq)) != 2 {
		t.Fatalf("the stream has %d events: %s", n, w.Body.String()[max(0, w.Body.Len()-300):])
	}
}

// What belongs to a transaction of the events' own database is stored after its COMMIT, and never after a ROLLBACK. A
// write to another database counts once that one has committed.
func TestEventsWaitForTheirTransaction(t *testing.T) {
	ctx := context.Background()
	shop, _ := newTestDB(t)
	events, st := newTestDB(t)
	t.Cleanup(func() { db.SetWriteHook(nil) })
	m := NewManager()
	m.UseDatabase(events)
	m.Watch("orders")
	stored := func() (n int) {
		st.mu.Lock()
		defer st.mu.Unlock()
		return len(st.rows)
	}
	fail := errors.New("roll back")
	insert := func(c *db.Connection, tx context.Context) {
		if _, err := c.Table("orders").Insert(tx, map[string]any{"total": 1}); err != nil {
			t.Fatal(err)
		}
	}
	for _, opts := range []db.TxOptions{{}, {Immediate: true}} {
		for _, rollsBack := range []bool{false, true} {
			end := map[bool]error{true: fail}[rollsBack]
			name := fmt.Sprintf("immediate %v, rolled back %v", opts.Immediate, rollsBack)

			// live.Publish in a transaction
			before := stored()
			_ = events.TransactionWithOptions(ctx, opts, func(tx context.Context) error {
				if id, err := m.Publish(tx, "orders", 1); id != 0 || err != nil || stored() != before {
					t.Errorf("%s: published %d %v inside the transaction", name, id, err)
				}
				return end
			})
			want := 1
			if rollsBack {
				want = 0
			}
			if n := stored() - before; n != want {
				t.Errorf("%s: %d events of live.Publish, want %d", name, n, want)
			}

			// A write to the other database, in its own transaction
			before = stored()
			_ = shop.TransactionWithOptions(ctx, opts, func(tx context.Context) error {
				insert(shop, tx)
				if stored() != before {
					t.Errorf("%s: an event before the COMMIT", name)
				}
				return end
			})
			if n := stored() - before; n != want {
				t.Errorf("%s: %d events of a write to the other database, want %d", name, n, want)
			}

			// ... and one that is committed while a transaction of the events' database is open: that one can't take it back
			before = stored()
			_ = events.TransactionWithOptions(ctx, opts, func(outer context.Context) error {
				_ = events.Transaction(outer, func(nested context.Context) error {
					insert(shop, nested)
					return nil
				})
				if stored() != before {
					t.Errorf("%s: the event is part of the other transaction", name)
				}
				return end
			})
			if n := stored() - before; n != 1 {
				t.Errorf("%s: %d events of a committed write, want 1", name, n)
			}
		}
	}
}

// A page renders while the events can't be read or stored; the log hears of it once a minute, without the password.
func TestLiveEventsThatCantBeStored(t *testing.T) {
	ctx := context.Background()
	conn, st := newTestDB(t)
	t.Cleanup(func() { db.SetWriteHook(nil) })
	m := NewManager()
	m.UseDatabase(conn)
	m.Watch("orders")
	down := func(q string) error {
		if strings.Contains(q, "sqlite_master") || strings.Contains(q, EventsTable) {
			return errors.New("dial postgres://shop:hunter2pass@db.internal/shop: refused")
		}
		return nil
	}
	st.failExec, st.failQry = down, down
	var buf bytes.Buffer
	log.SetOutput(&buf)
	defer log.SetOutput(os.Stderr)
	now := time.Now()
	m.now = func() time.Time { return now }
	said := func(what string) {
		t.Helper()
		if out := buf.String(); strings.Count(out, "\n") != 1 || !strings.Contains(out, what) || strings.Contains(out, "hunter2pass") {
			t.Errorf("%s: the log says %q", what, out)
		}
		buf.Reset()
		now = now.Add(time.Minute)
	}
	for range 3 {
		if channels, cursor := m.TrackReads(ctx, func() { _, _ = conn.Table("orders").Get(ctx) }); cursor != 0 || len(channels) != 1 {
			t.Fatalf("%v %d", channels, cursor)
		}
	}
	said("number failed")
	if _, err := conn.Table("orders").Insert(ctx, map[string]any{"total": 1}); err != nil {
		t.Fatalf("the write itself: %v", err)
	}
	said("telling pages")
	if err := conn.Transaction(ctx, func(tx context.Context) error {
		_, err := m.Publish(tx, "orders", 1)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	said("after the transaction")
	st.failExec, st.failQry = func(q string) error {
		if strings.HasPrefix(q, "DELETE") {
			return errors.New("locked")
		}
		return nil
	}, nil
	if id, err := m.Publish(ctx, "orders", 1); id == 0 || err != nil {
		t.Fatalf("removing old events fails its caller: %d %v", id, err)
	}
	said("removing old events")
}

// The number that a page begins with is from before its values are read, and the same for the whole page.
func TestAPageBeginsWithTheNumberFromBefore(t *testing.T) {
	Reset()
	t.Cleanup(func() { Reset(); db.SetWriteHook(nil) })
	conn, _ := newTestDB(t)
	Watch("orders")
	before := Default.LatestCursor(context.Background())
	change := func() { _, _ = Publish(context.Background(), "orders", nil) }

	res := lyn.TrackLiveReads(context.Background(), func(ctx context.Context) {
		_, _ = conn.Table("orders").Get(ctx)
		change()
	})
	if res.Cursor != before || !slices.Equal(res.Channels, []string{"orders"}) {
		t.Fatalf("a value alone: %+v, the number before was %d", res, before)
	}

	before = Default.LatestCursor(context.Background())
	rc := lyn.NewRenderContext(context.Background())
	rc.BeginLive()
	change() // while the page's own code runs
	island := rc.BeginIsland("shop.Orders")
	res = lyn.TrackLiveReads(island.PageContext(), func(ctx context.Context) { _, _ = conn.Table("orders").Get(ctx) })
	lyn.RenderLive(island, "orders", res.Channels, "", nil, res.Cursor, 1)
	child := rc.BeginIsland("shop.Total")
	child.BeginLive() // another component with live values
	lyn.RenderLive(child, "total", []string{"totals"}, "", nil, 0, 2)
	if got := island.Live["orders"].Cursor; got != before || res.Cursor != before {
		t.Errorf("the page begins at %d (%d), want %d", got, res.Cursor, before)
	}
	if got := child.Live["total"].Cursor; got != before {
		t.Errorf("the second component begins at %d, want %d", got, before)
	}
	var none *lyn.RenderContext
	none.BeginLive()
	if _, ok := lyn.LiveFrom(context.Background()); ok {
		t.Error("a page without live values has a number")
	}
}

// Each database gives the number in its own words. Its counter begins at the clock in the statement that makes the table,
// not in one after it: another process could store an event in between, with the number 1.
func TestTheDatabaseGivesTheNumber(t *testing.T) {
	for _, c := range []struct {
		dialect       db.Dialect
		begin, insert string
	}{
		{db.DialectPostgres, "START WITH 1700000000000", "VALUES ($1, $2, $3, $4) RETURNING \"id\""},
		{db.DialectMySQL, ") AUTO_INCREMENT = 1700000000000", "VALUES (?, ?, ?, ?)"},
		{db.DialectSQLServer, "IDENTITY(1700000000000,1)", "OUTPUT INSERTED.[id] VALUES (@p1, @p2, @p3, @p4)"},
	} {
		conn, st := newTestDB(t)
		conn.Dialect = c.dialect
		tr := NewDatabaseTransport(conn)
		tr.now = func() time.Time { return time.Unix(1_700_000_000, 0) }
		var asked []string
		note := func(q string) error { asked = append(asked, q); return nil }
		st.failExec, st.failQry = note, note
		_, err := tr.Publish(context.Background(), "orders", "change", nil)
		begins, inserts := -1, -1
		made := "" // (this stand-in doesn't keep the table, so it is made twice)
		for i, q := range asked {
			switch {
			case strings.Contains(q, "1700000000000"):
				if made != "" && q != made || !strings.Contains(q, "CREATE TABLE") || !strings.Contains(q, c.begin) {
					t.Errorf("%s: the counter is set by\n%s", c.dialect, q)
				}
				made = q
				if begins < 0 {
					begins = i
				}
			case strings.Contains(q, c.insert):
				inserts = i
			}
		}
		if begins < 0 || inserts < begins {
			t.Errorf("%s (%v): the counter is set in statement %d, the event stored in %d:\n%s", c.dialect, err, begins, inserts, strings.Join(asked, "\n"))
		}
	}
}

// A visitor who saves and closes the page at once ends the request: the other pages hear of the change all the same.
func TestAChangeIsToldWhenItsVisitorHasLeft(t *testing.T) {
	conn, _ := newTestDB(t)
	m := NewManager()
	m.UseDatabase(conn)
	m.Watch("orders")
	t.Cleanup(func() { db.SetWriteHook(nil) })
	told := func(what string, want int) {
		t.Helper()
		if events, _ := since(t, NewDatabaseTransport(conn), 0, "orders"); len(events) != want {
			t.Errorf("%s: %d events are stored, want %d", what, len(events), want)
		}
	}
	gone, leave := context.WithCancel(context.Background())
	leave()
	m.handleWrite(gone, db.WriteEvent{Table: "orders", Action: "insert", ID: 1})
	told("a write", 1)

	request, leave := context.WithCancel(context.Background())
	defer leave()
	err := conn.Transaction(request, func(ctx context.Context) error {
		conn.AfterCommit(ctx, func(context.Context) { leave() })
		m.handleWrite(ctx, db.WriteEvent{Table: "orders", Action: "update", ID: 1}) // (after the end of the transaction)
		_, err := m.Publish(ctx, "orders", "the app's own")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	told("a transaction", 3)
}
