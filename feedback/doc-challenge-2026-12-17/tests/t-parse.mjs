import { launch, newPage } from './cdp.mjs';
const b = await launch();
const T = (p, ids) => p.eval(`Object.fromEntries(${JSON.stringify(ids)}.map(id=>[id,(document.getElementById(id)||{}).textContent]))`);
try {
  const p = await newPage(b);
  await p.goto('/parsing');
  const out = {};
  out.ssr = await T(p, ['csv-stats', 'csv-local', 'csv-server', 'csv-same']);
  await p.click('#csv-go');
  await p.waitFor(`document.getElementById('csv-out').textContent !== ''`);
  await p.settle(300);
  out.afterServer = await T(p, ['csv-local', 'csv-server', 'csv-same', 'csv-out', 'calls']);
  out.rpcRequests = p.requests.filter(r => r.url.includes('/_lyn/rpc')).map(r => r.post);
  // hostile CSV inputs
  const cases = {
    unterminated: 'a,"b\nc',
    barequote: 'a,b"c\n',
    trailingQuoteJunk: '"a"x,b',
    crlf: 'a,b\r\nc,d\r\n',
    emptyFields: ',,\n,\n',
    unicode: '"👩‍👩‍👧",é,שלום,\u0000nul\n',
    empty: '',
  };
  out.cases = {};
  for (const [k, v] of Object.entries(cases)) {
    p.requests.length = 0;
    await p.type('#csv-in', v);
    await p.settle(50);
    await p.click('#csv-go');
    await p.settle(400);
    out.cases[k] = await T(p, ['csv-local', 'csv-server', 'csv-same', 'csv-out', 'csv-err', 'csv-stats']);
  }
  // expressions
  out.expr = {};
  for (const e of ['2 + 3 * 4 ^ 2 / (1 - 5) % 7', '2^3^2', '-2^2', '((((1))))', '1/0', '1 +', '2 * (3', 'sqrt(16)+abs(-3)', '0.1+0.2', '1e308*10', '(' .repeat(600) + '1' + ')'.repeat(600), 'x', '1 2', '٣+1']) {
    await p.type('#expr-in', e); await p.settle(30); await p.click('#expr-go'); await p.settle(250);
    out.expr[e.length > 40 ? e.slice(0, 20) + '...(' + e.length + ')' : e] = await p.text('#expr-out');
  }
  // json
  await p.click('#json-go'); await p.settle(400);
  out.json1 = await p.text('#json-out');
  const deep = '['.repeat(1000) + '1' + ']'.repeat(1000);
  await p.type('#json-in', deep); await p.settle(50); await p.click('#json-go'); await p.settle(600);
  out.jsonDeep1000 = await p.text('#json-out');
  const deeper = '['.repeat(20000) + ']'.repeat(20000);
  await p.type('#json-in', deeper); await p.settle(50); await p.click('#json-go'); await p.settle(1500);
  out.jsonDeep20000 = (await p.text('#json-out')).slice(0, 200);
  for (const bad of ['{"a":1,}', '{"a":1} x', '\u0000', '"\\ud800"', '{"a":01}', 'NaN']) {
    await p.type('#json-in', bad); await p.settle(30); await p.click('#json-go'); await p.settle(300);
    out['json:' + JSON.stringify(bad)] = await p.text('#json-out');
  }
  // markdown
  await p.click('#md-go'); await p.settle(300);
  out.md = await p.html('#md-out');
  out.mdssr = await p.html('#md-ssr');
  out.logs = p.logs.filter(l => !l.includes('favicon'));
  console.log(JSON.stringify(out, null, 1));
} finally { await b.close(); }
