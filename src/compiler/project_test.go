package compiler

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lyn-framework/lyn-go/lyn"
)

func TestProjectSymbolTableLookups(t *testing.T) {
	u1, err := ParseUnit("a.lyng", "mod/a", `package a
import (
	"mod/b"
	"github.com/lyn-framework/lyn-go/lyn"
)
type S1 struct {
	ID int `+"`json:\"id_a\"`"+`
}
func CompA() lyn.Node { return <div/> }
func FnA() int { return 1 }
`)
	if err != nil {
		t.Fatal(err)
	}
	u2, err := ParseUnit("b.lyng", "mod/b", `package b
import "github.com/lyn-framework/lyn-go/lyn"
type S2 struct {
	ID int `+"`json:\"id_b\"`"+`
}
func CompB() lyn.Node { return <span/> }
`)
	if err != nil {
		t.Fatal(err)
	}

	st := newProjectSymbolTable()
	st.addUnit(u1)
	st.addUnit(u2)

	// Ambiguous fallback cleared, explicit struct lookup succeeds
	if got := st.ResolveStructField("", "ID"); got != "" {
		t.Fatalf("expected ambiguous fallback to be empty, got %q", got)
	}
	if got := st.ResolveStructField("S1", "ID"); got != "id_a" {
		t.Fatalf("expected S1.ID -> id_a, got %q", got)
	}
	if got := st.ResolveStructField("S2", "ID"); got != "id_b" {
		t.Fatalf("expected S2.ID -> id_b, got %q", got)
	}

	// ResolveFunc with unknown alias
	if fn := st.ResolveFunc(u1, "nope", "FnA"); fn != nil {
		t.Fatalf("expected nil for unknown alias, got %v", fn)
	}
	// ResolveComponent with valid alias, unknown alias, and missing name
	if c := st.ResolveComponent(u1, "b", "CompB"); c == nil || c.Name != "CompB" {
		t.Fatalf("expected CompB via alias b, got %v", c)
	}
	if c := st.ResolveComponent(u1, "nope", "CompB"); c != nil {
		t.Fatalf("expected nil for unknown alias, got %v", c)
	}
	if c := st.ResolveComponent(u1, "", "Missing"); c != nil {
		t.Fatalf("expected nil for missing component, got %v", c)
	}
}

func TestProjectFullCompileWiringOverlayAndOverrides(t *testing.T) {
	tmp := t.TempDir()
	mustWrite := func(rel, content string) string {
		p := filepath.Join(tmp, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}

	mustWrite("go.mod", "module demoapp\n\ngo 1.24\n")
	mustWrite("lyn.json", `{
		"sources": {".": "", "ui": "", "missing_dir": ""},
		"pages": "ui/pages",
		"cache": ".lyn-cache",
		"navigation": "spa",
		"public": "static"
	}`)

	// Ignored directories that should be skipped by discoverLynFiles
	mustWrite("ui/node_modules/ignored.lyng", "package bad\n{{{")
	mustWrite("ui/vendor/ignored.lyng", "package bad\n{{{")
	mustWrite("ui/.hidden/ignored.lyng", "package bad\n{{{")

	// Root-package page (tests pkgImport == res.ModulePath -> alias == "" & qualRef)
	mustWrite("root_page.lyng", `package main
import "github.com/lyn-framework/lyn-go/lyn"
//lyn:route /root-home
func RootHome() lyn.Node {
	return <main>root</main>
}
`)

	// Shared non-page package (no pages/endpoints -> blank import in lyn_app_gen.go) + RPC with ctx
	mustWrite("ui/shared/widget.lyng", `package shared
import (
	"context"
	"github.com/lyn-framework/lyn-go/lyn"
)
func HelperWidget() lyn.Node {
	return <span>widget</span>
}
func SharedRPC(ctx context.Context, name string) (string, error) {
	_ = ctx
	return "hi " + name, nil
}
`)

	// Root layout + nested 2-level layout (ui/pages/admin/users/layout.lyng) + NotFound
	mustWrite("ui/pages/layout.lyng", `package pages
import "github.com/lyn-framework/lyn-go/lyn"
func Layout(children lyn.Node) lyn.Node {
	return <html><body>{children}</body></html>
}
func NotFound() lyn.Node {
	return <h1>404</h1>
}
`)
	mustWrite("ui/pages/admin/users/layout.lyng", `package users
import "github.com/lyn-framework/lyn-go/lyn"
func Layout(children lyn.Node) lyn.Node {
	return <div class="users-layout">{children}</div>
}
// File-based page with underscore + camelcase + param
func User_Profile(userId int) lyn.Node {
	return <p>{userId}</p>
}
`)

	// Page with all param types + directives + calling cross-file RPC
	mustWrite("ui/pages/item.lyng", `package pages
import (
	"demoapp/ui/shared"
	"github.com/lyn-framework/lyn-go/lyn"
)
//lyn:route /items/{id}/{big}/{score}/{active}/{slug}
//lyn:auth member redirect=/signin
//lyn:ratelimit 60 1m key=ip
//lyn:middleware trace, compress
func ItemDetail(id int, big int64, score float64, active bool, slug string, extra lyn.Node) lyn.Node {
	msg := lyn.State("")
	_ = extra
	return (
		<div>
			<p>{id}-{big}-{score}-{active}-{slug}-{msg}</p>
			<button onClick={() => msg = shared.SharedRPC(slug)}>Load</button>
		</div>
	)
}
`)

	// JSON Endpoints covering GET (default method), POST (body params + directives + void return), DELETE (error return), GET ping (single return)
	mustWrite("ui/api/endpoints.lyng", `package api
import "context"

//lyn:route /api/items/{id}
func GetItem(ctx context.Context, id int, big int64, ratio float64, flag bool, q string) (map[string]any, error) {
	_ = ctx
	return map[string]any{"id": id, "big": big, "ratio": ratio, "flag": flag, "q": q}, nil
}

//lyn:route POST /api/items/{id}
//lyn:auth editor redirect=/login
//lyn:ratelimit 10 30s key=user
//lyn:middleware jsonBody
func UpdateItem(ctx context.Context, id int, title string, count int) {
	_, _, _, _ = ctx, id, title, count
}

//lyn:route DELETE /api/items/{id}
func DeleteItem(id int) error {
	_ = id
	return nil
}

//lyn:route GET /api/ping
func Ping() string {
	return "pong"
}
`)

	res, err := CompileProject(tmp, true)
	if err != nil {
		t.Fatalf("CompileProject failed: %v (errors: %v)", err, res.Errors)
	}
	if res.Config.PublicDir != "static" || res.Config.Pages != "ui/pages" {
		t.Fatalf("unexpected config: %+v", res.Config)
	}
	if res.NotFound == nil || len(res.Layouts) != 2 || len(res.Endpoints) != 4 {
		t.Fatalf("unexpected discovery: notFound=%v layouts=%d endpoints=%d", res.NotFound, len(res.Layouts), len(res.Endpoints))
	}

	// Inspect generated lyn_app_gen.go in cache
	appGenPath := filepath.Join(tmp, ".lyn-cache", "gen", "lyn_app_gen.go")
	appBytes, err := os.ReadFile(appGenPath)
	if err != nil {
		t.Fatalf("missing lyn_app_gen.go: %v", err)
	}
	appCode := string(appBytes)
	for _, want := range []string{
		`lyn.RegisterLayout(`,
		`lyn.RegisterNotFound(`,
		`lyn.RegisterPage(`,
		`lyn.RegisterEndpoint(`,
		`strconv.Atoi(params["id"])`,
		`strconv.ParseInt(params["big"], 10, 64)`,
		`strconv.ParseFloat(params["score"], 64)`,
		`strconv.ParseBool(params["active"])`,
		`var bodyMap map[string]json.RawMessage`,
		`json.Unmarshal(raw, &a2)`,
		`query.Get("q")`,
		`return nil, nil`,
		`return nil, `,
		`_ "demoapp/ui/shared"`,
		`RootHome__lyn`,
		`Pattern:    "/admin/users/user-profile/{userId}"`,
	} {
		if !strings.Contains(appCode, want) {
			t.Errorf("expected lyn_app_gen.go to contain %q, got:\n%s", want, appCode)
		}
	}

	// Plant a stale .go file in .lyn-cache/gen and re-compile -> verifies writeIfChanged skip & stale cleanup!
	stalePath := filepath.Join(tmp, ".lyn-cache", "gen", "stale_old_lyn.go")
	if err := os.WriteFile(stalePath, []byte("package stale\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res2, err := CompileProject(tmp, true)
	if err != nil {
		t.Fatalf("second CompileProject failed: %v", err)
	}
	if _, err := os.Stat(stalePath); !os.IsNotExist(err) {
		t.Fatalf("expected stale generated file to be removed")
	}
	if res2.Hash != res.Hash {
		t.Fatalf("expected deterministic hash")
	}

	// Test CompileProjectWithOverrides: override existing file + add unsaved virtual .lyng file
	existingItem := filepath.Join(tmp, "ui/pages/item.lyng")
	unsavedPage := filepath.Join(tmp, "ui/pages/virtual.lyng")
	resOv, err := CompileProjectWithOverrides(tmp, false, map[string]string{
		existingItem: `package pages
import "github.com/lyn-framework/lyn-go/lyn"
func ItemSimple() lyn.Node { return <p>overridden</p> }
`,
		unsavedPage: `package pages
import "github.com/lyn-framework/lyn-go/lyn"
func VirtualPage() lyn.Node { return <p>virtual</p> }
`,
	})
	if err != nil {
		t.Fatalf("CompileProjectWithOverrides failed: %v (errors: %v)", err, resOv.Errors)
	}
	foundVirtual := false
	for _, p := range resOv.Pages {
		if p.Pattern == "/virtual-page" {
			foundVirtual = true
		}
	}
	if !foundVirtual {
		t.Fatalf("expected /virtual-page from unsaved override, got pages: %+v", resOv.Pages)
	}
}

func TestProjectValidationErrorsAndNoGoMod(t *testing.T) {
	tmp := t.TempDir()
	mustWrite := func(rel, content string) {
		p := filepath.Join(tmp, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Intentionally NO go.mod -> tests readModulePath missing file & modPath == ""
	mustWrite("ui/pages/bad.lyng", `package pages
import (
	"context"
	"github.com/lyn-framework/lyn-go/lyn"
)

// Layout missing children param
func Layout() lyn.Node {
	return <div/>
}

// Duplicate page route + missing path param + bad RPC param + compile error in component
//lyn:route /dup/{missing}
func PageA() lyn.Node {
	return <div/>
}

//lyn:route /dup/{missing}
func PageB() lyn.Node {
	return <button onClick={() => BadRPC(nil, nil)}>Go</button>
}

func BadRPC(ctx context.Context, ch chan int) error {
	_, _ = ctx, ch
	return nil
}

// Duplicate JSON endpoints + missing param
//lyn:route GET /api/dup/{id}
func Ep1() string { return "1" }

//lyn:route GET /api/dup/{id}
func Ep2() string { return "2" }

// Compile-time unknown prop error (appended in Pass 2b)
func Child(name string) lyn.Node { return <span>{name}</span> }
func UsesChild() lyn.Node { return <Child wrong="x" /> }
`)

	res, err := CompileProject(tmp, false)
	if err == nil || len(res.Errors) == 0 {
		t.Fatalf("expected validation errors, got err=%v", err)
	}
	var msgs []string
	for _, e := range res.Errors {
		msgs = append(msgs, e.Error())
	}
	joined := strings.Join(msgs, "\n")
	for _, want := range []string{
		"Layout component must accept a `children lyn.Node` parameter",
		`has path parameter {missing}`,
		`duplicate page route "/dup/{missing}"`,
		`duplicate JSON endpoint GET /api/dup/{id}`,
		`has non-JSON type "chan int"`,
		`has no prop "wrong"`,
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("expected project error containing %q, got:\n%s", want, joined)
		}
	}
}

func TestProjectHelpersEdgeCases(t *testing.T) {
	tmp := t.TempDir()

	// go.mod with no module line
	if err := os.WriteFile(filepath.Join(tmp, "go.mod"), []byte("go 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if mod := readModulePath(tmp); mod != "" {
		t.Fatalf("expected empty module path, got %q", mod)
	}

	// discoverLynFiles with empty Sources defaults to root
	if err := os.WriteFile(filepath.Join(tmp, "root.lyng"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	files, err := discoverLynFiles(tmp, lyn.ProjectConfig{})
	if err != nil || len(files) != 1 {
		t.Fatalf("expected 1 file from root discovery, got %v err=%v", files, err)
	}

	// findPagesRoots with "." source
	roots := findPagesRoots(lyn.ProjectConfig{Sources: map[string]string{".": ""}})
	if len(roots) != 2 || roots[0] != "pages" || roots[1] != "Pages" {
		t.Fatalf("unexpected root pages dirs: %v", roots)
	}

	// isJSONSafeType checks
	for _, bad := range []string{"chan int", "<-chan string", "chan<- bool", "func(int)"} {
		if isJSONSafeType(bad) {
			t.Errorf("expected %q to be non-JSON-safe", bad)
		}
	}
	if !isJSONSafeType("map[string]any") {
		t.Error("expected map[string]any to be JSON-safe")
	}

	// generateAppWiring format error
	badRes := &ProjectResult{
		Pages: []DiscoveredPage{{
			Component: &ComponentInfo{Name: "Bad Name With Spaces", FQN: "x.Bad", File: "x.lyng"},
			Pattern:   "/bad",
		}},
	}
	if _, err := generateAppWiring(badRes); err == nil || !strings.Contains(err.Error(), "failed to format lyn_app_gen.go") {
		t.Fatalf("expected format error from generateAppWiring, got %v", err)
	}

	// CompileProject write error when cache path is blocked by a regular file
	blocked := t.TempDir()
	_ = os.WriteFile(filepath.Join(blocked, "go.mod"), []byte("module blk\n"), 0o644)
	_ = os.WriteFile(filepath.Join(blocked, "lyn.json"), []byte(`{"sources":{"ui":""},"cache":"blocker"}`), 0o644)
	_ = os.WriteFile(filepath.Join(blocked, "blocker"), []byte("not a dir"), 0o644)
	_ = os.MkdirAll(filepath.Join(blocked, "ui"), 0o755)
	_ = os.WriteFile(filepath.Join(blocked, "ui", "a.lyng"), []byte("package ui\nimport \"github.com/lyn-framework/lyn-go/lyn\"\nfunc A() lyn.Node { return <div/> }\n"), 0o644)
	if _, err := CompileProject(blocked, true); err == nil {
		t.Fatal("expected error when cache path is a file")
	}
}
