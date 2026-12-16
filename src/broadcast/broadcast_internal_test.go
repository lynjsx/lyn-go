package broadcast

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type errWriter struct{ err error }

func (e errWriter) Write([]byte) (int, error) { return 0, e.err }

type hijackMockRW struct {
	hdr       http.Header
	hijackErr error
	conn      net.Conn
	rw        *bufio.ReadWriter
}

func (m *hijackMockRW) Header() http.Header         { return m.hdr }
func (m *hijackMockRW) Write(b []byte) (int, error) { return len(b), nil }
func (m *hijackMockRW) WriteHeader(int)             {}
func (m *hijackMockRW) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if m.hijackErr != nil {
		return nil, nil, m.hijackErr
	}
	return m.conn, m.rw, nil
}

// failWriteConn wraps a net.Conn and fails Write calls while keeping Read blocking until closed.
type failWriteConn struct {
	net.Conn
	mu        sync.Mutex
	failWrite bool
}

func (c *failWriteConn) Write(b []byte) (int, error) {
	c.mu.Lock()
	fail := c.failWrite
	c.mu.Unlock()
	if fail {
		return 0, errors.New("write failed")
	}
	return c.Conn.Write(b)
}

func TestPublishBufferOverflowDrop(t *testing.T) {
	hub := NewHub()
	sub := hub.subscribe("flood")
	defer hub.unsubscribe("flood", sub)

	// Buffer capacity is 32; publishing 40 events exercises both send and default drop branches.
	for i := 0; i < 40; i++ {
		hub.Publish("flood", "tick", i)
	}
	if len(sub.send) != 32 {
		t.Fatalf("expected buffer capped at 32, got %d", len(sub.send))
	}
}

func TestSSEKeepalivePing(t *testing.T) {
	orig := ssePingInterval
	ssePingInterval = 15 * time.Millisecond
	defer func() { ssePingInterval = orig }()

	hub := NewHub()
	srv := httptest.NewServer(hub)
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/_lyn/events?channel=sse-ping", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	rd := bufio.NewReader(resp.Body)
	gotPing := false
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		line, err := rd.ReadString('\n')
		if err != nil {
			break
		}
		if strings.TrimSpace(line) == ": ping" {
			gotPing = true
			break
		}
	}
	cancel()
	_ = resp.Body.Close()
	if !gotPing {
		t.Fatal("expected SSE ': ping' keepalive line")
	}
}

func TestWebSocketHijackFlushPingAndWriteErrors(t *testing.T) {
	origWS := wsPingInterval
	wsPingInterval = 15 * time.Millisecond
	defer func() { wsPingInterval = origWS }()

	hub := NewHub()

	makeReq := func(ch string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/_lyn/ws?channel="+ch, nil)
		r.Header.Set("Upgrade", "websocket")
		r.Header.Set("Connection", "Upgrade")
		r.Header.Set("Sec-WebSocket-Version", "13")
		r.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
		return r
	}

	// 1. Hijack error returns cleanly
	hub.ServeHTTP(&hijackMockRW{
		hdr:       make(http.Header),
		hijackErr: errors.New("hijack failed"),
	}, makeReq("hj-err"))

	// 2. Handshake rw.Flush() error returns cleanly
	c1, c2 := net.Pipe()
	hub.ServeHTTP(&hijackMockRW{
		hdr:  make(http.Header),
		conn: c1,
		rw:   bufio.NewReadWriter(bufio.NewReader(c1), bufio.NewWriter(errWriter{err: errors.New("flush failed")})),
	}, makeReq("flush-err"))
	_ = c2.Close()

	// 3. writeWSFrame error on server-to-client published message
	sConn, clConn := net.Pipe()
	fwConn := &failWriteConn{Conn: sConn, failWrite: true}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		hub.ServeHTTP(&hijackMockRW{
			hdr:  make(http.Header),
			conn: fwConn,
			rw:   bufio.NewReadWriter(bufio.NewReader(sConn), bufio.NewWriter(&bytes.Buffer{})),
		}, makeReq("write-msg-err"))
	}()
	for i := 0; i < 100 && hub.Stats()["write-msg-err"] == 0; i++ {
		time.Sleep(5 * time.Millisecond)
	}
	hub.Publish("write-msg-err", "evt", "payload")
	wg.Wait()
	_ = clConn.Close()

	// 4. Server WS keepalive ping success AND ping write failure
	sConn2, clConn2 := net.Pipe()
	fwConn2 := &failWriteConn{Conn: sConn2, failWrite: false}
	var wg2 sync.WaitGroup
	wg2.Add(1)
	go func() {
		defer wg2.Done()
		hub.ServeHTTP(&hijackMockRW{
			hdr:  make(http.Header),
			conn: fwConn2,
			rw:   bufio.NewReadWriter(bufio.NewReader(sConn2), bufio.NewWriter(&bytes.Buffer{})),
		}, makeReq("ws-ping"))
	}()
	_ = clConn2.SetReadDeadline(time.Now().Add(2 * time.Second))
	var pingHdr [2]byte
	if _, err := io.ReadFull(clConn2, pingHdr[:]); err != nil {
		t.Fatalf("expected WS server ping frame, got %v", err)
	}
	if pingHdr[0] != 0x89 || pingHdr[1] != 0x00 {
		t.Fatalf("unexpected WS ping frame bytes: %x", pingHdr)
	}
	// Now force write failure so next ping exits serveWebSocket cleanly
	fwConn2.mu.Lock()
	fwConn2.failWrite = true
	fwConn2.mu.Unlock()
	wg2.Wait()
	_ = clConn2.Close()
}

func TestWriteWSFrameErrorsAndReadClientWSFramesEOF(t *testing.T) {
	if err := writeWSFrame(errWriter{err: errors.New("hdr fail")}, 0x1, []byte("abc")); err == nil {
		t.Fatal("expected error from writeWSFrame on header write failure")
	}

	// Truncated client frames hit every EOF guard in readClientWSFrames
	truncatedCases := [][]byte{
		{0x81, 0x80 | 126, 0x01},             // truncated 16-bit length
		{0x81, 0x80 | 127, 0x00, 0x00, 0x01}, // truncated 64-bit length
		{0x81, 0x80 | 5, 0x01, 0x02},         // truncated 4-byte mask key
		{0x81, 0x80 | 5, 1, 2, 3, 4, 0, 1},   // truncated payload
	}
	for _, raw := range truncatedCases {
		c1, c2 := net.Pipe()
		readClientWSFrames(&wsConn{conn: c1}, bufio.NewReader(bytes.NewReader(raw)))
		_ = c1.Close()
		_ = c2.Close()
	}
}
