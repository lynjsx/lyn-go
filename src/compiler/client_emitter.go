package compiler

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"strconv"
	"strings"

	lynrt "github.com/lynjsx/lyn-go/src/runtime"
)

// SymbolLookup resolves cross-file components, server functions, browser helpers, and struct JSON field tags.
type SymbolLookup interface {
	ResolveFunc(unit *SourceUnit, pkgAlias, name string) *FuncInfo
	ResolveComponent(unit *SourceUnit, pkgAlias, name string) *ComponentInfo
	// ResolveStruct returns the struct with canonical key "{importPath}.Name" (see types.go), or nil.
	ResolveStruct(key string) *StructInfo
}

// fieldFallbacker is implemented by symbol tables that know a project-wide unique JSON key per Go field name;
// it is only consulted for values whose static type is unknown.
type fieldFallbacker interface {
	FallbackField(goName string) string
}

// ClientEmitMode distinguishes reactive markup expressions, event handlers, and compiled Go helpers.
type ClientEmitMode int

const (
	ModeRender ClientEmitMode = iota
	ModeHandler
	ModeHelper
)

type compiledLocalHandler struct {
	Name   string
	Params []string
	BodyJS string
	Async  bool
}

type localHandlerState struct {
	compiled map[string]*compiledLocalHandler
	order    []string
}

// ClientCompileContext accumulates captured server locals, RPC server calls, browser helpers,
// and async state while emitting JS for a component.
type ClientCompileContext struct {
	Unit            *SourceUnit
	Comp            *ComponentInfo
	Symbols         SymbolLookup
	Mode            ClientEmitMode
	CapturedLocals  map[string]bool
	browserDef      bool                 // compiling a browser component definition (props arrive as browser values, incl. vnodes)
	ServerCalls     map[string]*FuncInfo // FQN -> FuncInfo called from handlers or reactive markup
	HelperFuncs     map[string]*FuncInfo // safeJSName -> FuncInfo compiled to __pe.fn.*
	BrowserComps    map[string]*ComponentInfo
	NeedAsync       bool
	stmtCall        *cCall // the call being compiled as a statement (its result, if any, is unused)
	UsesPagePath    bool
	usesPagePathPtr *bool
	EmitSourceMarks bool
	SiteCounter     int
	localVars       map[string]bool   // block/handler-scoped JS locals (params, := vars)
	localTypes      map[string]string // canonical static types of localVars ("" unknown)
	handlerDeps     *localHandlerState
	typing          map[string]bool   // recursion guard for exprSrcType
	nestedFunc      string            // non-empty inside a func literal nested in a handler (its description)
	nestedFuncCtx   string            // description for the next func literal argument (e.g. "the lyn.Filter predicate")
	blockDecl       map[string]bool   // names declared in the current JS block (params, :=, var)
	flow            *flowCtx          // the component's conditions, and when its values are needed (flow.go)
	topNames        map[string]bool   // the localVars that are the derive function's copies of the component's locals
	blockLocals     map[string]string // locals of inner blocks the server computes -> the name they are sent under
	blockNodes      map[string]bool   // those that hold markup
	hiddenNames     map[string]string // locals of inner blocks the browser can't read -> what they are
	calling         []string          // the component's functions whose calls are being compiled
	leaf            bool              // compiling a statement of the derive function: mark its declarations (letMark)
	vars            map[string]string // locals of the derive function -> their key in flowState (value.go)
	conds           map[cNode]string  // what the statement being compiled keeps in a local
	held            map[string]*value // ... and what that can be
}

var jsBrowserGlobals = map[string]bool{
	"window": true, "document": true, "console": true, "Math": true, "JSON": true,
	"Date": true, "Number": true, "String": true, "Boolean": true, "Array": true,
	"Object": true, "Set": true, "Map": true, "Promise": true, "URL": true,
	"URLSearchParams": true, "RegExp": true, "Error": true, "parseInt": true,
	"parseFloat": true, "isNaN": true, "isFinite": true, "encodeURIComponent": true,
	"decodeURIComponent": true, "setTimeout": true, "clearTimeout": true,
	"setInterval": true, "clearInterval": true, "requestAnimationFrame": true,
	"fetch": true, "alert": true, "confirm": true, "prompt": true,
	"localStorage": true, "sessionStorage": true, "history": true,
	"location": true, "navigator": true, "globalThis": true, "undefined": true,
}

var goStdlibMap = map[string]string{
	// fmt
	"fmt.Sprintf": "fmt_Sprintf",
	"fmt.Sprint":  "fmt_Sprint",
	// strings
	"strings.ToLower":    "strings_ToLower",
	"strings.ToUpper":    "strings_ToUpper",
	"strings.TrimSpace":  "strings_TrimSpace",
	"strings.Trim":       "strings_Trim",
	"strings.TrimLeft":   "strings_TrimLeft",
	"strings.TrimRight":  "strings_TrimRight",
	"strings.TrimPrefix": "strings_TrimPrefix",
	"strings.TrimSuffix": "strings_TrimSuffix",
	"strings.Contains":   "strings_Contains",
	"strings.HasPrefix":  "strings_HasPrefix",
	"strings.HasSuffix":  "strings_HasSuffix",
	"strings.Index":      "strings_Index",
	"strings.LastIndex":  "strings_LastIndex",
	"strings.Count":      "strings_Count",
	"strings.ReplaceAll": "strings_ReplaceAll",
	"strings.Replace":    "strings_Replace",
	"strings.Split":      "strings_Split",
	"strings.Join":       "strings_Join",
	"strings.Fields":     "strings_Fields",
	"strings.Repeat":     "strings_Repeat",
	"strings.EqualFold":  "strings_EqualFold",
	"strings.Compare":    "strings_Compare",
	// strconv
	"strconv.Itoa":        "strconv_Itoa",
	"strconv.Atoi":        "strconv_Atoi",
	"strconv.FormatInt":   "strconv_FormatInt",
	"strconv.FormatFloat": "strconv_FormatFloat",
	"strconv.FormatBool":  "strconv_FormatBool",
	"strconv.ParseFloat":  "strconv_ParseFloat",
	"strconv.ParseInt":    "strconv_ParseInt",
	"strconv.ParseBool":   "strconv_ParseBool",
	"strconv.Quote":       "strconv_Quote",
	// math
	"math.Inf":   "math_Inf",
	"math.NaN":   "math_NaN",
	"math.IsNaN": "math_IsNaN",
	"math.IsInf": "math_IsInf",
	"math.Abs":   "math_Abs",
	"math.Ceil":  "math_Ceil",
	"math.Floor": "math_Floor",
	"math.Round": "math_Round",
	"math.Trunc": "math_Trunc",
	"math.Min":   "math_Min",
	"math.Max":   "math_Max",
	"math.Pow":   "math_Pow",
	"math.Sqrt":  "math_Sqrt",
	"math.Mod":   "math_Mod",
	"math.Log":   "math_Log",
	"math.Log10": "math_Log10",
	"math.Sin":   "math_Sin",
	"math.Cos":   "math_Cos",
	"math.Tan":   "math_Tan",
	// slices & maps
	"slices.Contains":       "slices_Contains",
	"slices.Index":          "slices_Index",
	"slices.Clone":          "slices_Clone",
	"slices.Reverse":        "slices_Reverse",
	"slices.Sort":           "slices_Sort",
	"slices.Concat":         "slices_Concat",
	"slices.Sorted":         "slices_Sorted",
	"slices.Collect":        "slices_Collect",
	"slices.SortFunc":       "slices_SortFunc",
	"slices.SortStableFunc": "slices_SortStableFunc",
	"cmp.Compare":           "cmp_Compare",
	"cmp.Less":              "cmp_Less",
	"maps.Keys":             "maps_Keys",
	"maps.Values":           "maps_Values",
	"maps.Clone":            "maps_Clone",
	// net/url
	"url.QueryEscape":   "url_QueryEscape",
	"url.QueryUnescape": "url_QueryUnescape",
	"url.PathEscape":    "url_PathEscape",
	// unicode/utf8
	"utf8.RuneCountInString": "utf8_RuneCountInString",
	// lyn browser helpers
	"lyn.Sum":           "sum",
	"lyn.SumSlice":      "sum",
	"lyn.FormatNumber":  "formatNumber",
	"lyn.Float":         "floatval",
	"lyn.Int":           "intval",
	"lyn.Str":           "strval",
	"lyn.Substr":        "substr",
	"lyn.Keys":          "lyn_Keys",
	"lyn.Values":        "maps_Values",
	"lyn.ZIndex":        "zIndex",
	"lyn.ZIndexNext":    "zIndexNext",
	"lyn.ZIndexCurrent": "zIndexCurrent",
	"lyn.ZIndexRelease": "zIndexRelease",
	"ui.ZIndex":         "zIndex",
	"ui.ZIndexNext":     "zIndexNext",
	"ui.ZIndexCurrent":  "zIndexCurrent",
	"ui.ZIndexRelease":  "zIndexRelease",
}

// SafeJSName converts a Go FQN like "site/ui.Money" into a valid JS identifier "site_ui_Money".
func SafeJSName(fqn string) string {
	var b strings.Builder
	for _, r := range fqn {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}

func (c *ClientCompileContext) markPagePath() {
	c.UsesPagePath = true
	if c.usesPagePathPtr != nil {
		*c.usesPagePathPtr = true
	}
}

// HasPagePath reports whether any compiled browser expression read lyn.PagePath().
func (c *ClientCompileContext) HasPagePath() bool {
	if c.UsesPagePath {
		return true
	}
	return c.usesPagePathPtr != nil && *c.usesPagePathPtr
}

func (c *ClientCompileContext) cloneScope(mode ClientEmitMode, extraLocals ...string) *ClientCompileContext {
	if c.usesPagePathPtr == nil {
		c.usesPagePathPtr = &c.UsesPagePath
	}
	locals := make(map[string]bool, len(c.localVars)+len(extraLocals))
	for k, v := range c.localVars {
		locals[k] = v
	}
	types := make(map[string]string, len(c.localTypes)+len(extraLocals))
	for k, v := range c.localTypes {
		types[k] = v
	}
	decl := make(map[string]bool, len(extraLocals))
	for _, l := range extraLocals {
		if l != "" && l != "_" {
			locals[l] = true
			types[l] = ""
			decl[l] = true
		}
	}
	top := copySet(c.topNames)
	if mode == ModeHandler && c.Mode != ModeHandler {
		// A handler runs later: it reads the component's locals as they are then
		for name := range top {
			delete(locals, name)
		}
	}
	for _, l := range extraLocals {
		if l != "" && l != "_" {
			locals[l] = true
		}
	}
	vars := copyNames(c.vars)
	for _, name := range extraLocals {
		delete(vars, name)
	}
	return &ClientCompileContext{
		vars:            vars,
		Unit:            c.Unit,
		Comp:            c.Comp,
		Symbols:         c.Symbols,
		Mode:            mode,
		CapturedLocals:  c.CapturedLocals,
		browserDef:      c.browserDef,
		ServerCalls:     c.ServerCalls,
		HelperFuncs:     c.HelperFuncs,
		BrowserComps:    c.BrowserComps,
		usesPagePathPtr: c.usesPagePathPtr,
		EmitSourceMarks: c.EmitSourceMarks,
		SiteCounter:     c.SiteCounter,
		localVars:       locals,
		localTypes:      types,
		blockDecl:       decl,
		handlerDeps:     c.handlerDeps,
		nestedFunc:      c.nestedFunc,
		flow:            c.flow,
		topNames:        top,
		calling:         c.calling,
		blockLocals:     copyNames(c.blockLocals),
		blockNodes:      copySet(c.blockNodes),
		hiddenNames:     copyNames(c.hiddenNames),
	}
}

func copyNames(m map[string]string) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func (c *ClientCompileContext) mark(offset int) string {
	if !c.EmitSourceMarks || c.Unit == nil || offset < 0 {
		return ""
	}
	return fmt.Sprintf("\x01%d@%s\x02", offset, c.Unit.File)
}

// EmitRenderExpr compiles a reactive markup expression into JS.
func (c *ClientCompileContext) EmitRenderExpr(exprSrc string, baseOffset int) (string, error) {
	node, err := ParseClientExpr(exprSrc, baseOffset)
	if err != nil {
		return "", NewError(c.Unit.File, c.Unit.Original, syntaxErrOffset(err, baseOffset), "expression error: "+err.Error())
	}
	sub := c.cloneScope(ModeRender)
	out, err := sub.emitNode(node, false)
	c.SiteCounter = sub.SiteCounter
	return out, err
}

// EmitCallCallback compiles a callback target passed to lyn.Call(func(...) { ... }) into
// `async (__s,__p,...args)=>{...}` matching src/runtime/call.js.
func (c *ClientCompileContext) EmitCallCallback(targetSrc string, baseOffset int) (string, error) {
	node, err := ParseClientExpr(targetSrc, baseOffset)
	if err != nil {
		return "", NewError(c.Unit.File, c.Unit.Original, baseOffset, "call() callback syntax error: "+err.Error())
	}
	fn, ok := node.(*cFunc)
	if !ok {
		return "", NewError(c.Unit.File, c.Unit.Original, baseOffset, "call() callback must be a function")
	}
	params := []string{"__s", "__p"}
	extra := make([]string, 0, len(fn.Params))
	for i, p := range fn.Params {
		if p != "" && p != "_" {
			params = append(params, jsName(p))
			extra = append(extra, p)
		} else {
			params = append(params, fmt.Sprintf("_arg%d", i))
		}
	}
	sub := c.cloneScope(ModeHandler, extra...)
	sub.nestedFunc = ""
	for i, p := range fn.Params {
		if p != "" && p != "_" && i < len(fn.ParamTypes) {
			sub.localTypes[p] = c.canonHere(fn.ParamTypes[i])
		}
	}
	sub.handlerDeps = &localHandlerState{compiled: make(map[string]*compiledLocalHandler)}
	var bodyJS string
	if fn.Expr != nil {
		sub.stmtCall, _ = fn.Expr.(*cCall)
		exprJS, err := sub.emitNode(fn.Expr, false)
		if err != nil {
			return "", err
		}
		bodyJS = "return " + exprJS + ";"
	} else {
		stmtsJS, err := sub.emitStmts(fn.Body)
		if err != nil {
			return "", err
		}
		bodyJS = stmtsJS
	}
	if decls := formatLocalHandlerDecls(sub.handlerDeps); decls != "" {
		bodyJS = decls + " " + bodyJS
	}
	return fmt.Sprintf("async (%s)=>{%s}", strings.Join(params, ","), bodyJS), nil
}

// EmitHandler compiles an `on*={...}` handler expression into `(s, p, e) => ...` or `async (s, p, e) => ...`.
func (c *ClientCompileContext) EmitHandler(exprSrc string, baseOffset int) (string, error) {
	// Resolve call() trigger or local handler reference e.g. `onClick={run}` / `onClick={handleSave}`
	trimmed := strings.TrimSpace(exprSrc)
	if c.Comp != nil {
		if idx, ok := c.Comp.CallTriggers[trimmed]; ok {
			return fmt.Sprintf("(__s, __p, __e) => { __s.__call(%d); }", idx), nil
		}
		if body, ok := c.Comp.LocalHandlers[trimmed]; ok {
			// Emit the handler at its own definition offset, not the onClick reference site, so source maps
			// (and breakpoints) land on the lines where the handler is actually written.
			exprSrc = body
			if off, ok := c.Comp.LocalHandlerOff[trimmed]; ok {
				baseOffset = off
			}
		}
	}
	node, err := ParseClientExpr(exprSrc, baseOffset)
	if err != nil {
		return "", NewError(c.Unit.File, c.Unit.Original, syntaxErrOffset(err, baseOffset), "event handler syntax error: "+err.Error())
	}
	fn, ok := node.(*cFunc)
	if !ok {
		return "", NewError(c.Unit.File, c.Unit.Original, baseOffset, "event handler must be a function (e.g. () => ... or func() { ... })")
	}

	evParam := "__e"
	extra := []string{}
	if len(fn.Params) > 0 && fn.Params[0] != "" && fn.Params[0] != "_" {
		evParam = fn.Params[0]
		extra = append(extra, evParam)
	}
	sub := c.cloneScope(ModeHandler, extra...)
	sub.NeedAsync = fn.Async
	sub.nestedFunc = ""
	sub.markEventParam(fn)
	sub.handlerDeps = &localHandlerState{compiled: make(map[string]*compiledLocalHandler)}

	var innerJS string
	if fn.Expr != nil {
		sub.stmtCall, _ = fn.Expr.(*cCall)
		exprJS, err := sub.emitNode(fn.Expr, false)
		if err != nil {
			return "", err
		}
		innerJS = sub.mark(baseOffset) + exprJS + ";"
	} else {
		stmtsJS, err := sub.emitStmts(fn.Body)
		if err != nil {
			return "", err
		}
		innerJS = stmtsJS
	}
	if decls := formatLocalHandlerDecls(sub.handlerDeps); decls != "" {
		innerJS = decls + " " + innerJS
	}
	bodyJS := "{ " + innerJS + " }"

	prefix := ""
	if sub.NeedAsync {
		prefix = "async "
	}
	return fmt.Sprintf("%s(__s, __p, %s) => %s", prefix, jsName(evParam), bodyJS), nil
}

// markEventParam types a handler's first parameter as the DOM event (its members are never mapped as Go fields).
func (c *ClientCompileContext) markEventParam(fn *cFunc) {
	if len(fn.Params) > 0 && fn.Params[0] != "" && fn.Params[0] != "_" {
		if len(fn.ParamTypes) == 0 || fn.ParamTypes[0] == "" || isEventType(fn.ParamTypes[0]) {
			c.localTypes[fn.Params[0]] = typeDOM
		}
	}
}

func isEventType(t string) bool {
	t = strings.TrimPrefix(t, "*")
	return t == "lyn.Event" || t == "Event" || t == "js.Value" || t == "any"
}

func formatLocalHandlerDecls(st *localHandlerState) string {
	if st == nil || len(st.order) == 0 {
		return ""
	}
	parts := make([]string, 0, len(st.order))
	for _, name := range st.order {
		h := st.compiled[name]
		if h == nil {
			continue
		}
		asyncPrefix := ""
		if h.Async {
			asyncPrefix = "async "
		}
		parts = append(parts, fmt.Sprintf("const %s = %s(%s) => { %s };", jsName(h.Name), asyncPrefix, strings.Join(h.Params, ","), h.BodyJS))
	}
	return strings.Join(parts, " ")
}

func (c *ClientCompileContext) resolveLocalHandler(name, lhSrc string, baseOffset int) (*compiledLocalHandler, error) {
	if entry, ok := c.handlerDeps.compiled[name]; ok {
		return entry, nil
	}
	willBeAsync := c.localHandlerCallsAsync(name, make(map[string]bool))
	entry := &compiledLocalHandler{Name: name, Async: willBeAsync}
	c.handlerDeps.compiled[name] = entry

	node, err := ParseClientExpr(lhSrc, baseOffset)
	if err != nil {
		return nil, NewError(c.Unit.File, c.Unit.Original, baseOffset, fmt.Sprintf("local handler %q syntax error: %v", name, err))
	}
	fn, ok := node.(*cFunc)
	if !ok {
		return nil, NewError(c.Unit.File, c.Unit.Original, baseOffset, fmt.Sprintf("local handler %q must be a function", name))
	}

	sub := c.cloneScope(ModeHandler, fn.Params...)
	sub.NeedAsync = fn.Async
	sub.nestedFunc = ""
	sub.markEventParam(fn)
	for i, p := range fn.Params {
		if p != "" && p != "_" && i < len(fn.ParamTypes) && fn.ParamTypes[i] != "" && !isEventType(fn.ParamTypes[i]) {
			sub.localTypes[p] = c.canonHere(fn.ParamTypes[i])
		}
	}
	var bodyJS string
	if fn.Expr != nil {
		sub.stmtCall, _ = fn.Expr.(*cCall) // (its result is unused)
		eJS, err := sub.emitNode(fn.Expr, false)
		if err != nil {
			return nil, err
		}
		bodyJS = eJS + ";"
	} else {
		sJS, err := sub.emitStmts(fn.Body)
		if err != nil {
			return nil, err
		}
		bodyJS = sJS
	}
	entry.Params = make([]string, len(fn.Params))
	for i, p := range fn.Params {
		entry.Params[i] = jsName(p)
	}
	entry.BodyJS = bodyJS
	entry.Async = entry.Async || sub.NeedAsync
	c.handlerDeps.order = append(c.handlerDeps.order, name)
	return entry, nil
}

func (c *ClientCompileContext) localHandlerCallsAsync(name string, visited map[string]bool) bool {
	if visited[name] || c.Comp == nil {
		return false
	}
	visited[name] = true
	src, ok := c.Comp.LocalHandlers[name]
	if !ok {
		return false
	}
	node, err := ParseClientExpr(src, 0)
	if err != nil {
		return false
	}
	return c.nodeCallsAsync(node, visited)
}

func cNodeChildren(node cNode) []cNode {
	switch n := node.(type) {
	case *cUnary:
		return []cNode{n.X}
	case *cBinary:
		return []cNode{n.Left, n.Right}
	case *cTernary:
		return []cNode{n.Cond, n.Then, n.Else}
	case *cMember:
		return []cNode{n.Obj}
	case *cIndex:
		return []cNode{n.Obj, n.Key}
	case *cSlice:
		return []cNode{n.Obj, n.Low, n.High}
	case *cCall:
		out := make([]cNode, 0, 1+len(n.Args))
		out = append(out, n.Callee)
		return append(out, n.Args...)
	case *cArrayLit:
		return n.Elems
	case *cObjectLit:
		out := make([]cNode, 0, len(n.Pairs)*2)
		for _, kv := range n.Pairs {
			out = append(out, kv.KeyEx, kv.Val)
		}
		return out
	case *cAssign:
		return []cNode{n.Target, n.Value}
	case *cIncDec:
		return []cNode{n.Target}
	case *cReturn:
		return []cNode{n.Value}
	case *cFunc:
		out := make([]cNode, 0, 1+len(n.Body))
		out = append(out, n.Expr)
		return append(out, n.Body...)
	case *cMultiAssign:
		out := make([]cNode, 0, len(n.Targets)+len(n.Values))
		out = append(out, n.Targets...)
		return append(out, n.Values...)
	case *cVarDecl:
		return n.Values
	case *cSwitch:
		out := []cNode{n.Init, n.Tag}
		for _, cs := range n.Cases {
			out = append(out, cs.Exprs...)
			out = append(out, cs.Body...)
		}
		return out
	case *cIf:
		out := make([]cNode, 0, 2+len(n.Then)+len(n.Else))
		out = append(out, n.Init, n.Cond)
		out = append(out, n.Then...)
		return append(out, n.Else...)
	case *cFor:
		out := make([]cNode, 0, 3+len(n.Body))
		out = append(out, n.Init, n.Cond, n.Post)
		return append(out, n.Body...)
	case *cForRange:
		out := make([]cNode, 0, 1+len(n.Body))
		out = append(out, n.Iter)
		return append(out, n.Body...)
	}
	return nil
}

func (c *ClientCompileContext) nodeCallsAsync(node cNode, visited map[string]bool) bool {
	if node == nil {
		return false
	}
	switch n := node.(type) {
	case *cUnary:
		if n.Op == "await" {
			return true
		}
	case *cFunc:
		if n.Async {
			return true
		}
	case *cCall:
		if id, ok := n.Callee.(*cIdent); ok {
			if _, isLH := c.Comp.LocalHandlers[id.Name]; isLH {
				if c.localHandlerCallsAsync(id.Name, visited) {
					return true
				}
			} else if c.Symbols != nil && c.Symbols.ResolveFunc(c.Unit, "", id.Name) != nil {
				return true
			} else if c.Unit != nil {
				for _, fn := range c.Unit.Functions {
					if fn.Name == id.Name {
						return true
					}
				}
			}
		} else if mem, ok := n.Callee.(*cMember); ok {
			if pkg, ok := mem.Obj.(*cIdent); ok && c.Symbols != nil {
				if c.Symbols.ResolveFunc(c.Unit, pkg.Name, mem.Prop) != nil {
					return true
				}
			}
		}
	}
	for _, ch := range cNodeChildren(node) {
		if c.nodeCallsAsync(ch, visited) {
			return true
		}
	}
	return false
}

// EmitHelperFunc compiles a browser-compatible Go helper function into `function(args...) { ... }`.
func (c *ClientCompileContext) EmitHelperFunc(fn *FuncInfo) (string, error) {
	if fn.BodySrc == "" {
		return "", fmt.Errorf("helper %s has no body", fn.Name)
	}
	stmts, err := ParseClientBlock(fn.BodySrc, fn.Offset)
	if err != nil {
		return "", err
	}
	params := make([]string, 0, len(fn.Params))
	for _, p := range fn.Params {
		if !p.IsContext {
			params = append(params, p.Name)
		}
	}
	sub := &ClientCompileContext{
		Unit:           c.Unit,
		Comp:           nil,
		Symbols:        c.Symbols,
		Mode:           ModeHelper,
		CapturedLocals: make(map[string]bool),
		ServerCalls:    c.ServerCalls,
		HelperFuncs:    c.HelperFuncs,
		BrowserComps:   c.BrowserComps,
		localVars:      make(map[string]bool),
	}
	sub.localTypes = make(map[string]string)
	sub.blockDecl = make(map[string]bool)
	jsParams := make([]string, 0, len(params))
	var imports map[string]string
	if fn.Unit != nil {
		imports = fn.Unit.Imports
	}
	for _, p := range fn.Params {
		if p.IsContext {
			continue
		}
		sub.declare(p.Name, canonType(p.Type, imports, fn.PkgImport))
		jsParams = append(jsParams, jsName(p.Name))
	}
	bodyJS, err := sub.emitStmts(stmts)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("function(%s){%s}", strings.Join(jsParams, ","), bodyJS), nil
}

// voidStdlib are the functions of the browser subset that return nothing: using one as a value is a Go type error.
var voidStdlib = map[string]string{
	"slices.Reverse":        "it reverses the slice in place",
	"slices.Sort":           "it sorts the slice in place",
	"slices.SortFunc":       "it sorts the slice in place",
	"slices.SortStableFunc": "it sorts the slice in place",
	"delete":                "it removes the key from the map",
}

func (c *ClientCompileContext) emitCall(n *cCall) (string, error) {
	asStmt := c.stmtCall == n
	c.stmtCall = nil
	if why, void := voidStdlib[qualName(n.Callee)]; void && !asStmt && !c.localVars[qualName(n.Callee)] {
		return "", NewError(c.Unit.File, c.Unit.Original, n.Offset,
			fmt.Sprintf("%s() has no result (%s), so it can't be used as a value", qualName(n.Callee), why),
			"Call it as a statement of its own, then use the slice: `slices.Reverse(xs)`, not `ys = slices.Reverse(xs)`.")
	}
	if fn := c.resolveUserFunc(n); fn != nil && len(fn.ReturnTypes) == 0 && !asStmt {
		return "", NewError(c.Unit.File, c.Unit.Original, n.Offset,
			fmt.Sprintf("%s() has no result, so it can't be used as a value", fn.Name))
	}
	// 1. Bare identifier calls: builtins, Go type conversions, or same-package functions
	if id, ok := n.Callee.(*cIdent); ok {
		if id.Name == "navigate" {
			return c.emitNavigateCall(n.Args)
		}
		args, err := c.emitArgs(n.Args)
		if err != nil {
			return "", err
		}
		switch id.Name {
		case "len":
			return "__pe.go.len(" + strings.Join(args, ",") + ")", nil
		case "append":
			return "__pe.go.append(" + strings.Join(args, ",") + ")", nil
		case "min":
			return "__pe.go.min(" + strings.Join(args, ",") + ")", nil
		case "max":
			return "__pe.go.max(" + strings.Join(args, ",") + ")", nil
		case "delete":
			if len(args) == 2 {
				return fmt.Sprintf("__pe.go.del(%s,%s)", args[0], args[1]), nil
			}
		case "int", "int64":
			return "__pe.go.intval(" + strings.Join(args, ",") + ")", nil
		case "int8", "int16", "int32", "rune", "uint", "uint8", "byte", "uint16", "uint32", "uint64", "uintptr":
			// Go wraps a conversion to a sized or unsigned integer type: int8(255) is -1, uint32(-1) 4294967295
			if len(args) == 1 {
				return fmt.Sprintf("__pe.go.conv(%s,%q)", args[0], id.Name), nil
			}
		case "float32", "float64":
			return "__pe.go.floatval(" + strings.Join(args, ",") + ")", nil
		case "string":
			// string(r) of an integer is the character r, not its digits
			if len(n.Args) == 1 && isIntType(c.typeOf(n.Args[0])) {
				return "__pe.go.runeStr(" + args[0] + ")", nil
			}
			return "__pe.go.strval(" + strings.Join(args, ",") + ")", nil
		case "bool":
			return "__pe.go.bool(" + strings.Join(args, ",") + ")", nil
		case "isAllowed", "is_allowed":
			return "__pe.go.is_allowed(" + strings.Join(args, ",") + ")", nil
		case "panic":
			if !c.localVars[id.Name] && len(args) == 1 {
				return "(()=>{throw new Error(__pe.go.strval(" + args[0] + "))})()", nil
			}
		case "cap", "copy", "make", "new", "close", "complex", "real", "imag", "recover", "clear", "print", "println":
			if !c.localVars[id.Name] {
				return "", NewError(c.Unit.File, c.Unit.Original, id.Offset,
					fmt.Sprintf("the builtin %s() has no browser version, so it can't run in browser code (%s)", id.Name, c.browserCodeWhere()),
					"Use a composite literal and append (`xs := []int{}`), or compute the value in the component body on the server.")
			}
		}
		if c.localVars[id.Name] {
			if c.localTypes[id.Name] == typeAsyncFunc {
				if c.nestedFunc != "" {
					return "", NewError(c.Unit.File, c.Unit.Original, id.Offset,
						fmt.Sprintf("%s() calls the server, so it can't be called inside %s (it would return a Promise)", id.Name, c.nestedFunc),
						"Call it directly in the event handler body, before or after the callback.")
				}
				c.NeedAsync = true
				return fmt.Sprintf("(await %s(%s))", jsName(id.Name), strings.Join(args, ",")), nil
			}
			return fmt.Sprintf("%s(%s)", jsName(id.Name), strings.Join(args, ",")), nil
		}
		if jsBrowserGlobals[id.Name] {
			return fmt.Sprintf("%s(%s)", id.Name, strings.Join(args, ",")), nil
		}
		// Reactive lyn.Call() trigger invocation: run(args...) -> __s.__call(idx, args...)
		if c.Comp != nil {
			if idx, ok := c.Comp.CallTriggers[id.Name]; ok {
				if c.Mode != ModeHandler {
					return "", NewError(c.Unit.File, c.Unit.Original, id.Offset,
						fmt.Sprintf("%s() can only be called inside an event handler", id.Name))
				}
				if len(args) == 0 {
					return fmt.Sprintf("__s.__call(%d)", idx), nil
				}
				return fmt.Sprintf("__s.__call(%d,%s)", idx, strings.Join(args, ",")), nil
			}
			// Transitive local handler invocation (cycle-safe)
			if c.Mode == ModeHandler && c.handlerDeps != nil {
				if lhSrc, ok := c.Comp.LocalHandlers[id.Name]; ok {
					entry, err := c.resolveLocalHandler(id.Name, lhSrc, id.Offset)
					if err != nil {
						return "", err
					}
					if entry.Async {
						if c.nestedFunc != "" {
							return "", NewError(c.Unit.File, c.Unit.Original, id.Offset,
								fmt.Sprintf("%s() calls the server, so it can't be called inside %s (it would return a Promise)", id.Name, c.nestedFunc),
								"Call it directly in the event handler body, before or after the callback.")
						}
						c.NeedAsync = true
						return fmt.Sprintf("(await %s(%s))", jsName(id.Name), strings.Join(args, ",")), nil
					}
					return fmt.Sprintf("%s(%s)", jsName(id.Name), strings.Join(args, ",")), nil
				}
			}
		}
		// A component called like a function renders it as a browser component
		if comp := c.resolveComponentCall(n); comp != nil {
			return c.emitComponentCall(comp, n, args)
		}
		// Resolve user function in same package
		if c.Symbols != nil {
			if fn := c.Symbols.ResolveFunc(c.Unit, "", id.Name); fn != nil {
				return c.emitUserFuncCall(fn, args, n.Spread, id.Offset)
			}
		}
		// Check same-file function directly even without project SymbolTable
		if c.Unit != nil {
			for _, fn := range c.Unit.Functions {
				if fn.Name == id.Name {
					return c.emitUserFuncCall(fn, args, n.Spread, id.Offset)
				}
			}
		}
		if c.Comp != nil && c.Mode == ModeRender && c.Comp.LocalFuncs[id.Name] != nil {
			return c.emitLocalFuncCall(id.Name, args, id.Offset)
		}
		return fmt.Sprintf("%s(%s)", id.Name, strings.Join(args, ",")), nil
	}

	// 2. Qualified calls: pkg.Func(...) or obj.method(...)
	if mem, ok := n.Callee.(*cMember); ok {
		if pkgIdent, ok := mem.Obj.(*cIdent); ok {
			qual := c.canonPkg(pkgIdent.Name) + "." + mem.Prop

			// Special Lyn helpers
			if qual == "lyn.If" && len(n.Args) == 3 {
				return c.emitChoice(n.Args[0], n.Args[1], n.Args[2])
			}
			if helper, ok := collectionHelpers[qual]; ok && len(n.Args) == helper.argc {
				itemsJS, err := c.emitNode(n.Args[0], false)
				if err != nil {
					return "", err
				}
				itemsType := c.typeOf(n.Args[0])
				hints := []string{typeRangeValue(itemsType)}
				if qual == "lyn.MapIndexed" {
					hints = []string{"int", typeRangeValue(itemsType)}
				}
				fnJS, err := c.emitCallbackArg(n.Args[1], hints, "the callback passed to "+qual)
				if err != nil {
					return "", err
				}
				extra := ""
				if helper.argc == 3 {
					fbJS, err := c.emitNode(n.Args[2], false)
					if err != nil {
						return "", err
					}
					extra = fbJS
				}
				return fmt.Sprintf(helper.format, itemsJS, fnJS, extra), nil
			}
			if qual == "lyn.Navigate" {
				return c.emitNavigateCall(n.Args)
			}
			if qual == "lyn.IsAllowed" || qual == "auth.IsAllowed" {
				args, err := c.emitArgs(n.Args)
				if err != nil {
					return "", err
				}
				return "__pe.go.is_allowed(" + strings.Join(args, ",") + ")", nil
			}
			if qual == "lyn.PagePath" {
				if len(n.Args) != 0 {
					return "", NewError(c.Unit.File, c.Unit.Original, n.Offset, "lyn.PagePath() takes no arguments")
				}
				c.markPagePath()
				return "window.__lyn.path()", nil
			}
			if qual == "lyn.URL" {
				args, err := c.emitArgs(n.Args)
				if err != nil {
					return "", err
				}
				if len(args) != 1 {
					return "", NewError(c.Unit.File, c.Unit.Original, n.Offset, "lyn.URL() takes 1 argument")
				}
				return "window.__lyn.url(" + args[0] + ")", nil
			}
			if qual == "lyn.PageHead" {
				if c.Mode != ModeHandler {
					return "", NewError(c.Unit.File, c.Unit.Original, n.Offset, "lyn.PageHead() can only be called in the component body or an event handler")
				}
				if len(n.Args) != 1 {
					return "", NewError(c.Unit.File, c.Unit.Original, n.Offset, "lyn.PageHead() takes 1 argument")
				}
				valJS, err := c.emitNode(n.Args[0], false)
				if err != nil {
					return "", err
				}
				return fmt.Sprintf("window.__lyn.head(%s)", valJS), nil
			}
			if qual == "lyn.PageTitle" {
				if c.Mode != ModeHandler {
					return "", NewError(c.Unit.File, c.Unit.Original, n.Offset, "lyn.PageTitle() can only be called in the component body or an event handler")
				}
				if len(n.Args) != 1 {
					return "", NewError(c.Unit.File, c.Unit.Original, n.Offset, "lyn.PageTitle() takes 1 argument")
				}
				valJS, err := c.emitNode(n.Args[0], false)
				if err != nil {
					return "", err
				}
				return fmt.Sprintf("(document.title=__pe.go.strval(%s))", valJS), nil
			}
			if qual == "lyn.PageRedirect" {
				if c.Mode != ModeHandler {
					return "", NewError(c.Unit.File, c.Unit.Original, n.Offset, "lyn.PageRedirect() can only be called in the component body or an event handler")
				}
				if len(n.Args) < 1 || len(n.Args) > 2 {
					return "", NewError(c.Unit.File, c.Unit.Original, n.Offset, "lyn.PageRedirect() takes a URL (and optional status code)")
				}
				urlJS, err := c.emitNode(n.Args[0], false)
				if err != nil {
					return "", err
				}
				return fmt.Sprintf("window.__lyn.navigate(%s,{replace:true})", urlJS), nil
			}

			// Go stdlib mapped to __pe.go.*
			if goFn, ok := goStdlibMap[qual]; ok {
				args, err := c.emitArgs(n.Args)
				if err != nil {
					return "", err
				}
				// an int64 beyond 2^53 is held as its decimal string: fmt must format it as a number (%x, %d, spacing)
				if goFn == "fmt_Sprintf" || goFn == "fmt_Sprint" {
					for i, a := range n.Args {
						if (goFn == "fmt_Sprint" || i > 0) && is64BitInt(c.typeOf(a)) {
							args[i] = "__pe.go.intArg(" + args[i] + ")"
						}
					}
				}
				// the keys of a map[int]V (...) are numbers in Go, strings in a JS object
				if (qual == "maps.Keys" || qual == "lyn.Keys") && len(n.Args) == 1 {
					if kind := mapKeyKind(c.typeOf(n.Args[0])); kind != "" {
						args = append(args, strconv.Quote(kind))
					}
				}
				return fmt.Sprintf("__pe.go.%s(%s)", goFn, strings.Join(args, ",")), nil
			}

			// Cross-package component or user Go function
			if !c.localVars[pkgIdent.Name] {
				if comp := c.resolveComponentCall(n); comp != nil {
					args, err := c.emitArgs(n.Args)
					if err != nil {
						return "", err
					}
					return c.emitComponentCall(comp, n, args)
				}
				if c.Symbols != nil {
					if fn := c.Symbols.ResolveFunc(c.Unit, pkgIdent.Name, mem.Prop); fn != nil {
						args, err := c.emitArgs(n.Args)
						if err != nil {
							return "", err
						}
						return c.emitUserFuncCall(fn, args, n.Spread, mem.Offset)
					}
				}
			}
		}

		// A package function without a browser version would be a ReferenceError in the browser: say so now
		if pkgIdent, ok := mem.Obj.(*cIdent); ok && c.isPackageName(pkgIdent.Name) && !jsBrowserGlobals[pkgIdent.Name] {
			qual := pkgIdent.Name + "." + mem.Prop
			return "", NewError(c.Unit.File, c.Unit.Original, n.Offset,
				fmt.Sprintf("%s() has no browser version, so it can't run in browser code (%s)", qual, c.browserCodeWhere()),
				"Compute it in the component body (on the server), call it in an exported server function, or use a function from the list in docs/browser-code.md#standard-library-and-lyn-helpers-in-the-browser.")
		}

		// Method call on browser object (e.g., e.preventDefault(), document.getElementById(...))
		calleeJS, err := c.emitNode(n.Callee, false)
		if err != nil {
			return "", err
		}
		args, err := c.emitArgs(n.Args)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("%s(%s)", calleeJS, strings.Join(args, ",")), nil
	}

	calleeJS, err := c.emitNode(n.Callee, false)
	if err != nil {
		return "", err
	}
	args, err := c.emitArgs(n.Args)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("(%s)(%s)", calleeJS, strings.Join(args, ",")), nil
}

// collectionHelpers are lyn.* slice helpers compiled to JS array methods: format gets (items, fn, fallback).
var collectionHelpers = map[string]struct {
	argc   int
	format string
}{
	"lyn.Map":        {2, "__pe.go.values(%s).map(%s)%s"},
	"lyn.MapSlice":   {2, "__pe.go.values(%s).map(%s)%s"},
	"lyn.MapIndexed": {2, "__pe.go.values(%s).map((_v,_i)=>(%s)(_i,_v))%s"},
	"lyn.Filter":     {2, "__pe.go.values(%s).filter(%s)%s"},
	"lyn.FindOr":     {3, "(__pe.go.values(%s).find(%s)??(%s))"},
	"lyn.Any":        {2, "__pe.go.values(%s).some(%s)%s"},
	"lyn.Count":      {2, "__pe.go.values(%s).filter(%s).length%s"},
	"lyn.SumBy":      {2, "__pe.go.values(%s).reduce((_a,_x)=>_a+Number((%s)(_x)||0),0)%s"},
}

// emitCallbackArg compiles a synchronous callback argument, typing untyped params from hints.
func (c *ClientCompileContext) emitCallbackArg(arg cNode, hints []string, desc string) (string, error) {
	if fn, ok := arg.(*cFunc); ok {
		prev := c.nestedFuncCtx
		c.nestedFuncCtx = desc
		out, err := c.emitFuncLit(fn, hints)
		c.nestedFuncCtx = prev
		return out, err
	}
	return c.emitNode(arg, false)
}

// emitComponentCall renders `Comp(a, b)` in browser code as the browser component `<Comp p1={a} p2={b} />`.
func (c *ClientCompileContext) emitComponentCall(comp *ComponentInfo, n *cCall, args []string) (string, error) {
	var props []string
	ai := 0
	for _, p := range comp.Params {
		if p.IsContext {
			continue
		}
		if ai >= len(args) {
			break
		}
		props = append(props, fmt.Sprintf("%s:%s", jsonKey(p.Name), args[ai]))
		ai++
	}
	target := SafeJSName(comp.FQN)
	c.BrowserComps[target] = comp
	return fmt.Sprintf("__pe.c(__pe.fn.%s,{%s})", target, strings.Join(props, ",")), nil
}

// variadicParam returns the index (among the non-context parameters) and element type of fn's
// variadic parameter, or -1 when fn is not variadic.
func variadicParam(fn *FuncInfo) (int, string) {
	idx := 0
	for i, p := range fn.Params {
		if p.IsContext {
			continue
		}
		if i == len(fn.Params)-1 && strings.HasPrefix(p.Type, "...") {
			return idx, strings.TrimPrefix(p.Type, "...")
		}
		idx++
	}
	return -1, ""
}

// packVariadicArgs passes a variadic parameter as one JS array, the shape the server wrapper
// and compiled helpers expect: `Sum(a, 1, 2)` sends [a,[1,2]] and `Sum(a, xs...)` sends [a,xs].
func packVariadicArgs(fn *FuncInfo, args []string, spread bool) []string {
	fixed, _ := variadicParam(fn)
	if fixed < 0 || spread || len(args) < fixed {
		return args
	}
	packed := append([]string{}, args[:fixed]...)
	return append(packed, "["+strings.Join(args[fixed:], ",")+"]")
}

// IsServerFunc reports whether browser code may call fn over HTTP (POST /_lyn/rpc), so that it is registered as a
// server function: an exported function, or one with a guard or a service directive. An unexported helper is
// never one: it looks private to a Go developer, so it must not become a public endpoint (anyone can call those).
func IsServerFunc(fn *FuncInfo) bool {
	if fn == nil {
		return false
	}
	if ast.IsExported(fn.Name) {
		return true
	}
	d := fn.Directives
	return d.guardsRequests() != "" || len(d.Permissions) > 0 || d.Service != "" || fn.Service != ""
}

// notServerFuncError explains why browser code can't call the unexported fn, which can't run in the browser either.
func (c *ClientCompileContext) notServerFuncError(fn *FuncInfo, offset int) error {
	exported := strings.ToUpper(fn.Name[:1]) + fn.Name[1:]
	return NewError(c.Unit.File, c.Unit.Original, offset,
		fmt.Sprintf("%s() is unexported, so it is not a server function, and it can't run in the browser either (%s calls it)", fn.Name, c.browserCodeWhere()),
		fmt.Sprintf("Export it (%s) to make it a server function: anyone can call those over HTTP, so add //lyn:auth or //lyn:permission if it needs a signed-in user. Or keep it to code the browser can run (see docs/browser-code.md).", exported))
}

func (c *ClientCompileContext) emitUserFuncCall(fn *FuncInfo, args []string, spread bool, offset int) (string, error) {
	args = packVariadicArgs(fn, args, spread)
	// An unexported helper runs in the browser, in handlers as in markup: it is never a server function
	if !IsServerFunc(fn) {
		if c.CanCompileHelperToJS(fn) {
			safe := SafeJSName(fn.FQN)
			c.HelperFuncs[safe] = fn
			return fmt.Sprintf("__pe.fn.%s(%s)", safe, strings.Join(args, ",")), nil
		}
		return "", c.notServerFuncError(fn, offset)
	}
	// In handler mode, calling a user Go function invokes it on the server via RPC!
	if c.Mode == ModeHandler {
		if c.nestedFunc != "" {
			return "", NewError(c.Unit.File, c.Unit.Original, offset,
				fmt.Sprintf("server function %s() can't be called inside %s: the callback must return synchronously, but a server call returns later", fn.Name, c.nestedFunc),
				"Call it in the event handler body first (e.g. `ok, err := "+fn.Name+"(x)`), then use the result in the callback.")
		}
		c.NeedAsync = true
		c.ServerCalls[fn.FQN] = fn
		fqnJSON, _ := json.Marshal(fn.FQN)
		return fmt.Sprintf("(await window.__lyn.callServer(%s,[%s]))", string(fqnJSON), strings.Join(args, ",")), nil
	}

	// In render/helper mode, try compiling the Go function into __pe.fn.* if browser-compatible!
	if c.CanCompileHelperToJS(fn) {
		safe := SafeJSName(fn.FQN)
		c.HelperFuncs[safe] = fn
		return fmt.Sprintf("__pe.fn.%s(%s)", safe, strings.Join(args, ",")), nil
	}

	// Otherwise, reactive markup reads server-only function via batched serverValue()
	c.ServerCalls[fn.FQN] = fn
	if c.flow != nil {
		c.flow.rpcs++
	}
	site := c.SiteCounter
	c.SiteCounter++
	fqnJSON, _ := json.Marshal(fn.FQN)
	return fmt.Sprintf("window.__lyn.serverValue(%s,[%s],%d)", string(fqnJSON), strings.Join(args, ","), site), nil
}

// canonPkg returns the package name a standard-library or lyn import is known by in the browser subset
// (myfmt for "fmt" is fmt), or alias itself.
func (c *ClientCompileContext) canonPkg(alias string) string {
	if c.Unit == nil || c.localVars[alias] {
		return alias
	}
	switch path := c.Unit.Imports[alias]; path {
	case "fmt", "strings", "strconv", "math", "slices", "maps", "net/url", "unicode/utf8", "cmp":
		return path[strings.LastIndex(path, "/")+1:]
	case "github.com/lynjsx/lyn-go/lyn":
		return "lyn"
	}
	return alias
}

// browserCodeWhere names the kind of browser code being compiled, for error messages.
func (c *ClientCompileContext) browserCodeWhere() string {
	switch c.Mode {
	case ModeHandler:
		return "an event handler"
	case ModeHelper:
		return "a function the browser runs"
	}
	return "markup that updates in the browser"
}

// CanCompileHelperToJS reports whether fn's body can be cleanly compiled to browser JS.
func (c *ClientCompileContext) CanCompileHelperToJS(fn *FuncInfo) bool {
	if fn == nil || fn.BodySrc == "" {
		return false
	}
	// So are functions with a guard, or assigned to a service: in the browser the guard would not run and
	// everybody could read the body.
	if d := fn.Directives; d.guardsRequests() != "" || len(d.Permissions) > 0 || d.Admin != nil || d.Service != "" || d.Route != "" {
		return false
	}
	// Functions taking context.Context or returning error are server-only
	for _, p := range fn.Params {
		if p.IsContext {
			return false
		}
	}
	if len(fn.ReturnTypes) > 1 || (len(fn.ReturnTypes) == 1 && fn.ReturnTypes[0] == "error") {
		return false
	}
	// Quick heuristic: disallow DB/OS/HTTP/IO calls in browser helpers
	for _, forbidden := range []string{"db.", "os.", "http.", "sql.", "auth.", "config.", "time.Now"} {
		if strings.Contains(fn.BodySrc, forbidden) {
			return false
		}
	}
	stmts, err := ParseClientBlock(fn.BodySrc, fn.Offset)
	if err != nil || len(stmts) == 0 {
		return false
	}
	// Verify all referenced Go stdlib functions exist in go.json
	_ = lynrt.GoStdlibNames()
	return true
}

func (c *ClientCompileContext) emitNavigateCall(rawArgs []cNode) (string, error) {
	if len(rawArgs) == 0 {
		return "undefined", nil
	}
	urlJS, err := c.emitNode(rawArgs[0], false)
	if err != nil {
		return "", err
	}
	var opts []string
	for i := 1; i < len(rawArgs); i++ {
		optCall, ok := rawArgs[i].(*cCall)
		if !ok {
			continue
		}
		optName := ""
		switch fn := optCall.Callee.(type) {
		case *cMember:
			optName = fn.Prop
		case *cIdent:
			optName = fn.Name
		}
		switch optName {
		case "WithReload":
			opts = append(opts, "reload:true")
		case "WithReplace":
			opts = append(opts, "replace:true")
		case "WithShallow":
			opts = append(opts, "shallow:true")
		case "WithTitle":
			if len(optCall.Args) == 1 {
				titleJS, err := c.emitNode(optCall.Args[0], false)
				if err != nil {
					return "", err
				}
				opts = append(opts, "title:"+titleJS)
			}
		}
	}
	if len(opts) == 0 {
		return fmt.Sprintf("window.__lyn.navigate(%s)", urlJS), nil
	}
	return fmt.Sprintf("window.__lyn.navigate(%s,{%s})", urlJS, strings.Join(opts, ",")), nil
}

// EmitBrowserJSX compiles a JSX element/fragment into `__pe.h(...)` / `__pe.frag(...)` / `__pe.c(...)`.
func (c *ClientCompileContext) EmitBrowserJSX(el *JsxElementNode) (string, error) {
	if el.IsFragment {
		childrenJS, err := c.emitBrowserChildren(el.Children)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("__pe.frag(%s)", strings.Join(childrenJS, ",")), nil
	}

	// Child component inside reactive block
	if el.IsComponent {
		pkgAlias, name := splitTag(el.Tag)
		comp := c.resolveComponent(pkgAlias, name)
		if comp == nil {
			return "", NewError(c.Unit.File, c.Unit.Original, el.StartOffset,
				fmt.Sprintf("<%s> is re-rendered in the browser here, but it isn't a .lyng component of this project", el.Tag),
				"Render it outside reactive markup, or write it as a .lyng component.")
		}
		var permAttr *JsxAttributeNode
		propsParts := make([]string, 0, len(el.Attrs)+1)
		passed := make(map[string]bool, len(el.Attrs))
		for _, a := range el.Attrs {
			if a.Name == "permission" {
				permAttr = a
				continue
			}
			passed[a.Name] = true
			valJS, err := c.emitBrowserAttrVal(a)
			if err != nil {
				return "", err
			}
			kb, _ := json.Marshal(a.Name)
			propsParts = append(propsParts, fmt.Sprintf("%s:%s", string(kb), valJS))
		}
		if len(el.Children) > 0 {
			childrenJS, err := c.emitBrowserChildren(el.Children)
			if err != nil {
				return "", err
			}
			propsParts = append(propsParts, fmt.Sprintf(`"children":__pe.frag(%s)`, strings.Join(childrenJS, ",")))
		}
		propsParts = append(propsParts, c.optionalPropZeros(comp, passed)...)
		target := SafeJSName(comp.FQN)
		c.BrowserComps[target] = comp
		compCall := fmt.Sprintf("__pe.c(__pe.fn.%s,{%s})", target, strings.Join(propsParts, ","))
		if permAttr != nil {
			permJS, err := c.emitBrowserAttrVal(permAttr)
			if err != nil {
				return "", err
			}
			return fmt.Sprintf("(__pe.go.is_allowed(%s)?(%s):null)", permJS, compCall), nil
		}
		return compCall, nil
	}

	tagJSON, _ := json.Marshal(el.Tag)
	var permAttr *JsxAttributeNode
	attrsJS := "null"
	if len(el.Attrs) > 0 {
		parts := make([]string, 0, len(el.Attrs))
		for _, a := range el.Attrs {
			if a.Name == "permission" {
				permAttr = a
				continue
			}
			valJS, err := c.emitBrowserAttrVal(a)
			if err != nil {
				return "", err
			}
			// Preserve PascalCase event prop names (onClick, onSubmit, onInput, onChange)
			// required by runtime/blocks.js isEvent().
			key := a.Name
			kb, _ := json.Marshal(key)
			parts = append(parts, fmt.Sprintf("%s:%s", string(kb), valJS))
		}
		if len(parts) > 0 {
			attrsJS = "{" + strings.Join(parts, ",") + "}"
		}
	}

	childrenJS, err := c.emitBrowserChildren(el.Children)
	if err != nil {
		return "", err
	}
	var nodeJS string
	if len(childrenJS) == 0 {
		nodeJS = fmt.Sprintf("__pe.h(%s,%s)", string(tagJSON), attrsJS)
	} else {
		nodeJS = fmt.Sprintf("__pe.h(%s,%s,%s)", string(tagJSON), attrsJS, strings.Join(childrenJS, ","))
	}
	if permAttr != nil {
		permJS, err := c.emitBrowserAttrVal(permAttr)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("(__pe.go.is_allowed(%s)?(%s):null)", permJS, nodeJS), nil
	}
	return nodeJS, nil
}

func (c *ClientCompileContext) emitBrowserAttrVal(a *JsxAttributeNode) (string, error) {
	switch a.Kind {
	case JsxAttrBool:
		return "true", nil
	case JsxAttrString:
		b, _ := json.Marshal(a.Value)
		return string(b), nil
	case JsxAttrExpr:
		if _, isEv := isEventAttr(a.Name); isEv {
			// Inside browser-rendered JSX, event handler closes over current s, p, and any loop vars
			evSrc := a.Value
			trimmed := strings.TrimSpace(evSrc)
			if c.Comp != nil {
				if idx, ok := c.Comp.CallTriggers[trimmed]; ok {
					return fmt.Sprintf("(__s,__p,__e)=>{__s.__call(%d);}", idx), nil
				}
				if body, ok := c.Comp.LocalHandlers[trimmed]; ok {
					evSrc = body
				}
			}
			fnNode, err := ParseClientExpr(evSrc, a.ExprOffset)
			if err != nil {
				return "", NewError(c.Unit.File, c.Unit.Original, syntaxErrOffset(err, a.ExprOffset), "event handler syntax error: "+err.Error())
			}
			fn, ok := fnNode.(*cFunc)
			if !ok {
				// Forwarded handler prop
				return c.EmitRenderExpr(a.Value, a.ExprOffset)
			}
			evParam := "__e"
			extra := []string{}
			if len(fn.Params) > 0 && fn.Params[0] != "" && fn.Params[0] != "_" {
				evParam = fn.Params[0]
				extra = append(extra, evParam)
			}
			sub := c.cloneScope(ModeHandler, extra...)
			sub.NeedAsync = fn.Async
			sub.nestedFunc = ""
			sub.markEventParam(fn)
			sub.handlerDeps = &localHandlerState{compiled: make(map[string]*compiledLocalHandler)}
			var innerJS string
			if fn.Expr != nil {
				sub.stmtCall, _ = fn.Expr.(*cCall) // (its result is unused)
				eJS, err := sub.emitNode(fn.Expr, false)
				if err != nil {
					return "", err
				}
				innerJS = eJS + ";"
			} else {
				stmts, err := sub.emitStmts(fn.Body)
				if err != nil {
					return "", err
				}
				innerJS = stmts
			}
			if decls := formatLocalHandlerDecls(sub.handlerDeps); decls != "" {
				innerJS = decls + " " + innerJS
			}
			body := "{" + innerJS + "}"
			prefix := ""
			if sub.NeedAsync {
				prefix = "async "
			}
			c.SiteCounter = sub.SiteCounter
			return fmt.Sprintf("%s(__s,__p,%s)=>%s", prefix, jsName(evParam), body), nil
		}
		if isDataUnsafeAttr(a.Name) {
			return "", NewError(c.Unit.File, c.Unit.Original, a.ExprOffset, dataUnsafeAttrMessage(a.Name))
		}
		return c.EmitRenderExpr(a.Value, a.ExprOffset)
	}
	return "null", nil
}

func (c *ClientCompileContext) emitBrowserChildren(children []*JsxChildNode) ([]string, error) {
	var out, texts []string
	flush := func() {
		if len(texts) > 1 {
			out = append(out, "__pe.go.texts("+strings.Join(texts, ",")+")")
		} else {
			out = append(out, texts...)
		}
		texts = nil
	}
	for _, ch := range children {
		switch ch.Kind {
		case JsxChildText:
			b, _ := json.Marshal(ch.Text)
			texts = append(texts, string(b))
		case JsxChildElement:
			s, err := c.EmitBrowserJSX(ch.Element)
			if err != nil {
				return nil, err
			}
			flush()
			out = append(out, s)
		case JsxChildExpr:
			s, err := c.EmitRenderExpr(ch.Expr, ch.Offset)
			if err != nil {
				return nil, err
			}
			if strings.Contains(ch.Expr, "__lyn_jsx(") || strings.Contains(ch.Expr, "lyn.Map") || c.ExprIsNode(ch.Expr) {
				flush()
				out = append(out, s)
				continue
			}
			texts = append(texts, s)
		}
	}
	flush()
	return out, nil
}

func (c *ClientCompileContext) emitArgs(args []cNode) ([]string, error) {
	out := make([]string, len(args))
	for i, a := range args {
		s, err := c.emitNode(a, false)
		if err != nil {
			return nil, err
		}
		out[i] = s
	}
	return out, nil
}

func nodeOffset(n cNode) int {
	switch x := n.(type) {
	case *cIdent:
		return x.Offset
	case *cLit:
		return x.Offset
	case *cAssign:
		return x.Offset
	case *cIncDec:
		return x.Offset
	case *cCall:
		return x.Offset
	case *cIf:
		return x.Offset
	case *cFor:
		return x.Offset
	case *cForRange:
		return x.Offset
	case *cReturn:
		return x.Offset
	case *cMultiAssign:
		return x.Offset
	case *cVarDecl:
		return x.Offset
	case *cSwitch:
		return x.Offset
	case *cBranch:
		return x.Offset
	}
	return -1
}

func goStringToJS(raw string) string {
	if strings.HasPrefix(raw, "`") && strings.HasSuffix(raw, "`") {
		unquoted := raw[1 : len(raw)-1]
		b, _ := json.Marshal(unquoted)
		return string(b)
	}
	if strings.HasPrefix(raw, "'") && strings.HasSuffix(raw, "'") {
		// Single-quoted string in JSX sugar -> JSON double-quoted string
		inner := raw[1 : len(raw)-1]
		inner = strings.ReplaceAll(inner, `\'`, `'`)
		b, _ := json.Marshal(inner)
		return string(b)
	}
	if unq, err := strconv.Unquote(raw); err == nil {
		b, _ := json.Marshal(unq)
		return string(b)
	}
	return raw
}

// isEventAttr checks whether an attribute name is a PascalCase DOM event (onClick, onInput, onMount, onDoubleClick).
func isEventAttr(name string) (string, bool) {
	if len(name) < 3 || !strings.HasPrefix(name, "on") {
		return "", false
	}
	c := name[2]
	if c < 'A' || c > 'Z' {
		return "", false
	}
	rest := strings.ToLower(name[2:])
	if rest == "doubleclick" {
		return "dblclick", true
	}
	return rest, true
}

func splitTag(tag string) (pkgAlias, name string) {
	if i := strings.LastIndexByte(tag, '.'); i >= 0 {
		return tag[:i], tag[i+1:]
	}
	return "", tag
}

// ExprHasReactivity reports whether exprSrc references any state, context, live, call trigger,
// derived variable, or lyn.PagePath() (in a component with state) in comp.
func ExprHasReactivity(exprSrc string, comp *ComponentInfo) bool {
	if comp == nil || (len(comp.States) == 0 && len(comp.Derived) == 0 && len(comp.CallTriggers) == 0 && len(comp.ReactiveParams) == 0) {
		return false
	}
	toks, err := lexClient(exprSrc, 0)
	if err != nil {
		return false
	}
	hasStates := len(comp.States) > 0
	for i, t := range toks {
		if t.Kind != tkIdent {
			continue
		}
		if hasStates && t.Val == "lyn" && i+3 < len(toks) && toks[i+1].Val == "." && toks[i+2].Val == "PagePath" && toks[i+3].Val == "(" {
			return true
		}
		// Skip property access right after `.`
		if i > 0 && toks[i-1].Val == "." {
			continue
		}
		if _, ok := comp.StateMap[t.Val]; ok {
			return true
		}
		if _, ok := comp.Derived[t.Val]; ok {
			return true
		}
		if _, ok := comp.CallTriggers[t.Val]; ok {
			return true
		}
		if _, ok := comp.ReactiveParams[t.Val]; ok {
			return true
		}
		if comp.callsReactive(t.Val) {
			return true
		}
	}
	return false
}

// DesugarGoExpr rewrites JSX expression sugar (ternary `cond ? a : b`)
// into valid Go code for SSR emission! Standard Go expressions without ternary pass through
// with only `__lyn_jsx(id)` placeholders expanded so all Go syntax (func literals, map literals, types) stays intact.
func DesugarGoExpr(exprSrc string, isNodeResult bool, jsxEmitter func(id int) (string, error)) (string, error) {
	node, err := ParseClientExpr(exprSrc, 0)
	if err != nil || !containsTernary(node) {
		return substituteJSXPlaceholders(exprSrc, jsxEmitter)
	}
	return emitDesugaredGo(node, isNodeResult, jsxEmitter)
}

func containsTernary(n cNode) bool {
	switch x := n.(type) {
	case *cTernary:
		return true
	case *cUnary:
		return containsTernary(x.X)
	case *cBinary:
		if x.Op == "&&" && containsJSX(x.Right) {
			return true
		}
		return containsTernary(x.Left) || containsTernary(x.Right)
	case *cCall:
		if containsTernary(x.Callee) {
			return true
		}
		for _, a := range x.Args {
			if containsTernary(a) {
				return true
			}
		}
	case *cFunc:
		if x.Expr != nil && containsTernary(x.Expr) {
			return true
		}
		for _, s := range x.Body {
			if containsTernary(s) {
				return true
			}
		}
	case *cReturn:
		return x.Value != nil && containsTernary(x.Value)
	}
	return false
}

func emitDesugaredGo(n cNode, isNode bool, jsxEmitter func(id int) (string, error)) (string, error) {
	switch x := n.(type) {
	case *cJSXRef:
		return jsxEmitter(x.ID)
	case *cTernary:
		cond, err := emitDesugaredGo(x.Cond, false, jsxEmitter)
		if err != nil {
			return "", err
		}
		th, err := emitDesugaredGo(x.Then, isNode, jsxEmitter)
		if err != nil {
			return "", err
		}
		el, err := emitDesugaredGo(x.Else, isNode, jsxEmitter)
		if err != nil {
			return "", err
		}
		if isNode || containsJSX(x.Then) || containsJSX(x.Else) {
			return fmt.Sprintf("func() lyn.Node { if %s { return %s }; return %s }()", cond, wrapAsNode(x.Then, th), wrapAsNode(x.Else, el)), nil
		}
		return fmt.Sprintf("lyn.If(%s, %s, %s)", cond, th, el), nil
	case *cLit:
		if x.Kind == "nil" {
			return "nil", nil
		}
		if x.Kind == "str" && strings.HasPrefix(x.Raw, "'") && len(x.Raw) > 3 {
			return goStringToJS(x.Raw), nil
		}
		return x.Raw, nil
	case *cIdent:
		return x.Name, nil
	case *cUnary:
		v, err := emitDesugaredGo(x.X, false, jsxEmitter)
		if err != nil {
			return "", err
		}
		return "(" + x.Op + v + ")", nil
	case *cBinary:
		l, err := emitDesugaredGo(x.Left, false, jsxEmitter)
		if err != nil {
			return "", err
		}
		if x.Op == "&&" && containsJSX(x.Right) {
			r, err := emitDesugaredGo(x.Right, true, jsxEmitter)
			if err != nil {
				return "", err
			}
			return fmt.Sprintf("func() lyn.Node { if %s { return %s }; return nil }()", l, wrapAsNode(x.Right, r)), nil
		}
		r, err := emitDesugaredGo(x.Right, false, jsxEmitter)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("(%s %s %s)", l, x.Op, r), nil
	case *cMember:
		o, err := emitDesugaredGo(x.Obj, false, jsxEmitter)
		if err != nil {
			return "", err
		}
		return o + "." + x.Prop, nil
	case *cIndex:
		o, err := emitDesugaredGo(x.Obj, false, jsxEmitter)
		if err != nil {
			return "", err
		}
		k, err := emitDesugaredGo(x.Key, false, jsxEmitter)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("%s[%s]", o, k), nil
	case *cCall:
		callee, err := emitDesugaredGo(x.Callee, false, jsxEmitter)
		if err != nil {
			return "", err
		}
		args := make([]string, len(x.Args))
		for i, a := range x.Args {
			s, err := emitDesugaredGo(a, false, jsxEmitter)
			if err != nil {
				return "", err
			}
			args[i] = s
		}
		return fmt.Sprintf("%s(%s)", callee, strings.Join(args, ", ")), nil
	case *cFunc:
		if x.RawSrc != "" {
			return substituteJSXPlaceholders(x.RawSrc, jsxEmitter)
		}
		return "", fmt.Errorf("cannot desugar Go node %T", n)
	default:
		return "", fmt.Errorf("cannot desugar Go node %T", n)
	}
}

func containsJSX(n cNode) bool {
	switch x := n.(type) {
	case *cJSXRef:
		return true
	case *cTernary:
		return containsJSX(x.Then) || containsJSX(x.Else)
	case *cBinary:
		return containsJSX(x.Left) || containsJSX(x.Right)
	}
	return false
}

func wrapAsNode(n cNode, goExpr string) string {
	if lit, ok := n.(*cLit); ok && lit.Kind == "nil" {
		return "nil"
	}
	if containsJSX(n) {
		return goExpr
	}
	return fmt.Sprintf("lyn.Text(%s)", goExpr)
}

func substituteJSXPlaceholders(src string, jsxEmitter func(id int) (string, error)) (string, error) {
	const prefix = "__lyn_jsx("
	var out strings.Builder
	i := 0
	for i < len(src) {
		idx := strings.Index(src[i:], prefix)
		if idx < 0 {
			out.WriteString(src[i:])
			break
		}
		out.WriteString(src[i : i+idx])
		numStart := i + idx + len(prefix)
		closeIdx := strings.IndexByte(src[numStart:], ')')
		if closeIdx < 0 {
			out.WriteString(src[i+idx:])
			break
		}
		id, err := strconv.Atoi(strings.TrimSpace(src[numStart : numStart+closeIdx]))
		if err != nil {
			return "", err
		}
		rep, err := jsxEmitter(id)
		if err != nil {
			return "", err
		}
		out.WriteString(rep)
		i = numStart + closeIdx + 1
	}
	return out.String(), nil
}

// optionalPropZeros returns `"name":<zero>` entries for the optional props of comp that a browser
// component tag omitted, mirroring the Go zero value the server render passes.
func (c *ClientCompileContext) optionalPropZeros(comp *ComponentInfo, passed map[string]bool) []string {
	var out []string
	for _, p := range comp.Params {
		if !p.Optional || p.IsNode || p.IsHandler || passed[p.Name] {
			continue
		}
		var imports map[string]string
		if comp.Unit != nil {
			imports = comp.Unit.Imports
		}
		out = append(out, fmt.Sprintf("%s:%s", jsonKey(p.Name), c.zeroJS(canonType(p.Type, imports, comp.PkgImport), 0)))
	}
	return out
}
