package cli

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/lynjsx/lyn-go/src/compiler"
)

// runTool powers editor plugins (e.g. the Lyn extension in lynjsx/lyn-editors) over stdin/stdout JSON.
//
// Modes:
//
//	lyn tool check <file.lyng>              — reads unsaved buffer from stdin, compiles in project context, returns diagnostics & symbols
//	lyn tool lookup <file.lyng> <name>      — resolves <Component> or Function across project for Go to Definition & Hover
//	lyn tool symbols <file.lyng>            — lists all project components (with typed props) & functions for autocomplete
func runTool(args []string, stdin io.Reader, stdout io.Writer) int {
	if len(args) < 2 {
		_ = json.NewEncoder(stdout).Encode(map[string]any{"ok": false, "error": "usage: lyn tool <check|lookup|symbols> <file> [name]"})
		return 1
	}
	mode := args[0]
	fileArg := args[1]
	absFile, _ := filepath.Abs(fileArg)

	srcBytes, _ := io.ReadAll(stdin)
	src := string(srcBytes)
	if src == "" && absFile != "" {
		if b, err := os.ReadFile(absFile); err == nil {
			src = string(b)
		}
	}

	projRoot := findProjectRoot(absFile)

	switch mode {
	case "check":
		return toolCheck(projRoot, absFile, src, stdout)
	case "lookup":
		name := ""
		if len(args) >= 3 {
			name = args[2]
		}
		return toolLookup(projRoot, absFile, src, name, stdout)
	case "symbols":
		return toolSymbols(projRoot, absFile, src, stdout)
	default:
		_ = json.NewEncoder(stdout).Encode(map[string]any{"ok": false, "error": "unknown tool mode: " + mode})
		return 1
	}
}

func toolCheck(projRoot, absFile, src string, stdout io.Writer) int {
	type diagOut struct {
		File       string `json:"file"`
		Line       int    `json:"line"`
		Col        int    `json:"col"`
		Offset     int    `json:"offset"`
		Message    string `json:"message"`
		Suggestion string `json:"suggestion,omitempty"`
	}

	var diags []diagOut
	var serverFns []string
	var compNames []string

	if projRoot != "" {
		res, cerr := safeCompileProjectWithOverrides(projRoot, false, map[string]string{absFile: src})
		if res == nil && cerr != nil {
			diags = append(diags, diagOut{File: absFile, Line: 1, Col: 1, Message: cerr.Error()})
		}
		if res != nil {
			relFile, _ := filepath.Rel(projRoot, absFile)
			relSlash := filepath.ToSlash(relFile)
			for _, e := range res.Errors {
				if e.File == relSlash || e.File == absFile || filepath.Base(e.File) == filepath.Base(absFile) {
					diags = append(diags, diagOut{
						File:       absFile,
						Line:       e.Line,
						Col:        e.Col,
						Offset:     e.Offset,
						Message:    e.Message,
						Suggestion: e.Suggestion,
					})
				}
			}
			for _, fn := range res.RPCFuncs {
				serverFns = append(serverFns, fn.FQN)
			}
			for _, u := range res.Units {
				for _, c := range u.Components {
					compNames = append(compNames, c.FQN)
				}
			}
		}
	} else {
		cf, cerr := safeCompileSingleFile(filepath.Base(absFile), "", src)
		if cf == nil && cerr != nil {
			diags = append(diags, diagOut{File: absFile, Line: 1, Col: 1, Message: cerr.Error()})
		}
		if cf != nil {
			for _, e := range cf.Errors {
				diags = append(diags, diagOut{
					File:       absFile,
					Line:       e.Line,
					Col:        e.Col,
					Offset:     e.Offset,
					Message:    e.Message,
					Suggestion: e.Suggestion,
				})
			}
			for fqn := range cf.ServerCalls {
				serverFns = append(serverFns, fqn)
			}
		}
	}

	_ = json.NewEncoder(stdout).Encode(map[string]any{
		"ok":              len(diags) == 0,
		"diagnostics":     diags,
		"serverFunctions": serverFns,
		"components":      compNames,
		"projectRoot":     projRoot,
	})
	return 0
}

func toolLookup(projRoot, absFile, src, name string, stdout io.Writer) int {
	if name == "" {
		_ = json.NewEncoder(stdout).Encode(map[string]any{"found": false})
		return 0
	}

	pkgAlias, symName := "", name
	if dot := strings.LastIndexByte(name, '.'); dot >= 0 {
		pkgAlias = name[:dot]
		symName = name[dot+1:]
	}

	var units []*compiler.SourceUnit
	var currentUnit *compiler.SourceUnit
	baseDir := filepath.Dir(absFile)

	if projRoot != "" {
		baseDir = projRoot
		res, _ := safeCompileProjectWithOverrides(projRoot, false, map[string]string{absFile: src})
		if res != nil {
			units = res.Units
			rel, _ := filepath.Rel(projRoot, absFile)
			relSlash := filepath.ToSlash(rel)
			for _, u := range units {
				if u.File == relSlash || u.File == absFile {
					currentUnit = u
					break
				}
			}
		}
	} else {
		u, _ := safeParseUnit(filepath.Base(absFile), "", src)
		if u != nil {
			units = []*compiler.SourceUnit{u}
			currentUnit = u
		}
	}

	targetImport := ""
	if currentUnit != nil {
		if pkgAlias != "" {
			targetImport = currentUnit.Imports[pkgAlias]
		} else {
			targetImport = currentUnit.PkgImport
		}
	}

	for _, u := range units {
		if targetImport != "" && u.PkgImport != targetImport && u.Package != pkgAlias {
			continue
		}
		for _, c := range u.Components {
			if c.Name == symName {
				line, col := compiler.OffsetToLineCol(u.Original, c.Offset)
				params := make([]map[string]any, len(c.Params))
				for i, p := range c.Params {
					params[i] = map[string]any{"name": p.Name, "type": p.Type}
				}
				fullPath := u.File
				if !filepath.IsAbs(fullPath) {
					fullPath = filepath.Join(baseDir, filepath.FromSlash(u.File))
				}
				_ = json.NewEncoder(stdout).Encode(map[string]any{
					"found":  true,
					"kind":   "component",
					"name":   c.Name,
					"fqn":    c.FQN,
					"file":   fullPath,
					"line":   line,
					"col":    col,
					"params": params,
					"route":  c.Directives.Route,
				})
				return 0
			}
		}
		for _, f := range u.Functions {
			if f.Name == symName {
				line, col := compiler.OffsetToLineCol(u.Original, f.Offset)
				params := make([]map[string]any, len(f.Params))
				for i, p := range f.Params {
					params[i] = map[string]any{"name": p.Name, "type": p.Type}
				}
				fullPath := u.File
				if !filepath.IsAbs(fullPath) {
					fullPath = filepath.Join(baseDir, filepath.FromSlash(u.File))
				}
				_ = json.NewEncoder(stdout).Encode(map[string]any{
					"found":   true,
					"kind":    "function",
					"name":    f.Name,
					"fqn":     f.FQN,
					"file":    fullPath,
					"line":    line,
					"col":     col,
					"params":  params,
					"returns": f.ReturnTypes,
					"route":   f.Directives.Route,
					"method":  f.Directives.Method,
				})
				return 0
			}
		}
	}

	_ = json.NewEncoder(stdout).Encode(map[string]any{"found": false})
	return 0
}

func toolSymbols(projRoot, absFile, src string, stdout io.Writer) int {
	var units []*compiler.SourceUnit
	if projRoot != "" {
		res, _ := safeCompileProjectWithOverrides(projRoot, false, map[string]string{absFile: src})
		if res != nil {
			units = res.Units
		}
	} else {
		u, _ := safeParseUnit(filepath.Base(absFile), "", src)
		if u != nil {
			units = []*compiler.SourceUnit{u}
		}
	}

	var comps []map[string]any
	var funcs []map[string]any
	for _, u := range units {
		for _, c := range u.Components {
			params := make([]map[string]any, len(c.Params))
			for i, p := range c.Params {
				params[i] = map[string]any{"name": p.Name, "type": p.Type}
			}
			comps = append(comps, map[string]any{
				"name":        c.Name,
				"pkg":         u.Package,
				"fqn":         c.FQN,
				"file":        c.File,
				"params":      params,
				"hasChildren": c.HasChildren,
			})
		}
		for _, f := range u.Functions {
			params := make([]map[string]any, len(f.Params))
			for i, p := range f.Params {
				params[i] = map[string]any{"name": p.Name, "type": p.Type}
			}
			funcs = append(funcs, map[string]any{
				"name":    f.Name,
				"pkg":     u.Package,
				"fqn":     f.FQN,
				"file":    f.File,
				"params":  params,
				"returns": f.ReturnTypes,
			})
		}
	}
	_ = json.NewEncoder(stdout).Encode(map[string]any{
		"components": comps,
		"functions":  funcs,
	})
	return 0
}

func findProjectRoot(startPath string) string {
	dir := startPath
	if info, err := os.Stat(dir); err == nil && !info.IsDir() {
		dir = filepath.Dir(dir)
	} else if err != nil {
		dir = filepath.Dir(dir)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "lyn.json")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}
