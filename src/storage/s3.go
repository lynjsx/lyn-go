package storage

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// S3Config configures a zero-dependency S3-compatible object storage Disk (AWS S3, Cloudflare R2, MinIO).
type S3Config struct {
	Endpoint        string // e.g. "https://s3.us-east-1.amazonaws.com" or "http://127.0.0.1:9000"
	Region          string // e.g. "us-east-1" or "auto"
	Bucket          string
	AccessKeyID     string
	SecretAccessKey string
	PublicBaseURL   string // optional CDN/public base URL
	HTTPClient      *http.Client
}

// S3Disk implements Disk against any S3-compatible service using pure-Go AWS SigV4 signing.
type S3Disk struct {
	cfg    S3Config
	client *http.Client
}

// NewS3Disk creates a new S3Disk.
func NewS3Disk(cfg S3Config) *S3Disk {
	if cfg.Region == "" {
		cfg.Region = "us-east-1"
	}
	c := cfg.HTTPClient
	if c == nil {
		c = &http.Client{Timeout: 30 * time.Second}
	}
	return &S3Disk{cfg: cfg, client: c}
}

func (s *S3Disk) objectURL(key string) (string, error) {
	ck, err := cleanKey(key)
	if err != nil {
		return "", err
	}
	ep := strings.TrimRight(s.cfg.Endpoint, "/")
	return fmt.Sprintf("%s/%s/%s", ep, awsURIEncode(s.cfg.Bucket, true), awsURIEncode(ck, false)), nil
}

// awsURIEncode implements the SigV4 UriEncode function: every byte except the RFC 3986 unreserved
// characters (A-Z a-z 0-9 - _ . ~) is percent-encoded with uppercase hex; "/" is kept unless
// encodeSlash is set. Object keys are encoded once, so "?", "#", "%" and spaces can never change
// the meaning of the request.
func awsURIEncode(s string, encodeSlash bool) string {
	const hexDigits = "0123456789ABCDEF"
	var b strings.Builder
	b.Grow(len(s) * 3)
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case 'A' <= c && c <= 'Z', 'a' <= c && c <= 'z', '0' <= c && c <= '9', c == '-', c == '_', c == '.', c == '~':
			b.WriteByte(c)
		case c == '/' && !encodeSlash:
			b.WriteByte(c)
		default:
			b.WriteByte('%')
			b.WriteByte(hexDigits[c>>4])
			b.WriteByte(hexDigits[c&0x0f])
		}
	}
	return b.String()
}

// awsQueryEncode renders q as a SigV4 canonical query string (sorted by key, then value, with
// UriEncode applied to keys and values; spaces become %20, never "+").
func awsQueryEncode(q url.Values) string {
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		vals := append([]string(nil), q[k]...)
		sort.Strings(vals)
		for _, v := range vals {
			parts = append(parts, awsURIEncode(k, true)+"="+awsURIEncode(v, true))
		}
	}
	return strings.Join(parts, "&")
}

func (s *S3Disk) Put(ctx context.Context, key string, data []byte) error {
	return s.PutWithMeta(ctx, key, data, "")
}

// PutWithMeta uploads data to key with an explicit Content-Type header (auto-detected if empty).
func (s *S3Disk) PutWithMeta(ctx context.Context, key string, data []byte, contentType string) error {
	u, err := s.objectURL(key)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, u, bytes.NewReader(data))
	if err != nil {
		return err
	}
	if strings.TrimSpace(contentType) == "" {
		contentType = http.DetectContentType(data)
	}
	req.Header.Set("Content-Type", contentType)
	s.signV4(req, data, time.Now().UTC())
	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("s3 PUT %s failed (%d): %s", key, resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	return nil
}

// PutStream uploads r (size bytes) to key without holding it in memory. A seekable reader (such as
// an uploaded file's Open()) is hashed first so the request is fully signed; any other reader is
// sent with S3's UNSIGNED-PAYLOAD. A negative size reads r into memory, since S3 needs the length.
func (s *S3Disk) PutStream(ctx context.Context, key string, r io.Reader, size int64) error {
	if size < 0 {
		data, err := io.ReadAll(r)
		if err != nil {
			return err
		}
		return s.Put(ctx, key, data)
	}
	u, err := s.objectURL(key)
	if err != nil {
		return err
	}
	payloadHash := "UNSIGNED-PAYLOAD"
	var sniff []byte
	if rs, ok := r.(io.ReadSeeker); ok {
		start, err := rs.Seek(0, io.SeekCurrent)
		if err != nil {
			return err
		}
		h := sha256.New()
		head := &headBuffer{max: 512}
		if _, err := io.Copy(io.MultiWriter(h, head), io.LimitReader(rs, size)); err != nil {
			return err
		}
		if _, err := rs.Seek(start, io.SeekStart); err != nil {
			return err
		}
		payloadHash, sniff = hex.EncodeToString(h.Sum(nil)), head.b
	} else {
		br := bufio.NewReaderSize(r, 512)
		sniff, _ = br.Peek(512)
		r = br
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, u, io.LimitReader(r, size))
	if err != nil {
		return err
	}
	req.ContentLength = size
	req.Header.Set("Content-Type", http.DetectContentType(sniff))
	s.signV4Hash(req, payloadHash, time.Now().UTC())
	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("s3 PUT %s failed (%d): %s", key, resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	return nil
}

// headBuffer keeps the first max bytes written to it.
type headBuffer struct {
	b   []byte
	max int
}

func (h *headBuffer) Write(p []byte) (int, error) {
	if room := h.max - len(h.b); room > 0 {
		h.b = append(h.b, p[:min(room, len(p))]...)
	}
	return len(p), nil
}

func (s *S3Disk) Get(ctx context.Context, key string) ([]byte, error) {
	u, err := s.objectURL(key)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	s.signV4(req, nil, time.Now().UTC())
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, ErrNotFound
	}
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("s3 GET %s failed (%d)", key, resp.StatusCode)
	}
	return io.ReadAll(resp.Body)
}

func (s *S3Disk) Exists(ctx context.Context, key string) (bool, error) {
	_, err := s.Size(ctx, key)
	if err == ErrNotFound {
		return false, nil
	}
	return err == nil, err
}

func (s *S3Disk) Delete(ctx context.Context, key string) error {
	u, err := s.objectURL(key)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, u, nil)
	if err != nil {
		return err
	}
	s.signV4(req, nil, time.Now().UTC())
	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode != http.StatusNotFound {
		return fmt.Errorf("s3 DELETE %s failed (%d)", key, resp.StatusCode)
	}
	return nil
}

func (s *S3Disk) Copy(ctx context.Context, src, dst string) error {
	b, err := s.Get(ctx, src)
	if err != nil {
		return err
	}
	return s.Put(ctx, dst, b)
}

func (s *S3Disk) Move(ctx context.Context, src, dst string) error {
	if err := s.Copy(ctx, src, dst); err != nil {
		return err
	}
	return s.Delete(ctx, src)
}

func (s *S3Disk) List(ctx context.Context, prefix string) ([]string, error) {
	ep := strings.TrimRight(s.cfg.Endpoint, "/")
	q := url.Values{"list-type": {"2"}}
	if p := strings.TrimLeft(prefix, "/"); p != "" {
		q.Set("prefix", p)
	}
	u := fmt.Sprintf("%s/%s?%s", ep, awsURIEncode(s.cfg.Bucket, true), awsQueryEncode(q))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	s.signV4(req, nil, time.Now().UTC())
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("s3 LIST failed (%d)", resp.StatusCode)
	}
	var parsed struct {
		Contents []struct {
			Key string `xml:"Key"`
		} `xml:"Contents"`
	}
	if err := xml.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return nil, err
	}
	out := make([]string, len(parsed.Contents))
	for i, c := range parsed.Contents {
		out[i] = c.Key
	}
	sort.Strings(out)
	return out, nil
}

func (s *S3Disk) Size(ctx context.Context, key string) (int64, error) {
	u, err := s.objectURL(key)
	if err != nil {
		return 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, u, nil)
	if err != nil {
		return 0, err
	}
	s.signV4(req, nil, time.Now().UTC())
	resp, err := s.client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return 0, ErrNotFound
	}
	if resp.StatusCode >= 300 {
		return 0, fmt.Errorf("s3 HEAD %s failed (%d)", key, resp.StatusCode)
	}
	return strconv.ParseInt(resp.Header.Get("Content-Length"), 10, 64)
}

func (s *S3Disk) URL(key string) string {
	ck, err := cleanKey(key)
	if err != nil {
		return ""
	}
	if s.cfg.PublicBaseURL != "" {
		return strings.TrimRight(s.cfg.PublicBaseURL, "/") + "/" + escapeKeyPath(ck)
	}
	u, _ := s.objectURL(ck)
	return u
}

// PresignedURL generates a pure-Go AWS SigV4 query-string presigned URL for key.
// method defaults to "GET" (downloads) and also supports "PUT" (direct browser uploads).
func (s *S3Disk) PresignedURL(key string, ttl time.Duration, method ...string) (string, error) {
	verb := http.MethodGet
	if len(method) > 0 && strings.TrimSpace(method[0]) != "" {
		verb = strings.ToUpper(strings.TrimSpace(method[0]))
	}
	return s.presignedURLAt(key, ttl, verb, time.Now().UTC())
}

func (s *S3Disk) presignedURLAt(key string, ttl time.Duration, verb string, now time.Time) (string, error) {
	objURL, err := s.objectURL(key)
	if err != nil {
		return "", err
	}
	parsed, err := url.Parse(objURL)
	if err != nil || parsed.Host == "" {
		return "", fmt.Errorf("s3: invalid endpoint URL %q", s.cfg.Endpoint)
	}

	secs := int64(ttl.Seconds())
	if secs < 1 {
		secs = 1
	}
	if secs > 604800 {
		secs = 604800
	}

	utc := now.UTC()
	amzDate := utc.Format("20060102T150405Z")
	dateStamp := utc.Format("20060102")
	scope := fmt.Sprintf("%s/%s/s3/aws4_request", dateStamp, s.cfg.Region)

	q := url.Values{
		"X-Amz-Algorithm":     {"AWS4-HMAC-SHA256"},
		"X-Amz-Credential":    {fmt.Sprintf("%s/%s", s.cfg.AccessKeyID, scope)},
		"X-Amz-Date":          {amzDate},
		"X-Amz-Expires":       {strconv.FormatInt(secs, 10)},
		"X-Amz-SignedHeaders": {"host"},
	}
	canonicalQuery := awsQueryEncode(q)
	canonicalURI := parsed.EscapedPath()
	if canonicalURI == "" {
		canonicalURI = "/"
	}
	canonicalHeaders := fmt.Sprintf("host:%s\n", parsed.Host)
	canonicalRequest := strings.Join([]string{
		verb,
		canonicalURI,
		canonicalQuery,
		canonicalHeaders,
		"host",
		"UNSIGNED-PAYLOAD",
	}, "\n")

	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		scope,
		sha256Hex([]byte(canonicalRequest)),
	}, "\n")

	signature := hex.EncodeToString(hmacSHA256(s.signingKey(dateStamp), stringToSign))
	return fmt.Sprintf("%s?%s&X-Amz-Signature=%s", objURL, canonicalQuery, signature), nil
}

func (s *S3Disk) signingKey(dateStamp string) []byte {
	kDate := hmacSHA256([]byte("AWS4"+s.cfg.SecretAccessKey), dateStamp)
	kRegion := hmacSHA256(kDate, s.cfg.Region)
	kService := hmacSHA256(kRegion, "s3")
	return hmacSHA256(kService, "aws4_request")
}

// signV4 signs an HTTP request with AWS Signature Version 4 (HMAC-SHA256).
func (s *S3Disk) signV4(req *http.Request, payload []byte, now time.Time) {
	s.signV4Hash(req, sha256Hex(payload), now)
}

// signV4Hash signs req for a payload with the given hex SHA-256 (or "UNSIGNED-PAYLOAD").
func (s *S3Disk) signV4Hash(req *http.Request, payloadHash string, now time.Time) {
	amzDate := now.Format("20060102T150405Z")
	dateStamp := now.Format("20060102")

	req.Header.Set("Host", req.URL.Host)
	req.Header.Set("X-Amz-Date", amzDate)
	req.Header.Set("X-Amz-Content-Sha256", payloadHash)

	canonicalHeaders := fmt.Sprintf("host:%s\nx-amz-content-sha256:%s\nx-amz-date:%s\n",
		req.URL.Host, payloadHash, amzDate)
	signedHeaders := "host;x-amz-content-sha256;x-amz-date"

	canonicalURI := req.URL.EscapedPath()
	if canonicalURI == "" {
		canonicalURI = "/"
	}
	canonicalQuery := awsQueryEncode(req.URL.Query())
	canonicalRequest := strings.Join([]string{
		req.Method,
		canonicalURI,
		canonicalQuery,
		canonicalHeaders,
		signedHeaders,
		payloadHash,
	}, "\n")

	scope := fmt.Sprintf("%s/%s/s3/aws4_request", dateStamp, s.cfg.Region)
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		scope,
		sha256Hex([]byte(canonicalRequest)),
	}, "\n")

	signature := hex.EncodeToString(hmacSHA256(s.signingKey(dateStamp), stringToSign))

	authHeader := fmt.Sprintf("AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		s.cfg.AccessKeyID, scope, signedHeaders, signature)
	req.Header.Set("Authorization", authHeader)
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func hmacSHA256(key []byte, data string) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(data))
	return mac.Sum(nil)
}
