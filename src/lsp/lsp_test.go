package lsp

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/src/compiler"
)

func makeLSPProject(t *testing.T) (root, aboutPath, badgePath, otherPagePath string) {
	t.Helper()
	root = t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "ui", "pages"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "ui", "components"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module lsptestapp\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "lyn.json"), []byte(`{"sources":{"ui":""},"navigation":"spa"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	badgeSrc := `package components

import "github.com/lynjsx/lyn-go/lyn"

func FormatLabel(prefix string, count int) string {
	return prefix
}

func Badge(label string, count int, children lyn.Node) lyn.Node {
	return (
		<span class="badge">{label} ({count}){children}</span>
	)
}
`
	badgePath = filepath.Join(root, "ui", "components", "badge.lyng")
	if err := os.WriteFile(badgePath, []byte(badgeSrc), 0o644); err != nil {
		t.Fatal(err)
	}

	otherPageSrc := `package pages

import "github.com/lynjsx/lyn-go/lyn"

func SharedHelper(x string) string {
	return x
}

func HelperCard(title string) lyn.Node {
	return (<article>{title}</article>)
}
`
	otherPagePath = filepath.Join(root, "ui", "pages", "helper.lyng")
	if err := os.WriteFile(otherPagePath, []byte(otherPageSrc), 0o644); err != nil {
		t.Fatal(err)
	}

	aboutSrc := `package pages

import (
	"context"
	"strings"
	"github.com/lynjsx/lyn-go/lyn"
	"lsptestapp/ui/components"
)

//lyn:route GET /api/ping/{id}
func PingEndpoint(ctx context.Context, id string) (map[string]string, error) {
	return map[string]string{"id": id}, nil
}

//lyn:route /api/status
func StatusEndpoint() {
}

//lyn:service billing
//lyn:auth admin redirect=/login
func ChargeBilling(ctx context.Context, amount int) string {
	return "ok"
}

//lyn:route /about/{slug}
func About(slug string) lyn.Node {
	reply := lyn.State("")
	lower := strings.ToLower(slug)
	return (
		<div>
			<components.Badge label={lower} count={1}><span>info</span></components.Badge>
			<HelperCard title={slug} />
			<button onClick={() => reply = ChargeBilling(42)}>Charge</button>
			<p>{SharedHelper(reply)}</p>
		</div>
	)
}
`
	aboutPath = filepath.Join(root, "ui", "pages", "about.lyng")
	if err := os.WriteFile(aboutPath, []byte(aboutSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	return root, aboutPath, badgePath, otherPagePath
}

func lineColOf(t *testing.T, src, substr string) (int, int) {
	t.Helper()
	idx := strings.Index(src, substr)
	if idx < 0 {
		t.Fatalf("substring %q not found in source", substr)
	}
	pos := offsetToPosition(src, idx)
	return pos.Line, pos.Character
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("read failed") }

type errWriter struct{ failAfter int }

func (w *errWriter) Write(p []byte) (int, error) {
	if w.failAfter <= 0 {
		return 0, errors.New("write failed")
	}
	w.failAfter--
	return len(p), nil
}

func TestURIPathProjectRootAndPositions(t *testing.T) {
	// Unix paths with spaces
	p := "/tmp/my app/pages/home.lyng"
	uri := PathToURI(p)
	if uri != "file:///tmp/my%20app/pages/home.lyng" {
		t.Fatalf("PathToURI = %q", uri)
	}
	if got := URIToPath(uri); got != p {
		t.Fatalf("URIToPath = %q, want %q", got, p)
	}

	// Windows drive paths
	winURI := PathToURI(`C:\Users\dev\my app\page.lyng`)
	if winURI != "file:///C:/Users/dev/my%20app/page.lyng" {
		t.Fatalf("Windows PathToURI = %q", winURI)
	}
	if got := URIToPath(winURI); got != "C:/Users/dev/my app/page.lyng" {
		t.Fatalf("Windows URIToPath = %q", got)
	}

	// Non-file and invalid URIs
	if got := URIToPath("https://example.com/a.lyng"); got != "" {
		t.Fatalf("expected empty for non-file URI, got %q", got)
	}
	if got := URIToPath("file://%zz"); got != "" {
		t.Fatalf("expected empty for invalid percent URI, got %q", got)
	}

	// FindProjectRoot: empty, lyn.json, go.mod-only, standalone
	if got := FindProjectRoot("   "); got != "" {
		t.Fatalf("expected empty root for blank path, got %q", got)
	}
	root, aboutPath, _, _ := makeLSPProject(t)
	if got := FindProjectRoot(aboutPath); got != root {
		t.Fatalf("FindProjectRoot(about) = %q, want %q", got, root)
	}
	if got := FindProjectRoot(filepath.Join(root, "ui", "pages")); got != root {
		t.Fatalf("FindProjectRoot(dir) = %q, want %q", got, root)
	}
	if got := FindProjectRoot(filepath.Join(root, "ui", "pages", "unsaved.lyng")); got != root {
		t.Fatalf("FindProjectRoot(unsaved) = %q, want %q", got, root)
	}

	goModOnly := t.TempDir()
	_ = os.WriteFile(filepath.Join(goModOnly, "go.mod"), []byte("module onlymod\n\ngo 1.24\n"), 0o644)
	if got := FindProjectRoot(filepath.Join(goModOnly, "sub", "x.lyng")); got != goModOnly {
		t.Fatalf("FindProjectRoot(go.mod only) = %q, want %q", got, goModOnly)
	}
	standalone := t.TempDir()
	if got := FindProjectRoot(filepath.Join(standalone, "alone.lyng")); got != "" {
		t.Fatalf("FindProjectRoot(standalone) = %q, want empty", got)
	}

	// UTF-16 offset <-> position conversion including surrogate pair (emoji) and clamping
	txt := "ab\n😀cd\nef"
	if pos := offsetToPosition(txt, -5); pos.Line != 0 || pos.Character != 0 {
		t.Fatalf("negative clamp failed: %+v", pos)
	}
	if pos := offsetToPosition(txt, 999); pos.Line != 2 || pos.Character != 2 {
		t.Fatalf("upper clamp failed: %+v", pos)
	}
	// 'c' is on line 1 after 😀 (2 UTF-16 code units)
	cOff := strings.Index(txt, "c")
	cPos := offsetToPosition(txt, cOff)
	if cPos.Line != 1 || cPos.Character != 2 {
		t.Fatalf("emoji offsetToPosition = %+v, want {1 2}", cPos)
	}
	if back := positionToOffset(txt, 1, 2); back != cOff {
		t.Fatalf("positionToOffset(1,2) = %d, want %d", back, cOff)
	}
	// Mid-surrogate (character=1) clamps cleanly before 😀
	if mid := positionToOffset(txt, 1, 1); mid != 3 {
		t.Fatalf("mid-surrogate offset = %d, want 3", mid)
	}
	// Negative / out-of-range line and character
	if got := positionToOffset(txt, -1, -2); got != 0 {
		t.Fatalf("negative line/char = %d, want 0", got)
	}
	if got := positionToOffset(txt, 99, 99); got != len(txt) {
		t.Fatalf("high line/char = %d, want %d", got, len(txt))
	}

	// wordAt & tokenLengthAt boundary checks
	if _, _, _, ok := wordAt("abc", -1); !ok {
		t.Fatal("expected wordAt clamp at start")
	}
	if w, _, _, ok := wordAt("abc.", 10); !ok || w != "abc" {
		t.Fatalf("expected trimmed trailing dot, got %q ok=%v", w, ok)
	}
	if w, _, _, ok := wordAt(".abc", 2); !ok || w != "abc" {
		t.Fatalf("expected trimmed leading dot, got %q ok=%v", w, ok)
	}
	if _, _, _, ok := wordAt("...", 1); ok {
		t.Fatal("expected false for dots-only")
	}
	if n := tokenLengthAt("abc", -1); n != 1 {
		t.Fatalf("tokenLengthAt(-1) = %d", n)
	}
	if n := tokenLengthAt("!!!", 0); n != 1 {
		t.Fatalf("tokenLengthAt(!!!) = %d", n)
	}
	long := strings.Repeat("a", 100)
	if n := tokenLengthAt(long, 0); n != 64 {
		t.Fatalf("tokenLengthAt(long) = %d, want 64", n)
	}
	if formatParamList([]compiler.ParamInfo{{Name: "x"}}) != "x" {
		t.Fatal("expected untyped param formatting")
	}
	if componentLine(&compiler.ComponentInfo{}) != 0 || funcLine(&compiler.FuncInfo{}) != 0 {
		t.Fatal("expected 0 line for nil unit")
	}
	loc := locationForDecl(analyzedDoc{}, "file:///mem.lyng", nil, "", 0, "Foo")
	if loc.Range.End.Character != 3 {
		t.Fatalf("unexpected fallback location: %+v", loc)
	}
}

func TestReadWriteMessageFramingAndErrors(t *testing.T) {
	// Write & Read round-trip
	var buf bytes.Buffer
	want := map[string]any{"jsonrpc": "2.0", "id": float64(1), "method": "initialize"}
	if err := WriteMessage(&buf, want); err != nil {
		t.Fatalf("WriteMessage failed: %v", err)
	}
	// Prepend blank line and extra Content-Type header to verify header parser
	framed := "\r\nContent-Type: application/vscode-jsonrpc; charset=utf-8\r\n" + buf.String()
	got, err := ReadMessage(bufio.NewReader(strings.NewReader(framed)))
	if err != nil {
		t.Fatalf("ReadMessage failed: %v", err)
	}
	if got["method"] != "initialize" {
		t.Fatalf("unexpected message: %+v", got)
	}

	// EOF cases
	for _, raw := range []string{"", "\r\n", "Content-Length: 5"} {
		if _, err := ReadMessage(bufio.NewReader(strings.NewReader(raw))); !errors.Is(err, io.EOF) {
			t.Fatalf("raw=%q: expected io.EOF, got %v", raw, err)
		}
	}
	// Truncated body
	if _, err := ReadMessage(bufio.NewReader(strings.NewReader("Content-Length: 20\r\n\r\n{}"))); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("expected ErrUnexpectedEOF, got %v", err)
	}
	// Non-EOF reader error
	if _, err := ReadMessage(bufio.NewReader(errReader{})); err == nil || errors.Is(err, io.EOF) {
		t.Fatalf("expected read error, got %v", err)
	}
	// Invalid Content-Length (0 and non-numeric) -> Invalid Request (-32600)
	for _, raw := range []string{"Content-Length: 0\r\n\r\n", "Content-Length: nope\r\n\r\n"} {
		_, err := ReadMessage(bufio.NewReader(strings.NewReader(raw)))
		var pe *rpcProtocolError
		if !errors.As(err, &pe) || pe.code != codeInvalidRequest || pe.Error() != "Invalid Request" {
			t.Fatalf("raw=%q: expected Invalid Request error, got %v", raw, err)
		}
	}
	// Invalid JSON -> Parse error (-32700)
	_, err = ReadMessage(bufio.NewReader(strings.NewReader("Content-Length: 3\r\n\r\n{{{")))
	var pe *rpcProtocolError
	if !errors.As(err, &pe) || pe.code != codeParseError {
		t.Fatalf("expected Parse error, got %v", err)
	}
	// Non-object JSON array -> Invalid Request (-32600)
	_, err = ReadMessage(bufio.NewReader(strings.NewReader("Content-Length: 5\r\n\r\n[1,2]")))
	if !errors.As(err, &pe) || pe.code != codeInvalidRequest {
		t.Fatalf("expected Invalid Request for JSON array, got %v", err)
	}

	// WriteMessage errors: marshal failure and writer failure
	if err := WriteMessage(&buf, make(chan int)); err == nil {
		t.Fatal("expected marshal error for chan")
	}
	if err := WriteMessage(&errWriter{failAfter: 0}, want); err == nil {
		t.Fatal("expected header write error")
	}
	if err := WriteMessage(&errWriter{failAfter: 1}, want); err == nil {
		t.Fatal("expected body write error")
	}
}

func TestAnalyzerDiagnosticsCompletionsHoverDefinitionSymbols(t *testing.T) {
	_, aboutPath, badgePath, otherPagePath := makeLSPProject(t)
	aboutBytes, err := os.ReadFile(aboutPath)
	if err != nil {
		t.Fatal(err)
	}
	aboutSrc := string(aboutBytes)
	aboutURI := PathToURI(aboutPath)
	badgeURI := PathToURI(badgePath)
	otherURI := PathToURI(otherPagePath)

	a := NewAnalyzer()

	// 1. Diagnostics: clean project file, broken unsaved project file, standalone clean & broken
	if diags := a.Diagnostics(aboutURI, aboutSrc); len(diags) != 0 {
		t.Fatalf("expected 0 diagnostics on clean about.lyng, got %+v", diags)
	}
	brokenProj := "package pages\nimport \"github.com/lynjsx/lyn-go/lyn\"\nfunc About() lyn.Node {\n\treturn (<div)\n}\n"
	diags := a.Diagnostics(aboutURI, brokenProj)
	if len(diags) == 0 || diags[0].Severity != 1 || diags[0].Source != "lyn" || diags[0].Range.Start.Line < 1 {
		t.Fatalf("expected project diagnostic with 0-based line, got %+v", diags)
	}

	// Diagnostics with Suggestion (e.g. non-JSON RPC param or compiler error with suggestion / Line fallback)
	badRPCSrc := `package pages
import "github.com/lynjsx/lyn-go/lyn"
func BadFn(ch chan int) string { return "" }
func About() lyn.Node {
	v := lyn.State("")
	return (<button onClick={() => v = BadFn(nil)}>{v}</button>)
}
`
	if d2 := a.Diagnostics(aboutURI, badRPCSrc); len(d2) == 0 || !strings.Contains(d2[0].Message, "non-JSON") {
		t.Fatalf("expected non-JSON diagnostic, got %+v", d2)
	}

	// Standalone clean & broken (with suggestion from compiler)
	standaloneURI := PathToURI(filepath.Join(t.TempDir(), "alone.lyng"))
	standaloneClean := "package alone\nimport \"github.com/lynjsx/lyn-go/lyn\"\nfunc Greet(n string) string { return n }\nfunc Alone() lyn.Node {\n\ts := lyn.State(\"\")\n\treturn (<button onClick={() => s = Greet(\"hi\")}>{s}</button>)\n}\n"
	if d := a.Diagnostics(standaloneURI, standaloneClean); len(d) != 0 {
		t.Fatalf("expected 0 standalone diagnostics, got %+v", d)
	}
	standaloneBroken := "package alone\nimport \"github.com/lynjsx/lyn-go/lyn\"\nfunc Alone() lyn.Node { return (<div><span></div>) }\n"
	if d := a.Diagnostics(standaloneURI, standaloneBroken); len(d) == 0 || d[0].Source != "lyn" {
		t.Fatalf("expected standalone diagnostic, got %+v", d)
	}
	// Non-file URI diagnostic (memory.lyng) with zero-offset syntax error
	if d := a.Diagnostics("untitled:1", "not valid go"); len(d) == 0 {
		t.Fatalf("expected diagnostic for untitled broken buffer")
	}

	// 2. Completions:
	// 2a. After `lyn.` -> all 38 required Lyn builtins
	lynDotSrc := "package pages\nfunc About() lyn.Node {\n\tx := lyn.\n\treturn (<div/>)\n}\n"
	line, col := lineColOf(t, lynDotSrc, "lyn.")
	items := a.Complete(aboutURI, lynDotSrc, line, col+len("lyn."))
	labelSet := make(map[string]bool, len(items))
	for _, it := range items {
		labelSet[it.Label] = true
	}
	requiredBuiltins := []string{
		"State", "Context", "Live", "LiveChannel", "Call", "CallMethod", "CallLazy",
		"CallBody", "CallHeaders", "CallCredentials", "Navigate", "WithShallow",
		"WithReplace", "WithReload", "WithTitle", "PageTitle", "PageHead", "PagePath",
		"PageRedirect", "PageStatus", "PageContext", "PageCookie", "Query", "QueryInt",
		"QueryBool", "ZIndex", "ZIndexNext", "ZIndexCurrent", "ZIndexRelease",
		"Map", "MapIndexed", "Filter", "If", "SumBy", "FormatNumber",
		"UploadedFile", "UploadedFileFromContext", "NewRpcError",
	}
	for _, req := range requiredBuiltins {
		if !labelSet[req] {
			t.Fatalf("missing lyn.%s in completion items", req)
		}
	}

	// 2b. After `<` -> project components + HTML tags (also exercises unsaved regex fallback)
	openTagSrc := "package pages\nimport \"github.com/lynjsx/lyn-go/lyn\"\nfunc DraftCard() lyn.Node {\n\treturn (<"
	line, col = lineColOf(t, openTagSrc, "(<")
	tagItems := a.Complete(aboutURI, openTagSrc, line, col+2)
	tagSet := make(map[string]bool)
	for _, it := range tagItems {
		tagSet[it.Label] = true
	}
	for _, want := range []string{"Badge", "HelperCard", "DraftCard", "div", "button", "section"} {
		if !tagSet[want] {
			t.Fatalf("missing %q in `<` completions", want)
		}
	}

	// 2c. Inside `<components.Badge ` -> component params (label, count, NOT children) + attrs + all 10 JSX events
	propSrc := strings.Replace(aboutSrc, `<components.Badge label={lower}`, `<components.Badge  label={lower}`, 1)
	line, col = lineColOf(t, propSrc, "<components.Badge  ")
	propItems := a.Complete(aboutURI, propSrc, line, col+len("<components.Badge "))
	propSet := make(map[string]bool)
	for _, it := range propItems {
		propSet[it.Label] = true
	}
	if !propSet["label"] || !propSet["count"] || propSet["children"] {
		t.Fatalf("unexpected component prop completions: label=%v count=%v children=%v", propSet["label"], propSet["count"], propSet["children"])
	}
	for _, ev := range []string{"onClick", "onInput", "onChange", "onSubmit", "onMount", "onDragStart", "onDragOver", "onDrop", "onDragEnd", "onKeyDown"} {
		if !propSet[ev] {
			t.Fatalf("missing JSX event %q in tag completions", ev)
		}
	}

	// 2d. General expression context -> components, server RPCs, endpoints, Go browser stdlib, plus broken-buffer regex fallback
	exprSrc := "package pages\nimport \"github.com/lynjsx/lyn-go/lyn\"\nfunc LocalDraft() string { return \"\" }\nfunc About() lyn.Node {\n\tx := \n\treturn (<div/>)\n}\n"
	line, col = lineColOf(t, exprSrc, "x := ")
	exprItems := a.Complete(aboutURI, exprSrc, line, col+len("x := "))
	exprSet := make(map[string]bool)
	for _, it := range exprItems {
		exprSet[it.Label] = true
	}
	for _, want := range []string{"lyn", "Badge", "HelperCard", "SharedHelper", "FormatLabel", "LocalDraft", "strings.ToLower", "fmt.Sprintf", "len"} {
		if !exprSet[want] {
			t.Fatalf("missing %q in general completions", want)
		}
	}
	// Clean buffer general completion also includes Endpoint detail
	line, col = lineColOf(t, aboutSrc, "reply := ")
	cleanExprItems := a.Complete(aboutURI, aboutSrc, line, col)
	foundEndpoint := false
	for _, it := range cleanExprItems {
		if it.Label == "PingEndpoint" && strings.Contains(it.Detail, "Endpoint") {
			foundEndpoint = true
		}
	}
	if !foundEndpoint {
		t.Fatal("expected PingEndpoint with Endpoint detail in general completions")
	}

	// 3. Hover:
	// 3a. Lyn Builtin (`lyn.State`)
	line, col = lineColOf(t, aboutSrc, "lyn.State")
	h := a.Hover(aboutURI, aboutSrc, line, col+5)
	if h == nil || !strings.Contains(h.Contents.Value, "Lyn Builtin") || !strings.Contains(h.Contents.Value, "func State") {
		t.Fatalf("unexpected hover for lyn.State: %+v", h)
	}
	// 3b. Cross-package Component (`components.Badge`)
	line, col = lineColOf(t, aboutSrc, "components.Badge")
	h = a.Hover(aboutURI, aboutSrc, line, col+12)
	if h == nil || !strings.Contains(h.Contents.Value, "Component") || !strings.Contains(h.Contents.Value, "badge.lyng") {
		t.Fatalf("unexpected hover for components.Badge: %+v", h)
	}
	// 3c. Component with `//lyn:route` (`About`)
	line, col = lineColOf(t, aboutSrc, "func About")
	h = a.Hover(aboutURI, aboutSrc, line, col+6)
	if h == nil || !strings.Contains(h.Contents.Value, "//lyn:route /about/{slug}") {
		t.Fatalf("unexpected hover for About: %+v", h)
	}
	// 3d. Server RPC with `//lyn:service` and `//lyn:auth` (`ChargeBilling`)
	line, col = lineColOf(t, aboutSrc, "ChargeBilling(42)")
	h = a.Hover(aboutURI, aboutSrc, line, col+2)
	if h == nil || !strings.Contains(h.Contents.Value, "Server RPC") || !strings.Contains(h.Contents.Value, "//lyn:service billing") || !strings.Contains(h.Contents.Value, "//lyn:auth admin redirect=/login") {
		t.Fatalf("unexpected hover for ChargeBilling: %+v", h)
	}
	// 3e. Endpoint with `//lyn:route GET` and multiple return types (`PingEndpoint`)
	line, col = lineColOf(t, aboutSrc, "func PingEndpoint")
	h = a.Hover(aboutURI, aboutSrc, line, col+6)
	if h == nil || !strings.Contains(h.Contents.Value, "Endpoint") || !strings.Contains(h.Contents.Value, "//lyn:route GET /api/ping/{id}") || !strings.Contains(h.Contents.Value, "(map[string]string, error)") {
		t.Fatalf("unexpected hover for PingEndpoint: %+v", h)
	}
	// 3f. Endpoint with 0 return types (`StatusEndpoint`)
	line, col = lineColOf(t, aboutSrc, "func StatusEndpoint")
	h = a.Hover(aboutURI, aboutSrc, line, col+6)
	if h == nil || !strings.Contains(h.Contents.Value, "func StatusEndpoint()") {
		t.Fatalf("unexpected hover for StatusEndpoint: %+v", h)
	}
	// 3g. Go browser stdlib (`strings.ToLower`)
	line, col = lineColOf(t, aboutSrc, "strings.ToLower")
	h = a.Hover(aboutURI, aboutSrc, line, col+9)
	if h == nil || !strings.Contains(h.Contents.Value, "Go Browser Stdlib") {
		t.Fatalf("unexpected hover for strings.ToLower: %+v", h)
	}
	// 3h. Unknown symbol and whitespace -> nil
	if h := a.Hover(aboutURI, aboutSrc, 0, 0); h != nil {
		t.Fatalf("expected nil hover on keyword/unknown, got %+v", h)
	}
	if h := a.Hover(aboutURI, "   ", 0, 1); h != nil {
		t.Fatalf("expected nil hover on whitespace, got %+v", h)
	}

	// 4. Definition (cross-file and same-file):
	// 4a. Cross-file component `<components.Badge` -> badge.lyng
	line, col = lineColOf(t, aboutSrc, "components.Badge")
	loc := a.Definition(aboutURI, aboutSrc, line, col+12)
	if loc == nil || loc.URI != badgeURI || loc.Range.Start.Line != 8 {
		t.Fatalf("unexpected definition for components.Badge: %+v (want %s line 8)", loc, badgeURI)
	}
	// 4b. Cross-file same-package component `<HelperCard` -> helper.lyng
	line, col = lineColOf(t, aboutSrc, "HelperCard")
	loc = a.Definition(aboutURI, aboutSrc, line, col+2)
	if loc == nil || loc.URI != otherURI {
		t.Fatalf("unexpected definition for HelperCard: %+v (want %s)", loc, otherURI)
	}
	// 4c. Same-file server RPC `ChargeBilling(42)` -> about.lyng
	line, col = lineColOf(t, aboutSrc, "ChargeBilling(42)")
	loc = a.Definition(aboutURI, aboutSrc, line, col+2)
	if loc == nil || loc.URI != aboutURI || loc.Range.Start.Line < 15 {
		t.Fatalf("unexpected definition for ChargeBilling: %+v", loc)
	}
	// 4d. Cross-file same-package function `SharedHelper(reply)` -> helper.lyng
	line, col = lineColOf(t, aboutSrc, "SharedHelper(reply)")
	loc = a.Definition(aboutURI, aboutSrc, line, col+2)
	if loc == nil || loc.URI != otherURI {
		t.Fatalf("unexpected definition for SharedHelper: %+v (want %s)", loc, otherURI)
	}
	// 4e. Broken buffer fallback regex definition
	brokenDef := "package p\nfunc TargetFn() string { return \"x\" }\nfunc Broken() { TargetFn(< }\n"
	line, col = lineColOf(t, brokenDef, "TargetFn(<")
	loc = a.Definition("untitled:broken", brokenDef, line, col+2)
	if loc == nil || loc.Range.Start.Line != 1 {
		t.Fatalf("expected fallback regex definition on line 1, got %+v", loc)
	}
	// 4f. Unknown symbol & whitespace -> nil
	if loc := a.Definition(aboutURI, aboutSrc, 0, 0); loc != nil {
		t.Fatalf("expected nil definition for package keyword, got %+v", loc)
	}
	if loc := a.Definition(aboutURI, "   ", 0, 1); loc != nil {
		t.Fatalf("expected nil definition on whitespace, got %+v", loc)
	}
	// 4g. Unqualified lookup when currentUnit is nil (broken current file jumping to another project file)
	brokenJump := "package pages\nfunc Broken() lyn.Node { return (<Badge) }\n"
	line, col = lineColOf(t, brokenJump, "Badge")
	loc = a.Definition(aboutURI, brokenJump, line, col+1)
	if loc == nil || loc.URI != badgeURI {
		t.Fatalf("expected cross-file jump from broken buffer to Badge, got %+v", loc)
	}
	// 4h. Unqualified lookup from clean file into another package (no pkg prefix)
	unqualSrc := aboutSrc + "\n// Badge\n"
	line, col = lineColOf(t, unqualSrc, "// Badge")
	loc = a.Definition(aboutURI, unqualSrc, line, col+4)
	if loc == nil || loc.URI != badgeURI {
		t.Fatalf("expected cross-package fallback jump to Badge, got %+v", loc)
	}

	// 5. DocumentSymbols:
	syms := a.DocumentSymbols(aboutURI, aboutSrc)
	if len(syms) != 4 {
		t.Fatalf("expected 4 symbols in about.lyng, got %d: %+v", len(syms), syms)
	}
	if syms[0].Name != "PingEndpoint" || !strings.Contains(syms[0].Detail, "Endpoint GET /api/ping/{id}") {
		t.Fatalf("unexpected sym[0]: %+v", syms[0])
	}
	if syms[1].Name != "StatusEndpoint" || !strings.Contains(syms[1].Detail, "Endpoint GET /api/status") {
		t.Fatalf("unexpected sym[1]: %+v", syms[1])
	}
	if syms[2].Name != "ChargeBilling" || !strings.Contains(syms[2].Detail, "[service: billing]") {
		t.Fatalf("unexpected sym[2]: %+v", syms[2])
	}
	if syms[3].Name != "About" || syms[3].Kind != symbolKindClass || !strings.Contains(syms[3].Detail, "Route /about/{slug}") {
		t.Fatalf("unexpected sym[3]: %+v", syms[3])
	}
	// Same-line symbols ordering + Component without route
	sameLine := "package p\nimport \"github.com/lynjsx/lyn-go/lyn\"\nfunc B() lyn.Node { return (<div/>) }; func A() string { return \"\" }\n"
	slSyms := a.DocumentSymbols("untitled:same", sameLine)
	if len(slSyms) != 2 || slSyms[0].Name != "B" || slSyms[1].Name != "A" {
		t.Fatalf("unexpected same-line symbols: %+v", slSyms)
	}
	// Fallback regex outline on broken file
	brokenOutline := "package p\nfunc BrokenComp(x int) lyn.Node {\n\treturn (<div)\n}\nfunc BrokenHelper(a string) string {\n\treturn a\n}\n"
	fbSyms := a.DocumentSymbols("untitled:fb", brokenOutline)
	if len(fbSyms) != 2 || fbSyms[0].Kind != symbolKindClass || fbSyms[1].Kind != symbolKindFunction {
		t.Fatalf("unexpected fallback symbols: %+v", fbSyms)
	}
}

func TestServerProtocolLifecycleAndServeLoop(t *testing.T) {
	_, aboutPath, _, _ := makeLSPProject(t)
	aboutURI := PathToURI(aboutPath)
	aboutBytes, _ := os.ReadFile(aboutPath)
	aboutSrc := string(aboutBytes)

	// Helper to encode messages into a stream
	encodeAll := func(msgs ...any) *bytes.Buffer {
		var b bytes.Buffer
		for _, m := range msgs {
			if raw, ok := m.(string); ok {
				b.WriteString(raw)
			} else if err := WriteMessage(&b, m); err != nil {
				t.Fatal(err)
			}
		}
		return &b
	}

	// Decode all messages from output buffer
	decodeAll := func(b *bytes.Buffer) []map[string]any {
		br := bufio.NewReader(bytes.NewReader(b.Bytes()))
		var out []map[string]any
		for {
			m, err := ReadMessage(br)
			if err != nil {
				break
			}
			out = append(out, m)
		}
		return out
	}

	// 1. Full session with initialize, initialized, cancelRequest, setTrace, bad frame recovery,
	//    didOpen, didChange, didSave, completion, hover, definition, documentSymbol, unknown req/notif, didClose, shutdown, exit -> 0
	lineState, colState := lineColOf(t, aboutSrc, "lyn.State")
	lineBadge, colBadge := lineColOf(t, aboutSrc, "components.Badge")

	inBuf := encodeAll(
		map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{}},
		map[string]any{"jsonrpc": "2.0", "method": "initialized"},
		map[string]any{"jsonrpc": "2.0", "method": "$/cancelRequest", "params": map[string]any{"id": 99}},
		map[string]any{"jsonrpc": "2.0", "method": "$/setTrace", "params": map[string]any{"value": "off"}},
		"Content-Length: 3\r\n\r\n{{{", // malformed JSON frame -> server replies -32700 and continues!
		map[string]any{
			"jsonrpc": "2.0",
			"method":  "textDocument/didOpen",
			"params": map[string]any{
				"textDocument": map[string]any{"uri": aboutURI, "text": "package pages\nfunc About() lyn.Node { return (<div) }\n"},
			},
		},
		map[string]any{
			"jsonrpc": "2.0",
			"method":  "textDocument/didChange",
			"params": map[string]any{
				"textDocument":   map[string]any{"uri": aboutURI},
				"contentChanges": []any{map[string]any{"text": aboutSrc}},
			},
		},
		map[string]any{
			"jsonrpc": "2.0",
			"method":  "textDocument/didSave",
			"params": map[string]any{
				"textDocument": map[string]any{"uri": aboutURI},
				"text":         aboutSrc,
			},
		},
		map[string]any{
			"jsonrpc": "2.0",
			"id":      2,
			"method":  "textDocument/completion",
			"params": map[string]any{
				"textDocument": map[string]any{"uri": aboutURI},
				"position":     map[string]any{"line": lineState, "character": colState + 4},
			},
		},
		map[string]any{
			"jsonrpc": "2.0",
			"id":      3,
			"method":  "textDocument/hover",
			"params": map[string]any{
				"textDocument": map[string]any{"uri": aboutURI},
				"position":     map[string]any{"line": lineState, "character": colState + 5},
			},
		},
		map[string]any{
			"jsonrpc": "2.0",
			"id":      4,
			"method":  "textDocument/definition",
			"params": map[string]any{
				"textDocument": map[string]any{"uri": aboutURI},
				"position":     map[string]any{"line": lineBadge, "character": colBadge + 12},
			},
		},
		map[string]any{
			"jsonrpc": "2.0",
			"id":      5,
			"method":  "textDocument/documentSymbol",
			"params": map[string]any{
				"textDocument": map[string]any{"uri": aboutURI},
			},
		},
		map[string]any{"jsonrpc": "2.0", "id": 6, "method": "unknown/request"},
		map[string]any{"jsonrpc": "2.0", "method": "unknown/notification"},
		map[string]any{
			"jsonrpc": "2.0",
			"method":  "textDocument/didClose",
			"params":  map[string]any{"textDocument": map[string]any{"uri": aboutURI}},
		},
		map[string]any{"jsonrpc": "2.0", "id": 7, "method": "shutdown"},
		map[string]any{"jsonrpc": "2.0", "method": "exit"},
	)

	srv := NewServer(NewAnalyzer())
	var outBuf bytes.Buffer
	if code := srv.Serve(inBuf, &outBuf); code != 0 {
		t.Fatalf("expected clean exit 0 after shutdown+exit, got %d", code)
	}

	frames := decodeAll(&outBuf)
	if len(frames) != 12 {
		t.Fatalf("expected 12 outgoing frames, got %d: %+v", len(frames), frames)
	}

	// Verify initialize response
	initRes := frames[0]["result"].(map[string]any)
	info := initRes["serverInfo"].(map[string]any)
	if info["name"] != "lyn-lsp" || info["version"] != Version {
		t.Fatalf("unexpected serverInfo: %+v", info)
	}
	caps := initRes["capabilities"].(map[string]any)
	triggers := caps["completionProvider"].(map[string]any)["triggerCharacters"].([]any)
	if fmt.Sprint(triggers) != "[< : .  ]" {
		t.Fatalf("unexpected triggerCharacters: %+v", triggers)
	}

	// Verify parse error recovery frame
	parseErr := frames[1]["error"].(map[string]any)
	if int(parseErr["code"].(float64)) != codeParseError {
		t.Fatalf("expected -32700 parse error, got %+v", parseErr)
	}

	// Verify didOpen published error diagnostic, didChange cleared it
	openDiags := frames[2]["params"].(map[string]any)["diagnostics"].([]any)
	if len(openDiags) == 0 {
		t.Fatal("expected diagnostics on broken didOpen")
	}
	changeDiags := frames[3]["params"].(map[string]any)["diagnostics"].([]any)
	if len(changeDiags) != 0 {
		t.Fatalf("expected 0 diagnostics after fixing didChange, got %+v", changeDiags)
	}

	// Verify unknown request -> -32601
	unkErr := frames[9]["error"].(map[string]any)
	if int(unkErr["code"].(float64)) != codeMethodNotFound {
		t.Fatalf("expected -32601 method not found, got %+v", unkErr)
	}

	// Verify didClose published empty diagnostics
	closeDiags := frames[10]["params"].(map[string]any)["diagnostics"].([]any)
	if len(closeDiags) != 0 {
		t.Fatalf("expected empty diagnostics on didClose, got %+v", closeDiags)
	}

	// 2. Exit without shutdown -> exit code 1
	srv2 := NewServer()
	var out2 bytes.Buffer
	if code := srv2.Serve(encodeAll(map[string]any{"jsonrpc": "2.0", "method": "exit"}), &out2); code != 1 {
		t.Fatalf("expected exit 1 without shutdown, got %d", code)
	}

	// 3. EOF without exit -> exit code 0 (also exercises passing *bufio.Reader directly)
	if code := srv2.Serve(bufio.NewReader(strings.NewReader("")), &out2); code != 0 {
		t.Fatalf("expected exit 0 on EOF, got %d", code)
	}

	// 4. HandleMessage edge cases: empty URIs, missing text in didChange, disk fallback on didSave/hover/def/docSymbol, nil hover/def
	s3 := NewServer()
	for _, method := range []string{"textDocument/didOpen", "textDocument/didChange", "textDocument/didSave", "textDocument/didClose"} {
		if res := s3.HandleMessage(map[string]any{"method": method, "params": map[string]any{}}); len(res) != 0 {
			t.Fatalf("%s with empty URI should emit 0 frames, got %+v", method, res)
		}
	}
	// didChange with non-string text in last change
	if res := s3.HandleMessage(map[string]any{
		"method": "textDocument/didChange",
		"params": map[string]any{
			"textDocument":   map[string]any{"uri": aboutURI},
			"contentChanges": []any{map[string]any{"range": "ignored"}},
		},
	}); len(res) != 0 {
		t.Fatalf("didChange without text should emit 0 frames, got %+v", res)
	}
	// didSave without `text` reads file from disk
	if res := s3.HandleMessage(map[string]any{
		"method": "textDocument/didSave",
		"params": map[string]any{"textDocument": map[string]any{"uri": aboutURI}},
	}); len(res) != 1 {
		t.Fatalf("didSave disk fallback should emit publishDiagnostics, got %+v", res)
	}
	// Empty URI requests for completion, hover, definition, documentSymbol
	for _, m := range []string{"textDocument/completion", "textDocument/hover", "textDocument/definition", "textDocument/documentSymbol"} {
		res := s3.HandleMessage(map[string]any{"id": 10, "method": m, "params": map[string]any{}})
		if len(res) != 1 {
			t.Fatalf("%s empty URI expected 1 response, got %d", m, len(res))
		}
	}
	// Non-nil URI returning nil hover / nil definition (missing file on disk -> empty text)
	missingURI := PathToURI(filepath.Join(t.TempDir(), "missing.lyng"))
	for _, m := range []string{"textDocument/hover", "textDocument/definition"} {
		res := s3.HandleMessage(map[string]any{
			"id":     11,
			"method": m,
			"params": map[string]any{
				"textDocument": map[string]any{"uri": missingURI},
				"position":     map[string]any{"line": int64(0), "character": json.Number("0")},
			},
		})
		if res[0]["result"] != nil {
			t.Fatalf("%s on missing file should return untyped nil result, got %#v", m, res[0]["result"])
		}
	}
	// mapField / stringField / intField helper coverage
	if mapField(nil, "a") != nil || stringField(nil, "a") != "" || intField(nil, "a") != 0 {
		t.Fatal("nil map helper checks failed")
	}
	if intField(map[string]any{"x": 4}, "x") != 4 || intField(map[string]any{"x": "bad"}, "x") != 0 {
		t.Fatal("intField checks failed")
	}
}

func TestDotImportLynHoverAndCompletion(t *testing.T) {
	a := NewAnalyzer()
	uri := "untitled:dot"
	src := "package pages\n\nimport . \"github.com/lynjsx/lyn-go/lyn\"\n\nfunc Page() Node {\n\treq := PageRequest()\n\t_ = req\n\tx := \n\treturn <p>hi</p>\n}\n"
	h := a.Hover(uri, src, 5, 10)
	if h == nil || !strings.Contains(h.Contents.Value, "lyn.PageRequest") {
		t.Fatalf("hover on a bare lyn name: %+v", h)
	}
	items := a.Complete(uri, src, 7, len("\tx := "))
	found := false
	for _, it := range items {
		if it.Label == "State" {
			found = true
		}
	}
	if !found {
		t.Errorf("completion should offer State in a dot-import file")
	}
	plain := strings.Replace(src, "import . ", "import ", 1)
	if h := a.Hover(uri, plain, 5, 10); h != nil && strings.Contains(h.Contents.Value, "lyn.PageRequest") {
		t.Errorf("without the dot import a bare PageRequest is not lyn's: %+v", h)
	}
}
