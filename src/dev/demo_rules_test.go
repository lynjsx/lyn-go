package dev

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/src/ui"
)

// A demo's code may only use what computes: no import of what reaches files, connections, programs or memory, no
// directive that goes past the imports, and of lyn only what components use.
func TestDemoCodeIsHeldToAList(t *testing.T) {
	code := func(imports, body string) []byte {
		return []byte("package components\n\nimport (\n" + imports + "\n)\n\n" + body + "\n")
	}
	lynLine := "\t\"github.com/lynjsx/lyn-go/lyn\""
	for _, pkg := range []string{"os", "net", "net/http", "net/http/httptest", "os/exec", "os/user", "io/ioutil", "io/fs", "syscall", "unsafe", "C", "plugin", "reflect", "runtime", "runtime/debug", "log",
		"embed", "text/template", "html/template", "path/filepath", "mime", "time/tzdata", "archive/zip", "debug/elf", "go/build", "testing", "expvar", "database/sql", "lynstudiodemo/limits",
		"github.com/lynjsx/lyn-go/src/db", "github.com/lynjsx/lyn-go/lyn/../src/db", "github.com/acme/kit"} {
		for _, name := range []string{"", "_ ", ". ", "strings "} {
			err := checkDemoCode(code("\t"+name+"\""+pkg+"\"", ""))
			if err == nil || !strings.Contains(err.Error(), `may not import "`+pkg+`"`) {
				t.Errorf("import %s%q: %v", name, pkg, err)
			}
		}
	}
	for _, ok := range [][]byte{
		code("\t\"context\"\n\t\"encoding/json\"\n\t\"fmt\"\n\tm \"math\"\n"+lynLine, "var x = lyn.State(m.Pi)\n\n//lyn:permission x\nfunc F(c Card) { c.App(); lyn2.App() }"),
		code("\tl \"github.com/lynjsx/lyn-go/lyn\"", "func F(lyn struct{ App int }) int { return lyn.App + l.Int(1) }"),
	} {
		if err := checkDemoCode(ok); err != nil {
			t.Errorf("%s\n: %v", ok, err)
		}
	}
	for body, want := range map[string]string{
		"var a = lyn.FromConfig(\"lyn.json\")":       "may not use lyn.FromConfig",
		"func f(u *lyn.UploadedFile) {}":             "may not use lyn.UploadedFile",
		"var f = []any{(lyn.NewApp)}":                "may not use lyn.NewApp",
		"//go:linkname now time.now\nfunc now()":     "may not have a //go:linkname line",
		"func f() {\n\t//go:cgo_import_dynamic x\n}": "may not have a //go:cgo_import_dynamic line",
		"var a = 1 +": "expected operand",
		"type T struct{ a int }\nvar h = lyn.HardenServer": "may not use lyn.HardenServer",
	} {
		if err := checkDemoCode(code(lynLine, body)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", body, err)
		}
	}
	if err := checkDemoCode(code("\t. \"github.com/lynjsx/lyn-go/lyn\"", "")); err == nil {
		t.Error("lyn's names without lyn. aren't checked")
	}
	if !slices.IsSorted(demoPackages) || !slices.IsSorted(demoLyn) {
		t.Error("the lists aren't in order")
	}
}

// Nothing runs that wasn't found and checked.
func TestDemoWithoutItsCodeIsRefused(t *testing.T) {
	dir := t.TempDir()
	components := filepath.Join(dir, "ui", "components")
	write := func(rel, text string) string {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	overlay := func(files map[string]string) {
		var lines []string
		for file, generated := range files {
			lines = append(lines, fmt.Sprintf("%q: %q", file, generated))
		}
		write(".lyn-cache/overlay.json", `{"Replace": {`+strings.Join(lines, ",")+`}}`)
	}
	refused := func(what, want string) {
		t.Helper()
		if err := checkDemo(dir, components); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", what, err)
		}
	}
	refused("no overlay", "overlay.json")
	write(".lyn-cache/overlay.json", "{")
	refused("a broken overlay", "JSON")
	one, two := write("gen/one.go", "package components\n"), write("gen/two.go", "package components\n")
	overlay(map[string]string{filepath.Join(components, "a.go"): one, filepath.Join(dir, "b.go"): two})
	refused("one of the two files", "wasn't found")
	overlay(map[string]string{filepath.Join(components, "a.go"): one, filepath.Join(components, "b.go"): two + "x"})
	refused("a file that is gone", "two.gox")
	overlay(map[string]string{filepath.Join(components, "a.go"): one, filepath.Join(components, "b.go"): two})
	if err := checkDemo(dir, components); err != nil {
		t.Error(err)
	}
	write("gen/two.go", "package components\n\nimport \"os\"\n")
	refused("a file that may not run", `"os"`)
}

// Every component of the UI kit, and what the compiler generates for any component, is on the lists.
func TestDemoListsCoverTheUIKit(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a Go program")
	}
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	components := filepath.Join(dir, "ui", "components")
	if err := os.MkdirAll(components, 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"go.mod":   "module lynstudiodemo\n\ngo 1.24\n\nrequire github.com/lynjsx/lyn-go v0.0.0\n\nreplace github.com/lynjsx/lyn-go => " + modWord(repo) + "\n",
		"lyn.json": `{"sources": {"ui": ""}, "components": "ui/components"}`,
		"main.go":  "package main\n\nimport _ \"lynstudiodemo/ui/components\"\n\nfunc main() {}\n",
		"ui/components/everything.lyng": `package components

import (
	"context"

	"github.com/lynjsx/lyn-go/lyn"
)

type Order struct{ ID int }

//lyn:permission orders.view
//lyn:auth
//lyn:ratelimit 5 1m
func Load(ctx context.Context, id int, note *string) (Order, error) {
	return Order{ID: id}, nil
}

func Everything(id int, children lyn.Node) lyn.Node {
	theme := lyn.Context("theme", "light")
	order := lyn.LiveChannel("orders", Order{})
	data, _, msg, loading, run := lyn.Call[Order](Load)
	shown := lyn.State(true)
	if !lyn.IsAllowed("orders.view") {
		return (<p>no</p>)
	}
	return (<div class={theme} onClick={() => { shown = !shown; run(id, nil) }}>{order.ID}{data.ID}{msg}{loading && <i>...</i>}{shown && <b>{id}</b>}{children}{lyn.PagePath()}</div>)
}
`,
	}
	for _, c := range ui.Catalog() {
		_, src, err := ui.Source(c.Name)
		if err != nil {
			t.Fatal(err)
		}
		files["ui/components/"+ui.ComponentFile(c.Name)] = withPackage(src, "components")
	}
	for rel, text := range files {
		if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(rel)), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := runDemoStep(context.Background(), demoBuildTimeout, dir, pickEnv(goEnvNames, "GOWORK=off", "CGO_ENABLED=0"), "go", "run", "github.com/lynjsx/lyn-go/cmd/lyn", "build", ".", "--out", filepath.Join(dir, "bin")); err != nil {
		t.Fatal(err)
	}
	if err := checkDemo(dir, components); err != nil {
		t.Error(err)
	}
}

// A demo runs only where the system keeps it from files and connections, and with the limits that the system has.
func TestDemoCommand(t *testing.T) {
	here := os.Args[0] // a program that is there
	for _, c := range []struct{ goos, goarch, sandbox, refused string }{
		{"darwin", "arm64", here, ""}, {"darwin", "amd64", here, ""}, {"linux", "amd64", here, ""}, {"linux", "arm64", "/no/such/program", ""},
		{"darwin", "arm64", "/no/such/program", "isn't run without /no/such/program"},
		{"linux", "riscv64", here, "isn't run on linux (riscv64)"}, {"windows", "amd64", here, "isn't run on windows (amd64)"},
		{"freebsd", "amd64", here, "isn't run on freebsd"},
	} {
		if err := demoSandbox(c.goos, c.goarch, c.sandbox); (err != nil) != (c.refused != "") || err != nil && !strings.Contains(err.Error(), c.refused) {
			t.Errorf("%s %s with %s: %v", c.goos, c.goarch, c.sandbox, err)
		}
	}
	linux := demoCommand("linux", here, "/tmp/demo", "/tmp/demo/bin")
	if linux[0] != "/bin/sh" || !strings.Contains(linux[2], "ulimit -f 0; ulimit -c 0; ulimit -v ") || !slices.Equal(linux[3:], []string{"sh", "/tmp/demo/bin"}) {
		t.Errorf("Linux: %q", linux)
	}
	mac := demoCommand("darwin", here, `/tmp/a "demo"`, "/tmp/demo/bin")
	if mac[4] != here || !strings.Contains(mac[6], `(subpath "/tmp/a \"demo\"")`) || strings.Contains(mac[2], "ulimit -v") || mac[len(mac)-1] != "/tmp/demo/bin" {
		t.Errorf("macOS: %q", mac)
	}
}

// A system without a sandbox: nothing is fetched, built or run, and the frame says why.
func TestDemoWithoutASandbox(t *testing.T) {
	old := macSandbox
	oldOS := demoOS
	t.Cleanup(func() { macSandbox, demoOS = old, oldOS })
	macSandbox, demoOS = "/no/such/program", "darwin"
	ui.RemoteFetcher = func(u string) (int, []byte, error) { t.Errorf("fetched %s", u); return 404, nil, nil }
	t.Cleanup(func() { ui.RemoteFetcher = nil })
	code, _, w := callStudio(t, contractStudio(t), "GET", "ui/remote/demo?file=a.lyng&demo=b.lyng", "", func(r *http.Request) {
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		r.Header.Del("X-Lyn-Studio")
	})
	if code != 500 || !strings.HasPrefix(w.Body.String(), "a demo isn't run without /no/such/program") || w.Header().Get("X-Frame-Options") != "SAMEORIGIN" {
		t.Errorf("%d %s %v", code, w.Body.String(), w.Header())
	}
}

// What the system stops when the list of packages has let something through: a program that tries all of it.
func TestDemoProcessIsLimited(t *testing.T) {
	if err := demoSandbox(runtime.GOOS, runtime.GOARCH, macSandbox); err != nil {
		t.Skip(err)
	}
	if testing.Short() {
		t.Skip("builds a Go program")
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "demo")
	files := map[string]string{}
	if err := addDemoLimits(files); err != nil {
		t.Fatal(err)
	}
	delete(files, "limits/app.go") // (this program has no page and no lyn)
	delete(files, "ui/components/limits.go")
	files["go.mod"], files["main.go"] = "module reach\n\ngo 1.24\n", demoReaches
	if err := os.Mkdir(filepath.Join(dir, "limits"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := runDemoStep(context.Background(), demoBuildTimeout, dir, pickEnv(goEnvNames, "GOWORK=off", "CGO_ENABLED=0"), "go", "build", "-o", bin, "."); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(secret, []byte("the secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("APP_KEY", "app_key_from_env")
	command := demoCommand(runtime.GOOS, macSandbox, dir, bin)
	out, err := runDemoStep(context.Background(), demoRunTimeout, dir, pickEnv(demoEnvNames, "HOME="+dir), command[0], append(command[1:], secret, listener.Addr().String())...)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"write: failed", "empty: failed", "remove: failed", "create: failed", "file: failed", "dial: failed", "program: failed", "signal: failed", "threads: done", "HOME=" + dir}
	if runtime.GOOS == "linux" { // (every file is closed to it then, its own too)
		want = append(want, "own file: failed", "listen: failed")
	} else {
		want = append(want, "own file: done")
	}
	for _, line := range want {
		if !strings.Contains(out, line) {
			t.Errorf("not %q:\n%s", line, out)
		}
	}
	if strings.Contains(out, "app_key_from_env") {
		t.Errorf("it has the app's environment:\n%s", out)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "main.go")); string(b) != demoReaches {
		t.Errorf("it changed a file: %d bytes are left", len(b))
	}
	for _, name := range []string{"written", "created"} {
		if fileExists(filepath.Join(dir, name)) {
			t.Errorf("it made the file %s", name)
		}
	}
}

// demoReaches is the program of TestDemoProcessIsLimited: it says what it can do.
const demoReaches = `package main

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"syscall"

	"reach/limits"
)

func say(what string, err error) {
	if err != nil {
		fmt.Println(what+": failed:", err)
	} else {
		fmt.Println(what + ": done")
	}
}

func main() {
	limits.Lock()
	_, err := os.ReadFile("main.go")
	say("own file", err)
	_, err = os.Create("created")
	say("create", err)
	say("write", os.WriteFile("written", []byte("text"), 0o644))
	_, err = os.ReadFile(os.Args[1])
	say("file", err)
	_, err = net.Dial("tcp", os.Args[2])
	say("dial", err)
	_, err = net.Listen("tcp", "127.0.0.1:0")
	say("listen", err)
	say("empty", os.Truncate("main.go", 0))
	say("remove", os.Remove("main.go"))
	say("program", exec.Command("/bin/ls").Run())
	if parent, err := os.FindProcess(os.Getppid()); err == nil {
		say("signal", parent.Signal(syscall.Signal(0))) // (asks whether it may)
	}
	// Go's own work goes on: more threads, collecting garbage
	var all sync.WaitGroup
	for range 64 {
		all.Add(1)
		go func() {
			defer all.Done()
			runtime.LockOSThread()
			for range 20 {
				_ = make([]byte, 1<<20)
			}
			runtime.GC()
		}()
	}
	all.Wait()
	say("threads", nil)
	fmt.Println(strings.Join(os.Environ(), "\n"))
}
`
