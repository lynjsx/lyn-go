package lsp

import (
	"fmt"

	"github.com/lyn-framework/lyn-go/src/compiler"
)

// Compiler entry points are indirected (for tests) and always called through recover():
// live editor buffers are routinely malformed, and a compiler panic must surface as a
// diagnostic instead of killing the language server.
var (
	compileProjectWithOverridesFn = compiler.CompileProjectWithOverrides
	compileSingleFileFn           = compiler.CompileSingleFile
	parseUnitFn                   = compiler.ParseUnit
)

func compilerPanicError(rec any) error {
	return fmt.Errorf("internal compiler error: %v", rec)
}

func safeCompileProjectWithOverrides(dir string, overrides map[string]string) (res *compiler.ProjectResult, err error) {
	defer func() {
		if rec := recover(); rec != nil {
			res, err = nil, compilerPanicError(rec)
		}
	}()
	return compileProjectWithOverridesFn(dir, false, overrides)
}

func safeCompileSingleFile(file, src string) (cf *compiler.CompiledFile, err error) {
	defer func() {
		if rec := recover(); rec != nil {
			cf, err = nil, compilerPanicError(rec)
		}
	}()
	return compileSingleFileFn(file, "", src)
}

func safeParseUnit(file, src string) (u *compiler.SourceUnit, err error) {
	defer func() {
		if rec := recover(); rec != nil {
			u, err = nil, compilerPanicError(rec)
		}
	}()
	return parseUnitFn(file, "", src)
}
