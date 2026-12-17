import { launch, newPage } from './cdp.mjs';
const b = await launch();
try {
  const p = await newPage(b);
  await p.goto('/mini');
  const li = () => p.eval(`[...document.querySelectorAll('#mini li')].map(l=>l.textContent)`);
  console.log('AFTER HYDRATION (no click):\n  ' + (await li()).join('\n  '));
  await p.click('#bump'); await p.settle(200);
  console.log('AFTER bump:\n  ' + (await li()).join('\n  '));
  console.log(p.logs.filter(l => !l.includes('favicon')).map(l => l.slice(0, 200)).join('\n'));
} finally { await b.close(); }
