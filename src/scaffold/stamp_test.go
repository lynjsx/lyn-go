package scaffold

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// Migrations made within a second, or after one from a clock that is ahead, run in the order they were made in.
func TestMigrationStampKeepsTheOrder(t *testing.T) {
	old := now
	t.Cleanup(func() { now = old })
	now = func() time.Time { return time.Date(2026, 12, 24, 23, 59, 59, 5, time.FixedZone("+8", 8*3600)) }
	dir := t.TempDir()
	made := []string{}
	add := func(name string) {
		made = append(made, name)
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	add("20260101_000000_create_users.sql") // of an older lyn-go
	for _, table := range []string{"zebras", "apples", "mice"} {
		add(MigrationStamp(dir) + "_create_" + table + ".sql")
	}
	if made[1] != "2026_12_24_155959_create_zebras.sql" || made[2] != "2026_12_24_160000_create_apples.sql" {
		t.Errorf("%v", made)
	}
	add("20270101_000000_from_the_future.sql")
	add(MigrationStamp(dir) + "_after.go")
	if !slices.IsSorted(made) || made[5] != "2027_01_01_000001_after.go" {
		t.Errorf("%v", made)
	}
	for _, name := range []string{"README.md", "2099_99_99_000000_no_date.sql", "001_first.sql"} {
		add(name)
	}
	if got := MigrationStamp(dir); got != "2027_01_01_000002" {
		t.Error(got)
	}
	if got := MigrationStamp(filepath.Join(dir, "missing")); got != "2026_12_24_155959" {
		t.Error(got)
	}
}

// .env has the app's key: nobody else on the machine reads it, also when it is written again.
func TestEnvFileIsPrivate(t *testing.T) {
	dir := t.TempDir()
	mode := func(name string) os.FileMode {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return info.Mode().Perm()
	}
	for _, force := range []bool{false, true} {
		for _, name := range []string{".env", "page.lyng"} {
			if err := WriteNewFile(filepath.Join(dir, name), []byte("x"), force); err != nil {
				t.Fatal(err)
			}
		}
		if mode(".env") != 0o600 || mode("page.lyng")&0o400 == 0 {
			t.Errorf("force %v: %o %o", force, mode(".env"), mode("page.lyng"))
		}
		if err := os.Chmod(filepath.Join(dir, ".env"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
