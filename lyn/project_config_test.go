package lyn

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadProjectConfigStandardKeys(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "lyn.json")
	_ = os.WriteFile(path, []byte(`{
  "name": "My Shop",
  "sources": {"ui": ""},
  "pages": "ui/pages",
  "components": "ui/parts",
  "public": "static",
  "cache": ".cache",
  "navigation": "mpa",
  "bootstrap": "app/boot.go",
  "database": "database/app.sqlite",
  "migrations": "db/migrations",
  "port": 9090
}`), 0o644)
	cfg, err := ReadProjectConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	want := ProjectConfig{Name: "My Shop", Sources: SourceDirs{"ui": ""}, Pages: "ui/pages", Components: "ui/parts",
		PublicDir: "static", Cache: ".cache", Navigation: "mpa", Bootstrap: "app/boot.go", Database: "database/app.sqlite",
		Migrations: "db/migrations", Port: 9090}
	if cfg.Name != want.Name || cfg.Pages != want.Pages || cfg.Components != want.Components || cfg.PublicDir != want.PublicDir ||
		cfg.Cache != want.Cache || cfg.Navigation != want.Navigation || cfg.Bootstrap != want.Bootstrap ||
		cfg.Database != want.Database || cfg.Migrations != want.Migrations || cfg.Port != want.Port || len(cfg.Sources) != 1 {
		t.Fatalf("got %+v", cfg)
	}

	app := FromConfig(path)
	if app.SPA {
		t.Fatal(`"mpa" must turn SPA navigation off`)
	}
	if app.ComponentsDir() != filepath.Join(dir, "ui", "parts") || app.MigrationsDir() != filepath.Join(dir, "db", "migrations") ||
		app.DatabasePath() != filepath.Join(dir, "database", "app.sqlite") {
		t.Fatalf("folders: %s %s %s", app.ComponentsDir(), app.MigrationsDir(), app.DatabasePath())
	}
	t.Setenv("LYN_ADDR", "")
	if got := app.listenAddr(); got != "127.0.0.1:9090" {
		t.Fatalf("listenAddr = %s", got)
	}
	t.Setenv("LYN_ADDR", "127.0.0.1:7000")
	if got := app.listenAddr(); got != "127.0.0.1:7000" {
		t.Fatalf("LYN_ADDR must win: %s", got)
	}

	// Defaults, and "sources" as a list
	_ = os.WriteFile(path, []byte(`{"sources": ["ui", "admin"]}`), 0o644)
	cfg, err = ReadProjectConfig(path)
	if err != nil || len(cfg.Sources) != 2 {
		t.Fatalf("sources list: %+v %v", cfg.Sources, err)
	}
	app = FromConfig(path)
	if !app.SPA || app.ComponentsDir() != filepath.Join(dir, "ui", "components") ||
		app.MigrationsDir() != filepath.Join(dir, "database", "migrations") || app.DatabasePath() != "" {
		t.Fatalf("defaults: %v %s %s %q", app.SPA, app.ComponentsDir(), app.MigrationsDir(), app.DatabasePath())
	}
	if _, err := ReadProjectConfig(filepath.Join(dir, "missing.json")); err != nil {
		t.Fatalf("a missing lyn.json is no error: %v", err)
	}
	_ = os.WriteFile(path, []byte(`{"port": "x"}`), 0o644)
	if _, err := ReadProjectConfig(path); err == nil {
		t.Fatal("a broken lyn.json is an error")
	}
}

// "ssr", Lyn-Go's old name for "mpa", still works and prints one line naming the new value.
func TestReadProjectConfigOldNavigationName(t *testing.T) {
	var buf bytes.Buffer
	old := ConfigNoticeOutput
	ConfigNoticeOutput = &buf
	configNoticeMu.Lock()
	configNoticeSeen = map[string]bool{}
	configNoticeMu.Unlock()
	t.Cleanup(func() { ConfigNoticeOutput = old })

	path := filepath.Join(t.TempDir(), "lyn.json")
	_ = os.WriteFile(path, []byte(`{"navigation": "ssr"}`), 0o644)
	for i := 0; i < 3; i++ {
		if app := FromConfig(path); app.SPA {
			t.Fatal(`"ssr" must still turn SPA navigation off`)
		}
	}
	if buf.String() != "lyn.json: \"navigation\": \"ssr\" is now \"mpa\" (both work)\n" {
		t.Fatalf("notice = %q", buf.String())
	}
	if strings.Count(buf.String(), "\n") != 1 {
		t.Fatal("one line, once")
	}
}

// "pages": false means no pages folder; one key with a wrong value doesn't take the others away.
func TestReadProjectConfigUnusualValues(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lyn.json")
	_ = os.WriteFile(path, []byte(`{"name": "Api", "pages": false, "navigation": "mpa"}`), 0o644)
	cfg, err := ReadProjectConfig(path)
	if err != nil || !cfg.NoPages || cfg.Pages != "" || cfg.Name != "Api" {
		t.Fatalf("pages false: %+v %v", cfg, err)
	}
	for _, body := range []string{
		`{"port": "x", "name": "Api", "navigation": "mpa", "pages": "ui/screens"}`,
		`{"pages": 5, "name": "Api", "navigation": "mpa"}`,
	} {
		_ = os.WriteFile(path, []byte(body), 0o644)
		if cfg, err := ReadProjectConfig(path); err == nil || cfg.Name != "Api" {
			t.Errorf("%s: %+v %v, want an error and the other keys", body, cfg, err)
		}
		if app := FromConfig(path); app.SPA || app.Config.Name != "Api" {
			t.Errorf("%s: the app doesn't use the other keys: %+v", body, app.Config)
		}
	}
	_ = os.WriteFile(path, []byte(`{"name": "Api",}`), 0o644)
	if cfg, err := ReadProjectConfig(path); err == nil || cfg.Name != "" {
		t.Errorf("broken JSON: %+v %v", cfg, err)
	}
}

// lyn serve prints the notices itself: the app it starts, again on every change, doesn't repeat them.
func TestConfigNoticesAreOffInTheDevServersApp(t *testing.T) {
	var buf bytes.Buffer
	old := ConfigNoticeOutput
	ConfigNoticeOutput = &buf
	configNoticeMu.Lock()
	configNoticeSeen = map[string]bool{}
	configNoticeMu.Unlock()
	t.Cleanup(func() { ConfigNoticeOutput = old })
	t.Setenv(envConfigNotices, "off")
	path := filepath.Join(t.TempDir(), "lyn.json")
	_ = os.WriteFile(path, []byte(`{"navigation": "ssr"}`), 0o644)
	if cfg, err := ReadProjectConfig(path); err != nil || !cfg.IsMPA() || buf.Len() != 0 {
		t.Fatalf("notice %q, %+v %v", buf.String(), cfg, err)
	}
}
