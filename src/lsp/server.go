package lsp

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"

	"github.com/lynjsx/lyn-go/lyn"
)

// Version is the reported Lyn Language Server version: the Lyn-Go release it ships with.
const Version = lyn.Version

const (
	codeParseError     = -32700
	codeInvalidRequest = -32600
	codeMethodNotFound = -32601
	codeInternalError  = -32603
)

// MaxContentLength caps a single LSP message body (64 MiB). Larger frames are skipped
// without allocating and answered with an Invalid Request error.
var MaxContentLength = 64 << 20

type rpcProtocolError struct {
	code int
	msg  string
}

func (e *rpcProtocolError) Error() string { return e.msg }

// Server implements an LSP 3.17 JSON-RPC 2.0 language server over stdio streams.
type Server struct {
	mu                sync.Mutex
	analyzer          *Analyzer
	documents         map[string]string
	shutdownRequested bool
}

// NewServer creates a new LSP Server using the optional Analyzer (or a default Analyzer).
func NewServer(analyzer ...*Analyzer) *Server {
	var a *Analyzer
	if len(analyzer) > 0 && analyzer[0] != nil {
		a = analyzer[0]
	} else {
		a = NewAnalyzer()
	}
	return &Server{
		analyzer:  a,
		documents: make(map[string]string),
	}
}

// ReadMessage reads a single `Content-Length`-framed JSON-RPC 2.0 object from r.
func ReadMessage(r *bufio.Reader) (map[string]any, error) {
	contentLength := -1
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			if errors.Is(err, io.EOF) && line == "" {
				return nil, io.EOF
			}
			if !errors.Is(err, io.EOF) {
				return nil, err
			}
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			if contentLength >= 0 {
				break
			}
			if errors.Is(err, io.EOF) {
				return nil, io.EOF
			}
			continue
		}
		if strings.HasPrefix(strings.ToLower(trimmed), "content-length:") {
			val := strings.TrimSpace(trimmed[len("content-length:"):])
			n, convErr := strconv.Atoi(val)
			if convErr != nil || n <= 0 {
				contentLength = 0
			} else {
				contentLength = n
			}
		}
		if errors.Is(err, io.EOF) {
			return nil, io.EOF
		}
	}

	if contentLength <= 0 {
		return nil, &rpcProtocolError{code: codeInvalidRequest, msg: "Invalid Request"}
	}
	if contentLength > MaxContentLength {
		// Discard the oversized body in a streaming fashion to stay in sync with the framing.
		if _, err := io.CopyN(io.Discard, r, int64(contentLength)); err != nil {
			return nil, err
		}
		return nil, &rpcProtocolError{code: codeInvalidRequest, msg: "Request too large"}
	}

	body := make([]byte, contentLength)
	if _, err := io.ReadFull(r, body); err != nil {
		return nil, err
	}

	var decoded any
	if err := json.Unmarshal(body, &decoded); err != nil {
		return nil, &rpcProtocolError{code: codeParseError, msg: "Parse error"}
	}
	obj, ok := decoded.(map[string]any)
	if !ok {
		return nil, &rpcProtocolError{code: codeInvalidRequest, msg: "Invalid Request"}
	}
	return obj, nil
}

// WriteMessage writes a single `Content-Length`-framed JSON-RPC 2.0 message to w.
func WriteMessage(w io.Writer, msg any) error {
	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	header := fmt.Sprintf("Content-Length: %d\r\n\r\n", len(data))
	if _, err := io.WriteString(w, header); err != nil {
		return err
	}
	_, err = w.Write(data)
	return err
}

// Serve runs the blocking JSON-RPC 2.0 message loop on in/out until `exit` or EOF.
// Returns 0 on clean `shutdown`+`exit` or EOF, and 1 on `exit` without `shutdown`.
func (s *Server) Serve(in io.Reader, out io.Writer) int {
	br, ok := in.(*bufio.Reader)
	if !ok {
		br = bufio.NewReader(in)
	}
	for {
		msg, err := ReadMessage(br)
		if err != nil {
			var protoErr *rpcProtocolError
			if errors.As(err, &protoErr) {
				_ = WriteMessage(out, errorResponse(nil, protoErr.code, protoErr.msg))
				continue
			}
			return 0
		}
		if method, _ := msg["method"].(string); method == "exit" {
			s.mu.Lock()
			clean := s.shutdownRequested
			s.mu.Unlock()
			if clean {
				return 0
			}
			return 1
		}
		for _, res := range s.safeHandleMessage(msg) {
			_ = WriteMessage(out, res)
		}
	}
}

// Document accessors release the lock via defer so a panic recovered per message can never
// leave the server mutex held (which would deadlock every later request).
func (s *Server) setDocument(uri, text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.documents[uri] = text
}

func (s *Server) deleteDocument(uri string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.documents, uri)
}

func (s *Server) document(uri string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	text, ok := s.documents[uri]
	return text, ok
}

// safeHandleMessage runs HandleMessage with a per-message recover so one bad buffer or
// handler bug answers with an Internal Error instead of terminating the server.
func (s *Server) safeHandleMessage(msg map[string]any) (out []map[string]any) {
	defer func() {
		if rec := recover(); rec != nil {
			out = nil
			if id, hasID := msg["id"]; hasID {
				out = []map[string]any{errorResponse(id, codeInternalError, fmt.Sprintf("Internal error: %v", rec))}
			}
		}
	}()
	return s.HandleMessage(msg)
}

// HandleMessage processes a single decoded JSON-RPC 2.0 message and returns zero or more
// outgoing responses/notifications.
func (s *Server) HandleMessage(msg map[string]any) []map[string]any {
	id, hasID := msg["id"]
	method, _ := msg["method"].(string)
	params, _ := msg["params"].(map[string]any)
	if params == nil {
		params = map[string]any{}
	}

	switch method {
	case "initialize":
		return []map[string]any{resultResponse(id, map[string]any{
			"capabilities": map[string]any{
				"textDocumentSync": map[string]any{
					"openClose": true,
					"change":    1,
					"save":      map[string]any{"includeText": true},
				},
				"completionProvider": map[string]any{
					"triggerCharacters": []string{"<", ":", ".", " "},
				},
				"hoverProvider":          true,
				"definitionProvider":     true,
				"documentSymbolProvider": true,
			},
			"serverInfo": map[string]any{
				"name":    "lyn-lsp",
				"version": Version,
			},
		})}

	case "initialized", "$/cancelRequest", "$/setTrace":
		return []map[string]any{}

	case "shutdown":
		s.mu.Lock()
		s.shutdownRequested = true
		s.mu.Unlock()
		return []map[string]any{resultResponse(id, nil)}

	case "textDocument/didOpen":
		return s.handleDidOpen(params)

	case "textDocument/didChange":
		return s.handleDidChange(params)

	case "textDocument/didSave":
		return s.handleDidSave(params)

	case "textDocument/didClose":
		return s.handleDidClose(params)

	case "textDocument/completion":
		return []map[string]any{resultResponse(id, s.handleCompletion(params))}

	case "textDocument/hover":
		return []map[string]any{resultResponse(id, s.handleHover(params))}

	case "textDocument/definition":
		return []map[string]any{resultResponse(id, s.handleDefinition(params))}

	case "textDocument/documentSymbol":
		return []map[string]any{resultResponse(id, s.handleDocumentSymbol(params))}

	default:
		if hasID {
			return []map[string]any{errorResponse(id, codeMethodNotFound, fmt.Sprintf("Method not found: %s", method))}
		}
		return []map[string]any{}
	}
}

func (s *Server) handleDidOpen(params map[string]any) []map[string]any {
	td := mapField(params, "textDocument")
	uri := stringField(td, "uri")
	text := stringField(td, "text")
	if uri == "" {
		return []map[string]any{}
	}
	s.setDocument(uri, text)
	return []map[string]any{s.publishDiagnostics(uri, text)}
}

func (s *Server) handleDidChange(params map[string]any) []map[string]any {
	td := mapField(params, "textDocument")
	uri := stringField(td, "uri")
	changes, _ := params["contentChanges"].([]any)
	if uri == "" || len(changes) == 0 {
		return []map[string]any{}
	}
	last, _ := changes[len(changes)-1].(map[string]any)
	text, ok := last["text"].(string)
	if !ok {
		return []map[string]any{}
	}
	s.setDocument(uri, text)
	return []map[string]any{s.publishDiagnostics(uri, text)}
}

func (s *Server) handleDidSave(params map[string]any) []map[string]any {
	td := mapField(params, "textDocument")
	uri := stringField(td, "uri")
	if uri == "" {
		return []map[string]any{}
	}
	text, hasText := params["text"].(string)
	if !hasText {
		text = s.documentText(uri)
	}
	s.setDocument(uri, text)
	return []map[string]any{s.publishDiagnostics(uri, text)}
}

func (s *Server) handleDidClose(params map[string]any) []map[string]any {
	td := mapField(params, "textDocument")
	uri := stringField(td, "uri")
	if uri == "" {
		return []map[string]any{}
	}
	s.deleteDocument(uri)
	return []map[string]any{{
		"jsonrpc": "2.0",
		"method":  "textDocument/publishDiagnostics",
		"params": map[string]any{
			"uri":         uri,
			"diagnostics": []Diagnostic{},
		},
	}}
}

func (s *Server) handleCompletion(params map[string]any) map[string]any {
	uri, text, line, char := s.extractPosition(params)
	if uri == "" {
		return map[string]any{"isIncomplete": false, "items": []CompletionItem{}}
	}
	return map[string]any{
		"isIncomplete": false,
		"items":        s.analyzer.Complete(uri, text, line, char),
	}
}

func (s *Server) handleHover(params map[string]any) any {
	uri, text, line, char := s.extractPosition(params)
	if uri == "" {
		return nil
	}
	h := s.analyzer.Hover(uri, text, line, char)
	if h == nil {
		return nil
	}
	return h
}

func (s *Server) handleDefinition(params map[string]any) any {
	uri, text, line, char := s.extractPosition(params)
	if uri == "" {
		return nil
	}
	loc := s.analyzer.Definition(uri, text, line, char)
	if loc == nil {
		return nil
	}
	return loc
}

func (s *Server) handleDocumentSymbol(params map[string]any) []DocumentSymbol {
	td := mapField(params, "textDocument")
	uri := stringField(td, "uri")
	if uri == "" {
		return []DocumentSymbol{}
	}
	return s.analyzer.DocumentSymbols(uri, s.documentText(uri))
}

func (s *Server) extractPosition(params map[string]any) (uri, text string, line, character int) {
	td := mapField(params, "textDocument")
	pos := mapField(params, "position")
	uri = stringField(td, "uri")
	if uri != "" {
		text = s.documentText(uri)
	}
	return uri, text, intField(pos, "line"), intField(pos, "character")
}

func (s *Server) documentText(uri string) string {
	text, ok := s.document(uri)
	if ok {
		return text
	}
	if p := URIToPath(uri); p != "" {
		if b, err := os.ReadFile(p); err == nil {
			return string(b)
		}
	}
	return ""
}

func (s *Server) publishDiagnostics(uri, text string) map[string]any {
	return map[string]any{
		"jsonrpc": "2.0",
		"method":  "textDocument/publishDiagnostics",
		"params": map[string]any{
			"uri":         uri,
			"diagnostics": s.analyzer.Diagnostics(uri, text),
		},
	}
}

func resultResponse(id, result any) map[string]any {
	return map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"result":  result,
	}
}

func errorResponse(id any, code int, message string) map[string]any {
	return map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"error": map[string]any{
			"code":    code,
			"message": message,
		},
	}
}

func mapField(m map[string]any, key string) map[string]any {
	if m == nil {
		return nil
	}
	v, _ := m[key].(map[string]any)
	return v
}

func stringField(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, _ := m[key].(string)
	return v
}

func intField(m map[string]any, key string) int {
	if m == nil {
		return 0
	}
	switch v := m[key].(type) {
	case int:
		return v
	case float64:
		return int(v)
	case int64:
		return int(v)
	case json.Number:
		n, _ := v.Int64()
		return int(n)
	default:
		return 0
	}
}
