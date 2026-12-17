import { launch, newPage } from './cdp.mjs';
const b = await launch();
const out = {};
try {
  const p = await newPage(b);
  await p.goto('/misc'); await p.settle(800);
  out.q = await p.text('#q');
  await p.click('#variadic'); await p.settle(800); out.variadic = await p.text('#out');
  out.bigN0 = await p.text('#bigN');
  await p.click('#big'); await p.settle(600); out.big = await p.text('#bigout');
  await p.click('#bigInc'); await p.settle(100); out.bigNplus = await p.text('#bigN');
  await p.click('#big'); await p.settle(600); out.bigAfterInc = await p.text('#bigout');
  out.rpcs = p.requests.filter(r => r.url.includes('/_lyn/rpc')).map(r => r.post);
  // upload through lyn.Call with progress
  const { root } = await p.s('DOM.getDocument', {});
  const { nodeId } = await p.s('DOM.querySelector', { nodeId: root.nodeId, selector: '#file' });
  const progressSeen = [];
  const poll = setInterval(async () => { try { progressSeen.push(await p.text('#progress')); } catch {} }, 20);
  await p.s('DOM.setFileInputFiles', { nodeId, files: ['/private/tmp/claude-501/s/977337805110/scratchpad/doc-challenge/go-out/up/ok.csv'] });
  await p.waitFor(`document.getElementById('upstatus').textContent === 'success' || document.getElementById('uperr')`, 8000).catch(() => {});
  out.upOk = await p.text('#upok'); out.upErr1 = await p.text('#uperr');
  await p.s('DOM.setFileInputFiles', { nodeId, files: ['/private/tmp/claude-501/s/977337805110/scratchpad/doc-challenge/go-out/up/nine.txt'] });
  await p.settle(1500);
  clearInterval(poll);
  out.upStatus2 = await p.text('#upstatus'); out.upErr2 = await p.text('#uperr');
  out.progressSeen = [...new Set(progressSeen)];
  out.logs = p.logs.filter(l => !l.includes('favicon')).slice(0, 6);
} catch (e) { out.error = String(e); } finally { console.log(JSON.stringify(out, null, 1)); await b.close(); }
