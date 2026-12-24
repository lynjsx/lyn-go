package cli

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"unicode"

	"github.com/lynjsx/lyn-go/src/db"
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

	goMod := fmt.Sprintf("module %s\n\ngo 1.24.0\n", modName)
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
build/
*.sqlite
*.sqlite-*
*.db
cover.out
__debug_bin*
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
		"app/boot.go": bootFile(modName, withAuth),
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
		files["ui/pages/dashboard.lyng"] = strings.ReplaceAll(dashboardPage, "MODULE", modName)
		files["database/migrations/2026_01_01_000000_create_users.sql"] = usersMigration
	case "saas":
		files["ui/pages/dashboard.lyng"] = strings.ReplaceAll(dashboardPage, "MODULE", modName)
		files["ui/pages/projects.lyng"] = projectsPage
		files["ui/pages/settings.lyng"] = strings.ReplaceAll(settingsPage, "MODULE", modName)
		files["database/migrations/2026_01_01_000000_create_users.sql"] = usersMigration
		files["database/migrations/2026_01_01_000100_create_projects.sql"] = projectsMigration
	case "api":
		files["ui/api/items.lyng"] = itemsAPI
		files["database/migrations/2026_01_01_000000_create_items.sql"] = itemsMigration
	}
	if withAuth {
		files["app/users/users.go"] = usersFile
		files["ui/pages/account.lyng"] = strings.ReplaceAll(accountPages, "MODULE", modName)
	}
	return files
}

func bootFile(modName string, withAuth bool) string {
	imports := `	"github.com/lynjsx/lyn-go/lyn"
`
	authCode := ""
	if withAuth {
		imports = `	"log"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
	"github.com/lynjsx/lyn-go/src/cache"
`
		authCode = `
	// Sign-in: the accounts are the users table (app/users), and a session lives in the database, so it outlasts a
	// restart. Tokens use APP_KEY; //lyn:auth admin asks this gate
	auth.Default.Provider = users.Store{}
	if conn := db.Default(); conn != nil {
		auth.DefaultSessions.Backend = cache.NewDatabaseStore(conn, "_lyn_sessions")
	} else if steps := db.MissingDriver(); steps != "" && !lyn.InConsole() {
		log.Println(steps)
	}
	if key := config.Env("APP_KEY"); len(key) >= 32 {
		auth.Default.TokenSecret = []byte(key)
	}
	auth.Default.DefineGate("admin", func(u *auth.User) bool { return u != nil && u.Role == "admin" })
	app.Enforcer = auth.Default
`
	}
	imports += `	"github.com/lynjsx/lyn-go/src/config"
	"github.com/lynjsx/lyn-go/src/db"
`
	if withAuth {
		imports += `
	"` + modName + `/app/users"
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
	// SQLite needs a driver, which is the app's own choice, as lyn-go has no dependencies. These two commands add it:
	//   ` + strings.Join(db.SQLiteSteps(""), "\n\t//   ") + `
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

// usersFile keeps the accounts in the users table.
const usersFile = `// Package users keeps the app's accounts in the users table (database/migrations). Boot gives it to auth.
package users

import (
	"context"
	"errors"
	"log"
	"net/http"
	"net/mail"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
	"github.com/lynjsx/lyn-go/src/db"
)

// Store finds accounts for auth: at the sign-in, and again at every request, so a deleted one is signed out at once.
type Store struct{}

// Ready is an error that says what to do when the app has no database, or no users table yet.
func Ready(ctx context.Context) error {
	conn := db.Default()
	if conn == nil {
		log.Println(db.MissingDriver())
		return lyn.NewRpcError("There is no database yet. The terminal says what to do.", http.StatusServiceUnavailable)
	}
	if _, err := conn.Table("users").Limit(1).Get(ctx); err != nil {
		log.Printf("users: %v (did you run the migrations? ./dev migrate)", err)
		return lyn.NewRpcError("The users table can't be read. Run the migrations: ./dev migrate", http.StatusServiceUnavailable)
	}
	return nil
}

func normal(email string) string { return strings.ToLower(strings.TrimSpace(email)) }

func find(ctx context.Context, column, value string) (*auth.User, error) {
	conn := db.Default()
	if conn == nil {
		return nil, errors.New("no database")
	}
	row, err := conn.Table("users").WhereEq(column, value).First(ctx)
	if err != nil || row == nil {
		return nil, err
	}
	return &auth.User{
		ID:           lyn.Str(row["id"]),
		Email:        lyn.Str(row["email"]),
		Name:         lyn.Str(row["name"]),
		Role:         lyn.Str(row["role"]),
		PasswordHash: lyn.Str(row["password_hash"]),
	}, nil
}

// FindByEmail returns nil without an error when nobody has that address.
func (Store) FindByEmail(email string) (*auth.User, error) {
	return find(context.Background(), "email", normal(email))
}

// FindByID returns nil without an error for an unknown ID.
func (Store) FindByID(id string) (*auth.User, error) { return find(context.Background(), "id", id) }

// UpdatePasswordHash stores a stronger hash of the same password, when auth has made one at a sign-in.
func (Store) UpdatePasswordHash(id, hash string) error {
	_, err := db.Default().Table("users").WhereEq("id", id).Update(context.Background(), map[string]any{"password_hash": hash})
	return err
}

// ListUsers lists accounts for Studio's "see the app as" menu while you develop.
func (Store) ListUsers() ([]*auth.User, error) {
	conn := db.Default()
	if conn == nil {
		return nil, nil
	}
	rows, err := conn.Table("users").OrderBy("id", "ASC").Limit(200).Get(context.Background())
	list := make([]*auth.User, 0, len(rows))
	for _, row := range rows {
		list = append(list, &auth.User{ID: lyn.Str(row["id"]), Email: lyn.Str(row["email"]), Name: lyn.Str(row["name"]), Role: lyn.Str(row["role"])})
	}
	return list, err
}

func wrong(message string) error { return lyn.NewRpcError(message, http.StatusUnprocessableEntity) }

// CheckName returns the name without spaces around it, or what is wrong with it.
func CheckName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > 100 {
		return "", wrong("Your name needs 1 to 100 characters.")
	}
	return name, nil
}

// Create makes an account with the role "member".
func Create(ctx context.Context, name, email, password string) (*auth.User, error) {
	if err := Ready(ctx); err != nil {
		return nil, err
	}
	name, err := CheckName(name)
	if err != nil {
		return nil, err
	}
	email = normal(email)
	if at, err := mail.ParseAddress(email); err != nil || at.Address != email || len(email) > 200 {
		return nil, wrong("Enter an email address, such as you@example.com.")
	}
	if utf8.RuneCountInString(password) < 8 || len(password) > 1000 {
		return nil, wrong("The password needs at least 8 characters.")
	}
	// First the hash, which takes the time: the answer is as slow for an address that has an account as for a new one.
	hash, err := auth.HashPassword(password)
	if err != nil {
		return nil, err
	}
	_, inserr := db.Default().Table("users").Insert(ctx, map[string]any{
		"name": name, "email": email, "password_hash": hash, "role": "member",
		"created_at": db.Default().TimeValue(time.Now()),
	})
	u, err := find(ctx, "email", email)
	switch {
	case err != nil:
		return nil, err
	case u != nil && u.PasswordHash != hash: // the column is UNIQUE: somebody has it already
		return nil, wrong("An account can't be made with this address. Sign in, or use another one.")
	case inserr != nil:
		return nil, inserr
	}
	return u, nil
}

// Rename changes the name of an account.
func Rename(ctx context.Context, id, name string) (string, error) {
	name, err := CheckName(name)
	if err != nil {
		return "", err
	}
	_, err = db.Default().Table("users").WhereEq("id", id).Update(ctx, map[string]any{"name": name})
	return name, err
}
`

const accountPages = `package pages

import (
	"context"
	"strings"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"

	"MODULE/app/users"
)

// SignUp makes an account and signs it in.
//
//lyn:ratelimit 5 60
func SignUp(ctx context.Context, name, email, password string) (bool, error) {
	u, err := users.Create(ctx, name, email, password)
	if err != nil {
		return false, err
	}
	auth.Default.Login(lyn.ResponseWriter(ctx), lyn.Request(ctx), u)
	return true, nil
}

// SignIn checks the address and the password. The answer and the time it takes are the same for a wrong password and
// for an address without an account.
//
//lyn:ratelimit 10 60
func SignIn(ctx context.Context, email, password string) (bool, error) {
	if err := users.Ready(ctx); err != nil {
		return false, err
	}
	w := lyn.ResponseWriter(ctx)
	// Also at most 10 tries for one account in 15 minutes, from wherever they come
	if err := auth.Default.RateLimiter.Hit(w, "signin:"+strings.ToLower(strings.TrimSpace(email)), 10, 15*60); err != nil {
		return false, err
	}
	_, err := auth.Default.Attempt(w, lyn.Request(ctx), email, password)
	return err == nil, err
}

// SignOut ends the session.
func SignOut(ctx context.Context) bool {
	auth.Default.Logout(lyn.ResponseWriter(ctx), lyn.Request(ctx))
	return true
}

// Login is the page /login.
func Login() lyn.Node {
	lyn.PageTitle("Sign in")
	email := lyn.State("")
	password := lyn.State("")
	problem := lyn.State("")
	if auth.Default.User(lyn.PageRequest()) != nil {
		lyn.PageRedirect("/dashboard")
	}
	return (
		<section>
			<h1>Sign in</h1>
			<form onSubmit={(e) => {
				e.preventDefault()
				_, err := SignIn(email, password)
				if err != nil {
					problem = err.Error()
					return
				}
				lyn.Navigate("/dashboard")
			}}>
				<p><label>Email<br /><input type="email" value={email} onInput={(e) => email = e.target.value} autocomplete="email" required={true} /></label></p>
				<p><label>Password<br /><input type="password" value={password} onInput={(e) => password = e.target.value} autocomplete="current-password" required={true} /></label></p>
				<button type="submit">Sign in</button>
			</form>
			{problem != "" ? <p role="alert">{problem}</p> : nil}
			<p>New here? <a href="/register">Make an account</a></p>
		</section>
	)
}

// Register is the page /register.
func Register() lyn.Node {
	lyn.PageTitle("Make an account")
	name := lyn.State("")
	email := lyn.State("")
	password := lyn.State("")
	problem := lyn.State("")
	if auth.Default.User(lyn.PageRequest()) != nil {
		lyn.PageRedirect("/dashboard")
	}
	return (
		<section>
			<h1>Make an account</h1>
			<form onSubmit={(e) => {
				e.preventDefault()
				_, err := SignUp(name, email, password)
				if err != nil {
					problem = err.Error()
					return
				}
				lyn.Navigate("/dashboard")
			}}>
				<p><label>Your name<br /><input type="text" value={name} onInput={(e) => name = e.target.value} autocomplete="name" required={true} /></label></p>
				<p><label>Email<br /><input type="email" value={email} onInput={(e) => email = e.target.value} autocomplete="email" required={true} /></label></p>
				<p><label>Password (at least 8 characters)<br /><input type="password" value={password} onInput={(e) => password = e.target.value} autocomplete="new-password" required={true} /></label></p>
				<button type="submit">Make an account</button>
			</form>
			{problem != "" ? <p role="alert">{problem}</p> : nil}
			<p>You have one? <a href="/login">Sign in</a></p>
		</section>
	)
}
`

const dashboardPage = `package pages

import (
	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
)

// Dashboard is for people who are signed in; others are sent to /login.
//
//lyn:auth redirect=/login
func Dashboard() lyn.Node {
	lyn.PageTitle("Dashboard")
	u := auth.Default.User(lyn.PageRequest())

	return (
		<section>
			<h1>Welcome, {u.Name}!</h1>
			<p>You are signed in as {u.Email}.</p>
			<p><button onClick={() => {
				SignOut()
				lyn.Navigate("/login")
			}}>Sign out</button></p>
		</section>
	)
}
`

const projectsPage = `package pages

import (
	"context"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
	"github.com/lynjsx/lyn-go/src/db"
)

// Project is one row of the projects table.
type Project struct {
	ID   string ` + "`json:\"id\"`" + `
	Name string ` + "`json:\"name\"`" + `
}

// myProjects lists the projects of the person who is signed in. The functions below ask for a sign-in themselves, as the
// browser can call them without the page, and each one looks only at rows with this person's owner_id.
func myProjects(ctx context.Context) ([]Project, error) {
	list := []Project{}
	rows, err := db.Default().Table("projects").WhereEq("owner_id", auth.Default.User(lyn.Request(ctx)).ID).OrderBy("name", "ASC").Get(ctx)
	for _, row := range rows {
		list = append(list, Project{ID: lyn.Str(row["id"]), Name: lyn.Str(row["name"])})
	}
	return list, err
}

// AddProject makes a project of the person who is signed in.
//
//lyn:auth
func AddProject(ctx context.Context, name string) ([]Project, error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > 100 {
		return nil, lyn.NewRpcError("The name needs 1 to 100 characters.", http.StatusUnprocessableEntity)
	}
	if _, err := db.Default().Table("projects").Insert(ctx, map[string]any{
		"name": name, "owner_id": auth.Default.User(lyn.Request(ctx)).ID, "created_at": db.Default().TimeValue(time.Now()),
	}); err != nil {
		return nil, err
	}
	return myProjects(ctx)
}

// DeleteProject deletes a project, if it is this person's.
//
//lyn:auth
func DeleteProject(ctx context.Context, id string) ([]Project, error) {
	if _, err := db.Default().Table("projects").WhereEq("id", id).WhereEq("owner_id", auth.Default.User(lyn.Request(ctx)).ID).Delete(ctx); err != nil {
		return nil, err
	}
	return myProjects(ctx)
}

// Projects is for people who are signed in; others are sent to /login.
//
//lyn:auth redirect=/login
func Projects() lyn.Node {
	lyn.PageTitle("Projects")
	mine, err := myProjects(lyn.PageContext())
	list := lyn.State(mine)
	draft := lyn.State("")
	problem := lyn.State("")
	if err != nil {
		return <section><h1>Projects</h1><p>The projects can't be read. Run the migrations: ./dev migrate</p></section>
	}

	return (
		<section>
			<h1>Projects</h1>
			<form onSubmit={(e) => {
				e.preventDefault()
				rows, err := AddProject(draft)
				if err != nil {
					problem = err.Error()
					return
				}
				list = rows
				draft = ""
				problem = ""
			}}>
				<input value={draft} onInput={(e) => draft = e.target.value} placeholder="A new project" aria-label="Name" />
				{" "}
				<button type="submit">Add</button>
			</form>
			{problem != "" ? <p role="alert">{problem}</p> : nil}
			{len(list) == 0 ? <p>No projects yet.</p> : nil}
			<ul>
				{lyn.Map(list, func(p Project) lyn.Node {
					return (
						<li key={p.ID}>{p.Name}{" "}<button onClick={() => {
							rows, err := DeleteProject(p.ID)
							if err == nil {
								list = rows
							}
						}}>Delete</button></li>
					)
				})}
			</ul>
		</section>
	)
}
`

const settingsPage = `package pages

import (
	"context"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"

	"MODULE/app/users"
)

// SaveSettings changes the name of the person who is signed in.
//
//lyn:auth
func SaveSettings(ctx context.Context, name string) (string, error) {
	return users.Rename(ctx, auth.Default.User(lyn.Request(ctx)).ID, name)
}

// Settings is for people who are signed in; others are sent to /login.
//
//lyn:auth redirect=/login
func Settings() lyn.Node {
	lyn.PageTitle("Settings")
	u := auth.Default.User(lyn.PageRequest())
	name := lyn.State(u.Name)
	status := lyn.State("")

	return (
		<section>
			<h1>Settings</h1>
			<form onSubmit={(e) => {
				e.preventDefault()
				saved, err := SaveSettings(name)
				if err != nil {
					status = err.Error()
					return
				}
				name = saved
				status = "Saved."
			}}>
				<label>Your name <input value={name} onInput={(e) => name = e.target.value} autocomplete="name" /></label>
				{" "}
				<button type="submit">Save</button>
			</form>
			{status != "" ? <p role="status">{status}</p> : nil}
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
    owner_id INTEGER NOT NULL,
    created_at TEXT
);
CREATE INDEX IF NOT EXISTS projects_owner ON projects (owner_id);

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
	"log"
	"net/http"
	"strings"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/db"
)

func items() (*db.Connection, error) {
	conn := db.Default()
	if conn == nil {
		if steps := db.MissingDriver(); steps != "" {
			log.Println(steps)
		}
		return nil, lyn.NewRpcError("There is no database yet. The terminal says what to do.", http.StatusServiceUnavailable)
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
	rows, err := conn.Table("items").OrderBy("id", "ASC").Get(ctx)
	if rows == nil {
		rows = []map[string]any{} // [] and not null
	}
	return rows, err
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
