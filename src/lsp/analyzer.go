package lsp

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode/utf16"

	"github.com/lynjsx/lyn-go/src/compiler"
)

// Position represents a 0-based LSP text document position (UTF-16 code units).
type Position struct {
	Line      int `json:"line"`
	Character int `json:"character"`
}

// Range represents a span between Start and End positions in a document.
type Range struct {
	Start Position `json:"start"`
	End   Position `json:"end"`
}

// Diagnostic represents a compiler error or warning in LSP 3.17 format.
type Diagnostic struct {
	Range    Range  `json:"range"`
	Severity int    `json:"severity"`
	Source   string `json:"source"`
	Message  string `json:"message"`
}

// MarkupContent represents formatted documentation text (e.g. markdown).
type MarkupContent struct {
	Kind  string `json:"kind"`
	Value string `json:"value"`
}

// CompletionItem represents a single LSP autocomplete suggestion.
type CompletionItem struct {
	Label            string         `json:"label"`
	Kind             int            `json:"kind"`
	Detail           string         `json:"detail,omitempty"`
	Documentation    *MarkupContent `json:"documentation,omitempty"`
	InsertText       string         `json:"insertText,omitempty"`
	InsertTextFormat int            `json:"insertTextFormat,omitempty"`
}

// Hover represents an LSP hover card with Markdown contents and optional highlight range.
type Hover struct {
	Contents MarkupContent `json:"contents"`
	Range    *Range        `json:"range,omitempty"`
}

// Location represents a target file URI and range for Go to Definition.
type Location struct {
	URI   string `json:"uri"`
	Range Range  `json:"range"`
}

// DocumentSymbol represents a top-level symbol in the editor outline view.
type DocumentSymbol struct {
	Name           string `json:"name"`
	Detail         string `json:"detail,omitempty"`
	Kind           int    `json:"kind"`
	Range          Range  `json:"range"`
	SelectionRange Range  `json:"selectionRange"`
}

// LSP completion item kinds.
const (
	completionKindMethod   = 2
	completionKindFunction = 3
	completionKindField    = 5
	completionKindClass    = 7
	completionKindModule   = 9
	completionKindProperty = 10
	completionKindEvent    = 23
)

// LSP document symbol kinds.
const (
	symbolKindClass    = 5
	symbolKindFunction = 12
)

type builtinDoc struct {
	Name      string
	Signature string
	Doc       string
	Snippet   string
	Kind      int
}

var lynBuiltins = []builtinDoc{
	{
		Name:      "State",
		Signature: "func State[T any](initial T) T",
		Doc:       "Declares reactive component state. Updating the variable triggers fine-grained browser DOM updates.",
		Snippet:   "State(${1:initial})",
		Kind:      completionKindFunction,
	},
	{
		Name:      "Context",
		Signature: "func Context[T any](key string, initial T) T",
		Doc:       "Declares shared reactive page context synced across sibling and nested islands.",
		Snippet:   "Context(${1:\"key\"}, ${2:initial})",
		Kind:      completionKindFunction,
	},
	{
		Name:      "Live",
		Signature: "func Live[T any](initial T) T",
		Doc:       "Subscribes component state to automatic realtime database read-tracked updates.",
		Snippet:   "Live(${1:ListItems()})",
		Kind:      completionKindFunction,
	},
	{
		Name:      "LiveChannel",
		Signature: "func LiveChannel[T any](channel string, initial T) T",
		Doc:       "Subscribes component state to an explicit realtime live channel.",
		Snippet:   "LiveChannel(${1:\"channel\"}, ${2:initial})",
		Kind:      completionKindFunction,
	},
	{
		Name:      "Call",
		Signature: "func Call[T any](target any, opts ...CallOption) (data T, status string, errMsg string, loading bool, run func(...any), progress int)",
		Doc:       "Declares a reactive browser fetch, file upload, or RPC call with race protection and AbortController cleanup.",
		Snippet:   "Call(${1:\"/api/items\"})",
		Kind:      completionKindFunction,
	},
	{
		Name:      "CallMethod",
		Signature: "func CallMethod(m string) CallOption",
		Doc:       "Sets the HTTP method (e.g. \"POST\", \"PUT\", \"DELETE\") for a lyn.Call().",
		Snippet:   "CallMethod(${1:\"POST\"})",
		Kind:      completionKindFunction,
	},
	{
		Name:      "CallLazy",
		Signature: "func CallLazy(lazy bool) CallOption",
		Doc:       "Controls whether lyn.Call() waits for manual trigger invocation instead of running on mount.",
		Snippet:   "CallLazy(${1:true})",
		Kind:      completionKindFunction,
	},
	{
		Name:      "CallBody",
		Signature: "func CallBody(b any) CallOption",
		Doc:       "Sets the request body (JSON value, string, File/Blob, or FormData) for a lyn.Call().",
		Snippet:   "CallBody(${1:payload})",
		Kind:      completionKindFunction,
	},
	{
		Name:      "CallHeaders",
		Signature: "func CallHeaders(h map[string]string) CallOption",
		Doc:       "Sets extra HTTP request headers for a lyn.Call().",
		Snippet:   "CallHeaders(map[string]string{${1}})",
		Kind:      completionKindFunction,
	},
	{
		Name:      "CallCredentials",
		Signature: "func CallCredentials(c string) CallOption",
		Doc:       "Sets the fetch/XHR credentials mode (e.g. \"include\", \"same-origin\") for a lyn.Call().",
		Snippet:   "CallCredentials(${1:\"include\"})",
		Kind:      completionKindFunction,
	},
	{
		Name:      "Navigate",
		Signature: "func Navigate(url string, opts ...NavOption)",
		Doc:       "Navigates to another route from an event handler (SPA swap by default).",
		Snippet:   "Navigate(${1:\"/\"})",
		Kind:      completionKindFunction,
	},
	{
		Name:      "WithShallow",
		Signature: "func WithShallow() NavOption",
		Doc:       "Updates the browser URL via History API without fetching or swapping page HTML.",
		Snippet:   "WithShallow()",
		Kind:      completionKindFunction,
	},
	{
		Name:      "WithReplace",
		Signature: "func WithReplace() NavOption",
		Doc:       "Replaces the current history entry instead of pushing a new entry during navigation.",
		Snippet:   "WithReplace()",
		Kind:      completionKindFunction,
	},
	{
		Name:      "WithReload",
		Signature: "func WithReload() NavOption",
		Doc:       "Forces a full browser page reload instead of an in-place SPA swap.",
		Snippet:   "WithReload()",
		Kind:      completionKindFunction,
	},
	{
		Name:      "WithTitle",
		Signature: "func WithTitle(title string) NavOption",
		Doc:       "Sets the document title during a shallow lyn.Navigate() call.",
		Snippet:   "WithTitle(${1:\"Title\"})",
		Kind:      completionKindFunction,
	},
	{
		Name:      "PageTitle",
		Signature: "func PageTitle(title string)",
		Doc:       "Sets `<title>` during SSR and updates `document.title` reactively when referenced state changes.",
		Snippet:   "PageTitle(${1:\"Page Title\"})",
		Kind:      completionKindFunction,
	},
	{
		Name:      "PageHead",
		Signature: "func PageHead(fragment string)",
		Doc:       "Injects raw `<meta>`, `<link>`, or `<style>` tags into `<head>` during SSR and updates reactively.",
		Snippet:   "PageHead(${1:`<meta name=\"description\" content=\"\">`})",
		Kind:      completionKindFunction,
	},
	{
		Name:      "PagePath",
		Signature: "func PagePath() string",
		Doc:       "Returns the current URL pathname (SSR and reactive across SPA navigation).",
		Snippet:   "PagePath()",
		Kind:      completionKindFunction,
	},
	{
		Name:      "PageRedirect",
		Signature: "func PageRedirect(target string, status ...int)",
		Doc:       "Redirects during SSR (HTTP 302/301) or reactively in the browser via replace navigation.",
		Snippet:   "PageRedirect(${1:\"/login\"})",
		Kind:      completionKindFunction,
	},
	{
		Name:      "URL",
		Signature: "func URL(path string) string",
		Doc:       "The address of one of the app's pages, with the folder App.Mount put the app in.",
		Snippet:   "URL(${1:\"/cart\"})",
		Kind:      completionKindFunction,
	},
	{
		Name:      "PageStatus",
		Signature: "func PageStatus(code int)",
		Doc:       "Sets the HTTP response status code during server-side rendering.",
		Snippet:   "PageStatus(${1:200})",
		Kind:      completionKindFunction,
	},
	{
		Name:      "PageContext",
		Signature: "func PageContext() context.Context",
		Doc:       "Returns the active request `context.Context` during SSR.",
		Snippet:   "PageContext()",
		Kind:      completionKindFunction,
	},
	{
		Name:      "PageRequest",
		Signature: "func PageRequest() *http.Request",
		Doc:       "Returns the `*http.Request` of the page being rendered (nil when the render has none). Only in a component's body.",
		Snippet:   "PageRequest()",
		Kind:      completionKindFunction,
	},
	{
		Name:      "PageCookie",
		Signature: "func PageCookie(name string) string",
		Doc:       "Reads a cookie value from the current HTTP request during SSR.",
		Snippet:   "PageCookie(${1:\"session\"})",
		Kind:      completionKindFunction,
	},
	{
		Name:      "Query",
		Signature: "func Query(name string, defaultVal ...string) string",
		Doc:       "Reads a URL query parameter string with an optional default value.",
		Snippet:   "Query(${1:\"q\"}, ${2:\"\"})",
		Kind:      completionKindFunction,
	},
	{
		Name:      "QueryInt",
		Signature: "func QueryInt(name string, defaultVal int) int",
		Doc:       "Reads an integer URL query parameter with a default value.",
		Snippet:   "QueryInt(${1:\"page\"}, ${2:1})",
		Kind:      completionKindFunction,
	},
	{
		Name:      "QueryBool",
		Signature: "func QueryBool(name string, defaultVal bool) bool",
		Doc:       "Reads a boolean URL query parameter with a default value.",
		Snippet:   "QueryBool(${1:\"active\"}, ${2:false})",
		Kind:      completionKindFunction,
	},
	{
		Name:      "ZIndex",
		Signature: "func ZIndex(layer string, offset ...int) int",
		Doc:       "Returns the managed z-index value for a named UI layer (`base`, `sticky`, `dropdown`, `overlay`, `drawer`, `modal`, `popover`, `toast`, `tooltip`).",
		Snippet:   "ZIndex(${1:\"modal\"})",
		Kind:      completionKindFunction,
	},
	{
		Name:      "ZIndexNext",
		Signature: "func ZIndexNext(layer ...string) int",
		Doc:       "Allocates the next stacked z-index above active instances in a named UI layer.",
		Snippet:   "ZIndexNext(${1:\"modal\"})",
		Kind:      completionKindFunction,
	},
	{
		Name:      "ZIndexCurrent",
		Signature: "func ZIndexCurrent(layer ...string) int",
		Doc:       "Returns the highest active z-index in a named UI layer (or its base value when empty).",
		Snippet:   "ZIndexCurrent(${1:\"modal\"})",
		Kind:      completionKindFunction,
	},
	{
		Name:      "ZIndexRelease",
		Signature: "func ZIndexRelease(layer string, value int) bool",
		Doc:       "Releases a z-index slot previously allocated by `lyn.ZIndexNext()`.",
		Snippet:   "ZIndexRelease(${1:\"modal\"}, ${2:z})",
		Kind:      completionKindFunction,
	},
	{
		Name:      "Map",
		Signature: "func Map[T any](items []T, fn func(T) Node) Node",
		Doc:       "Transforms a slice of items into a Fragment of JSX nodes (SSR and browser reactive).",
		Snippet:   "Map(${1:items}, func(item ${2:Item}) lyn.Node { return (${3}) })",
		Kind:      completionKindFunction,
	},
	{
		Name:      "MapIndexed",
		Signature: "func MapIndexed[T any](items []T, fn func(int, T) Node) Node",
		Doc:       "Transforms a slice with element indices into a Fragment of JSX nodes.",
		Snippet:   "MapIndexed(${1:items}, func(i int, item ${2:Item}) lyn.Node { return (${3}) })",
		Kind:      completionKindFunction,
	},
	{
		Name:      "Filter",
		Signature: "func Filter[T any](items []T, fn func(T) bool) []T",
		Doc:       "Returns a new slice containing only elements matching the predicate (SSR and browser reactive).",
		Snippet:   "Filter(${1:items}, func(item ${2:Item}) bool { return ${3:true} })",
		Kind:      completionKindFunction,
	},
	{
		Name:      "If",
		Signature: "func If[T any](cond bool, a, b T) T",
		Doc:       "Inline conditional expression helper returning `a` when `cond` is true, else `b`.",
		Snippet:   "If(${1:cond}, ${2:a}, ${3:b})",
		Kind:      completionKindFunction,
	},
	{
		Name:      "SumBy",
		Signature: "func SumBy[T any, V Number](items []T, fn func(T) V) V",
		Doc:       "Sums numeric values extracted from each element in a slice (SSR and browser reactive).",
		Snippet:   "SumBy(${1:items}, func(item ${2:Item}) ${3:float64} { return ${4:item.Price} })",
		Kind:      completionKindFunction,
	},
	{
		Name:      "FormatNumber",
		Signature: "func FormatNumber(val float64, decimals int) string",
		Doc:       "Formats a number with thousands separators and fixed decimal places (SSR and browser reactive).",
		Snippet:   "FormatNumber(${1:val}, ${2:2})",
		Kind:      completionKindFunction,
	},
	{
		Name:      "UploadedFile",
		Signature: "type UploadedFile struct { Name, MIME, Field string; Size int64; Data []byte } // + Open() (multipart.File, error), Bytes() ([]byte, error), SaveTo(path string) error, Validate(UploadRules) error, Hash() string",
		Doc:       "A multipart file uploaded to a `//lyn:route` endpoint. Files up to `App.UploadMemoryLimit` (8 MiB) are in `Data`; larger ones stay in a temp file (`Data == nil`) removed after the request, so read content with `Open`, `Bytes` or `SaveTo`.",
		Snippet:   "UploadedFile",
		Kind:      completionKindClass,
	},
	{
		Name:      "UploadedFileFromContext",
		Signature: "func UploadedFileFromContext(ctx context.Context, field string) (*UploadedFile, bool)",
		Doc:       "Extracts the first uploaded file attached to `ctx` for the given multipart form field.",
		Snippet:   "UploadedFileFromContext(${1:ctx}, ${2:\"file\"})",
		Kind:      completionKindFunction,
	},
	{
		Name:      "NewRpcError",
		Signature: "func NewRpcError(message string, status int, data ...any) *RpcError",
		Doc:       "Creates an HTTP-status-aware RPC or endpoint error returned cleanly to the browser client.",
		Snippet:   "NewRpcError(${1:\"error\"}, ${2:400})",
		Kind:      completionKindFunction,
	},
}

var lynBuiltinByName map[string]builtinDoc

var htmlTags = []string{
	"div", "section", "article", "main", "header", "footer", "nav", "aside",
	"h1", "h2", "h3", "h4", "p", "span", "a", "button", "form", "input",
	"textarea", "select", "option", "label", "table", "thead", "tbody",
	"tr", "th", "td", "ul", "ol", "li", "img", "pre", "code", "strong", "em",
}

var jsxAttrs = []string{
	"class", "id", "style", "key", "href", "type", "value", "placeholder", "disabled", "role",
}

var jsxEvents = []string{
	"onClick", "onInput", "onChange", "onSubmit", "onMount",
	"onDragStart", "onDragOver", "onDrop", "onDragEnd", "onKeyDown",
	"onKeyUp", "onFocus", "onBlur",
}

var goBrowserStdlib = []string{
	"len", "append", "min", "max", "delete",
	"fmt.Sprintf", "fmt.Sprint",
	"strings.ToLower", "strings.ToUpper", "strings.TrimSpace", "strings.Trim",
	"strings.TrimPrefix", "strings.TrimSuffix", "strings.Contains",
	"strings.HasPrefix", "strings.HasSuffix", "strings.Index", "strings.LastIndex",
	"strings.Count", "strings.ReplaceAll", "strings.Replace", "strings.Split",
	"strings.Join", "strings.Fields", "strings.Repeat", "strings.EqualFold",
	"strconv.Itoa", "strconv.Atoi", "strconv.FormatInt", "strconv.FormatFloat",
	"strconv.FormatBool", "strconv.ParseFloat", "strconv.ParseInt", "strconv.ParseBool",
	"math.Abs", "math.Ceil", "math.Floor", "math.Round", "math.Min", "math.Max", "math.Pow", "math.Sqrt",
	"slices.Contains", "slices.Index", "slices.Clone", "slices.Reverse", "slices.Sort",
	"maps.Keys", "maps.Values", "maps.Clone",
	"url.QueryEscape", "url.QueryUnescape", "url.PathEscape",
	"utf8.RuneCountInString",
}

var goBrowserStdlibSet map[string]bool

func init() {
	lynBuiltinByName = make(map[string]builtinDoc, len(lynBuiltins))
	for _, b := range lynBuiltins {
		lynBuiltinByName[b.Name] = b
	}
	goBrowserStdlibSet = make(map[string]bool, len(goBrowserStdlib))
	for _, fn := range goBrowserStdlib {
		goBrowserStdlibSet[fn] = true
	}
}

var (
	reLynDot        = regexp.MustCompile(`\blyn\.[A-Za-z0-9_]*$`)
	reLynDotImport  = regexp.MustCompile(`(?m)(?:^import|^\s)\s*\.\s+"github\.com/lynjsx/lyn-go/lyn"`)
	reOpenTag       = regexp.MustCompile(`<([A-Za-z0-9_.]*)$`)
	reInsideTag     = regexp.MustCompile(`<([A-Za-z_][A-Za-z0-9_.]*)\s+[^<>]*$`)
	reFuncDecl      = regexp.MustCompile(`(?m)^func\s+([A-Za-z_][A-Za-z0-9_]*)\s*\(([^)]*)\)([^\n{]*)`)
	reTokenAtOffset = regexp.MustCompile(`^(?:</?[A-Za-z][\w.-]*|[A-Za-z_][A-Za-z0-9_]*)`)
)

// Analyzer provides static analysis for `.lyng` files: live compiler diagnostics,
// context-aware completions, Markdown hover cards, cross-file go-to-definition, and document symbols.
type Analyzer struct{}

// NewAnalyzer constructs a new LSP Analyzer.
func NewAnalyzer() *Analyzer {
	return &Analyzer{}
}

// URIToPath converts a `file://` URI into a filesystem path (or "" for non-file URIs).
func URIToPath(uri string) string {
	if !strings.HasPrefix(uri, "file://") {
		return ""
	}
	u, err := url.Parse(uri)
	if err != nil {
		return ""
	}
	p := u.Path
	if len(p) >= 3 && p[0] == '/' && isASCIIAlpha(p[1]) && p[2] == ':' {
		p = p[1:]
	}
	return p
}

// PathToURI converts a filesystem path into a canonical `file://` URI.
func PathToURI(path string) string {
	norm := strings.ReplaceAll(filepath.ToSlash(path), "\\", "/")
	if len(norm) >= 2 && isASCIIAlpha(norm[0]) && norm[1] == ':' {
		norm = "/" + norm
	}
	parts := strings.Split(norm, "/")
	for i, seg := range parts {
		if i == 1 && len(seg) == 2 && isASCIIAlpha(seg[0]) && seg[1] == ':' {
			continue
		}
		parts[i] = url.PathEscape(seg)
	}
	return "file://" + strings.Join(parts, "/")
}

// FindProjectRoot walks up from filePath looking for `lyn.json` or `go.mod`.
func FindProjectRoot(filePath string) string {
	if strings.TrimSpace(filePath) == "" {
		return ""
	}
	abs, err := filepath.Abs(filePath)
	if err != nil {
		return ""
	}
	dir := abs
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		dir = filepath.Dir(dir)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "lyn.json")); err == nil {
			return dir
		}
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z')
}

func offsetToPosition(text string, byteOffset int) Position {
	if byteOffset < 0 {
		byteOffset = 0
	}
	if byteOffset > len(text) {
		byteOffset = len(text)
	}
	prefix := text[:byteOffset]
	line := strings.Count(prefix, "\n")
	lastNL := strings.LastIndexByte(prefix, '\n')
	lineSlice := prefix
	if lastNL >= 0 {
		lineSlice = prefix[lastNL+1:]
	}
	return Position{
		Line:      line,
		Character: len(utf16.Encode([]rune(lineSlice))),
	}
}

func positionToOffset(text string, line, character int) int {
	lines := strings.Split(text, "\n")
	if line < 0 {
		line = 0
	}
	if line >= len(lines) {
		line = len(lines) - 1
	}
	offset := 0
	for i := 0; i < line; i++ {
		offset += len(lines[i]) + 1
	}
	if character <= 0 {
		return offset
	}
	units := 0
	for idx, r := range lines[line] {
		rLen := len(utf16.Encode([]rune{r}))
		if units+rLen > character {
			return offset + idx
		}
		units += rLen
		if units == character {
			return offset + idx + len(string(r))
		}
	}
	return offset + len(lines[line])
}

type analyzedDoc struct {
	projRoot    string
	filePath    string
	relSlash    string
	project     *compiler.ProjectResult
	single      *compiler.CompiledFile
	units       []*compiler.SourceUnit
	currentUnit *compiler.SourceUnit
	rpcSet      map[string]bool
	panicErr    error // set when the compiler panicked on this buffer
}

func (a *Analyzer) analyze(uri, text string) analyzedDoc {
	filePath := URIToPath(uri)
	projRoot := FindProjectRoot(filePath)
	doc := analyzedDoc{
		projRoot: projRoot,
		filePath: filePath,
		rpcSet:   make(map[string]bool),
	}

	if projRoot != "" {
		rel, _ := filepath.Rel(projRoot, filePath)
		doc.relSlash = filepath.ToSlash(rel)
		res, err := safeCompileProjectWithOverrides(projRoot, map[string]string{filePath: text})
		if res == nil && err != nil {
			doc.panicErr = err
		}
		doc.project = res
		if res != nil {
			doc.units = res.Units
			for _, u := range res.Units {
				if u.File == doc.relSlash || u.File == filePath {
					doc.currentUnit = u
					break
				}
			}
			for _, fn := range res.RPCFuncs {
				doc.rpcSet[fn.FQN] = true
			}
		}
		return doc
	}

	fname := "memory.lyng"
	if filePath != "" {
		fname = filepath.Base(filePath)
	}
	cf, err := safeCompileSingleFile(fname, text)
	if cf == nil && err != nil {
		doc.panicErr = err
	}
	doc.single = cf
	if cf != nil {
		if cf.Unit != nil {
			doc.units = []*compiler.SourceUnit{cf.Unit}
			doc.currentUnit = cf.Unit
		}
		for fqn := range cf.ServerCalls {
			doc.rpcSet[fqn] = true
		}
	}
	return doc
}

// Diagnostics compiles text (in project context when inside a project, or standalone otherwise)
// and returns LSP 3.17 Diagnostics with 0-based line/character ranges.
func (a *Analyzer) Diagnostics(uri, text string) []Diagnostic {
	diags, _ := a.diagnostics(uri, text)
	return diags
}

func (a *Analyzer) diagnostics(uri, text string) ([]Diagnostic, analyzedDoc) {
	doc := a.analyze(uri, text)
	diags := make([]Diagnostic, 0)

	var errs []*compiler.CompileError
	if doc.project != nil {
		for _, e := range doc.project.Errors {
			if e.File == doc.relSlash || e.File == doc.filePath ||
				(!strings.Contains(e.File, "/") && doc.filePath != "" && e.File == filepath.Base(doc.filePath)) {
				errs = append(errs, e)
			}
		}
	} else if doc.single != nil {
		errs = doc.single.Errors
	} else if doc.panicErr != nil {
		errs = []*compiler.CompileError{{Message: doc.panicErr.Error()}}
	}

	for _, e := range errs {
		msg := e.Message
		if e.Suggestion != "" {
			msg += " " + e.Suggestion
		}
		var start, end Position
		if e.Offset > 0 && e.Offset <= len(text) {
			start = offsetToPosition(text, e.Offset)
			tokLen := tokenLengthAt(text, e.Offset)
			endOff := e.Offset + tokLen
			if endOff > len(text) {
				endOff = len(text)
			}
			end = offsetToPosition(text, endOff)
		} else if e.Line > 0 {
			line := e.Line - 1
			col := e.Col - 1
			if col < 0 {
				col = 0
			}
			start = Position{Line: line, Character: col}
			end = Position{Line: line, Character: col + 1}
		} else {
			start = Position{Line: 0, Character: 0}
			end = Position{Line: 0, Character: 1}
		}
		if end == start {
			end.Character++
		}
		diags = append(diags, Diagnostic{
			Range:    Range{Start: start, End: end},
			Severity: 1,
			Source:   "lyn",
			Message:  msg,
		})
	}
	return diags, doc
}

// Complete returns context-aware LSP completion items at the 0-based (line, character) cursor.
func (a *Analyzer) Complete(uri, text string, line, character int) []CompletionItem {
	offset := positionToOffset(text, line, character)
	before := text[:offset]

	// 1. After `lyn.` -> all Lyn builtins
	if reLynDot.MatchString(before) {
		items := make([]CompletionItem, 0, len(lynBuiltins))
		for _, b := range lynBuiltins {
			items = append(items, CompletionItem{
				Label:            b.Name,
				Kind:             b.Kind,
				Detail:           b.Signature,
				Documentation:    &MarkupContent{Kind: "markdown", Value: b.Doc},
				InsertText:       b.Snippet,
				InsertTextFormat: 2,
			})
		}
		return items
	}

	doc := a.analyze(uri, text)

	// 2. After `<` -> project components + standard HTML tags
	if reOpenTag.MatchString(before) {
		items := make([]CompletionItem, 0, len(htmlTags)+8)
		for _, comp := range collectComponents(doc, text) {
			items = append(items, CompletionItem{
				Label:            comp.Name,
				Kind:             completionKindClass,
				Detail:           "Lyn Component · " + comp.FQN,
				InsertText:       comp.Name + " $1/>",
				InsertTextFormat: 2,
			})
		}
		for _, tag := range htmlTags {
			items = append(items, CompletionItem{
				Label:      tag,
				Kind:       completionKindProperty,
				Detail:     "HTML element",
				InsertText: tag,
			})
		}
		return items
	}

	// 3. Inside `<Component ...` or `<tag ...` -> component props + JSX attrs + JSX events
	if m := reInsideTag.FindStringSubmatch(before); len(m) == 2 && !strings.HasSuffix(strings.TrimRight(before, " \t"), "{") {
		tag := m[1]
		items := make([]CompletionItem, 0, len(jsxAttrs)+len(jsxEvents)+4)
		short := shortSymbol(tag)
		if len(short) > 0 && short[0] >= 'A' && short[0] <= 'Z' {
			if comp := lookupComponent(doc, tag); comp != nil {
				for _, p := range comp.Params {
					if p.Name == "" || p.Name == "children" {
						continue
					}
					items = append(items, CompletionItem{
						Label:            p.Name,
						Kind:             completionKindField,
						Detail:           p.Name + " " + p.Type,
						InsertText:       p.Name + "={${1}}",
						InsertTextFormat: 2,
					})
				}
			}
		}
		for _, attr := range jsxAttrs {
			items = append(items, CompletionItem{
				Label:            attr,
				Kind:             completionKindProperty,
				Detail:           "JSX attribute",
				InsertText:       attr + `="${1}"`,
				InsertTextFormat: 2,
			})
		}
		for _, ev := range jsxEvents {
			items = append(items, CompletionItem{
				Label:            ev,
				Kind:             completionKindEvent,
				Detail:           "Lyn event handler",
				InsertText:       ev + "={() => { ${1} }}",
				InsertTextFormat: 2,
			})
		}
		return items
	}

	// 4. General expression context -> lyn module, project components, project server RPC functions, Go browser stdlib
	items := make([]CompletionItem, 0, len(goBrowserStdlib)+16)
	items = append(items, CompletionItem{
		Label:      "lyn",
		Kind:       completionKindModule,
		Detail:     "github.com/lynjsx/lyn-go/lyn — reactive state, live, call, page, and UI helpers",
		InsertText: "lyn.",
	})

	for _, comp := range collectComponents(doc, text) {
		items = append(items, CompletionItem{
			Label:            comp.Name,
			Kind:             completionKindClass,
			Detail:           "Lyn Component · " + comp.FQN,
			InsertText:       comp.Name,
			InsertTextFormat: 1,
		})
	}

	for _, fn := range collectFunctions(doc, text) {
		detail := "Server RPC · " + fn.FQN
		if fn.Directives.Route != "" {
			detail = "Endpoint · " + fn.FQN
		}
		items = append(items, CompletionItem{
			Label:            fn.Name,
			Kind:             completionKindFunction,
			Detail:           detail,
			InsertText:       fn.Name + "(${1})",
			InsertTextFormat: 2,
		})
	}

	for _, helper := range goBrowserStdlib {
		items = append(items, CompletionItem{
			Label:            helper,
			Kind:             completionKindFunction,
			Detail:           "Go browser stdlib helper (SSR + JS)",
			InsertText:       helper + "(${1})",
			InsertTextFormat: 2,
		})
	}

	// A file with `import . ".../lyn"` gets lyn's names bare
	if reLynDotImport.MatchString(text) {
		for _, b := range lynBuiltins {
			items = append(items, CompletionItem{
				Label:            b.Name,
				Kind:             b.Kind,
				Detail:           b.Signature,
				Documentation:    &MarkupContent{Kind: "markdown", Value: b.Doc},
				InsertText:       b.Snippet,
				InsertTextFormat: 2,
			})
		}
	}

	return items
}

// Hover returns a Markdown documentation card for the symbol at (line, character), or nil.
func (a *Analyzer) Hover(uri, text string, line, character int) *Hover {
	offset := positionToOffset(text, line, character)
	word, startOff, endOff, ok := wordAt(text, offset)
	if !ok {
		return nil
	}
	rng := &Range{
		Start: offsetToPosition(text, startOff),
		End:   offsetToPosition(text, endOff),
	}

	// 1. Check `lyn.<Builtin>`
	if strings.HasPrefix(word, "lyn.") {
		name := strings.TrimPrefix(word, "lyn.")
		if b, found := lynBuiltinByName[name]; found {
			return &Hover{
				Range: rng,
				Contents: MarkupContent{
					Kind:  "markdown",
					Value: fmt.Sprintf("```go\n%s\n```\n\n**Lyn Builtin** · `lyn.%s`\n\n%s", b.Signature, b.Name, b.Doc),
				},
			}
		}
	}

	// 2. Check project components, endpoints, and server RPC functions
	doc := a.analyze(uri, text)
	if comp := lookupComponent(doc, word); comp != nil {
		sig := formatComponentSignature(comp)
		md := buildSymbolHoverMarkdown(sig, "Component", comp.Directives, comp.File, componentLine(comp))
		return &Hover{
			Range:    rng,
			Contents: MarkupContent{Kind: "markdown", Value: md},
		}
	}
	if fn := lookupFunction(doc, word); fn != nil {
		kind := "Server RPC"
		if fn.Directives.Route != "" {
			kind = "Endpoint"
		}
		sig := formatFuncSignature(fn)
		md := buildSymbolHoverMarkdown(sig, kind, fn.Directives, fn.File, funcLine(fn))
		return &Hover{
			Range:    rng,
			Contents: MarkupContent{Kind: "markdown", Value: md},
		}
	}

	// A file with `import . ".../lyn"` writes lyn's names bare: `State`, `PageRequest`
	if b, found := lynBuiltinByName[word]; found && reLynDotImport.MatchString(text) {
		return &Hover{
			Range: rng,
			Contents: MarkupContent{
				Kind:  "markdown",
				Value: fmt.Sprintf("```go\n%s\n```\n\n**Lyn Builtin** · `lyn.%s` (dot import)\n\n%s", b.Signature, b.Name, b.Doc),
			},
		}
	}

	// 3. Check Go browser stdlib helper
	if goBrowserStdlibSet[word] {
		return &Hover{
			Range: rng,
			Contents: MarkupContent{
				Kind:  "markdown",
				Value: fmt.Sprintf("```go\n%s(...)\n```\n\n**Go Browser Stdlib** — supported in both Go (SSR) and Lyn's browser JS runtime.", word),
			},
		}
	}

	return nil
}

// Definition resolves cross-file go-to-definition from a component or function identifier
// to its `.lyng` declaration URI and 0-based line/character range.
func (a *Analyzer) Definition(uri, text string, line, character int) *Location {
	offset := positionToOffset(text, line, character)
	word, _, _, ok := wordAt(text, offset)
	if !ok {
		return nil
	}

	doc := a.analyze(uri, text)
	if comp := lookupComponent(doc, word); comp != nil {
		off := comp.Offset
		if comp.Unit != nil && comp.FuncDecl != nil {
			off = comp.Unit.Fset.Position(comp.FuncDecl.Name.Pos()).Offset
		}
		return locationForDecl(doc, uri, comp.Unit, comp.File, off, comp.Name)
	}
	if fn := lookupFunction(doc, word); fn != nil {
		off := fn.Offset
		if fn.Unit != nil && fn.FuncDecl != nil {
			off = fn.Unit.Fset.Position(fn.FuncDecl.Name.Pos()).Offset
		}
		return locationForDecl(doc, uri, fn.Unit, fn.File, off, fn.Name)
	}

	// Fallback: search local `func <Name>(` declaration in current text (even if file has syntax errors)
	short := shortSymbol(word)
	re := regexp.MustCompile(`\bfunc\s+` + regexp.QuoteMeta(short) + `\s*\(`)
	if loc := re.FindStringIndex(text); loc != nil {
		start := offsetToPosition(text, loc[0])
		end := offsetToPosition(text, loc[1]-1)
		return &Location{
			URI:   uri,
			Range: Range{Start: start, End: end},
		}
	}

	return nil
}

// DocumentSymbols returns top-level components, functions, and endpoints with accurate 0-based ranges.
func (a *Analyzer) DocumentSymbols(uri, text string) []DocumentSymbol {
	fname := "memory.lyng"
	if p := URIToPath(uri); p != "" {
		fname = filepath.Base(p)
	}

	u, _ := safeParseUnit(fname, text)
	if u != nil && (len(u.Components) > 0 || len(u.Functions) > 0) {
		syms := make([]DocumentSymbol, 0, len(u.Components)+len(u.Functions))
		for _, c := range u.Components {
			startOff := u.Extracted.MapOffset(c.DeclStart)
			endOff := u.Extracted.MapOffset(c.DeclEnd)
			nameStart := u.Extracted.MapOffset(u.Fset.Position(c.FuncDecl.Name.Pos()).Offset)
			nameEnd := nameStart + len(c.Name)
			detail := "Component(" + formatParamList(c.Params) + ")"
			if c.Directives.Route != "" {
				detail = "Route " + c.Directives.Route
			}
			syms = append(syms, DocumentSymbol{
				Name:           c.Name,
				Detail:         detail,
				Kind:           symbolKindClass,
				Range:          Range{Start: offsetToPosition(text, startOff), End: offsetToPosition(text, endOff)},
				SelectionRange: Range{Start: offsetToPosition(text, nameStart), End: offsetToPosition(text, nameEnd)},
			})
		}
		for _, f := range u.Functions {
			startOff := u.Extracted.MapOffset(u.Fset.Position(f.FuncDecl.Pos()).Offset)
			endOff := u.Extracted.MapOffset(u.Fset.Position(f.FuncDecl.End()).Offset)
			nameStart := u.Extracted.MapOffset(u.Fset.Position(f.FuncDecl.Name.Pos()).Offset)
			nameEnd := nameStart + len(f.Name)
			detail := "(" + formatParamList(f.Params) + ")"
			if f.Directives.Route != "" {
				method := f.Directives.Method
				if method == "" {
					method = "GET"
				}
				detail = "Endpoint " + method + " " + f.Directives.Route
			} else if f.Service != "" {
				detail += " [service: " + f.Service + "]"
			}
			syms = append(syms, DocumentSymbol{
				Name:           f.Name,
				Detail:         detail,
				Kind:           symbolKindFunction,
				Range:          Range{Start: offsetToPosition(text, startOff), End: offsetToPosition(text, endOff)},
				SelectionRange: Range{Start: offsetToPosition(text, nameStart), End: offsetToPosition(text, nameEnd)},
			})
		}
		sort.Slice(syms, func(i, j int) bool {
			if syms[i].Range.Start.Line != syms[j].Range.Start.Line {
				return syms[i].Range.Start.Line < syms[j].Range.Start.Line
			}
			return syms[i].Range.Start.Character < syms[j].Range.Start.Character
		})
		return syms
	}

	// Fallback regex outline when the buffer currently has syntax errors while editing
	syms := make([]DocumentSymbol, 0)
	matches := reFuncDecl.FindAllStringSubmatchIndex(text, -1)
	for _, m := range matches {
		name := text[m[2]:m[3]]
		params := strings.TrimSpace(text[m[4]:m[5]])
		ret := strings.TrimSpace(text[m[6]:m[7]])
		kind := symbolKindFunction
		detail := "(" + params + ")"
		if strings.Contains(ret, "lyn.Node") || ret == "Node" {
			kind = symbolKindClass
			detail = "Component(" + params + ")"
		}
		syms = append(syms, DocumentSymbol{
			Name:           name,
			Detail:         detail,
			Kind:           kind,
			Range:          Range{Start: offsetToPosition(text, m[0]), End: offsetToPosition(text, m[1])},
			SelectionRange: Range{Start: offsetToPosition(text, m[2]), End: offsetToPosition(text, m[3])},
		})
	}
	return syms
}

func locationForDecl(doc analyzedDoc, currentURI string, unit *compiler.SourceUnit, file string, goOffset int, name string) *Location {
	origOff := goOffset
	srcText := ""
	if unit != nil {
		srcText = unit.Original
		origOff = unit.Extracted.MapOffset(goOffset)
	}
	start := offsetToPosition(srcText, origOff)
	end := offsetToPosition(srcText, origOff+len(name))
	if srcText == "" {
		end = Position{Line: start.Line, Character: start.Character + len(name)}
	}

	targetURI := currentURI
	if doc.projRoot != "" && file != "" {
		full := file
		if !filepath.IsAbs(full) {
			full = filepath.Join(doc.projRoot, filepath.FromSlash(file))
		}
		targetURI = PathToURI(full)
	}
	return &Location{
		URI:   targetURI,
		Range: Range{Start: start, End: end},
	}
}

func collectComponents(doc analyzedDoc, text string) []*compiler.ComponentInfo {
	seen := make(map[string]bool)
	var out []*compiler.ComponentInfo
	for _, u := range doc.units {
		for _, c := range u.Components {
			if !seen[c.FQN] {
				seen[c.FQN] = true
				seen[c.Name] = true
				out = append(out, c)
			}
		}
	}
	// Fallback regex scan for unsaved edits when current file failed to parse
	for _, m := range reFuncDecl.FindAllStringSubmatch(text, -1) {
		name, ret := m[1], strings.TrimSpace(m[3])
		if (strings.Contains(ret, "lyn.Node") || ret == "Node") && !seen[name] {
			seen[name] = true
			out = append(out, &compiler.ComponentInfo{Name: name, FQN: name})
		}
	}
	return out
}

func collectFunctions(doc analyzedDoc, text string) []*compiler.FuncInfo {
	seen := make(map[string]bool)
	var out []*compiler.FuncInfo
	for _, u := range doc.units {
		for _, f := range u.Functions {
			if !seen[f.FQN] {
				seen[f.FQN] = true
				seen[f.Name] = true
				out = append(out, f)
			}
		}
	}
	for _, m := range reFuncDecl.FindAllStringSubmatch(text, -1) {
		name, ret := m[1], strings.TrimSpace(m[3])
		if !strings.Contains(ret, "lyn.Node") && ret != "Node" && !seen[name] {
			seen[name] = true
			out = append(out, &compiler.FuncInfo{Name: name, FQN: name})
		}
	}
	return out
}

func splitQualified(name string) (pkgAlias, sym string) {
	if dot := strings.LastIndexByte(name, '.'); dot >= 0 {
		return name[:dot], name[dot+1:]
	}
	return "", name
}

func shortSymbol(name string) string {
	_, sym := splitQualified(name)
	return sym
}

func resolveUnitsForSymbol(doc analyzedDoc, pkgAlias string) []*compiler.SourceUnit {
	if len(doc.units) == 0 {
		return nil
	}
	if pkgAlias != "" {
		targetImport := ""
		if doc.currentUnit != nil {
			targetImport = doc.currentUnit.Imports[pkgAlias]
		}
		var matched []*compiler.SourceUnit
		for _, u := range doc.units {
			if (targetImport != "" && u.PkgImport == targetImport) || u.Package == pkgAlias {
				matched = append(matched, u)
			}
		}
		return matched
	}

	// Unqualified: prefer current unit and same package first, then remaining units
	var ordered []*compiler.SourceUnit
	if doc.currentUnit != nil {
		ordered = append(ordered, doc.currentUnit)
		for _, u := range doc.units {
			if u != doc.currentUnit && u.PkgImport == doc.currentUnit.PkgImport {
				ordered = append(ordered, u)
			}
		}
		for _, u := range doc.units {
			if u != doc.currentUnit && u.PkgImport != doc.currentUnit.PkgImport {
				ordered = append(ordered, u)
			}
		}
		return ordered
	}
	return doc.units
}

func lookupComponent(doc analyzedDoc, name string) *compiler.ComponentInfo {
	pkgAlias, sym := splitQualified(name)
	for _, u := range resolveUnitsForSymbol(doc, pkgAlias) {
		for _, c := range u.Components {
			if c.Name == sym {
				return c
			}
		}
	}
	return nil
}

func lookupFunction(doc analyzedDoc, name string) *compiler.FuncInfo {
	pkgAlias, sym := splitQualified(name)
	for _, u := range resolveUnitsForSymbol(doc, pkgAlias) {
		for _, f := range u.Functions {
			if f.Name == sym {
				return f
			}
		}
	}
	return nil
}

func wordAt(text string, offset int) (word string, start, end int, ok bool) {
	if offset < 0 {
		offset = 0
	}
	if offset > len(text) {
		offset = len(text)
	}
	isWordByte := func(b byte) bool {
		return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '_' || b == '.'
	}
	start = offset
	for start > 0 && isWordByte(text[start-1]) {
		start--
	}
	end = offset
	for end < len(text) && isWordByte(text[end]) {
		end++
	}
	for start < end && text[start] == '.' {
		start++
	}
	for end > start && text[end-1] == '.' {
		end--
	}
	if end <= start {
		return "", 0, 0, false
	}
	return text[start:end], start, end, true
}

func tokenLengthAt(text string, offset int) int {
	if offset < 0 || offset >= len(text) {
		return 1
	}
	end := offset + 64
	if end > len(text) {
		end = len(text)
	}
	if m := reTokenAtOffset.FindString(text[offset:end]); len(m) > 0 {
		return len(m)
	}
	return 1
}

func formatParamList(params []compiler.ParamInfo) string {
	parts := make([]string, len(params))
	for i, p := range params {
		if p.Type != "" {
			parts[i] = p.Name + " " + p.Type
		} else {
			parts[i] = p.Name
		}
	}
	return strings.Join(parts, ", ")
}

func formatComponentSignature(c *compiler.ComponentInfo) string {
	return fmt.Sprintf("func %s(%s) lyn.Node", c.Name, formatParamList(c.Params))
}

func formatFuncSignature(f *compiler.FuncInfo) string {
	ret := ""
	switch len(f.ReturnTypes) {
	case 0:
	case 1:
		ret = " " + f.ReturnTypes[0]
	default:
		ret = " (" + strings.Join(f.ReturnTypes, ", ") + ")"
	}
	return fmt.Sprintf("func %s(%s)%s", f.Name, formatParamList(f.Params), ret)
}

func formatDirectives(d compiler.Directives) []string {
	var out []string
	if d.Route != "" {
		if d.Method != "" {
			out = append(out, "//lyn:route "+d.Method+" "+d.Route)
		} else {
			out = append(out, "//lyn:route "+d.Route)
		}
	}
	if d.Service != "" {
		out = append(out, "//lyn:service "+d.Service)
	}
	if d.Auth != nil {
		s := "//lyn:auth"
		if d.Auth.Ability != "" {
			s += " " + d.Auth.Ability
		}
		if d.Auth.Redirect != "" {
			s += " redirect=" + d.Auth.Redirect
		}
		out = append(out, s)
	}
	return out
}

func componentLine(c *compiler.ComponentInfo) int {
	if c.Unit == nil {
		return 0
	}
	line, _ := compiler.OffsetToLineCol(c.Unit.Original, c.Unit.Extracted.MapOffset(c.Offset))
	return line
}

func funcLine(f *compiler.FuncInfo) int {
	if f.Unit == nil {
		return 0
	}
	line, _ := compiler.OffsetToLineCol(f.Unit.Original, f.Unit.Extracted.MapOffset(f.Offset))
	return line
}

func buildSymbolHoverMarkdown(sig, kind string, dirs compiler.Directives, file string, line int) string {
	var b strings.Builder
	b.WriteString("```go\n")
	b.WriteString(sig)
	b.WriteString("\n```\n\n**")
	b.WriteString(kind)
	b.WriteString("**")
	if file != "" {
		b.WriteString(" · `")
		b.WriteString(file)
		if line > 0 {
			b.WriteString(fmt.Sprintf(":%d", line))
		}
		b.WriteString("`")
	}
	if dirList := formatDirectives(dirs); len(dirList) > 0 {
		b.WriteString("\n\nDirectives:\n")
		for _, dl := range dirList {
			b.WriteString("- `")
			b.WriteString(dl)
			b.WriteString("`\n")
		}
	}
	return strings.TrimRight(b.String(), "\n")
}
