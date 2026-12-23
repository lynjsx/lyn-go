package runtime_test

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/compiler"
	lynrt "github.com/lynjsx/lyn-go/src/runtime"
)

// Findings of the 2026-12-17 documentation challenge (feedback/doc-challenge-2026-12-17.md) that live in the
// browser runtime. The browser code is compiled from dcSource; dcShop renders the markup as the compiled Go
// code does (see TestDocChallengeServerMarkupMatchesCompiledGo), and both run on the built runtime in node.

const dcSource = `package demo

import (
	"fmt"

	"github.com/lynjsx/lyn-go/lyn"
)

type Row struct {
	ID    int     ` + "`json:\"id\"`" + `
	Name  string  ` + "`json:\"name\"`" + `
	Price float64 ` + "`json:\"price\"`" + `
}

func Shop(rows []Row) lyn.Node {
	list := lyn.State(rows)
	show := lyn.State(true)
	link := lyn.State("a.png")
	return <div>
		{show && <p class="flag">on</p>}
		<button class="toggle" onClick={() => show = !show}>t</button>
		<button class="rev" onClick={() => list = []Row{list[1], list[0]}}>r</button>
		<ul>{lyn.Map(list, func(r Row) lyn.Node { return <li key={r.ID}><input class={"in" + lyn.Str(r.ID)} value={r.Name} /><span>{fmt.Sprintf("%.2f", r.Price)}</span></li> })}</ul>
		<img class="pic" srcset={link} />
		<iframe class="frame" src={link}></iframe>
	</div>
}
`

type dcRow struct {
	ID    int     `json:"id"`
	Name  string  `json:"name"`
	Price float64 `json:"price"`
}

// dcShop is Shop as compiled to Go, except that price prints with the prefix it is given: the text the
// server wrote, which hydration must keep.
func dcShop(rc *lyn.RenderContext, rows []dcRow, pricePrefix string) lyn.Node {
	rc = rc.BeginIsland("demo.Shop")
	list := lyn.RenderState(rc, "list", rows)
	show := lyn.RenderState(rc, "show", true)
	link := lyn.RenderState(rc, "link", "a.png")
	return rc.FinishIsland(lyn.Element("div", nil, rc.ReactiveBlock(0, func() lyn.Node {
		if show {
			return lyn.Element("p", []lyn.Attr{{Name: "class", Value: "flag"}}, lyn.RawHTML("on"))
		}
		return nil
	}()), lyn.Element("button", []lyn.Attr{{Name: "data-pe-e", Value: "0"}, {Name: "class", Value: "toggle"}}, lyn.RawHTML("t")),
		lyn.Element("button", []lyn.Attr{{Name: "data-pe-e", Value: "1"}, {Name: "class", Value: "rev"}}, lyn.RawHTML("r")),
		lyn.Element("ul", nil, rc.ReactiveBlock(1, lyn.Map(list, func(r dcRow) lyn.Node {
			return lyn.Element("li", nil, lyn.Element("input", []lyn.Attr{{Name: "class", Value: "in" + lyn.Str(r.ID)}, {Name: "value", Value: r.Name}}),
				lyn.Element("span", nil, lyn.Text(pricePrefix+fmt.Sprintf("%.2f", r.Price))))
		}))),
		lyn.Element("img", []lyn.Attr{{Name: "data-pe-e", Value: "2"}, {Name: "class", Value: "pic"}, {Name: "srcset", Value: link}}),
		lyn.Element("iframe", []lyn.Attr{{Name: "data-pe-e", Value: "3"}, {Name: "class", Value: "frame"}, {Name: "src", Value: link}})))
}

func dcCompile(t *testing.T) *compiler.CompiledFile {
	t.Helper()
	cf, err := compiler.CompileSingleFile("demo.lyng", "demo", dcSource)
	if err != nil {
		t.Fatal(err)
	}
	return cf
}

func dcIsland(t *testing.T, pricePrefix, scenario string) {
	t.Helper()
	cf := dcCompile(t)
	js := cf.ComponentJS["demo.Shop"]
	html := lyn.Render(dcShop(lyn.NewRenderContext(t.Context()), []dcRow{{1, "one", 1.5}, {2, "two", 2.25}}, pricePrefix))
	page, _ := json.Marshal(html)
	r2Node(t, map[string]string{"components.js": lynrt.InlinePrelude(js+"__pe.h(") + "\n" + js}, `
const { install, settle } = require('./fake-dom.js');
const { $, $$, body, errors } = install(`+string(page)+`);
require('./lyn.js');
(0, eval)(require('fs').readFileSync(__dirname + '/components.js', 'utf8'));
const S = $$('[data-pe-comp]').map((el) => el.__peState).find(Boolean);
const texts = () => $$('span').map((s) => s.textContent).join('|');
(async () => {
await settle();
`+scenario+`
assert.strictEqual(errors.length, 0, String(errors));
})().then(() => console.log('ok'), (e) => { console.log(e && e.stack || String(e)); process.exit(1); });
`)
}

// dcShop must stay what the compiler writes for dcSource, or the tests below test something else.
func TestDocChallengeServerMarkupMatchesCompiledGo(t *testing.T) {
	code := regexp.MustCompile(` /\*line [^*]*\*/ ,|/\*line [^*]*\*/ ?`).ReplaceAllStringFunc(dcCompile(t).GoCode, func(c string) string {
		return strings.Repeat(",", strings.Count(c[len(c)-1:], ",")) // (without the comments that say the .lyng line)
	})
	for _, want := range []string{
		`__lyn.ReactiveBlock(0, func() lyn.Node {`, `__lyn.ReactiveBlock(1, lyn.Map(list, func(r Row) lyn.Node {`,
		`lyn.Element("span", nil, lyn.Text(fmt.Sprintf("%.2f", r.Price)))`, `lyn.Attr{Name: "srcset", Value: link}`,
		`lyn.Attr{Name: "data-pe-e", Value: "3"}, lyn.Attr{Name: "class", Value: "frame"}, lyn.Attr{Name: "src", Value: link}`,
	} {
		if !strings.Contains(code, want) {
			t.Fatalf("compiled Go no longer has %s:\n%s", want, code)
		}
	}
}

// DC-05: `{cond && <el>}` keeps its element at hydration and toggles with cond.
func TestDC05ConditionalElementSurvivesHydration(t *testing.T) {
	dcIsland(t, "", `
assert.strictEqual($$('p').length, 1, 'the element written by the server vanished at hydration');
$('[class="toggle"]').click();
await settle();
assert.strictEqual($$('p').length, 0);
$('[class="toggle"]').click();
await settle();
assert.strictEqual($('p').textContent, 'on');
`)
}

// DC-06: hydration keeps the text the server wrote while the state is unchanged, also in list rows; a
// change of the value writes the browser's text.
func TestDC06HydrationKeepsServerText(t *testing.T) {
	dcIsland(t, "≈", `
assert.strictEqual(texts(), '≈1.50|≈2.25', 'hydration rewrote the server text');
$('[class="toggle"]').click();
await settle();
assert.strictEqual(texts(), '≈1.50|≈2.25', 'an unrelated change rewrote the server text');
S.list = [{ id: 1, name: 'one', price: 3 }, S.list[1]];
await settle();
assert.strictEqual(texts(), '3.00|≈2.25', 'a changed value is written');
`)
}

// DC-17: a keyed reorder keeps the focused input focused, with its caret.
func TestDC17KeyedReorderKeepsFocus(t *testing.T) {
	dcIsland(t, "", `
const input = $('[class="in2"]');
input.focus();
input.setSelectionRange(1, 2);
$('[class="rev"]').click();
await settle();
assert.deepStrictEqual($$('input').map((i) => i.getAttribute('class')), ['in2', 'in1'], 'rows not reordered');
assert.strictEqual($$('input')[0], input, 'the row did not keep its element');
assert.strictEqual(document.activeElement, input, 'focus lost on reorder');
assert.deepStrictEqual([input.selectionStart, input.selectionEnd], [1, 2], 'caret lost on reorder');
`)
}

// DC-18, DC-19: browser updates of srcset refuse a scheme with whitespace inside, and data:image/* is for
// image elements only (an <iframe> runs an SVG's script).
func TestDC18DC19URLAttributesInBrowserUpdates(t *testing.T) {
	dcIsland(t, "", `
const unsafe = 'about:invalid#lyn-unsafe-url';
S.link = ' jav\tascript:alert(5)';
await settle();
assert.strictEqual($('img').getAttribute('srcset'), unsafe, 'srcset with an embedded tab');
S.link = 'data:image/svg+xml,<svg onload=alert(1)>';
await settle();
assert.strictEqual($('iframe').getAttribute('src'), unsafe, 'data:image/svg+xml in an iframe');
assert.strictEqual($('img').getAttribute('srcset'), 'data:image/svg+xml,<svg onload=alert(1)>', 'data:image in an img');
S.link = 'b.png 2x';
await settle();
assert.strictEqual($('img').getAttribute('srcset'), 'b.png 2x');
`)
}
