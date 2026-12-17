package broadcast

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// waitFor polls cond for up to d.
func waitFor(d time.Duration, cond func() bool) bool {
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if cond() {
			return true
		}
	}
	return cond()
}

// H-37: an SSE client that stops reading must not hold a goroutine and a connection slot forever.
func TestH37SSEClientThatStopsReadingIsDropped(t *testing.T) {
	h := NewHub()
	h.WriteTimeout = 200 * time.Millisecond
	srv := httptest.NewServer(h)
	defer srv.Close()
	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprintf(conn, "GET /?channel=news HTTP/1.1\r\nHost: x\r\nAccept: text/event-stream\r\n\r\n")
	if !waitFor(2*time.Second, func() bool { return h.Stats()["news"] == 1 }) {
		t.Fatal("not subscribed")
	}
	big := strings.Repeat("x", 1<<20)
	dropped := waitFor(5*time.Second, func() bool {
		h.Publish("news", "e", big)
		return h.limiter.Active() == 0
	})
	if !dropped {
		t.Fatalf("a client that never reads still holds %d connection slot(s)", h.limiter.Active())
	}
}

// H-53: a private channel must stop when the subscriber may no longer read it.
func TestH53PrivateChannelIsReauthorized(t *testing.T) {
	oldSSE, oldWS := ssePingInterval, wsPingInterval
	ssePingInterval, wsPingInterval = 20*time.Millisecond, 20*time.Millisecond
	defer func() { ssePingInterval, wsPingInterval = oldSSE, oldWS }()
	for _, kind := range []string{"sse", "ws"} {
		t.Run(kind, func(t *testing.T) {
			var allowed atomic.Bool
			allowed.Store(true)
			h := NewHub()
			h.Auth = func(*http.Request, string) bool { return allowed.Load() }
			h.ReauthorizeEvery = time.Millisecond
			srv := httptest.NewServer(h)
			defer srv.Close()
			conn, err := net.Dial("tcp", srv.Listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			req := "GET /?channel=private-x HTTP/1.1\r\nHost: x\r\n"
			if kind == "ws" {
				req += "Upgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n"
			}
			fmt.Fprint(conn, req+"\r\n")
			go func() { _, _ = io.Copy(io.Discard, conn) }()
			if !waitFor(2*time.Second, func() bool { return h.Stats()["private-x"] == 1 }) {
				t.Fatal("not subscribed")
			}
			time.Sleep(100 * time.Millisecond)
			if h.Stats()["private-x"] != 1 {
				t.Fatal("an authorized subscriber was dropped")
			}
			allowed.Store(false) // signed out, or removed from the channel
			if !waitFor(2*time.Second, func() bool { return h.Stats()["private-x"] == 0 }) {
				t.Fatal("the subscriber keeps receiving a channel it may no longer read")
			}
		})
	}
}

// H-36: a frame header alone must not make the server set memory aside for the announced payload.
func TestH36WebSocketFrameHeaderDoesNotReserveMemory(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	done := make(chan struct{})
	go func() {
		defer close(done)
		readClientWSFrames(&wsConn{conn: b}, bufio.NewReader(b))
	}()
	_, _ = a.Write([]byte{0x82, 0xFF, 0, 0, 0, 0, 0, 0x10, 0, 0, 1, 2, 3, 4}) // 1 MiB announced, nothing sent
	time.Sleep(50 * time.Millisecond)
	runtime.ReadMemStats(&after)
	a.Close()
	<-done
	if got := after.TotalAlloc - before.TotalAlloc; got > 256<<10 {
		t.Fatalf("a 14-byte frame header made the server allocate %d KiB", got>>10)
	}
}

// H-37: the per-client connection cap counts an IPv6 /64, which is what one customer has, as one client.
func TestH37ConnLimiterGroupsIPv6ByNetwork(t *testing.T) {
	var l ConnLimiter
	for i := 0; i < 2; i++ {
		if _, status := l.Acquire(fmt.Sprintf("2001:db8:1:2::%d", i+1), 0, 2); status != 0 {
			t.Fatalf("connection %d refused: %d", i, status)
		}
	}
	if _, status := l.Acquire("2001:db8:1:2:abcd::9", 0, 2); status != http.StatusTooManyRequests {
		t.Fatalf("another address in the same /64: status %d, want 429", status)
	}
	if _, status := l.Acquire("2001:db8:1:3::1", 0, 2); status != 0 {
		t.Fatalf("another /64 refused: %d", status)
	}
}
