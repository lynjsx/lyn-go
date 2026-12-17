package lyn

import (
	"encoding/json"
	"os/exec"
	"strconv"
	"strings"
	"testing"

	lynrt "github.com/lynjsx/lyn-go/src/runtime"
)

// class={m} and style={m} with a map: the server (formatClass, formatStyle) and the browser (applyAttr in
// runtime/lyn.js) write the same attribute, whether the browser has the map from the server's JSON or built
// it in another order. Go's map order is random, so both sort the keys.
func TestClassStyleMapParity(t *testing.T) {
	nodeBin, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	cases := []struct {
		attr string
		v    any
	}{
		{"class", map[string]bool{"b": true, "10": true, "2": true, "a": true, "off": false}},
		{"class", map[string]any{"z": 1, "9": "yes", "y": 0, "x": nil, "é": true, "😀": true, "�": true}},
		{"style", map[string]string{"z-index": "2", "color": "red", "empty": "", "10": "x"}},
		{"style", map[string]any{"width": 10, "margin": "0", "hidden": false, "gone": nil, "blank": ""}},
		{"style", map[string]string{"color": "red; position: fixed", "a;b": "c", "c": `x\; y`, "d": `x\\; y`, "e": `end\`, "f": "}*{top:0", "g": `\é;`, "h": `\😀;`}},
		{"style", map[string]any{"color": "red; position: fixed", "background": `url("a;b.png")`}},
	}
	var checks strings.Builder
	for i, c := range cases {
		text, _ := json.Marshal(c.v)
		want := formatClass(c.v)
		if c.attr == "style" {
			want = formatStyle(c.v)
		}
		// as the server sent it, and built in the browser in reverse order
		checks.WriteString("check(" + strconv.Itoa(i) + ", " + strconv.Quote(c.attr) + ", " + strconv.Quote(string(text)) + ", " + strconv.Quote(want) + ");\n")
	}
	core, _ := lynrt.Part("lyn")
	script := `
globalThis.window = globalThis;
globalThis.document = { readyState: 'loading', addEventListener() {}, querySelectorAll: () => [] };
` + core + `
let ctx;
__lyn.extend('probe', (c) => { ctx = c; return {}; });
const go = __pe.go;
function check(i, attr, text, want) {
  const fromServer = __lyn.parseJSON(text);
  const built = (go.object || Object.fromEntries)(go.entries(fromServer).reverse());
  for (const [how, v] of [['from the server', fromServer], ['built in the browser', built]]) {
    const attrs = {};
    const el = { setAttribute(k, v) { attrs[k] = v; }, removeAttribute(k) { delete attrs[k]; } };
    ctx.applyAttr(el, attr, v);
    const got = attrs[attr] === undefined ? '' : attrs[attr];
    if (got !== want) throw new Error('case ' + i + ' ' + attr + ' ' + how + ': got ' + JSON.stringify(got) + ', server writes ' + JSON.stringify(want));
  }
}
` + checks.String() + `
console.log('ATTR_OK');
`
	cmd := exec.Command(nodeBin, "-")
	cmd.Stdin = strings.NewReader(script)
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "ATTR_OK") {
		t.Fatalf("node: %v\n%s", err, out)
	}
}
