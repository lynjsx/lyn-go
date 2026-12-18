package auth

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hash/fnv"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/cache"
)

// Where sessions are kept: in this process (the default), in a cache.Store (database, Redis, files), or in the
// browser's cookie. The last two survive a restart and are shared by every process.

// sessionTimeout bounds one read or write of the Backend.
const sessionTimeout = 5 * time.Second

// maxCookieSession is what browsers accept for one cookie, with room for its name and attributes.
const maxCookieSession = 3900

// sessionPruner is a Backend that has to be told to drop expired entries nobody asks for.
type sessionPruner interface {
	PruneExpired(ctx context.Context) (int, error)
}

// sessionLocks keep two requests of this process from overwriting each other's change to one session.
type sessionLocks [64]chan struct{}

// savedSession is a session as a Backend or cookie holds it.
type savedSession struct {
	ID        string                     `json:"id"`
	Values    map[string]json.RawMessage `json:"values,omitempty"`
	Flash     map[string]json.RawMessage `json:"flash,omitempty"`
	CSRF      string                     `json:"csrf"`
	ExpiresAt int64                      `json:"exp"` // Unix milliseconds
	CreatedAt int64                      `json:"iat"` // Unix milliseconds
	Secure    bool                       `json:"secure,omitempty"`
}

// UseCookies keeps sessions in the browser's cookie, encrypted and authenticated (AES-256-GCM) with a key made
// from secret: no database, and every process with the same secret can read them. secret needs 32 bytes or more
// (lyn.MinSecretBytes).
//
// The server can't take a cookie back: after Logout, a copy of the old cookie works until it expires. Set a short
// TTL, and call Manager.RevokeUserTokens (with Revocations that all processes share) to end a user's sessions.
func (s *SessionStore) UseCookies(secret []byte) error {
	if len(secret) < lyn.MinSecretBytes {
		return errors.New("auth: UseCookies needs a secret of at least 32 bytes, e.g. from APP_KEY")
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte("lyn-session-cookie.v1"))
	block, err := aes.NewCipher(mac.Sum(nil))
	if err != nil {
		return err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.cookieAEAD = aead
	s.mu.Unlock()
	return nil
}

// inMemory reports whether sessions live in this process.
func (s *SessionStore) inMemory() bool { return s.Backend == nil && s.cookieAEAD == nil }

// backendKey hides the session ID: who can read the database or the files can't sign in with what is there.
func backendKey(id string) string {
	sum := sha256.Sum256([]byte("lyn-session:" + id))
	return "session:" + hex.EncodeToString(sum[:])
}

func (s *SessionStore) backendCtx(r *http.Request) (context.Context, context.CancelFunc) {
	ctx := context.Background()
	if r != nil {
		// The answer may be gone before the session is saved: keep the request's values, not its end.
		ctx = context.WithoutCancel(r.Context())
	}
	return context.WithTimeout(ctx, sessionTimeout)
}

// lockID takes the lock of one session ID and returns what releases it.
func (s *SessionStore) lockID(id string) func() {
	h := fnv.New32a()
	h.Write([]byte(id))
	i := h.Sum32() % uint32(len(s.locks))
	s.mu.Lock()
	if s.locks[i] == nil {
		s.locks[i] = make(chan struct{}, 1)
	}
	l := s.locks[i]
	s.mu.Unlock()
	l <- struct{}{}
	return func() { <-l }
}

// lockSession takes the lock of sess's ID, then sess's own, and returns what releases both. Between them, another
// request can't save the session this one is signing out.
func (s *SessionStore) lockSession(sess *Session) func() {
	for {
		sess.mu.RLock()
		id := sess.ID
		sess.mu.RUnlock()
		release := s.lockID(id)
		sess.mu.Lock()
		if sess.ID == id {
			return func() { sess.mu.Unlock(); release() }
		}
		sess.mu.Unlock() // it got a new ID meanwhile
		release()
	}
}

// cookieValue is the session cookie r carries, or the newer one this request's answer already sets: a page that
// changes the session twice, or signs in and then reads the user, sees its own change.
func (s *SessionStore) cookieValue(w http.ResponseWriter, r *http.Request) string {
	if s.cookieAEAD != nil {
		if w == nil && r != nil {
			w = lyn.ResponseWriter(r.Context())
		}
		if w != nil {
			set := w.Header()["Set-Cookie"]
			for i := len(set) - 1; i >= 0; i-- {
				if v, ok := strings.CutPrefix(set[i], s.CookieName+"="); ok {
					v, _, _ = strings.Cut(v, ";")
					return v
				}
			}
		}
	}
	if r == nil {
		return ""
	}
	c, err := r.Cookie(s.CookieName)
	if err != nil {
		return ""
	}
	return c.Value
}

// load reads the session a cookie names. It returns nil, nil when there is none (any more), and an error when the
// Backend can't tell.
func (s *SessionStore) load(w http.ResponseWriter, r *http.Request, cookie string, now time.Time) (*Session, error) {
	if cookie == "" {
		return nil, nil
	}
	var raw []byte
	if s.cookieAEAD != nil {
		if raw = s.open(cookie); raw == nil {
			return nil, nil
		}
	} else {
		ctx, cancel := s.backendCtx(r)
		defer cancel()
		var err error
		raw, err = s.Backend.Get(ctx, backendKey(cookie))
		if errors.Is(err, cache.ErrMiss) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
	}
	var saved savedSession
	if json.Unmarshal(raw, &saved) != nil || saved.ID == "" || (s.cookieAEAD == nil && saved.ID != cookie) {
		return nil, nil
	}
	if now.UnixMilli() >= saved.ExpiresAt {
		return nil, nil
	}
	sess := &Session{ID: saved.ID, store: s}
	if w == nil && r != nil {
		w = lyn.ResponseWriter(r.Context())
	}
	sess.w, sess.r = w, r
	saved.fill(sess)
	return sess, nil
}

// fill copies what was saved into sess, whose lock the caller holds (or which nobody else has yet).
func (saved *savedSession) fill(sess *Session) {
	sess.Values = make(map[string]any, len(saved.Values))
	for k, v := range saved.Values {
		sess.Values[k] = decodeSessionValue(k, v)
	}
	sess.FlashNext = make(map[string]any, len(saved.Flash))
	for k, v := range saved.Flash {
		sess.FlashNext[k] = decodeSessionValue("", v)
	}
	sess.FlashNow = map[string]any{}
	sess.CSRF = saved.CSRF
	sess.ExpiresAt = time.UnixMilli(saved.ExpiresAt)
	sess.createdAt = time.UnixMilli(saved.CreatedAt)
	sess.secure = saved.Secure
}

func decodeSessionValue(key string, raw json.RawMessage) any {
	if key == sessKeyUser || key == sessKeyImpUser {
		var u *User
		if json.Unmarshal(raw, &u) == nil && u != nil {
			return u
		}
		return nil
	}
	var v any
	_ = json.Unmarshal(raw, &v)
	return v
}

// save writes sess, whose lock the caller holds.
func (s *SessionStore) save(sess *Session) error {
	saved := savedSession{
		ID: sess.ID, CSRF: sess.CSRF, Secure: sess.secure,
		ExpiresAt: sess.ExpiresAt.UnixMilli(), CreatedAt: sess.createdAt.UnixMilli(),
		Values: map[string]json.RawMessage{}, Flash: map[string]json.RawMessage{},
	}
	put := func(into map[string]json.RawMessage, from map[string]any) error {
		for k, v := range from {
			b, err := json.Marshal(v)
			if err != nil {
				return errors.New("value " + k + " can't be written as JSON: " + err.Error())
			}
			into[k] = b
		}
		return nil
	}
	if err := errors.Join(put(saved.Values, sess.Values), put(saved.Flash, sess.FlashNow), put(saved.Flash, sess.FlashNext)); err != nil {
		return err
	}
	raw, err := json.Marshal(saved)
	if err != nil {
		return err
	}
	ttl := time.Until(sess.ExpiresAt)
	if ttl <= 0 {
		return nil
	}
	if s.cookieAEAD == nil {
		ctx, cancel := s.backendCtx(sess.r)
		defer cancel()
		return s.Backend.Put(ctx, backendKey(sess.ID), raw, ttl)
	}
	sealed, err := s.seal(raw)
	if err != nil {
		return err
	}
	if len(sealed) > maxCookieSession {
		return errors.New("the session is too large for a cookie (4 KB): keep less in it, or set a Backend")
	}
	if sess.w == nil {
		return errors.New("a cookie session can only change while a request is answered")
	}
	s.writeCookie(sess.w, sealed, int(ttl.Seconds())+1, s.cookieSecure(sess.r, sess.secure))
	return nil
}

func (s *SessionStore) seal(raw []byte) (string, error) {
	nonce := make([]byte, s.cookieAEAD.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(s.cookieAEAD.Seal(nonce, nonce, raw, []byte(s.CookieName))), nil
}

func (s *SessionStore) open(value string) []byte {
	b, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil || len(b) < s.cookieAEAD.NonceSize() {
		return nil
	}
	n := s.cookieAEAD.NonceSize()
	raw, err := s.cookieAEAD.Open(nil, b[:n], b[n:], []byte(s.CookieName))
	if err != nil {
		return nil
	}
	return raw
}

// change runs fn on sess and saves the result. A session in a Backend is read again first, so a change made by
// another request stays; one that was signed out meanwhile is not brought back.
func (sess *Session) change(fn func()) {
	store := sess.store
	if store == nil {
		sess.mu.Lock()
		defer sess.mu.Unlock()
		fn()
		return
	}
	defer store.lockSession(sess)()
	id := sess.ID
	save := true
	cookie := id
	if store.cookieAEAD != nil {
		cookie = store.cookieValue(sess.w, sess.r)
	}
	fresh, err := store.load(sess.w, sess.r, cookie, time.Now())
	switch {
	case err != nil:
		log.Printf("[lyn] session: %v", err)
		save = false
	case fresh != nil && fresh.ID == id:
		now := sess.FlashNow
		sess.Values, sess.FlashNext, sess.FlashNow = fresh.Values, fresh.FlashNext, now
		sess.CSRF = fresh.CSRF
		if fresh.ExpiresAt.After(sess.ExpiresAt) {
			sess.ExpiresAt = fresh.ExpiresAt
		}
	default:
		save = false // signed out, or expired
	}
	fn()
	if save {
		if err := store.save(sess); err != nil {
			log.Printf("[lyn] session: %v", err)
		}
	}
}

// getSaved is Get for sessions that live in a Backend or cookie.
func (s *SessionStore) getSaved(w http.ResponseWriter, r *http.Request, now time.Time) *Session {
	sess, err := s.load(w, r, s.cookieValue(w, r), now)
	if sess != nil {
		// Extend the session, but don't write it on every request
		if end := s.expiry(sess.createdAt, now); end.Sub(sess.ExpiresAt) > max(s.TTL/20, time.Second) {
			sess.ExpiresAt = end
			sess.change(func() {})
		}
		return sess
	}
	sess = s.newSession(r, now)
	if err != nil {
		// The Backend is down. This request gets a session of its own that nothing keeps; the browser's cookie
		// stays, so the visitor is still signed in when the Backend is back.
		log.Printf("[lyn] session: %v", err)
		return sess
	}
	sess.store, sess.r = s, r
	if sess.w = w; w == nil && r != nil {
		sess.w = lyn.ResponseWriter(r.Context())
	}
	s.pruneBackend(now)
	if s.cookieAEAD == nil || w != nil { // Login calls Get(nil, r) and sets the cookie itself
		if err := s.save(sess); err != nil {
			log.Printf("[lyn] session: %v", err)
		}
	}
	if w != nil && s.cookieAEAD == nil {
		s.writeCookie(w, sess.ID, int(s.TTL.Seconds()), s.cookieSecure(r, sess.secure))
	}
	return sess
}

// regenerateSaved gives sess a new ID. The caller holds sess's lock and has set the new ID.
func (s *SessionStore) regenerateSaved(w http.ResponseWriter, r *http.Request, sess *Session, oldID string) {
	if w != nil {
		sess.w = w
	}
	if r != nil {
		sess.r = r
	}
	if s.cookieAEAD == nil {
		s.deleteSaved(sess.r, oldID)
	}
	if err := s.save(sess); err != nil {
		log.Printf("[lyn] session: %v", err)
	}
}

func (s *SessionStore) deleteSaved(r *http.Request, id string) {
	ctx, cancel := s.backendCtx(r)
	defer cancel()
	if err := s.Backend.Delete(ctx, backendKey(id)); err != nil {
		log.Printf("[lyn] session: %v", err)
	}
}

// pruneBackend drops expired sessions once an hour, in the background.
func (s *SessionStore) pruneBackend(now time.Time) {
	p, ok := s.Backend.(sessionPruner)
	if !ok {
		return
	}
	s.mu.Lock()
	due := now.Sub(s.lastPrune) >= time.Hour
	if due {
		s.lastPrune = now
	}
	s.mu.Unlock()
	if due {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			if _, err := p.PruneExpired(ctx); err != nil {
				log.Printf("[lyn] session: %v", err)
			}
		}()
	}
}

// SessionValue reads a value of type T from a session. With a Backend or cookie, values are stored as JSON, so
// GetValue returns a number as float64 and a struct as a map; SessionValue returns them as they were set.
func SessionValue[T any](sess *Session, key string) (T, bool) {
	var out T
	v, ok := sess.GetValue(key)
	if !ok {
		return out, false
	}
	if t, ok := v.(T); ok {
		return t, true
	}
	b, err := json.Marshal(v)
	if err != nil || json.Unmarshal(b, &out) != nil {
		var zero T
		return zero, false
	}
	return out, true
}

// SharedRevocations keeps the cut-offs of RevokeUserTokens in a cache.Store, so every process sees them and they
// survive a restart: auth.Default.Revocations = auth.SharedRevocations(cache.NewDatabaseStore(conn, "_lyn_revocations")).
func SharedRevocations(store cache.Store) RevocationStore { return sharedRevocations{store} }

type sharedRevocations struct{ store cache.Store }

func (s sharedRevocations) RevokeUser(userID string, at time.Time) error {
	ctx, cancel := context.WithTimeout(context.Background(), sessionTimeout)
	defer cancel()
	return cache.PutOn(ctx, s.store, "revoked:"+userID, at.UnixMilli(), 0)
}

func (s sharedRevocations) RevokedAt(userID string) (time.Time, error) {
	ctx, cancel := context.WithTimeout(context.Background(), sessionTimeout)
	defer cancel()
	ms, ok, err := cache.GetOn[int64](ctx, s.store, "revoked:"+userID)
	if err != nil || !ok {
		return time.Time{}, err
	}
	return time.UnixMilli(ms), nil
}
