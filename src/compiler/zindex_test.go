package compiler_test

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/lyn-framework/lyn-go/src/compiler"
	lynrt "github.com/lyn-framework/lyn-go/src/runtime"
)

func TestCompilerAndBrowserZIndexParity(t *testing.T) {
	src := `package modals

import (
	"fmt"
	"github.com/lyn-framework/lyn-go/lyn"
)

func ModalDemo() lyn.Node {
	z := lyn.State(0)

	return (
		<div>
			<button onClick={() => z = lyn.ZIndexNext("modal")}>Open</button>
			{z > 0 ? <div style={fmt.Sprintf("z-index:%d", z)} data-drop={lyn.ZIndex("dropdown", 5)} data-top={lyn.ZIndexCurrent("modal")}><button onClick={() => { lyn.ZIndexRelease("modal", z); z = 0 }}>Close</button></div> : nil}
		</div>
	)
}
`
	cf, err := compiler.CompileSingleFile("modal.lyng", "modals", src)
	if err != nil {
		t.Fatalf("compile failed: %v", err)
	}
	js := cf.ComponentJS["modals.ModalDemo"]
	for _, want := range []string{
		`__pe.go.zIndexNext("modal")`,
		`__pe.go.zIndex("dropdown",5)`,
		`__pe.go.zIndexCurrent("modal")`,
		`__pe.go.zIndexRelease("modal",__s.z)`,
	} {
		if !strings.Contains(js, want) {
			t.Errorf("expected compiled JS to contain %q, got:\n%s", want, js)
		}
	}

	// Verify browser JS runtime parity in Node.js (mirrors phpeir/tests/ZIndexTest.php)
	nodeBin, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	core, _ := lynrt.Part("lyn")
	prelude := lynrt.InlinePrelude(js)
	script := "globalThis.window = globalThis;\n" + core + "\n" + prelude + "\n" + `
const g = __pe.go;
if (g.zIndex() !== 0) throw new Error('default base');
if (g.zIndex('modal') !== 500) throw new Error('modal base');
if (g.zIndex('modal', 10) !== 510) throw new Error('modal offset');
if (g.zIndexCurrent() !== 500) throw new Error('default current');
if (g.zIndexRelease('modal', 501) !== false) throw new Error('release empty stack');
if (g.zIndexNext() !== 501) throw new Error('next 1');
if (g.zIndexNext('modal') !== 502) throw new Error('next 2');
if (g.zIndexCurrent('modal') !== 502) throw new Error('current 502');
if (g.zIndexRelease('modal', 999) !== false) throw new Error('release missing');
if (g.zIndexRelease('modal', 502) !== true) throw new Error('release 502');
if (g.zIndexCurrent('modal') !== 501) throw new Error('current 501');
let threw = false;
try { g.zIndex('nope'); } catch { threw = true; }
if (!threw) throw new Error('expected unknown layer throw');
console.log('JS_ZINDEX_OK');
`
	out, err := exec.Command(nodeBin, "-e", script).CombinedOutput()
	if err != nil || !strings.Contains(string(out), "JS_ZINDEX_OK") {
		t.Fatalf("browser ZIndex parity test failed: %v\n%s", err, string(out))
	}
}
