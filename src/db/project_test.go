package db

import (
	"database/sql"
	"database/sql/driver"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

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
	oldDir, oldDriver, oldNeeds := MigrationsDir, sqliteDriver, needsDriver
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
		MigrationsDir, sqliteDriver, needsDriver = oldDir, oldDriver, oldNeeds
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

// Without a driver, the commands that need the database say the two commands that add one, for the app's own bootstrap file.
func TestMissingDriverNamesTheSteps(t *testing.T) {
	saveDefault(t)
	sqliteDriver = func() string { return "" }
	config := lyn.ProjectConfig{Database: "database/app.sqlite"}
	UseProject(&lyn.App{BaseDir: t.TempDir(), Config: config})
	for _, args := range [][]string{{"migrate"}, {"migrate:rollback"}, {"migrate:status"}, {"db:columns", "pets"}} {
		code, _, errs := migrateCommand(t, args...)
		for _, want := range []string{`printf 'package app\n\nimport _ "modernc.org/sqlite"\n' > app/sqlite.go`, "\n  go get modernc.org/sqlite\n"} {
			if code != 1 || !strings.Contains(errs, want) {
				t.Errorf("%v: %d, no %q in %s", args, code, want, errs)
			}
		}
	}
	config.Bootstrap = "boot.go"
	UseProject(&lyn.App{BaseDir: t.TempDir(), Config: config})
	if got := MissingDriver(); !strings.Contains(got, "'package main") || !strings.Contains(got, "> sqlite.go") {
		t.Error(got)
	}
	old := goos
	goos = "windows"
	if got := SQLiteSteps("src/start/boot.go")[0]; got != `echo package start; import _ "modernc.org/sqlite"> src\start\sqlite.go` {
		t.Error(got)
	}
	goos = old
	Register("lynstub", "mine")
	if got := MissingDriver(); got != "" {
		t.Error(got)
	}
	UseProject(&lyn.App{BaseDir: t.TempDir()})
	if needsDriver != "" {
		t.Error("an app without a database needs no driver")
	}
}

// Where the folder of migrations isn't there, those in the binary run.
func TestMigrationsInTheBinary(t *testing.T) {
	dir := t.TempDir()
	lyn.Embed(fstest.MapFS{"database/migrations/2026_01_01_000000_a.sql": {Data: []byte("-- up\nSELECT 1;\n-- down\nSELECT 2;\n")}, "database/migrations/notes.txt": {}})
	t.Cleanup(func() { lyn.Embed(nil) })
	app := lyn.FromConfig(filepath.Join(dir, "lyn.json"))
	list, err := NewMigrator(nil, app.MigrationsDir()).allMigrations()
	if err != nil || len(list) != 1 || list[0].Name != "2026_01_01_000000_a" || list[0].DownSQL != "SELECT 2;" {
		t.Errorf("%+v %v", list, err)
	}
	list, err = NewMigrator(nil, t.TempDir()).allMigrations()
	if err != nil || len(list) != 0 {
		t.Errorf("a folder that is there counts: %+v %v", list, err)
	}
}

func TestUseProjectWithoutAnApp(t *testing.T) {
	saveDefault(t)
	if UseProject(nil) {
		t.Error("there is no connection")
	}
	if !slices.Contains(sql.Drivers(), "sqlite3") {
		if name := sqliteDriver(); name != "" {
			t.Errorf("lyn-go links no driver: %q", name)
		}
		sql.Register("sqlite3", noDriver{})
	}
	if name := sqliteDriver(); name != "sqlite3" {
		t.Errorf("the linked driver: %q", name)
	}
}

type noDriver struct{}

func (noDriver) Open(string) (driver.Conn, error) { return nil, errors.New("only a name") }
