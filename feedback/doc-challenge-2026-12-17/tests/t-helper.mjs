import { launch, newPage } from './cdp.mjs';
const b = await launch();
try {
  const p = await newPage(b); await p.goto('/helper');
  await p.type('#t', 'hey'); await p.settle(200);
  const a = await p.text('#live');
  await p.click('#go'); await p.settle(400);
  console.log(JSON.stringify({ live: a, last: await p.text('#last'), rpc: p.requests.filter(r => r.url.includes('rpc')).map(r => r.post), logs: p.logs.filter(l => !l.includes('favicon')).map(l => l.slice(0, 200)) }, null, 1));
} finally { await b.close(); }
