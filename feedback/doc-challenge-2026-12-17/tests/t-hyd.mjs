import { launch, newPage } from './cdp.mjs';
const b = await launch();
try { const p = await newPage(b); await p.goto('/parity'); console.log('DOM after load, no interaction:', await p.eval(`[...document.querySelectorAll('#local li')].map(l=>l.textContent).find(t=>t.startsWith('v=0.125')).slice(0,30)`)); } finally { await b.close(); }
