// Go standard library helpers available in browser-compiled expressions & handlers.
// Tree-shaken per page into __pe.go.extend(...) via runtime/dist/go.json.
(({ go, global, raw, isPlainObject, isArrayLike, valuesOf, entriesOf, keysOf, utf8Length, utf8Bytes, utf8Decode, fixBytes }) => {
  function padStr(str, width, ch, left) {
    const n = [...str].length;
    if (!width || n >= width) return str;
    const fill = ch.repeat(width - n);
    return left ? str + fill : fill + str;
  }

  function numError(fn, s, msg) {
    return go.err(new Error('strconv.' + fn + ': parsing ' + quoteGo(s) + ': ' + msg));
  }

  function hexByte(b, upper) {
    const h = b.toString(16).padStart(2, '0');
    return upper ? h.toUpperCase() : h;
  }

  /** strconv.Quote: Go's escapes, a stray byte (see lyn.js) as \x.., and the characters Go prints kept. */
  function quoteGo(s) {
    let out = '"';
    for (const ch of String(s ?? '')) {
      const c = ch.codePointAt(0);
      if (c >= 0xdc80 && c <= 0xdcff) out += '\\x' + hexByte(c - 0xdc00);
      else if (c === 34 || c === 92) out += '\\' + ch;
      else if (c >= 0x20 && c < 0x7f) out += ch;
      else if (c < 0x20 || c === 0x7f) {
        const named = { 7: 'a', 8: 'b', 12: 'f', 10: 'n', 13: 'r', 9: 't', 11: 'v' }[c];
        out += named ? '\\' + named : '\\x' + hexByte(c);
      } else if (c >= 0xd800 && c <= 0xdfff) out += '�';
      else if (/^[\p{L}\p{M}\p{N}\p{P}\p{S}]$/u.test(ch)) out += ch;
      else if (c < 0x10000) out += '\\u' + c.toString(16).padStart(4, '0');
      else out += '\\U' + c.toString(16).padStart(8, '0');
    }
    return out + '"';
  }

  /** unicode.ToUpper / ToLower per character: JS maps some characters to several (ß to SS), Go to one or none. */
  function caseMap(s, upper) {
    const str = String(s ?? '');
    if (/^[\x00-\x7f]*$/.test(str)) return upper ? str.toUpperCase() : str.toLowerCase();
    let out = '';
    for (const ch of str) {
      const m = upper ? ch.toUpperCase() : ch.toLowerCase();
      if (m === ch || m.length === 1 || (m.length === 2 && m.codePointAt(0) > 0xffff)) out += m;
      else out += !upper && ch === 'İ' ? 'i' : ch;
    }
    return out;
  }

  /** One character's simple case folding, for strings.EqualFold. */
  function foldChar(ch) {
    const one = (m, d) => ([...m].length === 1 ? m : d);
    const u = one(ch.toUpperCase(), ch);
    return one(u.toLowerCase(), u);
  }

  function goSpace() {
    return '\\t\\n\\v\\f\\r \\u0085\\u00a0\\u1680\\u2000-\\u200a\\u2028\\u2029\\u202f\\u205f\\u3000';
  }

  /** url.QueryEscape (mode 'q') and url.PathEscape (mode 'p') over the UTF-8 bytes, as Go escapes them. */
  function urlEscape(s, mode) {
    let out = '';
    for (const b of utf8Bytes(s)) {
      const c = String.fromCharCode(b);
      if ((b >= 48 && b <= 57) || (b >= 65 && b <= 90) || (b >= 97 && b <= 122) || '-_.~'.includes(c)) out += c;
      else if (mode === 'p' && '$&+:=@'.includes(c)) out += c;
      else if (mode === 'q' && b === 32) out += '+';
      else out += '%' + hexByte(b, true);
    }
    return out;
  }

  /** An integer as a BigInt: a number, or the exact decimal string an int64 beyond 2^53 is held as. */
  function toBig(v) {
    if (typeof v === 'bigint') return v;
    if (typeof v === 'string' && /^\s*[+-]?\d+\s*$/.test(v)) return BigInt(v.trim());
    const n = Math.trunc(Number(v) || 0);
    return Number.isFinite(n) ? BigInt(n) : 0n;
  }

  /** A BigInt as the browser holds an integer: a number while exact, else its decimal string. */
  function fromBig(b) {
    const n = Number(b);
    return Number.isSafeInteger(n) ? n : b.toString();
  }

  /** strconv.ParseInt / ParseUint / Atoi with Go's syntax, bit sizes and errors. */
  function parseIntGo(fn, s, base, bitSize, unsigned) {
    const str = String(s ?? '');
    const bits = Number(bitSize) || 64;
    const syntax = [0, numError(fn, s, 'invalid syntax')];
    let body = str;
    let neg = false;
    if (!unsigned && (body[0] === '+' || body[0] === '-')) {
      neg = body[0] === '-';
      body = body.slice(1);
    }
    let b = Number(base) || 0;
    let prefixed = false;
    if (b === 0) {
      b = 10;
      if (body[0] === '0') {
        const p = (body[1] || '').toLowerCase();
        if (body.length >= 3 && (p === 'x' || p === 'o' || p === 'b')) {
          b = p === 'x' ? 16 : p === 'o' ? 8 : 2;
          body = body.slice(2);
        } else {
          b = 8;
          body = body.slice(1) || '0';
        }
        prefixed = true;
      }
      if (body.includes('_')) {
        if (/__|_$/.test(body) || (!prefixed && body[0] === '_')) return syntax;
        body = body.replace(/_/g, '');
      }
    } else if (b < 2 || b > 36) {
      return [0, go.err(new Error('strconv.' + fn + ': parsing ' + quoteGo(s) + ': invalid base ' + base))];
    }
    if (body === '') return syntax;
    let n = 0n;
    const B = BigInt(b);
    for (const ch of body.toLowerCase()) {
      const d = ch >= '0' && ch <= '9' ? ch.charCodeAt(0) - 48 : ch >= 'a' && ch <= 'z' ? ch.charCodeAt(0) - 87 : 99;
      if (d >= b) return syntax;
      n = n * B + BigInt(d);
    }
    if (neg) n = -n;
    const max = unsigned ? (1n << BigInt(bits)) - 1n : (1n << BigInt(bits - 1)) - 1n;
    const min = unsigned ? 0n : -(1n << BigInt(bits - 1));
    if (n > max || n < min) return [fromBig(n > max ? max : min), numError(fn, s, 'value out of range')];
    return [fromBig(n), null];
  }

  /** strconv.ParseFloat with Go's syntax (decimal, hexadecimal with a p exponent, Inf, NaN) and errors. */
  function parseFloatGo(s, bitSize) {
    const str = String(s ?? '');
    const syntax = [0, numError('ParseFloat', s, 'invalid syntax')];
    let m;
    let v;
    if ((m = /^([+-]?)(inf|infinity)$/i.exec(str))) v = m[1] === '-' ? -Infinity : Infinity;
    else if (/^nan$/i.test(str)) v = NaN;
    else if ((m = /^([+-]?)0x(_?[0-9a-f]+(?:_[0-9a-f]+)*)?(?:\.([0-9a-f]+(?:_[0-9a-f]+)*)?)?p([+-]?\d+(?:_\d+)*)$/i.exec(str)) && (m[2] || m[3])) {
      const int = (m[2] || '').replace(/_/g, '');
      const frac = (m[3] || '').replace(/_/g, '');
      const mant = BigInt('0x' + (int + frac || '0'));
      const exp = Number(m[4].replace(/_/g, '')) - 4 * frac.length;
      v = Number(mant) * Math.pow(2, exp);
      if (!Number.isFinite(v) && mant !== 0n) v = Infinity;
      if (m[1] === '-') v = -v;
      if (!Number.isFinite(v)) return [v, numError('ParseFloat', s, 'value out of range')];
    } else if (/^[+-]?(\d+\.?\d*|\.\d+)([eE][+-]?\d+)?$/.test(str)) {
      v = Number(str);
      if (!Number.isFinite(v)) return [v, numError('ParseFloat', s, 'value out of range')];
    } else return syntax;
    if (Number(bitSize) === 32 && Number.isFinite(v)) {
      const f = Math.fround(v);
      if (!Number.isFinite(f)) return [f, numError('ParseFloat', s, 'value out of range')];
      v = f;
    }
    return [v, null];
  }

  /** The exact decimal digits of a finite float64 |x|: x = 0.d × 10^dp, d without leading or trailing zeros. */
  function decExact(x) {
    x = Math.abs(x);
    if (x === 0) return { d: '', dp: 0 };
    const view = new DataView(new ArrayBuffer(8));
    view.setFloat64(0, x);
    const hi = view.getUint32(0);
    let e = (hi >>> 20) & 0x7ff;
    let m = (BigInt(hi & 0xfffff) << 32n) | BigInt(view.getUint32(4));
    if (e === 0) e = 1;
    else m |= 1n << 52n;
    e -= 1075;
    let d;
    let dp;
    if (e >= 0) {
      d = (m << BigInt(e)).toString();
      dp = d.length;
    } else {
      d = (m * 5n ** BigInt(-e)).toString();
      dp = d.length + e;
    }
    return { d: d.replace(/0+$/, ''), dp };
  }

  /** The shortest decimal digits that read back as |x| (float32 when bits is 32), as decExact gives them. */
  function decShort(x, bits) {
    x = Math.abs(x);
    if (x === 0) return { d: '', dp: 0 };
    let s = String(x);
    if (Number(bits) === 32) {
      x = Math.fround(x);
      for (let p = 1; p <= 9; p++) {
        s = x.toPrecision(p);
        if (Math.fround(Number(s)) === x) break;
      }
      s = String(Number(s));
    }
    let exp = 0;
    const ei = s.indexOf('e');
    if (ei >= 0) {
      exp = Number(s.slice(ei + 1));
      s = s.slice(0, ei);
    }
    const pi = s.indexOf('.');
    const int = pi < 0 ? s : s.slice(0, pi);
    let d = int + (pi < 0 ? '' : s.slice(pi + 1));
    let dp = int.length + exp;
    const lead = /^0*/.exec(d)[0].length;
    d = d.slice(lead).replace(/0+$/, '');
    dp -= lead;
    return { d, dp };
  }

  /** Digits rounded to nd of them, half to even on the exact value, as Go's strconv rounds. */
  function decRound(v, nd) {
    const { d, dp } = v;
    if (nd >= d.length) return v;
    if (nd < 0) return { d: '', dp: 0 };
    const next = d.charCodeAt(nd) - 48;
    const up = next > 5 || (next === 5 && (nd + 1 < d.length || (nd > 0 && (d.charCodeAt(nd - 1) - 48) % 2 === 1)));
    if (!up) {
      const t = d.slice(0, nd).replace(/0+$/, '');
      return { d: t, dp: t ? dp : 0 };
    }
    let i = nd - 1;
    while (i >= 0 && d[i] === '9') i--;
    if (i < 0) return { d: '1', dp: dp + 1 };
    return { d: d.slice(0, i) + String.fromCharCode(d.charCodeAt(i) + 1), dp };
  }

  function fmtE(neg, v, prec, ch) {
    let out = (neg ? '-' : '') + (v.d[0] || '0');
    if (prec > 0) out += '.' + v.d.slice(1, prec + 1).padEnd(prec, '0');
    let exp = v.d ? v.dp - 1 : 0;
    const sign = exp < 0 ? '-' : '+';
    exp = Math.abs(exp);
    return out + ch + sign + (exp < 10 ? '0' : '') + exp;
  }

  function fmtF(neg, v, prec) {
    let out = neg ? '-' : '';
    out += v.dp > 0 ? v.d.slice(0, v.dp).padEnd(v.dp, '0') : '0';
    if (prec > 0) {
      out += '.';
      for (let i = 1; i <= prec; i++) {
        const j = v.dp + i - 1;
        out += j >= 0 && j < v.d.length ? v.d[j] : '0';
      }
    }
    return out;
  }

  /** strconv.FormatFloat(x, fmt, prec, bitSize) for 'e', 'E', 'f', 'g', 'G' (fmt a letter or its code). */
  function formatFloatGo(x, fmt, prec, bitSize) {
    const f = typeof fmt === 'number' ? String.fromCharCode(fmt) : String(fmt || 'g');
    x = Number(x);
    if (Number.isNaN(x)) return 'NaN';
    if (x === Infinity) return '+Inf';
    if (x === -Infinity) return '-Inf';
    const neg = x < 0 || Object.is(x, -0);
    let p = prec === undefined ? -1 : Math.trunc(Number(prec));
    const shortest = p < 0;
    let v;
    if (shortest) {
      v = decShort(x, bitSize);
      p = f === 'e' || f === 'E' ? Math.max(v.d.length - 1, 0) : f === 'f' ? Math.max(v.d.length - v.dp, 0) : v.d.length;
    } else {
      v = decExact(Number(bitSize) === 32 ? Math.fround(x) : x);
      if (f === 'e' || f === 'E') v = decRound(v, p + 1);
      else if (f === 'f') v = decRound(v, v.dp + p);
      else {
        if (p === 0) p = 1;
        v = decRound(v, p);
      }
    }
    if (f === 'e' || f === 'E') return fmtE(neg, v, p, f);
    if (f === 'f' || f === 'F') return fmtF(neg, v, p);
    if (f === 'g' || f === 'G') {
      let eprec = p;
      if (eprec > v.d.length && v.d.length >= v.dp) eprec = v.d.length;
      if (shortest) eprec = 6;
      const exp = v.dp - 1;
      if (exp < -4 || exp >= eprec) {
        if (p > v.d.length) p = v.d.length;
        return fmtE(neg, v, p - 1, f === 'g' ? 'e' : 'E');
      }
      if (p > v.dp) p = v.d.length;
      return fmtF(neg, v, Math.max(p - v.dp, 0));
    }
    return '%' + f;
  }

  /** fmt's %v of one value. A JS number can't say whether it was an int or a float64: a whole number is
   * written as an integer (1e6 as 1000000, where Go writes a float64 1e+06), any other as Go writes a float. */
  function fmtV(v) {
    if (v === null || v === undefined) return '<nil>';
    if (typeof v === 'boolean') return v ? 'true' : 'false';
    if (typeof v === 'bigint') return v.toString();
    if (typeof v === 'number') {
      if (Number.isInteger(v) && Math.abs(v) < 1e21) return Object.is(v, -0) ? '0' : String(v);
      return formatFloatGo(v, 'g', -1);
    }
    if (typeof v === 'string') return v;
    if (typeof v === 'object' && typeof v.Error === 'function') return String(v.Error());
    const r = raw(v);
    if (Array.isArray(r)) return '[' + r.map(fmtV).join(' ') + ']';
    return typeof v === 'object' ? go.json(v) : String(v);
  }

  /** fmt's padding: width counts characters; zero padding goes after the sign. */
  function fmtPad(s, f, numeric) {
    if (!f.width) return s;
    if (f.minus) return padStr(s, f.width, ' ', true);
    if (f.zero && numeric) {
      const sign = /^[+\- ]/.test(s) ? s[0] : '';
      return sign + padStr(s.slice(sign.length), f.width - sign.length, '0', false);
    }
    return padStr(s, f.width, ' ', false);
  }

  /** fmt's integer verbs (d, x, X, o, O, b, c, q, U) for a number, a BigInt or an int64 decimal string. */
  function fmtInt(v, verb, f) {
    const n = toBig(v);
    if (verb === 'c') return fmtPad(String.fromCodePoint(Number(n)), f, false);
    if (verb === 'q') return fmtPad("'" + quoteGo(String.fromCodePoint(Number(n))).slice(1, -1).replace(/\\"/g, '"').replace(/'/g, "\\'") + "'", f, false);
    if (verb === 'U') return fmtPad('U+' + n.toString(16).toUpperCase().padStart(4, '0'), f, false);
    const base = { d: 10, x: 16, X: 16, o: 8, O: 8, b: 2 }[verb] || 10;
    let digits = (n < 0n ? -n : n).toString(base);
    if (verb === 'X') digits = digits.toUpperCase();
    if (f.prec !== undefined) {
      if (f.prec === 0 && n === 0n) digits = '';
      digits = digits.padStart(f.prec, '0');
    }
    if (f.sharp) digits = (verb === 'x' ? '0x' : verb === 'X' ? '0X' : verb === 'o' ? '0' : verb === 'b' ? '0b' : '') + digits;
    if (verb === 'O') digits = '0o' + digits;
    const sign = n < 0n ? '-' : f.plus ? '+' : f.space ? ' ' : '';
    return fmtPad(sign + digits, f.prec !== undefined ? { ...f, zero: false } : f, true);
  }

  /** fmt's float verbs (e, E, f, F, g, G) with fmt's flags. */
  function fmtFloat(v, verb, f) {
    const x = Number(v);
    let prec = f.prec;
    if (prec === undefined) prec = verb === 'g' || verb === 'G' ? -1 : 6;
    let num = formatFloatGo(x, verb === 'F' ? 'f' : verb, prec, 64);
    if (num[0] !== '-' && num[0] !== '+') num = '+' + num;
    if (f.space && num[0] === '+' && !f.plus) num = ' ' + num.slice(1);
    if (num[1] === 'I' || num[1] === 'N') {
      if (num[1] === 'N' && !f.space && !f.plus) num = num.slice(1);
      return fmtPad(num, { ...f, zero: false }, false);
    }
    if (f.plus || num[0] !== '+') return fmtPad(num, f, true);
    return fmtPad(num.slice(1), f, true);
  }

  function isIntArg(v) {
    return typeof v === 'bigint' || (typeof v === 'number' && Number.isInteger(v)) || (typeof v === 'string' && /^[+-]?\d+$/.test(v));
  }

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
    // lyn.FormatNumber, as the server writes it: Go's rounding (half to even on the exact value), and
    // +Inf, -Inf and NaN as strconv writes them
    formatNumber(val, decimals) {
      const n = Number(val ?? 0);
      if (!Number.isFinite(n)) return Number.isNaN(n) ? 'NaN' : n > 0 ? '+Inf' : '-Inf';
      const d = decimals === undefined ? 0 : Math.max(0, Math.trunc(Number(decimals) || 0));
      const neg = n < 0;
      const parts = formatFloatGo(Math.abs(n), 'f', d, 64).split('.');
      parts[0] = parts[0].replace(/\B(?=(\d{3})+(?!\d))/g, ',');
      return (neg ? '-' : '') + parts.join('.');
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
    // A conversion to an integer type: wraps to the type's width as Go does (int8(255) is -1)
    conv(v, t) {
      if (typeof v === 'number' && !Number.isFinite(v)) return 0;
      const w = { int8: 8, uint8: 8, byte: 8, int16: 16, uint16: 16, int32: 32, rune: 32, uint32: 32 }[t] || 64;
      const n = typeof v === 'boolean' ? (v ? 1n : 0n) : toBig(v);
      return fromBig(/^(uint|byte)/.test(t) ? BigInt.asUintN(w, n) : BigInt.asIntN(w, n));
    },
    // An integer argument of a fmt function as a BigInt when it is held as a decimal string, so that %x of an
    // int64 beyond 2^53 formats the number, not the digits
    intArg(v) {
      return typeof v === 'string' && /^[+-]?\d+$/.test(v) ? BigInt(v) : v;
    },
    // string(r) of an integer: the character with that code point (U+FFFD when it isn't one)
    runeStr(v) {
      const n = Number(toBig(v));
      return n >= 0 && n <= 0x10ffff && !(n >= 0xd800 && n <= 0xdfff) ? String.fromCodePoint(n) : '�';
    },

    // Children of an element that stand next to each other, with the texts among them joined: the server's HTML has one
    // text node for them, which the first render adopts
    texts(...parts) {
      const out = [];
      let text = false;
      for (const p of parts) {
        if (p === null || p === undefined || typeof p === 'boolean') continue;
        const scalar = typeof p !== 'object';
        if (scalar && text) out[out.length - 1] += go.strval(p);
        else out.push(scalar ? go.strval(p) : p);
        text = scalar;
      }
      return out;
    },
    // --- fmt
    fmt_Sprintf(format, ...args) {
      let idx = 0;
      const out = String(format).replace(/%([-+# 0]*)(\d+)?(?:\.(\d*))?([vTtsdfFeEgGbxXoOqcU%])/g, (_, flags, widthStr, precStr, verb) => {
        if (verb === '%') return '%';
        if (idx >= args.length) return '%!' + verb + '(MISSING)';
        const val = args[idx++];
        const f = {
          minus: flags.includes('-'), plus: flags.includes('+'), sharp: flags.includes('#'),
          space: flags.includes(' '), zero: flags.includes('0') && !flags.includes('-'),
          width: widthStr ? parseInt(widthStr, 10) : 0,
          prec: precStr !== undefined ? parseInt(precStr || '0', 10) : undefined
        };
        switch (verb) {
          case 's':
          case 'v': {
            if (verb === 'v' && typeof val === 'number' && !Number.isInteger(val)) return fmtFloat(val, 'g', { ...f, prec: undefined });
            if (verb === 'v' && (typeof val === 'bigint' || (typeof val === 'number' && Math.abs(val) < 1e21))) return fmtInt(val, 'd', { ...f, prec: undefined });
            let s = fmtV(val);
            if (verb === 's' && f.prec !== undefined) s = [...s].slice(0, f.prec).join('');
            return fmtPad(s, f, false);
          }
          case 'q':
            if (typeof val === 'number' || typeof val === 'bigint') return fmtInt(val, 'q', f);
            return fmtPad(quoteGo(val === null || val === undefined ? '' : String(val)), f, false);
          case 't':
            return fmtPad(go.bool(val) ? 'true' : 'false', f, false);
          case 'd':
          case 'o':
          case 'O':
          case 'b':
          case 'c':
          case 'U':
            if (verb === 'b' && typeof val === 'number' && !Number.isInteger(val)) return fmtPad(String(val), f, false);
            return fmtInt(val, verb, f);
          case 'x':
          case 'X':
            if (typeof val === 'string') {
              let b = utf8Bytes(val);
              if (f.prec !== undefined) b = b.slice(0, f.prec);
              const s = (f.sharp ? (verb === 'x' ? '0x' : '0X') : '') + b.map((x) => hexByte(x, verb === 'X')).join('');
              return fmtPad(s, f, false);
            }
            return fmtInt(val, verb, f);
          case 'e':
          case 'E':
          case 'f':
          case 'F':
          case 'g':
          case 'G':
            return fmtFloat(val, verb, f);
          case 'T':
            return typeof val;
        }
        return '';
      });
      return fixBytes(out);
    },
    fmt_Sprint(...args) {
      let out = '';
      for (let i = 0; i < args.length; i++) {
        if (i > 0 && typeof args[i - 1] !== 'string' && typeof args[i] !== 'string') out += ' ';
        out += fmtV(args[i]);
      }
      return fixBytes(out);
    },

    // --- strings
    strings_ToLower(s) { return caseMap(s, false); },
    strings_ToUpper(s) { return caseMap(s, true); },
    strings_TrimSpace(s) {
      const sp = goSpace();
      return String(s ?? '').replace(new RegExp('^[' + sp + ']+|[' + sp + ']+$', 'g'), '');
    },
    strings_Trim(s, cutset) {
      const str = [...String(s ?? '')], cut = String(cutset ?? '');
      let a = 0, b = str.length;
      while (a < b && cut.includes(str[a])) a++;
      while (b > a && cut.includes(str[b - 1])) b--;
      return str.slice(a, b).join('');
    },
    strings_TrimLeft(s, cutset) {
      const str = [...String(s ?? '')], cut = String(cutset ?? '');
      let a = 0;
      while (a < str.length && cut.includes(str[a])) a++;
      return str.slice(a).join('');
    },
    strings_TrimRight(s, cutset) {
      const str = [...String(s ?? '')], cut = String(cutset ?? '');
      let b = str.length;
      while (b > 0 && cut.includes(str[b - 1])) b--;
      return str.slice(0, b).join('');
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
    // byte offsets, as in Go
    strings_Index(s, substr) {
      const str = String(s ?? '');
      const i = str.indexOf(String(substr ?? ''));
      return i <= 0 ? i : utf8Length(str.slice(0, i));
    },
    strings_LastIndex(s, substr) {
      const str = String(s ?? '');
      const i = str.lastIndexOf(String(substr ?? ''));
      return i <= 0 ? i : utf8Length(str.slice(0, i));
    },
    strings_Count(s, substr) {
      const str = String(s ?? ''), sub = String(substr ?? '');
      if (sub === '') return [...str].length + 1;
      let n = 0, pos = 0;
      while ((pos = str.indexOf(sub, pos)) !== -1) { n++; pos += sub.length; }
      return n;
    },
    strings_ReplaceAll(s, oldStr, newStr) {
      const str = String(s ?? ''), o = String(oldStr ?? ''), n = String(newStr ?? '');
      if (o === '') return fixBytes(n + [...str].join(n) + n);
      return fixBytes(str.split(o).join(n));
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
      return fixBytes(out + str.slice(idx));
    },
    strings_Split(s, sep) {
      const str = String(s ?? ''), sp = String(sep ?? '');
      return sp === '' ? [...str] : str.split(sp);
    },
    strings_Join(elems, sep) { return fixBytes(valuesOf(elems).map(go.strval).join(String(sep ?? ''))); },
    strings_Fields(s) {
      const sp = goSpace();
      return String(s ?? '').split(new RegExp('[' + sp + ']+')).filter((x) => x !== '');
    },
    strings_Repeat(s, count) { return fixBytes(String(s ?? '').repeat(Math.max(0, Math.trunc(count)))); },
    strings_EqualFold(a, b) {
      const x = [...String(a ?? '')], y = [...String(b ?? '')];
      if (x.length !== y.length) return false;
      for (let i = 0; i < x.length; i++) {
        if (x[i] !== y[i] && foldChar(x[i]) !== foldChar(y[i])) return false;
      }
      return true;
    },
    strings_Compare(a, b) { return Math.sign(go.cmpStr(a, b)); },

    // --- strconv: ints held as numbers, or as exact decimal strings beyond 2^53
    strconv_Itoa(n) { return toBig(n).toString(); },
    strconv_Atoi(s) { return parseIntGo('Atoi', s, 10, 64)[0]; },
    strconv_FormatInt(n, base) { return toBig(n).toString(Number(base) || 10); },
    strconv_FormatFloat(f, fmt, prec, bitSize) { return formatFloatGo(f, fmt, prec, bitSize); },
    strconv_FormatBool(b) { return go.bool(b) ? 'true' : 'false'; },
    strconv_ParseFloat(s, bitSize) { return parseFloatGo(s, bitSize)[0]; },
    strconv_ParseInt(s, base, bitSize) { return parseIntGo('ParseInt', s, base, bitSize)[0]; },
    strconv_ParseBool(s) { return /^(1|t|T|true|TRUE|True)$/.test(String(s ?? '')); },
    strconv_Quote(s) { return quoteGo(s); },
    // (value, error) forms used by `n, err := strconv.Atoi(s)`
    strconv_Atoi2(s) { return parseIntGo('Atoi', s, 10, 64); },
    strconv_ParseInt2(s, base, bitSize) { return parseIntGo('ParseInt', s, base, bitSize); },
    strconv_ParseFloat2(s, bitSize) { return parseFloatGo(s, bitSize); },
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
        if (Number.isSafeInteger(r) && (!unsigned || r >= 0)) return r === 0 ? 0 : r;
      }
      const x = toBig(a), y = toBig(b);
      if ((o === '/' || o === '%') && y === 0n) throw new RangeError('integer divide by zero');
      let r = o === '+' ? x + y : o === '-' ? x - y : o === '*' ? x * y : o === '/' ? x / y : x % y;
      r = unsigned ? BigInt.asUintN(64, r) : BigInt.asIntN(64, r);
      return fromBig(r);
    },
    i64cmp(a, b) {
      if (typeof a === 'number' && typeof b === 'number') return a < b ? -1 : a > b ? 1 : 0;
      const x = toBig(a), y = toBig(b);
      return x < y ? -1 : x > y ? 1 : 0;
    },

    // --- Bitwise operators (& | ^ &^ << >>, and unary ^ as '~') with Go semantics for the integer
    // type t: two's complement at t's width, so shifts past 32 bits work and ^uint8(0) is 255.
    // int64/uint64 results beyond 2^53 are exact decimal strings, as with i64.
    bit(op, a, b, t) {
      const w = { int8: 8, uint8: 8, byte: 8, int16: 16, uint16: 16, int32: 32, rune: 32, uint32: 32 }[t] || 64;
      const unsigned = /^(uint|byte)/.test(t || '');
      const fit = (r) => (unsigned ? BigInt.asUintN(w, r) : BigInt.asIntN(w, r));
      const x = fit(toBig(a)), y = toBig(b);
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
      return fromBig(fit(r));
    },

    // --- Go string indexing and slicing work on UTF-8 bytes; a cut character leaves stray bytes (see lyn.js)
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
    // half away from zero, as Go (JavaScript's Math.round rounds -2.5 to -2)
    math_Round(x) {
      const n = Number(x);
      if (!Number.isFinite(n)) return n;
      const t = Math.trunc(n);
      return Math.abs(n - t) >= 0.5 ? t + Math.sign(n) : t;
    },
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
    math_Inf(sign) { return Number(sign) >= 0 ? Infinity : -Infinity; },
    math_NaN() { return NaN; },
    math_IsNaN(x) { return Number.isNaN(Number(x)); },
    math_IsInf(x, sign) {
      const n = Number(x);
      const s = Number(sign) || 0;
      return (s >= 0 && n === Infinity) || (s <= 0 && n === -Infinity);
    },

    // --- slices & maps
    slices_Contains(s, v) { return valuesOf(s).some((x) => go.eq(x, v)); },
    slices_Index(s, v) { return valuesOf(s).findIndex((x) => go.eq(x, v)); },
    slices_Clone(s) { return go.copy(s); },
    slices_Reverse(s) { if (Array.isArray(s)) s.reverse(); },
    slices_Sort(s) { if (Array.isArray(s)) s.sort(cmpOrdered); },
    slices_Sorted(s) { return valuesOf(s).sort(cmpOrdered); },
    // slices.SortFunc / SortStableFunc: cmp(a, b) returns a negative number, zero or a positive number. The
    // browser's sort is stable; Go's SortFunc isn't, so equal elements can end up in another order there
    slices_SortFunc(s, cmp) { if (Array.isArray(s)) s.sort((a, b) => Number(cmp(a, b)) || 0); },
    slices_SortStableFunc(s, cmp) { if (Array.isArray(s)) s.sort((a, b) => Number(cmp(a, b)) || 0); },
    slices_Collect(s) { return valuesOf(s); },
    slices_Concat(...lists) { return lists.reduce((acc, l) => acc.concat(valuesOf(l)), []); },
    cmp_Compare(a, b) { return cmpOrdered(a, b); },
    cmp_Less(a, b) { return cmpOrdered(a, b) < 0; },
    // kind is the map's key type ('int', 'float', 'bool'; see goKey in lyn.js): a JS object's keys are strings
    maps_Keys(m, kind) { return keysOf(m, kind); },
    maps_Values(m) { return valuesOf(m); },
    maps_Clone(m) { return go.copy(m); },
    // lyn.Keys sorts the keys, as on the server
    lyn_Keys(m, kind) { return keysOf(m, kind).sort(cmpOrdered); },

    // --- net/url
    url_QueryEscape(s) { return urlEscape(s, 'q'); },
    url_PathEscape(s) { return urlEscape(s, 'p'); },
    // the unescaped string, or "" when s has a bad % escape (Go's error case)
    url_QueryUnescape(s) {
      const str = String(s ?? '');
      const b = [];
      for (let i = 0; i < str.length; i++) {
        const ch = str[i];
        if (ch === '+') b.push(32);
        else if (ch === '%') {
          const h = str.slice(i + 1, i + 3);
          if (!/^[0-9a-fA-F]{2}$/.test(h)) return '';
          b.push(parseInt(h, 16));
          i += 2;
        } else {
          const cp = str.codePointAt(i);
          b.push(...utf8Bytes(String.fromCodePoint(cp)));
          if (cp > 0xffff) i++;
        }
      }
      return utf8Decode(b);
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
