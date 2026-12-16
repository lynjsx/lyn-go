# `src/auth`

```go
import "github.com/lyn-framework/lyn-go/src/auth"
```

Session + stateless HMAC-SHA256 bearer authentication, PBKDF2-SHA256 password hashing, OAuth 2.0 Authorization Code + PKCE (S256) social login, authorization gates, CSRF tokens, per-session and dev impersonation, rate limiting, named route middleware, CORS, and security headers.

## Key Types & Globals

```go
var Default = NewManager(nil)
var DefaultRateLimiter = NewRateLimiter()
var DefaultSessions = NewSessionStore()
var DefaultOAuth = NewOAuthManager()

const OAuthStateCookie = "_lyn_oauth_state"

type User struct {
    ID           string         `json:"id"`
    Email        string         `json:"email"`
    Name         string         `json:"name"`
    Role         string         `json:"role,omitempty"`
    PasswordHash string         `json:"-"`
    Abilities    []string       `json:"abilities,omitempty"`
    Extra        map[string]any `json:"extra,omitempty"`
}

type UserProvider interface {
    FindByEmail(email string) (*User, error)
    FindByID(id string) (*User, error)
    ListUsers() ([]*User, error)
}

type GateFunc func(u *User) bool
type RouteMiddleware func(w http.ResponseWriter, r *http.Request) error

type CORSOptions struct {
    AllowOrigins     []string               // exact origins; "*" = any origin WITHOUT credentials
    AllowOriginFunc  func(origin string) bool // explicit opt-in for dynamic (credentialed) origins
    AllowMethods     []string
    AllowHeaders     []string
    AllowCredentials bool
    MaxAge           int // preflight cache seconds
}

type SecurityOptions struct {
    CSP         string // default DefaultCSP = "base-uri 'self'; object-src 'none'; frame-ancestors 'self'"
    DisableCSP  bool
    HSTS        string // default DefaultHSTS = "max-age=31536000" (HTTPS requests only)
    DisableHSTS bool
}

type IdentitySource func(r *http.Request) (u *User, ok bool)

type RevocationStore interface {
    RevokeUser(userID string, at time.Time) error
    RevokedAt(userID string) (time.Time, error)
}
```

## API

```go
// Passwords & middleware
func HashPassword(plain string) (string, error) // PBKDF2-SHA256, 600k iterations
func VerifyPassword(plain, encoded string) bool // rejects < 1000 or > 10M iterations
func NeedsRehash(encoded string) bool           // true for legacy (e.g. 210k) or malformed hashes
func RegisterMiddleware(name string, fn RouteMiddleware)
func NamedMiddlewares() []string
func CORS(opts CORSOptions) lyn.Middleware
func SecurityHeaders(opts ...SecurityOptions) lyn.Middleware
func ClientIP(r *http.Request) string
func SetTrustedProxies(cidrs ...string) error  // opt-in X-Forwarded-For support
func SetIdentitySource(src IdentitySource)     // process-wide trusted upstream identity (split workers)

// Manager (implements lyn.PolicyEnforcer)
func NewManager(provider UserProvider) *Manager
func (m *Manager) Attempt(w http.ResponseWriter, r *http.Request, email, password string) (*User, error)
func (m *Manager) Login(w http.ResponseWriter, r *http.Request, u *User)
func (m *Manager) Logout(w http.ResponseWriter, r *http.Request)
func (m *Manager) User(r *http.Request) *User
func (m *Manager) IssueToken(u *User, ttl time.Duration) (string, error)
func (m *Manager) VerifyToken(token string) (*TokenClaims, error)
func (m *Manager) RevokeUserTokens(userID string) error // kill tokens + sessions issued before now
func (m *Manager) DefineGate(ability string, fn GateFunc)
func (m *Manager) Can(u *User, ability string) bool
func (m *Manager) Impersonate(u *User)
func (m *Manager) StopImpersonating()
func (m *Manager) ImpersonatedUser() *User
func (m *Manager) ImpersonateSession(w http.ResponseWriter, r *http.Request, u *User)
func (m *Manager) StopImpersonatingSession(w http.ResponseWriter, r *http.Request)
func (m *Manager) Enforce(w http.ResponseWriter, r *http.Request, name string, authMeta *lyn.AuthMeta, rl *lyn.RateLimitMeta, mw []string) error

// Sessions & Rate Limiter
func NewSessionStore() *SessionStore
func (s *SessionStore) Lookup(r *http.Request) *Session // read-only; returns nil without allocating
func (s *SessionStore) Get(w http.ResponseWriter, r *http.Request) *Session
func (s *SessionStore) Regenerate(w http.ResponseWriter, sess *Session)
func (s *SessionStore) Destroy(w http.ResponseWriter, sess *Session)
func (s *SessionStore) PruneExpired() int
func (sess *Session) Set(k string, v any)
func (sess *Session) GetValue(k string) (any, bool)
func (sess *Session) Delete(k string)
func (sess *Session) Flash(key string, val any)
func (sess *Session) PullFlash(key string) (any, bool)
func (sess *Session) VerifyCSRF(token string) bool
func (rl *RateLimiter) Hit(w http.ResponseWriter, key string, max int, decaySeconds int) error
func (rl *RateLimiter) Len() int
```

## Security model

- **Bearer tokens** are `base64url(claims).HMAC-SHA256(key, "lyn-auth-token.v1." + payload)` with a
  `typ: "access"` claim, a non-empty `sub`, `iat` (Unix ms) and `exp`. Every HMAC in Lyn is
  domain-separated, so an OAuth state cookie, service token or signed URL signed with the same
  `APP_KEY` can never be replayed as a login token.
- **Provider re-checks.** With `Manager.Provider` set, `User(r)` re-loads the session or token user by
  ID on every request: deleted users are logged out and role changes apply immediately. A valid
  token whose user no longer exists authenticates nobody. Provider errors fail closed.
- **Revocation.** `RevokeUserTokens(id)` records a cut-off in `Manager.Revocations` (in-memory by
  default; implement `RevocationStore` on your database/Redis for multi-process apps). Tokens and
  session logins older than the cut-off are rejected. `Logout` only destroys the current session:
  call `RevokeUserTokens` on password change or "log out everywhere".
- **Impersonation.** `Impersonate` / `StopImpersonating` are a deprecated, DEV-ONLY global override
  and are ignored for any request carrying a bearer token. Use `ImpersonateSession`.
- **Session cookie** is `HttpOnly; SameSite=Lax` and `Secure` automatically when the request is HTTPS
  (`r.TLS` or `X-Forwarded-Proto: https`). Force it with `SessionStore.Secure = true` /
  `SecureMode = auth.SecureAlways`, or opt out with `SecureMode = auth.SecureNever`.
- **CORS** never reflects arbitrary origins with credentials: `"*"` is sent without
  `Access-Control-Allow-Credentials`. Always sends `Vary: Origin`; only real preflights
  (`OPTIONS` + `Access-Control-Request-Method`) are short-circuited with 204.
- **Rate limiter** sweeps expired windows (amortised) and caps tracked keys (`MaxKeys`, default
  100 000). `ClientIP` ignores `X-Forwarded-For` unless the peer is in `SetTrustedProxies(...)`; then
  it returns the right-most hop that is not a trusted proxy.
- **Split-service workers**: `service.BootFromEnv` installs `service.ForwardedUserFromRequest` as the
  identity source, so `//lyn:auth` works on workers with the end user forwarded by the gateway.

> **Concurrency & Session Safety:** session pruning is amortised (only when the store doubled or a minute passed). `SessionStore.Lookup(r)` inspects existing sessions without allocating memory for anonymous requests, `Login` rotates the session ID in a single `Set-Cookie`, `Session.Set` / `GetValue` / `Delete` are mutex-protected, and `ImpersonateSession` / `StopImpersonatingSession` isolate impersonation per HTTP session (whereas `Impersonate` / `StopImpersonating` are global dev-only overrides for Lyn Studio).

## OAuth 2.0 PKCE (S256)

Zero-dependency OAuth 2.0 / OIDC login using cryptographic CSRF `state`, PKCE S256 (`code_verifier` + `code_challenge`), and an `HttpOnly` `SameSite=Lax` HMAC-SHA256 signed state cookie (`_lyn_oauth_state`).

Built-in provider presets: `"github"`, `"google"`, `"discord"`, `"microsoft"`.

```go
type OAuthProviderDef struct {
    AuthorizeURL         string
    TokenURL             string
    UserURL              string
    EmailsURL            string
    DefaultScopes        []string
    ExtraAuthorizeParams map[string]string
}

type OAuthConfig struct {
    Provider     string
    ClientID     string
    ClientSecret string
    RedirectURI  string
    Scopes       []string
    PKCE         bool
}

type OAuthUser struct {
    Provider      string         `json:"provider"`
    ID            string         `json:"id"`              // unique per provider only
    Email         string         `json:"email,omitempty"`
    EmailVerified bool           `json:"emailVerified"`
    TenantID      string         `json:"tenantId,omitempty"` // Microsoft tid
    OID           string         `json:"oid,omitempty"`      // Microsoft oid
    Name          string         `json:"name,omitempty"`
    AvatarURL    string         `json:"avatarUrl,omitempty"`
    AccessToken  string         `json:"-"`
    RefreshToken string         `json:"-"`
    Raw          map[string]any `json:"raw,omitempty"`
    IDTokenClaims map[string]any `json:"-"`
}
func (u *OAuthUser) Key() string // "github:123"

type OAuthAuthResult struct {
    URL          string
    State        string
    CodeVerifier string
    CookieToken  string
}

// Package-level helpers (delegate to DefaultOAuth)
func NewOAuthManager() *OAuthManager
func RegisterOAuthProvider(name string, def OAuthProviderDef) error
func ConfigureOAuth(cfg OAuthConfig) error
func OAuthAuthorization(provider string, scopes []string, extra map[string]string) (*OAuthAuthResult, error)
func OAuthRedirect(w http.ResponseWriter, r *http.Request, provider string, scopes []string, extra map[string]string) error
func HandleOAuthCallback(ctx context.Context, w http.ResponseWriter, r *http.Request, provider string) (*OAuthUser, error)

// OAuthManager methods
func (m *OAuthManager) RegisterProvider(name string, def OAuthProviderDef) error
func (m *OAuthManager) Configure(cfg OAuthConfig) error
func (m *OAuthManager) SetStateSecret(secret []byte)
func (m *OAuthManager) SetHTTPClient(c *http.Client)
func (m *OAuthManager) Authorization(provider string, scopes []string, extra map[string]string) (*OAuthAuthResult, error)
func (m *OAuthManager) Redirect(w http.ResponseWriter, r *http.Request, provider string, scopes []string, extra map[string]string) error
func (m *OAuthManager) HandleCallback(ctx context.Context, w http.ResponseWriter, r *http.Request, provider string) (*OAuthUser, error)
```

## Example

```go
// Wire auth, CORS, and policy enforcement onto lyn.App
auth.Default.Provider = myUserProvider
auth.Default.TokenSecret = []byte(config.Env("APP_KEY"))
auth.Default.DefineGate("admin", func(u *auth.User) bool { return u.Role == "admin" })
app.Enforcer = auth.Default

app.Use(auth.SecurityHeaders(), auth.CORS(auth.CORSOptions{
    AllowOrigins:     []string{"https://app.example.com"},
    AllowMethods:     []string{"GET", "POST", "PUT", "DELETE", "OPTIONS"},
    AllowHeaders:     []string{"Content-Type", "Authorization", "X-Lyn-Rpc", "X-CSRF-TOKEN"},
    AllowCredentials: true,
}))

// Configure GitHub OAuth 2.0 with PKCE S256
_ = auth.ConfigureOAuth(auth.OAuthConfig{
    Provider:     "github",
    ClientID:     config.Env("GITHUB_CLIENT_ID"),
    ClientSecret: config.Env("GITHUB_CLIENT_SECRET"),
    RedirectURI:  "https://app.example.com/auth/github/callback",
    PKCE:         true,
})

// In /auth/github redirect handler:
//   _ = auth.OAuthRedirect(w, r, "github", nil, nil)
// In /auth/github/callback handler:
//   oauthUser, err := auth.HandleOAuthCallback(r.Context(), w, r, "github")
```

### Linking OAuth logins to accounts

Provider user IDs are only unique **within** a provider: always store and look up the external
account by the provider-prefixed key `oauthUser.Key()` (e.g. `"github:123"`, `"google:1098…"`), never by
the bare `ID`. Only use the email to find or link an existing local account when
`oauthUser.EmailVerified` is true:

| Provider  | `Email` / `EmailVerified`                                                          |
|-----------|-------------------------------------------------------------------------------------|
| Google    | `email`, verified iff `email_verified` is true                                      |
| GitHub    | only the primary **and** verified address from `/user/emails` (otherwise empty)    |
| Discord   | `email`, verified iff `verified` is true                                            |
| Microsoft | `mail` / `userPrincipalName`, **never** verified (tenant-controlled); use `TenantID` + `OID` |
| Custom    | `email`, verified iff `email_verified` is true (or primary+verified from `EmailsURL`) |

```go
u, err := auth.HandleOAuthCallback(r.Context(), w, r, "github")
if err != nil { /* 400 */ }
acct := users.FindByExternalKey(u.Key())
if acct == nil && u.EmailVerified {
    acct = users.FindByEmail(u.Email) // safe to link
}
```

## Upgrade notes (feedback #3 security fixes)

- Bearer tokens issued before this release no longer verify (new domain-separated MAC + `typ`).
  Users must log in again / clients must fetch new tokens. OAuth state cookies in flight (10 min) are
  invalidated too.
- `Impersonate` (global) no longer applies to bearer-token requests.
- With a Provider, session users are re-loaded on every request (one `FindByID` per request).
- The session cookie now gets `Secure` automatically on HTTPS.
- New hashes use 600k PBKDF2 iterations; old hashes still verify. Re-hash on login:
  `if auth.NeedsRehash(u.PasswordHash) { h, _ := auth.HashPassword(pw); save(h) }`.
- `SecurityHeaders()` now adds a baseline CSP and (on HTTPS) HSTS; override via `SecurityOptions`.
- `CORS` with `"*"` + `AllowCredentials` no longer reflects the origin; list origins or use `AllowOriginFunc`.
- GitHub/Microsoft OAuth emails: GitHub returns an empty email unless primary+verified; check `EmailVerified`.
