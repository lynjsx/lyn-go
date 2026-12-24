package mail

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// HTTPMailerOption configures an HTTPAPIMailer (e.g. custom endpoint or HTTP client for tests).
type HTTPMailerOption func(*HTTPAPIMailer)

// WithAPIEndpoint overrides the target API base URL for an HTTPAPIMailer.
func WithAPIEndpoint(endpoint string) HTTPMailerOption {
	return func(m *HTTPAPIMailer) {
		m.Endpoint = endpoint
	}
}

// WithHTTPClient injects a custom *http.Client into an HTTPAPIMailer.
func WithHTTPClient(c *http.Client) HTTPMailerOption {
	return func(m *HTTPAPIMailer) {
		if c != nil {
			m.Client = c
		}
	}
}

// defaultAPIClient is used when HTTPAPIMailer.Client is nil so API calls are always bounded.
var defaultAPIClient = &http.Client{Timeout: 30 * time.Second}

// HTTPAPIMailer delivers emails via zero-dependency HTTP APIs (Resend, Postmark, Mailgun).
type HTTPAPIMailer struct {
	Provider    string
	APIKey      string
	Domain      string
	DefaultFrom string
	Endpoint    string
	Client      *http.Client
}

// NewResendMailer creates an HTTPAPIMailer targeting the Resend Emails API.
func NewResendMailer(apiKey, defaultFrom string, opts ...HTTPMailerOption) *HTTPAPIMailer {
	m := &HTTPAPIMailer{
		Provider:    "resend",
		APIKey:      apiKey,
		DefaultFrom: defaultFrom,
		Endpoint:    "https://api.resend.com/emails",
		Client:      &http.Client{Timeout: 10 * time.Second},
	}
	for _, opt := range opts {
		opt(m)
	}
	return m
}

// NewPostmarkMailer creates an HTTPAPIMailer targeting the Postmark Email API.
func NewPostmarkMailer(serverToken, defaultFrom string, opts ...HTTPMailerOption) *HTTPAPIMailer {
	m := &HTTPAPIMailer{
		Provider:    "postmark",
		APIKey:      serverToken,
		DefaultFrom: defaultFrom,
		Endpoint:    "https://api.postmarkapp.com/email",
		Client:      &http.Client{Timeout: 10 * time.Second},
	}
	for _, opt := range opts {
		opt(m)
	}
	return m
}

// NewMailgunMailer creates an HTTPAPIMailer targeting the Mailgun Messages API.
func NewMailgunMailer(apiKey, domain, defaultFrom string, opts ...HTTPMailerOption) *HTTPAPIMailer {
	m := &HTTPAPIMailer{
		Provider:    "mailgun",
		APIKey:      apiKey,
		Domain:      domain,
		DefaultFrom: defaultFrom,
		Endpoint:    "https://api.mailgun.net/v3",
		Client:      &http.Client{Timeout: 10 * time.Second},
	}
	for _, opt := range opts {
		opt(m)
	}
	return m
}

// Send delivers msg through the configured HTTP mail provider API.
func (m *HTTPAPIMailer) Send(ctx context.Context, msg Message) (err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if m.APIKey == "" {
		return fmt.Errorf("mail: missing API key for %s", m.Provider)
	}
	from := msg.From
	if from == "" {
		from = m.DefaultFrom
	}
	if from == "" {
		return fmt.Errorf("mail: missing From address")
	}
	if len(msg.To)+len(msg.CC)+len(msg.BCC) == 0 {
		return fmt.Errorf("mail: missing recipients")
	}
	if err := ValidateMessage(from, msg); err != nil {
		return err
	}

	var (
		targetURL string
		headers   map[string]string
		body      []byte
	)

	switch m.Provider {
	case "resend":
		targetURL, headers, body, err = m.buildResend(from, msg)
	case "postmark":
		targetURL, headers, body, err = m.buildPostmark(from, msg)
	case "mailgun":
		targetURL, headers, body, err = m.buildMailgun(from, msg)
	default:
		return fmt.Errorf("mail: unsupported HTTP provider %q", m.Provider)
	}
	if err != nil {
		return err
	}

	defer func() {
		kept := msg
		kept.From = from
		keep(ctx, kept, m.Provider, "sent", nil, err)
	}()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	client := m.Client
	if client == nil {
		client = defaultAPIClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("mail: %s API failed (HTTP %d): %s", m.Provider, resp.StatusCode, strings.TrimSpace(string(respBody)))
	}

	msg.From = from
	recordSent(msg)
	return nil
}

func (m *HTTPAPIMailer) buildResend(from string, msg Message) (string, map[string]string, []byte, error) {
	payload := map[string]any{
		"from":    from,
		"to":      msg.To,
		"subject": msg.Subject,
	}
	if len(msg.CC) > 0 {
		payload["cc"] = msg.CC
	}
	if len(msg.BCC) > 0 {
		payload["bcc"] = msg.BCC
	}
	if msg.ReplyTo != "" {
		payload["reply_to"] = msg.ReplyTo
	}
	if msg.HTML != "" {
		payload["html"] = msg.HTML
	}
	if msg.Text != "" {
		payload["text"] = msg.Text
	}
	if len(msg.Headers) > 0 {
		payload["headers"] = msg.Headers
	}
	if len(msg.Attachments) > 0 {
		atts := make([]map[string]string, len(msg.Attachments))
		for i, a := range msg.Attachments {
			atts[i] = map[string]string{
				"filename": a.Filename,
				"content":  base64.StdEncoding.EncodeToString(a.Data),
			}
		}
		payload["attachments"] = atts
	}
	b, err := json.Marshal(payload)
	return m.Endpoint, map[string]string{
		"Authorization": "Bearer " + m.APIKey,
		"Content-Type":  "application/json",
	}, b, err
}

func (m *HTTPAPIMailer) buildPostmark(from string, msg Message) (string, map[string]string, []byte, error) {
	payload := map[string]any{
		"From":    from,
		"To":      strings.Join(msg.To, ", "),
		"Subject": msg.Subject,
	}
	if len(msg.CC) > 0 {
		payload["Cc"] = strings.Join(msg.CC, ", ")
	}
	if len(msg.BCC) > 0 {
		payload["Bcc"] = strings.Join(msg.BCC, ", ")
	}
	if msg.ReplyTo != "" {
		payload["ReplyTo"] = msg.ReplyTo
	}
	if msg.HTML != "" {
		payload["HtmlBody"] = msg.HTML
	}
	if msg.Text != "" {
		payload["TextBody"] = msg.Text
	}
	if len(msg.Attachments) > 0 {
		atts := make([]map[string]string, len(msg.Attachments))
		for i, a := range msg.Attachments {
			ct := a.ContentType
			if ct == "" {
				ct = "application/octet-stream"
			}
			atts[i] = map[string]string{
				"Name":        a.Filename,
				"ContentType": ct,
				"Content":     base64.StdEncoding.EncodeToString(a.Data),
			}
		}
		payload["Attachments"] = atts
	}
	b, err := json.Marshal(payload)
	return m.Endpoint, map[string]string{
		"X-Postmark-Server-Token": m.APIKey,
		"Accept":                  "application/json",
		"Content-Type":            "application/json",
	}, b, err
}

func (m *HTTPAPIMailer) buildMailgun(from string, msg Message) (string, map[string]string, []byte, error) {
	if m.Domain == "" {
		return "", nil, nil, fmt.Errorf("mail: mailgun requires a domain")
	}
	targetURL := strings.TrimRight(m.Endpoint, "/") + "/" + url.PathEscape(m.Domain) + "/messages"
	authHdr := "Basic " + base64.StdEncoding.EncodeToString([]byte("api:"+m.APIKey))

	fields := [][2]string{
		{"from", from},
		{"to", strings.Join(msg.To, ", ")},
		{"subject", msg.Subject},
	}
	if len(msg.CC) > 0 {
		fields = append(fields, [2]string{"cc", strings.Join(msg.CC, ", ")})
	}
	if len(msg.BCC) > 0 {
		fields = append(fields, [2]string{"bcc", strings.Join(msg.BCC, ", ")})
	}
	if msg.ReplyTo != "" {
		fields = append(fields, [2]string{"h:Reply-To", msg.ReplyTo})
	}
	if msg.Text != "" {
		fields = append(fields, [2]string{"text", msg.Text})
	}
	if msg.HTML != "" {
		fields = append(fields, [2]string{"html", msg.HTML})
	}

	if len(msg.Attachments) == 0 {
		vals := url.Values{}
		for _, kv := range fields {
			vals.Set(kv[0], kv[1])
		}
		return targetURL, map[string]string{
			"Authorization": authHdr,
			"Content-Type":  "application/x-www-form-urlencoded",
		}, []byte(vals.Encode()), nil
	}

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for _, kv := range fields {
		_ = mw.WriteField(kv[0], kv[1])
	}
	for _, att := range msg.Attachments {
		part, err := mw.CreateFormFile("attachment", att.Filename)
		if err != nil {
			return "", nil, nil, err
		}
		_, _ = part.Write(att.Data)
	}
	_ = mw.Close()

	return targetURL, map[string]string{
		"Authorization": authHdr,
		"Content-Type":  mw.FormDataContentType(),
	}, buf.Bytes(), nil
}
