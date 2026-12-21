package compiler

import (
	"go/ast"
	"go/parser"
	"go/scanner"
	"go/token"
	"sort"
	"strconv"
	"strings"
)

// A file may import lyn with a dot, as Go allows:
//
//	import . "github.com/lynjsx/lyn-go/lyn"
//
//	func Counter() Node {
//		count := State(0)
//		...
//
// The compiler knows lyn's calls by their `lyn.` (lyn.State, lyn.Map, lyn.PagePath, ...), so right after the JSX is
// taken out such a file is read as if it said `lyn.State(0)`: a bare name of lyn that neither the file nor its
// package declares gets `lyn.` in front, and the import is named lyn. (Go would reject a package-level name that the
// dot import also brings; here the package's own name wins, as with plain component tags.) Offset segments record each insertion, so errors and source maps
// still point at what the developer wrote.

// dotImportLynSpec finds `import . ".../lyn"` in Go source and says whether the file also imports lyn by the name lyn.
func dotImportLynSpec(f *ast.File) (dot *ast.ImportSpec, named bool) {
	for _, imp := range f.Imports {
		if p, err := strconv.Unquote(imp.Path.Value); err != nil || p != lynImportPath {
			continue
		}
		switch {
		case imp.Name != nil && imp.Name.Name == ".":
			dot = imp
		case imp.Name == nil || imp.Name.Name == "lyn":
			named = true
		}
	}
	return dot, named
}

// HasLynDotImport says whether Go source (the file with its JSX taken out) imports lyn with a dot.
func HasLynDotImport(goSrc string) bool {
	f, err := parser.ParseFile(token.NewFileSet(), "", goSrc, parser.ImportsOnly)
	if err != nil {
		return false
	}
	dot, _ := dotImportLynSpec(f)
	return dot != nil
}

type goSrcEdit struct {
	start, end int // in GoSource
	text       string
}

// rewriteLynDotImport puts `lyn.` before the bare lyn names of a file that imports lyn with a dot, except the names
// in keep, which its package declares. It changes
// ext.GoSource, ext.Segments and the expressions of ext.Trees, and gives the import's offset in the original text; a
// file without that import is left as it is (-1).
func rewriteLynDotImport(file string, ext *ExtractedSource, keep map[string]bool) int {
	if !strings.Contains(ext.GoSource, lynImportPath) {
		return -1
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, file, ext.GoSource, 0) // with object resolution: f.Unresolved
	if err != nil {
		return -1 // the real parse reports it
	}
	dot, named := dotImportLynSpec(f)
	if dot == nil {
		return -1
	}
	off := func(p token.Pos) int { return fset.Position(p).Offset }
	at := ext.MapOffset(off(dot.Pos()))

	name := "lyn"
	if named {
		name = "_" // the file has lyn already; the dot import gives nothing more
	}
	edits := []goSrcEdit{{start: off(dot.Name.Pos()), end: off(dot.Name.End()), text: name}}

	// Go code: go/parser resolves names in the file's own scopes; what stays unresolved and is lyn's is lyn's.
	for _, id := range f.Unresolved {
		if lynExports[id.Name] && !keep[id.Name] {
			at := off(id.Pos())
			edits = append(edits, goSrcEdit{start: at, end: at, text: "lyn."})
		}
	}

	// Names the file declares anywhere: a markup expression may use a local of the code around it.
	declared := map[string]bool{}
	for name := range keep {
		declared[name] = true
	}
	ast.Inspect(f, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && id.Obj != nil && id.Obj.Pos() == id.Pos() {
			declared[id.Name] = true
		}
		return true
	})
	var exprs []*string
	seen := map[*JsxElementNode]bool{}
	var walk func(el *JsxElementNode)
	walk = func(el *JsxElementNode) {
		if el == nil || seen[el] {
			return
		}
		seen[el] = true
		for _, a := range el.Attrs {
			if a.Kind == JsxAttrExpr {
				exprs = append(exprs, &a.Value)
			}
			for _, n := range a.NestedJSX {
				walk(n)
			}
		}
		for _, c := range el.Children {
			switch c.Kind {
			case JsxChildExpr:
				exprs = append(exprs, &c.Expr)
			case JsxChildElement:
				walk(c.Element)
			}
			for _, n := range c.NestedJSX {
				walk(n)
			}
		}
	}
	for _, tree := range ext.Trees {
		walk(tree)
	}
	for _, e := range exprs {
		for _, decl := range exprDeclaredNames(*e) {
			declared[decl] = true
		}
	}
	for _, e := range exprs {
		*e = qualifyLynNames(*e, declared)
	}

	applyGoSrcEdits(ext, edits)
	return at
}

// reparseLynDotImports reads again each file that imports lyn with a dot and whose package declares, in another file,
// a name that lyn has too: that name is the package's (the package's own names come first, as with plain tags).
func reparseLynDotImports(res *ProjectResult, t *ProjectSymbolTable) {
	for i, u := range res.Units {
		if u.LynDotImport < 0 || u.AST == nil {
			continue
		}
		keep := map[string]bool{}
		for name := range t.DeclaredByPkg[u.PkgImport] {
			if lynExports[name] {
				keep[name] = true
			}
		}
		if len(keep) == 0 {
			continue
		}
		nu, _ := parseUnitKeeping(u.File, u.PkgImport, u.Original, keep)
		if nu == nil {
			continue
		}
		old := map[*CompileError]bool{}
		for _, e := range u.Errors {
			old[e] = true
		}
		errs := res.Errors[:0]
		for _, e := range res.Errors {
			if !old[e] {
				errs = append(errs, e)
			}
		}
		res.Errors = append(errs, nu.Errors...)
		res.Units[i] = nu
		if nu.AST != nil {
			t.addUnit(nu)
		}
	}
}

// exprDeclaredNames gives the names an expression declares (`x :=`, `var x`, parameters of its func literals).
func exprDeclaredNames(src string) []string {
	toks := scanExprTokens(src)
	var out []string
	for i, t := range toks {
		if t.tok != token.IDENT {
			continue
		}
		next := token.ILLEGAL
		if i+1 < len(toks) {
			next = toks[i+1].tok
		}
		prev := token.ILLEGAL
		if i > 0 {
			prev = toks[i-1].tok
		}
		// x :=, x, y :=, var x, func(x T), (x, y T)
		if next == token.DEFINE || prev == token.VAR || prev == token.CONST ||
			((prev == token.LPAREN || prev == token.COMMA) && i+1 < len(toks) && (toks[i+1].tok == token.IDENT || toks[i+1].tok == token.MUL || toks[i+1].tok == token.LBRACK || toks[i+1].tok == token.FUNC || toks[i+1].tok == token.ELLIPSIS)) {
			out = append(out, t.lit)
		}
	}
	return out
}

type exprTok struct {
	off int
	tok token.Token
	lit string
}

func scanExprTokens(src string) []exprTok {
	fset := token.NewFileSet()
	file := fset.AddFile("", fset.Base(), len(src))
	var s scanner.Scanner
	s.Init(file, []byte(src), func(token.Position, string) {}, 0)
	var out []exprTok
	for {
		pos, tok, lit := s.Scan()
		if tok == token.EOF {
			return out
		}
		if tok == token.SEMICOLON && lit == "\n" {
			continue // inserted by the scanner
		}
		out = append(out, exprTok{off: file.Offset(pos), tok: tok, lit: lit})
	}
}

// qualifyLynNames puts `lyn.` before each bare lyn name of a markup expression that the file doesn't declare.
func qualifyLynNames(src string, declared map[string]bool) string {
	toks := scanExprTokens(src)
	var b strings.Builder
	last, changed := 0, false
	for i, t := range toks {
		if t.tok != token.IDENT || !lynExports[t.lit] || declared[t.lit] {
			continue
		}
		if i > 0 && toks[i-1].tok == token.PERIOD {
			continue // x.Name: a field or method
		}
		if i+1 < len(toks) && toks[i+1].tok == token.COLON && (i == 0 || toks[i-1].tok == token.LBRACE || toks[i-1].tok == token.COMMA) {
			continue // T{Name: v}: a field key
		}
		b.WriteString(src[last:t.off])
		b.WriteString("lyn.")
		last, changed = t.off, true
	}
	if !changed {
		return src
	}
	b.WriteString(src[last:])
	return b.String()
}

// applyGoSrcEdits changes ext.GoSource and adds an offset segment for each edit, so MapOffset keeps mapping to the
// original text.
func applyGoSrcEdits(ext *ExtractedSource, edits []goSrcEdit) {
	sort.SliceStable(edits, func(i, j int) bool { return edits[i].start < edits[j].start })
	var b strings.Builder
	var segs []OffsetSegment
	last, shift, si := 0, 0, 0
	old := ext.Segments
	for _, e := range edits {
		for si < len(old) && old[si].GoStart < e.start {
			s := old[si]
			s.GoStart += shift
			s.GoEnd += shift
			segs = append(segs, s)
			si++
		}
		b.WriteString(ext.GoSource[last:e.start])
		goStart := b.Len()
		b.WriteString(e.text)
		segs = append(segs, OffsetSegment{GoStart: goStart, GoEnd: b.Len(), OrigStart: ext.MapOffset(e.start), OrigEnd: ext.MapOffset(e.end)})
		shift += len(e.text) - (e.end - e.start)
		last = e.end
	}
	for ; si < len(old); si++ {
		s := old[si]
		s.GoStart += shift
		s.GoEnd += shift
		segs = append(segs, s)
	}
	b.WriteString(ext.GoSource[last:])
	ext.GoSource = b.String()
	ext.Segments = segs
}
