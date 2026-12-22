package mail_test

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/internal/activity"
	"github.com/lynjsx/lyn-go/src/mail"
	"github.com/lynjsx/lyn-go/src/queue"
)

// keepMail makes this test program keep mail as an app in development does.
func keepMail(t *testing.T) *activity.Store {
	t.Helper()
	dir := t.TempDir()
	t.Cleanup(activity.ForTest(dir))
	s := activity.New(dir)
	s.Renew()
	old := mail.Default()
	t.Cleanup(func() { mail.Use(old) })
	return s
}

func order() *mail.Message {
	m := mail.New().SetFrom("Shop <shop@x.example>").AddTo("ann@x.example").AddCC("cc@x.example").AddBCC("bcc@x.example").SetSubject("Your order").SetText("It is on its way")
	m.Headers = map[string]string{"X-Order": "7"}
	return m
}

type ownMailer func(context.Context, mail.Message) error

func (f ownMailer) Send(ctx context.Context, m mail.Message) error { return f(ctx, m) }

func TestMailIsKept(t *testing.T) {
	log.SetOutput(io.Discard)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.Header.Get("Authorization"), "wrong") {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte("no"))
		}
	}))
	defer api.Close()
	smtp := func(o smtpOpts) mail.Mailer {
		srv := startSMTP(t, o)
		return mail.NewSMTPMailer(mail.SMTPConfig{Host: "127.0.0.1", Port: srv.port, DefaultFrom: "default@x.example"})
	}
	memory := mail.NewMemoryMailer()
	for name, c := range map[string]struct {
		mailer            mail.Mailer
		transport, status string
	}{
		"memory":      {memory, "memory", "logged"},
		"log":         {mail.NewLogMailer(), "log", "logged"},
		"smtp":        {smtp(smtpOpts{}), "smtp", "sent"},
		"smtp fails":  {smtp(smtpOpts{rejectData: true}), "smtp", "failed"},
		"smtp is off": {mail.NewSMTPMailer(mail.SMTPConfig{Host: "127.0.0.1", Port: 1}), "smtp", "failed"},
		"api":         {mail.NewResendMailer("key", "default@x.example", mail.WithAPIEndpoint(api.URL)), "resend", "sent"},
		"api fails":   {mail.NewResendMailer("wrong", "default@x.example", mail.WithAPIEndpoint(api.URL)), "resend", "failed"},
		"own":         {ownMailer(func(context.Context, mail.Message) error { return nil }), "ownMailer", "sent"},
		"own fails":   {ownMailer(func(context.Context, mail.Message) error { return errors.New("no paper") }), "ownMailer", "failed"},
		"no name":     {struct{ ownMailer }{func(context.Context, mail.Message) error { return nil }}, "custom", "sent"},
		"around":      {ownMailer(memory.Send), "memory", "logged"}, // the app's own around one of these: once
	} {
		s := keepMail(t)
		mail.Use(c.mailer)
		err := order().Send(context.Background())
		if (err != nil) != (c.status == "failed") {
			t.Errorf("%s: %v", name, err)
		}
		mails := s.Mails()
		if len(mails) != 1 {
			t.Errorf("%s: %d mails", name, len(mails))
			continue
		}
		m := mails[0]
		if m.Transport != c.transport || m.Status != c.status || (m.Error != nil) != (err != nil) || m.Recipients != 3 || *m.From != "Shop <shop@x.example>" || *m.Text != "It is on its way" || m.HTML != nil || m.BCC[0] != "bcc@x.example" {
			t.Errorf("%s: %+v", name, m)
		}
		if err != nil && !strings.Contains(err.Error(), *m.Error) {
			t.Errorf("%s: it failed with %v, kept is %s", name, err, *m.Error)
		}
		if strings.HasPrefix(name, "smtp") { // the headers of the message that was built
			if h := m.Headers; len(h) != 3 || h[0].Name != "MIME-Version" || h[1].Value != "7" || h[2].Value != "text/plain; charset=utf-8" {
				t.Errorf("%s: headers %v", name, m.Headers)
			}
		} else if len(m.Headers) != 1 {
			t.Errorf("%s: headers %v", name, m.Headers)
		}
	}
}

func TestHeadersOfKeptMail(t *testing.T) {
	s := keepMail(t)
	srv := startSMTP(t, smtpOpts{})
	mail.Use(mail.NewSMTPMailer(mail.SMTPConfig{Host: "127.0.0.1", Port: srv.port, DefaultFrom: "default@x.example"}))
	m := mail.New().AddTo("a@x.example").SetText("a").SetHTML("<p>a</p>")
	if err := m.Send(context.Background()); err != nil {
		t.Fatal(err)
	}
	m.AttachData("a.txt", "text/plain", []byte("secret"))
	if err := m.Send(context.Background()); err != nil {
		t.Fatal(err)
	}
	kept := s.Mails()
	if v := kept[1].Headers[1].Value; !strings.HasPrefix(v, "multipart/alternative; ") || *kept[1].From != "default@x.example" {
		t.Errorf("%+v", kept[1])
	}
	if v := kept[0].Headers[1].Value; !strings.HasPrefix(v, "multipart/mixed; ") || kept[0].Attachments[0].Name != "a.txt" || *kept[0].Attachments[0].Bytes != 6 {
		t.Errorf("%+v", kept[0])
	}
}

// A message that was refused before the mail server had it is an error of the app, not a mail; what a test's fake
// mailer takes isn't one either.
func TestMailThatIsNotKept(t *testing.T) {
	s := keepMail(t)
	mail.Use(mail.NewSMTPMailer(mail.SMTPConfig{Host: "127.0.0.1", Port: 1}))
	for _, m := range []*mail.Message{mail.New().AddTo("a@x.example"), mail.New().SetFrom("a@x.example"), mail.New().SetFrom("a@x.example").AddTo("b@x.example\r\nX: y")} {
		if m.Send(context.Background()) == nil {
			t.Error("it was sent")
		}
	}
	fake := mail.Fake()
	_ = order().Send(context.Background())
	mail.Use(ownMailer(fake.Send))
	_ = order().Send(context.Background())
	if len(s.Mails()) != 0 || len(fake.Sent()) != 2 {
		t.Errorf("kept %v", s.Mails())
	}
	mail.Use(mail.NewMemoryMailer())
	t.Setenv("LYN_ENV", "production")
	if err := order().Send(context.Background()); err != nil {
		t.Error(err)
	}
	t.Setenv("LYN_ENV", "")
	if len(s.Mails()) != 0 {
		t.Error("kept in production")
	}
}

// Queued mail is kept when the worker sends it, and mail goes out also where nothing can be kept.
func TestKeptMailOfAWorker(t *testing.T) {
	s := keepMail(t)
	mail.Use(mail.NewMemoryMailer())
	old := queue.Default.Driver()
	t.Cleanup(func() { queue.UseDriver(old) })
	queue.UseDriver(queue.NewMemoryDriver())
	if _, err := order().Queue(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(s.Mails()) != 0 {
		t.Error("kept before it was sent")
	}
	if ok, err := queue.Default.ProcessNext(context.Background(), "default"); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if len(s.Mails()) != 1 {
		t.Errorf("mails %v", s.Mails())
	}
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(activity.ForTest(file))
	memory := mail.NewMemoryMailer()
	mail.Use(memory)
	if err := order().Send(nil); err != nil || len(memory.Sent()) != 1 { //nolint:staticcheck // (an app may do that)
		t.Errorf("without a folder: %v", err)
	}
}

func TestKeepingABigMailIsQuick(t *testing.T) {
	s := keepMail(t)
	mail.Use(mail.NewMemoryMailer())
	big := strings.Repeat("\xff\xfe<p>", 3<<20)
	start := time.Now()
	if err := mail.New().AddTo("a@x.example").SetHTML(big).Send(context.Background()); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("15 MB took %v", took)
	}
	if m := s.Mails()[0]; !m.Cut || len(*m.HTML) > 256<<10+3 {
		t.Errorf("%d bytes", len(*m.HTML))
	}
}
