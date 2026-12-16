package runtime

import (
	"os/exec"
	"strings"
	"testing"
	"testing/fstest"
)

func TestPartHashAndStdlibNames(t *testing.T) {
	parts := []string{"lyn", "nav", "hmr", "blocks", "components", "context", PartLive, PartCall, "server"}
	for _, name := range parts {
		js, ok := Part(name)
		if !ok || strings.TrimSpace(js) == "" {
			t.Fatalf("expected non-empty part %q, got ok=%v len=%d", name, ok, len(js))
		}
		h := Hash(name)
		if len(h) != 12 {
			t.Fatalf("expected 12-char hash for %q, got %q", name, h)
		}
	}
	if _, ok := Part("nonexistent"); ok {
		t.Fatal("expected nonexistent part to return ok=false")
	}
	if h := Hash("nonexistent"); h != "" {
		t.Fatalf("expected empty hash for nonexistent part, got %q", h)
	}

	names := GoStdlibNames()
	if len(names) == 0 {
		t.Fatal("expected non-empty GoStdlibNames")
	}
	if !names["sum"] || !names["fmt_Sprintf"] {
		t.Fatalf("expected sum and fmt_Sprintf in GoStdlibNames")
	}
}

func TestInlinePreludeAndGoFunctionsFor(t *testing.T) {
	if got := InlinePrelude("console.log('plain')"); got != "" {
		t.Fatalf("expected empty prelude for plain JS, got %q", got)
	}
	if got := GoFunctionsFor("console.log('plain')"); got != "" {
		t.Fatalf("expected empty GoFunctionsFor for plain JS, got %q", got)
	}
	if got := GoFunctionsFor("__pe.go.totallyUnknownHelper()"); got != "" {
		t.Fatalf("expected empty GoFunctionsFor for unknown helper, got %q", got)
	}

	// Blocks only
	blocksPrelude := InlinePrelude(`blocks: { 0: () => __pe.h('div') }`)
	blocksPart, _ := Part("blocks")
	if !strings.Contains(blocksPrelude, blocksPart) {
		t.Fatal("expected blocks module in prelude")
	}

	// Components (also matches blocks)
	compPrelude := InlinePrelude(`__pe.c('Card', {})`)
	compPart, _ := Part("components")
	if !strings.Contains(compPrelude, compPart) || !strings.Contains(compPrelude, blocksPart) {
		t.Fatal("expected components and blocks modules in prelude")
	}

	// Context
	ctxPrelude := InlinePrelude(`{ context: { cart: 'cart' } }`)
	ctxPart, _ := Part("context")
	if !strings.Contains(ctxPrelude, ctxPart) {
		t.Fatal("expected context module in prelude")
	}

	// Live
	livePart, _ := Part(PartLive)
	for _, sample := range []string{
		`{ live: true }`,
		`root.getAttribute('data-pe-live')`,
		`window.__lyn.live.refresh()`,
		`__lyn.extend('live', fn)`,
	} {
		livePrelude := InlinePrelude(sample)
		if !strings.Contains(livePrelude, livePart) {
			t.Fatalf("expected live module in prelude for %q", sample)
		}
	}

	// Call
	callPart, _ := Part(PartCall)
	for _, sample := range []string{
		`{ calls: [{ url: () => '/api' }] }`,
		`s.__call(0)`,
		`__lyn.extend('call', fn)`,
	} {
		callPrelude := InlinePrelude(sample)
		if !strings.Contains(callPrelude, callPart) {
			t.Fatalf("expected call module in prelude for %q", sample)
		}
	}

	// Zero bytes when call/live are unused (no false positives on identifiers)
	if got := InlinePrelude(`const alive = true; const liveScore = 5; const calls = []; function callMe() {}`); got != "" {
		t.Fatalf("expected empty prelude when call/live unused, got %d bytes", len(got))
	}

	// Server
	srvPrelude := InlinePrelude(`__lyn.callServer('User.Get', [])`)
	srvPart, _ := Part("server")
	if !strings.Contains(srvPrelude, srvPart) {
		t.Fatal("expected server module in prelude")
	}

	// Combined including Go stdlib helpers and duplicates + __pe.php alias
	allPrelude := InlinePrelude(`
		blocks: { 0: () => __pe.c('X', {}) }
		context: { a: 'a' }
		live: true
		calls: [{ url: () => '/x' }]
		__lyn.serverValue('K')
		__pe.go.sum(a); __pe.go.sum(b); __pe.go.fmt_Sprintf("%d", 1); __pe.php.max(1, 2);
	`)
	for _, want := range []string{blocksPart, compPart, ctxPart, livePart, callPart, srvPart, "__pe.go.extend("} {
		if !strings.Contains(allPrelude, want) {
			t.Fatalf("expected combined prelude to contain %q", want[:min(len(want), 32)])
		}
	}
}

func TestLoadAssetsErrors(t *testing.T) {
	assertPanic := func(name string, fn func()) {
		t.Helper()
		defer func() {
			if r := recover(); r == nil {
				t.Fatalf("%s: expected panic, got none", name)
			}
		}()
		fn()
	}

	// Missing JS dist file
	assertPanic("missing js", func() {
		loadAssets(fstest.MapFS{})
	})

	baseFS := func() fstest.MapFS {
		m := fstest.MapFS{}
		for _, n := range []string{"lyn", "nav", "hmr", "blocks", "components", "context", PartLive, PartCall, "server"} {
			m["dist/"+n+".js"] = &fstest.MapFile{Data: []byte("console.log('" + n + "')")}
		}
		return m
	}

	// Missing go.json
	assertPanic("missing go.json", func() {
		loadAssets(baseFS())
	})

	// Invalid go.json
	assertPanic("invalid go.json", func() {
		m := baseFS()
		m["dist/go.json"] = &fstest.MapFile{Data: []byte("{invalid json")}
		loadAssets(m)
	})
}

func TestGoPermissionsHelperInRuntime(t *testing.T) {
	names := GoStdlibNames()
	if !names["is_allowed"] || !names["isAllowed"] {
		t.Fatalf("expected is_allowed and isAllowed in GoStdlibNames")
	}
	bundle := GoFunctionsFor(`__pe.go.is_allowed("tasks.delete")`)
	if !strings.Contains(bundle, "is_allowed") || !strings.Contains(bundle, "lyn-permissions") {
		t.Fatalf("expected tree-shaken bundle to include is_allowed and permList, got:\n%s", bundle)
	}

	if _, err := exec.LookPath("node"); err != nil {
		return
	}
	script := `
globalThis.window = globalThis;
globalThis.__pe = { go: {} };
globalThis.__pe.go.extend = (fn) => Object.assign(globalThis.__pe.go, fn({ go: globalThis.__pe.go, global: globalThis }));
let metaContent = '["tasks.*","billing.view"]';
globalThis.document = {
  querySelector(sel) {
    if (sel === 'meta[name="lyn-permissions"]') {
      return { getAttribute: () => metaContent };
    }
    return null;
  }
};
` + bundle + `
const assert = (cond, msg) => { if (!cond) { console.error("FAIL:", msg); process.exit(1); } };
assert(__pe.go.is_allowed("tasks.delete") === true, "wildcard tasks.*");
assert(__pe.go.is_allowed("billing.view") === true, "exact billing.view");
assert(__pe.go.is_allowed("users.ban|billing.view") === true, "OR match");
assert(__pe.go.is_allowed("users.ban") === false, "denied users.ban");
metaContent = '["*"]';
assert(__pe.go.is_allowed("anything.here") === true, "cache updates when meta changes");
`
	cmd := exec.Command("node", "-e", script)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("node runtime is_allowed check failed: %v\n%s", err, string(out))
	}
}
