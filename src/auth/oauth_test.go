package auth_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/lyn-framework/lyn-go/src/auth"
)

func TestOAuthPresetsPKCEAuthorizationAndRedirect(t *testing.T) {
	mgr := auth.NewOAuthManager()
	mgr.SetStateSecret([]byte("super-secret-oauth-key"))
	mgr.SetHTTPClient(nil) // resets to default cleanly

	// Validation errors
	if err := mgr.RegisterProvider("", auth.OAuthProviderDef{}); err == nil {
		t.Fatal("expected error for empty provider name/URLs")
	}
	if err := mgr.Configure(auth.OAuthConfig{Provider: "github"}); err == nil {
		t.Fatal("expected error for missing ClientID/RedirectURI")
	}
	if err := mgr.Configure(auth.OAuthConfig{
		Provider:    "unknown",
		ClientID:    "cid",
		RedirectURI: "https://app.test/cb",
	}); err == nil {
		t.Fatal("expected error for unknown provider")
	}
	if _, err := mgr.Authorization("github", nil, nil); err == nil {
		t.Fatal("expected error for unconfigured provider")
	}
	if err := mgr.Redirect(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/auth", nil), "github", nil, nil); err == nil {
		t.Fatal("expected Redirect error for unconfigured provider")
	}

	// Built-in Google preset with PKCE S256
	if err := mgr.Configure(auth.OAuthConfig{
		Provider:     "google",
		ClientID:     "g-client",
		ClientSecret: "g-secret",
		RedirectURI:  "https://app.test/auth/google/cb",
		PKCE:         true,
	}); err != nil {
		t.Fatal(err)
	}
	res, err := mgr.Authorization("google", nil, map[string]string{"hd": "lyn.dev"})
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(res.URL)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	sum := sha256.Sum256([]byte(res.CodeVerifier))
	wantChallenge := base64.RawURLEncoding.EncodeToString(sum[:])
	if q.Get("client_id") != "g-client" ||
		q.Get("state") != res.State ||
		q.Get("code_challenge_method") != "S256" ||
		q.Get("code_challenge") != wantChallenge ||
		q.Get("access_type") != "offline" ||
		q.Get("hd") != "lyn.dev" ||
		!strings.Contains(q.Get("scope"), "openid") {
		t.Fatalf("unexpected google auth URL query: %v", q)
	}

	// Custom provider with existing '?' in AuthorizeURL + explicit scopes + PKCE=false
	if err := mgr.RegisterProvider("acme", auth.OAuthProviderDef{
		AuthorizeURL:         "https://idp.acme.test/authorize?tenant=main",
		TokenURL:             "https://idp.acme.test/token",
		UserURL:              "https://idp.acme.test/me",
		DefaultScopes:        []string{"read"},
		ExtraAuthorizeParams: map[string]string{"prompt": "consent"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Configure(auth.OAuthConfig{
		Provider:    "acme",
		ClientID:    "acme-id",
		RedirectURI: "https://app.test/cb",
		Scopes:      []string{"profile", "email"},
		PKCE:        false,
	}); err != nil {
		t.Fatal(err)
	}
	acmeRes, err := mgr.Authorization("acme", []string{"custom"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(acmeRes.URL, "?tenant=main&") ||
		strings.Contains(acmeRes.URL, "code_challenge=") ||
		!strings.Contains(acmeRes.URL, "scope=custom") {
		t.Fatalf("unexpected custom authorize URL: %s", acmeRes.URL)
	}

	// Redirect sets HttpOnly SameSite=Lax Secure cookie on X-Forwarded-Proto: https
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/auth/google", nil)
	req.Header.Set("X-Forwarded-Proto", "https")
	if err := mgr.Redirect(rec, req, "google", nil, nil); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusFound || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("unexpected Redirect status/headers: %d %+v", rec.Code, rec.Header())
	}
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != auth.OAuthStateCookie || !cookies[0].HttpOnly || !cookies[0].Secure || cookies[0].SameSite != http.SameSiteLaxMode {
		t.Fatalf("unexpected OAuth state cookie: %+v", cookies)
	}

	// Redirect with nil request
	recNil := httptest.NewRecorder()
	if err := mgr.Redirect(recNil, nil, "google", nil, nil); err != nil || recNil.Code != http.StatusFound {
		t.Fatalf("expected 302 with nil request, got code=%d err=%v", recNil.Code, err)
	}

	// Secret fallback paths: APP_KEY, ClientSecret, and random fallback
	mgrEnv := auth.NewOAuthManager()
	t.Setenv("APP_KEY", "env-app-key-secret")
	_ = mgrEnv.Configure(auth.OAuthConfig{Provider: "microsoft", ClientID: "ms", RedirectURI: "https://app.test/cb"})
	if _, err := mgrEnv.Authorization("microsoft", nil, nil); err != nil {
		t.Fatal(err)
	}

	t.Setenv("APP_KEY", "")
	_ = mgrEnv.Configure(auth.OAuthConfig{Provider: "discord", ClientID: "dc", ClientSecret: "dc-sec", RedirectURI: "https://app.test/cb"})
	if _, err := mgrEnv.Authorization("discord", nil, nil); err != nil {
		t.Fatal(err)
	}
	_ = mgrEnv.Configure(auth.OAuthConfig{Provider: "github", ClientID: "gh", RedirectURI: "https://app.test/cb"})
	if _, err := mgrEnv.Authorization("github", nil, nil); err != nil {
		t.Fatal(err)
	}
}

func TestOAuthHandleCallbackGitHubDiscordAndErrors(t *testing.T) {
	ctx := context.Background()

	var (
		gotVerifier  string
		tokenStatus  = http.StatusOK
		tokenResp    = `{"access_token":"tok_abc","refresh_token":"ref_xyz"}`
		userStatus   = http.StatusOK
		userResp     = `{"id":12345678,"login":"octocat","avatar_url":"https://avatars.test/1"}`
		emailsStatus = http.StatusOK
		emailsResp   = `[{"email":"alt@lyn.dev","primary":false,"verified":true},{"email":"primary@lyn.dev","primary":true,"verified":true}]`
	)

	idp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			_ = r.ParseForm()
			gotVerifier = r.FormValue("code_verifier")
			w.WriteHeader(tokenStatus)
			_, _ = w.Write([]byte(tokenResp))
		case "/user":
			if r.Header.Get("Authorization") != "Bearer tok_abc" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.WriteHeader(userStatus)
			_, _ = w.Write([]byte(userResp))
		case "/user/emails":
			w.WriteHeader(emailsStatus)
			_, _ = w.Write([]byte(emailsResp))
		case "/discord/me":
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":          "999888",
				"email":       "gamer@discord.test",
				"global_name": "LynGamer",
				"avatar":      "hash_abc",
			})
		}
	}))
	defer idp.Close()

	mgr := auth.NewOAuthManager()
	mgr.SetStateSecret([]byte("callback-secret"))
	mgr.SetHTTPClient(idp.Client())

	_ = mgr.RegisterProvider("github", auth.OAuthProviderDef{
		AuthorizeURL:  idp.URL + "/authorize",
		TokenURL:      idp.URL + "/token",
		UserURL:       idp.URL + "/user",
		EmailsURL:     idp.URL + "/user/emails",
		DefaultScopes: []string{"read:user", "user:email"},
	})
	_ = mgr.Configure(auth.OAuthConfig{
		Provider:     "github",
		ClientID:     "gh-cid",
		ClientSecret: "gh-sec",
		RedirectURI:  "https://app.test/auth/github/cb",
		PKCE:         true,
	})

	// 1. Happy path GitHub with PKCE + /user/emails primary verified fallback + cookie clearing
	authRes, err := mgr.Authorization("github", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	cbReq := httptest.NewRequest(http.MethodGet, "/auth/github/cb?code=code_123&state="+url.QueryEscape(authRes.State), nil)
	cbReq.AddCookie(&http.Cookie{Name: auth.OAuthStateCookie, Value: authRes.CookieToken})
	cbRec := httptest.NewRecorder()

	user, err := mgr.HandleCallback(ctx, cbRec, cbReq, "github")
	if err != nil {
		t.Fatalf("GitHub callback failed: %v", err)
	}
	if user.Provider != "github" || user.ID != "12345678" || user.Email != "primary@lyn.dev" ||
		user.Name != "octocat" || user.AvatarURL != "https://avatars.test/1" ||
		user.AccessToken != "tok_abc" || user.RefreshToken != "ref_xyz" {
		t.Fatalf("unexpected GitHub OAuthUser: %+v", user)
	}
	if gotVerifier != authRes.CodeVerifier {
		t.Fatalf("expected PKCE code_verifier %q sent to token URL, got %q", authRes.CodeVerifier, gotVerifier)
	}
	// State cookie must be cleared (MaxAge=-1)
	if cookies := cbRec.Result().Cookies(); len(cookies) != 1 || cookies[0].Name != auth.OAuthStateCookie || cookies[0].MaxAge != -1 {
		t.Fatalf("expected cleared state cookie, got %+v", cookies)
	}

	if !user.EmailVerified || user.Key() != "github:12345678" {
		t.Fatalf("expected verified primary GitHub email and prefixed key, got %+v", user)
	}

	// GitHub: no primary+verified address -> NO email (unverified addresses are never returned),
	// even when the public profile carries one.
	userResp = `{"id":12345678,"login":"octocat","email":"victim@corp.test","avatar_url":"https://avatars.test/1"}`
	emailsResp = `[{"email":"","primary":false,"verified":false},{"email":"fallback@lyn.dev","primary":false,"verified":true},{"email":"victim@corp.test","primary":true,"verified":false}]`
	cbReq2 := httptest.NewRequest(http.MethodGet, "/cb?code=c&state="+url.QueryEscape(authRes.State), nil)
	cbReq2.AddCookie(&http.Cookie{Name: auth.OAuthStateCookie, Value: authRes.CookieToken})
	user2, err := mgr.HandleCallback(ctx, nil, cbReq2, "github")
	if err != nil || user2.Email != "" || user2.EmailVerified {
		t.Fatalf("expected no email without a primary+verified address, got %+v %v", user2, err)
	}
	userResp = `{"id":12345678,"login":"octocat","avatar_url":"https://avatars.test/1"}`

	// GitHub emails fallback failure / bad JSON returns empty email without failing callback
	emailsStatus = http.StatusForbidden
	cbReq3 := httptest.NewRequest(http.MethodGet, "/cb?code=c&state="+url.QueryEscape(authRes.State), nil)
	cbReq3.AddCookie(&http.Cookie{Name: auth.OAuthStateCookie, Value: authRes.CookieToken})
	user3, err := mgr.HandleCallback(ctx, nil, cbReq3, "github")
	if err != nil || user3.Email != "" {
		t.Fatalf("expected empty email on emails 403, got %+v %v", user3, err)
	}
	emailsStatus = http.StatusOK
	emailsResp = `not-json`
	cbReq4 := httptest.NewRequest(http.MethodGet, "/cb?code=c&state="+url.QueryEscape(authRes.State), nil)
	cbReq4.AddCookie(&http.Cookie{Name: auth.OAuthStateCookie, Value: authRes.CookieToken})
	user4, err := mgr.HandleCallback(ctx, nil, cbReq4, "github")
	if err != nil || user4.Email != "" {
		t.Fatalf("expected empty email on bad emails JSON, got %+v %v", user4, err)
	}

	// 2. Discord avatar CDN URL normalization
	_ = mgr.RegisterProvider("discord", auth.OAuthProviderDef{
		AuthorizeURL: idp.URL + "/authorize",
		TokenURL:     idp.URL + "/token",
		UserURL:      idp.URL + "/discord/me",
	})
	_ = mgr.Configure(auth.OAuthConfig{
		Provider:     "discord",
		ClientID:     "dc-id",
		ClientSecret: "dc-sec",
		RedirectURI:  "https://app.test/cb",
		PKCE:         true,
	})
	dcRes, _ := mgr.Authorization("discord", nil, nil)
	dcReq := httptest.NewRequest(http.MethodGet, "/cb?code=c&state="+url.QueryEscape(dcRes.State), nil)
	dcReq.AddCookie(&http.Cookie{Name: auth.OAuthStateCookie, Value: dcRes.CookieToken})
	dcUser, err := mgr.HandleCallback(ctx, httptest.NewRecorder(), dcReq, "discord")
	if err != nil || dcUser.AvatarURL != "https://cdn.discordapp.com/avatars/999888/hash_abc.png" || dcUser.Name != "LynGamer" {
		t.Fatalf("unexpected Discord user: %+v %v", dcUser, err)
	}

	// 3. Error branches in HandleCallback
	if _, err := mgr.HandleCallback(ctx, nil, nil, "github"); err == nil {
		t.Fatal("expected nil request error")
	}
	if _, err := mgr.HandleCallback(ctx, nil, httptest.NewRequest("GET", "/cb", nil), "missing"); err == nil {
		t.Fatal("expected unknown provider error")
	}
	if _, err := mgr.HandleCallback(ctx, nil, httptest.NewRequest("GET", "/cb?error=access_denied&error_description=User+denied", nil), "github"); err == nil || !strings.Contains(err.Error(), "User denied") {
		t.Fatalf("expected error_description error, got %v", err)
	}
	if _, err := mgr.HandleCallback(ctx, nil, httptest.NewRequest("GET", "/cb?error=server_error", nil), "github"); err == nil || !strings.Contains(err.Error(), "server_error") {
		t.Fatalf("expected error code fallback, got %v", err)
	}
	if _, err := mgr.HandleCallback(ctx, nil, httptest.NewRequest("GET", "/cb?code=only", nil), "github"); err == nil {
		t.Fatal("expected missing state error")
	}
	if _, err := mgr.HandleCallback(ctx, nil, httptest.NewRequest("GET", "/cb?code=c&state=s", nil), "github"); err == nil {
		t.Fatal("expected missing state cookie error")
	}

	// Bad signature / wrong provider cookie
	badSigReq := httptest.NewRequest("GET", "/cb?code=c&state=s", nil)
	badSigReq.AddCookie(&http.Cookie{Name: auth.OAuthStateCookie, Value: "tampered.sig"})
	if _, err := mgr.HandleCallback(ctx, nil, badSigReq, "github"); err == nil {
		t.Fatal("expected invalid state cookie error")
	}
	wrongProvReq := httptest.NewRequest("GET", "/cb?code=c&state="+url.QueryEscape(dcRes.State), nil)
	wrongProvReq.AddCookie(&http.Cookie{Name: auth.OAuthStateCookie, Value: dcRes.CookieToken})
	if _, err := mgr.HandleCallback(ctx, nil, wrongProvReq, "github"); err == nil {
		t.Fatal("expected provider mismatch error")
	}

	// CSRF state mismatch
	csrfReq := httptest.NewRequest("GET", "/cb?code=c&state=wrong-state", nil)
	csrfReq.AddCookie(&http.Cookie{Name: auth.OAuthStateCookie, Value: authRes.CookieToken})
	if _, err := mgr.HandleCallback(ctx, nil, csrfReq, "github"); err == nil || !strings.Contains(err.Error(), "state mismatch") {
		t.Fatalf("expected CSRF state mismatch, got %v", err)
	}

	makeValidReq := func() *http.Request {
		r := httptest.NewRequest("GET", "/cb?code=c&state="+url.QueryEscape(authRes.State), nil)
		r.AddCookie(&http.Cookie{Name: auth.OAuthStateCookie, Value: authRes.CookieToken})
		return r
	}

	// Token non-2xx, bad JSON, missing access_token
	tokenStatus = http.StatusBadRequest
	if _, err := mgr.HandleCallback(ctx, nil, makeValidReq(), "github"); err == nil {
		t.Fatal("expected token HTTP 400 error")
	}
	tokenStatus = http.StatusOK
	tokenResp = `{bad json`
	if _, err := mgr.HandleCallback(ctx, nil, makeValidReq(), "github"); err == nil {
		t.Fatal("expected token decode error")
	}
	tokenResp = `{}`
	if _, err := mgr.HandleCallback(ctx, nil, makeValidReq(), "github"); err == nil {
		t.Fatal("expected missing access_token error")
	}
	tokenResp = `{"access_token":"tok_abc"}`

	// Profile non-2xx, bad JSON
	userStatus = http.StatusInternalServerError
	if _, err := mgr.HandleCallback(ctx, nil, makeValidReq(), "github"); err == nil {
		t.Fatal("expected user profile HTTP 500 error")
	}
	userStatus = http.StatusOK
	userResp = `not-json`
	if _, err := mgr.HandleCallback(ctx, nil, makeValidReq(), "github"); err == nil {
		t.Fatal("expected user profile JSON decode error")
	}

	// Closed server network error on token & profile
	closedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	closedURL := closedSrv.URL
	closedSrv.Close()

	_ = mgr.RegisterProvider("neterr_tok", auth.OAuthProviderDef{
		AuthorizeURL: closedURL + "/auth",
		TokenURL:     closedURL + "/token",
		UserURL:      closedURL + "/user",
	})
	_ = mgr.Configure(auth.OAuthConfig{Provider: "neterr_tok", ClientID: "c", RedirectURI: "https://app.test/cb"})
	neRes, _ := mgr.Authorization("neterr_tok", nil, nil)
	neReq := httptest.NewRequest("GET", "/cb?code=c&state="+url.QueryEscape(neRes.State), nil)
	neReq.AddCookie(&http.Cookie{Name: auth.OAuthStateCookie, Value: neRes.CookieToken})
	if _, err := mgr.HandleCallback(ctx, nil, neReq, "neterr_tok"); err == nil {
		t.Fatal("expected token network error")
	}

	_ = mgr.RegisterProvider("neterr_prof", auth.OAuthProviderDef{
		AuthorizeURL: idp.URL + "/auth",
		TokenURL:     idp.URL + "/token",
		UserURL:      closedURL + "/user",
	})
	_ = mgr.Configure(auth.OAuthConfig{Provider: "neterr_prof", ClientID: "c", RedirectURI: "https://app.test/cb"})
	npRes, _ := mgr.Authorization("neterr_prof", nil, nil)
	npReq := httptest.NewRequest("GET", "/cb?code=c&state="+url.QueryEscape(npRes.State), nil)
	npReq.AddCookie(&http.Cookie{Name: auth.OAuthStateCookie, Value: npRes.CookieToken})
	if _, err := mgr.HandleCallback(ctx, nil, npReq, "neterr_prof"); err == nil {
		t.Fatal("expected profile network error")
	}
}

func TestOAuthPackageLevelWrappers(t *testing.T) {
	idp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			_, _ = w.Write([]byte(`{"access_token":"pkg_tok"}`))
		case "/me":
			_, _ = w.Write([]byte(`{"sub":"sub_1","email":"pkg@lyn.dev","name":"Pkg User","picture":"https://img.test/p.png"}`))
		}
	}))
	defer idp.Close()

	orig := auth.DefaultOAuth
	auth.DefaultOAuth = auth.NewOAuthManager()
	t.Cleanup(func() { auth.DefaultOAuth = orig })
	auth.DefaultOAuth.SetHTTPClient(idp.Client())
	auth.DefaultOAuth.SetStateSecret([]byte("pkg-secret"))

	if err := auth.RegisterOAuthProvider("pkg_idp", auth.OAuthProviderDef{
		AuthorizeURL:  idp.URL + "/auth",
		TokenURL:      idp.URL + "/token",
		UserURL:       idp.URL + "/me",
		DefaultScopes: []string{"openid"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := auth.ConfigureOAuth(auth.OAuthConfig{
		Provider:    "pkg_idp",
		ClientID:    "pkg-id",
		RedirectURI: "https://app.test/cb",
		PKCE:        true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := auth.OAuthAuthorization("pkg_idp", nil, nil); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	if err := auth.OAuthRedirect(rec, httptest.NewRequest(http.MethodGet, "/login", nil), "pkg_idp", nil, nil); err != nil {
		t.Fatal(err)
	}
	loc, _ := url.Parse(rec.Header().Get("Location"))
	state := loc.Query().Get("state")
	cbReq := httptest.NewRequest(http.MethodGet, "/cb?code=abc&state="+url.QueryEscape(state), nil)
	cbReq.AddCookie(rec.Result().Cookies()[0])
	u, err := auth.HandleOAuthCallback(context.Background(), httptest.NewRecorder(), cbReq, "pkg_idp")
	if err != nil || u.ID != "sub_1" || u.Email != "pkg@lyn.dev" || u.AvatarURL != "https://img.test/p.png" {
		t.Fatalf("unexpected package-level callback user: %+v %v", u, err)
	}
}
