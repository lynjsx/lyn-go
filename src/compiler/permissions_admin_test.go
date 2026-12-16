package compiler

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/lyn"
)

func TestPermissionCompilationSSRAndClientJS(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/permtest\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	uiDir := filepath.Join(dir, "ui")
	if err := os.MkdirAll(uiDir, 0o755); err != nil {
		t.Fatal(err)
	}

	src := `package ui

import "github.com/lynjsx/lyn-go/lyn"

func Badge(label string) lyn.Node {
	return <span class="badge">{label}</span>
}

//lyn:permission billing.view fallback="<p>Upgrade plan</p>"
func BillingCard() lyn.Node {
	return <section class="billing">Secret Revenue</section>
}

//lyn:route /board
func BoardPage() lyn.Node {
	open := lyn.State(false)
	canManage := isAllowed("board.manage")
	toggle := func() {
		open = !open
	}
	return <main>
		<button onClick={toggle}>Toggle</button>
		<div permission="tasks.delete" class="danger-box">Delete Task</div>
		<Badge permission="analytics.view" label="KPI" />
		{canManage ? <p>Manager Mode</p> : nil}
		{is_allowed("tasks.export") && <a href="/export">Export</a>}
		{open ? <div permission="tasks.create">Create Modal</div> : nil}
		<BillingCard />
	</main>
}
`
	if err := os.WriteFile(filepath.Join(uiDir, "board.lyng"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}

	res, err := CompileProject(dir, true)
	if err != nil {
		t.Fatalf("CompileProject returned error: %v", err)
	}
	if len(res.Errors) > 0 {
		t.Fatalf("unexpected compile errors: %+v", res.Errors)
	}

	if len(res.Compiled) != 1 {
		t.Fatalf("expected 1 compiled file, got %d", len(res.Compiled))
	}
	cf := res.Compiled[0]
	genGo := cf.GoCode

	// Valid Go syntax check
	fset := token.NewFileSet()
	if _, err := parser.ParseFile(fset, "board_lyn.go", genGo, parser.AllErrors); err != nil {
		t.Fatalf("generated board_lyn.go is not valid Go: %v\n%s", err, genGo)
	}

	// SSR checks: permission attribute must NOT leak into Attrs map, and must guard via __lyn.IsAllowed
	if strings.Contains(genGo, `"permission":`) {
		t.Fatalf("permission attribute leaked into SSR HTML Attrs:\n%s", genGo)
	}
	for _, want := range []string{
		`__lyn.IsAllowed("tasks.delete")`,
		`__lyn.IsAllowed("analytics.view")`,
		`__lyn.IsAllowed("board.manage")`,
		`__lyn.IsAllowed("tasks.export")`,
		`__lyn.IsAllowed("tasks.create")`,
		`__lyn.IsAllowed("billing.view")`,
		`lyn.RegisterPermission(`,
		`Upgrade plan`,
	} {
		if !strings.Contains(genGo, want) {
			t.Errorf("expected generated Go to contain %q, got:\n%s", want, genGo)
		}
	}

	// Client JS checks: compiled JS must use __pe.go.is_allowed and never emit a "permission" DOM attribute
	var allJS strings.Builder
	for _, js := range cf.ComponentJS {
		allJS.WriteString(js)
		allJS.WriteByte('\n')
	}
	jsCode := allJS.String()
	if !strings.Contains(jsCode, `__pe.go.is_allowed`) {
		t.Errorf("expected compiled client JS to reference __pe.go.is_allowed, got:\n%s", jsCode)
	}
	if strings.Contains(jsCode, `permission:"tasks.delete"`) || strings.Contains(jsCode, `"permission":"tasks.delete"`) {
		t.Errorf("permission attribute leaked into compiled client JS:\n%s", jsCode)
	}
}

func TestAdminDirectiveAndMultipartUploadCompilation(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/admintest\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	uiDir := filepath.Join(dir, "ui")
	if err := os.MkdirAll(uiDir, 0o755); err != nil {
		t.Fatal(err)
	}

	src := `package ui

import "github.com/lynjsx/lyn-go/lyn"

// List all catalog products for admin table.
//lyn:admin group=Catalog type=table title="Products" order=10 columns=sku,name,price
//lyn:permission catalog.view
//lyn:route /api/admin/products
func ListProducts(search string) map[string]any {
	return map[string]any{"items": []any{}}
}

//lyn:admin group=Catalog type=import title="Import Products CSV" columns=sku,name,price order=20
//lyn:route POST /api/admin/products/import
func ImportProductsCSV(file *lyn.UploadedFile, dryRun bool) map[string]any {
	return map[string]any{"dryRun": dryRun, "hasFile": file != nil}
}

//lyn:admin group=Catalog type=stats title="Catalog KPIs" order=5
func CatalogStats() map[string]any {
	return map[string]any{"total": 10}
}

func StatsTrigger() lyn.Node {
	total := lyn.State(0)
	load := func() {
		res := CatalogStats()
		_ = res
		total++
	}
	return <button onClick={load}>{total}</button>
}

//lyn:admin group=Operations type=action title="Flush Cache" danger=true confirm="Flush all caches?"
func FlushCacheAdminOnly() map[string]any {
	return map[string]any{"flushed": true}
}
`
	if err := os.WriteFile(filepath.Join(uiDir, "admin.lyng"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}

	res, err := CompileProject(dir, true)
	if err != nil {
		t.Fatalf("CompileProject returned error: %v", err)
	}
	if len(res.Errors) > 0 {
		t.Fatalf("unexpected compile errors: %+v", res.Errors)
	}

	if len(res.Compiled) != 1 {
		t.Fatalf("expected 1 compiled file, got %d", len(res.Compiled))
	}
	genGo := res.Compiled[0].GoCode

	fset := token.NewFileSet()
	if _, err := parser.ParseFile(fset, "admin_lyn.go", genGo, parser.AllErrors); err != nil {
		t.Fatalf("generated admin_lyn.go is not valid Go: %v\n%s", err, genGo)
	}

	// Admin-only function MUST be registered via RegisterAdminFunc and NEVER RegisterServerFunc
	if !strings.Contains(genGo, `lyn.RegisterAdminFunc("example.com/admintest/ui.FlushCacheAdminOnly"`) {
		t.Errorf("expected RegisterAdminFunc for FlushCacheAdminOnly, got:\n%s", genGo)
	}
	if strings.Contains(genGo, `lyn.RegisterServerFunc("example.com/admintest/ui.FlushCacheAdminOnly"`) {
		t.Errorf("admin-only function must NOT be registered on public RegisterServerFunc")
	}

	// Public RPC MUST be registered via RegisterServerFunc with Admin meta
	if !strings.Contains(genGo, `lyn.RegisterServerFunc("example.com/admintest/ui.CatalogStats"`) {
		t.Errorf("expected RegisterServerFunc for CatalogStats, got:\n%s", genGo)
	}

	// Routes & multipart FormValueFromContext check in generated app wiring
	routesGo, err := generateAppWiring(res)
	if err != nil {
		t.Fatalf("generateAppWiring: %v", err)
	}
	if _, err := parser.ParseFile(fset, "routes_lyn.go", routesGo, parser.AllErrors); err != nil {
		t.Fatalf("generated routes_lyn.go is not valid Go: %v\n%s", err, routesGo)
	}
	for _, want := range []string{
		`Group: "Catalog"`,
		`Type: "import"`,
		`Method:     "POST"`,
		`Columns: []string{"sku", "name", "price"}`,
		`Key: "catalog.view"`,
		`lyn.FormValueFromContext(ctx, "dryRun")`,
		`lyn.UploadedFileFromContext(ctx, "file")`,
	} {
		if !strings.Contains(routesGo, want) {
			t.Errorf("expected routes_lyn.go to contain %q, got:\n%s", want, routesGo)
		}
	}
}

func TestDirectivesPermissionAndAdminFullOptions(t *testing.T) {
	doc := &ast.CommentGroup{
		List: []*ast.Comment{
			{Text: "// Summary doc line"},
			{Text: `//lyn:permission key="Orders.Refund" label="Refund \"VIP\"" group="Billing" description="Issue refunds" fallback="Locked" enforce=false`},
			{Text: `//lyn:permission orders.view category="Orders" desc="See orders" enforce=true`},
			{Text: `//lyn:admin table Orders danger hidden autoload`},
			{Text: `//lyn:admin group=Billing type=form title="Billing Form" desc="Manage billing" icon="dollar" order=15 groupOrder=3 ability="billing.manage" columns=id,total confirm="Proceed?" danger=true autoLoad=false submitLabel="Save Now" hidden=true`},
			{Text: `//lyn:admin fields='{"role":{"type":"select","label":"Role","placeholder":"Pick one","help":"Account role","default":"member","required":true,"min":1,"max":5,"step":1,"rows":4,"options":["admin",{"value":"mod","label":"Moderator"},{"value":"guest"}]},"tier":{"options":{"free":"Free","pro":""}}}'`},
			{Text: `//lyn:admin fields='{not-valid-json'`},
		},
	}

	d := ParseDirectives(doc)
	if d.Description != "Summary doc line" {
		t.Fatalf("unexpected description: %q", d.Description)
	}
	if len(d.Permissions) != 2 {
		t.Fatalf("expected 2 permissions, got %d", len(d.Permissions))
	}
	p0 := d.Permissions[0]
	if p0.Key != "orders.refund" || p0.Label != `Refund "VIP"` || p0.Group != "Billing" || p0.Description != "Issue refunds" || p0.Fallback != "Locked" || p0.Enforce {
		t.Fatalf("unexpected first permission: %+v", p0)
	}
	if d.Admin == nil {
		t.Fatal("expected non-nil Admin meta")
	}
	if d.Admin.Group != "Billing" || d.Admin.Type != "form" || d.Admin.Title != "Billing Form" ||
		d.Admin.Description != "Manage billing" || d.Admin.Icon != "dollar" || d.Admin.Order != 15 ||
		d.Admin.GroupOrder == nil || *d.Admin.GroupOrder != 3 || d.Admin.Ability != "billing.manage" ||
		len(d.Admin.Columns) != 2 || d.Admin.Confirm != "Proceed?" || !d.Admin.Danger ||
		d.Admin.AutoLoad == nil || *d.Admin.AutoLoad || d.Admin.SubmitLabel != "Save Now" || !d.Admin.Hidden {
		t.Fatalf("unexpected AdminMeta: %+v", d.Admin)
	}
	if len(d.Admin.Fields) != 2 {
		t.Fatalf("expected 2 parsed admin fields, got %+v", d.Admin.Fields)
	}
	roleF := d.Admin.Fields["role"]
	if roleF.Type != "select" || roleF.Label != "Role" || roleF.Placeholder != "Pick one" || roleF.Help != "Account role" ||
		!roleF.HasDefault || roleF.Default != "member" || roleF.Required == nil || !*roleF.Required ||
		roleF.Min == nil || roleF.Max == nil || roleF.Step == nil || roleF.Rows != 4 || len(roleF.Options) != 3 {
		t.Fatalf("unexpected role field: %+v", roleF)
	}
	if len(d.Admin.Fields["tier"].Options) != 2 {
		t.Fatalf("unexpected tier field options: %+v", d.Admin.Fields["tier"].Options)
	}

	// Emit literals for nil and full AdminMeta + PermissionMeta
	if emitAdminMetaLiteral(nil) != "nil" {
		t.Fatal("expected nil literal for nil AdminMeta")
	}
	lit := emitAdminMetaLiteral(d.Admin)
	for _, want := range []string{
		`Group: "Billing"`, `Icon: "dollar"`, `GroupOrder: lyn.IntPtr(3)`,
		`Ability: "billing.manage"`, `AutoLoad: lyn.BoolPtr(false)`, `SubmitLabel: "Save Now"`,
		`Hidden: true`, `Fields: map[string]lyn.AdminField{`, `Placeholder: "Pick one"`,
		`Help: "Account role"`, `HasDefault: true`, `Required: lyn.BoolPtr(true)`,
		`Min: 1`, `Max: 5`, `Step: 1`, `Rows: 4`, `Options: []lyn.AdminOption{`,
	} {
		if !strings.Contains(lit, want) {
			t.Errorf("emitAdminMetaLiteral missing %q in:\n%s", want, lit)
		}
	}

	pFull := lyn.PermissionMeta{
		Key: "orders.refund", Label: "Refund", Group: "Billing", Description: "Desc",
		Fallback: "None", Enforce: true, SourceFile: "ui/orders.lyng", Component: "Orders", Kind: "component_attr",
	}
	pLit := emitPermissionMetaLiteral(pFull)
	for _, want := range []string{`Label: "Refund"`, `Group: "Billing"`, `Description: "Desc"`, `Fallback: "None"`, `SourceFile: "ui/orders.lyng"`, `Component: "Orders"`, `Kind: "component_attr"`} {
		if !strings.Contains(pLit, want) {
			t.Errorf("emitPermissionMetaLiteral missing %q in %s", want, pLit)
		}
	}
}

func TestRewritePermCallsAndWrapGuardEdgeCases(t *testing.T) {
	src := `
// line comment isAllowed("no1")
/* block comment isAllowed("no2") */
a := "string \"escaped\" isAllowed(\"no3\")"
b := ` + "`raw isAllowed(\"no4\")`" + `
c := 'x'
d := obj.isAllowed("no5")
e := lyn.IsAllowed("yes1")
f := isAllowed("yes2")
g := is_allowed("yes3")
// trailing line comment without newline`
	got := rewritePermCalls(src)
	for _, untouched := range []string{`isAllowed("no1")`, `isAllowed("no2")`, `isAllowed(\"no3\")`, `isAllowed("no4")`, `obj.isAllowed("no5")`} {
		if !strings.Contains(got, untouched) {
			t.Errorf("expected %q untouched in:\n%s", untouched, got)
		}
	}
	for _, rewritten := range []string{`__lyn.IsAllowed("yes1")`, `__lyn.IsAllowed("yes2")`, `__lyn.IsAllowed("yes3")`} {
		if !strings.Contains(got, rewritten) {
			t.Errorf("expected %q in:\n%s", rewritten, got)
		}
	}
	// Unterminated block comment handled safely without panic
	if out := rewritePermCalls("/* unterminated isAllowed(\"no\")"); !strings.Contains(out, "unterminated") {
		t.Fatalf("unexpected unterminated block comment result: %q", out)
	}

	// wrapWithPermissionGuard edge cases: bool attr (passthrough), nil st (lyn.IsAllowed), invalid expr error
	unit := &SourceUnit{File: "test.lyng", Original: "func X() {}"}
	e := &goFileEmitter{unit: unit}
	if res, err := e.wrapWithPermissionGuard("node()", &JsxAttributeNode{Kind: JsxAttrBool}, nil); err != nil || res != "node()" {
		t.Fatalf("expected passthrough for bool perm attr, got (%q, %v)", res, err)
	}
	if res, err := e.wrapWithPermissionGuard("node()", &JsxAttributeNode{Kind: JsxAttrString, Value: "a.b"}, nil); err != nil || !strings.Contains(res, `lyn.IsAllowed("a.b")`) {
		t.Fatalf("expected lyn.IsAllowed fallback when st==nil, got (%q, %v)", res, err)
	}
	if res, err := e.wrapWithPermissionGuard("node()", &JsxAttributeNode{Kind: JsxAttrExpr, Value: `ok ? "a.b" : "c.d"`}, nil); err != nil || !strings.Contains(res, `lyn.If(ok, "a.b", "c.d")`) {
		t.Fatalf("expected desugared ternary permission expr, got (%q, %v)", res, err)
	}
	// Error propagation when an embedded JSX tree inside a permission expression fails to emit
	badTree := &JsxElementNode{
		Tag: "button",
		Attrs: []*JsxAttributeNode{
			{Name: "onClick", Kind: JsxAttrExpr, Value: "func( {"},
		},
	}
	unit.Extracted = &ExtractedSource{Trees: map[int]*JsxElementNode{0: badTree}}
	badSt := &compEmitState{
		comp:   &ComponentInfo{Name: "X"},
		client: &ClientCompileContext{Unit: unit, Comp: &ComponentInfo{Name: "X"}},
		elIDs:  map[*JsxElementNode]int{},
	}
	if _, err := e.wrapWithPermissionGuard("node()", &JsxAttributeNode{Kind: JsxAttrExpr, Value: "__lyn_jsx(0)"}, badSt); err == nil {
		t.Fatal("expected error when embedded JSX inside permission expression fails")
	}
}

func TestReactivePermissionsBrowserComponentsMultipartTypesAndLyngFuncs(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/reactperm\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	uiDir := filepath.Join(dir, "ui")
	if err := os.MkdirAll(uiDir, 0o755); err != nil {
		t.Fatal(err)
	}

	src := `package ui

import "github.com/lynjsx/lyn-go/lyn"

//lyn:permission billing.view fallback="<p>Upgrade</p>"
//lyn:permission billing.meta enforce=false
func ReactiveBillingCard() lyn.Node {
	return <section>Billing Details</section>
}

func SmallBadge(label string) lyn.Node {
	return <span>{label}</span>
}

//lyn:route /reactive-perms
func ReactivePermPage() lyn.Node {
	show := lyn.State(true)
	permKey := lyn.State("tasks.edit")
	toggle := func() {
		show = !show
		permKey = "tasks.admin"
	}
	return <main>
		<button onClick={toggle}>Flip</button>
		<div permission={permKey}>Dynamic Permission Box</div>
		{show ? <SmallBadge permission="badge.view" label="Hi" /> : nil}
		{show ? <ReactiveBillingCard /> : nil}
		{show && lyn.IsAllowed("orders.view") ? <b>Orders</b> : nil}
	</main>
}

//lyn:admin group=Imports type=import
//lyn:route POST /api/admin/bulk
func BulkImportAllTypes(file *lyn.UploadedFile, count int, big int64, ratio float64, dryRun bool, note string, tags []string) map[string]any {
	return map[string]any{"count": count, "big": big, "ratio": ratio, "dryRun": dryRun, "note": note, "tags": tags, "hasFile": file != nil}
}
`
	if err := os.WriteFile(filepath.Join(uiDir, "reactive.lyng"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}

	res, err := CompileProject(dir, true)
	if err != nil {
		t.Fatalf("CompileProject error: %v", err)
	}
	if len(res.Errors) > 0 {
		t.Fatalf("unexpected compile errors: %+v", res.Errors)
	}

	cf := res.Compiled[0]
	fset := token.NewFileSet()
	if _, err := parser.ParseFile(fset, "reactive_lyn.go", cf.GoCode, parser.AllErrors); err != nil {
		t.Fatalf("invalid generated Go: %v\n%s", err, cf.GoCode)
	}
	if !strings.Contains(cf.GoCode, `__lyn.ReactiveBlock(`) {
		t.Fatalf("expected reactive permission block in Go output:\n%s", cf.GoCode)
	}

	var jsBuf strings.Builder
	for _, js := range cf.ComponentJS {
		jsBuf.WriteString(js)
	}
	js := jsBuf.String()
	for _, want := range []string{`__pe.go.is_allowed("badge.view")`, `__pe.go.is_allowed("billing.view")`, `Upgrade`, `__pe.go.is_allowed("orders.view")`} {
		if !strings.Contains(js, want) {
			t.Errorf("expected %q in compiled client JS:\n%s", want, js)
		}
	}

	routesGo, err := generateAppWiring(res)
	if err != nil {
		t.Fatalf("generateAppWiring: %v", err)
	}
	if _, err := parser.ParseFile(fset, "routes_lyn.go", routesGo, parser.AllErrors); err != nil {
		t.Fatalf("invalid generated routesGo: %v\n%s", err, routesGo)
	}
	for _, want := range []string{`strconv.Atoi(`, `strconv.ParseInt(`, `strconv.ParseFloat(`, `strconv.ParseBool(`, `json.Unmarshal([]byte(`} {
		if !strings.Contains(routesGo, want) {
			t.Errorf("expected multipart form parser %q in routesGo:\n%s", want, routesGo)
		}
	}

	// LyngFuncs on valid .lyng source (including type decl & func without body) and invalid source
	spans, err := LyngFuncs("sample.lyng", `package ui
type T struct{}
func externDecl()
func Alpha() int { return 1 }
func (T) Beta() int { return 2 }
`)
	if err != nil || len(spans) != 2 || spans[0].Name != "Alpha" || spans[1].Name != "Beta" {
		t.Fatalf("unexpected LyngFuncs result: spans=%+v err=%v", spans, err)
	}
	if _, err := LyngFuncs("bad.lyng", `package ui; func (`); err == nil {
		t.Fatal("expected parse error from LyngFuncs on invalid source")
	}

	// CompileSingleFile error branch + emitServerFuncRegistration helper
	if _, err := CompileSingleFile("bad.lyng", "example.com/ui", `package ui; func (`); err == nil {
		t.Fatal("expected CompileSingleFile error on bad syntax")
	}
	em := &goFileEmitter{unit: &SourceUnit{File: "a.lyng"}}
	regCode := em.emitServerFuncRegistration(&FuncInfo{Name: "Ping", FQN: "app/ui.Ping"})
	if !strings.Contains(regCode, `lyn.RegisterServerFunc("app/ui.Ping"`) {
		t.Fatalf("unexpected emitServerFuncRegistration output: %s", regCode)
	}
}
