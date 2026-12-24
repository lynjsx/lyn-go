package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/compiler"
	"github.com/lynjsx/lyn-go/src/schedule"
)

func TestScaffoldNeverOverwritesWithoutForce(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("// precious"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := ScaffoldApp(dir, "default")
	if !errors.Is(err, ErrFileExists) {
		t.Fatalf("expected ErrFileExists, got %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "main.go")); string(b) != "// precious" {
		t.Fatal("lyn new overwrote an existing main.go")
	}
	if _, err := os.Stat(filepath.Join(dir, "go.mod")); !os.IsNotExist(err) {
		t.Fatal("nothing must be written when any target exists")
	}
	var out, errBuf bytes.Buffer
	if code := Run([]string{"new", dir}, &out, &errBuf); code != 1 || !strings.Contains(errBuf.String(), "--force") {
		t.Fatalf("expected refusal mentioning --force, got %d %s", code, errBuf.String())
	}
	if code := Run([]string{"new", dir, "--force"}, &out, &errBuf); code != 0 {
		t.Fatalf("--force should overwrite: %d %s", code, errBuf.String())
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "main.go")); string(b) == "// precious" {
		t.Fatal("--force did not overwrite")
	}

	for _, cmd := range []string{"make:model", "make:job", "make:workflow", "make:mail", "make:seeder"} {
		out.Reset()
		errBuf.Reset()
		if code := Run([]string{cmd, "Thing", dir}, &out, &errBuf); code != 0 {
			t.Fatalf("%s first run failed: %s", cmd, errBuf.String())
		}
		if code := Run([]string{cmd, "Thing", dir}, &out, &errBuf); code != 1 || !strings.Contains(errBuf.String(), "already exists") {
			t.Fatalf("%s must refuse to overwrite, got %d %s", cmd, code, errBuf.String())
		}
		if code := Run([]string{cmd, "Thing", "--force", dir}, &out, &errBuf); code != 0 {
			t.Fatalf("%s --force failed: %s", cmd, errBuf.String())
		}
	}
	if code := Run([]string{"make", "Cards/Hero", dir}, &out, &errBuf); code != 0 {
		t.Fatal(errBuf.String())
	}
	if code := Run([]string{"make", "Cards/Hero", dir}, &out, &errBuf); code != 1 {
		t.Fatal("make must refuse to overwrite a component")
	}
	if code := Run([]string{"make", "Cards/Hero", dir, "--force"}, &out, &errBuf); code != 0 {
		t.Fatal(errBuf.String())
	}
	if _, err := ScaffoldMigration(dir, "x", ScaffoldOptions{Force: true}); err != nil {
		t.Fatal(err)
	}
	if code := Run([]string{"make:migration", "y", "--force", dir}, &out, &errBuf); code != 0 {
		t.Fatal(errBuf.String())
	}
}

func TestScaffoldRejectsPathTraversalAndBadNames(t *testing.T) {
	root := t.TempDir()
	proj := filepath.Join(root, "proj")
	_ = os.MkdirAll(proj, 0o755)
	bad := []string{"../../escaped", "../x", "a/b", "/abs", "x.y", "func", "", "1abc", `..\x`}
	for _, name := range bad {
		for _, fn := range []func(string, string, ...ScaffoldOptions) (string, error){ScaffoldModel, ScaffoldJob, ScaffoldWorkflow, ScaffoldMail, ScaffoldSeeder} {
			if p, err := fn(proj, name); err == nil {
				t.Fatalf("name %q accepted -> %s", name, p)
			}
		}
	}
	for _, path := range []string{"../../Escaped", "Cards/../../X", "./X", "Cards//X", "Cards/x-y", "Cards/func"} {
		if p, err := ScaffoldComponent(proj, path, false); err == nil {
			t.Fatalf("component path %q accepted -> %s", path, p)
		}
	}
	entries, _ := os.ReadDir(root)
	if len(entries) != 1 {
		t.Fatalf("files escaped the project: %v", entries)
	}
	writeTree(t, proj, map[string]string{"lyn.json": "{}"})
	var out, errBuf bytes.Buffer
	if code := Run([]string{"make:model", "../../escaped", proj}, &out, &errBuf); code != 1 || !strings.Contains(errBuf.String(), "Go identifier") {
		t.Fatalf("expected identifier error, got %d %s", code, errBuf.String())
	}
	if _, err := confinedPath(proj, "..", "x"); err == nil {
		t.Fatal("confinedPath must refuse escaping paths")
	}
	if _, err := confinedPath(proj, "ok"); err != nil {
		t.Fatal(err)
	}
	// writeNewFile surfaces non-exist errors unchanged.
	if err := writeNewFile(filepath.Join(proj, "missing-dir", "f"), nil, false); err == nil || errors.Is(err, ErrFileExists) {
		t.Fatalf("expected plain error, got %v", err)
	}
	if firstPositional([]string{"--force"}, "def") != "def" {
		t.Fatal("firstPositional default")
	}
}

func TestCLICompilerPanicsAreRecovered(t *testing.T) {
	oc, ow, os1, op := compileProjectFn, compileProjectWithOverridesFn, compileSingleFileFn, parseUnitFn
	t.Cleanup(func() {
		compileProjectFn, compileProjectWithOverridesFn, compileSingleFileFn, parseUnitFn = oc, ow, os1, op
	})
	compileProjectFn = func(string, bool) (*compiler.ProjectResult, error) { panic("boom1") }
	compileProjectWithOverridesFn = func(string, bool, map[string]string) (*compiler.ProjectResult, error) { panic("boom2") }
	compileSingleFileFn = func(string, string, string) (*compiler.CompiledFile, error) { panic("boom3") }
	parseUnitFn = func(string, string, string) (*compiler.SourceUnit, error) { panic("boom4") }

	var out, errBuf bytes.Buffer
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{"lyn.json": "{}"})
	if code := Run([]string{"check", dir}, &out, &errBuf); code != 1 || !strings.Contains(errBuf.String(), "boom1") {
		t.Fatalf("check: expected recovered error, got %d %s", code, errBuf.String())
	}
	f := filepath.Join(t.TempDir(), "x.lyng")
	_ = os.WriteFile(f, []byte("func Ext() lyn.Node"), 0o644)
	if code := Run([]string{"compile", f}, &out, &errBuf); code != 1 || !strings.Contains(errBuf.String(), "boom3") {
		t.Fatalf("compile: expected recovered error, got %d %s", code, errBuf.String())
	}
	if _, err := safeCompileProjectWithOverrides(".", false, nil); err == nil {
		t.Fatal("expected recovered error")
	}
	if _, err := safeParseUnit("x", "", ""); err == nil {
		t.Fatal("expected recovered error")
	}
	// IDE tool: the panic becomes a diagnostic.
	out.Reset()
	if code := runTool([]string{"check", f}, strings.NewReader("func Ext() lyn.Node"), &out); code != 0 || !strings.Contains(out.String(), "boom3") {
		t.Fatalf("tool check: expected diagnostic, got %d %s", code, out.String())
	}
	proj := t.TempDir()
	_ = os.WriteFile(filepath.Join(proj, "lyn.json"), []byte(`{}`), 0o644)
	pf := filepath.Join(proj, "x.lyng")
	_ = os.WriteFile(pf, []byte("x"), 0o644)
	out.Reset()
	if code := runTool([]string{"check", pf}, strings.NewReader("x"), &out); code != 0 || !strings.Contains(out.String(), "boom2") {
		t.Fatalf("tool check (project): expected diagnostic, got %d %s", code, out.String())
	}
}

func TestScheduleListShowsInvalidTasks(t *testing.T) {
	orig := schedule.Default
	schedule.Default = schedule.New()
	t.Cleanup(func() { schedule.Default = orig })
	schedule.Default.Call("broken", func(context.Context) error { return nil }).DailyAt("25:99")
	var out bytes.Buffer
	lyn.RunConsoleCommand(context.Background(), "schedule:list", nil, &out, &out)
	if !strings.Contains(out.String(), "DISABLED") {
		t.Fatalf("expected disabled marker, got %s", out.String())
	}
	out.Reset()
	lyn.RunConsoleCommand(context.Background(), "schedule:list", []string{"--json"}, &out, &out)
	if !strings.Contains(out.String(), `"configError"`) {
		t.Fatalf("expected configError in JSON, got %s", out.String())
	}
}
