package auth

import (
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
)

type rlWindow struct {
	count   int
	resetAt time.Time
}

// DefaultRateLimiterMaxKeys caps the number of live windows a RateLimiter tracks.
const DefaultRateLimiterMaxKeys = 100_000

const minSweepThreshold = 1024

// RateLimiter implements a thread-safe fixed-window rate limiter matching phpeir's RateLimit semantics.
// Expired windows are swept on insert (amortised O(1)) and the map is capped at MaxKeys.
type RateLimiter struct {
	mu      sync.Mutex
	windows map[string]*rlWindow
	// MaxKeys caps live windows (default DefaultRateLimiterMaxKeys). When full after a sweep,
	// an arbitrary window is evicted to make room.
	MaxKeys int
	sweepAt int
}

// DefaultRateLimiter is the package-level RateLimiter.
var DefaultRateLimiter = NewRateLimiter()

// NewRateLimiter creates a new RateLimiter.
func NewRateLimiter() *RateLimiter {
	return &RateLimiter{windows: make(map[string]*rlWindow), MaxKeys: DefaultRateLimiterMaxKeys, sweepAt: minSweepThreshold}
}

// Len returns the number of tracked windows (expired windows may linger until the next sweep).
func (rl *RateLimiter) Len() int {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	return len(rl.windows)
}

func (rl *RateLimiter) sweepLocked(now time.Time) {
	for k, w := range rl.windows {
		if now.After(w.resetAt) {
			delete(rl.windows, k)
		}
	}
	rl.sweepAt = 2 * len(rl.windows)
	if rl.sweepAt < minSweepThreshold {
		rl.sweepAt = minSweepThreshold
	}
}

func (rl *RateLimiter) makeRoomLocked(now time.Time) {
	maxKeys := rl.MaxKeys
	if maxKeys <= 0 {
		maxKeys = DefaultRateLimiterMaxKeys
	}
	if len(rl.windows) >= rl.sweepAt || len(rl.windows) >= maxKeys {
		rl.sweepLocked(now)
	}
	for k := range rl.windows {
		if len(rl.windows) < maxKeys {
			break
		}
		delete(rl.windows, k)
	}
}

// Hit increments key's counter for the window (max hits per decaySeconds) and writes X-RateLimit-* headers.
// Returns a 429 *lyn.RpcError when exceeded.
func (rl *RateLimiter) Hit(w http.ResponseWriter, key string, max int, decaySeconds int) error {
	if max <= 0 {
		return nil
	}
	if decaySeconds <= 0 {
		decaySeconds = 60
	}
	now := time.Now()

	rl.mu.Lock()
	if rl.windows == nil {
		rl.windows = make(map[string]*rlWindow)
	}
	win, ok := rl.windows[key]
	if !ok || now.After(win.resetAt) {
		if !ok {
			rl.makeRoomLocked(now)
		}
		win = &rlWindow{count: 0, resetAt: now.Add(time.Duration(decaySeconds) * time.Second)}
		rl.windows[key] = win
	}
	win.count++
	count := win.count
	resetAt := win.resetAt
	rl.mu.Unlock()

	rem := max - count
	if rem < 0 {
		rem = 0
	}
	if w != nil {
		w.Header().Set("X-RateLimit-Limit", strconv.Itoa(max))
		w.Header().Set("X-RateLimit-Remaining", strconv.Itoa(rem))
	}

	if count > max {
		retryAfter := int(time.Until(resetAt).Seconds()) + 1
		if retryAfter < 1 {
			retryAfter = 1
		}
		if w != nil {
			w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
		}
		return lyn.NewRpcError(fmt.Sprintf("Too many requests. Try again in %ds.", retryAfter), http.StatusTooManyRequests)
	}
	return nil
}

var trustedProxies atomic.Pointer[[]netip.Prefix]

// SetTrustedProxies configures the reverse proxies (IPs or CIDRs, e.g. "10.0.0.0/8", "127.0.0.1")
// whose X-Forwarded-For header ClientIP honours. With no trusted proxies (the default)
// X-Forwarded-For is ignored, because any client can forge it. Calling it with no arguments
// clears the list.
func SetTrustedProxies(cidrs ...string) error {
	out := make([]netip.Prefix, 0, len(cidrs))
	for _, c := range cidrs {
		c = strings.TrimSpace(c)
		if c == "" {
			continue
		}
		if strings.Contains(c, "/") {
			p, err := netip.ParsePrefix(c)
			if err != nil {
				return fmt.Errorf("auth: invalid trusted proxy %q: %w", c, err)
			}
			out = append(out, p.Masked())
			continue
		}
		a, err := netip.ParseAddr(c)
		if err != nil {
			return fmt.Errorf("auth: invalid trusted proxy %q: %w", c, err)
		}
		a = a.Unmap()
		out = append(out, netip.PrefixFrom(a, a.BitLen()))
	}
	if len(out) == 0 {
		trustedProxies.Store(nil)
		return nil
	}
	trustedProxies.Store(&out)
	return nil
}

func isTrustedProxy(list []netip.Prefix, ip string) bool {
	a, err := netip.ParseAddr(strings.TrimSpace(ip))
	if err != nil {
		return false
	}
	a = a.Unmap()
	for _, p := range list {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// ClientIP extracts the client IP from RemoteAddr (strips port). When the direct peer is a trusted
// proxy (see SetTrustedProxies), X-Forwarded-For is walked right-to-left and the first hop that is
// not itself a trusted proxy is returned.
func ClientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	lp := trustedProxies.Load()
	if lp == nil || !isTrustedProxy(*lp, host) {
		return host
	}
	var hops []string
	for _, v := range r.Header.Values("X-Forwarded-For") {
		for _, part := range strings.Split(v, ",") {
			if p := strings.TrimSpace(part); p != "" {
				hops = append(hops, p)
			}
		}
	}
	for i := len(hops) - 1; i >= 0; i-- {
		if _, err := netip.ParseAddr(hops[i]); err != nil {
			// Garbage in the chain: do not trust anything further left.
			return host
		}
		if !isTrustedProxy(*lp, hops[i]) {
			return hops[i]
		}
		host = hops[i]
	}
	return host
}

// ClientNetwork returns the key to limit a client by: its ClientIP, or for IPv6 the /64 network it is
// in. A single IPv6 customer owns at least a /64, so limiting single addresses would limit nothing.
func ClientNetwork(r *http.Request) string {
	return NetworkOf(ClientIP(r))
}

// NetworkOf returns the /64 network of an IPv6 address, and any other string unchanged.
func NetworkOf(ip string) string {
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return ip
	}
	a = a.Unmap().WithZone("")
	if a.Is4() {
		return a.String()
	}
	p, _ := a.Prefix(64)
	return p.String()
}
