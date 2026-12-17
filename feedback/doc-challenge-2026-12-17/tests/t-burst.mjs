const B = 'http://127.0.0.1:9250';
const H = { 'Content-Type': 'application/json', 'X-Lyn-Rpc': '1', Origin: B };
const rpc = (fn, args) => fetch(B + '/_lyn/rpc', { method: 'POST', headers: H, body: JSON.stringify({ fn, args }) }).then(async r => [r.status, await r.text()]);
const out = {};
let csv = 'id,name,note\n';
for (let i = 0; i < 2000; i++) csv += `${i},"Name ${i}, Jr.","said ""hi"" 👩‍👩‍👧\nline2"\n`;
out.csvBytes = Buffer.byteLength(csv);
let t = performance.now();
let res = await rpc('lyn-go-app/ui/lib.ParseCSV', [csv]);
out.csvOne = { ms: +(performance.now() - t).toFixed(1), status: res[0], head: res[1].slice(0, 80) };
t = performance.now();
const all = await Promise.all([...Array(200)].map((_, i) => rpc('lyn-go-app/ui/lib.EvalExpr', [`${i} * (2 + 3) ^ 2 - sqrt(${i})`])));
out.burst200Parallel = { ms: +(performance.now() - t).toFixed(1), statuses: [...new Set(all.map(r => r[0]))] };
t = performance.now();
for (let i = 0; i < 200; i++) await rpc('lyn-go-app/ui/lib.EvalExpr', [`${i}+1`]);
out.burst200Serial = { ms: +(performance.now() - t).toFixed(1) };
t = performance.now();
const big = await Promise.all([...Array(200)].map(() => rpc('lyn-go-app/ui/lib.ParseCSV', [csv])));
out.burst200CSVParallel = { ms: +(performance.now() - t).toFixed(1), statuses: [...new Set(big.map(r => r[0]))] };
const deep = '['.repeat(1000) + '1' + ']'.repeat(1000);
t = performance.now(); res = await rpc('lyn-go-app/ui/lib.InspectJSON', [deep]); out.json1000 = { ms: +(performance.now() - t).toFixed(1), r: res[1].slice(0, 60) };
const wide = JSON.stringify([...Array(30000)].map((_, i) => ({ id: i, s: 'שלום👩‍👩‍👧' + i, n: 12345678901234567890 + i })));
t = performance.now(); res = await rpc('lyn-go-app/ui/lib.InspectJSON', [wide]); out.jsonWide = { bytes: wide.length, ms: +(performance.now() - t).toFixed(1), status: res[0], r: res[1].slice(0, 120) };
for (const n of [1000, 2000, 4000, 8000]) { const e = '('.repeat(n/4) + '1' + ')'.repeat(n/4) + '+1'.repeat(n); t = performance.now(); res = await rpc('lyn-go-app/ui/lib.EvalExpr', [e]); out['expr' + n] = { ms: +(performance.now() - t).toFixed(1), r: res[1].slice(0, 80) }; }
for (const per of [1000, 5000, 10000]) { t = performance.now(); const r = await fetch(B + '/table?per=' + per + '&sort=name&dir=desc'); const txt = await r.text(); out['table' + per] = { ms: +(performance.now() - t).toFixed(1), bytes: txt.length }; }
console.log(JSON.stringify(out, null, 1));
