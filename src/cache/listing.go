package cache

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/lynjsx/lyn-go/src/db"
)

// Entry describes one cached key for Lyn Studio: its name, size and expiry, never its value.
type Entry struct {
	Key       string `json:"key"`
	Bytes     int    `json:"bytes"`
	ExpiresAt *int64 `json:"expiresAt"` // Unix seconds, or null for no expiry
}

// Lister is implemented by stores that can list their keys (Memory and Database).
type Lister interface {
	Entries(ctx context.Context, limit int) ([]Entry, error)
}

// Entries lists up to limit live keys, sorted by name.
func (m *MemoryStore) Entries(_ context.Context, limit int) ([]Entry, error) {
	m.mu.RLock()
	now := time.Now()
	out := make([]Entry, 0, len(m.items))
	for k, it := range m.items {
		if it.expired(now) {
			continue
		}
		e := Entry{Key: k, Bytes: len(it.data)}
		if !it.expiresAt.IsZero() {
			exp := it.expiresAt.Unix()
			e.ExpiresAt = &exp
		}
		out = append(out, e)
	}
	m.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// Entries lists up to limit live keys, sorted by name.
func (d *DatabaseStore) Entries(ctx context.Context, limit int) ([]Entry, error) {
	now := time.Now().Unix()
	// (an expired row stays until its key is read, so there may be many: they are left out before the limit counts)
	q := d.Conn.Table(d.Table).WhereGroup(func(g *db.Query) *db.Query {
		return g.WhereEq("expires_at", 0).OrWhere("expires_at", ">=", now)
	}).OrderBy("cache_key", "ASC")
	if limit > 0 {
		q = q.Limit(limit)
	}
	out := []Entry{}
	var rows []map[string]any
	if _, err := d.Conn.ReadTable(ctx, d.Table, func() (err error) { // (looking doesn't make the table)
		rows, err = q.Get(ctx)
		return err
	}); err != nil {
		return nil, err
	}
	for _, row := range rows {
		e := Entry{Key: toStringValue(row["cache_key"]), Bytes: len(decodeValue(row["value"]))}
		if exp := toInt64(row["expires_at"]); exp > 0 {
			e.ExpiresAt = &exp
		}
		out = append(out, e)
	}
	return out, nil
}

func toStringValue(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case []byte:
		return string(t)
	case nil:
		return ""
	}
	return fmt.Sprint(v)
}
