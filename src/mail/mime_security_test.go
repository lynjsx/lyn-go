package mail_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	stdmail "net/mail"
	"strings"
	"testing"

	"github.com/lyn-framework/lyn-go/src/mail"
)

// Regression: Subject, Reply-To, From and custom headers were written raw, allowing header injection.
func TestHeaderInjectionRejected(t *testing.T) {
	base := func() mail.Message { return mail.Message{To: []string{"user@x.com"}, Subject: "ok", Text: "hi"} }
	cases := map[string]func(*mail.Message, *string){
		"subject":       func(m *mail.Message, _ *string) { m.Subject = "Hello\r\nBcc: attacker@evil.com" },
		"subject-lf":    func(m *mail.Message, _ *string) { m.Subject = "Hello\nX-Injected: 1" },
		"reply-to":      func(m *mail.Message, _ *string) { m.ReplyTo = "a@b.com\r\nX-Reply-Inj: 1" },
		"from":          func(_ *mail.Message, f *string) { *f = "Evil <a@b.com>\r\nBcc: x@y.z" },
		"to":            func(m *mail.Message, _ *string) { m.To = []string{"u@x.com\r\nBcc: x@y.z"} },
		"cc":            func(m *mail.Message, _ *string) { m.CC = []string{"u@x.com\nX: 1"} },
		"bcc":           func(m *mail.Message, _ *string) { m.BCC = []string{"u@x.com\x00"} },
		"header-value":  func(m *mail.Message, _ *string) { m.Headers = map[string]string{"X-Tag": "a\r\nBcc: x@y.z"} },
		"header-key":    func(m *mail.Message, _ *string) { m.Headers = map[string]string{"X-A\r\nBcc": "x@y.z"} },
		"header-space":  func(m *mail.Message, _ *string) { m.Headers = map[string]string{"Bad Name": "v"} },
		"header-colon":  func(m *mail.Message, _ *string) { m.Headers = map[string]string{"X:Y": "v"} },
		"header-empty":  func(m *mail.Message, _ *string) { m.Headers = map[string]string{"": "v"} },
		"reserved":      func(m *mail.Message, _ *string) { m.Headers = map[string]string{"content-type": "text/evil"} },
		"reserved-bcc":  func(m *mail.Message, _ *string) { m.Headers = map[string]string{"Bcc": "x@y.z"} },
		"att-ctype":     func(m *mail.Message, _ *string) { m.AttachData("a.txt", "text/plain\r\nX-Evil: 1", nil) },
		"att-filename":  func(m *mail.Message, _ *string) { m.AttachData("a\r\n.txt", "text/plain", nil) },
		"bad-non-ascii": func(m *mail.Message, _ *string) { m.To = []string{"José <<broken"} },
	}
	for name, mutate := range cases {
		msg, from := base(), "app@x.com"
		mutate(&msg, &from)
		if _, err := mail.EncodeMIME(from, msg); !errors.Is(err, mail.ErrInvalidHeader) {
			t.Fatalf("%s: expected ErrInvalidHeader, got %v", name, err)
		}
		if err := mail.ValidateMessage(from, msg); !errors.Is(err, mail.ErrInvalidHeader) {
			t.Fatalf("%s: ValidateMessage should fail, got %v", name, err)
		}
		// The best-effort BuildMIME must never emit an injected header line.
		raw := mail.BuildMIME(from, msg)
		parsed, err := stdmail.ReadMessage(bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("%s: BuildMIME output not parseable: %v\n%s", name, err, raw)
		}
		for _, h := range []string{"Bcc", "X-Injected", "X-Reply-Inj", "X-Evil"} {
			if parsed.Header.Get(h) != "" {
				t.Fatalf("%s: injected header %s present:\n%s", name, h, raw)
			}
		}
		if ct := parsed.Header.Get("Content-Type"); strings.Contains(ct, "evil") {
			t.Fatalf("%s: reserved header overridden: %s", name, ct)
		}
	}
	msg := base()
	msg.Headers = map[string]string{"X-Tag": "v1", "List-Unsubscribe": "<mailto:u@x.com>"}
	msg.AttachData("ok.txt", "text/plain; charset=utf-8", []byte("x"))
	if _, err := mail.EncodeMIME("App <app@x.com>", msg); err != nil {
		t.Fatalf("valid message rejected: %v", err)
	}
}

func TestMailersRejectHeaderInjection(t *testing.T) {
	evil := mail.Message{To: []string{"u@x.com"}, Subject: "Hi\r\nBcc: attacker@evil.com", Text: "x"}
	smtpM := mail.NewSMTPMailer(mail.SMTPConfig{Host: "127.0.0.1", Port: 1, DefaultFrom: "a@b.c"})
	if err := smtpM.Send(context.Background(), evil); !errors.Is(err, mail.ErrInvalidHeader) {
		t.Fatalf("SMTP should reject before dialing, got %v", err)
	}
	api := mail.NewResendMailer("k", "a@b.c", mail.WithAPIEndpoint("http://127.0.0.1:1"))
	if err := api.Send(context.Background(), evil); !errors.Is(err, mail.ErrInvalidHeader) {
		t.Fatalf("HTTP API mailer should reject, got %v", err)
	}
}

func TestNonASCIIHeadersAreRFC2047Encoded(t *testing.T) {
	msg := mail.Message{
		To:      []string{"Zoë Ünïcode <zoe@x.com>", "plain@x.com"},
		CC:      []string{"Café <cafe@x.com>"},
		ReplyTo: "Søren <soren@x.com>",
		Subject: "Café ✓ résumé",
		Headers: map[string]string{"X-Note": "naïve"},
		Text:    "hi",
	}
	msg.AttachData("résumé.pdf", "application/pdf", []byte("pdf"))
	raw, err := mail.EncodeMIME("José Núñez <jose@x.com>", msg)
	if err != nil {
		t.Fatal(err)
	}
	head := string(raw[:bytes.Index(raw, []byte("\r\n\r\n"))])
	if !isASCIIString(head) {
		t.Fatalf("headers must be 7-bit ASCII:\n%s", head)
	}
	parsed, err := stdmail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	dec := new(mime.WordDecoder)
	if s, _ := dec.DecodeHeader(parsed.Header.Get("Subject")); s != "Café ✓ résumé" {
		t.Fatalf("subject round-trip failed: %q", s)
	}
	if s, _ := dec.DecodeHeader(parsed.Header.Get("X-Note")); s != "naïve" {
		t.Fatalf("custom header round-trip failed: %q", s)
	}
	from, err := parsed.Header.AddressList("From")
	if err != nil || from[0].Name != "José Núñez" || from[0].Address != "jose@x.com" {
		t.Fatalf("From round-trip failed: %+v %v", from, err)
	}
	to, err := parsed.Header.AddressList("To")
	if err != nil || len(to) != 2 || to[0].Name != "Zoë Ünïcode" || to[1].Address != "plain@x.com" {
		t.Fatalf("To round-trip failed: %+v %v", to, err)
	}
	if rt, err := parsed.Header.AddressList("Reply-To"); err != nil || rt[0].Name != "Søren" {
		t.Fatalf("Reply-To round-trip failed: %+v %v", rt, err)
	}
	_, params, _ := mime.ParseMediaType(parsed.Header.Get("Content-Type"))
	mr := multipart.NewReader(parsed.Body, params["boundary"])
	var names []string
	for {
		p, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, p.FileName())
	}
	if len(names) != 2 || names[1] != "résumé.pdf" {
		t.Fatalf("attachment filename round-trip failed: %q", names)
	}

	// Unparseable non-ASCII is left for BuildMIME best effort (and rejected by EncodeMIME).
	if out := string(mail.BuildMIME("Jösé <<bad", mail.Message{To: []string{"a@b.c"}})); !strings.Contains(out, "From: Jösé <<bad\r\n") {
		t.Fatalf("unexpected best-effort From: %s", out)
	}
	// Invalid attachment content type falls back to application/octet-stream in BuildMIME.
	bad := mail.Message{To: []string{"a@b.c"}, Attachments: []mail.Attachment{{Filename: "x", ContentType: "///"}}}
	if out := string(mail.BuildMIME("a@b.c", bad)); !strings.Contains(out, "Content-Type: application/octet-stream; name=x") {
		t.Fatalf("expected octet-stream fallback: %s", out)
	}
}

func isASCIIString(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

// Regression: the fixed boundary "lyn-mime-boundary-alt" let body content forge extra MIME parts.
func TestRandomBoundariesPreventPartForgery(t *testing.T) {
	msg := mail.Message{To: []string{"u@x"}, Text: "t",
		HTML: "<p>hi</p>\r\n--lyn-mime-boundary-alt\r\nContent-Type: text/html\r\n\r\n<b>forged part</b>"}
	raw1 := mail.BuildMIME("app@x.com", msg)
	raw2 := mail.BuildMIME("app@x.com", msg)
	parsed, err := stdmail.ReadMessage(bytes.NewReader(raw1))
	if err != nil {
		t.Fatal(err)
	}
	mt, params, _ := mime.ParseMediaType(parsed.Header.Get("Content-Type"))
	if mt != "multipart/alternative" || !strings.HasPrefix(params["boundary"], "lyn-") || len(params["boundary"]) != 36 {
		t.Fatalf("unexpected boundary: %s %v", mt, params)
	}
	if bytes.Contains(raw2, []byte(params["boundary"])) {
		t.Fatal("boundaries must differ between messages")
	}
	mr := multipart.NewReader(parsed.Body, params["boundary"])
	var bodies []string
	for {
		p, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(p) // multipart.Reader decodes quoted-printable
		bodies = append(bodies, string(b))
	}
	if len(bodies) != 2 || !strings.Contains(bodies[1], "<b>forged part</b>") {
		t.Fatalf("expected exactly 2 parts with forged text kept inside HTML, got %q", bodies)
	}
}

// Regression: bare LF / CR line endings and >998-octet lines were emitted unchanged.
func TestBodyLineEndingsAndLength(t *testing.T) {
	long := strings.Repeat("x", 5000)
	msg := mail.Message{To: []string{"u@x"}, Text: "a\nb\rc\r\nd=e\n" + long, HTML: "<p>" + long + "</p>\n<i>end</i>"}
	raw := mail.BuildMIME("app@x.com", msg)
	for i, line := range strings.Split(string(raw), "\r\n") {
		if strings.ContainsAny(line, "\r\n") {
			t.Fatalf("line %d has a bare CR/LF: %q", i, line)
		}
		if len(line) > 998 {
			t.Fatalf("line %d is %d octets", i, len(line))
		}
	}
	parsed, _ := stdmail.ReadMessage(bytes.NewReader(raw))
	_, params, _ := mime.ParseMediaType(parsed.Header.Get("Content-Type"))
	mr := multipart.NewReader(parsed.Body, params["boundary"])
	p, err := mr.NextPart()
	if err != nil {
		t.Fatal(err)
	}
	if p.Header.Get("Content-Transfer-Encoding") != "" { // stripped by the reader after decoding
		t.Fatalf("unexpected CTE: %v", p.Header)
	}
	b, _ := io.ReadAll(p)
	if want := "a\r\nb\r\nc\r\nd=e\r\n" + long; string(b) != want {
		t.Fatalf("decoded text mismatch: %q", string(b)[:40])
	}
}
