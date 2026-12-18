package compiler

import (
	"strings"
	"testing"
)

// A local handler calls a server function without ctx, as all browser code does; the Go the handler is also
// compiled to has to pass it, or the build fails.
func TestLocalHandlerCallsServerFunctionsWithContext(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "go.mod", "module demo\n\ngo 1.24\n")
	writeFile(t, dir, "ui/lib/api.lyng", `package lib

import "context"

func Find(ctx context.Context, q string) (string, error) { return q, nil }
func Ping(ctx context.Context) string { return "pong" }
func Plain(q string) (string, error) { return q, nil }
`)
	writeFile(t, dir, "ui/pages/p.lyng", `package pages

import (
	"context"

	"demo/ui/lib"
	"github.com/lynjsx/lyn-go/lyn"
)

func Save(ctx context.Context, q string) (string, error) { return q, nil }

func P() lyn.Node {
	q := lyn.State("")
	find := func(text string) {
		answer, err := lib.Find(text)
		if err != nil {
			return
		}
		if answer != "" {
			q, _ = Save(answer)
		}
		q = lib.Ping()
		q, _ = lib.Plain(q)
	}
	return <button onClick={() => find("x")}>{q}</button>
}
`)
	res, err := CompileProject(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	var src string
	for _, cf := range res.Compiled {
		if strings.HasSuffix(cf.SourceFile, "p.lyng") {
			src = cf.GoCode
		}
	}
	for _, want := range []string{
		"lib.Find(__lyn.PageContext(), text)",
		"Save(__lyn.PageContext(), answer)",
		"lib.Ping(__lyn.PageContext())",
		"lib.Plain(q)",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("want %s in the generated Go:\n%s", want, src)
		}
	}
}
