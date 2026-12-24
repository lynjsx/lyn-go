package compiler

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/lynjsx/lyn-go/internal/cachefolder"
	"github.com/lynjsx/lyn-go/internal/source"
	"github.com/lynjsx/lyn-go/lyn"
)

// DiscoveredPage describes a file-based or //lyn:route page discovered in a Project.
type DiscoveredPage struct {
	Component  *ComponentInfo
	Pattern    string
	Layouts    []*ComponentInfo // outermost -> innermost
	IsNotFound bool
	IsLayout   bool
}

// DiscoveredEndpoint describes a JSON API endpoint (`//lyn:route` on a non-Node function).
type DiscoveredEndpoint struct {
	Func    *FuncInfo
	Method  string
	Pattern string
}

// ServerFuncEntry describes a registered server RPC function and its optional microservice group.
type ServerFuncEntry struct {
	FQN     string
	Name    string
	File    string
	Service string
	Func    *FuncInfo
}

// ProjectResult holds the complete compiled project graph, routes, server functions, and diagnostics.
type ProjectResult struct {
	RootDir     string
	ModulePath  string
	Config      lyn.ProjectConfig
	Units       []*SourceUnit
	Compiled    []*CompiledFile
	Pages       []DiscoveredPage
	Layouts     []*ComponentInfo
	NotFound    *DiscoveredPage
	Endpoints   []DiscoveredEndpoint
	RPCFuncs    []*FuncInfo
	ServerFuncs []ServerFuncEntry
	Services    map[string][]string // serviceName -> sorted list of RPC FQNs
	Errors      []*CompileError
	Hash        string
	OverlayPath string

	symbols *ProjectSymbolTable
}

// structHasJSONKey reports whether the struct type typ (canonical, possibly a pointer or generic
// instantiation) is known and whether it decodes a JSON object key named key. encoding/json matches
// keys case-insensitively, and fields promoted from embedded structs count too.
func (t *ProjectSymbolTable) structHasJSONKey(typ, key string, depth int) (known, has bool) {
	if t == nil || depth > 4 {
		return false, false
	}
	typ = strings.TrimPrefix(typ, "*")
	if i := strings.IndexByte(typ, '['); i >= 0 {
		typ = typ[:i]
	}
	st := t.Structs[typ]
	if st == nil {
		return false, false
	}
	for _, name := range st.Order {
		f := st.Fields[name]
		if f.Embedded {
			innerKnown, innerHas := t.structHasJSONKey(f.Type, key, depth+1)
			if !innerKnown {
				// an embedded type we can't see might declare the key
				return false, false
			}
			if innerHas {
				return true, true
			}
			continue
		}
		if f.JSON != "" && strings.EqualFold(f.JSON, key) {
			return true, true
		}
	}
	return true, false
}

// ProjectSymbolTable implements SymbolLookup across all `.lyng` and plain `.go` files in a project.
type ProjectSymbolTable struct {
	ComponentsByPkg  map[string]map[string]*ComponentInfo // pkgImport -> Name -> ComponentInfo
	FuncsByPkg       map[string]map[string]*FuncInfo      // pkgImport -> Name -> FuncInfo
	PlainGoFuncs     map[string]map[string]*FuncInfo      // pkgImport -> Name -> plain .go FuncInfo
	AllStructFields  map[string]map[string]string         // structName -> GoField -> JSONKey
	StructJSONFields map[string]map[string]string         // alias of AllStructFields (includes plain .go structs)
	FieldFallback    map[string]string                    // unique exported GoField -> JSONKey (unknown-type fallback)
	Structs          map[string]*StructInfo               // canonical "{pkg}.Name" -> struct definition
	DeclaredByPkg    map[string]map[string]bool           // pkgImport -> every package-level name of its .lyng and .go files
}

// declare records the package-level names of a Go file of package pkg.
func (t *ProjectSymbolTable) declare(pkg string, f *ast.File) {
	if t.DeclaredByPkg == nil {
		t.DeclaredByPkg = make(map[string]map[string]bool)
	}
	if t.DeclaredByPkg[pkg] == nil {
		t.DeclaredByPkg[pkg] = make(map[string]bool)
	}
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			if d.Recv == nil {
				t.DeclaredByPkg[pkg][d.Name.Name] = true
			}
		case *ast.GenDecl:
			for _, s := range d.Specs {
				switch s := s.(type) {
				case *ast.TypeSpec:
					t.DeclaredByPkg[pkg][s.Name.Name] = true
				case *ast.ValueSpec:
					for _, n := range s.Names {
						t.DeclaredByPkg[pkg][n.Name] = true
					}
				}
			}
		}
	}
}

func newProjectSymbolTable() *ProjectSymbolTable {
	sf := make(map[string]map[string]string)
	return &ProjectSymbolTable{
		ComponentsByPkg:  make(map[string]map[string]*ComponentInfo),
		FuncsByPkg:       make(map[string]map[string]*FuncInfo),
		PlainGoFuncs:     make(map[string]map[string]*FuncInfo),
		AllStructFields:  sf,
		StructJSONFields: sf,
		FieldFallback:    make(map[string]string),
		Structs:          make(map[string]*StructInfo),
		DeclaredByPkg:    make(map[string]map[string]bool),
	}
}

func (t *ProjectSymbolTable) addUnit(u *SourceUnit) {
	if t.ComponentsByPkg[u.PkgImport] == nil {
		t.ComponentsByPkg[u.PkgImport] = make(map[string]*ComponentInfo)
	}
	if t.FuncsByPkg[u.PkgImport] == nil {
		t.FuncsByPkg[u.PkgImport] = make(map[string]*FuncInfo)
	}
	for _, c := range u.Components {
		t.ComponentsByPkg[u.PkgImport][c.Name] = c
	}
	for _, f := range u.Functions {
		t.FuncsByPkg[u.PkgImport][f.Name] = f
	}
	t.addStructFields(u.StructFields)
	t.addStructs(u.Structs)
	if u.AST != nil {
		t.declare(u.PkgImport, u.AST)
	}
}

func (t *ProjectSymbolTable) addStructFields(sf StructFieldMap) {
	for stName, fields := range sf {
		t.AllStructFields[stName] = fields
	}
}

func (t *ProjectSymbolTable) addStructs(structs map[string]*StructInfo) {
	for key, st := range structs {
		t.Structs[key] = st
		for _, f := range st.Fields {
			if f.JSON == "" || f.Embedded {
				continue
			}
			if prev, exists := t.FieldFallback[f.Name]; !exists {
				t.FieldFallback[f.Name] = f.JSON
			} else if prev != f.JSON {
				t.FieldFallback[f.Name] = "" // ambiguous
			}
		}
	}
}

// ResolveStruct returns the struct with canonical key "{importPath}.Name".
func (t *ProjectSymbolTable) ResolveStruct(key string) *StructInfo {
	return t.Structs[key]
}

// FallbackField returns the project-wide JSON key of an exported Go field name when every struct agrees on it
// (only used for values whose static type is unknown).
func (t *ProjectSymbolTable) FallbackField(goName string) string {
	return t.FieldFallback[goName]
}

func (t *ProjectSymbolTable) ResolvePlainGoFunc(unit *SourceUnit, pkgAlias, name string) *FuncInfo {
	if unit == nil {
		return nil
	}
	targetPkg := unit.PkgImport
	if pkgAlias != "" {
		if imp, ok := unit.Imports[pkgAlias]; ok {
			targetPkg = imp
		} else {
			return nil
		}
	}
	if m, ok := t.PlainGoFuncs[targetPkg]; ok {
		return m[name]
	}
	return nil
}

func (t *ProjectSymbolTable) ResolveFunc(unit *SourceUnit, pkgAlias, name string) *FuncInfo {
	targetPkg := unit.PkgImport
	if pkgAlias != "" {
		if imp, ok := unit.Imports[pkgAlias]; ok {
			targetPkg = imp
		} else {
			return nil
		}
	}
	if m, ok := t.FuncsByPkg[targetPkg]; ok {
		return m[name]
	}
	return nil
}

func (t *ProjectSymbolTable) ResolveComponent(unit *SourceUnit, pkgAlias, name string) *ComponentInfo {
	targetPkg := unit.PkgImport
	if pkgAlias != "" {
		if imp, ok := unit.Imports[pkgAlias]; ok {
			targetPkg = imp
		} else {
			return nil
		}
	}
	if m, ok := t.ComponentsByPkg[targetPkg]; ok && m[name] != nil {
		return m[name]
	}
	if pkgAlias != "" || t.FuncsByPkg[targetPkg][name] != nil || t.PlainGoFuncs[targetPkg][name] != nil {
		return nil
	}
	// <Badge /> names a component of another package of the project, when only one package has it
	if found := t.componentsNamed(name); len(found) == 1 {
		return found[0]
	}
	return nil
}

// componentsNamed gives the components called name in all packages of the project, by import path.
func (t *ProjectSymbolTable) componentsNamed(name string) []*ComponentInfo {
	var out []*ComponentInfo
	for _, m := range t.ComponentsByPkg {
		if c := m[name]; c != nil {
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].PkgImport < out[j].PkgImport })
	return out
}

// ComponentPackages gives the import paths of the packages that have a component called name, when a plain
// <name /> in unit's package could mean any of them: nothing when that package has a component or function of the name.
func (t *ProjectSymbolTable) ComponentPackages(unit *SourceUnit, name string) []string {
	own := unit.PkgImport
	if t.ComponentsByPkg[own][name] != nil || t.FuncsByPkg[own][name] != nil || t.PlainGoFuncs[own][name] != nil {
		return nil
	}
	var out []string
	for _, c := range t.componentsNamed(name) {
		out = append(out, c.PkgImport)
	}
	return out
}

// ResolveStructField maps a Go field of a struct (by bare struct name) to its JSON key; with structName "" it
// returns the project-wide unique mapping. Kept for tooling; the compiler resolves fields by static type.
func (t *ProjectSymbolTable) ResolveStructField(structName, fieldName string) string {
	if structName != "" {
		if m, ok := t.AllStructFields[structName]; ok {
			return m[fieldName]
		}
	}
	return t.FieldFallback[fieldName]
}

// CompileProject parses, checks, and (when writeFiles=true) emits `*_lyn.go` and `lyn_app_gen.go`
// into `.lyn-cache/gen/` + `.lyn-cache/overlay.json` for a Lyn-Go project directory.
func CompileProject(dir string, writeFiles bool) (*ProjectResult, error) {
	return CompileProjectWithOverrides(dir, writeFiles, nil)
}

// CompileProjectWithOverrides compiles a project while replacing specific files' contents with
// in-memory overrides (absPath -> content), enabling instant unsaved-buffer diagnostics in IDEs.
func CompileProjectWithOverrides(dir string, writeFiles bool, overrides map[string]string) (res *ProjectResult, err error) {
	defer func() {
		if r := recover(); r != nil {
			ce := internalError(dir, "", r)
			if res == nil {
				res = &ProjectResult{RootDir: dir}
			}
			res.Errors = append(res.Errors, ce)
			err = ce
		}
	}()
	return compileProject(dir, writeFiles, overrides)
}

func compileProject(dir string, writeFiles bool, overrides map[string]string) (*ProjectResult, error) {
	runPanicHook("project")
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	// (a mistyped folder is no empty project: it would pass every check, and be created)
	if fi, err := os.Stat(absDir); err != nil {
		return nil, err
	} else if !fi.IsDir() {
		return nil, fmt.Errorf("%s is not a folder", absDir)
	}
	cfg := loadProjectConfig(absDir)
	modPath := readModulePath(absDir)

	res := &ProjectResult{
		RootDir:    absDir,
		ModulePath: modPath,
		Config:     cfg,
	}

	// Discover all `.lyng` files across configured source directories
	lynFiles, err := discoverLynFiles(absDir, cfg)
	if err != nil {
		return nil, err
	}

	// Include any overridden unsaved file not yet written to disk
	if len(overrides) > 0 {
		seen := make(map[string]bool, len(lynFiles))
		for _, f := range lynFiles {
			seen[f] = true
		}
		for ovPath := range overrides {
			if source.Is(ovPath) && !seen[ovPath] {
				lynFiles = append(lynFiles, ovPath)
				seen[ovPath] = true
			}
		}
		sort.Strings(lynFiles)
	}

	// Pass 1: Parse every .lyng file and build cross-file SymbolTable
	symTable := newProjectSymbolTable()
	res.symbols = symTable
	h := sha256.New()

	// Also scan non-test plain .go files in the project to extract struct json:"..." tags (F1-03)
	// and top-level Go function signatures (for lyn.Live return type inference).
	scanPlainGoPackages(absDir, modPath, overrides, symTable)

	for _, f := range lynFiles {
		var b []byte
		if ov, ok := overrides[f]; ok {
			b = []byte(ov)
		} else {
			b, err = os.ReadFile(f)
			if err != nil {
				return nil, err
			}
		}
		h.Write([]byte(f))
		h.Write(b)

		rel, _ := filepath.Rel(absDir, f)
		relSlash := filepath.ToSlash(rel)
		pkgDir := path.Dir(relSlash)
		pkgImport := modPath
		if pkgDir != "." && pkgDir != "" {
			if modPath != "" {
				pkgImport = modPath + "/" + pkgDir
			} else {
				pkgImport = pkgDir
			}
		}

		unit, _ := ParseUnit(relSlash, pkgImport, string(b))
		if unit != nil {
			res.Units = append(res.Units, unit)
			res.Errors = append(res.Errors, unit.Errors...)
			if unit.AST != nil {
				symTable.addUnit(unit)
			}
		}
	}
	res.Hash = hex.EncodeToString(h.Sum(nil))[:16]
	res.checkDeclaredTwice()
	reparseLynDotImports(res, symTable)

	// Pass 2a: Compile each file to discover cross-file RPC calls
	crossRPC := make(map[string]bool)
	firstPass := make([]*CompiledFile, 0, len(res.Units))
	for _, u := range res.Units {
		cf, _ := CompileUnit(u, symTable, nil)
		firstPass = append(firstPass, cf)
		for fqn := range cf.ServerCalls {
			if !cf.ServiceOnly[fqn] {
				crossRPC[fqn] = true
			}
		}
	}

	// Pass 2b: Recompile any file that exports an RPC function called from another file
	seenRPC := make(map[string]bool)
	for i, u := range res.Units {
		needsReemit := false
		for _, fn := range u.Functions {
			if crossRPC[fn.FQN] && (firstPass[i].ServerCalls[fn.FQN] == nil || firstPass[i].ServiceOnly[fn.FQN]) {
				needsReemit = true
			}
		}
		cf := firstPass[i]
		if needsReemit {
			cf, _ = CompileUnit(u, symTable, crossRPC)
		}
		res.Compiled = append(res.Compiled, cf)
		// Avoid duplicating parse errors already added in Pass 1
		if len(cf.Errors) > len(u.Errors) {
			res.Errors = append(res.Errors, cf.Errors[len(u.Errors):]...)
		}
		for fqn, fn := range cf.ServerCalls {
			if !seenRPC[fqn] {
				seenRPC[fqn] = true
				res.RPCFuncs = append(res.RPCFuncs, fn)
				svc := fn.Service
				if svc == "" {
					svc = fn.Directives.Service
				}
				res.ServerFuncs = append(res.ServerFuncs, ServerFuncEntry{
					FQN:     fn.FQN,
					Name:    fn.Name,
					File:    fn.File,
					Service: svc,
					Func:    fn,
				})
				if svc != "" {
					if res.Services == nil {
						res.Services = make(map[string][]string)
					}
					res.Services[svc] = append(res.Services[svc], fn.FQN)
				}
			}
		}
	}
	for svc := range res.Services {
		sort.Strings(res.Services[svc])
	}

	// Validate RPC function parameter types (must be JSON-safe)
	for _, fn := range res.RPCFuncs {
		for _, p := range fn.Params {
			if p.IsContext {
				continue
			}
			if !isJSONSafeType(p.Type) {
				res.Errors = append(res.Errors, NewError(fn.File, fn.Unit.Original, fn.Offset,
					fmt.Sprintf("server function %s() parameter %q has non-JSON type %q", fn.Name, p.Name, p.Type)))
			}
		}
	}

	// Pass 3: Discover File-Based Pages, Layouts, NotFound, and JSON Endpoints
	discoverRoutes(res)

	// Pass 4: Write all generated Go files strictly inside .lyn-cache/gen/ and build .lyn-cache/overlay.json
	// so user source directories stay 100% pure `.lyn` files (just like phpeir).
	if writeFiles && len(res.Errors) == 0 {
		cacheRel := cfg.Cache
		if cacheRel == "" {
			cacheRel = ".lyn-cache"
		}
		cacheDir := cacheRel
		if !filepath.IsAbs(cacheDir) {
			cacheDir = filepath.Join(absDir, cacheDir)
		}
		genDir := filepath.Join(cacheDir, "gen")
		if overlay := filepath.Join(cacheDir, "overlay.json"); cachefolder.Theirs(overlay) {
			return res, fmt.Errorf(`%s isn't one of Lyn's files, and Lyn would write over it: give "cache" in lyn.json a folder of its own`, overlay)
		}
		if err := os.MkdirAll(genDir, 0o755); err != nil {
			return res, err
		}

		overlayReplace := make(map[string]string)
		writtenGen := make(map[string]bool)

		for _, cf := range res.Compiled {
			relOut := filepath.FromSlash(cf.OutputGoFile)
			virtualPath := filepath.Join(absDir, relOut)
			diskPath := filepath.Join(genDir, relOut)
			if err := os.MkdirAll(filepath.Dir(diskPath), 0o755); err != nil {
				return res, err
			}
			code := RelocateLineDirectives(cf.GoCode, filepath.Join(absDir, filepath.FromSlash(cf.SourceFile)), diskPath)
			if err := writeIfChanged(diskPath, code); err != nil {
				return res, err
			}
			overlayReplace[virtualPath] = diskPath
			writtenGen[diskPath] = true
		}

		if len(res.Pages) > 0 || len(res.Endpoints) > 0 || len(res.Layouts) > 0 || res.NotFound != nil || len(res.Compiled) > 0 {
			appGen, err := generateAppWiring(res)
			if err != nil {
				return res, err
			}
			virtualApp := filepath.Join(absDir, "lyn_app_gen.go")
			diskApp := filepath.Join(genDir, "lyn_app_gen.go")
			if err := writeIfChanged(diskApp, appGen); err != nil {
				return res, err
			}
			overlayReplace[virtualApp] = diskApp
			writtenGen[diskApp] = true
		}

		// Remove stale generated files in .lyn-cache/gen/ (e.g. from deleted .lyn files). In another cache folder, gen/ can
		// be the app's own: only files that Lyn generated go there.
		real, _ := filepath.EvalSymlinks(cacheDir)
		lyns := filepath.Base(real) == cachefolder.Name
		_ = filepath.WalkDir(genDir, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			if strings.HasSuffix(d.Name(), ".go") && !writtenGen[p] && (lyns || source.IsGeneratedFile(p)) {
				_ = os.Remove(p)
			}
			return nil
		})

		overlayPath := filepath.Join(cacheDir, "overlay.json")
		overlayJSON, err := json.MarshalIndent(map[string]any{"Replace": overlayReplace}, "", "  ")
		if err != nil {
			return res, err
		}
		if err := writeIfChanged(overlayPath, string(overlayJSON)+"\n"); err != nil {
			return res, err
		}
		res.OverlayPath = overlayPath
	}

	if len(res.Errors) > 0 {
		return res, res.Errors[0]
	}
	return res, nil
}

func discoverRoutes(res *ProjectResult) {
	pagesRoots := findPagesRoots(res.Config)

	// Map dir -> Layout component
	layoutsByDir := make(map[string]*ComponentInfo)
	for _, u := range res.Units {
		fileDir := path.Dir(u.File)
		inPages, relDir := matchPagesDir(fileDir, pagesRoots)
		for _, comp := range u.Components {
			if inPages && comp.Name == "Layout" {
				if !comp.HasChildren {
					res.Errors = append(res.Errors, NewError(comp.File, u.Original, comp.Offset,
						"Layout component must accept a `children lyn.Node` parameter"))
				}
				layoutsByDir[relDir] = comp
				res.Layouts = append(res.Layouts, comp)
			}
		}
	}

	seenPagePatterns := make(map[string]*ComponentInfo)
	seenEndpoints := make(map[string]*FuncInfo)

	for _, u := range res.Units {
		fileDir := path.Dir(u.File)
		inPages, relDir := matchPagesDir(fileDir, pagesRoots)

		// Collect applicable layouts from outermost ("") down to relDir
		var layouts []*ComponentInfo
		if inPages {
			cur := ""
			if l, ok := layoutsByDir[""]; ok {
				layouts = append(layouts, l)
			}
			if relDir != "" && relDir != "." {
				for _, seg := range strings.Split(relDir, "/") {
					if cur == "" {
						cur = seg
					} else {
						cur += "/" + seg
					}
					if l, ok := layoutsByDir[cur]; ok {
						layouts = append(layouts, l)
					}
				}
			}
		}

		for _, comp := range u.Components {
			if guard := comp.Directives.guardsRequests(); guard != "" && (comp.Directives.Route == "" || inPages) {
				// These run before a page is rendered, so they only work on the page itself.
				what := ""
				switch {
				case inPages && (comp.Name == "Layout" || comp.Name == "NotFound"):
					what = comp.Name + " is not a page of its own"
				case !inPages:
					what = comp.Name + " is a component, not a page"
				}
				if what != "" {
					res.Errors = append(res.Errors, NewError(comp.File, u.Original, comp.Offset,
						fmt.Sprintf("%s has no effect here: %s", guard, what),
						"Put it on each page that needs it, or use //lyn:permission, which works on every component."))
				}
			}
			if inPages && comp.Name == "Layout" {
				continue
			}
			if inPages && comp.Name == "NotFound" {
				res.NotFound = &DiscoveredPage{
					Component:  comp,
					Layouts:    layouts,
					IsNotFound: true,
				}
				continue
			}
			if !inPages && comp.Directives.Route == "" {
				continue
			}

			pattern := comp.Directives.Route
			if pattern == "" {
				pattern = buildFileBasedRoute(relDir, comp.Name, comp.Params)
			} else {
				// Validate route `{param}` placeholders match component params
				validateRouteParams(pattern, comp.Params, comp.File, u.Original, comp.Offset, &res.Errors)
			}

			for _, p := range comp.Params {
				if p.IsContext || p.IsNode || p.IsHandler || pageParamTypes[p.Type] {
					continue
				}
				res.Errors = append(res.Errors, NewError(comp.File, u.Original, comp.Offset,
					fmt.Sprintf("page %s: parameter %q has type %s, but page parameters come from the URL path", comp.Name, p.Name, p.Type),
					"Use string, int, int64, float64 or bool, and parse anything else in the page (query values: lyn.Query, lyn.QueryInt)."))
			}

			if prev, dup := seenPagePatterns[pattern]; dup && prev.FQN == comp.FQN {
				continue // the same component in two files: checkDeclaredTwice has said so
			} else if dup {
				res.Errors = append(res.Errors, NewError(comp.File, u.Original, comp.Offset,
					fmt.Sprintf("duplicate page route %q (already handled by %s)", pattern, prev.FQN)))
			} else {
				seenPagePatterns[pattern] = comp
			}

			res.Pages = append(res.Pages, DiscoveredPage{
				Component: comp,
				Pattern:   pattern,
				Layouts:   layouts,
			})
		}

		// JSON Endpoints (`//lyn:route ...` on plain functions)
		for _, fn := range u.Functions {
			if fn.Directives.Route == "" {
				continue
			}
			method := fn.Directives.Method
			if method == "" {
				method = "GET"
			}
			pattern := fn.Directives.Route
			validateRouteParams(pattern, fn.Params, fn.File, u.Original, fn.Offset, &res.Errors)
			for _, p := range fn.Params {
				if elem, ok := strings.CutPrefix(p.Type, "..."); ok {
					res.Errors = append(res.Errors, NewError(fn.File, u.Original, fn.Offset,
						fmt.Sprintf("JSON endpoint %s: variadic parameter %q is not supported", fn.Name, p.Name),
						fmt.Sprintf("Use a slice parameter instead: %s []%s", p.Name, elem)))
				}
			}

			key := method + " " + pattern
			if prev, dup := seenEndpoints[key]; dup {
				res.Errors = append(res.Errors, NewError(fn.File, u.Original, fn.Offset,
					fmt.Sprintf("duplicate JSON endpoint %s (already handled by %s)", key, prev.FQN)))
			} else {
				seenEndpoints[key] = fn
			}
			res.Endpoints = append(res.Endpoints, DiscoveredEndpoint{
				Func:    fn,
				Method:  method,
				Pattern: pattern,
			})
		}
	}

	sort.Slice(res.Pages, func(i, j int) bool { return res.Pages[i].Pattern < res.Pages[j].Pattern })
	sort.Slice(res.Endpoints, func(i, j int) bool {
		if res.Endpoints[i].Pattern != res.Endpoints[j].Pattern {
			return res.Endpoints[i].Pattern < res.Endpoints[j].Pattern
		}
		return res.Endpoints[i].Method < res.Endpoints[j].Method
	})
}

// pageParamTypes are the parameter types the generated page wiring parses from URL path segments.
var pageParamTypes = map[string]bool{"string": true, "int": true, "int64": true, "float64": true, "bool": true}

func validateRouteParams(pattern string, params []ParamInfo, file, src string, offset int, errs *[]*CompileError) {
	paramSet := make(map[string]bool)
	for _, p := range params {
		if !p.IsContext && !p.IsNode {
			paramSet[p.Name] = true
		}
	}
	for _, seg := range strings.Split(strings.Trim(pattern, "/"), "/") {
		if strings.HasPrefix(seg, "{") && strings.HasSuffix(seg, "}") {
			name := seg[1 : len(seg)-1]
			if !paramSet[name] {
				*errs = append(*errs, NewError(file, src, offset,
					fmt.Sprintf("route %q has path parameter {%s}, but function has no matching parameter %q", pattern, name, name)))
			}
		}
	}
}

func buildFileBasedRoute(relDir, compName string, params []ParamInfo) string {
	var segs []string
	if relDir != "" && relDir != "." {
		for _, s := range strings.Split(relDir, "/") {
			segs = append(segs, toKebabCase(s))
		}
	}
	if compName != "Index" {
		segs = append(segs, toKebabCase(compName))
	}
	for _, p := range params {
		if !p.IsContext && !p.IsNode && !p.IsHandler {
			segs = append(segs, "{"+p.Name+"}")
		}
	}
	if len(segs) == 0 {
		return "/"
	}
	return "/" + strings.Join(segs, "/")
}

func toKebabCase(s string) string {
	var out strings.Builder
	for i, r := range s {
		if unicode.IsUpper(r) {
			if i > 0 && s[i-1] != '-' && s[i-1] != '_' {
				out.WriteByte('-')
			}
			out.WriteRune(unicode.ToLower(r))
		} else if r == '_' {
			out.WriteByte('-')
		} else {
			out.WriteRune(r)
		}
	}
	return out.String()
}

func generateAppWiring(res *ProjectResult) (string, error) {
	// Collect unique package imports and assign clean aliases (pkg0, pkg1, ...)
	pkgAliases := make(map[string]string)
	var pkgOrder []string
	needAlias := func(pkgImport string) string {
		if pkgImport == "" || pkgImport == res.ModulePath {
			return ""
		}
		if a, ok := pkgAliases[pkgImport]; ok {
			return a
		}
		a := fmt.Sprintf("lynpkg%d", len(pkgOrder))
		pkgAliases[pkgImport] = a
		pkgOrder = append(pkgOrder, pkgImport)
		return a
	}

	// Ensure all compiled packages are imported (so their init() component & RPC registrations run!)
	for _, cf := range res.Compiled {
		needAlias(cf.PkgImport)
	}

	needStrconv := false
	needContext := false
	needURL := false
	needJSON := false
	needHTTP := false

	var regBuf strings.Builder

	// 1. Register layouts
	for _, l := range res.Layouts {
		alias := needAlias(l.PkgImport)
		fnRef := qualRef(alias, l.Name+"__lyn")
		regBuf.WriteString(fmt.Sprintf("\tlyn.RegisterLayout(%q, func(rc *lyn.RenderContext, children lyn.Node) lyn.Node {\n\t\treturn %s(rc, children)\n\t})\n",
			l.FQN, fnRef))
	}

	// 2. Register pages
	for _, p := range res.Pages {
		alias := needAlias(p.Component.PkgImport)
		fnRef := qualRef(alias, p.Component.Name+"__lyn")
		layoutNames := make([]string, len(p.Layouts))
		for i, l := range p.Layouts {
			layoutNames[i] = strconv.Quote(l.FQN)
		}
		paramMeta := make([]string, 0, len(p.Component.Params))
		var argExprs []string
		argExprs = append(argExprs, "rc")
		var parseLines strings.Builder

		for idx, pm := range p.Component.Params {
			if pm.IsNode || pm.IsHandler {
				continue
			}
			paramMeta = append(paramMeta, fmt.Sprintf("{Name: %q, Type: %q}", pm.Name, pm.Type))
			vName := fmt.Sprintf("p%d", idx)
			switch pm.Type {
			case "int":
				needStrconv = true
				parseLines.WriteString(fmt.Sprintf("\t\t\t%s, _ := strconv.Atoi(params[%q])\n", vName, pm.Name))
			case "int64":
				needStrconv = true
				parseLines.WriteString(fmt.Sprintf("\t\t\t%s, _ := strconv.ParseInt(params[%q], 10, 64)\n", vName, pm.Name))
			case "float64":
				needStrconv = true
				parseLines.WriteString(fmt.Sprintf("\t\t\t%s, _ := strconv.ParseFloat(params[%q], 64)\n", vName, pm.Name))
			case "bool":
				needStrconv = true
				parseLines.WriteString(fmt.Sprintf("\t\t\t%s, _ := strconv.ParseBool(params[%q])\n", vName, pm.Name))
			default:
				parseLines.WriteString(fmt.Sprintf("\t\t\t%s := params[%q]\n", vName, pm.Name))
			}
			argExprs = append(argExprs, vName)
		}

		extra := emitDirectiveFields(p.Component.Directives)
		regBuf.WriteString(fmt.Sprintf("\tlyn.RegisterPage(lyn.PageRoute{\n\t\tComponent: %q,\n\t\tSourceFile: %q,\n\t\tPattern: %q,\n\t\tParams: []lyn.ParamMeta{%s},\n\t\tLayouts: []string{%s},\n%s\t\tRender: func(rc *lyn.RenderContext, params map[string]string) lyn.Node {\n%s\t\t\treturn %s(%s)\n\t\t},\n\t})\n",
			p.Component.FQN, p.Component.File, p.Pattern, strings.Join(paramMeta, ", "), strings.Join(layoutNames, ", "), extra, parseLines.String(), fnRef, strings.Join(argExprs, ", ")))
	}

	// 3. Register NotFound
	if res.NotFound != nil {
		nf := res.NotFound
		alias := needAlias(nf.Component.PkgImport)
		fnRef := qualRef(alias, nf.Component.Name+"__lyn")
		layoutNames := make([]string, len(nf.Layouts))
		for i, l := range nf.Layouts {
			layoutNames[i] = strconv.Quote(l.FQN)
		}
		regBuf.WriteString(fmt.Sprintf("\tlyn.RegisterNotFound(lyn.PageRoute{\n\t\tComponent: %q,\n\t\tSourceFile: %q,\n\t\tLayouts: []string{%s},\n\t\tRender: func(rc *lyn.RenderContext, _ map[string]string) lyn.Node {\n\t\t\treturn %s(rc)\n\t\t},\n\t})\n",
			nf.Component.FQN, nf.Component.File, strings.Join(layoutNames, ", "), fnRef))
	}

	// Helper to rewrite endpoint parameter types into `lyn_app_gen.go`'s package main import namespace (F1-05)
	rewriteEndpointType := func(typeStr string, fn *FuncInfo) string {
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
				return "[" + types.ExprString(t.Len) + "]" + walk(t.Elt)
			case *ast.MapType:
				return "map[" + walk(t.Key) + "]" + walk(t.Value)
			case *ast.IndexExpr:
				// Generic instantiation: Page[Item] -> lynpkg0.Page[lynpkg0.Item] (F1-05)
				return walk(t.X) + "[" + walk(t.Index) + "]"
			case *ast.IndexListExpr:
				args := make([]string, len(t.Indices))
				for i, a := range t.Indices {
					args[i] = walk(a)
				}
				return walk(t.X) + "[" + strings.Join(args, ", ") + "]"
			case *ast.ParenExpr:
				return "(" + walk(t.X) + ")"
			case *ast.SelectorExpr:
				pkgIdent, ok := t.X.(*ast.Ident)
				if !ok {
					return types.ExprString(t)
				}
				impPath := ""
				if fn != nil && fn.Unit != nil {
					impPath = fn.Unit.Imports[pkgIdent.Name]
				}
				switch impPath {
				case "":
					return pkgIdent.Name + "." + t.Sel.Name
				case "github.com/lynjsx/lyn-go/lyn":
					return "lyn." + t.Sel.Name
				case "context":
					needContext = true
					return "context." + t.Sel.Name
				case "encoding/json":
					needJSON = true
					return "json." + t.Sel.Name
				case "net/http":
					needHTTP = true
					return "http." + t.Sel.Name
				case "net/url":
					needURL = true
					return "url." + t.Sel.Name
				default:
					return qualRef(needAlias(impPath), t.Sel.Name)
				}
			case *ast.Ident:
				if isPredeclaredGoType(t.Name) {
					return t.Name
				}
				if fn != nil && fn.PkgImport != "" && fn.PkgImport != res.ModulePath {
					return qualRef(needAlias(fn.PkgImport), t.Name)
				}
				return t.Name
			default:
				// interface{}, struct{...}, func(...), chan T: no package-level names to rewrite
				return types.ExprString(n)
			}
		}
		return walk(expr)
	}

	// 4. Register JSON Endpoints
	for _, ep := range res.Endpoints {
		needContext = true
		needURL = true
		alias := needAlias(ep.Func.PkgImport)
		fnRef := qualRef(alias, ep.Func.Name)
		pathParamsSet := make(map[string]bool)
		for _, seg := range strings.Split(strings.Trim(ep.Pattern, "/"), "/") {
			if strings.HasPrefix(seg, "{") && strings.HasSuffix(seg, "}") {
				pathParamsSet[seg[1:len(seg)-1]] = true
			}
		}

		// Pre-classify parameters: context, path, uploaded file, or JSON body
		isBodyMethod := ep.Method == "POST" || ep.Method == "PUT" || ep.Method == "PATCH"
		rewrittenTypes := make([]string, len(ep.Func.Params))
		isUploadFlags := make([]bool, len(ep.Func.Params))
		hasAnyUpload := false
		var bodyParamIdxs []int
		for idx, pm := range ep.Func.Params {
			if pm.IsContext {
				continue
			}
			rt := rewriteEndpointType(pm.Type, ep.Func)
			rewrittenTypes[idx] = rt
			isUp := pm.IsUploadedFile || rt == "*lyn.UploadedFile"
			isUploadFlags[idx] = isUp
			if isUp {
				hasAnyUpload = true
			}
			if isBodyMethod && !pathParamsSet[pm.Name] && !isUp {
				bodyParamIdxs = append(bodyParamIdxs, idx)
			}
		}

		singleStructBodyIdx := -1
		if len(bodyParamIdxs) == 1 && isStructBodyParam(ep.Func.Params[bodyParamIdxs[0]].Type) {
			singleStructBodyIdx = bodyParamIdxs[0]
		}

		var parseLines strings.Builder
		var callArgs []string
		var paramMeta []string
		if len(bodyParamIdxs) > 0 && singleStructBodyIdx < 0 {
			needJSON = true
			needHTTP = true
			parseLines.WriteString("\t\t\tvar bodyMap map[string]json.RawMessage\n")
			parseLines.WriteString("\t\t\tif len(body) > 0 {\n\t\t\t\tif err := json.Unmarshal(body, &bodyMap); err != nil {\n\t\t\t\t\treturn nil, lyn.NewRpcError(\"Invalid JSON body\", http.StatusBadRequest)\n\t\t\t\t}\n\t\t\t}\n")
		}

		for idx, pm := range ep.Func.Params {
			if pm.IsContext {
				callArgs = append(callArgs, "ctx")
				continue
			}
			paramMeta = append(paramMeta, fmt.Sprintf("{Name: %q, Type: %q}", pm.Name, pm.Type))
			vName := fmt.Sprintf("a%d", idx)
			if isUploadFlags[idx] {
				needHTTP = true
				okName := fmt.Sprintf("ok%d", idx)
				parseLines.WriteString(fmt.Sprintf("\t\t\t%s, %s := lyn.UploadedFileFromContext(ctx, %q)\n", vName, okName, pm.Name))
				parseLines.WriteString(fmt.Sprintf("\t\t\tif !%s {\n\t\t\t\treturn nil, lyn.NewRpcError(%q, http.StatusBadRequest)\n\t\t\t}\n",
					okName, fmt.Sprintf("Missing uploaded file %q", pm.Name)))
			} else if pathParamsSet[pm.Name] || !isBodyMethod {
				srcExpr := fmt.Sprintf("pathParams[%q]", pm.Name)
				if !pathParamsSet[pm.Name] {
					srcExpr = fmt.Sprintf("query.Get(%q)", pm.Name)
				}
				switch pm.Type {
				case "int":
					needStrconv = true
					parseLines.WriteString(fmt.Sprintf("\t\t\t%s, _ := strconv.Atoi(%s)\n", vName, srcExpr))
				case "int64":
					needStrconv = true
					parseLines.WriteString(fmt.Sprintf("\t\t\t%s, _ := strconv.ParseInt(%s, 10, 64)\n", vName, srcExpr))
				case "float64":
					needStrconv = true
					parseLines.WriteString(fmt.Sprintf("\t\t\t%s, _ := strconv.ParseFloat(%s, 64)\n", vName, srcExpr))
				case "bool":
					needStrconv = true
					parseLines.WriteString(fmt.Sprintf("\t\t\t%s, _ := strconv.ParseBool(%s)\n", vName, srcExpr))
				default:
					parseLines.WriteString(fmt.Sprintf("\t\t\t%s := %s\n", vName, srcExpr))
				}
			} else if idx == singleStructBodyIdx {
				needJSON = true
				parseLines.WriteString(fmt.Sprintf("\t\t\tvar %s %s\n", vName, rewrittenTypes[idx]))
				parseLines.WriteString("\t\t\tif len(body) > 0 {\n")
				// F1-06: the body is the struct itself; a `{"<param>": {...}}` envelope is unwrapped only
				// when the struct can't itself have a field with that JSON key (decided here, statically).
				known, has := res.symbols.structHasJSONKey(canonType(pm.Type, unitImports(ep.Func), ep.Func.PkgImport), pm.Name, 0)
				switch {
				case known && has:
					parseLines.WriteString(fmt.Sprintf("\t\t\t\tif err := json.Unmarshal(body, &%s); err != nil {\n\t\t\t\t\treturn nil, lyn.InvalidBodyError(\"\", err)\n\t\t\t\t}\n", vName))
				default:
					needHTTP = true
					parseLines.WriteString("\t\t\t\tvar bodyMap map[string]json.RawMessage\n")
					parseLines.WriteString("\t\t\t\tif err := json.Unmarshal(body, &bodyMap); err != nil {\n\t\t\t\t\treturn nil, lyn.NewRpcError(\"Invalid JSON body\", http.StatusBadRequest)\n\t\t\t\t}\n")
					parseLines.WriteString(fmt.Sprintf("\t\t\t\tif raw, ok := bodyMap[%q]; ok && len(bodyMap) == 1 {\n\t\t\t\t\tif err := json.Unmarshal(raw, &%s); err != nil {\n\t\t\t\t\t\treturn nil, lyn.InvalidBodyError(%q, err)\n\t\t\t\t\t}\n\t\t\t\t} else if err := json.Unmarshal(body, &%s); err != nil {\n\t\t\t\t\treturn nil, lyn.InvalidBodyError(\"\", err)\n\t\t\t\t}\n", pm.Name, vName, pm.Name, vName))
				}
				parseLines.WriteString("\t\t\t}\n")
			} else {
				needJSON = true
				needHTTP = true
				parseLines.WriteString(fmt.Sprintf("\t\t\tvar %s %s\n", vName, rewrittenTypes[idx]))
				parseLines.WriteString(fmt.Sprintf("\t\t\tif raw, ok := bodyMap[%q]; ok {\n\t\t\t\tif err := json.Unmarshal(raw, &%s); err != nil {\n\t\t\t\t\treturn nil, lyn.InvalidBodyError(%q, err)\n\t\t\t\t}\n\t\t\t}", pm.Name, vName, pm.Name))
				if hasAnyUpload {
					fvName := fmt.Sprintf("fv%d", idx)
					parseLines.WriteString(fmt.Sprintf(" else if %s, ok := lyn.FormValueFromContext(ctx, %q); ok {\n", fvName, pm.Name))
					switch pm.Type {
					case "int":
						needStrconv = true
						parseLines.WriteString(fmt.Sprintf("\t\t\t\t%s, _ = strconv.Atoi(%s)\n", vName, fvName))
					case "int64":
						needStrconv = true
						parseLines.WriteString(fmt.Sprintf("\t\t\t\t%s, _ = strconv.ParseInt(%s, 10, 64)\n", vName, fvName))
					case "float64":
						needStrconv = true
						parseLines.WriteString(fmt.Sprintf("\t\t\t\t%s, _ = strconv.ParseFloat(%s, 64)\n", vName, fvName))
					case "bool":
						needStrconv = true
						parseLines.WriteString(fmt.Sprintf("\t\t\t\t%s, _ = strconv.ParseBool(%s)\n", vName, fvName))
					case "string":
						parseLines.WriteString(fmt.Sprintf("\t\t\t\t%s = %s\n", vName, fvName))
					default:
						parseLines.WriteString(fmt.Sprintf("\t\t\t\t_ = json.Unmarshal([]byte(%s), &%s)\n", fvName, vName))
					}
					parseLines.WriteString("\t\t\t}\n")
				} else {
					parseLines.WriteString("\n")
				}
			}
			callArgs = append(callArgs, vName)
		}

		call := fmt.Sprintf("%s(%s)", fnRef, strings.Join(callArgs, ", "))
		var retStmt string
		switch len(ep.Func.ReturnTypes) {
		case 0:
			retStmt = fmt.Sprintf("\t\t\t%s\n\t\t\treturn nil, nil\n", call)
		case 1:
			if ep.Func.ReturnTypes[0] == "error" {
				retStmt = fmt.Sprintf("\t\t\treturn nil, %s\n", call)
			} else {
				retStmt = fmt.Sprintf("\t\t\treturn %s, nil\n", call)
			}
		default:
			retStmt = fmt.Sprintf("\t\t\treturn %s\n", call)
		}

		extra := emitEndpointDirectiveFields(ep.Func.Directives)
		regBuf.WriteString(fmt.Sprintf("\tlyn.RegisterEndpoint(lyn.EndpointRoute{\n\t\tName: %q,\n\t\tSourceFile: %q,\n\t\tMethod: %q,\n\t\tPattern: %q,\n\t\tParams: []lyn.ParamMeta{%s},\n%s\t\tHandle: func(ctx context.Context, pathParams map[string]string, query url.Values, body []byte) (any, error) {\n\t\t\t_, _, _, _ = ctx, pathParams, query, body\n%s%s\t\t},\n\t})\n",
			ep.Func.FQN, ep.Func.File, ep.Method, ep.Pattern, strings.Join(paramMeta, ", "), extra, parseLines.String(), retStmt))
	}

	// Build imports
	var out strings.Builder
	out.WriteString("// Code generated by lyn; DO NOT EDIT.\n\npackage main\n\nimport (\n")
	if needContext {
		out.WriteString("\t\"context\"\n")
	}
	if needJSON {
		out.WriteString("\t\"encoding/json\"\n")
	}
	if needHTTP {
		out.WriteString("\t\"net/http\"\n")
	}
	if needURL {
		out.WriteString("\t\"net/url\"\n")
	}
	if needStrconv {
		out.WriteString("\t\"strconv\"\n")
	}
	if regBuf.Len() > 0 {
		out.WriteString("\t\"github.com/lynjsx/lyn-go/lyn\"\n")
	}
	for _, imp := range pkgOrder {
		alias := pkgAliases[imp]
		// Check whether alias is explicitly referenced in regBuf; if not, blank-import to trigger init()
		if strings.Contains(regBuf.String(), alias+".") {
			out.WriteString(fmt.Sprintf("\t%s %q\n", alias, imp))
		} else {
			out.WriteString(fmt.Sprintf("\t_ %q\n", imp))
		}
	}
	out.WriteString(")\n\n")
	if regBuf.Len() > 0 {
		out.WriteString("func init() {\n")
		out.WriteString(regBuf.String())
		out.WriteString("}\n")
	}

	formatted, err := format.Source([]byte(out.String()))
	if err != nil {
		return out.String(), fmt.Errorf("failed to format lyn_app_gen.go: %v\n%s", err, out.String())
	}
	return string(formatted), nil
}

func emitDirectiveFields(d Directives) string {
	var b strings.Builder
	if d.Auth != nil {
		b.WriteString(fmt.Sprintf("\t\tAuth: &lyn.AuthMeta{Required: %v, Ability: %q, Redirect: %q},\n",
			d.Auth.Required, d.Auth.Ability, d.Auth.Redirect))
	}
	if len(d.Permissions) > 0 {
		b.WriteString(fmt.Sprintf("\t\tPermissions: %s,\n", emitPermissionsSliceLiteral(d.Permissions)))
	}
	if d.RateLimit != nil {
		b.WriteString(fmt.Sprintf("\t\tRateLimit: &lyn.RateLimitMeta{Max: %d, DecaySeconds: %d, Key: %q},\n",
			d.RateLimit.Max, d.RateLimit.DecaySeconds, d.RateLimit.Key))
	}
	if len(d.Middleware) > 0 {
		mws := make([]string, len(d.Middleware))
		for i, m := range d.Middleware {
			mws[i] = strconv.Quote(m)
		}
		b.WriteString(fmt.Sprintf("\t\tMiddleware: []string{%s},\n", strings.Join(mws, ", ")))
	}
	return b.String()
}

func emitEndpointDirectiveFields(d Directives) string {
	var b strings.Builder
	if d.Description != "" {
		b.WriteString(fmt.Sprintf("\t\tDescription: %q,\n", d.Description))
	}
	b.WriteString(emitDirectiveFields(d))
	if d.Admin != nil {
		b.WriteString(fmt.Sprintf("\t\tAdmin: %s,\n", emitAdminMetaLiteral(d.Admin)))
	}
	return b.String()
}

func qualRef(alias, name string) string {
	if alias == "" {
		return name
	}
	return alias + "." + name
}

func loadProjectConfig(dir string) lyn.ProjectConfig {
	cfg := lyn.ProjectConfig{
		Sources:    lyn.SourceDirs{"ui": ""},
		Cache:      ".lyn-cache",
		Navigation: "spa",
		PublicDir:  "public",
	}
	parsed, _ := lyn.ReadProjectConfig(filepath.Join(dir, "lyn.json")) // FromConfig reports a broken one
	defaults := cfg
	cfg = parsed
	if len(cfg.Sources) == 0 {
		cfg.Sources = defaults.Sources
	}
	if cfg.Cache == "" {
		cfg.Cache = defaults.Cache
	}
	if cfg.Navigation == "" {
		cfg.Navigation = defaults.Navigation
	}
	if cfg.PublicDir == "" {
		cfg.PublicDir = defaults.PublicDir
	}
	return cfg
}

func readModulePath(dir string) string {
	b, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "module ") {
			return strings.TrimSpace(strings.TrimPrefix(line, "module "))
		}
	}
	return ""
}

// checkDeclaredTwice reports a component or function that two source files of a package declare, such as card.lyng and
// card.lgo after a copy instead of a rename. Go would say so too, but only once the app is built.
func (res *ProjectResult) checkDeclaredTwice() {
	type decl struct{ pkg, name string }
	first := map[decl]string{}
	check := func(u *SourceUnit, name string, offset int) {
		if name == "init" || name == "_" {
			return
		}
		d := decl{u.PkgImport, name}
		if other, ok := first[d]; ok && other != u.File {
			res.Errors = append(res.Errors, NewError(u.File, u.Original, offset,
				fmt.Sprintf("%s is already declared in %s.", name, other), "Rename one of them, or delete the file you don't need."))
			return
		}
		first[d] = u.File
	}
	for _, u := range res.Units {
		for _, c := range u.Components {
			check(u, c.Name, c.Offset)
		}
		for _, f := range u.Functions {
			check(u, f.Name, f.Offset)
		}
	}
}

func discoverLynFiles(root string, cfg lyn.ProjectConfig) ([]string, error) {
	seen := make(map[string]bool)
	var files []string
	var dirs []string
	for srcDir := range cfg.Sources {
		dirs = append(dirs, filepath.Join(root, srcDir))
	}
	if len(dirs) == 0 {
		dirs = []string{root}
	}
	sort.Strings(dirs)
	for _, d := range dirs {
		if _, err := os.Stat(d); os.IsNotExist(err) {
			continue
		}
		err := filepath.WalkDir(d, func(p string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				name := entry.Name()
				if strings.HasPrefix(name, ".") || name == "node_modules" || name == "vendor" {
					return filepath.SkipDir
				}
				return nil
			}
			if source.Is(entry.Name()) && !seen[p] {
				seen[p] = true
				files = append(files, p)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	sort.Strings(files)
	return files, nil
}

func findPagesRoots(cfg lyn.ProjectConfig) []string {
	if cfg.NoPages {
		return nil
	}
	if cfg.Pages != "" {
		return []string{strings.Trim(filepath.ToSlash(cfg.Pages), "/")}
	}
	var roots []string
	for srcDir := range cfg.Sources {
		s := strings.Trim(filepath.ToSlash(srcDir), "/")
		if s == "" || s == "." {
			roots = append(roots, "pages", "Pages")
		} else {
			roots = append(roots, s+"/pages", s+"/Pages")
		}
	}
	return roots
}

func matchPagesDir(fileDir string, roots []string) (bool, string) {
	fileDir = strings.Trim(filepath.ToSlash(fileDir), "/")
	for _, r := range roots {
		if fileDir == r {
			return true, ""
		}
		if strings.HasPrefix(fileDir, r+"/") {
			return true, strings.TrimPrefix(fileDir, r+"/")
		}
	}
	return false, ""
}

func isJSONSafeType(t string) bool {
	t = strings.TrimSpace(t)
	if strings.HasPrefix(t, "chan ") || strings.HasPrefix(t, "<-chan") || strings.HasPrefix(t, "chan<-") || strings.HasPrefix(t, "func(") {
		return false
	}
	return true
}

func writeIfChanged(path, content string) error {
	if prev, err := os.ReadFile(path); err == nil && string(prev) == content {
		return nil
	}
	return os.WriteFile(path, []byte(content), 0o644)
}

func isStructBodyParam(typeStr string) bool {
	t := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(typeStr), "*"))
	if t == "" || isPredeclaredGoType(t) || t == "interface{}" {
		return false
	}
	if strings.HasPrefix(t, "[") || strings.HasPrefix(t, "map[") || strings.HasPrefix(t, "func(") || strings.HasPrefix(t, "chan ") || strings.HasPrefix(t, "<-chan") {
		return false
	}
	return true
}

// scanPlainGoPackages parses non-test plain .go files inside absDir (using go/parser with SkipObjectResolution)
// to populate struct json:"..." tag mappings (F1-03) and top-level Go function signatures.
func scanPlainGoPackages(absDir, modPath string, overrides map[string]string, symTable *ProjectSymbolTable) {
	var goFiles []string
	seen := make(map[string]bool)
	_ = filepath.WalkDir(absDir, func(p string, entry fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if entry.IsDir() {
			name := entry.Name()
			if p != absDir && (strings.HasPrefix(name, ".") || name == "node_modules" || name == "vendor" || name == "testdata" || name == "dist") {
				return filepath.SkipDir
			}
			return nil
		}
		name := entry.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") || strings.HasSuffix(name, "_lyn.go") || name == "lyn_app_gen.go" {
			return nil
		}
		seen[p] = true
		goFiles = append(goFiles, p)
		return nil
	})
	for ovPath := range overrides {
		if strings.HasSuffix(ovPath, ".go") && !strings.HasSuffix(ovPath, "_test.go") && !strings.HasSuffix(ovPath, "_lyn.go") && !seen[ovPath] {
			seen[ovPath] = true
			goFiles = append(goFiles, ovPath)
		}
	}
	sort.Strings(goFiles)

	for _, f := range goFiles {
		var src []byte
		if ov, ok := overrides[f]; ok {
			src = []byte(ov)
		} else {
			var err error
			src, err = os.ReadFile(f)
			if err != nil {
				continue
			}
		}
		fset := token.NewFileSet()
		astFile, err := parser.ParseFile(fset, f, src, parser.SkipObjectResolution)
		if err != nil {
			continue
		}
		symTable.addStructFields(extractStructFieldsFromAST(astFile))

		rel, err := filepath.Rel(absDir, f)
		if err != nil {
			continue
		}
		pkgDir := path.Dir(filepath.ToSlash(rel))
		pkgImport := modPath
		if pkgDir != "." && pkgDir != "" {
			if modPath != "" {
				pkgImport = modPath + "/" + pkgDir
			} else {
				pkgImport = pkgDir
			}
		}
		srcStr := string(src)
		imports := make(map[string]string)
		for _, imp := range astFile.Imports {
			impPath := strings.Trim(imp.Path.Value, `"`)
			alias := path.Base(impPath)
			if imp.Name != nil {
				alias = imp.Name.Name
			}
			imports[alias] = impPath
		}
		symTable.addStructs(extractStructs(astFile, srcStr, fset, imports, pkgImport))
		symTable.declare(pkgImport, astFile)
		for _, decl := range astFile.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Recv != nil {
				continue
			}
			if symTable.PlainGoFuncs[pkgImport] == nil {
				symTable.PlainGoFuncs[pkgImport] = make(map[string]*FuncInfo)
			}
			symTable.PlainGoFuncs[pkgImport][fd.Name.Name] = &FuncInfo{
				Name:        fd.Name.Name,
				PkgImport:   pkgImport,
				ReturnTypes: extractReturnTypes(fd, fset, srcStr),
			}
		}
	}
}

func unitImports(fn *FuncInfo) map[string]string {
	if fn == nil || fn.Unit == nil {
		return nil
	}
	return fn.Unit.Imports
}
