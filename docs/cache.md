# `src/cache`

```go
import "github.com/lyn-framework/lyn-go/src/cache"
```

Unified caching with Memory (tagged), SQL Database (`_lyn_cache`), and zero-dependency pure-Go RESP2 Redis drivers.

## API

```go
var ErrMiss = errors.New("cache miss")

type Store interface {
    Get(ctx context.Context, key string) ([]byte, error)
    Put(ctx context.Context, key string, value []byte, ttl time.Duration) error
    Delete(ctx context.Context, key string) error
    Increment(ctx context.Context, key string, delta int64) (int64, error)
    Flush(ctx context.Context) error
}

func Use(store Store, name ...string)
func Default() Store
func StoreByName(name string) Store
func SetOpHook(hook OpHook)

func GetValue[T any](ctx context.Context, key string) (T, bool, error)
func PutValue(ctx context.Context, key string, value any, ttl time.Duration) error
func Remember[T any](ctx context.Context, key string, ttl time.Duration, fn func(ctx context.Context) (T, error)) (T, error)
func Forget(ctx context.Context, key string) error
func Increment(ctx context.Context, key string, delta int64) (int64, error)

func GetOn[T any](ctx context.Context, store Store, key string) (T, bool, error)
func PutOn(ctx context.Context, store Store, key string, value any, ttl time.Duration) error
func RememberOn[T any](ctx context.Context, store Store, key string, ttl time.Duration, fn func(ctx context.Context) (T, error)) (T, error)

// Drivers
func NewMemoryStore() *MemoryStore
func Fake() *MemoryStore // installs isolated MemoryStore as Default
func NewDatabaseStore(conn *db.Connection, table ...string) *DatabaseStore
func NewRedisStore(addr, password string, dbNum int, prefix string) *RedisStore

// MemoryStore tag & inspection methods
func (m *MemoryStore) PutTagged(ctx context.Context, key string, value []byte, ttl time.Duration, tags ...string) error
func (m *MemoryStore) FlushTag(tag string) // note: takes only tag (no context.Context)
func (m *MemoryStore) Keys() []string
func (m *MemoryStore) SetMaxEntries(n int) *MemoryStore // bound the store (0 = unbounded)
func (m *MemoryStore) Len() int
func (m *MemoryStore) Evictions() int64
func (m *MemoryStore) TagCount(tag string) int
```

## Semantics

- **Increment** adds `delta` to an integer value (missing, expired or non-numeric values count as 0).
  An existing live key **keeps its expiry** on every driver (so `Put(key, "0", time.Minute)` +
  `Increment` is a correct fixed-window rate limiter); a newly created counter never expires.
- **MemoryStore** removes expired entries lazily on read and with an amortised sweep (every
  `max(1024, len)` writes), so dead keys do not accumulate. `SetMaxEntries(n)` bounds the store:
  when full it first reclaims expired entries, then evicts the least recently used entry of a
  small random sample (approximate LRU, like Redis). Tag memberships are pruned when a key is
  deleted, expires, is evicted or is flushed through another tag.
- **DatabaseStore** `Put` is a single atomic upsert (`ON CONFLICT` on SQLite 3.24+/Postgres,
  `ON DUPLICATE KEY UPDATE` on MySQL, `MERGE ... WITH (HOLDLOCK)` on SQL Server); it relies on the
  unique `cache_key` index the store creates. `Increment` runs in one transaction that locks the row
  (`BEGIN IMMEDIATE` on SQLite, `SELECT ... FOR UPDATE` on Postgres/MySQL, `UPDLOCK, HOLDLOCK` on
  SQL Server) and updates it in place, retrying a lost insert race up to 5 times. Values stay
  base64-encoded text, so existing tables need no migration.
- **RedisStore** `Flush` with a non-empty `Prefix` deletes only `Prefix*` keys (`SCAN MATCH` +
  batched `DEL`, glob characters in the prefix escaped). Only when `Prefix` is empty does it send
  `FLUSHDB`, which wipes the **whole selected Redis database** — always set a prefix when the
  database is shared.

## Example

```go
products, err := cache.Remember(ctx, "catalog:featured", 5*time.Minute, func(ctx context.Context) ([]Product, error) {
    return productRepo.All(ctx)
})

// Tag-based invalidation on *cache.MemoryStore
if mem, ok := cache.Default().(*cache.MemoryStore); ok {
    _ = mem.PutTagged(ctx, "branch:kpis", payloadBytes, time.Minute, "branch", "dashboard")
    mem.FlushTag("branch")
}
```
