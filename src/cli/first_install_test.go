package cli

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/src/compiler"
	"github.com/lynjsx/lyn-go/src/ui"
)

// The steps that lyn new prints are run by a shell, word by word, up to the one that serves: a name with a space and a
// quote, and a minimal app, which needs no database.
func TestTheNextStepsWorkWhenTheyAreCopied(t *testing.T) {
	if goos == "windows" {
		t.Skip("a POSIX shell")
	}
	parent := t.TempDir()
	t.Chdir(parent)
	steps := func(args ...string) []string {
		t.Helper()
		out := runLyn(t, 0, append([]string{"new"}, args...)...)
		_, next, ok := strings.Cut(out, "\nNext:\n")
		if !ok {
			t.Fatal(out)
		}
		var lines []string
		for _, line := range strings.Split(next, "\n") {
			if !strings.HasPrefix(line, "  ") {
				break
			}
			lines = append(lines, strings.TrimSpace(line))
		}
		return lines
	}

	lines := steps("Ann's shop", "--minimal")
	if len(lines) != 2 || lines[0] != `cd 'Ann'\''s shop'` || lines[1] != "./dev" {
		t.Fatalf("%q", lines)
	}
	b, err := exec.Command("sh", "-c", lines[0]+" && ./dev check && ./dev version").CombinedOutput()
	if err != nil || !strings.Contains(string(b), "0 problems") {
		t.Errorf("%v %s", err, b)
	}

	// With a database: the driver's file is written by the printed line, and is Go. (The download needs the network)
	lines = steps("shop")
	if len(lines) != 5 || lines[2] != "go get modernc.org/sqlite" || lines[3] != "./dev migrate" || lines[4] != "./dev" {
		t.Fatalf("%q", lines)
	}
	if b, err := exec.Command("sh", "-c", lines[0]+" && "+lines[1]+" && gofmt -l app").CombinedOutput(); err != nil || len(b) > 0 {
		t.Errorf("%v %s", err, b)
	}
	if b, _ := os.ReadFile(filepath.Join(parent, "shop", "app", "sqlite.go")); string(b) != "package app\n\nimport _ \"modernc.org/sqlite\"\n" {
		t.Errorf("%q", b)
	}
	if out := runLyn(t, 0, "new", "service", "--api"); !strings.Contains(out, "curl http://127.0.0.1:8080/api/items") {
		t.Error(out)
	}
	for _, dir := range []string{"shop", "service"} {
		mod, _ := os.ReadFile(filepath.Join(dir, "go.mod"))
		if !regexp.MustCompile(`(?m)^go \d+\.\d+\.\d+$`).Match(mod) { // "go 1.24" is no release: an older Go can't fetch it
			t.Errorf("%s: %s", dir, mod)
		}
		if info, err := os.Stat(filepath.Join(dir, ".env")); err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("%s: .env is for its owner: %v %v", dir, info.Mode(), err)
		}
	}
}

func TestShellQuote(t *testing.T) {
	old := goos
	t.Cleanup(func() { goos = old })
	goos = "linux"
	for in, want := range map[string]string{"my-app": "my-app", "my shop": "'my shop'", "a'b": `'a'\''b'`, "-x": "./-x", "$HOME": "'$HOME'", "": "''", "café": "'café'"} {
		if got := shellQuote(in); got != want {
			t.Errorf("%q: %s", in, got)
		}
	}
	goos = "windows"
	for in, want := range map[string]string{`C:\apps\shop`: `C:\apps\shop`, "my shop": `"my shop"`} {
		if got := shellQuote(in); got != want {
			t.Errorf("%q: %s", in, got)
		}
	}
	dir := t.TempDir()
	if lynHere(dir) != "lyn" {
		t.Error("without a dev script")
	}
	writeTree(t, dir, map[string]string{"dev": "", "dev.cmd": ""})
	if got := lynHere(dir); got != `.\dev` {
		t.Error(got)
	}
	goos = "linux"
	if got := lynHere(dir); got != "./dev" {
		t.Error(got)
	}
}

// A mistyped option or command is named, with those there are, and nothing is written.
func TestUnknownOptionsAreRefused(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	for args, want := range map[string]string{
		"new shop --blog":               "lyn new has no option --blog: it has --preset= --ext=",
		"check --foo":                   "lyn check has no option --foo: it has --format=",
		"clear --all":                   "lyn clear has no option --all: it has none",
		"serve --port=abc":              `--port must be a number, not "abc"`,
		"serve --port=70000":            "--port must be a number",
		"dev --replicas -2":             "--replicas must be a number",
		"serve --port":                  "--port needs a value",
		"new shop --saas=yes":           "--saas takes no value",
		"make:page About --island":      "lyn make:page has no option --island",
		"make:crud Pet --colour=red":    "lyn make:crud has no option --colour",
		"make:crud Pet --auth --public": "exclude each other",
		"chekc":                         `Unknown command "chekc". lyn has: new serve check`,
		"make:page":                     "Usage: lyn make:page",
	} {
		if out := runLyn(t, 1, strings.Fields(args)...); !strings.Contains(out, want) || strings.Count(strings.TrimSpace(out), "\n") > 0 {
			t.Errorf("lyn %s: %s", args, out)
		}
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Errorf("written: %v", left)
	}
}

func TestAFolderWithoutAnApp(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	for _, args := range []string{"check", "list", "serve", "build", "migrate", "migrate:status", "split:plan", "make:page About", "make:component Card", "make:migration x",
		"make:model Pet", "make:crud Pet --fields=name:string", "ui:add Modal", "ui:install x.json", "schedule:list", "queue:work"} {
		if out := runLyn(t, 1, strings.Fields(args)...); !strings.HasPrefix(out, "There is no lyn.json in ") || !strings.Contains(out, " or above: lyn new my-app makes an app") {
			t.Errorf("lyn %s: %s", args, out)
		}
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Errorf("written: %v", left)
	}

	// Below the app's folder, the app is meant; a folder of source files alone goes on working
	writeTree(t, dir, map[string]string{"lyn.json": "{}", "docs/notes.txt": "x", "ui/pages/index.lyng": "package pages\n", ".hidden/x.lyng": "", "node_modules/x.lyng": ""})
	real, _ := filepath.EvalSymlinks(dir)
	for _, below := range []string{"docs", "ui/pages"} {
		t.Chdir(filepath.Join(dir, below))
		if got, err := appFolder("."); err != nil {
			t.Error(err)
		} else if got, _ = filepath.EvalSymlinks(got); got != real {
			t.Errorf("in %s: %s", below, got)
		}
	}
	if got, err := appFolder(filepath.Join(dir, "ui")); err != nil || got != filepath.Join(dir, "ui") {
		t.Errorf("%s %v", got, err)
	}
	loose := t.TempDir()
	writeTree(t, loose, map[string]string{"counter.lyng": ""})
	t.Chdir(loose)
	if got, err := appFolder("."); err != nil || got != "." {
		t.Errorf("%s %v", got, err)
	}
}

// check finds what only types tell, with the line of the .lyng file.
func TestCheckFindsWhatTypesTell(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "shop")
	runLyn(t, 0, "new", dir, "--minimal")
	page := "package pages\n\nimport \"github.com/lynjsx/lyn-go/lyn\"\n\nfunc Bad() lyn.Node {\n\treturn (<p>{nobody}</p>)\n}\n"
	writeTree(t, dir, map[string]string{"ui/pages/bad.lyng": page, "app/more.go": "package app\n\nvar n int = \"x\"\n"})
	out := runLyn(t, 1, "check", dir)
	for _, want := range []string{"ui/pages/bad.lyng:6:", "undefined: nobody", "app/more.go:3:", "problem(s)"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in %s", want, out)
		}
	}
	_ = os.Remove(filepath.Join(dir, "ui/pages/bad.lyng"))
	writeTree(t, dir, map[string]string{"app/more.go": "package app\n\nimport _ \"example.invalid/nothing\"\n"})
	if out := runLyn(t, 1, "check", dir); !strings.Contains(out, "example.invalid/nothing") {
		t.Error(out)
	}
	_ = os.Remove(filepath.Join(dir, "app/more.go"))
	if err := os.RemoveAll(filepath.Join(dir, ".lyn-cache")); err != nil {
		t.Fatal(err)
	}
	writeTree(t, dir, map[string]string{".lyn-cache": "a file"})
	if out := runLyn(t, 1, "check", dir); !strings.Contains(out, ".lyn-cache") {
		t.Error(out)
	}
	t.Setenv("PATH", t.TempDir())
	if out := runLyn(t, 0, "check", dir); !strings.Contains(out, "The types weren't checked") {
		t.Error(out)
	}
	res := &compiler.ProjectResult{}
	if err := checkTypes(t.TempDir(), res, io.Discard); err != nil || len(res.Errors) != 0 {
		t.Errorf("without a go.mod: %v %v", err, res.Errors)
	}
}

func TestMakePageAndAllComponents(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "shop")
	runLyn(t, 0, "new", dir, "--minimal")
	if out := runLyn(t, 0, "make:page", "about-us", dir); !strings.Contains(out, "Its address: http://127.0.0.1:8080/about-us") {
		t.Error(out)
	}
	if out := runLyn(t, 0, "make:page", "Team", dir); !strings.Contains(out, "8080/team") {
		t.Error(out)
	}
	if out := runLyn(t, 1, "make:page", "Team", dir); !strings.Contains(out, "already exists") {
		t.Error(out)
	}
	if out := runLyn(t, 1, "make:page", "../x", dir); !strings.Contains(out, "Go identifier") {
		t.Error(out)
	}
	if out := runLyn(t, 0, "ui:add", "--all", dir); strings.Count(out, "Installed") != len(ui.Catalog()) {
		t.Error(out)
	}
	if out := runLyn(t, 1, "ui:add", "--all", dir); strings.Count(out, "already exists") != len(ui.Catalog()) {
		t.Error(out)
	}
	if out := runLyn(t, 0, "check", dir); !strings.Contains(out, "0 problems") {
		t.Error(out)
	}
}

// make:crud ends with the steps that lead to the page and with who may open it.
func TestMakeCrudSaysHowToGetIn(t *testing.T) {
	saas := filepath.Join(t.TempDir(), "shop")
	runLyn(t, 0, "new", saas, "--saas")
	minimal := filepath.Join(t.TempDir(), "small")
	runLyn(t, 0, "new", minimal, "--minimal")
	for _, c := range []struct {
		dir  string
		args []string
		want []string
	}{
		{saas, []string{"Pet", "name:string", "age:int", "--auth"}, []string{"> app/sqlite.go\n", "  go get modernc.org/sqlite\n", "  ./dev migrate\n", "Then open http://127.0.0.1:8080/pets\n", "People who are signed in can open it: make an account at http://127.0.0.1:8080/register"}},
		{saas, []string{"Cat", "--fields=name", "age:int", "--ability=cats"}, []string{"People with the permission cats"}},
		{minimal, []string{"User", "--fields=name"}, []string{"no page /login"}},
		{minimal, []string{"Dog", "name:string"}, []string{"this app has no page /login", "--public"}},
		{minimal, []string{"Bird", "name:string", "--public"}, []string{"Anyone can open it."}},
	} {
		out := runLyn(t, 0, append(append([]string{"make:crud"}, c.args...), c.dir)...)
		for _, want := range c.want {
			if !strings.Contains(out, want) {
				t.Errorf("%v: no %q in %s", c.args, want, out)
			}
		}
	}
	page, _ := os.ReadFile(filepath.Join(minimal, "ui/pages/users/index.lyng"))
	if strings.Count(string(page), "//lyn:auth admin") != 4 {
		t.Errorf("the page of the accounts is for admins, and so is each function:\n%.1500s", page)
	}
}

// What can't be in the binary is named, and the app is built without it.
func TestBuildSaysWhatIsNotInTheBinary(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "shop")
	runLyn(t, 0, "new", dir, "--minimal")
	bin := filepath.Join(t.TempDir(), "shop")
	build := func() string { t.Helper(); return runLyn(t, 0, "build", dir, "--out="+bin) }
	if out := build(); strings.Contains(out, "to the server too") {
		t.Error(out)
	}
	old := maxEmbedded
	maxEmbedded = 10
	if out := build(); !strings.Contains(out, "Copy public to the server too") || !strings.Contains(out, "larger than") {
		t.Error(out)
	}
	maxEmbedded = old
	if err := os.Symlink("site.css", filepath.Join(dir, "public", "link.css")); err != nil {
		t.Fatal(err)
	}
	if out := build(); !strings.Contains(out, "public/link.css is no plain file") {
		t.Error(out)
	}
	_ = os.Remove(filepath.Join(dir, "public", "link.css"))
	writeTree(t, dir, map[string]string{"public/what?.txt": "x"})
	if out := build(); !strings.Contains(out, "doesn't take the name of public/what?.txt") {
		t.Error(out)
	}
	_ = os.Remove(filepath.Join(dir, "public", "what?.txt"))
	writeTree(t, dir, map[string]string{"public/sub/go.mod": "module x\n"})
	if out := build(); !strings.Contains(out, "public/sub has a go.mod") {
		t.Error(out)
	}
	res := &compiler.ProjectResult{OverlayPath: filepath.Join(t.TempDir(), "missing.json")}
	if _, _, err := embedFiles(dir, res); err == nil {
		t.Error("an overlay that can't be read")
	}
	blocked := t.TempDir()
	writeTree(t, blocked, map[string]string{"overlay.json": "{}", "build": "a file"})
	if _, _, err := embedFiles(dir, &compiler.ProjectResult{OverlayPath: filepath.Join(blocked, "overlay.json")}); err == nil {
		t.Error("a cache that can't be written")
	}
	if _, err := filesBelow(dir, filepath.Dir(dir), nil); err == nil {
		t.Error("a folder outside the app")
	}

	// An app that uses an older lyn-go, without lyn.Embed, still builds
	oldEmbeds := embeds
	embeds = func(string) bool { return false }
	t.Cleanup(func() { embeds = oldEmbeds })
	if out := build(); !strings.Contains(out, "too old") {
		t.Error(out)
	}
	embeds = func(string) bool { return true }
	if overlay, notes, err := embedFiles(t.TempDir(), &compiler.ProjectResult{OverlayPath: "as it was"}); overlay != "as it was" || notes != nil || err != nil {
		t.Errorf("nothing to embed: %s %v %v", overlay, notes, err)
	}
	if overlay, notes, _ := embedFiles("/a[b", &compiler.ProjectResult{OverlayPath: "as it was"}); overlay != "as it was" || len(notes) != 1 {
		t.Errorf("a folder that go:embed takes for a pattern: %s %v", overlay, notes)
	}
}
