package broadcast

import (
	"bufio"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
)

// Message is the JSON envelope broadcast to WebSocket and SSE channel subscribers.
type Message struct {
	Channel string `json:"channel"`
	Event   string `json:"event"`
	Data    any    `json:"data"`
}

// Authorizer checks whether an incoming HTTP request is allowed to subscribe to a private/presence channel.
type Authorizer func(r *http.Request, channel string) bool

type subscriber struct {
	send chan []byte
}

// Default connection caps and timeouts. They are deliberately generous; tune them per Hub.
const (
	DefaultMaxConnections      = 10000
	DefaultMaxConnectionsPerIP = 100
	DefaultWriteTimeout        = 10 * time.Second
	DefaultReauthorizeEvery    = time.Minute
)

// Hub manages real-time pub/sub channels over zero-dependency RFC 6455 WebSockets (/_lyn/ws)
// and Server-Sent Events (/_lyn/events).
type Hub struct {
	mu       sync.RWMutex
	channels map[string]map[*subscriber]struct{}
	Auth     Authorizer

	// AllowedOrigins lists extra browser origins ("https://app.example.com") allowed to open
	// WebSocket / SSE connections. Same-origin requests (Origin host == Host) and requests
	// without an Origin header are always allowed. A single "*" entry disables the check.
	AllowedOrigins []string
	// MaxConnections caps concurrent WS+SSE connections (0 = DefaultMaxConnections, <0 = unlimited).
	MaxConnections int
	// MaxConnectionsPerIP caps concurrent connections per client IP (0 = default, <0 = unlimited).
	MaxConnectionsPerIP int
	// WriteTimeout bounds every WebSocket frame and SSE event write (0 = DefaultWriteTimeout).
	WriteTimeout time.Duration
	// ReauthorizeEvery is how often Auth is asked again whether an open private or presence
	// subscription is still allowed (0 = DefaultReauthorizeEvery, <0 = only when subscribing, which
	// Auth functions that accept a single-use ticket need).
	ReauthorizeEvery time.Duration

	limiter ConnLimiter
}

// Default is the global real-time Broadcast Hub.
var Default = NewHub()

var (
	ssePingInterval = 20 * time.Second
	wsPingInterval  = 25 * time.Second
	// wsReadTimeout bounds how long a WebSocket may stay silent (clients answer our pings).
	wsReadTimeout = func() time.Duration { return 2*wsPingInterval + 10*time.Second }
)

const maxWSMessage = 1 << 20

func NewHub() *Hub {
	return &Hub{
		channels: make(map[string]map[*subscriber]struct{}),
	}
}

// Publish sends event + data to every WebSocket and SSE subscriber listening on channel.
func Publish(channel, event string, data any) {
	Default.Publish(channel, event, data)
}

func (h *Hub) Publish(channel, event string, data any) {
	payload, err := json.Marshal(Message{
		Channel: channel,
		Event:   event,
		Data:    data,
	})
	if err != nil {
		return
	}
	h.mu.RLock()
	subs := h.channels[channel]
	for s := range subs {
		select {
		case s.send <- payload:
		default:
		}
	}
	h.mu.RUnlock()
}

// Stats returns active channels and subscriber counts (for Lyn Studio).
func (h *Hub) Stats() map[string]int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := make(map[string]int, len(h.channels))
	keys := make([]string, 0, len(h.channels))
	for k := range h.channels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		out[k] = len(h.channels[k])
	}
	return out
}

func (h *Hub) subscribe(channel string) *subscriber {
	sub := &subscriber{send: make(chan []byte, 32)}
	h.mu.Lock()
	if h.channels[channel] == nil {
		h.channels[channel] = make(map[*subscriber]struct{})
	}
	h.channels[channel][sub] = struct{}{}
	h.mu.Unlock()
	return sub
}

func (h *Hub) unsubscribe(channel string, sub *subscriber) {
	h.mu.Lock()
	if subs, ok := h.channels[channel]; ok {
		delete(subs, sub)
		if len(subs) == 0 {
			delete(h.channels, channel)
		}
	}
	h.mu.Unlock()
}

func (h *Hub) canSubscribe(r *http.Request, channel string) bool {
	if strings.HasPrefix(channel, "private-") || strings.HasPrefix(channel, "presence-") {
		if h.Auth == nil {
			return false
		}
		return h.Auth(r, channel)
	}
	return true
}

// ServeHTTP handles both WebSocket upgrades (`Upgrade: websocket`) and SSE (`Accept: text/event-stream`).
//
// Every request must pass an Origin check (same-origin or Hub.AllowedOrigins) BEFORE channel
// authorization so a third-party page cannot ride the victim's cookies (cross-site WebSocket hijacking).
func (h *Hub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	channel := strings.TrimSpace(r.URL.Query().Get("channel"))
	if channel == "" {
		http.Error(w, "missing ?channel= parameter", http.StatusBadRequest)
		return
	}
	if !OriginAllowed(r, h.AllowedOrigins) {
		http.Error(w, "origin not allowed", http.StatusForbidden)
		return
	}
	isWS := HeaderHasToken(r.Header, "Upgrade", "websocket")
	if isWS {
		if status, msg := validateWSHandshake(r); status != 0 {
			if status == http.StatusUpgradeRequired {
				w.Header().Set("Sec-WebSocket-Version", "13")
			}
			http.Error(w, msg, status)
			return
		}
	}
	if !h.canSubscribe(r, channel) {
		http.Error(w, "forbidden channel", http.StatusForbidden)
		return
	}
	release, status := h.limiter.Acquire(ClientIP(r), h.MaxConnections, h.MaxConnectionsPerIP)
	if status != 0 {
		w.Header().Set("Retry-After", "5")
		http.Error(w, http.StatusText(status), status)
		return
	}
	defer release()
	if isWS {
		h.serveWebSocket(w, r, channel)
		return
	}
	h.serveSSE(w, r, channel)
}

func (h *Hub) writeTimeout() time.Duration {
	if h.WriteTimeout > 0 {
		return h.WriteTimeout
	}
	return DefaultWriteTimeout
}

// reauthorizer returns a func that says whether r may stay subscribed to channel. It asks Auth at
// most once per ReauthorizeEvery, so that a sign-out or a lost permission ends an open stream.
func (h *Hub) reauthorizer(r *http.Request, channel string) func() bool {
	last := time.Now()
	return func() bool {
		every := h.ReauthorizeEvery
		if every == 0 {
			every = DefaultReauthorizeEvery
		}
		if every < 0 || time.Since(last) < every {
			return true
		}
		last = time.Now()
		return h.canSubscribe(r, channel)
	}
}

func (h *Hub) serveSSE(w http.ResponseWriter, r *http.Request, channel string) {
	if _, ok := w.(http.Flusher); !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-store")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	sub := h.subscribe(channel)
	defer h.unsubscribe(channel, sub)

	out := NewStreamWriter(w, h.writeTimeout())
	allowed := h.reauthorizer(r, channel)
	_, _ = fmt.Fprint(out, ": connected\n\n")
	if out.Flush() != nil {
		return
	}

	ping := time.NewTicker(ssePingInterval)
	defer ping.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case msg := <-sub.send:
			_, _ = fmt.Fprintf(out, "data: %s\n\n", msg)
		case <-ping.C:
			if !allowed() {
				return
			}
			_, _ = fmt.Fprint(out, ": ping\n\n")
		}
		if out.Flush() != nil {
			return
		}
	}
}

// StreamWriter writes a long-lived streaming response (SSE). Every write must reach the client within
// a timeout, so that one which stops reading can't hold its goroutine and connection forever.
type StreamWriter struct {
	w       http.ResponseWriter
	rc      *http.ResponseController
	timeout time.Duration
	err     error
}

// NewStreamWriter wraps w. Each Write and Flush gets timeout to complete (0 = DefaultWriteTimeout).
func NewStreamWriter(w http.ResponseWriter, timeout time.Duration) *StreamWriter {
	if timeout <= 0 {
		timeout = DefaultWriteTimeout
	}
	return &StreamWriter{w: w, rc: http.NewResponseController(w), timeout: timeout}
}

// Write sends p, or returns the error an earlier write ended with.
func (s *StreamWriter) Write(p []byte) (int, error) {
	if s.err != nil {
		return 0, s.err
	}
	_ = s.rc.SetWriteDeadline(time.Now().Add(s.timeout)) // not every ResponseWriter supports it
	n, err := s.w.Write(p)
	s.err = err
	return n, err
}

// Flush sends buffered data. It returns the first error since the stream began: the client is gone.
func (s *StreamWriter) Flush() error {
	if s.err != nil {
		return s.err
	}
	_ = s.rc.SetWriteDeadline(time.Now().Add(s.timeout))
	if err := s.rc.Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
		s.err = err
	}
	return s.err
}

// -----------------------------------------------------------------------------
// Origin checks, connection caps and header helpers (shared with src/live)

// OriginAllowed reports whether r's Origin header is acceptable: absent (non-browser or
// same-origin GET), equal to one of allowed ("*" allows all), or same host:port as r.Host.
// The literal "null" origin (sandboxed iframes, file://) is rejected unless "*" is allowed.
func OriginAllowed(r *http.Request, allowed []string) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return true
	}
	for _, a := range allowed {
		a = strings.TrimRight(strings.TrimSpace(a), "/")
		if a == "*" || (a != "" && strings.EqualFold(a, origin)) {
			return true
		}
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" || u.Scheme == "" {
		return false
	}
	return sameHostPort(u, r.Host)
}

func sameHostPort(origin *url.URL, reqHost string) bool {
	oHost, oPort := strings.ToLower(origin.Hostname()), origin.Port()
	if oPort == "" {
		switch strings.ToLower(origin.Scheme) {
		case "https", "wss":
			oPort = "443"
		default:
			oPort = "80"
		}
	}
	rHost, rPort := SplitHostPortLoose(reqHost)
	if rHost == "" || rHost != oHost {
		return false
	}
	if rPort == "" {
		// Host without port means "the default port of whatever scheme the client used"
		// (TLS may be terminated by a proxy), so accept either default port.
		return oPort == "80" || oPort == "443"
	}
	return rPort == oPort
}

// SplitHostPortLoose splits "host[:port]" / "[v6]:port" / "v6" into a lower-cased host
// (without brackets) and a possibly empty port.
func SplitHostPortLoose(hostport string) (string, string) {
	hostport = strings.TrimSpace(hostport)
	if h, p, err := net.SplitHostPort(hostport); err == nil {
		return strings.ToLower(h), p
	}
	return strings.ToLower(strings.Trim(hostport, "[]")), ""
}

// HeaderHasToken reports whether the comma-separated header name contains token (case-insensitive).
func HeaderHasToken(h http.Header, name, token string) bool {
	for _, v := range h.Values(name) {
		for _, part := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(part), token) {
				return true
			}
		}
	}
	return false
}

// ClientIP returns the host part of r.RemoteAddr (no proxy headers are trusted).
func ClientIP(r *http.Request) string {
	if h, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return h
	}
	return r.RemoteAddr
}

// NetworkOf returns the /64 network of an IPv6 address, and any other string unchanged. A single IPv6
// customer has at least a /64, so a limit per address would be no limit.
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

// ConnLimiter enforces total and per-IP caps on long-lived connections. The zero value is ready to use.
type ConnLimiter struct {
	mu    sync.Mutex
	total int
	perIP map[string]int
}

// Acquire reserves a connection slot for ip (IPv6 addresses count per /64 network). maxTotal / maxPerIP of 0 select the package
// defaults and negative values disable the cap. It returns a release func and status 0,
// or a nil release and 503 (total cap) / 429 (per-IP cap).
func (l *ConnLimiter) Acquire(ip string, maxTotal, maxPerIP int) (func(), int) {
	if maxTotal == 0 {
		maxTotal = DefaultMaxConnections
	}
	if maxPerIP == 0 {
		maxPerIP = DefaultMaxConnectionsPerIP
	}
	ip = NetworkOf(ip)
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.perIP == nil {
		l.perIP = make(map[string]int)
	}
	if maxTotal > 0 && l.total >= maxTotal {
		return nil, http.StatusServiceUnavailable
	}
	if maxPerIP > 0 && l.perIP[ip] >= maxPerIP {
		return nil, http.StatusTooManyRequests
	}
	l.total++
	l.perIP[ip]++
	var once sync.Once
	return func() {
		once.Do(func() {
			l.mu.Lock()
			l.total--
			if l.perIP[ip]--; l.perIP[ip] <= 0 {
				delete(l.perIP, ip)
			}
			l.mu.Unlock()
		})
	}, 0
}

// Active returns the current total number of reserved connection slots.
func (l *ConnLimiter) Active() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.total
}

// -----------------------------------------------------------------------------
// Zero-Dependency Pure-Go RFC 6455 WebSocket Implementation

const wsGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

// WebSocket close status codes (RFC 6455 §7.4.1).
const (
	wsCloseNormal          = 1000
	wsCloseProtocolError   = 1002
	wsClosePolicyViolation = 1008
	wsCloseTooBig          = 1009
)

func validateWSHandshake(r *http.Request) (int, string) {
	if r.Method != http.MethodGet {
		return http.StatusMethodNotAllowed, "websocket upgrade requires GET"
	}
	if !HeaderHasToken(r.Header, "Connection", "upgrade") {
		return http.StatusBadRequest, "missing Connection: Upgrade"
	}
	if strings.TrimSpace(r.Header.Get("Sec-WebSocket-Version")) != "13" {
		return http.StatusUpgradeRequired, "unsupported Sec-WebSocket-Version (need 13)"
	}
	key := strings.TrimSpace(r.Header.Get("Sec-WebSocket-Key"))
	if key == "" {
		return http.StatusBadRequest, "missing Sec-WebSocket-Key"
	}
	if raw, err := base64.StdEncoding.DecodeString(key); err != nil || len(raw) != 16 {
		return http.StatusBadRequest, "invalid Sec-WebSocket-Key"
	}
	return 0, ""
}

// wsConn serialises every frame write (data, ping, pong, close) through one mutex with a
// write deadline, so the reader and writer goroutines can never interleave frame bytes and a
// client that stops reading cannot pin a goroutine forever.
type wsConn struct {
	conn         net.Conn
	mu           sync.Mutex
	writeTimeout time.Duration
	readTimeout  time.Duration
}

func (c *wsConn) writeFrame(opcode byte, payload []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.writeTimeout > 0 {
		_ = c.conn.SetWriteDeadline(time.Now().Add(c.writeTimeout))
	}
	return writeWSFrame(c.conn, opcode, payload)
}

func (c *wsConn) writeClose(code uint16) error {
	var b [2]byte
	binary.BigEndian.PutUint16(b[:], code)
	return c.writeFrame(0x8, b[:])
}

func (h *Hub) serveWebSocket(w http.ResponseWriter, r *http.Request, channel string) {
	key := r.Header.Get("Sec-WebSocket-Key")
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "websocket hijack unsupported", http.StatusInternalServerError)
		return
	}
	conn, rw, err := hj.Hijack()
	if err != nil {
		return
	}
	defer conn.Close()

	timeout := h.writeTimeout()
	allowed := h.reauthorizer(r, channel)
	_ = conn.SetWriteDeadline(time.Now().Add(timeout))

	// Complete RFC 6455 opening handshake
	accept := computeWSAccept(key)
	_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Accept: " + accept + "\r\n\r\n")
	if err := rw.Flush(); err != nil {
		return
	}

	wc := &wsConn{conn: conn, writeTimeout: timeout, readTimeout: wsReadTimeout()}
	sub := h.subscribe(channel)
	defer h.unsubscribe(channel, sub)

	done := make(chan struct{})
	// Reader loop: handles client close & ping frames and enforces RFC 6455 framing rules.
	go func() {
		defer close(done)
		readClientWSFrames(wc, rw.Reader)
	}()

	ping := time.NewTicker(wsPingInterval)
	defer ping.Stop()

	for {
		select {
		case <-done:
			return
		case msg := <-sub.send:
			if err := wc.writeFrame(0x1, msg); err != nil {
				return
			}
		case <-ping.C:
			if !allowed() {
				_ = wc.writeClose(wsClosePolicyViolation)
				return
			}
			if err := wc.writeFrame(0x9, nil); err != nil {
				return
			}
		}
	}
}

func computeWSAccept(key string) string {
	sum := sha1.Sum([]byte(strings.TrimSpace(key) + wsGUID))
	return base64.StdEncoding.EncodeToString(sum[:])
}

// writeWSFrame encodes an unmasked server frame and writes header+payload with a single Write.
func writeWSFrame(w io.Writer, opcode byte, payload []byte) error {
	n := len(payload)
	buf := make([]byte, 0, n+10)
	buf = append(buf, 0x80|opcode) // FIN=1
	switch {
	case n < 126:
		buf = append(buf, byte(n))
	case n <= 65535:
		buf = append(buf, 126, byte(n>>8), byte(n))
	default:
		var lenBuf [8]byte
		binary.BigEndian.PutUint64(lenBuf[:], uint64(n))
		buf = append(buf, 127)
		buf = append(buf, lenBuf[:]...)
	}
	buf = append(buf, payload...)
	_, err := w.Write(buf)
	return err
}

// readClientWSFrames reads client frames until close/error. It enforces client masking,
// zero RSV bits, known opcodes, control frames with FIN=1 and <=125 bytes, a proper
// continuation sequence for fragmented messages, and a 1 MiB message cap. Protocol
// violations are answered with a Close frame (1002, or 1009 for oversized messages).
func readClientWSFrames(wc *wsConn, rd *bufio.Reader) {
	inFragment := false
	var msgLen uint64
	for {
		if wc.readTimeout > 0 {
			_ = wc.conn.SetReadDeadline(time.Now().Add(wc.readTimeout))
		}
		var h [2]byte
		if _, err := io.ReadFull(rd, h[:]); err != nil {
			return
		}
		fin := h[0]&0x80 != 0
		opcode := h[0] & 0x0F
		length := uint64(h[1] & 0x7F)
		isControl := opcode >= 0x8

		switch {
		case h[0]&0x70 != 0, h[1]&0x80 == 0: // RSV bits set or unmasked client frame
			_ = wc.writeClose(wsCloseProtocolError)
			return
		case opcode > 0x2 && opcode < 0x8, opcode > 0xA: // reserved opcodes
			_ = wc.writeClose(wsCloseProtocolError)
			return
		case isControl && (!fin || length > 125):
			_ = wc.writeClose(wsCloseProtocolError)
			return
		case !isControl && (opcode == 0x0) != inFragment:
			// Continuation without a started message, or a new data frame mid-message.
			_ = wc.writeClose(wsCloseProtocolError)
			return
		}

		if length == 126 {
			var b [2]byte
			if _, err := io.ReadFull(rd, b[:]); err != nil {
				return
			}
			length = uint64(binary.BigEndian.Uint16(b[:]))
		} else if length == 127 {
			var b [8]byte
			if _, err := io.ReadFull(rd, b[:]); err != nil {
				return
			}
			length = binary.BigEndian.Uint64(b[:])
		}
		if !isControl {
			msgLen += length
		}
		if length > maxWSMessage || msgLen > maxWSMessage {
			_ = wc.writeClose(wsCloseTooBig)
			return
		}
		var maskKey [4]byte
		if _, err := io.ReadFull(rd, maskKey[:]); err != nil {
			return
		}
		if !isControl {
			// Client->server data messages are ignored by the hub; only framing is tracked.
			if _, err := io.CopyN(io.Discard, rd, int64(length)); err != nil {
				return
			}
			inFragment = !fin
			if fin {
				msgLen = 0
			}
			continue
		}
		payload := make([]byte, length) // a control frame: at most 125 bytes
		if length > 0 {
			if _, err := io.ReadFull(rd, payload); err != nil {
				return
			}
			for i := range payload {
				payload[i] ^= maskKey[i%4]
			}
		}

		switch opcode {
		case 0x8: // Close: echo the status code (if any) and stop.
			code := uint16(wsCloseNormal)
			if len(payload) == 1 {
				code = wsCloseProtocolError
			} else if len(payload) >= 2 {
				code = binary.BigEndian.Uint16(payload[:2])
			}
			_ = wc.writeClose(code)
			return
		case 0x9: // Ping -> Pong
			if err := wc.writeFrame(0xA, payload); err != nil {
				return
			}
		}
	}
}
