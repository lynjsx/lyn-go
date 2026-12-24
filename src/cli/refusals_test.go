package cli

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/src/compiler"
	"github.com/lynjsx/lyn-go/src/scaffold"
)

// A file where a folder has to be, and a folder of lyn.json outside the app: each command says it and writes nothing else.
func TestCommandsSayWhatIsInTheWay(t *testing.T) {
	blocked := t.TempDir()
	writeTree(t, blocked, map[string]string{"lyn.json": "{}", "ui": "a file", "database": "a file", "models": "a file"})
	for _, args := range []string{"make:component Card", "make:migration add_x", "make:model Pet", "make:crud Pet --fields=name:string --public"} {
		if out := runLyn(t, 1, append(strings.Fields(args), blocked)...); strings.TrimSpace(out) == "" {
			t.Errorf("lyn %s says nothing", args)
		}
	}
	if err := ScaffoldApp(blocked, "default", ScaffoldOptions{Force: true}); err == nil {
		t.Error("an app over a file called ui")
	}
	outside := t.TempDir()
	writeTree(t, outside, map[string]string{"lyn.json": `{"migrations": "../elsewhere"}`})
	if out := runLyn(t, 1, "make:migration", "add_x", outside); strings.TrimSpace(out) == "" {
		t.Error("a folder outside the app")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(outside), "elsewhere")); err == nil {
		t.Error("written outside the app")
	}

	pages := filepath.Join(t.TempDir(), "pages")
	if got := projectFolder(filepath.Dir(pages), "pages"); got != filepath.Join("ui", "pages") {
		t.Error(got)
	}
	writeTree(t, filepath.Dir(pages), map[string]string{"lyn.json": `{"pages": "site"}`})
	if got := projectFolder(filepath.Dir(pages), "pages"); got != "site" {
		t.Error(got)
	}
}

func TestMakeCrudRefuses(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "shop")
	runLyn(t, 0, "new", dir, "--minimal")
	for args, want := range map[string]string{
		"9lives --fields=name": "9lives",
		"Pet --fields=":        "--fields is empty",
		"Pet --fields=a:money": "money",
	} {
		if out := runLyn(t, 1, append(append([]string{"make:crud"}, strings.Fields(args)...), dir)...); !strings.Contains(out, want) {
			t.Errorf("%s: %s", args, out)
		}
	}
	// Without --fields the columns are read by the app, through a file in the system's folder for them
	t.Setenv("TMPDIR", filepath.Join(dir, "nowhere"))
	t.Setenv("TMP", filepath.Join(dir, "nowhere"))
	if out := runLyn(t, 1, "make:crud", "Pet", dir); !strings.Contains(out, "nowhere") {
		t.Error(out)
	}
	if _, err := os.Stat(filepath.Join(dir, "ui", "pages", "pets")); err == nil {
		t.Error("a page was written")
	}
}

func TestWhoMayOpenAPage(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{"lyn.json": `{"port": 9000}`})
	for _, c := range []struct {
		res    scaffold.CrudResult
		public bool
		want   string
	}{
		{scaffold.CrudResult{Login: true}, true, "Anyone can open it"},
		{scaffold.CrudResult{}, false, "no page /login"},
		{scaffold.CrudResult{Login: true}, false, "http://127.0.0.1:9000/register"},
		{scaffold.CrudResult{Login: true, Ability: "admin"}, false, "UPDATE users SET role = 'admin'"},
		{scaffold.CrudResult{Login: true, Ability: "pets"}, false, "People with the permission pets"},
	} {
		if got := crudWayIn(dir, &c.res, c.public); !strings.Contains(got, c.want) {
			t.Errorf("no %q in %s", c.want, got)
		}
	}
}

// What the go command says without naming a line of a file is shown as it is.
func TestCheckOfABrokenModule(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{"lyn.json": "{}", "go.mod": "module shop\n\nnonsense\n", "main.go": "package main\n\nfunc main() {}\n"})
	res := &compiler.ProjectResult{}
	if err := checkTypes(dir, res, io.Discard); err == nil && len(res.Errors) == 0 {
		t.Error("a go.mod that can't be read")
	}
	writeTree(t, dir, map[string]string{"go.mod": "module shop\n\ngo 1.24\n", "main.go": "package main\n"})
	if err := checkTypes(dir, res, io.Discard); err == nil || !strings.Contains(err.Error(), "the app doesn't build") {
		t.Errorf("a program without a main: %v", err)
	}
}

func TestFoldersThatCannotBeRead(t *testing.T) {
	if os.Getuid() <= 0 {
		t.Skip("needs a user whom a file's mode binds")
	}
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{"public/closed/x.css": "x"})
	closed := filepath.Join(dir, "public", "closed")
	if err := os.Chmod(closed, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(closed, 0o755) })
	if _, err := filesBelow(dir, filepath.Join(dir, "public"), func(string) bool { return true }); !errors.Is(err, os.ErrPermission) {
		t.Errorf("%v", err)
	}
	if hasSources(filepath.Join(dir, "public")) {
		t.Error("no sources there")
	}
}
