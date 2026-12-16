package cli

import (
	"fmt"

	"github.com/lyn-framework/lyn-go/src/compiler"
)

// Compiler entry points are indirected (for tests) and always called through recover() so
// a compiler panic on malformed input is reported as an error, not a CLI crash.
var (
	compileProjectFn              = compiler.CompileProject
	compileProjectWithOverridesFn = compiler.CompileProjectWithOverrides
	compileSingleFileFn           = compiler.CompileSingleFile
	parseUnitFn                   = compiler.ParseUnit
)

func compilerPanicError(rec any) error {
	return fmt.Errorf("internal compiler error (panic): %v", rec)
}

func safeCompileProject(dir string, writeFiles bool) (res *compiler.ProjectResult, err error) {
	defer func() {
		if rec := recover(); rec != nil {
			res, err = nil, compilerPanicError(rec)
		}
	}()
	return compileProjectFn(dir, writeFiles)
}

func safeCompileProjectWithOverrides(dir string, writeFiles bool, overrides map[string]string) (res *compiler.ProjectResult, err error) {
	defer func() {
		if rec := recover(); rec != nil {
			res, err = nil, compilerPanicError(rec)
		}
	}()
	return compileProjectWithOverridesFn(dir, writeFiles, overrides)
}

func safeCompileSingleFile(file, pkgImport, src string) (cf *compiler.CompiledFile, err error) {
	defer func() {
		if rec := recover(); rec != nil {
			cf, err = nil, compilerPanicError(rec)
		}
	}()
	return compileSingleFileFn(file, pkgImport, src)
}

func safeParseUnit(file, pkgImport, src string) (u *compiler.SourceUnit, err error) {
	defer func() {
		if rec := recover(); rec != nil {
			u, err = nil, compilerPanicError(rec)
		}
	}()
	return parseUnitFn(file, pkgImport, src)
}
