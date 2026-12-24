package dev

import (
	"bytes"
	"context"
	"database/sql/driver"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
	"github.com/lynjsx/lyn-go/src/db"
)

const driverSays = "dial tcp 10.1.2.3:5432: connection refused (password=S3cret-pw)"

// closedDB is a database with a users table whose parts can fail: "" (nothing), "all", or "rows" (the list of the
// tables can still be read, the accounts can't).
func closedDB(t *testing.T, fail *string, users ...[]driver.Value) *db.Connection {
	return fnDB(t, "fnsqlite", func(q string, args []driver.NamedValue) ([]string, [][]driver.Value, error) {
		if *fail == "all" || *fail == "rows" && !isTableList(q) {
			return nil, nil, errors.New(driverSays)
		}
		if isTableList(q) {
			return []string{"name"}, [][]driver.Value{{"users"}}, nil
		}
		if strings.Contains(q, `"users"`) {
			var found [][]driver.Value
			for _, u := range users {
				if len(args) == 0 || args[0].Value == u[0] || args[0].Value == u[1] {
					found = append(found, u)
				}
			}
			return []string{"id", "email", "role", "password_hash"}, found, nil
		}
		return nil, nil, nil
	})
}

func closedConsole(t *testing.T, conn *db.Connection, o AdminOptions) *Admin {
	t.Helper()
	mgr := auth.NewManager(nil)
	o.Auth, o.DB, o.Permissions = mgr, conn, auth.NewPermissionManager(mgr)
	o.Permissions.SetDB(conn)
	if o.AllowLoopbackDev == nil {
		o.AllowLoopbackDev = lyn.BoolPtr(true)
	}
	a, err := NewAdmin(t.TempDir(), lyn.NewApp(), o)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func clearAdminEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{"LYN_ADMIN_PASSWORD", "LYN_ADMIN_PASSWORD_HASH", "LYN_ADMIN_EMAIL", "LYN_ADMIN_USER"} {
		t.Setenv(k, "")
	}
}

// captureLog collects the log.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var out bytes.Buffer
	old := log.Writer()
	log.SetOutput(&out)
	t.Cleanup(func() { log.SetOutput(old) })
	return &out
}

func ask(a *Admin, method, path string, body any, cookie string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r := mkAdminReq(method, "/_lyn/admin"+path, body, strings.HasPrefix(path, "/api/"))
	if cookie != "" {
		r.Header.Set("Cookie", cookie)
	}
	a.ServeHTTP(w, r)
	return w
}

// While the accounts can't be read nobody gets in, the developer included: "no accounts" would open the console.
func TestAdminStaysClosedWhileAccountsCannotBeRead(t *testing.T) {
	clearAdminEnv(t)
	hash := mustHash(t, "hunter2-hunter2")
	fail := ""
	out := captureLog(t)
	a := closedConsole(t, closedDB(t, &fail, []driver.Value{"1", "ada@example.com", "admin", hash}), AdminOptions{})
	signIn := map[string]any{"email": "ada@example.com", "password": "hunter2-hunter2"}
	w := ask(a, "POST", "/api/login", signIn, "")
	if w.Code != http.StatusOK {
		t.Fatalf("sign-in: %d %s", w.Code, w.Body)
	}
	cookie, _, _ := strings.Cut(w.Header().Get("Set-Cookie"), ";")

	for _, part := range []string{"all", "rows"} {
		fail = part
		for _, c := range []struct {
			method, path string
			body         any
			cookie       string
			status       int
		}{
			{"GET", "", nil, "", 403},
			{"GET", "", nil, cookie, 403},
			{"GET", "/login", nil, "", 403},
			{"GET", "/api/schema", nil, "", 503},
			{"GET", "/api/schema", nil, cookie, 503},
			{"GET", "/api/rbac", nil, "", 503},
			{"POST", "/api/invoke", map[string]any{"id": "x"}, "", 503},
			{"POST", "/api/login", signIn, "", 503},
			{"POST", "/api/dev-login", map[string]any{"id": "1"}, "", 503},
		} {
			w := ask(a, c.method, c.path, c.body, c.cookie)
			page := w.Body.String()
			if w.Code != c.status || !strings.Contains(page, "accounts can&#39;t be read") && !strings.Contains(page, "accounts can't be read") && !strings.Contains(page, `accounts can\u0027t be read`) {
				t.Errorf("%s: %s %s (cookie %v) = %d %.200s", part, c.method, c.path, c.cookie != "", w.Code, page)
			}
			if strings.Contains(page, "10.1.2.3") || strings.Contains(page, "S3cret-pw") {
				t.Errorf("%s: %s %s tells what the driver said", part, c.method, c.path)
			}
			if isJSON := strings.HasPrefix(w.Header().Get("Content-Type"), "application/json"); isJSON != (c.status == 503) || isJSON && !strings.Contains(page, `"ok":false`) {
				t.Errorf("%s: %s %s is %s: %.100s", part, c.method, c.path, w.Header().Get("Content-Type"), page)
			}
		}
	}
	if text := out.String(); !strings.Contains(text, "connection refused") || strings.Contains(text, "S3cret-pw") {
		t.Errorf("the log: %s", text)
	}

	// when the database is back, the session still counts
	fail = ""
	if w := ask(a, "GET", "/api/schema", nil, cookie); w.Code != http.StatusOK {
		t.Errorf("afterwards: %d %s", w.Code, w.Body)
	}
}

// What doesn't need the accounts goes on.
func TestAdminWithoutAccountsWorksWhileTheDatabaseIsDown(t *testing.T) {
	clearAdminEnv(t)
	fail := "all"
	conn := closedDB(t, &fail)
	for name, o := range map[string]AdminOptions{
		"a guard":                  {Guard: func(*http.Request) bool { return true }},
		"no sign-in, by a setting": {RequireLogin: lyn.BoolPtr(false)},
	} {
		if w := ask(closedConsole(t, conn, o), "GET", "/api/schema", nil, ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"roles":0`) {
			t.Errorf("%s: %d %.200s", name, w.Code, w.Body)
		}
	}
	signIn := func(name string, a *Admin) {
		t.Helper()
		if w := ask(a, "GET", "", nil, ""); w.Code != http.StatusOK { // the sign-in page
			t.Errorf("%s: the page is %d", name, w.Code)
		}
		if w := ask(a, "GET", "/api/schema", nil, ""); w.Code != http.StatusUnauthorized {
			t.Errorf("%s: without a sign-in %d", name, w.Code)
		}
		w := ask(a, "POST", "/api/login", map[string]any{"email": "admin", "password": "right"}, "")
		cookie, _, _ := strings.Cut(w.Header().Get("Set-Cookie"), ";")
		if w := ask(a, "GET", "/api/schema", nil, cookie); w.Code != http.StatusOK {
			t.Errorf("%s: signed in %d %.200s", name, w.Code, w.Body)
		}
	}
	signIn("an authenticator", closedConsole(t, conn, AdminOptions{Authenticate: func(_, pw string, _ *http.Request) (*auth.User, bool) {
		return nil, pw == "right"
	}}))
	t.Setenv("LYN_ADMIN_PASSWORD", "right")
	signIn("LYN_ADMIN_PASSWORD", closedConsole(t, conn, AdminOptions{}))
}

// An ability that comes from a role in the database: "can't be read" isn't "doesn't have it".
func TestAdminAbilityWhileRolesCannotBeRead(t *testing.T) {
	clearAdminEnv(t)
	fail := ""
	a := closedConsole(t, closedDB(t, &fail, []driver.Value{"1", "ada@example.com", "editor", mustHash(t, "hunter2-hunter2")}), AdminOptions{Ability: "console.enter"})
	a.Permissions.SetResolver(func(u *auth.User) []string {
		if fail != "" {
			return nil
		}
		return []string{"console.enter"}
	})
	signIn := map[string]any{"email": "ada@example.com", "password": "hunter2-hunter2"}
	w := ask(a, "POST", "/api/login", signIn, "")
	cookie, _, _ := strings.Cut(w.Header().Get("Set-Cookie"), ";")
	if w.Code != http.StatusOK || ask(a, "GET", "/api/schema", nil, cookie).Code != http.StatusOK {
		t.Fatalf("sign-in: %d %s", w.Code, w.Body)
	}
	fail = "all"
	for _, c := range []string{"", cookie} {
		if w := ask(a, "GET", "/api/schema", nil, c); w.Code != http.StatusServiceUnavailable {
			t.Errorf("cookie %v: %d %s", c != "", w.Code, w.Body)
		}
	}
	if w := ask(a, "POST", "/api/login", signIn, ""); w.Code != http.StatusServiceUnavailable {
		t.Errorf("sign-in: %d %s", w.Code, w.Body)
	}
}

// failingProvider is an app's own list of accounts, in the same database.
type failingProvider struct{ fail *string }

func (p failingProvider) find() (*auth.User, error) {
	if *p.fail != "" {
		return nil, errors.New(driverSays)
	}
	return nil, errors.New("no such account")
}
func (p failingProvider) FindByEmail(string) (*auth.User, error) { return p.find() }
func (p failingProvider) FindByID(string) (*auth.User, error)    { return p.find() }
func (p failingProvider) ListUsers() ([]*auth.User, error)       { return nil, nil }

func TestAdminWithAProviderWhoseDatabaseIsDown(t *testing.T) {
	clearAdminEnv(t)
	fail := ""
	a := closedConsole(t, closedDB(t, &fail), AdminOptions{})
	a.Auth.Provider = failingProvider{&fail}
	signIn := map[string]any{"email": "x@example.com", "password": "wrong"}
	if w := ask(a, "POST", "/api/login", signIn, ""); w.Code != http.StatusUnauthorized {
		t.Errorf("an unknown account: %d %s", w.Code, w.Body)
	}
	fail = "all"
	if w := ask(a, "POST", "/api/login", signIn, ""); w.Code != http.StatusServiceUnavailable {
		t.Errorf("a database that is down: %d %s", w.Code, w.Body)
	}
	if w := ask(a, "GET", "/api/schema", nil, ""); w.Code != http.StatusServiceUnavailable {
		t.Errorf("a database that is down: %d %s", w.Code, w.Body)
	}
}

// A connection that is registered and can't even be opened (an unknown driver) isn't "no database".
func TestAdminWithAConnectionThatCannotBeOpened(t *testing.T) {
	clearAdminEnv(t)
	registered, open := registeredDBs, defaultDB
	t.Cleanup(func() { registeredDBs, defaultDB = registered, open })
	registeredDBs = func() []db.ConnectionInfo { return []db.ConnectionInfo{{Name: "default", Driver: "sqlite"}} }
	defaultDB = func() *db.Connection { return nil } // as db.Default() with a driver that isn't linked
	a, err := NewAdmin(t.TempDir(), lyn.NewApp(), AdminOptions{Auth: auth.NewManager(nil), Permissions: auth.NewPermissionManager(auth.NewManager(nil)), AllowLoopbackDev: lyn.BoolPtr(true)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.usersTable(context.Background()); err == nil {
		t.Error("no error")
	}
	if w := ask(a, "GET", "/api/schema", nil, ""); w.Code != http.StatusServiceUnavailable {
		t.Errorf("%d %s", w.Code, w.Body)
	}
}
