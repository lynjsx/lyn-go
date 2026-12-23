package bodyrest

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type endless struct{ read int }

func (e *endless) Read(p []byte) (int, error) { e.read += len(p); return len(p), nil }

func post(body io.Reader) *http.Request { return httptest.NewRequest("POST", "/", body) }

func TestWatchAndDiscard(t *testing.T) {
	h2, empty := post(strings.NewReader("a")), httptest.NewRequest("GET", "/", nil)
	h2.ProtoMajor = 2
	for name, r := range map[string]*http.Request{"HTTP/2": h2, "no body": empty} {
		b := Watch(r)
		if b != nil {
			t.Errorf("%s: watched", name)
		}
		b.Discard(httptest.NewRecorder(), r)
	}

	// All of it is read, unless the handler did
	text := strings.NewReader(strings.Repeat("a", 100_000))
	r := post(text)
	b := Watch(r)
	_, _ = r.Body.Read(make([]byte, 10))
	b.Discard(httptest.NewRecorder(), r)
	if text.Len() != 0 || !b.ended.Load() {
		t.Errorf("%d bytes left", text.Len())
	}
	b.Discard(httptest.NewRecorder(), r)

	// Of a body without an end only so much
	body := &endless{}
	r = post(body)
	Watch(r).Discard(httptest.NewRecorder(), r)
	if body.read < maxBytes || body.read > maxBytes+pieceBytes {
		t.Errorf("read %d bytes", body.read)
	}

	// A body whose own time is over gets no more
	text = strings.NewReader("aaa")
	r = post(text)
	r.Body = late{io.NopCloser(text)}
	Watch(r).Discard(httptest.NewRecorder(), r)
	if text.Len() != 3 {
		t.Errorf("read on after the deadline: %d bytes left", text.Len())
	}

	// A visitor who waits to be asked for the body isn't asked, but one who was goes on sending
	for begun, want := range map[bool]int{false: 100, true: 0} {
		text := strings.NewReader(strings.Repeat("a", 100))
		r := post(text)
		r.Header.Set("Expect", "100-continue")
		b := Watch(r)
		if begun {
			_, _ = r.Body.Read(make([]byte, 1))
		}
		b.Discard(httptest.NewRecorder(), r)
		if text.Len() != want {
			t.Errorf("begun %v: %d bytes left, not %d", begun, text.Len(), want)
		}
	}

	// A connection that fails ends it
	r = post(io.MultiReader(strings.NewReader("a"), &failing{}))
	b = Watch(r)
	b.Discard(httptest.NewRecorder(), r)
	if !b.ended.Load() {
		t.Error("goes on after an error")
	}
}

type late struct{ io.ReadCloser }

func (late) Deadline() time.Time { return time.Now().Add(-time.Second) }

type failing struct{}

func (*failing) Read([]byte) (int, error) { return 0, errors.New("reset") }
