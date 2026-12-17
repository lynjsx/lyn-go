import { launch, newPage } from './cdp.mjs';
const b = await launch();
try {
  const p = await newPage(b);
  await p.goto('/deep');
  console.log('SSR:', await p.html('.deep-counter'));
  for (let i = 0; i < 5; i++) await p.click('#deep-dec');
  await p.settle(100);
  console.log('after 5x dec:', await p.html('.deep-counter'));
  console.log(p.logs.join('\n'));
} finally { await b.close(); }
