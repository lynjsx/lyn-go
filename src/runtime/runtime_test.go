package runtime_test

import (
	"os/exec"
	"strings"
	"testing"

	lynrt "github.com/lynjsx/lyn-go/src/runtime"
)

func TestSharedContextUpdatesAcrossIslands(t *testing.T) {
	nodeBin, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}

	core, _ := lynrt.Part("lyn")
	contextMod, _ := lynrt.Part("context")
	goBundle := lynrt.GoFunctionsFor(`__pe.go.sum(s.cart); __pe.go.fmt_Sprintf("%d in your cart", 1); __pe.go.max(1, 2);`)

	script := `
globalThis.window = globalThis;
const errors = [];
globalThis.CustomEvent = class CustomEvent { constructor(type, init) { this.type = type; this.detail = init && init.detail; } };
globalThis.dispatchEvent = (ev) => { if (ev.type === 'lyn:error') errors.push(ev.detail); };

// Minimal DOM supporting two islands: Layout (reads cart) and Product (mutates cart[sku])
function makeComment(val, nextText) {
  const txt = { nodeType: 3, nodeValue: nextText };
  return { nodeType: 8, nodeValue: val, nextSibling: txt, parentElement: null, parentNode: { insertBefore(){} } };
}

function makeIslandEl(id, comp, stateObj, propsObj, buttons, commentSlots) {
  const attrs = new Map([['data-pe-id', id], ['data-pe-comp', comp]]);
  const el = {
    isConnected: true,
    hasAttribute: (k) => attrs.has(k),
    getAttribute: (k) => attrs.get(k) || null,
    closest: (sel) => sel.includes('[data-pe-id]') ? el : null,
    querySelectorAll: (sel) => sel === '[data-pe-e]' ? buttons : [],
    _comments: commentSlots
  };
  for (const b of buttons) {
    b.closest = () => el;
    b._listeners = {};
    b.addEventListener = (ev, fn) => { b._listeners[ev] = fn; };
    b.click = () => b._listeners.click && b._listeners.click({});
  }
  for (const c of commentSlots) c.parentElement = el;
  el._stateScript = { textContent: JSON.stringify({ component: comp, state: stateObj, props: propsObj }) };
  return el;
}

const layoutCartComment = makeComment('pe:t:0', '0');
const layoutEl = makeIslandEl('pe-1', 'Layout', { cart: {}, dark: false }, {}, [], [layoutCartComment]);

const incBtn = { getAttribute: (k) => k === 'data-pe-e' ? '1' : null };
const addBtn = { getAttribute: (k) => k === 'data-pe-e' ? '2' : null };
const qtyComment = makeComment('pe:t:0', '1');
const inCartComment = makeComment('pe:t:1', '');
const prodEl = makeIslandEl('pe-2', 'Product', { qty: 1, cart: {} }, { sku: 'green-tea' }, [incBtn, addBtn], [qtyComment, inCartComment]);

const islands = [layoutEl, prodEl];
globalThis.Node = { TEXT_NODE: 3 };
globalThis.NodeFilter = { SHOW_COMMENT: 128 };
globalThis.document = {
  readyState: 'complete',
  querySelectorAll: (sel) => sel === '[data-pe-id]' ? islands : [],
  querySelector: (sel) => {
    for (const isl of islands) {
      if (sel.includes(isl.getAttribute('data-pe-id'))) return isl._stateScript;
    }
    return null;
  },
  createTreeWalker: (root) => {
    let idx = 0;
    return { nextNode: () => root._comments[idx++] || null };
  },
  createTextNode: (v) => ({ nodeType: 3, nodeValue: v })
};

` + core + "\n" + contextMod + "\n" + goBundle + `

__lyn.register('Layout', {
  texts: { 0: (s) => __pe.go.sum(s.cart) },
  context: { cart: 'cart' }
});
__lyn.register('Product', {
  events: [
    { el: 1, event: 'click', fn: (s) => { s.qty++; } },
    { el: 2, event: 'click', fn: (s, p) => { s.cart[p.sku] = __pe.go.add((s.cart[p.sku] ?? 0), s.qty); } }
  ],
  texts: {
    0: (s) => s.qty,
    1: (s, p) => __pe.go.bool((s.cart[p.sku] ?? 0) > 0) ? __pe.go.fmt_Sprintf('%d in your cart', s.cart[p.sku] ?? 0) : ''
  },
  context: { cart: 'cart' }
});

incBtn.click(); // qty: 1 -> 2
addBtn.click(); // cart['green-tea'] = 2

Promise.resolve().then(() => Promise.resolve()).then(() => {
  if (errors.length > 0) {
    console.error('LYN_ERRORS:', errors);
    process.exit(1);
  }
  if (qtyComment.nextSibling.nodeValue !== '2') {
    throw new Error('Expected qty 2, got ' + qtyComment.nextSibling.nodeValue);
  }
  if (inCartComment.nextSibling.nodeValue !== '2 in your cart') {
    throw new Error('Expected "2 in your cart", got ' + JSON.stringify(inCartComment.nextSibling.nodeValue));
  }
  if (layoutCartComment.nextSibling.nodeValue !== '2') {
    throw new Error('Expected Layout Cart to update to "2", got ' + JSON.stringify(layoutCartComment.nextSibling.nodeValue));
  }
  console.log('CART_CONTEXT_OK');
}).catch((err) => {
  console.error(err);
  process.exit(1);
});
`
	out, err := exec.Command(nodeBin, "-e", script).CombinedOutput()
	if err != nil || !strings.Contains(string(out), "CART_CONTEXT_OK") {
		t.Fatalf("cross-island cart context test failed: %v\n%s", err, string(out))
	}
}

func TestCallLiveNavPageAndSelectRuntime(t *testing.T) {
	nodeBin, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}

	core, _ := lynrt.Part("lyn")
	callMod, _ := lynrt.Part(lynrt.PartCall)
	liveMod, _ := lynrt.Part(lynrt.PartLive)
	navMod, _ := lynrt.Part("nav")

	script := `
globalThis.window = globalThis;
const errors = [];
const docListeners = new Map();
const winListeners = new Map();

globalThis.CustomEvent = class CustomEvent {
  constructor(type, init) {
    this.type = type;
    this.detail = init && init.detail;
    this.cancelable = !!(init && init.cancelable);
    this.defaultPrevented = false;
  }
  preventDefault() {
    if (this.cancelable) this.defaultPrevented = true;
  }
};
globalThis.dispatchEvent = (ev) => {
  if (ev.type === 'lyn:error') errors.push(ev.detail);
  for (const fn of (winListeners.get(ev.type) || [])) fn(ev);
};
globalThis.addEventListener = (type, fn) => {
  if (!winListeners.has(type)) winListeners.set(type, []);
  winListeners.get(type).push(fn);
};

// Mock location & history
const historyLog = [];
globalThis.location = {
  href: 'http://app.test/items',
  origin: 'http://app.test',
  assign(u) { this.href = u; },
  replace(u) { this.href = u; },
};
globalThis.history = {
  state: null,
  scrollRestoration: 'auto',
  pushState(state, _, url) {
    this.state = state;
    if (url) globalThis.location.href = url;
    historyLog.push({ op: 'push', state, url });
  },
  replaceState(state, _, url) {
    this.state = state;
    if (url) globalThis.location.href = url;
    historyLog.push({ op: 'replace', state, url });
  },
};
globalThis.scrollX = 0;
globalThis.scrollY = 0;
globalThis.scrollTo = () => {};

// Mock BroadcastChannel & EventSource
const bcSent = [];
let bcInstance = null;
globalThis.BroadcastChannel = class BroadcastChannel {
  constructor(name) { this.name = name; this.onmessage = null; bcInstance = this; }
  postMessage(msg) { bcSent.push(msg); }
};
const esCreated = [];
globalThis.EventSource = class EventSource {
  constructor(url) { this.url = url; this.closed = false; this.listeners = {}; esCreated.push(this); }
  addEventListener(type, fn) { this.listeners[type] = fn; }
  close() { this.closed = true; }
};

// Mock XMLHttpRequest for upload progress
const xhrCalls = [];
globalThis.XMLHttpRequest = class XMLHttpRequest {
  constructor() { this.headers = {}; this.upload = {}; this.status = 200; this.responseText = ''; }
  open(method, url) { this.method = method; this.url = url; }
  setRequestHeader(k, v) { this.headers[k] = v; }
  getResponseHeader(k) { return k.toLowerCase() === 'content-type' ? 'application/json' : ''; }
  abort() { if (this.onabort) this.onabort(); }
  send(body) {
    xhrCalls.push({ method: this.method, url: this.url, body, headers: this.headers, withCredentials: this.withCredentials });
    if (this.upload && this.upload.onprogress) {
      this.upload.onprogress({ lengthComputable: true, loaded: 50, total: 100 });
    }
    this.status = 200;
    this.responseText = JSON.stringify({ uploaded: true });
    if (this.onload) this.onload();
  }
};

// Mock fetch
const fetchCalls = [];
let livePollCount = 0;
globalThis.fetch = async (url, opts) => {
  fetchCalls.push({ url, opts });
  if (url.startsWith('/api/slow')) {
    return new Promise((resolve, reject) => {
      if (opts && opts.signal) {
        opts.signal.addEventListener('abort', () => {
          const e = new Error('Aborted');
          e.name = 'AbortError';
          reject(e);
        });
      }
      setTimeout(() => resolve({
        ok: true, status: 200,
        headers: { get: () => 'application/json' },
        text: async () => JSON.stringify({ seq: 'slow' })
      }), 50);
    });
  }
  if (url.startsWith('/api/fast')) {
    return {
      ok: true, status: 200,
      headers: { get: () => 'application/json' },
      text: async () => JSON.stringify({ seq: 'fast' })
    };
  }
  if (url.startsWith('/api/fail')) {
    return {
      ok: false, status: 422,
      headers: { get: () => 'application/json' },
      text: async () => JSON.stringify({ error: 'Invalid payload' })
    };
  }
  if (url.startsWith('/_lyn/live')) {
    livePollCount++;
    if (livePollCount === 1) {
      return {
        ok: true, status: 200,
        headers: { get: (k) => k === 'ETag' ? '"v1"' : 'application/json' },
        text: async () => JSON.stringify({
          cursor: 10,
          events: [{ id: 10, channel: 'orders', event: 'change', payload: ['order-1', 'order-2'] }]
        })
      };
    }
    if (livePollCount === 2) {
      return {
        ok: false, status: 304,
        headers: { get: () => '' },
        text: async () => '{}'
      };
    }
    return {
      ok: true, status: 200,
      headers: { get: () => '"v2"' },
      text: async () => JSON.stringify({ cursor: 11, hub: 'http://hub.test', token: 'tok123', events: [] })
    };
  }
  return { ok: true, status: 204, headers: { get: () => '' }, text: async () => '' };
};

// Minimal head + DOM mock
function makeHeadEl(tag, attrs) {
  const map = new Map(Object.entries(attrs || {}));
  return {
    tagName: tag.toUpperCase(),
    parentNode: null,
    get attributes() { return Array.from(map.entries()).map(([name, value]) => ({ name, value })); },
    getAttribute: (k) => map.has(k) ? map.get(k) : null,
    setAttribute: (k, v) => map.set(k, String(v)),
    removeAttribute: (k) => map.delete(k),
    cloneNode() { return makeHeadEl(tag, Object.fromEntries(map.entries())); },
    get outerHTML() {
      const a = Array.from(map.entries()).map(([k, v]) => k + '="' + v + '"').join(' ');
      return '<' + tag + (a ? ' ' + a : '') + '>';
    }
  };
}
const headChildren = [];
const headEl = {
  children: headChildren,
  appendChild(c) { c.parentNode = headEl; headChildren.push(c); return c; },
  removeChild(c) { const i = headChildren.indexOf(c); if (i >= 0) headChildren.splice(i, 1); c.parentNode = null; },
  querySelector(sel) {
    const m = /^meta\[name="([^"]+)"\]$/.exec(sel);
    if (m) return headChildren.find((c) => c.tagName === 'META' && c.getAttribute('name') === m[1]) || null;
    return null;
  }
};

const selectEl = {
  tagName: 'SELECT',
  value: '10',
  _attrs: new Map([['value', '25'], ['data-pe-e', '1']]),
  hasAttribute(k) { return this._attrs.has(k); },
  getAttribute(k) { return this._attrs.get(k) || null; },
  setAttribute(k, v) { this._attrs.set(k, v); },
  removeAttribute(k) { this._attrs.delete(k); },
  closest: () => null,
};

const islandAttrs = new Map([
  ['data-pe-id', 'pe-app'],
  ['data-pe-comp', 'App'],
  ['data-pe-live', JSON.stringify({ orders: { channels: ['orders'], cursor: 5 } })],
]);
const islandEl = {
  isConnected: true,
  parentNode: null,
  hasAttribute: (k) => islandAttrs.has(k),
  getAttribute: (k) => islandAttrs.get(k) || null,
  closest: (sel) => sel.includes('[data-pe-id]') ? islandEl : null,
  querySelectorAll: (sel) => {
    if (sel === '[data-pe-e]') return [selectEl];
    if (sel === 'select') return [selectEl];
    return [];
  },
  _stateScript: {
    textContent: JSON.stringify({
      component: 'App',
      state: {
        perPage: '50',
        orders: [],
        apiData: null, apiStatus: 'idle', apiErr: '', apiLoading: false,
        upData: null, upStatus: 'idle', upErr: '', upLoading: false, upProgress: 0,
        pageTitle: 'Initial Title',
        metaDesc: 'First desc',
      },
      props: {}
    })
  }
};
selectEl.closest = () => islandEl;

const navMeta = { getAttribute: (k) => k === 'content' ? 'spa' : null };
globalThis.Node = { TEXT_NODE: 3 };
globalThis.NodeFilter = { SHOW_COMMENT: 128 };
globalThis.document = {
  readyState: 'complete',
  hidden: false,
  title: 'Initial Title',
  head: headEl,
  documentElement: { removeAttribute() {}, setAttribute() {} },
  querySelectorAll: (sel) => sel === '[data-pe-id]' ? [islandEl] : [],
  querySelector: (sel) => {
    if (sel.includes('pe-app')) return islandEl._stateScript;
    if (sel === 'meta[name="lyn-navigation"]') return navMeta;
    return null;
  },
  createTreeWalker: () => ({ nextNode: () => null }),
  addEventListener: (type, fn) => {
    if (!docListeners.has(type)) docListeners.set(type, []);
    docListeners.get(type).push(fn);
  },
  removeEventListener: (type, fn) => {
    const arr = docListeners.get(type) || [];
    const idx = arr.indexOf(fn);
    if (idx >= 0) arr.splice(idx, 1);
  },
  dispatchEvent: (ev) => {
    for (const fn of (docListeners.get(ev.type) || []).slice()) fn(ev);
  }
};

` + core + "\n" + callMod + "\n" + liveMod + "\n" + navMod + `

// Custom parseHtml for head tests in Node (no DOMParser)
__lyn.parseHtml = (html) => {
  const m = /<meta name="([^"]+)" content="([^"]*)">/.exec(html);
  return { head: { children: m ? [makeHeadEl('meta', { name: m[1], content: m[2] })] : [] } };
};

let navUpdates = 0;
__lyn.register('App', {
  nav: true,
  attrs: [{ el: 1, attr: 'value', fn: (s) => s.perPage }],
  page: [
    { kind: 'title', fn: (s) => s.pageTitle },
    { kind: 'head', fn: (s) => '<meta name="description" content="' + s.metaDesc + '">' },
  ],
  calls: [
    {
      url: () => '/api/fast',
      method: () => 'GET',
      lazy: true,
      vars: { data: 'apiData', status: 'apiStatus', error: 'apiErr', loading: 'apiLoading' },
    },
    {
      url: () => '/api/upload',
      method: () => 'POST',
      lazy: true,
      credentials: () => 'include',
      vars: { data: 'upData', status: 'upStatus', error: 'upErr', loading: 'upLoading', progress: 'upProgress' },
    },
  ],
});

(async () => {
  const st = islandEl.__peState;

  // 1. Verify <select> hydration synced to reactive perPage ('50')
  if (selectEl.value !== '50') throw new Error('Expected select.value "50", got ' + selectEl.value);

  // 2. Verify call(): latest-wins race protection + Go empty error string
  const pSlow = st.__call(0, '/api/slow');
  const pFast = st.__call(0, '/api/fast');
  await Promise.all([pSlow, pFast]);
  if (!st.apiData || st.apiData.seq !== 'fast' || st.apiStatus !== 'success' || st.apiErr !== '' || st.apiLoading !== false) {
    throw new Error('Unexpected call() result: ' + JSON.stringify({ d: st.apiData, s: st.apiStatus, e: st.apiErr, l: st.apiLoading }));
  }

  // 3. Verify call() error handling
  await st.__call(0, '/api/fail');
  if (st.apiStatus !== 'error' || st.apiErr !== 'Invalid payload') {
    throw new Error('Expected call() error, got ' + st.apiStatus + ' / ' + st.apiErr);
  }

  // 4. Verify XHR upload with Blob -> FormData & progress
  const blob = new Blob(['abc'], { type: 'text/plain' });
  await st.__call(1, blob);
  if (!st.upData || !st.upData.uploaded || st.upProgress !== 100 || xhrCalls.length !== 1 || !(xhrCalls[0].body instanceof FormData)) {
    throw new Error('XHR upload failed: ' + JSON.stringify({ upData: st.upData, upProgress: st.upProgress, xhr: xhrCalls.length }));
  }

  // 5. Verify live(): poll 1 delivers events, poll 2 sends If-None-Match & gets 304, poll 3 upgrades to EventSource
  __lyn.live.setIntervalMs(500);
  await __lyn.live.refresh();
  if (JSON.stringify(st.orders) !== JSON.stringify(['order-1', 'order-2'])) {
    throw new Error('live poll 1 failed: ' + JSON.stringify(st.orders));
  }
  if (bcSent.length !== 1) throw new Error('Expected BroadcastChannel post');

  await __lyn.live.refresh();
  const secondLiveReq = fetchCalls.filter((c) => c.url.startsWith('/_lyn/live'))[1];
  if (!secondLiveReq || secondLiveReq.opts.headers['If-None-Match'] !== '"v1"') {
    throw new Error('Expected If-None-Match header on second poll');
  }

  await __lyn.live.refresh();
  if (esCreated.length !== 1 || !esCreated[0].url.includes('http://hub.test/subscribe?token=tok123')) {
    throw new Error('Expected EventSource hub upgrade: ' + JSON.stringify(esCreated));
  }
  // EventSource message delivery + error fallback
  esCreated[0].onmessage({ data: JSON.stringify({ id: 12, channel: 'orders', payload: ['order-3'] }) });
  if (JSON.stringify(st.orders) !== JSON.stringify(['order-3'])) {
    throw new Error('EventSource message failed: ' + JSON.stringify(st.orders));
  }
  if (typeof esCreated[0].listeners.resync !== 'function') throw new Error('Expected SSE resync listener');
  esCreated[0].listeners.resync({ data: '{}' });
  __lyn.live.resync();
  esCreated[0].onerror();
  if (!esCreated[0].closed) throw new Error('Expected EventSource closed on error');

  // Cross-tab BroadcastChannel message
  bcInstance.onmessage({ data: { cursor: 15, etag: '"v3"', events: [{ id: 15, channel: 'orders', payload: ['order-bc'] }] } });
  if (JSON.stringify(st.orders) !== JSON.stringify(['order-bc'])) {
    throw new Error('BroadcastChannel message failed');
  }

  // 6. Verify reactive Page.title, Page.head, and __lyn.head()
  st.pageTitle = 'Updated Title';
  st.metaDesc = 'Second desc';
  await Promise.resolve();
  await Promise.resolve();
  if (document.title !== 'Updated Title') throw new Error('Reactive pageTitle failed: ' + document.title);
  const descEl = headEl.querySelector('meta[name="description"]');
  if (!descEl || descEl.getAttribute('content') !== 'Second desc') {
    throw new Error('Reactive page head failed: ' + JSON.stringify(headChildren.map((c) => c.outerHTML)));
  }
  __lyn.head('<meta name="robots" content="noindex">');
  const robEl = headEl.querySelector('meta[name="robots"]');
  if (!robEl || robEl.getAttribute('content') !== 'noindex') throw new Error('__lyn.head() failed');

  // 7. Verify reactive title restore when falsy + shallow SPA navigation + cancelable lyn:navigate + cancelable lyn:popstate
  st.pageTitle = false;
  await Promise.resolve();
  await Promise.resolve();
  if (document.title !== 'Initial Title') throw new Error('Expected restored title, got ' + document.title);

  let navigatedEvents = [];
  document.addEventListener('lyn:navigated', (e) => navigatedEvents.push(e.detail));
  await __lyn.navigate('/items?tab=2', { shallow: true, title: 'Tab 2' });
  if (document.title !== 'Tab 2' || !history.state || !history.state.shallow || !history.state.lyn) {
    throw new Error('Shallow navigate failed: ' + document.title + ' ' + JSON.stringify(history.state));
  }
  if (navigatedEvents.length !== 1 || !navigatedEvents[0].shallow) {
    throw new Error('Expected shallow lyn:navigated event');
  }

  // Cancelable lyn:popstate
  let popDetail = null;
  document.addEventListener('lyn:popstate', (e) => {
    popDetail = e.detail;
    e.preventDefault();
  });
  globalThis.location.href = 'http://app.test/items?tab=1';
  globalThis.dispatchEvent({ type: 'popstate', state: { lyn: true, shallow: true } });
  if (!popDetail || popDetail.pathname !== '/items' || popDetail.query.tab !== '1' || !popDetail.shallow) {
    throw new Error('lyn:popstate detail mismatch: ' + JSON.stringify(popDetail));
  }

  // Cleanup on unmount
  __lyn.unmount(islandEl);
  islandEl.isConnected = false;

  console.log('ALL_RUNTIME_V08_OK');
  process.exit(0);
})().catch((err) => {
  console.error(err);
  process.exit(1);
});
`
	out, err := exec.Command(nodeBin, "-e", script).CombinedOutput()
	if err != nil || !strings.Contains(string(out), "ALL_RUNTIME_V08_OK") {
		t.Fatalf("runtime v0.8.0 node test failed: %v\n%s", err, string(out))
	}
}
