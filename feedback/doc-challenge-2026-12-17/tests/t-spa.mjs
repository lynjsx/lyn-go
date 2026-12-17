import { launch, newPage } from './cdp.mjs';
const b = await launch();
const out = [];
try {
  const p = await newPage(b);
  await p.goto('/shortcircuit');
  await p.eval(`window.__marker = 42; true`);
  await p.click('#nav-count'); await p.click('#nav-count'); await p.settle(50);
  const snap = async (label) => out.push({ label, path: await p.eval('location.pathname+location.search'), title: await p.eval('document.title'), marker: await p.eval('window.__marker'), navCount: await p.text('#nav-count'), h1: await p.eval(`(document.querySelector('main main h1, main h1, #boom')||{}).textContent`) });
  await snap('start');
  await p.click('#nav-deep'); await p.settle(700); await snap('-> deep (spa)');
  await p.click('#deep-inc'); await p.settle(50); out.push({ deepN: await p.text('#deep-n') });
  await p.click('#nav-board'); await p.settle(700); await snap('-> board');
  await p.click('#nav-missing'); await p.settle(700); await snap('-> missing');
  await p.click('#nav-boom'); await p.settle(700); await snap('-> boom panic');
  out.push({ bodyText: (await p.eval('document.body.innerText')).slice(0, 200) });
  await p.eval('history.back(); true'); await p.settle(700); await snap('back');
  await p.eval('history.back(); true'); await p.settle(700); await snap('back2');
  await p.eval('history.forward(); true'); await p.settle(700); await snap('forward');
  out.push({ logs: p.logs.filter(l => !l.includes('favicon')).map(l => l.slice(0, 200)).slice(0, 8) });
} catch (e) { out.push({ error: String(e) }); } finally { console.log(JSON.stringify(out, null, 1)); await b.close(); }
