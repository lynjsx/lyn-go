package compiler

import (
	"os/exec"
	"strings"
	"testing"

	lynrt "github.com/lynjsx/lyn-go/src/runtime"
)

// runCompiledJS executes compiled component JS with the browser runtime and its Go helper prelude
// in node, followed by assertions; it skips when node is not installed.
func runCompiledJS(t *testing.T, js, assertions string) {
	t.Helper()
	nodeBin, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	core, _ := lynrt.Part("lyn")
	script := "globalThis.window = globalThis;\nglobalThis.document = { readyState: 'loading', addEventListener() {}, querySelectorAll: () => [] };\n" +
		core + "\n" + lynrt.InlinePrelude(js) + "\n" + js + "\n" +
		"const eq = (a, b, what) => { if (JSON.stringify(a) !== JSON.stringify(b)) throw new Error(what + ': got ' + JSON.stringify(a) + ', want ' + JSON.stringify(b)); };\n" +
		assertions + "\nconsole.log('JS_OK');\n"
	out, err := exec.Command(nodeBin, "-e", script).CombinedOutput()
	if err != nil || !strings.Contains(string(out), "JS_OK") {
		t.Fatalf("node: %v\n%s\n--- JS ---\n%s", err, out, js)
	}
}

// A variadic server function called from browser code receives its variadic arguments as one
// array, which the generated Go wrapper decodes into a slice and spreads into the call.
func TestVariadicServerFunctionCalls(t *testing.T) {
	js, cf, err := a3Compile(t, `func Sum(ctx context.Context, label string, xs ...int) (string, error) {
	total := 0
	for _, x := range xs {
		total += x
	}
	return label + lyn.Str(total), nil
}

func Join(xs ...string) string {
	out := ""
	for _, x := range xs {
		out += x
	}
	return out
}

func Demo(nums []int) lyn.Node {
	msg := lyn.State("")
	return <div>
		<p>{Join("a", "b")}</p>
		<button onClick={() => {
			r, err := Sum("t", 1, 2, 3)
			r2, _ := Sum("u", nums...)
			r3, _ := Sum("v")
			_ = err
			msg = r + r2 + r3 + Join("x", "y")
		}}>{msg}</button>
	</div>
}
`)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	for _, want := range []string{
		`callServer("demo.Sum",["t",[1,2,3]])`,  // trailing arguments packed into one array
		`callServer("demo.Sum",["u",__p.nums])`, // xs... passes the slice itself
		`callServer("demo.Sum",["v",[]])`,       // no variadic arguments
		`callServer("demo.Join",[["x","y"]])`,
	} {
		if !strings.Contains(js, want) {
			t.Errorf("expected JS to contain %s:\n%s", want, js)
		}
	}
	for _, want := range []string{
		"var arg0 []string",
		`if _, ok := named["xs"]; ok || (named == nil && len(pos) > 0) {`,
		"return Join(arg0...), nil",
		"var arg1 []int",
		`if _, ok := named["xs"]; ok || (named == nil && len(pos) > 1) {`,
		"return Sum(ctx, arg0, arg1...)",
		`{Name: "xs", Type: "...int"}`,
	} {
		if !strings.Contains(cf.GoCode, want) {
			t.Errorf("expected Go code to contain %q:\n%s", want, cf.GoCode)
		}
	}
}

// A variadic helper compiled to browser JS takes its variadic parameter as one array, both from
// reactive markup and from other compiled helpers spreading a slice.
func TestVariadicBrowserHelpers(t *testing.T) {
	js, _, err := a3Compile(t, `func Join(sep string, xs ...string) string {
	out := ""
	for i, x := range xs {
		if i > 0 {
			out += sep
		}
		out += x
	}
	return out
}

func Wrap(xs ...string) string { return "[" + Join(",", xs...) + "]" }

func Demo() lyn.Node {
	msg := lyn.State("a")
	return <div><p>{Join("-", msg, "b")}</p><p>{Wrap(msg, msg)}</p><p>{Join("+")}</p>
		<button onClick={() => msg = msg + "!"}>x</button></div>
}
`)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	for _, want := range []string{`__pe.fn.demo_Join("-",[__s.msg,"b"])`, `__pe.fn.demo_Wrap([__s.msg,__s.msg])`, `__pe.fn.demo_Join(",",xs)`} {
		if !strings.Contains(js, want) {
			t.Errorf("expected JS to contain %s:\n%s", want, js)
		}
	}
	runCompiledJS(t, js, `
eq(__pe.fn.demo_Join("-", ["a", "b", "c"]), "a-b-c", "Join");
eq(__pe.fn.demo_Wrap(["x", "y"]), "[x,y]", "Wrap spreads its slice");
eq(__pe.fn.demo_Join("-", []), "", "no values");`)
}

// Reassigning a local handler is a compile error unless it is an unconditional top-level
// replacement, which matches Go (the markup reads the last value).
func TestLocalHandlerReassignment(t *testing.T) {
	const want = `local handler "h" can't be reassigned`
	a3MustErr(t, `func Demo() lyn.Node {
	n := lyn.State(0)
	h := func() { n = n + 1 }
	if n > 10 {
		h = func() { n = 0 }
	}
	return <button onClick={h}>{n}</button>
}
`, want, "Choose inside one handler instead")
	// the report's example: choosing between two handlers under a state condition
	a3MustErr(t, `func Demo() lyn.Node {
	n := lyn.State(0)
	h := func() {}
	g := func() { n++ }
	if n > 10 {
		h = g
	}
	return <button onClick={() => h()}>{n}</button>
}
`, want)
	// assigned inside another local handler's body
	a3MustErr(t, `func Demo() lyn.Node {
	n := lyn.State(0)
	h := func() { n = n + 1 }
	g := func() { h = func() { n = 0 } }
	return <div><button onClick={h}>{n}</button><button onClick={g}>reset</button></div>
}
`, want)
	// assigned from an event handler in markup
	a3MustErr(t, `func Demo() lyn.Node {
	n := lyn.State(0)
	h := func() { n = n + 1 }
	g := func() { n = 0 }
	return <div><button onClick={h}>{n}</button><button onClick={() => { h = g }}>swap</button></div>
}
`, want)
	// a top-level replacement with a new func literal: the last one wins, as in Go
	a3MustJS(t, `func Demo() lyn.Node {
	n := lyn.State(0)
	h := func() { n = n + 1 }
	h = func() { n = n + 2 }
	return <button onClick={h}>{n}</button>
}
`, `__s.n=__pe.go.i64("+",__s.n,2)`)
	// a shadowing h in an inner scope is a different variable
	a3MustJS(t, `func Demo(items []string) lyn.Node {
	n := lyn.State(0)
	h := func() { n = n + 1 }
	for i := range items {
		h := i
		h = h + 1
		_ = h
	}
	return <button onClick={() => { h := 1; h = h + 1; n = h }}>{n}<span onClick={h}>+</span></button>
}
`, `let h=1;h=__pe.go.i64("+",h,1);__s.n=h;`)
}

// Go's bitwise operators compile to __pe.go.bit with Go's precedence and the operand's integer type.
func TestBitwiseOperators(t *testing.T) {
	js := a3MustJS(t, `func Demo() lyn.Node {
	n := lyn.State(0)
	return <button onClick={() => {
		a := n & 1
		b := n | 4 ^ 2
		c := n << 3 >> 1
		d := n &^ 2
		e := ^n
		even := n & 1 == 0
		f := 6 & 3
		n |= 8
		n &= 0xFF
		n ^= 1
		n <<= 2
		n >>= 1
		n &^= 4
		n %= 7
		var m uint8 = 200
		m <<= 1
		if even {
			n = a + b + c + d + e + f + int(m)
		}
	}}>{n}</button>
}
`,
		`let a=__pe.go.bit("&",__s.n,1,"int")`,
		`__pe.go.bit("^",__pe.go.bit("|",__s.n,4,"int"),2,"int")`, // | and ^ share +'s precedence, left to right
		`__pe.go.bit(">>",__pe.go.bit("<<",__s.n,3,"int"),1,"int")`,
		`__pe.go.bit("&^",__s.n,2,"int")`,
		`__pe.go.bit("~",__s.n,0,"int")`,
		`__pe.go.eq(__pe.go.bit("&",__s.n,1,"int"),0)`, // & binds tighter than ==
		`__s.n=__pe.go.bit("|",__s.n,8,"int")`,
		`__s.n=__pe.go.bit("&",__s.n,0xFF,"int")`,
		`__s.n=__pe.go.bit("^",__s.n,1,"int")`,
		`__s.n=__pe.go.bit("<<",__s.n,2,"int")`,
		`__s.n=__pe.go.bit(">>",__s.n,1,"int")`,
		`__s.n=__pe.go.bit("&^",__s.n,4,"int")`,
		`__s.n=__pe.go.i64("%",__s.n,7)`,
		`let f=__pe.go.bit("&",6,3,"int")`, // untyped constants work in int
		`m=__pe.go.bit("<<",m,1,"uint8")`,
	)
	_ = js

	// Compiled helpers run with Go's widths in the browser.
	js = a3MustJS(t, `func Mask(x int) int { return (x<<4 | 0xF) &^ 0x3 }

func Flip(b uint8) uint8 { return ^b }

func Big(x int64) int64 { return x << 62 }

func Demo() lyn.Node {
	n := lyn.State(1)
	return <p onClick={() => n = n + 1}>{Mask(n)} {Flip(uint8(n))} {Big(int64(n))}</p>
}
`)
	runCompiledJS(t, js, `
eq(__pe.fn.demo_Mask(1), 28, "Mask");
eq(__pe.fn.demo_Flip(0), 255, "Flip");
eq(__pe.fn.demo_Big(1), "4611686018427387904", "Big");`)
}

// Page parameters come from URL path segments, so only types the page wiring can parse are allowed;
// anything else used to generate app wiring that did not compile while `lyn check` passed.
func TestPageParamTypeRejected(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "go.mod", "module shop\n\ngo 1.24\n")
	writeFile(t, dir, "ui/pages/item.lyng", `package pages

import "github.com/lynjsx/lyn-go/lyn"

func Item(id int, slug string, ids []int) lyn.Node {
	return <p>{id} {slug} {len(ids)}</p>
}
`)
	_, err := CompileProject(dir, true)
	if err == nil || !strings.Contains(err.Error(), `page Item: parameter "ids" has type []int, but page parameters come from the URL path`) {
		t.Fatalf("expected a page parameter type error, got %v", err)
	}
	if strings.Contains(err.Error(), `"id"`) || strings.Contains(err.Error(), `"slug"`) {
		t.Errorf("int and string page parameters are supported: %v", err)
	}
}

// Go's int and uint are 64-bit: browser code keeps values beyond ±2^53 exact (as decimal strings),
// as it already did for int64/uint64.
func TestPlainIntIs64BitInBrowser(t *testing.T) {
	js := a3MustJS(t, `func Next(id int) int { return id + 1 }

func Neg(id int) int { return -id }

func Big(on bool) int {
	if on {
		return 9007199254740993
	}
	return 0
}

func MaxU(on bool) uint64 {
	if on {
		return 0xFFFFFFFFFFFFFFFF
	}
	return 0
}

func Less(a, b int) bool { return a < b }

func Conv(v int64) int { return int(v) }

func Half(v uint) uint { return v / 2 }

func Demo() lyn.Node {
	id := lyn.State(1)
	return <p onClick={() => id = Next(id)}>{Next(id)} {Neg(id)} {Big(id > 0)} {MaxU(id > 0)} {Less(id, 2)} {Conv(int64(id))} {Half(uint(id))}</p>
}
`, `__pe.go.i64("+",id,1)`, `__pe.go.i64("-",0,id)`, `"9007199254740993"`, `"18446744073709551615"`, `__pe.go.i64("/u",v,2)`)
	runCompiledJS(t, js, `
const f = __pe.fn;
eq(f.demo_Next(1), 2, "small values stay numbers");
eq(f.demo_Next("9007199254740993"), "9007199254740994", "Next beyond 2^53");
eq(f.demo_Next(9007199254740991), "9007199254740992", "crossing 2^53");
eq(f.demo_Neg("9007199254740993"), "-9007199254740993", "unary minus");
eq(f.demo_Big(true), "9007199254740993", "big literal");
eq(f.demo_MaxU(true), "18446744073709551615", "uint64 literal");
eq(f.demo_Less("9007199254740993", "9007199254740994"), true, "ordering");
eq(f.demo_Conv("9007199254740993"), "9007199254740993", "int(int64) keeps the value");
eq(f.demo_Half("18446744073709551615"), "9223372036854775807", "unsigned division");`)
}

// F2-48: `rows := lyn.Map(...)` used once as `{rows}` compiles exactly like the inline form;
// when moving it could change what Go computes, the old diagnostic stays.
func TestMapLocalInlinedIntoMarkup(t *testing.T) {
	const head = "type Todo struct {\n\tID    int    `json:\"id\"`\n\tTitle string `json:\"title\"`\n}\n\n"
	inline, _, err := a3Compile(t, head+`func Demo(todos []Todo) lyn.Node {
	picked := lyn.State(0)
	return <div><p>{picked}</p><ul>{lyn.MapIndexed(todos, func(i int, t Todo) lyn.Node {
		return <li onClick={() => picked = t.ID}>{i}: {t.Title}</li>
	})}</ul></div>
}
`)
	if err != nil {
		t.Fatal(err)
	}
	local, cf, err := a3Compile(t, head+`func Demo(todos []Todo) lyn.Node {
	picked := lyn.State(0)
	count := len(todos)
	rows := lyn.MapIndexed(todos, func(i int, t Todo) lyn.Node {
		return <li onClick={() => picked = t.ID}>{i}: {t.Title}</li>
	})
	h := func() { picked = count }
	total := len(todos) + cap(todos) // reading the slice afterwards is fine
	return <div><p>{picked}</p><ul>{rows}</ul><b onClick={h}>{count}{total}</b></div>
}
`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(inline, "blocks:") || !strings.Contains(local, strings.Split(strings.Split(inline, "blocks:")[1], "}});")[0]) {
		t.Errorf("expected the local to compile like the inline lyn.MapIndexed:\ninline: %s\nlocal:  %s", inline, local)
	}
	if strings.Contains(cf.GoCode, "rows :=") {
		t.Errorf("the inlined declaration must not be emitted:\n%s", cf.GoCode)
	}

	const want = `captures loop variable "t"`
	for name, body := range map[string]string{
		"used twice": `	rows := lyn.Map(todos, func(t Todo) lyn.Node { return <li onClick={() => picked = t.ID}>{t.Title}</li> })
	return <div><ul>{rows}</ul><ol>{rows}</ol></div>`,
		"used in Go code": `	rows := lyn.Map(todos, func(t Todo) lyn.Node { return <li onClick={() => picked = t.ID}>{t.Title}</li> })
	all := []lyn.Node{rows}
	return <div>{all[0]}</div>`,
		"not a whole child": `	rows := lyn.Map(todos, func(t Todo) lyn.Node { return <li onClick={() => picked = t.ID}>{t.Title}</li> })
	return <ul>{lyn.If(picked > 0, rows, nil)}</ul>`,
		"slice reassigned later": `	rows := lyn.Map(todos, func(t Todo) lyn.Node { return <li onClick={() => picked = t.ID}>{t.Title}</li> })
	todos = append(todos, Todo{})
	return <ul>{rows}</ul>`,
		"slice changed in place": `	rows := lyn.Map(todos, func(t Todo) lyn.Node { return <li onClick={() => picked = t.ID}>{t.Title}</li> })
	slices.Reverse(todos)
	return <ul>{rows}</ul>`,
		"element changed": `	rows := lyn.Map(todos, func(t Todo) lyn.Node { return <li onClick={() => picked = t.ID}>{t.Title}</li> })
	todos[0].Title = "x"
	return <ul>{rows}</ul>`,
		"element incremented": `	rows := lyn.Map(todos, func(t Todo) lyn.Node { return <li onClick={() => picked = t.ID}>{t.Title}</li> })
	todos[0].ID++
	return <ul>{rows}</ul>`,
		"changed through a pointer": `	tp := &todos
	rows := lyn.Map(*tp, func(t Todo) lyn.Node { return <li onClick={() => picked = t.ID}>{t.Title}</li> })
	(*tp)[0].Title = "x"
	return <ul>{rows}</ul>`,
		"address taken": `	rows := lyn.Map(todos, func(t Todo) lyn.Node { return <li onClick={() => picked = t.ID}>{t.Title}</li> })
	p := &todos
	_ = p
	return <ul>{rows}</ul>`,
		"method call": `	rows := lyn.Map(todos, func(t Todo) lyn.Node { return <li onClick={() => picked = t.ID}>{t.Title}</li> })
	for i := range todos {
		_ = i
	}
	todos.Sort()
	return <ul>{rows}</ul>`,
	} {
		src := head + "type Todos []Todo\n\nfunc (Todos) Sort() {}\n\nfunc Demo(todos Todos) lyn.Node {\n\tpicked := lyn.State(0)\n" + body + "\n}\n"
		_, _, err := a3Compile(t, src)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: expected %q, got %v", name, want, err)
		}
	}
}

// Sized integer types (int32, uint8, ...) can't exceed 2^53, so they keep plain JS numbers, wrapped to their
// width as in Go (DC-07).
func TestSizedIntsStayNumbers(t *testing.T) {
	a3MustJS(t, a3Handler(`var a int32 = 7
		a /= 2
		b := a / 2
		a++
		n = int(a + b)`), `a=__pe.go.conv(__pe.go.idiv(a,2),"int32")`, `let b=__pe.go.conv(__pe.go.idiv(a,2),"int32")`,
		`a=__pe.go.conv(a+1,"int32")`, `__s.n=__pe.go.intval(__pe.go.conv((a+b),"int32"))`)
}
