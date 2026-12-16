package ui

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const validBadgeSrc = `package components

import "github.com/lyn-framework/lyn-go/lyn"

func Badge(label string) lyn.Node {
	return <span class="badge">{label}</span>
}
`

const syntaxErrSrc = `package components

func (broken
`

const semanticErrSrc = `package components

import "github.com/lyn-framework/lyn-go/lyn"

func Child(label string) lyn.Node {
	return <span>{label}</span>
}

func Parent() lyn.Node {
	return <Child bogus="x" />
}
`

func TestUIKitCatalogAddExportInstall(t *testing.T) {
	cat := Catalog()
	if len(cat) < 4 {
		t.Fatalf("expected at least 4 built-in UI components, got %d", len(cat))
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

	// Empty repo & branch use defaults (lyn-framework/components @ main)
	items, err := ListRemote(context.Background(), "", "")
	if err != nil || len(items) != 3 || items[0].Name != "Badge" {
		t.Fatalf("ListRemote with defaults failed: items=%+v err=%v", items, err)
	}
	proj := t.TempDir()
	dest, err := InstallRemote(context.Background(), "lyn-framework/components", "main", "Badge", proj)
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
	if _, err := ListRemote(context.Background(), "lyn-framework/components", "bad..branch"); err == nil {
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
