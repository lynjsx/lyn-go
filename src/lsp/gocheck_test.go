package lsp

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The Go check needs the go command (go list -export) and a module that requires the lyn package:
// the test project points at this checkout with a replace directive.
func makeGoCheckProject(t *testing.T) (root, pagePath, pageSrc string) {
	t.Helper()
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go command not found")
	}
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	root = t.TempDir()
	write := func(rel, src string) {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module gocheckapp\n\ngo 1.24\n\nrequire github.com/lynjsx/lyn-go v0.0.0\n\nreplace github.com/lynjsx/lyn-go => "+filepath.ToSlash(repo)+"\n")
	write("lyn.json", `{"sources":{"ui":""},"navigation":"spa"}`)
	write("store/store.go", `package store

func Total(items []int) int {
	n := 0
	for _, v := range items {
		n += v
	}
	return n
}
`)
	write("ui/pages/helpers.lyng", `package pages

func Label(n int) string {
	if n == 1 {
		return "item"
	}
	return "items"
}
`)
	pageSrc = `package pages

import (
	"fmt"
	"strings"

	"github.com/lynjsx/lyn-go/lyn"
	"gocheckapp/store"
)

func Index() lyn.Node {
	count := lyn.State(0)
	level := lyn.State("low")
	title := strings.ToUpper("cart")
	total := store.Total([]int{1, 2, 3})
	summary := fmt.Sprintf("%d %s", total, Label(total))
	return (
		<main>
			<h1>{title}</h1>
			<p>{summary}</p>
			<p>{count} / {level}</p>
			<button onClick={() => {
				count = count + 1
				level = "high"
			}}>Add</button>
		</main>
	)
}
`
	pagePath = filepath.Join(root, "ui", "pages", "index.lyng")
	write("ui/pages/index.lyng", pageSrc)
	return root, pagePath, pageSrc
}

func mustReplace(t *testing.T, src, old, new string) string {
	t.Helper()
	if !strings.Contains(src, old) {
		t.Fatalf("%q not in the page", old)
	}
	return strings.Replace(src, old, new, 1)
}

// lineOf returns the 0-based line of the first occurrence of substr.
func lineOf(t *testing.T, src, substr string) int {
	t.Helper()
	l, _ := lineColOf(t, src, substr)
	return l
}

func assertOneDiag(t *testing.T, diags []Diagnostic, line int, msg string) {
	t.Helper()
	if len(diags) != 1 {
		t.Fatalf("want 1 diagnostic (%s on line %d), got %+v", msg, line+1, diags)
	}
	d := diags[0]
	if d.Range.Start.Line != line || !strings.Contains(d.Message, msg) || d.Severity != 1 {
		t.Fatalf("want error %q on line %d, got %+v", msg, line+1, d)
	}
}

func TestGoCheckCleanPageHasNoDiagnostics(t *testing.T) {
	_, pagePath, src := makeGoCheckProject(t)
	a := NewAnalyzer()
	uri := PathToURI(pagePath)
	if d := a.Diagnostics(uri, src); len(d) != 0 {
		t.Fatalf("Lyn diagnostics on a clean page: %+v", d)
	}
	if d := a.GoDiagnostics(uri, src); len(d) != 0 {
		t.Fatalf("Go diagnostics on a clean page: %+v", d)
	}
}

func TestGoCheckUndefinedNames(t *testing.T) {
	_, pagePath, src := makeGoCheckProject(t)
	a := NewAnalyzer()
	uri := PathToURI(pagePath)
	cases := []struct {
		name, old, new, at string
	}{
		// the user's case: an assignment to a name that was never declared
		{"component body", `title := strings.ToUpper("cart")`, `title := strings.ToUpper("cart")
	comment = "high"`, `comment = "high"`},
		{"use in the body", `fmt.Sprintf("%d %s", total,`, `fmt.Sprintf("%d %s", nosuchvar,`, `nosuchvar`},
		{"markup", `<h1>{title}</h1>`, `<h1>{title}{nosuchvar}</h1>`, `nosuchvar`},
		// event handlers become JavaScript, so Go never sees them: checked against the package scope
		{"handler assignment", `level = "high"`, `comment = "high"`, `comment = "high"`},
		{"handler use", `count = count + 1`, `count = nosuchvar + 1`, `nosuchvar`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			bad := mustReplace(t, src, c.old, c.new)
			if d := a.Diagnostics(uri, bad); len(d) != 0 {
				t.Fatalf("unexpected Lyn diagnostics: %+v", d)
			}
			name := strings.Fields(strings.TrimSpace(c.at))[0]
			d := a.GoDiagnostics(uri, bad)
			assertOneDiag(t, d, lineOf(t, bad, c.at), "undefined: "+name)
			if d[0].Source != "go" {
				t.Fatalf("source = %q, want go", d[0].Source)
			}
			if _, col := lineColOf(t, bad, c.at); d[0].Range.Start.Character != col || d[0].Range.End.Character != col+len(name) {
				t.Fatalf("range %+v, want columns %d-%d", d[0].Range, col, col+len(name))
			}
		})
	}
}

func TestGoCheckTypeErrors(t *testing.T) {
	_, pagePath, src := makeGoCheckProject(t)
	a := NewAnalyzer()
	uri := PathToURI(pagePath)

	bad := mustReplace(t, src, `store.Total([]int{1, 2, 3})`, `store.Total("three")`)
	assertOneDiag(t, a.GoDiagnostics(uri, bad), lineOf(t, bad, `store.Total("three")`), `cannot use "three"`)

	// lyn.X calls run on the render context: the message names lyn.Query, not generated code
	bad = mustReplace(t, src, `title := strings.ToUpper("cart")`, `title := lyn.Query("t", 3)`)
	d := a.GoDiagnostics(uri, bad)
	assertOneDiag(t, d, lineOf(t, bad, `lyn.Query("t", 3)`), "lyn.Query")
	if strings.Contains(d[0].Message, "__lyn") {
		t.Fatalf("message shows generated code: %q", d[0].Message)
	}

	bad = mustReplace(t, src, `title := strings.ToUpper("cart")`, `title := strings.ToUpper("cart")
	unused := 1`)
	assertOneDiag(t, a.GoDiagnostics(uri, bad), lineOf(t, bad, "unused := 1"), "declared and not used: unused")

	// a type error in a sibling .lyng file of the same package is not this page's
	if d := a.GoDiagnostics(PathToURI(filepath.Join(filepath.Dir(pagePath), "helpers.lyng")), "package pages\n\nfunc Label(n int) string {\n\treturn n\n}\n"); len(d) != 1 || d[0].Range.Start.Line != 3 {
		t.Fatalf("helpers.lyng: %+v", d)
	}
}

func TestGoCheckTrailingPlus(t *testing.T) {
	_, pagePath, src := makeGoCheckProject(t)
	a := NewAnalyzer()
	uri := PathToURI(pagePath)

	// in the component body: Go's parser stops at the next line, which can't continue the sum
	bad := mustReplace(t, src, `title := strings.ToUpper("cart")`, `title := strings.ToUpper("cart") +`)
	d := a.Diagnostics(uri, bad)
	if len(d) == 0 || d[0].Range.Start.Line != lineOf(t, bad, "total := store") {
		t.Fatalf("body trailing +: %+v", d)
	}
	if g := a.GoDiagnostics(uri, bad); len(g) != 0 {
		t.Fatalf("Go check must not run on a page with Lyn errors: %+v", g)
	}

	// in an event handler: reported at the token that ends the expression, not the handler's start
	bad = mustReplace(t, src, `level = "high"`, `level = "high" +`)
	d = a.Diagnostics(uri, bad)
	want := lineOf(t, bad, `level = "high" +`) + 1
	if len(d) != 1 || d[0].Range.Start.Line != want || !strings.Contains(d[0].Message, "syntax error") {
		t.Fatalf("handler trailing +: want a syntax error on line %d, got %+v", want+1, d)
	}

	// in markup
	bad = mustReplace(t, src, `<p>{summary}</p>`, `<p>{summary +}</p>`)
	d = a.Diagnostics(uri, bad)
	if len(d) != 1 || d[0].Range.Start.Line != lineOf(t, bad, `{summary +}`) {
		t.Fatalf("markup trailing +: %+v", d)
	}
}

func TestGoCheckWithoutToolchain(t *testing.T) {
	_, pagePath, src := makeGoCheckProject(t)
	oldList, oldLog := goListFn, goCheckLog
	defer func() { goListFn, goCheckLog = oldList, oldLog }()
	goListFn = func(context.Context, string, ...string) ([]byte, error) {
		return nil, errors.New(`exec: "go": executable file not found in $PATH`)
	}
	var log bytes.Buffer
	goCheckLog = &log
	goExports = &exportCache{projects: map[string]*projectExports{}, logged: map[string]bool{}}
	defer func() { goExports = &exportCache{projects: map[string]*projectExports{}, logged: map[string]bool{}} }()

	bad := mustReplace(t, src, `level = "high"`, `comment = "high"`)
	a := NewAnalyzer()
	for i := 0; i < 2; i++ {
		if d := a.GoDiagnostics(PathToURI(pagePath), bad); len(d) != 0 {
			t.Fatalf("without go, the Go check must report nothing: %+v", d)
		}
	}
	if n := strings.Count(log.String(), "Go check skipped"); n != 1 {
		t.Fatalf("want one log line, got %q", log.String())
	}
}

func TestGoCheckNotInModule(t *testing.T) {
	// single files and projects whose module lacks the lyn package give no Go diagnostics
	a := NewAnalyzer()
	if d := a.GoDiagnostics("untitled:1", "package pages\nfunc X() { y = 1 }\n"); len(d) != 0 {
		t.Fatalf("single file: %+v", d)
	}
	_, aboutPath, _, _ := makeLSPProject(t)
	src, _ := os.ReadFile(aboutPath)
	var log bytes.Buffer
	oldLog := goCheckLog
	goCheckLog = &log
	defer func() { goCheckLog = oldLog }()
	if d := a.GoDiagnostics(PathToURI(aboutPath), string(src)); len(d) != 0 {
		t.Fatalf("module without lyn: %+v", d)
	}
}

// The server publishes the Lyn diagnostics at once and adds Go's when the check finishes.
func TestServerPublishesGoDiagnostics(t *testing.T) {
	_, pagePath, src := makeGoCheckProject(t)
	uri := PathToURI(pagePath)
	bad := mustReplace(t, src, `level = "high"`, `comment = "high"`)

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	srv := NewServer()
	srv.GoCheckDelay = 10 * time.Millisecond
	done := make(chan int, 1)
	go func() { done <- srv.Serve(inR, outW); outW.Close() }()

	msgs := make(chan map[string]any, 16)
	go func() {
		br := bufio.NewReader(outR)
		for {
			m, err := ReadMessage(br)
			if err != nil {
				close(msgs)
				return
			}
			msgs <- m
		}
	}()
	send := func(m map[string]any) {
		if err := WriteMessage(inW, m); err != nil {
			t.Fatal(err)
		}
	}
	// next waits for the next diagnostics of uri that satisfy ok
	next := func(ok func([]any) bool) []any {
		t.Helper()
		timeout := time.After(60 * time.Second)
		for {
			select {
			case m, open := <-msgs:
				if !open {
					t.Fatal("server closed")
				}
				if m["method"] != "textDocument/publishDiagnostics" {
					continue
				}
				p := m["params"].(map[string]any)
				if p["uri"] != uri {
					continue
				}
				d, _ := p["diagnostics"].([]any)
				if ok(d) {
					return d
				}
			case <-timeout:
				t.Fatal("no diagnostics")
			}
		}
	}

	send(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{}})
	send(map[string]any{"jsonrpc": "2.0", "method": "textDocument/didOpen", "params": map[string]any{
		"textDocument": map[string]any{"uri": uri, "text": bad},
	}})
	first := next(func([]any) bool { return true })
	if len(first) != 0 {
		t.Fatalf("the Lyn publish has no errors for this page, got %v", first)
	}
	d := next(func(d []any) bool { return len(d) > 0 })
	diag := d[0].(map[string]any)
	line := diag["range"].(map[string]any)["start"].(map[string]any)["line"].(float64)
	if len(d) != 1 || diag["message"] != "undefined: comment" || int(line) != lineOf(t, bad, `comment = "high"`) {
		t.Fatalf("Go diagnostics: %v", d)
	}

	// fixing the page clears them: the stale Go error stays until the new check reports
	send(map[string]any{"jsonrpc": "2.0", "method": "textDocument/didChange", "params": map[string]any{
		"textDocument":   map[string]any{"uri": uri},
		"contentChanges": []any{map[string]any{"text": src}},
	}})
	next(func(d []any) bool { return len(d) == 0 })

	send(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "shutdown"})
	send(map[string]any{"jsonrpc": "2.0", "method": "exit"})
	inW.Close()
	if code := <-done; code != 0 {
		t.Fatalf("exit code %d", code)
	}
}

// Every page and component of the examples gives no Go diagnostics, and the check really runs on
// each of them: with one undefined name added at the end, that is the only error, on its line.
// Under the race detector (many times slower for go/types) one file per example app is checked.
func TestGoCheckExamplesHaveNoFalsePositives(t *testing.T) {
	if testing.Short() {
		t.Skip("type-checks every example page")
	}
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go command not found")
	}
	root, err := filepath.Abs("../../examples")
	if err != nil {
		t.Fatal(err)
	}
	a := NewAnalyzer()
	n := 0
	apps := map[string]bool{}
	_ = filepath.WalkDir(root, func(p string, de os.DirEntry, err error) error {
		if err != nil || de.IsDir() && de.Name() == ".lyn-cache" {
			return filepath.SkipDir
		}
		if !strings.HasSuffix(p, ".lyng") {
			return nil
		}
		app := FindProjectRoot(p)
		if _, err := os.Stat(filepath.Join(app, "go.mod")); err != nil {
			return nil // a loose file (examples/counter): no module to check against
		}
		if raceEnabled && apps[app] {
			return nil
		}
		apps[app] = true
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		src := string(b)
		uri := PathToURI(p)
		bad := strings.TrimRight(src, "\n") + "\n\nvar _ = nosuchvar\n"
		d := a.GoDiagnostics(uri, bad)
		if len(d) != 1 || d[0].Message != "undefined: nosuchvar" || d[0].Range.Start.Line != strings.Count(bad, "\n")-1 {
			t.Errorf("%s: want only the added error, got %+v", p, d)
		}
		n++
		return nil
	})
	if want := map[bool]int{false: 60, true: 5}[raceEnabled]; n < want {
		t.Fatalf("checked only %d example files", n)
	}
}
