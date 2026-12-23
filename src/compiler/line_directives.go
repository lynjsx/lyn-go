package compiler

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"go/ast"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Generated Go carries `//line` directives so compile errors, `go vet`, panics, stack traces, coverage
// and debuggers (delve) report the `.lyng` file and line instead of the generated `_lyn.go` file.
//
// The emitter cannot write the directives directly: the component body goes through several text
// rewrites and gofmt (which collapses blank lines and splits statements), so line counts change. Instead
// it puts a `/*lyn@N*/` marker (N = `.lyng` line) in front of every declaration and statement copied
// from the source, and a `/*lyn@gen*/` marker in front of purely generated code. Comments survive the
// rewrites and gofmt, and applyLineMarkers then turns the markers into directives after formatting,
// writing one only where the line mapping actually changes.

// Each process has marks of its own, so that a source with /*lyn@5*/ in a text or a comment keeps it.
var lineMark = "/*lyn@" + markSecret() + ":"

func markSecret() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

var reLineMarker = regexp.MustCompile(regexp.QuoteMeta(lineMark) + `(\d+|gen)\*/ ?`)

// reTrailingLineMarker matches a marker at the end of emitted text (just before a `return`).
var reTrailingLineMarker = regexp.MustCompile(regexp.QuoteMeta(lineMark) + `\d+\*/[ \t]*$`)

// reInlineDirective matches a directive within a line; it always names the .lyng file.
var reInlineDirective = regexp.MustCompile(`/\*line [^*]*:(\d+)\*/`)

var genLineMarker = lineMark + "gen*/"

func srcLineMarker(line int) string {
	return lineMark + strconv.Itoa(line) + "*/"
}

// exprMarker is the marker of an expression in markup that starts at off (or after the spaces there). Markup of many lines
// is one line of Go, in which each expression says its own line.
func (u *SourceUnit) exprMarker(off int) string {
	for off < len(u.Original) && strings.IndexByte(" \t\r\n", u.Original[off]) >= 0 {
		off++
	}
	return srcLineMarker(u.origLine(off)) + " "
}

// moveTrailingLineMarker returns prefix without a trailing line marker, plus that marker ("" if none),
// so code inserted in front of a statement does not steal the statement's line.
func moveTrailingLineMarker(prefix string) (string, string) {
	loc := reTrailingLineMarker.FindStringIndex(prefix)
	if loc == nil {
		return prefix, ""
	}
	return prefix[:loc[0]], strings.TrimRight(prefix[loc[0]:], " \t")
}

// lyngLine returns the `.lyng` line of a GoSource offset. GoSource replaces each JSX tree with a short
// placeholder, so its own line numbers drift from the `.lyng` file after the first multi-line tree.
func (u *SourceUnit) lyngLine(goOff int) int {
	orig := goOff
	if u.Extracted != nil {
		orig = u.Extracted.MapOffset(goOff)
	}
	return u.origLine(orig)
}

// origLine returns the `.lyng` line of an offset in the original source.
func (u *SourceUnit) origLine(off int) int {
	if u.lineStarts == nil {
		u.lineStarts = []int{0}
		for i := 0; i < len(u.Original); i++ {
			if u.Original[i] == '\n' {
				u.lineStarts = append(u.lineStarts, i+1)
			}
		}
	}
	return sort.Search(len(u.lineStarts), func(i int) bool { return u.lineStarts[i] > off })
}

// reUserNodeBody matches a `lyn.Node {` whose body starts on the next line.
var reUserNodeBody = regexp.MustCompile(`lyn\.Node \{[ \t]*\n\s*`)

// markUserNodeBodies marks the first statement of each multi-line `func(...) lyn.Node {` callback
// written in a JSX child expression (srcExpr, at original offset srcOff before trimming) with the
// statement's own `.lyng` line. Following statements are copied line by line, so they continue from it.
func (u *SourceUnit) markUserNodeBodies(goExpr, srcExpr string, srcOff int) string {
	for srcOff < len(u.Original) && strings.IndexByte(" \t\r\n", u.Original[srcOff]) >= 0 {
		srcOff++ // srcExpr is trimmed
	}
	for _, m := range reUserNodeBody.FindAllStringIndex(srcExpr, -1) {
		if strings.Contains(srcExpr[:m[1]], "__lyn_jsx(") {
			break // nested JSX before this point is shorter in srcExpr than in the source
		}
		first := srcExpr[m[1]:]
		if i := strings.IndexByte(first, '\n'); i >= 0 {
			first = first[:i]
		}
		if i := strings.Index(first, "__lyn_jsx("); i >= 0 {
			first = first[:i]
		}
		first = strings.TrimSpace(first)
		loc := regexp.MustCompile(`lyn\.Node \{[ \t]*\n\s*` + regexp.QuoteMeta(first)).FindStringIndex(goExpr)
		if loc == nil {
			continue // rewritten (ternary desugaring): markNodeFuncBodies uses the expression's line
		}
		brace := loc[0] + len("lyn.Node {")
		goExpr = goExpr[:brace] + " " + srcLineMarker(u.origLine(srcOff+m[1])) + goExpr[brace:]
	}
	return goExpr
}

// reNodeFuncBody matches the opening brace of a generated `func(...) lyn.Node {` body.
var reNodeFuncBody = regexp.MustCompile(`lyn\.Node \{`)

// markNodeFuncBodies puts a marker for line after every `lyn.Node {` in Go generated from a JSX child
// expression that has none yet (nested children were marked with their own lines first). gofmt starts
// a new line after such a brace, so the code of a JSX ternary, `if` or lyn.Map callback reports the
// `.lyng` line of its expression instead of the line of the enclosing `return`.
func markNodeFuncBodies(expr string, line int) string {
	locs := reNodeFuncBody.FindAllStringIndex(expr, -1)
	if locs == nil {
		return expr
	}
	var b strings.Builder
	last := 0
	for _, loc := range locs {
		b.WriteString(expr[last:loc[1]])
		last = loc[1]
		if !strings.HasPrefix(strings.TrimLeft(expr[last:], " "), lineMark) {
			b.WriteString(" " + srcLineMarker(line))
		}
	}
	b.WriteString(expr[last:])
	return b.String()
}

// stmtMarkerOffsets returns the GoSource offset and `.lyng` line of every statement inside node (every
// statement list: blocks, case and select clauses, function literals), skipping offsets inside skip.
func (u *SourceUnit) stmtMarkerOffsets(node ast.Node, skip [][2]int) map[int]int {
	out := map[int]int{}
	add := func(s ast.Stmt) {
		off := u.Fset.Position(s.Pos()).Offset
		for _, r := range skip {
			if off >= r[0] && off < r[1] {
				return
			}
		}
		out[off] = u.lyngLine(off)
	}
	ast.Inspect(node, func(n ast.Node) bool {
		switch b := n.(type) {
		case *ast.BlockStmt:
			for _, s := range b.List {
				add(s)
			}
		case *ast.CaseClause:
			for _, s := range b.Body {
				add(s)
			}
		case *ast.CommClause:
			for _, s := range b.Body {
				add(s)
			}
		}
		return true
	})
	return out
}

// insertLineMarkers inserts a marker at each offset (relative to base) of src.
func insertLineMarkers(src string, base int, marks map[int]int) string {
	offs := make([]int, 0, len(marks))
	for off := range marks {
		if off-base >= 0 && off-base <= len(src) {
			offs = append(offs, off)
		}
	}
	sort.Ints(offs)
	var b strings.Builder
	last := 0
	for _, off := range offs {
		b.WriteString(src[last : off-base])
		b.WriteString(srcLineMarker(marks[off]))
		last = off - base
	}
	b.WriteString(src[last:])
	return b.String()
}

// applyLineMarkers replaces the markers in formatted Go with `//line` directives. srcName is the
// `.lyng` file and genName the generated file, both relative to the generated file's directory.
func applyLineMarkers(code, srcName, genName string) string {
	if !strings.Contains(code, lineMark) {
		return code
	}
	lines := strings.Split(code, "\n")
	out := make([]string, 0, len(lines)+len(lines)/4)
	inSrc := false // the current mapping points at the .lyng file
	next := 0      // .lyng line of the next output line while inSrc
	pending := ""  // marker value waiting for the next real line
	for _, line := range lines {
		// A marker that starts the line applies to it; one that ends the line (gofmt moved the statement
		// after `{` to the next line) applies to the next line; a marker on its own line does both.
		trailing, inline := "", 0
		if ms := reLineMarker.FindAllStringSubmatchIndex(line, -1); len(ms) > 0 {
			first, last := ms[0], ms[len(ms)-1]
			if pending == "" && strings.TrimSpace(line[:first[0]]) == "" {
				pending = line[first[2]:first[3]]
			}
			if strings.TrimSpace(line[last[1]:]) == "" {
				trailing = line[last[2]:last[3]]
			}
			if strings.TrimSpace(reLineMarker.ReplaceAllString(line, "")) == "" {
				continue // a marker on its own line is leading: it applies to the next line
			}
			line, inline = inlineDirectives(line, srcName, at(pending, inSrc, next))
		}
		if pending != "" {
			if pending == "gen" {
				if inSrc {
					out = append(out, fmt.Sprintf("//line %s:%d", genName, len(out)+2))
					inSrc = false
				}
			} else if n, _ := strconv.Atoi(pending); !inSrc || n != next {
				out = append(out, fmt.Sprintf("//line %s:%d", srcName, n))
				inSrc, next = true, n
			}
			pending = ""
		}
		out = append(out, strings.TrimRight(line, " \t"))
		if inline > 0 {
			inSrc, next = true, inline
		}
		next++
		pending = trailing
	}
	return strings.Join(out, "\n")
}

// at is the .lyng line of the code at the start of a line, 0 for generated code.
func at(pending string, inSrc bool, next int) int {
	if n, err := strconv.Atoi(pending); err == nil {
		return n
	}
	if pending == "" && inSrc {
		return next
	}
	return 0
}

// inlineDirectives turns the markers within a line into directives of their own where the .lyng line changes, and
// removes the others. It returns the line and the last .lyng line it named (0: none).
func inlineDirectives(line, srcName string, cur int) (string, int) {
	var b strings.Builder
	last, named := 0, 0
	for _, m := range reLineMarker.FindAllStringSubmatchIndex(line, -1) {
		b.WriteString(line[last:m[0]])
		last = m[1]
		n, err := strconv.Atoi(line[m[2]:m[3]])
		if err != nil || n == cur || strings.TrimSpace(line[:m[0]]) == "" || strings.TrimSpace(line[m[1]:]) == "" {
			// (without the space that gofmt put before the marker)
			if before := b.String(); strings.HasSuffix(before, "( ") || strings.HasSuffix(before, " ") && strings.HasPrefix(line[last:], ",") {
				b.Reset()
				b.WriteString(before[:len(before)-1])
			}
			continue
		}
		fmt.Fprintf(&b, "/*line %s:%d*/ ", srcName, n)
		cur, named = n, n
	}
	return b.String() + line[last:], named
}

// stripLineMarkers removes the markers (for code shown in a syntax error).
func stripLineMarkers(code string) string {
	return reLineMarker.ReplaceAllString(code, "")
}

// RelocateLineDirectives rewrites the `//line` directives of a generated file written to genPath
// instead of next to its source srcPath (both absolute): the `.lyng` name becomes relative to genPath's
// directory, and the directives returning to generated code name genPath's file.
func RelocateLineDirectives(code, srcPath, genPath string) string {
	if !strings.Contains(code, "\n//line ") {
		return code
	}
	srcBase := filepath.Base(srcPath)
	srcName := srcBase
	if rel, err := filepath.Rel(filepath.Dir(genPath), srcPath); err == nil {
		srcName = filepath.ToSlash(rel)
	}
	lines := strings.Split(code, "\n")
	for i, l := range lines {
		if !strings.HasPrefix(l, "//line ") {
			if strings.Contains(l, "/*line ") {
				lines[i] = reInlineDirective.ReplaceAllString(l, "/*line "+strings.ReplaceAll(srcName, "$", "$$")+":$1*/")
			}
			continue
		}
		spec := l[len("//line "):]
		colon := strings.LastIndexByte(spec, ':')
		name := srcName
		if spec[:colon] != srcBase {
			name = filepath.Base(genPath)
		}
		lines[i] = "//line " + name + spec[colon:]
	}
	return strings.Join(lines, "\n")
}

// FuncSpan is a function or method of a `.lyng` file, in `.lyng` lines (for coverage reports).
type FuncSpan struct {
	Name      string
	StartLine int
	EndLine   int
}

// LyngFuncs parses a `.lyng` file and returns its functions and methods with their `.lyng` lines.
func LyngFuncs(file, src string) ([]FuncSpan, error) {
	unit, err := ParseUnit(file, "", src)
	if unit == nil || unit.AST == nil {
		if err == nil {
			err = fmt.Errorf("cannot parse %s", file)
		}
		return nil, err
	}
	var out []FuncSpan
	for _, d := range unit.AST.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok || fd.Body == nil {
			continue
		}
		out = append(out, FuncSpan{
			Name:      fd.Name.Name,
			StartLine: unit.lyngLine(unit.Fset.Position(fd.Pos()).Offset),
			EndLine:   unit.lyngLine(unit.Fset.Position(fd.End()).Offset),
		})
	}
	return out, nil
}
