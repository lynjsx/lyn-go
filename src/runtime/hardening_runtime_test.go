package runtime_test

import (
	"os/exec"
	"strings"
	"testing"

	lynrt "github.com/lynjsx/lyn-go/src/runtime"
)

// Hardening baseline H-25 / H-26, executed in node: data bindings never set on*/srcdoc attributes,
// and map writes keyed by "__proto__" / "constructor" / "prototype" cannot pollute Object.prototype.
func TestHardeningRuntimeAttrsAndPrototypePollution(t *testing.T) {
	nodeBin, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	core, _ := lynrt.Part("lyn")
	script := `
globalThis.window = globalThis;
globalThis.document = { readyState: 'loading', addEventListener() {}, querySelectorAll: () => [] };
` + core + `
let ctx;
__lyn.extend('probe', (c) => { ctx = c; return {}; });
const go = __pe.go;
const ok = (cond, what) => { if (!cond) throw new Error(what); };
const clean = () => ({}).x === undefined && ({}).y === undefined && typeof Object.prototype.polluted === 'undefined';

// H-25: applyAttr ignores inline handlers and srcdoc
const attrs = {};
const el = { setAttribute(k, v) { attrs[k] = v; }, removeAttribute(k) { delete attrs[k]; } };
ctx.applyAttr(el, 'onclick', 'alert(1)');
ctx.applyAttr(el, 'onMouseOver', 'alert(1)');
ctx.applyAttr(el, 'srcdoc', '<script>alert(1)</script>');
ctx.applyAttr(el, 'srcDoc', '<script>alert(1)</script>');
ctx.applyAttr(el, 'title', 'ok');
ok(JSON.stringify(attrs) === '{"title":"ok"}', 'unsafe attrs set: ' + JSON.stringify(attrs));

// H-26a: reactive proxy, compiled form __s.m[k][k2] = v (old code emitted raw keys)
const s = ctx.reactive({ m: {} }, () => {});
try { s.m['__proto__']['x'] = 'polluted'; } catch (_) {}
try { s.m['constructor']['prototype']['y'] = 'polluted'; } catch (_) {}
ok(clean(), 'reactive proxy polluted Object.prototype');
s.m['__proto__'] = { a: 1 };
ok(Object.getPrototypeOf(s.m) === Object.prototype, 'set __proto__ re-prototyped the map');
ok(s.m['__proto__'].a === 1, '__proto__ stored as own key');

// H-26b: guarded keys on plain objects (what the compiler emits now)
const m = {};
try { m[go.k('__proto__')][go.k('x')] = 'polluted'; } catch (_) {}
m[go.k('__proto__')] = {};
m[go.k('__proto__')][go.k('x')] = 'v';
ok(clean(), 'go.k path polluted Object.prototype');
ok(go.has(m, '__proto__') && !go.has(m, 'toString'), 'has');
go.del(m, '__proto__');
ok(!go.has(m, '__proto__'), 'del');
go.put(m, 'constructor', 7);
ok(m[go.k('constructor')] === 7 && go.get(m, 'constructor', 0) === 7, 'put/get constructor');

// copy keeps an own "__proto__" key (from JSON) as data
const c = go.copy(JSON.parse('{"__proto__":{"x":1},"k":2}'));
ok(clean() && Object.getPrototypeOf(c) === Object.prototype && c.k === 2, 'copy re-prototyped');

// normal keys are unchanged
const n = ctx.reactive({ m: {} }, () => {});
n.m[go.k('a')] = { b: 1 };
n.m[go.k('a')][go.k('b')] = 2;
ok(n.m.a.b === 2 && go.k('a') === 'a' && go.k(3) === 3, 'normal keys');
console.log('HARDENING_OK');
`
	out, err := exec.Command(nodeBin, "-e", script).CombinedOutput()
	if err != nil || !strings.Contains(string(out), "HARDENING_OK") {
		t.Fatalf("runtime hardening test failed: %v\n%s", err, out)
	}
}
