package dev

import (
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// What the code of a remote demo may use. Go only lets a program do what the packages it imports can do, so the
// code is held to a list of packages that compute and nothing else, before it runs for the first time (building
// Go runs none of it): there is no way in it to a file, a connection, another program or native code. The limits of
// the process (demoCommand) and, on macOS, the system's sandbox come on top.

const lynImport = "github.com/lynjsx/lyn-go/lyn"

// demoPackages are the packages a demo may import, next to lyn. What isn't here is refused, whatever it can do.
var demoPackages = strings.Fields(`bufio bytes cmp container/heap container/list container/ring context crypto/md5
	crypto/rand crypto/sha1 crypto/sha256 crypto/sha512 encoding encoding/base32 encoding/base64 encoding/binary
	encoding/csv encoding/hex encoding/json encoding/xml errors fmt hash hash/adler32 hash/crc32 hash/crc64 hash/fnv
	hash/maphash html image/color io iter maps math math/big math/bits math/cmplx math/rand math/rand/v2 net/url path
	regexp regexp/syntax slices sort strconv strings sync sync/atomic text/tabwriter time unicode unicode/utf16
	unicode/utf8 unique`)

// demoLyn are the names of package lyn that a component or a server function uses, by itself or in the Go that is
// generated from it. The rest of the package is about the app and its server: files, uploads, configuration.
var demoLyn = strings.Fields(`Any Attr AttrHTML AuthMeta BasePath BoolPtr Call CallBody CallCredentials CallHeaders
	CallLazy CallMethod CallOption CheckExactArgs ChildHTML ClosestMatch Context ContextPolicy Count DecodeArg
	DefineContext Element Escape EscapeAttr Event EventTarget Filter FindOr Float FormatNumber Fragment Handler
	HandlerAttrString If Int IntPtr IsAllowed Keys Live LiveBinding LiveChannel LiveTrackResult Map MapIndexed MapSlice
	NavOption Navigate NewRenderContext NewRpcError Node Number PagePath PageTitle PageURL ParamMeta PermissionMeta
	Query QueryBool QueryInt RateLimitMeta RawHTML RegisterComponent RegisterPermission RegisterServerFunc Remember
	Render RenderContext RenderContextVar RenderLive RenderState RpcError SafeURL ServerFuncMeta Show State Str Substr
	Sum SumBy SumSlice Text TextString TrackLiveReads TrustedURL URL Values WithReload WithReplace WithShallow WithTitle
	ZIndex ZIndexCSSVars ZIndexConfigure ZIndexCurrent ZIndexLayers ZIndexNext ZIndexRelease ZIndexReset ZIndexStack`)

// demoOverlay reads which Go file `lyn build` compiled for each .lyng file below dir.
func demoOverlay(dir string) (map[string]string, error) {
	b, err := os.ReadFile(filepath.Join(dir, ".lyn-cache", "overlay.json"))
	if err != nil {
		return nil, err
	}
	var overlay struct{ Replace map[string]string }
	if err := json.Unmarshal(b, &overlay); err != nil {
		return nil, err
	}
	return overlay.Replace, nil
}

// checkDemo refuses a built demo whose Go code, in the folder components, uses something it may not.
func checkDemo(dir, components string) error {
	overlay, err := demoOverlay(dir)
	if err != nil {
		return err
	}
	checked := 0
	for file, generated := range overlay {
		if filepath.Dir(file) != components {
			continue
		}
		src, err := os.ReadFile(generated)
		if err != nil {
			return err
		}
		if err := checkDemoCode(src); err != nil {
			return err
		}
		checked++
	}
	if checked < 2 { // the component and its demo
		return errors.New("its code wasn't found")
	}
	return nil
}

// checkDemoCode refuses Go code that imports a package or uses a name of lyn that isn't listed above.
func checkDemoCode(src []byte) error {
	file, err := parser.ParseFile(token.NewFileSet(), "", src, parser.ParseComments)
	if err != nil {
		return err
	}
	lynNames := map[string]bool{}
	for _, imp := range file.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		switch {
		case err != nil:
			return err
		case path == lynImport && imp.Name == nil:
			lynNames["lyn"] = true
		case path == lynImport && imp.Name.Name != ".": // (the generated code names lyn, also where the source has a dot)
			lynNames[imp.Name.Name] = true
		case path == lynImport || !slices.Contains(demoPackages, path):
			return fmt.Errorf("a demo may not import %q", path)
		}
	}
	// go:linkname and its like reach past what is imported
	for _, group := range file.Comments {
		for _, c := range group.List {
			if directive, _, _ := strings.Cut(c.Text, " "); strings.HasPrefix(directive, "//go:") {
				return fmt.Errorf("a demo may not have a %s line", directive)
			}
		}
	}
	ast.Inspect(file, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok && err == nil {
			if pkg, ok := sel.X.(*ast.Ident); ok && lynNames[pkg.Name] && !slices.Contains(demoLyn, sel.Sel.Name) {
				err = fmt.Errorf("a demo may not use lyn.%s", sel.Sel.Name)
			}
		}
		return err == nil
	})
	return err
}

// demoLimits is a package of the demo's program. Go initializes packages in the order of their names, so this one
// is ready before the demo's code runs: what that prints doesn't get into the page, and the program ends when it
// takes more memory than a page could need. (The time limit is Studio's.)
var demoLimits = strings.ReplaceAll(`package limits

import (
	"os"
	"runtime"
	"time"
)

// Page is where the page goes.
var Page = os.Stdout

func init() {
	os.Stdout = os.Stderr
	go func() {
		var m runtime.MemStats
		for ; ; time.Sleep(50 * time.Millisecond) {
			if runtime.ReadMemStats(&m); m.Sys-m.HeapReleased > MEMORY<<20 {
				_, _ = os.Stderr.WriteString("it takes more than MEMORY MB of memory\n")
				os.Exit(1)
			}
		}
	}()
}
`, "MEMORY", strconv.Itoa(demoMaxMemory))

const demoMaxMemory = 512 // MB

// macSandbox is the program that puts another one in macOS's own sandbox.
const macSandbox = "/usr/bin/sandbox-exec"

// demoCommand is the command that runs the demo's program bin with the system's own limits, as far as the system
// goos has them: on Unix no file grows (not even a core dump), on macOS also no connection, no other program and no
// file outside its folder. sandbox is macSandbox.
func demoCommand(goos, sandbox, dir, bin string) []string {
	if goos == "windows" {
		return []string{bin}
	}
	limits := "ulimit -f 0; ulimit -c 0"
	if goos == "linux" {
		limits += "; ulimit -v 8000000" // (address space, which Go takes much more of than memory)
	}
	command := []string{"/bin/sh", "-c", limits + `; exec "$@"`, "sh"}
	if goos == "darwin" && fileExists(sandbox) {
		quote := func(path string) string {
			return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(path) + `"`
		}
		command = append(command, sandbox, "-p", `(version 1)
(allow default)
(deny network*)
(deny process-fork)
(deny process-exec*)
(allow process-exec* (literal `+quote(bin)+`))
(deny file-write*)
(allow file-write* (literal "/dev/null"))
(deny file-read-data)
(allow file-read-data (literal "/") (subpath "/System") (subpath "/usr/lib") (subpath "/usr/share") (subpath "/dev")
	(literal "/private/etc/localtime") (subpath "/private/var/db/timezone") (subpath `+quote(dir)+`))
`)
	}
	return append(command, bin)
}
