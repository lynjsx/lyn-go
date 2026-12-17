package mail_test

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"math/big"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/src/mail"
)

type smtpOpts struct {
	noGreeting  bool          // accept but never send 220
	hangOnEHLO  bool          // greet, then never answer
	startTLS    *tls.Config   // advertise & support STARTTLS
	implicitTLS *tls.Config   // listener speaks TLS from the first byte
	auth        bool          // advertise AUTH PLAIN
	rejectRcpt  bool          // 550 on RCPT TO
	rejectData  bool          // 554 after the DATA payload
	rejectAuth  bool          // 535 on AUTH
	rejectDATA  bool          // 451 on the DATA command itself
	greetDelay  time.Duration // delay before greeting
}

type smtpServer struct {
	ln   net.Listener
	port int
	opts smtpOpts

	mu       sync.Mutex
	mailFrom string
	rcpts    []string
	data     string
	tlsSeen  bool
	authed   bool
	stop     chan struct{}
	wg       sync.WaitGroup
}

func startSMTP(t *testing.T, opts smtpOpts) *smtpServer {
	t.Helper()
	var ln net.Listener
	var err error
	if opts.implicitTLS != nil {
		ln, err = tls.Listen("tcp", "127.0.0.1:0", opts.implicitTLS)
	} else {
		ln, err = net.Listen("tcp", "127.0.0.1:0")
	}
	if err != nil {
		t.Fatal(err)
	}
	s := &smtpServer{ln: ln, port: ln.Addr().(*net.TCPAddr).Port, opts: opts, stop: make(chan struct{})}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			s.wg.Add(1)
			go func() {
				defer s.wg.Done()
				defer c.Close()
				s.handle(c)
			}()
		}
	}()
	t.Cleanup(func() {
		close(s.stop)
		_ = ln.Close()
		s.wg.Wait()
	})
	return s
}

func (s *smtpServer) handle(conn net.Conn) {
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, ok := conn.(*tls.Conn); ok {
		s.mu.Lock()
		s.tlsSeen = true
		s.mu.Unlock()
	}
	if s.opts.noGreeting {
		<-s.stop
		return
	}
	time.Sleep(s.opts.greetDelay)
	rd := bufio.NewReader(conn)
	write := func(l string) { _, _ = conn.Write([]byte(l)) }
	write("220 mock ESMTP\r\n")
	for {
		line, err := rd.ReadString('\n')
		if err != nil {
			return
		}
		cmd := strings.TrimRight(line, "\r\n")
		up := strings.ToUpper(cmd)
		switch {
		case strings.HasPrefix(up, "EHLO"):
			if s.opts.hangOnEHLO {
				<-s.stop
				return
			}
			ext := "250-mock\r\n"
			if s.opts.startTLS != nil {
				ext += "250-STARTTLS\r\n"
			}
			if s.opts.auth {
				ext += "250-AUTH PLAIN\r\n"
			}
			write(ext + "250 8BITMIME\r\n")
		case up == "STARTTLS":
			write("220 go ahead\r\n")
			tc := tls.Server(conn, s.opts.startTLS)
			if tc.Handshake() != nil {
				return
			}
			s.mu.Lock()
			s.tlsSeen = true
			s.mu.Unlock()
			conn, rd = tc, bufio.NewReader(tc)
			write = func(l string) { _, _ = tc.Write([]byte(l)) }
		case strings.HasPrefix(up, "AUTH") && s.opts.rejectAuth:
			write("535 bad credentials\r\n")
		case up == "DATA" && s.opts.rejectDATA:
			write("451 try later\r\n")
		case strings.HasPrefix(up, "AUTH"):
			s.mu.Lock()
			s.authed = true
			s.mu.Unlock()
			write("235 ok\r\n")
		case strings.HasPrefix(up, "MAIL FROM:"):
			s.mu.Lock()
			s.mailFrom = cmd
			s.mu.Unlock()
			write("250 ok\r\n")
		case strings.HasPrefix(up, "RCPT TO:"):
			if s.opts.rejectRcpt {
				write("550 no such user\r\n")
				continue
			}
			s.mu.Lock()
			s.rcpts = append(s.rcpts, cmd)
			s.mu.Unlock()
			write("250 ok\r\n")
		case up == "DATA":
			write("354 go\r\n")
			var b strings.Builder
			for {
				l, err := rd.ReadString('\n')
				if err != nil {
					return
				}
				if l == ".\r\n" {
					break
				}
				b.WriteString(l)
			}
			s.mu.Lock()
			s.data = b.String()
			s.mu.Unlock()
			if s.opts.rejectData {
				write("554 rejected\r\n")
				continue
			}
			write("250 queued\r\n")
		case up == "QUIT":
			write("221 bye\r\n")
			return
		default:
			write("502 unknown\r\n")
		}
	}
}

func selfSignedTLS(t *testing.T) (*tls.Config, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "127.0.0.1"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}, pool
}

func okMsg() mail.Message {
	return mail.Message{To: []string{"Rcpt Name <to@x.com>"}, CC: []string{"cc@x.com"}, Subject: "s", Text: "hello"}
}

// Regression: SMTP Send ignored ctx and had no I/O timeout, hanging forever on a silent server.
func TestSMTPHonoursContextAndTimeout(t *testing.T) {
	silent := startSMTP(t, smtpOpts{noGreeting: true})
	m := mail.NewSMTPMailer(mail.SMTPConfig{Host: "127.0.0.1", Port: silent.port, DefaultFrom: "a@b.c"})
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := m.Send(ctx, okMsg())
	if err == nil || !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 2*time.Second {
		t.Fatalf("expected prompt deadline error, got %v after %v", err, time.Since(start))
	}

	// Config Timeout bounds the conversation even with a background ctx.
	m.Cfg.Timeout = 150 * time.Millisecond
	start = time.Now()
	if err := m.Send(context.Background(), okMsg()); err == nil || time.Since(start) > 2*time.Second {
		t.Fatalf("expected Timeout to bound send, got %v after %v", err, time.Since(start))
	}

	// Cancellation (no deadline) mid-conversation interrupts the blocked read.
	hang := startSMTP(t, smtpOpts{hangOnEHLO: true})
	m2 := mail.NewSMTPMailer(mail.SMTPConfig{Host: "127.0.0.1", Port: hang.port, DefaultFrom: "a@b.c"})
	cctx, ccancel := context.WithCancel(context.Background())
	time.AfterFunc(150*time.Millisecond, ccancel)
	start = time.Now()
	if err := m2.Send(cctx, okMsg()); !errors.Is(err, context.Canceled) || time.Since(start) > 2*time.Second {
		t.Fatalf("expected cancellation error, got %v after %v", err, time.Since(start))
	}

	// Dial failure.
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	m3 := mail.NewSMTPMailer(mail.SMTPConfig{Host: "127.0.0.1", Port: port, DefaultFrom: "a@b.c"})
	if err := m3.Send(nil, okMsg()); err == nil || !strings.Contains(err.Error(), "smtp dial") {
		t.Fatalf("expected dial error, got %v", err)
	}
}

func TestSMTPStartTLSRequireTLSAndImplicitTLS(t *testing.T) {
	srvTLS, pool := selfSignedTLS(t)
	clientTLS := &tls.Config{RootCAs: pool}

	// STARTTLS upgrade + AUTH + envelope addresses extracted from "Name <addr>".
	st := startSMTP(t, smtpOpts{startTLS: srvTLS, auth: true})
	m := mail.NewSMTPMailer(mail.SMTPConfig{Host: "127.0.0.1", Port: st.port, DefaultFrom: "App <app@x.com>",
		Username: "u", Password: "p", RequireTLS: true, TLSConfig: clientTLS})
	if err := m.Send(context.Background(), okMsg()); err != nil {
		t.Fatalf("STARTTLS send failed: %v", err)
	}
	st.mu.Lock()
	if !st.tlsSeen || !st.authed || st.mailFrom != "MAIL FROM:<app@x.com> BODY=8BITMIME" && st.mailFrom != "MAIL FROM:<app@x.com>" ||
		len(st.rcpts) != 2 || st.rcpts[0] != "RCPT TO:<to@x.com>" || !strings.Contains(st.data, "Subject: s") {
		t.Fatalf("unexpected STARTTLS session: tls=%v auth=%v from=%q rcpts=%q", st.tlsSeen, st.authed, st.mailFrom, st.rcpts)
	}
	st.mu.Unlock()

	// RequireTLS without STARTTLS support fails before sending credentials or mail.
	plain := startSMTP(t, smtpOpts{auth: true})
	req := mail.NewSMTPMailer(mail.SMTPConfig{Host: "127.0.0.1", Port: plain.port, DefaultFrom: "a@b.c", RequireTLS: true})
	if err := req.Send(context.Background(), okMsg()); !errors.Is(err, mail.ErrTLSRequired) {
		t.Fatalf("expected ErrTLSRequired, got %v", err)
	}
	plain.mu.Lock()
	if plain.authed || plain.mailFrom != "" {
		t.Fatal("no AUTH/MAIL may be sent when TLS is required but unavailable")
	}
	plain.mu.Unlock()

	// Bad certificate during STARTTLS fails.
	badCert := mail.NewSMTPMailer(mail.SMTPConfig{Host: "127.0.0.1", Port: st.port, DefaultFrom: "a@b.c"})
	if err := badCert.Send(context.Background(), okMsg()); err == nil {
		t.Fatal("expected certificate verification error")
	}

	// Implicit TLS (SMTPS) defaults to port 465.
	if p := mail.NewSMTPMailer(mail.SMTPConfig{ImplicitTLS: true}).Cfg.Port; p != 465 {
		t.Fatalf("expected default port 465, got %d", p)
	}
	it := startSMTP(t, smtpOpts{implicitTLS: srvTLS})
	im := mail.NewSMTPMailer(mail.SMTPConfig{Host: "127.0.0.1", Port: it.port, DefaultFrom: "a@b.c",
		ImplicitTLS: true, TLSConfig: &tls.Config{RootCAs: pool, ServerName: "127.0.0.1", MinVersion: tls.VersionTLS13}})
	if err := im.Send(context.Background(), okMsg()); err != nil {
		t.Fatalf("implicit TLS send failed: %v", err)
	}
	it.mu.Lock()
	if !it.tlsSeen || it.data == "" {
		t.Fatal("expected implicit TLS delivery")
	}
	it.mu.Unlock()
}

func TestSMTPProtocolErrors(t *testing.T) {
	ctx := context.Background()
	noAuth := startSMTP(t, smtpOpts{})
	m := mail.NewSMTPMailer(mail.SMTPConfig{Host: "127.0.0.1", Port: noAuth.port, DefaultFrom: "a@b.c", Username: "u"})
	if err := m.Send(ctx, okMsg()); err == nil || !strings.Contains(err.Error(), "does not support AUTH") {
		t.Fatalf("expected AUTH unsupported error, got %v", err)
	}
	rcpt := startSMTP(t, smtpOpts{rejectRcpt: true})
	m = mail.NewSMTPMailer(mail.SMTPConfig{Host: "127.0.0.1", Port: rcpt.port, DefaultFrom: "a@b.c"})
	if err := m.Send(ctx, okMsg()); err == nil || !strings.Contains(err.Error(), "550") {
		t.Fatalf("expected RCPT rejection, got %v", err)
	}
	badAuth := startSMTP(t, smtpOpts{auth: true, rejectAuth: true})
	m = mail.NewSMTPMailer(mail.SMTPConfig{Host: "127.0.0.1", Port: badAuth.port, DefaultFrom: "a@b.c", Username: "u"})
	if err := m.Send(ctx, okMsg()); err == nil || !strings.Contains(err.Error(), "535") {
		t.Fatalf("expected AUTH rejection, got %v", err)
	}
	dataCmd := startSMTP(t, smtpOpts{rejectDATA: true})
	m = mail.NewSMTPMailer(mail.SMTPConfig{Host: "127.0.0.1", Port: dataCmd.port, DefaultFrom: "a@b.c"})
	bare := okMsg()
	bare.To = []string{"postmaster"} // unparseable as RFC 5322 address: used verbatim in RCPT TO
	if err := m.Send(ctx, bare); err == nil || !strings.Contains(err.Error(), "451") {
		t.Fatalf("expected DATA command rejection, got %v", err)
	}
	dataCmd.mu.Lock()
	if len(dataCmd.rcpts) == 0 || dataCmd.rcpts[0] != "RCPT TO:<postmaster>" {
		t.Fatalf("unexpected bare recipient: %q", dataCmd.rcpts)
	}
	dataCmd.mu.Unlock()
	data := startSMTP(t, smtpOpts{rejectData: true})
	m = mail.NewSMTPMailer(mail.SMTPConfig{Host: "127.0.0.1", Port: data.port, DefaultFrom: "a@b.c"})
	if err := m.Send(ctx, okMsg()); err == nil || !strings.Contains(err.Error(), "554") {
		t.Fatalf("expected DATA rejection, got %v", err)
	}
}

// H-38: an address goes into MAIL FROM:<...> and RCPT TO:<...>, so one that holds ">" or a space could
// add its own SMTP parameters ("a@x.com> SIZE=1").
func TestH38AddressesCannotAddSMTPParameters(t *testing.T) {
	ctx := context.Background()
	for _, bad := range []string{
		"a@x.com> SIZE=1", "a@x.com SIZE=1", "<a@x.com> SIZE=1", "N <a@x.com> SIZE=1", "a@x.com>\tSIZE=1",
		`"a> SIZE=1 <b"@x.com`, `<"x@evil.example> NOTIFY=SUCCESS"@x.com>`, "a@[1.2.3.4> SIZE=1]", "a b@x.com", "not an address", " ",
	} {
		srv := startSMTP(t, smtpOpts{})
		for field, send := range map[string]func() error{
			"From": func() error {
				return mail.NewSMTPMailer(mail.SMTPConfig{Host: "127.0.0.1", Port: srv.port, DefaultFrom: bad}).Send(ctx, okMsg())
			},
			"To": func() error {
				msg := okMsg()
				msg.BCC = []string{bad}
				return mail.NewSMTPMailer(mail.SMTPConfig{Host: "127.0.0.1", Port: srv.port, DefaultFrom: "a@b.c"}).Send(ctx, msg)
			},
		} {
			if err := send(); !errors.Is(err, mail.ErrInvalidHeader) {
				srv.mu.Lock()
				t.Errorf("%s %q: %v; the server got %q %q", field, bad, err, srv.mailFrom, srv.rcpts)
				srv.mu.Unlock()
			}
		}
	}
	srv := startSMTP(t, smtpOpts{})
	m := mail.NewSMTPMailer(mail.SMTPConfig{Host: "127.0.0.1", Port: srv.port, DefaultFrom: `"Shop, Inc." <shop@x.com>`})
	good := mail.Message{To: []string{"me@x.com", "Me <me@x.com>", `"Last, First" <me@x.com>`, "Zoë <me@x.com>", "root@localhost", "me+tag@x.com", "o'neil@x.com", " me@x.com "}, Subject: "s", Text: "t"}
	if err := m.Send(ctx, good); err != nil {
		t.Fatal(err)
	}
	srv.mu.Lock()
	defer srv.mu.Unlock()
	for _, line := range append([]string{srv.mailFrom}, srv.rcpts...) {
		if addr := line[strings.Index(line, ":")+1:]; !strings.HasPrefix(addr, "<") || strings.Count(addr, ">") != 1 || strings.Contains(strings.TrimSuffix(addr, " BODY=8BITMIME"), " ") {
			t.Errorf("unexpected envelope line %q", line)
		}
	}
}
