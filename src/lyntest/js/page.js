'use strict';

// Runs inside a page of BrowserSession.RunJS (a vm context of its own, as a browser gives each document): makes
// the fake DOM of the runtime's tests behave like a browser for a test that clicks and types. Events with a
// capture and a bubble phase, CSS selectors, and what the browser itself does after a click or a submit.

const { FakeElement } = require('./fake-dom.js');
const { installBrowser, FakeDocument, serialize } = require('./fake-browser.js');

const VISIBLE_SKIP = new Set(['SCRIPT', 'STYLE', 'TEMPLATE']);

// --- Events ---------------------------------------------------------------------------------------------------

class Event {
  constructor(type, init) {
    Object.assign(this, { bubbles: false, cancelable: false }, init);
    this.type = type;
    this.defaultPrevented = false;
    this.target = this.target || null;
    this.currentTarget = null;
    this.timeStamp = Date.now();
    this.stopped = false;
    this.stoppedNow = false;
  }
  preventDefault() { if (this.cancelable) this.defaultPrevented = true; }
  stopPropagation() { this.stopped = true; }
  stopImmediatePropagation() { this.stopped = true; this.stoppedNow = true; }
  get cancelBubble() { return this.stopped; }
  set cancelBubble(v) { if (v) this.stopped = true; }
}
class CustomEvent extends Event {
  constructor(type, init) { super(type, init); if (this.detail === undefined) this.detail = null; }
}

const listenersOf = new WeakMap();
const isCapture = (opts) => opts === true || !!(opts && opts.capture);

function addEventListener(type, fn, opts) {
  if (!fn) return;
  const target = this || global;
  if (!listenersOf.has(target)) listenersOf.set(target, []);
  const list = listenersOf.get(target);
  const capture = isCapture(opts);
  if (list.some((l) => l.type === type && l.fn === fn && l.capture === capture)) return;
  const entry = { type, fn, capture, once: !!(opts && opts.once) };
  list.push(entry);
  if (opts && opts.signal) opts.signal.addEventListener('abort', () => removeEventListener.call(target, type, fn, opts));
}

function removeEventListener(type, fn, opts) {
  const list = listenersOf.get(this || global) || [];
  const i = list.findIndex((l) => l.type === type && l.fn === fn && l.capture === isCapture(opts));
  if (i >= 0) list.splice(i, 1);
}

function dispatchEvent(ev) {
  ev.target = ev.target || this;
  const path = [this];
  if (this !== global) {
    for (let n = this.parentNode; n; n = n.parentNode) path.push(n);
    if (path[path.length - 1] === global.document) path.push(global);
  }
  const call = (node, capture) => {
    ev.currentTarget = node;
    for (const l of [...(listenersOf.get(node) || [])]) {
      if (l.type !== ev.type || (node !== this && l.capture !== capture) || ev.stoppedNow) continue;
      if (l.once) removeEventListener.call(node, l.type, l.fn, l.capture);
      try {
        if (typeof l.fn === 'function') l.fn.call(node, ev); else l.fn.handleEvent(ev);
      } catch (error) {
        uncaught(error);
      }
    }
  };
  for (let i = path.length - 1; i > 0 && !ev.stopped; i--) call(path[i], true);
  if (!ev.stopped) call(this, false);
  for (let i = 1; i < path.length && ev.bubbles && !ev.stopped; i++) call(path[i], false);
  ev.currentTarget = null;
  return !ev.defaultPrevented;
}

const errors = [];
function uncaught(error) {
  const ev = new Event('error', { cancelable: true, error, message: String((error && error.message) || error) });
  global.dispatchEvent(ev);
  if (!ev.defaultPrevented) errors.push('uncaught ' + describe(error));
}
function describe(error) {
  return error && error.stack ? String(error.stack).split('\n').slice(0, 3).join(' ') : String(error);
}

// --- Selectors ------------------------------------------------------------------------------------------------
// Compounds of tag, #id, .class and [attr], [attr=v], ^=, $=, *=, ~=, with the combinators " ", ">", "+" and "~".

const parsed = new Map();
function parseSelector(selector) {
  if (parsed.has(selector)) return parsed.get(selector);
  const bad = () => new Error('lyntest: the selector ' + JSON.stringify(selector) + ' isn\'t supported (use tag, #id, .class, [attr], [attr=value], " " and ">")');
  const groups = [[]];
  let rest = selector.trim();
  let comb = '';
  while (rest) {
    let m = /^(\*|[a-zA-Z][\w-]*)?((?:#[\w-]+|\.(?:\\.|[\w-])+|\[\s*[\w:-]+\s*(?:[\^$*~]?=\s*(?:"(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'|[^\s\]]+)\s*)?\])*)/.exec(rest);
    if (!m[0]) throw bad();
    const simple = { comb, tag: m[1] && m[1] !== '*' ? m[1].toUpperCase() : '', tests: [] };
    for (const p of m[2].matchAll(/#([\w-]+)|\.((?:\\.|[\w-])+)|\[\s*([\w:-]+)\s*(?:([\^$*~]?=)\s*(?:"((?:[^"\\]|\\.)*)"|'((?:[^'\\]|\\.)*)'|([^\s\]]+))\s*)?\]/g)) {
      const value = (p[5] ?? p[6] ?? p[7] ?? '').replace(/\\(.)/g, '$1');
      if (p[1]) simple.tests.push(['id', '=', p[1]]);
      else if (p[2]) simple.tests.push(['class', '~=', p[2].replace(/\\(.)/g, '$1')]);
      else simple.tests.push([p[3], p[4] || '', value]);
    }
    groups[groups.length - 1].push(simple);
    rest = rest.slice(m[0].length);
    m = /^\s*([,>+~])\s*|^\s+/.exec(rest);
    if (m) {
      rest = rest.slice(m[0].length);
      if (m[1] === ',') { groups.push([]); comb = ''; } else comb = m[1] || ' ';
      if (!rest && m[1]) throw bad();
    } else if (rest) throw bad();
  }
  if (!groups[0].length) throw bad();
  parsed.set(selector, groups);
  return groups;
}

function matchesSimple(el, simple) {
  if (simple.tag && el.tagName.toUpperCase() !== simple.tag) return false;
  return simple.tests.every(([name, op, want]) => {
    if (!el.attrs.has(name)) return false;
    const got = el.attrs.get(name);
    switch (op) {
      case '': return true;
      case '=': return got === want;
      case '^=': return want !== '' && got.startsWith(want);
      case '$=': return want !== '' && got.endsWith(want);
      case '*=': return want !== '' && got.includes(want);
      default: return got.split(/\s+/).includes(want);
    }
  });
}

function matchesFrom(el, chain, i) {
  if (!matchesSimple(el, chain[i])) return false;
  if (i === 0) return true;
  const up = (n) => (n.parentNode && n.parentNode.nodeType === 1 ? n.parentNode : null);
  const siblings = () => {
    const all = el.parentNode ? el.parentNode.childNodes.filter((n) => n.nodeType === 1) : [];
    return all.slice(0, all.indexOf(el)).reverse();
  };
  switch (chain[i].comb) {
    case '>': return !!up(el) && matchesFrom(up(el), chain, i - 1);
    case '+': return siblings().slice(0, 1).some((n) => matchesFrom(n, chain, i - 1));
    case '~': return siblings().some((n) => matchesFrom(n, chain, i - 1));
    default:
      for (let n = up(el); n; n = up(n)) if (matchesFrom(n, chain, i - 1)) return true;
      return false;
  }
}

const matches = (el, selector) => parseSelector(selector).some((chain) => matchesFrom(el, chain, chain.length - 1));

// --- The DOM ----------------------------------------------------------------------------------------------------

const proto = FakeElement.prototype;
for (const target of [proto, FakeDocument.prototype]) Object.assign(target, { addEventListener, removeEventListener, dispatchEvent });
proto.matches = function (selector) { return matches(this, selector); };
proto.closest = function (selector) {
  for (let n = this; n && n.nodeType === 1; n = n.parentNode) if (matches(n, selector)) return n;
  return null;
};
proto.querySelectorAll = function (selector) {
  const out = [];
  const walk = (n) => n.childNodes.forEach((c) => {
    if (c.nodeType === 1 && matches(c, selector)) out.push(c);
    if (c.nodeType === 1 || c.nodeType === 11) walk(c);
  });
  walk(this);
  return out;
};
proto.focus = function () {
  const doc = global.document;
  const before = doc.activeElement;
  if (before === this) return;
  if (before && before !== doc.body && before.isConnected) blur(before);
  doc.activeElement = this;
  this.dispatchEvent(new Event('focus'));
  this.dispatchEvent(new Event('focusin', { bubbles: true }));
};
proto.blur = function () {
  if (global.document.activeElement === this) blur(this);
};
function blur(el) {
  global.document.activeElement = global.document.body;
  el.dispatchEvent(new Event('blur'));
  el.dispatchEvent(new Event('focusout', { bubbles: true }));
}
proto.click = function () { click(this); };
proto.select = function () { this.setSelectionRange(0, String(this.value).length); };
proto.getBoundingClientRect = () => ({ x: 0, y: 0, top: 0, left: 0, right: 0, bottom: 0, width: 0, height: 0 });
proto.reset = function () { for (const el of controls(this)) el.value = el.attrs.get('value') || ''; };
proto.requestSubmit = function () { submit(this, null); };
for (const name of ['id', 'name', 'type', 'title', 'placeholder']) {
  Object.defineProperty(proto, name, {
    get() { return this.attrs.get(name) || ''; },
    set(v) { this.setAttribute(name, v); },
  });
}
Object.defineProperty(proto, 'href', {
  get() { return this.attrs.has('href') ? new URL(this.attrs.get('href'), global.location.href).href : ''; },
  set(v) { this.setAttribute('href', v); },
});
Object.defineProperty(proto, 'form', { get() { return formOf(this); } });
Object.defineProperty(proto, 'classList', {
  get() {
    const el = this;
    const list = () => (el.attrs.get('class') || '').split(/\s+/).filter(Boolean);
    const save = (l) => el.attrs.set('class', l.join(' '));
    const classes = {
      contains: (c) => list().includes(c),
      add: (...cs) => save([...new Set([...list(), ...cs])]),
      remove: (...cs) => save(list().filter((c) => !cs.includes(c))),
      toggle(c, force) {
        const on = force === undefined ? !list().includes(c) : !!force;
        classes[on ? 'add' : 'remove'](c);
        return on;
      },
    };
    return classes;
  },
});
Object.defineProperty(proto, 'dataset', {
  get() {
    const attr = (k) => 'data-' + k.replace(/[A-Z]/g, (c) => '-' + c.toLowerCase());
    return new Proxy({}, {
      get: (_, k) => (typeof k === 'string' && this.attrs.has(attr(k)) ? this.attrs.get(attr(k)) : undefined),
      set: (_, k, v) => { this.setAttribute(attr(k), v); return true; },
      has: (_, k) => this.attrs.has(attr(k)),
    });
  },
});

const tagOf = (el) => el.tagName.toUpperCase();
const typeOf = (el) => (tagOf(el) === 'INPUT' ? (el.attrs.get('type') || 'text').toLowerCase() : tagOf(el) === 'BUTTON' ? (el.attrs.get('type') || 'submit').toLowerCase() : '');
const isDisabled = (el) => !!el.disabled && el.attrs.get('disabled') !== 'false';
const controls = (form) => form.querySelectorAll('input, select, textarea').filter((el) => formOf(el) === form);

function formOf(el) {
  const id = el.attrs.get('form');
  if (id) return global.document.getElementById(id);
  return proto.closest.call(el, 'form');
}

function optionValue(o) { return o.attrs.has('value') ? o.attrs.get('value') : o.textContent.trim(); }
function valueOf(el) {
  if (tagOf(el) !== 'SELECT' || el.value !== '') return String(el.value);
  const options = el.querySelectorAll('option');
  const chosen = options.find((o) => o.attrs.has('selected')) || options[0];
  return chosen ? optionValue(chosen) : '';
}

function visibleText(node) {
  if (node.nodeType === 3) return node.nodeValue;
  if (node.nodeType === 1 && VISIBLE_SKIP.has(tagOf(node))) return '';
  return node.childNodes.map(visibleText).join('');
}

// --- What a person does ---------------------------------------------------------------------------------------

const fire = (el, type, init) => el.dispatchEvent(new Event(type, Object.assign({ bubbles: true, cancelable: true, composed: true, button: 0, detail: 1 }, init)));

function click(el) {
  const control = proto.closest.call(el, 'button, input, select, textarea');
  if (control && isDisabled(control)) return 'it is disabled';
  (proto.closest.call(el, 'button, input, select, textarea, a[href], [tabindex]') || { focus() {} }).focus();
  const toggles = tagOf(el) === 'INPUT' && (typeOf(el) === 'checkbox' || typeOf(el) === 'radio');
  const group = toggles && typeOf(el) === 'radio'
    ? (formOf(el) || global.document).querySelectorAll('input').filter((o) => typeOf(o) === 'radio' && o.name === el.name) : [el];
  const before = group.map((o) => o.checked);
  if (toggles) {
    const on = typeOf(el) === 'radio' || !el.checked;
    group.forEach((o) => { o.checked = false; });
    el.checked = on;
  }
  fire(el, 'pointerdown');
  fire(el, 'mousedown');
  fire(el, 'pointerup');
  fire(el, 'mouseup');
  if (!fire(el, 'click')) {
    if (toggles) group.forEach((o, i) => { o.checked = before[i]; });
    return '';
  }
  if (toggles) {
    if (before[group.indexOf(el)] !== el.checked) {
      fire(el, 'input', { cancelable: false });
      fire(el, 'change', { cancelable: false });
    }
    return '';
  }
  const label = proto.closest.call(el, 'label');
  if (label && !control) {
    const target = label.attrs.get('for') ? global.document.getElementById(label.attrs.get('for')) : label.querySelector('input, select, textarea, button');
    return target ? click(target) : '';
  }
  if (control && (typeOf(control) === 'submit' || typeOf(control) === 'image') && formOf(control)) submit(formOf(control), control);
  else if (control && typeOf(control) === 'reset' && formOf(control)) formOf(control).reset();
  const link = !control && proto.closest.call(el, 'a[href]');
  if (link && !link.attrs.has('download') && !/^\s*javascript:/i.test(link.attrs.get('href'))) host.open({ url: link.href });
  return '';
}

function submit(form, button) {
  if (!form.attrs.has('novalidate') && !(button && button.attrs.has('formnovalidate'))) {
    const empty = controls(form).find((el) => el.attrs.has('required') && !isDisabled(el)
      && (typeOf(el) === 'checkbox' ? !el.checked : typeOf(el) === 'radio' ? !controls(form).some((o) => o.name === el.name && o.checked) : valueOf(el) === ''));
    if (empty) {
      host.note('the form was not sent: ' + serialize(empty).replace(/>[^]*/, '>') + ' is required and empty');
      return;
    }
  }
  if (!form.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true, submitter: button }))) return;
  const data = [];
  for (const el of controls(form)) {
    if (!el.name || isDisabled(el) || ['submit', 'button', 'reset', 'image', 'file'].includes(typeOf(el))) continue;
    if ((typeOf(el) === 'checkbox' || typeOf(el) === 'radio') && !el.checked) continue;
    data.push([el.name, valueOf(el) || (typeOf(el) === 'checkbox' && !el.attrs.has('value') ? 'on' : '')]);
  }
  if (button && button.name) data.push([button.name, valueOf(button)]);
  const attr = (name, fallback) => (button && button.attrs.get('form' + name)) || form.attrs.get(name) || fallback;
  const url = new URL(attr('action', global.location.href), global.location.href);
  const body = new URLSearchParams(data).toString();
  if (attr('method', 'get').toLowerCase() === 'post') host.open({ url: url.href, method: 'POST', body });
  else { url.search = body; url.hash = ''; host.open({ url: url.href }); }
}

function type(el, value) {
  if (!['INPUT', 'TEXTAREA', 'SELECT'].includes(tagOf(el))) return 'it is a <' + tagOf(el).toLowerCase() + '>, not a field';
  if (['checkbox', 'radio', 'submit', 'button', 'reset', 'file'].includes(typeOf(el))) return 'it is an input of type ' + typeOf(el) + (typeOf(el) === 'file' ? ' (test uploads with PostMultipart)' : ': use Click');
  if (isDisabled(el)) return 'it is disabled';
  if (el.attrs.has('readonly')) return 'it is read-only';
  if (tagOf(el) === 'SELECT') {
    const options = el.querySelectorAll('option');
    const option = options.find((o) => optionValue(o) === value) || options.find((o) => o.textContent.trim() === value);
    if (!option) return 'it has no option ' + JSON.stringify(value) + ' (it has ' + options.map((o) => JSON.stringify(optionValue(o))).join(', ') + ')';
    value = optionValue(option);
  }
  el.focus();
  el.value = value;
  fire(el, 'input', { cancelable: false, data: value });
  fire(el, 'change', { cancelable: false });
  return '';
}

function drag(source, target) {
  if ((source.attrs.get('draggable') || 'false') === 'false' && !proto.closest.call(source, '[draggable="true"]')) return 'the source isn\'t draggable (draggable="true")';
  const data = new Map();
  const dataTransfer = { effectAllowed: 'all', dropEffect: 'none', files: [], items: [], get types() { return [...data.keys()]; }, setData: (k, v) => data.set(k, String(v)), getData: (k) => data.get(k) || '', clearData: () => data.clear(), setDragImage() {} };
  if (!fire(source, 'dragstart', { dataTransfer })) return 'its dragstart handler prevented the drag';
  fire(target, 'dragenter', { dataTransfer });
  const accepted = !fire(target, 'dragover', { dataTransfer });
  if (accepted) fire(target, 'drop', { dataTransfer });
  fire(source, 'dragend', { dataTransfer });
  return accepted ? '' : 'the target doesn\'t accept drops (its onDragOver must call e.preventDefault())';
}

// --- The page -----------------------------------------------------------------------------------------------------

let host;

/** Shows html as the document at location; h has the parts of the browser that outlive a page. */
module.exports = function openPage(html, h) {
  host = h;
  installBrowser({ '/': { body: html } }, '/', 'http://example.test');
  listenersOf.delete(global);
  Object.assign(global, {
    Event, CustomEvent, UIEvent: Event, MouseEvent: Event, PointerEvent: Event, KeyboardEvent: Event, InputEvent: Event, SubmitEvent: Event, DragEvent: Event, FocusEvent: Event,
    addEventListener, removeEventListener, dispatchEvent,
    location: h.location, history: h.history, fetch: h.fetch, localStorage: h.localStorage, sessionStorage: h.sessionStorage,
    alert: (m) => h.note('alert: ' + m), confirm: (m) => { h.note('confirm: ' + m + ' (answered yes)'); return true; }, prompt: (m, v) => v || '',
    matchMedia: (media) => ({ media, matches: false, addEventListener() {}, removeEventListener() {} }),
    requestAnimationFrame: (fn) => setTimeout(() => fn(performance.now()), 0), cancelAnimationFrame: (id) => clearTimeout(id),
    getComputedStyle: (el) => el.style, innerWidth: 1280, innerHeight: 800, navigator: { userAgent: 'lyntest', language: 'en', onLine: true, clipboard: { writeText: async () => {} } },
  });
  global.self = global;
  const doc = global.document;
  Object.defineProperty(doc, 'cookie', { get: () => '', set() {} });
  Object.defineProperty(doc, 'location', { get: () => h.location });
  Object.assign(doc, { visibilityState: 'visible', hidden: false, defaultView: global, readyState: 'loading', activeElement: doc.body });
  global.addEventListener('lyn:error', (ev) => errors.push(describeLynError(ev.detail)));
  return {
    errors,
    uncaught,
    scripts: doc.querySelectorAll('script').map((s) => ({ src: s.attrs.get('src') || '', type: (s.attrs.get('type') || '').toLowerCase(), code: s.textContent })),
    // After the runtime's own script: how it parses the HTML of the next page, and runs its components
    ready() {
      if (global.__lyn) {
        global.__lyn.parseHtml = (text) => new FakeDocument(text);
        global.__lyn.evalScript = (code) => (0, eval)(code);
      }
    },
    loaded() {
      doc.readyState = 'interactive';
      doc.dispatchEvent(new Event('DOMContentLoaded', { bubbles: true }));
      doc.readyState = 'complete';
      global.dispatchEvent(new Event('load'));
    },
    popstate: (state) => global.dispatchEvent(new Event('popstate', { state })),
    $: (sel) => doc.querySelector(sel),
    byText(text, tag) {
      for (const t of tag ? [tag] : ['button', 'a']) {
        const all = doc.querySelectorAll(t);
        const el = all.find((e) => visibleText(e).trim() === text) || all.find((e) => visibleText(e).includes(text));
        if (el) return el;
      }
      return null;
    },
    click,
    type,
    drag,
    text: (el) => visibleText(el || doc.body || doc.documentElement),
    title: () => doc.title.trim(),
    html: () => '<!DOCTYPE html>' + serialize(doc.documentElement),
    states() {
      const out = {};
      for (const el of doc.querySelectorAll('[data-pe-id]')) out[el.attrs.get('data-pe-id')] = el.__peState || {};
      return JSON.stringify(out);
    },
  };
};

function describeLynError(detail) {
  const d = detail || {};
  return [d.component, d.where, describe(d.error)].filter(Boolean).join(': ');
}
