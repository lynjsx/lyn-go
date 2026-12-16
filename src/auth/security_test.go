package auth_test

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/lyn-framework/lyn-go/lyn"
	"github.com/lyn-framework/lyn-go/src/auth"
)

// Finding 1: an OAuth state cookie signed with the same secret (APP_KEY) must never authenticate.
func TestOAuthStateCookieIsNotABearerToken(t *testing.T) {
	appKey := []byte("shared-app-key")
	mgr := auth.NewManager(nil)
	mgr.Sessions = auth.NewSessionStore()
	mgr.TokenSecret = appKey

	om := auth.NewOAuthManager()
	om.SetStateSecret(appKey)
	if err := om.Configure(auth.OAuthConfig{Provider: "github", ClientID: "cid", RedirectURI: "https://app.test/cb"}); err != nil {
		t.Fatal(err)
	}
	res, err := om.Authorization("github", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.VerifyToken(res.CookieToken); err == nil {
		t.Fatal("OAuth state cookie verified as a bearer token")
	}
	req := httptest.NewRequest(http.MethodPost, "/_lyn/rpc", nil)
	req.Header.Set("Authorization", "Bearer "+res.CookieToken)
	if err := mgr.Enforce(httptest.NewRecorder(), req, "admin.Op", &lyn.AuthMeta{Required: true}, nil, nil); err == nil {
		t.Fatal("Enforce(Required) passed with an OAuth state cookie as bearer token")
	}

	// And the reverse: a bearer token is not accepted as an OAuth state cookie.
	tok, err := mgr.IssueToken(&auth.User{ID: "u1"}, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	cb := httptest.NewRequest(http.MethodGet, "/cb?code=c&state="+url.QueryEscape(res.State), nil)
	cb.AddCookie(&http.Cookie{Name: auth.OAuthStateCookie, Value: tok})
	if _, err := om.HandleCallback(context.Background(), nil, cb, "github"); err == nil || !strings.Contains(err.Error(), "invalid or expired state") {
		t.Fatalf("bearer token accepted as OAuth state: %v", err)
	}

	// Correctly signed (domain-separated) payloads still need typ=access and a non-empty sub.
	for name, claims := range map[string]auth.TokenClaims{
		"missing typ": {Sub: "u1", Exp: time.Now().Add(time.Hour).Unix()},
		"wrong typ":   {Typ: "refresh", Sub: "u1", Exp: time.Now().Add(time.Hour).Unix()},
		"empty sub":   {Typ: auth.TokenTypeAccess, Exp: time.Now().Add(time.Hour).Unix()},
	} {
		b, _ := json.Marshal(claims)
		forged := signRawPayload(appKey, base64.RawURLEncoding.EncodeToString(b))
		if _, err := mgr.VerifyToken(forged); err == nil {
			t.Fatalf("%s: token accepted", name)
		}
	}
	if _, err := mgr.IssueToken(nil, time.Minute); err == nil {
		t.Fatal("expected IssueToken(nil) error")
	}
	if _, err := mgr.IssueToken(&auth.User{}, time.Minute); err == nil {
		t.Fatal("expected IssueToken with empty ID error")
	}
}

type errProvider struct{ memProvider }

func (*errProvider) FindByID(string) (*auth.User, error) { return nil, errors.New("db down") }

// Finding 4: sessions and bearer tokens are re-checked against the Provider on every request.
func TestProviderRecheckForSessionsAndBearerTokens(t *testing.T) {
	prov := &memProvider{users: map[string]*auth.User{"u1": {ID: "u1", Email: "a@x", Role: "admin"}}}
	mgr := auth.NewManager(prov)
	mgr.Sessions = auth.NewSessionStore()

	rec := httptest.NewRecorder()
	mgr.Login(rec, httptest.NewRequest(http.MethodPost, "/login", nil), prov.users["u1"])
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(rec.Result().Cookies()[0])
	tok, _ := mgr.IssueToken(prov.users["u1"], time.Hour)
	bearer := httptest.NewRequest(http.MethodGet, "/", nil)
	bearer.Header.Set("Authorization", "Bearer "+tok)

	// Demotion takes effect immediately (no cached role in the session).
	prov.users["u1"] = &auth.User{ID: "u1", Email: "a@x", Role: "member"}
	if u := mgr.User(req); u == nil || u.Role != "member" {
		t.Fatalf("expected demoted session user, got %+v", u)
	}
	if mgr.Can(mgr.User(bearer), "admin") {
		t.Fatal("bearer token kept the stale admin role")
	}

	// Deletion: neither the session nor the bearer token authenticates any more.
	delete(prov.users, "u1")
	if u := mgr.User(req); u != nil {
		t.Fatalf("deleted session user still resolved: %+v", u)
	}
	if u := mgr.User(bearer); u != nil {
		t.Fatalf("deleted bearer user fell back to token claims: %+v", u)
	}

	// Provider errors fail closed.
	errMgr := auth.NewManager(&errProvider{})
	errMgr.Sessions = mgr.Sessions
	errMgr.TokenSecret = mgr.TokenSecret
	if errMgr.User(req) != nil || errMgr.User(bearer) != nil {
		t.Fatal("provider error must not authenticate")
	}

	// Legacy session with only the cached user object is re-resolved by its ID.
	prov.users["u2"] = &auth.User{ID: "u2", Role: "fresh"}
	sess := mgr.Sessions.Get(nil, req)
	sess.Delete("auth_user_id")
	sess.Set("auth_user", &auth.User{ID: "u2", Role: "stale"})
	if u := mgr.User(req); u == nil || u.Role != "fresh" {
		t.Fatalf("expected legacy session re-resolved by ID, got %+v", u)
	}
}

type failingRevocations struct{}

func (failingRevocations) RevokeUser(string, time.Time) error { return errors.New("down") }
func (failingRevocations) RevokedAt(string) (time.Time, error) {
	return time.Time{}, errors.New("down")
}

func TestRevokeUserTokensInvalidatesTokensAndSessions(t *testing.T) {
	u := &auth.User{ID: "u1", Role: "admin"}
	prov := &memProvider{users: map[string]*auth.User{"u1": u}}
	mgr := auth.NewManager(prov)
	mgr.Sessions = auth.NewSessionStore()

	tok, _ := mgr.IssueToken(u, time.Hour)
	rec := httptest.NewRecorder()
	mgr.Login(rec, httptest.NewRequest(http.MethodPost, "/login", nil), u)
	sessReq := httptest.NewRequest(http.MethodGet, "/", nil)
	sessReq.AddCookie(rec.Result().Cookies()[0])
	if mgr.User(sessReq) == nil {
		t.Fatal("expected logged-in session")
	}
	time.Sleep(2 * time.Millisecond)
	if err := mgr.RevokeUserTokens("u1"); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.VerifyToken(tok); err == nil || !strings.Contains(err.Error(), "revoked") {
		t.Fatalf("expected revoked token, got %v", err)
	}
	if u := mgr.User(sessReq); u != nil {
		t.Fatalf("session logged in before revocation still valid: %+v", u)
	}
	time.Sleep(2 * time.Millisecond)
	fresh, _ := mgr.IssueToken(u, time.Hour)
	if _, err := mgr.VerifyToken(fresh); err != nil {
		t.Fatalf("token issued after revocation must be valid: %v", err)
	}
	rec2 := httptest.NewRecorder()
	mgr.Login(rec2, httptest.NewRequest(http.MethodPost, "/login", nil), u)
	req2 := httptest.NewRequest(http.MethodGet, "/", nil)
	req2.AddCookie(rec2.Result().Cookies()[0])
	if mgr.User(req2) == nil {
		t.Fatal("fresh login after revocation must work")
	}
	// JSON round-tripped auth_at (float64) is understood.
	mgr.Sessions.Lookup(req2).Set("auth_at", float64(time.Now().UnixMilli()))
	if mgr.User(req2) == nil {
		t.Fatal("float64 auth_at must be accepted")
	}

	if err := mgr.RevokeUserTokens(""); err == nil {
		t.Fatal("expected error for empty user id")
	}
	mgr.Revocations = failingRevocations{}
	if _, err := mgr.VerifyToken(fresh); err == nil {
		t.Fatal("revocation store errors must fail closed")
	}
	if err := mgr.RevokeUserTokens("u1"); err == nil {
		t.Fatal("expected store error")
	}
	mgr.Revocations = nil
	if _, err := mgr.VerifyToken(fresh); err != nil {
		t.Fatalf("nil store disables revocation checks: %v", err)
	}
	if err := mgr.RevokeUserTokens("u1"); err == nil {
		t.Fatal("expected error without a store")
	}
}

// Finding 16: global (dev) impersonation never applies to requests that carry a bearer token.
func TestGlobalImpersonationIgnoredForBearerRequests(t *testing.T) {
	mgr := auth.NewManager(nil)
	mgr.Sessions = auth.NewSessionStore()
	mgr.Impersonate(&auth.User{ID: "root", Role: "superadmin"})
	defer mgr.StopImpersonating()

	anon := httptest.NewRequest(http.MethodGet, "/", nil)
	if u := mgr.User(anon); u == nil || u.ID != "root" {
		t.Fatalf("expected dev impersonation for cookie requests, got %+v", u)
	}
	bad := httptest.NewRequest(http.MethodGet, "/", nil)
	bad.Header.Set("Authorization", "Bearer garbage.sig")
	if u := mgr.User(bad); u != nil {
		t.Fatalf("impersonation leaked into a bearer request: %+v", u)
	}
	tok, _ := mgr.IssueToken(&auth.User{ID: "api", Role: "client"}, time.Minute)
	good := httptest.NewRequest(http.MethodGet, "/", nil)
	good.Header.Set("Authorization", "bearer "+tok)
	if u := mgr.User(good); u == nil || u.ID != "api" {
		t.Fatalf("expected the token's own user, got %+v", u)
	}
}

func TestIdentitySourceTrustedUpstreamUser(t *testing.T) {
	mgr := auth.NewManager(nil)
	mgr.Sessions = auth.NewSessionStore()
	asserted := &auth.User{ID: "u9", Role: "admin"}
	var assert bool
	var who *auth.User
	mgr.IdentitySource = func(r *http.Request) (*auth.User, bool) { return who, assert }

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	if mgr.User(req) != nil {
		t.Fatal("no assertion -> anonymous")
	}
	assert, who = true, asserted
	if u := mgr.User(req); u != asserted {
		t.Fatalf("expected asserted user without provider, got %+v", u)
	}
	assert, who = true, nil
	if mgr.User(req) != nil {
		t.Fatal("asserted anonymous -> nil")
	}
	// With a Provider the asserted identity is re-resolved (deleted -> nil, role from DB).
	prov := &memProvider{users: map[string]*auth.User{"u9": {ID: "u9", Role: "member"}}}
	mgr.Provider = prov
	assert, who = true, asserted
	if u := mgr.User(req); u == nil || u.Role != "member" {
		t.Fatalf("expected provider-refreshed user, got %+v", u)
	}
	delete(prov.users, "u9")
	if mgr.User(req) != nil {
		t.Fatal("deleted asserted user must not authenticate")
	}

	// Process-wide source (used by src/service on split workers).
	other := auth.NewManager(nil)
	other.Sessions = auth.NewSessionStore()
	auth.SetIdentitySource(func(r *http.Request) (*auth.User, bool) { return &auth.User{ID: "g1"}, true })
	defer auth.SetIdentitySource(nil)
	if u := other.User(req); u == nil || u.ID != "g1" {
		t.Fatalf("expected global identity source, got %+v", u)
	}
}

// Finding 15: PBKDF2 cost, DoS cap and rehash helper.
func TestPBKDF2IterationsCapAndNeedsRehash(t *testing.T) {
	h, err := auth.HashPassword("pw")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h, "pbkdf2$sha256$600000$") {
		t.Fatalf("expected 600k iterations, got %s", h)
	}
	if auth.NeedsRehash(h) {
		t.Fatal("fresh hash must not need rehash")
	}
	legacy := "pbkdf2$sha256$210000$00112233445566778899aabbccddeeff$" + strings.Repeat("ab", 32)
	if !auth.NeedsRehash(legacy) || !auth.NeedsRehash("garbage") {
		t.Fatal("legacy/malformed hashes need rehash")
	}
	if !auth.NeedsRehash("pbkdf2$sha256$600000$0011$" + strings.Repeat("ab", 16)) {
		t.Fatal("non-default key length needs rehash")
	}
	start := time.Now()
	for _, evil := range []string{
		"pbkdf2$sha256$2000000000$0011$aabb",
		"pbkdf2$sha256$10000001$0011$aabb",
		"pbkdf2$sha256$1000$0011$" + strings.Repeat("ab", 65),
		"pbkdf2$sha256$1000$" + strings.Repeat("ab", 65) + "$aabb",
	} {
		if auth.VerifyPassword("pw", evil) {
			t.Fatalf("accepted %s", evil)
		}
	}
	if time.Since(start) > time.Second {
		t.Fatal("absurd iteration counts must be rejected without computing them")
	}
}

func TestCORSNeverReflectsArbitraryOriginsWithCredentials(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusTeapot) })
	serve := func(h http.Handler, method string, hdr map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/api", nil)
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// Explicit origin + credentials works; Vary: Origin is always present.
	h := auth.CORS(auth.CORSOptions{AllowOrigins: []string{"https://app.test"}, AllowCredentials: true, MaxAge: 600})(next)
	ok := serve(h, http.MethodGet, map[string]string{"Origin": "https://app.test"})
	if ok.Header().Get("Access-Control-Allow-Origin") != "https://app.test" || ok.Header().Get("Access-Control-Allow-Credentials") != "true" {
		t.Fatalf("explicit origin with credentials failed: %+v", ok.Header())
	}
	evil := serve(h, http.MethodGet, map[string]string{"Origin": "https://evil.example"})
	if evil.Header().Get("Access-Control-Allow-Origin") != "" || evil.Header().Get("Access-Control-Allow-Credentials") != "" {
		t.Fatalf("evil origin got CORS headers: %+v", evil.Header())
	}
	for _, rec := range []*httptest.ResponseRecorder{ok, evil, serve(h, http.MethodGet, nil)} {
		if !strings.Contains(strings.Join(rec.Header().Values("Vary"), ","), "Origin") {
			t.Fatalf("missing Vary: Origin: %+v", rec.Header())
		}
	}

	// A plain OPTIONS (no Access-Control-Request-Method) reaches the handler.
	if rec := serve(h, http.MethodOptions, map[string]string{"Origin": "https://app.test"}); rec.Code != http.StatusTeapot {
		t.Fatalf("non-preflight OPTIONS was short-circuited: %d", rec.Code)
	}
	pre := serve(h, http.MethodOptions, map[string]string{"Origin": "https://app.test", "Access-Control-Request-Method": "PUT"})
	if pre.Code != http.StatusNoContent || pre.Header().Get("Access-Control-Max-Age") != "600" || pre.Header().Get("Access-Control-Allow-Methods") == "" {
		t.Fatalf("unexpected preflight: %d %+v", pre.Code, pre.Header())
	}

	// AllowOriginFunc is the explicit opt-in for dynamic credentialed origins.
	hf := auth.CORS(auth.CORSOptions{AllowOriginFunc: func(o string) bool { return strings.HasSuffix(o, ".tenant.test") }, AllowCredentials: true})(next)
	dyn := serve(hf, http.MethodGet, map[string]string{"Origin": "https://a.tenant.test"})
	if dyn.Header().Get("Access-Control-Allow-Origin") != "https://a.tenant.test" || dyn.Header().Get("Access-Control-Allow-Credentials") != "true" {
		t.Fatalf("AllowOriginFunc origin rejected: %+v", dyn.Header())
	}
	if rec := serve(hf, http.MethodGet, map[string]string{"Origin": "https://evil.example"}); rec.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("AllowOriginFunc must not allow evil: %+v", rec.Header())
	}
}

func TestSecurityHeadersCSPAndHSTS(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})
	plain := httptest.NewRecorder()
	auth.SecurityHeaders()(next).ServeHTTP(plain, httptest.NewRequest(http.MethodGet, "/", nil))
	if plain.Header().Get("Content-Security-Policy") != auth.DefaultCSP || plain.Header().Get("Strict-Transport-Security") != "" {
		t.Fatalf("unexpected plain-HTTP headers: %+v", plain.Header())
	}
	tlsReq := httptest.NewRequest(http.MethodGet, "/", nil)
	tlsReq.TLS = &tls.ConnectionState{}
	secure := httptest.NewRecorder()
	auth.SecurityHeaders()(next).ServeHTTP(secure, tlsReq)
	if secure.Header().Get("Strict-Transport-Security") != auth.DefaultHSTS {
		t.Fatalf("expected HSTS on HTTPS: %+v", secure.Header())
	}
	proxied := httptest.NewRequest(http.MethodGet, "/", nil)
	proxied.Header.Set("X-Forwarded-Proto", "https")
	custom := httptest.NewRecorder()
	auth.SecurityHeaders(auth.SecurityOptions{CSP: "default-src 'self'", HSTS: "max-age=60"})(next).ServeHTTP(custom, proxied)
	if custom.Header().Get("Content-Security-Policy") != "default-src 'self'" || custom.Header().Get("Strict-Transport-Security") != "max-age=60" {
		t.Fatalf("overrides ignored: %+v", custom.Header())
	}
	off := httptest.NewRecorder()
	auth.SecurityHeaders(auth.SecurityOptions{DisableCSP: true, DisableHSTS: true})(next).ServeHTTP(off, tlsReq)
	if off.Header().Get("Content-Security-Policy") != "" || off.Header().Get("Strict-Transport-Security") != "" {
		t.Fatalf("disable flags ignored: %+v", off.Header())
	}
}

// Finding 10: session cookie Secure attribute defaults to auto-detection.
func TestSessionCookieSecureAuto(t *testing.T) {
	cookieOf := func(rec *httptest.ResponseRecorder) *http.Cookie {
		cs := rec.Result().Cookies()
		if len(cs) == 0 {
			t.Fatal("no cookie written")
		}
		return cs[len(cs)-1]
	}
	store := auth.NewSessionStore()

	rec := httptest.NewRecorder()
	store.Get(rec, httptest.NewRequest(http.MethodGet, "http://app.test/", nil))
	if cookieOf(rec).Secure {
		t.Fatal("plain HTTP must not set Secure in auto mode")
	}
	tlsReq := httptest.NewRequest(http.MethodGet, "https://app.test/", nil)
	tlsReq.TLS = &tls.ConnectionState{}
	rec = httptest.NewRecorder()
	sess := store.Get(rec, tlsReq)
	if !cookieOf(rec).Secure {
		t.Fatal("HTTPS must set Secure in auto mode")
	}
	// Regenerate/Destroy without a request reuse the session's scheme.
	rec = httptest.NewRecorder()
	store.Regenerate(rec, sess)
	if !cookieOf(rec).Secure {
		t.Fatal("Regenerate lost Secure")
	}
	rec = httptest.NewRecorder()
	store.Destroy(rec, sess)
	if !cookieOf(rec).Secure {
		t.Fatal("Destroy lost Secure")
	}
	xfp := httptest.NewRequest(http.MethodGet, "/", nil)
	xfp.Header.Set("X-Forwarded-Proto", "https, http")
	rec = httptest.NewRecorder()
	mgr := auth.NewManager(nil)
	mgr.Sessions = store
	mgr.Login(rec, xfp, &auth.User{ID: "u"})
	if !cookieOf(rec).Secure {
		t.Fatal("Login behind TLS proxy must set Secure")
	}

	store.SecureMode = auth.SecureNever
	rec = httptest.NewRecorder()
	store.Get(rec, tlsReq)
	if cookieOf(rec).Secure {
		t.Fatal("SecureNever must not set Secure")
	}
	store.SecureMode = auth.SecureAlways
	rec = httptest.NewRecorder()
	store.Get(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if !cookieOf(rec).Secure {
		t.Fatal("SecureAlways must set Secure")
	}
}

// Finding 9: X-Forwarded-For is only honoured behind configured trusted proxies.
func TestClientIPTrustedProxies(t *testing.T) {
	defer func() { _ = auth.SetTrustedProxies() }()
	req := func(remote string, xff ...string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = remote
		for _, v := range xff {
			r.Header.Add("X-Forwarded-For", v)
		}
		return r
	}
	if got := auth.ClientIP(req("10.0.0.1:5000", "6.6.6.6")); got != "10.0.0.1" {
		t.Fatalf("XFF honoured without trusted proxies: %s", got)
	}
	if err := auth.SetTrustedProxies("10.0.0.0/8", " 127.0.0.1 ", ""); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		r    *http.Request
		want string
	}{
		{req("10.0.0.1:5000", "6.6.6.6, 1.2.3.4", "10.0.0.2"), "1.2.3.4"}, // right-most untrusted hop
		{req("127.0.0.1:1", "10.1.1.1, 10.2.2.2"), "10.1.1.1"},            // all trusted -> left-most
		{req("10.0.0.1:5000", "1.2.3.4, not-an-ip"), "10.0.0.1"},          // garbage stops the walk
		{req("10.0.0.1:5000"), "10.0.0.1"},                                // no header
		{req("203.0.113.9:80", "1.2.3.4"), "203.0.113.9"},                 // untrusted peer
		{req("[::ffff:10.0.0.5]:80", "198.51.100.7"), "198.51.100.7"},     // IPv4-mapped peer
	}
	for i, c := range cases {
		if got := auth.ClientIP(c.r); got != c.want {
			t.Errorf("case %d: got %s want %s", i, got, c.want)
		}
	}
	for _, bad := range []string{"10.0.0.0/99", "not-an-ip"} {
		if err := auth.SetTrustedProxies(bad); err == nil {
			t.Fatalf("expected error for %q", bad)
		}
	}
}

func TestOAuthEmailVerificationPerProvider(t *testing.T) {
	var profile, tokenResp string
	idp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			_, _ = w.Write([]byte(tokenResp))
		case "/me":
			_, _ = w.Write([]byte(profile))
		}
	}))
	defer idp.Close()
	om := auth.NewOAuthManager()
	om.SetStateSecret([]byte("s"))
	om.SetHTTPClient(idp.Client())
	for _, p := range []string{"google", "microsoft", "discord", "custom"} {
		if err := om.RegisterProvider(p, auth.OAuthProviderDef{AuthorizeURL: idp.URL + "/a", TokenURL: idp.URL + "/token", UserURL: idp.URL + "/me"}); err != nil {
			t.Fatal(err)
		}
		if err := om.Configure(auth.OAuthConfig{Provider: p, ClientID: "c", RedirectURI: "https://app.test/cb"}); err != nil {
			t.Fatal(err)
		}
	}
	login := func(provider string) (*auth.OAuthUser, error) {
		res, _ := om.Authorization(provider, nil, nil)
		r := httptest.NewRequest(http.MethodGet, "/cb?code=c&state="+url.QueryEscape(res.State), nil)
		r.AddCookie(&http.Cookie{Name: auth.OAuthStateCookie, Value: res.CookieToken})
		return om.HandleCallback(context.Background(), nil, r, provider)
	}
	jwt := func(claims map[string]any) string {
		b, _ := json.Marshal(claims)
		return "e30." + base64.RawURLEncoding.EncodeToString(b) + ".sig"
	}

	tokenResp = `{"access_token":"t"}`
	for _, c := range []struct {
		provider, profile string
		verified          bool
	}{
		{"google", `{"sub":"g1","email":"a@g.test","email_verified":true}`, true},
		{"google", `{"sub":"g1","email":"a@g.test","email_verified":"true"}`, true},
		{"google", `{"sub":"g1","email":"a@g.test","email_verified":false}`, false},
		{"google", `{"sub":"g1","email":"a@g.test"}`, false},
		{"discord", `{"id":"d1","email":"a@d.test","verified":true}`, true},
		{"discord", `{"id":"d1","email":"a@d.test","verified":false}`, false},
		{"custom", `{"id":"c1","email":"a@c.test","verified":true}`, false},
	} {
		profile = c.profile
		u, err := login(c.provider)
		if err != nil || u.Email == "" || u.EmailVerified != c.verified {
			t.Fatalf("%s %s: got %+v %v", c.provider, c.profile, u, err)
		}
	}

	// Microsoft: tenant-controlled mail/UPN is never verified; oid/tid exposed from the id_token.
	tokenResp = `{"access_token":"t","id_token":"` + jwt(map[string]any{"oid": "oid-1", "tid": "tenant-1"}) + `"}`
	profile = `{"id":"graph-id","mail":"ceo@victim.test","userPrincipalName":"x@evil.onmicrosoft.com","email_verified":true}`
	u, err := login("microsoft")
	if err != nil || u.Email != "ceo@victim.test" || u.EmailVerified || u.OID != "oid-1" || u.TenantID != "tenant-1" || u.Key() != "microsoft:graph-id" {
		t.Fatalf("unexpected Microsoft user: %+v %v", u, err)
	}
	tokenResp = `{"access_token":"t","id_token":"not-a-jwt"}`
	if u, err := login("microsoft"); err != nil || u.OID != "graph-id" || u.TenantID != "" {
		t.Fatalf("expected Graph id fallback for oid: %+v %v", u, err)
	}
	for _, bad := range []string{"a.!!!.c", "a." + base64.RawURLEncoding.EncodeToString([]byte("[1]")) + ".c"} {
		tokenResp = `{"access_token":"t","id_token":"` + bad + `"}`
		if u, err := login("microsoft"); err != nil || u.IDTokenClaims != nil {
			t.Fatalf("bad id_token must be ignored: %+v %v", u, err)
		}
	}

	// A profile without an id is rejected (no "" account key collisions).
	tokenResp = `{"access_token":"t"}`
	profile = `{"email":"a@g.test","email_verified":true}`
	if _, err := login("google"); err == nil {
		t.Fatal("expected error for profile without id")
	}
	var nilUser *auth.OAuthUser
	if nilUser.Key() != "" {
		t.Fatal("nil Key")
	}
}

func TestSessionWithoutProviderAndLegacyRevocation(t *testing.T) {
	mgr := auth.NewManager(nil)
	mgr.Sessions = auth.NewSessionStore()
	u := &auth.User{ID: "np", Role: "admin"}
	rec := httptest.NewRecorder()
	mgr.Login(rec, httptest.NewRequest(http.MethodPost, "/login", nil), u)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(rec.Result().Cookies()[0])
	if got := mgr.User(req); got != u {
		t.Fatalf("expected cached session user without provider, got %+v", got)
	}
	sess := mgr.Sessions.Lookup(req)
	sess.Delete("auth_user")
	if got := mgr.User(req); got != nil {
		t.Fatalf("no provider and no cached user -> nil, got %+v", got)
	}
	sess.Set("auth_user", u)
	// Sessions without (or with a garbled) login timestamp are treated as pre-revocation.
	time.Sleep(2 * time.Millisecond)
	_ = mgr.RevokeUserTokens("np")
	for _, at := range []any{nil, "garbage"} {
		if at == nil {
			sess.Delete("auth_at")
		} else {
			sess.Set("auth_at", at)
		}
		if got := mgr.User(req); got != nil {
			t.Fatalf("legacy session (auth_at=%v) survived revocation: %+v", at, got)
		}
	}
}

func TestClientIPNonIPRemoteAddrWithTrustedProxies(t *testing.T) {
	defer func() { _ = auth.SetTrustedProxies() }()
	_ = auth.SetTrustedProxies("10.0.0.0/8")
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = "@unix-socket"
	r.Header.Set("X-Forwarded-For", "1.2.3.4")
	if got := auth.ClientIP(r); got != "@unix-socket" {
		t.Fatalf("non-IP peer must not be trusted, got %s", got)
	}
}

func TestOAuthCustomProviderEmailsFallbackIsVerifiedOnly(t *testing.T) {
	emails := `[{"email":"x@c.test","primary":true,"verified":true}]`
	idp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			_, _ = w.Write([]byte(`{"access_token":"t"}`))
		case "/me":
			_, _ = w.Write([]byte(`{"id":"c1"}`))
		case "/emails":
			_, _ = w.Write([]byte(emails))
		}
	}))
	defer idp.Close()
	om := auth.NewOAuthManager()
	om.SetHTTPClient(idp.Client())
	_ = om.RegisterProvider("acme", auth.OAuthProviderDef{AuthorizeURL: idp.URL + "/a", TokenURL: idp.URL + "/token", UserURL: idp.URL + "/me", EmailsURL: idp.URL + "/emails"})
	_ = om.Configure(auth.OAuthConfig{Provider: "acme", ClientID: "c", ClientSecret: "s", RedirectURI: "https://app.test/cb"})
	login := func() *auth.OAuthUser {
		res, _ := om.Authorization("acme", nil, nil)
		r := httptest.NewRequest(http.MethodGet, "/cb?code=c&state="+url.QueryEscape(res.State), nil)
		r.AddCookie(&http.Cookie{Name: auth.OAuthStateCookie, Value: res.CookieToken})
		u, err := om.HandleCallback(context.Background(), nil, r, "acme")
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	if u := login(); u.Email != "x@c.test" || !u.EmailVerified {
		t.Fatalf("expected verified fallback email, got %+v", u)
	}
	emails = `[{"email":"x@c.test","primary":true,"verified":false}]`
	if u := login(); u.Email != "" || u.EmailVerified {
		t.Fatalf("unverified fallback email must be dropped, got %+v", u)
	}
}
