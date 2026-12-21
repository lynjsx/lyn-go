package db

import (
	"database/sql"
	"os"
	"path/filepath"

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
	connMu.RLock()
	_, open := conns[defName]
	_, lazy := lazyConfigs[defName]
	connMu.RUnlock()
	if open || lazy {
		return true
	}
	path := app.DatabasePath()
	driver := sqliteDriver()
	if path == "" || driver == "" {
		return false
	}
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	Register(driver, path)
	return true
}
