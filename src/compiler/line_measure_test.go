package compiler

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// Every statement of the example apps that is in the generated code as it was written has the line it has in the .lyng
// file there, so that compile errors, panics and breakpoints name it.
func TestStatementsKeepTheirLines(t *testing.T) {
	compared := 0
	for _, dir := range []string{"bank", "coop", "counter", "roster", "site", "taskboard"} {
		root := filepath.Join("../../examples", dir)
		if _, err := os.Stat(filepath.Join(root, "lyn.json")); err != nil {
			continue
		}
		res, err := CompileProject(root, false)
		if err != nil {
			t.Fatal(err)
		}
		for _, cf := range res.Compiled {
			src := strings.Split(cf.Unit.Original, "\n")
			where := map[string][]int{} // a line's text -> its numbers
			for i, l := range src {
				where[strings.TrimSpace(l)] = append(where[strings.TrimSpace(l)], i+1)
			}
			inSrc, at := false, 0
			right, seen := map[string]bool{}, map[string]int{}
			for _, l := range strings.Split(cf.GoCode, "\n") {
				if rest, ok := strings.CutPrefix(l, "//line "); ok {
					i := strings.LastIndexByte(rest, ':')
					n, _ := strconv.Atoi(rest[i+1:])
					inSrc, at = filepath.Base(rest[:i]) == filepath.Base(cf.SourceFile), n
					continue
				}
				text := strings.TrimSpace(l)
				if lines := where[text]; len(text) > 8 && len(lines) > 0 && !strings.HasPrefix(text, "//") && !strings.HasPrefix(text, "package ") && !strings.HasPrefix(text, `"`) {
					seen[text] = at
					cond := strings.TrimSuffix(strings.TrimPrefix(text, "if "), " {") // (also written for {cond ? <a/> : nil} in markup)
					if inSrc && (slices.Contains(lines, at) || at <= len(src) && strings.Contains(src[at-1], cond)) {
						right[text] = true
					} else if inSrc {
						t.Errorf("%s: %q is on line %v, the generated code says %d", cf.SourceFile, text, lines, at)
					}
				}
				if m := reInlineDirective.FindAllStringSubmatch(l, -1); m != nil {
					inSrc = true
					at, _ = strconv.Atoi(m[len(m)-1][1])
				}
				at++
			}
			for text := range seen {
				if compared++; !right[text] {
					t.Errorf("%s: %q, line %v, is only in the generated code's own lines", cf.SourceFile, text, where[text])
				}
			}
		}
	}
	if compared < 500 {
		t.Errorf("only %d statements compared", compared)
	}
	t.Logf("%d statements", compared)
}

// withoutLines is generated code without the directives within its lines.
func withoutLines(code string) string {
	code = reInlineDirective.ReplaceAllString(code, "")
	code = regexp.MustCompile(`\( +`).ReplaceAllString(code, "(")
	return regexp.MustCompile(` *, +`).ReplaceAllString(code, ", ")
}

// An expression in markup of many lines has its own line in the generated code, wherever that is written.
func TestExpressionsInMarkupKeepTheirLines(t *testing.T) {
	src := `package demo

import "github.com/lynjsx/lyn-go/lyn"

func Card(title string, children lyn.Node) lyn.Node {
	return (<div>{title}{children}</div>)
}

func Demo(items []string) lyn.Node {
	n := lyn.State(0)
	return (
		<section
			class="a"
			title={items[14]}
		>
			<p>
				one {items[17]}
			</p>
			<Card title={items[19]}>
				<b>{items[20]}</b>
			</Card>
			<Card
				title={items[n + 23]}
			>x</Card>
			<ul>
				{lyn.Map(items, func(s string) lyn.Node {
					return (
						<li>
							{items[29]}
						</li>
					)
				})}
			</ul>
			{n > 34 ? (
				<i>
					{items[36]}
				</i>
			) : nil}
			<button onClick={() => n++}>{n}</button>
		</section>
	)
}

var last = []string{}[44]
`
	cf, err := CompileSingleFile("demo.lyng", "demo", src)
	if err != nil {
		t.Fatal(err)
	}
	code := RelocateLineDirectives(cf.GoCode, "/app/ui/$1 a/demo.lyng", "/app/.lyn-cache/gen/ui/demo_lyn.go")
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "/app/.lyn-cache/gen/ui/demo_lyn.go", code, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	ast.Inspect(file, func(n ast.Node) bool {
		if ix, ok := n.(*ast.IndexExpr); ok {
			num := ""
			ast.Inspect(ix.Index, func(n ast.Node) bool {
				if lit, ok := n.(*ast.BasicLit); ok {
					num = lit.Value
				}
				return true
			})
			at := fset.Position(ix.Pos())
			if strconv.Itoa(at.Line) != num || !strings.HasSuffix(filepath.ToSlash(at.Filename), "/ui/$1 a/demo.lyng") {
				t.Errorf("the expression of line %s is at %s", num, at)
			}
			found[num] = true
		}
		return true
	})
	if len(found) != 8 {
		t.Errorf("found %v in:\n%s", found, code)
	}
}
