package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"
)

func TestRateLimiterWindowReset(t *testing.T) {
	rl := NewRateLimiter()
	if err := rl.Hit(httptest.NewRecorder(), "reset-key", 1, 10); err != nil {
		t.Fatalf("first hit failed: %v", err)
	}
	if err := rl.Hit(httptest.NewRecorder(), "reset-key", 1, 10); err == nil {
		t.Fatal("expected second hit within window to fail")
	}

	// Expire the window and verify the next hit resets cleanly.
	rl.mu.Lock()
	rl.windows["reset-key"].resetAt = time.Now().Add(-time.Second)
	rl.mu.Unlock()

	if err := rl.Hit(httptest.NewRecorder(), "reset-key", 1, 10); err != nil {
		t.Fatalf("expected hit after window reset to pass, got %v", err)
	}
}

func TestSessionStoreNoLeakOnAnonymousUserAndLogout(t *testing.T) {
	store := NewSessionStore()
	mgr := NewManager(nil)
	mgr.Sessions = store

	// Anonymous User() and Logout() must NOT leak sessions into store.sessions
	for i := 0; i < 50; i++ {
		req := httptest.NewRequest(http.MethodGet, "/public", nil)
		if u := mgr.User(req); u != nil {
			t.Fatalf("expected nil user, got %+v", u)
		}
		rec := httptest.NewRecorder()
		mgr.Logout(rec, req)
	}
	store.mu.RLock()
	n := len(store.sessions)
	store.mu.RUnlock()
	if n != 0 {
		t.Fatalf("expected 0 leaked sessions for anonymous requests, got %d", n)
	}

	// Verify opportunistic pruning in Get + explicit PruneExpired
	s1 := store.Get(nil, httptest.NewRequest(http.MethodGet, "/", nil))
	s2 := store.Get(nil, httptest.NewRequest(http.MethodGet, "/", nil))
	s1.mu.Lock()
	s1.ExpiresAt = time.Now().Add(-time.Minute)
	s1.mu.Unlock()
	if pruned := store.PruneExpired(); pruned != 1 {
		t.Fatalf("expected PruneExpired=1, got %d", pruned)
	}
	if store.Lookup(httptest.NewRequest(http.MethodGet, "/", nil)) != nil {
		t.Fatal("expected nil Lookup without cookie")
	}
	s2.mu.Lock()
	s2.ExpiresAt = time.Now().Add(-time.Minute)
	s2.mu.Unlock()
	// Get(nil, nil) allocates a fresh session and prunes s2 once the amortised prune is due
	store.mu.Lock()
	store.lastPrune = time.Now().Add(-2 * time.Minute)
	store.mu.Unlock()
	_ = store.Get(nil, nil)
	store.mu.RLock()
	remaining := len(store.sessions)
	store.mu.RUnlock()
	if remaining != 1 {
		t.Fatalf("expected expired s2 pruned on Get leaving 1 session, got %d", remaining)
	}
}

func TestOAuthInternalHelpersEdgeCases(t *testing.T) {
	secret := []byte("test-secret")
	// verifyOAuthState edge cases: bad base64, bad JSON, expired
	sign := func(b64 string) string {
		mac := hmac.New(sha256.New, secret)
		mac.Write([]byte("lyn-oauth-state.v1." + b64))
		return b64 + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	}
	if _, ok := verifyOAuthState("no-dot", secret); ok {
		t.Fatal("expected malformed token rejected")
	}
	if _, ok := verifyOAuthState(sign("!!!invalid-b64!!!"), secret); ok {
		t.Fatal("expected bad base64 rejected")
	}
	badJSON := base64.RawURLEncoding.EncodeToString([]byte("{bad"))
	if _, ok := verifyOAuthState(sign(badJSON), secret); ok {
		t.Fatal("expected bad JSON rejected")
	}
	expPayload, _ := json.Marshal(oauthStatePayload{Typ: "oauth-state", Provider: "github", State: "s", Exp: time.Now().Add(-time.Minute).Unix()})
	expB64 := base64.RawURLEncoding.EncodeToString(expPayload)
	if _, ok := verifyOAuthState(sign(expB64), secret); ok {
		t.Fatal("expected expired payload rejected")
	}

	// The id of an OAuth profile
	for profile, want := range map[string]string{
		`{"id":42}`: "42", `{"id":12.5}`: "12.5", `{"id":"a b"}`: "a b", `{"sub":"s","id":1}`: "s", `{"sub":null,"id":-7}`: "-7", `{"sub":"","id":1e3}`: "1000",
		`{"id":9007199254740993}`: "9007199254740993", `{"id":0}`: "0",
		`{}`: "", `{"id":null}`: "", `{"id":""}`: "", `{"id":"  "}`: "", `{"id":true}`: "", `{"ID":5,"Sub":6}`: "", `{"id":[1]}`: "", `{"id":{}}`: "", `[1]`: "", `{"id":1e999}`: "",
	} {
		if got := oauthID([]byte(profile)); got != want {
			t.Errorf("the id of %s is %q, not %q", profile, got, want)
		}
	}

	// oauthHTTPDo nil ctx & invalid URL
	if _, _, err := oauthHTTPDo(nil, http.DefaultClient, http.MethodGet, "://bad-url", nil, nil); err == nil {
		t.Fatal("expected invalid URL error")
	}
}

func TestRateLimiterSweepsExpiredWindowsAndCapsSize(t *testing.T) {
	rl := NewRateLimiter()
	for i := 0; i < minSweepThreshold; i++ {
		_ = rl.Hit(nil, "k"+strconv.Itoa(i), 5, 60)
	}
	// Expire everything, then a new key triggers the amortised sweep.
	rl.mu.Lock()
	for _, w := range rl.windows {
		w.resetAt = time.Now().Add(-time.Second)
	}
	rl.mu.Unlock()
	_ = rl.Hit(nil, "fresh", 5, 60)
	if n := rl.Len(); n != 1 {
		t.Fatalf("expected expired windows swept, got %d", n)
	}

	capped := NewRateLimiter()
	capped.MaxKeys = 10
	for i := 0; i < 50; i++ {
		_ = capped.Hit(nil, "c"+strconv.Itoa(i), 5, 60)
	}
	if n := capped.Len(); n > 10 {
		t.Fatalf("expected at most 10 windows, got %d", n)
	}
	// Zero-value limiter and MaxKeys <= 0 still work.
	var zero RateLimiter
	if err := zero.Hit(nil, "z", 1, 1); err != nil {
		t.Fatal(err)
	}
	zero.makeRoomLocked(time.Now())
}

func TestSessionStoreAmortisedPrune(t *testing.T) {
	store := NewSessionStore()
	first := store.Get(nil, nil)
	first.mu.Lock()
	first.ExpiresAt = time.Now().Add(-time.Minute)
	first.mu.Unlock()
	// Not due yet: the expired session lingers (O(1) allocation).
	_ = store.Get(nil, nil)
	if n := len(store.sessions); n != 2 {
		t.Fatalf("expected no prune before threshold, got %d sessions", n)
	}
	// Reaching the size threshold triggers a sweep.
	store.mu.Lock()
	store.pruneAt = len(store.sessions)
	store.mu.Unlock()
	_ = store.Get(nil, nil)
	if n := len(store.sessions); n != 2 {
		t.Fatalf("expected expired session pruned at threshold, got %d", n)
	}
	if store.pruneAt != minPruneThreshold {
		t.Fatalf("expected pruneAt reset to %d, got %d", minPruneThreshold, store.pruneAt)
	}
}

func TestOAuthStateRequiresType(t *testing.T) {
	secret := []byte("k")
	tok := signOAuthState(oauthStatePayload{Provider: "github", State: "s", Exp: time.Now().Add(time.Minute).Unix()}, secret)
	if _, ok := verifyOAuthState(tok, secret); ok {
		t.Fatal("state without typ accepted")
	}
	tok = signOAuthState(oauthStatePayload{Typ: oauthStateType, Provider: "github", State: "s", Exp: time.Now().Add(time.Minute).Unix()}, secret)
	if _, ok := verifyOAuthState(tok, secret); !ok {
		t.Fatal("valid state rejected")
	}
}
