package dev

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"html"
	"io"
	"net/http"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
	"github.com/lynjsx/lyn-go/src/broadcast"
	"github.com/lynjsx/lyn-go/src/cache"
	"github.com/lynjsx/lyn-go/src/compiler"
	"github.com/lynjsx/lyn-go/src/config"
	"github.com/lynjsx/lyn-go/src/db"
	"github.com/lynjsx/lyn-go/src/live"
	"github.com/lynjsx/lyn-go/src/mail"
	"github.com/lynjsx/lyn-go/src/queue"
	"github.com/lynjsx/lyn-go/src/scaffold"
	"github.com/lynjsx/lyn-go/src/schedule"
	"github.com/lynjsx/lyn-go/src/trace"
	"github.com/lynjsx/lyn-go/src/workflow"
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

// StudioEnabled reports whether NewStudio would enable Studio for app: never in production
// (lyn.IsProduction), LYN_STUDIO=1 forces it on, LYN_STUDIO=0 forces it off, otherwise it
// requires app.Hot or app.Debug.
func StudioEnabled(app *lyn.App) bool {
	if lyn.IsProduction() {
		// Never in production, whatever LYN_STUDIO or the App mode say.
		return false
	}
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
		if app.Admin == nil && !isProductionEnv() {
			_, _ = NewAdmin(rootDir, app, AdminOptions{
				Auth:             s.Auth,
				DB:               s.DB,
				AllowLoopbackDev: lyn.BoolPtr(true),
				StudioURL:        "/_lyn/studio",
			})
		}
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
		page := studioHTML
		if lyn.BasePath() != "" {
			page = strings.NewReplacer(`"/_lyn/admin"`, jsonForInlineScript(lyn.URL("/_lyn/admin")),
				"'/_lyn/", "'"+html.EscapeString(lyn.BasePath())+"/_lyn/").Replace(page)
		}
		_, _ = w.Write([]byte(page))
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

// makeCrud writes the page of `lyn make:crud` from the Database tab's form. It never overwrites a page, and the page
// asks for sign-in unless the form says public.
func (s *Studio) makeCrud(r *http.Request) (map[string]any, error) {
	var req struct {
		Model   string `json:"model"`
		Fields  string `json:"fields"`
		Ability string `json:"ability"`
		Public  bool   `json:"public"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		return nil, errors.New("send the form as JSON")
	}
	if err := scaffold.CheckModel(req.Model); err != nil {
		return nil, err
	}
	opt := scaffold.CrudOptions{Ability: strings.TrimSpace(req.Ability), Public: req.Public}
	var err error
	if opt.Fields, err = scaffold.ParseCrudFields(req.Fields); err != nil {
		return nil, err
	}
	if len(opt.Fields) == 0 {
		conn := s.activeDB()
		if conn == nil {
			return nil, errors.New("no database is connected: name the fields of a new table")
		}
		if opt.Columns, err = conn.Columns(r.Context(), scaffold.TableName(req.Model)); err != nil {
			return nil, err
		}
	}
	res, err := scaffold.Crud(s.RootDir, req.Model, opt)
	if err != nil {
		return nil, err
	}
	short := func(file string) string {
		if root, err := filepath.Abs(s.RootDir); err == nil && file != "" {
			if rel, err := filepath.Rel(root, file); err == nil {
				return filepath.ToSlash(rel)
			}
		}
		return file
	}
	return map[string]any{
		"ok": true, "page": short(res.Page), "migration": short(res.Migration), "route": res.Route, "url": lyn.URL(res.Route),
		"table": res.Table, "leftOut": res.LeftOut,
	}, nil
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
			"env":  config.PartlyMaskedEnv(),
		})

	case "env/reveal":
		// A secret's full value: a POST from Studio's own page only (X-Lyn-Studio and same-origin were checked
		// in ServeHTTP), and only values loaded from .env files, never the rest of the process environment.
		if !s.verifyMutate(w, r) {
			return
		}
		var req struct {
			Key string `json:"key"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req)
		v, ok := "", false
		if req.Key != "" {
			v, ok = config.LoadedEnv(req.Key)
		}
		if !ok {
			writeStudioJSON(w, http.StatusNotFound, map[string]any{"error": "Unknown .env variable"})
			return
		}
		writeStudioJSON(w, http.StatusOK, map[string]any{"key": req.Key, "value": v})

	case "routes":
		writeStudioJSON(w, http.StatusOK, map[string]any{
			"pages":     s.App.Routes.Pages(),
			"endpoints": s.App.Routes.Endpoints(),
			"rpcs":      s.App.Server.All(),
		})

	case "graph":
		// Components, props, what renders what, and the contexts each component reads or writes
		if s.RootDir == "" {
			writeStudioJSON(w, http.StatusOK, &compiler.Graph{Components: []compiler.GraphComponent{}, Contexts: []compiler.GraphContext{}, Problems: []compiler.GraphProblem{}})
			return
		}
		res, err := safeCompileProject(s.RootDir, false)
		if res == nil {
			msg := "the project could not be read"
			if err != nil {
				msg = err.Error()
			}
			writeStudioJSON(w, http.StatusInternalServerError, map[string]any{"error": msg})
			return
		}
		writeStudioJSON(w, http.StatusOK, res.Graph())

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
		stmt, err := checkReadOnlySQL(conn.Dialect, req.SQL)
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

	case "db/crud":
		if !s.verifyMutate(w, r) {
			return
		}
		res, err := s.makeCrud(r)
		if err != nil {
			writeStudioJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeStudioJSON(w, http.StatusOK, res)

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

	case "live/notify":
		if !s.verifyMutate(w, r) {
			return
		}
		var req struct {
			Channel string `json:"channel"`
			Payload any    `json:"payload"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		ch := strings.TrimSpace(req.Channel)
		if ch == "" {
			writeStudioJSON(w, http.StatusBadRequest, map[string]any{"error": "Channel required"})
			return
		}
		cursor, err := live.Default.Publish(r.Context(), ch, req.Payload)
		if err != nil {
			writeStudioJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeStudioJSON(w, http.StatusOK, map[string]any{"ok": true, "channel": ch, "cursor": cursor})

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

// studioGraphJS is the component graph view, one file shared by every Lyn port (keep it identical to theirs).
//
//go:embed studio-graph.js
var studioGraphJS string

// studioHTML is the Studio page with the graph view in it.
var studioHTML = strings.Replace(studioPage, "</body>", "<script>\n"+studioGraphJS+"</script>\n</body>", 1)

const studioPage = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Lyn Studio — Developer Management UI</title>
<script>(function(){try{var t=localStorage.getItem('lyn_studio_theme')||(matchMedia('(prefers-color-scheme:light)').matches?'light':'dark');document.documentElement.dataset.theme=t;}catch(e){}})();</script>
<style>
  :root{--bg:#262626;--panel:#303030;--panel2:#3a3a3a;--code-bg:#1c1c1c;--border:#444444;--border-hover:#5c6385;--th-bg:rgba(255,255,255,.04);--text:#e6e6e6;--muted:#a6a6a6;--group:#8c8c8c;--accent:#8892bf;--accent2:#4f5b93;--accent-text:#c8cff0;--accent-soft:rgba(136,146,191,.2);--accent-border:rgba(136,146,191,.45);--btn-text:#ffffff;--link:#99a7e0;--ok:#34d399;--ok-text:#6ee7b7;--warn:#f59e0b;--warn-text:#fcd34d;--err:#f43f5e;--err-text:#fda4af;--info-text:#93c5fd;--teal-text:#c8cff0;--h1-border:#4f5b93;--tb-bg:#4f5b93;--tb-border:#353d66;--tb-active:#353d66;--tb-text:#eef0fa;--tb-pill-bg:rgba(0,0,0,.22);--tb-pill-border:rgba(255,255,255,.22);--side-bg:#222222;--side-border:#383838;--side-text:#cccccc;--side-muted:#8f8f8f;--side-hover:#2e2e2e;--side-active:#3d4775;--side-active-text:#ffffff;--topbar-h:52px;color-scheme:dark}
  :root[data-theme="light"]{--bg:#f2f2f2;--panel:#ffffff;--panel2:#e6e8f2;--code-bg:#f7f7f7;--border:#cccccc;--border-hover:#8892bf;--th-bg:#eceef6;--text:#333333;--muted:#666666;--group:#999999;--accent:#4f5b93;--accent2:#8892bf;--accent-text:#364070;--accent-soft:rgba(79,91,147,.12);--accent-border:rgba(79,91,147,.35);--btn-text:#ffffff;--link:#336699;--ok:#059669;--ok-text:#047857;--warn:#d97706;--warn-text:#b45309;--err:#cc2244;--err-text:#b91c1c;--info-text:#336699;--teal-text:#4f5b93;--h1-border:#c4c9df;--tb-bg:#8892bf;--tb-border:#4f5b93;--tb-active:#4f5b93;--tb-text:#ffffff;--tb-pill-bg:rgba(53,61,102,.32);--tb-pill-border:rgba(255,255,255,.28);--side-bg:#333333;--side-border:#444444;--side-text:#d4d4d4;--side-muted:#999999;--side-hover:#404040;--side-active:#4f5b93;--side-active-text:#ffffff;color-scheme:light}
  *{box-sizing:border-box}
  body{margin:0;background:var(--bg);color:var(--text);font:14px/1.55 "Fira Sans",ui-sans-serif,system-ui,-apple-system,sans-serif;min-height:100vh;display:flex;flex-direction:column;overflow-x:hidden}
  .topbar{position:sticky;top:0;z-index:30;height:var(--topbar-h);background:var(--tb-bg);border-bottom:4px solid var(--tb-border);display:flex;align-items:stretch;justify-content:space-between;gap:8px;padding:0 14px;color:var(--tb-text);box-shadow:0 2px 6px rgba(0,0,0,.18)}
  .tb-left,.tb-center,.tb-right{display:flex;align-items:center;gap:6px;min-width:0}
  .tb-center{align-items:stretch;gap:0;overflow-x:auto;scrollbar-width:none}
  .tb-center::-webkit-scrollbar{display:none}
  .tb-right{flex-shrink:0}
  .tb-brand{display:flex;align-items:center;gap:7px;font-weight:700;font-size:15px;white-space:nowrap;padding-right:6px;color:#ffffff;letter-spacing:-.01em}
  .php-mark{display:inline-flex;align-items:center;justify-content:center;padding:2px 12px 4px;border-radius:999px;background:#4f5b93;border:2px solid rgba(255,255,255,.8);color:#ffffff;font:italic 800 20px/1.05 ui-sans-serif,system-ui,sans-serif;letter-spacing:-.02em;text-shadow:0 1px 2px rgba(0,0,0,.35)}
  .icon-btn{background:var(--tb-pill-bg);border:1px solid var(--tb-pill-border);color:#ffffff;width:28px;height:28px;padding:0;line-height:1;border-radius:3px;cursor:pointer;display:inline-flex;align-items:center;justify-content:center;font-size:13px;flex-shrink:0}
  .icon-btn:hover{background:rgba(0,0,0,.34)}
  .top-nav{background:none;border:none;color:var(--tb-text);padding:0 11px;border-radius:0;cursor:pointer;font:500 13px/1 "Fira Sans",ui-sans-serif,system-ui;white-space:nowrap;display:inline-flex;align-items:center;opacity:.92;transition:background .12s,opacity .12s}
  .top-nav:hover{background:rgba(0,0,0,.14);opacity:1;color:#ffffff}
  .top-nav.active{background:var(--tb-active);color:#ffffff;opacity:1;box-shadow:inset 0 3px 5px rgba(0,0,0,.22)}
  .pill{display:inline-flex;align-items:center;gap:5px;padding:4px 9px;border-radius:3px;font-size:12px;line-height:1;background:var(--panel2);border:1px solid var(--border);color:var(--text);white-space:nowrap;cursor:pointer;text-decoration:none}
  .pill:hover{border-color:var(--border-hover)}
  .topbar .pill{height:28px;padding:0 9px;line-height:1;background:var(--tb-pill-bg);border-color:var(--tb-pill-border);color:#ffffff;font-family:inherit}
  .topbar .pill:hover{background:rgba(0,0,0,.34);border-color:rgba(255,255,255,.45)}
  .topbar #tb-user{max-width:145px;overflow:hidden;text-overflow:ellipsis;display:inline-block;line-height:26px}
  .pill.imp{background:#883b5d;border-color:rgba(255,255,255,.35);color:#ffffff}
  .shell{display:flex;flex:1;min-height:calc(100vh - var(--topbar-h));min-width:0}
  aside.sidebar{width:228px;background:var(--side-bg);color:var(--side-text);border-right:1px solid var(--side-border);padding:14px 10px;display:flex;flex-direction:column;gap:3px;flex-shrink:0;position:sticky;top:var(--topbar-h);height:calc(100vh - var(--topbar-h));overflow-y:auto;transition:width .15s ease,padding .15s ease}
  body.sidebar-collapsed aside.sidebar{width:0;padding:0;border-right:none;overflow:hidden}
  .side-group{font-size:11px;font-weight:700;letter-spacing:.06em;text-transform:uppercase;color:var(--side-muted);padding:12px 10px 4px;border-bottom:1px dotted rgba(255,255,255,.12);margin-bottom:4px}
  .side-group:first-child{padding-top:2px}
  .nav{background:none;border:none;color:var(--side-text);text-align:left;padding:7px 10px;border-radius:3px;cursor:pointer;font:500 13px/1.3 "Fira Sans",ui-sans-serif,system-ui;display:flex;justify-content:space-between;align-items:center;gap:8px;width:100%}
  .nav:hover{background:var(--side-hover);color:#ffffff}
  .nav.active{background:var(--side-active);color:var(--side-active-text)}
  .nav-count{font:600 11px/1 ui-monospace,monospace;padding:2px 6px;border-radius:3px;background:rgba(255,255,255,.1);color:var(--side-text)}
  .nav.active .nav-count{background:rgba(255,255,255,.22);color:#ffffff}
  .side-foot{margin-top:auto;padding-top:12px;border-top:1px solid var(--side-border);display:flex;flex-direction:column;gap:6px}
  main{flex:1;padding:20px 24px;overflow-x:hidden;min-width:0;max-width:100%}
  h1{margin:0 0 18px;padding-bottom:8px;border-bottom:1px solid var(--h1-border);font-size:20px;font-weight:600;display:flex;align-items:center;justify-content:space-between;gap:12px;flex-wrap:wrap}
  .grid{display:grid;grid-template-columns:repeat(auto-fit,minmax(175px,1fr));gap:14px;margin-bottom:20px}
  .stat{background:var(--panel);border:1px solid var(--border);border-top:3px solid var(--accent);border-radius:3px;padding:14px 16px}
  .stat .label{font-size:11px;color:var(--muted);text-transform:uppercase;letter-spacing:.05em}
  .stat .val{font-size:24px;font-weight:700;margin-top:4px}
  .card{background:var(--panel);border:1px solid var(--border);border-radius:3px;margin-bottom:18px;overflow-x:auto}
  .card-head{display:flex;justify-content:space-between;align-items:center;padding:10px 16px;border-bottom:1px solid var(--border);background:var(--th-bg);font-weight:600;font-size:12px;color:var(--muted);text-transform:uppercase;letter-spacing:.05em;gap:10px;flex-wrap:wrap}
  table{width:100%;border-collapse:collapse;font-size:13px}
  th,td{padding:9px 14px;border-bottom:1px solid var(--border);text-align:left;vertical-align:top}
  th{color:var(--muted);font-weight:600;font-size:12px;background:var(--th-bg)}
  tr:last-child td{border-bottom:none}
  code,pre{font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-size:12px}
  pre{margin:0;padding:14px;background:var(--code-bg);overflow:auto;max-height:340px;border-radius:3px;border:1px solid var(--border)}
  .badge{display:inline-block;padding:2px 7px;border-radius:3px;font-size:11px;font-weight:600;font-family:ui-monospace,monospace}
  .b-get{background:rgba(16,185,129,.15);color:var(--ok-text)}
  .b-post{background:rgba(59,130,246,.16);color:var(--info-text)}
  .b-err{background:rgba(244,63,94,.18);color:var(--err-text)}
  .b-warn{background:rgba(245,158,11,.18);color:var(--warn-text)}
  .b-attr{background:var(--accent-soft);color:var(--teal-text);margin-right:4px}
  .btn{background:var(--accent);color:var(--btn-text);border:none;padding:7px 13px;border-radius:3px;font:600 12px/1 "Fira Sans",ui-sans-serif,system-ui;cursor:pointer}
  .btn:hover{filter:brightness(1.08)}
  .btn.sec{background:var(--panel2);border:1px solid var(--border);color:var(--text)}
  .btn.danger{background:var(--err);color:#fff}
  .btn.sm{padding:4px 9px;font-size:11px}
  .env-val{word-break:break-all} .env-actions{white-space:nowrap;text-align:right;width:1%}
  .row{display:flex;gap:10px;align-items:center;flex-wrap:wrap}
  input,textarea,select{background:var(--code-bg);border:1px solid var(--border);color:var(--text);border-radius:3px;padding:7px 10px;font:13px ui-monospace,monospace}
  textarea{width:100%;min-height:84px;resize:vertical}
  .pad{padding:16px}
  .muted{color:var(--muted)}
  a{color:var(--link);text-decoration:none}
  a:hover{text-decoration:underline}
  @media (max-width: 960px){.tb-center{display:none}}
</style>
</head>
<body>
<header class="topbar">
  <div class="tb-left">
    <button class="icon-btn" id="toggle-sidebar" title="Toggle sidebar" aria-label="Toggle sidebar">☰</button>
    <div class="tb-brand"><span class="php-mark">lyn</span> Studio</div>
  </div>
  <nav class="tb-center" aria-label="Primary sections">
    <button class="top-nav active" data-tab="overview">Overview</button>
    <button class="top-nav" data-tab="routes">Routes &amp; RPC</button>
    <button class="top-nav" data-tab="graph">Components</button>
    <button class="top-nav" data-tab="auth">Auth &amp; Middleware</button>
    <button class="top-nav" data-tab="db">Database</button>
    <button class="top-nav" data-tab="live">Live Hub</button>
    <button class="top-nav" data-tab="queues">Jobs &amp; Queue</button>
    <button class="top-nav" data-tab="profiler">Profiler</button>
    <button class="top-nav" data-tab="diagnostics">Diagnostics</button>
  </nav>
  <div class="tb-right">
    <button class="pill" id="tb-go" onclick="switchTab('overview','summary')" title="Go runtime">Go</button>
    <button class="pill" id="tb-user" onclick="switchTab('auth','impersonation')" title="Account Impersonation">Guest</button>
    <button class="pill" id="tb-db" onclick="switchTab('db','tables')" title="Database status">DB: —</button>
    <button class="pill" id="tb-live" onclick="switchTab('live','subscriptions')" title="Live Hub">Live: —</button>
    <button class="icon-btn" id="toggle-theme" title="Switch theme" aria-label="Switch theme">☀</button>
    <button class="icon-btn" onclick="loadTab(activeTab, activeSub)" title="Refresh active view" aria-label="Refresh">↻</button>
    <a class="pill" href="/_lyn/admin">Admin ↗</a>
    <a class="pill" href="/">App ↗</a>
  </div>
</header>
<div class="shell">
  <aside class="sidebar" id="sidebar" aria-label="Section menu"></aside>
  <main id="studio-main"></main>
</div>
<script>
const API = '/_lyn/studio/api/';
const RPC_URL = '/_lyn/rpc';
const esc = s => String(s ?? '').replace(/[&<>"']/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
async function api(path, opts = {}) {
  const res = await fetch(API + path, Object.assign({}, opts, {
    headers: Object.assign({ 'X-Lyn-Studio': '1' }, opts.body ? { 'Content-Type': 'application/json' } : {}, opts.headers || {})
  }));
  return res.json();
}

let activeTab = 'overview';
let activeSub = null;
const cache = {};

function switchTab(tab, sub = null) {
  activeTab = tab;
  activeSub = sub;
  document.querySelectorAll('.top-nav').forEach(b => b.classList.toggle('active', b.dataset.tab === tab));
  loadTab(tab, sub);
}
window.switchTab = switchTab;

document.querySelectorAll('.top-nav').forEach(btn => {
  btn.onclick = () => switchTab(btn.dataset.tab, null);
});
document.getElementById('toggle-sidebar').onclick = () => {
  document.body.classList.toggle('sidebar-collapsed');
};

function syncThemeBtn() {
  const isLight = document.documentElement.dataset.theme === 'light';
  const btn = document.getElementById('toggle-theme');
  if (!btn) return;
  btn.textContent = isLight ? '☾' : '☀';
  btn.title = isLight ? 'Switch to dark theme' : 'Switch to light theme';
  btn.setAttribute('aria-label', btn.title);
}
document.getElementById('toggle-theme').onclick = () => {
  const next = document.documentElement.dataset.theme === 'light' ? 'dark' : 'light';
  document.documentElement.dataset.theme = next;
  try { localStorage.setItem('lyn_studio_theme', next); } catch (e) {}
  syncThemeBtn();
};
syncThemeBtn();

const setSidebar = html => { document.getElementById('sidebar').innerHTML = html; };
const setMain = html => { document.getElementById('studio-main').innerHTML = html; };

function guardBadges(item) {
  let out = '';
  if (item.auth && item.auth.required) {
    out += '<span class="badge b-warn">auth' + (item.auth.ability ? ': ' + esc(item.auth.ability) : '') + '</span> ';
  }
  if (item.rateLimit && item.rateLimit.max) {
    out += '<span class="badge b-attr">' + item.rateLimit.max + '/' + item.rateLimit.decaySeconds + 's</span>';
  }
  (item.middleware || []).forEach(m => {
    out += '<span class="badge b-attr">' + esc(m) + '</span>';
  });
  return out || '<span class="muted">public</span>';
}

async function refreshChrome() {
  try {
    const [ov, imp, dbt] = await Promise.all([api('overview'), api('impersonation'), api('db/tables')]);
    document.getElementById('tb-go').textContent = (ov.goVersion || 'Go') + ' · lyn-go';
    const liveInfo = ov.live || {};
    document.getElementById('tb-live').textContent = 'Live: ' + (liveInfo.subscribers || 0) + ' sub · #' + (liveInfo.cursor || 0);
    document.getElementById('tb-db').textContent = dbt.connected ? ((dbt.dialect || 'db') + ' · ' + (dbt.tables || []).length + ' tables') : 'DB: none';
    const userEl = document.getElementById('tb-user');
    const u = imp.active;
    if (u) {
      userEl.classList.add('imp');
      userEl.textContent = 'Impersonating: ' + (u.name || u.email || u.id);
    } else {
      userEl.classList.remove('imp');
      userEl.textContent = 'Guest';
    }
  } catch (e) {}
}

async function loadTab(tab, sub = null) {
  refreshChrome();
  if (tab === 'overview') return renderOverview(sub || 'summary');
  if (tab === 'routes') return renderRoutes(sub || 'pages');
  if (tab === 'graph') return renderGraph();
  if (tab === 'auth') return renderAuth(sub || 'impersonation');
  if (tab === 'db') return renderDb(sub || 'tables');
  if (tab === 'live') return renderLive(sub || 'subscriptions');
  if (tab === 'queues') return renderQueues(sub || 'overview');
  if (tab === 'profiler') return renderProfiler(sub || 'all');
  if (tab === 'diagnostics') return renderDiagnostics();
}

// --- .env values: a secret arrives with its middle hidden; its full value is fetched only for Unmask or Copy ---
let envShown = [];
function envRowsFrom(env) {
  envShown = Array.isArray(env)
    ? env.map(e => ({ key: e.key, value: e.value, masked: !!e.masked, full: e.masked ? null : e.value, open: false }))
    : Object.entries(env || {}).map(([key, value]) => ({ key, value, masked: false, full: value, open: false }));
  return envShown;
}
async function envFull(e) {
  if (e.full !== null) return e.full;
  const res = await api('env/reveal', { method: 'POST', body: JSON.stringify({ key: e.key }) });
  if (typeof res.value !== 'string') throw new Error(res.error || 'Could not read the value');
  e.full = res.value;
  return e.full;
}
window.toggleEnv = async (i) => {
  const e = envShown[i];
  const val = document.getElementById('env-val-' + i);
  const eye = document.getElementById('env-eye-' + i);
  if (!e || !val || !eye) return;
  try {
    e.open = !e.open;
    val.textContent = e.open ? await envFull(e) : e.value;
    eye.textContent = e.open ? 'Mask' : 'Unmask';
  } catch (err) {
    e.open = false;
    eye.textContent = 'Unmask';
    val.textContent = e.value + ' (' + err.message + ')';
  }
};
function copyText(text) {
  if (navigator.clipboard && window.isSecureContext) return navigator.clipboard.writeText(text);
  const area = document.createElement('textarea');
  area.value = text;
  area.setAttribute('readonly', '');
  area.style.position = 'fixed';
  area.style.opacity = '0';
  document.body.appendChild(area);
  area.select();
  let ok = false;
  try { ok = document.execCommand('copy'); } catch (err) { ok = false; }
  area.remove();
  return ok ? Promise.resolve() : Promise.reject(new Error('Copy is blocked by the browser'));
}
window.copyEnv = async (i) => {
  const e = envShown[i];
  const btn = document.getElementById('env-copy-' + i);
  if (!e || !btn) return;
  try {
    await copyText(await envFull(e));
    btn.textContent = 'Copied';
  } catch (err) {
    btn.textContent = 'Copy failed';
    btn.title = err.message;
  }
  setTimeout(() => { btn.textContent = 'Copy'; }, 1500);
};

// --- COMPONENT GRAPH (the same view in every Lyn port: studio-graph.js) ---
async function renderGraph() {
  setSidebar('<div class="side-group">Components</div><div class="pad muted" style="padding:8px 10px;font-size:12px">Props, what renders what, and who reads or writes each context. Click a box to see its details; scroll to zoom, drag to move.</div>');
  setMain('<h1>Component graph <button class="btn sec" onclick="renderGraph()">Refresh</button></h1><div id="lyn-graph"><p class="muted">Reading the project…</p></div>');
  let data;
  try { data = await api('graph'); } catch (e) { data = { error: String(e) }; }
  const box = document.getElementById('lyn-graph');
  if (!box) return;
  if (data.error) { box.innerHTML = '<div class="card pad"><span class="badge b-err">Error</span> ' + esc(data.error) + '</div>'; return; }
  LynGraph.mount(box, data);
}
window.renderGraph = renderGraph;

// --- 1. OVERVIEW ---
async function renderOverview(sub) {
  activeSub = sub;
  const [d, rt] = await Promise.all([api('overview'), api('runtime')]);
  const envList = envRowsFrom(d.env);
  const counts = d.counts || { pages: 0, endpoints: 0, rpcs: 0, components: 0 };
  const liveInfo = d.live || {};
  const mailList = rt.mail || [];
  const cacheKeys = rt.cacheKeys || [];

  setSidebar(
    '<div class="side-group">Overview</div>' +
    '<button class="nav ' + (sub === 'summary' ? 'active' : '') + '" onclick="renderOverview(\'summary\')"><span>Health &amp; Summary</span></button>' +
    '<button class="nav ' + (sub === 'env' ? 'active' : '') + '" onclick="renderOverview(\'env\')"><span>Environment (.env)</span><span class="nav-count">' + envList.length + '</span></button>' +
    '<button class="nav ' + (sub === 'runtime' ? 'active' : '') + '" onclick="renderOverview(\'runtime\')"><span>Mail &amp; Cache</span><span class="nav-count">' + (mailList.length + cacheKeys.length) + '</span></button>' +
    '<div class="side-group">Quick Jump</div>' +
    '<button class="nav" onclick="switchTab(\'routes\',\'pages\')"><span>Pages</span><span class="nav-count">' + counts.pages + '</span></button>' +
    '<button class="nav" onclick="switchTab(\'routes\',\'endpoints\')"><span>JSON Endpoints</span><span class="nav-count">' + counts.endpoints + '</span></button>' +
    '<button class="nav" onclick="switchTab(\'routes\',\'rpc\')"><span>RPC Playground</span><span class="nav-count">' + counts.rpcs + '</span></button>' +
    '<button class="nav" onclick="switchTab(\'live\',\'subscriptions\')"><span>Live Hub</span><span class="nav-count">' + (liveInfo.subscribers || 0) + '</span></button>' +
    '<button class="nav" onclick="switchTab(\'profiler\',\'traces\')"><span>OTel Traces</span></button>'
  );

  if (sub === 'env') {
    const envRows = envList.map((e, i) => '<tr><td><code>' + esc(e.key) + '</code></td>' +
        '<td><code id="env-val-' + i + '" class="env-val">' + esc(e.value) + '</code></td>' +
        '<td class="env-actions">' +
          (e.masked ? '<button class="btn sec sm" id="env-eye-' + i + '" onclick="toggleEnv(' + i + ')">Unmask</button> ' : '') +
          '<button class="btn sec sm" id="env-copy-' + i + '" onclick="copyEnv(' + i + ')">Copy</button>' +
        '</td></tr>').join('') ||
      '<tr><td colspan="3" class="muted">No .env variables loaded.</td></tr>';
    setMain(
      '<h1>Environment Variables (the middle of secrets is hidden) <button class="btn sec" onclick="renderOverview(\'env\')">Refresh</button></h1>' +
      '<div class="card"><div class="card-head"><span>Runtime ENV</span><span>' + envList.length + ' entries</span></div>' +
      '<table><thead><tr><th>Key</th><th>Value</th><th></th></tr></thead><tbody>' + envRows + '</tbody></table></div>'
    );
    return;
  }

  if (sub === 'runtime') {
    const mRows = mailList.map(m => '<tr><td>' + esc((m.to || []).join(', ')) + '</td><td>' + esc(m.subject) + '</td><td><code>' + esc(m.sentAt) + '</code></td></tr>').join('') ||
      '<tr><td colspan="3" class="muted">No sent emails recorded.</td></tr>';
    const cBadges = cacheKeys.map(k => '<span class="badge b-attr">' + esc(k) + '</span>').join(' ') || '<span class="muted">Cache empty.</span>';
    setMain(
      '<h1>Mail &amp; Cache Inspector <button class="btn sec" onclick="renderOverview(\'runtime\')">Refresh</button></h1>' +
      '<div class="card"><div class="card-head"><span>Sent Mail Inspector</span><span>' + mailList.length + '</span></div>' +
      '<table><thead><tr><th>To</th><th>Subject</th><th>Sent</th></tr></thead><tbody>' + mRows + '</tbody></table></div>' +
      '<div class="card"><div class="card-head"><span>Cache Keys</span><span>' + cacheKeys.length + '</span></div><div class="pad">' + cBadges + '</div></div>'
    );
    return;
  }

  setMain(
    '<h1>Project Overview <span class="badge b-attr">lyn-go</span></h1>' +
    '<div class="grid">' +
      '<div class="stat"><div class="label">Go Toolchain</div><div class="val">' + esc(d.goVersion) + '</div></div>' +
      '<div class="stat"><div class="label">Pages / Endpoints</div><div class="val">' + counts.pages + ' / ' + counts.endpoints + '</div></div>' +
      '<div class="stat"><div class="label">Server Functions (RPC)</div><div class="val">' + counts.rpcs + '</div></div>' +
      '<div class="stat"><div class="label">Reactive Islands</div><div class="val">' + counts.components + '</div></div>' +
      '<div class="stat"><div class="label">Live Subscribers</div><div class="val">' + (liveInfo.subscribers || 0) + '</div></div>' +
      '<div class="stat"><div class="label">Live Events Published</div><div class="val">' + (liveInfo.published || 0) + '</div></div>' +
    '</div>' +
    '<div class="card">' +
      '<div class="card-head"><span>Runtime Configuration</span><span class="badge ' + (d.hot ? 'b-get' : 'b-warn') + '">Hot Reload: ' + (d.hot ? 'ON' : 'OFF') + '</span></div>' +
      '<table><tbody>' +
        '<tr><th style="width:200px">Project Root</th><td><code>' + esc(d.rootDir || '.') + '</code></td></tr>' +
        '<tr><th>Navigation Mode</th><td><span class="badge b-post">' + (d.spa ? 'SPA' : 'SSR') + '</span></td></tr>' +
        '<tr><th>Server RPC Endpoint</th><td><code>POST /_lyn/rpc</code></td></tr>' +
        '<tr><th>Live Transport</th><td><code>' + esc(liveInfo.transport || 'memory') + '</code> (' + (liveInfo.published || 0) + ' published, cursor #' + (liveInfo.cursor || 0) + ')</td></tr>' +
      '</tbody></table>' +
    '</div>'
  );
}
window.renderOverview = renderOverview;

// --- 2. ROUTES & RPC ---
async function renderRoutes(sub) {
  activeSub = sub;
  const d = await api('routes');
  const pages = d.pages || [];
  const endpoints = d.endpoints || [];
  const rpcs = d.rpcs || [];

  setSidebar(
    '<div class="side-group">Routes &amp; RPC</div>' +
    '<button class="nav ' + (sub === 'pages' ? 'active' : '') + '" onclick="renderRoutes(\'pages\')"><span>Pages</span><span class="nav-count">' + pages.length + '</span></button>' +
    '<button class="nav ' + (sub === 'endpoints' ? 'active' : '') + '" onclick="renderRoutes(\'endpoints\')"><span>JSON Endpoints</span><span class="nav-count">' + endpoints.length + '</span></button>' +
    '<button class="nav ' + (sub === 'rpc' ? 'active' : '') + '" onclick="renderRoutes(\'rpc\')"><span>RPC Playground</span><span class="nav-count">' + rpcs.length + '</span></button>'
  );

  if (sub === 'rpc') {
    const prefill = cache.rpcTarget || (rpcs[0] ? rpcs[0].name : '');
    const opts = rpcs.map(r => '<option value="' + esc(r.name) + '"' + (r.name === prefill ? ' selected' : '') + '>' + esc(r.name) + '(' + esc((r.params || []).map(p => p.name + ' ' + p.type).join(', ')) + ')</option>').join('');
    const rpcRows = rpcs.map(r => '<tr>' +
      '<td><code>' + esc(r.name) + '()</code></td>' +
      '<td><code>' + esc((r.params || []).map(p => p.name + ': ' + p.type).join(', ') || '—') + '</code></td>' +
      '<td>' + guardBadges(r) + '</td>' +
      '<td><code>' + esc(r.sourceFile || '—') + '</code></td>' +
      '<td style="text-align:right"><button class="btn sec" data-fn="' + esc(r.name) + '" onclick="fillRpc(this.dataset.fn)">Select</button></td>' +
    '</tr>').join('') || '<tr><td colspan="5" class="muted">No server functions registered yet.</td></tr>';

    setMain(
      '<h1>RPC Playground</h1>' +
      '<div class="card">' +
        '<div class="card-head"><span>Invoke Go Server Function</span><code>POST ' + esc(RPC_URL) + '</code></div>' +
        '<div class="pad">' +
          '<div class="row" style="margin-bottom:10px">' +
            '<select id="rpc-fn" style="flex:1;min-width:240px">' + (opts || '<option value="">No RPCs registered</option>') + '</select>' +
            '<button class="btn" id="rpc-run">Run RPC</button>' +
          '</div>' +
          '<label class="muted" style="display:block;margin-bottom:4px;font-size:12px">Arguments (JSON array)</label>' +
          '<textarea id="rpc-args">[]</textarea>' +
          '<pre id="rpc-out" style="margin-top:12px">Select a server function and click Run RPC.</pre>' +
        '</div>' +
      '</div>' +
      '<div class="card">' +
        '<div class="card-head"><span>Registered Server Functions</span><span>' + rpcs.length + '</span></div>' +
        '<table><thead><tr><th>Function</th><th>Parameters</th><th>Guards</th><th>Source</th><th></th></tr></thead><tbody>' + rpcRows + '</tbody></table>' +
      '</div>'
    );
    document.getElementById('rpc-run').onclick = async () => {
      const fn = document.getElementById('rpc-fn').value;
      const out = document.getElementById('rpc-out');
      if (!fn) return;
      let args;
      try { args = JSON.parse(document.getElementById('rpc-args').value || '[]'); }
      catch (err) { out.textContent = 'Invalid JSON args: ' + err.message; return; }
      const t0 = performance.now();
      const res = await fetch(RPC_URL, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json', 'X-Lyn-Rpc': '1' },
        body: JSON.stringify({ fn, args })
      });
      const ms = (performance.now() - t0).toFixed(1);
      const text = await res.text();
      try { out.textContent = 'HTTP ' + res.status + ' (' + ms + ' ms)\n' + JSON.stringify(JSON.parse(text), null, 2); }
      catch (e) { out.textContent = 'HTTP ' + res.status + ' (' + ms + ' ms)\n' + text; }
    };
    return;
  }

  if (sub === 'endpoints') {
    const epRows = endpoints.map(e => '<tr>' +
      '<td><span class="badge ' + (e.method === 'GET' ? 'b-get' : 'b-post') + '">' + esc(e.method) + '</span></td>' +
      '<td><code>' + esc(e.pattern) + '</code></td>' +
      '<td><code>' + esc(e.name) + '()</code></td>' +
      '<td>' + guardBadges(e) + '</td>' +
      '<td><code>' + esc(e.sourceFile || '—') + '</code></td>' +
    '</tr>').join('') || '<tr><td colspan="5" class="muted">No JSON endpoints registered.</td></tr>';
    setMain(
      '<h1>JSON &amp; Multipart Endpoints <button class="btn sec" onclick="renderRoutes(\'endpoints\')">Refresh</button></h1>' +
      '<div class="card"><div class="card-head"><span>Registered Endpoints</span><span>' + endpoints.length + '</span></div>' +
      '<table><thead><tr><th>Method</th><th>Path</th><th>Handler</th><th>Guards</th><th>Source</th></tr></thead><tbody>' + epRows + '</tbody></table></div>'
    );
    return;
  }

  const pageRows = pages.map(p => '<tr>' +
    '<td><a href="' + esc(p.pattern) + '"><code>GET ' + esc(p.pattern) + '</code></a></td>' +
    '<td><code>&lt;' + esc(p.component) + ' /&gt;</code></td>' +
    '<td>' + esc((p.layouts || []).join(' → ') || '—') + '</td>' +
    '<td>' + guardBadges(p) + '</td>' +
    '<td><code>' + esc(p.sourceFile || '—') + '</code></td>' +
  '</tr>').join('') || '<tr><td colspan="5" class="muted">No pages discovered.</td></tr>';
  setMain(
    '<h1>.lyng Pages <button class="btn sec" onclick="renderRoutes(\'pages\')">Refresh</button></h1>' +
    '<div class="card"><div class="card-head"><span>File-Based &amp; Route Pages</span><span>' + pages.length + '</span></div>' +
    '<table><thead><tr><th>Path</th><th>Component</th><th>Layouts</th><th>Guards</th><th>Source</th></tr></thead><tbody>' + pageRows + '</tbody></table></div>'
  );
}
window.renderRoutes = renderRoutes;
window.fillRpc = fn => { cache.rpcTarget = fn; renderRoutes('rpc'); };

// --- 3. AUTH & MIDDLEWARE ---
let mwFilter = 'all';
let mwDataCache = null;

async function renderAuth(sub) {
  activeSub = sub;
  const [imp, mw] = await Promise.all([api('impersonation'), api('middlewares')]);
  const matrix = [];
  (mw.pages || []).forEach(p => matrix.push({ kind: 'page', method: 'GET', target: p.pattern, symbol: p.component, item: p, protected: !!(p.auth && p.auth.required) }));
  (mw.endpoints || []).forEach(e => matrix.push({ kind: 'endpoint', method: e.method, target: e.pattern, symbol: e.name, item: e, protected: !!(e.auth && e.auth.required) }));
  (mw.rpcs || []).forEach(r => matrix.push({ kind: 'rpc', method: 'RPC', target: r.name + '()', symbol: r.sourceFile || r.name, item: r, protected: !!(r.auth && r.auth.required) }));
  mwDataCache = matrix;

  const users = imp.users || [];
  const named = mw.named || [];

  setSidebar(
    '<div class="side-group">Auth &amp; Identity</div>' +
    '<button class="nav ' + (sub === 'impersonation' ? 'active' : '') + '" onclick="renderAuth(\'impersonation\')"><span>Account Impersonation</span><span class="nav-count">' + users.length + '</span></button>' +
    '<div class="side-group">Middleware</div>' +
    '<button class="nav ' + (sub === 'matrix' ? 'active' : '') + '" onclick="renderAuth(\'matrix\')"><span>Route Matrix</span><span class="nav-count">' + matrix.length + '</span></button>' +
    '<button class="nav ' + (sub === 'named' ? 'active' : '') + '" onclick="renderAuth(\'named\')"><span>Named Middlewares</span><span class="nav-count">' + named.length + '</span></button>'
  );

  if (sub === 'named') {
    const rows = named.map((n, i) => '<tr><td>' + (i + 1) + '</td><td><code>' + esc(n) + '</code></td><td><span class="badge b-get">Registered</span></td></tr>').join('') ||
      '<tr><td colspan="3" class="muted">No named middlewares registered via <code>auth.RegisterMiddleware(...)</code>.</td></tr>';
    setMain(
      '<h1>Named Middlewares (' + named.length + ')</h1>' +
      '<div class="card"><table><thead><tr><th>#</th><th>Name</th><th>Status</th></tr></thead><tbody>' + rows + '</tbody></table></div>'
    );
    return;
  }

  if (sub === 'matrix') {
    setMain(
      '<h1>Route &amp; RPC Middleware Matrix (' + matrix.length + ')' +
        '<div class="row">' +
          '<button class="btn sec" onclick="setMwFilter(\'all\')">All</button>' +
          '<button class="btn sec" onclick="setMwFilter(\'protected\')">Protected</button>' +
          '<button class="btn sec" onclick="setMwFilter(\'public\')">Public</button>' +
          '<button class="btn sec" onclick="setMwFilter(\'page\')">Pages</button>' +
          '<button class="btn sec" onclick="setMwFilter(\'endpoint\')">Endpoints</button>' +
          '<button class="btn sec" onclick="setMwFilter(\'rpc\')">RPC</button>' +
        '</div>' +
      '</h1>' +
      '<div class="card"><table><thead><tr><th>Kind</th><th>Route / Function</th><th>Directives &amp; Middleware</th><th>Access</th></tr></thead><tbody id="mw-matrix-body"></tbody></table></div>'
    );
    renderMwMatrix();
    return;
  }

  const active = imp.active;
  const userLabel = active ? (esc(active.name || active.email || ('User #' + active.id)) + (active.email ? ' (' + esc(active.email) + ')' : '')) : 'Guest (not impersonating)';
  const statusBadge = active ? '<span class="badge b-warn">IMPERSONATING</span>' : '<span class="badge" style="background:var(--panel2);color:var(--muted)">GUEST</span>';

  const userRows = users.map(u => {
    const isCur = active && String(active.id) === String(u.id);
    return '<tr>' +
      '<td><code>' + esc(u.id) + '</code></td>' +
      '<td><strong>' + esc(u.name || u.email || u.id) + '</strong>' + (u.email ? '<div class="muted" style="font-size:12px">' + esc(u.email) + '</div>' : '') + '</td>' +
      '<td><span class="badge b-attr">' + esc(u.role || '—') + '</span></td>' +
      '<td style="text-align:right">' + (isCur ? '<span class="badge b-get">Active</span>' : '<button class="btn sec" data-imp="' + esc(u.id) + '" onclick="startImpersonation(this.dataset.imp)">Impersonate</button>') + '</td>' +
    '</tr>';
  }).join('') || '<tr><td colspan="4" class="muted">Configure <code>auth.Default.Provider</code> to enable one-click account impersonation.</td></tr>';

  setMain(
    '<h1>Account Impersonation (Dev Only) <div class="row">' + statusBadge + (active ? '<button class="btn danger" onclick="stopImpersonation()">Stop Impersonating</button>' : '') + '</div></h1>' +
    '<div class="card">' +
      '<div class="pad" style="border-bottom:1px solid var(--border);display:flex;justify-content:space-between;align-items:center;gap:12px;flex-wrap:wrap">' +
        '<div>Active session: <strong>' + userLabel + '</strong></div>' +
        '<div class="row"><input id="imp-id" placeholder="User ID..." style="width:200px"><button class="btn" onclick="startImpersonation(document.getElementById(\'imp-id\').value.trim())">Impersonate</button></div>' +
      '</div>' +
      '<table><thead><tr><th>ID</th><th>Account</th><th>Role</th><th></th></tr></thead><tbody>' + userRows + '</tbody></table>' +
    '</div>'
  );
}
window.renderAuth = renderAuth;
function renderMwMatrix() {
  const body = document.getElementById('mw-matrix-body');
  if (!body || !mwDataCache) return;
  const rows = mwDataCache.filter(r => {
    if (mwFilter === 'protected') return r.protected;
    if (mwFilter === 'public') return !r.protected;
    if (mwFilter === 'page' || mwFilter === 'endpoint' || mwFilter === 'rpc') return r.kind === mwFilter;
    return true;
  });
  body.innerHTML = rows.map(r => '<tr>' +
    '<td><span class="badge ' + (r.kind === 'page' ? 'b-get' : 'b-post') + '">' + esc(r.method) + '</span></td>' +
    '<td><code>' + esc(r.target) + '</code><div class="muted" style="font-size:11px">' + esc(r.symbol) + '</div></td>' +
    '<td>' + guardBadges(r.item) + '</td>' +
    '<td>' + (r.protected ? '<span class="badge b-get">Protected</span>' : '<span class="badge b-warn">Public</span>') + '</td>' +
  '</tr>').join('') || '<tr><td colspan="4" class="muted">No matching routes.</td></tr>';
}
window.setMwFilter = f => { mwFilter = f; renderMwMatrix(); };
window.startImpersonation = async id => {
  if (!id) return;
  await api('impersonation/start', { method: 'POST', body: JSON.stringify({ id }) });
  renderAuth('impersonation');
  refreshChrome();
};
window.stopImpersonation = async () => {
  await api('impersonation/stop', { method: 'POST' });
  renderAuth('impersonation');
  refreshChrome();
};

// --- 4. DATABASE & MIGRATIONS ---
async function renderDb(sub) {
  activeSub = sub;
  const [d, m] = await Promise.all([api('db/tables'), api('migrations')]);
  const tables = d.tables || [];
  const migs = m.migrations || [];

  const tableNav = tables.map(t => {
    const key = 'table:' + t;
    return '<button class="nav ' + (sub === key ? 'active' : '') + '" data-t="' + esc(t) + '" onclick="renderDb(\'table:\' + this.dataset.t)"><span>' + esc(t) + '</span></button>';
  }).join('');

  setSidebar(
    '<div class="side-group">Tools</div>' +
    '<button class="nav ' + (sub === 'tables' ? 'active' : '') + '" onclick="renderDb(\'tables\')"><span>All Tables</span><span class="nav-count">' + tables.length + '</span></button>' +
    '<button class="nav ' + (sub === 'sql' ? 'active' : '') + '" onclick="renderDb(\'sql\')"><span>SQL Runner</span></button>' +
    '<button class="nav ' + (sub === 'migrations' ? 'active' : '') + '" onclick="renderDb(\'migrations\')"><span>Migrations</span><span class="nav-count">' + migs.length + '</span></button>' +
    '<button class="nav ' + (sub === 'crud' ? 'active' : '') + '" onclick="renderDb(\'crud\')"><span>New CRUD Page</span></button>' +
    (d.connected ? '<div class="side-group">Tables (' + esc(d.dialect || 'sql') + ')</div>' + (tableNav || '<div class="pad muted" style="font-size:12px">No tables</div>') : '')
  );

  if (sub === 'migrations') {
    const mRows = migs.map(x => '<tr><td><code>' + esc(x.name) + '</code></td><td><span class="badge ' + (x.applied ? 'b-get' : 'b-warn') + '">' + (x.applied ? 'Applied' : 'Pending') + '</span></td><td>' + (x.batch || '—') + '</td></tr>').join('') ||
      '<tr><td colspan="3" class="muted">' + (m.configured ? 'No migrations registered.' : 'Migrator not configured on Studio.') + '</td></tr>';
    setMain(
      '<h1>Migrations ' + (m.configured ? '<div class="row"><button class="btn" onclick="runMigrate()">Run Migrations</button><button class="btn sec" onclick="runRollback()">Rollback Last Batch</button></div>' : '') + '</h1>' +
      '<div class="card"><div class="card-head"><span>Schema Migrations</span><span>' + migs.length + '</span></div>' +
      '<table><thead><tr><th>Migration</th><th>Status</th><th>Batch</th></tr></thead><tbody>' + mRows + '</tbody></table></div>'
    );
    return;
  }

  if (sub === 'crud') {
    setMain(
      '<h1>New CRUD Page</h1>' +
      '<div class="card"><div class="card-head"><span>A page that lists, edits and deletes rows</span><span>lyn make:crud</span></div>' +
      '<div class="pad">' +
        '<p><label for="crud-model">Model</label><br><input id="crud-model" placeholder="BlogPost"> <span class="muted">for the table blog_posts</span></p>' +
        '<p><label for="crud-fields">Fields of a new table</label> <span class="muted">(empty: read the table that exists)</span><br>' +
        '<textarea id="crud-fields" placeholder="title:string, price:float:nullable, status:enum(open|closed)"></textarea></p>' +
        '<p><label for="crud-ability">Ability</label> <span class="muted">(empty: any signed-in user)</span><br><input id="crud-ability" placeholder="manage-posts"></p>' +
        '<p><label><input type="checkbox" id="crud-public"> Public: anyone can read, change and delete the rows</label></p>' +
        '<div class="row"><button class="btn" onclick="makeCrud()">Create Page</button></div>' +
        '<div id="crud-out" style="margin-top:12px" class="muted"></div>' +
      '</div></div>'
    );
    return;
  }

  if (!d.connected) {
    setMain('<h1>Database &amp; Migrations</h1><div class="card"><div class="pad muted">No database connected. Connect a database via <code>db.Connect(...)</code> in your application startup.</div></div>');
    return;
  }

  if (sub.startsWith('table:')) {
    const name = sub.slice(6);
    const r = await api('db/rows?table=' + encodeURIComponent(name));
    const rows = r.rows || [];
    const cols = rows.length ? Object.keys(rows[0]) : [];
    const head = cols.map(c => '<th>' + esc(c) + '</th>').join('');
    const body = rows.map(row => '<tr>' + cols.map(c => '<td><code>' + esc(typeof row[c] === 'object' && row[c] !== null ? JSON.stringify(row[c]) : row[c]) + '</code></td>').join('') + '</tr>').join('') ||
      '<tr><td class="muted">Table is empty (0 rows).</td></tr>';
    setMain(
      '<h1>Table: ' + esc(name) + ' <span class="badge b-get">' + rows.length + ' rows (limit 50)</span></h1>' +
      '<div class="card"><table>' + (cols.length ? '<thead><tr>' + head + '</tr></thead>' : '') + '<tbody>' + body + '</tbody></table></div>'
    );
    return;
  }

  if (sub === 'sql') {
    setMain(
      '<h1>SQL Query Runner (' + esc(d.dialect || 'sql') + ')</h1>' +
      '<div class="card"><div class="card-head"><span>Read-Only SQL Query</span><span>Single SELECT / PRAGMA / EXPLAIN</span></div>' +
      '<div class="pad">' +
        '<textarea id="sql-in" placeholder="SELECT * FROM ... LIMIT 25"></textarea>' +
        '<div class="row" style="margin-top:10px"><button class="btn" onclick="runSql()">Execute Query</button></div>' +
        '<div id="sql-out" style="margin-top:12px" class="muted">Query results will appear here...</div>' +
      '</div></div>'
    );
    return;
  }

  const tRows = tables.map(t => '<tr><td><code>' + esc(t) + '</code></td><td style="text-align:right"><button class="btn sec" data-t="' + esc(t) + '" onclick="renderDb(\'table:\' + this.dataset.t)">Browse Rows</button></td></tr>').join('') ||
    '<tr><td colspan="2" class="muted">No tables found.</td></tr>';
  setMain(
    '<h1>Database Tables (' + esc(d.dialect || 'sql') + ') <div class="row"><button class="btn sec" onclick="renderDb(\'sql\')">SQL Runner</button><button class="btn" onclick="renderDb(\'migrations\')">Migrations</button></div></h1>' +
    '<div class="card"><div class="card-head"><span>Tables</span><span>' + tables.length + '</span></div>' +
    '<table><thead><tr><th>Table</th><th></th></tr></thead><tbody>' + tRows + '</tbody></table></div>'
  );
}
window.renderDb = renderDb;
window.runSql = async () => {
  const sql = document.getElementById('sql-in').value;
  const out = document.getElementById('sql-out');
  out.className = 'muted';
  out.textContent = 'Running...';
  let res;
  try {
    res = await api('db/query', { method: 'POST', body: JSON.stringify({ sql }) });
  } catch (err) {
    res = { error: err.message };
  }
  sqlResult = res;
  showSqlResult('table');
};
// The last result, shown as a table of its rows, or as the JSON the server sent
let sqlResult = null;
function sqlCell(v) {
  if (v === null || v === undefined) return '<span class="muted">NULL</span>';
  if (typeof v === 'object') return '<code>' + esc(JSON.stringify(v)) + '</code>';
  const s = String(v);
  return s.length > 300 ? '<span title="' + esc(s) + '">' + esc(s.slice(0, 300)) + '…</span>' : esc(s);
}
function sqlTable(rows) {
  const cols = [];
  rows.forEach(r => Object.keys(r || {}).forEach(k => { if (!cols.includes(k)) cols.push(k); }));
  if (!cols.length) return '<div class="muted">No rows.</div>';
  const head = cols.map(c => '<th>' + esc(c) + '</th>').join('');
  const body = rows.map(r => '<tr>' + cols.map(c => '<td>' + sqlCell((r || {})[c]) + '</td>').join('') + '</tr>').join('');
  return '<div class="card" style="margin:0"><div style="overflow:auto;max-height:60vh"><table><thead><tr>' + head + '</tr></thead><tbody>' + body + '</tbody></table></div></div>';
}
window.showSqlResult = (view) => {
  const out = document.getElementById('sql-out');
  const res = sqlResult;
  if (!out || !res) return;
  out.className = '';
  if (res.error) {
    out.innerHTML = '<span class="badge b-err">Error</span> ' + esc(res.error);
    return;
  }
  const rows = Array.isArray(res.rows) ? res.rows : [];
  const total = res.count ?? rows.length;
  const shown = rows.length < total ? ', first ' + rows.length + ' shown' : '';
  const views = '<div class="row" style="gap:6px">' +
      '<button class="btn sm ' + (view === 'table' ? '' : 'sec') + '" onclick="showSqlResult(\'table\')">Table</button>' +
      '<button class="btn sm ' + (view === 'json' ? '' : 'sec') + '" onclick="showSqlResult(\'json\')">JSON</button></div>';
  out.innerHTML = '<div class="row" style="justify-content:space-between;margin-bottom:8px">' +
      '<span class="muted">' + esc(total) + ' row(s)' + shown + '</span>' + views + '</div>' +
    (view === 'json' ? '<pre>' + esc(JSON.stringify(res, null, 2)) + '</pre>' : sqlTable(rows));
};
window.makeCrud = async () => {
  const value = id => document.getElementById(id).value.trim();
  const out = document.getElementById('crud-out');
  const r = await api('db/crud', { method: 'POST', body: JSON.stringify({
    model: value('crud-model'), fields: value('crud-fields'), ability: value('crud-ability'), public: document.getElementById('crud-public').checked
  }) });
  if (r.error) { out.textContent = r.error; return; }
  out.innerHTML = 'Created <code>' + esc(r.page) + '</code>' + (r.migration ? ' and <code>' + esc(r.migration) + '</code>' : '') +
    ((r.leftOut || []).length ? '<br>Left out: <code>' + esc(r.leftOut.join(', ')) + '</code> (secrets, rights, or names Go can\'t use)' : '') +
    '<br>' + (r.migration ? 'Run <code>lyn migrate</code>, then open ' : 'Open ') + '<a href="' + esc(r.url) + '">' + esc(r.route) + '</a> once the app has restarted.';
};
window.runMigrate = async () => { await api('migrations/run', { method: 'POST' }); renderDb('migrations'); refreshChrome(); };
window.runRollback = async () => { await api('migrations/rollback', { method: 'POST' }); renderDb('migrations'); refreshChrome(); };

// --- 5. LIVE HUB ---
async function renderLive(sub) {
  activeSub = sub;
  const [d, rt] = await Promise.all([api('live'), api('runtime')]);
  const channels = d.channels || [];
  const watched = d.watchedTables || [];
  const wsChannels = Object.entries(rt.channels || {});

  setSidebar(
    '<div class="side-group">Realtime Live Hub</div>' +
    '<button class="nav ' + (sub === 'subscriptions' ? 'active' : '') + '" onclick="renderLive(\'subscriptions\')"><span>Live Subscriptions</span><span class="nav-count">' + channels.length + '</span></button>' +
    '<button class="nav ' + (sub === 'broadcast' ? 'active' : '') + '" onclick="renderLive(\'broadcast\')"><span>Broadcast (WS / SSE)</span><span class="nav-count">' + wsChannels.length + '</span></button>'
  );

  if (sub === 'broadcast') {
    const cRows = wsChannels.map(([ch, n]) => '<tr><td><code>' + esc(ch) + '</code></td><td>' + n + ' subscriber(s)</td></tr>').join('') ||
      '<tr><td colspan="2" class="muted">No active WebSocket or SSE broadcast channels.</td></tr>';
    setMain(
      '<h1>Broadcast Channels (/_lyn/ws &amp; /_lyn/events) <button class="btn sec" onclick="renderLive(\'broadcast\')">Refresh</button></h1>' +
      '<div class="card"><div class="card-head"><span>Active Channels</span><span>' + wsChannels.length + '</span></div>' +
      '<table><thead><tr><th>Channel</th><th>Subscribers</th></tr></thead><tbody>' + cRows + '</tbody></table></div>'
    );
    return;
  }

  const chBadges = channels.map(c => '<span class="badge b-attr">' + esc(c) + '</span>').join(' ') || '<span class="muted">None registered</span>';
  const tblBadges = watched.map(t => '<span class="badge b-get">' + esc(t) + '</span>').join(' ') || '<span class="muted">None watched</span>';

  setMain(
    '<h1>Live Subscriptions <span class="badge b-attr">Cursor #' + (d.cursor || 0) + '</span></h1>' +
    '<div class="grid">' +
      '<div class="stat"><div class="label">Active Subscribers</div><div class="val">' + (d.subscribers || 0) + '</div></div>' +
      '<div class="stat"><div class="label">Events Published</div><div class="val">' + (d.published || 0) + '</div></div>' +
      '<div class="stat"><div class="label">Latest Cursor</div><div class="val">#' + (d.cursor || 0) + '</div></div>' +
      '<div class="stat"><div class="label">Transport</div><div class="val" style="font-size:18px">' + esc(d.transport || 'memory') + '</div></div>' +
    '</div>' +
    '<div class="card">' +
      '<div class="card-head"><span>Broadcast Test Notification</span><span>SSE &amp; Poll</span></div>' +
      '<div class="pad">' +
        '<div class="row">' +
          '<input id="live-ch" value="' + esc(channels[0] || 'updates') + '" placeholder="channel" />' +
          '<input id="live-pl" value=\'{"ping":true}\' placeholder="JSON payload" style="flex:1;min-width:220px" />' +
          '<button class="btn" id="live-send">Notify Channel</button>' +
        '</div>' +
        '<div id="live-msg" class="muted" style="margin-top:8px;font-size:12px"></div>' +
      '</div>' +
    '</div>' +
    '<div class="card">' +
      '<div class="card-head"><span>Transport &amp; Hub Configuration</span><span>Retention: ' + (d.retentionSeconds || 0) + 's</span></div>' +
      '<table><tbody>' +
        '<tr><th style="width:200px">Authorized Channels</th><td>' + chBadges + '</td></tr>' +
        '<tr><th>Watched DB Tables</th><td>' + tblBadges + '</td></tr>' +
        '<tr><th>External Hub</th><td><code>' + esc(d.hubUrl || '(none)') + '</code></td></tr>' +
      '</tbody></table>' +
    '</div>'
  );
  document.getElementById('live-send').onclick = async () => {
    const channel = document.getElementById('live-ch').value;
    let payload = null;
    try { payload = JSON.parse(document.getElementById('live-pl').value || 'null'); } catch (e) {}
    const res = await api('live/notify', { method: 'POST', body: JSON.stringify({ channel, payload }) });
    if (res.error) {
      document.getElementById('live-msg').textContent = 'Error: ' + res.error;
      return;
    }
    renderLive('subscriptions');
    refreshChrome();
  };
}
window.renderLive = renderLive;

// --- 6. JOBS & QUEUE ---
async function renderQueues(sub) {
  activeSub = sub;
  const d = await api('queues');
  const st = d.stats || { pending: 0, reserved: 0, delayed: 0, failed: 0, trackedProgress: 0 };
  const prog = d.progress || [];
  const pending = d.pending || [];
  const failed = d.failed || [];
  const sched = d.schedules || d.scheduled || [];
  const wfs = d.workflows || [];

  setSidebar(
    '<div class="side-group">Jobs &amp; Queue</div>' +
    '<button class="nav ' + (sub === 'overview' ? 'active' : '') + '" onclick="renderQueues(\'overview\')"><span>Queue Progress</span><span class="nav-count">' + prog.length + '</span></button>' +
    '<button class="nav ' + (sub === 'jobs' ? 'active' : '') + '" onclick="renderQueues(\'jobs\')"><span>Pending &amp; Failed</span><span class="nav-count">' + (pending.length + failed.length) + '</span></button>' +
    '<button class="nav ' + (sub === 'schedule' ? 'active' : '') + '" onclick="renderQueues(\'schedule\')"><span>Scheduled Tasks</span><span class="nav-count">' + sched.length + '</span></button>' +
    '<button class="nav ' + (sub === 'workflows' ? 'active' : '') + '" onclick="renderQueues(\'workflows\')"><span>Durable Workflows</span><span class="nav-count">' + wfs.length + '</span></button>'
  );

  const progRows = prog.map(p => {
    const pct = Math.max(0, Math.min(100, Number(p.progress || 0)));
    const stCls = p.status === 'completed' ? 'b-get' : (p.status === 'failed' ? 'b-err' : 'b-warn');
    const barCol = p.status === 'failed' ? 'var(--err)' : (p.status === 'completed' ? 'var(--ok)' : 'var(--accent)');
    return '<tr>' +
      '<td><code>' + esc(p.jobId) + '</code></td>' +
      '<td><span class="badge ' + stCls + '">' + esc(p.status) + '</span></td>' +
      '<td style="min-width:140px"><div style="display:flex;align-items:center;gap:8px"><div style="flex:1;height:6px;background:var(--border);border-radius:3px;overflow:hidden"><div style="width:' + pct + '%;height:100%;background:' + barCol + '"></div></div><span style="font-size:11px;min-width:32px;text-align:right">' + pct + '%</span></div></td>' +
      '<td>' + esc(p.message || p.error || '—') + '</td>' +
    '</tr>';
  }).join('') || '<tr><td colspan="4" class="muted">No tracked job progress yet.</td></tr>';

  const pRows = pending.map(j => '<tr><td><code>' + esc(j.id) + '</code></td><td><code>' + esc(j.name) + '</code></td><td><code>' + esc(j.queue) + '</code></td><td>' + j.attempts + '/' + j.maxTries + '</td></tr>').join('') ||
    '<tr><td colspan="4" class="muted">Queue is empty.</td></tr>';

  const fRows = failed.map(j => '<tr><td><code>' + esc(j.id) + '</code></td><td><code>' + esc(j.name) + '</code></td><td style="color:var(--err-text)">' + esc(j.error) + '</td><td style="text-align:right"><button class="btn sec" data-retry="' + esc(j.id) + '" onclick="retryFailedJob(this.dataset.retry)">Retry</button></td></tr>').join('') ||
    '<tr><td colspan="4" class="muted">No failed jobs.</td></tr>';

  const scRows = sched.map(t => '<tr><td><code>' + esc(t.Expr) + '</code></td><td><code>' + esc(t.Name) + '</code></td><td>' + esc(t.Description || '—') + '</td></tr>').join('') ||
    '<tr><td colspan="3" class="muted">No scheduled cron tasks registered.</td></tr>';

  const wRows = wfs.map(w => '<tr><td><code>' + esc(w.id) + '</code></td><td><code>' + esc(w.name) + '</code></td><td><span class="badge ' + (w.status === 'completed' ? 'b-get' : w.status === 'failed' ? 'b-err' : 'b-warn') + '">' + esc(w.status) + '</span></td><td>' + Object.keys(w.journal || {}).length + ' step(s)</td></tr>').join('') ||
    '<tr><td colspan="4" class="muted">No durable workflow runs recorded.</td></tr>';

  if (sub === 'schedule') {
    setMain(
      '<h1>Scheduled Tasks <button class="btn sec" onclick="renderQueues(\'schedule\')">Refresh</button></h1>' +
      '<div class="card"><div class="card-head"><span>Cron Schedule</span><span>' + sched.length + '</span></div>' +
      '<table><thead><tr><th>Cron</th><th>Name</th><th>Description</th></tr></thead><tbody>' + scRows + '</tbody></table></div>'
    );
    return;
  }

  if (sub === 'workflows') {
    setMain(
      '<h1>Durable Workflows <button class="btn sec" onclick="renderQueues(\'workflows\')">Refresh</button></h1>' +
      '<div class="card"><div class="card-head"><span>Workflow Runs</span><span>' + wfs.length + '</span></div>' +
      '<table><thead><tr><th>Run ID</th><th>Workflow</th><th>Status</th><th>Journal</th></tr></thead><tbody>' + wRows + '</tbody></table></div>'
    );
    return;
  }

  if (sub === 'jobs') {
    setMain(
      '<h1>Pending &amp; Failed Jobs <button class="btn sec" onclick="renderQueues(\'jobs\')">Refresh</button></h1>' +
      '<div class="card"><div class="card-head"><span>Pending Jobs</span><span>' + pending.length + '</span></div>' +
      '<table><thead><tr><th>ID</th><th>Job</th><th>Queue</th><th>Attempts</th></tr></thead><tbody>' + pRows + '</tbody></table></div>' +
      '<div class="card"><div class="card-head"><span>Failed Jobs</span><span>' + failed.length + '</span></div>' +
      '<table><thead><tr><th>ID</th><th>Job</th><th>Error</th><th></th></tr></thead><tbody>' + fRows + '</tbody></table></div>'
    );
    return;
  }

  setMain(
    '<h1>Queues, Progress &amp; Scheduler <button class="btn sec" onclick="renderQueues(\'overview\')">Refresh</button></h1>' +
    '<div class="grid">' +
      '<div class="stat"><div class="label">Pending</div><div class="val">' + (st.pending || 0) + '</div></div>' +
      '<div class="stat"><div class="label">Running</div><div class="val">' + (st.reserved || 0) + '</div></div>' +
      '<div class="stat"><div class="label">Delayed</div><div class="val">' + (st.delayed || 0) + '</div></div>' +
      '<div class="stat"><div class="label">Failed</div><div class="val" style="color:' + (st.failed ? 'var(--err)' : 'var(--ok)') + '">' + (st.failed || 0) + '</div></div>' +
      '<div class="stat"><div class="label">Tracked Progress</div><div class="val">' + (st.trackedProgress || 0) + '</div></div>' +
    '</div>' +
    '<div class="card"><div class="card-head"><span>Queue Progress</span><span>' + prog.length + '</span></div>' +
    '<table><thead><tr><th>Job ID</th><th>Status</th><th>Progress</th><th>Message</th></tr></thead><tbody>' + progRows + '</tbody></table></div>' +
    '<div class="card"><div class="card-head"><span>Pending Jobs</span><span>' + pending.length + '</span></div>' +
    '<table><thead><tr><th>ID</th><th>Job</th><th>Queue</th><th>Attempts</th></tr></thead><tbody>' + pRows + '</tbody></table></div>' +
    '<div class="card"><div class="card-head"><span>Failed Jobs</span><span>' + failed.length + '</span></div>' +
    '<table><thead><tr><th>ID</th><th>Job</th><th>Error</th><th></th></tr></thead><tbody>' + fRows + '</tbody></table></div>'
  );
}
window.renderQueues = renderQueues;
window.retryFailedJob = async id => {
  await api('queues/retry', { method: 'POST', body: JSON.stringify({ id }) });
  renderQueues(activeSub || 'overview');
};

// --- 7. PROFILER & TRACES ---
async function renderProfiler(sub) {
  activeSub = sub;
  const [d, tr] = await Promise.all([api('profiler'), api('traces')]);
  const reqs = d.requests || [];
  const queries = d.queries || [];
  const spans = tr.spans || [];
  const errs = reqs.filter(r => r.status >= 400 || r.error);
  cache.profilerReqs = reqs;

  const recentNav = reqs.slice(0, 12).map(r => {
    const key = 'req:' + r.id;
    const cls = r.status >= 500 ? 'b-err' : (r.status >= 400 ? 'b-warn' : 'b-get');
    return '<button class="nav ' + (sub === key ? 'active' : '') + '" data-id="' + esc(r.id) + '" onclick="renderProfiler(\'req:\' + this.dataset.id)" title="' + esc(r.method + ' ' + r.path) + '">' +
      '<span style="overflow:hidden;text-overflow:ellipsis;white-space:nowrap"><span class="badge ' + cls + '" style="margin-right:5px">' + r.status + '</span>' + esc(r.path) + '</span>' +
      '<span class="nav-count">' + Number(r.durationMs || 0).toFixed(1) + 'ms</span>' +
    '</button>';
  }).join('');

  setSidebar(
    '<div class="side-group">Request &amp; SQL Profiler</div>' +
    '<button class="nav ' + (sub === 'all' ? 'active' : '') + '" onclick="renderProfiler(\'all\')"><span>All Requests</span><span class="nav-count">' + reqs.length + '</span></button>' +
    '<button class="nav ' + (sub === 'errors' ? 'active' : '') + '" onclick="renderProfiler(\'errors\')"><span>Errors (4xx/5xx)</span><span class="nav-count">' + errs.length + '</span></button>' +
    '<button class="nav ' + (sub === 'sql' ? 'active' : '') + '" onclick="renderProfiler(\'sql\')"><span>SQL Queries</span><span class="nav-count">' + queries.length + '</span></button>' +
    '<button class="nav ' + (sub === 'traces' ? 'active' : '') + '" onclick="renderProfiler(\'traces\')"><span>OTel Traces</span><span class="nav-count">' + spans.length + '</span></button>' +
    '<div class="side-group">Recent Requests</div>' +
    (recentNav || '<div class="pad muted" style="font-size:12px">None yet</div>') +
    '<div class="side-foot"><button class="btn danger" style="width:100%" onclick="clearProfiler()">Clear Profiler</button></div>'
  );

  if (sub === 'traces') {
    const sRows = spans.map(s => '<tr>' +
      '<td><code>' + esc((s.traceId || '').slice(0, 12)) + '</code></td>' +
      '<td><code>' + esc(s.name) + '</code></td>' +
      '<td><span class="badge b-attr">' + esc(s.kind) + '</span></td>' +
      '<td><span class="badge ' + (s.status === 'error' ? 'b-err' : 'b-get') + '">' + esc(s.status) + '</span></td>' +
      '<td><code>' + Number(s.durationMs || 0).toFixed(2) + ' ms</code></td>' +
    '</tr>').join('') || '<tr><td colspan="5" class="muted">No OpenTelemetry spans recorded yet.</td></tr>';
    setMain(
      '<h1>OpenTelemetry Traces <div class="row"><button class="btn sec" onclick="renderProfiler(\'traces\')">Refresh</button><button class="btn danger" onclick="clearTraces()">Clear Traces</button></div></h1>' +
      '<div class="card"><div class="card-head"><span>Recent Spans</span><span>' + spans.length + '</span></div>' +
      '<table><thead><tr><th>Trace</th><th>Span</th><th>Kind</th><th>Status</th><th>Duration</th></tr></thead><tbody>' + sRows + '</tbody></table></div>'
    );
    return;
  }

  if (sub === 'sql') {
    const qRows = queries.map(q => '<tr><td><code>' + esc(q.sql) + '</code></td><td><code>' + Number(q.durationMs || 0).toFixed(2) + ' ms</code></td><td style="color:var(--err-text)">' + esc(q.error || '') + '</td></tr>').join('') ||
      '<tr><td colspan="3" class="muted">No SQL queries recorded yet.</td></tr>';
    setMain(
      '<h1>SQL Query Log <div class="row"><button class="btn sec" onclick="renderProfiler(\'sql\')">Refresh</button><button class="btn danger" onclick="clearProfiler()">Clear</button></div></h1>' +
      '<div class="card"><div class="card-head"><span>Recent SQL Queries</span><span>' + queries.length + '</span></div>' +
      '<table><thead><tr><th>SQL</th><th>Duration</th><th>Error</th></tr></thead><tbody>' + qRows + '</tbody></table></div>'
    );
    return;
  }

  if (sub.startsWith('req:')) {
    const id = sub.slice(4);
    const r = reqs.find(x => String(x.id) === id);
    if (!r) {
      setMain('<h1>Request not found</h1><div class="card"><div class="pad muted">This request is no longer in the ring buffer.</div></div>');
      return;
    }
    const cls = r.status >= 500 ? 'b-err' : (r.status >= 400 ? 'b-warn' : 'b-get');
    const hdrRows = Object.entries(r.headers || {}).map(([k, v]) => '<tr><td style="width:220px"><code>' + esc(k) + '</code></td><td><code>' + esc(v) + '</code></td></tr>').join('') ||
      '<tr><td colspan="2" class="muted">No headers recorded.</td></tr>';
    setMain(
      '<h1><span><span class="badge ' + cls + '" style="margin-right:8px">' + r.status + '</span>' + esc(r.method) + ' ' + esc(r.path) + '</span><button class="btn sec" onclick="renderProfiler(\'all\')">← All Requests</button></h1>' +
      (r.error ? '<div class="card" style="border-left:3px solid var(--err)"><div class="pad" style="color:var(--err-text)"><strong>Error:</strong> ' + esc(r.error) + '</div></div>' : '') +
      '<div class="grid">' +
        '<div class="stat"><div class="label">Duration</div><div class="val">' + Number(r.durationMs || 0).toFixed(2) + ' ms</div></div>' +
        '<div class="stat"><div class="label">Kind</div><div class="val" style="font-size:18px">' + esc(r.kind || 'http') + '</div></div>' +
        '<div class="stat"><div class="label">Timestamp</div><div class="val" style="font-size:16px">' + esc(r.timestamp) + '</div></div>' +
      '</div>' +
      '<div class="card"><div class="card-head"><span>Request Headers (secrets redacted)</span></div><table><tbody>' + hdrRows + '</tbody></table></div>'
    );
    return;
  }

  const list = sub === 'errors' ? errs : reqs;
  const rRows = list.map(r => {
    const cls = r.status >= 500 ? 'b-err' : (r.status >= 400 ? 'b-warn' : 'b-get');
    return '<tr>' +
      '<td><code>' + esc(r.timestamp) + '</code></td>' +
      '<td><span class="badge ' + (r.method === 'GET' ? 'b-get' : 'b-post') + '">' + esc(r.method) + '</span></td>' +
      '<td><code>' + esc(r.path) + '</code></td>' +
      '<td><span class="badge ' + cls + '">' + r.status + '</span></td>' +
      '<td><code>' + Number(r.durationMs || 0).toFixed(2) + ' ms</code></td>' +
      '<td style="text-align:right"><button class="btn sec" data-id="' + esc(r.id) + '" onclick="renderProfiler(\'req:\' + this.dataset.id)">Inspect</button></td>' +
    '</tr>';
  }).join('') || '<tr><td colspan="6" class="muted">No matching requests recorded yet.</td></tr>';

  setMain(
    '<h1>Request &amp; SQL Profiler <div class="row"><button class="btn sec" onclick="renderProfiler(\'' + esc(sub) + '\')">Refresh</button><button class="btn danger" onclick="clearProfiler()">Clear Log</button></div></h1>' +
    '<div class="card"><div class="card-head"><span>Recent HTTP &amp; RPC Requests</span><span>' + list.length + '</span></div>' +
    '<table><thead><tr><th>Time</th><th>Method</th><th>Path</th><th>Status</th><th>Duration</th><th></th></tr></thead><tbody>' + rRows + '</tbody></table></div>'
  );
}
window.renderProfiler = renderProfiler;
window.clearProfiler = async () => { await api('profiler/clear', { method: 'POST' }); renderProfiler('all'); };
window.clearTraces = async () => { await api('traces/clear', { method: 'POST' }); renderProfiler('traces'); };

// --- 8. DIAGNOSTICS ---
async function renderDiagnostics() {
  activeSub = 'check';
  const d = await api('diagnostics');
  const errs = d.errors || [];
  setSidebar(
    '<div class="side-group">Diagnostics</div>' +
    '<button class="nav active" onclick="renderDiagnostics()"><span>lyn check</span><span class="nav-count">' + errs.length + '</span></button>'
  );
  const rows = errs.map(e => '<tr><td><code>' + esc(e.file) + ':' + e.line + ':' + e.col + '</code></td><td>' + esc(e.message) + (e.suggestion ? ' <span class="muted">' + esc(e.suggestion) + '</span>' : '') + '</td></tr>').join('') ||
    '<tr><td colspan="2" style="color:var(--ok)">✓ Zero issues across all .lyng files.</td></tr>';
  setMain(
    '<h1>Compiler Diagnostics <div class="row"><span class="badge ' + (errs.length === 0 ? 'b-get' : 'b-err') + '">' + (errs.length === 0 ? '0 PROBLEMS' : errs.length + ' ERROR(S)') + '</span><button class="btn sec" onclick="renderDiagnostics()">Re-check</button></div></h1>' +
    '<div class="card"><div class="card-head"><span>lyn check</span><span>' + (errs.length === 0 ? 'PASS' : 'FAIL') + '</span></div>' +
    '<table><thead><tr><th>Location</th><th>Message</th></tr></thead><tbody>' + rows + '</tbody></table></div>'
  );
}
window.renderDiagnostics = renderDiagnostics;

loadTab('overview', 'summary');
</script>
</body>
</html>`
