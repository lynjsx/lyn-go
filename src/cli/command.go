package cli

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/lynjsx/lyn-go/internal/source"
	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/db"
	"github.com/lynjsx/lyn-go/src/scaffold"
)

// commandOptions has every option of the commands that read them here. An option that takes a value ends in "=", one
// whose value is a number in "=N". Commands that aren't listed pass their options on, to the app, go test or Delve.
var commandOptions = map[string][]string{
	"new":            {"--preset=", "--ext=", "--minimal", "--api", "--saas", "--force"},
	"check":          {"--format="},
	"list":           {"--json"},
	"compile":        {"--out-go=", "--out-js="},
	"build":          {"--out="},
	"serve":          {"--host=", "--port=N", "--root=", "--replicas=N", "--service=", "--no-hot", "--reuse", "--split"},
	"split:plan":     {"--replicas=N", "--port=N", "--json"},
	"clear":          {},
	"make:component": {"--island", "--force"},
	"make:page":      {"--force"},
	"make:migration": {"--force"},
	"make:model":     {"--force"},
	"make:job":       {"--force"},
	"make:workflow":  {"--force"},
	"make:mail":      {"--force"},
	"make:seeder":    {"--force"},
	"make:crud":      {"--fields=", "--ability=", "--public", "--auth", "--force"},
	"ui:list":        {},
	"ui:add":         {"--all", "--force"},
	"ui:export":      {},
	"ui:install":     {"--force"},
}

// commandAliases are second names of a command.
var commandAliases = map[string]string{"make": "make:component", "dev": "serve"}

// checkOptions refuses an option that cmd doesn't have, and a value that is missing or no number.
func checkOptions(cmd string, args []string) error {
	known, listed := commandOptions[cmd]
	if !listed {
		return nil
	}
	for i := 0; i < len(args); i++ {
		if !strings.HasPrefix(args[i], "-") {
			continue
		}
		name, value, given := strings.Cut(args[i], "=")
		at := slices.IndexFunc(known, func(o string) bool { n, _, _ := strings.Cut(o, "="); return n == name })
		if at < 0 {
			has := "it has none"
			if len(known) > 0 {
				names := make([]string, len(known))
				for i, o := range known {
					names[i] = strings.TrimSuffix(o, "N")
				}
				has = "it has " + strings.Join(names, " ")
			}
			return fmt.Errorf("lyn %s has no option %s: %s (see lyn help)", cmd, name, has)
		}
		_, kind, takes := strings.Cut(known[at], "=")
		switch {
		case !takes && given:
			return fmt.Errorf("%s takes no value (see lyn help)", name)
		case takes && !given:
			if i++; i >= len(args) {
				return fmt.Errorf("%s needs a value: %s=... (see lyn help)", name, name)
			}
			value = args[i]
		}
		if n, err := strconv.Atoi(value); kind == "N" && (err != nil || n < 0 || name == "--port" && n > 65535) {
			return fmt.Errorf("%s must be a number, not %q", name, value)
		}
	}
	return nil
}

// noAppError says that there is no app in a folder.
type noAppError struct{ dir string }

func (e noAppError) Error() string {
	return fmt.Sprintf("There is no lyn.json in %s or above: lyn new my-app makes an app", e.dir)
}

// failWith prints err and returns the exit code 1.
func failWith(stderr io.Writer, err error) int {
	if noApp := (noAppError{}); errors.As(err, &noApp) {
		fmt.Fprintln(stderr, noApp)
	} else {
		fmt.Fprintf(stderr, "Error: %v\n", err)
	}
	return 1
}

// appFolder returns the folder that a command works on: target when it holds an app (lyn.json, go.mod) or source files,
// or is a file. For the current folder, or one without any of these, the folder above with a lyn.json counts.
func appFolder(target string) (string, error) {
	info, err := os.Stat(target)
	if err != nil || !info.IsDir() || isFile(filepath.Join(target, "lyn.json")) || isFile(filepath.Join(target, "go.mod")) {
		return target, err
	}
	sources := hasSources(target)
	if sources && target != "." {
		return target, nil
	}
	abs, err := filepath.Abs(target)
	if err != nil {
		return "", err
	}
	for dir := filepath.Dir(abs); ; dir = filepath.Dir(dir) {
		if isFile(filepath.Join(dir, "lyn.json")) {
			return dir, nil
		}
		if dir == filepath.Dir(dir) {
			break
		}
	}
	if sources {
		return target, nil
	}
	return "", noAppError{abs}
}

func isFile(name string) bool {
	info, err := os.Stat(name)
	return err == nil && !info.IsDir()
}

var errFound = errors.New("found")

// hasSources reports whether there is a .lyng or .lgo file in dir or below it.
func hasSources(dir string) bool {
	return errors.Is(filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return nil
		case d.IsDir() && p != dir && (strings.HasPrefix(d.Name(), ".") || d.Name() == "node_modules"):
			return filepath.SkipDir
		case !d.IsDir() && source.Is(d.Name()):
			return errFound
		}
		return nil
	}), errFound)
}

// shellQuote quotes s for the shell when it has to be.
func shellQuote(s string) string {
	plain := func(r rune) bool {
		return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("/._-+:@%,", r)
	}
	if strings.HasPrefix(s, "-") {
		s = "./" + s
	}
	if goos == "windows" {
		if strings.IndexFunc(s, func(r rune) bool { return !plain(r) && r != '\\' }) < 0 {
			return s
		}
		return `"` + s + `"`
	}
	if s != "" && strings.IndexFunc(s, func(r rune) bool { return !plain(r) }) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

var goos = runtime.GOOS

// lynHere is how to run a lyn command inside the app in dir: its own ./dev script, else the lyn command.
func lynHere(dir string) string {
	switch {
	case goos == "windows" && isFile(filepath.Join(dir, "dev.cmd")):
		return `.\dev`
	case goos != "windows" && isFile(filepath.Join(dir, "dev")):
		return "./dev"
	}
	return "lyn"
}

// appAddress is where `lyn serve` shows the app in dir.
func appAddress(dir string) string {
	port := 8080
	if cfg, _ := lyn.ReadProjectConfig(filepath.Join(dir, "lyn.json")); cfg.Port > 0 {
		port = cfg.Port
	}
	return fmt.Sprintf("http://127.0.0.1:%d", port)
}

// ScaffoldPage writes a page: ui/pages/about.lyng with About, at /about. name may have folders, as ScaffoldComponent's.
func ScaffoldPage(projectDir, name string, opts ...ScaffoldOptions) (file, address string, err error) {
	parts := strings.Split(strings.Trim(filepath.ToSlash(name), "/"), "/")
	component := ""
	for _, word := range strings.Split(parts[len(parts)-1], "-") { // about-us is AboutUs
		if word != "" {
			component += strings.ToUpper(word[:1]) + word[1:]
		}
	}
	parts[len(parts)-1] = component
	name = "pages/" + strings.Join(parts, "/")
	file, err = scaffoldNode(projectDir, name, func(pkg string) string {
		return fmt.Sprintf(`package %s

import "github.com/lynjsx/lyn-go/lyn"

func %s() lyn.Node {
	lyn.PageTitle(%q)

	return (
		<section>
			<h1>%s</h1>
		</section>
	)
}
`, pkg, component, component, component)
	}, opts)
	if err != nil {
		return "", "", err
	}
	res, err := safeCompileProject(projectDir, false)
	if res == nil {
		return file, "", nil
	}
	for _, p := range res.Pages {
		if sameFile(filepath.Join(projectDir, filepath.FromSlash(p.Component.File)), file) || sameFile(p.Component.File, file) {
			address = p.Pattern
		}
	}
	return file, address, nil
}

func sameFile(a, b string) bool {
	x, err := os.Stat(a)
	if err != nil {
		return false
	}
	y, err := os.Stat(b)
	return err == nil && os.SameFile(x, y)
}

// crudWayIn says who may open the page that make:crud wrote, and how to become one of them.
func crudWayIn(dir string, res *scaffold.CrudResult, public bool) string {
	at := appAddress(dir)
	switch {
	case public:
		return "Anyone can open it. Careful: with --public anyone can read, change and delete these rows."
	case !res.Login:
		return "Visitors have to be signed in, and this app has no page /login: add a sign-in (docs/auth.md), or write the page for\n" +
			"everybody with --public --force."
	case res.Ability == "":
		return "People who are signed in can open it: make an account at " + at + "/register, or sign in at " + at + "/login."
	case res.Ability == "admin":
		return "Admins can open it. Make an account at " + at + "/register, then make it an admin: in Studio's SQL console (" + at +
			"/_lyn/studio)\nrun   UPDATE users SET role = 'admin' WHERE email = 'you@example.com'"
	}
	return "People with the permission " + res.Ability + " can open it: make an account at " + at + "/register, then give a role with that\n" +
		"permission to it in the Admin Console (" + at + "/_lyn/admin)."
}

// commandNames are the commands as the message for an unknown one lists them.
var commandNames = strings.Fields(`new serve check build clear migrate migrate:rollback migrate:status make:page make:component make:migration
	make:crud make:model make:seeder make:job make:workflow make:mail ui:list ui:add ui:export ui:install schedule:list schedule:run
	schedule:work queue:work queue:status queue:failed queue:retry split:plan list compile test cover debug lsp version help`)

// printNext says how to go on after lyn new: every line can be copied.
func printNext(w io.Writer, dir, preset string, knownVersion, tidyFailed bool) {
	fmt.Fprintf(w, "Created Lyn-Go app in %s\n\nNext:\n  cd %s\n", dir, shellQuote(dir))
	if !knownVersion {
		// This lyn binary can't tell which lyn-go it belongs to: let the go command pick the newest.
		fmt.Fprintf(w, "  go get %s@latest\n", lynGoModule)
	} else if tidyFailed {
		fmt.Fprintln(w, "  go mod tidy")
	}
	run := lynHere(dir)
	if preset != "minimal" {
		for _, step := range db.SQLiteSteps("") {
			fmt.Fprintf(w, "  %s\n", step)
		}
		fmt.Fprintf(w, "  %s migrate\n", run)
	}
	at := appAddress(dir)
	fmt.Fprintf(w, "  %s\n\nThen open %s (Lyn Studio: %s/_lyn/studio)\n", run, at, at)
	switch preset {
	case "default", "saas":
		fmt.Fprintf(w, "Make your account at %s/register\n", at)
	case "api":
		fmt.Fprintf(w, "Try the API:  curl %s/api/items\n", at)
	}
	if preset != "minimal" {
		fmt.Fprintln(w, "(The driver for SQLite is the app's own choice: lyn-go has no dependencies. For PostgreSQL or MySQL see .env and docs/db.md.)")
	}
}
