package compiler

import (
	"encoding/base64"
	"go/ast"
	"strings"
	"testing"
)

func TestGoEmitterComponentsHelpersBrowserCompsAndRPCVariants(t *testing.T) {
	src := `package demo

import (
	"context"
	myfmt "fmt"
	_ "net/http"
	"github.com/lyn-framework/lyn-go/lyn"
)

//lyn:auth admin redirect=/login
//lyn:ratelimit 30 1m key=ip
//lyn:middleware audit, cors
func VoidRPC(ctx context.Context) {
	_ = ctx
}

func ErrOnlyRPC(id int) error {
	_ = id
	return nil
}

func SingleValRPC(id int) int {
	return id + 1
}

func PairRPC(a int) (int, string) {
	return a, myfmt.Sprint(a)
}

func TripleRPC(a int) (int, int, int) {
	return a, a, a
}

func PureFormat(n int) string {
	return myfmt.Sprintf("#%d", n)
}

func PlainWithJSX() lyn.Node {
	// Not a component if returning string; see PlainJSXHelper below
	return <div/>
}

func PlainJSXHelper() string {
	n := <span>static</span>
	return n.Render()
}

func StaticWithLocalHandler() lyn.Node {
	fn := func() {}
	_ = fn
	return <div>static</div>
}

func ChildStateless(label string, active bool, onTap lyn.Handler, children lyn.Node) lyn.Node {
	return <button disabled onClick={onTap}>{label}{children}</button>
}

func ChildStateful(title string) lyn.Node {
	open := lyn.State(true)
	return <div data-open={open}>{title}</div>
}

func NoChildComp(title string) lyn.Node {
	return <b>{title}</b>
}

func Parent(onFwd lyn.Handler) lyn.Node {
	count := lyn.State(1)
	// comment with escaped "quote" in body
	note := "escaped \"str\""
	inner := func() string {
		s := "in \"fn\""
		return s
	}
	_ = note
	_ = inner
	if count < 0 { return nil }
	return (
		<section data-flag={count > 0 ? <span>y</span> : <span>n</span>}>
			<></>
			<p>{PureFormat(count)}</p>
			<ChildStateless key="c1" label={PureFormat(count)} active onTap={() => count++} />
			<ChildStateless label="one" active onTap={onFwd}><i>1</i></ChildStateless>
			<ChildStateless label="two" active><i>1</i><i>2</i></ChildStateless>
			<ChildStateful title={PureFormat(count)} />
			<ExternalWidget key="ext" flag title="x" onClick={() => count++}><span>ext-child</span></ExternalWidget>
			<button onClick={() => {
				VoidRPC()
				ErrOnlyRPC(1)
				SingleValRPC(1)
				PairRPC(1)
				TripleRPC(1)
			}}>Run RPCs</button>
		</section>
	)
}
`
	u, err := ParseUnit("demo.lyng", "demo", src)
	if err != nil {
		t.Fatalf("ParseUnit failed: %v", err)
	}
	symTable := newProjectSymbolTable()
	symTable.addUnit(u)

	cf, err := CompileUnit(u, symTable, nil)
	if err != nil {
		t.Fatalf("CompileUnit failed: %v (errors: %v)", err, cf.Errors)
	}

	// Verify Go code contains expected constructs
	for _, want := range []string{
		`_ "net/http"`,
		`myfmt "fmt"`,
		`lyn.RegisterComponent("demo.Parent"`,
		`lyn.RegisterServerFunc("demo.VoidRPC"`,
		`&lyn.AuthMeta{Required: true, Ability: "admin", Redirect: "/login"}`,
		`&lyn.RateLimitMeta{Max: 30, DecaySeconds: 60, Key: "ip"}`,
		`[]string{"audit", "cors"}`,
		`lyn.CheckExactArgs(pos, named)`,
		`VoidRPC(ctx)`,
		`return nil, ErrOnlyRPC(arg0)`,
		`return SingleValRPC(arg0), nil`,
		`r0, r1 := PairRPC(arg0)`,
		`return []any{r0, r1}, nil`,
		`return TripleRPC(arg0), nil`,
		`onTap.Attr("click")`,
		`lyn.Attr{Name: "disabled", Value: true}`,
		`__lyn.FinishIsland(nil)`,
		`__lyn.Handler(`,
		`ExternalWidget(true, "x", __lyn.Handler(`,
		`lyn.Fragment(`,
		`lyn.Handler{}`,
	} {
		if !strings.Contains(cf.GoCode, want) {
			t.Errorf("expected GoCode to contain %q, got:\n%s", want, cf.GoCode)
		}
	}

	// Verify JS contains helpers, browser components, and handlers
	js := cf.ComponentJS["demo.Parent"]
	for _, want := range []string{
		`window.__pe.fn.demo_PureFormat=function(n)`,
		`window.__pe.fn.demo_ChildStateless={name:"demo.ChildStateless",render:`,
		`window.__pe.fn.demo_ChildStateful={name:"demo.ChildStateful",init:`,
		`handlers:{`,
	} {
		if !strings.Contains(js, want) {
			t.Errorf("expected Parent JS to contain %q, got:\n%s", want, js)
		}
	}
}

func TestGoEmitterErrorsAndEdgeCases(t *testing.T) {
	// CompileUnit with nil AST and empty errors
	res, err := CompileUnit(&SourceUnit{File: "empty.lyng"}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "failed to parse") || res == nil {
		t.Fatalf("expected parse failure for nil AST, got res=%v err=%v", res, err)
	}

	// Non-.lyng filename -> appends _lyn.go
	cf, err := CompileSingleFile("plain.lyn", "p", `package p
import "github.com/lyn-framework/lyn-go/lyn"
func A() lyn.Node { return <div/> }
`)
	if err != nil || cf.OutputGoFile != "plain.lyn_lyn.go" {
		t.Fatalf("expected OutputGoFile plain.lyn_lyn.go, got %q err=%v", cf.OutputGoFile, err)
	}

	// Component accepting no children passed children -> diagnostic error
	cf, err = CompileSingleFile("nochild.lyng", "p", `package p
import "github.com/lyn-framework/lyn-go/lyn"
func Leaf(title string) lyn.Node { return <b>{title}</b> }
func App() lyn.Node { return <Leaf title="ok"><span>bad</span></Leaf> }
`)
	if err == nil || !strings.Contains(err.Error(), "does not accept children") {
		t.Fatalf("expected does not accept children error, got err=%v", err)
	}

	// Non-expr event attr
	_, err = CompileSingleFile("ev.lyng", "p", `package p
import "github.com/lyn-framework/lyn-go/lyn"
func App() lyn.Node { return <button onClick="nope">x</button> }
`)
	if err == nil || !strings.Contains(err.Error(), "expects an expression handler") {
		t.Fatalf("expected event expr error, got %v", err)
	}

	// Invalid inline event handler expr
	_, err = CompileSingleFile("ev2.lyng", "p", `package p
import "github.com/lyn-framework/lyn-go/lyn"
func App() lyn.Node { return <button onClick={123}>x</button> }
`)
	if err == nil || !strings.Contains(err.Error(), "event handler must be a function") {
		t.Fatalf("expected handler function error, got %v", err)
	}

	// Reactive attribute with dependent var -> compile error
	_, err = CompileSingleFile("rattr.lyng", "p", `package p
import "github.com/lyn-framework/lyn-go/lyn"
func App() lyn.Node {
	x := lyn.State(0)
	d := x + 1
	d = x + 2
	return <div title={d + x}/>
}
`)
	if err != nil {
		t.Fatalf("reassigned derived value should compile, got %v", err)
	}

	// Invalid attribute ternary expression (unsugarable array literal)
	_, err = CompileSingleFile("badattr.lyng", "p", `package p
import "github.com/lyn-framework/lyn-go/lyn"
func App(flag bool) lyn.Node {
	return <div title={flag ? [1] : 2}/>
}
`)
	if err == nil || !strings.Contains(err.Error(), "invalid attribute expression") {
		t.Fatalf("expected invalid attribute expression error, got %v", err)
	}

	// Invalid child ternary expression
	_, err = CompileSingleFile("badchild.lyng", "p", `package p
import "github.com/lyn-framework/lyn-go/lyn"
func App(flag bool) lyn.Node {
	return <div>{flag ? [1] : 2}</div>
}
`)
	if err == nil || !strings.Contains(err.Error(), "invalid child expression") {
		t.Fatalf("expected invalid child expression error, got %v", err)
	}

	// Reactive child expression error (dependent var)
	_, err = CompileSingleFile("rchild.lyng", "p", `package p
import "github.com/lyn-framework/lyn-go/lyn"
func App(d int) lyn.Node {
	x := lyn.State(0)
	if x > 0 {
		d = 2
	}
	return <div>{d + x}</div>
}
`)
	if err == nil || !strings.Contains(err.Error(), "reassigned depending on state") {
		t.Fatalf("expected reactive child error, got %v", err)
	}

	// Fragment child error and nested element child error
	_, err = CompileSingleFile("fragerr.lyng", "p", `package p
import "github.com/lyn-framework/lyn-go/lyn"
func App() lyn.Node { return <><button onClick="bad"/></> }
`)
	if err == nil {
		t.Fatal("expected fragment child error")
	}

	// Plain function with bad JSX -> plain error path in emit()
	_, err = CompileSingleFile("plainjsxerr.lyng", "p", `package p
import "github.com/lyn-framework/lyn-go/lyn"
func Plain() lyn.Node { _ = 1; return nil }
func Helper() string {
	n := <button onClick="bad"/>
	return n.Render()
}
`)
	if err == nil {
		t.Fatal("expected plain func JSX error")
	}

	// Component prop errors: resolved component prop error, resolved children error, unresolved prop error, unresolved children error, reactive prop browser JSX error, bad inline handler prop
	badCompCases := []string{
		`package p
import "github.com/lyn-framework/lyn-go/lyn"
func C(onTap lyn.Handler) lyn.Node { return <div/> }
func App() lyn.Node { return <C onTap={123} /> }`,
		`package p
import "github.com/lyn-framework/lyn-go/lyn"
func C(children lyn.Node) lyn.Node { return <div>{children}</div> }
func App() lyn.Node { return <C><button onClick="bad"/></C> }`,
		`package p
import "github.com/lyn-framework/lyn-go/lyn"
func App() lyn.Node { return <Unknown onClick={123} /> }`,
		`package p
import "github.com/lyn-framework/lyn-go/lyn"
func App() lyn.Node { return <Unknown><button onClick="bad"/></Unknown> }`,
		`package p
import "github.com/lyn-framework/lyn-go/lyn"
func C(v int) lyn.Node { return <div>{v}</div> }
func App(d int) lyn.Node {
	x := lyn.State(0)
	if x > 0 {
		d = 2
	}
	return <C v={d + x} />
}`,
	}
	for i, src := range badCompCases {
		if _, err := CompileSingleFile("comp_err.lyng", "p", src); err == nil {
			t.Errorf("case %d: expected compile error", i)
		}
	}

	// Generated Go syntax error (format.Source failure -> non-CompileError wrapped in CompileUnit)
	uSyntax, err := ParseUnit("fmtfail.lyng", "p", `package p
import "github.com/lyn-framework/lyn-go/lyn"
func App() lyn.Node { return <div/> }
`)
	if err != nil {
		t.Fatal(err)
	}
	// Corrupt package name to force format.Source failure in emit()
	uSyntax.Package = "invalid package name"
	cfFail, err := CompileUnit(uSyntax, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "generated Go code syntax error") || len(cfFail.Errors) == 0 {
		t.Fatalf("expected format.Source error, got cf=%v err=%v", cfFail, err)
	}
}

func TestGoEmitterInternalHelpers(t *testing.T) {
	// Missing JSX tree ID inside plain func and component
	u, err := ParseUnit("missing.lyng", "p", `package p
import "github.com/lyn-framework/lyn-go/lyn"
func Helper() any { return __lyn_jsx(999) }
func Comp() lyn.Node { return __lyn_jsx(999) }
`)
	if err != nil {
		t.Fatal(err)
	}
	cf, err := CompileUnit(u, nil, nil)
	if err != nil || !strings.Contains(cf.GoCode, "return nil") {
		t.Fatalf("expected nil fallback for missing JSX ID, got err=%v code:\n%s", err, cf.GoCode)
	}

	// emitComponentPropArg with JSX inside prop AND unknown JsxAttrKind
	e := &goFileEmitter{unit: u, res: &CompiledFile{}}
	st := &compEmitState{elIDs: make(map[*JsxElementNode]int)}
	if v, err := e.emitComponentPropArg(&JsxAttributeNode{Kind: JsxAttrKind(99)}, ParamInfo{}, st); err != nil || v != "nil" {
		t.Fatalf("expected nil fallback for unknown attr kind, got %q %v", v, err)
	}
	u2, err := ParseUnit("propjsx.lyng", "p", `package p
import "github.com/lyn-framework/lyn-go/lyn"
func Card(header lyn.Node) lyn.Node { return <div>{header}</div> }
func App() lyn.Node { return <Card header={<h1>Title</h1>} /> }
`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := CompileUnit(u2, nil, nil); err != nil {
		t.Fatalf("JSX inside component prop failed: %v", err)
	}

	// emitBrowserComponentDef edge cases: nil, no return, non-return stmt before return, bad return expr, bad state init
	if _, err := e.emitBrowserComponentDef(nil, nil); err == nil {
		t.Fatalf("expected error for nil comp")
	}
	uDef, err := ParseUnit("defs.lyng", "p", `package p
import "github.com/lyn-framework/lyn-go/lyn"
func NoReturn() lyn.Node {
	_ = 1
}
func BadReturn() lyn.Node {
	x := lyn.State(0)
	d := x + 1
	d = x + 2
	return <div>{d}</div>
}
func BadStateInit() lyn.Node {
	x := lyn.State(0)
	return <div>{x}</div>
}
func Early(n int) lyn.Node {
	if n > 0 {
		return <b>pos</b>
	}
	return <i>neg</i>
}
func Empty() lyn.Node {
}
func BadExpr() lyn.Node {
	return <div>{lyn.Query("q")}</div>
}
`)
	if err != nil {
		t.Fatal(err)
	}
	eDef := &goFileEmitter{unit: uDef, res: &CompiledFile{}}
	defComp := func(name string) *ComponentInfo {
		for _, c := range uDef.Components {
			if c.Name == name {
				return c
			}
		}
		t.Fatalf("no component %s", name)
		return nil
	}
	if _, err := eDef.emitBrowserComponentDef(defComp("NoReturn"), nil); err == nil || !strings.Contains(err.Error(), "must end with") {
		t.Fatalf("expected error for NoReturn, got %v", err)
	}
	if _, err := eDef.emitBrowserComponentDef(defComp("Empty"), nil); err == nil || !strings.Contains(err.Error(), "no return") {
		t.Fatalf("expected error for Empty, got %v", err)
	}
	if _, err := eDef.emitBrowserComponentDef(defComp("Early"), nil); err == nil || !strings.Contains(err.Error(), "early return") {
		t.Fatalf("expected early return error, got %v", err)
	}
	if s, err := eDef.emitBrowserComponentDef(defComp("BadReturn"), nil); err != nil || !strings.Contains(s, "__D(__s,__p).d") || !strings.Contains(s, "d = __pe.go.add(__s.x,2)") {
		t.Fatalf("expected derive function for reassigned local, got %q %v", s, err)
	}
	// Corrupt state InitSrc: now a compile error instead of a silent null
	defComp("BadStateInit").States[0].InitSrc = "@bad"
	if _, err := eDef.emitBrowserComponentDef(defComp("BadStateInit"), nil); err == nil {
		t.Fatalf("expected error for bad state init")
	}

	// wrapTopLevelReturnsNoIsland with and without `return`
	if got := wrapTopLevelReturnsNoIsland("x := 1", "\t_ = x\n"); !strings.Contains(got, "_ = x") {
		t.Fatalf("unexpected wrapTopLevelReturnsNoIsland without return: %q", got)
	}
	if got := wrapTopLevelReturnsNoIsland("return nil", "\t_ = x\n"); got != "\t_ = x\nreturn nil" {
		t.Fatalf("unexpected wrapTopLevelReturnsNoIsland with return: %q", got)
	}

	// wrapTopLevelReturns with trailing comment without newline and escaped quote inside return expr
	body := `return "a\"b" // trailing comment no newline`
	wrapped := wrapTopLevelReturns(body, "")
	if !strings.Contains(wrapped, `__lyn.FinishIsland("a\"b"`) {
		t.Fatalf("unexpected wrapped return: %q", wrapped)
	}
	// wrapTopLevelReturns with line comment at EOF without newline
	body2 := "return nil\n// eof comment"
	wrapped2 := wrapTopLevelReturns(body2, "")
	if !strings.Contains(wrapped2, "// eof comment") {
		t.Fatalf("expected eof comment preserved: %q", wrapped2)
	}

	// Duplicate import path in addImp via user importing "context" explicitly alongside component
	uDupImp, err := ParseUnit("dupimp.lyng", "p", `package p
import (
	"context"
	"context"
	"github.com/lyn-framework/lyn-go/lyn"
)
func App(ctx context.Context) lyn.Node { _ = ctx; return <div/> }
`)
	if err != nil {
		t.Fatal(err)
	}
	// Keep AST valid; duplicate context triggers seenPaths in addImp
	_ = ast.Inspect
	if _, err := CompileUnit(uDupImp, nil, nil); err != nil {
		t.Fatalf("CompileUnit with explicit context import failed: %v", err)
	}
}

func TestJSEmitterMinifyAndSourceMapEdgeCases(t *testing.T) {
	// EmitComponentJS with nil bindings
	p, d := EmitComponentJS(nil, nil)
	if p != "" || d != "" {
		t.Fatalf("expected empty for nil bindings, got %q %q", p, d)
	}

	// MinifyJS with escaped quotes inside strings
	min := MinifyJS(`const s = "a\"b"; const t = 'c\'d'; return s + t;`)
	if !strings.Contains(min, `"a\"b"`) || !strings.Contains(min, `'c\'d'`) || !strings.Contains(min, `return s+t;`) {
		t.Fatalf("unexpected MinifyJS output: %q", min)
	}

	// BuildDebugJS with:
	// - multi-line text before a source mark
	// - source mark referencing another file (not unit.File)
	// - unit == nil
	// - debugger mark
	unit := &SourceUnit{File: "a.lyng", Original: "line1\nline2\nline3"}
	marked := "header1\nheader2\x016@a.lyng\x02code1;\x010@other.lyng\x02\x01debugger\x02code2;\nfooter"
	dbg := BuildDebugJS(marked, "pkg.Comp", unit)
	if !strings.Contains(dbg, "debugger;") || !strings.Contains(dbg, "sourceMappingURL=data:application/json;charset=utf-8;base64,") {
		t.Fatalf("unexpected BuildDebugJS output:\n%s", dbg)
	}
	_, b64, ok := strings.Cut(dbg, "base64,")
	if !ok {
		t.Fatal("missing base64 source map")
	}
	decoded, err := base64.StdEncoding.DecodeString(strings.TrimSpace(b64))
	if err != nil || !strings.Contains(string(decoded), "file://other.lyng") {
		t.Fatalf("expected file://other.lyng in decoded source map, got %q err=%v", string(decoded), err)
	}

	// BuildDebugJS with nil unit -> fallback sourceURL and empty sourcesContent
	dbgNil := BuildDebugJS("x;\x010@f.lyng\x02y;", `pkg\Comp`, nil)
	if !strings.Contains(dbgNil, "//# sourceURL=lyn:///pkg/Comp.js") {
		t.Fatalf("expected fallback sourceURL, got:\n%s", dbgNil)
	}

	// Negative VLQ delta (second mark pointing to earlier line than first mark)
	dbgNeg := BuildDebugJS("\x0112@a.lyng\x02lineA;\x010@a.lyng\x02lineB;", "pkg.Comp", unit)
	if !strings.Contains(dbgNeg, "sourceMappingURL=") {
		t.Fatalf("expected sourceMappingURL for negative VLQ, got:\n%s", dbgNeg)
	}
}
