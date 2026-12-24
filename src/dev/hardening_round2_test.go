package dev

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
	"github.com/lynjsx/lyn-go/src/db"
)

const r2Password = "correct horse battery"

// r2Console mounts an Admin Console over an in-memory user provider, with isolated stores.
func r2Console(t *testing.T, o AdminOptions, users ...*auth.User) (*Admin, *auth.MemoryUserProvider) {
	t.Helper()
	for _, k := range []string{"LYN_ADMIN_EMAIL", "LYN_ADMIN_USER", "LYN_ADMIN_PASSWORD", "LYN_ADMIN_PASSWORD_HASH", EnvAdminHosts} {
		t.Setenv(k, "")
	}
	hash, err := auth.HashPassword(r2Password)
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range users {
		u.PasswordHash = hash
	}
	prov := auth.NewMemoryUserProvider(users...)
	mgr := auth.NewManager(prov)
	mgr.Sessions = auth.NewSessionStore()
	mgr.RateLimiter = auth.NewRateLimiter()
	if o.Auth == nil {
		o.Auth = mgr
	}
	if o.Permissions == nil {
		o.Permissions = auth.NewPermissionManager(o.Auth)
	}
	a, err := NewAdmin(t.TempDir(), lyn.NewApp(), o)
	if err != nil {
		t.Fatal(err)
	}
	return a, prov
}

func r2Do(a *Admin, r *http.Request, cookies []*http.Cookie) *httptest.ResponseRecorder {
	for _, c := range cookies {
		if c.Value != "" {
			r.AddCookie(c)
		}
	}
	w := httptest.NewRecorder()
	a.ServeHTTP(w, r)
	return w
}

func r2Login(t *testing.T, a *Admin, email string) []*http.Cookie {
	t.Helper()
	w := r2Do(a, mkAdminReq(http.MethodPost, a.Prefix()+"/api/login", map[string]any{"email": email, "password": r2Password}, true), nil)
	if w.Code != http.StatusOK {
		t.Fatalf("login as %s: %d %s", email, w.Code, w.Body.String())
	}
	return w.Result().Cookies()
}

// H-13/H-45: //lyn:auth, //lyn:ratelimit and //lyn:middleware on an admin-only function apply even
// when the app never set an Enforcer.
func TestH45AdminFunctionGuardsRunWithoutAnEnforcer(t *testing.T) {
	ran := false
	lyn.RegisterAdminFunc("r2.WipeEverything", lyn.ServerFuncMeta{
		Auth:  &lyn.AuthMeta{Required: true, Ability: "superuser"},
		Admin: &lyn.AdminMeta{Group: "R2", Type: lyn.AdminAction, Ability: "console"},
		Call: func(context.Context, []json.RawMessage, map[string]json.RawMessage) (any, error) {
			ran = true
			return "wiped", nil
		},
	})
	a, _ := r2Console(t, AdminOptions{Ability: "console"}, &auth.User{ID: "1", Email: "s@example.com", Abilities: []string{"console"}})
	cookies := r2Login(t, a, "s@example.com")
	w := r2Do(a, mkAdminReq(http.MethodPost, a.Prefix()+"/api/invoke", map[string]any{"id": "admin_rpc:r2.WipeEverything"}, true), cookies)
	if ran || w.Code != http.StatusForbidden {
		t.Fatalf("//lyn:auth superuser was skipped: ran=%v status=%d %s", ran, w.Code, w.Body.String())
	}
}

// H-45: an account that may only open the console can't use the RBAC screens to become an administrator.
func TestH45LimitedAdminCannotEscalateThroughRbac(t *testing.T) {
	ctx := context.Background()
	a, _ := r2Console(t, AdminOptions{Ability: "console"},
		&auth.User{ID: "1", Email: "support@example.com", Role: "support", Abilities: []string{"console", "admin.rbac", "orders.*"}})
	pm := a.perms()
	super, err := pm.CreateRole(ctx, "Everything", "everything", "", []string{"*"})
	if err != nil {
		t.Fatal(err)
	}
	supers, err := pm.CreateUserGroup(ctx, "Supers", "supers", "", []int64{super.ID}, []string{"99"})
	if err != nil {
		t.Fatal(err)
	}
	orders, err := pm.CreateRole(ctx, "Orders", "orders", "", []string{"orders.view"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pm.SaveCustomPermission(ctx, "billing.refund", "Refund", "", ""); err != nil {
		t.Fatal(err)
	}
	cookies := r2Login(t, a, "support@example.com")
	call := func(method, path string, body map[string]any) int {
		return r2Do(a, mkAdminReq(method, a.Prefix()+"/api/rbac/"+path, body, true), cookies).Code
	}

	for _, tc := range []struct {
		name, method, path string
		body               map[string]any
	}{
		{"create a role with *", http.MethodPost, "roles", map[string]any{"name": "Mine", "permissions": []string{"*"}}},
		{"create a role with a key they lack", http.MethodPost, "roles", map[string]any{"name": "Mine2", "permissions": []string{"orders.view", "billing.refund"}}},
		{"create a role with a wider wildcard", http.MethodPost, "roles", map[string]any{"name": "Mine3", "permissions": []string{"billing.*"}}},
		{"give their role more", http.MethodPost, "roles", map[string]any{"id": orders.ID, "name": "Orders", "permissions": []string{"*"}}},
		{"weaken a role above theirs", http.MethodPost, "roles", map[string]any{"id": super.ID, "name": "Everything", "permissions": []string{}}},
		{"delete a role above theirs", http.MethodDelete, "roles", map[string]any{"id": super.ID}},
		{"join a group above theirs", http.MethodPost, "groups", map[string]any{"id": supers.ID, "name": "Supers", "roleIds": []int64{super.ID}, "memberIds": []string{"99", "1"}}},
		{"create a group with a role above theirs", http.MethodPost, "groups", map[string]any{"name": "G", "roleIds": []int64{super.ID}, "memberIds": []string{"1"}}},
		{"delete a group above theirs", http.MethodDelete, "groups", map[string]any{"id": supers.ID}},
		{"delete a permission they lack", http.MethodDelete, "permissions", map[string]any{"key": "billing.refund"}},
	} {
		if code := call(tc.method, tc.path, tc.body); code != http.StatusForbidden {
			t.Errorf("%s: status %d, want 403", tc.name, code)
		}
	}
	if got := pm.EffectivePermissionsForUser(&auth.User{ID: "1", Role: "support"}); len(got) != 0 {
		t.Fatalf("the account gained %v", got)
	}

	// What they hold they may still hand out.
	if code := call(http.MethodPost, "roles", map[string]any{"name": "Order viewers", "permissions": []string{"orders.view"}}); code != http.StatusOK {
		t.Fatalf("granting a permission they hold: status %d, want 200", code)
	}
	if code := call(http.MethodPost, "groups", map[string]any{"name": "Order desk", "roleIds": []int64{orders.ID}, "memberIds": []string{"7"}}); code != http.StatusOK {
		t.Fatalf("assigning a role they cover: status %d, want 200", code)
	}
}

// H-45: an administrator account manages every role.
func TestH45FullAdminManagesRbac(t *testing.T) {
	for _, u := range []*auth.User{
		{ID: "1", Email: "a@example.com", Role: "admin"},
		{ID: "1", Email: "a@example.com", Abilities: []string{"*"}},
	} {
		a, _ := r2Console(t, AdminOptions{Authenticate: func(string, string, *http.Request) (*auth.User, bool) { return u, true }})
		w := r2Do(a, mkAdminReq(http.MethodPost, a.Prefix()+"/api/rbac/roles", map[string]any{"name": "R", "permissions": []string{"*"}}, true), r2Login(t, a, u.Email))
		if w.Code != http.StatusOK {
			t.Errorf("%+v: status %d %s", u, w.Code, w.Body.String())
		}
	}
}

// H-45/H-53: a console session follows the account: demotion, deletion and revocation end it.
func TestH45ConsoleSessionFollowsTheAccount(t *testing.T) {
	schema := func(a *Admin, c []*http.Cookie) int {
		return r2Do(a, mkAdminReq(http.MethodGet, a.Prefix()+"/api/schema", nil, true), c).Code
	}
	newAdmin := func() (*Admin, *auth.MemoryUserProvider, []*http.Cookie) {
		a, p := r2Console(t, AdminOptions{Ability: "console"}, &auth.User{ID: "1", Email: "a@example.com", Abilities: []string{"console"}})
		c := r2Login(t, a, "a@example.com")
		if code := schema(a, c); code != http.StatusOK {
			t.Fatalf("fresh session: %d", code)
		}
		return a, p, c
	}

	a, p, c := newAdmin()
	p.Add(&auth.User{ID: "1", Email: "a@example.com", PasswordHash: r2Hash(t, p, "1")}) // same id, no abilities any more
	if code := schema(a, c); code != http.StatusForbidden {
		t.Errorf("demoted account: status %d, want 403", code)
	}

	a, _, c = newAdmin()
	a.Auth.Provider = auth.NewMemoryUserProvider()
	if code := schema(a, c); code != http.StatusUnauthorized {
		t.Errorf("deleted account: status %d, want 401", code)
	}

	a, _, c = newAdmin()
	r2Sleep()
	if err := a.Auth.RevokeUserTokens("1"); err != nil {
		t.Fatal(err)
	}
	if code := schema(a, c); code != http.StatusUnauthorized {
		t.Errorf("revoked sessions: status %d, want 401", code)
	}
}

// H-36: nobody signs in with a 64 MiB body, and reading one before the password check is free memory for anyone.
func TestH36AdminLoginBodyIsBounded(t *testing.T) {
	a, _ := r2Console(t, AdminOptions{Ability: "console"}, &auth.User{ID: "1", Email: "a@example.com"})
	body := &countingReader{prefix: `{"email":"a@example.com","password":"`, n: 64 << 20}
	r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080"+a.Prefix()+"/api/login", body)
	r.Host = "127.0.0.1:8080"
	r.Header.Set(AdminHeader, "1")
	w := r2Do(a, r, nil)
	if body.read > 2<<20 {
		t.Fatalf("read %d MiB of an unauthenticated login body (status %d)", body.read>>20, w.Code)
	}
}

type countingReader struct {
	prefix string
	n      int
	read   int
}

func (c *countingReader) Read(p []byte) (int, error) {
	if c.prefix != "" {
		n := copy(p, c.prefix)
		c.prefix = c.prefix[n:]
		return n, nil
	}
	if c.read >= c.n {
		return copy(p, `"}`), fmt.Errorf("end of test body")
	}
	for i := range p {
		p[i] = 'a'
	}
	c.read += len(p)
	return len(p), nil
}

// H-45: guessing one account's password from many addresses is limited too.
func TestH45AdminLoginIsLimitedPerAccount(t *testing.T) {
	calls := 0
	a, _ := r2Console(t, AdminOptions{Authenticate: func(string, string, *http.Request) (*auth.User, bool) { calls++; return nil, false }})
	for i := 0; i < 200; i++ {
		r := mkAdminReq(http.MethodPost, a.Prefix()+"/api/login", map[string]any{"email": []string{"Root@example.com", "root@example.com "}[i%2], "password": "x"}, true)
		r.RemoteAddr = fmt.Sprintf("203.0.113.%d:1000", i)
		r2Do(a, r, nil)
	}
	if calls > 50 {
		t.Fatalf("%d guesses at one account from 200 addresses", calls)
	}
}

// H-51: without configured authentication the console is for this machine only. A forged
// "Host: localhost" must not be enough to reach its login and sign in as an ordinary user.
func TestH51UnconfiguredConsoleRefusesRemoteClientsWithAForgedHost(t *testing.T) {
	t.Setenv("APP_ENV", "test") // (in production the console isn't mounted at all without a sign-in of its own)
	a, _ := r2Console(t, AdminOptions{AllowLoopbackDev: lyn.BoolPtr(false)}, &auth.User{ID: "7", Email: "customer@example.com", Role: "customer"})
	r := mkAdminReq(http.MethodPost, a.Prefix()+"/api/login", map[string]any{"email": "customer@example.com", "password": r2Password}, true)
	r.Host = "localhost"
	r.RemoteAddr = "203.0.113.9:4000"
	if w := r2Do(a, r, nil); w.Code != http.StatusForbidden {
		t.Fatalf("remote customer got %d %s", w.Code, strings.TrimSpace(w.Body.String()))
	}
}

// r2Sleep lets the millisecond clock used for revocation cut-offs move on.
func r2Sleep() { time.Sleep(3 * time.Millisecond) }

// H-44: text a customer typed must not run as a formula when an administrator opens the export.
func TestH44CsvExportNeutralisesFormulas(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not available")
	}
	// The shared admin.html escapes cells with csvText and escCsv inside exportCsv
	var lines []string
	for _, l := range strings.Split(adminPageFile, "\n") {
		if t := strings.TrimSpace(l); strings.HasPrefix(t, "const csvText = ") || strings.HasPrefix(t, "const escCsv = ") {
			lines = append(lines, t)
		}
	}
	if len(lines) != 2 {
		t.Fatal("the CSV export has no csvText/escCsv: cells are exported as typed")
	}
	script := strings.Join(lines, "\n") + "\nconst csvCell = escCsv;\n" +
		`console.log(JSON.stringify(['=HYPERLINK("http://x")','+1+cmd','-2+3','@SUM(1)','\tx','\r=1','-5','-5.25',-7,'+3','1e5','plain','a=b',null].map(csvCell)))`
	out, err := exec.Command(node, "-e", script).Output()
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	want := []string{`"'=HYPERLINK(""http://x"")"`, `"'+1+cmd"`, `"'-2+3"`, `"'@SUM(1)"`, "\"'\tx\"", "\"'\r=1\"", `"-5"`, `"-5.25"`, `"-7"`, `"+3"`, `"1e5"`, `"plain"`, `"a=b"`, `""`}
	if !slices.Equal(got, want) {
		t.Fatalf("csvCell:\n got %q\nwant %q", got, want)
	}
}

// H-45: without an Ability, Guard or Authenticate only administrators get in, not every account of the app.
func TestH45OnlyAdministratorsEnterAnUnconfiguredConsole(t *testing.T) {
	a, p := r2Console(t, AdminOptions{},
		&auth.User{ID: "1", Email: "customer@example.com", Role: "customer"},
		&auth.User{ID: "2", Email: "boss@example.com", Role: "admin"},
		&auth.User{ID: "3", Email: "root@example.com"})
	root, err := a.perms().CreateRole(context.Background(), "Root", "root", "", []string{"*"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.perms().CreateUserGroup(context.Background(), "Roots", "roots", "", []int64{root.ID}, []string{"3"}); err != nil {
		t.Fatal(err)
	}
	login := func(email string) *httptest.ResponseRecorder {
		return r2Do(a, mkAdminReq(http.MethodPost, a.Prefix()+"/api/login", map[string]any{"email": email, "password": r2Password}, true), nil)
	}
	schema := func(c []*http.Cookie) int {
		return r2Do(a, mkAdminReq(http.MethodGet, a.Prefix()+"/api/schema", nil, true), c).Code
	}
	w := login("customer@example.com")
	if w.Code != http.StatusForbidden || schema(w.Result().Cookies()) == http.StatusOK {
		t.Errorf("an ordinary account signed in to the console: login %d, schema %d", w.Code, schema(w.Result().Cookies()))
	}
	if code := schema(r2Login(t, a, "root@example.com")); code != http.StatusOK {
		t.Errorf("account holding *: status %d, want 200", code)
	}
	boss := r2Login(t, a, "boss@example.com")
	if code := schema(boss); code != http.StatusOK {
		t.Errorf("admin role: status %d, want 200", code)
	}
	p.Add(&auth.User{ID: "2", Email: "boss@example.com", Role: "customer", PasswordHash: r2Hash(t, p, "2")})
	if code := schema(boss); code != http.StatusForbidden {
		t.Errorf("demoted administrator: status %d, want 403", code)
	}
}

// H-45: entering the console is not managing access: that takes an administrator or admin.rbac.
func TestH45RbacNeedsAnAdministratorOrAdminRbac(t *testing.T) {
	for _, tc := range []struct {
		abilities []string
		want      int
	}{
		{[]string{"console", "orders.*"}, http.StatusForbidden},
		{[]string{"console", "admin.rbac"}, http.StatusOK},
		{[]string{"console", "admin.*"}, http.StatusOK},
	} {
		a, _ := r2Console(t, AdminOptions{Ability: "console"}, &auth.User{ID: "1", Email: "s@example.com", Role: "support", Abilities: tc.abilities})
		c := r2Login(t, a, "s@example.com")
		for _, path := range []string{"rbac", "rbac/inspect?userId=1"} {
			if w := r2Do(a, mkAdminReq(http.MethodGet, a.Prefix()+"/api/"+path, nil, true), c); w.Code != tc.want {
				t.Errorf("%v %s: status %d, want %d", tc.abilities, path, w.Code, tc.want)
			}
		}
		if w := r2Do(a, mkAdminReq(http.MethodPost, a.Prefix()+"/api/rbac/roles", map[string]any{"name": "Empty"}, true), c); w.Code != tc.want {
			t.Errorf("%v create a role: status %d, want %d", tc.abilities, w.Code, tc.want)
		}
	}
}

// H-45: where a Guard decides who enters, a console session that has ended doesn't count as "no account,
// so the administrator".
func TestH45EndedSessionBehindAGuardIsNotAnAdministrator(t *testing.T) {
	a, _ := r2Console(t, AdminOptions{Guard: func(*http.Request) bool { return true }}, &auth.User{ID: "1", Email: "s@example.com", Role: "support"})
	c := r2Login(t, a, "s@example.com")
	a.Auth.Provider = auth.NewMemoryUserProvider() // the account is deleted
	w := r2Do(a, mkAdminReq(http.MethodPost, a.Prefix()+"/api/rbac/roles", map[string]any{"name": "Mine", "permissions": []string{"*"}}, true), c)
	if w.Code != http.StatusForbidden {
		t.Fatalf("status %d, want 403", w.Code)
	}
}

// H-53: changing the password signs the console out everywhere.
func TestH53PasswordChangeEndsConsoleSessions(t *testing.T) {
	a, p := r2Console(t, AdminOptions{Ability: "console"}, &auth.User{ID: "1", Email: "a@example.com", Abilities: []string{"console"}})
	c := r2Login(t, a, "a@example.com")
	hash, err := auth.HashPassword("another password")
	if err != nil {
		t.Fatal(err)
	}
	p.Add(&auth.User{ID: "1", Email: "a@example.com", Abilities: []string{"console"}, PasswordHash: hash})
	if w := r2Do(a, mkAdminReq(http.MethodGet, a.Prefix()+"/api/schema", nil, true), c); w.Code != http.StatusUnauthorized {
		t.Fatalf("session from before the password change: status %d, want 401", w.Code)
	}
}

func r2Hash(t *testing.T, p *auth.MemoryUserProvider, id string) string {
	t.Helper()
	u, err := p.FindByID(id)
	if err != nil || u == nil {
		t.Fatalf("user %s: %v", id, err)
	}
	return u.PasswordHash
}

// H-42: Studio's SQL check must split a statement the way the connected database does. Each of these hid
// a write or a file read from it (integration/studio_sql_test.go runs them against real servers).
func TestH42StudioSQLFollowsTheDatabasesQuoting(t *testing.T) {
	refused := map[db.Dialect][]string{
		db.DialectPostgres: {
			"SELECT 1 --\r; COMMIT; DROP TABLE t",
			"SELECT 1 /* /* */ ' */ ; COMMIT; DROP TABLE t; --'",
			"SELECT $$ ' $$ ; COMMIT; DROP TABLE t; --'",
			"SELECT $a$ ' $a$ ; COMMIT; DROP TABLE t; --'",
			"SELECT 1$$ ' $$ ; COMMIT; DROP TABLE t; --'",
			"SELECT ARRAY['] '] ; COMMIT; DROP TABLE t; --']",
			"SELECT (ARRAY[pg_read_file('/etc/passwd')])[1]",
			`SELECT "pg_read_file"('/etc/passwd')`,
			`SELECT U&"pg!005fread_file" UESCAPE '!' ('/etc/passwd')`,
			"SELECT pg_advisory_lock(7)", "SELECT lo_create(1)", "SELECT query_to_xml('select 1', true, true, '')",
			"SELECT pg_logical_emit_message(false, 'a', 'b')", "SELECT pg_create_restore_point('x')",
			"SELECT 1 ` '` ; COMMIT; DROP TABLE t; --'",
		},
		db.DialectMySQL: {
			"SELECT 1 --1 INTO OUTFILE '/tmp/x'", "SELECT 1 --1 ; COMMIT; DROP TABLE t",
			"SELECT 1 # '\n INTO OUTFILE '/tmp/x' # '",
			`SELECT "a\" , " INTO OUTFILE '/tmp/x' -- "`,
			"SELECT 1 /*M! INTO OUTFILE '/tmp/x' */", "SELECT 1.0INTO @x",
			"SELECT `load_file`('/etc/passwd')", "SELECT GET_LOCK('x', 0)",
		},
		db.DialectSQLServer: {
			"SELECT 1 AS [a]]'] ; COMMIT; DROP TABLE t --'", "SELECT 1 SHUTDOWN", "SELECT 1.0INTO t2",
			"SELECT 1 /* /* */ ' */ DROP TABLE t --'", "SELECT 1 DROP TABLE t",
		},
		db.DialectSQLite: {`SELECT "load_extension"('x')`, "SELECT [load_extension]('x')", "SELECT 1\x00; DROP TABLE t"},
	}
	for d, list := range refused {
		for _, q := range list {
			if got, err := checkReadOnlySQL(d, q); err == nil {
				t.Errorf("%s: %q was allowed as %q", d, q, got)
			}
		}
	}
	allowed := map[db.Dialect][]string{
		db.DialectPostgres: {
			"SELECT ARRAY[1, 2], tags[1] FROM t WHERE data #>> '{a,b}' = 'x'", "SELECT * FROM t WHERE id = $1 OR id = $2",
			"SELECT 1 -- note\r\nFROM t", "SELECT lo_price, \"update\" FROM t /* note */", "SELECT pg_size_pretty(pg_database_size('x'))",
		},
		db.DialectMySQL:     {"SELECT `update`, \"a\" FROM t -- note", "SELECT 1 --\nFROM t"},
		db.DialectSQLServer: {"SELECT TOP 5 [set], [a]]b] FROM #tmp", "SELECT backup_date FROM t"},
		db.DialectSQLite:    {"SELECT [set], `do` FROM t --note", "SELECT count(*) FROM t WHERE a = 1e3"},
	}
	for d, list := range allowed {
		for _, q := range list {
			if _, err := checkReadOnlySQL(d, q); err != nil {
				t.Errorf("%s: %q was refused: %v", d, q, err)
			}
		}
	}
}
