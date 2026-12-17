import { launch, newPage, sleep } from './cdp.mjs';
const b = await launch();
const out = {};
try {
  const A = await newPage(b, true), B = await newPage(b, true);
  await A.goto('/poll'); await B.goto('/poll');
  out.start = [await A.text('#total'), await B.text('#total')];
  // A clicks 5 times rapidly
  for (let i = 0; i < 5; i++) await A.click('#vote');
  await A.settle(600);
  out.afterA = await A.text('#total');
  const t0 = Date.now();
  await B.waitFor(`document.getElementById('total').textContent === ${JSON.stringify(out.afterA)}`, 15000).then(() => out.bSawAfterMs = Date.now() - t0).catch(() => out.bTimeout = true);
  out.B = await B.text('#total');
  // Both click 20 times concurrently
  await Promise.all([...Array(20)].flatMap(() => [A.click('#vote'), B.click('#vote')]));
  await sleep(4000);
  out.final = [await A.text('#total'), await B.text('#total'), await A.text('#clicks'), await B.text('#clicks')];
  out.server = await (await fetch('http://127.0.0.1:9250/_lyn/live?channels=votes&since=0')).text().then(t => t.slice(0, 200));
  out.forbidden = await (await fetch('http://127.0.0.1:9250/_lyn/live?channels=room:secret&since=0')).status;
  out.unregistered = await (await fetch('http://127.0.0.1:9250/_lyn/live?channels=nope&since=0')).status;
  out.liveReqsB = B.requests.filter(r => r.url.includes('/_lyn/live')).length;
  out.logs = [...A.logs, ...B.logs].filter(l => !l.includes('favicon')).slice(0, 5);
} catch (e) { out.error = String(e); } finally { console.log(JSON.stringify(out, null, 1)); await b.close(); }
