# `src/mail`

```go
import "github.com/lyn-framework/lyn-go/src/mail"
```

Fluent email builder that renders `.lyng` `lyn.Node` components directly into HTML MIME messages with binary attachments (`AttachData`), supporting SMTP, zero-dependency HTTP API providers (**Resend**, **Postmark**, **Mailgun**), Log, and Memory/Fake drivers (`AssertSent`) plus async queue dispatch.

## Key Types

```go
type Attachment struct {
    Filename    string `json:"filename"`
    ContentType string `json:"contentType"`
    Data        []byte `json:"data"`
}

type SMTPConfig struct {
    Host        string
    Port        int           // default 587 (465 with ImplicitTLS)
    Username    string
    Password    string
    DefaultFrom string
    Timeout     time.Duration // whole-delivery bound, default 30s (a sooner ctx deadline wins)
    RequireTLS  bool          // fail with ErrTLSRequired instead of sending in plaintext when STARTTLS is absent
    ImplicitTLS bool          // SMTPS: TLS from the first byte (port 465)
    TLSConfig   *tls.Config   // ServerName defaults to Host, MinVersion to TLS 1.2
}

type HTTPMailerOption func(*HTTPAPIMailer)
```

## API

```go
func Use(m Mailer)
func Default() Mailer
func SentHistory() []Message // recent messages for Lyn Studio Mail Inspector
func BuildMIME(from string, msg Message) []byte              // best effort: strips line breaks, drops invalid headers
func EncodeMIME(from string, msg Message) ([]byte, error)   // validates first (used by SMTPMailer)
func ValidateMessage(from string, msg Message) error        // used by SMTPMailer and HTTPAPIMailer
var ErrInvalidHeader, ErrTLSRequired error

// Drivers
func NewSMTPMailer(cfg SMTPConfig) *SMTPMailer
func NewResendMailer(apiKey, defaultFrom string, opts ...HTTPMailerOption) *HTTPAPIMailer
func NewPostmarkMailer(serverToken, defaultFrom string, opts ...HTTPMailerOption) *HTTPAPIMailer
func NewMailgunMailer(apiKey, domain, defaultFrom string, opts ...HTTPMailerOption) *HTTPAPIMailer
func WithAPIEndpoint(endpoint string) HTTPMailerOption
func WithHTTPClient(c *http.Client) HTTPMailerOption

func NewLogMailer() *LogMailer
func NewMemoryMailer() *MemoryMailer
func Fake() *MemoryMailer // installs isolated MemoryMailer as Default

// MemoryMailer inspection & test assertions
func (m *MemoryMailer) Sent() []Message
func (m *MemoryMailer) Clear()
func (m *MemoryMailer) AssertSent(match func(Message) bool) bool

// Fluent Message builder
func New() *Message
func (m *Message) SetFrom(addr string) *Message
func (m *Message) AddTo(addrs ...string) *Message
func (m *Message) AddCC(addrs ...string) *Message
func (m *Message) AddBCC(addrs ...string) *Message
func (m *Message) SetSubject(s string) *Message
func (m *Message) SetText(s string) *Message
func (m *Message) SetHTML(s string) *Message
func (m *Message) SetNode(n lyn.Node) *Message // renders a .lyng component to HTML
func (m *Message) AttachData(filename, contentType string, data []byte) *Message
func (m *Message) Send(ctx context.Context) error
func (m *Message) Queue(ctx context.Context, opts ...queue.DispatchOption) (string, error)
```

## Example

```go
// Configure Resend, Postmark, or Mailgun (zero external dependencies)
mail.Use(mail.NewResendMailer(config.Env("RESEND_API_KEY"), "noreply@example.com"))
// mail.Use(mail.NewPostmarkMailer(config.Env("POSTMARK_TOKEN"), "noreply@example.com"))
// mail.Use(mail.NewMailgunMailer(config.Env("MAILGUN_KEY"), "mg.example.com", "noreply@example.com"))

// Send an email rendered from a .lyng component with a PDF attachment
err := mail.New().
    AddTo("alice@example.com").
    SetSubject("Your Invoice").
    SetNode(emails.InvoiceEmail(invoice)).
    AttachData("invoice.pdf", "application/pdf", pdfBytes).
    Send(ctx)

// In unit tests
fake := mail.Fake()
if !fake.AssertSent(func(m mail.Message) bool { return m.Subject == "Your Invoice" }) {
    t.Fatal("expected invoice email")
}
```

## Security & encoding

- **Header injection**: `ValidateMessage`/`EncodeMIME` (and therefore `SMTPMailer` and the HTTP API mailers) return
  `ErrInvalidHeader` when CR, LF or NUL appears in From/To/Cc/Bcc/Reply-To, Subject, a custom header name or value,
  or an attachment filename; when a custom header name is not a valid RFC 5322 field name; when `Headers` tries to set
  a header the builder owns (`From`, `To`, `Cc`, `Bcc`, `Reply-To`, `Subject`, `MIME-Version`, `Content-Type`,
  `Content-Transfer-Encoding`); or when an attachment content type does not parse. `MemoryMailer`/`LogMailer` do not
  validate. `BuildMIME` never fails: it strips line breaks and drops invalid/reserved custom headers.
- Non-ASCII Subject, display names and custom header values are RFC 2047 encoded; attachment filenames use RFC 2231.
- Text and HTML parts are `quoted-printable` with CRLF line endings (no line exceeds 76 octets); multipart
  boundaries are random per message, so body content cannot forge MIME parts.
- **SMTP** honours `ctx` (deadline and cancellation) and is always bounded by `SMTPConfig.Timeout` (default 30s).
  STARTTLS is used whenever offered; set `RequireTLS` to refuse plaintext, or `ImplicitTLS` for port 465.
  `MAIL FROM`/`RCPT TO` use the bare address from `"Name <addr>"` forms.
- HTTP API mailers with a nil `Client` use a client with a 30s timeout.
