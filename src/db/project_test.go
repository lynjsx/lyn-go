package db

import (
	"path/filepath"
	"testing"

	"github.com/lynjsx/lyn-go/lyn"
)

// saveDefault takes the default connection away for one test and puts it back afterwards.
func saveDefault(t *testing.T) {
	t.Helper()
	connMu.Lock()
	c, hadConn := conns[defName]
	lz, hadLazy := lazyConfigs[defName]
	delete(conns, defName)
	delete(lazyConfigs, defName)
	connMu.Unlock()
	oldDir, oldDriver := MigrationsDir, sqliteDriver
	t.Cleanup(func() {
		connMu.Lock()
		delete(conns, defName)
		delete(lazyConfigs, defName)
		if hadConn {
			conns[defName] = c
		}
		if hadLazy {
			lazyConfigs[defName] = lz
		}
		connMu.Unlock()
		MigrationsDir, sqliteDriver = oldDir, oldDriver
	})
}

func TestUseProjectRegistersTheSQLiteFile(t *testing.T) {
	saveDefault(t)
	dir := t.TempDir()
	app := &lyn.App{BaseDir: dir, Config: lyn.ProjectConfig{Database: "database/app.sqlite", Migrations: "db/mig"}}

	sqliteDriver = func() string { return "" }
	if UseProject(app) {
		t.Fatal("without a SQLite driver UseProject must not register a database")
	}
	if MigrationsDir != filepath.Join(dir, "db", "mig") {
		t.Fatalf("MigrationsDir = %q", MigrationsDir)
	}

	sqliteDriver = func() string { return "sqlite" }
	if !UseProject(app) {
		t.Fatal("UseProject should register lyn.json's database")
	}
	connMu.RLock()
	cfg, ok := lazyConfigs[defName]
	connMu.RUnlock()
	if !ok || cfg.driver != "sqlite" || cfg.dsn != filepath.Join(dir, "database", "app.sqlite") {
		t.Fatalf("lazy config = %+v, %v", cfg, ok)
	}
}

func TestUseProjectKeepsTheBootstrapsDatabase(t *testing.T) {
	saveDefault(t)
	sqliteDriver = func() string { return "sqlite" }
	Register("lynstub", "mine")
	app := &lyn.App{BaseDir: t.TempDir(), Config: lyn.ProjectConfig{Database: "database/app.sqlite"}}
	if !UseProject(app) {
		t.Fatal("a registered database counts")
	}
	connMu.RLock()
	cfg := lazyConfigs[defName]
	connMu.RUnlock()
	if cfg.dsn != "mine" {
		t.Fatalf("UseProject replaced the bootstrap's database: %+v", cfg)
	}
	// Without "database" and without a connection there is nothing to use
	saveDefault(t)
	if UseProject(&lyn.App{BaseDir: t.TempDir()}) {
		t.Fatal("no database configured")
	}
}
