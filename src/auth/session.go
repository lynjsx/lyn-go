package auth

import (
	"crypto/cipher"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/cache"
)

// Session represents a per-browser HTTP session with CSRF protection and flash data.
type Session struct {
	mu        sync.RWMutex
	ID        string
	Values    map[string]any
	FlashNext map[string]any
	FlashNow  map[string]any
	CSRF      string
	ExpiresAt time.Time
	createdAt time.Time // when the session ID was issued; MaxLifetime counts from here
	secure    bool      // whether the session was created over HTTPS (used when no request is at hand)

	// Of a session that lives in a Backend or cookie: where to save it, and the request that read it.
	store *SessionStore
	w     http.ResponseWriter
	r     *http.Request
}

// CookieSecureMode selects how the session cookie's Secure attribute is decided.
type CookieSecureMode int

const (
	// SecureAuto (default) marks the cookie Secure when the request arrived over TLS or carries
	// `X-Forwarded-Proto: https` (TLS-terminating proxy).
	SecureAuto CookieSecureMode = iota
	// SecureAlways always marks the cookie Secure.
	SecureAlways
	// SecureNever never marks the cookie Secure (explicit opt-out, e.g. plain-HTTP intranet apps).
	SecureNever
)

// SessionStore manages HTTP cookie sessions (thread-safe): in memory, or in Backend, or in the cookie itself
// (UseCookies).
type SessionStore struct {
	mu         sync.RWMutex
	sessions   map[string]*Session
	CookieName string
	// TTL ends a session that has not been used for this long.
	TTL time.Duration
	// MaxLifetime ends a session this long after its ID was issued (sign-in issues a new ID), however
	// often it is used, so a stolen cookie can't be kept alive forever. 0 means no limit.
	MaxLifetime time.Duration
	// Secure forces the Secure cookie attribute on (equivalent to SecureMode = SecureAlways).
	Secure bool
	// SecureMode decides the Secure attribute when Secure is false (default SecureAuto).
	SecureMode CookieSecureMode
	// Backend keeps sessions in a store that outlives the process and that several processes can share, such as
	// cache.NewDatabaseStore(conn, "_lyn_sessions"), cache.NewRedisStore(...) or cache.NewFileStore(dir). nil:
	// in memory. Set it before the app starts, and change sessions with Set, Delete and Flash (a change made in
	// the Values map directly isn't saved).
	Backend cache.Store

	cookieAEAD cipher.AEAD // set by UseCookies
	locks      sessionLocks

	pruneAt   int
	lastPrune time.Time
}

const minPruneThreshold = 1024

// DefaultSessionMaxLifetime is NewSessionStore's MaxLifetime.
const DefaultSessionMaxLifetime = 30 * 24 * time.Hour

// expiry returns when a session created at createdAt and used now ends.
func (s *SessionStore) expiry(createdAt, now time.Time) time.Time {
	end := now.Add(s.TTL)
	if s.MaxLifetime > 0 {
		if last := createdAt.Add(s.MaxLifetime); last.Before(end) {
			return last
		}
	}
	return end
}

// isHTTPS reports whether r arrived over TLS directly or via a TLS-terminating proxy.
func isHTTPS(r *http.Request) bool {
	if r == nil {
		return false
	}
	if r.TLS != nil {
		return true
	}
	proto, _, _ := strings.Cut(r.Header.Get("X-Forwarded-Proto"), ",")
	return strings.EqualFold(strings.TrimSpace(proto), "https")
}

func (s *SessionStore) cookieSecure(r *http.Request, hint bool) bool {
	if s.Secure {
		return true
	}
	switch s.SecureMode {
	case SecureAlways:
		return true
	case SecureNever:
		return false
	}
	if lyn.IsProduction() {
		// TLS is usually terminated by a proxy in production: never send the session id in clear.
		return true
	}
	if r != nil {
		return isHTTPS(r)
	}
	return hint
}

// DefaultSessions is the package-level SessionStore.
var DefaultSessions = NewSessionStore()

// NewSessionStore creates a new SessionStore.
func NewSessionStore() *SessionStore {
	return &SessionStore{
		sessions:    make(map[string]*Session),
		CookieName:  "lyn_session",
		TTL:         24 * time.Hour,
		MaxLifetime: DefaultSessionMaxLifetime,
	}
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// Lookup returns the existing valid Session for r, or nil if absent or expired,
// without allocating or storing a new session.
func (s *SessionStore) Lookup(r *http.Request) *Session {
	if r == nil {
		return nil
	}
	now := time.Now()
	if !s.inMemory() {
		sess, err := s.load(nil, r, s.cookieValue(nil, r), now)
		if err != nil {
			log.Printf("[lyn] session: %v", err) // nobody is signed in while the Backend can't tell
		}
		return sess
	}
	c, err := r.Cookie(s.CookieName)
	if err != nil || c.Value == "" {
		return nil
	}
	s.mu.RLock()
	sess, ok := s.sessions[c.Value]
	s.mu.RUnlock()
	if !ok {
		return nil
	}
	sess.mu.RLock()
	expired := !now.Before(sess.ExpiresAt)
	sess.mu.RUnlock()
	if expired {
		return nil
	}
	return sess
}

// PruneExpired removes all expired sessions from the store and returns the number removed.
func (s *SessionStore) PruneExpired() int {
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pruneExpiredLocked(now)
}

func (s *SessionStore) pruneExpiredLocked(now time.Time) int {
	s.lastPrune = now
	defer func() {
		s.pruneAt = 2 * len(s.sessions)
		if s.pruneAt < minPruneThreshold {
			s.pruneAt = minPruneThreshold
		}
	}()
	removed := 0
	for id, sess := range s.sessions {
		sess.mu.RLock()
		expired := !now.Before(sess.ExpiresAt)
		sess.mu.RUnlock()
		if expired {
			delete(s.sessions, id)
			removed++
		}
	}
	return removed
}

// Get loads or creates the Session for r, writing the HttpOnly SameSite=Lax cookie if new.
func (s *SessionStore) Get(w http.ResponseWriter, r *http.Request) *Session {
	return s.getAt(w, r, time.Now())
}

func (s *SessionStore) getAt(w http.ResponseWriter, r *http.Request, now time.Time) *Session {
	if !s.inMemory() {
		return s.getSaved(w, r, now)
	}
	var sid string
	if r != nil {
		if c, err := r.Cookie(s.CookieName); err == nil && c.Value != "" {
			sid = c.Value
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if sid != "" {
		if sess, ok := s.sessions[sid]; ok {
			sess.mu.Lock()
			valid := now.Before(sess.ExpiresAt)
			if valid {
				sess.ExpiresAt = s.expiry(sess.createdAt, now)
			}
			sess.mu.Unlock()
			if valid {
				return sess
			}
		}
	}

	// Amortised pruning: only sweep when the store doubled since the last sweep or a minute passed,
	// so allocating a session is O(1) on average instead of O(n) under the global lock.
	if len(s.sessions) >= s.pruneAt || now.Sub(s.lastPrune) >= time.Minute {
		s.pruneExpiredLocked(now)
	}

	sess := s.newSession(r, now)
	s.sessions[sess.ID] = sess
	if w != nil {
		s.writeCookie(w, sess.ID, int(s.TTL.Seconds()), s.cookieSecure(r, sess.secure))
	}
	return sess
}

func (s *SessionStore) newSession(r *http.Request, now time.Time) *Session {
	return &Session{
		ID:        randomHex(32),
		Values:    make(map[string]any),
		FlashNext: make(map[string]any),
		FlashNow:  make(map[string]any),
		CSRF:      randomHex(24),
		ExpiresAt: s.expiry(now, now),
		createdAt: now,
		secure:    isHTTPS(r),
	}
}

// Regenerate rotates the session ID (mitigating session fixation on login).
func (s *SessionStore) Regenerate(w http.ResponseWriter, sess *Session) {
	s.regenerate(w, nil, sess)
}

func (s *SessionStore) regenerate(w http.ResponseWriter, r *http.Request, sess *Session) {
	if !s.inMemory() {
		defer s.lockSession(sess)()
		oldID := sess.ID
		sess.ID, sess.CSRF, sess.createdAt = randomHex(32), randomHex(24), time.Now()
		sess.ExpiresAt = s.expiry(sess.createdAt, sess.createdAt)
		if r != nil {
			sess.secure = isHTTPS(r)
		}
		if sess.store == nil {
			return // read while the Backend was down: nothing to rotate
		}
		s.regenerateSaved(w, r, sess, oldID)
		if w != nil && s.cookieAEAD == nil {
			s.writeCookie(w, sess.ID, int(s.TTL.Seconds()), s.cookieSecure(r, sess.secure))
		}
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sess.mu.Lock()
	delete(s.sessions, sess.ID)
	sess.ID = randomHex(32)
	sess.CSRF = randomHex(24)
	sess.createdAt = time.Now()
	sess.ExpiresAt = s.expiry(sess.createdAt, sess.createdAt)
	newID := sess.ID
	if r != nil {
		sess.secure = isHTTPS(r)
	}
	hint := sess.secure
	sess.mu.Unlock()
	s.sessions[newID] = sess
	if w != nil {
		s.writeCookie(w, newID, int(s.TTL.Seconds()), s.cookieSecure(r, hint))
	}
}

// Destroy deletes the session and clears the browser cookie.
func (s *SessionStore) Destroy(w http.ResponseWriter, sess *Session) {
	hint := false
	if sess != nil && !s.inMemory() {
		unlock := s.lockSession(sess)
		hint = sess.secure
		if sess.store != nil && s.cookieAEAD == nil {
			s.deleteSaved(sess.r, sess.ID)
		}
		sess.store = nil // a later Set must not bring it back
		unlock()
	} else if sess != nil {
		s.mu.Lock()
		sess.mu.RLock()
		id := sess.ID
		hint = sess.secure
		sess.mu.RUnlock()
		delete(s.sessions, id)
		s.mu.Unlock()
	}
	if w != nil {
		s.writeCookie(w, "", -1, s.cookieSecure(nil, hint))
	}
}

func (s *SessionStore) writeCookie(w http.ResponseWriter, val string, maxAge int, secure bool) {
	if s.cookieAEAD != nil {
		// One answer may change the session several times: only the last cookie counts
		set := w.Header()["Set-Cookie"]
		kept := make([]string, 0, len(set)+1)
		for _, c := range set {
			if !strings.HasPrefix(c, s.CookieName+"=") {
				kept = append(kept, c)
			}
		}
		if len(kept) == 0 {
			w.Header().Del("Set-Cookie")
		} else {
			w.Header()["Set-Cookie"] = kept
		}
	}
	http.SetCookie(w, &http.Cookie{
		Name:     s.CookieName,
		Value:    val,
		Path:     "/",
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   maxAge,
	})
}

// Set stores a key-value pair in the session in a thread-safe manner.
func (sess *Session) Set(k string, v any) {
	if sess == nil {
		return
	}
	sess.change(func() {
		if sess.Values == nil {
			sess.Values = make(map[string]any)
		}
		sess.Values[k] = v
	})
}

// GetValue retrieves a value from the session in a thread-safe manner.
func (sess *Session) GetValue(k string) (any, bool) {
	if sess == nil {
		return nil, false
	}
	sess.mu.RLock()
	v, ok := sess.Values[k]
	sess.mu.RUnlock()
	return v, ok
}

// clear drops every stored and flashed value.
func (sess *Session) clear() {
	sess.change(func() {
		sess.Values = make(map[string]any)
		sess.FlashNext = make(map[string]any)
		sess.FlashNow = make(map[string]any)
	})
}

// Delete removes a key from the session in a thread-safe manner.
func (sess *Session) Delete(k string) {
	if sess == nil {
		return
	}
	if sess.store != nil {
		if _, ok := sess.GetValue(k); !ok {
			return // nothing to save
		}
	}
	sess.change(func() { delete(sess.Values, k) })
}

// VerifyCSRF checks token against the session CSRF token in constant time.
func (sess *Session) VerifyCSRF(token string) bool {
	if sess == nil || token == "" {
		return false
	}
	sess.mu.RLock()
	csrf := sess.CSRF
	sess.mu.RUnlock()
	if csrf == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(csrf), []byte(token)) == 1
}

// Flash stores a one-request message for the next request.
func (sess *Session) Flash(key string, val any) {
	sess.change(func() {
		if sess.FlashNext == nil {
			sess.FlashNext = make(map[string]any)
		}
		sess.FlashNext[key] = val
	})
}

// PullFlash reads and consumes a flashed value.
func (sess *Session) PullFlash(key string) (any, bool) {
	if sess.store != nil {
		sess.mu.RLock()
		_, now := sess.FlashNow[key]
		_, next := sess.FlashNext[key]
		sess.mu.RUnlock()
		if !now && !next {
			return nil, false // nothing to save
		}
	}
	var val any
	found := false
	sess.change(func() {
		for _, from := range []map[string]any{sess.FlashNow, sess.FlashNext} {
			if v, ok := from[key]; ok {
				delete(from, key)
				val, found = v, true
				return
			}
		}
	})
	return val, found
}
