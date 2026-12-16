package dev

import (
	"context"
	"encoding/json"
	"net/http"
	"runtime"
	"strings"

	"github.com/lyn-framework/lyn-go/lyn"
	"github.com/lyn-framework/lyn-go/src/auth"
	"github.com/lyn-framework/lyn-go/src/broadcast"
	"github.com/lyn-framework/lyn-go/src/cache"
	"github.com/lyn-framework/lyn-go/src/compiler"
	"github.com/lyn-framework/lyn-go/src/config"
	"github.com/lyn-framework/lyn-go/src/db"
	"github.com/lyn-framework/lyn-go/src/live"
	"github.com/lyn-framework/lyn-go/src/mail"
	"github.com/lyn-framework/lyn-go/src/queue"
	"github.com/lyn-framework/lyn-go/src/schedule"
	"github.com/lyn-framework/lyn-go/src/trace"
	"github.com/lyn-framework/lyn-go/src/workflow"
)

// Studio serves the zero-dependency Lyn Studio management UI at `/_lyn/studio`.
type Studio struct {
	RootDir  string
	App      *lyn.App
	Auth     *auth.Manager
	DB       *db.Connection
	Migrator *db.Migrator
	Profiler *Profiler
	// Guard optionally replaces the loopback-client check (an explicit opt-out, e.g. for a
	// trusted VPN). The Host allow-list, Origin and X-Lyn-Studio checks always still apply.
	Guard func(r *http.Request) bool
	// AllowedHosts lists extra Host names (without port) accepted besides localhost,
	// *.localhost, 127.0.0.0/8 and [::1] (see also $LYN_STUDIO_HOSTS).
	AllowedHosts []string

	disabled        bool
	removeQueryHook func()
}

var defaultDB = db.Default

// StudioEnabled reports whether NewStudio would enable Studio for app: LYN_STUDIO=1 forces it
// on, LYN_STUDIO=0 forces it off, otherwise it requires app.Hot or app.Debug.
func StudioEnabled(app *lyn.App) bool {
	switch studioEnvSetting() {
	case 1:
		return true
	case -1:
		return false
	}
	return app != nil && (app.Hot || app.Debug)
}

// NewStudio attaches a Studio dashboard (and hooks up the Profiler and dev panic page) to app.
//
// Outside development (app not Hot/Debug and LYN_STUDIO unset) it returns a disabled Studio
// that answers 404 and installs no hooks, so `dev.NewStudio(".", app)` is safe to leave in
// production code.
func NewStudio(rootDir string, app *lyn.App) *Studio {
	prof := NewProfiler()
	s := &Studio{
		RootDir:  rootDir,
		App:      app,
		Auth:     auth.Default,
		Profiler: prof,
	}
	if !StudioEnabled(app) {
		s.disabled = true
		return s
	}
	if app != nil {
		app.OnRequest = prof.RecordRequest
		app.OnPanic = PanicHook(rootDir)
	}
	if conn := defaultDB(); conn != nil {
		// Multi-hook API: coexists with trace and other observers (bound args stay redacted).
		s.removeQueryHook = conn.AddQueryHook(prof.RecordQuery)
		s.DB = conn
	}
	if app != nil {
		app.Studio = s
	}
	return s
}

// Close detaches Studio's SQL profiler hook from the database connection.
func (s *Studio) Close() {
	if s != nil && s.removeQueryHook != nil {
		s.removeQueryHook()
		s.removeQueryHook = nil
	}
}

// Enabled reports whether this Studio serves requests (see NewStudio).
func (s *Studio) Enabled() bool { return s != nil && !s.disabled }

func (s *Studio) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Studio is never readable cross-origin: drop Access-Control-* set by app-wide middleware.
	stripCORSHeaders(w.Header())
	w = &noCORSWriter{ResponseWriter: w}
	h := w.Header()
	h.Set("X-Frame-Options", "DENY")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "frame-ancestors 'none'")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "no-store")

	if s.disabled {
		http.NotFound(w, r)
		return
	}
	if !hostAllowed(r.Host, s.AllowedHosts) {
		http.Error(w, "Lyn Studio: Host not allowed", http.StatusForbidden)
		return
	}
	if !originAllowed(r) {
		http.Error(w, "Lyn Studio: cross-origin request refused", http.StatusForbidden)
		return
	}
	if !s.isAllowed(r) {
		http.Error(w, "Lyn Studio is only accessible from localhost", http.StatusForbidden)
		return
	}

	p := r.URL.Path
	if p == "/_lyn/studio" || p == "/_lyn/studio/" {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(studioHTML))
		return
	}

	if strings.HasPrefix(p, "/_lyn/studio/api/") {
		// Every API call (GETs included) needs the custom header: browsers cannot attach it
		// cross-site without a CORS preflight, and Sec-Fetch-Site must not be cross-site.
		if r.Header.Get("X-Lyn-Studio") != "1" {
			writeStudioJSON(w, http.StatusForbidden, map[string]any{"error": "Missing X-Lyn-Studio header"})
			return
		}
		if strings.EqualFold(r.Header.Get("Sec-Fetch-Site"), "cross-site") {
			writeStudioJSON(w, http.StatusForbidden, map[string]any{"error": "Cross-site request refused"})
			return
		}
		s.handleAPI(w, r, strings.TrimPrefix(p, "/_lyn/studio/api/"))
		return
	}

	http.NotFound(w, r)
}

func (s *Studio) isAllowed(r *http.Request) bool {
	if s.Guard != nil {
		return s.Guard(r)
	}
	return isLocalClient(r)
}

func (s *Studio) verifyMutate(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodPost {
		writeStudioJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
		return false
	}
	// X-Lyn-Studio, Host and Origin were already enforced for every API request in ServeHTTP.
	return true
}

// sessionImpersonation returns the user impersonated for r's own session (falling back to
// the legacy process-global override, which Studio no longer sets).
func (s *Studio) sessionImpersonation(r *http.Request) *auth.User {
	if s.Auth == nil {
		return nil
	}
	if s.Auth.Sessions != nil {
		if sess := s.Auth.Sessions.Lookup(r); sess != nil {
			if v, ok := sess.GetValue("impersonated_user"); ok {
				if u, ok := v.(*auth.User); ok && u != nil {
					return u
				}
			}
		}
	}
	return s.Auth.ImpersonatedUser()
}

func (s *Studio) handleAPI(w http.ResponseWriter, r *http.Request, sub string) {
	switch sub {
	case "overview":
		pages := s.App.Routes.Pages()
		eps := s.App.Routes.Endpoints()
		rpcs := s.App.Server.All()
		comps := s.App.Components.All()
		writeStudioJSON(w, http.StatusOK, map[string]any{
			"goVersion": runtime.Version(),
			"rootDir":   s.RootDir,
			"spa":       s.App.SPA,
			"hot":       s.App.Hot,
			"counts": map[string]int{
				"pages":      len(pages),
				"endpoints":  len(eps),
				"rpcs":       len(rpcs),
				"components": len(comps),
			},
			"live": live.Default.Stats(),
			"env":  config.MaskedEnv(),
		})

	case "routes":
		writeStudioJSON(w, http.StatusOK, map[string]any{
			"pages":     s.App.Routes.Pages(),
			"endpoints": s.App.Routes.Endpoints(),
			"rpcs":      s.App.Server.All(),
		})

	case "middlewares":
		writeStudioJSON(w, http.StatusOK, map[string]any{
			"named":     auth.NamedMiddlewares(),
			"pages":     s.App.Routes.Pages(),
			"endpoints": s.App.Routes.Endpoints(),
			"rpcs":      s.App.Server.All(),
		})

	case "impersonation":
		var users []*auth.User
		if s.Auth != nil && s.Auth.Provider != nil {
			users, _ = s.Auth.Provider.ListUsers()
		}
		active := s.sessionImpersonation(r)
		writeStudioJSON(w, http.StatusOK, map[string]any{
			"active": active,
			"users":  users,
		})

	case "impersonation/start":
		if !s.verifyMutate(w, r) {
			return
		}
		var req struct {
			ID string `json:"id"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if s.Auth == nil || s.Auth.Provider == nil {
			writeStudioJSON(w, http.StatusBadRequest, map[string]any{"error": "No auth.UserProvider configured"})
			return
		}
		u, err := s.Auth.Provider.FindByID(req.ID)
		if err != nil || u == nil {
			writeStudioJSON(w, http.StatusNotFound, map[string]any{"error": "User not found"})
			return
		}
		// Per-session impersonation: only the developer's own browser session is affected.
		s.Auth.ImpersonateSession(w, r, u)
		writeStudioJSON(w, http.StatusOK, map[string]any{"ok": true, "active": u})

	case "impersonation/stop":
		if !s.verifyMutate(w, r) {
			return
		}
		if s.Auth != nil {
			s.Auth.StopImpersonatingSession(w, r)
			s.Auth.StopImpersonating() // clear any legacy process-global override too
		}
		writeStudioJSON(w, http.StatusOK, map[string]any{"ok": true})

	case "db/tables":
		conn := s.activeDB()
		if conn == nil {
			writeStudioJSON(w, http.StatusOK, map[string]any{"connected": false, "tables": []string{}})
			return
		}
		tables, err := conn.Tables(r.Context())
		if err != nil {
			writeStudioJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		writeStudioJSON(w, http.StatusOK, map[string]any{"connected": true, "dialect": conn.Dialect, "tables": tables})

	case "db/rows":
		conn := s.activeDB()
		if conn == nil {
			writeStudioJSON(w, http.StatusBadRequest, map[string]any{"error": "Database not connected"})
			return
		}
		tbl := r.URL.Query().Get("table")
		rows, err := conn.Table(tbl).Limit(50).Get(r.Context())
		if err != nil {
			writeStudioJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeStudioJSON(w, http.StatusOK, map[string]any{"table": tbl, "rows": rows})

	case "db/query":
		if !s.verifyMutate(w, r) {
			return
		}
		conn := s.activeDB()
		if conn == nil {
			writeStudioJSON(w, http.StatusBadRequest, map[string]any{"error": "Database not connected"})
			return
		}
		var req struct {
			SQL string `json:"sql"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		stmt, err := checkReadOnlySQL(req.SQL)
		if err != nil {
			writeStudioJSON(w, http.StatusForbidden, map[string]any{"error": "Studio SQL runner only permits a single read-only statement: " + err.Error()})
			return
		}
		rows, err := runReadOnlyQuery(r.Context(), conn, stmt)
		if err != nil {
			writeStudioJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeStudioJSON(w, http.StatusOK, map[string]any{"rows": rows})

	case "migrations":
		if s.Migrator == nil {
			writeStudioJSON(w, http.StatusOK, map[string]any{"configured": false, "migrations": []any{}})
			return
		}
		st, err := s.Migrator.Status(r.Context())
		if err != nil {
			writeStudioJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		writeStudioJSON(w, http.StatusOK, map[string]any{"configured": true, "migrations": st})

	case "migrations/run":
		if !s.verifyMutate(w, r) {
			return
		}
		if s.Migrator == nil {
			writeStudioJSON(w, http.StatusBadRequest, map[string]any{"error": "Migrator not configured"})
			return
		}
		ran, err := s.Migrator.Migrate(context.Background())
		if err != nil {
			writeStudioJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		writeStudioJSON(w, http.StatusOK, map[string]any{"ok": true, "ran": ran})

	case "migrations/rollback":
		if !s.verifyMutate(w, r) {
			return
		}
		if s.Migrator == nil {
			writeStudioJSON(w, http.StatusBadRequest, map[string]any{"error": "Migrator not configured"})
			return
		}
		rolled, err := s.Migrator.Rollback(context.Background(), 1)
		if err != nil {
			writeStudioJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		writeStudioJSON(w, http.StatusOK, map[string]any{"ok": true, "rolledBack": rolled})

	case "profiler":
		reqs, qs := s.Profiler.Snapshot()
		writeStudioJSON(w, http.StatusOK, map[string]any{"requests": reqs, "queries": qs})

	case "profiler/clear":
		if !s.verifyMutate(w, r) {
			return
		}
		s.Profiler.Clear()
		writeStudioJSON(w, http.StatusOK, map[string]any{"ok": true})

	case "diagnostics":
		if s.RootDir == "" {
			writeStudioJSON(w, http.StatusOK, map[string]any{"errors": []any{}})
			return
		}
		res, err := safeCompileProject(s.RootDir, false)
		if err != nil && res == nil {
			writeStudioJSON(w, http.StatusOK, map[string]any{"errors": []any{map[string]any{"file": s.RootDir, "message": err.Error()}}})
			return
		}
		var errs []*compiler.CompileError
		if res != nil {
			errs = res.Errors
		}
		writeStudioJSON(w, http.StatusOK, map[string]any{"errors": errs})

	case "traces":
		writeStudioJSON(w, http.StatusOK, map[string]any{"spans": trace.RecentSpans()})

	case "traces/clear":
		if !s.verifyMutate(w, r) {
			return
		}
		trace.ClearRecent()
		writeStudioJSON(w, http.StatusOK, map[string]any{"ok": true})

	case "queues":
		pending, _ := queue.Default.Driver().Pending(r.Context())
		failed, _ := queue.Default.Driver().Failed(r.Context())
		wfRuns, _ := workflow.Default.Store.ListRuns(r.Context())
		tasks := schedule.Default.Tasks()
		writeStudioJSON(w, http.StatusOK, map[string]any{
			"stats":     queue.Default.Stats(r.Context()),
			"progress":  queue.Default.AllProgress(),
			"pending":   pending,
			"failed":    failed,
			"schedules": tasks,
			"scheduled": tasks,
			"workflows": wfRuns,
		})

	case "live":
		writeStudioJSON(w, http.StatusOK, live.Default.Stats())

	case "queues/retry":
		if !s.verifyMutate(w, r) {
			return
		}
		var req struct {
			ID string `json:"id"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if err := queue.Default.Driver().RetryFailed(r.Context(), req.ID); err != nil {
			writeStudioJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeStudioJSON(w, http.StatusOK, map[string]any{"ok": true})

	case "runtime":
		var cacheKeys []string
		if mem, ok := cache.Default().(*cache.MemoryStore); ok {
			cacheKeys = mem.Keys()
		}
		writeStudioJSON(w, http.StatusOK, map[string]any{
			"mail":      mail.SentHistory(),
			"cacheKeys": cacheKeys,
			"channels":  broadcast.Default.Stats(),
		})

	default:
		writeStudioJSON(w, http.StatusNotFound, map[string]any{"error": "Unknown Studio API endpoint"})
	}
}

func (s *Studio) activeDB() *db.Connection {
	if s.DB != nil {
		return s.DB
	}
	return defaultDB()
}

func writeStudioJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

const studioHTML = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>Lyn Studio (Go)</title>
<style>
:root{--bg:#0d1117;--panel:#161b22;--border:#30363d;--fg:#e6edf3;--muted:#8b949e;--accent:#58a6ff;--green:#3fb950;--red:#f85149;--amber:#d29922}
*{box-sizing:border-box}
body{margin:0;background:var(--bg);color:var(--fg);font:14px/1.5 ui-sans-serif,system-ui,-apple-system,sans-serif;display:flex;min-height:100vh}
nav{width:230px;background:var(--panel);border-right:1px solid var(--border);padding:18px 12px;flex-shrink:0}
.brand{font-weight:800;font-size:17px;padding:0 10px 16px;border-bottom:1px solid var(--border);margin-bottom:12px;display:flex;align-items:center;gap:8px}
.pill{font-size:10px;background:#1f6feb;color:#fff;padding:2px 6px;border-radius:999px;font-weight:700}
nav button{display:block;width:100%;text-align:left;background:none;border:0;color:var(--muted);padding:9px 12px;border-radius:7px;cursor:pointer;font:inherit;margin-bottom:3px}
nav button:hover{background:#21262d;color:var(--fg)}
nav button.active{background:#1f6feb22;color:var(--accent);font-weight:600}
main{flex:1;padding:26px 32px;max-width:1180px}
h1{margin:0 0 18px;font-size:22px}
.grid{display:grid;grid-template-columns:repeat(auto-fit,minmax(170px,1fr));gap:12px;margin-bottom:20px}
.stat{background:var(--panel);border:1px solid var(--border);border-radius:10px;padding:14px 16px}
.stat .num{font-size:26px;font-weight:700}
.stat .lbl{font-size:12px;color:var(--muted)}
.card{background:var(--panel);border:1px solid var(--border);border-radius:10px;padding:16px 18px;margin-bottom:16px}
.card h2{margin:0 0 12px;font-size:13px;text-transform:uppercase;letter-spacing:.05em;color:var(--muted)}
table{width:100%;border-collapse:collapse;font-size:13px}
th,td{text-align:left;padding:8px 10px;border-bottom:1px solid #21262d}
th{color:var(--muted);font-weight:600}
code,textarea,input,select{font-family:ui-monospace,SFMono-Regular,Menlo,monospace}
.badge{display:inline-block;padding:2px 7px;border-radius:999px;font-size:11px;font-weight:600;background:#21262d;color:var(--fg);margin-right:4px}
.badge.ok{background:#23863633;color:var(--green)}
.badge.err{background:#f8514933;color:var(--red)}
.badge.warn{background:#d2992233;color:var(--amber)}
.btn{background:#238636;color:#fff;border:0;border-radius:7px;padding:7px 14px;font:inherit;font-weight:600;cursor:pointer}
.btn.sec{background:#21262d;color:var(--fg);border:1px solid var(--border)}
textarea,select,input{background:#0d1117;color:var(--fg);border:1px solid var(--border);border-radius:7px;padding:8px 10px;width:100%}
pre{background:#0d1117;border:1px solid var(--border);border-radius:8px;padding:12px;overflow:auto;font-size:12.5px}
.row{display:flex;gap:10px;align-items:center;margin-bottom:10px}
</style>
</head>
<body>
<nav>
  <div class="brand">Lyn Studio <span class="pill">GO</span></div>
  <button data-tab="overview" class="active">Overview</button>
  <button data-tab="routes">Routes &amp; RPC Playground</button>
  <button data-tab="auth">Auth &amp; Middleware</button>
  <button data-tab="db">Database &amp; Migrations</button>
  <button data-tab="queues">Queues &amp; Workflows</button>
  <button data-tab="live">Live Subscriptions</button>
  <button data-tab="traces">Traces (OTel)</button>
  <button data-tab="runtime">Mail, Cache &amp; WS</button>
  <button data-tab="profiler">Request &amp; SQL Profiler</button>
  <button data-tab="diagnostics">Diagnostics (lyn check)</button>
</nav>
<main id="view">Loading Studio...</main>
<script>
const api = (path, opts) => fetch('/_lyn/studio/api/' + path, Object.assign({ headers: { 'X-Lyn-Studio': '1', 'Content-Type': 'application/json' } }, opts)).then(r => r.json());
const esc = s => String(s ?? '').replace(/[&<>"]/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;'}[c]));
let currentTab = 'overview';

document.querySelectorAll('nav button').forEach(btn => {
  btn.onclick = () => {
    document.querySelectorAll('nav button').forEach(b => b.classList.remove('active'));
    btn.classList.add('active');
    currentTab = btn.dataset.tab;
    render();
  };
});

async function render() {
  const el = document.getElementById('view');
  if (currentTab === 'overview') {
    const d = await api('overview');
    const envRows = Object.entries(d.env || {}).map(([k,v]) => '<tr><td><code>'+esc(k)+'</code></td><td><code>'+esc(v)+'</code></td></tr>').join('') || '<tr><td colspan="2" class="muted">No .env keys loaded</td></tr>';
    el.innerHTML = '<h1>Overview</h1><div class="grid">' +
      '<div class="stat"><div class="num">'+d.counts.pages+'</div><div class="lbl">Pages</div></div>' +
      '<div class="stat"><div class="num">'+d.counts.endpoints+'</div><div class="lbl">JSON Endpoints</div></div>' +
      '<div class="stat"><div class="num">'+d.counts.rpcs+'</div><div class="lbl">Server RPCs</div></div>' +
      '<div class="stat"><div class="num">'+d.counts.components+'</div><div class="lbl">Reactive Islands</div></div>' +
      '<div class="stat"><div class="num">'+((d.live&&d.live.subscribers)||0)+'</div><div class="lbl">Live Subscribers</div></div></div>' +
      '<div class="card"><h2>Runtime</h2><table><tr><td>Go Toolchain</td><td><code>'+esc(d.goVersion)+'</code></td></tr><tr><td>Navigation</td><td><span class="badge ok">'+(d.spa?'SPA':'SSR')+'</span></td></tr><tr><td>Hot Reload</td><td><span class="badge '+(d.hot?'ok':'warn')+'">'+(d.hot?'Active':'Off')+'</span></td></tr><tr><td>Live Transport</td><td><code>'+esc((d.live&&d.live.transport)||'memory')+'</code> ('+((d.live&&d.live.published)||0)+' published)</td></tr></table></div>' +
      '<div class="card"><h2>Environment (secrets masked)</h2><table>'+envRows+'</table></div>';
  } else if (currentTab === 'routes') {
    const d = await api('routes');
    const pageRows = (d.pages||[]).map(p => '<tr><td><a style="color:var(--accent)" href="'+esc(p.pattern)+'" target="_blank"><code>'+esc(p.pattern)+'</code></a></td><td><code>'+esc(p.component)+'</code></td><td>'+esc((p.layouts||[]).join(' → '))+'</td></tr>').join('') || '<tr><td colspan="3">None</td></tr>';
    const epRows = (d.endpoints||[]).map(e => '<tr><td><span class="badge ok">'+esc(e.method)+'</span></td><td><code>'+esc(e.pattern)+'</code></td><td><code>'+esc(e.name)+'</code></td></tr>').join('') || '<tr><td colspan="3">None</td></tr>';
    const rpcOpts = (d.rpcs||[]).map(r => '<option value="'+esc(r.name)+'">'+esc(r.name)+'('+(r.params||[]).map(p=>p.name+': '+p.type).join(', ')+')</option>').join('');
    el.innerHTML = '<h1>Routes &amp; RPC Playground</h1>' +
      '<div class="card"><h2>RPC Playground</h2>' +
      (rpcOpts ? '<div class="row"><select id="rpcFn">'+rpcOpts+'</select><button class="btn" id="rpcRun">Run RPC</button></div><textarea id="rpcArgs" rows="3" placeholder=\'["arg1", 2]\'>[]</textarea><pre id="rpcOut" style="margin-top:10px">Click "Run RPC" to call /_lyn/rpc live.</pre>' : '<p>No server RPC functions registered yet.</p>') +
      '</div>' +
      '<div class="card"><h2>Pages</h2><table><tr><th>Pattern</th><th>Component</th><th>Layouts</th></tr>'+pageRows+'</table></div>' +
      '<div class="card"><h2>JSON Endpoints</h2><table><tr><th>Method</th><th>Pattern</th><th>Handler</th></tr>'+epRows+'</table></div>';
    const runBtn = document.getElementById('rpcRun');
    if (runBtn) runBtn.onclick = async () => {
      const fn = document.getElementById('rpcFn').value;
      const out = document.getElementById('rpcOut');
      let args;
      try { args = JSON.parse(document.getElementById('rpcArgs').value || '[]'); } catch (e) { out.textContent = 'Invalid JSON: ' + e.message; return; }
      const t0 = performance.now();
      const res = await fetch('/_lyn/rpc', { method: 'POST', headers: {'Content-Type':'application/json','X-Lyn-Rpc':'1'}, body: JSON.stringify({fn, args}) });
      const text = await res.text();
      out.textContent = 'HTTP ' + res.status + ' (' + (performance.now()-t0).toFixed(1) + ' ms)\n' + text;
    };
  } else if (currentTab === 'auth') {
    const [imp, mw] = await Promise.all([api('impersonation'), api('middlewares')]);
    const userBtns = (imp.users||[]).map(u => '<button class="btn sec" data-imp="'+esc(u.id)+'">Impersonate '+esc(u.email||u.name||u.id)+'</button>').join(' ');
    el.innerHTML = '<h1>Auth &amp; Middleware</h1>' +
      '<div class="card"><h2>Account Impersonation</h2>' +
      (imp.active ? '<p>Active impersonation: <span class="badge warn">'+esc(imp.active.email||imp.active.id)+'</span> <button class="btn sec" id="stopImp">Stop</button></p>' : '<p>Not impersonating.</p>') +
      '<div class="row">' + (userBtns || '<span style="color:var(--muted)">Configure auth.Default.Provider to enable one-click impersonation.</span>') + '</div></div>' +
      '<div class="card"><h2>Registered Named Middlewares</h2><p>' + ((mw.named||[]).map(n=>'<span class="badge">'+esc(n)+'</span>').join(' ') || 'None') + '</p></div>';
    document.querySelectorAll('[data-imp]').forEach(b => b.onclick = async () => { await api('impersonation/start', {method:'POST', body: JSON.stringify({id: b.dataset.imp})}); render(); });
    const stop = document.getElementById('stopImp');
    if (stop) stop.onclick = async () => { await api('impersonation/stop', {method:'POST'}); render(); };
  } else if (currentTab === 'db') {
    const [d, m] = await Promise.all([api('db/tables'), api('migrations')]);
    const tBtns = (d.tables||[]).map(t => '<button class="btn sec" data-tbl="'+esc(t)+'">'+esc(t)+'</button>').join(' ');
    const mRows = (m.migrations||[]).map(x => '<tr><td><code>'+esc(x.name)+'</code></td><td><span class="badge '+(x.applied?'ok':'warn')+'">'+(x.applied?'Applied (batch '+x.batch+')':'Pending')+'</span></td></tr>').join('') || '<tr><td colspan="2">No migrations configured</td></tr>';
    el.innerHTML = '<h1>Database &amp; Migrations</h1>' +
      '<div class="card"><h2>Tables ('+(d.connected ? esc(d.dialect) : 'not connected')+')</h2><div class="row">'+(tBtns||'None')+'</div><pre id="dbOut">Select a table or run a read-only SQL query below.</pre>' +
      '<div class="row" style="margin-top:10px"><input id="sqlIn" placeholder="SELECT * FROM ..."><button class="btn" id="sqlRun">Query</button></div></div>' +
      '<div class="card"><h2>Migrations</h2><table><tr><th>Migration</th><th>Status</th></tr>'+mRows+'</table></div>';
    document.querySelectorAll('[data-tbl]').forEach(b => b.onclick = async () => {
      const r = await api('db/rows?table=' + encodeURIComponent(b.dataset.tbl));
      document.getElementById('dbOut').textContent = JSON.stringify(r.rows, null, 2);
    });
    const sr = document.getElementById('sqlRun');
    if (sr) sr.onclick = async () => {
      const r = await api('db/query', {method:'POST', body: JSON.stringify({sql: document.getElementById('sqlIn').value})});
      document.getElementById('dbOut').textContent = JSON.stringify(r, null, 2);
    };
  } else if (currentTab === 'profiler') {
    const d = await api('profiler');
    const rRows = (d.requests||[]).map(r => '<tr><td>'+esc(r.timestamp)+'</td><td><span class="badge">'+esc(r.method)+'</span></td><td><code>'+esc(r.path)+'</code></td><td><span class="badge '+(r.status<400?'ok':'err')+'">'+r.status+'</span></td><td>'+r.durationMs.toFixed(2)+' ms</td></tr>').join('') || '<tr><td colspan="5">No requests recorded yet</td></tr>';
    const qRows = (d.queries||[]).map(q => '<tr><td><code>'+esc(q.sql)+'</code></td><td>'+q.durationMs.toFixed(2)+' ms</td><td>'+esc(q.error||'')+'</td></tr>').join('') || '<tr><td colspan="3">No SQL queries recorded</td></tr>';
    el.innerHTML = '<h1>Request &amp; SQL Profiler</h1><div class="row"><button class="btn sec" id="profRefresh">Refresh</button><button class="btn sec" id="profClear">Clear</button></div>' +
      '<div class="card"><h2>Recent Requests</h2><table><tr><th>Time</th><th>Method</th><th>Path</th><th>Status</th><th>Duration</th></tr>'+rRows+'</table></div>' +
      '<div class="card"><h2>Recent SQL Queries</h2><table><tr><th>SQL</th><th>Duration</th><th>Error</th></tr>'+qRows+'</table></div>';
    document.getElementById('profRefresh').onclick = render;
    document.getElementById('profClear').onclick = async () => { await api('profiler/clear', {method:'POST'}); render(); };
  } else if (currentTab === 'queues') {
    const d = await api('queues');
    const st = d.stats || {pending:0,delayed:0,failed:0,trackedProgress:0};
    const progRows = (d.progress||[]).map(p => '<tr><td><code>'+esc(p.jobId)+'</code></td><td><span class="badge '+(p.status==='completed'?'ok':p.status==='failed'?'err':'warn')+'">'+esc(p.status)+'</span></td><td>'+esc(p.progress)+'%</td><td>'+esc(p.message||p.error||'')+'</td></tr>').join('') || '<tr><td colspan="4">No tracked job progress</td></tr>';
    const pRows = (d.pending||[]).map(j => '<tr><td><code>'+esc(j.id)+'</code></td><td><code>'+esc(j.name)+'</code></td><td>'+esc(j.queue)+'</td><td>'+j.attempts+'/'+j.maxTries+'</td></tr>').join('') || '<tr><td colspan="4">Queue empty</td></tr>';
    const fRows = (d.failed||[]).map(j => '<tr><td><code>'+esc(j.id)+'</code></td><td><code>'+esc(j.name)+'</code></td><td>'+esc(j.error)+'</td><td><button class="btn sec" data-retry="'+esc(j.id)+'">Retry</button></td></tr>').join('') || '<tr><td colspan="4">No failed jobs</td></tr>';
    const scRows = (d.schedules||d.scheduled||[]).map(t => '<tr><td><code>'+esc(t.Expr)+'</code></td><td><code>'+esc(t.Name)+'</code></td><td>'+esc(t.Description||'')+'</td></tr>').join('') || '<tr><td colspan="3">No scheduled tasks</td></tr>';
    const wRows = (d.workflows||[]).map(w => '<tr><td><code>'+esc(w.id)+'</code></td><td><code>'+esc(w.name)+'</code></td><td><span class="badge '+(w.status==='completed'?'ok':w.status==='failed'?'err':'warn')+'">'+esc(w.status)+'</span></td><td>'+Object.keys(w.journal||{}).length+' step(s)</td></tr>').join('') || '<tr><td colspan="4">No durable workflow runs</td></tr>';
    el.innerHTML = '<h1>Queues, Progress &amp; Scheduler</h1>' +
      '<div class="grid"><div class="stat"><div class="num">'+st.pending+'</div><div class="lbl">Pending</div></div><div class="stat"><div class="num">'+(st.reserved||0)+'</div><div class="lbl">Running</div></div><div class="stat"><div class="num">'+st.delayed+'</div><div class="lbl">Delayed</div></div><div class="stat"><div class="num">'+st.failed+'</div><div class="lbl">Failed</div></div><div class="stat"><div class="num">'+st.trackedProgress+'</div><div class="lbl">Tracked Progress</div></div></div>' +
      '<div class="card"><h2>Queue Progress</h2><table><tr><th>Job ID</th><th>Status</th><th>Progress</th><th>Message</th></tr>'+progRows+'</table></div>' +
      '<div class="card"><h2>Pending Jobs</h2><table><tr><th>ID</th><th>Job</th><th>Queue</th><th>Attempts</th></tr>'+pRows+'</table></div>' +
      '<div class="card"><h2>Failed Jobs</h2><table><tr><th>ID</th><th>Job</th><th>Error</th><th></th></tr>'+fRows+'</table></div>' +
      '<div class="card"><h2>Scheduled Tasks</h2><table><tr><th>Cron</th><th>Name</th><th>Description</th></tr>'+scRows+'</table></div>' +
      '<div class="card"><h2>Durable Workflows</h2><table><tr><th>Run ID</th><th>Workflow</th><th>Status</th><th>Journal</th></tr>'+wRows+'</table></div>';
    document.querySelectorAll('[data-retry]').forEach(b => b.onclick = async () => { await api('queues/retry', {method:'POST', body: JSON.stringify({id: b.dataset.retry})}); render(); });
  } else if (currentTab === 'live') {
    const d = await api('live');
    const chRows = (d.channels||[]).map(c => '<span class="badge">'+esc(c)+'</span>').join(' ') || 'None';
    const tblRows = (d.watchedTables||[]).map(t => '<span class="badge ok">'+esc(t)+'</span>').join(' ') || 'None';
    el.innerHTML = '<h1>Live Subscriptions</h1>' +
      '<div class="grid"><div class="stat"><div class="num">'+(d.subscribers||0)+'</div><div class="lbl">Active Subscribers</div></div><div class="stat"><div class="num">'+(d.published||0)+'</div><div class="lbl">Events Published</div></div><div class="stat"><div class="num">'+(d.cursor||0)+'</div><div class="lbl">Latest Cursor</div></div></div>' +
      '<div class="card"><h2>Transport &amp; Hub</h2><table><tr><td>Transport</td><td><code>'+esc(d.transport||'memory')+'</code></td></tr><tr><td>Retention</td><td>'+esc(d.retentionSeconds||0)+'s</td></tr><tr><td>External Hub</td><td><code>'+esc(d.hubUrl||'(none)')+'</code></td></tr></table></div>' +
      '<div class="card"><h2>Authorized Channels</h2><p>'+chRows+'</p></div>' +
      '<div class="card"><h2>Watched DB Tables</h2><p>'+tblRows+'</p></div>';
  } else if (currentTab === 'traces') {
    const d = await api('traces');
    const sRows = (d.spans||[]).map(s => '<tr><td><code>'+esc(s.traceId.slice(0,12))+'</code></td><td><code>'+esc(s.name)+'</code></td><td><span class="badge">'+esc(s.kind)+'</span></td><td><span class="badge '+(s.status==='error'?'err':'ok')+'">'+esc(s.status)+'</span></td><td>'+s.durationMs.toFixed(2)+' ms</td></tr>').join('') || '<tr><td colspan="5">No OpenTelemetry spans recorded yet</td></tr>';
    el.innerHTML = '<h1>OpenTelemetry Traces</h1><div class="row"><button class="btn sec" id="trRefresh">Refresh</button><button class="btn sec" id="trClear">Clear</button></div>' +
      '<div class="card"><h2>Recent Spans</h2><table><tr><th>Trace</th><th>Span</th><th>Kind</th><th>Status</th><th>Duration</th></tr>'+sRows+'</table></div>';
    document.getElementById('trRefresh').onclick = render;
    document.getElementById('trClear').onclick = async () => { await api('traces/clear', {method:'POST'}); render(); };
  } else if (currentTab === 'runtime') {
    const d = await api('runtime');
    const mRows = (d.mail||[]).map(m => '<tr><td>'+esc((m.to||[]).join(', '))+'</td><td>'+esc(m.subject)+'</td><td>'+esc(m.sentAt)+'</td></tr>').join('') || '<tr><td colspan="3">No sent emails recorded</td></tr>';
    const cRows = Object.entries(d.channels||{}).map(([ch,n]) => '<tr><td><code>'+esc(ch)+'</code></td><td>'+n+' subscriber(s)</td></tr>').join('') || '<tr><td colspan="2">No active WebSocket/SSE channels</td></tr>';
    el.innerHTML = '<h1>Mail, Cache &amp; Broadcasting</h1>' +
      '<div class="card"><h2>Sent Mail Inspector</h2><table><tr><th>To</th><th>Subject</th><th>Sent</th></tr>'+mRows+'</table></div>' +
      '<div class="card"><h2>Cache Keys</h2><p>'+((d.cacheKeys||[]).map(k=>'<span class="badge">'+esc(k)+'</span>').join(' ')||'Empty')+'</p></div>' +
      '<div class="card"><h2>Broadcast Channels (/_lyn/ws)</h2><table><tr><th>Channel</th><th>Subscribers</th></tr>'+cRows+'</table></div>';
  } else if (currentTab === 'diagnostics') {
    const d = await api('diagnostics');
    const errs = d.errors || [];
    el.innerHTML = '<h1>Diagnostics (lyn check)</h1><div class="card">' +
      (errs.length === 0 ? '<p><span class="badge ok">Clean</span> Zero issues across all .lyng files.</p>' :
        '<table><tr><th>Location</th><th>Message</th></tr>' + errs.map(e => '<tr><td><code>'+esc(e.file)+':'+e.line+':'+e.col+'</code></td><td>'+esc(e.message)+' '+esc(e.suggestion||'')+'</td></tr>').join('') + '</table>') +
      '</div>';
  }
}
render();
</script>
</body></html>`
