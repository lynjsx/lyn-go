package dev

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/lynjsx/lyn-go/internal/activity"
	"github.com/lynjsx/lyn-go/internal/mask"
	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
	"github.com/lynjsx/lyn-go/src/broadcast"
	"github.com/lynjsx/lyn-go/src/cache"
	"github.com/lynjsx/lyn-go/src/compiler"
	"github.com/lynjsx/lyn-go/src/config"
	"github.com/lynjsx/lyn-go/src/db"
	"github.com/lynjsx/lyn-go/src/jsonx"
	"github.com/lynjsx/lyn-go/src/live"
	"github.com/lynjsx/lyn-go/src/mail"
	"github.com/lynjsx/lyn-go/src/queue"
	"github.com/lynjsx/lyn-go/src/schedule"
	"github.com/lynjsx/lyn-go/src/service"
	"github.com/lynjsx/lyn-go/src/trace"
	"github.com/lynjsx/lyn-go/src/workflow"
)

// Studio serves Lyn Studio at `/_lyn/studio`: the page every Lyn port shares (src/dev/ui/studio.html) and the
// API it calls (docs/studio-api.md).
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

	compileMu   sync.Mutex
	lastCompile map[string]any

	// changeMu lets one action that changes the project's files or its database schema run at a time: a second
	// click must find what the first one did, not race it.
	changeMu sync.Mutex

	runningNow sync.Map // the ids of the tasks whose Run now goes on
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
	activity.KeepIn(s.cacheDir())
	prof.UserOf = s.requestUser
	prof.PathParams = func(path string) map[string]string {
		if s.App == nil || s.App.Routes == nil {
			return nil
		}
		_, params, _ := s.App.Routes.MatchPage(strings.TrimPrefix(path, lyn.BasePath()))
		return params
	}
	prof.ParamsOf = func(fn string) ([]string, bool) {
		if s.App == nil || s.App.Server == nil {
			return nil, false
		}
		meta, ok := s.App.Server.Get(fn)
		if !ok {
			return nil, false
		}
		names := make([]string, len(meta.Params))
		for i, param := range meta.Params {
			names[i] = param.Name
		}
		return names, true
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

// The checks an action needs besides the ones every request passes (docs/studio-api.md). lyn-go asks every
// API call except a frame for X-Lyn-Studio, reads included: stricter than the contract's "read".
type studioGuard int

const (
	guardRead     studioGuard = iota // X-Lyn-Studio and a same-origin Sec-Fetch-Site
	guardMutation                    // POST, then as guardRead
	guardFrame                       // a page in Studio's own iframe: Sec-Fetch-Site: same-origin
)

var studioActions = map[string]studioGuard{
	"overview": guardRead, "routes": guardRead, "graph": guardRead, "services": guardRead,
	"middlewares": guardRead, "impersonation": guardRead,
	"impersonation/start": guardMutation, "impersonation/stop": guardMutation,
	"env/reveal":     guardMutation,
	"db/connections": guardRead, "db/tables": guardRead, "db/rows": guardRead, "db/query": guardMutation,
	"migrations": guardRead, "migrations/run": guardMutation, "migrations/rollback": guardMutation,
	"queue": guardRead, "queue/work": guardMutation, "queue/retry": guardMutation, "queue/forget": guardMutation,
	"cache": guardRead, "cache/forget": guardMutation, "cache/flush": guardMutation,
	"profiler": guardRead, "profiler/clear": guardMutation,
	"ui/catalog": guardRead, "ui/remote": guardRead, "ui/remote/preview": guardRead,
	"ui/remote/demo": guardFrame, "ui/remote/install": guardMutation,
	"ui/add": guardMutation, "ui/crud": guardMutation, "ui/export": guardMutation, "ui/install": guardMutation,
	"diagnostics": guardRead,
	"live":        guardRead, "live/send": guardMutation,
	"schedules": guardRead, "schedules/run": guardMutation,
	"mail": guardRead, "mail/message": guardRead, "mail/clear": guardMutation,
	"workflows": guardRead, "workflows/run": guardRead,
	"traces": guardRead, "traces/trace": guardRead, "traces/clear": guardMutation,
	// lyn-go's own, which the shared page doesn't use
	"runtime": guardRead, "queues": guardRead, "queues/retry": guardMutation,
}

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
		name := bareHost(r.Host)
		if name == "" { // no name at all
			name = strings.ToValidUTF8(r.Host, "\uFFFD")
		}
		writeStudioJSON(w, http.StatusForbidden, map[string]any{"error": "Lyn Studio doesn't answer to the host name '" + name +
			"': only to localhost, *.localhost, loopback addresses and the names you allow, so that a page on another site can't reach it through DNS rebinding. To open Studio at this name, add " +
			EnvStudioHosts + "=" + name + " to the environment (or set Studio.AllowedHosts)."})
		return
	}
	if fetchSite(r) == "cross-site" {
		writeStudioJSON(w, http.StatusForbidden, map[string]any{"error": "Lyn dev tools do not answer requests from other sites. Open the URL directly."})
		return
	}
	if !originAllowed(r) {
		writeStudioJSON(w, http.StatusForbidden, map[string]any{"error": "Cross-origin requests to Lyn Studio are not allowed"})
		return
	}
	if s.Guard != nil {
		if !s.Guard(r) {
			writeStudioJSON(w, http.StatusForbidden, map[string]any{"error": "Forbidden"})
			return
		}
	} else if !isLocalClient(r) {
		writeStudioJSON(w, http.StatusForbidden, map[string]any{"error": "Lyn Studio is restricted to localhost unless an explicit guard is configured" + notLocalReason(r)})
		return
	}

	s.activityStore().Renew() // somebody uses Studio here: mails and runs are kept for another 24 hours
	r = r.WithContext(trace.Quiet(r.Context(), true))
	p := r.URL.Path
	if p == "/_lyn/studio" || p == "/_lyn/studio/" {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			h.Set("Allow", "GET, HEAD")
			writeStudioJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "Method Not Allowed"})
			return
		}
		h.Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, studioPage())
		return
	}
	action, ok := strings.CutPrefix(p, "/_lyn/studio/api/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	guard, known := studioActions[action]
	if !known || strings.HasPrefix(action, "mail") && lyn.IsProduction() { // (no mail is kept there: activity.mail isn't listed)
		writeStudioJSON(w, http.StatusNotFound, map[string]any{"error": "Unknown studio endpoint"})
		return
	}
	switch guard {
	case guardFrame:
		if fetchSite(r) != "same-origin" {
			h.Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, "Lyn Studio only shows this page inside Studio itself (it needs a browser that sends Sec-Fetch-Site: same-origin).")
			return
		}
	default:
		if guard == guardMutation && r.Method != http.MethodPost {
			h.Set("Allow", "POST")
			writeStudioJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "Method Not Allowed"})
			return
		}
		// Every API call needs the custom header: browsers cannot attach it cross-site without a CORS
		// preflight, which Studio never answers.
		if r.Header.Get("X-Lyn-Studio") != "1" {
			writeStudioJSON(w, http.StatusForbidden, map[string]any{"error": "Missing X-Lyn-Studio header"})
			return
		}
		if !ownSite(r) {
			writeStudioJSON(w, http.StatusForbidden, map[string]any{"error": "Cross-site requests to Lyn Studio are not allowed"})
			return
		}
	}
	defer func() {
		if rec := recover(); rec != nil {
			writeStudioJSON(w, http.StatusInternalServerError, map[string]any{"error": mask.Message(fmt.Sprint(rec))})
		}
	}()
	s.handleAPI(w, r, action)
}

// studioPage is studio.html with its placeholder filled. An app mounted under a base path (App.Mount) gets
// the page's own absolute paths (/_lyn/..., the app's /) moved under it: Go apps can be mounted inside another
// router, which the shared page knows nothing of.
func studioPage() string {
	page := renderStudioHTML()
	if base := lyn.BasePath(); base != "" {
		attr := htmlText(base)
		page = strings.NewReplacer(
			"const API = '/_lyn/", "const API = '"+base+"/_lyn/",
			"fetch('/_lyn/rpc'", "fetch('"+base+"/_lyn/rpc'",
			`href="/_lyn/`, `href="`+attr+`/_lyn/`,
			`href="/"`, `href="`+attr+`/"`,
		).Replace(page)
	}
	return page
}

// studioError is an error with the HTTP status the API answers it with.
type studioError struct {
	status int
	msg    string
}

func (e *studioError) Error() string { return e.msg }

func errStatus(status int, msg string) error { return &studioError{status, msg} }

func (s *Studio) handleAPI(w http.ResponseWriter, r *http.Request, action string) {
	var (
		out any
		err error
	)
	ctx := r.Context()
	switch action {
	case "overview":
		out = s.apiOverview(ctx)
	case "routes":
		out = s.apiRoutes()
	case "graph":
		out, err = s.apiGraph()
	case "services":
		out = s.apiServices()
	case "middlewares":
		out = s.apiMiddlewares()
	case "impersonation":
		out = s.apiImpersonation(r)
	case "impersonation/start":
		out, err = s.apiImpersonateStart(w, r)
	case "impersonation/stop":
		out, err = s.apiImpersonateStop(w, r)
	case "env/reveal":
		out, err = s.apiEnvReveal(r)
	case "db/connections":
		out = s.apiDbConnections()
	case "db/tables":
		out, err = s.apiDbTables(r)
	case "db/rows":
		out, err = s.apiDbRows(r)
	case "db/query":
		out, err = s.apiDbQuery(r)
	case "migrations":
		out, err = s.apiMigrations(r)
	case "migrations/run":
		out, err = s.apiMigrationsChange(r, false)
	case "migrations/rollback":
		out, err = s.apiMigrationsChange(r, true)
	case "queue":
		out, err = s.apiQueue(ctx)
	case "queue/work":
		out, err = s.apiQueueWork(r)
	case "queue/retry":
		out, err = s.apiQueueRetry(r)
	case "queue/forget":
		out, err = s.apiQueueForget(r)
	case "cache":
		out = s.apiCache(ctx)
	case "cache/forget":
		out, err = s.apiCacheForget(r)
	case "cache/flush":
		out = map[string]any{"ok": cache.Default().Flush(ctx) == nil}
	case "profiler":
		out = map[string]any{"entries": s.Profiler.Entries()}
	case "profiler/clear":
		s.Profiler.Clear()
		out = map[string]any{"ok": true}
	case "ui/catalog":
		out, err = s.apiUiCatalog(ctx)
	case "ui/remote":
		out, err = s.apiUiRemote(r)
	case "ui/remote/preview":
		out, err = s.apiUiRemotePreview(r)
	case "ui/remote/demo":
		s.apiUiRemoteDemo(w, r)
		return
	case "ui/remote/install":
		out, err = s.apiUiRemoteInstall(r)
	case "ui/add":
		out, err = s.apiUiAdd(r)
	case "ui/crud":
		out, err = s.apiUiCrud(r)
	case "ui/export":
		out, err = s.apiUiExport(r)
	case "ui/install":
		out, err = s.apiUiInstall(r)
	case "diagnostics":
		out = s.apiDiagnostics()
	case "live":
		out = s.apiLive(ctx)
	case "live/send":
		out, err = s.apiLiveSend(r)
	case "schedules":
		out = s.apiSchedules()
	case "schedules/run":
		out, err = s.apiSchedulesRun(r)
	case "mail":
		out = s.apiMail()
	case "mail/message":
		out, err = s.apiMailMessage(r)
	case "mail/clear":
		s.activityStore().ClearMails()
		out = map[string]any{"ok": true}
	case "workflows":
		out, err = s.apiWorkflows(ctx)
	case "workflows/run":
		out, err = s.apiWorkflowsRun(r)
	case "traces":
		out = s.apiTraces()
	case "traces/trace":
		out, err = s.apiTrace(r)
	case "traces/clear":
		trace.ClearRecent()
		out = map[string]any{"ok": true}
	case "queues":
		out = s.apiQueues(ctx)
	case "queues/retry":
		var req struct {
			ID string `json:"id"`
		}
		if err = readJSON(r, &req, 64<<10); err == nil {
			if e := queue.Default.Driver().RetryFailed(ctx, req.ID); e != nil {
				err = errStatus(http.StatusBadRequest, e.Error())
			} else {
				out = map[string]any{"ok": true}
			}
		}
	case "runtime":
		var cacheKeys []string
		if mem, ok := cache.Default().(*cache.MemoryStore); ok {
			cacheKeys = mem.Keys()
		}
		out = map[string]any{"mail": mail.SentHistory(), "cacheKeys": cacheKeys, "channels": broadcast.Default.Stats()}
	}
	if err != nil {
		var se *studioError
		if errors.As(err, &se) {
			writeStudioJSON(w, se.status, map[string]any{"error": mask.Secrets(se.msg)})
		} else {
			writeStudioJSON(w, http.StatusInternalServerError, map[string]any{"error": mask.Message(err.Error())})
		}
		return
	}
	writeStudioJSON(w, http.StatusOK, out)
}

// readJSON decodes the request's JSON body (at most limit bytes) into v. An empty body leaves v as it is.
func readJSON(r *http.Request, v any, limit int64) error {
	body, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil {
		return errStatus(http.StatusBadRequest, "Failed to read the request")
	}
	if int64(len(body)) > limit {
		return errStatus(http.StatusRequestEntityTooLarge, "Request too large")
	}
	return decodeObject(body, v)
}

// decodeObject reads a JSON object into v, a pointer to a struct; an empty body is one without fields. What isn't
// an object is a 400, a field of the wrong type a 422 that names it.
func decodeObject(body []byte, v any) error {
	body = bytes.TrimSpace(body)
	if len(body) == 0 {
		return nil
	}
	if body[0] != '{' {
		return errStatus(http.StatusBadRequest, "Send a JSON object")
	}
	err := json.Unmarshal(body, v)
	if err == nil {
		return nil
	}
	var wrong *json.UnmarshalTypeError
	if errors.As(err, &wrong) {
		field := wrong.Field
		if wrong.Type == reflect.TypeFor[jsonID]() {
			field = "id" // its name in every request: not every Go version fills it in for a type that reads itself
		}
		if field != "" {
			return errStatus(http.StatusUnprocessableEntity, fmt.Sprintf("%q must be %s, not %s", field, jsonKind(wrong.Type), wrong.Value))
		}
	}
	return errStatus(http.StatusBadRequest, "Send a JSON object")
}

// jsonKind is what a field of a Go type is in JSON.
func jsonKind(t reflect.Type) string {
	if t == reflect.TypeFor[jsonID]() {
		return "a number or text"
	}
	switch t.Kind() {
	case reflect.Bool:
		return "true or false"
	case reflect.String:
		return "text"
	case reflect.Slice:
		return "a list"
	case reflect.Map, reflect.Struct:
		return "an object"
	}
	return "a number"
}

// project compiles the project's .lyng files (without writing anything) and remembers how long it took.
func (s *Studio) project() (*compiler.ProjectResult, error) {
	if s.RootDir == "" {
		return nil, errors.New("Studio has no project folder")
	}
	start := time.Now()
	res, err := safeCompileProject(s.RootDir, false)
	if res != nil {
		ms := float64(time.Since(start).Microseconds()) / 1000
		now := time.Now()
		s.compileMu.Lock()
		s.lastCompile = map[string]any{
			"durationMs": ms, "compiledFiles": len(res.Compiled), "totalFiles": len(res.Units),
			"time": now.Format("15:04:05"), "timestamp": float64(now.UnixMilli()) / 1000,
		}
		s.compileMu.Unlock()
	}
	return res, err
}

func (s *Studio) relPath(file string) string {
	if file == "" {
		return ""
	}
	root, err := filepath.Abs(s.RootDir)
	if err != nil {
		return file
	}
	abs := file
	if !filepath.IsAbs(abs) {
		abs = filepath.Join(root, file)
	}
	if rel, err := filepath.Rel(root, abs); err == nil && !strings.HasPrefix(rel, "..") {
		return filepath.ToSlash(rel)
	}
	return file
}

func (s *Studio) apiOverview(ctx context.Context) map[string]any {
	start := time.Now()
	res, _ := s.project()
	refreshMs := float64(time.Since(start).Microseconds()) / 1000
	files, components, interactive := 0, 0, 0
	if res != nil {
		files = len(res.Units)
		js := map[string]bool{}
		for _, cf := range res.Compiled {
			for name := range cf.ComponentJS {
				js[name] = true
			}
		}
		for _, u := range res.Units {
			components += len(u.Components)
		}
		interactive = len(js)
		if interactive > components {
			components = interactive
		}
	}
	entries := s.Profiler.Entries()
	errorsCount := 0
	for _, e := range entries {
		if e.Status >= 500 || e.Error != nil {
			errorsCount++
		}
	}
	conn := s.activeDB()
	tables := []string{}
	var driver any
	connected := false
	if conn != nil {
		driver = string(conn.Dialect)
		// (a database that doesn't answer isn't connected; the next request asks it again)
		ask, cancel := context.WithTimeout(ctx, accountsTimeout)
		if t, err := conn.Tables(ask); err == nil {
			tables, connected = t, true
		}
		cancel()
	}
	navigation := "spa"
	if s.App != nil && !s.App.SPA {
		navigation = "mpa"
	}
	pages, endpoints, fns := 0, 0, 0
	if s.App != nil {
		pages, endpoints, fns = len(s.App.Routes.Pages()), len(s.App.Routes.Endpoints()), len(s.App.Server.All())
	}
	root, _ := filepath.Abs(s.RootDir)
	s.compileMu.Lock()
	last := s.lastCompile
	s.compileMu.Unlock()
	return map[string]any{
		"goVersion":                  runtime.Version(),
		"root":                       root,
		"navigation":                 navigation,
		"filesCount":                 files,
		"componentsCount":            components,
		"interactiveComponentsCount": interactive,
		"staticComponentsCount":      components - interactive,
		"pagesCount":                 pages,
		"endpointsCount":             endpoints,
		"serverFunctionsCount":       fns,
		"dbConnected":                connected,
		"dbDriver":                   driver,
		"tablesCount":                len(tables),
		"recentRequests":             len(entries),
		"recentErrors":               errorsCount,
		"lastCompile":                last,
		"refreshMs":                  refreshMs,
		"env":                        config.PartlyMaskedEnv(),
		"framework":                  portFramework(configOf(s.App)),
		"features":                   studioFeatures(),
		"text":                       studioText(),
		"live":                       live.Default.Stats(), // lyn-go's own
	}
}

func (s *Studio) apiGraph() (any, error) {
	if s.RootDir == "" {
		return &compiler.Graph{Components: []compiler.GraphComponent{}, Contexts: []compiler.GraphContext{}, Problems: []compiler.GraphProblem{}}, nil
	}
	res, err := s.project()
	if res == nil {
		msg := "the project could not be read"
		if err != nil {
			msg = err.Error()
		}
		return nil, errors.New(msg)
	}
	return res.Graph(), nil
}

func paramList(params []lyn.ParamMeta) []map[string]any {
	out := []map[string]any{}
	for _, p := range params {
		out = append(out, map[string]any{"name": p.Name, "type": p.Type, "optional": p.Optional})
	}
	return out
}

// fnSites finds the line each server function is declared on and the files that call it, by its full name
// ("my-app/ui/pages.SaveName"), which is also its name on /_lyn/rpc.
func (s *Studio) fnSites() (lines map[string]int, callers map[string][]string) {
	lines, callers = map[string]int{}, map[string][]string{}
	res, _ := s.project()
	if res == nil {
		return
	}
	for _, fn := range res.RPCFuncs {
		if fn.Unit != nil && fn.FuncDecl != nil && fn.Unit.Fset != nil {
			lines[fn.FQN] = fn.Unit.Fset.Position(fn.FuncDecl.Pos()).Line
		}
	}
	for _, cf := range res.Compiled {
		for fqn := range cf.ServerCalls {
			callers[fqn] = append(callers[fqn], s.relPath(cf.SourceFile))
		}
	}
	for k := range callers {
		sort.Strings(callers[k])
		callers[k] = sortedUnique(callers[k])
	}
	return
}

func sortedUnique(in []string) []string {
	out := []string{}
	for i, v := range in {
		if i == 0 || in[i-1] != v {
			out = append(out, v)
		}
	}
	return out
}

func (s *Studio) apiRoutes() map[string]any {
	pages, endpoints, fns := []map[string]any{}, []map[string]any{}, []map[string]any{}
	if s.App == nil {
		return map[string]any{"pages": pages, "endpoints": endpoints, "serverFunctions": fns}
	}
	for _, p := range s.App.Routes.Pages() {
		layouts := p.Layouts
		if layouts == nil {
			layouts = []string{}
		}
		pages = append(pages, map[string]any{
			"method": "GET", "path": p.Pattern, "component": p.Component, "layouts": layouts,
			"attributes": DirectiveBadges(p.Auth, p.RateLimit, p.Middleware, nil, p.Permissions),
		})
	}
	for _, ep := range s.App.Routes.Endpoints() {
		endpoints = append(endpoints, map[string]any{
			"method": ep.Method, "path": ep.Pattern, "function": ep.Name, "params": paramList(ep.Params),
			"attributes": DirectiveBadges(ep.Auth, ep.RateLimit, ep.Middleware, ep.Admin, ep.Permissions),
		})
	}
	lines, callers := s.fnSites()
	for _, fn := range s.App.Server.All() {
		sig := make([]string, 0, len(fn.Params))
		for _, p := range fn.Params {
			sig = append(sig, p.Name+" "+p.Type)
		}
		c := callers[fn.Name]
		if c == nil {
			c = []string{}
		}
		fns = append(fns, map[string]any{
			"function": fn.Name, "path": s.relPath(fn.SourceFile), "line": lines[fn.Name], "callers": c,
			"params": paramList(fn.Params), "signature": fn.Name + "(" + strings.Join(sig, ", ") + ")",
			"attributes": DirectiveBadges(fn.Auth, fn.RateLimit, fn.Middleware, fn.Admin, fn.Permissions),
		})
	}
	return map[string]any{"pages": pages, "endpoints": endpoints, "serverFunctions": fns}
}

func (s *Studio) apiServices() map[string]any {
	services := []map[string]any{}
	for _, sv := range service.Services() {
		prefixes := sv.Prefixes
		if prefixes == nil {
			prefixes = []string{}
		}
		urls := sv.URLs
		if len(urls) == 0 && sv.URL != "" {
			urls = []string{sv.URL}
		}
		timeout := sv.Timeout
		if timeout == 0 {
			timeout = 10 * time.Second
		}
		replicas := sv.Replicas
		if replicas == 0 {
			replicas = len(urls)
		}
		shown := make([]string, len(urls)) // (never null), without the password a URL may carry
		for i, u := range urls {
			shown[i] = config.MaskCredentials(u)
		}
		services = append(services, map[string]any{
			"name": sv.Name, "url": config.MaskCredentials(sv.URL), "urls": shown, "replicas": replicas, "prefixes": prefixes,
			"timeoutSeconds": timeout.Seconds(), "retries": sv.Retries, "signed": sv.Signed,
		})
	}
	return map[string]any{"self": service.SelfName(), "services": services}
}

func hasAuthBadge(badges []string) bool {
	for _, b := range badges {
		if strings.HasPrefix(b, "//lyn:auth") {
			return true
		}
	}
	return false
}

func (s *Studio) apiMiddlewares() map[string]any {
	global := []string{}
	routes := []map[string]any{}
	if s.App != nil {
		global = s.App.MiddlewareNames()
		for _, p := range s.App.Routes.Pages() {
			b := DirectiveBadges(p.Auth, p.RateLimit, p.Middleware, nil, p.Permissions)
			routes = append(routes, map[string]any{"kind": "page", "method": "GET", "target": p.Pattern, "symbol": p.Component, "middlewares": b, "protected": hasAuthBadge(b)})
		}
		for _, ep := range s.App.Routes.Endpoints() {
			b := DirectiveBadges(ep.Auth, ep.RateLimit, ep.Middleware, nil, ep.Permissions)
			routes = append(routes, map[string]any{"kind": "endpoint", "method": ep.Method, "target": ep.Pattern, "symbol": ep.Name, "middlewares": b, "protected": hasAuthBadge(b)})
		}
		for _, fn := range s.App.Server.All() {
			b := DirectiveBadges(fn.Auth, fn.RateLimit, fn.Middleware, nil, fn.Permissions)
			routes = append(routes, map[string]any{"kind": "rpc", "method": "RPC", "target": fn.Name + "()", "symbol": fn.Name, "middlewares": b, "protected": hasAuthBadge(b)})
		}
	}
	return map[string]any{"global": global, "builtin": builtinMiddlewares(), "routes": routes}
}

// userMap is how Studio shows a user: id, name, email and role (never the password hash).
func userMap(u *auth.User) map[string]any {
	if u == nil {
		return nil
	}
	return map[string]any{"id": u.ID, "name": u.Name, "email": u.Email, "role": u.Role}
}

func (s *Studio) requestUser(r *http.Request) (map[string]any, bool) {
	if s.Auth == nil {
		return nil, false
	}
	return userMap(s.Auth.User(r)), s.isImpersonating(r)
}

// isImpersonating reports whether r's own session impersonates somebody (or the legacy process-global
// override, which Studio no longer sets, is on).
func (s *Studio) isImpersonating(r *http.Request) bool {
	if s.Auth == nil {
		return false
	}
	return s.sessionValue(r, "impersonated_user_id") != "" || s.Auth.ImpersonatedUser() != nil
}

func (s *Studio) sessionValue(r *http.Request, key string) string {
	if s.Auth == nil || s.Auth.Sessions == nil {
		return ""
	}
	sess := s.Auth.Sessions.Lookup(r)
	if sess == nil {
		return ""
	}
	v, _ := sess.GetValue(key)
	str, _ := v.(string)
	return str
}

// impersonatorID is the id of the account r's session signed in as when it is impersonating another one, or nil.
func (s *Studio) impersonatorID(r *http.Request) any {
	if !s.isImpersonating(r) {
		return nil
	}
	return nullIfEmpty(s.sessionValue(r, "auth_user_id"))
}

// accounts lists up to limit users to impersonate: the auth provider's, else the database's users table.
func (s *Studio) accounts(ctx context.Context, limit int) []*auth.User {
	if s.Auth != nil && s.Auth.Provider != nil {
		users, _ := s.Auth.Provider.ListUsers()
		return users[:min(limit, len(users))]
	}
	return s.tableUsers(ctx, func(q *db.Query) *db.Query { return q.Limit(limit) })
}

// tableUsers returns the accounts of the database's users table that which selects.
func (s *Studio) tableUsers(ctx context.Context, which func(*db.Query) *db.Query) (users []*auth.User) {
	conn := s.activeDB()
	if conn == nil || !s.hasTable(ctx, conn, "users") {
		return nil
	}
	rows, _ := which(conn.Table("users")).Get(ctx)
	for _, row := range rows {
		u := userFromRow(row)
		u.PasswordHash = ""
		users = append(users, u)
	}
	return users
}

func (s *Studio) apiImpersonation(r *http.Request) map[string]any {
	current, _ := s.requestUser(r)
	accounts := []map[string]any{}
	for _, u := range s.accounts(r.Context(), 50) {
		accounts = append(accounts, userMap(u))
	}
	return map[string]any{
		"currentUser": current, "isImpersonating": s.isImpersonating(r), "impersonatorId": s.impersonatorID(r),
		"accounts": accounts,
	}
}

func (s *Studio) apiImpersonateStart(w http.ResponseWriter, r *http.Request) (any, error) {
	var req struct {
		ID    jsonID `json:"id"`
		Email string `json:"email"`
	}
	if err := readJSON(r, &req, 64<<10); err != nil {
		return nil, err
	}
	id := string(req.ID)
	email := strings.TrimSpace(req.Email)
	if id == "" && email == "" {
		return nil, errStatus(http.StatusBadRequest, "Specify an account id or email to impersonate")
	}
	if s.Auth == nil {
		return nil, errStatus(http.StatusBadRequest, "No auth manager configured")
	}
	var target *auth.User
	if s.Auth.Provider != nil {
		if id != "" {
			target, _ = s.Auth.Provider.FindByID(id)
		} else {
			target, _ = s.Auth.Provider.FindByEmail(email)
		}
	} else {
		// asked for by its id or address: a list of the first accounts may not have it
		column, value := "id", id
		if id == "" {
			column, value = "email", email
		}
		for _, u := range append(s.tableUsers(r.Context(), func(q *db.Query) *db.Query { return q.WhereEq(column, value).Limit(1) }), s.accounts(r.Context(), 1000)...) {
			if (id != "" && u.ID == id) || (id == "" && strings.EqualFold(u.Email, email)) {
				target = u
				break
			}
		}
	}
	if target == nil {
		return nil, errStatus(http.StatusNotFound, "User not found")
	}
	// Per-session impersonation: only the developer's own browser session is affected.
	s.Auth.ImpersonateSession(w, r, target)
	return map[string]any{"ok": true, "currentUser": userMap(target), "isImpersonating": true, "impersonatorId": s.impersonatorID(r)}, nil
}

func (s *Studio) apiImpersonateStop(w http.ResponseWriter, r *http.Request) (any, error) {
	var current map[string]any
	if s.Auth != nil {
		if !s.isImpersonating(r) && s.Auth.Sessions != nil {
			s.Auth.Logout(w, r) // the button is "Stop Impersonating / Sign Out": nothing to stop, so sign out
		}
		s.Auth.StopImpersonatingSession(w, r)
		s.Auth.StopImpersonating() // clear any legacy process-global override too
		// The sessions' store may refuse the change. (An answer that carries the session in a cookie has it by now.)
		r = r.WithContext(lyn.WithHTTP(r.Context(), w, r))
		if s.isImpersonating(r) {
			return nil, errStatus(http.StatusServiceUnavailable, "The impersonation couldn't be stopped: the session can't be saved right now. The terminal has the details.")
		}
		current = userMap(s.Auth.User(r))
	}
	return map[string]any{"ok": true, "currentUser": current, "isImpersonating": false, "impersonatorId": nil}, nil
}

func (s *Studio) apiEnvReveal(r *http.Request) (any, error) {
	// A secret's full value: a POST from Studio's own page only, and only values loaded from .env files,
	// never the rest of the process environment.
	var req struct {
		Key string `json:"key"`
	}
	if err := readJSON(r, &req, 64<<10); err != nil {
		return nil, err
	}
	v, ok := "", false
	if req.Key != "" {
		v, ok = config.LoadedEnv(req.Key)
	}
	if !ok {
		return nil, errStatus(http.StatusNotFound, "Unknown .env variable")
	}
	return map[string]any{"key": req.Key, "value": v}, nil
}

func (s *Studio) activeDB() *db.Connection {
	if s.DB != nil {
		return s.DB
	}
	return defaultDB()
}

var errNoDB = errStatus(http.StatusBadRequest, "Database is not connected")

func (s *Studio) apiDbTables(r *http.Request) (any, error) {
	ctx := r.Context()
	conn, isDefault, err := s.connection(ctx, r.URL.Query().Get("connection"))
	if err != nil {
		return nil, err
	}
	if conn == nil {
		return map[string]any{"connected": false, "tables": []any{}}, nil
	}
	names, err := conn.Tables(ctx)
	if err != nil {
		return nil, err
	}
	tables := []map[string]any{}
	for _, name := range names {
		table := map[string]any{"name": name, "rows": nil, "columns": []map[string]any{}}
		var err error
		if isDefault { // (another one may be a reporting database with tables of billions)
			var n int64
			if n, err = countRows(ctx, conn, name); err == nil {
				table["rows"] = n
			}
		}
		if err == nil {
			var cols []db.ColumnInfo
			cols, err = conn.Columns(ctx, name)
			table["columns"] = shownColumns(cols)
		}
		if err != nil {
			// One table that can't be read (no permission, a missing extension) doesn't hide the others
			table["rows"], table["error"] = nil, mask.Message(err.Error())
		}
		tables = append(tables, table)
	}
	return map[string]any{"connected": true, "driver": string(conn.Dialect), "tables": tables}, nil
}

// connection is the app's connection with this name, "" for the default one; nil when the app has no default. Any other
// name must be one that db/connections lists.
func (s *Studio) connection(ctx context.Context, name string) (conn *db.Connection, isDefault bool, err error) {
	def, list := s.connections()
	if name == "" || def != nil && name == *def {
		return s.activeDB(), true, nil
	}
	if !slices.ContainsFunc(list, func(c db.ConnectionInfo) bool { return c.Name == name }) {
		return nil, false, errStatus(http.StatusNotFound, fmt.Sprintf("No connection is called \"%s\"", mask.Cut(mask.UTF8(name), 100)))
	}
	if conn = db.Get(name); conn == nil {
		return nil, false, fmt.Errorf("the connection %q can't be opened: is its driver linked into the app?", name)
	}
	ctx, cancel := context.WithTimeout(ctx, storeTimeout)
	defer cancel()
	if err = conn.DB.PingContext(ctx); err != nil {
		return nil, false, fmt.Errorf("the connection %q can't be opened: %w", name, err)
	}
	return conn, false, nil
}

// connections lists the app's connections, the one Studio uses without a name first, without opening any.
func (s *Studio) connections() (def *string, list []db.ConnectionInfo) {
	list = db.Connections()
	if s.DB == nil {
		if len(list) > 0 && list[0].Name == "default" {
			def = &list[0].Name
		}
		return def, list
	}
	own := db.ConnectionInfo{Name: s.DB.Name, Driver: string(s.DB.Dialect)}
	if own.Name == "" {
		own.Name = "default"
	}
	list = slices.DeleteFunc(list, func(c db.ConnectionInfo) bool { return c.Name == own.Name })
	return &own.Name, append([]db.ConnectionInfo{own}, list...)
}

func (s *Studio) apiDbConnections() any {
	def, list := s.connections()
	out := []map[string]any{}
	for _, c := range list {
		out = append(out, map[string]any{"name": mask.UTF8(c.Name), "driver": nullIfEmpty(c.Driver)})
	}
	return map[string]any{"default": def, "connections": out}
}

func (s *Studio) hasTable(ctx context.Context, conn *db.Connection, table string) bool {
	names, err := conn.Tables(ctx)
	if err != nil {
		return false
	}
	for _, n := range names {
		if n == table {
			return true
		}
	}
	return false
}

// countRows and readRows take a table's exact name, as the database lists it: one with a dash, a quote or a space
// is as good a table as any other, though the query builder only takes plain names.
func countRows(ctx context.Context, conn *db.Connection, table string) (int64, error) {
	rows, err := conn.QueryRows(ctx, "SELECT COUNT(*) AS cnt FROM "+conn.QuoteName(table))
	if err != nil || len(rows) == 0 {
		return 0, err
	}
	n, _ := strconv.ParseInt(fmt.Sprint(rows[0]["cnt"]), 10, 64)
	return n, nil
}

func readRows(ctx context.Context, conn *db.Connection, table string, limit, offset int) ([]map[string]any, error) {
	paging := fmt.Sprintf(" LIMIT %d OFFSET %d", limit, offset)
	if conn.Dialect == db.DialectSQLServer {
		paging = fmt.Sprintf(" ORDER BY (SELECT NULL) OFFSET %d ROWS FETCH NEXT %d ROWS ONLY", offset, limit)
	}
	return conn.QueryRows(ctx, "SELECT * FROM "+conn.QuoteName(table)+paging)
}

// shownRows makes database values ones a page can show as they are. JSON has no Infinity or NaN, and JavaScript
// rounds an integer beyond 2^53: both go as text. Bytes that aren't text go as text that says so.
func shownRows(rows []map[string]any) []map[string]any {
	out := make([]map[string]any, len(rows)) // (never null)
	for i, row := range rows {
		shown := make(map[string]any, len(row))
		for col, v := range row {
			switch n := v.(type) {
			case float64:
				if math.IsInf(n, 0) || math.IsNaN(n) {
					v = strings.TrimPrefix(strconv.FormatFloat(n, 'g', -1, 64), "+")
				}
			case float32:
				if f := float64(n); math.IsInf(f, 0) || math.IsNaN(f) {
					v = strings.TrimPrefix(strconv.FormatFloat(f, 'g', -1, 64), "+")
				}
			case int64:
				if n > jsonx.MaxSafeInteger || n < -jsonx.MaxSafeInteger {
					v = strconv.FormatInt(n, 10)
				}
			case uint64:
				if n > jsonx.MaxSafeInteger {
					v = strconv.FormatUint(n, 10)
				}
			case string:
				if !utf8.ValidString(n) {
					v = binaryText(n)
				}
			}
			shown[col] = v
		}
		out[i] = shown
	}
	return out
}

// binaryText says that a value is binary and shows how it starts.
func binaryText(b string) string {
	digits := strconv.Itoa(len(b))
	for i := len(digits) - 3; i > 0; i -= 3 {
		digits = digits[:i] + "," + digits[i:]
	}
	text := "binary, " + digits + " bytes: 0x" + hex.EncodeToString([]byte(b[:min(len(b), 32)]))
	if len(b) > 32 {
		text += "..."
	}
	return text
}

func (s *Studio) apiDbRows(r *http.Request) (any, error) {
	ctx := r.Context()
	q := r.URL.Query()
	conn, _, err := s.connection(ctx, q.Get("connection"))
	if err != nil {
		return nil, err
	}
	if conn == nil {
		return nil, errNoDB
	}
	table := q.Get("table")
	names, err := conn.Tables(ctx)
	if err != nil {
		return nil, err
	}
	if !slices.Contains(names, table) {
		return nil, errStatus(http.StatusNotFound, "Unknown table")
	}
	page, _ := strconv.Atoi(q.Get("page"))
	if page < 1 {
		page = 1
	}
	perPage, _ := strconv.Atoi(q.Get("perPage"))
	if perPage < 1 {
		perPage = 25
	}
	if perPage > 100 {
		perPage = 100
	}
	total, err := countRows(ctx, conn, table)
	if err != nil {
		return nil, err
	}
	lastPage := int((total + int64(perPage) - 1) / int64(perPage))
	if lastPage < 1 {
		lastPage = 1
	}
	page = min(page, math.MaxInt/perPage) // (?page=9223372036854775807 would overflow the offset)
	items, err := readRows(ctx, conn, table, perPage, (page-1)*perPage)
	if err != nil {
		return nil, err
	}
	cols, _ := conn.Columns(ctx, table)
	from, to := 0, 0
	if len(items) > 0 {
		from = (page-1)*perPage + 1
		to = from + len(items) - 1
	}
	return map[string]any{
		"items": shownRows(items), "total": total, "page": page, "perPage": perPage, "lastPage": lastPage,
		"hasMore": page < lastPage, "from": from, "to": to, "columns": shownColumns(cols),
	}, nil
}

// shownColumns describes a table's columns the way every Lyn port does.
func shownColumns(cols []db.ColumnInfo) []map[string]any {
	out := make([]map[string]any, len(cols)) // (never null)
	for i, c := range cols {
		out[i] = map[string]any{"name": c.Name, "type": c.Type, "nullable": c.Nullable, "default": c.Default, "pk": c.PrimaryKey}
	}
	return out
}

// maxSQLRows is how many rows of a SELECT the SQL Runner returns (count says how many there were).
const maxSQLRows = 200

// sqlReadLimit and sqlWriteLimit are how long a statement in the SQL Runner may take: an endless one
// (WITH RECURSIVE without an end) would keep a connection and a processor of the app busy.
var (
	sqlReadLimit  = 10 * time.Second
	sqlWriteLimit = time.Minute
)

// limited runs a statement of the SQL Runner and says so when the limit stopped it.
func limited(ctx context.Context, limit time.Duration, run func(ctx context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	err := run(ctx)
	switch {
	case err == nil:
		return nil
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return errStatus(http.StatusUnprocessableEntity, fmt.Sprintf("The statement was stopped: it took longer than %v", limit))
	}
	return errStatus(http.StatusInternalServerError, mask.Message(err.Error()))
}

func (s *Studio) apiDbQuery(r *http.Request) (any, error) {
	var req struct {
		SQL        string `json:"sql"`
		AllowWrite bool   `json:"allowWrite"`
		Connection string `json:"connection"`
	}
	if err := readJSON(r, &req, 1<<20); err != nil {
		return nil, err
	}
	conn, _, err := s.connection(r.Context(), req.Connection)
	if err != nil {
		return nil, err
	}
	if conn == nil {
		return nil, errNoDB
	}
	sqlText := strings.TrimSpace(req.SQL)
	if sqlText == "" {
		return nil, errStatus(http.StatusBadRequest, "SQL query is required")
	}
	ctx := r.Context()
	stmt, problem := checkReadOnlySQL(conn.Dialect, sqlText)
	if problem != nil {
		if !req.AllowWrite {
			return nil, errStatus(http.StatusForbidden, "Not run, because "+problem.Error()+`. To run it anyway, enable "Allow write queries"`)
		}
		start := time.Now()
		var res sql.Result
		var leftOpen bool
		err := limited(ctx, sqlWriteLimit, func(ctx context.Context) (err error) {
			res, leftOpen, err = conn.ExecTyped(ctx, sqlText)
			return err
		})
		ms := float64(time.Since(start).Microseconds()) / 1000
		if err != nil {
			return nil, err
		}
		if leftOpen {
			return nil, errStatus(http.StatusUnprocessableEntity, "This began a transaction and didn't end it, so what it did since then was rolled back")
		}
		var affected any
		if n, err := res.RowsAffected(); err == nil {
			affected = n
		}
		return map[string]any{"type": "statement", "affected": affected, "durationMs": ms}, nil
	}
	start := time.Now()
	var rows []map[string]any
	var count int
	err = limited(ctx, sqlReadLimit, func(ctx context.Context) (err error) {
		rows, count, err = runReadOnlyQuery(ctx, conn, stmt)
		return err
	})
	ms := float64(time.Since(start).Microseconds()) / 1000
	if err != nil {
		return nil, err
	}
	return map[string]any{"type": "select", "rows": shownRows(rows), "count": count, "durationMs": ms}, nil
}

// migrator is the migrations of a connection, nil without one. runnable is false for a connection other than the default
// one when migrations are written in Go: such a function may use db.Table or db.Default, and the server can't make
// another connection stand in for the default without the requests that run at the same time getting it too. Files of
// SQL only ever go to the chosen connection.
func (s *Studio) migrator(ctx context.Context, name string) (m *db.Migrator, runnable bool, err error) {
	conn, isDefault, err := s.connection(ctx, name)
	if err != nil {
		return nil, false, err
	}
	if s.Migrator != nil && isDefault {
		return s.Migrator, true, nil
	}
	if conn == nil {
		return nil, false, nil
	}
	m = db.DefaultMigrator(conn)
	if s.Migrator != nil {
		m = db.NewMigrator(conn, s.Migrator.Dir, s.Migrator.Migrations...)
	}
	if !filepath.IsAbs(m.Dir) && s.RootDir != "" {
		m.Dir = filepath.Join(s.RootDir, m.Dir)
	}
	inGo := slices.ContainsFunc(m.Migrations, func(one db.Migration) bool { return one.Up != nil || one.Down != nil })
	return m, isDefault || !inGo, nil
}

func migrationRows(st []db.MigrationStatus) []map[string]any {
	out := []map[string]any{}
	for _, m := range st {
		status := "pending"
		var batch, ranAt any
		if m.Applied {
			status, batch = "ran", m.Batch
			if m.RanAt != "" {
				ranAt = m.RanAt
			}
		}
		out = append(out, map[string]any{"migration": m.Name, "status": status, "batch": batch, "ran_at": ranAt})
	}
	return out
}

func (s *Studio) apiMigrations(r *http.Request) (any, error) {
	ctx := r.Context()
	m, runnable, err := s.migrator(ctx, r.URL.Query().Get("connection"))
	if err != nil {
		return nil, err
	}
	if m == nil {
		return map[string]any{"connected": false, "migrations": []any{}}, nil
	}
	st, err := m.Status(ctx)
	if err != nil {
		return nil, err
	}
	dir, _ := filepath.Abs(m.Dir)
	return map[string]any{"connected": true, "directory": dir, "runnable": runnable, "migrations": migrationRows(st)}, nil
}

func (s *Studio) apiMigrationsChange(r *http.Request, rollback bool) (any, error) {
	var req struct {
		Connection string `json:"connection"`
	}
	if err := readJSON(r, &req, 64<<10); err != nil {
		return nil, err
	}
	ctx := r.Context()
	m, runnable, err := s.migrator(ctx, req.Connection)
	if err != nil {
		return nil, err
	}
	if m == nil {
		return nil, errNoDB
	}
	if !runnable {
		return nil, errStatus(http.StatusUnprocessableEntity, "This app's migrations run on the default connection only")
	}
	s.changeMu.Lock()
	defer s.changeMu.Unlock()
	var names []string
	key := "applied"
	if rollback {
		key = "rolledBack"
		names, err = m.Rollback(context.WithoutCancel(ctx), 1)
	} else {
		names, err = m.Migrate(context.WithoutCancel(ctx))
	}
	if err != nil {
		return nil, err
	}
	if names == nil {
		names = []string{}
	}
	st, err := m.Status(ctx)
	if err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, key: names, "migrations": migrationRows(st)}, nil
}

// apiQueues is lyn-go's own: the queue with the workflows and schedules, as the types of those packages.
func (s *Studio) apiQueues(ctx context.Context) any {
	pending, _ := queue.Default.Driver().Pending(ctx)
	failed, _ := queue.Default.Driver().Failed(ctx)
	failed = slices.Clone(failed)
	for i := range failed {
		failed[i].Error = mask.Secrets(failed[i].Error)
	}
	progress := queue.Default.AllProgress()
	for i := range progress {
		progress[i].Message, progress[i].Error = mask.Secrets(progress[i].Message), mask.Secrets(progress[i].Error)
	}
	runs, _ := workflow.Default.RecentRuns(ctx, workflowRuns)
	for i := range runs {
		runs[i].Error = mask.Message(runs[i].Error)
	}
	tasks := []map[string]any{}
	for _, t := range schedule.Default.Tasks() {
		at, failed := t.Last() // (the fields themselves change while the task runs)
		tasks = append(tasks, map[string]any{
			"Name": t.Name, "Description": t.Description, "Expr": t.Expr, "NoOverlap": t.NoOverlap, "Location": t.Location,
			"LastRun": at, "LastError": mask.Message(failed),
		})
	}
	return map[string]any{
		"stats": queue.Default.Stats(ctx), "progress": progress, "pending": pending, "failed": failed,
		"schedules": tasks, "scheduled": tasks, "workflows": runs,
	}
}

func queueName(q string) string {
	if q == "" {
		return "default"
	}
	return q
}

func (s *Studio) queueStats(ctx context.Context) map[string]any {
	st := queue.Default.Stats(ctx)
	queues := map[string]int{}
	if pending, err := queue.Default.Driver().Pending(ctx); err == nil {
		for _, env := range pending {
			queues[queueName(env.Queue)]++
		}
	}
	return map[string]any{"pending": st.Pending, "delayed": st.Delayed, "reserved": st.Reserved, "failed": st.Failed, "queues": queues}
}

// unixOf is the first of the times that is set, in seconds since the epoch; 0 without one.
func unixOf(times ...time.Time) int64 {
	for _, t := range times {
		if !t.IsZero() {
			return t.Unix()
		}
	}
	return 0
}

// unixOrNil is a time as the queue tab reads it: seconds since the epoch.
func unixOrNil(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.Unix()
}

// failedJobNumber is the id of a failed job in Studio. lyn-go's job ids are strings ("job_1f..."), and Studio's
// page sends the id back as a number, so a failed job gets one made from its id; queue/retry and queue/forget
// take either.
func failedJobNumber(id string) int64 {
	sum := sha256.Sum256([]byte(id))
	return int64(binary.BigEndian.Uint64(sum[:8]) >> 11) // 53 bits: exact as a JavaScript number
}

// failedJobID is the queue's id of the failed job that a request names by number or by id.
func failedJobID(ctx context.Context, drv queue.Driver, id string) string {
	if n, err := strconv.ParseInt(id, 10, 64); err == nil {
		if failed, err := drv.Failed(ctx); err == nil {
			for _, f := range failed {
				if failedJobNumber(f.ID) == n {
					return f.ID
				}
			}
		}
	}
	return id
}

func payloadOf(raw json.RawMessage) any {
	var v any
	if len(raw) > 0 && json.Unmarshal(raw, &v) == nil {
		return v
	}
	return string(raw)
}

func (s *Studio) apiQueue(ctx context.Context) (any, error) {
	drv := queue.Default.Driver()
	pending, err := drv.Pending(ctx)
	if err != nil {
		return nil, err
	}
	failed, err := drv.Failed(ctx)
	if err != nil {
		return nil, err
	}
	jobs := []map[string]any{}
	for i, env := range pending {
		if i == 50 {
			break
		}
		jobs = append(jobs, map[string]any{
			"id": env.ID, "queue": queueName(env.Queue), "name": env.Name, "payload": payloadOf(env.Payload),
			"attempts": env.Attempts, "maxAttempts": env.MaxTries, "priority": env.Priority,
			"availableAt": unixOf(env.AvailableAt, env.CreatedAt), "reservedAt": unixOrNil(env.ReservedAt),
			"reservedBy": nullIfEmpty(env.ReservedBy), "uniqueKey": nullIfEmpty(env.UniqueKey), "lastError": nil,
			"createdAt": unixOf(env.CreatedAt, env.AvailableAt),
		})
	}
	// The newest, in whatever order the driver has them
	failed = slices.Clone(failed)
	slices.SortStableFunc(failed, func(a, b queue.FailedJob) int { return b.FailedAt.Compare(a.FailedAt) })
	failedOut := []map[string]any{}
	for _, f := range failed[:min(len(failed), 50)] {
		failedOut = append(failedOut, map[string]any{
			"id": failedJobNumber(f.ID), "jobId": f.ID, "queue": queueName(f.Queue), "name": f.Name,
			"payload":         string(f.Payload), // the page shows it as it is stored
			"exception_class": "error", "error_message": mask.Secrets(f.Error), "attempts": f.Attempts,
			"trace":     nil, // (a Go error doesn't say where it was made)
			"failed_at": unixOf(f.FailedAt),
		})
	}
	names := map[string][2]string{} // of jobs whose progress was reported from outside the job
	for _, env := range pending {
		names[env.ID] = [2]string{queueName(env.Queue), env.Name}
	}
	for _, f := range failed {
		names[f.ID] = [2]string{queueName(f.Queue), f.Name}
	}
	progress := []map[string]any{}
	all := queue.Default.AllProgress()
	sort.Slice(all, func(i, j int) bool { return all[i].UpdatedAt.After(all[j].UpdatedAt) })
	for i, p := range all {
		if i == 25 {
			break
		}
		n := names[p.JobID]
		if p.Name != "" {
			n = [2]string{queueName(p.Queue), p.Name}
		}
		progress = append(progress, map[string]any{
			"jobId": p.JobID, "queue": n[0], "name": n[1], "status": p.Status,
			"progress": p.Progress, "message": mask.Secrets(p.Message), "result": shownResult(p.Result), "error": nullIfEmpty(mask.Secrets(p.Error)),
			"updatedAt": unixOf(p.UpdatedAt),
		})
	}
	return map[string]any{
		"connected": true, "initialized": true, "driver": fmt.Sprintf("%T", drv),
		"stats": s.queueStats(ctx), "jobs": jobs, "failed": failedOut, "progress": progress,
	}, nil
}

// shownResult is what a job reported as its result; text that says so when it can't be sent as JSON.
func shownResult(v any) any {
	raw, err := json.Marshal(v)
	if err != nil {
		return "not shown: " + mask.Message(err.Error())
	}
	return json.RawMessage(raw)
}

func (s *Studio) apiQueueWork(r *http.Request) (any, error) {
	var req struct {
		Queue   string `json:"queue"`
		MaxJobs int    `json:"maxJobs"`
	}
	if err := readJSON(r, &req, 64<<10); err != nil {
		return nil, err
	}
	ctx := trace.Quiet(context.WithoutCancel(r.Context()), false) // the jobs are the app's own
	maxJobs := req.MaxJobs
	if maxJobs <= 0 {
		maxJobs = 25
	}
	if maxJobs > 100 {
		maxJobs = 100
	}
	var names []string
	for _, q := range strings.Split(req.Queue, ",") {
		if q = strings.TrimSpace(q); q != "" {
			names = append(names, q)
		}
	}
	if len(names) == 0 {
		for q := range s.queueStats(ctx)["queues"].(map[string]int) {
			names = append(names, q)
		}
		sort.Strings(names)
		if len(names) == 0 {
			names = []string{"default"}
		}
	}
	processed := 0
	for processed < maxJobs {
		ran := false
		for _, q := range names {
			if processed >= maxJobs {
				break
			}
			ok, err := queue.Default.ProcessNext(ctx, q)
			if ok { // (its error is the job's)
				processed++
				ran = true
			} else if err != nil {
				return nil, err
			}
		}
		if !ran {
			break
		}
	}
	return map[string]any{"ok": true, "processed": processed, "stats": s.queueStats(ctx)}, nil
}

// idOrAll is a request naming one item by id (a number or a string) or all of them.
type idOrAll struct {
	ID  jsonID `json:"id"`
	All bool   `json:"all"`
}

// jsonID is an id sent as JSON, a number or a text, as text (see idText); "" for null.
type jsonID string

func (id *jsonID) UnmarshalJSON(raw []byte) error {
	if kind := map[byte]string{'{': "object", '[': "array", 't': "bool", 'f': "bool"}[raw[0]]; kind != "" {
		return &json.UnmarshalTypeError{Value: kind, Type: reflect.TypeFor[jsonID]()}
	}
	*id = jsonID(idText(raw))
	return nil
}

// idText is an id sent as JSON, a number or a string, as text, digit for digit; "" for anything else.
func idText(raw json.RawMessage) string {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	_ = dec.Decode(&v)
	switch id := v.(type) {
	case string:
		return strings.TrimSpace(id)
	case json.Number:
		if _, err := id.Int64(); err != nil {
			if f, err := id.Float64(); err == nil {
				return strconv.FormatFloat(f, 'f', -1, 64) // 1e6 is 1000000
			}
		}
		return id.String()
	}
	return ""
}

func (s *Studio) apiQueueRetry(r *http.Request) (any, error) {
	var req idOrAll
	if err := readJSON(r, &req, 64<<10); err != nil {
		return nil, err
	}
	ctx := r.Context()
	drv := queue.Default.Driver()
	if req.All {
		failed, err := drv.Failed(ctx)
		if err != nil {
			return nil, err
		}
		n := 0
		for _, f := range failed {
			if drv.RetryFailed(ctx, f.ID) == nil {
				n++
			}
		}
		return map[string]any{"ok": true, "retried": n, "stats": s.queueStats(ctx)}, nil
	}
	id := string(req.ID)
	if id == "" {
		return nil, errStatus(http.StatusBadRequest, "Specify a failed job id or all=true")
	}
	id = failedJobID(ctx, drv, id)
	if err := drv.RetryFailed(ctx, id); err != nil {
		if failed, listErr := drv.Failed(ctx); listErr == nil && !slices.ContainsFunc(failed, func(f queue.FailedJob) bool { return f.ID == id }) {
			return nil, errStatus(http.StatusNotFound, err.Error())
		}
		return nil, err // (it is there, or the queue's database doesn't answer)
	}
	return map[string]any{"ok": true, "retried": 1, "jobId": id, "stats": s.queueStats(ctx)}, nil
}

func (s *Studio) apiQueueForget(r *http.Request) (any, error) {
	var req idOrAll
	if err := readJSON(r, &req, 64<<10); err != nil {
		return nil, err
	}
	ctx := r.Context()
	if req.All {
		n, err := queue.Default.FlushFailed(ctx)
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "removed": n, "stats": s.queueStats(ctx)}, nil
	}
	id := string(req.ID)
	if id == "" {
		return nil, errStatus(http.StatusBadRequest, "Specify a failed job id or all=true")
	}
	ok, err := queue.Default.ForgetFailed(ctx, failedJobID(ctx, queue.Default.Driver(), id))
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errStatus(http.StatusNotFound, fmt.Sprintf("There is no failed job %s: it was retried or removed already", id))
	}
	return map[string]any{"ok": true, "removed": 1, "stats": s.queueStats(ctx)}, nil
}

// apiCache lists the cache's keys, never its values: those may be what one visitor saw.
func (s *Studio) apiCache(ctx context.Context) map[string]any {
	store := cache.Default()
	name := fmt.Sprintf("%T", store)
	if i := strings.LastIndex(name, "."); i >= 0 {
		name = name[i+1:]
	}
	out := map[string]any{"store": name, "listed": false, "entries": []cache.Entry{}, "now": time.Now().Unix(), "error": nil}
	if l, ok := store.(cache.Lister); ok {
		out["listed"] = true
		if entries, err := l.Entries(ctx, 200); err != nil {
			out["error"] = mask.Message(err.Error())
		} else if entries != nil {
			out["entries"] = entries
		}
	}
	return out
}

func (s *Studio) apiCacheForget(r *http.Request) (any, error) {
	var req struct {
		Key string `json:"key"`
	}
	if err := readJSON(r, &req, 64<<10); err != nil {
		return nil, err
	}
	if req.Key == "" {
		return nil, errStatus(http.StatusUnprocessableEntity, "Missing key")
	}
	return map[string]any{"ok": cache.Default().Delete(r.Context(), req.Key) == nil}, nil
}

func (s *Studio) apiDiagnostics() map[string]any {
	problems := []map[string]any{}
	type checked struct {
		File     string `json:"file"`
		Errors   int    `json:"errors"`
		Warnings int    `json:"warnings"` // lyn-go's check has none: 0, which it knows
	}
	files, rows := 0, map[string]*checked{}
	row := func(file string) *checked {
		if rows[file] == nil {
			rows[file] = &checked{File: file}
		}
		return rows[file]
	}
	known := s.RootDir == ""
	if s.RootDir != "" {
		res, err := s.project()
		if res != nil {
			known = true
			files = len(res.Units)
			for _, u := range res.Units {
				row(s.relPath(u.File))
			}
			for _, e := range res.Errors {
				file := s.relPath(e.File)
				problems = append(problems, map[string]any{"message": e.Message, "file": file, "line": e.Line, "column": e.Col, "severity": "error"})
				if file != "" {
					row(file).Errors++
				}
			}
		} else if err != nil {
			problems = append(problems, map[string]any{"message": mask.Message(err.Error()), "file": "", "line": 0, "column": 0})
		}
	}
	out := map[string]any{"files": files, "problems": problems}
	if known {
		list := slices.SortedFunc(maps.Values(rows), func(a, b *checked) int {
			return cmp.Or(b.Errors-a.Errors, b.Warnings-a.Warnings, strings.Compare(a.File, b.File))
		})
		if list == nil {
			list = []*checked{}
		}
		out["checked"] = list
	}
	return out
}

func writeStudioJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	b, err := jsonBody(v)
	if err != nil {
		status, b = http.StatusInternalServerError, []byte(`{"error":"The answer can't be written as JSON"}`+"\n")
	}
	w.WriteHeader(status)
	_, _ = w.Write(b)
}

// jsonBody is v as JSON, before anything of the answer is sent: what can't be encoded must not become a 200 with
// an empty body. NaN and the infinities, which JSON hasn't, are null.
func jsonBody(v any) ([]byte, error) {
	b, err := json.Marshal(v)
	var unsupported *json.UnsupportedValueError
	if errors.As(err, &unsupported) {
		b, err = jsonx.Marshal(v)
	}
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// fileExists reports whether path is a regular file.
func fileExists(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && !fi.IsDir()
}
