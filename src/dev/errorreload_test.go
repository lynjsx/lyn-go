package dev

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/src/compiler"
)

func TestErrorPagesReloadThemselves(t *testing.T) {
	page := func(method, title string) string {
		w := httptest.NewRecorder()
		RenderErrorPage(w, httptest.NewRequest(method, "/", nil), title, "m", "", 0, "", "")
		return w.Body.String()
	}
	if b := page("GET", "Compile Error"); !strings.Contains(b, `("/_lyn/hmr", true)</script></body>`) {
		t.Fatalf("a build error page should reload and check:\n%s", b)
	}
	if b := page("GET", runtimePanicTitle); !strings.Contains(b, `("/_lyn/hmr", false)</script>`) {
		t.Fatal("a panic page should reload without running the handler again")
	}
	if strings.Contains(page("POST", "Compile Error"), "<script>") {
		t.Fatal("a form must not be sent again")
	}
}

func TestErrorPageScript(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	script := strings.TrimSuffix(strings.TrimPrefix(errorReloadScript(httptest.NewRequest("GET", "/", nil), true), "<script>"), "</script>")
	out, err := exec.Command(node, "-e", "const SCRIPT = "+jsString(script)+";"+`
const assert = require('assert');
const sources = [], on = {}; let reloads = 0, status = 500, timer = null;
global.location = { href: '/', reload() { reloads++; } };
global.document = { hidden: false, addEventListener: (t, f) => { on[t] = f; } };
global.addEventListener = (t, f) => { on[t] = f; };
global.fetch = async () => ({ status });
global.setTimeout = (f, ms) => (timer = { f, ms }); global.clearTimeout = () => { timer = null; };
global.EventSource = class { constructor() { this.readyState = 0; sources.push(this); } close() { this.readyState = 2; } };
const last = () => sources[sources.length - 1], say = (code) => last().onmessage({ data: JSON.stringify({ code }) });
const run = () => { (0, eval)(SCRIPT); };
(async () => {
  run();
  say('a'); await null; await null; await null;
  assert.strictEqual(reloads, 0, 'still broken');
  say('a'); assert.strictEqual(reloads, 0, 'a stylesheet changed');
  const waits = [];
  for (let i = 0; i < 6; i++) { last().onerror(); waits.push(timer.ms); timer.f(); }
  assert.deepStrictEqual(waits, [1000, 2000, 4000, 8000, 10000, 10000]);
  last().onerror(); const n = sources.length; on.focus(); on.focus(); assert.strictEqual(sources.length, n + 1);
  say('b'); assert.strictEqual(reloads, 1, 'the code changed');
  reloads = 0; status = 200; run(); say('b'); await null; await null; await null;
  assert.strictEqual(reloads, 1, 'fixed before the stream opened');
})().then(() => console.log('ok'), (e) => { console.log(e.stack); process.exit(1); });
`).CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "ok" {
		t.Fatalf("%v\n%s", err, out)
	}
}

func jsString(s string) string {
	return "String.raw`" + s + "`"
}

func TestStartFailureReplacesAnEarlierCompileError(t *testing.T) {
	ds := &DevServer{hub: NewHMRHub("", ""), compileErr: []*compiler.CompileError{{Message: "old mistake"}}}
	_ = ds.startFailed(errors.New("app exited"))
	r := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/", nil)
	r.RemoteAddr = "127.0.0.1:5000"
	w := httptest.NewRecorder()
	ds.ServeHTTP(w, r)
	if b := w.Body.String(); w.Code != 500 || !strings.Contains(b, "app exited") || strings.Contains(b, "old mistake") {
		t.Fatalf("%d\n%s", w.Code, b)
	}
}
