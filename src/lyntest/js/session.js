'use strict';

// BrowserSession.RunJS: shows the app's pages with their browser code in Node. Each document runs in a vm context
// of its own (page.js). The app itself stays in the Go test: requests go to it as lines of JSON on stdout, and the
// answers come back on stdin, so no port is opened and no request leaves the test.

const vm = require('vm');
const fs = require('fs');
const path = require('path');
const readline = require('readline');

const ORIGIN = 'http://example.test';
const ASSERT_MS = 2000; // how long an assertion waits for what it expects
const IDLE_MS = 5000; // how long a step waits for the requests it started

const sources = Object.fromEntries(['fake-dom.js', 'fake-browser.js', 'page.js'].map((f) => [f, fs.readFileSync(path.join(__dirname, f), 'utf8')]));
function send(m) {
  const data = Buffer.from(JSON.stringify(m) + '\n');
  for (let at = 0; at < data.length;) at += fs.writeSync(1, data, at);
}
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

// --- Requests to the app --------------------------------------------------------------------------------------

const waiting = new Map();
let lastId = 0;
function http(method, url, headers, body) {
  const id = ++lastId;
  send({ t: 'http', id, method, url, headers, body: body ? Buffer.from(body).toString('base64') : '' });
  return new Promise((resolve) => waiting.set(id, resolve)).then((r) => ({ status: r.status, headers: r.headers || [], body: Buffer.from(r.body || '', 'base64') }));
}
const header = (res, name) => { const h = res.headers.find(([k]) => k.toLowerCase() === name); return h ? h[1] : ''; };

/** One request with its redirects, as a browser follows them. Another site's address is answered with { away: url }. */
async function request(url, opts) {
  let { method, headers, body } = Object.assign({ method: 'GET', headers: {}, body: null }, opts);
  for (let hops = 0; hops < 20; hops++) {
    if (url.origin !== ORIGIN) {
      if (!opts || !opts.mocks) return { away: url };
      const mock = await http(method, url.href, headers, body); // only a MockFetch answers for another site
      return mock.status ? Object.assign(mock, { url, redirected: hops > 0 }) : { away: url };
    }
    const res = await http(method, url.pathname + url.search, headers, body);
    const to = res.status >= 300 && res.status < 400 && header(res, 'location');
    if (!to) return Object.assign(res, { url, redirected: hops > 0 });
    const hash = url.hash;
    url = new URL(to, url);
    if (!url.hash) url.hash = hash;
    if (res.status === 303 || (res.status < 307 && method === 'POST')) {
      method = 'GET';
      body = null;
      headers = Object.fromEntries(Object.entries(headers).filter(([k]) => k.toLowerCase() !== 'content-type'));
    }
  }
  throw new Error('too many redirects at ' + url.pathname);
}

let inflight = 0;
function makeFetch(context) {
  return async (input, init) => {
    const opts = init || {};
    const url = new URL(typeof input === 'string' ? input : input.url || String(input), history.entry().url);
    const headers = Object.fromEntries(new Headers(opts.headers || {}));
    let body = null;
    if (opts.body !== undefined && opts.body !== null) {
      const encoded = new Response(opts.body); // a string, FormData, Blob, URLSearchParams...
      if (!headers['content-type'] && encoded.headers.get('content-type')) headers['content-type'] = encoded.headers.get('content-type');
      body = Buffer.from(await encoded.arrayBuffer());
    }
    const method = (opts.method || 'GET').toUpperCase();
    if (method !== 'GET' && method !== 'HEAD') headers.origin = ORIGIN;
    headers['sec-fetch-site'] = 'same-origin';
    const aborted = () => context.eval('Object.assign(new Error("The operation was aborted"), { name: "AbortError" })');
    if (opts.signal && opts.signal.aborted) throw aborted();
    const counts = !url.pathname.endsWith('/_lyn/live'); // live() asks again and again: never idle
    if (counts) inflight++;
    try {
      const stop = new Promise((_, reject) => { if (opts.signal) opts.signal.addEventListener('abort', () => reject(aborted())); });
      stop.catch(() => {});
      const res = await Promise.race([request(url, { method, headers, body, mocks: true }), stop]);
      if (!context.alive()) await new Promise(() => {}); // the page is gone, and its code with it
      if (res.away) throw context.eval('new TypeError(' + JSON.stringify('Failed to fetch ' + res.away.href + ': lyntest only asks the app (use MockFetch)') + ')');
      const out = new Response([204, 205, 304].includes(res.status) || method === 'HEAD' ? null : res.body, { status: res.status, headers: res.headers });
      Object.defineProperty(out, 'url', { value: res.url.href.replace(/#.*$/, '') });
      Object.defineProperty(out, 'redirected', { value: res.redirected });
      out.json = async () => context.global.JSON.parse(await out.text()); // objects of the page's own realm
      return out;
    } finally {
      if (counts && context.alive()) inflight--;
    }
  };
}

// --- What outlives a page: history, storage -------------------------------------------------------------------

let page = null;
let pageId = 0;
let next = null; // the document to load: {url, method, body, replace}
const errors = [];
const notes = [];

const history = {
  entries: [],
  index: -1,
  entry() { return this.entries[this.index]; },
  add(e) { this.entries.splice(this.index + 1); this.entries.push(e); this.index++; },
};

function storage() {
  const data = new Map();
  return {
    get length() { return data.size; },
    key: (i) => [...data.keys()][i] ?? null,
    getItem: (k) => (data.has(String(k)) ? data.get(String(k)) : null),
    setItem: (k, v) => { data.set(String(k), String(v)); },
    removeItem: (k) => { data.delete(String(k)); },
    clear: () => data.clear(),
  };
}
const localStorage = storage();
const sessionStorage = storage();

function makeHost(id) {
  const at = () => new URL(history.entry().url);
  const alive = () => id === pageId;
  const to = (url, replace) => {
    const target = new URL(url, at());
    if (!alive()) return;
    if (!replace && target.hash && target.href.replace(/#.*/, '') === at().href.replace(/#.*/, '')) history.add({ url: target.href, state: null, page: id });
    else next = next || { url: target.href, replace };
  };
  const location = {
    assign: (url) => to(url, false),
    replace: (url) => to(url, true),
    reload: () => { if (alive()) next = { url: at().href, replace: true }; },
    toString: () => at().href,
  };
  for (const k of ['href', 'origin', 'protocol', 'host', 'hostname', 'port', 'pathname', 'search', 'hash']) {
    Object.defineProperty(location, k, {
      get: () => at()[k],
      set(v) { if (k === 'href') return to(v, false); const u = at(); u[k] = v; to(u.href, false); },
    });
  }
  const set = (add) => (state, _title, url) => {
    if (!alive()) return;
    const target = new URL(url === undefined || url === null ? at().href : url, at());
    if (target.origin !== ORIGIN) throw new Error('history: another origin: ' + target.href);
    const entry = { url: target.href, state: state === undefined ? null : JSON.parse(JSON.stringify(state)), page: id };
    if (add) history.add(entry); else history.entries[history.index] = entry;
  };
  return {
    location,
    history: {
      scrollRestoration: 'auto',
      get state() { return history.entry().state; },
      get length() { return history.entries.length; },
      pushState: set(true),
      replaceState: set(false),
      back: () => { if (alive()) go(-1); },
      forward: () => { if (alive()) go(1); },
      go: (n) => { if (alive()) go(n); },
    },
    localStorage,
    sessionStorage,
    note: (text) => notes.push(text),
    open: (what) => { if (alive()) next = next || (what.method ? what : sameDocument(what)); },
  };
  // A link to #part of this page adds an entry, and loads nothing
  function sameDocument(what) {
    const target = new URL(what.url);
    if (target.hash && target.href.replace(/#.*/, '') === at().href.replace(/#.*/, '')) {
      history.add({ url: target.href, state: null, page: id });
      return null;
    }
    return what;
  }
}

function go(n) {
  const entry = history.entries[history.index + n];
  if (!entry || !n) return false;
  history.index += n;
  if (entry.page === pageId) page.popstate(entry.state);
  else next = { url: entry.url, restore: true };
  return true;
}

// --- Documents --------------------------------------------------------------------------------------------------

async function load({ url, method, body, replace, restore }) {
  const res = await request(new URL(url), { method: method || 'GET', body: body === undefined ? null : body, headers: Object.assign({ accept: 'text/html,application/xhtml+xml' },
    method === 'POST' ? { 'content-type': 'application/x-www-form-urlencoded', origin: ORIGIN, 'sec-fetch-site': 'same-origin' } : {}) });
  if (res.away) {
    errors.push('left the app for ' + res.away.href + ': lyntest shows the app\'s own pages only');
    return;
  }
  if (res.status === 204) return;
  if (page) { page.timers.forEach((t) => clearTimeout(t)); errors.push(...page.errors.splice(0)); }
  const id = ++pageId;
  inflight = 0;
  const entry = { url: res.url.href, state: null, page: id };
  if (restore) {
    const old = history.entry().page;
    entry.state = history.entry().state;
    for (const e of history.entries) if (e.page === old) e.page = id;
    history.entries[history.index] = entry;
  } else if (replace && history.entries.length) history.entries[history.index] = entry;
  else history.add(entry);
  if (res.status >= 400) errors.push('HTTP ' + res.status + ' on ' + res.url.pathname + res.url.search);

  const type = header(res, 'content-type');
  const text = res.body.toString('utf8');
  page = newPage(id, !type || /html/.test(type) ? text : '<html><head></head><body><pre>' + text.replace(/&/g, '&amp;').replace(/</g, '&lt;') + '</pre></body></html>');
  for (const s of page.scripts) {
    if (s.type && !/^(text|application)\/(java|ecma)script$/.test(s.type)) continue; // data, or a module
    let code = s.code;
    let name = 'inline script of ' + res.url.pathname;
    if (s.src) {
      const src = new URL(s.src, res.url);
      name = src.pathname + src.search;
      if (src.origin !== ORIGIN) { notes.push('not run: the script of another site ' + src.href); continue; }
      if (src.searchParams.get('part') === 'hmr') continue;
      const got = await request(src);
      if (got.away || got.status >= 400) { errors.push('HTTP ' + (got.status || 'redirect') + ' on the script ' + name); continue; }
      code = got.body.toString('utf8');
    }
    try { vm.runInContext(code, page.context, { filename: name }); } catch (error) { page.uncaught(error); }
    page.ready();
  }
  page.loaded();
}

function newPage(id, html) {
  const timers = new Set();
  const guard = (fn, args) => { if (id !== pageId) return; try { fn(...args); } catch (error) { page.uncaught(error); } };
  const logged = (level) => (...args) => process.stderr.write(level + ': ' + args.map((a) => (a && a.stack) || (typeof a === 'object' ? JSON.stringify(a) : String(a))).join(' ') + '\n');
  const sandbox = {
    console: Object.fromEntries(['log', 'info', 'debug', 'warn', 'error', 'trace'].map((l) => [l, logged(l)])),
    setTimeout: (fn, ms, ...args) => { const t = setTimeout(() => { timers.delete(t); guard(fn, args); }, ms); timers.add(t); return Number(t); },
    setInterval: (fn, ms, ...args) => { const t = setInterval(() => guard(fn, args), ms); timers.add(t); return Number(t); },
    clearTimeout: (t) => clearTimeout(t), clearInterval: (t) => clearInterval(t),
    URL, URLSearchParams, TextEncoder, TextDecoder, Blob, File: globalThis.File, FormData, Headers, Response, AbortController, AbortSignal,
    queueMicrotask, structuredClone, atob, btoa, performance, crypto: globalThis.crypto,
  };
  const context = vm.createContext(sandbox);
  const global = vm.runInContext('globalThis', context);
  const modules = {};
  for (const [name, code] of Object.entries(sources)) {
    const module = { exports: {} };
    vm.runInContext('(function (module, exports, require, global) {' + code + '\n})', context, { filename: name })(module, module.exports, (n) => modules[path.basename(n)], global);
    modules[name] = module.exports;
  }
  const host = makeHost(id);
  host.fetch = makeFetch({ global, alive: () => id === pageId, eval: (code) => vm.runInContext(code, context) });
  return Object.assign(modules['page.js'](html, host), { context, timers });
}

// --- Steps --------------------------------------------------------------------------------------------------------

/** Waits until the page has shown the result: state updates, requests, and the next document. */
async function settle() {
  const until = Date.now() + IDLE_MS;
  for (let quiet = 0; quiet < 3 && Date.now() < until;) {
    await sleep(1);
    if (next) {
      const what = next;
      next = null;
      await load(what);
      quiet = 0;
    } else quiet = inflight ? 0 : quiet + 1;
  }
}

async function expect(check) {
  const until = Date.now() + ASSERT_MS;
  for (;;) {
    const problem = check();
    if (!problem) return '';
    if (Date.now() > until) return problem;
    await sleep(10);
    if (next) await settle();
  }
}

const q = JSON.stringify;
const here = () => { const u = new URL(history.entry().url); return u.pathname + u.search + u.hash; };
const allErrors = () => errors.concat(page ? page.errors : []);

const steps = {
  wait: (s) => sleep(s.ms),
  navigate: (s) => { next = { url: new URL(s.value, history.entry().url).href }; },
  back: () => (go(-1) ? '' : 'Back(): history stack is empty at ' + q(here())),
  click: (s) => act('Click(' + q(s.selector) + ')', () => page.$(s.selector), (el) => page.click(el)),
  clickText: (s) => act('ClickText(' + q(s.text) + ', ' + q(s.tag) + ')', () => page.byText(s.text, s.tag), (el) => page.click(el)),
  type: (s) => act('Type(' + q(s.selector) + ')', () => page.$(s.selector), (el) => page.type(el, s.value)),
  dragAndDrop: (s) => act('DragAndDrop(' + q(s.selector) + ', ' + q(s.target) + ')', () => page.$(s.selector) && page.$(s.target), (to) => page.drag(page.$(s.selector), to)),
  assertExists: (s) => expect(() => (page.$(s.selector) ? '' : 'AssertExists(' + q(s.selector) + '): element not found on ' + q(here()))),
  assertText: (s) => expect(() => {
    const el = page.$(s.selector);
    if (!el) return 'AssertText(' + q(s.selector) + '): element not found on ' + q(here());
    return page.text(el).includes(s.text) ? '' : 'AssertText(' + q(s.selector) + '): expected ' + q(s.text) + ' in ' + q(page.text(el));
  }),
  assertSee: (s) => expect(() => (page.text().includes(s.text) ? '' : 'AssertSee(' + q(s.text) + '): not found in page body on ' + q(here()) + ':\n' + page.text())),
  assertDontSee: (s) => expect(() => (page.text().includes(s.text) ? 'AssertDontSee(' + q(s.text) + '): unexpectedly found in page body on ' + q(here()) : '')),
  assertTitle: (s) => expect(() => (page.title().includes(s.text) ? '' : 'AssertTitle(' + q(s.text) + '): got ' + q(page.title()) + ' on ' + q(here()))),
  assertURL: (s) => expect(() => (here().includes(s.text) ? '' : 'AssertURLContains(' + q(s.text) + '): got ' + q(here()))),
  assertNoErrors: () => (allErrors().length ? 'AssertNoErrors(): ' + allErrors().join(' | ') : ''),
};

async function act(what, find, fn) {
  let el = null;
  const missing = await expect(() => ((el = find()) ? '' : what + ': element not found on ' + q(here())));
  if (missing) return missing;
  const problem = fn(el);
  return problem ? what + ': ' + problem : '';
}

async function run({ start, steps: list, checkNoErrors }) {
  await load({ url: new URL(start, ORIGIN).href });
  if (!page) return 'nothing to show at ' + q(start);
  await settle();
  for (const s of list) {
    const problem = await steps[s.op](s);
    if (problem) return problem;
    await settle();
  }
  return checkNoErrors ? steps.assertNoErrors() : '';
}

process.on('unhandledRejection', (error) => { if (page) page.uncaught(error); else finish('' + ((error && error.stack) || error)); });
let finished = false;
function finish(failure) {
  if (finished) return;
  finished = true;
  const done = { t: 'done', failure, notes, errors: allErrors(), url: page ? here() : '', html: page ? page.html() : '', states: page ? page.states() : '{}' };
  send(done);
  process.exit(0);
}

readline.createInterface({ input: process.stdin }).on('line', (line) => {
  const m = JSON.parse(line);
  if (m.t === 'start') {
    run(m).then(finish, (error) => finish('RunJS: ' + ((error && (/^lyntest: /.test(error.message) ? error.message : error.stack)) || error)));
  } else {
    const resolve = waiting.get(m.id);
    waiting.delete(m.id);
    if (resolve) resolve(m);
  }
}).on('close', () => process.exit(1));
