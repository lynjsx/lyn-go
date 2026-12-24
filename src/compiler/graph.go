package compiler

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Graph is the component graph Lyn Studio draws (GET /_lyn/studio/api/graph): every component with its props,
// the components it renders (and the props it passes them), the pages and layouts, and the shared contexts
// (lyn.Context) each component reads or writes. Every Lyn port answers it in this shape.
type Graph struct {
	Components []GraphComponent `json:"components"`
	Contexts   []GraphContext   `json:"contexts"`
	Problems   []GraphProblem   `json:"problems"`
}

// GraphComponent is one component of the project.
type GraphComponent struct {
	ID       string            `json:"id"`   // import path + "." + name, as the compiler tells components apart
	Name     string            `json:"name"` // the function's name
	File     string            `json:"file"` // relative to the project root
	Line     int               `json:"line"`
	Kind     string            `json:"kind"`  // page, layout or component
	Route    *string           `json:"route"` // a page's path (null for the NotFound page)
	Layouts  []string          `json:"layouts"`
	Props    []GraphProp       `json:"props"`
	Renders  []GraphRender     `json:"renders"`
	Contexts []GraphContextUse `json:"contexts"`
}

// GraphProp is a parameter of a component, in declaration order.
type GraphProp struct {
	Name     string  `json:"name"`
	Type     string  `json:"type"`
	Required bool    `json:"required"` // false for children, handlers and props //lyn:optional names
	Default  *string `json:"default"`  // Go parameters have no default: always null
}

// GraphRender is one component tag in a component's markup.
type GraphRender struct {
	Component *string  `json:"component"` // the id it resolves to, or null
	Tag       string   `json:"tag"`
	Props     []string `json:"props"`
	Line      int      `json:"line"`
}

// GraphContextUse is a context a component declares with lyn.Context.
type GraphContextUse struct {
	ID       string `json:"id"`
	Key      string `json:"key"`
	Kind     string `json:"kind"`
	Access   string `json:"access"` // write when the component assigns to it, else read
	Variable string `json:"variable,omitempty"`
}

// GraphContext is one context of the project, with who reads and who writes it.
type GraphContext struct {
	ID      string   `json:"id"`
	Key     string   `json:"key"`
	Kind    string   `json:"kind"`
	Default *string  `json:"default"`
	Readers []string `json:"readers"`
	Writers []string `json:"writers"`
}

// GraphProblem is a file the graph couldn't read.
type GraphProblem struct {
	File    string `json:"file"`
	Line    int    `json:"line"`
	Message string `json:"message"`
}

// Graph builds the component graph from the compiler's own parse: the analyzed components, the project symbol
// table that resolves their tags, and the routes and layouts discovered from the pages. Files that couldn't be
// parsed are listed in Problems; the rest is still drawn.
func (res *ProjectResult) Graph() *Graph {
	g := &Graph{Components: []GraphComponent{}, Contexts: []GraphContext{}, Problems: []GraphProblem{}}
	if res == nil {
		return g
	}
	routes := make(map[string]*string)
	layoutsOf := make(map[string][]string)
	isLayout := make(map[string]bool)
	for _, l := range res.Layouts {
		isLayout[l.FQN] = true
	}
	addPage := func(p DiscoveredPage, route *string) {
		routes[p.Component.FQN] = route
		ids := []string{}
		for _, l := range p.Layouts {
			ids = append(ids, l.FQN)
		}
		layoutsOf[p.Component.FQN] = ids
	}
	for _, p := range res.Pages {
		pattern := p.Pattern
		addPage(p, &pattern)
	}
	if res.NotFound != nil && res.NotFound.Component != nil {
		addPage(*res.NotFound, nil)
	}

	contexts := make(map[string]*GraphContext)
	use := func(key, who, access string, def *string) {
		id := "client:" + key
		c := contexts[id]
		if c == nil {
			c = &GraphContext{ID: id, Key: key, Kind: "client", Readers: []string{}, Writers: []string{}}
			contexts[id] = c
		}
		if def != nil && c.Default == nil {
			c.Default = def
		}
		list := &c.Readers
		if access == "write" {
			list = &c.Writers
		}
		if !containsStr(*list, who) {
			*list = append(*list, who)
		}
	}

	for _, u := range res.Units {
		if u.AST == nil {
			// It couldn't be parsed: nothing to draw from it
			p := GraphProblem{File: u.File, Message: "could not be read"}
			if len(u.Errors) > 0 {
				p.Line, p.Message = u.Errors[0].Line, u.Errors[0].Message
			}
			g.Problems = append(g.Problems, p)
			continue
		}
		for _, comp := range u.Components {
			kind := "component"
			if _, ok := layoutsOf[comp.FQN]; ok {
				kind = "page"
			} else if isLayout[comp.FQN] {
				kind = "layout"
			}
			layouts := layoutsOf[comp.FQN]
			if layouts == nil {
				layouts = []string{}
			}
			gc := GraphComponent{
				ID:       comp.FQN,
				Name:     comp.Name,
				File:     u.File,
				Line:     u.lyngLine(u.Fset.Position(comp.FuncDecl.Name.Pos()).Offset),
				Kind:     kind,
				Route:    routes[comp.FQN],
				Layouts:  layouts,
				Props:    graphProps(comp),
				Renders:  res.graphRenders(u, comp),
				Contexts: []GraphContextUse{},
			}

			names := make([]string, 0, len(comp.Contexts))
			for name := range comp.Contexts {
				names = append(names, name)
			}
			// in declaration order
			sort.Slice(names, func(i, j int) bool { return comp.StateMap[names[i]].Offset < comp.StateMap[names[j]].Offset })
			for _, name := range names {
				key := comp.Contexts[name]
				sv := comp.StateMap[name]
				def := sv.InitSrc
				access := "read"
				if u.writesContextVar(comp, sv) {
					access = "write"
				}
				use(key, comp.FQN, "read", &def)
				if access == "write" {
					use(key, comp.FQN, "write", nil)
				}
				gc.Contexts = append(gc.Contexts, GraphContextUse{ID: "client:" + key, Key: key, Kind: "client", Access: access, Variable: name})
			}
			g.Components = append(g.Components, gc)
		}

		// lyn.DefineContext("key", ...) in a .lyng function gives the context its value on the server
		for _, decl := range u.AST.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			who := u.PkgImport + "." + fd.Name.Name
			if u.PkgImport == "" {
				who = u.Package + "." + fd.Name.Name
			}
			for _, key := range definedContexts(fd.Body) {
				use(key, who, "write", nil)
			}
		}
	}

	// ... and in the app's plain Go files (main.go and its packages)
	for _, f := range projectGoFiles(res.RootDir) {
		src, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), f, src, 0)
		if err != nil {
			continue
		}
		rel, _ := filepath.Rel(res.RootDir, f)
		for _, key := range definedContexts(file) {
			use(key, filepath.ToSlash(rel), "write", nil)
		}
	}

	sort.SliceStable(g.Components, func(i, j int) bool {
		a, b := g.Components[i], g.Components[j]
		if a.File != b.File {
			return a.File < b.File
		}
		return a.Line < b.Line
	})
	ids := make([]string, 0, len(contexts))
	for id := range contexts {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		g.Contexts = append(g.Contexts, *contexts[id])
	}
	sort.SliceStable(g.Problems, func(i, j int) bool { return g.Problems[i].File < g.Problems[j].File })
	return g
}

var lynQualifierRE = regexp.MustCompile(`(^|[^\w.])lyn\.`)

// graphProps gives a component's props: its parameters, without a context.Context one (the server fills it in).
// Required as the compiler's prop check has it: children, handlers and //lyn:optional props may be left out.
func graphProps(comp *ComponentInfo) []GraphProp {
	out := []GraphProp{}
	for _, p := range comp.Params {
		if p.IsContext {
			continue
		}
		optional := p.Optional || p.IsHandler || p.Name == "children" && p.IsNode
		typ := p.Type
		if comp.Unit != nil && comp.Unit.LynDotImport >= 0 {
			// the compiler reads `Node` as lyn.Node under import . ".../lyn": show it as written
			typ = lynQualifierRE.ReplaceAllString(typ, "$1")
		}
		out = append(out, GraphProp{Name: p.Name, Type: typ, Required: !optional})
	}
	return out
}

// ComponentsUsedBy names the project's components that the components of file render and that are in another file,
// sorted.
func (res *ProjectResult) ComponentsUsedBy(file string) []string {
	var out []string
	same, err := os.Stat(file)
	if err != nil {
		return nil
	}
	for _, u := range res.Units {
		path := u.File
		if !filepath.IsAbs(path) {
			path = filepath.Join(res.RootDir, path)
		}
		if fi, err := os.Stat(path); err != nil || !os.SameFile(fi, same) {
			continue
		}
		own := map[string]bool{}
		for _, c := range u.Components {
			own[c.FQN] = true
		}
		for _, c := range u.Components {
			for _, r := range res.graphRenders(u, c) {
				if r.Component == nil || own[*r.Component] {
					continue
				}
				if name := r.Tag[strings.LastIndexByte(r.Tag, '.')+1:]; !containsStr(out, name) {
					out = append(out, name)
				}
			}
		}
	}
	sort.Strings(out)
	return out
}

// graphRenders lists the component tags of comp's markup, nested ones (in {...} and attribute values) included,
// in source order, each resolved the way the compiler resolves it.
func (res *ProjectResult) graphRenders(u *SourceUnit, comp *ComponentInfo) []GraphRender {
	out := []GraphRender{}
	if comp.FuncDecl == nil || comp.FuncDecl.Body == nil || u.Extracted == nil {
		return out
	}
	trees := componentTrees(comp.FuncDecl.Body, u.Extracted.Trees)
	seen := make(map[*JsxElementNode]bool)
	var tags []*JsxElementNode
	var walk func(el *JsxElementNode)
	walk = func(el *JsxElementNode) {
		if el == nil || seen[el] {
			return
		}
		seen[el] = true
		if el.IsComponent {
			tags = append(tags, el)
		}
		for _, ch := range el.Children {
			if ch.Kind == JsxChildElement {
				walk(ch.Element)
			}
		}
	}
	for _, el := range trees {
		walk(el)
	}
	sort.SliceStable(tags, func(i, j int) bool { return tags[i].StartOffset < tags[j].StartOffset })
	for _, el := range tags {
		alias, name := "", el.Tag
		if i := strings.LastIndexByte(el.Tag, '.'); i >= 0 {
			alias, name = el.Tag[:i], el.Tag[i+1:]
		}
		var target *string
		if res.symbols != nil {
			if c := res.symbols.ResolveComponent(u, alias, name); c != nil {
				id := c.FQN
				target = &id
			}
		}
		props := []string{}
		for _, a := range el.Attrs {
			if !containsStr(props, a.Name) {
				props = append(props, a.Name)
			}
		}
		if hasChildren(el) && !containsStr(props, "children") {
			props = append(props, "children")
		}
		out = append(out, GraphRender{Component: target, Tag: el.Tag, Props: props, Line: u.origLine(el.StartOffset)})
	}
	return out
}

func hasChildren(el *JsxElementNode) bool {
	for _, ch := range el.Children {
		if ch.Kind != JsxChildText || strings.TrimSpace(ch.Text) != "" {
			return true
		}
	}
	return false
}

// writesContextVar reports whether a component changes the variable of one of its contexts: a handler in the
// markup or Go code of the body (its func literals included) assigns to it, ++/-- it, or deletes from it.
func (u *SourceUnit) writesContextVar(comp *ComponentInfo, sv *StateVar) bool {
	if u.markupAssigns(comp.FuncDecl.Body, sv.Name) {
		return true
	}
	found := false
	ast.Inspect(comp.FuncDecl.Body, func(n ast.Node) bool {
		if found {
			return false
		}
		switch x := n.(type) {
		case *ast.AssignStmt:
			if u.Fset.Position(x.Pos()).Offset == sv.StmtStart {
				return true // its declaration
			}
			for _, lhs := range x.Lhs {
				if id := rootIdent(lhs); id != nil && id.Name == sv.Name {
					found = true
				}
			}
		case *ast.IncDecStmt:
			if id := rootIdent(x.X); id != nil && id.Name == sv.Name {
				found = true
			}
		case *ast.CallExpr:
			if len(x.Args) > 0 && isMutatingCall(x) {
				if id := rootIdent(x.Args[0]); id != nil && id.Name == sv.Name {
					found = true
				}
			}
		}
		return true
	})
	return found
}

// definedContexts gives the keys of the lyn.DefineContext("key", ...) and lyn.DefaultContexts.Define("key", ...)
// calls in n: the server resolvers that give a lyn.Context its value for each request.
func definedContexts(n ast.Node) []string {
	var keys []string
	ast.Inspect(n, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) < 2 {
			return true
		}
		match := false
		switch fn := call.Fun.(type) {
		case *ast.Ident: // import . ".../lyn"
			match = fn.Name == "DefineContext"
		case *ast.SelectorExpr:
			switch x := fn.X.(type) {
			case *ast.Ident:
				match = fn.Sel.Name == "DefineContext" && x.Name == "lyn" || fn.Sel.Name == "Define" && x.Name == "DefaultContexts"
			case *ast.SelectorExpr:
				match = fn.Sel.Name == "Define" && x.Sel.Name == "DefaultContexts"
			}
		}
		if !match {
			return true
		}
		if lit, ok := call.Args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
			if key, err := strconv.Unquote(lit.Value); err == nil && !containsStr(keys, key) {
				keys = append(keys, key)
			}
		}
		return true
	})
	return keys
}

// projectGoFiles lists the app's own .go files (no tests, generated code, vendored or hidden folders).
func projectGoFiles(root string) []string {
	var out []string
	if root == "" {
		return out
	}
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if p != root && (strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") || name == "vendor" || name == "node_modules" || name == "testdata") {
				return filepath.SkipDir
			}
			if p != root {
				if _, err := os.Stat(filepath.Join(p, "go.mod")); err == nil {
					return filepath.SkipDir // another module
				}
			}
			return nil
		}
		if strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go") && !strings.HasSuffix(name, "_lyn.go") && name != "lyn_app_gen.go" {
			out = append(out, p)
		}
		return nil
	})
	return out
}

// ProjectGraph compiles the project in dir without writing anything and returns its component graph.
func ProjectGraph(dir string) (*Graph, error) {
	res, err := CompileProject(dir, false)
	if res == nil {
		return nil, err
	}
	return res.Graph(), nil
}
