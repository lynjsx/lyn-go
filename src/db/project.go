package db

import (
	"database/sql"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/lynjsx/lyn-go/lyn"
)

// sqliteDriver returns the name of a linked SQLite database/sql driver ("sqlite" from modernc.org/sqlite,
// "sqlite3" from github.com/mattn/go-sqlite3), or "".
var sqliteDriver = func() string {
	for _, name := range sql.Drivers() {
		if name == "sqlite" || name == "sqlite3" {
			return name
		}
	}
	return ""
}

// needsDriver is the app's bootstrap file when lyn.json names a SQLite database and no driver is linked.
var needsDriver string

// SQLiteSteps are the two commands that link a SQLite driver into an app: its own small file beside the bootstrap file
// (lyn.json's "bootstrap", default app/boot.go), and the download. Run them in the app's folder.
func SQLiteSteps(bootstrap string) []string {
	if bootstrap == "" {
		bootstrap = "app/boot.go"
	}
	dir := path.Dir(filepath.ToSlash(bootstrap))
	pkg := path.Base(dir)
	if pkg == "." {
		pkg = "main"
	}
	write := fmt.Sprintf(`printf 'package %s\n\nimport _ "modernc.org/sqlite"\n' > %s`, pkg, path.Join(dir, "sqlite.go"))
	if goos == "windows" {
		write = fmt.Sprintf(`echo package %s; import _ "modernc.org/sqlite"> %s`, pkg, strings.ReplaceAll(path.Join(dir, "sqlite.go"), "/", `\`))
	}
	return []string{write, "go get modernc.org/sqlite"}
}

var goos = runtime.GOOS

// MissingDriver says which commands link a SQLite driver, when lyn.json names a SQLite database and the app has no
// driver for it. Otherwise it is "".
func MissingDriver() string {
	connMu.RLock()
	defer connMu.RUnlock()
	if needsDriver == "" || conns[defName] != nil || lazyConfigs[defName].driver != "" {
		return ""
	}
	return "The app has no database yet: Go needs a driver for SQLite. Run these two commands in the app's folder:\n  " +
		strings.Join(SQLiteSteps(needsDriver), "\n  ")
}

// UseProject applies lyn.json's database settings to app (app/boot.go calls it):
//
//   - MigrationsDir becomes lyn.json's "migrations" (default database/migrations);
//   - when no default connection is open or registered, lyn.json's "database" SQLite file is registered as the
//     default connection, opened on the first query. That needs a SQLite driver linked into the app, such as
//     `import _ "modernc.org/sqlite"` (lyn-go itself has no dependencies, so it brings none).
//
// It reports whether a default database is now available.
func UseProject(app *lyn.App) bool {
	if app == nil {
		return Default() != nil
	}
	MigrationsDir = app.MigrationsDir()
	file := app.DatabasePath()
	driver := sqliteDriver()
	connMu.Lock()
	needsDriver = ""
	_, open := conns[defName]
	_, lazy := lazyConfigs[defName]
	if !open && !lazy && file != "" && driver == "" {
		if needsDriver = app.Config.Bootstrap; needsDriver == "" {
			needsDriver = "app/boot.go"
		}
	}
	connMu.Unlock()
	if open || lazy {
		return true
	}
	if file == "" || driver == "" {
		return false
	}
	_ = os.MkdirAll(filepath.Dir(file), 0o755)
	Register(driver, file)
	return true
}
