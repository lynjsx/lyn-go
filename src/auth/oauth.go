package auth

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
)

// OAuthStateCookie is the name of the stateless HMAC-signed OAuth state/PKCE cookie.
const OAuthStateCookie = "_lyn_oauth_state"

// OAuthProviderDef describes an OAuth 2.0 / OIDC provider's endpoints and defaults.
type OAuthProviderDef struct {
	AuthorizeURL         string
	TokenURL             string
	UserURL              string
	EmailsURL            string
	DefaultScopes        []string
	ExtraAuthorizeParams map[string]string
}

// OAuthConfig holds client credentials and options for a configured OAuth provider.
type OAuthConfig struct {
	Provider     string
	ClientID     string
	ClientSecret string
	RedirectURI  string
	Scopes       []string
	PKCE         bool
}

// OAuthUser is the normalized user profile returned by HandleCallback.
//
// ID is only unique per provider: store and look users up by a provider-prefixed key such as
// "github:123" (see OAuthUser.Key). Only link an OAuth login to an existing local account by
// email when EmailVerified is true.
type OAuthUser struct {
	Provider string `json:"provider"`
	ID       string `json:"id"`
	Email    string `json:"email,omitempty"`
	// EmailVerified is true only when the provider asserts the address was verified
	// (Google/OIDC email_verified, GitHub primary+verified, Discord verified). Microsoft's
	// mail/userPrincipalName are tenant-controlled and are never reported as verified.
	EmailVerified bool           `json:"emailVerified"`
	TenantID      string         `json:"tenantId,omitempty"` // Microsoft Entra tenant (tid), when known
	OID           string         `json:"oid,omitempty"`      // Microsoft object ID (oid), when known
	Name          string         `json:"name,omitempty"`
	AvatarURL     string         `json:"avatarUrl,omitempty"`
	AccessToken   string         `json:"-"`
	RefreshToken  string         `json:"-"`
	Raw           map[string]any `json:"raw,omitempty"`
	// IDTokenClaims holds the (unverified-signature) payload of an OIDC id_token returned directly
	// by the token endpoint over TLS, when present.
	IDTokenClaims map[string]any `json:"-"`
}

// Key returns the provider-prefixed identifier ("github:123") to use as the external account key.
func (u *OAuthUser) Key() string {
	if u == nil {
		return ""
	}
	return u.Provider + ":" + u.ID
}

// OAuthAuthResult holds the generated authorization URL, CSRF state, PKCE verifier, and signed state cookie token.
type OAuthAuthResult struct {
	URL          string
	State        string
	CodeVerifier string
	CookieToken  string
}

// oauthStateType is the `typ` claim of OAuth state cookies.
const oauthStateType = "oauth-state"

// oauthStateMACDomain domain-separates OAuth state MACs from bearer tokens and other HMACs that
// may share the same secret (e.g. APP_KEY).
const oauthStateMACDomain = "lyn-oauth-state.v1."

type oauthStatePayload struct {
	Typ      string `json:"typ"`
	Provider string `json:"p"`
	State    string `json:"s"`
	Verifier string `json:"v"`
	Exp      int64  `json:"exp"`
}

// OAuthManager manages zero-dependency OAuth 2.0 Authorization Code + PKCE (S256) social authentication.
type OAuthManager struct {
	mu             sync.RWMutex
	providers      map[string]OAuthProviderDef
	configs        map[string]OAuthConfig
	stateSecret    []byte
	fallbackSecret []byte
	httpClient     *http.Client
}

// DefaultOAuth is the package-level OAuthManager preloaded with GitHub, Google, Discord, and Microsoft presets.
var DefaultOAuth = NewOAuthManager()

// NewOAuthManager creates an OAuthManager initialized with built-in provider presets.
func NewOAuthManager() *OAuthManager {
	fallback := make([]byte, 32)
	_, _ = rand.Read(fallback)
	return &OAuthManager{
		providers:      builtinOAuthProviders(),
		configs:        make(map[string]OAuthConfig),
		fallbackSecret: fallback,
		httpClient:     &http.Client{Timeout: 10 * time.Second},
	}
}

func builtinOAuthProviders() map[string]OAuthProviderDef {
	return map[string]OAuthProviderDef{
		"github": {
			AuthorizeURL:  "https://github.com/login/oauth/authorize",
			TokenURL:      "https://github.com/login/oauth/access_token",
			UserURL:       "https://api.github.com/user",
			EmailsURL:     "https://api.github.com/user/emails",
			DefaultScopes: []string{"read:user", "user:email"},
		},
		"google": {
			AuthorizeURL:         "https://accounts.google.com/o/oauth2/v2/auth",
			TokenURL:             "https://oauth2.googleapis.com/token",
			UserURL:              "https://openidconnect.googleapis.com/v1/userinfo",
			DefaultScopes:        []string{"openid", "email", "profile"},
			ExtraAuthorizeParams: map[string]string{"access_type": "offline", "prompt": "select_account"},
		},
		"discord": {
			AuthorizeURL:  "https://discord.com/api/oauth2/authorize",
			TokenURL:      "https://discord.com/api/oauth2/token",
			UserURL:       "https://discord.com/api/users/@me",
			DefaultScopes: []string{"identify", "email"},
		},
		"microsoft": {
			AuthorizeURL:  "https://login.microsoftonline.com/common/oauth2/v2.0/authorize",
			TokenURL:      "https://login.microsoftonline.com/common/oauth2/v2.0/token",
			UserURL:       "https://graph.microsoft.com/v1.0/me",
			DefaultScopes: []string{"openid", "profile", "email", "User.Read"},
		},
	}
}

// RegisterProvider registers or overrides an OAuth 2.0 / OIDC provider definition.
func (m *OAuthManager) RegisterProvider(name string, def OAuthProviderDef) error {
	key := strings.ToLower(strings.TrimSpace(name))
	if key == "" || def.AuthorizeURL == "" || def.TokenURL == "" || def.UserURL == "" {
		return errors.New("oauth: provider requires name, AuthorizeURL, TokenURL, and UserURL")
	}
	cp := def
	cp.DefaultScopes = append([]string(nil), def.DefaultScopes...)
	if len(def.ExtraAuthorizeParams) > 0 {
		cp.ExtraAuthorizeParams = make(map[string]string, len(def.ExtraAuthorizeParams))
		for k, v := range def.ExtraAuthorizeParams {
			cp.ExtraAuthorizeParams[k] = v
		}
	}
	m.mu.Lock()
	m.providers[key] = cp
	m.mu.Unlock()
	return nil
}

// Configure sets client credentials for an OAuth provider (built-in or custom).
func (m *OAuthManager) Configure(cfg OAuthConfig) error {
	key := strings.ToLower(strings.TrimSpace(cfg.Provider))
	if cfg.ClientID == "" || cfg.RedirectURI == "" {
		return fmt.Errorf("oauth: configure(%q) requires ClientID and RedirectURI", key)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	def, ok := m.providers[key]
	if !ok {
		return fmt.Errorf("oauth: unknown provider %q", key)
	}
	cp := cfg
	cp.Provider = key
	if len(cfg.Scopes) == 0 {
		cp.Scopes = append([]string(nil), def.DefaultScopes...)
	} else {
		cp.Scopes = append([]string(nil), cfg.Scopes...)
	}
	m.configs[key] = cp
	return nil
}

// SetStateSecret sets the HMAC-SHA256 key used to sign stateless OAuth state cookies.
func (m *OAuthManager) SetStateSecret(secret []byte) {
	m.mu.Lock()
	m.stateSecret = append([]byte(nil), secret...)
	m.mu.Unlock()
}

// SetHTTPClient injects a custom *http.Client (useful for testing or custom timeouts/transports).
func (m *OAuthManager) SetHTTPClient(c *http.Client) {
	m.mu.Lock()
	if c == nil {
		m.httpClient = &http.Client{Timeout: 10 * time.Second}
	} else {
		m.httpClient = c
	}
	m.mu.Unlock()
}

func (m *OAuthManager) lookupLocked(provider string) (string, OAuthConfig, OAuthProviderDef, error) {
	key := strings.ToLower(strings.TrimSpace(provider))
	def, ok := m.providers[key]
	if !ok {
		return "", OAuthConfig{}, OAuthProviderDef{}, fmt.Errorf("oauth: unknown provider %q", key)
	}
	cfg, ok := m.configs[key]
	if !ok {
		return "", OAuthConfig{}, OAuthProviderDef{}, fmt.Errorf("oauth: provider %q is not configured", key)
	}
	return key, cfg, def, nil
}

// ErrWeakStateSecret is returned in production (lyn.IsProduction) when the OAuth state cookie
// would be signed with the per-process fallback secret or a key shorter than 32 bytes.
var ErrWeakStateSecret = errors.New("oauth: configure SetStateSecret or APP_KEY (at least 32 bytes) in production")

func (m *OAuthManager) secretForLocked(cfg OAuthConfig) ([]byte, error) {
	prod := lyn.IsProduction()
	if len(m.stateSecret) > 0 {
		if prod && len(m.stateSecret) < lyn.MinSecretBytes {
			return nil, ErrWeakStateSecret
		}
		return m.stateSecret, nil
	}
	if envKey := os.Getenv("APP_KEY"); envKey != "" {
		if prod && len(envKey) < lyn.MinSecretBytes {
			return nil, ErrWeakStateSecret
		}
		return []byte(envKey), nil
	}
	if cfg.ClientSecret != "" {
		sum := sha256.Sum256([]byte("lyn-oauth:" + cfg.ClientSecret))
		return sum[:], nil
	}
	if prod {
		return nil, ErrWeakStateSecret
	}
	return m.fallbackSecret, nil
}

// Authorization builds the provider authorization URL, cryptographic CSRF state, PKCE S256
// code_verifier/code_challenge, and HMAC-SHA256 signed state cookie token.
func (m *OAuthManager) Authorization(provider string, scopes []string, extra map[string]string) (*OAuthAuthResult, error) {
	m.mu.RLock()
	key, cfg, def, err := m.lookupLocked(provider)
	if err != nil {
		m.mu.RUnlock()
		return nil, err
	}
	key0, secErr := m.secretForLocked(cfg)
	secret := append([]byte(nil), key0...)
	m.mu.RUnlock()
	if secErr != nil {
		return nil, secErr
	}

	state := oauthRandB64(24)
	verifier := oauthRandB64(32)
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	params := url.Values{}
	for k, v := range def.ExtraAuthorizeParams {
		params.Set(k, v)
	}
	params.Set("client_id", cfg.ClientID)
	params.Set("redirect_uri", cfg.RedirectURI)
	params.Set("response_type", "code")
	params.Set("state", state)

	useScopes := scopes
	if len(useScopes) == 0 {
		useScopes = cfg.Scopes
	}
	if len(useScopes) > 0 {
		params.Set("scope", strings.Join(useScopes, " "))
	}
	if cfg.PKCE {
		params.Set("code_challenge", challenge)
		params.Set("code_challenge_method", "S256")
	}
	for k, v := range extra {
		params.Set(k, v)
	}

	sep := "?"
	if strings.Contains(def.AuthorizeURL, "?") {
		sep = "&"
	}
	authURL := def.AuthorizeURL + sep + params.Encode()

	cookieToken := signOAuthState(oauthStatePayload{
		Typ:      oauthStateType,
		Provider: key,
		State:    state,
		Verifier: verifier,
		Exp:      time.Now().Add(10 * time.Minute).Unix(),
	}, secret)

	return &OAuthAuthResult{
		URL:          authURL,
		State:        state,
		CodeVerifier: verifier,
		CookieToken:  cookieToken,
	}, nil
}

// Redirect sets an HttpOnly SameSite=Lax signed state cookie and issues an HTTP 302 redirect to the provider.
func (m *OAuthManager) Redirect(w http.ResponseWriter, r *http.Request, provider string, scopes []string, extra map[string]string) error {
	res, err := m.Authorization(provider, scopes, extra)
	if err != nil {
		return err
	}
	secure := r != nil && (r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https"))
	http.SetCookie(w, &http.Cookie{
		Name:     OAuthStateCookie,
		Value:    res.CookieToken,
		Path:     "/",
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   600,
	})
	w.Header().Set("Cache-Control", "no-store")
	if r != nil {
		http.Redirect(w, r, res.URL, http.StatusFound)
	} else {
		w.Header().Set("Location", lyn.EncodeLocation(res.URL))
		w.WriteHeader(http.StatusFound)
	}
	return nil
}

// HandleCallback verifies the signed state cookie + CSRF state, clears the state cookie,
// exchanges the authorization code + PKCE code_verifier for an access token, fetches the
// user profile (plus GitHub /user/emails fallback if needed), and returns a normalized *OAuthUser.
func (m *OAuthManager) HandleCallback(ctx context.Context, w http.ResponseWriter, r *http.Request, provider string) (*OAuthUser, error) {
	if w != nil {
		defer http.SetCookie(w, &http.Cookie{
			Name:     OAuthStateCookie,
			Value:    "",
			Path:     "/",
			HttpOnly: true,
			SameSite: http.SameSiteLaxMode,
			MaxAge:   -1,
		})
	}
	if r == nil {
		return nil, errors.New("oauth: nil callback request")
	}

	m.mu.RLock()
	key, cfg, def, err := m.lookupLocked(provider)
	if err != nil {
		m.mu.RUnlock()
		return nil, err
	}
	key0, secErr := m.secretForLocked(cfg)
	secret := append([]byte(nil), key0...)
	client := m.httpClient
	m.mu.RUnlock()
	if secErr != nil {
		return nil, secErr
	}

	q := r.URL.Query()
	if errCode := strings.TrimSpace(q.Get("error")); errCode != "" {
		desc := strings.TrimSpace(q.Get("error_description"))
		if desc == "" {
			desc = errCode
		}
		return nil, fmt.Errorf("oauth provider error: %s", desc)
	}

	code := strings.TrimSpace(q.Get("code"))
	state := strings.TrimSpace(q.Get("state"))
	if code == "" || state == "" {
		return nil, errors.New("oauth: callback missing code or state parameter")
	}

	cookie, err := r.Cookie(OAuthStateCookie)
	if err != nil || cookie.Value == "" {
		return nil, errors.New("oauth: missing state cookie")
	}
	payload, ok := verifyOAuthState(cookie.Value, secret)
	if !ok || payload.Provider != key {
		return nil, errors.New("oauth: invalid or expired state cookie")
	}
	if subtle.ConstantTimeCompare([]byte(payload.State), []byte(state)) != 1 {
		return nil, errors.New("oauth: state mismatch (possible CSRF attempt)")
	}

	// Exchange authorization code for access token
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"client_id":     {cfg.ClientID},
		"client_secret": {cfg.ClientSecret},
		"code":          {code},
		"redirect_uri":  {cfg.RedirectURI},
	}
	if cfg.PKCE && payload.Verifier != "" {
		form.Set("code_verifier", payload.Verifier)
	}

	tokenBody, status, err := oauthHTTPDo(ctx, client, http.MethodPost, def.TokenURL, map[string]string{
		"Accept":       "application/json",
		"Content-Type": "application/x-www-form-urlencoded",
		"User-Agent":   "Lyn-OAuth/1.0",
	}, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, fmt.Errorf("oauth token request: %w", err)
	}
	if status < 200 || status >= 300 {
		return nil, fmt.Errorf("oauth token exchange failed (HTTP %d)", status)
	}

	var tokenData map[string]any
	if err := json.Unmarshal(tokenBody, &tokenData); err != nil {
		return nil, fmt.Errorf("oauth token decode: %w", err)
	}
	accessToken, _ := tokenData["access_token"].(string)
	if accessToken == "" {
		return nil, errors.New("oauth: token response missing access_token")
	}
	refreshToken, _ := tokenData["refresh_token"].(string)
	var idClaims map[string]any
	if idTok, _ := tokenData["id_token"].(string); idTok != "" {
		idClaims = decodeJWTPayload(idTok)
	}

	// Fetch normalized user profile
	userHeaders := map[string]string{
		"Authorization": "Bearer " + accessToken,
		"Accept":        "application/json",
		"User-Agent":    "Lyn-OAuth/1.0",
	}
	userBody, userStatus, err := oauthHTTPDo(ctx, client, http.MethodGet, def.UserURL, userHeaders, nil)
	if err != nil {
		return nil, fmt.Errorf("oauth profile request: %w", err)
	}
	if userStatus < 200 || userStatus >= 300 {
		return nil, fmt.Errorf("oauth user profile request failed (HTTP %d)", userStatus)
	}

	var raw map[string]any
	if err := json.Unmarshal(userBody, &raw); err != nil {
		return nil, fmt.Errorf("oauth profile decode: %w", err)
	}

	id := oauthID(userBody)
	if id == "" {
		return nil, errors.New("oauth: provider profile has no user id")
	}
	email, verified := "", false
	switch {
	case key == "github":
		// The public profile email is not proof of ownership: only the primary+verified address counts.
		if def.EmailsURL != "" {
			email = fetchFallbackEmail(ctx, client, def.EmailsURL, userHeaders)
		}
		verified = email != ""
	case key == "microsoft":
		// mail/userPrincipalName are set by the (possibly attacker-controlled) tenant: never verified.
		email = firstNonEmptyString(raw, "mail", "userPrincipalName", "email")
	default:
		email = firstNonEmptyString(raw, "email", "mail", "userPrincipalName")
		verified = email != "" && (truthy(raw["email_verified"]) || (key == "discord" && truthy(raw["verified"])))
		if email == "" && def.EmailsURL != "" {
			email = fetchFallbackEmail(ctx, client, def.EmailsURL, userHeaders)
			verified = email != ""
		}
	}
	name := firstNonEmptyString(raw, "name", "displayName", "global_name", "username", "login")
	avatar := extractOAuthAvatar(key, id, raw)

	out := &OAuthUser{
		Provider:      key,
		ID:            id,
		Email:         email,
		EmailVerified: verified,
		Name:          name,
		AvatarURL:     avatar,
		AccessToken:   accessToken,
		RefreshToken:  refreshToken,
		Raw:           raw,
		IDTokenClaims: idClaims,
	}
	if key == "microsoft" {
		out.OID = firstNonEmptyString(idClaims, "oid")
		if out.OID == "" {
			out.OID = id
		}
		out.TenantID = firstNonEmptyString(idClaims, "tid")
	}
	return out, nil
}

// truthy reports whether a JSON claim is boolean true (or the string "true", as some providers send).
func truthy(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		return strings.EqualFold(x, "true")
	}
	return false
}

// decodeJWTPayload returns the claims of a compact JWS without verifying its signature. Only use it
// for id_tokens received directly from the token endpoint over TLS (OIDC Core 3.1.3.7).
func decodeJWTPayload(tok string) map[string]any {
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return nil
	}
	var claims map[string]any
	if json.Unmarshal(raw, &claims) != nil {
		return nil
	}
	return claims
}

// Package-level wrappers targeting DefaultOAuth.

func RegisterOAuthProvider(name string, def OAuthProviderDef) error {
	return DefaultOAuth.RegisterProvider(name, def)
}

func ConfigureOAuth(cfg OAuthConfig) error {
	return DefaultOAuth.Configure(cfg)
}

func OAuthAuthorization(provider string, scopes []string, extra map[string]string) (*OAuthAuthResult, error) {
	return DefaultOAuth.Authorization(provider, scopes, extra)
}

func OAuthRedirect(w http.ResponseWriter, r *http.Request, provider string, scopes []string, extra map[string]string) error {
	return DefaultOAuth.Redirect(w, r, provider, scopes, extra)
}

func HandleOAuthCallback(ctx context.Context, w http.ResponseWriter, r *http.Request, provider string) (*OAuthUser, error) {
	return DefaultOAuth.HandleCallback(ctx, w, r, provider)
}

func oauthRandB64(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func oauthStateMAC(secret []byte, b64 string) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(oauthStateMACDomain))
	mac.Write([]byte(b64))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func signOAuthState(p oauthStatePayload, secret []byte) string {
	b, _ := json.Marshal(p)
	b64 := base64.RawURLEncoding.EncodeToString(b)
	return b64 + "." + oauthStateMAC(secret, b64)
}

func verifyOAuthState(token string, secret []byte) (*oauthStatePayload, bool) {
	b64, sig, ok := strings.Cut(token, ".")
	if !ok {
		return nil, false
	}
	expected := oauthStateMAC(secret, b64)
	if subtle.ConstantTimeCompare([]byte(sig), []byte(expected)) != 1 {
		return nil, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(b64)
	if err != nil {
		return nil, false
	}
	var p oauthStatePayload
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, false
	}
	if p.Typ != oauthStateType || p.Exp < time.Now().Unix() {
		return nil, false
	}
	return &p, true
}

func oauthHTTPDo(ctx context.Context, client *http.Client, method, targetURL string, headers map[string]string, body io.Reader) ([]byte, int, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	req, err := http.NewRequestWithContext(ctx, method, targetURL, body)
	if err != nil {
		return nil, 0, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	return data, resp.StatusCode, err
}

func fetchFallbackEmail(ctx context.Context, client *http.Client, emailsURL string, headers map[string]string) string {
	body, status, err := oauthHTTPDo(ctx, client, http.MethodGet, emailsURL, headers, nil)
	if err != nil || status < 200 || status >= 300 {
		return ""
	}
	var entries []struct {
		Email    string `json:"email"`
		Primary  bool   `json:"primary"`
		Verified bool   `json:"verified"`
	}
	if err := json.Unmarshal(body, &entries); err != nil {
		return ""
	}
	for _, e := range entries {
		if em := strings.TrimSpace(e.Email); em != "" && e.Primary && e.Verified {
			return em
		}
	}
	return ""
}

// oauthID is the user's id in a provider's profile: the text or number of sub or id, "" when there is none. A
// number keeps all of its digits (a float64 makes two accounts with ids above 2^53 one).
func oauthID(profile []byte) string {
	var ids map[string]any // (a struct would take ID for id)
	d := json.NewDecoder(bytes.NewReader(profile))
	d.UseNumber()
	if d.Decode(&ids) != nil {
		return ""
	}
	for _, id := range []any{ids["sub"], ids["id"]} {
		switch x := id.(type) {
		case string:
			if strings.TrimSpace(x) != "" {
				return x
			}
		case json.Number:
			if _, err := strconv.ParseUint(strings.TrimPrefix(x.String(), "-"), 10, 64); err == nil {
				return x.String()
			}
			if f, err := x.Float64(); err == nil { // 1e3 is 1000
				return strconv.FormatFloat(f, 'f', -1, 64)
			}
		}
	}
	return ""
}

func firstNonEmptyString(raw map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := raw[k].(string); ok {
			if trimmed := strings.TrimSpace(s); trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}

func extractOAuthAvatar(provider, id string, raw map[string]any) string {
	if provider == "discord" && id != "" {
		if av, ok := raw["avatar"].(string); ok && av != "" {
			return fmt.Sprintf("https://cdn.discordapp.com/avatars/%s/%s.png", id, av)
		}
	}
	return firstNonEmptyString(raw, "avatar_url", "picture", "avatar")
}
