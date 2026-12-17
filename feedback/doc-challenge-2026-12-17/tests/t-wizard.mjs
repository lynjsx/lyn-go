import { launch, newPage, sleep } from './cdp.mjs';
const b = await launch();
const out = [];
try {
  // Two isolated sessions run the wizard at the same time.
  const A = await newPage(b, true), B = await newPage(b, true);
  await A.goto('/wizard/step1'); await B.goto('/wizard/step1');
  // invalid step 1 in A
  await A.type('#name', ''); await A.type('#email', 'not-an-email'); await A.click('#next'); await A.settle(400);
  out.push({ A_invalid: await A.text('#err'), url: await A.eval('location.pathname') });
  await A.type('#name', 'Ann <img src=x onerror=alert(1)>'); await A.type('#email', 'ann@example.com');
  await B.type('#name', 'Bob'); await B.type('#email', 'bob@example.com');
  await Promise.all([A.click('#next'), B.click('#next')]);
  await A.waitFor(`location.pathname === '/wizard/step2'`).catch(() => {}); await B.waitFor(`location.pathname === '/wizard/step2'`).catch(() => {});
  await A.settle(400);
  out.push({ A_url: await A.eval('location.pathname'), A_who: await A.text('#who'), A_whoHTML: await A.html('#who'), B_url: await B.eval('location.pathname'), B_who: await B.text('#who') });
  // step 2 client-derived price, then server validation
  await A.change('#plan', 'team'); await A.type('#seats', '7'); await A.settle(100);
  out.push({ A_price: await A.text('#price') });
  await A.type('#seats', '7x'); await A.settle(100);
  out.push({ A_price_bad: await A.text('#price') });
  await A.type('#seats', '501'); await A.click('#next'); await A.settle(400);
  out.push({ A_seats501: await A.text('#err') });
  await A.type('#seats', '3'); await A.click('#next'); await A.waitFor(`location.pathname === '/wizard/step3'`).catch(() => {}); await A.settle(300);
  out.push({ A_url3: await A.eval('location.pathname') });
  // B jumps straight to step 3 by URL: should be redirected to step 2
  await B.goto('/wizard/step3');
  out.push({ B_direct_step3: await B.eval('location.pathname') });
  // A: finish without agreeing, then with
  await A.click('#finish'); await A.settle(400);
  out.push({ A_noagree: await A.text('#err') });
  await A.change('#agree', true); await A.click('#finish');
  await A.waitFor(`location.pathname === '/wizard/done'`).catch(() => {}); await A.settle(400);
  out.push({ A_done_url: await A.eval('location.pathname'), A_done: await A.text('#done'), A_doneHTML: (await A.html('#done') || '').slice(0, 400) });
  // back button after SPA navigation
  await A.eval('history.back(); true'); await A.settle(800);
  out.push({ A_after_back: await A.eval('location.pathname'), A_title: await A.eval('document.title'), A_step3_h1: await A.text('h1') });
  // Rapid repeated clicks on step 1 Next in B (double submit)
  await B.goto('/wizard/step1');
  B.requests.length = 0;
  for (let i = 0; i < 20; i++) await B.click('#next');
  await B.settle(1500);
  out.push({ B_rpc_count_after_20_clicks: B.requests.filter(r => r.url.includes('/_lyn/rpc')).length, B_url: await B.eval('location.pathname'), navRequests: B.requests.filter(r => !r.url.includes('/_lyn/')).length });
  out.push({ A_logs: A.logs.filter(l => !l.includes('favicon')).slice(0, 10), B_logs: B.logs.filter(l => !l.includes('favicon')).slice(0, 10) });
} catch (e) { out.push({ error: String(e) }); } finally { console.log(JSON.stringify(out, null, 1)); await b.close(); }
