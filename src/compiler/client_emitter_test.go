package compiler

import (
	"errors"
	"strings"
	"testing"
)

type fakeNode struct{}

func (*fakeNode) cnode() {}

type mockSymbols struct {
	funcs   map[string]*FuncInfo
	comps   map[string]*ComponentInfo
	fields  map[string]string
	structs map[string]*StructInfo
}

func (m *mockSymbols) ResolveFunc(_ *SourceUnit, pkgAlias, name string) *FuncInfo {
	if pkgAlias != "" {
		if f := m.funcs[pkgAlias+"."+name]; f != nil {
			return f
		}
	}
	return m.funcs[name]
}

func (m *mockSymbols) ResolveComponent(_ *SourceUnit, pkgAlias, name string) *ComponentInfo {
	if pkgAlias != "" {
		if c := m.comps[pkgAlias+"."+name]; c != nil {
			return c
		}
	}
	return m.comps[name]
}

func (m *mockSymbols) ResolveStruct(key string) *StructInfo { return m.structs[key] }

func (m *mockSymbols) FallbackField(goName string) string { return m.fields[goName] }

func (m *mockSymbols) ResolveStructField(structName, fieldName string) string {
	if structName != "" {
		if v, ok := m.fields[structName+"."+fieldName]; ok {
			return v
		}
	}
	return m.fields[fieldName]
}

func newTestClientCtx(t *testing.T) *ClientCompileContext {
	t.Helper()
	src := `package demo

import (
	"context"
	"github.com/lynjsx/lyn-go/lyn"
)

func PureAdd(a, b int) int {
	return a + b
}

func ServerFetch(ctx context.Context, id int) (string, error) {
	return "", nil
}

func Badge(label string) lyn.Node {
	return <span>{label}</span>
}

func Demo(items []string, lookup map[string]string, onSave lyn.Handler) lyn.Node {
	count := lyn.State(0)
	counts := lyn.State(map[string]int{})
	doubled := count * 2
	dep := count + 1
	dep = count + 2
	handleSave := func() { count++ }
	_ = items
	_ = lookup
	_ = onSave
	_ = counts
	_ = doubled
	_ = dep
	_ = handleSave
	return <div>{count}</div>
}
`
	u, err := ParseUnit("demo.lyng", "demo", src)
	if err != nil {
		t.Fatalf("ParseUnit failed: %v", err)
	}
	var comp *ComponentInfo
	var badge *ComponentInfo
	for _, c := range u.Components {
		if c.Name == "Demo" {
			comp = c
		}
		if c.Name == "Badge" {
			badge = c
		}
	}
	var pureFn, serverFn *FuncInfo
	for _, f := range u.Functions {
		if f.Name == "PureAdd" {
			pureFn = f
		}
		if f.Name == "ServerFetch" {
			serverFn = f
		}
	}

	syms := &mockSymbols{
		funcs: map[string]*FuncInfo{
			"PureAdd":         pureFn,
			"ServerFetch":     serverFn,
			"ext.PureAdd":     pureFn,
			"ext.ServerFetch": serverFn,
		},
		comps: map[string]*ComponentInfo{
			"Badge":    badge,
			"ui.Badge": badge,
		},
		fields: map[string]string{
			"Item.Title": "title",
			"Title":      "title",
		},
		structs: map[string]*StructInfo{
			"{demo}.Item": {Pkg: "demo", Name: "Item", Order: []string{"Title"}, Fields: map[string]*StructField{
				"Title": {Name: "Title", JSON: "title", Type: "string"},
			}},
		},
	}

	return &ClientCompileContext{
		Unit:            u,
		Comp:            comp,
		Symbols:         syms,
		Mode:            ModeRender,
		CapturedLocals:  make(map[string]bool),
		ServerCalls:     make(map[string]*FuncInfo),
		HelperFuncs:     make(map[string]*FuncInfo),
		BrowserComps:    make(map[string]*ComponentInfo),
		EmitSourceMarks: true,
	}
}

func TestClientEmitterStatementsAndOperators(t *testing.T) {
	ctx := newTestClientCtx(t)

	// Handler with local handler resolution, statements, control flow, loops, debugger, operators
	js, err := ctx.EmitHandler("handleSave", 0)
	if err != nil || !strings.Contains(js, `__s.count = __pe.go.i64("+",__s.count,1)`) {
		t.Fatalf("expected resolved local handler, got js=%q err=%v", js, err)
	}

	// Comprehensive handler body
	handlerSrc := `async (e) => {
		debugger
		if count == 0 || count != 1 && !false {
			x := -count + +1
			x += 2
			x -= 1
			x++
			x--
			for i := 0; i < 3; i++ {
				if i == 1 { return }
			}
			for k := range counts {
				_ = k
			}
			for _, v := range items {
				res := await ServerFetch(v)
				_ = res
			}
			for { return x }
		} else {
			y := items[1:3]
			z := items[:2]
			w := items[1:]
			arr := [1, 2]
			obj := Item{Title: "hi"}
			mp := map[string]int{"a": 1, (e.target.Title): 2}
			fn1 := (n) => n + 1
			fn2 := async (n) => { return await fetch(n) }
			_ = y
			_ = z
			_ = w
			_ = arr
			_ = obj
			_ = mp
			_ = fn1
			_ = fn2
			_ = window.Title
			_ = obj.Title
			_ = lookup["k"]
			_ = counts["k"]
			counts["k"] = 5
			_ = items[0][1]
			_ = unknownVar
			_ = ` + "`raw`" + `
			_ = 'sq\'s'
		}
	}`
	js, err = ctx.EmitHandler(handlerSrc, 5)
	if err != nil {
		t.Fatalf("EmitHandler failed: %v", err)
	}
	for _, want := range []string{
		"async (__s, __p, e) =>",
		"\x01debugger\x02",
		"__pe.go.eq(__s.count,0)",
		"(!__pe.go.eq(__s.count,1))",
		"(!__pe.go.bool(false))",
		`for(let i = 0;(__pe.go.i64cmp(i,3) < 0);i = __pe.go.i64("+",i,1)){`,
		"for(const [k] of __pe.go.entries(__s.counts)){",
		"for(const [_k,v] of __pe.go.entries(__p.items)){",
		"await window.__lyn.callServer(",
		"(__p.items).slice(1,3)",
		"(__p.items).slice(0,2)",
		"(__p.items).slice(1)",
		`{"title":"hi"}`,
		`__pe.go.object([["a",1],[__pe.go.k(e.target.Title),2]])`, // a computed key: built in the literal's order
		`window.Title`,
		`obj.title`,
		`(__p.lookup["k"]??"")`,
		`(__s.counts["k"]??0)`,
		`__pe.go.put(__s.counts,"k",5)`,
		`"sq's"`,
		`"raw"`,
	} {
		if !strings.Contains(js, want) {
			t.Errorf("expected handler JS to contain %q, got:\n%s", want, js)
		}
	}

	// Debugger with EmitSourceMarks = false -> omitted
	ctxNoMarks := newTestClientCtx(t)
	ctxNoMarks.EmitSourceMarks = false
	jsNoMarks, err := ctxNoMarks.EmitHandler("() => { debugger }", 0)
	if err != nil || strings.Contains(jsNoMarks, "debugger") {
		t.Fatalf("expected debugger stripped when EmitSourceMarks=false, got %q err=%v", jsNoMarks, err)
	}

	// Async expression-bodied handler & mark with negative offset
	jsExpr, err := ctxNoMarks.EmitHandler("async () => await fetch(\"/ok\")", -1)
	if err != nil || !strings.Contains(jsExpr, "async (__s, __p, __e) => { (await fetch(\"/ok\")); }") {
		t.Fatalf("unexpected async expr handler: %q err=%v", jsExpr, err)
	}
}

func TestClientEmitterCallsBuiltinsHelpersAndServerValue(t *testing.T) {
	ctx := newTestClientCtx(t)

	exprs := []struct {
		expr string
		want string
	}{
		{`len(items)`, `__pe.go.len(__p.items)`},
		{`append(items, "x")`, `__pe.go.append(__p.items,"x")`},
		{`min(1, 2)`, `__pe.go.min(1,2)`},
		{`max(1, 2)`, `__pe.go.max(1,2)`},
		{`int(count)`, `__pe.go.intval(__s.count)`},
		{`float64(count)`, `__pe.go.floatval(__s.count)`},
		{`string(count)`, `__pe.go.runeStr(__s.count)`}, // string of an int is a rune, as in Go
		{`string(items[0])`, `__pe.go.strval(__p.items[0])`},
		{`bool(count)`, `__pe.go.bool(__s.count)`},
		{`navigate("/home")`, `window.__lyn.navigate("/home")`},
		{`navigate("/home", lyn.WithReload(), lyn.WithReplace())`, `window.__lyn.navigate("/home",{reload:true,replace:true})`},
		{`navigate()`, `undefined`},
		{`lyn.Navigate("/p", lyn.WithReplace())`, `window.__lyn.navigate("/p",{replace:true})`},
		{`parseInt("42")`, `parseInt("42")`},
		{`unknownBareFn(1)`, `unknownBareFn(1)`},
		{`PureAdd(1, 2)`, `__pe.fn.demo_PureAdd(1,2)`},
		{`ServerFetch(1)`, `window.__lyn.serverValue("demo.ServerFetch",[1],0)`},
		{`ext.PureAdd(3, 4)`, `__pe.fn.demo_PureAdd(3,4)`},
		{`ext.ServerFetch(2)`, `window.__lyn.serverValue("demo.ServerFetch",[2],1)`},
		{`lyn.If(count > 0, "yes", "no")`, `(__pe.go.bool((__pe.go.i64cmp(__s.count,0) > 0))?("yes"):("no"))`},
		{`lyn.MapIndexed(items, func(i int, v string) string { return v })`, `__pe.go.values(__p.items).map((_v,_i)=>`},
		{`lyn.Filter(items, (x) => x != "")`, `__pe.go.values(__p.items).filter(`},
		{`lyn.FindOr(items, (x) => x == "a", "none")`, `(__pe.go.values(__p.items).find(`},
		{`lyn.Any(items, (x) => x == "a")`, `__pe.go.values(__p.items).some(`},
		{`lyn.Count(items, (x) => x != "")`, `__pe.go.values(__p.items).filter(`},
		{`lyn.SumBy(items, (x) => len(x))`, `__pe.go.values(__p.items).reduce(`},
		{`strings.ToUpper("hi")`, `__pe.go.strings_ToUpper("hi")`},
		{`getFn()(1, 2)`, `(getFn())(1,2)`},
		{`doubled`, `(__pe.go.i64("*",__s.count,2))`},
	}

	// delete has no result: a statement in a handler, a compile error as a value
	if js, err := ctx.EmitHandler(`() => { delete(counts, "a") }`, 0); err != nil || !strings.Contains(js, `__pe.go.del(__s.counts,"a")`) {
		t.Fatalf("delete statement: %q err=%v", js, err)
	}
	if _, err := ctx.EmitRenderExpr(`delete(counts, "a")`, 0); err == nil || !strings.Contains(err.Error(), "has no result") {
		t.Fatalf("delete as a value must be a compile error, got %v", err)
	}

	for _, tc := range exprs {
		t.Run(tc.expr, func(t *testing.T) {
			got, err := ctx.EmitRenderExpr(tc.expr, 0)
			if err != nil {
				t.Fatalf("EmitRenderExpr(%q) error: %v", tc.expr, err)
			}
			if !strings.Contains(got, tc.want) {
				t.Fatalf("EmitRenderExpr(%q) = %q, want substring %q", tc.expr, got, tc.want)
			}
		})
	}

	// Same-file function call with Symbols == nil
	ctxNoSym := newTestClientCtx(t)
	ctxNoSym.Symbols = nil
	got, err := ctxNoSym.EmitRenderExpr("PureAdd(1, 2)", 0)
	if err != nil || got != "__pe.fn.demo_PureAdd(1,2)" {
		t.Fatalf("same-file helper without Symbols failed: got=%q err=%v", got, err)
	}
}

func TestClientEmitterHelperCompilationAndEligibility(t *testing.T) {
	ctx := newTestClientCtx(t)

	// CanCompileHelperToJS edge cases
	if ctx.CanCompileHelperToJS(nil) {
		t.Fatal("nil func should not be compilable")
	}
	if ctx.CanCompileHelperToJS(&FuncInfo{Name: "Empty", BodySrc: ""}) {
		t.Fatal("empty body should not be compilable")
	}
	if ctx.CanCompileHelperToJS(&FuncInfo{Name: "WithCtx", BodySrc: "{ return 1 }", Params: []ParamInfo{{Name: "ctx", IsContext: true}}}) {
		t.Fatal("context param should not be compilable")
	}
	if ctx.CanCompileHelperToJS(&FuncInfo{Name: "ErrRet", BodySrc: "{ return nil }", ReturnTypes: []string{"error"}}) {
		t.Fatal("error return should not be compilable")
	}
	if ctx.CanCompileHelperToJS(&FuncInfo{Name: "MultiRet", BodySrc: "{ return 1, nil }", ReturnTypes: []string{"int", "error"}}) {
		t.Fatal("multi return should not be compilable")
	}
	if ctx.CanCompileHelperToJS(&FuncInfo{Name: "UsesDB", BodySrc: "{ return db.Query() }"}) {
		t.Fatal("db. call should not be compilable")
	}
	if ctx.CanCompileHelperToJS(&FuncInfo{Name: "EmptyBlock", BodySrc: "{}"}) {
		t.Fatal("empty block should not be compilable")
	}
	if ctx.CanCompileHelperToJS(&FuncInfo{Name: "BadSyntax", BodySrc: "{ @ }"}) {
		t.Fatal("syntax error body should not be compilable")
	}

	goodFn := &FuncInfo{
		Name:    "Add",
		FQN:     "demo.Add",
		Params:  []ParamInfo{{Name: "ctx", IsContext: true}, {Name: "a", Type: "int"}, {Name: "b", Type: "int"}},
		BodySrc: `{ return a + b }`,
	}
	out, err := ctx.EmitHelperFunc(goodFn)
	if err != nil || out != `function(a,b){return __pe.go.i64("+",a,b);}` {
		t.Fatalf("unexpected EmitHelperFunc output: %q err=%v", out, err)
	}

	// Error cases in EmitHelperFunc
	if _, err := ctx.EmitHelperFunc(&FuncInfo{Name: "NoBody"}); err == nil {
		t.Fatal("expected error for empty BodySrc")
	}
	if _, err := ctx.EmitHelperFunc(&FuncInfo{Name: "BadParse", BodySrc: "{ @ }"}); err == nil {
		t.Fatal("expected parse error in EmitHelperFunc")
	}
	if _, err := ctx.EmitHelperFunc(&FuncInfo{Name: "BadEmit", BodySrc: "{ a.b := 1 }"}); err == nil {
		t.Fatal("expected emit error in EmitHelperFunc")
	}
}

func TestClientEmitterBrowserJSXAndHelpers(t *testing.T) {
	ctx := newTestClientCtx(t)

	// Fragment, resolved child component with children, unresolved child component, HTML element with bool/string/forwarded/async events
	jsxSrc := `package demo
func T() {
	x := (<>
		<ui.Badge label="ok" active><b>inner</b></ui.Badge>
		<button disabled onClick={onSave} onDoubleClick={async (e) => await ServerFetch(e)}>Go</button>
	</>)
	_ = x
}`
	ext, err := ExtractJSX("jsx.lyng", jsxSrc)
	if err != nil {
		t.Fatalf("ExtractJSX failed: %v", err)
	}
	ctx.Unit.Extracted = ext
	root := ext.Trees[0]
	js, err := ctx.EmitBrowserJSX(root)
	if err != nil {
		t.Fatalf("EmitBrowserJSX failed: %v", err)
	}
	for _, want := range []string{
		`__pe.frag(`,
		`__pe.c(__pe.fn.demo_Badge,{"label":"ok","active":true,"children":__pe.frag(__pe.h("b",null,"inner"))})`,
		`"disabled":true`,
		`"onClick":__p.onSave`,
		`"onDoubleClick":async (__s,__p,e)=>{(await (await window.__lyn.callServer("demo.ServerFetch",[e])));}`,
	} {
		if !strings.Contains(js, want) {
			t.Errorf("expected BrowserJSX to contain %q, got:\n%s", want, js)
		}
	}

	// A component that isn't a .lyng component can't be rendered by the browser: compile error
	extSrc := "package demo\nfunc T() {\n\tx := <ExternalComp flag />\n\t_ = x\n}"
	ext2, err := ExtractJSX("jsx2.lyng", extSrc)
	if err != nil {
		t.Fatal(err)
	}
	ctx.Unit.Extracted = ext2
	if _, err := ctx.EmitBrowserJSX(ext2.Trees[0]); err == nil || !strings.Contains(err.Error(), "isn't a .lyng component") {
		t.Errorf("expected unresolved browser component error, got %v", err)
	}
	ctx.Unit.Extracted = ext

	// Unknown JsxAttrKind fallback -> "null"
	if v, err := ctx.emitBrowserAttrVal(&JsxAttributeNode{Kind: JsxAttrKind(99)}); err != nil || v != "null" {
		t.Fatalf("expected null for unknown JsxAttrKind, got %q err=%v", v, err)
	}

	// cJSXRef with nil Unit and missing tree ID
	noUnit := &ClientCompileContext{}
	if v, err := noUnit.emitNode(&cJSXRef{ID: 0}, false); err != nil || v != "null" {
		t.Fatalf("expected null for nil unit cJSXRef, got %q err=%v", v, err)
	}
	if v, err := ctx.emitNode(&cJSXRef{ID: 9999}, false); err != nil || v != "null" {
		t.Fatalf("expected null for missing cJSXRef ID, got %q err=%v", v, err)
	}

	// Utility helper coverage: nodeOffset, goStringToJS, isEventAttr, splitTag, ExprHasReactivity, isBrowserObj
	if nodeOffset(&cIdent{Offset: 1}) != 1 ||
		nodeOffset(&cLit{Offset: 2}) != 2 ||
		nodeOffset(&cAssign{Offset: 3}) != 3 ||
		nodeOffset(&cIncDec{Offset: 4}) != 4 ||
		nodeOffset(&cCall{Offset: 5}) != 5 ||
		nodeOffset(&cIf{Offset: 6}) != 6 ||
		nodeOffset(&cFor{Offset: 7}) != 7 ||
		nodeOffset(&cForRange{Offset: 8}) != 8 ||
		nodeOffset(&cReturn{Offset: 9}) != 9 ||
		nodeOffset(&cBinary{}) != -1 {
		t.Fatal("nodeOffset returned unexpected value")
	}
	if goStringToJS(`invalid`) != `invalid` {
		t.Fatal("goStringToJS fallback failed")
	}
	if ev, ok := isEventAttr("onDoubleClick"); !ok || ev != "dblclick" {
		t.Fatalf("expected dblclick, got %q %v", ev, ok)
	}
	if _, ok := isEventAttr("online"); ok {
		t.Fatal("online should not be an event attr")
	}
	if p, n := splitTag("ui.Card"); p != "ui" || n != "Card" {
		t.Fatalf("unexpected splitTag: %q %q", p, n)
	}
	if ExprHasReactivity("@bad", ctx.Comp) {
		t.Fatal("lex error expr should return false")
	}
}

func TestClientEmitterDesugarGoExprAndPlaceholders(t *testing.T) {
	// containsTernary across AST node shapes
	for _, src := range []string{
		`!(a ? b : c)`,
		`1 + (a ? b : c)`,
		`(a ? f : g)(1)`,
		`f(a ? 1 : 2)`,
		`() => (a ? 1 : 2)`,
		`func() int { return a ? 1 : 2 }`,
	} {
		n, err := ParseClientExpr(src, 0)
		if err != nil {
			t.Fatalf("parse %q failed: %v", src, err)
		}
		if !containsTernary(n) {
			t.Errorf("expected containsTernary(%q) == true", src)
		}
	}

	// emitDesugaredGo across unary, binary, member, index, call, single-quoted string, nested ternary JSX
	dummyEmit := func(id int) (string, error) {
		if id == 99 {
			return "", errors.New("boom")
		}
		return "lyn.Element(\"span\", nil)", nil
	}
	got, err := DesugarGoExpr(`!a.b[0] ? 'hello' : (c ? __lyn_jsx(1) : nil)`, false, dummyEmit)
	if err != nil {
		t.Fatalf("DesugarGoExpr failed: %v", err)
	}
	if !strings.Contains(got, `lyn.Text("hello")`) || !strings.Contains(got, `(!a.b[0])`) {
		t.Fatalf("unexpected DesugarGoExpr output: %s", got)
	}

	// Error cases in emitDesugaredGo
	errExprs := []string{
		`a ? (() => 1) : 2`,
		`a ? [1] : 2`,
		`__lyn_jsx(99) ? 1 : 2`,
		`a ? __lyn_jsx(99) : 2`,
		`a ? 1 : __lyn_jsx(99)`,
		`!__lyn_jsx(99) ? 1 : 2`,
		`(__lyn_jsx(99) + 1) ? 1 : 2`,
		`(1 + __lyn_jsx(99)) ? 1 : 2`,
		`(__lyn_jsx(99).x) ? 1 : 2`,
		`(__lyn_jsx(99)[0]) ? 1 : 2`,
		`(a[__lyn_jsx(99)]) ? 1 : 2`,
		`(__lyn_jsx(99)()) ? 1 : 2`,
		`(f(__lyn_jsx(99))) ? 1 : 2`,
	}
	for _, expr := range errExprs {
		if _, err := DesugarGoExpr(expr, false, dummyEmit); err == nil {
			t.Errorf("expected error for DesugarGoExpr(%q)", expr)
		}
	}

	// substituteJSXPlaceholders edge cases
	if s, err := substituteJSXPlaceholders("x + __lyn_jsx(123", dummyEmit); err != nil || s != "x + __lyn_jsx(123" {
		t.Fatalf("unclosed placeholder mismatch: %q err=%v", s, err)
	}
	if _, err := substituteJSXPlaceholders("__lyn_jsx(notnum)", dummyEmit); err == nil {
		t.Fatal("expected atoi error for non-numeric placeholder")
	}
	if _, err := substituteJSXPlaceholders("__lyn_jsx(99)", dummyEmit); err == nil {
		t.Fatal("expected emitter error propagation")
	}
}

func TestClientEmitterErrorPropagation(t *testing.T) {
	ctx := newTestClientCtx(t)

	// Reference to dependent variable `dep` triggers genuine compile error inside emitIdent
	if _, err := ctx.EmitRenderExpr("@bad", 0); err == nil {
		t.Fatal("expected parse error in EmitRenderExpr")
	}
	if _, err := ctx.EmitHandler("@bad", 0); err == nil {
		t.Fatal("expected parse error in EmitHandler")
	}
	if _, err := ctx.EmitHandler("123", 0); err == nil {
		t.Fatal("expected non-func error in EmitHandler")
	}
	if _, err := ctx.EmitHandler("() => { dep = 1 }", 0); err == nil || !strings.Contains(err.Error(), "cannot assign to \"dep\"") {
		t.Fatalf("expected derived assignment error in EmitHandler, got %v", err)
	}
	if _, err := ctx.EmitHandler("() => { dep }", 0); err == nil {
		t.Fatal("expected block error in EmitHandler")
	}

	// Derived var that itself fails to emit (dependent inside derived)
	ctx.Comp.Derived["brokenDerived"] = "@bad"
	if _, err := ctx.EmitRenderExpr("brokenDerived", 0); err == nil {
		t.Fatal("expected brokenDerived error")
	}

	// Unknown cNode type
	if _, err := ctx.emitNode(&fakeNode{}, false); err == nil {
		t.Fatal("expected unsupported node error")
	}

	// Statements & expressions error propagation using `dep` (forced to an identifier browser code rejects)
	delete(ctx.Comp.Derived, "dep")
	ctx.Comp.Dependents["dep"] = true
	handlerErrBodies := []string{
		`() => { return dep }`,
		`() => { if dep { } }`,
		`() => { if true { dep } }`,
		`() => { if true { } else { dep } }`,
		`() => { for dep; true; { } }`,
		`() => { for i := 0; dep; { } }`,
		`() => { for i := 0; i < 1; dep { } }`,
		`() => { for i := 0; i < 1; i++ { dep } }`,
		`() => { for k := range dep { } }`,
		`() => { for k := range items { dep } }`,
		`() => { !dep }`,
		`() => { dep + 1 }`,
		`() => { 1 + dep }`,
		`() => { dep ? 1 : 2 }`,
		`() => { true ? dep : 2 }`,
		`() => { true ? 1 : dep }`,
		`() => { dep.prop }`,
		`() => { dep[0] }`,
		`() => { items[dep] }`,
		`() => { dep[0:1] }`,
		`() => { items[dep:1] }`,
		`() => { items[0:dep] }`,
		`() => { [dep] }`,
		`() => { map[string]int{"a": dep} }`,
		`() => { map[string]int{(dep): 1} }`,
		`() => { x = dep }`,
		`() => { a.b := 1 }`,
		`() => { dep = 1 }`,
		`() => { dep++ }`,
		`() => { (x) => dep }`,
		`() => { (x) => { dep } }`,
		`() => { len(dep) }`,
		`() => { lyn.If(dep, 1, 2) }`,
		`() => { lyn.If(true, dep, 2) }`,
		`() => { lyn.If(true, 1, dep) }`,
		`() => { lyn.Map(dep, (x) => x) }`,
		`() => { lyn.Map(items, dep) }`,
		`() => { lyn.Filter(dep, (x) => true) }`,
		`() => { lyn.Filter(items, dep) }`,
		`() => { lyn.FindOr(dep, (x) => true, 0) }`,
		`() => { lyn.FindOr(items, dep, 0) }`,
		`() => { lyn.FindOr(items, (x) => true, dep) }`,
		`() => { lyn.Any(dep, (x) => true) }`,
		`() => { lyn.Any(items, dep) }`,
		`() => { lyn.Count(dep, (x) => true) }`,
		`() => { lyn.Count(items, dep) }`,
		`() => { lyn.SumBy(dep, (x) => 1) }`,
		`() => { lyn.SumBy(items, dep) }`,
		`() => { lyn.Navigate(dep) }`,
		`() => { strings.ToUpper(dep) }`,
		`() => { ext.PureAdd(dep) }`,
		`() => { dep.method() }`,
		`() => { items.method(dep) }`,
		`() => { (dep[0])() }`,
		`() => { (getFn())(dep) }`,
	}
	for _, h := range handlerErrBodies {
		if _, err := ctx.EmitHandler(h, 0); err == nil {
			t.Errorf("expected error for handler %q", h)
		}
	}

	// Browser JSX error propagation
	badJSXCases := []string{
		`<>{dep}</>`,
		`<ui.Badge label={dep} />`,
		`<ui.Badge>{dep}</ui.Badge>`,
		`<div title={dep} />`,
		`<div><span>{dep}</span></div>`,
		`<button onClick={@bad} />`,
		`<button onClick={() => dep} />`,
		`<button onClick={() => { dep }} />`,
	}
	for _, jsrc := range badJSXCases {
		ext, err := ExtractJSX("badjsx.lyng", "package demo\nfunc F() { _ = "+jsrc+" }")
		if err != nil {
			t.Fatalf("ExtractJSX(%q) failed: %v", jsrc, err)
		}
		ctx.Unit.Extracted = ext
		if _, err := ctx.EmitBrowserJSX(ext.Trees[0]); err == nil {
			t.Errorf("expected EmitBrowserJSX error for %q", jsrc)
		}
	}
}
