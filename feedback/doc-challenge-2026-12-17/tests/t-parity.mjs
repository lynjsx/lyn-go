import { launch, newPage } from './cdp.mjs';
import { writeFileSync } from 'node:fs';
const b = await launch();
const items = (p, id) => p.eval(`[...document.querySelectorAll('#${id} > li')].map(li=>li.textContent)`);
try {
  const p = await newPage(b);
  await p.goto('/parity');
  const ssr = await items(p, 'local'); // after hydration, before any state change = server HTML
  await p.click('#ask');
  await p.waitFor(`document.querySelectorAll('#server > li').length > 0`);
  const rpc = await items(p, 'server');
  await p.click('#tick');
  await p.settle(500);
  const browser = await items(p, 'local');
  const diffs = [];
  for (let i = 0; i < Math.max(ssr.length, browser.length); i++) {
    const a = (ssr[i] || '').split(' ¦ '), c = (browser[i] || '').split(' ¦ '), r = (rpc[i] || '').split(' ¦ ');
    for (let j = 0; j < Math.max(a.length, c.length); j++) {
      if (a[j] !== c[j] || a[j] !== r[j]) diffs.push({ row: i, ssr: a[j], rpc: r[j], browser: c[j] });
    }
  }
  writeFileSync(process.env.OUT || '/dev/stdout', JSON.stringify({ rows: ssr.length, browserRows: browser.length, diffs, logs: p.logs.filter(l => !l.includes('favicon')) }, null, 1));
} finally { await b.close(); }
