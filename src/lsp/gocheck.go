package lsp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/build"
	"go/importer"
	"go/parser"
	"go/scanner"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/lynjsx/lyn-go/src/compiler"
)

// The Go check: Lyn's own compiler turns a `.lyng` page into Go, but it does not know every name or
// type that Go does. Before this check, a name that is never declared (`comment = "high"` with no
// `comment :=`) or a call with the wrong argument types only failed at `lyn build`. The language
// server now runs go/types on the Go generated for the open page's package and shows its errors at
// the `.lyng` lines that the generated code's `//line` directives point to.
//
// Packages of the app's own module are checked from source (generated Go for `.lyng` files plus the
// plain .go files beside them), so the check sees unsaved edits and other `.lyng` packages without a
// build. Everything else (the standard library, the lyn package, third-party modules) is read from
// the export data that `go list -export` leaves in the Go build cache: that is what the Go compiler
// itself would see, and after the first build it takes about a tenth of a second.

// GoCheckTimeout bounds one `go list -export` run (the first one may build the dependencies).
var GoCheckTimeout = 2 * time.Minute

// goCheckLog receives the one-time notice when the Go check cannot run (go missing, module broken).
var goCheckLog io.Writer = os.Stderr

// goListFn runs `go list` in dir (indirected for tests).
var goListFn = func(ctx context.Context, dir string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return out, errors.New(msg)
	}
	return out, nil
}

// exportCache remembers, per project root, where `go list -export` put each external package's
// export data. It is refreshed when go.mod or go.sum change or an import path is new.
type exportCache struct {
	mu       sync.Mutex
	projects map[string]*projectExports
	logged   map[string]bool
}

type projectExports struct {
	stamp   string
	exports map[string]string // import path -> export data file ("" = could not be built)
}

var goExports = &exportCache{projects: map[string]*projectExports{}, logged: map[string]bool{}}

func moduleStamp(root string) string {
	var b strings.Builder
	for _, name := range []string{"go.mod", "go.sum", "go.work", "go.work.sum"} {
		if st, err := os.Stat(filepath.Join(root, name)); err == nil {
			fmt.Fprintf(&b, "%s:%d:%d;", name, st.Size(), st.ModTime().UnixNano())
		}
	}
	return b.String()
}

func (c *exportCache) logOnce(root, msg string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.logged[root] {
		return
	}
	c.logged[root] = true
	if goCheckLog != nil {
		fmt.Fprintf(goCheckLog, "lyn lsp: Go check skipped for %s: %s\n", root, msg)
	}
}

// lookup returns the export data files for paths (and their dependencies), running `go list` for
// any path not seen before. ok is false when the toolchain could not resolve one of them.
func (c *exportCache) lookup(root string, paths []string) (map[string]string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	stamp := moduleStamp(root)
	pe := c.projects[root]
	if pe == nil || pe.stamp != stamp {
		pe = &projectExports{stamp: stamp, exports: map[string]string{}}
		c.projects[root] = pe
	}
	var missing []string
	for _, p := range paths {
		f, seen := pe.exports[p]
		if !seen {
			missing = append(missing, p)
			continue
		}
		if f != "" {
			if _, err := os.Stat(f); err != nil { // the build cache was trimmed
				missing = append(missing, p)
			}
		}
	}
	if len(missing) > 0 {
		ctx, cancel := context.WithTimeout(context.Background(), GoCheckTimeout)
		defer cancel()
		args := append([]string{"list", "-e", "-export", "-deps", "-json=ImportPath,Export,Error,DepsErrors"}, missing...)
		out, err := goListFn(ctx, root, args...)
		if err != nil {
			return nil, err
		}
		dec := json.NewDecoder(bytes.NewReader(out))
		for {
			var p struct {
				ImportPath string
				Export     string
			}
			if err := dec.Decode(&p); err != nil {
				break
			}
			pe.exports[p.ImportPath] = p.Export
		}
		for _, p := range missing {
			if _, ok := pe.exports[p]; !ok {
				pe.exports[p] = ""
			}
		}
	}
	res := make(map[string]string, len(pe.exports))
	for k, v := range pe.exports {
		res[k] = v
	}
	for _, p := range paths {
		if res[p] == "" {
			return nil, fmt.Errorf("go list could not build %s", p)
		}
	}
	return res, nil
}

// goFile is one Go file of a package checked from source.
type goFile struct {
	name string // absolute path (generated files: where `lyn build` places them virtually)
	src  string
}

type sourcePkg struct {
	dir   string
	files []goFile
}

// goChecker type-checks the open page's package from source.
type goChecker struct {
	root    string
	modPath string
	fset    *token.FileSet
	pkgs    map[string]*sourcePkg // import path -> source files (packages of the app's module)
	checked map[string]*types.Package
	busy    map[string]bool
	ext     types.Importer
	extErr  error
}

func (g *goChecker) inModule(p string) bool {
	return g.modPath != "" && (p == g.modPath || strings.HasPrefix(p, g.modPath+"/"))
}

// sourcePackage collects the Go files of a package of the app's module: the Go generated for its
// `.lyng` files (from res) plus the plain non-test .go files in its directory.
func (g *goChecker) sourcePackage(importPath string, generated map[string][]*compiler.CompiledFile) *sourcePkg {
	if sp, ok := g.pkgs[importPath]; ok {
		return sp
	}
	rel := strings.TrimPrefix(strings.TrimPrefix(importPath, g.modPath), "/")
	dir := filepath.Join(g.root, filepath.FromSlash(rel))
	sp := &sourcePkg{dir: dir}
	for _, cf := range generated[importPath] {
		sp.files = append(sp.files, goFile{name: filepath.Join(g.root, filepath.FromSlash(cf.OutputGoFile)), src: cf.GoCode})
	}
	if entries, err := os.ReadDir(dir); err == nil {
		ctxt := build.Default
		for _, e := range entries {
			n := e.Name()
			if e.IsDir() || !strings.HasSuffix(n, ".go") || strings.HasSuffix(n, "_test.go") || strings.HasSuffix(n, "_lyn.go") || n == "lyn_app_gen.go" {
				continue
			}
			if ok, err := ctxt.MatchFile(dir, n); err != nil || !ok {
				continue
			}
			if b, err := os.ReadFile(filepath.Join(dir, n)); err == nil {
				sp.files = append(sp.files, goFile{name: filepath.Join(dir, n), src: string(b)})
			}
		}
	}
	if len(sp.files) == 0 {
		sp = nil
	}
	g.pkgs[importPath] = sp
	return sp
}

func (g *goChecker) parse(sp *sourcePkg) ([]*ast.File, error) {
	files := make([]*ast.File, 0, len(sp.files))
	for _, f := range sp.files {
		af, err := parser.ParseFile(g.fset, f.name, f.src, parser.ParseComments|parser.SkipObjectResolution)
		if af == nil {
			return nil, err
		}
		files = append(files, af)
	}
	return files, nil
}

// Import implements types.Importer: the app's own packages from source, the rest from export data.
func (g *goChecker) Import(p string) (*types.Package, error) {
	if p == "unsafe" {
		return types.Unsafe, nil
	}
	if !g.inModule(p) {
		if g.ext == nil {
			return nil, g.extErr
		}
		return g.ext.Import(p)
	}
	if pkg, ok := g.checked[p]; ok {
		return pkg, nil
	}
	if g.busy[p] {
		return nil, fmt.Errorf("import cycle through %s", p)
	}
	sp := g.pkgs[p]
	if sp == nil {
		return nil, fmt.Errorf("package %s not found in the app", p)
	}
	g.busy[p] = true
	defer delete(g.busy, p)
	files, _ := g.parse(sp)
	conf := types.Config{Importer: g, IgnoreFuncBodies: true, Error: func(error) {}, FakeImportC: true}
	pkg, _ := conf.Check(p, g.fset, files, nil)
	g.checked[p] = pkg
	return pkg, nil
}

// collectImports walks the import graph of the app's packages starting at start, filling g.pkgs,
// and returns the external import paths (sorted).
func (g *goChecker) collectImports(start string, generated map[string][]*compiler.CompiledFile) []string {
	ext := map[string]bool{}
	seen := map[string]bool{}
	queue := []string{start}
	for len(queue) > 0 {
		p := queue[0]
		queue = queue[1:]
		if seen[p] {
			continue
		}
		seen[p] = true
		sp := g.sourcePackage(p, generated)
		if sp == nil {
			continue
		}
		for _, f := range sp.files {
			af, err := parser.ParseFile(token.NewFileSet(), f.name, f.src, parser.ImportsOnly)
			if af == nil && err != nil {
				continue
			}
			for _, im := range af.Imports {
				ip := strings.Trim(im.Path.Value, "\"`")
				switch {
				case ip == "C" || ip == "unsafe":
				case g.inModule(ip):
					queue = append(queue, ip)
				default:
					ext[ip] = true
				}
			}
		}
	}
	out := make([]string, 0, len(ext))
	for p := range ext {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

// goCheckable reports whether the Go check can run for doc: a project with a module, and no Lyn
// errors in the open page's package (Lyn's errors come first; its Go output is incomplete then).
func goCheckable(doc analyzedDoc) (*compiler.CompiledFile, bool) {
	res := doc.project
	if res == nil || doc.currentUnit == nil || res.ModulePath == "" {
		return nil, false
	}
	if _, err := os.Stat(filepath.Join(res.RootDir, "go.mod")); err != nil {
		return nil, false
	}
	var cur *compiler.CompiledFile
	for _, cf := range res.Compiled {
		if cf != nil && cf.SourceFile == doc.relSlash {
			cur = cf
		}
	}
	if cur == nil || cur.GoCode == "" {
		return nil, false
	}
	pkgFiles := map[string]bool{}
	for _, cf := range res.Compiled {
		if cf != nil && cf.PkgImport == cur.PkgImport {
			pkgFiles[cf.SourceFile] = true
		}
	}
	for _, e := range res.Errors {
		if pkgFiles[e.File] || e.File == doc.filePath {
			return nil, false
		}
	}
	return cur, true
}

// GoDiagnostics type-checks the Go generated for the open page (and the rest of its package) and
// returns Go's errors that point into the page, at the page's lines. It returns nothing when the
// page has Lyn errors, is not in a Go module, or the Go toolchain cannot resolve its imports.
func (a *Analyzer) GoDiagnostics(uri, text string) []Diagnostic {
	return goDiagnostics(a.analyze(uri, text), text)
}

func goDiagnostics(doc analyzedDoc, text string) (diags []Diagnostic) {
	diags = []Diagnostic{}
	defer func() {
		if rec := recover(); rec != nil {
			diags = []Diagnostic{}
		}
	}()
	cur, ok := goCheckable(doc)
	if !ok {
		return diags
	}
	res := doc.project
	generated := map[string][]*compiler.CompiledFile{}
	for _, cf := range res.Compiled {
		if cf != nil && cf.GoCode != "" {
			generated[cf.PkgImport] = append(generated[cf.PkgImport], cf)
		}
	}
	g := &goChecker{
		root:    res.RootDir,
		modPath: res.ModulePath,
		fset:    token.NewFileSet(),
		pkgs:    map[string]*sourcePkg{},
		checked: map[string]*types.Package{},
		busy:    map[string]bool{},
	}
	extPaths := g.collectImports(cur.PkgImport, generated)
	exports, err := goExports.lookup(res.RootDir, extPaths)
	if err != nil {
		goExports.logOnce(res.RootDir, err.Error())
		return diags
	}
	g.ext = importer.ForCompiler(g.fset, "gc", func(p string) (io.ReadCloser, error) {
		f := exports[p]
		if f == "" {
			return nil, fmt.Errorf("no export data for %s", p)
		}
		return os.Open(f)
	})
	sp := g.pkgs[cur.PkgImport]
	if sp == nil {
		return diags
	}
	files, err := g.parse(sp)
	if err != nil {
		var el scanner.ErrorList
		if errors.As(err, &el) && len(el) > 0 {
			return diags // a syntax error in generated Go: Lyn's parser already reports the user's
		}
	}

	var typeErrs []types.Error
	importFailed := false
	conf := types.Config{
		Importer:    g,
		FakeImportC: true,
		Error: func(err error) {
			if te, ok := err.(types.Error); ok {
				if strings.HasPrefix(te.Msg, "could not import ") {
					importFailed = true
				}
				typeErrs = append(typeErrs, te)
			}
		},
	}
	info := &types.Info{Scopes: map[ast.Node]*types.Scope{}}
	pkg, _ := conf.Check(cur.PkgImport, g.fset, files, info)
	if importFailed || pkg == nil {
		goExports.logOnce(res.RootDir, "an import could not be loaded")
		return diags
	}

	srcByName := map[string]string{}
	for _, f := range sp.files {
		srcByName[f.name] = f.src
	}
	lyngPath := filepath.Join(res.RootDir, filepath.FromSlash(doc.relSlash))
	seen := map[string]bool{}
	for _, te := range typeErrs {
		d, ok := mapGoError(g.fset, te, lyngPath, srcByName, text)
		if !ok {
			continue
		}
		key := fmt.Sprintf("%d:%d:%s", d.Range.Start.Line, d.Range.Start.Character, d.Message)
		if seen[key] {
			continue
		}
		seen[key] = true
		diags = append(diags, d)
	}

	// Browser code (event handlers) is compiled to JavaScript, so Go never sees it: check that the
	// bare names it uses as package-level names exist in the package, its imports or Go's builtins.
	curGen := filepath.Join(res.RootDir, filepath.FromSlash(cur.OutputGoFile))
	var fileScope *types.Scope
	for _, f := range files {
		if g.fset.File(f.Pos()).Name() == curGen {
			fileScope = info.Scopes[f]
		}
	}
	doneOff := map[int]bool{}
	for _, bn := range doc.currentUnit.BrowserNames {
		if doneOff[bn.Offset] || bn.Offset < 0 || bn.Offset >= len(text) || !strings.HasPrefix(text[bn.Offset:], bn.Name) {
			continue
		}
		doneOff[bn.Offset] = true
		if pkg.Scope().Lookup(bn.Name) != nil || types.Universe.Lookup(bn.Name) != nil ||
			(fileScope != nil && fileScope.Lookup(bn.Name) != nil) {
			continue
		}
		d := Diagnostic{
			Range:    Range{Start: offsetToPosition(text, bn.Offset), End: offsetToPosition(text, bn.Offset+len(bn.Name))},
			Severity: 1,
			Source:   "go",
			Message:  "undefined: " + bn.Name,
		}
		key := fmt.Sprintf("%d:%d:%s", d.Range.Start.Line, d.Range.Start.Character, d.Message)
		if !seen[key] {
			seen[key] = true
			diags = append(diags, d)
		}
	}
	sort.SliceStable(diags, func(i, j int) bool {
		a, b := diags[i].Range.Start, diags[j].Range.Start
		return a.Line < b.Line || (a.Line == b.Line && a.Character < b.Character)
	})
	return diags
}

// tokenAt returns the Go token that starts at off in src, and whether it is an identifier.
func tokenAt(src string, off int) (string, bool) {
	if off < 0 || off >= len(src) {
		return "", false
	}
	end := strings.IndexByte(src[off:], '\n')
	if end < 0 {
		end = len(src) - off
	}
	line := src[off : off+end]
	var s scanner.Scanner
	fs := token.NewFileSet()
	s.Init(fs.AddFile("", -1, len(line)), []byte(line), func(token.Position, string) {}, 0)
	_, tk, lit := s.Scan()
	switch {
	case tk == token.IDENT:
		return lit, true
	case tk.IsLiteral():
		return lit, false
	case tk.IsOperator() || tk.IsKeyword():
		return tk.String(), tk.IsKeyword()
	}
	return "", false
}

// mapGoError turns a go/types error into a Diagnostic on the `.lyng` page, or ok=false when it is
// not in the page or comes from code Lyn generated.
func mapGoError(fset *token.FileSet, te types.Error, lyngPath string, srcByName map[string]string, text string) (Diagnostic, bool) {
	adj := fset.PositionFor(te.Pos, true)
	if filepath.Clean(adj.Filename) != filepath.Clean(lyngPath) || adj.Line <= 0 {
		return Diagnostic{}, false
	}
	raw := fset.PositionFor(te.Pos, false)
	gen := srcByName[raw.Filename]
	tok, isIdent := tokenAt(gen, raw.Offset)
	if strings.HasPrefix(tok, "__lyn") || strings.Contains(te.Msg, "__lyn_") || strings.Contains(te.Msg, "__lyn ") {
		return Diagnostic{}, false // generated code, not the page's
	}
	// The page's lyn.X(...) calls run on the render context as __lyn.X(...)
	msg := strings.ReplaceAll(te.Msg, "__lyn.", "lyn.")
	if strings.Contains(msg, "__lyn") {
		return Diagnostic{}, false
	}
	if name, ok := strings.CutPrefix(te.Msg, "undefined: "); ok && !isIdent {
		tok, isIdent = name, true
	}
	lines := strings.Split(text, "\n")
	line := adj.Line - 1
	if line >= len(lines) {
		return Diagnostic{}, false
	}
	d := Diagnostic{Severity: 1, Source: "go", Message: msg}
	if tok != "" {
		// A statement copied from the page keeps its line; markup is folded into the line of its
		// `return`, so look for the name on that line first, then on the following lines.
		last := max(nextMappedLine(gen, raw.Line, lyngPath, len(lines)), line)
		pat := regexp.QuoteMeta(tok)
		if isIdent {
			pat = `\b` + pat + `\b`
		}
		re := regexp.MustCompile(pat)
		for l := line; l < len(lines) && l <= last; l++ {
			if loc := re.FindStringIndex(lines[l]); loc != nil {
				d.Range = Range{
					Start: Position{Line: l, Character: utf16Len(lines[l][:loc[0]])},
					End:   Position{Line: l, Character: utf16Len(lines[l][:loc[1]])},
				}
				return d, true
			}
		}
		if isIdent && strings.HasPrefix(te.Msg, "undefined: ") {
			// an undefined name further down the same markup
			for l := last + 1; l < len(lines); l++ {
				if loc := re.FindStringIndex(lines[l]); loc != nil {
					d.Range = Range{
						Start: Position{Line: l, Character: utf16Len(lines[l][:loc[0]])},
						End:   Position{Line: l, Character: utf16Len(lines[l][:loc[1]])},
					}
					return d, true
				}
			}
		}
	}
	lt := lines[line]
	start := len(lt) - len(strings.TrimLeft(lt, " \t"))
	end := len(strings.TrimRight(lt, " \t\r"))
	if end <= start {
		end = start + 1
		if end > len(lt) {
			start, end = 0, 0
		}
	}
	d.Range = Range{
		Start: Position{Line: line, Character: utf16Len(lt[:start])},
		End:   Position{Line: line, Character: utf16Len(lt[:min(end, len(lt))])},
	}
	if d.Range.End == d.Range.Start {
		d.Range.End.Character++
	}
	return d, true
}

var reLineDirective = regexp.MustCompile(`(?m)^//line (.+):(\d+)$`)

// nextMappedLine returns the 0-based page line before the next `//line` directive into the page
// after generated line genLine (1-based): the last page line the code at genLine can come from.
func nextMappedLine(gen string, genLine int, lyngPath string, nLines int) int {
	base := path.Base(filepath.ToSlash(lyngPath))
	best := nLines - 1
	lineNo := 1
	for _, l := range strings.Split(gen, "\n") {
		if lineNo > genLine {
			if m := reLineDirective.FindStringSubmatch(l); m != nil && path.Base(m[1]) == base {
				var n int
				fmt.Sscanf(m[2], "%d", &n)
				if n-2 >= 0 && n-2 < best {
					best = n - 2
				}
				break
			}
		}
		lineNo++
	}
	return best
}

func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		if r >= 0x10000 {
			n += 2
		} else {
			n++
		}
	}
	return n
}
