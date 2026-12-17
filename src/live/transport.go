package live

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	seq       int64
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
	return &MemoryTransport{
		maxEvents: capEvents,
		chCursor:  make(map[string]int64),
		now:       time.Now,
	}
}

func (m *MemoryTransport) Publish(_ context.Context, channel, event string, payload any) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.seq++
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
		if m.chCursor[ev.Channel] == ev.ID {
			delete(m.chCursor, ev.Channel)
		}
	}
}

func (m *MemoryTransport) EventsSince(_ context.Context, channels []string, since int64) ([]Event, int64, error) {
	if since < 0 {
		since = 0
	}
	if len(channels) == 0 {
		return nil, since, nil
	}

	m.mu.RLock()
	defer m.mu.RUnlock()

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
		return nil, since, nil
	}

	cursor := since
	var out []Event
	for _, ev := range m.events {
		if ev.ID <= since || !want[ev.Channel] {
			continue
		}
		out = append(out, ev)
		if ev.ID > cursor {
			cursor = ev.ID
		}
		if len(out) >= defaultSinceLimit {
			break
		}
	}
	return out, cursor, nil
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
	mu          sync.Mutex
	conn        *db.Connection
	ensured     bool
	cursor      int64
	fallbackSeq int64
	now         func() time.Time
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

func (d *DatabaseTransport) ensureTable(ctx context.Context, c *db.Connection) error {
	d.mu.Lock()
	if d.ensured {
		d.mu.Unlock()
		return nil
	}
	d.mu.Unlock()

	err := c.CreateTable(ctx, EventsTable, func(t *db.TableBlueprint) {
		t.ID()
		t.String("channel", 191)
		t.String("event", 64).SetDefault("'change'")
		t.Text("payload").SetNullable()
		t.Integer("created_at")
		t.Index("channel", "id")
		t.Index("created_at")
	})
	if err != nil {
		return err
	}

	// Inside a transaction the CREATE can still be rolled back: only remember it once it can't be.
	if !c.InTransaction(ctx) {
		d.mu.Lock()
		d.ensured = true
		d.mu.Unlock()
	}
	return nil
}

func (d *DatabaseTransport) Publish(ctx context.Context, channel, event string, payload any) (int64, error) {
	c, err := d.resolveConn()
	if err != nil {
		return 0, err
	}
	if err := d.ensureTable(ctx, c); err != nil {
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

	res, err := c.Table(EventsTable).Insert(ctx, map[string]any{
		"channel":    channel,
		"event":      event,
		"payload":    encoded,
		"created_at": d.now().Unix(),
	})
	if err != nil {
		return 0, err
	}

	var id int64
	if res != nil {
		if lid, lerr := res.LastInsertId(); lerr == nil && lid > 0 {
			id = lid
		}
	}
	d.mu.Lock()
	if id <= 0 {
		d.fallbackSeq++
		id = d.fallbackSeq
	}
	if id > d.cursor {
		d.cursor = id
	}
	d.mu.Unlock()
	return id, nil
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
	if err := d.ensureTable(ctx, c); err != nil {
		return nil, since, err
	}

	chAny := make([]any, len(channels))
	for i, ch := range channels {
		chAny[i] = ch
	}
	rows, err := c.Table(EventsTable).
		Select("id", "channel", "event", "payload", "created_at").
		Where("id", ">", since).
		WhereIn("channel", chAny).
		OrderBy("id", "ASC").
		Limit(defaultSinceLimit).
		Get(ctx)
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
	if err := d.ensureTable(ctx, c); err != nil {
		return 0, err
	}
	cutoff := d.now().Unix() - int64(retention.Seconds())
	res, err := c.Table(EventsTable).Where("created_at", "<=", cutoff).Delete(ctx)
	if err != nil {
		return 0, err
	}
	if res == nil {
		return 0, nil
	}
	n, _ := res.RowsAffected()
	return n, nil
}

func (d *DatabaseTransport) HubConnectionFor(_ []string, _ time.Duration) *HubConnection {
	return nil
}

// LatestCursor returns the highest known cursor from this DatabaseTransport.
func (d *DatabaseTransport) LatestCursor(ctx context.Context) (int64, error) {
	d.mu.Lock()
	cur := d.cursor
	d.mu.Unlock()
	if cur > 0 {
		return cur, nil
	}
	c, err := d.resolveConn()
	if err != nil {
		return 0, err
	}
	if err := d.ensureTable(ctx, c); err != nil {
		return 0, err
	}
	rows, err := c.Table(EventsTable).Select("id").OrderBy("id", "DESC").Limit(1).Get(ctx)
	if err != nil || len(rows) == 0 {
		return 0, err
	}
	id := toInt64(rows[0]["id"])
	d.mu.Lock()
	if id > d.cursor {
		d.cursor = id
	}
	d.mu.Unlock()
	return id, nil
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
