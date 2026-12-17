package live

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type secretErrTransport struct{ *MemoryTransport }

func (secretErrTransport) EventsSince(context.Context, []string, int64) ([]Event, int64, error) {
	return nil, 0, fmt.Errorf("redis connect 10.1.2.3:6379: connection refused")
}

// H-40: what is wrong inside must not be told to the browser.
func TestH40LiveErrorsDoNotLeakInfrastructure(t *testing.T) {
	m := NewManager()
	m.UseTransport(secretErrTransport{NewMemoryTransport()})
	m.Channel("orders", func(*http.Request, map[string]string) bool { return true }, false)
	for _, q := range []string{"", "&stream=1"} {
		w := httptest.NewRecorder()
		m.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/_lyn/live?channels=orders"+q, nil))
		if w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), "10.1.2.3") {
			t.Errorf("%q: %d %s", q, w.Code, w.Body.String())
		}
	}
}

func liveStream(t *testing.T, m *Manager) net.Conn {
	t.Helper()
	srv := httptest.NewServer(m)
	t.Cleanup(srv.Close)
	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	fmt.Fprintf(conn, "GET /_lyn/live?channels=orders&stream=1 HTTP/1.1\r\nHost: x\r\n\r\n")
	for end := time.Now().Add(2 * time.Second); m.connLimiter.Active() != 1; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("stream never started")
		}
	}
	return conn
}

func streamEnds(m *Manager, d time.Duration, each func()) bool {
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if m.connLimiter.Active() == 0 {
			return true
		}
		if each != nil {
			each()
		}
	}
	return false
}

// H-37: a live stream whose client stops reading ends.
func TestH37LiveClientThatStopsReadingIsDropped(t *testing.T) {
	old := sseWriteTimeout
	sseWriteTimeout = 200 * time.Millisecond
	defer func() { sseWriteTimeout = old }()
	m := NewManager()
	m.Channel("orders", func(*http.Request, map[string]string) bool { return true }, false)
	liveStream(t, m)
	big := strings.Repeat("x", 1<<20)
	if !streamEnds(m, 5*time.Second, func() { _, _ = m.Publish(context.Background(), "orders", big) }) {
		t.Fatal("a client that never reads still holds its stream")
	}
}

// H-53: a live stream ends when its channel guard no longer lets the visitor in.
func TestH53LiveStreamIsReauthorized(t *testing.T) {
	var allowed atomic.Bool
	allowed.Store(true)
	m := NewManager()
	m.sseKeepalive = 20 * time.Millisecond
	m.SetReauthorizeEvery(time.Millisecond)
	m.Channel("orders", func(*http.Request, map[string]string) bool { return allowed.Load() }, false)
	conn := liveStream(t, m)
	go func() { _, _ = io.Copy(io.Discard, conn) }()
	if streamEnds(m, 150*time.Millisecond, nil) {
		t.Fatal("an authorized stream ended")
	}
	allowed.Store(false)
	if !streamEnds(m, 2*time.Second, nil) {
		t.Fatal("the stream goes on although the guard now refuses the visitor")
	}
}

// H-36: a reply's announced size must not decide how much memory is reserved, or crash the process.
func TestH36RedisReplySizesAreBounded(t *testing.T) {
	for _, reply := range []string{"$9223372036854775807\r\n", "*9223372036854775807\r\n", strings.Repeat("*1\r\n", 100000)} {
		func() {
			defer func() {
				if p := recover(); p != nil {
					t.Errorf("%.24q: panic: %v", reply, p)
				}
			}()
			if _, err := readRESP(bufio.NewReader(strings.NewReader(reply))); err == nil {
				t.Errorf("%.24q: accepted", reply)
			}
		}()
	}
}
