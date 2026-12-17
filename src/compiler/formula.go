package compiler

import (
	"sort"
	"strconv"
	"strings"
)

// Formulas say when the browser needs a value the server holds: "only when isAdmin was true", "only when the server
// took this return". A component's captured values each get one (see derive.go), and the generated Go evaluates it, so
// a value that only ruled-out branches need is never sent.
//
// A formula is a binary decision diagram over atoms (facts the server knows while it renders), so equal formulas are
// the same node, and one that always holds is the constant fTrue.

// atom is a fact the server knows when it returns from a component. Go is its Go expression; a "took" atom (the
// server took static return Ret) is a constant at each return.
//
// Not is what holds when the fact doesn't, for a condition whose code can panic when the server evaluates it ahead: then
// neither does, so nothing either of its branches needs is sent.
//
// A Browser atom is a condition on state, which only the browser knows. It is there so that two conditions on the same
// state agree (`if open && !isAdmin { return denied }; if open { return secret }`); possible removes it.
type atom struct {
	Go      string
	Not     string
	Ret     *flowReturn
	Browser bool
}

type formula struct {
	atom   int // index in formulas.atoms; -1 for the constants
	hi, lo *formula
}

var (
	fTrue  = &formula{atom: -1}
	fFalse = &formula{atom: -1}
)

type formulaKey struct {
	atom   int
	hi, lo *formula
}

type iteKey struct{ c, t, e *formula }

// formulas makes a component's formulas.
type formulas struct {
	atoms []atom
	nodes map[formulaKey]*formula
	memo  map[iteKey]*formula
	known map[string]*formula   // by their Go
	any   map[*formula]*formula // what possible made of them, but for a loop's variables

	text   int  // how many were made into Go
	tooBig bool // more than maxFormulas: what it says from then on is that everything is needed

	vars   int
	later  []pending
	solved map[int]*formula // what the variables of a loop turned out to be (see solveLoop)
}

// maxFormulas bounds the work on a component's conditions: a real one has a few hundred.
const maxFormulas = 100000

func newFormulas() *formulas {
	return &formulas{nodes: map[formulaKey]*formula{}, memo: map[iteKey]*formula{}, known: map[string]*formula{},
		any: map[*formula]*formula{}, solved: map[int]*formula{}}
}

func (fs *formulas) newAtom(a atom) *formula {
	if f := fs.known[a.Go]; f != nil {
		return f
	}
	fs.atoms = append(fs.atoms, a)
	f := fs.node(len(fs.atoms)-1, fTrue, fFalse)
	fs.known[a.Go] = f
	return f
}

// newVar is an atom whose meaning is only known later.
func (fs *formulas) newVar() *formula {
	fs.vars++
	return fs.newAtom(atom{Go: "\x00" + strconv.Itoa(fs.vars)})
}

// subst is f with formulas in place of some atoms.
func (fs *formulas) subst(f *formula, sub map[int]*formula) *formula {
	if f.atom < 0 || len(sub) == 0 {
		return f
	}
	hi, lo := fs.subst(f.hi, sub), fs.subst(f.lo, sub)
	if by := sub[f.atom]; by != nil {
		return fs.ite(by, hi, lo)
	}
	return fs.ite(fs.node(f.atom, fTrue, fFalse), hi, lo)
}

func (fs *formulas) node(a int, hi, lo *formula) *formula {
	if hi == lo {
		return hi
	}
	k := formulaKey{a, hi, lo}
	if n := fs.nodes[k]; n != nil {
		return n
	}
	n := &formula{atom: a, hi: hi, lo: lo}
	fs.nodes[k] = n
	return n
}

// ite is "if c then t else e", from which the other operations are made.
func (fs *formulas) ite(c, t, e *formula) *formula {
	switch {
	case c == fTrue:
		return t
	case c == fFalse:
		return e
	case t == e:
		return t
	case t == fTrue && e == fFalse:
		return c
	}
	k := iteKey{c, t, e}
	if r := fs.memo[k]; r != nil {
		return r
	}
	if fs.tooBig = fs.tooBig || len(fs.memo) > maxFormulas; fs.tooBig {
		return fTrue
	}
	a := c.atom
	for _, f := range []*formula{t, e} {
		if f.atom >= 0 && f.atom < a {
			a = f.atom
		}
	}
	r := fs.node(a,
		fs.ite(cofactor(c, a, true), cofactor(t, a, true), cofactor(e, a, true)),
		fs.ite(cofactor(c, a, false), cofactor(t, a, false), cofactor(e, a, false)))
	fs.memo[k] = r
	return r
}

func cofactor(f *formula, a int, v bool) *formula {
	if f.atom != a {
		return f
	}
	if v {
		return f.hi
	}
	return f.lo
}

func (fs *formulas) and(a, b *formula) *formula { return fs.ite(a, b, fFalse) }
func (fs *formulas) or(a, b *formula) *formula  { return fs.ite(a, fTrue, b) }
func (fs *formulas) not(a *formula) *formula    { return fs.ite(a, fFalse, fTrue) }

// given reports what f comes down to where known holds: f itself when known says nothing about it.
func (fs *formulas) given(f, known *formula) *formula {
	if fs.and(known, fs.not(f)) == fFalse {
		return fTrue
	}
	if fs.and(known, f) == fFalse {
		return fFalse
	}
	return f
}

// at is f at the server's return ret: exactly its "took" atom holds.
func (fs *formulas) at(f *formula, ret *flowReturn) *formula {
	if f.atom < 0 {
		return f
	}
	a := fs.atoms[f.atom]
	if a.Ret != nil {
		if a.Ret == ret {
			return fs.at(f.hi, ret)
		}
		return fs.at(f.lo, ret)
	}
	return fs.ite(fs.node(f.atom, fTrue, fFalse), fs.at(f.hi, ret), fs.at(f.lo, ret))
}

// possible is when f can hold, whatever the state is: what the server can tell of it.
func (fs *formulas) possible(f *formula) *formula {
	for next := fs.subst(f, fs.solved); next != f; next = fs.subst(f, fs.solved) {
		f = next
	}
	return fs.anyState(f)
}

func (fs *formulas) anyState(f *formula) *formula {
	if f.atom < 0 {
		return f
	}
	if r := fs.any[f]; r != nil {
		return r
	}
	hi, lo := fs.anyState(f.hi), fs.anyState(f.lo)
	r := fs.or(hi, lo)
	if !fs.atoms[f.atom].Browser {
		r = fs.ite(fs.node(f.atom, fTrue, fFalse), hi, lo)
	}
	fs.any[f] = r
	return r
}

// pending is an atom that stands for possible(f).
type pending struct{ is, f *formula }

// possibleLater is possible(f) for an f that reads variables of loops that are still being compiled.
func (fs *formulas) possibleLater(f *formula) *formula {
	open := false
	var walk func(f *formula)
	seen := map[*formula]bool{}
	walk = func(f *formula) {
		if f.atom < 0 || open || seen[f] {
			return
		}
		seen[f] = true
		open = strings.HasPrefix(fs.atoms[f.atom].Go, "\x00")
		walk(f.hi)
		walk(f.lo)
	}
	for next := fs.subst(f, fs.solved); next != f; next = fs.subst(f, fs.solved) {
		f = next
	}
	if walk(f); !open {
		return fs.possible(f)
	}
	p := pending{is: fs.newVar(), f: f}
	fs.later = append(fs.later, p)
	return p.is
}

// settle works out what possibleLater left open, once every loop is compiled.
func (fs *formulas) settle() {
	for _, p := range fs.later {
		fs.solved[p.is.atom] = fs.possible(p.f)
	}
	fs.later = nil
}

// goExpr is possible(f), without "took" atoms, as a Go condition.
func (fs *formulas) goExpr(f *formula) string { return fs.goText(fs.possible(f)) }

func (fs *formulas) goText(f *formula) string {
	if fs.text++; fs.text > maxFormulas {
		fs.tooBig = true
		return "true"
	}
	switch f {
	case fTrue:
		return "true"
	case fFalse:
		return "false"
	}
	a, not := fs.atoms[f.atom].Go, fs.atoms[f.atom].Not
	either := not == "" // one of a and not holds
	if either {
		not = "!" + a
		if strings.Contains(a, " ") {
			not = "!(" + a + ")"
		}
	}
	switch {
	case f.hi == fTrue && f.lo == fFalse:
		return a
	case f.hi == fFalse && f.lo == fTrue:
		return not
	case f.hi == fTrue && either:
		return a + " || " + fs.goText(f.lo)
	case f.lo == fTrue && either:
		return not + " || " + fs.goText(f.hi)
	case f.lo == fFalse:
		return a + " && " + fs.goParen(f.hi)
	case f.hi == fFalse:
		return not + " && " + fs.goParen(f.lo)
	}
	side := func(a string, f *formula) string {
		if f == fTrue {
			return a
		}
		return a + " && " + fs.goParen(f)
	}
	return side(a, f.hi) + " || " + side(not, f.lo)
}

func (fs *formulas) goParen(f *formula) string {
	s := fs.goText(f)
	if strings.Contains(s, "||") {
		return "(" + s + ")"
	}
	return s
}

// needs maps a name to when its value is needed.
type needs map[string]*formula

func (fs *formulas) addNeed(n needs, name string, f *formula) {
	if f == fFalse {
		return
	}
	if old := n[name]; old != nil {
		f = fs.or(old, f)
	}
	n[name] = f
}

func (n needs) get(name string) *formula {
	if f := n[name]; f != nil {
		return f
	}
	return fFalse
}

func (n needs) clone() needs {
	out := make(needs, len(n))
	for k, v := range n {
		out[k] = v
	}
	return out
}

func (fs *formulas) merge(into, from needs, when *formula) {
	for k, v := range from {
		fs.addNeed(into, k, fs.and(when, v))
	}
}

func (n needs) equal(o needs) bool {
	if len(n) != len(o) {
		return false
	}
	for k, v := range n {
		if o[k] != v {
			return false
		}
	}
	return true
}

func (n needs) names() []string {
	out := make([]string, 0, len(n))
	for k := range n {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
