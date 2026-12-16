package compiler

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Regression tests for the feedback #3 compiler audit (Go statements in browser code, derived
// values, static types, browser components, endpoints, crash safety).

const a3Header = "package demo\n\nimport (\n\t\"errors\"\n\t\"slices\"\n\t\"strconv\"\n\t\"github.com/lyn-framework/lyn-go/lyn\"\n)\n\nvar _ = errors.New\nvar _ = strconv.Itoa\nvar _ = slices.Sort[[]int]\n\n"

// a3Compile compiles src (a .lyng file body after a3Header) and returns the joined production JS.
func a3Compile(t *testing.T, body string) (string, *CompiledFile, error) {
	t.Helper()
	cf, err := CompileSingleFile("a3.lyng", "demo", a3Header+body)
	if cf == nil {
		return "", nil, err
	}
	return strings.Join(mapValues(cf.ComponentJS), "\n"), cf, err
}

func a3MustJS(t *testing.T, body string, wants ...string) string {
	t.Helper()
	js, cf, err := a3Compile(t, body)
	if err != nil {
		goCode := ""
		if cf != nil {
			goCode = cf.GoCode
		}
		t.Fatalf("compile failed: %v\n%s", err, goCode)
	}
	for _, w := range wants {
		if !strings.Contains(js, w) {
			t.Errorf("expected JS to contain %q:\n%s", w, js)
		}
	}
	return js
}

func a3MustErr(t *testing.T, body string, wants ...string) {
	t.Helper()
	_, _, err := a3Compile(t, body)
	if err == nil {
		t.Fatalf("expected a compile error containing %q", wants)
	}
	for _, w := range wants {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("expected error to contain %q, got: %v", w, err)
		}
	}
}

func a3Handler(stmts string) string {
	return "func Demo(items []string, m map[string]int) lyn.Node {\n\tout := lyn.State(\"\")\n\tn := lyn.State(0)\n\treturn <div><button onClick={() => {\n" +
		stmts + "\n\t}}>x</button><p>{out}{n}</p></div>\n}\n"
}

// Finding 2: Go `var` and other statements in handlers compile to valid JS; unsupported ones are errors.
func TestAudit3GoStatementsInHandlers(t *testing.T) {
	a3MustJS(t, a3Handler(`var a int
		var b, c = 1, "x"
		var s []string
		var p struct{ X int }
		const k = 3
		var mm map[string]int
		_ = p
		out = lyn.Str(a) + c + lyn.Str(b+k+len(s)+len(mm))`),
		"let a=0;", "let b=1;let c=\"x\";", "let s=null;", "const k=3;", "let mm=null;")

	// switch with init, tag, multiple expressions, default; break inside switch; labeled loops rejected
	a3MustJS(t, a3Handler(`switch x := n; x {
		case 1, 2:
			out = "small"
		case 3:
			out = "three"
			break
		default:
			out = "big"
		}
		switch {
		case n > 10:
			out = "x"
		}
		for i := 0; i < 3; i++ {
			if i == 1 {
				continue
			}
			if i == 2 {
				break
			}
		}`), "switch(true)", "__pe.go.eq(__sw", "default:", "continue;", "break;")

	// tuple assignment, swap, comma-ok map lookup, if-init, strconv two-value
	a3MustJS(t, a3Handler(`a, b := 1, 2
		a, b = b, a
		v, ok := m["k"]
		if w, ok2 := m["z"]; ok2 {
			v += w
		}
		i, err := strconv.Atoi(out)
		if err != nil {
			out = err.Error()
			return
		}
		_ = ok
		n = a + b + v + i`), "[a,b]=[b,a];", "__pe.go.has(", "[i,err]=__pe.go.strconv_Atoi2(", "err.Error()")

	for name, tc := range map[string]struct{ stmts, want string }{
		"go":          {`go func() {}()`, "not supported in browser code"},
		"defer":       {`defer println()`, "not supported in browser code"},
		"goto":        {`goto L`, "not supported in browser code"},
		"labeled":     {"L:\n\t\tfor {\n\t\t\tbreak L\n\t\t}", ""},
		"block":       {`{ n = 1 }`, ""},
		"bad expr":    {`n + 1`, ""},
		"grouped var": {"var (\n\t\t\tq = 1\n\t\t)", ""},
		"multi ret":   {`return 1, 2`, ""},
		"junk":        {`n = 1 n = 2`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := a3Compile(t, a3Handler(tc.stmts))
			if err == nil {
				t.Fatalf("expected compile error for %s", name)
			}
			if tc.want != "" && !strings.Contains(err.Error(), tc.want) {
				t.Errorf("expected %q in %v", tc.want, err)
			}
		})
	}
}

func TestAudit3ClientParserStatements(t *testing.T) {
	good := []string{
		"var x int = 1",
		"var f func(a int, b string) (int, error)",
		"var ch map[string][]chan int",
		"var e interface{}",
		"var g struct{ A int }",
		"var ok bool; if ok { x() }",
		"switch y := f(); { case y > 1: x() }",
		"switch { }",
		"for i := range 10 { _ = i }",
		"x, y := f()",
		"x, y = y, x",
		"x.a, y[0] = 1, 2",
		"debugger",
		"var p *T",
		"var q []Pair[int, string]",
		"var r (int)",
		"var fn func() func() int",
		"x := []*Item{}",
		"x := &Item{A: 1}",
		"y := *p",
		"x := a * b",
		"x := -*p",
		"for range xs { f() }",
		"n := 0x1F + 0o17 + 0b101 + 1e3 + 2.5E-2",
	}
	for _, src := range good {
		if _, err := ParseClientStmts(src, 0); err != nil {
			t.Errorf("ParseClientStmts(%q) failed: %v", src, err)
		}
	}
	bad := map[string]string{
		"select {}":           "not supported",
		"fallthrough":         "not supported",
		"type T int":          "not supported",
		"break L":             "label",
		"continue L":          "label",
		"x + 1":               "",
		"x, y := 1":           "",
		"1 = x":               "",
		"var (a = 1)":         "",
		"x := 1 y := 2":       "",
		"switch x { case 1: ": "",
		"var":                 "",
		"if x := 1; { }":      "",
		"x, f() = 1, 2":       "",
	}
	for src, want := range bad {
		_, err := ParseClientStmts(src, 0)
		if err == nil {
			t.Errorf("ParseClientStmts(%q): expected error", src)
			continue
		}
		if want != "" && !strings.Contains(err.Error(), want) {
			t.Errorf("ParseClientStmts(%q): expected %q in %v", src, want, err)
		}
	}
}

// Finding 14 (F1-11): two-value RPC calls become try/catch with a Go-shaped error.
func TestAudit3TwoValueRPC(t *testing.T) {
	body := `func Save(name string) (string, error) {
	if name == "" {
		return "", errors.New("empty")
	}
	return "saved " + name, nil
}

func Load() (int, string) { return 1, "a" }

func Demo() lyn.Node {
	msg := lyn.State("")
	return <button onClick={() => {
		res, err := Save(msg)
		if err != nil {
			msg = "error: " + err.Error()
			return
		}
		a, b := Load()
		msg = res + b + lyn.Str(a)
	}}>{msg}</button>
}
`
	a3MustJS(t, body, "let res,err;try{res=(await window.__lyn.callServer(\"demo.Save\"", "err=null;}catch(", "res=\"\";err=__pe.go.err(", "err.Error()", "let a,b;[a,b]=(await")
	// two-value RPC inside a synchronous callback is rejected (finding 10)
	a3MustErr(t, `func Check(s string) bool { return s != "" }

func Demo(items []string) lyn.Node {
	out := lyn.State([]string{})
	return <button onClick={() => { out = lyn.Filter(items, func(s string) bool { return Check(s) }) }}>x</button>
}
`, "can't be called inside the callback passed to lyn.Filter")
	// two-value calls in render expressions are rejected
	a3MustErr(t, `func Pair() (int, int) { return 1, 2 }

func Demo() lyn.Node {
	n := lyn.State(0)
	return <button onClick={() => { a, b := Pair(); n = a + b; go func() {}() }}>{n}</button>
}
`, "not supported")
}

// Finding 4/6/15: derived locals assigned under conditions update, closures don't capture stale values,
// and the derived computation is emitted once per render pass.
func TestAudit3DerivedValues(t *testing.T) {
	js := a3MustJS(t, `func Demo(total int) lyn.Node {
	page := lyn.State(1)
	label := "none"
	if page > 1 {
		label = "some"
	}
	start := (page - 1) * 10
	end := min(total, start+10)
	pages := []int{}
	for i := 1; i <= total/10 && i <= page; i++ {
		pages = append(pages, i)
	}
	return <div>
		<p>{label} {start}-{end}</p>
		<ul>{lyn.Map(pages, func(p int) lyn.Node { return <li>{p}</li> })}</ul>
		<button onClick={() => page = min(end, page + 1)}>next</button>
	</div>
}
`, "window.__pe.derive", "if(__pe.go.bool((__s.page>1))){label=\"some\";}", "__D(__s,__p).label", "__pe.go.idiv(__p.total,10)", "pages=__pe.go.append(pages,i)")
	if strings.Count(js, "(__s.page-1)") != 1 {
		t.Errorf("expected the derived computation to be emitted once:\n%s", js)
	}

	// a parameter reassigned depending on state can't be used in browser code
	a3MustErr(t, `func Demo(size int) lyn.Node {
	big := lyn.State(false)
	if big {
		size = size * 2
	}
	return <p>{size}</p>
}
`, `parameter "size" is reassigned depending on state`)

	// derived values can't be assigned from handlers
	a3MustErr(t, `func Demo() lyn.Node {
	n := lyn.State(1)
	d := n * 2
	return <button onClick={() => d = 3}>{d}</button>
}
`, `cannot assign to "d"`)

	// pruneDerive keeps mutating calls and drops side-effect-free statements
	js2 := a3MustJS(t, `func Demo(src []int) lyn.Node {
	asc := lyn.State(true)
	xs := append([]int{}, src...)
	if asc {
		slices.Sort(xs)
	} else {
		slices.Reverse(xs)
	}
	seen := map[int]bool{}
	for _, x := range xs {
		seen[x] = true
	}
	delete(seen, 0)
	switch {
	case asc:
		xs = append(xs, len(seen))
	}
	println("debug")
	return <p>{len(xs)}</p>
}
`, "slices_Sort", "slices_Reverse", "__pe.go.del(seen,0)", "case __pe.go.bool(__s.asc)")
	if strings.Contains(js2, "println") {
		t.Errorf("side-effect-free calls must be pruned from the derive function:\n%s", js2)
	}
}

// Finding 5: struct fields map to JSON keys by static type, not by name or parameter names.
func TestAudit3StructFieldMapping(t *testing.T) {
	js := a3MustJS(t, "type Item struct {\n\tID    int64  `json:\"id\"`\n\tTitle string `json:\"title\"`\n\tSecret string `json:\"-\"`\n}\n\ntype Other struct {\n\tID    int64\n\tTitle string\n}\n\n"+
		`func Demo(items []Item, others []Other) lyn.Node {
	sel := lyn.State(Item{})
	o := lyn.State(Other{})
	return <div>
		{lyn.Map(items, func(e Item) lyn.Node { return <button onClick={() => { sel = e; o = Other{ID: e.ID, Title: e.Title} }}>{e.Title}</button> })}
		<p>{sel.Title} {o.Title} {o.ID}</p>
		<input onInput={(e) => o.Title = e.target.value} />
	</div>
}
`, "e.title", "__s.sel.title", "__s.o.Title", "__s.o.ID", `{"ID":e.id,"Title":e.title}`, "e.target.value")
	if strings.Contains(js, "e.target.Value") {
		t.Errorf("DOM event must not be field-mapped:\n%s", js)
	}

	// zero values of typed vars follow the struct shape
	a3MustJS(t, "type P struct {\n\tX int `json:\"x\"`\n\tName string\n\tTags []string\n}\n\n"+a3Handler(`var p P
		out = p.Name + lyn.Str(p.X)`), `let p={"x":0,"Name":"","Tags":null};`)
}

// Finding 8 and 12: integer division truncates, string indexing/slicing use UTF-8 bytes.
func TestAudit3IntegerAndStringSemantics(t *testing.T) {
	a3MustJS(t, a3Handler(`a := 7
		b := 2
		f := 7.0
		s := "héllo"
		c := s[1]
		r := s[1:3]
		a /= b
		n = a / b + int(f/2) + len(s) + int(c) + len(r) + 0o17 % 3`),
		"__pe.go.idiv(a,b)", "a=__pe.go.idiv(a,b)", "(f/2)", "__pe.go.byteAt(s,1)", "__pe.go.strSlice(s,1,3)", "0o17")
}

// Finding 9: int64/uint64 arithmetic is exact beyond 2^53.
func TestAudit3Int64Arithmetic(t *testing.T) {
	a3MustJS(t, `func Demo(id int64) lyn.Node {
	big := lyn.State(int64(0))
	u := lyn.State(uint64(1))
	return <button onClick={() => {
		big = big + id
		big++
		big -= 2
		u = u * 3
		if big > id {
			big = big / 2
		}
	}}>{big}{u}</button>
}
`, `__pe.go.i64("+",__s.big,__p.id)`, `__s.big=__pe.go.i64("+",__s.big,1)`, `__pe.go.i64("-",__s.big,2)`, `__pe.go.i64("*u",__s.u,3)`, `(__pe.go.i64cmp(__s.big,__p.id)>0)`)
}

// Finding 3: a static lyn.Map whose items bind loop variables becomes a reactive block;
// one evaluated outside the markup is rejected.
func TestAudit3StaticMapCapture(t *testing.T) {
	a3MustJS(t, `func Demo(users []string) lyn.Node {
	picked := lyn.State("")
	return <ul>{lyn.Map(users, func(u string) lyn.Node {
		return <li class={picked == u ? "on" : ""}>{u}</li>
	})}</ul>
}
`, "blocks:", "__p.users")
	a3MustErr(t, `func Demo(users []string) lyn.Node {
	picked := lyn.State("")
	rows := lyn.Map(users, func(u string) lyn.Node {
		return <li class={picked == u ? "on" : ""}>{u}</li>
	})
	return <ul>{rows}</ul>
}
`, `captures loop variable "u"`)
	a3MustErr(t, `func Demo(users []string) lyn.Node {
	picked := lyn.State("")
	rows := lyn.Map(users, func(u string) lyn.Node {
		return <li>{picked + u}</li>
	})
	return <ul>{rows}</ul>
}
`, `captures loop variable "u"`)
}

// Finding 7: component and Node-typed calls in markup render as nodes, not text.
func TestAudit3NodeTypedChildren(t *testing.T) {
	js, cf, err := a3Compile(t, `func Badge(n int) lyn.Node {
	return <b class="badge">{n}</b>
}

func Demo() lyn.Node {
	count := lyn.State(1)
	static := Badge(7)
	return <div>
		<p>{Badge(count)}</p>
		<p>{Badge(3)}</p>
		<p>{static}</p>
		<button onClick={() => count++}>inc</button>
	</div>
}
`)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`__lyn.ReactiveBlock(0, Badge__lyn(__lyn.Child("demo.Badge"), count))`, `Badge__lyn(__lyn.Child("demo.Badge"), 3)`} {
		if !strings.Contains(cf.GoCode, want) {
			t.Errorf("expected Go to contain %q:\n%s", want, cf.GoCode)
		}
	}
	if strings.Contains(cf.GoCode, "lyn.Text(Badge") || strings.Contains(cf.GoCode, "lyn.Text(static)") {
		t.Errorf("Node values must not be rendered as text:\n%s", cf.GoCode)
	}
	if !strings.Contains(js, `__pe.c(__pe.fn.demo_Badge,{"n":__s.count})`) || !strings.Contains(js, "window.__pe.fn.demo_Badge=") {
		t.Errorf("expected browser component for Badge:\n%s", js)
	}

	// a browser-rendered component that can't run in the browser is a compile error
	a3MustErr(t, `func Early(n int) lyn.Node {
	if n > 1 {
		return <b>big</b>
	}
	return <i>small</i>
}

func Demo() lyn.Node {
	n := lyn.State(1)
	return <div>{n > 0 ? <Early n={n} /> : nil}</div>
}
`, "re-rendered in the browser", "early return")

	// server-rendered markup can't be captured by island browser code
	a3MustErr(t, `func Demo(children lyn.Node) lyn.Node {
	open := lyn.State(false)
	return <div>{open ? children : nil}</div>
}
`, `"children" is server-rendered markup`)
}

// Finding 16 (F1-14): children passed between islands stay bound to the parent island,
// and //lyn:optional props get Go zero values.
func TestAudit3ChildrenOwnershipAndOptionalProps(t *testing.T) {
	js, cf, err := a3Compile(t, `//lyn:optional note, count
func Panel(title string, note string, count int, children lyn.Node) lyn.Node {
	open := lyn.State(false)
	return <section hidden={!open}><h3>{title}{note}{count}</h3>{children}</section>
}

func Demo() lyn.Node {
	n := lyn.State(0)
	return <div>
		<Panel title="a"><button onClick={() => n++}>{n}</button></Panel>
		<Panel title="b" note="x"><i>static</i></Panel>
		{n > 1 ? <Panel title="c" /> : nil}
	</div>
}
`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(cf.GoCode, `{Name: "data-pe-own", Value: __lyn.IslandID}`) {
		t.Errorf("expected children carrying parent bindings to be wrapped:\n%s", cf.GoCode)
	}
	if strings.Count(cf.GoCode, "data-pe-own") != 1 {
		t.Errorf("static children must not be wrapped:\n%s", cf.GoCode)
	}
	if !strings.Contains(cf.GoCode, `*new(string)`) || !strings.Contains(cf.GoCode, `*new(int)`) {
		t.Errorf("expected zero values for omitted optional props:\n%s", cf.GoCode)
	}
	if !strings.Contains(js, `"note":""`) || !strings.Contains(js, `"count":0`) {
		t.Errorf("expected browser zero values for omitted optional props:\n%s", js)
	}
	a3MustErr(t, "//lyn:optional nope\nfunc P(a string) lyn.Node { return <p>{a}</p> }\n", `"nope", which is not a parameter`)
	a3MustErr(t, "//lyn:optional t\nfunc P(t time.Time) lyn.Node { return <p/> }\n", "optional props must use predeclared or lyn types")
	a3MustErr(t, "func P(a string) lyn.Node { return <p>{a}</p> }\nfunc Q() lyn.Node { return <P /> }\n", `missing required prop "a"`)
	for typ, ok := range map[string]bool{"string": true, "[]int": true, "map[string]lyn.Node": true, "time.Time": false, "Item": false, "struct{ A int }": false, "[": false} {
		if optionalPropTypeOK(typ) != ok {
			t.Errorf("optionalPropTypeOK(%q) != %v", typ, ok)
		}
	}
}

// Finding 1: <style>/<script> text is raw (node.go neutralises it); html={} stays the raw escape hatch.
func TestAudit3RawTextElements(t *testing.T) {
	_, cf, err := a3Compile(t, "func Demo() lyn.Node {\n\treturn <div><style>a > b</style><style>{\"p > i { color: red }\"}</style><p>a > b</p></div>\n}\n")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(cf.GoCode, `lyn.Text("a > b")`) || !strings.Contains(cf.GoCode, `lyn.Text("p > i { color: red }")`) || !strings.Contains(cf.GoCode, `lyn.RawHTML("a &gt; b")`) {
		t.Errorf("unexpected raw text emission:\n%s", cf.GoCode)
	}
}

// Finding 11: body-less functions are diagnosed and compiler panics become diagnostics.
func TestAudit3BodylessAndRecover(t *testing.T) {
	_, _, err := a3Compile(t, "func Ext() lyn.Node\n\nfunc helper(int) int\n")
	if err == nil || !strings.Contains(err.Error(), "function Ext has no body") {
		t.Fatalf("expected body-less diagnostic, got %v", err)
	}
	if ce := internalError("f.lyng", "x", "boom"); !strings.Contains(ce.Error(), "internal compiler error: boom") {
		t.Errorf("unexpected internal error: %v", ce)
	}
	// a nil-AST unit makes the emitter panic internally: CompileUnit recovers into a diagnostic
	u := &SourceUnit{File: "p.lyng", Original: "package p", AST: nil}
	if _, err := CompileUnit(u, nil, nil); err == nil {
		t.Error("expected error for unit without AST")
	}
	if _, err := CompileUnit(nil, nil, nil); err == nil {
		t.Error("expected error for nil unit")
	}
	broken := &SourceUnit{File: "p.lyng", Original: "package p", AST: &ast.File{Name: ast.NewIdent("p")}}
	cf, err := CompileUnit(broken, nil, nil)
	if err == nil || cf == nil || !strings.Contains(err.Error(), "internal compiler error") {
		t.Errorf("expected recovered panic, got %v", err)
	}
	// ParseUnit recovers too (a nil-pointer symbol lookup can't crash the CLI or the LSP)
	if u, err := ParseUnit("p.lyng", "p", "package p\n"); err != nil || u == nil {
		t.Errorf("ParseUnit failed: %v", err)
	}
	res, err := CompileProjectWithOverrides(string([]byte{0}), false, nil)
	if err == nil && res != nil && len(res.Errors) == 0 {
		t.Log("project with NUL path compiled without errors")
	}
}

// Finding 17 / 18 and InvalidBodyError: endpoint wiring with generics, import aliases and body unwrapping.
func TestAudit3EndpointWiring(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "go.mod", "module bank2\n\ngo 1.24\n")
	writeFile(t, dir, "core/types.go", "package core\n\ntype Page[T any] struct {\n\tItems []T `json:\"items\"`\n}\n\ntype Pair[A, B any] struct {\n\tA A\n\tB B\n}\n\ntype Item struct {\n\tName string `json:\"name\"`\n}\n\ntype Named struct {\n\tInput string `json:\"input\"`\n}\n\ntype Base struct {\n\tReq string `json:\"req\"`\n}\n\ntype Wrapped struct {\n\tBase\n\tN int `json:\"n\"`\n}\n")
	writeFile(t, dir, "ui/api/endpoints.lyng", `package api

import (
	"context"

	"bank2/core"
	c2 "bank2/core"
)

//lyn:route POST /api/page
func SavePage(ctx context.Context, p core.Page[core.Item]) (any, error) { return p, nil }

//lyn:route POST /api/pair
func SavePair(ctx context.Context, p c2.Pair[string, core.Item]) (any, error) { return p, nil }

//lyn:route POST /api/named
func SaveNamed(ctx context.Context, input core.Named) (any, error) { return input, nil }

//lyn:route POST /api/wrapped
func SaveWrapped(ctx context.Context, req core.Wrapped) (any, error) { return req, nil }

//lyn:route POST /api/two
func SaveTwo(ctx context.Context, a string, b int) (any, error) { return a, nil }

//lyn:route POST /api/list
func SaveList(ctx context.Context, items []c2.Item) (any, error) { return items, nil }
`)
	res, err := CompileProject(dir, true)
	if err != nil {
		t.Fatalf("CompileProject failed: %v", err)
	}
	_ = res
	appGen, err := os.ReadFile(filepath.Join(dir, ".lyn-cache", "gen", "lyn_app_gen.go"))
	if err != nil {
		t.Fatal(err)
	}
	gen := string(appGen)
	if _, err := parser.ParseFile(token.NewFileSet(), "lyn_app_gen.go", gen, 0); err != nil {
		t.Fatalf("generated wiring doesn't parse: %v\n%s", err, gen)
	}
	for _, want := range []string{
		"lynpkg1.Page[lynpkg1.Item]",
		"lynpkg1.Pair[string, lynpkg1.Item]",
		"[]lynpkg1.Item",
		// struct with a JSON field named like the param: never unwrap
		"if err := json.Unmarshal(body, &a1); err != nil {\n\t\t\t\t\treturn nil, lyn.InvalidBodyError(\"\", err)",
		// struct without such a field: unwrap {"p": {...}}
		`if raw, ok := bodyMap["p"]; ok && len(bodyMap) == 1`,
		`lyn.InvalidBodyError("p", err)`,
		`lyn.InvalidBodyError("a", err)`,
	} {
		if !strings.Contains(gen, want) {
			t.Errorf("expected wiring to contain %q:\n%s", want, gen)
		}
	}
	if strings.Contains(gen, "fmt.Sprintf") || strings.Contains(gen, `"fmt"`) {
		t.Errorf("wiring must not format body errors itself:\n%s", gen)
	}
	// promoted field from an embedded struct counts as a JSON field named like the param
	if !strings.Contains(gen, "SaveWrapped") || strings.Contains(sectionOf(gen, "SaveWrapped"), `bodyMap["req"]`) {
		t.Errorf("embedded field req must prevent unwrapping:\n%s", sectionOf(gen, "SaveWrapped"))
	}

	// the same package imported under two names keeps both imports in the component file
	dir2 := t.TempDir()
	writeFile(t, dir2, "go.mod", "module bank3\n\ngo 1.24\n")
	writeFile(t, dir2, "core/core.go", "package core\n\nfunc A() string { return \"a\" }\nfunc B() string { return \"b\" }\n")
	writeFile(t, dir2, "ui/pages/home.lyng", `package pages

import (
	"bank3/core"
	c2 "bank3/core"

	"github.com/lyn-framework/lyn-go/lyn"
)

//lyn:route /
func Home() lyn.Node {
	return <p>{core.A()}{c2.B()}</p>
}
`)
	res2, err := CompileProject(dir2, true)
	if err != nil {
		t.Fatalf("CompileProject failed: %v", err)
	}
	var code string
	for _, cf := range res2.Compiled {
		code += cf.GoCode
	}
	if !strings.Contains(code, "\"bank3/core\"") || !strings.Contains(code, "c2 \"bank3/core\"") {
		t.Errorf("expected both imports of bank3/core:\n%s", code)
	}
}

func sectionOf(gen, name string) string {
	i := strings.Index(gen, name)
	if i < 0 {
		return ""
	}
	rest := gen[i:]
	if j := strings.Index(rest[1:], "lyn.RegisterEndpoint"); j >= 0 {
		return rest[:j+1]
	}
	return rest
}

func TestAudit3StructHasJSONKey(t *testing.T) {
	st := newProjectSymbolTable()
	st.Structs["{p}.A"] = &StructInfo{Name: "A", Fields: map[string]*StructField{
		"Name": {Name: "Name", JSON: "Name", Type: "string"},
		"Ext":  {Name: "Ext", Type: "{x}.Unknown", Embedded: true},
	}, Order: []string{"Name", "Ext"}}
	st.Structs["{p}.B"] = &StructInfo{Name: "B", Fields: map[string]*StructField{
		"Name": {Name: "Name", JSON: "name", Type: "string"},
	}, Order: []string{"Name"}}
	if known, has := st.structHasJSONKey("*{p}.B", "NAME", 0); !known || !has {
		t.Error("expected case-insensitive match")
	}
	if known, has := st.structHasJSONKey("{p}.B[int]", "other", 0); !known || has {
		t.Error("expected known without key")
	}
	if known, _ := st.structHasJSONKey("{p}.A", "zzz", 0); known {
		t.Error("unknown embedded struct must make the answer unknown")
	}
	if known, has := st.structHasJSONKey("{p}.A", "name", 0); !known || !has {
		t.Error("expected direct field match before unknown embedded")
	}
	if known, _ := st.structHasJSONKey("{p}.Missing", "x", 0); known {
		t.Error("missing struct must be unknown")
	}
	var nilTable *ProjectSymbolTable
	if known, _ := nilTable.structHasJSONKey("{p}.B", "x", 0); known {
		t.Error("nil table must be unknown")
	}
	if unitImports(nil) != nil || unitImports(&FuncInfo{}) != nil {
		t.Error("unitImports without unit must be nil")
	}
}

func TestAudit3LiveTrackingContext(t *testing.T) {
	cf2, err := CompileSingleFile("live.lyng", "demo", `package demo

import (
	"context"
	"github.com/lyn-framework/lyn-go/lyn"
)

func ListOrders(ctx context.Context) []string { return nil }

func Demo() lyn.Node {
	orders := lyn.Live(ListOrders(lyn.PageContext()))
	return <p>{len(orders)}</p>
}
`)
	if err != nil {
		t.Fatalf("compile failed: %v", err)
	}
	if !strings.Contains(cf2.GoCode, "func(__liveCtx context.Context)") || !strings.Contains(cf2.GoCode, "ListOrders(__liveCtx)") {
		t.Errorf("expected live reads to use the tracked context:\n%s", cf2.GoCode)
	}
}

// Every statement and expression form propagates errors from its parts (a parameter reassigned
// depending on state can't be read by browser code, so each use below must fail).
func TestAudit3ErrorPropagation(t *testing.T) {
	pre := `type P struct {
	X int ` + "`json:\"x\"`" + `
}

func Save(n int) (string, error) { return "", nil }
func Pair(n int) (int, int) { return n, n }
func Triple() (int, int, error) { return 0, 0, nil }

func Demo(size int, pm map[string]int, items []string, s string, m map[string]int) lyn.Node {
	big := lyn.State(false)
	if big {
		size = 2
		pm = nil
	}
	n := lyn.State(0)
	return <button onClick={() => {
		`
	post := "\n\t}}>x</button>\n}\n"
	stmts := []string{
		"switch size {\n\t\t}",
		"switch {\n\t\tcase size > 1:\n\t\t}",
		"switch x := size; x {\n\t\t}",
		"switch n {\n\t\tcase size:\n\t\t}",
		"switch n {\n\t\tcase 1:\n\t\t\tn = size\n\t\t}",
		"switch n {\n\t\tdefault:\n\t\t\tn = size\n\t\t}",
		"var a = size\n\t\t_ = a",
		"var a, b = size, 1\n\t\t_, _ = a, b",
		"var a, b = Pair(size)\n\t\t_, _ = a, b",
		"a, b := size, 1\n\t\t_, _ = a, b",
		"a, b := 1, size\n\t\t_, _ = a, b",
		"pm[\"k\"], n = 1, 2",
		"v, ok := m[lyn.Str(size)]\n\t\t_, _ = v, ok",
		"v, ok := pm[\"k\"]\n\t\t_, _ = v, ok",
		"i, err := strconv.Atoi(lyn.Str(size))\n\t\t_, _ = i, err",
		"res, err := Save(size)\n\t\t_, _ = res, err",
		"a, b := Pair(size)\n\t\t_, _ = a, b",
		"if x := size; x > 0 {\n\t\t}",
		"if n > 0 {\n\t\t\tn = 1\n\t\t} else {\n\t\t\tn = size\n\t\t}",
		"for i := size; i < 3; i++ {\n\t\t}",
		"for i := 0; i < size; i++ {\n\t\t}",
		"for i := 0; i < 3; i += size {\n\t\t}",
		"for _, x := range items {\n\t\t\tn = size + len(x)\n\t\t}",
		"for range size {\n\t\t}",
		"n = int(s[size])",
		"n = len(s[size:])",
		"n = len(s[:size])",
		"n = len(s[1:size])",
		"n = size / 2",
		"n = len([]int{size})",
		"n = m[\"k\"] + size",
		"p := P{X: size}\n\t\t_ = p",
		"n = -size",
		"n = big ? size : 1",
		"n += size",
		"n /= size",
		"n = func() int { return size }()",
		"n = len(items[size])",
		"n = len(lyn.Map(items, func(x string) int { return size }))",
		"n = len(map[string]int{\"a\": size})",
		"var q P = P{X: size}\n\t\t_ = q",
	}
	for _, st := range stmts {
		_, _, err := a3Compile(t, pre+st+post)
		if err == nil || !strings.Contains(err.Error(), `parameter "size"`) && !strings.Contains(err.Error(), `parameter "pm"`) {
			t.Errorf("%q: expected the reactive-parameter error, got %v", st, err)
		}
	}

	shapes := map[string]string{
		"a, b, c := m[\"k\"]\n\t\t_, _, _ = a, b, c":        "a map index yields 2 values",
		"a, b, c := strconv.Atoi(s)\n\t\t_, _, _ = a, b, c": "strconv.Atoi returns 2 values",
		"a, b := unknownFn()\n\t\t_, _ = a, b":              "multi-value assignment from this call is not supported",
		"a, b, c := Save(1)\n\t\t_, _, _ = a, b, c":         "Save() returns 2 values",
		"a, b, c := Triple()\n\t\t_, _, _ = a, b, c":        "browser code supports (value, error) results",
		"a, b := n, Save(1)\n\t\t_, _ = a, b":               "assign them on their own line",
		"a, b := <-ch\n\t\t_, _ = a, b":                     "",
		"a, b := lyn.Map(items, nil)\n\t\t_, _ = a, b":      "multi-value assignment from this call",
		"a, b := (m)[\"k\"], 1, 2\n\t\t_, _ = a, b":         "assignment mismatch",
	}
	for st, want := range shapes {
		_, _, err := a3Compile(t, pre+st+post)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: expected error containing %q, got %v", st, want, err)
		}
	}

	// multi-value calls in render-mode derive code are rejected
	a3MustErr(t, `func Pair(n int) (int, int) { return n, n }

func Demo() lyn.Node {
	n := lyn.State(1)
	a, b := Pair(n)
	return <p>{a + b}</p>
}
`, "only supported in event handlers")
}

func TestAudit3TypeHelpers(t *testing.T) {
	imps := map[string]string{"core": "app/core", "lyn": lynImportPath}
	for in, want := range map[string]string{
		"int":                    "int",
		"Item":                   "{app/ui}.Item",
		"core.Item":              "{app/core}.Item",
		"lyn.Node":               "lyn.Node",
		"other.Thing":            "other.Thing",
		"*core.Item":             "*{app/core}.Item",
		"[]int":                  "[]int",
		"[3]int":                 "[3]int",
		"[...]int":               "[...]int",
		"map[string][]core.Item": "map[string][]{app/core}.Item",
		"core.Page[Item]":        "{app/core}.Page[{app/ui}.Item]",
		"core.Pair[int, string]": "{app/core}.Pair[int,string]",
		"(int)":                  "int",
		"interface{}":            "any",
		"func(int) string":       "func",
		"struct{ A int }":        "struct{}",
		"chan int":               "chan",
		"a.b.C":                  "",
		"[":                      "",
	} {
		if got := canonType(in, imps, "app/ui"); got != want {
			t.Errorf("canonType(%q) = %q, want %q", in, got, want)
		}
	}
	if got := canonTypeExpr(&ast.Ellipsis{Elt: ast.NewIdent("int")}, nil, ""); got != "[]int" {
		t.Errorf("ellipsis: %q", got)
	}
	if got := canonTypeExpr(&ast.BasicLit{}, nil, ""); got != "" {
		t.Errorf("non-type: %q", got)
	}
	for in, want := range map[string][3]string{
		"string":         {"byte", "int", "rune"},
		"[]int":          {"int", "int", "int"},
		"*[4]string":     {"string", "int", "string"},
		"map[string]int": {"int", "string", "int"},
		"int":            {"", "int", ""},
		"[x":             {"", "int", ""},
		"map[x":          {"", "", ""},
		"{p}.T":          {"", "", ""},
	} {
		if typeElem(in) != want[0] || typeKey(in) != want[1] || typeRangeValue(in) != want[2] {
			t.Errorf("%q: elem=%q key=%q range=%q, want %v", in, typeElem(in), typeKey(in), typeRangeValue(in), want)
		}
	}
	if matchBracket("[[x]", 0) != -1 {
		t.Error("unbalanced brackets")
	}
	if jsName("class") != "class$" || jsName("x") != "x" {
		t.Error("jsName must escape reserved words")
	}
	if isJSIdent("") || isJSIdent("1a") || isJSIdent("a-b") || !isJSIdent("$a_1") {
		t.Error("isJSIdent mismatch")
	}
	if jsonKey("a-b") != `"a-b"` {
		t.Errorf("jsonKey: %s", jsonKey("a-b"))
	}
	if exprStringFallback(&ast.BasicLit{Value: "3"}) != "3" || exprStringFallback(ast.NewIdent("N")) != "" {
		t.Error("exprStringFallback mismatch")
	}
}

// Static types drive struct field mapping through embedded structs, locals, tuples and the
// project-wide fallback for values of unknown type.
func TestAudit3StaticTypeResolution(t *testing.T) {
	a3MustJS(t, "type Base struct {\n\tID int `json:\"id\"`\n}\n\ntype Row struct {\n\tBase\n\tLabel string `json:\"label\"`\n\tSub *Row `json:\"sub\"`\n}\n\nfunc Load() (Row, error) { return Row{}, nil }\n\n"+
		`func Demo(rows []Row, byID map[int]Row) lyn.Node {
	sel := lyn.State(Row{})
	first := rows[0]
	return <div>
		<p>{sel.ID} {sel.Sub.Label} {first.Label}</p>
		<button onClick={() => {
			r, err := Load()
			if err == nil {
				sel = r
			}
			for _, x := range rows {
				if x.ID == r.ID {
					sel = x
				}
			}
			for k, v := range byID {
				if k == v.ID {
					sel.Label = v.Label
				}
			}
			var other = byID[1]
			sel.Sub = &other
			class := "x"
			sel.Label = class
		}}>load</button>
	</div>
}
`, "__s.sel.id", "__s.sel.sub.label", "x.id", "v.label", "r.id", "let class$=\"x\"", "__s.sel.label=class$")

	// values of unknown type fall back to the project-wide JSON name when all structs agree
	ctx := newTestClientCtx(t)
	ms := ctx.Symbols.(*mockSymbols)
	ms.fields["Title"] = "title"
	js, err := ctx.EmitHandler(`(e) => { x := lookupAny(); x.Title = "a"; e.target.Title = "b" }`, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(js, `x.title="a"`) && !strings.Contains(js, `x.title = "a"`) {
		t.Errorf("expected fallback mapping:\n%s", js)
	}
	if strings.Contains(js, "e.target.title") {
		t.Errorf("DOM values must not be mapped:\n%s", js)
	}
	st := newProjectSymbolTable()
	st.addStructs(map[string]*StructInfo{
		"{a}.A": {Fields: map[string]*StructField{"Title": {Name: "Title", JSON: "title"}, "Same": {Name: "Same", JSON: "same"}}},
		"{a}.B": {Fields: map[string]*StructField{"Title": {Name: "Title", JSON: "Title"}, "Same": {Name: "Same", JSON: "same"}}},
	})
	if st.FallbackField("Title") != "" || st.FallbackField("Same") != "same" {
		t.Errorf("FallbackField must only map unambiguous names: %q %q", st.FallbackField("Title"), st.FallbackField("Same"))
	}
}

func TestAudit3RecoverEntryPoints(t *testing.T) {
	t.Cleanup(func() { panicHook = nil })
	panicHook = func(stage string) { panic("injected " + stage) }
	u, err := ParseUnit("p.lyng", "p", "package p\n")
	if err == nil || u == nil || len(u.Errors) != 1 || !strings.Contains(err.Error(), "internal compiler error: injected parse") {
		t.Errorf("ParseUnit must recover: %v", err)
	}
	if _, err := CompileSingleFile("p.lyng", "p", "package p\n"); err == nil {
		t.Error("CompileSingleFile must report the recovered panic")
	}
	res, err := CompileProject(t.TempDir(), false)
	if err == nil || res == nil || len(res.Errors) != 1 || !strings.Contains(err.Error(), "injected project") {
		t.Errorf("CompileProject must recover: %v", err)
	}
	panicHook = nil
	// CompileUnit recovers into an existing result too
	unit, err := ParseUnit("p.lyng", "p", "package p\n")
	if err != nil {
		t.Fatal(err)
	}
	unit.Extracted = nil
	cf, err := CompileUnit(unit, nil, nil)
	if err == nil || cf == nil || cf.GoCode != "" {
		t.Errorf("expected recovered panic with empty Go code, got %v", err)
	}
}

func TestAudit3SmallHelpers(t *testing.T) {
	ctx := newTestClientCtx(t)
	ctx.Symbols = nil
	ctx.Unit.Structs = map[string]*StructInfo{
		"{demo}.A": {Fields: map[string]*StructField{"Title": {Name: "Title", JSON: "title"}, "Mixed": {Name: "Mixed", JSON: "m1"}, "Emb": {Name: "Emb", Embedded: true, JSON: "Emb"}}},
		"{demo}.B": {Fields: map[string]*StructField{"Title": {Name: "Title", JSON: "title"}, "Mixed": {Name: "Mixed", JSON: "m2"}}},
	}
	if ctx.fallbackField("Title") != "title" || ctx.fallbackField("Mixed") != "" || ctx.fallbackField("Emb") != "" {
		t.Error("single-file fallbackField mismatch")
	}
	saved := ctx.Unit
	ctx.Unit = nil
	if ctx.fallbackField("Title") != "" || ctx.canonHere("int") != "int" {
		t.Error("fallbackField/canonHere without unit")
	}
	ctx.Unit = saved

	call := &cCall{Callee: &cMember{Obj: &cIdent{Name: "strconv"}, Prop: "Atoi"}}
	if ctx.tupleType(call, 0) != "int" || ctx.tupleType(call, 1) != "error" || ctx.tupleType(&cIndex{}, 1) != "bool" || ctx.tupleType(&cIndex{}, 0) != "" || ctx.tupleType(&cLit{}, 0) != "" {
		t.Error("tupleType mismatch")
	}
	if ctx.tupleType(&cCall{Callee: &cIdent{Name: "ServerFetch"}}, 1) != "error" {
		t.Error("tupleType for user function")
	}
	if cRootName(&cIndex{Obj: &cMember{Obj: &cIdent{Name: "a"}}}) != "a" || cRootName(&cLit{}) != "" {
		t.Error("cRootName mismatch")
	}
	if len(copySet(map[string]bool{"a": true})) != 1 {
		t.Error("copySet")
	}
	if jsonKey("a\"b\\\n\u2028") != `"a\"b\\\u000a`+"\\u2028\"" {
		t.Errorf("jsonKey escaping: %s", jsonKey("a\"b\\\n\u2028"))
	}
	fresh := &ClientCompileContext{localVars: map[string]bool{}}
	fresh.declare("x", "int")
	if fresh.localTypes["x"] != "int" || !fresh.blockDecl["x"] {
		t.Error("declare must initialise its maps")
	}

	// browserUseError: plain errors get the definition site, CompileErrors keep theirs
	u := &SourceUnit{File: "d.lyng", Original: "package d\nfunc X() {}\n"}
	if e := browserUseError(errors.New("boom"), nil, u, 10, "why"); !strings.Contains(e.Error(), "d.lyng:2") || !strings.Contains(e.Error(), "why: boom") {
		t.Errorf("unexpected browserUseError: %v", e)
	}
	ce := NewError("c.lyng", "x", 0, "inner")
	if e := browserUseError(ce, u, u, 0, "why"); !strings.Contains(e.Error(), "c.lyng") || !strings.Contains(e.Error(), "why: inner") || ce.Message != "inner" {
		t.Errorf("unexpected wrapped CompileError: %v", e)
	}
}

func TestAudit3DeriveEdgeCases(t *testing.T) {
	// statements the browser can't run, inside a derived computation, are reported at the statement
	a3MustErr(t, `func Demo() lyn.Node {
	n := lyn.State(1)
	x := 0
	if n > 1 {
		go func() {}()
		x = 1
	}
	return <p>{x}</p>
}
`, "computes a value from state for the browser")

	// tuple / inc-dec / var forms, labelled side effects and closures in derived code
	a3MustJS(t, `func Pair(n int) (int, int) { return n, n }

func Demo(xs []int) lyn.Node {
	n := lyn.State(1)
	total := 0
	count := 0
	var last int
	a, b := n, n+1
	other := 0
	for _, x := range xs {
		if x > n {
			total += x
			count++
			last = x
			other = x
			continue
		}
		a, b = b, a
	}
	keep := map[int]bool{}
	if n > 0 {
		keep[n] = true
	} else {
		delete(keep, 0)
	}
	_ = other
	return <p>{total}/{count}/{last}/{a}/{b}/{len(keep)}</p>
}
`, "count++", "last=x", "[a,b]=[b,a]", "continue;", "keep[__s.n]=true")

	// lyn.* collection helpers and methods are typed
	a3MustJS(t, "type T struct {\n\tN int `json:\"n\"`\n}\n\n"+`func Demo(ts []T, m map[string]T) lyn.Node {
	q := lyn.State(0)
	f := lyn.Filter(ts, func(t T) bool { return t.N > q })
	one := lyn.FindOr(ts, func(t T) bool { return t.N == q }, T{})
	v := lyn.If(q > 0, one, T{})
	ns := lyn.MapSlice(ts, func(t T) int { return t.N + q })
	ks := lyn.Keys(m)
	vs := lyn.Values(m)
	c := slices.Clone(f)
	sq := func(x int) int { return x * x }(q)
	return <p>{len(f)}{one.N}{v.N}{len(ns)}{len(ks)}{vs[0].N}{c[0].N}{sq}</p>
}
`, "one.n", "v.n", "c[0].n", `??({"n":0})`)
}

func TestAudit3CaptureDetection(t *testing.T) {
	loop := map[string]bool{"u": true}
	for src, want := range map[string]string{
		"() => { var u = 1; f(u) }":         "",
		"() => { var w = u; f(w) }":         "u",
		"() => { a, u := 1, 2; f(a, u) }":   "",
		"() => { a, b := u, 2; f(a, b) }":   "u",
		"() => { a, b = 1, 2; f(a, b, u) }": "u",
		"() => { a, b = u, 2 }":             "u",
		"(((":                               "",
	} {
		if got := findCapturedLoopVar(src, loop); got != want {
			t.Errorf("findCapturedLoopVar(%q) = %q, want %q", src, got, want)
		}
	}

	// nested static maps and attributes are inspected for captures
	a3MustJS(t, `func Demo(groups [][]string) lyn.Node {
	sel := lyn.State("")
	return <div>{lyn.Map(groups, func(g []string) lyn.Node {
		return <section title={lyn.Str(len(g))}>{lyn.Map(g, func(x string) lyn.Node {
			return <b><i onClick={() => sel = x}>{x}</i></b>
		})}</section>
	})}</div>
}
`, "blocks:", "__p.groups")
	a3MustJS(t, `func Demo(groups [][]string) lyn.Node {
	sel := lyn.State("")
	return <div>{lyn.Map(groups, func(g []string) lyn.Node {
		return <section>{len(g) > 0 ? <p class={sel == g[0] ? "on" : ""}>x</p> : nil}</section>
	})}</div>
}
`, "blocks:")
	// handler props forwarded unchanged are not captures; static maps without captures stay static
	js := a3MustJS(t, `func Btn(onClick lyn.Handler, label string) lyn.Node { return <button onClick={onClick}>{label}</button> }

func Demo(items []string, onPick lyn.Handler) lyn.Node {
	n := lyn.State(0)
	return <div>{lyn.Map(items, func(it string) lyn.Node {
		return <span><Btn onClick={onPick} label={it} />{n}</span>
	})}<button onClick={() => n++}>+</button></div>
}
`)
	if strings.Contains(js, "blocks:") {
		t.Errorf("static map without captures must stay static:\n%s", js)
	}
	e := &goFileEmitter{}
	if e.jsxCapturesLoopVar(nil, loop, &compEmitState{}, 0) {
		t.Error("nil tree")
	}
}

func TestAudit3DirectComponentCall(t *testing.T) {
	u, err := ParseUnit("d.lyng", "demo", "package demo\nimport \"github.com/lyn-framework/lyn-go/lyn\"\nfunc Card() lyn.Node { return <div/> }\n")
	if err != nil {
		t.Fatal(err)
	}
	e := &goFileEmitter{unit: u, symbols: &mockSymbols{comps: map[string]*ComponentInfo{"ui.Badge": {Name: "Badge", FQN: "app/ui.Badge"}}}}
	for in, want := range map[string]string{
		"Card()":         `Card__lyn(__lyn.Child("demo.Card"))`,
		"ui.Badge(1, 2)": `ui.Badge__lyn(__lyn.Child("app/ui.Badge"), 1, 2)`,
		"Other(1)":       "Other(1)",
		"x":              "x",
		"f()()":          "f()()",
		"a.b.C()":        "a.b.C()",
		"Card(xs...)":    "Card(xs...)",
		"(((":            "(((",
	} {
		if got := e.directComponentCall(in, in); got != want {
			t.Errorf("directComponentCall(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestAudit3NodeMarkers(t *testing.T) {
	nodes := []cNode{&cIdent{}, &cLit{}, &cMember{}, &cIndex{}, &cCall{}, &cUnary{}, &cBinary{}, &cTernary{}, &cAssign{}, &cIncDec{},
		&cFunc{}, &cArrayLit{}, &cObjectLit{}, &cJSXRef{}, &cReturn{}, &cIf{}, &cFor{}, &cForRange{}, &cDebugger{}, &cMultiAssign{},
		&cVarDecl{}, &cBranch{}, &cSwitch{}}
	for _, n := range nodes {
		n.cnode()
		_ = nodeOffset(n)
		_ = cNodeChildren(n)
	}
}
