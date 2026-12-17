import { launch, newPage } from './cdp.mjs';
const b = await launch();
try { const p = await newPage(b); await p.goto('/parity'); await p.click('#ask'); await p.settle(1500); console.log(p.logs.join('\n')); console.log(JSON.stringify(p.requests.filter(r=>r.url.includes('rpc')))); } finally { await b.close(); }
