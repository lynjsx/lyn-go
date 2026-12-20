package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// `lyn new` offers full-stack, server-only and browser-only debugging, and every name and task they refer to exists.
func TestScaffoldVSCodeDebugConfigs(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "app")
	if err := ScaffoldApp(dir, "minimal"); err != nil {
		t.Fatal(err)
	}
	read := func(name string, v any) {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir, ".vscode", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b, v); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	var launch struct {
		Configurations []struct {
			Name, Type, PreLaunchTask   string
			Env, SourceMapPathOverrides map[string]string
			ServerReadyAction           *struct{ Name string }
		}
	}
	var tasks struct{ Tasks []struct{ Label string } }
	read("launch.json", &launch)
	read("tasks.json", &tasks)

	labels, types := map[string]bool{}, map[string]string{}
	for _, task := range tasks.Tasks {
		labels[task.Label] = true
	}
	for _, c := range launch.Configurations {
		types[c.Name] = c.Type
	}
	for name, typ := range map[string]string{
		"Lyn: full stack (server + browser)": "go", "Lyn: server only": "go", "Lyn: browser only": "chrome",
		"Lyn: browser for full stack": "chrome",
	} {
		if types[name] != typ {
			t.Errorf("config %q has type %q, want %q", name, types[name], typ)
		}
	}
	for _, c := range launch.Configurations {
		if c.PreLaunchTask != "" && !labels[c.PreLaunchTask] {
			t.Errorf("%q runs the missing task %q", c.Name, c.PreLaunchTask)
		}
		if a := c.ServerReadyAction; a != nil && types[a.Name] != "chrome" {
			t.Errorf("%q starts %q, which is not a browser config", c.Name, a.Name)
		}
		// Only hot mode serves the source-mapped JS that browser breakpoints need.
		if c.Type == "go" && c.Env["LYN_HOT"] != "1" {
			t.Errorf("%q does not set LYN_HOT=1", c.Name)
		}
		if c.Type == "chrome" && c.SourceMapPathOverrides["file://*"] == "" {
			t.Errorf("%q does not map file://* to the workspace", c.Name)
		}
	}
}
