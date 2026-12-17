package lyn

// The methods here are called by compiled components. They record what the server decided while it rendered one: the
// conditions that read no state, and the markup it made. The browser gets the outcome of such a condition, and only
// the values its branches can still need: what only a ruled-out branch reads stays on the server.

// branches is what an island's render decided.
type branches struct {
	conds    map[int]decision
	cases    map[int]int
	shown    map[string]bool
	captures []func()
	returned int // 1 + the return it took, when it noted that
}

// decision is the outcome of a condition: its last value and, when it ran more than once (in a loop), every value it
// had. failed is what it panicked with.
type decision struct {
	value        bool
	wasTrue, not bool
	failed       any
}

func (rc *RenderContext) decided() *branches {
	if rc.branches == nil {
		rc.branches = &branches{conds: map[int]decision{}, cases: map[int]int{}, shown: map[string]bool{}}
	}
	return rc.branches
}

// Cond records the value v of condition id and returns it.
func (rc *RenderContext) Cond(id int, v bool) bool {
	b := rc.decided()
	d := b.conds[id]
	b.conds[id] = decision{value: v, wasTrue: d.wasTrue || v, not: d.not || !v}
	return v
}

// Decide evaluates condition id ahead of the statement it is in, which state may skip now and run in the browser
// later. One that panics (a nil pointer the skipped code would have checked) is neither true nor false, so that nothing
// its branches need is sent, until Decided asks for it.
func (rc *RenderContext) Decide(id int, cond func() bool) {
	defer func() {
		if p := recover(); p != nil {
			b := rc.decided()
			d := b.conds[id]
			d.value, d.failed = false, p
			b.conds[id] = d
		}
	}()
	rc.Cond(id, cond())
}

// Decided returns the value of condition id where the component's own code reads it.
func (rc *RenderContext) Decided(id int) bool {
	d := rc.decided().conds[id]
	if d.failed != nil {
		panic(d.failed)
	}
	return d.value
}

// Before runs f, then lets the condition after it decide: `if __lyn.Before(func() { ... }) && (cond) {`.
func (rc *RenderContext) Before(f func()) bool {
	f()
	return true
}

// Is reports whether condition id was true.
func (rc *RenderContext) Is(id int) bool { return rc.decided().conds[id].value }

// IsNot reports whether condition id was false, not one that panicked.
func (rc *RenderContext) IsNot(id int) bool {
	d := rc.decided().conds[id]
	return !d.value && d.failed == nil
}

// Was reports whether condition id, in a loop, had the value v at least once.
func (rc *RenderContext) Was(id int, v bool) bool {
	d := rc.decided().conds[id]
	if v {
		return d.wasTrue
	}
	return d.not
}

// Case records that switch id took its case n (counted from 1).
func (rc *RenderContext) Case(id, n int) { rc.decided().cases[id] = n }

// DecideCase evaluates which case switch id takes ahead of the statement it is in (see Decide); 0 when it panics.
func (rc *RenderContext) DecideCase(id int, pick func() int) {
	defer func() {
		if recover() != nil {
			rc.Case(id, 0)
		}
	}()
	rc.Case(id, pick())
}

// Took returns the case switch id took, counted from 1, or 0 for none.
func (rc *RenderContext) Took(id int) int { return rc.decided().cases[id] }

// Show records that the server made the markup slot names (a reactive text, block, element or handler that only some
// renders have) and returns it.
// before decides the conditions the browser code of that markup reads.
func Show[T any](rc *RenderContext, slot string, v T, before ...func()) T {
	for _, f := range before {
		f()
	}
	rc.decided().shown[slot] = true
	return v
}

// Shown reports whether the server made the markup slot names.
func (rc *RenderContext) Shown(slot string) bool { return rc.decided().shown[slot] }

// Returning records which of its returns the component takes.
func (rc *RenderContext) Returning(index int) { rc.decided().returned = index + 1 }

// Returned reports whether the component took return index.
func (rc *RenderContext) Returned(index int) bool { return rc.decided().returned == index+1 }

// CaptureLater runs capture when the component's markup is complete: what it sends can depend on Shown and on the
// conditions decided until then.
func (rc *RenderContext) CaptureLater(capture func()) {
	b := rc.decided()
	b.captures = append(b.captures, capture)
}

func (rc *RenderContext) runCaptures() {
	if rc == nil || rc.branches == nil {
		return
	}
	for _, capture := range rc.branches.captures {
		capture()
	}
}
