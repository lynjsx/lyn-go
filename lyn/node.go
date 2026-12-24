package lyn

import (
	"cmp"
	"fmt"
	"html"
	"maps"
	"math"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// Node is anything that can render HTML in a Lyn component.
// A nil Node renders nothing.
type Node interface {
	renderLyn(*strings.Builder)
}

type rawHTMLNode string

func (r rawHTMLNode) renderLyn(b *strings.Builder) { b.WriteString(string(r)) }

// RawHTML wraps trusted pre-escaped HTML as a Node. It may hold rendered components, so the browser acts on
// data-pe-* attributes in it: show HTML that came from users, sanitized or not, with html={...} instead.
func RawHTML(s string) Node { return rawHTMLNode(s) }

type textNode string

func (t textNode) renderLyn(b *strings.Builder) { b.WriteString(Escape(string(t))) }

// Text converts any value into an escaped HTML text Node.
// Matches browser runtime textOf semantics: nil, nil pointers and booleans render nothing;
// slices render their items concatenated, other pointers their value; other values format with fmt.Sprint.
func Text(v any) Node {
	s := formatText(v)
	if s == "" {
		return nil
	}
	return textNode(s)
}

// TextString returns the escaped HTML text representation of v (used by generated code).
func TextString(v any) string {
	return Escape(formatText(v))
}

// ChildHTML renders a child value which may be a Node, []Node, or scalar text.
func ChildHTML(v any) string {
	if v == nil {
		return ""
	}
	if n, ok := v.(Node); ok {
		return Render(n)
	}
	if nodes, ok := v.([]Node); ok {
		var b strings.Builder
		for _, n := range nodes {
			if n != nil {
				n.renderLyn(&b)
			}
		}
		return b.String()
	}
	return Escape(formatText(v))
}

func formatText(v any) string {
	if v == nil {
		return ""
	}
	switch x := v.(type) {
	case string:
		return x
	case bool:
		return ""
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case int32:
		return strconv.FormatInt(int64(x), 10)
	case uint:
		return strconv.FormatUint(uint64(x), 10)
	case uint64:
		return strconv.FormatUint(x, 10)
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case float32:
		return strconv.FormatFloat(float64(x), 'f', -1, 32)
	case Node:
		return Render(x)
	default:
		rv := reflect.ValueOf(v)
		if rv.Kind() == reflect.Slice || rv.Kind() == reflect.Array {
			var b strings.Builder
			for i := 0; i < rv.Len(); i++ {
				b.WriteString(formatText(rv.Index(i).Interface()))
			}
			return b.String()
		}
		if rv.Kind() == reflect.Pointer {
			// As in the browser, which gets the value as JSON: a nil pointer renders nothing (as nil does), and
			// any other its value, not its address (a String or Error method still decides, as for fmt.Sprint)
			if rv.IsNil() {
				return ""
			}
			switch v.(type) {
			case fmt.Stringer, error:
			default:
				return formatText(rv.Elem().Interface())
			}
		}
		return fmt.Sprint(v)
	}
}

type fragmentNode []Node

func (f fragmentNode) renderLyn(b *strings.Builder) {
	for _, c := range f {
		if c != nil {
			c.renderLyn(b)
		}
	}
}

// Fragment groups multiple Nodes without adding a wrapper element.
func Fragment(children ...Node) Node {
	return fragmentNode(children)
}

// Attr represents an HTML attribute passed to Element.
type Attr struct {
	Name  string
	Value any
}

var voidElements = map[string]bool{
	"area": true, "base": true, "br": true, "col": true, "embed": true,
	"hr": true, "img": true, "input": true, "link": true, "meta": true,
	"param": true, "source": true, "track": true, "wbr": true,
}

var boolAttrs = map[string]bool{
	"disabled": true, "checked": true, "selected": true, "readonly": true,
	"required": true, "multiple": true, "hidden": true, "open": true,
	"autofocus": true, "novalidate": true,
}

type elementNode struct {
	tag      string
	attrs    []Attr
	children []Node
}

// Element creates an HTML element Node with proper escaping, boolean/class/style/html/value handling.
// A tag that isn't a valid element name is rendered as <span>.
func Element(tag string, attrs []Attr, children ...Node) Node {
	return elementNode{tag: tag, attrs: attrs, children: children}
}

// validTagName reports whether tag can be written after "<" without opening other markup.
func validTagName(tag string) bool {
	for i := 0; i < len(tag); i++ {
		c := tag[i]
		letter := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
		if !letter && (i == 0 || !(c >= '0' && c <= '9' || c == '-' || c == ':' || c == '.' || c == '_' || c >= 0x80)) {
			return false
		}
	}
	return tag != ""
}

func (e elementNode) renderLyn(b *strings.Builder) {
	if !validTagName(e.tag) {
		e.tag = "span"
	}
	lowerTag := strings.ToLower(e.tag)
	b.WriteByte('<')
	b.WriteString(e.tag)

	var trustedHTML string
	hasTrustedHTML := false
	var textareaVal string
	hasTextareaVal := false
	var selectVal any
	hasSelectVal := false

	for _, a := range e.attrs {
		name := a.Name
		if name == "className" {
			name = "class"
		} else if name == "htmlFor" {
			name = "for"
		}
		if name == "html" {
			if !hasTrustedHTML {
				// So that the browser never takes island markers inside the HTML for the page's own (inHtml in lyn.js)
				b.WriteString(` data-pe-html=""`)
			}
			hasTrustedHTML = true
			if a.Value != nil && a.Value != false {
				trustedHTML = strVal(a.Value)
			}
			continue
		}
		if lowerTag == "textarea" && name == "value" {
			hasTextareaVal = true
			if a.Value != nil && a.Value != false {
				textareaVal = strVal(a.Value)
			}
			continue
		}
		if lowerTag == "select" && name == "value" {
			hasSelectVal = true
			selectVal = a.Value
			continue
		}
		writeAttr(b, lowerTag, name, a.Value)
	}
	b.WriteByte('>')

	if voidElements[lowerTag] {
		return
	}
	if hasTrustedHTML {
		b.WriteString(trustedHTML)
	} else if hasTextareaVal {
		if textareaVal != "" && (textareaVal[0] == '\n' || textareaVal[0] == '\r') {
			b.WriteByte('\n') // (browsers drop the first line break behind <textarea>)
		}
		b.WriteString(Escape(textareaVal))
	} else if hasSelectVal {
		var inner strings.Builder
		for _, c := range e.children {
			if c != nil {
				c.renderLyn(&inner)
			}
		}
		b.WriteString(markSelectOptions(inner.String(), selectVal))
	} else if lowerTag == "script" || lowerTag == "style" {
		// Raw-text elements: text children are written unescaped (as the browser
		// runtime does) but can never close the element or open a script comment.
		for _, c := range e.children {
			if t, ok := c.(textNode); ok {
				b.WriteString(neutralizeRawText(lowerTag, string(t)))
			} else if c != nil {
				c.renderLyn(b)
			}
		}
	} else {
		for _, c := range e.children {
			if c != nil {
				c.renderLyn(b)
			}
		}
	}
	b.WriteString("</")
	b.WriteString(e.tag)
	b.WriteByte('>')
}

var (
	reOptionTag     = regexp.MustCompile(`(?i)<option\b[^>]*>`)
	reSelectedAttr  = regexp.MustCompile(`(?i)\s+selected(?:=(?:"[^"]*"|'[^']*'|[^\s>]*))?`)
	reValueAttr     = regexp.MustCompile(`(?i)\s+value=(?:"([^"]*)"|'([^']*)'|([^\s>]+))`)
	reOptionEnd     = regexp.MustCompile(`(?i)</option>|<option\b|</optgroup>|</select>`)
	reStripHTMLTags = regexp.MustCompile(`<[^>]*>`)
)

func markSelectOptions(inner string, selected any) string {
	locs := reOptionTag.FindAllStringIndex(inner, -1)
	if len(locs) == 0 {
		return inner
	}
	wanted := make(map[string]bool)
	multi := false
	if selected != nil && selected != false {
		rv := reflect.ValueOf(selected)
		if rv.Kind() == reflect.Slice || rv.Kind() == reflect.Array {
			multi = true
			for i := 0; i < rv.Len(); i++ {
				wanted[strVal(rv.Index(i).Interface())] = true
			}
		} else {
			wanted[strVal(selected)] = true
		}
	}

	var out strings.Builder
	prev := 0
	found := false
	for _, loc := range locs {
		start, end := loc[0], loc[1]
		out.WriteString(inner[prev:start])
		openTag := inner[start:end]
		tagPrefix := openTag[:7]
		rawAttrs := openTag[7 : len(openTag)-1]
		cleanAttrs := reSelectedAttr.ReplaceAllString(rawAttrs, "")

		var optVal string
		if m := reValueAttr.FindStringSubmatchIndex(cleanAttrs); m != nil {
			var rawVal string
			switch {
			case m[2] >= 0:
				rawVal = cleanAttrs[m[2]:m[3]]
			case m[4] >= 0:
				rawVal = cleanAttrs[m[4]:m[5]]
			default:
				rawVal = cleanAttrs[m[6]:m[7]]
			}
			optVal = html.UnescapeString(rawVal)
		} else {
			tail := inner[end:]
			body := tail
			if stop := reOptionEnd.FindStringIndex(tail); stop != nil {
				body = tail[:stop[0]]
			}
			optVal = strings.TrimSpace(html.UnescapeString(reStripHTMLTags.ReplaceAllString(body, "")))
		}

		if wanted[optVal] && (!found || multi) {
			found = true
			cleanAttrs += " selected"
		}
		out.WriteString(tagPrefix)
		out.WriteString(cleanAttrs)
		out.WriteByte('>')
		prev = end
	}
	out.WriteString(inner[prev:])
	return out.String()
}

// AttrHTML formats a single HTML attribute string (with leading space if emitted). It doesn't know the element,
// so src, poster and srcset keep data:image/* URLs as on an <img>.
func AttrHTML(name string, val any) string {
	var b strings.Builder
	writeAttr(&b, "", name, val)
	return b.String()
}

// validAttrName reports whether name is safe to emit as an HTML attribute name (no
// whitespace, quotes, "=", "<", ">", "/" or control characters), so attribute names built
// from data cannot inject further attributes.
func validAttrName(name string) bool {
	if name == "" {
		return false
	}
	for _, r := range name {
		if r <= 0x20 || r == 0x7f || r == '"' || r == '\'' || r == '=' || r == '<' || r == '>' || r == '/' || r == '`' {
			return false
		}
	}
	return true
}

func writeAttr(b *strings.Builder, lowerTag, name string, val any) {
	if !validAttrName(name) {
		return
	}
	if name == "className" {
		name = "class"
	} else if name == "htmlFor" {
		name = "for"
	}
	lower := strings.ToLower(name)

	if boolAttrs[lower] {
		if truthy(val) {
			b.WriteByte(' ')
			b.WriteString(name)
		}
		return
	}

	if lower == "class" {
		cls := formatClass(val)
		if cls != "" {
			b.WriteString(` class="`)
			b.WriteString(EscapeAttr(cls))
			b.WriteByte('"')
		}
		return
	}

	if lower == "style" {
		st := formatStyle(val)
		if st != "" {
			b.WriteString(` style="`)
			b.WriteString(EscapeAttr(st))
			b.WriteByte('"')
		}
		return
	}

	if val == nil || val == false {
		return
	}
	if val == true && lower != "value" { // (a value is a text: "true", as the browser shows it)
		b.WriteByte(' ')
		b.WriteString(name)
		return
	}
	str := strVal(val)
	if _, trusted := val.(TrustedURL); !trusted {
		str = sanitizeURLAttr(lowerTag, lower, str)
	}
	b.WriteByte(' ')
	b.WriteString(name)
	b.WriteString(`="`)
	b.WriteString(EscapeAttr(str))
	b.WriteByte('"')
}

// UnsafeURLReplacement replaces URLs rejected by SafeURL (mirrored by the browser runtime).
const UnsafeURLReplacement = "about:invalid#lyn-unsafe-url"

// TrustedURL marks a URL attribute value as intentionally trusted: it is rendered
// (HTML-escaped) without SafeURL's scheme check. Only use it for values you control.
type TrustedURL string

// urlAttrs are attributes whose values are navigated to or fetched as URLs.
var urlAttrs = map[string]bool{
	"href": true, "src": true, "action": true, "formaction": true, "xlink:href": true,
	"poster": true, "cite": true, "background": true, "ping": true, "srcset": true,
	"longdesc": true, "manifest": true, "codebase": true, "dynsrc": true, "lowsrc": true, "data": true,
}

// imageURLAttrs may additionally carry data:image/* URLs (including SVG, which cannot
// run script when loaded as an image), on the elements that load them as images (imageTags).
var imageURLAttrs = map[string]bool{"src": true, "poster": true, "srcset": true}

// imageTags show what src, poster and srcset load as an image. Elsewhere (<iframe>, <embed>, <object>, ...) an
// SVG document runs its script, so data: URLs are refused there.
var imageTags = map[string]bool{"img": true, "picture": true, "source": true, "input": true, "video": true}

// sanitizeURLAttr checks URL attribute lowerName of element lowerTag ("" when unknown: treated as an image).
func sanitizeURLAttr(lowerTag, lowerName, val string) string {
	if !urlAttrs[lowerName] {
		return val
	}
	allowImage := imageURLAttrs[lowerName] && (lowerTag == "" || imageTags[lowerTag])
	if lowerName == "srcset" || lowerName == "ping" {
		// Space/comma separated URL lists: reject the whole value if any URL is unsafe. The whole candidate is
		// checked too, whitespace ignored as for one URL (" jav\tascript:..."), not only its first word.
		for _, cand := range strings.FieldsFunc(val, func(r rune) bool { return r == ',' }) {
			fields := strings.Fields(cand)
			if len(fields) > 0 && (!urlIsSafe(fields[0], allowImage) || !urlIsSafe(cand, allowImage)) {
				return UnsafeURLReplacement
			}
			if lowerName == "ping" {
				for _, f := range fields {
					if !urlIsSafe(f, false) {
						return UnsafeURLReplacement
					}
				}
			}
		}
		return val
	}
	if !urlIsSafe(val, allowImage) {
		return UnsafeURLReplacement
	}
	return val
}

// SafeURL returns u unchanged unless it uses a script-capable scheme (javascript:,
// vbscript:, data:), in which case it returns UnsafeURLReplacement. ASCII control
// characters and whitespace are ignored for the scheme check, as browsers do
// ("java\tscript:" is javascript:). Lyn applies the same rule automatically to
// URL attributes (href, src, action, formaction, xlink:href, ...); src, poster and
// srcset additionally allow data:image/* URLs. Wrap a value in TrustedURL to opt out.
func SafeURL(u string) string {
	if urlIsSafe(u, false) {
		return u
	}
	return UnsafeURLReplacement
}

func urlIsSafe(u string, allowImageData bool) bool {
	var b strings.Builder
	for i := 0; i < len(u); i++ {
		c := u[i]
		if c <= 0x20 || c == 0x7f {
			continue
		}
		if c == ':' {
			break
		}
		if c == '/' || c == '?' || c == '#' {
			return true // relative URL: no scheme
		}
		if b.Len() >= 16 {
			return true // longer than any blocked scheme
		}
		b.WriteByte(c | 0x20) // ASCII lower-case (non-letters never match below)
	}
	switch b.String() {
	case "javascript", "vbscript":
		return false
	case "data":
		if !allowImageData {
			return false
		}
		rest := strings.ToLower(stripURLSpace(u))
		return strings.HasPrefix(rest, "data:image/")
	}
	return true
}

func stripURLSpace(u string) string {
	return strings.Map(func(r rune) rune {
		if r <= 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, u)
}

// neutralizeRawText escapes any case-insensitive "</script" / "</style" (and "<!--"
// inside <script>) in raw text so it cannot terminate the element early. "<\/" is an
// equivalent escape in both JS strings and CSS.
func neutralizeRawText(tag, s string) string {
	lower := strings.ToLower(s)
	closeTag := "</" + tag
	if !strings.Contains(lower, closeTag) && !(tag == "script" && strings.Contains(s, "<!--")) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		if strings.HasPrefix(lower[i:], closeTag) {
			b.WriteString("<\\/")
			b.WriteString(s[i+2 : i+len(closeTag)])
			i += len(closeTag)
			continue
		}
		if tag == "script" && strings.HasPrefix(s[i:], "<!--") {
			b.WriteString("<\\!--")
			i += 4
			continue
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

func formatClass(val any) string {
	if val == nil || val == false {
		return ""
	}
	switch x := val.(type) {
	case string:
		return x
	case []string:
		var parts []string
		for _, s := range x {
			if s != "" {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, " ")
	case map[string]bool:
		keys := make([]string, 0, len(x))
		for k, ok := range x {
			if ok {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		return strings.Join(keys, " ")
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k, v := range x {
			if truthy(v) {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		return strings.Join(keys, " ")
	default:
		return strVal(val)
	}
}

// cssEscape keeps a style map's property or value inside its own declaration: "red; position: fixed" must not
// add a second one. A ";", "{" or "}" gets a backslash unless it has one, and so does a backslash at the end
// (cssEscape in runtime/lyn.js writes the same).
func cssEscape(css string) string {
	if !strings.ContainsAny(css, `;{}\`) {
		return css
	}
	var b strings.Builder
	for i := 0; i < len(css); i++ {
		switch c := css[i]; {
		case c == '\\' && i+1 < len(css):
			b.WriteByte(c)
			i++
			b.WriteByte(css[i])
		case c == '\\' || c == ';' || c == '{' || c == '}':
			b.WriteByte('\\')
			b.WriteByte(c)
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

func formatStyle(val any) string {
	if val == nil || val == false {
		return ""
	}
	switch x := val.(type) {
	case string:
		return x
	case map[string]string:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			if x[k] != "" {
				parts = append(parts, cssEscape(k)+":"+cssEscape(x[k]))
			}
		}
		return strings.Join(parts, ";")
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			if v := x[k]; v != nil && v != false && v != "" {
				parts = append(parts, cssEscape(k)+":"+cssEscape(strVal(v)))
			}
		}
		return strings.Join(parts, ";")
	default:
		return strVal(val)
	}
}

func strVal(v any) string {
	if v == nil {
		return ""
	}
	switch x := v.(type) {
	case string:
		return x
	case TrustedURL:
		return string(x)
	case bool:
		if x {
			return "true"
		}
		return "false"
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	default:
		return fmt.Sprint(v)
	}
}

func truthy(v any) bool {
	if v == nil {
		return false
	}
	switch x := v.(type) {
	case bool:
		return x
	case string:
		return x != ""
	case int:
		return x != 0
	case int64:
		return x != 0
	case float64:
		return x != 0
	default:
		rv := reflect.ValueOf(v)
		switch rv.Kind() {
		case reflect.Slice, reflect.Map, reflect.Array:
			return rv.Len() > 0
		}
		return true
	}
}

// Render renders any Node to an HTML string.
func Render(n Node) string {
	if n == nil {
		return ""
	}
	var b strings.Builder
	n.renderLyn(&b)
	return b.String()
}

// Escape escapes HTML text content (&, <, >, ", ').
func Escape(s string) string { return html.EscapeString(s) }

// EscapeAttr escapes an HTML attribute value.
func EscapeAttr(s string) string { return html.EscapeString(s) }

// -----------------------------------------------------------------------------
// Generic JSX & Go-in-the-browser helper functions

// If returns a when cond is true, otherwise b.
func If[T any](cond bool, a, b T) T {
	if cond {
		return a
	}
	return b
}

// Map transforms a slice of items into a Fragment Node.
func Map[T any](items []T, fn func(T) Node) Node {
	nodes := make([]Node, 0, len(items))
	for _, item := range items {
		nodes = append(nodes, fn(item))
	}
	return fragmentNode(nodes)
}

// MapIndexed transforms a slice with indices into a Fragment Node.
func MapIndexed[T any](items []T, fn func(int, T) Node) Node {
	nodes := make([]Node, 0, len(items))
	for i, item := range items {
		nodes = append(nodes, fn(i, item))
	}
	return fragmentNode(nodes)
}

// Number constrains numeric types for Sum helpers.
type Number interface {
	~int | ~int8 | ~int16 | ~int32 | ~int64 |
		~uint | ~uint8 | ~uint16 | ~uint32 | ~uint64 |
		~float32 | ~float64
}

// Sum sums all values in a map (e.g. cart map[string]int -> int).
// Compiled to __pe.go.sum(...) in the browser.
func Sum[K comparable, V Number](m map[K]V) V {
	var total V
	for _, v := range m {
		total += v
	}
	return total
}

// SumSlice sums all elements in a numeric slice.
func SumSlice[V Number](s []V) V {
	var total V
	for _, v := range s {
		total += v
	}
	return total
}

// Keys returns the keys of a map sorted in ascending order.
func Keys[K cmp.Ordered, V any](m map[K]V) []K {
	ks := slices.Collect(maps.Keys(m))
	slices.Sort(ks)
	return ks
}

// Values returns the values of a map.
func Values[K comparable, V any](m map[K]V) []V {
	return slices.Collect(maps.Values(m))
}

// FormatNumber formats a float with thousands commas and the given decimal places.
func FormatNumber(val float64, decimals int) string {
	if math.IsNaN(val) || math.IsInf(val, 0) {
		return strconv.FormatFloat(val, 'f', -1, 64) // NaN, +Inf, -Inf (not "+,Inf")
	}
	if decimals < 0 {
		decimals = 0
	}
	neg := val < 0
	if neg {
		val = -val
	}
	s := strconv.FormatFloat(val, 'f', decimals, 64)
	intPart, fracPart, hasFrac := strings.Cut(s, ".")
	var b strings.Builder
	if neg {
		b.WriteByte('-')
	}
	rem := len(intPart) % 3
	if rem > 0 {
		b.WriteString(intPart[:rem])
		if len(intPart) > rem {
			b.WriteByte(',')
		}
	}
	for i := rem; i < len(intPart); i += 3 {
		if i > rem {
			b.WriteByte(',')
		}
		b.WriteString(intPart[i : i+3])
	}
	if hasFrac {
		b.WriteByte('.')
		b.WriteString(fracPart)
	}
	return b.String()
}

// Filter returns a new slice containing elements for which fn returns true.
// Compiled to __pe.go.values(items).filter(fn) in the browser.
func Filter[T any](items []T, fn func(T) bool) []T {
	out := make([]T, 0, len(items))
	for _, x := range items {
		if fn(x) {
			out = append(out, x)
		}
	}
	return out
}

// MapSlice transforms every element of items using fn.
// Compiled to __pe.go.values(items).map(fn) in the browser.
func MapSlice[T any, R any](items []T, fn func(T) R) []R {
	out := make([]R, 0, len(items))
	for _, x := range items {
		out = append(out, fn(x))
	}
	return out
}

// FindOr returns the first element matching fn, or fallback when none match.
// Compiled to (__pe.go.values(items).find(fn) ?? fallback) in the browser.
func FindOr[T any](items []T, fn func(T) bool, fallback T) T {
	for _, x := range items {
		if fn(x) {
			return x
		}
	}
	return fallback
}

// Any reports whether at least one element of items satisfies fn.
// Compiled to __pe.go.values(items).some(fn) in the browser.
func Any[T any](items []T, fn func(T) bool) bool {
	for _, x := range items {
		if fn(x) {
			return true
		}
	}
	return false
}

// Count returns the number of elements in items for which fn returns true.
// Compiled to __pe.go.values(items).filter(fn).length in the browser.
func Count[T any](items []T, fn func(T) bool) int {
	n := 0
	for _, x := range items {
		if fn(x) {
			n++
		}
	}
	return n
}

// SumBy sums fn(x) across all elements of items.
// Compiled to __pe.go.values(items).reduce(...) in the browser.
func SumBy[T any](items []T, fn func(T) float64) float64 {
	total := 0.0
	for _, x := range items {
		total += fn(x)
	}
	return total
}

// Float parses any numeric or string value into float64 (0 on invalid input).
// Compiled to __pe.go.floatval(v) in the browser.
func Float(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case float32:
		return float64(x)
	case int:
		return float64(x)
	case int64:
		return float64(x)
	case int32:
		return float64(x)
	case uint:
		return float64(x)
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		if err != nil {
			return 0
		}
		return f
	case bool:
		if x {
			return 1
		}
		return 0
	default:
		f, _ := strconv.ParseFloat(strings.TrimSpace(fmt.Sprint(v)), 64)
		return f
	}
}

// Int parses any numeric or string value into int (0 on invalid input). A whole number keeps all its digits, such as an
// id beyond 2^53.
// Compiled to __pe.go.intval(v) in the browser.
func Int(v any) int {
	switch x := v.(type) {
	case int:
		return x
	case int64:
		return int(x)
	case bool, float32, float64:
		return int(Float(v))
	}
	if n, err := strconv.ParseInt(strings.TrimSpace(fmt.Sprint(v)), 10, 64); err == nil {
		return int(n)
	}
	return int(Float(v))
}

// Str formats any value into a string.
// Compiled to __pe.go.strval(v) in the browser.
func Str(v any) string {
	return strVal(v)
}

// Substr safely returns up to length runes of s starting at start (clamped to bounds).
// Compiled to __pe.go.substr(s, start, length) in the browser.
func Substr(s string, start, length int) string {
	runes := []rune(s)
	n := len(runes)
	if start < 0 {
		start = n + start
		if start < 0 {
			start = 0
		}
	}
	if start >= n || length <= 0 {
		return ""
	}
	end := n
	if length < n-start {
		end = start + length
	}
	return string(runes[start:end])
}
