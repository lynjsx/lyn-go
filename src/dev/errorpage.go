package dev

import (
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"

	"github.com/lynjsx/lyn-go/internal/mask"
	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/compiler"
)

const runtimePanicTitle = "Runtime Panic"

// RenderErrorPage renders the development error page (JSON for a client that expects it), without the passwords in it.
// Source code, paths, the stack, SQL and headers are for a visitor at this computer only (IsLocalDevRequest): everybody
// else gets a plain page that says where the details are. Write them to the log too.
func RenderErrorPage(w http.ResponseWriter, r *http.Request, title, message, sourceFile string, errLine int, extraTrace string, rootDir string) {
	if !IsLocalDevRequest(r) {
		renderPlainError(w, r)
		return
	}
	message, extraTrace = mask.Secrets(message), mask.Secrets(extraTrace)
	w.Header().Set("Cache-Control", "no-store")
	if expectsJSON(r) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": message,
			"file":  sourceFile,
			"line":  errLine,
		})
		return
	}

	snippetHTML := renderSourceSnippet(rootDir, sourceFile, errLine)
	var sqlHTML strings.Builder
	if conn := defaultDB(); conn != nil {
		for _, q := range conn.QueryLog() {
			sqlHTML.WriteString(fmt.Sprintf(`<div class="row"><code>%s</code> <span class="muted">%.2f ms</span></div>`,
				html.EscapeString(mask.Secrets(q.SQL)), q.DurationMs))
		}
	}

	var hdrHTML strings.Builder
	for k, v := range RedactHeaders(r.Header) {
		hdrHTML.WriteString(fmt.Sprintf(`<tr><td class="k">%s</td><td><code>%s</code></td></tr>`,
			html.EscapeString(k), html.EscapeString(v)))
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusInternalServerError)
	fmt.Fprintf(w, `<!DOCTYPE html><html><head><meta charset="utf-8"><title>%s</title>
<style>
body{margin:0;background:#0d1117;color:#e6edf3;font:14px/1.55 ui-sans-serif,system-ui,-apple-system,sans-serif}
.wrap{max-width:980px;margin:0 auto;padding:28px 20px}
.banner{background:#2d1215;border:1px solid #f85149;border-radius:10px;padding:18px 20px;margin-bottom:20px}
.badge{display:inline-block;background:#f85149;color:#fff;font-weight:700;font-size:11px;padding:2px 8px;border-radius:999px;text-transform:uppercase;letter-spacing:.04em}
h1{margin:8px 0 4px;font-size:20px;color:#fff}
.loc{color:#ffa198;font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-size:13px}
.card{background:#161b22;border:1px solid #30363d;border-radius:10px;padding:16px 18px;margin-bottom:16px}
.card h2{margin:0 0 10px;font-size:13px;text-transform:uppercase;letter-spacing:.05em;color:#8b949e}
.card h2 .path{text-transform:none;letter-spacing:0;font-family:ui-monospace,SFMono-Regular,Menlo,monospace;color:#adbac7}
pre{margin:0;overflow:auto;font:13px/1.6 ui-monospace,SFMono-Regular,Menlo,monospace}
.code-line{display:flex;padding:0 8px}
.code-line.hit{background:rgba(248,81,73,.22);border-left:3px solid #f85149}
.ln{width:46px;color:#6e7681;user-select:none;text-align:right;padding-right:14px}
table{width:100%%;border-collapse:collapse;font-size:13px}
td{padding:4px 8px;border-bottom:1px solid #21262d}
td.k{width:220px;color:#8b949e;font-weight:600}
.muted{color:#8b949e;font-size:12px}
.top-links{display:flex;justify-content:space-between;align-items:center;margin-bottom:12px}
a{color:#58a6ff;text-decoration:none}
</style></head><body><div class="wrap">
<div class="top-links"><span class="muted">Lyn-Go Development Error</span><a href="`+lyn.URL("/_lyn/studio")+`">Open Lyn Studio →</a></div>
<div class="banner">
  <span class="badge">%s</span>
  <h1>%s</h1>
  <div class="loc">%s</div>
</div>
%s
%s
<div class="card"><h2>Request (%s %s)</h2><table>%s</table></div>
%s
</div>%s</body></html>`,
		html.EscapeString(errorTitle(title, message, sourceFile, errLine)),
		html.EscapeString(title),
		html.EscapeString(message),
		html.EscapeString(formatLoc(sourceFile, errLine)),
		snippetHTML,
		renderTraceCard(extraTrace),
		html.EscapeString(r.Method),
		html.EscapeString(RedactURL(r.URL.RequestURI())),
		hdrHTML.String(),
		renderSQLCard(sqlHTML.String()),
		errorReloadScript(r, title != runtimePanicTitle),
	)
}

// RenderCompileErrors renders one or more `.lyn` compile errors on the dev error page.
func RenderCompileErrors(w http.ResponseWriter, r *http.Request, errs []*compiler.CompileError, rootDir string) {
	if len(errs) == 0 {
		RenderErrorPage(w, r, "Compile Error", "Unknown compile error", "", 0, "", rootDir)
		return
	}
	first := errs[0]
	var trace strings.Builder
	for _, e := range errs {
		trace.WriteString(e.Error())
		trace.WriteByte('\n')
	}
	RenderErrorPage(w, r, "Compile Error", first.Message+" "+first.Suggestion, first.File, first.Line, trace.String(), rootDir)
}

// PanicHook returns a lyn.ErrorPageHook that renders panics with a mapped stack trace.
//
// Only a visitor at this computer sees it (see RenderErrorPage). The app writes every panic to the log itself.
func PanicHook(rootDir string) func(w http.ResponseWriter, r *http.Request, recovered any) {
	return func(w http.ResponseWriter, r *http.Request, recovered any) {
		RenderErrorPage(w, r, runtimePanicTitle, fmt.Sprint(recovered), "", 0, string(debug.Stack()), rootDir)
	}
}

// errorTitle is the title of the page: it is what a page that is open already shows over itself (errorText in
// runtime/hmr.js), with its line breaks.
func errorTitle(title, message, file string, line int) string {
	text := title + ": " + strings.TrimSpace(message)
	if loc := formatLoc(file, line); loc != "" {
		text += "\n\n" + loc
	}
	return text
}

// renderPlainError is what everybody but the developer gets for an error: it says nothing about it.
func renderPlainError(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if expectsJSON(r) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": "Internal Server Error"})
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusInternalServerError)
	_, _ = io.WriteString(w, plainErrorPage)
}

// (the title and the line breaks: see errorText in runtime/hmr.js)
const plainErrorPage = `<!DOCTYPE html>
<html lang="en">
<head><meta charset="utf-8"><title>Lyn error</title></head>
<body>
<h1>Something went wrong</h1>
<p>The details are in the terminal of the development server, and in a browser on the developer's own computer.</p>
</body>
</html>
`

func renderSourceSnippet(rootDir, file string, targetLine int) string {
	if file == "" || targetLine <= 0 {
		return ""
	}
	full := file
	if !filepath.IsAbs(full) && rootDir != "" {
		full = filepath.Join(rootDir, file)
	}
	b, err := os.ReadFile(full)
	if err != nil {
		return ""
	}
	lines := strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n")
	start := max(1, targetLine-8)
	end := min(len(lines), targetLine+8)
	var buf strings.Builder
	buf.WriteString(`<div class="card"><h2>Source (<span class="path">` + html.EscapeString(file) + `</span>)</h2><pre>`)
	for ln := start; ln <= end; ln++ {
		cls := "code-line"
		if ln == targetLine {
			cls += " hit"
		}
		buf.WriteString(fmt.Sprintf(`<div class="%s"><span class="ln">%d</span><span>%s</span></div>`,
			cls, ln, html.EscapeString(lines[ln-1])))
	}
	buf.WriteString(`</pre></div>`)
	return buf.String()
}

func renderTraceCard(trace string) string {
	if strings.TrimSpace(trace) == "" {
		return ""
	}
	return `<div class="card"><h2>Diagnostics / Stack Trace</h2><pre>` + html.EscapeString(trace) + `</pre></div>`
}

func renderSQLCard(rows string) string {
	if rows == "" {
		return ""
	}
	return `<div class="card"><h2>SQL Queries</h2>` + rows + `</div>`
}

func formatLoc(file string, line int) string {
	if file == "" {
		return ""
	}
	if line > 0 {
		return fmt.Sprintf("%s:%d", file, line)
	}
	return file
}

func expectsJSON(r *http.Request) bool {
	if r == nil {
		return false
	}
	return strings.Contains(r.Header.Get("Accept"), "application/json") || r.Header.Get("X-Lyn-Rpc") == "1"
}
