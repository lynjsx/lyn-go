package cli

import (
	"fmt"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"unicode"

	"github.com/lynjsx/lyn-go/internal/source"
	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/scaffold"
)

// ScaffoldOptions tweaks scaffolding behaviour.
type ScaffoldOptions struct {
	// Force overwrites existing files instead of failing with ErrFileExists.
	Force bool
	// Extension is the ending of the app's source files (ScaffoldApp), without its dot: "lyng" (the default) or "lgo".
	Extension string
}

// ErrFileExists is returned (wrapped) when a scaffold target already exists and Force is off.
var ErrFileExists = scaffold.ErrFileExists

var (
	confinedPath = scaffold.ConfinedPath
	writeNewFile = scaffold.WriteNewFile
)

func forceOpt(opts []ScaffoldOptions) bool {
	for _, o := range opts {
		if o.Force {
			return true
		}
	}
	return false
}

// validateGoIdent rejects anything that is not a plain Go identifier (so names can never
// carry path separators, "..", or break the generated Go source).
func validateGoIdent(kind, name string) error {
	if !token.IsIdentifier(name) {
		return fmt.Errorf("invalid %s name %q: must be a Go identifier (letters, digits, _; no paths)", kind, name)
	}
	return nil
}

// ScaffoldApp creates a new Lyn Go application in dir. Existing files are never overwritten
// unless ScaffoldOptions{Force: true} is passed (nothing is written when any target exists).
func ScaffoldApp(dir, preset string, opts ...ScaffoldOptions) error {
	force := forceOpt(opts)
	abs, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	appName := filepath.Base(abs)
	if strings.IndexFunc(appName, unicode.IsControl) >= 0 {
		return fmt.Errorf("the go command can't build in a folder called %q: choose another name", appName)
	}
	modName := sanitizeModName(appName)

	if !validPreset(preset) {
		return fmt.Errorf("unknown preset %q: use default, minimal, api or saas", preset)
	}
	ext := source.Lyng
	for _, o := range opts {
		if o.Extension != "" {
			ext = "." + o.Extension
		}
	}
	if !slices.Contains(source.Extensions, ext) {
		return fmt.Errorf("unknown extension %q: Lyn Go's source files end in .lyng or .lgo", ext[1:])
	}
	files := map[string]string{}
	for rel, content := range appFiles(appName, modName, preset) {
		if source.Is(rel) {
			rel = source.Trim(rel) + ext
		}
		files[rel] = strings.ReplaceAll(content, source.Lyng+"</code>", ext+"</code>")
	}
	files["lyn.json"] = strings.Replace(files["lyn.json"], `"extension": "lyng"`, `"extension": "`+ext[1:]+`"`, 1)
	for rel, content := range map[string]string{
		"dev":     devScript,
		"dev.cmd": strings.ReplaceAll(devScriptWindows, "\n", "\r\n"), // cmd.exe needs CRLF to find labels reliably
		".vscode/launch.json": `{
  "version": "0.2.0",
  "configurations": [
    {
      "name": "Lyn: full stack (server + browser)",
      "type": "go",
      "request": "launch",
      "mode": "debug",
      "program": "${workspaceFolder}",
      "cwd": "${workspaceFolder}",
      "buildFlags": "-overlay=${workspaceFolder}/.lyn-cache/overlay.json",
      "env": {
        "LYN_ADDR": "127.0.0.1:8090",
        "LYN_HOT": "1"
      },
      "preLaunchTask": "lyn compile",
      "serverReadyAction": {
        "pattern": "Lyn listening on (https?://\\S+)",
        "action": "startDebugging",
        "name": "Lyn: browser for full stack"
      }
    },
    {
      "name": "Lyn: server only",
      "type": "go",
      "request": "launch",
      "mode": "debug",
      "program": "${workspaceFolder}",
      "cwd": "${workspaceFolder}",
      "buildFlags": "-overlay=${workspaceFolder}/.lyn-cache/overlay.json",
      "env": {
        "LYN_ADDR": "127.0.0.1:8090",
        "LYN_HOT": "1"
      },
      "preLaunchTask": "lyn compile"
    },
    {
      "name": "Lyn: browser only",
      "type": "chrome",
      "request": "launch",
      "url": "http://127.0.0.1:8080",
      "webRoot": "${workspaceFolder}",
      "sourceMapPathOverrides": {
        "file://*": "${workspaceFolder}/*"
      },
      "preLaunchTask": "lyn serve",
      "skipFiles": [
        "**/_lyn/**"
      ]
    },
    {
      "name": "Lyn: browser for full stack",
      "type": "chrome",
      "request": "launch",
      "url": "http://127.0.0.1:8090",
      "webRoot": "${workspaceFolder}",
      "sourceMapPathOverrides": {
        "file://*": "${workspaceFolder}/*"
      },
      "presentation": {
        "hidden": true
      },
      "skipFiles": [
        "**/_lyn/**"
      ]
    }
  ]
}
`,
		".vscode/tasks.json": `{
  "version": "2.0.0",
  "tasks": [
    {
      "label": "lyn compile",
      "type": "shell",
      "command": "lyn compile .",
      "options": {
        "cwd": "${workspaceFolder}",
        "env": {
          "PATH": "${env:HOME}/go/bin:${env:PATH}"
        }
      },
      "problemMatcher": [],
      "presentation": {
        "reveal": "silent",
        "clear": true
      }
    },
    {
      "label": "lyn serve",
      "type": "shell",
      "command": "lyn serve --reuse",
      "options": {
        "cwd": "${workspaceFolder}",
        "env": {
          "PATH": "${env:HOME}/go/bin:${env:PATH}"
        }
      },
      "isBackground": true,
      "problemMatcher": {
        "owner": "lyn",
        "pattern": {
          "regexp": "^(__lyn_none__)(\\d+)(.*)$",
          "file": 1,
          "line": 2,
          "message": 3
        },
        "background": {
          "activeOnStart": true,
          "beginsPattern": "^__lyn_none__$",
          "endsPattern": "Lyn dev server (already )?running at"
        }
      }
    }
  ]
}
`,
		".vscode/settings.json": `{
  "debug.allowBreakpointsEverywhere": true
}
`,
	} {
		files[rel] = content
	}

	if !force {
		entries, _ := os.ReadDir(abs)
		for _, e := range entries {
			if e.Name() != ".git" && e.Name() != ".DS_Store" {
				return fmt.Errorf("%s isn't empty (it has %s), choose another folder name: %w", abs, e.Name(), ErrFileExists)
			}
		}
	}

	rels := make([]string, 0, len(files))
	for rel := range files {
		rels = append(rels, rel)
	}
	sort.Strings(rels)
	for _, rel := range rels {
		full := filepath.Join(abs, filepath.FromSlash(rel))
		if there := source.Existing(full); source.Is(full) && there != "" {
			full = there // never a second file with the same page
		}
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return err
		}
		if err := writeNewFile(full, []byte(files[rel]), force); err != nil {
			return err
		}
	}
	return os.Chmod(filepath.Join(abs, "dev"), 0o755)
}

// projectFolder is lyn.json's components, pages or migrations folder of the project in dir, relative to dir (the
// standard ui/components, ui/pages and database/migrations when lyn.json doesn't say).
func projectFolder(dir, key string) string {
	abs, err := filepath.Abs(dir)
	if err != nil {
		abs = dir
	}
	cfg, _ := lyn.ReadProjectConfig(filepath.Join(abs, "lyn.json"))
	app := &lyn.App{BaseDir: abs, Config: cfg}
	folder := app.MigrationsDir()
	switch key {
	case "components":
		folder = app.ComponentsDir()
	case "pages":
		folder = filepath.Join(abs, "ui", "pages")
		if filepath.IsAbs(cfg.Pages) {
			folder = cfg.Pages
		} else if cfg.Pages != "" {
			folder = filepath.Join(abs, filepath.FromSlash(cfg.Pages))
		}
	}
	if rel, err := filepath.Rel(abs, folder); err == nil {
		return rel
	}
	return folder
}

// componentFolder is the project folder that a component name's folders start from, and those left under it.
func componentFolder(projectDir string, folders []string) (root string, rest []string) {
	root = projectFolder(projectDir, "components")
	for _, dir := range []string{root, projectFolder(projectDir, "pages")} {
		own := strings.Split(filepath.ToSlash(dir), "/")
		for n := min(len(folders), len(own)); n > 0; n-- {
			if strings.EqualFold(strings.Join(folders[:n], "/"), strings.Join(own[len(own)-n:], "/")) {
				return dir, folders[n:]
			}
		}
	}
	if len(folders) > 0 && dirNamed(filepath.Join(projectDir, "ui"), folders[0]) {
		return "ui", folders
	}
	return root, folders
}

// dirNamed reports whether dir has a folder spelled exactly name (a disk may take another case for the same).
func dirNamed(dir, name string) bool {
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if e.Name() == name {
			return true
		}
	}
	return false
}

func validPreset(p string) bool {
	switch p {
	case "default", "minimal", "api", "saas":
		return true
	}
	return false
}

// ScaffoldComponent generates a new `.lyng` component file in lyn.json's "components" folder (default
// ui/components). namePath is `Name` or `Folder/Name` (nested folders allowed); every segment must be a Go
// identifier. `components/Name` and `pages/Name` mean lyn.json's folders themselves (also as ui/pages/Name), and a
// folder that ui/ has already is used where it is; any other goes under the components folder. New folders are
// lowercase, as the package they hold.
func ScaffoldComponent(projectDir, namePath string, island bool, opts ...ScaffoldOptions) (string, error) {
	compName := namePath[strings.LastIndex(strings.TrimRight(filepath.ToSlash(namePath), "/"), "/")+1:]
	compName = strings.TrimRight(compName, "/")
	return scaffoldNode(projectDir, namePath, func(pkg string) string {
		if island {
			return fmt.Sprintf(`package %s

import "github.com/lynjsx/lyn-go/lyn"

func %s() lyn.Node {
	count := lyn.State(0)

	return (
		<div>
			<p>Count: {count}</p>
			<button onClick={() => count++}>Increment</button>
		</div>
	)
}
`, pkg, compName)
		}
		return fmt.Sprintf(`package %s

import "github.com/lynjsx/lyn-go/lyn"

func %s(title string) lyn.Node {
	return (
		<section>
			<h2>{title}</h2>
		</section>
	)
}
`, pkg, compName)
	}, opts)
}

// scaffoldNode writes the file of one component: content gets its package's name.
func scaffoldNode(projectDir, namePath string, content func(pkg string) string, opts []ScaffoldOptions) (string, error) {
	parts := strings.Split(strings.Trim(filepath.ToSlash(namePath), "/"), "/")
	for _, p := range parts {
		if err := validateGoIdent("component path segment", p); err != nil {
			return "", err
		}
	}
	compName := parts[len(parts)-1]
	compRoot, folders := componentFolder(projectDir, parts[:len(parts)-1])
	subDir := ""
	for _, f := range folders {
		if !dirNamed(filepath.Join(projectDir, compRoot, subDir), f) {
			f = strings.ToLower(f)
		}
		subDir = filepath.Join(subDir, f)
	}
	pkg := strings.ToLower(filepath.Base(filepath.Join(compRoot, subDir)))
	if token.IsKeyword(pkg) {
		return "", fmt.Errorf("a package can't be called %s, which is a word of Go: choose another folder name", pkg)
	}
	cfg, _ := lyn.ReadProjectConfig(filepath.Join(projectDir, "lyn.json"))
	fileName := strings.ToLower(compName) + cfg.FileExt()
	outDir, err := confinedPath(projectDir, compRoot, subDir)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return "", err
	}
	outPath := filepath.Join(outDir, fileName)
	if there := source.Existing(outPath); there != "" {
		outPath = there // whichever ending it has: never a second file with the same component
	}

	if err := writeNewFile(outPath, []byte(content(pkg)), forceOpt(opts)); err != nil {
		return "", err
	}
	return outPath, nil
}

// ScaffoldMigration writes a timestamped `.sql` migration file into lyn.json's "migrations" folder
// (default database/migrations).
func ScaffoldMigration(projectDir, name string, opts ...ScaffoldOptions) (string, error) {
	migDir, err := confinedPath(projectDir, projectFolder(projectDir, "migrations"))
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(migDir, 0o755); err != nil {
		return "", err
	}
	stamp := scaffold.MigrationStamp(migDir)
	fileName := fmt.Sprintf("%s_%s.sql", stamp, sanitizeModName(name))
	outPath := filepath.Join(migDir, fileName)
	content := `-- up
CREATE TABLE IF NOT EXISTS items (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL,
    created_at TEXT
);

-- down
DROP TABLE IF EXISTS items;
`
	if err := writeNewFile(outPath, []byte(content), forceOpt(opts)); err != nil {
		return "", err
	}
	return outPath, nil
}

// scaffoldGoFile validates name as a Go identifier, creates subdir inside projectDir and
// writes content to <subdir>/<lower(name)>.go without overwriting (unless forced).
func scaffoldGoFile(projectDir, kind, name string, subdir []string, content string, opts []ScaffoldOptions) (string, error) {
	if err := validateGoIdent(kind, name); err != nil {
		return "", err
	}
	dir, err := confinedPath(projectDir, subdir...)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	outPath, err := confinedPath(dir, strings.ToLower(name)+".go")
	if err != nil {
		return "", err
	}
	return outPath, writeNewFile(outPath, []byte(content), forceOpt(opts))
}

// ScaffoldModel generates a Go model + Repo[T] file under models/.
func ScaffoldModel(projectDir, name string, opts ...ScaffoldOptions) (string, error) {
	table := scaffold.TableName(name)
	content := fmt.Sprintf(`package models

import "github.com/lynjsx/lyn-go/src/db"

type %s struct {
	ID        int64  `+"`json:\"id\"`"+`
	Name      string `+"`json:\"name\" validate:\"required|min:2\"`"+`
	CreatedAt string `+"`json:\"created_at\"`"+`
	UpdatedAt string `+"`json:\"updated_at\"`"+`
}

func %sRepo(conn *db.Connection) *db.Repo[%s] {
	r := db.NewRepo[%s](conn, %q)
	r.Fillable = []string{"name"}
	return r
}
`, name, name, name, name, table)
	return scaffoldGoFile(projectDir, "model", name, []string{"models"}, content, opts)
}

// ScaffoldJob generates a background queue job struct + registration under jobs/.
func ScaffoldJob(projectDir, name string, opts ...ScaffoldOptions) (string, error) {
	content := fmt.Sprintf(`package jobs

import (
	"context"

	"github.com/lynjsx/lyn-go/src/queue"
)

type %s struct {
	ID string `+"`json:\"id\"`"+`
}

func init() {
	queue.Register(%q, func(ctx context.Context, job %s) error {
		// TODO: handle background job
		return nil
	})
}
`, name, name, name)
	return scaffoldGoFile(projectDir, "job", name, []string{"jobs"}, content, opts)
}

// ScaffoldWorkflow generates a durable step-journaled workflow under workflows/.
func ScaffoldWorkflow(projectDir, name string, opts ...ScaffoldOptions) (string, error) {
	content := fmt.Sprintf(`package workflows

import (
	"context"

	"github.com/lynjsx/lyn-go/src/workflow"
)

type %sInput struct {
	ID string `+"`json:\"id\"`"+`
}

func init() {
	workflow.Register(%q, func(wf *workflow.Run, in %sInput) error {
		_, err := workflow.Step(wf, "initial-step", func(ctx context.Context) (string, error) {
			return "done:" + in.ID, nil
		})
		return err
	})
}
`, name, name, name)
	return scaffoldGoFile(projectDir, "workflow", name, []string{"workflows"}, content, opts)
}

// ScaffoldMail generates a mailer helper under mailers/.
func ScaffoldMail(projectDir, name string, opts ...ScaffoldOptions) (string, error) {
	content := fmt.Sprintf(`package mailers

import "github.com/lynjsx/lyn-go/src/mail"

func %s(to, subject string) *mail.Message {
	return mail.New().
		AddTo(to).
		SetSubject(subject).
		SetText("Hello from Lyn-Go!")
}
`, name)
	return scaffoldGoFile(projectDir, "mail", name, []string{"mailers"}, content, opts)
}

// ScaffoldSeeder generates a database seeder under database/seeders/.
func ScaffoldSeeder(projectDir, name string, opts ...ScaffoldOptions) (string, error) {
	content := fmt.Sprintf(`package seeders

import (
	"context"

	"github.com/lynjsx/lyn-go/src/db"
)

func %s() db.Seeder {
	return db.SeederFunc{
		SeederName: %q,
		Fn: func(ctx context.Context, conn *db.Connection) error {
			// TODO: seed initial rows
			return nil
		},
	}
}
`, name, name)
	return scaffoldGoFile(projectDir, "seeder", name, []string{"database", "seeders"}, content, opts)
}

func sanitizeModName(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "lynapp"
	}
	return b.String()
}
