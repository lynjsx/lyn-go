package auth_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lyn-framework/lyn-go/lyn"
	"github.com/lyn-framework/lyn-go/src/auth"
)

type memProvider struct {
	users map[string]*auth.User
	err   error
}

func (m *memProvider) FindByEmail(email string) (*auth.User, error) {
	if m.err != nil {
		return nil, m.err
	}
	for _, u := range m.users {
		if u.Email == email {
			return u, nil
		}
	}
	return nil, nil
}
func (m *memProvider) FindByID(id string) (*auth.User, error) {
	if m.err != nil {
		return nil, m.err
	}
	return m.users[id], nil
}
func (m *memProvider) ListUsers() ([]*auth.User, error) {
	var out []*auth.User
	for _, u := range m.users {
		out = append(out, u)
	}
	return out, nil
}

func signRawPayload(secret []byte, payload string) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte("lyn-auth-token.v1." + payload))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return payload + "." + sig
}

func TestPasswordHashAndVerifyEdgeCases(t *testing.T) {
	hash, err := auth.HashPassword("hunter2!")
	if err != nil {
		t.Fatal(err)
	}
	if !auth.VerifyPassword("hunter2!", hash) {
		t.Fatal("expected valid password to verify")
	}
	if auth.VerifyPassword("wrong", hash) {
		t.Fatal("expected wrong password to fail")
	}

	malformed := []string{
		"",
		"not-a-hash",
		"argon2$sha256$210000$aabb$ccdd",
		"pbkdf2$sha512$210000$aabb$ccdd",
		"pbkdf2$sha256$notanumber$aabb$ccdd",
		"pbkdf2$sha256$500$aabb$ccdd",  // iter < 1000
		"pbkdf2$sha256$1000$zzzz$ccdd", // invalid hex salt
		"pbkdf2$sha256$1000$aabb$zzzz", // invalid hex expected
		"pbkdf2$sha256$1000$aabb$",     // zero-length expected key -> pbkdf2.Key error
	}
	for _, bad := range malformed {
		if auth.VerifyPassword("hunter2!", bad) {
			t.Fatalf("expected malformed hash %q to fail verification", bad)
		}
	}
}

func TestSessionStoreLifecycleFlashAndCSRF(t *testing.T) {
	store := auth.NewSessionStore()
	store.Secure = true

	// Create new session and write cookie
	req1 := httptest.NewRequest(http.MethodGet, "/", nil)
	rec1 := httptest.NewRecorder()
	s1 := store.Get(rec1, req1)
	if s1.ID == "" || s1.CSRF == "" {
		t.Fatalf("expected non-empty session ID and CSRF: %+v", s1)
	}
	cookies := rec1.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != store.CookieName || !cookies[0].HttpOnly || !cookies[0].Secure {
		t.Fatalf("unexpected session cookie: %+v", cookies)
	}

	// Reload existing session via cookie
	req2 := httptest.NewRequest(http.MethodGet, "/", nil)
	req2.AddCookie(cookies[0])
	s2 := store.Get(httptest.NewRecorder(), req2)
	if s2.ID != s1.ID {
		t.Fatalf("expected existing session %q, got %q", s1.ID, s2.ID)
	}

	// CSRF verification
	var nilSess *auth.Session
	if nilSess.VerifyCSRF("tok") {
		t.Fatal("nil session VerifyCSRF must be false")
	}
	if s2.VerifyCSRF("") || s2.VerifyCSRF("wrong") || !s2.VerifyCSRF(s2.CSRF) {
		t.Fatal("CSRF verification mismatch")
	}

	// Flash & PullFlash (FlashNext and FlashNow)
	s2.Flash("notice", "saved")
	if v, ok := s2.PullFlash("notice"); !ok || v != "saved" {
		t.Fatalf("expected flashed notice='saved', got %v %v", v, ok)
	}
	if _, ok := s2.PullFlash("notice"); ok {
		t.Fatal("expected flash to be consumed on first pull")
	}
	s2.FlashNow["alert"] = "urgent"
	if v, ok := s2.PullFlash("alert"); !ok || v != "urgent" {
		t.Fatalf("expected FlashNow alert='urgent', got %v %v", v, ok)
	}
	if _, ok := s2.PullFlash("missing"); ok {
		t.Fatal("expected missing flash to return false")
	}

	// Regenerate rotates ID & CSRF
	oldID := s2.ID
	oldCSRF := s2.CSRF
	recRegen := httptest.NewRecorder()
	store.Regenerate(recRegen, s2)
	if s2.ID == oldID || s2.CSRF == oldCSRF {
		t.Fatal("expected Regenerate to rotate ID and CSRF")
	}
	if len(recRegen.Result().Cookies()) != 1 || recRegen.Result().Cookies()[0].Value != s2.ID {
		t.Fatalf("expected updated cookie after Regenerate: %+v", recRegen.Result().Cookies())
	}

	// Expired session creates a fresh one
	s2.ExpiresAt = time.Now().Add(-time.Minute)
	reqExp := httptest.NewRequest(http.MethodGet, "/", nil)
	reqExp.AddCookie(recRegen.Result().Cookies()[0])
	s3 := store.Get(nil, reqExp)
	if s3.ID == s2.ID {
		t.Fatal("expected expired session cookie to allocate a new session")
	}

	// Destroy clears session and expires cookie
	recDestroy := httptest.NewRecorder()
	store.Destroy(recDestroy, s3)
	destroyCookies := recDestroy.Result().Cookies()
	if len(destroyCookies) != 1 || destroyCookies[0].MaxAge != -1 {
		t.Fatalf("expected MaxAge=-1 cookie on Destroy: %+v", destroyCookies)
	}
}

func TestManagerAttemptLoginLogoutUserTokensGatesImpersonationAndEnforce(t *testing.T) {
	hash, err := auth.HashPassword("secret123!")
	if err != nil {
		t.Fatal(err)
	}
	u := &auth.User{
		ID:           "u1",
		Email:        "ada@lyn.dev",
		Name:         "Ada",
		Role:         "editor",
		PasswordHash: hash,
		Abilities:    []string{"posts.write"},
	}
	prov := &memProvider{users: map[string]*auth.User{"u1": u}}
	mgr := auth.NewManager(prov)
	mgr.Sessions = auth.NewSessionStore()
	mgr.RateLimiter = auth.NewRateLimiter()

	// Attempt without provider -> error
	noProvMgr := auth.NewManager(nil)
	if _, err := noProvMgr.Attempt(httptest.NewRecorder(), httptest.NewRequest("POST", "/login", nil), "ada@lyn.dev", "secret123!"); err == nil {
		t.Fatal("expected error when provider is nil")
	}

	// Attempt missing user -> 401
	if _, err := mgr.Attempt(httptest.NewRecorder(), httptest.NewRequest("POST", "/login", nil), "nobody@lyn.dev", "secret123!"); err == nil {
		t.Fatal("expected 401 for missing user")
	}

	// Attempt wrong password -> 401
	if _, err := mgr.Attempt(httptest.NewRecorder(), httptest.NewRequest("POST", "/login", nil), "ada@lyn.dev", "wrongpass"); err == nil {
		t.Fatal("expected 401 for wrong password")
	}

	// Attempt valid credentials -> logs in and sets session cookie
	loginRec := httptest.NewRecorder()
	loginReq := httptest.NewRequest("POST", "/login", nil)
	gotUser, err := mgr.Attempt(loginRec, loginReq, "ada@lyn.dev", "secret123!")
	if err != nil || gotUser.ID != "u1" {
		t.Fatalf("expected valid Attempt login, got %+v %v", gotUser, err)
	}
	cookies := loginRec.Result().Cookies()
	sessCookie := cookies[len(cookies)-1]

	// User resolved from session auth_user
	authedReq := httptest.NewRequest("GET", "/me", nil)
	authedReq.AddCookie(sessCookie)
	if resolved := mgr.User(authedReq); resolved == nil || resolved.ID != "u1" {
		t.Fatalf("expected session user u1, got %+v", resolved)
	}

	// User resolved from session auth_user_id via Provider.FindByID (when auth_user absent)
	sess := mgr.Sessions.Get(nil, authedReq)
	delete(sess.Values, "auth_user")
	if resolved := mgr.User(authedReq); resolved == nil || resolved.ID != "u1" {
		t.Fatalf("expected provider lookup via auth_user_id, got %+v", resolved)
	}

	// Logout destroys session
	logoutRec := httptest.NewRecorder()
	mgr.Logout(logoutRec, authedReq)
	if resolved := mgr.User(authedReq); resolved != nil {
		t.Fatalf("expected nil user after Logout, got %+v", resolved)
	}

	// User(nil) without impersonation -> nil
	if mgr.User(nil) != nil {
		t.Fatal("expected nil for User(nil)")
	}

	// Impersonation overrides User (even for nil request)
	impUser := &auth.User{ID: "imp", Email: "imp@lyn.dev", Role: "superadmin"}
	mgr.Impersonate(impUser)
	if mgr.ImpersonatedUser() != impUser || mgr.User(nil) != impUser {
		t.Fatal("impersonation did not return impersonated user")
	}
	mgr.StopImpersonating()
	if mgr.ImpersonatedUser() != nil || mgr.User(nil) != nil {
		t.Fatal("StopImpersonating did not clear impersonation")
	}

	// IssueToken (default ttl <= 0 and explicit ttl) & VerifyToken
	tokDefaultTTL, err := mgr.IssueToken(u, 0)
	if err != nil {
		t.Fatal(err)
	}
	claims, err := mgr.VerifyToken(tokDefaultTTL)
	if err != nil || claims.Sub != "u1" || claims.Exp <= time.Now().Unix() {
		t.Fatalf("default TTL token verify failed: %+v %v", claims, err)
	}

	// Bearer token with provider -> returns provider user
	bearerReq := httptest.NewRequest("GET", "/api", nil)
	bearerReq.Header.Set("Authorization", "Bearer "+tokDefaultTTL)
	if resolved := mgr.User(bearerReq); resolved == nil || resolved.Name != "Ada" {
		t.Fatalf("expected provider user from Bearer token, got %+v", resolved)
	}

	// Bearer token without provider -> returns claims-constructed user
	noProvMgr.TokenSecret = mgr.TokenSecret
	if resolved := noProvMgr.User(bearerReq); resolved == nil || resolved.ID != "u1" || resolved.Email != "ada@lyn.dev" {
		t.Fatalf("expected fallback claims user without provider, got %+v", resolved)
	}

	// VerifyToken error branches:
	if _, err := mgr.VerifyToken("nodot"); err == nil {
		t.Fatal("expected malformed token error")
	}
	if _, err := mgr.VerifyToken(tokDefaultTTL + "bad"); err == nil {
		t.Fatal("expected invalid signature error")
	}
	if _, err := mgr.VerifyToken(signRawPayload(mgr.TokenSecret, "!!!not-base64!!!")); err == nil {
		t.Fatal("expected base64 decode error")
	}
	badJSONPayload := base64.RawURLEncoding.EncodeToString([]byte("{bad json"))
	if _, err := mgr.VerifyToken(signRawPayload(mgr.TokenSecret, badJSONPayload)); err == nil {
		t.Fatal("expected JSON unmarshal error")
	}
	expBytes, _ := json.Marshal(auth.TokenClaims{Typ: auth.TokenTypeAccess, Sub: "u1", Exp: time.Now().Add(-time.Minute).Unix()})
	expPayload := base64.RawURLEncoding.EncodeToString(expBytes)
	if _, err := mgr.VerifyToken(signRawPayload(mgr.TokenSecret, expPayload)); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Fatalf("expected token expired error, got %v", err)
	}

	// DefineGate & Can
	if mgr.Can(nil, "anything") {
		t.Fatal("nil user must not pass Can")
	}
	if !mgr.Can(u, "") {
		t.Fatal("empty ability must pass Can for non-nil user")
	}
	mgr.DefineGate("custom.gate", func(x *auth.User) bool { return x.Email == "ada@lyn.dev" })
	if !mgr.Can(u, "custom.gate") || mgr.Can(&auth.User{Email: "other@lyn.dev"}, "custom.gate") {
		t.Fatal("custom gate evaluation mismatch")
	}
	if !mgr.Can(u, "editor") {
		t.Fatal("role match should pass Can")
	}
	if !mgr.Can(u, "posts.write") || mgr.Can(u, "posts.delete") {
		t.Fatal("ability slice check mismatch")
	}
	if !mgr.Can(&auth.User{Abilities: []string{"*"}}, "anything.at.all") {
		t.Fatal("wildcard ability should pass Can")
	}

	// RegisterMiddleware & NamedMiddlewares + Enforce
	auth.RegisterMiddleware("test-ok", func(w http.ResponseWriter, r *http.Request) error {
		w.Header().Set("X-Test-MW", "ok")
		return nil
	})
	auth.RegisterMiddleware("test-fail", func(w http.ResponseWriter, r *http.Request) error {
		return lyn.NewRpcError("blocked by mw", http.StatusTeapot)
	})
	names := auth.NamedMiddlewares()
	if !slices.Contains(names, "test-ok") || !slices.Contains(names, "test-fail") {
		t.Fatalf("expected registered middlewares in NamedMiddlewares(), got %v", names)
	}

	// Enforce: unauthenticated -> 401
	unauthReq := httptest.NewRequest("POST", "/rpc", nil)
	unauthReq.RemoteAddr = "127.0.0.1:1234"
	if err := mgr.Enforce(httptest.NewRecorder(), unauthReq, "op", &lyn.AuthMeta{Required: true}, nil, nil); err == nil {
		t.Fatal("expected 401 from Enforce")
	}

	// Enforce: missing ability -> 403
	if err := mgr.Enforce(httptest.NewRecorder(), bearerReq, "op", &lyn.AuthMeta{Required: true, Ability: "superadmin"}, nil, nil); err == nil {
		t.Fatal("expected 403 from Enforce for missing ability")
	}

	// Enforce: unknown named middleware -> 500
	if err := mgr.Enforce(httptest.NewRecorder(), bearerReq, "op", &lyn.AuthMeta{Required: true, Ability: "editor"}, nil, []string{"does-not-exist"}); err == nil {
		t.Fatal("expected 500 for unknown middleware")
	}

	// Enforce: failing named middleware -> returns its error
	if err := mgr.Enforce(httptest.NewRecorder(), bearerReq, "op", &lyn.AuthMeta{Required: true}, nil, []string{"test-fail"}); err == nil {
		t.Fatal("expected error from test-fail middleware")
	}

	// Enforce: custom RateLimit key + passing middleware + rate limit exceeded (429)
	rec := httptest.NewRecorder()
	rlMeta := &lyn.RateLimitMeta{Key: "custom-key", Max: 1, DecaySeconds: 60}
	if err := mgr.Enforce(rec, bearerReq, "op", &lyn.AuthMeta{Required: true, Ability: "posts.write"}, rlMeta, []string{"test-ok"}); err != nil {
		t.Fatalf("expected Enforce pass, got %v", err)
	}
	if rec.Header().Get("X-Test-MW") != "ok" {
		t.Fatal("expected test-ok middleware header")
	}
	if err := mgr.Enforce(httptest.NewRecorder(), bearerReq, "op", nil, rlMeta, nil); err == nil {
		t.Fatal("expected 429 on second hit for Max:1")
	}
	// Default rate limit key (rl.Key == "")
	if err := mgr.Enforce(httptest.NewRecorder(), unauthReq, "defaultKeyOp", nil, &lyn.RateLimitMeta{Max: 2, DecaySeconds: 0}, nil); err != nil {
		t.Fatalf("expected default key rate limit pass, got %v", err)
	}
}

func TestRateLimiterAndClientIP(t *testing.T) {
	rl := auth.NewRateLimiter()

	// max <= 0 is unlimited
	if err := rl.Hit(httptest.NewRecorder(), "k0", 0, 10); err != nil {
		t.Fatalf("expected nil for max <= 0, got %v", err)
	}

	// decaySeconds <= 0 defaults to 60; test headers and 429
	w1 := httptest.NewRecorder()
	if err := rl.Hit(w1, "k1", 1, 0); err != nil {
		t.Fatalf("first hit failed: %v", err)
	}
	if w1.Header().Get("X-RateLimit-Limit") != "1" || w1.Header().Get("X-RateLimit-Remaining") != "0" {
		t.Fatalf("unexpected rate limit headers: %+v", w1.Header())
	}

	w2 := httptest.NewRecorder()
	err := rl.Hit(w2, "k1", 1, 0)
	if err == nil {
		t.Fatal("expected 429 on second hit")
	}
	if w2.Header().Get("Retry-After") == "" || w2.Header().Get("X-RateLimit-Remaining") != "0" {
		t.Fatalf("expected Retry-After header on 429, got %+v", w2.Header())
	}

	// ClientIP with and without port
	reqWithPort := httptest.NewRequest("GET", "/", nil)
	reqWithPort.RemoteAddr = "198.51.100.10:44321"
	if got := auth.ClientIP(reqWithPort); got != "198.51.100.10" {
		t.Fatalf("expected 198.51.100.10, got %q", got)
	}
	reqNoPort := httptest.NewRequest("GET", "/", nil)
	reqNoPort.RemoteAddr = "198.51.100.10"
	if got := auth.ClientIP(reqNoPort); got != "198.51.100.10" {
		t.Fatalf("expected raw RemoteAddr fallback, got %q", got)
	}
}

func TestCORSAndSecurityHeaders(t *testing.T) {
	okHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	// 1. Default CORSOptions ("*", AllowCredentials: false) + GET + SecurityHeaders
	hDefault := auth.SecurityHeaders()(auth.CORS(auth.CORSOptions{})(okHandler))
	req1 := httptest.NewRequest(http.MethodGet, "/api/x", nil)
	req1.Header.Set("Origin", "https://any.example")
	w1 := httptest.NewRecorder()
	hDefault.ServeHTTP(w1, req1)
	if w1.Code != http.StatusOK ||
		w1.Header().Get("Access-Control-Allow-Origin") != "*" ||
		w1.Header().Get("X-Content-Type-Options") != "nosniff" ||
		w1.Header().Get("X-Frame-Options") != "SAMEORIGIN" ||
		w1.Header().Get("Referrer-Policy") != "strict-origin-when-cross-origin" {
		t.Fatalf("unexpected default CORS/SecurityHeaders: code=%d hdrs=%+v", w1.Code, w1.Header())
	}

	// 2. Wildcard "*" with AllowCredentials: true -> NEVER reflects the origin with credentials
	hCreds := auth.CORS(auth.CORSOptions{AllowCredentials: true})(okHandler)
	req2 := httptest.NewRequest(http.MethodGet, "/api/x", nil)
	req2.Header.Set("Origin", "https://evil.example")
	w2 := httptest.NewRecorder()
	hCreds.ServeHTTP(w2, req2)
	if w2.Header().Get("Access-Control-Allow-Origin") != "*" ||
		w2.Header().Get("Access-Control-Allow-Credentials") != "" {
		t.Fatalf("wildcard+credentials must not reflect origin or allow credentials, got %+v", w2.Header())
	}

	// 3. Explicit AllowOrigins: matching (OPTIONS preflight -> 204) and disallowed origin
	hExplicit := auth.CORS(auth.CORSOptions{
		AllowOrigins: []string{"https://app.test"},
		AllowMethods: []string{"GET", "POST"},
		AllowHeaders: []string{"X-Custom"},
	})(okHandler)

	reqOpt := httptest.NewRequest(http.MethodOptions, "/api/x", nil)
	reqOpt.Header.Set("Origin", "https://APP.TEST")
	reqOpt.Header.Set("Access-Control-Request-Method", "POST")
	wOpt := httptest.NewRecorder()
	hExplicit.ServeHTTP(wOpt, reqOpt)
	if wOpt.Code != http.StatusNoContent || wOpt.Header().Get("Access-Control-Allow-Origin") != "https://APP.TEST" {
		t.Fatalf("unexpected preflight response: %d %+v", wOpt.Code, wOpt.Header())
	}

	reqBad := httptest.NewRequest(http.MethodGet, "/api/x", nil)
	reqBad.Header.Set("Origin", "https://evil.example")
	wBad := httptest.NewRecorder()
	hExplicit.ServeHTTP(wBad, reqBad)
	if wBad.Code != http.StatusOK || wBad.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("disallowed origin should not receive ACAO header: %+v", wBad.Header())
	}

	// 4. Request with no Origin header passes cleanly
	reqNoOrigin := httptest.NewRequest(http.MethodGet, "/api/x", nil)
	wNoOrigin := httptest.NewRecorder()
	hExplicit.ServeHTTP(wNoOrigin, reqNoOrigin)
	if wNoOrigin.Code != http.StatusOK || wNoOrigin.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("unexpected headers without Origin: %+v", wNoOrigin.Header())
	}
}

func TestF107SingleSetCookieConcurrencyLookupAndSessionImpersonation(t *testing.T) {
	uManager := &auth.User{ID: "m1", Email: "mgr@lyn.dev", Name: "Manager", Role: "manager"}
	uAlice := &auth.User{ID: "u1", Email: "alice@lyn.dev", Name: "Alice", Role: "customer"}
	uBob := &auth.User{ID: "u2", Email: "bob@lyn.dev", Name: "Bob", Role: "customer"}
	prov := &memProvider{users: map[string]*auth.User{
		"m1": uManager,
		"u1": uAlice,
		"u2": uBob,
	}}
	mgr := auth.NewManager(prov)
	mgr.Sessions = auth.NewSessionStore()

	// 1. Login must emit exactly ONE Set-Cookie header (no duplicate before Regenerate)
	recMgr := httptest.NewRecorder()
	mgr.Login(recMgr, httptest.NewRequest(http.MethodPost, "/login", nil), uManager)
	setCookies := recMgr.Header().Values("Set-Cookie")
	if len(setCookies) != 1 {
		t.Fatalf("expected exactly 1 Set-Cookie on Login, got %d: %v", len(setCookies), setCookies)
	}
	mgrCookie := recMgr.Result().Cookies()[0]

	// Second user Bob logs in on his own session
	recBob := httptest.NewRecorder()
	mgr.Login(recBob, httptest.NewRequest(http.MethodPost, "/login", nil), uBob)
	bobCookie := recBob.Result().Cookies()[0]

	// 2. Per-session impersonation isolates Manager's session from Bob's session
	mgrReq := httptest.NewRequest(http.MethodGet, "/dashboard", nil)
	mgrReq.AddCookie(mgrCookie)
	bobReq := httptest.NewRequest(http.MethodGet, "/dashboard", nil)
	bobReq.AddCookie(bobCookie)

	mgr.ImpersonateSession(httptest.NewRecorder(), mgrReq, uAlice)
	if got := mgr.User(mgrReq); got == nil || got.ID != "u1" {
		t.Fatalf("expected manager session to resolve as Alice (u1), got %+v", got)
	}
	if got := mgr.User(bobReq); got == nil || got.ID != "u2" {
		t.Fatalf("expected Bob's session to stay isolated as u2, got %+v", got)
	}

	// Fallback to impersonated_user_id via Provider.FindByID when impersonated_user deleted
	mgrSess := mgr.Sessions.Lookup(mgrReq)
	if mgrSess == nil {
		t.Fatal("expected valid Lookup for manager session")
	}
	mgrSess.Delete("impersonated_user")
	if got := mgr.User(mgrReq); got == nil || got.ID != "u1" {
		t.Fatalf("expected impersonated_user_id provider fallback, got %+v", got)
	}

	// ImpersonateSession(nil) stops session impersonation
	mgr.ImpersonateSession(httptest.NewRecorder(), mgrReq, nil)
	if got := mgr.User(mgrReq); got == nil || got.ID != "m1" {
		t.Fatalf("expected Manager restored after ImpersonateSession(..., nil), got %+v", got)
	}

	// StopImpersonatingSession restores Manager cleanly
	mgr.ImpersonateSession(httptest.NewRecorder(), mgrReq, uAlice)
	mgr.StopImpersonatingSession(httptest.NewRecorder(), mgrReq)
	if got := mgr.User(mgrReq); got == nil || got.ID != "m1" {
		t.Fatalf("expected Manager restored after StopImpersonatingSession, got %+v", got)
	}

	// Lookup nil/missing/unknown/expired cookie cases
	if mgr.Sessions.Lookup(nil) != nil {
		t.Fatal("expected Lookup(nil) == nil")
	}
	badCookieReq := httptest.NewRequest(http.MethodGet, "/", nil)
	badCookieReq.AddCookie(&http.Cookie{Name: mgr.Sessions.CookieName, Value: "unknown-sid"})
	if mgr.Sessions.Lookup(badCookieReq) != nil {
		t.Fatal("expected Lookup(unknown) == nil")
	}
	mgrSess.ExpiresAt = time.Now().Add(-time.Second)
	if mgr.Sessions.Lookup(mgrReq) != nil {
		t.Fatal("expected Lookup(expired) == nil")
	}
	// Restore expiry for concurrency test
	mgrSess.ExpiresAt = time.Now().Add(time.Hour)

	// 3. Thread-safe Session.Set / GetValue / Delete + nil session safety + concurrent -race test
	var nilSess *auth.Session
	nilSess.Set("k", "v")
	if _, ok := nilSess.GetValue("k"); ok {
		t.Fatal("nil session GetValue must return false")
	}
	nilSess.Delete("k")

	freshSess := &auth.Session{}
	freshSess.Set("init", 1)
	freshSess.Flash("f", "ok")
	if v, ok := freshSess.GetValue("init"); !ok || v != 1 {
		t.Fatalf("expected init=1, got %v %v", v, ok)
	}
	if freshSess.VerifyCSRF("tok") {
		t.Fatal("empty CSRF must fail verification")
	}

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				mgrSess.Set("counter", idx*100+j)
				_, _ = mgrSess.GetValue("counter")
				_ = mgr.User(mgrReq)
			}
		}(i)
	}
	wg.Wait()
}
