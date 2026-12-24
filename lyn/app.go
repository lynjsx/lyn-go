package lyn

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"runtime"
	runtimedebug "runtime/debug"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/lynjsx/lyn-go/internal/bodyrest"
	"github.com/lynjsx/lyn-go/internal/localvisitor"
	"github.com/lynjsx/lyn-go/internal/mask"
	"github.com/lynjsx/lyn-go/internal/source"
	"github.com/lynjsx/lyn-go/src/config"
)

// ProjectConfig mirrors `lyn.json` in a Lyn Go project.
// The keys are the same in every Lyn port (docs/project-structure.md).
type ProjectConfig struct {
	Name       string     `json:"name,omitempty"` // the app's name: the Admin Console is "<name> Admin"
	Sources    SourceDirs `json:"sources"`
	Pages      string     `json:"pages,omitempty"`
	Components string     `json:"components,omitempty"` // defaults to "ui/components"
	Extension  string     `json:"extension,omitempty"`  // of files that generators write: "lyng" (the default) or "lgo"
	PublicDir  string     `json:"public,omitempty"`     // defaults to "public"
	Cache      string     `json:"cache,omitempty"`
	Navigation string     `json:"navigation,omitempty"` // "spa", or "mpa" (also "ssr")
	Bootstrap  string     `json:"bootstrap,omitempty"`  // the app's code entry, e.g. "app/boot.go" (main.go calls it)
	Database   string     `json:"database,omitempty"`   // the default SQLite database, e.g. "database/app.sqlite"
	Migrations string     `json:"migrations,omitempty"` // defaults to "database/migrations"
	Port       int        `json:"port,omitempty"`       // the port `lyn serve` listens on (default 8080)
	BasePath   string     `json:"basePath,omitempty"`   // see App.Mount

	// NoPages is "pages": false: no folder's components are pages by their name (//lyn:route still works)
	NoPages bool `json:"-"`
}

// UnmarshalJSON reads lyn.json's object. "pages" is a folder, or false for none.
func (c *ProjectConfig) UnmarshalJSON(b []byte) error {
	problems, err := c.read(b)
	if err == nil && len(problems) > 0 {
		err = errors.New(strings.Join(problems, "; "))
	}
	return err
}

// read takes every key of lyn.json's object that has a usable value, and says of each other one what is wrong.
func (c *ProjectConfig) read(b []byte) (problems []string, err error) {
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(b, &keys); err != nil {
		var wrongType *json.UnmarshalTypeError
		if errors.As(err, &wrongType) {
			return nil, fmt.Errorf("must be a JSON object ({...}), not %s", wrongType.Value)
		}
		return nil, err
	}
	take := func(key, what string, into any) {
		raw, ok := keys[key]
		if !ok { // as encoding/json: another case of the name will do
			for k, v := range keys {
				if strings.EqualFold(k, key) {
					raw = v
				}
			}
		}
		if len(raw) == 0 || string(raw) == "null" {
			return
		}
		if json.Unmarshal(raw, into) != nil {
			shown := string(raw)
			if len(shown) > 60 {
				shown = strings.ToValidUTF8(shown[:60], "") + "..."
			}
			problems = append(problems, fmt.Sprintf("%q must be %s, not %s", key, what, shown))
		}
	}
	take("name", "a string", &c.Name)
	take("sources", `an object of folders ({"ui": ""}) or a list of them (["ui"])`, &c.Sources)
	var noPages *bool
	if json.Unmarshal(keys["pages"], &noPages) == nil && noPages != nil {
		c.NoPages = !*noPages
	} else {
		take("pages", "a folder, or false", &c.Pages)
	}
	take("components", "a folder", &c.Components)
	take("extension", `"lyng" or "lgo"`, &c.Extension)
	if e := c.Extension; e != "" && !slices.Contains(source.Extensions, "."+e) {
		problems = append(problems, fmt.Sprintf(`"extension" must be "lyng" or "lgo", not %q`, e))
		c.Extension = ""
	}
	take("public", "a folder", &c.PublicDir)
	take("cache", "a folder", &c.Cache)
	take("navigation", `"spa" or "mpa"`, &c.Navigation)
	if n := c.Navigation; n != "" && n != "spa" && !c.IsMPA() {
		problems = append(problems, fmt.Sprintf(`"navigation" must be "spa" or "mpa", not %q`, n))
		c.Navigation = ""
	}
	take("bootstrap", "a file", &c.Bootstrap)
	take("database", "a file", &c.Database)
	take("migrations", "a folder", &c.Migrations)
	take("port", "a whole number", &c.Port)
	if c.Port < 0 || c.Port > 65535 {
		problems = append(problems, fmt.Sprintf(`"port" must be between 1 and 65535, not %d`, c.Port))
		c.Port = 0
	}
	take("basePath", "a path", &c.BasePath)
	return problems, nil
}

// SourceDirs is lyn.json's "sources": the folders whose .lyng files belong to the project. Go takes each file's
// package from its `package` line, so the value of each folder is unused (other Lyn ports put a namespace
// there); a list (["ui"]) works too.
type SourceDirs map[string]string

// UnmarshalJSON accepts {"ui": ""} and ["ui"].
func (s *SourceDirs) UnmarshalJSON(b []byte) error {
	var list []string
	if json.Unmarshal(b, &list) == nil {
		m := SourceDirs{}
		for _, d := range list {
			m[d] = ""
		}
		*s = m
		return nil
	}
	var m map[string]string
	if err := json.Unmarshal(b, &m); err != nil {
		return err
	}
	*s = m
	return nil
}

// ReadProjectConfig reads the lyn.json at path. A missing file gives the zero ProjectConfig and no error.
// Old spellings still work and print one notice each per process naming the new one. The error names every key with
// a value it can't use ("port": "x"), and the config returned with it has the other keys.
func ReadProjectConfig(path string) (ProjectConfig, error) {
	var cfg ProjectConfig
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return cfg, nil
		}
		return cfg, err
	}
	// (an editor on Windows may have put a byte order mark in front)
	problems, err := cfg.read(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf")))
	if err != nil {
		return ProjectConfig{}, fmt.Errorf("%s: %w", path, err)
	}
	if len(problems) > 0 {
		err = fmt.Errorf("%s: %s", path, strings.Join(problems, "; "))
	}
	if cfg.Navigation == "ssr" {
		// "ssr" was Lyn-Go's name for what every Lyn port now calls "mpa"
		configNotice(`lyn.json: "navigation": "ssr" is now "mpa" (both work)`)
	}
	// Go code calls the bootstrap itself (main.go), so a wrong path here would never show. Beside the sources only: a
	// built app is deployed without them.
	if dir := filepath.Dir(path); cfg.Bootstrap != "" && isFile(filepath.Join(dir, "go.mod")) {
		file := cfg.Bootstrap
		if !filepath.IsAbs(file) {
			file = filepath.Join(dir, file)
		}
		if !isFile(file) {
			configNotice(fmt.Sprintf(`lyn.json: there is no file %s, which "bootstrap" names`, cfg.Bootstrap))
		}
	}
	return cfg, err
}

func isFile(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && !fi.IsDir()
}

// FileExt is the ending of the source files that the generators write, with its dot: ".lyng", or ".lgo" when lyn.json's
// "extension" says so. Both are read, whatever it says.
func (c ProjectConfig) FileExt() string {
	if c.Extension == "" {
		return source.Lyng
	}
	return "." + c.Extension
}

// IsMPA reports whether lyn.json asks for whole-page navigation ("mpa", or its old name "ssr").
func (c ProjectConfig) IsMPA() bool { return c.Navigation == "mpa" || c.Navigation == "ssr" }

var (
	configNoticeMu   sync.Mutex
	configNoticeSeen = map[string]bool{}
	// ConfigNoticeOutput is where lyn.json compatibility notices go (stderr).
	ConfigNoticeOutput io.Writer = os.Stderr
)

// envConfigNotices is set for the app process `lyn serve` starts: `lyn serve` has read lyn.json and printed
// its notices already, and starts the app again on every change.
const envConfigNotices = "LYN_CONFIG_NOTICES"

// configNotice prints msg once per process.
func configNotice(msg string) {
	if os.Getenv(envConfigNotices) == "off" {
		return
	}
	configNoticeMu.Lock()
	defer configNoticeMu.Unlock()
	if configNoticeSeen[msg] {
		return
	}
	configNoticeSeen[msg] = true
	fmt.Fprintln(ConfigNoticeOutput, msg)
}

// projectPath resolves a lyn.json path (relative to the project folder) or def when it is empty.
func (a *App) projectPath(p, def string) string {
	if p == "" {
		p = def
	}
	if filepath.IsAbs(p) || a == nil || a.BaseDir == "" {
		return p
	}
	return filepath.Join(a.BaseDir, filepath.FromSlash(p))
}

// ComponentsDir is the components folder: lyn.json's "components", default ui/components.
func (a *App) ComponentsDir() string { return a.projectPath(a.Config.Components, "ui/components") }

// MigrationsDir is the migrations folder: lyn.json's "migrations", default database/migrations.
func (a *App) MigrationsDir() string {
	return a.projectPath(a.Config.Migrations, "database/migrations")
}

// DatabasePath is lyn.json's "database" (the default SQLite file) as a path, or "" when it isn't set.
func (a *App) DatabasePath() string {
	if a == nil || a.Config.Database == "" {
		return ""
	}
	return a.projectPath(a.Config.Database, "")
}

// Middleware wraps an http.Handler in the App pipeline.
type Middleware func(http.Handler) http.Handler

// RequestRecord holds observability metadata for Lyn Studio's Request & SQL Profiler.
type RequestRecord struct {
	ID         string      `json:"id"`
	Method     string      `json:"method"`
	Path       string      `json:"path"`
	Status     int         `json:"status"`
	DurationMs float64     `json:"durationMs"`
	Kind       string      `json:"kind"` // "page", "rpc", "endpoint", "static"
	Timestamp  time.Time   `json:"timestamp"`
	Headers    http.Header `json:"headers,omitempty"`
	Error      string      `json:"error,omitempty"`

	// What Studio's profiler shows besides (filled in only while OnRequest is set)
	URI             string            `json:"uri,omitempty"`     // path and query
	IP              string            `json:"ip,omitempty"`      // the peer's address
	Pattern         string            `json:"pattern,omitempty"` // the matched page or endpoint pattern
	Handler         string            `json:"handler,omitempty"` // its component or function (an RPC: the function)
	RouteParams     map[string]string `json:"routeParams,omitempty"`
	RPC             []RPCNote         `json:"rpc,omitempty"`      // the server functions it called (several in a batch)
	RPCBatch        bool              `json:"rpcBatch,omitempty"` // they came as {"batch": [...]}
	Body            string            `json:"-"`                  // a JSON or form body of an endpoint or page, as the handler read it
	ResponseHeaders http.Header       `json:"responseHeaders,omitempty"`
	ResponseSize    int64             `json:"responseSize"`
	ResponsePreview string            `json:"responsePreview,omitempty"` // a JSON or text answer (its start, when it is long)
	Queries         []QueryNote       `json:"queries,omitempty"`
	QueryCount      int               `json:"queryCount"`
	TotalSQLMs      float64           `json:"totalSqlMs"`
	// Request is the request as the handlers saw it (its context holds the session): the profiler reads the
	// signed-in user from it.
	Request *http.Request `json:"-"`
}

// ProfiledBodyBytes is how much of a JSON or text body RequestRecord keeps. A profiler can only find the
// secrets in whole JSON: a Body or ResponsePreview of this length may have been cut.
const ProfiledBodyBytes = 64 << 10

// ProfilerHook records HTTP requests when Lyn Studio / dev profiling is enabled.
type ProfilerHook func(rec RequestRecord)

// ErrorPageHook renders a rich dev error page on panic or 500 error.
type ErrorPageHook func(w http.ResponseWriter, r *http.Request, recovered any)

// App is the complete net/http.Handler for a Lyn Go web application.
type App struct {
	Config      ProjectConfig
	BaseDir     string
	Routes      *RouteTable
	Server      *ServerRegistry
	Components  *ComponentRegistry
	Contexts    *ContextRegistry
	Enforcer    PolicyEnforcer
	SPA         bool
	Hot         bool
	Debug       bool
	NonceFunc   func(r *http.Request) string
	Studio      http.Handler
	Admin       http.Handler
	AdminPrefix string
	HMR         http.Handler
	Broadcast   http.Handler
	Live        http.Handler
	OnRequest   ProfilerHook
	// OnPanic renders a rich error page for recovered panics. It is only invoked
	// when the App runs in Debug or Hot mode; in production a plain generic 500
	// (HTML or JSON depending on Accept) is written and the panic value is never shown.
	OnPanic ErrorPageHook
	// MaxUploadBytes caps the total size of multipart/form-data endpoint request
	// bodies (0 = DefaultMaxUploadBytes, 32 MiB; negative = unlimited). Larger
	// bodies are rejected with 413.
	MaxUploadBytes int64
	// UploadMemoryLimit is the per-file in-memory threshold for multipart uploads
	// (0 = DefaultUploadMemoryLimit, 8 MiB; negative = keep every file on disk).
	// Files up to the limit are read into UploadedFile.Data; larger files stay in a
	// temporary file (Data == nil, read them with Open, Bytes or SaveTo) that is
	// removed when the request ends.
	UploadMemoryLimit int64
	// TrustedOrigins lists extra origins (e.g. "https://admin.example.com") allowed
	// to send unsafe-method (POST/PUT/PATCH/DELETE) requests to //lyn:route endpoints.
	// Same-origin requests and requests carrying an Authorization header are always
	// allowed. Use "*" to disable the endpoint cross-site check entirely.
	TrustedOrigins []string
	// SecurityHeaders overrides DefaultSecurityHeaders (X-Content-Type-Options, X-Frame-Options,
	// Referrer-Policy, Cross-Origin-Opener-Policy) and may add more. An empty value removes a
	// default. Headers already set by middleware or handlers always win.
	SecurityHeaders map[string]string
	// AllowedRedirectHosts lists extra hosts that lyn.PageRedirect may send users to. Redirects
	// to any other absolute or scheme-relative URL are refused with 400 (open-redirect defence).
	AllowedRedirectHosts []string
	middlewares          []Middleware
	basePath             string // set by Mount
}

// NewApp creates a new App backed by the global Default* registries.
func NewApp() *App {
	exitWithDevParent()
	app := &App{
		Routes:     DefaultRoutes,
		Server:     DefaultServer,
		Components: DefaultComponents,
		Contexts:   DefaultContexts,
		SPA:        true,
	}
	if os.Getenv("LYN_HOT") == "1" && IsProduction() {
		log.Printf("lyn: LYN_HOT=1 ignored because LYN_ENV/APP_ENV is production")
	} else if os.Getenv("LYN_HOT") == "1" {
		app.Hot = true
		app.Debug = true
		app.Server.Debug = true
	}
	return app
}

// FromConfig loads `lyn.json` (or defaults if missing) and configures an App.
func FromConfig(path string) *App {
	app := NewApp()
	abs, err := filepath.Abs(path)
	if err == nil {
		app.BaseDir = filepath.Dir(abs)
	}
	setEmbedBase(app.BaseDir)
	cfg, err := ReadProjectConfig(path)
	if built := embeddedConfig(); built != nil && missingFolder(path) {
		_, err = cfg.read(built) // the binary of `lyn build`, without the project beside it
	}
	if err != nil {
		log.Printf("lyn: %v", err)
	}
	app.Config = cfg
	if cfg.IsMPA() {
		app.SPA = false
	} else if cfg.Navigation == "spa" {
		app.SPA = true
	}
	if app.Config.PublicDir == "" {
		app.Config.PublicDir = "public"
	}
	if app.Config.BasePath != "" {
		app.Mount(app.Config.BasePath)
	}
	return app
}

// Use appends global HTTP middleware(s) to the App pipeline.
func (a *App) Use(mw ...Middleware) *App {
	a.middlewares = append(a.middlewares, mw...)
	return a
}

// SetHot enables/disables hot reload mode and debug error output.
func (a *App) SetHot(hot bool) *App {
	a.Hot = hot
	a.Debug = hot
	a.Server.Debug = hot
	return a
}

// debugOutput reports whether error messages may be sent to clients: only in Debug mode,
// and never when IsProduction().
func (a *App) debugOutput() bool {
	return a.Debug && !IsProduction()
}

// devPages reports whether dev pages (OnPanic, Server-Timing) are enabled: Debug or Hot
// mode, and never when IsProduction().
func (a *App) devPages() bool {
	return (a.Debug || a.Hot) && !IsProduction()
}

// ServeHTTP dispatches all Lyn HTTP routes through the middleware pipeline.
func (a *App) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rest := bodyrest.Watch(r)
	defer rest.Discard(w, r) // (last: a visitor who still sends a body that was refused sees the answer)
	if r.URL.Path == "" {
		// "GET http://host" asks for "/"; middleware that compares paths must see that.
		r2, u := *r, *r.URL
		u.Path = "/"
		r2.URL = &u
		r = &r2
	}
	if r = a.stripBase(r); r == nil {
		http.Error(w, "404 page not found", http.StatusNotFound)
		return
	}
	var handler http.Handler = http.HandlerFunc(a.dispatch)
	for i := len(a.middlewares) - 1; i >= 0; i-- {
		handler = a.middlewares[i](handler)
	}
	if len(a.middlewares) > 0 {
		w = &statusRecorder{ResponseWriter: w, status: http.StatusOK} // an answer of a middleware has clean headers too
	}
	handler.ServeHTTP(w, r)
}

type statusRecorder struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
	hijacked    bool
	// with a profiler: the bytes written and the start of a JSON or text answer
	profiled bool
	size     int64
	preview  []byte
}

func (sr *statusRecorder) WriteHeader(code int) {
	if !sr.wroteHeader {
		sr.wroteHeader = true
		sanitizeHeaders(sr.ResponseWriter.Header())
	}
	sr.status = code
	sr.ResponseWriter.WriteHeader(code)
}

// ok sends status 200 when nothing chose one. net/http would do the same, but the writer of a router around
// the app may have another default: Gin's NoRoute answers 404 unless the status is written.
func (sr *statusRecorder) ok() {
	if !sr.wroteHeader && !sr.hijacked {
		sr.WriteHeader(http.StatusOK)
	}
}

func (sr *statusRecorder) Write(b []byte) (int, error) {
	sr.ok()
	n, err := sr.ResponseWriter.Write(b)
	if sr.profiled {
		sr.size += int64(n)
		if room := ProfiledBodyBytes - len(sr.preview); room > 0 && previewable(sr.Header().Get("Content-Type")) {
			if room > n {
				room = n
			}
			sr.preview = append(sr.preview, b[:room]...)
		}
	}
	return n, err
}

// previewable reports whether a profiler may keep the start of an answer of this content type: JSON and
// plain text (HTML pages are long and binary files unreadable).
func previewable(contentType string) bool {
	ct := strings.ToLower(contentType)
	return strings.Contains(ct, "json") || strings.HasPrefix(ct, "text/plain")
}

func (sr *statusRecorder) Flush() {
	sr.ok()
	if f, ok := sr.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (sr *statusRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if h, ok := sr.ResponseWriter.(http.Hijacker); ok {
		sr.hijacked = true
		return h.Hijack()
	}
	return nil, nil, fmt.Errorf("lyn: underlying ResponseWriter does not support hijacking")
}

func (sr *statusRecorder) Unwrap() http.ResponseWriter {
	return sr.ResponseWriter
}

func (a *App) dispatch(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	sr := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
	var notes *requestNotes
	var body *bodyNote
	var pattern, handler string
	var routeParams map[string]string
	if a.OnRequest != nil {
		sr.profiled = true
		var ctx context.Context
		ctx, notes = withRequestNotes(r.Context())
		r = r.WithContext(ctx)
		if r.Body != nil && r.Body != http.NoBody && notableBody(r.Header.Get("Content-Type")) {
			body = &bodyNote{ReadCloser: r.Body}
			r.Body = body
		}
	}
	r = r.WithContext(WithHTTP(r.Context(), sr, r))
	kind := "page"
	debug := tellsErrors(a.Debug, r)
	applySecurityHeaders(sr.Header(), a.SecurityHeaders)
	record := func(status int, errText string) RequestRecord {
		queries, count, totalMs, calls, batch := notes.snapshot()
		h := handler
		if len(calls) > 0 {
			var names []string
			for _, c := range calls {
				if !slices.Contains(names, c.Fn) {
					names = append(names, c.Fn)
				}
			}
			h = strings.Join(names, ", ")
		}
		uri := r.URL.Path
		if r.URL.RawQuery != "" {
			uri += "?" + r.URL.RawQuery
		}
		return RequestRecord{
			Method:          r.Method,
			Path:            r.URL.Path,
			Status:          status,
			DurationMs:      float64(time.Since(start).Microseconds()) / 1000.0,
			Kind:            kind,
			Timestamp:       start,
			Headers:         r.Header.Clone(),
			Error:           errText,
			URI:             uri,
			IP:              r.RemoteAddr,
			Pattern:         pattern,
			Handler:         h,
			RouteParams:     routeParams,
			RPC:             calls,
			RPCBatch:        batch,
			Body:            body.String(),
			ResponseHeaders: sr.Header().Clone(),
			ResponseSize:    sr.size,
			ResponsePreview: string(sr.preview),
			Queries:         queries,
			QueryCount:      count,
			TotalSQLMs:      totalMs,
			Request:         r,
		}
	}

	defer func() {
		if rec := recover(); rec != nil {
			if a.OnRequest != nil {
				a.OnRequest(record(http.StatusInternalServerError, fmt.Sprint(rec)))
			}
			if rec == http.ErrAbortHandler {
				panic(rec)
			}
			// The terminal always has the details; OnPanic decides who sees them in the browser.
			log.Printf("lyn: panic serving %s %s: %s\n%s", logText(r.Method), logText(r.URL.Path), logError(rec), runtimedebug.Stack())
			if a.OnPanic != nil && a.devPages() {
				a.OnPanic(sr, r, rec)
				return
			}
			writeGenericServerError(sr, r)
			return
		}
		sr.ok()
		if a.OnRequest != nil && !strings.HasPrefix(r.URL.Path, "/_lyn/studio") && r.URL.Path != "/_lyn/hmr" {
			a.OnRequest(record(sr.status, ""))
		}
	}()

	p := r.URL.Path

	// 1. Embedded JS runtime
	if p == "/_lyn/lyn.js" {
		kind = "static"
		ServeRuntimeAsset(sr, r)
		return
	}

	// 2. RPC endpoint
	if p == "/_lyn/rpc" {
		kind = "rpc"
		enforcer := a.Server.Enforcer
		if enforcer == nil {
			enforcer = a.Enforcer
		}
		a.Server.handleHTTP(sr, r, enforcer)
		return
	}

	// 3. HMR endpoint
	if p == "/_lyn/hmr" && a.HMR != nil {
		kind = "hmr"
		if !localvisitor.IsDeveloper(r) || localvisitor.FetchSite(r) == "cross-site" {
			http.Error(sr, "Lyn HMR is only available to the local developer", http.StatusForbidden)
			return
		}
		a.HMR.ServeHTTP(sr, r)
		return
	}

	// 3b. Real-time Broadcast WebSocket & SSE endpoint
	if (p == "/_lyn/ws" || p == "/_lyn/events") && a.Broadcast != nil {
		kind = "broadcast"
		a.Broadcast.ServeHTTP(sr, r)
		return
	}

	// 3c. Realtime live() cursor-polling / SSE hub endpoint
	if p == "/_lyn/live" && a.Live != nil {
		kind = "live"
		a.Live.ServeHTTP(sr, r)
		return
	}

	// 4. Lyn Studio
	if (p == "/_lyn/studio" || strings.HasPrefix(p, "/_lyn/studio/")) && a.Studio != nil {
		kind = "studio"
		a.Studio.ServeHTTP(sr, r)
		return
	}

	// 4b. Lyn Application Admin Console (`/_lyn/admin` or custom AdminPrefix)
	if a.Admin != nil {
		adminPrefix := a.AdminPrefix
		if adminPrefix == "" {
			adminPrefix = "/_lyn/admin"
		}
		if p == adminPrefix || strings.HasPrefix(p, adminPrefix+"/") {
			kind = "admin"
			a.Admin.ServeHTTP(sr, r)
			return
		}
	}

	// 5. Static files in public/
	if a.servePublicFile(sr, r) {
		kind = "static"
		return
	}

	// 6. Trailing and repeated leading slash canonicalization (308). Routes ignore extra slashes but
	// middleware that compares r.URL.Path does not, so "//admin" is redirected, never served as
	// "/admin". The target is built from the
	// escaped path and always starts with exactly one "/" so it can never become
	// a scheme-relative ("//evil.com") or backslash ("/\evil.com") open redirect.
	esc := r.URL.EscapedPath()
	if len(esc) > 1 && (strings.HasSuffix(esc, "/") || strings.HasPrefix(esc, "//")) {
		target := a.basePath + canonicalRedirectPath(esc)
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		sr.Header().Set("Location", target)
		sr.WriteHeader(http.StatusPermanentRedirect)
		return
	}

	// 7. JSON Endpoints (matched on the escaped path; each segment is unescaped exactly once)
	isRead := r.Method == http.MethodGet || r.Method == http.MethodHead
	ep, params, allowed := a.Routes.MatchEndpoint(r.Method, esc)
	if ep != nil {
		kind = "endpoint"
		pattern, handler, routeParams = ep.Pattern, ep.Name, params
		ServeEndpointWith(sr, r, ep, params, a.endpointOptions())
		return
	}

	var route *PageRoute
	var pathParams map[string]string
	var matched bool
	if len(allowed) > 0 || isRead {
		route, pathParams, matched = a.Routes.MatchPage(esc)
	}
	if len(allowed) > 0 && !(isRead && matched) {
		// The path belongs to endpoint(s) with other methods and no page serves it.
		kind = "endpoint"
		sr.Header().Set("Allow", allowHeader(allowed, matched))
		if r.Method == http.MethodOptions {
			sr.WriteHeader(http.StatusNoContent)
			return
		}
		writeEndpointError(sr, NewRpcError("Method not allowed", http.StatusMethodNotAllowed), debug)
		return
	}

	// 8. Page routes (GET / HEAD)
	if !isRead {
		sr.Header().Set("Allow", "GET, HEAD")
		http.Error(sr, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}

	if matched {
		pattern, handler, routeParams = route.Pattern, route.Component, pathParams
	}
	if matched {
		if err := enforcePolicy(a.Enforcer, sr, r, route.Component, route.Auth, route.RateLimit, route.Middleware); err != nil {
			a.refusePage(sr, r, route, err, debug)
			return
		}
	}
	if matched && len(route.Permissions) > 0 {
		if err := EnforcePermissions(sr, r, route.Component, route.Permissions); err != nil {
			a.refusePage(sr, r, route, err, debug)
			return
		}
	}

	session := NewRenderSession(r.Context(), r, a.Routes, a.Contexts, a.Components)
	nonce := ""
	if a.NonceFunc != nil {
		nonce = a.NonceFunc(r)
	}
	session.hideSource = !debug
	renderStart := time.Now()
	status, redirURL, doc := a.Routes.RenderPage(route, pathParams, session, a.SPA, a.Hot && !IsProduction(), a.debugOutput(), nonce)
	if redirURL != "" {
		if !SafeRedirectTarget(redirURL, r.Host, a.AllowedRedirectHosts) {
			log.Printf("lyn: refused redirect from %s to %q (add the host to App.AllowedRedirectHosts)", logText(r.URL.Path), redirURL)
			if acceptsHTML(r.Header.Get("Accept")) {
				writeHTMLError(sr, http.StatusBadRequest, errUnsafeRedirect)
				return
			}
			writeEndpointError(sr, NewRpcError(errUnsafeRedirect, http.StatusBadRequest), debug)
			return
		}
		http.Redirect(sr, r, redirURL, status)
		return
	}

	sr.Header().Set("Content-Type", "text/html; charset=utf-8")
	sr.Header().Add("Vary", "X-Lyn-Navigate") // middleware may have added Origin
	if a.debugOutput() {
		sr.Header().Set("Cache-Control", "no-store") // the developer's page and other visitors' differ (hideSource)
	}
	markPersonal(sr.Header(), r, matched && (route.Auth != nil || len(route.Permissions) > 0))
	if a.devPages() {
		durMs := float64(time.Since(renderStart).Microseconds()) / 1000.0
		sr.Header().Set("Server-Timing", fmt.Sprintf("lyn-render;dur=%.2f", durMs))
	}
	sr.WriteHeader(status)
	if r.Method != http.MethodHead {
		_, _ = sr.Write([]byte(doc))
	}
}

// canonicalRedirectPath strips trailing slashes from an escaped request path and
// collapses leading slashes/backslashes so the result always starts with exactly
// one "/" (never "//host" or "/\host", which browsers treat as another origin).
func canonicalRedirectPath(escaped string) string {
	cleaned := path.Clean("/" + strings.Trim(escaped, "/"))
	return "/" + strings.TrimLeft(cleaned, "/\\")
}

var allowOrder = map[string]int{
	http.MethodGet: 1, http.MethodHead: 2, http.MethodPost: 3, http.MethodPut: 4,
	http.MethodPatch: 5, http.MethodDelete: 6, http.MethodOptions: 7,
}

// allowHeader builds the Allow header value for a path served by endpoints
// (and optionally a page), always including HEAD for GET and OPTIONS.
func allowHeader(endpointMethods []string, page bool) string {
	set := map[string]bool{http.MethodOptions: true}
	for _, m := range endpointMethods {
		set[m] = true
		if m == http.MethodGet {
			set[http.MethodHead] = true
		}
	}
	if page {
		set[http.MethodGet] = true
		set[http.MethodHead] = true
	}
	out := make([]string, 0, len(set))
	for m := range set {
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool {
		oi, oj := allowOrder[out[i]], allowOrder[out[j]]
		if oi == 0 {
			oi = 100
		}
		if oj == 0 {
			oj = 100
		}
		if oi != oj {
			return oi < oj
		}
		return out[i] < out[j]
	})
	return strings.Join(out, ", ")
}

// writeGenericServerError writes a 500 response that never reveals panic details.
func writeGenericServerError(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if acceptsHTML(r.Header.Get("Accept")) {
		writeHTMLError(w, http.StatusInternalServerError, plainServerError())
		return
	}
	writeEndpointError(w, NewRpcError("Internal server error", http.StatusInternalServerError), false)
}

// refusePage answers a page request that a guard, the rate limit, middleware or a permission refused.
func (a *App) refusePage(w http.ResponseWriter, r *http.Request, route *PageRoute, err error, debug bool) {
	status, msg := errorStatusAndMessage(err, debug)
	if status == http.StatusUnauthorized && route.Auth != nil && route.Auth.Redirect != "" {
		http.Redirect(w, r, a.routeURL(route.Auth.Redirect), http.StatusFound)
		return
	}
	if acceptsHTML(r.Header.Get("Accept")) {
		var rpcErr *RpcError
		if !errors.As(err, &rpcErr) {
			log.Printf("lyn: %s failed: %s", logText(r.URL.Path), logError(err))
			if !debug {
				msg = plainServerError()
			}
		}
		writeHTMLError(w, status, msg)
		return
	}
	writeEndpointError(w, err, debug)
}

func (a *App) endpointOptions() EndpointOptions {
	opts := EndpointOptions{
		Enforcer:          a.Enforcer,
		Debug:             a.debugOutput(),
		MaxUploadBytes:    a.MaxUploadBytes,
		UploadMemoryLimit: a.UploadMemoryLimit,
		TrustedOrigins:    a.TrustedOrigins,
	}
	if a.Server != nil {
		opts.MaxBodyBytes = a.Server.MaxBodyBytes
	}
	return opts
}

func errorStatusAndMessage(err error, debug bool) (int, string) {
	var rpcErr *RpcError
	if errors.As(err, &rpcErr) {
		status := rpcErr.Status
		if status == 0 {
			status = http.StatusBadRequest
		}
		return status, rpcErr.Message
	}
	if debug {
		return http.StatusInternalServerError, mask.Message(err.Error())
	}
	return http.StatusInternalServerError, "Internal server error"
}

func acceptsHTML(accept string) bool {
	if accept == "" {
		return false
	}
	lower := strings.ToLower(accept)
	htmlIdx := strings.Index(lower, "text/html")
	if htmlIdx < 0 {
		return false
	}
	jsonIdx := strings.Index(lower, "application/json")
	return jsonIdx < 0 || htmlIdx < jsonIdx
}

func writeHTMLError(w http.ResponseWriter, status int, msg string) {
	title := http.StatusText(status)
	if title == "" {
		title = "Error"
	}
	if msg == "" {
		msg = title
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w,
		`<!DOCTYPE html><html><head><meta charset="utf-8"><title>%d %s</title></head><body><h1>%d %s</h1><p>%s</p></body></html>`,
		status, Escape(title), status, Escape(title), Escape(msg),
	)
}

func (a *App) servePublicFile(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	pub := a.Config.PublicDir
	if pub == "" {
		pub = "public"
	}
	if !filepath.IsAbs(pub) && a.BaseDir != "" {
		pub = filepath.Join(a.BaseDir, pub)
	}
	rel := strings.TrimPrefix(r.URL.Path, "/")
	if !publicPathAllowed(rel) {
		return false
	}
	cleaned := filepath.Clean(filepath.FromSlash(rel))
	if cleaned == "." || strings.HasPrefix(cleaned, "..") {
		return false
	}
	full := filepath.Join(pub, cleaned)
	info, err := os.Stat(full)
	if err != nil {
		return r.URL.Path == plainPath(cleaned) && serveEmbedded(w, r, pub, filepath.ToSlash(cleaned))
	}
	if info.IsDir() || !withinRealRoot(pub, full) {
		return false
	}
	// One path per file: middleware that guards "/private/" saw what was asked for ("//private/x"),
	// not the cleaned path that is served.
	if plain := plainPath(cleaned); r.URL.Path != plain {
		target := a.basePath + (&url.URL{Path: plain, RawQuery: r.URL.RawQuery}).String()
		w.Header().Set("Location", target)
		w.WriteHeader(http.StatusPermanentRedirect)
		return true
	}
	http.ServeFile(w, r, full)
	return true
}

// publicPathAllowed rejects request paths that could reach outside public/ or expose hidden
// files: backslashes, NUL, "." / ".." segments and dotfiles (".env", ".git/...") except
// the standard /.well-known/ directory.
func publicPathAllowed(rel string) bool {
	if strings.ContainsAny(rel, "\\\x00") {
		return false
	}
	for i, seg := range strings.Split(rel, "/") {
		if seg == "" {
			continue
		}
		if seg == "." || seg == ".." {
			return false
		}
		if strings.HasPrefix(seg, ".") && !(i == 0 && seg == ".well-known") {
			return false
		}
	}
	return true
}

// withinRealRoot reports whether full, after resolving symlinks, is still inside root
// (also resolved), so a symlink in public/ cannot expose files elsewhere on disk.
func withinRealRoot(root, full string) bool {
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return false
	}
	realFull, err := filepath.EvalSymlinks(full)
	if err != nil {
		return false
	}
	if realAbsRoot, err := filepath.Abs(realRoot); err == nil {
		realRoot = realAbsRoot
	}
	if realAbsFull, err := filepath.Abs(realFull); err == nil {
		realFull = realAbsFull
	}
	return strings.HasPrefix(realFull, realRoot+string(filepath.Separator))
}

// Addr is the address to listen on: LYN_ADDR, which `lyn serve` sets, else "127.0.0.1:8080".
func Addr() string {
	if addr := os.Getenv("LYN_ADDR"); addr != "" {
		return addr
	}
	return "127.0.0.1:8080"
}

// listenAddr is LYN_ADDR, else 127.0.0.1 with lyn.json's "port", else Addr()'s default.
func (a *App) listenAddr() string {
	if os.Getenv("LYN_ADDR") == "" && a.Config.Port > 0 {
		return fmt.Sprintf("127.0.0.1:%d", a.Config.Port)
	}
	return Addr()
}

// ListenAndServe starts the HTTP server on addr (defaults to LYN_ADDR, lyn.json's "port", or "127.0.0.1:8080") with the
// limits HardenServer describes. In a process started for a console command (see RunConsole) it runs
// that command and exits instead.
func (a *App) ListenAndServe(addr string) error {
	RunConsole()
	if addr == "" {
		addr = a.listenAddr()
	}
	return HardenServer(&http.Server{Addr: addr, Handler: a}).ListenAndServe()
}

// MustRun starts ListenAndServe and exits fatally on error. In a process started for a console command
// (see RunConsole) it runs that command and exits instead.
func (a *App) MustRun() {
	RunConsole()
	addr := a.listenAddr()
	if IsProduction() && len(config.Env("APP_KEY")) < MinSecretBytes {
		log.Printf("lyn: WARNING: APP_KEY isn't set (or is shorter than %d bytes): in production, tokens and sealed cookies are refused without it. Set it in the environment, or in .env beside the app", MinSecretBytes)
	}
	log.Printf("Lyn listening on http://%s", addr)
	if err := a.ListenAndServe(addr); err != nil {
		log.Fatal(err)
	}
}

// MiddlewareNames names the app's global middleware (App.Use), in order, by their Go function names, as
// Lyn Studio lists them.
func (a *App) MiddlewareNames() []string {
	out := make([]string, 0, len(a.middlewares))
	for _, mw := range a.middlewares {
		name := "middleware"
		if fn := runtime.FuncForPC(reflect.ValueOf(mw).Pointer()); fn != nil {
			name = fn.Name()
		}
		out = append(out, name)
	}
	return out
}
