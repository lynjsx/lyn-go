package broadcast_test

import (
	"bufio"
	"context"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/lyn-framework/lyn-go/src/broadcast"
)

type nonFlusherRW struct {
	hdr  http.Header
	code int
	body strings.Builder
}

func (n *nonFlusherRW) Header() http.Header         { return n.hdr }
func (n *nonFlusherRW) Write(b []byte) (int, error) { return n.body.Write(b) }
func (n *nonFlusherRW) WriteHeader(code int)        { n.code = code }

func dialAndUpgradeWS(t *testing.T, srvURL, path string, extraHeaders string) (net.Conn, *bufio.Reader, string) {
	t.Helper()
	addr := strings.TrimPrefix(srvURL, "http://")
	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.SetDeadline(time.Now().Add(4 * time.Second))

	req := "GET " + path + " HTTP/1.1\r\n" +
		"Host: " + addr + "\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n" +
		"Sec-WebSocket-Version: 13\r\n" +
		extraHeaders + "\r\n"
	if _, err := io.WriteString(conn, req); err != nil {
		t.Fatal(err)
	}

	rd := bufio.NewReader(conn)
	statusLine, err := rd.ReadString('\n')
	if err != nil || !strings.Contains(statusLine, "101 Switching Protocols") {
		t.Fatalf("expected 101 WebSocket upgrade, got %q %v", statusLine, err)
	}
	var acceptHdr string
	for {
		line, err := rd.ReadString('\n')
		if err != nil || line == "\r\n" {
			break
		}
		if strings.HasPrefix(line, "Sec-WebSocket-Accept:") {
			acceptHdr = strings.TrimSpace(strings.TrimPrefix(line, "Sec-WebSocket-Accept:"))
		}
	}
	return conn, rd, acceptHdr
}

func readServerWSFrame(t *testing.T, rd *bufio.Reader) (byte, []byte) {
	t.Helper()
	var hdr [2]byte
	if _, err := io.ReadFull(rd, hdr[:]); err != nil {
		t.Fatalf("readServerWSFrame header: %v", err)
	}
	opcode := hdr[0] & 0x0F
	length := uint64(hdr[1] & 0x7F)
	switch length {
	case 126:
		var ext [2]byte
		if _, err := io.ReadFull(rd, ext[:]); err != nil {
			t.Fatalf("readServerWSFrame len16: %v", err)
		}
		length = uint64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err := io.ReadFull(rd, ext[:]); err != nil {
			t.Fatalf("readServerWSFrame len64: %v", err)
		}
		length = binary.BigEndian.Uint64(ext[:])
	}
	payload := make([]byte, length)
	if length > 0 {
		if _, err := io.ReadFull(rd, payload); err != nil {
			t.Fatalf("readServerWSFrame payload (%d bytes): %v", length, err)
		}
	}
	return opcode, payload
}

func writeClientWSFrame(w io.Writer, opcode byte, masked bool, forceLenMode byte, payload []byte) error {
	var buf []byte
	buf = append(buf, 0x80|opcode)
	maskBit := byte(0)
	if masked {
		maskBit = 0x80
	}
	n := len(payload)
	switch {
	case forceLenMode == 127 || n > 65535:
		buf = append(buf, maskBit|127)
		var ext [8]byte
		binary.BigEndian.PutUint64(ext[:], uint64(n))
		buf = append(buf, ext[:]...)
	case forceLenMode == 126 || n >= 126:
		buf = append(buf, maskBit|126, byte(n>>8), byte(n))
	default:
		buf = append(buf, maskBit|byte(n))
	}
	if masked {
		mask := [4]byte{0x37, 0xfa, 0x21, 0x3d}
		buf = append(buf, mask[:]...)
		maskedPayload := make([]byte, n)
		for i := range payload {
			maskedPayload[i] = payload[i] ^ mask[i%4]
		}
		buf = append(buf, maskedPayload...)
	} else {
		buf = append(buf, payload...)
	}
	_, err := w.Write(buf)
	return err
}

func waitForSubscribers(hub *broadcast.Hub, ch string, want int) bool {
	for i := 0; i < 100; i++ {
		if hub.Stats()[ch] == want {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return false
}

func TestAuthorizerMissingChannelAndInvalidUpgrades(t *testing.T) {
	hub := broadcast.NewHub()

	// Missing ?channel= -> 400
	rec := httptest.NewRecorder()
	hub.ServeHTTP(rec, httptest.NewRequest("GET", "/_lyn/events", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for missing channel, got %d", rec.Code)
	}

	// Private & presence channel with nil Authorizer -> 403
	for _, ch := range []string{"private-orders", "presence-chat"} {
		r := httptest.NewRecorder()
		hub.ServeHTTP(r, httptest.NewRequest("GET", "/_lyn/events?channel="+ch, nil))
		if r.Code != http.StatusForbidden {
			t.Fatalf("expected 403 on %s with nil Auth, got %d", ch, r.Code)
		}
	}

	// Custom Authorizer: deny vs allow
	hub.Auth = func(r *http.Request, ch string) bool {
		return r.Header.Get("X-Auth") == "ok"
	}
	recDeny := httptest.NewRecorder()
	hub.ServeHTTP(recDeny, httptest.NewRequest("GET", "/_lyn/events?channel=private-orders", nil))
	if recDeny.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when Authorizer denies, got %d", recDeny.Code)
	}

	// SSE with non-Flusher ResponseWriter -> 500
	nf := &nonFlusherRW{hdr: make(http.Header)}
	reqAllow := httptest.NewRequest("GET", "/_lyn/events?channel=private-orders", nil)
	reqAllow.Header.Set("X-Auth", "ok")
	hub.ServeHTTP(nf, reqAllow)
	if nf.code != http.StatusInternalServerError {
		t.Fatalf("expected 500 when streaming unsupported, got %d", nf.code)
	}

	// WebSocket missing Sec-WebSocket-Key -> 400
	wsNoKey := httptest.NewRequest("GET", "/_lyn/ws?channel=news", nil)
	wsNoKey.Header.Set("Upgrade", "websocket")
	wsNoKey.Header.Set("Connection", "Upgrade")
	wsNoKey.Header.Set("Sec-WebSocket-Version", "13")
	recNoKey := httptest.NewRecorder()
	hub.ServeHTTP(recNoKey, wsNoKey)
	if recNoKey.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for missing Sec-WebSocket-Key, got %d", recNoKey.Code)
	}

	// WebSocket on non-Hijacker ResponseWriter (httptest.ResponseRecorder) -> 500
	wsNoHijack := httptest.NewRequest("GET", "/_lyn/ws?channel=news", nil)
	wsNoHijack.Header.Set("Upgrade", "websocket")
	wsNoHijack.Header.Set("Connection", "Upgrade")
	wsNoHijack.Header.Set("Sec-WebSocket-Version", "13")
	wsNoHijack.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
	recNoHijack := httptest.NewRecorder()
	hub.ServeHTTP(recNoHijack, wsNoHijack)
	if recNoHijack.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 for non-hijackable writer, got %d", recNoHijack.Code)
	}

	// Unmarshalable data passed to Publish is ignored safely
	hub.Publish("news", "bad", make(chan int))
	// Package-level Publish helper
	broadcast.Publish("global-ch", "evt", map[string]any{"ok": true})
}

func TestSSESubscriptionDeliveryStatsAndDisconnectCleanup(t *testing.T) {
	hub := broadcast.NewHub()
	srv := httptest.NewServer(hub)
	defer srv.Close()

	ctx1, cancel1 := context.WithCancel(context.Background())
	req1, _ := http.NewRequestWithContext(ctx1, http.MethodGet, srv.URL+"/_lyn/events?channel=alpha", nil)
	resp1, err := http.DefaultClient.Do(req1)
	if err != nil {
		t.Fatal(err)
	}
	defer resp1.Body.Close()

	ctx2, cancel2 := context.WithCancel(context.Background())
	req2, _ := http.NewRequestWithContext(ctx2, http.MethodGet, srv.URL+"/_lyn/events?channel=beta", nil)
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()

	rd1 := bufio.NewReader(resp1.Body)
	line, err := rd1.ReadString('\n')
	if err != nil || strings.TrimSpace(line) != ": connected" {
		t.Fatalf("expected SSE connected comment, got %q %v", line, err)
	}
	_, _ = rd1.ReadString('\n') // blank line

	if !waitForSubscribers(hub, "alpha", 1) || !waitForSubscribers(hub, "beta", 1) {
		t.Fatalf("expected 1 subscriber each on alpha and beta, got %+v", hub.Stats())
	}

	hub.Publish("alpha", "ItemUpdated", map[string]any{"id": 7})
	dataLine, err := rd1.ReadString('\n')
	if err != nil || !strings.Contains(dataLine, `"event":"ItemUpdated"`) || !strings.Contains(dataLine, `"id":7`) {
		t.Fatalf("unexpected SSE event line: %q %v", dataLine, err)
	}

	// Disconnect both clients and confirm cleanup in Stats()
	cancel1()
	cancel2()
	_ = resp1.Body.Close()
	_ = resp2.Body.Close()
	if !waitForSubscribers(hub, "alpha", 0) || !waitForSubscribers(hub, "beta", 0) {
		t.Fatalf("expected subscribers cleaned up after SSE disconnect, got %+v", hub.Stats())
	}
}

func TestPureGoWebSocketFramesPingPongLargeAndClose(t *testing.T) {
	hub := broadcast.NewHub()
	hub.Auth = func(r *http.Request, ch string) bool {
		return r.Header.Get("X-Auth") == "ok"
	}
	srv := httptest.NewServer(hub)
	defer srv.Close()

	// 1. Authorized private channel upgrade + RFC 6455 accept vector
	conn, rd, accept := dialAndUpgradeWS(t, srv.URL, "/_lyn/ws?channel=private-orders", "X-Auth: ok\r\n")
	defer conn.Close()
	if accept != "s3pPLMBiTxaQ9kYGzzhZRbK+xOo=" {
		t.Fatalf("unexpected Sec-WebSocket-Accept: %q", accept)
	}
	if !waitForSubscribers(hub, "private-orders", 1) {
		t.Fatalf("subscriber did not register: %+v", hub.Stats())
	}

	// 2. Short (<126), medium (126..65535), and large (>65535) server-to-client frames
	hub.Publish("private-orders", "Short", "hi")
	op, payload := readServerWSFrame(t, rd)
	if op != 0x1 || !strings.Contains(string(payload), `"event":"Short"`) {
		t.Fatalf("unexpected short WS frame: op=%x payload=%s", op, payload)
	}

	medData := strings.Repeat("m", 300)
	hub.Publish("private-orders", "Medium", medData)
	op, payload = readServerWSFrame(t, rd)
	if op != 0x1 || len(payload) < 300 || !strings.Contains(string(payload), medData) {
		t.Fatalf("unexpected medium WS frame: op=%x len=%d", op, len(payload))
	}

	largeData := strings.Repeat("L", 70000)
	hub.Publish("private-orders", "Large", largeData)
	op, payload = readServerWSFrame(t, rd)
	if op != 0x1 || len(payload) <= 65535 || !strings.Contains(string(payload), `"event":"Large"`) {
		t.Fatalf("unexpected large WS frame: op=%x len=%d", op, len(payload))
	}

	// 3. Client -> Server frames:
	// Masked short text frame
	if err := writeClientWSFrame(conn, 0x1, true, 0, []byte("hello")); err != nil {
		t.Fatal(err)
	}
	// Masked binary frame with 64-bit extended length (127)
	if err := writeClientWSFrame(conn, 0x2, true, 127, []byte("ext64")); err != nil {
		t.Fatal(err)
	}
	// Masked Ping (0x9) with a 125-byte payload (control frame maximum) -> expects Pong (0xA) with exact unmasked payload
	pingPayload := []byte(strings.Repeat("p", 125))
	if err := writeClientWSFrame(conn, 0x9, true, 0, pingPayload); err != nil {
		t.Fatal(err)
	}
	op, pongPayload := readServerWSFrame(t, rd)
	if op != 0xA || string(pongPayload) != string(pingPayload) {
		t.Fatalf("expected Pong with matching 125-byte payload, got op=%x len=%d", op, len(pongPayload))
	}

	// Client Close (0x8) -> expects server Close echo (0x8) and subscriber cleanup
	if err := writeClientWSFrame(conn, 0x8, true, 0, nil); err != nil {
		t.Fatal(err)
	}
	op, _ = readServerWSFrame(t, rd)
	if op != 0x8 {
		t.Fatalf("expected Close frame echo 0x8, got %x", op)
	}
	if !waitForSubscribers(hub, "private-orders", 0) {
		t.Fatalf("expected subscriber cleanup after WS close, got %+v", hub.Stats())
	}

	// 4. Oversized client frame (> 1<<20) causes clean reader exit & unsubscribe
	conn2, _, _ := dialAndUpgradeWS(t, srv.URL, "/_lyn/ws?channel=oversize", "")
	defer conn2.Close()
	if !waitForSubscribers(hub, "oversize", 1) {
		t.Fatal("oversize subscriber did not register")
	}
	var bigHdr [10]byte
	bigHdr[0] = 0x81       // FIN + text
	bigHdr[1] = 0x80 | 127 // masked + 64-bit len
	binary.BigEndian.PutUint64(bigHdr[2:], (1<<20)+1)
	_, _ = conn2.Write(bigHdr[:])
	if !waitForSubscribers(hub, "oversize", 0) {
		t.Fatalf("expected oversize frame to disconnect subscriber, stats=%+v", hub.Stats())
	}
}
