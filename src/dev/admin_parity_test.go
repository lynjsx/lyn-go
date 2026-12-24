package dev

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
)

// The Admin Console part of docs/studio-api.md: the shared pages served as they are, and the API's shapes.

func parityAdmin(t *testing.T, o AdminOptions, app *lyn.App) *Admin {
	t.Helper()
	for _, k := range []string{"LYN_ADMIN_EMAIL", "LYN_ADMIN_USER", "LYN_ADMIN_PASSWORD", "LYN_ADMIN_PASSWORD_HASH", EnvAdminHosts} {
		t.Setenv(k, "")
	}
	if app == nil {
		app = lyn.NewApp()
	}
	if o.Auth == nil {
		o.Auth = auth.NewManager(nil)
		o.Auth.Sessions = auth.NewSessionStore()
	}
	if o.Permissions == nil {
		o.Permissions = auth.NewPermissionManager(o.Auth)
	}
	a, err := NewAdmin(t.TempDir(), app, o)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func parityJSON(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatalf("not JSON (%d): %s", w.Code, w.Body.String())
	}
	return m
}

func TestAdminSchemaCarriesFrameworkFeaturesAndText(t *testing.T) {
	lyn.ResetAdmin()
	defer lyn.ResetAdmin()
	a := parityAdmin(t, AdminOptions{AllowLoopbackDev: lyn.BoolPtr(true), RequireLogin: lyn.BoolPtr(false)}, nil)
	w := httptest.NewRecorder()
	a.ServeHTTP(w, mkAdminReq(http.MethodGet, "/_lyn/admin/api/schema", nil, true))
	if w.Code != http.StatusOK {
		t.Fatalf("schema: %d %s", w.Code, w.Body.String())
	}
	m := parityJSON(t, w)
	fw, _ := m["framework"].(map[string]any)
	for k, want := range map[string]string{"name": "Lyn Go", "id": "lyn-go", "lang": "go", "version": lyn.Version, "fileExt": ".lyng", "runtime": "Go"} {
		if fw[k] != want {
			t.Errorf("framework.%s = %v, want %q", k, fw[k], want)
		}
	}
	for _, k := range []string{"runtimeVersion", "componentsRepo", "keywords"} {
		if fw[k] == nil {
			t.Errorf("framework.%s missing", k)
		}
	}
	var features []string
	for _, f := range m["features"].([]any) {
		features = append(features, f.(string))
	}
	if want := []string{"groups", "login", "devLogin", "rbac", "rbac.inspect", "docs", "csv.import", "csv.export"}; !slices.Equal(features, want) {
		t.Errorf("features = %v, want all %v", features, want)
	}
	text, _ := m["text"].(map[string]any)
	for _, k := range []string{"emptyTitle", "emptyIntro", "emptyCode", "discoveryAttribute", "discoveryRegistered", "groupSnippet", "permissionAttr", "rbacDbWarn", "rbacNoPermissions"} {
		if s, _ := text[k].(string); s == "" {
			t.Errorf("text.%s missing", k)
		}
	}
	for k, v := range text {
		if s := v.(string); strings.Contains(s, "#[") || strings.Contains(s, "<?php") || strings.Contains(s, "$app") || strings.Contains(s, "::") {
			t.Errorf("text.%s has PHP in it: %s", k, s)
		}
	}
	if _, ok := m["goVersion"]; ok {
		t.Error("goVersion is now framework.runtimeVersion")
	}
	for _, k := range []string{"ok", "title", "prefix", "rpcPath", "studioUrl", "mode", "loggedIn", "loginAvailable", "user", "rbacSummary", "counts", "groups", "items"} {
		if _, ok := m[k]; !ok {
			t.Errorf("schema.%s missing", k)
		}
	}
}

func TestAdminItemShapesForTheSharedPage(t *testing.T) {
	lyn.ResetAdmin()
	defer lyn.ResetAdmin()
	routes := lyn.NewRouteTable()
	routes.RegisterEndpoint(lyn.EndpointRoute{
		Name: "api.ImportUsers", Method: http.MethodPost, Pattern: "/api/admin/users/import",
		Params:      []lyn.ParamMeta{{Name: "file", Type: "*lyn.UploadedFile"}, {Name: "dryRun", Type: "bool"}, {Name: "limit", Type: "int"}, {Name: "ids", Type: "[]int"}, {Name: "ratio", Type: "float64"}},
		Auth:        &lyn.AuthMeta{Required: true, Ability: "admin"},
		RateLimit:   &lyn.RateLimitMeta{Max: 5, DecaySeconds: 60},
		Admin:       &lyn.AdminMeta{Group: "Users", Type: lyn.AdminImport, Columns: []string{"name", "email"}},
		Permissions: []lyn.PermissionMeta{{Key: "users.import", Enforce: true}},
		Handle:      func(context.Context, map[string]string, url.Values, []byte) (any, error) { return nil, nil },
	})
	app := lyn.NewApp()
	app.Routes = routes
	app.Server = lyn.NewServerRegistry()
	a := parityAdmin(t, AdminOptions{AllowLoopbackDev: lyn.BoolPtr(true), RequireLogin: lyn.BoolPtr(false)}, app)
	w := httptest.NewRecorder()
	a.ServeHTTP(w, mkAdminReq(http.MethodGet, "/_lyn/admin/api/schema", nil, true))
	var schema struct {
		Items  []map[string]any `json:"items"`
		Groups []map[string]any `json:"groups"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &schema); err != nil || len(schema.Items) != 1 {
		t.Fatalf("schema: %d %s", w.Code, w.Body.String())
	}
	it := schema.Items[0]
	if it["discovery"] != "attribute" || it["hasUpload"] != true || it["type"] != "import" || it["id"] != "endpoint:POST:/api/admin/users/import" {
		t.Errorf("item = %v", it)
	}
	var attrs []string
	for _, x := range it["attributes"].([]any) {
		attrs = append(attrs, x.(string))
	}
	if want := []string{"//lyn:auth admin", "//lyn:ratelimit 5 60", "//lyn:admin Users:import", "//lyn:permission users.import"}; !slices.Equal(attrs, want) {
		t.Errorf("attributes = %q, want %q", attrs, want)
	}
	want := map[string][2]string{"file": {"mixed", "file"}, "dryRun": {"bool", "body"}, "limit": {"int", "body"}, "ids": {"array", "body"}, "ratio": {"float", "body"}}
	for _, p := range it["params"].([]any) {
		pm := p.(map[string]any)
		w := want[pm["name"].(string)]
		if pm["valueType"] != w[0] || pm["source"] != w[1] {
			t.Errorf("param %v: valueType=%v source=%v, want %v", pm["name"], pm["valueType"], pm["source"], w)
		}
	}
	if types, ok := schema.Groups[0]["types"].(map[string]any); !ok || types["import"] != float64(1) {
		t.Errorf("group types = %v", schema.Groups[0]["types"])
	}
}

func TestAdminDocsAreGoAndKeepTheirStructure(t *testing.T) {
	a := parityAdmin(t, AdminOptions{AllowLoopbackDev: lyn.BoolPtr(true), RequireLogin: lyn.BoolPtr(false)}, nil)
	w := httptest.NewRecorder()
	a.ServeHTTP(w, mkAdminReq(http.MethodGet, "/_lyn/admin/api/docs", nil, true))
	if w.Code != http.StatusOK {
		t.Fatalf("docs: %d %s", w.Code, w.Body.String())
	}
	var docs struct {
		OK       bool `json:"ok"`
		Sections []struct {
			ID, Label, Icon, Keywords, HTML string
		} `json:"sections"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &docs); err != nil || !docs.OK {
		t.Fatalf("docs: %s", w.Body.String())
	}
	var ids []string
	all := ""
	for _, s := range docs.Sections {
		ids = append(ids, s.ID)
		if s.Label == "" || s.Icon == "" || s.Keywords == "" || s.HTML == "" {
			t.Errorf("section %s is incomplete", s.ID)
		}
		all += s.HTML
	}
	if want := []string{"quickstart", "discovery", "attributes", "groups", "types", "fields", "csv", "rbac", "security"}; !slices.Equal(ids, want) {
		t.Fatalf("sections = %v, want %v", ids, want)
	}
	for _, tok := range []string{"{{copy}}", "{{prefix}}", "{{rpcPath}}", "{{mode}}", "{{count:total}}", "{{count:endpoints}}", "{{count:groups}}", "{{count:rpcsAll}}", "{{widget:discoveryRows}}", "{{icon:"} {
		if !strings.Contains(all, tok) {
			t.Errorf("docs lack the token %s", tok)
		}
	}
	for _, php := range []string{"#[", "&lt;?php", "$app", "Admin::", "Db::", "Auth::", "bootstrap.php", "PHPDoc", "UploadedFile $"} {
		if strings.Contains(all, php) {
			t.Errorf("docs still have PHP: %q", php)
		}
	}
	for _, goAPI := range []string{"//lyn:admin", "//lyn:route", "lyn.AdminGroup(", "lyn.AdminRegister(", "dev.MustNewAdmin(", "*lyn.UploadedFile", "app/boot.go"} {
		if !strings.Contains(all, goAPI) {
			t.Errorf("docs don't show %s", goAPI)
		}
	}
	if regexp.MustCompile(`\{\{(?:icon:[a-z-]+:\d+|copy|prefix|rpcPath|mode|count:[a-zA-Z]+|widget:[a-zA-Z]+)\}\}`).ReplaceAllString(all, "") != regexp.MustCompile(`\{\{[^}]*\}\}`).ReplaceAllString(all, "") {
		t.Error("docs use a token the page doesn't know")
	}

	w = httptest.NewRecorder()
	a.ServeHTTP(w, mkAdminReq(http.MethodPost, "/_lyn/admin/api/docs", map[string]any{}, true))
	if w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != "GET" {
		t.Errorf("POST api/docs = %d Allow=%q", w.Code, w.Header().Get("Allow"))
	}
}

// The pages are the shared files with only their placeholders filled in.
// What the Docs tab says about the environment admin and the Host check is what the port does.
func TestAdminDocsSecurityAdviceWorks(t *testing.T) {
	doc := string(adminDocsJSON)
	if strings.Contains(doc, "$2a$") || !strings.Contains(doc, "LYN_ADMIN_PASSWORD_HASH=&#x27;pbkdf2$sha256$") {
		t.Error("docs show a hash format auth.VerifyPassword doesn't read")
	}
	hash, err := auth.HashPassword("right-password")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(hash, "pbkdf2$sha256$") {
		t.Errorf("auth.HashPassword gives %q, not the format in the docs", hash)
	}
	for h, want := range map[string]int{
		hash: http.StatusOK,
		"$2a$12$R9h/cIPz0gi.URNNX3kh2OPST9/PgBkqquzi.Ss7KIUgO2t0jWMUW": http.StatusUnauthorized,
	} {
		a := parityAdmin(t, AdminOptions{}, nil)
		t.Setenv("LYN_ADMIN_USER", "boss")
		t.Setenv("LYN_ADMIN_PASSWORD_HASH", h)
		w := httptest.NewRecorder()
		a.ServeHTTP(w, mkAdminReq(http.MethodPost, "/_lyn/admin/api/login", map[string]any{"email": "boss", "password": "right-password"}, true))
		if w.Code != want {
			t.Errorf("sign-in with %.14s... = %d, want %d: %s", h, w.Code, want, w.Body.String())
		}
	}

	a := parityAdmin(t, AdminOptions{}, nil)
	r := mkAdminReq(http.MethodGet, "/_lyn/admin/api/schema", nil, true)
	r.Host = "admin.example.com"
	w := httptest.NewRecorder()
	a.ServeHTTP(w, r)
	const says = "does not answer to Host"
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), says) || !strings.Contains(doc, says) {
		t.Errorf("foreign Host = %d %s; the docs must quote it", w.Code, w.Body.String())
	}
}

func TestAdminPagesAreTheSharedFiles(t *testing.T) {
	app := lyn.NewApp()
	app.Config.Name = `Tea <&> "Shop"`
	a := parityAdmin(t, AdminOptions{AllowLoopbackDev: lyn.BoolPtr(true), RequireLogin: lyn.BoolPtr(false), StudioURL: "/_lyn/studio"}, app)
	if a.Title != `Tea <&> "Shop" Admin` {
		t.Fatalf("title = %q, want lyn.json's name + Admin", a.Title)
	}
	titleHTML := "Tea &lt;&amp;&gt; &#34;Shop&#34; Admin"

	w := httptest.NewRecorder()
	a.ServeHTTP(w, mkAdminReq(http.MethodGet, "/_lyn/admin", nil, false))
	want := strings.NewReplacer("__BASE_JSON__", `"/_lyn/admin"`, "__ADMIN_TITLE__", titleHTML, "__ADMIN_PREFIX__", "/_lyn/admin").Replace(adminPageFile)
	if w.Code != http.StatusOK || w.Body.String() != want {
		t.Errorf("admin page differs from ui/admin.html with its placeholders filled (%d)", w.Code)
	}

	w = httptest.NewRecorder()
	a.ServeHTTP(w, mkAdminReq(http.MethodGet, "/_lyn/admin/login", nil, false))
	login := `{"studioUrl":"/_lyn/studio","devAccounts":[]}`
	want = strings.NewReplacer("__BASE_JSON__", `"/_lyn/admin"`, "__ADMIN_TITLE__", titleHTML, "__ADMIN_PREFIX__", "/_lyn/admin", "__LOGIN_JSON__", login).Replace(adminLoginFile)
	if w.Code != http.StatusOK || w.Body.String() != want {
		t.Errorf("login page differs from ui/admin-login.html with its placeholders filled (%d)", w.Code)
	}

	g := parityAdmin(t, AdminOptions{Guard: func(*http.Request) bool { return false }}, nil)
	w = httptest.NewRecorder()
	g.ServeHTTP(w, mkAdminReq(http.MethodGet, "/_lyn/admin", nil, false))
	want = strings.NewReplacer("__BASE_JSON__", `"/_lyn/admin"`, "__ADMIN_TITLE__", "Lyn Admin",
		"__REASON__", "Your request was rejected by the configured admin guard.").Replace(adminForbiddenFile)
	if w.Code != http.StatusForbidden || w.Body.String() != want {
		t.Errorf("forbidden page differs from ui/admin-forbidden.html (%d): %s", w.Code, w.Body.String())
	}
}

func TestAdminLoginJSONIsScriptSafe(t *testing.T) {
	got := scriptJSON(map[string]any{"name": `</script><b>'&"`, "x": nil})
	if want := `{"name":"\u003C/script\u003E\u003Cb\u003E\u0027\u0026\u0022","x":null}`; got != want {
		t.Errorf("scriptJSON = %s, want %s", got, want)
	}
	if got := fillPlaceholders("__A__ __B__", map[string]string{"__A__": "__B__", "__B__": "b"}); got != "__B__ b" {
		t.Errorf("placeholders are filled in one pass: %q", got)
	}
}

func TestAdminSecurityHeadersOnEveryResponse(t *testing.T) {
	a := parityAdmin(t, AdminOptions{AllowLoopbackDev: lyn.BoolPtr(true), RequireLogin: lyn.BoolPtr(false)}, nil)
	evil := mkAdminReq(http.MethodGet, "/_lyn/admin/api/schema", nil, true)
	evil.Host = "evil.example"
	for name, r := range map[string]*http.Request{
		"page":           mkAdminReq(http.MethodGet, "/_lyn/admin", nil, false),
		"missing header": mkAdminReq(http.MethodGet, "/_lyn/admin/api/schema", nil, false),
		"unknown action": mkAdminReq(http.MethodGet, "/_lyn/admin/api/nope", nil, true),
		"bad host":       evil,
		"login 405":      mkAdminReq(http.MethodPost, "/_lyn/admin/login", nil, false),
	} {
		w := httptest.NewRecorder()
		a.ServeHTTP(w, r)
		for k, v := range map[string]string{"Cache-Control": "no-store", "X-Content-Type-Options": "nosniff", "X-Frame-Options": "DENY",
			"Content-Security-Policy": "frame-ancestors 'none'", "Cross-Origin-Resource-Policy": "same-origin", "Referrer-Policy": "no-referrer"} {
			if got := w.Header().Get(k); got != v {
				t.Errorf("%s (%d): %s = %q, want %q", name, w.Code, k, got, v)
			}
		}
		if w.Code >= 400 && strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
			if m := parityJSON(t, w); m["ok"] != false || m["error"] == nil {
				t.Errorf("%s: error body %v", name, m)
			}
		}
	}
	w := httptest.NewRecorder()
	a.ServeHTTP(w, mkAdminReq(http.MethodPost, "/_lyn/admin/login", nil, false))
	if w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != "GET, HEAD" {
		t.Errorf("POST login page = %d Allow=%q", w.Code, w.Header().Get("Allow"))
	}
}

func parityLogin(a *Admin, addr, email string) *httptest.ResponseRecorder {
	r := mkAdminReq(http.MethodPost, "/_lyn/admin/api/login", map[string]any{"email": email, "password": "wrong-password"}, true)
	r.RemoteAddr = addr + ":40000"
	w := httptest.NewRecorder()
	a.ServeHTTP(w, r)
	return w
}

func TestAdminSignInRateLimits(t *testing.T) {
	good := "right-password"
	auth := func(identity, password string, _ *http.Request) (*auth.User, bool) {
		return &auth.User{ID: identity, Email: identity, Role: "admin"}, password == good
	}
	// 10 attempts per 60 s per address
	a := parityAdmin(t, AdminOptions{Authenticate: auth}, nil)
	for i := 0; i < 10; i++ {
		if w := parityLogin(a, "10.0.0.1", fmt.Sprintf("u%d@example.com", i)); w.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: %d %s", i+1, w.Code, w.Body.String())
		}
	}
	w := parityLogin(a, "10.0.0.1", "other@example.com")
	if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") == "" {
		t.Fatalf("11th attempt from one address = %d Retry-After=%q", w.Code, w.Header().Get("Retry-After"))
	}

	// 20 attempts per 300 s per account, from addresses that haven't signed in to it
	a = parityAdmin(t, AdminOptions{Authenticate: auth}, nil)
	okReq := mkAdminReq(http.MethodPost, "/_lyn/admin/api/login", map[string]any{"email": "boss@example.com", "password": good}, true)
	okReq.RemoteAddr = "10.9.9.9:40000"
	if w := httptest.NewRecorder(); func() bool { a.ServeHTTP(w, okReq); return w.Code != http.StatusOK }() {
		t.Fatal("the owner could not sign in")
	}
	for i := 0; i < 20; i++ {
		if w := parityLogin(a, fmt.Sprintf("10.1.0.%d", i+1), "boss@example.com"); w.Code != http.StatusUnauthorized {
			t.Fatalf("account attempt %d: %d", i+1, w.Code)
		}
	}
	w = parityLogin(a, "10.1.1.1", "boss@example.com")
	if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") == "" {
		t.Fatalf("21st attempt at one account = %d Retry-After=%q", w.Code, w.Header().Get("Retry-After"))
	}
	if w := parityLogin(a, "10.1.1.1", "someone-else@example.com"); w.Code != http.StatusUnauthorized {
		t.Fatalf("another account is not held up: %d", w.Code)
	}
	// The address that signed in to the account before isn't locked out by the others
	if w := parityLogin(a, "10.9.9.9", "boss@example.com"); w.Code != http.StatusUnauthorized {
		t.Fatalf("known address = %d, want 401 (not 429)", w.Code)
	}
}

func TestAdminSignInStatuses(t *testing.T) {
	a := parityAdmin(t, AdminOptions{AllowLoopbackDev: lyn.BoolPtr(true)}, nil)
	w := httptest.NewRecorder()
	a.ServeHTTP(w, mkAdminReq(http.MethodPost, "/_lyn/admin/api/login", map[string]any{"email": "a@example.com"}, true))
	if w.Code != http.StatusUnprocessableEntity {
		t.Errorf("without a password = %d, want 422", w.Code)
	}
	w = httptest.NewRecorder()
	a.ServeHTTP(w, mkAdminReq(http.MethodPost, "/_lyn/admin/api/login", map[string]any{"email": "a@example.com", "password": "x"}, true))
	if w.Code != http.StatusBadRequest {
		t.Errorf("no backend = %d, want 400", w.Code)
	}
	w = httptest.NewRecorder()
	a.ServeHTTP(w, mkAdminReq(http.MethodPost, "/_lyn/admin/api/dev-login", map[string]any{}, true))
	if w.Code != http.StatusUnprocessableEntity {
		t.Errorf("dev-login without id = %d, want 422", w.Code)
	}
	r := mkAdminReq(http.MethodPost, "/_lyn/admin/api/dev-login", map[string]any{"id": "1"}, true)
	r.RemoteAddr = "10.0.0.5:1234"
	w = httptest.NewRecorder()
	a.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Errorf("dev-login from another machine = %d, want 403", w.Code)
	}
}

func TestAdminRbacInspectShape(t *testing.T) {
	prov := auth.NewMemoryUserProvider(&auth.User{ID: "7", Name: "Ada", Email: "ada@example.com", Role: "admin"})
	mgr := auth.NewManager(prov)
	mgr.Sessions = auth.NewSessionStore()
	a := parityAdmin(t, AdminOptions{Auth: mgr, AllowLoopbackDev: lyn.BoolPtr(true), RequireLogin: lyn.BoolPtr(false)}, nil)
	ctx := context.Background()
	role, err := a.perms().CreateRole(ctx, "Editors", "editors", "", []string{"posts.*"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.perms().CreateUserGroup(ctx, "Team", "team", "", []int64{role.ID}, []string{"7"}); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	a.ServeHTTP(w, mkAdminReq(http.MethodGet, "/_lyn/admin/api/rbac/inspect?userId=7&check=posts.edit", nil, true))
	if w.Code != http.StatusOK {
		t.Fatalf("inspect: %d %s", w.Code, w.Body.String())
	}
	m := parityJSON(t, w)
	for _, k := range []string{"ok", "user", "roles", "groups", "effectivePermissions", "check"} {
		if _, ok := m[k]; !ok {
			t.Errorf("inspect.%s missing: %v", k, m)
		}
	}
	for k := range m["user"].(map[string]any) {
		if !slices.Contains([]string{"id", "name", "email", "role"}, k) {
			t.Errorf("inspect.user has %q", k)
		}
	}
	if c := m["check"].(map[string]any); c["key"] != "posts.edit" || c["allowed"] != true {
		t.Errorf("check = %v", c)
	}

	w = httptest.NewRecorder()
	a.ServeHTTP(w, mkAdminReq(http.MethodGet, "/_lyn/admin/api/rbac", nil, true))
	m = parityJSON(t, w)
	for _, k := range []string{"ok", "dbAvailable", "permissions", "roles", "groups", "users"} {
		if _, ok := m[k]; !ok {
			t.Errorf("rbac.%s missing", k)
		}
	}
	g := m["groups"].([]any)[0].(map[string]any)
	for _, k := range []string{"id", "name", "slug", "description", "roleIds", "memberIds", "effectivePermissions"} {
		if _, ok := g[k]; !ok {
			t.Errorf("rbac.groups[].%s missing", k)
		}
	}
}
