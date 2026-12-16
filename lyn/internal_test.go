package lyn

import (
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestInternalEdgeCases(t *testing.T) {
	// WithReload, WithReplace, WithShallow, WithTitle option closures
	var cfg navConfig
	WithReload()(&cfg)
	WithReplace()(&cfg)
	WithShallow()(&cfg)
	WithTitle("Tab 2")(&cfg)
	if !cfg.Reload || !cfg.Replace || !cfg.Shallow || cfg.Title != "Tab 2" {
		t.Fatalf("navConfig options did not apply: %+v", cfg)
	}

	// writeHTMLError with unknown HTTP status code
	recHTML := httptest.NewRecorder()
	writeHTMLError(recHTML, 599, "")
	if recHTML.Code != 599 || !strings.Contains(recHTML.Body.String(), "599 Error") {
		t.Fatalf("writeHTMLError(599) = %d %s", recHTML.Code, recHTML.Body.String())
	}

	// parseRPCArgs with malformed JSON array & object
	if _, _, _, err := parseRPCArgs(json.RawMessage(`[broken`)); err == nil || err.Status != http.StatusBadRequest {
		t.Fatalf("expected 400 for malformed array args, got %v", err)
	}
	if _, _, _, err := parseRPCArgs(json.RawMessage(`{broken`)); err == nil || err.Status != http.StatusBadRequest {
		t.Fatalf("expected 400 for malformed object args, got %v", err)
	}

	// writeRPCError with status 0 defaults to 500
	rec := httptest.NewRecorder()
	writeRPCError(rec, 0, "default 500", nil)
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), `"default 500"`) {
		t.Fatalf("writeRPCError(0) = %d %s", rec.Code, rec.Body.String())
	}

	// zIndexBootstrapJS default vs custom
	ZIndexReset()
	t.Cleanup(ZIndexReset)
	if got := zIndexBootstrapJS(); got != "" {
		t.Fatalf("expected empty zIndexBootstrapJS on default layers, got %q", got)
	}
	if err := ZIndexConfigure(map[string]int{"custom": 999}); err != nil {
		t.Fatal(err)
	}
	if got := zIndexBootstrapJS(); !strings.Contains(got, `"custom":999`) {
		t.Fatalf("expected custom layer in zIndexBootstrapJS, got %q", got)
	}
}

func TestSecurityHelpersInternal(t *testing.T) {
	if got := allowHeader([]string{"PROPFIND", "MKCOL", http.MethodDelete}, false); got != "DELETE, OPTIONS, MKCOL, PROPFIND" {
		t.Fatalf("allowHeader = %q", got)
	}
	if !urlIsSafe(" data:image/png;base64,AA", true) || urlIsSafe(" data:text/html,x", true) {
		t.Fatal("urlIsSafe data handling with leading space")
	}
	rec := httptest.NewRecorder()
	if (headResponseWriter{rec}).Unwrap() != rec {
		t.Fatal("headResponseWriter.Unwrap")
	}
	if jsonKindName(nil) != "a different type" || jsonKindName(reflect.TypeOf(new(int))) != "number" ||
		jsonKindName(reflect.TypeOf(make(chan int))) != "a different type" {
		t.Fatal("jsonKindName")
	}
	own := NewRpcError("custom", http.StatusTeapot)
	if uploadErrorResponse(own, false) != own {
		t.Fatal("uploadErrorResponse must pass RpcErrors through")
	}

	// A file part that cannot be opened yields a generic error (no OS error text).
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(""))
	req.Header.Set("Content-Type", "multipart/form-data; boundary=x")
	req.MultipartForm = &multipart.Form{File: map[string][]*multipart.FileHeader{"f": {{Filename: "a.txt"}}}}
	if _, err := parseUploads(req, 0, DefaultUploadMemoryLimit); err == nil || err.Error() != "Failed to open uploaded file" {
		t.Fatalf("parseUploads open error = %v", err)
	}
}
