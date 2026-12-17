package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
)

// withCookies returns a request carrying the cookies w set.
func withCookies(w *httptest.ResponseRecorder) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	for _, c := range w.Result().Cookies() {
		if c.Value != "" {
			r.AddCookie(c)
		}
	}
	return r
}

func newRound2Manager(users ...*User) *Manager {
	m := NewManager(NewMemoryUserProvider(users...))
	m.Sessions = NewSessionStore()
	m.RateLimiter = NewRateLimiter()
	return m
}

// H-45: the process-wide Impersonate override signs every anonymous visitor in, so it must be inert
// in production.
func TestH45GlobalImpersonationIgnoredInProduction(t *testing.T) {
	t.Setenv("APP_ENV", "production")
	m := newRound2Manager()
	m.Impersonate(&User{ID: "1", Role: "admin"})
	if u := m.User(httptest.NewRequest(http.MethodGet, "/", nil)); u != nil {
		t.Fatalf("anonymous production request was signed in as %q", u.ID)
	}
	if u := m.ImpersonatedUser(); u != nil {
		t.Fatalf("ImpersonatedUser() = %q in production", u.ID)
	}
}

// H-53: an impersonation must end with the account that started it.
func TestH53SessionImpersonationEndsWhenImpersonatorIsDeleted(t *testing.T) {
	admin := &User{ID: "a", Email: "admin@example.com", Role: "admin"}
	victim := &User{ID: "v", Email: "victim@example.com"}
	m := newRound2Manager(admin, victim)
	w := httptest.NewRecorder()
	m.Login(w, httptest.NewRequest(http.MethodPost, "/login", nil), admin)
	r := withCookies(w)
	m.ImpersonateSession(httptest.NewRecorder(), r, victim)
	if u := m.User(r); u == nil || u.ID != "v" {
		t.Fatalf("impersonation should be active, got %v", u)
	}
	m.Provider = NewMemoryUserProvider(victim) // the administrator's account was deleted
	if u := m.User(r); u != nil {
		t.Fatalf("deleted administrator still acts as %q", u.ID)
	}
}

// H-53: signing in as somebody else on the same browser must not inherit the previous user's session data.
func TestH53LoginAsAnotherUserDropsPreviousSessionData(t *testing.T) {
	alice, bob, victim := &User{ID: "alice"}, &User{ID: "bob"}, &User{ID: "v"}
	m := newRound2Manager(alice, bob, victim)
	w := httptest.NewRecorder()
	m.Login(w, httptest.NewRequest(http.MethodPost, "/login", nil), alice)
	r := withCookies(w)
	m.Sessions.Lookup(r).Set("mfa_passed", true)
	m.ImpersonateSession(httptest.NewRecorder(), r, victim)

	w2 := httptest.NewRecorder()
	m.Login(w2, r, bob)
	r2 := withCookies(w2)
	if u := m.User(r2); u == nil || u.ID != "bob" {
		t.Fatalf("logged in as bob but acting as %+v", u)
	}
	if _, ok := m.Sessions.Lookup(r2).GetValue("mfa_passed"); ok {
		t.Fatal("bob inherited alice's session values")
	}
}

// An anonymous visitor's data (a cart, say) survives signing in.
func TestLoginKeepsAnonymousSessionData(t *testing.T) {
	bob := &User{ID: "bob"}
	m := newRound2Manager(bob)
	w := httptest.NewRecorder()
	m.Sessions.Get(w, httptest.NewRequest(http.MethodGet, "/", nil)).Set("cart", 3)
	w2 := httptest.NewRecorder()
	m.Login(w2, withCookies(w), bob)
	if v, _ := m.Sessions.Lookup(withCookies(w2)).GetValue("cart"); v != 3 {
		t.Fatalf("cart = %v, want 3", v)
	}
}

// H-53: a session that keeps being used must still end one day.
func TestH53SessionHasAnAbsoluteLifetime(t *testing.T) {
	s := NewSessionStore()
	w := httptest.NewRecorder()
	s.Get(w, httptest.NewRequest(http.MethodGet, "/", nil))
	r := withCookies(w)
	sess := s.Lookup(r)
	sess.mu.Lock()
	born := sess.ExpiresAt.Add(-s.TTL)
	sess.mu.Unlock()
	// 31 days of hourly use.
	for now := born; now.Before(born.Add(31 * 24 * time.Hour)); now = now.Add(time.Hour) {
		if sess = s.getAt(nil, r, now); sess.ID != r.Cookies()[0].Value {
			return // expired and replaced
		}
	}
	t.Fatal("a session used every hour never expires")
}

// H-38/H-47: one IPv6 customer owns a whole /64, so a per-address limit is no limit.
func TestH45RateLimitGroupsIPv6ByNetwork(t *testing.T) {
	m := newRound2Manager()
	rl := &lyn.RateLimitMeta{Max: 2, DecaySeconds: 60}
	hit := func(addr string) error {
		r := httptest.NewRequest(http.MethodPost, "/", nil)
		r.RemoteAddr = addr
		return m.Enforce(nil, r, "login", nil, rl, nil)
	}
	_ = hit("[2001:db8:1:2::1]:1000")
	_ = hit("[2001:db8:1:2::2]:1000")
	if err := hit("[2001:db8:1:2:ffff::3]:1000"); err == nil {
		t.Fatal("a new address in the same /64 got a fresh rate-limit window")
	}
	if err := hit("[2001:db8:1:3::1]:1000"); err != nil {
		t.Fatalf("another /64 must have its own window: %v", err)
	}
}

// H-45: a display name must not shadow somebody else's email address.
func TestH45MemoryProviderNameCannotShadowAnEmail(t *testing.T) {
	p := NewMemoryUserProvider(
		&User{ID: "attacker", Email: "attacker@example.com", Name: "victim@example.com"},
		&User{ID: "victim", Email: "victim@example.com", Name: "Victim"},
	)
	if u, _ := p.FindByEmail("victim@example.com"); u == nil || u.ID != "victim" {
		t.Fatalf("FindByEmail(victim) = %+v", u)
	}
	if u, _ := p.FindByEmail("Victim"); u == nil || u.ID != "victim" {
		t.Fatalf("lookup by name should still work, got %+v", u)
	}
}

// H-49: an account without a password must not be told apart from a wrong password by timing.
func TestH49AttemptSpendsTheSameWorkWithoutAPasswordHash(t *testing.T) {
	hash, err := HashPassword("right")
	if err != nil {
		t.Fatal(err)
	}
	m := newRound2Manager(&User{ID: "1", Email: "pw@example.com", PasswordHash: hash}, &User{ID: "2", Email: "oauth@example.com"})
	_ = getDummyHash()
	cost := func(email string) time.Duration {
		best := time.Hour
		for i := 0; i < 3; i++ {
			t0 := time.Now()
			_, _ = m.Attempt(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", nil), email, "wrong")
			best = min(best, time.Since(t0))
		}
		return best
	}
	if pw, oauth := cost("pw@example.com"), cost("oauth@example.com"); oauth < pw/4 {
		t.Fatalf("no-password account answered in %v, a password account in %v", oauth, pw)
	}
}
