package lyn

import (
	"encoding/json"
	"math"
	"os/exec"
	"strconv"
	"strings"
	"testing"

	lynrt "github.com/lynjsx/lyn-go/src/runtime"
)

type seedUser struct {
	Zeta  string `json:"zeta"`
	Alpha int64  `json:"alpha"`
}

// seedKeyCases are call args whose Go key must equal the key the browser computes for the
// same values (after the island payload round trip). Each case is checked in node.
var seedKeyCases = []struct {
	name string
	args []any
	want string
}{
	{"html characters", []any{"<a & b>"}, `["<a & b>"]`},
	{"map keys sorted", []any{map[string]int{"b": 1, "a": 2, "10": 3, "9": 4}}, `[{"10":3,"9":4,"a":2,"b":1}]`},
	{"struct fields sorted", []any{seedUser{Zeta: "z", Alpha: 1}}, `[{"alpha":1,"zeta":"z"}]`},
	{"nested", []any{map[string]any{"y": []any{map[string]int{"d": 1, "c": 2}}, "x": nil}}, `[{"x":null,"y":[{"c":2,"d":1}]}]`},
	{"unsafe int64", []any{int64(9007199254740993), int64(-9007199254740993), uint64(math.MaxUint64)}, `["9007199254740993","-9007199254740993","18446744073709551615"]`},
	{"safe int", []any{9007199254740991, -1, 0}, `[9007199254740991,-1,0]`},
	{"floats", []any{1.5, -0.25, 1e21, 1e20, math.Copysign(0, -1)}, `[1.5,-0.25,"1000000000000000000000","100000000000000000000",0]`},
	{"strings", []any{"q\"\\\n\t\b\f\r\u0001 é 😀  "}, "[\"q\\\"\\\\\\n\\t\\b\\f\\r\\u0001 é 😀  \"]"},
	{"bools", []any{true, false}, `[true,false]`},
}

func TestSeedArgsKeyCanonicalForm(t *testing.T) {
	for _, c := range seedKeyCases {
		got, err := seedArgsKey(c.args)
		if err != nil || got != c.want {
			t.Errorf("%s: seedArgsKey = %s, %v; want %s", c.name, got, err, c.want)
		}
	}
	if _, err := seedArgsKey([]any{func() {}}); err == nil {
		t.Error("expected an error for args JSON can't encode")
	}
	var b strings.Builder
	writeCanonicalJSON(&b, struct{}{}) // types the decoder never produces write nothing
	if b.Len() != 0 {
		t.Errorf("unexpected output %q", b.String())
	}
}

// The browser runtime's call key matches seedArgsKey: a value seeded with the Go key is found by
// __lyn.serverValue for the same args as the browser holds them (no redundant RPC).
func TestSeedArgsKeyMatchesBrowser(t *testing.T) {
	nodeBin, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	core, _ := lynrt.Part("lyn")
	server, _ := lynrt.Part("server")
	var checks strings.Builder
	for i, c := range seedKeyCases {
		key, err := seedArgsKey(c.args)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(c.args)
		keyJSON, _ := json.Marshal("fn:" + key)
		rawJSON, _ := json.Marshal(string(raw))
		// The browser parses args out of the server payload (big integers become strings), and
		// builds objects in its own key order.
		checks.WriteString("check(" + string(keyJSON) + "," + string(rawJSON) + "," + strconv.Itoa(i) + ");\n")
	}
	script := `
globalThis.window = globalThis;
globalThis.document = { readyState: 'loading', addEventListener() {}, querySelectorAll: () => [] };
globalThis.fetch = () => { throw new Error('unexpected RPC: the seeded key was not found'); };
` + core + "\n" + server + `
let mods;
__lyn.extend('probe', ({ modules }) => { mods = modules; });
function check(key, raw, i) {
  const value = 'seeded-' + i;
  mods.server.seed({ [key]: value });
  const args = __lyn.parseJSON(raw);
  const shuffled = JSON.parse(JSON.stringify(args), (k, v) => v && typeof v === 'object' && !Array.isArray(v) ? Object.fromEntries(Object.entries(v).reverse()) : v);
  for (const a of [args, shuffled]) {
    const got = __lyn.serverValue('fn', a, null);
    if (got !== value) throw new Error('case ' + i + ': key ' + key + ' not matched for ' + raw + ' (got ' + got + ')');
  }
}
` + checks.String() + `
console.log('SEED_OK');
`
	out, err := exec.Command(nodeBin, "-e", script).CombinedOutput()
	if err != nil || !strings.Contains(string(out), "SEED_OK") {
		t.Fatalf("node: %v\n%s", err, out)
	}
}
