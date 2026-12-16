package compiler

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Edge cases and error paths of the browser-code pipeline (client parser, statement emitter, type inference,
// derive functions, the Go emitter and project wiring) that the feature tests don't reach.

// ci2Err is an expression that parses but fails during browser-code emission.
const ci2Err = "lyn.PagePath(1)"

func ci2ParseErr(t *testing.T, src, want string) {
	t.Helper()
	_, err := ParseClientStmts(src, 0)
	if err == nil {
		t.Errorf("ParseClientStmts(%q): expected an error containing %q", src, want)
		return
	}
	if !strings.Contains(err.Error(), want) {
		t.Errorf("ParseClientStmts(%q): expected %q in %v", src, want, err)
	}
}

func TestCI2ClientParserStatementErrors(t *testing.T) {
	for src, want := range map[string]string{
		`x := "abc`:                            "unterminated",
		"x, = 1":                               "unexpected",
		"x, y += 1":                            `expected = or := after 2 assignment targets, got "+="`,
		"a.b, c := 1, 2":                       "non-name on left side of :=",
		"a, b := -f()":                         "assignment mismatch: 2 variables but 1 values",
		"-x":                                   "expression is not a statement",
		"var x = )":                            "unexpected",
		"var a, b, c = 1, 2":                   "assignment mismatch: 3 variables but 2 values",
		"var x":                                "var declaration needs a type or a value",
		"const k int":                          "missing value in const declaration",
		"switch ) {}":                          "unexpected",
		"switch x ]":                           `expected "{"`,
		"switch x { case ): }":                 "unexpected",
		"switch { default: default: }":         "multiple defaults in switch",
		"switch { foo() }":                     `expected case or default in switch, got "foo"`,
		"switch { case 1 x() }":                `expected ":"`,
		"switch { case 1: x + 1 }":             "expression is not a statement",
		"switch { case 1: x() y() }":           `unexpected "y" after statement`,
		"for k := range ) {}":                  "unexpected",
		"for k := range xs x":                  `expected "{"`,
		"f := func() (int { return 1 }":        `expected ")"`,
		"if true { x() } else { switch ) {} }": "unexpected",
	} {
		ci2ParseErr(t, src, want)
	}

	for _, src := range []string{
		"f := func() (n int, err error) { return }",
		"await fetch(u)",
		"a, b := await load()",
		"if ; ok { x() }",
		"switch { case 1: ; x(); y() }",
	} {
		if _, err := ParseClientStmts(src, 0); err != nil {
			t.Errorf("ParseClientStmts(%q) failed: %v", src, err)
		}
	}

	// named results are dropped from the function type
	stmts, err := ParseClientStmts("f := func() (n int, err error) { return }", 0)
	if err != nil {
		t.Fatal(err)
	}
	fn := stmts[0].(*cAssign).Value.(*cFunc)
	if strings.Join(fn.Results, ",") != "int,error" {
		t.Errorf("expected results [int error], got %q", fn.Results)
	}
	// `await` stands alone as a statement
	stmts, _ = ParseClientStmts("await fetch(u)", 0)
	if u, ok := stmts[0].(*cUnary); !ok || u.Op != "await" {
		t.Errorf("expected an await statement, got %#v", stmts[0])
	}
}

func TestCI2HandlerEmissionErrorsPropagate(t *testing.T) {
	two := "func Two() (int, error) { return 1, nil }\n\n"
	for name, stmts := range map[string]string{
		"if body":         "if n > 0 {\n" + ci2Err + "\n}",
		"for body":        "for i := 0; i < 1; i++ {\n" + ci2Err + "\n}",
		"comma-ok target": "arr := []int{1}\nvar ok bool\narr[" + ci2Err + "], ok = m[\"k\"]\n_ = ok",
		"stdlib target":   "arr := []int{1}\nvar e error\narr[" + ci2Err + "], e = strconv.Atoi(\"1\")\n_ = e",
		"rpc target":      "arr := []int{1}\nvar e error\narr[" + ci2Err + "], e = Two()\n_ = e",
		"slice object":    "x := " + ci2Err + "[1:]\n_ = x",
		"map key":         "mm := map[string]int{(" + ci2Err + "): 1}\n_ = mm",
		"arrow body":      "f := (s) => " + ci2Err + "\n_ = f",
		"ternary cond":    "x := " + ci2Err + " ? 1 : 2\n_ = x",
		"ternary else":    "x := n > 1 ? 1 : " + ci2Err + "\n_ = x",
		"page title arg":  "lyn.PageTitle(" + ci2Err + ")",
		"page head arg":   "lyn.PageHead(" + ci2Err + ")",
		"redirect arg":    "lyn.PageRedirect(" + ci2Err + ")",
	} {
		t.Run(name, func(t *testing.T) {
			a3MustErr(t, two+a3Handler(stmts), "lyn.PagePath() takes no arguments")
		})
	}
}

func TestCI2HandlerStatementForms(t *testing.T) {
	two := "func Two() (int, error) { return 1, nil }\n\n"
	js := a3MustJS(t, two+a3Handler(`var _ = len(items)
		_, ok := m["k"]
		_, err := Two()
		n = 0755
		out = out[1:]
		f := func(_ int, s string) { out = s }
		f(1, "x")
		_ = ok
		_ = err`),
		"__pe.go.len(__p.items);",
		`{const __m`, `ok=__ok`,
		"try{(await window.__lyn.callServer(\"demo.Two\"",
		"__s.n=0o755",
		"__pe.go.strSlice(__s.out,1)",
		"(_0,s)=>",
	)
	if strings.Contains(js, "let _ ") || strings.Contains(js, "let _,") {
		t.Errorf("blank identifiers must not be declared:\n%s", js)
	}

	// a tuple assignment from an expression that isn't a call or map index is rejected
	a3MustErr(t, a3Handler("a, b := await fetch(\"/x\")\n_ = a\n_ = b"), "multi-value assignment from this expression is not supported")
}

func TestCI2ClientParserMoreErrors(t *testing.T) {
	for src, want := range map[string]string{
		"x() }":              `unexpected "}"`,
		"for range ) {}":     "unexpected",
		"for range xs x":     `expected "{"`,
		"for range xs { } }": `unexpected "}"`,
	} {
		ci2ParseErr(t, src, want)
	}
}

func TestCI2LocalFuncValuesAndLocalHandlers(t *testing.T) {
	two := "func Fetch() string { return \"x\" }\n\n"
	// a local func value that calls the server is awaited where it's called
	a3MustJS(t, two+a3Handler(`f := func() { out = Fetch() }
		f()`), "let f=async()=>{", "(await f())")
	// ... and can't be called from a synchronous callback
	a3MustErr(t, two+a3Handler(`f := func() { out = Fetch() }
		_ = lyn.Filter(items, func(s string) bool { f(); return true })`),
		"f() calls the server, so it can't be called inside the callback passed to lyn.Filter")

	// a component-level local handler that fails to compile reports its own error
	a3MustErr(t, `func Demo() lyn.Node {
	n := lyn.State(0)
	bad := func() { n = `+ci2Err+` }
	return <button onClick={() => { bad() }}>{n}</button>
}
`, "lyn.PagePath() takes no arguments")
	// an async local handler can't be called from a synchronous callback
	a3MustErr(t, two+`func Demo(items []string) lyn.Node {
	out := lyn.State("")
	reload := func() { out = Fetch() }
	return <button onClick={() => { _ = lyn.Filter(items, func(s string) bool { reload(); return true }) }}>{out}</button>
}
`, "reload() calls the server, so it can't be called inside the callback passed to lyn.Filter")
	// unary expressions in a local handler are walked when deciding whether it is async
	a3MustJS(t, `func Demo() lyn.Node {
	n := lyn.State(1)
	flip := func() { n = -n }
	return <button onClick={() => { flip() }}>{n}</button>
}
`, `const flip=()=>{__s.n=__pe.go.i64("-",0,__s.n);};flip();`)
}

func TestCI2ClientContextLocalHandlersAndComponents(t *testing.T) {
	ctx := newTestClientCtx(t)
	ctx.Comp.LocalHandlers["arrowBad"] = "() => " + ci2Err
	if _, err := ctx.EmitHandler("() => { arrowBad() }", 0); err == nil || !strings.Contains(err.Error(), "takes no arguments") {
		t.Errorf("expected the expression-bodied local handler's error, got %v", err)
	}
	ctx = newTestClientCtx(t)
	ctx.Comp.LocalHandlers["waits"] = "() => { await fetch(\"/x\") }"
	js, err := ctx.EmitHandler("() => { waits() }", 0)
	if err != nil || !strings.Contains(js, "(await waits())") {
		t.Errorf("expected a local handler using await to be awaited, got %q err=%v", js, err)
	}
	// without a symbol table, calls to the unit's own functions still make a local handler async
	ctx = newTestClientCtx(t)
	ctx.Symbols = nil
	ctx.Comp.LocalHandlers["addUp"] = "func() { PureAdd(1, 2) }"
	js, err = ctx.EmitHandler("() => { addUp() }", 0)
	if err != nil || !strings.Contains(js, "(await addUp())") {
		t.Errorf("expected a local handler calling a unit function to be awaited, got %q err=%v", js, err)
	}

	// cross-package component calls render browser components; argument errors propagate
	ctx = newTestClientCtx(t)
	js, err = ctx.EmitRenderExpr(`ui.Badge("x")`, 0)
	if err != nil || !strings.Contains(js, `__pe.c(__pe.fn.demo_Badge,{"label":"x"})`) {
		t.Errorf("expected a browser component call, got %q err=%v", js, err)
	}
	if _, err := ctx.EmitRenderExpr("ui.Badge("+ci2Err+")", 0); err == nil || !strings.Contains(err.Error(), "takes no arguments") {
		t.Errorf("expected argument error, got %v", err)
	}
	// context parameters are skipped and missing arguments are left out
	badge := ctx.Symbols.(*mockSymbols).comps["Badge"]
	withCtx := *badge
	withCtx.Params = append([]ParamInfo{{Name: "ctx", IsContext: true}}, badge.Params...)
	withCtx.Params = append(withCtx.Params, ParamInfo{Name: "extra"})
	out, err := ctx.emitComponentCall(&withCtx, &cCall{}, []string{`"a"`})
	if err != nil || out != `__pe.c(__pe.fn.demo_Badge,{"label":"a"})` {
		t.Errorf("unexpected component call %q err=%v", out, err)
	}

	// a browser JSX event handler whose body fails to compile
	jsxSrc := "package demo\nfunc T() {\n\tx := <button onClick={() => { " + ci2Err + " }}>Go</button>\n\t_ = x\n}"
	ext, err := ExtractJSX("jsx.lyng", jsxSrc)
	if err != nil {
		t.Fatal(err)
	}
	ctx.Unit.Extracted = ext
	if _, err := ctx.EmitBrowserJSX(ext.Trees[0]); err == nil || !strings.Contains(err.Error(), "takes no arguments") {
		t.Errorf("expected browser handler error, got %v", err)
	}
}

func TestCI2HandlerTypesAndFields(t *testing.T) {
	types := "type Rec struct {\n\tFirst  string `json:\"first-name\"`\n\tSecret string `json:\"-\"`\n}\n\n"
	a3MustJS(t, types+`func Demo(r Rec) lyn.Node {
	out := lyn.State("")
	return <button onClick={() => {
		mm := map[string]int{}
		v, ok := mm["k"]
		var a int64 = 5
		f := a * 2.0
		g := a == 5
		x := 1
		x := 2
		_ := x
		_ = ok
		_ = f
		_ = g
		out = r.First + r.Secret + lyn.Str(v)
	}}>{out}</button>
}
`,
		`v=__ok`, `?__m`, `:0;`, // a local map's comma-ok zero comes from its static type
		"(a*2.0)",             // int64 times an untyped float constant isn't exact-integer arithmetic
		"__pe.go.eq(a,5)",     // int64 equality needs no exact-integer helper
		"let x=1;x=2;",        // a repeated := in the same block doesn't redeclare (JS would throw)
		`__p.r["first-name"]`, // JSON keys that aren't JS identifiers use index syntax
		"__p.r.Secret",        // fields without a JSON key keep their Go name
	)
}

func TestCI2ComponentLocalsInBrowserCode(t *testing.T) {
	// a plain component local captured by a handler is passed as a prop
	a3MustJS(t, `func Demo() lyn.Node {
	out := lyn.State("")
	greeting := "hi"
	return <button onClick={() => { out = greeting }}>{out}</button>
}
`, "__s.out=__p.greeting")
	// a markup local can't be re-rendered by browser code
	a3MustErr(t, `func Demo() lyn.Node {
	show := lyn.State(false)
	hdr := <h1>hi</h1>
	return <div>{show ? hdr : nil}</div>
}
`, `"hdr" is server-rendered markup (lyn.Node)`)

	// without a derive function, a value computed by several statements can't be inlined
	// (a local first set by `x++` or `for x = range` has no single initialiser)
	ctx := newTestClientCtx(t)
	ctx.Comp.Derived["dep"] = ""
	if _, err := ctx.EmitRenderExpr("dep", 0); err == nil || !strings.Contains(err.Error(), `variable "dep" is computed from state by statements`) {
		t.Errorf("expected multi-statement derived error, got %v", err)
	}
	// a local handler calling a function the symbol table resolves is async
	ctx = newTestClientCtx(t)
	ctx.Comp.LocalHandlers["addUp"] = "func() { PureAdd(1, 2) }"
	js, err := ctx.EmitHandler("() => { addUp() }", 0)
	if err != nil || !strings.Contains(js, "(await addUp())") {
		t.Errorf("expected a local handler calling a resolved function to be awaited, got %q err=%v", js, err)
	}
}

func TestCI2StaticTypeInference(t *testing.T) {
	ctx := newTestClientCtx(t)
	syms := ctx.Symbols.(*mockSymbols)
	syms.structs["{demo}.Wrap"] = &StructInfo{Pkg: "demo", Name: "Wrap", Order: []string{"Item", "Hidden"}, Fields: map[string]*StructField{
		"Item":   {Name: "Item", JSON: "Item", Type: "{demo}.Item", Embedded: true},
		"Hidden": {Name: "Hidden", Type: "string"},
	}}
	syms.funcs["Nothing"] = &FuncInfo{Name: "Nothing"}
	syms.funcs["OnlyErr"] = &FuncInfo{Name: "OnlyErr", ReturnTypes: []string{"error"}}
	ctx.localVars = map[string]bool{"arr": true, "w": true, "g": true, "PureAdd": true}
	ctx.localTypes = map[string]string{"arr": "[3]int", "w": "{demo}.Wrap", "g": "{demo}.Item[int]", "PureAdd": "func"}
	ctx.Comp.StateMap["slot"] = &StateVar{Name: "slot", IsCallSlot: true, TypeHint: "bool"}
	ctx.Comp.StateMap["feed"] = &StateVar{Name: "feed", LiveTypeArg: "[]string"}
	ctx.Comp.StateMap["typed"] = &StateVar{Name: "typed", TypeArg: "float64"}
	ctx.Comp.StateMap["blank"] = &StateVar{Name: "blank"}
	ctx.Comp.LocalDecls["declared"] = &LocalDecl{Type: "int64"}
	ctx.Comp.LocalDecls["asserted"] = &LocalDecl{Src: "v.(int)", ResultIndex: 1}
	ctx.Comp.LocalDecls["loop"] = &LocalDecl{Src: "loop + 1"}
	ctx.Comp.LocalDecls["opaque"] = &LocalDecl{}

	for expr, want := range map[string]string{
		`'x'`:                 "string",
		`strings.ToUpper`:     "",
		`arr[1:]`:             "[]int",
		`count * 2`:           "int",
		`2 * count`:           "int",
		`1 + 2.5`:             typeUntypedFloat,
		`min(count, mystery)`: "",
		`new(Item)`:           "",
		`lyn.Map(items, func(s string) lyn.Node { return nil })`: "[]lyn.Node",
		`lyn.Keys(counts)`:  "[]string",
		`lyn.Keys()`:        "",
		`window.alert("x")`: typeDOM,
		`PureAdd(1, 2)`:     "",
		`Nothing()`:         "",
		`OnlyErr()`:         "",
		`w.Title`:           "string",
		`w.Missing`:         "",
		`g.Title`:           "string",
		`slot`:              "bool",
		`feed`:              "[]string",
		`typed`:             "float64",
		`blank`:             "",
		`declared`:          "int64",
		`asserted`:          "",
		`loop`:              "",
		`opaque`:            "",
	} {
		node, err := ParseClientExpr(expr, 0)
		if err != nil {
			t.Errorf("ParseClientExpr(%q): %v", expr, err)
			continue
		}
		if got := ctx.typeOf(node); got != want {
			t.Errorf("typeOf(%s) = %q, want %q", expr, got, want)
		}
	}

	// fields without a JSON key are left out of a struct's zero value
	if z := ctx.zeroJS("{demo}.Wrap", 0); z != `{"Item":{"title":""}}` {
		t.Errorf("unexpected zero value %s", z)
	}
	// without a unit or symbol table nothing resolves
	bare := &ClientCompileContext{}
	if bare.lookupStruct("{demo}.Item") != nil || bare.identType("x") != "" {
		t.Error("expected nothing to resolve without a unit")
	}
	noDecls := &ClientCompileContext{Comp: &ComponentInfo{}}
	if noDecls.componentLocalType("x") != "" {
		t.Error("expected no type without local declarations")
	}
}

func TestCI2ComponentBodyDeclarations(t *testing.T) {
	// var/const/type declarations in a component body become captured locals
	js := a3MustJS(t, `func Pair() (int, string) { return 1, "a" }

func Demo() lyn.Node {
	n := lyn.State(0)
	type tag string
	var label = "x"
	var _ = 1
	var num, word = Pair()
	var t tag = "q"
	return <button onClick={() => { n = num + len(word) + len(label) + len(t) }}>{n}</button>
}
`, "__p.num", "__pe.go.len(__p.word)", "__pe.go.len(__p.label)", "__pe.go.len(__p.t)")
	if strings.Contains(js, "__p._") {
		t.Errorf("blank declarations must not be captured:\n%s", js)
	}
}

func TestCI2ReactiveLocalClassification(t *testing.T) {
	js := a3MustJS(t, `type Box struct{ V int }

func Demo() lyn.Node {
	n := lyn.State(4)
	var doubled = n * 2
	total := n + 1
	total++
	sign := 0
	if x := n; x > 3 {
		sign = 1
	}
	kind := ""
	switch y := n; y {
	case 4:
		kind = "four"
	}
	arr := []int{0}
	arr[0] = n
	box := Box{}
	box.V = n
	ptr := &Box{}
	(*ptr).V = n
	// (a local handler reassigned under a state condition is a compile error: TestLocalHandlerReassignment)
	return <div>
		<p>{doubled} {total} {sign} {kind} {arr[0]} {box.V} {ptr.V}</p>
		<button onClick={() => n++}>x</button>
	</div>
}
`, "window.__pe.derive", "doubled=", `total=__pe.go.i64("+",total,1)`, "if(__pe.go.bool((__pe.go.i64cmp(x,3)>0))){sign=1;}", "switch(", "arr[0]=__s.n", "box.V=__s.n")
	if !strings.Contains(js, "ptr.V=__s.n") || !strings.Contains(js, `"ptr":ptr`) {
		t.Errorf("expected a write through a dereferenced pointer to be derived:\n%s", js)
	}

	// a reactive tuple declaration from a multi-value function can't be recomputed in the browser
	a3MustErr(t, `func split(v int) (int, int) { return v / 2, v % 2 }

func Demo() lyn.Node {
	n := lyn.State(4)
	var half, rest = split(n)
	return <p>{half} {rest}</p>
}
`, "split() returns 2 values; multi-value calls are only supported in event handlers")

	// a statement assigning through a call result doesn't make anything reactive
	a3MustJS(t, `type Box struct{ V int }

var shared = &Box{}

func get() *Box { return shared }

func Demo() lyn.Node {
	n := lyn.State(1)
	if n > 0 {
		get().V = 2
	}
	return <p>{n}</p>
}
`, "texts:")
}

func TestCI2AnalyzerEdgeCases(t *testing.T) {
	// a body-less component declaration is rejected
	a3MustErr(t, "func External() lyn.Node\n", "function External has no body")

	// a parenthesised call statement isn't a page effect and stays in the server render
	cf, err := CompileSingleFile("a3.lyng", "demo", a3Header+`func Demo() lyn.Node {
	n := lyn.State(0)
	(println("render"))
	return <button onClick={() => n++}>{n}</button>
}
`)
	if err != nil {
		t.Fatalf("compile failed: %v", err)
	}
	if !strings.Contains(cf.GoCode, `println("render")`) {
		t.Errorf("expected the parenthesised call to stay in the server render:\n%s", cf.GoCode)
	}

	// a lyn.Call callback with unnamed parameters counts them as call arguments
	a3MustJS(t, `func Load(id string, page int) string { return id }

func Demo() lyn.Node {
	data, _, _, _, run := lyn.Call(func(string, int) any { return Load("a", 1) })
	return <button onClick={() => run("b", 2)}>{data}</button>
}
`, `__s.__call(0,"b",2)`)

	// a call trigger can't be reassigned, even under a state condition
	a3MustErr(t, `func Demo() lyn.Node {
	q := lyn.State("")
	data, _, _, _, run := lyn.Call("/api?q=" + q)
	other := run
	if q != "" {
		run = other
	}
	return <button onClick={() => run()}>{data}</button>
}
`, `call trigger "run" cannot be reassigned`)

	// names recorded as non-reactive dependents of state count as reactive reads
	expr, err := parser.ParseExpr("total + 1")
	if err != nil {
		t.Fatal(err)
	}
	comp := &ComponentInfo{StateMap: map[string]*StateVar{}, Derived: map[string]string{}, Dependents: map[string]bool{"total": true}}
	if !exprReadsReactive(expr, comp) {
		t.Error("expected a dependent name to be a reactive read")
	}
	comp.Dependents = map[string]bool{}
	if exprReadsReactive(expr, comp) {
		t.Error("expected no reactive read")
	}
}

func TestCI2EndpointParamTypeRewriting(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "go.mod", "module shop\n\ngo 1.24\n")
	writeFile(t, dir, "ui/api/links.lyng", `package api

import (
	"context"

	"github.com/lynjsx/lyn-go/lyn"
)

//lyn:route POST /api/links
func SaveLink(ctx context.Context, target lyn.TrustedURL, count (int)) error {
	return nil
}
`)
	res, err := CompileProject(dir, true)
	if err != nil || len(res.Errors) > 0 {
		t.Fatalf("CompileProject failed: %v %v", err, res.Errors)
	}
	b, err := os.ReadFile(filepath.Join(dir, ".lyn-cache", "gen", "lyn_app_gen.go"))
	if err != nil {
		t.Fatal(err)
	}
	appGen := string(b)
	if _, err := parser.ParseFile(token.NewFileSet(), "lyn_app_gen.go", appGen, parser.AllErrors); err != nil {
		t.Fatalf("lyn_app_gen.go has a syntax error: %v\n%s", err, appGen)
	}
	for _, want := range []string{"var a1 lyn.TrustedURL", "var a2 (int)"} {
		if !strings.Contains(appGen, want) {
			t.Errorf("expected lyn_app_gen.go to contain %q:\n%s", want, appGen)
		}
	}
}

// A variadic endpoint parameter used to generate `var aN ...T` (invalid Go) in lyn_app_gen.go.
func TestCI2EndpointVariadicParamRejected(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "go.mod", "module shop\n\ngo 1.24\n")
	writeFile(t, dir, "ui/api/tags.lyng", `package api

import "context"

//lyn:route POST /api/tags
func SaveTags(ctx context.Context, tags ...string) error {
	return nil
}
`)
	_, err := CompileProject(dir, true)
	if err == nil || !strings.Contains(err.Error(), `JSON endpoint SaveTags: variadic parameter "tags" is not supported`) ||
		!strings.Contains(err.Error(), "Use a slice parameter instead: tags []string") {
		t.Fatalf("expected a variadic endpoint parameter error, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".lyn-cache", "gen", "lyn_app_gen.go")); err == nil {
		t.Error("no app wiring must be written when the project has errors")
	}
}
