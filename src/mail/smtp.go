package mail

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	stdmail "net/mail"
	"net/smtp"
	"time"
)

// DefaultSMTPTimeout bounds a whole SMTP delivery (dial, TLS, commands and DATA) when
// SMTPConfig.Timeout is zero. A sooner ctx deadline always wins.
const DefaultSMTPTimeout = 30 * time.Second

// ErrTLSRequired is returned when SMTPConfig.RequireTLS is set and the server does not offer STARTTLS.
var ErrTLSRequired = errors.New("mail: smtp server does not support STARTTLS and RequireTLS is set")

// SMTPConfig configures an SMTPMailer.
type SMTPConfig struct {
	Host        string
	Port        int // default 587 (465 with ImplicitTLS)
	Username    string
	Password    string
	DefaultFrom string

	// Timeout bounds the whole delivery (default DefaultSMTPTimeout); ctx cancellation also aborts it.
	Timeout time.Duration
	// RequireTLS fails the send instead of falling back to plaintext when STARTTLS is not offered.
	RequireTLS bool
	// ImplicitTLS speaks TLS from the first byte (SMTPS, usually port 465) instead of STARTTLS.
	ImplicitTLS bool
	// TLSConfig customises TLS (ServerName defaults to Host, MinVersion to TLS 1.2).
	TLSConfig *tls.Config
}

// SMTPMailer delivers mail over SMTP using the standard library (STARTTLS when offered).
type SMTPMailer struct {
	Cfg SMTPConfig
}

// NewSMTPMailer creates an SMTPMailer (Port defaults to 587, or 465 when ImplicitTLS is set).
func NewSMTPMailer(cfg SMTPConfig) *SMTPMailer {
	if cfg.Port == 0 {
		cfg.Port = 587
		if cfg.ImplicitTLS {
			cfg.Port = 465
		}
	}
	return &SMTPMailer{Cfg: cfg}
}

// Send validates and delivers msg. The conversation honours ctx (cancellation and deadline) and is
// always bounded by SMTPConfig.Timeout.
func (s *SMTPMailer) Send(ctx context.Context, msg Message) (err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	from := msg.From
	if from == "" {
		from = s.Cfg.DefaultFrom
	}
	if from == "" {
		return fmt.Errorf("mail: missing From address")
	}
	recipients := append(append([]string(nil), msg.To...), msg.CC...)
	recipients = append(recipients, msg.BCC...)
	if len(recipients) == 0 {
		return fmt.Errorf("mail: missing recipients")
	}
	if err := ValidateMessage(from, msg); err != nil {
		return err
	}
	raw, headers := buildMIME(from, msg)
	defer func() {
		kept := msg
		kept.From = from
		keep(ctx, kept, "smtp", "sent", headers, err)
	}()

	timeout := s.Cfg.Timeout
	if timeout <= 0 {
		timeout = DefaultSMTPTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	conn, err := s.dial(ctx)
	if err != nil {
		return fmt.Errorf("mail: smtp dial: %w", err)
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	_ = conn.SetDeadline(deadline)
	// Cancellation (not only the deadline) interrupts any blocked read/write.
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Unix(1, 0)) })
	defer stop()

	if err := s.deliver(conn, envelopeAddr(from), recipients, raw); err != nil {
		cerr := ctx.Err()
		if cerr == nil && !time.Now().Before(deadline) {
			cerr = context.DeadlineExceeded // conn deadline fired a hair before ctx's timer
		}
		if cerr != nil {
			return fmt.Errorf("mail: smtp: %w: %v", cerr, err)
		}
		return err
	}
	recordSent(msg)
	return nil
}

func (s *SMTPMailer) addr() string {
	return net.JoinHostPort(s.Cfg.Host, fmt.Sprint(s.Cfg.Port))
}

func (s *SMTPMailer) tlsConfig() *tls.Config {
	cfg := &tls.Config{}
	if s.Cfg.TLSConfig != nil {
		cfg = s.Cfg.TLSConfig.Clone()
	}
	if cfg.ServerName == "" {
		cfg.ServerName = s.Cfg.Host
	}
	if cfg.MinVersion == 0 {
		cfg.MinVersion = tls.VersionTLS12
	}
	return cfg
}

func (s *SMTPMailer) dial(ctx context.Context) (net.Conn, error) {
	if s.Cfg.ImplicitTLS {
		d := &tls.Dialer{Config: s.tlsConfig()}
		return d.DialContext(ctx, "tcp", s.addr())
	}
	var d net.Dialer
	return d.DialContext(ctx, "tcp", s.addr())
}

func (s *SMTPMailer) deliver(conn net.Conn, from string, recipients []string, raw []byte) error {
	c, err := smtp.NewClient(conn, s.Cfg.Host)
	if err != nil {
		return err
	}
	defer c.Close()
	if !s.Cfg.ImplicitTLS {
		if ok, _ := c.Extension("STARTTLS"); ok {
			if err := c.StartTLS(s.tlsConfig()); err != nil {
				return err
			}
		} else if s.Cfg.RequireTLS {
			return ErrTLSRequired
		}
	}
	if s.Cfg.Username != "" {
		if ok, _ := c.Extension("AUTH"); !ok {
			return errors.New("mail: smtp server does not support AUTH")
		}
		if err := c.Auth(smtp.PlainAuth("", s.Cfg.Username, s.Cfg.Password, s.Cfg.Host)); err != nil {
			return err
		}
	}
	if err := c.Mail(from); err != nil {
		return err
	}
	for _, r := range recipients {
		if err := c.Rcpt(envelopeAddr(r)); err != nil {
			return err
		}
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err = w.Write(raw); err == nil {
		err = w.Close()
	}
	if err != nil {
		return err
	}
	_ = c.Quit() // the message was accepted; a failed QUIT does not undo delivery
	return nil
}

// envelopeAddr extracts the bare address for MAIL FROM / RCPT TO from "Name <addr>" forms.
func envelopeAddr(s string) string {
	if a, err := stdmail.ParseAddress(s); err == nil {
		return a.Address
	}
	return s
}
