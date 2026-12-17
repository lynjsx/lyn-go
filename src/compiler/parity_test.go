package compiler

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"math"
	"os"
	"os/exec"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/src/compiler/internal/parity"
	"github.com/lynjsx/lyn-go/src/jsonx"
	lynrt "github.com/lynjsx/lyn-go/src/runtime"
)

// Parity: the same Go code run as Go and, compiled for the browser, as JavaScript in Node must give the same
// results, compared without hiding what JSON hides: each value is listed with its kind (a number, a string, a
// bool) and each object with its keys in their order.
//
//   - TestParityFixtures runs the P functions of internal/parity/fixtures.go both ways: map keys of other types
//     than string (JS object keys are strings), the orders Go defines (lyn.Keys, slices.Sorted(maps.Keys(m)),
//     string ordering), map operations, equality, integer and float arithmetic and formatting.
//   - TestParityJSON sends Go values as the server does (encoding/json, which writes a map's keys sorted as
//     strings and a struct's fields in their order) and checks the browser keeps that order and writes the same
//     JSON back.
//
// A Go map's range order is random, so fixtures that range over one sort or sum what they see; the order a map
// keeps in the browser (insertion order, and the order the server sent) is tested in src/runtime.

// parityKnown lists the differences the browser can't avoid, with the value the browser gives, so that a
// change to either side shows up. docs/browser-code.md#maps-and-numbers documents them.
var parityKnown = map[string]string{
	// fmt's %v writes a float64 the JS way: the browser can't tell 1000000.0 from 1000000
	"PFmtFloat": `[str:"1000000",str:"1e-07",str:"1000000",str:"1000000.0"]`,
	// Go computes with untyped constants exactly; the browser folds number literals, not named constants
	"PNamedConstFloat": `num:0.30000000000000004`,
	// any(1) and any(1.0) are different in Go (int vs float64), the same number in JS
	"PAnyIntFloatEq": `bool:true`,
}

// parityDescribe lists v as the parity test compares it: numbers as markup writes them (strconv.FormatFloat(v,
// 'f', -1, 64) for floats), strings quoted, slices and structs element by element.
func parityDescribe(v reflect.Value) string {
	switch v.Kind() {
	case reflect.Invalid:
		return "nil"
	case reflect.Interface, reflect.Pointer:
		if v.IsNil() {
			return "nil"
		}
		return parityDescribe(v.Elem())
	case reflect.Bool:
		return "bool:" + strconv.FormatBool(v.Bool())
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		if n := v.Int(); n > 1<<53-1 || n < -(1<<53-1) {
			return "str:" + strconv.Quote(strconv.FormatInt(n, 10)) // as the browser holds it: exact decimal digits
		}
		return "num:" + strconv.FormatInt(v.Int(), 10)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		if n := v.Uint(); n > 1<<53-1 {
			return "str:" + strconv.Quote(strconv.FormatUint(n, 10))
		}
		return "num:" + strconv.FormatUint(v.Uint(), 10)
	case reflect.Float32, reflect.Float64:
		f := v.Float()
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return "num:" + fmt.Sprint(f)
		}
		return "num:" + strconv.FormatFloat(f, 'f', -1, 64)
	case reflect.String:
		var b bytes.Buffer
		enc := json.NewEncoder(&b) // as JSON.stringify writes it: no HTML escaping
		enc.SetEscapeHTML(false)
		// each invalid byte as U+FFFD, written as the character itself: Go 1.25 and older escape a replaced byte as \ufffd
		_ = enc.Encode(string([]rune(v.String())))
		return "str:" + strings.TrimSuffix(b.String(), "\n")
	case reflect.Slice, reflect.Array:
		if v.Kind() == reflect.Slice && v.IsNil() {
			return "nil"
		}
		parts := make([]string, v.Len())
		for i := range parts {
			parts[i] = parityDescribe(v.Index(i))
		}
		return "[" + strings.Join(parts, ",") + "]"
	case reflect.Struct:
		var parts []string
		for i := 0; i < v.NumField(); i++ {
			name := v.Type().Field(i).Tag.Get("json")
			parts = append(parts, strconv.Quote(name)+":"+parityDescribe(v.Field(i)))
		}
		return "{" + strings.Join(parts, ",") + "}"
	}
	return "unsupported:" + v.Kind().String() // (a fixture returning a map: Go's order is random)
}

// parityJS is the JS side of parityDescribe, and a runner for the compiled fixtures and the JSON cases.
const parityJS = `
const go = __pe.go;
const keysOf = (o) => (go.ownKeys ? go.ownKeys(o) : Object.keys(o));
const describe = (v) => {
  if (v === null || v === undefined) return 'nil';
  if (typeof v === 'boolean') return 'bool:' + v;
  if (typeof v === 'number') return 'num:' + go.strval(v);
  // (an integer beyond ±2^53 is its decimal string; a stray byte of a cut character is U+FFFD, as the server reads it)
  if (typeof v === 'string') return 'str:' + JSON.stringify(v.replace(/[\udc80-\udcff]/gu, '\ufffd'));
  if (Array.isArray(v)) return '[' + v.map(describe).join(',') + ']';
  if (typeof v === 'object') return '{' + keysOf(v).map((k) => JSON.stringify(k) + ':' + describe(v[k])).join(',') + '}';
  return 'unsupported:' + typeof v;
};
const out = {};
for (const [name, args] of FIXTURES) {
  const fn = __pe.fn['demo_' + name];
  if (typeof fn !== 'function') { out[name] = 'missing: not compiled'; continue; }
  try {
    out[name] = describe(fn(...args.map((a) => __lyn.parseJSON(a))));
  } catch (err) {
    out[name] = 'panic: ' + (err && err.message);
  }
}
// JSON as the server sends it: every object's keys, in order, and the JSON written back
const listKeys = (v, path, acc) => {
  if (v !== null && typeof v === 'object') {
    if (Array.isArray(v)) v.forEach((x, i) => listKeys(x, path + '/' + i, acc));
    else for (const k of keysOf(v)) { acc.push(path + ':' + JSON.stringify(k)); listKeys(v[k], path + '/' + k, acc); }
  }
  return acc;
};
const json = {};
for (const [name, text] of JSONCASES) {
  try {
    const v = __lyn.parseJSON(text);
    json[name] = { keys: listKeys(v, '', []), back: (go.json || JSON.stringify)(v) };
  } catch (err) {
    json[name] = { keys: ['panic: ' + err.message], back: '' };
  }
}
console.log('PARITY:' + JSON.stringify({ out, json }));
`

// parityFixtureSources returns, from fixtures.go, its import block, its type declarations and each function's
// source with its parameter list.
func parityFixtureSources(t *testing.T) (imports, types string, funcs map[string]*ast.FuncDecl, src []byte, fset *token.FileSet) {
	t.Helper()
	src, err := os.ReadFile("internal/parity/fixtures.go")
	if err != nil {
		t.Fatal(err)
	}
	fset = token.NewFileSet()
	file, err := parser.ParseFile(fset, "fixtures.go", src, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	text := func(n ast.Node) string {
		return string(src[fset.Position(n.Pos()).Offset:fset.Position(n.End()).Offset])
	}
	funcs = map[string]*ast.FuncDecl{}
	for _, d := range file.Decls {
		switch d := d.(type) {
		case *ast.GenDecl:
			if d.Tok == token.IMPORT {
				imports = text(d)
			} else if d.Tok == token.TYPE {
				types += text(d) + "\n\n"
			}
		case *ast.FuncDecl:
			funcs[d.Name.Name] = d
		}
	}
	return imports, types, funcs, src, fset
}

func TestParityFixtures(t *testing.T) {
	nodeBin, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	imports, types, funcs, src, fset := parityFixtureSources(t)
	listed := map[string]bool{}
	for _, c := range parity.Cases {
		listed[c.Name] = true
	}
	for name := range funcs {
		if strings.HasPrefix(name, "P") && !listed[name] {
			t.Errorf("fixture %s is missing from parity.Cases", name)
		}
	}

	// Each fixture compiled on its own (one the browser can't compile fails alone), called from reactive
	// markup so that it is compiled to a browser helper (__pe.fn.demo_<name>)
	var js strings.Builder
	var fixtures []string
	want := map[string]string{}
	compileErr := map[string]string{}
	for _, c := range parity.Cases {
		fd := funcs[c.Name]
		if fd == nil {
			t.Fatalf("parity.Cases lists %s, which fixtures.go doesn't define", c.Name)
		}
		var params, args []string
		for _, f := range fd.Type.Params.List {
			typ := string(src[fset.Position(f.Type.Pos()).Offset:fset.Position(f.Type.End()).Offset])
			for range f.Names {
				name := fmt.Sprintf("a%d", len(params))
				params = append(params, name+" "+typ)
				args = append(args, name)
			}
		}
		body := string(src[fset.Position(fd.Pos()).Offset:fset.Position(fd.End()).Offset])
		file := "package demo\n\n" + imports + "\n\nvar _ = fmt.Sprint\nvar _ = maps.Keys[map[int]int]\nvar _ = slices.Sort[[]int]\nvar _ = strconv.Itoa\nvar _ = strings.Join\nvar _ = math.Abs\nvar _ = url.PathEscape\nvar _ = utf8.RuneCountInString\n\n" + types + body + "\n\n" +
			"func Demo(" + strings.Join(params, ", ") + ") lyn.Node {\n\tn := lyn.State(0)\n\treturn <p onClick={() => n++}>{fmt.Sprint(n, " + c.Name + "(" + strings.Join(args, ", ") + "))}</p>\n}\n"
		cf, err := CompileSingleFile("parity.lyng", "demo", file)
		if err != nil || cf == nil {
			compileErr[c.Name] = fmt.Sprint(err)
			continue
		}
		for _, part := range cf.ComponentJS {
			js.WriteString(part)
			js.WriteByte('\n')
		}
		// the arguments as the server sends them
		jsonArgs := make([]string, len(c.Args))
		in := make([]reflect.Value, len(c.Args))
		for i, a := range c.Args {
			b, err := jsonx.Marshal(a) // as the server sends state, props and RPC results
			if err != nil {
				t.Fatal(err)
			}
			jsonArgs[i] = strconv.Quote(string(b))
			in[i] = reflect.ValueOf(a)
		}
		fixtures = append(fixtures, "["+strconv.Quote(c.Name)+",["+strings.Join(jsonArgs, ",")+"]]")
		res := reflect.ValueOf(c.Fn).Call(in)
		want[c.Name] = parityDescribe(res[0])
	}

	jsonWant := map[string]parityJSONWant{}
	var jsonCases []string
	for _, c := range parityJSONValues {
		text, err := jsonx.Marshal(c.v) // as lyn.RenderContext.FinishIsland and the RPC handler write it
		if err != nil {
			t.Fatal(err)
		}
		jsonWant[c.name] = parityJSONWant{keys: parityJSONKeys(t, text), back: string(text)}
		jsonCases = append(jsonCases, "["+strconv.Quote(c.name)+","+strconv.Quote(string(text))+"]")
	}

	out := parityRun(t, nodeBin, js.String(), "const FIXTURES = ["+strings.Join(fixtures, ",")+"];\nconst JSONCASES = ["+strings.Join(jsonCases, ",")+"];\n")

	failed := 0
	for _, c := range parity.Cases {
		got, ok := out.Out[c.Name]
		if e, bad := compileErr[c.Name]; bad {
			got, ok = "compile error: "+e, true
		}
		if !ok {
			got = "missing"
		}
		exp := want[c.Name]
		if known, isKnown := parityKnown[c.Name]; isKnown {
			if got != known {
				failed++
				t.Errorf("parity %s: a known difference changed: browser gives %s, documented %s (Go: %s)", c.Name, got, known, exp)
			}
			continue
		}
		if got != exp {
			failed++
			t.Errorf("parity %s:\n  go:      %s\n  browser: %s", c.Name, exp, got)
		}
	}
	for _, c := range parityJSONValues {
		got, exp := out.JSON[c.name], jsonWant[c.name]
		if strings.Join(got.Keys, " ") != strings.Join(exp.keys, " ") {
			failed++
			t.Errorf("parity JSON %s, keys in order:\n  go:      %s\n  browser: %s", c.name, strings.Join(exp.keys, " "), strings.Join(got.Keys, " "))
		}
		if got.Back != exp.back {
			failed++
			t.Errorf("parity JSON %s, written back:\n  go:      %s\n  browser: %s", c.name, exp.back, got.Back)
		}
	}
	t.Logf("parity: %d fixtures and %d JSON cases (%d checks), %d failed", len(parity.Cases), len(parityJSONValues), len(parity.Cases)+2*len(parityJSONValues), failed)
}

type parityJSONWant struct {
	keys []string
	back string
}

type parityResult struct {
	Out  map[string]string
	JSON map[string]struct {
		Keys []string
		Back string
	}
}

func parityRun(t *testing.T, nodeBin, js, data string) parityResult {
	t.Helper()
	core, _ := lynrt.Part("lyn")
	script := "globalThis.window = globalThis;\nglobalThis.document = { readyState: 'loading', addEventListener() {}, querySelectorAll: () => [] };\n" +
		core + "\n" + lynrt.InlinePrelude(js) + "\n" + js + "\n" + data + parityJS
	cmd := exec.Command(nodeBin, "-")
	cmd.Stdin = strings.NewReader(script)
	b, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, b)
	}
	i := bytes.Index(b, []byte("PARITY:"))
	if i < 0 {
		t.Fatalf("node printed no result:\n%s", b)
	}
	line := b[i+len("PARITY:"):]
	if j := bytes.IndexByte(line, '\n'); j >= 0 {
		line = line[:j]
	}
	var res parityResult
	if err := json.Unmarshal(line, &res); err != nil {
		t.Fatalf("node result: %v\n%s", err, line)
	}
	return res
}

// parityJSONKeys lists every object's keys in the order text has them ("<path>:<key>"), as parityJS does.
func parityJSONKeys(t *testing.T, text []byte) []string {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(text))
	dec.UseNumber()
	var acc []string
	var walk func(path string)
	walk = func(path string) {
		tok, err := dec.Token()
		if err != nil {
			t.Fatal(err)
		}
		switch tok {
		case json.Delim('{'):
			for dec.More() {
				k, _ := dec.Token()
				b, _ := json.Marshal(k.(string))
				acc = append(acc, path+":"+string(b))
				walk(path + "/" + k.(string))
			}
			_, _ = dec.Token()
		case json.Delim('['):
			for i := 0; dec.More(); i++ {
				walk(path + "/" + strconv.Itoa(i))
			}
			_, _ = dec.Token()
		}
	}
	walk("")
	return acc
}

type parityRow struct {
	ID    int            `json:"id"`
	Score map[int]int    `json:"score"`
	Tags  map[string]any `json:"tags"`
}

// parityJSONValues are values the server sends to the browser (island state and props, RPC results, live
// events), written by encoding/json: a map's keys sorted as strings ("10" before "2"), a struct's fields in
// their order. JSON.parse would list integer-like keys first.
var parityJSONValues = []struct {
	name string
	v    any
}{
	{"string keys, some integer-like", map[string]int{"b": 1, "10": 2, "2": 3, "a": 4}},
	{"int keys", map[int]string{10: "a", 2: "b", -1: "c", 0: "d"}},
	{"struct fields named like integers", struct {
		B   int `json:"b"`
		Ten int `json:"10"`
		A   int `json:"a"`
		Two int `json:"2"`
	}{1, 2, 3, 4}},
	{"nested maps and slices", map[string]any{
		"rows": []parityRow{{ID: 1, Score: map[int]int{30: 1, 4: 2}, Tags: map[string]any{"z": true, "3": "x"}}},
		"by":   map[string]map[int]bool{"x": {20: true, 3: false}},
	}},
	{"array index boundary", map[int64]string{4294967294: "a", 4294967295: "b", 10: "c", 9: "e", 9007199254740993: "d"}},
	{"zero and leading zeros", map[string]int{"0": 1, "00": 2, "01": 3, "1": 4, "-1": 5}},
	{"marker-like keys", map[string]int{"\u0000x": 1, "5": 2, "\u0000": 3, "\u00007": 4}},
	{"__proto__ next to integer keys", map[string]int{"__proto__": 1, "70": 2, "8": 3, "a": 4}},
	{"strings that look like keys", map[string]string{"a": `"10": x`, "9": `\"`, `b\"`: `"3":`}},
	{"island payload", struct {
		Component string         `json:"component"`
		State     map[string]any `json:"state"`
		Props     map[string]any `json:"props"`
	}{"demo.Demo", map[string]any{"counts": map[int]int{3: 1, 12: 2}, "names": map[string]string{"20": "x", "b": "y", "100": "z"}}, map[string]any{"ids": map[uint]bool{7: true, 70: true}}}},
}

// Map literals stay plain JS object literals when JS keeps their keys in order, and are built in order
// (__pe.go.object) otherwise: integer-like keys after others or descending, computed keys, and "__proto__",
// which in an object literal would set the prototype. Map element writes go through __pe.go.put.
func TestMapLiteralEmission(t *testing.T) {
	js := a3MustJS(t, `func Lits(k string) int {
	a := map[string]int{"x": 1, "y": 2}
	b := map[int]string{1: "a", 2: "b"}
	c := map[string]int{"b": 1, "10": 2}
	d := map[int]string{10: "a", 2: "b"}
	e := map[string]int{"__proto__": 1}
	f := map[string]int{k: 1}
	a["z"] = 3
	a["z"] += 2
	b[7] = "c"
	return len(a) + len(b) + len(c) + len(d) + len(e) + len(f)
}

func Demo() lyn.Node {
	n := lyn.State(0)
	return <p onClick={(e) => { if e.target == e.currentTarget { n++ } }}>{n + Lits("q")}</p>
}
`,
		`let a={"x":1,"y":2}`,
		`let b={[1]:"a",[2]:"b"}`,
		`let c=__pe.go.object([["b",1],["10",2]])`,
		`let d=__pe.go.object([[10,"a"],[2,"b"]])`,
		`let e=__pe.go.object([[__pe.go.k("__proto__"),1]])`,
		`let f=__pe.go.object([[__pe.go.k(k),1]])`,
		`__pe.go.put(a,"z",3)`,
		`__pe.go.put(a,"z",__pe.go.i64("+",(a["z"]??0),2))`,
		`__pe.go.put(b,7,"c")`,
		`__pe.go.eq(e.target,e.currentTarget)`)
	runCompiledJS(t, js, `
const f = __pe.fn;
eq(f.demo_Lits("q"), 12, "lengths");
eq(({}).polluted, undefined, "no pollution");`)
}
