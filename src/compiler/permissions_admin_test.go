package compiler

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
