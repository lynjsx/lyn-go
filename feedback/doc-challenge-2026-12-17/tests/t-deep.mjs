import { launch, newPage } from './cdp.mjs';
const b = await launch();
try {
  const p = await newPage(b);
  await p.goto('/deep');
  const out = {};
  out.before = { n: await p.text('#deep-n'), parity: await p.text('#deep-parity'), sel: await p.text('#sel-out'), big: await p.text('#big-out'), bigmul: await p.text('#big-mul'), f: await p.text('#float-out'), ff: await p.text('#float-fmt') };
  for (let i = 0; i < 5; i++) await p.click('#deep-dec');
  await p.settle(100);
  out.afterDec = { n: await p.text('#deep-n'), parity: await p.text('#deep-parity'), neg: await p.text('#deep-neg') };
  for (let i = 0; i < 12; i++) { await p.click('#sel-next'); out['sel' + i] = await p.text('#sel-out'); }
  await p.click('#big-inc'); await p.settle(50);
  out.bigAfter = { big: await p.text('#big-out'), bigmul: await p.text('#big-mul') };
  await p.click('#float-add'); await p.settle(50);
  out.floatAfter = { f: await p.text('#float-out'), ff: await p.text('#float-fmt') };
  out.logs = p.logs;
  console.log(JSON.stringify(out, null, 1));
} finally { await b.close(); }
