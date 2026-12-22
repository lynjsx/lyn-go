package lsp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Edge cases of the Go check (gocheck.go) and the server's scheduling of it.

// freshExports gives the test its own export cache (and restores the shared one afterwards).
func freshExports(t *testing.T) {
	t.Helper()
	old := goExports
	goExports = &exportCache{projects: map[string]*projectExports{}, logged: map[string]bool{}}
	t.Cleanup(func() { goExports = old })
}

func quietGoCheckLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var log bytes.Buffer
	old := goCheckLog
	goCheckLog = &log
	t.Cleanup(func() { goCheckLog = old })
	return &log
}

func writeFile(t *testing.T, p, src string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestGoListFnReportsTheToolsError(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go command not found")
	}
	dir := t.TempDir()
	if _, err := goListFn(context.Background(), dir, "nosuchsubcommand"); err == nil || !strings.Contains(err.Error(), "nosuchsubcommand") {
		t.Fatalf("want go's own message, got %v", err)
	}
	// nothing on stderr (the command never started): the error itself
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := goListFn(ctx, dir, "version"); err == nil || err.Error() == "" {
		t.Fatalf("a cancelled run must fail with a message, got %v", err)
	}
}

func TestExportCacheLookup(t *testing.T) {
	freshExports(t)
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "go.mod"), "module m\n")
	export := filepath.Join(t.TempDir(), "a.export")
	writeFile(t, export, "x")

	calls := 0
	old := goListFn
	defer func() { goListFn = old }()
	goListFn = func(_ context.Context, _ string, args ...string) ([]byte, error) {
		calls++
		var out bytes.Buffer
		for _, p := range args {
			if p == "a" {
				b, _ := json.Marshal(map[string]string{"ImportPath": "a", "Export": export})
				out.Write(b)
			}
		}
		return out.Bytes(), nil // "b" is missing from go list's answer
	}
	if _, err := goExports.lookup(root, []string{"a", "b"}); err == nil || !strings.Contains(err.Error(), "could not build b") {
		t.Fatalf("want an error for b, got %v", err)
	}
	if calls != 1 {
		t.Fatalf("calls = %d", calls)
	}
	// a and b are remembered: no new run, and b still fails
	if res, err := goExports.lookup(root, []string{"a"}); err != nil || res["a"] != export {
		t.Fatalf("cached a: %v %v", res, err)
	}
	if calls != 1 {
		t.Fatalf("a cached path ran go list again (%d calls)", calls)
	}
	// the build cache was trimmed: go list runs again
	if err := os.Remove(export); err != nil {
		t.Fatal(err)
	}
	_, _ = goExports.lookup(root, []string{"a"})
	if calls != 2 {
		t.Fatalf("a trimmed export file must be looked up again (%d calls)", calls)
	}
	// go.mod changed: everything is looked up again
	writeFile(t, export, "x")
	_, _ = goExports.lookup(root, []string{"a"})
	if calls != 2 {
		t.Fatalf("calls = %d", calls)
	}
	time.Sleep(10 * time.Millisecond)
	writeFile(t, filepath.Join(root, "go.mod"), "module m\n\ngo 1.24\n")
	_, _ = goExports.lookup(root, []string{"a"})
	if calls != 3 {
		t.Fatalf("a changed go.mod must reset the cache (%d calls)", calls)
	}
}

func TestGoCheckerSourcePackagesAndImports(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "a", "a.go"), `package a

import (
	"C"
	"fmt"
	"unsafe"

	"m/b"
	"m/missing"
)

var _ = fmt.Sprint(b.B, unsafe.Sizeof(0))
`)
	writeFile(t, filepath.Join(root, "a", "a_test.go"), "package a\n\nimport \"testing\"\n")
	writeFile(t, filepath.Join(root, "a", "page_lyn.go"), "package a\n\nimport \"os\"\n")
	writeFile(t, filepath.Join(root, "a", "lyn_app_gen.go"), "package a\n\nimport \"io\"\n")
	writeFile(t, filepath.Join(root, "a", "ignored.go"), "//go:build ignore\n\npackage a\n\nimport \"net\"\n")
	writeFile(t, filepath.Join(root, "a", "notes.txt"), "not Go")
	writeFile(t, filepath.Join(root, "a", "sub.go", "x.go"), "package sub\n") // a directory named like a file
	writeFile(t, filepath.Join(root, "b", "b.go"), "package b\n\nimport \"strings\"\n\nvar B = strings.ToUpper(\"b\")\n")
	writeFile(t, filepath.Join(root, "empty", "only_test.go"), "package empty\n")

	g := &goChecker{root: root, modPath: "m", fset: token.NewFileSet(), pkgs: map[string]*sourcePkg{}, checked: map[string]*types.Package{}, busy: map[string]bool{}}
	ext := g.collectImports("m/a", nil)
	if strings.Join(ext, ",") != "fmt,strings" {
		t.Fatalf("external imports = %v", ext)
	}
	if sp := g.pkgs["m/a"]; sp == nil || len(sp.files) != 1 || filepath.Base(sp.files[0].name) != "a.go" {
		t.Fatalf("m/a files = %+v", sp)
	}
	if g.pkgs["m/missing"] != nil {
		t.Fatal("a package without a directory has no source")
	}
	if g.sourcePackage("m/empty", nil) != nil || g.sourcePackage("m/a", nil) != g.pkgs["m/a"] {
		t.Fatal("sourcePackage: a directory with only tests has no package; a second call is cached")
	}
	if g.inModule("mother") || !g.inModule("m") || !g.inModule("m/a/b") {
		t.Fatal("inModule")
	}

	// Import: outside the module without export data, a cycle, a package that isn't there
	g.extErr = errors.New("no export data")
	if _, err := g.Import("fmt"); err == nil || err.Error() != "no export data" {
		t.Fatalf("external import: %v", err)
	}
	if p, err := g.Import("unsafe"); err != nil || p != types.Unsafe {
		t.Fatalf("unsafe: %v %v", p, err)
	}
	g.busy["m/b"] = true
	if _, err := g.Import("m/b"); err == nil || !strings.Contains(err.Error(), "import cycle") {
		t.Fatalf("cycle: %v", err)
	}
	delete(g.busy, "m/b")
	if _, err := g.Import("m/missing"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("missing: %v", err)
	}
	// m/b imports strings, which has no export data here: still a package (its errors are ignored)
	p, err := g.Import("m/b")
	if err != nil || p == nil || p.Scope().Lookup("B") == nil {
		t.Fatalf("m/b: %v %v", p, err)
	}
	if p2, _ := g.Import("m/b"); p2 != p {
		t.Fatal("a checked package is reused")
	}
	// the module is unknown: nothing is in it
	if (&goChecker{}).inModule("m") {
		t.Fatal("no module path")
	}
}

func TestGoCheckNotCheckable(t *testing.T) {
	root, pagePath, src := makeGoCheckProject(t)
	a := NewAnalyzer()
	uri := PathToURI(pagePath)

	// another page of the same package has a Lyn error (on disk): its Go is incomplete, so no Go check
	helpers := filepath.Join(filepath.Dir(pagePath), "helpers.lyng")
	good, _ := os.ReadFile(helpers)
	writeFile(t, helpers, "package pages\n\nfunc Label(n int) string {\n\treturn (<p>{n +}</p>)\n}\n")
	bad := mustReplace(t, src, `level = "high"`, `comment = "high"`)
	if d := a.GoDiagnostics(uri, bad); len(d) != 0 {
		t.Fatalf("a package with Lyn errors: %+v", d)
	}
	writeFile(t, helpers, string(good))

	// go.mod removed after Lyn analysed the page
	doc := a.analyze(uri, bad)
	if _, ok := goCheckable(doc); !ok {
		t.Fatal("the page should be checkable")
	}
	if err := os.Remove(filepath.Join(root, "go.mod")); err != nil {
		t.Fatal(err)
	}
	if _, ok := goCheckable(doc); ok {
		t.Fatal("without go.mod there is nothing to check against")
	}
	if d := goDiagnostics(doc, bad); len(d) != 0 {
		t.Fatalf("no go.mod: %+v", d)
	}
	// a page the project doesn't compile (outside its sources)
	doc.relSlash = "elsewhere/page.lyng"
	if _, ok := goCheckable(doc); ok {
		t.Fatal("a file the project doesn't compile is not checkable")
	}
}

func TestGoCheckToolchainFailures(t *testing.T) {
	_, pagePath, src := makeGoCheckProject(t)
	bad := mustReplace(t, src, `level = "high"`, `comment = "high"`)
	uri := PathToURI(pagePath)
	old, oldTimeout := goListFn, GoCheckTimeout
	defer func() { goListFn, GoCheckTimeout = old, oldTimeout }()

	t.Run("go list times out", func(t *testing.T) {
		freshExports(t)
		log := quietGoCheckLog(t)
		GoCheckTimeout = 20 * time.Millisecond
		goListFn = func(ctx context.Context, _ string, _ ...string) ([]byte, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		start := time.Now()
		if d := NewAnalyzer().GoDiagnostics(uri, bad); len(d) != 0 {
			t.Fatalf("%+v", d)
		}
		if time.Since(start) > 30*time.Second || !strings.Contains(log.String(), "deadline exceeded") {
			t.Fatalf("log %q after %v", log.String(), time.Since(start))
		}
	})
	t.Run("export data unreadable", func(t *testing.T) {
		freshExports(t)
		log := quietGoCheckLog(t)
		junk := filepath.Join(t.TempDir(), "junk")
		writeFile(t, junk, "not export data")
		goListFn = func(_ context.Context, _ string, args ...string) ([]byte, error) {
			var out bytes.Buffer
			for _, p := range args[5:] {
				b, _ := json.Marshal(map[string]string{"ImportPath": p, "Export": junk})
				out.Write(b)
			}
			return out.Bytes(), nil
		}
		if d := NewAnalyzer().GoDiagnostics(uri, bad); len(d) != 0 {
			t.Fatalf("%+v", d)
		}
		if !strings.Contains(log.String(), "an import could not be loaded") {
			t.Fatalf("log %q", log.String())
		}
	})
	t.Run("a panic in the check", func(t *testing.T) {
		freshExports(t)
		quietGoCheckLog(t)
		goListFn = func(context.Context, string, ...string) ([]byte, error) { panic("boom") }
		if d := NewAnalyzer().GoDiagnostics(uri, bad); d == nil || len(d) != 0 {
			t.Fatalf("a panic must give an empty list, got %#v", d)
		}
	})
}

func TestGoCheckPageEdgeCases(t *testing.T) {
	root, pagePath, src := makeGoCheckProject(t)
	a := NewAnalyzer()
	uri := PathToURI(pagePath)

	t.Run("two errors, in page order", func(t *testing.T) {
		bad := mustReplace(t, src, `level = "high"`, `comment = "high"`)
		bad = mustReplace(t, bad, `fmt.Sprintf("%d %s", total,`, `fmt.Sprintf("%d %s", nosuchvar,`)
		d := a.GoDiagnostics(uri, bad)
		if len(d) != 2 || d[0].Message != "undefined: nosuchvar" || d[1].Message != "undefined: comment" ||
			d[0].Range.Start.Line != lineOf(t, bad, "nosuchvar") || d[1].Range.Start.Line != lineOf(t, bad, "comment =") {
			t.Fatalf("%+v", d)
		}
	})
	t.Run("the same name twice on a line is one error", func(t *testing.T) {
		bad := mustReplace(t, src, `<h1>{title}</h1>`, `<h1>{title}{nosuchvar}{nosuchvar}</h1>`)
		d := a.GoDiagnostics(uri, bad)
		if len(d) != 1 || d[0].Message != "undefined: nosuchvar" {
			t.Fatalf("%+v", d)
		}
	})
	t.Run("non-ASCII text before the name", func(t *testing.T) {
		bad := mustReplace(t, src, `title := strings.ToUpper("cart")`, `title := strings.ToUpper("cärt 😀") + nosuchvar`)
		d := a.GoDiagnostics(uri, bad)
		line, col := lineColOf(t, bad, "nosuchvar")
		if len(d) != 1 || d[0].Range.Start.Line != line || d[0].Range.Start.Character != col || d[0].Range.End.Character != col+len("nosuchvar") {
			t.Fatalf("want columns %d-%d (UTF-16), got %+v", col, col+9, d)
		}
	})
	t.Run("Windows line endings", func(t *testing.T) {
		crlf := strings.ReplaceAll(src, "\n", "\r\n")
		if d := a.Diagnostics(uri, crlf); len(d) != 0 {
			t.Fatalf("Lyn: %+v", d)
		}
		if d := a.GoDiagnostics(uri, crlf); len(d) != 0 {
			t.Fatalf("clean CRLF page: %+v", d)
		}
		bad := mustReplace(t, crlf, `level = "high"`, `comment = "high"`)
		bad = mustReplace(t, bad, `fmt.Sprintf("%d %s", total,`, `fmt.Sprintf("%d %s", nosuchvar,`)
		d := a.GoDiagnostics(uri, bad)
		l1, c1 := lineColOf(t, bad, "nosuchvar")
		l2, c2 := lineColOf(t, bad, "comment =")
		if len(d) != 2 || d[0].Range.Start != (Position{l1, c1}) || d[1].Range.Start != (Position{l2, c2}) {
			t.Fatalf("CRLF page: want %d:%d and %d:%d, got %+v", l1, c1, l2, c2, d)
		}
	})
	t.Run("an error in another Go file of the package is not the page's", func(t *testing.T) {
		extra := filepath.Join(filepath.Dir(pagePath), "extra.go")
		writeFile(t, extra, "package pages\n\nvar broken int = \"text\"\n")
		defer os.Remove(extra)
		if d := a.GoDiagnostics(uri, src); len(d) != 0 {
			t.Fatalf("%+v", d)
		}
		// a syntax error there: the page is still checked
		writeFile(t, extra, "package pages\n\nvar broken = (\n")
		bad := mustReplace(t, src, `level = "high"`, `comment = "high"`)
		d := a.GoDiagnostics(uri, bad)
		for _, x := range d {
			if x.Message != "undefined: comment" {
				t.Fatalf("%+v", d)
			}
		}
	})
	t.Run("other files are read as saved", func(t *testing.T) {
		// the open page's text is the editor's; the package's other files come from disk
		helpers := filepath.Join(filepath.Dir(pagePath), "helpers.lyng")
		good, _ := os.ReadFile(helpers)
		defer writeFile(t, helpers, string(good))
		uses := mustReplace(t, src, `Label(total)`, `Plural(total)`)
		if d := a.GoDiagnostics(uri, uses); len(d) != 1 || d[0].Message != "undefined: Plural" {
			t.Fatalf("before saving helpers.lyng: %+v", d)
		}
		writeFile(t, helpers, string(good)+"\nfunc Plural(n int) string {\n\treturn Label(n)\n}\n")
		if d := a.GoDiagnostics(uri, uses); len(d) != 0 {
			t.Fatalf("after saving helpers.lyng: %+v", d)
		}
	})
	t.Run("handler names: package names, imports and builtins", func(t *testing.T) {
		ok := mustReplace(t, src, `level = "high"`, `level = Label(len("ab"))`)
		if d := a.Diagnostics(uri, ok); len(d) != 0 {
			t.Skipf("Lyn rejects the handler: %+v", d)
		}
		if d := a.GoDiagnostics(uri, ok); len(d) != 0 {
			t.Fatalf("%+v", d)
		}
		imp := mustReplace(t, src, `level = "high"`, `level = strings.ToLower("HIGH")`)
		if d := a.Diagnostics(uri, imp); len(d) != 0 {
			t.Logf("Lyn rejects an imported package in a handler: %+v", d)
			return
		}
		if d := a.GoDiagnostics(uri, imp); len(d) != 0 {
			t.Fatalf("an import used in a handler: %+v", d)
		}
	})
	t.Run("markup syntax errors point at the expression", func(t *testing.T) {
		for _, c := range []struct{ old, new, at string }{
			{`<p>{summary}</p>`, `<p>{ summary +}</p>`, `{ summary +}`},
			{`<p>{summary}</p>`, `<p class={summary +}>x</p>`, `{summary +}`},
		} {
			bad := mustReplace(t, src, c.old, c.new)
			d := a.Diagnostics(uri, bad)
			if len(d) != 1 || d[0].Range.Start.Line != lineOf(t, bad, c.at) {
				t.Fatalf("%s: %+v", c.new, d)
			}
		}
	})
	t.Run("a large page", func(t *testing.T) {
		if raceEnabled || testing.Short() {
			t.Skip("slow under the race detector")
		}
		var b strings.Builder
		for i := 0; i < 2000; i++ {
			fmt.Fprintf(&b, "\tv%d := %d\n\t_ = v%d\n", i, i, i)
		}
		big := mustReplace(t, src, "\tcount := lyn.State(0)\n", b.String()+"\tcount := lyn.State(0)\n")
		bad := mustReplace(t, big, `level = "high"`, `comment = "high"`)
		start := time.Now()
		d := a.GoDiagnostics(uri, bad)
		if len(d) != 1 || d[0].Range.Start.Line != lineOf(t, bad, "comment =") {
			t.Fatalf("%+v", d)
		}
		if el := time.Since(start); el > 20*time.Second {
			t.Fatalf("a 4,000-line page took %v", el)
		}
	})
	_ = root
}

// mapGoError and its helpers on hand-made generated code.
func TestMapGoErrorEdgeCases(t *testing.T) {
	page := filepath.Join(string(filepath.Separator)+"app", "ui", "page.lyng")
	genName := filepath.Join(string(filepath.Separator)+"app", "gen", "page_lyn.go")
	gen := "package p\n\n//line " + filepath.ToSlash(page) + ":3\nvar _ = foo + __lynx\n\n//line " + filepath.ToSlash(page) + ":6\nvar _ = (bar)\n// c\n"
	fset := token.NewFileSet()
	if _, err := parser.ParseFile(fset, genName, gen, parser.ParseComments); err != nil {
		t.Fatal(err)
	}
	f := fset.File(token.Pos(1))
	errAt := func(needle, msg string) types.Error {
		t.Helper()
		i := strings.Index(gen, needle)
		if i < 0 {
			t.Fatalf("%q not in gen", needle)
		}
		return types.Error{Fset: fset, Pos: f.Pos(i), Msg: msg}
	}
	srcs := map[string]string{genName: gen}
	text := "package p\n\nvar _ = foo\n\n  \nx := (bar) // 😀 bar\nbaz\n"

	if _, ok := mapGoError(fset, errAt("__lynx", "undefined: __lynx"), page, srcs, text); ok {
		t.Fatal("generated names are not the page's")
	}
	if _, ok := mapGoError(fset, errAt("foo", "cannot use __lynctx"), page, srcs, text); ok {
		t.Fatal("messages about generated code are dropped")
	}
	if _, ok := mapGoError(fset, errAt("foo", "x"), filepath.Join(filepath.Dir(page), "other.lyng"), srcs, text); ok {
		t.Fatal("another page's error")
	}
	if _, ok := mapGoError(fset, errAt("foo", "x"), page, srcs, "short\n"); ok {
		t.Fatal("a line past the page's end")
	}
	// the token at the error is "(": the name comes from the message
	d, ok := mapGoError(fset, errAt("(bar)", "undefined: bar"), page, srcs, text)
	if !ok || d.Range.Start != (Position{5, 6}) || d.Range.End != (Position{5, 9}) {
		t.Fatalf("undefined bar: %+v", d)
	}
	// not on the mapped lines: further down the page
	d, ok = mapGoError(fset, errAt("(bar)", "undefined: baz"), page, srcs, text)
	if !ok || d.Range.Start != (Position{6, 0}) {
		t.Fatalf("undefined baz: %+v", d)
	}
	// the name is past the last line the generated code maps to (further down the same markup)
	d, ok = mapGoError(fset, errAt("foo", "undefined: foo"), page, srcs, "package p\n\nvar _ = 1\n\n  \nx\n\tfoo\n")
	if !ok || d.Range.Start != (Position{6, 1}) || d.Range.End != (Position{6, 4}) {
		t.Fatalf("further down: %+v", d)
	}
	// not on the page at all: the error's own line
	d, ok = mapGoError(fset, errAt("foo", "undefined: foo"), page, srcs, "package p\n\nvar _ = 1\n")
	if !ok || d.Range.Start != (Position{2, 0}) || d.Range.End != (Position{2, 9}) {
		t.Fatalf("not found: %+v", d)
	}
	// an operator that is not on the line: the whole line
	d, ok = mapGoError(fset, errAt("(bar)", "invalid operation"), page, srcs, "package p\n\nvar _ = foo\n\n  \n  x := 1 \t\n")
	if !ok || d.Range.Start != (Position{5, 2}) || d.Range.End != (Position{5, 8}) {
		t.Fatalf("whole line: %+v", d)
	}
	// a blank line: one character at its start
	d, ok = mapGoError(fset, errAt("(bar)", "invalid operation"), page, srcs, "package p\n\nvar _ = foo\n\n  \n\n")
	if !ok || d.Range.Start != (Position{5, 0}) || d.Range.End != (Position{5, 1}) {
		t.Fatalf("blank line: %+v", d)
	}
	d, ok = mapGoError(fset, errAt("(bar)", "invalid operation"), page, srcs, "package p\n\nvar _ = foo\n\n  \n   \n")
	if !ok || d.Range.Start != (Position{5, 0}) || d.Range.End != (Position{5, 1}) {
		t.Fatalf("spaces only: %+v", d)
	}
	d, ok = mapGoError(fset, errAt("(bar)", "invalid operation"), page, srcs, "package p\n\nvar _ = foo\n\n  \nxy\n")
	if !ok || d.Range.Start != (Position{5, 0}) || d.Range.End != (Position{5, 2}) {
		t.Fatalf("short line: %+v", d)
	}
}

func TestTokenAt(t *testing.T) {
	cases := []struct {
		src   string
		off   int
		tok   string
		ident bool
	}{
		{"", 0, "", false},
		{"x", -1, "", false},
		{"name", 0, "name", true},
		{"a\nb", 2, "b", true},
		{`"s" + 1`, 0, `"s"`, false},
		{"+ 1", 0, "+", false},
		{"return x", 0, "return", true},
		{"// only a comment", 0, "", false},
	}
	for _, c := range cases {
		if tok, ident := tokenAt(c.src, c.off); tok != c.tok || ident != c.ident {
			t.Errorf("tokenAt(%q, %d) = %q %v, want %q %v", c.src, c.off, tok, ident, c.tok, c.ident)
		}
	}
	if n := utf16Len("a😀é"); n != 4 {
		t.Fatalf("utf16Len = %d", n)
	}
	if n := nextMappedLine("x\n//line /p/page.lyng:1\n", 0, "/p/page.lyng", 10); n != 9 {
		t.Fatalf("a directive to line 1 doesn't bound the range: %d", n)
	}
}

// A check that a newer change or close made stale never publishes.
func TestServerDropsStaleGoChecks(t *testing.T) {
	_, pagePath, src := makeGoCheckProject(t)
	uri := PathToURI(pagePath)
	bad := mustReplace(t, src, `level = "high"`, `comment = "high"`)
	s := NewServer()
	var out bytes.Buffer
	s.out = &out
	doc := s.analyzer.analyze(uri, bad)

	// superseded before it ran
	s.goChecks[uri] = &goCheckState{gen: 2}
	s.runGoCheck(uri, 1, doc, bad)
	if out.Len() != 0 {
		t.Fatalf("a superseded check published: %s", out.String())
	}
	// superseded while it ran: the check of gen 1 finds gen 2 when it is done
	freshExports(t)
	old := goListFn
	defer func() { goListFn = old }()
	goListFn = func(ctx context.Context, dir string, args ...string) ([]byte, error) {
		s.mu.Lock()
		s.goChecks[uri].gen = 3
		s.mu.Unlock()
		return old(ctx, dir, args...)
	}
	s.goChecks[uri] = &goCheckState{gen: 1}
	s.runGoCheck(uri, 1, doc, bad)
	if out.Len() != 0 {
		t.Fatalf("a check made stale while running published: %s", out.String())
	}
	// closed: the state is gone
	delete(s.goChecks, uri)
	s.runGoCheck(uri, 1, doc, bad)
	if out.Len() != 0 {
		t.Fatalf("a check of a closed page published: %s", out.String())
	}
	// current: it publishes Go's error
	goListFn = old
	s.goChecks[uri] = &goCheckState{gen: 5}
	s.runGoCheck(uri, 5, doc, bad)
	if !strings.Contains(out.String(), "undefined: comment") {
		t.Fatalf("the current check must publish: %s", out.String())
	}
	// a clean result after errors replaces them; a clean result after a clean one sends nothing
	out.Reset()
	cleanDoc := s.analyzer.analyze(uri, src)
	s.goChecks[uri].gen = 6
	s.runGoCheck(uri, 6, cleanDoc, src)
	if !strings.Contains(out.String(), `"diagnostics":[]`) {
		t.Fatalf("errors must be cleared: %s", out.String())
	}
	out.Reset()
	s.goChecks[uri].gen = 7
	s.runGoCheck(uri, 7, cleanDoc, src)
	if out.Len() != 0 {
		t.Fatalf("nothing to clear: %s", out.String())
	}
}

// didClose clears the page's diagnostics and cancels its pending check.
func TestServerCloseCancelsGoCheck(t *testing.T) {
	_, pagePath, src := makeGoCheckProject(t)
	uri := PathToURI(pagePath)
	bad := mustReplace(t, src, `level = "high"`, `comment = "high"`)
	s := NewServer()
	s.GoCheckDelay = time.Hour
	var out bytes.Buffer
	s.outMu.Lock()
	s.out = &out
	s.outMu.Unlock()
	s.handleDidChange(map[string]any{
		"textDocument":   map[string]any{"uri": uri},
		"contentChanges": []any{map[string]any{"text": bad}},
	})
	s.startGoChecks()
	s.mu.Lock()
	st := s.goChecks[uri]
	timer := st.timer
	s.mu.Unlock()
	if timer == nil {
		t.Fatal("no check scheduled")
	}
	res := s.handleDidClose(map[string]any{"textDocument": map[string]any{"uri": uri}})
	if len(res) != 1 || len(res[0]["params"].(map[string]any)["diagnostics"].([]Diagnostic)) != 0 {
		t.Fatalf("close must clear: %+v", res)
	}
	s.mu.Lock()
	_, still := s.goChecks[uri]
	s.mu.Unlock()
	if still || timer.Stop() {
		t.Fatal("close must forget the page and stop its timer")
	}
	// stopping the server with nothing running returns at once
	start := time.Now()
	s.stopGoChecks()
	if time.Since(start) > time.Second || s.serving() {
		t.Fatal("stopGoChecks")
	}
}
