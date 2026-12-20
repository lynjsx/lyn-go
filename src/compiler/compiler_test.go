package compiler_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/src/compiler"
	lynrt "github.com/lynjsx/lyn-go/src/runtime"
)

func TestJSXParserHandlesGoOperatorsAndChannels(t *testing.T) {
	src := `package demo

import "github.com/lynjsx/lyn-go/lyn"

func Demo(ch <-chan int, a, b int) lyn.Node {
	less := a < b
	v := <-ch
	_ = less
	return (
		<div class="box">
			<p>Val: {v}</p>
			<>{a < b ? <span>lt</span> : <span>ge</span>}</>
		</div>
	)
}
`
	cf, err := compiler.CompileSingleFile("demo.lyng", "demo", src)
	if err != nil {
		t.Fatalf("expected clean compile, got error: %v", err)
	}
	if !strings.Contains(cf.GoCode, "less := a < b") || !strings.Contains(cf.GoCode, "v := <-ch") {
		t.Fatalf("Go comparison/channel syntax was mangled:\n%s", cf.GoCode)
	}
	if len(cf.ComponentJS) != 0 {
		t.Fatalf("static component should emit 0 bytes of JS, got: %v", cf.ComponentJS)
	}
}

func TestCompilerReactivityAndRPC(t *testing.T) {
	src := `package shop

import (
	"fmt"
	"github.com/lynjsx/lyn-go/lyn"
)

func AddItem(sku string, qty int) (int, error) {
	return qty, nil
}

func Card(sku string, name string, price float64) lyn.Node {
	qty := lyn.State(1)
	cart := lyn.Context("cart", map[string]int{})
	total := float64(qty) * price

	return (
		<article>
			<h2>{name}</h2>
			<p>{qty} × {fmt.Sprintf("%.2f", price)} = <b>{fmt.Sprintf("%.2f", total)}</b></p>
			<button onClick={() => qty = max(1, qty - 1)}>-</button>
			<button onClick={() => qty++}>+</button>
			<button onClick={() => cart[sku] = AddItem(sku, qty)}>Add</button>
			<p>{cart[sku] > 0 ? fmt.Sprintf("%d in cart", cart[sku]) : ""}</p>
		</article>
	)
}
`
	cf, err := compiler.CompileSingleFile("card.lyng", "shop", src)
	if err != nil {
		t.Fatalf("compile failed: %v", err)
	}
	js := cf.ComponentJS["shop.Card"]
	if js == "" {
		t.Fatalf("expected component JS for shop.Card")
	}
	for _, want := range []string{
		`__lyn.register("shop.Card"`,
		`__pe.go.max(1,__pe.go.i64("-",__s.qty,1))`,
		`await window.__lyn.callServer("shop.AddItem",[__p.sku,__s.qty])`,
		`(__s.cart[__pe.go.k(__p.sku)]??0)`,
		`context:{"cart":"cart"}`,
		`__pe.go.fmt_Sprintf`,
	} {
		if !strings.Contains(js, want) {
			t.Errorf("expected JS to contain %q, got:\n%s", want, js)
		}
	}

	// Verify captured props omit static `name` and include `sku` and `price`
	if strings.Contains(cf.GoCode, `"name": name`) {
		t.Errorf("static prop 'name' should not be captured into island props JSON")
	}
	if !strings.Contains(cf.GoCode, `"price": price`) || !strings.Contains(cf.GoCode, `"sku": sku`) {
		t.Errorf("expected 'price' and 'sku' to be captured:\n%s", cf.GoCode)
	}
	if !strings.Contains(cf.GoCode, `lyn.RegisterServerFunc("shop.AddItem"`) {
		t.Errorf("expected AddItem RPC registration in init():\n%s", cf.GoCode)
	}

	// Verify Debug JS includes valid Source Map v3
	dbg := cf.DebugJS["shop.Card"]
	if !strings.Contains(dbg, "//# sourceURL=lyn:///card.lyng") || !strings.Contains(dbg, "//# sourceMappingURL=data:application/json;charset=utf-8;base64,") {
		t.Errorf("expected source map in DebugJS:\n%s", dbg)
	}

	// Execute generated JS + embedded browser runtime in Node (if node is installed) to verify syntax & Go stdlib behavior
	if nodeBin, err := exec.LookPath("node"); err == nil {
		core, _ := lynrt.Part("lyn")
		prelude := lynrt.InlinePrelude(js)
		script := "globalThis.window = globalThis;\n" + core + "\n" + prelude + "\n" + js + "\n" + `
const out = __pe.go.fmt_Sprintf("%.2f", 12.5);
if (out !== "12.50") throw new Error("fmt_Sprintf mismatch: " + out);
if (__pe.go.max(1, 5) !== 5) throw new Error("max mismatch");
console.log("NODE_JS_OK");
`
		out, err := exec.Command(nodeBin, "-e", script).CombinedOutput()
		if err != nil || !strings.Contains(string(out), "NODE_JS_OK") {
			t.Fatalf("Node.js runtime execution failed: %v\n%s", err, string(out))
		}
	}
}

func TestCompilerDiagnostics(t *testing.T) {
	t.Run("misplaced state inside if", func(t *testing.T) {
		src := `package p
import "github.com/lynjsx/lyn-go/lyn"
func Bad(flag bool) lyn.Node {
	if flag {
		x := lyn.State(0)
		_ = x
	}
	return <div/>
}
`
		cf, _ := compiler.CompileSingleFile("bad.lyng", "p", src)
		if len(cf.Errors) == 0 || !strings.Contains(cf.Errors[0].Message, "top level") {
			t.Fatalf("expected top-level state error, got: %v", cf.Errors)
		}
	})

	t.Run("shared state mutation outside handler", func(t *testing.T) {
		src := `package p
import "github.com/lynjsx/lyn-go/lyn"
func Bad() lyn.Node {
	x := lyn.Context("x", 0)
	x++
	return <div>{x}</div>
}
`
		cf, _ := compiler.CompileSingleFile("bad.lyng", "p", src)
		if len(cf.Errors) == 0 || !strings.Contains(cf.Errors[0].Message, "event handler") {
			t.Fatalf("expected state mutation error, got: %v", cf.Errors)
		}
	})

	t.Run("unknown prop typo suggestion and missing required prop", func(t *testing.T) {
		src := `package p
import "github.com/lynjsx/lyn-go/lyn"
func Card(title string, count int) lyn.Node {
	return <div>{title}: {count}</div>
}
func App() lyn.Node {
	return <Card titel="Hello" />
}
`
		cf, _ := compiler.CompileSingleFile("props.lyng", "p", src)
		if len(cf.Errors) < 2 {
			t.Fatalf("expected unknown prop + missing prop errors, got: %v", cf.Errors)
		}
		var lines []string
		for _, e := range cf.Errors {
			lines = append(lines, e.Error())
		}
		joined := strings.Join(lines, "\n")
		if !strings.Contains(joined, `Did you mean "title"?`) {
			t.Errorf("expected Levenshtein typo suggestion, got:\n%s", joined)
		}
		if !strings.Contains(joined, `missing required prop "count"`) {
			t.Errorf("expected missing prop error, got:\n%s", joined)
		}
	})

	t.Run("html attr with children rejected", func(t *testing.T) {
		src := `package p
import "github.com/lynjsx/lyn-go/lyn"
func Bad(s string) lyn.Node {
	return <div html={s}><p>bad</p></div>
}
`
		_, err := compiler.CompileSingleFile("bad.lyng", "p", src)
		if err == nil || !strings.Contains(err.Error(), "cannot also have children") {
			t.Fatalf("expected html+children error, got: %v", err)
		}
	})
}

func TestCompileExampleSiteProject(t *testing.T) {
	siteDir := filepath.Join("..", "..", "examples", "site")
	res, err := compiler.CompileProject(siteDir, false)
	if err != nil {
		t.Fatalf("examples/site compile failed: %v (errors: %v)", err, res.Errors)
	}
	if len(res.Pages) != 4 {
		t.Errorf("expected 4 pages, got %d", len(res.Pages))
	}
	epPatterns := map[string]bool{}
	for _, ep := range res.Endpoints {
		epPatterns[ep.Method+" "+ep.Pattern] = true
	}
	for _, want := range []string{
		"GET /api/catalog",
		"GET /api/admin/stats",
		"GET /api/admin/chart",
		"GET /api/admin/products",
		"POST /api/admin/products",
		"POST /api/admin/products/import",
	} {
		if !epPatterns[want] {
			t.Errorf("expected endpoint %q, got %+v", want, epPatterns)
		}
	}
	var rpcNames []string
	for _, fn := range res.RPCFuncs {
		rpcNames = append(rpcNames, fn.Name)
	}
	if got := strings.Join(rpcNames, ","); got != "AddToCart,QuoteDelivery" && got != "QuoteDelivery,AddToCart" {
		t.Errorf("expected the server functions AddToCart and QuoteDelivery, got %s", got)
	}
	if res.NotFound == nil {
		t.Errorf("expected NotFound page to be discovered")
	}
}

func TestOverlayKeepsSourceTreeClean(t *testing.T) {
	tmp := t.TempDir()
	uiDir := filepath.Join(tmp, "ui", "pages")
	if err := os.MkdirAll(uiDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(tmp, "go.mod"), []byte("module cleanapp\n\ngo 1.24\n"), 0o644)
	_ = os.WriteFile(filepath.Join(tmp, "lyn.json"), []byte(`{"sources":{"ui":""},"cache":".lyn-cache","navigation":"spa"}`), 0o644)
	_ = os.WriteFile(filepath.Join(uiDir, "index.lyng"), []byte(`package pages
import "github.com/lynjsx/lyn-go/lyn"
func Index() lyn.Node {
	return <h1>Clean</h1>
}
`), 0o644)

	res, err := compiler.CompileProject(tmp, true)
	if err != nil {
		t.Fatalf("CompileProject failed: %v", err)
	}

	// Verify ZERO *_lyn.go or lyn_app_gen.go exist in source tree
	if _, err := os.Stat(filepath.Join(uiDir, "index_lyn.go")); !os.IsNotExist(err) {
		t.Fatalf("index_lyn.go should NOT exist in ui/pages/")
	}
	if _, err := os.Stat(filepath.Join(tmp, "lyn_app_gen.go")); !os.IsNotExist(err) {
		t.Fatalf("lyn_app_gen.go should NOT exist in project root")
	}

	// Verify overlay.json maps virtual paths -> .lyn-cache/gen/
	b, err := os.ReadFile(res.OverlayPath)
	if err != nil {
		t.Fatalf("expected overlay.json at %s: %v", res.OverlayPath, err)
	}
	var ov struct {
		Replace map[string]string `json:"Replace"`
	}
	if err := json.Unmarshal(b, &ov); err != nil {
		t.Fatalf("invalid overlay.json: %v", err)
	}
	diskIndex := ov.Replace[filepath.Join(uiDir, "index_lyn.go")]
	if !strings.Contains(diskIndex, filepath.Join(".lyn-cache", "gen", "ui", "pages", "index_lyn.go")) {
		t.Fatalf("unexpected overlay mapping: %+v", ov.Replace)
	}
	if _, err := os.Stat(diskIndex); err != nil {
		t.Fatalf("expected generated file in cache at %s: %v", diskIndex, err)
	}
}

func TestDynamicBlockEventCasingAndNoPropShadowing(t *testing.T) {
	src := `package ui

import "github.com/lynjsx/lyn-go/lyn"

func Panel(canEdit bool, items []string) lyn.Node {
	open := lyn.State(true)
	text := lyn.State("")
	return (
		<div>
			{open ? (
				<form onSubmit={(e) => { e.preventDefault(); text = "saved" }}>
					<input value={text} onInput={(e) => text = e.target.value} />
					{lyn.Map(items, func(p string) lyn.Node {
						return (
							<div>
								{canEdit ? <button onClick={() => text = p}>{p}</button> : nil}
							</div>
						)
					})}
				</form>
			) : nil}
		</div>
	)
}
`
	cf, err := compiler.CompileSingleFile("panel.lyng", "ui", src)
	if err != nil || len(cf.Errors) > 0 {
		t.Fatalf("compile failed: %v %v", err, cf.Errors)
	}
	js := cf.ComponentJS["ui.Panel"]
	for _, want := range []string{`"onSubmit":(__s,__p,e)=>`, `"onInput":(__s,__p,e)=>`, `"onClick":(__s,__p,__e)=>`, `__p.canEdit`, `__s.text`} {
		if !strings.Contains(js, want) {
			t.Errorf("expected compiled JS to contain %q, got:\n%s", want, js)
		}
	}
	for _, bad := range []string{`"onsubmit":`, `"oninput":`, `"onclick":`} {
		if strings.Contains(js, bad) {
			t.Errorf("compiled JS must preserve PascalCase event keys, found %q in:\n%s", bad, js)
		}
	}
}

func TestTernaryWithGoFuncLiteralAndForHeaderNoStructLit(t *testing.T) {
	src := `package ui

import (
	"strings"
	"github.com/lynjsx/lyn-go/lyn"
)

type Item struct {
	ID   int
	Name string
}

func ListView(items []Item) lyn.Node {
	show := lyn.State(true)
	total := lyn.State(0)
	return (
		<div>
			<p>{len(items) > 0 ? strings.Join(lyn.MapSlice(items, func(x Item) string { return x.Name }), ", ") : "Empty"}</p>
			{show ? lyn.Map(items, func(x Item) lyn.Node { return <span key={x.ID}>{x.Name}</span> }) : nil}
			<button onClick={() => {
				sum := 0
				for _, it := range items {
					sum += it.ID
				}
				total = sum
			}}>{total}</button>
		</div>
	)
}
`
	cf, err := compiler.CompileSingleFile("list.lyng", "ui", src)
	if err != nil || len(cf.Errors) > 0 {
		t.Fatalf("compile failed: %v %v", err, cf.Errors)
	}
	if !strings.Contains(cf.GoCode, `lyn.If((len(items) > 0), strings.Join(lyn.MapSlice(items, func(x Item) string { return x.Name }), ", "), "Empty")`) {
		t.Errorf("expected desugared ternary with Go func literal in GoCode, got:\n%s", cf.GoCode)
	}
}
