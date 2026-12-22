package dev

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

// What the code of a remote demo may use. Go only lets a program do what the packages it imports can do, so the
// code is held to a list of packages that compute and nothing else, before it runs for the first time (building
// Go runs none of it): there is no way in it to a file, a connection, another program or native code. The system holds
// the process as well: on macOS its sandbox (demoCommand), on Linux a filter of the calls that the kernel answers
// (internal/limits). Where neither is there, a demo isn't run (demoSandbox).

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

// The files of the demo's package limits, which holds it before its code runs.
//
//go:embed internal/limits/*.go
var demoLimits embed.FS

// addDemoLimits puts that package into the demo's app. The package of the demo's code imports it, so Go initializes it
// first; what the page needs from the disk (lyn.json) is read before Lock.
func addDemoLimits(files map[string]string) error {
	entries, err := demoLimits.ReadDir("internal/limits")
	if err != nil {
		return err
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), "_test.go") {
			b, err := demoLimits.ReadFile("internal/limits/" + e.Name())
			if err != nil {
				return err
			}
			files["limits/"+e.Name()] = string(b)
		}
	}
	files["limits/app.go"] = `package limits

import (
	"time"

	"github.com/lynjsx/lyn-go/lyn"
)

// App shows the demo.
var App *lyn.App

func init() {
	Begin()
	App = lyn.FromConfig("lyn.json")
	_, _ = time.Now().Zone() // (reads the time zone's file)
	Lock()
}
`
	files["ui/components/limits.go"] = "package components\n\nimport _ \"lynstudiodemo/limits\"\n"
	return nil
}

// demoSandbox says why a demo can't be kept from files and connections by the system: then it isn't run. The list of
// packages (checkDemo) is Lyn's own reading of the code, and one layer isn't enough for somebody else's.
func demoSandbox(goos, goarch, sandbox string) error {
	switch {
	case goos == "darwin" && fileExists(sandbox), goos == "linux" && (goarch == "amd64" || goarch == "arm64"):
		return nil
	case goos == "darwin":
		return errors.New("a demo isn't run without " + sandbox + ", which keeps it from files and connections. Read its code below, or install the component")
	}
	return fmt.Errorf("a demo isn't run on %s (%s): Lyn knows no way there to keep it from files and connections. Read its code below, or install the component", goos, goarch)
}

// Variables for tests.
var (
	// macSandbox is the program that puts another one in macOS's own sandbox.
	macSandbox = "/usr/bin/sandbox-exec"
	demoOS     = runtime.GOOS
)

// demoCommand is the command that runs the demo's program bin with the limits of the system goos: no file grows (not even
// a core dump), on macOS also no connection, no other program and no file outside its folder. (On Linux the program
// itself gives these up: internal/limits.) sandbox is macSandbox.
func demoCommand(goos, sandbox, dir, bin string) []string {
	limits := "ulimit -f 0; ulimit -c 0"
	if goos == "linux" {
		limits += "; ulimit -v 8000000" // (address space, which Go takes much more of than memory)
	}
	command := []string{"/bin/sh", "-c", limits + `; exec "$@"`, "sh"}
	if goos == "darwin" {
		quote := func(path string) string {
			return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(path) + `"`
		}
		command = append(command, sandbox, "-p", `(version 1)
(allow default)
(deny network*)
(deny process-fork)
(deny signal)
(allow signal (target self))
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
