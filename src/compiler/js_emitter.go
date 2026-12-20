package compiler

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// IslandBindings holds all compiled JS bindings for a single interactive component.
type IslandBindings struct {
	ComponentName string
	Events        []EventBinding
	Texts         map[int]string // slotID -> "(s, p) => ..."
	Attrs         []AttrBinding
	Blocks        map[int]string // slotID -> "(s, p) => ..."
	Handlers      map[int]string // handlerID -> "(s, p, e) => ..."
	Context       map[string]string
	UsesLive      bool
	UsesNav       bool
	Page          []PageBinding
	Calls         []CallBinding
	Helpers       map[string]string // safeJSName -> "function(...) { ... }"
	BrowserComps  map[string]string // safeJSName -> "{ name: ..., render: ... }"
	Derive        string            // "(__s,__p)=>{...}" computing reactive locals (see derive.go), or ""
}

type PageBinding struct {
	Kind string // "title", "head", "redirect"
	Fn   string // JS expression body for `(__s,__p)=>(...)`
}

type CallBinding struct {
	Vars        map[string]string // slot ("data"|"status"|"error"|"loading"|"progress") -> state var name
	Lazy        string            // "true", "false", or "(__s,__p)=>(...)"
	Fn          string            // non-empty for callback targets: "async (__s,__p,...)=>{...}"
	URL         string            // non-empty for URL targets: JS expression inside `(__s,__p)=>(...)`
	Method      string
	Body        string
	Headers     string
	Credentials string
}

type EventBinding struct {
	El    int
	Event string
	Fn    string
}

type AttrBinding struct {
	El   int
	Attr string
	Fn   string
}

// EmitComponentJS produces both the production minified JS and source-mapped debug JS for a component.
func EmitComponentJS(b *IslandBindings, unit *SourceUnit) (prodJS string, debugJS string) {
	if b == nil {
		return "", ""
	}
	raw := assembleComponentJS(b)
	prodJS = MinifyJS(StripSourceMarks(raw))
	debugJS = BuildDebugJS(raw, b.ComponentName, unit)
	return prodJS, debugJS
}

func assembleComponentJS(b *IslandBindings) string {
	var out strings.Builder

	// Helper functions & browser child components into __pe.fn
	if len(b.Helpers) > 0 || len(b.BrowserComps) > 0 {
		out.WriteString("window.__pe=window.__pe||{};window.__pe.fn=window.__pe.fn||{};\n")
		helperNames := make([]string, 0, len(b.Helpers))
		for k := range b.Helpers {
			helperNames = append(helperNames, k)
		}
		sort.Strings(helperNames)
		for _, k := range helperNames {
			out.WriteString(fmt.Sprintf("window.__pe.fn.%s=%s;\n", k, b.Helpers[k]))
		}
		compNames := make([]string, 0, len(b.BrowserComps))
		for k := range b.BrowserComps {
			compNames = append(compNames, k)
		}
		sort.Strings(compNames)
		for _, k := range compNames {
			out.WriteString(fmt.Sprintf("window.__pe.fn.%s=%s;\n", k, b.BrowserComps[k]))
		}
	}

	var fields []string

	if len(b.Events) > 0 {
		evParts := make([]string, len(b.Events))
		for i, ev := range b.Events {
			evJSON, _ := json.Marshal(ev.Event)
			evParts[i] = fmt.Sprintf("{el:%d,event:%s,fn:%s}", ev.El, string(evJSON), ev.Fn)
		}
		fields = append(fields, "events:["+strings.Join(evParts, ",")+"]")
	}

	if len(b.Texts) > 0 {
		ids := make([]int, 0, len(b.Texts))
		for id := range b.Texts {
			ids = append(ids, id)
		}
		sort.Ints(ids)
		tParts := make([]string, len(ids))
		for i, id := range ids {
			tParts[i] = fmt.Sprintf("%d:(__s,__p)=>(%s)", id, b.Texts[id])
		}
		fields = append(fields, "texts:{"+strings.Join(tParts, ",")+"}")
	}

	if len(b.Attrs) > 0 {
		aParts := make([]string, len(b.Attrs))
		for i, a := range b.Attrs {
			aJSON, _ := json.Marshal(a.Attr)
			aParts[i] = fmt.Sprintf("{el:%d,attr:%s,fn:(__s,__p)=>(%s)}", a.El, string(aJSON), a.Fn)
		}
		fields = append(fields, "attrs:["+strings.Join(aParts, ",")+"]")
	}

	if len(b.Blocks) > 0 {
		ids := make([]int, 0, len(b.Blocks))
		for id := range b.Blocks {
			ids = append(ids, id)
		}
		sort.Ints(ids)
		bParts := make([]string, len(ids))
		for i, id := range ids {
			bParts[i] = fmt.Sprintf("%d:(__s,__p)=>(%s)", id, b.Blocks[id])
		}
		fields = append(fields, "blocks:{"+strings.Join(bParts, ",")+"}")
	}

	if len(b.Handlers) > 0 {
		ids := make([]int, 0, len(b.Handlers))
		for id := range b.Handlers {
			ids = append(ids, id)
		}
		sort.Ints(ids)
		hParts := make([]string, len(ids))
		for i, id := range ids {
			hParts[i] = fmt.Sprintf("%d:%s", id, b.Handlers[id])
		}
		fields = append(fields, "handlers:{"+strings.Join(hParts, ",")+"}")
	}

	if len(b.Context) > 0 {
		keys := make([]string, 0, len(b.Context))
		for k := range b.Context {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		cParts := make([]string, len(keys))
		for i, k := range keys {
			kb, _ := json.Marshal(k)
			vb, _ := json.Marshal(b.Context[k])
			cParts[i] = fmt.Sprintf("%s:%s", string(kb), string(vb))
		}
		fields = append(fields, "context:{"+strings.Join(cParts, ",")+"}")
	}

	if b.UsesLive {
		fields = append(fields, "live:true")
	}

	if len(b.Page) > 0 {
		pParts := make([]string, len(b.Page))
		for i, p := range b.Page {
			kb, _ := json.Marshal(p.Kind)
			pParts[i] = fmt.Sprintf("{kind:%s,fn:(__s,__p)=>(%s)}", string(kb), p.Fn)
		}
		fields = append(fields, "page:["+strings.Join(pParts, ",")+"]")
	}

	if len(b.Calls) > 0 {
		cParts := make([]string, len(b.Calls))
		for i, c := range b.Calls {
			var props []string
			var vParts []string
			for _, slot := range []string{"data", "status", "error", "loading", "progress"} {
				if vName := c.Vars[slot]; vName != "" {
					vb, _ := json.Marshal(vName)
					vParts = append(vParts, fmt.Sprintf("%s:%s", slot, string(vb)))
				}
			}
			props = append(props, "vars:{"+strings.Join(vParts, ",")+"}")
			if c.Fn != "" {
				props = append(props, "fn:"+c.Fn)
			} else {
				props = append(props, fmt.Sprintf("url:(__s,__p)=>(%s)", c.URL))
				if c.Method != "" {
					props = append(props, fmt.Sprintf("method:(__s,__p)=>(%s)", c.Method))
				}
				if c.Body != "" {
					props = append(props, fmt.Sprintf("body:(__s,__p)=>(%s)", c.Body))
				}
				if c.Headers != "" {
					props = append(props, fmt.Sprintf("headers:(__s,__p)=>(%s)", c.Headers))
				}
				if c.Credentials != "" {
					props = append(props, fmt.Sprintf("credentials:(__s,__p)=>(%s)", c.Credentials))
				}
			}
			if c.Lazy != "" {
				props = append(props, "lazy:"+c.Lazy)
			}
			cParts[i] = "{" + strings.Join(props, ",") + "}"
		}
		fields = append(fields, "calls:["+strings.Join(cParts, ",")+"]")
	}

	if b.UsesNav {
		fields = append(fields, "nav:true")
	}

	compJSON, _ := json.Marshal(b.ComponentName)
	// Load-time code gets lines of its own, so that a breakpoint in a handler can't bind to it. MinifyJS drops
	// the newlines for production.
	reg := fmt.Sprintf("window.__lyn&&window.__lyn.register(%s,{\n%s\n});", string(compJSON), strings.Join(fields, ",\n"))
	if b.Derive != "" {
		reg = "(()=>{\n" + deriveDecl(b.Derive) + "\n" + reg + "\n})();"
	}
	out.WriteString(reg)
	// In lyn.guard(): an exception in this component's code (its helpers, its registration) is reported with its
	// name, and the components after it in the same script still register and hydrate
	return "window.__lyn&&window.__lyn.guard(" + string(compJSON) + ",()=>{\n" + out.String() + "\n});"
}

// deriveDecl declares the memoised derive function __D for a component's bindings (plain when the core runtime
// predates __pe.derive).
func deriveDecl(fn string) string {
	return "const " + deriveVar + "=(f=>window.__pe&&window.__pe.derive?window.__pe.derive(f):f)(" + fn + ");"
}

// -----------------------------------------------------------------------------
// Source Map v3 VLQ Generator & Stripper (matching phpeir/src/Compiler/SourceMap.php)

var (
	reSourceMark   = regexp.MustCompile(`\x01(\d+)@([^\x02]+)\x02`)
	reDebuggerMark = regexp.MustCompile(`\x01debugger\x02`)
)

// StripSourceMarks removes invisible source-map sentinels and `debugger;` markers for production JS.
func StripSourceMarks(js string) string {
	s := reSourceMark.ReplaceAllString(js, "")
	return reDebuggerMark.ReplaceAllString(s, "")
}

// MinifyJS strips redundant whitespace outside string literals for compact production bundles.
func MinifyJS(js string) string {
	var out strings.Builder
	i := 0
	n := len(js)
	for i < n {
		ch := js[i]
		if ch == '"' || ch == '\'' || ch == '`' {
			out.WriteByte(ch)
			i++
			for i < n && js[i] != ch {
				if js[i] == '\\' && i+1 < n {
					out.WriteByte(js[i])
					out.WriteByte(js[i+1])
					i += 2
					continue
				}
				out.WriteByte(js[i])
				i++
			}
			if i < n {
				out.WriteByte(ch)
				i++
			}
			continue
		}
		if ch == ' ' || ch == '\t' || ch == '\n' || ch == '\r' {
			// Preserve single space only between identifier-like tokens
			prev := byte(0)
			if out.Len() > 0 {
				s := out.String()
				prev = s[len(s)-1]
			}
			for i < n && (js[i] == ' ' || js[i] == '\t' || js[i] == '\n' || js[i] == '\r') {
				i++
			}
			next := byte(0)
			if i < n {
				next = js[i]
			}
			if isJSWord(prev) && isJSWord(next) {
				out.WriteByte(' ')
			}
			continue
		}
		out.WriteByte(ch)
		i++
	}
	return out.String()
}

func isJSWord(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '$'
}

// BuildDebugJS turns source-marked JS into readable debug JS with an inline Source Map v3 pointing back to `.lyn` lines.
func BuildDebugJS(markedJS, compName string, unit *SourceUnit) string {
	// Replace debugger marks with real `debugger;` statements
	s := reDebuggerMark.ReplaceAllString(markedJS, "debugger;\n")
	// Break lines at each source sentinel so mappings map cleanly line-by-line
	type mapping struct {
		genLine int
		genCol  int
		srcIdx  int
		srcLine int
		srcCol  int
	}
	var mappings []mapping
	var cleanLines []string
	var curLine strings.Builder

	sources := []string{}
	sourcesContent := []string{}
	srcIdxMap := map[string]int{}
	if unit != nil && unit.File != "" {
		srcIdxMap[unit.File] = 0
		sources = append(sources, "file://"+unit.File)
		sourcesContent = append(sourcesContent, unit.Original)
	}

	idx := 0
	for idx < len(s) {
		loc := reSourceMark.FindStringSubmatchIndex(s[idx:])
		if loc == nil {
			rest := s[idx:]
			for _, part := range strings.Split(rest, "\n") {
				if curLine.Len() > 0 && part != "" {
					curLine.WriteString(part)
				} else if part != "" {
					curLine.WriteString(part)
				}
				cleanLines = append(cleanLines, curLine.String())
				curLine.Reset()
			}
			break
		}
		before := s[idx : idx+loc[0]]
		if before != "" {
			parts := strings.Split(before, "\n")
			for pi, p := range parts {
				curLine.WriteString(p)
				if pi < len(parts)-1 {
					cleanLines = append(cleanLines, curLine.String())
					curLine.Reset()
				}
			}
		}
		offStr := s[idx+loc[2] : idx+loc[3]]
		file := s[idx+loc[4] : idx+loc[5]]
		off, _ := strconv.Atoi(offStr)
		si, ok := srcIdxMap[file]
		if !ok {
			si = len(sources)
			srcIdxMap[file] = si
			sources = append(sources, "file://"+file)
			if unit != nil && unit.File == file {
				sourcesContent = append(sourcesContent, unit.Original)
			} else {
				sourcesContent = append(sourcesContent, "")
			}
		}
		if curLine.Len() > 0 {
			cleanLines = append(cleanLines, curLine.String())
			curLine.Reset()
		}
		srcLine, srcCol := 1, 1
		if unit != nil && unit.File == file {
			srcLine, srcCol = OffsetToLineCol(unit.Original, off)
		}
		mappings = append(mappings, mapping{
			genLine: len(cleanLines),
			genCol:  0,
			srcIdx:  si,
			srcLine: srcLine - 1,
			srcCol:  srcCol - 1,
		})
		idx += loc[1]
	}
	if curLine.Len() > 0 {
		cleanLines = append(cleanLines, curLine.String())
	}

	// Encode VLQ mappings
	byLine := make([][]mapping, len(cleanLines))
	for _, m := range mappings {
		if m.genLine >= 0 && m.genLine < len(byLine) {
			byLine[m.genLine] = append(byLine[m.genLine], m)
		}
	}
	var vlqLines []string
	prevSrc, prevSrcLine, prevSrcCol := 0, 0, 0
	for _, lineMaps := range byLine {
		prevGenCol := 0
		var segs []string
		for _, m := range lineMaps {
			seg := encodeVLQ(m.genCol-prevGenCol) +
				encodeVLQ(m.srcIdx-prevSrc) +
				encodeVLQ(m.srcLine-prevSrcLine) +
				encodeVLQ(m.srcCol-prevSrcCol)
			segs = append(segs, seg)
			prevGenCol = m.genCol
			prevSrc = m.srcIdx
			prevSrcLine = m.srcLine
			prevSrcCol = m.srcCol
		}
		vlqLines = append(vlqLines, strings.Join(segs, ","))
	}

	// Only the lines that the browser code comes from: the rest of the file may be server code
	for si, content := range sourcesContent {
		if content == "" {
			continue
		}
		used := map[int]bool{}
		for _, m := range mappings {
			if m.srcIdx == si {
				used[m.srcLine] = true
			}
		}
		sourcesContent[si] = onlyLines(content, used)
	}

	sm := map[string]any{
		"version":        3,
		"sources":        sources,
		"sourcesContent": sourcesContent,
		"names":          []string{},
		"mappings":       strings.Join(vlqLines, ";"),
	}
	smBytes, _ := json.Marshal(sm)
	smB64 := base64.StdEncoding.EncodeToString(smBytes)

	sourceURL := "lyn:///" + strings.ReplaceAll(compName, "\\", "/") + ".js"
	if unit != nil && unit.File != "" {
		sourceURL = "lyn:///" + strings.TrimPrefix(unit.File, "/") + "." + SafeJSName(compName) + ".js"
	}

	return strings.Join(cleanLines, "\n") +
		"\n//# sourceURL=" + sourceURL +
		"\n//# sourceMappingURL=data:application/json;charset=utf-8;base64," + smB64
}

// onlyLines empties every line of text (0-based) that isn't in keep. Line numbers stay right. Lines with nothing but
// closing brackets stay too, so that what is left is easier to read.
func onlyLines(text string, keep map[int]bool) string {
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		if !keep[i] && strings.Trim(line, " \t\r)]},;") != "" {
			lines[i] = ""
		}
	}
	return strings.Join(lines, "\n")
}

const vlqChars = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"

func encodeVLQ(val int) string {
	v := val << 1
	if val < 0 {
		v = ((-val) << 1) | 1
	}
	var out strings.Builder
	for {
		digit := v & 31
		v >>= 5
		if v > 0 {
			digit |= 32
		}
		out.WriteByte(vlqChars[digit])
		if v == 0 {
			break
		}
	}
	return out.String()
}
