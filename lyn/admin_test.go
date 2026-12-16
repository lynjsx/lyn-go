package lyn_test

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/lyn"
)

func TestAdminTypesAndAutoLoad(t *testing.T) {
	for _, typ := range lyn.AdminTypes {
		if !lyn.ValidAdminType(typ) {
			t.Errorf("expected %q to be valid", typ)
		}
		if !lyn.ValidAdminType("  " + strings.ToUpper(typ) + "  ") {
			t.Errorf("expected trimmed/upper %q to be valid", typ)
		}
	}
	for _, bad := range []string{"", "   ", "grid", "unknown"} {
		if lyn.ValidAdminType(bad) {
			t.Errorf("expected %q to be invalid", bad)
		}
	}

	autoTrue := []string{lyn.AdminTable, lyn.AdminStats, lyn.AdminLog, lyn.AdminDetail, lyn.AdminChart, " TABLE "}
	for _, typ := range autoTrue {
		if !lyn.AdminDefaultAutoLoad(typ) {
			t.Errorf("expected AdminDefaultAutoLoad(%q) == true", typ)
		}
	}
	autoFalse := []string{lyn.AdminForm, lyn.AdminAction, lyn.AdminImport, lyn.AdminCustom, "", "other"}
	for _, typ := range autoFalse {
		if lyn.AdminDefaultAutoLoad(typ) {
			t.Errorf("expected AdminDefaultAutoLoad(%q) == false", typ)
		}
	}
}

func TestAdminMetaNormalize(t *testing.T) {
	// Defaults applied when empty/zero.
	m, err := (lyn.AdminMeta{}).Normalize()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if m.Group != "General" || m.Type != lyn.AdminAction || m.Order != 100 {
		t.Fatalf("unexpected defaults: %+v", m)
	}

	// Explicit values normalized.
	m, err = (lyn.AdminMeta{
		Group:      "  Billing  ",
		Type:       "  STATS ",
		Order:      10,
		AutoLoad:   lyn.BoolPtr(true),
		GroupOrder: lyn.IntPtr(5),
	}).Normalize()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if m.Group != "Billing" || m.Type != lyn.AdminStats || m.Order != 10 {
		t.Fatalf("unexpected normalized meta: %+v", m)
	}
	if m.AutoLoad == nil || !*m.AutoLoad || m.GroupOrder == nil || *m.GroupOrder != 5 {
		t.Fatalf("expected BoolPtr/IntPtr preserved: %+v", m)
	}

	// Invalid type rejected.
	if _, err := (lyn.AdminMeta{Type: "bogus"}).Normalize(); err == nil {
		t.Fatal("expected error for invalid admin type")
	}
}

func TestAdminGroupRegistry(t *testing.T) {
	lyn.ResetAdmin()
	defer lyn.ResetAdmin()

	lyn.AdminGroup("Users", "users", 10, "User management")
	lyn.RegisterAdminGroup(lyn.AdminGroupConfig{Name: "  Billing  ", Icon: "dollar"}) // default order 100

	groups := lyn.AdminGroups()
	if len(groups) != 2 {
		t.Fatalf("expected 2 groups, got %d", len(groups))
	}
	if groups["users"].Order != 10 || groups["users"].Icon != "users" || groups["users"].Description != "User management" {
		t.Fatalf("unexpected users group: %+v", groups["users"])
	}
	if groups["billing"].Name != "Billing" || groups["billing"].Order != 100 {
		t.Fatalf("unexpected billing group: %+v", groups["billing"])
	}

	// Mutating returned copy does not mutate registry.
	groups["users"] = lyn.AdminGroupConfig{Name: "mutated"}
	if lyn.AdminGroups()["users"].Name != "Users" {
		t.Fatal("AdminGroups must return a copy")
	}

	// Empty name panics.
	assertPanics(t, func() { lyn.AdminGroup("   ", "", 0, "") })
}

func TestAdminRegisterAndFuncs(t *testing.T) {
	lyn.ResetAdmin()
	defer lyn.ResetAdmin()

	h1 := func(ctx context.Context, args map[string]any) (any, error) { return "v1", nil }
	h2 := func(ctx context.Context, args map[string]any) (any, error) { return "v2", nil }

	lyn.AdminRegister("ops.ping", h1, lyn.AdminMeta{Group: "Ops", Type: lyn.AdminStats}, "host")
	lyn.AdminRegister("ops.flush", h1, lyn.AdminMeta{Group: "Ops", Type: lyn.AdminAction})
	// Re-registering same ID updates in place without duplicating order.
	lyn.AdminRegister("ops.ping", h2, lyn.AdminMeta{Group: "Ops", Type: lyn.AdminDetail, Order: 5}, "target")

	items := lyn.AdminRegistered()
	if len(items) != 2 {
		t.Fatalf("expected 2 items, got %d", len(items))
	}
	if items[0].ID != "ops.ping" || items[0].Meta.Type != lyn.AdminDetail || items[0].Meta.Order != 5 {
		t.Fatalf("unexpected first item: %+v", items[0])
	}
	if len(items[0].ParamNames) != 1 || items[0].ParamNames[0] != "target" {
		t.Fatalf("unexpected param names: %+v", items[0].ParamNames)
	}
	if items[1].ID != "ops.flush" {
		t.Fatalf("unexpected second item: %+v", items[1])
	}

	// Validation panics.
	assertPanics(t, func() { lyn.AdminRegister("  ", h1, lyn.AdminMeta{}) })
	assertPanics(t, func() { lyn.AdminRegister("ops.nil", nil, lyn.AdminMeta{}) })
	assertPanics(t, func() { lyn.AdminRegister("ops.badtype", h1, lyn.AdminMeta{Type: "nope"}) })

	// Admin-only compiled functions registry.
	lyn.RegisterAdminFunc("admin.ResetCache", lyn.ServerFuncMeta{
		Admin: &lyn.AdminMeta{Group: "Ops", Type: lyn.AdminAction},
	})
	lyn.RegisterAdminFunc("admin.Export", lyn.ServerFuncMeta{
		Admin: &lyn.AdminMeta{Group: "Ops", Type: lyn.AdminTable},
	})
	// Overwrite existing entry keeps order intact.
	lyn.RegisterAdminFunc("admin.ResetCache", lyn.ServerFuncMeta{
		Admin: &lyn.AdminMeta{Group: "Ops", Type: lyn.AdminStats},
	})

	fn, ok := lyn.GetAdminFunc("admin.ResetCache")
	if !ok || fn.Admin == nil || fn.Admin.Type != lyn.AdminStats {
		t.Fatalf("unexpected GetAdminFunc result: ok=%v fn=%+v", ok, fn)
	}
	if _, ok := lyn.GetAdminFunc("admin.Missing"); ok {
		t.Fatal("expected missing admin func to return ok=false")
	}
	all := lyn.AllAdminFuncs()
	if len(all) != 2 || all[0].Name != "admin.ResetCache" || all[1].Name != "admin.Export" {
		t.Fatalf("unexpected AllAdminFuncs: %+v", all)
	}

	// Reset clears everything.
	lyn.ResetAdmin()
	if len(lyn.AdminRegistered()) != 0 || len(lyn.AllAdminFuncs()) != 0 || len(lyn.AdminGroups()) != 0 {
		t.Fatal("expected ResetAdmin to clear all registries")
	}
}

func TestAppAdminRouting(t *testing.T) {
	var hitPath string
	adminHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hitPath = r.URL.Path
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("admin:" + r.URL.Path))
	})

	// Default prefix `/_lyn/admin`.
	app := lyn.NewApp()
	app.Routes = lyn.NewRouteTable()
	app.Admin = adminHandler

	for _, p := range []string{"/_lyn/admin", "/_lyn/admin/api/schema"} {
		hitPath = ""
		w := httptest.NewRecorder()
		app.ServeHTTP(w, httptest.NewRequest(http.MethodGet, p, nil))
		if w.Code != http.StatusOK || hitPath != p {
			t.Fatalf("path %s: code=%d hitPath=%q", p, w.Code, hitPath)
		}
	}

	// Custom prefix.
	app.AdminPrefix = "/ops/panel"
	hitPath = ""
	w := httptest.NewRecorder()
	app.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/ops/panel/users", nil))
	if w.Code != http.StatusOK || hitPath != "/ops/panel/users" {
		t.Fatalf("custom prefix: code=%d hitPath=%q", w.Code, hitPath)
	}
}

func TestFormValueFromContext(t *testing.T) {
	// Nil context and context without request.
	if v, ok := lyn.FormValueFromContext(nil, "a"); ok || v != "" {
		t.Fatalf("expected empty on nil ctx, got (%q, %v)", v, ok)
	}
	if v, ok := lyn.FormValueFromContext(context.Background(), "a"); ok || v != "" {
		t.Fatalf("expected empty on ctx without request, got (%q, %v)", v, ok)
	}

	// Standard r.Form lookup.
	formReq := httptest.NewRequest(http.MethodPost, "/form", nil)
	formReq.Form = url.Values{"name": {"alice"}}
	ctx := lyn.WithHTTP(context.Background(), nil, formReq)
	if v, ok := lyn.FormValueFromContext(ctx, "name"); !ok || v != "alice" {
		t.Fatalf("expected alice from r.Form, got (%q, %v)", v, ok)
	}
	if v, ok := lyn.FormValueFromContext(ctx, "missing"); ok || v != "" {
		t.Fatalf("expected missing key false, got (%q, %v)", v, ok)
	}

	// Multipart endpoint with lazyUploads triggers lazy parsing via FormValueFromContext.
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	if err := mw.WriteField("title", "Quarterly Report"); err != nil {
		t.Fatal(err)
	}
	fw, err := mw.CreateFormFile("file", "report.csv")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write([]byte("a,b\n1,2\n"))
	_ = mw.Close()

	var gotTitle string
	var gotTitleOK bool
	var gotMissing bool
	ep := &lyn.EndpointRoute{
		Method:  http.MethodPost,
		Pattern: "/api/upload-meta",
		Name:    "UploadMeta",
		Handle: func(ctx context.Context, _ map[string]string, _ url.Values, _ []byte) (any, error) {
			gotTitle, gotTitleOK = lyn.FormValueFromContext(ctx, "title")
			_, gotMissing = lyn.FormValueFromContext(ctx, "absent")
			return map[string]any{"title": gotTitle}, nil
		},
	}

	req := httptest.NewRequest(http.MethodPost, "/api/upload-meta", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	lyn.ServeEndpoint(rec, req, ep, nil, nil, false)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if !gotTitleOK || gotTitle != "Quarterly Report" {
		t.Fatalf("expected multipart field 'Quarterly Report', got (%q, %v)", gotTitle, gotTitleOK)
	}
	if gotMissing {
		t.Fatal("expected absent field to return ok=false")
	}
}

func TestPageStubs(t *testing.T) {
	// Exercise no-op package-level stubs used by .lyng files before compiler rewriting.
	lyn.PageTitle("Hello")
	lyn.PageHead("<meta name=\"x\" content=\"1\">")
	lyn.PageStatus(http.StatusCreated)
}

func TestRPCAndEndpointPermissionEnforcement(t *testing.T) {
	defer lyn.SetPermissionEnforcer(nil)

	// Deny enforcer.
	lyn.SetPermissionEnforcer(stubPermEnforcer{
		err: lyn.NewRpcError("Forbidden: missing permission", http.StatusForbidden),
	})

	// Endpoint permission enforcement.
	ep := &lyn.EndpointRoute{
		Method:  http.MethodGet,
		Pattern: "/api/secret",
		Name:    "GetSecret",
		Permissions: []lyn.PermissionMeta{
			{Key: "secrets.read", Enforce: true},
		},
		Handle: func(ctx context.Context, _ map[string]string, _ url.Values, _ []byte) (any, error) {
			return map[string]any{"ok": true}, nil
		},
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/api/secret", nil)
	lyn.ServeEndpoint(w, r, ep, nil, nil, false)
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 from endpoint permission enforcer, got %d: %s", w.Code, w.Body.String())
	}

	// RPC permission enforcement.
	reg := lyn.NewServerRegistry()
	reg.Register("SecretFn", lyn.ServerFuncMeta{
		Name: "SecretFn",
		Permissions: []lyn.PermissionMeta{
			{Key: "secrets.exec", Enforce: true},
		},
		Call: func(ctx context.Context, pos []json.RawMessage, named map[string]json.RawMessage) (any, error) {
			return "ok", nil
		},
	})
	payload, _ := json.Marshal(map[string]any{"fn": "SecretFn", "args": []any{}})
	rpcReq := httptest.NewRequest(http.MethodPost, "/_lyn/rpc", bytes.NewReader(payload))
	rpcReq.Header.Set("Content-Type", "application/json")
	rpcW := httptest.NewRecorder()
	reg.HandleHTTP(rpcW, rpcReq)
	if rpcW.Code != http.StatusForbidden {
		t.Fatalf("expected 403 from RPC permission enforcer, got %d: %s", rpcW.Code, rpcW.Body.String())
	}
}

type stubPermEnforcer struct {
	err error
}

func (s stubPermEnforcer) EnforcePermissions(_ http.ResponseWriter, _ *http.Request, _ string, _ []lyn.PermissionMeta) error {
	return s.err
}

func assertPanics(t *testing.T, fn func()) {
	t.Helper()
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("expected panic, but did not panic")
		}
	}()
	fn()
}
