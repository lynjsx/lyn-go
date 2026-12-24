package dev

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
	"github.com/lynjsx/lyn-go/src/db"
)

func mkAdminReq(method, target string, body any, withHeader bool) *http.Request {
	var rd io.Reader
	switch v := body.(type) {
	case nil:
		rd = bytes.NewReader(nil)
	case string:
		rd = strings.NewReader(v)
	default:
		b, _ := json.Marshal(v)
		rd = bytes.NewReader(b)
	}
	r := httptest.NewRequest(method, "http://127.0.0.1:8080"+target, rd)
	r.Host = "127.0.0.1:8080"
	r.RemoteAddr = "127.0.0.1:51234"
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	if withHeader {
		r.Header.Set(AdminHeader, "1")
	}
	return r
}

// -----------------------------------------------------------------------------
// Minimal isolated SQLite mock driver for DB users-table & RBAC DB tests

type adminMockSQLState struct {
	mu        sync.Mutex
	tables    []string
	userRows  []map[string]any
	failQuery bool
}

type adminMockSQLDriver struct{}

var (
	adminMockMu   sync.Mutex
	adminMockReg  = map[string]*adminMockSQLState{}
	adminMockSeq  int64
	adminMockOnce sync.Once
)

func (d *adminMockSQLDriver) Open(dsn string) (driver.Conn, error) {
	adminMockMu.Lock()
	st := adminMockReg[dsn]
	adminMockMu.Unlock()
	if st == nil {
		return nil, fmt.Errorf("unknown admin mock dsn %q", dsn)
	}
	return &adminMockSQLConn{st: st}, nil
}

type adminMockSQLConn struct{ st *adminMockSQLState }

func (c *adminMockSQLConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (c *adminMockSQLConn) Close() error                        { return nil }
func (c *adminMockSQLConn) Begin() (driver.Tx, error)           { return &adminMockTx{}, nil }

type adminMockTx struct{}

func (t *adminMockTx) Commit() error   { return nil }
func (t *adminMockTx) Rollback() error { return nil }

type adminMockRes struct{}

func (adminMockRes) LastInsertId() (int64, error) { return 1, nil }
func (adminMockRes) RowsAffected() (int64, error) { return 1, nil }

type adminMockRows struct {
	cols []string
	data [][]driver.Value
	idx  int
}

func (r *adminMockRows) Columns() []string { return r.cols }
func (r *adminMockRows) Close() error      { return nil }
func (r *adminMockRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.data) {
		return io.EOF
	}
	copy(dest, r.data[r.idx])
	r.idx++
	return nil
}

func (c *adminMockSQLConn) ExecContext(_ context.Context, _ string, _ []driver.NamedValue) (driver.Result, error) {
	return adminMockRes{}, nil
}

func (c *adminMockSQLConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	c.st.mu.Lock()
	defer c.st.mu.Unlock()
	if c.st.failQuery {
		return nil, errors.New("injected mock db error")
	}
	up := strings.ToUpper(query)
	if strings.Contains(up, "SQLITE_MASTER") {
		data := make([][]driver.Value, len(c.st.tables))
		for i, t := range c.st.tables {
			data[i] = []driver.Value{t}
		}
		return &adminMockRows{cols: []string{"name"}, data: data}, nil
	}
	if strings.Contains(up, `"USERS"`) || strings.Contains(up, "FROM USERS") {
		var matched []map[string]any
		if len(args) > 0 && strings.Contains(up, "WHERE") {
			want := fmt.Sprint(args[0].Value)
			for _, row := range c.st.userRows {
				if fmt.Sprint(row["email"]) == want || fmt.Sprint(row["id"]) == want {
					matched = append(matched, row)
				}
			}
		} else {
			matched = append(matched, c.st.userRows...)
		}
		cols := []string{"id", "name", "email", "role", "password_hash", "password"}
		data := make([][]driver.Value, 0, len(matched))
		for _, r := range matched {
			rowVals := make([]driver.Value, len(cols))
			for i, col := range cols {
				if v, ok := r[col]; ok {
					rowVals[i] = v
				}
			}
			data = append(data, rowVals)
		}
		return &adminMockRows{cols: cols, data: data}, nil
	}
	return &adminMockRows{cols: []string{"id"}}, nil
}

func openAdminMockDB(t *testing.T, st *adminMockSQLState) *db.Connection {
	t.Helper()
	adminMockOnce.Do(func() {
		sql.Register("lynadmin_sqlite", &adminMockSQLDriver{})
	})
	dsn := fmt.Sprintf("admin_mock_%d", atomic.AddInt64(&adminMockSeq, 1))
	adminMockMu.Lock()
	adminMockReg[dsn] = st
	adminMockMu.Unlock()
	t.Cleanup(func() {
		adminMockMu.Lock()
		delete(adminMockReg, dsn)
		adminMockMu.Unlock()
	})
	conn, err := db.Connect("lynadmin_sqlite", dsn, dsn)
	if err != nil {
		t.Fatalf("db.Connect: %v", err)
	}
	t.Cleanup(func() { _ = conn.DB.Close() })
	return conn
}

// -----------------------------------------------------------------------------
// Constructors, Prefix, Handles, Host/Origin/CSRF/Guard/Ability Access Control

func TestAdminConstructorsPrefixHandlesAndHostChecks(t *testing.T) {
	t.Setenv("APP_ENV", "production")
	t.Setenv("LYN_ADMIN_PASSWORD", "")
	t.Setenv("LYN_ADMIN_PASSWORD_HASH", "")
	t.Setenv(EnvAdminHosts, "ops.internal:8080, [::1], ops.internal")

	// MustNewAdmin panics in production without auth
	func() {
		defer func() {
			if r := recover(); r == nil {
				t.Fatal("expected MustNewAdmin to panic in production without auth")
			}
		}()
		MustNewAdmin(t.TempDir(), lyn.NewApp())
	}()

	// MustNewAdmin succeeds with explicit options + custom prefix + AutoDiscover=false + BuiltInLogin=false
	app := lyn.NewApp()
	a := MustNewAdmin(t.TempDir(), app, AdminOptions{
		Prefix:       "ops/console/",
		Ability:      "admin.access",
		BuiltInLogin: lyn.BoolPtr(false),
		AutoDiscover: lyn.BoolPtr(false),
		AllowedHosts: []string{"admin.example.com:443"},
		Auth:         auth.NewManager(nil),
	})
	if a.Prefix() != "/ops/console" {
		t.Fatalf("expected /ops/console, got %q", a.Prefix())
	}
	if !a.Handles("/ops/console") || !a.Handles("/ops/console/api/schema") || a.Handles("/ops/console2") {
		t.Fatal("unexpected Handles() behavior")
	}

	// Host allowlist check: allowed host passes, disallowed host rejected, empty host allowed
	for _, host := range []string{"admin.example.com", "ops.internal:9000", ""} {
		r := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/ops/console/login", nil)
		r.Host = host
		if msg := a.hostError(r); msg != "" {
			t.Fatalf("expected host %q allowed, got %q", host, msg)
		}
	}
	badHostReq := httptest.NewRequest(http.MethodGet, "http://evil.com/ops/console", nil)
	badHostReq.Host = "evil.com:80"
	if msg := a.hostError(badHostReq); !strings.Contains(msg, "evil.com") {
		t.Fatalf("expected evil.com rejected, got %q", msg)
	}
	badHostEmptyName := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/ops/console", nil)
	badHostEmptyName.Host = ":8080"
	if msg := a.hostError(badHostEmptyName); !strings.Contains(msg, ":8080") {
		t.Fatalf("expected :8080 rejected, got %q", msg)
	}

	// BuiltInLogin=false redirects HTML requests to /login
	wRedir := httptest.NewRecorder()
	rRedir := httptest.NewRequest(http.MethodGet, "http://admin.example.com/ops/console", nil)
	rRedir.Host = "admin.example.com"
	a.ServeHTTP(wRedir, rRedir)
	if wRedir.Code != http.StatusFound || wRedir.Header().Get("Location") != "/login" {
		t.Fatalf("expected 302 to /login when BuiltInLogin=false, got %d loc=%q", wRedir.Code, wRedir.Header().Get("Location"))
	}

	// Accept: application/json gets 401 JSON instead of HTML redirect
	wJSON := httptest.NewRecorder()
	rJSON := httptest.NewRequest(http.MethodGet, "http://admin.example.com/ops/console", nil)
	rJSON.Host = "admin.example.com"
	rJSON.Header.Set("Accept", "application/json")
	a.ServeHTTP(wJSON, rJSON)
	if wJSON.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 JSON, got %d", wJSON.Code)
	}
}

func TestAdminServeHTTPMethodsGuardsSecurityAndAbilities(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	t.Setenv("LYN_ADMIN_PASSWORD", "")
	t.Setenv("LYN_ADMIN_PASSWORD_HASH", "")
	t.Setenv(EnvAdminHosts, "")

	// 1. Non-loopback client blocked in dev-loopback mode
	aDev, err := NewAdmin(t.TempDir(), lyn.NewApp(), AdminOptions{
		Auth:             auth.NewManager(nil),
		AllowLoopbackDev: lyn.BoolPtr(true),
		RequireLogin:     lyn.BoolPtr(false),
	})
	if err != nil {
		t.Fatal(err)
	}
	rRemote := mkAdminReq(http.MethodGet, "/_lyn/admin", nil, false)
	rRemote.RemoteAddr = "203.0.113.5:9999"
	wRemote := httptest.NewRecorder()
	aDev.ServeHTTP(wRemote, rRemote)
	if wRemote.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for remote client in dev-loopback mode, got %d", wRemote.Code)
	}

	// Non-loopback check inside writeAccessError directly (when no auth & AllowLoopbackDev=true)
	wAccess := httptest.NewRecorder()
	if !aDev.writeAccessError(wAccess, rRemote, true) || wAccess.Code != http.StatusForbidden {
		t.Fatalf("expected writeAccessError 403 for remote client, got %d", wAccess.Code)
	}

	// Neither Guard, Ability, Login nor AllowLoopbackDev -> fail closed 403
	aClosed, _ := NewAdmin(t.TempDir(), lyn.NewApp(), AdminOptions{
		Auth:             auth.NewManager(nil),
		AllowLoopbackDev: lyn.BoolPtr(false),
		RequireLogin:     lyn.BoolPtr(false),
	})
	wClosed := httptest.NewRecorder()
	aClosed.ServeHTTP(wClosed, mkAdminReq(http.MethodGet, "/_lyn/admin", nil, false))
	if wClosed.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when closed with AllowLoopbackDev=false, got %d", wClosed.Code)
	}

	// Method Not Allowed on /login, /, unknown subpath 404, unknown API 404, HEAD on /login and /
	for _, tc := range []struct {
		method string
		path   string
		hdr    bool
		want   int
	}{
		{http.MethodPost, "/_lyn/admin/login", false, http.StatusMethodNotAllowed},
		{http.MethodHead, "/_lyn/admin/login", false, http.StatusOK},
		{http.MethodPost, "/_lyn/admin", false, http.StatusMethodNotAllowed},
		{http.MethodHead, "/_lyn/admin", false, http.StatusOK},
		{http.MethodGet, "/_lyn/admin/does-not-exist", false, http.StatusNotFound},
		{http.MethodGet, "/_lyn/admin/api/unknown", true, http.StatusNotFound},
		{http.MethodPost, "/_lyn/admin/api/login", false, http.StatusForbidden}, // missing X-Lyn-Admin
	} {
		w := httptest.NewRecorder()
		aDev.ServeHTTP(w, mkAdminReq(tc.method, tc.path, nil, tc.hdr))
		if w.Code != tc.want {
			t.Errorf("%s %s (hdr=%v): got %d, want %d (body=%s)", tc.method, tc.path, tc.hdr, w.Code, tc.want, w.Body.String())
		}
	}

	// Cross-site & cross-origin rejection on requireAdminCall
	rCrossSite := mkAdminReq(http.MethodPost, "/_lyn/admin/api/logout", nil, true)
	rCrossSite.Header.Set("Sec-Fetch-Site", "cross-site")
	if msg := aDev.requireAdminCall(rCrossSite); !strings.Contains(msg, "Cross-site") {
		t.Fatalf("expected Cross-site error, got %q", msg)
	}
	rNullOrig := mkAdminReq(http.MethodPost, "/_lyn/admin/api/logout", nil, true)
	rNullOrig.Header.Set("Origin", "null")
	if msg := aDev.requireAdminCall(rNullOrig); !strings.Contains(msg, "Cross-origin") {
		t.Fatalf("expected Cross-origin error for null origin, got %q", msg)
	}

	// 2. Guard returning false (HTML & API) and true
	allowGuard := false
	aGuard, _ := NewAdmin(t.TempDir(), lyn.NewApp(), AdminOptions{
		Auth:  auth.NewManager(nil),
		Guard: func(*http.Request) bool { return allowGuard },
	})
	wGHTML := httptest.NewRecorder()
	aGuard.ServeHTTP(wGHTML, mkAdminReq(http.MethodGet, "/_lyn/admin", nil, false))
	if wGHTML.Code != http.StatusForbidden || !strings.Contains(wGHTML.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("expected 403 HTML from Guard, got %d", wGHTML.Code)
	}
	wGAPI := httptest.NewRecorder()
	aGuard.ServeHTTP(wGAPI, mkAdminReq(http.MethodGet, "/_lyn/admin/api/schema", nil, true))
	if wGAPI.Code != http.StatusForbidden || !strings.Contains(wGAPI.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("expected 403 JSON from Guard, got %d", wGAPI.Code)
	}
	allowGuard = true
	wGOK := httptest.NewRecorder()
	aGuard.ServeHTTP(wGOK, mkAdminReq(http.MethodGet, "/_lyn/admin/api/schema", nil, true))
	if wGOK.Code != http.StatusOK {
		t.Fatalf("expected 200 when Guard returns true, got %d", wGOK.Code)
	}

	// 3. Ability check: signed-in user via auth session lacking ability -> 403 HTML / 403 JSON; with ability -> 200
	mgr := auth.NewManager(nil)
	pm := auth.NewPermissionManager(mgr)
	role, _ := pm.CreateRole(context.Background(), "AdminRole", "admin_role", "", []string{"admin.console"})
	_, _ = pm.SetUserRoles(context.Background(), "u-ok", []int64{role.ID})

	aAbil, _ := NewAdmin(t.TempDir(), lyn.NewApp(), AdminOptions{
		Auth:        mgr,
		Permissions: pm,
		Ability:     "admin.console",
	})
	// Sign in regular user lacking ability
	wLogNo := httptest.NewRecorder()
	mgr.Login(wLogNo, mkAdminReq(http.MethodPost, "/login", nil, false), &auth.User{ID: "u-no", Name: "No", Role: "member"})
	rNoHTML := mkAdminReq(http.MethodGet, "/_lyn/admin", nil, false)
	for _, c := range wLogNo.Result().Cookies() {
		rNoHTML.AddCookie(c)
	}
	wNoHTML := httptest.NewRecorder()
	aAbil.ServeHTTP(wNoHTML, rNoHTML)
	if wNoHTML.Code != http.StatusForbidden || !strings.Contains(wNoHTML.Body.String(), "admin.console") {
		t.Fatalf("expected 403 HTML naming ability, got %d", wNoHTML.Code)
	}
	rNoAPI := mkAdminReq(http.MethodGet, "/_lyn/admin/api/schema", nil, true)
	for _, c := range wLogNo.Result().Cookies() {
		rNoAPI.AddCookie(c)
	}
	wNoAPI := httptest.NewRecorder()
	aAbil.ServeHTTP(wNoAPI, rNoAPI)
	if wNoAPI.Code != http.StatusForbidden {
		t.Fatalf("expected 403 JSON for missing ability, got %d", wNoAPI.Code)
	}

	// Sign in authorized user via PM permission (covers userCan -> pm.Allowed branch!)
	wLogOK := httptest.NewRecorder()
	mgr.Login(wLogOK, mkAdminReq(http.MethodPost, "/login", nil, false), &auth.User{ID: "u-ok", Name: "Yes", Role: "member"})
	rOK := mkAdminReq(http.MethodGet, "/_lyn/admin/api/schema", nil, true)
	for _, c := range wLogOK.Result().Cookies() {
		rOK.AddCookie(c)
	}
	wOK := httptest.NewRecorder()
	aAbil.ServeHTTP(wOK, rOK)
	if wOK.Code != http.StatusOK {
		t.Fatalf("expected 200 for user with permission, got %d: %s", wOK.Code, wOK.Body.String())
	}

	// Edge cases for userCan, perms(), activeDB()
	if aAbil.userCan(nil, "admin.console") || aAbil.userCan(&auth.User{ID: "u-ok"}, "  ") {
		t.Fatal("userCan should return false for nil user or blank ability")
	}
	bare := &Admin{}
	if bare.perms() != auth.DefaultPermissions {
		t.Fatal("expected nil Permissions to fall back to DefaultPermissions")
	}
	if bare.activeAdminUser(mkAdminReq(http.MethodGet, "/", nil, false)) != nil {
		t.Fatal("expected nil activeAdminUser on bare Admin")
	}
	bare.establishAdminSession(httptest.NewRecorder(), mkAdminReq(http.MethodPost, "/", nil, false), &auth.User{ID: "1"}, adminFromLogin, signedInByPassword)
}

// -----------------------------------------------------------------------------
// Login, Dev-Login, Logout & DB Users Table Fallback

func TestAdminLoginBackendsDevLoginAndLogout(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	t.Setenv("LYN_ADMIN_EMAIL", "")
	t.Setenv("LYN_ADMIN_USER", "")
	t.Setenv("LYN_ADMIN_PASSWORD", "")
	t.Setenv("LYN_ADMIN_PASSWORD_HASH", "")

	// 1. No auth backend configured -> 400; wrong HTTP methods -> 405; empty creds -> 422
	aNone, _ := NewAdmin(t.TempDir(), lyn.NewApp(), AdminOptions{
		Auth:             auth.NewManager(nil),
		AllowLoopbackDev: lyn.BoolPtr(true),
	})
	for _, path := range []string{"/_lyn/admin/api/login", "/_lyn/admin/api/dev-login", "/_lyn/admin/api/logout"} {
		w := httptest.NewRecorder()
		aNone.ServeHTTP(w, mkAdminReq(http.MethodGet, path, nil, true))
		if w.Code != http.StatusMethodNotAllowed {
			t.Errorf("GET %s: expected 405, got %d", path, w.Code)
		}
	}
	wEmpty := httptest.NewRecorder()
	aNone.ServeHTTP(wEmpty, mkAdminReq(http.MethodPost, "/_lyn/admin/api/login", map[string]any{"email": "", "password": ""}, true))
	if wEmpty.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for blank creds, got %d", wEmpty.Code)
	}
	wNoBackend := httptest.NewRecorder()
	aNone.ServeHTTP(wNoBackend, mkAdminReq(http.MethodPost, "/_lyn/admin/api/login", map[string]any{"email": "a@b.c", "password": "pw"}, true))
	if wNoBackend.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when no backend configured, got %d", wNoBackend.Code)
	}

	// Dev-login empty ID (422) & unknown ID (403)
	wDevEmpty := httptest.NewRecorder()
	aNone.ServeHTTP(wDevEmpty, mkAdminReq(http.MethodPost, "/_lyn/admin/api/dev-login", map[string]any{}, true))
	if wDevEmpty.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for blank dev-login id, got %d", wDevEmpty.Code)
	}
	wDevMissing := httptest.NewRecorder()
	aNone.ServeHTTP(wDevMissing, mkAdminReq(http.MethodPost, "/_lyn/admin/api/dev-login", map[string]any{"id": "nope"}, true))
	if wDevMissing.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for unknown dev-login id, got %d", wDevMissing.Code)
	}

	// 2. Authenticate returning (nil, true) synthesizes user + Ability rejection on login (403)
	aSynth, _ := NewAdmin(t.TempDir(), lyn.NewApp(), AdminOptions{
		Auth:    auth.NewManager(nil),
		Ability: "super.only",
		Authenticate: func(id, pw string, _ *http.Request) (*auth.User, bool) {
			return nil, true
		},
	})
	wNoAbil := httptest.NewRecorder()
	aSynth.ServeHTTP(wNoAbil, mkAdminReq(http.MethodPost, "/_lyn/admin/api/login", map[string]any{"email": "ops", "password": "ok"}, true))
	if wNoAbil.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when authenticated user lacks Ability, got %d", wNoAbil.Code)
	}
	aSynth.Ability = ""
	wSynthOK := httptest.NewRecorder()
	aSynth.ServeHTTP(wSynthOK, mkAdminReq(http.MethodPost, "/_lyn/admin/api/login", map[string]any{"email": "ops", "password": "ok"}, true))
	if wSynthOK.Code != http.StatusOK || !strings.Contains(wSynthOK.Body.String(), `"id":"ops"`) {
		t.Fatalf("expected 200 synthesized user, got %d %s", wSynthOK.Code, wSynthOK.Body.String())
	}

	// Logout clears admin session cleanly
	rLogout := mkAdminReq(http.MethodPost, "/_lyn/admin/api/logout", nil, true)
	for _, c := range wSynthOK.Result().Cookies() {
		rLogout.AddCookie(c)
	}
	wLogout := httptest.NewRecorder()
	aSynth.ServeHTTP(wLogout, rLogout)
	if wLogout.Code != http.StatusOK {
		t.Fatalf("expected 200 logout, got %d", wLogout.Code)
	}

	// 3. Env credentials with LYN_ADMIN_PASSWORD_HASH + default user "admin" and LYN_ADMIN_USER
	pwHash, err := auth.HashPassword("hashed-pass-99")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("LYN_ADMIN_PASSWORD_HASH", pwHash)
	aEnv, _ := NewAdmin(t.TempDir(), lyn.NewApp(), AdminOptions{Auth: auth.NewManager(nil)})
	wEnvOK := httptest.NewRecorder()
	aEnv.ServeHTTP(wEnvOK, mkAdminReq(http.MethodPost, "/_lyn/admin/api/login", map[string]any{"username": "admin", "password": "hashed-pass-99"}, true))
	if wEnvOK.Code != http.StatusOK {
		t.Fatalf("expected 200 with LYN_ADMIN_PASSWORD_HASH + default admin user, got %d %s", wEnvOK.Code, wEnvOK.Body.String())
	}
	t.Setenv("LYN_ADMIN_USER", "rootuser")
	wEnvUser := httptest.NewRecorder()
	aEnv.ServeHTTP(wEnvUser, mkAdminReq(http.MethodPost, "/_lyn/admin/api/login", map[string]any{"username": "rootuser", "password": "hashed-pass-99"}, true))
	if wEnvUser.Code != http.StatusOK {
		t.Fatalf("expected 200 with LYN_ADMIN_USER, got %d %s", wEnvUser.Code, wEnvUser.Body.String())
	}
	t.Setenv("LYN_ADMIN_PASSWORD_HASH", "")
	t.Setenv("LYN_ADMIN_USER", "")

	// 4. Provider login failure triggers constant-time getDummyHash
	prov := auth.NewMemoryUserProvider(
		&auth.User{ID: "u1", Name: "", Email: "noname@example.com", Role: "admin"},
		&auth.User{ID: "u2", Name: "", Email: "", Role: "owner"},
	)
	aProv, _ := NewAdmin(t.TempDir(), lyn.NewApp(), AdminOptions{
		Auth:             auth.NewManager(prov),
		AllowLoopbackDev: lyn.BoolPtr(true),
		StudioURL:        "/_lyn/studio",
	})
	wProvMiss := httptest.NewRecorder()
	aProv.ServeHTTP(wProvMiss, mkAdminReq(http.MethodPost, "/_lyn/admin/api/login", map[string]any{"email": "missing@example.com", "password": "bad"}, true))
	if wProvMiss.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for missing provider user, got %d", wProvMiss.Code)
	}
	// Render login HTML with StudioURL + dev picker covering Name=="" -> Email and Name=="" && Email=="" -> #ID
	wLoginPage := httptest.NewRecorder()
	aProv.ServeHTTP(wLoginPage, mkAdminReq(http.MethodGet, "/_lyn/admin/login", nil, false))
	if wLoginPage.Code != http.StatusOK || !strings.Contains(wLoginPage.Body.String(), "noname@example.com") || !strings.Contains(wLoginPage.Body.String(), `"id":"u2"`) {
		t.Fatalf("expected login HTML to include dev picker fallback names, status=%d", wLoginPage.Code)
	}

	// 5. Database "users" table fallback (hasDBUsersTable, allUsers, password_hash + password columns, missing user dummyHash, DB error)
	st := &adminMockSQLState{
		tables: []string{"users"},
		userRows: []map[string]any{
			{"id": "101", "name": "DB Admin", "email": "dbadmin@example.com", "role": "admin", "password_hash": pwHash},
			{"id": "102", "name": "Legacy PW", "email": "CaseUser@Example.com", "role": "superadmin", "password": pwHash},
			{"id": "103", "name": "No Hash", "email": "nohash@example.com", "role": "admin"},
		},
	}
	conn := openAdminMockDB(t, st)
	pm := auth.NewPermissionManager(auth.NewManager(nil))
	pm.SetDB(conn)
	aDB, _ := NewAdmin(t.TempDir(), lyn.NewApp(), AdminOptions{
		Auth:             auth.NewManager(nil),
		Permissions:      pm,
		AllowLoopbackDev: lyn.BoolPtr(true),
	})
	if aDB.activeDB() != conn {
		t.Fatal("expected activeDB to resolve from Permissions.ActiveDB()")
	}
	if there, err := aDB.usersTable(context.Background()); !there || err != nil {
		t.Fatal("expected a users table", err)
	}
	if users := aDB.allUsers(context.Background()); len(users) != 3 {
		t.Fatalf("expected 3 DB users, got %d", len(users))
	}
	// Login with password_hash
	wDB1 := httptest.NewRecorder()
	aDB.ServeHTTP(wDB1, mkAdminReq(http.MethodPost, "/_lyn/admin/api/login", map[string]any{"email": "dbadmin@example.com", "password": "hashed-pass-99"}, true))
	if wDB1.Code != http.StatusOK {
		t.Fatalf("expected 200 DB users login via password_hash, got %d %s", wDB1.Code, wDB1.Body.String())
	}
	// Login with exact-case fallback + `password` column
	wDB2 := httptest.NewRecorder()
	aDB.ServeHTTP(wDB2, mkAdminReq(http.MethodPost, "/_lyn/admin/api/login", map[string]any{"email": "CaseUser@Example.com", "password": "hashed-pass-99"}, true))
	if wDB2.Code != http.StatusOK {
		t.Fatalf("expected 200 DB users login via password column, got %d %s", wDB2.Code, wDB2.Body.String())
	}
	// Login missing hash -> dummyHash + 401
	wDB3 := httptest.NewRecorder()
	aDB.ServeHTTP(wDB3, mkAdminReq(http.MethodPost, "/_lyn/admin/api/login", map[string]any{"email": "nohash@example.com", "password": "any"}, true))
	if wDB3.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for DB user without password hash, got %d", wDB3.Code)
	}
	// a database that doesn't answer isn't one without the table
	st.failQuery = true
	if there, err := aDB.usersTable(context.Background()); there || err == nil {
		t.Fatal("expected an error, not a no")
	}
	st.failQuery = false
	st.tables = []string{"other_table"}
	if there, err := aDB.usersTable(context.Background()); there || err != nil {
		t.Fatal("expected no users table", err)
	}
}

// -----------------------------------------------------------------------------
// Discovery, Inference, Reflection Invocation & API Invoke Error/Response Shapes

type stubAdminPolicyEnforcer struct {
	err error
}

func (s stubAdminPolicyEnforcer) Enforce(_ http.ResponseWriter, _ *http.Request, _ string, _ *lyn.AuthMeta, _ *lyn.RateLimitMeta, _ []string) error {
	return s.err
}

type stubAdminPermEnforcer struct {
	err error
}

func (s stubAdminPermEnforcer) EnforcePermissions(_ http.ResponseWriter, _ *http.Request, _ string, _ []lyn.PermissionMeta) error {
	return s.err
}

func TestAdminDiscoveryInferenceAndInvokeBranches(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	t.Setenv("LYN_ADMIN_PASSWORD", "")
	t.Setenv("LYN_ADMIN_PASSWORD_HASH", "")
	lyn.ResetAdmin()
	defer lyn.ResetAdmin()

	app := lyn.NewApp()
	app.Routes = lyn.NewRouteTable()
	app.Server = lyn.NewServerRegistry()
	app.Hot = true

	// Endpoints covering hidden, invalid admin type, convention, IncludeAll, params, uploads, permissions ability
	app.Routes.RegisterEndpoint(lyn.EndpointRoute{
		Method:  http.MethodGet,
		Pattern: "/api/hidden",
		Name:    "HiddenEp",
		Admin:   &lyn.AdminMeta{Hidden: true},
	})
	app.Routes.RegisterEndpoint(lyn.EndpointRoute{
		Method:  http.MethodPost,
		Pattern: "/api/items/{id}",
		Name:    "pkg/orders.UpdateItem",
		Admin: &lyn.AdminMeta{
			Group:      "Orders",
			Type:       "invalid_type_falls_back",
			GroupOrder: lyn.IntPtr(20),
			AutoLoad:   lyn.BoolPtr(false),
			Fields: map[string]lyn.AdminField{
				"role":   {Options: []lyn.AdminOption{{Value: "a", Label: "A"}}},
				"count":  {Label: "Item Count", Step: "5", Rows: 6, Required: lyn.BoolPtr(true), Default: 1, HasDefault: true},
				"custom": {Type: "color"},
			},
		},
		Permissions: []lyn.PermissionMeta{{Key: "orders.write", Enforce: true}},
		Params: []lyn.ParamMeta{
			{Name: "ctx", Type: "context.Context"},
			{Name: "id", Type: "string"},
			{Name: "file", Type: "*lyn.UploadedFile"},
			{Name: "role", Type: "string"},
			{Name: "count", Type: "int"},
			{Name: "ratio", Type: "float64"},
			{Name: "active", Type: "bool"},
			{Name: "tags", Type: "[]string"},
			{Name: "password", Type: "string"},
			{Name: "email", Type: "string"},
			{Name: "start_date", Type: "string"},
			{Name: "webhook_url", Type: "string"},
			{Name: "notes", Type: "string"},
			{Name: "custom", Type: "string"},
		},
	})
	// Second item in Orders with LOWER GroupOrder -> lowers group order!
	app.Routes.RegisterEndpoint(lyn.EndpointRoute{
		Method:  http.MethodGet,
		Pattern: "/api/admin/orders/metrics",
		Name:    "AdminOrderStats",
		Admin:   &lyn.AdminMeta{Group: "Orders", Type: lyn.AdminCustom, GroupOrder: lyn.IntPtr(5), Order: 10},
		Auth:    &lyn.AuthMeta{Ability: "orders.metrics"},
	})
	// Convention endpoint (no Admin directive, matched by /api/admin/ path)
	app.Routes.RegisterEndpoint(lyn.EndpointRoute{
		Method:  http.MethodDelete,
		Pattern: "/api/admin/cache/purge",
		Name:    "PurgeCache",
	})
	// Non-admin endpoint skipped unless IncludeAll=true
	app.Routes.RegisterEndpoint(lyn.EndpointRoute{
		Method:  http.MethodGet,
		Pattern: "/api/public/ping",
		Name:    "PublicPing",
	})

	// Public RPCs: duplicate name (skipped), hidden (skipped), invalid type, convention, plain
	app.Server.Register("PublicPing", lyn.ServerFuncMeta{Name: "PublicPing"}) // duplicate of endpoint
	app.Server.Register("HiddenRPC", lyn.ServerFuncMeta{Name: "HiddenRPC", Admin: &lyn.AdminMeta{Hidden: true}})
	app.Server.Register("BadTypeRPC", lyn.ServerFuncMeta{Name: "BadTypeRPC", Admin: &lyn.AdminMeta{Group: "RPCs", Type: "bad"}})
	app.Server.Register("AdminAuditLogs", lyn.ServerFuncMeta{Name: "AdminAuditLogs", Auth: &lyn.AuthMeta{Ability: "admin.logs"}})
	app.Server.Register("PlainRPC", lyn.ServerFuncMeta{Name: "PlainRPC"})

	// Admin-only compiled functions
	lyn.RegisterAdminFunc("PublicPing", lyn.ServerFuncMeta{Admin: &lyn.AdminMeta{Group: "Dup"}}) // duplicate skipped
	lyn.RegisterAdminFunc("NoAdminMetaFunc", lyn.ServerFuncMeta{})                               // Admin==nil skipped
	lyn.RegisterAdminFunc("HiddenAdminFunc", lyn.ServerFuncMeta{Admin: &lyn.AdminMeta{Hidden: true}})
	lyn.RegisterAdminFunc("ProtectedAdminFunc", lyn.ServerFuncMeta{
		Admin:       &lyn.AdminMeta{Group: "Ops", Type: lyn.AdminAction},
		Auth:        &lyn.AuthMeta{Required: true},
		Permissions: []lyn.PermissionMeta{{Key: "ops.run", Enforce: true}},
		Call: func(ctx context.Context, _ []json.RawMessage, named map[string]json.RawMessage) (any, error) {
			return map[string]any{"ran": true, "args": len(named)}, nil
		},
	})

	// Programmatically registered Go callables covering all reflection signatures & return shapes
	lyn.AdminRegister("reg.map", func(ctx context.Context, args map[string]any) (any, error) {
		return args, nil
	}, lyn.AdminMeta{
		Group: "Ops",
		Type:  lyn.AdminForm,
		Fields: map[string]lyn.AdminField{
			"flag":  {Type: "checkbox"},
			"limit": {Type: "number"},
			"extra": {Type: "json"},
			"note":  {Type: "text"},
		},
	}, "limit")

	lyn.AdminRegister("reg.typed", func(ctx context.Context, r *http.Request, n int, f float64, b bool, def string, opt string) (any, error) {
		return map[string]any{"n": n, "f": f, "b": b, "def": def, "opt": opt, "hasReq": r != nil}, nil
	}, lyn.AdminMeta{
		Group: "Ops",
		Type:  lyn.AdminAction,
		Fields: map[string]lyn.AdminField{
			"def": {Default: "fallback-val", HasDefault: true},
		},
	}, "n", "f", "b", "def")

	lyn.AdminRegister("reg.void", func() {}, lyn.AdminMeta{Group: "Ops", Type: lyn.AdminAction})
	lyn.AdminRegister("reg.err_ok", func() error { return nil }, lyn.AdminMeta{Group: "Ops", Type: lyn.AdminAction})
	lyn.AdminRegister("reg.err_fail", func() error { return errors.New("boom-err") }, lyn.AdminMeta{Group: "Ops", Type: lyn.AdminAction})
	lyn.AdminRegister("reg.single_val", func() string { return "hello" }, lyn.AdminMeta{Group: "Ops", Type: lyn.AdminAction})
	lyn.AdminRegister("reg.rpc_err", func() (any, error) {
		return nil, &lyn.RpcError{Message: "Validation failed", Status: 0, Data: map[string]any{"errors": map[string][]string{"name": {"required"}}}}
	}, lyn.AdminMeta{Group: "Ops", Type: lyn.AdminAction})
	lyn.AdminRegister("reg.resp_json", func() (any, error) {
		return &lyn.Response{Status: 0, Body: []byte(`{"x":1}`)}, nil
	}, lyn.AdminMeta{Group: "Ops", Type: lyn.AdminAction})
	lyn.AdminRegister("reg.resp_text_err", func() (any, error) {
		return &lyn.Response{Status: http.StatusTeapot, Body: []byte("plain teapot")}, nil
	}, lyn.AdminMeta{Group: "Ops", Type: lyn.AdminAction})
	lyn.AdminRegister("reg.restricted", func() string { return "secret" }, lyn.AdminMeta{
		Group:   "Ops",
		Type:    lyn.AdminAction,
		Ability: "secret.ability",
	})
	lyn.AdminRegister("reg.notfunc", "not-a-function", lyn.AdminMeta{Group: "Ops", Type: lyn.AdminAction})

	mgr := auth.NewManager(nil)
	a, err := NewAdmin(t.TempDir(), app, AdminOptions{
		Auth:             mgr,
		AllowLoopbackDev: lyn.BoolPtr(true),
		RequireLogin:     lyn.BoolPtr(false),
		IncludeAll:       true,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Schema includes endpoints, rpcs, admin_rpcs and lowers group order properly
	wSchema := httptest.NewRecorder()
	a.ServeHTTP(wSchema, mkAdminReq(http.MethodGet, "/_lyn/admin/api/schema", nil, true))
	if wSchema.Code != http.StatusOK || !strings.Contains(wSchema.Body.String(), `"PublicPing"`) {
		t.Fatalf("schema failed: %d %s", wSchema.Code, wSchema.Body.String())
	}
	why := func(body []byte) map[string]string {
		var listed struct {
			Items []struct{ Fn, Discovery string }
		}
		_ = json.Unmarshal(body, &listed)
		modes := map[string]string{}
		for _, it := range listed.Items {
			modes[it.Fn] = it.Discovery
		}
		return modes
	}
	modes := why(wSchema.Body.Bytes())
	if modes["PublicPing"] != "all" || modes["PlainRPC"] != "all" || modes["BadTypeRPC"] != "attribute" {
		t.Errorf("why each is listed: %v", modes)
	}
	// Without IncludeAll a function that has nothing to do with administration isn't there, and can't be run
	some, err := NewAdmin(t.TempDir(), app, AdminOptions{Auth: mgr, AllowLoopbackDev: lyn.BoolPtr(true), RequireLogin: lyn.BoolPtr(false)})
	if err != nil {
		t.Fatal(err)
	}
	wSome := httptest.NewRecorder()
	some.ServeHTTP(wSome, mkAdminReq(http.MethodGet, "/_lyn/admin/api/schema", nil, true))
	modes = why(wSome.Body.Bytes())
	for _, name := range []string{"PublicPing", "PlainRPC"} {
		if how, there := modes[name]; there {
			t.Errorf("%s is in the console (%q)", name, how)
		}
	}
	if modes["BadTypeRPC"] != "attribute" {
		t.Errorf("what is meant for the console: %v", modes)
	}
	wRun := httptest.NewRecorder()
	some.ServeHTTP(wRun, mkAdminReq(http.MethodPost, "/_lyn/admin/api/invoke", map[string]any{"id": "rpc:PlainRPC"}, true))
	if wRun.Code != http.StatusNotFound {
		t.Errorf("a function that isn't in the console was run: %d %s", wRun.Code, wRun.Body.String())
	}

	// Invoke edge cases: non-POST (405), bad JSON / blank id (400), unknown id (404)
	w405 := httptest.NewRecorder()
	a.ServeHTTP(w405, mkAdminReq(http.MethodGet, "/_lyn/admin/api/invoke", nil, true))
	if w405.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 on GET invoke, got %d", w405.Code)
	}
	w400 := httptest.NewRecorder()
	a.ServeHTTP(w400, mkAdminReq(http.MethodPost, "/_lyn/admin/api/invoke", map[string]any{"id": "  "}, true))
	if w400.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on empty id, got %d", w400.Code)
	}
	w404 := httptest.NewRecorder()
	a.ServeHTTP(w404, mkAdminReq(http.MethodPost, "/_lyn/admin/api/invoke", map[string]any{"id": "nope"}, true))
	if w404.Code != http.StatusNotFound {
		t.Fatalf("expected 404 on unknown id, got %d", w404.Code)
	}

	// Invoke all registered handlers & verify coercion, defaults, errors, *lyn.Response
	wMap := httptest.NewRecorder()
	a.ServeHTTP(wMap, mkAdminReq(http.MethodPost, "/_lyn/admin/api/invoke", map[string]any{"id": "registered:reg.map", "args": map[string]any{"limit": 10}}, true))
	if wMap.Code != http.StatusOK {
		t.Fatalf("reg.map failed: %d %s", wMap.Code, wMap.Body.String())
	}

	wTyped := httptest.NewRecorder()
	a.ServeHTTP(wTyped, mkAdminReq(http.MethodPost, "/_lyn/admin/api/invoke", map[string]any{
		"id":   "registered:reg.typed",
		"args": map[string]any{"n": "42", "f": "3.5", "b": "true"},
	}, true))
	if wTyped.Code != http.StatusOK || !strings.Contains(wTyped.Body.String(), `"n":42`) || !strings.Contains(wTyped.Body.String(), `"fallback-val"`) {
		t.Fatalf("reg.typed coercion failed: %d %s", wTyped.Code, wTyped.Body.String())
	}

	// Invalid coercion -> 422 RpcError with field errors
	wBadCoerce := httptest.NewRecorder()
	a.ServeHTTP(wBadCoerce, mkAdminReq(http.MethodPost, "/_lyn/admin/api/invoke", map[string]any{
		"id":   "registered:reg.typed",
		"args": map[string]any{"n": "not-an-int"},
	}, true))
	if wBadCoerce.Code != http.StatusUnprocessableEntity || !strings.Contains(wBadCoerce.Body.String(), `"errors"`) {
		t.Fatalf("expected 422 coercion error, got %d %s", wBadCoerce.Code, wBadCoerce.Body.String())
	}

	for _, id := range []string{"registered:reg.void", "registered:reg.err_ok", "registered:reg.single_val", "registered:reg.resp_json"} {
		w := httptest.NewRecorder()
		a.ServeHTTP(w, mkAdminReq(http.MethodPost, "/_lyn/admin/api/invoke", map[string]any{"id": id}, true))
		if w.Code != http.StatusOK {
			t.Errorf("invoke %s failed: %d %s", id, w.Code, w.Body.String())
		}
	}

	// Plain error exposes message in dev mode, hides in non-dev/non-debug mode
	wErrDev := httptest.NewRecorder()
	a.ServeHTTP(wErrDev, mkAdminReq(http.MethodPost, "/_lyn/admin/api/invoke", map[string]any{"id": "registered:reg.err_fail"}, true))
	if wErrDev.Code != http.StatusInternalServerError || !strings.Contains(wErrDev.Body.String(), "boom-err") {
		t.Fatalf("expected 500 with boom-err, got %d %s", wErrDev.Code, wErrDev.Body.String())
	}
	a.AllowLoopbackDev = false
	app.Debug, app.Hot = false, false
	a.Guard = func(*http.Request) bool { return true }
	wErrProd := httptest.NewRecorder()
	a.ServeHTTP(wErrProd, mkAdminReq(http.MethodPost, "/_lyn/admin/api/invoke", map[string]any{"id": "registered:reg.err_fail"}, true))
	if wErrProd.Code != http.StatusInternalServerError || strings.Contains(wErrProd.Body.String(), "boom-err") {
		t.Fatalf("expected sanitized 500 in prod, got %d %s", wErrProd.Code, wErrProd.Body.String())
	}
	// Restore loopback dev for remaining checks
	a.Guard = nil
	a.AllowLoopbackDev = true

	// RpcError with status=0 -> 400 + errors field
	wRpcErr := httptest.NewRecorder()
	a.ServeHTTP(wRpcErr, mkAdminReq(http.MethodPost, "/_lyn/admin/api/invoke", map[string]any{"id": "registered:reg.rpc_err"}, true))
	if wRpcErr.Code != http.StatusBadRequest || !strings.Contains(wRpcErr.Body.String(), `"errors"`) {
		t.Fatalf("expected 400 RpcError, got %d %s", wRpcErr.Code, wRpcErr.Body.String())
	}

	// *lyn.Response with 418 plain text body
	wTeapot := httptest.NewRecorder()
	a.ServeHTTP(wTeapot, mkAdminReq(http.MethodPost, "/_lyn/admin/api/invoke", map[string]any{"id": "registered:reg.resp_text_err"}, true))
	if wTeapot.Code != http.StatusTeapot || !strings.Contains(wTeapot.Body.String(), "plain teapot") {
		t.Fatalf("expected 418 response, got %d %s", wTeapot.Code, wTeapot.Body.String())
	}

	// Non-func handler error
	wNotFunc := httptest.NewRecorder()
	a.ServeHTTP(wNotFunc, mkAdminReq(http.MethodPost, "/_lyn/admin/api/invoke", map[string]any{"id": "registered:reg.notfunc"}, true))
	if wNotFunc.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 for non-func registered handler, got %d", wNotFunc.Code)
	}

	// Admin-only func invocation: Enforcer error, Permissions error, then success
	app.Enforcer = stubAdminPolicyEnforcer{err: lyn.NewRpcError("policy denied", http.StatusForbidden)}
	wPolDeny := httptest.NewRecorder()
	a.ServeHTTP(wPolDeny, mkAdminReq(http.MethodPost, "/_lyn/admin/api/invoke", map[string]any{"id": "admin_rpc:ProtectedAdminFunc"}, true))
	if wPolDeny.Code != http.StatusForbidden {
		t.Fatalf("expected 403 from App.Enforcer, got %d", wPolDeny.Code)
	}
	app.Enforcer = stubAdminPolicyEnforcer{} // without one, the console's own auth manager enforces //lyn:auth

	lyn.SetPermissionEnforcer(stubAdminPermEnforcer{err: lyn.NewRpcError("perm denied", http.StatusForbidden)})
	wPermDeny := httptest.NewRecorder()
	a.ServeHTTP(wPermDeny, mkAdminReq(http.MethodPost, "/_lyn/admin/api/invoke", map[string]any{"id": "admin_rpc:ProtectedAdminFunc"}, true))
	if wPermDeny.Code != http.StatusForbidden {
		t.Fatalf("expected 403 from PermissionEnforcer, got %d", wPermDeny.Code)
	}
	lyn.SetPermissionEnforcer(stubAdminPermEnforcer{err: nil})
	defer lyn.SetPermissionEnforcer(auth.DefaultPermissions)
	wAdminFuncOK := httptest.NewRecorder()
	a.ServeHTTP(wAdminFuncOK, mkAdminReq(http.MethodPost, "/_lyn/admin/api/invoke", map[string]any{
		"id":   "admin_rpc:ProtectedAdminFunc",
		"args": map[string]any{"k": "v"},
	}, true))
	if wAdminFuncOK.Code != http.StatusOK || !strings.Contains(wAdminFuncOK.Body.String(), `"ran":true`) {
		t.Fatalf("expected 200 for ProtectedAdminFunc, got %d %s", wAdminFuncOK.Code, wAdminFuncOK.Body.String())
	}

	// Item access check denial during invoke and Discover(r, true)
	a.Guard = func(*http.Request) bool { return true }
	wDenyItem := httptest.NewRecorder()
	a.ServeHTTP(wDenyItem, mkAdminReq(http.MethodPost, "/_lyn/admin/api/invoke", map[string]any{"id": "registered:reg.restricted"}, true))
	if wDenyItem.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when user cannot access restricted item, got %d", wDenyItem.Code)
	}
	filtered := a.Discover(mkAdminReq(http.MethodGet, "/_lyn/admin/api/schema", nil, true), true)
	for _, it := range filtered.Items {
		if it.ID == "registered:reg.restricted" {
			t.Fatal("expected restricted item filtered out of Discover(r, true)")
		}
	}
}

func TestAdminRbacAPIsErrorAndUpdatePaths(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	t.Setenv("LYN_ADMIN_PASSWORD", "")
	t.Setenv("LYN_ADMIN_PASSWORD_HASH", "")

	st := &adminMockSQLState{tables: []string{"users"}}
	conn := openAdminMockDB(t, st)
	pm := auth.NewPermissionManager(auth.NewManager(nil))

	a, err := NewAdmin(t.TempDir(), lyn.NewApp(), AdminOptions{
		Auth:             auth.NewManager(nil),
		Permissions:      pm,
		AllowLoopbackDev: lyn.BoolPtr(true),
		RequireLogin:     lyn.BoolPtr(false),
	})
	if err != nil {
		t.Fatal(err)
	}

	// Wrong HTTP methods -> 405 on all 5 RBAC routes
	for _, tc := range []struct{ method, path string }{
		{http.MethodPost, "/_lyn/admin/api/rbac"},
		{http.MethodPut, "/_lyn/admin/api/rbac/permissions"},
		{http.MethodPut, "/_lyn/admin/api/rbac/roles"},
		{http.MethodPut, "/_lyn/admin/api/rbac/groups"},
		{http.MethodPost, "/_lyn/admin/api/rbac/inspect"},
	} {
		w := httptest.NewRecorder()
		a.ServeHTTP(w, mkAdminReq(tc.method, tc.path, nil, true))
		if w.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s %s: got %d, want 405", tc.method, tc.path, w.Code)
		}
	}

	// Bad JSON -> 400 on POST permissions/roles/groups
	for _, p := range []string{"/_lyn/admin/api/rbac/permissions", "/_lyn/admin/api/rbac/roles", "/_lyn/admin/api/rbac/groups"} {
		w := httptest.NewRecorder()
		a.ServeHTTP(w, mkAdminReq(http.MethodPost, p, "{bad-json", true))
		if w.Code != http.StatusBadRequest {
			t.Errorf("POST %s bad JSON: got %d, want 400", p, w.Code)
		}
	}

	// Validation errors -> 422
	wBadPerm := httptest.NewRecorder()
	a.ServeHTTP(wBadPerm, mkAdminReq(http.MethodPost, "/_lyn/admin/api/rbac/permissions", map[string]any{"key": "INVALID KEY!"}, true))
	if wBadPerm.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 invalid perm key, got %d", wBadPerm.Code)
	}
	wBadRole := httptest.NewRecorder()
	a.ServeHTTP(wBadRole, mkAdminReq(http.MethodPost, "/_lyn/admin/api/rbac/roles", map[string]any{"name": ""}, true))
	if wBadRole.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 blank role name, got %d", wBadRole.Code)
	}
	wBadGrp := httptest.NewRecorder()
	a.ServeHTTP(wBadGrp, mkAdminReq(http.MethodPost, "/_lyn/admin/api/rbac/groups", map[string]any{"name": ""}, true))
	if wBadGrp.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 blank group name, got %d", wBadGrp.Code)
	}

	// Create then UPDATE role (id > 0) and group (id > 0), with nil slices defaulted
	wCR := httptest.NewRecorder()
	a.ServeHTTP(wCR, mkAdminReq(http.MethodPost, "/_lyn/admin/api/rbac/roles", map[string]any{"name": "Ops"}, true))
	var crResp struct {
		Role struct{ ID int64 } `json:"role"`
	}
	_ = json.Unmarshal(wCR.Body.Bytes(), &crResp)
	wUR := httptest.NewRecorder()
	a.ServeHTTP(wUR, mkAdminReq(http.MethodPost, "/_lyn/admin/api/rbac/roles", map[string]any{"id": crResp.Role.ID, "name": "Ops Lead"}, true))
	if wUR.Code != http.StatusOK {
		t.Fatalf("update role failed: %d %s", wUR.Code, wUR.Body.String())
	}

	wCG := httptest.NewRecorder()
	a.ServeHTTP(wCG, mkAdminReq(http.MethodPost, "/_lyn/admin/api/rbac/groups", map[string]any{"name": "Team"}, true))
	var cgResp struct {
		Group struct{ ID int64 } `json:"group"`
	}
	_ = json.Unmarshal(wCG.Body.Bytes(), &cgResp)
	wUG := httptest.NewRecorder()
	a.ServeHTTP(wUG, mkAdminReq(http.MethodPost, "/_lyn/admin/api/rbac/groups", map[string]any{"id": cgResp.Group.ID, "name": "Team Updated"}, true))
	if wUG.Code != http.StatusOK {
		t.Fatalf("update group failed: %d %s", wUG.Code, wUG.Body.String())
	}

	// DELETE via query string + missing ID -> 400
	wDelRoleMissing := httptest.NewRecorder()
	a.ServeHTTP(wDelRoleMissing, mkAdminReq(http.MethodDelete, "/_lyn/admin/api/rbac/roles", nil, true))
	if wDelRoleMissing.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 deleting role without id, got %d", wDelRoleMissing.Code)
	}
	wDelRoleQ := httptest.NewRecorder()
	a.ServeHTTP(wDelRoleQ, mkAdminReq(http.MethodDelete, fmt.Sprintf("/_lyn/admin/api/rbac/roles?id=%d", crResp.Role.ID), nil, true))
	if wDelRoleQ.Code != http.StatusOK {
		t.Fatalf("expected 200 deleting role via query id, got %d", wDelRoleQ.Code)
	}

	wDelGrpMissing := httptest.NewRecorder()
	a.ServeHTTP(wDelGrpMissing, mkAdminReq(http.MethodDelete, "/_lyn/admin/api/rbac/groups", nil, true))
	if wDelGrpMissing.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 deleting group without id, got %d", wDelGrpMissing.Code)
	}
	wDelGrpQ := httptest.NewRecorder()
	a.ServeHTTP(wDelGrpQ, mkAdminReq(http.MethodDelete, fmt.Sprintf("/_lyn/admin/api/rbac/groups?id=%d", cgResp.Group.ID), nil, true))
	if wDelGrpQ.Code != http.StatusOK {
		t.Fatalf("expected 200 deleting group via query id, got %d", wDelGrpQ.Code)
	}

	wDelPermQ := httptest.NewRecorder()
	a.ServeHTTP(wDelPermQ, mkAdminReq(http.MethodDelete, "/_lyn/admin/api/rbac/permissions?key=missing.perm", nil, true))
	if wDelPermQ.Code != http.StatusOK {
		t.Fatalf("expected 200 deleting perm via query key, got %d", wDelPermQ.Code)
	}

	// Inspect missing userId -> 400
	wInsMissing := httptest.NewRecorder()
	a.ServeHTTP(wInsMissing, mkAdminReq(http.MethodGet, "/_lyn/admin/api/rbac/inspect", nil, true))
	if wInsMissing.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 inspect without userId, got %d", wInsMissing.Code)
	}

	// apiRbacState with DB attached triggers EnsureTables + InspectUser error path when DB fails
	pm.SetDB(conn)
	wStateDB := httptest.NewRecorder()
	a.ServeHTTP(wStateDB, mkAdminReq(http.MethodGet, "/_lyn/admin/api/rbac", nil, true))
	if wStateDB.Code != http.StatusOK {
		t.Fatalf("expected 200 rbac state with DB, got %d %s", wStateDB.Code, wStateDB.Body.String())
	}
	st.failQuery = true
	wInsErr := httptest.NewRecorder()
	a.ServeHTTP(wInsErr, mkAdminReq(http.MethodGet, "/_lyn/admin/api/rbac/inspect?userId=1", nil, true))
	if wInsErr.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 inspect when DB query fails, got %d", wInsErr.Code)
	}
}

// -----------------------------------------------------------------------------
// Pure Helper Unit Tests (inferAdminMeta, matchesAdminConvention, coerceReflectArg, etc.)

func TestAdminPureHelpersCoverage(t *testing.T) {
	// matchesAdminConvention
	if !matchesAdminConvention("foo", "/admin", nil) ||
		!matchesAdminConvention("foo", "/x/admin/y", nil) ||
		!matchesAdminConvention("admin_sync", "", nil) ||
		!matchesAdminConvention("AdminUsers", "", nil) ||
		!matchesAdminConvention("foo", "", &lyn.AuthMeta{Ability: "admin.read"}) ||
		matchesAdminConvention("PublicView", "/public", nil) {
		t.Fatal("matchesAdminConvention failed on one or more cases")
	}

	// inferAdminMeta covering every type & group derivation branch
	metaCases := []struct {
		fn, method, pattern string
		params              []lyn.ParamMeta
		wantType, wantGroup string
	}{
		{"ImportUsers", http.MethodPost, "/api/admin/users/import", []lyn.ParamMeta{{Name: "file", Type: "*lyn.UploadedFile"}}, lyn.AdminImport, "Users"},
		{"billing.GetStats", http.MethodPost, "", nil, lyn.AdminStats, "Billing"},
		{"ui.AuditLog", http.MethodPost, "", nil, lyn.AdminLog, "General"},
		{"pkg/sales.RevenueChart", http.MethodPost, "", nil, lyn.AdminChart, "Sales"},
		{"SystemHealth", http.MethodPost, "", nil, lyn.AdminDetail, "General"},
		{"ListOrders", http.MethodPost, "", nil, lyn.AdminTable, "General"},
		{"ResetCache", http.MethodPost, "", nil, lyn.AdminAction, "General"},
		{"CreateCoupon", http.MethodPost, "", []lyn.ParamMeta{{Name: "code", Type: "string"}}, lyn.AdminForm, "General"},
		{"Ping", http.MethodPost, "", nil, lyn.AdminAction, "General"},
	}
	for _, tc := range metaCases {
		got := inferAdminMeta(tc.fn, tc.method, tc.pattern, tc.params)
		if got.Type != tc.wantType || got.Group != tc.wantGroup {
			t.Errorf("inferAdminMeta(%s): got type=%q group=%q, want type=%q group=%q", tc.fn, got.Type, got.Group, tc.wantType, tc.wantGroup)
		}
	}

	// shortFuncName, adminSlugify, normalizeUserMap
	if shortFuncName("a/b/Fn") != "Fn" || shortFuncName("pkg.Fn") != "Fn" || shortFuncName("Plain") != "Plain" {
		t.Fatal("shortFuncName failed")
	}
	if adminSlugify("!!!") != "general" || adminSlugify("User Groups") != "user-groups" {
		t.Fatal("adminSlugify failed")
	}
	if normalizeUserMap(nil) != nil {
		t.Fatal("expected nil for normalizeUserMap(nil)")
	}
	if m := normalizeUserMap(&auth.User{ID: "9", Email: "e@x.com"}); m["name"] != "e@x.com" {
		t.Fatalf("expected email fallback, got %+v", m)
	}
	if m := normalizeUserMap(&auth.User{ID: "9"}); m["name"] != "#9" {
		t.Fatalf("expected #9 fallback, got %+v", m)
	}

	// coerceReflectArg edge cases (unmarshalable value, bad string float/bool)
	if _, err := coerceReflectArg(func() {}, reflect.TypeOf(0)); err == nil {
		t.Fatal("expected marshal error for func value")
	}
	if _, err := coerceReflectArg("bad-float", reflect.TypeOf(float64(0))); err == nil {
		t.Fatal("expected float parse error")
	}
	if _, err := coerceReflectArg("bad-bool", reflect.TypeOf(false)); err == nil {
		t.Fatal("expected bool parse error")
	}
}
