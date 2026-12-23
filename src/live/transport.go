package live

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/lynjsx/lyn-go/src/db"
	"github.com/lynjsx/lyn-go/src/jsonx"
)

const (
	// DefaultPath is the default HTTP endpoint for Lyn realtime subscriptions.
	DefaultPath = "/_lyn/live"
	// EventsTable is the SQL table backing DatabaseTransport.
	EventsTable = "_lyn_live_events"

	defaultMaxMemoryEvents = 2000
	defaultSinceLimit      = 200
)

// Event represents a single published realtime event.
type Event struct {
	ID        int64  `json:"id"`
	Channel   string `json:"channel"`
	Event     string `json:"event"`
	Payload   any    `json:"payload,omitempty"`
	CreatedAt int64  `json:"createdAt"`
}

// HubConnection describes optional browser push-hub upgrade metadata returned on /_lyn/live.
type HubConnection struct {
	Hub    string `json:"hub,omitempty"`
	Token  string `json:"token,omitempty"`
	HubURL string `json:"hubUrl,omitempty"`
}

// Transport is the pluggable storage and fan-out backend for live.Manager.
//
// The numbers of the events (their IDs) may never start over while pages are open, not even after a restart or with a new
// store: a page ignores events with a number below the last one it has seen. Lyn's transports number them with
// max(last number + 1, the clock in milliseconds). EventsSince reads all channels in one step, or nothing above the
// newest number read first; its cursor is where the next question begins.
type Transport interface {
	Publish(ctx context.Context, channel, event string, payload any) (int64, error)
	EventsSince(ctx context.Context, channels []string, since int64) ([]Event, int64, error)
	Prune(ctx context.Context, retention time.Duration) (int64, error)
	HubConnectionFor(channels []string, ttl time.Duration) *HubConnection
}

type cursorProvider interface {
	LatestCursor(ctx context.Context) (int64, error)
}

// -----------------------------------------------------------------------------
// MemoryTransport (default, zero-dependency, race-safe in-memory ring transport)

// MemoryTransport stores recent realtime events in an in-memory bounded ring with
// O(1) per-channel cursor checks for fast polling.
type MemoryTransport struct {
	mu        sync.RWMutex
	seq       int64 // the last number: at the start the clock's, so that pages of an earlier process are behind it
	floor     int64 // events up to this number may be gone (or were another process's)
	maxEvents int
	events    []Event
	chCursor  map[string]int64
	now       func() time.Time
}

// NewMemoryTransport constructs a new MemoryTransport (default capacity: 2000 events).
func NewMemoryTransport(maxEvents ...int) *MemoryTransport {
	capEvents := defaultMaxMemoryEvents
	if len(maxEvents) > 0 && maxEvents[0] > 0 {
		capEvents = maxEvents[0]
	}
	start := time.Now().UnixMilli()
	return &MemoryTransport{
		seq:       start,
		floor:     start,
		maxEvents: capEvents,
		chCursor:  make(map[string]int64),
		now:       time.Now,
	}
}

func (m *MemoryTransport) Publish(_ context.Context, channel, event string, payload any) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.seq = max(m.seq+1, m.now().UnixMilli())
	id := m.seq
	ev := Event{
		ID:        id,
		Channel:   channel,
		Event:     event,
		Payload:   payload,
		CreatedAt: m.now().Unix(),
	}
	m.events = append(m.events, ev)
	m.chCursor[channel] = id
	if len(m.events) > m.maxEvents {
		drop := len(m.events) - m.maxEvents
		m.forgetChannelsLocked(m.events[:drop])
		m.events = append([]Event(nil), m.events[drop:]...)
	}
	return id, nil
}

// forgetChannelsLocked drops chCursor entries whose latest event is among removed, so the
// per-channel index never outgrows the retained events (unbounded channel names would
// otherwise leak memory forever).
func (m *MemoryTransport) forgetChannelsLocked(removed []Event) {
	for _, ev := range removed {
		m.floor = max(m.floor, ev.ID)
		if m.chCursor[ev.Channel] == ev.ID {
			delete(m.chCursor, ev.Channel)
		}
	}
}

// EventsSince lists the events after since. A page that asks with a number from before what is kept (it slept, or the
// process was started anew) gets one event without a payload for each of its channels, so that it loads its values again.
func (m *MemoryTransport) EventsSince(_ context.Context, channels []string, since int64) ([]Event, int64, error) {
	if since < 0 {
		since = 0
	}
	if len(channels) == 0 {
		return nil, since, nil
	}

	m.mu.RLock()
	defer m.mu.RUnlock()

	newest := max(since, m.seq)
	if since > 0 && since < m.floor {
		out := make([]Event, 0, len(channels))
		for _, ch := range channels {
			out = append(out, Event{ID: newest, Channel: ch, Event: "change", CreatedAt: m.now().Unix()})
		}
		return out, newest, nil
	}
	want := make(map[string]bool, len(channels))
	var maxCh int64
	for _, ch := range channels {
		want[ch] = true
		if cur := m.chCursor[ch]; cur > maxCh {
			maxCh = cur
		}
	}
	// Fast O(len(channels)) path: no requested channel changed after `since`.
	if maxCh <= since {
		return nil, newest, nil
	}

	first := sort.Search(len(m.events), func(i int) bool { return m.events[i].ID > since })
	var out []Event
	for _, ev := range m.events[first:] {
		if !want[ev.Channel] {
			continue
		}
		out = append(out, ev)
		if len(out) >= defaultSinceLimit {
			return out, ev.ID, nil
		}
	}
	return out, newest, nil
}

func (m *MemoryTransport) Prune(_ context.Context, retention time.Duration) (int64, error) {
	if retention < 0 {
		retention = 0
	}
	cutoff := m.now().Unix() - int64(retention.Seconds())
	m.mu.Lock()
	defer m.mu.Unlock()

	kept := make([]Event, 0, len(m.events))
	var dropped []Event
	for _, ev := range m.events {
		if ev.CreatedAt <= cutoff {
			dropped = append(dropped, ev)
			continue
		}
		kept = append(kept, ev)
	}
	m.forgetChannelsLocked(dropped)
	m.events = kept
	return int64(len(dropped)), nil
}

func (m *MemoryTransport) HubConnectionFor(_ []string, _ time.Duration) *HubConnection {
	return nil
}

// LatestCursor returns the highest monotonic event cursor published so far.
func (m *MemoryTransport) LatestCursor(_ context.Context) (int64, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.seq, nil
}

// -----------------------------------------------------------------------------
// DatabaseTransport (backed by *db.Connection and `_lyn_live_events`)

// DatabaseTransport persists realtime events in the SQL `_lyn_live_events` table.
type DatabaseTransport struct {
	mu      sync.Mutex
	conn    *db.Connection
	ensured bool
	now     func() time.Time
}

// NewDatabaseTransport creates a DatabaseTransport using conn (or db.Default() when nil).
func NewDatabaseTransport(conn *db.Connection) *DatabaseTransport {
	return &DatabaseTransport{
		conn: conn,
		now:  time.Now,
	}
}

func (d *DatabaseTransport) resolveConn() (*db.Connection, error) {
	c := d.conn
	if c == nil {
		c = db.Default()
	}
	if c == nil {
		return nil, errors.New("live: database connection is nil")
	}
	return c, nil
}

// ensureTable makes the table where it isn't there. It looks first: making what is there already is refused to a database
// user without that right, and PostgreSQL's CREATE INDEX IF NOT EXISTS waits for every transaction that is writing events.
func (d *DatabaseTransport) ensureTable(ctx context.Context, c *db.Connection) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.ensured {
		return nil
	}
	tables, err := c.Tables(ctx)
	if err != nil {
		return err
	}
	if !slices.Contains(tables, EventsTable) {
		err = c.CreateTable(ctx, EventsTable, func(t *db.TableBlueprint) {
			t.ID()
			t.String("channel", 191)
			t.String("event", 64).SetDefault("'change'")
			t.Text("payload").SetNullable()
			t.Integer("created_at")
			t.Index("channel", "id")
			t.Index("created_at")
		})
		if err == nil {
			err = d.startNumbers(ctx, c)
		}
		if err != nil {
			// Another process may have made it at the same moment
			if tables, lerr := c.Tables(ctx); lerr != nil || !slices.Contains(tables, EventsTable) {
				return err
			}
		}
	}
	// Inside a transaction the CREATE can still be rolled back: only remember it once it can't be.
	d.ensured = !c.InTransaction(ctx)
	return nil
}

// startNumbers lets the new table's own counter begin at the clock's milliseconds: a page that was open before may know
// numbers of an earlier table. (SQLite has no counter to set: see insert.)
func (d *DatabaseTransport) startNumbers(ctx context.Context, c *db.Connection) error {
	from := strconv.FormatInt(d.now().UnixMilli(), 10)
	var query string
	switch c.Dialect {
	case db.DialectPostgres:
		// Another process may have made the table a moment ago and stored events: with the lock, no number is taken
		// between looking at the counter and setting it
		return c.Transaction(ctx, func(ctx context.Context) error {
			if _, err := c.Exec(ctx, "LOCK TABLE "+EventsTable+" IN SHARE ROW EXCLUSIVE MODE"); err != nil {
				return err
			}
			_, err := c.Exec(ctx, "SELECT setval(pg_get_serial_sequence('"+EventsTable+"', 'id'), GREATEST("+from+", last_value)) FROM "+EventsTable+"_id_seq")
			return err
		})
	case db.DialectMySQL: // (never below the highest number in the table)
		query = "ALTER TABLE " + c.QuoteName(EventsTable) + " AUTO_INCREMENT = " + from
	case db.DialectSQLServer:
		query = "IF NOT EXISTS (SELECT 1 FROM " + EventsTable + ") DBCC CHECKIDENT ('" + EventsTable + "', RESEED, " + from + ") WITH NO_INFOMSGS"
	default:
		return nil
	}
	_, err := c.Exec(ctx, query)
	return err
}

// Publish stores the event and returns its number. (Manager.Publish waits for the end of a transaction of this
// connection first: a number that others can't see before the COMMIT would make pages pass over the event.)
func (d *DatabaseTransport) Publish(ctx context.Context, channel, event string, payload any) (int64, error) {
	c, err := d.resolveConn()
	if err != nil {
		return 0, err
	}
	var encoded any
	if payload != nil {
		b, err := jsonx.Marshal(payload)
		if err != nil {
			return 0, err
		}
		encoded = string(b)
	}
	if err := d.ensureTable(ctx, c); err != nil {
		return 0, err
	}
	id, err := d.insert(ctx, c, channel, event, encoded)
	if err != nil && !c.InTransaction(ctx) {
		// The database may be another one now (its file was replaced), without the table
		if tables, lerr := c.Tables(ctx); lerr == nil && !slices.Contains(tables, EventsTable) {
			d.mu.Lock()
			d.ensured = false
			d.mu.Unlock()
			if err = d.ensureTable(ctx, c); err == nil {
				id, err = d.insert(ctx, c, channel, event, encoded)
			}
		}
	}
	return id, err
}

func (d *DatabaseTransport) insert(ctx context.Context, c *db.Connection, channel, event string, payload any) (int64, error) {
	now := d.now()
	args := []any{channel, event, payload, now.Unix()}
	into := "INSERT INTO " + c.QuoteName(EventsTable)
	columns := c.QuoteName("channel") + ", " + c.QuoteName("event") + ", " + c.QuoteName("payload") + ", " + c.QuoteName("created_at")
	returned := ""
	switch c.Dialect {
	case db.DialectPostgres:
		returned = into + " (" + columns + ") VALUES ($1, $2, $3, $4) RETURNING " + c.QuoteName("id")
	case db.DialectSQLServer:
		returned = into + " (" + columns + ") OUTPUT INSERTED." + c.QuoteName("id") + " VALUES (@p1, @p2, @p3, @p4)"
	}
	if returned != "" {
		rows, err := c.QueryRows(ctx, returned, args...)
		if err != nil {
			return 0, err
		}
		if len(rows) == 0 {
			return 0, errors.New("live: the database gave the event no number")
		}
		return toInt64(rows[0]["id"]), nil
	}
	query := into + " (" + columns + ") VALUES (?, ?, ?, ?)"
	if c.Dialect == db.DialectSQLite {
		// The next number or the clock's, in one step: AUTOINCREMENT begins at 1 again in a new database file
		query = into + " (" + c.QuoteName("id") + ", " + columns + ") VALUES (MAX(?, (SELECT COALESCE(MAX(seq), 0) + 1 FROM sqlite_sequence" +
			" WHERE name = '" + EventsTable + "')), ?, ?, ?, ?)"
		args = append([]any{now.UnixMilli()}, args...)
	}
	res, err := c.Exec(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (d *DatabaseTransport) EventsSince(ctx context.Context, channels []string, since int64) ([]Event, int64, error) {
	if since < 0 {
		since = 0
	}
	if len(channels) == 0 {
		return nil, since, nil
	}
	c, err := d.resolveConn()
	if err != nil {
		return nil, since, err
	}

	chAny := make([]any, len(channels))
	for i, ch := range channels {
		chAny[i] = ch
	}
	var rows []map[string]any
	_, err = c.ReadTable(ctx, EventsTable, func() (err error) { // (reading makes no table)
		rows, err = c.Table(EventsTable).
			Select("id", "channel", "event", "payload", "created_at").
			Where("id", ">", since).
			WhereIn("channel", chAny).
			OrderBy("id", "ASC").
			Limit(defaultSinceLimit).
			Get(ctx)
		return err
	})
	if err != nil {
		return nil, since, err
	}

	cursor := since
	out := make([]Event, 0, len(rows))
	for _, r := range rows {
		id := toInt64(r["id"])
		if id > cursor {
			cursor = id
		}
		var payload any
		if raw, ok := r["payload"].(string); ok && raw != "" {
			_ = json.Unmarshal([]byte(raw), &payload)
		}
		out = append(out, Event{
			ID:        id,
			Channel:   fmt.Sprint(r["channel"]),
			Event:     fmt.Sprint(r["event"]),
			Payload:   payload,
			CreatedAt: toInt64(r["created_at"]),
		})
	}
	return out, cursor, nil
}

func (d *DatabaseTransport) Prune(ctx context.Context, retention time.Duration) (int64, error) {
	if retention < 0 {
		retention = 0
	}
	c, err := d.resolveConn()
	if err != nil {
		return 0, err
	}
	cutoff := d.now().Unix() - int64(retention.Seconds())
	var n int64
	_, err = c.ReadTable(ctx, EventsTable, func() error {
		res, err := c.Table(EventsTable).Where("created_at", "<=", cutoff).Delete(ctx)
		if err == nil && res != nil {
			n, _ = res.RowsAffected()
		}
		return err
	})
	return n, err
}

func (d *DatabaseTransport) HubConnectionFor(_ []string, _ time.Duration) *HubConnection {
	return nil
}

// LatestCursor returns the number of the newest event in the table, whichever process stored it; 0 without one.
func (d *DatabaseTransport) LatestCursor(ctx context.Context) (int64, error) {
	c, err := d.resolveConn()
	if err != nil {
		return 0, err
	}
	var rows []map[string]any
	_, err = c.ReadTable(ctx, EventsTable, func() (err error) {
		rows, err = c.Table(EventsTable).Select("id").OrderBy("id", "DESC").Limit(1).Get(ctx)
		return err
	})
	if err != nil || len(rows) == 0 {
		return 0, err
	}
	return toInt64(rows[0]["id"]), nil
}

func toInt64(v any) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case int:
		return int64(x)
	case float64:
		return int64(x)
	case string:
		n, _ := strconv.ParseInt(x, 10, 64)
		return n
	default:
		return 0
	}
}
