/*
 * Lyn-Go browser runtime: the small core every page with islands loads (~5 KB gzipped).
 *
 *  - __pe.go.* / __pe.php.* Go runtime semantics compiled browser code relies on (stdlib helpers come tree-shaken per page)
 *  - __pe.fn.*              Go helper functions compiled to JS for reactive markup
 *  - window.__lyn           island registry and hydration; optional modules plug in via __lyn.extend(name, factory)
 *
 * Wire-compatible with Lyn DevTools and Lyn runtime modules (blocks, components, context, server, nav, hmr).
 */
(function (global) {
  'use strict';

  const BOOL_ATTRS = new Set([
    'disabled', 'checked', 'selected', 'readonly', 'required',
    'multiple', 'hidden', 'open', 'autofocus', 'novalidate'
  ]);

  const registry = new Map();
  const modules = Object.create(null);

  // ---------------------------------------------------------------------------------------------
  // Error reporting

  function report(error, component, where) {
    if (typeof console !== 'undefined' && console.error) {
      console.error('[Lyn] ' + (component ? '<' + component + '> ' : '') + where + ' failed:', error);
    }
    try {
      if (typeof global.dispatchEvent === 'function' && typeof global.CustomEvent === 'function') {
        global.dispatchEvent(new global.CustomEvent('lyn:error', { detail: { error, component, where } }));
      }
    } catch (_) { /* reporting must never throw */ }
  }

  function runHandler(fn, args, component, where) {
    try {
      const result = fn.apply(null, args);
      if (result && typeof result.then === 'function') {
        result.then(null, (err) => report(err, component, where));
      }
      return result;
    } catch (err) {
      report(err, component, where);
      return undefined;
    }
  }

  // ---------------------------------------------------------------------------------------------
  // onMount / unmount lifecycle

  const mounted = new Set();

  function mount(el, fn, key) {
    const k = key || 'mount';
    const seen = el.__lynMounted || (el.__lynMounted = new Set());
    if (seen.has(k)) return;
    seen.add(k);
    const keep = (cleanup) => {
      if (typeof cleanup !== 'function') return;
      (el.__lynCleanups || (el.__lynCleanups = [])).push(cleanup);
      mounted.add(el);
    };
    const result = fn(el);
    if (result && typeof result.then === 'function') result.then(keep, () => {}); else keep(result);
  }

  function unmount(root) {
    if (mounted.size === 0) return;
    for (const el of Array.from(mounted)) {
      let n = el;
      while (n && n !== root) n = n.parentNode;
      if (!n) continue;
      mounted.delete(el);
      const cleanups = el.__lynCleanups;
      el.__lynCleanups = null;
      for (const cleanup of cleanups) {
        try {
          cleanup();
        } catch (err) {
          report(err, null, 'onMount cleanup');
        }
      }
    }
  }

  // ---------------------------------------------------------------------------------------------
  // Reactive Proxy with O(1) write-clock dirty tracking (shared with blocks.js & context.js)

  const allProxies = new WeakMap();
  const stamps = new WeakMap();
  const parentOf = new WeakMap(); // raw child => raw parent
  let clock = 0;

  function raw(v) {
    return (v && typeof v === 'object' && allProxies.get(v)) || v;
  }

  function stamp(obj, proxies) {
    clock++;
    for (let o = obj; o !== undefined && stamps.get(o) !== clock; o = parentOf.get(o)) {
      stamps.set(o, clock);
      const proxy = proxies.get(o);
      if (proxy !== undefined) stamps.set(proxy, clock);
    }
  }

  const writes = {
    now: () => clock,
    since: (obj, tick) => stamps.get(obj) > tick
  };

  function isPlainObject(v) {
    if (v === null || typeof v !== 'object' || Array.isArray(v)) return false;
    if (v.constructor === Object) return true;
    const proto = Object.getPrototypeOf(v);
    return proto === Object.prototype || proto === null;
  }

  function isArrayLike(v) {
    return Array.isArray(v) || isPlainObject(v);
  }

  const INDEX = /^(0|[1-9]\d*)$/;

  // Keys that reach an object's prototype chain instead of its own data (prototype pollution).
  const PROTO_KEYS = new Set(['__proto__', 'constructor', 'prototype']);
  const BUILTIN_PROTOS = new Set([Object.prototype, Array.prototype, Function.prototype]);
  const hasOwn = (o, k) => Object.prototype.hasOwnProperty.call(o, k);

  /** Assigns obj[key] = val as an own data property, also for key "__proto__" (never re-prototypes obj). */
  function setOwn(obj, key, val) {
    if (key === '__proto__') {
      Object.defineProperty(obj, key, { value: val, writable: true, enumerable: true, configurable: true });
    } else {
      obj[key] = val;
    }
  }

  function reactive(target, onChange, onRoot) {
    const proxies = new WeakMap();
    const raws = new WeakMap();
    const parents = new WeakMap();

    const wrap = (obj) => {
      // Never unwrap or re-wrap a proxy created by another reactive root (e.g. context.js shared proxies!)
      if (obj === null || typeof obj !== 'object' || raws.has(obj) || allProxies.has(obj)) return obj;
      if (BUILTIN_PROTOS.has(obj)) return undefined; // never hand out a writable view of a built-in prototype
      if (!Array.isArray(obj) && !isPlainObject(obj)) return obj;
      const existing = proxies.get(obj);
      if (existing) return existing;
      const proxy = new Proxy(obj, {
        get(t, key) {
          if (typeof key === 'string' && PROTO_KEYS.has(key) && !hasOwn(t, key)) return undefined;
          const value = t[key];
          if (value === null || typeof value !== 'object') return value;
          if (Array.isArray(value) && typeof key === 'string') parents.set(value, { obj: t, key });
          if (!allProxies.has(value)) parentOf.set(value, t);
          return wrap(value);
        },
        set(t, key, value) {
          const rawValue = typeof value === 'object' && value !== null ? (allProxies.get(value) || raws.get(value) || value) : value;
          if (Array.isArray(t) && typeof key === 'string' && key !== 'length' && !INDEX.test(key)) {
            const map = Object.assign({}, t);
            setOwn(map, key, rawValue);
            const parent = parents.get(t);
            if (parent) {
              parent.obj[parent.key] = map;
              stamp(parent.obj, proxies);
              onChange();
              return true;
            }
            if (t === target && onRoot) {
              onRoot(map);
              return true;
            }
          }
          if (typeof key === 'string' && PROTO_KEYS.has(key) && !hasOwn(t, key) && key !== '__proto__') {
            setOwn(t, key, rawValue);
            stamp(t, proxies);
            onChange();
            return true;
          }
          if (t[key] === rawValue && key !== 'length' && (key !== '__proto__' || hasOwn(t, key))) return true;
          setOwn(t, key, rawValue);
          stamp(t, proxies);
          onChange();
          return true;
        },
        deleteProperty(t, key) {
          if (!Object.prototype.hasOwnProperty.call(t, key)) return true;
          const ok = Reflect.deleteProperty(t, key);
          stamp(t, proxies);
          onChange();
          return ok;
        }
      });
      proxies.set(obj, proxy);
      raws.set(proxy, obj);
      allProxies.set(proxy, obj);
      return proxy;
    };
    return wrap(target);
  }

  // ---------------------------------------------------------------------------------------------
  // Go semantics & helpers

  function valuesOf(v) {
    if (v === null || v === undefined) return [];
    const r = raw(v);
    if (Array.isArray(r)) return r.slice();
    if (isPlainObject(r)) return Object.values(r);
    return [];
  }

  function entriesOf(v) {
    if (v === null || v === undefined) return [];
    if (typeof v === 'string') {
      // Go ranges over a string's runes, keyed by byte offset
      const out = [];
      let off = 0;
      for (const ch of v) {
        const c = ch.codePointAt(0);
        out.push([off, c]);
        off += c < 0x80 ? 1 : c < 0x800 ? 2 : c < 0x10000 ? 3 : 4;
      }
      return out;
    }
    if (typeof v === 'number') {
      const out = [];
      for (let i = 0; i < v; i++) out.push([i, i]);
      return out;
    }
    const r = raw(v);
    if (Array.isArray(r)) return r.map((item, i) => [i, item]);
    if (isPlainObject(r)) return Object.entries(r);
    return [];
  }

  function keysOf(v) {
    if (v === null || v === undefined) return [];
    const r = raw(v);
    if (Array.isArray(r)) return r.map((_, i) => i);
    if (isPlainObject(r)) return Object.keys(r);
    return [];
  }

  function utf8Length(s) {
    let n = 0;
    for (const ch of s) {
      const c = ch.codePointAt(0);
      n += c < 0x80 ? 1 : c < 0x800 ? 2 : c < 0x10000 ? 3 : 4;
    }
    return n;
  }

  const go = {
    bool(v) {
      if (v === null || v === undefined || v === false || v === 0 || v === '') return false;
      if (v === true) return true;
      if (typeof v === 'number') return !Number.isNaN(v) && v !== 0;
      if (typeof v === 'string') return v.length > 0;
      const r = raw(v);
      if (Array.isArray(r)) return r.length > 0;
      if (isPlainObject(r)) return Object.keys(r).length > 0;
      return true;
    },
    strval(v) {
      if (typeof v === 'string') return v;
      if (v === null || v === undefined) return '';
      if (typeof v === 'boolean') return v ? 'true' : 'false';
      if (typeof v === 'number') return String(v);
      return String(v);
    },
    // Integers beyond ±2^53 stay exact as decimal strings (see go.i64).
    intval(v) {
      if (typeof v === 'number') {
        const t = Math.trunc(v);
        return Number.isFinite(t) && !Number.isSafeInteger(t) ? BigInt(t).toString() : t;
      }
      if (typeof v === 'bigint') return Number.isSafeInteger(Number(v)) ? Number(v) : v.toString();
      if (typeof v === 'boolean') return v ? 1 : 0;
      const m = /^\s*([+-]?\d+)/.exec(String(v));
      if (!m) return 0;
      const n = Number(m[1]);
      return Number.isSafeInteger(n) ? n : BigInt(m[1]).toString();
    },
    floatval(v) {
      if (typeof v === 'number') return v;
      if (typeof v === 'boolean') return v ? 1 : 0;
      const n = parseFloat(String(v));
      return Number.isNaN(n) ? 0 : n;
    },
    get(obj, key, zero) {
      if (obj === null || obj === undefined) return zero;
      const v = obj[go.k(key)];
      return v === undefined ? zero : v;
    },
    add(a, b) {
      if (typeof a === 'string' || typeof b === 'string') {
        return (a === null || a === undefined ? '' : String(a)) + (b === null || b === undefined ? '' : String(b));
      }
      return (a === null || a === undefined ? 0 : Number(a)) + (b === null || b === undefined ? 0 : Number(b));
    },
    idiv(a, b) {
      return Math.trunc(a / b);
    },
    eq(a, b) {
      const ra = raw(a), rb = raw(b);
      if (ra === rb) return true;
      if (ra === null || rb === null || ra === undefined || rb === undefined) return ra == null && rb == null;
      if (typeof ra !== typeof rb) return false;
      if (Array.isArray(ra) && Array.isArray(rb)) {
        if (ra.length !== rb.length) return false;
        for (let i = 0; i < ra.length; i++) if (!go.eq(ra[i], rb[i])) return false;
        return true;
      }
      if (isPlainObject(ra) && isPlainObject(rb)) {
        const ka = Object.keys(ra), kb = Object.keys(rb);
        if (ka.length !== kb.length) return false;
        for (const k of ka) if (!Object.prototype.hasOwnProperty.call(rb, k) || !go.eq(ra[k], rb[k])) return false;
        return true;
      }
      return false;
    },
    copy(v) {
      const r = raw(v);
      if (Array.isArray(r)) return r.map((x) => go.copy(x));
      if (isPlainObject(r)) {
        const out = {};
        for (const k of Object.keys(r)) setOwn(out, k, go.copy(r[k]));
        return out;
      }
      return r;
    },
    // Map key guard emitted by the compiler around map index keys: "__proto__", "constructor" and
    // "prototype" become inert own keys, so m[k][k2] = v can never write to Object.prototype.
    k(key) {
      return typeof key === 'string' && PROTO_KEYS.has(key) ? '\u0000' + key : key;
    },
    put(obj, key, val) {
      if (obj && typeof obj === 'object') setOwn(obj, go.k(key), val);
      return val;
    },
    del(obj, key) {
      if (obj && typeof obj === 'object') delete obj[go.k(key)];
    },
    has(obj, key) {
      const r = raw(obj);
      return r !== null && typeof r === 'object' && Object.prototype.hasOwnProperty.call(r, go.k(key));
    },
    // A Go error value for a caught exception: null stays null; anything else gets an Error() method
    // (server errors also carry status and data, e.g. field validation errors)
    err(x) {
      if (x === null || x === undefined) return null;
      const e = typeof x === 'object' ? x : new Error(String(x));
      if (typeof e.Error !== 'function') {
        Object.defineProperty(e, 'Error', { value() { return String(this.message !== undefined ? this.message : this); }, configurable: true, writable: true });
      }
      return e;
    },
    values: valuesOf,
    entries: entriesOf,
    keys: keysOf,
    extend(factory) {
      Object.assign(go, factory({ go, php: go, global, raw, isPlainObject, isArrayLike, valuesOf, entriesOf, keysOf, utf8Length }));
    }
  };

  // ---------------------------------------------------------------------------------------------
  // URL safety (mirrors lyn.SafeURL / sanitizeURLAttr in lyn/node.go)

  const UNSAFE_URL = 'about:invalid#lyn-unsafe-url';
  const URL_ATTRS = new Set([
    'href', 'src', 'action', 'formaction', 'xlink:href', 'poster', 'cite', 'background', 'ping', 'srcset',
    'longdesc', 'manifest', 'codebase', 'dynsrc', 'lowsrc'
  ]);
  const IMAGE_URL_ATTRS = new Set(['src', 'poster', 'srcset']);

  /** Whether u is free of script-capable schemes (javascript:, vbscript:, data: unless an image is allowed). */
  function urlIsSafe(u, allowImageData) {
    let scheme = '';
    for (let i = 0; i < u.length; i++) {
      const c = u.charCodeAt(i);
      if (c <= 0x20 || c === 0x7f) continue; // browsers ignore control characters and whitespace here
      if (c === 58) break; // ':'
      if (c === 47 || c === 63 || c === 35) return true; // '/', '?', '#': relative URL
      if (scheme.length >= 16) return true;
      scheme += String.fromCharCode(c | 0x20);
    }
    if (scheme === 'javascript' || scheme === 'vbscript') return false;
    if (scheme === 'data') {
      if (!allowImageData) return false;
      let rest = '';
      for (let i = 0; i < u.length; i++) {
        const c = u.charCodeAt(i);
        if (c > 0x20 && c !== 0x7f) rest += u[i];
      }
      return rest.toLowerCase().startsWith('data:image/');
    }
    return true;
  }

  /** The value to set for URL attribute lowerName: val, or UNSAFE_URL when it uses a blocked scheme. */
  function sanitizeUrlAttr(lowerName, val) {
    if (!URL_ATTRS.has(lowerName)) return val;
    const allowImage = IMAGE_URL_ATTRS.has(lowerName);
    if (lowerName === 'srcset' || lowerName === 'ping') {
      for (const cand of val.split(',')) {
        const fields = cand.trim().split(/\s+/).filter((f) => f !== '');
        if (fields.length > 0 && !urlIsSafe(fields[0], allowImage)) return UNSAFE_URL;
        if (lowerName === 'ping' && fields.some((f) => !urlIsSafe(f, false))) return UNSAFE_URL;
      }
      return val;
    }
    return urlIsSafe(val, allowImage) ? val : UNSAFE_URL;
  }

  // ---------------------------------------------------------------------------------------------
  // Attributes

  /**
   * Sets a DOM attribute/property from a render value. URL attributes (href, src, action, ...) are checked
   * like the server does: javascript:/vbscript:/data: URLs become about:invalid#lyn-unsafe-url. `html` sets
   * innerHTML and is NOT sanitised: only pass trusted markup.
   */
  function applyAttr(el, name, val) {
    const attrName = name === 'className' ? 'class' : (name === 'htmlFor' ? 'for' : name);
    const lower = attrName.toLowerCase();
    // Inline event-handler and srcdoc attributes run data as script/HTML: never set them from bindings.
    if (lower.startsWith('on') || lower === 'srcdoc') return;

    if (attrName === 'html') {
      const next = val === null || val === undefined || val === false ? '' : go.strval(val);
      if (el.__lynHtml !== next) {
        el.innerHTML = next;
        el.__lynHtml = next;
      }
      return;
    }

    if (attrName === 'value' && 'value' in el) {
      const next = val === null || val === undefined || val === false ? '' : go.strval(val);
      if (el.value !== next) {
        el.value = next;
      }
      return;
    }

    if (attrName === 'checked' && 'checked' in el) {
      el.checked = go.bool(val);
      return;
    }

    if (BOOL_ATTRS.has(lower)) {
      const boolVal = go.bool(val);
      if (lower in el) el[lower] = boolVal;
      if (boolVal) el.setAttribute(attrName, ''); else el.removeAttribute(attrName);
      return;
    }

    if (attrName === 'style') {
      if (val && typeof val === 'object') {
        el.setAttribute('style', Object.entries(val)
          .filter(([, v]) => v !== null && v !== undefined && v !== false)
          .map(([k, v]) => k + ':' + go.strval(v)).join(';'));
      } else if (val === null || val === undefined || val === false) {
        el.removeAttribute('style');
      } else {
        el.setAttribute('style', go.strval(val));
      }
      return;
    }

    if (attrName === 'class') {
      let cls;
      if (Array.isArray(val)) {
        cls = val.filter((v) => go.bool(v)).map(go.strval).join(' ');
      } else if (val && typeof val === 'object') {
        cls = Object.entries(val).filter(([, v]) => go.bool(v)).map(([k, v]) => (/^\d+$/.test(k) ? go.strval(v) : k)).join(' ');
      } else {
        cls = val === null || val === undefined || val === false ? '' : go.strval(val);
      }
      if (cls === '') el.removeAttribute('class');
      else if (typeof el.className === 'string') el.className = cls;
      else el.setAttribute('class', cls);
      return;
    }

    if (val === null || val === undefined || val === false) {
      el.removeAttribute(attrName);
    } else if (val === true) {
      el.setAttribute(attrName, '');
    } else {
      el.setAttribute(attrName, sanitizeUrlAttr(lower, go.strval(val)));
    }
  }

  // ---------------------------------------------------------------------------------------------
  // Reactive Page helpers (title, head, redirect)

  function escCss(v) {
    return global.CSS && CSS.escape ? CSS.escape(v) : v;
  }

  function headKey(el) {
    const tag = el.tagName.toLowerCase();
    if (tag === 'meta') {
      const name = el.getAttribute('name');
      if (name) return 'meta[name="' + escCss(name) + '"]';
      const prop = el.getAttribute('property');
      if (prop) return 'meta[property="' + escCss(prop) + '"]';
    }
    if (tag === 'link') {
      const rel = (el.getAttribute('rel') || '').toLowerCase();
      if (rel === 'canonical' || rel === 'icon' || rel === 'shortcut icon') {
        return 'link[rel="' + rel + '"]';
      }
    }
    return null;
  }

  function syncHeadEl(dst, src) {
    const keep = new Set();
    for (const attr of Array.from(src.attributes)) {
      keep.add(attr.name);
      dst.setAttribute(attr.name, attr.value);
    }
    for (const attr of Array.from(dst.attributes)) {
      if (!keep.has(attr.name)) dst.removeAttribute(attr.name);
    }
  }

  function parseHead(str) {
    if (str === '') return [];
    const parsed = lyn.parseHtml('<!doctype html><html><head>' + str + '</head><body></body></html>');
    return parsed && parsed.head ? Array.from(parsed.head.children) : [];
  }

  function headStr(html) {
    return html === null || html === undefined || html === false ? '' : go.strval(html).trim();
  }

  function applyHead(html, slot) {
    const head = document.head;
    if (!head) return;
    const str = headStr(html);
    if (slot && slot.html === str) return;
    const prev = slot ? slot.nodes : [];
    const next = [];
    for (const item of parseHead(str)) {
      const key = headKey(item);
      const existing = key ? head.querySelector(key) : null;
      if (existing) {
        syncHeadEl(existing, item);
        next.push(existing);
      } else {
        const clone = item.cloneNode(true);
        head.appendChild(clone);
        next.push(clone);
      }
    }
    if (slot) {
      for (const old of prev) {
        if (next.indexOf(old) < 0 && old.parentNode === head) head.removeChild(old);
      }
      slot.nodes = next;
      slot.html = str;
    }
  }

  function seedHead(html, slot) {
    const head = document.head;
    if (!head) return;
    const str = headStr(html);
    slot.html = str;
    for (const item of parseHead(str)) {
      const key = headKey(item);
      const existing = key
        ? head.querySelector(key)
        : Array.from(head.children).find((c) => c.outerHTML === item.outerHTML);
      if (existing) slot.nodes.push(existing);
    }
  }

  // ---------------------------------------------------------------------------------------------
  // Islands

  function textOf(v) {
    if (v === null || v === undefined || typeof v === 'boolean') return '';
    return typeof v === 'object' && isArrayLike(v) ? valuesOf(v).map(textOf).join('') : go.strval(v);
  }

  /**
   * JSON.parse that keeps integers beyond ±2^53 (Go int64/uint64 IDs) as their exact decimal string instead of
   * a rounded number, where the browser exposes the source text (JSON.parse source access). Arithmetic on such
   * values is not supported; send them back to the server as they are (it accepts integer strings).
   */
  let bigWarned = false;
  function parseJSON(text, where) {
    return JSON.parse(text, function (key, value, ctx) {
      if (typeof value === 'number' && !Number.isSafeInteger(value) && Number.isInteger(value) &&
          ctx && typeof ctx.source === 'string' && /^-?\d+$/.test(ctx.source)) {
        if (!bigWarned && typeof console !== 'undefined' && console.warn) {
          bigWarned = true;
          console.warn('[Lyn] ' + (where || 'data') + ': integer ' + ctx.source + ' exceeds JavaScript number precision; it is kept as a string');
        }
        return ctx.source;
      }
      return value;
    });
  }

  function findStateScript(id) {
    const sel = 'script[type="application/json"][data-pe-state="' + escCss(id) + '"]';
    return document.querySelector(sel);
  }

  function hydrateIsland(rootEl, def, compName) {
    if (rootEl.__peHydrated) return;
    rootEl.__peHydrated = true;

    const id = rootEl.getAttribute('data-pe-id');
    // Markup belongs to the nearest island root, except children an island passed to another
    // island: the compiler wraps those in data-pe-own="<parent id>" so the parent keeps them.
    const owns = (el) => {
      const o = el && el.closest ? el.closest('[data-pe-id],[data-pe-own]') : null;
      if (!o) return false;
      return o.hasAttribute('data-pe-id') ? o === rootEl : o.getAttribute('data-pe-own') === id;
    };
    const stateScript = findStateScript(id);
    let initial = { state: {}, props: {} };
    if (stateScript) {
      try {
        initial = parseJSON(stateScript.textContent, compName);
      } catch (err) {
        report(err, compName, 'reading the server state (the island stays static)');
        return;
      }
    }

    const props = Object.assign({}, initial.props || {});
    if (initial.calls) {
      const server = need('server', compName);
      if (server) server.seed(initial.calls);
    }
    let scheduled = false;
    const schedule = () => {
      if (scheduled) return;
      scheduled = true;
      queueMicrotask(() => {
        scheduled = false;
        update();
      });
    };
    const target = Object.assign({}, initial.state || {});
    const shared = def.context ? need('context', compName) : null;
    if (shared) shared.bind(target, def.context, rootEl, schedule);
    const state = reactive(target, schedule);
    rootEl.__peState = state;

    let liveSpec = initial.live || null;
    if (!liveSpec && typeof rootEl.hasAttribute === 'function' && rootEl.hasAttribute('data-pe-live')) {
      try {
        liveSpec = JSON.parse(rootEl.getAttribute('data-pe-live'));
      } catch (err) {
        report(err, compName, 'reading data-pe-live');
      }
    }
    if (liveSpec) {
      const liveMod = need('live', compName);
      if (liveMod) liveMod.bind(state, liveSpec, rootEl);
    }

    const callCtrl = def.calls ? (() => {
      const callMod = need('call', compName);
      return callMod ? callMod.bind(state, target, props, def.calls, rootEl, compName) : null;
    })() : null;

    // An element id can mark several elements (markup repeated by a server-side loop): bind them all
    const elementsById = new Map();
    const addEl = (el) => {
      const key = el.getAttribute('data-pe-e');
      const list = elementsById.get(key);
      if (list) list.push(el); else elementsById.set(key, [el]);
    };
    if (rootEl.hasAttribute('data-pe-e')) addEl(rootEl);
    rootEl.querySelectorAll('[data-pe-e]').forEach((el) => {
      if (owns(el)) addEl(el);
    });

    const mounts = [];
    for (const ev of def.events || []) {
      for (const targetEl of elementsById.get(String(ev.el)) || []) {
        if (ev.event === 'mount') {
          mounts.push([targetEl, (el) => runHandler(ev.fn, [state, props, el], compName, 'onMount')]);
        } else {
          targetEl.addEventListener(ev.event, (e) => runHandler(ev.fn, [state, props, e], compName, ev.event + ' handler'));
        }
      }
    }

    if (def.handlers) {
      const marked = Array.from(rootEl.querySelectorAll('[data-pe-h]'));
      if (rootEl.hasAttribute('data-pe-h')) marked.push(rootEl);
      for (const el of marked) {
        for (const token of el.getAttribute('data-pe-h').split(/\s+/)) {
          const parts = token.split(':');
          if (parts.length !== 3 || parts[0] !== id) continue;
          const fn = def.handlers[parts[1]];
          if (fn) el.addEventListener(parts[2], (e) => runHandler(fn, [state, props, e], compName, parts[2] + ' handler'));
        }
      }
    }

    const textSlots = new Map();
    const blockStarts = new Map();
    const blockSlots = new Map();

    const walker = document.createTreeWalker(rootEl, NodeFilter.SHOW_COMMENT);
    let comment;
    while ((comment = walker.nextNode())) {
      const parentEl = comment.parentElement;
      if (parentEl && !owns(parentEl)) continue;
      const text = comment.nodeValue;
      if (text.startsWith('pe:t:')) {
        const slotId = text.slice(5);
        let next = comment.nextSibling;
        if (!next || next.nodeType !== Node.TEXT_NODE) {
          const tn = document.createTextNode('');
          comment.parentNode.insertBefore(tn, next);
          next = tn;
        }
        const list = textSlots.get(slotId);
        if (list) list.push(next); else textSlots.set(slotId, [next]);
      } else if (text.startsWith('pe:b:')) {
        blockStarts.set(text.slice(5), comment);
      } else if (text.startsWith('/pe:b:')) {
        const slotId = text.slice(6);
        const start = blockStarts.get(slotId);
        if (start) blockSlots.set(slotId, { start, end: comment });
      }
    }

    function updateTexts() {
      if (!def.texts) return;
      for (const [slotId, fn] of Object.entries(def.texts)) {
        const nodes = textSlots.get(slotId);
        if (!nodes) continue;
        try {
          const str = textOf(fn(state, props));
          for (const node of nodes) if (node.nodeValue !== str) node.nodeValue = str;
        } catch (err) {
          report(err, compName, 'updating text binding ' + slotId);
        }
      }
    }

    function updateAttrs() {
      if (!def.attrs) return false;
      let mayHaveIslands = false;
      for (const item of def.attrs) {
        const els = elementsById.get(String(item.el));
        if (!els) continue;
        try {
          const val = item.fn(state, props);
          for (const el of els) applyAttr(el, item.attr, val);
          if (item.attr === 'html') mayHaveIslands = true;
        } catch (err) {
          report(err, compName, 'updating attribute ' + item.attr);
        }
      }
      return mayHaveIslands;
    }

    const blocks = def.blocks && Object.keys(def.blocks).length > 0 ? need('blocks', compName) : null;
    function updateBlocks() {
      return blocks ? blocks.update(def.blocks, blockSlots, state, props, compName, target) : false;
    }

    const pageSlots = (def.page || []).map(() => ({ nodes: [] }));
    function updatePage() {
      if (!def.page) return;
      for (let i = 0; i < def.page.length; i++) {
        const item = def.page[i];
        const slot = pageSlots[i];
        try {
          const val = item.fn(state, props);
          if (item.kind === 'title') {
            if (val !== null && val !== undefined && val !== false) {
              if (slot.saved === undefined) slot.saved = document.title;
              const next = go.strval(val);
              if (document.title !== next) document.title = next;
            } else if (slot.saved !== undefined) {
              document.title = slot.saved;
              slot.saved = undefined;
            }
          } else if (item.kind === 'head') {
            applyHead(val, slot);
          } else if (item.kind === 'redirect') {
            if (val !== null && val !== undefined && val !== false && val !== '') {
              const dest = go.strval(val);
              if (slot.last !== dest) {
                slot.last = dest;
                lyn.navigate(dest, { replace: true });
              }
            } else {
              slot.last = undefined;
            }
          }
        } catch (err) {
          report(err, compName, 'updating Page.' + item.kind);
        }
      }
    }

    function syncSelects() {
      if (rootEl.tagName && rootEl.tagName.toLowerCase() === 'select' && rootEl.hasAttribute('value')) {
        const v = rootEl.getAttribute('value');
        if (rootEl.value !== v) rootEl.value = v;
      }
      if (typeof rootEl.querySelectorAll === 'function') {
        rootEl.querySelectorAll('select').forEach((sel) => {
          if (sel.closest && !owns(sel)) return;
          if (sel.hasAttribute && sel.hasAttribute('value')) {
            const v = sel.getAttribute('value');
            if (sel.value !== v) sel.value = v;
          }
        });
      }
      if (def.attrs) {
        for (const item of def.attrs) {
          if (item.attr !== 'value') continue;
          const els = (elementsById.get(String(item.el)) || []).filter((el) => el.tagName && el.tagName.toLowerCase() === 'select');
          if (els.length === 0) continue;
          try {
            const val = item.fn(state, props);
            for (const el of els) applyAttr(el, 'value', val);
          } catch (err) {
            report(err, compName, 'updating attribute value');
          }
        }
      }
    }

    const renderer = { update: schedule, name: compName };
    function rendering(fn) {
      const prev = lyn.rendering;
      lyn.rendering = renderer;
      try {
        return fn();
      } finally {
        lyn.rendering = prev;
      }
    }

    function update() {
      const [htmlChanged, blocksChanged] = rendering(() => {
        updateTexts();
        updatePage();
        return [updateAttrs(), updateBlocks()];
      });
      if (blocksChanged) syncSelects();
      if (htmlChanged || blocksChanged) hydrateAll();
    }

    rootEl.__peUpdate = update;

    rendering(updateBlocks);
    syncSelects();
    if (def.page) {
      for (let i = 0; i < def.page.length; i++) {
        if (def.page[i].kind === 'head') {
          try {
            seedHead(def.page[i].fn(state, props), pageSlots[i]);
          } catch (err) {
            report(err, compName, 'seeding Page.head');
          }
        }
      }
    }
    if (def.nav && typeof document.addEventListener === 'function') {
      const onNav = () => schedule();
      document.addEventListener('lyn:navigated', onNav);
      mounts.push([rootEl, () => () => document.removeEventListener('lyn:navigated', onNav), 'nav']);
    }
    if (callCtrl) {
      mounts.push([rootEl, () => { callCtrl.start(); return callCtrl.stop; }, 'call']);
    }
    for (const [el, fn, key] of mounts) mount(el, fn, key);
  }

  function hydrateAll() {
    const roots = document.querySelectorAll('[data-pe-id]');
    roots.forEach((root) => {
      const compName = root.getAttribute('data-pe-comp');
      if (compName && registry.has(compName)) {
        hydrateIsland(root, registry.get(compName), compName);
      }
    });
  }

  function need(name, compName) {
    if (!modules[name]) report(new Error('the "' + name + '" runtime module is not on the page'), compName, 'hydrating');
    return modules[name] || null;
  }

  function whenReady(fn) {
    if (typeof document !== 'undefined' && document.readyState === 'loading' && typeof document.addEventListener === 'function') {
      document.addEventListener('DOMContentLoaded', fn);
    } else if (typeof document !== 'undefined') {
      fn();
    }
  }

  function rpcUrl() {
    if (lyn.rpcUrl) return lyn.rpcUrl;
    if (typeof document !== 'undefined' && typeof document.querySelector === 'function') {
      const meta = document.querySelector('meta[name="lyn-rpc"]');
      if (meta && meta.getAttribute('content')) return meta.getAttribute('content');
    }
    return '/_lyn/rpc';
  }

  const lyn = {
    rpcUrl: null,
    rendering: null,
    register(name, def) {
      registry.set(name, def);
      if (typeof document !== 'undefined' && document.readyState !== 'loading') {
        hydrateAll();
      }
    },
    hydrateAll,
    unmount,
    extend(name, factory) {
      if (modules[name]) return;
      modules[name] = factory({ global, lyn, php: go, go, modules, report, runHandler, applyAttr, urlIsSafe, parseJSON, isPlainObject, reactive, raw, writes, hydrateAll, rpcUrl, whenReady, mount, unmount }) || {};
    },
    urlIsSafe,
    safeUrl: (u) => (urlIsSafe(String(u), false) ? String(u) : UNSAFE_URL),
    parseJSON,
    navigate(href, options) {
      const opts = options || {};
      if (!urlIsSafe(String(href), false)) {
        report(new Error('refused to navigate to an unsafe URL (javascript:, vbscript: or data:)'), null, 'navigate');
        return;
      }
      const here = new URL(global.location.href);
      const url = new URL(href, here.href);
      if (opts.shallow && !opts.reload && url.origin === here.origin && global.history) {
        const state = Object.assign({}, global.history.state || {}, { lyn: true, shallow: true });
        if (opts.replace) global.history.replaceState(state, '', url.href);
        else global.history.pushState(state, '', url.href);
        if (opts.title != null) document.title = String(opts.title);
        if (typeof document.dispatchEvent === 'function' && typeof global.CustomEvent === 'function') {
          document.dispatchEvent(new global.CustomEvent('lyn:navigated', { detail: { url: url.href, status: 200, shallow: true } }));
        }
        return;
      }
      if (opts.replace) global.location.replace(url.href); else global.location.assign(url.href);
    },
    head(html) {
      applyHead(html, null);
    },
    hmrMode: () => null,
    parseHtml(html) {
      return new DOMParser().parseFromString(html, 'text/html');
    },
    evalScript: null
  };

  /**
   * Memoises a component's derive function (its reactive locals, see the compiler's derive.go) per island
   * state and write clock: bindings read it many times per render, it runs once per state change.
   */
  function derive(fn) {
    const cache = new WeakMap();
    return (s, p) => {
      const now = clock;
      const path = global.location ? global.location.pathname : '';
      const key = s !== null && typeof s === 'object' ? s : derive;
      const hit = cache.get(key);
      if (hit && hit.t === now && hit.p === p && hit.path === path) return hit.v;
      const v = fn(s, p);
      cache.set(key, { t: now, p, path, v });
      return v;
    };
  }

  global.__lyn = lyn;
  global.__pe = Object.assign(global.__pe || {}, { go, php: go, derive, fn: (global.__pe && global.__pe.fn) || {} });

  whenReady(hydrateAll);
})(typeof window !== 'undefined' ? window : globalThis);
