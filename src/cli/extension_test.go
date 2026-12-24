package cli

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/compiler"
	"github.com/lynjsx/lyn-go/src/dev"
	"github.com/lynjsx/lyn-go/src/lsp"
)

// Source files end in .lyng or .lgo: both are read, side by side, and lyn.json says which one the generators write.

func runLyn(t *testing.T, want int, args ...string) string {
	t.Helper()
	var out bytes.Buffer
	if code := Run(args, &out, &out); code != want {
		t.Fatalf("lyn %s ended with %d:\n%s", strings.Join(args, " "), code, out.String())
	}
	return out.String()
}

func sourcesIn(t *testing.T, dir string) (files []string) {
	t.Helper()
	_ = filepath.WalkDir(filepath.Join(dir, "ui"), func(p string, d fs.DirEntry, _ error) error {
		if d != nil && !d.IsDir() {
			rel, _ := filepath.Rel(dir, p)
			files = append(files, filepath.ToSlash(rel))
		}
		return nil
	})
	return files
}

func TestNewAppWithTheOtherExtension(t *testing.T) {
	for _, preset := range []string{"--minimal", "--api", "--saas", "--preset=default"} {
		dir := filepath.Join(t.TempDir(), "shop")
		runLyn(t, 0, "new", dir, preset, "--ext=lgo")
		for _, f := range sourcesIn(t, dir) {
			if filepath.Ext(f) != ".lgo" {
				t.Errorf("%s made %s", preset, f)
			}
		}
		if cfg, err := lyn.ReadProjectConfig(filepath.Join(dir, "lyn.json")); err != nil || cfg.Extension != "lgo" || cfg.FileExt() != ".lgo" {
			t.Errorf("lyn.json: %+v %v", cfg, err)
		}
		if out := runLyn(t, 0, "check", dir); !strings.Contains(out, "0 problems") {
			t.Error(out)
		}
	}
	dir := filepath.Join(t.TempDir(), "shop")
	for _, wrong := range []string{"php", ".lgo", "", "../lgo", "LGO"} {
		if out := runLyn(t, 1, "new", dir, "--ext="+wrong); !strings.Contains(out, "end in .lyng or .lgo") {
			t.Errorf("--ext=%s: %s", wrong, out)
		}
		if _, err := os.Stat(dir); err == nil {
			t.Fatal("something was written")
		}
	}
	runLyn(t, 0, "new", dir, "--minimal")
	if cfg, _ := lyn.ReadProjectConfig(filepath.Join(dir, "lyn.json")); cfg.Extension != "lyng" || !slices.Contains(sourcesIn(t, dir), "ui/pages/index.lyng") {
		t.Errorf("without --ext: %+v", cfg)
	}
	// Made again over it: the files that are there are replaced, no second one is put beside them
	before := sourcesIn(t, dir)
	_ = os.Remove(filepath.Join(dir, ".env"))
	if err := ScaffoldApp(dir, "minimal", ScaffoldOptions{Extension: "lgo"}); err == nil {
		t.Error("written over an app")
	}
	if err := ScaffoldApp(dir, "minimal", ScaffoldOptions{Extension: "lgo", Force: true}); err != nil || !slices.Equal(sourcesIn(t, dir), before) {
		t.Errorf("%v %v", err, sourcesIn(t, dir))
	}
	only := t.TempDir()
	writeTree(t, only, map[string]string{"ui/pages/index.lyng": "package pages\n"})
	if err := ScaffoldApp(only, "minimal", ScaffoldOptions{Extension: "lgo"}); err == nil || !strings.Contains(err.Error(), "(it has ui)") {
		t.Errorf("beside the other: %v", err)
	}
}

func writeTree(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		file := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestGeneratorsWriteTheProjectsExtension(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "shop")
	runLyn(t, 0, "new", dir, "--minimal", "--ext=lgo")
	if err := os.Rename(filepath.Join(dir, "ui/components/counter.lgo"), filepath.Join(dir, "ui/components/counter.lyng")); err != nil {
		t.Fatal(err)
	}
	if out := runLyn(t, 0, "check", dir); !strings.Contains(out, "0 problems") { // (across the two)
		t.Error(out)
	}
	runLyn(t, 0, "make", "Badge", dir, "--island")
	runLyn(t, 0, "ui:add", "DataTable", dir)
	runLyn(t, 0, "make:crud", "Task", dir, "--fields=title:string")
	// Refused, or replaced where it is
	for _, args := range [][]string{{"make", "Counter", dir}, {"ui:add", "DataTable", dir}, {"make:crud", "Task", dir, "--fields=title:string"}} {
		if out := runLyn(t, 1, args...); !strings.Contains(out, "exists") {
			t.Errorf("%v: %s", args, out)
		}
	}
	runLyn(t, 0, "make", "Stamp", dir)
	if err := os.Rename(filepath.Join(dir, "ui/components/stamp.lgo"), filepath.Join(dir, "ui/components/stamp.lyng")); err != nil {
		t.Fatal(err)
	}
	runLyn(t, 0, "make", "Stamp", dir, "--force")
	runLyn(t, 0, "ui:export", filepath.Join(dir, "ui/components/badge.lgo"), filepath.Join(dir, "b.lyn-ui.json"))
	runLyn(t, 0, "ui:install", filepath.Join(dir, "b.lyn-ui.json"), dir, "--force")
	want := []string{"ui/components/badge.lgo", "ui/components/counter.lyng", "ui/components/data_table.lgo", "ui/components/stamp.lyng", "ui/pages/index.lgo", "ui/pages/layout.lgo", "ui/pages/not_found.lgo", "ui/pages/tasks/index.lgo"}
	if got := sourcesIn(t, dir); !slices.Equal(got, want) {
		t.Errorf("%v", got)
	}
	if out := runLyn(t, 0, "check", dir); !strings.Contains(out, "0 problems") {
		t.Error(out)
	}
	// Each file has generated code of its own; a rename leaves nothing of the old one
	gen := func() (files []string) {
		t.Helper()
		runLyn(t, 0, "compile", dir)
		entries, _ := os.ReadDir(filepath.Join(dir, ".lyn-cache/gen/ui/components"))
		for _, e := range entries {
			files = append(files, e.Name())
		}
		return files
	}
	if got := gen(); !slices.Equal(got, []string{"badge_lgo.go", "counter_lyn.go", "data_table_lgo.go", "stamp_lyn.go"}) {
		t.Errorf("%v", got)
	}
	if err := os.Rename(filepath.Join(dir, "ui/components/badge.lgo"), filepath.Join(dir, "ui/components/badge.lyng")); err != nil {
		t.Fatal(err)
	}
	if got := gen(); !slices.Equal(got, []string{"badge_lyn.go", "counter_lyn.go", "data_table_lgo.go", "stamp_lyn.go"}) {
		t.Errorf("after the rename: %v", got)
	}
	// Studio and the editor's language server know them
	st := dev.NewStudio(dir, nil)
	if st != nil && st.RootDir == "" {
		t.Error("no studio")
	}
	page := filepath.Join(dir, "ui/pages/index.lgo")
	text, _ := os.ReadFile(page)
	if found := lsp.NewAnalyzer().Diagnostics("file://"+page, string(text)); len(found) != 0 {
		t.Errorf("%v", found)
	}
	if found := lsp.NewAnalyzer().Diagnostics("file://"+page, strings.Replace(string(text), "</section>", "</div>", 1)); len(found) == 0 {
		t.Error("a mistake in a .lgo file isn't shown")
	}
	line := slices.IndexFunc(strings.Split(string(text), "\n"), func(l string) bool { return strings.Contains(l, "<Counter ") })
	at := strings.Index(strings.Split(string(text), "\n")[line], "<Counter ") + 3
	if to := lsp.NewAnalyzer().Definition("file://"+page, string(text), line, at); to == nil || !strings.HasSuffix(to.URI, "/ui/components/counter.lyng") {
		b, _ := json.Marshal(to)
		t.Errorf("the definition of Counter: %s", b)
	}
	runLyn(t, 0, "clear", dir)
}

func TestReloadingSeesBothExtensions(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{"ui/a.lyng": "1", "ui/b.lgo": "1", "ui/c.txt": "1", "ui/.lgo": "1", "ui/b_lgo.go": "1"})
	print := func() string {
		hash, _ := dev.FingerprintFiles(dir, []string{".lyng", ".lgo", ".go"})
		return hash
	}
	before := print()
	writeTree(t, dir, map[string]string{"ui/c.txt": "2", "ui/.lgo": "2", "ui/b_lgo.go": "2"})
	if print() != before {
		t.Error("a file that is no source counts")
	}
	writeTree(t, dir, map[string]string{"ui/b.lgo": "2"})
	if print() == before {
		t.Error("a saved .lgo file isn't seen")
	}
}

func TestTheSameComponentInTwoFiles(t *testing.T) {
	page := func(name string) string {
		return "package pages\n\nimport \"github.com/lynjsx/lyn-go/lyn\"\n\nfunc init() {}\n\nfunc " + name + "(children lyn.Node) lyn.Node {\n\treturn (<p>x</p>)\n}\n"
	}
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{"go.mod": "module shop\n", "lyn.json": `{"sources":["ui"]}`,
		"ui/pages/about.lyng": page("About"), "ui/pages/about.lgo": page("About"), "ui/pages/layout.lyng": page("Layout"), "ui/pages/frame.lgo": page("Layout"),
		"ui/pages/not_found.lgo": page("NotFound"), "ui/pages/gone.lyng": page("NotFound"), "ui/pages/blog/about.lgo": strings.Replace(page("About"), "package pages", "package blog", 1)})
	res, _ := compiler.CompileProject(dir, false)
	var got []string
	for _, e := range res.Errors {
		if strings.Contains(e.Error(), "already") {
			got = append(got, e.File+": "+e.Message)
		}
	}
	slices.Sort(got)
	want := []string{
		"ui/pages/about.lyng: About is already declared in ui/pages/about.lgo.", "ui/pages/layout.lyng: Layout is already declared in ui/pages/frame.lgo.",
		"ui/pages/not_found.lgo: NotFound is already declared in ui/pages/gone.lyng.",
	}
	if len(got) != len(want) {
		t.Fatalf("%q", got)
	}
	for i := range want {
		if !strings.HasPrefix(got[i], want[i]) {
			t.Errorf("%q, want %q", got[i], want[i])
		}
	}
}
