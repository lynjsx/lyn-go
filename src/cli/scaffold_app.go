package cli

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"unicode"
)

// The files `lyn new` writes: the standard layout every Lyn port shares (docs/project-structure.md).
//
//	lyn.json, .env, .gitignore, go.mod, main.go, app/boot.go,
//	ui/pages/, ui/components/, public/, database/migrations/
//
// The presets differ only in what is in them.

// appTitle turns a folder name into the app's name: "my-shop" is "My Shop".
func appTitle(folder string) string {
	words := strings.FieldsFunc(folder, func(r rune) bool { return r == '-' || r == '_' || r == ' ' || r == '.' })
	for i, w := range words {
		r := []rune(w)
		r[0] = unicode.ToUpper(r[0])
		words[i] = string(r)
	}
	if len(words) == 0 {
		return "Lyn App"
	}
	return strings.Join(words, " ")
}

// newAppKey returns 32 random bytes as hex: APP_KEY, the secret for tokens and signed cookies.
func newAppKey() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic("lyn: no random numbers for APP_KEY: " + err.Error())
	}
	return hex.EncodeToString(b)
}

// jsonString is s as a JSON string, which is a Go string literal too.
func jsonString(s string) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false) // "Tea & Co" stays readable, and .env knows no \u escapes
	_ = enc.Encode(s)
	return strings.TrimSuffix(b.String(), "\n")
}

// appFiles returns every file of a new app for preset, by path relative to the app's folder.
func appFiles(folder, modName, preset string) map[string]string {
	name := appTitle(folder)
	withAuth := preset == "default" || preset == "saas"

	goMod := fmt.Sprintf("module %s\n\ngo 1.24\n", modName)
	if req, ok := lynGoRequirement(); ok {
		goMod += "\n" + req
	}
	files := map[string]string{
		"go.mod": goMod,
		"lyn.json": `{
  "name": ` + jsonString(name) + `,
  "sources": {
    "ui": ""
  },
  "pages": "ui/pages",
  "components": "ui/components",
  "extension": "lyng",
  "public": "public",
  "cache": ".lyn-cache",
  "navigation": "spa",
  "bootstrap": "app/boot.go",
  "database": "database/app.sqlite",
  "migrations": "database/migrations",
  "port": 8080
}
`,
		".env": `APP_NAME=` + jsonString(name) + `
APP_ENV=local
APP_KEY=` + newAppKey() + `
# The database: lyn.json's "database" (database/app.sqlite) unless these name another one
# DB_DRIVER=postgres
# DB_DSN=postgres://user:password@127.0.0.1:5432/app?sslmode=disable
`,
		".gitignore": `.env
.lyn-cache/
dist/
database/*.sqlite
database/*.sqlite-*
`,
		"main.go": `package main

import (
	"github.com/lynjsx/lyn-go/src/dev"

	"` + modName + `/app"
)

func main() {
	a := app.Boot()
	if a.Hot {
		dev.NewStudio(".", a)
	}
	a.MustRun()
}
`,
		"app/boot.go": bootFile(withAuth),
		"public/site.css": `body { margin: 0; font: 16px/1.6 system-ui, -apple-system, sans-serif; color: #1f2937; background: #fff; }
.site { max-width: 780px; margin: 0 auto; padding: 24px; }
nav { display: flex; gap: 16px; align-items: center; padding-bottom: 16px; border-bottom: 1px solid #e5e7eb; margin-bottom: 28px; }
nav a { color: #2563eb; text-decoration: none; font-weight: 500; }
button { font: inherit; padding: 6px 12px; border: 1px solid #d1d5db; border-radius: 6px; background: #f9fafb; cursor: pointer; }
input { font: inherit; padding: 6px 10px; border: 1px solid #d1d5db; border-radius: 6px; }
table { border-collapse: collapse; } td, th { padding: 4px 10px; border-bottom: 1px solid #e5e7eb; text-align: left; }
`,
		"ui/pages/not_found.lyng": `package pages

import "github.com/lynjsx/lyn-go/lyn"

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
		"ui/components/counter.lyng": `package components

import "github.com/lynjsx/lyn-go/lyn"

// Counter runs in the browser: clicking changes its state without a request to the server.
func Counter(label string) lyn.Node {
	count := lyn.State(0)

	return (
		<p>
			{label}: <strong>{count}</strong>
			{" "}<button onClick={() => count++}>+1</button>
		</p>
	)
}
`,
	}

	nav := []string{`<a href="/">Home</a>`}
	switch preset {
	case "default":
		nav = append(nav, `<a href="/dashboard">Dashboard</a>`)
	case "saas":
		nav = append(nav, `<a href="/dashboard">Dashboard</a>`, `<a href="/projects">Projects</a>`, `<a href="/settings">Settings</a>`)
	case "api":
		nav = append(nav, `<a href="/api/items">/api/items</a>`)
	}
	nav = append(nav, `<a href="/_lyn/studio">Studio</a>`, `<a href="/_lyn/admin">Admin</a>`)
	files["ui/pages/layout.lyng"] = `package pages

import "github.com/lynjsx/lyn-go/lyn"

func Layout(children lyn.Node) lyn.Node {
	lyn.PageTitle(` + jsonString(name) + `)
	lyn.PageHead(` + "`<link rel=\"stylesheet\" href=\"/site.css\">`" + `)

	return (
		<div class="site">
			<nav>
				` + strings.Join(nav, "\n\t\t\t\t") + `
			</nav>
			<main>{children}</main>
		</div>
	)
}
`
	files["ui/pages/index.lyng"] = `package pages

import (
	"strings"

	"github.com/lynjsx/lyn-go/lyn"
)

// SaveName is a server function: the button below calls it over /_lyn/rpc.
func SaveName(name string) string {
	return "Saved " + strings.ToUpper(name)
}

func Index() lyn.Node {
	lyn.PageTitle(` + jsonString("Home — "+name) + `)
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
			<Counter label="Clicks" />
		</section>
	)
}
`

	switch preset {
	case "minimal":
		files["database/migrations/.gitkeep"] = ""
	case "default":
		files["ui/pages/dashboard.lyng"] = dashboardPage
		files["database/migrations/20260101_000000_create_users.sql"] = usersMigration
	case "saas":
		files["ui/pages/dashboard.lyng"] = dashboardPage
		files["ui/pages/projects.lyng"] = projectsPage
		files["ui/pages/settings.lyng"] = settingsPage
		files["database/migrations/20260101_000000_create_users.sql"] = usersMigration
		files["database/migrations/20260101_000100_create_projects.sql"] = projectsMigration
	case "api":
		files["ui/api/items.lyng"] = itemsAPI
		files["database/migrations/20260101_000000_create_items.sql"] = itemsMigration
	}
	return files
}

func bootFile(withAuth bool) string {
	imports := `	"github.com/lynjsx/lyn-go/lyn"
`
	if withAuth {
		imports += `	"github.com/lynjsx/lyn-go/src/auth"
`
	}
	imports += `	"github.com/lynjsx/lyn-go/src/config"
	"github.com/lynjsx/lyn-go/src/db"
	// A SQLite driver for lyn.json's "database" (database/app.sqlite). lyn-go has no dependencies of its own,
	// so the app picks one: run   go get modernc.org/sqlite   and remove the // on the next line.
	// _ "modernc.org/sqlite"
`
	authCode := ""
	if withAuth {
		authCode = `
	// Sign-in: tokens and signed cookies use APP_KEY; //lyn:auth admin asks this gate
	if key := config.Env("APP_KEY"); len(key) >= 32 {
		auth.Default.TokenSecret = []byte(key)
	}
	auth.Default.DefineGate("admin", func(u *auth.User) bool { return u != nil && u.Role == "admin" })
	app.Enforcer = auth.Default
`
	}
	return `// Package app starts the app: .env, lyn.json, the database and auth. main.go calls Boot; so do tests and
// any other entry point (lyn.json's "bootstrap").
package app

import (
` + imports + `)

// Boot loads .env and lyn.json and connects what the app uses.
func Boot() *lyn.App {
	_ = config.LoadEnv(".env")
	app := lyn.FromConfig("lyn.json")

	// The database: DB_DRIVER and DB_DSN from .env when set, else lyn.json's "database" (SQLite).
	// lyn.json's "migrations" is the folder lyn migrate and Studio use.
	if driver, dsn := config.Env("DB_DRIVER"), config.Env("DB_DSN"); driver != "" && dsn != "" {
		db.Register(driver, dsn)
	}
	db.UseProject(app)
` + authCode + `
	return app
}
`
}

const dashboardPage = `package pages

import (
	"fmt"
	"log"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/db"
)

func Dashboard() lyn.Node {
	lyn.PageTitle("Dashboard")
	status := "No database yet: link a SQLite driver in app/boot.go, then run lyn migrate."
	if conn := db.Default(); conn != nil {
		if tables, err := conn.Tables(lyn.PageContext()); err == nil {
			status = fmt.Sprintf("The database has %d table(s). Browse them in Studio.", len(tables))
		} else {
			log.Printf("dashboard: %v", err) // (the reason is for you, not for every visitor)
			status = "The database can't be read. The terminal has the reason."
		}
	}

	return (
		<section>
			<h1>Dashboard</h1>
			<p>{status}</p>
			<p><a href="/_lyn/studio">Open Lyn Studio</a> · <a href="/_lyn/admin">Admin Console</a></p>
		</section>
	)
}
`

const projectsPage = `package pages

import (
	"context"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/db"
)

// projectNames lists the projects in the database (none without one).
func projectNames(ctx context.Context) []string {
	conn := db.Default()
	if conn == nil {
		return nil
	}
	rows, err := conn.Table("projects").OrderBy("name", "ASC").Get(ctx)
	if err != nil {
		return nil
	}
	names := []string{}
	for _, row := range rows {
		if n, ok := row["name"].(string); ok {
			names = append(names, n)
		}
	}
	return names
}

func Projects() lyn.Node {
	lyn.PageTitle("Projects")
	names := projectNames(lyn.PageContext())

	return (
		<section>
			<h1>Projects</h1>
			{len(names) == 0 ? <p>No projects yet. Run lyn migrate, then add rows in Studio's Database tab.</p> : nil}
			<ul>
				{lyn.Map(names, func(n string) lyn.Node {
					return <li>{n}</li>
				})}
			</ul>
		</section>
	)
}
`

const settingsPage = `package pages

import (
	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/config"
)

func Settings() lyn.Node {
	lyn.PageTitle("Settings")
	return (
		<section>
			<h1>Settings</h1>
			<p>App name: <strong>{config.Env("APP_NAME", "Lyn App")}</strong> (from .env)</p>
			<Counter label="Seats" />
		</section>
	)
}
`

const usersMigration = `-- up
CREATE TABLE IF NOT EXISTS users (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL,
    email TEXT NOT NULL UNIQUE,
    password_hash TEXT NOT NULL,
    role TEXT NOT NULL DEFAULT 'member',
    created_at TEXT
);

-- down
DROP TABLE IF EXISTS users;
`

const projectsMigration = `-- up
CREATE TABLE IF NOT EXISTS projects (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL,
    owner_id INTEGER,
    created_at TEXT
);

-- down
DROP TABLE IF EXISTS projects;
`

const itemsMigration = `-- up
CREATE TABLE IF NOT EXISTS items (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL,
    created_at TEXT
);

-- down
DROP TABLE IF EXISTS items;
`

const itemsAPI = `package api

import (
	"context"
	"net/http"
	"strings"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/db"
)

func items() (*db.Connection, error) {
	conn := db.Default()
	if conn == nil {
		return nil, lyn.NewRpcError("No database: link a SQLite driver in app/boot.go, then run lyn migrate", http.StatusServiceUnavailable)
	}
	return conn, nil
}

// ListItems answers GET /api/items with every item.
//
//lyn:route GET /api/items
func ListItems(ctx context.Context) ([]map[string]any, error) {
	conn, err := items()
	if err != nil {
		return nil, err
	}
	return conn.Table("items").OrderBy("id", "ASC").Get(ctx)
}

// CreateItem answers POST /api/items with the new item's name.
//
//lyn:route POST /api/items
func CreateItem(ctx context.Context, name string) (map[string]any, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, lyn.NewRpcError("name is required", http.StatusUnprocessableEntity)
	}
	conn, err := items()
	if err != nil {
		return nil, err
	}
	if _, err := conn.Table("items").Insert(ctx, map[string]any{"name": name}); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "name": name}, nil
}
`
