package compiler

import (
	"fmt"
	"strings"
	"testing"
)

// Conditions in a component's body (see flow.go and derive.go). What the components do in the browser is tested by
// TestReactiveIf in src/runtime; here is what the compiler says and generates.

// ifBody is a component with the state n and a handler, and body.
func ifBody(body string) string {
	return "func Load(n int) string { return \"\" }\n\nfunc Demo(admin bool, sec string) lyn.Node {\n\tn := lyn.State(0)\n" + body + "\n}\n"
}

func TestConditionErrors(t *testing.T) {
	end := "\treturn <p onClick={() => n++}>{n}</p>"
	for name, c := range map[string]struct{ body, want string }{ // the error is at the line with //!
		"read before an assignment": {"\ta := \"x\"\n\tlabel := a + lyn.Str(n) //!\n\ta = \"y\"\n\treturn <p>{label}{a}</p>",
			`"a" is read here and assigned again later, but the browser, which runs this when state changes, only has its last value`},
		"markup read before an assignment": {"\ta := \"x\"\n\tvar el lyn.Node = <b>{n > 0 ? a : \"\"}</b> //!\n\ta = \"y\"\n\treturn <p>{el}{a}</p>",
			`this markup reads "a", which is assigned again later`},
		"server code after a return": {"\tif n > 0 {\n\t\treturn <p>{n}</p>\n\t}\n\tx := slices.Max([]int{1}) //!\n\treturn <p onClick={() => n++}>{x}</p>",
			`"x" is computed after a return that depends on state, so the browser has to compute it, and it can't`},
		"state after a return": {"\tif n > 0 {\n\t\treturn <p>{n}</p>\n\t}\n\tm := lyn.State(0) //!\n\treturn <p onClick={() => n++}>{m}</p>",
			"lyn.State() is after a return of component <Demo>"},
		"type switch": {"\tvar v any = 1\n\tswitch v.(type) { //!\n\tcase int:\n\t\tif n > 0 {\n\t\t\treturn <p>a</p>\n\t\t}\n\t}\n" + end,
			"a type switch can't run in the browser"},
		"fallthrough": {"\tl := \"\"\n\tswitch n {\n\tcase 1:\n\t\tl = \"a\"\n\t\tfallthrough //!\n\tcase 2:\n\t\tl += \"b\"\n\t}\n\treturn <p>{l}</p>",
			"fallthrough has no browser version"},
		"label": {"\tt := 0\nouter: //!\n\tfor i := 0; i < n; i++ {\n\t\tfor j := 0; j < 3; j++ {\n\t\t\tif j == 1 {\n\t\t\t\tcontinue outer\n\t\t\t}\n\t\t\tt++\n\t\t}\n\t}\n\treturn <p>{t}</p>",
			"a labeled statement can't run in the browser"},
		"select": {"\tch := make(chan int, 1)\n\tl := \"\"\n\tselect { //!\n\tcase <-ch:\n\t\tl = lyn.Str(n)\n\tdefault:\n\t}\n\treturn <p>{l}</p>",
			"a select can't run in the browser"},
		"range over an earlier variable": {"\tt := 0\n\tvar i int\n\tfor i = range []int{1} { //!\n\t\tt += n\n\t}\n\treturn <p>{t}{i}</p>",
			"a range over variables declared before the loop can't run in the browser"},
		"pointer": {"\tx := 1\n\tp := &x\n\tif n > 0 {\n\t\t*p = 2 //!\n\t}\n\treturn <p>{x}</p>",
			`this changes "x" through a function or a pointer`},
		"closure": {"\tl := \"a\"\n\tset := func() { l = lyn.Str(n) }\n\tset() //!\n\treturn <p>{l}</p>",
			`this changes "l" through a function or a pointer`},
		"a condition that reads a changed, redeclared name": {"\trole := \"\"\n\tif admin {\n\t\trole = sec\n\t\tif role := sec + \"!\"; role != \"!\" {\n\t\t\tif n > 0 {\n\t\t\t\treturn nil\n\t\t\t}\n\t\t}\n\t}\n\tif role == \"admin\" { //!\n\t\treturn <b>{n}</b>\n\t}\n" + end,
			`this condition reads "role", which a statement before it changes and also declares again`},
		"page head in a loop": {"\tfor i := 0; i < 2; i++ {\n\t\tlyn.PageHead(\"<meta name=x content=\" + lyn.Str(n+i) + \">\") //!\n\t}\n" + end,
			"lyn.PageHead() in a loop can't run in the browser"},
	} {
		src := ifBody(c.body)
		line := 0
		for i, l := range strings.Split(a3Header+src, "\n") {
			if strings.Contains(l, "//!") {
				line = i + 1
			}
		}
		_, _, err := a3Compile(t, src)
		if err == nil {
			t.Errorf("%s: no error", name)
		} else if at := fmt.Sprintf("a3.lyng:%d:", line); !strings.Contains(err.Error(), at) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: want %q at %s, got %v", name, c.want, at, err)
		}
	}
}

// A component with many conditions compiles, and one whose conditions get out of hand is an error, not a compiler that
// never ends.
func TestManyConditions(t *testing.T) {
	params, plain, crossed := "", "\tv := \"\"\n", "\tv, ok := \"\", false\n"
	for i := 0; i < 60; i++ {
		params += fmt.Sprintf(", p%d bool, q%d bool", i, i)
		plain += fmt.Sprintf("\tif p%d && n > %d {\n\t\tv += sec\n\t}\n", i, i)
		crossed += fmt.Sprintf("\tif p%d {\n\t\tok = ok || n > 0 && q%d\n\t}\n", i, 59-i)
	}
	comp := func(body string) string {
		return "func Demo(sec string" + params + ") lyn.Node {\n\tn := lyn.State(0)\n" + body + "\treturn <p onClick={() => n++}>{v}</p>\n}\n"
	}
	if _, _, err := a3Compile(t, comp(plain)); err != nil {
		t.Error(err)
	}
	a3MustErr(t, comp(crossed+"\tif ok {\n\t\tv = sec\n\t}\n"), "a3.lyng:14:", "component <Demo> has too many conditions that depend on each other")
}

// What the browser never computes isn't checked.
func TestConditionsThatStayOnTheServer(t *testing.T) {
	for name, body := range map[string]string{
		"read before an assignment":                           "\ta := \"x\"\n\tb := a\n\ta = \"y\"\n\treturn <p>{n}{a}{b}</p>",
		"server code after a return the browser doesn't read": "\tif n > 0 {\n\t\treturn <p>{n}</p>\n\t}\n\tx := slices.Max([]int{1})\n\t_ = strconv.Itoa(x)\n\treturn <p onClick={() => n++}>b</p>",
		"type switch":    "\tvar v any = 1\n\tl := \"\"\n\tswitch v.(type) {\n\tcase int:\n\t\tl = \"i\"\n\t}\n\treturn <p onClick={() => n++}>{l}{n}</p>",
		"server returns": "\tif slices.Max([]int{1}) == 2 {\n\t\treturn nil\n\t}\n\treturn <p onClick={() => n++}>{n}</p>",
		"range over an earlier variable only the loop reads": "\tt := 0\n\tvar i int\n\tfor i = range []int{1, 2} {\n\t\tt += n + i\n\t}\n\treturn <p>{t}</p>",
		"a shadowed name": "\tl := \"a\"\n\tif n > 0 {\n\t\tl := \"b\"\n\t\t_ = l\n\t}\n\treturn <p>{l}</p>",
		"local function":  "\tshow := func() bool { return n > 0 }\n\tif show() {\n\t\treturn <p>a</p>\n\t}\n\treturn <p onClick={() => n++}>b</p>",
	} {
		if _, _, err := a3Compile(t, ifBody(body)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A component without state stays plain HTML, however many returns it has.
func TestConditionsOnPropsAreStatic(t *testing.T) {
	js, cf, err := a3Compile(t, `func Demo(admin bool, sec string) lyn.Node {
	label := "a"
	if admin {
		label = sec
	}
	if sec == "" {
		return nil
	}
	if admin {
		return <b>{label}</b>
	}
	return <i>{label}</i>
}
`)
	if err != nil {
		t.Fatal(err)
	}
	if js != "" || strings.Contains(cf.GoCode, "BeginIsland") || strings.Contains(cf.GoCode, "__lyn.Cond(") {
		t.Errorf("a component without state has browser code:\n%s\n%s", js, cf.GoCode)
	}
}

// Each return is an island: the server's choice runs the bindings of its own markup.
func TestEveryReturnIsAnIsland(t *testing.T) {
	_, cf, err := a3Compile(t, ifBody("\tif admin {\n\t\treturn <b onClick={() => n += 10}>{n}</b>\n\t}\n\tif sec == \"\" {\n\t\treturn nil\n\t}\n\treturn <i onClick={() => n++}>{n}</i>"))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(cf.GoCode, "__lyn.FinishIsland("); got != 3 {
		t.Errorf("%d of 3 returns finish the island:\n%s", got, cf.GoCode)
	}
}

func TestFormulas(t *testing.T) {
	fs := newFormulas()
	a, b := fs.newAtom(atom{Go: "a"}), fs.newAtom(atom{Go: "b"})
	open := fs.newAtom(atom{Go: "open", Browser: true})
	risky := fs.newAtom(atom{Go: "is(1)", Not: "isNot(1)"})
	for _, c := range []struct {
		f    *formula
		want string
	}{
		{fs.or(a, fs.not(a)), "true"},
		{fs.and(a, fs.not(a)), "false"},
		{fs.and(a, b), "a && b"},
		{fs.not(fs.or(a, b)), "!a && !b"},
		{fs.and(open, a), "a"}, // whatever open is
		{fs.or(open, a), "true"},
		{fs.and(fs.not(fs.and(open, fs.not(a))), open), "a"}, // past `if open && !a { return }`, in `if open`
		{fs.and(open, fs.not(open)), "false"},
		{fs.not(risky), "isNot(1)"}, // neither when it panicked
		{fs.or(fs.and(risky, a), fs.and(fs.not(risky), b)), "a && (b || is(1)) || !a && b && isNot(1)"},
	} {
		if got := fs.goExpr(c.f); got != c.want {
			t.Errorf("got %q, want %q", got, c.want)
		}
	}
	if fs.given(fs.or(a, b), a) != fTrue || fs.given(a, fs.not(a)) != fFalse || fs.given(a, b) != a {
		t.Error("given")
	}
}

func TestComputeConstants(t *testing.T) {
	for _, c := range []struct{ expr, key, want string }{
		{`x == ""`, "s:", "true"},
		{`len(x) > 2`, "s:abc", "true"},
		{`len(x) == 0`, "nil", "true"},
		{`"a" + x`, "s:b", "s:ab"},
		{`strings.ToUpper(x) == "B"`, "s:b", "true"},
		{`x > 0.5`, "n:1", "true"},
		{`x + 1`, "n:1", "n:2"},
		{`x * 100`, "n:2", ""}, // may not fit its type
		{`x / 2`, "n:1", ""},
		{`x > 0`, "n:1/2", "true"},
		{`!x`, "true", "false"},
		{`x > "a"`, "n:1", ""},
		{`x == ""`, "!s:", ""},
	} {
		n, err := ParseClientExpr(c.expr, 0)
		if err != nil {
			t.Fatal(err)
		}
		got := ""
		if v := compute(n, "x", c.key); v != nil {
			got = keyOfValue(v)
		}
		if got != c.want {
			t.Errorf("%s for %s: got %q, want %q", c.expr, c.key, got, c.want)
		}
	}
}
