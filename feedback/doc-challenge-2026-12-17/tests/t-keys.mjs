import { launch, newPage } from './cdp.mjs';
const b = await launch();
try {
  const p = await newPage(b); await p.goto('/board');
  const mark = () => p.eval(`[...document.querySelectorAll('#lanes li')].forEach(li=>{li.__mark='m'+li.dataset.id; li.querySelector('.title').__mark='t'+li.dataset.id}); true`);
  const check = () => p.eval(`[...document.querySelectorAll('#lanes li')].map(li=>li.dataset.id+':'+(li.__mark||'NEW')+'/'+(li.querySelector('.title').__mark||'NEW'))`);
  await mark();
  await p.eval(`document.querySelector('li[data-id="1"] .title').focus(); true`);
  console.log('focus before:', await p.eval(`document.activeElement.closest('li')?.dataset.id`));
  await p.click('li[data-id="2"] .up'); await p.settle(100);
  console.log('after up(2):', JSON.stringify(await check()), 'focus:', await p.eval(`document.activeElement.closest('li')?.dataset.id`));
  await mark(); await p.eval(`document.querySelector('li[data-id="1"] .title').focus(); true`);
  await p.click('#lanes section .rev'); await p.settle(100);
  console.log('after reverse:', JSON.stringify(await check()), 'focus:', await p.eval(`document.activeElement.closest('li')?.dataset.id`));
  await mark();
  await p.click('li[data-id="1"] .del'); await p.settle(100);
  console.log('after del(1):', JSON.stringify(await check()));
} finally { await b.close(); }
