package dev

import (
	"fmt"

	"github.com/lyn-framework/lyn-go/src/compiler"
)

// Compiler entry points are indirected so tests can inject failures; every call from the dev
// server, HMR rebuilds and Studio goes through a recover() so a compiler panic on a malformed
// .lyng file becomes a dev error page instead of killing `lyn serve`.
var (
	compileProjectFn = compiler.CompileProject
	parseUnitFn      = compiler.ParseUnit
)

func compilerPanicError(rec any) error {
	return fmt.Errorf("lyn: internal compiler error (panic): %v", rec)
}

func safeCompileProject(dir string, writeFiles bool) (res *compiler.ProjectResult, err error) {
	defer func() {
		if rec := recover(); rec != nil {
			res, err = nil, compilerPanicError(rec)
		}
	}()
	return compileProjectFn(dir, writeFiles)
}

func safeParseUnit(file, pkgImport, src string) (u *compiler.SourceUnit, err error) {
	defer func() {
		if rec := recover(); rec != nil {
			u, err = nil, compilerPanicError(rec)
		}
	}()
	return parseUnitFn(file, pkgImport, src)
}
