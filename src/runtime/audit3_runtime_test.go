package runtime_test

import (
	"os/exec"
	"strings"
	"testing"

	lynrt "github.com/lynjsx/lyn-go/src/runtime"
)

// Feedback #3 audit: Go semantics helpers (int64, UTF-8 strings, two-value strconv, errors) and the
// browser URL / JSON safety helpers, executed in node.
func TestAudit3GoHelpersAndURLSafety(t *testing.T) {
	nodeBin, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	core, _ := lynrt.Part("lyn")
	goBundle := lynrt.GoFunctionsFor(`__pe.go.i64("+",1,2); __pe.go.i64cmp(1,2); __pe.go.byteAt("a",0); __pe.go.strSlice("a",0,1);
		__pe.go.strconv_Atoi2("1"); __pe.go.strconv_ParseInt2("1"); __pe.go.strconv_ParseFloat2("1"); __pe.go.strconv_ParseBool2("1");`)
	script := `
globalThis.window = globalThis;
globalThis.document = { readyState: 'loading', addEventListener() {}, querySelectorAll: () => [] };
const warnings = [];
console.warn = (...a) => warnings.push(a.join(' '));
` + core + "\n" + goBundle + `
const go = __pe.go;
const eq = (a, b, what) => { if (JSON.stringify(a) !== JSON.stringify(b)) throw new Error(what + ': got ' + JSON.stringify(a) + ', want ' + JSON.stringify(b)); };
const throws = (fn, what) => { try { fn(); } catch (_) { return; } throw new Error(what + ': expected throw'); };

// int64 / uint64
eq(go.i64('+', 9007199254740991, 2), '9007199254740993', 'add past 2^53');
eq(go.i64('+', '9007199254740993', 2), '9007199254740995', 'string operand');
eq(go.i64('-', '9007199254740993', '9007199254740992'), 1, 'back to number');
eq(go.i64('*', 3, 4), 12, 'mul');
eq(go.i64('/', -7, 2), -3, 'trunc div');
eq(go.i64('%', -7, 2), -1, 'mod');
eq(go.i64('/', '18446744073709551615', 5), '3689348814741910323', 'big div');
eq(go.i64('%', '9007199254740993', 10), 3, 'big mod');
eq(go.i64('+', '9223372036854775807', 1), '-9223372036854775808', 'int64 wraps');
eq(go.i64('-u', 0, 1), '18446744073709551615', 'uint64 wraps');
eq(go.i64('+', 1.5, 'x'), 1, 'non-integers truncate');
eq(go.i64('+', 1n, 1), 2, 'bigint operand');
throws(() => go.i64('/', 1, 0), 'div by zero');
throws(() => go.i64('%', '9007199254740993', 0), 'big mod by zero');
eq(go.i64cmp(1, 2), -1, 'cmp'); eq(go.i64cmp(2, 1), 1, 'cmp'); eq(go.i64cmp(2, 2), 0, 'cmp');
eq(go.i64cmp('9007199254740993', 9007199254740992), 1, 'cmp big');
eq(go.i64cmp('10', '9'), 1, 'cmp numeric not lexical');
eq(go.i64cmp('x', 1), -1, 'cmp junk');

// UTF-8 byte semantics
eq(go.byteAt('héllo', 1), 195, 'byteAt multi-byte');
eq(go.byteAt('abc', 2), 99, 'byteAt ascii');
throws(() => go.byteAt('abc', 3), 'byteAt out of range');
eq(go.strSlice('héllo', 0, 3), 'hé', 'strSlice utf8');
eq(go.strSlice('héllo', 1, 2), '\udcc3', 'strSlice splits a rune: the byte, held as a stray (shown as U+FFFD)');
eq(go.strSlice('hello', 1), 'ello', 'strSlice ascii');
eq(go.strSlice('h😀é', 1), '😀é', 'strSlice astral');
eq(go.strSlice('aऄb', 1, 4), 'ऄ', 'strSlice 3-byte');
eq(go.strSlice('é', 0, 1), '\udcc3', 'truncated');
eq(go.add(go.strSlice('é', 0, 1), go.strSlice('é', 1)), 'é', 'the two halves join back into the rune');
eq(go.strSlice(null, 0, 0), '', 'nil string');

// two-value strconv
eq(go.strconv_Atoi2('42'), [42, null], 'Atoi ok');
const [n, e] = go.strconv_Atoi2('4x');
if (n !== 0 || !e || e.Error() !== 'strconv.Atoi: parsing "4x": invalid syntax') throw new Error('Atoi err: ' + (e && e.Error()));
eq(go.strconv_ParseInt2('-7')[0], -7, 'ParseInt');
if (!go.strconv_ParseInt2('')[1]) throw new Error('ParseInt empty');
eq(go.strconv_ParseFloat2('2.5'), [2.5, null], 'ParseFloat');
if (!go.strconv_ParseFloat2('x')[1] || !go.strconv_ParseFloat2(' 1')[1]) throw new Error('ParseFloat err');
eq(go.strconv_ParseFloat2('NaN')[1], null, 'ParseFloat NaN');
eq(go.strconv_ParseBool2('T'), [true, null], 'ParseBool');
eq(go.strconv_ParseBool2('0'), [false, null], 'ParseBool false');
if (!go.strconv_ParseBool2('yes')[1]) throw new Error('ParseBool err');

// errors from server calls keep message/status/data and gain Error()
const se = go.err(Object.assign(new Error('nope'), { status: 409, data: { field: 'x' } }));
if (se.Error() !== 'nope' || se.status !== 409 || se.data.field !== 'x' || Object.keys(se).includes('Error')) throw new Error('err shape');
eq(go.err('plain').Error(), 'plain', 'string error');
eq(go.err(null), null, 'nil error');
eq(go.has({ a: 0 }, 'a'), true, 'has'); eq(go.has({}, 'b'), false, 'has missing'); eq(go.has(null, 'b'), false, 'has nil');
eq(go.entries('hé').map(([i, r]) => i + ':' + r), ['0:104', '1:233'], 'range string');
eq(go.entries(3).map(([i]) => i), [0, 1, 2], 'range int');

// URL sanitisation mirrors lyn.SafeURL
const bad = 'about:invalid#lyn-unsafe-url';
for (const [u, ok] of [['https://x.test/a', true], ['/rel', true], ['?q=1', true], ['#frag', true], ['mailto:a@b', true],
  ['javascript:alert(1)', false], ['JaVa\tScRiPt:x', false], [' vbscript:x', false], ['data:text/html,x', false],
  ['java\u0000script:x', false], ['a:b', true], ['./javascript:x', true]]) {
  if (__lyn.urlIsSafe(u) !== ok) throw new Error('urlIsSafe(' + JSON.stringify(u) + ')');
}
eq(__lyn.safeUrl('javascript:x'), bad, 'safeUrl');
eq(__lyn.safeUrl('/ok'), '/ok', 'safeUrl ok');

// unsafe integers in server JSON stay exact (as strings) with a single warning
const parsed = __lyn.parseJSON('{"id":9007199254740993,"n":5,"f":1.5,"neg":-9007199254740993}', 'demo.X');
eq(parsed, { id: '9007199254740993', n: 5, f: 1.5, neg: '-9007199254740993' }, 'parseJSON');
__lyn.parseJSON('{"id":9007199254740995}', 'demo.X');
if (warnings.length < 1) throw new Error('expected a precision warning');
console.log('AUDIT3_OK');
`
	out, err := exec.Command(nodeBin, "-e", script).CombinedOutput()
	if err != nil || !strings.Contains(string(out), "AUDIT3_OK") {
		t.Fatalf("runtime helper test failed: %v\n%s", err, out)
	}
}
