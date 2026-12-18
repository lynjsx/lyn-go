package runtime_test

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/compiler"
)

const mountSource = `package demo

import "github.com/lynjsx/lyn-go/lyn"

func Counter() lyn.Node {
	n := lyn.State(0)
	return <div><a class="to" href={lyn.URL("/three?n=" + lyn.Str(n))}>{lyn.PagePath()}</a><button class="inc" onClick={() => n++}>+</button></div>
}
`

// An app in a folder (App.Mount): links to its pages are swapped in, links to the rest of the site load in full,
// and server functions are called in the folder.
func TestMountedAppInTheBrowser(t *testing.T) {
	cf, err := compiler.CompileSingleFile("demo.lyng", "demo", mountSource)
	if err != nil {
		t.Fatal(err)
	}
	a := lyn.NewApp()
	a.Routes, a.SPA, a.Debug, a.Components = lyn.NewRouteTable(), true, false, lyn.NewComponentRegistry()
	a.Mount("/shop")
	defer a.Mount("")
	a.Components.Register("demo.Counter", cf.ComponentJS["demo.Counter"], "")
	for _, p := range []string{"/", "/three"} {
		a.Routes.RegisterPage(lyn.PageRoute{Component: "p" + p, Pattern: p, Layouts: []string{"L"}, Render: func(rc *lyn.RenderContext, _ map[string]string) lyn.Node {
			rc = rc.BeginIsland("demo.Counter")
			n := lyn.RenderState(rc, "n", 0)
			return rc.FinishIsland(lyn.Element("div", nil,
				lyn.Element("a", []lyn.Attr{{Name: "data-pe-e", Value: "0"}, {Name: "class", Value: "to"}, {Name: "href", Value: lyn.URL("/three?n=" + lyn.Str(n))}}, rc.ReactiveText(0, rc.PagePath())),
				lyn.Element("button", []lyn.Attr{{Name: "data-pe-e", Value: "1"}, {Name: "class", Value: "inc"}}, lyn.Text("+")),
				lyn.Element("a", []lyn.Attr{{Name: "class", Value: "host"}, {Name: "href", Value: "/shopping"}}, lyn.Text("host"))))
		}})
	}
	a.Routes.RegisterLayout("L", func(_ *lyn.RenderContext, children lyn.Node) lyn.Node { return lyn.Element("main", nil, children) })
	pages := map[string]isoPage{}
	for _, p := range []string{"/shop", "/shop/three?n=1"} {
		w := httptest.NewRecorder()
		a.ServeHTTP(w, httptest.NewRequest("GET", p, nil))
		if w.Code != 200 || !strings.Contains(w.Body.String(), `href="/shop/three?n=0"`) {
			t.Fatalf("%s: %d %s", p, w.Code, w.Body)
		}
		pages[p] = isoPage{w.Code, map[string]string{"Content-Type": w.Header().Get("Content-Type")}, w.Body.String()}
	}
	data, _ := json.Marshal(pages)
	r2Node(t, map[string]string{"pages.json": string(data)}, `
const { installBrowser, settle } = require('./fake-browser.js');
const b = installBrowser(JSON.parse(require('fs').readFileSync(__dirname + '/pages.json', 'utf8')), '/shop');
b.start(__dirname + '/lyn.js');
const click = (sel) => {
  const ev = { type: 'click' };
  b.$(sel).dispatchEvent(ev);
  return ev.defaultPrevented;
};
(async () => {
  assert.strictEqual(b.$('.to').textContent, '/', 'the path without the folder');
  click('.inc');
  await settle();
  assert.strictEqual(b.$('.to').getAttribute('href'), '/shop/three?n=1');
  assert.strictEqual(window.__lyn.url('/shopping'), '/shop/shopping');
  assert.strictEqual(window.__lyn.url('//example.com'), '//example.com');

  assert.ok(click('.to'), 'a link to a page of the app is swapped in');
  await settle();
  assert.strictEqual(location.href, 'https://app.test/shop/three?n=1');
  assert.strictEqual(b.$('.to').textContent, '/three');
  assert.deepStrictEqual(b.fullLoads, []);

  assert.ok(!click('.host'), 'a link to the rest of the site is left to the browser');
  await window.__lyn.navigate('/shopping');
  assert.deepStrictEqual(b.fullLoads, ['https://app.test/shopping']);
  assert.deepStrictEqual(b.fetches.map((f) => f.url), ['/shop/three?n=1']);
  assert.deepStrictEqual(b.errors, []);
})().then(() => console.log('ok'), (e) => { console.log(e && e.stack || String(e)); process.exit(1); });
`)
}
