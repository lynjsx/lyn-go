package compiler

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// marks writes the marks of a test as this process does.
func marks(code string) string { return strings.ReplaceAll(code, "/*lyn@", lineMark) }

func TestApplyLineMarkers(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"no markers", "package p\n", "package p\n"},
		{
			"leading marker maps its line, continuation needs no directive",
			"package p\n\n/*lyn@5*/\nfunc F() {\n\t/*lyn@6*/ x := 1\n\t/*lyn@7*/ _ = x\n}\n",
			"package p\n\n//line a.lyng:5\nfunc F() {\n\tx := 1\n\t_ = x\n}\n",
		},
		{
			"a jump writes a new directive",
			"package p\n\nfunc F() {\n\t/*lyn@6*/ x := 1\n\t/*lyn@40*/ _ = x\n}\n",
			"package p\n\nfunc F() {\n//line a.lyng:6\n\tx := 1\n//line a.lyng:40\n\t_ = x\n}\n",
		},
		{
			"a trailing marker applies to the next line",
			"package p\n\nfunc F() {\n\t/*lyn@3*/ if true { /*lyn@9*/\n\t\treturn\n\t}\n}\n",
			"package p\n\nfunc F() {\n//line a.lyng:3\n\tif true {\n//line a.lyng:9\n\t\treturn\n\t}\n}\n",
		},
		{
			"a marker within a line is a directive where the line changes",
			"package p\n\n/*lyn@2*/\nvar f = g( /*lyn@2*/ a, /*lyn@4*/ b, c /*lyn@4*/, d( /*lyn@6*/ e))\nvar g = 1\n\n/*lyn@20*/\nvar h = 1\n",
			"package p\n\n//line a.lyng:2\nvar f = g(a, /*line a.lyng:4*/ b, c, d( /*line a.lyng:6*/ e))\nvar g = 1\n\n//line a.lyng:20\nvar h = 1\n",
		},
		{
			"in generated code too, and the next marker returns to it",
			"package p\n\nvar f = func() { /*lyn@4*/ g() }\n\n/*lyn@gen*/\nvar h = 1\n",
			"package p\n\nvar f = func() { /*line a.lyng:4*/ g() }\n\n//line a_lyn.go:6\nvar h = 1\n",
		},
		{
			"gen marker returns to the generated file only after a .lyng mapping",
			"package p\n\n/*lyn@gen*/\nfunc A() {}\n\n/*lyn@2*/\nfunc B() {}\n\n/*lyn@gen*/\nfunc init() {}\n",
			"package p\n\nfunc A() {}\n\n//line a.lyng:2\nfunc B() {}\n\n//line a_lyn.go:9\nfunc init() {}\n",
		},
	}
	for _, c := range cases {
		if got := applyLineMarkers(marks(c.in), "a.lyng", "a_lyn.go"); got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
	}
}

func TestLineMarkerHelpers(t *testing.T) {
	if p, m := moveTrailingLineMarker(marks("\tx()\n\t/*lyn@4*/ ")); p != "\tx()\n\t" || m != marks("/*lyn@4*/") {
		t.Errorf("moveTrailingLineMarker = %q, %q", p, m)
	}
	if p, m := moveTrailingLineMarker("\tx()\n\t"); p != "\tx()\n\t" || m != "" {
		t.Errorf("moveTrailingLineMarker without marker = %q, %q", p, m)
	}
	got := markNodeFuncBodies(marks("lyn.Map(xs, func(x T) lyn.Node { /*lyn@3*/ return f(func() lyn.Node { return nil }) })"), 7)
	want := marks("lyn.Map(xs, func(x T) lyn.Node { /*lyn@3*/ return f(func() lyn.Node { /*lyn@7*/ return nil }) })")
	if got != want {
		t.Errorf("markNodeFuncBodies:\n got %q\nwant %q", got, want)
	}
	if got := markNodeFuncBodies("x + 1", 7); got != "x + 1" {
		t.Errorf("markNodeFuncBodies without bodies = %q", got)
	}
	if got := stripLineMarkers(marks("/*lyn@3*/ x := 1 /*lyn@gen*/")); got != "x := 1 " {
		t.Errorf("stripLineMarkers = %q", got)
	}
	code := "package p\n\n//line a.lyng:3\nfunc F() {}\n\n//line a_lyn.go:7\nfunc init() {}\n"
	got = RelocateLineDirectives(code, "/proj/ui/a.lyng", "/proj/.lyn-cache/gen/ui/a_lyn.go")
	if !strings.Contains(got, "\n//line ../../../ui/a.lyng:3\n") || !strings.Contains(got, "\n//line a_lyn.go:7\n") {
		t.Errorf("RelocateLineDirectives:\n%s", got)
	}
	if got := RelocateLineDirectives(code, "/proj/ui/a.lyng", "/proj/ui/a_lyn.go"); got != code {
		t.Errorf("RelocateLineDirectives next to the source changed the code:\n%s", got)
	}
	got = RelocateLineDirectives(code, "/proj/ui/a.lyng", "/out/x.go")
	if !strings.Contains(got, "\n//line ../proj/ui/a.lyng:3\n") || !strings.Contains(got, "\n//line x.go:7\n") {
		t.Errorf("RelocateLineDirectives to another file name:\n%s", got)
	}
	if got := RelocateLineDirectives("package p\n", "/a.lyng", "/b.go"); got != "package p\n" {
		t.Errorf("RelocateLineDirectives without directives = %q", got)
	}
}

func TestMarkUserNodeBodies(t *testing.T) {
	// Original: the expression starts after `{ ` on line 1; the callback body on line 2.
	orig := "{ lyn.Map(xs, func(x int) lyn.Node {\n\ty := x\n\treturn __lyn_jsx(1)\n}) }"
	u := &SourceUnit{Original: orig}
	expr := strings.TrimSpace(orig[1 : len(orig)-1])
	goExpr := "lyn.Map(xs, func(x int) lyn.Node {\n\ty := x\n\treturn lyn.Element(\"li\", nil)\n})"
	want := marks("lyn.Map(xs, func(x int) lyn.Node { /*lyn@2*/\n\ty := x\n\treturn lyn.Element(\"li\", nil)\n})")
	if got := u.markUserNodeBodies(goExpr, expr, 1); got != want {
		t.Errorf("callback:\n got %q\nwant %q", got, want)
	}
	// Generated text that no longer contains the statement (ternary desugaring) is left alone.
	if got := u.markUserNodeBodies("lyn.Map(xs, f)", expr, 1); got != "lyn.Map(xs, f)" {
		t.Errorf("rewritten: %q", got)
	}
	// After nested JSX the offsets in the trimmed expression no longer match the source: stop there.
	nested := "__lyn_jsx(2) + lyn.Node {\n\ty := 1"
	if got := u.markUserNodeBodies("x lyn.Node {\n\ty := 1", nested, 0); got != "x lyn.Node {\n\ty := 1" {
		t.Errorf("nested JSX first: %q", got)
	}
}

func TestStmtMarkerOffsetsClauses(t *testing.T) {
	src := "package p\n\nfunc F(c chan int, n int) {\n\tswitch n {\n\tcase 1:\n\t\tn++\n\t}\n\tselect {\n\tcase <-c:\n\t\tn--\n\t}\n}\n"
	u, err := ParseUnit("p.lyng", "p", src)
	if err != nil {
		t.Fatal(err)
	}
	lines := map[int]bool{}
	for _, l := range u.stmtMarkerOffsets(u.AST, nil) {
		lines[l] = true
	}
	for _, l := range []int{4, 6, 8, 10} {
		if !lines[l] {
			t.Errorf("no marker for line %d: %v", l, lines)
		}
	}
	// Statements inside a skipped range (a replaced lyn.Live / lyn.Call statement) get none.
	all := u.stmtMarkerOffsets(u.AST, [][2]int{{0, len(src)}})
	if len(all) != 0 {
		t.Errorf("skip ignored: %v", all)
	}
}

// lineDirectiveSource puts code after multi-line JSX (GoSource lines drift there), in a component body
// after a JSX local, inside a JSX ternary and in a lyn.Map callback.
const lineDirectiveSource = `package ui

import "github.com/lynjsx/lyn-go/lyn"

func Card(title string, n int) lyn.Node {
	header := (
		<header>
			<h2>{title}</h2>
		</header>
	)
	if n == 1 {
		panic("card") // line 12
	}
	return (
		<div>
			{header}
			{n > 1 ? (
				<p>{Explode("ternary", n)}</p>
			) : nil}
			<ul>
				{lyn.Map([]int{n}, func(i int) lyn.Node {
					label := Explode("map", i)
					return <li>{label}</li>
				})}
			</ul>
		</div>
	)
}

func Explode(where string, n int) string {
	if n == 2 && where == "ternary" {
		panic("ternary") // line 32
	}
	if n == 3 && where == "map" {
		panic("map") // line 35
	}
	return where
}
`

const lineDirectiveTest = `package ui

import (
	"fmt"
	"runtime"
	"strings"
	"testing"
)

// where returns file:line of the panicking frame and of the first Card frame above it.
func where(f func()) (got string) {
	defer func() {
		recover()
		pcs := make([]uintptr, 32)
		frames := runtime.CallersFrames(pcs[:runtime.Callers(0, pcs)])
		var parts []string
		for fr, more := frames.Next(); more; fr, more = frames.Next() {
			if strings.HasSuffix(fr.File, ".lyng") {
				parts = append(parts, fmt.Sprintf("%s:%d", fr.File[strings.LastIndex(fr.File, "/")+1:], fr.Line))
			}
		}
		got = strings.Join(parts, " ")
	}()
	f()
	return
}

func TestLines(t *testing.T) {
	for _, c := range []struct {
		n    int
		want string
	}{
		{1, "card.lyng:12"},
		{2, "card.lyng:32 card.lyng:18"},
		{3, "card.lyng:35 card.lyng:22"},
	} {
		n := c.n
		if got := where(func() { Card("t", n) }); !strings.HasPrefix(got, c.want) {
			t.Errorf("n=%d: frames %q, want prefix %q", n, got, c.want)
		}
	}
}
`

// TestLineDirectivesEndToEnd builds a project with the Go toolchain: panics, stack frames and compile
// errors must name the .lyng file and line.
func TestLineDirectivesEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the go toolchain")
	}
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go toolchain not found")
	}
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write := func(name, content string) {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module ldapp\n\ngo 1.24\n\nrequire github.com/lynjsx/lyn-go v0.0.0\n\nreplace github.com/lynjsx/lyn-go => "+filepath.ToSlash(repo)+"\n")
	write("lyn.json", `{"sources":{"ui":""}}`)
	write("ui/card.lyng", lineDirectiveSource)
	write("ui/card_test.go", lineDirectiveTest)

	res, err := CompileProject(dir, true)
	if err != nil || len(res.Errors) > 0 {
		t.Fatalf("compile: %v %v", err, res.Errors)
	}
	gen, err := os.ReadFile(filepath.Join(dir, ".lyn-cache", "gen", "ui", "card_lyn.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(gen), "//line ../../../ui/card.lyng:") {
		t.Fatalf("generated file has no relocated directives:\n%s", gen)
	}
	overlay := "-overlay=" + filepath.Join(dir, ".lyn-cache", "overlay.json")
	run := func(args ...string) (string, error) {
		cmd := exec.Command(goBin, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod", "GOWORK=off", "PWD="+dir) // the overlay names paths under dir
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	if out, err := run("test", overlay, "./ui"); err != nil {
		t.Fatalf("go test: %v\n%s", err, out)
	}

	// A type error in the component body, below multi-line JSX, is reported at its .lyng line.
	write("ui/card.lyng", strings.Replace(lineDirectiveSource, `panic("card") // line 12`, `var bad int = "x"; _ = bad`, 1))
	if res, err := CompileProject(dir, true); err != nil || len(res.Errors) > 0 {
		t.Fatalf("compile: %v %v", err, res.Errors)
	}
	out, err := run("vet", overlay, "./ui")
	if err == nil || !strings.Contains(out, "ui/card.lyng:12") {
		t.Fatalf("go vet should report ui/card.lyng:12, got %v:\n%s", err, out)
	}
}
