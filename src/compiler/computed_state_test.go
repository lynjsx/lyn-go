package compiler

import (
	"encoding/base64"
	"encoding/json"
	"regexp"
	"strings"
	"testing"
)

func compileComputed(t *testing.T, body string) (*CompiledFile, string) {
	t.Helper()
	cf, err := CompileSingleFile("ui/pages/index.lyng", "app/ui/pages", "package pages\n\nimport \"github.com/lynjsx/lyn-go/lyn\"\n\nfunc Index(admin bool) lyn.Node {\n"+body+"\n}\n")
	if cf == nil {
		return nil, err.Error()
	}
	var msgs []string
	if err != nil {
		msgs = append(msgs, err.Error())
	}
	for _, e := range cf.Errors {
		msgs = append(msgs, e.Error())
	}
	return cf, strings.Join(msgs, "\n")
}

const computedMarkup = `	return (
		<section>
			<p>{level}</p>
			<button onClick={() => count++}>{count}</button>
		</section>
	)`

// A state variable assigned in the body is computed: it compiles to what the plain local compiles to.
func TestComputedState(t *testing.T) {
	for name, tc := range map[string]struct{ state, plain string }{
		"if/else": {
			"	count := lyn.State(0)\n	level := lyn.State(\"low\")\n	if count > 2 {\n		level = \"high\"\n	} else {\n		level = \"low\"\n	}\n",
			"	count := lyn.State(0)\n	level :=           \"low\" \n	if count > 2 {\n		level = \"high\"\n	} else {\n		level = \"low\"\n	}\n"},
		"keeps its first value": {
			"	count := lyn.State(0)\n	level := state(\"low\")\n	if count > 2 {\n		level = \"high\"\n	}\n",
			"	count := lyn.State(0)\n	level :=       \"low\" \n	if count > 2 {\n		level = \"high\"\n	}\n"},
		"explicit type": {
			"	count := lyn.State(0)\n	level := lyn.State[float64](1)\n	level = float64(count) * 2\n",
			"	count := lyn.State(0)\n	level :=          (float64)(1)\n	level = float64(count) * 2\n"},
	} {
		a, errs := compileComputed(t, tc.state+computedMarkup)
		if errs != "" {
			t.Errorf("%s: %s", name, errs)
			continue
		}
		b, errs := compileComputed(t, tc.plain+computedMarkup)
		if errs != "" {
			t.Fatalf("%s, plain: %s", name, errs)
		}
		js := a.ComponentJS["app/ui/pages.Index"]
		if js != b.ComponentJS["app/ui/pages.Index"] {
			t.Errorf("%s: differs from the plain local:\n%s", name, js)
		}
		if !strings.Contains(js, "__D") {
			t.Errorf("%s: the browser does not recompute it:\n%s", name, js)
		}
	}
}

// Without a dependency on state it stays a value of the server.
func TestComputedStateWithoutDependency(t *testing.T) {
	cf, errs := compileComputed(t, "	count := lyn.State(0)\n	level := lyn.State(\"user\")\n	if admin {\n		level = \"admin\"\n	}\n"+computedMarkup)
	if errs != "" {
		t.Fatal(errs)
	}
	if js := cf.ComponentJS["app/ui/pages.Index"]; strings.Contains(js, "level") || strings.Contains(js, "__D") {
		t.Errorf("the browser got it:\n%s", js)
	}
}

func TestComputedStateErrors(t *testing.T) {
	const both = "computed in the component body and also changed in an event handler"
	for name, tc := range map[string]struct{ body, want string }{
		"a local handler changes it": {
			"	count := lyn.State(0)\n	level := lyn.State(1)\n	level = count\n	reset := func() { level = 0 }\n	return <button onClick={reset}>{level}</button>", both},
		"an inline handler changes it": {
			"	count := lyn.State(0)\n	level := lyn.State(1)\n	level = count\n	return <button onClick={() => level++}>{level}</button>", both},
		"context": {
			"	count := lyn.Context(\"n\", 0)\n	count = 2\n	return <button onClick={() => count++}>{count}</button>", "can only be modified inside an event handler"},
	} {
		if _, errs := compileComputed(t, tc.body); !strings.Contains(errs, tc.want) {
			t.Errorf("%s: got %q", name, errs)
		}
	}
	// A variable of its own, with the same name, is not the state.
	if _, errs := compileComputed(t, "	count := lyn.State(0)\n	level := lyn.State(1)\n	level = count\n	h := func() {\n		level := 3\n		level = 4\n		count = level\n	}\n	return <button onClick={h}>{level}</button>"); errs != "" {
		t.Errorf("shadowed: %s", errs)
	}
}

// Breakpoints: a handler's statement maps to the line it is written on, and shares no line with code that runs while
// the page loads.
func TestHandlerBreakpointLines(t *testing.T) {
	cf, errs := compileComputed(t, "	count := lyn.State(0)\n	level := lyn.State(\"low\")\n	add := func() {\n		count = count + 1\n	}\n	if count > 2 {\n		level = \"high\"\n	}\n	return (\n		<p>\n			{level}\n			<button onClick={add}>{count}</button>\n		</p>\n	)")
	if errs != "" {
		t.Fatal(errs)
	}
	js := cf.DebugJS["app/ui/pages.Index"]
	m := regexp.MustCompile(`base64,([A-Za-z0-9+/=]+)`).FindStringSubmatch(js)
	raw, err := base64.StdEncoding.DecodeString(m[1])
	if err != nil {
		t.Fatal(err)
	}
	var sm struct{ Mappings string }
	if err := json.Unmarshal(raw, &sm); err != nil {
		t.Fatal(err)
	}
	gen, src, found := strings.Split(js, "\n"), 0, false
	for i, line := range strings.Split(sm.Mappings, ";") {
		for _, seg := range strings.Split(line, ",") {
			if f := decodeVLQ(seg); len(f) >= 4 {
				src += f[2]
				if src+1 == 9 { // count = count + 1
					found = true
					if !strings.HasPrefix(gen[i], "__s.count") || strings.Contains(gen[i], "register") || strings.Contains(gen[i], "})()") || strings.Contains(gen[i], "texts:") {
						t.Errorf("line 9 maps to %q", gen[i])
					}
				}
			}
		}
	}
	if !found {
		t.Errorf("no mapping for the handler:\n%s\n%s", sm.Mappings, js)
	}
}

func decodeVLQ(seg string) (out []int) {
	shift, val := 0, 0
	for i := 0; i < len(seg); i++ {
		d := strings.IndexByte(vlqChars, seg[i])
		val += (d & 31) << shift
		if d&32 != 0 {
			shift += 5
			continue
		}
		if val&1 != 0 {
			out = append(out, -(val >> 1))
		} else {
			out = append(out, val>>1)
		}
		shift, val = 0, 0
	}
	return out
}
