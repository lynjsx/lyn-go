package dev

import (
	_ "embed"
	"encoding/json"
	"runtime"
	"slices"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/ui"
)

// What Studio's and the Admin Console's pages show that differs between Lyn ports: the framework's name, language
// and file extension, the sections this port has, and the texts and code samples in Go. The pages themselves
// (src/dev/ui/*) are the same files in every port; see docs/studio-api.md.
//
// Texts are trusted HTML written here (never user data): the pages put them in as they are.

// StudioFeatures lists every Studio section (tab.section); the page hides the ones a port leaves out.
var StudioFeatures = []string{
	"overview.summary", "overview.env", "overview.cache",
	"routes.pages", "routes.endpoints", "routes.rpc", "routes.services", "routes.playground",
	"graph",
	"auth.impersonation", "auth.matrix", "auth.global", "auth.builtin",
	"db.tables", "db.sql", "db.migrations", "db.queue", "db.connections",
	"activity.live", "activity.schedules", "activity.mail", "activity.workflows", "activity.traces",
	"ui.catalog", "ui.remote", "ui.crud", "ui.export", "ui.install",
	"profiler",
	"diagnostics", "diagnostics.files",
}

// studioFeatures is StudioFeatures without what isn't there in production: no mail is kept then.
func studioFeatures() []string {
	if !lyn.IsProduction() {
		return StudioFeatures
	}
	return slices.DeleteFunc(slices.Clone(StudioFeatures), func(f string) bool { return f == "activity.mail" })
}

// AdminFeatures lists every Admin Console feature; the page hides the tabs of the ones a port leaves out.
var AdminFeatures = []string{"groups", "login", "devLogin", "rbac", "rbac.inspect", "docs", "csv.import", "csv.export"}

// configOf is lyn.json as app read it; without an app, its defaults.
func configOf(app *lyn.App) lyn.ProjectConfig {
	if app == nil {
		return lyn.ProjectConfig{}
	}
	return app.Config
}

// portFramework is, for a project with cfg, the `framework` object of Studio's overview and the Admin schema.
func portFramework(cfg lyn.ProjectConfig) map[string]any {
	return map[string]any{
		"name":           "Lyn Go",
		"id":             "lyn-go",
		"lang":           "go",
		"version":        lyn.Version,
		"fileExt":        cfg.FileExt(),
		"runtime":        "Go",
		"runtimeVersion": runtime.Version(),
		"componentsRepo": ui.DefaultRemoteRepo,
		"keywords":       []string{"go", "func", "package", "import", "lyn", "nil", "defer", "chan", "struct"},
	}
}

func studioText() map[string]string {
	return map[string]string{
		"envEmpty":           "No .env variables loaded via config.LoadEnv()",
		"cacheEmpty":         "Nothing is cached. Keep a slow result with <code>cache.Remember(ctx, key, ttl, fn)</code>.",
		"servicesEmpty":      `No remote microservices registered. Call <code>service.Register(service.Config{Name: "billing", URL: "http://.../_lyn/rpc", Prefixes: []string{"billing."}})</code> in app/boot.go.`,
		"rpcPlaceholder":     "Server function name (e.g. my-app/ui/pages.SaveName)",
		"middlewareEmpty":    "No global middlewares registered via <code>app.Use(...)</code>.",
		"accountsEmpty":      "No accounts discovered. Connect a DB with a <code>users</code> table or set <code>auth.Default.Provider</code> to an <code>auth.UserProvider</code>.",
		"dbNotConnected":     `No database connected. Call <code>db.Connect("sqlite", "database/app.sqlite")</code> in app/boot.go, or set <code>"database"</code> in lyn.json and link a SQLite driver.`,
		"queueEmpty":         "No active or delayed jobs in queue. Dispatch jobs with <code>queue.Dispatch(ctx, MyJob{...})</code>.",
		"queueProgressEmpty": "No tracked progress yet. Call <code>queue.ReportProgress(ctx, pct, msg)</code> inside a job handler.",
		"liveEmpty":          `No channels. Pages may follow one after <code>live.Channel("orders", func(r *http.Request, _ map[string]string) bool { return auth.Default.User(r) != nil })</code> in app/boot.go.`,
		"liveEventsEmpty":    `No events yet. The app sends one with <code>live.Publish(ctx, "orders", map[string]any{"id": 1})</code>.`,
		"schedulesEmpty":     `No scheduled tasks. Add one with <code>schedule.Default.Call("clean-up", func(ctx context.Context) error { return cleanUp(ctx) }).DailyAt("03:00")</code> in app/boot.go.`,
		"schedulesNote":      "Due tasks run while <code>lyn schedule:work</code> runs, when cron calls <code>lyn schedule:run</code> every minute, or in the server itself after <code>go schedule.Default.Start(ctx)</code>. Run now runs a task in a process of its own: <code>WithoutOverlapping()</code> keeps it from running next to one of the scheduler's only with a lock that both reach, <code>OnOneServer(locker)</code>.",
		"mailEmpty":          "No mail yet. Mail sent with <code>mail.New().AddTo(...).Send(ctx)</code> shows here; queued mail does once <code>lyn queue:work</code> has sent it.",
		"workflowsEmpty":     `No workflow runs yet. Start one with <code>workflow.Default.Start(ctx, "onboarding", input)</code>.`,
		"tracesEmpty":        `No traces yet. Turn tracing on with <code>trace.Configure("shop", nil)</code> and <code>app.Use(trace.Middleware())</code>.`,
		"crudAuthLabel":      "Protect with <code>//lyn:auth</code>",
		"bundlePlaceholder":  `{"schema":"lyn-ui/v1","name":"MyCard","source":"package components ..."}`,
	}
}

func adminText() map[string]string {
	return map[string]string{
		"emptyTitle": "Quickstart — Annotate Endpoints &amp; Server Functions with //lyn:admin",
		"emptyIntro": "No admin endpoints or server functions were discovered yet. Add <code>//lyn:admin ...</code> above any <code>//lyn:route</code> endpoint, server function, or plain <code>.lyng</code> or <code>.lgo</code> function (or create routes under <code>/api/admin/*</code>):",
		"emptyCode": `package api

import "github.com/lynjsx/lyn-go/lyn"

//lyn:admin group=Users type=table title="All Users"
//lyn:route GET /api/admin/users
func ListAdminUsers(search string) map[string]any { ... }

//lyn:admin group=Users type=import title="Import Users CSV" columns=name,email,role
//lyn:route POST /api/admin/users/import
func ImportAdminUsers(file *lyn.UploadedFile, dryRun bool) (map[string]any, error) { ... }
`,
		"discoveryAttribute":  "//lyn:admin",
		"discoveryRegistered": "lyn.AdminRegister()",
		// {name} raw; {nameJson}, {iconJson}, {descriptionJson} as JSON strings; {order}, {nextOrder} numbers;
		// {slug} the group's slug and {slugIdent} the slug with non-alphanumerics as _
		"groupSnippet": `// app/boot.go — Tab configuration for "{name}"
lyn.AdminGroup({nameJson}, {iconJson}, {order}, {descriptionJson})

// Add another endpoint or admin-only server function to this tab (in a .lyng file):
//lyn:admin group={nameJson} type=table title="New Panel" order={nextOrder}
//lyn:route GET /api/admin/{slug}/example
func Example_{slugIdent}() map[string]any { return map[string]any{"items": []any{}} }
`,
		"permissionAttr":    "//lyn:permission",
		"rbacDbWarn":        "<strong>Database not connected:</strong> Discovered Permission Objects from <code>.lyng</code> files are shown read-only. Connect a database via <code>db.Connect()</code> to create Roles and User Groups.",
		"rbacNoPermissions": "No permission objects match. Add <code>&lt;div permission=\"key\"&gt;</code> or <code>isAllowed(\"key\")</code> in a <code>.lyng</code> component, or define a custom permission object in the Permission Objects tab.",
	}
}

//go:embed admin-docs.json
var adminDocsJSON []byte

// adminDocs is the Admin Console's Docs tab: sections of HTML with the tokens docs/studio-api.md lists.
func adminDocs() map[string]any {
	var docs map[string]any
	if json.Unmarshal(adminDocsJSON, &docs) != nil || docs == nil {
		return map[string]any{"sections": []any{}}
	}
	return docs
}

// builtinMiddlewares is the "Built-in" list of Studio's Auth & Middleware tab, in Go.
func builtinMiddlewares() []map[string]any {
	return []map[string]any{
		{"name": "Security headers", "usage": `app.SecurityHeaders = map[string]string{"Content-Security-Policy": "default-src 'self'"}`, "description": "Every answer gets X-Content-Type-Options, X-Frame-Options, Referrer-Policy and Cross-Origin-Opener-Policy; set App.SecurityHeaders to change or add some"},
		{"name": "auth.CORS", "usage": `app.Use(auth.CORS(auth.CORSOptions{AllowOrigins: []string{"https://example.com"}}))`, "description": "Configurable CORS headers and OPTIONS preflight"},
		{"name": "//lyn:auth", "usage": "//lyn:auth  or  //lyn:auth admin", "description": "Requires a signed-in user and optionally a gate (302 on pages, 401/403 on endpoints and server functions)"},
		{"name": "//lyn:ratelimit", "usage": "//lyn:ratelimit 60 60", "description": "Per-client rate limit (requests per seconds) with HTTP 429 and Retry-After"},
		{"name": "//lyn:middleware", "usage": "//lyn:middleware audit", "description": `Runs a middleware registered with auth.RegisterMiddleware("audit", fn) before a page, endpoint or server function`},
	}
}
