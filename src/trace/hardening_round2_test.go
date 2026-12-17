package trace

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// H-40: the trace ID comes from the client. Anything but hex made an OTLP collector refuse the whole
// batch, so one request could hide up to 512 other spans, and the text was passed on to every service
// called while handling the request.
func TestH40TraceparentMustBeHex(t *testing.T) {
	serve := func(tp string) string {
		h := Middleware()(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("traceparent", tp)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Header().Get("traceparent")
	}
	const id, span = "4bf92f3577b34da6a3ce929d0e0e4736", "00f067aa0ba902b7"
	if out := serve("00-" + id + "-" + span + "-01"); !strings.Contains(out, id) {
		t.Errorf("a valid trace was not continued: %q", out)
	}
	for _, bad := range []string{
		"00-<script>alert(1)</script>aaaaaaa-" + span + "-01",
		"00-" + id + "-zzzzzzzzzzzzzzzz-01",
		"00-" + strings.Repeat("0", 32) + "-" + span + "-01",
		"00-" + id + "-" + strings.Repeat("0", 16) + "-01",
		"00-" + strings.ToUpper(id) + "-" + span + "-01",
	} {
		ctxID := strings.Split(bad, "-")[1]
		if out := serve(bad); strings.Contains(out, ctxID) {
			t.Errorf("traceparent %q was continued as %q", bad, out)
		}
	}
}
