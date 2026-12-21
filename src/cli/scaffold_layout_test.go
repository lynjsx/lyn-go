package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/lyn"
)

// lyn new writes the layout every Lyn port shares (docs/project-structure.md), in every preset.
func TestScaffoldStandardLayout(t *testing.T) {
	keyRe := regexp.MustCompile(`(?m)^APP_KEY=([0-9a-f]{64})$`)
	keys := map[string]bool{}
	for _, preset := range []string{"default", "minimal", "api", "saas"} {
		dir := filepath.Join(t.TempDir(), "my-shop")
		if err := ScaffoldApp(dir, preset); err != nil {
			t.Fatalf("%s: %v", preset, err)
		}
		for _, rel := range []string{
			"lyn.json", ".env", ".gitignore", "go.mod", "main.go", "app/boot.go", "public/site.css",
			"ui/pages/layout.lyng", "ui/pages/index.lyng", "ui/pages/not_found.lyng", "ui/components/counter.lyng",
			"dev", "dev.cmd", ".vscode/launch.json",
		} {
			if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(rel))); err != nil {
				t.Errorf("%s: missing %s", preset, rel)
			}
		}
		if fi, err := os.Stat(filepath.Join(dir, "database", "migrations")); err != nil || !fi.IsDir() {
			t.Errorf("%s: no database/migrations folder", preset)
		}

		raw, _ := os.ReadFile(filepath.Join(dir, "lyn.json"))
		var keysIn map[string]any
		if err := json.Unmarshal(raw, &keysIn); err != nil {
			t.Fatalf("%s: lyn.json: %v", preset, err)
		}
		for _, k := range []string{"name", "sources", "pages", "components", "public", "cache", "navigation", "bootstrap", "database", "migrations", "port"} {
			if _, ok := keysIn[k]; !ok {
				t.Errorf("%s: lyn.json has no %q", preset, k)
			}
		}
		cfg, err := lyn.ReadProjectConfig(filepath.Join(dir, "lyn.json"))
		if err != nil || cfg.Name != "My Shop" || cfg.Bootstrap != "app/boot.go" || cfg.Port != 8080 ||
			cfg.Database != "database/app.sqlite" || cfg.Migrations != "database/migrations" || cfg.Components != "ui/components" {
			t.Errorf("%s: lyn.json = %+v, %v", preset, cfg, err)
		}

		env, _ := os.ReadFile(filepath.Join(dir, ".env"))
		m := keyRe.FindSubmatch(env)
		if m == nil || !strings.Contains(string(env), `APP_NAME="My Shop"`) || !strings.Contains(string(env), "APP_ENV=local") {
			t.Errorf("%s: .env = %s", preset, env)
		} else {
			keys[string(m[1])] = true
		}
		ignore, _ := os.ReadFile(filepath.Join(dir, ".gitignore"))
		for _, line := range []string{".env", ".lyn-cache/", "dist/", "database/*.sqlite"} {
			if !strings.Contains("\n"+string(ignore), "\n"+line+"\n") {
				t.Errorf("%s: .gitignore lacks %s", preset, line)
			}
		}
		mainGo, _ := os.ReadFile(filepath.Join(dir, "main.go"))
		if !strings.Contains(string(mainGo), `"my-shop/app"`) || !strings.Contains(string(mainGo), "app.Boot()") {
			t.Errorf("%s: main.go doesn't start app.Boot: %s", preset, mainGo)
		}
		boot, _ := os.ReadFile(filepath.Join(dir, "app", "boot.go"))
		if !strings.Contains(string(boot), "db.UseProject(app)") || !strings.Contains(string(boot), `// _ "modernc.org/sqlite"`) {
			t.Errorf("%s: app/boot.go = %s", preset, boot)
		}
	}
	if len(keys) != 4 {
		t.Fatalf("APP_KEY must be random for every app, got %d different keys", len(keys))
	}

	// What the presets add
	has := func(preset, rel string) bool {
		dir := filepath.Join(t.TempDir(), "x")
		if err := ScaffoldApp(dir, preset); err != nil {
			t.Fatal(err)
		}
		_, err := os.Stat(filepath.Join(dir, filepath.FromSlash(rel)))
		return err == nil
	}
	for _, c := range []struct {
		preset, rel string
		want        bool
	}{
		{"minimal", "database/migrations/.gitkeep", true},
		{"minimal", "ui/pages/dashboard.lyng", false},
		{"default", "ui/pages/dashboard.lyng", true},
		{"default", "database/migrations/20260101_000000_create_users.sql", true},
		{"api", "ui/api/items.lyng", true},
		{"api", "database/migrations/20260101_000000_create_items.sql", true},
		{"saas", "ui/pages/projects.lyng", true},
		{"saas", "ui/pages/settings.lyng", true},
	} {
		if got := has(c.preset, c.rel); got != c.want {
			t.Errorf("%s: %s present = %v, want %v", c.preset, c.rel, got, c.want)
		}
	}
	if err := ScaffoldApp(filepath.Join(t.TempDir(), "x"), "nope"); err == nil {
		t.Fatal("an unknown preset must be refused")
	}
	if appTitle("my-shop_app") != "My Shop App" || appTitle("---") != "Lyn App" {
		t.Fatal("appTitle")
	}
}

// lyn make and lyn make:migration write into lyn.json's components and migrations folders.
func TestScaffoldUsesConfiguredFolders(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "lyn.json"), []byte(`{"components":"web/parts","migrations":"db/changes"}`), 0o644)
	p, err := ScaffoldComponent(dir, "Hero", false)
	if err != nil || p != filepath.Join(dir, "web", "parts", "hero.lyng") {
		t.Fatalf("component at %s, %v", p, err)
	}
	if b, _ := os.ReadFile(p); !strings.HasPrefix(string(b), "package parts\n") {
		t.Fatalf("package of %s: %s", p, b)
	}
	m, err := ScaffoldMigration(dir, "create_things")
	if err != nil || filepath.Dir(m) != filepath.Join(dir, "db", "changes") {
		t.Fatalf("migration at %s, %v", m, err)
	}
	// A folder outside the project is refused
	_ = os.WriteFile(filepath.Join(dir, "lyn.json"), []byte(`{"migrations":"../elsewhere"}`), 0o644)
	if _, err := ScaffoldMigration(dir, "x"); err == nil {
		t.Fatal("a migrations folder outside the project must be refused")
	}
}

// lyn serve listens on lyn.json's port unless --port says otherwise.
func TestServePortFromLynJSON(t *testing.T) {
	dir := t.TempDir()
	if opts := parseServeOptions([]string{dir}); opts.Port != 8080 {
		t.Fatalf("default port = %d", opts.Port)
	}
	_ = os.WriteFile(filepath.Join(dir, "lyn.json"), []byte(`{"port": 9123}`), 0o644)
	if opts := parseServeOptions([]string{dir}); opts.Port != 9123 || opts.Target != dir {
		t.Fatalf("port = %d target = %s", opts.Port, opts.Target)
	}
	if opts := parseServeOptions([]string{dir, "--port=9200"}); opts.Port != 9200 {
		t.Fatalf("--port= = %d", opts.Port)
	}
	if opts := parseServeOptions([]string{"--port", "9300", dir}); opts.Port != 9300 {
		t.Fatalf("--port = %d", opts.Port)
	}
}

// The old name of "mpa" still works and says once what it is called now.
func TestOldNavigationNameNotice(t *testing.T) {
	var buf bytes.Buffer
	old := lyn.ConfigNoticeOutput
	lyn.ConfigNoticeOutput = &buf
	t.Cleanup(func() { lyn.ConfigNoticeOutput = old })
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "lyn.json"), []byte(`{"navigation":"ssr"}`), 0o644)
	for i := 0; i < 2; i++ {
		cfg, err := lyn.ReadProjectConfig(filepath.Join(dir, "lyn.json"))
		if err != nil || !cfg.IsMPA() {
			t.Fatalf("ssr must mean mpa: %+v %v", cfg, err)
		}
	}
	if n := strings.Count(buf.String(), `"ssr" is now "mpa"`); n > 1 {
		t.Fatalf("the notice must be printed once, got %q", buf.String())
	}
}
