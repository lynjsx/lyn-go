package runtime_test

import (
	"testing"

	lynrt "github.com/lynjsx/lyn-go/src/runtime"
)

// A tab left open after `lyn serve` stopped must not ask for /_lyn/hmr every second forever: the waits grow to
// 10 seconds, a hidden tab doesn't ask at all, and showing or focusing the tab asks at once.
func TestHotReloadBacksOffWhileTheServerIsStopped(t *testing.T) {
	hmr, _ := lynrt.Part("hmr")
	r2Node(t, map[string]string{"hmr.js": hmr}, `
const { installBrowser, settle } = require('./fake-browser.js');
const page = { status: 200, headers: { 'Content-Type': 'text/html' }, body: '<!DOCTYPE html><html><head></head><body>' +
  ['', '?part=nav', '?part=hmr'].map((q) => '<script data-lyn-runtime src="/_lyn/lyn.js' + q + '"></script>').join('') + '</body></html>' };
const b = installBrowser({ '/': page }, '/');
b.start(__dirname + '/lyn.js');
(async () => {
  await settle(5);
  const realSet = global.setTimeout, realClear = global.clearTimeout;
  let timer = null;
  const shown = [];
  const sources = [];
  document.addEventListener = (type, fn) => { if (type === 'visibilitychange') shown.push(fn); };
  global.EventSource = class { constructor(url) { this.url = url; this.readyState = 0; sources.push(this); } close() { this.readyState = 2; this.closed = true; } };
  global.setTimeout = (fn, ms) => (timer = { fn, ms });
  global.clearTimeout = (t) => { if (t && t === timer) timer = null; };
  const last = () => sources[sources.length - 1];
  const fire = () => { const t = timer; timer = null; t.fn(); };
  try {
    window.__lyn.hot('/_lyn/hmr');
    assert.strictEqual(sources.length, 1);
    const waits = [];
    for (let i = 0; i < 6; i++) {
      last().onerror();
      assert.ok(last().closed, 'the browser must not retry by itself');
      waits.push(timer.ms);
      fire();
      assert.strictEqual(sources.length, i + 2);
    }
    assert.deepStrictEqual(waits, [1000, 2000, 4000, 8000, 10000, 10000]);

    // Focus asks at once, and only once
    last().onerror();
    let n = sources.length;
    global.dispatchEvent({ type: 'focus' });
    global.dispatchEvent({ type: 'focus' });
    assert.strictEqual(sources.length, n + 1);
    assert.strictEqual(timer, null);

    // A hidden tab waits until it is shown
    last().onerror();
    n = sources.length;
    Object.defineProperty(document, 'hidden', { value: true, configurable: true });
    fire();
    assert.strictEqual(sources.length, n);
    Object.defineProperty(document, 'hidden', { value: false, configurable: true });
    shown.forEach((fn) => fn());
    assert.strictEqual(sources.length, n + 1);

    // The server answered: the next interruption starts with a short wait again
    last().onmessage({ data: '{"code":"1","css":"1"}' });
    last().onerror();
    assert.strictEqual(timer.ms, 1000);
    assert.strictEqual(window.__lyn.hmrMode(), 'push');
  } finally {
    global.setTimeout = realSet;
    global.clearTimeout = realClear;
  }
})().then(() => console.log('ok'), (e) => { console.log(e && e.stack || String(e)); process.exit(1); });
`)
}
