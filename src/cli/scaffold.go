package cli

import (
	"errors"
	"fmt"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// ScaffoldOptions tweaks scaffolding behaviour.
type ScaffoldOptions struct {
	// Force overwrites existing files instead of failing with ErrFileExists.
	Force bool
}

// ErrFileExists is returned (wrapped) when a scaffold target already exists and Force is off.
var ErrFileExists = errors.New("file already exists (use --force to overwrite)")

func forceOpt(opts []ScaffoldOptions) bool {
	for _, o := range opts {
		if o.Force {
			return true
		}
	}
	return false
}

// writeNewFile creates path exclusively (O_CREATE|O_EXCL) unless force is set.
func writeNewFile(path string, content []byte, force bool) error {
	flags := os.O_WRONLY | os.O_CREATE | os.O_EXCL
	if force {
		flags = os.O_WRONLY | os.O_CREATE | os.O_TRUNC
	}
	f, err := os.OpenFile(path, flags, 0o644)
	if err != nil {
		if errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("%s: %w", path, ErrFileExists)
		}
		return err
	}
	_, werr := f.Write(content)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	return werr
}

// validateGoIdent rejects anything that is not a plain Go identifier (so names can never
// carry path separators, "..", or break the generated Go source).
func validateGoIdent(kind, name string) error {
	if !token.IsIdentifier(name) {
		return fmt.Errorf("invalid %s name %q: must be a Go identifier (letters, digits, _; no paths)", kind, name)
	}
	return nil
}

// confinedPath joins rel onto root and guarantees the result stays inside root.
func confinedPath(root string, rel ...string) (string, error) {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	full := filepath.Join(append([]string{absRoot}, rel...)...)
	r, err := filepath.Rel(absRoot, full)
	if err != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) || filepath.IsAbs(r) {
		return "", fmt.Errorf("refusing to write outside the project: %s", full)
	}
	return full, nil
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
	modName := sanitizeModName(appName)

	dirs := []string{
		filepath.Join(abs, "public"),
		filepath.Join(abs, "ui", "pages"),
	}
	if preset == "saas" || preset == "default" {
		dirs = append(dirs, filepath.Join(abs, "database", "migrations"))
	}
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}

	files := map[string]string{
		"go.mod": fmt.Sprintf("module %s\n\ngo 1.24\n\nrequire github.com/lyn-framework/lyn-go v0.1.0\n", modName),
		"lyn.json": `{
  "sources": {
    "ui": ""
  },
  "cache": ".lyn-cache",
  "navigation": "spa"
}
`,
		"main.go": `package main

import (
	"github.com/lyn-framework/lyn-go/src/config"
	"github.com/lyn-framework/lyn-go/src/dev"
	"github.com/lyn-framework/lyn-go/lyn"
)

func main() {
	_ = config.LoadEnv(".env")
	app := lyn.FromConfig("lyn.json")
	if app.Hot {
		dev.NewStudio(".", app)
	}
	app.MustRun()
}
`,
		"public/site.css": `body { margin: 0; font: 16px/1.6 system-ui, -apple-system, sans-serif; color: #1f2937; background: #fff; }
.site { max-width: 780px; margin: 0 auto; padding: 24px; }
nav { display: flex; gap: 16px; align-items: center; padding-bottom: 16px; border-bottom: 1px solid #e5e7eb; margin-bottom: 28px; }
nav a { color: #2563eb; text-decoration: none; font-weight: 500; }
button { font: inherit; padding: 6px 12px; border: 1px solid #d1d5db; border-radius: 6px; background: #f9fafb; cursor: pointer; }
input { font: inherit; padding: 6px 10px; border: 1px solid #d1d5db; border-radius: 6px; }
`,
		"ui/pages/layout.lyng": `package pages

import "github.com/lyn-framework/lyn-go/lyn"

func Layout(children lyn.Node) lyn.Node {
	lyn.PageTitle("` + appName + `")
	lyn.PageHead(` + "`<link rel=\"stylesheet\" href=\"/site.css\">`" + `)

	return (
		<div class="site">
			<nav>
				<a href="/">Home</a>
				<a href="/_lyn/studio">Studio</a>
			</nav>
			<main>{children}</main>
		</div>
	)
}
`,
		"ui/pages/index.lyng": `package pages

import (
	"strings"
	"github.com/lyn-framework/lyn-go/lyn"
)

func SaveName(name string) string {
	return "Saved " + strings.ToUpper(name)
}

func Index() lyn.Node {
	lyn.PageTitle("Home — ` + appName + `")
	name := lyn.State("")
	status := lyn.State("")

	return (
		<section>
			<h1>Hello, {name == "" ? "stranger" : name}!</h1>
			<p>Edit <code>ui/pages/index.lyng</code> and save to see hot reloading.</p>
			<p>
				<input value={name} onInput={(e) => name = e.target.value} placeholder="Your name" />
				{" "}
				<button onClick={() => status = SaveName(name)}>Save</button>
			</p>
			{status != "" ? <p>{status}</p> : nil}
		</section>
	)
}
`,
		"ui/pages/not_found.lyng": `package pages

import "github.com/lyn-framework/lyn-go/lyn"

func NotFound() lyn.Node {
	lyn.PageTitle("Not found")
	return (
		<section>
			<h1>Nothing here</h1>
			<p>There is no page at {lyn.PagePath()}. <a href="/">Go home</a></p>
		</section>
	)
}
`,
	}

	rels := make([]string, 0, len(files))
	for rel := range files {
		rels = append(rels, rel)
	}
	sort.Strings(rels)
	if !force {
		for _, rel := range rels {
			full := filepath.Join(abs, filepath.FromSlash(rel))
			if _, err := os.Lstat(full); err == nil {
				return fmt.Errorf("%s: %w", full, ErrFileExists)
			}
		}
	}
	for _, rel := range rels {
		full := filepath.Join(abs, filepath.FromSlash(rel))
		if err := writeNewFile(full, []byte(files[rel]), force); err != nil {
			return err
		}
	}
	return nil
}

// ScaffoldComponent generates a new `.lyng` component file. namePath is `Name` or
// `Folder/Name` (nested folders allowed); every segment must be a Go identifier.
func ScaffoldComponent(projectDir, namePath string, island bool, opts ...ScaffoldOptions) (string, error) {
	parts := strings.Split(strings.Trim(filepath.ToSlash(namePath), "/"), "/")
	for _, p := range parts {
		if err := validateGoIdent("component path segment", p); err != nil {
			return "", err
		}
	}
	compName := parts[len(parts)-1]
	subDir := ""
	pkg := "ui"
	if len(parts) > 1 {
		subDir = filepath.Join(parts[:len(parts)-1]...)
		pkg = strings.ToLower(parts[len(parts)-2])
	}
	fileName := strings.ToLower(compName) + ".lyng"
	outDir, err := confinedPath(projectDir, "ui", subDir)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return "", err
	}
	outPath := filepath.Join(outDir, fileName)

	var content string
	if island {
		content = fmt.Sprintf(`package %s

import "github.com/lyn-framework/lyn-go/lyn"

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
	} else {
		content = fmt.Sprintf(`package %s

import "github.com/lyn-framework/lyn-go/lyn"

func %s(title string) lyn.Node {
	return (
		<section>
			<h2>{title}</h2>
		</section>
	)
}
`, pkg, compName)
	}
	if err := writeNewFile(outPath, []byte(content), forceOpt(opts)); err != nil {
		return "", err
	}
	return outPath, nil
}

// ScaffoldMigration writes a timestamped `.sql` migration file under database/migrations.
func ScaffoldMigration(projectDir, name string, opts ...ScaffoldOptions) (string, error) {
	migDir, err := confinedPath(projectDir, "database", "migrations")
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(migDir, 0o755); err != nil {
		return "", err
	}
	stamp := time.Now().UTC().Format("20060102_150405")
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
	table := strings.ToLower(name) + "s"
	content := fmt.Sprintf(`package models

import "github.com/lyn-framework/lyn-go/src/db"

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

	"github.com/lyn-framework/lyn-go/src/queue"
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

	"github.com/lyn-framework/lyn-go/src/workflow"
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

import "github.com/lyn-framework/lyn-go/src/mail"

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

	"github.com/lyn-framework/lyn-go/src/db"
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
