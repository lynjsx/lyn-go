package compiler

import (
	"go/ast"
	"go/token"
	"strings"
	"testing"
)

func TestParseUnitGoSyntaxErrorAndPosHelpers(t *testing.T) {
	src := "package p\n\nfunc Broken( {\n}\n"
	u, err := ParseUnit("broken.lyng", "p", src)
	if err == nil || u == nil || len(u.Errors) == 0 {
		t.Fatalf("expected Go syntax error, got u=%v err=%v", u, err)
	}
	if !strings.Contains(err.Error(), "Go syntax error:") {
		t.Fatalf("unexpected error: %v", err)
	}

	// Direct tests for extractGoParsePos and cleanGoParseErr edge cases
	if pos := extractGoParsePos("nocolons", nil, "abc"); pos != 0 {
		t.Fatalf("expected 0 for malformed msg, got %d", pos)
	}
	if pos := extractGoParsePos("a.lyng:notnum:1: err", nil, "abc"); pos != 0 {
		t.Fatalf("expected 0 for non-numeric line, got %d", pos)
	}
	if pos := extractGoParsePos("a.lyng:2:999: err", nil, "line1\nline2"); pos != len("line1\nline2") {
		t.Fatalf("expected clamped len, got %d", pos)
	}
	if pos := extractGoParsePos("a.lyng:99:1: err", nil, "line1\nline2"); pos != 0 {
		t.Fatalf("expected 0 when line exceeds src, got %d", pos)
	}
	if got := cleanGoParseErr("a.lyng", "a.lyng:1:2: expected ')'"); got != "expected ')'" {
		t.Fatalf("unexpected cleanGoParseErr: %q", got)
	}
	if got := cleanGoParseErr("a.lyng", "a.lyng:rawerr"); got != "rawerr" {
		t.Fatalf("unexpected cleanGoParseErr fallback: %q", got)
	}
}

func TestParseUnitImportsTypesParamsAndSignatures(t *testing.T) {
	src := `package p

import (
	"context"
	myfmt "fmt"
	"github.com/lyn-framework/lyn-go/lyn"
)

type AliasInt int

type Record struct {
	ID    int    ` + "`json:\"id,omitempty\"`" + `
	Label string ` + "`db:\"label\"`" + `
	Skip  string ` + "`json:\"-\"`" + `
}

func ForwardComp() lyn.Node

func SideEffect(context.Context, int, lyn.Node, lyn.Handler) {
	_ = myfmt.Sprint(1)
}

func CompWithMaps(counts map[string]int, labels map[string]string, flags map[string]bool, objs map[string]Record) lyn.Node {
	_ = counts
	_ = labels
	_ = flags
	_ = objs
	return <div/>
}
`
	u, err := ParseUnit("types.lyng", "p", src)
	if err != nil {
		t.Fatalf("ParseUnit failed: %v", err)
	}
	if u.Imports["myfmt"] != "fmt" {
		t.Fatalf("expected aliased import myfmt->fmt, got %+v", u.Imports)
	}
	rec := u.StructFields["Record"]
	if rec["ID"] != "id" || rec["Label"] != "Label" || rec["Skip"] != "Skip" {
		t.Fatalf("unexpected struct fields: %+v", rec)
	}
	if len(u.Functions) != 1 || len(u.Functions[0].ReturnTypes) != 0 {
		t.Fatalf("expected 1 void function, got %+v", u.Functions)
	}
	if len(u.Functions[0].Params) != 4 || !u.Functions[0].Params[0].IsContext || !u.Functions[0].Params[2].IsNode || !u.Functions[0].Params[3].IsHandler {
		t.Fatalf("unexpected unnamed params: %+v", u.Functions[0].Params)
	}
	var compMaps *ComponentInfo
	for _, c := range u.Components {
		if c.Name == "CompWithMaps" {
			compMaps = c
		}
	}
	if compMaps == nil {
		t.Fatal("CompWithMaps not found")
	}
	if compMaps.LocalMapZero["counts"] != "0" || compMaps.LocalMapZero["labels"] != `""` || compMaps.LocalMapZero["flags"] != "false" {
		t.Fatalf("unexpected LocalMapZero: %+v", compMaps.LocalMapZero)
	}
	if _, hasObj := compMaps.LocalMapZero["objs"]; hasObj {
		t.Fatalf("struct value map should not have scalar zero: %+v", compMaps.LocalMapZero)
	}
}

func TestAnalyzerReactivityDerivedDependentsAndErrors(t *testing.T) {
	src := `package p

import "github.com/lyn-framework/lyn-go/lyn"

func GoodComp() lyn.Node {
	a := lyn.State[int](1)
	b := state(2)
	c := useState(3)
	ctxA := lyn.Context[map[string]string]("k1", make(map[string]string))
	ctxB := context("k2", make(map[string]bool))

	localMap := make(map[string]int)
	_ = localMap

	// Local handler
	onBump := func() { a++ }
	_ = onBump

	// Derived reading state, then derived reading derived
	d1 := a + b + c
	d2 := d1 * 2

	// Derived reassigned twice -> becomes dependent
	reassigned := a + 1
	reassigned = a + 2

	// Compound assignment reading reactive -> dependent
	acc := 0
	acc += a

	// Reading a dependent in another var -> also reads reactive
	dep2 := acc + 1

	// Block assignment reading reactive -> becomes dependent (and FuncLit inside block is ignored)
	blkVar := 0
	if true {
		blkVar = a + 10
		fn := func() { a++ }
		_ = fn
	}

	_ = ctxA
	_ = ctxB
	_ = d2
	_ = reassigned
	_ = dep2
	_ = blkVar
	return <div>{d2}</div>
}
`
	u, err := ParseUnit("good.lyng", "p", src)
	if err != nil {
		t.Fatalf("ParseUnit failed: %v", err)
	}
	if len(u.Errors) != 0 {
		t.Fatalf("unexpected errors: %v", u.Errors)
	}
	comp := u.Components[0]
	for _, st := range []string{"a", "b", "c", "ctxA", "ctxB"} {
		if comp.StateMap[st] == nil {
			t.Errorf("expected state %q to be tracked", st)
		}
	}
	if comp.StateMap["ctxA"].MapValueZeroJS != `""` || comp.StateMap["ctxB"].MapValueZeroJS != "false" {
		t.Errorf("unexpected context map zeros: %+v %+v", comp.StateMap["ctxA"], comp.StateMap["ctxB"])
	}
	if comp.LocalMapZero["localMap"] != "0" {
		t.Errorf("expected localMap zero '0', got %q", comp.LocalMapZero["localMap"])
	}
	if _, ok := comp.LocalHandlers["onBump"]; !ok {
		t.Errorf("expected onBump in LocalHandlers")
	}
	if _, ok := comp.Derived["d1"]; !ok {
		t.Errorf("expected d1 in Derived")
	}
	if _, ok := comp.Derived["d2"]; !ok {
		t.Errorf("expected d2 in Derived")
	}
	// Reassigned, compound-assigned and block-assigned reactive locals are derived too (re-run in the browser)
	for _, name := range []string{"reassigned", "acc", "blkVar"} {
		if _, ok := comp.Derived[name]; !ok {
			t.Errorf("expected %s in Derived, got %+v", name, comp.Derived)
		}
	}
	if len(comp.DeriveStmts) == 0 {
		t.Errorf("expected derive statements")
	}
	if _, ok := comp.Derived["dep2"]; !ok {
		t.Errorf("expected dep2 (reading dependent acc once) in Derived, got %+v", comp.Derived)
	}
}

func TestAnalyzerValidationErrors(t *testing.T) {
	src := `package p

import "github.com/lyn-framework/lyn-go/lyn"

func BadStates(x int) lyn.Node {
	x := lyn.State(0)
	y := lyn.State(1)
	y = lyn.State(2)
	y = 10
	if true {
		y = 20
		y++
	}
	return <div>{x}{y}</div>
}
`
	u, err := ParseUnit("bad.lyng", "p", src)
	if err != nil {
		t.Fatalf("ParseUnit returned unexpected hard err: %v", err)
	}
	var msgs []string
	for _, e := range u.Errors {
		msgs = append(msgs, e.Message)
	}
	joined := strings.Join(msgs, "\n")
	for _, want := range []string{
		`state variable "x" collides with component parameter`,
		`duplicate state declaration "y"`,
		`state variable "y" can only be modified inside an event handler`,
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("expected error containing %q, got:\n%s", want, joined)
		}
	}
	// Expect at least 5 errors: collision, dup, top-level y=10, if-block y=20, if-block y++
	if len(u.Errors) < 5 {
		t.Errorf("expected at least 5 errors, got %d:\n%s", len(u.Errors), joined)
	}
}

func TestAnalyzerHelpersEdgeCases(t *testing.T) {
	if z := inferMapZeroFromType("map[string"); z != "" {
		t.Fatalf("expected empty for malformed map type, got %q", z)
	}
	if z := inferMapZeroFromType("[]int"); z != "" {
		t.Fatalf("expected empty for slice type, got %q", z)
	}
	if p := extractParams(&ast.FuncDecl{Type: &ast.FuncType{}}, token.NewFileSet(), ""); p != nil {
		t.Fatalf("expected nil for nil params, got %+v", p)
	}
	if s := sliceNode("abc", token.NewFileSet(), nil); s != "" {
		t.Fatalf("expected empty for nil node, got %q", s)
	}
	fset := token.NewFileSet()
	f := fset.AddFile("x.go", 1, 100)
	// Node whose end offset exceeds len(src)
	badIdent := &ast.Ident{NamePos: f.Pos(50), Name: "foo"}
	if s := sliceNode("short", fset, badIdent); s != "" {
		t.Fatalf("expected empty for out-of-bounds sliceNode, got %q", s)
	}
	if tag := extractJSONTagName(`json:"unclosed`); tag != "" {
		t.Fatalf("expected empty for unclosed json tag, got %q", tag)
	}
	if tag := extractJSONTagName(`xml:"foo"`); tag != "" {
		t.Fatalf("expected empty for missing json tag, got %q", tag)
	}
}
