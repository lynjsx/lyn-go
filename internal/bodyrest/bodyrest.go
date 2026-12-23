// Package bodyrest reads what a handler left of a request's body.
//
// A server that answers (413, 403, 503) and closes while the visitor still sends makes the system reset the
// connection, and a browser that first sends everything never sees the answer.
package bodyrest

import (
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
)

const (
	// maxBytes and maxTime are the most that is read behind a refused request.
	maxBytes   = 64 << 20
	maxTime    = 5 * time.Second
	pieceBytes = 32 << 10
)

// Body is the body of a request, which knows whether it was read to its end.
type Body struct {
	io.ReadCloser
	begun, ended atomic.Bool // (a proxy reads in a goroutine of its own)
}

func (b *Body) Read(p []byte) (int, error) {
	b.begun.Store(true)
	n, err := b.ReadCloser.Read(p)
	if err != nil {
		b.ended.Store(true)
	}
	return n, err
}

// Watch puts a Body in r's place of its body. Call Discard with it when the request was answered. It is nil for a
// request without a body, and with HTTP/2, which can end one request without closing the connection.
func Watch(r *http.Request) *Body {
	if r.Body == nil || r.Body == http.NoBody || r.ContentLength == 0 || r.ProtoMajor != 1 {
		return nil
	}
	b := &Body{ReadCloser: r.Body}
	r.Body = b
	return b
}

// Discard reads the rest of the body, for a limited time and size. A body with a Deadline of its own gets no more time
// than that.
func (b *Body) Discard(w http.ResponseWriter, r *http.Request) {
	if b == nil || b.ended.Load() || !b.begun.Load() && strings.EqualFold(r.Header.Get("Expect"), "100-continue") { // (it waits to be asked for the body)
		return
	}
	end := time.Now().Add(maxTime)
	if own, ok := b.ReadCloser.(interface{ Deadline() time.Time }); ok && own.Deadline().Before(end) {
		end = own.Deadline()
	}
	_ = http.NewResponseController(w).SetReadDeadline(end)
	piece := make([]byte, pieceBytes)
	for left := maxBytes; left > 0 && !b.ended.Load() && time.Now().Before(end); {
		n, _ := b.Read(piece)
		left -= n
	}
}
