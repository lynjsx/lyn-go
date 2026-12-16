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
`, `__s.n=__pe.go.add(__s.n,2)`)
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
`, `let h=1;h=__pe.go.add(h,1);__s.n=h;`)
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
		`__s.n%=7`,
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
