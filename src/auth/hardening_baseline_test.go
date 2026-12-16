package auth_test

// Regression tests for the cross-port hardening baseline (reports/hardening-baseline.md).

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
)

// H-03: in production tokens are never signed with the per-process fallback or a short secret.
func TestBaselineTokenSecretRequiredInProduction(t *testing.T) {
	mgr := auth.NewManager(nil)
	u := &auth.User{ID: "u1"}
	if _, err := mgr.IssueToken(u, 0); err != nil {
		t.Fatalf("dev mode must work with the random fallback: %v", err)
	}
	t.Setenv("LYN_ENV", "production")
	if _, err := mgr.IssueToken(u, 0); !errors.Is(err, auth.ErrWeakTokenSecret) {
		t.Fatalf("fallback secret accepted in production: %v", err)
	}
	mgr.TokenSecret = []byte("too-short")
	if _, err := mgr.IssueToken(u, 0); !errors.Is(err, auth.ErrWeakTokenSecret) {
		t.Fatalf("short secret accepted in production: %v", err)
	}
	mgr.TokenSecret = make([]byte, 32)
	_, _ = rand.Read(mgr.TokenSecret)
	tok, err := mgr.IssueToken(u, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.VerifyToken(tok); err != nil {
		t.Fatalf("configured secret rejected: %v", err)
	}

	om := auth.NewOAuthManager()
	if err := om.Configure(auth.OAuthConfig{Provider: "github", ClientID: "cid", RedirectURI: "https://app.test/cb"}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("APP_KEY", "")
	if _, err := om.Authorization("github", nil, nil); !errors.Is(err, auth.ErrWeakStateSecret) {
		t.Fatalf("OAuth state signed with fallback secret in production: %v", err)
	}
	t.Setenv("APP_KEY", strings.Repeat("k", 32))
	if _, err := om.Authorization("github", nil, nil); err != nil {
		t.Fatalf("APP_KEY of 32 bytes refused: %v", err)
	}
}

// H-11: the session cookie is Secure in production even when TLS ends at a proxy.
func TestBaselineSessionCookieSecureInProduction(t *testing.T) {
	store := auth.NewSessionStore()
	rec := httptest.NewRecorder()
	store.Get(rec, httptest.NewRequest(http.MethodGet, "http://app.test/", nil))
	if c := rec.Result().Cookies()[0]; c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode {
		t.Fatalf("dev cookie attributes: %+v", c)
	}
	t.Setenv("APP_ENV", "production")
	rec = httptest.NewRecorder()
	store.Get(rec, httptest.NewRequest(http.MethodGet, "http://app.test/", nil))
	if c := rec.Result().Cookies()[0]; !c.Secure {
		t.Fatalf("production cookie not Secure: %+v", c)
	}
}

// H-13/H-14: importing auth installs auth.Default as the fallback enforcer, and a Manager
// without a RateLimiter still enforces //lyn:ratelimit.
func TestBaselineDefaultEnforcerAndRateLimiterFallback(t *testing.T) {
	rt := lyn.NewRouteTable()
	app := &lyn.App{Routes: rt, Server: lyn.NewServerRegistry(), Components: lyn.NewComponentRegistry(), Contexts: lyn.NewContextRegistry()}
	rt.RegisterPage(lyn.PageRoute{Component: "p.Admin", Pattern: "/admin", Auth: &lyn.AuthMeta{Required: true},
		Render: func(*lyn.RenderContext, map[string]string) lyn.Node { return lyn.Text("admin") }})
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/admin", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("guest reached //lyn:auth page without app.Enforcer: %d", rec.Code)
	}

	mgr := auth.NewManager(nil)
	mgr.RateLimiter = nil
	rl := &lyn.RateLimitMeta{Max: 1, DecaySeconds: 60, Key: fmt.Sprintf("baseline-%p", mgr)}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	if err := mgr.Enforce(httptest.NewRecorder(), req, "x", nil, rl, nil); err != nil {
		t.Fatalf("first hit: %v", err)
	}
	if err := mgr.Enforce(httptest.NewRecorder(), req, "x", nil, rl, nil); err == nil {
		t.Fatal("rate limit silently skipped when Manager.RateLimiter is nil")
	}
}

type rehashProvider struct {
	memProvider
	updated map[string]string
}

func (p *rehashProvider) UpdatePasswordHash(id, h string) error {
	p.updated[id] = h
	return nil
}

// H-15: a successful login re-hashes a password stored with weaker parameters.
func TestBaselineRehashOnLogin(t *testing.T) {
	salt := []byte("0123456789abcdef")
	dk, err := pbkdf2.Key(sha256.New, "pw", salt, 1000, 32)
	if err != nil {
		t.Fatal(err)
	}
	old := fmt.Sprintf("pbkdf2$sha256$%d$%s$%s", 1000, hex.EncodeToString(salt), hex.EncodeToString(dk))
	p := &rehashProvider{memProvider: memProvider{users: map[string]*auth.User{"1": {ID: "1", Email: "a@b.c", PasswordHash: old}}}, updated: map[string]string{}}
	mgr := auth.NewManager(p)
	mgr.Sessions = auth.NewSessionStore()
	if _, err := mgr.Attempt(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", nil), "a@b.c", "pw"); err != nil {
		t.Fatal(err)
	}
	h := p.updated["1"]
	if h == "" || auth.NeedsRehash(h) || !auth.VerifyPassword("pw", h) {
		t.Fatalf("password not re-hashed with current parameters: %q", h)
	}
}
