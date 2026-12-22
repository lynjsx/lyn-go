package live

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/src/db"
)

func publish(t *testing.T, tr Transport, channel, event string, payload any) {
	t.Helper()
	if _, err := tr.Publish(context.Background(), channel, event, payload); err != nil {
		t.Fatal(err)
	}
}

func names(channels []ChannelInfo) (out []string) {
	for _, c := range channels {
		out = append(out, c.Name)
	}
	return out
}

func TestRecentEvents(t *testing.T) {
	conn, _ := newTestDB(t)
	srv := startMockRedis(t, "")
	redis := NewRedisTransport(srv.addr(), "", 0, "app[1]*", 100, time.Minute)
	t.Cleanup(func() { _ = redis.Close() })
	for name, tr := range map[string]Transport{
		"memory": NewMemoryTransport(), "database": NewDatabaseTransport(conn), "redis": redis,
	} {
		lister := tr.(EventLister)
		if events, channels, err := lister.RecentEvents(context.Background(), 5); err != nil || events == nil || len(events) != 0 || len(channels) != 0 {
			t.Errorf("%s without anything: %v %v %v", name, events, channels, err)
		}
		publish(t, tr, "a", "change", nil)
		publish(t, tr, "b", "finished", map[string]any{"html": "</b>", "n": int64(9007199254740993)})
		publish(t, tr, "a", "change", "x")
		publish(t, tr, "c", "change", []int{})
		events, channels, err := lister.RecentEvents(context.Background(), 3)
		if err != nil || strings.Join(channels, " ") != "c a b" || len(events) != 3 {
			t.Fatalf("%s: %v %v %v", name, events, channels, err)
		}
		var got []string
		for _, ev := range events {
			got = append(got, strings.Join([]string{ev.Channel, ev.Event, strings.NewReplacer(`\u003c`, "<", `\u003e`, ">").Replace(ev.Payload)}, " "))
			if ev.ID == 0 || time.Now().Unix()-ev.CreatedAt > 60 {
				t.Errorf("%s: %+v", name, ev)
			}
		}
		if want := []string{"c change []", `a change "x"`, `b finished {"html":"</b>","n":9007199254740993}`}; !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %q", name, got)
		}
		if events, _, _ = lister.RecentEvents(context.Background(), 10); events[3].Payload != "null" {
			t.Errorf("%s without a payload: %q", name, events[3].Payload)
		}
	}
}

func TestRecentEventsOfAHub(t *testing.T) {
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("id")) }))
	defer hub.Close()
	m := NewManager()
	defer m.Reset()
	tr := m.UseMercure(hub.URL, "publisher", "subscriber", "", false)
	m.Channel("orders", func(*http.Request, map[string]string) bool { return true })
	publish(t, tr, "a", "change", 1)
	events, channels, err := tr.RecentEvents(context.Background(), 5)
	if err != nil || len(events) != 1 || events[0].Payload != "1" || len(channels) != 1 {
		t.Errorf("what this process published: %v %v %v", events, channels, err)
	}
	o, err := m.Overview(context.Background(), 5, map[string]int{"orders": 2})
	if err != nil || o.Transport != "mercure" || o.Shared || o.Channels[1].Subscribers != nil || *o.Channels[0].Subscribers != 2 {
		t.Errorf("overview %+v %v", o, err)
	}
}

func TestRecentEventsOfTheDatabase(t *testing.T) {
	conn, st := newTestDB(t)
	tr := NewDatabaseTransport(conn)
	var wrote []string
	st.failExec = func(q string) error { wrote = append(wrote, q); return nil }
	st.failQry = func(q string) error {
		if strings.Contains(q, EventsTable) {
			return errors.New("no such table")
		}
		return nil
	}
	// The table isn't there yet, and isn't made
	if events, _, err := tr.RecentEvents(context.Background(), 5); err != nil || len(events) != 0 {
		t.Errorf("without the table: %v %v", events, err)
	}
	for _, q := range wrote {
		if !strings.HasPrefix(q, "PRAGMA") {
			t.Errorf("looking wrote: %s", q)
		}
	}
	st.failQry = func(string) error { return errors.New("down") }
	if _, _, err := tr.RecentEvents(context.Background(), 5); err == nil {
		t.Error("a database that is down says nothing")
	}
	st.failQry = nil
	publish(t, tr, "a", "change", strings.Repeat("x", 100<<10))
	if events, _, err := tr.RecentEvents(context.Background(), 5); err != nil || len(events[0].Payload) != recentPayload {
		t.Errorf("a long payload: %d bytes, %v", len(events[0].Payload), err)
	}
	st.failQry = func(q string) error {
		if strings.HasPrefix(q, `SELECT "channel"`) {
			return errors.New("gone since")
		}
		return nil
	}
	if _, _, err := tr.RecentEvents(context.Background(), 5); err == nil {
		t.Error("half of an answer")
	}
	if _, _, err := NewDatabaseTransport(nil).RecentEvents(context.Background(), 5); err == nil && db.Default() == nil {
		t.Error("no database, no word")
	}
	// SQL Server has its own words
	st.failQry = func(q string) error {
		if strings.Contains(q, EventsTable) && (strings.Contains(q, "LIMIT") || !strings.Contains(q, "FETCH NEXT") || strings.Contains(q, "SUBSTR(")) {
			t.Errorf("for SQL Server: %s", q)
		}
		return nil
	}
	conn.Dialect = db.DialectSQLServer
	_, _, _ = tr.RecentEvents(context.Background(), 5)
}

func TestRecentEventsOfRedis(t *testing.T) {
	srv := startMockRedis(t, "")
	tr := NewRedisTransport(srv.addr(), "", 0, "p", 100, time.Minute)
	t.Cleanup(func() { _ = tr.Close() })
	ctx := context.Background()
	set := func(key, member string, score int64) {
		srv.mu.Lock()
		srv.zsets[key] = append(srv.zsets[key], zsetItem{score, member})
		srv.mu.Unlock()
	}
	set("p:ch:odd", "not json", 7)
	set("p:ch:empty", `{"id":8,"channel":"empty"}`, 8)
	set("other:ch:x", "{}", 9)
	events, channels, err := tr.RecentEvents(ctx, 5)
	if err != nil || strings.Join(channels, " ") != "empty odd" || events[0].Payload != "null" || events[1].Payload != "not json" || events[1].Channel != "odd" {
		t.Errorf("%+v %v %v", events, channels, err)
	}
	for verb, says := range map[string]string{"SCAN": "NOPERM", "EVAL": "NOSCRIPT", "ZRANGEBYSCORE": "WRONGTYPE"} {
		srv.mu.Lock()
		srv.failCommand = map[string]string{verb: says}
		srv.mu.Unlock()
		if _, _, err := tr.RecentEvents(ctx, 5); err == nil || !strings.Contains(err.Error(), says) {
			t.Errorf("%s fails: %v", verb, err)
		}
	}
	srv.mu.Lock()
	srv.failCommand, srv.rawReply = nil, "+OK\r\n"
	srv.mu.Unlock()
	if _, _, err := tr.RecentEvents(ctx, 5); err == nil || !strings.Contains(err.Error(), "SCAN answered") {
		t.Errorf("an odd answer: %v", err)
	}
	for i := range 1000 {
		set(fmt.Sprintf("p:ch:many%d", i), "{}", 1)
	}
	srv.mu.Lock()
	srv.bigScan = true
	srv.mu.Unlock()
	if _, _, err := tr.RecentEvents(ctx, 5); !errors.Is(err, ErrTooManyChannels) {
		t.Errorf("1,002 channels: %v", err)
	}
}

// plainTransport is one of an app that was written before EventLister.
type plainTransport struct{ inner *MemoryTransport }

func (p *plainTransport) Publish(ctx context.Context, c, e string, v any) (int64, error) {
	return p.inner.Publish(ctx, c, e, v)
}
func (p *plainTransport) EventsSince(ctx context.Context, c []string, since int64) ([]Event, int64, error) {
	return p.inner.EventsSince(ctx, c, since)
}
func (p *plainTransport) LatestCursor(ctx context.Context) (int64, error) {
	return p.inner.LatestCursor(ctx)
}
func (p *plainTransport) Prune(ctx context.Context, d time.Duration) (int64, error) {
	return p.inner.Prune(ctx, d)
}
func (p *plainTransport) HubConnectionFor([]string, time.Duration) *HubConnection { return nil }

func TestOverview(t *testing.T) {
	m := NewManager()
	defer m.Reset()
	open := func(*http.Request, map[string]string) bool { return true }
	m.Channel("orders", open)
	m.Channel("orders:{id}", open)
	a, _ := m.subscribe([]string{"orders", "orders:7", "orders:8"})
	defer m.unsubscribe(a)
	b, _ := m.subscribe([]string{"zoo", "orders:7"})
	defer m.unsubscribe(b)
	for i := range 3 {
		_, _ = m.Publish(context.Background(), fmt.Sprint("job:", i), i)
	}
	o, err := m.Overview(context.Background(), 2, map[string]int{"orders": 3, "bus": 1})
	if err != nil || o.Transport != "memory" || o.Shared || len(o.Events) != 2 {
		t.Fatalf("%+v %v", o, err)
	}
	var got []string
	for _, c := range o.Channels {
		got = append(got, fmt.Sprint(c.Name, " ", c.Pattern, " ", *c.Subscribers))
	}
	if want := []string{"orders false 4", "orders:{id} true 2", "job:2 false 0", "job:1 false 0", "job:0 false 0", "bus false 1", "orders:7 false 2", "orders:8 false 1", "zoo false 1"}; !reflect.DeepEqual(got, want) {
		t.Errorf("channels %q", got)
	}
	for i := range 250 {
		m.Channel(fmt.Sprint("c", i), open)
	}
	if o, _ = m.Overview(context.Background(), 2, nil); len(o.Channels) != 200 || names(o.Channels)[199] != "c197" {
		t.Errorf("%d channels", len(o.Channels))
	}
	m.UseTransport(&plainTransport{NewMemoryTransport()})
	o, err = m.Overview(context.Background(), 2, nil)
	if err == nil || !strings.Contains(err.Error(), "plainTransport can't list its events") || o.Transport != "plainTransport" || o.Events != nil || len(o.Channels) != 200 {
		t.Errorf("a transport without RecentEvents: %v %s", err, o.Transport)
	}
	if got := typeName(nil); got != "custom" {
		t.Error(got)
	}
	conn, _ := newTestDB(t)
	m.UseDatabase(conn)
	if o, err = m.Overview(context.Background(), 2, nil); err != nil || o.Transport != "database" || !o.Shared {
		t.Errorf("%+v %v", o, err)
	}
}

func TestChannelNames(t *testing.T) {
	m := NewManager()
	defer m.Reset()
	m.Channel("orders:{id}", nil)
	if !m.HasChannel(" orders:7 ") || m.HasChannel("orders") || !IsPattern("orders:{id}") || IsPattern("orders:7") || CheckChannel("orders:7") != nil || CheckChannel("a\x00b") == nil {
		t.Error("channel names")
	}
}
