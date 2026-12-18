package auth

import (
	"bytes"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
)

// User represents an authenticated principal.
type User struct {
	ID           string         `json:"id"`
	Email        string         `json:"email"`
	Name         string         `json:"name"`
	Role         string         `json:"role,omitempty"`
	PasswordHash string         `json:"-"`
	Abilities    []string       `json:"abilities,omitempty"`
	Extra        map[string]any `json:"extra,omitempty"`
}

// UserProvider resolves users by email/ID and lists users (used by Attempt and Lyn Studio Impersonation).
//
// When a Provider is configured, Manager.User re-resolves the session or bearer-token user by ID on
// every request, so deleted or demoted users lose access immediately. FindByID must return
// (nil, nil) for an unknown ID; any error is treated as "not authenticated" (fail closed).
type UserProvider interface {
	FindByEmail(email string) (*User, error)
	FindByID(id string) (*User, error)
	ListUsers() ([]*User, error)
}

// GateFunc authorizes an ability for a user.
type GateFunc func(u *User) bool

// IdentitySource resolves an identity asserted by a trusted upstream (for example the verified
// end-user claim inside a service-mesh token on a split-service worker). It returns ok=false when
// the request carries no such assertion, in which case the normal bearer/session chain runs.
type IdentitySource func(r *http.Request) (u *User, ok bool)

var (
	identityMu         sync.RWMutex
	defaultIdentitySrc IdentitySource
)

// SetIdentitySource installs a process-wide IdentitySource consulted by every Manager whose own
// IdentitySource field is nil (src/service installs one on isolated split-service workers).
// Pass nil to remove it.
func SetIdentitySource(src IdentitySource) {
	identityMu.Lock()
	defaultIdentitySrc = src
	identityMu.Unlock()
}

// Manager handles authentication, password hashing, stateless HMAC tokens, gates, impersonation,
// and implements lyn.PolicyEnforcer.
type Manager struct {
	mu          sync.RWMutex
	Provider    UserProvider
	Sessions    *SessionStore
	RateLimiter *RateLimiter
	TokenSecret []byte
	// TokenAudience names this app or API in the tokens IssueToken makes ("aud"). VerifyToken then refuses tokens
	// made for another one that shares TokenSecret, and those made before it was set.
	TokenAudience string
	// Revocations stores per-user "not before" cut-offs used by RevokeUserTokens. Defaults to an
	// in-memory store; plug a persistent implementation in for multi-process deployments.
	Revocations RevocationStore
	// IdentitySource overrides the process-wide source installed with SetIdentitySource.
	IdentitySource IdentitySource
	gates          map[string]GateFunc
	impersonated   *User  // Dev-only global impersonation override (legacy Lyn Studio API)
	fallbackSecret []byte // random per-process TokenSecret set by NewManager (refused in production)
}

// ErrWeakTokenSecret is returned by IssueToken/VerifyToken in production (lyn.IsProduction)
// when TokenSecret was never configured or is shorter than lyn.MinSecretBytes.
var ErrWeakTokenSecret = errors.New("auth: TokenSecret must be configured with at least 32 random bytes in production (e.g. from APP_KEY)")

// PasswordRehasher is optionally implemented by a UserProvider. After a successful Attempt whose
// stored hash NeedsRehash, the Manager calls UpdatePasswordHash with a fresh HashPassword result.
type PasswordRehasher interface {
	UpdatePasswordHash(userID, newHash string) error
}

// tokenKey returns the bearer-token signing key, refusing the per-process fallback or a short
// key in production.
func (m *Manager) tokenKey() ([]byte, error) {
	key := m.TokenSecret
	if lyn.IsProduction() && (len(key) < lyn.MinSecretBytes || (len(m.fallbackSecret) > 0 && bytes.Equal(key, m.fallbackSecret))) {
		return nil, ErrWeakTokenSecret
	}
	if len(key) == 0 {
		return nil, ErrWeakTokenSecret
	}
	return key, nil
}

func init() {
	// //lyn:auth, //lyn:ratelimit and //lyn:middleware are enforced by auth.Default whenever an
	// App or ServerRegistry has no explicit Enforcer (they never silently pass).
	lyn.SetDefaultPolicyEnforcer(Default)
}

// Default is the package-level Auth Manager.
var Default = NewManager(nil)

// NewManager creates an auth Manager with a random fallback secret (override TokenSecret in production).
func NewManager(provider UserProvider) *Manager {
	secret := make([]byte, 32)
	_, _ = rand.Read(secret)
	return &Manager{
		Provider:       provider,
		Sessions:       DefaultSessions,
		RateLimiter:    DefaultRateLimiter,
		TokenSecret:    secret,
		Revocations:    NewMemoryRevocationStore(),
		gates:          make(map[string]GateFunc),
		fallbackSecret: append([]byte(nil), secret...),
	}
}

// -----------------------------------------------------------------------------
// Password hashing (PBKDF2-SHA256 using Go stdlib crypto/pbkdf2, constant-time compare)

const (
	// PBKDF2Iterations is the iteration count used for new hashes (OWASP 2023 recommendation).
	PBKDF2Iterations = 600_000
	// MaxPBKDF2Iterations caps the iteration count accepted by VerifyPassword so a stored or
	// attacker-supplied hash cannot turn a login into a CPU denial of service.
	MaxPBKDF2Iterations = 10_000_000
	minPBKDF2Iterations = 1000
	pbkdf2KeyLen        = 32
	maxPBKDF2KeyLen     = 64
	maxPBKDF2SaltLen    = 64
)

var (
	dummyOnce sync.Once
	dummyHash string
)

func getDummyHash() string {
	dummyOnce.Do(func() {
		dummyHash, _ = HashPassword("lyn-constant-time-dummy-password")
	})
	return dummyHash
}

// HashPassword hashes a plaintext password using PBKDF2-SHA256 (600k iterations) with a random 16-byte salt.
func HashPassword(plain string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	dk, err := pbkdf2.Key(sha256.New, plain, salt, PBKDF2Iterations, pbkdf2KeyLen)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("pbkdf2$sha256$%d$%s$%s", PBKDF2Iterations, hex.EncodeToString(salt), hex.EncodeToString(dk)), nil
}

type parsedHash struct {
	iter     int
	salt     []byte
	expected []byte
}

func parsePasswordHash(encoded string) (*parsedHash, bool) {
	parts := strings.Split(encoded, "$")
	if len(parts) != 5 || parts[0] != "pbkdf2" || parts[1] != "sha256" {
		return nil, false
	}
	iter, err := strconv.Atoi(parts[2])
	if err != nil || iter < minPBKDF2Iterations || iter > MaxPBKDF2Iterations {
		return nil, false
	}
	salt, err := hex.DecodeString(parts[3])
	if err != nil || len(salt) > maxPBKDF2SaltLen {
		return nil, false
	}
	expected, err := hex.DecodeString(parts[4])
	if err != nil || len(expected) == 0 || len(expected) > maxPBKDF2KeyLen {
		return nil, false
	}
	return &parsedHash{iter: iter, salt: salt, expected: expected}, true
}

// VerifyPassword verifies a plaintext password against a PBKDF2 hash in constant time.
// Hashes with fewer than 1000 or more than MaxPBKDF2Iterations iterations are rejected.
func VerifyPassword(plain, encoded string) bool {
	h, ok := parsePasswordHash(encoded)
	if !ok {
		return false
	}
	dk, err := pbkdf2.Key(sha256.New, plain, h.salt, h.iter, len(h.expected))
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(dk, h.expected) == 1
}

// NeedsRehash reports whether encoded should be re-hashed with HashPassword after a successful
// login (malformed, weaker than the current iteration count, or a non-default key length).
func NeedsRehash(encoded string) bool {
	h, ok := parsePasswordHash(encoded)
	if !ok {
		return true
	}
	return h.iter < PBKDF2Iterations || len(h.expected) != pbkdf2KeyLen
}

// -----------------------------------------------------------------------------
// Token revocation

// RevocationStore persists per-user token/session cut-offs. Tokens issued (and sessions logged
// in) strictly before RevokedAt(userID) are rejected.
type RevocationStore interface {
	RevokeUser(userID string, at time.Time) error
	RevokedAt(userID string) (time.Time, error)
}

// MemoryRevocationStore is the default in-process RevocationStore.
type MemoryRevocationStore struct {
	mu sync.RWMutex
	m  map[string]time.Time
}

// NewMemoryRevocationStore creates an empty in-memory RevocationStore.
func NewMemoryRevocationStore() *MemoryRevocationStore {
	return &MemoryRevocationStore{m: make(map[string]time.Time)}
}

// RevokeUser records at as userID's cut-off.
func (s *MemoryRevocationStore) RevokeUser(userID string, at time.Time) error {
	s.mu.Lock()
	s.m[userID] = at
	s.mu.Unlock()
	return nil
}

// RevokedAt returns userID's cut-off (zero time when never revoked).
func (s *MemoryRevocationStore) RevokedAt(userID string) (time.Time, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.m[userID], nil
}

// RevokeUserTokens invalidates every bearer token issued to, and every session logged in by,
// userID before now (call it on password change, "log out everywhere", or account suspension).
func (m *Manager) RevokeUserTokens(userID string) error {
	if userID == "" {
		return errors.New("auth: RevokeUserTokens requires a user ID")
	}
	store := m.Revocations
	if store == nil {
		return errors.New("auth: no RevocationStore configured")
	}
	return store.RevokeUser(userID, time.Now())
}

// Revoked reports whether a credential issued to userID at issuedAt was cut off by RevokeUserTokens.
func (m *Manager) Revoked(userID string, issuedAt time.Time) bool {
	return m.revoked(userID, issuedAt.UnixMilli())
}

// revoked reports whether a credential for userID issued at issuedAtMs (Unix milliseconds) is
// past its cut-off. Store errors fail closed.
func (m *Manager) revoked(userID string, issuedAtMs int64) bool {
	store := m.Revocations
	if store == nil {
		return false
	}
	at, err := store.RevokedAt(userID)
	if err != nil {
		return true
	}
	if at.IsZero() {
		return false
	}
	return issuedAtMs < at.UnixMilli()
}

// -----------------------------------------------------------------------------
// Session & Stateless Token Auth

// Attempt verifies credentials (running a constant-time dummy verify if user not found) and logs in.
func (m *Manager) Attempt(w http.ResponseWriter, r *http.Request, email, password string) (*User, error) {
	if m.Provider == nil {
		return nil, errors.New("auth provider not configured")
	}
	u, err := m.Provider.FindByEmail(email)
	if err != nil || u == nil {
		// Constant-time dummy check to prevent user-enumeration timing leaks
		_ = VerifyPassword(password, getDummyHash())
		return nil, lyn.NewRpcError("Invalid credentials", http.StatusUnauthorized)
	}
	if _, ok := parsePasswordHash(u.PasswordHash); !ok {
		// No usable password (an OAuth-only account, say): spend the same time as for a wrong one.
		_ = VerifyPassword(password, getDummyHash())
		return nil, lyn.NewRpcError("Invalid credentials", http.StatusUnauthorized)
	}
	if !VerifyPassword(password, u.PasswordHash) {
		return nil, lyn.NewRpcError("Invalid credentials", http.StatusUnauthorized)
	}
	if NeedsRehash(u.PasswordHash) {
		if rh, ok := m.Provider.(PasswordRehasher); ok {
			if h, err := HashPassword(password); err == nil {
				if err := rh.UpdatePasswordHash(u.ID, h); err == nil {
					u.PasswordHash = h
				}
			}
		}
	}
	m.Login(w, r, u)
	return u, nil
}

const (
	sessKeyUser      = "auth_user"
	sessKeyUserID    = "auth_user_id"
	sessKeyAuthAt    = "auth_at"
	sessKeyImpUser   = "impersonated_user"
	sessKeyImpUserID = "impersonated_user_id"
)

// Login binds user u to the HTTP session and rotates the session ID (emitting a single Set-Cookie).
// An anonymous visitor's session values are kept; values left by a different user, and any
// impersonation, are dropped.
func (m *Manager) Login(w http.ResponseWriter, r *http.Request, u *User) {
	sess := m.Sessions.Get(nil, r)
	if prev := sessionString(sess, sessKeyUserID); prev != "" && prev != u.ID {
		sess.clear()
	}
	sess.Delete(sessKeyImpUser)
	sess.Delete(sessKeyImpUserID)
	m.Sessions.regenerate(w, r, sess)
	sess.Set(sessKeyUserID, u.ID)
	sess.Set(sessKeyUser, u)
	sess.Set(sessKeyAuthAt, time.Now().UnixMilli())
}

// Logout destroys the current session without allocating a new session for anonymous requests.
// Stateless bearer tokens stay valid until they expire; call RevokeUserTokens to kill them too.
func (m *Manager) Logout(w http.ResponseWriter, r *http.Request) {
	sess := m.Sessions.Lookup(r)
	m.Sessions.Destroy(w, sess)
}

func bearerToken(r *http.Request) string {
	if r == nil {
		return ""
	}
	authz := r.Header.Get("Authorization")
	if len(authz) > 7 && strings.EqualFold(authz[:7], "Bearer ") {
		return strings.TrimSpace(authz[7:])
	}
	return ""
}

func (m *Manager) identitySource() IdentitySource {
	if m.IdentitySource != nil {
		return m.IdentitySource
	}
	identityMu.RLock()
	defer identityMu.RUnlock()
	return defaultIdentitySrc
}

// User resolves the currently authenticated user, in order: dev global impersonation (ignored for
// requests carrying a bearer token) -> trusted IdentitySource -> Bearer token -> per-session
// impersonation -> session user. With a Provider configured, users are re-loaded by ID on every
// request so deletions and role changes take effect immediately.
func (m *Manager) User(r *http.Request) *User {
	tok := bearerToken(r)
	if tok == "" {
		if imp := m.ImpersonatedUser(); imp != nil {
			return imp
		}
	}
	if r == nil {
		return nil
	}
	if src := m.identitySource(); src != nil {
		if u, ok := src(r); ok {
			if u == nil || u.ID == "" {
				return nil
			}
			return m.refresh(u)
		}
	}
	if tok != "" {
		if claims, err := m.VerifyToken(tok); err == nil {
			if m.Provider != nil {
				// A valid token for a user that no longer exists authenticates nobody.
				return m.findByID(claims.Sub)
			}
			return &User{ID: claims.Sub, Email: claims.Email, Role: claims.Role, Abilities: claims.Abilities}
		}
	}
	sess := m.Sessions.Lookup(r)
	if sess == nil {
		return nil
	}
	if loginID := sessionString(sess, sessKeyUserID); loginID != "" {
		authAt, _ := sessionInt64(sess, sessKeyAuthAt)
		if m.revoked(loginID, authAt) {
			return nil
		}
		if m.Provider != nil && sessionString(sess, sessKeyImpUserID) != "" && m.findByID(loginID) == nil {
			// The account that started the impersonation is gone, and the impersonation with it.
			return nil
		}
	}
	if u := m.resolveSessionUser(sess, sessKeyImpUser, sessKeyImpUserID); u != nil {
		return u
	}
	return m.resolveSessionUser(sess, sessKeyUser, sessKeyUserID)
}

// refresh re-loads u from the Provider (when configured) so cached/asserted roles cannot outlive
// a demotion or deletion.
func (m *Manager) refresh(u *User) *User {
	if m.Provider == nil {
		return u
	}
	return m.findByID(u.ID)
}

func (m *Manager) findByID(id string) *User {
	if id == "" || m.Provider == nil {
		return nil
	}
	u, err := m.Provider.FindByID(id)
	if err != nil || u == nil {
		return nil
	}
	return u
}

func sessionString(sess *Session, key string) string {
	v, _ := sess.GetValue(key)
	s, _ := v.(string)
	return s
}

func sessionInt64(sess *Session, key string) (int64, bool) {
	v, ok := sess.GetValue(key)
	if !ok {
		return 0, false
	}
	switch x := v.(type) {
	case int64:
		return x, true
	case float64: // persistent stores that round-trip through JSON
		return int64(x), true
	}
	return 0, false
}

func (m *Manager) resolveSessionUser(sess *Session, userKey, idKey string) *User {
	if m.Provider != nil {
		id := sessionString(sess, idKey)
		if id == "" {
			if v, ok := sess.GetValue(userKey); ok {
				if u, ok := v.(*User); ok && u != nil {
					id = u.ID
				}
			}
		}
		return m.findByID(id)
	}
	if v, ok := sess.GetValue(userKey); ok {
		if u, ok := v.(*User); ok && u != nil {
			return u
		}
	}
	return nil
}

// DefineGate registers a named authorization gate (used by `//lyn:auth <ability>`).
func (m *Manager) DefineGate(ability string, fn GateFunc) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.gates[ability] = fn
}

// Can checks whether user u has the given ability.
func (m *Manager) Can(u *User, ability string) bool {
	if u == nil {
		return false
	}
	if ability == "" {
		return true
	}
	m.mu.RLock()
	fn, ok := m.gates[ability]
	m.mu.RUnlock()
	if ok {
		return fn(u)
	}
	if u.Role == ability {
		return true
	}
	for _, a := range u.Abilities {
		if a == ability || a == "*" {
			return true
		}
	}
	return DefaultPermissions.Allowed(ability, u)
}

// Impersonate sets a process-wide impersonated user.
//
// Deprecated: DEV-ONLY. It affects every cookie/anonymous request handled by m (but never requests
// carrying a bearer token), and is ignored in production (lyn.IsProduction). Use
// ImpersonateSession, which only affects the caller's session.
func (m *Manager) Impersonate(u *User) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.impersonated = u
}

// StopImpersonating clears dev impersonation.
func (m *Manager) StopImpersonating() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.impersonated = nil
}

// ImpersonatedUser returns the active impersonated user, if any (always nil in production).
func (m *Manager) ImpersonatedUser() *User {
	if lyn.IsProduction() {
		return nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.impersonated
}

// ImpersonateSession binds a per-session impersonated user to the caller's HTTP session
// without affecting other concurrent sessions.
func (m *Manager) ImpersonateSession(w http.ResponseWriter, r *http.Request, u *User) {
	if u == nil {
		m.StopImpersonatingSession(w, r)
		return
	}
	sess := m.Sessions.Get(w, r)
	sess.Set(sessKeyImpUser, u)
	sess.Set(sessKeyImpUserID, u.ID)
}

// StopImpersonatingSession clears any per-session impersonation override on r's session.
func (m *Manager) StopImpersonatingSession(_ http.ResponseWriter, r *http.Request) {
	if sess := m.Sessions.Lookup(r); sess != nil {
		sess.Delete(sessKeyImpUser)
		sess.Delete(sessKeyImpUserID)
	}
}

// TokenTypeAccess is the `typ` claim of bearer tokens issued by IssueToken.
const TokenTypeAccess = "access"

// TokenLeeway is how far the clocks of the servers that issue and check tokens may be apart: a token is
// accepted this long after it expires, and when it was issued this far in the future.
const TokenLeeway = 30 * time.Second

// tokenMACDomain domain-separates bearer-token MACs from every other HMAC computed with the same
// key (OAuth state cookies, service tokens, signed URLs...).
const tokenMACDomain = "lyn-auth-token.v1."

// TokenClaims is the payload of a stateless HMAC-SHA256 bearer token.
type TokenClaims struct {
	Typ       string   `json:"typ"`
	Aud       string   `json:"aud,omitempty"` // the app or API the token is for
	Sub       string   `json:"sub"`
	Email     string   `json:"email,omitempty"`
	Role      string   `json:"role,omitempty"`
	Abilities []string `json:"abilities,omitempty"`
	IssuedAt  int64    `json:"iat"` // Unix milliseconds (compared against RevokeUserTokens cut-offs)
	Exp       int64    `json:"exp"` // Unix seconds
}

func macToken(secret []byte, domain, payload string) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(domain))
	mac.Write([]byte(payload))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// IssueToken creates a signed stateless HMAC-SHA256 bearer token valid for ttl (<= 0 means 24 hours), for
// m.TokenAudience.
func (m *Manager) IssueToken(u *User, ttl time.Duration) (string, error) {
	return m.IssueTokenFor(u, ttl, TokenTypeAccess, m.TokenAudience)
}

// IssueTokenFor creates a token of another type (typ, e.g. "download") or for another app or API (aud; "" for
// none). Only VerifyTokenFor with the same typ and aud accepts it, so it doesn't sign anybody in.
func (m *Manager) IssueTokenFor(u *User, ttl time.Duration, typ, aud string) (string, error) {
	if typ == "" {
		return "", errors.New("auth: a token needs a type")
	}
	if u == nil || u.ID == "" {
		return "", errors.New("auth: IssueToken requires a user with a non-empty ID")
	}
	if ttl <= 0 {
		ttl = 24 * time.Hour
	}
	now := time.Now()
	claims := TokenClaims{
		Typ:       typ,
		Aud:       aud,
		Sub:       u.ID,
		Email:     u.Email,
		Role:      u.Role,
		Abilities: u.Abilities,
		IssuedAt:  now.UnixMilli(),
		Exp:       now.Add(ttl).Unix(),
	}
	b, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	key, err := m.tokenKey()
	if err != nil {
		return "", err
	}
	payload := base64.RawURLEncoding.EncodeToString(b)
	return payload + "." + macToken(key, tokenMACDomain, payload), nil
}

// VerifyToken validates signature, type, audience, subject, expiry and revocation of a token issued by IssueToken.
func (m *Manager) VerifyToken(token string) (*TokenClaims, error) {
	return m.VerifyTokenFor(token, TokenTypeAccess, m.TokenAudience)
}

// VerifyTokenFor validates a token issued by IssueTokenFor with the same typ and aud. A token that names an
// audience is refused when aud is "".
func (m *Manager) VerifyTokenFor(token, typ, aud string) (*TokenClaims, error) {
	payload, sig, ok := strings.Cut(token, ".")
	if !ok {
		return nil, errors.New("malformed token")
	}
	key, err := m.tokenKey()
	if err != nil {
		return nil, err
	}
	expected := macToken(key, tokenMACDomain, payload)
	if subtle.ConstantTimeCompare([]byte(sig), []byte(expected)) != 1 {
		return nil, errors.New("invalid token signature")
	}
	raw, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return nil, err
	}
	var claims TokenClaims
	if err := json.Unmarshal(raw, &claims); err != nil {
		return nil, err
	}
	if typ == "" || claims.Typ != typ {
		return nil, errors.New("invalid token type")
	}
	if claims.Aud != aud {
		return nil, errors.New("token is for another audience")
	}
	if claims.Sub == "" {
		return nil, errors.New("token has no subject")
	}
	now := time.Now()
	if now.Add(-TokenLeeway).Unix() > claims.Exp {
		return nil, errors.New("token expired")
	}
	if claims.IssuedAt > now.Add(TokenLeeway).UnixMilli() {
		return nil, errors.New("token issued in the future")
	}
	if m.revoked(claims.Sub, claims.IssuedAt) {
		return nil, errors.New("token revoked")
	}
	return &claims, nil
}

// Enforce implements lyn.PolicyEnforcer (RateLimit -> Auth -> Named Middleware).
func (m *Manager) Enforce(w http.ResponseWriter, r *http.Request, name string, authMeta *lyn.AuthMeta, rl *lyn.RateLimitMeta, mw []string) error {
	if rl != nil {
		limiter := m.RateLimiter
		if limiter == nil {
			// A declared //lyn:ratelimit never becomes a silent no-op.
			limiter = DefaultRateLimiter
		}
		key := rl.Key
		if key == "" {
			key = name + ":" + ClientNetwork(r)
		}
		if err := limiter.Hit(w, key, rl.Max, rl.DecaySeconds); err != nil {
			return err
		}
	}
	if authMeta != nil && authMeta.Required {
		u := m.User(r)
		if u == nil {
			return lyn.NewRpcError("Authentication required", http.StatusUnauthorized)
		}
		if authMeta.Ability != "" && !m.Can(u, authMeta.Ability) {
			return lyn.NewRpcError(fmt.Sprintf("Missing required ability %q", authMeta.Ability), http.StatusForbidden)
		}
	}
	for _, mwName := range mw {
		mwMu.RLock()
		fn, ok := namedMiddlewares[mwName]
		mwMu.RUnlock()
		if !ok {
			return lyn.NewRpcError(fmt.Sprintf("Unknown middleware %q", mwName), http.StatusInternalServerError)
		}
		if err := fn(w, r); err != nil {
			return err
		}
	}
	return nil
}
