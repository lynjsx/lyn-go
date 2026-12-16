package cache

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

// ErrMiss is returned when a cache key does not exist or has expired.
var ErrMiss = errors.New("cache miss")

// Store is the unified cache driver interface (Memory, Database, Redis).
type Store interface {
	Get(ctx context.Context, key string) ([]byte, error)
	Put(ctx context.Context, key string, value []byte, ttl time.Duration) error
	Delete(ctx context.Context, key string) error
	Increment(ctx context.Context, key string, delta int64) (int64, error)
	Flush(ctx context.Context) error
}

// OpHook is invoked on cache operations for tracing/profiling.
type OpHook func(ctx context.Context, op, key string, hit bool, dur time.Duration)

var (
	defaultMu    sync.RWMutex
	defaultStore Store = NewMemoryStore()
	stores             = map[string]Store{"default": defaultStore}
	onOp         OpHook
)

// Default returns the active default cache Store.
func Default() Store {
	defaultMu.RLock()
	defer defaultMu.RUnlock()
	return defaultStore
}

// Use replaces the default cache Store (or a named store if name is provided).
func Use(store Store, name ...string) {
	defaultMu.Lock()
	defer defaultMu.Unlock()
	n := "default"
	if len(name) > 0 && name[0] != "" {
		n = name[0]
	}
	stores[n] = store
	if n == "default" {
		defaultStore = store
	}
}

// StoreByName returns a registered named cache store.
func StoreByName(name string) Store {
	defaultMu.RLock()
	defer defaultMu.RUnlock()
	if s, ok := stores[name]; ok {
		return s
	}
	return defaultStore
}

// SetOpHook attaches a tracing/metrics observer to cache operations.
func SetOpHook(hook OpHook) {
	defaultMu.Lock()
	defer defaultMu.Unlock()
	onOp = hook
}

func emitOp(ctx context.Context, op, key string, hit bool, start time.Time) {
	defaultMu.RLock()
	h := onOp
	defaultMu.RUnlock()
	if h != nil {
		h(ctx, op, key, hit, time.Since(start))
	}
}

// Fake installs a fresh isolated in-memory Store as Default and returns it for testing.
func Fake() *MemoryStore {
	ms := NewMemoryStore()
	Use(ms)
	return ms
}

// -----------------------------------------------------------------------------
// Typed generic helpers (Get[T], Put, Remember[T], Pull[T], Forget)

// PutValue JSON-marshals value and stores it in Default() for ttl (0 = no expiration).
func PutValue(ctx context.Context, key string, value any, ttl time.Duration) error {
	return PutOn(ctx, Default(), key, value, ttl)
}

// PutOn JSON-marshals value and stores it in store.
func PutOn(ctx context.Context, store Store, key string, value any, ttl time.Duration) error {
	start := time.Now()
	b, err := json.Marshal(value)
	if err != nil {
		return err
	}
	err = store.Put(ctx, key, b, ttl)
	emitOp(ctx, "put", key, err == nil, start)
	return err
}

// GetValue reads and JSON-unmarshals key from Default().
func GetValue[T any](ctx context.Context, key string) (T, bool, error) {
	return GetOn[T](ctx, Default(), key)
}

// GetOn reads and JSON-unmarshals key from store.
func GetOn[T any](ctx context.Context, store Store, key string) (T, bool, error) {
	var zero T
	start := time.Now()
	b, err := store.Get(ctx, key)
	if errors.Is(err, ErrMiss) {
		emitOp(ctx, "get", key, false, start)
		return zero, false, nil
	}
	if err != nil {
		emitOp(ctx, "get", key, false, start)
		return zero, false, err
	}
	var out T
	if err := json.Unmarshal(b, &out); err != nil {
		return zero, false, err
	}
	emitOp(ctx, "get", key, true, start)
	return out, true, nil
}

// Remember returns the cached value for key if present; otherwise computes it via fn,
// caches it for ttl, and returns it (matching Laravel Cache::remember).
func Remember[T any](ctx context.Context, key string, ttl time.Duration, fn func(ctx context.Context) (T, error)) (T, error) {
	return RememberOn(ctx, Default(), key, ttl, fn)
}

// RememberOn runs Remember against a specific Store.
func RememberOn[T any](ctx context.Context, store Store, key string, ttl time.Duration, fn func(ctx context.Context) (T, error)) (T, error) {
	if v, ok, err := GetOn[T](ctx, store, key); err == nil && ok {
		return v, nil
	}
	v, err := fn(ctx)
	if err != nil {
		return v, err
	}
	_ = PutOn(ctx, store, key, v, ttl)
	return v, nil
}

// Forget removes key from Default().
func Forget(ctx context.Context, key string) error {
	start := time.Now()
	err := Default().Delete(ctx, key)
	emitOp(ctx, "delete", key, true, start)
	return err
}

// Increment atomically adds delta to key in Default().
func Increment(ctx context.Context, key string, delta int64) (int64, error) {
	return Default().Increment(ctx, key, delta)
}

// -----------------------------------------------------------------------------
// MemoryStore (thread-safe, TTL-aware, bounded, supports key listing & tags)

type memItem struct {
	data      []byte
	expiresAt time.Time
	// lastUsed is the UnixNano of the last Get/Put; read and written atomically so
	// Get can refresh it under the read lock (sampled-LRU eviction).
	lastUsed atomic.Int64
}

func (it *memItem) expired(now time.Time) bool {
	return !it.expiresAt.IsZero() && !now.Before(it.expiresAt)
}

// memExpiredHook is a test seam run between observing an expired entry and deleting it.
var memExpiredHook func()

const (
	// minSweepInterval is the minimum number of writes between two amortised sweeps of
	// expired entries; the interval grows with the store size so the cost stays O(1) per write.
	minSweepInterval = 1024
	// evictionSamples is the number of entries sampled when evicting under MaxEntries.
	evictionSamples = 8
)

// MemoryStore is a fast, concurrent, TTL-aware in-memory cache Store.
//
// Expired entries are removed lazily on access and by an amortised sweep that runs
// after every max(1024, len) writes, so memory does not grow with dead keys. An optional
// entry limit (SetMaxEntries) bounds the store: when full, expired entries are swept
// first and then the least recently used of a small random sample is evicted.
type MemoryStore struct {
	mu         sync.RWMutex
	items      map[string]*memItem
	tags       map[string]map[string]bool // tag -> set of keys
	keyTags    map[string]map[string]bool // key -> set of tags (reverse index for pruning)
	maxEntries int
	writes     int
	sweepAt    int
	evictions  int64
}

// NewMemoryStore creates an empty, unbounded MemoryStore (see SetMaxEntries).
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		items:   make(map[string]*memItem),
		tags:    make(map[string]map[string]bool),
		keyTags: make(map[string]map[string]bool),
		sweepAt: minSweepInterval,
	}
}

// SetMaxEntries bounds the store to at most n entries (n <= 0 means unbounded) and
// evicts immediately if the store is already larger. It returns m for chaining.
func (m *MemoryStore) SetMaxEntries(n int) *MemoryStore {
	m.mu.Lock()
	defer m.mu.Unlock()
	if n < 0 {
		n = 0
	}
	m.maxEntries = n
	if n > 0 && len(m.items) > n {
		m.sweepLocked(time.Now())
		for len(m.items) > n {
			m.evictOneLocked()
		}
	}
	return m
}

// Len returns the number of stored entries, including expired ones not yet swept.
func (m *MemoryStore) Len() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.items)
}

// Evictions returns how many live entries were evicted because of MaxEntries.
func (m *MemoryStore) Evictions() int64 {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.evictions
}

func (m *MemoryStore) Get(_ context.Context, key string) ([]byte, error) {
	now := time.Now()
	m.mu.RLock()
	it, ok := m.items[key]
	if ok && !it.expired(now) {
		it.lastUsed.Store(now.UnixNano())
		cp := make([]byte, len(it.data))
		copy(cp, it.data)
		m.mu.RUnlock()
		return cp, nil
	}
	m.mu.RUnlock()
	if !ok {
		return nil, ErrMiss
	}
	if memExpiredHook != nil {
		memExpiredHook()
	}
	// Expired: re-check under the write lock so a value Put by another goroutine
	// between the two locks is never deleted.
	m.mu.Lock()
	if cur, ok := m.items[key]; ok && cur.expired(time.Now()) {
		m.removeLocked(key)
	}
	m.mu.Unlock()
	return nil, ErrMiss
}

func (m *MemoryStore) Put(_ context.Context, key string, value []byte, ttl time.Duration) error {
	cp := make([]byte, len(value))
	copy(cp, value)
	now := time.Now()
	var exp time.Time
	if ttl > 0 {
		exp = now.Add(ttl)
	}
	m.mu.Lock()
	m.setLocked(key, cp, exp, now)
	m.mu.Unlock()
	return nil
}

// setLocked stores an entry, running the amortised sweep and MaxEntries eviction. Caller holds m.mu.
func (m *MemoryStore) setLocked(key string, data []byte, exp time.Time, now time.Time) {
	m.writes++
	if m.writes >= m.sweepAt {
		m.sweepLocked(now)
	}
	old, exists := m.items[key]
	if exists && old.expired(now) {
		// An expired entry's tag memberships die with it.
		m.removeLocked(key)
		exists = false
	}
	if !exists && m.maxEntries > 0 && len(m.items) >= m.maxEntries {
		m.sweepLocked(now)
		for len(m.items) >= m.maxEntries {
			m.evictOneLocked()
		}
	}
	it := &memItem{data: data, expiresAt: exp}
	it.lastUsed.Store(now.UnixNano())
	m.items[key] = it
}

// sweepLocked removes every expired entry and reschedules the next sweep. Caller holds m.mu.
func (m *MemoryStore) sweepLocked(now time.Time) {
	for k, it := range m.items {
		if it.expired(now) {
			m.removeLocked(k)
		}
	}
	m.writes = 0
	m.sweepAt = len(m.items)
	if m.sweepAt < minSweepInterval {
		m.sweepAt = minSweepInterval
	}
}

// evictOneLocked evicts the least recently used entry among a small random sample. Caller holds m.mu.
func (m *MemoryStore) evictOneLocked() {
	victim := ""
	var oldest int64
	n := 0
	for k, it := range m.items {
		if lu := it.lastUsed.Load(); n == 0 || lu < oldest {
			victim, oldest = k, lu
		}
		n++
		if n >= evictionSamples {
			break
		}
	}
	m.removeLocked(victim)
	m.evictions++
}

// removeLocked deletes key and prunes it from every tag set. Caller holds m.mu.
func (m *MemoryStore) removeLocked(key string) {
	delete(m.items, key)
	for t := range m.keyTags[key] {
		if set := m.tags[t]; set != nil {
			delete(set, key)
			if len(set) == 0 {
				delete(m.tags, t)
			}
		}
	}
	delete(m.keyTags, key)
}

// PutTagged stores key associated with one or more cache tags so FlushTag clears the group.
// Tag membership is pruned automatically when the key is deleted, expires or is evicted.
func (m *MemoryStore) PutTagged(_ context.Context, key string, value []byte, ttl time.Duration, tags ...string) error {
	cp := make([]byte, len(value))
	copy(cp, value)
	now := time.Now()
	var exp time.Time
	if ttl > 0 {
		exp = now.Add(ttl)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.setLocked(key, cp, exp, now)
	for _, t := range tags {
		if m.tags[t] == nil {
			m.tags[t] = make(map[string]bool)
		}
		m.tags[t][key] = true
		if m.keyTags[key] == nil {
			m.keyTags[key] = make(map[string]bool)
		}
		m.keyTags[key][t] = true
	}
	return nil
}

// FlushTag invalidates all keys associated with tag.
func (m *MemoryStore) FlushTag(tag string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for k := range m.tags[tag] {
		m.removeLocked(k)
	}
	delete(m.tags, tag)
}

// TagCount returns the number of keys currently associated with tag (for inspection/tests).
func (m *MemoryStore) TagCount(tag string) int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.tags[tag])
}

func (m *MemoryStore) Delete(_ context.Context, key string) error {
	m.mu.Lock()
	m.removeLocked(key)
	m.mu.Unlock()
	return nil
}

// Increment adds delta to the integer stored at key (missing, expired or non-numeric
// values count as 0). A live key keeps its existing expiry; a new key never expires.
func (m *MemoryStore) Increment(_ context.Context, key string, delta int64) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	if it, ok := m.items[key]; ok && !it.expired(now) {
		var cur int64
		if n, err := strconv.ParseInt(string(it.data), 10, 64); err == nil {
			cur = n
		}
		next := cur + delta
		// Replace the slice (never mutate in place) and keep it.expiresAt untouched.
		it.data = []byte(strconv.FormatInt(next, 10))
		it.lastUsed.Store(now.UnixNano())
		return next, nil
	}
	m.setLocked(key, []byte(strconv.FormatInt(delta, 10)), time.Time{}, now)
	return delta, nil
}

func (m *MemoryStore) Flush(_ context.Context) error {
	m.mu.Lock()
	m.items = make(map[string]*memItem)
	m.tags = make(map[string]map[string]bool)
	m.keyTags = make(map[string]map[string]bool)
	m.writes = 0
	m.sweepAt = minSweepInterval
	m.mu.Unlock()
	return nil
}

// Keys returns all currently non-expired cache keys (for Lyn Studio inspection).
func (m *MemoryStore) Keys() []string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	now := time.Now()
	out := make([]string, 0, len(m.items))
	for k, it := range m.items {
		if !it.expired(now) {
			out = append(out, k)
		}
	}
	return out
}
