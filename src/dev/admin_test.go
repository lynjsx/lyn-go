package dev_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
	"github.com/lynjsx/lyn-go/src/dev"
	"github.com/lynjsx/lyn-go/src/validate"
)

func localAdminReq(method, target string, body any, withHeader bool) *http.Request {
	var rBody *bytes.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rBody = bytes.NewReader(b)
	} else {
		rBody = bytes.NewReader(nil)
	}
	r := httptest.NewRequest(method, "http://127.0.0.1:8080"+target, rBody)
	r.Host = "127.0.0.1:8080"
	r.RemoteAddr = "127.0.0.1:54321"
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	if withHeader {
		r.Header.Set(dev.AdminHeader, "1")
	}
	return r
}

func assertNoEmojisOrUIGlyphs(t *testing.T, label, html string) {
	t.Helper()
	for _, r := range html {
		// Reject Unicode emoji blocks, dingbats, misc symbols (sun/moon/warn/hamburger), arrows
		if (r >= 0x1F300 && r <= 0x1FAFF) ||
			(r >= 0x2600 && r <= 0x27BF) ||
			(r >= 0x2190 && r <= 0x21FF) ||
			r == 0x2630 {
			t.Fatalf("%s contains disallowed emoji or Unicode UI glyph: U+%04X (%q)", label, r, string(r))
		}
	}
}

func TestAdminFailClosedInProduction(t *testing.T) {
	t.Setenv("APP_ENV", "production")
	t.Setenv("LYN_ADMIN_PASSWORD", "")
	t.Setenv("LYN_ADMIN_PASSWORD_HASH", "")

	app := lyn.NewApp()
	if _, err := dev.NewAdmin(t.TempDir(), app); err == nil {
		t.Fatal("expected NewAdmin to fail closed in production without auth configuration")
	}

	// Configuring Ability allows mounting in production
	a, err := dev.NewAdmin(t.TempDir(), app, dev.AdminOptions{
		Ability: "admin.access",
		Auth:    auth.NewManager(nil),
	})
	if err != nil || a == nil {
		t.Fatalf("expected NewAdmin with Ability to succeed in production, err=%v", err)
	}

	// Configuring LYN_ADMIN_PASSWORD allows mounting in production
	t.Setenv("LYN_ADMIN_PASSWORD", "super-secret-prod")
	app2 := lyn.NewApp()
	if _, err := dev.NewAdmin(t.TempDir(), app2, dev.AdminOptions{Auth: auth.NewManager(nil)}); err != nil {
		t.Fatalf("expected NewAdmin with LYN_ADMIN_PASSWORD to succeed in production, err=%v", err)
	}
}

func TestAdminAutoMountedByNewStudioAndStudioLink(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	app := lyn.NewApp()
	app.Hot = true

	studio := dev.NewStudio(t.TempDir(), app)
	defer studio.Close()
	if app.Admin == nil {
		t.Fatal("expected NewStudio to auto-mount dev loopback Admin on app.Admin")
	}

	// Studio HTML contains Admin link pill
	wStudio := httptest.NewRecorder()
	rStudio := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/_lyn/studio", nil)
	rStudio.Host = "127.0.0.1:8080"
	rStudio.RemoteAddr = "127.0.0.1:50000"
	app.ServeHTTP(wStudio, rStudio)
	if wStudio.Code != http.StatusOK || !strings.Contains(wStudio.Body.String(), `href="/_lyn/admin"`) {
		t.Fatalf("expected Studio topbar to contain Admin link, status=%d", wStudio.Code)
	}

	// /_lyn/admin serves cleanly via app.ServeHTTP
	wAdmin := httptest.NewRecorder()
	app.ServeHTTP(wAdmin, localAdminReq(http.MethodGet, "/_lyn/admin", nil, false))
	if wAdmin.Code != http.StatusOK {
		t.Fatalf("expected 200 on /_lyn/admin, got %d: %s", wAdmin.Code, wAdmin.Body.String())
	}
}

func TestAdminHTMLThemeSVGOnlyFixedDocsDockAndRbacFix(t *testing.T) {
	lyn.ResetAdmin()
	defer lyn.ResetAdmin()

	mgr := auth.NewManager(nil)
	app := lyn.NewApp()
	app.Hot = true

	a, err := dev.NewAdmin(t.TempDir(), app, dev.AdminOptions{
		Title:            "Store Console",
		Auth:             mgr,
		AllowLoopbackDev: lyn.BoolPtr(true),
		RequireLogin:     lyn.BoolPtr(false),
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Main Admin SPA HTML
	w := httptest.NewRecorder()
	a.ServeHTTP(w, localAdminReq(http.MethodGet, "/_lyn/admin", nil, false))
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	html := w.Body.String()
	assertNoEmojisOrUIGlyphs(t, "admin_ui.html", html)

	for _, want := range []string{
		"Store Console",
		"lyn_studio_theme",
		"X-Lyn-Admin",
		`class="side-main"`,
		`class="side-docs"`,
		`class="side-docs-head"`,
		`class="side-docs-list"`,
		"Tab Docs",
		"Access Control",
		"Import CSV",
		"Export CSV",
		"Download Template CSV",
		// All 9 Docs sections
		"Quickstart & Architecture",
		"Discovery & Live Inspector",
		"//lyn:admin & Go API",
		"Groups, Tabs & SVG Icons",
		"Panel Types & Return Shapes",
		"Forms, Fields & Validation",
		"CSV Import & Export",
		"Permissions & RBAC",
		"Login, Auth & Troubleshooting",
		// Parent RBAC newly-created role auto-select fix
		"if (activeRole && !rbacLoading) rbacSelectedRoleId = activeRole.id;",
		"rbacSelectedRoleId = newId;",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("expected Admin HTML to contain %q", want)
		}
	}

	// Verify security headers
	if got := w.Header().Get("X-Frame-Options"); got != "DENY" {
		t.Errorf("expected X-Frame-Options: DENY, got %q", got)
	}
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("expected Cache-Control: no-store, got %q", got)
	}
	if got := w.Header().Get("Content-Security-Policy"); !strings.Contains(got, "frame-ancestors 'none'") {
		t.Errorf("expected CSP frame-ancestors 'none', got %q", got)
	}

	// 2. Login HTML (also zero emojis/UI glyphs)
	wLogin := httptest.NewRecorder()
	a.ServeHTTP(wLogin, localAdminReq(http.MethodGet, "/_lyn/admin/login", nil, false))
	if wLogin.Code != http.StatusOK {
		t.Fatalf("expected 200 on /_lyn/admin/login, got %d", wLogin.Code)
	}
	assertNoEmojisOrUIGlyphs(t, "admin_login.html", wLogin.Body.String())

	// 3. Forbidden HTML via Guard rejection (also zero emojis/UI glyphs)
	appForb := lyn.NewApp()
	aForb, err := dev.NewAdmin(t.TempDir(), appForb, dev.AdminOptions{
		Auth:  mgr,
		Guard: func(*http.Request) bool { return false },
	})
	if err != nil {
		t.Fatal(err)
	}
	wForb := httptest.NewRecorder()
	aForb.ServeHTTP(wForb, localAdminReq(http.MethodGet, "/_lyn/admin", nil, false))
	if wForb.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d", wForb.Code)
	}
	assertNoEmojisOrUIGlyphs(t, "admin_forbidden.html", wForb.Body.String())
}

func TestAdminSecurityCSRFOriginHostHeaders(t *testing.T) {
	mgr := auth.NewManager(nil)
	app := lyn.NewApp()
	app.Hot = true
	a, err := dev.NewAdmin(t.TempDir(), app, dev.AdminOptions{
		Auth:             mgr,
		AllowLoopbackDev: lyn.BoolPtr(true),
		RequireLogin:     lyn.BoolPtr(false),
	})
	if err != nil {
		t.Fatal(err)
	}

	// Missing X-Lyn-Admin: 1 -> 403
	w := httptest.NewRecorder()
	a.ServeHTTP(w, localAdminReq(http.MethodGet, "/_lyn/admin/api/schema", nil, false))
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 without X-Lyn-Admin, got %d", w.Code)
	}

	// Cross-site Sec-Fetch-Site -> 403
	rCross := localAdminReq(http.MethodGet, "/_lyn/admin/api/schema", nil, true)
	rCross.Header.Set("Sec-Fetch-Site", "cross-site")
	w = httptest.NewRecorder()
	a.ServeHTTP(w, rCross)
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on cross-site Sec-Fetch-Site, got %d", w.Code)
	}

	// Cross-origin Origin -> 403
	rOrigin := localAdminReq(http.MethodGet, "/_lyn/admin/api/schema", nil, true)
	rOrigin.Header.Set("Origin", "https://evil.example")
	w = httptest.NewRecorder()
	a.ServeHTTP(w, rOrigin)
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on cross-origin Origin, got %d", w.Code)
	}

	// Untrusted Host -> 403
	rHost := localAdminReq(http.MethodGet, "/_lyn/admin/api/schema", nil, true)
	rHost.Host = "evil.example:8080"
	w = httptest.NewRecorder()
	a.ServeHTTP(w, rHost)
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on untrusted Host, got %d", w.Code)
	}

	// Non-loopback RemoteAddr in dev-loopback mode -> 403
	rRemote := localAdminReq(http.MethodGet, "/_lyn/admin/api/schema", nil, true)
	rRemote.RemoteAddr = "203.0.113.10:5000"
	w = httptest.NewRecorder()
	a.ServeHTTP(w, rRemote)
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for remote peer in dev-loopback mode, got %d", w.Code)
	}
}

func TestAdminDiscoveryAndInvokeIncluding422AndAdminOnlyIsolation(t *testing.T) {
	lyn.ResetAdmin()
	defer lyn.ResetAdmin()

	app := lyn.NewApp()
	app.Hot = true
	app.Routes = lyn.NewRouteTable()
	app.Server = lyn.NewServerRegistry()

	// Configure groups
	lyn.AdminGroup("Catalog", "database", 10, "Catalog & CSV")
	lyn.AdminGroup("Operations", "settings", 20, "Maintenance actions")

	// 1. Explicit //lyn:admin endpoint + CSV import endpoint + convention endpoint + hidden endpoint
	app.Routes.RegisterEndpoint(lyn.EndpointRoute{
		Name:    "ui.ListProducts",
		Method:  "GET",
		Pattern: "/api/admin/products",
		Params:  []lyn.ParamMeta{{Name: "search", Type: "string"}},
		Admin:   &lyn.AdminMeta{Group: "Catalog", Type: lyn.AdminTable, Title: "Products", Order: 10},
	})
	app.Routes.RegisterEndpoint(lyn.EndpointRoute{
		Name:    "ui.ImportCSV",
		Method:  "POST",
		Pattern: "/api/admin/products/import",
		Params:  []lyn.ParamMeta{{Name: "file", Type: "*lyn.UploadedFile"}, {Name: "dryRun", Type: "bool"}},
		Admin:   &lyn.AdminMeta{Group: "Catalog", Type: lyn.AdminImport, Title: "Import Products CSV", Columns: []string{"sku", "name"}, Order: 20},
	})
	app.Routes.RegisterEndpoint(lyn.EndpointRoute{
		Name:    "ui.AdminHealth",
		Method:  "GET",
		Pattern: "/api/admin/health",
	})
	app.Routes.RegisterEndpoint(lyn.EndpointRoute{
		Name:    "ui.HiddenAdmin",
		Method:  "GET",
		Pattern: "/api/admin/secret",
		Admin:   &lyn.AdminMeta{Hidden: true},
	})

	// 2. Public RPC
	app.Server.Register("ui.CatalogKPIs", lyn.ServerFuncMeta{
		Admin: &lyn.AdminMeta{Group: "Catalog", Type: lyn.AdminStats, Title: "Catalog KPIs", Order: 5},
		Call: func(context.Context, []json.RawMessage, map[string]json.RawMessage) (any, error) {
			return map[string]any{"total": 5}, nil
		},
	})

	// 3. Admin-only function (NOT registered on app.Server!)
	lyn.RegisterAdminFunc("ui.FlushCache", lyn.ServerFuncMeta{
		Admin: &lyn.AdminMeta{Group: "Operations", Type: lyn.AdminAction, Title: "Flush Cache", Danger: true, Confirm: "Clear all?"},
		Call: func(context.Context, []json.RawMessage, map[string]json.RawMessage) (any, error) {
			return map[string]any{"flushed": true}, nil
		},
	})

	// 4. Programmatic lyn.AdminRegister with validate.ValidationError 422
	lyn.AdminRegister("ops.create_token", func(name string) (map[string]any, error) {
		if _, err := validate.Validate(map[string]any{"name": name}, map[string]string{"name": "required|min:3"}); err != nil {
			return nil, err
		}
		return map[string]any{"token": "tok_" + name}, nil
	}, lyn.AdminMeta{
		Group: "Operations",
		Type:  lyn.AdminForm,
		Title: "Create API Token",
	}, "name")

	a, err := dev.NewAdmin(t.TempDir(), app, dev.AdminOptions{
		Auth:             auth.NewManager(nil),
		AllowLoopbackDev: lyn.BoolPtr(true),
		RequireLogin:     lyn.BoolPtr(false),
	})
	if err != nil {
		t.Fatal(err)
	}

	// Fetch schema
	w := httptest.NewRecorder()
	a.ServeHTTP(w, localAdminReq(http.MethodGet, "/_lyn/admin/api/schema", nil, true))
	if w.Code != http.StatusOK {
		t.Fatalf("schema status=%d body=%s", w.Code, w.Body.String())
	}
	var schemaResp struct {
		OK     bool `json:"ok"`
		Groups []struct {
			Name string `json:"name"`
			Icon string `json:"icon"`
		} `json:"groups"`
		Items []struct {
			ID        string `json:"id"`
			Kind      string `json:"kind"`
			Type      string `json:"type"`
			HasUpload bool   `json:"hasUpload"`
			Discovery string `json:"discovery"`
		} `json:"items"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &schemaResp); err != nil {
		t.Fatal(err)
	}
	if !schemaResp.OK {
		t.Fatal("expected ok:true")
	}

	itemByID := map[string]string{}
	foundImport := false
	for _, it := range schemaResp.Items {
		itemByID[it.ID] = it.Type
		if it.ID == "endpoint:POST:/api/admin/products/import" && it.Type == "import" && it.HasUpload {
			foundImport = true
		}
		if strings.Contains(it.ID, "/api/admin/secret") {
			t.Fatal("hidden endpoint should not appear in schema")
		}
	}
	if !foundImport {
		t.Fatalf("expected CSV import endpoint with hasUpload=true, items=%+v", schemaResp.Items)
	}
	if itemByID["endpoint:GET:/api/admin/health"] != "detail" {
		t.Errorf("expected convention-inferred detail type for /api/admin/health, got %q", itemByID["endpoint:GET:/api/admin/health"])
	}
	if itemByID["admin_rpc:ui.FlushCache"] != "action" {
		t.Errorf("expected admin_rpc:ui.FlushCache, got %+v", itemByID)
	}
	if _, exposedPublicly := app.Server.Get("ui.FlushCache"); exposedPublicly {
		t.Fatal("admin-only function must NOT be exposed on /_lyn/rpc")
	}

	// Invoke: GET -> 405
	w = httptest.NewRecorder()
	a.ServeHTTP(w, localAdminReq(http.MethodGet, "/_lyn/admin/api/invoke", nil, true))
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 on GET /api/invoke, got %d", w.Code)
	}

	// Invoke: unknown -> 404
	w = httptest.NewRecorder()
	a.ServeHTTP(w, localAdminReq(http.MethodPost, "/_lyn/admin/api/invoke", map[string]any{"id": "missing"}, true))
	if w.Code != http.StatusNotFound {
		t.Fatalf("expected 404 on unknown id, got %d", w.Code)
	}

	// Invoke: admin-only function success
	w = httptest.NewRecorder()
	a.ServeHTTP(w, localAdminReq(http.MethodPost, "/_lyn/admin/api/invoke", map[string]any{"id": "admin_rpc:ui.FlushCache"}, true))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"flushed":true`) {
		t.Fatalf("expected flushed:true, status=%d body=%s", w.Code, w.Body.String())
	}

	// Invoke: validation failure returns HTTP 422 + top-level `errors` map
	w = httptest.NewRecorder()
	a.ServeHTTP(w, localAdminReq(http.MethodPost, "/_lyn/admin/api/invoke", map[string]any{
		"id":   "registered:ops.create_token",
		"args": map[string]any{"name": "x"},
	}, true))
	if w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), `"errors"`) {
		t.Fatalf("expected 422 with errors map, status=%d body=%s", w.Code, w.Body.String())
	}

	// Invoke: valid input succeeds
	w = httptest.NewRecorder()
	a.ServeHTTP(w, localAdminReq(http.MethodPost, "/_lyn/admin/api/invoke", map[string]any{
		"id":   "registered:ops.create_token",
		"args": map[string]any{"name": "deploy"},
	}, true))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"tok_deploy"`) {
		t.Fatalf("expected tok_deploy, status=%d body=%s", w.Code, w.Body.String())
	}
}

func TestAdminBuiltInLoginDevQuickLoginAndLogout(t *testing.T) {
	t.Setenv("APP_ENV", "development")

	hash, err := auth.HashPassword("secret123")
	if err != nil {
		t.Fatal(err)
	}
	provider := auth.NewMemoryUserProvider(
		&auth.User{ID: "1", Name: "Ada Admin", Email: "ada@example.com", Role: "admin", PasswordHash: hash},
		&auth.User{ID: "2", Name: "Bob Member", Email: "bob@example.com", Role: "member", PasswordHash: hash},
	)
	mgr := auth.NewManager(provider)
	pm := auth.NewPermissionManager(mgr)
	adminRole, _ := pm.CreateRole(context.Background(), "Admin", "admin", "Full access", []string{"*"})
	_, _ = pm.SetUserRoles(context.Background(), "1", []int64{adminRole.ID})

	app := lyn.NewApp()
	app.Hot = true
	a, err := dev.NewAdmin(t.TempDir(), app, dev.AdminOptions{
		Auth:             mgr,
		Permissions:      pm,
		Ability:          "admin.access",
		AllowLoopbackDev: lyn.BoolPtr(true),
	})
	if err != nil {
		t.Fatal(err)
	}

	// Unauthenticated API -> 401
	w := httptest.NewRecorder()
	a.ServeHTTP(w, localAdminReq(http.MethodGet, "/_lyn/admin/api/schema", nil, true))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 unauthenticated, got %d", w.Code)
	}

	// Unauthenticated HTML -> serves Login UI. With an Ability configured the app said who may come in: no
	// sign-in without a password, not on localhost either.
	w = httptest.NewRecorder()
	a.ServeHTTP(w, localAdminReq(http.MethodGet, "/_lyn/admin", nil, false))
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "ada@example.com") {
		t.Fatalf("login page with an Ability = %d, must not list accounts to pick", w.Code)
	}
	w = httptest.NewRecorder()
	a.ServeHTTP(w, localAdminReq(http.MethodPost, "/_lyn/admin/api/dev-login", map[string]any{"id": "1"}, true))
	if w.Code != http.StatusForbidden || len(w.Result().Cookies()) != 0 {
		t.Fatalf("dev-login with an Ability = %d, want 403 and no session", w.Code)
	}

	// Nothing configured -> the login page offers Localhost Dev Quick Admin Sign-In for Ada (NOT Bob)
	open, err := dev.NewAdmin(t.TempDir(), app, dev.AdminOptions{
		Auth: mgr, Permissions: pm, AllowLoopbackDev: lyn.BoolPtr(true),
	})
	if err != nil {
		t.Fatal(err)
	}
	w = httptest.NewRecorder()
	open.ServeHTTP(w, localAdminReq(http.MethodGet, "/_lyn/admin", nil, false))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Localhost Dev") || !strings.Contains(w.Body.String(), "ada@example.com") {
		t.Fatalf("expected login page with dev picker for Ada, status=%d", w.Code)
	}
	if strings.Contains(w.Body.String(), "bob@example.com") {
		t.Fatal("non-admin user Bob must NOT appear in Localhost Dev Quick Admin Sign-In")
	}

	// Wrong password -> 401
	w = httptest.NewRecorder()
	a.ServeHTTP(w, localAdminReq(http.MethodPost, "/_lyn/admin/api/login", map[string]any{
		"email": "ada@example.com", "password": "wrong",
	}, true))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on wrong password, got %d", w.Code)
	}

	// Non-admin member lacking Ability -> 403
	w = httptest.NewRecorder()
	a.ServeHTTP(w, localAdminReq(http.MethodPost, "/_lyn/admin/api/login", map[string]any{
		"email": "bob@example.com", "password": "secret123",
	}, true))
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for user lacking Ability, got %d body=%s", w.Code, w.Body.String())
	}

	// Valid admin login -> 200 + session cookie grants access to schema
	w = httptest.NewRecorder()
	a.ServeHTTP(w, localAdminReq(http.MethodPost, "/_lyn/admin/api/login", map[string]any{
		"email": "ada@example.com", "password": "secret123",
	}, true))
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 on valid login, got %d body=%s", w.Code, w.Body.String())
	}
	cookies := w.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatal("expected session cookie on login")
	}

	rAuth := localAdminReq(http.MethodGet, "/_lyn/admin/api/schema", nil, true)
	for _, c := range cookies {
		rAuth.AddCookie(c)
	}
	w = httptest.NewRecorder()
	a.ServeHTTP(w, rAuth)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"loggedIn":true`) {
		t.Fatalf("expected authenticated schema 200, status=%d body=%s", w.Code, w.Body.String())
	}

	// Logout invalidates session
	rOut := localAdminReq(http.MethodPost, "/_lyn/admin/api/logout", nil, true)
	for _, c := range cookies {
		rOut.AddCookie(c)
	}
	w = httptest.NewRecorder()
	a.ServeHTTP(w, rOut)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 on logout, got %d", w.Code)
	}

	rAfter := localAdminReq(http.MethodGet, "/_lyn/admin/api/schema", nil, true)
	for _, c := range cookies {
		rAfter.AddCookie(c)
	}
	w = httptest.NewRecorder()
	a.ServeHTTP(w, rAfter)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 after logout, got %d", w.Code)
	}

	// Localhost Dev Quick Admin Sign-In works for Ada, rejects non-admin Bob
	w = httptest.NewRecorder()
	open.ServeHTTP(w, localAdminReq(http.MethodPost, "/_lyn/admin/api/dev-login", map[string]any{"id": "2"}, true))
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for dev-login of non-admin Bob, got %d", w.Code)
	}
	w = httptest.NewRecorder()
	open.ServeHTTP(w, localAdminReq(http.MethodPost, "/_lyn/admin/api/dev-login", map[string]any{"id": "1"}, true))
	if w.Code != http.StatusOK || len(w.Result().Cookies()) == 0 {
		t.Fatalf("expected 200 + cookie for dev-login of Ada, got %d body=%s", w.Code, w.Body.String())
	}

	// Dev Quick Admin Sign-In MUST be strictly disabled in production
	t.Setenv("APP_ENV", "production")
	w = httptest.NewRecorder()
	open.ServeHTTP(w, localAdminReq(http.MethodPost, "/_lyn/admin/api/dev-login", map[string]any{"id": "1"}, true))
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for dev-login in production, got %d", w.Code)
	}
}

func TestAdminRbacAPIsEndToEnd(t *testing.T) {
	rootDir := t.TempDir()
	uiDir := filepath.Join(rootDir, "ui")
	_ = os.MkdirAll(uiDir, 0o755)
	_ = os.WriteFile(filepath.Join(uiDir, "catalog.lyng"), []byte(`package ui
func CatalogPage() {
	<div permission="catalog.manage">Manage</div>
	{isAllowed("catalog.export") ? <span>Export</span> : nil}
}
`), 0o644)

	provider := auth.NewMemoryUserProvider(
		&auth.User{ID: "10", Name: "Nora Merch", Email: "nora@example.com", Role: "member"},
	)
	mgr := auth.NewManager(provider)
	pm := auth.NewPermissionManager(mgr)

	app := lyn.NewApp()
	app.Hot = true
	a, err := dev.NewAdmin(rootDir, app, dev.AdminOptions{
		Auth:             mgr,
		Permissions:      pm,
		AllowLoopbackDev: lyn.BoolPtr(true),
		RequireLogin:     lyn.BoolPtr(false),
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. GET /api/rbac discovers .lyng permission objects
	w := httptest.NewRecorder()
	a.ServeHTTP(w, localAdminReq(http.MethodGet, "/_lyn/admin/api/rbac", nil, true))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"catalog.manage"`) || !strings.Contains(w.Body.String(), `"catalog.export"`) {
		t.Fatalf("expected discovered .lyng permissions, status=%d body=%s", w.Code, w.Body.String())
	}

	// 2. POST /api/rbac/permissions saves custom permission
	w = httptest.NewRecorder()
	a.ServeHTTP(w, localAdminReq(http.MethodPost, "/_lyn/admin/api/rbac/permissions", map[string]any{
		"key": "billing.refund", "label": "Refund Orders", "category": "Billing",
	}, true))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"billing.refund"`) {
		t.Fatalf("create custom perm failed: %d %s", w.Code, w.Body.String())
	}

	// 3. POST /api/rbac/roles creates role with granular permissions
	w = httptest.NewRecorder()
	a.ServeHTTP(w, localAdminReq(http.MethodPost, "/_lyn/admin/api/rbac/roles", map[string]any{
		"name":        "Catalog Ops",
		"permissions": []string{"catalog.manage", "billing.refund"},
	}, true))
	if w.Code != http.StatusOK {
		t.Fatalf("create role failed: %d %s", w.Code, w.Body.String())
	}
	var roleResp struct {
		Role struct {
			ID int64 `json:"id"`
		} `json:"role"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &roleResp)
	if roleResp.Role.ID <= 0 {
		t.Fatalf("expected positive role ID, body=%s", w.Body.String())
	}

	// 4. POST /api/rbac/groups creates group assigning role + member Nora ("10")
	w = httptest.NewRecorder()
	a.ServeHTTP(w, localAdminReq(http.MethodPost, "/_lyn/admin/api/rbac/groups", map[string]any{
		"name":      "Merchandising",
		"roleIds":   []int64{roleResp.Role.ID},
		"memberIds": []string{"10"},
	}, true))
	if w.Code != http.StatusOK {
		t.Fatalf("create group failed: %d %s", w.Code, w.Body.String())
	}
	var grpResp struct {
		Group struct {
			ID int64 `json:"id"`
		} `json:"group"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &grpResp)

	// 5. GET /api/rbac/inspect evaluates live permissions for Nora ("10")
	w = httptest.NewRecorder()
	a.ServeHTTP(w, localAdminReq(http.MethodGet, "/_lyn/admin/api/rbac/inspect?userId=10&check=catalog.manage", nil, true))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"allowed":true`) {
		t.Fatalf("expected inspect allowed=true, status=%d body=%s", w.Code, w.Body.String())
	}

	w = httptest.NewRecorder()
	a.ServeHTTP(w, localAdminReq(http.MethodGet, "/_lyn/admin/api/rbac/inspect?userId=10&check=catalog.export", nil, true))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"allowed":false`) {
		t.Fatalf("expected inspect allowed=false, status=%d body=%s", w.Code, w.Body.String())
	}

	// 6. DELETE group, role, custom permission
	w = httptest.NewRecorder()
	a.ServeHTTP(w, localAdminReq(http.MethodDelete, "/_lyn/admin/api/rbac/groups", map[string]any{"id": grpResp.Group.ID}, true))
	if w.Code != http.StatusOK {
		t.Fatalf("delete group failed: %d %s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	a.ServeHTTP(w, localAdminReq(http.MethodDelete, "/_lyn/admin/api/rbac/roles", map[string]any{"id": roleResp.Role.ID}, true))
	if w.Code != http.StatusOK {
		t.Fatalf("delete role failed: %d %s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	a.ServeHTTP(w, localAdminReq(http.MethodDelete, "/_lyn/admin/api/rbac/permissions", map[string]any{"key": "billing.refund"}, true))
	if w.Code != http.StatusOK {
		t.Fatalf("delete custom perm failed: %d %s", w.Code, w.Body.String())
	}
}

func TestAdminEnvCredentialsCustomAuthAndRateLimit(t *testing.T) {
	// 1. Env credentials login
	t.Setenv("LYN_ADMIN_EMAIL", "ops@example.com")
	t.Setenv("LYN_ADMIN_PASSWORD", "env-secret-42")
	app1 := lyn.NewApp()
	a1, err := dev.NewAdmin(t.TempDir(), app1, dev.AdminOptions{
		Auth: auth.NewManager(nil),
	})
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	a1.ServeHTTP(w, localAdminReq(http.MethodPost, "/_lyn/admin/api/login", map[string]any{
		"email": "ops@example.com", "password": "env-secret-42",
	}, true))
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 for env credentials, got %d %s", w.Code, w.Body.String())
	}

	// 2. Custom Authenticate + Rate limiting (10 attempts/60s -> 11th returns 429)
	t.Setenv("LYN_ADMIN_EMAIL", "")
	t.Setenv("LYN_ADMIN_PASSWORD", "")
	app2 := lyn.NewApp()
	a2, err := dev.NewAdmin(t.TempDir(), app2, dev.AdminOptions{
		Auth: auth.NewManager(nil),
		Authenticate: func(id, pw string, _ *http.Request) (*auth.User, bool) {
			if id == "root" && pw == "custom-ok" {
				return &auth.User{ID: "root", Name: "Root", Role: "admin"}, true
			}
			return nil, false
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	w = httptest.NewRecorder()
	a2.ServeHTTP(w, localAdminReq(http.MethodPost, "/_lyn/admin/api/login", map[string]any{
		"username": "root", "password": "custom-ok",
	}, true))
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 for custom Authenticate, got %d", w.Code)
	}

	got429 := false
	for i := 0; i < 12; i++ {
		wr := httptest.NewRecorder()
		a2.ServeHTTP(wr, localAdminReq(http.MethodPost, "/_lyn/admin/api/login", map[string]any{
			"username": "root", "password": "bad",
		}, true))
		if wr.Code == http.StatusTooManyRequests {
			got429 = true
			break
		}
	}
	if !got429 {
		t.Fatal("expected HTTP 429 rate-limit response after repeated failed admin logins")
	}
}
