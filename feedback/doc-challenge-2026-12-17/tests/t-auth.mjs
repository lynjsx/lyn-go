import { launch, newPage } from './cdp.mjs';
const b = await launch();
const out = [];
try {
  const A = await newPage(b, true);
  await A.goto('/secure');
  out.push({ guestLanded: await A.eval('location.pathname') });
  await A.type('#email', 'ada@example.com'); await A.type('#password', 'wrong');
  await A.submit('#login'); await A.settle(800);
  out.push({ wrongPw: await A.text('#msg') });
  await A.type('#password', 'correct-horse'); await A.submit('#login');
  await A.waitFor(`location.pathname === '/secure'`, 8000).catch(() => {}); await A.settle(500);
  out.push({ url: await A.eval('location.pathname'), welcomeText: await A.text('#welcome'), welcomeHTML: await A.html('#welcome'), cookieVisibleToJS: await A.eval('document.cookie') });
  await A.type('#note', '  '); await A.click('#save'); await A.settle(400);
  out.push({ emptyNote: await A.text('#msg') });
  await A.type('#note', 'first <b>note</b>'); await A.click('#save'); await A.settle(600);
  out.push({ notes: await A.html('#notes'), count: await A.text('#count') });
  // second isolated session: guest calls the RPC directly
  const G = await newPage(b, true); await G.goto('/login');
  const r = await G.eval(`fetch('/_lyn/rpc',{method:'POST',headers:{'Content-Type':'application/json','X-Lyn-Rpc':'1'},body:JSON.stringify({fn:'lyn-go-app/ui/lib.SaveNote',args:['x']})}).then(async r=>r.status+' '+await r.text())`);
  out.push({ guestRPC: r });
  await A.click('#logout'); await A.waitFor(`location.pathname === '/login'`).catch(() => {}); await A.settle(300);
  out.push({ afterLogout: await A.eval('location.pathname') });
  await A.goto('/secure');
  out.push({ secureAfterLogout: await A.eval('location.pathname') });
  // 404 page via SPA link and direct
  await A.goto('/does/not/<script>exist');
  out.push({ notFoundTitle: await A.eval('document.title'), notFound: await A.text('section') , nfHTML: (await A.html('section')||'').slice(0,300)});
  out.push({ logs: A.logs.filter(l => !l.includes('favicon')).slice(0, 8) });
} catch (e) { out.push({ error: String(e) }); } finally { console.log(JSON.stringify(out, null, 1)); await b.close(); }
