package runtime_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/src/compiler"
	lynrt "github.com/lynjsx/lyn-go/src/runtime"
)

// Conditions in a component's body, from the compiler to the browser: testdata/reactive_if.txt has the components and
// what they show. They are compiled, built and rendered with the real Go code, for a guest and for an admin; the pages
// then run on the built browser runtime.

const ifHeader = `package demo

import (
	"errors"
	"strings"

	"github.com/lynjsx/lyn-go/lyn"
)

var _, _ = strings.Join, errors.New

type User struct{ Role string }

func secret(k string) string { return strings.Join([]string{"SEC", k, "RET"}, "-") }
`

type ifCase struct {
	Name   string
	Secret bool
	Title  bool
	Clicks []string
	Expect map[string][]string
	source string
}

func ifCases(t *testing.T) []*ifCase {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "reactive_if.txt"))
	if err != nil {
		t.Fatal(err)
	}
	var out []*ifCase
	for _, part := range strings.Split(string(b), "\n=== ")[1:] {
		sections := strings.Split(part, "\n---\n")
		lines := strings.Split(sections[0], "\n")
		head := strings.Fields(lines[0])
		c := &ifCase{Name: head[0], Secret: len(head) > 1, Expect: map[string][]string{}}
		for _, line := range lines[1:] {
			key, rest, _ := strings.Cut(line, ":")
			switch rest = strings.TrimSpace(rest); key {
			case "title":
				c.Title = true
			case "clicks":
				c.Clicks = strings.Fields(rest)
			default:
				c.Expect[key] = strings.Split(rest, " | ")
			}
		}
		admin := ""
		if strings.Contains(sections[1], "admin") {
			admin = "\tadmin := who == \"admin\"\n"
		}
		c.source = fmt.Sprintf("func %s(who string) lyn.Node {\n%s%s\n}\n", ifName(c.Name), admin, sections[1])
		if len(sections) > 2 {
			c.source += "\n" + sections[2]
		}
		out = append(out, c)
	}
	if len(out) < 50 {
		t.Fatalf("only %d cases", len(out))
	}
	return out
}

func ifName(name string) string { return strings.ToUpper(name[:1]) + name[1:] }

// ifRender compiles the components, builds them and returns every page: name/who -> HTML.
func ifRender(t *testing.T, cases []*ifCase) (map[string]string, *compiler.CompiledFile) {
	t.Helper()
	src := ifHeader
	for _, c := range cases {
		src += "\n" + c.source
	}
	cf, err := compiler.CompileSingleFile("demo.lyng", "demo", src)
	if err != nil {
		t.Fatal(err)
	}
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go not installed")
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	var main strings.Builder
	main.WriteString("package main\n\nimport (\n\t\"encoding/json\"\n\t\"os\"\n\t\"strings\"\n\n\t\"github.com/lynjsx/lyn-go/lyn\"\n\t\"iftest/demo\"\n)\n\nfunc main() {\n\tout := map[string]string{}\n")
	main.WriteString("\trender := func(name, who string, f func(rc *lyn.RenderContext, who string) lyn.Node) {\n\t\tpage := &lyn.PageState{}\n\t\trc := lyn.NewRenderContext(context.Background())\n\t\trc.Session.Page = page\n\t\thtml := lyn.Render(f(rc, who))\n\t\tout[name+\"/\"+who] = \"<head><title>\" + page.Title + \"</title>\" + strings.Join(page.Head, \"\") + \"</head>\" + html\n\t}\n")
	for _, c := range cases {
		for _, who := range []string{"guest", "admin"} {
			fmt.Fprintf(&main, "\trender(%q, %q, demo.%s__lyn)\n", c.Name, who, ifName(c.Name))
		}
	}
	main.WriteString("\t_ = json.NewEncoder(os.Stdout).Encode(out)\n}\n")
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "demo"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{
		"go.mod":       "module iftest\n\ngo 1.24\n\nrequire github.com/lynjsx/lyn-go v0.0.0\n\nreplace github.com/lynjsx/lyn-go => " + root + "\n",
		"main.go":      strings.Replace(main.String(), "import (\n", "import (\n\t\"context\"\n", 1),
		"demo/demo.go": cf.GoCode,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command(goBin, "run", ".")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod", "GOWORK=off")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go run: %v\n%.4000s", err, stderr.String())
	}
	pages := map[string]string{}
	if err := json.Unmarshal(out, &pages); err != nil {
		t.Fatal(err)
	}
	return pages, cf
}

func TestReactiveIf(t *testing.T) {
	cases := ifCases(t)
	pages, cf := ifRender(t, cases)

	// The server decides what reads no state: nothing a guest's page has names the secret
	for _, c := range cases {
		if c.Secret && strings.Contains(pages[c.Name+"/guest"], "SEC-") {
			t.Errorf("%s: the guest's page has the secret:\n%s", c.Name, pages[c.Name+"/guest"])
		}
	}

	var names []string
	for name := range cf.ComponentJS {
		names = append(names, name)
	}
	sort.Strings(names)
	js := ""
	for _, name := range names {
		js += cf.ComponentJS[name] + "\n"
	}
	if strings.Contains(js, "SEC-A-RET") {
		t.Error("the secret is in the JavaScript")
	}
	data, _ := json.Marshal(map[string]any{"cases": cases, "pages": pages})
	r2Node(t, map[string]string{"components.js": lynrt.InlinePrelude(js+"__pe.h(") + "\n" + js, "data.json": string(data)}, `
const { install, settle } = require('./fake-dom.js');
const fs = require('fs');
const { cases, pages } = JSON.parse(fs.readFileSync(__dirname + '/data.json', 'utf8'));
const components = fs.readFileSync(__dirname + '/components.js', 'utf8');
const bad = [];
const byId = (id, el = document.body) => {
  if (el.nodeType === 1 && el.getAttribute('id') === id) return el;
  for (const ch of el.childNodes || []) { const found = byId(id, ch); if (found) return found; }
  return null;
};
(async () => {
for (const c of cases) for (const who of Object.keys(c.Expect)) {
  delete global.__lyn; delete global.__pe;
  const [head, html] = pages[c.Name + '/' + who].split('</head>');
  const { errors } = install(html);
  document.title = /<title>(.*)<\/title>/.exec(head)[1];
  for (const k of Object.keys(require.cache)) if (k.endsWith('/lyn.js')) delete require.cache[k];
  require('./lyn.js');
  (0, eval)(components);
  await settle();
  const read = () => (c.Title ? document.title : byId('label') ? byId('label').textContent : '-');
  const got = [read()], want = c.Expect[who];
  for (const id of c.Clicks.slice(0, want.length - 1)) {
    const el = byId(id);
    if (el) el.click();
    await settle();
    got.push(read());
  }
  if (JSON.stringify(got) !== JSON.stringify(want) || errors.length) bad.push(c.Name + ' ' + who + ': ' + JSON.stringify(got) + ' want ' + JSON.stringify(want) + ' ' + errors.map((e) => e.message || e.error && e.error.message || JSON.stringify(e)));
}
if (bad.length) throw new Error('\n' + bad.join('\n'));
})().then(() => console.log('ok'), (e) => { console.log(e && e.message || String(e)); process.exit(1); });
`)
}
