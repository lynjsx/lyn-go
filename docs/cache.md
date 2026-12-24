# `src/cache`: keep slow results for a while

```go
import "github.com/lynjsx/lyn-go/src/cache"
```

A [cache](glossary.md#cache) keeps the result of slow work (a heavy SQL query, a call to another
company's API) so the next request can reuse it instead of doing the work again. Each entry has a
**TTL** (time to live): after that long it disappears and the next request recomputes it.
`src/cache` gives you one API over four stores: in-memory (the default, nothing to set up), files,
your SQL database, and Redis. Use it for data that is slow to build and allowed to be a little out of
date. Don't use it as the only copy of anything important: a cache can be emptied at any time.

Words used on this page:

- **Key**: the name an entry is stored under, such as `"product:42"`. Same key, same entry.
- **Hit / miss**: a hit means the key was found; a miss means it was absent or expired.
- **Invalidation**: deleting a cached entry on purpose because the real data changed, so nobody
  reads the old copy until the TTL runs out.
- **Store**: where the entries live. The in-memory store is private to one running process; the
  file store is shared by the processes of one machine; the database and Redis stores by every server
  that connects to them.

**Contents:** [Quick start](#quick-start) · [Use cases](#use-cases) ·
[Common mistakes](#common-mistakes) · [FAQ](#faq) · [Reference](#reference)

## Quick start

A page that shows exchange rates. Getting the rates is slow (here a 0.5 s sleep stands in for an
API call), so the page caches them for 5 minutes. No setup is needed: the default store is
in-memory.

**File: `ui/pages/rates.lyng`** (the page at `/rates`)

```go
package pages

import (
	"context"
	"fmt"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/cache"
)

// FxRates is what we cache. Exported fields with json tags: cached values
// are stored as JSON, so only what encoding/json can see survives.
type FxRates struct {
	Base      string             `json:"base"`
	Values    map[string]float64 `json:"values"`
	FetchedAt time.Time          `json:"fetched_at"`
}

// fetchRates stands in for slow work: an external API call or a heavy SQL query.
func fetchRates(ctx context.Context) (FxRates, error) {
	time.Sleep(500 * time.Millisecond) // pretend this is slow
	return FxRates{
		Base:      "USD",
		Values:    map[string]float64{"EUR": 0.92, "GBP": 0.79, "JPY": 151.3},
		FetchedAt: time.Now(),
	}, nil
}

// Rates is the page at /rates.
func Rates() lyn.Node {
	lyn.PageTitle("Exchange rates")
	ctx := lyn.PageContext()

	// First visit: the key is missing, so Remember calls fetchRates and keeps
	// the result for 5 minutes. Every visit in those 5 minutes skips fetchRates.
	rates, err := cache.Remember(ctx, "fx:usd", 5*time.Minute, fetchRates)
	if err != nil {
		return <p>Rates are not available right now.</p>
	}

	codes := lyn.Keys(rates.Values) // sorted map keys, so the list order is stable
	return (
		<main>
			<h1>1 {rates.Base} =</h1>
			<ul>
				{lyn.Map(codes, func(code string) lyn.Node {
					return <li key={code}>{fmt.Sprintf("%.2f", rates.Values[code])} {code}</li>
				})}
			</ul>
			<p>Fetched at {rates.FetchedAt.Format("15:04:05")}. Reload: the time stays the same for 5 minutes.</p>
		</main>
	)
}
```

Run `lyn serve` and open `http://127.0.0.1:8080/rates`. The first load takes half a second; reloads
are instant and show the same "Fetched at" time until the 5 minutes are over.

`cache.Remember` is the pattern you will use most: "give me the value under this key; if it isn't
there, run this function, store its result for this long, and give me that". If the function
returns an error, nothing is cached and the error is returned to you.

## Use cases

### Cache a database row and clear it when it changes

Use this for data that is read far more often than it is written, such as product details.

**File: `shop/products.go`**

```go
package shop

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/lynjsx/lyn-go/src/cache"
	"github.com/lynjsx/lyn-go/src/db"
)

type Product struct {
	ID    int64   `json:"id"`
	Name  string  `json:"name"`
	Price float64 `json:"price"`
}

// productKey builds the cache key in ONE place, so reads and invalidation
// can never disagree about it.
func productKey(id int64) string {
	return fmt.Sprintf("product:%d", id)
}

// GetProduct reads through the cache: hit → no SQL; miss → SQL, then cached.
func GetProduct(ctx context.Context, id int64) (Product, error) {
	return cache.Remember(ctx, productKey(id), 10*time.Minute, func(ctx context.Context) (Product, error) {
		p, ok, err := db.NewRepo[Product](nil, "products").Find(ctx, id)
		if err != nil {
			return Product{}, err // errors are returned, never cached
		}
		if !ok {
			return Product{}, errors.New("product not found")
		}
		return p, nil
	})
}

// RenameProduct writes to the database first, then deletes the cached copy.
// The next GetProduct misses and reloads the new name.
func RenameProduct(ctx context.Context, id int64, name string) error {
	if _, err := db.Table("products").WhereEq("id", id).Update(ctx, map[string]any{"name": name}); err != nil {
		return err
	}
	return cache.Forget(ctx, productKey(id))
}
```

The order matters: update the database, **then** `Forget`. If you deleted the key first, a request
arriving in between could cache the old row again.

### Limit an action to N times per time window

Use this to stop abuse of actions such as "send me a password reset email": at most 3 per hour per
email address.

**File: `shop/ratelimit.go`**

```go
package shop

import (
	"context"
	"errors"
	"time"

	"github.com/lynjsx/lyn-go/src/cache"
)

// Allow reports whether key may do one more action in the current window,
// for example Allow(ctx, "reset-email:"+email, 3, time.Hour).
func Allow(ctx context.Context, key string, limit int64, window time.Duration) (bool, error) {
	store := cache.Default()
	_, err := store.Get(ctx, key)
	if errors.Is(err, cache.ErrMiss) {
		// First action in this window: start a counter at 0 that expires with
		// the window. (Two requests racing here can both reset it once; for a
		// limiter, being off by one at the start of a window is acceptable.)
		if err := store.Put(ctx, key, []byte("0"), window); err != nil {
			return false, err
		}
	} else if err != nil {
		return false, err
	}
	// Increment is atomic and keeps the expiry that Put set.
	n, err := store.Increment(ctx, key, 1)
	if err != nil {
		return false, err
	}
	return n <= limit, nil
}
```

```go
ok, err := shop.Allow(ctx, "reset-email:"+email, 3, time.Hour)
if err != nil {
	return err
}
if !ok {
	return lyn.NewRpcError("Too many requests, try again later", http.StatusTooManyRequests)
}
```

For a whole HTTP route, the `//lyn:ratelimit` directive (see [auth.md](auth.md)) is simpler. Use
the cache version for one action inside a function, or when several servers must share the count
(with the Redis or database store).

### Clear a group of keys at once with tags (in-memory store)

Use tags when many keys depend on the same data, for example every dashboard widget of one branch.

**File: `shop/tags.go`**

```go
package shop

import (
	"context"
	"encoding/json"
	"time"

	"github.com/lynjsx/lyn-go/src/cache"
)

// RememberTagged is cache.Remember plus tags. Tags only exist on the
// in-memory store, so on other stores it falls back to plain Remember.
func RememberTagged[T any](ctx context.Context, key string, ttl time.Duration, tags []string, fn func(context.Context) (T, error)) (T, error) {
	mem, ok := cache.Default().(*cache.MemoryStore)
	if !ok {
		return cache.Remember(ctx, key, ttl, fn)
	}
	if v, found, err := cache.GetValue[T](ctx, key); err == nil && found {
		return v, nil
	}
	v, err := fn(ctx)
	if err != nil {
		return v, err
	}
	b, err := json.Marshal(v) // same JSON encoding that PutValue uses
	if err != nil {
		return v, err
	}
	return v, mem.PutTagged(ctx, key, b, ttl, tags...)
}

// FlushTag deletes every key stored with the tag (in-memory store only).
func FlushTag(tag string) {
	if mem, ok := cache.Default().(*cache.MemoryStore); ok {
		mem.FlushTag(tag)
	}
}
```

```go
kpis, err := shop.RememberTagged(ctx, "branch:7:kpis", time.Minute, []string{"branch:7"}, loadKPIs)
// ...after any change to branch 7:
shop.FlushTag("branch:7") // every key tagged "branch:7" is gone
```

### Clear a group of keys on any store (versioned keys)

Redis and the database store have no tags. Instead, put a version number inside the keys and bump
it to "forget" the whole group.

**File: `shop/version.go`**

```go
package shop

import (
	"context"
	"fmt"
	"time"

	"github.com/lynjsx/lyn-go/src/cache"
)

// catalogKey puts the current catalog "version" inside every catalog key,
// e.g. "catalog:v3:category:7". Works on Memory, Database and Redis stores.
func catalogKey(ctx context.Context, rest string) (string, error) {
	// Increment by 0 reads the counter (a missing counter reads as 0).
	v, err := cache.Increment(ctx, "catalog:version", 0)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("catalog:v%d:%s", v, rest), nil
}

// CategoryProducts caches one category page under the current version.
func CategoryProducts(ctx context.Context, categoryID int64, load func(context.Context) ([]Product, error)) ([]Product, error) {
	key, err := catalogKey(ctx, fmt.Sprintf("category:%d", categoryID))
	if err != nil {
		return nil, err
	}
	return cache.Remember(ctx, key, time.Hour, load)
}

// InvalidateCatalog makes every old catalog key unreachable at once, by
// moving to the next version. Old entries simply expire after their TTL.
func InvalidateCatalog(ctx context.Context) error {
	_, err := cache.Increment(ctx, "catalog:version", 1)
	return err
}
```

### Choose the store per environment (memory, file, database or Redis)

Use this in `main.go` so your laptop uses memory and production uses a store shared by all servers.

**File: `main.go`**

```go
package main

import (
	"log"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/cache"
	"github.com/lynjsx/lyn-go/src/config"
	"github.com/lynjsx/lyn-go/src/db"
	_ "modernc.org/sqlite"
)

// setupCache picks the cache store from the CACHE_STORE environment variable.
func setupCache(conn *db.Connection) {
	switch config.Env("CACHE_STORE", "memory") {
	case "redis":
		// The prefix keeps this app's keys apart from other apps on the same
		// Redis, and lets Flush delete only our keys.
		cache.Use(cache.NewRedisStore(
			config.Env("REDIS_ADDR", "127.0.0.1:6379"),
			config.Env("REDIS_PASSWORD"), // "" when Redis has no password
			config.EnvInt("REDIS_DB", 0),
			"shop:"+config.Env("APP_ENV", "local")+":",
		))
	case "database":
		// Creates a _lyn_cache table on first use. Shared by every app server
		// that uses the same database.
		cache.Use(cache.NewDatabaseStore(conn))
	case "file":
		// Survives a restart without a database. Shared by the processes of
		// one machine.
		cache.Use(cache.NewFileStore("storage/cache"))
	default:
		// One copy per process. The limit stops it from growing without end.
		cache.Use(cache.NewMemoryStore().SetMaxEntries(50_000))
	}
}

func main() {
	_ = config.LoadEnv(".env")
	conn, err := db.Connect("sqlite", "file:app.db?_pragma=busy_timeout(5000)")
	if err != nil {
		log.Fatal(err)
	}
	setupCache(conn)
	lyn.FromConfig("lyn.json").MustRun()
}
```

```env
# .env in production (see config.md)
CACHE_STORE=redis
REDIS_ADDR=10.0.0.5:6379
REDIS_PASSWORD=change-me
APP_ENV=production
```

Your other code doesn't change: `cache.Remember`, `cache.Forget` and `cache.Increment` always use
whatever store `cache.Use` installed.

### Keep two stores side by side (named stores)

Use a named store when most data should be shared (Redis) but some should stay local to each
server, such as a parsed template or a small lookup table.

```go
// main.go
cache.Use(cache.NewRedisStore("127.0.0.1:6379", "", 0, "shop:")) // the default store
cache.Use(cache.NewMemoryStore().SetMaxEntries(1_000), "local")  // a second, named store

// anywhere
menu, err := cache.RememberOn(ctx, cache.StoreByName("local"), "menu", time.Hour, loadMenu)
_ = cache.PutOn(ctx, cache.StoreByName("local"), "banner", "Sale today", 10*time.Minute)
```

`StoreByName` returns the default store when no store has that name.

### Test code that uses the cache

Use `cache.Fake()` at the start of a test: it installs a fresh, empty in-memory store, so tests
don't see each other's keys, and returns it so you can look inside.

**File: `shop/products_test.go`**

```go
package shop

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/lynjsx/lyn-go/src/cache"
	"github.com/lynjsx/lyn-go/src/db"
	_ "modernc.org/sqlite"
)

func TestRenameClearsCache(t *testing.T) {
	ctx := context.Background()
	mem := cache.Fake() // empty in-memory store, installed as the default

	conn, err := db.Connect("sqlite", "file:"+filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.CreateTable(ctx, "products", func(tb *db.TableBlueprint) {
		tb.ID()
		tb.String("name")
		tb.Float("price")
	})
	_, _ = conn.Table("products").Insert(ctx, map[string]any{"name": "Sencha", "price": 4.5})

	if p, _ := GetProduct(ctx, 1); p.Name != "Sencha" {
		t.Fatalf("got %q", p.Name)
	}
	if len(mem.Keys()) != 1 { // "product:1" is cached now
		t.Fatalf("keys: %v", mem.Keys())
	}
	if err := RenameProduct(ctx, 1, "Gyokuro"); err != nil {
		t.Fatal(err)
	}
	if p, _ := GetProduct(ctx, 1); p.Name != "Gyokuro" {
		t.Fatalf("stale cache: got %q", p.Name)
	}
}
```

`lyntest.FakeAll(t)` (see [lyntest.md](lyntest.md)) fakes the cache together with the other
subsystems.

## Common mistakes

| Symptom | Cause | Fix |
|---|---|---|
| One user sees another user's data | The key doesn't include who the data belongs to (`"dashboard"` instead of `"dashboard:user:42"`). | Put every input that changes the result into the key: user id, tenant, language, page number. |
| Users see old data after an edit | Nothing deletes the cached copy when the data changes. | Call `cache.Forget(ctx, key)` after the write (see the first use case), or use a short TTL. |
| A field is empty or zero after a cache hit, but fine on a miss | Values are stored as JSON, and `encoding/json` skips unexported (lower-case) fields and fields tagged `json:"-"`. | Cache a struct with exported fields, or cache only the data you need. |
| After a deploy, cached values look wrong | The struct changed shape but old JSON is still in Redis or the database. | `Remember` recomputes when the old JSON can't be decoded, but compatible-but-different JSON decodes silently: add a version to the key (`"product:v2:42"`). |
| `Increment` starts from 0 again on a key you stored | `PutValue(ctx, k, "5", ttl)` stores the JSON string `"5"` (with quotes), which is not a number. | Store counters as numbers: `store.Put(ctx, k, []byte("5"), ttl)` or `cache.PutValue(ctx, k, 5, ttl)`. |
| A counter never expires | A key created by `Increment` has no TTL. | `Put` the key with a TTL first (see the rate-limit use case); `Increment` keeps that expiry. |
| Memory keeps growing | The in-memory store is unbounded by default and you cache many distinct keys. | `cache.Use(cache.NewMemoryStore().SetMaxEntries(n))`, and use TTLs. |
| Each server shows different data, and `Forget` on one server doesn't help the others | The in-memory store lives inside one process. | Use the database or Redis store when you run more than one server. |
| `FlushTag` does nothing in production | Tags exist only on `*cache.MemoryStore`. | Use versioned keys (see above) on Redis or the database store. |
| `Flush` on Redis deleted other apps' keys | The `RedisStore` prefix was empty, so `Flush` sent `FLUSHDB`. | Always pass a prefix such as `"myapp:"` to `NewRedisStore`. |
| `dial tcp 127.0.0.1:6379: connect: connection refused` | Redis isn't running or the address is wrong. | Start Redis or fix `REDIS_ADDR`; cache errors from `Remember` are ignored and the value is recomputed, but `Increment`/`Put` return the error. |

## FAQ

**What TTL should I pick?** Ask "how old may this data be when a user sees it?". Exchange rates:
minutes. A product page you clear on every edit: an hour or more. A TTL of `0` means "never
expires", which is rarely what you want.

**If 100 requests miss at the same moment, does the slow function run 100 times?** Yes.
`Remember` has no lock, so every request that misses runs `fn`. For very expensive work, refresh the
value from a background job ([queue.md](queue.md) or [schedule.md](schedule.md)) with
`cache.PutValue`, and let pages only read it.

**Is the Redis client production-ready?** It is a small pure-Go RESP2 client: it opens a new TCP
connection for each operation (no pool), supports `AUTH <password>` and `SELECT <db>`, and has no
TLS and no Redis ACL user names. It suits a Redis on a private network with moderate traffic. For
TLS, put a TLS proxy in front of Redis or implement `cache.Store` with the Redis library of your
choice: any type with the five `Store` methods works with `cache.Use`.

**Can I see what is cached?** Under `lyn serve`, **Overview → Cache** in Lyn Studio lists the
keys of the in-memory and the database store, with their size and end, and can forget them.
In code, `*cache.MemoryStore` has `Keys()`, `Len()` and `Evictions()`.

**Where is the database store's data?** In a table named `_lyn_cache` (or the name you pass to
`NewDatabaseStore(conn, "my_cache")`), created on first use. Expired rows are deleted when they are
read.

## Reference

### API

```go
var ErrMiss = errors.New("cache miss")

type Store interface {
    Get(ctx context.Context, key string) ([]byte, error) // ErrMiss when missing or expired
    Put(ctx context.Context, key string, value []byte, ttl time.Duration) error // ttl 0 = never expires
    Delete(ctx context.Context, key string) error
    Increment(ctx context.Context, key string, delta int64) (int64, error)
    Flush(ctx context.Context) error
}

type OpHook func(ctx context.Context, op, key string, hit bool, dur time.Duration)

func Use(store Store, name ...string) // no name (or "default") replaces Default()
func Default() Store                  // a MemoryStore until Use is called
func StoreByName(name string) Store   // falls back to Default()
func SetOpHook(hook OpHook)           // tracing/metrics observer (used by src/trace)

// Typed helpers on Default(); values are stored as JSON
func GetValue[T any](ctx context.Context, key string) (T, bool, error) // (zero, false, nil) on a miss
func PutValue(ctx context.Context, key string, value any, ttl time.Duration) error
func Remember[T any](ctx context.Context, key string, ttl time.Duration, fn func(ctx context.Context) (T, error)) (T, error)
func Forget(ctx context.Context, key string) error
func Increment(ctx context.Context, key string, delta int64) (int64, error)

// The same helpers on a specific store
func GetOn[T any](ctx context.Context, store Store, key string) (T, bool, error)
func PutOn(ctx context.Context, store Store, key string, value any, ttl time.Duration) error
func RememberOn[T any](ctx context.Context, store Store, key string, ttl time.Duration, fn func(ctx context.Context) (T, error)) (T, error)

// Drivers
func NewMemoryStore() *MemoryStore
func Fake() *MemoryStore // installs isolated MemoryStore as Default
func NewDatabaseStore(conn *db.Connection, table ...string) *DatabaseStore // table defaults to "_lyn_cache"
func NewFileStore(dir string) *FileStore // dir "" = "storage/cache"; keep it out of public folders
func NewRedisStore(addr, password string, dbNum int, prefix string) *RedisStore // addr "" = "127.0.0.1:6379"

type RedisStore struct {
    Addr     string
    Password string
    DB       int
    Prefix   string
    Timeout  time.Duration // dial + per-operation deadline (default 3s)
}

// MemoryStore tag & inspection methods
func (m *MemoryStore) PutTagged(ctx context.Context, key string, value []byte, ttl time.Duration, tags ...string) error
func (m *MemoryStore) FlushTag(tag string) // note: takes only tag (no context.Context)
func (m *MemoryStore) Keys() []string      // non-expired keys
func (m *MemoryStore) SetMaxEntries(n int) *MemoryStore // bound the store (0 = unbounded)
func (m *MemoryStore) Len() int            // includes expired entries not yet swept
func (m *MemoryStore) Evictions() int64
func (m *MemoryStore) TagCount(tag string) int

// Delete expired entries nobody reads any more; run it from a daily task
func (f *FileStore) PruneExpired(ctx context.Context) (int, error)
func (d *DatabaseStore) PruneExpired(ctx context.Context) (int, error)
```

`Remember`/`RememberOn` treat any read error (store down, JSON that no longer decodes) like a miss:
they call `fn` and try to store the new value. An error from storing it is ignored; an error from
`fn` is returned and nothing is cached.

### Semantics

- **Increment** adds `delta` to an integer value (missing, expired or non-numeric values count as 0).
  An existing live key **keeps its expiry** on every driver (so `Put(key, "0", time.Minute)` +
  `Increment` is a correct fixed-window rate limiter); a newly created counter never expires.
- **MemoryStore** removes expired entries lazily on read and with an amortised sweep (every
  `max(1024, len)` writes), so dead keys do not accumulate. `SetMaxEntries(n)` bounds the store:
  when full it first reclaims expired entries, then evicts the least recently used entry of a
  small random sample (approximate LRU, like Redis). Tag memberships are pruned when a key is
  deleted, expires, is evicted or is flushed through another tag. Values are copied on `Put` and
  `Get`, so changing a byte slice afterwards never changes the cache.
- **DatabaseStore** `Put` is a single atomic upsert (`ON CONFLICT` on SQLite 3.24+/Postgres,
  `ON DUPLICATE KEY UPDATE` on MySQL, `MERGE ... WITH (HOLDLOCK)` on SQL Server); it relies on the
  unique `cache_key` index the store creates. `Increment` runs in one transaction that locks the row
  (`BEGIN IMMEDIATE` on SQLite, `SELECT ... FOR UPDATE` on Postgres/MySQL, `UPDLOCK, HOLDLOCK` on
  SQL Server) and updates it in place, retrying a lost insert race up to 5 times. Values stay
  base64-encoded text, so existing tables need no migration. Expiry times are stored in whole
  seconds.
- **FileStore** keeps each entry in a file named after a hash of its key, readable by its owner only, and writes it
  with a rename, so a reader never sees half a value. `Put` and `Increment` take a lock file that other processes
  respect; one left by a process that died counts for 10 seconds.
- **RedisStore** `Flush` with a non-empty `Prefix` deletes only `Prefix*` keys (`SCAN MATCH` +
  batched `DEL`, glob characters in the prefix escaped). Only when `Prefix` is empty does it send
  `FLUSHDB`, which wipes the **whole selected Redis database**; always set a prefix when the
  database is shared.

### Short example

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
