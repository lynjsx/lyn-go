package compiler

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/scanner"
	"go/token"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// ParamInfo describes a parameter of a component or plain/server Go function.
type ParamInfo struct {
	Name           string
	Type           string
	IsContext      bool // true if type is context.Context
	IsNode         bool // true if type is lyn.Node / Node
	IsHandler      bool // true if type is lyn.Handler / Handler
	IsUploadedFile bool // true if type is *lyn.UploadedFile / *UploadedFile
	Optional       bool // listed in the component's `//lyn:optional` directive
}

// optionalPropTypeOK reports whether an optional prop's type can be zero-valued at any call site
// without importing the declaring package's dependencies (predeclared, lyn.*, and composites of them).
func optionalPropTypeOK(t string) bool {
	expr, err := parser.ParseExpr(t)
	if err != nil {
		return false
	}
	ok := true
	ast.Inspect(expr, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.SelectorExpr:
			if id, isID := x.X.(*ast.Ident); !isID || id.Name != "lyn" {
				ok = false
			}
			return false
		case *ast.Ident:
			if !isPredeclaredGoType(x.Name) {
				ok = false
			}
		}
		return ok
	})
	return ok
}

// StateVar describes a reactive state, context, live, or call slot variable declared at top-level of a component.
type StateVar struct {
	Name           string
	ContextKey     string   // non-empty for lyn.Context(key, init)
	IsLive         bool     // true for lyn.Live(...) or lyn.LiveChannel(...)
	LiveChannelSrc string   // non-empty for 2-arg lyn.LiveChannel(ch, init) / live(ch, init)
	LiveTypeArg    string   // optional explicit generic type arg e.g. "[]Order"
	TypeArg        string   // explicit generic type arg of lyn.State[T] / lyn.Context[T]
	TypeHint       string   // canonical type of a lyn.Call slot (data: the call's T; status/error: string; loading: bool)
	LiveInitNode   ast.Expr // AST of live init expression for RPC & return-type inspection
	IsCallSlot     bool     // true for reactive state slots created by lyn.Call(...)
	InitSrc        string
	Offset         int
	StmtStart      int
	StmtEnd        int
	MapValueZeroJS string // "0", `""`, "false", or "" if not a map
}

// CallDecl describes a top-level reactive `lyn.Call(...)` declaration in a component.
type CallDecl struct {
	Index          int
	TypeArg        string            // optional explicit generic type arg T from lyn.Call[T](...)
	Vars           map[string]string // slot ("data"|"status"|"error"|"loading"|"run"|"progress") -> var name
	TargetSrc      string
	TargetOffset   int
	IsCallback     bool
	ParamCount     int
	MethodSrc      string
	MethodOffset   int
	LazySrc        string
	LazyOffset     int
	BodySrc        string
	BodyOffset     int
	HeadersSrc     string
	HeadersOffset  int
	CredentialsSrc string
	CredentialsOff int
	Offset         int
	StmtStart      int
	StmtEnd        int
}

// PageEffect is a lyn.PageTitle, lyn.PageHead, or lyn.PageRedirect call the browser repeats when state changes.
type PageEffect struct {
	Kind   string // "title", "head", "redirect"
	Expr   string // its argument
	Offset int    // of the argument, in GoSource
	Stmt   ast.Stmt
	// Plain says the call always runs: a top-level statement, before any return, that no other call of its kind
	// overrides. The others run in the derive function (derive.go), where the statements around them decide.
	Plain bool
	Var   string // the derive function's variable holding its value ("" when Plain)
}

// flowReturn is a return statement of a component's body.
type flowReturn struct {
	Stmt   *ast.ReturnStmt
	Offset int // in GoSource
	Index  int
	// Reactive: state decides whether it is reached, or what it returns, so the browser renders it.
	Reactive bool
}

// ComponentInfo holds the analyzed structure of a single `.lyn` component function.
type ComponentInfo struct {
	Name            string
	FQN             string
	File            string
	Package         string
	PkgImport       string
	Unit            *SourceUnit
	Offset          int
	DeclStart       int
	DeclEnd         int
	BodyStart       int
	BodyEnd         int
	Params          []ParamInfo
	HasChildren     bool
	Directives      Directives
	States          []*StateVar
	StateMap        map[string]*StateVar
	Contexts        map[string]string // varName -> contextKey
	Lives           map[string]bool   // varName -> true for lyn.Live / lyn.LiveChannel
	Calls           []*CallDecl
	CallTriggers    map[string]int // trigger varName -> index in Calls
	PageEffects     []PageEffect
	Derived         map[string]string // varName -> expr source
	DerivedOrder    []string
	Dependents      map[string]bool
	LocalHandlers   map[string]string     // varName -> func literal source
	LocalHandlerOff map[string]int        // varName -> offset of that literal, for source maps
	LocalFuncs      map[string]*localFunc // the same functions, for the code that calls them while rendering
	pointers        map[string]string     // p -> x for `p := &x`
	Locals          map[string]bool       // non-state local vars & params
	LocalMapZero    map[string]string     // map value zero JS for local/param vars
	LocalDecls      map[string]*LocalDecl
	ReactiveParams  map[string]int  // params reassigned depending on state -> offset (not usable in browser code)
	ReactiveNames   map[string]bool // every name the browser computes from state: Derived and those of inner blocks
	BodyStmts       []ast.Stmt      // the top-level statements of the body, without the lyn.State, lyn.Live and lyn.Call ones
	Returns         []*flowReturn   // the returns of the body (not of its func literals), in source order
	RootReactive    bool            // state decides what it returns: the browser renders its root as one block
	FuncDecl        *ast.FuncDecl
}

// LocalDecl records how a top-level local of a component body is first declared (for static typing).
type LocalDecl struct {
	Src         string // initialiser source ("" for `var x T`)
	Offset      int
	Type        string // explicit Go type source (`var x T`), else ""
	ResultIndex int    // index into a multi-value initialiser (`a, b := f()`)
}

// FuncInfo holds metadata for a non-component (plain or server RPC/endpoint/helper) Go function.
type FuncInfo struct {
	Name        string
	FQN         string
	File        string
	Package     string
	PkgImport   string
	Service     string
	Unit        *SourceUnit
	Offset      int
	Params      []ParamInfo
	ReturnTypes []string // e.g. ["int"], ["int", "error"], ["error"], []
	Directives  Directives
	BodySrc     string
	FuncDecl    *ast.FuncDecl
}

// StructFieldMap maps structName -> GoFieldName -> JSONKeyName.
type StructFieldMap map[string]map[string]string

// SourceUnit is the parsed, analyzed representation of a single `.lyn` file.
type SourceUnit struct {
	File         string
	PkgImport    string
	Package      string
	Original     string
	lineStarts   []int // offsets where lines of Original start (built on first use by origLine)
	Extracted    *ExtractedSource
	Fset         *token.FileSet
	AST          *ast.File
	Imports      map[string]string // local alias -> full import path
	Components   []*ComponentInfo
	Functions    []*FuncInfo
	StructFields StructFieldMap
	Structs      map[string]*StructInfo // canonical struct key -> definition (see types.go)
	Errors       []*CompileError
	// LynDotImport is the offset in Original of `import . ".../lyn"`, or -1 (see dot_import.go)
	LynDotImport int
	// BrowserNames are the bare names that browser code (event handlers, reactive expressions)
	// uses as-is: not a local, state, parameter or browser global, so they must be package-level
	// names, imports or Go builtins. Browser code never reaches the Go compiler, so the language
	// server checks these against the package's Go scope (src/lsp/gocheck.go).
	BrowserNames []BrowserName
}

// BrowserName is one use of a name in browser code, at Offset in Original.
type BrowserName struct {
	Name   string
	Offset int
}

// ParseUnit parses a `.lyn` file into a SourceUnit with JSX extracted, Go AST parsed,
// and all components, functions, directives, and reactivity scopes analyzed.
func ParseUnit(file, pkgImport, src string) (unit *SourceUnit, err error) {
	defer func() {
		if r := recover(); r != nil {
			ce := internalError(file, src, r)
			unit = &SourceUnit{File: file, PkgImport: pkgImport, Original: src, Errors: []*CompileError{ce}}
			err = ce
		}
	}()
	return parseUnit(file, pkgImport, src)
}

func parseUnit(file, pkgImport, src string) (*SourceUnit, error) {
	return parseUnitKeeping(file, pkgImport, src, nil)
}

// parseUnitKeeping parses like ParseUnit; in a file that imports lyn with a dot, the names in keep are the package's
// own, not lyn's.
func parseUnitKeeping(file, pkgImport, src string, keep map[string]bool) (*SourceUnit, error) {
	runPanicHook("parse")
	ext, err := ExtractJSX(file, src)
	if err != nil {
		if ce, ok := err.(*CompileError); ok {
			return &SourceUnit{File: file, PkgImport: pkgImport, Original: src, Errors: []*CompileError{ce}}, ce
		}
		return nil, err
	}
	dotAt := rewriteLynDotImport(file, ext, keep)

	fset := token.NewFileSet()
	astFile, parseErr := parser.ParseFile(fset, file, ext.GoSource, parser.ParseComments)
	if parseErr != nil {
		offset := 0
		msg := parseErr.Error()
		if pos := extractGoParsePos(msg, fset, ext.GoSource); pos >= 0 {
			offset = ext.MapOffset(pos)
		}
		ce := NewError(file, src, offset, "Go syntax error: "+cleanGoParseErr(file, msg))
		return &SourceUnit{File: file, PkgImport: pkgImport, Original: src, Extracted: ext, Errors: []*CompileError{ce}}, ce
	}

	u := &SourceUnit{
		File:         file,
		PkgImport:    pkgImport,
		Package:      astFile.Name.Name,
		Original:     src,
		Extracted:    ext,
		Fset:         fset,
		AST:          astFile,
		Imports:      make(map[string]string),
		StructFields: make(StructFieldMap),
		LynDotImport: dotAt,
	}

	// Collect imports
	for _, imp := range astFile.Imports {
		impPath := strings.Trim(imp.Path.Value, `"`)
		alias := path.Base(impPath)
		if imp.Name != nil && imp.Name.Name != "_" && imp.Name.Name != "." {
			alias = imp.Name.Name
		}
		u.Imports[alias] = impPath
	}

	// Collect struct JSON tags for JS field lookup mapping
	u.StructFields = extractStructFieldsFromAST(astFile)
	u.Structs = extractStructs(astFile, ext.GoSource, fset, u.Imports, pkgImport)

	qualPrefix := u.Package
	if pkgImport != "" {
		qualPrefix = pkgImport
	}

	attached := make(map[*ast.CommentGroup]bool) // doc comments whose directives were read

	// Discover top-level functions & components
	for _, decl := range astFile.Decls {
		fd, ok := decl.(*ast.FuncDecl)
		if !ok || fd.Recv != nil {
			continue
		}
		fqn := qualPrefix + "." + fd.Name.Name
		params := extractParams(fd, fset, ext.GoSource)
		retTypes := extractReturnTypes(fd, fset, ext.GoSource)
		dirs := ParseDirectives(fd.Doc)
		if fd.Doc != nil {
			attached[fd.Doc] = true
			docOffset := ext.MapOffset(fset.Position(fd.Doc.Pos()).Offset)
			for _, p := range dirs.Problems {
				u.Errors = append(u.Errors, NewError(file, src, docOffset, fd.Name.Name+": "+p))
			}
		}
		fnOffset := fset.Position(fd.Pos()).Offset

		if fd.Body == nil {
			// Go accepts body-less declarations (assembly / linkname), but a .lyng file is
			// compiled to plain Go source, so such a function can never link.
			u.Errors = append(u.Errors, NewError(file, src, ext.MapOffset(fnOffset),
				fmt.Sprintf("function %s has no body: functions in .lyng files must have a body", fd.Name.Name)))
			continue
		}

		if isLynNodeReturn(retTypes) {
			for _, opt := range dirs.Optional {
				found := false
				for i := range params {
					if params[i].Name != opt {
						continue
					}
					found = true
					if !params[i].IsNode && !params[i].IsHandler && !optionalPropTypeOK(params[i].Type) {
						u.Errors = append(u.Errors, NewError(file, src, ext.MapOffset(fnOffset),
							fmt.Sprintf("optional prop %q of %s has type %s: optional props must use predeclared or lyn types", opt, fd.Name.Name, params[i].Type)))
					}
					params[i].Optional = true
				}
				if !found {
					u.Errors = append(u.Errors, NewError(file, src, ext.MapOffset(fnOffset),
						fmt.Sprintf("//lyn:optional names %q, which is not a parameter of %s", opt, fd.Name.Name)))
				}
			}
			comp := &ComponentInfo{
				Name:            fd.Name.Name,
				FQN:             fqn,
				File:            file,
				Package:         u.Package,
				PkgImport:       pkgImport,
				Unit:            u,
				Offset:          fnOffset,
				DeclStart:       fset.Position(fd.Pos()).Offset,
				DeclEnd:         fset.Position(fd.End()).Offset,
				Params:          params,
				Directives:      dirs,
				StateMap:        make(map[string]*StateVar),
				Contexts:        make(map[string]string),
				Lives:           make(map[string]bool),
				CallTriggers:    make(map[string]int),
				Derived:         make(map[string]string),
				Dependents:      make(map[string]bool),
				LocalHandlers:   make(map[string]string),
				LocalHandlerOff: make(map[string]int),
				Locals:          make(map[string]bool),
				LocalMapZero:    make(map[string]string),
				LocalDecls:      make(map[string]*LocalDecl),
				FuncDecl:        fd,
			}
			if fd.Body != nil {
				comp.BodyStart = fset.Position(fd.Body.Lbrace).Offset
				comp.BodyEnd = fset.Position(fd.Body.Rbrace).Offset + 1
			}
			for _, p := range params {
				if p.Name == "children" && p.IsNode {
					comp.HasChildren = true
				}
				comp.Locals[p.Name] = true
				if z := inferMapZeroFromType(p.Type); z != "" {
					comp.LocalMapZero[p.Name] = z
				}
			}
			u.analyzeComponent(comp)
			u.Components = append(u.Components, comp)
		} else {
			bodySrc := ""
			if fd.Body != nil {
				s := fset.Position(fd.Body.Lbrace).Offset
				e := fset.Position(fd.Body.Rbrace).Offset + 1
				if s >= 0 && e <= len(ext.GoSource) && s < e {
					bodySrc = ext.GoSource[s:e]
				}
			}
			u.Functions = append(u.Functions, &FuncInfo{
				Name:        fd.Name.Name,
				FQN:         fqn,
				File:        file,
				Package:     u.Package,
				PkgImport:   pkgImport,
				Service:     dirs.Service,
				Unit:        u,
				Offset:      fnOffset,
				Params:      params,
				ReturnTypes: retTypes,
				Directives:  dirs,
				BodySrc:     bodySrc,
				FuncDecl:    fd,
			})
		}
	}

	// A directive anywhere else guards nothing, however much it looks as if it did.
	for _, group := range astFile.Comments {
		if attached[group] {
			continue
		}
		for _, c := range group.List {
			if strayDirective(c) {
				u.Errors = append(u.Errors, NewError(file, src, ext.MapOffset(fset.Position(c.Pos()).Offset),
					fmt.Sprintf("%q has no effect here: a directive must stand directly above the function it is for, with no blank line between", c.Text)))
			}
		}
	}
	u.checkGuardAttributes()

	return u, nil
}

func extractStructFieldsFromAST(astFile *ast.File) StructFieldMap {
	out := make(StructFieldMap)
	for _, decl := range astFile.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok || gd.Tok != token.TYPE {
			continue
		}
		for _, spec := range gd.Specs {
			ts := spec.(*ast.TypeSpec) // the specs of a `type` declaration are always TypeSpecs
			st, ok := ts.Type.(*ast.StructType)
			if !ok || st.Fields == nil {
				continue
			}
			fields := make(map[string]string)
			for _, f := range st.Fields.List {
				jsonName := ""
				if f.Tag != nil {
					jsonName = extractJSONTagName(strings.Trim(f.Tag.Value, "`"))
				}
				for _, name := range f.Names {
					if jsonName != "" && jsonName != "-" {
						fields[name.Name] = jsonName
					} else {
						fields[name.Name] = name.Name
					}
				}
			}
			out[ts.Name.Name] = fields
		}
	}
	return out
}

// analyzeComponent requires comp.FuncDecl.Body: parseUnit rejects body-less functions first.
func (u *SourceUnit) analyzeComponent(comp *ComponentInfo) {
	u.computedStates(comp)
	goSrc := u.Extracted.GoSource
	fset := u.Fset

	paramSet := make(map[string]bool)
	for _, p := range comp.Params {
		paramSet[p.Name] = true
	}

	handledStmts := make(map[ast.Stmt]bool)

	// Pass 1: extract top-level lyn.State, lyn.Context, lyn.Live, lyn.LiveChannel, lyn.Call
	// and check for misplaced calls inside blocks.
	for _, stmt := range comp.FuncDecl.Body.List {
		if assign, ok := stmt.(*ast.AssignStmt); ok && len(assign.Rhs) == 1 {
			if call, ok := assign.Rhs[0].(*ast.CallExpr); ok {
				// Multi-assignment reactive lyn.Call(...)
				if isCall, typeArg := matchCallExpr(call, goSrc, fset); isCall {
					handledStmts[stmt] = true
					u.parseCallDecl(comp, assign, call, typeArg, paramSet)
					continue
				}
				// Single-assignment lyn.State / lyn.Context / lyn.Live / lyn.LiveChannel
				if len(assign.Lhs) == 1 {
					if lhsIdent, ok := assign.Lhs[0].(*ast.Ident); ok {
						kind, ctxKey, typeArg, chExpr, initExpr := matchStateContextOrLiveCall(call, goSrc, fset)
						if kind != "" {
							handledStmts[stmt] = true
							name := lhsIdent.Name
							off := fset.Position(lhsIdent.Pos()).Offset
							if paramSet[name] {
								u.Errors = append(u.Errors, NewError(u.File, goSrc, off,
									fmt.Sprintf("state variable %q collides with component parameter of the same name", name)))
								continue
							}
							if _, dup := comp.StateMap[name]; dup {
								u.Errors = append(u.Errors, NewError(u.File, goSrc, off,
									fmt.Sprintf("duplicate state declaration %q", name)))
								continue
							}
							if _, dup := comp.CallTriggers[name]; dup {
								u.Errors = append(u.Errors, NewError(u.File, goSrc, off,
									fmt.Sprintf("state variable %q collides with call trigger of the same name", name)))
								continue
							}
							initSrc := sliceNode(goSrc, fset, initExpr)
							sv := &StateVar{
								Name:           name,
								ContextKey:     ctxKey,
								IsLive:         kind == "Live" || kind == "LiveChannel",
								LiveChannelSrc: sliceNode(goSrc, fset, chExpr),
								LiveTypeArg:    typeArg,
								TypeArg:        typeArg,
								LiveInitNode:   initExpr,
								InitSrc:        initSrc,
								Offset:         off,
								StmtStart:      fset.Position(assign.Pos()).Offset,
								StmtEnd:        fset.Position(assign.End()).Offset,
								MapValueZeroJS: inferMapZeroFromExpr(initExpr, goSrc, fset),
							}
							comp.States = append(comp.States, sv)
							comp.StateMap[name] = sv
							if ctxKey != "" {
								comp.Contexts[name] = ctxKey
							}
							if sv.IsLive {
								comp.Lives[name] = true
							}
							continue
						}
					}
				}
			}
		}

		// Ensure no nested lyn.State / lyn.Context / lyn.Live / lyn.LiveChannel / lyn.Call inside blocks/closures
		ast.Inspect(stmt, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if isCall, _ := matchCallExpr(call, goSrc, fset); isCall {
				off := fset.Position(call.Pos()).Offset
				u.Errors = append(u.Errors, NewError(u.File, goSrc, off,
					fmt.Sprintf("lyn.Call() must be declared as a multi-assignment at the top level of component <%s>", comp.Name)))
				return true
			}
			if kind, _, _, _, _ := matchStateContextOrLiveCall(call, goSrc, fset); kind != "" {
				off := fset.Position(call.Pos()).Offset
				u.Errors = append(u.Errors, NewError(u.File, goSrc, off,
					fmt.Sprintf("lyn.%s() must be declared as a single assignment at the top level of component <%s>", kind, comp.Name)))
			}
			return true
		})
	}

	// Pass 1b: `rows := lyn.Map(...)` used once as `{rows}` in the markup becomes that inline child (F2-48)
	u.inlineMapLocals(comp, handledStmts)

	// Pass 2: check illegal direct state/trigger mutation outside handlers & record locals/localHandlers
	var bodyStmts []ast.Stmt
	handlerDecls := make(map[*ast.Ident]bool) // the identifiers declaring local handlers
	handlerSets := make(map[*ast.Ident]bool)  // top-level `h = func() {...}` replacements (last one wins, as in Go)
	for _, stmt := range comp.FuncDecl.Body.List {
		if handledStmts[stmt] {
			continue
		}
		bodyStmts = append(bodyStmts, stmt)
		u.checkStateMutations(comp, stmt)
		switch st := stmt.(type) {
		case *ast.AssignStmt:
			for idx, lhs := range st.Lhs {
				id, ok := lhs.(*ast.Ident)
				if !ok || id.Name == "_" || comp.StateMap[id.Name] != nil {
					continue
				}
				if _, isTrig := comp.CallTriggers[id.Name]; isTrig {
					continue
				}
				if len(st.Rhs) == len(st.Lhs) {
					rhs := st.Rhs[idx]
					if fl, ok := rhs.(*ast.FuncLit); ok {
						if _, seen := comp.LocalHandlers[id.Name]; seen && st.Tok == token.ASSIGN {
							handlerSets[id] = true
						} else {
							handlerDecls[id] = true
						}
						comp.LocalHandlers[id.Name] = sliceNode(goSrc, fset, fl)
						comp.LocalHandlerOff[id.Name] = fset.Position(fl.Pos()).Offset
						continue
					}
					if z := inferMapZeroFromExpr(rhs, goSrc, fset); z != "" {
						comp.LocalMapZero[id.Name] = z
					}
					if st.Tok == token.DEFINE && comp.LocalDecls[id.Name] == nil && !paramSet[id.Name] {
						comp.LocalDecls[id.Name] = &LocalDecl{Src: sliceNode(goSrc, fset, rhs), Offset: fset.Position(rhs.Pos()).Offset}
					}
				} else if len(st.Rhs) == 1 && st.Tok == token.DEFINE && comp.LocalDecls[id.Name] == nil && !paramSet[id.Name] {
					comp.LocalDecls[id.Name] = &LocalDecl{Src: sliceNode(goSrc, fset, st.Rhs[0]), Offset: fset.Position(st.Rhs[0].Pos()).Offset, ResultIndex: idx}
				}
				if _, isLH := comp.LocalHandlers[id.Name]; !isLH {
					comp.Locals[id.Name] = true
				}
			}
		case *ast.DeclStmt:
			gd, ok := st.Decl.(*ast.GenDecl)
			if !ok || (gd.Tok != token.VAR && gd.Tok != token.CONST) {
				continue
			}
			for _, spec := range gd.Specs {
				vs := spec.(*ast.ValueSpec) // the specs of a var/const declaration are always ValueSpecs
				for i, n := range vs.Names {
					if n.Name == "_" {
						continue
					}
					comp.Locals[n.Name] = true
					if comp.LocalDecls[n.Name] != nil {
						continue
					}
					d := &LocalDecl{Offset: fset.Position(n.Pos()).Offset, Type: sliceNode(goSrc, fset, vs.Type)}
					if len(vs.Values) == len(vs.Names) {
						d.Src = sliceNode(goSrc, fset, vs.Values[i])
					} else if len(vs.Values) == 1 {
						d.Src = sliceNode(goSrc, fset, vs.Values[0])
						d.ResultIndex = i
					}
					comp.LocalDecls[n.Name] = d
				}
			}
		}
	}

	u.checkLocalHandlerReassign(comp, handlerDecls, handlerSets)
	comp.BodyStmts = bodyStmts
	u.findLocalFuncs(comp, bodyStmts)
	u.classifyReactiveLocals(comp, bodyStmts, paramSet)
	u.checkStatesBeforeReturns(comp)
}

// inlineMapLocals moves `rows := lyn.Map(xs, func(x T) lyn.Node { ... })` (also MapIndexed and
// MapSlice), declared at the top level of a component and used exactly once, as a whole `{rows}`
// child of its markup, into that child. The inline form is the one the browser can hydrate item by
// item (handlers and reactive text bound to the loop variable), so both spellings behave alike.
// It only does so when Go's evaluation order can't tell the difference: nothing after the
// declaration assigns to, takes the address of, or passes on a variable the call reads.
func (u *SourceUnit) inlineMapLocals(comp *ComponentInfo, handled map[ast.Stmt]bool) {
	fset := u.Fset
	body := comp.FuncDecl.Body
	trees := componentTrees(body, u.Extracted.Trees)
	for i, stmt := range body.List {
		as, ok := stmt.(*ast.AssignStmt)
		if !ok || handled[stmt] || as.Tok != token.DEFINE || len(as.Lhs) != 1 || len(as.Rhs) != 1 {
			continue
		}
		id, ok := as.Lhs[0].(*ast.Ident)
		call, isCall := as.Rhs[0].(*ast.CallExpr)
		if !ok || id.Obj == nil || !isCall || !isLynMapCall(call) || identUsedElsewhere(body, id) {
			continue
		}
		child := singleMarkupUse(trees, id.Name)
		if child == nil || mutatedAfter(body.List[i+1:], readsOf(call)) {
			continue
		}
		goSrc := u.Extracted.GoSource
		start, end := fset.Position(stmt.Pos()).Offset, fset.Position(stmt.End()).Offset
		child.Expr = goSrc[fset.Position(call.Pos()).Offset:fset.Position(call.End()).Offset]
		// Blank the declaration (keeping newlines, so offsets and line numbers stay exact).
		blank := []byte(goSrc[start:end])
		for j, c := range blank {
			if c != '\n' {
				blank[j] = ' '
			}
		}
		u.Extracted.GoSource = goSrc[:start] + string(blank) + goSrc[end:]
		handled[stmt] = true
	}
}

// isLynMapCall reports whether call is lyn.Map, lyn.MapIndexed or lyn.MapSlice with a func literal.
func isLynMapCall(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || len(call.Args) != 2 {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok || pkg.Name != "lyn" || (sel.Sel.Name != "Map" && sel.Sel.Name != "MapIndexed" && sel.Sel.Name != "MapSlice") {
		return false
	}
	_, ok = call.Args[1].(*ast.FuncLit)
	return ok
}

// identUsedElsewhere reports whether the variable declared by decl is referenced in Go code.
func identUsedElsewhere(body *ast.BlockStmt, decl *ast.Ident) bool {
	used := false
	ast.Inspect(body, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && id != decl && id.Obj == decl.Obj {
			used = true
		}
		return !used
	})
	return used
}

var jsxPlaceholderRE = regexp.MustCompile(`__lyn_jsx\((\d+)\)`)

// componentTrees returns the JSX trees of a component body: those its Go code places, and the
// trees nested in their expressions.
func componentTrees(body *ast.BlockStmt, all map[int]*JsxElementNode) []*JsxElementNode {
	var out []*JsxElementNode
	seen := make(map[int]bool)
	var add func(src string)
	var walk func(el *JsxElementNode)
	add = func(src string) {
		for _, m := range jsxPlaceholderRE.FindAllStringSubmatch(src, -1) {
			id, _ := strconv.Atoi(m[1])
			if el := all[id]; el != nil && !seen[id] {
				seen[id] = true
				walk(el)
			}
		}
	}
	walk = func(el *JsxElementNode) {
		out = append(out, el)
		for _, a := range el.Attrs {
			if a.Kind == JsxAttrExpr {
				add(a.Value)
			}
		}
		for _, ch := range el.Children {
			switch ch.Kind {
			case JsxChildElement:
				walk(ch.Element)
			case JsxChildExpr:
				add(ch.Expr)
			}
		}
	}
	ast.Inspect(body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			if fn, ok := call.Fun.(*ast.Ident); ok && fn.Name == "__lyn_jsx" && len(call.Args) == 1 {
				if lit, ok := call.Args[0].(*ast.BasicLit); ok {
					add("__lyn_jsx(" + lit.Value + ")")
				}
			}
		}
		return true
	})
	return out
}

// singleMarkupUse returns the child expression `{name}` when it is the only place the markup
// mentions name, else nil.
func singleMarkupUse(trees []*JsxElementNode, name string) *JsxChildNode {
	var found *JsxChildNode
	count := 0
	for _, el := range trees {
		for _, a := range el.Attrs {
			if a.Kind == JsxAttrExpr {
				count += countIdent(a.Value, name)
			}
		}
		for _, ch := range el.Children {
			if ch.Kind != JsxChildExpr {
				continue
			}
			if n := countIdent(ch.Expr, name); n > 0 {
				count += n
				if strings.TrimSpace(ch.Expr) == name {
					found = ch
				}
			}
		}
	}
	if count != 1 {
		return nil
	}
	return found
}

// countIdent counts the identifier tokens equal to name in src (not field selectors like x.name).
func countIdent(src, name string) int {
	var sc scanner.Scanner
	fs := token.NewFileSet()
	sc.Init(fs.AddFile("", -1, len(src)), []byte(src), nil, 0)
	n := 0
	prev := token.ILLEGAL
	for {
		_, tok, lit := sc.Scan()
		if tok == token.EOF {
			return n
		}
		if tok == token.IDENT && lit == name && prev != token.PERIOD {
			n++
		}
		prev = tok
	}
}

// readsOf returns the variables (resolved objects) an expression reads, excluding ones it declares.
func readsOf(e ast.Expr) map[*ast.Object]bool {
	out := make(map[*ast.Object]bool)
	ast.Inspect(e, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && id.Obj != nil && id.Obj.Kind == ast.Var {
			if d, ok := id.Obj.Decl.(ast.Node); !ok || d.Pos() < e.Pos() || d.Pos() >= e.End() {
				out[id.Obj] = true
			}
		}
		return true
	})
	return out
}

// mutatedAfter reports whether stmts (outside func literals, which don't run during render) may
// change one of vars: an assignment, ++/--, &x, a method call on it, or passing it to a function
// other than len/cap.
func mutatedAfter(stmts []ast.Stmt, vars map[*ast.Object]bool) bool {
	hit := func(e ast.Expr) bool {
		for {
			switch x := e.(type) {
			case *ast.Ident:
				return x.Obj != nil && vars[x.Obj]
			case *ast.SelectorExpr:
				e = x.X
			case *ast.IndexExpr:
				e = x.X
			case *ast.StarExpr:
				e = x.X
			case *ast.ParenExpr:
				e = x.X
			default:
				return false
			}
		}
	}
	found := false
	for _, st := range stmts {
		ast.Inspect(st, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.FuncLit:
				return false
			case *ast.AssignStmt:
				for _, l := range x.Lhs {
					found = found || hit(l)
				}
			case *ast.IncDecStmt:
				found = found || hit(x.X)
			case *ast.RangeStmt:
				found = found || (x.Key != nil && hit(x.Key)) || (x.Value != nil && hit(x.Value))
			case *ast.UnaryExpr:
				found = found || (x.Op == token.AND && hit(x.X))
			case *ast.CallExpr:
				if fn, ok := x.Fun.(*ast.Ident); ok && (fn.Name == "len" || fn.Name == "cap") {
					return true
				}
				if sel, ok := x.Fun.(*ast.SelectorExpr); ok {
					found = found || hit(sel.X)
				}
				for _, a := range x.Args {
					found = found || hit(a)
				}
			}
			return !found
		})
		if found {
			return true
		}
	}
	return false
}

// checkLocalHandlerReassign reports assignments to a local handler other than its declaration and
// unconditional top-level replacements. The browser compiles a local handler once, from its func
// literal, so `if cond { h = g }` or `h = g` would otherwise be silently ignored. Identifiers are
// matched by their resolved object, so a shadowing `h := ...` in an inner scope is not reported.
func (u *SourceUnit) checkLocalHandlerReassign(comp *ComponentInfo, decls, sets map[*ast.Ident]bool) {
	objs := make(map[*ast.Object]bool)
	for id := range decls {
		if id.Obj != nil {
			objs[id.Obj] = true
		}
	}
	if len(objs) == 0 {
		return
	}
	goSrc := u.Extracted.GoSource
	ast.Inspect(comp.FuncDecl.Body, func(n ast.Node) bool {
		as, ok := n.(*ast.AssignStmt)
		if !ok {
			return true
		}
		for _, lhs := range as.Lhs {
			id, ok := lhs.(*ast.Ident)
			if !ok || id.Obj == nil || !objs[id.Obj] || decls[id] || sets[id] {
				continue
			}
			u.Errors = append(u.Errors, localHandlerReassignError(u.File, goSrc, u.Fset.Position(id.Pos()).Offset, id.Name))
		}
		return true
	})
}

// localHandlerReassignError explains why a local handler can't be reassigned and how to choose instead.
func localHandlerReassignError(file, src string, offset int, name string) *CompileError {
	return NewError(file, src, offset,
		fmt.Sprintf("local handler %q can't be reassigned: the browser always runs the func literal it was declared with", name),
		fmt.Sprintf("Choose inside one handler instead, e.g. `%s := func() { if cond { other() } else { ... } }`.", name))
}

// computedStates turns `x := lyn.State(init)` into `x := init` when the component body assigns x: such a variable is
// computed, so it is an ordinary local from here on, which the browser recomputes if it depends on state. One that a
// handler changes too is an error: the next state change would overwrite what the handler set.
func (u *SourceUnit) computedStates(comp *ComponentInfo) {
	fset := u.Fset
	body := comp.FuncDecl.Body
	declared := map[string]int{} // a second lyn.State for the same name is reported as a duplicate
	for _, stmt := range body.List {
		if as, ok := stmt.(*ast.AssignStmt); ok && len(as.Lhs) == 1 && len(as.Rhs) == 1 {
			id, isIdent := as.Lhs[0].(*ast.Ident)
			call, isCall := as.Rhs[0].(*ast.CallExpr)
			if !isIdent || !isCall {
				continue
			}
			if kind, _, _, _, _ := matchStateContextOrLiveCall(call, u.Extracted.GoSource, fset); kind != "" {
				declared[id.Name]++
			}
		}
	}
	for _, stmt := range body.List {
		decl, ok := stmt.(*ast.AssignStmt)
		if !ok || decl.Tok != token.DEFINE || len(decl.Lhs) != 1 || len(decl.Rhs) != 1 {
			continue
		}
		id, ok := decl.Lhs[0].(*ast.Ident)
		call, isCall := decl.Rhs[0].(*ast.CallExpr)
		if !ok || !isCall || id.Obj == nil || id.Obj.Decl != decl || declared[id.Name] > 1 {
			continue
		}
		goSrc := u.Extracted.GoSource
		kind, _, _, _, init := matchStateContextOrLiveCall(call, goSrc, fset)
		if kind != "State" {
			continue
		}
		assigned, changed := assignedWhere(body, id)
		if assigned == nil {
			continue
		}
		if changed || u.markupAssigns(body, id.Name) {
			u.Errors = append(u.Errors, NewError(u.File, goSrc, fset.Position(assigned.Pos()).Offset,
				fmt.Sprintf("state variable %q is computed in the component body and also changed in an event handler", id.Name),
				"Change it in one place: compute it in the body, or let handlers change it and compute a second variable from it."))
			continue
		}
		// Blank what surrounds init, keeping every offset. lyn.State[T](init) becomes the conversion (T)(init).
		off := func(p token.Pos) int { return fset.Position(p).Offset }
		out := []byte(goSrc)
		blank := func(from, to int) {
			for i := from; i < to; i++ {
				if out[i] != '\n' {
					out[i] = ' '
				}
			}
		}
		if fn, typed := call.Fun.(*ast.IndexExpr); typed {
			blank(off(call.Pos()), off(fn.Lbrack))
			out[off(fn.Lbrack)], out[off(fn.Rbrack)] = '(', ')'
			call.Fun = &ast.ParenExpr{Lparen: fn.Lbrack, X: fn.Index, Rparen: fn.Rbrack}
		} else {
			blank(off(call.Pos()), off(init.Pos()))
			blank(off(init.End()), off(call.End()))
			decl.Rhs[0] = init
		}
		u.Extracted.GoSource = string(out)
	}
}

// assignedWhere returns the first statement of the body that gives the variable declared by decl a new value, and
// whether a func literal in it changes the variable.
func assignedWhere(body *ast.BlockStmt, decl *ast.Ident) (assigned ast.Stmt, inFunc bool) {
	var walk func(root ast.Node, nested bool)
	walk = func(root ast.Node, nested bool) {
		ast.Inspect(root, func(n ast.Node) bool {
			var targets []ast.Expr
			switch x := n.(type) {
			case *ast.FuncLit:
				if !nested {
					walk(x.Body, true)
					return false
				}
			case *ast.AssignStmt:
				targets = x.Lhs
			case *ast.IncDecStmt:
				targets = []ast.Expr{x.X}
			}
			for _, t := range targets {
				id := rootIdent(t)
				if id == nil || id == decl || id.Obj != decl.Obj {
					continue
				}
				if nested {
					inFunc = true
				} else if t == ast.Expr(id) && assigned == nil {
					assigned = n.(ast.Stmt)
				}
			}
			return true
		})
	}
	walk(body, false)
	return assigned, inFunc
}

// markupAssigns reports whether a handler written in the markup changes name.
func (u *SourceUnit) markupAssigns(body *ast.BlockStmt, name string) bool {
	re := regexp.MustCompile(`(?:^|[^\w.])` + regexp.QuoteMeta(name) + `(?:[.\[][^=;\n]*)?\s*(?:\+\+|--|[-+*/%&|^]?=[^=])`)
	for _, el := range componentTrees(body, u.Extracted.Trees) {
		for _, a := range el.Attrs {
			if a.Kind == JsxAttrExpr && strings.HasPrefix(a.Name, "on") && re.MatchString(a.Value) {
				return true
			}
		}
	}
	return false
}

// checkStateMutations reports state variables or call triggers assigned outside event handlers.
func (u *SourceUnit) checkStateMutations(comp *ComponentInfo, stmt ast.Stmt) {
	goSrc := u.Extracted.GoSource
	fset := u.Fset
	report := func(n ast.Node, msg string) {
		u.Errors = append(u.Errors, NewError(u.File, goSrc, fset.Position(n.Pos()).Offset, msg))
	}
	ast.Inspect(stmt, func(n ast.Node) bool {
		// Don't descend into FuncLit (could be a handler passed later)
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		switch inner := n.(type) {
		case *ast.AssignStmt:
			for _, lhs := range inner.Lhs {
				id, ok := lhs.(*ast.Ident)
				if !ok {
					continue
				}
				if _, isSt := comp.StateMap[id.Name]; isSt {
					report(inner, fmt.Sprintf("state variable %q can only be modified inside an event handler", id.Name))
				} else if _, isTrig := comp.CallTriggers[id.Name]; isTrig {
					report(inner, fmt.Sprintf("call trigger %q cannot be reassigned", id.Name))
				}
			}
		case *ast.IncDecStmt:
			if id, ok := inner.X.(*ast.Ident); ok {
				if _, isSt := comp.StateMap[id.Name]; isSt {
					report(inner, fmt.Sprintf("state variable %q can only be modified inside an event handler", id.Name))
				}
			}
		}
		return true
	})
}

// classifyReactiveLocals finds the component's reactive ("derived") locals and returns: those whose value depends on
// state, through what is assigned or returned, or because state decides whether the statement runs: it is under an if,
// for, range or switch that depends on state, or after a return (or a break or continue) that does. It iterates to a
// fixpoint since reactivity propagates. The browser re-runs the statements that compute them (derive.go).
func (u *SourceUnit) classifyReactiveLocals(comp *ComponentInfo, stmts []ast.Stmt, paramSet map[string]bool) {
	goSrc := u.Extracted.GoSource
	fset := u.Fset
	firstSrc := make(map[string]string)
	reactive := make(map[string]bool)
	reactiveParams := make(map[string]int)
	returns := make(map[*ast.ReturnStmt]bool) // -> reactive
	pageCalls := make(map[ast.Stmt]bool)      // lyn.PageTitle(...), ... -> reactive
	reactiveLoops := make(map[ast.Stmt]bool)  // loops state can leave early: all of their body depends on it
	inner := []map[string]bool{}              // the names declared in the blocks around the statement
	var loops []ast.Stmt                      // the loops around the statement
	nested := make(map[ast.Stmt]bool)         // page calls under an if, loop, switch or block

	mark := func(id *ast.Ident, rhs ast.Expr) bool {
		name := id.Name
		if name == "_" || comp.StateMap[name] != nil {
			return false
		}
		if _, isLH := comp.LocalHandlers[name]; isLH {
			return false
		}
		if _, isTrig := comp.CallTriggers[name]; isTrig {
			return false
		}
		if paramSet[name] {
			if _, seen := reactiveParams[name]; !seen {
				reactiveParams[name] = fset.Position(id.Pos()).Offset
			}
			return false
		}
		if reactive[name] {
			return false
		}
		reactive[name] = true
		comp.Derived[name] = ""
		if rhs != nil {
			firstSrc[name] = sliceNode(goSrc, fset, rhs)
		}
		return true
	}
	innerReactive := func(name string) bool {
		if !reactive[name] {
			return false
		}
		for _, names := range inner {
			if names[name] {
				return true
			}
		}
		return false
	}
	// Markup re-renders its own state, but not a name of an inner block: what holds such markup is reactive
	reads := func(n ast.Node) bool {
		return n != nil && (exprReadsReactive(n, comp) || len(inner) > 0 && u.markupMentions(n, innerReactive))
	}
	declare := func(id *ast.Ident) {
		if len(inner) > 0 && id != nil {
			inner[len(inner)-1][id.Name] = true
		}
	}

	changed := false
	// walk and walkStmt return whether state can make the statements after them not run: exit for a return, jump
	// for a break or continue of the loop or switch around them.
	var walk func(stmts []ast.Stmt, ctrl bool) (exit, jump bool)
	var walkStmt func(st ast.Stmt, ctrl bool) (exit, jump bool)
	block := func(stmts []ast.Stmt, ctrl bool) (bool, bool) {
		inner = append(inner, map[string]bool{})
		exit, jump := walk(stmts, ctrl)
		inner = inner[:len(inner)-1]
		return exit, jump
	}
	loop := func(st ast.Stmt, stmts []ast.Stmt, ctrl bool) bool {
		loops = append(loops, st)
		exit, _ := block(stmts, ctrl || reactiveLoops[st])
		loops = loops[:len(loops)-1]
		if exit && !reactiveLoops[st] {
			reactiveLoops[st], changed = true, true
		}
		return exit
	}
	scoped := func(f func() (bool, bool)) (bool, bool) {
		inner = append(inner, map[string]bool{})
		exit, jump := f()
		inner = inner[:len(inner)-1]
		return exit, jump
	}
	walkStmt = func(st ast.Stmt, ctrl bool) (exit, jump bool) {
		if names, stateful := comp.hiddenWrites(st); len(names) > 0 && (ctrl || stateful || reads(st)) {
			for _, name := range names {
				changed = mark(&ast.Ident{NamePos: st.Pos(), Name: name}, nil) || changed
			}
		}
		switch s := st.(type) {
		case *ast.AssignStmt:
			for i, lhs := range s.Lhs {
				id := rootIdent(lhs)
				if id == nil {
					continue
				}
				if s.Tok == token.DEFINE {
					declare(id)
				}
				var rhs ast.Expr
				if len(s.Rhs) == len(s.Lhs) {
					rhs = s.Rhs[i]
				} else if len(s.Rhs) == 1 {
					rhs = s.Rhs[0]
				}
				if _, isFn := rhs.(*ast.FuncLit); isFn {
					continue
				}
				// A compound assignment (`x += v`, `m[k] = v`) also depends on the target's old value
				if ctrl || reads(rhs) || (s.Tok != token.DEFINE && s.Tok != token.ASSIGN && reads(lhs)) ||
					(comp.RootReactive && rhs != nil && strings.Contains(sliceNode(goSrc, fset, rhs), "__lyn_jsx(")) {
					changed = mark(id, rhs) || changed
				}
			}
		case *ast.IncDecStmt:
			if id := rootIdent(s.X); id != nil && ctrl {
				changed = mark(id, nil) || changed
			}
		case *ast.DeclStmt:
			if gd, ok := s.Decl.(*ast.GenDecl); ok {
				for _, spec := range gd.Specs {
					vs, ok := spec.(*ast.ValueSpec)
					if !ok {
						continue
					}
					for i, n := range vs.Names {
						declare(n)
						var rhs ast.Expr
						if i < len(vs.Values) {
							rhs = vs.Values[i]
						} else if len(vs.Values) == 1 {
							rhs = vs.Values[0]
						}
						if ctrl || reads(rhs) ||
							(comp.RootReactive && rhs != nil && strings.Contains(sliceNode(goSrc, fset, rhs), "__lyn_jsx(")) {
							changed = mark(n, rhs) || changed
						}
					}
				}
			}
		case *ast.ExprStmt:
			// delete(m, k) / slices.Sort(x) mutate their first argument
			if call, ok := s.X.(*ast.CallExpr); ok && len(call.Args) > 0 && isMutatingCall(call) {
				if id := rootIdent(call.Args[0]); id != nil && (ctrl || reads(call)) {
					changed = mark(id, nil) || changed
				}
			}
			if _, arg, ok := matchLynPageEffectStmt(s); ok {
				pageCalls[s] = ctrl || reads(arg)
				nested[s] = len(inner) > 0
			}
		case *ast.ReturnStmt:
			r := ctrl
			for _, res := range s.Results {
				r = r || reads(res)
			}
			returns[s] = r
			return r, false
		case *ast.BranchStmt:
			if !ctrl {
				return false, false
			}
			if len(loops) > 0 && s.Tok != token.FALLTHROUGH {
				for i, l := range loops {
					if (s.Label != nil || i == len(loops)-1) && !reactiveLoops[l] {
						reactiveLoops[l], changed = true, true
					}
				}
			}
			return false, true
		case *ast.LabeledStmt:
			return walkStmt(s.Stmt, ctrl)
		case *ast.BlockStmt:
			return block(s.List, ctrl)
		case *ast.IfStmt:
			return scoped(func() (bool, bool) {
				if s.Init != nil {
					walkStmt(s.Init, ctrl)
				}
				c := ctrl || reads(s.Cond) || (s.Init != nil && stmtAssignsReactive(s.Init, reactive))
				exit, jump := block(s.Body.List, c)
				if s.Else != nil {
					e, j := walkStmt(s.Else, c)
					exit, jump = exit || e, jump || j
				}
				return exit, jump
			})
		case *ast.ForStmt:
			return scoped(func() (bool, bool) {
				if s.Init != nil {
					walkStmt(s.Init, ctrl)
				}
				c := ctrl || reactiveLoops[s] || reads(s.Cond) || (s.Post != nil && reads(s.Post)) || (s.Init != nil && reads(s.Init))
				if s.Post != nil {
					walkStmt(s.Post, c)
				}
				return loop(s, s.Body.List, c), false
			})
		case *ast.RangeStmt:
			return scoped(func() (bool, bool) {
				c := ctrl || reactiveLoops[s] || reads(s.X)
				for _, kv := range []ast.Expr{s.Key, s.Value} {
					if id, ok := kv.(*ast.Ident); ok && s.Tok == token.DEFINE {
						declare(id)
						if c {
							changed = mark(id, nil) || changed
						}
					}
				}
				return loop(s, s.Body.List, c), false
			})
		case *ast.SwitchStmt, *ast.TypeSwitchStmt:
			return scoped(func() (bool, bool) {
				var init, assign ast.Stmt
				var tag ast.Expr
				var body *ast.BlockStmt
				if sw, ok := s.(*ast.SwitchStmt); ok {
					init, tag, body = sw.Init, sw.Tag, sw.Body
				} else if sw, ok := s.(*ast.TypeSwitchStmt); ok {
					init, assign, body = sw.Init, sw.Assign, sw.Body
				}
				if init != nil {
					walkStmt(init, ctrl)
				}
				c := ctrl || (tag != nil && reads(tag)) || (assign != nil && reads(assign)) ||
					(init != nil && stmtAssignsReactive(init, reactive))
				for _, cl := range body.List {
					cc, ok := cl.(*ast.CaseClause)
					if !ok {
						continue
					}
					for _, e := range cc.List {
						c = c || reads(e) // the cases after this one depend on it too
					}
				}
				exit := false
				for _, cl := range body.List {
					if cc, ok := cl.(*ast.CaseClause); ok {
						e, _ := block(cc.Body, c)
						exit = exit || e
					}
				}
				return exit, false
			})
		case *ast.SelectStmt:
			for _, cl := range s.Body.List {
				if cc, ok := cl.(*ast.CommClause); ok {
					e, _ := block(cc.Body, ctrl)
					exit = exit || e
				}
			}
			return exit, false
		}
		return false, false
	}
	walk = func(stmts []ast.Stmt, ctrl bool) (exit, jump bool) {
		for _, st := range stmts {
			e, j := walkStmt(st, ctrl)
			exit, jump = exit || e, jump || j
			ctrl = ctrl || e || j
		}
		return exit, jump
	}
	for again := true; again; again = changed {
		changed = comp.growLocalFuncs()
		walk(stmts, false)
		if !comp.RootReactive {
			for _, r := range returns {
				if r {
					comp.RootReactive, changed = true, true // markup kept in a local is now part of what the browser renders
				}
			}
		}
	}

	// Keep only top-level locals (block-scoped names stay internal to the derive function)
	comp.ReactiveNames = reactive
	for name := range reactive {
		if !comp.Locals[name] {
			delete(comp.Derived, name)
			continue
		}
		comp.Derived[name] = firstSrc[name]
	}
	var order []string
	for _, st := range stmts {
		for _, id := range declaredIdents(st) {
			if reactive[id.Name] && comp.Locals[id.Name] && !containsStr(order, id.Name) {
				order = append(order, id.Name)
			}
		}
	}
	comp.DerivedOrder = order
	if len(reactiveParams) > 0 {
		comp.ReactiveParams = reactiveParams
	}

	for st := range returns {
		comp.Returns = append(comp.Returns, &flowReturn{Stmt: st, Offset: fset.Position(st.Pos()).Offset, Reactive: returns[st]})
	}
	sort.Slice(comp.Returns, func(i, j int) bool { return comp.Returns[i].Offset < comp.Returns[j].Offset })
	for i, r := range comp.Returns {
		r.Index = i
	}
	comp.PageEffects = u.pageEffects(comp, pageCalls, nested)
}

// inBrowser is the component as the browser computes it when it is part of markup the browser renders: there is no
// server half, so every local, and every parameter the body changes, is computed there.
func (comp *ComponentInfo) inBrowser() *ComponentInfo {
	out := *comp
	out.ReactiveParams = nil
	out.PageEffects = nil
	out.RootReactive = true
	out.Derived = make(map[string]string, len(comp.Locals))
	out.ReactiveNames = make(map[string]bool, len(comp.ReactiveNames))
	for name := range comp.ReactiveNames {
		out.ReactiveNames[name] = true
	}
	derive := func(name string) {
		_, isHandler := comp.LocalHandlers[name]
		_, isTrigger := comp.CallTriggers[name]
		if name != "_" && comp.StateMap[name] == nil && !isHandler && !isTrigger {
			out.Derived[name] = ""
			out.ReactiveNames[name] = true
		}
	}
	for name := range comp.Locals {
		derive(name)
	}
	params := make(map[string]bool, len(comp.Params))
	for _, p := range comp.Params {
		params[p.Name] = true
		if !comp.Locals[p.Name] || comp.LocalDecls[p.Name] != nil {
			continue
		}
		delete(out.Derived, p.Name)
		delete(out.ReactiveNames, p.Name)
	}
	for _, st := range comp.BodyStmts {
		for _, name := range assignedNames(st, nil) {
			if params[name] {
				derive(name)
			}
		}
	}
	out.Returns = make([]*flowReturn, len(comp.Returns))
	for i, r := range comp.Returns {
		in := *r
		in.Reactive = true
		out.Returns[i] = &in
	}
	return &out
}

// pageEffects returns the lyn.Page* calls of the component the browser repeats: every PageTitle when one of them
// depends on state (the last one that runs wins), and the PageHead and PageRedirect calls that do.
func (u *SourceUnit) pageEffects(comp *ComponentInfo, calls, nested map[ast.Stmt]bool) []PageEffect {
	offset := func(n ast.Node) int { return u.Fset.Position(n.Pos()).Offset }
	stmts := make([]ast.Stmt, 0, len(calls))
	titles, reactiveTitle := 0, false
	for st, reactive := range calls {
		stmts = append(stmts, st)
		if kind, _, _ := matchLynPageEffectStmt(st); kind == "title" {
			titles++
			reactiveTitle = reactiveTitle || reactive
		}
	}
	sort.Slice(stmts, func(i, j int) bool { return offset(stmts[i]) < offset(stmts[j]) })
	var out []PageEffect
	for _, st := range stmts {
		kind, arg, _ := matchLynPageEffectStmt(st)
		if kind == "title" && !reactiveTitle || kind != "title" && !calls[st] {
			continue
		}
		eff := PageEffect{Kind: kind, Expr: sliceNode(u.Extracted.GoSource, u.Fset, arg), Offset: offset(arg), Stmt: st}
		eff.Plain = !nested[st] && (kind != "title" || titles == 1) &&
			(len(comp.Returns) == 0 || offset(st) < comp.Returns[0].Offset)
		if !eff.Plain {
			eff.Var = "$title"
			if kind != "title" {
				eff.Var = fmt.Sprintf("$%s%d", kind, len(out))
			}
		}
		out = append(out, eff)
	}
	return out
}

// checkStatesBeforeReturns reports a lyn.State, lyn.Live, lyn.Context or lyn.Call after a return: a component always
// has all of its state.
func (u *SourceUnit) checkStatesBeforeReturns(comp *ComponentInfo) {
	if len(comp.Returns) == 0 {
		return
	}
	first := comp.Returns[0].Offset
	seen := map[int]bool{}
	for _, sv := range comp.States {
		if sv.StmtStart < first || seen[sv.StmtStart] {
			continue
		}
		seen[sv.StmtStart] = true
		call := "lyn.State"
		switch {
		case sv.IsCallSlot:
			call = "lyn.Call"
		case sv.IsLive:
			call = "lyn.Live"
		case sv.ContextKey != "":
			call = "lyn.Context"
		}
		u.Errors = append(u.Errors, NewError(u.File, u.Extracted.GoSource, sv.StmtStart,
			fmt.Sprintf("%s() is after a return of component <%s>, so the component would only sometimes have this state", call, comp.Name),
			"Move it above the first return."))
	}
}

// declaredIdents returns the identifiers a statement assigns or declares.
func declaredIdents(st ast.Stmt) []*ast.Ident {
	var out []*ast.Ident
	switch s := st.(type) {
	case *ast.AssignStmt:
		for _, lhs := range s.Lhs {
			if id, ok := lhs.(*ast.Ident); ok {
				out = append(out, id)
			}
		}
	case *ast.DeclStmt:
		if gd, ok := s.Decl.(*ast.GenDecl); ok {
			for _, spec := range gd.Specs {
				if vs, ok := spec.(*ast.ValueSpec); ok {
					out = append(out, vs.Names...)
				}
			}
		}
	}
	return out
}

// markupMentions reports whether markup placed by n (outside func literals) uses a name that is has.
func (u *SourceUnit) markupMentions(n ast.Node, has func(name string) bool) bool {
	found := false
	ast.Inspect(n, func(n ast.Node) bool {
		if _, isFn := n.(*ast.FuncLit); isFn || found {
			return false
		}
		if id, ok := jsxPlaceholderID(n); ok {
			found = u.treeMentions(u.Extracted.Trees[id], has, map[int]bool{id: true})
		}
		return true
	})
	return found
}

// jsxPlaceholderID is the number of the markup n stands for, when it is a __lyn_jsx(N) call.
func jsxPlaceholderID(n ast.Node) (int, bool) {
	call, ok := n.(*ast.CallExpr)
	if !ok || len(call.Args) != 1 {
		return 0, false
	}
	fn, ok := call.Fun.(*ast.Ident)
	lit, isLit := call.Args[0].(*ast.BasicLit)
	if !ok || !isLit || fn.Name != "__lyn_jsx" {
		return 0, false
	}
	id, err := strconv.Atoi(lit.Value)
	return id, err == nil
}

func (u *SourceUnit) treeMentions(el *JsxElementNode, has func(string) bool, seen map[int]bool) bool {
	if el == nil {
		return false
	}
	src := func(expr string) bool {
		if toks, err := lexClient(expr, 0); err == nil {
			for i, t := range toks {
				if t.Kind == tkIdent && (i == 0 || toks[i-1].Val != ".") && has(t.Val) {
					return true
				}
			}
		}
		for _, m := range jsxPlaceholderRE.FindAllStringSubmatch(expr, -1) {
			id, _ := strconv.Atoi(m[1])
			if !seen[id] {
				seen[id] = true
				if u.treeMentions(u.Extracted.Trees[id], has, seen) {
					return true
				}
			}
		}
		return false
	}
	for _, a := range el.Attrs {
		if a.Kind == JsxAttrExpr && src(a.Value) {
			return true
		}
	}
	for _, ch := range el.Children {
		if ch.Kind == JsxChildExpr && src(ch.Expr) || ch.Kind == JsxChildElement && u.treeMentions(ch.Element, has, seen) {
			return true
		}
	}
	return false
}

func containsStr(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// rootIdent returns the variable an lvalue (x, x.f, x[i], *x) ultimately writes to.
func rootIdent(e ast.Expr) *ast.Ident {
	for {
		switch x := e.(type) {
		case *ast.Ident:
			return x
		case *ast.SelectorExpr:
			e = x.X
		case *ast.IndexExpr:
			e = x.X
		case *ast.StarExpr:
			e = x.X
		case *ast.ParenExpr:
			e = x.X
		default:
			return nil
		}
	}
}

func isMutatingCall(call *ast.CallExpr) bool {
	switch f := call.Fun.(type) {
	case *ast.Ident:
		return f.Name == "delete" || f.Name == "clear"
	case *ast.SelectorExpr:
		if pkg, ok := f.X.(*ast.Ident); ok && pkg.Name == "slices" {
			return f.Sel.Name == "Sort" || f.Sel.Name == "Reverse"
		}
	}
	return false
}

// stmtAssignsReactive reports whether st (outside func literals) assigns any name in reactive.
func stmtAssignsReactive(st ast.Node, reactive map[string]bool) bool {
	found := false
	ast.Inspect(st, func(n ast.Node) bool {
		if found {
			return false
		}
		switch x := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.AssignStmt:
			for _, lhs := range x.Lhs {
				if id := rootIdent(lhs); id != nil && reactive[id.Name] {
					found = true
				}
			}
		case *ast.IncDecStmt:
			if id := rootIdent(x.X); id != nil && reactive[id.Name] {
				found = true
			}
		case *ast.ValueSpec:
			for _, id := range x.Names {
				if reactive[id.Name] {
					found = true
				}
			}
		case *ast.RangeStmt:
			for _, kv := range []ast.Expr{x.Key, x.Value} {
				if id, ok := kv.(*ast.Ident); ok && reactive[id.Name] {
					found = true
				}
			}
		case *ast.CallExpr:
			if len(x.Args) > 0 && isMutatingCall(x) {
				if id := rootIdent(x.Args[0]); id != nil && reactive[id.Name] {
					found = true
				}
			}
		}
		return true
	})
	return found
}

func (u *SourceUnit) parseCallDecl(comp *ComponentInfo, assign *ast.AssignStmt, call *ast.CallExpr, typeArg string, paramSet map[string]bool) {
	goSrc := u.Extracted.GoSource
	fset := u.Fset
	callOff := fset.Position(call.Pos()).Offset

	if len(assign.Lhs) < 2 || len(assign.Lhs) > 6 {
		u.Errors = append(u.Errors, NewError(u.File, goSrc, callOff,
			"lyn.Call() expects 2 to 6 left-hand identifiers (data, status, errMsg, loading, run[, progress]); use _ to skip slots"))
		return
	}
	if len(call.Args) == 0 {
		u.Errors = append(u.Errors, NewError(u.File, goSrc, callOff,
			"lyn.Call() requires a URL or callback function as its first argument"))
		return
	}

	slotNames := []string{"data", "status", "error", "loading", "run", "progress"}
	vars := make(map[string]string, 6)
	seen := make(map[string]bool, 6)
	nonBlank := 0
	for i, lhs := range assign.Lhs {
		id, ok := lhs.(*ast.Ident)
		if !ok {
			u.Errors = append(u.Errors, NewError(u.File, goSrc, fset.Position(lhs.Pos()).Offset,
				"lyn.Call() left-hand side must be identifiers"))
			return
		}
		if id.Name == "_" {
			continue
		}
		name := id.Name
		off := fset.Position(id.Pos()).Offset
		if paramSet[name] {
			u.Errors = append(u.Errors, NewError(u.File, goSrc, off,
				fmt.Sprintf("call variable %q collides with component parameter of the same name", name)))
			return
		}
		_, dupTrig := comp.CallTriggers[name]
		if seen[name] || comp.StateMap[name] != nil || dupTrig {
			u.Errors = append(u.Errors, NewError(u.File, goSrc, off,
				fmt.Sprintf("duplicate call variable %q", name)))
			return
		}
		seen[name] = true
		vars[slotNames[i]] = name
		nonBlank++
	}
	if nonBlank == 0 {
		u.Errors = append(u.Errors, NewError(u.File, goSrc, callOff,
			"lyn.Call() requires at least one non-blank variable"))
		return
	}

	target := call.Args[0]
	isCallback := false
	paramCount := 0
	if fl, ok := target.(*ast.FuncLit); ok {
		isCallback = true
		if fl.Type.Params != nil {
			for _, field := range fl.Type.Params.List {
				if len(field.Names) == 0 {
					paramCount++
				} else {
					paramCount += len(field.Names)
				}
			}
		}
	}

	cd := &CallDecl{
		Index:        len(comp.Calls),
		TypeArg:      typeArg,
		Vars:         vars,
		TargetSrc:    sliceNode(goSrc, fset, target),
		TargetOffset: fset.Position(target.Pos()).Offset,
		IsCallback:   isCallback,
		ParamCount:   paramCount,
		Offset:       callOff,
		StmtStart:    fset.Position(assign.Pos()).Offset,
		StmtEnd:      fset.Position(assign.End()).Offset,
	}

	for _, optExpr := range call.Args[1:] {
		optCall, ok := optExpr.(*ast.CallExpr)
		if !ok {
			u.Errors = append(u.Errors, NewError(u.File, goSrc, fset.Position(optExpr.Pos()).Offset,
				"lyn.Call() options must be lyn.CallMethod/CallLazy/CallBody/CallHeaders/CallCredentials calls"))
			return
		}
		optName := extractCallOptName(optCall)
		if optName == "" || len(optCall.Args) != 1 {
			u.Errors = append(u.Errors, NewError(u.File, goSrc, fset.Position(optCall.Pos()).Offset,
				"unsupported option in lyn.Call(); expected CallMethod, CallLazy, CallBody, CallHeaders, or CallCredentials"))
			return
		}
		if isCallback && optName != "CallLazy" {
			u.Errors = append(u.Errors, NewError(u.File, goSrc, fset.Position(optCall.Pos()).Offset,
				fmt.Sprintf("lyn.%s() only applies when lyn.Call() is given a URL, not a callback", optName)))
			return
		}
		argSrc := sliceNode(goSrc, fset, optCall.Args[0])
		argOff := fset.Position(optCall.Args[0].Pos()).Offset
		switch optName {
		case "CallMethod":
			cd.MethodSrc, cd.MethodOffset = argSrc, argOff
		case "CallLazy":
			cd.LazySrc, cd.LazyOffset = argSrc, argOff
		case "CallBody":
			cd.BodySrc, cd.BodyOffset = argSrc, argOff
		case "CallHeaders":
			cd.HeadersSrc, cd.HeadersOffset = argSrc, argOff
		case "CallCredentials":
			cd.CredentialsSrc, cd.CredentialsOff = argSrc, argOff
		}
	}

	comp.Calls = append(comp.Calls, cd)

	// Register non-blank reactive state slots and the callable run trigger
	slotDefaults := map[string]string{
		"data":     "nil",
		"status":   `"idle"`,
		"error":    `""`,
		"loading":  "false",
		"progress": "0",
	}
	slotTypes := map[string]string{"status": "string", "error": "string", "loading": "bool", "progress": "float64"}
	if cd.TypeArg != "" {
		slotTypes["data"] = canonType(cd.TypeArg, u.Imports, u.PkgImport)
	}
	for _, slot := range []string{"data", "status", "error", "loading", "progress"} {
		if name := vars[slot]; name != "" {
			sv := &StateVar{
				Name:       name,
				TypeHint:   slotTypes[slot],
				IsCallSlot: true,
				InitSrc:    slotDefaults[slot],
				Offset:     callOff,
				StmtStart:  cd.StmtStart,
				StmtEnd:    cd.StmtEnd,
			}
			comp.States = append(comp.States, sv)
			comp.StateMap[name] = sv
		}
	}
	if runVar := vars["run"]; runVar != "" {
		comp.CallTriggers[runVar] = cd.Index
	}
}

func extractCallOptName(call *ast.CallExpr) string {
	switch fn := call.Fun.(type) {
	case *ast.SelectorExpr:
		if pkg, ok := fn.X.(*ast.Ident); ok && pkg.Name == "lyn" {
			switch fn.Sel.Name {
			case "CallMethod", "CallLazy", "CallBody", "CallHeaders", "CallCredentials":
				return fn.Sel.Name
			}
		}
	case *ast.Ident:
		switch fn.Name {
		case "CallMethod", "CallLazy", "CallBody", "CallHeaders", "CallCredentials":
			return fn.Name
		}
	}
	return ""
}

func matchCallExpr(call *ast.CallExpr, src string, fset *token.FileSet) (bool, string) {
	switch fn := call.Fun.(type) {
	case *ast.SelectorExpr:
		if pkg, ok := fn.X.(*ast.Ident); ok && pkg.Name == "lyn" && fn.Sel.Name == "Call" {
			return true, ""
		}
	case *ast.IndexExpr:
		if sel, ok := fn.X.(*ast.SelectorExpr); ok {
			if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "lyn" && sel.Sel.Name == "Call" {
				return true, strings.TrimSpace(sliceNode(src, fset, fn.Index))
			}
		}
	case *ast.Ident:
		if fn.Name == "call" {
			return true, ""
		}
	}
	return false, ""
}

func matchLynPageEffectStmt(stmt ast.Stmt) (kind string, arg ast.Expr, ok bool) {
	es, ok := stmt.(*ast.ExprStmt)
	if !ok {
		return "", nil, false
	}
	call, ok := es.X.(*ast.CallExpr)
	if !ok {
		return "", nil, false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return "", nil, false
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok || pkg.Name != "lyn" {
		return "", nil, false
	}
	switch sel.Sel.Name {
	case "PageTitle":
		if len(call.Args) == 1 {
			return "title", call.Args[0], true
		}
	case "PageHead":
		if len(call.Args) == 1 {
			return "head", call.Args[0], true
		}
	case "PageRedirect":
		if len(call.Args) >= 1 && len(call.Args) <= 2 {
			return "redirect", call.Args[0], true
		}
	}
	return "", nil, false
}

func exprReadsReactive(node ast.Node, comp *ComponentInfo) bool {
	found := false
	hasStates := len(comp.States) > 0
	ast.Inspect(node, func(n ast.Node) bool {
		if found {
			return false
		}
		if hasStates {
			if call, ok := n.(*ast.CallExpr); ok {
				if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
					if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "lyn" && sel.Sel.Name == "PagePath" {
						found = true
						return false
					}
				}
			}
		}
		if id, ok := n.(*ast.Ident); ok {
			if _, ok := comp.StateMap[id.Name]; ok {
				found = true
				return false
			}
			if _, ok := comp.Derived[id.Name]; ok {
				found = true
				return false
			}
			if comp.Dependents[id.Name] || comp.callsReactive(id.Name) {
				found = true
				return false
			}
		}
		return true
	})
	return found
}

func matchStateContextOrLiveCall(call *ast.CallExpr, src string, fset *token.FileSet) (kind, ctxKey, typeArg string, chExpr, initExpr ast.Expr) {
	fnName := ""
	switch fn := call.Fun.(type) {
	case *ast.SelectorExpr:
		if pkg, ok := fn.X.(*ast.Ident); ok && pkg.Name == "lyn" {
			fnName = fn.Sel.Name
		}
	case *ast.IndexExpr:
		// Generic explicit type e.g. lyn.State[int](0), lyn.Live[[]Order](expr)
		if sel, ok := fn.X.(*ast.SelectorExpr); ok {
			if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "lyn" {
				fnName = sel.Sel.Name
				typeArg = strings.TrimSpace(sliceNode(src, fset, fn.Index))
			}
		}
	case *ast.Ident:
		switch fn.Name {
		case "state", "useState":
			fnName = "State"
		case "context":
			fnName = "Context"
		case "live":
			fnName = "live"
		}
	}

	switch fnName {
	case "State":
		if len(call.Args) == 1 {
			return "State", "", typeArg, nil, call.Args[0]
		}
	case "Context":
		if len(call.Args) == 2 {
			if lit, ok := call.Args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
				key := strings.Trim(lit.Value, `"'`+"`")
				return "Context", key, typeArg, nil, call.Args[1]
			}
		}
	case "Live":
		if len(call.Args) == 1 {
			return "Live", "", typeArg, nil, call.Args[0]
		}
	case "LiveChannel":
		if len(call.Args) == 2 {
			return "LiveChannel", "", typeArg, call.Args[0], call.Args[1]
		}
	case "live":
		if len(call.Args) == 1 {
			return "Live", "", typeArg, nil, call.Args[0]
		}
		if len(call.Args) == 2 {
			return "LiveChannel", "", typeArg, call.Args[0], call.Args[1]
		}
	}
	return "", "", "", nil, nil
}

func inferMapZeroFromExpr(expr ast.Expr, src string, fset *token.FileSet) string {
	switch e := expr.(type) {
	case *ast.CompositeLit:
		if mt, ok := e.Type.(*ast.MapType); ok {
			return inferZeroFromValueType(sliceNode(src, fset, mt.Value))
		}
	case *ast.CallExpr:
		// make(map[K]V)
		if id, ok := e.Fun.(*ast.Ident); ok && id.Name == "make" && len(e.Args) >= 1 {
			if mt, ok := e.Args[0].(*ast.MapType); ok {
				return inferZeroFromValueType(sliceNode(src, fset, mt.Value))
			}
		}
	}
	return ""
}

func inferMapZeroFromType(typ string) string {
	if !strings.HasPrefix(typ, "map[") {
		return ""
	}
	closeIdx := strings.IndexByte(typ, ']')
	if closeIdx < 0 || closeIdx+1 >= len(typ) {
		return ""
	}
	return inferZeroFromValueType(typ[closeIdx+1:])
}

func inferZeroFromValueType(valType string) string {
	switch strings.TrimSpace(valType) {
	case "int", "int8", "int16", "int32", "int64", "uint", "uint8", "uint16", "uint32", "uint64", "float32", "float64":
		return "0"
	case "string":
		return `""`
	case "bool":
		return "false"
	default:
		return ""
	}
}

func extractParams(fd *ast.FuncDecl, fset *token.FileSet, src string) []ParamInfo {
	if fd.Type.Params == nil {
		return nil
	}
	var out []ParamInfo
	for _, field := range fd.Type.Params.List {
		tStr := strings.TrimSpace(sliceNode(src, fset, field.Type))
		isUpload := tStr == "*lyn.UploadedFile" || tStr == "*UploadedFile"
		if len(field.Names) == 0 {
			out = append(out, ParamInfo{
				Name:           "_",
				Type:           tStr,
				IsContext:      tStr == "context.Context",
				IsNode:         tStr == "lyn.Node" || tStr == "Node",
				IsHandler:      tStr == "lyn.Handler" || tStr == "Handler",
				IsUploadedFile: isUpload,
			})
			continue
		}
		for _, n := range field.Names {
			out = append(out, ParamInfo{
				Name:           n.Name,
				Type:           tStr,
				IsContext:      tStr == "context.Context",
				IsNode:         tStr == "lyn.Node" || tStr == "Node",
				IsHandler:      tStr == "lyn.Handler" || tStr == "Handler",
				IsUploadedFile: isUpload,
			})
		}
	}
	return out
}

func extractReturnTypes(fd *ast.FuncDecl, fset *token.FileSet, src string) []string {
	if fd.Type.Results == nil {
		return nil
	}
	var out []string
	for _, field := range fd.Type.Results.List {
		tStr := strings.TrimSpace(sliceNode(src, fset, field.Type))
		n := len(field.Names)
		if n == 0 {
			n = 1
		}
		for i := 0; i < n; i++ {
			out = append(out, tStr)
		}
	}
	return out
}

func isLynNodeReturn(retTypes []string) bool {
	return len(retTypes) == 1 && (retTypes[0] == "lyn.Node" || retTypes[0] == "Node")
}

func sliceNode(src string, fset *token.FileSet, node ast.Node) string {
	if node == nil {
		return ""
	}
	start := fset.Position(node.Pos()).Offset
	end := fset.Position(node.End()).Offset
	if start < 0 || end > len(src) || start > end {
		return ""
	}
	return src[start:end]
}

func extractJSONTagName(tag string) string {
	idx := strings.Index(tag, `json:"`)
	if idx < 0 {
		return ""
	}
	rest := tag[idx+6:]
	end := strings.IndexByte(rest, '"')
	if end < 0 {
		return ""
	}
	name, _, _ := strings.Cut(rest[:end], ",")
	return name
}

func extractGoParsePos(msg string, _ *token.FileSet, src string) int {
	// Format: "file.lyn:LINE:COL: message"
	parts := strings.SplitN(msg, ":", 4)
	if len(parts) < 3 {
		return 0
	}
	var line, col int
	if _, err := fmt.Sscanf(parts[1], "%d", &line); err != nil {
		return 0
	}
	_, _ = fmt.Sscanf(parts[2], "%d", &col)
	curLine := 1
	for i := 0; i < len(src); i++ {
		if curLine == line {
			off := i + max(0, col-1)
			if off > len(src) {
				off = len(src)
			}
			return off
		}
		if src[i] == '\n' {
			curLine++
		}
	}
	return 0
}

func cleanGoParseErr(file, msg string) string {
	idx := strings.Index(msg, ": ")
	if idx >= 0 {
		return strings.TrimSpace(msg[idx+2:])
	}
	return strings.TrimPrefix(msg, file+":")
}
