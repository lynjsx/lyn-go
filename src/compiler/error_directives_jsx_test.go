package compiler

import (
	"go/ast"
	"strings"
	"testing"
)

func TestCompileErrorFormattingAndOffsets(t *testing.T) {
	// Line > 0 with file and suggestion
	e1 := NewError("app.lyng", "line1\nline2\nline3", 8, "bad syntax", "Fix it.")
	if e1.Line != 2 || e1.Col != 3 {
		t.Fatalf("expected 2:3, got %d:%d", e1.Line, e1.Col)
	}
	if got := e1.Error(); got != "app.lyng:2:3: bad syntax Fix it." {
		t.Fatalf("unexpected Error(): %q", got)
	}
	gh := e1.FormatGitHub()
	if gh != "::error file=app.lyng,line=2,col=3::bad syntax Fix it." {
		t.Fatalf("unexpected FormatGitHub(): %q", gh)
	}

	// File set, Line == 0, multi-line message in FormatGitHub
	e2 := &CompileError{File: "a.lyng", Message: "first\nsecond"}
	if got := e2.Error(); got != "a.lyng: first\nsecond" {
		t.Fatalf("unexpected Error(): %q", got)
	}
	if got := e2.FormatGitHub(); got != "::error file=a.lyng,line=1,col=1::first%0Asecond" {
		t.Fatalf("unexpected FormatGitHub(): %q", got)
	}

	// Empty file and Line == 0
	e3 := &CompileError{Message: "bare message"}
	if got := e3.Error(); got != "bare message" {
		t.Fatalf("unexpected bare Error(): %q", got)
	}

	// OffsetToLineCol bounds clamping
	l, c := OffsetToLineCol("abc\ndef", -5)
	if l != 1 || c != 1 {
		t.Fatalf("expected (1,1) for negative offset, got (%d,%d)", l, c)
	}
	l, c = OffsetToLineCol("abc\ndef", 999)
	if l != 2 || c != 4 {
		t.Fatalf("expected (2,4) for oversized offset, got (%d,%d)", l, c)
	}
}

func TestParseDirectivesAllCases(t *testing.T) {
	// nil doc
	d := ParseDirectives(nil)
	if d.Route != "" || d.Auth != nil || d.RateLimit != nil || len(d.Middleware) != 0 {
		t.Fatalf("expected zero directives for nil doc, got %+v", d)
	}

	mkDoc := func(lines ...string) *ast.CommentGroup {
		list := make([]*ast.Comment, len(lines))
		for i, l := range lines {
			list[i] = &ast.Comment{Text: l}
		}
		return &ast.CommentGroup{List: list}
	}

	// Non-directive comment, empty lyn: directive, route with HTTP method, auth, ratelimit, middleware
	d1 := ParseDirectives(mkDoc(
		"// regular comment",
		"//lyn:   ",
		"//lyn:route POST /api/orders",
		"//lyn:auth admin redirect=/login ignored-extra",
		"//lyn:ratelimit 120 5m key=user",
		"//lyn:middleware logger, cors, , metrics",
	))
	if d1.Method != "POST" || d1.Route != "/api/orders" {
		t.Fatalf("unexpected route: %+v", d1)
	}
	if d1.Auth == nil || !d1.Auth.Required || d1.Auth.Ability != "admin" || d1.Auth.Redirect != "/login" {
		t.Fatalf("unexpected auth: %+v", d1.Auth)
	}
	if d1.RateLimit == nil || d1.RateLimit.Max != 120 || d1.RateLimit.DecaySeconds != 300 || d1.RateLimit.Key != "user" {
		t.Fatalf("unexpected ratelimit: %+v", d1.RateLimit)
	}
	if strings.Join(d1.Middleware, "|") != "logger|cors|metrics" {
		t.Fatalf("unexpected middleware: %v", d1.Middleware)
	}

	// Route with 2 args where first is NOT an HTTP method
	d2 := ParseDirectives(mkDoc(
		"//lyn:route /custom-path extra",
		"//lyn:ratelimit 50 2h",
	))
	if d2.Route != "/custom-path" || d2.Method != "" {
		t.Fatalf("expected non-method 2-arg route, got %+v", d2)
	}
	if d2.RateLimit == nil || d2.RateLimit.Max != 50 || d2.RateLimit.DecaySeconds != 7200 {
		t.Fatalf("expected 2h = 7200s, got %+v", d2.RateLimit)
	}

	// Single arg route and parseDecaySeconds variants
	d3 := ParseDirectives(mkDoc(
		"//lyn:route /home",
		"//lyn:ratelimit 10 30s",
	))
	if d3.Route != "/home" || d3.RateLimit.DecaySeconds != 30 {
		t.Fatalf("unexpected d3: %+v", d3)
	}

	if got := parseDecaySeconds("45"); got != 45 {
		t.Fatalf("expected 45, got %d", got)
	}
	if got := parseDecaySeconds("bogus"); got != 60 {
		t.Fatalf("expected default 60, got %d", got)
	}
	if got := parseDecaySeconds("0m"); got != 60 {
		t.Fatalf("expected default 60 for 0m, got %d", got)
	}
	if got := parseDecaySeconds("0h"); got != 60 {
		t.Fatalf("expected default 60 for 0h, got %d", got)
	}
}

func TestExtractedSourceMapOffset(t *testing.T) {
	var nilExt *ExtractedSource
	if got := nilExt.MapOffset(42); got != 42 {
		t.Fatalf("nil receiver should return input offset, got %d", got)
	}

	src := "package p\nfunc F() { return <div class=\"long-class\">hello world</div> }\n// tail"
	ext, err := ExtractJSX("test.lyng", src)
	if err != nil {
		t.Fatalf("ExtractJSX failed: %v", err)
	}
	if len(ext.Segments) != 1 {
		t.Fatalf("expected 1 segment, got %d", len(ext.Segments))
	}
	seg := ext.Segments[0]

	// Before segment
	if got := ext.MapOffset(5); got != 5 {
		t.Fatalf("before segment: expected 5, got %d", got)
	}
	// Inside segment -> OrigStart
	if got := ext.MapOffset(seg.GoStart + 2); got != seg.OrigStart {
		t.Fatalf("inside segment: expected %d, got %d", seg.OrigStart, got)
	}
	// After segment -> maps to tail
	tailGo := strings.Index(ext.GoSource, "// tail")
	tailOrig := strings.Index(src, "// tail")
	if got := ext.MapOffset(tailGo); got != tailOrig {
		t.Fatalf("after segment: expected %d, got %d", tailOrig, got)
	}
	// Negative and beyond end clamping
	if got := ext.MapOffset(-10); got != 0 {
		t.Fatalf("negative clamp: expected 0, got %d", got)
	}
	if got := ext.MapOffset(len(ext.GoSource) + 500); got != len(ext.Original) {
		t.Fatalf("upper clamp: expected %d, got %d", len(ext.Original), got)
	}
}

func TestJSXParserValidFeaturesAndEdgeCases(t *testing.T) {
	src := `package p
/* block comment */
func F() {
	s := "escaped \"quote\" and 'single'"
	r := ` + "`raw string`" + `
	_ = s + r
	// parenthesized JSX followed by extra tokens (not just single paren JSX)
	x := (<div disabled>hello {/* comment only */} <ui.Card flag/></div> || nil)
	_ = x
}
// trailing comment without newline`

	ext, err := ExtractJSX("valid.lyng", src)
	if err != nil {
		t.Fatalf("ExtractJSX failed: %v", err)
	}
	if len(ext.Trees) != 1 {
		t.Fatalf("expected 1 top-level JSX tree, got %d", len(ext.Trees))
	}
	root := ext.Trees[0]
	if root.Tag != "div" || len(root.Attrs) != 1 || root.Attrs[0].Kind != JsxAttrBool || root.Attrs[0].Name != "disabled" {
		t.Fatalf("unexpected root element: %+v", root)
	}
	// Child 0: text "hello ", Child 1: text " ", Child 2: ui.Card component (comment-only expr omitted)
	if len(root.Children) != 3 {
		t.Fatalf("expected 3 children (comment ignored), got %d", len(root.Children))
	}
	if !root.Children[2].Element.IsComponent || root.Children[2].Element.Tag != "ui.Card" {
		t.Fatalf("expected ui.Card component, got %+v", root.Children[2].Element)
	}
	if !strings.Contains(ext.GoSource, "(__lyn_jsx(0) || nil)") {
		t.Fatalf("expected kept parens around multi-part paren expr, got:\n%s", ext.GoSource)
	}

	// Direct helper checks
	if isComponentTag("") {
		t.Fatal("empty tag cannot be component")
	}
	if !isComponentTag("pkg.Widget") || isComponentTag("pkg.span") {
		t.Fatal("unexpected dotted isComponentTag results")
	}
	for in, want := range map[string]string{
		"/* hello */": "", "// one\n// two\n": "", "/* a */ + /* b */": "/* a */ +", " n // how many\n": "n", "n /* a */ // b": "n",
		`"http://x" // y`: `"http://x"`, "a + // more\n b": "a + // more\n b", "`a // b`": "`a // b`", "`a\r\n` /* c */": "`a\r\n`",
		"x // c\n ? y : z // d": "x // c\n ? y : z",
	} {
		if got := withoutLastComments(in); got != want {
			t.Errorf("withoutLastComments(%q) = %q, want %q", in, got, want)
		}
	}

	// looksLikeJSXStart edge cases: '<' at EOF and '<div' at EOF
	sc := &jsxScanner{src: "<"}
	if sc.looksLikeJSXStart(0, 1) {
		t.Fatal("bare '<' at EOF should not look like JSX")
	}
	sc2 := &jsxScanner{src: "<div"}
	if sc2.looksLikeJSXStart(0, 4) {
		t.Fatal("unterminated '<div' at EOF should not look like JSX")
	}
	// Direct parseElement with empty tag name
	sc3 := &jsxScanner{file: "t.lyng", src: "<!"}
	if _, _, err := sc3.parseElement(0, 2); err == nil || !strings.Contains(err.Error(), "expected JSX tag name") {
		t.Fatalf("expected tag name error, got: %v", err)
	}
}

func TestJSXParserErrors(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want string
	}{
		{"unterminated block comment", "package p\n/* oops", "unterminated block comment"},
		{"unterminated raw string", "package p\nvar s = `oops", "unterminated raw string"},
		{"parenthesized JSX error", "package p\nfunc F() { return (<div @/>) }", "unexpected character"},
		{"unterminated JSX expr", "package p\nfunc F() { return <div>{x", "unterminated JSX expression"},
		{"fragment child error", "package p\nfunc F() { return <><div></> }", "mismatched closing tag"},
		{"unterminated opening tag", "package p\nfunc F() { return <div class=\"a\"   ", "unterminated opening tag"},
		{"spread attributes", "package p\nfunc F() { return <div {...props}/> }", "spread attributes"},
		{"unexpected char in tag", "package p\nfunc F() { return <div @bad=\"1\"/> }", "unexpected character"},
		{"duplicate attr", "package p\nfunc F() { return <div id=\"a\" id=\"b\"/> }", "duplicate attribute"},
		{"missing attr value at EOF", "package p\nfunc F() { return <div id=", "expected attribute value"},
		{"unterminated string attr", "package p\nfunc F() { return <div id=\"abc", "unterminated string attribute"},
		{"attr expr error", "package p\nfunc F() { return <div id={/* bad}/> }", "unterminated block comment"},
		{"empty attr expr", "package p\nfunc F() { return <div id={   }/> }", "empty expression"},
		{"unquoted attr value", "package p\nfunc F() { return <div id=123/> }", "must be quoted"},
		{"missing > on closing tag", "package p\nfunc F() { return <div></div", "expected '>'"},
		{"mismatched closing tag on elem", "package p\nfunc F() { return <div></span> }", "mismatched closing tag"},
		{"mismatched closing tag on frag", "package p\nfunc F() { return <></div> }", "expected </>"},
		{"nested element error", "package p\nfunc F() { return <div><span @/></div> }", "unexpected character"},
		{"nested expr error", "package p\nfunc F() { return <div>{/* bad}</div> }", "unterminated block comment"},
		{"unclosed element", "package p\nfunc F() { return <div>hello", "unclosed JSX element; expected </div>"},
		{"unclosed fragment", "package p\nfunc F() { return <>hello", "unclosed JSX element; expected </>"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ExtractJSX("err.lyng", tc.src)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected error containing %q, got: %v", tc.want, err)
			}
		})
	}
}
