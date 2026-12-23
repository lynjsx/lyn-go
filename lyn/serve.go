package lyn

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode"
)

// Limits HardenServer puts on every connection.
var (
	serverIdleTimeout = 120 * time.Second
	// A request body may take bodyGrace plus the time it needs at bodyMinRate bytes per second.
	bodyGrace         = 30 * time.Second
	bodyMinRate int64 = 8 << 10
)

const serverMaxHeaderBytes = 64 << 10

// HardenServer sets the limits App.ListenAndServe uses on srv, for apps that run their own
// http.Server: 10 s to send the headers, 64 KiB of headers, 120 s for an idle keep-alive connection,
// and a minimum speed for request bodies (8 KiB/s after the first 30 s). Limits already set on srv are
// kept. Responses have no time limit, so streams (SSE, live()) and slow handlers keep working.
func HardenServer(srv *http.Server) *http.Server {
	if srv.ReadHeaderTimeout == 0 {
		srv.ReadHeaderTimeout = 10 * time.Second
	}
	if srv.IdleTimeout == 0 {
		srv.IdleTimeout = serverIdleTimeout
	}
	if srv.MaxHeaderBytes == 0 {
		srv.MaxHeaderBytes = serverMaxHeaderBytes
	}
	if srv.ReadTimeout == 0 {
		next := srv.Handler
		if next == nil {
			next = http.DefaultServeMux
		}
		srv.Handler = paceBodies(next)
	}
	return srv
}

// paceBodies ends connections whose request body comes in too slowly. http.Server.ReadTimeout can't do
// this: it would also cut off big uploads that make steady progress, and long responses.
func paceBodies(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body != nil && r.Body != http.NoBody && r.ContentLength != 0 {
			b := &pacedBody{ReadCloser: r.Body, rc: http.NewResponseController(w), start: time.Now()}
			b.extend()
			r2 := r.WithContext(r.Context())
			r2.Body = b
			defer func() { r.MultipartForm = r2.MultipartForm }() // net/http removes its temporary files
			next.ServeHTTP(w, r2)
			return
		}
		next.ServeHTTP(w, r)
	})
}

type pacedBody struct {
	io.ReadCloser
	rc    *http.ResponseController
	start time.Time
	read  int64
	done  bool
}

func (b *pacedBody) extend() { _ = b.rc.SetReadDeadline(b.Deadline()) }

// Deadline is when the next part of the body must have come.
func (b *pacedBody) Deadline() time.Time {
	return b.start.Add(bodyGrace + time.Duration(float64(b.read)/float64(bodyMinRate)*float64(time.Second)))
}

func (b *pacedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.read += int64(n)
	switch {
	case b.done:
	case err == io.EOF:
		// Complete. From here on net/http reads the connection only to notice that the client went
		// away, which must not time out while the handler works.
		b.done = true
		_ = b.rc.SetReadDeadline(time.Time{})
	case err == nil:
		b.extend()
	}
	return n, err
}

// markPersonal keeps a response made for one person out of shared caches (CDNs, proxies): the request
// carried credentials, or the target is guarded. Handlers and middleware can set their own Cache-Control.
func markPersonal(h http.Header, r *http.Request, guarded bool) {
	if h.Get("Cache-Control") != "" {
		return
	}
	if guarded || r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" {
		h.Set("Cache-Control", personalCacheControl)
	}
}

const personalCacheControl = "private, no-cache"

// logText formats v for a log line. Control characters are escaped, so text that came from a request
// can't start a line of its own or send escape codes to the terminal showing the log.
func logText(v any) string {
	s := fmt.Sprint(v)
	if strings.IndexFunc(s, unicode.IsControl) < 0 {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteByte(' ')
		case unicode.IsControl(r):
			fmt.Fprintf(&b, `\x%02x`, r)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
