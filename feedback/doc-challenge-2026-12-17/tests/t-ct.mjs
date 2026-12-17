import { launch, newPage } from './cdp.mjs';
const b = await launch();
const out = {};
const rows = (p) => p.eval(`[...document.querySelectorAll('#body tr')].slice(0,4).map(tr=>tr.textContent)`);
try {
  const p = await newPage(b);
  let t = Date.now(); await p.goto('/clienttable'); out.loadMs = Date.now() - t;
  out.info0 = await p.text('#info'); out.rows0 = await rows(p);
  const time = async (label, fn) => { const t0 = await p.eval('performance.now()'); await fn(); const t1 = await p.eval('performance.now()'); out[label] = { ms: +(t1 - t0).toFixed(1), info: await p.text('#info'), rows: await rows(p) }; };
  await time('typeGamma', () => p.type('#q', 'gamma'));
  await time('typeZurich', () => p.type('#q', 'zürich'));
  await time('clear', () => p.type('#q', ''));
  await time('sortPrice', () => p.click('#sprice'));
  await time('sortName', () => p.click('#sname'));
  await time('next', () => p.click('#next'));
  // 20 keystrokes
  const t0 = await p.eval('performance.now()');
  let s = ''; for (const ch of 'item 0001 alpha xyz') { s += ch; await p.type('#q', s); }
  out.keystrokes19 = { ms: +((await p.eval('performance.now()')) - t0).toFixed(1), info: await p.text('#info') };
  out.logs = p.logs.filter(l => !l.includes('favicon')).slice(0, 5);
} catch (e) { out.error = String(e); } finally { console.log(JSON.stringify(out, null, 1)); await b.close(); }
