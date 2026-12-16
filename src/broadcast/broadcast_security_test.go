package broadcast

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func wsUpgradeReq(ch string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/_lyn/ws?channel="+ch, nil)
	r.Header.Set("Upgrade", "websocket")
	r.Header.Set("Connection", "keep-alive, Upgrade")
	r.Header.Set("Sec-WebSocket-Version", "13")
	r.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
	return r
}

func TestCrossSiteWebSocketHijackingRejectedBeforeAuth(t *testing.T) {
	hub := NewHub()
	authCalls := 0
	hub.Auth = func(*http.Request, string) bool { authCalls++; return true }

	for _, origin := range []string{"https://evil.example", "null", "://bad", "http://example.com:8081"} {
		r := wsUpgradeReq("private-orders")
		r.Host = "example.com:8080"
		r.Header.Set("Origin", origin)
		rec := httptest.NewRecorder()
		hub.ServeHTTP(rec, r)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("origin %q: expected 403, got %d", origin, rec.Code)
		}
	}
	// SSE is checked as well (EventSource withCredentials).
	sse := httptest.NewRequest(http.MethodGet, "/_lyn/events?channel=private-orders", nil)
	sse.Header.Set("Origin", "https://evil.example")
	rec := httptest.NewRecorder()
	hub.ServeHTTP(rec, sse)
	if rec.Code != http.StatusForbidden || authCalls != 0 {
		t.Fatalf("expected SSE 403 without calling Auth, got %d authCalls=%d", rec.Code, authCalls)
	}
}

func TestOriginAllowedMatrix(t *testing.T) {
	mk := func(host, origin string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Host = host
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		return r
	}
	cases := []struct {
		host, origin string
		allowed      []string
		want         bool
	}{
		{"example.com", "", nil, true},
		{"example.com", "https://example.com", nil, true},
		{"example.com", "http://example.com", nil, true},
		{"example.com", "https://example.com:8443", nil, false},
		{"example.com:8080", "http://EXAMPLE.com:8080", nil, true},
		{"example.com:443", "https://example.com", nil, true},
		{"example.com:8080", "http://example.com", nil, false},
		{"[::1]:8080", "http://[::1]:8080", nil, true},
		{"example.com", "https://other.example", []string{"https://other.example/"}, true},
		{"example.com", "https://other.example", []string{"", "https://x.example"}, false},
		{"example.com", "null", []string{"*"}, true},
		{"example.com", "null", nil, false},
		{"", "https://example.com", nil, false},
		{"example.com", "wss://example.com", nil, true},
	}
	for _, c := range cases {
		if got := OriginAllowed(mk(c.host, c.origin), c.allowed); got != c.want {
			t.Errorf("OriginAllowed(host=%q origin=%q allowed=%v) = %v, want %v", c.host, c.origin, c.allowed, got, c.want)
		}
	}
}

func TestWebSocketHandshakeValidation(t *testing.T) {
	hub := NewHub()
	check := func(name string, mutate func(r *http.Request), want int) {
		t.Helper()
		r := wsUpgradeReq("news")
		mutate(r)
		rec := httptest.NewRecorder()
		hub.ServeHTTP(rec, r)
		if rec.Code != want {
			t.Fatalf("%s: expected %d, got %d", name, want, rec.Code)
		}
	}
	check("no Connection: Upgrade", func(r *http.Request) { r.Header.Set("Connection", "keep-alive") }, http.StatusBadRequest)
	check("old version", func(r *http.Request) { r.Header.Set("Sec-WebSocket-Version", "8") }, http.StatusUpgradeRequired)
	check("bad key", func(r *http.Request) { r.Header.Set("Sec-WebSocket-Key", "c2hvcnQ=") }, http.StatusBadRequest)
	check("POST", func(r *http.Request) { r.Method = http.MethodPost }, http.StatusMethodNotAllowed)

	r := wsUpgradeReq("news")
	r.Header.Set("Sec-WebSocket-Version", "8")
	rec := httptest.NewRecorder()
	hub.ServeHTTP(rec, r)
	if rec.Header().Get("Sec-WebSocket-Version") != "13" {
		t.Fatalf("expected Sec-WebSocket-Version: 13 hint on 426")
	}
}

func TestConnLimiterCapsAndRelease(t *testing.T) {
	var l ConnLimiter
	rel1, st := l.Acquire("1.1.1.1", 2, 1)
	if st != 0 {
		t.Fatalf("first acquire: %d", st)
	}
	if _, st := l.Acquire("1.1.1.1", 2, 1); st != http.StatusTooManyRequests {
		t.Fatalf("expected 429 per-IP, got %d", st)
	}
	rel2, st := l.Acquire("2.2.2.2", 2, 1)
	if st != 0 {
		t.Fatalf("second ip acquire: %d", st)
	}
	if _, st := l.Acquire("3.3.3.3", 2, 1); st != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 total, got %d", st)
	}
	rel1()
	rel1() // idempotent
	rel2()
	if l.Active() != 0 {
		t.Fatalf("expected 0 active, got %d", l.Active())
	}
	// Defaults (0) and unlimited (<0)
	var d ConnLimiter
	for i := 0; i < DefaultMaxConnectionsPerIP; i++ {
		if _, st := d.Acquire("9.9.9.9", 0, 0); st != 0 {
			t.Fatalf("default acquire %d failed: %d", i, st)
		}
	}
	if _, st := d.Acquire("9.9.9.9", 0, 0); st != http.StatusTooManyRequests {
		t.Fatalf("expected default per-IP cap, got %d", st)
	}
	if _, st := d.Acquire("9.9.9.9", -1, -1); st != 0 {
		t.Fatalf("expected unlimited acquire, got %d", st)
	}
}

func TestHubConnectionCapsOverHTTP(t *testing.T) {
	hub := NewHub()
	hub.MaxConnectionsPerIP = 1
	srv := httptest.NewServer(hub)
	defer srv.Close()

	resp1, err := http.Get(srv.URL + "/_lyn/events?channel=cap")
	if err != nil {
		t.Fatal(err)
	}
	defer resp1.Body.Close()
	_, _ = bufio.NewReader(resp1.Body).ReadString('\n')

	resp2, err := http.Get(srv.URL + "/_lyn/events?channel=cap")
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("expected 429 for second SSE from same IP, got %d", resp2.StatusCode)
	}

	hub.MaxConnectionsPerIP = -1
	hub.MaxConnections = 1
	resp3, err := http.Get(srv.URL + "/_lyn/events?channel=cap")
	if err != nil {
		t.Fatal(err)
	}
	resp3.Body.Close()
	if resp3.StatusCode != http.StatusServiceUnavailable || resp3.Header.Get("Retry-After") == "" {
		t.Fatalf("expected 503 with Retry-After at total cap, got %d", resp3.StatusCode)
	}
}

// countingWriter records each Write call so we can assert one Write per frame.
type countingWriter struct {
	mu     sync.Mutex
	writes int
	buf    bytes.Buffer
}

func (c *countingWriter) Write(b []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.writes++
	return c.buf.Write(b)
}

func TestWriteWSFrameSingleWrite(t *testing.T) {
	for _, n := range []int{0, 5, 300, 70000} {
		cw := &countingWriter{}
		if err := writeWSFrame(cw, 0x1, bytes.Repeat([]byte("x"), n)); err != nil {
			t.Fatal(err)
		}
		if cw.writes != 1 {
			t.Fatalf("payload %d: expected exactly 1 Write, got %d", n, cw.writes)
		}
	}
}

type pipeWriterConn struct {
	net.Conn
	w *countingWriter
}

func (p pipeWriterConn) Write(b []byte) (int, error)      { return p.w.Write(b) }
func (p pipeWriterConn) SetWriteDeadline(time.Time) error { return nil }
func (p pipeWriterConn) SetReadDeadline(time.Time) error  { return nil }
func (p pipeWriterConn) SetDeadline(time.Time) error      { return nil }
func (p pipeWriterConn) Close() error                     { return nil }
func (p pipeWriterConn) LocalAddr() net.Addr              { return nil }
func (p pipeWriterConn) RemoteAddr() net.Addr             { return nil }
func (p pipeWriterConn) Read(b []byte) (int, error)       { return 0, io.EOF }

func TestConcurrentFrameWritesNeverInterleave(t *testing.T) {
	cw := &countingWriter{}
	wc := &wsConn{conn: pipeWriterConn{w: cw}, writeTimeout: time.Second}
	payload := bytes.Repeat([]byte("d"), 200)
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(2)
		go func() { defer wg.Done(); _ = wc.writeFrame(0x1, payload) }()
		go func() { defer wg.Done(); _ = wc.writeFrame(0xA, []byte("pong")) }()
	}
	wg.Wait()
	rd := bufio.NewReader(bytes.NewReader(cw.buf.Bytes()))
	frames := 0
	for {
		var h [2]byte
		if _, err := io.ReadFull(rd, h[:]); err != nil {
			break
		}
		n := int(h[1] & 0x7F)
		if n == 126 {
			var ext [2]byte
			_, _ = io.ReadFull(rd, ext[:])
			n = int(binary.BigEndian.Uint16(ext[:]))
		}
		body := make([]byte, n)
		if _, err := io.ReadFull(rd, body); err != nil {
			t.Fatalf("frame %d truncated: %v", frames, err)
		}
		switch h[0] {
		case 0x81:
			if !bytes.Equal(body, payload) {
				t.Fatalf("interleaved text frame %d", frames)
			}
		case 0x8A:
			if string(body) != "pong" {
				t.Fatalf("interleaved pong frame %d", frames)
			}
		default:
			t.Fatalf("corrupted frame header %x at frame %d", h, frames)
		}
		frames++
	}
	if frames != 100 {
		t.Fatalf("expected 100 intact frames, got %d", frames)
	}
}

func TestStalledClientWriteDeadlineReleasesGoroutine(t *testing.T) {
	hub := NewHub()
	hub.WriteTimeout = 50 * time.Millisecond
	sConn, cConn := net.Pipe() // writes block until the client reads; the client never does
	defer cConn.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		hub.ServeHTTP(&hijackMockRW{
			hdr:  make(http.Header),
			conn: sConn,
			rw:   bufio.NewReadWriter(bufio.NewReader(sConn), bufio.NewWriter(&bytes.Buffer{})),
		}, wsUpgradeReq("stall"))
	}()
	for i := 0; i < 100 && hub.Stats()["stall"] == 0; i++ {
		time.Sleep(5 * time.Millisecond)
	}
	hub.Publish("stall", "evt", "payload")
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("serveWebSocket stayed blocked on a client that stopped reading")
	}
	if hub.limiter.Active() != 0 {
		t.Fatalf("expected connection slot released, got %d", hub.limiter.Active())
	}
}

func maskedFrame(b0 byte, payload []byte, lenOverride int) []byte {
	out := []byte{b0}
	n := len(payload)
	if lenOverride >= 0 {
		out = append(out, 0x80|byte(lenOverride))
	} else {
		out = append(out, 0x80|byte(n))
	}
	out = append(out, 0, 0, 0, 0) // zero mask key keeps payload as-is
	return append(out, payload...)
}

// runReader feeds raw client bytes to readClientWSFrames and returns what the server wrote.
func runReader(t *testing.T, raw []byte) []byte {
	t.Helper()
	cw := &countingWriter{}
	wc := &wsConn{conn: pipeWriterConn{w: cw}}
	readClientWSFrames(wc, bufio.NewReader(bytes.NewReader(raw)))
	return cw.buf.Bytes()
}

func closeCode(t *testing.T, out []byte) uint16 {
	t.Helper()
	if len(out) < 4 || out[0] != 0x88 {
		t.Fatalf("expected a Close frame, got %x", out)
	}
	return binary.BigEndian.Uint16(out[len(out)-2:])
}

func TestReadClientFramesProtocolEnforcement(t *testing.T) {
	cases := []struct {
		name string
		raw  []byte
		code uint16
	}{
		{"unmasked", []byte{0x81, 0x02, 'h', 'i'}, wsCloseProtocolError},
		{"rsv bits", maskedFrame(0x81|0x40, []byte("hi"), -1), wsCloseProtocolError},
		{"reserved data opcode", maskedFrame(0x83, nil, -1), wsCloseProtocolError},
		{"reserved control opcode", maskedFrame(0x8B, nil, -1), wsCloseProtocolError},
		{"fragmented control", maskedFrame(0x09, []byte("p"), -1), wsCloseProtocolError},
		{"control >125", maskedFrame(0x89, nil, 126), wsCloseProtocolError},
		{"orphan continuation", maskedFrame(0x80, []byte("x"), -1), wsCloseProtocolError},
		{"data frame mid-fragment", append(maskedFrame(0x01, []byte("a"), -1), maskedFrame(0x81, []byte("b"), -1)...), wsCloseProtocolError},
		{"close with 1-byte body", maskedFrame(0x88, []byte{1}, -1), wsCloseProtocolError},
		{"close echo code", maskedFrame(0x88, []byte{0x03, 0xE9}, -1), 1001},
		{"empty close", maskedFrame(0x88, nil, -1), wsCloseNormal},
	}
	for _, c := range cases {
		if got := closeCode(t, runReader(t, c.raw)); got != c.code {
			t.Fatalf("%s: expected close %d, got %d", c.name, c.code, got)
		}
	}

	// Oversized single frame -> 1009
	big := []byte{0x82, 0x80 | 127, 0, 0, 0, 0, 0, 0x10, 0, 1}
	if got := closeCode(t, runReader(t, big)); got != wsCloseTooBig {
		t.Fatalf("expected 1009 for oversized frame, got %d", got)
	}
	// Fragmented message whose total exceeds the cap -> 1009
	var frag []byte
	chunk := bytes.Repeat([]byte("z"), 60000)
	mk := func(b0 byte) []byte {
		f := []byte{b0, 0x80 | 126, byte(len(chunk) >> 8), byte(len(chunk)), 0, 0, 0, 0}
		return append(f, chunk...)
	}
	frag = append(frag, mk(0x01)...)
	for i := 0; i < 20; i++ {
		frag = append(frag, mk(0x00)...)
	}
	if got := closeCode(t, runReader(t, frag)); got != wsCloseTooBig {
		t.Fatalf("expected 1009 for oversized fragmented message, got %d", got)
	}

	// Valid fragmented message interleaved with a ping, then another full message and EOF:
	// only a Pong is written.
	valid := append(maskedFrame(0x01, []byte("he"), -1), maskedFrame(0x89, []byte("pi"), -1)...)
	valid = append(valid, maskedFrame(0x80, []byte("llo"), -1)...)
	valid = append(valid, maskedFrame(0x81, []byte("next"), -1)...)
	out := runReader(t, valid)
	if !bytes.Equal(out, []byte{0x8A, 0x02, 'p', 'i'}) {
		t.Fatalf("expected only a pong frame, got %x", out)
	}
}

type failingConn struct{ pipeWriterConn }

func (failingConn) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestClientIPAndPongWriteFailure(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = "10.0.0.1"
	if ClientIP(r) != "10.0.0.1" {
		t.Fatalf("unexpected ClientIP %q", ClientIP(r))
	}
	r.RemoteAddr = "[::1]:9000"
	if ClientIP(r) != "::1" {
		t.Fatalf("unexpected ClientIP %q", ClientIP(r))
	}
	wc := &wsConn{conn: failingConn{}}
	readClientWSFrames(wc, bufio.NewReader(bytes.NewReader(append(maskedFrame(0x89, []byte("p"), -1), maskedFrame(0x89, []byte("q"), -1)...))))
}
