package runtime_test

import (
	"os/exec"
	"strings"
	"testing"

	lynrt "github.com/lynjsx/lyn-go/src/runtime"
)

// __pe.go.bit runs Go's bitwise operators in the browser with Go's integer widths, executed in node.
func TestGoBitwiseHelper(t *testing.T) {
	nodeBin, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	core, _ := lynrt.Part("lyn")
	goBundle := lynrt.GoFunctionsFor(`__pe.go.bit("&",1,2,"int");`)
	if !strings.Contains(goBundle, "bit") {
		t.Fatalf("go bundle is missing bit:\n%s", goBundle)
	}
	script := `
globalThis.window = globalThis;
globalThis.document = { readyState: 'loading', addEventListener() {}, querySelectorAll: () => [] };
` + core + "\n" + goBundle + `
const go = __pe.go;
const eq = (a, b, what) => { if (JSON.stringify(a) !== JSON.stringify(b)) throw new Error(what + ': got ' + JSON.stringify(a) + ', want ' + JSON.stringify(b)); };
const throws = (fn, what) => { try { fn(); } catch (_) { return; } throw new Error(what + ': expected throw'); };

eq(go.bit('&', 6, 3, 'int'), 2, 'and');
eq(go.bit('|', 6, 3, 'int'), 7, 'or');
eq(go.bit('^', 6, 3, 'int'), 5, 'xor');
eq(go.bit('&^', 6, 3, 'int'), 4, 'and not');
eq(go.bit('&', -1, 255, 'int'), 255, 'negative and');
eq(go.bit('<<', 1, 40, 'int'), 1099511627776, 'shift past 32 bits');
eq(go.bit('<<', 1, 62, 'int64'), '4611686018427387904', 'int64 beyond 2^53 is exact');
eq(go.bit('<<', 1, 63, 'int64'), '-9223372036854775808', 'int64 sign bit');
eq(go.bit('<<', 1, 64, 'int64'), 0, 'shift out');
eq(go.bit('<<', 1, 1000, 'int'), 0, 'huge shift count');
eq(go.bit('>>', -16, 2, 'int'), -4, 'arithmetic right shift');
eq(go.bit('>>', -1, 100, 'int'), -1, 'right shift past width keeps the sign');
eq(go.bit('>>', '18446744073709551615', 60, 'uint64'), 15, 'uint64 right shift');
eq(go.bit('&', '9007199254740993', 1, 'int64'), 1, 'int64 string operand');
eq(go.bit('<<', 200, 1, 'uint8'), 144, 'uint8 wraps');
eq(go.bit('<<', 100, 1, 'int8'), -56, 'int8 wraps');
eq(go.bit('~', 0, 0, 'uint8'), 255, '^uint8(0)');
eq(go.bit('~', 0, 0, 'byte'), 255, '^byte(0)');
eq(go.bit('~', 5, 0, 'int'), -6, '^5');
eq(go.bit('~', 0, 0, 'uint32'), 4294967295, '^uint32(0)');
eq(go.bit('~', 0, 0, 'uint64'), '18446744073709551615', '^uint64(0)');
eq(go.bit('|', 1, 2, 'untyped int'), 3, 'untyped means int');
throws(() => go.bit('<<', 1, -1, 'int'), 'negative shift count panics');
console.log('BIT_OK');
`
	out, err := exec.Command(nodeBin, "-e", script).CombinedOutput()
	if err != nil || !strings.Contains(string(out), "BIT_OK") {
		t.Fatalf("node: %v\n%s", err, out)
	}
}

// go.intval (int(x) conversions) keeps integers beyond ±2^53 exact as decimal strings.
func TestGoIntvalKeepsBigIntegers(t *testing.T) {
	nodeBin, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	core, _ := lynrt.Part("lyn")
	script := `
globalThis.window = globalThis;
globalThis.document = { readyState: 'loading', addEventListener() {}, querySelectorAll: () => [] };
` + core + `
const go = __pe.go;
const eq = (a, b, what) => { if (JSON.stringify(a) !== JSON.stringify(b)) throw new Error(what + ': got ' + JSON.stringify(a) + ', want ' + JSON.stringify(b)); };
eq(go.intval(7.9), 7, 'number');
eq(go.intval(-7.9), -7, 'negative number');
eq(go.intval(2 ** 60), '1152921504606846976', 'unsafe number');
eq(go.intval(Infinity), Infinity, 'infinity unchanged');
eq(go.intval(12n), 12, 'small bigint');
eq(go.intval(1n << 60n), '1152921504606846976', 'big bigint');
eq(go.intval(true), 1, 'bool');
eq(go.intval(' 42abc'), 42, 'numeric prefix');
eq(go.intval('9007199254740993'), '9007199254740993', 'big decimal string');
eq(go.intval('-9007199254740993'), '-9007199254740993', 'negative big string');
eq(go.intval('x'), 0, 'not a number');
console.log('INTVAL_OK');
`
	out, err := exec.Command(nodeBin, "-e", script).CombinedOutput()
	if err != nil || !strings.Contains(string(out), "INTVAL_OK") {
		t.Fatalf("node: %v\n%s", err, out)
	}
}
