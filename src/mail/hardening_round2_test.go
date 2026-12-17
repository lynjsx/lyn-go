package mail

import (
	"bytes"
	"context"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// H-38: one recipient field must stay one recipient. Typed into a "send to a friend" or sign-up form,
// "me@x, someone@y" made the HTTP mail providers deliver to both.
func TestH38OneRecipientFieldIsOneRecipient(t *testing.T) {
	var body string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body = string(b)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer api.Close()
	m := NewPostmarkMailer("key", "shop@example.com", WithAPIEndpoint(api.URL))
	for _, to := range []string{
		"me@example.com, victim@example.org",
		"me@example.com,victim@example.org,",
		"Me <me@example.com>, Victim <victim@example.org>",
		"me@example.com;victim@example.org",
	} {
		body = ""
		err := m.Send(context.Background(), *New().AddTo(to).SetSubject("s").SetText("t"))
		if err == nil || strings.Contains(body, "victim") {
			t.Errorf("To %q was sent: %s", to, body)
		}
	}
	for _, to := range []string{"me@example.com", "Me <me@example.com>", `"Last, First" <me@example.com>`, "root@localhost"} {
		if err := m.Send(context.Background(), *New().AddTo(to).SetSubject("s").SetText("t")); err != nil {
			t.Errorf("To %q: %v", to, err)
		}
	}
}

// H-40: an address can't write its own line into the log.
func TestH40LogMailerQuotesAddresses(t *testing.T) {
	var buf bytes.Buffer
	log.SetOutput(&buf)
	defer log.SetOutput(io.Discard)
	_ = NewLogMailer().Send(context.Background(), *New().AddTo("a@example.com\n2026/12/17 FORGED\x1b[2J").SetSubject("s"))
	if out := buf.String(); strings.Contains(out, "\n2026/12/17 FORGED") || strings.Contains(out, "\x1b") {
		t.Fatalf("forged log line: %q", out)
	}
}

// H-40: password-reset links and attachments must not pile up in a production process.
func TestH40ProductionKeepsNoSentMail(t *testing.T) {
	t.Setenv("APP_ENV", "production")
	mailMu.Lock()
	sentHistory = nil
	mailMu.Unlock()
	mm := NewMemoryMailer()
	for i := 0; i < 3*maxHistory; i++ {
		_ = mm.Send(context.Background(), *New().AddTo("a@example.com").SetText("reset token"))
	}
	_ = NewLogMailer().Send(context.Background(), *New().AddTo("a@example.com").SetText("reset token"))
	if n := len(SentHistory()); n != 0 {
		t.Errorf("SentHistory holds %d messages in production", n)
	}
	if n := len(mm.Sent()); n > maxHistory {
		t.Errorf("the in-memory mailer holds %d messages in production", n)
	}
}
