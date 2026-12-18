package compiler

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"strings"
)

// Static typing for browser-compiled Go.
//
// Browser code needs a few facts Go's own compiler knows: which struct a value is (to map Go field names to
// their JSON keys), whether both operands of `/` are integers (Go truncates), whether an index reads a string
// (Go yields a byte) and whether an expression is a lyn.Node. The client compiler infers these from
// declarations it can see: component params, lyn.State initial values, struct definitions, function
// signatures, func literal params and := initialisers. Unknown types stay "" and keep the untyped behaviour.
//
// Types are canonical strings: predeclared names as-is ("int", "string"), named types qualified by their import
// path in braces ("{example.com/app/core}.Todo"), lyn types as "lyn.Node", composites rebuilt from those
// ("[]{p}.Todo", "map[string]int", "*{p}.User"). Untyped constants are "untyped int" / "untyped float".

const (
	typeUntypedInt   = "untyped int"
	typeUntypedFloat = "untyped float"
	typeDOM          = "#dom" // a browser object (DOM event, window, ...): its members are never mapped
	lynImportPath    = "github.com/lynjsx/lyn-go/lyn"
)

// StructInfo describes a Go struct type, used to map Go field names to the JSON keys browser data uses.
type StructInfo struct {
	Pkg    string
	Name   string
	Fields map[string]*StructField
	Order  []string
}

// StructField is one field of a StructInfo.
type StructField struct {
	Name     string
	JSON     string // JSON object key; "" when the field is not serialised (json:"-" or unexported)
	Type     string // canonical type
	Embedded bool
}

// structKey is the registry key of a named struct type.
func structKey(pkg, name string) string { return "{" + pkg + "}." + name }

// extractStructs collects the struct types declared in a Go file, with canonical field types.
func extractStructs(astFile *ast.File, src string, fset *token.FileSet, imports map[string]string, pkg string) map[string]*StructInfo {
	out := make(map[string]*StructInfo)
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
			info := &StructInfo{Pkg: pkg, Name: ts.Name.Name, Fields: make(map[string]*StructField)}
			for _, f := range st.Fields.List {
				tag := ""
				if f.Tag != nil {
					tag = strings.Trim(f.Tag.Value, "`")
				}
				jsonName, hasTag := "", false
				if strings.Contains(tag, `json:"`) {
					hasTag = true
					jsonName = extractJSONTagName(tag)
				}
				typ := canonType(sliceNode(src, fset, f.Type), imports, pkg)
				names := f.Names
				embedded := false
				if len(names) == 0 {
					embedded = true
					base := strings.TrimPrefix(typ, "*")
					if i := strings.LastIndex(base, "."); i >= 0 {
						base = base[i+1:]
					}
					names = []*ast.Ident{{Name: base}}
				}
				for _, n := range names {
					sf := &StructField{Name: n.Name, Type: typ, Embedded: embedded && !hasTag}
					switch {
					case !ast.IsExported(n.Name) || jsonName == "-":
						sf.JSON = ""
					case jsonName != "":
						sf.JSON = jsonName
					default:
						sf.JSON = n.Name
					}
					info.Fields[n.Name] = sf
					info.Order = append(info.Order, n.Name)
				}
			}
			out[structKey(pkg, ts.Name.Name)] = info
		}
	}
	return out
}

// canonType converts a Go type expression (as written in a file with the given imports and package) to its
// canonical form. Unparseable input yields "".
func canonType(typeSrc string, imports map[string]string, pkg string) string {
	typeSrc = strings.TrimSpace(typeSrc)
	if typeSrc == "" {
		return ""
	}
	if isPredeclaredGoType(typeSrc) {
		return typeSrc
	}
	expr, err := parser.ParseExpr(typeSrc)
	if err != nil {
		return ""
	}
	return canonTypeExpr(expr, imports, pkg)
}

func canonTypeExpr(n ast.Expr, imports map[string]string, pkg string) string {
	switch t := n.(type) {
	case *ast.Ident:
		if isPredeclaredGoType(t.Name) {
			return t.Name
		}
		return structKey(pkg, t.Name)
	case *ast.SelectorExpr:
		x, ok := t.X.(*ast.Ident)
		if !ok {
			return ""
		}
		path, known := imports[x.Name]
		switch {
		case path == lynImportPath || (!known && x.Name == "lyn"):
			return "lyn." + t.Sel.Name
		case !known:
			return x.Name + "." + t.Sel.Name
		default:
			return structKey(path, t.Sel.Name)
		}
	case *ast.StarExpr:
		return "*" + canonTypeExpr(t.X, imports, pkg)
	case *ast.ArrayType:
		elt := canonTypeExpr(t.Elt, imports, pkg)
		if t.Len == nil {
			return "[]" + elt
		}
		if _, ok := t.Len.(*ast.Ellipsis); ok {
			return "[...]" + elt
		}
		return "[" + exprStringFallback(t.Len) + "]" + elt
	case *ast.Ellipsis:
		return "[]" + canonTypeExpr(t.Elt, imports, pkg)
	case *ast.MapType:
		return "map[" + canonTypeExpr(t.Key, imports, pkg) + "]" + canonTypeExpr(t.Value, imports, pkg)
	case *ast.IndexExpr:
		return canonTypeExpr(t.X, imports, pkg) + "[" + canonTypeExpr(t.Index, imports, pkg) + "]"
	case *ast.IndexListExpr:
		args := make([]string, len(t.Indices))
		for i, a := range t.Indices {
			args[i] = canonTypeExpr(a, imports, pkg)
		}
		return canonTypeExpr(t.X, imports, pkg) + "[" + strings.Join(args, ",") + "]"
	case *ast.ParenExpr:
		return canonTypeExpr(t.X, imports, pkg)
	case *ast.InterfaceType:
		return "any"
	case *ast.FuncType:
		return "func"
	case *ast.StructType:
		return "struct{}"
	case *ast.ChanType:
		return "chan"
	}
	return ""
}

// matchBracket returns the index of the `]` closing the `[` at s[open].
func matchBracket(s string, open int) int {
	depth := 0
	for i := open; i < len(s); i++ {
		switch s[i] {
		case '[':
			depth++
		case ']':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

// typeElem is the element type of a slice, array or map type, "byte" for a string, and "" otherwise.
func typeElem(t string) string {
	t = strings.TrimPrefix(t, "*")
	switch {
	case t == "string":
		return "byte"
	case strings.HasPrefix(t, "["):
		if end := matchBracket(t, 0); end >= 0 {
			return t[end+1:]
		}
	case strings.HasPrefix(t, "map["):
		if end := matchBracket(t, 3); end >= 0 {
			return t[end+1:]
		}
	}
	return ""
}

// typeKey is the key/index type ranging over or indexing t yields.
func typeKey(t string) string {
	t = strings.TrimPrefix(t, "*")
	switch {
	case t == "string" || strings.HasPrefix(t, "[") || isIntType(t):
		return "int"
	case strings.HasPrefix(t, "map["):
		if end := matchBracket(t, 3); end >= 0 {
			return t[4:end]
		}
	}
	return ""
}

// mapKeyKind is how browser code turns the keys of map type t back into Go values: a JS object's keys are
// strings, so a map[int]V key is "int" (a number), map[float64]V "float" and map[bool]V "bool"; "" for
// string keys and for types the compiler can't see.
func mapKeyKind(t string) string {
	t = strings.TrimPrefix(t, "*")
	if !strings.HasPrefix(t, "map[") {
		return ""
	}
	switch k := typeKey(t); {
	case isIntType(k):
		return "int"
	case isFloatType(k):
		return "float"
	case k == "bool":
		return "bool"
	}
	return ""
}

// typeRangeValue is the value type of `for _, v := range x` over t.
func typeRangeValue(t string) string {
	if strings.TrimPrefix(t, "*") == "string" {
		return "rune"
	}
	if isIntType(t) {
		return ""
	}
	return typeElem(t)
}

func isIntType(t string) bool {
	switch t {
	case "int", "int8", "int16", "int32", "int64", "uint", "uint8", "uint16", "uint32", "uint64", "uintptr", "byte", "rune", typeUntypedInt:
		return true
	}
	return false
}

func isFloatType(t string) bool {
	return t == "float32" || t == "float64" || t == typeUntypedFloat
}

func isUntyped(t string) bool { return strings.HasPrefix(t, "untyped ") }

// defaultType is the type an untyped constant gets when assigned to a variable.
func defaultType(t string) string {
	switch t {
	case typeUntypedInt:
		return "int"
	case typeUntypedFloat:
		return "float64"
	}
	return t
}

// isNodeType reports whether t is lyn.Node or a slice of it.
// ExprIsNode reports whether a Go expression (as written in markup) is statically typed lyn.Node.
func (c *ClientCompileContext) ExprIsNode(src string) bool {
	return isNodeType(c.exprSrcType("node:"+src, src))
}

func isNodeType(t string) bool {
	return t == "lyn.Node" || t == "[]lyn.Node"
}

// zeroJS is the JS value of Go's zero value for type t ("null" for pointers, slices, maps, interfaces and unknown types).
func (c *ClientCompileContext) zeroJS(t string, depth int) string {
	switch {
	case isIntType(t) || isFloatType(t):
		return "0"
	case t == "string":
		return `""`
	case t == "bool":
		return "false"
	}
	if depth < 4 {
		if st := c.lookupStruct(t); st != nil && !strings.HasPrefix(t, "*") {
			parts := make([]string, 0, len(st.Order))
			for _, name := range st.Order {
				f := st.Fields[name]
				if f.JSON == "" {
					continue
				}
				parts = append(parts, jsonKey(f.JSON)+":"+c.zeroJS(f.Type, depth+1))
			}
			return "{" + strings.Join(parts, ",") + "}"
		}
	}
	return "null"
}

// lookupStruct resolves a canonical (possibly pointer or generic) named type to its struct definition.
func (c *ClientCompileContext) lookupStruct(t string) *StructInfo {
	t = strings.TrimPrefix(t, "*")
	if !strings.HasPrefix(t, "{") {
		return nil
	}
	if i := strings.IndexByte(t, '['); i >= 0 {
		t = t[:i]
	}
	if c.Symbols != nil {
		if st := c.Symbols.ResolveStruct(t); st != nil {
			return st
		}
	}
	if c.Unit != nil {
		return c.Unit.Structs[t]
	}
	return nil
}

// structFieldOf finds a field (including one promoted from an embedded struct) of struct type t.
func (c *ClientCompileContext) structFieldOf(t, name string, depth int) *StructField {
	st := c.lookupStruct(t)
	if st == nil || depth > 4 {
		return nil
	}
	if f := st.Fields[name]; f != nil {
		return f
	}
	for _, fname := range st.Order {
		f := st.Fields[fname]
		if f.Embedded {
			if inner := c.structFieldOf(f.Type, name, depth+1); inner != nil {
				return inner
			}
		}
	}
	return nil
}

// canonHere canonicalises a type written in the current unit.
func (c *ClientCompileContext) canonHere(typeSrc string) string {
	if c.Unit == nil {
		return canonType(typeSrc, nil, "")
	}
	return canonType(typeSrc, c.Unit.Imports, c.Unit.PkgImport)
}

// funcResultTypes returns fn's canonical result types.
func funcResultTypes(fn *FuncInfo) []string {
	out := make([]string, len(fn.ReturnTypes))
	var imports map[string]string
	if fn.Unit != nil {
		imports = fn.Unit.Imports
	}
	for i, r := range fn.ReturnTypes {
		out[i] = canonType(r, imports, fn.PkgImport)
	}
	return out
}

// valueResultType is the type a call to fn yields in browser code: its first result (an RPC returning
// (T, error) resolves to T and throws the error).
func valueResultType(fn *FuncInfo) string {
	rs := funcResultTypes(fn)
	if len(rs) == 0 || (len(rs) == 1 && rs[0] == "error") {
		return ""
	}
	return rs[0]
}

// stdlibResultTypes maps Go stdlib / lyn helpers to the type they return in browser code.
var stdlibResultTypes = map[string]string{
	"fmt.Sprintf": "string", "fmt.Sprint": "string",
	"strings.ToLower": "string", "strings.ToUpper": "string", "strings.TrimSpace": "string", "strings.Trim": "string",
	"strings.TrimLeft": "string", "strings.TrimRight": "string", "strings.TrimPrefix": "string", "strings.TrimSuffix": "string",
	"strings.ReplaceAll": "string", "strings.Replace": "string", "strings.Join": "string", "strings.Repeat": "string",
	"strings.Contains": "bool", "strings.HasPrefix": "bool", "strings.HasSuffix": "bool", "strings.EqualFold": "bool",
	"strings.Index": "int", "strings.LastIndex": "int", "strings.Count": "int", "strings.Compare": "int",
	"strings.Split": "[]string", "strings.Fields": "[]string",
	"strconv.Itoa": "string", "strconv.FormatInt": "string", "strconv.FormatFloat": "string", "strconv.FormatBool": "string",
	"strconv.Quote": "string", "strconv.Atoi": "int", "strconv.ParseInt": "int64", "strconv.ParseFloat": "float64",
	"strconv.ParseBool": "bool",
	"math.Abs":          "float64", "math.Ceil": "float64", "math.Floor": "float64", "math.Round": "float64", "math.Trunc": "float64",
	"math.Min": "float64", "math.Max": "float64", "math.Pow": "float64", "math.Sqrt": "float64", "math.Mod": "float64",
	"math.Log": "float64", "math.Log10": "float64", "math.Sin": "float64", "math.Cos": "float64", "math.Tan": "float64",
	"math.Inf": "float64", "math.NaN": "float64", "math.IsNaN": "bool", "math.IsInf": "bool",
	"cmp.Compare": "int", "cmp.Less": "bool",
	"url.QueryEscape": "string", "url.PathEscape": "string", "url.QueryUnescape": "string",
	"utf8.RuneCountInString": "int",
	"slices.Contains":        "bool", "slices.Index": "int",
	"lyn.Str": "string", "lyn.URL": "string", "lyn.Int": "int", "lyn.Float": "float64", "lyn.FormatNumber": "string", "lyn.Substr": "string",
	"lyn.Any": "bool", "lyn.Count": "int", "lyn.ZIndex": "int", "lyn.ZIndexNext": "int", "lyn.ZIndexCurrent": "int",
	"ui.ZIndex": "int", "ui.ZIndexNext": "int", "ui.ZIndexCurrent": "int",
	"lyn.PagePath": "string", "lyn.Query": "string", "lyn.QueryInt": "int", "lyn.QueryBool": "bool",
}

// typeOf infers the canonical Go type of a client expression ("" when unknown).
func (c *ClientCompileContext) typeOf(n cNode) string {
	switch x := n.(type) {
	case *cLit:
		switch x.Kind {
		case "num":
			if strings.ContainsAny(x.Raw, ".eE") && !strings.HasPrefix(x.Raw, "0x") {
				return typeUntypedFloat
			}
			return typeUntypedInt
		case "str":
			if strings.HasPrefix(x.Raw, "'") && len(x.Raw) <= 6 && !strings.HasPrefix(x.Raw, "''") {
				// a Go rune literal 'x' (JSX also allows short single-quoted strings; treat as string)
				return "string"
			}
			return "string"
		case "bool":
			return "bool"
		}
		return ""
	case *cIdent:
		return c.identType(x.Name)
	case *cMember:
		if pkg, ok := x.Obj.(*cIdent); ok && c.isPackageName(pkg.Name) {
			return ""
		}
		ot := c.typeOf(x.Obj)
		if ot == typeDOM {
			return typeDOM
		}
		if f := c.structFieldOf(ot, x.Prop, 0); f != nil {
			return f.Type
		}
		return ""
	case *cIndex:
		return typeElem(c.typeOf(x.Obj))
	case *cSlice:
		ot := c.typeOf(x.Obj)
		if strings.HasPrefix(ot, "[") && !strings.HasPrefix(ot, "[]") {
			return "[]" + typeElem(ot)
		}
		return ot
	case *cCall:
		return c.callType(x)
	case *cBinary:
		switch x.Op {
		case "==", "!=", "<", "<=", ">", ">=", "&&", "||":
			return "bool"
		case "<<", ">>":
			return c.typeOf(x.Left) // a shift has its left operand's type
		}
		lt, rt := c.typeOf(x.Left), c.typeOf(x.Right)
		return combineArith(lt, rt)
	case *cUnary:
		switch x.Op {
		case "!":
			return "bool"
		}
		return c.typeOf(x.X)
	case *cTernary:
		if t := c.typeOf(x.Then); t != "" && t != "nil" {
			return t
		}
		return c.typeOf(x.Else)
	case *cArrayLit:
		if x.Type != "" {
			return c.canonHere(x.Type)
		}
	case *cObjectLit:
		if x.MapType != "" {
			return c.canonHere(x.MapType)
		}
		if x.TypeName != "" {
			return c.canonHere(x.TypeName)
		}
	case *cFunc:
		return "func"
	case *cJSXRef:
		return "lyn.Node"
	}
	return ""
}

// combineArith is the result type of an arithmetic binary expression.
func combineArith(lt, rt string) string {
	switch {
	case lt == "" || rt == "":
		return ""
	case !isUntyped(lt):
		return lt
	case !isUntyped(rt):
		return rt
	case lt == typeUntypedFloat || rt == typeUntypedFloat:
		return typeUntypedFloat
	}
	return lt
}

// isPackageName reports whether name refers to an imported package (and isn't shadowed by a local).
func (c *ClientCompileContext) isPackageName(name string) bool {
	if c.localVars[name] {
		return false
	}
	if c.Comp != nil {
		if _, ok := c.Comp.StateMap[name]; ok {
			return false
		}
		if c.Comp.Locals[name] {
			return false
		}
	}
	if c.Unit != nil {
		if _, ok := c.Unit.Imports[name]; ok {
			return true
		}
	}
	switch name {
	case "lyn", "strings", "strconv", "math", "fmt", "slices", "maps", "url", "utf8", "ui", "cmp":
		return true
	}
	return false
}

// identType resolves the type of an identifier in the current scope.
func (c *ClientCompileContext) identType(name string) string {
	if c.localVars[name] || c.blockLocals[name] != "" {
		return c.localTypes[name]
	}
	if jsBrowserGlobals[name] {
		return typeDOM
	}
	if c.Comp == nil {
		return ""
	}
	if sv, ok := c.Comp.StateMap[name]; ok {
		return c.stateType(sv)
	}
	for _, p := range c.Comp.Params {
		if p.Name == name {
			return c.canonHere(p.Type)
		}
	}
	return c.componentLocalType(name)
}

// stateType infers a state variable's type from its declaration.
func (c *ClientCompileContext) stateType(sv *StateVar) string {
	if sv.IsCallSlot {
		return sv.TypeHint
	}
	if sv.LiveTypeArg != "" {
		return c.canonHere(sv.LiveTypeArg)
	}
	if sv.TypeArg != "" {
		return c.canonHere(sv.TypeArg)
	}
	if sv.InitSrc == "" {
		return ""
	}
	return c.exprSrcType("state:"+sv.Name, sv.InitSrc)
}

// componentLocalType infers the type of a top-level local of the component body from its declaration.
func (c *ClientCompileContext) componentLocalType(name string) string {
	if c.Comp == nil || c.Comp.LocalDecls == nil {
		return ""
	}
	d := c.Comp.LocalDecls[name]
	if d == nil {
		return ""
	}
	if d.Type != "" {
		return c.canonHere(d.Type)
	}
	if d.Src == "" {
		return ""
	}
	if d.ResultIndex > 0 {
		node, err := ParseClientExpr(d.Src, 0)
		if err != nil {
			return ""
		}
		return c.tupleType(node, d.ResultIndex)
	}
	return c.exprSrcType("local:"+name, d.Src)
}

// tupleType is the type of result idx of a multi-value expression (call or comma-ok form).
func (c *ClientCompileContext) tupleType(node cNode, idx int) string {
	switch x := node.(type) {
	case *cCall:
		if fn := c.resolveUserFunc(x); fn != nil {
			rs := funcResultTypes(fn)
			if idx < len(rs) {
				return rs[idx]
			}
		}
		if q := qualName(x.Callee); q != "" {
			if idx == 1 {
				if _, ok := stdlibTwoValue[q]; ok {
					return "error"
				}
			} else if t, ok := stdlibResultTypes[q]; ok {
				return t
			}
		}
	case *cIndex:
		if idx == 1 {
			return "bool"
		}
		return c.typeOf(x)
	}
	return ""
}

// exprSrcType types a Go expression source evaluated at component scope (with a recursion guard).
func (c *ClientCompileContext) exprSrcType(key, src string) string {
	if c.typing == nil {
		c.typing = make(map[string]bool)
	}
	if c.typing[key] {
		return ""
	}
	c.typing[key] = true
	defer delete(c.typing, key)
	node, err := ParseClientExpr(src, 0)
	if err != nil {
		return ""
	}
	// Evaluate at component scope: block-scoped locals of the current site must not shadow it
	saved, savedTypes := c.localVars, c.localTypes
	c.localVars, c.localTypes = map[string]bool{}, map[string]string{}
	t := defaultType(c.typeOf(node))
	c.localVars, c.localTypes = saved, savedTypes
	return t
}

// qualName returns "pkg.Name" for a `pkg.Name` callee, or the bare name for an identifier callee.
func qualName(callee cNode) string {
	switch f := callee.(type) {
	case *cIdent:
		return f.Name
	case *cMember:
		if pkg, ok := f.Obj.(*cIdent); ok {
			return pkg.Name + "." + f.Prop
		}
	}
	return ""
}

// resolveUserFunc resolves a call to a user Go function (same unit or via the project symbol table).
func (c *ClientCompileContext) resolveUserFunc(call *cCall) *FuncInfo {
	switch f := call.Callee.(type) {
	case *cIdent:
		if c.localVars[f.Name] {
			return nil
		}
		if c.Symbols != nil {
			if fn := c.Symbols.ResolveFunc(c.Unit, "", f.Name); fn != nil {
				return fn
			}
		}
		if c.Unit != nil {
			for _, fn := range c.Unit.Functions {
				if fn.Name == f.Name {
					return fn
				}
			}
		}
	case *cMember:
		if pkg, ok := f.Obj.(*cIdent); ok && c.Symbols != nil && !c.localVars[pkg.Name] {
			return c.Symbols.ResolveFunc(c.Unit, pkg.Name, f.Prop)
		}
	}
	return nil
}

// resolveComponentCall resolves a call expression whose callee is a `.lyng` component.
func (c *ClientCompileContext) resolveComponentCall(call *cCall) *ComponentInfo {
	switch f := call.Callee.(type) {
	case *cIdent:
		if c.localVars[f.Name] {
			return nil
		}
		return c.resolveComponent("", f.Name)
	case *cMember:
		if pkg, ok := f.Obj.(*cIdent); ok && !c.localVars[pkg.Name] && c.isPackageName(pkg.Name) {
			return c.resolveComponent(pkg.Name, f.Prop)
		}
	}
	return nil
}

func (c *ClientCompileContext) resolveComponent(pkgAlias, name string) *ComponentInfo {
	if c.Symbols != nil {
		if comp := c.Symbols.ResolveComponent(c.Unit, pkgAlias, name); comp != nil {
			return comp
		}
	}
	if pkgAlias == "" && c.Unit != nil {
		for _, comp := range c.Unit.Components {
			if comp.Name == name {
				return comp
			}
		}
	}
	return nil
}

// callType is the type a call expression yields.
func (c *ClientCompileContext) callType(x *cCall) string {
	if id, ok := x.Callee.(*cIdent); ok && !c.localVars[id.Name] {
		switch id.Name {
		case "len", "cap", "copy":
			return "int"
		case "append":
			if len(x.Args) > 0 {
				return c.typeOf(x.Args[0])
			}
		case "min", "max":
			t := ""
			for _, a := range x.Args {
				t2 := c.typeOf(a)
				if t == "" || isUntyped(t) {
					t = t2
				} else if t2 == "" {
					return ""
				}
			}
			return t
		case "string", "bool", "int", "int8", "int16", "int32", "int64", "uint", "uint8", "uint16", "uint32", "uint64",
			"float32", "float64", "byte", "rune":
			return id.Name
		case "make", "new":
			return ""
		}
	}
	if comp := c.resolveComponentCall(x); comp != nil {
		return "lyn.Node"
	}
	if fn := c.resolveUserFunc(x); fn != nil {
		return valueResultType(fn)
	}
	q := qualName(x.Callee)
	if mem, ok := x.Callee.(*cMember); ok {
		if pkg, ok := mem.Obj.(*cIdent); ok {
			q = c.canonPkg(pkg.Name) + "." + mem.Prop
		}
	}
	if t, ok := stdlibResultTypes[q]; ok {
		return t
	}
	switch q {
	case "isAllowed", "is_allowed", "lyn.IsAllowed", "auth.IsAllowed":
		return "bool"
	case "lyn.Filter", "slices.Clone", "slices.Concat", "slices.Sorted", "slices.Collect":
		if len(x.Args) > 0 {
			return c.typeOf(x.Args[0])
		}
	case "lyn.FindOr":
		if len(x.Args) > 0 {
			return typeElem(c.typeOf(x.Args[0]))
		}
	case "lyn.If":
		if len(x.Args) == 3 {
			return c.typeOf(&cTernary{Cond: x.Args[0], Then: x.Args[1], Else: x.Args[2]})
		}
	case "lyn.Map", "lyn.MapIndexed":
		return "[]lyn.Node"
	case "lyn.MapSlice":
		if len(x.Args) == 2 {
			if fn, ok := x.Args[1].(*cFunc); ok && len(fn.Results) == 1 {
				return "[]" + c.canonHere(fn.Results[0])
			}
		}
	case "lyn.Keys", "maps.Keys":
		if len(x.Args) > 0 {
			return "[]" + typeKey(c.typeOf(x.Args[0]))
		}
	case "lyn.Values", "maps.Values":
		if len(x.Args) > 0 {
			return "[]" + typeElem(c.typeOf(x.Args[0]))
		}
	}
	// Methods
	if mem, ok := x.Callee.(*cMember); ok {
		ot := c.typeOf(mem.Obj)
		if ot == typeDOM {
			return typeDOM
		}
		if ot == "error" && mem.Prop == "Error" {
			return "string"
		}
	}
	// A func literal / local func value with declared results
	if fn, ok := x.Callee.(*cFunc); ok && len(fn.Results) == 1 {
		return c.canonHere(fn.Results[0])
	}
	return ""
}

// jsonKey quotes a JSON object key for JS output.
func jsonKey(k string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range k {
		switch r {
		case '"', '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		default:
			if r < 0x20 || r == 0x2028 || r == 0x2029 {
				b.WriteString(`\u`)
				const hex = "0123456789abcdef"
				b.WriteByte(hex[(r>>12)&15])
				b.WriteByte(hex[(r>>8)&15])
				b.WriteByte(hex[(r>>4)&15])
				b.WriteByte(hex[r&15])
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

// literalKeyName is the JS property name a map literal key makes when the compiler can tell (a string,
// integer or bool literal), "" otherwise.
func literalKeyName(n cNode) string {
	lit, ok := n.(*cLit)
	if !ok {
		return ""
	}
	switch lit.Kind {
	case "num":
		if len(lit.Raw) > 1 && lit.Raw[0] == '0' && lit.Raw[1] >= '0' && lit.Raw[1] <= '9' {
			return "" // a legacy octal literal (010)
		}
		if v, err := strconv.ParseInt(lit.Raw, 0, 64); err == nil {
			return strconv.FormatInt(v, 10)
		}
	case "str":
		if v, err := strconv.Unquote(lit.Raw); err == nil {
			return v
		}
	case "bool":
		return lit.Raw
	}
	return ""
}

// inJSOrder reports whether a JS object literal with these property names lists them in this order: JS lists
// integer-like names (array indexes) first, ascending, then the others in order. An unknown name ("") might be
// either, so it isn't. Duplicates are left to the literal too (Go rejects duplicate constant keys).
func inJSOrder(names []string) bool {
	last := int64(-1)
	others := false
	for _, k := range names {
		if k == "" || k == "__proto__" {
			return false
		}
		if isJSIndexKey(k) {
			v, _ := strconv.ParseInt(k, 10, 64)
			if others || v <= last {
				return false
			}
			last = v
		} else {
			others = true
		}
	}
	return true
}

// isJSIndexKey reports whether JS lists property name k among an object's integer keys (an array index:
// "0", "10", not "010" or "-1").
func isJSIndexKey(k string) bool {
	if k == "" || len(k) > 10 || (k[0] == '0' && k != "0") {
		return false
	}
	for i := 0; i < len(k); i++ {
		if k[i] < '0' || k[i] > '9' {
			return false
		}
	}
	v, _ := strconv.ParseUint(k, 10, 64)
	return v < 4294967295
}
