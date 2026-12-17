import { launch, newPage } from './cdp.mjs';
const b = await launch();
const lanes = (p) => p.eval(`[...document.querySelectorAll('#lanes section')].map(s=>s.dataset.lane+'('+s.querySelector('h3').textContent+'): '+[...s.querySelectorAll('li')].map(li=>li.dataset.id+'='+li.querySelector('.title').value+'['+li.querySelector('.tags').textContent+']'+(li.querySelector('.done').checked?'✓':'')+(li.hidden?'(hidden)':'')).join(' | '))`);
try {
  const p = await newPage(b);
  await p.goto('/board');
  const log = []; globalThis.LOG = log;
  const snap = async (label) => log.push({ label, summary: await p.text('#summary'), preview: await p.text('#preview'), err: await p.text('#err'), lanes: await lanes(p) });
  await snap('initial');
  await p.type('#draft', 'Deploy   to prod #ops #OPS #p1 2.5h');
  await p.settle(50); await snap('typed');
  await p.click('#add'); await p.settle(300); await snap('added to Todo');
  await p.type('#draft', '#'); await p.settle(50); await p.click('#add'); await p.settle(300); await snap('empty tag error');
  await p.type('#draft', 'x 500h'); await p.settle(50); await p.click('#add'); await p.settle(300); await snap('est out of range');
  await p.type('#draft', 'Ünïcödé ✓✓✓✓✓✓✓✓✓✓ ok'); await p.settle(50); await snap('long unicode preview');
  await p.change('#target', '2'); await p.type('#draft', 'Done thing #x'); await p.settle(30); await p.click('#add'); await p.settle(300); await snap('added to Done lane');
  // edit title of task 2 (keyed) then reorder: typed text must follow the row
  await p.type('li[data-id="2"] .title', 'Fix bug EDITED'); await p.settle(50);
  await p.click('li[data-id="2"] .up'); await p.settle(100); await snap('edited 2 and moved up');
  await p.eval(`document.querySelector('li[data-id="1"] .title').focus()`);
  await p.click('#lanes section .rev'); await p.settle(100); await snap('reversed Todo');
  log.push({ focusedAfterReverse: await p.eval(`document.activeElement && document.activeElement.closest('li') && document.activeElement.closest('li').dataset.id`) });
  await p.change('li[data-id="1"] .done', true); await p.settle(100); await snap('done 1');
  await p.click('li[data-id="3"] .move'); await p.settle(100); await snap('moved 3 to Done');
  await p.click('li[data-id="3"] .tag'); await p.click('li[data-id="3"] .tag'); await p.settle(100); await snap('2 tags on 3');
  await p.click('li[data-id="2"] .del'); await p.settle(100); await snap('deleted 2');
  await p.type('#filter', 'DEPLOY'); await p.settle(100); await snap('filter deploy');
  // rapid repeated clicks
  log.push({ids: await p.eval(`[...document.querySelectorAll("li")].map(l=>l.dataset.id)`)}); for (let i = 0; i < 50; i++) await p.click("#lanes li .tag");
  await p.settle(200); await snap('50 rapid +tag on 4');
  log.push({ logs: p.logs.filter(l => !l.includes('favicon')), rpcs: p.requests.filter(r => r.url.includes('rpc')).length });
  console.log(JSON.stringify(log, null, 1));
} catch (e) { console.log(JSON.stringify([...globalThis.LOG, {error: String(e)}], null, 1)); } finally { await b.close(); }
