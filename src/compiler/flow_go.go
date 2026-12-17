package compiler

import (
	"fmt"
	"go/ast"
	"go/token"
	"sort"
	"strconv"
	"strings"
)

// The generated Go's half of flow.go: deciding conditions, and sending at each return what the browser needs there.

// bind compiles a binding with emit, and returns goExpr, the markup carrying it. When only some renders make that
// markup, the generated Go notes that this one did: what the binding reads is sent only then.
func (st *compEmitState) bind(slot, goExpr string, emit func() error) (string, error) {
	fl := st.client.flow
	if !st.conditional || fl == nil {
		return goExpr, emit()
	}
	h := &hoist{}
	read, err := st.conditionally(slot, h, emit)
	if err != nil || !read {
		return goExpr, err
	}
	return fl.show(slot, goExpr, h), nil
}

// conditionally runs emit for markup only some renders make, and reports whether it read anything.
func (st *compEmitState) conditionally(slot string, h *hoist, emit func() error) (bool, error) {
	fl := st.client.flow
	base, hoist, count := fl.base, fl.hoist, fl.count
	fl.base = fl.fs.and(base, fl.slot(slot))
	if hoist != nil {
		fl.hoist = h
	}
	err := emit()
	fl.base, fl.hoist = base, hoist
	return fl.count != count || len(h.lines) > 0, err
}

// bindEl compiles a binding of an element (an event or an attribute).
func (st *compEmitState) bindEl(elID int, emit func() (string, error)) (js string, err error) {
	run := func() error {
		js, err = emit()
		return err
	}
	if !st.conditional || st.client.flow == nil {
		err = run()
		return js, err
	}
	h := st.elHoists[elID]
	if h == nil {
		h = &hoist{}
	}
	read, err := st.conditionally(fmt.Sprintf("e%d", elID), h, run)
	if read {
		st.elHoists[elID] = h
	}
	return js, err
}

func (st *compEmitState) bindBlock(goExpr string, emit func() (string, error)) (string, error) {
	slot := st.nextBlkSlot
	st.nextBlkSlot++
	return st.bind(fmt.Sprintf("b%d", slot), fmt.Sprintf("__lyn.ReactiveBlock(%d, %s)", slot, goExpr), func() error {
		js, err := emit()
		st.bindings.Blocks[slot] = js
		return err
	})
}

func (st *compEmitState) bindText(goExpr string, emit func() (string, error)) (string, error) {
	slot := st.nextTextSlot
	st.nextTextSlot++
	return st.bind(fmt.Sprintf("t%d", slot), fmt.Sprintf("__lyn.ReactiveText(%d, %s)", slot, goExpr), func() error {
		js, err := emit()
		st.bindings.Texts[slot] = js
		return err
	})
}

// show wraps markup in a lyn.Show call. What h decides goes in a func literal, filled in once the formulas are known.
func (fl *flowCtx) show(slot, goExpr string, h *hoist) string {
	before := ""
	if len(h.lines)+len(h.caps) > 0 {
		before = fmt.Sprintf(", \x0e%d\x0f", len(fl.inline))
		fl.inline = append(fl.inline, h)
	}
	return fmt.Sprintf("lyn.Show(__lyn, %q, %s%s)", slot, goExpr, before)
}

// expandInline fills in what show left open.
func (fl *flowCtx) expandInline(body string) string {
	for i, h := range fl.inline {
		body = strings.ReplaceAll(body, fmt.Sprintf("\x0e%d\x0f", i), "func() { "+strings.Join(fl.hoistLines(h), "; ")+" }")
	}
	return body
}

// emitPlacedJSX compiles a piece of markup of the component's body for where it is.
func (e *goFileEmitter) emitPlacedJSX(id int, el *JsxElementNode, st *compEmitState) (string, error) {
	c, fl := st.client, st.client.flow
	site := fl.sites[id]
	if site == nil {
		return e.emitGoJSX(el, st)
	}
	outer, block, conditional := *c, st.inReactiveBlock, st.conditional
	c.blockLocals, c.blockNodes, c.hiddenNames = site.names, site.nodes, site.hidden
	fl.base, fl.hoist, fl.now = site.when, site.hoist, map[string]bool{}
	if site.inFunc {
		fl.hoist = nil
	}
	st.inReactiveBlock, st.conditional = site.block, site.nested || site.inFunc
	res, err := e.emitGoJSX(el, st)
	c.blockLocals, c.blockNodes, c.hiddenNames = outer.blockLocals, outer.blockNodes, outer.hiddenNames
	st.inReactiveBlock, st.conditional = block, conditional
	fl.base, fl.hoist = fTrue, nil
	if err != nil {
		return "", err
	}
	if site.ret == nil && !site.block {
		// Markup kept in a local: the server filled it in here, the browser reads what the page was sent at the end
		for _, st := range c.Comp.BodyStmts {
			if st.Pos() < site.stmt.End() {
				continue
			}
			for _, name := range assignedNames(st, nil) {
				if fl.now["p:"+name] {
					return "", NewError(e.unit.File, e.unit.Original, el.StartOffset,
						fmt.Sprintf("this markup reads %q, which is assigned again later, but the browser only has its last value", name),
						fmt.Sprintf("Use a new variable for the later value, or copy this one first (`%s0 := %s`).", name, name))
				}
			}
		}
	}
	return res, nil
}

// hoistLines returns the statements that decide h's conditions and send the inner-block locals read after it.
func (fl *flowCtx) hoistLines(h *hoist) []string {
	var out []string
	for _, line := range h.lines {
		out = append(out, line())
	}
	for _, cp := range h.caps {
		when := fl.fs.possible(fl.binds.get("p:" + cp.Key))
		if when == fFalse {
			continue
		}
		send := fmt.Sprintf("__lyn.Capture(map[string]any{%q: %s})", cp.Key, cp.Name)
		if when != fTrue {
			fl.usesReturned = true
			send = "if " + fl.fs.goExpr(when) + " { " + send + " }"
		}
		out = append(out, "__lyn.CaptureLater(func() { "+send+" })")
	}
	return out
}

// conditionEdits returns the edits that decide conditions in the component's body.
func (e *goFileEmitter) conditionEdits(fl *flowCtx) []bodyEdit {
	offset := func(p token.Pos) int { return e.unit.Fset.Position(p).Offset }
	edits := fl.edits
	for _, h := range fl.inline {
		fl.hoistLines(h) // (notes whether the component has to say which return it took)
	}
	lines := map[ast.Stmt][]string{}
	var stmts []ast.Stmt
	for _, h := range fl.hoists {
		for _, line := range fl.hoistLines(h) {
			if lines[h.stmt] == nil {
				stmts = append(stmts, h.stmt)
			}
			if !containsStr(lines[h.stmt], line) {
				lines[h.stmt] = append(lines[h.stmt], line)
			}
		}
	}
	for _, st := range stmts {
		if s, ok := st.(*ast.IfStmt); ok {
			// In the condition: an `else if` has no room before it, and what `if x := ...;` declares is in scope
			edits = append(edits,
				bodyEdit{start: offset(s.Cond.Pos()), end: offset(s.Cond.Pos()), order: 2,
					rep: "__lyn.Before(func() { " + strings.Join(lines[st], "; ") + " }) && ("},
				bodyEdit{start: offset(s.Cond.End()), end: offset(s.Cond.End()), order: 2, rep: ")"})
			continue
		}
		at := offset(st.Pos())
		mark := srcLineMarker(e.unit.lyngLine(at))
		edits = append(edits, bodyEdit{start: at, end: at, order: 0, rep: mark + strings.Join(lines[st], "\n"+mark) + "\n"})
	}
	return edits
}

// returnEdits returns the edits around the component's returns: variables only browser code reads are marked as used,
// and an island sends what the browser needs after this return.
func (e *goFileEmitter) returnEdits(st *compEmitState, rootSlot int) []bodyEdit {
	comp, fl := st.comp, st.client.flow
	offset := func(p token.Pos) int { return e.unit.Fset.Position(p).Offset }

	declared := map[string]int{} // top-level locals -> where they are in scope
	for _, sv := range comp.States {
		declared[sv.Name] = sv.StmtEnd
	}
	var triggers, handlers []string
	for name, i := range comp.CallTriggers {
		declared[name] = comp.Calls[i].StmtEnd
		triggers = append(triggers, name)
	}
	for _, s := range comp.BodyStmts {
		for _, id := range declaredIdents(s) {
			if as, ok := s.(*ast.AssignStmt); ok && as.Tok != token.DEFINE {
				continue
			}
			if _, seen := declared[id.Name]; !seen {
				declared[id.Name] = offset(s.End())
			}
		}
	}
	for name := range comp.LocalHandlers {
		handlers = append(handlers, name)
	}
	sort.Strings(triggers)
	sort.Strings(handlers)
	var used []string // variables that may only be read by browser code
	for _, sv := range comp.States {
		used = append(used, sv.Name)
	}
	used = append(append(used, triggers...), handlers...)
	for _, d := range comp.DerivedOrder {
		if d != "_" && comp.StateMap[d] == nil && comp.LocalHandlers[d] == "" {
			used = append(used, d)
		}
	}

	var edits []bodyEdit
	for _, r := range comp.Returns {
		var b strings.Builder
		inScope := func(name string) bool {
			at, isLocal := declared[name]
			return !isLocal || at <= r.Offset
		}
		for _, name := range used {
			if inScope(name) {
				fmt.Fprintf(&b, "\t_ = %s\n", name)
			}
		}
		if st.isIsland {
			b.WriteString(fl.captures(r, inScope))
		}
		if b.Len() > 0 {
			edits = append(edits, bodyEdit{start: r.Offset, end: r.Offset, order: 1, rep: b.String()})
		}
		if !st.isIsland || len(r.Stmt.Results) != 1 {
			continue
		}
		res := r.Stmt.Results[0]
		start, end := offset(res.Pos()), offset(res.End())
		open, closing := "__lyn.FinishIsland(", ")"
		if r.Reactive {
			open, closing = open+"__lyn.ReactiveBlock("+strconv.Itoa(rootSlot)+", ", "))"
			src := sliceNode(e.unit.Extracted.GoSource, e.unit.Fset, res)
			if direct := e.directComponentCall(src, src); direct != src && !strings.Contains(src, "func(") {
				edits = append(edits, bodyEdit{start: start, end: end, order: 5, rep: direct})
			}
		}
		edits = append(edits, bodyEdit{start: start, end: start, order: 2, rep: open},
			bodyEdit{start: end, end: end, order: 2, rep: closing})
	}
	return edits
}

// captures returns the Go that sends, at return r, the values the browser needs after it.
func (fl *flowCtx) captures(r *flowReturn, inScope func(name string) bool) string {
	type group struct {
		when  string
		pairs []string
	}
	var always []string
	var now, later []*group
	byWhen := map[string]*group{}
	for _, key := range fl.binds.names() {
		name, ok := strings.CutPrefix(key, "p:")
		expr := fl.sends[name]
		if !ok || expr == "" || expr == name && !inScope(name) {
			continue // "": an inner-block local, sent where it is in scope
		}
		when := fl.fs.at(fl.fs.possible(fl.binds[key]), r)
		if when == fFalse {
			continue
		}
		if g := fl.guards[name]; g != nil {
			expr = fl.fs.goExpr(g)
		}
		pair := fmt.Sprintf("%q: %s", name, expr)
		if when == fTrue {
			always = append(always, pair)
			continue
		}
		cond := fl.fs.goExpr(when)
		g := byWhen[cond]
		if g == nil {
			g = &group{when: cond}
			byWhen[cond] = g
			if strings.Contains(cond, "__lyn.Shown(") {
				later = append(later, g)
			} else {
				now = append(now, g)
			}
		}
		g.pairs = append(g.pairs, pair)
	}
	var b strings.Builder
	if fl.usesReturned && !r.Reactive {
		fmt.Fprintf(&b, "\t__lyn.Returning(%d)\n", r.Index)
	}
	if len(always) > 0 {
		fmt.Fprintf(&b, "\t__lyn.Capture(map[string]any{%s})\n", strings.Join(always, ", "))
	}
	for _, g := range now {
		fmt.Fprintf(&b, "\tif %s {\n\t\t__lyn.Capture(map[string]any{%s})\n\t}\n", g.when, strings.Join(g.pairs, ", "))
	}
	if len(later) > 0 {
		b.WriteString("\t__lyn.CaptureLater(func() {\n")
		for _, g := range later {
			fmt.Fprintf(&b, "\t\tif %s {\n\t\t\t__lyn.Capture(map[string]any{%s})\n\t\t}\n", g.when, strings.Join(g.pairs, ", "))
		}
		b.WriteString("\t})\n")
	}
	return b.String()
}

// applyBodyEdits returns the component's body with the edits made and a line marker in front of every statement, so
// the generated Go reports `.lyng` lines.
func applyBodyEdits(body string, base int, edits []bodyEdit, u *SourceUnit, comp *ComponentInfo) string {
	var skip [][2]int // the replaced lyn.Live and lyn.Call statements carry theirs in the replacement
	for i, ed := range edits {
		if ed.order == 0 && ed.end > ed.start {
			skip = append(skip, [2]int{ed.start, ed.end})
			edits[i].order = 3
			edits[i].rep = srcLineMarker(u.lyngLine(ed.start)) + ed.rep
		}
	}
	for off, line := range u.stmtMarkerOffsets(comp.FuncDecl.Body, skip) {
		edits = append(edits, bodyEdit{start: off, end: off, order: 1, rep: "\x10" + srcLineMarker(line)})
	}
	sort.SliceStable(edits, func(i, j int) bool {
		a, b := edits[i], edits[j]
		if a.start != b.start {
			return a.start < b.start
		}
		if a.order != b.order {
			return a.order < b.order
		}
		return !strings.HasPrefix(a.rep, "\x10") && strings.HasPrefix(b.rep, "\x10")
	})
	var out strings.Builder
	last := base
	for _, ed := range edits {
		if ed.start < last || ed.end > base+len(body) {
			continue
		}
		out.WriteString(body[last-base : ed.start-base])
		out.WriteString(strings.TrimPrefix(ed.rep, "\x10"))
		last = ed.end
	}
	out.WriteString(body[last-base:])
	return out.String()
}
