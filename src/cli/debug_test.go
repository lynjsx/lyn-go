package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/src/dev"
)

// `lyn debug` starts Delve in the project with the generated code, the arguments and the exit codes it should.
func TestDebugStartsDelve(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in for dlv is a shell script")
	}
	dir := makeRichProject(t)
	var out, errOut bytes.Buffer
	t.Setenv("PATH", t.TempDir())
	if code := Run([]string{"debug", dir}, &out, &errOut); code != 1 || !strings.Contains(errOut.String(), "go install github.com/go-delve/delve") {
		t.Fatalf("without dlv: %d %s", code, errOut.String())
	}

	bin := t.TempDir()
	dlv := func(script string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(bin, "dlv"), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	run := func(args ...string) (int, string, string) {
		out.Reset()
		errOut.Reset()
		code := Run(append([]string{"debug"}, args...), &out, &errOut)
		return code, out.String(), errOut.String()
	}

	dlv("#!/bin/sh\necho \"in $PWD\"\nfor a in \"$@\"; do echo \"arg $a\"; done\n")
	code, got, _ := run(dir, "--headless", "--", "--listen=:2345", "x y")
	real, _ := filepath.EvalSymlinks(dir)
	if code != 0 || !strings.Contains(got, "\narg debug\narg --build-flags=-overlay=") || !strings.HasSuffix(got, "\narg --headless\narg --listen=:2345\narg x y\narg .\n") ||
		!(strings.Contains(got, "in "+dir+"\n") || strings.Contains(got, "in "+real+"\n")) {
		t.Errorf("%d\n%s", code, got)
	}
	// Delve ends with a status of its own when the program still ran: that is no error
	dlv("#!/bin/sh\nexit 3\n")
	if code, _, errText := run(dir); code != 0 || errText != "" {
		t.Errorf("after quit: %d %s", code, errText)
	}
	dlv("#!/no/such/interpreter\n")
	if code, _, errText := run(dir); code != 1 || !strings.Contains(errText, "could not launch dlv") {
		t.Errorf("a dlv that can't start: %d %s", code, errText)
	}

	// Mistakes in the project are shown instead of started
	dlv("#!/bin/sh\necho started\n")
	if code, got, errText := run(filepath.Join(dir, "missing")); code != 1 || strings.Contains(got, "started") || !strings.Contains(errText, "no such file") {
		t.Errorf("no such project: %d %s %s", code, got, errText)
	}
	if err := os.WriteFile(filepath.Join(dir, "ui", "pages", "bad.lyng"), []byte("package pages\n\nfunc Bad() lyn.Node {\n\treturn (<div>\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, got, errText := run(dir); code != 1 || strings.Contains(got, "started") || !strings.Contains(errText, "bad.lyng") {
		t.Errorf("a page with a mistake: %d %s %s", code, got, errText)
	}
}

func TestServeOptions(t *testing.T) {
	dir := t.TempDir()
	page := filepath.Join(dir, "index.lyng")
	for name, body := range map[string]string{"lyn.json": `{"port": 9123, "pages": 5}`, "index.lyng": "package main\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// A page's own path is a target too, and lyn.json's port counts although another key is wrong
	want := dev.ServeOptions{Target: page, Host: "127.0.0.1", Port: 9123, Hot: true}
	if got, err := parseServeOptions([]string{page}); err != nil || got != want {
		t.Errorf("%+v", got)
	}
	want = dev.ServeOptions{Target: dir, Host: "0.0.0.0", Port: 9200, RootComp: "Home", Replicas: 3, Service: "api", Reuse: true, Split: true}
	got, _ := parseServeOptions([]string{"--host=0.0.0.0", "--port", "9200", "--root", "Home", "--replicas=3", "--service", "api", "--no-hot", "--reuse", "--split", dir})
	if got != want {
		t.Errorf("%+v", got)
	}
}

// `lyn new` leaves a folder with other files alone; .git by itself is fine, and --force adds the app to the files.
func TestNewInAFolderWithOtherFiles(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "my shop")
	if err := os.MkdirAll(filepath.Join(dir, "notes"), 0o755); err != nil {
		t.Fatal(err)
	}
	mine := map[string]string{"notes/todo.txt": "buy milk", "README.md": "# Mine", ".hidden": "x"}
	for rel, body := range mine {
		if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(rel)), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var out, errOut bytes.Buffer
	if code := Run([]string{"new", dir}, &out, &errOut); code != 1 || !strings.Contains(errOut.String(), "isn't empty") {
		t.Fatalf("%d %s", code, errOut.String())
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 3 {
		t.Errorf("files were written: %v", entries)
	}
	cloned := filepath.Join(t.TempDir(), "cloned")
	if err := os.MkdirAll(filepath.Join(cloned, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if code := Run([]string{"new", cloned}, &out, &errOut); code != 0 {
		t.Errorf("beside .git: %d %s", code, errOut.String())
	}
	if code := Run([]string{"new", dir, "--force"}, &out, &errOut); code != 0 {
		t.Fatalf("%d %s", code, errOut.String())
	}
	for rel, body := range mine {
		if b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel))); err != nil || string(b) != body {
			t.Errorf("%s: %q %v", rel, b, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "lyn.json")); err != nil {
		t.Error(err)
	}
	// A second time refuses, and leaves a changed page alone
	page := filepath.Join(dir, "ui", "pages", "index.lyng")
	if err := os.WriteFile(page, []byte("mine now"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code := Run([]string{"new", dir}, &out, &errOut); code != 1 || !strings.Contains(errOut.String(), "isn't empty") {
		t.Errorf("a second time: %d %s", code, errOut.String())
	}
	if b, _ := os.ReadFile(page); string(b) != "mine now" {
		t.Error("the page was overwritten")
	}
}

// A mistyped folder is an error everywhere, not a project without mistakes, and isn't created.
func TestCommandsRefuseAFolderThatIsNotThere(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "shpo")
	file := filepath.Join(t.TempDir(), "note.txt")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{missing, file} {
		for _, cmd := range []string{"check", "list", "compile", "build", "split:plan"} {
			var out, errOut bytes.Buffer
			if code := Run([]string{cmd, target}, &out, &errOut); code != 1 || errOut.Len() == 0 {
				t.Errorf("%s %s: %d %s%s", cmd, filepath.Base(target), code, out.String(), errOut.String())
			}
		}
	}
	if _, err := os.Stat(missing); err == nil {
		t.Error("the folder was created")
	}
}

func serveOptionsOf(t *testing.T, args []string) dev.ServeOptions {
	t.Helper()
	opts, err := parseServeOptions(args)
	if err != nil {
		t.Fatal(err)
	}
	return opts
}
