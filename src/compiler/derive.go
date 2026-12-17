package compiler

import (
	"fmt"
	"go/ast"
	"go/token"
	"sort"
	"strings"
)

// The derive function: the part of a component's body the browser runs again when state changes.
//
//	label := "none"
//	if count > 0 { label = "some" }
//	visible := lyn.Filter(rows, func(r Row) bool { return strings.Contains(r.Name, search) })
//	if len(visible) == 0 { return <p>nothing</p> }
//	return <List rows={visible} />
//
// The compiler emits its statements once per component as a function `(__s,__p)=>{...}`, memoised by the runtime
// (__pe.derive) per island and state version. It returns the locals that depend on state ("derived"), which bindings
// and handlers read as `__D(__s,__p).label`, and, when state decides what the component returns, `$r`: a function
// making the markup of the return it reached, which is the component's root block.
//
// Only statements whose result the browser needs are in it. Going backwards from what is read at each return gives,
// for every local and every value the server sends, when it is needed (a formula, see formula.go): a value only a
// branch the server ruled out needs is not sent, and the statements reading it are skipped.

// deriveVar is the JS name of a component's memoised derive function.
const deriveVar = "__D"

type dkind int

const (
	dStatic dkind = iota // server-only: it may assign names the server sends
	dLeaf
	dIf
	dLoop
	dSwitch
	dBlock
	dReturn
	dExit // server-only statements with returns: the browser only needs to know that the server took one
	dJump
)

// dnode is a statement of the derive function.
type dnode struct {
	kind   dkind
	pos    int // offset in the .lyng file
	js     string
	reads  needs
	now    map[string]bool // what it reads where it stands (see flowCtx.now)
	kills  []string        // names it gives a new value
	writes []string        // names it changes part of
	fresh  []string        // names it declares
	fixed  []string        // server-only names it assigns
	err    error           // why the browser can't run it: an error once something needs it
	deps   *ClientCompileContext

	init    *dnode
	yes, no *formula // dIf: when the server can't rule the branch out
	then    *dblock
	els     *dblock
	keep    []string // dLoop: names its header needs after every round
	cases   []dcase  // dSwitch
	none    *formula // dSwitch: when no case can run
	ret     *flowReturn
	returns []*flowReturn // dExit; for other kinds the server-decided returns inside
	scope   []string      // dReturn: the derived locals in scope
	jump    token.Token
	need    *formula
	always  bool // state can leave the component, loop or switch here
}

type dcase struct {
	js   string // `case ...:` or `default:`
	when *formula
	body *dblock
}

type dblock struct{ nodes []*dnode }

// deriver builds and emits a component's derive function.
type deriver struct {
	c    *ClientCompileContext
	comp *ComponentInfo
	fl   *flowCtx
	fs   *formulas
	vars map[ast.Stmt]string // lyn.Page* statements -> variable
	late map[string]bool     // locals the browser computes only because a return that depends on state precedes them
	root []*dnode

	leaving []*hoist   // of the statements compiled so far that state can make leave
	atEnd   *flowState // what its locals can hold at the returns the server decides
}

// stateAtReturn notes what the locals hold at a return the server decides.
func (d *deriver) stateAtReturn() {
	if st := d.fl.state; st != nil && d.atEnd == nil {
		d.atEnd = st.when(d.fs, fTrue)
	} else if st != nil {
		d.atEnd = d.atEnd.merge(d.fs, st)
	}
}

// build compiles the component's body.
func (c *ClientCompileContext) newDeriver() *deriver {
	d := &deriver{c: c, comp: c.Comp, fl: c.flow, fs: c.flow.fs, vars: map[ast.Stmt]string{}, late: map[string]bool{}}
	for _, eff := range c.Comp.PageEffects {
		if eff.Var != "" && !c.flow.all {
			d.vars[eff.Stmt] = eff.Var
		}
	}
	return d
}

func (d *deriver) pos(n ast.Node) int {
	return d.c.Unit.Extracted.MapOffset(d.c.Unit.Fset.Position(n.Pos()).Offset)
}

func (d *deriver) src(n ast.Node) string {
	return sliceNode(d.c.Unit.Extracted.GoSource, d.c.Unit.Fset, n)
}

func (d *deriver) errAt(n ast.Node, msg string, sug ...string) error {
	return NewError(d.c.Unit.File, d.c.Unit.Original, d.pos(n), msg, sug...)
}

// build compiles the component's statements.
func (d *deriver) build() {
	c := d.c.cloneScope(ModeRender)
	c.localVars, c.localTypes, c.blockDecl = map[string]bool{}, map[string]string{}, map[string]bool{}
	c.topNames, c.vars = map[string]bool{}, map[string]string{}
	if d.fl.all {
		d.fl.state = nil
	}
	for _, p := range d.comp.Params { // a component the browser renders may give a parameter a new value
		if _, assigned := d.comp.Derived[p.Name]; assigned && d.fl.all {
			c.declare(p.Name, c.canonHere(p.Type))
			c.topNames[p.Name] = true
			d.root = append(d.root, &dnode{kind: dLeaf, js: fmt.Sprintf("%s__p.%s;", letMark(p.Name), p.Name),
				reads: needs{}, kills: []string{p.Name}, fresh: []string{p.Name}})
		}
	}
	d.root = append(d.root, d.list(d.comp.BodyStmts, c, flowAt{top: true}).nodes...)
	d.c.absorb(c)
	d.fs.settle()
	if d.atEnd != nil { // for the markup of the returns the server decides
		d.fl.state = d.atEnd
	}
	d.c.vars = map[string]string{}
	for name, id := range c.vars {
		if c.topNames[name] {
			d.c.vars[name] = id
		}
	}
}

// flowAt is where a statement is.
type flowAt struct {
	top    bool
	ctrl   bool   // state decides whether it runs
	late   bool   // ... only because a return before it depends on state
	hoist  *hoist // where conditions in it are decided; nil: before the statement itself
	inLoop bool
	sure   *formula // that some round of the loop ran it, for a statement under a condition the server decides there
}

func (d *deriver) list(stmts []ast.Stmt, c *ClientCompileContext, at flowAt) *dblock {
	out := &dblock{}
	var left *hoist // of the statement before, when state can make that one leave
	for _, st := range stmts {
		if left != nil {
			left.also = append(left.also, d.fl.newHoist(st))
			left = nil
		}
		here, inner := at, len(d.leaving)
		if here.hoist == nil {
			here.hoist = d.fl.newHoist(st)
			outer := d.fl.around
			d.fl.around = fTrue // it only runs where the conditions around it hold
			out.nodes = append(out.nodes, d.stmt(st, c, here))
			d.fl.around = outer
		} else {
			out.nodes = append(out.nodes, d.stmt(st, c, here))
		}
		if rets, _ := d.returnsIn(st); len(rets) > 0 || jumps(st) {
			at.sure = nil
		}
		if !at.ctrl && d.leaves(st) {
			// State decides whether the rest runs, so the server decides its conditions before this statement
			at.ctrl, at.hoist = true, here.hoist
			at.late = true
			left = here.hoist
			left.assigned = assignedNames(st, nil)
			if hidden, _ := d.comp.hiddenWrites(st); len(hidden) > 0 {
				left.assigned = append(left.assigned, hidden...)
			}
			left.also = append(left.also, d.leaving[inner:]...)
			d.leaving = append(d.leaving[:inner], left)
		}
	}
	return out
}

// leaves reports whether state can make st leave the component, or the loop or switch it is in.
func (d *deriver) leaves(st ast.Stmt) bool {
	found := false
	ast.Inspect(st, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			if r := d.fl.returns[x]; r != nil && r.Reactive {
				found = true
			}
		case *ast.ForStmt, *ast.RangeStmt:
			if n != ast.Node(st) {
				break
			}
		case *ast.IfStmt:
			if d.reactive(x.Cond) && hasJump(x) {
				found = true
			}
		}
		return !found
	})
	return found
}

func jumps(st ast.Stmt) bool {
	_, isJump := st.(*ast.BranchStmt)
	return isJump || hasJump(st)
}

// hasJump reports whether st has a break or continue of a loop or switch around it.
func hasJump(st ast.Node) bool {
	found := false
	ast.Inspect(st, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncLit, *ast.ForStmt, *ast.RangeStmt, *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt:
			return false
		case *ast.BranchStmt:
			found = found || x.Tok != token.FALLTHROUGH
		}
		return !found
	})
	return found
}

func (d *deriver) reactive(n ast.Node) bool {
	if d.fl.all {
		return true
	}
	found := exprReadsReactive(n, d.comp)
	ast.Inspect(n, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && d.comp.isReactiveName(id.Name) {
			found = true
		}
		return !found
	})
	return found
}

// returnsIn returns the component's returns in st.
func (d *deriver) returnsIn(st ast.Node) (out []*flowReturn, reactive bool) {
	ast.Inspect(st, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			if r := d.fl.returns[x]; r != nil {
				out = append(out, r)
				reactive = reactive || r.Reactive
			}
		}
		return true
	})
	return out, reactive
}

// matters reports whether st computes something the browser computes too.
func (d *deriver) matters(st ast.Stmt) bool {
	if d.fl.all || stmtAssignsReactive(st, d.comp.ReactiveNames) {
		return true
	}
	if _, reactive := d.returnsIn(st); reactive {
		return true
	}
	found := false
	if len(d.vars) > 0 {
		ast.Inspect(st, func(n ast.Node) bool {
			if s, ok := n.(ast.Stmt); ok && d.vars[s] != "" {
				found = true
			}
			return !found
		})
	}
	return found
}

// assignedNames returns the names st assigns that are declared outside it.
func assignedNames(st ast.Node, declared map[string]bool) []string {
	var out []string
	add := func(id *ast.Ident) {
		if id != nil && id.Name != "_" && !declared[id.Name] {
			out = append(out, id.Name)
		}
	}
	own := copySet(declared)
	var scopes []map[string]bool // own, outside each node being visited
	ast.Inspect(st, func(n ast.Node) bool {
		if n == nil {
			own, scopes = scopes[len(scopes)-1], scopes[:len(scopes)-1]
			return false
		}
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		scopes = append(scopes, own)
		switch n.(type) {
		case *ast.BlockStmt, *ast.IfStmt, *ast.ForStmt, *ast.RangeStmt, *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.CaseClause, *ast.CommClause:
			own = copySet(own)
		}
		switch x := n.(type) {
		case *ast.AssignStmt:
			for _, lhs := range x.Lhs {
				id := rootIdent(lhs)
				if id == nil || own[id.Name] {
					continue
				}
				if x.Tok == token.DEFINE {
					if n != st {
						own[id.Name] = true
					}
					continue
				}
				add(id)
			}
		case *ast.ValueSpec:
			for _, id := range x.Names {
				own[id.Name] = true
			}
		case *ast.RangeStmt:
			for _, kv := range []ast.Expr{x.Key, x.Value} {
				if id, ok := kv.(*ast.Ident); ok {
					if x.Tok == token.DEFINE {
						own[id.Name] = true
					} else if !own[id.Name] {
						add(id)
					}
				}
			}
		case *ast.IncDecStmt:
			if id := rootIdent(x.X); id != nil && !own[id.Name] {
				add(id)
			}
		case *ast.CallExpr:
			if len(x.Args) > 0 && isMutatingCall(x) {
				if id := rootIdent(x.Args[0]); id != nil && !own[id.Name] {
					add(id)
				}
			}
		}
		return true
	})
	return out
}

// loopNames returns every name a loop declares or assigns.
func loopNames(st ast.Stmt) map[string]bool {
	out := map[string]bool{}
	ast.Inspect(st, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.AssignStmt:
			for _, lhs := range x.Lhs {
				if id := rootIdent(lhs); id != nil {
					out[id.Name] = true
				}
			}
		case *ast.ValueSpec:
			for _, id := range x.Names {
				out[id.Name] = true
			}
		case *ast.RangeStmt:
			for _, kv := range []ast.Expr{x.Key, x.Value} {
				if id, ok := kv.(*ast.Ident); ok {
					out[id.Name] = true
				}
			}
		case *ast.IncDecStmt:
			if id := rootIdent(x.X); id != nil {
				out[id.Name] = true
			}
		}
		return true
	})
	return out
}

// compile runs f, recording in n what the code it compiles reads.
func (d *deriver) compile(c *ClientCompileContext, n *dnode, at flowAt, f func(c *ClientCompileContext) error) {
	fl := d.fl
	reads, now, hoist, inD := fl.reads, fl.now, fl.hoist, fl.inD
	if n.reads == nil {
		n.reads, n.now = needs{}, map[string]bool{}
	}
	fl.reads, fl.now, fl.hoist, fl.inD = n.reads, n.now, at.hoist, true
	outer := *c
	// What it calls is only part of the page's JavaScript once something needs n
	if n.deps == nil {
		n.deps = &ClientCompileContext{ServerCalls: map[string]*FuncInfo{}, HelperFuncs: map[string]*FuncInfo{},
			BrowserComps: map[string]*ComponentInfo{}}
	}
	c.ServerCalls, c.HelperFuncs, c.BrowserComps = n.deps.ServerCalls, n.deps.HelperFuncs, n.deps.BrowserComps
	if err := f(c); err != nil && n.err == nil {
		n.err = err
	}
	c.ServerCalls, c.HelperFuncs, c.BrowserComps = outer.ServerCalls, outer.HelperFuncs, outer.BrowserComps
	fl.reads, fl.now, fl.hoist, fl.inD = reads, now, hoist, inD
}

func (d *deriver) stmt(st ast.Stmt, c *ClientCompileContext, at flowAt) *dnode {
	n := &dnode{pos: d.pos(st)}
	rets, _ := d.returnsIn(st)
	if ret, ok := st.(*ast.ReturnStmt); ok {
		d.returnStmt(n, ret, c, at)
		return n
	}
	hidden, _ := d.comp.hiddenWrites(st)
	for _, name := range hidden {
		if d.comp.ReactiveNames[name] {
			n.kind, n.writes = dLeaf, hidden
			c.hold(name, nil, "")
			n.err = d.errAt(st, fmt.Sprintf("this changes %q through a function or a pointer, which the browser can't follow, and it depends on state", name),
				fmt.Sprintf("Assign %q here, with what the function returns.", name))
		}
	}
	if n.err != nil {
		return n
	}
	if !at.inLoop && !d.matters(st) || d.serverOnly(st) {
		n.fixed = assignedNames(st, nil)
		if as, ok := st.(*ast.AssignStmt); ok && as.Tok == token.DEFINE {
			for _, id := range declaredIdents(as) {
				if c.blockDecl["="+id.Name] { // `rows, err := ...` gives an err declared above a new value
					n.fixed = append(n.fixed, id.Name)
				}
			}
		}
		for _, id := range d.declares(st) {
			c.blockDecl["="+id.Name] = true
			if !at.top {
				d.blockLocal(c, st, id)
			}
		}
		if len(rets) > 0 {
			n.kind, n.returns = dExit, rets
			d.stateAtReturn()
			n.scope = d.inScope(c)
		}
		return n
	}
	for _, r := range rets {
		if !r.Reactive {
			n.returns = append(n.returns, r)
		}
	}
	switch s := st.(type) {
	case *ast.BlockStmt:
		n.kind = dBlock
		n.then = d.list(s.List, c.cloneScope(ModeRender), at)
	case *ast.IfStmt:
		d.ifStmt(n, s, c, at)
	case *ast.ForStmt, *ast.RangeStmt:
		d.loop(n, s, c, at)
	case *ast.SwitchStmt:
		d.switchStmt(n, s, c, at)
	case *ast.BranchStmt:
		n.kind, n.jump, n.js = dJump, s.Tok, c.mark(n.pos)+s.Tok.String()+";"
		c.leave(s.Tok.String())
		if s.Label != nil || s.Tok != token.BREAK && s.Tok != token.CONTINUE {
			n.err = d.errAt(s, fmt.Sprintf("a %s statement has no browser version, and the browser needs what this code computes from state",
				strings.TrimSpace(s.Tok.String()+" "+labelName(s))), "Use if/else, or move the code into a function that returns the value.")
		}
	case *ast.AssignStmt, *ast.IncDecStmt, *ast.DeclStmt, *ast.ExprStmt:
		d.leaf(n, st, c, at)
	case *ast.EmptyStmt:
	default:
		n.kind = dLeaf
		for name := range d.comp.ReactiveNames {
			if stmtAssignsReactive(st, map[string]bool{name: true}) {
				n.writes = append(n.writes, name)
				c.hold(name, nil, "")
			}
		}
		_, n.always = d.returnsIn(st)
		what := "this statement"
		switch st.(type) {
		case *ast.TypeSwitchStmt:
			what = "a type switch"
		case *ast.SelectStmt:
			what = "a select"
		case *ast.LabeledStmt:
			what = "a labeled statement"
		}
		n.err = d.errAt(st, what+" can't run in the browser, and what it computes or returns depends on state",
			"Use if/else, or compute the value in a function and assign it once.")
	}
	return n
}

func labelName(s *ast.BranchStmt) string {
	if s.Label != nil {
		return s.Label.Name
	}
	return ""
}

// serverOnly reports whether st is a statement the browser skips: a local function, a call for its effect.
func (d *deriver) serverOnly(st ast.Stmt) bool {
	switch s := st.(type) {
	case *ast.ExprStmt:
		call, ok := s.X.(*ast.CallExpr)
		return d.vars[st] == "" && !(ok && len(call.Args) > 0 && isMutatingCall(call))
	case *ast.AssignStmt:
		for _, rhs := range s.Rhs {
			if _, ok := rhs.(*ast.FuncLit); !ok {
				return false
			}
		}
		for _, lhs := range s.Lhs {
			if id, ok := lhs.(*ast.Ident); !ok || d.comp.ReactiveNames[id.Name] {
				return false
			}
		}
		return !d.fl.all || d.handlersOnly(s)
	case *ast.DeferStmt, *ast.GoStmt, *ast.SendStmt:
		return true
	case *ast.DeclStmt:
		gd, ok := s.Decl.(*ast.GenDecl)
		return ok && gd.Tok != token.VAR && gd.Tok != token.CONST
	}
	return false
}

func (d *deriver) handlersOnly(s *ast.AssignStmt) bool {
	for _, lhs := range s.Lhs {
		id, ok := lhs.(*ast.Ident)
		if !ok {
			return false
		}
		if _, isHandler := d.comp.LocalHandlers[id.Name]; !isHandler {
			return false
		}
	}
	return true
}

// declares returns the identifiers st declares in the block it is in.
func (d *deriver) declares(st ast.Stmt) []*ast.Ident {
	if as, ok := st.(*ast.AssignStmt); ok && as.Tok != token.DEFINE {
		return nil
	}
	return declaredIdents(st)
}

// blockLocal makes a local that st, in an inner block, computes on the server readable to the code after it.
func (d *deriver) blockLocal(c *ClientCompileContext, st ast.Stmt, id *ast.Ident) {
	if id.Name == "_" {
		return
	}
	delete(c.localVars, id.Name)
	if as, ok := st.(*ast.AssignStmt); ok && d.serverOnly(as) {
		c.hiddenNames[id.Name] = "a function declared in an inner block"
		return
	}
	c.blockLocals[id.Name] = c.blockKey(id)
	c.blockNodes[id.Name] = strings.Contains(d.src(st), "__lyn_jsx(")
	typ := ""
	if as, ok := st.(*ast.AssignStmt); ok {
		for i, lhs := range as.Lhs {
			if lhs != ast.Expr(id) {
				continue
			}
			if len(as.Rhs) == len(as.Lhs) {
				if x, err := ParseClientExpr(d.src(as.Rhs[i]), 0); err == nil {
					typ = defaultType(c.typeOf(x))
				}
			} else if x, err := ParseClientExpr(d.src(as.Rhs[0]), 0); err == nil {
				typ = defaultType(c.tupleType(x, i))
			}
		}
	}
	c.localTypes[id.Name] = typ
}

// inScope returns the component's derived locals the code at this point can read.
func (d *deriver) inScope(c *ClientCompileContext) []string {
	var out []string
	for name := range d.comp.Derived {
		if c.localVars[name] {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

func (d *deriver) expr(c *ClientCompileContext, e ast.Expr) (string, error) {
	node, err := d.parse(c, e)
	if err != nil {
		return "", err
	}
	return c.emitNode(node, false)
}

func (d *deriver) parse(c *ClientCompileContext, e ast.Expr) (cNode, error) {
	node, err := ParseClientExpr(d.src(e), d.pos(e))
	if err != nil {
		return nil, d.unsupported(e, err)
	}
	return node, nil
}

func (d *deriver) unsupported(n ast.Node, err error) error {
	off := d.pos(n)
	if se, ok := err.(*clientSyntaxError); ok {
		off = se.Offset
	}
	return NewError(d.c.Unit.File, d.c.Unit.Original, off,
		"this statement computes a value from state for the browser, but "+err.Error())
}

// leaf compiles a statement without statements of its own.
func (d *deriver) leaf(n *dnode, st ast.Stmt, c *ClientCompileContext, at flowAt) {
	n.kind = dLeaf
	if v := d.vars[st]; v != "" {
		kind, arg, _ := matchLynPageEffectStmt(st)
		n.kills = []string{v}
		if kind == "head" && at.inLoop {
			n.err = d.errAt(st, "lyn.PageHead() in a loop can't run in the browser, and it depends on state",
				"Build one string in the loop and call lyn.PageHead() once, after it.")
			return
		}
		d.compile(c, n, at, func(c *ClientCompileContext) error {
			js, err := d.expr(c, arg)
			n.js = c.mark(n.pos) + v + " = " + js + ";"
			return err
		})
		return
	}
	nodes, err := ParseClientStmts(d.src(st), n.pos)
	if err != nil {
		n.err = d.unsupported(st, err)
		for _, id := range declaredIdents(st) {
			n.kills = append(n.kills, id.Name)
			c.hold(id.Name, nil, "")
		}
		for _, id := range d.declares(st) {
			n.fresh = append(n.fresh, id.Name)
			c.declare(id.Name, "")
		}
		return
	}
	whole := nodes
	nodes, fixed := d.computed(nodes)
	for _, id := range d.declares(st) {
		if containsStr(fixed, id.Name) {
			c.blockDecl["="+id.Name] = true
			if !at.top {
				d.blockLocal(c, st, id)
			}
			continue
		}
		if id.Name != "_" && !(c.blockDecl[id.Name] && c.localVars[id.Name]) {
			n.fresh = append(n.fresh, id.Name)
		}
		delete(c.blockLocals, id.Name)
		delete(c.hiddenNames, id.Name)
	}
	for _, node := range nodes {
		d.effects(n, node)
	}
	n.fixed = append(n.fixed, fixed...)
	for _, name := range append(append([]string{}, n.kills...), n.writes...) {
		if !c.localVars[name] && !containsStr(n.fresh, name) {
			n.fixed = append(n.fixed, name) // the server's: the browser gets its last value
		}
	}
	vars := copyNames(c.vars)
	late := (d.fl.all || at.late) && d.onlyLate(st)
	if late {
		for _, id := range declaredIdents(st) {
			d.late[id.Name] = true
		}
	}
	rpcs := d.fl.rpcs
	held := map[string]*value{}
	d.fl.held = nil
	d.compile(c, n, at, func(c *ClientCompileContext) error {
		if c.splits() {
			c.conds, c.held = c.values(nodes, held), held
			d.fl.rhs, d.fl.split = d.valueExprs(c, st, whole), d.split
		}
		c.leaf = true
		js, err := c.emitStmts(nodes)
		c.leaf, c.conds, c.held = false, nil, nil
		n.js = js
		if late && len(n.kills)+len(n.writes) > 0 {
			name := append(append([]string{}, n.kills...), n.writes...)[0]
			if err != nil {
				return d.lateError(st, name, err)
			}
			if d.fl.rpcs != rpcs {
				return d.lateError(st, name, fmt.Errorf("it calls a function that only runs on the server"))
			}
		}
		return err
	})
	if n.err != nil { // (the code after it is compiled too, and may read what it declares)
		for _, name := range n.fresh {
			if !c.localVars[name] {
				c.declare(name, "")
			}
		}
	}
	for _, name := range append(append([]string{}, n.kills...), n.writes...) {
		if containsStr(n.fresh, name) {
			c.vars[name] = fmt.Sprintf("%s@%d", name, n.pos)
		} else if vars[name] != "" {
			c.vars[name] = vars[name]
		}
		only := ""
		if key, sure := c.step(name, d.fl.held); sure != nil && at.inLoop && !at.ctrl && at.sure == nil {
			only, at.sure = key, sure
		}
		c.hold(name, held[name], only)
		if at.sure != nil && len(d.fl.exits) > 0 && c.vars[name] != "" {
			x := d.fl.exits[len(d.fl.exits)-1]
			if x.sure[c.vars[name]] == nil {
				x.sure[c.vars[name]] = fFalse
			}
			x.sure[c.vars[name]] = d.fs.or(x.sure[c.vars[name]], at.sure)
		}
	}
	for _, name := range n.fresh {
		if at.top {
			c.topNames[name] = true
		} else {
			delete(c.topNames, name)
		}
	}
	if len(n.kills)+len(n.writes) == 0 {
		n.kind, n.err = dStatic, nil
	}
}

// valueExprs returns the Go of the values st, parsed as nodes, gives locals of type bool: conditions, which are decided
// like those of an if.
func (d *deriver) valueExprs(c *ClientCompileContext, st ast.Stmt, nodes []cNode) map[cNode]ast.Expr {
	out := map[cNode]ast.Expr{}
	as, ok := st.(*ast.AssignStmt)
	if !ok || len(as.Rhs) != len(as.Lhs) || len(nodes) != 1 {
		return out
	}
	var targets, values []cNode
	switch x := nodes[0].(type) {
	case *cAssign:
		targets, values = []cNode{x.Target}, []cNode{x.Value}
	case *cMultiAssign:
		targets, values = x.Targets, x.Values
	}
	for i, v := range values {
		if len(values) == len(as.Rhs) && (as.Tok == token.DEFINE || c.typeOf(targets[i]) == "bool") {
			out[v] = as.Rhs[i]
		}
	}
	return out
}

// computed leaves out what `total, rows := n*2, loadRows()` gives names that don't depend on state (fixed): the server
// computes them, and sends them if needed.
func (d *deriver) computed(nodes []cNode) (out []cNode, fixed []string) {
	if d.fl.all {
		return nodes, nil
	}
	stays := func(name string) bool {
		if name == "_" || name == "" || d.comp.isReactiveName(name) {
			return true
		}
		fixed = append(fixed, name)
		return false
	}
	for _, node := range nodes {
		switch x := node.(type) {
		case *cMultiAssign:
			if len(x.Targets) != len(x.Values) {
				break
			}
			rest := &cMultiAssign{Op: x.Op, Offset: x.Offset}
			for i, t := range x.Targets {
				if stays(cRootName(t)) {
					rest.Targets, rest.Values = append(rest.Targets, t), append(rest.Values, x.Values[i])
				}
			}
			node = rest
			if len(rest.Targets) == 1 {
				node = &cAssign{Op: x.Op, Target: rest.Targets[0], Value: rest.Values[0], Offset: x.Offset}
			}
		case *cVarDecl:
			if len(x.Values) != 0 && len(x.Values) != len(x.Names) {
				break
			}
			rest := &cVarDecl{Const: x.Const, Type: x.Type, Offset: x.Offset}
			for i, name := range x.Names {
				if stays(name) {
					rest.Names = append(rest.Names, name)
					if len(x.Values) > 0 {
						rest.Values = append(rest.Values, x.Values[i])
					}
				}
			}
			if len(rest.Names) == 0 {
				continue
			}
			node = rest
		}
		out = append(out, node)
	}
	return out, fixed
}

// onlyLate reports whether the browser computes what st assigns only because a return before it depends on state.
func (d *deriver) onlyLate(st ast.Stmt) bool {
	only := true
	ast.Inspect(st, func(n ast.Node) bool {
		id, ok := n.(*ast.Ident)
		if !ok {
			return only
		}
		if d.fl.all {
			if d.comp.StateMap[id.Name] != nil {
				only = false
			}
			return only
		}
		if as, ok := st.(*ast.AssignStmt); ok {
			for _, lhs := range as.Lhs {
				if lhs == ast.Expr(id) {
					return only
				}
			}
		}
		if id.Name != "_" && d.comp.isReactiveName(id.Name) && !d.late[id.Name] && !d.declaredBy(st, id) {
			only = false
		}
		return only
	})
	return only
}

func (d *deriver) declaredBy(st ast.Stmt, id *ast.Ident) bool {
	for _, x := range d.declares(st) {
		if x == id {
			return true
		}
	}
	return false
}

func (d *deriver) lateError(st ast.Stmt, name string, err error) error {
	why := err.Error()
	if ce, ok := err.(*CompileError); ok {
		why = ce.Message
	}
	if d.fl.all {
		return d.errAt(st, fmt.Sprintf("the browser renders <%s>, so it has to compute %q too, and it can't: %s", d.comp.Name, name, why),
			"Compute it in the component that renders this one and pass it as a prop.")
	}
	return d.errAt(st, fmt.Sprintf("%q is computed after a return that depends on state, so the browser has to compute it, and it can't: %s", name, why),
		"Move it above the first return that depends on state: the server then computes it once and sends it.")
}

// effects notes which names a statement changes.
func (d *deriver) effects(n *dnode, st cNode) {
	target := func(t cNode, op string) {
		id, isIdent := t.(*cIdent)
		root := cRootName(t)
		if root == "" || root == "_" || isIdent && id.Name == "_" {
			return
		}
		if isIdent && (op == "=" || op == ":=") {
			n.kills = append(n.kills, root)
		} else {
			n.writes = append(n.writes, root)
		}
	}
	switch x := st.(type) {
	case *cAssign:
		target(x.Target, x.Op)
	case *cMultiAssign:
		for _, t := range x.Targets {
			target(t, x.Op)
		}
	case *cIncDec:
		target(x.Target, x.Op)
	case *cVarDecl:
		for _, name := range x.Names {
			if name != "_" {
				n.kills = append(n.kills, name)
			}
		}
	case *cCall:
		if len(x.Args) > 0 {
			target(&cMember{Obj: x.Args[0]}, "")
		}
	}
}

// cond compiles the condition of a statement. here is not nil for an if whose condition always runs where it is: when
// the server decides all of it, that is recorded there, not evaluated ahead.
func (d *deriver) cond(c *ClientCompileContext, e ast.Expr, here *[]bodyEdit) (js string, tree *condTree, err error) {
	if !c.decides() {
		js, err = d.expr(c, e)
		return js, nil, err
	}
	tree, err = d.split(c, e)
	if err != nil {
		return "", nil, err
	}
	if !tree.split() {
		js, err = d.expr(c, e)
		return js, tree, err
	}
	if tree.op == 's' && here != nil {
		tree.inBody = true
		id := c.condID(tree)
		start, end := d.c.Unit.Fset.Position(e.Pos()).Offset, d.c.Unit.Fset.Position(e.End()).Offset
		*here = append(*here, bodyEdit{start: start, end: start, order: 3, rep: fmt.Sprintf("__lyn.Cond(%d, bool(", id)},
			bodyEdit{start: end, end: end, order: 1, rep: "))"})
		js, err = c.decidedJS(tree, id)
		return js, tree, err
	}
	js, err = c.emitTree(tree)
	return js, tree, err
}

// outcome is st where tree is want (nil: nothing is known about it).
func (d *deriver) outcome(c *ClientCompileContext, st *flowState, tree *condTree, want bool) *flowState {
	if st == nil || tree == nil {
		return st
	}
	return c.narrow(st, tree, want)
}

func reachOf(st *flowState) *formula {
	if st == nil {
		return fTrue
	}
	return st.reach
}

func (d *deriver) split(c *ClientCompileContext, e ast.Expr) (*condTree, error) {
	node, err := d.parse(c, e)
	if err != nil {
		// The server can still decide it when the browser has no version of it
		if !d.reactive(e) && !mentions(e, d.fl.loop) {
			return d.static(e, nil, false), nil
		}
		return nil, err
	}
	if static, varies := c.isStatic(node); static {
		return d.static(e, node, varies), nil
	}
	switch x := e.(type) {
	case *ast.ParenExpr:
		return d.split(c, x.X)
	case *ast.UnaryExpr:
		if x.Op == token.NOT {
			k, err := d.split(c, x.X)
			return &condTree{op: '!', kids: []*condTree{k}}, err
		}
	case *ast.BinaryExpr:
		if x.Op != token.LAND && x.Op != token.LOR {
			break
		}
		l, err := d.split(c, x.X)
		if err != nil {
			return nil, err
		}
		r, err := d.split(c, x.Y)
		if err != nil {
			return nil, err
		}
		return (&condTree{op: x.Op.String()[0], kids: []*condTree{l, r}}).join(), nil
	}
	return c.plainCond(node), nil
}

func mentions(n ast.Node, names map[string]bool) bool {
	found := false
	ast.Inspect(n, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && names[id.Name] {
			found = true
		}
		return !found
	})
	return found
}

func (d *deriver) static(e ast.Expr, node cNode, varies bool) *condTree {
	off := func(p token.Pos) int { return d.c.Unit.Fset.Position(p).Offset }
	t := &condTree{op: 's', src: d.src(e), node: node, varies: varies}
	hasFunc := false
	ast.Inspect(e, func(n ast.Node) bool {
		_, ok := n.(*ast.FuncLit)
		hasFunc = hasFunc || ok
		return !hasFunc
	})
	if !hasFunc { // (its statements carry line markers)
		t.ranges = [][2]int{{off(e.Pos()), off(e.End())}}
	}
	return t
}

func (d *deriver) ifStmt(n *dnode, s *ast.IfStmt, c *ClientCompileContext, at flowAt) {
	n.kind = dIf
	if s.Init != nil {
		c = c.cloneScope(ModeRender)
		in := at
		in.top = false
		n.init = d.stmt(s.Init, c, in)
	}
	fl := d.fl
	from := fl.state
	var tree *condTree
	d.compile(c, n, at, func(c *ClientCompileContext) error {
		here := &fl.edits
		if at.ctrl {
			here = nil
		}
		js, cond, err := d.cond(c, s.Cond, here)
		n.js, tree = c.mark(n.pos)+"if(__pe.go.bool("+js+"))", cond
		return err
	})
	then, els := d.outcome(c, from, tree, true), d.outcome(c, from, tree, false)
	n.yes, n.no = reachOf(then), reachOf(els)
	in := at
	in.top = false
	if d.reactive(s.Cond) || s.Init != nil && stmtAssignsReactive(s.Init, d.comp.ReactiveNames) {
		in.ctrl, in.late = true, false
	} else if !at.ctrl {
		in.hoist = nil
	}
	outer := fl.around
	fl.around = d.fs.and(outer, n.yes)
	var ends *flowState
	if at.inLoop && tree != nil && tree.op == 's' && tree.inBody {
		in.sure = c.leafTruth(tree, c.condID(tree)).yes
	}
	c.branch(then, &ends, func() { n.then = d.list(s.Body.List, c.cloneScope(ModeRender), in) })
	in.sure = nil
	c.branch(els, &ends, func() { d.elseOf(n, s, c, at, in, outer) })
	fl.around = outer
}

func (d *deriver) elseOf(n *dnode, s *ast.IfStmt, c *ClientCompileContext, at, in flowAt, outer *formula) {
	fl := d.fl
	if s.Else != nil {
		fl.around = d.fs.and(outer, n.no)
		if in.hoist == nil {
			in.hoist = fl.newHoist(s.Else)
			fl.around = fTrue
		}
		if blk, ok := s.Else.(*ast.BlockStmt); ok {
			if !in.ctrl {
				in.hoist = nil
			}
			n.els = d.list(blk.List, c.cloneScope(ModeRender), in)
		} else {
			n.els = &dblock{nodes: []*dnode{d.stmt(s.Else, c.cloneScope(ModeRender), in)}}
		}
	}
}

func (d *deriver) loop(n *dnode, st ast.Stmt, c *ClientCompileContext, at flowAt) {
	n.kind = dLoop
	fl := d.fl
	outerLoop, outerAround := fl.loop, fl.around
	fl.loop = copySet(fl.loop)
	for name := range loopNames(st) {
		fl.loop[name] = true
	}
	exit := c.enterLoop(assignedNames(st, nil), true)
	sub := c.cloneScope(ModeRender)
	in := at
	in.top, in.inLoop = false, true
	var body []ast.Stmt
	switch s := st.(type) {
	case *ast.ForStmt:
		body = s.Body.List
		d.compile(sub, n, at, func(c *ClientCompileContext) error {
			var parts [3]string
			for i, h := range []ast.Stmt{s.Init, exprStmt(s.Cond), s.Post} {
				if h == nil {
					continue
				}
				if i == 1 {
					js, err := d.expr(c, s.Cond)
					if err != nil {
						return err
					}
					parts[i] = js
					continue
				}
				nodes, err := ParseClientStmts(d.src(h), d.pos(h))
				if err != nil || len(nodes) != 1 {
					if err == nil {
						err = fmt.Errorf("this loop has no browser version")
					}
					return d.unsupported(h, err)
				}
				switch x := nodes[0].(type) {
				case *cMultiAssign:
					parts[i], err = c.emitMultiAssign(x)
					if i == 0 && err == nil {
						return d.errAt(h, "a loop with several variables can't run in the browser, and what it computes depends on state",
							"Declare the others before the loop.")
					}
					parts[i] = strings.TrimSuffix(parts[i], ";")
				default:
					parts[i], err = c.emitNode(x, false)
				}
				if err != nil {
					return err
				}
				n.keep = append(n.keep, assignedNames(h, nil)...)
			}
			for name := range identsIn(d.c.Unit, st) {
				if s.Cond != nil && mentions(s.Cond, map[string]bool{name: true}) || s.Post != nil && mentions(s.Post, map[string]bool{name: true}) {
					n.keep = append(n.keep, name)
				}
			}
			n.js = c.mark(n.pos) + fmt.Sprintf("for(%s;%s;%s)", parts[0], parts[1], parts[2])
			return nil
		})
		if s.Init != nil {
			for _, id := range d.declares(s.Init) {
				n.fresh = append(n.fresh, id.Name)
			}
		}
		in.ctrl = in.ctrl || s.Cond != nil && d.reactive(s.Cond) || s.Init != nil && d.reactive(s.Init) || s.Post != nil && d.reactive(s.Post)
	case *ast.RangeStmt:
		body = s.Body.List
		d.compile(sub, n, at, func(c *ClientCompileContext) error {
			iter, err := d.parse(c, s.X)
			if err != nil {
				return err
			}
			r := &cForRange{Iter: iter, Offset: n.pos}
			if id, ok := s.Key.(*ast.Ident); ok {
				r.Key = id.Name
			}
			if id, ok := s.Value.(*ast.Ident); ok {
				r.Val = id.Name
			}
			if s.Tok == token.ASSIGN && (d.readOutside(s, r.Key) || d.readOutside(s, r.Val)) {
				return d.errAt(s, "a range over variables declared before the loop can't run in the browser, and what it computes depends on state",
					"Declare them in the loop: `for i, x := range xs`.")
			}
			n.js, err = c.emitRangeHeader(r)
			return err
		})
		for _, kv := range []ast.Expr{s.Key, s.Value} {
			if id, ok := kv.(*ast.Ident); ok && id.Name != "_" {
				n.fresh = append(n.fresh, id.Name)
				delete(sub.blockLocals, id.Name)
				delete(sub.topNames, id.Name)
			}
		}
		in.ctrl = in.ctrl || d.reactive(s.X)
	}
	for _, s := range body {
		if !in.ctrl && d.leaves(s) {
			in.ctrl = true // it can leave the loop, so the rounds after this one depend on state
		}
	}
	if in.ctrl {
		if !at.ctrl {
			in.late = false
		}
	} else {
		in.hoist = nil
	}
	sub.blockDecl = map[string]bool{}
	in.sure = nil
	n.then = d.list(body, sub, in)
	fl.loop, fl.around = outerLoop, outerAround
	var post []string
	if s, ok := st.(*ast.ForStmt); ok && s.Post != nil {
		post = assignedNames(s.Post, nil)
	}
	c.leaveLoop(exit, post)
}

// readOutside reports whether code outside the loop uses its variable name, which is declared before it.
func (d *deriver) readOutside(loop ast.Stmt, name string) bool {
	used := false
	for _, st := range d.comp.BodyStmts {
		ast.Inspect(st, func(n ast.Node) bool {
			if n == nil || used || n == ast.Node(loop) {
				return false
			}
			if _, ok := n.(*ast.ValueSpec); ok {
				return false
			}
			id, ok := n.(*ast.Ident)
			used = ok && id.Name == name && name != "_"
			if _, isJSX := jsxPlaceholderID(n); isJSX {
				used = used || identsIn(d.c.Unit, n)[name]
			}
			return !used
		})
	}
	return used
}

func exprStmt(e ast.Expr) ast.Stmt {
	if e == nil {
		return nil
	}
	return &ast.ExprStmt{X: e}
}

func (d *deriver) switchStmt(n *dnode, s *ast.SwitchStmt, c *ClientCompileContext, at flowAt) {
	n.kind = dSwitch
	fl, fs := d.fl, d.fs
	off := func(p token.Pos) int { return d.c.Unit.Fset.Position(p).Offset }
	if s.Init != nil {
		c = c.cloneScope(ModeRender)
		in := at
		in.top, in.inLoop = false, true // the browser runs it too
		n.init = d.stmt(s.Init, c, in)
	}
	var clauses []*ast.CaseClause
	reactive := s.Tag != nil && d.reactive(s.Tag) || s.Init != nil && stmtAssignsReactive(s.Init, d.comp.ReactiveNames)
	varies := s.Init != nil || s.Tag != nil && mentions(s.Tag, fl.loop)
	for _, cl := range s.Body.List {
		cc, ok := cl.(*ast.CaseClause)
		if !ok {
			continue
		}
		clauses = append(clauses, cc)
		for _, e := range cc.List {
			reactive = reactive || d.reactive(e)
			varies = varies || mentions(e, fl.loop)
		}
	}
	in := at
	in.top = false
	if reactive {
		in.ctrl, in.late = true, false
	} else if !at.ctrl {
		in.hoist = nil
	}
	in.sure = nil
	from := fl.state
	noCase := true // without a default it can run none
	none := from
	whens := make([]*flowState, len(clauses))
	for i := range whens {
		whens[i] = from
	}
	n.cases = make([]dcase, len(clauses))
	for _, cc := range clauses {
		if cc.List == nil {
			noCase = false
		}
		ast.Inspect(cc, func(x ast.Node) bool {
			if b, ok := x.(*ast.BranchStmt); ok && b.Tok == token.FALLTHROUGH {
				n.err = d.errAt(b, "fallthrough has no browser version, and the browser needs what this switch computes from state",
					"List the values in one case, or use if/else.")
			}
			return n.err == nil
		})
	}
	d.compile(c, n, at, func(c *ClientCompileContext) error {
		if !reactive && !varies && c.decides() {
			// The server decides which case runs
			id := fl.cases
			fl.cases++
			took := fmt.Sprintf("__lyn.Took(%d)", id)
			if at.ctrl {
				var pick strings.Builder
				fmt.Fprintf(&pick, "switch %s { ", d.srcOr(s.Tag))
				for i, cc := range clauses {
					exprs := make([]string, len(cc.List))
					for j, e := range cc.List {
						exprs[j] = d.src(e)
					}
					head := "default"
					if len(exprs) > 0 {
						head = "case " + strings.Join(exprs, ", ")
					}
					fmt.Fprintf(&pick, "%s: return %d; ", head, i+1)
				}
				if err := c.decideAhead(fl.around, fmt.Sprintf("__lyn.DecideCase(%d, func() int { %s }; return 0 })", id, pick.String()), n.pos); err != nil {
					return err
				}
			} else {
				for i, cc := range clauses {
					fl.edits = append(fl.edits, bodyEdit{start: off(cc.Colon) + 1, end: off(cc.Colon) + 1, order: 0,
						rep: fmt.Sprintf(" __lyn.Case(%d, %d);", id, i+1)})
				}
			}
			key := fmt.Sprintf("$w%d", id)
			c.send(key, took)
			fl.outcomes["p:"+key] = true
			for i, cc := range clauses {
				runs := fs.newAtom(atom{Go: fmt.Sprintf("%s == %d", took, i+1)})
				whens[i], none = from.when(fs, runs), none.when(fs, fs.not(runs))
				n.cases[i].js = fmt.Sprintf("case %d:", i+1)
				if cc.List == nil && len(clauses) == 1 {
					n.cases[i].js = "default:"
				}
			}
			n.js = c.mark(n.pos) + "{switch(__p." + key + "){"
			return nil
		}
		head := c.mark(n.pos) + "{"
		tagVar := ""
		var tag cNode
		if s.Tag != nil {
			if c.splits() {
				tag, _ = d.parse(c, s.Tag)
			}
			tagJS, err := d.expr(c, s.Tag)
			if err != nil {
				return err
			}
			tagVar = fmt.Sprintf("__sw%d", n.pos)
			head += fmt.Sprintf("const %s=%s; ", tagVar, tagJS)
		}
		n.js = head + "switch(true){"
		reach := from
		for i, cc := range clauses {
			if cc.List == nil {
				n.cases[i].js = "default:"
				continue
			}
			conds := make([]string, len(cc.List))
			var yes *flowState
			for j, e := range cc.List {
				var tree *condTree
				_, err := c.under(reach, func() (js string, err error) {
					if tagVar != "" {
						js, err = d.expr(c, e)
						conds[j] = fmt.Sprintf("__pe.go.eq(%s,%s)", tagVar, js)
						if value, perr := d.parse(c, e); perr == nil && tag != nil {
							tree = c.plainCond(&cBinary{Op: "==", Left: tag, Right: value})
						}
					} else {
						js, tree, err = d.cond(c, e, nil)
						conds[j] = "__pe.go.bool(" + js + ")"
					}
					return js, err
				})
				if err != nil {
					return err
				}
				if this := d.outcome(c, reach, tree, true); yes == nil || this == nil {
					yes = this
				} else {
					yes = yes.merge(fs, this)
				}
				reach = d.outcome(c, reach, tree, false)
			}
			whens[i] = yes
			n.cases[i].js = "case " + strings.Join(conds, "||") + ":"
		}
		for i, cc := range clauses {
			if cc.List == nil {
				whens[i] = reach
			}
		}
		none = reach
		return nil
	})
	n.none = reachOf(none)
	if !noCase {
		n.none = fFalse
	}
	outer := fl.around
	fl.state = from
	exit := c.enterLoop(nil, false)
	var ends *flowState
	for i, cc := range clauses {
		n.cases[i].when = reachOf(whens[i])
		fl.around = fs.and(outer, n.cases[i].when)
		c.branch(whens[i], &ends, func() { n.cases[i].body = d.list(cc.Body, c.cloneScope(ModeRender), in) })
	}
	if noCase {
		c.branch(none, &ends, func() {})
	}
	fl.around = outer
	c.leaveLoop(exit, nil)
}

func (d *deriver) srcOr(e ast.Expr) string {
	if e == nil {
		return ""
	}
	return d.src(e)
}

func (d *deriver) returnStmt(n *dnode, s *ast.ReturnStmt, c *ClientCompileContext, at flowAt) {
	n.kind, n.ret = dReturn, d.fl.returns[s]
	n.scope = d.inScope(c)
	if n.ret == nil || !n.ret.Reactive {
		d.stateAtReturn()
		c.leave("return")
		return
	}
	defer c.leave("return")
	if len(s.Results) != 1 {
		n.err = d.errAt(s, "a component returns one value")
		return
	}
	res := s.Results[0]
	for {
		p, ok := res.(*ast.ParenExpr)
		if !ok {
			break
		}
		res = p.X
	}
	d.compile(c, n, at, func(c *ClientCompileContext) error {
		js, err := d.expr(c.cloneScope(ModeRender), res)
		n.js = js
		return err
	})
}

// ---------------------------------------------------------------------------------------------
// What is needed where

// flowOut is what is needed where a statement can go: after it, after the loop or switch around it (break), in the
// loop's next round (continue). later names the server-only locals that can still be assigned there.
type flowOut struct {
	after, brk, cont           needs
	later, laterBrk, laterCont map[string]bool
}

// need computes when every statement and every name is needed, backwards.
func (d *deriver) need() (needs, error) {
	atReturn := d.fl.derived.clone()
	for _, eff := range d.vars {
		atReturn[eff] = fTrue
	}
	var errs []error // in reverse source order
	fail := func(err error) {
		if err != nil {
			errs = append(errs, err)
		}
	}
	fs := d.fs
	anyOf := func(names []string, out needs) *formula {
		f := fFalse
		for _, name := range names {
			f = fs.or(f, out.get(name))
		}
		return f
	}
	union := func(sets ...map[string]bool) map[string]bool {
		out := map[string]bool{}
		for _, s := range sets {
			for k, v := range s {
				if v {
					out[k] = true
				}
			}
		}
		return out
	}
	settled := true // false while a loop's needs are still growing: errors wait
	check := func(n *dnode, later map[string]bool) {
		if n.need == fFalse || !settled {
			return
		}
		fail(n.err)
		for name := range n.now {
			local, sent := strings.CutPrefix(name, "p:")
			if strings.HasPrefix(local, "$v") {
				_, local, _ = strings.Cut(local, "_")
			}
			if !sent || !later[local] {
				continue
			}
			fail(NewError(d.c.Unit.File, d.c.Unit.Original, n.pos,
				fmt.Sprintf("%q is read here and assigned again later, but the browser, which runs this when state changes, only has its last value", local),
				fmt.Sprintf("Use a new variable for the later value, or copy this one first (`%s0 := %s`).", local, local)))
		}
	}
	var stmt func(n *dnode, o flowOut) (needs, map[string]bool)
	block := func(b *dblock, o flowOut) (needs, map[string]bool) {
		if b == nil {
			return o.after, o.later
		}
		// A name the block declares is another variable than the one around it with the same name
		saved := needs{}
		for _, n := range b.nodes {
			for _, name := range n.fresh {
				if n.kind == dLeaf {
					saved[name] = o.after.get(name)
					if o.brk != nil {
						saved[name] = fs.or(saved[name], fs.or(o.brk.get(name), o.cont.get(name)))
					}
				}
			}
		}
		if len(saved) > 0 {
			o.after = o.after.clone()
			for name := range saved {
				delete(o.after, name)
			}
		}
		for i := len(b.nodes) - 1; i >= 0; i-- {
			o.after, o.later = stmt(b.nodes[i], o)
			if n := b.nodes[i]; n.kind == dLeaf {
				for _, name := range n.fresh {
					if saved[name] != nil && saved[name] != fFalse {
						o.after = o.after.clone()
						o.after[name] = saved[name]
					}
				}
			}
		}
		return o.after, o.later
	}
	stmt = func(n *dnode, o flowOut) (needs, map[string]bool) {
		if n.kind != dReturn && len(n.returns) > 0 {
			// Where the server took a return in n, the browser takes it too: the code after n isn't reached
			gone := fFalse
			for _, r := range n.returns {
				gone = fs.or(gone, d.fl.took[r])
			}
			rest := needs{}
			fs.merge(rest, o.after, fs.not(gone))
			o.after = rest
		}
		if n.init != nil {
			// What the header declares is another variable than one around it with the same name
			outer := needs{}
			o.after = o.after.clone()
			for _, name := range n.init.fresh {
				outer[name] = o.after.get(name)
				delete(o.after, name)
			}
			body := *n
			body.init, body.returns = nil, nil
			out, later := stmt(&body, o)
			n.need = body.need
			out, later = stmt(n.init, flowOut{after: out, later: later})
			out = out.clone()
			for name, f := range outer {
				delete(out, name)
				fs.addNeed(out, name, f)
			}
			return out, later
		}
		laterHere := o.later
		if len(n.fixed) > 0 {
			o.later = union(o.later)
			for _, name := range n.fixed {
				o.later[name] = true
			}
		}
		switch n.kind {
		case dStatic:
			return o.after, o.later
		case dLeaf:
			n.need = fs.or(anyOf(n.kills, o.after), anyOf(n.writes, o.after))
			if n.always {
				n.need = fTrue
			}
			if n.err != nil && len(n.kills)+len(n.writes) == 0 {
				n.need = fTrue
			}
			check(n, laterHere)
			before := o.after.clone()
			for _, name := range n.kills {
				delete(before, name)
			}
			fs.merge(before, n.reads, fs.possible(n.need))
			return before, o.later
		case dReturn, dExit:
			out, exits := needs{}, n.returns
			if n.kind == dReturn {
				exits = []*flowReturn{n.ret}
			}
			n.need = fTrue
			check(n, nil)
			for _, r := range exits {
				when := fTrue
				if r != nil && !r.Reactive {
					when = d.fl.took[r]
				}
				fs.merge(out, atReturn, when)
				if r == nil || r.Reactive {
					fs.merge(out, n.reads, fTrue)
				}
			}
			if n.kind == dExit {
				fs.merge(out, o.after, fTrue)
				return out, o.later
			}
			return out, nil
		case dJump:
			n.need = fTrue
			check(n, nil)
			if n.jump == token.CONTINUE {
				return o.cont, o.laterCont
			}
			return o.brk, o.laterBrk
		case dBlock:
			out, later := block(n.then, o)
			n.need = fTrue
			return out, later
		case dIf:
			in := o
			thenNeeds, thenLater := block(n.then, in)
			elseNeeds, elseLater := block(n.els, in)
			n.need = d.matter(n)
			check(n, union(thenLater, elseLater))
			out := needs{}
			fs.merge(out, thenNeeds, n.yes)
			fs.merge(out, elseNeeds, n.no)
			fs.merge(out, n.reads, fs.possible(n.need))
			later := union(thenLater, elseLater)
			return out, later
		case dSwitch:
			out, later := needs{}, union(o.later)
			fs.merge(out, o.after, n.none)
			for _, cs := range n.cases {
				in := o
				in.brk, in.laterBrk = o.after, o.later
				body, bodyLater := block(cs.body, in)
				fs.merge(out, body, cs.when)
				later = union(later, bodyLater)
			}
			n.need = d.matter(n)
			check(n, later)
			fs.merge(out, n.reads, fs.possible(n.need))
			return out, later
		case dLoop:
			shadow := needs{}
			after := o.after.clone()
			for _, name := range n.fresh {
				if f := after[name]; f != nil {
					shadow[name] = f
					delete(after, name)
				}
			}
			head, later := after.clone(), o.later
			outer := settled
			known := len(errs)
			settled = false
			for round := 0; ; round++ {
				end := head.clone()
				for _, name := range n.keep {
					end[name] = fTrue
				}
				in := flowOut{after: end, brk: after, cont: end, later: later, laterBrk: o.later, laterCont: later}
				body, bodyLater := block(n.then, in)
				next := after.clone()
				fs.merge(next, body, fTrue)
				nextLater := union(later, bodyLater)
				if outer && settled {
					head, later = next, nextLater
					break
				}
				if next.equal(head) && len(nextLater) == len(later) {
					if !outer {
						break
					}
					settled = true // once more, to check
				}
				head, later = next, nextLater
			}
			settled = outer
			n.need = fs.or(d.matter(n), anyOf(n.keep, after))
			if n.need == fFalse {
				errs = errs[:known]
			}
			check(n, later)
			fs.merge(head, n.reads, fs.possible(n.need))
			for _, name := range n.fresh {
				delete(head, name)
			}
			for name, f := range shadow {
				head[name] = f
			}
			return head, later
		}
		return o.after, o.later
	}
	out, _ := block(&dblock{nodes: d.root}, flowOut{after: needs{}})
	if len(errs) > 0 {
		return nil, errs[len(errs)-1]
	}
	return out, nil
}

// matter is when the result of a statement with statements of its own is needed: when one of them is. A loop isn't
// needed for its break and continue.
func (d *deriver) matter(n *dnode) *formula {
	var in func(b *dblock, jumps bool) *formula
	one := func(n *dnode, jumps bool) *formula {
		switch {
		case n.kind == dStatic || n.need == nil:
			return fFalse
		case n.kind == dJump:
			if jumps {
				return fTrue
			}
			return fFalse
		case !jumps && (n.kind == dIf || n.kind == dSwitch || n.kind == dBlock):
			f := d.fs.or(in(n.then, false), in(n.els, false))
			for _, cs := range n.cases {
				f = d.fs.or(f, in(cs.body, false))
			}
			return f
		}
		return n.need
	}
	in = func(b *dblock, jumps bool) *formula {
		f := fFalse
		if b != nil {
			for _, n := range b.nodes {
				f = d.fs.or(f, one(n, jumps))
			}
		}
		return f
	}
	if n.kind == dLoop {
		return in(n.then, false)
	}
	f := fFalse
	if n.kind == dIf {
		f = d.fs.or(d.fs.and(n.yes, in(n.then, true)), d.fs.and(n.no, in(n.els, true)))
	}
	for _, cs := range n.cases {
		f = d.fs.or(f, d.fs.and(cs.when, in(cs.body, true)))
	}
	return f
}

// ---------------------------------------------------------------------------------------------
// JavaScript

// letMark marks where a declaration's keyword goes: the statement may have to run under a condition, with its
// variables declared before it.
func letMark(name string) string {
	return "\x03" + name + "\x04" + jsName(name) + " = "
}

func expandLet(js string, declare bool) string {
	var b strings.Builder
	for {
		i := strings.IndexAny(js, "\x03\x05")
		if i < 0 {
			break
		}
		end := strings.IndexByte(js[i:], '\x04') + i
		b.WriteString(js[:i])
		if declare {
			if names := js[i+1 : end]; js[i] == '\x05' {
				b.WriteString("let " + names + "; ")
			} else if strings.HasPrefix(names, "!") {
				b.WriteString("const ")
			} else {
				b.WriteString("let ")
			}
		}
		js = js[end+1:]
	}
	return b.String() + js
}

// emit returns the function's JS, or "" when nothing reads it. simple says that the component's only return is
// compiled apart.
func (d *deriver) emit(simple bool) (string, error) {
	fl := d.fl
	if len(fl.derived) == 0 && len(d.vars) == 0 && (simple || !d.comp.RootReactive) {
		return "", nil
	}
	if simple {
		d.root = append(d.root, &dnode{kind: dReturn, scope: d.topDerived()})
	}
	entry, err := d.need()
	if err != nil {
		return "", err
	}
	for name, f := range entry {
		if strings.HasPrefix(name, "p:") {
			d.fs.addNeed(fl.binds, name, f)
		}
	}
	for name := range fl.outcomes {
		if fl.binds.get(name) != fFalse { // whichever way the server decided: statements read it to know that
			fl.binds[name] = fTrue
		}
	}
	p := &derivePrinter{d: d, used: map[string]bool{}}
	p.note(d.root)
	for name := range fl.derived {
		p.used[name] = true
	}
	// The server took one of the returns it decides, when it decides all of them
	path := fTrue
	if !d.comp.RootReactive {
		path = fFalse
		for _, r := range d.comp.Returns {
			path = d.fs.or(path, fl.took[r])
		}
	}
	body := p.block(d.root, path)
	if len(d.vars) > 0 {
		var names []string
		for _, name := range d.vars {
			if !containsStr(names, name) {
				names = append(names, name)
			}
		}
		sort.Strings(names)
		body = strings.TrimSuffix("let "+strings.Join(names, "=null,")+"=null; "+body, " ")
	}
	return "(__s,__p)=>{" + body + "}", nil
}

func (d *deriver) topDerived() []string {
	var out []string
	for name := range d.comp.Derived {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// returned is the JS return of the derived locals bindings read, the page's values and the markup js.
func (d *deriver) returned(scope []string, js string) string {
	var out []string
	for _, name := range scope {
		if d.fl.derived[name] != nil {
			out = append(out, jsonKey(name)+":"+jsName(name))
		}
	}
	var vars []string
	for _, name := range d.vars {
		if !containsStr(vars, name) {
			vars = append(vars, name)
		}
	}
	sort.Strings(vars)
	for _, name := range vars {
		out = append(out, name+":"+name)
	}
	if js != "" {
		out = append(out, "$r:()=>("+js+")")
	}
	return "return {" + strings.Join(out, ",") + "};"
}

type derivePrinter struct {
	d    *deriver
	used map[string]bool // names a statement in the function mentions
}

// note collects the names the needed statements use, and adds the functions they call to the page's JavaScript.
func (p *derivePrinter) note(nodes []*dnode) {
	for _, n := range nodes {
		if n == nil || n.kind != dBlock && n.kind != dStatic && (n.need == nil || n.need == fFalse) {
			continue
		}
		p.note([]*dnode{n.init})
		for _, b := range []*dblock{n.then, n.els} {
			if b != nil {
				p.note(b.nodes)
			}
		}
		for _, cs := range n.cases {
			p.note(cs.body.nodes)
		}
		for _, names := range [][]string{n.kills, n.writes, n.reads.names()} {
			for _, name := range names {
				p.used[name] = true
			}
		}
		if n.deps != nil {
			c := p.d.c
			for k, v := range n.deps.ServerCalls {
				c.ServerCalls[k] = v
			}
			for k, v := range n.deps.HelperFuncs {
				c.HelperFuncs[k] = v
			}
			for k, v := range n.deps.BrowserComps {
				c.BrowserComps[k] = v
			}
		}
	}
}

func (p *derivePrinter) block(nodes []*dnode, path *formula) string {
	var out []string
	for _, n := range nodes {
		js, after := p.stmt(n, path)
		if js != "" {
			out = append(out, js)
		}
		path = after
	}
	return strings.Join(out, " ")
}

// guard wraps js so that it only runs when the browser needs it, if it reads values that may not be there.
func (p *derivePrinter) guard(n *dnode, path *formula, js string) string {
	fl := p.d.fl
	if fl.all || p.d.fs.given(n.need, path) == fTrue {
		return js
	}
	missing := false
	for name, when := range n.reads {
		if !strings.HasPrefix(name, "p:") {
			missing = true // (what computes it may be left out too)
		} else {
			missing = missing || p.d.fs.given(p.d.fs.possible(fl.binds.get(name)), p.d.fs.and(path, when)) != fTrue
		}
	}
	if !missing {
		return js
	}
	key := fmt.Sprintf("$n%d", fl.notes)
	fl.notes++
	fl.sends[key] = "true"
	p.d.fs.addNeed(fl.binds, "p:"+key, n.need)
	return "if(__p." + key + "){" + js + "}"
}

// stmt returns n's JS and what is known after it.
func (p *derivePrinter) stmt(n *dnode, path *formula) (string, *formula) {
	d, fs := p.d, p.d.fs
	fresh := func() string {
		var names []string
		for _, name := range n.fresh {
			if p.used[name] {
				names = append(names, jsName(name))
			}
		}
		if len(names) == 0 {
			return ""
		}
		return "let " + strings.Join(names, ",") + ";"
	}
	switch n.kind {
	case dLeaf:
		if n.need == nil || n.need == fFalse {
			return fresh(), path
		}
		plain := expandLet(n.js, false)
		if js := p.guard(n, path, plain); js != plain {
			return strings.TrimSpace(fresh() + " " + js), path
		}
		return expandLet(n.js, true), path
	case dJump:
		return n.js, fFalse
	case dReturn:
		return d.returned(n.scope, n.js), fFalse
	case dExit:
		gone := fFalse
		for _, r := range n.returns {
			gone = fs.or(gone, d.fl.took[r])
		}
		key := fmt.Sprintf("$x%d", n.returns[0].Index)
		d.fl.sends[key] = "true"
		fs.addNeed(d.fl.binds, "p:"+key, gone)
		return "if(__p." + key + "){" + d.returned(n.scope, "") + "}", fs.and(path, fs.not(gone))
	case dBlock:
		js := p.block(n.then.nodes, path)
		if js == "" {
			return "", path
		}
		return "{" + js + "}", path
	case dIf:
		if n.need == nil || n.need == fFalse {
			return "", path
		}
		then := p.block(n.then.nodes, fs.and(path, n.yes))
		js := n.js + "{" + then + "}"
		after := path
		if ends(n.then) {
			after = fs.and(path, n.no)
		}
		if n.els != nil {
			if els := p.block(n.els.nodes, fs.and(path, n.no)); els != "" {
				js += "else{" + els + "}"
			}
			if ends(n.els) {
				after = fs.and(after, n.yes)
			}
		}
		return p.guard(n, path, p.header(n, path, js)), after
	case dSwitch:
		if n.need == nil || n.need == fFalse {
			return "", path
		}
		js := n.js
		for _, cs := range n.cases {
			js += cs.js + "{" + p.block(cs.body.nodes, fs.and(path, cs.when)) + " break;}"
		}
		return p.guard(n, path, p.header(n, path, js+"}}")), path
	case dLoop:
		if n.need == nil || n.need == fFalse {
			return "", path
		}
		return p.guard(n, path, n.js+"{"+p.block(n.then.nodes, path)+"}"), path
	}
	return "", path
}

func (p *derivePrinter) header(n *dnode, path *formula, js string) string {
	if n.init == nil {
		return js
	}
	init, _ := p.stmt(n.init, path)
	if init == "" {
		return js
	}
	return "{" + init + " " + js + "}"
}

// ends reports whether a block always leaves the component.
func ends(b *dblock) bool {
	if b == nil || len(b.nodes) == 0 {
		return false
	}
	last := b.nodes[len(b.nodes)-1]
	switch last.kind {
	case dReturn:
		return true
	case dIf:
		return last.els != nil && ends(last.then) && ends(last.els)
	case dBlock:
		return ends(last.then)
	}
	return false
}
