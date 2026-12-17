import { launch, newPage } from './cdp.mjs';
const b = await launch();
const out = { steps: [] };
try {
  const p = await newPage(b);
  const dialogs = [];
  b.browser.on((m) => { if (m.method === 'Page.javascriptDialogOpening') { dialogs.push(m.params.message); p.s('Page.handleJavaScriptDialog', { accept: true }).catch(() => {}); } });
  await p.goto('/xss?q=javascript:alert(%22q%22)');
  const attrs = () => p.eval(`(()=>{const g=(s,a)=>{const e=document.querySelector(s);return e?e.getAttribute(a):null};return {t:document.getElementById('t').textContent,title:g('#t','title'),cls:g('#t','class'),h:g('#h','href'),i:g('#i','src'),srcset:g('#i','srcset'),f:g('#f','action'),fa:g('#f button','formaction'),s1:g('#s1','style'),s2:g('#s2','style'),cmap:g('#cmap','class'),ta:document.getElementById('ta').value,imgs:document.querySelectorAll('main img').length,svgs:document.querySelectorAll('main svg').length,scripts:document.querySelectorAll('main script:not([type])').length}})()`);
  out.steps.push({ step: 'ssr+hydrate', ...(await attrs()) });
  for (let i = 1; i < 14; i++) { await p.click('#next'); await p.settle(60); out.steps.push({ step: i, ...(await attrs()) }); }
  for (const v of ['javascript:alert("typed")', ' \u0000java\nscript:alert(1)', 'data:image/svg+xml,<svg onload=alert(1)>', 'https://ok.example/?a=<b>', '//evil.example', 'JAVASCRIPT&#58;alert(1)']) {
    await p.type('#custom', v); await p.settle(60);
    out.steps.push({ custom: v, hc: await p.eval(`document.getElementById('hc').getAttribute('href')`), iframe: await p.eval(`document.getElementById('if').getAttribute('src')`), ct: await p.text('#ct') });
  }
  const t0 = await p.eval('performance.now()'); await p.click('#huge'); await p.settle(100);
  out.huge = { len: await p.text('#hugelen'), ms: +((await p.eval('performance.now()')) - t0).toFixed(1) };
  out.dialogs = dialogs;
  out.logs = p.logs.filter(l => !l.includes('favicon')).slice(0, 5);
} catch (e) { out.error = String(e); } finally { console.log(JSON.stringify(out, null, 1)); await b.close(); }
