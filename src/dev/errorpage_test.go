package dev

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/src/compiler"
)

func TestRenderErrorPageHTMLAndJSON(t *testing.T) {
	dir := t.TempDir()
	srcLines := make([]string, 25)
	for i := range srcLines {
		srcLines[i] = "line content here"
	}
	srcLines[11] = "return (<broken>)"
	relFile := filepath.Join("ui", "page.lyng")
	absFile := filepath.Join(dir, relFile)
	if err := os.MkdirAll(filepath.Dir(absFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(absFile, []byte(strings.Join(srcLines, "\r\n")), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. JSON mode via Accept header
	reqJSON := localDevReq("GET", "/broken")
	reqJSON.Header.Set("Accept", "application/json")
	w := httptest.NewRecorder()
	RenderErrorPage(w, reqJSON, "Compile Error", "bad tag", relFile, 12, "trace info", dir)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500, got %d", w.Code)
	}
	var jsonOut map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &jsonOut); err != nil || jsonOut["error"] != "bad tag" {
		t.Fatalf("unexpected JSON error payload: %s", w.Body.String())
	}

	// 2. JSON mode via X-Lyn-Rpc header
	reqRPC := localDevReq("POST", "/_lyn/rpc")
	reqRPC.Header.Set("X-Lyn-Rpc", "1")
	w = httptest.NewRecorder()
	RenderErrorPage(w, reqRPC, "RPC Error", "boom", relFile, 12, "", dir)
	if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), `"error":"boom"`) {
		t.Fatalf("unexpected RPC JSON error: %d %s", w.Code, w.Body.String())
	}

	// 3. HTML mode with relative file snippet, trace card, and redacted headers
	reqHTML := localDevReq("GET", "/about?x=1")
	reqHTML.Header.Set("Authorization", "Bearer top-secret")
	reqHTML.Header.Set("User-Agent", "LynTest")
	w = httptest.NewRecorder()
	RenderErrorPage(w, reqHTML, "Compile Error", "unexpected token", relFile, 12, "stack line 1", dir)
	body := w.Body.String()
	if w.Code != http.StatusInternalServerError ||
		!strings.Contains(body, "code-line hit") ||
		!strings.Contains(body, "Diagnostics / Stack Trace") ||
		!strings.Contains(body, "••••••••") ||
		!strings.Contains(body, relFile+":12") {
		t.Fatalf("unexpected HTML error page:\n%s", body)
	}

	// 4. HTML mode with nonexistent file & empty trace & line=0 (formatLoc without line)
	w = httptest.NewRecorder()
	RenderErrorPage(w, reqHTML, "Error", "missing file", "missing.lyng", 10, "   ", dir)
	if strings.Contains(w.Body.String(), "code-line hit") {
		t.Fatalf("did not expect source snippet for missing file")
	}
	if got := formatLoc("onlyfile.lyng", 0); got != "onlyfile.lyng" {
		t.Fatalf("formatLoc with line=0 got %q", got)
	}
	if got := formatLoc("", 5); got != "" {
		t.Fatalf("formatLoc with empty file got %q", got)
	}
	if expectsJSON(nil) {
		t.Fatal("expectsJSON(nil) should be false")
	}
}

func TestRenderCompileErrorsAndPanicHook(t *testing.T) {
	dir := t.TempDir()
	req := localDevReq("GET", "/")

	// Empty error slice
	w := httptest.NewRecorder()
	RenderCompileErrors(w, req, nil, dir)
	if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "Unknown compile error") {
		t.Fatalf("unexpected empty compile error response: %d %s", w.Code, w.Body.String())
	}

	// Non-empty compile errors
	errs := []*compiler.CompileError{
		{File: "ui/index.lyng", Line: 5, Col: 2, Message: "unclosed div", Suggestion: "add </div>"},
		{File: "ui/index.lyng", Line: 9, Col: 1, Message: "second error"},
	}
	w = httptest.NewRecorder()
	RenderCompileErrors(w, req, errs, dir)
	if w.Code != http.StatusInternalServerError ||
		!strings.Contains(w.Body.String(), "unclosed div") ||
		!strings.Contains(w.Body.String(), "second error") {
		t.Fatalf("unexpected compile errors page: %s", w.Body.String())
	}

	// PanicHook
	hook := PanicHook(dir)
	w = httptest.NewRecorder()
	hook(w, localDevReq("GET", "/"), "nil pointer boom")
	if w.Code != http.StatusInternalServerError ||
		!strings.Contains(w.Body.String(), "Runtime Panic") ||
		!strings.Contains(w.Body.String(), "nil pointer boom") {
		t.Fatalf("unexpected panic hook page: %s", w.Body.String())
	}
}

// What an error page tells goes to a browser on this computer only, and never with a password in it. The title is what
// a page that is already open shows over itself.
func TestErrorPagesTellOnlyTheDeveloper(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "shop.lyng"), []byte("package main\n// the source line\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	errs := []*compiler.CompileError{{File: "shop.lyng", Line: 2, Message: "no such tag at postgres://shop:hunter2pass@db.internal/shop"}}
	ask := func(accept string, change func(*http.Request)) *httptest.ResponseRecorder {
		r := localDevReq("GET", "/")
		r.Header.Set("Accept", accept)
		change(r)
		w := httptest.NewRecorder()
		RenderCompileErrors(w, r, errs, dir)
		return w
	}
	here := func(*http.Request) {}
	page := ask("text/html", here).Body.String()
	if !strings.Contains(page, "the source line") || strings.Contains(page, "hunter2pass") ||
		!strings.Contains(page, "<title>Compile Error: no such tag at postgres://••••••••@db.internal/shop\n\nshop.lyng:2</title>") {
		t.Fatalf("the developer's page: %s", page)
	}
	if body := ask("application/json", here).Body.String(); !strings.Contains(body, `"line":2`) || strings.Contains(body, "hunter2pass") {
		t.Fatalf("the developer's JSON: %s", body)
	}
	for who, change := range map[string]func(*http.Request){
		"another computer": func(r *http.Request) { r.RemoteAddr = "192.0.2.7:4000" },
		"a tunnel":         func(r *http.Request) { r.Header.Set("X-Forwarded-For", "192.0.2.7") },
	} {
		for accept, want := range map[string]string{"text/html": "in the terminal of the development server", "application/json": `{"error":"Internal Server Error"}`} {
			w := ask(accept, change)
			body := w.Body.String()
			if w.Code != 500 || !strings.Contains(body, want) || strings.Contains(body, "shop") || strings.Contains(body, "source line") || strings.Contains(body, "Compile") {
				t.Errorf("%s got %d %s", who, w.Code, body)
			}
		}
	}
}
