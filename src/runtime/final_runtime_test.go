package runtime_test

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/compiler"
	lynrt "github.com/lynjsx/lyn-go/src/runtime"
)

// The last shared-runtime round (PHP 4a17734): a component script that throws after SPA navigation or a hot
// reload is reported and never stops the scripts after it, and __pe.h never makes a <script>, a <base> or an
// element whose tag isn't a name.

const isoSource = `package demo

import "github.com/lynjsx/lyn-go/lyn"

func Counter() lyn.Node {
	n := lyn.State(0)
	return <div><button class="inc" onClick={() => n++}>{n}</button></div>
}
`

// isoCounter is Counter as compiled to Go, under the island name given.
func isoCounter(rc *lyn.RenderContext, name string) lyn.Node {
	rc = rc.BeginIsland(name)
	n := lyn.RenderState(rc, "n", 0)
	return rc.FinishIsland(lyn.Element("div", nil,
		lyn.Element("button", []lyn.Attr{{Name: "data-pe-e", Value: "0"}, {Name: "class", Value: "inc"}}, rc.ReactiveText(0, n))))
}

type isoPage struct {
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers"`
	Body    string            `json:"body"`
}

// isoApp serves "/" (no islands) and "/three" (the islands demo.A, demo.B and demo.C: in debug mode each in a
// script of its own, else all in one). codeOf gives what goes before each component's browser code in debug mode.
func isoApp(t *testing.T, hot, debug bool, codeOf func(name string) string) func(path string) isoPage {
	t.Helper()
	return isoAppFor(t, "", hot, debug, codeOf)
}

// isoAppFor is isoApp as seen by a visitor of a tunnel at this address ("" for the developer), who gets the code
// without source maps.
func isoAppFor(t *testing.T, visitor string, hot, debug bool, codeOf func(name string) string) func(path string) isoPage {
	t.Helper()
	cf, err := compiler.CompileSingleFile("demo.lyng", "demo", isoSource)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(cf.GoCode, `lyn.Attr{Name: "class", Value: "inc"}`) {
		t.Fatal("isoCounter no longer matches the compiled Go code:\n" + cf.GoCode)
	}
	js := cf.ComponentJS["demo.Counter"]
	a := lyn.NewApp()
	a.Routes, a.SPA, a.Debug, a.Components = lyn.NewRouteTable(), true, debug, lyn.NewComponentRegistry()
	if hot {
		a.SetHot(true)
	}
	for _, name := range []string{"demo.A", "demo.B", "demo.C"} {
		code := strings.ReplaceAll(js, `"demo.Counter"`, `"`+name+`"`)
		if visitor == "" {
			a.Components.Register(name, code, codeOf(name)+code)
		} else {
			a.Components.Register(name, codeOf(name)+code, "throw new Error('the source map');\n"+code)
		}
	}
	a.Routes.RegisterPage(lyn.PageRoute{Component: "home", Pattern: "/", Layouts: []string{"L"}, Render: func(*lyn.RenderContext, map[string]string) lyn.Node {
		return lyn.Element("h1", nil, lyn.Text("Home"))
	}})
	a.Routes.RegisterPage(lyn.PageRoute{Component: "three", Pattern: "/three", Layouts: []string{"L"}, Render: func(rc *lyn.RenderContext, _ map[string]string) lyn.Node {
		return lyn.Fragment(isoCounter(rc, "demo.A"), isoCounter(rc, "demo.B"), isoCounter(rc, "demo.C"))
	}})
	a.Routes.RegisterLayout("L", func(_ *lyn.RenderContext, children lyn.Node) lyn.Node {
		return lyn.Element("main", nil, children)
	})
	return func(path string) isoPage {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", path, nil)
		r.RemoteAddr, r.Host = "127.0.0.1:5000", "localhost"
		if visitor != "" {
			r.Header.Set("X-Forwarded-For", visitor)
		}
		a.ServeHTTP(w, r)
		p := isoPage{w.Code, map[string]string{}, w.Body.String()}
		for k := range w.Header() {
			p.Headers[k] = w.Header().Get(k)
		}
		delete(p.Headers, "Content-Security-Policy")
		scripts := 1
		if debug || hot {
			scripts = 4 // the prelude and one per component
		}
		if w.Code != 200 || path == "/three" && strings.Count(p.Body, "<script data-lyn-components") != scripts {
			t.Fatalf("%s: %d %s", path, w.Code, p.Body)
		}
		return p
	}
}

// What a browser does with an added <script>: runs it, and fires "error" on the window when it throws (the code
// that added it never sees the error). An error nobody prevents is counted as uncaught.
const isoScriptElements = `
delete window.__lyn.evalScript;
global.uncaught = [];
{
  const { FakeElement } = require('./fake-dom.js');
  const append = FakeElement.prototype.appendChild;
  FakeElement.prototype.appendChild = function (el) {
    const out = append.call(this, el);
    if (this === document.body && el && String(el.tagName).toUpperCase() === 'SCRIPT' && !el.getAttribute('type') && !el.getAttribute('src')) {
      try {
        (0, eval)(el.textContent);
      } catch (error) {
        const ev = { type: 'error', error, message: String(error), defaultPrevented: false, preventDefault() { this.defaultPrevented = true; } };
        window.dispatchEvent(ev);
        if (!ev.defaultPrevented) global.uncaught.push(error);
      }
    }
    return out;
  };
}
`

func TestOneBrokenScriptAfterNavigationLeavesTheOthers(t *testing.T) {
	for _, how := range []string{"evalScript", "script elements"} {
		t.Run(how, func(t *testing.T) {
			get := isoApp(t, false, true, func(name string) string {
				if name == "demo.B" {
					return "throw new Error('B is broken');\n"
				}
				return ""
			})
			pages, _ := json.Marshal(map[string]isoPage{"/": get("/"), "/three": get("/three")})
			setup := ""
			if how == "script elements" {
				setup = isoScriptElements
			}
			r2Node(t, map[string]string{"pages.json": string(pages)}, `
const { installBrowser, settle } = require('./fake-browser.js');
const b = installBrowser(JSON.parse(require('fs').readFileSync(__dirname + '/pages.json', 'utf8')), '/');
b.start(__dirname + '/lyn.js');
`+setup+`
(async () => {
  await window.__lyn.navigate('/three');
  await settle();
  assert.strictEqual(location.pathname, '/three');
  assert.deepStrictEqual(b.fullLoads, [], 'the page was swapped in');
  const buttons = b.$$('[class="inc"]');
  assert.strictEqual(buttons.length, 3);
  for (const button of buttons) button.click();
  await settle();
  assert.deepStrictEqual(buttons.map((el) => el.textContent), ['1', '0', '1'], 'A and C work, B stays as the server wrote it');
  assert.deepStrictEqual(b.errors.map((e) => [e.component, e.where, e.error && e.error.message]), [['demo.B', 'navigating', 'B is broken']]);
  if (global.uncaught) assert.deepStrictEqual(global.uncaught, [], 'the error was also left uncaught');
})().then(() => console.log('ok'), (e) => { console.log(e && e.stack || String(e)); process.exit(1); });
`)
		})
	}
}

func TestOneBrokenScriptAfterHotReloadLeavesTheOthers(t *testing.T) {
	for _, how := range []string{"evalScript", "script elements", "a visitor elsewhere"} {
		t.Run(how, func(t *testing.T) {
			visitor := ""
			if how == "a visitor elsewhere" {
				visitor = "203.0.113.9"
			}
			before := isoAppFor(t, visitor, true, true, func(string) string { return "" })("/three")
			if !strings.Contains(before.Body, `<meta name="lyn-hmr"`) {
				t.Fatal(before.Body)
			}
			// The sources change: B now throws, C has new code
			after := isoAppFor(t, visitor, true, true, func(name string) string {
				switch name {
				case "demo.B":
					return "throw new Error('B is broken');\n"
				case "demo.C":
					return "global.cVersion = 2;\n"
				}
				return ""
			})("/three")
			pages, _ := json.Marshal(map[string]any{
				"/three":    before,
				"/_lyn/hmr": isoPage{200, map[string]string{"Content-Type": "application/json"}, `{"code":"1","css":"1"}`},
				"after":     after,
			})
			setup := ""
			if how == "script elements" {
				setup = isoScriptElements
			}
			hmr, _ := lynrt.Part("hmr")
			r2Node(t, map[string]string{"pages.json": string(pages), "hmr.js": hmr}, `
const { installBrowser, settle } = require('./fake-browser.js');
const pages = JSON.parse(require('fs').readFileSync(__dirname + '/pages.json', 'utf8'));
const b = installBrowser(pages, '/three');
b.start(__dirname + '/lyn.js');
window.__lyn.hmrInterval = 60000;
`+setup+`
(async () => {
  await settle(20);
  assert.strictEqual(window.__lyn.hmrMode(), 'poll');
  b.$$('[class="inc"]').forEach((el) => el.click());
  await settle();
  assert.deepStrictEqual(b.$$('[class="inc"]').map((el) => el.textContent), ['1', '1', '1']);
  pages['/three'] = pages.after;
  pages['/_lyn/hmr'].body = '{"code":"2","css":"1"}';
  assert.strictEqual(await window.__lyn.hmrCheck(), 'code');
  await settle();
  assert.strictEqual(global.cVersion, 2, 'C got its new code');
  const buttons = b.$$('[class="inc"]');
  assert.deepStrictEqual(buttons.map((el) => el.textContent), ['1', '1', '1'], 'the islands kept their state');
  buttons[0].click();
  buttons[2].click();
  await settle();
  assert.deepStrictEqual(buttons.map((el) => el.textContent), ['2', '1', '2'], 'A and C still respond');
  assert.deepStrictEqual(b.errors.map((e) => [e.component, e.where, e.error && e.error.message]), [['demo.B', 'hot reload', 'B is broken']]);
  if (global.uncaught) assert.deepStrictEqual(global.uncaught, [], 'the error was also left uncaught');
})().then(() => console.log('ok'), (e) => { console.log(e && e.stack || String(e)); process.exit(1); });
`)
		})
	}
}

// The compiler wraps each component's code in __lyn.guard("pkg.Name", ...): in a page's one components script, a
// component whose code throws before its register() call is reported, and the components after it still register.
func TestOneBrokenComponentInTheSharedScriptLeavesTheOthers(t *testing.T) {
	p := isoApp(t, false, false, func(string) string { return "" })("/three")
	for _, name := range []string{"demo.A", "demo.B", "demo.C"} {
		if !strings.Contains(p.Body, `window.__lyn&&window.__lyn.guard("`+name+`",()=>{`) {
			t.Fatalf("%s is not guarded: %s", name, p.Body)
		}
	}
	const reg = `window.__lyn&&window.__lyn.register("demo.B"`
	if strings.Count(p.Body, reg) != 1 {
		t.Fatal(p.Body)
	}
	p.Body = strings.Replace(p.Body, reg, "throw new Error('B is broken');"+reg, 1)
	pages, _ := json.Marshal(map[string]isoPage{"/three": p})
	r2Node(t, map[string]string{"pages.json": string(pages)}, `
const { installBrowser, settle } = require('./fake-browser.js');
const b = installBrowser(JSON.parse(require('fs').readFileSync(__dirname + '/pages.json', 'utf8')), '/three');
let uncaught = null;
try {
  b.start(__dirname + '/lyn.js');
} catch (err) {
  uncaught = err;
}
(async () => {
  assert.strictEqual(uncaught, null, 'the error stopped the script');
  await settle();
  const buttons = b.$$('[class="inc"]');
  assert.strictEqual(buttons.length, 3);
  for (const button of buttons) button.click();
  await settle();
  assert.deepStrictEqual(buttons.map((el) => el.textContent), ['1', '0', '1'], 'A and C work, B stays as the server wrote it');
  assert.deepStrictEqual(b.errors.map((e) => [e.component, e.where, e.error && e.error.message]), [['demo.B', 'registering', 'B is broken']]);
})().then(() => console.log('ok'), (e) => { console.log(e && e.stack || String(e)); process.exit(1); });
`)
}

// A page fetch redirected to another origin is never swapped in: the browser loads it in full. A redirect on
// this origin is still swapped in.
func TestNavigationRedirectedToAnotherOriginLoadsInFull(t *testing.T) {
	get := isoApp(t, false, true, func(string) string { return "" })
	pages, _ := json.Marshal(map[string]isoPage{
		"/": get("/"), "/three": get("/three"),
		"/away":  {302, map[string]string{"Location": "https://evil.test/three"}, ""},
		"/moved": {302, map[string]string{"Location": "/three"}, ""},
	})
	r2Node(t, map[string]string{"pages.json": string(pages)}, `
const { installBrowser, settle } = require('./fake-browser.js');
const b = installBrowser(JSON.parse(require('fs').readFileSync(__dirname + '/pages.json', 'utf8')), '/');
b.start(__dirname + '/lyn.js');
(async () => {
  await window.__lyn.navigate('/away');
  await settle();
  assert.deepStrictEqual(b.fullLoads, ['https://evil.test/three'], 'the other site\'s page is loaded in full');
  assert.strictEqual(location.href, 'https://app.test/', 'no pushState');
  assert.strictEqual(history.length, 1, 'no history entry');
  assert.strictEqual(b.$$('[class="inc"]').length, 0, 'the other site\'s page was swapped in');
  assert.strictEqual(b.$('h1').textContent, 'Home');
  await window.__lyn.navigate('/moved');
  await settle();
  assert.deepStrictEqual(b.fullLoads, ['https://evil.test/three'], 'a redirect on this origin is swapped in');
  assert.strictEqual(location.href, 'https://app.test/three');
  assert.strictEqual(b.$$('[class="inc"]').length, 3);
  assert.deepStrictEqual(b.errors, []);
})().then(() => console.log('ok'), (e) => { console.log(e && e.stack || String(e)); process.exit(1); });
`)
}

// __pe.h is the only maker of element VNodes, and build() of template elements: a tag from data that is a
// <script> (any case, SVG too) or a <base>, or that isn't a name at all, renders nothing and is reported once
// per component and name. Rendered through a block's update, as an island's state would render it.
func TestRefusedTagNamesFromData(t *testing.T) {
	blocks, _ := lynrt.Part("blocks")
	page, _ := json.Marshal(`<div id="root"><!--pe:b:0--><!--/pe:b:0--></div>`)
	r2Node(t, map[string]string{"blocks.js": blocks}, `
const { install, settle } = require('./fake-dom.js');
const { $, $$, errors } = install(`+string(page)+`);
require('./lyn.js');
require('./blocks.js');
const pe = window.__pe;
const made = [];
for (const fn of ['createElement', 'createElementNS']) {
  const real = document[fn];
  if (real) document[fn] = function () { made.push(String(arguments[arguments.length - 1]).toLowerCase()); return real.apply(this, arguments); };
}
window.__lyn.extend('probe', ({ modules }) => {
  const api = modules.blocks;
  const root = $('[id="root"]');
  const [start, end] = root.childNodes;
  const slot = { start, end, vnodes: [] };
  const render = (fn) => api.update({ 0: fn }, new Map([['0', slot]]), {}, {}, 'demo.Feed', {});
  const tags = ['script', 'SCRIPT', 'Script', 'base', 'BASE', 'svg:script', '', '#comp', null, 42, 'img src=x onerror=alert(1)'];
  render(() => pe.frag(pe.h('p', { class: 'a' }, 'a'), tags.map((tag) => pe.h(tag, { src: 'https://evil.test/x.js', href: 'https://evil.test/' }, 'alert(1)')), pe.h('p', { class: 'b' }, 'b')));
  assert.deepStrictEqual(root.querySelectorAll('p').map((p) => p.textContent), ['a', 'b'], 'the rest renders');
  assert.strictEqual(root.textContent, 'ab', 'nothing else renders');
  // In an <svg> too
  render(() => pe.h('svg', null, pe.h('script', null, 'alert(1)'), pe.h('svg:script', null, 'alert(1)'), pe.h('circle', { r: '1' })));
  assert.deepStrictEqual(root.querySelectorAll('svg')[0].childNodes.map((n) => String(n.tagName).toLowerCase()), ['circle']);
  // Once per component and name: the same again reports nothing new; another component does
  const count = errors.length;
  render(() => pe.frag(pe.h('script', null), pe.h('BASE', null)));
  assert.strictEqual(errors.length, count, 'reported again');
  api.update({ 0: () => pe.h('script', null) }, new Map([['0', slot]]), {}, {}, 'demo.Other', {});
  assert.strictEqual(errors.length, count + 1);
  assert.deepStrictEqual(errors.slice(0, 3).map((e) => [e.component, e.where]),
    [['demo.Feed', 'rendering <script>'], ['demo.Feed', 'rendering <base>'], ['demo.Feed', 'rendering <svg:script>']], 'SCRIPT and Script are script, BASE is base');
  assert.ok(errors.every((e) => e.error instanceof Error && /not rendered|not a tag name/.test(e.error.message)), errors.map((e) => e.error.message).join('; '));
  for (const tag of ['', '#comp', 'img src=x onerror=alert(1)', 'svg:script', 'base']) {
    assert.ok(errors.some((e) => e.where === 'rendering <' + tag + '>'), tag + ' was not reported');
  }
  // A template that holds one: an inert <template> in its place, and its parts keep their paths
  const src = JSON.stringify({ tree: ['div', {}, ['script', {}, 'alert(1)'], ['span', {}, 0]], parts: [[[1, 0], 2, '']] });
  render(() => pe.t(src, null, ['shown']));
  const div = root.querySelectorAll('div')[0];
  assert.deepStrictEqual(div.childNodes.map((n) => String(n.tagName).toLowerCase()), ['template', 'span']);
  assert.strictEqual(div.childNodes[1].textContent, 'shown', 'the hole after it got its value');
  assert.ok(!made.includes('script') && !made.includes('base') && !made.includes('svg:script'), 'made: ' + made.join(','));
  return {};
});
console.log('ok');
`)
}
