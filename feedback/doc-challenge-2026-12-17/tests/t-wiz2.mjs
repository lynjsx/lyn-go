import { launch, newPage } from './cdp.mjs';
const b = await launch();
try {
  const B = await newPage(b, true);
  await B.goto('/wizard/step1');
  await B.type('#name', 'Bob'); await B.type('#email', 'bob@example.com');
  await B.click('#next'); await B.waitFor(`location.pathname === '/wizard/step2'`);
  await B.goto('/wizard/step1');
  console.log('prefilled:', await B.eval(`document.getElementById('name').value + ' | ' + document.getElementById('email').value`));
  console.log('state json:', await B.eval(`document.querySelector('script[data-pe-state]').textContent`));
  B.requests.length = 0;
  for (let i = 0; i < 20; i++) await B.click('#next');
  await B.settle(1500);
  const posts = B.requests.filter(r => r.url.includes('/_lyn/rpc')).map(r => r.post);
  console.log(posts.length, JSON.stringify([...new Set(posts)]));
  const r = await B.eval(`fetch('/_lyn/rpc',{method:'POST',headers:{'Content-Type':'application/json','X-Lyn-Rpc':'1'},body:${JSON.stringify(JSON.stringify(posts[0] ? JSON.parse(posts[0]) : {}))}}).then(async r=>r.status+' '+await r.text())`);
  console.log('replay:', r);
  console.log(B.logs.slice(0,3).join('\n'));
} finally { await b.close(); }
