package lyn

import (
	"fmt"
	"net/http"
	"strings"

	lynrt "github.com/lynjsx/lyn-go/src/runtime"
)

// ServeRuntimeAsset serves `/_lyn/lyn.js` (and `?part=nav|hmr|call|live`) from the embedded dist files.
func ServeRuntimeAsset(w http.ResponseWriter, r *http.Request) {
	part := r.URL.Query().Get("part")
	if part == "" {
		part = "lyn"
	}
	switch part {
	case "lyn", "nav", "hmr", lynrt.PartCall, lynrt.PartLive:
	default:
		http.NotFound(w, r)
		return
	}
	code, _ := lynrt.Part(part)
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if v := r.URL.Query().Get("v"); v != "" && v == lynrt.Hash(part) {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	_, _ = w.Write([]byte(code))
}

// BuildScripts builds the `<script data-lyn-runtime>` and `<script data-lyn-components>` tags
// needed for the interactive components used on the current page.
func BuildScripts(session *RenderSession, spa, hot, debug bool, nonce string) string {
	used := session.UsedComponents()
	hasLive := session.HasLive()
	needsCore := len(used) > 0 || spa || hot || hasLive
	if !needsCore {
		return ""
	}

	nonceAttr := ""
	if nonce != "" {
		nonceAttr = fmt.Sprintf(` nonce="%s"`, EscapeAttr(nonce))
	}

	var b strings.Builder
	// Core runtime
	b.WriteString(fmt.Sprintf(`<script data-lyn-runtime%s src="`+BasePath()+`/_lyn/lyn.js?v=%s"></script>`, nonceAttr, lynrt.Hash("lyn")))
	if spa || hot {
		b.WriteString(fmt.Sprintf(`<script data-lyn-runtime%s src="`+BasePath()+`/_lyn/lyn.js?part=nav&v=%s"></script>`, nonceAttr, lynrt.Hash("nav")))
	}
	if hot {
		b.WriteString(fmt.Sprintf(`<script data-lyn-runtime%s src="`+BasePath()+`/_lyn/lyn.js?part=hmr&v=%s"></script>`, nonceAttr, lynrt.Hash("hmr")))
	}

	var allCompJS strings.Builder
	var chunks []string
	for _, name := range used {
		script, ok := session.Components.Get(name)
		if !ok {
			continue
		}
		code := script.JS
		if debug && script.DebugJS != "" && !session.hideSource {
			code = script.DebugJS
		}
		if code == "" {
			continue
		}
		allCompJS.WriteString(code)
		allCompJS.WriteByte('\n')
		chunks = append(chunks, code)
	}
	if len(chunks) == 0 {
		if hasLive {
			b.WriteString(fmt.Sprintf(`<script data-lyn-runtime%s src="`+BasePath()+`/_lyn/lyn.js?part=%s&v=%s"></script>`, nonceAttr, lynrt.PartLive, lynrt.Hash(lynrt.PartLive)))
		}
		return b.String()
	}

	compJS := allCompJS.String()
	if hasLive {
		compJS = "data-pe-live\n" + compJS
	}
	prelude := lynrt.InlinePrelude(compJS)
	if strings.Contains(compJS, "__pe.go.zIndex") {
		if zSeed := zIndexBootstrapJS(); zSeed != "" {
			prelude = zSeed + prelude
		}
	}
	if debug {
		if prelude != "" {
			b.WriteString(fmt.Sprintf(`<script data-lyn-components%s>%s</script>`, nonceAttr, safeInlineJS(prelude)))
		}
		for _, chunk := range chunks {
			b.WriteString(fmt.Sprintf(`<script data-lyn-components%s>%s</script>`, nonceAttr, safeInlineJS(chunk)))
		}
	} else {
		combined := prelude + strings.Join(chunks, "\n")
		b.WriteString(fmt.Sprintf(`<script data-lyn-components%s>%s</script>`, nonceAttr, safeInlineJS(combined)))
	}
	return b.String()
}

func safeInlineJS(js string) string {
	return strings.ReplaceAll(js, "</script", `<\/script`)
}
