package compiler

import (
	"fmt"
	"strings"
)

// CompileError represents a static diagnostic with exact file:line:column location in a `.lyn` file.
type CompileError struct {
	File       string `json:"file"`
	Offset     int    `json:"offset"`
	Line       int    `json:"line"`
	Col        int    `json:"col"`
	Message    string `json:"message"`
	Suggestion string `json:"suggestion,omitempty"`
}

func (e *CompileError) Error() string {
	loc := e.File
	if e.Line > 0 {
		loc = fmt.Sprintf("%s:%d:%d", e.File, e.Line, e.Col)
	}
	msg := e.Message
	if e.Suggestion != "" {
		msg += " " + e.Suggestion
	}
	if loc != "" {
		return loc + ": " + msg
	}
	return msg
}

// FormatGitHub formats the diagnostic as a GitHub Actions workflow error annotation.
func (e *CompileError) FormatGitHub() string {
	msg := e.Message
	if e.Suggestion != "" {
		msg += " " + e.Suggestion
	}
	msg = strings.ReplaceAll(msg, "\n", "%0A")
	return fmt.Sprintf("::error file=%s,line=%d,col=%d::%s", e.File, max(1, e.Line), max(1, e.Col), msg)
}

// NewError creates a CompileError computing 1-based line and column from byte offset in src.
func NewError(file, src string, offset int, msg string, suggestion ...string) *CompileError {
	line, col := OffsetToLineCol(src, offset)
	sug := ""
	if len(suggestion) > 0 {
		sug = suggestion[0]
	}
	return &CompileError{
		File:       file,
		Offset:     offset,
		Line:       line,
		Col:        col,
		Message:    msg,
		Suggestion: sug,
	}
}

// panicHook lets tests inject a panic at a compiler entry point (nil in production).
var panicHook func(stage string)

func runPanicHook(stage string) {
	if panicHook != nil {
		panicHook(stage)
	}
}

// internalError converts a recovered compiler panic into a diagnostic so that a single malformed
// file (or a compiler bug) surfaces as an error instead of crashing `lyn dev`, the LSP or the CLI.
func internalError(file, src string, r any) *CompileError {
	return NewError(file, src, 0, fmt.Sprintf("internal compiler error: %v", r),
		"This is a bug in the Lyn compiler; please report it with the file that triggers it.")
}

// OffsetToLineCol converts a 0-based byte offset in src to 1-based (line, col).
func OffsetToLineCol(src string, offset int) (int, int) {
	if offset < 0 {
		offset = 0
	}
	if offset > len(src) {
		offset = len(src)
	}
	line := 1
	lastNL := -1
	for i := 0; i < offset; i++ {
		if src[i] == '\n' {
			line++
			lastNL = i
		}
	}
	return line, offset - lastNL
}
