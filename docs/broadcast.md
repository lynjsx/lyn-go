# `src/broadcast`

```go
import "github.com/lyn-framework/lyn-go/src/broadcast"
```

Real-time pub/sub channels over zero-dependency RFC 6455 WebSockets (`/_lyn/ws`) and Server-Sent Events (`/_lyn/events`) with channel authorization.

## API

```go
var Default = NewHub()

func Publish(channel, event string, data any)

type Authorizer func(r *http.Request, channel string) bool

type Hub struct {
    Auth                Authorizer
    AllowedOrigins      []string      // extra browser origins; same-origin always allowed; "*" disables
    MaxConnections      int           // 0 = DefaultMaxConnections (10000), <0 = unlimited
    MaxConnectionsPerIP int           // 0 = DefaultMaxConnectionsPerIP (100), <0 = unlimited
    WriteTimeout        time.Duration // per-frame write deadline, 0 = 10s
}

// Helpers shared with src/live
func OriginAllowed(r *http.Request, allowed []string) bool
func HeaderHasToken(h http.Header, name, token string) bool
func ClientIP(r *http.Request) string
type ConnLimiter struct{ /* zero value ready */ }
func (l *ConnLimiter) Acquire(ip string, maxTotal, maxPerIP int) (release func(), status int)
func NewHub() *Hub
func (h *Hub) Publish(channel, event string, data any)
func (h *Hub) ServeHTTP(w http.ResponseWriter, r *http.Request) // handles WS upgrade and SSE
func (h *Hub) Stats() map[string]int
```

## Security

- **Cross-site WebSocket hijacking**: the `Origin` header is checked *before* `Auth` runs; a cross-site page gets `403` even when the victim's cookies would authorize the channel. Add trusted cross-origin front-ends to `AllowedOrigins`.
- **Handshake**: upgrades require `GET`, `Connection: Upgrade`, `Sec-WebSocket-Version: 13` (else `426`) and a valid 16-byte `Sec-WebSocket-Key`.
- **Framing (RFC 6455)**: client frames must be masked; RSV bits, reserved opcodes, fragmented or >125-byte control frames and broken continuation sequences close the socket with `1002`; messages over 1 MiB close with `1009`.
- **Writes** are serialised through one mutex, each frame is a single `Write`, and every write has a deadline, so a client that stops reading cannot pin a goroutine. Idle sockets that stop answering pings are dropped.
- **Caps**: total and per-IP connection limits answer `503` / `429` with `Retry-After`.

## Example

```go
broadcast.Default.Auth = func(r *http.Request, channel string) bool {
    return !strings.HasPrefix(channel, "private-") || auth.Default.User(r) != nil
}
mux.Handle("/_lyn/ws", broadcast.Default)
mux.Handle("/_lyn/events", broadcast.Default)

broadcast.Publish("orders", "created", map[string]any{"id": 42})
```
