package compiler

import (
	"fmt"
	"go/ast"
	"go/token"
	"regexp"
	"strings"
)

// Conditions in a component's body and markup: which ones the server decides, and what the browser then needs.
//
// A condition that reads no state has the same outcome in the browser as on the server, so the server decides it: the
// browser gets the outcome (`__p.$c0`), not what it was computed from, and the values only its ruled-out branch reads
// are not sent. `isAdmin && open` is split at its && and ||: the server decides isAdmin, the browser open.

// flowCtx is what the client contexts of one component share while its browser code is compiled.
type flowCtx struct {
	fs  *formulas
	all bool // a component the browser renders: it has no server half, so everything runs in the browser

	// What is being compiled: reads collects the names it reads, under path (the conditions around it), and now those
	// it reads where it stands, not later in an event handler.
	reads  needs
	now    map[string]bool
	path   *formula
	ahead  *formula // of path, what is decided by the time the server decides the next condition
	around *formula // the conditions around the statement being compiled, since the place its conditions are decided
	base   *formula // when the page has the markup being compiled
	hoist  *hoist   // where the server can decide a condition ahead (nil: it can't)
	loop   map[string]bool
	inD    bool // compiling the derive function
	count  int  // names read so far
	rpcs   int  // server calls made while rendering

	binds   needs             // what the bindings outside the derive function read
	derived needs             // derived locals read through the derive function
	sends   map[string]string // captured name -> its Go expression
	slots   map[string]*formula
	returns map[ast.Stmt]*flowReturn
	took    map[*flowReturn]*formula
	sites   map[int]*jsxSite

	conds, cases, notes int
	blockKeys           map[int]string // offset of a declaration in an inner block -> name it is sent under
	hoists              []*hoist
	inline              []*hoist // those in the middle of an expression (see show)
	usesReturned        bool
	outcomes            map[string]bool     // what is sent because it is a condition's outcome
	guards              map[string]*formula // "$g..." -> what it says
	state               *flowState          // what the locals of browser code can hold where the code being compiled is
	exits               []*loopExit         // the loops and switches around it
	edits               []bodyEdit
	rhs                 map[cNode]ast.Expr // the Go of the values a statement gives its locals (see valueExprs)
	held                *condTree          // the condition the statement being compiled keeps in a local
	split               func(c *ClientCompileContext, e ast.Expr) (*condTree, error)
	browser             int // conditions on state told apart (see browserAtom)
}

// bodyEdit replaces [start, end) of GoSource by rep; edits at the same offset go in by order.
type bodyEdit struct {
	start, end int
	order      int
	rep        string
}

// hoist is the place before a statement where the server decides conditions that state could keep it from reaching,
// and where locals of inner blocks are still in scope.
type hoist struct {
	stmt   ast.Stmt
	lines  []func() string // (text once everything is compiled: see solveLoop)
	caps   []blockCap
	capped map[string]bool

	// For the statements after stmt, when state can make stmt leave the component: what stmt itself assigns, and the
	// other places where the server may know more: before each statement in it that leaves, and after it.
	assigned []string
	also     []*hoist
}

// blockCap sends the inner-block local Name as Key.
type blockCap struct{ Key, Name string }

// add adds a statement that runs when the condition holds.
func (h *hoist) add(fs *formulas, when *formula, stmt string) {
	h.lines = append(h.lines, func() string {
		if cond := fs.goExpr(when); cond != "true" {
			return "if " + cond + " { " + stmt + " }"
		}
		return stmt
	})
}

// jsxSite is where the component's Go code places a piece of markup.
type jsxSite struct {
	ret    *flowReturn // the return it belongs to, if any
	block  bool        // the browser renders it whole, so it has no bindings of its own
	nested bool        // in an inner block, so only some renders make it
	inFunc bool        // in a func literal: conditions there can't be decided ahead
	when   *formula    // when the page has it
	stmt   ast.Stmt    // the statement placing it
	hoist  *hoist
	names  map[string]string // inner-block locals -> the name they are sent under
	nodes  map[string]bool   // those that hold markup
	hidden map[string]string
}

func newFlowCtx(comp *ComponentInfo) *flowCtx {
	fl := &flowCtx{
		fs: newFormulas(), path: fTrue, ahead: fTrue, around: fTrue, base: fTrue,
		binds: needs{}, derived: needs{}, now: map[string]bool{},
		sends: map[string]string{}, slots: map[string]*formula{},
		returns: map[ast.Stmt]*flowReturn{}, took: map[*flowReturn]*formula{},
		sites: map[int]*jsxSite{}, blockKeys: map[int]string{}, outcomes: map[string]bool{}, guards: map[string]*formula{},
	}
	fl.reads = fl.binds
	fl.state = &flowState{reach: fTrue, vals: map[string]*value{}}
	if comp != nil {
		for _, r := range comp.Returns {
			fl.returns[r.Stmt] = r
			if !r.Reactive {
				fl.took[r] = fl.fs.newAtom(atom{Ret: r, Go: fmt.Sprintf("__lyn.Returned(%d)", r.Index)})
			}
		}
	}
	return fl
}

// reached is when the code being compiled runs. An event handler runs later, when the state can be another: what the
// conditions around it say of the state doesn't hold in it.
func (c *ClientCompileContext) reached() *formula {
	f := c.flow.fs.and(c.flow.base, c.flow.path)
	if c.Mode == ModeHandler {
		return c.flow.fs.possible(f)
	}
	return f
}

// record notes that the code being compiled reads name: a JS local of the derive function, or "p:" + a name the
// server sends.
func (c *ClientCompileContext) record(name string) {
	fl := c.flow
	if fl == nil {
		return
	}
	fl.count++
	fl.fs.addNeed(fl.reads, name, c.reached())
	if c.Mode != ModeHandler {
		fl.now[name] = true
	}
}

// send notes that the code being compiled reads what the server sends under key.
func (c *ClientCompileContext) send(key, goExpr string) {
	if c.CapturedLocals != nil && !strings.HasPrefix(key, "$") {
		c.CapturedLocals[key] = true
	}
	if c.flow != nil {
		c.flow.sends[key] = goExpr
		c.record("p:" + key)
	}
}

// under compiles code that only runs where st is reached.
func (c *ClientCompileContext) under(st *flowState, compile func() (string, error)) (string, error) {
	if c.flow == nil || st == nil {
		return compile()
	}
	ahead, state := c.flow.ahead, c.flow.state
	c.flow.ahead, c.flow.state = c.flow.fs.and(ahead, st.reach), st.when(c.flow.fs, fTrue)
	js, err := c.only(st.reach, compile)
	c.flow.ahead, c.flow.state = ahead, state
	return js, err
}

// only compiles code whose result only matters when f holds.
func (c *ClientCompileContext) only(f *formula, compile func() (string, error)) (string, error) {
	outer := c.flow.path
	c.flow.path = c.flow.fs.and(outer, f)
	js, err := compile()
	c.flow.path = outer
	return js, err
}

// ---------------------------------------------------------------------------------------------
// Conditions

// condTree is a condition split at its &&, || and !. A leaf the server decides has op 's' and its Go source; any
// other leaf has op 'd'.
type condTree struct {
	op   byte // '&', '|', '!', 's', 'd'
	kids []*condTree
	node cNode // of a 'd' leaf
	src  string
	// varies: an 's' leaf that can differ between the rounds of a loop, so the browser computes it as well
	varies bool
	ranges [][2]int    // the GoSource ranges of an 's' leaf's parts (statements only)
	local  *comparison // of a 'd' leaf that compares a local whose possible values are known
	id     int         // of an 's' leaf: its number + 1
	inBody bool        // an 's' leaf the server evaluates where it stands
	holds  *formula    // of a 'd' leaf: when it is true (see browserAtom); nil: nothing is known
}

// truth says when a condition can be true and when it can be false, as far as the server knows.
type truth struct{ yes, no *formula }

// comparison is `local == constant` (key), or != when negate; or any other condition on one local, with test saying what
// it is for a constant (known: if that can be told).
type comparison struct {
	id, key string
	negate  bool
	test    func(key string) (yes, known bool)
}

// split reports whether the server decides part of the condition.
func (t *condTree) split() bool {
	if t.op == 's' || t.local != nil {
		return true
	}
	for _, k := range t.kids {
		if k.split() {
			return true
		}
	}
	return false
}

// join makes one leaf of neighbouring operands the server decides: `user != nil && user.Admin`.
func (t *condTree) join() *condTree {
	var out []*condTree
	for _, k := range t.kids {
		if k.op == t.op {
			out = append(out, k.kids...)
		} else {
			out = append(out, k)
		}
	}
	t.kids = nil
	op := " && "
	if t.op == '|' {
		op = " || "
	}
	for _, k := range out {
		if n := len(t.kids); n > 0 && k.op == 's' && t.kids[n-1].op == 's' && k.varies == t.kids[n-1].varies {
			prev := t.kids[n-1]
			t.kids[n-1] = &condTree{op: 's', src: "(" + prev.src + ")" + op + "(" + k.src + ")", varies: k.varies,
				ranges: append(append([][2]int{}, prev.ranges...), k.ranges...),
				node:   &cBinary{Op: strings.TrimSpace(op), Left: prev.node, Right: k.node}}
			continue
		}
		t.kids = append(t.kids, k)
	}
	if len(t.kids) == 1 {
		return t.kids[0]
	}
	return t
}

// splitCond splits a condition of the markup.
func (c *ClientCompileContext) splitCond(n cNode) *condTree {
	if static, varies := c.isStatic(n); static && !varies && c.decides() {
		if src, err := emitDesugaredGo(n, false, func(int) (string, error) { return "", fmt.Errorf("markup") }); err == nil {
			return &condTree{op: 's', src: src, node: n}
		}
	}
	switch x := n.(type) {
	case *cBinary:
		if (x.Op == "&&" || x.Op == "||") && !containsJSX(x) {
			return (&condTree{op: x.Op[0], kids: []*condTree{c.splitCond(x.Left), c.splitCond(x.Right)}}).join()
		}
	case *cUnary:
		if x.Op == "!" {
			return &condTree{op: '!', kids: []*condTree{c.splitCond(x.X)}}
		}
	}
	return c.plainCond(n)
}

// splitKnown splits a condition by what is known of locals only: the server doesn't decide the rest of it.
func (c *ClientCompileContext) splitKnown(n cNode) *condTree {
	hoist := c.flow.hoist
	c.flow.hoist = nil
	defer func() { c.flow.hoist = hoist }()
	return c.splitCond(n)
}

// plainCond is the leaf of a condition the browser computes. What a local can hold is known from the statements before
// (see value.go).
func (c *ClientCompileContext) plainCond(n cNode) *condTree {
	return &condTree{op: 'd', node: n, local: c.comparison(n), holds: c.browserAtom(n)}
}

// narrow is st where t turned out to be want.
func (c *ClientCompileContext) narrow(st *flowState, t *condTree, want bool) *flowState {
	fs := c.flow.fs
	switch t.op {
	case 's':
		known := c.leafTruth(t, c.condID(t))
		if want {
			return st.when(fs, known.yes)
		}
		return st.when(fs, known.no)
	case '!':
		return c.narrow(st, t.kids[0], !want)
	case '&', '|':
		goOn := t.op == '&' // the outcome of an operand that makes the next one run
		var stopped *flowState
		for _, k := range t.kids {
			if stop := c.narrow(st, k, !goOn); stopped == nil {
				stopped = stop
			} else {
				stopped = stopped.merge(fs, stop)
			}
			st = c.narrow(st, k, goOn)
		}
		if want == goOn {
			return st
		}
		return stopped
	}
	if t.local != nil {
		st = st.compared(fs, t.local, want)
	}
	switch {
	case t.holds == nil:
		return st
	case want:
		return st.when(fs, t.holds)
	}
	return st.when(fs, fs.not(t.holds))
}

func (c *ClientCompileContext) condID(t *condTree) int {
	if t.id == 0 {
		c.flow.conds++
		t.id = c.flow.conds
	}
	return t.id - 1
}

func (c *ClientCompileContext) leafTruth(t *condTree, id int) truth {
	fs := c.flow.fs
	if t.varies {
		return truth{fs.newAtom(atom{Go: fmt.Sprintf("__lyn.Was(%d, true)", id)}),
			fs.newAtom(atom{Go: fmt.Sprintf("__lyn.Was(%d, false)", id)})}
	}
	a := atom{Go: fmt.Sprintf("__lyn.Is(%d)", id)}
	if !t.inBody && strings.ContainsAny(t.src, ".([*/%") {
		a.Not = fmt.Sprintf("__lyn.IsNot(%d)", id)
	}
	yes := fs.newAtom(a)
	return truth{yes, fs.not(yes)}
}

// isStatic reports whether the server knows n's value: it reads no state, nothing computed from state and nothing of
// the browser. varies says that it can differ between the rounds of a loop in the component's body.
func (c *ClientCompileContext) isStatic(n cNode) (static, varies bool) {
	static = true
	var walk func(n cNode, params map[string]bool)
	walk = func(n cNode, params map[string]bool) {
		if n == nil || !static {
			return
		}
		switch x := n.(type) {
		case *cIdent:
			name := x.Name
			if params[name] {
				return
			}
			if c.flow.loop[name] && !c.Comp.isReactiveName(name) {
				varies = true
				return
			}
			if c.localVars[name] || c.Comp.isReactiveName(name) ||
				(jsBrowserGlobals[name] && !c.Comp.Locals[name]) {
				static = false
			}
		case *cJSXRef:
			static = false
		case *cCall:
			if qualName(x.Callee) == "lyn.PagePath" {
				static = false
			}
			if id, ok := x.Callee.(*cIdent); ok && c.Comp.LocalFuncs[id.Name] != nil && !c.Comp.callsReactive(id.Name) &&
				c.blockLocals[id.Name] == "" && !c.localVars[id.Name] {
				for _, a := range x.Args { // a function of the component that reads no state
					walk(a, params)
				}
				return
			}
		case *cFunc:
			inner := copySet(params)
			for _, p := range x.Params {
				inner[p] = true
			}
			params = inner
		}
		for _, ch := range cNodeChildren(n) {
			walk(ch, params)
		}
	}
	walk(n, map[string]bool{})
	return static, varies
}

// isReactiveName reports whether name is state, computed from state, or a function of the component.
func (comp *ComponentInfo) isReactiveName(name string) bool {
	if comp.StateMap[name] != nil || comp.ReactiveNames[name] {
		return true
	}
	_, derived := comp.Derived[name]
	_, trigger := comp.CallTriggers[name]
	_, handler := comp.LocalHandlers[name]
	_, param := comp.ReactiveParams[name]
	return derived || trigger || handler || param
}

// decides reports whether conditions in the code being compiled can be decided by the server.
func (c *ClientCompileContext) decides() bool {
	return c.flow != nil && !c.flow.all && c.flow.hoist != nil && c.Comp != nil && c.Mode == ModeRender
}

// splits reports whether the server can know something about a condition in the code being compiled.
func (c *ClientCompileContext) splits() bool {
	return c.flow != nil && !c.flow.all && c.Comp != nil && c.Mode == ModeRender
}

// emitCond compiles a condition to JS. yes and no are where it is true and where it is false, as far as the server
// knows.
func (c *ClientCompileContext) emitCond(n cNode) (js string, yes, no *flowState, err error) {
	if c.splits() && c.flow.state != nil {
		return c.emitCondOf(n, c.splitCond(n))
	}
	js, err = c.emitNode(n, false)
	if c.flow != nil {
		yes, no = c.flow.state, c.flow.state
	}
	return js, yes, no, err
}

// emitCondOf compiles the condition n, split into t.
func (c *ClientCompileContext) emitCondOf(n cNode, t *condTree) (js string, yes, no *flowState, err error) {
	if t.split() {
		return c.emitCondTree(t)
	}
	js, err = c.emitNode(n, false)
	st := c.flow.state
	return js, c.narrow(st, t, true), c.narrow(st, t, false), err
}

func (c *ClientCompileContext) emitCondTree(t *condTree) (js string, yes, no *flowState, err error) {
	js, err = c.emitTree(t)
	st := c.flow.state
	return js, c.narrow(st, t, true), c.narrow(st, t, false), err
}

func (c *ClientCompileContext) emitTree(t *condTree) (string, error) {
	fl, fs := c.flow, c.flow.fs
	switch t.op {
	case 's':
		return c.emitDecided(t)
	case '!':
		js, err := c.emitTree(t.kids[0])
		return "(!__pe.go.bool(" + js + "))", err
	case '&', '|':
		// The server's operands first: the others read what only their outcome can make needed (code == secret)
		goOn, st := t.op == '&', fl.state
		var out []string
		var rest []*condTree
		emit := func(k *condTree) error {
			js, err := c.under(st, func() (string, error) { return c.emitTree(k) })
			out = append(out, "__pe.go.bool("+js+")")
			st = c.narrow(st, k, goOn)
			return err
		}
		for _, k := range t.kids {
			if k.op != 's' {
				rest = append(rest, k)
			} else if err := emit(k); err != nil {
				return "", err
			}
		}
		op := "&&"
		if !goOn {
			op = "||"
		}
		if len(rest) > 1 {
			// What the server knows of the others goes before them too: `code == secret && show`
			all := st
			for _, k := range rest {
				all = c.narrow(all, k, goOn)
			}
			if fs.possible(all.reach) != fs.possible(c.narrow(st, rest[0], goOn).reach) {
				key := fmt.Sprintf("$g%d", fl.notes)
				fl.notes++
				fl.guards[key] = all.reach
				possible := fs.possibleLater(all.reach)
				if _, err := c.under(st, func() (string, error) { c.send(key, "true"); return "", nil }); err != nil {
					return "", err
				}
				if goOn {
					out = append(out, "__p."+key)
				} else {
					out = append(out, "!__p."+key)
				}
				outer := fl.path
				fl.path = fs.and(outer, possible)
				defer func() { fl.path = outer }()
			}
		}
		for _, k := range rest {
			if err := emit(k); err != nil {
				return "", err
			}
		}
		return "(" + strings.Join(out, op) + ")", nil
	}
	return c.emitNode(t.node, false)
}

// emitDecided compiles a condition the server decides: the browser reads its outcome.
func (c *ClientCompileContext) emitDecided(t *condTree) (string, error) {
	fl := c.flow
	id := c.condID(t)
	decide := fmt.Sprintf("__lyn.Decide(%d, func() bool { return bool(%s) })", id, t.src)
	at := startOf(t.node)
	if at == 0 && len(t.ranges) > 0 { // the browser has no version of it
		at = c.Unit.Extracted.MapOffset(t.ranges[0][0])
	}
	if err := c.decideAhead(fl.fs.and(fl.around, fl.ahead), decide, at); err != nil {
		return "", err
	}
	for i, r := range t.ranges {
		rep := fmt.Sprintf("__lyn.Decided(%d)", id)
		if i > 0 { // the first part stands for all of them
			rep = t.joined()
		}
		fl.edits = append(fl.edits, bodyEdit{start: r[0], end: r[1], order: 5, rep: rep})
	}
	return c.decidedJS(t, id)
}

// decideAhead makes the server run stmt, which decides a condition, at the current hoist. When the condition reads what
// the statement there changes, it is decided again where that can have changed:
//
//	if user != nil {
//		role = user.Role
//		if open { return <b>...</b> } // decided again before this
//	}
//	if role == "admin" { ... } // and before this
func (c *ClientCompileContext) decideAhead(when *formula, stmt string, offset int) error {
	fl := c.flow
	fl.hoist.add(fl.fs, when, stmt)
	var changed []string
	for _, name := range fl.hoist.assigned {
		if regexp.MustCompile(`(^|[^.\w])` + regexp.QuoteMeta(name) + `\b`).MatchString(stmt) {
			changed = append(changed, name)
		}
	}
	if len(changed) == 0 {
		return nil
	}
	for _, name := range changed {
		if redeclared(fl.hoist.stmt, name) {
			return NewError(c.Unit.File, c.Unit.Original, offset,
				fmt.Sprintf("this condition reads %q, which a statement before it changes and also declares again, and state can make that statement return", name),
				"Give the inner variable another name.")
		}
	}
	for _, h := range fl.hoist.also {
		h.add(fl.fs, when, stmt)
	}
	return nil
}

// startOf is the offset of the first name or literal in n.
func startOf(n cNode) int {
	if n == nil {
		return 0
	}
	if off := nodeOffset(n); off > 0 {
		return off
	}
	for _, ch := range cNodeChildren(n) {
		if off := startOf(ch); off > 0 {
			return off
		}
	}
	return 0
}

// redeclared reports whether st declares a variable called name in it.
func redeclared(st ast.Stmt, name string) bool {
	found := false
	ast.Inspect(st, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.AssignStmt:
			for _, lhs := range x.Lhs {
				id, ok := lhs.(*ast.Ident)
				found = found || ok && x.Tok == token.DEFINE && id.Name == name
			}
		case *ast.RangeStmt:
			for _, kv := range []ast.Expr{x.Key, x.Value} {
				id, ok := kv.(*ast.Ident)
				found = found || ok && x.Tok == token.DEFINE && id.Name == name
			}
		case *ast.ValueSpec:
			for _, id := range x.Names {
				found = found || id.Name == name
			}
		}
		return !found
	})
	return found
}

// joined is what the parts of a leaf after its first one become in the Go condition.
func (t *condTree) joined() string {
	if b, ok := t.node.(*cBinary); ok && b.Op == "||" {
		return "false"
	}
	return "true"
}

func (c *ClientCompileContext) decidedJS(t *condTree, id int) (string, error) {
	fl := c.flow
	if t.varies {
		outer := fl.hoist
		fl.hoist = nil // compiled as it is
		js, err := c.emitNode(t.node, false)
		fl.hoist = outer
		return js, err
	}
	switch x := t.node.(type) {
	case *cIdent:
		if c.keepsValue(x.Name) { // it is its own outcome
			c.send(x.Name, x.Name)
			fl.outcomes["p:"+x.Name] = true
			return "__p." + x.Name, nil
		}
	case *cCall:
		if q := qualName(x.Callee); q == "isAllowed" || q == "is_allowed" || q == "lyn.IsAllowed" {
			outer := fl.hoist
			fl.hoist = nil
			js, err := c.emitNode(x, false) // the page has the user's permissions
			fl.hoist = outer
			return js, err
		}
	}
	key := fmt.Sprintf("$c%d", id)
	c.send(key, fmt.Sprintf("__lyn.Is(%d)", id))
	fl.outcomes["p:"+key] = true
	return "__p." + key, nil
}

// keepsValue reports whether name is a parameter or top-level local of the component that is assigned only once.
func (c *ClientCompileContext) keepsValue(name string) bool {
	return c.Comp.Locals[name] && !c.localVars[name] && c.blockLocals[name] == "" && c.hiddenNames[name] == "" && !jsBrowserGlobals[name] &&
		c.assignedOnce(name)
}

// assignedOnce reports whether nothing gives the top-level local name another value.
func (c *ClientCompileContext) assignedOnce(name string) bool {
	for _, st := range c.Comp.BodyStmts {
		if containsStr(assignedNames(st, nil), name) {
			return false
		}
		if as, ok := st.(*ast.AssignStmt); ok && as.Tok == token.DEFINE && len(as.Lhs) > 1 {
			return false // `x, err := ...` can give a name declared above a new value
		}
	}
	return true
}

// ---------------------------------------------------------------------------------------------
// Where the markup of a component's body is

// findSites records, for every piece of markup in the component's body, where it is and which locals are around it.
func (c *ClientCompileContext) findSites() {
	comp, u, fl := c.Comp, c.Unit, c.flow
	type scope struct {
		names  map[string]string
		nodes  map[string]bool
		hidden map[string]string
	}
	copyMap := func(m map[string]string) map[string]string {
		out := make(map[string]string, len(m))
		for k, v := range m {
			out[k] = v
		}
		return out
	}
	enter := func(s scope) scope {
		return scope{names: copyMap(s.names), nodes: copySet(s.nodes), hidden: copyMap(s.hidden)}
	}
	var stmt func(st ast.Stmt, s scope, depth int, loop bool)
	listed := true // the statement is in a statement list: there is room for statements before it
	header := func(st ast.Stmt, s scope, depth int, loop bool) {
		if st != nil {
			outer := listed
			listed = false
			stmt(st, s, depth, loop)
			listed = outer
		}
	}
	var simple []ast.Stmt // the statements without statements of their own
	other := map[string]bool{}
	place := func(st ast.Stmt, n ast.Node, s scope, depth int) {
		s = enter(s)
		funcs := 0
		var stack []ast.Node
		ast.Inspect(n, func(n ast.Node) bool {
			if n == nil {
				if _, ok := stack[len(stack)-1].(*ast.FuncLit); ok {
					funcs--
				}
				stack = stack[:len(stack)-1]
				return true
			}
			stack = append(stack, n)
			if _, ok := n.(*ast.FuncLit); ok {
				funcs++
			}
			if id, ok := jsxPlaceholderID(n); ok {
				site := &jsxSite{ret: fl.returns[st], nested: depth > 0, inFunc: funcs > 0, when: fTrue,
					names: s.names, nodes: s.nodes, hidden: s.hidden, stmt: st}
				if site.ret != nil {
					site.block = site.ret.Reactive
					site.nested = false
				} else {
					site.block = stmtAssignsReactive(st, comp.ReactiveNames)
				}
				if _, isIf := st.(*ast.IfStmt); listed || isIf {
					site.hoist = fl.newHoist(st)
				}
				fl.sites[id] = site
			}
			return true
		})
	}
	declare := func(s scope, id *ast.Ident, rhs ast.Expr, loop bool, depth int) {
		if depth == 0 || id.Name == "_" {
			return
		}
		delete(s.names, id.Name)
		delete(s.nodes, id.Name)
		delete(s.hidden, id.Name)
		_, isFunc := rhs.(*ast.FuncLit)
		switch {
		case isFunc:
			s.hidden[id.Name] = "a function declared in an inner block"
		case loop:
			s.hidden[id.Name] = "a variable of a loop in the component's body"
		case comp.ReactiveNames[id.Name]:
			s.hidden[id.Name] = "a variable of an inner block that depends on state"
		default:
			s.names[id.Name] = c.blockKey(id)
			s.nodes[id.Name] = rhs != nil && strings.Contains(sliceNode(u.Extracted.GoSource, u.Fset, rhs), "__lyn_jsx(")
		}
	}
	cond := func(st ast.Stmt, e ast.Node, s scope, depth int) {
		place(st, e, s, depth)
		for name := range identsIn(u, e) {
			other[name] = true
		}
	}
	var walk func(list []ast.Stmt, s scope, depth int, loop bool)
	stmt = func(st ast.Stmt, s scope, depth int, loop bool) {
		switch x := st.(type) {
		case *ast.BlockStmt:
			walk(x.List, enter(s), depth+1, loop)
		case *ast.LabeledStmt:
			stmt(x.Stmt, s, depth, loop)
		case *ast.IfStmt:
			in := enter(s)
			header(x.Init, in, depth+1, loop)
			cond(st, x.Cond, in, depth)
			walk(x.Body.List, enter(in), depth+1, loop)
			if x.Else != nil {
				stmt(x.Else, in, depth+1, loop)
			}
		case *ast.ForStmt:
			in := enter(s)
			header(x.Init, in, depth+1, true)
			if x.Cond != nil {
				cond(st, x.Cond, in, depth)
			}
			header(x.Post, in, depth+1, true)
			walk(x.Body.List, enter(in), depth+1, true)
		case *ast.RangeStmt:
			in := enter(s)
			cond(st, x.X, in, depth)
			for _, kv := range []ast.Expr{x.Key, x.Value} {
				if id, ok := kv.(*ast.Ident); ok {
					declare(in, id, nil, true, depth+1)
				}
			}
			walk(x.Body.List, enter(in), depth+1, true)
		case *ast.SwitchStmt:
			in := enter(s)
			header(x.Init, in, depth+1, true)
			if x.Tag != nil {
				cond(st, x.Tag, in, depth)
			}
			for _, cl := range x.Body.List {
				if cc, ok := cl.(*ast.CaseClause); ok {
					for _, e := range cc.List {
						cond(st, e, in, depth)
					}
					walk(cc.Body, enter(in), depth+1, loop)
				}
			}
		case *ast.TypeSwitchStmt:
			in := enter(s)
			header(x.Init, in, depth+1, true)
			header(x.Assign, in, depth+1, true)
			for _, cl := range x.Body.List {
				if cc, ok := cl.(*ast.CaseClause); ok {
					walk(cc.Body, enter(in), depth+1, loop)
				}
			}
		case *ast.SelectStmt:
			for _, cl := range x.Body.List {
				if cc, ok := cl.(*ast.CommClause); ok {
					in := enter(s)
					header(cc.Comm, in, depth+1, true)
					walk(cc.Body, in, depth+1, loop)
				}
			}
		default:
			simple = append(simple, st)
			place(st, st, s, depth)
			switch x := st.(type) {
			case *ast.AssignStmt:
				if x.Tok != token.DEFINE {
					break
				}
				for i, lhs := range x.Lhs {
					if id, ok := lhs.(*ast.Ident); ok {
						var rhs ast.Expr
						if len(x.Rhs) == len(x.Lhs) {
							rhs = x.Rhs[i]
						}
						declare(s, id, rhs, loop, depth)
					}
				}
			case *ast.DeclStmt:
				for _, id := range declaredIdents(x) {
					declare(s, id, nil, loop, depth)
				}
			}
		}
	}
	walk = func(list []ast.Stmt, s scope, depth int, loop bool) {
		for _, st := range list {
			stmt(st, s, depth, loop)
		}
	}
	walk(comp.BodyStmts, scope{names: map[string]string{}, nodes: map[string]bool{}, hidden: map[string]string{}}, 0, false)

	// When the page has a site's markup: when the server takes its return, or a return that places the local it is
	// kept in.
	uses := map[string][]ast.Stmt{}
	for _, st := range simple {
		for name := range identsIn(u, st) {
			uses[name] = append(uses[name], st)
		}
	}
	var placed func(st ast.Stmt, seen map[ast.Stmt]bool) *formula
	placed = func(st ast.Stmt, seen map[ast.Stmt]bool) *formula {
		if seen[st] {
			return fFalse
		}
		seen[st] = true
		if r := fl.returns[st]; r != nil {
			if r.Reactive {
				return fTrue
			}
			return fl.took[r]
		}
		ids := declaredIdents(st)
		if len(ids) == 0 {
			return fTrue
		}
		when := fFalse
		for _, id := range ids {
			if other[id.Name] {
				return fTrue
			}
			for _, use := range uses[id.Name] {
				if use != st {
					when = fl.fs.or(when, placed(use, seen))
				}
			}
		}
		return when
	}
	for _, site := range fl.sites {
		if !site.block && !fl.all {
			site.when = placed(site.stmt, map[ast.Stmt]bool{})
		}
	}
}

// identsIn returns the names n uses, its markup included.
func identsIn(u *SourceUnit, n ast.Node) map[string]bool {
	out := map[string]bool{}
	note := func(name string) bool {
		out[name] = true
		return false
	}
	ast.Inspect(n, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok {
			out[id.Name] = true
		}
		if id, ok := jsxPlaceholderID(n); ok {
			u.treeMentions(u.Extracted.Trees[id], note, map[int]bool{id: true})
		}
		return true
	})
	return out
}

// blockKey is the name a local of an inner block is sent under.
func (c *ClientCompileContext) blockKey(id *ast.Ident) string {
	off := c.Unit.Fset.Position(id.Pos()).Offset
	key := c.flow.blockKeys[off]
	if key == "" {
		key = fmt.Sprintf("$v%d_%s", len(c.flow.blockKeys), id.Name)
		c.flow.blockKeys[off] = key
	}
	return key
}

// readBlockLocal compiles a read of a local of an inner block: the server sends it while it is in scope.
func (c *ClientCompileContext) readBlockLocal(n *cIdent) (string, error) {
	key := c.blockLocals[n.Name]
	if c.blockNodes[n.Name] {
		return "", c.serverMarkupError(n)
	}
	h := c.flow.hoist
	if h == nil {
		return "", c.hiddenError(n, "a variable of an inner block")
	}
	if h.capped == nil {
		h.capped = map[string]bool{}
	}
	if !h.capped[key] {
		h.capped[key] = true
		h.caps = append(h.caps, blockCap{Key: key, Name: n.Name})
	}
	c.flow.sends[key] = ""
	c.record("p:" + key)
	return "__p." + key, nil
}

func (c *ClientCompileContext) hiddenError(n *cIdent, what string) error {
	return NewError(c.Unit.File, c.Unit.Original, n.Offset,
		fmt.Sprintf("browser code can't read %q here: it is %s", n.Name, what),
		"Declare it at the top level of the component, or use lyn.Map in the markup for a list.")
}

func (fl *flowCtx) newHoist(st ast.Stmt) *hoist {
	h := &hoist{stmt: st}
	fl.hoists = append(fl.hoists, h)
	return h
}

// slot returns the formula of a piece of markup only some renders have, named like the binding it carries ("t3").
func (fl *flowCtx) slot(name string) *formula {
	f := fl.slots[name]
	if f == nil {
		f = fl.fs.newAtom(atom{Go: fmt.Sprintf("__lyn.Shown(%q)", name)})
		fl.slots[name] = f
	}
	return f
}

func copySet(m map[string]bool) map[string]bool {
	out := make(map[string]bool, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// cRootName returns the variable an lvalue writes to.
func cRootName(n cNode) string {
	for {
		switch x := n.(type) {
		case *cIdent:
			return x.Name
		case *cMember:
			n = x.Obj
		case *cIndex:
			n = x.Obj
		default:
			return ""
		}
	}
}
