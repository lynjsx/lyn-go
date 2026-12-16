package ui

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/src/compiler"
)

const validBadgeSrc = `package components

import "github.com/lynjsx/lyn-go/lyn"

func Badge(label string) lyn.Node {
	return <span class="badge">{label}</span>
}
`

const syntaxErrSrc = `package components

func (broken
`

const semanticErrSrc = `package components

import "github.com/lynjsx/lyn-go/lyn"

func Child(label string) lyn.Node {
	return <span>{label}</span>
}

func Parent() lyn.Node {
	return <Child bogus="x" />
}
`

func TestUIKitCatalogAddExportInstall(t *testing.T) {
	cat := Catalog()
	var names []string
	for _, entry := range cat {
		names = append(names, entry.Name)
	}
	if got := strings.Join(names, ","); got != "DataTable,Pagination,Modal,CrudPanel,VirtualList" {
		t.Fatalf("unexpected built-in UI components: %s", got)
	}

	proj := t.TempDir()
	for _, entry := range cat {
		dest, err := Add(entry.Name, proj)
		if err != nil {
			t.Fatalf("Add(%s) failed: %v", entry.Name, err)
		}
		if _, err := os.Stat(dest); err != nil {
			t.Fatalf("expected installed file %s: %v", dest, err)
		}
	}

	// Unknown built-in component
	if _, _, err := Source("NoSuchWidget"); err == nil {
		t.Fatal("expected error from Source for unknown component")
	}
	if _, err := Add("NoSuchWidget", proj); err == nil {
		t.Fatal("expected error from Add for unknown component")
	}

	// Export Modal -> .lyn-ui.json -> Install into another project
	modalPath := filepath.Join(proj, "ui", "components", "modal.lyng")
	bundlePath := filepath.Join(proj, "modal.lyn-ui.json")
	if err := Export(modalPath, bundlePath); err != nil {
		t.Fatalf("Export failed: %v", err)
	}

	// Re-adding over an existing (possibly user-edited) file is refused unless forced
	if err := os.WriteFile(modalPath, []byte("// my edits\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Add("Modal", proj); err == nil || !strings.Contains(err.Error(), "already exists") || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("expected already-exists error, got %v", err)
	}
	if b, _ := os.ReadFile(modalPath); string(b) != "// my edits\n" {
		t.Fatalf("existing file was modified: %q", b)
	}
	if _, err := Add("Modal", proj, InstallOptions{Force: true}); err != nil {
		t.Fatalf("forced Add failed: %v", err)
	}
	if b, _ := os.ReadFile(modalPath); !strings.Contains(string(b), "func Modal(") {
		t.Fatalf("forced Add did not overwrite: %q", b)
	}

	proj2 := t.TempDir()
	dest2, err := Install(bundlePath, proj2)
	if err != nil {
		t.Fatalf("Install failed: %v", err)
	}
	if _, err := os.Stat(dest2); err != nil {
		t.Fatalf("expected installed bundle component %s: %v", dest2, err)
	}
	if _, err := Install(bundlePath, proj2); err == nil {
		t.Fatal("expected Install over an existing file to fail without Force")
	}
	if _, err := Install(bundlePath, proj2, InstallOptions{Force: true}); err != nil {
		t.Fatalf("forced Install failed: %v", err)
	}
}

func TestUIKitValidationExportInstallErrors(t *testing.T) {
	tmp := t.TempDir()

	// validateAndWriteComponent errors
	if _, err := validateAndWriteComponent("123bad", validBadgeSrc, tmp, false); err == nil {
		t.Fatal("expected invalid component name error")
	}
	if _, err := validateAndWriteComponent("BrokenSyntax", syntaxErrSrc, tmp, false); err == nil {
		t.Fatal("expected syntax compile error")
	}
	if _, err := validateAndWriteComponent("BrokenSemantic", semanticErrSrc, tmp, false); err == nil {
		t.Fatal("expected semantic compile error")
	}

	// MkdirAll failure (ui is a regular file)
	badProj := t.TempDir()
	if err := os.WriteFile(filepath.Join(badProj, "ui"), []byte("blocker"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := validateAndWriteComponent("Badge", validBadgeSrc, badProj, false); err == nil {
		t.Fatal("expected MkdirAll error")
	}

	// WriteFile failure (target file path is an existing directory)
	badProj2 := t.TempDir()
	if err := os.MkdirAll(filepath.Join(badProj2, "ui", "components", "badge.lyng"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := validateAndWriteComponent("Badge", validBadgeSrc, badProj2, false); err == nil {
		t.Fatal("expected WriteFile error")
	}

	// Export error cases
	if err := Export(filepath.Join(tmp, "missing.lyng"), filepath.Join(tmp, "out.json")); err == nil {
		t.Fatal("expected missing file error in Export")
	}
	badNameFile := filepath.Join(tmp, "123invalid.lyng")
	_ = os.WriteFile(badNameFile, []byte(validBadgeSrc), 0o644)
	if err := Export(badNameFile, filepath.Join(tmp, "out.json")); err == nil {
		t.Fatal("expected invalid component file name error in Export")
	}
	syntaxFile := filepath.Join(tmp, "SyntaxBad.lyng")
	_ = os.WriteFile(syntaxFile, []byte(syntaxErrSrc), 0o644)
	if err := Export(syntaxFile, filepath.Join(tmp, "out.json")); err == nil {
		t.Fatal("expected syntax error in Export")
	}
	semanticFile := filepath.Join(tmp, "SemanticBad.lyng")
	_ = os.WriteFile(semanticFile, []byte(semanticErrSrc), 0o644)
	if err := Export(semanticFile, filepath.Join(tmp, "out.json")); err == nil {
		t.Fatal("expected semantic compile error in Export")
	}
	goodFile := filepath.Join(tmp, "Badge.lyng")
	_ = os.WriteFile(goodFile, []byte(validBadgeSrc), 0o644)
	blockerFile := filepath.Join(tmp, "notadir")
	_ = os.WriteFile(blockerFile, []byte("x"), 0o644)
	if err := Export(goodFile, filepath.Join(blockerFile, "sub", "out.json")); err == nil {
		t.Fatal("expected MkdirAll error in Export")
	}

	// Install error cases
	if _, err := Install(filepath.Join(tmp, "nonexistent.json"), tmp); err == nil {
		t.Fatal("expected read error in Install")
	}
	badJSON := filepath.Join(tmp, "bad.json")
	_ = os.WriteFile(badJSON, []byte("{not-json"), 0o644)
	if _, err := Install(badJSON, tmp); err == nil {
		t.Fatal("expected JSON error in Install")
	}
	wrongSchema := filepath.Join(tmp, "schema.json")
	b1, _ := json.Marshal(Bundle{Schema: "wrong/v0", Name: "Badge", Source: validBadgeSrc})
	_ = os.WriteFile(wrongSchema, b1, 0o644)
	if _, err := Install(wrongSchema, tmp); err == nil {
		t.Fatal("expected schema error in Install")
	}
	emptySrc := filepath.Join(tmp, "empty.json")
	b2, _ := json.Marshal(Bundle{Schema: BundleSchema, Name: "Badge", Source: "   "})
	_ = os.WriteFile(emptySrc, b2, 0o644)
	if _, err := Install(emptySrc, tmp); err == nil {
		t.Fatal("expected empty source error in Install")
	}

	// toSnakeName edge cases
	cases := map[string]string{
		"DataTable": "data_table",
		"my-button": "my_button",
		"my-Button": "my_button",
		"my_Button": "my_button",
		"simple":    "simple",
	}
	for in, want := range cases {
		if got := toSnakeName(in); got != want {
			t.Fatalf("toSnakeName(%q) = %q, want %q", in, got, want)
		}
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestRemoteRegistryListAndInstall(t *testing.T) {
	prev := HTTPClient
	defer func() { HTTPClient = prev }()

	HTTPClient = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if strings.HasSuffix(r.URL.Path, "/registry.json") {
				return &http.Response{
					StatusCode: http.StatusOK,
					Body: io.NopCloser(strings.NewReader(`{
						"items": [
							{"name":"Badge","version":"1.0.0","category":"Display","description":"Status badge","file":"components/Badge/Badge.lyng"},
							{"name":"Evil","version":"1.0.0","category":"Display","description":"Traversal","file":"../secret.lyng"},
							{"name":"MissingFile","version":"1.0.0","category":"Display","description":"404 file","file":"components/Missing.lyng"}
						]
					}`)),
					Header: make(http.Header),
				}, nil
			}
			if strings.HasSuffix(r.URL.Path, "/Badge.lyng") {
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(validBadgeSrc)),
					Header:     make(http.Header),
				}, nil
			}
			return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("404"))}, nil
		}),
	}

	// Empty repo & branch use defaults (lynjsx/go-components @ main)
	items, err := ListRemote(context.Background(), "", "")
	if err != nil || len(items) != 3 || items[0].Name != "Badge" {
		t.Fatalf("ListRemote with defaults failed: items=%+v err=%v", items, err)
	}
	proj := t.TempDir()
	dest, err := InstallRemote(context.Background(), "lynjsx/go-components", "main", "Badge", proj)
	if err != nil {
		t.Fatalf("InstallRemote failed: %v", err)
	}
	if _, err := os.Stat(dest); err != nil {
		t.Fatalf("expected installed remote component %s: %v", dest, err)
	}

	// Security & error paths
	if _, err := ListRemote(context.Background(), "../evil/repo", "main"); err == nil {
		t.Fatal("expected path traversal repo rejection")
	}
	if _, err := ListRemote(context.Background(), "lynjsx/go-components", "bad..branch"); err == nil {
		t.Fatal("expected invalid branch rejection")
	}
	if _, err := InstallRemote(context.Background(), "bad repo", "main", "Badge", proj); err == nil {
		t.Fatal("expected invalid repo rejection in InstallRemote")
	}
	if _, err := InstallRemote(context.Background(), "", "", "Evil", proj); err == nil || !strings.Contains(err.Error(), "unsafe") {
		t.Fatalf("expected unsafe remote file path error, got %v", err)
	}
	if _, err := InstallRemote(context.Background(), "", "", "MissingFile", proj); err == nil || !strings.Contains(err.Error(), "HTTP 404") {
		t.Fatalf("expected 404 error for missing component file, got %v", err)
	}
	if _, err := InstallRemote(context.Background(), "", "", "DoesNotExist", proj); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("expected not found error, got %v", err)
	}

	// fetchRemote direct edge cases: non-HTTPS, invalid URL, transport error
	if _, err := fetchRemote(context.Background(), "http://example.com/registry.json"); err == nil {
		t.Fatal("expected non-GitHub HTTPS rejection")
	}
	if _, err := fetchRemote(context.Background(), "https://raw.githubusercontent.com/\x7f"); err == nil {
		t.Fatal("expected NewRequestWithContext error on control char URL")
	}

	// Invalid JSON from registry.json
	HTTPClient = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader("not-json")),
				Header:     make(http.Header),
			}, nil
		}),
	}
	if _, err := ListRemote(context.Background(), "", ""); err == nil || !strings.Contains(err.Error(), "invalid remote registry.json") {
		t.Fatalf("expected invalid registry JSON error, got %v", err)
	}

	// Transport error in ListRemote and InstallRemote
	HTTPClient = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return nil, errors.New("network down")
		}),
	}
	if _, err := ListRemote(context.Background(), "", ""); err == nil || !strings.Contains(err.Error(), "network down") {
		t.Fatalf("expected transport error in ListRemote, got %v", err)
	}
	if _, err := InstallRemote(context.Background(), "", "", "Badge", proj); err == nil {
		t.Fatal("expected transport error in InstallRemote")
	}
}

func TestUIKitInstallAndExportFileSystemErrors(t *testing.T) {
	// A directory where the component file should go: even --force cannot replace it, and the
	// error must be the OS error, not the "already exists (use --force)" hint.
	dir := t.TempDir()
	dest := filepath.Join(dir, "ui", "components", "modal.lyng")
	if err := os.MkdirAll(dest, 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := Add("Modal", dir, InstallOptions{Force: true})
	if err == nil || strings.Contains(err.Error(), "--force") {
		t.Fatalf("Add over a directory with Force: want an OS error, got %v", err)
	}
	if fi, statErr := os.Stat(dest); statErr != nil || !fi.IsDir() {
		t.Fatalf("the directory in the way must be left untouched: %v", statErr)
	}

	// Export into a path whose parent is a regular file fails before writing anything.
	comp := filepath.Join(t.TempDir(), "badge.lyng")
	if err := os.WriteFile(comp, []byte(validBadgeSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	blocker := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Export(comp, filepath.Join(blocker, "out", "badge.lyn-ui.json")); err == nil {
		t.Fatal("Export under a regular file: want an error")
	}
}

// TestVirtualListCompiles checks the parts of VirtualList the browser depends on: optional props,
// the scroll handler reading scrollTop, and the window values captured for the browser.
func TestVirtualListCompiles(t *testing.T) {
	entry, src, err := Source("virtuallist")
	if err != nil || entry.Name != "VirtualList" || entry.File != "components/VirtualList.lyng" {
		t.Fatalf("Source(virtuallist) = %+v, %v", entry, err)
	}
	cf, err := compiler.CompileSingleFile("virtual_list.lyng", "app/ui/components", src)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	if len(cf.Errors) > 0 {
		t.Fatalf("compile errors: %v", cf.Errors)
	}
	var comp *compiler.ComponentInfo
	for _, c := range cf.Unit.Components {
		if c.Name == "VirtualList" {
			comp = c
		}
	}
	if comp == nil {
		t.Fatal("VirtualList component not found")
	}
	optional := map[string]bool{}
	for _, p := range comp.Params {
		optional[p.Name] = p.Optional
	}
	want := map[string]bool{"rows": false, "columns": false, "rowHeight": true, "height": true, "overscan": true, "searchPlaceholder": true}
	for name, opt := range want {
		got, ok := optional[name]
		if !ok || got != opt {
			t.Errorf("prop %s: present=%v optional=%v, want optional=%v", name, ok, got, opt)
		}
	}
	js := cf.ComponentJS["app/ui/components.VirtualList"]
	for _, frag := range []string{`event:"scroll"`, "e.target.scrollTop", `.slice(`} {
		if !strings.Contains(js, frag) {
			t.Errorf("VirtualList JS lacks %q", frag)
		}
	}
	if !strings.Contains(cf.GoCode, `"rowHeight": rowHeight`) || !strings.Contains(cf.GoCode, `"inView": inView`) {
		t.Errorf("VirtualList must capture the defaulted rowHeight and inView for the browser:\n%s", cf.GoCode)
	}
}

const kitRenderTest = `package components

import (
	"fmt"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/lyn"
)

func rowsN(n int) []map[string]string {
	rows := make([]map[string]string, n)
	for i := range rows {
		rows[i] = map[string]string{"id": fmt.Sprint(i + 1), "name": fmt.Sprintf("row-%d;", i+1)}
	}
	return rows
}

func TestVirtualListWindow(t *testing.T) {
	cols := []VirtualColumn{{Key: "id", Label: "#"}, {Key: "name", Label: "Name"}}

	// Defaults: 460px viewport / 40px rows = 12 rows in view, + 6 overscan below, + 1.
	html := lyn.Render(VirtualList(rowsN(1000), cols, 0, 0, 0, ""))
	if n := strings.Count(html, "class=\"lyn-virtual-list-row\""); n != 19 {
		t.Fatalf("default window rendered %d rows, want 19", n)
	}
	for _, want := range []string{"height:460px", "height:40px", "height:40000px", "translateY(0px)", "Window 1–19 of 1,000", "placeholder=\"Filter rows...\"", ">row-19;</div>"} {
		if !strings.Contains(html, want) {
			t.Errorf("default render lacks %q", want)
		}
	}
	// (Every row is also in the island props; only the window is rendered as row markup.)
	if strings.Contains(html, ">row-20;</div>") {
		t.Error("row 20 is outside the first window")
	}

	// Custom sizes: ceil(400/36) = 12 in view, overscan 2.
	html = lyn.Render(VirtualList(rowsN(1000), cols, 36, 400, 2, "Find..."))
	if n := strings.Count(html, "class=\"lyn-virtual-list-row\""); n != 15 {
		t.Fatalf("custom window rendered %d rows, want 15", n)
	}
	for _, want := range []string{"height:400px", "height:36px", "height:36000px", "placeholder=\"Find...\""} {
		if !strings.Contains(html, want) {
			t.Errorf("custom render lacks %q", want)
		}
	}

	// Fewer rows than the window, and no rows at all.
	html = lyn.Render(VirtualList(rowsN(3), cols, 0, 0, 0, ""))
	if n := strings.Count(html, "class=\"lyn-virtual-list-row\""); n != 3 || !strings.Contains(html, "Window 1–3 of 3") {
		t.Fatalf("3 rows: rendered %d rows\n%s", n, html)
	}
	html = lyn.Render(VirtualList(nil, cols, 0, 0, 0, ""))
	if strings.Contains(html, "class=\"lyn-virtual-list-row\"") || !strings.Contains(html, "0 rows") {
		t.Fatalf("empty list:\n%s", html)
	}
}

func TestPaginationModes(t *testing.T) {
	// Button mode (no baseURL): no links.
	html := lyn.Render(Pagination(235, 20, 5, ""))
	if strings.Contains(html, "<a ") || !strings.Contains(html, "81") || !strings.Contains(html, "100") {
		t.Fatalf("button mode:\n%s", html)
	}
	// Link mode: First/Prev/Next/Last link to baseURL + page.
	html = lyn.Render(Pagination(235, 20, 5, "/posts?page="))
	for _, want := range []string{"href=\"/posts?page=1\"", "href=\"/posts?page=4\"", "href=\"/posts?page=6\"", "href=\"/posts?page=12\""} {
		if !strings.Contains(html, want) {
			t.Errorf("link mode lacks %s:\n%s", want, html)
		}
	}
	if strings.Contains(html, "<button") {
		t.Errorf("link mode must not render buttons:\n%s", html)
	}
	// First page: no First/Prev links. A page past the end is clamped to the last page.
	html = lyn.Render(Pagination(235, 20, 1, "/posts?page="))
	if strings.Contains(html, "page=1\"") || !strings.Contains(html, "href=\"/posts?page=2\"") {
		t.Errorf("first page links:\n%s", html)
	}
	html = lyn.Render(Pagination(235, 20, 99, "/posts?page="))
	if strings.Contains(html, "page=13") || !strings.Contains(html, "href=\"/posts?page=11\"") || !strings.Contains(html, "221") {
		t.Errorf("clamped last page:\n%s", html)
	}
}

func TestCrudNextID(t *testing.T) {
	if got := crudNextID(nil); got != 1 {
		t.Fatalf("crudNextID(nil) = %d, want 1", got)
	}
	// IDs from a database need not be 1..n: the next ID must not collide with any of them.
	if got := crudNextID([]CrudRecord{{ID: 3}, {ID: 12}, {ID: 7}}); got != 13 {
		t.Fatalf("crudNextID = %d, want 13", got)
	}
}
`

// TestUIKitComponentsRenderEndToEnd installs every catalog component into a fresh project, compiles
// it and runs Go tests against the generated code: the VirtualList window, both Pagination modes and
// CrudPanel's next ID.
func TestUIKitComponentsRenderEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the go toolchain")
	}
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go toolchain not found")
	}
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	files := map[string]string{
		"go.mod":                    "module kitapp\n\ngo 1.24\n\nrequire github.com/lynjsx/lyn-go v0.0.0\n\nreplace github.com/lynjsx/lyn-go => " + filepath.ToSlash(repo) + "\n",
		"lyn.json":                  `{"sources":{"ui":""}}`,
		"ui/components/kit_test.go": kitRenderTest,
	}
	for name, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, entry := range Catalog() {
		if _, err := Add(entry.Name, dir); err != nil {
			t.Fatalf("Add(%s): %v", entry.Name, err)
		}
	}
	res, err := compiler.CompileProject(dir, true)
	if err != nil || len(res.Errors) > 0 {
		t.Fatalf("compile: %v %v", err, res.Errors)
	}
	cmd := exec.Command(goBin, "test", "-count=1", "-overlay="+filepath.Join(dir, ".lyn-cache", "overlay.json"), "./ui/components")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod", "GOWORK=off", "PWD="+dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go test: %v\n%s", err, out)
	}
}
