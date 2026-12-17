import { launch, newPage } from './cdp.mjs';
const b = await launch();
try {
  const p = await newPage(b);
  await p.goto('/shortcircuit');
  const snap = async (label) => console.log(label, JSON.stringify(await p.eval(`['sc-n','and','tern','or','nested','andand'].map(id=>document.getElementById(id).textContent)`)));
  await snap('SSR n=-1');
  await p.click('#sc-dec'); await p.click('#sc-dec'); await p.settle(50); await snap('n=-3');
  for (let i = 0; i < 3; i++) await p.click('#sc-inc'); await p.settle(50); await snap('n=0');
  await p.click('#sc-inc'); await p.settle(50); await snap('n=1');
  for (let i = 0; i < 3; i++) await p.click('#sc-dec'); await p.settle(50); await snap('n=-2');
  console.log(p.logs.filter(l => !l.includes('favicon')).join('\n'));
} finally { await b.close(); }
