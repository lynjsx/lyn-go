package mail

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"mime"
	"mime/quotedprintable"
	stdmail "net/mail"
	"sort"
	"strings"
	"unicode"

	"github.com/lynjsx/lyn-go/internal/activity"
)

// ErrInvalidHeader is returned (wrapped) by ValidateMessage, EncodeMIME and the SMTP/HTTP mailers
// when a header name or value could inject extra headers or MIME parts.
var ErrInvalidHeader = errors.New("mail: invalid header")

// reservedHeaders are produced by BuildMIME itself and cannot be overridden through Message.Headers.
var reservedHeaders = map[string]bool{
	"from": true, "to": true, "cc": true, "bcc": true, "reply-to": true, "subject": true,
	"mime-version": true, "content-type": true, "content-transfer-encoding": true,
}

func hasLineBreak(s string) bool { return strings.ContainsAny(s, "\r\n\x00") }

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

// validHeaderName reports whether name is an RFC 5322 field-name (printable ASCII except ':').
func validHeaderName(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		if c := name[i]; c < 33 || c > 126 || c == ':' {
			return false
		}
	}
	return true
}

// singleAddress rejects an entry that holds more than one address. The HTTP providers join To, Cc and
// Bcc into one comma-separated value, so "me@x, victim@y" from a form field would reach both. SMTP
// puts the address between < and >, so "a@x> SIZE=1" would add a parameter of its own.
func singleAddress(v string) error {
	if strings.ContainsFunc(envelopeAddr(v), func(r rune) bool {
		return r == '<' || r == '>' || unicode.IsSpace(r) || unicode.IsControl(r)
	}) {
		return errors.New("spaces, control characters and angle brackets are not allowed in the address")
	}
	if _, err := stdmail.ParseAddress(v); err == nil {
		return nil
	} else if !isASCII(v) || strings.ContainsAny(v, ",;") || strings.Count(v, "@") > 1 {
		return err
	}
	return nil
}

// ValidateMessage rejects header injection: CR, LF or NUL in any address, Subject or header value,
// entries that hold more than one address (pass each recipient as its own To/CC/BCC entry), invalid or
// reserved custom header names, unparsable non-ASCII addresses, and invalid attachment content types or
// filenames.
func ValidateMessage(from string, msg Message) error {
	check := func(field, v string) error {
		if hasLineBreak(v) {
			return fmt.Errorf("%w: %s contains a line break", ErrInvalidHeader, field)
		}
		return nil
	}
	checkAddr := func(field, v string) error {
		if err := check(field, v); err != nil {
			return err
		}
		if err := singleAddress(v); err != nil {
			return fmt.Errorf("%w: %s %q is not one address: %v", ErrInvalidHeader, field, v, err)
		}
		return nil
	}
	if err := checkAddr("From", from); err != nil {
		return err
	}
	for field, list := range map[string][]string{"To": msg.To, "Cc": msg.CC, "Bcc": msg.BCC} {
		for _, a := range list {
			if err := checkAddr(field, a); err != nil {
				return err
			}
		}
	}
	if msg.ReplyTo != "" {
		if err := checkAddr("Reply-To", msg.ReplyTo); err != nil {
			return err
		}
	}
	if err := check("Subject", msg.Subject); err != nil {
		return err
	}
	for k, v := range msg.Headers {
		if !validHeaderName(k) {
			return fmt.Errorf("%w: invalid header name %q", ErrInvalidHeader, k)
		}
		if reservedHeaders[strings.ToLower(k)] {
			return fmt.Errorf("%w: header %q must be set through Message fields", ErrInvalidHeader, k)
		}
		if err := check(k, v); err != nil {
			return err
		}
	}
	for _, att := range msg.Attachments {
		if err := check("attachment filename", att.Filename); err != nil {
			return err
		}
		if att.ContentType != "" {
			if _, _, err := mime.ParseMediaType(att.ContentType); err != nil {
				return fmt.Errorf("%w: attachment content type %q: %v", ErrInvalidHeader, att.ContentType, err)
			}
		}
	}
	return nil
}

// EncodeMIME validates msg (see ValidateMessage) and returns its RFC 5322 MIME payload.
func EncodeMIME(from string, msg Message) ([]byte, error) {
	if err := ValidateMessage(from, msg); err != nil {
		return nil, err
	}
	return BuildMIME(from, msg), nil
}

var stripBreaks = strings.NewReplacer("\r", "", "\n", "", "\x00", "")

// encodeText strips line breaks and RFC 2047-encodes non-ASCII header text.
func encodeText(v string) string {
	v = stripBreaks.Replace(v)
	if isASCII(v) {
		return v
	}
	return mime.QEncoding.Encode("utf-8", v)
}

// formatAddrs strips line breaks and RFC 2047-encodes non-ASCII display names.
func formatAddrs(v string) string {
	v = stripBreaks.Replace(v)
	if isASCII(v) {
		return v
	}
	list, err := stdmail.ParseAddressList(v)
	if err != nil {
		return v
	}
	out := make([]string, len(list))
	for i, a := range list {
		out[i] = a.String()
	}
	return strings.Join(out, ", ")
}

func joinAddrs(list []string) string {
	out := make([]string, len(list))
	for i, a := range list {
		out[i] = formatAddrs(a)
	}
	return strings.Join(out, ", ")
}

// newBoundary returns an unguessable multipart boundary so body content cannot forge parts.
func newBoundary() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return "lyn-" + hex.EncodeToString(b[:])
}

// BuildMIME formats a Message into an RFC 5322 MIME payload (multipart/mixed when attachments are present,
// multipart/alternative when both text & HTML are set). It never fails: line breaks in header values are
// stripped and invalid or reserved custom headers dropped. Use EncodeMIME to get an error instead.
// Non-ASCII subjects, display names and header values are RFC 2047 encoded; text parts are
// quoted-printable with CRLF line endings (lines ≤ 76 chars); boundaries are random.
func BuildMIME(from string, msg Message) []byte {
	raw, _ := buildMIME(from, msg)
	return raw
}

// buildMIME is BuildMIME, and the message's top headers besides the addresses and the subject, readable, in order.
func buildMIME(from string, msg Message) ([]byte, []activity.Header) {
	var b strings.Builder
	b.WriteString("From: " + formatAddrs(from) + "\r\n")
	b.WriteString("To: " + joinAddrs(msg.To) + "\r\n")
	if len(msg.CC) > 0 {
		b.WriteString("Cc: " + joinAddrs(msg.CC) + "\r\n")
	}
	if msg.ReplyTo != "" {
		b.WriteString("Reply-To: " + formatAddrs(msg.ReplyTo) + "\r\n")
	}
	b.WriteString("Subject: " + encodeText(msg.Subject) + "\r\n")
	b.WriteString("MIME-Version: 1.0\r\n")
	headers := []activity.Header{{Name: "MIME-Version", Value: "1.0"}}
	keys := make([]string, 0, len(msg.Headers))
	for k := range msg.Headers {
		if validHeaderName(k) && !reservedHeaders[strings.ToLower(k)] {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		b.WriteString(k + ": " + encodeText(msg.Headers[k]) + "\r\n")
		headers = append(headers, activity.Header{Name: k, Value: stripBreaks.Replace(msg.Headers[k])})
	}

	if len(msg.Attachments) == 0 {
		contentType := writeMIMEBody(&b, msg)
		return []byte(b.String()), append(headers, activity.Header{Name: "Content-Type", Value: contentType})
	}

	mixed := newBoundary()
	headers = append(headers, activity.Header{Name: "Content-Type", Value: "multipart/mixed; boundary=\"" + mixed + "\""})
	b.WriteString("Content-Type: multipart/mixed; boundary=\"" + mixed + "\"\r\n\r\n")
	b.WriteString("--" + mixed + "\r\n")
	writeMIMEBody(&b, msg)

	for _, att := range msg.Attachments {
		name := stripBreaks.Replace(att.Filename)
		mediaType, params, err := mime.ParseMediaType(att.ContentType)
		if err != nil {
			mediaType, params = "application/octet-stream", map[string]string{}
		}
		params["name"] = name
		b.WriteString("--" + mixed + "\r\n")
		b.WriteString("Content-Type: " + mime.FormatMediaType(mediaType, params) + "\r\n")
		b.WriteString("Content-Disposition: " + mime.FormatMediaType("attachment", map[string]string{"filename": name}) + "\r\n")
		b.WriteString("Content-Transfer-Encoding: base64\r\n\r\n")
		b.WriteString(wrapBase64(att.Data))
	}
	b.WriteString("--" + mixed + "--\r\n")
	return []byte(b.String()), headers
}

// writeMIMEBody returns the Content-Type it wrote.
func writeMIMEBody(b *strings.Builder, msg Message) string {
	switch {
	case msg.HTML != "" && msg.Text != "":
		alt := newBoundary()
		b.WriteString("Content-Type: multipart/alternative; boundary=\"" + alt + "\"\r\n\r\n")
		b.WriteString("--" + alt + "\r\n")
		writeTextPart(b, "text/plain", msg.Text)
		b.WriteString("--" + alt + "\r\n")
		writeTextPart(b, "text/html", msg.HTML)
		b.WriteString("--" + alt + "--\r\n")
		return "multipart/alternative; boundary=\"" + alt + "\""
	case msg.HTML != "":
		writeTextPart(b, "text/html", msg.HTML)
		return "text/html; charset=utf-8"
	}
	writeTextPart(b, "text/plain", msg.Text)
	return "text/plain; charset=utf-8"
}

// writeTextPart emits a quoted-printable part: line endings become CRLF and long lines are soft-wrapped,
// so no output line exceeds the RFC 5322 998-octet limit.
func writeTextPart(b *strings.Builder, contentType, body string) {
	b.WriteString("Content-Type: " + contentType + "; charset=utf-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n")
	body = strings.ReplaceAll(strings.ReplaceAll(body, "\r\n", "\n"), "\r", "\n")
	var buf bytes.Buffer
	w := quotedprintable.NewWriter(&buf)
	_, _ = w.Write([]byte(body))
	_ = w.Close()
	b.Write(buf.Bytes())
	b.WriteString("\r\n")
}

func wrapBase64(data []byte) string {
	enc := base64.StdEncoding.EncodeToString(data)
	if enc == "" {
		return "\r\n"
	}
	var b strings.Builder
	for i := 0; i < len(enc); i += 76 {
		end := i + 76
		if end > len(enc) {
			end = len(enc)
		}
		b.WriteString(enc[i:end])
		b.WriteString("\r\n")
	}
	return b.String()
}
