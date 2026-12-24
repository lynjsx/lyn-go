package lyn

import (
	"bytes"
	"encoding/json"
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

// Go code calls the bootstrap itself: lyn.json's "bootstrap" with a typing mistake would never show.
func TestReadProjectConfigNamesAMissingBootstrap(t *testing.T) {
	var buf bytes.Buffer
	old := ConfigNoticeOutput
	ConfigNoticeOutput = &buf
	configNoticeMu.Lock()
	configNoticeSeen = map[string]bool{}
	configNoticeMu.Unlock()
	t.Cleanup(func() { ConfigNoticeOutput = old })

	dir := t.TempDir()
	path := filepath.Join(dir, "lyn.json")
	_ = os.WriteFile(path, []byte(`{"bootstrap": "app/bot.go"}`), 0o644)
	read := func() string {
		if cfg, err := ReadProjectConfig(path); err != nil || cfg.Bootstrap != "app/bot.go" {
			t.Fatalf("%+v %v", cfg, err)
		}
		return buf.String()
	}
	if got := read(); got != "" {
		t.Errorf("a built app has no sources beside it: %q", got)
	}
	_ = os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module x\n"), 0o644)
	_ = os.Mkdir(filepath.Join(dir, "app"), 0o755)
	read()
	if got := read(); got != "lyn.json: there is no file app/bot.go, which \"bootstrap\" names\n" {
		t.Errorf("notice = %q", got)
	}
	buf.Reset()
	configNoticeMu.Lock()
	configNoticeSeen = map[string]bool{}
	configNoticeMu.Unlock()
	_ = os.WriteFile(filepath.Join(dir, "app", "bot.go"), []byte("package app\n"), 0o644)
	if got := read(); got != "" {
		t.Errorf("the file is there: %q", got)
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

// Every key with a value it can't have is named, with what it takes, and the rest of the file still counts.
func TestReadProjectConfigNamesWrongKeys(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lyn.json")
	read := func(body string) (ProjectConfig, string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg, err := ReadProjectConfig(path)
		if err == nil {
			return cfg, ""
		}
		msg, ok := strings.CutPrefix(err.Error(), path+": ")
		if !ok {
			t.Errorf("%s: the error doesn't name the file: %v", body, err)
		}
		return cfg, msg
	}
	for body, want := range map[string]string{
		`"name": 5`:                    `"name" must be a string, not 5`,
		`"sources": 5`:                 `"sources" must be an object of folders ({"ui": ""}) or a list of them (["ui"]), not 5`,
		`"sources": {"ui": 1}`:         `"sources" must be an object of folders ({"ui": ""}) or a list of them (["ui"]), not {"ui": 1}`,
		`"pages": true`:                ``,
		`"pages": 5`:                   `"pages" must be a folder, or false, not 5`,
		`"pages": ["ui"]`:              `"pages" must be a folder, or false, not ["ui"]`,
		`"components": {}`:             `"components" must be a folder, not {}`,
		`"public": 1`:                  `"public" must be a folder, not 1`,
		`"cache": []`:                  `"cache" must be a folder, not []`,
		`"navigation": "htmx"`:         `"navigation" must be "spa" or "mpa", not "htmx"`,
		`"navigation": 1`:              `"navigation" must be "spa" or "mpa", not 1`,
		`"bootstrap": false`:           `"bootstrap" must be a file, not false`,
		`"database": 1`:                `"database" must be a file, not 1`,
		`"migrations": 1`:              `"migrations" must be a folder, not 1`,
		`"port": "81"`:                 `"port" must be a whole number, not "81"`,
		`"port": 81.5`:                 `"port" must be a whole number, not 81.5`,
		`"port": -1`:                   `"port" must be between 1 and 65535, not -1`,
		`"port": 70000`:                `"port" must be between 1 and 65535, not 70000`,
		`"port": 99999999999999999999`: `"port" must be a whole number, not 99999999999999999999`,
		`"basePath": 1`:                `"basePath" must be a path, not 1`,
		`"name": null, "port": null, "pages": null, "sources": null`: ``,
		`"$schema": "x", "myOwnKey": {"a": 1}`:                       ``, // unknown keys are nobody's mistake
		`"port": "a", "name": 7`:                                     `"name" must be a string, not 7; "port" must be a whole number, not "a"`,
		`"name": ["` + strings.Repeat("é", 50) + `"]`:                `"name" must be a string, not ["` + strings.Repeat("é", 29) + `...`,
	} {
		cfg, msg := read(`{` + body + `, "extra": 1, "cache": ".kept"}`)
		if strings.Contains(body, "cache") {
			cfg, msg = read(`{` + body + `, "name": "kept"}`)
			if cfg.Name != "kept" {
				t.Errorf("%s: the other keys are lost: %+v", body, cfg)
			}
		} else if cfg.Cache != ".kept" {
			t.Errorf("%s: the other keys are lost: %+v", body, cfg)
		}
		if msg != want {
			t.Errorf("%s\n says %s\nwant %s", body, msg, want)
		}
		if cfg.Port != 0 || (cfg.Navigation != "" && cfg.Navigation != "spa") {
			t.Errorf("%s: a wrong value is used: %+v", body, cfg)
		}
	}
	// Not an object, or not JSON
	for body, want := range map[string]string{`[]`: "must be a JSON object", `"x"`: "must be a JSON object", `{"name": "A",}`: "invalid character", ``: "unexpected end"} {
		if cfg, msg := read(body); !strings.Contains(msg, want) || cfg.Name != "" {
			t.Errorf("%q: %+v %q, want %q", body, cfg, msg, want)
		}
	}
	// As editors on Windows write it, and with a key in another case
	if cfg, msg := read("\xef\xbb\xbf{\r\n  \"Name\": \"Caf\u00e9 \U0001f375\",\r\n  \"port\": 81\r\n}\r\n"); msg != "" || cfg.Name != "Café 🍵" || cfg.Port != 81 {
		t.Errorf("CRLF and BOM: %+v %q", cfg, msg)
	}
	// The same through encoding/json
	var cfg ProjectConfig
	if err := json.Unmarshal([]byte(`{"name": "A", "port": "x"}`), &cfg); err == nil || !strings.Contains(err.Error(), `"port" must be`) || cfg.Name != "A" {
		t.Errorf("json.Unmarshal: %+v %v", cfg, err)
	}
	if err := json.Unmarshal([]byte(`{"name": "B"}`), &cfg); err != nil || cfg.Name != "B" {
		t.Errorf("json.Unmarshal: %+v %v", cfg, err)
	}
}

func TestProjectConfigExtension(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lyn.json")
	for value, want := range map[string]string{`"lyng"`: ".lyng", `"lgo"`: ".lgo", `null`: ".lyng"} {
		_ = os.WriteFile(path, []byte(`{"extension": `+value+`}`), 0o644)
		if cfg, err := ReadProjectConfig(path); err != nil || cfg.FileExt() != want {
			t.Errorf("%s: %q %v", value, cfg.FileExt(), err)
		}
	}
	if (ProjectConfig{}).FileExt() != ".lyng" {
		t.Error("without lyn.json")
	}
	for _, wrong := range []string{`"php"`, `".lgo"`, `"LGO"`, `7`, `["lgo"]`, `"../lgo"`} {
		_ = os.WriteFile(path, []byte(`{"extension": `+wrong+`, "port": 9000}`), 0o644)
		cfg, err := ReadProjectConfig(path)
		if err == nil || strings.Count(err.Error(), `"extension" must be "lyng" or "lgo"`) != 1 || cfg.FileExt() != ".lyng" || cfg.Port != 9000 {
			t.Errorf("%s: %+v %v", wrong, cfg, err)
		}
	}
}
