package runtime_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/src/compiler"
	lynrt "github.com/lynjsx/lyn-go/src/runtime"
)

// Each input in a block (IN: keep) and in a condition inside another block (copy).
const typedFields = `
	<input id="IN-text" value={text} onInput={(e) => text = e.target.value} />
	<input id="IN-search" type="search" value={text} />
	<input id="IN-email" type="email" value={mail} />
	<input id="IN-number" type="number" value={num} onInput={(e) => num = lyn.Int(e.target.value)} />
	<input id="IN-range" type="range" value={num} />
	<input id="IN-date" type="date" value={day} />
	<input id="IN-null" value={none} />
	<input id="IN-false" value={no} />
	<input id="IN-zero" value={zero} />
	<input id="IN-true" value={yes} />
	<input id="IN-free" type="range" />
	<input id="IN-hidden" type="hidden" value={text} />
	<input id="IN-file" type="file" />
	<input id="IN-on" type="checkbox" value={text} checked={yes} onChange={(e) => yes = e.target.checked} />
	<input id="IN-off" type="checkbox" value={none} checked={no} />
	<input id="IN-left" type="checkbox" checked={yes} />
	<input id="IN-alone" type="radio" value={none} checked={yes} />
	<input id="IN-a" type="radio" name="IN" value="a" checked={pick == "a"} />
	<input id="IN-b" type="radio" name="IN" value="b" checked={pick == "b"} />
	<input id="IN-c" type="radio" name="IN" value="c" checked={pick == "c"} />
	<textarea id="IN-area" value={area}></textarea>
	<textarea id="IN-broken" value={broken}></textarea>`

const typedPage = `package pages

import "github.com/lynjsx/lyn-go/lyn"

func Index() lyn.Node {
	n := lyn.State(0)
	open := lyn.State(true)
	text := lyn.State("saved")
	mail := lyn.State("saved@example.com")
	num := lyn.State(5)
	day := lyn.State("2026-01-02")
	none := lyn.State(any(nil))
	no := lyn.State(false)
	zero := lyn.State(0)
	yes := lyn.State(true)
	pick := lyn.State("a")
	area := lyn.State("a <b> & c")
	broken := lyn.State("\nsecond")
	rows := lyn.State([]int{1, 2, 3})
	return <form>
		<p id="n">{n}</p>
		<div>{open && <section>{n}KEEP<input id="both-keep" type="radio" name="both" checked={pick == "b"} /></section>}</div>
		<div>{open && <section><b>x</b><i>{n}</i>{n >= 0 && <u>COPY<input id="both-copy" type="radio" name="both" checked={pick == "a"} /></u>}</section>}</div>
		<ul>{lyn.Map(rows, func(r int) lyn.Node { return <li key={r}><b>{n}</b><u><input id={"row-" + lyn.Str(r)} type="radio" name="row" checked={r == zero+1} /></u></li> })}</ul>
	</form>
}
`

const typedMain = `package main

import (
	"fmt"
	"net/http/httptest"

	"github.com/lynjsx/lyn-go/lyn"
	_ "typed/ui/pages"
)

func main() {
	w := httptest.NewRecorder()
	app := lyn.NewApp()
	app.SPA = false
	app.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	fmt.Print(w.Body.String())
}
`

// What a visitor typed or chose in a served page before its scripts ran, in inputs and textareas inside a block,
// stays when the server wrote them for the state's value. The page is compiled, built and served by an App;
// typed-before.js runs it in the tests' small DOM, and in jsdom where LYN_JSDOM names the folder it is in.
func TestTypedBeforeTheStart(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the go toolchain")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for name, text := range map[string]string{
		"go.mod":              "module typed\n\ngo 1.24\n\nrequire github.com/lynjsx/lyn-go v0.0.0\n\nreplace github.com/lynjsx/lyn-go => " + filepath.ToSlash(repo) + "\n",
		"lyn.json":            `{"sources":{"ui":""},"pages":"ui/pages"}`,
		"ui/pages/index.lyng": strings.NewReplacer("KEEP", strings.ReplaceAll(typedFields, "IN-", "keep-"), "COPY", strings.ReplaceAll(typedFields, "IN-", "copy-")).Replace(typedPage),
		"main.go":             typedMain,
	} {
		text = strings.Replace(strings.Replace(text, `name="IN"`, `name="keep"`, 3), `name="IN"`, `name="copy"`, 3)
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	res, err := compiler.CompileProject(dir, true)
	if err != nil || len(res.Errors) > 0 {
		t.Fatalf("compile: %v %v", err, res.Errors)
	}
	run := exec.Command("go", "run", "-overlay="+filepath.Join(dir, ".lyn-cache", "overlay.json"), ".")
	run.Dir = dir
	run.Env = append(os.Environ(), "GOFLAGS=-mod=mod", "GOWORK=off", "PWD="+dir)
	out, err := run.Output()
	if err != nil {
		t.Fatalf("%v\n%s", err, err.(*exec.ExitError).Stderr)
	}
	page := string(out)
	for _, want := range []string{`<input id="keep-text" data-pe-e="`, "a &lt;b&gt; &amp; c</textarea>", `id="keep-broken">` + "\n\nsecond</textarea>", ` value="true"`} {
		if !strings.Contains(page, want) && !strings.Contains(page, strings.Replace(want, ` data-pe-e="`, ` value="saved"`, 1)) {
			t.Errorf("the server didn't write %q", want)
		}
	}
	// The runtime's scripts are in the page instead of their addresses
	page = regexp.MustCompile(`<script data-lyn-[a-z]+[^>]* src="([^"]*)"></script>`).ReplaceAllStringFunc(page, func(tag string) string {
		src := strings.ReplaceAll(regexp.MustCompile(`src="([^"]*)"`).FindStringSubmatch(tag)[1], "&amp;", "&")
		part := "lyn"
		if m := regexp.MustCompile(`part=(\w+)`).FindStringSubmatch(src); m != nil {
			part = m[1]
		}
		code, _ := lynrt.Part(part)
		return "<script>" + strings.ReplaceAll(code, "</script", `<\/script`) + "</script>"
	})
	file := filepath.Join(dir, "page.html")
	if err := os.WriteFile(file, []byte(page), 0o644); err != nil {
		t.Fatal(err)
	}
	doms := []string{"fake"}
	if os.Getenv("LYN_JSDOM") != "" {
		doms = append(doms, "jsdom")
	}
	for _, dom := range doms {
		for _, name := range []string{"inputs", "untouched", "typed", "reported", "chosen", "anotherState", "anotherChoice", "chosenFile"} {
			cmd := exec.Command(node, filepath.Join("testdata", "typed-before.js"), file, name, dom)
			cmd.Env = append(os.Environ(), "NODE_PATH="+os.Getenv("LYN_JSDOM"))
			if out, err := cmd.CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != name+": ok" {
				t.Errorf("%s in %s: %v\n%.1500s", name, dom, err, out)
			}
		}
	}
}
