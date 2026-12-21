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
