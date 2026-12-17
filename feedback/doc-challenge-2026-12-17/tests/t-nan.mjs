import { launch, newPage } from './cdp.mjs';
const b = await launch();
try {
  for (const path of ['/nan', '/u32']) {
    const p = await newPage(b);
    await p.goto(path);
    const before = await p.eval(`document.querySelector('main main').innerText`);
    await p.click('#inc'); await p.settle(200);
    console.log(path, JSON.stringify({ before, after: await p.eval(`document.querySelector('main main').innerText`), logs: p.logs.filter(l => !l.includes('favicon')).map(l => l.slice(0, 220)) }));
  }
} finally { await b.close(); }
