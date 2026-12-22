package cache

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
)

type errWriter struct{}

func (errWriter) Write([]byte) (int, error) { return 0, errors.New("write failed") }

func TestInternalHelpersCoverage(t *testing.T) {
	if toInt64(int64(7)) != 7 {
		t.Fatal("int64 failed")
	}
	if toInt64(int(8)) != 8 {
		t.Fatal("int failed")
	}
	if toInt64(float64(9.0)) != 9 {
		t.Fatal("float64 failed")
	}
	if toInt64("10") != 10 {
		t.Fatal("string default failed")
	}

	if _, _, err := execRESP(errWriter{}, bufio.NewReader(strings.NewReader("")), "PING"); err == nil {
		t.Fatal("expected execRESP write error")
	}
}

func TestFlushPrefixConnErrors(t *testing.T) {
	r := &RedisStore{Prefix: "p:"}
	// Write failure on a closed pipe.
	c1, c2 := net.Pipe()
	_ = c2.Close()
	if err := r.flushPrefix(context.Background(), c1, bufio.NewReader(c1)); err == nil {
		t.Fatal("expected write error")
	}
	_ = c1.Close()
	// Context canceled between SCAN pages.
	ctx, cancel := context.WithCancel(context.Background())
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	go func() {
		rd := bufio.NewReader(b)
		_, _ = rd.ReadString('\n') // consume part of the SCAN command; the rest is drained below
		cancel()
		_, _ = io.WriteString(b, "*2\r\n$1\r\n9\r\n*0\r\n")
		_, _ = io.Copy(io.Discard, rd)
	}()
	if err := r.flushPrefix(ctx, a, bufio.NewReader(a)); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}

// Drivers give a text column back as text, bytes or something of their own.
func TestTextOfAColumn(t *testing.T) {
	for v, want := range map[any]string{"k": "k", nil: "", int64(7): "7"} {
		if got := toStringValue(v); got != want {
			t.Errorf("%v = %q", v, got)
		}
	}
	if got := toStringValue([]byte("k")); got != "k" {
		t.Errorf("bytes = %q", got)
	}
}
