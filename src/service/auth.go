package service

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
)

type claimsCtxKey int

const (
	ctxKeyServiceClaims claimsCtxKey = 1
	ctxKeyServiceHops   claimsCtxKey = 2
	ctxKeyForBrowser    claimsCtxKey = 3
)

// Claims holds the verified payload of a short-lived HMAC-SHA256 service-to-service Bearer token.
type Claims struct {
	Service  string         `json:"svc"`           // calling service
	Audience string         `json:"aud,omitempty"` // target service (checked by workers that know their name)
	Fn       string         `json:"fn,omitempty"`  // RPC function the token was minted for
	Hops     int            `json:"hop,omitempty"` // signed mesh hop count (tamper-evident X-Lyn-Hops)
	User     *ForwardedUser `json:"usr,omitempty"` // end user on whose behalf the call is made
	// Browser marks a call that the caller passes on for a browser (see Mesh.AttachForwarder). Such a call doesn't
	// reach functions that only services may call.
	Browser bool `json:"brw,omitempty"`
	// Nonce is a random token id (filled by SignClaims) used by replay protection.
	Nonce string `json:"jti,omitempty"`
	// BodySHA256 binds the token to an exact request body (see BodyHash). When present,
	// VerifyRequestWith rejects a request whose body hashes differently.
	BodySHA256 string         `json:"bsh,omitempty"`
	IssuedAt   int64          `json:"iat"`
	ExpiresAt  int64          `json:"exp"`
	Extra      map[string]any `json:"extra,omitempty"`
}

// BodyHash returns the value for Claims.BodySHA256: base64url(SHA-256(body)).
func BodyHash(body []byte) string {
	sum := sha256.Sum256(body)
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// maxClockSkew is how far in the future a token's iat may be.
const maxClockSkew = 60 * time.Second

// ErrWeakServiceKey is returned in production (lyn.IsProduction) when the service secret is
// shorter than lyn.MinSecretBytes.
var ErrWeakServiceKey = errors.New("service: INTERNAL_SERVICE_KEY must be at least 32 bytes in production")

func checkKeyStrength(key string) error {
	if lyn.IsProduction() && len(key) < lyn.MinSecretBytes {
		return ErrWeakServiceKey
	}
	return nil
}

// replayCache remembers token nonces until they expire, so a captured token cannot be
// replayed while still valid (bounded; when full of live entries new tokens are refused).
type replayCache struct {
	mu    sync.Mutex
	seen  map[string]int64
	limit int
}

var nonceCache = &replayCache{seen: make(map[string]int64), limit: 200_000}

// remember records nonce (valid until exp) and reports false if it was already seen.
func (c *replayCache) remember(nonce string, exp, now int64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if until, ok := c.seen[nonce]; ok && until >= now {
		return false
	}
	if len(c.seen) >= c.limit {
		for k, until := range c.seen {
			if until < now {
				delete(c.seen, k)
			}
		}
		if len(c.seen) >= c.limit {
			return false
		}
	}
	c.seen[nonce] = exp
	return true
}

// ForwardedUser is the end-user identity a gateway forwards inside a signed service token.
type ForwardedUser struct {
	ID        string   `json:"id"`
	Email     string   `json:"email,omitempty"`
	Name      string   `json:"name,omitempty"`
	Role      string   `json:"role,omitempty"`
	Abilities []string `json:"abilities,omitempty"`
}

// ForwardUserOf converts an auth.User into the claim forwarded to downstream services (nil-safe).
func ForwardUserOf(u *auth.User) *ForwardedUser {
	if u == nil || u.ID == "" {
		return nil
	}
	return &ForwardedUser{ID: u.ID, Email: u.Email, Name: u.Name, Role: u.Role, Abilities: append([]string(nil), u.Abilities...)}
}

// AuthUser converts the forwarded claim back into an *auth.User (nil-safe).
func (f *ForwardedUser) AuthUser() *auth.User {
	if f == nil || f.ID == "" {
		return nil
	}
	return &auth.User{ID: f.ID, Email: f.Email, Name: f.Name, Role: f.Role, Abilities: append([]string(nil), f.Abilities...)}
}

// ForwardedUserFromRequest is an auth.IdentitySource: when r carries verified service Claims
// (attached by Middleware, RouteMiddleware or the split-worker guard installed by BootFromEnv),
// it asserts the forwarded end user (nil when the call was made anonymously). Without verified
// claims it returns ok=false so the normal bearer/session chain runs.
func ForwardedUserFromRequest(r *http.Request) (*auth.User, bool) {
	c, ok := ClaimsFromRequest(r)
	if !ok {
		return nil, false
	}
	return c.User.AuthUser(), true
}

type storedClaimsEntry struct {
	claims     *Claims
	authHeader string
	seq        uint64
}

type claimRingItem struct {
	key any
	seq uint64
}

type requestClaimsStore struct {
	mu      sync.RWMutex
	entries map[any]storedClaimsEntry
	ring    []claimRingItem
	seq     uint64
	limit   int
}

func newRequestClaimsStore(limit int) *requestClaimsStore {
	if limit <= 0 {
		limit = 2048
	}
	return &requestClaimsStore{
		entries: make(map[any]storedClaimsEntry),
		limit:   limit,
	}
}

func (s *requestClaimsStore) put(r *http.Request, c *Claims) {
	if r == nil || c == nil {
		return
	}
	authHdr := r.Header.Get("Authorization")
	keys := make([]any, 0, 3)
	keys = append(keys, r)
	if orig := lyn.Request(r.Context()); orig != nil && orig != r {
		keys = append(keys, orig)
	}
	if r.URL != nil {
		keys = append(keys, r.URL)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	for _, k := range keys {
		s.seq++
		s.entries[k] = storedClaimsEntry{
			claims:     c,
			authHeader: authHdr,
			seq:        s.seq,
		}
		s.ring = append(s.ring, claimRingItem{key: k, seq: s.seq})
	}
	for len(s.ring) > s.limit {
		oldest := s.ring[0]
		s.ring = s.ring[1:]
		if cur, ok := s.entries[oldest.key]; ok && cur.seq == oldest.seq {
			delete(s.entries, oldest.key)
		}
	}
}

func (s *requestClaimsStore) get(r *http.Request) (*Claims, bool) {
	if r == nil {
		return nil, false
	}
	authHdr := r.Header.Get("Authorization")
	now := time.Now().Unix()

	s.mu.RLock()
	defer s.mu.RUnlock()
	if entry, ok := s.entries[r]; ok && entry.claims != nil && entry.authHeader == authHdr && now <= entry.claims.ExpiresAt {
		return entry.claims, true
	}
	if r.URL != nil {
		if entry, ok := s.entries[r.URL]; ok && entry.claims != nil && entry.authHeader == authHdr && now <= entry.claims.ExpiresAt {
			return entry.claims, true
		}
	}
	return nil, false
}

func (s *requestClaimsStore) clear(r *http.Request) {
	if r == nil {
		return
	}
	orig := lyn.Request(r.Context())
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.entries, r)
	if orig != nil && orig != r {
		delete(s.entries, orig)
	}
	if r.URL != nil {
		delete(s.entries, r.URL)
	}
}

var reqClaims = newRequestClaimsStore(2048)

func init() {
	lyn.SetServiceCallerCheck(func(r *http.Request) bool {
		c, ok := ClaimsFromRequest(r)
		return ok && !c.Browser
	})
}

func resolveSecret(secret string) string {
	if strings.TrimSpace(secret) != "" {
		return strings.TrimSpace(secret)
	}
	return strings.TrimSpace(os.Getenv("INTERNAL_SERVICE_KEY"))
}

// SignToken creates a short-lived HMAC-SHA256 Bearer token identifying serviceName.
func SignToken(serviceName, secret string, ttl time.Duration, extra ...map[string]any) (string, error) {
	c := Claims{Service: serviceName}
	if len(extra) > 0 && len(extra[0]) > 0 {
		c.Extra = extra[0]
	}
	return SignClaims(c, secret, ttl)
}

// SignClaims signs c (filling IssuedAt/ExpiresAt from ttl, default 60s) into a service token.
// Set Audience (and optionally Fn) so receiving workers can reject tokens minted for another target.
func SignClaims(c Claims, secret string, ttl time.Duration) (string, error) {
	return signClaimsAt(c, secret, ttl, time.Now())
}

func signClaimsAt(c Claims, secret string, ttl time.Duration, at time.Time) (string, error) {
	key := resolveSecret(secret)
	if key == "" {
		return "", errors.New("service: missing secret (pass secret or set INTERNAL_SERVICE_KEY)")
	}
	if err := checkKeyStrength(key); err != nil {
		return "", err
	}
	c.Service = strings.TrimSpace(c.Service)
	if c.Service == "" {
		c.Service = "app"
	}
	if ttl <= 0 {
		ttl = 60 * time.Second
	}
	now := at.Unix()
	c.IssuedAt = now
	c.ExpiresAt = now + int64(ttl.Seconds())
	if c.Nonce == "" {
		var nb [16]byte
		_, _ = rand.Read(nb[:])
		c.Nonce = hex.EncodeToString(nb[:])
	}
	payload, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	enc := base64.RawURLEncoding.EncodeToString(payload)
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte("lyn-svc." + enc))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return enc + "." + sig, nil
}

// VerifyToken validates signature and expiration of a service token issued by SignToken.
func VerifyToken(token, secret string) (*Claims, error) {
	key := resolveSecret(secret)
	if key == "" {
		return nil, errors.New("service: missing secret")
	}
	if err := checkKeyStrength(key); err != nil {
		return nil, err
	}
	enc, sig, ok := strings.Cut(strings.TrimSpace(token), ".")
	if !ok || enc == "" || sig == "" {
		return nil, errors.New("service: malformed token")
	}
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte("lyn-svc." + enc))
	want := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(sig), []byte(want)) {
		return nil, errors.New("service: invalid token signature")
	}
	raw, err := base64.RawURLEncoding.DecodeString(enc)
	if err != nil {
		return nil, errors.New("service: invalid token payload")
	}
	var c Claims
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, errors.New("service: invalid token JSON")
	}
	now := time.Now().Unix()
	if c.Service == "" || now > c.ExpiresAt {
		return nil, errors.New("service: token expired or missing svc")
	}
	if c.IssuedAt > now+int64(maxClockSkew.Seconds()) {
		return nil, errors.New("service: token issued in the future")
	}
	return &c, nil
}

// VerifyOptions narrows what VerifyRequestWith accepts beyond signature and expiry.
type VerifyOptions struct {
	// AllowedServices restricts the calling service (Claims.Service); empty allows any.
	AllowedServices []string
	// Audience, when set, requires Claims.Audience to equal it (the verifier's own service name).
	Audience string
	// Fn, when set, requires a token minted for a specific function to match it.
	Fn string
	// MaxHops, when > 0, rejects tokens whose signed hop count exceeds it.
	MaxHops int
	// Body is the request body to check against Claims.BodySHA256. When nil and the token
	// carries a body hash, the body is read from r (and restored).
	Body []byte
	// RequireBodyHash rejects tokens without a BodySHA256 claim.
	RequireBodyHash bool
	// RejectReplay accepts each token nonce only once (tokens without a nonce are refused).
	RejectReplay bool
}

// VerifyRequest extracts and verifies the Bearer service token on r, optionally restricting allowedServices.
func VerifyRequest(r *http.Request, secret string, allowedServices ...string) (*Claims, error) {
	return VerifyRequestWith(r, secret, VerifyOptions{AllowedServices: allowedServices})
}

// VerifyRequestWith verifies the Bearer service token on r against opts.
func VerifyRequestWith(r *http.Request, secret string, opts VerifyOptions) (*Claims, error) {
	if r == nil {
		return nil, lyn.NewRpcError("Missing service bearer token", http.StatusUnauthorized)
	}
	authHdr := strings.TrimSpace(r.Header.Get("Authorization"))
	if !strings.HasPrefix(authHdr, "Bearer ") {
		return nil, lyn.NewRpcError("Missing service bearer token", http.StatusUnauthorized)
	}
	tok := strings.TrimSpace(strings.TrimPrefix(authHdr, "Bearer "))
	c, err := VerifyToken(tok, secret)
	if err != nil {
		return nil, lyn.NewRpcError("Invalid or expired service token", http.StatusUnauthorized)
	}
	if len(opts.AllowedServices) > 0 && !slices.Contains(opts.AllowedServices, c.Service) {
		return nil, lyn.NewRpcError("Caller service not allowed", http.StatusForbidden)
	}
	if opts.Audience != "" && c.Audience != opts.Audience {
		return nil, lyn.NewRpcError("Service token audience mismatch", http.StatusForbidden)
	}
	if opts.Fn != "" && c.Fn != "" && c.Fn != opts.Fn {
		return nil, lyn.NewRpcError("Service token was issued for another function", http.StatusForbidden)
	}
	if opts.MaxHops > 0 && c.Hops > opts.MaxHops {
		return nil, lyn.NewRpcError("Microservice forwarding loop detected", http.StatusLoopDetected)
	}
	if c.BodySHA256 != "" || opts.RequireBodyHash {
		body := opts.Body
		if body == nil {
			body = lyn.RPCRequestBody(r)
		}
		if body == nil && r.Body != nil {
			b, err := io.ReadAll(io.LimitReader(r.Body, lyn.DefaultMaxRPCBodyBytes+1))
			if err != nil {
				return nil, lyn.NewRpcError("Invalid service request body", http.StatusBadRequest)
			}
			r.Body = io.NopCloser(bytes.NewReader(b))
			body = b
		}
		if c.BodySHA256 == "" || !hmac.Equal([]byte(c.BodySHA256), []byte(BodyHash(body))) {
			return nil, lyn.NewRpcError("Service token does not match the request body", http.StatusUnauthorized)
		}
	}
	if opts.RejectReplay {
		if c.Nonce == "" || !nonceCache.remember(c.Service+"/"+c.Nonce, c.ExpiresAt, time.Now().Unix()) {
			return nil, lyn.NewRpcError("Service token was already used", http.StatusUnauthorized)
		}
	}
	return c, nil
}

func claimsFromContextValue(ctx context.Context) (*Claims, bool) {
	if ctx == nil {
		return nil, false
	}
	c, ok := ctx.Value(ctxKeyServiceClaims).(*Claims)
	return c, ok && c != nil
}

// ClaimsFromRequest retrieves verified service Claims attached to r by either Middleware or RouteMiddleware.
func ClaimsFromRequest(r *http.Request) (*Claims, bool) {
	if r == nil {
		return nil, false
	}
	if c, ok := claimsFromContextValue(r.Context()); ok {
		return c, true
	}
	return reqClaims.get(r)
}

// ClearRequestClaims explicitly removes any RouteMiddleware-stored Claims associated with r.
func ClearRequestClaims(r *http.Request) {
	reqClaims.clear(r)
}

// ClaimsFromContext retrieves verified service Claims attached by Middleware or RouteMiddleware.
func ClaimsFromContext(ctx context.Context) (*Claims, bool) {
	if ctx == nil {
		return nil, false
	}
	if c, ok := claimsFromContextValue(ctx); ok {
		return c, true
	}
	return ClaimsFromRequest(lyn.Request(ctx))
}

// Middleware enforces HMAC-SHA256 service-to-service Bearer auth on an HTTP pipeline.
func Middleware(secret string, allowedServices ...string) lyn.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := VerifyRequest(r, secret, allowedServices...)
			if err != nil {
				status := http.StatusUnauthorized
				msg := err.Error()
				var rpcErr *lyn.RpcError
				if errors.As(err, &rpcErr) && rpcErr.Status != 0 {
					status = rpcErr.Status
					msg = rpcErr.Message
				}
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.WriteHeader(status)
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": msg})
				return
			}
			ctx := context.WithValue(r.Context(), ctxKeyServiceClaims, c)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// RouteMiddleware returns an auth.RouteMiddleware usable with auth.RegisterMiddleware and `//lyn:middleware`.
// Verified *Claims are stored in a bounded request-scoped store so both ClaimsFromRequest(r) and
// ClaimsFromContext(ctx) resolve them inside downstream RPC, endpoint, and page handlers.
func RouteMiddleware(secret string, allowedServices ...string) auth.RouteMiddleware {
	return func(_ http.ResponseWriter, r *http.Request) error {
		c, err := VerifyRequest(r, secret, allowedServices...)
		if err != nil {
			ClearRequestClaims(r)
			return err
		}
		reqClaims.put(r, c)
		return nil
	}
}
