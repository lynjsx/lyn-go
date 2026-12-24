package lyn_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/lyn"
)

type stubPermEval struct {
	perms []string
}

func (s stubPermEval) IsAllowed(_ context.Context, key string) bool {
	return lyn.MatchPermissionList(s.perms, key)
}

func (s stubPermEval) EffectivePermissions(_ context.Context) []string {
	return s.perms
}

func (s stubPermEval) IsActive() bool {
	return true
}

func TestRenderPageHydratesLynPermissionsMeta(t *testing.T) {
	lyn.SetPermissionEvaluator(stubPermEval{perms: []string{"catalog.*", "orders.view"}})
	defer lyn.SetPermissionEvaluator(nil)

	app := lyn.NewApp()
	app.Routes, app.Components = lyn.NewRouteTable(), lyn.NewComponentRegistry()
	app.Components.Register("Demo", `def(()=>__pe.go.is_allowed("orders.view"))`, "")
	app.Routes.RegisterPage(lyn.PageRoute{
		Pattern: "/perm-demo",
		Render: func(rc *lyn.RenderContext, _ map[string]string) lyn.Node {
			rc.BeginIsland("Demo")
			if rc.IsAllowed("catalog.manage") {
				return lyn.Element("div", nil, lyn.Text("Allowed"))
			}
			return lyn.Element("div", nil, lyn.Text("Denied"))
		},
	})

	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/perm-demo", nil)
	app.ServeHTTP(w, r)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	body := w.Body.String()
	if !strings.Contains(body, "Allowed") {
		t.Fatalf("expected Allowed content in SSR HTML, got:\n%s", body)
	}
	if !strings.Contains(body, `<meta name="lyn-permissions"`) || !strings.Contains(body, `catalog.*`) {
		t.Fatalf("expected <meta name=\"lyn-permissions\"> hydration tag in rendered HTML, got:\n%s", body)
	}
}

func TestRenderPageHydratesEmptyPermissionsSliceWhenNil(t *testing.T) {
	lyn.SetPermissionEvaluator(stubPermEval{perms: nil})
	defer lyn.SetPermissionEvaluator(nil)

	app := lyn.NewApp()
	app.Routes, app.Components = lyn.NewRouteTable(), lyn.NewComponentRegistry()
	app.Components.Register("Demo", `def(()=>__pe.go.is_allowed("orders.view"))`, "")
	app.Routes.RegisterPage(lyn.PageRoute{
		Pattern: "/perm-empty",
		Render: func(rc *lyn.RenderContext, _ map[string]string) lyn.Node {
			rc.BeginIsland("Demo")
			return lyn.Element("div", nil, lyn.Text("Empty"))
		},
	})

	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/perm-empty", nil)
	app.ServeHTTP(w, r)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), `<meta name="lyn-permissions" content="[]">`) {
		t.Fatalf("expected empty JSON array in meta tag, got:\n%s", w.Body.String())
	}
}

// The visitor's permissions are looked up only for browser code that asks for them.
func TestPageThatAsksForNoPermission(t *testing.T) {
	looked := 0
	lyn.SetPermissionEvaluator(countedPermEval{&looked})
	defer lyn.SetPermissionEvaluator(nil)
	app := lyn.NewApp()
	app.Routes, app.Components = lyn.NewRouteTable(), lyn.NewComponentRegistry()
	app.Components.Register("Counter", "def(()=>1)", "")
	app.Routes.RegisterPage(lyn.PageRoute{Pattern: "/counter", Render: func(rc *lyn.RenderContext, _ map[string]string) lyn.Node {
		rc.BeginIsland("Counter")
		return lyn.Element("div", nil)
	}})
	w := httptest.NewRecorder()
	app.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/counter", nil))
	if w.Code != http.StatusOK || looked != 0 || strings.Contains(w.Body.String(), "lyn-permissions") {
		t.Errorf("%d, looked %d times:\n%s", w.Code, looked, w.Body)
	}
}

type countedPermEval struct{ looked *int }

func (e countedPermEval) IsAllowed(context.Context, string) bool { *e.looked++; return true }
func (e countedPermEval) EffectivePermissions(context.Context) []string {
	*e.looked++
	return nil
}
func (e countedPermEval) IsActive() bool { *e.looked++; return true }

func TestPermissionsHooksAndHelpers(t *testing.T) {
	// With nil evaluator.
	lyn.SetPermissionEvaluator(nil)
	if lyn.IsAllowed("orders.view") {
		t.Fatal("expected IsAllowed false when evaluator is nil")
	}
	if lyn.IsAllowedContext(context.Background(), "orders.view") {
		t.Fatal("expected IsAllowedContext false when evaluator is nil")
	}
	if got := lyn.EffectivePermissions(context.Background()); got != nil {
		t.Fatalf("expected nil EffectivePermissions when evaluator is nil, got %v", got)
	}
	if lyn.PermissionsActive() {
		t.Fatal("expected PermissionsActive false when evaluator is nil")
	}

	// With active evaluator.
	lyn.SetPermissionEvaluator(stubPermEval{perms: []string{"billing:read"}})
	defer lyn.SetPermissionEvaluator(nil)
	if !lyn.IsAllowed("billing:read") {
		t.Fatal("expected IsAllowed true with active evaluator")
	}

	// RegisterPermission / RegisteredPermissions / ResetRegisteredPermissions.
	lyn.ResetRegisteredPermissions()
	defer lyn.ResetRegisteredPermissions()
	lyn.RegisterPermission(lyn.PermissionMeta{Key: "   "}) // ignored
	lyn.RegisterPermission(lyn.PermissionMeta{Key: "  Catalog.Edit ", Label: "Edit Catalog", Enforce: true})
	reg := lyn.RegisteredPermissions()
	if len(reg) != 1 || reg[0].Key != "catalog.edit" || reg[0].Label != "Edit Catalog" {
		t.Fatalf("unexpected registered permissions: %+v", reg)
	}
	// Mutating returned slice does not mutate global state.
	reg[0].Key = "mutated"
	if lyn.RegisteredPermissions()[0].Key != "catalog.edit" {
		t.Fatal("RegisteredPermissions must return a copy")
	}
	lyn.ResetRegisteredPermissions()
	if len(lyn.RegisteredPermissions()) != 0 {
		t.Fatal("expected empty after reset")
	}

	// MatchPermission edge cases.
	if lyn.MatchPermission("", "orders.view") {
		t.Fatal("empty grant should not match")
	}
	if lyn.MatchPermission("orders.view", "  | , ") {
		t.Fatal("empty needed should not match")
	}
	if !lyn.MatchPermission("*", "anything.here") {
		t.Fatal("wildcard * should match")
	}
	if !lyn.MatchPermission("billing:*", "billing:refund") {
		t.Fatal("colon wildcard should match")
	}
	if lyn.MatchPermission("billing:*", "orders:refund") {
		t.Fatal("colon wildcard should not match other prefix")
	}
	if !lyn.MatchPermission("orders.view", "billing.edit|orders.view") {
		t.Fatal("OR branch should match")
	}
	if lyn.MatchPermission("orders.view", "orders.delete") {
		t.Fatal("mismatched permission should not match")
	}

	// MatchPermissionList edge cases.
	if lyn.MatchPermissionList(nil, "orders.view") {
		t.Fatal("empty grants should not match")
	}
	if lyn.MatchPermissionList([]string{"orders.view"}, "") {
		t.Fatal("empty expr should not match")
	}
	if lyn.MatchPermissionList([]string{"orders.view"}, "billing.edit") {
		t.Fatal("unmatched list should return false")
	}

	// NormalizePermissionList.
	norm := lyn.NormalizePermissionList([]string{" Orders.View ", "", "billing.edit", "orders.view", "ADMIN.*"})
	want := []string{"admin.*", "billing.edit", "orders.view"}
	if len(norm) != len(want) {
		t.Fatalf("expected %v, got %v", want, norm)
	}
	for i := range want {
		if norm[i] != want[i] {
			t.Fatalf("index %d: expected %q, got %q", i, want[i], norm[i])
		}
	}
}

func TestEnforcePermissionsAndPageEnforcement(t *testing.T) {
	defer lyn.SetPermissionEnforcer(nil)

	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/admin-page", nil)

	// Empty list or non-enforced permissions pass without an enforcer.
	if err := lyn.EnforcePermissions(w, r, "Test", nil); err != nil {
		t.Fatalf("expected nil for empty perms, got %v", err)
	}
	if err := lyn.EnforcePermissions(w, r, "Test", []lyn.PermissionMeta{
		{Key: "ui.only", Enforce: false},
		{Key: "   ", Enforce: true},
	}); err != nil {
		t.Fatalf("expected nil for non-enforced/blank perms, got %v", err)
	}

	// Enforced permission with nil enforcer fails closed with 401.
	lyn.SetPermissionEnforcer(nil)
	err := lyn.EnforcePermissions(w, r, "Test", []lyn.PermissionMeta{{Key: "orders.read", Enforce: true}})
	if err == nil {
		t.Fatal("expected 401 error when no permission enforcer is installed")
	}

	// App page route permission enforcement: 401 + Auth.Redirect -> 302 redirect.
	app := lyn.NewApp()
	app.Routes = lyn.NewRouteTable()
	app.Routes.RegisterPage(lyn.PageRoute{
		Pattern:   "/secure-redirect",
		Component: "SecureRedirect",
		Auth:      &lyn.AuthMeta{Redirect: "/login"},
		Permissions: []lyn.PermissionMeta{
			{Key: "dashboard.view", Enforce: true},
		},
		Render: func(rc *lyn.RenderContext, _ map[string]string) lyn.Node {
			return lyn.Element("div", nil, lyn.Text("Secret"))
		},
	})
	app.Routes.RegisterPage(lyn.PageRoute{
		Pattern:   "/secure-page",
		Component: "SecurePage",
		Permissions: []lyn.PermissionMeta{
			{Key: "dashboard.view", Enforce: true},
		},
		Render: func(rc *lyn.RenderContext, _ map[string]string) lyn.Node {
			return lyn.Element("div", nil, lyn.Text("Secret"))
		},
	})

	// 1) Unauthorized + redirect
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/secure-redirect", nil))
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/login" {
		t.Fatalf("expected 302 redirect to /login, got %d loc=%q", rec.Code, rec.Header().Get("Location"))
	}

	// 2) Forbidden with Accept: text/html -> HTML error page
	lyn.SetPermissionEnforcer(stubPermEnforcer{err: lyn.NewRpcError("Forbidden", http.StatusForbidden)})
	recHTML := httptest.NewRecorder()
	reqHTML := httptest.NewRequest(http.MethodGet, "/secure-page", nil)
	reqHTML.Header.Set("Accept", "text/html")
	app.ServeHTTP(recHTML, reqHTML)
	if recHTML.Code != http.StatusForbidden || !strings.Contains(recHTML.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("expected 403 HTML error, got %d ct=%q", recHTML.Code, recHTML.Header().Get("Content-Type"))
	}

	// 3) Forbidden with Accept: application/json -> JSON error response
	recJSON := httptest.NewRecorder()
	reqJSON := httptest.NewRequest(http.MethodGet, "/secure-page", nil)
	reqJSON.Header.Set("Accept", "application/json")
	app.ServeHTTP(recJSON, reqJSON)
	if recJSON.Code != http.StatusForbidden || !strings.Contains(recJSON.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("expected 403 JSON error, got %d ct=%q", recJSON.Code, recJSON.Header().Get("Content-Type"))
	}
}
