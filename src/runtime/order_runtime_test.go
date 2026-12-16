package runtime_test

import (
	"os/exec"
	"strings"
	"testing"

	lynrt "github.com/lynjsx/lyn-go/src/runtime"
)

// A Go map is a plain JS object in the browser, and JS lists integer-like keys ("2", "10") first. Maps keep
// the order their keys were added in, and the order the server sent them in (Go's encoding/json: sorted as
// strings, "10" before "2"), through the reactive state proxy, copies and JSON both ways. Executed in node.
func TestMapKeyOrderRuntime(t *testing.T) {
	nodeBin, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	core, _ := lynrt.Part("lyn")
	goBundle := lynrt.GoFunctionsFor(`__pe.go.lyn_Keys(m); __pe.go.maps_Keys(m); __pe.go.slices_Sorted(m); __pe.go.slices_Sort(m); __pe.go.strconv_FormatFloat(1); __pe.go.jsonEncode(m)`)
	script := `
globalThis.window = globalThis;
globalThis.document = { readyState: 'loading', addEventListener() {}, querySelectorAll: () => [] };
` + core + "\n" + goBundle + `
let ctx;
__lyn.extend('probe', (c) => { ctx = c; return {}; });
const go = __pe.go;
const eq = (a, b, what) => { if (JSON.stringify(a) !== JSON.stringify(b)) throw new Error(what + ': got ' + JSON.stringify(a) + ', want ' + JSON.stringify(b)); };

// built in the browser: insertion order, a deleted key added again goes last
const m = go.object([['b', 1], ['10', 2], ['2', 3]]);
eq(go.keys(m), ['b', '10', '2'], 'literal order');
go.put(m, 5, 4);
eq(go.keys(m), ['b', '10', '2', '5'], 'put appends');
go.del(m, '10');
go.put(m, '10', 9);
eq(go.keys(m), ['b', '2', '5', '10'], 'deleted then added again goes last');
eq(go.values(m), [1, 3, 4, 9], 'values in key order');
eq(go.entries(m), [['b', 1], ['2', 3], ['5', 4], ['10', 9]], 'entries in key order');
const plain = { a: 1 };
go.put(plain, 7, 'x');
eq(go.keys(plain), ['a', '7'], 'a map without an order record gets one when needed');
const asc = {};
for (let i = 0; i < 12; i++) go.put(asc, i, i);
go.put(asc, 'z', 1);
go.put(asc, 5, 'again');
eq(go.keys(asc).join(','), '0,1,2,3,4,5,6,7,8,9,10,11,z', 'many ascending keys, then a string key');
const late = go.object([['b', 1], ['3', 2]]);
late[1] = 'written past put';
eq(go.keys(late), ['b', '3', '1'], 'a key written without put goes last');

// map keys of other types than string, as the compiler asks for them
const im = go.object([['10', 'a'], ['2', 'b'], ['-3', 'c'], ['9007199254740993', 'd']]);
eq(go.keys(im, 'int'), [10, 2, -3, '9007199254740993'], 'int keys (beyond 2^53 a decimal string)');
eq(go.entries({ 'true': 1, 'false': 0 }, 'bool'), [[true, 1], [false, 0]], 'bool keys');
eq(go.keys({ '1.5': 1, '-0.25': 2 }, 'float'), [1.5, -0.25], 'float keys');
const guarded = {};
go.put(guarded, '__proto__', 1);
go.put(guarded, 'constructor', 2);
eq(go.keys(guarded), ['__proto__', 'constructor'], 'go.k-guarded keys come back as written');

// lyn.Keys and slices.Sorted sort as Go does: numbers by value, strings by their bytes
eq(go.lyn_Keys(im, 'int'), [-3, 2, 10, '9007199254740993'], 'lyn.Keys of int keys');
eq(go.lyn_Keys({ b: 1, '10': 1, '2': 1, '�': 1, '😀': 1, z: 1 }), ['10', '2', 'b', 'z', '�', '😀'], 'lyn.Keys of string keys');
eq(go.slices_Sorted(['b', 'a', '😀', '�']), ['a', 'b', '�', '😀'], 'slices.Sorted strings');
const nums = [10, 2, '9007199254740993', -1];
go.slices_Sort(nums);
eq(nums, [-1, 2, 10, '9007199254740993'], 'slices.Sort with an int64 beyond 2^53');
eq(go.strconv_FormatFloat(0.1, 'f', -1), '0.1', 'FormatFloat precision -1');
eq(go.strconv_FormatFloat(1e21, 'f', -1), '1000000000000000000000', 'FormatFloat 1e21');
eq(go.strval(1.5e-7), '0.00000015', 'a float as markup writes it');
eq(go.strval(-1.25e22), '-12500000000000000000000', 'a large negative float');

// JSON from the server keeps its order; written back the same
const text = '{"by":{"x":{"20":true,"3":false}},"names":{"100":"z","20":"x","b":"y"},"list":[{"9":1,"10":2}],"id":9007199254740993}';
const parsed = go.parseJson(text);
eq(go.keys(parsed.by.x), ['20', '3'], 'nested order');
eq(go.keys(parsed.names), ['100', '20', 'b'], 'integer-like keys before others');
eq(go.keys(parsed.list[0]), ['9', '10'], 'in arrays');
eq(parsed.id, '9007199254740993', 'integers beyond 2^53 stay exact');
eq(go.json(parsed), text.replace('9007199254740993', '"9007199254740993"'), 'written back in order');
eq(__lyn.parseJSON(text).names, parsed.names, 'lyn.parseJSON is the same parser');
eq(go.keys(go.parseJson('{"a":1,"b":2}')), ['a', 'b'], 'fast path');
eq(go.keys(go.parseJson('{"s":"\\"10\\": not a key","\\u0000x":1,"5":2,"\\u00007":3}')), ['s', '\u0000x', '5', '\u00007'], 'keys in strings and marker-like keys');
eq(go.keys(go.parseJson('{"__proto__":1,"70":2,"8":3}')), ['__proto__', '70', '8'], '__proto__ stays an own key');
eq(Object.getPrototypeOf(go.parseJson('{"__proto__":{"x":1},"70":2}')), Object.prototype, 'no re-prototyping');
eq(go.jsonEncode(parsed.names), '{"100":"z","20":"x","b":"y"}', 'json.Marshal in the browser keeps the order');

// copies keep the order and are independent
const c = go.copy(parsed.names);
go.put(c, '1', 'new');
eq(go.keys(c), ['100', '20', 'b', '1'], 'copy keeps the order');
eq(go.keys(parsed.names), ['100', '20', 'b'], 'the original is unchanged');

// reactive state: the proxy's traps keep the order, and changes re-render
let changes = 0;
const state = ctx.reactive({ m: go.parseJson('{"20":1,"3":2}') }, () => changes++);
state.m['7'] = 3;
go.put(state.m, 1, 4);
eq(go.keys(state.m), ['20', '3', '7', '1'], 'state map writes append');
delete state.m['3'];
go.del(state.m, '20');
state.m['3'] = 5;
eq(go.keys(state.m), ['7', '1', '3'], 'state map deletes');
eq(changes, 5, 'each change re-renders');
eq(go.json(state), '{"m":{"7":3,"1":4,"3":5}}', 'state written as JSON in order');
eq(ctx.toJson(state.m), '{"7":3,"1":4,"3":5}', 'modules get toJson');

// class and style maps: sorted, as lyn.formatClass / formatStyle write them (Go's map order is random)
const attrs = {};
const el = { setAttribute(k, v) { attrs[k] = v; }, removeAttribute(k) { delete attrs[k]; } };
ctx.applyAttr(el, 'class', go.object([['b', true], ['10', true], ['a', true], ['off', false]]));
eq(attrs.class, '10 a b', 'class map');
ctx.applyAttr(el, 'style', go.object([['z-index', 2], ['color', 'red'], ['empty', '']]));
eq(attrs.style, 'color:red;z-index:2', 'style map');
// only plain objects and arrays are data: other objects (DOM elements, events, dates) are compared by
// identity and left as they are
class El {}
const e1 = new El(), e2 = new El();
eq([go.eq(e1, e2), go.eq(e1, e1), go.eq(new Date(0), new Date(0))], [false, true, false], 'objects that are not maps compare by identity');
eq(go.copy(e1) === e1, true, 'copy passes an element through');
go.put(e1, '10', 1);
go.put(e1, 'b', 2);
eq(Object.getOwnPropertySymbols(e1).length, 0, 'no order record on an element');
go.del(e1, '10');
eq(Object.keys(e1), ['b'], 'del on an element');
const usp = new URLSearchParams('a=1');
eq(go.copy(usp) === usp && typeof go.copy(usp).get === 'function', true, 'URLSearchParams keeps its methods');
// a "__proto__" key goes through the ordered builder: an own key, never the prototype
const proto = go.object([['__proto__', { polluted: 1 }], ['10', 1]]);
eq([Object.getPrototypeOf(proto) === Object.prototype, go.keys(proto), ({}).polluted], [true, ['__proto__', '10'], undefined], '__proto__ in a literal');
console.log('ORDER_OK');
`
	cmd := exec.Command(nodeBin, "-")
	cmd.Stdin = strings.NewReader(script)
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "ORDER_OK") {
		t.Fatalf("node: %v\n%s", err, out)
	}
}
