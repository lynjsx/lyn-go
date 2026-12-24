package dev

import (
	"bytes"
	"context"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
	"github.com/lynjsx/lyn-go/src/cache"
	"github.com/lynjsx/lyn-go/src/db"
)

// openConsole is an Admin Console that asks for no sign-in on this machine.
func openConsole(t *testing.T, o AdminOptions, app *lyn.App) *Admin {
	t.Helper()
	lyn.ResetAdmin()
	t.Cleanup(lyn.ResetAdmin)
	o.AllowLoopbackDev, o.RequireLogin = lyn.BoolPtr(true), lyn.BoolPtr(false)
	return parityAdmin(t, o, app)
}

func adminCall(t *testing.T, a *Admin, method, action string, body any) (int, map[string]any, *httptest.ResponseRecorder) {
	t.Helper()
	w := httptest.NewRecorder()
	a.ServeHTTP(w, mkAdminReq(method, "/_lyn/admin/api/"+action, body, true))
	checkShape(t, action, w, nil)
	return w.Code, parityJSON(t, w), w
}

func invoke(t *testing.T, a *Admin, id string, args map[string]any) (int, map[string]any) {
	t.Helper()
	code, m, _ := adminCall(t, a, http.MethodPost, "invoke", map[string]any{"id": id, "args": args})
	return code, m
}

// The keys the shared page reads are all there, with the kinds it expects: text is never null, maps are maps.
func TestAdminSchemaOfEveryKindOfItem(t *testing.T) {
	app := lyn.NewApp()
	app.Routes = lyn.NewRouteTable()
	app.Server = lyn.NewServerRegistry()
	app.Routes.RegisterEndpoint(lyn.EndpointRoute{Name: "api.Orders", Method: http.MethodGet, Pattern: "/api/admin/orders/{shop}", Params: []lyn.ParamMeta{{Name: "shop", Type: "string"}, {Name: "q", Type: "string"}},
		Admin: &lyn.AdminMeta{Group: "Orders", Type: lyn.AdminTable}})
	app.Server.Register("api.Refund", lyn.ServerFuncMeta{Params: []lyn.ParamMeta{{Name: "id", Type: "int"}}, Admin: &lyn.AdminMeta{Group: "Orders", Type: lyn.AdminAction}})
	a := openConsole(t, AdminOptions{}, app)
	lyn.AdminRegister("cache.clear", func(ctx context.Context, name string, times int) (string, error) { return name, nil }, lyn.AdminMeta{Group: "Orders"}, "name", "times")
	lyn.AdminRegister("grouped", func() string { return "" }, lyn.AdminMeta{Group: "Ops", GroupOrder: intPtr(5), Order: 7})
	lyn.AdminRegister("grouped.first", func() string { return "" }, lyn.AdminMeta{Group: "ops", GroupOrder: intPtr(2), Order: 8})
	for _, g := range []string{"日本語", "Отчёты", "General"} {
		lyn.AdminRegister("in."+g, func() string { return "" }, lyn.AdminMeta{Group: g})
	}
	lyn.AdminGroup("ORDERS", "cart", 3, "What was sold")

	code, m, w := adminCall(t, a, http.MethodGet, "schema", nil)
	if code != http.StatusOK {
		t.Fatalf("schema = %d %s", code, w.Body.String())
	}
	kinds := map[string]string{"endpoint:GET:/api/admin/orders/{shop}": "endpoint", "rpc:api.Refund": "rpc", "registered:cache.clear": "admin_rpc", "registered:grouped": "admin_rpc"}
	sources := map[string]string{"shop": "path", "q": "query", "id": "arg", "name": "arg", "times": "arg"}
	slugOf := map[string]string{}
	seen := 0
	for _, x := range m["items"].([]any) {
		it := x.(map[string]any)
		id := it["id"].(string)
		slugOf[it["group"].(string)] = it["groupSlug"].(string)
		for _, k := range []string{"group", "groupSlug", "type", "title", "description", "icon", "method", "fn", "source", "submitLabel", "discovery"} {
			if _, ok := it[k].(string); !ok {
				t.Errorf("%s: %s = %v, not text", id, k, it[k])
			}
		}
		for _, k := range []string{"placeholders", "params", "columns", "attributes"} {
			if _, ok := it[k].([]any); !ok {
				t.Errorf("%s: %s = %v, not a list", id, k, it[k])
			}
		}
		if want := kinds[id]; want != "" {
			seen++
			if it["kind"] != want {
				t.Errorf("%s: kind %v, want %s", id, it["kind"], want)
			}
		}
		for _, y := range it["params"].([]any) {
			p := y.(map[string]any)
			for _, k := range []string{"name", "label", "valueType", "input", "source", "placeholder", "help"} {
				if _, ok := p[k].(string); !ok {
					t.Errorf("%s: parameter %v: %s = %v, not text", id, p["name"], k, p[k])
				}
			}
			if want := sources[p["name"].(string)]; p["source"] != want {
				t.Errorf("%s: parameter %v comes from %v, want %s", id, p["name"], p["source"], want)
			}
			if _, ok := p["options"].([]any); !ok {
				t.Errorf("%s: parameter %v: options %v", id, p["name"], p["options"])
			}
		}
	}
	if seen != len(kinds) {
		t.Errorf("%d of %d items in %s", seen, len(kinds), w.Body.String())
	}

	// Groups: with the registered name, order and icon, counts per type as a map, and a slug of their own
	slugs := map[string]string{}
	for _, x := range m["groups"].([]any) {
		g := x.(map[string]any)
		name, slug := g["name"].(string), g["slug"].(string)
		if other, taken := slugs[slug]; taken {
			t.Errorf("the groups %s and %s have the slug %s", other, name, slug)
		}
		slugs[slug] = name
		if types, ok := g["types"].(map[string]any); !ok || len(types) == 0 {
			t.Errorf("types of %s: %v", name, g["types"])
		}
		switch name {
		case "ORDERS":
			if types := g["types"].(map[string]any); g["icon"] != "cart" || g["order"] != 3.0 || g["description"] != "What was sold" || g["count"] != 3.0 || types["table"] != 1.0 || types["action"] != 2.0 {
				t.Errorf("ORDERS = %v", g)
			}
		case "Ops":
			if g["icon"] != "" || g["description"] != "" || g["order"] != 2.0 || g["count"] != 2.0 {
				t.Errorf("Ops = %v", g)
			}
		}
		if s, ok := slugOf[name]; ok && s != slug {
			t.Errorf("the items of %s have the slug %s, the group %s", name, s, slug)
		}
	}
	if len(slugs) != 5 {
		t.Errorf("groups %v", slugs)
	}
}

func intPtr(n int) *int { return &n }

// Every answer of an action is JSON with the page's keys, whatever the action gives or does.
func TestAdminInvokeAnswers(t *testing.T) {
	a := openConsole(t, AdminOptions{}, nil)
	cyclic := map[string]any{}
	for id, h := range map[string]any{
		"nan":      func() any { return map[string]any{"n": math.NaN(), "inf": math.Inf(1), "ok": 1} },
		"function": func() any { return func() {} },
		"channel":  func() any { cyclic["c"] = make(chan int); return cyclic },
		"nothing":  func() any { return nil },
		"text":     func() string { return "</script> \"ünï\" 😀\x00" },
		"fails":    func() error { return errors.New("the disk is full") },
		"refuses":  func() error { return lyn.NewRpcError("not today", 0) },
		"invalid": func() error {
			e := lyn.NewRpcError("check the form", http.StatusUnprocessableEntity)
			e.Data = map[string]any{"errors": map[string]any{"name": []string{"is empty"}}}
			return e
		},
		"response": func() any { return &lyn.Response{Status: 201, Body: []byte(`{"id":7}`)} },
		"teapot":   func() any { return &lyn.Response{Status: 418, Body: []byte(`short and stout`)} },
		"plain":    func() any { return &lyn.Response{Body: []byte(`"x"`)} },
		"args":     func(name string, n int64, on bool, ids []int) string { return fmt.Sprint(name, n, on, ids) },
	} {
		if id == "args" {
			lyn.AdminRegister(id, h, lyn.AdminMeta{}, "name", "n", "on", "ids")
		} else {
			lyn.AdminRegister(id, h, lyn.AdminMeta{})
		}
	}
	for id, want := range map[string]struct {
		code   int
		result any
		err    string
	}{
		"nan":      {200, map[string]any{"n": nil, "inf": nil, "ok": 1.0}, ""},
		"function": {500, nil, "The answer can't be written as JSON"},
		"channel":  {500, nil, "The answer can't be written as JSON"},
		"nothing":  {200, nil, ""},
		"text":     {200, "</script> \"ünï\" 😀\x00", ""},
		"fails":    {500, nil, "the disk is full"},
		"refuses":  {400, nil, "not today"},
		"invalid":  {422, nil, "check the form"},
		"response": {200, map[string]any{"id": 7.0}, ""},
		"teapot":   {418, "short and stout", ""},
		"plain":    {200, "x", ""},
	} {
		code, m := invoke(t, a, "registered:"+id, nil)
		if code != want.code || m["ok"] != (code < 400) || (want.err != "" && m["error"] != want.err) {
			t.Errorf("%s = %d %v", id, code, m)
		}
		if got, _ := json.Marshal(m["result"]); string(got) != string(mustJSON(t, want.result)) {
			t.Errorf("%s: result %s", id, got)
		}
		if id == "invalid" && fmt.Sprint(m["errors"]) != "map[name:[is empty]]" {
			t.Errorf("errors %v", m["errors"])
		}
	}
	// Whole numbers keep their digits, and a form's values are taken for what the parameter is
	code, m, _ := adminCall(t, a, http.MethodPost, "invoke", `{"id":"registered:args","args":{"name":"Ada","n":"42","on":"true","ids":[1,2]}}`)
	if code != 200 || m["result"] != "Ada42 true [1 2]" {
		t.Errorf("args = %d %v", code, m)
	}
	// Outside development an error says nothing about the inside
	a.AllowLoopbackDev, a.App.Debug, a.App.Hot = false, false, false
	a.Guard = func(*http.Request) bool { return true }
	if code, m := invoke(t, a, "registered:fails", nil); code != 500 || m["error"] != "Internal Server Error" {
		t.Errorf("in production: %d %v", code, m)
	}
}

// Bodies that aren't what the page sends: an error in JSON for each action that takes one.
func TestAdminBodiesOfTheWrongKind(t *testing.T) {
	a := openConsole(t, AdminOptions{}, nil)
	ran := 0
	lyn.AdminRegister("count", func() int { ran++; return ran }, lyn.AdminMeta{})
	bodies := []string{"", "null", "[]", `"x"`, "7", "{", "\x00", `{"id":7}`, `{"id":null}`, `{"id":[]}`, `{"id":""}`, `{"id":"  "}`, `{"id":"nope"}`, `{"id":"../x"}`,
		`{"key":7}`, `{"key":""}`, `{"key":"a b"}`, `{"key":"</script>"}`, `{"name":7}`, `{"name":""}`, `{"name":"x","permissions":"all"}`, `{"name":"x","permissions":[1]}`,
		`{"name":"x","roleIds":["a"]}`, `{"id":-1}`, `{"id":99999}`, `{"id":1e99}`, `{"id":"registered:count","args":[1]}`, `{"id":"registered:count","args":"x"}`}
	for _, action := range []string{"invoke", "rbac/permissions", "rbac/roles", "rbac/groups"} {
		for _, body := range bodies {
			if (action == "rbac/groups" && strings.Contains(body, `"permissions"`)) || (action == "rbac/roles" && strings.Contains(body, `"roleIds"`)) {
				continue // roles have no roles, groups no permissions: such a key is ignored, as any unknown one
			}
			code, m, w := adminCall(t, a, http.MethodPost, action, body)
			if msg, _ := m["error"].(string); code < 400 || code >= 500 || m["ok"] != false || msg == "" {
				t.Errorf("%s with %q = %d %s", action, body, code, w.Body.String())
			}
		}
		if code, m, _ := adminCall(t, a, http.MethodPost, action, `{"id":"`+strings.Repeat("x", 40<<20)+`"}`); code != 413 && code != 400 || m["ok"] != false {
			t.Errorf("%s with 40 MB = %d %v", action, code, m)
		}
	}
	for _, action := range []string{"rbac/roles", "rbac/groups"} {
		for _, body := range []string{"", "null", "{", `{"id":"x"}`, `{"id":0}`, `{"id":-7}`} {
			if code, m, _ := adminCall(t, a, http.MethodDelete, action, body); code != 400 || m["ok"] != false {
				t.Errorf("DELETE %s with %q = %d %v", action, body, code, m)
			}
		}
	}
	if ran != 0 {
		t.Errorf("the action ran %d times", ran)
	}
}

// The Access Control tab's data: every key its cards, lists and the inspector read.
func TestAdminRbacShapes(t *testing.T) {
	mgr := auth.NewManager(auth.NewMemoryUserProvider(&auth.User{ID: "7", Email: "ada@example.com", Role: "editor", PasswordHash: "secret-hash"}, &auth.User{ID: "8"}))
	mgr.Sessions = auth.NewSessionStore()
	a := openConsole(t, AdminOptions{Auth: mgr}, nil)
	ctx := context.Background()
	pm := a.perms()
	if _, m, _ := adminCall(t, a, http.MethodPost, "rbac/permissions", map[string]any{"key": "posts.edit", "label": `Edit "posts" </script>`, "category": "Отчёты"}); m["permission"].(map[string]any)["isCustom"] != true {
		t.Errorf("saved permission %v", m)
	}
	_, m, _ := adminCall(t, a, http.MethodPost, "rbac/roles", map[string]any{"name": "Редакторы 😀", "slug": "editors", "permissions": []string{"posts.*", "posts.*", "a.b"}})
	role := m["role"].(map[string]any)
	if role["permissionCount"] != 2.0 || role["groupCount"] != 0.0 || role["isSystem"] != false || role["name"] != "Редакторы 😀" {
		t.Errorf("role %v", role)
	}
	other, err := pm.CreateRole(ctx, "Viewers", "viewers", "", []string{"posts.view"})
	if err != nil {
		t.Fatal(err)
	}
	if _, m, _ = adminCall(t, a, http.MethodPost, "rbac/groups", map[string]any{"name": "Team", "roleIds": []any{role["id"], other.ID}, "memberIds": []string{"7", "8", "42"}}); m["group"].(map[string]any)["memberCount"] != 3.0 {
		t.Errorf("group %v", m)
	}
	_, m, w := adminCall(t, a, http.MethodGet, "rbac", nil)
	if strings.Contains(w.Body.String(), "secret-hash") {
		t.Error("a password hash is in the answer")
	}
	var perm map[string]any
	for _, x := range m["permissions"].([]any) {
		if p := x.(map[string]any); p["key"] == "posts.edit" {
			perm = p
		}
	}
	if perm == nil || perm["isCustom"] != true || perm["category"] != "Отчёты" || len(perm["sources"].([]any)) == 0 {
		t.Errorf("permission %v", perm)
	}
	for _, x := range m["roles"].([]any) {
		r := x.(map[string]any)
		if r["slug"] == "editors" && (r["permissionCount"] != 2.0 || r["groupCount"] != 1.0 || len(r["groupIds"].([]any)) != 1) {
			t.Errorf("role %v", r)
		}
		for _, k := range []string{"permissions", "groupIds"} {
			if _, ok := r[k].([]any); !ok {
				t.Errorf("role %v: %s = %v", r["name"], k, r[k])
			}
		}
	}
	g := m["groups"].([]any)[0].(map[string]any)
	if roles := g["roles"].([]any); g["memberCount"] != 3.0 || len(roles) != 2 || roles[0].(map[string]any)["name"] == "" || roles[0].(map[string]any)["slug"] == "" || len(g["effectivePermissions"].([]any)) != 3 {
		t.Errorf("group %v", g)
	}
	if u := m["users"].([]any)[1].(map[string]any); u["name"] != "#8" {
		t.Errorf("an account without a name: %v", u)
	}

	_, m, w = adminCall(t, a, http.MethodGet, "rbac/inspect?userId=7&check=posts.edit", nil)
	if m["ok"] != true || len(m["permissions"].([]any)) != 3 || fmt.Sprint(m["permissions"]) != fmt.Sprint(m["effectivePermissions"]) || strings.Contains(w.Body.String(), "secret-hash") {
		t.Errorf("inspect %v", m)
	}
	for _, x := range m["roles"].([]any) {
		r := x.(map[string]any)
		if src := r["sources"].([]any); len(src) != 1 || src[0] != "group: Team" || len(r["permissions"].([]any)) == 0 {
			t.Errorf("inspected role %v", r)
		}
	}
	// Nobody has that id; and one that only has groups (its account is kept elsewhere) can be inspected
	for _, id := range []string{"999", "nobody", "7%00", "</script>"} {
		code, m, _ := adminCall(t, a, http.MethodGet, "rbac/inspect?userId="+id, nil)
		if msg, _ := m["error"].(string); code != http.StatusNotFound || m["ok"] != false || !strings.Contains(msg, "No account has the id") {
			t.Errorf("inspect %s = %d %v", id, code, m)
		}
	}
	if code, m, _ := adminCall(t, a, http.MethodGet, "rbac/inspect?userId=42", nil); code != 200 || len(m["groups"].([]any)) != 1 {
		t.Errorf("an account that is only in a group = %d %v", code, m)
	}
	// Names without a Latin letter: each role and group has a slug of its own, and a double click still makes one
	for _, action := range []string{"rbac/roles", "rbac/groups"} {
		for name, want := range map[string]int{"Читатели": 200, "日本語": 200, "Редакторы": 200} {
			if code, m, _ := adminCall(t, a, http.MethodPost, action, map[string]any{"name": name}); code != want {
				t.Errorf("%s %s = %d %v", action, name, code, m)
			}
			if code, m, _ := adminCall(t, a, http.MethodPost, action, map[string]any{"name": name}); code != 422 {
				t.Errorf("%s %s again = %d %v", action, name, code, m)
			}
		}
	}
	// Unknown ids aren't made up: nothing is changed
	for action, want := range map[string]string{"rbac/roles": "deleted", "rbac/groups": "deleted"} {
		if code, m, _ := adminCall(t, a, http.MethodDelete, action, map[string]any{"id": 9999}); code != 200 || m[want] != false {
			t.Errorf("deleting an unknown one with %s = %d %v", action, code, m)
		}
	}
}

// Whoever isn't an administrator only gets at the permissions they hold, on every route that changes something.
func TestAdminRbacRoutesRefuseWhatIsNotHeld(t *testing.T) {
	a, _ := r2Console(t, AdminOptions{Ability: "console"}, &auth.User{ID: "1", Email: "support@example.com", Role: "support", Abilities: []string{"console", "admin.rbac", "orders.*"}})
	cookies := r2Login(t, a, "support@example.com")
	do := func(method, path string, body any) int {
		return r2Do(a, mkAdminReq(method, a.Prefix()+"/api/rbac/"+path, body, true), cookies).Code
	}
	for _, key := range []string{"billing.refund", "*", "admin.rbac.more", "order", "orders"} {
		if code := do(http.MethodPost, "permissions", map[string]any{"key": key}); code != http.StatusForbidden {
			t.Errorf("creating %s = %d", key, code)
		}
		if code := do(http.MethodDelete, "permissions?key="+strings.ReplaceAll(key, "*", "%2A"), nil); code != http.StatusForbidden {
			t.Errorf("deleting %s = %d", key, code)
		}
	}
	if code := do(http.MethodPost, "permissions", map[string]any{"key": "orders.refund"}); code != http.StatusOK {
		t.Errorf("creating one they hold = %d", code)
	}
	if got := a.canUserAccessItem(mkAdminReq(http.MethodGet, "/", nil, true), AdminItemSchema{Ability: "x"}); got {
		t.Error("an item with an ability is open to nobody signed in")
	}
}

// Accounts of the users table without rights: the page says who may enter, as a page and as JSON.
func TestAdminTellsWhoMayEnter(t *testing.T) {
	mgr := auth.NewManager(auth.NewMemoryUserProvider(&auth.User{ID: "1", Email: "ada@example.com", Role: "admin", PasswordHash: mustHash(t, "right-password")}))
	mgr.Sessions = auth.NewSessionStore()
	a := parityAdmin(t, AdminOptions{Auth: mgr}, nil)
	w := httptest.NewRecorder()
	a.ServeHTTP(w, mkAdminReq(http.MethodPost, "/_lyn/admin/api/login", map[string]any{"email": "ada@example.com", "password": "right-password"}, true))
	cookies := w.Result().Cookies()
	if w.Code != http.StatusOK || len(cookies) == 0 {
		t.Fatalf("sign-in = %d %s", w.Code, w.Body.String())
	}
	get := func(path string, edit func([]*http.Cookie) []*http.Cookie) *httptest.ResponseRecorder {
		list := cookies
		if edit != nil {
			list = edit(cookies)
		}
		return r2Do(a, mkAdminReq(http.MethodGet, path, nil, strings.Contains(path, "/api/")), list)
	}
	if w := get("/_lyn/admin/api/schema", nil); w.Code != http.StatusOK {
		t.Fatalf("schema = %d %s", w.Code, w.Body.String())
	}
	// A cookie that was changed, cut or made up signs nobody in
	for _, value := range []string{"", "x", "../../etc", strings.Repeat("a", 64), "\"" + cookies[0].Value + "\"", cookies[0].Value[1:]} {
		w := get("/_lyn/admin/api/schema", func(c []*http.Cookie) []*http.Cookie {
			c2 := *c[0]
			c2.Value = value
			return []*http.Cookie{&c2}
		})
		if w.Code != http.StatusUnauthorized && value != "\""+cookies[0].Value+"\"" {
			t.Errorf("with the cookie %q = %d", value, w.Code)
		}
	}
	// Demoted while signed in
	mgr.Provider = auth.NewMemoryUserProvider(&auth.User{ID: "1", Email: "ada@example.com", Role: "member", PasswordHash: adminHash})
	if w := get("/_lyn/admin/api/schema", nil); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "Only administrators may enter") {
		t.Errorf("demoted, API = %d %s", w.Code, w.Body.String())
	}
	if w := get("/_lyn/admin", nil); w.Code != http.StatusForbidden || !strings.Contains(w.Header().Get("Content-Type"), "text/html") || !strings.Contains(w.Body.String(), "Only administrators may enter") {
		t.Errorf("demoted, page = %d %s", w.Code, w.Header().Get("Content-Type"))
	}
	// Deleted while signed in
	mgr.Provider = auth.NewMemoryUserProvider()
	if w := get("/_lyn/admin/api/schema", nil); w.Code != http.StatusUnauthorized {
		t.Errorf("deleted = %d", w.Code)
	}
	// Expired
	mgr.Provider = auth.NewMemoryUserProvider(&auth.User{ID: "1", Email: "ada@example.com", Role: "admin", PasswordHash: adminHash})
	if w := get("/_lyn/admin/api/schema", nil); w.Code != http.StatusOK {
		t.Fatalf("back again = %d", w.Code)
	}
	mgr.Sessions.Lookup(func() *http.Request {
		r := mkAdminReq(http.MethodGet, "/", nil, true)
		r.AddCookie(cookies[0])
		return r
	}()).ExpiresAt = time.Now().Add(-time.Second)
	if w := get("/_lyn/admin/api/schema", nil); w.Code != http.StatusUnauthorized {
		t.Errorf("expired = %d", w.Code)
	}
}

// Somebody who isn't an administrator hands on what they hold, by name or by a wildcard, and nothing wider.
func TestWhatAnAccountMayHandOn(t *testing.T) {
	actor := rbacActor{held: []string{"admin.rbac", "orders.*", "files:*", "*", ".*"}}
	for keys, want := range map[string]string{
		"orders.view": "", " Orders.View ": "", "orders.items.*": "", "orders.*": "", "files:read": "", "": "",
		"orders": `"orders"`, "ordersx.view": `"ordersx.view"`, "users.view": `"users.view"`, "orders.view,users.*": `"users.*"`, "file.read": `"file.read"`,
	} {
		if got := actor.lacks(strings.Split(keys, ",")); (want == "") != (got == "") || !strings.Contains(got, want) {
			t.Errorf("%q: %q, want %q", keys, got, want)
		}
	}
	if (rbacActor{}).lacks([]string{"*"}) == "" || (rbacActor{full: true}).lacks([]string{"*"}) != "" {
		t.Error("everything is for a full administrator only")
	}
	pm := auth.NewPermissionManager(nil)
	ctx := context.Background()
	role, err := pm.CreateRole(ctx, "Billing", "", "", []string{"billing.pay"})
	if err != nil {
		t.Fatal(err)
	}
	group, err := pm.CreateUserGroup(ctx, "Desk", "", "", []int64{role.ID}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := actor.lacksRoles(ctx, pm, []int64{99999, role.ID}); !strings.Contains(got, "billing.pay") {
		t.Errorf("a role with more than they hold: %q", got)
	}
	if got := actor.lacksGroup(ctx, pm, group.ID); !strings.Contains(got, "billing.pay") {
		t.Errorf("a group with more than they hold: %q", got)
	}
	if a, b := actor.lacksRoles(ctx, pm, []int64{99999}), actor.lacksGroup(ctx, pm, 99999); a != "" || b != "" {
		t.Errorf("what isn't there protects nothing: %q %q", a, b)
	}
}

var adminHash string

func mustHash(t *testing.T, plain string) string {
	t.Helper()
	h, err := auth.HashPassword(plain)
	if err != nil {
		t.Fatal(err)
	}
	adminHash = h
	return h
}

// A console session in a store that all processes share, or in the cookie, is read back as it was.
func TestAdminSessionsInOtherStores(t *testing.T) {
	for name, setup := range map[string]func(*auth.SessionStore) error{
		"backend": func(s *auth.SessionStore) error { s.Backend = cache.NewMemoryStore(); return nil },
		"cookies": func(s *auth.SessionStore) error { return s.UseCookies(bytes.Repeat([]byte("k"), 32)) },
	} {
		t.Run(name, func(t *testing.T) {
			prov := auth.NewMemoryUserProvider(&auth.User{ID: "1", Email: "ada@example.com", Role: "admin", PasswordHash: mustHash(t, "right-password")})
			mgr := auth.NewManager(prov)
			mgr.Sessions = auth.NewSessionStore()
			if err := setup(mgr.Sessions); err != nil {
				t.Fatal(err)
			}
			app := lyn.NewApp()
			parityAdmin(t, AdminOptions{Auth: mgr}, app)
			w := httptest.NewRecorder()
			app.ServeHTTP(w, mkAdminReq(http.MethodPost, "/_lyn/admin/api/login", map[string]any{"email": "ada@example.com", "password": "right-password"}, true))
			cookies := w.Result().Cookies()
			get := func() int {
				r := mkAdminReq(http.MethodGet, "/_lyn/admin/api/schema", nil, true)
				for _, c := range cookies {
					r.AddCookie(c)
				}
				w := httptest.NewRecorder()
				app.ServeHTTP(w, r)
				return w.Code
			}
			if w.Code != http.StatusOK || get() != http.StatusOK {
				t.Fatalf("sign-in = %d, then %d", w.Code, get())
			}
			// A new password ends it here too
			mgr.Provider = auth.NewMemoryUserProvider(&auth.User{ID: "1", Email: "ada@example.com", Role: "admin", PasswordHash: mustHash(t, "new-password")})
			if code := get(); code != http.StatusUnauthorized {
				t.Errorf("after a new password = %d", code)
			}
		})
	}
}

// What NewAdmin takes from the app: development is the app's, the database the permissions', Studio's address Studio's.
func TestNewAdminTakesItsDefaultsFromTheApp(t *testing.T) {
	app := lyn.NewApp()
	app.SetHot(true)
	app.Studio = http.NotFoundHandler()
	conn := fnDB(t, "fnsqlite", func(q string, _ []driver.NamedValue) ([]string, [][]driver.Value, error) {
		if isTableList(q) {
			return []string{"name"}, [][]driver.Value{{"users"}}, nil
		}
		return nil, nil, nil
	})
	pm := auth.NewPermissionManager(auth.NewManager(nil))
	pm.SetDB(conn)
	a := parityAdmin(t, AdminOptions{Permissions: pm}, app)
	ctx := context.Background()
	if login, err := a.shouldRequireLogin(ctx); !a.AllowLoopbackDev || a.StudioURL != "/_lyn/studio" || a.activeDB() != conn || !login || err != nil {
		t.Errorf("AllowLoopbackDev %v, StudioURL %q, sign-in %v %v", a.AllowLoopbackDev, a.StudioURL, login, err)
	}
	if !parityAdmin(t, AdminOptions{Authenticate: func(string, string, *http.Request) (*auth.User, bool) { return nil, false }}, nil).hasAuthBackend(ctx) {
		t.Error("Authenticate is a way to sign in")
	}
	a.DB = fnDB(t, "fnpostgres", func(string, []driver.NamedValue) ([]string, [][]driver.Value, error) {
		return nil, nil, errors.New("down")
	})
	if there, err := a.usersTable(ctx); there || err == nil {
		t.Error("a database that is down says whether it has a users table")
	}
	t.Setenv("APP_ENV", "production")
	if b := parityAdmin(t, AdminOptions{Ability: "console"}, app); b.AllowLoopbackDev {
		t.Error("a hot app in production lets this machine in")
	}
	if _, err := NewAdmin(t.TempDir(), app, AdminOptions{}); err == nil {
		t.Error("an open console was mounted in production")
	}
}

// The account limiter forgets what is over, not what counts, however many accounts are tried.
func TestAdminAccountLimiterForgets(t *testing.T) {
	l := newAdminAccountLimiter()
	past := time.Now().Add(-time.Minute)
	for i := range 100_001 {
		l.windows[fmt.Sprint("a", i)] = &adminWindow{count: 1, resetAt: past}
		l.known[fmt.Sprint("a", i, "|x")] = past
	}
	l.windows["ada"] = &adminWindow{count: adminAccountAttempts, resetAt: time.Now().Add(time.Minute)}
	l.known["ada|10.0.0.1"] = time.Now().Add(time.Minute)
	if wait, ok := l.attempt("ada", "10.0.0.2"); ok || wait < 1 || wait > 61 {
		t.Errorf("one attempt too many = %d %v", wait, ok)
	}
	if len(l.windows) != 1 || len(l.known) != 1 {
		t.Errorf("%d accounts and %d addresses kept", len(l.windows), len(l.known))
	}
	if _, ok := l.attempt("ada", "10.0.0.1"); !ok {
		t.Error("an address that signed in before is refused")
	}
	l.windows["bob"] = &adminWindow{count: adminAccountAttempts, resetAt: past}
	if _, ok := l.attempt("bob", "10.0.0.2"); !ok {
		t.Error("the count goes on after its time is over")
	}
}

func TestDirectiveBadgesAndValueTypes(t *testing.T) {
	got := DirectiveBadges(&lyn.AuthMeta{Required: true}, nil, []string{"throttle", "log"}, &lyn.AdminMeta{}, []lyn.PermissionMeta{{}, {Key: "a.b"}})
	if want := []string{"//lyn:auth", "//lyn:middleware throttle", "//lyn:middleware log", "//lyn:admin General:action", "//lyn:permission a.b"}; !slices.Equal(got, want) {
		t.Errorf("badges %q", got)
	}
	if got := DirectiveBadges(nil, nil, nil, &lyn.AdminMeta{Hidden: true}, nil); got == nil || len(got) != 0 {
		t.Errorf("no badges = %#v", got)
	}
	for typ, want := range map[string]string{"*int": "int", "uint8": "int", "float32": "float", "bool": "bool", "*string": "string", "[]string": "array", "map[string]int": "array", "time.Time": "mixed", "Order": "mixed", "any": "mixed"} {
		if got := adminValueType(typ, false); got != want {
			t.Errorf("%s = %s, want %s", typ, got, want)
		}
	}
	if adminValueType("string", true) != "mixed" {
		t.Error("a file is mixed")
	}
}

var _ = db.DialectSQLite

// A role or group that doesn't exist is refused with its number, and nothing is changed: not the name in the same
// request, and no id is stored that a later role could get.
func TestAdminRefusesUnknownRolesAndGroups(t *testing.T) {
	a := openConsole(t, AdminOptions{Auth: auth.NewManager(nil)}, nil)
	_, m, _ := adminCall(t, a, http.MethodPost, "rbac/roles", map[string]any{"name": "Staff", "permissions": []string{"orders.view"}})
	role := m["role"].(map[string]any)["id"]
	_, m, _ = adminCall(t, a, http.MethodPost, "rbac/groups", map[string]any{"name": "Team", "roleIds": []any{role}, "memberIds": []string{"7"}})
	group := m["group"].(map[string]any)["id"]
	state := func() string {
		_, m, _ := adminCall(t, a, http.MethodGet, "rbac", nil)
		b, _ := json.Marshal([]any{m["roles"], m["groups"]})
		return string(b)
	}
	before := state()
	for _, c := range []struct {
		action string
		body   map[string]any
		want   string
	}{
		{"rbac/groups", map[string]any{"id": group, "name": "Mine", "roleIds": []any{role, 9}, "memberIds": []string{"8"}}, "Role #9 not found."},
		{"rbac/groups", map[string]any{"name": "Mine", "roleIds": []any{9}, "memberIds": []string{"8"}}, "Role #9 not found."},
		{"rbac/groups", map[string]any{"id": 9, "name": "Mine", "roleIds": []any{role}}, "User group #9 not found."},
		{"rbac/roles", map[string]any{"id": 9, "name": "Mine", "permissions": []string{"*"}}, "Role #9 not found."},
	} {
		code, m, _ := adminCall(t, a, http.MethodPost, c.action, c.body)
		if code != http.StatusUnprocessableEntity || m["error"] != c.want {
			t.Errorf("%s %v: %d %v", c.action, c.body, code, m)
		}
		if after := state(); after != before {
			t.Errorf("%s %v changed\n%s\nto\n%s", c.action, c.body, before, after)
		}
	}
}

// The console's Refresh runs what loads by itself again: never a form or an action.
func TestOnlyWhatIsReadLoadsByItself(t *testing.T) {
	for typ, reads := range map[string]bool{lyn.AdminTable: true, lyn.AdminStats: true, lyn.AdminLog: true, lyn.AdminDetail: true, lyn.AdminChart: true,
		lyn.AdminForm: false, lyn.AdminAction: false, lyn.AdminImport: false, lyn.AdminCustom: false} {
		for _, set := range []*bool{nil, lyn.BoolPtr(true), lyn.BoolPtr(false)} {
			a := openConsole(t, AdminOptions{Auth: auth.NewManager(nil)}, nil)
			lyn.ResetAdmin()
			lyn.AdminRegister("one", func() string { return "" }, lyn.AdminMeta{Type: typ, Title: "One", AutoLoad: set})
			t.Cleanup(lyn.ResetAdmin)
			_, m, _ := adminCall(t, a, http.MethodGet, "schema", nil)
			items := m["items"].([]any)
			want := reads && (set == nil || *set)
			if len(items) != 1 || items[0].(map[string]any)["autoLoad"] != want {
				t.Errorf("%s, AutoLoad %v: %v", typ, set != nil && *set, items)
			}
		}
	}
}

// Addresses that the pages go to are of this site, or a site the app names.
func TestAdminAddressesArePlain(t *testing.T) {
	for _, bad := range []string{`/\other.example`, "/\t/other.example", "/a\nb", "/a\x00", "/a?x=1", "/a#x", "//a//b"} {
		if _, err := NewAdmin(t.TempDir(), nil, AdminOptions{Prefix: bad}); err == nil {
			t.Errorf("the prefix %q is taken: %v", bad, err)
		}
	}
	for _, bad := range []string{"javascript:alert(1)", "//other.example", `/\other.example`, "/\t/other.example", "studio", "data:text/html,x"} {
		if _, err := NewAdmin(t.TempDir(), nil, AdminOptions{StudioURL: bad}); err == nil {
			t.Errorf("the Studio address %q is taken", bad)
		}
	}
	for _, good := range []string{"/_lyn/studio", "https://studio.example/x", ""} {
		if a, err := NewAdmin(t.TempDir(), nil, AdminOptions{Prefix: "back office/", StudioURL: good}); err != nil || a.Prefix() != "/back office" {
			t.Errorf("%q: %v", good, err)
		}
	}
}
