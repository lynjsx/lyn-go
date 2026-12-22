package mail

import (
	"context"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/queue"
)

// Attachment represents a file attachment on an outbound email Message.
type Attachment struct {
	Filename    string `json:"filename"`
	ContentType string `json:"contentType"`
	Data        []byte `json:"data"`
}

// Message represents an outbound email message (supporting HTML rendered directly from a lyn.Node!).
type Message struct {
	From        string            `json:"from"`
	To          []string          `json:"to"`
	CC          []string          `json:"cc,omitempty"`
	BCC         []string          `json:"bcc,omitempty"`
	ReplyTo     string            `json:"replyTo,omitempty"`
	Subject     string            `json:"subject"`
	Text        string            `json:"text,omitempty"`
	HTML        string            `json:"html,omitempty"`
	Headers     map[string]string `json:"headers,omitempty"`
	Attachments []Attachment      `json:"attachments,omitempty"`
	SentAt      time.Time         `json:"sentAt,omitempty"`
}

// New creates a new fluent Message builder.
func New() *Message { return &Message{} }

func (m *Message) SetFrom(addr string) *Message    { m.From = addr; return m }
func (m *Message) AddTo(addrs ...string) *Message  { m.To = append(m.To, addrs...); return m }
func (m *Message) AddCC(addrs ...string) *Message  { m.CC = append(m.CC, addrs...); return m }
func (m *Message) AddBCC(addrs ...string) *Message { m.BCC = append(m.BCC, addrs...); return m }
func (m *Message) SetSubject(s string) *Message    { m.Subject = s; return m }
func (m *Message) SetText(s string) *Message       { m.Text = s; return m }
func (m *Message) SetHTML(s string) *Message       { m.HTML = s; return m }

// SetNode renders a `.lyng` component lyn.Node directly as the email's HTML body!
func (m *Message) SetNode(n lyn.Node) *Message {
	m.HTML = lyn.Render(n)
	return m
}

// AttachData appends a raw byte attachment to the email message.
func (m *Message) AttachData(filename, contentType string, data []byte) *Message {
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	cp := make([]byte, len(data))
	copy(cp, data)
	m.Attachments = append(m.Attachments, Attachment{
		Filename:    filename,
		ContentType: contentType,
		Data:        cp,
	})
	return m
}

// Send delivers the message immediately through Default().
func (m *Message) Send(ctx context.Context) error {
	return send(ctx, Default(), *m)
}

// Queue dispatches the message asynchronously onto the background job queue (matching Laravel Go's `.Queue()`).
func (m *Message) Queue(ctx context.Context, opts ...queue.DispatchOption) (string, error) {
	return queue.Dispatch(ctx, queuedMailJob{Message: *m}, opts...)
}

type queuedMailJob struct {
	Message Message `json:"message"`
}

// Mailer is the pluggable mail transport interface (SMTP, Log, Memory/Fake).
type Mailer interface {
	Send(ctx context.Context, msg Message) error
}

var (
	mailMu        sync.RWMutex
	defaultMailer Mailer = NewMemoryMailer()
	sentHistory   []Message
	maxHistory    = 50
)

func init() {
	queue.Register("lyn:mail:send", func(ctx context.Context, j queuedMailJob) error {
		return send(ctx, Default(), j.Message)
	})
}

// Default returns the active Mailer.
func Default() Mailer {
	mailMu.RLock()
	defer mailMu.RUnlock()
	return defaultMailer
}

// Use switches the active Mailer.
func Use(m Mailer) {
	mailMu.Lock()
	defer mailMu.Unlock()
	defaultMailer = m
}

// Fake installs a fresh isolated MemoryMailer for tests and returns it.
func Fake() *MemoryMailer {
	mm := NewMemoryMailer()
	mm.fake = true
	Use(mm)
	return mm
}

// SentHistory returns recently sent messages (newest first, for Lyn Studio Mail Inspector).
func SentHistory() []Message {
	mailMu.RLock()
	defer mailMu.RUnlock()
	out := make([]Message, len(sentHistory))
	for i := range sentHistory {
		out[len(sentHistory)-1-i] = sentHistory[i]
	}
	return out
}

// recordSent keeps the message for Studio's mail inspector. Nothing is kept in production: messages
// carry sign-in and password-reset links.
func recordSent(msg Message) {
	if lyn.IsProduction() {
		return
	}
	if msg.SentAt.IsZero() {
		msg.SentAt = time.Now().UTC()
	}
	mailMu.Lock()
	sentHistory = append(sentHistory, msg)
	if len(sentHistory) > maxHistory {
		sentHistory = sentHistory[len(sentHistory)-maxHistory:]
	}
	mailMu.Unlock()
}

// -----------------------------------------------------------------------------
// MemoryMailer (also used by Fake() and dev Studio previews)

type MemoryMailer struct {
	mu       sync.RWMutex
	Messages []Message
	fake     bool // made by Fake: Studio keeps nothing of it
}

func NewMemoryMailer() *MemoryMailer { return &MemoryMailer{} }

func (m *MemoryMailer) Send(ctx context.Context, msg Message) error {
	msg.SentAt = time.Now().UTC()
	if m.fake {
		skipKept(ctx)
	} else {
		keep(ctx, msg, "memory", "logged", nil, nil)
	}
	m.mu.Lock()
	m.Messages = append(m.Messages, msg)
	// A production app that never configured a mailer must not collect mail until it runs out of memory.
	if len(m.Messages) > maxHistory && lyn.IsProduction() {
		m.Messages = append([]Message(nil), m.Messages[len(m.Messages)-maxHistory:]...)
	}
	m.mu.Unlock()
	recordSent(msg)
	return nil
}

func (m *MemoryMailer) Sent() []Message {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]Message, len(m.Messages))
	copy(out, m.Messages)
	return out
}

func (m *MemoryMailer) Clear() {
	m.mu.Lock()
	m.Messages = nil
	m.mu.Unlock()
}

// AssertSent reports whether any sent message matches the predicate (or any message was sent if match == nil).
func (m *MemoryMailer) AssertSent(match func(Message) bool) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if match == nil {
		return len(m.Messages) > 0
	}
	for _, msg := range m.Messages {
		if match(msg) {
			return true
		}
	}
	return false
}

// -----------------------------------------------------------------------------
// LogMailer (logs emails to stderr + records them for Studio)

type LogMailer struct{}

func NewLogMailer() *LogMailer { return &LogMailer{} }

func (l *LogMailer) Send(ctx context.Context, msg Message) error {
	msg.SentAt = time.Now().UTC()
	keep(ctx, msg, "log", "logged", nil, nil)
	log.Printf("[lyn mail] To=%q Subject=%q", strings.Join(msg.To, ","), msg.Subject)
	recordSent(msg)
	return nil
}
