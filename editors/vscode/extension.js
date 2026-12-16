'use strict';

const vscode = require('vscode');
const cp = require('child_process');
const fs = require('fs');
const path = require('path');

/** @type {vscode.DiagnosticCollection} */
let diagnostics;
/** @type {vscode.OutputChannel} */
let output;
/** @type {vscode.Terminal | undefined} */
let devTerminal;
/** @type {LspBridge | null} */
let lspClient = null;

const pendingTimers = new Map();
const serverFuncsByDoc = new Map();
const symbolCache = new Map();

const VOID_TAGS = new Set([
  'area', 'base', 'br', 'col', 'embed', 'hr', 'img', 'input',
  'link', 'meta', 'param', 'source', 'track', 'wbr'
]);

const LYN_BUILTINS = [
  { name: 'State', sig: 'State[T any](initial T) T', doc: 'Declares reactive component state (top-level only).' },
  { name: 'Context', sig: 'Context[T any](key string, initial T) T', doc: 'Declares shared page-wide reactive context across islands.' },
  { name: 'Call', sig: 'Call[T any](target any, opts ...CallOption) (data T, status string, errMsg string, loading bool, run func(...any), progress int)', doc: 'Declares a reactive browser fetch/upload/RPC call with loading, error, manual run trigger, AbortController cleanup, and 0-100% XHR upload progress.' },
  { name: 'CallMethod', sig: 'CallMethod(m string) CallOption', doc: 'Sets the HTTP method (e.g. "POST", "PUT", "DELETE") for lyn.Call().' },
  { name: 'CallLazy', sig: 'CallLazy(lazy bool) CallOption', doc: 'Controls whether lyn.Call() waits for manual invocation instead of running on mount.' },
  { name: 'CallBody', sig: 'CallBody(b any) CallOption', doc: 'Sets the request body (JSON value, string, File/Blob, or FormData) for lyn.Call().' },
  { name: 'CallHeaders', sig: 'CallHeaders(h map[string]string) CallOption', doc: 'Sets extra HTTP headers for lyn.Call().' },
  { name: 'CallCredentials', sig: 'CallCredentials(c string) CallOption', doc: 'Sets the fetch/XHR credentials mode ("include", "same-origin") for lyn.Call().' },
  { name: 'Live', sig: 'Live[T any](initial T) T', doc: 'Declares reactive state with automatic DB read-tracking and realtime updates via /_lyn/live.' },
  { name: 'LiveChannel', sig: 'LiveChannel[T any](channel string, initial T) T', doc: 'Declares reactive state subscribed to an explicit realtime channel (e.g. "job:"+id).' },
  { name: 'TrackLiveReads', sig: 'TrackLiveReads(ctx context.Context, fn func()) LiveTrackResult', doc: 'Executes fn while recording watched DB table reads via lyn.LiveTracker.' },
  { name: 'Node', sig: 'type Node interface', doc: 'Return type identifying a Lyn-Go component.' },
  { name: 'If', sig: 'If[T any](cond bool, a, b T) T', doc: 'Conditional value helper compiled to Go and JS.' },
  { name: 'Map', sig: 'Map[T any](items []T, fn func(T) Node) Node', doc: 'Maps a slice into JSX nodes.' },
  { name: 'MapIndexed', sig: 'MapIndexed[T any](items []T, fn func(int, T) Node) Node', doc: 'Maps a slice with index into JSX nodes.' },
  { name: 'MapSlice', sig: 'MapSlice[T any, R any](items []T, fn func(T) R) []R', doc: 'Transforms every element of a slice (browser + SSR).' },
  { name: 'Filter', sig: 'Filter[T any](items []T, fn func(T) bool) []T', doc: 'Filters a slice by predicate (browser + SSR).' },
  { name: 'FindOr', sig: 'FindOr[T any](items []T, fn func(T) bool, fallback T) T', doc: 'Returns the first matching element or fallback (browser + SSR).' },
  { name: 'Any', sig: 'Any[T any](items []T, fn func(T) bool) bool', doc: 'Reports whether any element matches fn (browser + SSR).' },
  { name: 'Count', sig: 'Count[T any](items []T, fn func(T) bool) int', doc: 'Counts elements matching fn (browser + SSR).' },
  { name: 'Sum', sig: 'Sum[K comparable, V Number](m map[K]V) V', doc: 'Sums numeric map values (compiles to __pe.go.sum in browser).' },
  { name: 'SumSlice', sig: 'SumSlice[V Number](s []V) V', doc: 'Sums numeric slice values.' },
  { name: 'SumBy', sig: 'SumBy[T any](items []T, fn func(T) float64) float64', doc: 'Sums fn(x) across a slice (browser + SSR).' },
  { name: 'FormatNumber', sig: 'FormatNumber(val float64, decimals int) string', doc: 'Formats a float with comma separators and decimals.' },
  { name: 'Float', sig: 'Float(v any) float64', doc: 'Parses any value to float64 (browser + SSR).' },
  { name: 'Int', sig: 'Int(v any) int', doc: 'Parses any value to int (browser + SSR).' },
  { name: 'Str', sig: 'Str(v any) string', doc: 'Formats any value to string (browser + SSR).' },
  { name: 'Substr', sig: 'Substr(s string, start, length int) string', doc: 'Safely slices up to length runes of s (browser + SSR).' },
  { name: 'Navigate', sig: 'Navigate(url string, opts ...NavOption)', doc: 'Navigates to another page (or updates URL shallowly with lyn.WithShallow()) from an event handler.' },
  { name: 'WithReload', sig: 'WithReload() NavOption', doc: 'Forces a full page reload instead of an in-place SPA swap.' },
  { name: 'WithReplace', sig: 'WithReplace() NavOption', doc: 'Replaces the current browser history entry instead of pushing a new one.' },
  { name: 'WithShallow', sig: 'WithShallow() NavOption', doc: 'Updates the browser URL via the History API without refetching or swapping HTML.' },
  { name: 'WithTitle', sig: 'WithTitle(title string) NavOption', doc: 'Sets document.title during a shallow lyn.Navigate() transition.' },
  { name: 'PageTitle', sig: 'PageTitle(title string)', doc: 'Sets the SSR and reactive browser HTML document <title>.' },
  { name: 'PageHead', sig: 'PageHead(fragment string)', doc: 'Appends an SSR and reactive raw HTML tag into <head>.' },
  { name: 'PageStatus', sig: 'PageStatus(code int)', doc: 'Sets the HTTP status code for the rendered page.' },
  { name: 'PageRedirect', sig: 'PageRedirect(target string, status ...int)', doc: 'Redirects the page request.' },
  { name: 'PageNotFound', sig: 'PageNotFound()', doc: 'Renders the 404 NotFound page.' },
  { name: 'PageURL', sig: 'PageURL(component string, params ...map[string]any) string', doc: 'Builds a URL for a named page component.' },
  { name: 'PagePath', sig: 'PagePath() string', doc: 'Returns the current request path.' },
  { name: 'PageContext', sig: 'PageContext() context.Context', doc: 'Returns the active HTTP request context inside a page component.' },
  { name: 'PageCookie', sig: 'PageCookie(name string) string', doc: 'Reads a cookie from the current page request.' },
  { name: 'Cookie', sig: 'Cookie(ctx context.Context, name string) string', doc: 'Reads a cookie from an RPC/endpoint/page context.' },
  { name: 'SetCookie', sig: 'SetCookie(ctx context.Context, c *http.Cookie)', doc: 'Writes a Set-Cookie header on the active HTTP response.' },
  { name: 'Query', sig: 'Query(name string, defaultVal ...string) string', doc: 'Reads a string query parameter with optional default.' },
  { name: 'QueryInt', sig: 'QueryInt(name string, defaultVal int) int', doc: 'Reads an int query parameter with default.' },
  { name: 'QueryBool', sig: 'QueryBool(name string, defaultVal bool) bool', doc: 'Reads a bool query parameter with default.' },
  { name: 'UploadedFile', sig: 'type UploadedFile struct', doc: 'Represents a multipart/form-data uploaded file with Validate(rules), Extension(), Hash(), Open(), Bytes() and SaveTo(path). Files over App.UploadMemoryLimit (8 MiB) stay in a temp file (Data == nil).' },
  { name: 'UploadRules', sig: 'type UploadRules struct', doc: 'Validation constraints (MaxBytes, AllowedMIMEs, AllowedExtensions, Field) for UploadedFile.Validate.' },
  { name: 'UploadedFileFromContext', sig: 'UploadedFileFromContext(ctx context.Context, field string) (*UploadedFile, bool)', doc: 'Returns the first uploaded file attached to ctx for field.' },
  { name: 'UploadedFilesFromContext', sig: 'UploadedFilesFromContext(ctx context.Context, field string) []*UploadedFile', doc: 'Returns all uploaded files attached to ctx for field.' },
  { name: 'FakeUploadedFile', sig: 'FakeUploadedFile(name string, data []byte, mime string) *UploadedFile', doc: 'Creates an in-memory *UploadedFile for tests or programmatic uploads.' },
  { name: 'Handler', sig: 'type Handler struct', doc: 'Forwarded event handler prop type.' },
  { name: 'Event', sig: 'type Event struct', doc: 'Typed DOM event argument for event handlers.' },
  { name: 'ZIndex', sig: 'ZIndex(layer string, offset ...int) int', doc: 'Returns the base z-index for a semantic layer (base, sticky, dropdown, overlay, drawer, modal, popover, toast, tooltip) plus optional offset.' },
  { name: 'ZIndexNext', sig: 'ZIndexNext(layer ...string) int', doc: 'Allocates and pushes the next top z-index for a layer (default "modal") for nested modals/drawers.' },
  { name: 'ZIndexCurrent', sig: 'ZIndexCurrent(layer ...string) int', doc: 'Returns the current highest active z-index in a layer (or its base value when empty).' },
  { name: 'ZIndexRelease', sig: 'ZIndexRelease(layer string, value int) bool', doc: 'Releases a previously allocated z-index from a layer stack.' },
  { name: 'ZIndexConfigure', sig: 'ZIndexConfigure(layers map[string]int, replace ...bool) error', doc: 'Merges or replaces configured z-index layers.' },
  { name: 'ZIndexCSSVars', sig: 'ZIndexCSSVars(selector ...string) string', doc: 'Emits CSS custom properties (:root{--z-base:0;--z-modal:500;...}) for all configured z-index layers.' },
  { name: 'IsAllowed', sig: 'IsAllowed(ctx context.Context, key string) bool', doc: 'Checks whether the current user holds the granular RBAC permission key.' },
  { name: 'RegisterPermission', sig: 'RegisterPermission(key, label, group string)', doc: 'Registers a granular RBAC permission object visible in /_lyn/admin#rbac.' },
  { name: 'RequirePermission', sig: 'RequirePermission(ctx context.Context, key string) error', doc: 'Returns 403 Forbidden if the active user lacks the granular RBAC permission key.' },
  { name: 'RegisterAdmin', sig: 'RegisterAdmin(spec AdminSpec)', doc: 'Registers an endpoint or RPC panel in the Application Admin Console (/_lyn/admin).' }
];

/**
 * Resolves how to invoke the Lyn-Go CLI (`lyn` binary or `go run ./cmd/lyn`).
 * @param {vscode.Uri | undefined} docUri
 * @returns {{ cmd: string, prefixArgs: string[], cwd: string } | null}
 */
function resolveLynCLI(docUri) {
  const cfg = vscode.workspace.getConfiguration('lyng');
  const configuredBin = (cfg.get('binPath', '') || '').trim();
  const goBin = (cfg.get('goPath', 'go') || 'go').trim();

  const searchDirs = [];
  if (docUri && docUri.scheme === 'file') {
    let dir = path.dirname(docUri.fsPath);
    for (let i = 0; i < 12; i++) {
      searchDirs.push(dir);
      const parent = path.dirname(dir);
      if (parent === dir) break;
      dir = parent;
    }
  }
  for (const wf of vscode.workspace.workspaceFolders || []) {
    searchDirs.push(wf.uri.fsPath);
  }
  // Two levels above editors/vscode is the lyn-go repository root
  const extRepoRoot = path.resolve(__dirname, '..', '..');
  searchDirs.push(extRepoRoot);

  const projectRoot = findProjectRoot(docUri) || (vscode.workspace.workspaceFolders?.[0]?.uri.fsPath) || extRepoRoot;

  if (configuredBin) {
    return { cmd: configuredBin, prefixArgs: [], cwd: projectRoot };
  }

  const binName = process.platform === 'win32' ? 'lyn.exe' : 'lyn';
  for (const d of searchDirs) {
    const candidate = path.join(d, 'bin', binName);
    if (fs.existsSync(candidate)) {
      return { cmd: candidate, prefixArgs: [], cwd: projectRoot };
    }
  }

  // Fallback: run directly via `go run ./cmd/lyn` inside any discovered lyn-go checkout
  for (const d of searchDirs) {
    if (fs.existsSync(path.join(d, 'cmd', 'lyn', 'main.go'))) {
      return { cmd: goBin, prefixArgs: ['run', path.join(d, 'cmd', 'lyn')], cwd: d };
    }
  }

  return { cmd: binName, prefixArgs: [], cwd: projectRoot };
}

function findProjectRoot(docUri) {
  if (!docUri || docUri.scheme !== 'file') return null;
  let dir = path.dirname(docUri.fsPath);
  for (let i = 0; i < 15; i++) {
    if (fs.existsSync(path.join(dir, 'lyn.json'))) return dir;
    const parent = path.dirname(dir);
    if (parent === dir) break;
    dir = parent;
  }
  return null;
}

/**
 * Runs `lyn tool <mode> <file> [extraArg]` passing the document buffer on stdin.
 */
function runTool(mode, doc, extraArg) {
  return new Promise((resolve) => {
    const cli = resolveLynCLI(doc.uri);
    if (!cli) {
      resolve({ ok: false, error: 'Could not locate lyn CLI binary' });
      return;
    }
    const filePath = doc.uri.scheme === 'file' ? doc.uri.fsPath : doc.fileName;
    const args = [...cli.prefixArgs, 'tool', mode, filePath];
    if (extraArg !== undefined) args.push(extraArg);

    const child = cp.spawn(cli.cmd, args, { cwd: cli.cwd });
    let stdout = '';
    let stderr = '';
    child.stdout.on('data', (d) => { stdout += d.toString(); });
    child.stderr.on('data', (d) => { stderr += d.toString(); });
    child.on('error', (err) => {
      resolve({ ok: false, error: `Failed to run ${cli.cmd}: ${err.message}` });
    });
    child.on('close', () => {
      try {
        resolve(JSON.parse(stdout.trim() || '{}'));
      } catch {
        resolve({ ok: false, error: stderr.trim() || stdout.trim() || 'Unknown Lyn-Go error' });
      }
    });
    child.stdin.on('error', () => {});
    child.stdin.write(doc.getText());
    child.stdin.end();
  });
}

function runCLI(args, cwd, docUri) {
  return new Promise((resolve) => {
    const cli = resolveLynCLI(docUri);
    const child = cp.spawn(cli.cmd, [...cli.prefixArgs, ...args], { cwd: cwd || cli.cwd });
    let stdout = '';
    let stderr = '';
    child.stdout.on('data', (d) => { stdout += d.toString(); });
    child.stderr.on('data', (d) => { stderr += d.toString(); });
    child.on('error', (err) => resolve({ code: 1, stdout, stderr: err.message }));
    child.on('close', (code) => resolve({ code: code || 0, stdout, stderr }));
  });
}

function isLspEnabled() {
  return vscode.workspace.getConfiguration('lyn').get('lsp.enable', false);
}

class LspBridge {
  constructor(cli, rootUri) {
    this.cli = cli;
    this.rootUri = rootUri;
    this.proc = null;
    this.buf = Buffer.alloc(0);
    this.nextId = 1;
    this.pending = new Map();
    this.ready = null;
  }

  start() {
    if (this.ready) return this.ready;
    this.proc = cp.spawn(this.cli.cmd, [...this.cli.prefixArgs, 'lsp'], { cwd: this.cli.cwd });
    this.proc.stdout.on('data', (chunk) => this._onData(chunk));
    this.proc.stderr.on('data', (chunk) => output.append(chunk.toString()));
    this.proc.on('exit', () => {
      for (const { resolve } of this.pending.values()) resolve(null);
      this.pending.clear();
      this.proc = null;
      this.ready = null;
    });
    this.ready = this.request('initialize', {
      processId: process.pid,
      rootUri: this.rootUri || null,
      capabilities: {
        textDocument: {
          hover: { contentFormat: ['markdown', 'plaintext'] },
          completion: { completionItem: { snippetSupport: true } }
        }
      }
    }).then(() => {
      this.notify('initialized', {});
      return true;
    }).catch(() => false);
    return this.ready;
  }

  _send(payload) {
    if (!this.proc || !this.proc.stdin.writable) return;
    const body = Buffer.from(JSON.stringify(payload), 'utf8');
    const header = Buffer.from(`Content-Length: ${body.length}\r\n\r\n`, 'utf8');
    this.proc.stdin.write(Buffer.concat([header, body]));
  }

  request(method, params) {
    return new Promise((resolve) => {
      if (!this.proc) { resolve(null); return; }
      const id = this.nextId++;
      this.pending.set(id, { resolve });
      this._send({ jsonrpc: '2.0', id, method, params });
    });
  }

  notify(method, params) {
    this._send({ jsonrpc: '2.0', method, params });
  }

  _onData(chunk) {
    this.buf = Buffer.concat([this.buf, chunk]);
    while (true) {
      const idx = this.buf.indexOf('\r\n\r\n');
      if (idx < 0) return;
      const hdr = this.buf.slice(0, idx).toString('utf8');
      const m = /Content-Length:\s*(\d+)/i.exec(hdr);
      if (!m) { this.buf = this.buf.slice(idx + 4); continue; }
      const len = parseInt(m[1], 10);
      const total = idx + 4 + len;
      if (this.buf.length < total) return;
      const raw = this.buf.slice(idx + 4, total).toString('utf8');
      this.buf = this.buf.slice(total);
      let msg;
      try { msg = JSON.parse(raw); } catch { continue; }
      if (msg.id !== undefined && this.pending.has(msg.id)) {
        const { resolve } = this.pending.get(msg.id);
        this.pending.delete(msg.id);
        resolve(msg.error ? null : msg.result);
      } else if (msg.method === 'textDocument/publishDiagnostics' && msg.params) {
        this._handleDiagnostics(msg.params);
      }
    }
  }

  _handleDiagnostics(params) {
    if (!params.uri) return;
    const uri = vscode.Uri.parse(params.uri);
    const items = (params.diagnostics || []).map((d) => {
      const r = d.range || { start: { line: 0, character: 0 }, end: { line: 0, character: 1 } };
      const range = new vscode.Range(
        new vscode.Position(r.start.line || 0, r.start.character || 0),
        new vscode.Position(r.end.line || 0, r.end.character || 1)
      );
      const sev = d.severity === 2 ? vscode.DiagnosticSeverity.Warning : vscode.DiagnosticSeverity.Error;
      const diag = new vscode.Diagnostic(range, d.message || '', sev);
      diag.source = d.source || 'lyn-lsp';
      return diag;
    });
    diagnostics.set(uri, items);
  }

  stop() {
    if (!this.proc) return;
    try {
      this.notify('shutdown', null);
      this.notify('exit', null);
      this.proc.kill();
    } catch (_) {}
    this.proc = null;
    this.ready = null;
  }
}

async function ensureLsp(docUri) {
  if (!isLspEnabled()) return null;
  if (!lspClient) {
    const cli = resolveLynCLI(docUri);
    if (!cli) return null;
    const rootDir = findProjectRoot(docUri) || vscode.workspace.workspaceFolders?.[0]?.uri.fsPath || cli.cwd;
    lspClient = new LspBridge(cli, rootDir ? vscode.Uri.file(rootDir).toString() : null);
  }
  const ok = await lspClient.start();
  return ok ? lspClient : null;
}

// -----------------------------------------------------------------------------
// Live Diagnostics & Quick Fixes

async function validateDocument(doc) {
  if (doc.languageId !== 'lyng') return;
  if (isLspEnabled()) {
    const client = await ensureLsp(doc.uri);
    if (client) {
      client.notify('textDocument/didChange', {
        textDocument: { uri: doc.uri.toString(), version: doc.version },
        contentChanges: [{ text: doc.getText() }]
      });
      return;
    }
  }
  const enabled = vscode.workspace.getConfiguration('lyng').get('diagnostics.enable', true);
  if (!enabled) {
    diagnostics.delete(doc.uri);
    return;
  }

  const version = doc.version;
  const res = await runTool('check', doc);
  if (doc.version !== version) return;

  if (Array.isArray(res.serverFunctions)) {
    serverFuncsByDoc.set(doc.uri.toString(), new Set(res.serverFunctions));
  }

  const items = [];
  for (const err of res.diagnostics || []) {
    const lineIdx = Math.max(0, Math.min(doc.lineCount - 1, (err.line || 1) - 1));
    const colIdx = Math.max(0, (err.col || 1) - 1);
    const pos = new vscode.Position(lineIdx, colIdx);
    const wordRange = doc.getWordRangeAtPosition(pos, /[A-Za-z_][A-Za-z0-9_]*|<\/?[A-Za-z][\w.-]*/);
    const range = wordRange || new vscode.Range(pos, pos.translate(0, 1));
    const fullMsg = err.suggestion ? `${err.message} ${err.suggestion}` : err.message;
    const diag = new vscode.Diagnostic(range, fullMsg, vscode.DiagnosticSeverity.Error);
    diag.source = 'lyn-go';
    if (err.suggestion) {
      const m = /Did you mean "([^"]+)"\?/.exec(err.suggestion);
      if (m) diag.lyngSuggestion = m[1];
    }
    items.push(diag);
  }

  diagnostics.set(doc.uri, items);
}

function scheduleValidation(doc) {
  if (doc.languageId !== 'lyng') return;
  const key = doc.uri.toString();
  if (pendingTimers.has(key)) clearTimeout(pendingTimers.get(key));
  pendingTimers.set(key, setTimeout(() => {
    pendingTimers.delete(key);
    validateDocument(doc);
  }, 250));
}

// -----------------------------------------------------------------------------
// Symbol Lookup (Go to Definition & Hover)

function symbolAtPosition(doc, position) {
  const range = doc.getWordRangeAtPosition(position, /[A-Za-z_][A-Za-z0-9_]*(?:\.[A-Za-z_][A-Za-z0-9_]*)*/);
  if (!range) return null;
  const name = doc.getText(range);
  const line = doc.lineAt(range.start.line).text;
  const before = line.slice(0, range.start.character);
  const after = line.slice(range.end.character);

  if (/<\/?$/.test(before)) {
    const short = name.includes('.') ? name.split('.').pop() : name;
    if (/^[A-Z]/.test(short)) return { name, range, isTag: true };
  }
  if (/^\s*\(/.test(after) && !/\bfunc\s+$/.test(before)) {
    return { name, range, isTag: false };
  }
  return null;
}

function formatSignature(info) {
  const params = (info.params || []).map((p) => `${p.name} ${p.type}`).join(', ');
  if (info.kind === 'component') {
    return `func ${info.name}(${params}) lyn.Node`;
  }
  const rets = info.returns || [];
  let retStr = '';
  if (rets.length === 1) retStr = ' ' + rets[0];
  else if (rets.length > 1) retStr = ` (${rets.join(', ')})`;
  return `func ${info.name}(${params})${retStr}`;
}

// -----------------------------------------------------------------------------
// Auto-Closing JSX Tags

function handleAutoCloseTag(event) {
  if (!vscode.workspace.getConfiguration('lyng').get('autoCloseTags', true)) return;
  const doc = event.document;
  if (doc.languageId !== 'lyng') return;
  if (event.contentChanges.length !== 1) return;
  const change = event.contentChanges[0];
  if (change.text !== '>') return;

  const editor = vscode.window.activeTextEditor;
  if (!editor || editor.document !== doc) return;

  const pos = change.range.start.translate(0, 1);
  const lineText = doc.lineAt(pos.line).text.slice(0, pos.character);

  // Skip closing tags `</foo>`, self-closing `<foo/>`, arrows `=>`, comparisons `a > b`
  if (/\/$|=>$|-$/.test(lineText.slice(0, -1))) return;
  const m = /<([A-Za-z][A-Za-z0-9_.-]*)(?:\s[^<>]*)?>$/.exec(lineText);
  if (!m) return;
  const tag = m[1];
  if (VOID_TAGS.has(tag.toLowerCase())) return;

  // Verify the text immediately after cursor doesn't already close this tag
  const rest = doc.lineAt(pos.line).text.slice(pos.character);
  if (rest.startsWith(`</${tag}>`)) return;

  editor.insertSnippet(new vscode.SnippetString(`$0</${tag}>`), pos);
}

// -----------------------------------------------------------------------------
// Commands

async function cmdCompilePreview() {
  const editor = vscode.window.activeTextEditor;
  if (!editor || editor.document.languageId !== 'lyng') {
    vscode.window.showWarningMessage('Open a .lyng file to preview its compiled Go + JS output.');
    return;
  }
  const doc = editor.document;
  await doc.save();
  const res = await runCLI(['compile', doc.uri.fsPath], path.dirname(doc.uri.fsPath), doc.uri);
  const content = res.code === 0 ? res.stdout : `// Compile failed:\n${res.stderr || res.stdout}`;
  const previewDoc = await vscode.workspace.openTextDocument({ language: 'go', content });
  await vscode.window.showTextDocument(previewDoc, { viewColumn: vscode.ViewColumn.Beside, preview: true });
}

function cmdServe() {
  const editor = vscode.window.activeTextEditor;
  const docUri = editor?.document?.uri;
  const projRoot = findProjectRoot(docUri) || vscode.workspace.workspaceFolders?.[0]?.uri.fsPath;
  if (!projRoot) {
    vscode.window.showErrorMessage('No Lyn-Go project (lyn.json) found in workspace.');
    return;
  }
  const cfg = vscode.workspace.getConfiguration('lyng');
  const host = cfg.get('serve.host', '127.0.0.1');
  const port = cfg.get('serve.port', 8080);
  const cli = resolveLynCLI(docUri);

  if (devTerminal) {
    try { devTerminal.dispose(); } catch (_) {}
  }
  devTerminal = vscode.window.createTerminal({ name: 'Lyn-Go Dev Server', cwd: projRoot });
  devTerminal.show(true);
  const cmdStr = [cli.cmd, ...cli.prefixArgs, 'serve', '.', `--host=${host}`, `--port=${port}`]
    .map((s) => (/\s/.test(s) ? `"${s}"` : s))
    .join(' ');
  devTerminal.sendText(cmdStr);
}

function cmdBuild() {
  const editor = vscode.window.activeTextEditor;
  const docUri = editor?.document?.uri;
  const projRoot = findProjectRoot(docUri) || vscode.workspace.workspaceFolders?.[0]?.uri.fsPath;
  if (!projRoot) {
    vscode.window.showErrorMessage('No Lyn-Go project (lyn.json) found in workspace.');
    return;
  }
  const cli = resolveLynCLI(docUri);
  const term = vscode.window.createTerminal({ name: 'Lyn-Go Build', cwd: projRoot });
  term.show(true);
  const cmdStr = [cli.cmd, ...cli.prefixArgs, 'build', '.']
    .map((s) => (/\s/.test(s) ? `"${s}"` : s))
    .join(' ');
  term.sendText(cmdStr);
}

async function cmdCheckOrList(subcmd) {
  const editor = vscode.window.activeTextEditor;
  const docUri = editor?.document?.uri;
  const projRoot = findProjectRoot(docUri) || vscode.workspace.workspaceFolders?.[0]?.uri.fsPath;
  if (!projRoot) {
    vscode.window.showErrorMessage('No Lyn-Go project (lyn.json) found in workspace.');
    return;
  }
  output.clear();
  output.show(true);
  output.appendLine(`$ lyn ${subcmd} ${projRoot}\n`);
  const res = await runCLI([subcmd, projRoot], projRoot, docUri);
  if (res.stdout) output.appendLine(res.stdout);
  if (res.stderr) output.appendLine(res.stderr);
}

function cmdOpenStudio() {
  const cfg = vscode.workspace.getConfiguration('lyng');
  const host = cfg.get('serve.host', '127.0.0.1');
  const port = cfg.get('serve.port', 8080);
  vscode.env.openExternal(vscode.Uri.parse(`http://${host}:${port}/_lyn/studio`));
}

function cmdOpenAdmin() {
  const cfg = vscode.workspace.getConfiguration('lyng');
  const host = cfg.get('serve.host', '127.0.0.1');
  const port = cfg.get('serve.port', 8080);
  vscode.env.openExternal(vscode.Uri.parse(`http://${host}:${port}/_lyn/admin`));
}

// -----------------------------------------------------------------------------
// Activation

function activate(context) {
  diagnostics = vscode.languages.createDiagnosticCollection('lyn-go');
  output = vscode.window.createOutputChannel('Lyn-Go');
  context.subscriptions.push(diagnostics, output);

  // Validate open & changed .lyng documents
  for (const doc of vscode.workspace.textDocuments) {
    if (doc.languageId === 'lyng') {
      if (isLspEnabled()) {
        ensureLsp(doc.uri).then((client) => {
          if (client) {
            client.notify('textDocument/didOpen', {
              textDocument: { uri: doc.uri.toString(), languageId: 'lyng', version: doc.version, text: doc.getText() }
            });
          }
        });
      } else {
        validateDocument(doc);
      }
    }
  }
  context.subscriptions.push(
    vscode.workspace.onDidOpenTextDocument(async (doc) => {
      if (doc.languageId !== 'lyng') return;
      if (isLspEnabled()) {
        const client = await ensureLsp(doc.uri);
        if (client) {
          client.notify('textDocument/didOpen', {
            textDocument: { uri: doc.uri.toString(), languageId: 'lyng', version: doc.version, text: doc.getText() }
          });
          return;
        }
      }
      validateDocument(doc);
    }),
    vscode.workspace.onDidSaveTextDocument(async (doc) => {
      symbolCache.delete(findProjectRoot(doc.uri) || doc.uri.toString());
      if (doc.languageId === 'lyng' && isLspEnabled() && lspClient) {
        lspClient.notify('textDocument/didSave', { textDocument: { uri: doc.uri.toString() }, text: doc.getText() });
        return;
      }
      validateDocument(doc);
    }),
    vscode.workspace.onDidChangeTextDocument((ev) => {
      handleAutoCloseTag(ev);
      scheduleValidation(ev.document);
    }),
    vscode.workspace.onDidCloseTextDocument((doc) => {
      if (doc.languageId === 'lyng' && isLspEnabled() && lspClient) {
        lspClient.notify('textDocument/didClose', { textDocument: { uri: doc.uri.toString() } });
      }
      diagnostics.delete(doc.uri);
      serverFuncsByDoc.delete(doc.uri.toString());
    }),
    vscode.workspace.onDidChangeConfiguration((ev) => {
      if (ev.affectsConfiguration('lyn.lsp.enable')) {
        if (!isLspEnabled() && lspClient) {
          lspClient.stop();
          lspClient = null;
        }
        for (const doc of vscode.workspace.textDocuments) {
          if (doc.languageId === 'lyng') validateDocument(doc);
        }
      }
    })
  );

  // Go to Definition
  context.subscriptions.push(
    vscode.languages.registerDefinitionProvider('lyng', {
      async provideDefinition(doc, pos) {
        if (isLspEnabled()) {
          const client = await ensureLsp(doc.uri);
          if (client) {
            const res = await client.request('textDocument/definition', {
              textDocument: { uri: doc.uri.toString() },
              position: { line: pos.line, character: pos.character }
            });
            const locs = Array.isArray(res) ? res : (res ? [res] : []);
            if (locs.length > 0 && locs[0].uri) {
              const r = locs[0].range || { start: { line: 0, character: 0 } };
              return new vscode.Location(vscode.Uri.parse(locs[0].uri), new vscode.Position(r.start.line || 0, r.start.character || 0));
            }
          }
        }
        const sym = symbolAtPosition(doc, pos);
        if (!sym) return null;
        const info = await runTool('lookup', doc, sym.name);
        if (!info.found || !info.file) return null;
        const targetPos = new vscode.Position(Math.max(0, (info.line || 1) - 1), Math.max(0, (info.col || 1) - 1));
        return new vscode.Location(vscode.Uri.file(info.file), targetPos);
      }
    })
  );

  // Hover Provider
  context.subscriptions.push(
    vscode.languages.registerHoverProvider('lyng', {
      async provideHover(doc, pos) {
        if (isLspEnabled()) {
          const client = await ensureLsp(doc.uri);
          if (client) {
            const res = await client.request('textDocument/hover', {
              textDocument: { uri: doc.uri.toString() },
              position: { line: pos.line, character: pos.character }
            });
            if (res && res.contents) {
              const val = typeof res.contents === 'string' ? res.contents : (res.contents.value || '');
              if (val) return new vscode.Hover(new vscode.MarkdownString(val));
            }
          }
        }
        const line = doc.lineAt(pos.line).text;
        const lynRange = doc.getWordRangeAtPosition(pos, /lyn\.[A-Za-z_][A-Za-z0-9_]*/);
        if (lynRange) {
          const fnName = doc.getText(lynRange).slice(4);
          const builtin = LYN_BUILTINS.find((b) => b.name === fnName);
          if (builtin) {
            const md = new vscode.MarkdownString();
            md.appendCodeblock(`lyn.${builtin.sig}`, 'go');
            md.appendMarkdown(builtin.doc);
            return new vscode.Hover(md, lynRange);
          }
        }

        const sym = symbolAtPosition(doc, pos);
        if (!sym) return null;
        const info = await runTool('lookup', doc, sym.name);
        if (!info.found) return null;

        const md = new vscode.MarkdownString();
        md.appendCodeblock(formatSignature(info), 'go');
        const tags = [];
        if (info.kind === 'component') tags.push('Lyn-Go Component');
        const rpcSet = serverFuncsByDoc.get(doc.uri.toString());
        if (rpcSet && rpcSet.has(info.fqn)) tags.push('Server RPC (`POST /_lyn/rpc`)');
        if (info.route) tags.push(`Route: \`${info.method ? info.method + ' ' : ''}${info.route}\``);
        if (tags.length > 0) md.appendMarkdown(tags.join(' · ') + '\n\n');
        md.appendMarkdown(`Defined in \`${path.basename(info.file || '')}:${info.line || 1}\``);
        return new vscode.Hover(md, sym.range);
      }
    })
  );

  // Quick Fix Provider ("Did you mean ...?")
  context.subscriptions.push(
    vscode.languages.registerCodeActionsProvider('lyng', {
      provideCodeActions(doc, _range, ctx) {
        const actions = [];
        for (const d of ctx.diagnostics) {
          if (d.source === 'lyn-go' && d.lyngSuggestion) {
            const fix = new vscode.CodeAction(`Change to "${d.lyngSuggestion}"`, vscode.CodeActionKind.QuickFix);
            fix.edit = new vscode.WorkspaceEdit();
            fix.edit.replace(doc.uri, d.range, d.lyngSuggestion);
            fix.diagnostics = [d];
            fix.isPreferred = true;
            actions.push(fix);
          }
        }
        return actions;
      }
    })
  );

  // Completion Provider (`lyn.`, `//lyn:`, `<Component`, and component props)
  context.subscriptions.push(
    vscode.languages.registerCompletionItemProvider('lyng', {
      async provideCompletionItems(doc, pos) {
        const linePrefix = doc.lineAt(pos.line).text.slice(0, pos.character);

        // //lyn: directives
        if (/\/\/lyn:[a-z]*$/.test(linePrefix)) {
          return [
            makeSnippet('route', 'route /${1:path}/{${2:param}}', 'Custom page or JSON endpoint route'),
            makeSnippet('admin', 'admin group=${1:Dashboard} type=${2|table,stats,log,detail,chart,form,action,import,toggle|} title="${3:Overview}" order=${4:10}', 'Expose endpoint/RPC in /_lyn/admin'),
            makeSnippet('permission', 'permission ${1:items.manage} label="${2:Manage Items}" group="${3:Items}"', 'Declare granular RBAC Permission Object'),
            makeSnippet('service', 'service ${1:billing}', 'Assign this RPC function to a named microservice'),
            makeSnippet('auth', 'auth ${1:ability}', 'Require authentication (and optional ability)'),
            makeSnippet('ratelimit', 'ratelimit ${1:60} ${2:60s}', 'Apply fixed-window rate limiting'),
            makeSnippet('middleware', 'middleware ${1:MiddlewareName}', 'Attach named route middleware')
          ];
        }

        // permission="..." RBAC attribute inside JSX tags
        if (/\s+perm[A-Za-z]*$/.test(linePrefix)) {
          const item = new vscode.CompletionItem('permission', vscode.CompletionItemKind.Property);
          item.detail = 'Granular RBAC permission key';
          item.insertText = new vscode.SnippetString('permission="${1:resource.action}"');
          return [item];
        }

        // lyn.* helpers
        if (/\blyn\.[A-Za-z0-9_]*$/.test(linePrefix)) {
          return LYN_BUILTINS.map((b) => {
            const item = new vscode.CompletionItem(b.name, vscode.CompletionItemKind.Function);
            item.detail = `lyn.${b.sig}`;
            item.documentation = b.doc;
            return item;
          });
        }

        // Inside `<ComponentTag ...` -> suggest typed component props
        const propMatch = /<((?:[a-z][a-zA-Z0-9_]*\.)?[A-Z][a-zA-Z0-9_]*)\s+[^>]*$/.exec(linePrefix);
        if (propMatch) {
          const syms = await getSymbols(doc);
          const tagName = propMatch[1];
          const shortTag = tagName.includes('.') ? tagName.split('.').pop() : tagName;
          const comp = (syms.components || []).find((c) => c.name === shortTag);
          if (comp) {
            return (comp.params || [])
              .filter((p) => p.name !== 'children')
              .map((p) => {
                const item = new vscode.CompletionItem(p.name, vscode.CompletionItemKind.Property);
                item.detail = p.type;
                item.insertText = p.type === 'string'
                  ? new vscode.SnippetString(`${p.name}="\${1}"`)
                  : new vscode.SnippetString(`${p.name}={\${1}}`);
                return item;
              });
          }
        }

        // After `<` -> suggest project components
        if (/<[A-Za-z0-9_.]*$/.test(linePrefix)) {
          const syms = await getSymbols(doc);
          return (syms.components || []).map((c) => {
            const item = new vscode.CompletionItem(c.name, vscode.CompletionItemKind.Class);
            item.detail = `${c.fqn} (${(c.params || []).map((p) => `${p.name} ${p.type}`).join(', ')})`;
            const reqProps = (c.params || []).filter((p) => p.name !== 'children');
            const attrSnip = reqProps.map((p, idx) =>
              p.type === 'string' ? `${p.name}="\${${idx + 1}}"` : `${p.name}={\${${idx + 1}}}`
            ).join(' ');
            const space = attrSnip ? ' ' : '';
            item.insertText = c.hasChildren
              ? new vscode.SnippetString(`${c.name}${space}${attrSnip}>\${0}</${c.name}>`)
              : new vscode.SnippetString(`${c.name}${space}${attrSnip} />`);
            return item;
          });
        }

        return null;
      }
    }, '.', ':', '<', ' ')
  );

  // Register Commands
  context.subscriptions.push(
    vscode.commands.registerCommand('lyng.compilePreview', cmdCompilePreview),
    vscode.commands.registerCommand('lyng.serve', cmdServe),
    vscode.commands.registerCommand('lyng.build', cmdBuild),
    vscode.commands.registerCommand('lyng.check', () => cmdCheckOrList('check')),
    vscode.commands.registerCommand('lyng.list', () => cmdCheckOrList('list')),
    vscode.commands.registerCommand('lyng.openStudio', cmdOpenStudio),
    vscode.commands.registerCommand('lyng.openAdmin', cmdOpenAdmin)
  );
}

async function getSymbols(doc) {
  const key = findProjectRoot(doc.uri) || doc.uri.toString();
  const cached = symbolCache.get(key);
  if (cached && Date.now() - cached.at < 3000) return cached.data;
  const data = await runTool('symbols', doc);
  symbolCache.set(key, { at: Date.now(), data });
  return data;
}

function makeSnippet(label, snippet, detail) {
  const item = new vscode.CompletionItem(label, vscode.CompletionItemKind.Keyword);
  item.insertText = new vscode.SnippetString(snippet);
  item.detail = detail;
  return item;
}

function deactivate() {
  for (const timer of pendingTimers.values()) clearTimeout(timer);
  pendingTimers.clear();
  if (lspClient) {
    lspClient.stop();
    lspClient = null;
  }
}

module.exports = { activate, deactivate };
