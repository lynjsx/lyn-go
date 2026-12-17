// Minimal headless Chrome driver over the DevTools protocol (Node 22+ global WebSocket).
import { spawn } from 'node:child_process';
import { mkdtempSync } from 'node:fs';
import { tmpdir } from 'node:os';
import path from 'node:path';

const CHROME = '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome';
export const BASE = process.env.BASE || 'http://127.0.0.1:9250';

export async function launch(port = 9259) {
  const dir = mkdtempSync(path.join(process.env.SCRATCH || tmpdir(), 'chrome-'));
  const proc = spawn(CHROME, ['--headless=new', `--remote-debugging-port=${port}`, `--user-data-dir=${dir}`,
    '--no-first-run', '--no-default-browser-check', '--disable-gpu', 'about:blank'], { stdio: 'ignore' });
  let ver;
  for (let i = 0; i < 100; i++) {
    try { ver = await (await fetch(`http://127.0.0.1:${port}/json/version`)).json(); break; } catch { await sleep(100); }
  }
  const browser = await connect(ver.webSocketDebuggerUrl);
  return { proc, browser, port, close: async () => { try { await browser.send('Browser.close'); } catch {} proc.kill(); } };
}

export const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

async function connect(url) {
  const ws = new WebSocket(url);
  await new Promise((res, rej) => { ws.onopen = res; ws.onerror = rej; });
  let id = 0; const pending = new Map(); const listeners = [];
  ws.onmessage = (m) => {
    const msg = JSON.parse(m.data);
    if (msg.id && pending.has(msg.id)) { const { res, rej } = pending.get(msg.id); pending.delete(msg.id); msg.error ? rej(new Error(JSON.stringify(msg.error))) : res(msg.result); }
    else listeners.forEach((l) => l(msg));
  };
  return {
    send(method, params = {}, sessionId) {
      const mid = ++id; const payload = { id: mid, method, params }; if (sessionId) payload.sessionId = sessionId;
      ws.send(JSON.stringify(payload));
      return new Promise((res, rej) => pending.set(mid, { res, rej }));
    },
    on(fn) { listeners.push(fn); },
  };
}

// Open a new page (tab). Each context gets its own cookie jar when isolated=true.
export async function newPage(b, isolated = false) {
  const { browser } = b;
  let browserContextId;
  if (isolated) ({ browserContextId } = await browser.send('Target.createBrowserContext'));
  const { targetId } = await browser.send('Target.createTarget', { url: 'about:blank', browserContextId });
  const { sessionId } = await browser.send('Target.attachToTarget', { targetId, flatten: true });
  const logs = []; const requests = [];
  browser.on((m) => {
    if (m.sessionId !== sessionId) return;
    if (m.method === 'Runtime.consoleAPICalled') logs.push(`[console.${m.params.type}] ` + m.params.args.map((a) => a.value ?? a.description ?? a.type).join(' '));
    if (m.method === 'Runtime.exceptionThrown') logs.push('[exception] ' + (m.params.exceptionDetails.exception?.description || m.params.exceptionDetails.text));
    if (m.method === 'Log.entryAdded') logs.push(`[log.${m.params.entry.level}] ${m.params.entry.text} ${m.params.entry.url || ''}`);
    if (m.method === 'Network.requestWillBeSent') requests.push({ method: m.params.request.method, url: m.params.request.url, post: m.params.request.postData });
  });
  const s = (method, params) => browser.send(method, params, sessionId);
  await s('Runtime.enable'); await s('Log.enable'); await s('Page.enable'); await s('Network.enable');
  const page = {
    logs, requests, s,
    async goto(url) {
      await s('Page.navigate', { url: url.startsWith('http') ? url : BASE + url });
      await page.waitFor('document.readyState === "complete"');
      await sleep(150);
    },
    async eval(expr) {
      const r = await s('Runtime.evaluate', { expression: expr, awaitPromise: true, returnByValue: true });
      if (r.exceptionDetails) throw new Error('eval: ' + (r.exceptionDetails.exception?.description || r.exceptionDetails.text));
      return r.result.value;
    },
    async waitFor(expr, timeout = 5000) {
      const t0 = Date.now();
      while (Date.now() - t0 < timeout) { try { if (await page.eval(expr)) return true; } catch {} await sleep(30); }
      throw new Error('timeout waiting for ' + expr);
    },
    text: (sel) => page.eval(`(document.querySelector(${JSON.stringify(sel)})||{}).textContent`),
    html: (sel) => page.eval(`(document.querySelector(${JSON.stringify(sel)})||{}).innerHTML`),
    click: (sel) => page.eval(`(()=>{const e=document.querySelector(${JSON.stringify(sel)}); if(!e) throw new Error('no '+${JSON.stringify(sel)}); e.click(); return true})()`),
    // Set an input's value and fire an input event, like typing.
    type: (sel, v) => page.eval(`(()=>{const e=document.querySelector(${JSON.stringify(sel)}); if(!e) throw new Error('no '+${JSON.stringify(sel)}); e.focus(); e.value=${JSON.stringify(v)}; e.dispatchEvent(new Event('input',{bubbles:true})); return true})()`),
    change: (sel, v) => page.eval(`(()=>{const e=document.querySelector(${JSON.stringify(sel)}); if(!e) throw new Error('no '+${JSON.stringify(sel)}); if (typeof ${JSON.stringify(v)} === 'boolean') e.checked=${JSON.stringify(v)}; else e.value=${JSON.stringify(v)}; e.dispatchEvent(new Event('change',{bubbles:true})); return true})()`),
    key: (sel, key) => page.eval(`(()=>{const e=document.querySelector(${JSON.stringify(sel)}); e.dispatchEvent(new KeyboardEvent('keydown',{key:${JSON.stringify(key)},bubbles:true})); return true})()`),
    submit: (sel) => page.eval(`(()=>{const e=document.querySelector(${JSON.stringify(sel)}); e.requestSubmit(); return true})()`),
    settle: (ms = 300) => sleep(ms),
  };
  return page;
}
