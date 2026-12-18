package integration

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/src/auth"
	"github.com/lynjsx/lyn-go/src/cache"
)

// TestDatabaseSessions signs in on one process and reads the user on another, through the same database.
func TestDatabaseSessions(t *testing.T) {
	forEachEngine(t, func(t *testing.T, e engine) {
		reset(t, e.open(t), "it_sessions", "it_revocations")
		process := func() *auth.Manager {
			conn := e.open(t)
			m := auth.NewManager(nil)
			m.Sessions = auth.NewSessionStore()
			m.Sessions.Backend = cache.NewDatabaseStore(conn, "it_sessions")
			m.Revocations = auth.SharedRevocations(cache.NewDatabaseStore(conn, "it_revocations"))
			return m
		}
		a, b := process(), process()
		w := httptest.NewRecorder()
		a.Login(w, httptest.NewRequest("GET", "/", nil), &auth.User{ID: "1", Role: "admin"})
		r := httptest.NewRequest("GET", "/", nil)
		for _, c := range w.Result().Cookies() {
			r.AddCookie(&http.Cookie{Name: c.Name, Value: c.Value})
		}
		if u := b.User(r); u == nil || u.Role != "admin" {
			t.Fatalf("the other process: %+v", u)
		}
		b.Sessions.Lookup(r).Set("theme", "dark")
		if v, _ := a.Sessions.Lookup(r).GetValue("theme"); v != "dark" {
			t.Errorf("theme: %v", v)
		}
		time.Sleep(5 * time.Millisecond)
		if err := b.RevokeUserTokens("1"); err != nil {
			t.Fatal(err)
		}
		if u := a.User(r); u != nil {
			t.Errorf("revoked elsewhere, still signed in: %+v", u)
		}
		store := a.Sessions.Backend.(*cache.DatabaseStore)
		ctx := ctxT(t, time.Minute)
		if err := store.Put(ctx, "old", []byte("x"), time.Second); err != nil {
			t.Fatal(err)
		}
		waitFor(t, 10*time.Second, "the expired entry to be pruned", func() bool {
			n, err := store.PruneExpired(ctx)
			return err == nil && n == 1
		})
		if n := countRows(t, store.Conn, "it_sessions"); n != 1 {
			t.Errorf("%d sessions left, want the live one", n)
		}
	})
}
