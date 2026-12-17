package live

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lynjsx/lyn-go/src/jsonx"
)

const defaultMercureMaxRecent = 250

// MercureTransport is a zero-dependency pure-Go Mercure Hub transport using HS256 JWTs.
type MercureTransport struct {
	HTTPClient *http.Client

	mu          sync.RWMutex
	hubURL      string
	pubKey      string
	subKey      string
	topicPrefix string
	private     bool
	seq         int64
	recent      []Event
	now         func() time.Time
}

// NewMercureTransport creates a MercureTransport targeting hubURL with HS256 JWT signing.
func NewMercureTransport(hubURL, pubKey, subKey, topicPrefix string, private bool) *MercureTransport {
	cleanURL := strings.TrimRight(strings.TrimSpace(hubURL), "/")
	if subKey == "" {
		subKey = pubKey
	}
	pref := strings.TrimSpace(topicPrefix)
	if pref == "" {
		pref = "https://lyn.local/live/"
	}
	pref = strings.TrimRight(pref, "/") + "/"
	return &MercureTransport{
		HTTPClient:  &http.Client{Timeout: 5 * time.Second},
		hubURL:      cleanURL,
		pubKey:      pubKey,
		subKey:      subKey,
		topicPrefix: pref,
		private:     private,
		now:         time.Now,
	}
}

// TopicFor converts a Lyn channel name into its Mercure topic URI.
func (m *MercureTransport) TopicFor(channel string) string {
	encoded := strings.ReplaceAll(url.QueryEscape(channel), "+", "%20")
	return m.topicPrefix + encoded
}

func (m *MercureTransport) Publish(ctx context.Context, channel, event string, payload any) (int64, error) {
	if !isHTTPURL(m.hubURL) {
		return 0, errors.New("mercure: hubURL must use http:// or https:// scheme")
	}
	if m.pubKey == "" {
		return 0, errors.New("mercure: publisher JWT key cannot be empty")
	}

	ts := m.now().Unix()
	m.mu.Lock()
	m.seq++
	id := m.seq
	ev := Event{
		ID:        id,
		Channel:   channel,
		Event:     event,
		Payload:   payload,
		CreatedAt: ts,
	}
	m.recent = append(m.recent, ev)
	if len(m.recent) > defaultMercureMaxRecent {
		m.recent = append([]Event(nil), m.recent[len(m.recent)-defaultMercureMaxRecent:]...)
	}
	m.mu.Unlock()

	dataBytes, err := jsonx.Marshal(ev)
	if err != nil {
		return 0, err
	}

	jwtToken, err := SignJWT(map[string]any{
		"mercure": map[string]any{
			"publish": []string{"*"},
		},
		"exp": ts + 60,
	}, m.pubKey)
	if err != nil {
		return 0, err
	}

	form := url.Values{}
	form.Set("topic", m.TopicFor(channel))
	form.Set("data", string(dataBytes))
	form.Set("id", strconv.FormatInt(id, 10))
	if m.private {
		form.Set("private", "on")
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.hubURL, strings.NewReader(form.Encode()))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+jwtToken)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	client := m.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Second} // never the timeout-less DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
		return 0, fmt.Errorf("mercure publish failed (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	return id, nil
}

func (m *MercureTransport) EventsSince(_ context.Context, channels []string, since int64) ([]Event, int64, error) {
	if since < 0 {
		since = 0
	}
	if len(channels) == 0 {
		return nil, since, nil
	}
	want := make(map[string]bool, len(channels))
	for _, ch := range channels {
		want[ch] = true
	}

	m.mu.RLock()
	defer m.mu.RUnlock()

	cursor := since
	var out []Event
	for _, ev := range m.recent {
		if ev.ID <= since || !want[ev.Channel] {
			continue
		}
		out = append(out, ev)
		if ev.ID > cursor {
			cursor = ev.ID
		}
		if len(out) >= defaultSinceLimit {
			break
		}
	}
	return out, cursor, nil
}

func (m *MercureTransport) Prune(_ context.Context, retention time.Duration) (int64, error) {
	if retention < 0 {
		retention = 0
	}
	cutoff := m.now().Unix() - int64(retention.Seconds())
	m.mu.Lock()
	defer m.mu.Unlock()

	kept := m.recent[:0]
	var removed int64
	for _, ev := range m.recent {
		if ev.CreatedAt <= cutoff {
			removed++
			continue
		}
		kept = append(kept, ev)
	}
	m.recent = kept
	return removed, nil
}

func (m *MercureTransport) HubConnectionFor(channels []string, ttl time.Duration) *HubConnection {
	if !isHTTPURL(m.hubURL) || m.subKey == "" {
		return nil
	}
	if ttl == 0 {
		ttl = 5 * time.Minute
	}
	topics := make([]string, len(channels))
	for i, ch := range channels {
		topics[i] = m.TopicFor(ch)
	}
	token, err := SignJWT(map[string]any{
		"mercure": map[string]any{
			"subscribe": topics,
		},
		"exp": m.now().Add(ttl).Unix(),
	}, m.subKey)
	if err != nil {
		return nil
	}

	parts := make([]string, 0, len(topics)+1)
	for _, t := range topics {
		parts = append(parts, "topic="+url.QueryEscape(t))
	}
	parts = append(parts, "authorization="+url.QueryEscape(token))

	return &HubConnection{
		Hub:    m.hubURL,
		Token:  token,
		HubURL: m.hubURL + "?" + strings.Join(parts, "&"),
	}
}

// LatestCursor returns the latest monotonic sequence ID emitted via this MercureTransport.
func (m *MercureTransport) LatestCursor(_ context.Context) (int64, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.seq, nil
}

// SignJWT signs an RFC 7519 HS256 JWT without external dependencies.
func SignJWT(claims map[string]any, secret string) (string, error) {
	if secret == "" {
		return "", errors.New("jwt: secret cannot be empty")
	}
	headerBytes, _ := json.Marshal(map[string]string{"alg": "HS256", "typ": "JWT"})
	payloadBytes, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	h := base64.RawURLEncoding.EncodeToString(headerBytes)
	p := base64.RawURLEncoding.EncodeToString(payloadBytes)
	signingInput := h + "." + p
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(signingInput))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return signingInput + "." + sig, nil
}

// VerifyJWT validates an HS256 JWT signature and optional exp claim.
func VerifyJWT(token, secret string) (map[string]any, error) {
	if secret == "" {
		return nil, errors.New("jwt: secret cannot be empty")
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, errors.New("jwt: malformed token")
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(parts[0] + "." + parts[1]))
	expected := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(expected), []byte(parts[2])) {
		return nil, errors.New("jwt: invalid signature")
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, errors.New("jwt: invalid payload encoding")
	}
	var claims map[string]any
	if err := json.Unmarshal(raw, &claims); err != nil {
		return nil, errors.New("jwt: invalid payload json")
	}
	if expVal, ok := claims["exp"]; ok {
		if exp := toInt64(expVal); exp < time.Now().Unix() {
			return nil, errors.New("jwt: token expired")
		}
	}
	return claims, nil
}
