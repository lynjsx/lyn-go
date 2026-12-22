package dev

import (
	"database/sql/driver"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/lynjsx/lyn-go/src/auth"
)

// The form of the CRUD generator offers the app's own tables, and answers without a database too.
func TestStudioCatalogListsTheAppsTables(t *testing.T) {
	s := contractStudio(t)
	tables := func() []any {
		t.Helper()
		code, m, w := callStudio(t, s, "GET", "ui/catalog", "", nil)
		list, ok := m["tables"].([]any)
		if code != 200 || !ok || len(m["catalog"].([]any)) == 0 {
			t.Fatalf("%d %s", code, w.Body.String())
		}
		return list
	}
	fail := false
	s.DB = fnDB(t, "fnpostgres", func(q string, _ []driver.NamedValue) ([]string, [][]driver.Value, error) {
		if fail {
			return nil, nil, errors.New("connection refused")
		}
		return []string{"name"}, [][]driver.Value{{"_lyn_jobs"}, {"order-items"}, {"users"}}, nil
	})
	if got := tables(); len(got) != 2 || got[0] != "order-items" || got[1] != "users" {
		t.Errorf("tables: %v", got)
	}
	fail = true
	if got := tables(); len(got) != 0 {
		t.Errorf("tables of a database that is gone: %v", got)
	}
}

func TestBinaryValuesSaySo(t *testing.T) {
	for in, want := range map[string]string{
		"\xff":                          "binary, 1 bytes: 0xff",
		strings.Repeat("\xab", 32):      "binary, 32 bytes: 0x" + strings.Repeat("ab", 32),
		strings.Repeat("\xab", 1234567): "binary, 1,234,567 bytes: 0x" + strings.Repeat("ab", 32) + "...",
		strings.Repeat("\xab", 1000):    "binary, 1,000 bytes: 0x" + strings.Repeat("ab", 32) + "...",
	} {
		if got := binaryText(in); got != want {
			t.Errorf("%d bytes: %s", len(in), got)
		}
	}
}

func TestStudioRemoteActionsNeedAFile(t *testing.T) {
	s := contractStudio(t)
	if code, m, _ := callStudio(t, s, "GET", "ui/remote/preview?file=%20", "", nil); code != 400 || !strings.Contains(m["error"].(string), "File parameter") {
		t.Errorf("preview: %d %v", code, m)
	}
	for _, q := range []string{"", "?file=components/a.lyng", "?demo=demos/a.lyng"} {
		r := httptest.NewRequest("GET", "http://localhost/_lyn/studio/api/ui/remote/demo"+q, nil)
		r.RemoteAddr = "127.0.0.1:1"
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != 400 || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/plain") || !strings.Contains(w.Header().Get("Content-Security-Policy"), "sandbox") {
			t.Errorf("demo%s: %d %v", q, w.Code, w.Header())
		}
	}
}

// Accounts of the users table are read again on every request: a deletion, a demotion, a new password or a database
// that is gone ends what the session may do.
func TestAdminAccountsOfTheUsersTable(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	var mu sync.Mutex
	type account struct{ role, hash string }
	users := map[any]account{}
	down := false
	hash := mustHash(t, "right-password")
	set := func(id any, a *account) {
		mu.Lock()
		defer mu.Unlock()
		if a == nil {
			delete(users, id)
		} else {
			users[id] = *a
		}
	}
	conn := fnDB(t, "fnpostgres", func(q string, args []driver.NamedValue) ([]string, [][]driver.Value, error) {
		mu.Lock()
		defer mu.Unlock()
		if down {
			return nil, nil, errors.New("connection refused")
		}
		if isTableList(q) {
			return []string{"name"}, [][]driver.Value{{"users"}}, nil
		}
		var rows [][]driver.Value
		for id, u := range users {
			if strings.Contains(q, `"id" =`) {
				if _, number := id.(int64); number != (func() bool { _, n := args[0].Value.(int64); return n })() {
					return nil, nil, errors.New("operator does not exist: bigint = text")
				}
				if args[0].Value != id {
					continue
				}
			}
			rows = append(rows, []driver.Value{id, "Ada", "ada@example.com", u.role, u.hash})
		}
		return []string{"id", "name", "email", "role", "password_hash"}, rows, nil
	})
	for _, id := range []any{int64(7), "0f8b-uuid"} {
		set(id, &account{"admin", hash})
		mgr := auth.NewManager(nil)
		mgr.Sessions = auth.NewSessionStore()
		a := parityAdmin(t, AdminOptions{Auth: mgr, DB: conn}, nil)
		w := httptest.NewRecorder()
		a.ServeHTTP(w, mkAdminReq(http.MethodPost, "/_lyn/admin/api/login", map[string]any{"email": "ada@example.com", "password": "right-password"}, true))
		cookies := w.Result().Cookies()
		if w.Code != 200 || len(cookies) == 0 {
			t.Fatalf("%v: sign-in = %d %s", id, w.Code, w.Body.String())
		}
		status := func() int {
			return r2Do(a, mkAdminReq(http.MethodGet, "/_lyn/admin/api/schema", nil, true), cookies).Code
		}
		if got := status(); got != 200 {
			t.Errorf("%v: signed in = %d", id, got)
		}
		set(id, &account{"member", hash})
		if got := status(); got != 403 {
			t.Errorf("%v: demoted = %d", id, got)
		}
		set(id, &account{"admin", "pbkdf2$other"})
		if got := status(); got != 401 {
			t.Errorf("%v: another password = %d", id, got)
		}
		set(id, &account{"admin", hash})
		mu.Lock()
		down = true
		mu.Unlock()
		if got := status(); got != 401 && got != 403 {
			t.Errorf("%v: the database is gone = %d", id, got)
		}
		mu.Lock()
		down = false
		mu.Unlock()
		set(id, nil)
		if got := status(); got != 401 {
			t.Errorf("%v: deleted = %d", id, got)
		}
	}
}
