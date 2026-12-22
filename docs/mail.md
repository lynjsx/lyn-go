# `src/mail`: sending email

```go
import "github.com/lynjsx/lyn-go/src/mail"
```

`src/mail` builds an email in Go and hands it to a delivery service. The HTML body can be a normal
`.lyng` component, so emails use the same JSX and escaping as your pages. It sends through an **SMTP**
server (the standard protocol mail servers use to pass mail along) or through the HTTP APIs of
**Resend**, **Postmark** and **Mailgun**, and it can send in the background through
[`src/queue`](queue.md).

Use it for messages to one person: welcome emails, password resets, receipts, alerts. To notify a user
on several channels at once (email plus in-app), use [`src/notify`](notify.md), which calls `src/mail`
for you. Large marketing campaigns are better left to a dedicated newsletter service, which handles
bounces, complaints and unsubscribes.

**Contents:** [Words you'll meet](#words-youll-meet) · [Quick start](#quick-start) ·
[Use cases](#use-cases) · [Common mistakes](#common-mistakes) · [FAQ](#faq) · [Reference](#reference)

## Words you'll meet

| Word | Plain meaning |
|---|---|
| **Mailer (driver)** | The part that delivers the message: SMTP, an HTTP API, or a development stand-in. You pick one with `mail.Use(...)`. |
| **SMTP** | The protocol for handing mail to a mail server. You need a host, a port (587 or 465) and usually a username and password. |
| **TLS / STARTTLS** | Encryption for the connection. STARTTLS upgrades a plain connection on port 587; "implicit TLS" encrypts from the first byte on port 465. |
| **MIME** | The format of an email: headers (`From`, `To`, `Subject`) plus one or more parts (plain text, HTML, attachments). Lyn writes it for you. |
| **Plain-text part** | A text-only version of the email for apps that don't show HTML. Spam filters like it, so always set one. |
| **Header injection** | An attack where a line break in, say, the subject adds hidden headers such as `Bcc: everyone@...`. `src/mail` rejects line breaks in headers. |
| **[Queue](glossary.md#queue-job) / [worker](glossary.md#worker)** | A to-do list of jobs and the background loop that runs them. `.Queue(ctx)` puts an email on the list instead of sending it now. |
| **[Fake](glossary.md#fake)** | An in-memory mailer for tests. It records messages and sends nothing. |

## Quick start

A welcome email whose HTML body is a `.lyng` component, sent through SMTP in production and printed
to the terminal during development, with a test. The module name is `app`; use yours in the imports.

**File: `ui/emails/Welcome.lyng`**

```go
package emails

import "github.com/lynjsx/lyn-go/lyn"

// Welcome is the HTML body of the welcome email. It is a normal component:
// values in {braces} are HTML-escaped, so a name like "<b>" shows as text.
// Email apps ignore <style> blocks and CSS files, so use inline styles.
func Welcome(name string, appURL string) lyn.Node {
	return (
		<div style="font-family:Arial,sans-serif;font-size:16px;color:#1f2937;max-width:560px;">
			<h1 style="font-size:22px;">Welcome, {name}!</h1>
			<p>Thanks for signing up. Your account is ready.</p>
			<p>
				<a href={appURL + "/dashboard"} style="background:#2563eb;color:#ffffff;padding:10px 16px;border-radius:6px;text-decoration:none;">Open your dashboard</a>
			</p>
			<p style="color:#6b7280;font-size:13px;">You get this email because you created an account.</p>
		</div>
	)
}
```

**File: `mailers/welcome.go`**

```go
// Package mailers builds and sends the app's emails.
package mailers

import (
	"context"

	"github.com/lynjsx/lyn-go/src/config"
	"github.com/lynjsx/lyn-go/src/mail"

	"app/ui/emails"
)

// SendWelcome emails a new user.
func SendWelcome(ctx context.Context, to, name string) error {
	// Build links from your configured address, never from the request's Host
	// header: an attacker can change that header and point links to their site.
	appURL := config.Env("APP_URL", "http://127.0.0.1:3000")

	return mail.New().
		AddTo(to).
		SetSubject("Welcome to Acme").
		// The plain-text part is for email apps that don't show HTML, and it
		// helps keep the message out of spam folders.
		SetText("Welcome, " + name + "! Your account is ready: " + appURL + "/dashboard").
		SetNode(emails.Welcome(name, appURL)).
		Send(ctx)
}
```

**File: `main.go`**

```go
package main

import (
	"time"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/config"
	"github.com/lynjsx/lyn-go/src/dev"
	"github.com/lynjsx/lyn-go/src/mail"
)

func main() {
	_ = config.LoadEnv(".env")

	if host := config.Env("SMTP_HOST"); host != "" {
		// Production: deliver through your SMTP server.
		mail.Use(mail.NewSMTPMailer(mail.SMTPConfig{
			Host:        host,
			Port:        config.EnvInt("SMTP_PORT", 587),
			Username:    config.Env("SMTP_USERNAME"),
			Password:    config.Env("SMTP_PASSWORD"), // from .env, never in code
			DefaultFrom: config.Env("MAIL_FROM", "Acme <no-reply@acme.test>"),
			RequireTLS:  true, // never send the password or the mail unencrypted
			Timeout:     15 * time.Second,
		}))
	} else {
		// Development: print "To" and "Subject" to the terminal and show the
		// mail in Lyn Studio. Nothing leaves your computer.
		mail.Use(mail.NewLogMailer())
	}

	app := lyn.FromConfig("lyn.json")
	if app.Hot {
		dev.NewStudio(".", app)
	}
	app.MustRun()
}
```

**File: `.env`** (production values; keep this file out of git)

```bash
SMTP_HOST=smtp.your-provider.example
SMTP_PORT=587
SMTP_USERNAME=your-smtp-username
SMTP_PASSWORD=your-smtp-password
MAIL_FROM="Acme <no-reply@acme.test>"
APP_URL=https://acme.test
```

**File: `mailers/welcome_test.go`**

```go
package mailers

import (
	"context"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/src/mail"
)

func TestSendWelcome(t *testing.T) {
	// Fake swaps in an in-memory mailer, so the test sends nothing for real.
	fake := mail.Fake()

	if err := SendWelcome(context.Background(), "ada@example.com", "Ada"); err != nil {
		t.Fatal(err)
	}

	sent := fake.Sent()
	if len(sent) != 1 {
		t.Fatalf("want 1 email, got %d", len(sent))
	}
	msg := sent[0]
	if msg.To[0] != "ada@example.com" || msg.Subject != "Welcome to Acme" {
		t.Fatalf("unexpected email: %+v", msg)
	}
	if !strings.Contains(msg.HTML, "Welcome, Ada!") || !strings.Contains(msg.HTML, "/dashboard") {
		t.Fatalf("HTML body is missing the greeting or the link:\n%s", msg.HTML)
	}
}
```

Call `mailers.SendWelcome(ctx, u.Email, u.Name)` from your sign-up function (see
[auth.md](auth.md#quick-start)). Run the test with `lyn test ./...`.

> Until you call `mail.Use(...)`, the default mailer is an in-memory `MemoryMailer`: `Send` returns
> `nil` and nothing is delivered. Always choose a mailer in `main.go`.

## Use cases

### Send a welcome email in the background

Use `.Queue` when the user shouldn't wait for the mail server, and so a short mail-server outage is
retried instead of lost.

**File: `mailers/queue_welcome.go`**

```go
package mailers

import (
	"context"

	"github.com/lynjsx/lyn-go/src/config"
	"github.com/lynjsx/lyn-go/src/mail"
	"github.com/lynjsx/lyn-go/src/queue"

	"app/ui/emails"
)

// QueueWelcome puts the welcome email on the "emails" queue and returns at once.
// A background worker sends it, and retries up to 5 times if the mail server fails.
func QueueWelcome(ctx context.Context, to, name string) error {
	appURL := config.Env("APP_URL", "http://127.0.0.1:3000")
	_, err := mail.New().
		AddTo(to).
		SetSubject("Welcome to Acme").
		SetText("Welcome, "+name+"! Your account is ready: "+appURL+"/dashboard").
		SetNode(emails.Welcome(name, appURL)). // rendered now, sent later
		Queue(ctx, queue.OnQueue("emails"), queue.WithMaxTries(5))
	return err
}
```

**In `main.go`, before `app.MustRun()`** (import `"context"` and `src/queue`):

```go
// Run queued jobs, including emails sent with .Queue, in this process.
worker := &queue.Worker{
	Queues:      []string{"emails", "default"}, // every queue you dispatch to
	Concurrency: 2,                             // jobs running at the same time
}
go worker.Start(context.Background())
```

The default queue driver keeps jobs in memory, so jobs still waiting are lost when the process stops.
For emails that must not be lost, use the database queue driver and run `lyn queue:work` (see
[queue.md](queue.md)).

### Send a password-reset email

Use this for "Forgot your password?". It builds on the `users` store from the
[auth Quick start](auth.md#quick-start) (including `SetPassword` from
[this auth use case](auth.md#change-a-password-and-sign-out-every-other-device)) and the worker above.

**File: `passwordreset/reset.go`** creates one-time tokens.

```go
// Package passwordreset creates and checks one-time password-reset tokens.
package passwordreset

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"sync"
	"time"
)

type entry struct {
	userID  string
	expires time.Time
}

var (
	mu sync.Mutex
	// Only a SHA-256 hash of each token is kept. If this table leaks (in a real
	// app it is a database table), nobody can rebuild the links from it.
	tokens = map[string]entry{}
)

func hash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// New returns a random token for userID that works once, for 30 minutes.
func New(userID string) string {
	token := rand.Text() // 26 random characters from crypto/rand: impossible to guess
	mu.Lock()
	defer mu.Unlock()
	tokens[hash(token)] = entry{userID: userID, expires: time.Now().Add(30 * time.Minute)}
	return token
}

// Use checks a token and deletes it, so the same link can't be used twice.
func Use(token string) (userID string, ok bool) {
	mu.Lock()
	defer mu.Unlock()
	key := hash(token)
	e, found := tokens[key]
	delete(tokens, key)
	if !found || time.Now().After(e.expires) {
		return "", false
	}
	return e.userID, true
}
```

**File: `ui/emails/ResetPassword.lyng`**

```go
package emails

import "github.com/lynjsx/lyn-go/lyn"

func ResetPassword(name string, link string) lyn.Node {
	return (
		<div style="font-family:Arial,sans-serif;font-size:16px;color:#1f2937;max-width:560px;">
			<p>Hi {name},</p>
			<p>Someone asked to reset the password of your account. If it was you, use this link within 30 minutes:</p>
			<p><a href={link} style="color:#2563eb;">Choose a new password</a></p>
			<p style="color:#6b7280;font-size:13px;">If you didn't ask for this, ignore this email. Your password stays the same.</p>
		</div>
	)
}
```

**File: `ui/lib/reset.lyng`**

```go
package lib

import (
	"context"
	"log"
	"net/http"
	"net/url"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
	"github.com/lynjsx/lyn-go/src/config"
	"github.com/lynjsx/lyn-go/src/mail"
	"github.com/lynjsx/lyn-go/src/queue"

	"app/passwordreset"
	"app/ui/emails"
	"app/users"
)

// RequestPasswordReset emails a reset link if an account has this email.
// At most 5 requests per 10 minutes per IP, so nobody can flood an inbox.
//
//lyn:ratelimit 5 10m
func RequestPasswordReset(ctx context.Context, email string) (bool, error) {
	u, err := users.Default.FindByEmail(email)
	if err != nil {
		return false, err
	}
	if u == nil {
		// Answer exactly as for a real account, so this form can't be used
		// to find out who has an account.
		return true, nil
	}

	token := passwordreset.New(u.ID)
	// Use the configured address, never the request's Host header: an attacker
	// could change it and receive the token on their own site.
	link := config.Env("APP_URL", "http://127.0.0.1:3000") + "/reset-password?token=" + url.QueryEscape(token)

	// Queue the email so the answer comes back as fast for real accounts as for
	// unknown ones, and a slow mail server doesn't block the page.
	_, err = mail.New().
		AddTo(u.Email).
		SetSubject("Reset your password").
		SetText("Hi " + u.Name + ", open this link within 30 minutes to choose a new password: " + link +
			"\n\nIf you didn't ask for this, ignore this email.").
		SetNode(emails.ResetPassword(u.Name, link)).
		Queue(ctx, queue.OnQueue("emails"))
	if err != nil {
		log.Printf("password reset email for user %s: %v", u.ID, err) // never log the token
	}
	return true, nil
}

// ResetPassword sets a new password with a token from the email.
//
//lyn:ratelimit 10 60
func ResetPassword(ctx context.Context, token string, password string) (bool, error) {
	// Check the password first, so a too-short password doesn't use up the token.
	if len(password) < 8 {
		return false, lyn.NewRpcError("The password must have at least 8 characters", http.StatusUnprocessableEntity)
	}
	userID, ok := passwordreset.Use(token)
	if !ok {
		return false, lyn.NewRpcError("This link is invalid or has expired. Ask for a new one.", http.StatusBadRequest)
	}
	if err := users.Default.SetPassword(userID, password); err != nil {
		return false, err
	}
	// Sign out every browser and API token that used the old password.
	if err := auth.Default.RevokeUserTokens(userID); err != nil {
		return false, err
	}
	return true, nil
}
```

**File: `ui/pages/ForgotPassword.lyng`** (URL `/forgot-password`)

```go
package pages

import (
	"github.com/lynjsx/lyn-go/lyn"

	"app/ui/lib"
)

func ForgotPassword() lyn.Node {
	email := lyn.State("")
	msg := lyn.State("")

	return (
		<form onSubmit={(e) => {
			e.preventDefault()
			_, err := lib.RequestPasswordReset(email)
			if err != nil {
				msg = err.Error()
				return
			}
			msg = "If an account uses this email, we sent a link to it."
		}}>
			<h1>Forgot your password?</h1>
			<input type="email" autocomplete="email" value={email} onInput={(e) => email = e.target.value} placeholder="Email" />
			<button type="submit">Send me a link</button>
			{msg != "" ? <p role="status">{msg}</p> : nil}
		</form>
	)
}
```

**File: `ui/pages/ResetPassword.lyng`** (URL `/reset-password`)

```go
package pages

import (
	"github.com/lynjsx/lyn-go/lyn"

	"app/ui/lib"
)

// Opened from the email: /reset-password?token=...
func ResetPassword() lyn.Node {
	token := lyn.Query("token", "")
	password := lyn.State("")
	msg := lyn.State("")
	done := lyn.State(false)

	return (
		<main>
			<h1>Choose a new password</h1>
			{done ? (
				<p>Your password was changed. <a href="/login">Sign in</a></p>
			) : (
				<form onSubmit={(e) => {
					e.preventDefault()
					_, err := lib.ResetPassword(token, password)
					if err != nil {
						msg = err.Error()
						return
					}
					done = true
				}}>
					<input type="password" autocomplete="new-password" value={password} onInput={(e) => password = e.target.value} placeholder="New password (8+ characters)" />
					<button type="submit">Save</button>
					{msg != "" ? <p role="alert">{msg}</p> : nil}
				</form>
			)}
		</main>
	)
}
```

The token is in the URL, so keep `auth.SecurityHeaders()` on: its `Referrer-Policy` stops the full
URL from leaking to other sites through links on that page.

### Attach a file

Use `AttachData` for receipts, invoices and small exports.

**File: `mailers/invoice.go`**

```go
package mailers

import (
	"context"

	"github.com/lynjsx/lyn-go/src/mail"
)

// SendInvoice emails an invoice with the file attached.
func SendInvoice(ctx context.Context, to, invoiceNo string, pdf []byte) error {
	return mail.New().
		AddTo(to).
		SetSubject("Your invoice "+invoiceNo).
		SetText("Hello! Your invoice "+invoiceNo+" is attached as a PDF.").
		// File name, MIME type, then the bytes. AttachData copies the bytes,
		// so you can reuse your buffer afterwards.
		AttachData("invoice-"+invoiceNo+".pdf", "application/pdf", pdf).
		Send(ctx)
}
```

Most providers reject messages above 10–25 MB, and attachments grow by about a third when encoded.
For big files, store them with [`src/storage`](storage.md) and email a signed, expiring link instead.

### Let visitors contact your support team

Use this for a contact form. The visitor's address goes in `Reply-To`, not `From`.

**File: `ui/lib/contact.lyng`**

```go
package lib

import (
	"context"
	"errors"
	"net/http"
	stdmail "net/mail"
	"strings"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/mail"
)

// ContactSupport emails a visitor's message to the support team.
// At most 3 messages per 10 minutes per IP, so the form can't be used for spam.
//
//lyn:ratelimit 3 10m
func ContactSupport(ctx context.Context, name string, email string, message string) (bool, error) {
	addr, err := stdmail.ParseAddress(email)
	if err != nil {
		return false, lyn.NewRpcError("Enter a valid email address", http.StatusUnprocessableEntity)
	}
	if strings.TrimSpace(message) == "" || len(message) > 5000 {
		return false, lyn.NewRpcError("Write a message of up to 5000 characters", http.StatusUnprocessableEntity)
	}
	// strings.Fields drops newlines: a name can't add extra lines to the subject.
	name = strings.Join(strings.Fields(name), " ")

	msg := mail.New().
		// Send FROM your own address. Mail "from" the visitor's address would
		// fail the receiving server's anti-forgery checks (SPF/DKIM) and land in spam.
		SetFrom("Acme website <no-reply@acme.test>").
		AddTo("support@acme.test").
		SetSubject("Contact form: " + name).
		SetText("From: " + name + " <" + addr.Address + ">\n\n" + message)
	// Pressing "Reply" in the support inbox answers the visitor.
	msg.ReplyTo = addr.Address

	if err := msg.Send(ctx); err != nil {
		if errors.Is(err, mail.ErrInvalidHeader) {
			// A line break or similar in a header: someone tried header injection.
			return false, lyn.NewRpcError("Your message could not be sent", http.StatusUnprocessableEntity)
		}
		return false, err
	}
	return true, nil
}
```

**File: `ui/pages/Contact.lyng`** (URL `/contact`)

```go
package pages

import (
	"github.com/lynjsx/lyn-go/lyn"

	"app/ui/lib"
)

func Contact() lyn.Node {
	name := lyn.State("")
	email := lyn.State("")
	message := lyn.State("")
	status := lyn.State("")

	return (
		<form onSubmit={(e) => {
			e.preventDefault()
			_, err := lib.ContactSupport(name, email, message)
			if err != nil {
				status = err.Error()
				return
			}
			message = ""
			status = "Thanks! We'll answer by email."
		}}>
			<input value={name} onInput={(e) => name = e.target.value} placeholder="Your name" />
			<input type="email" value={email} onInput={(e) => email = e.target.value} placeholder="Your email" />
			<textarea value={message} onInput={(e) => message = e.target.value} placeholder="How can we help?"></textarea>
			<button type="submit">Send</button>
			{status != "" ? <p role="status">{status}</p> : nil}
		</form>
	)
}
```

There is no `SetReplyTo` builder method; set the `ReplyTo` field as shown. The same goes for `Headers`.

### Send a newsletter to many people

Use one message per recipient. A list in `To` or `CC` shows every address to everyone, and a big `BCC`
list is often treated as spam.

**File: `mailers/newsletter.go`**

```go
package mailers

import (
	"context"
	"net/url"

	"github.com/lynjsx/lyn-go/src/config"
	"github.com/lynjsx/lyn-go/src/mail"
	"github.com/lynjsx/lyn-go/src/queue"
)

// Subscriber is one person on the mailing list.
type Subscriber struct {
	Email            string
	UnsubscribeToken string
}

// QueueNewsletter queues one email per subscriber.
func QueueNewsletter(ctx context.Context, subject, text string, subs []Subscriber) error {
	appURL := config.Env("APP_URL", "http://127.0.0.1:3000")
	for _, s := range subs {
		unsubscribe := appURL + "/unsubscribe?token=" + url.QueryEscape(s.UnsubscribeToken)

		msg := mail.New().
			AddTo(s.Email). // one person per message: never put a list in To or CC
			SetSubject(subject).
			SetText(text + "\n\nUnsubscribe: " + unsubscribe)
		// Mail apps show an "Unsubscribe" button for this header.
		msg.Headers = map[string]string{"List-Unsubscribe": "<" + unsubscribe + ">"}

		// WithUniqueKey skips a copy while the same email still waits in the
		// queue, for example after a double click on "Send".
		if _, err := msg.Queue(ctx, queue.OnQueue("emails"), queue.WithUniqueKey(subject+":"+s.Email)); err != nil {
			return err
		}
	}
	return nil
}
```

Custom `Headers` are sent by the SMTP and Resend drivers. The Postmark and Mailgun drivers currently
don't pass them on.

### Switch between SMTP, Resend, Postmark and Mailgun with one setting

Use this so development, staging and production differ only in `.env`.

**File: `mailers/mailer.go`**

```go
package mailers

import (
	"log"

	"github.com/lynjsx/lyn-go/src/config"
	"github.com/lynjsx/lyn-go/src/mail"
)

// UseMailerFromEnv picks the mail driver from MAIL_DRIVER in .env.
func UseMailerFromEnv() {
	from := config.Env("MAIL_FROM", "Acme <no-reply@acme.test>")

	switch config.Env("MAIL_DRIVER", "log") {
	case "smtp":
		mail.Use(mail.NewSMTPMailer(mail.SMTPConfig{
			Host:        config.Env("SMTP_HOST"),
			Port:        config.EnvInt("SMTP_PORT", 587),
			Username:    config.Env("SMTP_USERNAME"),
			Password:    config.Env("SMTP_PASSWORD"),
			DefaultFrom: from,
			RequireTLS:  true,
		}))
	case "resend":
		mail.Use(mail.NewResendMailer(config.Env("RESEND_API_KEY"), from))
	case "postmark":
		mail.Use(mail.NewPostmarkMailer(config.Env("POSTMARK_SERVER_TOKEN"), from))
	case "mailgun":
		// Mailgun's EU region uses another address.
		mail.Use(mail.NewMailgunMailer(config.Env("MAILGUN_API_KEY"), config.Env("MAILGUN_DOMAIN"), from,
			mail.WithAPIEndpoint(config.Env("MAILGUN_ENDPOINT", "https://api.mailgun.net/v3"))))
	case "log":
		mail.Use(mail.NewLogMailer()) // development: nothing is sent
	default:
		log.Fatalf("unknown MAIL_DRIVER %q", config.Env("MAIL_DRIVER"))
	}
}
```

Call `mailers.UseMailerFromEnv()` at the start of `main()`, after `config.LoadEnv(".env")`. With the
HTTP APIs, the sender domain must be verified in the provider's dashboard, or they reject the message.

### Test the password-reset flow end to end

Use this to prove the whole flow works: request, email, link, new password.

**File: `reset_test.go`** (package `main`)

```go
package main

import (
	"net/url"
	"regexp"
	"testing"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
	"github.com/lynjsx/lyn-go/src/lyntest"
	"github.com/lynjsx/lyn-go/src/queue"

	"app/users"
)

var tokenInLink = regexp.MustCompile(`token=([^\s"&]+)`)

func TestPasswordResetFlow(t *testing.T) {
	fakes := lyntest.FakeAll(t) // in-memory mail, queue, cache, storage...
	// Run queued jobs at once, so the queued email reaches fakes.Mail.
	queue.UseDriver(queue.NewSyncDriver())

	auth.Default.Provider = users.Default
	app := lyn.FromConfig("lyn.json")
	app.Enforcer = auth.Default
	c := lyntest.New(t, app)

	u, err := users.Default.Create("reset.me@example.com", "Rita", "old-password")
	if err != nil {
		t.Fatal(err)
	}

	// Unknown email: same answer, but no email.
	c.RPC("app/ui/lib.RequestPasswordReset", []any{"nobody@example.com"}).AssertRPCOk()
	if fakes.Mail.AssertSent(nil) {
		t.Fatal("sent an email for an unknown address")
	}

	// Known email: one email with a link.
	c.RPC("app/ui/lib.RequestPasswordReset", []any{"reset.me@example.com"}).AssertRPCOk()
	sent := fakes.Mail.Sent()
	if len(sent) != 1 || sent[0].To[0] != "reset.me@example.com" {
		t.Fatalf("want one email to Rita, got %+v", sent)
	}
	m := tokenInLink.FindStringSubmatch(sent[0].Text)
	if m == nil {
		t.Fatalf("no link in:\n%s", sent[0].Text)
	}
	token, _ := url.QueryUnescape(m[1])

	// The link works once.
	c.RPC("app/ui/lib.ResetPassword", []any{token, "new-password"}).AssertRPCOk()
	c.RPC("app/ui/lib.ResetPassword", []any{token, "another-password"}).AssertStatus(400)

	if !auth.VerifyPassword("new-password", u.PasswordHash) {
		t.Fatal("password was not changed")
	}
}
```

`lyntest.FakeAll` also fakes the queue, which records jobs without running them. That's why the test
switches to `queue.NewSyncDriver()`, which runs each job as soon as it is queued. To only check that an
email was queued, keep the fake and assert `queue.Default.PushedCount("lyn:mail:send")`.

## Common mistakes

| Symptom | Cause | Fix |
|---|---|---|
| `Send` returns `nil` but no email arrives | No `mail.Use(...)`: the default `MemoryMailer` keeps messages in memory | Choose a mailer in `main.go`. |
| Queued emails are never sent | No worker runs, or the worker doesn't list that queue name | Start a `queue.Worker` with every queue you use (`"emails"`, `"default"`), or run `lyn queue:work` with the database driver. |
| `mail: missing From address` | No `SetFrom` and no `DefaultFrom` on the mailer | Set `DefaultFrom` (SMTP) or the `defaultFrom` argument (HTTP APIs). |
| `mail: invalid header: Subject contains a line break` (`ErrInvalidHeader`) | User input with a newline went into a header | Clean it, e.g. `strings.Join(strings.Fields(s), " ")`, and validate email addresses with `net/mail.ParseAddress`. |
| Works in development, fails in production with `ErrInvalidHeader` | `LogMailer` and `MemoryMailer` don't validate; SMTP and the HTTP APIs do | Call `mail.ValidateMessage(from, *msg)` in tests, or test with real-looking input. |
| `mail: smtp server does not support STARTTLS and RequireTLS is set` (`ErrTLSRequired`) | Wrong port, or the server only speaks implicit TLS | Use port 587 with STARTTLS, or port 465 with `ImplicitTLS: true`. |
| `smtp: unencrypted connection` | `RequireTLS` is off, the server offered no TLS, and Go refuses to send the password in the clear | Fix the TLS setup as above. Don't turn encryption off. |
| `mail: smtp server does not support AUTH` | `Username` is set for a local test server (Mailpit, MailHog) that has no login | Leave `Username` empty for such servers. |
| `mail: smtp: context deadline exceeded` | Wrong host or port, or a firewall blocks outgoing SMTP (many cloud hosts block port 25) | Check the host and port; use 587 or 465, or an HTTP API driver. |
| `mail: resend API failed (HTTP 403)` (or 401/422) | Wrong API key, or the sender domain isn't verified | Check the key in `.env` and verify the domain with the provider. |
| Links in emails point to `localhost` or a strange site | The link was built from the request's `Host` header | Build links from a configured `APP_URL`. |
| The email looks unstyled in Gmail or Outlook | `<style>` blocks, CSS files and classes are stripped by many email apps | Use inline `style="..."` attributes, simple layouts and absolute image URLs. |
| Mail lands in spam | No plain-text part, or the `From` domain has no SPF/DKIM records | Always `SetText`; send from a domain you verified with your provider. |
| A test sends real email | The test uses the mailer from `main.go` | Call `mail.Fake()` (or `lyntest.FakeAll(t)`) at the start of the test. |

## FAQ

### SMTP or an HTTP API?

Both work. SMTP works with any provider, including your company's mail server. The HTTP APIs (Resend,
Postmark, Mailgun) are often faster to set up, work where outgoing SMTP ports are blocked, and give
better error messages. Switching is a one-line change (see the use case above).

### How do I see emails while developing?

Use `mail.NewLogMailer()`: it prints `To` and `Subject` to the terminal and sends nothing. While `lyn serve` runs,
**Activity → Sent Mail** in [Lyn Studio](dev.md#lyn-studio-endpoints-_lynstudio) shows each message with its HTML, text, headers and
attachments' names, whatever the driver, also when sending failed and when a queue worker sent it. Studio keeps the last 50 for
24 hours in `.lyn-cache/studio/`, on your computer only. They may hold sign-in links: **Clear Mail** deletes them.

### Can I use a `.lyng` component that has state or buttons?

Only the HTML is used. Email apps don't run JavaScript, so state and event handlers do nothing. Write
email components as plain markup with props.

### `SetText`, `SetHTML` or `SetNode`?

Set a plain-text part with `SetText`, plus an HTML part with `SetNode` (a component) or `SetHTML`
(a ready string). `SetNode` and `SetHTML` both fill `Message.HTML`, so the last call wins. With both
parts, Lyn sends a `multipart/alternative` message and the email app picks the best one.

### Is a queued email sent with the data at queue time?

Yes. `.Queue` copies the whole message, with the HTML already rendered, into the job. Later changes to
your data don't change it.

## Reference

### Key types

```go
type Message struct {
    From        string            `json:"from"`
    To          []string          `json:"to"`
    CC          []string          `json:"cc,omitempty"`
    BCC         []string          `json:"bcc,omitempty"`     // sent, never written into the headers
    ReplyTo     string            `json:"replyTo,omitempty"`
    Subject     string            `json:"subject"`
    Text        string            `json:"text,omitempty"`
    HTML        string            `json:"html,omitempty"`
    Headers     map[string]string `json:"headers,omitempty"` // extra headers, e.g. List-Unsubscribe
    Attachments []Attachment      `json:"attachments,omitempty"`
    SentAt      time.Time         `json:"sentAt,omitempty"`
}

type Mailer interface {
    Send(ctx context.Context, msg Message) error
}

type Attachment struct {
    Filename    string `json:"filename"`
    ContentType string `json:"contentType"`
    Data        []byte `json:"data"`
}

type SMTPConfig struct {
    Host        string
    Port        int           // default 587 (465 with ImplicitTLS)
    Username    string        // empty = no AUTH
    Password    string
    DefaultFrom string
    Timeout     time.Duration // whole-delivery bound, default 30s (a sooner ctx deadline wins)
    RequireTLS  bool          // fail with ErrTLSRequired instead of sending in plaintext when STARTTLS is absent
    ImplicitTLS bool          // SMTPS: TLS from the first byte (port 465)
    TLSConfig   *tls.Config   // ServerName defaults to Host, MinVersion to TLS 1.2
}

type SMTPMailer struct{ Cfg SMTPConfig }

type HTTPAPIMailer struct {
    Provider    string // "resend", "postmark" or "mailgun"
    APIKey      string
    Domain      string // Mailgun only
    DefaultFrom string
    Endpoint    string
    Client      *http.Client
}

type HTTPMailerOption func(*HTTPAPIMailer)

type MemoryMailer struct{ Messages []Message }
type LogMailer struct{}

const DefaultSMTPTimeout = 30 * time.Second
```

### API

```go
func Use(m Mailer)
func Default() Mailer        // a MemoryMailer until Use is called
func SentHistory() []Message // last 50 sent messages, newest first, of this process (empty in production)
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
func (m *MemoryMailer) AssertSent(match func(Message) bool) bool // nil match = "anything was sent"

// Fluent Message builder
func New() *Message
func (m *Message) SetFrom(addr string) *Message
func (m *Message) AddTo(addrs ...string) *Message
func (m *Message) AddCC(addrs ...string) *Message
func (m *Message) AddBCC(addrs ...string) *Message
func (m *Message) SetSubject(s string) *Message
func (m *Message) SetText(s string) *Message
func (m *Message) SetHTML(s string) *Message
func (m *Message) SetNode(n lyn.Node) *Message // renders a .lyng component to HTML (lyn.Render)
func (m *Message) AttachData(filename, contentType string, data []byte) *Message // copies data; "" type = application/octet-stream
func (m *Message) Send(ctx context.Context) error
func (m *Message) Queue(ctx context.Context, opts ...queue.DispatchOption) (string, error) // job "lyn:mail:send"
```

### Drivers at a glance

| Driver | Validates headers | Sends `Headers` | Default endpoint / port | Default timeout |
|---|---|---|---|---|
| `NewSMTPMailer` | yes | yes | port 587 (465 with `ImplicitTLS`) | 30s (`Timeout`) |
| `NewResendMailer` | yes | yes | `https://api.resend.com/emails` | 10s |
| `NewPostmarkMailer` | yes | no | `https://api.postmarkapp.com/email` | 10s |
| `NewMailgunMailer` | yes | no | `https://api.mailgun.net/v3/<domain>/messages` | 10s |
| `NewLogMailer` | no | – | logs `To` and `Subject` | – |
| `NewMemoryMailer` / `Fake` | no | – | keeps messages in memory | – |

The HTTP API drivers fail with `mail: missing API key for <provider>` when the key is empty, and with
`mail: <provider> API failed (HTTP <status>): <body>` on a non-2xx answer. A driver built with
`Client: nil` uses a client with a 30s timeout. Every successful send is recorded in `SentHistory()` (not in production).

### Security & encoding

- **Header injection**: `ValidateMessage`/`EncodeMIME` (and therefore `SMTPMailer` and the HTTP API mailers) return
  `ErrInvalidHeader` when CR, LF or NUL appears in From/To/Cc/Bcc/Reply-To, Subject, a custom header name or value,
  or an attachment filename; when a custom header name is not a valid RFC 5322 field name; when `Headers` tries to set
  a header the builder owns (`From`, `To`, `Cc`, `Bcc`, `Reply-To`, `Subject`, `MIME-Version`, `Content-Type`,
  `Content-Transfer-Encoding`); or when an attachment content type does not parse. `MemoryMailer`/`LogMailer` do not
  validate. `BuildMIME` never fails: it strips line breaks and drops invalid/reserved custom headers.
- **One address per entry**: `"a@x.com, b@y.com"` in one To/Cc/Bcc/From/Reply-To value is `ErrInvalidHeader`, so a form field can't add
  recipients. Pass several recipients as separate arguments: `AddTo("a@x.com", "b@y.com")`. Spaces, control characters and angle
  brackets inside the address itself (`a@x.com> SIZE=1`) are `ErrInvalidHeader` too: SMTP would read them as parameters.
- Non-ASCII Subject, display names and custom header values are RFC 2047 encoded; attachment filenames use RFC 2231.
- Text and HTML parts are `quoted-printable` with CRLF line endings (no line exceeds 76 octets); multipart
  boundaries are random per message, so body content cannot forge MIME parts.
- **SMTP** honours `ctx` (deadline and cancellation) and is always bounded by `SMTPConfig.Timeout` (default 30s).
  STARTTLS is used whenever offered; set `RequireTLS` to refuse plaintext, or `ImplicitTLS` for port 465.
  `MAIL FROM`/`RCPT TO` use the bare address from `"Name <addr>"` forms.
- `BuildMIME` writes no `Date` or `Message-ID` header. Most submission servers add them; if yours
  doesn't, set them through `Headers`.
- The constructors give HTTP API mailers a client with a 10s timeout; with `Client` set to `nil` a 30s
  client is used.
- `SentHistory()` keeps the last 50 messages, bodies included, in memory. Lyn Studio's own list is in
  files (`.lyn-cache/studio/`, see [the FAQ](#how-do-i-see-emails-while-developing)). In production nothing is recorded in either, and `MemoryMailer` keeps only its last 50 messages.
