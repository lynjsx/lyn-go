package runtime_test

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/compiler"
	lynrt "github.com/lynjsx/lyn-go/src/runtime"
)

// Round 2 of the hardening, the part in the browser runtime: what HTML shown with html={...} can reach, and
// what navigation swaps in and runs. The markup is rendered by lyn.Element as the compiled Go code does, the
// browser code is compiled from r2Source, and both run on the built runtime (dist/) in node.

const r2Source = `package demo

import "github.com/lynjsx/lyn-go/lyn"

type Row struct {
	ID   int    ` + "`json:\"id\"`" + `
	Body string ` + "`json:\"body\"`" + `
}

func Counter(bio string) lyn.Node {
	n := lyn.State(0)
	return <div><section class="bio" html={bio}></section><button class="inc" onClick={() => n++}>{n}</button></div>
}

func Draft() lyn.Node {
	n := lyn.State(0)
	draft := lyn.State("")
	return <div><button class="inc" onClick={() => n++}>{n}</button><section class="bio" html={draft}></section></div>
}

func Notes(rows []Row) lyn.Node {
	list := lyn.State(rows)
	log := lyn.State("")
	return <div>
		<ul>{lyn.Map(list, func(r Row) lyn.Node { return <li key={r.ID}><div class="body" html={r.Body}></div><button onClick={() => log = log + "deleted " + lyn.Str(r.ID)}>Delete</button></li> })}</ul>
		<p class="log">{log}</p>
	</div>
}
`

type r2Row struct {
	ID   int    `json:"id"`
	Body string `json:"body"`
}

func r2Counter(rc *lyn.RenderContext, bio string) lyn.Node {
	rc = rc.BeginIsland("demo.Counter")
	n := lyn.RenderState(rc, "n", 0)
	return rc.FinishIsland(lyn.Element("div", nil,
		lyn.Element("section", []lyn.Attr{{Name: "class", Value: "bio"}, {Name: "html", Value: bio}}),
		lyn.Element("button", []lyn.Attr{{Name: "data-pe-e", Value: "0"}, {Name: "class", Value: "inc"}}, rc.ReactiveText(0, n))))
}

func r2Draft(rc *lyn.RenderContext) lyn.Node {
	rc = rc.BeginIsland("demo.Draft")
	n := lyn.RenderState(rc, "n", 0)
	draft := lyn.RenderState(rc, "draft", "")
	return rc.FinishIsland(lyn.Element("div", nil,
		lyn.Element("button", []lyn.Attr{{Name: "data-pe-e", Value: "0"}, {Name: "class", Value: "inc"}}, rc.ReactiveText(0, n)),
		lyn.Element("section", []lyn.Attr{{Name: "data-pe-e", Value: "1"}, {Name: "class", Value: "bio"}, {Name: "html", Value: draft}})))
}

func r2Notes(rc *lyn.RenderContext, rows []r2Row) lyn.Node {
	rc = rc.BeginIsland("demo.Notes")
	list := lyn.RenderState(rc, "list", rows)
	log := lyn.RenderState(rc, "log", "")
	return rc.FinishIsland(lyn.Element("div", nil,
		lyn.Element("ul", nil, rc.ReactiveBlock(0, lyn.Map(list, func(r r2Row) lyn.Node {
			return lyn.Element("li", nil, lyn.Element("div", []lyn.Attr{{Name: "class", Value: "body"}, {Name: "html", Value: r.Body}}), lyn.Element("button", nil, lyn.RawHTML("Delete")))
		}))),
		lyn.Element("p", []lyn.Attr{{Name: "class", Value: "log"}}, rc.ReactiveText(0, log))))
}

// r2Native gives the fake DOM a browser's own Element.prototype.closest and Node.prototype.parentElement, which
// a form control's name doesn't get in the way of. real says where a form sits whose parentNode was replaced.
const r2Native = `
const real = new Map();
const up = (el) => { const p = real.has(el) ? real.get(el) : el.parentNode; return p && p.nodeType === 1 ? p : null; };
Object.defineProperty(Node.prototype, 'parentElement', { configurable: true, get() { return up(this); } });
global.Element = class Element {
  closest(selector) {
    for (let el = this; el; el = up(el)) if (el.matches(selector)) return el;
    return null;
  }
};
`

func r2Compile(t *testing.T) string {
	t.Helper()
	cf, err := compiler.CompileSingleFile("demo.lyng", "demo", r2Source)
	if err != nil {
		t.Fatal(err)
	}
	var js strings.Builder
	for _, code := range cf.ComponentJS {
		js.WriteString(code + "\n")
	}
	return js.String()
}

// r2Node runs a script in node with the fake DOM and the runtime's files next to it. A walk round in circles
// shows as a timeout.
func r2Node(t *testing.T, files map[string]string, script string) {
	t.Helper()
	nodeBin, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	dir := t.TempDir()
	for _, f := range []string{"fake-dom.js", "fake-browser.js"} {
		b, err := os.ReadFile(filepath.Join("testdata", f))
		if err != nil {
			t.Fatal(err)
		}
		files[f] = string(b)
	}
	for _, part := range []string{"lyn", "nav"} {
		files[part+".js"], _ = lynrt.Part(part)
	}
	files["scenario.js"] = "const assert = require('assert');\nconsole.error = () => {};\n" + script
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, nodeBin, filepath.Join(dir, "scenario.js")).CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "ok" {
		t.Fatalf("node: %v (%v)\n%.3000s", err, ctx.Err(), out)
	}
}

// r2Island hydrates html with the compiled components and runs scenario; before runs first, on the bare page.
func r2Island(t *testing.T, html, before, scenario string) {
	t.Helper()
	js := r2Compile(t)
	page, _ := json.Marshal(html)
	r2Node(t, map[string]string{"components.js": lynrt.InlinePrelude(js+"__pe.h(") + "\n" + js}, `
const { install, settle } = require('./fake-dom.js');
const { $, $$, body, errors } = install(`+string(page)+`);
`+before+`
require('./lyn.js');
(0, eval)(require('fs').readFileSync(__dirname + '/components.js', 'utf8'));
const S = $$('[data-pe-comp]').map((el) => el.__peState).find(Boolean);
(async () => {
`+scenario+`
})().then(() => console.log('ok'), (e) => { console.log(e && e.stack || String(e)); process.exit(1); });
`)
}

func r2Render(n func(*lyn.RenderContext) lyn.Node) string {
	return lyn.Render(n(lyn.NewRenderContext(context.Background())))
}

// Every marker the runtime looks for, as a sanitizer that keeps data-* attributes would let it through.
const r2Planted = `<i data-pe-e="0" class="planted">x</i><em><!--pe:t:0-->mine<!--/pe:t:0--></em>` +
	`<div data-pe-own="pe-1"><u data-pe-e="0" class="planted">x</u></div>` +
	`<div data-pe-id="pe-9" data-pe-comp="demo.Counter" class="evil"><s data-pe-e="0" class="planted">x</s></div>`

const r2CheckPlanted = `
for (const el of $$('[class="planted"]')) el.click();
await settle();
assert.strictEqual($$('[class="planted"]').length, 3);
assert.strictEqual(S.n, 0, 'a click in the HTML ran the component\'s handler');
assert.strictEqual($('em').textContent, 'mine', 'a comment in the HTML was taken for a text binding');
assert.ok(!$('[class="evil"]').__peHydrated, 'a component was hydrated inside the HTML');
$('[class="inc"]').click();
await settle();
assert.strictEqual($('[class="inc"]').textContent, '1', 'the real button works');
assert.strictEqual($('em').textContent, 'mine');
assert.strictEqual(errors.length, 0);
`

// H-48: markers in HTML the server rendered with html={...} must not reach the component around it.
func TestH48HTMLContentCannotUseIslandMarkers(t *testing.T) {
	html := r2Render(func(rc *lyn.RenderContext) lyn.Node { return r2Counter(rc, r2Planted) })
	r2Island(t, html, "", r2CheckPlanted)
	r2Island(t, html, r2Native, r2CheckPlanted)
}

// H-48: the same for a handler passed to a child component, which data-pe-h marks with the component's id.
func TestH48HTMLContentCannotUseForwardedHandlers(t *testing.T) {
	html := `<div data-pe-id="pe-1" data-pe-comp="T"><button data-pe-h="pe-1:0:click">x</button>` +
		lyn.Render(lyn.Element("p", []lyn.Attr{{Name: "html", Value: `<i data-pe-h="pe-1:0:click">x</i>`}})) + `</div>`
	r2Island(t, html, "", `
let ran = 0;
window.__lyn.register('T', { handlers: { 0: () => { ran++; } } });
$('i').click();
assert.strictEqual(ran, 0, 'a click in the HTML ran the handler');
$('button').click();
assert.strictEqual(ran, 1);
`)
}

// H-48: the same for HTML the browser puts in later.
func TestH48HTMLSetInTheBrowserCannotUseIslandMarkers(t *testing.T) {
	planted, _ := json.Marshal(r2Planted)
	r2Island(t, r2Render(r2Draft), "", `
S.draft = `+string(planted)+`;
await settle();
window.__lyn.hydrateAll();
`+r2CheckPlanted)
}

// H-48: and for rows of a list, which the browser takes over from the server or makes itself.
func TestH48HTMLInListsCannotUseIslandMarkers(t *testing.T) {
	evil := `<div data-pe-id="pe-9" data-pe-comp="demo.Counter" class="evil"><s data-pe-e="0">x</s></div>`
	html := r2Render(func(rc *lyn.RenderContext) lyn.Node { return r2Notes(rc, []r2Row{{1, evil}, {2, "two"}}) })
	r2Island(t, html, "", `
window.__lyn.hydrateAll();
assert.ok(!$('[class="evil"]').__peHydrated, 'in a row from the server');
S.list = [{ id: 3, body: `+"`"+evil+"`"+` }];
await settle();
assert.ok(!$('[class="evil"]').__peHydrated, 'in a row the browser made');
$('button').click();
await settle();
assert.strictEqual($('[class="log"]').textContent, 'deleted 3');
assert.strictEqual(errors.length, 0);
// An element that stops showing html={...} is the component's own again
const host = document.createElement('main');
host.innerHTML = '<!--a--><!--b-->';
body.appendChild(host);
let blocks;
window.__lyn.extend('probe', ({ modules }) => { blocks = modules.blocks; return {}; });
const slots = new Map([['0', { start: host.childNodes[0], end: host.childNodes[1] }]]);
let html = '<b>x</b>';
const def = { 0: () => html === null ? __pe.h('div', {}, __pe.h('p', { 'data-pe-id': 'pe-7', 'data-pe-comp': 'demo.Counter' })) : __pe.h('div', { html }) };
blocks.update(def, slots, {}, {}, 'T', {});
html = null;
blocks.update(def, slots, {}, {}, 'T', {});
window.__lyn.hydrateAll();
assert.ok($('p[data-pe-id="pe-7"]').__peHydrated, 'a component shown after the HTML hydrates');
`)
}

// H-48: a <form> answers form.closest with its control of that name. In html={...} content that stopped every
// island of the page.
func TestH48FormControlNamesDoNotStopIslands(t *testing.T) {
	html := r2Render(func(rc *lyn.RenderContext) lyn.Node {
		return r2Counter(rc, `<form data-pe-id="x" data-pe-comp="y"><input name="getAttribute"><i data-pe-e="9"></i><!--c--></form><form data-pe-e="8"><input name="closest"></form>`)
	})
	r2Island(t, html, `
for (const form of $$('form')) for (const input of form.querySelectorAll('input')) form[input.getAttribute('name')] = input;
const holder = document.createElement('div');
holder.setAttribute('data-pe-html', '');
body.insertBefore(holder, body.childNodes[0]);
holder.appendChild($$('form')[0]);
`+r2Native, `
$('[class="inc"]').click();
await settle();
assert.strictEqual($('[class="inc"]').textContent, '1', 'the island around it hydrated');
assert.strictEqual(errors.length, 0);
`)
}

// H-48: rows made from a template share one listener, which data-pe-re steers. The Go compiler doesn't make
// such templates today, but the runtime it ships has them.
func TestH48HTMLContentCannotSteerRowHandlers(t *testing.T) {
	r2Island(t, "<ul><!--a--><!--b--></ul>", r2Native, `
const ran = [];
let blocks;
window.__lyn.extend('probe', ({ modules }) => { blocks = modules.blocks; return {}; });
const src = JSON.stringify({ tree: ['li', {}, ['div', {}], ['button', {}]], parts: [[[0], 0, 'html']], events: [[[1], 'click']] });
const ul = $('ul');
const slots = new Map([['0', { start: ul.childNodes[0], end: ul.childNodes[1] }]]);
const note = '<b>note</b><form><input name="parentElement"></form><div data-pe-html=""><u>nested</u></div>';
`+"window.__row = (body) => __pe.l(src, [{ id: 3, body }], (r) => r.id, (r, vals, at) => { vals[at] = r.body; }, [(s, p, e, r) => ran.push(r.id)]);"+`
blocks.update({ 0: () => window.__row(note) }, slots, {}, {}, 'T', {});
const button = $('button');
const steer = button.getAttribute('data-pe-re');
assert.ok(/^click:/.test(steer), 'rows share one listener');
for (const el of [$('b'), $('u'), $('u').parentNode]) el.setAttribute('data-pe-re', steer);
$('b').click();
$('u').click();
assert.deepStrictEqual(ran, [], 'a click in the note ran a handler of the row');
button.click();
assert.deepStrictEqual(ran, [3]);
// <form><input name="parentNode">: a walk up by that property never ends
const form = $('form');
real.set(form, form.parentNode);
const input = form.querySelector('input');
form.parentNode = input;
for (const fn of ul.listeners.get('click')) fn({ type: 'click', target: input, currentTarget: ul });
assert.deepStrictEqual(ran, [3]);
`)
}

// An element with id="__lynZ" is window.__lynZ until the runtime assigns it.
func TestClobberedZIndexState(t *testing.T) {
	r2Node(t, map[string]string{"go.js": lynrt.GoFunctionsFor("__pe.go.zIndex('modal')")}, `
global.document = { readyState: 'loading', addEventListener() {}, querySelectorAll: () => [] };
global.window = global;
global.__lynZ = new (class HTMLElement {})();
require('./lyn.js');
(0, eval)(require('fs').readFileSync(__dirname + '/go.js', 'utf8'));
assert.strictEqual(typeof __pe.go.zIndex('modal'), 'number');
assert.strictEqual(Object.getPrototypeOf(__lynZ), Object.prototype);
const kept = __lynZ;
__pe.go.zIndex('modal');
assert.strictEqual(__lynZ, kept, 'a real store is kept');
console.log('ok');
`)
}

// Navigation swaps in pages only: no download, no sandboxed document; and when the new page's policy has
// nonces, only scripts with one of them run.
func TestNavigationSwapsInOnlyPages(t *testing.T) {
	a := lyn.NewApp()
	a.Routes, a.SPA = lyn.NewRouteTable(), true
	for pattern, title := range map[string]string{"/": "Home", "/about": "About"} {
		a.Routes.RegisterPage(lyn.PageRoute{Component: "p" + pattern, Pattern: pattern, Layouts: []string{"L"}, Render: func(*lyn.RenderContext, map[string]string) lyn.Node {
			return lyn.Element("h1", nil, lyn.Text(title))
		}})
	}
	// The layout shows HTML with a slot of its own, ahead of the real one
	a.Routes.RegisterLayout("L", func(_ *lyn.RenderContext, children lyn.Node) lyn.Node {
		banner := lyn.Element("div", []lyn.Attr{{Name: "class", Value: "banner"}, {Name: "html", Value: `<lyn-slot data-pe-slot="L">news</lyn-slot>`}})
		return lyn.Element("div", nil, banner, lyn.Element("main", nil, children))
	})
	type page struct {
		Status  int               `json:"status"`
		Headers map[string]string `json:"headers"`
		Body    string            `json:"body"`
	}
	get := func(path string, headers ...string) page {
		w := httptest.NewRecorder()
		a.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		p := page{w.Code, map[string]string{}, w.Body.String()}
		for k := range w.Header() {
			p.Headers[k] = w.Header().Get(k)
		}
		if w.Code != 200 || !strings.Contains(p.Body, "</body>") || !strings.Contains(p.Body, "</head>") {
			t.Fatalf("%s: %d %s", path, w.Code, p.Body)
		}
		delete(p.Headers, "Content-Security-Policy")
		for i := 0; i < len(headers); i += 2 {
			p.Headers[headers[i]] = headers[i+1]
		}
		return p
	}
	const pwn = `global.pwned = (global.pwned || 0) + 1;</script>`
	evil := func(p page) page { // an uploaded file that copies a page of the site, with a script of its own
		p.Body = strings.Replace(p.Body, "</body>", "<script data-lyn-components>"+pwn+"</body>", 1)
		return p
	}
	injected := evil(get("/about", "Content-Security-Policy", "script-src 'self' 'nonce-r4nd0m'"))
	injected.Body = strings.Replace(injected.Body, "</head>", `<script>`+pwn+`<script src="/plain.js"></script></head>`, 1)
	injected.Body = strings.Replace(injected.Body, "</body>", `<script data-lyn-components nonce="guess">`+pwn+`<script data-lyn-components nonce="r4nd0m">global.allowed = true;</script></body>`, 1)
	home := get("/")
	home.Body = strings.ReplaceAll(home.Body, "<script data-lyn-runtime", `<script data-lyn-runtime nonce="here"`)
	if strings.Count(home.Body, `data-lyn-runtime nonce="here"`) != 2 { // the core and nav
		t.Fatal(home.Body)
	}
	pages, _ := json.Marshal(map[string]page{
		"/": home, "/about": get("/about"), "/injected": injected,
		"/upload":    evil(get("/about", "Content-Disposition", `attachment; filename="cv.html"`)),
		"/sandboxed": evil(get("/about", "Content-Security-Policy", "default-src 'none'; sandbox")),
	})
	r2Node(t, map[string]string{"pages.json": string(pages)}, `
const { installBrowser, settle } = require('./fake-browser.js');
const b = installBrowser(JSON.parse(require('fs').readFileSync(__dirname + '/pages.json', 'utf8')), '/');
b.start(__dirname + '/lyn.js');
(async () => {
  for (const path of ['/upload', '/sandboxed']) {
    await window.__lyn.navigate(path);
    await settle();
    assert.strictEqual(global.pwned, undefined, path + ' ran a script');
    assert.deepStrictEqual(b.fullLoads, ['https://app.test' + path], path + ' is left to the browser');
    assert.strictEqual(location.pathname, '/');
    b.fullLoads.length = 0;
  }
  await window.__lyn.navigate('/injected');
  await settle();
  assert.strictEqual(location.pathname, '/injected', 'the page itself is shown');
  assert.strictEqual(global.pwned, undefined, 'a script without the nonce of the page\'s policy ran');
  assert.strictEqual(global.allowed, true, 'one with it runs');
  const added = b.$$('script[src="/plain.js"]')[0];
  assert.ok(added && added.getAttribute('nonce') === null, 'a script file without a nonce got this page\'s');
  assert.ok(!b.$$('script').some((s) => s.parentNode === document.head && /pwned/.test(s.textContent)), 'an inline one was added to the head');
  await window.__lyn.navigate('/about');
  await settle();
  assert.strictEqual(location.pathname, '/about');
  assert.strictEqual(b.$('main').querySelectorAll('h1').map((h) => h.textContent).join(), 'About');
  assert.strictEqual(b.$('[class="banner"]').textContent, 'news', 'a slot in the HTML was taken for the layout\'s');
  assert.strictEqual(b.fullLoads.length, 0, 'pages without such a policy are swapped in as before');
})().then(() => console.log('ok'), (e) => { console.log(e && e.stack || String(e)); process.exit(1); });
`)
}

// H-48: <object data="javascript:..."> runs like a link's href, also when the browser sets it.
func TestH48ObjectDataIsAURLInTheBrowser(t *testing.T) {
	r2Island(t, "<p></p>", "", `
window.__lyn.extend('probe', ({ applyAttr }) => {
  applyAttr($('p'), 'data', 'java\tscript:alert(1)');
  assert.strictEqual($('p').getAttribute('data'), 'about:invalid#lyn-unsafe-url');
  applyAttr($('p'), 'data', '/files/a.pdf');
  assert.strictEqual($('p').getAttribute('data'), '/files/a.pdf');
  return {};
});
`)
}
