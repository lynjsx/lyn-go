package compiler

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// The same page with lyn imported by name and with a dot: the dot-import one leaves out every `lyn.`.
const dotQualified = `package demo

import (
	"strings"

	"github.com/lynjsx/lyn-go/lyn"
)

type Item struct {
	Name string ` + "`json:\"name\"`" + `
	Done bool   ` + "`json:\"done\"`" + `
}

func Board(items []Item) lyn.Node {
	req := lyn.PageRequest()
	agent := ""
	if req != nil {
		agent = req.UserAgent()
	}
	count := lyn.State(0)
	query := lyn.State("")
	open := lyn.Count(items, func(i Item) bool { return !i.Done })
	shown := lyn.Filter(items, func(i Item) bool { return strings.Contains(i.Name, query) })
	lyn.PageTitle("Board")
	return (
		<section>
			<p>{lyn.PagePath()} {agent} {open}</p>
			<input value={query} onInput={(e) => query = e.target.value} />
			<button onClick={() => count = count + 1}>{count > 2 ? "many" : lyn.Str(count)}</button>
			<ul>{lyn.Map(shown, func(i Item) lyn.Node { return <li>{i.Name}</li> })}</ul>
		</section>
	)
}
`

func dotVersion(src string) string {
	src = strings.Replace(src, "\t\"github.com/lynjsx/lyn-go/lyn\"", "\t. \"github.com/lynjsx/lyn-go/lyn\"", 1)
	return regexp.MustCompile(`\blyn\.([A-Z])`).ReplaceAllString(src, "$1")
}

var reTemp = regexp.MustCompile(`__x\d+`)

// comparable drops what differs between two spellings of one file: line directives, temporaries, embedded sources.
func comparable(cf *CompiledFile) (goCode, js string) {
	var lines []string
	for _, l := range strings.Split(cf.GoCode, "\n") {
		if strings.HasPrefix(l, "//line") || strings.Contains(l, "sourceMappingURL") {
			continue
		}
		lines = append(lines, regexp.MustCompile(`/\*line [^*]*\*/`).ReplaceAllString(l, ""))
	}
	var parts []string
	for _, v := range cf.ComponentJS {
		parts = append(parts, v)
	}
	sort.Strings(parts)
	return reTemp.ReplaceAllString(strings.Join(lines, "\n"), "__x"), reTemp.ReplaceAllString(strings.Join(parts, "\n"), "__x")
}

func TestDotImportLynCompilesLikeQualified(t *testing.T) {
	want, err := CompileSingleFile("board.lyng", "demo", dotQualified)
	if err != nil {
		t.Fatalf("qualified: %v", err)
	}
	dotSrc := dotVersion(dotQualified)
	if strings.Contains(dotSrc, "lyn.") {
		t.Fatalf("the dot version still says lyn.:\n%s", dotSrc)
	}
	got, err := CompileSingleFile("board.lyng", "demo", dotSrc)
	if err != nil {
		t.Fatalf("dot import: %v", err)
	}
	wantGo, wantJS := comparable(want)
	gotGo, gotJS := comparable(got)
	if gotGo != wantGo {
		t.Errorf("Go differs.\nqualified:\n%s\n\ndot import:\n%s", wantGo, gotGo)
	}
	if gotJS != wantJS {
		t.Errorf("browser code differs.\nqualified:\n%s\n\ndot import:\n%s", wantJS, gotJS)
	}
	for _, w := range []string{`lyn.RenderState(__lyn, "count"`, `__lyn.PageRequest()`, `__lyn.PagePath()`} {
		if !strings.Contains(got.GoCode, w) {
			t.Errorf("Go should contain %q:\n%s", w, got.GoCode)
		}
	}
}

func TestDotImportLynKeepsLocalNames(t *testing.T) {
	src := `package demo

import . "github.com/lynjsx/lyn-go/lyn"

func Tally(names []string) Node {
	Count := len(names)
	return (
		<div>
			<b>{Count}</b>
			<ul>{Map(names, func(Filter string) Node { return <li>{Filter}</li> })}</ul>
		</div>
	)
}
`
	cf, err := CompileSingleFile("tally.lyng", "demo", src)
	if err != nil {
		t.Fatalf("compile: %v\n%s", err, cf.GoCode)
	}
	if strings.Contains(cf.GoCode, "lyn.Count") || strings.Contains(cf.GoCode, "lyn.Filter") {
		t.Errorf("a name the file declares is the file's, not lyn's:\n%s", cf.GoCode)
	}
	if !strings.Contains(withoutLines(cf.GoCode), "lyn.Text(Count)") {
		t.Errorf("Go:\n%s", cf.GoCode)
	}
}

func TestDotImportLynErrorsPointAtTheSource(t *testing.T) {
	src := "package demo\n\nimport . \"github.com/lynjsx/lyn-go/lyn\"\n\nfunc Broken() Node {\n\tn := State(0) + Int(\"1\") + ]\n\treturn <p>{n}</p>\n}\n"
	_, err := CompileSingleFile("broken.lyng", "demo", src)
	ce, ok := err.(*CompileError)
	if !ok {
		t.Fatalf("want a compile error, got %v", err)
	}
	// `]` is on line 6, after two names the compiler qualified
	wantCol := strings.Index("\tn := State(0) + Int(\"1\") + ]", "]") + 1
	if ce.Line != 6 || ce.Col != wantCol {
		t.Errorf("error at %d:%d, want 6:%d (%v)", ce.Line, ce.Col, wantCol, ce)
	}
}

func TestDotImportLynWithNamedImportToo(t *testing.T) {
	src := "package demo\n\nimport (\n\t\"github.com/lynjsx/lyn-go/lyn\"\n\t. \"github.com/lynjsx/lyn-go/lyn\"\n)\n\nfunc Both() lyn.Node {\n\tc := State(1)\n\treturn <p>{c}</p>\n}\n"
	cf, err := CompileSingleFile("both.lyng", "demo", src)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	if !strings.Contains(cf.GoCode, `lyn.RenderState(__lyn, "c"`) {
		t.Errorf("Go:\n%s", cf.GoCode)
	}
}

func TestDotImportLynPackageNamesComeFirst(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "go.mod", "module shop\n\ngo 1.24\n")
	writeFile(t, dir, "ui/pages/index.lyng", "package pages\n\nimport . \"github.com/lynjsx/lyn-go/lyn\"\n\nfunc Index() Node {\n\tc := State(1)\n\ts := AdminStats{Users: c}\n\treturn <p>{Filter(\"x\")} {s.Users} {c}</p>\n}\n")
	// the package's own AdminStats (lyn has one too) in a plain .go file, and a Filter (lyn has one too) in a .lyng file
	writeFile(t, dir, "ui/pages/stats.go", "package pages\n\ntype AdminStats struct{ Users int }\n")
	writeFile(t, dir, "ui/pages/helpers.lyng", "package pages\n\nfunc Filter(s string) string { return s }\n")
	res, err := CompileProject(dir, true)
	if err != nil || len(res.Errors) > 0 {
		t.Fatalf("CompileProject failed: %v %v", err, res.Errors)
	}
	b, err := os.ReadFile(filepath.Join(dir, ".lyn-cache", "gen", "ui", "pages", "index_lyn.go"))
	if err != nil {
		t.Fatal(err)
	}
	gen := string(b)
	if strings.Contains(gen, "lyn.AdminStats") || strings.Contains(gen, "lyn.Filter") {
		t.Errorf("the package's own names should win:\n%s", gen)
	}
	if !strings.Contains(gen, `lyn.RenderState(__lyn, "c"`) || !strings.Contains(gen, "AdminStats{Users: c}") {
		t.Errorf("generated:\n%s", gen)
	}
}

func TestPageRequestOnlyInAComponent(t *testing.T) {
	src := "package demo\n\nimport \"github.com/lynjsx/lyn-go/lyn\"\n\nfunc agent() string {\n\treturn lyn.PageRequest().UserAgent()\n}\n\nfunc Page() lyn.Node {\n\treturn <p>{agent()}</p>\n}\n"
	_, err := CompileSingleFile("agent.lyng", "demo", src)
	if err == nil || !strings.Contains(err.Error(), "lyn.PageRequest only works in the body of a component") || !strings.Contains(err.Error(), "lyn.Request(ctx)") {
		t.Fatalf("want the page-only error, got %v", err)
	}
}
