// Go standard library helpers available in browser-compiled expressions & handlers.
// Tree-shaken per page into __pe.go.extend(...) via runtime/dist/go.json.
(({ go, global, raw, isPlainObject, isArrayLike, valuesOf, entriesOf, keysOf, utf8Length }) => {
  function padStr(str, width, ch, left) {
    if (!width || str.length >= width) return str;
    const fill = ch.repeat(width - str.length);
    return left ? str + fill : fill + str;
  }

  function utf8Bytes(s) {
    const out = [];
    for (const ch of String(s ?? '')) {
      const c = ch.codePointAt(0);
      if (c < 0x80) out.push(c);
      else if (c < 0x800) out.push(0xc0 | (c >> 6), 0x80 | (c & 63));
      else if (c < 0x10000) out.push(0xe0 | (c >> 12), 0x80 | ((c >> 6) & 63), 0x80 | (c & 63));
      else out.push(0xf0 | (c >> 18), 0x80 | ((c >> 12) & 63), 0x80 | ((c >> 6) & 63), 0x80 | (c & 63));
    }
    return out;
  }

  function utf8Decode(b) {
    let out = '';
    for (let i = 0; i < b.length;) {
      const c = b[i];
      const n = c < 0x80 ? 1 : c >= 0xf0 ? 4 : c >= 0xe0 ? 3 : c >= 0xc0 ? 2 : 0;
      let cp = n === 1 ? c : n === 2 ? c & 31 : n === 3 ? c & 15 : c & 7;
      let ok = n > 0 && i + n <= b.length;
      for (let j = 1; ok && j < n; j++) {
        if ((b[i + j] & 0xc0) !== 0x80) ok = false; else cp = (cp << 6) | (b[i + j] & 63);
      }
      if (!ok) {
        out += '\ufffd';
        i++;
        continue;
      }
      out += String.fromCodePoint(cp);
      i += n;
    }
    return out;
  }

  function numError(fn, s, msg) {
    return go.err(new Error('strconv.' + fn + ': parsing ' + JSON.stringify(String(s ?? '')) + ': ' + msg));
  }

  function zState() {
    // Not just any value: an element with id="__lynZ" is window.__lynZ until something is assigned there
    const z = global.__lynZ;
    if (!z || Object.getPrototypeOf(z) !== Object.prototype) {
      global.__lynZ = {
        layers: { base: 0, sticky: 100, dropdown: 200, overlay: 300, drawer: 400, modal: 500, popover: 600, toast: 700, tooltip: 800 },
        stacks: {}
      };
    }
    return global.__lynZ;
  }

  /** cmp.Compare for Go's ordered types: numbers by value (int64s past 2^53 are decimal strings), strings by their bytes. */
  function cmpOrdered(a, b) {
    if (typeof a === 'number' && typeof b === 'number') {
      if (a !== a) return b !== b ? 0 : -1; // NaN first, as cmp.Compare
      if (b !== b) return 1;
      return a < b ? -1 : a > b ? 1 : 0;
    }
    if (typeof a === 'string' && typeof b === 'string') return go.cmpStr(a, b);
    if (Number.isInteger(Number(a)) && Number.isInteger(Number(b))) {
      const x = BigInt(a), y = BigInt(b); // an int64 beyond 2^53 (a decimal string) and a number
      return x < y ? -1 : x > y ? 1 : 0;
    }
    return a < b ? -1 : a > b ? 1 : 0;
  }

  function permList() {
    if (Array.isArray(global.__lyn_permissions)) return global.__lyn_permissions;
    if (typeof document !== 'undefined' && typeof document.querySelector === 'function') {
      const meta = document.querySelector('meta[name="lyn-permissions"]');
      const raw = meta ? (meta.getAttribute('content') || '') : '';
      if (global.__lyn_perm_raw === raw && Array.isArray(global.__lyn_perm_cache)) {
        return global.__lyn_perm_cache;
      }
      global.__lyn_perm_raw = raw;
      try {
        const parsed = raw ? JSON.parse(raw) : [];
        global.__lyn_perm_cache = Array.isArray(parsed) ? parsed : [];
        return global.__lyn_perm_cache;
      } catch (_) {
        global.__lyn_perm_cache = [];
        return [];
      }
    }
    return [];
  }

  return {
    // --- Go builtins
    len(v) {
      if (v === null || v === undefined) return 0;
      if (typeof v === 'string') return utf8Length(v);
      const r = raw(v);
      if (Array.isArray(r)) return r.length;
      if (isPlainObject(r)) return Object.keys(r).length;
      return 0;
    },
    append(slice, ...items) {
      const r = raw(slice);
      const base = Array.isArray(r) ? r.slice() : [];
      base.push(...items);
      return base;
    },
    min(...vals) {
      let best = vals[0];
      for (let i = 1; i < vals.length; i++) if (vals[i] < best) best = vals[i];
      return best;
    },
    max(...vals) {
      let best = vals[0];
      for (let i = 1; i < vals.length; i++) if (vals[i] > best) best = vals[i];
      return best;
    },
    sum(v) {
      let total = 0;
      for (const x of valuesOf(v)) total += Number(x) || 0;
      return total;
    },
    formatNumber(val, decimals) {
      const n = Number(val) || 0;
      const d = decimals === undefined ? 0 : Math.max(0, Math.trunc(decimals));
      const fixed = n.toFixed(d);
      const parts = fixed.split('.');
      parts[0] = parts[0].replace(/\B(?=(\d{3})+(?!\d))/g, ',');
      return parts.join('.');
    },
    jsonEncode(v) {
      return go.json(v);
    },
    substr(s, start, length) {
      const arr = Array.from(String(s ?? ''));
      const n = arr.length;
      let st = Math.trunc(Number(start) || 0);
      const len = Math.trunc(Number(length) || 0);
      if (st < 0) st = Math.max(0, n + st);
      if (st >= n || len <= 0) return '';
      return arr.slice(st, st + len).join('');
    },

    // --- fmt
    fmt_Sprintf(format, ...args) {
      let idx = 0;
      return String(format).replace(/%([-+# 0]*)(\d+)?(?:\.(\d+))?([vTtsdfFeEgGbxXoq%])/g, (_, flags, widthStr, precStr, verb) => {
        if (verb === '%') return '%';
        const val = args[idx++];
        const left = flags.includes('-');
        const zero = flags.includes('0') && !left;
        const plus = flags.includes('+');
        const width = widthStr ? parseInt(widthStr, 10) : 0;
        const hasPrec = precStr !== undefined;
        const prec = hasPrec ? parseInt(precStr, 10) : 6;
        let out;
        switch (verb) {
          case 's':
            out = val === null || val === undefined ? '' : String(val);
            if (hasPrec) out = out.slice(0, prec);
            return padStr(out, width, ' ', left);
          case 'q':
            return padStr(JSON.stringify(val === null || val === undefined ? '' : String(val)), width, ' ', left);
          case 't':
            return padStr(go.bool(val) ? 'true' : 'false', width, ' ', left);
          case 'd': {
            const n = Math.trunc(Number(val) || 0);
            const sign = n < 0 ? '-' : (plus ? '+' : '');
            const body = String(Math.abs(n));
            if (zero && width > sign.length + body.length) return sign + '0'.repeat(width - sign.length - body.length) + body;
            return padStr(sign + body, width, ' ', left);
          }
          case 'f':
          case 'F': {
            const n = Number(val) || 0;
            const sign = n < 0 ? '-' : (plus ? '+' : '');
            const body = Math.abs(n).toFixed(prec);
            if (zero && width > sign.length + body.length) return sign + '0'.repeat(width - sign.length - body.length) + body;
            return padStr(sign + body, width, ' ', left);
          }
          case 'e':
          case 'E': {
            const n = Number(val) || 0;
            out = n.toExponential(prec);
            if (verb === 'E') out = out.toUpperCase();
            return padStr(out, width, zero ? '0' : ' ', left);
          }
          case 'g':
          case 'G': {
            const n = Number(val) || 0;
            out = hasPrec ? Number(n.toPrecision(Math.max(1, prec))).toString() : String(n);
            if (verb === 'G') out = out.toUpperCase();
            return padStr(out, width, ' ', left);
          }
          case 'x':
          case 'X': {
            const s = typeof val === 'string'
              ? Array.from(val).map((c) => c.charCodeAt(0).toString(16).padStart(2, '0')).join('')
              : Math.trunc(Number(val) || 0).toString(16);
            out = verb === 'X' ? s.toUpperCase() : s;
            return padStr(out, width, zero ? '0' : ' ', left);
          }
          case 'o':
            return padStr(Math.trunc(Number(val) || 0).toString(8), width, zero ? '0' : ' ', left);
          case 'b':
            return padStr(Math.trunc(Number(val) || 0).toString(2), width, zero ? '0' : ' ', left);
          case 'T':
            return typeof val;
          default:
            out = val === null || val === undefined ? '<nil>' : (typeof val === 'object' ? go.json(val) : String(val));
            return padStr(out, width, ' ', left);
        }
      });
    },
    fmt_Sprint(...args) {
      let out = '';
      for (let i = 0; i < args.length; i++) {
        if (i > 0 && typeof args[i - 1] !== 'string' && typeof args[i] !== 'string') out += ' ';
        out += typeof args[i] === 'number' ? String(args[i]) : go.strval(args[i]); // (fmt writes 1e+21, the markup 1000...)
      }
      return out;
    },

    // --- strings
    strings_ToLower(s) { return String(s ?? '').toLowerCase(); },
    strings_ToUpper(s) { return String(s ?? '').toUpperCase(); },
    strings_TrimSpace(s) { return String(s ?? '').trim(); },
    strings_Trim(s, cutset) {
      const str = String(s ?? ''), cut = String(cutset ?? '');
      let a = 0, b = str.length;
      while (a < b && cut.includes(str[a])) a++;
      while (b > a && cut.includes(str[b - 1])) b--;
      return str.slice(a, b);
    },
    strings_TrimLeft(s, cutset) {
      const str = String(s ?? ''), cut = String(cutset ?? '');
      let a = 0;
      while (a < str.length && cut.includes(str[a])) a++;
      return str.slice(a);
    },
    strings_TrimRight(s, cutset) {
      const str = String(s ?? ''), cut = String(cutset ?? '');
      let b = str.length;
      while (b > 0 && cut.includes(str[b - 1])) b--;
      return str.slice(0, b);
    },
    strings_TrimPrefix(s, prefix) {
      const str = String(s ?? ''), pre = String(prefix ?? '');
      return str.startsWith(pre) ? str.slice(pre.length) : str;
    },
    strings_TrimSuffix(s, suffix) {
      const str = String(s ?? ''), suf = String(suffix ?? '');
      return suf !== '' && str.endsWith(suf) ? str.slice(0, str.length - suf.length) : str;
    },
    strings_Contains(s, substr) { return String(s ?? '').includes(String(substr ?? '')); },
    strings_HasPrefix(s, prefix) { return String(s ?? '').startsWith(String(prefix ?? '')); },
    strings_HasSuffix(s, suffix) { return String(s ?? '').endsWith(String(suffix ?? '')); },
    strings_Index(s, substr) { return String(s ?? '').indexOf(String(substr ?? '')); },
    strings_LastIndex(s, substr) { return String(s ?? '').lastIndexOf(String(substr ?? '')); },
    strings_Count(s, substr) {
      const str = String(s ?? ''), sub = String(substr ?? '');
      if (sub === '') return [...str].length + 1;
      let n = 0, pos = 0;
      while ((pos = str.indexOf(sub, pos)) !== -1) { n++; pos += sub.length; }
      return n;
    },
    strings_ReplaceAll(s, oldStr, newStr) {
      const str = String(s ?? ''), o = String(oldStr ?? ''), n = String(newStr ?? '');
      if (o === '') return n + [...str].join(n) + n;
      return str.split(o).join(n);
    },
    strings_Replace(s, oldStr, newStr, count) {
      if (count < 0) return go.strings_ReplaceAll(s, oldStr, newStr);
      let str = String(s ?? ''), o = String(oldStr ?? ''), n = String(newStr ?? '');
      let out = '', idx = 0, rem = count;
      while (rem > 0) {
        const at = str.indexOf(o, idx);
        if (at === -1) break;
        out += str.slice(idx, at) + n;
        idx = at + o.length;
        rem--;
      }
      return out + str.slice(idx);
    },
    strings_Split(s, sep) {
      const str = String(s ?? ''), sp = String(sep ?? '');
      return sp === '' ? [...str] : str.split(sp);
    },
    strings_Join(elems, sep) { return valuesOf(elems).map(go.strval).join(String(sep ?? '')); },
    strings_Fields(s) { const t = String(s ?? '').trim(); return t === '' ? [] : t.split(/\s+/); },
    strings_Repeat(s, count) { return String(s ?? '').repeat(Math.max(0, Math.trunc(count))); },
    strings_EqualFold(a, b) { return String(a ?? '').toLowerCase() === String(b ?? '').toLowerCase(); },
    strings_Compare(a, b) { const sa = String(a ?? ''), sb = String(b ?? ''); return sa < sb ? -1 : sa > sb ? 1 : 0; },

    // --- strconv
    strconv_Itoa(n) { return String(Math.trunc(Number(n) || 0)); },
    strconv_Atoi(s) { return parseInt(String(s ?? ''), 10) || 0; },
    strconv_FormatInt(n, base) { return Math.trunc(Number(n) || 0).toString(base || 10); },
    strconv_FormatFloat(f, fmt, prec) {
      const n = Number(f) || 0;
      // precision -1: the fewest digits that read back the same number, as go.strval writes a float
      if (fmt === 'f' || fmt === 102) return prec >= 0 ? n.toFixed(prec) : go.strval(n);
      return String(n);
    },
    strconv_FormatBool(b) { return go.bool(b) ? 'true' : 'false'; },
    strconv_ParseFloat(s) { return parseFloat(String(s ?? '')) || 0; },
    strconv_ParseInt(s, base) { return parseInt(String(s ?? ''), base || 10) || 0; },
    strconv_ParseBool(s) { return /^(1|t|T|true|TRUE|True)$/.test(String(s ?? '')); },
    strconv_Quote(s) { return JSON.stringify(String(s ?? '')); },
    // (value, error) forms used by `n, err := strconv.Atoi(s)`
    strconv_Atoi2(s) {
      const str = String(s ?? '');
      if (!/^[+-]?\d+$/.test(str)) return [0, numError('Atoi', s, 'invalid syntax')];
      const n = Number(str);
      return Number.isSafeInteger(n) ? [n, null] : [0, numError('Atoi', s, 'value out of range')];
    },
    strconv_ParseInt2(s, base) {
      const str = String(s ?? '');
      const b = base || 10;
      const digits = '0123456789abcdefghijklmnopqrstuvwxyz'.slice(0, b);
      const body = str.replace(/^[+-]/, '').toLowerCase();
      if (body === '' || [...body].some((ch) => digits.indexOf(ch) < 0)) return [0, numError('ParseInt', s, 'invalid syntax')];
      const n = parseInt(str, b);
      return Number.isSafeInteger(n) ? [n, null] : [0, numError('ParseInt', s, 'value out of range')];
    },
    strconv_ParseFloat2(s) {
      const str = String(s ?? '').trim() === String(s ?? '') ? String(s ?? '') : '';
      const n = Number(str);
      if (str === '' || Number.isNaN(n) && !/^[+-]?nan$/i.test(str)) return [0, numError('ParseFloat', s, 'invalid syntax')];
      return [n, null];
    },
    strconv_ParseBool2(s) {
      const str = String(s ?? '');
      if (/^(1|t|T|true|TRUE|True)$/.test(str)) return [true, null];
      if (/^(0|f|F|false|FALSE|False)$/.test(str)) return [false, null];
      return [false, numError('ParseBool', s, 'invalid syntax')];
    },

    // --- int64 / uint64 arithmetic. Values beyond 2^53 arrive from the server as exact decimal
    // strings (see lyn.parseJSON); results are Numbers while they fit, else decimal strings.
    i64(op, a, b) {
      const unsigned = op.length > 1;
      const o = op[0];
      if (typeof a === 'number' && typeof b === 'number' && Number.isInteger(a) && Number.isInteger(b)) {
        let r;
        if ((o === '/' || o === '%') && b === 0) throw new RangeError('integer divide by zero');
        if (o === '+') r = a + b;
        else if (o === '-') r = a - b;
        else if (o === '*') r = a * b;
        else if (o === '/') r = Math.trunc(a / b);
        else r = a % b;
        if (Number.isSafeInteger(r) && (!unsigned || r >= 0)) return r;
      }
      const big = (v) => {
        if (typeof v === 'bigint') return v;
        if (typeof v === 'string' && /^\s*[+-]?\d+\s*$/.test(v)) return BigInt(v.trim());
        return BigInt(Math.trunc(Number(v) || 0));
      };
      const x = big(a), y = big(b);
      if ((o === '/' || o === '%') && y === 0n) throw new RangeError('integer divide by zero');
      let r = o === '+' ? x + y : o === '-' ? x - y : o === '*' ? x * y : o === '/' ? x / y : x % y;
      r = unsigned ? BigInt.asUintN(64, r) : BigInt.asIntN(64, r);
      const n = Number(r);
      return Number.isSafeInteger(n) ? n : r.toString();
    },
    i64cmp(a, b) {
      if (typeof a === 'number' && typeof b === 'number') return a < b ? -1 : a > b ? 1 : 0;
      const big = (v) => (typeof v === 'string' && /^\s*[+-]?\d+\s*$/.test(v)) ? BigInt(v.trim()) : BigInt(Math.trunc(Number(v) || 0));
      const x = big(a), y = big(b);
      return x < y ? -1 : x > y ? 1 : 0;
    },

    // --- Bitwise operators (& | ^ &^ << >>, and unary ^ as '~') with Go semantics for the integer
    // type t: two's complement at t's width, so shifts past 32 bits work and ^uint8(0) is 255.
    // int64/uint64 results beyond 2^53 are exact decimal strings, as with i64.
    bit(op, a, b, t) {
      const big = (v) => {
        if (typeof v === 'bigint') return v;
        if (typeof v === 'string' && /^\s*[+-]?\d+\s*$/.test(v)) return BigInt(v.trim());
        return BigInt(Math.trunc(Number(v) || 0));
      };
      const w = { int8: 8, uint8: 8, byte: 8, int16: 16, uint16: 16, int32: 32, rune: 32, uint32: 32 }[t] || 64;
      const unsigned = /^(uint|byte)/.test(t || '');
      const fit = (r) => (unsigned ? BigInt.asUintN(w, r) : BigInt.asIntN(w, r));
      const x = fit(big(a)), y = big(b);
      let r;
      if (op === '<<' || op === '>>') {
        if (y < 0n) throw new RangeError('negative shift amount');
        const s = y > BigInt(w) ? BigInt(w) : y;
        r = op === '<<' ? (s === BigInt(w) ? 0n : x << s) : x >> s;
      } else if (op === '~') r = ~x;
      else {
        const z = fit(y);
        r = op === '&' ? x & z : op === '|' ? x | z : op === '^' ? x ^ z : x & ~z;
      }
      r = fit(r);
      const n = Number(r);
      return Number.isSafeInteger(n) || (t !== 'int64' && t !== 'uint64') ? n : r.toString();
    },

    // --- Go string indexing and slicing work on UTF-8 bytes
    byteAt(s, i) {
      const b = utf8Bytes(s);
      const idx = go.intval(i);
      if (idx < 0 || idx >= b.length) throw new RangeError('index out of range [' + idx + '] with length ' + b.length);
      return b[idx];
    },
    strSlice(s, lo, hi) {
      const str = String(s ?? '');
      if (/^[\x00-\x7f]*$/.test(str)) return str.slice(lo, hi);
      const b = utf8Bytes(str);
      return utf8Decode(b.slice(lo === undefined ? 0 : go.intval(lo), hi === undefined ? b.length : go.intval(hi)));
    },

    // --- math
    math_Abs(x) { return Math.abs(Number(x) || 0); },
    math_Ceil(x) { return Math.ceil(Number(x) || 0); },
    math_Floor(x) { return Math.floor(Number(x) || 0); },
    math_Round(x) { return Math.round(Number(x) || 0); },
    math_Trunc(x) { return Math.trunc(Number(x) || 0); },
    math_Min(a, b) { return Math.min(Number(a) || 0, Number(b) || 0); },
    math_Max(a, b) { return Math.max(Number(a) || 0, Number(b) || 0); },
    math_Pow(a, b) { return Math.pow(Number(a) || 0, Number(b) || 0); },
    math_Sqrt(x) { return Math.sqrt(Number(x) || 0); },
    math_Mod(a, b) { return (Number(a) || 0) % (Number(b) || 0); },
    math_Log(x) { return Math.log(Number(x) || 0); },
    math_Log10(x) { return Math.log10(Number(x) || 0); },
    math_Sin(x) { return Math.sin(Number(x) || 0); },
    math_Cos(x) { return Math.cos(Number(x) || 0); },
    math_Tan(x) { return Math.tan(Number(x) || 0); },

    // --- slices & maps
    slices_Contains(s, v) { return valuesOf(s).some((x) => go.eq(x, v)); },
    slices_Index(s, v) { return valuesOf(s).findIndex((x) => go.eq(x, v)); },
    slices_Clone(s) { return go.copy(s); },
    slices_Reverse(s) { if (Array.isArray(s)) s.reverse(); },
    slices_Sort(s) { if (Array.isArray(s)) s.sort(cmpOrdered); },
    slices_Sorted(s) { return valuesOf(s).sort(cmpOrdered); },
    slices_Collect(s) { return valuesOf(s); },
    slices_Concat(...lists) { return lists.reduce((acc, l) => acc.concat(valuesOf(l)), []); },
    // kind is the map's key type ('int', 'float', 'bool'; see goKey in lyn.js): a JS object's keys are strings
    maps_Keys(m, kind) { return keysOf(m, kind); },
    maps_Values(m) { return valuesOf(m); },
    maps_Clone(m) { return go.copy(m); },
    // lyn.Keys sorts the keys, as on the server
    lyn_Keys(m, kind) { return keysOf(m, kind).sort(cmpOrdered); },

    // --- net/url
    url_QueryEscape(s) {
      return encodeURIComponent(String(s ?? ''))
        .replace(/[!'()*]/g, (c) => '%' + c.charCodeAt(0).toString(16).toUpperCase())
        .replace(/%20/g, '+')
        .replace(/~/g, '%7E');
    },
    url_QueryUnescape(s) {
      return decodeURIComponent(String(s ?? '').replace(/\+/g, '%20'));
    },
    url_PathEscape(s) {
      return encodeURIComponent(String(s ?? '')).replace(/[!'()*]/g, (c) => '%' + c.charCodeAt(0).toString(16).toUpperCase());
    },

    // --- unicode/utf8
    utf8_RuneCountInString(s) { return [...String(s ?? '')].length; },

    // --- UI z-index stacking manager
    zIndex(layer, offset) {
      const st = zState();
      const key = String(layer === undefined ? 'base' : layer).trim().toLowerCase();
      if (!Object.prototype.hasOwnProperty.call(st.layers, key)) {
        throw new Error("Unknown z-index layer '" + layer + "'");
      }
      return st.layers[key] + (offset === undefined ? 0 : go.intval(offset));
    },
    zIndexNext(layer) {
      const key = String(layer === undefined ? 'modal' : layer).trim().toLowerCase();
      const base = go.zIndex(key, 0);
      const st = zState();
      const stack = st.stacks[key] || (st.stacks[key] = []);
      const next = (stack.length ? Math.max(...stack) : base) + 1;
      stack.push(next);
      return next;
    },
    zIndexCurrent(layer) {
      const key = String(layer === undefined ? 'modal' : layer).trim().toLowerCase();
      const base = go.zIndex(key, 0);
      const stack = zState().stacks[key];
      return stack && stack.length ? Math.max(...stack) : base;
    },
    zIndexRelease(layer, value) {
      const key = String(layer).trim().toLowerCase();
      go.zIndex(key, 0);
      const stack = zState().stacks[key];
      if (!stack) return false;
      const idx = stack.indexOf(go.intval(value));
      if (idx === -1) return false;
      stack.splice(idx, 1);
      return true;
    },

    // --- Granular RBAC permissions
    is_allowed(perm) {
      const wanted = String(perm ?? '').split(/[|,]+/).map((s) => s.trim().toLowerCase()).filter(Boolean);
      if (wanted.length === 0) return false;
      const grants = permList();
      if (!grants || grants.length === 0) return false;
      for (const needle of wanted) {
        for (const rawGrant of grants) {
          const g = String(rawGrant ?? '').trim().toLowerCase();
          if (!g) continue;
          if (g === '*' || g === needle) return true;
          if (g.endsWith('.*') && needle.startsWith(g.slice(0, -1))) return true;
          if (g.endsWith(':*') && needle.startsWith(g.slice(0, -1))) return true;
        }
      }
      return false;
    },
    isAllowed(perm) {
      return go.is_allowed(perm);
    }
  };
});
