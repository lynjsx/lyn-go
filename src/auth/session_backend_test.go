package auth_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
	"github.com/lynjsx/lyn-go/src/cache"
)

var sessionSecret = []byte("0123456789abcdef0123456789abcdef")

// browser keeps the cookies of one visitor and sends them to mgr() as the app does, with the request and the
// answer in the context. mgr is called per request: a new Manager each time is another process.
type browser struct {
	t       *testing.T
	cookies map[string]string
}

func (b *browser) visit(m *auth.Manager, page func(w http.ResponseWriter, r *http.Request)) *httptest.ResponseRecorder {
	b.t.Helper()
	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "http://example.test/", nil)
	for name, v := range b.cookies {
		r.AddCookie(&http.Cookie{Name: name, Value: v})
	}
	r = r.WithContext(lyn.WithHTTP(r.Context(), w, r))
	page(w, r)
	seen := map[string]bool{}
	for _, c := range w.Result().Cookies() {
		if seen[c.Name] {
			b.t.Errorf("the answer sets %s twice", c.Name)
		}
		seen[c.Name] = true
		if !c.HttpOnly || c.SameSite != http.SameSiteLaxMode {
			b.t.Errorf("cookie %s: HttpOnly %v, SameSite %v", c.Name, c.HttpOnly, c.SameSite)
		}
		if c.MaxAge < 0 {
			delete(b.cookies, c.Name)
		} else {
			b.cookies[c.Name] = c.Value
		}
	}
	return w
}

func newBrowser(t *testing.T) *browser { return &browser{t: t, cookies: map[string]string{}} }

// savedSessions returns, for every place sessions can be saved, what makes a Manager of a new process.
func savedSessions(t *testing.T) map[string]func() *auth.Manager {
	memory, dir := cache.NewMemoryStore(), t.TempDir()
	with := func(set func(s *auth.SessionStore)) func() *auth.Manager {
		return func() *auth.Manager {
			m := auth.NewManager(nil)
			m.Sessions = auth.NewSessionStore()
			set(m.Sessions)
			return m
		}
	}
	return map[string]func() *auth.Manager{
		"store": with(func(s *auth.SessionStore) { s.Backend = memory }),
		"files": with(func(s *auth.SessionStore) { s.Backend = cache.NewFileStore(dir) }),
		"cookie": with(func(s *auth.SessionStore) {
			if err := s.UseCookies(sessionSecret); err != nil {
				t.Fatal(err)
			}
		}),
	}
}

func TestSavedSessionsSurviveARestart(t *testing.T) {
	type cart struct{ Items []int }
	for name, process := range savedSessions(t) {
		t.Run(name, func(t *testing.T) {
			b := newBrowser(t)
			b.visit(process(), func(w http.ResponseWriter, r *http.Request) {
				s := process().Sessions.Get(w, r)
				s.Set("theme", "dark")
				s.Set("cart", cart{Items: []int{1, 2}})
				s.Set("visits", 3)
				s.Flash("notice", "Saved")
			})
			anonymous := b.cookies["lyn_session"]
			var csrf string
			b.visit(process(), func(w http.ResponseWriter, r *http.Request) {
				m := process()
				s := m.Sessions.Lookup(r)
				if s == nil {
					t.Fatal("the session is gone")
				}
				csrf = s.CSRF
				if v, _ := s.GetValue("theme"); v != "dark" {
					t.Errorf("theme: %v", v)
				}
				if c, ok := auth.SessionValue[cart](s, "cart"); !ok || len(c.Items) != 2 {
					t.Errorf("cart: %v %v", c, ok)
				}
				if n, ok := auth.SessionValue[int](s, "visits"); !ok || n != 3 {
					t.Errorf("visits: %v %v", n, ok)
				}
				if _, ok := auth.SessionValue[int](s, "theme"); ok {
					t.Error("a string is no int")
				}
				if v, ok := s.PullFlash("notice"); !ok || v != "Saved" {
					t.Errorf("flash: %v %v", v, ok)
				}
			})
			b.visit(process(), func(w http.ResponseWriter, r *http.Request) {
				m := process()
				if _, ok := m.Sessions.Lookup(r).PullFlash("notice"); ok {
					t.Error("the flash message came twice")
				}
				m.Login(w, r, &auth.User{ID: "7", Email: "ann@example.com", Role: "admin", PasswordHash: "secret-hash", Abilities: []string{"x"}})
			})
			if b.cookies["lyn_session"] == anonymous {
				t.Error("signing in kept the session cookie")
			}
			b.visit(process(), func(w http.ResponseWriter, r *http.Request) {
				m := process()
				u := m.User(r)
				if u == nil || u.ID != "7" || u.Role != "admin" || len(u.Abilities) != 1 {
					t.Fatalf("user after a restart: %+v", u)
				}
				s := m.Sessions.Get(w, r)
				if v, _ := s.GetValue("theme"); v != "dark" {
					t.Errorf("signing in lost the visitor's values: %v", v)
				}
				if s.CSRF == csrf || !s.VerifyCSRF(s.CSRF) {
					t.Error("signing in kept the CSRF token")
				}
				m.ImpersonateSession(w, r, &auth.User{ID: "8"})
			})
			b.visit(process(), func(w http.ResponseWriter, r *http.Request) {
				m := process()
				if u := m.User(r); u == nil || u.ID != "8" {
					t.Errorf("impersonated: %+v", u)
				}
				m.StopImpersonatingSession(w, r)
			})
			// signing in as somebody else drops what the last user left
			b.visit(process(), func(w http.ResponseWriter, r *http.Request) { process().Login(w, r, &auth.User{ID: "9"}) })
			b.visit(process(), func(w http.ResponseWriter, r *http.Request) {
				m := process()
				if u := m.User(r); u == nil || u.ID != "9" {
					t.Errorf("second user: %+v", u)
				}
				if v, ok := m.Sessions.Lookup(r).GetValue("theme"); ok {
					t.Errorf("the last user's values stayed: %v", v)
				}
				m.Logout(w, r)
				if u := m.User(r); u != nil {
					t.Errorf("signed in after Logout in the same request: %+v", u)
				}
			})
			b.visit(process(), func(w http.ResponseWriter, r *http.Request) {
				if u := process().User(r); u != nil {
					t.Errorf("signed in after Logout: %+v", u)
				}
			})
		})
	}
}

func TestLogoutEndsACopiedSessionAndLateWritesDontBringItBack(t *testing.T) {
	process := savedSessions(t)["store"]
	b := newBrowser(t)
	b.visit(process(), func(w http.ResponseWriter, r *http.Request) { process().Login(w, r, &auth.User{ID: "1"}) })
	copied := &browser{t: t, cookies: map[string]string{"lyn_session": b.cookies["lyn_session"]}}
	var slow *auth.Session
	copied.visit(process(), func(w http.ResponseWriter, r *http.Request) { slow = process().Sessions.Lookup(r) })
	b.visit(process(), func(w http.ResponseWriter, r *http.Request) { process().Logout(w, r) })
	slow.Set("late", true) // a request that began before the logout
	copied.visit(process(), func(w http.ResponseWriter, r *http.Request) {
		if u := process().User(r); u != nil {
			t.Errorf("a copied cookie outlived Logout: %+v", u)
		}
	})
}

func TestSavedSessionsExpireAndAreRevoked(t *testing.T) {
	for name, process := range savedSessions(t) {
		t.Run(name, func(t *testing.T) {
			revoked := auth.SharedRevocations(cache.NewMemoryStore())
			b := newBrowser(t)
			b.visit(process(), func(w http.ResponseWriter, r *http.Request) {
				m := process()
				m.Sessions.TTL = 50 * time.Millisecond
				m.Login(w, r, &auth.User{ID: "1"})
			})
			stolen := &browser{t: t, cookies: map[string]string{"lyn_session": b.cookies["lyn_session"]}}
			time.Sleep(60 * time.Millisecond)
			stolen.visit(process(), func(w http.ResponseWriter, r *http.Request) {
				if u := process().User(r); u != nil {
					t.Errorf("an expired session: %+v", u)
				}
			})

			b.visit(process(), func(w http.ResponseWriter, r *http.Request) { process().Login(w, r, &auth.User{ID: "1"}) })
			time.Sleep(2 * time.Millisecond)
			m := process()
			m.Revocations = revoked
			b.visit(m, func(w http.ResponseWriter, r *http.Request) {
				if m.User(r) == nil {
					t.Error("not signed in")
				}
				if err := m.RevokeUserTokens("1"); err != nil {
					t.Fatal(err)
				}
			})
			other := process()
			other.Revocations = revoked
			b.visit(other, func(w http.ResponseWriter, r *http.Request) {
				if u := other.User(r); u != nil {
					t.Errorf("revoked in another process, still signed in: %+v", u)
				}
			})
		})
	}
}

func TestSessionUseExtendsItUpToMaxLifetime(t *testing.T) {
	for name, process := range savedSessions(t) {
		t.Run(name, func(t *testing.T) {
			b := newBrowser(t)
			limited := func() *auth.Manager {
				m := process()
				m.Sessions.TTL, m.Sessions.MaxLifetime = 10*time.Second, 15*time.Second
				return m
			}
			var first, second time.Time
			b.visit(limited(), func(w http.ResponseWriter, r *http.Request) {
				s := limited().Sessions.Get(w, r)
				first = s.ExpiresAt
			})
			time.Sleep(1100 * time.Millisecond)
			b.visit(limited(), func(w http.ResponseWriter, r *http.Request) { limited().Sessions.Get(w, r) })
			b.visit(limited(), func(w http.ResponseWriter, r *http.Request) { second = limited().Sessions.Lookup(r).ExpiresAt })
			if d := second.Sub(first); d < time.Second || d > 4*time.Second {
				t.Errorf("extended by %v", d)
			}
		})
	}
}

// Two requests that change one session at the same time both count.
func TestConcurrentSessionChangesAreKept(t *testing.T) {
	process := savedSessions(t)["files"]
	m := process()
	b := newBrowser(t)
	b.visit(m, func(w http.ResponseWriter, r *http.Request) { m.Sessions.Get(w, r) })
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := httptest.NewRequest("GET", "/", nil)
			r.AddCookie(&http.Cookie{Name: "lyn_session", Value: b.cookies["lyn_session"]})
			m.Sessions.Lookup(r).Set("k"+string(rune('a'+i)), i)
		}()
	}
	wg.Wait()
	b.visit(m, func(w http.ResponseWriter, r *http.Request) {
		if n := len(process().Sessions.Lookup(r).Values); n != 20 {
			t.Errorf("%d of 20 changes were kept", n)
		}
	})
}

// What is stored doesn't let its reader sign in, and a made-up session ID isn't taken over.
func TestStoredSessionsHideTheCookie(t *testing.T) {
	dir := t.TempDir()
	m := auth.NewManager(nil)
	m.Sessions = auth.NewSessionStore()
	m.Sessions.Backend = cache.NewFileStore(dir)
	b := newBrowser(t)
	b.cookies["lyn_session"] = "chosen-by-an-attacker"
	b.visit(m, func(w http.ResponseWriter, r *http.Request) { m.Sessions.Get(w, r) })
	if b.cookies["lyn_session"] == "chosen-by-an-attacker" {
		t.Error("a session ID the visitor made up was used")
	}
	_ = filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if strings.Contains(path, b.cookies["lyn_session"]) {
			t.Errorf("the file name is the cookie: %s", path)
		}
		return nil
	})
}

func TestCookieSessionsAreSealed(t *testing.T) {
	process := savedSessions(t)["cookie"]
	b := newBrowser(t)
	b.visit(process(), func(w http.ResponseWriter, r *http.Request) {
		process().Login(w, r, &auth.User{ID: "1", Email: "ann@example.com"})
	})
	good := b.cookies["lyn_session"]
	open, err := base64.RawURLEncoding.DecodeString(good) // (looking in the base64 text would find any short word by chance)
	if err != nil || len(open) < 50 {
		t.Fatalf("the test can't look into the cookie: %v %s", err, good)
	}
	if bytes.Contains(open, []byte("ann@example.com")) {
		t.Error("the cookie can be read")
	}
	flip := func(i int) string {
		c := byte('A')
		if good[i] == 'A' {
			c = 'B'
		}
		return good[:i] + string(c) + good[i+1:]
	}
	for _, bad := range []string{"", "x", good[:len(good)/2], flip(0), flip(len(good) / 2), good + "AAAA", "!!!"} {
		b.cookies["lyn_session"] = bad
		b.visit(process(), func(_ http.ResponseWriter, r *http.Request) {
			if u := process().User(r); u != nil {
				t.Errorf("a changed cookie signed in: %.20s", bad)
			}
		})
	}
	// another key, another cookie name
	b.cookies = map[string]string{"lyn_session": good, "other": good}
	b.visit(process(), func(_ http.ResponseWriter, r *http.Request) {
		m := process()
		_ = m.Sessions.UseCookies([]byte("another secret, also 32 bytes long"))
		if m.User(r) != nil {
			t.Error("a cookie of another key signed in")
		}
		m = process()
		m.Sessions.CookieName = "other"
		if m.User(r) != nil {
			t.Error("the value of one cookie was accepted as another")
		}
	})
	if err := auth.NewSessionStore().UseCookies([]byte("short")); err == nil {
		t.Error("a short secret was accepted")
	}

	// too much for a cookie: the last good state stays
	b.cookies = map[string]string{"lyn_session": good}
	b.visit(process(), func(w http.ResponseWriter, r *http.Request) {
		process().Sessions.Get(w, r).Set("big", strings.Repeat("x", 5000))
	})
	b.visit(process(), func(_ http.ResponseWriter, r *http.Request) {
		if u := process().User(r); u == nil {
			t.Error("a value that is too large signed the visitor out")
		}
	})
}

type brokenStore struct{ cache.Store }

func (brokenStore) Get(context.Context, string) ([]byte, error) { return nil, errors.New("down") }

// While the store is down nobody is signed in, and the browser keeps its cookie for when it is back.
func TestSessionStoreDown(t *testing.T) {
	process := savedSessions(t)["store"]
	b := newBrowser(t)
	b.visit(process(), func(w http.ResponseWriter, r *http.Request) { process().Login(w, r, &auth.User{ID: "1"}) })
	m := process()
	m.Sessions.Backend = brokenStore{m.Sessions.Backend}
	w := b.visit(m, func(w http.ResponseWriter, r *http.Request) {
		if m.User(r) != nil {
			t.Error("signed in without the store")
		}
		m.Sessions.Get(w, r).Set("a", 1)
	})
	if c := w.Header().Get("Set-Cookie"); c != "" {
		t.Errorf("the visitor's cookie was replaced: %s", c)
	}
	b.visit(process(), func(_ http.ResponseWriter, r *http.Request) {
		if process().User(r) == nil {
			t.Error("signed out after the store came back")
		}
	})
}
