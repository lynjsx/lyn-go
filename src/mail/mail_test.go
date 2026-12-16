package mail_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	stdmail "net/mail"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lyn-framework/lyn-go/lyn"
	"github.com/lyn-framework/lyn-go/src/mail"
	"github.com/lyn-framework/lyn-go/src/queue"
)

func TestMailFromLynNodeAndQueueDispatch(t *testing.T) {
	ctx := context.Background()
	fakeMail := mail.Fake()
	queue.UseDriver(queue.NewMemoryDriver())

	node := lyn.Element("h1", nil, lyn.Text("Welcome to Lyn-Go"))
	msg := mail.New().
		SetFrom("noreply@lyn.dev").
		AddTo("ada@lyn.dev").
		AddCC("cc@lyn.dev").
		AddBCC("bcc@lyn.dev").
		SetSubject("Welcome").
		SetText("Welcome to Lyn-Go").
		SetNode(node)

	if _, err := msg.Queue(ctx); err != nil {
		t.Fatal(err)
	}
	if len(fakeMail.Sent()) != 0 {
		t.Fatal("queued mail should not send before worker runs")
	}
	if ok, err := queue.Default.ProcessNext(ctx, "default"); !ok || err != nil {
		t.Fatalf("worker failed to process queued mail: ok=%v err=%v", ok, err)
	}
	sent := fakeMail.Sent()
	if len(sent) != 1 || sent[0].HTML != "<h1>Welcome to Lyn-Go</h1>" {
		t.Fatalf("unexpected sent mail: %+v", sent)
	}

	fakeMail.Clear()
	if len(fakeMail.Sent()) != 0 {
		t.Fatalf("expected 0 messages after Clear, got %d", len(fakeMail.Sent()))
	}
}

func TestFluentSendLogMailerAndSentHistoryCap(t *testing.T) {
	ctx := context.Background()
	fakeMail := mail.Fake()
	if mail.Default() != fakeMail {
		t.Fatal("expected Default() to return active Fake mailer")
	}

	// Message.Send via MemoryMailer
	if err := mail.New().
		SetFrom("from@lyn.dev").
		AddTo("to@lyn.dev").
		SetSubject("Direct").
		SetHTML("<p>Hi</p>").
		Send(ctx); err != nil {
		t.Fatalf("Message.Send failed: %v", err)
	}
	if len(fakeMail.Sent()) != 1 || fakeMail.Sent()[0].HTML != "<p>Hi</p>" {
		t.Fatalf("unexpected MemoryMailer sent: %+v", fakeMail.Sent())
	}

	// LogMailer
	var logBuf bytes.Buffer
	origOut := log.Writer()
	log.SetOutput(&logBuf)
	defer log.SetOutput(origOut)

	lm := mail.NewLogMailer()
	mail.Use(lm)
	defer mail.Fake()

	if err := mail.New().
		SetFrom("log@lyn.dev").
		AddTo("a@lyn.dev", "b@lyn.dev").
		SetSubject("Logged Email").
		SetText("body").
		Send(ctx); err != nil {
		t.Fatalf("LogMailer.Send failed: %v", err)
	}
	if !strings.Contains(logBuf.String(), "Logged Email") || !strings.Contains(logBuf.String(), "a@lyn.dev,b@lyn.dev") {
		t.Fatalf("unexpected log output: %q", logBuf.String())
	}

	// Exceed maxHistory (50) and verify SentHistory returns newest first capped at 50.
	mm := mail.Fake()
	for i := 0; i < 55; i++ {
		if err := mm.Send(ctx, mail.Message{
			From:    "from@lyn.dev",
			To:      []string{"user@lyn.dev"},
			Subject: "msg-" + strconv.Itoa(i),
		}); err != nil {
			t.Fatal(err)
		}
	}
	hist := mail.SentHistory()
	if len(hist) != 50 {
		t.Fatalf("expected SentHistory capped at 50, got %d", len(hist))
	}
	if hist[0].Subject != "msg-54" || hist[49].Subject != "msg-5" {
		t.Fatalf("unexpected SentHistory ordering: newest=%q oldest=%q", hist[0].Subject, hist[49].Subject)
	}
}

func TestBuildMIMEVariants(t *testing.T) {
	// Plain text only with CC, ReplyTo, and custom Headers
	plainMsg := mail.Message{
		To:      []string{"to@lyn.dev"},
		CC:      []string{"cc1@lyn.dev", "cc2@lyn.dev"},
		ReplyTo: "reply@lyn.dev",
		Subject: "Plain Subject",
		Text:    "Hello plain",
		Headers: map[string]string{"X-Custom": "lyn-123"},
	}
	plain := string(mail.BuildMIME("sender@lyn.dev", plainMsg))
	for _, want := range []string{
		"From: sender@lyn.dev\r\n",
		"To: to@lyn.dev\r\n",
		"Cc: cc1@lyn.dev, cc2@lyn.dev\r\n",
		"Reply-To: reply@lyn.dev\r\n",
		"Subject: Plain Subject\r\n",
		"X-Custom: lyn-123\r\n",
		"Content-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\nHello plain",
	} {
		if !strings.Contains(plain, want) {
			t.Fatalf("plain MIME missing %q:\n%s", want, plain)
		}
	}

	// HTML only
	htmlMsg := mail.Message{
		To:      []string{"to@lyn.dev"},
		Subject: "HTML Only",
		HTML:    "<b>Bold</b>",
	}
	htmlMIME := string(mail.BuildMIME("sender@lyn.dev", htmlMsg))
	if !strings.Contains(htmlMIME, "Content-Type: text/html; charset=utf-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n<b>Bold</b>") {
		t.Fatalf("unexpected HTML-only MIME:\n%s", htmlMIME)
	}

	// Multipart/alternative (both Text and HTML)
	multiMsg := mail.Message{
		To:      []string{"to@lyn.dev"},
		Subject: "Both",
		Text:    "Plain part",
		HTML:    "<p>HTML part</p>",
	}
	multiMIME := string(mail.BuildMIME("sender@lyn.dev", multiMsg))
	if !strings.Contains(multiMIME, "multipart/alternative") ||
		!strings.Contains(multiMIME, "Plain part") ||
		!strings.Contains(multiMIME, "<p>HTML part</p>") {
		t.Fatalf("unexpected multipart MIME:\n%s", multiMIME)
	}
}

type mockSMTPServer struct {
	ln          net.Listener
	port        int
	supportAuth bool
	rejectMail  bool
	mu          sync.Mutex
	authed      bool
	mailFrom    string
	rcptTo      []string
	dataBody    string
	wg          sync.WaitGroup
}

func startMockSMTP(t *testing.T, supportAuth, rejectMail bool) *mockSMTPServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_, portStr, _ := net.SplitHostPort(ln.Addr().String())
	port, _ := strconv.Atoi(portStr)
	s := &mockSMTPServer{
		ln:          ln,
		port:        port,
		supportAuth: supportAuth,
		rejectMail:  rejectMail,
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			s.wg.Add(1)
			go func(c net.Conn) {
				defer s.wg.Done()
				defer c.Close()
				s.handleConn(c)
			}(conn)
		}
	}()
	return s
}

func (s *mockSMTPServer) Close() {
	_ = s.ln.Close()
	s.wg.Wait()
}

func (s *mockSMTPServer) handleConn(conn net.Conn) {
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	rd := bufio.NewReader(conn)
	write := func(line string) { _, _ = conn.Write([]byte(line)) }

	write("220 localhost ESMTP lyn-mock\r\n")
	for {
		line, err := rd.ReadString('\n')
		if err != nil {
			return
		}
		trimmed := strings.TrimRight(line, "\r\n")
		upper := strings.ToUpper(trimmed)

		switch {
		case strings.HasPrefix(upper, "EHLO"), strings.HasPrefix(upper, "HELO"):
			if s.supportAuth {
				write("250-localhost\r\n250 AUTH PLAIN\r\n")
			} else {
				write("250-localhost\r\n250 SIZE 10485760\r\n")
			}
		case strings.HasPrefix(upper, "AUTH PLAIN"):
			s.mu.Lock()
			s.authed = true
			s.mu.Unlock()
			write("235 2.7.0 Authentication successful\r\n")
		case strings.HasPrefix(upper, "MAIL FROM:"):
			if s.rejectMail {
				write("550 5.7.1 Sender rejected\r\n")
				continue
			}
			s.mu.Lock()
			s.mailFrom = trimmed
			s.mu.Unlock()
			write("250 2.1.0 OK\r\n")
		case strings.HasPrefix(upper, "RCPT TO:"):
			s.mu.Lock()
			s.rcptTo = append(s.rcptTo, trimmed)
			s.mu.Unlock()
			write("250 2.1.5 OK\r\n")
		case upper == "DATA":
			write("354 Start mail input; end with <CRLF>.<CRLF>\r\n")
			var body strings.Builder
			for {
				dl, err := rd.ReadString('\n')
				if err != nil {
					return
				}
				if dl == ".\r\n" || dl == ".\n" {
					break
				}
				body.WriteString(dl)
			}
			s.mu.Lock()
			s.dataBody = body.String()
			s.mu.Unlock()
			write("250 2.0.0 Queued\r\n")
		case upper == "QUIT":
			write("221 2.0.0 Bye\r\n")
			return
		case upper == "RSET":
			write("250 OK\r\n")
		default:
			write("500 Unrecognized command\r\n")
		}
	}
}

func TestSMTPMailerSuccessAuthAndErrors(t *testing.T) {
	ctx := context.Background()

	// Default port 587 when Port == 0
	defSMTP := mail.NewSMTPMailer(mail.SMTPConfig{Host: "127.0.0.1"})
	if defSMTP.Cfg.Port != 587 {
		t.Fatalf("expected default SMTP port 587, got %d", defSMTP.Cfg.Port)
	}

	// Missing From error
	if err := defSMTP.Send(ctx, mail.Message{To: []string{"to@lyn.dev"}}); err == nil || !strings.Contains(err.Error(), "missing From") {
		t.Fatalf("expected missing From error, got %v", err)
	}
	// Missing recipients error
	if err := defSMTP.Send(ctx, mail.Message{From: "from@lyn.dev"}); err == nil || !strings.Contains(err.Error(), "missing recipients") {
		t.Fatalf("expected missing recipients error, got %v", err)
	}

	// Successful authenticated SMTP send with DefaultFrom fallback + To/CC/BCC
	authSrv := startMockSMTP(t, true, false)
	defer authSrv.Close()

	mailer := mail.NewSMTPMailer(mail.SMTPConfig{
		Host:        "127.0.0.1",
		Port:        authSrv.port,
		Username:    "lynuser",
		Password:    "lynpass",
		DefaultFrom: "default@lyn.dev",
	})
	msg := mail.New().
		AddTo("to@lyn.dev").
		AddCC("cc@lyn.dev").
		AddBCC("bcc@lyn.dev").
		SetSubject("SMTP Auth Test").
		SetText("hello text").
		SetHTML("<p>hello html</p>")

	if err := mailer.Send(ctx, *msg); err != nil {
		t.Fatalf("authenticated SMTP send failed: %v", err)
	}

	authSrv.mu.Lock()
	if !authSrv.authed || len(authSrv.rcptTo) != 3 || !strings.Contains(authSrv.dataBody, "Subject: SMTP Auth Test") {
		authSrv.mu.Unlock()
		t.Fatalf("unexpected mock SMTP state: authed=%v from=%q rcpts=%v body=%q",
			authSrv.authed, authSrv.mailFrom, authSrv.rcptTo, authSrv.dataBody)
	}
	authSrv.mu.Unlock()

	// Verify recordSent stamped SentAt and recorded in SentHistory
	hist := mail.SentHistory()
	if len(hist) == 0 || hist[0].Subject != "SMTP Auth Test" || hist[0].SentAt.IsZero() {
		t.Fatalf("expected SMTP send recorded in SentHistory with SentAt, got %+v", hist)
	}

	// Unauthenticated SMTP send
	noAuthSrv := startMockSMTP(t, false, false)
	defer noAuthSrv.Close()
	plainMailer := mail.NewSMTPMailer(mail.SMTPConfig{
		Host: "127.0.0.1",
		Port: noAuthSrv.port,
	})
	if err := plainMailer.Send(ctx, mail.Message{
		From:    "plain@lyn.dev",
		To:      []string{"recv@lyn.dev"},
		Subject: "No Auth",
		Text:    "hi",
	}); err != nil {
		t.Fatalf("unauthenticated SMTP send failed: %v", err)
	}

	// Error path: server rejects MAIL FROM with 550
	errSrv := startMockSMTP(t, false, true)
	defer errSrv.Close()
	errMailer := mail.NewSMTPMailer(mail.SMTPConfig{
		Host: "127.0.0.1",
		Port: errSrv.port,
	})
	if err := errMailer.Send(ctx, mail.Message{
		From:    "bad@lyn.dev",
		To:      []string{"recv@lyn.dev"},
		Subject: "Rejected",
		Text:    "nope",
	}); err == nil || !strings.Contains(err.Error(), "550") {
		t.Fatalf("expected 550 SMTP error, got %v", err)
	}
}

func TestAttachmentsBuildMIMEAndAssertSent(t *testing.T) {
	ctx := context.Background()
	mm := mail.Fake()

	// AssertSent on empty mailer
	if mm.AssertSent(nil) || mm.AssertSent(func(mail.Message) bool { return true }) {
		t.Fatal("expected AssertSent false on empty mailer")
	}

	rawPDF := bytes.Repeat([]byte("PDF-DATA-0123456789"), 10)
	msg := mail.New().
		SetFrom("billing@lyn.dev").
		AddTo("ada@lyn.dev").
		SetSubject("Monthly Statement").
		SetText("Attached is your statement.").
		SetHTML("<p>Attached is your statement.</p>").
		AttachData("statement.pdf", "application/pdf", rawPDF).
		AttachData("empty.bin", "", nil)

	// Append an attachment with empty ContentType directly to exercise BuildMIME fallback
	msg.Attachments = append(msg.Attachments, mail.Attachment{
		Filename: "raw.dat",
		Data:     []byte("abc"),
	})

	if err := msg.Send(ctx); err != nil {
		t.Fatal(err)
	}
	if !mm.AssertSent(nil) {
		t.Fatal("expected AssertSent(nil) true after Send")
	}
	if !mm.AssertSent(func(m mail.Message) bool { return m.Subject == "Monthly Statement" && len(m.Attachments) == 3 }) {
		t.Fatal("expected AssertSent matching subject & attachments")
	}
	if mm.AssertSent(func(m mail.Message) bool { return m.Subject == "Other" }) {
		t.Fatal("expected AssertSent false for non-matching predicate")
	}

	// BuildMIME with attachments emits valid RFC 5322 multipart/mixed
	rawMIME := mail.BuildMIME("billing@lyn.dev", *msg)
	parsed, err := stdmail.ReadMessage(bytes.NewReader(rawMIME))
	if err != nil {
		t.Fatalf("stdmail.ReadMessage failed: %v\n%s", err, string(rawMIME))
	}
	mediaType, params, err := mime.ParseMediaType(parsed.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/mixed" {
		t.Fatalf("expected multipart/mixed, got %q err=%v", mediaType, err)
	}

	mr := multipart.NewReader(parsed.Body, params["boundary"])
	var parts int
	var decodedPDF []byte
	for {
		p, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("NextPart failed: %v", err)
		}
		parts++
		body, _ := io.ReadAll(p)
		if p.FileName() == "statement.pdf" {
			clean := strings.ReplaceAll(strings.ReplaceAll(string(body), "\r", ""), "\n", "")
			decodedPDF, err = base64.StdEncoding.DecodeString(clean)
			if err != nil {
				t.Fatalf("base64 decode attachment failed: %v", err)
			}
		}
	}
	if parts != 4 || !bytes.Equal(decodedPDF, rawPDF) {
		t.Fatalf("expected 4 MIME parts and matching PDF bytes: parts=%d pdfLen=%d", parts, len(decodedPDF))
	}
}

func TestHTTPAPIMailersResendPostmarkMailgunAndErrors(t *testing.T) {
	ctx := context.Background()

	// 1. Resend
	var resendAuth string
	var resendBody map[string]any
	resendSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resendAuth = r.Header.Get("Authorization")
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &resendBody)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"re_123"}`))
	}))
	defer resendSrv.Close()

	resend := mail.NewResendMailer("re_key", "default@lyn.dev",
		mail.WithAPIEndpoint(resendSrv.URL),
		mail.WithHTTPClient(resendSrv.Client()),
	)
	fullMsg := mail.New().
		AddTo("ada@lyn.dev").
		AddCC("cc@lyn.dev").
		AddBCC("bcc@lyn.dev").
		SetSubject("HTTP Test").
		SetText("hello text").
		SetHTML("<b>hello html</b>").
		AttachData("note.txt", "text/plain", []byte("hello"))
	fullMsg.ReplyTo = "reply@lyn.dev"
	fullMsg.Headers = map[string]string{"X-Tag": "v1"}

	if err := resend.Send(nil, *fullMsg); err != nil {
		t.Fatalf("Resend Send failed: %v", err)
	}
	if resendAuth != "Bearer re_key" || resendBody["from"] != "default@lyn.dev" || resendBody["reply_to"] != "reply@lyn.dev" {
		t.Fatalf("unexpected Resend request: auth=%q body=%+v", resendAuth, resendBody)
	}

	// 2. Postmark
	var pmToken string
	var pmBody map[string]any
	pmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pmToken = r.Header.Get("X-Postmark-Server-Token")
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &pmBody)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"MessageID":"pm_123"}`))
	}))
	defer pmSrv.Close()

	pm := mail.NewPostmarkMailer("pm_secret", "pm@lyn.dev",
		mail.WithAPIEndpoint(pmSrv.URL),
		mail.WithHTTPClient(pmSrv.Client()),
	)
	pmMsg := *fullMsg
	pmMsg.Attachments = append(pmMsg.Attachments, mail.Attachment{Filename: "raw.bin", Data: []byte("x")})
	if err := pm.Send(ctx, pmMsg); err != nil {
		t.Fatalf("Postmark Send failed: %v", err)
	}
	if pmToken != "pm_secret" || pmBody["From"] != "pm@lyn.dev" || pmBody["HtmlBody"] != "<b>hello html</b>" {
		t.Fatalf("unexpected Postmark request: token=%q body=%+v", pmToken, pmBody)
	}

	// 3. Mailgun (form-urlencoded without attachments AND multipart/form-data with attachments)
	var mgPath, mgAuth, mgCT, mgRaw string
	mgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mgPath = r.URL.Path
		mgAuth = r.Header.Get("Authorization")
		mgCT = r.Header.Get("Content-Type")
		b, _ := io.ReadAll(r.Body)
		mgRaw = string(b)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"mg_123"}`))
	}))
	defer mgSrv.Close()

	mg := mail.NewMailgunMailer("mg_key", "mg.lyn.dev", "mg@lyn.dev",
		mail.WithAPIEndpoint(mgSrv.URL),
		mail.WithHTTPClient(mgSrv.Client()),
	)
	noAttMsg := *fullMsg
	noAttMsg.Attachments = nil
	if err := mg.Send(ctx, noAttMsg); err != nil {
		t.Fatalf("Mailgun form Send failed: %v", err)
	}
	if mgPath != "/mg.lyn.dev/messages" || !strings.HasPrefix(mgAuth, "Basic ") ||
		!strings.Contains(mgCT, "application/x-www-form-urlencoded") || !strings.Contains(mgRaw, "subject=HTTP+Test") {
		t.Fatalf("unexpected Mailgun form request: path=%q ct=%q raw=%q", mgPath, mgCT, mgRaw)
	}

	// Mailgun with attachments -> multipart/form-data
	if err := mg.Send(ctx, *fullMsg); err != nil {
		t.Fatalf("Mailgun multipart Send failed: %v", err)
	}
	if !strings.HasPrefix(mgCT, "multipart/form-data") || !strings.Contains(mgRaw, `filename="note.txt"`) {
		t.Fatalf("unexpected Mailgun multipart request: ct=%q raw=%q", mgCT, mgRaw)
	}

	// 4. Error & edge branches
	if err := mail.NewResendMailer("", "a@b.com").Send(ctx, *fullMsg); err == nil {
		t.Fatal("expected missing API key error")
	}
	if err := mail.NewResendMailer("k", "").Send(ctx, mail.Message{To: []string{"a@b.com"}}); err == nil {
		t.Fatal("expected missing From error")
	}
	if err := mail.NewResendMailer("k", "a@b.com").Send(ctx, mail.Message{}); err == nil {
		t.Fatal("expected missing recipients error")
	}
	if err := mail.NewMailgunMailer("k", "", "a@b.com").Send(ctx, *fullMsg); err == nil {
		t.Fatal("expected missing mailgun domain error")
	}
	badProv := &mail.HTTPAPIMailer{Provider: "unknown", APIKey: "k", DefaultFrom: "a@b.com"}
	if err := badProv.Send(ctx, *fullMsg); err == nil {
		t.Fatal("expected unsupported provider error")
	}
	badURL := mail.NewResendMailer("k", "a@b.com", mail.WithAPIEndpoint("://bad-url"))
	if err := badURL.Send(ctx, *fullMsg); err == nil {
		t.Fatal("expected invalid URL error")
	}

	// Non-2xx status error + nil Client fallback
	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"message":"invalid key"}`))
	}))
	errURL := errSrv.URL
	errMailer := mail.NewResendMailer("bad", "a@b.com", mail.WithAPIEndpoint(errURL), mail.WithHTTPClient(nil))
	errMailer.Client = nil
	if err := errMailer.Send(ctx, *fullMsg); err == nil || !strings.Contains(err.Error(), "HTTP 401") {
		t.Fatalf("expected HTTP 401 error, got %v", err)
	}
	errSrv.Close()

	// Transport error on closed server
	if err := errMailer.Send(ctx, *fullMsg); err == nil {
		t.Fatal("expected transport error on closed server")
	}
}
