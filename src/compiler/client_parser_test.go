package compiler

import (
	"strings"
	"testing"
)

func TestClientParserExpressionsAndLiterals(t *testing.T) {
	validExprs := []string{
		`// line comment` + "\n" + `/* block */ x`,
		"`raw string`",
		`"escaped \"quote\""`,
		`true`,
		`false`,
		`nil`,
		`null`,
		`a ?? b || c && d == e != f < g <= h > i >= j + k - l * m / n % o`,
		`!flag`,
		`-x`,
		`+x`,
		`await fetchData()`,
		`a ? b : c`,
		`(1 + 2) * (a + b)`,
		`arr[1:3]`,
		`arr[:3]`,
		`arr[1:]`,
		`arr[:]`,
		`arr[0]`,
		`append(a, b...)`,
		`[]int{1, 2, 3}`,
		`[]string{}`,
		`[1, 2, 3]`,
		`Item{Name: "a", Count: 1}`,
		`pkg.Item{Name: "a"}`,
		`map[string]int{"a": 1, (k): 2, a.b: 3}`,
		`async (e lyn.Event, idx int) => { debugger; return idx }`,
		`x => x + 1`,
		`func(a, b int, c *[][]int, d map[map[string]int]pkg.Val) ((int), error) { return a }`,
		`func(a, b) { ; return }`,
		`func() string { return "ok" }`,
	}

	for _, expr := range validExprs {
		t.Run(expr, func(t *testing.T) {
			n, err := ParseClientExpr(expr, 10)
			if err != nil {
				t.Fatalf("ParseClientExpr(%q) failed: %v", expr, err)
			}
			if n == nil {
				t.Fatalf("ParseClientExpr(%q) returned nil node", expr)
			}
		})
	}
}

func TestClientParserBlocksAndControlFlow(t *testing.T) {
	blocks := []string{
		`{ ; debugger; return }`,
		`{ return 42 }`,
		`{ if x > 0 { y = 1 } else if x < 0 { y = -1 } else { y = 0 } }`,
		`{ for { return } }`,
		`{ for x < 10 { x++ } }`,
		`{ for i := 0; i < 10; i++ { sum += i } }`,
		`{ for i := 0; ; { return } }`,
		`{ for k, v := range items { sum += v } }`,
		`{ for idx = range items { sum += idx } }`,
	}
	for _, blk := range blocks {
		t.Run(blk, func(t *testing.T) {
			stmts, err := ParseClientBlock(blk, 0)
			if err != nil {
				t.Fatalf("ParseClientBlock(%q) failed: %v", blk, err)
			}
			if len(stmts) == 0 {
				t.Fatalf("expected non-empty stmts for %q", blk)
			}
		})
	}
}

func TestClientParserErrors(t *testing.T) {
	exprErrors := []struct {
		name string
		src  string
		want string
	}{
		{"unterminated block comment", "/* oops", "unterminated comment"},
		{"unterminated raw string", "`oops", "unterminated raw string"},
		{"unterminated string", `"oops`, "unterminated string"},
		{"unexpected char", "@foo", "unexpected character"},
		{"trailing token", "1 2", "unexpected token"},
		{"assign rhs error", "a = )", "unexpected token"},
		{"arrow block error", "() => { ) }", "unexpected token"},
		{"arrow expr error", "() => )", "unexpected token"},
		{"ternary then error", "a ? ) : c", "unexpected token"},
		{"ternary missing colon", "a ? b c", `expected ":"`},
		{"ternary else error", "a ? b : )", "unexpected token"},
		{"binary rhs error", "1 + )", "unexpected token"},
		{"unary error", "! )", "unexpected token"},
		{"member non-ident", "a.1", "expected identifier"},
		{"index low error", "a[)]", "unexpected token"},
		{"slice high error", "a[1:)]", "unexpected token"},
		{"slice missing rbrack", "a[1:2", `expected "]"`},
		{"index missing rbrack", "a[1", `expected "]"`},
		{"call arg error", "f()", ""}, // sentinel skip below
		{"call bad arg", "f())", "unexpected token"},
		{"call arg parse err", "f(1, ;)", "unexpected token"},
		{"call missing rparen", "f(1", `expected ")"`},
		{"qual struct error", "pkg.Item{A: )}", "unexpected token"},
		{"paren inner error", "( )", "unexpected token"},
		{"paren missing rparen", "(1 + 2", `expected ")"`},
		{"slice lit missing lbrace", "[]int x", `expected "{"`},
		{"slice lit elem error", "[]int{)}", "unexpected token"},
		{"slice lit missing rbrace", "[]int{1", `expected "}"`},
		{"array lit elem error", "[)]", "unexpected token"},
		{"array lit missing rbrace", "[1", `expected "]"`},
		{"map lit missing lbrace", "map[string]int x", `expected "{"`},
		{"map lit key error", "map[string]int{): 1}", "unexpected token"},
		{"map lit missing colon", `map[string]int{"a" 1}`, `expected ":"`},
		{"map lit val error", `map[string]int{"a": )}`, "unexpected token"},
		{"map lit missing rbrace", `map[string]int{"a": 1`, `expected "}"`},
		{"func missing lparen", "func x {}", `expected "("`},
		{"func bad param", "func(1) {}", "expected parameter name"},
		{"func missing rparen", "func(a int", `expected ")"`},
		{"func bad body", "func() x", `expected "{"`},
		{"arrow bad param in parens fallback", "(a + 1", `expected ")"`},
		{"arrow non-comma in parens fallback", "(a b)", `expected ")"`},
	}

	for _, tc := range exprErrors {
		if tc.want == "" {
			continue
		}
		t.Run("expr/"+tc.name, func(t *testing.T) {
			_, err := ParseClientExpr(tc.src, 0)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ParseClientExpr(%q): expected error containing %q, got %v", tc.src, tc.want, err)
			}
		})
	}

	blockErrors := []struct {
		name string
		src  string
		want string
	}{
		{"lex error", "{ @ }", "unexpected character"},
		{"missing lbrace", "x", `expected "{"`},
		{"stmt error", "{ ) }", "unexpected token"},
		{"missing rbrace", "{ x()", `expected "}"`},
		{"return expr error", "{ return ) }", "unexpected token"},
		{"if cond error", "{ if ) {} }", "unexpected token"},
		{"if then error", "{ if x y }", `expected "{"`},
		{"if else-if error", "{ if x {} else if ) {} }", "unexpected token"},
		{"if else error", "{ if x {} else y }", `expected "{"`},
		{"for-range iter error", "{ for k, v := range ) {} }", "unexpected token"},
		{"for-range body error", "{ for k, v := range m y }", `expected "{"`},
		{"for infinite body error", "{ for { ) } }", "unexpected token"},
		{"for first expr error", "{ for ) {} }", "unexpected token"},
		{"for cond error", "{ for i := 0; ); i++ {} }", "unexpected token"},
		{"for missing second semi", "{ for i := 0; i < 5 i++ {} }", `expected ";"`},
		{"for post error", "{ for i := 0; i < 5; ) {} }", "unexpected token"},
		{"for 3-part body error", "{ for i := 0; i < 5; i++ y }", `expected "{"`},
		{"for while body error", "{ for x < 5 y }", `expected "{"`},
	}

	for _, tc := range blockErrors {
		t.Run("block/"+tc.name, func(t *testing.T) {
			_, err := ParseClientBlock(tc.src, 0)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ParseClientBlock(%q): expected error containing %q, got %v", tc.src, tc.want, err)
			}
		})
	}
}

func TestClientParserInternalBounds(t *testing.T) {
	p := &clientParser{
		src:        "abc",
		baseOffset: 10,
		toks:       []cTok{{Kind: tkIdent, Val: "abc", Offset: 10}},
		pos:        5,
	}
	if got := p.peek(); got.Kind != tkEOF {
		t.Fatalf("expected tkEOF past end, got %+v", got)
	}
	if got := p.peekAt(-100); got.Kind != tkEOF {
		t.Fatalf("expected tkEOF for negative peekAt, got %+v", got)
	}
	if got := p.peekAt(100); got.Kind != tkEOF {
		t.Fatalf("expected tkEOF for oversized peekAt, got %+v", got)
	}
	// sliceFrom with start < 0 (startOffset < baseOffset)
	p.pos = 1
	if got := p.sliceFrom(5); got != "abc" {
		t.Fatalf("expected clamped 'abc', got %q", got)
	}
	// sliceFrom with start > end
	if got := p.sliceFrom(500); got != "" {
		t.Fatalf("expected empty for start > end, got %q", got)
	}
}
