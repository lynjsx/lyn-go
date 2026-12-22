package compiler

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"math"
	"strconv"
	"strings"
)

// jsReserved are JS reserved words (and globals that can't be rebound) that are valid Go identifiers.
var jsReserved = map[string]bool{
	"arguments": true, "await": true, "catch": true, "class": true, "debugger": true, "delete": true, "do": true,
	"enum": true, "eval": true, "export": true, "extends": true, "finally": true, "function": true, "implements": true,
	"in": true, "instanceof": true, "let": true, "new": true, "null": true, "private": true, "protected": true,
	"public": true, "static": true, "super": true, "this": true, "throw": true, "try": true, "typeof": true,
	"undefined": true, "void": true, "while": true, "with": true, "yield": true, "NaN": true, "Infinity": true,
}

// typeAsyncFunc marks a local func value that calls the server (calls to it are awaited).
const typeAsyncFunc = "func async"

// jsName is the JS identifier used for a Go local variable.
func jsName(name string) string {
	if jsReserved[name] {
		return name + "$"
	}
	return name
}

// stdlibTwoValue maps Go stdlib functions returning (T, error) to __pe.go helpers returning [value, err].
var stdlibTwoValue = map[string]string{
	"strconv.Atoi":       "strconv_Atoi2",
	"strconv.ParseInt":   "strconv_ParseInt2",
	"strconv.ParseFloat": "strconv_ParseFloat2",
	"strconv.ParseBool":  "strconv_ParseBool2",
}

func (c *ClientCompileContext) declare(name, typ string) {
	c.localVars[name] = true
	delete(c.topNames, name)
	delete(c.blockLocals, name)
	delete(c.hiddenNames, name)
	delete(c.vars, name)
	if c.localTypes == nil {
		c.localTypes = make(map[string]string)
	}
	c.localTypes[name] = typ
	if c.blockDecl == nil {
		c.blockDecl = make(map[string]bool)
	}
	c.blockDecl[name] = true
}

// absorb merges the bookkeeping of a nested scope back into c.
func (c *ClientCompileContext) absorb(sub *ClientCompileContext) {
	if sub.NeedAsync {
		c.NeedAsync = true
	}
	c.SiteCounter = sub.SiteCounter
}

// emitBlock compiles statements in a nested block scope.
func (c *ClientCompileContext) emitBlock(stmts []cNode) (string, error) {
	sub := c.cloneScope(c.Mode)
	sub.NeedAsync = false
	out, err := sub.emitStmts(stmts)
	c.absorb(sub)
	return out, err
}

// emitBranch compiles a block that runs where st is reached (nil: unknown).
func (c *ClientCompileContext) emitBranch(st *flowState, ends **flowState, stmts []cNode) (out string, err error) {
	c.branch(st, ends, func() { out, err = c.emitBlock(stmts) })
	return out, err
}

func (c *ClientCompileContext) emitStmts(stmts []cNode) (string, error) {
	var parts []string
	for _, st := range stmts {
		s, err := c.emitFollowed(st)
		if err != nil {
			return "", err
		}
		if s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, " "), nil
}

// emitFollowed compiles a statement; one of a function the browser calls while it renders is followed as those of the
// component are (see value.go).
func (c *ClientCompileContext) emitFollowed(st cNode) (string, error) {
	if c.leaf || !c.splits() {
		return c.emitStmt(st)
	}
	fl, vars := c.flow, copyNames(c.vars)
	path, ahead := fl.path, fl.ahead
	fl.path, fl.ahead = fl.fs.and(path, fl.state.reach), fl.fs.and(ahead, fl.state.reach)
	held := map[string]*value{}
	c.conds, c.held = c.values([]cNode{st}, held), held
	js, err := c.emitStmt(st)
	c.conds, c.held = nil, nil
	for _, name := range cAssigned(st) {
		if c.blockDecl[name] && c.vars[name] == "" {
			c.vars[name] = fmt.Sprintf("%s@%d", name, nodeOffset(st))
		} else if vars[name] != "" {
			c.vars[name] = vars[name]
		}
		c.hold(name, held[name], "")
	}
	fl.path, fl.ahead = path, ahead
	return js, err
}

// cAssigned returns the names a statement without statements of its own gives a value.
func cAssigned(st cNode) []string {
	var out []string
	switch x := st.(type) {
	case *cAssign:
		out = append(out, cRootName(x.Target))
	case *cIncDec:
		out = append(out, cRootName(x.Target))
	case *cMultiAssign:
		for _, t := range x.Targets {
			out = append(out, cRootName(t))
		}
	case *cVarDecl:
		out = append(out, x.Names...)
	}
	return out
}

// cAssignedIn returns every name code gives a value.
func cAssignedIn(nodes []cNode) []string {
	var out []string
	for _, n := range nodes {
		if n != nil {
			out = append(append(out, cAssigned(n)...), cAssignedIn(cNodeChildren(n))...)
		}
	}
	return out
}

func (c *ClientCompileContext) emitStmt(st cNode) (string, error) {
	switch n := st.(type) {
	case *cReturn:
		if n.Value == nil {
			c.leave("return")
			return c.mark(n.Offset) + "return;", nil
		}
		v, err := c.emitNode(n.Value, false)
		if err != nil {
			return "", err
		}
		c.leave("return")
		return c.mark(n.Offset) + "return " + v + ";", nil
	case *cDebugger:
		if c.EmitSourceMarks {
			return "\x01debugger\x02", nil
		}
		return "", nil
	case *cBranch:
		c.leave(n.Kind)
		return c.mark(n.Offset) + n.Kind + ";", nil
	case *cIf:
		sub := c
		if n.Init != nil {
			sub = c.cloneScope(c.Mode)
			sub.NeedAsync = false
		}
		initJS := ""
		if n.Init != nil {
			s, err := sub.emitStmt(n.Init)
			if err != nil {
				return "", err
			}
			initJS = s
		}
		cond, yes, no, err := sub.emitCond(n.Cond)
		if err != nil {
			return "", err
		}
		if c.Mode == ModeHandler {
			yes, no = nil, nil
		}
		var ends *flowState
		thenJS, err := sub.emitBranch(yes, &ends, n.Then)
		if err != nil {
			return "", err
		}
		out := fmt.Sprintf("%sif(__pe.go.bool(%s)){%s}", c.mark(n.Offset), cond, thenJS)
		elseJS, err := sub.emitBranch(no, &ends, n.Else)
		if err != nil {
			return "", err
		}
		if len(n.Else) > 0 {
			out += "else{" + elseJS + "}"
		}
		if n.Init != nil {
			c.absorb(sub)
			out = "{" + initJS + " " + out + "}"
		}
		return out, nil
	case *cFor:
		sub := c.cloneScope(c.Mode)
		sub.NeedAsync = false
		exit := c.enterLoop(cAssignedIn(append([]cNode{n.Post}, n.Body...)), true)
		defer func() { c.leaveLoop(exit, cAssignedIn([]cNode{n.Post})) }()
		var initJS, condJS, postJS string
		var err error
		if n.Init != nil {
			initJS, err = sub.emitNode(n.Init, false)
			if err != nil {
				return "", err
			}
		}
		if n.Cond != nil {
			condJS, err = sub.emitNode(n.Cond, false)
			if err != nil {
				return "", err
			}
		}
		if n.Post != nil {
			postJS, err = sub.emitNode(n.Post, false)
			if err != nil {
				return "", err
			}
		}
		bodyJS, err := sub.emitBlock(n.Body)
		if err != nil {
			return "", err
		}
		c.absorb(sub)
		return fmt.Sprintf("%sfor(%s;%s;%s){%s}", c.mark(n.Offset), initJS, condJS, postJS, bodyJS), nil
	case *cForRange:
		sub := c.cloneScope(c.Mode)
		sub.NeedAsync = false
		exit := c.enterLoop(cAssignedIn(n.Body), true)
		defer func() { c.leaveLoop(exit, nil) }()
		head, err := sub.emitRangeHeader(n)
		if err != nil {
			return "", err
		}
		sub.blockDecl = map[string]bool{}
		bodyJS, err := sub.emitStmts(n.Body)
		if err != nil {
			return "", err
		}
		c.absorb(sub)
		return head + "{" + bodyJS + "}", nil
	case *cSwitch:
		return c.emitSwitch(n)
	case *cMultiAssign:
		s, err := c.emitMultiAssign(n)
		if err != nil {
			return "", err
		}
		return c.mark(n.Offset) + s, nil
	case *cVarDecl:
		s, err := c.emitVarDecl(n)
		if err != nil {
			return "", err
		}
		return c.mark(n.Offset) + s, nil
	default:
		c.stmtCall, _ = st.(*cCall)
		exprJS, err := c.emitNode(st, false)
		c.stmtCall = nil
		if err != nil {
			return "", err
		}
		return c.mark(nodeOffset(st)) + exprJS + ";", nil
	}
}

// emitRangeHeader compiles the `for(const [k,v] of ...)` of a range loop and declares its variables.
func (c *ClientCompileContext) emitRangeHeader(n *cForRange) (string, error) {
	iterJS, err := c.emitNode(n.Iter, false)
	if err != nil {
		return "", err
	}
	iterType := c.typeOf(n.Iter)
	kName := n.Key
	vName := n.Val
	if kName == "" || kName == "_" {
		kName = "_k"
	}
	// maps.Keys(m) and maps.Values(m) are iterators (iter.Seq) in Go: ranging over one yields its keys or
	// values, not an index (the browser has them as an array)
	seq := false
	if call, ok := n.Iter.(*cCall); ok && (vName == "" || vName == "_") {
		if q := qualName(call.Callee); (q == "maps.Keys" || q == "maps.Values") && !c.localVars["maps"] {
			seq = true
		}
	}
	if seq {
		c.declare(kName, typeElem(iterType))
		return fmt.Sprintf("%sfor(const %s of %s)", c.mark(n.Offset), jsName(kName), iterJS), nil
	}
	c.declare(kName, typeKey(iterType))
	entries := "__pe.go.entries(" + iterJS + ")"
	if kind := mapKeyKind(iterType); kind != "" {
		entries = "__pe.go.entries(" + iterJS + "," + strconv.Quote(kind) + ")" // a JS object's keys are strings
	}
	if vName == "" || vName == "_" {
		return fmt.Sprintf("%sfor(const [%s] of %s)", c.mark(n.Offset), jsName(kName), entries), nil
	}
	c.declare(vName, typeRangeValue(iterType))
	return fmt.Sprintf("%sfor(const [%s,%s] of %s)", c.mark(n.Offset), jsName(kName), jsName(vName), entries), nil
}

// emitSwitch compiles a Go switch into a JS `switch(true)` whose cases test Go equality (no fallthrough).
func (c *ClientCompileContext) emitSwitch(n *cSwitch) (string, error) {
	sub := c.cloneScope(c.Mode)
	sub.NeedAsync = false
	var b strings.Builder
	b.WriteString(c.mark(n.Offset) + "{")
	if n.Init != nil {
		s, err := sub.emitStmt(n.Init)
		if err != nil {
			return "", err
		}
		b.WriteString(s + " ")
	}
	tagVar := ""
	if n.Tag != nil {
		tagJS, err := sub.emitNode(n.Tag, false)
		if err != nil {
			return "", err
		}
		tagVar = fmt.Sprintf("__sw%d", n.Offset)
		b.WriteString(fmt.Sprintf("const %s=%s; ", tagVar, tagJS))
	}
	b.WriteString("switch(true){")
	var from, ends *flowState
	if c.splits() {
		from = c.flow.state
	}
	none := true
	exit := c.enterLoop(nil, false)
	defer func() { c.leaveLoop(exit, nil) }()
	for _, cs := range n.Cases { // (a default case is compiled as if it could always run: a later case may match)
		var yes *flowState
		if cs.Default {
			b.WriteString("default:")
		} else {
			conds := make([]string, len(cs.Exprs))
			for i, e := range cs.Exprs {
				ej, err := sub.emitNode(e, false)
				if err != nil {
					return "", err
				}
				if from != nil {
					cond := e
					if n.Tag != nil {
						cond = &cBinary{Op: "==", Left: n.Tag, Right: e}
					}
					this := sub.narrow(from, sub.splitKnown(cond), true)
					if yes == nil {
						yes = this
					} else {
						yes = yes.merge(c.flow.fs, this)
					}
				}
				if tagVar != "" {
					conds[i] = fmt.Sprintf("__pe.go.eq(%s,%s)", tagVar, ej)
				} else {
					conds[i] = "__pe.go.bool(" + ej + ")"
				}
			}
			b.WriteString("case " + strings.Join(conds, "||") + ":")
		}
		if cs.Default {
			yes, none = from, false
		}
		body, err := sub.emitBranch(yes, &ends, cs.Body)
		if err != nil {
			return "", err
		}
		b.WriteString("{" + body + " break;}")
	}
	if none {
		c.branch(from, &ends, func() {})
	}
	b.WriteString("}}")
	c.absorb(sub)
	return b.String(), nil
}

// emitVarDecl compiles `var x T [= v]` / `const x = v` (zero values follow Go).
func (c *ClientCompileContext) emitVarDecl(n *cVarDecl) (string, error) {
	declType := ""
	if n.Type != "" {
		declType = c.canonHere(n.Type)
	}
	kw := "let"
	if n.Const {
		kw = "const"
	}
	if len(n.Values) == 1 && len(n.Names) > 1 {
		return c.emitMultiAssign(&cMultiAssign{Op: ":=", Targets: identNodes(n.Names, n.Offset), Values: n.Values, Offset: n.Offset})
	}
	vals := make([]string, len(n.Names))
	types := make([]string, len(n.Names))
	for i := range n.Names {
		t := declType
		if i < len(n.Values) {
			v, err := c.emitNode(n.Values[i], false)
			if err != nil {
				return "", err
			}
			vals[i] = v
			if t == "" {
				t = defaultType(c.typeOf(n.Values[i]))
			}
		} else {
			vals[i] = c.zeroJS(t, 0)
		}
		types[i] = t
	}
	parts := make([]string, 0, len(n.Names))
	for i, name := range n.Names {
		if name == "_" {
			parts = append(parts, vals[i]+";")
			continue
		}
		c.declare(name, types[i])
		if c.leaf {
			mark := letMark(name)
			if n.Const {
				mark = letMark("!" + name)
			}
			parts = append(parts, mark+vals[i]+";")
			continue
		}
		parts = append(parts, fmt.Sprintf("%s %s = %s;", kw, jsName(name), vals[i]))
	}
	return strings.Join(parts, " "), nil
}

func identNodes(names []string, off int) []cNode {
	out := make([]cNode, len(names))
	for i, n := range names {
		out[i] = &cIdent{Name: n, Offset: off}
	}
	return out
}

// multiTargets prepares the left-hand side of a tuple assignment: JS lvalues ("" for `_`), a `let` prelude for
// names := declares, and a function recording the declared names' types.
func (c *ClientCompileContext) multiTargets(n *cMultiAssign, types []string) ([]string, string, error) {
	lvals := make([]string, len(n.Targets))
	var fresh []string
	for i, t := range n.Targets {
		if id, ok := t.(*cIdent); ok && id.Name == "_" {
			continue
		}
		if n.Op == ":=" {
			id := t.(*cIdent)
			if !c.blockDecl[id.Name] || !c.localVars[id.Name] {
				fresh = append(fresh, id.Name)
			}
			typ := ""
			if i < len(types) {
				typ = defaultType(types[i])
			}
			c.declare(id.Name, typ)
			lvals[i] = jsName(id.Name)
			continue
		}
		lv, err := c.emitTarget(t, true)
		if err != nil {
			return nil, "", err
		}
		lvals[i] = lv
	}
	prelude := ""
	if len(fresh) > 0 {
		names := make([]string, len(fresh))
		for i, f := range fresh {
			names[i] = jsName(f)
		}
		prelude = "let " + strings.Join(names, ",") + "; "
		if c.leaf {
			prelude = "\x05" + strings.Join(names, ",") + "\x04"
		}
	}
	return lvals, prelude, nil
}

// emitTarget compiles the target of an assignment. A variable that gets a new value (plain) isn't read by it.
func (c *ClientCompileContext) emitTarget(t cNode, plain bool) (string, error) {
	if _, isName := t.(*cIdent); !isName || !plain || c.flow == nil {
		return c.emitNode(t, true)
	}
	fl := c.flow
	reads, now := fl.reads, fl.now
	fl.reads, fl.now = needs{}, map[string]bool{}
	js, err := c.emitNode(t, true)
	fl.reads, fl.now = reads, now
	return js, err
}

// emitMultiAssign compiles Go tuple assignments: parallel `a, b = b, a`, two-value RPC calls with Go-style
// errors (`res, err := Save(x)`), stdlib (value, error) helpers and comma-ok map reads (`v, ok := m[k]`).
func (c *ClientCompileContext) emitMultiAssign(n *cMultiAssign) (string, error) {
	errAt := func(msg string, sug ...string) error {
		return NewError(c.Unit.File, c.Unit.Original, n.Offset, msg, sug...)
	}
	if len(n.Values) == len(n.Targets) {
		vals := make([]string, len(n.Values))
		types := make([]string, len(n.Values))
		for i, v := range n.Values {
			if call, ok := v.(*cCall); ok && c.Mode == ModeHandler {
				if fn := c.resolveUserFunc(call); fn != nil {
					if rs := funcResultTypes(fn); len(rs) > 1 {
						return "", errAt(fmt.Sprintf("%s() returns %d values; assign them on their own line (`a, err := %s(...)`)", fn.Name, len(rs), fn.Name))
					}
				}
			}
			js, err := c.emitNode(v, false)
			if err != nil {
				return "", err
			}
			vals[i] = js
			types[i] = c.typeOf(v)
		}
		lvals, prelude, err := c.multiTargets(n, types)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("%s[%s] = [%s];", prelude, strings.Join(lvals, ","), strings.Join(vals, ",")), nil
	}

	rhs := n.Values[0]
	switch v := rhs.(type) {
	case *cIndex:
		if len(n.Targets) != 2 {
			return "", errAt(fmt.Sprintf("assignment mismatch: %d variables but a map index yields 2 values", len(n.Targets)))
		}
		objJS, err := c.emitNode(v.Obj, false)
		if err != nil {
			return "", err
		}
		keyJS, err := c.emitNode(v.Key, false)
		if err != nil {
			return "", err
		}
		keyJS = c.safeMapKey(v.Key, keyJS)
		objType := c.typeOf(v.Obj)
		zero := c.inferMapZero(v.Obj)
		if zero == "" {
			zero = c.zeroJS(typeElem(objType), 0)
		}
		lvals, prelude, err := c.multiTargets(n, []string{typeElem(objType), "bool"})
		if err != nil {
			return "", err
		}
		m, k, ok := fmt.Sprintf("__m%d", n.Offset), fmt.Sprintf("__k%d", n.Offset), fmt.Sprintf("__ok%d", n.Offset)
		var b strings.Builder
		b.WriteString(prelude)
		b.WriteString(fmt.Sprintf("{const %s=%s,%s=%s,%s=__pe.go.has(%s,%s);", m, objJS, k, keyJS, ok, m, k))
		if lvals[0] != "" {
			b.WriteString(fmt.Sprintf("%s=%s?%s[%s]:%s;", lvals[0], ok, m, k, zero))
		}
		if lvals[1] != "" {
			b.WriteString(fmt.Sprintf("%s=%s;", lvals[1], ok))
		}
		b.WriteString("}")
		return b.String(), nil
	case *cCall:
		q := qualName(v.Callee)
		if helper, ok := stdlibTwoValue[q]; ok && !c.localVars[strings.Split(q, ".")[0]] {
			if len(n.Targets) != 2 {
				return "", errAt(fmt.Sprintf("assignment mismatch: %d variables but %s returns 2 values", len(n.Targets), q))
			}
			args, err := c.emitArgs(v.Args)
			if err != nil {
				return "", err
			}
			lvals, prelude, err := c.multiTargets(n, []string{stdlibResultTypes[q], "error"})
			if err != nil {
				return "", err
			}
			return fmt.Sprintf("%s[%s] = __pe.go.%s(%s);", prelude, strings.Join(lvals, ","), helper, strings.Join(args, ",")), nil
		}
		fn := c.resolveUserFunc(v)
		if fn == nil {
			return "", errAt("multi-value assignment from this call is not supported in browser code",
				"Browser code supports `res, err := ServerFunc(...)`, `n, err := strconv.Atoi(s)` and `v, ok := m[key]`.")
		}
		rs := funcResultTypes(fn)
		if len(rs) != len(n.Targets) {
			return "", errAt(fmt.Sprintf("assignment mismatch: %d variables but %s() returns %d values", len(n.Targets), fn.Name, len(rs)))
		}
		if c.Mode != ModeHandler {
			return "", errAt(fmt.Sprintf("%s() returns %d values; multi-value calls are only supported in event handlers", fn.Name, len(rs)))
		}
		callJS, err := c.emitNode(v, false)
		if err != nil {
			return "", err
		}
		lvals, prelude, err := c.multiTargets(n, rs)
		if err != nil {
			return "", err
		}
		if rs[len(rs)-1] != "error" {
			return fmt.Sprintf("%s[%s] = %s;", prelude, strings.Join(lvals, ","), callJS), nil
		}
		if len(rs) != 2 {
			return "", errAt(fmt.Sprintf("%s() returns %d values; browser code supports (value, error) results", fn.Name, len(rs)))
		}
		x := fmt.Sprintf("__x%d", n.Offset)
		var ok, bad strings.Builder
		if lvals[0] != "" {
			ok.WriteString(fmt.Sprintf("%s=%s;", lvals[0], callJS))
			bad.WriteString(fmt.Sprintf("%s=%s;", lvals[0], c.zeroJS(rs[0], 0)))
		} else {
			ok.WriteString(callJS + ";")
		}
		if lvals[1] != "" {
			ok.WriteString(lvals[1] + "=null;")
			bad.WriteString(fmt.Sprintf("%s=__pe.go.err(%s);", lvals[1], x))
		}
		return fmt.Sprintf("%stry{%s}catch(%s){%s}", prelude, ok.String(), x, bad.String()), nil
	}
	return "", errAt("multi-value assignment from this expression is not supported in browser code")
}

func (c *ClientCompileContext) emitNode(node cNode, isLValue bool) (string, error) {
	if name := c.conds[node]; name != "" {
		delete(c.conds, node)
		js, v, err := c.emitValue(node)
		name, fresh := strings.CutPrefix(name, ":")
		if v != nil && v.consts["nil"] != nil && constKey(node) == "" && !fresh && c.identType(name) != c.typeOf(node) {
			v = c.flow.fs.either(v, &value{any: v.consts["nil"]}) // an interface holding a nil pointer isn't nil
		}
		c.held[name] = v
		return js, err
	}
	switch n := node.(type) {
	case *cLit:
		if n.Kind == "str" {
			return goStringToJS(n.Raw), nil
		}
		if n.Kind == "num" {
			if big, ok := unsafeIntLiteral(n.Raw); ok {
				return strconv.Quote(big), nil // beyond ±2^53: an exact decimal string, like values from the server
			}
		}
		if n.Kind == "num" && len(n.Raw) > 1 && n.Raw[0] == '0' && n.Raw[1] >= '0' && n.Raw[1] <= '9' {
			// Go octal literal 0755 -> JS 0o755
			return "0o" + strings.TrimLeft(n.Raw, "0"), nil
		}
		return n.Raw, nil

	case *cIdent:
		return c.emitIdent(n, isLValue)

	case *cUnary:
		if n.Op == "!" && c.splits() {
			if tree := c.splitCond(n); tree.op == '!' && tree.split() {
				return c.emitTree(tree)
			}
		}
		x, err := c.emitNode(n.X, false)
		if err != nil {
			return "", err
		}
		if n.Op == "await" {
			c.NeedAsync = true
			return "(await " + x + ")", nil
		}
		if n.Op == "!" {
			return "(!__pe.go.bool(" + x + "))", nil
		}
		if n.Op == "-" && is64BitInt(c.typeOf(n.X)) {
			return fmt.Sprintf("__pe.go.i64(\"-\",0,%s)", x), nil
		}
		if n.Op == "^" {
			return fmt.Sprintf("__pe.go.bit(\"~\",%s,0,%q)", x, c.bitType("~", n.X, nil)), nil
		}
		return "(" + n.Op + x + ")", nil

	case *cBinary:
		if f, ok := constFloat(n); ok {
			return f, nil
		}
		if n.Op == "&&" && containsJSX(n.Right) {
			// {cond && <el>} renders <el> or nothing, as on the server (DesugarGoExpr), not a bool
			cond, yes, _, err := c.emitCond(n.Left)
			if err != nil {
				return "", err
			}
			r, err := c.under(yes, func() (string, error) { return c.emitNode(n.Right, false) })
			return fmt.Sprintf("(__pe.go.bool(%s)?(%s):null)", cond, r), err
		}
		if (n.Op == "&&" || n.Op == "||") && c.splits() {
			if tree := c.splitCond(n); tree.split() {
				return c.emitTree(tree)
			}
		}
		l, err := c.emitNode(n.Left, false)
		if err != nil {
			return "", err
		}
		r, err := c.emitNode(n.Right, false)
		if err != nil {
			return "", err
		}
		if bitwiseOps[n.Op] {
			return fmt.Sprintf("__pe.go.bit(%q,%s,%s,%q)", n.Op, l, r, c.bitType(n.Op, n.Left, n.Right)), nil
		}
		if op, ok := c.int64Op(n.Op, n.Left, n.Right); ok {
			if strings.HasPrefix(op, "cmp") {
				return fmt.Sprintf("(__pe.go.i64cmp(%s,%s) %s 0)", l, r, n.Op), nil
			}
			return fmt.Sprintf("__pe.go.i64(%q,%s,%s)", op, l, r), nil
		}
		if t := c.sizedInt(n.Op, n.Left, n.Right); t != "" {
			inner := fmt.Sprintf("(%s %s %s)", l, n.Op, r)
			if n.Op == "/" {
				inner = fmt.Sprintf("__pe.go.idiv(%s,%s)", l, r)
			}
			return fmt.Sprintf("__pe.go.conv(%s,%q)", inner, t), nil
		}
		switch n.Op {
		case "<", "<=", ">", ">=":
			// Go orders strings by their bytes; JS's < by UTF-16 code units (which differs past U+FFFF)
			if c.typeOf(n.Left) == "string" || c.typeOf(n.Right) == "string" {
				return fmt.Sprintf("(__pe.go.cmpStr(%s,%s) %s 0)", l, r, n.Op), nil
			}
		case "==":
			return fmt.Sprintf("__pe.go.eq(%s,%s)", l, r), nil
		case "!=":
			return fmt.Sprintf("(!__pe.go.eq(%s,%s))", l, r), nil
		case "+":
			return fmt.Sprintf("__pe.go.add(%s,%s)", l, r), nil
		case "&&":
			return fmt.Sprintf("(__pe.go.bool(%s)&&__pe.go.bool(%s))", l, r), nil
		case "||":
			return fmt.Sprintf("(__pe.go.bool(%s)||__pe.go.bool(%s))", l, r), nil
		case "/":
			if c.isIntDivision(n.Left, n.Right) {
				return fmt.Sprintf("__pe.go.idiv(%s,%s)", l, r), nil
			}
		}
		return fmt.Sprintf("(%s %s %s)", l, n.Op, r), nil

	case *cTernary:
		return c.emitChoice(n.Cond, n.Then, n.Else)

	case *cMember:
		obj, err := c.emitNode(n.Obj, false)
		if err != nil {
			return "", err
		}
		prop := c.mapFieldProp(n.Obj, n.Prop)
		if !isJSIdent(prop) {
			return obj + "[" + jsonKey(prop) + "]", nil
		}
		return obj + "." + prop, nil

	case *cIndex:
		obj, err := c.emitNode(n.Obj, false)
		if err != nil {
			return "", err
		}
		key, err := c.emitNode(n.Key, false)
		if err != nil {
			return "", err
		}
		objType := c.typeOf(n.Obj)
		if !isLValue && strings.TrimPrefix(objType, "*") == "string" {
			return fmt.Sprintf("__pe.go.byteAt(%s,%s)", obj, key), nil
		}
		key = c.safeMapKey(n.Key, key)
		access := fmt.Sprintf("%s[%s]", obj, key)
		if !isLValue {
			if zero := c.mapZero(n.Obj); zero != "" {
				return fmt.Sprintf("(%s??%s)", access, zero), nil
			}
		}
		return access, nil

	case *cSlice:
		obj, err := c.emitNode(n.Obj, false)
		if err != nil {
			return "", err
		}
		low := "0"
		if n.Low != nil {
			low, err = c.emitNode(n.Low, false)
			if err != nil {
				return "", err
			}
		}
		high := ""
		if n.High != nil {
			high, err = c.emitNode(n.High, false)
			if err != nil {
				return "", err
			}
		}
		if strings.TrimPrefix(c.typeOf(n.Obj), "*") == "string" {
			if high == "" {
				return fmt.Sprintf("__pe.go.strSlice(%s,%s)", obj, low), nil
			}
			return fmt.Sprintf("__pe.go.strSlice(%s,%s,%s)", obj, low, high), nil
		}
		if high != "" {
			return fmt.Sprintf("(%s).slice(%s,%s)", obj, low, high), nil
		}
		return fmt.Sprintf("(%s).slice(%s)", obj, low), nil

	case *cArrayLit:
		elems := make([]string, len(n.Elems))
		for i, e := range n.Elems {
			s, err := c.emitNode(e, false)
			if err != nil {
				return "", err
			}
			elems[i] = s
		}
		return "[" + strings.Join(elems, ",") + "]", nil

	case *cObjectLit:
		// pairs as JS source; known[i] is the property name pair i makes ("" when only known at run time)
		keys := make([]string, 0, len(n.Pairs))
		vals := make([]string, 0, len(n.Pairs))
		var known []string
		given := make(map[string]bool, len(n.Pairs))
		structType := ""
		if n.TypeName != "" {
			structType = c.canonHere(n.TypeName)
		}
		for _, kv := range n.Pairs {
			v, err := c.emitNode(kv.Val, false)
			if err != nil {
				return "", err
			}
			if kv.KeyEx != nil {
				k, err := c.emitNode(kv.KeyEx, false)
				if err != nil {
					return "", err
				}
				if n.MapType != "" {
					k = c.safeMapKey(kv.KeyEx, k) // as m[k] reads it
				}
				keys = append(keys, k)
				vals = append(vals, v)
				known = append(known, literalKeyName(kv.KeyEx))
				continue
			}
			key := kv.Key
			if structType != "" {
				if f := c.structFieldOf(structType, key, 0); f != nil && f.JSON != "" {
					key = f.JSON
				}
			}
			if n.MapType != "" && (key == "__proto__" || key == "constructor" || key == "prototype") {
				keys = append(keys, "__pe.go.k("+jsonKey(key)+")") // as m[k] reads it
				known = append(known, "")
			} else {
				keys = append(keys, jsonKey(key))
				known = append(known, key)
			}
			vals = append(vals, v)
			given[key] = true
		}
		// Go composite literals zero the fields they omit: T{} must still have T's JSON shape.
		if st := c.lookupStruct(structType); st != nil && n.MapType == "" {
			for _, name := range st.Order {
				if f := st.Fields[name]; f.JSON != "" && !f.Embedded && !given[f.JSON] && !given[name] {
					keys = append(keys, jsonKey(f.JSON))
					vals = append(vals, c.zeroJS(f.Type, 1))
					known = append(known, f.JSON)
				}
			}
		}
		parts := make([]string, len(keys))
		if inJSOrder(known) {
			for i := range keys {
				if known[i] == "" || !strings.HasPrefix(keys[i], `"`) {
					parts[i] = fmt.Sprintf("[%s]:%s", keys[i], vals[i])
				} else {
					parts[i] = fmt.Sprintf("%s:%s", keys[i], vals[i])
				}
			}
			return "{" + strings.Join(parts, ",") + "}", nil
		}
		// A JS object literal would list integer-like keys first ({"b": 1, "10": 2} loops as 10, b): build it in
		// the literal's order (see ORDER in runtime/lyn.js)
		for i := range keys {
			parts[i] = fmt.Sprintf("[%s,%s]", keys[i], vals[i])
		}
		return "__pe.go.object([" + strings.Join(parts, ",") + "])", nil

	case *cAssign:
		valType := c.typeOf(n.Value)
		val, err := c.emitNode(n.Value, false)
		if err != nil {
			return "", err
		}
		if n.Op == ":=" {
			id, ok := n.Target.(*cIdent)
			if !ok {
				return "", fmt.Errorf("':=' target must be an identifier")
			}
			if id.Name == "_" {
				return val, nil
			}
			redecl := c.blockDecl[id.Name] && c.localVars[id.Name]
			if _, isFn := n.Value.(*cFunc); isFn && strings.HasPrefix(val, "async ") {
				valType = typeAsyncFunc
			}
			c.declare(id.Name, defaultType(valType))
			if redecl {
				return fmt.Sprintf("%s = %s", jsName(id.Name), val), nil
			}
			if c.leaf {
				return letMark(id.Name) + val, nil
			}
			return fmt.Sprintf("let %s = %s", jsName(id.Name), val), nil
		}
		if id, ok := n.Target.(*cIdent); ok && id.Name == "_" {
			return val, nil
		}
		if put, ok, err := c.mapPut(n.Target, n.Op, n.Value, val); ok || err != nil {
			return put, err
		}
		target, err := c.emitTarget(n.Target, n.Op == "=")
		if err != nil {
			return "", err
		}
		if op := strings.TrimSuffix(n.Op, "="); bitwiseOps[op] {
			return fmt.Sprintf("%s = __pe.go.bit(%q,%s,%s,%q)", target, op, target, val, c.bitType(op, n.Target, n.Value)), nil
		}
		if len(n.Op) == 2 && n.Op[1] == '=' {
			if op, ok := c.int64Op(n.Op[:1], n.Target, n.Value); ok {
				return fmt.Sprintf("%s = __pe.go.i64(%q,%s,%s)", target, op, target, val), nil
			}
			if t := c.sizedInt(n.Op[:1], n.Target, n.Value); t != "" {
				inner := fmt.Sprintf("(%s %s %s)", target, n.Op[:1], val)
				if n.Op[0] == '/' {
					inner = fmt.Sprintf("__pe.go.idiv(%s,%s)", target, val)
				}
				return fmt.Sprintf("%s = __pe.go.conv(%s,%q)", target, inner, t), nil
			}
		}
		switch n.Op {
		case "+=":
			return fmt.Sprintf("%s = __pe.go.add(%s,%s)", target, target, val), nil
		case "/=":
			if c.isIntDivision(n.Target, n.Value) {
				return fmt.Sprintf("%s = __pe.go.idiv(%s,%s)", target, target, val), nil
			}
		}
		return fmt.Sprintf("%s %s %s", target, n.Op, val), nil

	case *cIncDec:
		if put, ok, err := c.mapPut(n.Target, n.Op[:1]+"=", &cLit{Kind: "num", Raw: "1"}, "1"); ok || err != nil {
			return put, err
		}
		target, err := c.emitNode(n.Target, true)
		if err != nil {
			return "", err
		}
		if op, ok := c.int64Op(n.Op[:1], n.Target, nil); ok {
			return fmt.Sprintf("%s = __pe.go.i64(%q,%s,1)", target, op, target), nil
		}
		if t := c.sizedInt(n.Op[:1], n.Target, nil); t != "" {
			return fmt.Sprintf("%s = __pe.go.conv(%s %s 1,%q)", target, target, n.Op[:1], t), nil
		}
		return target + n.Op, nil

	case *cFunc:
		return c.emitFuncLit(n, nil)

	case *cCall:
		return c.emitCall(n)

	case *cJSXRef:
		if c.Unit == nil || c.Unit.Extracted == nil {
			return "null", nil
		}
		elem := c.Unit.Extracted.Trees[n.ID]
		if elem == nil {
			return "null", nil
		}
		return c.EmitBrowserJSX(elem)

	default:
		return "", fmt.Errorf("unsupported expression node %T", node)
	}
}

// emitChoice compiles `cond ? a : b`.
func (c *ClientCompileContext) emitChoice(cond, a, b cNode) (string, error) {
	js, yes, no, err := c.emitCond(cond)
	if err != nil {
		return "", err
	}
	th, err := c.under(yes, func() (string, error) { return c.emitNode(a, false) })
	if err != nil {
		return "", err
	}
	el, err := c.under(no, func() (string, error) { return c.emitNode(b, false) })
	if err != nil {
		return "", err
	}
	return choiceJS(js, th, el), nil
}

func choiceJS(cond, a, b string) string {
	return fmt.Sprintf("(__pe.go.bool(%s)?(%s):(%s))", cond, a, b)
}

// constFloat folds arithmetic on number literals that makes a float (0.1 + 0.2) as Go does: exactly, rounding
// once to float64 (0.3), where JS rounds every step (0.30000000000000004).
func constFloat(n *cBinary) (string, bool) {
	v, ok := constValue(n)
	if !ok || v.Kind() != constant.Float {
		return "", false
	}
	f, _ := constant.Float64Val(v)
	if math.IsInf(f, 0) || math.IsNaN(f) {
		return "", false
	}
	s := strconv.FormatFloat(f, 'g', -1, 64)
	if f < 0 || (f == 0 && math.Signbit(f)) {
		return "(" + s + ")", true
	}
	return s, true
}

// constValue is the value of a constant expression made of number literals, + - * / and unary minus.
func constValue(n cNode) (constant.Value, bool) {
	switch x := n.(type) {
	case *cLit:
		if x.Kind != "num" {
			return nil, false
		}
		kind := token.INT
		if strings.ContainsAny(x.Raw, ".eEpP") && !strings.HasPrefix(x.Raw, "0x") && !strings.HasPrefix(x.Raw, "0X") {
			kind = token.FLOAT
		}
		v := constant.MakeFromLiteral(x.Raw, kind, 0)
		return v, v.Kind() != constant.Unknown
	case *cUnary:
		if x.Op != "-" && x.Op != "+" {
			return nil, false
		}
		v, ok := constValue(x.X)
		if !ok {
			return nil, false
		}
		if x.Op == "-" {
			v = constant.UnaryOp(token.SUB, v, 0)
		}
		return v, true
	case *cBinary:
		ops := map[string]token.Token{"+": token.ADD, "-": token.SUB, "*": token.MUL, "/": token.QUO}
		op, ok := ops[x.Op]
		if !ok {
			return nil, false
		}
		l, ok := constValue(x.Left)
		if !ok {
			return nil, false
		}
		r, ok := constValue(x.Right)
		if !ok || (op == token.QUO && constant.Sign(r) == 0) {
			return nil, false
		}
		if op == token.QUO && l.Kind() == constant.Int && r.Kind() == constant.Int {
			op = token.QUO_ASSIGN // integer division of untyped integer constants
		}
		return constant.BinaryOp(l, op, r), true
	}
	return nil, false
}

// mapPut compiles an assignment to a map element (m[k] = v, m[k] += v, m[k]++) as __pe.go.put(m, k, value),
// which files a new key in insertion order (a JS object would list an integer-like key first; see ORDER in
// runtime/lyn.js) and a compound one reads a missing key as the zero value. ok is false when target isn't a
// map element.
func (c *ClientCompileContext) mapPut(target cNode, op string, value cNode, val string) (string, bool, error) {
	idx, ok := target.(*cIndex)
	if !ok || !strings.HasPrefix(strings.TrimPrefix(c.typeOf(idx.Obj), "*"), "map[") {
		return "", false, nil
	}
	obj, err := c.emitNode(idx.Obj, false)
	if err != nil {
		return "", false, err
	}
	key, err := c.emitNode(idx.Key, false)
	if err != nil {
		return "", false, err
	}
	// A compound assignment reads and writes the element, but evaluates the map, the key and the value once each:
	// when the map or the key is more than a name, a field or a literal, they go in as arguments
	once := op != "=" && (strings.Contains(obj, "(") || strings.Contains(key, "("))
	outerObj, outerKey, outerVal := obj, "", val
	if once {
		outerKey = c.safeMapKey(idx.Key, key)
		obj, key, val = "__m", "__k", "__v"
	} else {
		key = c.safeMapKey(idx.Key, key)
	}
	rhs := val
	if op != "=" {
		cur := fmt.Sprintf("%s[%s]", obj, key) // m[k], or its zero value when missing
		if zero := c.mapZero(idx.Obj); zero != "" {
			cur = fmt.Sprintf("(%s??%s)", cur, zero)
		}
		o := strings.TrimSuffix(op, "=")
		switch {
		case bitwiseOps[o]:
			rhs = fmt.Sprintf("__pe.go.bit(%q,%s,%s,%q)", o, cur, val, c.bitType(o, target, value))
		default:
			if i64, ok := c.int64Op(o, target, value); ok {
				rhs = fmt.Sprintf("__pe.go.i64(%q,%s,%s)", i64, cur, val)
			} else if o == "+" {
				rhs = fmt.Sprintf("__pe.go.add(%s,%s)", cur, val)
			} else if o == "/" && c.isIntDivision(target, value) {
				rhs = fmt.Sprintf("__pe.go.idiv(%s,%s)", cur, val)
			} else {
				rhs = fmt.Sprintf("(%s%s%s)", cur, o, val)
			}
		}
	}
	put := fmt.Sprintf("__pe.go.put(%s,%s,%s)", obj, key, rhs)
	if once {
		put = fmt.Sprintf("((__m,__k,__v)=>%s)(%s,%s,%s)", put, outerObj, outerKey, outerVal)
	}
	return put, true, nil
}

// mapZero is the JS zero value m[k] reads as when the map expression obj has no such key, "" when the compiler
// can't tell (or it is nil).
func (c *ClientCompileContext) mapZero(obj cNode) string {
	if zero := c.inferMapZero(obj); zero != "" {
		return zero
	}
	if t := c.typeOf(obj); strings.HasPrefix(t, "map[") {
		if z := c.zeroJS(typeElem(t), 0); z != "null" {
			return z
		}
	}
	return ""
}

// emitFuncLit compiles a nested func literal / arrow; hints give canonical types for untyped params.
func (c *ClientCompileContext) emitFuncLit(n *cFunc, hints []string) (string, error) {
	if c.splits() {
		// It may run more than once, and what it changes outside itself can then be anything
		changed := cAssignedIn(append([]cNode{n.Expr}, n.Body...))
		for _, name := range changed {
			c.hold(name, nil, "")
		}
		fl := c.flow
		state, exits := fl.state, fl.exits
		fl.state, fl.exits = state.when(fl.fs, fTrue), nil
		defer func() { fl.state, fl.exits = state, exits }()
	}
	sub := c.cloneScope(c.Mode)
	sub.NeedAsync = n.Async
	if c.Mode == ModeHandler && c.nestedFuncCtx != "" {
		sub.nestedFunc = c.nestedFuncCtx
	}
	sub.nestedFuncCtx = ""
	sub.blockDecl = map[string]bool{}
	params := make([]string, len(n.Params))
	for i, p := range n.Params {
		t := ""
		if i < len(n.ParamTypes) && n.ParamTypes[i] != "" {
			t = c.canonHere(n.ParamTypes[i])
		} else if i < len(hints) {
			t = hints[i]
		}
		if p != "" && p != "_" {
			sub.declare(p, t)
			params[i] = jsName(p)
		} else {
			params[i] = fmt.Sprintf("_%d", i)
		}
	}
	var body string
	if n.Expr != nil {
		if len(n.Results) == 0 {
			sub.stmtCall, _ = n.Expr.(*cCall)
		}
		e, err := sub.emitNode(n.Expr, false)
		if err != nil {
			return "", err
		}
		body = "(" + e + ")"
	} else {
		stmts, err := sub.emitStmts(n.Body)
		if err != nil {
			return "", err
		}
		body = "{" + stmts + "}"
	}
	c.SiteCounter = sub.SiteCounter
	prefix := ""
	if sub.NeedAsync {
		prefix = "async "
	}
	return fmt.Sprintf("%s(%s)=>%s", prefix, strings.Join(params, ","), body), nil
}

// int64Op returns the __pe.go.i64 operator for arithmetic (or "cmp" for an ordering comparison)
// on 64-bit integer operands (int, int64, uint, uint64, uintptr), whose values may exceed
// JavaScript's 2^53 exact-integer range. Sized types (int32, uint8, ...) use plain JS numbers.
func (c *ClientCompileContext) int64Op(op string, l, r cNode) (string, bool) {
	lt := c.typeOf(l)
	rt := lt
	if r != nil {
		rt = c.typeOf(r)
	}
	if !is64BitInt(lt) && !is64BitInt(rt) {
		return "", false
	}
	// the other operand must be an integer too (or an untyped constant)
	if !isIntType(lt) || !isIntType(rt) {
		return "", false
	}
	switch op {
	case "+", "-", "*", "/", "%":
		if isUnsigned64(lt) || isUnsigned64(rt) {
			return op + "u", true
		}
		return op, true
	case "<", "<=", ">", ">=":
		return "cmp", true
	}
	return "", false
}

// sizedInt returns the sized integer type (int8 ... uint32) that the arithmetic l op r works in, so that the
// result wraps at its width as in Go (int8(127)+1 is -128), or "" for other operations and types.
func (c *ClientCompileContext) sizedInt(op string, l, r cNode) string {
	switch op {
	case "+", "-", "*", "/":
	default:
		return ""
	}
	lt := c.typeOf(l)
	rt := lt
	if r != nil {
		rt = c.typeOf(r)
	}
	if !isIntType(lt) || !isIntType(rt) {
		return ""
	}
	for _, t := range []string{lt, rt} {
		switch t {
		case "int8", "int16", "int32", "rune", "uint8", "byte", "uint16", "uint32":
			return t
		}
	}
	return ""
}

// bitwiseOps are Go's bitwise binary operators; browser code runs them through __pe.go.bit so
// results follow Go's integer widths instead of JavaScript's 32-bit operators.
var bitwiseOps = map[string]bool{"&": true, "|": true, "^": true, "&^": true, "<<": true, ">>": true}

// bitType is the Go integer type a bitwise operation works in: a shift takes its left operand's
// type, other operators the typed one of their operands. Untyped or unknown types mean int.
func (c *ClientCompileContext) bitType(op string, l, r cNode) string {
	operands := []cNode{l, r}
	if op == "<<" || op == ">>" || r == nil {
		operands = operands[:1]
	}
	for _, n := range operands {
		if t := c.typeOf(n); isIntType(t) && !isUntyped(t) {
			return t
		}
	}
	return "int"
}

// is64BitInt reports whether t is one of Go's 64-bit integer types. Browser code runs their
// arithmetic and ordering through __pe.go.i64, so values beyond ±2^53 stay exact.
func is64BitInt(t string) bool {
	switch t {
	case "int", "int64", "uint", "uint64", "uintptr":
		return true
	}
	return false
}

func isUnsigned64(t string) bool { return t == "uint" || t == "uint64" || t == "uintptr" }

// unsafeIntLiteral returns the decimal form of a Go integer literal beyond JavaScript's exact
// range (±2^53), which browser code holds as a string.
func unsafeIntLiteral(raw string) (string, bool) {
	const maxSafe = 1<<53 - 1
	if v, err := strconv.ParseInt(raw, 0, 64); err == nil {
		return strconv.FormatInt(v, 10), v > maxSafe || v < -maxSafe
	}
	if u, err := strconv.ParseUint(raw, 0, 64); err == nil {
		return strconv.FormatUint(u, 10), true
	}
	return "", false
}

// isIntDivision reports whether `l / r` divides two integers (Go truncates toward zero).
func (c *ClientCompileContext) isIntDivision(l, r cNode) bool {
	lt, rt := c.typeOf(l), c.typeOf(r)
	return isIntType(lt) && isIntType(rt)
}

func isJSIdent(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if !(isIdentPart(ch) || ch == '$') || (i == 0 && ch >= '0' && ch <= '9') {
			return false
		}
	}
	return true
}

// mapFieldProp maps a Go struct field access to the JSON key the browser data uses, by the static type of obj.
func (c *ClientCompileContext) mapFieldProp(obj cNode, prop string) string {
	if pkg, ok := obj.(*cIdent); ok && c.isPackageName(pkg.Name) {
		return prop
	}
	ot := c.typeOf(obj)
	if ot == typeDOM {
		return prop
	}
	if f := c.structFieldOf(ot, prop, 0); f != nil {
		if f.JSON != "" {
			return f.JSON
		}
		return prop
	}
	if ot == "" && ast.IsExported(prop) {
		if fb := c.fallbackField(prop); fb != "" {
			return fb
		}
	}
	return prop
}

// fallbackField maps a Go field name of a value with unknown static type when every known struct agrees on
// its JSON key.
func (c *ClientCompileContext) fallbackField(prop string) string {
	if ff, ok := c.Symbols.(fieldFallbacker); ok && c.Symbols != nil {
		return ff.FallbackField(prop)
	}
	if c.Unit == nil {
		return ""
	}
	found := ""
	for _, st := range c.Unit.Structs {
		f := st.Fields[prop]
		if f == nil || f.JSON == "" || f.Embedded {
			continue
		}
		if found != "" && found != f.JSON {
			return ""
		}
		found = f.JSON
	}
	return found
}

func (c *ClientCompileContext) emitIdent(n *cIdent, isLValue bool) (string, error) {
	name := n.Name
	if c.localVars[name] {
		c.record(name)
		return jsName(name), nil
	}
	if c.blockLocals[name] != "" {
		return c.readBlockLocal(n)
	}
	if why := c.hiddenNames[name]; why != "" {
		return "", c.hiddenError(n, why)
	}
	if jsBrowserGlobals[name] {
		return name, nil
	}
	if c.Comp != nil {
		if _, isState := c.Comp.StateMap[name]; isState {
			return "__s." + name, nil
		}
		if _, isLH := c.Comp.LocalHandlers[name]; isLH && isLValue {
			return "", localHandlerReassignError(c.Unit.File, c.Unit.Original, n.Offset, name)
		}
		if _, isDerived := c.Comp.Derived[name]; isDerived {
			if isLValue {
				return "", NewError(c.Unit.File, c.Unit.Original, n.Offset,
					fmt.Sprintf("cannot assign to %q in browser code: it is computed from state when the component renders", name),
					"Make it a lyn.State(...) to change it from an event handler.")
			}
			return c.derivedExpr(name, n.Offset)
		}
		if off, ok := c.Comp.ReactiveParams[name]; ok {
			_ = off
			return "", NewError(c.Unit.File, c.Unit.Original, n.Offset,
				fmt.Sprintf("parameter %q is reassigned depending on state, so browser code can't use it", name),
				"Copy it into a new local (e.g. `size := "+name+"`) and change that instead.")
		}
		if c.Comp.Dependents[name] {
			return "", NewError(c.Unit.File, c.Unit.Original, n.Offset,
				fmt.Sprintf("variable %q depends on state in a non-reactive way (loop or reassignment) and cannot be used in browser code", name),
				"Use a single top-level assignment so Lyn can recompute it in the browser.")
		}
		if c.Comp.Locals[name] {
			if !c.browserDef && c.isNodeLocal(name) {
				return "", c.serverMarkupError(n)
			}
			c.send(name, name)
			return "__p." + name, nil
		}
	}
	if c.Unit != nil && n.Offset >= 0 {
		c.Unit.BrowserNames = append(c.Unit.BrowserNames, BrowserName{Name: name, Offset: n.Offset})
	}
	return name, nil
}

func (c *ClientCompileContext) serverMarkupError(n *cIdent) error {
	if c.Comp != nil && c.Comp.RootReactive {
		return NewError(c.Unit.File, c.Unit.Original, n.Offset,
			fmt.Sprintf("%q is server-rendered markup (lyn.Node), so it can't be re-rendered by browser code, and <%s> is: what it returns depends on state", n.Name, c.Comp.Name),
			"Use one return and toggle visibility instead (e.g. hidden={!open} or a reactive class).")
	}
	return NewError(c.Unit.File, c.Unit.Original, n.Offset,
		fmt.Sprintf("%q is server-rendered markup (lyn.Node), so it can't be re-rendered by browser code", n.Name),
		"Keep it outside reactive markup and toggle visibility instead (e.g. hidden={!open} or a reactive class).")
}

// isNodeLocal reports whether a captured component local or parameter holds server-rendered markup.
func (c *ClientCompileContext) isNodeLocal(name string) bool {
	for _, p := range c.Comp.Params {
		if p.Name == name {
			return p.IsNode
		}
	}
	if d := c.Comp.LocalDecls[name]; d != nil && strings.HasPrefix(strings.TrimSpace(d.Src), "__lyn_jsx(") {
		return true
	}
	return isNodeType(c.componentLocalType(name))
}

// derivedExpr references a reactive local: through the component's memoised derive function when one is
// being built (see derive.go), else by inlining its single initialiser.
func (c *ClientCompileContext) derivedExpr(name string, offset int) (string, error) {
	if c.flow != nil {
		if c.flow.inD && c.Mode != ModeHandler {
			return "", NewError(c.Unit.File, c.Unit.Original, offset,
				fmt.Sprintf("<%s>: %q is used in browser code before the statements computing it", c.Comp.Name, name))
		}
		c.flow.count++
		c.flow.fs.addNeed(c.flow.derived, name, c.reached())
		return deriveVar + "(__s,__p)." + name, nil
	}
	src := c.Comp.Derived[name]
	if src == "" {
		return "", NewError(c.Unit.File, c.Unit.Original, offset,
			fmt.Sprintf("variable %q is computed from state by statements this context can't re-run in the browser", name))
	}
	exprJS, err := c.EmitRenderExpr(src, offset)
	if err != nil {
		return "", err
	}
	return "(" + exprJS + ")", nil
}

func (c *ClientCompileContext) inferMapZero(obj cNode) string {
	id, ok := obj.(*cIdent)
	if !ok || c.Comp == nil || c.localVars[id.Name] {
		return ""
	}
	if sv, ok := c.Comp.StateMap[id.Name]; ok && sv.MapValueZeroJS != "" {
		return sv.MapValueZeroJS
	}
	if z, ok := c.Comp.LocalMapZero[id.Name]; ok {
		return z
	}
	return ""
}

// safeMapKey routes a non-integer index key through __pe.go.k, which maps "__proto__",
// "constructor" and "prototype" to inert keys so a map index such as m[k][k2] = v with
// k = "__proto__" can never reach Object.prototype (prototype pollution). Integer keys
// (slice/array indexes and numeric literals) are emitted unchanged.
func (c *ClientCompileContext) safeMapKey(keyNode cNode, keyJS string) string {
	if lit, ok := keyNode.(*cLit); ok && (lit.Kind == "num" || lit.Kind == "bool" || lit.Kind == "nil") {
		return keyJS
	}
	if isIntType(c.typeOf(keyNode)) {
		return keyJS
	}
	if lit, ok := keyNode.(*cLit); ok && lit.Kind == "str" {
		if v, err := strconv.Unquote(lit.Raw); err == nil && v != "__proto__" && v != "constructor" && v != "prototype" {
			return keyJS
		}
	}
	return "__pe.go.k(" + keyJS + ")"
}
