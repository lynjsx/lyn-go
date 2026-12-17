package compiler

import (
	"fmt"
	"go/ast"
	"go/token"
	"sort"
)

// Functions made in a component's body. One that is only an event handler runs in the browser when the event comes.
// One the component calls while it renders runs on the server, and where the browser renders too, in the browser:
//
//	label := func(s string) string { return s + "!" }
//	return <p>{label(search)}</p>

// localFunc is a function literal kept in a top-level local of a component.
type localFunc struct {
	Lit    *ast.FuncLit
	Reads  bool     // what it returns depends on state
	Writes []string // the component's locals it changes
	Sets   int      // how many times the local is given a function
}

// findLocalFuncs notes the functions in the component's locals, and which locals point to which (`p := &x`).
func (u *SourceUnit) findLocalFuncs(comp *ComponentInfo, stmts []ast.Stmt) {
	comp.LocalFuncs, comp.pointers = map[string]*localFunc{}, map[string]string{}
	for _, st := range stmts {
		as, ok := st.(*ast.AssignStmt)
		if !ok || len(as.Lhs) != len(as.Rhs) {
			continue
		}
		for i, lhs := range as.Lhs {
			id, ok := lhs.(*ast.Ident)
			if !ok {
				continue
			}
			switch rhs := as.Rhs[i].(type) {
			case *ast.FuncLit:
				f := &localFunc{Lit: rhs, Sets: 1}
				if was := comp.LocalFuncs[id.Name]; was != nil {
					f.Sets = was.Sets + 1
				}
				for _, name := range assignedNames(rhs.Body, paramNames(rhs)) {
					if comp.Locals[name] {
						f.Writes = append(f.Writes, name)
					}
				}
				comp.LocalFuncs[id.Name] = f
			case *ast.UnaryExpr:
				if x, ok := rhs.X.(*ast.Ident); ok && rhs.Op == token.AND && comp.Locals[x.Name] {
					comp.pointers[id.Name] = x.Name
				}
			}
		}
	}
}

func paramNames(lit *ast.FuncLit) map[string]bool {
	out := map[string]bool{}
	for _, list := range []*ast.FieldList{lit.Type.Params, lit.Type.Results} {
		if list == nil {
			continue
		}
		for _, f := range list.List {
			for _, id := range f.Names {
				out[id.Name] = true
			}
		}
	}
	return out
}

// growLocalFuncs marks the functions whose result depends on state, and reports whether it found another one.
func (comp *ComponentInfo) growLocalFuncs() bool {
	grew := false
	for _, f := range comp.LocalFuncs {
		if f.Reads || f.Lit.Type.Results == nil {
			continue
		}
		ast.Inspect(f.Lit.Body, func(n ast.Node) bool {
			if _, isFunc := n.(*ast.FuncLit); isFunc || f.Reads {
				return false
			}
			if e, ok := n.(ast.Expr); ok && exprReadsReactive(e, comp) {
				f.Reads = true
			}
			return !f.Reads
		})
		grew = grew || f.Reads
	}
	return grew
}

// callsReactive reports whether name is a local function whose result depends on state.
func (comp *ComponentInfo) callsReactive(name string) bool {
	f := comp.LocalFuncs[name]
	return f != nil && f.Reads
}

// hiddenWrites returns the component's locals that st changes by calling one of its functions, or through a pointer, and
// whether a function it calls reads state.
func (comp *ComponentInfo) hiddenWrites(st ast.Stmt) (names []string, reads bool) {
	switch st.(type) {
	case *ast.AssignStmt, *ast.ExprStmt, *ast.DeclStmt, *ast.IncDecStmt:
	default:
		return nil, false
	}
	if len(comp.LocalFuncs)+len(comp.pointers) == 0 {
		return nil, false
	}
	through := func(lhs ast.Expr) {
		if star, ok := lhs.(*ast.StarExpr); ok {
			if id, ok := star.X.(*ast.Ident); ok && comp.pointers[id.Name] != "" {
				names = append(names, comp.pointers[id.Name])
			}
		}
	}
	switch s := st.(type) {
	case *ast.AssignStmt:
		for _, lhs := range s.Lhs {
			through(lhs)
		}
	case *ast.IncDecStmt:
		through(s.X)
	}
	ast.Inspect(st, func(n ast.Node) bool {
		if _, isFunc := n.(*ast.FuncLit); isFunc {
			return false
		}
		if call, ok := n.(*ast.CallExpr); ok {
			if id, ok := call.Fun.(*ast.Ident); ok && comp.LocalFuncs[id.Name] != nil {
				f := comp.LocalFuncs[id.Name]
				names = append(names, f.Writes...)
				reads = reads || len(f.Writes) > 0 && exprReadsReactive(f.Lit.Body, comp)
			}
		}
		return true
	})
	sort.Strings(names)
	return names, reads
}

// emitLocalFuncCall compiles a call of a function of the component's body in code the browser renders with: the
// function's code goes where it is called.
func (c *ClientCompileContext) emitLocalFuncCall(name string, args []string, offset int) (string, error) {
	u, f := c.Unit, c.Comp.LocalFuncs[name]
	fail := func(why string) (string, error) {
		return "", NewError(u.File, u.Original, offset,
			fmt.Sprintf("the browser renders what calls %s(), a function made in <%s>'s body, and %s", name, c.Comp.Name, why),
			"Make it a function (or a component) of the package and pass it what it needs.")
	}
	switch {
	case f.Sets > 1:
		return fail("it is given another function later")
	case len(f.Writes) > 0:
		return fail(fmt.Sprintf("it changes %q", f.Writes[0]))
	case containsStr(c.calling, name):
		return fail("it calls itself")
	}
	plain := true
	ast.Inspect(f.Lit.Body, func(n ast.Node) bool {
		if id, ok := jsxPlaceholderID(n); ok {
			plain = plain && u.plainTree(u.Extracted.Trees[id], c.Comp)
		}
		return plain
	})
	if !plain {
		return fail("it makes markup that reads state, has event handlers or uses components")
	}
	node, err := ParseClientExpr(sliceNode(u.Extracted.GoSource, u.Fset, f.Lit), u.Extracted.MapOffset(u.Fset.Position(f.Lit.Pos()).Offset))
	if err != nil {
		return fail(err.Error())
	}
	// It reads the component's locals, not those where it is called
	sub := c.cloneScope(c.Mode)
	sub.calling = append(append([]string{}, c.calling...), name)
	for local := range sub.localVars {
		if !sub.topNames[local] {
			delete(sub.localVars, local)
			delete(sub.vars, local)
		}
	}
	sub.blockLocals, sub.blockNodes, sub.hiddenNames = map[string]string{}, map[string]bool{}, map[string]string{}
	js, err := sub.emitNode(node, false)
	if err != nil {
		return "", err
	}
	c.absorb(sub)
	return "(" + js + ")(" + joinArgs(args) + ")", nil
}

func joinArgs(args []string) string {
	out := ""
	for i, a := range args {
		if i > 0 {
			out += ","
		}
		out += a
	}
	return out
}

// plainTree reports whether markup is the same in the browser as the server's: no state, handlers or components.
func (u *SourceUnit) plainTree(el *JsxElementNode, comp *ComponentInfo) bool {
	if el == nil {
		return true
	}
	if el.IsComponent {
		return false
	}
	for _, a := range el.Attrs {
		if _, isEvent := isEventAttr(a.Name); isEvent || a.Name == "permission" {
			return false
		}
	}
	for _, ch := range el.Children {
		if ch.Kind == JsxChildElement && !u.plainTree(ch.Element, comp) {
			return false
		}
	}
	return !u.treeMentions(el, comp.isReactiveName, map[int]bool{})
}
