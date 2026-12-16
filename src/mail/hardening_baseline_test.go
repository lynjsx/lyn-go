package mail_test

// Regression tests for the cross-port hardening baseline (reports/hardening-baseline.md).

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/src/mail"
)

// H-31: the Mailgun domain is path-escaped, so it cannot add path segments or a query.
func TestBaselineMailgunDomainEscaped(t *testing.T) {
	var escPath, rawQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		escPath, rawQuery = r.URL.EscapedPath(), r.URL.RawQuery
		_, _ = w.Write([]byte(`{"id":"1"}`))
	}))
	defer srv.Close()
	mg := mail.NewMailgunMailer("key", "mg.example/../admin?x=1", "a@b.c", mail.WithAPIEndpoint(srv.URL), mail.WithHTTPClient(srv.Client()))
	if err := mg.Send(context.Background(), mail.Message{To: []string{"u@x.com"}, Subject: "s", Text: "t"}); err != nil {
		t.Fatal(err)
	}
	if rawQuery != "" || !strings.HasPrefix(escPath, "/mg.example%2F..%2Fadmin%3Fx=1/messages") {
		t.Fatalf("domain not escaped: path=%q query=%q", escPath, rawQuery)
	}
}
