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

  // Key order. A Go map is a plain JS object in the browser, and a JS object lists its integer-like keys ('0',
  // '10') first, in ascending order, then its other keys in the order they were added: map[string]int{"b": 1,
  // "10": 2} would list 10 before b, and JSON.parse would reorder the keys the server sent (Go's encoding/json
  // writes a map's keys sorted as strings: "10" before "2"). A map given an integer-like key out of JS's order
  // carries its real order in ORDER, a Map of its keys (as strings) kept by setOwn() and delKey(), and ownKeys()
  // lists them by it. ORDER is a non-enumerable symbol: JSON.stringify, Object.keys and spreads don't see it,
  // which is why maps are read, copied and serialized here, with ownKeys(), go.copy() and toJson().
  const ORDER = Symbol('lyn.order');
  /** Whether JS files key k (a string) among an object's integer keys, ahead of the others. */
  const isIndexKey = (k) => INDEX.test(k) && (k.length < 10 || Number(k) < 4294967295);
  const hide = (obj, sym, value) => Object.defineProperty(obj, sym, { value, writable: true, configurable: true, enumerable: false });

  /** An object's own keys (strings), in the order they were added. */
  function ownKeys(obj) {
    const order = obj[ORDER];
    if (!order) return Object.keys(obj);
    const out = [];
    for (const k of order.keys()) if (hasOwn(obj, k)) out.push(k);
    const all = Object.keys(obj);
    if (all.length !== out.length) {
      for (const k of all) if (!order.has(k)) out.push(k); // keys written past setOwn() go last
    }
    return out;
  }

  /** Before obj gets the new key k: records where it goes, when JS would put it elsewhere. */
  function track(obj, k) {
    let order = obj[ORDER];
    if (order) {
      order.delete(k); // one deleted past delKey(): added again, it goes last
      order.set(k, 1);
      return;
    }
    if (!isIndexKey(k)) return; // a string key goes last in JS too
    const keys = Object.keys(obj);
    if (keys.length === 0 || (isIndexKey(keys[keys.length - 1]) && Number(keys[keys.length - 1]) < Number(k))) {
      if (keys.length < 8) return; // still in JS's order; past a few keys, record the order from now on (it's cheaper than looking each time)
    }
    order = new Map();
    for (const x of keys) order.set(x, 1);
    order.set(k, 1);
    hide(obj, ORDER, order);
  }

  /** delete obj[key] on a map: the key leaves its place in the order too. */
  function delKey(obj, key) {
    const order = obj[ORDER];
    if (order) order.delete(String(key));
    return delete obj[key];
  }

  /** A new object with [key, value] pairs, in their order (a key given twice keeps its first place). */
  function orderedObject(pairs) {
    const out = {};
    for (const [k, v] of pairs) setOwn(out, k, v);
    return out;
  }

  /** v as JSON, objects' keys in their order (see ORDER). replacer as JSON.stringify's, applied first. */
  function toJson(v, space, replacer) {
    return JSON.stringify(v, function (k, x) {
      if (replacer) x = replacer.call(this, k, x);
      if (x === null || typeof x !== 'object' || Array.isArray(x)) return x;
      const r = raw(x);
      // JSON.stringify lists a proxy's keys from its ownKeys trap
      return r[ORDER] ? new Proxy(r, { ownKeys: () => ownKeys(r) }) : x;
    }, space);
  }

  /** Assigns obj[key] = val as an own data property, also for key "__proto__" (never re-prototypes obj). */
  function setOwn(obj, key, val) {
    if (typeof key !== 'symbol' && isPlainObject(obj) && !allProxies.has(obj) && !hasOwn(obj, key)) track(obj, String(key)); // (a map only)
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
          const ok = Array.isArray(t) ? Reflect.deleteProperty(t, key) : delKey(t, key);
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
    if (isPlainObject(r)) return r[ORDER] ? ownKeys(r).map((k) => r[k]) : Object.values(r);
    return [];
  }

  /**
   * A map key as Go has it: a JS object's keys are strings, so a map[int]V, map[float64]V or map[bool]V key is
   * turned back into its type (kind 'int', 'float' or 'bool', which the compiler passes from the map's static
   * type). An int key beyond ±2^53 stays its exact decimal string, as other such integers do. A key go.k() kept
   * away from the prototype ("\u0000__proto__") is the key the program wrote ("__proto__").
   */
  function goKey(k, kind) {
    if (k.charCodeAt(0) === 0 && PROTO_KEYS.has(k.slice(1))) return k.slice(1); // a key go.k() guarded
    if (kind === 'int') {
      const n = Number(k);
      return Number.isSafeInteger(n) || !/^-?\d+$/.test(k) ? n : k;
    }
    if (kind === 'float') return Number(k);
    if (kind === 'bool') return k === 'true';
    return k;
  }

  function entriesOf(v, kind) {
    if (v === null || v === undefined) return [];
    if (typeof v === 'string') {
      // Go ranges over a string's runes, keyed by byte offset
      const out = [];
      let off = 0;
      for (const ch of v) {
        const c = ch.codePointAt(0);
        const stray = c >= 0xdc80 && c <= 0xdcff;
        out.push([off, stray || (c >= 0xd800 && c <= 0xdfff) ? 0xfffd : c]); // an invalid byte is utf8.RuneError
        off += c < 0x80 ? 1 : c < 0x800 ? 2 : stray ? 1 : c < 0x10000 ? 3 : 4;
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
    if (isPlainObject(r)) return ownKeys(r).map((k) => [goKey(k, kind), r[k]]);
    return [];
  }

  function keysOf(v, kind) {
    if (v === null || v === undefined) return [];
    const r = raw(v);
    if (Array.isArray(r)) return r.map((_, i) => i);
    if (isPlainObject(r)) return ownKeys(r).map((k) => goKey(k, kind));
    return [];
  }

  // Go strings are bytes, JS strings UTF-16. A byte that isn't part of a valid UTF-8 character (the half of a
  // character that s[i:j] cut through) is held as the lone surrogate U+DC00+byte, a "stray byte", as Python's
  // surrogateescape does: len counts it as 1, joining strings joins the bytes again, and it is written out as
  // U+FFFD. Other lone surrogates (from the DOM) count as U+FFFD, as the server reads them.
  function isStray(c) {
    return c >= 0xdc80 && c <= 0xdcff;
  }

  function utf8Length(s) {
    let n = 0;
    for (const ch of s) {
      const c = ch.codePointAt(0);
      n += c < 0x80 ? 1 : c < 0x800 ? 2 : isStray(c) ? 1 : c < 0x10000 ? 3 : 4;
    }
    return n;
  }

  function utf8Bytes(s) {
    const out = [];
    for (const ch of String(s ?? '')) {
      const c = ch.codePointAt(0);
      if (c < 0x80) out.push(c);
      else if (c < 0x800) out.push(0xc0 | (c >> 6), 0x80 | (c & 63));
      else if (isStray(c)) out.push(c - 0xdc00);
      else if (c >= 0xd800 && c <= 0xdfff) out.push(0xef, 0xbf, 0xbd);
      else if (c < 0x10000) out.push(0xe0 | (c >> 12), 0x80 | ((c >> 6) & 63), 0x80 | (c & 63));
      else out.push(0xf0 | (c >> 18), 0x80 | ((c >> 12) & 63), 0x80 | ((c >> 6) & 63), 0x80 | (c & 63));
    }
    return out;
  }

  /** Bytes as a string, as Go reads them: valid UTF-8 as characters, any other byte as a stray byte. */
  function utf8Decode(b) {
    let out = '';
    for (let i = 0; i < b.length;) {
      const c = b[i];
      if (c < 0x80) {
        out += String.fromCharCode(c);
        i++;
        continue;
      }
      const n = c >= 0xc2 && c <= 0xdf ? 2 : c >= 0xe0 && c <= 0xef ? 3 : c >= 0xf0 && c <= 0xf4 ? 4 : 0;
      let cp = n === 2 ? c & 31 : n === 3 ? c & 15 : c & 7;
      let ok = n > 0 && i + n <= b.length;
      for (let j = 1; ok && j < n; j++) {
        if ((b[i + j] & 0xc0) !== 0x80) ok = false; else cp = (cp << 6) | (b[i + j] & 63);
      }
      if (ok && (cp < (n === 2 ? 0x80 : n === 3 ? 0x800 : 0x10000) || cp > 0x10ffff || (cp >= 0xd800 && cp <= 0xdfff))) ok = false;
      if (!ok) {
        out += String.fromCharCode(0xdc00 + c);
        i++;
        continue;
      }
      out += String.fromCodePoint(cp);
      i += n;
    }
    return out;
  }

  const STRAY = /[\udc80-\udcff]/u;
  /** s with stray bytes that together make a character joined again. */
  function fixBytes(s) {
    return STRAY.test(s) ? utf8Decode(utf8Bytes(s)) : s;
  }

  /** a + b for strings: stray bytes at the end of a and the start of b may make a character together. */
  function joinStr(a, b) {
    if (b === '' || !isStray(b.charCodeAt(0))) return a + b;
    let i = a.length;
    while (i > 0 && a.length - i < 3 && isStray(a.charCodeAt(i - 1)) && !(a.charCodeAt(i - 2) >= 0xd800 && a.charCodeAt(i - 2) <= 0xdbff)) i--;
    if (i === a.length) return a + b;
    let j = 1;
    while (j < b.length && j < 3 && isStray(b.charCodeAt(j))) j++;
    return a.slice(0, i) + utf8Decode(utf8Bytes(a.slice(i) + b.slice(0, j))) + b.slice(j);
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
      if (typeof v === 'number') {
        // as the server writes a float64 (strconv.FormatFloat(v, 'f', -1, 64)): 1e21 and 1e-7 without an exponent
        const s = String(v);
        return s.indexOf('e') < 0 ? s : plainDigits(s);
      }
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
        return joinStr(a === null || a === undefined ? '' : String(a), b === null || b === undefined ? '' : String(b));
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
        const keys = ownKeys(r);
        if (r[ORDER]) hide(out, ORDER, new Map(keys.map((k) => [k, 1])));
        for (const k of keys) setOwn(out, k, go.copy(r[k]));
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
      if (obj && typeof obj === 'object') setOwn(obj, go.k(key), val); // (through state's proxy, whose set trap keeps the order)
      return val;
    },
    del(obj, key) {
      if (obj && typeof obj === 'object') {
        if (raw(obj) !== obj || Array.isArray(obj)) delete obj[go.k(key)]; // through state's proxy, which re-renders
        else delKey(obj, go.k(key));
      }
    },
    /** A composite literal whose keys JS would reorder: [[key, value], ...] in source order. */
    object: orderedObject,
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
    // For the other modules: maps in insertion order (see ORDER)
    ownKeys: (obj) => ownKeys(raw(obj)),
    setKey: (obj, key, val) => setOwn(obj, key, val),
    delKey: (obj, key) => (raw(obj) !== obj ? delete obj[key] : delKey(obj, key)),
    json: toJson,
    parseJson: (text, where) => parseJSON(text, where),
    extend(factory) {
      Object.assign(go, factory({ go, php: go, global, raw, isPlainObject, isArrayLike, valuesOf, entriesOf, keysOf, utf8Length, utf8Bytes, utf8Decode, fixBytes, ownKeys, setKey: setOwn, delKey, orderedObject, toJson, parseJson: parseJSON, goKey, ORDER, hide }));
    }
  };

  /**
   * Go's order of two strings: by their UTF-8 bytes, which is code point order. JS's < compares UTF-16 code
   * units, which puts U+10000 and above (surrogate pairs) before U+E000..U+FFFF.
   */
  function byBytes(a, b) {
    if (a === b) return 0;
    const n = Math.min(a.length, b.length);
    for (let i = 0; i < n; i++) {
      let x = a.charCodeAt(i);
      let y = b.charCodeAt(i);
      if (x === y) continue;
      if (x >= 0xd800) x += x <= 0xdfff ? 0x2000 : -0x800;
      if (y >= 0xd800) y += y <= 0xdfff ? 0x2000 : -0x800;
      return x - y;
    }
    return a.length - b.length;
  }
  go.cmpStr = (a, b) => byBytes(String(a ?? ''), String(b ?? ''));

  /** A number in exponent form ("1.5e-7", "1e+21") written out in full ("0.00000015", "1000000000000000000000"). */
  function plainDigits(s) {
    const m = /^(-?)(\d)(?:\.(\d+))?e([+-]\d+)$/.exec(s);
    if (!m) return s; // Infinity, NaN
    const digits = m[2] + (m[3] || '');
    const point = 1 + Number(m[4]); // how many digits come before the point
    if (point <= 0) return m[1] + '0.' + '0'.repeat(-point) + digits;
    if (point >= digits.length) return m[1] + digits + '0'.repeat(point - digits.length);
    return m[1] + digits.slice(0, point) + '.' + digits.slice(point);
  }

  // ---------------------------------------------------------------------------------------------
  // URL safety (mirrors lyn.SafeURL / sanitizeURLAttr in lyn/node.go)

  const UNSAFE_URL = 'about:invalid#lyn-unsafe-url';
  const URL_ATTRS = new Set([
    'href', 'src', 'action', 'formaction', 'xlink:href', 'poster', 'cite', 'background', 'ping', 'srcset',
    'longdesc', 'manifest', 'codebase', 'dynsrc', 'lowsrc', 'data'
  ]);
  const IMAGE_URL_ATTRS = new Set(['src', 'poster', 'srcset']);
  // The elements that load those as an image: elsewhere (iframe, embed, object) an SVG document runs its script
  const IMAGE_TAGS = new Set(['img', 'picture', 'source', 'input', 'video']);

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

  /** The value to set for URL attribute lowerName of element lowerTag: val, or UNSAFE_URL when it uses a blocked scheme. */
  function sanitizeUrlAttr(lowerTag, lowerName, val) {
    if (!URL_ATTRS.has(lowerName)) return val;
    const allowImage = IMAGE_URL_ATTRS.has(lowerName) && IMAGE_TAGS.has(lowerTag);
    if (lowerName === 'srcset' || lowerName === 'ping') {
      for (const cand of val.split(',')) {
        const fields = cand.trim().split(/\s+/).filter((f) => f !== '');
        // (the whole candidate too, whitespace ignored as in one URL: " jav\tascript:...")
        if (fields.length > 0 && (!urlIsSafe(fields[0], allowImage) || !urlIsSafe(cand, allowImage))) return UNSAFE_URL;
        if (lowerName === 'ping' && fields.some((f) => !urlIsSafe(f, false))) return UNSAFE_URL;
      }
      return val;
    }
    return urlIsSafe(val, allowImage) ? val : UNSAFE_URL;
  }

  // ---------------------------------------------------------------------------------------------
  // Attributes

  /** A ; { or } in a style value stays part of it (as cssEscape in lyn/node.go). */
  function cssEscape(css) {
    return css.replace(/\\[\s\S]?|[;{}]/g, (m) => (m.length === 2 ? m : '\\' + m));
  }

  /**
   * Sets a DOM attribute/property from a render value. URL attributes (href, src, action, ...) are checked
   * like the server does: javascript:/vbscript:/data: URLs become about:invalid#lyn-unsafe-url. `html` sets
   * innerHTML and is NOT sanitised: only pass trusted markup. data-pe-html marks the element, as the server
   * does, so that island markers inside the HTML are never taken for the page's own (see inHtml).
   */
  function applyAttr(el, name, val) {
    const attrName = name === 'className' ? 'class' : (name === 'htmlFor' ? 'for' : name);
    const lower = attrName.toLowerCase();
    // Inline event-handler and srcdoc attributes run data as script/HTML: never set them from bindings.
    if (lower.startsWith('on') || lower === 'srcdoc') return;

    if (attrName === 'html') {
      const next = val === null || val === undefined || val === false ? '' : go.strval(val);
      if (el.__lynHtml !== next) {
        el.setAttribute('data-pe-html', '');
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
        // as lyn.formatStyle writes it: keys sorted (Go's map order is random), empty values left out
        const r = raw(val);
        el.setAttribute('style', Object.keys(r).sort(byBytes).map((k) => [k, r[k]])
          .filter(([, v]) => v !== null && v !== undefined && v !== false && v !== '')
          .map(([k, v]) => cssEscape(k) + ':' + cssEscape(go.strval(v))).join(';'));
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
        // map[string]bool: the keys whose value is true, sorted as lyn.formatClass does
        const r = raw(val);
        cls = Object.keys(r).filter((k) => go.bool(r[k])).sort(byBytes).join(' ');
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
      el.setAttribute(attrName, sanitizeUrlAttr(String(el.tagName || '').toLowerCase(), lower, go.strval(val)));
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
   * JSON.parse that keeps the order the text gives each object's keys (Go's encoding/json writes a map's keys
   * sorted as strings, "10" before "2"; JSON.parse would list "2" first, see ORDER), and keeps integers beyond
   * ±2^53 (Go int64/uint64 IDs) as their exact decimal string instead of a rounded number, where the browser
   * exposes the source text (JSON.parse source access). Arithmetic on such values is not supported; send them
   * back to the server as they are (it accepts integer strings).
   */
  let bigWarned = false;
  /** A JSON.parse reviver that keeps integers beyond ±2^53 as their decimal string (see parseJSON). */
  const bigInts = (where) => (key, value, ctx) => {
    if (typeof value === 'number' && !Number.isSafeInteger(value) && Number.isInteger(value) &&
        ctx && typeof ctx.source === 'string' && /^-?\d+$/.test(ctx.source)) {
      if (!bigWarned && typeof console !== 'undefined' && console.warn) {
        bigWarned = true;
        console.warn('[Lyn] ' + (where || 'data') + ': integer ' + ctx.source + ' exceeds JavaScript number precision; it is kept as a string');
      }
      return ctx.source;
    }
    return value;
  };
  // Only text with 16 digits in a row can hold an integer past 2^53, and only text with a "<digits>": key a map
  // JSON.parse would reorder: other text takes the native fast path.
  const LONG_DIGITS = /\d{16}/;
  const INDEX_KEY_IN_JSON = /"(?:0|[1-9]\d*)"\s*:/;
  function parseJSON(text, where) {
    if (typeof text !== 'string') return JSON.parse(text);
    const reviver = LONG_DIGITS.test(text) ? bigInts(where) : undefined;
    if (!INDEX_KEY_IN_JSON.test(text)) return JSON.parse(text, reviver);
    return unmark(JSON.parse(markKeys(text), reviver));
  }

  /** text with a \u0000 in front of each key that is an integer or starts with \u0000 (a scan: strings are skipped whole). */
  function markKeys(text) {
    let out = '';
    let last = 0;
    let i = text.indexOf('"');
    while (i !== -1) {
      let j = i;
      for (;;) {
        j = text.indexOf('"', j + 1);
        if (j === -1) return text; // not JSON: JSON.parse says so
        let b = j - 1;
        while (text.charCodeAt(b) === 92) b--;
        if ((j - 1 - b) % 2 === 0) break; // after an even number of backslashes: the string's end
      }
      let k = j + 1;
      let c = text.charCodeAt(k);
      while (c === 32 || c === 10 || c === 13 || c === 9) c = text.charCodeAt(++k);
      if (c === 58) { // a key
        const f = text.charCodeAt(i + 1);
        let mark = false;
        if (f >= 48 && f <= 57) {
          mark = f !== 48 || j === i + 2; // digits, without a leading 0
          for (let p = i + 2; mark && p < j; p++) {
            const d = text.charCodeAt(p);
            mark = d >= 48 && d <= 57;
          }
        } else if (f === 92) {
          mark = text.startsWith('\\u0000', i + 1);
        }
        if (mark) {
          out += text.slice(last, i + 1) + '\\u0000';
          last = i + 1;
        }
      }
      i = text.indexOf('"', j + 1);
    }
    return last === 0 ? text : out + text.slice(last);
  }

  /** parseJSON()'s second step: v with its objects' marked keys unmarked, in their order. */
  function unmark(v) {
    if (v === null || typeof v !== 'object') return v;
    if (Array.isArray(v)) {
      for (let i = 0; i < v.length; i++) {
        const x = v[i];
        if (x !== null && typeof x === 'object') v[i] = unmark(x);
      }
      return v;
    }
    let marks = false;
    for (const k in v) {
      if (k.charCodeAt(0) === 0) marks = true;
      const x = v[k];
      if (x !== null && typeof x === 'object') v[k] = unmark(x);
    }
    if (!marks) return v;
    const out = {};
    for (const k of Object.keys(v)) setOwn(out, k.charCodeAt(0) === 0 ? k.slice(1) : k, v[k]);
    return out;
  }

  /**
   * el.closest(selector) and node.parentElement as the browser defines them. A <form> answers el.closest or
   * el.parentElement with the control of that name, so <form><input name="closest"></form> in html={...} content
   * would otherwise throw here, or send a walk up the tree round in circles.
   */
  const nativeClosest = global.Element && global.Element.prototype.closest;
  const nativeParent = global.Node && global.Node.prototype && (Object.getOwnPropertyDescriptor(global.Node.prototype, 'parentElement') || {}).get;

  const closestOf = (el, selector) => (nativeClosest ? nativeClosest.call(el, selector) : el.closest ? el.closest(selector) : null);
  const parentElementOf = (node) => (nativeParent ? nativeParent.call(node) : node.parentElement);

  /**
   * Whether node is inside html={...} content. Island markers there (data-pe-id, data-pe-own, data-pe-e, data-pe-h,
   * comments) came with that HTML, which sanitizers keep, not from Lyn: taken for real ones, they would hydrate a
   * component or attach a handler wherever the HTML's author put them.
   */
  function inHtml(node) {
    const parent = parentElementOf(node);
    return !!parent && closestOf(parent, '[data-pe-html]') !== null;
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
    // Nothing inside html={...} content is anybody's. (The callers check inHtml first: elements there may not
    // even answer getAttribute.)
    const owns = (el) => {
      const o = el ? closestOf(el, '[data-pe-id],[data-pe-own]') : null;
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
        liveSpec = parseJSON(rootEl.getAttribute('data-pe-live'), compName);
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
      if (!inHtml(el) && owns(el)) addEl(el);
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
        if (el !== rootEl && inHtml(el)) continue;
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
      const parentEl = parentElementOf(comment);
      if (parentEl && (inHtml(comment) || !owns(parentEl))) continue;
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
      if (!def.attrs) return;
      for (const item of def.attrs) {
        const els = elementsById.get(String(item.el));
        if (!els) continue;
        try {
          const val = item.fn(state, props);
          for (const el of els) applyAttr(el, item.attr, val);
        } catch (err) {
          report(err, compName, 'updating attribute ' + item.attr);
        }
      }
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
          if (inHtml(sel) || (sel.closest && !owns(sel))) return;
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
      const blocksChanged = rendering(() => {
        updateTexts();
        updatePage();
        updateAttrs();
        return updateBlocks();
      });
      if (blocksChanged) {
        syncSelects();
        hydrateAll();
      }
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
      if (inHtml(root)) return;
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

  /** The folder the app lives in (App.Mount): '/shop' when the server functions are at /shop/_lyn/rpc, else ''. */
  function basePath() {
    const m = /^(\/.*)\/_lyn\/rpc$/.exec(rpcUrl());
    return m ? m[1] : '';
  }

  /** lyn.URL(): the path of one of the app's pages, with the folder the app lives in. */
  function url(path) {
    const p = String(path);
    const base = basePath();
    if (!base || !/^\/(?![/\\])/.test(p) || inBase(p, base)) return p;
    return p === '/' ? base : base + p;
  }

  function inBase(p, base) {
    return p.startsWith(base) && (p.length === base.length || '/?#'.indexOf(p.charAt(base.length)) >= 0);
  }

  const lyn = {
    rpcUrl: null,
    rendering: null,
    /**
     * Runs fn, the browser code of one component (its helpers and its register() call), so that an exception in it
     * is reported with the component's name instead of stopping the code of the components after it.
     */
    guard(name, fn) {
      try {
        fn();
      } catch (err) {
        report(err, name, 'registering');
      }
    },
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
      modules[name] = factory({ global, lyn, php: go, go, modules, report, runHandler, applyAttr, urlIsSafe, parseJSON, toJson, ownKeys, isPlainObject, reactive, raw, writes, hydrateAll, rpcUrl, whenReady, mount, unmount, inHtml, closestOf, parentElementOf }) || {};
    },
    urlIsSafe,
    safeUrl: (u) => (urlIsSafe(String(u), false) ? String(u) : UNSAFE_URL),
    parseJSON,
    url,
    /** lyn.PagePath(): the current path, without that folder. */
    path() {
      const p = global.location.pathname;
      const base = basePath();
      return base && inBase(p, base) ? p.slice(base.length) || '/' : p;
    },
    /** Whether the app serves this path: false for a page of the site around it. */
    owns(pathname) {
      const base = basePath();
      return !base || inBase(pathname, base);
    },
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
