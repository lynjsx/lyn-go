import { launch, newPage } from './cdp.mjs';
const b = await launch();
try { const p = await newPage(b); await p.goto('/mini'); await p.click('#echo'); await p.settle(500);
  console.log(JSON.stringify({ echoed: await p.text('#echoed'), rpc: p.requests.filter(r => r.url.includes('rpc')).map(r => r.post) })); } finally { await b.close(); }
