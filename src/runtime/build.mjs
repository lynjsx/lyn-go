// Minifies the browser runtime into runtime/dist, embedded into Go binaries via //go:embed.
// End users never need Node.js; this script is only for developing runtime/*.js.
import { createHash } from 'node:crypto';
import { mkdirSync, readFileSync, writeFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';

const here = dirname(fileURLToPath(import.meta.url));
const dist = join(here, 'dist');
const FILES = ['lyn', 'nav', 'hmr', 'blocks', 'components', 'context', 'live', 'call', 'server'];
const SERVED = new Set(['lyn', 'nav', 'hmr']);
const OPTIONS = { ecma: 2020, compress: { passes: 2 }, mangle: true, format: { comments: false } };

let minify;
try {
  ({ minify } = await import('terser'));
} catch {
  // Fallback when running in sibling dev workspace during initial build
  ({ minify } = await import('../../../phpeir/node_modules/terser/dist/bundle.min.js'));
}

const banner = (name) => `/*! Lyn-Go runtime${name === 'lyn' ? '' : ': ' + name} | MIT | https://github.com/lyn-framework/lyn-go */\n`;

async function min(code, what) {
  try {
    return (await minify(code, OPTIONS)).code;
  } catch (err) {
    throw new Error(`${what}: ${err.message} (line ${err.line}, col ${err.col})`);
  }
}

function parseGoStdlib(source) {
  const params = /^\(\((\{[^}]*\})\) => \{$/m.exec(source);
  if (!params) throw new Error('go.js: factory header not found');
  const helpers = {};
  const functions = {};
  let current = null;
  let kind = null;
  for (const line of source.split(/\r?\n/)) {
    let m;
    if ((m = /^  function ([A-Za-z_]\w*)\(/.exec(line))) {
      [kind, current] = ['helper', m[1]];
      helpers[current] = line;
      continue;
    }
    if (kind === 'helper') {
      helpers[current] += '\n' + line;
      if (line === '  }') [kind, current] = [null, null];
      continue;
    }
    if ((m = /^    ([A-Za-z_]\w*)(?:\(|,$|: )/.exec(line))) {
      [kind, current] = ['function', m[1]];
      functions[current] = line;
      continue;
    }
    if (kind === 'function') {
      if (line === '  };' || line.startsWith('    // ')) {
        [kind, current] = [null, null];
        continue;
      }
      functions[current] += '\n' + line;
    }
  }
  return { params: params[1], helpers, functions };
}

function needsOf(helpers, functions) {
  const needs = {};
  const all = { ...helpers, ...functions };
  for (const [name, code] of Object.entries(all)) {
    const deps = new Set();
    for (const m of code.matchAll(/\bgo\.([A-Za-z_]\w*)/g)) {
      if (m[1] !== name && m[1] in functions) deps.add(m[1]);
    }
    for (const helper of Object.keys(helpers)) {
      if (helper !== name && new RegExp('(?<![\\w$.])' + helper + '\\b').test(code)) deps.add(helper);
    }
    needs[name] = [...deps];
  }
  return needs;
}

async function buildGoJson(source) {
  const { params, helpers, functions } = parseGoStdlib(source);
  const out = { params: params.replace(/\s+/g, ''), helpers: {}, functions: {}, needs: needsOf(helpers, functions) };
  for (const [name, code] of Object.entries(helpers)) {
    out.helpers[name] = (await min(code, 'go.js ' + name)).replace(/;$/, '');
  }
  for (const [name, code] of Object.entries(functions)) {
    const wrapped = await min('var o = {\n' + code.replace(/,\s*$/, '') + '\n};', 'go.js ' + name);
    const m = /^var o=\{([\s\S]*)\};?$/.exec(wrapped);
    if (!m) throw new Error(`go.js ${name}: unexpected minified shape: ${wrapped.slice(0, 80)}`);
    out.functions[name] = m[1];
  }
  return out;
}

async function build() {
  mkdirSync(dist, { recursive: true });
  const manifest = { sources: {} };
  for (const name of [...FILES, 'go']) {
    const source = readFileSync(join(here, name + '.js'), 'utf8');
    manifest.sources[name + '.js'] = createHash('sha256').update(source).digest('hex');
    if (name === 'go') {
      writeFileSync(join(dist, 'go.json'), JSON.stringify(await buildGoJson(source), null, 1) + '\n');
      continue;
    }
    const code = (SERVED.has(name) ? banner(name) : '') + (await min(source, name + '.js')) + '\n';
    writeFileSync(join(dist, name + '.js'), code);
    console.log(`${name}.js: ${source.length} -> ${code.length} bytes`);
  }
  writeFileSync(join(dist, 'manifest.json'), JSON.stringify(manifest, null, 2) + '\n');
  console.log('go.json and manifest.json written');
}

await build();
