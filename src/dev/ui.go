package dev

import (
	"bytes"
	"embed"
	"encoding/json"
	"html"
	"strings"
)

// The pages of Studio and the Admin Console are the same files in every Lyn port (lyn-php's src/Dev/ui, copied
// byte for byte; see docs/studio-api.md). Never edit them here: change lyn-php's and copy them again.
//
//go:embed ui/studio.html ui/studio-graph.js ui/admin.html ui/admin-login.html ui/admin-forbidden.html
var sharedUI embed.FS

func sharedFile(name string) string {
	b, err := sharedUI.ReadFile("ui/" + name)
	if err != nil {
		panic("lyn: shared UI file missing: " + name)
	}
	return string(b)
}

var (
	studioPageFile     = sharedFile("studio.html")
	studioGraphJS      = sharedFile("studio-graph.js")
	adminPageFile      = sharedFile("admin.html")
	adminLoginFile     = sharedFile("admin-login.html")
	adminForbiddenFile = sharedFile("admin-forbidden.html")
)

// fillPlaceholders replaces each placeholder of src in one pass, so a value that contains another
// placeholder's name is left as it is. Placeholders look like __NAME__ (capitals and _).
func fillPlaceholders(src string, values map[string]string) string {
	var b strings.Builder
	b.Grow(len(src))
	for i := 0; i < len(src); {
		if strings.HasPrefix(src[i:], "__") {
			if end := strings.Index(src[i+2:], "__"); end > 0 {
				name := src[i : i+2+end+2]
				if v, ok := values[name]; ok {
					b.WriteString(v)
					i += len(name)
					continue
				}
			}
		}
		b.WriteByte(src[i])
		i++
	}
	return b.String()
}

// scriptJSON encodes v as JSON that is safe inside an inline <script>: <, >, &, ' and " in strings become
// \u003C, \u003E, \u0026, \u0027, \u0022 (docs/studio-api.md), / stays.
func scriptJSON(v any) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	out := strings.TrimSuffix(buf.String(), "\n")
	var b strings.Builder
	inString := false
	for i := 0; i < len(out); i++ {
		c := out[i]
		if inString {
			switch c {
			case '\\':
				i++
				if i < len(out) && out[i] == '"' {
					b.WriteString(`\u0022`)
				} else {
					b.WriteByte(c)
					if i < len(out) {
						b.WriteByte(out[i])
					}
				}
				continue
			case '"':
				inString = false
				b.WriteByte(c)
				continue
			case '<':
				b.WriteString(`\u003C`)
				continue
			case '>':
				b.WriteString(`\u003E`)
				continue
			case '&':
				b.WriteString(`\u0026`)
				continue
			case '\'':
				b.WriteString(`\u0027`)
				continue
			}
			b.WriteByte(c)
			continue
		}
		if c == '"' {
			inString = true
		}
		b.WriteByte(c)
	}
	return b.String()
}

// htmlText escapes & < > " ' for HTML.
func htmlText(s string) string { return html.EscapeString(s) }

// renderStudioHTML is studio.html with the graph view put in for its one placeholder.
func renderStudioHTML() string {
	return fillPlaceholders(studioPageFile, map[string]string{"__STUDIO_GRAPH_JS__": studioGraphJS})
}
