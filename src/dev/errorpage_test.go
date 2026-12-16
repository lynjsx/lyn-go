package dev

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lyn-framework/lyn-go/src/compiler"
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
	reqJSON := httptest.NewRequest("GET", "/broken", nil)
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
	reqRPC := httptest.NewRequest("POST", "/_lyn/rpc", nil)
	reqRPC.Header.Set("X-Lyn-Rpc", "1")
	w = httptest.NewRecorder()
	RenderErrorPage(w, reqRPC, "RPC Error", "boom", relFile, 12, "", dir)
	if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), `"error":"boom"`) {
		t.Fatalf("unexpected RPC JSON error: %d %s", w.Code, w.Body.String())
	}

	// 3. HTML mode with relative file snippet, trace card, and redacted headers
	reqHTML := httptest.NewRequest("GET", "/about?x=1", nil)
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
	req := httptest.NewRequest("GET", "/", nil)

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
