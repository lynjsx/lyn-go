package lsp

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lyn-framework/lyn-go/src/compiler"
)

func frame(body string) string {
	return "Content-Length: " + itoa(len(body)) + "\r\n\r\n" + body
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func TestReadMessageCapsContentLength(t *testing.T) {
	orig := MaxContentLength
	MaxContentLength = 16
	defer func() { MaxContentLength = orig }()

	big := strings.Repeat("x", 40)
	stream := "Content-Length: 40\r\n\r\n" + big + "Content-Length: 2\r\n\r\n{}"
	br := bufio.NewReader(strings.NewReader(stream))
	_, err := ReadMessage(br)
	var pe *rpcProtocolError
	if err == nil || !asProto(err, &pe) || pe.msg != "Request too large" {
		t.Fatalf("expected Request too large, got %v", err)
	}
	// The oversized body was skipped, so framing stays in sync.
	if msg, err := ReadMessage(br); err != nil || msg == nil {
		t.Fatalf("expected next message after skipped body, got %v %v", msg, err)
	}
	// Truncated oversized body -> I/O error, no allocation of the claimed size.
	br = bufio.NewReader(strings.NewReader("Content-Length: 1000\r\n\r\nshort"))
	if _, err := ReadMessage(br); err == nil || asProto(err, &pe) {
		t.Fatalf("expected I/O error on truncated oversized body, got %v", err)
	}
	// Absurd / overflowing lengths are Invalid Request, not a crash.
	br = bufio.NewReader(strings.NewReader("Content-Length: 99999999999999999999999\r\n\r\n"))
	if _, err := ReadMessage(br); err == nil || !asProto(err, &pe) {
		t.Fatalf("expected protocol error for overflowing length, got %v", err)
	}
}

func asProto(err error, target **rpcProtocolError) bool {
	pe, ok := err.(*rpcProtocolError)
	if ok {
		*target = pe
	}
	return ok
}

func TestServeRecoversPerMessage(t *testing.T) {
	s := NewServer()
	s.documents = nil // any didOpen now panics (assignment to nil map)
	in := frame(`{"jsonrpc":"2.0","id":7,"method":"textDocument/didOpen","params":{"textDocument":{"uri":"file:///x.lyng","text":"x"}}}`) +
		frame(`{"jsonrpc":"2.0","method":"textDocument/didOpen","params":{"textDocument":{"uri":"file:///y.lyng","text":"y"}}}`) +
		frame(`{"jsonrpc":"2.0","id":8,"method":"shutdown"}`) +
		frame(`{"jsonrpc":"2.0","method":"exit"}`)
	var out bytes.Buffer
	if code := s.Serve(strings.NewReader(in), &out); code != 0 {
		t.Fatalf("expected clean exit after recovered panics, got %d", code)
	}
	br := bufio.NewReader(&out)
	first, err := ReadMessage(br)
	if err != nil {
		t.Fatal(err)
	}
	errObj, _ := first["error"].(map[string]any)
	if first["id"] != float64(7) || errObj == nil || errObj["code"] != float64(codeInternalError) {
		t.Fatalf("expected internal error response for id 7, got %v", first)
	}
	second, err := ReadMessage(br)
	if err != nil || second["id"] != float64(8) {
		t.Fatalf("expected shutdown response next (panicking notification yields nothing), got %v %v", second, err)
	}
}

func TestOversizedFrameDoesNotKillServer(t *testing.T) {
	orig := MaxContentLength
	MaxContentLength = 30
	defer func() { MaxContentLength = orig }()
	in := "Content-Length: 40\r\n\r\n" + strings.Repeat("z", 40) + frame(`{"id":1,"method":"shutdown"}`)
	var out bytes.Buffer
	s := NewServer()
	if code := s.Serve(strings.NewReader(in), &out); code != 0 {
		t.Fatalf("unexpected exit code %d", code)
	}
	if !strings.Contains(out.String(), "Request too large") || !strings.Contains(out.String(), `"id":1`) {
		t.Fatalf("expected error then shutdown response, got %q", out.String())
	}
}

func TestCompilerPanicBecomesDiagnostic(t *testing.T) {
	origP, origS, origU := compileProjectWithOverridesFn, compileSingleFileFn, parseUnitFn
	t.Cleanup(func() { compileProjectWithOverridesFn, compileSingleFileFn, parseUnitFn = origP, origS, origU })
	compileProjectWithOverridesFn = func(string, bool, map[string]string) (*compiler.ProjectResult, error) {
		panic("project boom")
	}
	compileSingleFileFn = func(string, string, string) (*compiler.CompiledFile, error) { panic("single boom") }
	parseUnitFn = func(string, string, string) (*compiler.SourceUnit, error) { panic("parse boom") }

	a := NewAnalyzer()
	diags := a.Diagnostics("untitled:memory", "func Ext() lyn.Node")
	if len(diags) != 1 || !strings.Contains(diags[0].Message, "single boom") {
		t.Fatalf("expected single-file panic diagnostic, got %+v", diags)
	}

	proj := t.TempDir()
	_ = os.WriteFile(filepath.Join(proj, "lyn.json"), []byte(`{}`), 0o644)
	file := filepath.Join(proj, "ui", "x.lyng")
	_ = os.MkdirAll(filepath.Dir(file), 0o755)
	diags = a.Diagnostics(PathToURI(file), "func Ext() lyn.Node")
	if len(diags) != 1 || !strings.Contains(diags[0].Message, "project boom") {
		t.Fatalf("expected project panic diagnostic, got %+v", diags)
	}
	if syms := a.DocumentSymbols("untitled:memory", "x"); len(syms) != 0 {
		t.Fatalf("expected no symbols after parse panic, got %+v", syms)
	}
}

func TestMalformedBufferDoesNotCrash(t *testing.T) {
	// The reproducer from the compiler audit: a component declaration without a body.
	a := NewAnalyzer()
	_ = a.Diagnostics("untitled:memory", "package pages\n\nimport \"github.com/lyn-framework/lyn-go/lyn\"\n\nfunc Ext() lyn.Node\n")
	_ = a.DocumentSymbols("untitled:memory", "package pages\n\nfunc Ext() lyn.Node\n")
	var out bytes.Buffer
	s := NewServer()
	in := frame(`{"jsonrpc":"2.0","method":"textDocument/didOpen","params":{"textDocument":{"uri":"file:///tmp/ext.lyng","text":"package pages\nfunc Ext() lyn.Node\n"}}}`)
	if code := s.Serve(io.MultiReader(strings.NewReader(in)), &out); code != 0 {
		t.Fatalf("server died on malformed buffer: %d", code)
	}
}
