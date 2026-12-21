package cache

import (
	"context"
	"fmt"
	"sort"
	"time"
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
	d.ensureTable(ctx)
	q := d.Conn.Table(d.Table).OrderBy("cache_key", "ASC")
	if limit > 0 {
		q = q.Limit(limit * 2) // expired rows are skipped below
	}
	rows, err := q.Get(ctx)
	if err != nil {
		return nil, err
	}
	now := time.Now().Unix()
	out := []Entry{}
	for _, row := range rows {
		exp := toInt64(row["expires_at"])
		if exp > 0 && now > exp {
			continue
		}
		e := Entry{Key: toStringValue(row["cache_key"]), Bytes: len(decodeValue(row["value"]))}
		if exp > 0 {
			e.ExpiresAt = &exp
		}
		out = append(out, e)
		if limit > 0 && len(out) >= limit {
			break
		}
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
