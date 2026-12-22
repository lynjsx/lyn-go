package compiler

import (
	"fmt"
	"strings"
)

// Client AST nodes for expressions and handler statements compiled from Go+JSX to JS (and ternary/arrow desugaring for Go).

type cNode interface{ cnode() }

type cIdent struct {
	Name   string
	Offset int
}

type cLit struct {
	Kind   string // "num", "str", "bool", "nil"
	Raw    string
	Offset int
}

type cUnary struct {
	Op     string // "!", "-", "+", "await"
	X      cNode
	Offset int
}

type cBinary struct {
	Op     string
	Left   cNode
	Right  cNode
	Offset int
}

type cTernary struct {
	Cond   cNode
	Then   cNode
	Else   cNode
	Offset int
}

type cMember struct {
	Obj    cNode
	Prop   string
	Offset int
}

type cIndex struct {
	Obj    cNode
	Key    cNode
	Offset int
}

type cSlice struct {
	Obj    cNode
	Low    cNode // may be nil
	High   cNode // may be nil
	Offset int
}

type cCall struct {
	Callee cNode
	Args   []cNode
	Offset int
	Spread bool // the last argument is spread with Go's `xs...`
}

type cArrayLit struct {
	Type   string // Go slice type source e.g. "[]Todo" ("" for JS-style `[a, b]`)
	Elems  []cNode
	Offset int
}

type cObjectLit struct {
	TypeName string // optional Go struct name ("Todo" or "core.Todo")
	MapType  string // Go map type source for `map[K]V{...}` literals
	Pairs    []cKV
	Offset   int
}

type cKV struct {
	Key   string
	KeyEx cNode // non-nil for computed map key
	Val   cNode
}

type cFunc struct {
	Params     []string
	ParamTypes []string // Go type source per param ("" when omitted), parallel to Params
	Results    []string // Go result type sources (Go func literals only)
	Async      bool
	Body       []cNode // statements (or single cReturn for expression-bodied arrows)
	Expr       cNode   // non-nil for concise expression body `() => expr`
	RawSrc     string  // original Go source for Go func literals (used by DesugarGoExpr)
	Offset     int
}

type cAssign struct {
	Op     string // "=", ":=", or a compound operator such as "+=", "%=", "<<=", "&^="
	Target cNode
	Value  cNode
	Offset int
}

type cIncDec struct {
	Op     string // "++", "--"
	Target cNode
	Offset int
}

type cIf struct {
	Init   cNode // optional simple statement before the condition (`if v, ok := m[k]; ok {`)
	Cond   cNode
	Then   []cNode
	Else   []cNode
	Offset int
}

type cFor struct {
	Init   cNode
	Cond   cNode
	Post   cNode
	Body   []cNode
	Offset int
}

type cForRange struct {
	Key    string
	Val    string
	Iter   cNode
	Body   []cNode
	Offset int
}

type cReturn struct {
	Value  cNode
	Offset int
}

type cDebugger struct{ Offset int }

// cMultiAssign is a Go tuple assignment: `a, b = b, a`, `res, err := Save(x)`, `v, ok := m[k]`.
type cMultiAssign struct {
	Op      string // "=" or ":="
	Targets []cNode
	Values  []cNode
	Offset  int
}

// cVarDecl is a Go `var x, y T = a, b` / `const x = v` declaration.
type cVarDecl struct {
	Const  bool
	Names  []string
	Type   string // Go type source ("" when inferred from Values)
	Values []cNode
	Offset int
}

// cBranch is a `break` or `continue` statement.
type cBranch struct {
	Kind   string
	Offset int
}

// cSwitch is a Go expression switch (`switch [init;] [tag] { case a, b: ... default: ... }`).
type cSwitch struct {
	Init   cNode
	Tag    cNode // nil for a tagless switch
	Cases  []cCase
	Offset int
}

type cCase struct {
	Exprs   []cNode // nil for default
	Default bool
	Body    []cNode
	Offset  int
}

type cJSXRef struct {
	ID     int
	Offset int
}

func (*cIdent) cnode()       {}
func (*cLit) cnode()         {}
func (*cUnary) cnode()       {}
func (*cBinary) cnode()      {}
func (*cTernary) cnode()     {}
func (*cMember) cnode()      {}
func (*cIndex) cnode()       {}
func (*cSlice) cnode()       {}
func (*cCall) cnode()        {}
func (*cArrayLit) cnode()    {}
func (*cObjectLit) cnode()   {}
func (*cFunc) cnode()        {}
func (*cAssign) cnode()      {}
func (*cIncDec) cnode()      {}
func (*cIf) cnode()          {}
func (*cFor) cnode()         {}
func (*cForRange) cnode()    {}
func (*cReturn) cnode()      {}
func (*cDebugger) cnode()    {}
func (*cMultiAssign) cnode() {}
func (*cVarDecl) cnode()     {}
func (*cBranch) cnode()      {}
func (*cSwitch) cnode()      {}
func (*cJSXRef) cnode()      {}

// -----------------------------------------------------------------------------
// Lexer

type cTokKind int

const (
	tkEOF cTokKind = iota
	tkIdent
	tkNum
	tkStr
	tkOp
	tkPunct
)

type cTok struct {
	Kind   cTokKind
	Val    string
	Offset int
	NL     bool // a newline separates this token from the previous one (Go automatic semicolon)
}

// clientSyntaxError is a parse error at an exact byte offset of the `.lyng` source.
type clientSyntaxError struct {
	Offset int
	Msg    string
}

func (e *clientSyntaxError) Error() string { return e.Msg }

func (p *clientParser) errAt(tok cTok, format string, args ...any) error {
	return &clientSyntaxError{Offset: tok.Offset, Msg: fmt.Sprintf(format, args...)}
}

// syntaxErrOffset returns the exact offset of a browser-code syntax error, or fallback (the start
// of the expression) when err has none. The end-of-input token has no offset of its own.
func syntaxErrOffset(err error, fallback int) int {
	if se, ok := err.(*clientSyntaxError); ok && se.Offset > fallback {
		return se.Offset
	}
	return fallback
}

func lexClient(src string, baseOffset int) ([]cTok, error) {
	var toks []cTok
	i := 0
	n := len(src)

	for i < n {
		ch := src[i]
		if ch == ' ' || ch == '\t' || ch == '\r' || ch == '\n' {
			i++
			continue
		}
		if ch == '/' && i+1 < n && src[i+1] == '/' {
			for i < n && src[i] != '\n' {
				i++
			}
			continue
		}
		if ch == '/' && i+1 < n && src[i+1] == '*' {
			end := strings.Index(src[i+2:], "*/")
			if end < 0 {
				return nil, fmt.Errorf("unterminated comment")
			}
			i += 2 + end + 2
			continue
		}

		// Strings: "...", '...', `...`
		if ch == '"' || ch == '\'' || ch == '`' {
			start := i
			i++
			if ch == '`' {
				for i < n && src[i] != '`' {
					i++
				}
				if i >= n {
					return nil, fmt.Errorf("unterminated raw string")
				}
				i++
				toks = append(toks, cTok{Kind: tkStr, Val: src[start:i], Offset: baseOffset + start})
				continue
			}
			for i < n && src[i] != ch {
				if src[i] == '\\' && i+1 < n {
					i += 2
					continue
				}
				i++
			}
			if i >= n {
				return nil, fmt.Errorf("unterminated string")
			}
			i++
			toks = append(toks, cTok{Kind: tkStr, Val: src[start:i], Offset: baseOffset + start})
			continue
		}

		// Numbers
		if ch >= '0' && ch <= '9' {
			start := i
			if ch == '0' && i+1 < n && strings.ContainsRune("xXoObB", rune(src[i+1])) {
				// 0x1F, 0o17, 0b101 (JavaScript accepts the same prefixes)
				i += 2
				for i < n && (isHexDigit(src[i]) || src[i] == '_') {
					i++
				}
				toks = append(toks, cTok{Kind: tkNum, Val: strings.ReplaceAll(src[start:i], "_", ""), Offset: baseOffset + start})
				continue
			}
			for i < n && ((src[i] >= '0' && src[i] <= '9') || src[i] == '_' || (src[i] == '.' && i+1 < n && src[i+1] >= '0' && src[i+1] <= '9')) {
				i++
			}
			if i < n && (src[i] == 'e' || src[i] == 'E') {
				j := i + 1
				if j < n && (src[j] == '+' || src[j] == '-') {
					j++
				}
				if j < n && src[j] >= '0' && src[j] <= '9' {
					for j < n && src[j] >= '0' && src[j] <= '9' {
						j++
					}
					i = j
				}
			}
			toks = append(toks, cTok{Kind: tkNum, Val: strings.ReplaceAll(src[start:i], "_", ""), Offset: baseOffset + start})
			continue
		}

		// Identifiers & keywords
		if isIdentStart(ch) {
			start := i
			for i < n && isIdentPart(src[i]) {
				i++
			}
			toks = append(toks, cTok{Kind: tkIdent, Val: src[start:i], Offset: baseOffset + start})
			continue
		}

		// 3-char / 2-char operators
		if i+2 < n && src[i:i+3] == "..." {
			toks = append(toks, cTok{Kind: tkPunct, Val: "...", Offset: baseOffset + i})
			i += 3
			continue
		}
		if i+2 < n {
			switch three := src[i : i+3]; three {
			case "<<=", ">>=", "&^=":
				toks = append(toks, cTok{Kind: tkOp, Val: three, Offset: baseOffset + i})
				i += 3
				continue
			}
		}
		if i+1 < n {
			two := src[i : i+2]
			switch two {
			case "=>", ":=", "==", "!=", "<=", ">=", "&&", "||", "++", "--", "+=", "-=", "*=", "/=", "%=", "??",
				"<<", ">>", "&^", "&=", "|=", "^=":
				toks = append(toks, cTok{Kind: tkOp, Val: two, Offset: baseOffset + i})
				i += 2
				continue
			}
		}

		switch ch {
		case '(', ')', '[', ']', '{', '}', ',', ';', '.', ':':
			toks = append(toks, cTok{Kind: tkPunct, Val: string(ch), Offset: baseOffset + i})
		case '+', '-', '*', '/', '%', '!', '<', '>', '=', '?', '&', '|', '^':
			toks = append(toks, cTok{Kind: tkOp, Val: string(ch), Offset: baseOffset + i})
		default:
			return nil, fmt.Errorf("unexpected character %q in expression", ch)
		}
		i++
	}
	toks = append(toks, cTok{Kind: tkEOF, Offset: baseOffset + n})
	// Mark tokens that start a new line so statements can be separated like Go's automatic semicolons
	prevEnd := 0
	for i := range toks {
		start := toks[i].Offset - baseOffset
		if start > prevEnd && start <= n && strings.ContainsRune(src[prevEnd:start], '\n') {
			toks[i].NL = true
		}
		if end := start + len(toks[i].Val); end > prevEnd {
			prevEnd = end
		}
	}
	return toks, nil
}

// -----------------------------------------------------------------------------
// Recursive Descent / Pratt Parser

type clientParser struct {
	src         string
	baseOffset  int
	toks        []cTok
	pos         int
	noStructLit bool
}

// ParseClientExpr parses a Go+JSX expression (supporting `() => ...`, `func() {}`, ternary `?:`, etc.).
func ParseClientExpr(src string, baseOffset int) (cNode, error) {
	toks, err := lexClient(src, baseOffset)
	if err != nil {
		return nil, err
	}
	p := &clientParser{src: src, baseOffset: baseOffset, toks: toks}
	node, err := p.parseExpr()
	if err != nil {
		return nil, err
	}
	if p.peek().Kind != tkEOF {
		return nil, p.errAt(p.peek(), "unexpected token %q", p.peek().Val)
	}
	return node, nil
}

// ParseClientBlock parses a `{ stmts... }` block (used for compiling Go helper function bodies to JS).
func ParseClientBlock(src string, baseOffset int) ([]cNode, error) {
	toks, err := lexClient(src, baseOffset)
	if err != nil {
		return nil, err
	}
	p := &clientParser{src: src, baseOffset: baseOffset, toks: toks}
	return p.parseBlock()
}

func (p *clientParser) sliceFrom(startOffset int) string {
	start := startOffset - p.baseOffset
	if start < 0 {
		start = 0
	}
	end := len(p.src)
	if p.pos > 0 && p.pos-1 < len(p.toks) {
		last := p.toks[p.pos-1]
		end = (last.Offset - p.baseOffset) + len(last.Val)
	}
	if start > end || end > len(p.src) {
		return ""
	}
	return p.src[start:end]
}

func (p *clientParser) peek() cTok {
	if p.pos >= len(p.toks) {
		return cTok{Kind: tkEOF}
	}
	return p.toks[p.pos]
}

func (p *clientParser) peekAt(delta int) cTok {
	idx := p.pos + delta
	if idx < 0 || idx >= len(p.toks) {
		return cTok{Kind: tkEOF}
	}
	return p.toks[idx]
}

func (p *clientParser) next() cTok {
	t := p.peek()
	if p.pos < len(p.toks) {
		p.pos++
	}
	return t
}

func (p *clientParser) expect(val string) error {
	t := p.next()
	if t.Val != val {
		return p.errAt(t, "expected %q, got %q", val, t.Val)
	}
	return nil
}

func (p *clientParser) parseExpr() (cNode, error) {
	return p.parseAssignExpr()
}

func (p *clientParser) parseAssignExpr() (cNode, error) {
	// Arrow function check: `async (...) =>` or `(...) =>` or `x =>`
	if fn, ok, err := p.tryParseArrow(); ok || err != nil {
		return fn, err
	}
	left, err := p.parseTernary()
	if err != nil {
		return nil, err
	}
	op := p.peek()
	switch op.Val {
	case "=", ":=", "+=", "-=", "*=", "/=", "%=", "&=", "|=", "^=", "<<=", ">>=", "&^=":
		p.next()
		val, err := p.parseAssignExpr()
		if err != nil {
			return nil, err
		}
		return &cAssign{Op: op.Val, Target: left, Value: val, Offset: op.Offset}, nil
	case "++", "--":
		p.next()
		return &cIncDec{Op: op.Val, Target: left, Offset: op.Offset}, nil
	}
	return left, nil
}

func (p *clientParser) tryParseArrow() (cNode, bool, error) {
	saved := p.pos
	async := false
	startOff := p.peek().Offset
	if p.peek().Kind == tkIdent && p.peek().Val == "async" {
		async = true
		p.next()
	}

	var params, types []string
	if p.peek().Val == "(" {
		p.next()
		ok := true
		for p.peek().Val != ")" && p.peek().Kind != tkEOF {
			if p.peek().Kind != tkIdent {
				ok = false
				break
			}
			params = append(params, p.next().Val)
			// Optional Go type annotation e.g. `(e lyn.Event) =>`
			typ := ""
			if pk := p.peek(); pk.Kind == tkIdent || pk.Val == "*" || pk.Val == "[" {
				typ = p.parseTypeText()
			}
			types = append(types, typ)
			if p.peek().Val == "," {
				p.next()
			} else if p.peek().Val != ")" {
				ok = false
				break
			}
		}
		if ok && p.peek().Val == ")" && p.peekAt(1).Val == "=>" {
			p.next() // ')'
			p.next() // '=>'
			fn, err := p.parseArrowBody(params, async, startOff)
			if fn != nil {
				fn.ParamTypes = types
			}
			return fn, true, err
		}
	} else if p.peek().Kind == tkIdent && p.peekAt(1).Val == "=>" {
		params = []string{p.next().Val}
		p.next() // '=>'
		fn, err := p.parseArrowBody(params, async, startOff)
		return fn, true, err
	}

	p.pos = saved
	return nil, false, nil
}

func (p *clientParser) parseArrowBody(params []string, async bool, off int) (*cFunc, error) {
	if p.peek().Val == "{" {
		stmts, err := p.parseBlock()
		if err != nil {
			return nil, err
		}
		return &cFunc{Params: params, Async: async, Body: stmts, Offset: off}, nil
	}
	expr, err := p.parseAssignExpr()
	if err != nil {
		return nil, err
	}
	return &cFunc{Params: params, Async: async, Expr: expr, Offset: off}, nil
}

func (p *clientParser) parseTernary() (cNode, error) {
	cond, err := p.parseBinary(1)
	if err != nil {
		return nil, err
	}
	if p.peek().Val == "?" {
		qTok := p.next()
		thenExpr, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		if err := p.expect(":"); err != nil {
			return nil, err
		}
		elseExpr, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		return &cTernary{Cond: cond, Then: thenExpr, Else: elseExpr, Offset: qTok.Offset}, nil
	}
	return cond, nil
}

func binPrec(op string) int {
	switch op {
	case "??":
		return 1
	case "||":
		return 2
	case "&&":
		return 3
	case "==", "!=":
		return 4
	case "<", "<=", ">", ">=":
		return 5
	case "+", "-", "|", "^":
		return 6
	case "*", "/", "%", "<<", ">>", "&", "&^":
		return 7
	}
	return 0
}

func (p *clientParser) parseBinary(minPrec int) (cNode, error) {
	left, err := p.parseUnary()
	if err != nil {
		return nil, err
	}
	for {
		tok := p.peek()
		prec := binPrec(tok.Val)
		if prec == 0 || prec < minPrec {
			break
		}
		p.next()
		right, err := p.parseBinary(prec + 1)
		if err != nil {
			return nil, err
		}
		left = &cBinary{Op: tok.Val, Left: left, Right: right, Offset: tok.Offset}
	}
	return left, nil
}

func (p *clientParser) parseUnary() (cNode, error) {
	tok := p.peek()
	if tok.Val == "!" || tok.Val == "-" || tok.Val == "+" || tok.Val == "^" || (tok.Kind == tkIdent && tok.Val == "await") {
		p.next()
		x, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		return &cUnary{Op: tok.Val, X: x, Offset: tok.Offset}, nil
	}
	if tok.Val == "&" || tok.Val == "*" {
		// Pointers: JavaScript objects are already references, so &x and *p are x and p.
		p.next()
		return p.parseUnary()
	}
	return p.parsePostfix()
}

func (p *clientParser) parsePostfix() (cNode, error) {
	expr, err := p.parsePrimary()
	if err != nil {
		return nil, err
	}
	for {
		switch p.peek().Val {
		case ".":
			dot := p.next()
			prop := p.next()
			if prop.Kind != tkIdent {
				return nil, p.errAt(prop, "expected identifier after '.'")
			}
			expr = &cMember{Obj: expr, Prop: prop.Val, Offset: dot.Offset}
		case "[":
			lb := p.next()
			var low, high cNode
			if p.peek().Val != ":" {
				low, err = p.parseExpr()
				if err != nil {
					return nil, err
				}
			}
			if p.peek().Val == ":" {
				p.next()
				if p.peek().Val != "]" {
					high, err = p.parseExpr()
					if err != nil {
						return nil, err
					}
				}
				if err := p.expect("]"); err != nil {
					return nil, err
				}
				expr = &cSlice{Obj: expr, Low: low, High: high, Offset: lb.Offset}
			} else {
				if err := p.expect("]"); err != nil {
					return nil, err
				}
				expr = &cIndex{Obj: expr, Key: low, Offset: lb.Offset}
			}
		case "(":
			lp := p.next()
			prevNoLit := p.noStructLit
			p.noStructLit = false
			var args []cNode
			spread := false
			for p.peek().Val != ")" && p.peek().Kind != tkEOF {
				arg, err := p.parseExpr()
				if err != nil {
					p.noStructLit = prevNoLit
					return nil, err
				}
				// Go's `xs...` spreads a slice into a variadic parameter.
				if p.peek().Val == "..." {
					p.next()
					spread = true
				}
				args = append(args, arg)
				if p.peek().Val == "," {
					p.next()
				} else {
					break
				}
			}
			p.noStructLit = prevNoLit
			if err := p.expect(")"); err != nil {
				return nil, err
			}
			// Check for __lyn_jsx(N) placeholder
			if id, ok := expr.(*cIdent); ok && id.Name == "__lyn_jsx" && len(args) == 1 {
				if lit, ok := args[0].(*cLit); ok && lit.Kind == "num" {
					var jsxID int
					_, _ = fmt.Sscanf(lit.Raw, "%d", &jsxID)
					expr = &cJSXRef{ID: jsxID, Offset: id.Offset}
					continue
				}
			}
			expr = &cCall{Callee: expr, Args: args, Offset: lp.Offset, Spread: spread}
		case "{":
			// Qualified Go struct literal `pkg.Type{Field: val}` (only outside if/for headers)
			if !p.noStructLit {
				if mem, ok := expr.(*cMember); ok && len(mem.Prop) > 0 && mem.Prop[0] >= 'A' && mem.Prop[0] <= 'Z' {
					typeName := mem.Prop
					if pkg, ok := mem.Obj.(*cIdent); ok {
						typeName = pkg.Name + "." + mem.Prop
					}
					obj, err := p.parseCompositeObject(typeName, mem.Offset, false)
					if err != nil {
						return nil, err
					}
					expr = obj
					continue
				}
			}
			return expr, nil
		default:
			return expr, nil
		}
	}
}

func (p *clientParser) parsePrimary() (cNode, error) {
	tok := p.peek()

	// Parenthesized expression
	if tok.Val == "(" {
		p.next()
		prevNoLit := p.noStructLit
		p.noStructLit = false
		inner, err := p.parseExpr()
		p.noStructLit = prevNoLit
		if err != nil {
			return nil, err
		}
		if err := p.expect(")"); err != nil {
			return nil, err
		}
		return inner, nil
	}

	// Go slice literal `[]T{...}`
	if tok.Val == "[" && p.peekAt(1).Val == "]" {
		p.next() // '['
		p.next() // ']'
		elem := p.parseTypeText()
		arr, err := p.parseCompositeArray(tok.Offset)
		if arr != nil {
			arr.Type = "[]" + elem
		}
		return arr, err
	}

	// JS array literal `[a, b]`
	if tok.Val == "[" {
		p.next()
		var elems []cNode
		for p.peek().Val != "]" && p.peek().Kind != tkEOF {
			e, err := p.parseExpr()
			if err != nil {
				return nil, err
			}
			elems = append(elems, e)
			if p.peek().Val == "," {
				p.next()
			} else {
				break
			}
		}
		if err := p.expect("]"); err != nil {
			return nil, err
		}
		return &cArrayLit{Elems: elems, Offset: tok.Offset}, nil
	}

	// Go map literal `map[K]V{...}`
	if tok.Kind == tkIdent && tok.Val == "map" && p.peekAt(1).Val == "[" {
		p.next() // 'map'
		mt := "map" + p.parseTypeText()
		obj, err := p.parseCompositeObject("", tok.Offset, true)
		if obj != nil {
			obj.MapType = mt
		}
		return obj, err
	}

	// Go anonymous function `func(...) [ret] { ... }`
	if tok.Kind == tkIdent && tok.Val == "func" {
		return p.parseGoFuncLit()
	}

	// Literals
	if tok.Kind == tkNum {
		p.next()
		return &cLit{Kind: "num", Raw: tok.Val, Offset: tok.Offset}, nil
	}
	if tok.Kind == tkStr {
		p.next()
		return &cLit{Kind: "str", Raw: tok.Val, Offset: tok.Offset}, nil
	}
	if tok.Kind == tkIdent {
		switch tok.Val {
		case "true", "false":
			p.next()
			return &cLit{Kind: "bool", Raw: tok.Val, Offset: tok.Offset}, nil
		case "nil", "null":
			p.next()
			return &cLit{Kind: "nil", Raw: "null", Offset: tok.Offset}, nil
		}
		p.next()
		// Struct composite literal `Type{Field: val}` (only when uppercase type name followed by `{` outside if/for headers)
		if !p.noStructLit && len(tok.Val) > 0 && tok.Val[0] >= 'A' && tok.Val[0] <= 'Z' && p.peek().Val == "{" {
			return p.parseCompositeObject(tok.Val, tok.Offset, false)
		}
		return &cIdent{Name: tok.Val, Offset: tok.Offset}, nil
	}

	return nil, p.errAt(tok, "unexpected token %q", tok.Val)
}

func (p *clientParser) parseGoFuncLit() (*cFunc, error) {
	fnTok := p.next() // 'func'
	if err := p.expect("("); err != nil {
		return nil, err
	}
	var params, types []string
	for p.peek().Val != ")" && p.peek().Kind != tkEOF {
		if p.peek().Kind != tkIdent {
			return nil, p.errAt(p.peek(), "expected parameter name, got %q", p.peek().Val)
		}
		// Collect possibly grouped param names before type e.g. `a, b int`
		var group []string
		group = append(group, p.next().Val)
		for p.peek().Val == "," {
			if p.peekAt(1).Kind == tkIdent && (p.peekAt(2).Val == "," || p.peekAt(2).Kind == tkIdent || p.peekAt(2).Val == "*" || p.peekAt(2).Val == "[") {
				p.next()
				group = append(group, p.next().Val)
			} else {
				break
			}
		}
		// Optional Go type annotation
		typ := ""
		if p.peek().Val != "," && p.peek().Val != ")" {
			typ = p.parseTypeText()
		}
		params = append(params, group...)
		for range group {
			types = append(types, typ)
		}
		if p.peek().Val == "," {
			p.next()
		}
	}
	if err := p.expect(")"); err != nil {
		return nil, err
	}
	// Optional return type(s) before `{`
	var results []string
	if p.peek().Val == "(" {
		p.next()
		for p.peek().Val != ")" && p.peek().Kind != tkEOF {
			// Named results `(n int, err error)`: drop the name
			if p.peek().Kind == tkIdent && (p.peekAt(1).Kind == tkIdent || p.peekAt(1).Val == "*" || p.peekAt(1).Val == "[") && p.peek().Val != "map" && p.peek().Val != "func" && p.peek().Val != "chan" {
				p.next()
			}
			results = append(results, p.parseTypeText())
			if p.peek().Val == "," {
				p.next()
			} else {
				break
			}
		}
		if err := p.expect(")"); err != nil {
			return nil, err
		}
	} else if p.peek().Val != "{" {
		results = append(results, p.parseTypeText())
	}
	stmts, err := p.parseBlock()
	if err != nil {
		return nil, err
	}
	return &cFunc{Params: params, ParamTypes: types, Results: results, Body: stmts, RawSrc: p.sliceFrom(fnTok.Offset), Offset: fnTok.Offset}, nil
}

func (p *clientParser) skipTypeAnnotation() {
	for p.peek().Val == "*" || p.peek().Val == "..." {
		p.next()
	}
	if p.peek().Val == "(" {
		p.skipBalanced("(", ")")
		return
	}
	if p.peek().Val == "[" {
		depth := 0
		for p.peek().Kind != tkEOF {
			if p.peek().Val == "[" {
				depth++
			} else if p.peek().Val == "]" {
				depth--
				p.next()
				if depth == 0 {
					break
				}
				continue
			}
			p.next()
		}
		p.skipTypeAnnotation()
		return
	}
	if p.peek().Kind != tkIdent {
		return
	}
	switch p.peek().Val {
	case "map":
		if p.peekAt(1).Val == "[" {
			p.next()
			p.skipTypeAnnotation()
			return
		}
	case "chan":
		p.next()
		p.skipTypeAnnotation()
		return
	case "interface", "struct":
		if p.peekAt(1).Val == "{" {
			p.next()
			p.skipBalanced("{", "}")
			return
		}
	case "func":
		if p.peekAt(1).Val == "(" {
			p.next()
			p.skipBalanced("(", ")")
			if p.peek().Val == "(" {
				p.skipBalanced("(", ")")
			} else if p.peek().Kind == tkIdent || p.peek().Val == "*" || p.peek().Val == "[" {
				p.skipTypeAnnotation()
			}
			return
		}
	}
	p.next()
	if p.peek().Val == "." && p.peekAt(1).Kind == tkIdent {
		p.next()
		p.next()
	}
	// Generic instantiation e.g. `core.Page[Item]`
	if p.peek().Val == "[" && !p.peek().NL {
		p.skipBalanced("[", "]")
	}
}

// skipBalanced consumes a balanced open...close token group starting at the current token.
func (p *clientParser) skipBalanced(open, close string) {
	depth := 0
	for p.peek().Kind != tkEOF {
		t := p.next()
		if t.Val == open {
			depth++
		} else if t.Val == close {
			depth--
			if depth == 0 {
				return
			}
		}
	}
}

// parseTypeText consumes a Go type annotation and returns its compact source text (e.g. "map[string]int").
func (p *clientParser) parseTypeText() string {
	start := p.pos
	p.skipTypeAnnotation()
	var b strings.Builder
	for i := start; i < p.pos && i < len(p.toks); i++ {
		v := p.toks[i].Val
		if b.Len() > 0 && p.toks[i].Kind == tkIdent {
			last := b.String()[b.Len()-1]
			if isIdentPart(last) {
				b.WriteByte(' ')
			}
		}
		b.WriteString(v)
	}
	return b.String()
}

func (p *clientParser) parseCompositeArray(off int) (*cArrayLit, error) {
	if err := p.expect("{"); err != nil {
		return nil, err
	}
	var elems []cNode
	for p.peek().Val != "}" && p.peek().Kind != tkEOF {
		e, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		elems = append(elems, e)
		if p.peek().Val == "," {
			p.next()
		} else {
			break
		}
	}
	if err := p.expect("}"); err != nil {
		return nil, err
	}
	return &cArrayLit{Elems: elems, Offset: off}, nil
}

// parseCompositeObject parses the {...} of a struct or map composite literal. In a map literal (isMap) a
// key is an expression: {k: v} uses the value of k, where in a struct literal k names a field.
func (p *clientParser) parseCompositeObject(typeName string, off int, isMap bool) (*cObjectLit, error) {
	if err := p.expect("{"); err != nil {
		return nil, err
	}
	var pairs []cKV
	for p.peek().Val != "}" && p.peek().Kind != tkEOF {
		kTok := p.peek()
		var kv cKV
		if kTok.Kind == tkIdent && p.peekAt(1).Val == ":" && !isMap {
			p.next()
			p.next()
			kv.Key = kTok.Val
		} else {
			keyExpr, err := p.parseExpr()
			if err != nil {
				return nil, err
			}
			if err := p.expect(":"); err != nil {
				return nil, err
			}
			if lit, ok := keyExpr.(*cLit); ok && lit.Kind == "str" {
				kv.Key = strings.Trim(lit.Raw, `"'`+"`")
			} else {
				kv.KeyEx = keyExpr
			}
		}
		val, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		kv.Val = val
		pairs = append(pairs, kv)
		if p.peek().Val == "," {
			p.next()
		} else {
			break
		}
	}
	if err := p.expect("}"); err != nil {
		return nil, err
	}
	return &cObjectLit{TypeName: typeName, Pairs: pairs, Offset: off}, nil
}

// ParseClientStmts parses a sequence of Go statements (no surrounding braces).
func ParseClientStmts(src string, baseOffset int) ([]cNode, error) {
	toks, err := lexClient(src, baseOffset)
	if err != nil {
		return nil, err
	}
	p := &clientParser{src: src, baseOffset: baseOffset, toks: toks}
	stmts, err := p.parseStmtList()
	if err != nil {
		return nil, err
	}
	if t := p.peek(); t.Kind != tkEOF {
		return nil, p.errAt(t, "unexpected %q", t.Val)
	}
	return stmts, nil
}

func (p *clientParser) parseBlock() ([]cNode, error) {
	if err := p.expect("{"); err != nil {
		return nil, err
	}
	stmts, err := p.parseStmtList()
	if err != nil {
		return nil, err
	}
	if err := p.expect("}"); err != nil {
		return nil, err
	}
	return stmts, nil
}

// parseStmtList parses statements up to a closing `}` or EOF.
func (p *clientParser) parseStmtList() ([]cNode, error) {
	var stmts []cNode
	for p.peek().Val != "}" && p.peek().Kind != tkEOF {
		if p.peek().Val == ";" {
			p.next()
			continue
		}
		st, err := p.parseStmt()
		if err != nil {
			return nil, err
		}
		stmts = append(stmts, st)
		// Statements end at `;`, `}` or a line break (Go's automatic semicolons)
		switch nt := p.peek(); {
		case nt.Val == ";":
			p.next()
		case nt.Val == "}" || nt.Kind == tkEOF || nt.NL:
		default:
			return nil, p.errAt(nt, "unexpected %q after statement (browser code supports one statement per line or `;`-separated statements)", nt.Val)
		}
	}
	return stmts, nil
}

// unsupportedStmtKeywords are Go statements browser-compiled code can't express.
var unsupportedStmtKeywords = map[string]string{
	"go":          "goroutines",
	"defer":       "defer",
	"select":      "select",
	"goto":        "goto",
	"fallthrough": "fallthrough",
	"type":        "local type declarations",
	"import":      "import",
	"package":     "package",
	"chan":        "channels",
}

func (p *clientParser) parseStmt() (cNode, error) {
	tok := p.peek()
	if tok.Kind == tkIdent {
		switch tok.Val {
		case "return":
			p.next()
			if nt := p.peek(); nt.Val == "}" || nt.Val == ";" || nt.Kind == tkEOF || nt.NL {
				return &cReturn{Offset: tok.Offset}, nil
			}
			v, err := p.parseExpr()
			if err != nil {
				return nil, err
			}
			if p.peek().Val == "," {
				return nil, p.errAt(p.peek(), "returning multiple values is not supported in browser code")
			}
			return &cReturn{Value: v, Offset: tok.Offset}, nil
		case "debugger":
			p.next()
			return &cDebugger{Offset: tok.Offset}, nil
		case "if":
			return p.parseIfStmt()
		case "for":
			return p.parseForStmt()
		case "switch":
			return p.parseSwitchStmt()
		case "var", "const":
			return p.parseVarDecl()
		case "break", "continue":
			p.next()
			if nt := p.peek(); nt.Kind == tkIdent && !nt.NL {
				return nil, p.errAt(nt, "labeled %s is not supported in browser code", tok.Val)
			}
			return &cBranch{Kind: tok.Val, Offset: tok.Offset}, nil
		}
		if what, bad := unsupportedStmtKeywords[tok.Val]; bad {
			return nil, p.errAt(tok, "%s (%q) is not supported in browser code", what, tok.Val)
		}
	}
	if tok.Val == "{" {
		return nil, p.errAt(tok, "nested blocks `{ ... }` are not supported in browser code")
	}
	return p.parseSimpleStmt()
}

// parseSimpleStmt parses an expression statement, assignment, inc/dec or tuple assignment.
func (p *clientParser) parseSimpleStmt() (cNode, error) {
	tok := p.peek()
	first, err := p.parseExpr()
	if err != nil {
		return nil, err
	}
	if p.peek().Val == "," {
		if _, isAssign := first.(*cAssign); !isAssign {
			targets := []cNode{first}
			for p.peek().Val == "," {
				p.next()
				t, err := p.parseTernary()
				if err != nil {
					return nil, err
				}
				targets = append(targets, t)
			}
			opTok := p.next()
			if opTok.Val != "=" && opTok.Val != ":=" {
				return nil, p.errAt(opTok, "expected = or := after %d assignment targets, got %q", len(targets), opTok.Val)
			}
			for _, t := range targets {
				if !isAssignable(t) {
					return nil, p.errAt(tok, "cannot assign to this expression")
				}
				if _, isID := t.(*cIdent); !isID && opTok.Val == ":=" {
					return nil, p.errAt(tok, "non-name on left side of :=")
				}
			}
			var values []cNode
			for {
				v, err := p.parseExpr()
				if err != nil {
					return nil, err
				}
				values = append(values, v)
				if p.peek().Val != "," {
					break
				}
				p.next()
			}
			if len(values) != len(targets) {
				single := false
				if len(values) == 1 {
					switch v := values[0].(type) {
					case *cCall, *cIndex:
						single = true // f() returning several values, or the comma-ok form m[k]
					case *cUnary:
						single = v.Op == "await"
					}
				}
				if !single {
					return nil, p.errAt(opTok, "assignment mismatch: %d variables but %d values", len(targets), len(values))
				}
			}
			return &cMultiAssign{Op: opTok.Val, Targets: targets, Values: values, Offset: opTok.Offset}, nil
		}
	}
	switch x := first.(type) {
	case *cAssign:
		if !isAssignable(x.Target) {
			return nil, p.errAt(tok, "cannot assign to this expression")
		}
		return first, nil
	case *cCall, *cIncDec:
		return first, nil
	case *cUnary:
		if x.Op == "await" {
			return first, nil
		}
	case *cIdent:
		return nil, p.errAt(tok, "%q is not a statement (unsupported Go syntax in browser code?)", x.Name)
	}
	return nil, p.errAt(tok, "expression is not a statement (only calls, assignments and ++/-- can stand alone)")
}

func isHexDigit(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

func isAssignable(n cNode) bool {
	switch n.(type) {
	case *cIdent, *cMember, *cIndex:
		return true
	}
	return false
}

// parseVarDecl parses `var a, b T = x, y` / `const c = v` (grouped `var ( ... )` is rejected).
func (p *clientParser) parseVarDecl() (cNode, error) {
	kw := p.next()
	if p.peek().Val == "(" {
		return nil, p.errAt(p.peek(), "grouped %s ( ... ) declarations are not supported in browser code; declare one per line", kw.Val)
	}
	decl := &cVarDecl{Const: kw.Val == "const", Offset: kw.Offset}
	for {
		nt := p.next()
		if nt.Kind != tkIdent {
			return nil, p.errAt(nt, "expected a name after %s, got %q", kw.Val, nt.Val)
		}
		decl.Names = append(decl.Names, nt.Val)
		if p.peek().Val != "," {
			break
		}
		p.next()
	}
	if pk := p.peek(); pk.Val != "=" && pk.Val != ";" && pk.Val != "}" && pk.Kind != tkEOF && !pk.NL {
		decl.Type = p.parseTypeText()
	}
	if p.peek().Val == "=" {
		p.next()
		for {
			v, err := p.parseExpr()
			if err != nil {
				return nil, err
			}
			decl.Values = append(decl.Values, v)
			if p.peek().Val != "," {
				break
			}
			p.next()
		}
		if len(decl.Values) != len(decl.Names) && len(decl.Values) != 1 {
			return nil, p.errAt(kw, "assignment mismatch: %d variables but %d values", len(decl.Names), len(decl.Values))
		}
	} else if decl.Type == "" {
		return nil, p.errAt(kw, "%s declaration needs a type or a value", kw.Val)
	}
	if decl.Const && len(decl.Values) == 0 {
		return nil, p.errAt(kw, "missing value in const declaration")
	}
	return decl, nil
}

// parseHeaderStmt parses an optional `init;` before an if/switch condition, with struct literals disabled.
func (p *clientParser) parseHeaderStmt() cNode {
	saved := p.pos
	if p.peek().Val == "{" || p.peek().Val == ";" {
		if p.peek().Val == ";" {
			p.next()
		}
		return nil
	}
	st, err := p.parseSimpleStmt()
	if err == nil && p.peek().Val == ";" {
		p.next()
		return st
	}
	p.pos = saved
	return nil
}

func (p *clientParser) parseIfStmt() (*cIf, error) {
	ifTok := p.next() // 'if'
	prevNoLit := p.noStructLit
	p.noStructLit = true
	init := p.parseHeaderStmt()
	cond, err := p.parseExpr()
	p.noStructLit = prevNoLit
	if err != nil {
		return nil, err
	}
	thenStmts, err := p.parseBlock()
	if err != nil {
		return nil, err
	}
	var elseStmts []cNode
	if p.peek().Kind == tkIdent && p.peek().Val == "else" {
		p.next()
		if p.peek().Kind == tkIdent && p.peek().Val == "if" {
			nested, err := p.parseIfStmt()
			if err != nil {
				return nil, err
			}
			elseStmts = []cNode{nested}
		} else {
			elseStmts, err = p.parseBlock()
			if err != nil {
				return nil, err
			}
		}
	}
	return &cIf{Init: init, Cond: cond, Then: thenStmts, Else: elseStmts, Offset: ifTok.Offset}, nil
}

// parseSwitchStmt parses `switch [init;] [tag] { case a, b: ... default: ... }`.
func (p *clientParser) parseSwitchStmt() (*cSwitch, error) {
	swTok := p.next() // 'switch'
	sw := &cSwitch{Offset: swTok.Offset}
	prevNoLit := p.noStructLit
	p.noStructLit = true
	init := p.parseHeaderStmt()
	sw.Init = init
	if p.peek().Val != "{" {
		tag, err := p.parseExpr()
		if err != nil {
			p.noStructLit = prevNoLit
			return nil, err
		}
		sw.Tag = tag
	}
	p.noStructLit = prevNoLit
	if err := p.expect("{"); err != nil {
		return nil, err
	}
	seenDefault := false
	for p.peek().Val != "}" && p.peek().Kind != tkEOF {
		ct := p.next()
		var cs cCase
		cs.Offset = ct.Offset
		switch ct.Val {
		case "case":
			for {
				e, err := p.parseExpr()
				if err != nil {
					return nil, err
				}
				cs.Exprs = append(cs.Exprs, e)
				if p.peek().Val != "," {
					break
				}
				p.next()
			}
		case "default":
			if seenDefault {
				return nil, p.errAt(ct, "multiple defaults in switch")
			}
			seenDefault = true
			cs.Default = true
		default:
			return nil, p.errAt(ct, "expected case or default in switch, got %q", ct.Val)
		}
		if err := p.expect(":"); err != nil {
			return nil, err
		}
		for p.peek().Val != "case" && p.peek().Val != "default" && p.peek().Val != "}" && p.peek().Kind != tkEOF {
			if p.peek().Val == ";" {
				p.next()
				continue
			}
			st, err := p.parseStmt()
			if err != nil {
				return nil, err
			}
			cs.Body = append(cs.Body, st)
			switch nt := p.peek(); {
			case nt.Val == ";":
				p.next()
			case nt.Val == "}" || nt.Kind == tkEOF || nt.NL:
			default:
				return nil, p.errAt(nt, "unexpected %q after statement", nt.Val)
			}
		}
		sw.Cases = append(sw.Cases, cs)
	}
	if err := p.expect("}"); err != nil {
		return nil, err
	}
	return sw, nil
}

func (p *clientParser) parseForStmt() (cNode, error) {
	forTok := p.next() // 'for'
	// Check for `for k, v := range iter` or `for i := range iter`
	saved := p.pos
	if p.peek().Kind == tkIdent {
		first := p.next().Val
		second := ""
		if p.peek().Val == "," && p.peekAt(1).Kind == tkIdent {
			p.next()
			second = p.next().Val
		}
		if (p.peek().Val == ":=" || p.peek().Val == "=") && p.peekAt(1).Kind == tkIdent && p.peekAt(1).Val == "range" {
			p.next() // := or =
			p.next() // range
			prevNoLit := p.noStructLit
			p.noStructLit = true
			iter, err := p.parseExpr()
			p.noStructLit = prevNoLit
			if err != nil {
				return nil, err
			}
			body, err := p.parseBlock()
			if err != nil {
				return nil, err
			}
			return &cForRange{Key: first, Val: second, Iter: iter, Body: body, Offset: forTok.Offset}, nil
		}
	}
	p.pos = saved

	if p.peek().Val == "range" {
		// for range n { ... } / for range xs { ... }
		p.next()
		prevNoLit := p.noStructLit
		p.noStructLit = true
		iter, err := p.parseExpr()
		p.noStructLit = prevNoLit
		if err != nil {
			return nil, err
		}
		body, err := p.parseBlock()
		if err != nil {
			return nil, err
		}
		return &cForRange{Key: "_", Iter: iter, Body: body, Offset: forTok.Offset}, nil
	}

	if p.peek().Val == "{" {
		body, err := p.parseBlock()
		if err != nil {
			return nil, err
		}
		return &cFor{Body: body, Offset: forTok.Offset}, nil
	}

	prevNoLit := p.noStructLit
	p.noStructLit = true
	firstExpr, err := p.parseExpr()
	if err != nil {
		p.noStructLit = prevNoLit
		return nil, err
	}
	if p.peek().Val == ";" {
		p.next()
		var cond, post cNode
		if p.peek().Val != ";" {
			cond, err = p.parseExpr()
			if err != nil {
				p.noStructLit = prevNoLit
				return nil, err
			}
		}
		if err := p.expect(";"); err != nil {
			p.noStructLit = prevNoLit
			return nil, err
		}
		if p.peek().Val != "{" {
			post, err = p.parseExpr()
			if err != nil {
				p.noStructLit = prevNoLit
				return nil, err
			}
		}
		p.noStructLit = prevNoLit
		body, err := p.parseBlock()
		if err != nil {
			return nil, err
		}
		return &cFor{Init: firstExpr, Cond: cond, Post: post, Body: body, Offset: forTok.Offset}, nil
	}
	p.noStructLit = prevNoLit
	body, err := p.parseBlock()
	if err != nil {
		return nil, err
	}
	return &cFor{Cond: firstExpr, Body: body, Offset: forTok.Offset}, nil
}
