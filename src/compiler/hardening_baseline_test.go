package compiler

import (
	"strings"
	"testing"
)

// Regression tests for the cross-port hardening baseline (H-25, H-26).

// H-25: inline event-handler (lower-case on*) and srcdoc attributes are never bound from data.
func TestHardeningDataBoundUnsafeAttrsRejected(t *testing.T) {
	a3MustErr(t, "func Demo(x string) lyn.Node {\n\treturn <a onmouseover={x}>d</a>\n}\n",
		"attribute onmouseover cannot be bound to an expression")
	a3MustErr(t, "func Demo(x string) lyn.Node {\n\treturn <iframe srcdoc={x}></iframe>\n}\n",
		"attribute srcdoc cannot be bound to an expression")
	a3MustErr(t, "func Demo() lyn.Node {\n\tn := lyn.State(\"\")\n\treturn <iframe srcDoc={n}></iframe>\n}\n",
		"cannot be bound to an expression")

	// Browser-rendered (reactive block) JSX is checked too.
	a3MustErr(t, "func Demo() lyn.Node {\n\titems := lyn.State([]string{\"a\"})\n\treturn <ul>{lyn.Map(items, func(s string) lyn.Node { return <li onclick={s}>{s}</li> })}</ul>\n}\n",
		"cannot be bound to an expression")

	// Static values and compiled PascalCase handlers keep working.
	_, cf, err := a3Compile(t, "func Demo() lyn.Node {\n\tn := lyn.State(0)\n\treturn <div><button onclick=\"go()\">s</button><iframe srcdoc=\"<b>hi</b>\"></iframe><button onClick={() => n++}>{n}</button></div>\n}\n")
	if err != nil {
		t.Fatalf("static on*/srcdoc must still compile: %v", err)
	}
	if !strings.Contains(cf.GoCode, `Name: "onclick", Value: "go()"`) || !strings.Contains(cf.GoCode, `Name: "srcdoc", Value: "<b>hi</b>"`) {
		t.Fatalf("static attributes missing from generated Go:\n%s", cf.GoCode)
	}
}

// H-26: map index keys go through __pe.go.k so "__proto__" cannot reach Object.prototype.
func TestHardeningMapKeysGuardedAgainstPrototypePollution(t *testing.T) {
	js := a3MustJS(t, `func Demo() lyn.Node {
	m := lyn.State(map[string]map[string]string{})
	k := lyn.State("")
	k2 := lyn.State("")
	return <div>
		<button onClick={() => { m[k][k2] = "x" }}>a</button>
		<button onClick={() => { v, ok := m[k]; _ = v; _ = ok }}>b</button>
		<p>{m[k][k2]}</p>
	</div>
}
`, "__pe.go.put(__s.m[__pe.go.k(__s.k)],__pe.go.k(__s.k2),\"x\")", "__pe.go.has(")
	if strings.Count(js, "__pe.go.k(") < 5 {
		t.Fatalf("expected every map key read/write to be guarded:\n%s", js)
	}

	// Integer indexes and safe string literals are emitted unchanged.
	js = a3MustJS(t, `func Demo(items []string) lyn.Node {
	list := lyn.State([]string{"a"})
	m := lyn.State(map[string]int{})
	i := lyn.State(0)
	return <div>
		<button onClick={() => { list[i] = "b"; list[0] = "c"; m["count"] = 1 }}>a</button>
	</div>
}
`, "__s.list[__s.i]=\"b\"", "__s.list[0]=\"c\"", "__pe.go.put(__s.m,\"count\",1)")
	if strings.Contains(js, "__pe.go.k(") {
		t.Fatalf("integer/literal keys must not be wrapped:\n%s", js)
	}

	// A literal "__proto__" key is still wrapped.
	a3MustJS(t, `func Demo() lyn.Node {
	m := lyn.State(map[string]int{})
	return <button onClick={() => { m["__proto__"] = 1 }}>a</button>
}
`, "__pe.go.k(\"__proto__\")")
}
