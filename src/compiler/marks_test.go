package compiler_test

import (
	"fmt"
	"go/parser"
	"go/token"
	"strings"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/src/compiler"
)

// The compiler's own marks for lines, written in the source as a text, a comment or markup, stay what they are.
func TestLineMarksWrittenInTheSource(t *testing.T) {
	src := `package shop

import "github.com/lynjsx/lyn-go/lyn"

// Note is about /*lyn@7*/ and /*lyn@gen*/.
const Note = "/*lyn@3*/ and /*lyn@gen*/"

func Card(name string) lyn.Node {
	n := lyn.State(0) /*lyn@99*/ // a comment
	raw := ` + "`a /*lyn@5*/ b\n/*lyn@6*/\nc`" + `
	return (
		<p onClick={() => n++} title="/*lyn@8*/ t">{raw}{n}{"/*lyn@4*/ x"} /*lyn@9*/ y {name /* why */}{n // how many
		}</p>
	)
}
`
	cf, err := compiler.CompileSingleFile("card.lyng", "shop", src)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parser.ParseFile(token.NewFileSet(), "card_lyn.go", cf.GoCode, 0); err != nil {
		t.Errorf("%v\n%s", err, cf.GoCode)
	}
	for _, want := range []string{`"/*lyn@3*/ and /*lyn@gen*/"`, "`a /*lyn@5*/ b\n/*lyn@6*/\nc`", `/*lyn@8*/ t`, `"/*lyn@4*/ x"`, `/*lyn@9*/ y`} {
		if !strings.Contains(cf.GoCode, want) {
			t.Errorf("%q is gone:\n%s", want, cf.GoCode)
		}
	}
}

// A comment behind an expression in markup doesn't swallow the code that the compiler writes behind it.
func TestCommentsBehindAnExpression(t *testing.T) {
	src := `package shop

import "github.com/lynjsx/lyn-go/lyn"

func Card(name string, names []string, inner lyn.Node) lyn.Node {
	n := lyn.State(0)
	return (
		<section title={name // the title
		} class={lyn.Str(n) // changes
		} onClick={() => n++ // one more
		}>
			{name // static
			}{n // changes
			}{n > 1 ? <b>{n // inner
			}</b> : nil // no more
			}{n > 2 && <i>x</i> // and
			}
			{lyn.Map(names, func(s string) lyn.Node { return <u>{s // each
			}</u> }) // list
			}{inner // a node
			}
			{// only a comment
			}{/* two */ /* of them */}
			<Card name={name // a prop
			} names={names} inner={<b>y</b> // markup
			} />
		</section>
	)
}
`
	cf, err := compiler.CompileSingleFile("card.lyng", "shop", src)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parser.ParseFile(token.NewFileSet(), "card_lyn.go", cf.GoCode, 0); err != nil {
		t.Errorf("%v\n%s", err, cf.GoCode)
	}
}

func TestMarksOfTheCompilerAreRefused(t *testing.T) {
	_, err := compiler.CompileSingleFile("card.lyng", "shop", "package shop\n\nconst A = \"__lyn_jsx(0)\"\n")
	if err == nil || !strings.Contains(err.Error(), "a mark of the compiler") {
		t.Error(err)
	}
}

// Four times the lines take about four times the time, not sixteen.
func TestAFileOfManyLines(t *testing.T) {
	compile := func(parts int) time.Duration {
		var b strings.Builder
		b.WriteString("package shop\n\nimport \"github.com/lynjsx/lyn-go/lyn\"\n\nfunc Card(name string) lyn.Node {\n\tn := lyn.State(0)\n\treturn (\n\t\t<div>\n")
		for range parts {
			b.WriteString("\t\t\t<p>\n\t\t\t\t{name}\n\t\t\t\t<b onClick={() => n++}>{n}</b>\n\t\t\t</p>\n")
		}
		b.WriteString("\t\t</div>\n\t)\n}\n")
		for i := range parts {
			fmt.Fprintf(&b, "\nfunc sum%d(a, b int) int {\n\tif a > b {\n\t\treturn a\n\t}\n\treturn a + b\n}\n", i)
		}
		start := time.Now()
		if _, err := compiler.CompileSingleFile("cards.lyng", "shop", b.String()); err != nil {
			t.Fatal(err)
		}
		return time.Since(start)
	}
	small, large := compile(420), compile(1680) // 5,000 and 20,000 lines
	t.Logf("%v for 5,000 lines, %v for 20,000", small, large)
	if large > 10*small && large > 5*time.Second {
		t.Errorf("%v for 5,000 lines, %v for 20,000", small, large)
	}
}
