package compiler

import (
	"go/constant"
	"go/token"
	"strconv"
	"strings"
)

// What a local can hold, as far as the server knows. A flag set in several steps is still the condition it stands for:
//
//	show := n > 0
//	if !isAdmin { show = false }
//	if show { label = secret }
//
// show can only be true where isAdmin is, so a guest's page gets no secret. The derive function's statements are
// compiled in order, and flowState follows, for each of its locals, which constants it can hold and when.

// value is what a local can hold: each constant with when it is possible, and when it can be anything else (any). syms
// stand for what locals hold at the start of a round of a loop that is still being compiled.
type value struct {
	consts map[string]*formula // by constKey; "!" + a key: not that value
	any    *formula
	syms   map[*loopVar]*formula
}

// flowState is what is known at a point of the derive function: when it is reached, and what its locals hold (one that
// is missing can hold anything).
type flowState struct {
	reach *formula
	vals  map[string]*value
}

// loopVar is what a local holds at the start of a loop's rounds; known once the whole loop is compiled.
type loopVar struct {
	is, not map[string]*formula // atoms: it is this constant, it is another value
}

func (fs *formulas) constValue(key string) *value {
	return &value{consts: map[string]*formula{key: fTrue}, any: fFalse}
}

// valueWhen is v where f holds.
func (fs *formulas) valueWhen(v *value, f *formula) *value {
	out := &value{consts: map[string]*formula{}, any: fs.and(v.any, f), syms: map[*loopVar]*formula{}}
	for k, w := range v.consts {
		out.consts[k] = fs.and(w, f)
	}
	for s, w := range v.syms {
		out.syms[s] = fs.and(w, f)
	}
	return out
}

// either is what a local holds after the branches that left it as a and as b.
func (fs *formulas) either(a, b *value) *value {
	out := &value{consts: map[string]*formula{}, any: fs.or(a.any, b.any), syms: map[*loopVar]*formula{}}
	for _, v := range []*value{a, b} {
		for k, w := range v.consts {
			if out.consts[k] == nil {
				out.consts[k] = fFalse
			}
			out.consts[k] = fs.or(out.consts[k], w)
		}
		for s, w := range v.syms {
			if out.syms[s] == nil {
				out.syms[s] = fFalse
			}
			out.syms[s] = fs.or(out.syms[s], w)
		}
	}
	return out
}

// compare says when v can equal the constant key, and when it can differ from it.
func (fs *formulas) compare(v *value, key string) truth {
	out := truth{v.any, v.any}
	for k, w := range v.consts {
		if k == key || k[0] == '!' && k[1:] != key {
			out.yes = fs.or(out.yes, w)
		}
		if k != key {
			out.no = fs.or(out.no, w)
		}
	}
	for s, w := range v.syms {
		if s.is[key] == nil {
			s.is[key], s.not[key] = fs.newVar(), fs.newVar()
		}
		out.yes, out.no = fs.or(out.yes, fs.and(w, s.is[key])), fs.or(out.no, fs.and(w, s.not[key]))
	}
	return out
}

func (fs *formulas) sameValue(a, b *value) bool {
	get := func(m map[string]*formula, k string) *formula {
		if f := m[k]; f != nil {
			return f
		}
		return fFalse
	}
	for _, pair := range [][2]*value{{a, b}, {b, a}} {
		for k := range pair[0].consts {
			if get(a.consts, k) != get(b.consts, k) {
				return false
			}
		}
		for s, w := range pair[0].syms {
			if other := pair[1].syms[s]; other != w && (other != nil || w != fFalse) {
				return false
			}
		}
	}
	return a.any == b.any
}

func (st *flowState) when(fs *formulas, f *formula) *flowState {
	out := &flowState{reach: fs.and(st.reach, f), vals: map[string]*value{}}
	for id, v := range st.vals {
		out.vals[id] = fs.valueWhen(v, f)
	}
	return out
}

func (st *flowState) merge(fs *formulas, o *flowState) *flowState {
	out := &flowState{reach: fs.or(st.reach, o.reach), vals: map[string]*value{}}
	for _, s := range []*flowState{st, o} {
		for id := range s.vals {
			if out.vals[id] == nil {
				out.vals[id] = fs.either(st.value(id), o.value(id))
			}
		}
	}
	return out
}

// value is what id can hold there.
func (st *flowState) value(id string) *value {
	if v := st.vals[id]; v != nil {
		return v
	}
	return &value{any: st.reach}
}

func (st *flowState) set(fs *formulas, id string, v *value) {
	if v == nil {
		delete(st.vals, id)
		return
	}
	st.vals[id] = fs.valueWhen(v, st.reach)
}

// compared is st where cmp turned out to be want.
func (st *flowState) compared(fs *formulas, cmp *comparison, want bool) *flowState {
	v := st.value(cmp.id)
	if cmp.key == "" {
		at, out := st.reach, &value{consts: map[string]*formula{}, any: v.any, syms: v.syms}
		for k, w := range v.consts {
			if yes, known := cmp.test(k); !known || yes == want {
				out.consts[k] = w
			}
		}
		reach := v.any
		for _, w := range out.consts {
			reach = fs.or(reach, w)
		}
		for _, w := range v.syms {
			reach = fs.or(reach, w)
		}
		res := st.when(fs, fs.and(at, reach))
		res.vals[cmp.id] = fs.valueWhen(out, res.reach)
		return res
	}
	t := fs.compare(v, cmp.key)
	if want != cmp.negate {
		out := st.when(fs, t.yes)
		out.vals[cmp.id] = &value{consts: map[string]*formula{cmp.key: out.reach}, any: fFalse}
		return out
	}
	out := st.when(fs, t.no)
	delete(out.value(cmp.id).consts, cmp.key)
	return out
}

// solveLoop settles what the locals of a loop hold at the start of its rounds: what they held before it (in before) or
// at the end of a round (in ends).
func (fs *formulas) solveLoop(vars map[string]*loopVar, before, ends *flowState) map[string]*value {
	now := map[string]*value{}
	for id := range vars {
		now[id] = before.value(id)
	}
	// settle is v with what is known so far in place of the loop's variables
	settle := func(v *value, sub map[int]*formula) *value {
		out := &value{consts: map[string]*formula{}, any: fs.subst(v.any, sub)}
		for k, w := range v.consts {
			out.consts[k] = fs.subst(w, sub)
		}
		for s, w := range v.syms {
			w = fs.subst(w, sub)
			own := false
			for id, lv := range vars {
				if lv == s {
					own = true
					out = fs.either(out, fs.valueWhen(now[id], w))
				}
			}
			if !own { // of a loop around this one
				out = fs.either(out, &value{any: fFalse, syms: map[*loopVar]*formula{s: w}})
			}
		}
		return out
	}
	known := func() map[int]*formula {
		sub := map[int]*formula{}
		for id, lv := range vars {
			for key := range lv.is {
				t := fs.compare(now[id], key)
				sub[lv.is[key].atom], sub[lv.not[key].atom] = t.yes, t.no
			}
		}
		return sub
	}
	for changed := true; changed; {
		changed = false
		sub := known()
		next := map[string]*value{}
		for id := range vars {
			next[id] = fs.either(now[id], settle(ends.value(id), sub))
			changed = changed || !fs.sameValue(next[id], now[id])
		}
		now = next
	}
	for a, f := range known() {
		fs.solved[a] = f
	}
	return now
}

// constKey identifies a constant: two of the same type with different keys are different values.
func constKey(n cNode) string {
	switch x := n.(type) {
	case *cIdent:
		if x.Name == "true" || x.Name == "false" || x.Name == "nil" {
			return x.Name
		}
	case *cUnary:
		if l, ok := x.X.(*cLit); ok && x.Op == "-" && l.Kind == "num" {
			if v := constant.MakeFromLiteral(l.Raw, numKind(l.Raw), 0); v.Kind() != constant.Unknown {
				return "n:" + constant.ToFloat(constant.UnaryOp(token.SUB, v, 0)).ExactString()
			}
		}
	case *cLit:
		switch x.Kind {
		case "bool":
			return x.Raw
		case "nil":
			return "nil"
		case "str":
			if s, err := strconv.Unquote(x.Raw); err == nil {
				return "s:" + s
			}
		case "num":
			if v := constant.ToFloat(constant.MakeFromLiteral(x.Raw, numKind(x.Raw), 0)); v.Kind() != constant.Unknown {
				return "n:" + v.ExactString()
			}
		}
	}
	return ""
}

func numKind(raw string) token.Token {
	if _, err := strconv.ParseInt(raw, 0, 64); err == nil {
		return token.INT
	}
	return token.FLOAT
}

// zeroKey is the constKey of a type's zero value, when the type has one.
func zeroKey(typ string) string {
	switch typ {
	case "bool":
		return "false"
	case "string":
		return "s:"
	case "int", "int8", "int16", "int32", "int64", "uint", "uint8", "uint16", "uint32", "uint64", "float32", "float64", "byte", "rune":
		return "n:0"
	case "error", "any", "interface{}":
		return "nil"
	}
	for _, p := range []string{"*", "[]", "map[", "func(", "chan "} {
		if strings.HasPrefix(typ, p) {
			return "nil"
		}
	}
	return ""
}

// valueKey is the constKey of n, or "!" + the one it can't be.
func valueKey(n cNode) string {
	if key := constKey(n); key != "" {
		return key
	}
	switch x := n.(type) {
	case *cObjectLit, *cArrayLit, *cFunc:
		return "!nil"
	case *cCall:
		switch qualName(x.Callee) {
		case "make", "new", "errors.New", "fmt.Errorf":
			return "!nil"
		case "fmt.Sprintf":
			if len(x.Args) > 0 {
				if key := constKey(x.Args[0]); strings.HasPrefix(key, "s:") && key != "s:" && key[2] != '%' {
					return "!s:"
				}
			}
		}
	case *cBinary:
		if x.Op == "+" {
			for _, side := range []cNode{x.Left, x.Right} {
				if key := valueKey(side); strings.HasPrefix(key, "s:") && key != "s:" || key == "!s:" {
					return "!s:"
				}
			}
		}
	}
	return ""
}

// compute is n for a value of its only local, when the compiler can tell.
func compute(n cNode, local, key string) constant.Value {
	str := func(n cNode, f func(string) constant.Value) constant.Value {
		if v := compute(n, local, key); v != nil && v.Kind() == constant.String {
			return f(constant.StringVal(v))
		}
		return nil
	}
	switch x := n.(type) {
	case *cIdent:
		if x.Name == local {
			return keyValue(key)
		}
		return keyValue(constKey(x))
	case *cLit:
		return keyValue(constKey(x))
	case *cUnary:
		if v := compute(x.X, local, key); v != nil && x.Op == "!" && v.Kind() == constant.Bool {
			return constant.MakeBool(!constant.BoolVal(v))
		}
		return keyValue(constKey(x))
	case *cCall:
		if len(x.Args) != 1 {
			return nil
		}
		switch qualName(x.Callee) {
		case "len":
			if id, ok := x.Args[0].(*cIdent); ok && id.Name == local && key == "nil" {
				return constant.MakeInt64(0)
			}
			return str(x.Args[0], func(s string) constant.Value { return constant.MakeInt64(int64(len(s))) })
		case "strings.TrimSpace":
			return str(x.Args[0], func(s string) constant.Value { return constant.MakeString(strings.TrimSpace(s)) })
		case "strings.ToLower":
			return str(x.Args[0], func(s string) constant.Value { return constant.MakeString(strings.ToLower(s)) })
		case "strings.ToUpper":
			return str(x.Args[0], func(s string) constant.Value { return constant.MakeString(strings.ToUpper(s)) })
		}
	case *cBinary:
		l, r := compute(x.Left, local, key), compute(x.Right, local, key)
		if l == nil || r == nil || (l.Kind() == constant.String) != (r.Kind() == constant.String) ||
			(l.Kind() == constant.Bool) != (r.Kind() == constant.Bool) {
			return nil
		}
		isBool, isStr := l.Kind() == constant.Bool, l.Kind() == constant.String
		op, isCmp := map[string]token.Token{"==": token.EQL, "!=": token.NEQ, "<": token.LSS, "<=": token.LEQ, ">": token.GTR, ">=": token.GEQ}[x.Op]
		switch {
		case isCmp && (!isBool || op == token.EQL || op == token.NEQ):
			return constant.MakeBool(constant.Compare(l, op, r))
		case x.Op == "+" && isStr:
			return constant.BinaryOp(l, token.ADD, r)
		case (x.Op == "+" || x.Op == "-" || x.Op == "*") && !isStr && !isBool:
			op := map[string]token.Token{"+": token.ADD, "-": token.SUB, "*": token.MUL}[x.Op]
			if v := constant.ToInt(constant.BinaryOp(l, op, r)); v.Kind() == constant.Int && constant.Compare(constant.MakeInt64(-128), token.LEQ, v) &&
				constant.Compare(v, token.LEQ, constant.MakeInt64(127)) && constant.Sign(l) >= 0 && constant.Sign(r) >= 0 && constant.Sign(v) >= 0 {
				return v // (an int of any size holds it)
			}
		}
	}
	return nil
}

// keyValue is the value of a constKey; nil for nil and for what isn't known.
func keyValue(key string) constant.Value {
	switch {
	case key == "true" || key == "false":
		return constant.MakeBool(key == "true")
	case strings.HasPrefix(key, "s:"):
		return constant.MakeString(key[2:])
	case strings.HasPrefix(key, "n:"):
		num, den, _ := strings.Cut(key[2:], "/")
		neg := strings.HasPrefix(num, "-")
		v := constant.MakeFromLiteral(strings.TrimPrefix(num, "-"), token.INT, 0)
		if den != "" && v.Kind() != constant.Unknown {
			v = constant.BinaryOp(constant.ToFloat(v), token.QUO, constant.ToFloat(constant.MakeFromLiteral(den, token.INT, 0)))
		}
		if v.Kind() == constant.Unknown {
			return nil
		}
		if neg {
			v = constant.UnaryOp(token.SUB, v, 0)
		}
		return v
	}
	return nil
}

// keyOfValue is the constKey of v.
func keyOfValue(v constant.Value) string {
	switch v.Kind() {
	case constant.Bool:
		return v.ExactString()
	case constant.String:
		return "s:" + constant.StringVal(v)
	}
	return "n:" + constant.ToFloat(v).ExactString()
}

// onlyLocal returns the one local n reads, when its possible values are known.
func (c *ClientCompileContext) onlyLocal(n cNode) string {
	local, ok := "", true
	var walk func(n cNode)
	walk = func(n cNode) {
		switch x := n.(type) {
		case *cIdent:
			if constKey(x) != "" || x.Name == local {
				return
			}
			ok = ok && local == ""
			local = x.Name
			return
		case *cLit, *cUnary, *cBinary:
		case *cCall:
			q := qualName(x.Callee)
			if pkg, _, _ := strings.Cut(q, "."); c.localVars[pkg] || q != "len" && pkg != "strings" {
				ok = false
			}
			for _, a := range x.Args {
				walk(a)
			}
			return
		default:
			ok = false
		}
		for _, ch := range cNodeChildren(n) {
			walk(ch)
		}
	}
	walk(n)
	if v := c.valueOf(local); !ok || v == nil || len(v.consts)+len(v.syms) == 0 {
		return ""
	}
	return local
}

// valueOf is what the derive function's local name can hold where the code being compiled is; nil when name isn't one.
func (c *ClientCompileContext) valueOf(name string) *value {
	id := c.vars[name]
	if id == "" || c.flow == nil || c.flow.state == nil || c.blockLocals[name] != "" || c.hiddenNames[name] != "" {
		return nil
	}
	return c.flow.state.vals[id]
}

// comparison returns n as a comparison of a local whose possible values are known with constants, if it is one.
func (c *ClientCompileContext) comparison(n cNode) *comparison {
	local := c.onlyLocal(n)
	if local == "" {
		return nil
	}
	cmp := &comparison{id: c.vars[local]}
	if _, ok := n.(*cIdent); ok {
		cmp.key = "true"
		return cmp
	}
	if x, ok := n.(*cBinary); ok {
		l, r := x.Left, x.Right
		if constKey(l) != "" {
			l, r = r, l
		}
		// len(s) == 0 and len(s) > 0 of a string are s == "" and s != ""
		if call, ok := l.(*cCall); ok && qualName(call.Callee) == "len" && len(call.Args) == 1 && c.typeOf(call.Args[0]) == "string" {
			op := x.Op
			if l == x.Right {
				op = map[string]string{"<": ">", ">": "<", "<=": ">=", ">=": "<="}[op]
				if op == "" {
					op = x.Op
				}
			}
			switch op + constKey(r) {
			case "==n:0", "<=n:0", "<n:1":
				l, r, x = call.Args[0], &cLit{Kind: "str", Raw: `""`}, &cBinary{Op: "=="}
			case "!=n:0", ">n:0", ">=n:1":
				l, r, x = call.Args[0], &cLit{Kind: "str", Raw: `""`}, &cBinary{Op: "!="}
			}
		}
		if id, ok := l.(*cIdent); ok && id.Name == local && (x.Op == "==" || x.Op == "!=") {
			if cmp.key = constKey(r); cmp.key == "" {
				return nil
			}
			cmp.negate = x.Op == "!="
			return cmp
		}
	}
	cmp.test = func(key string) (bool, bool) {
		v := compute(n, local, key)
		if v == nil || v.Kind() != constant.Bool {
			return false, false
		}
		return constant.BoolVal(v), true
	}
	return cmp
}

// emitValue compiles what the statement being compiled keeps in a local, and says what it can be (nil: anything).
func (c *ClientCompileContext) emitValue(n cNode) (string, *value, error) {
	fs := c.flow.fs
	if key := valueKey(n); key != "" {
		js, err := c.emitNode(n, false)
		return js, fs.constValue(key), err
	}
	if cond, a, b := choiceOf(n); cond != nil {
		js, yes, no, err := c.emitCond(cond)
		if err != nil {
			return "", nil, err
		}
		var out [2]*value
		var parts [2]string
		for i, st := range []*flowState{yes, no} {
			n := []cNode{a, b}[i]
			if parts[i], err = c.under(st, func() (js string, err error) { js, out[i], err = c.emitValue(n); return }); err != nil {
				return "", nil, err
			}
			if out[i] == nil {
				out[i] = &value{any: fTrue}
			}
			out[i] = fs.valueWhen(out[i], st.reach)
		}
		return choiceJS(js, parts[0], parts[1]), fs.either(out[0], out[1]), nil
	}
	if id, ok := n.(*cIdent); ok {
		if v := c.valueOf(id.Name); v != nil {
			js, err := c.emitNode(n, false)
			return js, v, err
		}
	}
	if c.isCondition(n) {
		js, yes, no, err := c.emitCondition(n)
		return js, &value{consts: map[string]*formula{"true": yes.reach, "false": no.reach}, any: fFalse}, err
	}
	var v *value
	if local := c.onlyLocal(n); local != "" { // strings.TrimSpace(name)
		was := c.valueOf(local)
		v = &value{consts: map[string]*formula{}, any: was.any}
		for _, w := range was.syms {
			v.any = fs.or(v.any, w)
		}
		for k, w := range was.consts {
			if res := compute(n, local, k); res != nil {
				v = fs.either(v, fs.valueWhen(fs.constValue(keyOfValue(res)), w))
			} else {
				v.any = fs.or(v.any, w)
			}
		}
	}
	js, err := c.emitNode(n, false)
	return js, v, err
}

// emitCondition compiles a condition kept in a local.
func (c *ClientCompileContext) emitCondition(n cNode) (js string, yes, no *flowState, err error) {
	if e := c.flow.rhs[n]; e != nil && c.decides() {
		tree, err := c.flow.split(c, e) // (what the server decides is then evaluated once)
		if err != nil {
			return "", c.flow.state, c.flow.state, err
		}
		c.flow.held = tree
		return c.emitCondOf(n, tree)
	}
	return c.emitCondOf(n, c.splitCond(n))
}

// isCondition reports whether n is a bool.
func (c *ClientCompileContext) isCondition(n cNode) bool {
	switch x := n.(type) {
	case *cBinary:
		switch x.Op {
		case "&&", "||", "==", "!=", "<", "<=", ">", ">=":
			return !containsJSX(x)
		}
		return false
	case *cUnary:
		return x.Op == "!"
	}
	return c.typeOf(n) == "bool"
}

// maxBrowserAtoms bounds the conditions on state of a component that browserAtom tells apart.
const maxBrowserAtoms = 16

// browserAtom is when the condition n, which the browser computes, is true: the same formula for the same condition.
// It is nil for one that can differ between two places (what it reads is assigned again, or belongs to a function).
func (c *ClientCompileContext) browserAtom(n cNode) *formula {
	if c.flow == nil || c.flow.state == nil {
		return nil
	}
	fs := c.flow.fs
	not := false
	if x, ok := n.(*cBinary); ok {
		op, l, r := x.Op, x.Left, x.Right
		whole := func(n cNode) bool { t := c.typeOf(n); return isIntType(t) || t == "string" }
		if (op == "<=" || op == ">=") && (whole(l) || whole(r)) { // (not for floats: NaN)
			op, not = map[string]string{"<=": ">", ">=": "<"}[op], true
		}
		if op == "!=" {
			op, not = "==", true
		}
		if op == "<" {
			op, l, r = ">", r, l
		}
		if op == "==" && constKey(l) != "" {
			l, r = r, l
		}
		if op == "==" && (constKey(r) == "true" || constKey(r) == "false") {
			n, not = l, not != (constKey(r) == "false")
		} else {
			n = &cBinary{Op: op, Left: l, Right: r}
		}
	}
	key, ok := c.stableKey(n)
	if !ok {
		return nil
	}
	a := atom{Go: "\x01" + key, Browser: true}
	if fs.known[a.Go] == nil {
		if c.flow.browser == maxBrowserAtoms {
			return nil
		}
		c.flow.browser++
	}
	f := fs.newAtom(a)
	if not {
		f = fs.not(f)
	}
	return f
}

// stableKey identifies an expression whose value is the same wherever the derive function or the markup computes it.
func (c *ClientCompileContext) stableKey(n cNode) (string, bool) {
	list := func(open string, nodes ...cNode) (string, bool) {
		for _, n := range nodes {
			k, ok := c.stableKey(n)
			if !ok {
				return "", false
			}
			open += "(" + k + ")"
		}
		return open, true
	}
	switch x := n.(type) {
	case *cLit:
		if k := constKey(x); k != "" {
			return k, true
		}
		return x.Kind + ":" + x.Raw, true
	case *cIdent:
		if c.flow.loop[x.Name] || c.blockLocals[x.Name] != "" || c.hiddenNames[x.Name] != "" {
			return "", false
		}
		if id := c.vars[x.Name]; id != "" {
			return id, c.topNames[x.Name] && c.assignedOnce(x.Name)
		}
		return x.Name, !c.localVars[x.Name] && (c.Comp.StateMap[x.Name] != nil || c.keepsValue(x.Name))
	case *cUnary:
		if x.Op == "await" {
			return "", false
		}
		return list(x.Op, x.X)
	case *cBinary:
		return list(x.Op, x.Left, x.Right)
	case *cMember:
		return list("."+x.Prop, x.Obj)
	case *cIndex:
		return list("[]", x.Obj, x.Key)
	case *cCall:
		q := qualName(x.Callee)
		pkg, _, _ := strings.Cut(q, ".")
		if x.Spread || c.localVars[pkg] || c.Comp.Locals[pkg] || q != "len" && pkg != "strings" && pkg != "strconv" {
			return "", false
		}
		return list(q, x.Args...)
	}
	return "", false
}

// step reads `ok = ok && role != "guest"` as `if !(role != "guest") { ok = false }`, and `||` likewise: it returns the
// constant name gets, and when it gets it for certain.
func (c *ClientCompileContext) step(name string, t *condTree) (key string, sure *formula) {
	if t == nil || len(t.kids) != 2 {
		return "", nil
	}
	server, own := t.kids[0], t.kids[1]
	if server.op != 's' {
		server, own = own, server
	}
	if id, ok := own.node.(*cIdent); !ok || own.op != 'd' || server.op != 's' || id.Name != name {
		return "", nil
	}
	known := c.leafTruth(server, c.condID(server))
	if t.op == '&' {
		return "false", known.no
	}
	return "true", known.yes
}

// hold notes what the local name holds from here on (nil: anything). only is the one constant the statement can give it
// when it doesn't leave it as it was.
func (c *ClientCompileContext) hold(name string, v *value, only string) {
	id := c.vars[name]
	if id == "" || c.flow == nil || c.flow.state == nil {
		return
	}
	c.flow.state.set(c.flow.fs, id, v)
	key := "?"
	if v != nil && v.any == fFalse && len(v.consts) == 1 && len(v.syms) == 0 {
		for k := range v.consts {
			key = k
		}
	}
	if only != "" {
		key = only
	}
	for _, x := range c.flow.exits {
		if was, seen := x.sets[id]; seen && was != key {
			key = "?"
		}
		x.sets[id] = key
	}
}

// values returns what a statement gives its locals (":" + name for the only one it declares), and puts the zero values it gives them in held.
func (c *ClientCompileContext) values(nodes []cNode, held map[string]*value) map[cNode]string {
	out := map[cNode]string{}
	for _, node := range nodes {
		switch x := node.(type) {
		case *cAssign:
			if id, ok := x.Target.(*cIdent); ok && x.Op == ":=" {
				out[x.Value] = ":" + id.Name
			} else if ok && x.Op == "=" {
				out[x.Value] = id.Name
			}
		case *cMultiAssign:
			if len(x.Values) == len(x.Targets) {
				for i, t := range x.Targets {
					if id, ok := t.(*cIdent); ok {
						out[x.Values[i]] = id.Name
					}
				}
			}
		case *cVarDecl:
			for i, name := range x.Names {
				if len(x.Values) == len(x.Names) {
					out[x.Values[i]] = name
				} else if key := zeroKey(x.Type); len(x.Values) == 0 && key != "" {
					held[name] = c.flow.fs.constValue(key)
				}
			}
		}
	}
	return out
}

// loopExit collects what locals can hold where code leaves a loop or switch, or goes on to a loop's next round.
type loopExit struct {
	loop   bool
	state  *flowState
	before *flowState
	vars   map[string]*loopVar
	sets   map[string]string   // local -> the only constant the loop gives it, or "?"
	sure   map[string]*formula // when the loop gave it that for certain
}

// leave notes where code goes from here by a return, break or continue; what follows it isn't reached.
func (c *ClientCompileContext) leave(jump string) {
	fl := c.flow
	if fl == nil || fl.state == nil {
		return
	}
	for i := len(fl.exits) - 1; i >= 0 && jump != "return"; i-- {
		if x := fl.exits[i]; x.loop || jump == "break" {
			x.state = x.state.merge(fl.fs, fl.state)
			break
		}
	}
	fl.state = fl.state.when(fl.fs, fFalse)
}

// branch compiles a part of a statement, which runs where st is reached, and adds what locals hold after it to ends.
func (c *ClientCompileContext) branch(st *flowState, ends **flowState, compile func()) {
	fl := c.flow
	if fl == nil || st == nil {
		compile()
		return
	}
	fl.state = st.when(fl.fs, fTrue) // (a copy)
	compile()
	if *ends == nil {
		*ends = fl.state
	} else {
		*ends = (*ends).merge(fl.fs, fl.state)
	}
	fl.state = *ends
}

// enterLoop starts a loop that assigns names, or a switch.
func (c *ClientCompileContext) enterLoop(names []string, loop bool) *loopExit {
	fl := c.flow
	if fl == nil || fl.state == nil {
		return nil
	}
	x := &loopExit{loop: loop, before: fl.state, state: fl.state.when(fl.fs, fFalse), vars: map[string]*loopVar{},
		sets: map[string]string{}, sure: map[string]*formula{}}
	fl.exits = append(fl.exits, x)
	if !loop {
		return x
	}
	fl.state = x.before.when(fl.fs, fTrue)
	for _, name := range names {
		if id := c.vars[name]; id != "" {
			lv := &loopVar{is: map[string]*formula{}, not: map[string]*formula{}}
			x.vars[id] = lv
			fl.state.vals[id] = &value{any: fFalse, syms: map[*loopVar]*formula{lv: x.before.reach}}
		}
	}
	return x
}

// leaveLoop ends it. post are the locals a for loop's last part changes.
func (c *ClientCompileContext) leaveLoop(x *loopExit, post []string) {
	if x == nil {
		return
	}
	fl, fs := c.flow, c.flow.fs
	ends := x.state.merge(fs, fl.state)
	fl.exits = fl.exits[:len(fl.exits)-1]
	if !x.loop {
		fl.state = ends
		return
	}
	for _, name := range post {
		delete(ends.vals, c.vars[name])
		x.sets[c.vars[name]] = "?"
	}
	after := x.before.when(fs, fTrue)
	for id, v := range fs.solveLoop(x.vars, x.before, ends) {
		if sure, key := x.sure[id], x.sets[id]; sure != nil && key != "?" {
			// `for ... { if role == "banned" { allowed = false } }`
			v = fs.either(fs.valueWhen(x.before.value(id), fs.not(sure)), fs.valueWhen(fs.constValue(key), x.before.reach))
		}
		after.vals[id] = v
	}
	fl.state = after
}

// choiceOf returns the parts of `cond ? a : b` and lyn.If(cond, a, b).
func choiceOf(n cNode) (cond, a, b cNode) {
	switch x := n.(type) {
	case *cTernary:
		return x.Cond, x.Then, x.Else
	case *cCall:
		if len(x.Args) == 3 && !x.Spread && qualName(x.Callee) == "lyn.If" {
			return x.Args[0], x.Args[1], x.Args[2]
		}
	}
	return nil, nil, nil
}
