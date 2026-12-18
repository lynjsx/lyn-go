package db

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/lyn"
)

func migrateCommand(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errBuf bytes.Buffer
	code, ok := lyn.RunConsoleCommand(context.Background(), args[0], args[1:], &out, &errBuf)
	if !ok {
		t.Fatalf("%s is not registered", args[0])
	}
	return code, out.String(), errBuf.String()
}

func TestMigrateCommandsNeedAConnectionAndKnownFlags(t *testing.T) {
	for _, cmd := range []string{"migrate", "migrate:rollback", "migrate:status"} {
		if code, _, errs := migrateCommand(t, cmd, "--database=nowhere"); code != 1 || !strings.Contains(errs, `no database connection "nowhere"`) {
			t.Errorf("%s: %d %q", cmd, code, errs)
		}
		if code, _, errs := migrateCommand(t, cmd, "--bogus"); code != 1 || !strings.Contains(errs, "bogus") {
			t.Errorf("%s --bogus: %d %q", cmd, code, errs)
		}
	}
}

func TestDefaultMigratorMergesFilesAndRegisteredMigrations(t *testing.T) {
	oldDir, oldList := MigrationsDir, registeredMigrations
	defer func() { MigrationsDir, registeredMigrations = oldDir, oldList }()
	MigrationsDir, registeredMigrations = t.TempDir(), nil
	if err := os.WriteFile(filepath.Join(MigrationsDir, "002_b.sql"), []byte("-- up\nSELECT 1;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	RegisterMigrations(Migration{Name: "003_c"}, Migration{Name: "001_a"})
	all, err := DefaultMigrator(&Connection{}).allMigrations()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, m := range all {
		names = append(names, m.Name)
	}
	if got := strings.Join(names, " "); got != "001_a 002_b 003_c" {
		t.Fatalf("migrations: %s", got)
	}
	defer func() {
		if recover() == nil {
			t.Fatal("a migration registered twice must panic")
		}
	}()
	RegisterMigrations(Migration{Name: "001_a"})
}
