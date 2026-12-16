# `src/live`

```go
import "github.com/lyn-framework/lyn-go/src/live"
```

Realtime reactive subscriptions for `.lyng` components (`lyn.Live(...)` and `lyn.LiveChannel(...)`) backed by deny-by-default channel authorization, opt-in SQL read/write tracking, multiplexed cursor polling with ETag `304 Not Modified`, native SSE (`?stream=1`), and pluggable Memory, SQL Database, pure-Go RESP2 Redis, Mercure Hub, and external Push Hub transports.

## Component Hooks (`lyn`)

```go
// 1-arg: auto-tracks watched DB tables read while computing initial (and re-runs the RPC on change)
items := lyn.Live(ListOrders(lyn.PageContext()))

// 2-arg: subscribes to an explicit channel and updates directly from published payloads (or RPC)
status := lyn.LiveChannel("job:" + jobID, initialStatus)
```

> **Note:** On pages without `lyn.Live` / `lyn.LiveChannel`, zero bytes of `live.js` are shipped. On live pages, `live.js` multiplexes all subscribed channels on the page into a single `/_lyn/live` connection with adaptive backoff (`1.5s -> 3s -> 5s -> 10s`), ±15% jitter, `ETag`/`304`, `visibilitychange` pause/resume, `BroadcastChannel` cross-tab sharing, and automatic SSE upgrade when a hub connection is returned.

## App Wiring

Mount `live.Default` onto `app.Live` and wire `lyn.LiveTracker` so 1-arg `lyn.Live(...)` automatically records watched DB table reads during SSR:

```go
app.Live = live.Default
// Importing src/live installs this hook automatically; shown here for custom trackers.
lyn.LiveTracker = func(ctx context.Context, fn func(ctx context.Context)) lyn.LiveTrackResult {
    chs, cur := live.Default.TrackReadsContext(ctx, fn)
    return lyn.LiveTrackResult{Channels: chs, Cursor: cur}
}
```

Inside the tracked call, every `lyn.PageContext()` in the `lyn.Live(...)` argument is the derived
context that carries the read tracker, so pass it down to your queries:

```go
orders := lyn.Live(ListOrders(lyn.PageContext())) // reads are attributed to this component
```

## Key Types & Globals

```go
const (
    DefaultPath = "/_lyn/live"
    EventsTable = "_lyn_live_events"
)

var Default = NewManager()

type ChannelGuard func(r *http.Request, params map[string]string) bool
type TableMapper func(ev db.WriteEvent) []string

type Event struct {
    ID        int64  `json:"id"`
    Channel   string `json:"channel"`
    Event     string `json:"event"`
    Payload   any    `json:"payload,omitempty"`
    CreatedAt int64  `json:"createdAt"`
}

type HubConnection struct {
    Hub    string `json:"hub,omitempty"`
    Token  string `json:"token,omitempty"`
    HubURL string `json:"hubUrl,omitempty"`
}

type Transport interface {
    Publish(ctx context.Context, channel, event string, payload any) (int64, error)
    EventsSince(ctx context.Context, channels []string, since int64) ([]Event, int64, error)
    Prune(ctx context.Context, retention time.Duration) (int64, error)
    HubConnectionFor(channels []string, ttl time.Duration) *HubConnection
}
```

## API

Every top-level function delegates to `live.Default` (or call the same methods on an isolated `live.NewManager()`).

```go
// Authorization & DB table watching (deny-by-default)
func NewManager() *Manager
func Channel(pattern string, guard ChannelGuard, autoWatch ...bool)
func Authorize(r *http.Request, channel string) bool
func Watch(table string, mapper ...TableMapper)
func TrackReads(ctx context.Context, fn func()) ([]string, int64)

// Publishing & lifecycle
func Publish(ctx context.Context, channel string, payload any, event ...string) (int64, error)
func SetRetention(d time.Duration)
func Prune(ctx context.Context, retention time.Duration) (int64, error)
func ServeHTTP(w http.ResponseWriter, r *http.Request)
func Stats() map[string]any
func Reset()

// Transports & Push Hubs
func UseTransport(t Transport)
func UseMemory()
func UseDatabase(conn *db.Connection)
func UseHub(hubURL, secret string) error
func UseRedis(addr, password string, dbNum int, prefix string, maxEvents int, ttl time.Duration) *RedisTransport
func UseMercure(hubURL, pubKey, subKey, topicPrefix string, private bool) *MercureTransport

// Transport constructors & helpers
func NewMemoryTransport(maxEvents ...int) *MemoryTransport
func NewDatabaseTransport(conn *db.Connection) *DatabaseTransport
func NewRedisTransport(addr, password string, dbNum int, prefix string, maxEvents int, ttl time.Duration) *RedisTransport
func (r *RedisTransport) WithHub(hubURL, secret string) *RedisTransport
func (r *RedisTransport) Close() error
func NewMercureTransport(hubURL, pubKey, subKey, topicPrefix string, private bool) *MercureTransport
func (m *MercureTransport) TopicFor(channel string) string

// Read tracking, origin & connection limits
func TrackReads(ctx context.Context, fn func()) ([]string, int64)
func (m *Manager) TrackReadsContext(ctx context.Context, fn func(ctx context.Context)) ([]string, int64)
func (m *Manager) SetAllowedOrigins(origins ...string)      // extra browser origins; "*" disables the check
func (m *Manager) SetConnectionLimits(total, perIP int)     // SSE caps (0 = default 10000 / 100, <0 = unlimited)

// Token & JWT helpers
func SignToken(channels []string, ttl time.Duration) (string, error)
func VerifyToken(token string) ([]string, error)
func SignJWT(claims map[string]any, secret string) (string, error)
func VerifyJWT(token, secret string) (map[string]any, error)
```

## HTTP Protocol (`GET /_lyn/live`)

- **Origin check first**: a browser `Origin` header must be same-origin (or listed via `SetAllowedOrigins`) before any channel guard runs, otherwise `403`. Requests without `Origin` (same-origin GETs, servers) pass.
- **Deny-by-default authorization**: Every channel requested via `?channels=orders,job:42` (max 32 channels) must match a registered `live.Channel(pattern, guard)` pattern and pass its `guard(r, params)` check; otherwise `/_lyn/live` returns `403 Forbidden`.
- **JSON cursor polling + ETag `304`**:
  - `GET /_lyn/live?channels=orders&since=12` returns `200 OK` with `{"cursor": 14, "events": [...]}` and a weak `ETag` (`Cache-Control: no-store`).
  - Sending `If-None-Match: <etag>` when no new events exist (and no push hub upgrade is configured) returns `304 Not Modified` with an empty body.
- **Native SSE streaming (`?stream=1`)**:
  - `GET /_lyn/live?channels=orders&since=12&stream=1` (or `Accept: text/event-stream`) replays missed events since `since` / `Last-Event-ID`, then streams live `id:` / `data:` frames over SSE with 25-second `: keepalive` comments.
  - SSE streams are capped per client IP and in total (`429` / `503` with `Retry-After`).
  - If a slow stream's in-process buffer overflows, the stream refetches from the transport (slightly behind its cursor, de-duplicated by event id) instead of silently skipping events; if the transport is unavailable it emits `event: resync`.

### Read tracking

`TrackReads` attributes DB reads only to the call that made them (exact context, or a context carrying the same `*http.Request`); there is no "last tracker" fallback. Prefer `TrackReadsContext`, whose `fn` receives a context carrying the tracker, so reads through derived contexts (transactions, timeouts) are attributed exactly.

### Hub tokens

Hub subscription tokens carry `"typ":"lyn-live-hub"` and their HMAC is domain-separated (`lyn-live-hub.v1.` prefix), so auth bearer tokens or OAuth state signed with the same secret can never be replayed as hub tokens. External hubs must verify with `live.VerifyToken` from the same release.

### Redis

`RedisTransport.Publish` allocates the id and appends the event in a single atomic `EVAL` Lua script (INCR + ZADD + trim + EXPIRE + PUBLISH), so a poller can never observe id N+1 before id N. Redis scripting (Redis ≥ 2.6) is required.

## Channel Authorization & Auto-Watching

When `autoWatch` is omitted or `true`, calling `live.Channel("orders", guard)` or `live.Channel("orders:{id}", guard)` automatically calls `live.Watch("orders")` (except `"job:{id}"` patterns). `live.Watch` attaches `db.SetWriteHook` so `Insert`, `Update`, `Upsert`, and `Delete` on that table automatically publish change events to `"<table>"` (and `"<table>:<id>"` when a matching row channel is registered).

Pass a custom `TableMapper` to `live.Watch` for tenant-scoped channels:

```go
live.Channel("orders", func(r *http.Request, _ map[string]string) bool {
    return auth.Default.User(r) != nil
})

live.Channel("orders:{id}", func(r *http.Request, params map[string]string) bool {
    u := auth.Default.User(r)
    return u != nil && ownsOrder(u.ID, params["id"])
})

live.Channel("job:{id}", func(r *http.Request, _ map[string]string) bool {
    return auth.Default.User(r) != nil
})

// Optional custom write-to-channel mapping
live.Watch("orders", func(ev db.WriteEvent) []string {
    chs := []string{"orders"}
    if ev.ID != nil {
        chs = append(chs, fmt.Sprintf("orders:%v", ev.ID))
    }
    return chs
})
```

## Publishing Manually & Scaling Transports

```go
// Manual publish (e.g. from a background job progress callback)
_, err := live.Publish(ctx, "job:"+jobID, map[string]any{
    "percent": 75,
    "message": "Generating PDF",
}, "progress")

// 1. SQL Database transport (multi-process persistence via _lyn_live_events)
live.UseDatabase(db.Default())

// 2. External Push Hub (HMAC-signed subscription token + POST /publish)
_ = live.UseHub("https://hub.example.com", config.Env("LIVE_HUB_SECRET"))

// 3. Pure-Go RESP2 Redis transport (sorted-set ring buffer + Pub/Sub)
live.UseRedis("127.0.0.1:6379", "", 0, "lyn:live", 500, time.Hour).
    WithHub("https://hub.example.com", config.Env("LIVE_HUB_SECRET"))

// 4. Pure-Go Mercure Hub transport (HS256 JWTs + direct EventSource upgrade)
live.UseMercure(
    "https://mercure.example.com/.well-known/mercure",
    config.Env("MERCURE_PUBLISHER_KEY"),
    config.Env("MERCURE_SUBSCRIBER_KEY"),
    "https://myapp.example.com/live/",
    true, // private topics
)
```
