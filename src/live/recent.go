package live

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strconv"
	"strings"

	"github.com/lynjsx/lyn-go/src/db"
	"github.com/lynjsx/lyn-go/src/jsonx"
)

// What Lyn Studio's Live Hub lists: the channels, and the events that the transport keeps. Reading them makes nothing,
// no table either.

// KeptEvent is an event as a transport keeps it: its payload is the JSON text.
type KeptEvent struct {
	ID        int64
	Channel   string
	Event     string
	Payload   string
	CreatedAt int64
}

// EventLister is an optional part of a Transport. Without it, Lyn Studio can't show the events of a transport of your
// own.
type EventLister interface {
	// RecentEvents lists the newest events on all channels, newest first, at most events of them, and the channels
	// of the newest 1,000 events, latest event first. It must not create or change anything. A payload may end after
	// its first 8 KiB.
	RecentEvents(ctx context.Context, events int) (newest []KeptEvent, channels []string, err error)
}

const (
	recentChannelEvents = 1000
	recentChannels      = 1000
	maxChannels         = 200
	recentPayload       = 8<<10 + 1 // one more than Studio shows, so that it sees that there is more
)

// ErrTooManyChannels is what a transport with a key for each channel answers instead of listing more than 1,000.
var ErrTooManyChannels = errors.New("More than 1000 channels: too many to list") //nolint:staticcheck // the contract's text

func payloadText(v any) string {
	b, err := jsonx.MarshalNoEscape(v)
	if err != nil {
		return "(can't be written as JSON: " + err.Error() + ")"
	}
	return string(b)
}

func recentOf(all []Event, events int) ([]KeptEvent, []string, error) {
	newest, channels, seen := []KeptEvent{}, []string{}, map[string]bool{}
	for i := len(all) - 1; i >= 0 && len(all)-i <= recentChannelEvents; i-- {
		ev := all[i]
		if len(newest) < events {
			newest = append(newest, KeptEvent{ev.ID, ev.Channel, ev.Event, payloadText(ev.Payload), ev.CreatedAt})
		}
		if !seen[ev.Channel] {
			seen[ev.Channel] = true
			channels = append(channels, ev.Channel)
		}
	}
	return newest, channels, nil
}

// RecentEvents implements EventLister.
func (m *MemoryTransport) RecentEvents(_ context.Context, events int) ([]KeptEvent, []string, error) {
	m.mu.RLock()
	all := append([]Event(nil), m.events[max(0, len(m.events)-recentChannelEvents):]...)
	m.mu.RUnlock()
	return recentOf(all, events)
}

// RecentEvents implements EventLister: the hub keeps none, these are what this process published.
func (m *MercureTransport) RecentEvents(_ context.Context, events int) ([]KeptEvent, []string, error) {
	m.mu.RLock()
	all := append([]Event(nil), m.recent...)
	m.mu.RUnlock()
	return recentOf(all, events)
}

// RecentEvents implements EventLister.
func (d *DatabaseTransport) RecentEvents(ctx context.Context, events int) ([]KeptEvent, []string, error) {
	c, err := d.resolveConn()
	if err != nil {
		return nil, nil, err
	}
	newest, channels, seen := []KeptEvent{}, []string{}, map[string]bool{}
	limited := func(columns string, n int) ([]map[string]any, error) {
		page := fmt.Sprintf(" ORDER BY %s DESC LIMIT %d", c.QuoteName("id"), n)
		if c.Dialect == db.DialectSQLServer {
			page = fmt.Sprintf(" ORDER BY %s DESC OFFSET 0 ROWS FETCH NEXT %d ROWS ONLY", c.QuoteName("id"), n)
		}
		return c.QueryRows(ctx, "SELECT "+columns+" FROM "+c.QuoteName(EventsTable)+page)
	}
	_, err = c.ReadTable(ctx, EventsTable, func() error {
		start := "SUBSTR"
		if c.Dialect == db.DialectSQLServer {
			start = "SUBSTRING"
		}
		columns := []string{c.QuoteName("id"), c.QuoteName("channel"), c.QuoteName("event"), c.QuoteName("created_at"),
			fmt.Sprintf("%s(%s, 1, %d) AS %s", start, c.QuoteName("payload"), recentPayload, c.QuoteName("payload"))}
		rows, err := limited(strings.Join(columns, ", "), events)
		if err != nil {
			return err
		}
		for _, r := range rows {
			ev := KeptEvent{ID: toInt64(r["id"]), Channel: fmt.Sprint(r["channel"]), Event: fmt.Sprint(r["event"]), Payload: "null", CreatedAt: toInt64(r["created_at"])}
			if text, ok := r["payload"].(string); ok && text != "" {
				ev.Payload = text
			}
			newest = append(newest, ev)
		}
		if rows, err = limited(c.QuoteName("channel"), recentChannelEvents); err != nil {
			return err
		}
		for _, r := range rows {
			if name := fmt.Sprint(r["channel"]); !seen[name] {
				seen[name] = true
				channels = append(channels, name)
			}
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return newest, channels, nil
}

// redisNewestScript answers, for each of KEYS (channels), its place and the ids of its newest ARGV[1] events.
const redisNewestScript = `local out = {}
for i, key in ipairs(KEYS) do
  local r = redis.call('ZREVRANGE', key, 0, tonumber(ARGV[1]) - 1, 'WITHSCORES')
  for j = 2, #r, 2 do out[#out + 1] = i .. ' ' .. r[j] end
end
return out`

var escapeRedisPattern = strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`, `]`, `\]`)

// RecentEvents implements EventLister.
func (r *RedisTransport) RecentEvents(ctx context.Context, events int) ([]KeptEvent, []string, error) {
	prefix := r.prefix + ":ch:"
	var keys []string
	found := map[string]bool{}
	for cursor := "0"; ; {
		res, err := r.cmd(ctx, "SCAN", cursor, "MATCH", escapeRedisPattern.Replace(prefix)+"*", "COUNT", "1000")
		if err != nil {
			return nil, nil, err
		}
		page, _ := res.([]any)
		if len(page) != 2 {
			return nil, nil, errors.New("redis: SCAN answered something else than a cursor and keys")
		}
		names, _ := page[1].([]any)
		for _, name := range names {
			if key, ok := name.(string); ok && !found[key] { // SCAN may give a key twice
				found[key] = true
				keys = append(keys, key)
			}
		}
		if len(keys) > recentChannels {
			return nil, nil, ErrTooManyChannels
		}
		if cursor, _ = page[0].(string); cursor == "0" || cursor == "" {
			break
		}
	}
	newest, channels := []KeptEvent{}, []string{}
	if len(keys) == 0 {
		return newest, channels, nil
	}
	res, err := r.cmd(ctx, append(append([]string{"EVAL", redisNewestScript, strconv.Itoa(len(keys))}, keys...), strconv.Itoa(events))...)
	if err != nil {
		return nil, nil, err
	}
	type kept struct {
		key string
		id  int64
	}
	var all []kept
	list, _ := res.([]any)
	for _, item := range list {
		text, _ := item.(string)
		place, score, _ := strings.Cut(text, " ")
		i, _ := strconv.Atoi(place)
		id, err := strconv.ParseFloat(score, 64)
		if i < 1 || i > len(keys) || err != nil {
			return nil, nil, errors.New("redis: the channels' newest events can't be read")
		}
		all = append(all, kept{keys[i-1], int64(id)})
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].id > all[j].id })
	seen := map[string]bool{}
	for i, k := range all {
		if name := strings.TrimPrefix(k.key, prefix); !seen[name] {
			seen[name] = true
			channels = append(channels, name)
		}
		if i >= events {
			continue
		}
		id := strconv.FormatInt(k.id, 10)
		res, err := r.cmd(ctx, "ZRANGEBYSCORE", k.key, id, id, "LIMIT", "0", "1")
		if err != nil {
			return nil, nil, err
		}
		members, _ := res.([]any)
		if len(members) == 0 {
			continue // gone since
		}
		var ev struct {
			Channel   string          `json:"channel"`
			Event     string          `json:"event"`
			Payload   json.RawMessage `json:"payload"`
			CreatedAt int64           `json:"createdAt"`
		}
		text, _ := members[0].(string)
		if err := json.Unmarshal([]byte(text), &ev); err != nil {
			ev.Channel, ev.Payload = strings.TrimPrefix(k.key, prefix), json.RawMessage(text) // shown as it is kept
		}
		if len(ev.Payload) == 0 {
			ev.Payload = json.RawMessage("null")
		}
		newest = append(newest, KeptEvent{k.id, ev.Channel, ev.Event, string(ev.Payload), ev.CreatedAt})
	}
	return newest, channels, nil
}

// ChannelInfo is a channel in Lyn Studio's Live Hub.
type ChannelInfo struct {
	Name        string
	Pattern     bool // "orders:{id}": stands for many channels
	Subscribers *int // streams that this process has open; nil when a hub has them
}

// Overview is what Lyn Studio's Live Hub shows.
type Overview struct {
	Transport string // memory, database, redis, mercure, or the name of the app's own type
	Shared    bool   // every process of the app sees these events, not only this one
	Channels  []ChannelInfo
	Events    []KeptEvent
}

// IsPattern reports whether name is a channel pattern with a parameter ("orders:{id}"), which nobody can publish to.
func IsPattern(name string) bool { return paramPlaceholderRe.MatchString(name) }

// CheckChannel is what Publish says about a channel's name.
func CheckChannel(name string) error {
	_, err := validateChannelName(name)
	return err
}

// HasChannel reports whether the app registered a channel, or a pattern, that name matches: only then a page can follow
// it.
func (m *Manager) HasChannel(name string) bool { return m.hasChannelMatching(strings.TrimSpace(name)) }

// Overview lists the channels (at most 200) and the newest events for Lyn Studio. others are the channels of another hub that have
// subscribers, with their number. When the events can't be read, the rest is there all the same.
func (m *Manager) Overview(ctx context.Context, events int, others map[string]int) (Overview, error) {
	m.mu.RLock()
	tr, hub := m.transport, m.hubURL != ""
	rules := append([]channelRule(nil), m.channels...)
	m.mu.RUnlock()

	out := Overview{}
	switch t := tr.(type) {
	case *MemoryTransport:
		out.Transport = "memory"
	case *DatabaseTransport:
		out.Transport, out.Shared = "database", true
	case *RedisTransport:
		out.Transport, out.Shared = "redis", true
		t.mu.Lock()
		hub = hub || t.hubURL != ""
		t.mu.Unlock()
	case *MercureTransport:
		out.Transport, hub = "mercure", true
	default:
		out.Transport = typeName(tr)
	}
	var kept []string
	var err error
	if lister, ok := tr.(EventLister); ok {
		out.Events, kept, err = lister.RecentEvents(ctx, events)
	} else {
		err = fmt.Errorf("the transport %s can't list its events: it has no RecentEvents method (live.EventLister)", out.Transport)
	}

	m.subMu.RLock()
	streams := make([]map[string]bool, 0, len(m.subs))
	for _, sub := range m.subs {
		streams = append(streams, sub.channels)
	}
	m.subMu.RUnlock()
	// The streams on the channels that match: those of live(), and those of the other hub
	count := func(matches func(string) bool) (n int) {
		for _, channels := range streams {
			for name := range channels {
				if matches(name) {
					n++
					break // one stream, whatever else it follows
				}
			}
		}
		for name, subscribers := range others {
			if matches(name) {
				n += subscribers
			}
		}
		return n
	}
	add := func(name string, pattern bool, matches func(string) bool) {
		if len(out.Channels) == maxChannels {
			return
		}
		c := ChannelInfo{Name: name, Pattern: pattern}
		if n := count(matches); !hub || n > 0 {
			c.Subscribers = &n
		}
		out.Channels = append(out.Channels, c)
	}
	listed := map[string]bool{}
	for _, rule := range rules {
		listed[rule.pattern] = true
		add(rule.pattern, len(rule.paramNames) > 0, rule.regex.MatchString)
	}
	followed := map[string]bool{}
	for _, channels := range streams {
		for name := range channels {
			followed[name] = true
		}
	}
	for name := range others {
		followed[name] = true
	}
	quiet := make([]string, 0, len(followed))
	for name := range followed {
		quiet = append(quiet, name)
	}
	sort.Strings(quiet)
	for _, name := range append(kept, quiet...) {
		if !listed[name] {
			listed[name] = true
			add(name, false, func(other string) bool { return other == name })
		}
	}
	return out, err
}

func typeName(v any) string {
	t := reflect.TypeOf(v)
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t == nil || t.Name() == "" {
		return "custom"
	}
	return t.Name()
}
