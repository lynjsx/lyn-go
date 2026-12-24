package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/compiler"
	"github.com/lynjsx/lyn-go/src/lsp"
	"github.com/lynjsx/lyn-go/src/queue"
	"github.com/lynjsx/lyn-go/src/schedule"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot resolve caller path")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

// makeRichProject creates a buildable Lyn-Go project in t.TempDir() with
// pages, layout, not_found, imported component, JSON endpoint, and RPC function.
func makeRichProject(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := ScaffoldApp(dir, "saas"); err != nil {
		t.Fatalf("ScaffoldApp failed: %v", err)
	}
	// The test binary is built from this checkout, so the scaffold already points go.mod at it
	// (offline builds, no published release needed).
	goModPath := filepath.Join(dir, "go.mod")
	modBytes, err := os.ReadFile(goModPath)
	if err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("replace github.com/lynjsx/lyn-go => %s\n", filepath.ToSlash(repoRoot(t))); !strings.Contains(string(modBytes), want) {
		t.Fatalf("scaffolded go.mod should replace lyn-go with this checkout:\n%s", modBytes)
	}

	// Add a reusable component package under ui/components
	compDir := filepath.Join(dir, "ui", "components")
	if err := os.MkdirAll(compDir, 0o755); err != nil {
		t.Fatal(err)
	}
	compSrc := `package components

import "github.com/lynjsx/lyn-go/lyn"

func FormatLabel(prefix string, count int) string {
	return prefix
}

func Badge(label string, children lyn.Node) lyn.Node {
	return (
		<span class="badge">{label}{children}</span>
	)
}
`
	if err := os.WriteFile(filepath.Join(compDir, "badge.lyng"), []byte(compSrc), 0o644); err != nil {
		t.Fatal(err)
	}

	// Read module name from go.mod to import ui/components
	modName := sanitizeModName(filepath.Base(dir))
	// Add a page with an explicit route, JSON endpoint, RPC with context, and imported component
	apiPageSrc := fmt.Sprintf(`package pages

import (
	"context"
	"github.com/lynjsx/lyn-go/lyn"
	"%s/ui/components"
)

//lyn:route GET /api/ping/{id}
func PingEndpoint(ctx context.Context, id string) map[string]string {
	return map[string]string{"id": id}
}

func EchoServer(ctx context.Context, msg string) string {
	return msg
}

//lyn:route /about/{slug}
func About(slug string) lyn.Node {
	reply := lyn.State("")
	return (
		<div>
			<components.Badge label={slug}><span>info</span></components.Badge>
			<button onClick={() => reply = EchoServer(slug)}>Echo</button>
			<p>{reply}</p>
		</div>
	)
}
`, modName)
	if err := os.WriteFile(filepath.Join(dir, "ui", "pages", "about.lyng"), []byte(apiPageSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestRunHelpAndUnknown(t *testing.T) {
	for _, args := range [][]string{nil, {"-h"}, {"--help"}, {"help"}} {
		var out, errBuf bytes.Buffer
		if code := Run(args, &out, &errBuf); code != 0 {
			t.Fatalf("args=%v: expected 0, got %d (stderr=%s)", args, code, errBuf.String())
		}
		if !strings.Contains(out.String(), "Lyn-Go") {
			t.Fatalf("args=%v: expected usage output, got %q", args, out.String())
		}
	}

	var out, errBuf bytes.Buffer
	if code := Run([]string{"does-not-exist"}, &out, &errBuf); code != 1 {
		t.Fatalf("expected exit 1 for unknown command, got %d", code)
	}
	if !strings.Contains(errBuf.String(), "Unknown command") {
		t.Fatalf("expected unknown command message, got %q", errBuf.String())
	}
}

func TestRunNewPresetsAndErrors(t *testing.T) {
	// Missing dir
	var out, errBuf bytes.Buffer
	for _, name := range []string{"--help", "--saas"} { // (not a folder's name)
		errBuf.Reset()
		if code := Run([]string{"new", name}, &out, &errBuf); code != 1 || !strings.Contains(errBuf.String(), "Usage: lyn new") {
			t.Errorf("lyn new %s = %d %s", name, code, errBuf.String())
		}
	}
	if code := Run([]string{"new"}, &out, &errBuf); code != 1 {
		t.Fatalf("expected exit 1 for missing dir, got %d", code)
	}

	// All presets
	for _, tc := range []struct {
		name   string
		flag   string
		hasMig bool
	}{
		// Every preset has the standard database/migrations folder (an empty one keeps a .gitkeep)
		{"default", "", true},
		{"minimal", "--minimal", true},
		{"api", "--api", true},
		{"saas", "--saas", true},
	} {
		dir := filepath.Join(t.TempDir(), "app-"+tc.name)
		args := []string{"new", dir}
		if tc.flag != "" {
			args = append(args, tc.flag)
		}
		out.Reset()
		errBuf.Reset()
		if code := Run(args, &out, &errBuf); code != 0 {
			t.Fatalf("preset %s failed: code=%d stderr=%s", tc.name, code, errBuf.String())
		}
		if _, err := os.Stat(filepath.Join(dir, "lyn.json")); err != nil {
			t.Fatalf("preset %s missing lyn.json: %v", tc.name, err)
		}
		_, migErr := os.Stat(filepath.Join(dir, "database", "migrations"))
		if tc.hasMig && migErr != nil {
			t.Fatalf("preset %s expected migrations dir: %v", tc.name, migErr)
		}
		if !tc.hasMig && migErr == nil {
			t.Fatalf("preset %s should not create migrations dir", tc.name)
		}
	}

	// Error when parent path is a regular file
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"new", filepath.Join(blocker, "child")}, &out, &errBuf); code != 1 {
		t.Fatalf("expected exit 1 when ScaffoldApp fails, got %d", code)
	}
}

func TestRunCheckAndList(t *testing.T) {
	dir := makeRichProject(t)

	// check: text, github, json (clean)
	for _, format := range []string{"text", "github", "json"} {
		var out, errBuf bytes.Buffer
		if code := Run([]string{"check", dir, "--format=" + format}, &out, &errBuf); code != 0 {
			t.Fatalf("check --format=%s failed: code=%d out=%s err=%s", format, code, out.String(), errBuf.String())
		}
		if format == "text" && !strings.Contains(out.String(), "OK:") {
			t.Fatalf("expected OK text summary, got %s", out.String())
		}
		if format == "json" && !strings.Contains(out.String(), `"ok":true`) {
			t.Fatalf("expected ok:true json, got %s", out.String())
		}
	}

	// list: text & json (populated)
	var out, errBuf bytes.Buffer
	if code := Run([]string{"list", dir}, &out, &errBuf); code != 0 {
		t.Fatalf("list text failed: %d %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "Pages:") || !strings.Contains(out.String(), "JSON Endpoints:") || !strings.Contains(out.String(), "Server RPC Functions:") {
		t.Fatalf("unexpected list output:\n%s", out.String())
	}

	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"list", dir, "--json"}, &out, &errBuf); code != 0 {
		t.Fatalf("list --json failed: %d %s", code, errBuf.String())
	}
	var listRes map[string]any
	if err := json.Unmarshal(out.Bytes(), &listRes); err != nil {
		t.Fatalf("list --json invalid json: %v\n%s", err, out.String())
	}

	// list: empty project to cover all "(none)" branches
	emptyDir := t.TempDir()
	writeTree(t, emptyDir, map[string]string{"lyn.json": "{}"})
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"list", emptyDir}, &out, &errBuf); code != 0 {
		t.Fatalf("list empty failed: %d", code)
	}
	if strings.Count(out.String(), "(none)") < 3 {
		t.Fatalf("expected 3 (none) sections, got:\n%s", out.String())
	}

	// Introduce compile error and test check in all 3 formats
	badDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(badDir, "ui", "pages"), 0o755); err != nil {
		t.Fatal(err)
	}
	badFile := filepath.Join(badDir, "ui", "pages", "broken.lyng")
	if err := os.WriteFile(badFile, []byte("package pages\nfunc Broken() lyn.Node { return (<div>unclosed) }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, format := range []string{"text", "github", "json"} {
		out.Reset()
		errBuf.Reset()
		if code := Run([]string{"check", badDir, "--format=" + format}, &out, &errBuf); code != 1 {
			t.Fatalf("expected check error code 1 for format=%s, got %d (out=%s)", format, code, out.String())
		}
		if format == "github" && !strings.Contains(out.String(), "::error") {
			t.Fatalf("expected github annotation, got %s", out.String())
		}
		if format == "text" && !strings.Contains(out.String(), "Found ") {
			t.Fatalf("expected Found summary, got %s", out.String())
		}
	}

	// Unreadable .lyng file causes CompileProject to return (nil, err)
	unreadableDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(unreadableDir, "ui"), 0o755); err != nil {
		t.Fatal(err)
	}
	unreadableFile := filepath.Join(unreadableDir, "ui", "secret.lyng")
	if err := os.WriteFile(unreadableFile, []byte("package ui\n"), 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(unreadableFile, 0o644) })

	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"check", unreadableDir}, &out, &errBuf); code != 1 {
		t.Fatalf("expected exit 1 on unreadable file in check, got %d", code)
	}

	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"list", unreadableDir}, &out, &errBuf); code != 1 {
		t.Fatalf("expected exit 1 on unreadable file in list, got %d", code)
	}
}

func TestRunCompile(t *testing.T) {
	// Missing args
	var out, errBuf bytes.Buffer
	if code := Run([]string{"compile"}, &out, &errBuf); code != 1 {
		t.Fatalf("expected exit 1 for compile without args, got %d", code)
	}

	// Nonexistent target
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"compile", filepath.Join(t.TempDir(), "nope.lyng")}, &out, &errBuf); code != 1 {
		t.Fatalf("expected exit 1 for nonexistent target, got %d", code)
	}

	// Compile directory: success
	dir := makeRichProject(t)
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"compile", dir}, &out, &errBuf); code != 0 {
		t.Fatalf("compile dir failed: code=%d err=%s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "Compiled ") {
		t.Fatalf("unexpected compile dir output: %s", out.String())
	}

	// Compile directory: with compile errors
	badDir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(badDir, "ui"), 0o755)
	_ = os.WriteFile(filepath.Join(badDir, "ui", "bad.lyng"), []byte("package ui\nfunc Bad() lyn.Node { return (<div) }\n"), 0o644)
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"compile", badDir}, &out, &errBuf); code != 1 {
		t.Fatalf("expected exit 1 for dir with compile error, got %d", code)
	}

	// Compile directory: write error (blocking .lyn-cache with a file)
	blockedDir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(blockedDir, "ui"), 0o755)
	_ = os.WriteFile(filepath.Join(blockedDir, "ui", "ok.lyng"), []byte("package ui\nimport \"github.com/lynjsx/lyn-go/lyn\"\nfunc Ok() lyn.Node { return (<p>ok</p>) }\n"), 0o644)
	_ = os.WriteFile(filepath.Join(blockedDir, ".lyn-cache"), []byte("blocker"), 0o644)
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"compile", blockedDir}, &out, &errBuf); code != 1 {
		t.Fatalf("expected exit 1 when cache dir blocked, got %d", code)
	}

	// Compile single file: stdout Go + JS (stateful island)
	indexFile := filepath.Join(dir, "ui", "pages", "index.lyng")
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"compile", indexFile}, &out, &errBuf); code != 0 {
		t.Fatalf("compile single file failed: code=%d err=%s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "// === Go ===") || !strings.Contains(out.String(), "// === JavaScript ===") {
		t.Fatalf("expected Go and JavaScript sections, got:\n%s", out.String())
	}

	// Compile single file: --out-go and --out-js
	outGo := filepath.Join(t.TempDir(), "out.go")
	outJS := filepath.Join(t.TempDir(), "out.js")
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"compile", indexFile, "--out-go=" + outGo, "--out-js=" + outJS}, &out, &errBuf); code != 0 {
		t.Fatalf("compile single file to out files failed: %d %s", code, errBuf.String())
	}
	if goSrc, err := os.ReadFile(outGo); err != nil {
		t.Fatalf("expected outGo file: %v", err)
	} else if rel, _ := filepath.Rel(filepath.Dir(outGo), indexFile); !strings.Contains(string(goSrc), "//line "+filepath.ToSlash(rel)+":") {
		t.Fatalf("outGo should name %s in its //line directives:\n%s", rel, goSrc)
	}
	if _, err := os.Stat(outJS); err != nil {
		t.Fatalf("expected outJS file: %v", err)
	}

	// Compile single file: compile error
	badSingle := filepath.Join(t.TempDir(), "bad.lyng")
	_ = os.WriteFile(badSingle, []byte("package ui\nfunc X() lyn.Node { return (<div>) }\n"), 0o644)
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"compile", badSingle}, &out, &errBuf); code != 1 {
		t.Fatalf("expected exit 1 on bad single file, got %d", code)
	}

	// Compile single file: unreadable file
	unreadable := filepath.Join(t.TempDir(), "no_read.lyng")
	_ = os.WriteFile(unreadable, []byte("package ui\n"), 0o000)
	t.Cleanup(func() { _ = os.Chmod(unreadable, 0o644) })
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"compile", unreadable}, &out, &errBuf); code != 1 {
		t.Fatalf("expected exit 1 on unreadable single file, got %d", code)
	}
}

func TestRunBuild(t *testing.T) {
	dir := makeRichProject(t)

	// Default --out path (dist/<base>)
	var out, errBuf bytes.Buffer
	if code := Run([]string{"build", dir}, &out, &errBuf); code != 0 {
		t.Fatalf("build default out failed: code=%d out=%s err=%s", code, out.String(), errBuf.String())
	}
	if !strings.Contains(out.String(), "Built single binary:") {
		t.Fatalf("unexpected build output: %s", out.String())
	}
	defaultBin := filepath.Join(dir, "dist", filepath.Base(dir))
	if _, err := os.Stat(defaultBin); err != nil {
		t.Fatalf("expected default built binary at %s: %v", defaultBin, err)
	}

	// Explicit --out path
	customBin := filepath.Join(t.TempDir(), "mybin")
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"build", dir, "--out=" + customBin}, &out, &errBuf); code != 0 {
		t.Fatalf("build custom out failed: code=%d err=%s", code, errBuf.String())
	}
	if _, err := os.Stat(customBin); err != nil {
		t.Fatalf("expected custom built binary at %s: %v", customBin, err)
	}

	// Build error: .lyng compile error
	badLynDir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(badLynDir, "ui"), 0o755)
	_ = os.WriteFile(filepath.Join(badLynDir, "ui", "err.lyng"), []byte("package ui\nfunc E() lyn.Node { return (<p) }\n"), 0o644)
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"build", badLynDir}, &out, &errBuf); code != 1 {
		t.Fatalf("expected exit 1 on .lyng compile error in build, got %d", code)
	}

	// Build error: cache blocked (CompileProject returns err != nil without res.Errors)
	blockedDir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(blockedDir, "ui"), 0o755)
	_ = os.WriteFile(filepath.Join(blockedDir, "ui", "ok.lyng"), []byte("package ui\nimport \"github.com/lynjsx/lyn-go/lyn\"\nfunc Ok() lyn.Node { return (<p>hi</p>) }\n"), 0o644)
	_ = os.WriteFile(filepath.Join(blockedDir, ".lyn-cache"), []byte("blocker"), 0o644)
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"build", blockedDir}, &out, &errBuf); code != 1 {
		t.Fatalf("expected exit 1 when cache blocked in build, got %d", code)
	}

	// Build error: go build fails due to invalid main.go
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\nfunc main() { undefinedSymbol() }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"build", dir}, &out, &errBuf); code != 1 {
		t.Fatalf("expected exit 1 when go build fails, got %d", code)
	}
	if !strings.Contains(errBuf.String(), "go build failed:") {
		t.Fatalf("expected go build failed error, got %s", errBuf.String())
	}
}

func TestRunServeFlagsErrorAndSignalShutdown(t *testing.T) {
	// Error path exercising --host, --port, --root, --no-hot, and nonexistent target
	var out, errBuf bytes.Buffer
	code := Run([]string{
		"serve",
		filepath.Join(t.TempDir(), "does-not-exist"),
		"--host=127.0.0.1",
		"--port=19876",
		"--root=Index",
		"--no-hot",
	}, &out, &errBuf)
	if code != 1 {
		t.Fatalf("expected exit 1 for nonexistent serve target, got %d", code)
	}

	// Clean shutdown via SIGTERM on a real free port. `lyn serve --port` can only be given a port
	// number, which another process may bind between picking and serving: then serve exits at once
	// with the listen error, and the test tries another port.
	serveDir := t.TempDir()
	writeTree(t, serveDir, map[string]string{"lyn.json": "{}"}) // nothing else: the build fails quickly (error page), the HTTP server still starts
	var done chan int
	ready := false
	for attempt := 0; attempt < 3 && !ready; attempt++ {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port := ln.Addr().(*net.TCPAddr).Port
		_ = ln.Close()

		done = make(chan int, 1)
		go func() {
			var sOut, sErr bytes.Buffer
			done <- Run([]string{
				"serve",
				serveDir,
				"--host=127.0.0.1",
				fmt.Sprintf("--port=%d", port),
				"--no-hot",
			}, &sOut, &sErr)
		}()

		// Poll until the dev server answers on its HMR endpoint
		url := fmt.Sprintf("http://127.0.0.1:%d/_lyn/hmr", port)
		deadline := time.Now().Add(5 * time.Second)
		exitedEarly := false
	poll:
		for time.Now().Before(deadline) {
			select {
			case code := <-done:
				t.Logf("serve on port %d exited with %d before listening (port taken?); retrying", port, code)
				exitedEarly = true
				break poll
			default:
			}
			resp, err := http.Get(url)
			if err == nil {
				_ = resp.Body.Close()
				ready = true
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
		if !exitedEarly {
			break // still running but not answering: no point in another port
		}
	}
	if !ready {
		t.Fatal("dev server did not start listening in time")
	}

	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatalf("failed to signal SIGTERM: %v", err)
	}

	select {
	case exitCode := <-done:
		if exitCode != 0 {
			t.Fatalf("expected exit 0 on SIGTERM shutdown, got %d", exitCode)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("serve did not exit after SIGTERM")
	}
}

func TestRunClear(t *testing.T) {
	dir := t.TempDir()
	cacheDir := filepath.Join(dir, ".lyn-cache")
	_ = os.MkdirAll(filepath.Join(cacheDir, "gen"), 0o755)
	_ = os.WriteFile(filepath.Join(cacheDir, "overlay.json"), []byte("{}"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "index_lyn.go"), []byte("// Code generated by lyn from index.lyng; DO NOT EDIT.\n\npackage main"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "lyn_app_gen.go"), []byte("// Code generated by lyn; DO NOT EDIT.\n\npackage main"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "keep.go"), []byte("package main"), 0o644)

	// Add an unreadable subdir to exercise WalkDir err != nil branch
	locked := filepath.Join(dir, "locked")
	_ = os.MkdirAll(locked, 0o000)
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })

	var out, errBuf bytes.Buffer
	if code := Run([]string{"clear", dir}, &out, &errBuf); code != 0 {
		t.Fatalf("clear failed: %d %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "Cleared 3 generated artifact(s)") {
		t.Fatalf("unexpected clear output: %s", out.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "keep.go")); err != nil {
		t.Fatalf("keep.go should remain: %v", err)
	}
	if _, err := os.Stat(cacheDir); !os.IsNotExist(err) {
		t.Fatalf(".lyn-cache should have been removed")
	}
}

func TestRunMakeCommands(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{"lyn.json": "{}"})
	blocker := filepath.Join(t.TempDir(), "blocker")
	_ = os.WriteFile(blocker, []byte("x"), 0o644)
	badDir := filepath.Join(blocker, "nested")

	// make: missing arg
	var out, errBuf bytes.Buffer
	if code := Run([]string{"make"}, &out, &errBuf); code != 1 {
		t.Fatalf("make without args expected 1, got %d", code)
	}
	// make: static with subfolder
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"make", "Cards/Hero", dir}, &out, &errBuf); code != 0 {
		t.Fatalf("make static failed: %d %s", code, errBuf.String())
	}
	heroBytes, err := os.ReadFile(filepath.Join(dir, "ui", "components", "cards", "hero.lyng"))
	if err != nil || !strings.Contains(string(heroBytes), "package cards") {
		t.Fatalf("unexpected static component: err=%v content=%s", err, string(heroBytes))
	}
	// make: island in ui/components
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"make", "Counter", dir, "--island"}, &out, &errBuf); code != 0 {
		t.Fatalf("make island failed: %d %s", code, errBuf.String())
	}
	counterBytes, err := os.ReadFile(filepath.Join(dir, "ui", "components", "counter.lyng"))
	if err != nil || !strings.Contains(string(counterBytes), "lyn.State(0)") {
		t.Fatalf("unexpected island component: err=%v content=%s", err, string(counterBytes))
	}
	// make: error
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"make", "Broken", badDir}, &out, &errBuf); code != 1 {
		t.Fatalf("make badDir expected 1, got %d", code)
	}

	// make:migration
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"make:migration"}, &out, &errBuf); code != 1 {
		t.Fatalf("make:migration no args expected 1, got %d", code)
	}
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"make:migration", "create_users", dir}, &out, &errBuf); code != 0 {
		t.Fatalf("make:migration failed: %d %s", code, errBuf.String())
	}
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"make:migration", "create_users", badDir}, &out, &errBuf); code != 1 {
		t.Fatalf("make:migration badDir expected 1, got %d", code)
	}

	// make:model, make:job, make:workflow, make:mail, make:seeder
	for _, tc := range []struct {
		cmd  string
		name string
		rel  string
	}{
		{"make:model", "Article", "models/article.go"},
		{"make:job", "SendDigest", "jobs/senddigest.go"},
		{"make:workflow", "Onboarding", "workflows/onboarding.go"},
		{"make:mail", "WelcomeMail", "mailers/welcomemail.go"},
		{"make:seeder", "UserSeeder", "database/seeders/userseeder.go"},
	} {
		out.Reset()
		errBuf.Reset()
		if code := Run([]string{tc.cmd}, &out, &errBuf); code != 1 {
			t.Fatalf("%s no args expected 1, got %d", tc.cmd, code)
		}
		out.Reset()
		errBuf.Reset()
		if code := Run([]string{tc.cmd, tc.name, dir}, &out, &errBuf); code != 0 {
			t.Fatalf("%s failed: %d %s", tc.cmd, code, errBuf.String())
		}
		if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(tc.rel))); err != nil {
			t.Fatalf("%s did not create %s: %v", tc.cmd, tc.rel, err)
		}
		out.Reset()
		errBuf.Reset()
		if code := Run([]string{tc.cmd, tc.name, badDir}, &out, &errBuf); code != 1 {
			t.Fatalf("%s badDir expected 1, got %d", tc.cmd, code)
		}
	}
}

func TestRunUICommands(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{"lyn.json": "{}"})

	// ui:list
	var out, errBuf bytes.Buffer
	if code := Run([]string{"ui:list"}, &out, &errBuf); code != 0 {
		t.Fatalf("ui:list failed: %d", code)
	}
	if !strings.Contains(out.String(), "Modal") || !strings.Contains(out.String(), "DataTable") || !strings.Contains(out.String(), "VirtualList") {
		t.Fatalf("unexpected ui:list output:\n%s", out.String())
	}

	// ui:add: missing arg, unknown, valid
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"ui:add"}, &out, &errBuf); code != 1 {
		t.Fatalf("ui:add no args expected 1, got %d", code)
	}
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"ui:add", "NoSuchComp", dir}, &out, &errBuf); code != 1 {
		t.Fatalf("ui:add unknown expected 1, got %d", code)
	}
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"ui:add", "Modal", dir}, &out, &errBuf); code != 0 {
		t.Fatalf("ui:add Modal failed: %d %s", code, errBuf.String())
	}
	modalFile := filepath.Join(dir, "ui", "components", "modal.lyng")
	if _, err := os.Stat(modalFile); err != nil {
		t.Fatalf("expected installed modal.lyng: %v", err)
	}
	// A second ui:add must not overwrite the (possibly edited) component unless --force is given.
	if err := os.WriteFile(modalFile, []byte("// edited\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"ui:add", "Modal", dir}, &out, &errBuf); code != 1 || !strings.Contains(errBuf.String(), "--force") {
		t.Fatalf("ui:add over an existing file expected 1 with a --force hint, got %d %q", code, errBuf.String())
	}
	if b, _ := os.ReadFile(modalFile); string(b) != "// edited\n" {
		t.Fatalf("ui:add without --force overwrote the edited component")
	}
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"ui:add", "Modal", dir, "--force"}, &out, &errBuf); code != 0 {
		t.Fatalf("ui:add --force failed: %d %s", code, errBuf.String())
	}
	if b, _ := os.ReadFile(modalFile); string(b) == "// edited\n" {
		t.Fatalf("ui:add --force did not overwrite the component")
	}

	// ui:export: missing args, missing file, valid
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"ui:export", modalFile}, &out, &errBuf); code != 1 {
		t.Fatalf("ui:export <2 args expected 1, got %d", code)
	}
	bundlePath := filepath.Join(t.TempDir(), "modal.lyn-ui.json")
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"ui:export", filepath.Join(dir, "missing.lyng"), bundlePath}, &out, &errBuf); code != 1 {
		t.Fatalf("ui:export missing file expected 1, got %d", code)
	}
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"ui:export", modalFile, bundlePath}, &out, &errBuf); code != 0 {
		t.Fatalf("ui:export valid failed: %d %s", code, errBuf.String())
	}

	// ui:install: missing args, missing bundle, valid bundle
	installDir := t.TempDir()
	writeTree(t, installDir, map[string]string{"lyn.json": "{}"})
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"ui:install"}, &out, &errBuf); code != 1 {
		t.Fatalf("ui:install no args expected 1, got %d", code)
	}
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"ui:install", filepath.Join(t.TempDir(), "missing.json"), installDir}, &out, &errBuf); code != 1 {
		t.Fatalf("ui:install missing expected 1, got %d", code)
	}
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"ui:install", bundlePath, installDir}, &out, &errBuf); code != 0 {
		t.Fatalf("ui:install valid failed: %d %s", code, errBuf.String())
	}
}

func TestRunToolAndIDETool(t *testing.T) {
	dir := makeRichProject(t)
	aboutFile := filepath.Join(dir, "ui", "pages", "about.lyng")
	indexFile := filepath.Join(dir, "ui", "pages", "index.lyng")

	// Test `cli.Run([]string{"tool", ...})` via swapped os.Stdin
	origStdin := os.Stdin
	rPipe, wPipe, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	_ = wPipe.Close()
	os.Stdin = rPipe
	t.Cleanup(func() {
		os.Stdin = origStdin
		_ = rPipe.Close()
	})
	var out, errBuf bytes.Buffer
	if code := Run([]string{"tool", "symbols", aboutFile}, &out, &errBuf); code != 0 {
		t.Fatalf("Run tool symbols failed: %d", code)
	}
	if !strings.Contains(out.String(), `"components"`) {
		t.Fatalf("expected symbols JSON, got %s", out.String())
	}

	// Usage error (<2 args) and unknown mode
	out.Reset()
	if code := runTool([]string{"check"}, strings.NewReader(""), &out); code != 1 {
		t.Fatalf("expected 1 for missing file arg, got %d", code)
	}
	out.Reset()
	if code := runTool([]string{"bogus", aboutFile}, strings.NewReader(""), &out); code != 1 {
		t.Fatalf("expected 1 for unknown mode, got %d", code)
	}

	// tool check (in project, reading from disk via empty stdin)
	out.Reset()
	if code := runTool([]string{"check", aboutFile}, strings.NewReader(""), &out); code != 0 {
		t.Fatalf("tool check clean failed: %d", code)
	}
	var chkResp map[string]any
	if err := json.Unmarshal(out.Bytes(), &chkResp); err != nil || chkResp["ok"] != true {
		t.Fatalf("expected ok:true from tool check, got %s", out.String())
	}

	// tool check (in project, unsaved broken buffer via stdin)
	out.Reset()
	brokenSrc := "package pages\nfunc About() lyn.Node { return (<div) }\n"
	if code := runTool([]string{"check", aboutFile}, strings.NewReader(brokenSrc), &out); code != 0 {
		t.Fatalf("tool check broken failed: %d", code)
	}
	if err := json.Unmarshal(out.Bytes(), &chkResp); err != nil || chkResp["ok"] != false {
		t.Fatalf("expected ok:false with diagnostics, got %s", out.String())
	}

	// tool check (standalone file outside any lyn.json — clean with RPC + broken)
	standaloneDir := t.TempDir()
	standaloneFile := filepath.Join(standaloneDir, "alone.lyng")
	standaloneValid := `package alone

import "github.com/lynjsx/lyn-go/lyn"

func Greet(name string) string {
	return "hi " + name
}

func Alone(title string) lyn.Node {
	msg := lyn.State("")
	return (
		<div>
			<h1>{title}</h1>
			<button onClick={() => msg = Greet(title)}>Go</button>
			<p>{msg}</p>
		</div>
	)
}
`
	_ = os.WriteFile(standaloneFile, []byte(standaloneValid), 0o644)

	out.Reset()
	if code := runTool([]string{"check", standaloneFile}, strings.NewReader(""), &out); code != 0 {
		t.Fatalf("standalone tool check failed: %d", code)
	}
	if !strings.Contains(out.String(), `"ok":true`) || !strings.Contains(out.String(), "Greet") {
		t.Fatalf("expected standalone serverFunctions, got %s", out.String())
	}

	out.Reset()
	if code := runTool([]string{"check", standaloneFile}, strings.NewReader("package alone\nfunc Bad() lyn.Node { return (<p) }\n"), &out); code != 0 {
		t.Fatalf("standalone tool check error failed: %d", code)
	}
	if !strings.Contains(out.String(), `"ok":false`) {
		t.Fatalf("expected standalone diagnostics, got %s", out.String())
	}

	// tool lookup: empty name
	out.Reset()
	if code := runTool([]string{"lookup", aboutFile}, strings.NewReader(""), &out); code != 0 || !strings.Contains(out.String(), `"found":false`) {
		t.Fatalf("expected found:false for empty lookup, got code=%d out=%s", code, out.String())
	}

	// tool lookup: in-project local component, imported component, local function, imported function, not found
	for _, tc := range []struct {
		file     string
		name     string
		wantFind bool
		wantKind string
	}{
		{aboutFile, "About", true, "component"},
		{aboutFile, "components.Badge", true, "component"},
		{aboutFile, "PingEndpoint", true, "function"},
		{aboutFile, "components.FormatLabel", true, "function"},
		{indexFile, "SaveName", true, "function"},
		{aboutFile, "DoesNotExist", false, ""},
		{standaloneFile, "Alone", true, "component"},
		{standaloneFile, "Greet", true, "function"},
		{standaloneFile, "Nope", false, ""},
	} {
		out.Reset()
		if code := runTool([]string{"lookup", tc.file, tc.name}, strings.NewReader(""), &out); code != 0 {
			t.Fatalf("lookup %s failed: %d", tc.name, code)
		}
		var res map[string]any
		if err := json.Unmarshal(out.Bytes(), &res); err != nil {
			t.Fatalf("lookup %s invalid json: %v", tc.name, err)
		}
		if res["found"] != tc.wantFind {
			t.Fatalf("lookup %s: got found=%v want %v (%s)", tc.name, res["found"], tc.wantFind, out.String())
		}
		if tc.wantFind && res["kind"] != tc.wantKind {
			t.Fatalf("lookup %s: got kind=%v want %s", tc.name, res["kind"], tc.wantKind)
		}
	}

	// tool symbols: standalone
	out.Reset()
	if code := runTool([]string{"symbols", standaloneFile}, strings.NewReader(""), &out); code != 0 {
		t.Fatalf("standalone symbols failed: %d", code)
	}
	if !strings.Contains(out.String(), "Alone") || !strings.Contains(out.String(), "Greet") {
		t.Fatalf("unexpected standalone symbols: %s", out.String())
	}

	// findProjectRoot: directory inside project, nonexistent file inside project, outside project
	if got := findProjectRoot(filepath.Join(dir, "ui", "pages")); got != dir {
		t.Fatalf("findProjectRoot(dir) = %q, want %q", got, dir)
	}
	if got := findProjectRoot(filepath.Join(dir, "ui", "pages", "unsaved.lyng")); got != dir {
		t.Fatalf("findProjectRoot(unsaved) = %q, want %q", got, dir)
	}
	if got := findProjectRoot(standaloneDir); got != "" {
		t.Fatalf("findProjectRoot(outside) = %q, want empty", got)
	}
}

func TestScaffoldErrorsAndHelpers(t *testing.T) {
	if got := sanitizeModName(""); got != "lynapp" {
		t.Fatalf("sanitizeModName(\"\") = %q, want lynapp", got)
	}
	if got := sanitizeModName("My App! 2.0"); got != "my_app__2_0" {
		t.Fatalf("sanitizeModName special = %q", got)
	}

	// ScaffoldApp WriteFile error: pre-create go.mod as a directory
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "go.mod"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := ScaffoldApp(dir, "minimal"); err == nil {
		t.Fatal("expected ScaffoldApp WriteFile error when go.mod is a directory")
	}

	// ScaffoldComponent WriteFile error: pre-create target .lyng path as a directory
	compDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(compDir, "ui", "components", "hero.lyng"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := ScaffoldComponent(compDir, "Hero", false); err == nil {
		t.Fatal("expected ScaffoldComponent WriteFile error")
	}

	// ScaffoldMigration WriteFile error: read-only migrations directory
	migProj := t.TempDir()
	migDir := filepath.Join(migProj, "database", "migrations")
	if err := os.MkdirAll(migDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(migDir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(migDir, 0o755) })
	if _, err := ScaffoldMigration(migProj, "init"); err == nil {
		t.Fatal("expected ScaffoldMigration WriteFile error on read-only dir")
	}
}

func TestReportsDirect(t *testing.T) {
	var buf bytes.Buffer
	res := &compiler.ProjectResult{}
	if code := PrintCheck(&buf, res, "github"); code != 0 {
		t.Fatalf("expected 0 for clean github check, got %d", code)
	}
	buf.Reset()
	if code := PrintCheck(&buf, res, "json"); code != 0 || !strings.Contains(buf.String(), `"ok":true`) {
		t.Fatalf("expected 0 ok:true for clean json check, got %d %s", code, buf.String())
	}

	// Verify rpcServiceName fallback via Directives.Service and [service: ...] output
	buf.Reset()
	svcRes := &compiler.ProjectResult{
		RPCFuncs: []*compiler.FuncInfo{
			{
				FQN:        "app/ui.Charge",
				File:       "ui/billing.lyng",
				Directives: compiler.Directives{Service: "billing"},
			},
		},
	}
	PrintList(&buf, svcRes, false)
	if !strings.Contains(buf.String(), "[service: billing]") {
		t.Fatalf("expected [service: billing] in PrintList text, got:\n%s", buf.String())
	}
	buf.Reset()
	PrintList(&buf, svcRes, true)
	if !strings.Contains(buf.String(), `"service": "billing"`) {
		t.Fatalf("expected service field in PrintList json, got:\n%s", buf.String())
	}
}

type failingQueueDriver struct {
	queue.Driver
	failList  bool
	failRetry bool
}

func (d *failingQueueDriver) Failed(ctx context.Context) ([]queue.FailedJob, error) {
	if d.failList {
		return nil, errors.New("driver failed list error")
	}
	return d.Driver.Failed(ctx)
}

func (d *failingQueueDriver) RetryFailed(ctx context.Context, id string) error {
	if d.failRetry {
		return errors.New("driver retry error")
	}
	return d.Driver.RetryFailed(ctx, id)
}

func makeServiceProject(t *testing.T) string {
	t.Helper()
	dir := makeRichProject(t)
	billingSrc := `package pages

import (
	"context"
	"github.com/lynjsx/lyn-go/lyn"
)

//lyn:service billing
func ChargeInvoice(ctx context.Context, amount int) string {
	return "paid"
}

//lyn:service reports
func BuildReport(name string) string {
	return name
}

func BillingPage() lyn.Node {
	status := lyn.State("")
	return (
		<div>
			<button onClick={() => status = ChargeInvoice(100)}>Pay</button>
			<button onClick={() => status = BuildReport("q4")}>Report</button>
			<p>{status}</p>
		</div>
	)
}
`
	if err := os.WriteFile(filepath.Join(dir, "ui", "pages", "billing.lyng"), []byte(billingSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestSpaceSeparatedFlagsAndNewCommands(t *testing.T) {
	// 1. Space-separated value flags across new, check, compile, build, serve
	if v, next, ok := parseFlagValue([]string{"--port", "8989"}, 0, "--port"); !ok || v != "8989" || next != 1 {
		t.Fatalf("parseFlagValue space failed: v=%q next=%d ok=%v", v, next, ok)
	}
	if _, _, ok := parseFlagValue([]string{"--port"}, 0, "--port"); ok {
		t.Fatal("parseFlagValue should not match dangling flag")
	}

	var out, errBuf bytes.Buffer
	presetDir := filepath.Join(t.TempDir(), "app-preset")
	if code := Run([]string{"new", presetDir, "--preset", "minimal"}, &out, &errBuf); code != 0 {
		t.Fatalf("new --preset minimal failed: %d %s", code, errBuf.String())
	}

	svcDir := makeServiceProject(t)

	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"check", svcDir, "--format", "json"}, &out, &errBuf); code != 0 || !strings.Contains(out.String(), `"ok":true`) {
		t.Fatalf("check --format json failed: code=%d out=%s err=%s", code, out.String(), errBuf.String())
	}

	indexFile := filepath.Join(svcDir, "ui", "pages", "index.lyng")
	outGo := filepath.Join(t.TempDir(), "space.go")
	outJS := filepath.Join(t.TempDir(), "space.js")
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"compile", indexFile, "--out-go", outGo, "--out-js", outJS}, &out, &errBuf); code != 0 {
		t.Fatalf("compile space flags failed: %d %s", code, errBuf.String())
	}
	if _, err := os.Stat(outGo); err != nil {
		t.Fatalf("expected outGo from space flag: %v", err)
	}
	if _, err := os.Stat(outJS); err != nil {
		t.Fatalf("expected outJS from space flag: %v", err)
	}

	spaceBin := filepath.Join(t.TempDir(), "spacebin")
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"build", svcDir, "--out", spaceBin}, &out, &errBuf); code != 0 {
		t.Fatalf("build --out space flag failed: %d %s", code, errBuf.String())
	}
	if _, err := os.Stat(spaceBin); err != nil {
		t.Fatalf("expected built binary: %v", err)
	}

	// serve with space-separated --host, --port, --root, --split, --replicas, --service
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{
		"serve", filepath.Join(t.TempDir(), "missing"),
		"--host", "0.0.0.0",
		"--port", "8989",
		"--root", "Comp",
		"--split",
		"--replicas", "2",
		"--service", "billing",
	}, &out, &errBuf); code != 1 {
		t.Fatalf("expected exit 1 for missing serve target with space flags, got %d", code)
	}

	// 2. lyn list shows [service: billing] and includes service in --json
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"list", svcDir}, &out, &errBuf); code != 0 {
		t.Fatalf("list text failed: %d %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "[service: billing]") || !strings.Contains(out.String(), "[service: reports]") {
		t.Fatalf("expected service tags in list output:\n%s", out.String())
	}
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"list", svcDir, "--json"}, &out, &errBuf); code != 0 {
		t.Fatalf("list --json failed: %d %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), `"service": "billing"`) {
		t.Fatalf("expected service field in list --json:\n%s", out.String())
	}

	// 3. lyn split:plan (text, --json, empty project, unreadable error)
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"split:plan", svcDir, "--replicas", "2", "--port", "9000"}, &out, &errBuf); code != 0 {
		t.Fatalf("split:plan text failed: %d %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "Discovered services (2):") ||
		!strings.Contains(out.String(), "LYN_SERVICE=billing LYN_ADDR=127.0.0.1:9001") ||
		!strings.Contains(out.String(), "LYN_SERVICE=gateway") ||
		!strings.Contains(out.String(), "LYN_SPLIT_SERVICES=") {
		t.Fatalf("unexpected split:plan text output:\n%s", out.String())
	}

	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"split:plan", svcDir, "--replicas=2", "--port=9000", "--json"}, &out, &errBuf); code != 0 {
		t.Fatalf("split:plan --json failed: %d %s", code, errBuf.String())
	}
	var planJSON map[string]any
	if err := json.Unmarshal(out.Bytes(), &planJSON); err != nil {
		t.Fatalf("split:plan --json invalid: %v\n%s", err, out.String())
	}
	if planJSON["basePort"].(float64) != 9000 || planJSON["replicas"].(float64) != 2 {
		t.Fatalf("unexpected split:plan json: %+v", planJSON)
	}

	out.Reset()
	errBuf.Reset()
	emptyApp := t.TempDir()
	writeTree(t, emptyApp, map[string]string{"lyn.json": "{}"})
	if code := Run([]string{"split:plan", emptyApp}, &out, &errBuf); code != 0 || !strings.Contains(out.String(), "No //lyn:service") {
		t.Fatalf("expected no-services message, got code=%d out=%s", code, out.String())
	}

	unreadableDir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(unreadableDir, "ui"), 0o755)
	unreadableFile := filepath.Join(unreadableDir, "ui", "locked.lyng")
	_ = os.WriteFile(unreadableFile, []byte("package ui\n"), 0o000)
	t.Cleanup(func() { _ = os.Chmod(unreadableFile, 0o644) })
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"split:plan", unreadableDir}, &out, &errBuf); code != 1 {
		t.Fatalf("expected exit 1 on unreadable file in split:plan, got %d", code)
	}

	// 4. lyn lsp via lspIn hook
	var lspReqBuf bytes.Buffer
	_ = lsp.WriteMessage(&lspReqBuf, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{}})
	_ = lsp.WriteMessage(&lspReqBuf, map[string]any{"jsonrpc": "2.0", "id": 2, "method": "shutdown"})
	_ = lsp.WriteMessage(&lspReqBuf, map[string]any{"jsonrpc": "2.0", "method": "exit"})
	origLspIn := lspIn
	lspIn = &lspReqBuf
	t.Cleanup(func() { lspIn = origLspIn })

	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"lsp"}, &out, &errBuf); code != 0 {
		t.Fatalf("lyn lsp failed: code=%d err=%s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), `"lyn-lsp"`) || !strings.Contains(out.String(), lsp.Version) {
		t.Fatalf("unexpected lyn lsp output: %s", out.String())
	}
}

func TestQueueAndScheduleCommands(t *testing.T) {
	// Isolate queue.Default and schedule.Default
	origQueue := queue.Default
	memDrv := queue.NewMemoryDriver()
	queue.Default = queue.NewManager(memDrv)
	t.Cleanup(func() { queue.Default = origQueue })

	origSched := schedule.Default
	schedule.Default = schedule.New()
	t.Cleanup(func() { schedule.Default = origSched })

	// The commands as the app's own binary runs them (app_console_test.go goes through `lyn` and a build)
	consoleCtx := func() (context.Context, context.CancelFunc) { return context.WithCancel(context.Background()) }
	inProcess := func(args []string, stdout, stderr *bytes.Buffer) int {
		cctx, cancel := consoleCtx()
		defer cancel()
		code, ok := lyn.RunConsoleCommand(cctx, args[0], args[1:], stdout, stderr)
		if !ok {
			t.Fatalf("no console command %s", args[0])
		}
		return code
	}

	type cliJob struct {
		ID   string `json:"id"`
		Fail bool   `json:"fail"`
	}
	ranIDs := make([]string, 0)
	queue.Register("CLIJob", func(ctx context.Context, j cliJob) error {
		if j.Fail {
			return errors.New("intentional job error")
		}
		ranIDs = append(ranIDs, j.ID)
		return nil
	})

	// Empty queue:failed (text & json)
	var out, errBuf bytes.Buffer
	if code := inProcess([]string{"queue:failed"}, &out, &errBuf); code != 0 || !strings.Contains(out.String(), "No failed jobs") {
		t.Fatalf("empty queue:failed text unexpected: %d %s", code, out.String())
	}
	out.Reset()
	if code := inProcess([]string{"queue:failed", "--json"}, &out, &errBuf); code != 0 || strings.TrimSpace(out.String()) != "[]" {
		t.Fatalf("empty queue:failed json unexpected: %d %s", code, out.String())
	}

	// Dispatch jobs: ready on high, failing on default (maxTries=1), delayed on default, plus 2 dead-lettered jobs
	ctx := context.Background()
	_, _ = queue.Dispatch(ctx, cliJob{ID: "ok1"}, queue.OnQueue("high"))
	_, _ = queue.Dispatch(ctx, cliJob{ID: "fail1", Fail: true}, queue.OnQueue("default"), queue.WithMaxTries(1))
	_, _ = queue.Dispatch(ctx, cliJob{ID: "later"}, queue.WithDelay(time.Hour))
	queue.Default.ReportProgress("job_p", 50, "halfway")
	_ = memDrv.Fail(ctx, queue.Envelope{ID: "dead_1", Name: "CLIJob", Queue: "default"}, errors.New("boom 1"))
	_ = memDrv.Fail(ctx, queue.Envelope{ID: "dead_2", Name: "CLIJob", Queue: "high"}, errors.New("boom 2"))

	// queue:status (text & --json)
	out.Reset()
	if code := inProcess([]string{"queue:status"}, &out, &errBuf); code != 0 || !strings.Contains(out.String(), "Pending:") || !strings.Contains(out.String(), "Tracked Progress:") {
		t.Fatalf("queue:status text failed: %d %s", code, out.String())
	}
	out.Reset()
	if code := inProcess([]string{"queue:status", "--json"}, &out, &errBuf); code != 0 {
		t.Fatalf("queue:status --json failed: %d", code)
	}
	var st queue.QueueStats
	if err := json.Unmarshal(out.Bytes(), &st); err != nil || st.Pending != 2 || st.Delayed != 1 || st.Failed != 2 || st.TrackedProgress != 1 {
		t.Fatalf("unexpected queue:status json: err=%v stats=%+v", err, st)
	}

	// queue:failed (populated text & --json)
	out.Reset()
	if code := inProcess([]string{"queue:failed"}, &out, &errBuf); code != 0 || !strings.Contains(out.String(), "dead_1") {
		t.Fatalf("queue:failed text failed: %d %s", code, out.String())
	}
	out.Reset()
	if code := inProcess([]string{"queue:failed", "--json"}, &out, &errBuf); code != 0 || !strings.Contains(out.String(), "dead_2") {
		t.Fatalf("queue:failed json failed: %d %s", code, out.String())
	}

	// queue:retry: missing arg, unknown ID, single ID, --all
	out.Reset()
	errBuf.Reset()
	if code := inProcess([]string{"queue:retry"}, &out, &errBuf); code != 1 {
		t.Fatalf("queue:retry no args expected 1, got %d", code)
	}
	out.Reset()
	errBuf.Reset()
	if code := inProcess([]string{"queue:retry", "nope"}, &out, &errBuf); code != 1 {
		t.Fatalf("queue:retry unknown expected 1, got %d", code)
	}
	out.Reset()
	errBuf.Reset()
	if code := inProcess([]string{"queue:retry", "dead_1"}, &out, &errBuf); code != 0 || !strings.Contains(out.String(), "dead_1") {
		t.Fatalf("queue:retry dead_1 failed: %d %s %s", code, out.String(), errBuf.String())
	}
	out.Reset()
	errBuf.Reset()
	if code := inProcess([]string{"queue:retry", "--all"}, &out, &errBuf); code != 0 || !strings.Contains(out.String(), "Re-queued 1 failed job") {
		t.Fatalf("queue:retry --all failed: %d %s %s", code, out.String(), errBuf.String())
	}

	// queue:work --queue high,default --stop-when-empty
	out.Reset()
	errBuf.Reset()
	if code := inProcess([]string{"queue:work", "--queue", "high,default", "--stop-when-empty"}, &out, &errBuf); code != 0 {
		t.Fatalf("queue:work stop-when-empty failed: %d %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "Processed ") || !strings.Contains(errBuf.String(), "intentional job error") {
		t.Fatalf("unexpected queue:work output: out=%q err=%q", out.String(), errBuf.String())
	}
	// queue:work with empty comma list falls back to default queue
	out.Reset()
	errBuf.Reset()
	if code := inProcess([]string{"queue:work", "--queue= , ", "--stop-when-empty"}, &out, &errBuf); code != 0 || !strings.Contains(out.String(), "default") {
		t.Fatalf("queue:work fallback default failed: %d %s", code, out.String())
	}

	// queue:work continuous mode exited via context cancel
	consoleCtx = func() (context.Context, context.CancelFunc) {
		return context.WithTimeout(context.Background(), 25*time.Millisecond)
	}
	out.Reset()
	errBuf.Reset()
	if code := inProcess([]string{"queue:work", "--queue=default"}, &out, &errBuf); code != 0 || !strings.Contains(out.String(), "Starting Lyn queue worker") {
		t.Fatalf("queue:work continuous failed: %d %s", code, out.String())
	}

	// Driver error branches for queue:failed and queue:retry --all
	badDrv := &failingQueueDriver{Driver: memDrv, failList: true}
	queue.Default.UseDriver(badDrv)
	out.Reset()
	errBuf.Reset()
	if code := inProcess([]string{"queue:failed"}, &out, &errBuf); code != 1 {
		t.Fatalf("expected 1 on driver Failed() error, got %d", code)
	}
	out.Reset()
	errBuf.Reset()
	if code := inProcess([]string{"queue:retry", "--all"}, &out, &errBuf); code != 1 {
		t.Fatalf("expected 1 on retry --all Failed() error, got %d", code)
	}
	badDrv.failList = false
	badDrv.failRetry = true
	for _, id := range []string{"dead_3", "dead_4"} {
		_ = memDrv.Fail(ctx, queue.Envelope{ID: id, Name: "CLIJob", Queue: "default"}, errors.New("boom 3"))
	}
	out.Reset()
	errBuf.Reset()
	if code := inProcess([]string{"queue:retry", "--all"}, &out, &errBuf); code != 1 {
		t.Fatalf("expected 1 on retry --all RetryFailed() error, got %d", code)
	}
	if errs := errBuf.String(); !strings.Contains(errs, "dead_3") || !strings.Contains(errs, "dead_4") {
		t.Fatalf("one job that can't go back holds up the others: %s", errs)
	}

	// Also cover nil slice returned from SyncDriver in queue:failed --json
	queue.Default.UseDriver(queue.NewSyncDriver())
	out.Reset()
	if code := inProcess([]string{"queue:failed", "--json"}, &out, &errBuf); code != 0 || strings.TrimSpace(out.String()) != "[]" {
		t.Fatalf("expected [] for nil failed slice, got %d %s", code, out.String())
	}

	// --- Schedule commands ---
	// Empty schedule:list (text & --json) and schedule:run
	out.Reset()
	if code := inProcess([]string{"schedule:list"}, &out, &errBuf); code != 0 || !strings.Contains(out.String(), "No scheduled tasks") {
		t.Fatalf("empty schedule:list failed: %d %s", code, out.String())
	}
	out.Reset()
	if code := inProcess([]string{"schedule:list", "--json"}, &out, &errBuf); code != 0 || strings.TrimSpace(out.String()) != "[]" {
		t.Fatalf("empty schedule:list --json failed: %d %s", code, out.String())
	}
	out.Reset()
	if code := inProcess([]string{"schedule:run"}, &out, &errBuf); code != 0 || !strings.Contains(out.String(), "No scheduled tasks are due") {
		t.Fatalf("empty schedule:run failed: %d %s", code, out.String())
	}

	// Register due task & passing run
	ranTask := false
	schedule.Default.Call("heartbeat", func(context.Context) error {
		ranTask = true
		return nil
	}).EveryMinute().WithoutOverlapping().Describe("Ping check")

	out.Reset()
	if code := inProcess([]string{"schedule:list"}, &out, &errBuf); code != 0 || !strings.Contains(out.String(), "heartbeat") || !strings.Contains(out.String(), "[no-overlap]") || !strings.Contains(out.String(), "Ping check") {
		t.Fatalf("schedule:list text failed: %d %s", code, out.String())
	}
	out.Reset()
	if code := inProcess([]string{"schedule:list", "--json"}, &out, &errBuf); code != 0 || !strings.Contains(out.String(), `"heartbeat"`) {
		t.Fatalf("schedule:list --json failed: %d %s", code, out.String())
	}
	out.Reset()
	errBuf.Reset()
	if code := inProcess([]string{"schedule:run"}, &out, &errBuf); code != 0 || !ranTask || !strings.Contains(out.String(), "[OK]") {
		t.Fatalf("schedule:run ok failed: code=%d ran=%v out=%s err=%s", code, ranTask, out.String(), errBuf.String())
	}

	// Failing scheduled task -> exit 1 + [FAIL]
	schedule.Default.Call("broken-task", func(context.Context) error {
		return errors.New("cron failure")
	}).EveryMinute()
	out.Reset()
	errBuf.Reset()
	if code := inProcess([]string{"schedule:run"}, &out, &errBuf); code != 1 || !strings.Contains(errBuf.String(), "[FAIL] broken-task") {
		t.Fatalf("schedule:run failing expected 1, got code=%d out=%s err=%s", code, out.String(), errBuf.String())
	}

	// schedule:work exited cleanly via signal context cancel
	consoleCtx = func() (context.Context, context.CancelFunc) {
		return context.WithTimeout(context.Background(), 20*time.Millisecond)
	}
	out.Reset()
	errBuf.Reset()
	if code := inProcess([]string{"schedule:work"}, &out, &errBuf); code != 0 || !strings.Contains(out.String(), "Starting Lyn scheduler") {
		t.Fatalf("schedule:work failed: %d %s", code, out.String())
	}
}
