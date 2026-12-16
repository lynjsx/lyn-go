package compiler

import (
	"fmt"
	"sort"
	"strings"
)

// Derived (reactive) locals.
//
// A local of a component body whose value depends on state, e.g.
//
//	label := "none"
//	if count > 0 { label = "some" }
//	visible := lyn.Filter(rows, func(r Row) bool { return strings.Contains(r.Name, search) })
//
// is recomputed in the browser by re-running the statements that assign it. The compiler emits them once per
// component as a derive function `(__s,__p)=>{...; return {label, visible}}`, memoised by the runtime
// (__pe.derive) per island and state version; bindings read `__D(__s,__p).label`. Statements are sliced to
// what the browser bindings need, side effects (calls) are dropped and non-reactive locals are read from the
// captured props, so each pass over the data happens once per state change.

// deriveVar is the JS name of a component's memoised derive function.
const deriveVar = "__D"

// enableDerive makes c reference reactive locals through the component's derive function.
func (c *ClientCompileContext) enableDerive() {
	c.usedDerived = make(map[string]bool)
	c.deriveRef = func(name string) string {
		return deriveVar + "(__s,__p)." + name
	}
}

// EmitDeriveFunc compiles the statements computing the needed reactive locals (and what they depend on) into
// a JS function `(__s,__p)=>{...;return {...}}`. It returns "" when nothing is needed.
func (c *ClientCompileContext) EmitDeriveFunc(needed map[string]bool) (string, error) {
	if c.Comp == nil || len(needed) == 0 {
		return "", nil
	}
	comp := c.Comp
	unit := c.Unit
	goSrc := unit.Extracted.GoSource

	type stmtInfo struct {
		nodes   []cNode
		assigns map[string]bool
		reads   map[string]bool
	}
	infos := make([]stmtInfo, 0, len(comp.DeriveStmts))
	for _, st := range comp.DeriveStmts {
		start := unit.Fset.Position(st.Pos()).Offset
		src := sliceNode(goSrc, unit.Fset, st)
		nodes, err := ParseClientStmts(src, start)
		if err != nil {
			off := unit.Extracted.MapOffset(start)
			if se, ok := err.(*clientSyntaxError); ok {
				off = unit.Extracted.MapOffset(se.Offset)
			}
			return "", NewError(unit.File, unit.Original, off,
				"this statement computes a value from state for the browser, but "+err.Error())
		}
		nodes = c.pruneDerive(nodes, map[string]bool{})
		info := stmtInfo{nodes: nodes, assigns: map[string]bool{}, reads: map[string]bool{}}
		for _, n := range nodes {
			collectDeriveNames(n, comp, info.assigns, info.reads)
		}
		infos = append(infos, info)
	}

	// Slice backwards: keep the statements assigning a needed name; what they read becomes needed too
	need := make(map[string]bool, len(needed))
	for k := range needed {
		need[k] = true
	}
	keep := make([]bool, len(infos))
	for i := len(infos) - 1; i >= 0; i-- {
		for name := range infos[i].assigns {
			if need[name] {
				keep[i] = true
				break
			}
		}
		if keep[i] {
			for r := range infos[i].reads {
				need[r] = true
			}
		}
	}

	sub := c.cloneScope(ModeRender)
	sub.localVars = map[string]bool{}
	sub.localTypes = map[string]string{}
	sub.blockDecl = map[string]bool{}
	var missing []string
	sub.deriveRef = func(name string) string {
		missing = append(missing, name)
		return "undefined"
	}
	var parts []string
	for i, info := range infos {
		if !keep[i] {
			continue
		}
		js, err := sub.emitStmts(info.nodes)
		if err != nil {
			return "", err
		}
		if js != "" {
			parts = append(parts, js)
		}
	}
	c.absorb(sub)
	if len(missing) > 0 {
		return "", NewError(unit.File, unit.Original, comp.Offset,
			fmt.Sprintf("<%s>: %q is used in browser code before the statements computing it", comp.Name, missing[0]))
	}
	var names []string
	for name := range need {
		if sub.localVars[name] {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	ret := make([]string, len(names))
	for i, n := range names {
		ret[i] = fmt.Sprintf("%s:%s", jsonKey(n), jsName(n))
	}
	return fmt.Sprintf("(__s,__p)=>{%s return {%s};}", strings.Join(parts, " "), strings.Join(ret, ",")), nil
}

// isDeriveTarget reports whether assigning name belongs in the derive function.
func (c *ClientCompileContext) isDeriveTarget(name string, declared map[string]bool) bool {
	if declared[name] {
		return true
	}
	_, ok := c.Comp.Derived[name]
	return ok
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

// pruneDerive keeps only the statements of a derive slice that compute reactive locals or block-scoped
// temporaries; calls (side effects) and writes to non-reactive locals stay server-only.
func (c *ClientCompileContext) pruneDerive(stmts []cNode, declared map[string]bool) []cNode {
	var out []cNode
	hasEffect := func(body []cNode) bool {
		for _, b := range body {
			if _, isBranch := b.(*cBranch); !isBranch {
				return true
			}
		}
		return false
	}
	for _, st := range stmts {
		switch n := st.(type) {
		case *cAssign:
			root := cRootName(n.Target)
			if n.Op == ":=" {
				declared[root] = true
				out = append(out, n)
			} else if c.isDeriveTarget(root, declared) {
				out = append(out, n)
			}
		case *cMultiAssign:
			keepIt := n.Op == ":="
			for _, t := range n.Targets {
				root := cRootName(t)
				if n.Op == ":=" {
					declared[root] = true
				} else if c.isDeriveTarget(root, declared) {
					keepIt = true
				}
			}
			if keepIt {
				out = append(out, n)
			}
		case *cVarDecl:
			for _, name := range n.Names {
				declared[name] = true
			}
			out = append(out, n)
		case *cIncDec:
			if c.isDeriveTarget(cRootName(n.Target), declared) {
				out = append(out, n)
			}
		case *cCall:
			if q := qualName(n.Callee); (q == "delete" || q == "slices.Sort" || q == "slices.Reverse") && len(n.Args) > 0 &&
				c.isDeriveTarget(cRootName(n.Args[0]), declared) {
				out = append(out, n)
			}
		case *cBranch:
			out = append(out, n)
		case *cIf:
			d := copySet(declared)
			var init []cNode
			if n.Init != nil {
				init = c.pruneDerive([]cNode{n.Init}, d)
			}
			th := c.pruneDerive(n.Then, copySet(d))
			el := c.pruneDerive(n.Else, copySet(d))
			if hasEffect(th) || hasEffect(el) {
				cp := *n
				cp.Then, cp.Else = th, el
				if len(init) == 0 {
					cp.Init = nil
				}
				out = append(out, &cp)
			}
		case *cFor:
			d := copySet(declared)
			if a, ok := n.Init.(*cAssign); ok && a.Op == ":=" {
				d[cRootName(a.Target)] = true
			}
			body := c.pruneDerive(n.Body, d)
			if hasEffect(body) {
				cp := *n
				cp.Body = body
				out = append(out, &cp)
			}
		case *cForRange:
			d := copySet(declared)
			d[n.Key] = true
			d[n.Val] = true
			body := c.pruneDerive(n.Body, d)
			if hasEffect(body) {
				cp := *n
				cp.Body = body
				out = append(out, &cp)
			}
		case *cSwitch:
			d := copySet(declared)
			if n.Init != nil {
				c.pruneDerive([]cNode{n.Init}, d)
			}
			cp := *n
			cp.Cases = nil
			anyCase := false
			for _, cs := range n.Cases {
				body := c.pruneDerive(cs.Body, copySet(d))
				if hasEffect(body) {
					anyCase = true
				}
				cs.Body = body
				cp.Cases = append(cp.Cases, cs)
			}
			if anyCase {
				out = append(out, &cp)
			}
		}
	}
	return out
}

// collectDeriveNames records the reactive locals a statement assigns and reads.
func collectDeriveNames(n cNode, comp *ComponentInfo, assigns, reads map[string]bool) {
	if n == nil {
		return
	}
	isDerived := func(name string) bool {
		_, ok := comp.Derived[name]
		return ok
	}
	switch x := n.(type) {
	case *cIdent:
		if isDerived(x.Name) {
			reads[x.Name] = true
		}
		return
	case *cAssign:
		if r := cRootName(x.Target); isDerived(r) {
			assigns[r] = true
		}
	case *cMultiAssign:
		for _, t := range x.Targets {
			if r := cRootName(t); isDerived(r) {
				assigns[r] = true
			}
		}
	case *cIncDec:
		if r := cRootName(x.Target); isDerived(r) {
			assigns[r] = true
		}
	case *cVarDecl:
		for _, name := range x.Names {
			if isDerived(name) {
				assigns[name] = true
			}
		}
	case *cCall:
		if q := qualName(x.Callee); (q == "delete" || q == "slices.Sort" || q == "slices.Reverse") && len(x.Args) > 0 {
			if r := cRootName(x.Args[0]); isDerived(r) {
				assigns[r] = true
			}
		}
	case *cForRange:
		collectDeriveNames(x.Iter, comp, assigns, reads)
		for _, b := range x.Body {
			collectDeriveNames(b, comp, assigns, reads)
		}
		return
	}
	for _, ch := range cNodeChildren(n) {
		collectDeriveNames(ch, comp, assigns, reads)
	}
}
