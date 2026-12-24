package compiler

import (
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/scanner"
	"go/token"
	"go/types"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/lynjsx/lyn-go/internal/source"
	"github.com/lynjsx/lyn-go/lyn"
)

// CompiledFile is the complete output of compiling a single `.lyn` source file.
type CompiledFile struct {
	SourceFile   string
	OutputGoFile string
	Package      string
	PkgImport    string
	GoCode       string
	ComponentJS  map[string]string    // Component FQN -> production JS
	DebugJS      map[string]string    // Component FQN -> source-mapped debug JS
	ServerCalls  map[string]*FuncInfo // All server functions referenced by this file's handlers/markup
	ServiceOnly  map[string]bool      // Those of ServerCalls that are there for //lyn:service alone: no browser code calls them
	Errors       []*CompileError
	Unit         *SourceUnit
}

// CompileSingleFile compiles a standalone `.lyn` file without a multi-file Project context.
func CompileSingleFile(file, pkgImport, src string) (*CompiledFile, error) {
	unit, err := ParseUnit(file, pkgImport, src)
	if err != nil && unit == nil {
		return nil, err
	}
	return CompileUnit(unit, nil, nil)
}

// CompileUnit compiles a parsed SourceUnit into Go + JS using an optional cross-file SymbolLookup
// and an optional set of extra same-file function names that cross-file handlers invoke via RPC.
func CompileUnit(unit *SourceUnit, symbols SymbolLookup, extraRPCFuncs map[string]bool) (cf *CompiledFile, err error) {
	if unit == nil {
		return nil, fmt.Errorf("compiler: nil source unit")
	}
	defer func() {
		if r := recover(); r != nil {
			ce := internalError(unit.File, unit.Original, r)
			if cf == nil {
				cf = &CompiledFile{SourceFile: unit.File, Package: unit.Package, PkgImport: unit.PkgImport, Unit: unit}
			}
			cf.GoCode = ""
			cf.Errors = append(cf.Errors, ce)
			err = ce
		}
	}()
	return compileUnit(unit, symbols, extraRPCFuncs)
}

func compileUnit(unit *SourceUnit, symbols SymbolLookup, extraRPCFuncs map[string]bool) (*CompiledFile, error) {
	res := &CompiledFile{
		SourceFile:  unit.File,
		Package:     unit.Package,
		PkgImport:   unit.PkgImport,
		ComponentJS: make(map[string]string),
		DebugJS:     make(map[string]string),
		ServerCalls: make(map[string]*FuncInfo),
		Errors:      append([]*CompileError(nil), unit.Errors...),
		Unit:        unit,
	}
	if unit.AST == nil {
		if len(res.Errors) > 0 {
			return res, res.Errors[0]
		}
		return res, fmt.Errorf("failed to parse %s", unit.File)
	}

	res.OutputGoFile = source.GoFile(unit.File)

	e := &goFileEmitter{
		unit:          unit,
		symbols:       symbols,
		res:           res,
		extraRPCFuncs: extraRPCFuncs,
		ownRPCFuncs:   make(map[string]*FuncInfo),
		ownAdminFuncs: make(map[string]*FuncInfo),
	}

	goCode, err := e.emit()
	if err != nil {
		if ce, ok := err.(*CompileError); ok {
			res.Errors = append(res.Errors, ce)
		} else {
			res.Errors = append(res.Errors, NewError(unit.File, unit.Original, 0, err.Error()))
		}
		return res, err
	}
	res.GoCode = goCode
	if len(res.Errors) > 0 {
		return res, res.Errors[0]
	}
	return res, nil
}

type goFileEmitter struct {
	unit           *SourceUnit
	symbols        SymbolLookup
	res            *CompiledFile
	extraRPCFuncs  map[string]bool
	ownRPCFuncs    map[string]*FuncInfo
	ownAdminFuncs  map[string]*FuncInfo
	ownPermissions []lyn.PermissionMeta
	needContext    bool
	needJSON       bool
	needLyn        bool
	// packages of components that markup names without their package: import path -> name in this file
	tagImports map[string]string
}

// componentPackages is implemented by symbol tables that can say which packages have a component of a name.
type componentPackages interface {
	ComponentPackages(unit *SourceUnit, name string) []string
}

// qualifier is the name by which this file reaches the package at path: its own import of it, or one the compiler adds.
func (e *goFileEmitter) qualifier(path string) string {
	for _, imp := range e.unit.AST.Imports {
		if strings.Trim(imp.Path.Value, `"`) != path {
			continue
		}
		if imp.Name == nil {
			return path[strings.LastIndex(path, "/")+1:]
		}
		if imp.Name.Name == "." {
			return ""
		}
		if imp.Name.Name != "_" {
			return imp.Name.Name
		}
	}
	if q, ok := e.tagImports[path]; ok {
		return q
	}
	if e.tagImports == nil {
		e.tagImports = map[string]string{}
	}
	q := fmt.Sprintf("lyntag%d_%s", len(e.tagImports), path[strings.LastIndex(path, "/")+1:])
	q = strings.Map(func(r rune) rune {
		if r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) {
			return r
		}
		return '_'
	}, q)
	e.tagImports[path] = q
	return q
}

type compEmitState struct {
	comp            *ComponentInfo
	client          *ClientCompileContext
	bindings        *IslandBindings
	nextElID        int
	nextTextSlot    int
	nextBlkSlot     int
	nextHandler     int
	elIDs           map[*JsxElementNode]int
	isIsland        bool
	inReactiveBlock bool
	staticLoopVars  map[string]bool
	rawText         bool // emitting the children of a <style> or <script> element
	// conditional: emitting markup only some renders make (in an expression, or kept in a local of an inner block)
	conditional bool
	elHoists    map[int]*hoist // of elements whose bindings are conditional
}

// bindingCount is the number of browser bindings allocated so far for the component.
func (st *compEmitState) bindingCount() int {
	return st.nextElID + st.nextTextSlot + st.nextBlkSlot + st.nextHandler
}

// isRawTextTag reports whether an element's text content is raw text in HTML (not entity-decoded).
func isRawTextTag(tag string) bool {
	return strings.EqualFold(tag, "style") || strings.EqualFold(tag, "script")
}

func (e *goFileEmitter) emit() (string, error) {
	goSrc := e.unit.Extracted.GoSource
	fset := e.unit.Fset

	// Map Component FuncDecls by start offset so we replace them cleanly in order.
	compByDecl := make(map[*ast.FuncDecl]*ComponentInfo, len(e.unit.Components))
	for _, c := range e.unit.Components {
		compByDecl[c.FuncDecl] = c
	}

	// Build body declarations (everything after package & import decls)
	var declsBuf strings.Builder
	for _, decl := range e.unit.AST.Decls {
		// Skip import declarations (re-emitted cleanly after pruning unused imports)
		if gd, ok := decl.(*ast.GenDecl); ok && gd.Tok == token.IMPORT {
			continue
		}

		if fd, ok := decl.(*ast.FuncDecl); ok {
			if comp, isComp := compByDecl[fd]; isComp {
				code, err := e.emitComponent(comp)
				if err != nil {
					return "", err
				}
				declsBuf.WriteString(code)
				declsBuf.WriteString("\n\n")
				continue
			}
		}

		// Plain Go declaration (type, const, var, plain/server function), with line markers in front of
		// the declaration and each statement so the generated Go reports `.lyng` lines.
		e.checkPageOnlyCalls(decl)
		declStart := fset.Position(decl.Pos()).Offset
		marks := e.unit.stmtMarkerOffsets(decl, nil)
		marks[declStart] = e.unit.lyngLine(declStart)
		rawDecl := insertLineMarkers(sliceNode(goSrc, fset, decl), declStart, marks)
		// If a plain function happens to contain JSX, expand it as static HTML!
		if strings.Contains(rawDecl, "__lyn_jsx(") {
			st := &compEmitState{
				elIDs: make(map[*JsxElementNode]int),
			}
			expanded, err := substituteJSXPlaceholders(rawDecl, func(id int) (string, error) {
				el := e.unit.Extracted.Trees[id]
				if el == nil {
					return "nil", nil
				}
				return e.emitGoJSX(el, st)
			})
			if err != nil {
				return "", err
			}
			rawDecl = expanded
		}
		// Include doc comments above plain decls
		if fd, ok := decl.(*ast.FuncDecl); ok && fd.Doc != nil {
			declsBuf.WriteString(sliceNode(goSrc, fset, fd.Doc))
			declsBuf.WriteByte('\n')
		}
		declsBuf.WriteString(rawDecl)
		declsBuf.WriteString("\n\n")
	}

	// Register extra cross-file RPC functions and //lyn:service RPC functions defined in this file
	for _, fn := range e.unit.Functions {
		svc := fn.Service
		if svc == "" {
			svc = fn.Directives.Service
		}
		called := e.extraRPCFuncs[fn.FQN] || e.extraRPCFuncs[fn.Name] || e.res.ServerCalls[fn.FQN] != nil
		offered := svc != "" && fn.Directives.Route == ""
		if called || offered {
			e.ownRPCFuncs[fn.FQN] = fn
		}
		if offered {
			e.res.ServerCalls[fn.FQN] = fn
			if !called {
				if e.res.ServiceOnly == nil {
					e.res.ServiceOnly = make(map[string]bool)
				}
				e.res.ServiceOnly[fn.FQN] = true
			}
		}
	}
	// Also include same-file functions called from this file's own handlers
	for fqn, fn := range e.res.ServerCalls {
		if fn.File == e.unit.File {
			e.ownRPCFuncs[fqn] = fn
		}
	}

	// Register admin-only `.lyng` functions (annotated //lyn:admin without //lyn:route and without browser callers)
	for _, fn := range e.unit.Functions {
		if fn.Directives.Admin != nil && !fn.Directives.Admin.Hidden && fn.Directives.Route == "" {
			if _, isPublicRPC := e.ownRPCFuncs[fn.FQN]; !isPublicRPC {
				e.ownAdminFuncs[fn.FQN] = fn
			}
		}
	}

	// Collect compiled //lyn:permission declarations from components & functions for init() registration
	for _, c := range e.unit.Components {
		for _, p := range c.Directives.Permissions {
			cp := p
			cp.SourceFile = c.File
			cp.Component = c.Name
			cp.Kind = "component_attr"
			e.ownPermissions = append(e.ownPermissions, cp)
		}
	}
	for _, fn := range e.unit.Functions {
		for _, p := range fn.Directives.Permissions {
			cp := p
			cp.SourceFile = fn.File
			cp.Component = fn.Name
			cp.Kind = "function_attr"
			e.ownPermissions = append(e.ownPermissions, cp)
		}
	}

	// Emit init() if we have interactive components, server RPCs, admin-only functions, or permissions
	initCode := e.emitInit()
	if initCode != "" {
		declsBuf.WriteString(genLineMarker + "\n")
		declsBuf.WriteString(initCode)
		declsBuf.WriteByte('\n')
	}

	bodyStr := declsBuf.String()

	// Determine required imports (pruning any user import that was only used in browser JS!)
	type impSpec struct {
		alias string
		path  string
	}
	var imports []impSpec
	// The same package may legitimately be imported under several names (`c2 "app/core"` next to
	// `"app/core"`), so deduplicate by (name, path) rather than by path alone.
	seenImps := map[string]bool{}
	impKey := func(alias, impPath string) string {
		if alias == "" {
			alias = impPath[strings.LastIndex(impPath, "/")+1:]
		}
		return alias + "|" + impPath
	}
	addImp := func(alias, impPath string) {
		k := impKey(alias, impPath)
		if seenImps[k] {
			return
		}
		seenImps[k] = true
		imports = append(imports, impSpec{alias: alias, path: impPath})
	}

	if e.needContext || strings.Contains(bodyStr, "context.") {
		addImp("", "context")
	}
	if e.needJSON || strings.Contains(bodyStr, "json.") {
		addImp("", "encoding/json")
	}
	if e.needLyn || strings.Contains(bodyStr, "lyn.") {
		addImp("", "github.com/lynjsx/lyn-go/lyn")
	}

	for _, imp := range e.unit.AST.Imports {
		impPath := strings.Trim(imp.Path.Value, `"`)
		if imp.Name == nil && seenImps[impKey("", impPath)] {
			continue
		}
		alias := ""
		identName := impPath[strings.LastIndex(impPath, "/")+1:]
		if imp.Name != nil {
			alias = imp.Name.Name
			if alias == "_" || alias == "." {
				addImp(alias, impPath)
				continue
			}
			identName = alias
		}
		if bodyReferencesIdent(bodyStr, identName) {
			addImp(alias, impPath)
		}
	}

	for path, q := range e.tagImports {
		addImp(q, path)
	}

	sort.SliceStable(imports, func(i, j int) bool {
		if imports[i].path != imports[j].path {
			return imports[i].path < imports[j].path
		}
		return imports[i].alias < imports[j].alias
	})

	var full strings.Builder
	full.WriteString(fmt.Sprintf("// Code generated by lyn from %s; DO NOT EDIT.\n\n", e.unit.File))
	full.WriteString("package " + e.unit.Package + "\n\n")
	if len(imports) > 0 {
		full.WriteString("import (\n")
		for _, imp := range imports {
			if imp.alias != "" {
				full.WriteString(fmt.Sprintf("\t%s %q\n", imp.alias, imp.path))
			} else {
				full.WriteString(fmt.Sprintf("\t%q\n", imp.path))
			}
		}
		full.WriteString(")\n\n")
	}
	full.WriteString(bodyStr)

	formatted, err := format.Source([]byte(full.String()))
	if err != nil {
		// Return unformatted source alongside error details for easy debugging
		raw := stripLineMarkers(full.String())
		return raw, fmt.Errorf("generated Go code syntax error in %s: %v\n--- GENERATED ---\n%s", e.unit.File, err, raw)
	}
	return applyLineMarkers(string(formatted), filepath.Base(e.unit.File), filepath.Base(e.res.OutputGoFile)), nil
}

func (e *goFileEmitter) emitComponent(comp *ComponentInfo) (string, error) {
	e.needContext = true
	e.needLyn = true

	st := &compEmitState{
		comp: comp,
		client: &ClientCompileContext{
			Unit:            e.unit,
			Comp:            comp,
			Symbols:         e.symbols,
			CapturedLocals:  make(map[string]bool),
			ServerCalls:     make(map[string]*FuncInfo),
			HelperFuncs:     make(map[string]*FuncInfo),
			BrowserComps:    make(map[string]*ComponentInfo),
			EmitSourceMarks: true,
		},
		bindings: &IslandBindings{
			ComponentName: comp.FQN,
			Texts:         make(map[int]string),
			Blocks:        make(map[int]string),
			Handlers:      make(map[int]string),
			Context:       make(map[string]string),
			Helpers:       make(map[string]string),
			BrowserComps:  make(map[string]string),
		},
		elIDs:    make(map[*JsxElementNode]int),
		elHoists: make(map[int]*hoist),
	}
	fl := newFlowCtx(comp)
	st.client.flow = fl
	st.client.findSites()

	for varName, ctxKey := range comp.Contexts {
		st.bindings.Context[varName] = ctxKey
	}
	if len(comp.Lives) > 0 {
		st.bindings.UsesLive = true
	}

	// The component's Go source, and the edits that make the generated body of it (offsets in GoSource)
	goSrc := e.unit.Extracted.GoSource
	fset := e.unit.Fset
	bodyBase := comp.BodyStart + 1
	bodyInner := goSrc[bodyBase : comp.BodyEnd-1]
	var edits []bodyEdit

	// 1. Compile reactive lyn.Live(...) & lyn.LiveChannel(...) declarations
	for _, sv := range comp.States {
		if !sv.IsLive {
			continue
		}
		rep := e.buildLiveGoReplacement(sv, goSrc, fset)
		edits = append(edits, bodyEdit{
			start: sv.StmtStart,
			end:   sv.StmtEnd,
			rep:   rep,
		})
	}

	// The statements the browser runs again when state changes: one memoised derive function (derive.go). What they say
	// about the component's conditions also holds in its markup, so they are compiled first.
	der := st.client.newDeriver()
	der.build()

	// 2. Compile reactive lyn.Call(...) declarations into JS CallBinding specs + SSR RenderState stubs
	for _, cd := range comp.Calls {
		cb, err := e.buildCallBinding(cd, st)
		if err != nil {
			return "", err
		}
		st.bindings.Calls = append(st.bindings.Calls, cb)
		edits = append(edits, bodyEdit{
			start: cd.StmtStart,
			end:   cd.StmtEnd,
			rep:   buildCallGoReplacement(cd),
		})
	}

	// 3. Compile reactive lyn.PageTitle / lyn.PageHead / lyn.PageRedirect effects. Those that only sometimes run are
	// part of the derive function, which keeps their value in a variable.
	for i, eff := range comp.PageEffects {
		if !eff.Plain {
			first := true
			for _, before := range comp.PageEffects[:i] {
				first = first && before.Var != eff.Var
			}
			if first {
				st.bindings.Page = append(st.bindings.Page, PageBinding{Kind: eff.Kind, Fn: deriveVar + "(__s,__p)." + eff.Var})
			}
			continue
		}
		fl.hoist = fl.newHoist(eff.Stmt)
		fnJS, err := st.client.EmitRenderExpr(eff.Expr, e.unit.Extracted.MapOffset(eff.Offset))
		fl.hoist = nil
		if err != nil {
			return "", err
		}
		st.bindings.Page = append(st.bindings.Page, PageBinding{Kind: eff.Kind, Fn: fnJS})
	}

	// Track any top-level static lyn.Map / lyn.MapIndexed callbacks directly in component body (F1-04)
	topStaticLoops := extractStaticMapLoopParamsFromAST(comp.FuncDecl.Body, comp)

	// The block of a component whose root the browser renders, because what it returns depends on state
	rootSlot := -1
	if comp.RootReactive {
		rootSlot = st.nextBlkSlot
		st.nextBlkSlot++
		st.bindings.Blocks[rootSlot] = deriveVar + "(__s,__p).$r()"
	}

	// Compile the markup in the body, so we know whether this component is interactive (an island) and what it reads
	markup := make(map[int]string)
	if _, err := substituteJSXPlaceholders(bodyInner, func(id int) (string, error) {
		el := e.unit.Extracted.Trees[id]
		if el == nil {
			markup[id] = "nil"
			return "", nil
		}
		prev := st.staticLoopVars
		if vars := topStaticLoops[id]; len(vars) > 0 {
			st.staticLoopVars = mergeLoopVars(prev, vars)
		}
		res, err := e.emitPlacedJSX(id, el, st)
		st.staticLoopVars = prev
		markup[id] = res
		return "", err
	}); err != nil {
		return "", err
	}

	// Now that it is known what the markup and the handlers read, the derive function can leave the rest out
	deriveJS, err := der.emit(false)
	if fl.fs.tooBig {
		return "", e.conditionsError(comp)
	}
	if err != nil {
		return "", err
	}
	st.bindings.Derive = deriveJS

	if st.client.HasPagePath() {
		st.bindings.UsesNav = true
	}

	// Determine if component is an interactive island
	st.isIsland = len(comp.States) > 0 ||
		len(st.bindings.Events) > 0 ||
		len(st.bindings.Texts) > 0 ||
		len(st.bindings.Attrs) > 0 ||
		len(st.bindings.Blocks) > 0 ||
		len(st.bindings.Handlers) > 0 ||
		len(st.bindings.Calls) > 0 ||
		len(st.bindings.Page) > 0 ||
		st.bindings.UsesLive ||
		st.bindings.UsesNav

	// Propagate server calls discovered by handlers/markup
	for fqn, fn := range st.client.ServerCalls {
		e.res.ServerCalls[fqn] = fn
	}

	// Compile any browser child components referenced inside reactive blocks into __pe.fn.*
	// (a block may render further components, so iterate until no new ones appear).
	for done := map[string]bool{}; ; {
		progressed := false
		for _, safeName := range sortedKeys(st.client.BrowserComps) {
			if done[safeName] {
				continue
			}
			done[safeName], progressed = true, true
			childComp := st.client.BrowserComps[safeName]
			compDefJS, err := e.emitBrowserComponentDef(childComp, st.client)
			if err != nil {
				return "", browserUseError(err, childComp.Unit, e.unit, childComp.Offset,
					fmt.Sprintf("component %s is re-rendered in the browser by %s", childComp.Name, comp.Name))
			}
			st.bindings.BrowserComps[safeName] = compDefJS
		}
		if !progressed {
			break
		}
	}

	// Compile any Go helper functions referenced by reactive markup or handlers into __pe.fn.* (a helper may call
	// further helpers, so iterate until no new ones appear)
	for progressed := true; progressed; {
		progressed = false
		for _, safeName := range sortedKeys(st.client.HelperFuncs) {
			if _, done := st.bindings.Helpers[safeName]; done {
				continue
			}
			progressed = true
			fn := st.client.HelperFuncs[safeName]
			helperJS, err := st.client.EmitHelperFunc(fn)
			if err != nil {
				return "", browserUseError(err, fn.Unit, e.unit, fn.Offset,
					fmt.Sprintf("function %s is called from browser code of %s, so it must also run in the browser", fn.Name, comp.Name))
			}
			st.bindings.Helpers[safeName] = helperJS
		}
	}

	if st.isIsland {
		prodJS, debugJS := EmitComponentJS(st.bindings, e.unit)
		e.res.ComponentJS[comp.FQN] = prodJS
		e.res.DebugJS[comp.FQN] = debugJS
	}

	edits = append(edits, e.conditionEdits(fl)...)
	edits = append(edits, e.returnEdits(st, rootSlot)...)
	edits = append(edits, e.handlerContextEdits(comp)...)
	expandedBody, err := substituteJSXPlaceholders(applyBodyEdits(bodyInner, bodyBase, edits, e.unit, comp), func(id int) (string, error) {
		return markup[id], nil
	})
	if err != nil {
		return "", err
	}
	expandedBody = fl.expandInline(expandedBody)
	if fl.fs.tooBig {
		return "", e.conditionsError(comp)
	}

	// Rewrite lyn.State / lyn.Context / lyn.Page* / lyn.Query* calls inside the component body
	rewritten := rewriteComponentBody(expandedBody)

	// Build parameter signature and forwarding argument list
	paramsSig := formatParamList(comp.Params)
	argNames := make([]string, len(comp.Params))
	for i, p := range comp.Params {
		argNames[i] = p.Name
	}

	internalParams := "__lyn *lyn.RenderContext"
	if paramsSig != "" {
		internalParams += ", " + paramsSig
	}
	forwardArgs := "lyn.NewRenderContext(context.Background())"
	if len(argNames) > 0 {
		forwardArgs += ", " + strings.Join(argNames, ", ")
	}

	// Both functions report the component's `func` line; the body its own lines; the `}` its line.
	fnMark := srcLineMarker(e.unit.lyngLine(fset.Position(comp.FuncDecl.Pos()).Offset))
	endMark := srcLineMarker(e.unit.lyngLine(fset.Position(comp.FuncDecl.Body.Rbrace).Offset))

	var out strings.Builder
	// Public component wrapper (preserving exact user signature)
	out.WriteString(fmt.Sprintf("%sfunc %s(%s) lyn.Node {\n\t%sreturn %s__lyn(%s)\n}\n\n",
		fnMark, comp.Name, paramsSig, fnMark, comp.Name, forwardArgs))

	// Internal RenderContext-aware implementation
	out.WriteString(fmt.Sprintf("%sfunc %s__lyn(%s) lyn.Node {\n", fnMark, comp.Name, internalParams))
	out.WriteString("\t" + fnMark + "_ = __lyn\n")
	for _, perm := range comp.Directives.Permissions {
		if !perm.Enforce || perm.Key == "" {
			continue
		}
		if perm.Fallback != "" {
			out.WriteString(fmt.Sprintf("\tif !__lyn.IsAllowed(%q) {\n\t\treturn lyn.RawHTML(%q)\n\t}\n", perm.Key, perm.Fallback))
		} else {
			out.WriteString(fmt.Sprintf("\tif !__lyn.IsAllowed(%q) {\n\t\treturn nil\n\t}\n", perm.Key))
		}
	}
	if len(comp.Lives) > 0 {
		out.WriteString("\t" + fnMark + "__lyn.BeginLive()\n")
	}
	if st.isIsland {
		out.WriteString(fmt.Sprintf("\t%s__lyn = __lyn.BeginIsland(%q)\n", fnMark, comp.FQN))
	}
	out.WriteString(rewritten)
	out.WriteString("\n" + endMark + "\n}")

	return out.String(), nil
}

// handlerContextEdits passes the request's context to the server functions a local handler calls without it. Browser code
// leaves ctx out (`save := func() { Save(draft) }` for `func Save(ctx context.Context, d Draft)`), but the handler is also
// compiled as ordinary Go, where the call must be complete.
func (e *goFileEmitter) handlerContextEdits(comp *ComponentInfo) []bodyEdit {
	if e.symbols == nil {
		return nil
	}
	var edits []bodyEdit
	fset := e.unit.Fset
	addContext := func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		var fn *FuncInfo
		switch f := call.Fun.(type) {
		case *ast.Ident:
			if f.Obj == nil || f.Obj.Kind == ast.Fun {
				fn = e.symbols.ResolveFunc(e.unit, "", f.Name)
			}
		case *ast.SelectorExpr:
			if pkg, ok := f.X.(*ast.Ident); ok && pkg.Obj == nil {
				fn = e.symbols.ResolveFunc(e.unit, pkg.Name, f.Sel.Name)
			}
		}
		if fn == nil || len(fn.Params) == 0 || !fn.Params[0].IsContext || len(call.Args) != len(fn.Params)-1 {
			return true
		}
		rep := "lyn.PageContext()"
		if len(call.Args) > 0 {
			rep += ", "
		}
		at := fset.Position(call.Lparen).Offset + 1
		edits = append(edits, bodyEdit{start: at, end: at, rep: rep})
		return true
	}
	for _, stmt := range comp.FuncDecl.Body.List {
		as, ok := stmt.(*ast.AssignStmt)
		if !ok {
			continue
		}
		for i, lhs := range as.Lhs {
			if id, ok := lhs.(*ast.Ident); ok && i < len(as.Rhs) && comp.LocalHandlers[id.Name] != "" {
				if lit, ok := as.Rhs[i].(*ast.FuncLit); ok {
					ast.Inspect(lit.Body, addContext)
				}
			}
		}
	}
	return edits
}

func (e *goFileEmitter) conditionsError(comp *ComponentInfo) error {
	return NewError(e.unit.File, e.unit.Original, comp.Offset,
		fmt.Sprintf("component <%s> has too many conditions that depend on each other to tell which values the browser may get", comp.Name),
		"Move part of it into a component of its own.")
}

func (e *goFileEmitter) emitGoJSX(el *JsxElementNode, st *compEmitState) (string, error) {
	e.needLyn = true

	if el.IsFragment {
		childExprs, err := e.emitGoChildren(el.Children, st)
		if err != nil {
			return "", err
		}
		if len(childExprs) == 0 {
			return "nil", nil
		}
		return fmt.Sprintf("lyn.Fragment(%s)", strings.Join(childExprs, ", ")), nil
	}

	if el.IsComponent {
		return e.emitGoComponentTag(el, st)
	}

	// HTML Element
	var attrsGo []string
	var permAttr *JsxAttributeNode
	needsElID := false
	// A permission that depends on state: the browser renders the whole element
	permBlock := false
	if !st.inReactiveBlock && st.comp != nil && st.client != nil {
		for _, a := range el.Attrs {
			if a.Name == "permission" && a.Kind == JsxAttrExpr && ExprHasReactivity(a.Value, st.comp) {
				permBlock = true
				st.inReactiveBlock = true
				defer func() { st.inReactiveBlock = false }()
			}
		}
	}

	// First scan attributes to see if this element has reactive attrs or inline events
	for _, a := range el.Attrs {
		if a.Name == "permission" {
			permAttr = a
			continue
		}
		if domEv, isEv := isEventAttr(a.Name); isEv {
			if a.Kind != JsxAttrExpr {
				return "", NewError(e.unit.File, e.unit.Original, a.Offset, fmt.Sprintf("%s expects an expression handler", a.Name))
			}
			// Forwarded handler prop? (bare identifier matching a lyn.Handler parameter)
			if st.comp != nil && isHandlerParam(st.comp, a.Value) {
				attrsGo = append(attrsGo, fmt.Sprintf("%s.Attr(%q)", a.Value, domEv))
				continue
			}
			// Inline event handler -> compile to JS & bind via data-pe-e (skipped when inside a reactive block, where blocks.js owns events)
			if st.client != nil && !st.inReactiveBlock {
				if len(st.staticLoopVars) > 0 {
					if captured := findCapturedLoopVar(a.Value, st.staticLoopVars); captured != "" {
						return "", NewError(e.unit.File, e.unit.Original, a.ExprOffset,
							fmt.Sprintf("event handler %s captures loop variable %q inside a static lyn.Map; wrap the list in lyn.State(...) so it renders as a reactive block", a.Name, captured),
							"Wrap the iterated slice in lyn.State(...) so each iteration binds its loop variable in the browser.")
					}
				}
				elID := st.allocElID(el)
				needsElID = true
				fnJS, err := st.bindEl(elID, func() (string, error) { return st.client.EmitHandler(a.Value, a.ExprOffset) })
				if err != nil {
					return "", err
				}
				st.bindings.Events = append(st.bindings.Events, EventBinding{
					El:    elID,
					Event: domEv,
					Fn:    fnJS,
				})
			}
			continue
		}

		// Skip `key` attribute in HTML output (used only for client list diffing)
		if a.Name == "key" {
			continue
		}

		switch a.Kind {
		case JsxAttrBool:
			attrsGo = append(attrsGo, fmt.Sprintf("lyn.Attr{Name: %q, Value: true}", a.Name))
		case JsxAttrString:
			attrsGo = append(attrsGo, fmt.Sprintf("lyn.Attr{Name: %q, Value: %q}", a.Name, a.Value))
		case JsxAttrExpr:
			if isDataUnsafeAttr(a.Name) {
				return "", NewError(e.unit.File, e.unit.Original, a.ExprOffset, dataUnsafeAttrMessage(a.Name),
					"Use an onX={() => ...} handler for events, or a static attribute value.")
			}
			if !st.inReactiveBlock && st.comp != nil && st.client != nil && ExprHasReactivity(a.Value, st.comp) {
				if len(st.staticLoopVars) > 0 {
					if captured := findCapturedLoopVar(a.Value, st.staticLoopVars); captured != "" {
						return "", NewError(e.unit.File, e.unit.Original, a.ExprOffset,
							fmt.Sprintf("reactive attribute %s captures loop variable %q of a lyn.Map evaluated outside the markup", a.Name, captured),
							"Call lyn.Map directly inside the JSX (or wrap the slice in lyn.State(...)) so the browser can re-render each item.")
					}
				}
				elID := st.allocElID(el)
				needsElID = true
				exprJS, err := st.bindEl(elID, func() (string, error) { return st.client.EmitRenderExpr(a.Value, a.ExprOffset) })
				if err != nil {
					return "", err
				}
				st.bindings.Attrs = append(st.bindings.Attrs, AttrBinding{
					El:   elID,
					Attr: a.Name,
					Fn:   exprJS,
				})
			}
			outer := st.conditional
			st.conditional = true
			goVal, err := DesugarGoExpr(a.Value, false, func(id int) (string, error) {
				return e.emitGoJSX(e.unit.Extracted.Trees[id], st)
			})
			st.conditional = outer
			if err != nil {
				return "", NewError(e.unit.File, e.unit.Original, a.ExprOffset, "invalid attribute expression: "+err.Error())
			}
			if err := e.checkGoExpr(goVal, a.Value, a.ExprOffset); err != nil {
				return "", err
			}
			attrsGo = append(attrsGo, fmt.Sprintf("lyn.Attr{Name: %q, Value: %s}", a.Name, e.unit.exprMarker(a.ExprOffset)+goVal))
		}
	}

	if needsElID {
		elID := st.elIDs[el]
		attr := fmt.Sprintf(`lyn.Attr{Name: "data-pe-e", Value: %q}`, strconv.Itoa(elID))
		if h := st.elHoists[elID]; h != nil {
			attr = st.client.flow.show(fmt.Sprintf("e%d", elID), attr, h)
		}
		attrsGo = append([]string{attr}, attrsGo...)
	}

	prevRaw, prevBlk := st.rawText, st.inReactiveBlock
	st.rawText = isRawTextTag(el.Tag)
	if permBlock {
		st.inReactiveBlock = true
	}
	childExprs, err := e.emitGoChildren(el.Children, st)
	st.rawText, st.inReactiveBlock = prevRaw, prevBlk
	if err != nil {
		return "", err
	}

	attrSlice := "nil"
	if len(attrsGo) > 0 {
		attrSlice = "[]lyn.Attr{" + strings.Join(attrsGo, ", ") + "}"
	}
	var elGo string
	if len(childExprs) == 0 {
		elGo = fmt.Sprintf("lyn.Element(%q, %s)", el.Tag, attrSlice)
	} else {
		elGo = fmt.Sprintf("lyn.Element(%q, %s, %s)", el.Tag, attrSlice, strings.Join(childExprs, ", "))
	}
	if permAttr != nil {
		guarded, err := e.wrapWithPermissionGuard(elGo, permAttr, st)
		if err != nil {
			return "", err
		}
		if permBlock {
			st.inReactiveBlock = false
			return st.bindBlock(guarded, func() (string, error) { return st.client.EmitBrowserJSX(el) })
		}
		return guarded, nil
	}
	return elGo, nil
}

func (e *goFileEmitter) emitGoChildren(children []*JsxChildNode, st *compEmitState) ([]string, error) {
	var out []string
	for _, ch := range children {
		switch ch.Kind {
		case JsxChildText:
			if st.rawText {
				// <style>/<script> content is raw text: HTML-escaping would corrupt CSS like `a > b`.
				// lyn.Text children of these elements are written verbatim (with `</style` neutralised).
				out = append(out, fmt.Sprintf("lyn.Text(%q)", ch.Text))
				continue
			}
			out = append(out, fmt.Sprintf("lyn.RawHTML(%q)", lyn.Escape(ch.Text)))
		case JsxChildElement:
			expr, err := e.emitGoJSX(ch.Element, st)
			if err != nil {
				return nil, err
			}
			out = append(out, expr)
		case JsxChildExpr:
			reactive := !st.inReactiveBlock && st.comp != nil && st.client != nil && ExprHasReactivity(ch.Expr, st.comp)
			isBlock := strings.Contains(ch.Expr, "__lyn_jsx(") || strings.Contains(ch.Expr, "lyn.Map(") || strings.Contains(ch.Expr, "lyn.MapIndexed(")
			if !isBlock && st.client != nil && (isNodeExpr(ch.Expr, st.comp) || st.client.ExprIsNode(ch.Expr)) {
				// A lyn.Node-typed expression (component call, Node local/helper) renders as a block, never as text.
				isBlock = true
			}
			if !reactive && !st.inReactiveBlock && st.comp != nil && st.client != nil && e.staticMapNeedsBlock(ch.Expr, st) {
				// A static lyn.Map whose items bind handlers or reactive expressions to the loop
				// variables can't be hydrated element by element: render it as a reactive block so
				// the browser owns each iteration (the iterated value is shipped as a prop).
				reactive = true
				isBlock = true
			}
			if st.staticLoopVars != nil && !st.inReactiveBlock && reactive {
				if captured := findCapturedLoopVar(ch.Expr, st.staticLoopVars); captured != "" {
					return nil, NewError(e.unit.File, e.unit.Original, ch.Offset,
						fmt.Sprintf("reactive expression captures loop variable %q of a lyn.Map evaluated outside the markup", captured),
						"Call lyn.Map directly inside the JSX (or wrap the slice in lyn.State(...)) so the browser can re-render each item.")
				}
			}

			prevInBlk, prevCond := st.inReactiveBlock, st.conditional
			if reactive && isBlock {
				st.inReactiveBlock = true
			}
			st.conditional = true
			var staticLoops map[int][]string
			if !reactive && !st.inReactiveBlock && (strings.Contains(ch.Expr, "lyn.Map(") || strings.Contains(ch.Expr, "lyn.MapIndexed(") || strings.Contains(ch.Expr, "lyn.MapSlice(")) {
				staticLoops = extractStaticMapLoopParams(ch.Expr)
			}
			goExpr, err := DesugarGoExpr(ch.Expr, isBlock, func(id int) (string, error) {
				if vars := staticLoops[id]; len(vars) > 0 {
					prevVars := st.staticLoopVars
					st.staticLoopVars = mergeLoopVars(prevVars, vars)
					res, err := e.emitGoJSX(e.unit.Extracted.Trees[id], st)
					st.staticLoopVars = prevVars
					return res, err
				}
				return e.emitGoJSX(e.unit.Extracted.Trees[id], st)
			})
			st.inReactiveBlock, st.conditional = prevInBlk, prevCond
			if ce, ok := err.(*CompileError); ok {
				return nil, ce
			}
			if err != nil {
				return nil, NewError(e.unit.File, e.unit.Original, ch.Offset, "invalid child expression: "+err.Error())
			}
			if err := e.checkGoExpr(goExpr, ch.Expr, ch.Offset); err != nil {
				return nil, err
			}
			goExpr = e.unit.markUserNodeBodies(goExpr, ch.Expr, ch.Offset)
			goExpr = markNodeFuncBodies(goExpr, e.unit.origLine(ch.Offset))

			if reactive {
				emit := func() (string, error) { return st.client.EmitRenderExpr(ch.Expr, ch.Offset) }
				var bound string
				if isBlock {
					bound, err = st.bindBlock(e.unit.exprMarker(ch.Offset)+e.directComponentCall(ch.Expr, goExpr), emit)
				} else {
					bound, err = st.bindText(e.unit.exprMarker(ch.Offset)+goExpr, emit)
				}
				if err != nil {
					return nil, err
				}
				out = append(out, bound)
			} else {
				// Non-reactive child expression: could be lyn.Node (like `children` or `lyn.Map(...)` or ternary with JSX) or scalar
				if isBlock || isNodeExpr(ch.Expr, st.comp) {
					goExpr = e.directComponentCall(ch.Expr, goExpr)
					out = append(out, e.unit.exprMarker(ch.Offset)+goExpr)
				} else {
					out = append(out, fmt.Sprintf("lyn.Text(%s)", e.unit.exprMarker(ch.Offset)+goExpr))
				}
			}
		}
	}
	return out, nil
}

func (e *goFileEmitter) emitGoComponentTag(el *JsxElementNode, st *compEmitState) (string, error) {
	pkgAlias, name := splitTag(el.Tag)

	// Resolve target ComponentInfo from SymbolLookup or same file
	var target *ComponentInfo
	if e.symbols != nil {
		target = e.symbols.ResolveComponent(e.unit, pkgAlias, name)
	}
	if target == nil && pkgAlias == "" {
		for _, c := range e.unit.Components {
			if c.Name == name {
				target = c
				break
			}
		}
	}
	if target == nil && pkgAlias == "" {
		if cp, ok := e.symbols.(componentPackages); ok {
			if pkgs := cp.ComponentPackages(e.unit, name); len(pkgs) > 1 {
				var tags []string
				for _, p := range pkgs {
					tags = append(tags, fmt.Sprintf("<%s.%s>", p[strings.LastIndex(p, "/")+1:], name))
				}
				return "", NewError(e.unit.File, e.unit.Original, el.StartOffset,
					fmt.Sprintf("<%s> is a component in %d packages: %s", name, len(pkgs), strings.Join(pkgs, ", ")),
					fmt.Sprintf("Say which one: %s.", strings.Join(tags, " or ")))
			}
		}
	}
	// <Badge /> of another package: the call names the package
	qualified := el.Tag
	if target != nil && pkgAlias == "" && target.PkgImport != "" && target.PkgImport != e.unit.PkgImport {
		if q := e.qualifier(target.PkgImport); q != "" {
			qualified = q + "." + name
		}
	}

	// Build prop map from JSX attributes
	var permAttr *JsxAttributeNode
	passed := make(map[string]*JsxAttributeNode, len(el.Attrs))
	for _, a := range el.Attrs {
		if a.Name == "key" {
			continue
		}
		if a.Name == "permission" {
			permAttr = a
			continue
		}
		passed[a.Name] = a
	}

	// Cross-file prop validation (missing required props, unknown props with Levenshtein suggestion, children check)
	if target != nil {
		paramNames := make([]string, 0, len(target.Params))
		paramMap := make(map[string]ParamInfo, len(target.Params))
		for _, p := range target.Params {
			paramNames = append(paramNames, p.Name)
			paramMap[p.Name] = p
		}
		for _, a := range el.Attrs {
			if a.Name == "key" || a.Name == "permission" {
				continue
			}
			if _, ok := paramMap[a.Name]; !ok {
				sug := ""
				if match := lyn.ClosestMatch(a.Name, paramNames); match != "" {
					sug = fmt.Sprintf("Did you mean %q?", match)
				}
				e.res.Errors = append(e.res.Errors, NewError(e.unit.File, e.unit.Original, a.Offset,
					fmt.Sprintf("<%s> has no prop %q.", el.Tag, a.Name), sug))
			}
		}
		if len(el.Children) > 0 && !target.HasChildren {
			e.res.Errors = append(e.res.Errors, NewError(e.unit.File, e.unit.Original, el.StartOffset,
				fmt.Sprintf("<%s> does not accept children (add a `children lyn.Node` parameter).", el.Tag)))
		}
		for _, p := range target.Params {
			if p.Name == "children" && p.IsNode {
				continue
			}
			if _, ok := passed[p.Name]; !ok && !p.IsHandler && !p.Optional {
				e.res.Errors = append(e.res.Errors, NewError(e.unit.File, e.unit.Original, el.StartOffset,
					fmt.Sprintf("<%s> is missing required prop %q.", el.Tag, p.Name)))
			}
		}
	}

	// Check if any prop is reactive -> wrap entire child component call in a reactive block so browser updates it!
	// (inside a block the browser already renders all of it)
	hasReactiveProp := false
	for _, a := range el.Attrs {
		if a.Kind == JsxAttrExpr && !isEventAttrOnly(a.Name) && st.comp != nil && st.client != nil && !st.inReactiveBlock && ExprHasReactivity(a.Value, st.comp) {
			hasReactiveProp = true
			break
		}
	}
	if hasReactiveProp {
		st.inReactiveBlock = true
		defer func() { st.inReactiveBlock = false }()
	}

	// Assemble ordered arguments for Go call
	var callArgs []string
	callee := el.Tag
	if target != nil {
		callee = qualified + "__lyn"
		callArgs = append(callArgs, fmt.Sprintf("__lyn.Child(%q)", target.FQN))
		for _, p := range target.Params {
			if p.Name == "children" && p.IsNode {
				if len(el.Children) == 0 {
					callArgs = append(callArgs, "nil")
				} else {
					before := st.bindingCount()
					cExprs, err := e.emitGoChildren(el.Children, st)
					if err != nil {
						return "", err
					}
					childGo := fmt.Sprintf("lyn.Fragment(%s)", strings.Join(cExprs, ", "))
					if len(cExprs) == 1 {
						childGo = cExprs[0]
					}
					if st.bindingCount() != before {
						// The children carry this island's bindings but render inside the child
						// component's root: mark them as ours so the browser binds them here.
						childGo = fmt.Sprintf(`lyn.Element("div", []lyn.Attr{{Name: "data-pe-own", Value: __lyn.IslandID}, {Name: "style", Value: "display:contents"}}, %s)`, childGo)
					}
					callArgs = append(callArgs, childGo)
				}
				continue
			}
			a, ok := passed[p.Name]
			if !ok {
				if p.IsHandler {
					callArgs = append(callArgs, "lyn.Handler{}")
				} else if p.Optional && !p.IsNode {
					callArgs = append(callArgs, fmt.Sprintf("*new(%s)", p.Type))
				} else {
					callArgs = append(callArgs, "nil")
				}
				continue
			}
			argGo, err := e.emitComponentPropArg(a, p, st)
			if err != nil {
				return "", err
			}
			callArgs = append(callArgs, argGo)
		}
	} else {
		// Unresolved external component: pass attribute values in declaration order
		for _, a := range el.Attrs {
			if a.Name == "key" || a.Name == "permission" {
				continue
			}
			argGo, err := e.emitComponentPropArg(a, ParamInfo{Name: a.Name}, st)
			if err != nil {
				return "", err
			}
			callArgs = append(callArgs, argGo)
		}
		if len(el.Children) > 0 {
			cExprs, err := e.emitGoChildren(el.Children, st)
			if err != nil {
				return "", err
			}
			callArgs = append(callArgs, fmt.Sprintf("lyn.Fragment(%s)", strings.Join(cExprs, ", ")))
		}
	}

	goCall := fmt.Sprintf("%s(%s)", callee, strings.Join(callArgs, ", "))
	if permAttr != nil {
		var err error
		goCall, err = e.wrapWithPermissionGuard(goCall, permAttr, st)
		if err != nil {
			return "", err
		}
	}

	if hasReactiveProp {
		st.inReactiveBlock = false
		return st.bindBlock(goCall, func() (string, error) { return st.client.EmitBrowserJSX(el) })
	}

	return goCall, nil
}

// checkGoExpr reports a Go syntax error in a markup expression (`{total +}`) at the expression in
// the `.lyng` file. Without it the expression is pasted into the generated Go as is, and the error
// only surfaces when gofmt fails on the whole generated file.
func (e *goFileEmitter) checkGoExpr(goExpr, srcExpr string, srcOff int) error {
	_, err := parser.ParseExpr(goExpr)
	if err == nil {
		return nil
	}
	var el scanner.ErrorList
	if !errors.As(err, &el) || len(el) == 0 {
		return nil
	}
	orig := e.unit.Original
	off := srcOff
	for off < len(orig) && strings.IndexByte(" \t\r\n", orig[off]) >= 0 {
		off++
	}
	if goExpr == strings.TrimSpace(srcExpr) && strings.HasPrefix(orig[off:], goExpr) {
		// the generated expression is the source: point at the token
		at := el[0].Pos.Offset
		if at > len(goExpr) {
			at = len(goExpr)
		}
		off += at
	}
	return NewError(e.unit.File, orig, off, "Go syntax error: "+el[0].Msg)
}

func (e *goFileEmitter) emitComponentPropArg(a *JsxAttributeNode, p ParamInfo, st *compEmitState) (string, error) {
	switch a.Kind {
	case JsxAttrBool:
		return "true", nil
	case JsxAttrString:
		return strconv.Quote(a.Value), nil
	case JsxAttrExpr:
		// Inline handler passed as prop (e.g. `<Button onClick={() => count++} />`)
		if p.IsHandler || isEventAttrOnly(a.Name) {
			if st.comp != nil && isHandlerParam(st.comp, a.Value) {
				return a.Value, nil
			}
			if st.client != nil && st.inReactiveBlock {
				// The browser renders the component with its handlers; only the island's own markup binds them here
				return "__lyn.Handler(-1)", nil
			}
			if st.client != nil {
				if len(st.staticLoopVars) > 0 {
					if captured := findCapturedLoopVar(a.Value, st.staticLoopVars); captured != "" {
						return "", NewError(e.unit.File, e.unit.Original, a.ExprOffset,
							fmt.Sprintf("event handler %s captures loop variable %q inside a static lyn.Map; wrap the list in lyn.State(...) so it renders as a reactive block", a.Name, captured),
							"Wrap the iterated slice in lyn.State(...) so each iteration binds its loop variable in the browser.")
					}
				}
				hid := st.nextHandler
				st.nextHandler++
				return st.bind(fmt.Sprintf("h%d", hid), fmt.Sprintf("__lyn.Handler(%d)", hid), func() error {
					fnJS, err := st.client.EmitHandler(a.Value, a.ExprOffset)
					st.bindings.Handlers[hid] = fnJS
					return err
				})
			}
		}
		outer := st.conditional
		st.conditional = true
		defer func() { st.conditional = outer }()
		arg, err := DesugarGoExpr(a.Value, p.IsNode, func(id int) (string, error) {
			return e.emitGoJSX(e.unit.Extracted.Trees[id], st)
		})
		return e.unit.exprMarker(a.ExprOffset) + arg, err
	}
	return "nil", nil
}

func (e *goFileEmitter) emitBrowserComponentDef(comp *ComponentInfo, parent *ClientCompileContext) (string, error) {
	// Produces a lightweight stateless/stateful browser component descriptor for `__pe.c(...)`
	if comp == nil || comp.FuncDecl == nil || comp.FuncDecl.Body == nil {
		return "", fmt.Errorf("its source is not available")
	}
	unit := comp.Unit
	if unit == nil {
		unit = e.unit
	}
	if unit == nil || unit.Extracted == nil {
		return "", fmt.Errorf("its source is not available")
	}
	nameJSON, _ := json.Marshal(comp.FQN)
	body := comp.BodyStmts
	if len(body) == 0 {
		return "", fmt.Errorf("it has no return statement")
	}
	// The browser computes all of it: every local is derived, and with more than one return, what it returns too
	comp = comp.inBrowser()
	var final *ast.ReturnStmt
	if ret, ok := body[len(body)-1].(*ast.ReturnStmt); ok && len(comp.Returns) == 1 {
		final = ret
		comp.BodyStmts, comp.Returns = body[:len(body)-1], nil
		if len(ret.Results) != 1 {
			return "", fmt.Errorf("its body must end with a single `return <markup>`")
		}
	} else if len(comp.Returns) == 0 {
		return "", fmt.Errorf("its body must end with a `return <markup>`")
	}
	ctx := &ClientCompileContext{
		Unit:            unit,
		Comp:            comp,
		Symbols:         e.symbols,
		Mode:            ModeRender,
		CapturedLocals:  make(map[string]bool),
		ServerCalls:     make(map[string]*FuncInfo),
		HelperFuncs:     make(map[string]*FuncInfo),
		BrowserComps:    make(map[string]*ComponentInfo),
		EmitSourceMarks: false,
		browserDef:      true,
	}
	if parent != nil {
		// Share helper / nested component registries with the island that renders this component.
		ctx.HelperFuncs, ctx.BrowserComps = parent.HelperFuncs, parent.BrowserComps
	}
	ctx.flow = newFlowCtx(comp)
	ctx.flow.all = true
	renderJS := deriveVar + "(__s,__p).$r()"
	if final != nil {
		retSrc := sliceNode(unit.Extracted.GoSource, unit.Fset, final.Results[0])
		retOff := unit.Extracted.MapOffset(unit.Fset.Position(final.Results[0].Pos()).Offset)
		var err error
		if renderJS, err = ctx.EmitRenderExpr(retSrc, retOff); err != nil {
			return "", err
		}
	}
	for i := len(comp.Directives.Permissions) - 1; i >= 0; i-- {
		perm := comp.Directives.Permissions[i]
		if !perm.Enforce || perm.Key == "" {
			continue
		}
		keyJSON, _ := json.Marshal(perm.Key)
		fbJS := "null"
		if perm.Fallback != "" {
			fbJSON, _ := json.Marshal(perm.Fallback)
			fbJS = fmt.Sprintf(`__pe.h("span",{"style":"display:contents","html":%s})`, string(fbJSON))
		}
		renderJS = fmt.Sprintf("(__pe.go.is_allowed(%s)?(%s):(%s))", string(keyJSON), renderJS, fbJS)
	}
	var initParts []string
	for _, sv := range comp.States {
		initJS, err := ctx.EmitRenderExpr(sv.InitSrc, sv.Offset)
		if err != nil {
			return "", err
		}
		kb, _ := json.Marshal(sv.Name)
		initParts = append(initParts, fmt.Sprintf("%s:%s", string(kb), initJS))
	}
	der := ctx.newDeriver()
	der.build()
	deriveJS, err := der.emit(final != nil)
	if err != nil {
		return "", err
	}
	if parent != nil {
		for fqn, fn := range ctx.ServerCalls {
			parent.ServerCalls[fqn] = fn
		}
	}
	def := fmt.Sprintf("{name:%s,render:(__s,__p)=>(%s)}", string(nameJSON), renderJS)
	if len(comp.States) > 0 {
		def = fmt.Sprintf("{name:%s,init:(__p)=>({%s}),render:(__s,__p)=>(%s)}", string(nameJSON), strings.Join(initParts, ","), renderJS)
	}
	if deriveJS == "" {
		return def, nil
	}
	return "(()=>{" + deriveDecl(deriveJS) + "return " + def + ";})()", nil
}

// browserUseError wraps an error raised while compiling code that must also run in the browser
// (a helper or child component pulled in by reactive markup) into a CompileError with context.
func browserUseError(err error, defUnit, curUnit *SourceUnit, defOffset int, why string) error {
	if defUnit == nil {
		defUnit = curUnit
	}
	msg := err.Error()
	if ce, ok := err.(*CompileError); ok {
		cp := *ce
		cp.Message = why + ": " + ce.Message
		return &cp
	}
	off := defOffset
	if defUnit.Extracted != nil {
		off = defUnit.Extracted.MapOffset(defOffset)
	}
	return NewError(defUnit.File, defUnit.Original, off, why+": "+msg)
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func (e *goFileEmitter) emitInit() string {
	if len(e.res.ComponentJS) == 0 && len(e.ownRPCFuncs) == 0 && len(e.ownAdminFuncs) == 0 && len(e.ownPermissions) == 0 {
		return ""
	}
	e.needLyn = true
	var b strings.Builder
	b.WriteString("func init() {\n")

	compNames := make([]string, 0, len(e.res.ComponentJS))
	for k := range e.res.ComponentJS {
		compNames = append(compNames, k)
	}
	sort.Strings(compNames)
	for _, name := range compNames {
		b.WriteString(fmt.Sprintf("\tlyn.RegisterComponent(%q, %q, %q)\n",
			name, e.res.ComponentJS[name], e.res.DebugJS[name]))
	}

	rpcNames := make([]string, 0, len(e.ownRPCFuncs))
	for k := range e.ownRPCFuncs {
		rpcNames = append(rpcNames, k)
	}
	sort.Strings(rpcNames)
	for _, fqn := range rpcNames {
		fn := e.ownRPCFuncs[fqn]
		b.WriteString(e.emitServerFuncRegistrationWith(fn, "lyn.RegisterServerFunc"))
	}

	adminNames := make([]string, 0, len(e.ownAdminFuncs))
	for k := range e.ownAdminFuncs {
		adminNames = append(adminNames, k)
	}
	sort.Strings(adminNames)
	for _, fqn := range adminNames {
		fn := e.ownAdminFuncs[fqn]
		b.WriteString(e.emitServerFuncRegistrationWith(fn, "lyn.RegisterAdminFunc"))
	}

	for _, p := range e.ownPermissions {
		b.WriteString(fmt.Sprintf("\tlyn.RegisterPermission(%s)\n", emitPermissionMetaLiteral(p)))
	}

	b.WriteString("}\n")
	return b.String()
}

func (e *goFileEmitter) emitServerFuncRegistration(fn *FuncInfo) string {
	return e.emitServerFuncRegistrationWith(fn, "lyn.RegisterServerFunc")
}

func (e *goFileEmitter) emitServerFuncRegistrationWith(fn *FuncInfo, regCall string) string {
	e.needContext = true
	e.needJSON = true
	e.needLyn = true

	var metaParams []string
	var argNames []string
	var callExprArgs []string
	var decodeLines strings.Builder
	posIdx := 0

	for _, p := range fn.Params {
		if p.IsContext {
			callExprArgs = append(callExprArgs, "ctx")
			continue
		}
		metaParams = append(metaParams, fmt.Sprintf("{Name: %q, Type: %q}", p.Name, p.Type))
		argNames = append(argNames, strconv.Quote(p.Name))
		varName := fmt.Sprintf("arg%d", posIdx)
		if elem, ok := strings.CutPrefix(p.Type, "..."); ok {
			// The browser sends a variadic parameter as one array; omitting it means no values.
			decodeLines.WriteString(fmt.Sprintf("\t\t\tvar %s []%s\n", varName, elem))
			decodeLines.WriteString(fmt.Sprintf("\t\t\tif _, ok := named[%q]; ok || (named == nil && len(pos) > %d) {\n\t\t\t\tif err := lyn.DecodeArg(pos, named, %d, %q, &%s); err != nil { return nil, err }\n\t\t\t}\n",
				p.Name, posIdx, posIdx, p.Name, varName))
			callExprArgs = append(callExprArgs, varName+"...")
			posIdx++
			continue
		}
		decodeLines.WriteString(fmt.Sprintf("\t\t\tvar %s %s\n", varName, p.Type))
		decodeLines.WriteString(fmt.Sprintf("\t\t\tif err := lyn.DecodeArg(pos, named, %d, %q, &%s); err != nil { return nil, err }\n",
			posIdx, p.Name, varName))
		callExprArgs = append(callExprArgs, varName)
		posIdx++
	}

	var invokeStmt string
	call := fmt.Sprintf("%s(%s)", fn.Name, strings.Join(callExprArgs, ", "))
	switch len(fn.ReturnTypes) {
	case 0:
		invokeStmt = fmt.Sprintf("\t\t\t%s\n\t\t\treturn nil, nil\n", call)
	case 1:
		if fn.ReturnTypes[0] == "error" {
			invokeStmt = fmt.Sprintf("\t\t\treturn nil, %s\n", call)
		} else {
			invokeStmt = fmt.Sprintf("\t\t\treturn %s, nil\n", call)
		}
	case 2:
		if fn.ReturnTypes[1] == "error" {
			invokeStmt = fmt.Sprintf("\t\t\treturn %s\n", call)
		} else {
			invokeStmt = fmt.Sprintf("\t\t\tr0, r1 := %s\n\t\t\treturn []any{r0, r1}, nil\n", call)
		}
	default:
		invokeStmt = fmt.Sprintf("\t\t\treturn %s, nil\n", call)
	}

	var extraFields strings.Builder
	svc := fn.Service
	if svc == "" {
		svc = fn.Directives.Service
	}
	if svc != "" {
		extraFields.WriteString(fmt.Sprintf("\t\tService: %q,\n", svc))
	}
	if e.res != nil && e.res.ServiceOnly[fn.FQN] {
		extraFields.WriteString("\t\tServiceOnly: true,\n")
	}
	if fn.Directives.Description != "" {
		extraFields.WriteString(fmt.Sprintf("\t\tDescription: %q,\n", fn.Directives.Description))
	}
	if fn.Directives.Auth != nil {
		extraFields.WriteString(fmt.Sprintf("\t\tAuth: &lyn.AuthMeta{Required: %v, Ability: %q, Redirect: %q},\n",
			fn.Directives.Auth.Required, fn.Directives.Auth.Ability, fn.Directives.Auth.Redirect))
	}
	if len(fn.Directives.Permissions) > 0 {
		extraFields.WriteString(fmt.Sprintf("\t\tPermissions: %s,\n", emitPermissionsSliceLiteral(fn.Directives.Permissions)))
	}
	if fn.Directives.Admin != nil {
		extraFields.WriteString(fmt.Sprintf("\t\tAdmin: %s,\n", emitAdminMetaLiteral(fn.Directives.Admin)))
	}
	if fn.Directives.RateLimit != nil {
		extraFields.WriteString(fmt.Sprintf("\t\tRateLimit: &lyn.RateLimitMeta{Max: %d, DecaySeconds: %d, Key: %q},\n",
			fn.Directives.RateLimit.Max, fn.Directives.RateLimit.DecaySeconds, fn.Directives.RateLimit.Key))
	}
	if len(fn.Directives.Middleware) > 0 {
		mws := make([]string, len(fn.Directives.Middleware))
		for i, m := range fn.Directives.Middleware {
			mws[i] = strconv.Quote(m)
		}
		extraFields.WriteString(fmt.Sprintf("\t\tMiddleware: []string{%s},\n", strings.Join(mws, ", ")))
	}

	checkExact := ""
	if len(argNames) > 0 {
		checkExact = fmt.Sprintf("\t\t\tif err := lyn.CheckExactArgs(pos, named, %s); err != nil { return nil, err }\n", strings.Join(argNames, ", "))
	} else {
		checkExact = "\t\t\tif err := lyn.CheckExactArgs(pos, named); err != nil { return nil, err }\n"
	}

	return fmt.Sprintf("\t%s(%q, lyn.ServerFuncMeta{\n\t\tSourceFile: %q,\n\t\tParams: []lyn.ParamMeta{%s},\n%s\t\tCall: func(ctx context.Context, pos []json.RawMessage, named map[string]json.RawMessage) (any, error) {\n%s%s%s\t\t},\n\t})\n",
		regCall, fn.FQN, fn.File, strings.Join(metaParams, ", "), extraFields.String(), checkExact, decodeLines.String(), invokeStmt)
}

func (st *compEmitState) allocElID(el *JsxElementNode) int {
	if id, ok := st.elIDs[el]; ok {
		return id
	}
	id := st.nextElID
	st.nextElID++
	st.elIDs[el] = id
	return id
}

// pageOnlyCalls read the request of the page being rendered: the compiler gives them that request in a component's
// body. Anywhere else (an endpoint, a server function, a helper) they could only return their default.
var pageOnlyCalls = map[string]string{
	"Query": "lyn.Request(ctx).URL.Query().Get(name)", "QueryInt": "strconv.Atoi(lyn.Request(ctx).URL.Query().Get(name))",
	"QueryBool": "lyn.Request(ctx).URL.Query().Get(name)", "PageCookie": "lyn.Request(ctx).Cookie(name)",
	"PagePath": "lyn.Request(ctx).URL.Path", "PageContext": "the ctx parameter", "PageRequest": "lyn.Request(ctx)",
}

// checkPageOnlyCalls reports a page-only call (lyn.Query, ...) outside a component's body (DC-21), which would
// silently return its default.
func (e *goFileEmitter) checkPageOnlyCalls(decl ast.Decl) {
	fd, ok := decl.(*ast.FuncDecl)
	if !ok || fd.Body == nil {
		return
	}
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		id, ok := sel.X.(*ast.Ident)
		if !ok || id.Obj != nil {
			return true
		}
		if path, imported := e.unit.Imports[id.Name]; imported && path != "github.com/lynjsx/lyn-go/lyn" || !imported && id.Name != "lyn" {
			return true
		}
		use, pageOnly := pageOnlyCalls[sel.Sel.Name]
		if !pageOnly {
			return true
		}
		off := e.unit.Fset.Position(sel.Pos()).Offset
		if e.unit.Extracted != nil {
			off = e.unit.Extracted.MapOffset(off)
		}
		e.res.Errors = append(e.res.Errors, NewError(e.unit.File, e.unit.Original, off,
			fmt.Sprintf("lyn.%s only works in the body of a component (it reads the page's request); %s is not a component, so it would always return the default", sel.Sel.Name, fd.Name.Name),
			"In a //lyn:route GET endpoint, declare the query value as a parameter (`tag string` reads ?tag=); in an endpoint or server function you can also take ctx context.Context and use "+use+"; in a helper, pass the value from the page."))
		return true
	})
}

var (
	reStateAssign    = regexp.MustCompile(`(\b[A-Za-z_]\w*)\s*:=\s*(?:lyn\.State(?:\[[^\]]+\])?|state|useState)\s*\(`)
	reContextAssign  = regexp.MustCompile(`(\b[A-Za-z_]\w*)\s*:=\s*(?:lyn\.Context(?:\[[^\]]+\])?|context)\s*\(`)
	reLynPageContext = regexp.MustCompile(`\b(?:__)?lyn\.PageContext\(\s*\)`)
	reLynPageCall    = regexp.MustCompile(`\blyn\.(PageTitle|PageHead|PageStatus|PageRedirect|PageNotFound|PageURL|PagePath|PageContext|PageRequest|PageCookie|Query|QueryInt|QueryBool)\(`)
)

func rewriteComponentBody(body string) string {
	// 1. Rewrite state declarations: `x := lyn.State(init)` -> `x := lyn.RenderState(__lyn, "x", init)`
	out := reStateAssign.ReplaceAllString(body, `$1 := lyn.RenderState(__lyn, "$1", `)
	// 2. Rewrite context declarations: `x := lyn.Context(key, init)` -> `x := lyn.RenderContextVar(__lyn, "x", key, init)`
	out = reContextAssign.ReplaceAllString(out, `$1 := lyn.RenderContextVar(__lyn, "$1", `)
	// 3. Rewrite lyn.Page*, lyn.Query*, and isAllowed/is_allowed/lyn.IsAllowed calls to __lyn.*
	out = reLynPageCall.ReplaceAllString(out, `__lyn.$1(`)
	return rewritePermCalls(out)
}

func isHandlerParam(comp *ComponentInfo, expr string) bool {
	expr = strings.TrimSpace(expr)
	for _, p := range comp.Params {
		if p.Name == expr && p.IsHandler {
			return true
		}
	}
	return false
}

func isNodeExpr(expr string, comp *ComponentInfo) bool {
	trimmed := strings.TrimSpace(expr)
	if comp != nil {
		for _, p := range comp.Params {
			if p.Name == trimmed && p.IsNode {
				return true
			}
		}
	}
	return strings.HasPrefix(trimmed, "lyn.RawHTML(") ||
		strings.HasPrefix(trimmed, "lyn.Element(") ||
		strings.HasPrefix(trimmed, "lyn.Fragment(")
}

// isDataUnsafeAttr reports whether name is an attribute that must never be bound to an
// expression: lower-case inline event handlers (onclick, onerror, ...: PascalCase onX are compiled
// handlers) and iframe srcdoc. Data placed there runs as script or HTML (XSS).
func isDataUnsafeAttr(name string) bool {
	if _, isEv := isEventAttr(name); isEv {
		return false
	}
	lower := strings.ToLower(name)
	return strings.HasPrefix(lower, "on") || lower == "srcdoc"
}

func dataUnsafeAttrMessage(name string) string {
	return fmt.Sprintf("attribute %s cannot be bound to an expression: event-handler and srcdoc attributes are never set from data (use an onX={() => ...} handler or a static value)", name)
}

func isEventAttrOnly(name string) bool {
	_, ok := isEventAttr(name)
	return ok
}

func formatParamList(params []ParamInfo) string {
	parts := make([]string, len(params))
	for i, p := range params {
		parts[i] = p.Name + " " + p.Type
	}
	return strings.Join(parts, ", ")
}

func bodyReferencesIdent(body, ident string) bool {
	re := regexp.MustCompile(`\b` + regexp.QuoteMeta(ident) + `\.`)
	// Strip string literals and line comments before checking
	stripped := stripStringsAndComments(body)
	return re.MatchString(stripped)
}

func stripStringsAndComments(src string) string {
	var b strings.Builder
	i := 0
	n := len(src)
	for i < n {
		ch := src[i]
		if ch == '/' && i+1 < n && src[i+1] == '/' {
			for i < n && src[i] != '\n' {
				i++
			}
			continue
		}
		if ch == '"' || ch == '\'' || ch == '`' {
			q := ch
			i++
			for i < n && src[i] != q {
				if q != '`' && src[i] == '\\' && i+1 < n {
					i += 2
					continue
				}
				i++
			}
			i++
			continue
		}
		b.WriteByte(ch)
		i++
	}
	return b.String()
}

func (e *goFileEmitter) buildLiveGoReplacement(sv *StateVar, goSrc string, fset *token.FileSet) string {
	rpcFQN, rpcArgsExpr, resolvedFn, pkgAlias := e.resolveLiveInitRPC(sv, goSrc, fset)

	if sv.LiveChannelSrc != "" {
		renderFn := "lyn.RenderLive"
		if sv.LiveTypeArg != "" {
			renderFn = "lyn.RenderLive[" + sv.LiveTypeArg + "]"
		}
		return fmt.Sprintf("%s := %s(__lyn, %q, []string{%s}, %q, %s, 0, %s)",
			sv.Name, renderFn, sv.Name, sv.LiveChannelSrc, rpcFQN, rpcArgsExpr, sv.InitSrc)
	}

	valType := e.inferLiveValueType(sv, resolvedFn, pkgAlias, goSrc, fset)
	valVar := "__liveVal_" + sv.Name
	trackVar := "__liveTrack_" + sv.Name
	// Reads are attributed through the context handed to the callback, so lyn.PageContext()
	// inside the fetch expression must resolve to that derived context.
	initSrc := reLynPageContext.ReplaceAllString(sv.InitSrc, "__liveCtx")
	return fmt.Sprintf("var %s %s\n\t%s := lyn.TrackLiveReads(__lyn.PageContext(), func(__liveCtx context.Context) {\n\t\t_ = __liveCtx\n\t\t%s = %s\n\t})\n\t%s := lyn.RenderLive(__lyn, %q, %s.Channels, %q, %s, %s.Cursor, %s)",
		valVar, valType, trackVar, valVar, initSrc, sv.Name, sv.Name, trackVar, rpcFQN, rpcArgsExpr, trackVar, valVar)
}

func (e *goFileEmitter) resolveLiveInitRPC(sv *StateVar, goSrc string, fset *token.FileSet) (rpcFQN, rpcArgsExpr string, resolvedFn *FuncInfo, pkgAlias string) {
	rpcArgsExpr = "nil"
	call, ok := sv.LiveInitNode.(*ast.CallExpr)
	if !ok {
		return "", rpcArgsExpr, nil, ""
	}
	var fnName string
	switch fn := call.Fun.(type) {
	case *ast.Ident:
		fnName = fn.Name
	case *ast.SelectorExpr:
		if pkg, ok := fn.X.(*ast.Ident); ok {
			pkgAlias = pkg.Name
			fnName = fn.Sel.Name
		}
	}
	if fnName == "" {
		return "", rpcArgsExpr, nil, ""
	}
	if e.symbols != nil {
		resolvedFn = e.symbols.ResolveFunc(e.unit, pkgAlias, fnName)
	}
	if resolvedFn == nil && pkgAlias == "" {
		for _, fn := range e.unit.Functions {
			if fn.Name == fnName {
				resolvedFn = fn
				break
			}
		}
	}
	if resolvedFn == nil {
		return "", rpcArgsExpr, nil, pkgAlias
	}
	// Auto-register server function as RPC so live.js can refresh via /_lyn/rpc. An unexported function is never
	// a server function (see IsServerFunc): the browser could not refresh the value
	if !IsServerFunc(resolvedFn) {
		e.res.Errors = append(e.res.Errors, NewError(e.unit.File, e.unit.Original, sv.Offset,
			fmt.Sprintf("%s refreshes its value by calling %s() from the browser, but %s() is unexported, so it is not a server function", sv.Name, resolvedFn.Name, resolvedFn.Name),
			"Export it ("+strings.ToUpper(resolvedFn.Name[:1])+resolvedFn.Name[1:]+"): anyone can call a server function over HTTP, so add //lyn:auth or //lyn:permission if it needs a signed-in user."))
		return "", rpcArgsExpr, nil, pkgAlias
	}
	e.res.ServerCalls[resolvedFn.FQN] = resolvedFn
	var args []string
	for i, arg := range call.Args {
		if i < len(resolvedFn.Params) && resolvedFn.Params[i].IsContext {
			continue
		}
		args = append(args, sliceNode(goSrc, fset, arg))
	}
	if len(args) > 0 {
		rpcArgsExpr = "[]any{" + strings.Join(args, ", ") + "}"
	}
	return resolvedFn.FQN, rpcArgsExpr, resolvedFn, pkgAlias
}

func (e *goFileEmitter) inferLiveValueType(sv *StateVar, resolvedFn *FuncInfo, pkgAlias, goSrc string, fset *token.FileSet) string {
	if sv.LiveTypeArg != "" {
		return sv.LiveTypeArg
	}
	if resolvedFn != nil && len(resolvedFn.ReturnTypes) == 1 {
		retType := resolvedFn.ReturnTypes[0]
		if pkgAlias != "" && resolvedFn.PkgImport != e.unit.PkgImport {
			return qualifyTypeWithPkg(retType, pkgAlias)
		}
		return retType
	}
	if call, ok := sv.LiveInitNode.(*ast.CallExpr); ok {
		if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "make" && len(call.Args) >= 1 {
			return sliceNode(goSrc, fset, call.Args[0])
		}
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
			if pkg, ok := sel.X.(*ast.Ident); ok {
				if pst, ok := e.symbols.(*ProjectSymbolTable); ok {
					if fn := pst.ResolvePlainGoFunc(e.unit, pkg.Name, sel.Sel.Name); fn != nil && len(fn.ReturnTypes) == 1 {
						return qualifyTypeWithPkg(fn.ReturnTypes[0], pkg.Name)
					}
				}
			}
		}
	}
	switch expr := sv.LiveInitNode.(type) {
	case *ast.CompositeLit:
		if expr.Type != nil {
			return sliceNode(goSrc, fset, expr.Type)
		}
	case *ast.BasicLit:
		switch expr.Kind {
		case token.INT:
			return "int"
		case token.FLOAT:
			return "float64"
		case token.STRING:
			return "string"
		}
	case *ast.Ident:
		if expr.Name == "true" || expr.Name == "false" {
			return "bool"
		}
	}
	return "any"
}

func qualifyTypeWithPkg(typeStr, pkgAlias string) string {
	expr, err := parser.ParseExpr(typeStr)
	if err != nil {
		return typeStr
	}
	var walk func(ast.Expr) string
	walk = func(n ast.Expr) string {
		switch t := n.(type) {
		case *ast.StarExpr:
			return "*" + walk(t.X)
		case *ast.ArrayType:
			if t.Len == nil {
				return "[]" + walk(t.Elt)
			}
			if id, ok := t.Len.(*ast.Ident); ok {
				return "[" + walk(id) + "]" + walk(t.Elt)
			}
			return "[" + types.ExprString(t.Len) + "]" + walk(t.Elt)
		case *ast.MapType:
			return "map[" + walk(t.Key) + "]" + walk(t.Value)
		case *ast.SelectorExpr:
			return types.ExprString(t)
		case *ast.Ident:
			if isPredeclaredGoType(t.Name) {
				return t.Name
			}
			return pkgAlias + "." + t.Name
		case *ast.IndexExpr:
			return walk(t.X) + "[" + walk(t.Index) + "]"
		case *ast.IndexListExpr:
			args := make([]string, len(t.Indices))
			for i, a := range t.Indices {
				args[i] = walk(a)
			}
			return walk(t.X) + "[" + strings.Join(args, ", ") + "]"
		case *ast.ParenExpr:
			return "(" + walk(t.X) + ")"
		default:
			return types.ExprString(n)
		}
	}
	return walk(expr)
}

func exprStringFallback(e ast.Expr) string {
	if bl, ok := e.(*ast.BasicLit); ok {
		return bl.Value
	}
	return ""
}

func isPredeclaredGoType(name string) bool {
	switch name {
	case "any", "bool", "byte", "comparable", "complex64", "complex128", "error",
		"float32", "float64", "int", "int8", "int16", "int32", "int64",
		"rune", "string", "uint", "uint8", "uint16", "uint32", "uint64", "uintptr":
		return true
	}
	return false
}

func (e *goFileEmitter) buildCallBinding(cd *CallDecl, st *compEmitState) (CallBinding, error) {
	vars := make(map[string]string, 5)
	for _, slot := range []string{"data", "status", "error", "loading", "progress"} {
		if v := cd.Vars[slot]; v != "" {
			vars[slot] = v
		}
	}
	cb := CallBinding{Vars: vars}

	var defaultLazy string
	if cd.IsCallback {
		fnJS, err := st.client.EmitCallCallback(cd.TargetSrc, cd.TargetOffset)
		if err != nil {
			return cb, err
		}
		cb.Fn = fnJS
		if cd.ParamCount > 0 {
			defaultLazy = "true"
		} else {
			defaultLazy = "false"
		}
	} else {
		urlJS, err := st.client.EmitRenderExpr(cd.TargetSrc, cd.TargetOffset)
		if err != nil {
			return cb, err
		}
		cb.URL = urlJS
		if cd.MethodSrc != "" {
			mJS, err := st.client.EmitRenderExpr(cd.MethodSrc, cd.MethodOffset)
			if err != nil {
				return cb, err
			}
			cb.Method = mJS
		}
		if cd.BodySrc != "" {
			bJS, err := st.client.EmitRenderExpr(cd.BodySrc, cd.BodyOffset)
			if err != nil {
				return cb, err
			}
			cb.Body = bJS
		}
		if cd.HeadersSrc != "" {
			hJS, err := st.client.EmitRenderExpr(cd.HeadersSrc, cd.HeadersOffset)
			if err != nil {
				return cb, err
			}
			cb.Headers = hJS
		}
		if cd.CredentialsSrc != "" {
			cJS, err := st.client.EmitRenderExpr(cd.CredentialsSrc, cd.CredentialsOff)
			if err != nil {
				return cb, err
			}
			cb.Credentials = cJS
		}

		if cd.MethodSrc == "" {
			defaultLazy = "false"
		} else if unq, err := strconv.Unquote(strings.TrimSpace(cd.MethodSrc)); err == nil {
			up := strings.ToUpper(unq)
			if up == "GET" || up == "HEAD" {
				defaultLazy = "false"
			} else {
				defaultLazy = "true"
			}
		} else {
			defaultLazy = fmt.Sprintf(`(__s,__p)=>(!["GET","HEAD"].includes(__pe.go.strval(%s).toUpperCase()))`, cb.Method)
		}
	}

	if cd.LazySrc != "" {
		lJS, err := st.client.EmitRenderExpr(cd.LazySrc, cd.LazyOffset)
		if err != nil {
			return cb, err
		}
		if lJS == "true" || lJS == "false" {
			cb.Lazy = lJS
		} else {
			cb.Lazy = fmt.Sprintf("(__s,__p)=>(%s)", lJS)
		}
	} else {
		cb.Lazy = defaultLazy
	}

	return cb, nil
}

func buildCallGoReplacement(cd *CallDecl) string {
	var lines []string
	if name := cd.Vars["data"]; name != "" {
		if cd.TypeArg != "" {
			lines = append(lines, fmt.Sprintf("var __callZero%d %s", cd.Index, cd.TypeArg))
			lines = append(lines, fmt.Sprintf("%s := lyn.RenderState(__lyn, %q, __callZero%d)", name, name, cd.Index))
		} else {
			lines = append(lines, fmt.Sprintf("%s := lyn.RenderState[any](__lyn, %q, nil)", name, name))
		}
	}
	if name := cd.Vars["status"]; name != "" {
		lines = append(lines, fmt.Sprintf(`%s := lyn.RenderState(__lyn, %q, "idle")`, name, name))
	}
	if name := cd.Vars["error"]; name != "" {
		lines = append(lines, fmt.Sprintf(`%s := lyn.RenderState(__lyn, %q, "")`, name, name))
	}
	if name := cd.Vars["loading"]; name != "" {
		lines = append(lines, fmt.Sprintf("%s := lyn.RenderState(__lyn, %q, false)", name, name))
	}
	if name := cd.Vars["run"]; name != "" {
		lines = append(lines, fmt.Sprintf("%s := func(...any) {}", name))
	}
	if name := cd.Vars["progress"]; name != "" {
		lines = append(lines, fmt.Sprintf("%s := lyn.RenderState(__lyn, %q, 0)", name, name))
	}
	return strings.Join(lines, "\n\t")
}

// -----------------------------------------------------------------------------
// F1-04: Static lyn.Map / lyn.MapIndexed loop variable capture detection

func mergeLoopVars(base map[string]bool, extra []string) map[string]bool {
	out := make(map[string]bool, len(base)+len(extra))
	for k, v := range base {
		out[k] = v
	}
	for _, name := range extra {
		if name != "" && name != "_" {
			out[name] = true
		}
	}
	return out
}

func extractStaticMapLoopParams(exprSrc string) map[int][]string {
	node, err := ParseClientExpr(exprSrc, 0)
	if err != nil {
		return nil
	}
	out := make(map[int][]string)
	var walk func(n cNode, enclosing []string)
	walk = func(n cNode, enclosing []string) {
		if n == nil {
			return
		}
		switch x := n.(type) {
		case *cJSXRef:
			if len(enclosing) > 0 {
				cp := make([]string, len(enclosing))
				copy(cp, enclosing)
				out[x.ID] = cp
			}
			return
		case *cCall:
			if mem, ok := x.Callee.(*cMember); ok {
				if pkg, ok := mem.Obj.(*cIdent); ok && pkg.Name == "lyn" &&
					(mem.Prop == "Map" || mem.Prop == "MapIndexed" || mem.Prop == "MapSlice") && len(x.Args) == 2 {
					walk(x.Args[0], enclosing)
					if fn, ok := x.Args[1].(*cFunc); ok {
						nextEnc := append(append([]string(nil), enclosing...), fn.Params...)
						for _, ch := range cNodeChildren(fn) {
							walk(ch, nextEnc)
						}
						return
					}
				}
			}
		}
		for _, ch := range cNodeChildren(n) {
			walk(ch, enclosing)
		}
	}
	walk(node, nil)
	return out
}

func extractStaticMapLoopParamsFromAST(body *ast.BlockStmt, comp *ComponentInfo) map[int][]string {
	if body == nil {
		return nil
	}
	out := make(map[int][]string)
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) != 2 {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		pkg, ok := sel.X.(*ast.Ident)
		if !ok || pkg.Name != "lyn" || (sel.Sel.Name != "Map" && sel.Sel.Name != "MapIndexed" && sel.Sel.Name != "MapSlice") {
			return true
		}
		if comp != nil && exprReadsReactive(call.Args[0], comp) {
			return false
		}
		fl, ok := call.Args[1].(*ast.FuncLit)
		if !ok || fl.Type.Params == nil {
			return true
		}
		var params []string
		for _, f := range fl.Type.Params.List {
			for _, id := range f.Names {
				if id.Name != "_" {
					params = append(params, id.Name)
				}
			}
		}
		if len(params) == 0 {
			return true
		}
		ast.Inspect(fl.Body, func(inner ast.Node) bool {
			jc, ok := inner.(*ast.CallExpr)
			if !ok || len(jc.Args) != 1 {
				return true
			}
			if id, ok := jc.Fun.(*ast.Ident); ok && id.Name == "__lyn_jsx" {
				if lit, ok := jc.Args[0].(*ast.BasicLit); ok {
					if jid, err := strconv.Atoi(lit.Value); err == nil {
						out[jid] = append(out[jid], params...)
					}
				}
			}
			return true
		})
		return true
	})
	return out
}

func findCapturedLoopVar(exprSrc string, loopVars map[string]bool) string {
	node, err := ParseClientExpr(exprSrc, 0)
	if err != nil {
		return ""
	}
	copyShadow := func(src map[string]bool, add ...string) map[string]bool {
		m := make(map[string]bool, len(src)+len(add))
		for k, v := range src {
			m[k] = v
		}
		for _, a := range add {
			if a != "" && a != "_" {
				m[a] = true
			}
		}
		return m
	}
	var walk func(n cNode, shadowed map[string]bool) string
	walk = func(n cNode, shadowed map[string]bool) string {
		if n == nil {
			return ""
		}
		switch x := n.(type) {
		case *cIdent:
			if !shadowed[x.Name] && loopVars[x.Name] {
				return x.Name
			}
			return ""
		case *cAssign:
			if x.Op == ":=" {
				if v := walk(x.Value, shadowed); v != "" {
					return v
				}
				if id, ok := x.Target.(*cIdent); ok {
					shadowed[id.Name] = true
				}
				return ""
			}
		case *cVarDecl:
			for _, v := range x.Values {
				if r := walk(v, shadowed); r != "" {
					return r
				}
			}
			for _, name := range x.Names {
				shadowed[name] = true
			}
			return ""
		case *cMultiAssign:
			for _, v := range x.Values {
				if r := walk(v, shadowed); r != "" {
					return r
				}
			}
			if x.Op == ":=" {
				for _, t := range x.Targets {
					if id, ok := t.(*cIdent); ok {
						shadowed[id.Name] = true
					}
				}
				return ""
			}
		case *cFunc:
			next := copyShadow(shadowed, x.Params...)
			for _, ch := range cNodeChildren(x) {
				if v := walk(ch, next); v != "" {
					return v
				}
			}
			return ""
		case *cForRange:
			if v := walk(x.Iter, shadowed); v != "" {
				return v
			}
			sc := copyShadow(shadowed, x.Key, x.Val)
			for _, s := range x.Body {
				if v := walk(s, sc); v != "" {
					return v
				}
			}
			return ""
		}
		for _, ch := range cNodeChildren(n) {
			if v := walk(ch, shadowed); v != "" {
				return v
			}
		}
		return ""
	}
	return walk(node, map[string]bool{})
}

// directComponentCall rewrites a child expression that is exactly a call of a .lyng component
// (`Badge(n)`, `ui.Badge(n)`) to the internal `Name__lyn(__lyn.Child(fqn), ...)` form so the
// child renders inside the current request's RenderContext (islands, scripts, context values)
// instead of a detached one created by the public wrapper.
func (e *goFileEmitter) directComponentCall(exprSrc, goExpr string) string {
	expr, err := parser.ParseExpr(strings.TrimSpace(exprSrc))
	if err != nil {
		return goExpr
	}
	call, ok := expr.(*ast.CallExpr)
	if !ok || call.Ellipsis.IsValid() {
		return goExpr
	}
	pkgAlias, name, callee := "", "", ""
	switch f := call.Fun.(type) {
	case *ast.Ident:
		name, callee = f.Name, f.Name
	case *ast.SelectorExpr:
		x, ok := f.X.(*ast.Ident)
		if !ok {
			return goExpr
		}
		pkgAlias, name, callee = x.Name, f.Sel.Name, x.Name+"."+f.Sel.Name
	default:
		return goExpr
	}
	var target *ComponentInfo
	if e.symbols != nil {
		target = e.symbols.ResolveComponent(e.unit, pkgAlias, name)
	}
	if target == nil && pkgAlias == "" {
		for _, c := range e.unit.Components {
			if c.Name == name {
				target = c
				break
			}
		}
	}
	trimmed := strings.TrimSpace(goExpr)
	if target == nil || !strings.HasPrefix(trimmed, callee+"(") {
		return goExpr
	}
	rest := strings.TrimSpace(trimmed[len(callee)+1:])
	sep := ", "
	if strings.HasPrefix(rest, ")") {
		sep = ""
	}
	return fmt.Sprintf("%s__lyn(__lyn.Child(%q)%s%s", callee, target.FQN, sep, rest)
}

// staticMapNeedsBlock reports whether a non-reactive child expression contains a lyn.Map /
// lyn.MapIndexed / lyn.MapSlice callback whose markup binds an event handler or a reactive
// expression that reads the loop variables (which only exist on the server).
func (e *goFileEmitter) staticMapNeedsBlock(exprSrc string, st *compEmitState) bool {
	if !strings.Contains(exprSrc, "lyn.Map") {
		return false
	}
	loops := extractStaticMapLoopParams(exprSrc)
	for id, vars := range loops {
		set := make(map[string]bool, len(vars))
		for _, v := range vars {
			set[v] = true
		}
		if e.jsxCapturesLoopVar(e.unit.Extracted.Trees[id], set, st, 0) {
			return true
		}
	}
	return false
}

func (e *goFileEmitter) jsxCapturesLoopVar(el *JsxElementNode, vars map[string]bool, st *compEmitState, depth int) bool {
	if el == nil || depth > 64 {
		return false
	}
	nested := func(src string) bool {
		inner := extractStaticMapLoopParams(src)
		for _, m := range jsxRefPattern.FindAllStringSubmatch(src, -1) {
			id, _ := strconv.Atoi(m[1])
			set := vars
			if extra := inner[id]; len(extra) > 0 {
				set = make(map[string]bool, len(vars)+len(extra))
				for k := range vars {
					set[k] = true
				}
				for _, v := range extra {
					set[v] = true
				}
			}
			if e.jsxCapturesLoopVar(e.unit.Extracted.Trees[id], set, st, depth+1) {
				return true
			}
		}
		return false
	}
	for _, a := range el.Attrs {
		if a.Kind != JsxAttrExpr {
			continue
		}
		_, isEv := isEventAttr(a.Name)
		if (isEv || ExprHasReactivity(a.Value, st.comp)) && !isHandlerParam(st.comp, a.Value) && findCapturedLoopVar(a.Value, vars) != "" {
			return true
		}
		if nested(a.Value) {
			return true
		}
	}
	for _, ch := range el.Children {
		switch ch.Kind {
		case JsxChildElement:
			if e.jsxCapturesLoopVar(ch.Element, vars, st, depth+1) {
				return true
			}
		case JsxChildExpr:
			if ExprHasReactivity(ch.Expr, st.comp) && findCapturedLoopVar(ch.Expr, vars) != "" {
				return true
			}
			if nested(ch.Expr) {
				return true
			}
		}
	}
	return false
}

var jsxRefPattern = regexp.MustCompile(`__lyn_jsx\((\d+)\)`)
