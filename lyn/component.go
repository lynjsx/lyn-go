package lyn

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/lynjsx/lyn-go/src/jsonx"
)

// ComponentScript holds the compiled client JS for a single interactive component.
type ComponentScript struct {
	Name    string
	JS      string // Production minified JS
	DebugJS string // Source-mapped readable JS
}

// ComponentRegistry stores compiled component JS bundles registered via init().
type ComponentRegistry struct {
	mu      sync.RWMutex
	scripts map[string]ComponentScript
	order   []string
}

// DefaultComponents is the global registry populated by generated `*_lyn.go` init() functions.
var DefaultComponents = NewComponentRegistry()

// NewComponentRegistry creates a new ComponentRegistry.
func NewComponentRegistry() *ComponentRegistry {
	return &ComponentRegistry{scripts: make(map[string]ComponentScript)}
}

// RegisterComponent registers a compiled component's browser JS into DefaultComponents.
func RegisterComponent(name, js, debugJS string) {
	DefaultComponents.Register(name, js, debugJS)
}

// Register adds or replaces a component's compiled JS.
func (r *ComponentRegistry) Register(name, js, debugJS string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.scripts[name]; !exists {
		r.order = append(r.order, name)
	}
	r.scripts[name] = ComponentScript{Name: name, JS: js, DebugJS: debugJS}
}

// Get retrieves a component script by name.
func (r *ComponentRegistry) Get(name string) (ComponentScript, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	s, ok := r.scripts[name]
	return s, ok
}

// All returns all registered component names in registration order.
func (r *ComponentRegistry) All() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]string, len(r.order))
	copy(out, r.order)
	return out
}

// RenderSession holds per-HTTP-request state for SSR (island counter, used components, Page metadata, Context store).
// Thread-safe per request because every HTTP request creates its own RenderSession.
type RenderSession struct {
	Ctx            context.Context
	Prefix         string
	islandCounter  int
	usedComponents []string
	usedSet        map[string]bool
	hasLive        bool
	liveFrom       *int64 // the number of the newest live event before the page's live values were read (BeginLive)
	hasPermissions bool
	hideSource     bool // the visitor isn't the developer: no source maps, which hold the .lyng files
	Page           *PageState
	ContextStore   *ContextStore
	Components     *ComponentRegistry
	Routes         *RouteTable
}

// NewRenderSession creates a fresh per-request RenderSession.
func NewRenderSession(ctx context.Context, r *http.Request, routes *RouteTable, contexts *ContextRegistry, comps *ComponentRegistry) *RenderSession {
	if ctx == nil {
		ctx = context.Background()
	}
	if comps == nil {
		comps = DefaultComponents
	}
	if contexts == nil {
		contexts = DefaultContexts
	}
	var rnd [3]byte
	_, _ = rand.Read(rnd[:])
	prefix := "pe-" + hex.EncodeToString(rnd[:]) + "-"

	var path string
	var query url.Values
	if r != nil && r.URL != nil {
		path = r.URL.Path
		query = r.URL.Query()
	} else {
		path = "/"
		query = url.Values{}
	}

	return &RenderSession{
		Ctx:          ctx,
		Prefix:       prefix,
		usedSet:      make(map[string]bool),
		Page:         newPageState(path, query, r, routes),
		ContextStore: NewContextStore(ctx, contexts),
		Components:   comps,
		Routes:       routes,
	}
}

// NextIslandID allocates a unique island DOM id within this render session.
func (s *RenderSession) NextIslandID() string {
	id := s.Prefix + strconv.Itoa(s.islandCounter)
	s.islandCounter++
	return id
}

// MarkUsed records that a component with browser JS was rendered during this request.
func (s *RenderSession) MarkUsed(name string) {
	if !s.usedSet[name] {
		s.usedSet[name] = true
		s.usedComponents = append(s.usedComponents, name)
	}
}

// UsedComponents returns the list of interactive component names rendered during this request.
func (s *RenderSession) UsedComponents() []string {
	out := make([]string, len(s.usedComponents))
	copy(out, s.usedComponents)
	return out
}

// MarkLive records that at least one component on the current page registered a live subscription.
func (s *RenderSession) MarkLive() {
	s.hasLive = true
}

// BeginLive takes the number of the newest live event, once per page: the compiler calls it at the start of a component
// that has live values, before the component's own code. The page then asks for every event after that number, so that a
// change made while its values were read isn't missed. (An older number is always right, a newer one isn't.)
func (rc *RenderContext) BeginLive() {
	if rc == nil || rc.Session == nil || rc.Session.liveFrom != nil {
		return
	}
	var from int64
	if LiveCursor != nil {
		from = LiveCursor(rc.PageContext())
	}
	rc.Session.liveFrom = &from
	ctx := rc.Session.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	rc.Session.Ctx = context.WithValue(ctx, liveFromKey{}, from)
}

// HasLive reports whether any component rendered during this session registered a live subscription.
func (s *RenderSession) HasLive() bool {
	return s.hasLive
}

// MarkPermissionsUsed records that at least one component on the page checked permissions.
func (s *RenderSession) MarkPermissionsUsed() {
	s.hasPermissions = true
}

// HasPermissions reports whether any component on the page checked permissions.
func (s *RenderSession) HasPermissions() bool {
	return s.hasPermissions
}

// asksForPermissions reports whether the browser code of a component on the page asks what the visitor may do: the
// compiler writes isAllowed() and permission="" in markup that changes as __pe.go.is_allowed().
func (s *RenderSession) asksForPermissions() bool {
	for _, name := range s.usedComponents {
		if script, ok := s.Components.Get(name); ok && strings.Contains(script.JS, "__pe.go.is_allowed(") {
			return true
		}
	}
	return false
}

// LiveBinding describes a single reactive live() state variable's subscription metadata.
type LiveBinding struct {
	Channels []string `json:"channels,omitempty"`
	RPC      string   `json:"rpc,omitempty"`
	Args     []any    `json:"args,omitempty"`
	Cursor   int64    `json:"cursor"`
}

// RenderContext is passed as `__lyn` inside every compiled `.lyn` component.
// For interactive components (islands), BeginIsland creates an IslandContext that collects
// state, props, live bindings, and server call seeds and wraps the returned HTML in island markers.
type RenderContext struct {
	Session       *RenderSession
	ComponentName string
	IslandID      string
	IsIsland      bool
	State         map[string]any
	Props         map[string]any
	Calls         map[string]any
	Live          map[string]LiveBinding
	branches      *branches // what the component decided while it rendered (branch.go)
}

// NewRenderContext creates a RenderContext backed by a standalone RenderSession (convenient for tests).
func NewRenderContext(ctx context.Context) *RenderContext {
	return &RenderContext{
		Session: NewRenderSession(ctx, nil, DefaultRoutes, DefaultContexts, DefaultComponents),
	}
}

// Child returns a non-island RenderContext for a child component sharing the same RenderSession.
func (rc *RenderContext) Child(componentName string) *RenderContext {
	return &RenderContext{
		Session:       rc.Session,
		ComponentName: componentName,
	}
}

// BeginIsland creates an island RenderContext for an interactive component.
func (rc *RenderContext) BeginIsland(componentName string) *RenderContext {
	if rc == nil || rc.Session == nil {
		rc = NewRenderContext(context.Background())
	}
	rc.Session.MarkUsed(componentName)
	return &RenderContext{
		Session:       rc.Session,
		ComponentName: componentName,
		IslandID:      rc.Session.NextIslandID(),
		IsIsland:      true,
		State:         make(map[string]any),
		Props:         make(map[string]any),
	}
}

// RenderState records a component state variable and returns its initial value with full static typing.
func RenderState[T any](rc *RenderContext, name string, initial T) T {
	if rc != nil && rc.IsIsland {
		rc.State[name] = initial
	}
	return initial
}

// RenderContextVar resolves a shared context variable, records it into island state, and returns the typed value.
func RenderContextVar[T any](rc *RenderContext, varName, key string, initial T) T {
	val := initial
	if rc != nil && rc.Session != nil && rc.Session.ContextStore != nil {
		resolved := rc.Session.ContextStore.Use(key, initial, rc.ComponentName)
		if typed, ok := resolved.(T); ok {
			val = typed
		}
	}
	if rc != nil && rc.IsIsland {
		rc.State[varName] = val
	}
	return val
}

// RenderLive registers a reactive live-subscribed state variable and records its subscription metadata
// serialized onto the island root (`data-pe-live`) and hydration state script (`live`).
func RenderLive[T any](rc *RenderContext, varName string, channels []string, rpc string, args []any, cursor int64, initial T) T {
	if rc != nil && rc.IsIsland {
		rc.State[varName] = initial
		var clean []string
		for _, ch := range channels {
			if c := strings.TrimSpace(ch); c != "" {
				clean = append(clean, c)
			}
		}
		if len(clean) > 0 {
			if rc.Live == nil {
				rc.Live = make(map[string]LiveBinding)
			}
			binding := LiveBinding{
				Channels: clean,
				Cursor:   cursor,
			}
			if rc.Session != nil && rc.Session.liveFrom != nil {
				binding.Cursor = *rc.Session.liveFrom
			}
			if rpc != "" {
				binding.RPC = rpc
				if len(args) > 0 {
					binding.Args = args
				}
			}
			rc.Live[varName] = binding
			if rc.Session != nil {
				rc.Session.MarkLive()
			}
		}
	}
	return initial
}

// Capture records server-only props/locals read by browser expressions/handlers into the island payload.
func (rc *RenderContext) Capture(props map[string]any) {
	if rc == nil || !rc.IsIsland {
		return
	}
	for k, v := range props {
		rc.Props[k] = v
	}
}

// Handler creates a forwarded Handler reference bound to this island. An ID of -1 stands for a handler of markup the
// browser renders itself, which attaches it there: it is set, but marks no element.
func (rc *RenderContext) Handler(handlerID int) Handler {
	if rc == nil {
		return Handler{}
	}
	return Handler{IslandID: rc.IslandID, HandlerID: handlerID}
}

// ReactiveText wraps a dynamic text expression in `<!--pe:t:N-->text<!--/pe:t:N-->`.
func (rc *RenderContext) ReactiveText(slotID int, v any) Node {
	return RawHTML(fmt.Sprintf("<!--pe:t:%d-->%s<!--/pe:t:%d-->", slotID, Escape(formatText(v)), slotID))
}

// ReactiveBlock wraps a dynamic block expression in `<!--pe:b:N-->...<!--/pe:b:N-->`.
func (rc *RenderContext) ReactiveBlock(slotID int, v any) Node {
	return RawHTML(fmt.Sprintf("<!--pe:b:%d-->%s<!--/pe:b:%d-->", slotID, ChildHTML(v), slotID))
}

// RecordCall seeds an initial server-function call result into the island payload (`initial.calls`),
// avoiding a redundant RPC roundtrip when the browser hydrates reactive markup.
func (rc *RenderContext) RecordCall(fnName string, args []any, result any) any {
	if rc != nil && rc.IsIsland {
		if rc.Calls == nil {
			rc.Calls = make(map[string]any)
		}
		if key, err := seedArgsKey(args); err == nil {
			rc.Calls[fnName+":"+key] = result
		}
	}
	return result
}

// seedArgsKey serialises call args into the canonical key the browser runtime computes for the
// same call (callKey in runtime/server.js): object keys sorted byte-wise at every level (Go
// sorts map keys but keeps struct field order, JavaScript keeps insertion order and puts
// integer-like keys first), integers beyond ±2^53 written as strings (the browser holds them as
// exact decimal strings), -0 as 0, and strings escaped like JSON.stringify (no HTML escaping).
func seedArgsKey(args []any) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(args); err != nil {
		return "", err
	}
	dec := json.NewDecoder(&buf)
	dec.UseNumber()
	var v any
	_ = dec.Decode(&v) // the JSON was just encoded, so it decodes
	var out strings.Builder
	writeCanonicalJSON(&out, v)
	return out.String(), nil
}

// maxSafeInteger is JavaScript's Number.MAX_SAFE_INTEGER (2^53 - 1).
const maxSafeInteger = 1<<53 - 1

func writeCanonicalJSON(b *strings.Builder, v any) {
	switch x := v.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		b.WriteString(strconv.FormatBool(x))
	case json.Number:
		s := x.String()
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			if n > maxSafeInteger || n < -maxSafeInteger {
				writeJSString(b, s) // exact digits, as the browser holds them
			} else {
				b.WriteString(strconv.FormatInt(n, 10)) // also turns -0 into 0
			}
			return
		}
		if u, err := strconv.ParseUint(s, 10, 64); err == nil {
			writeJSString(b, strconv.FormatUint(u, 10))
			return
		}
		f, _ := strconv.ParseFloat(s, 64) // json.Number from the decoder is always a valid number
		if f == math.Trunc(f) && math.Abs(f) > maxSafeInteger {
			writeJSString(b, new(big.Float).SetFloat64(f).Text('f', 0)) // BigInt(v).toString() in the browser
			return
		}
		b.WriteString(s) // Go writes floats in JavaScript's number format
	case string:
		writeJSString(b, x)
	case []any:
		b.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				b.WriteByte(',')
			}
			writeCanonicalJSON(b, e)
		}
		b.WriteByte(']')
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		b.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				b.WriteByte(',')
			}
			writeJSString(b, k)
			b.WriteByte(':')
			writeCanonicalJSON(b, x[k])
		}
		b.WriteByte('}')
	}
}

// writeJSString quotes s exactly like JavaScript's JSON.stringify.
func writeJSString(b *strings.Builder, s string) {
	const hexDigits = "0123456789abcdef"
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 {
				b.WriteString(`\u00`)
				b.WriteByte(hexDigits[r>>4])
				b.WriteByte(hexDigits[r&0xf])
				continue
			}
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
}

// Remember executes fn, seeds its result into the island's calls map, and returns the typed result.
func Remember[T any](rc *RenderContext, fnName string, args []any, result T) T {
	rc.RecordCall(fnName, args, result)
	return result
}

var reSingleRootOpen = regexp.MustCompile(`(?s)^\s*<([A-Za-z][A-Za-z0-9:-]*)(\s[^>]*)?>`)

// FinishIsland injects `data-pe-id` and `data-pe-comp` (and `data-pe-live` when live subscriptions exist)
// onto the component's root element (or wraps fragments/text in a `display:contents` div)
// and appends the sibling JSON state script.
func (rc *RenderContext) FinishIsland(node Node) Node {
	htmlStr := Render(node)
	rc.runCaptures()
	if rc == nil || !rc.IsIsland {
		return RawHTML(htmlStr)
	}

	var liveJSON string
	if len(rc.Live) > 0 {
		if lb, err := jsonx.Marshal(rc.Live); err == nil {
			liveJSON = string(lb)
		}
	}
	wrapped := injectIslandRoot(htmlStr, rc.IslandID, rc.ComponentName, liveJSON)

	payload := struct {
		Component string                 `json:"component"`
		State     map[string]any         `json:"state"`
		Props     map[string]any         `json:"props"`
		Calls     map[string]any         `json:"calls,omitempty"`
		Live      map[string]LiveBinding `json:"live,omitempty"`
	}{
		Component: rc.ComponentName,
		State:     rc.State,
		Props:     rc.Props,
		Calls:     rc.Calls,
		Live:      rc.Live,
	}
	// jsonx, not encoding/json: NaN and ±Inf in state are null (encoding/json failed, which left the island without
	// state), and a whole float beyond 2^53 keeps its exponent, so the browser keeps it a number
	jsonBytes, err := jsonx.Marshal(payload)
	if err != nil {
		panic(fmt.Errorf("lyn: the state of island %s can't be encoded as JSON: %w", rc.ComponentName, err))
	}
	// Prevent `</script>` breakout inside inline JSON script tag
	safeJSON := strings.ReplaceAll(string(jsonBytes), "</", `<\/`)

	return RawHTML(fmt.Sprintf(`%s<script type="application/json" data-pe-state="%s">%s</script>`,
		wrapped, EscapeAttr(rc.IslandID), safeJSON))
}

func injectIslandRoot(htmlStr, islandID, compName, liveJSON string) string {
	trimmed := strings.TrimSpace(htmlStr)
	attrs := fmt.Sprintf(` data-pe-id="%s" data-pe-comp="%s"`, EscapeAttr(islandID), EscapeAttr(compName))
	if liveJSON != "" {
		attrs += fmt.Sprintf(` data-pe-live="%s"`, EscapeAttr(liveJSON))
	}

	if canInjectSingleRoot(trimmed) {
		loc := reSingleRootOpen.FindStringSubmatchIndex(trimmed)
		if loc != nil {
			// Insert right after tag name (before existing attributes or closing `>` / `/>`)
			tagEnd := loc[3]
			// Avoid injecting if already an island root (nested island as direct root)
			openTag := trimmed[loc[0]:loc[1]]
			if !strings.Contains(openTag, "data-pe-id=") {
				return trimmed[:tagEnd] + attrs + trimmed[tagEnd:]
			}
		}
	}
	return fmt.Sprintf(`<div%s style="display:contents">%s</div>`, attrs, htmlStr)
}

// canInjectSingleRoot checks whether trimmed HTML consists of exactly one top-level HTML element.
func canInjectSingleRoot(s string) bool {
	if !strings.HasPrefix(s, "<") || strings.HasPrefix(s, "<!") || strings.HasPrefix(s, "</") {
		return false
	}
	// Walk tags at depth 0 to verify the opening tag closes at the very end of the string.
	depth := 0
	i := 0
	n := len(s)
	roots := 0
	for i < n {
		if s[i] != '<' {
			if depth == 0 && strings.TrimSpace(s[i:i+1]) != "" {
				return false
			}
			i++
			continue
		}
		if strings.HasPrefix(s[i:], "<!--") {
			end := strings.Index(s[i+4:], "-->")
			if end < 0 {
				return false
			}
			if depth == 0 {
				return false
			}
			i += 4 + end + 3
			continue
		}
		// Find end of tag respecting quotes
		j := i + 1
		inQuote := byte(0)
		for j < n {
			c := s[j]
			if inQuote != 0 {
				if c == inQuote {
					inQuote = 0
				}
			} else if c == '"' || c == '\'' {
				inQuote = c
			} else if c == '>' {
				break
			}
			j++
		}
		if j >= n {
			return false
		}
		tagContent := strings.TrimSpace(s[i+1 : j])
		if strings.HasPrefix(tagContent, "/") {
			depth--
			if depth < 0 {
				return false
			}
		} else {
			if depth == 0 {
				roots++
				if roots > 1 {
					return false
				}
			}
			tagName := tagContent
			if sp := strings.IndexAny(tagContent, " \t\r\n/"); sp >= 0 {
				tagName = tagContent[:sp]
			}
			selfClosing := strings.HasSuffix(tagContent, "/") || voidElements[strings.ToLower(tagName)]
			if !selfClosing {
				depth++
			}
		}
		i = j + 1
	}
	return roots == 1 && depth == 0
}

// -----------------------------------------------------------------------------
// Page helpers delegated from RenderContext (rewritten from lyn.Page* calls)

func (rc *RenderContext) PageTitle(title string) {
	if rc != nil && rc.Session != nil && rc.Session.Page != nil {
		rc.Session.Page.SetTitle(title)
	}
}

func (rc *RenderContext) PageHead(fragment string) {
	if rc != nil && rc.Session != nil && rc.Session.Page != nil {
		rc.Session.Page.AddHead(fragment)
	}
}

func (rc *RenderContext) PageStatus(code int) {
	if rc != nil && rc.Session != nil && rc.Session.Page != nil {
		rc.Session.Page.Status = code
	}
}

func (rc *RenderContext) PageRedirect(target string, status ...int) {
	code := http.StatusFound
	if len(status) > 0 && status[0] != 0 {
		code = status[0]
	}
	panic(RedirectErr{URL: target, Status: code})
}

func (rc *RenderContext) PageNotFound() {
	panic(NotFoundErr{})
}

func (rc *RenderContext) PagePath() string {
	if rc != nil && rc.Session != nil && rc.Session.Page != nil {
		return rc.Session.Page.Path
	}
	return "/"
}

func (rc *RenderContext) PageContext() context.Context {
	if rc != nil && rc.Session != nil && rc.Session.Ctx != nil {
		return rc.Session.Ctx
	}
	return context.Background()
}

// PageRequest is the request of the page being rendered, or nil when the render has none.
func (rc *RenderContext) PageRequest() *http.Request {
	if rc != nil && rc.Session != nil {
		if rc.Session.Page != nil && rc.Session.Page.Request != nil {
			return rc.Session.Page.Request
		}
		return Request(rc.Session.Ctx)
	}
	return nil
}

func (rc *RenderContext) PageCookie(name string) string {
	if rc != nil && rc.Session != nil {
		if rc.Session.Page != nil && rc.Session.Page.Request != nil {
			if c, err := rc.Session.Page.Request.Cookie(name); err == nil {
				return c.Value
			}
		}
		return Cookie(rc.Session.Ctx, name)
	}
	return ""
}

func (rc *RenderContext) PageURL(component string, params ...map[string]any) string {
	var p map[string]any
	if len(params) > 0 {
		p = params[0]
	}
	if rc != nil && rc.Session != nil && rc.Session.Routes != nil {
		return addBase(rc.Session.Routes.URL(component, p))
	}
	return addBase(DefaultRoutes.URL(component, p))
}

func (rc *RenderContext) Query(name string, defaultVal ...string) string {
	def := ""
	if len(defaultVal) > 0 {
		def = defaultVal[0]
	}
	if rc != nil && rc.Session != nil && rc.Session.Page != nil {
		if v := rc.Session.Page.Query.Get(name); v != "" || rc.Session.Page.Query.Has(name) {
			return v
		}
	}
	return def
}

func (rc *RenderContext) QueryInt(name string, defaultVal int) int {
	if rc != nil && rc.Session != nil && rc.Session.Page != nil && rc.Session.Page.Query.Has(name) {
		if n, err := strconv.Atoi(rc.Session.Page.Query.Get(name)); err == nil {
			return n
		}
	}
	return defaultVal
}

func (rc *RenderContext) QueryBool(name string, defaultVal bool) bool {
	if rc != nil && rc.Session != nil && rc.Session.Page != nil && rc.Session.Page.Query.Has(name) {
		if b, err := strconv.ParseBool(rc.Session.Page.Query.Get(name)); err == nil {
			return b
		}
	}
	return defaultVal
}

func (rc *RenderContext) Request() *http.Request {
	if rc != nil && rc.Session != nil && rc.Session.Page != nil {
		return rc.Session.Page.Request
	}
	return nil
}

// IsAllowed evaluates a granular Permission Object against the active request user.
func (rc *RenderContext) IsAllowed(key string) bool {
	if rc != nil && rc.Session != nil {
		rc.Session.MarkPermissionsUsed()
	}
	return IsAllowedContext(rc.PageContext(), key)
}
