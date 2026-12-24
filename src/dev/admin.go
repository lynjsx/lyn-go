package dev

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/lynjsx/lyn-go/internal/mask"
	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
	"github.com/lynjsx/lyn-go/src/db"
)

const (
	// AdminPrefixDefault is the default mount path for the built-in Application Admin Console.
	AdminPrefixDefault = "/_lyn/admin"
	// AdminHeader is the required custom CSRF header on every `/_lyn/admin/api/*` request.
	AdminHeader = "X-Lyn-Admin"
	// EnvAdminHosts is a comma-separated list of extra Host names allowed to serve Lyn Admin.
	EnvAdminHosts = "LYN_ADMIN_HOSTS"

	adminSessionKey = "_lyn_admin_auth"

	adminBodyLimit       = 1 << 20    // sign-in and RBAC requests
	adminInvokeBodyLimit = 32 << 20   // action arguments, which may hold a pasted CSV file
	adminAddressAttempts = 10         // sign-in attempts per address ...
	adminAddressWindow   = 60         // ... in this many seconds
	adminAccountAttempts = 20         // sign-in attempts per account ...
	adminAccountWindow   = 300        // ... in this many seconds, from addresses that haven't signed in to it
	adminKnownAddress    = 30 * 86400 // an address that signed in to an account is known to it this long
)

// AdminOptions configures NewAdmin.
type AdminOptions struct {
	Title            string
	Prefix           string
	Auth             *auth.Manager
	Permissions      *auth.PermissionManager
	DB               *db.Connection
	Guard            func(r *http.Request) bool
	Ability          string
	Authenticate     func(identity, password string, r *http.Request) (*auth.User, bool)
	BuiltInLogin     *bool
	RequireLogin     *bool
	AutoDiscover     *bool
	IncludeAll       bool
	AllowLoopbackDev *bool
	AllowedHosts     []string
	RPCPath          string
	StudioURL        string
}

// Admin serves the built-in Application Admin Console at `/_lyn/admin` (or a custom Prefix).
// Unlike Studio (which is dev-only), Admin works in both development and production with
// fail-closed production guards, built-in authentication, CSRF/Host/Origin checks, typed
// endpoint & RPC renderers, CSV import/export, Granular RBAC, and built-in documentation.
type Admin struct {
	RootDir          string
	App              *lyn.App
	Auth             *auth.Manager
	Permissions      *auth.PermissionManager
	DB               *db.Connection
	Title            string
	prefix           string
	Guard            func(r *http.Request) bool
	Ability          string
	Authenticate     func(identity, password string, r *http.Request) (*auth.User, bool)
	BuiltInLogin     bool
	RequireLogin     *bool
	AutoDiscover     bool
	IncludeAll       bool
	AllowLoopbackDev bool
	AllowedHosts     []string
	RPCPath          string
	StudioURL        string

	loginLimiter *auth.RateLimiter
	accounts     *adminAccountLimiter
	dummyOnce    sync.Once
	dummyHash    string
}

// HasAdminEnvCredentials reports whether LYN_ADMIN_PASSWORD or LYN_ADMIN_PASSWORD_HASH is set.
func HasAdminEnvCredentials() bool {
	return strings.TrimSpace(os.Getenv("LYN_ADMIN_PASSWORD_HASH")) != "" ||
		strings.TrimSpace(os.Getenv("LYN_ADMIN_PASSWORD")) != ""
}

func isProductionEnv() bool {
	return lyn.IsProduction()
}

// NewAdmin creates and mounts the `/_lyn/admin` Application Admin Console onto app.
// In production (`APP_ENV=production`), it fails closed with an error unless at least one of
// Guard, Ability, Authenticate, or LYN_ADMIN_PASSWORD* is configured.
func NewAdmin(rootDir string, app *lyn.App, opts ...AdminOptions) (*Admin, error) {
	var o AdminOptions
	if len(opts) > 0 {
		o = opts[0]
	}

	title := strings.TrimSpace(o.Title)
	if title == "" && app != nil && strings.TrimSpace(app.Config.Name) != "" {
		title = strings.TrimSpace(app.Config.Name) + " Admin" // lyn.json's "name"
	}
	if title == "" {
		title = "Lyn Admin"
	}
	prefix := "/" + strings.Trim(strings.TrimSpace(o.Prefix), "/")
	if prefix == "/" {
		prefix = AdminPrefixDefault
	}
	// The pages go there after signing in: "/\\other.example" and "/<tab>/other.example" are other sites to a browser
	if strings.ContainsFunc(prefix, unicode.IsControl) || strings.ContainsAny(prefix, `\?#`) || strings.Contains(prefix, "//") {
		return nil, fmt.Errorf("lyn: the Admin Console's prefix must be a plain path such as %q, not %q", AdminPrefixDefault, o.Prefix)
	}
	authMgr := o.Auth
	if authMgr == nil {
		authMgr = auth.Default
	}
	permMgr := o.Permissions
	if permMgr == nil {
		permMgr = auth.DefaultPermissions
	}
	builtInLogin := true
	if o.BuiltInLogin != nil {
		builtInLogin = *o.BuiltInLogin
	}
	autoDiscover := true
	if o.AutoDiscover != nil {
		autoDiscover = *o.AutoDiscover
	}
	allowLoopback := false
	if o.AllowLoopbackDev != nil {
		allowLoopback = *o.AllowLoopbackDev
	} else if app != nil && (app.Hot || app.Debug) && !isProductionEnv() {
		allowLoopback = true
	}
	rpcPath := strings.TrimSpace(o.RPCPath)
	if rpcPath == "" {
		rpcPath = "/_lyn/rpc"
	}
	studioURL := strings.TrimSpace(o.StudioURL)
	if studioURL == "" && app != nil && app.Studio != nil {
		studioURL = "/_lyn/studio"
	}
	if low := strings.ToLower(studioURL); studioURL != "" && (strings.ContainsFunc(studioURL, unicode.IsControl) || strings.Contains(studioURL, `\`) ||
		strings.HasPrefix(low, "//") || !strings.HasPrefix(low, "/") && !strings.HasPrefix(low, "http://") && !strings.HasPrefix(low, "https://")) {
		return nil, fmt.Errorf("lyn: the Admin Console's StudioURL must be a path or an http(s) URL, not %q", studioURL)
	}

	hasAuthCfg := o.Guard != nil || strings.TrimSpace(o.Ability) != "" || o.Authenticate != nil || HasAdminEnvCredentials()
	if isProductionEnv() && !hasAuthCfg {
		return nil, errors.New("lyn admin: refusing to mount unauthenticated Admin Console in production; configure Ability, Authenticate, Guard, or LYN_ADMIN_PASSWORD*")
	}

	a := &Admin{
		RootDir:          rootDir,
		App:              app,
		Auth:             authMgr,
		Permissions:      permMgr,
		DB:               o.DB,
		Title:            title,
		prefix:           prefix,
		Guard:            o.Guard,
		Ability:          strings.TrimSpace(o.Ability),
		Authenticate:     o.Authenticate,
		BuiltInLogin:     builtInLogin,
		RequireLogin:     o.RequireLogin,
		AutoDiscover:     autoDiscover,
		IncludeAll:       o.IncludeAll,
		AllowLoopbackDev: allowLoopback,
		AllowedHosts:     append([]string(nil), o.AllowedHosts...),
		RPCPath:          rpcPath,
		StudioURL:        studioURL,
		loginLimiter:     auth.NewRateLimiter(),
		accounts:         newAdminAccountLimiter(),
	}
	if app != nil {
		app.Admin = a
		app.AdminPrefix = a.prefix
	}
	return a, nil
}

// MustNewAdmin creates and mounts Admin onto app, panicking if production fail-closed checks fail.
func MustNewAdmin(rootDir string, app *lyn.App, opts ...AdminOptions) *Admin {
	a, err := NewAdmin(rootDir, app, opts...)
	if err != nil {
		panic(err)
	}
	return a
}

// Prefix returns the normalized mount prefix (default `"/_lyn/admin"`).
func (a *Admin) Prefix() string { return a.prefix }

// Handles reports whether path belongs to this Admin instance.
func (a *Admin) Handles(path string) bool {
	return path == a.prefix || strings.HasPrefix(path, a.prefix+"/")
}

func (a *Admin) activeDB() *db.Connection {
	if a.DB != nil {
		return a.DB
	}
	if a.Permissions != nil {
		if c := a.Permissions.ActiveDB(); c != nil {
			return c
		}
	}
	return defaultDB()
}

func (a *Admin) perms() *auth.PermissionManager {
	if a.Permissions != nil {
		return a.Permissions
	}
	return auth.DefaultPermissions
}

func (a *Admin) userCan(u *auth.User, ability string) bool {
	if u == nil || strings.TrimSpace(ability) == "" {
		return false
	}
	if a.Auth != nil && a.Auth.Can(u, ability) {
		return true
	}
	if pm := a.perms(); pm != nil && pm.Allowed(ability, u) {
		return true
	}
	return false
}

func (a *Admin) getDummyHash() string {
	a.dummyOnce.Do(func() {
		a.dummyHash, _ = auth.HashPassword("lyn-admin-dummy-password")
	})
	return a.dummyHash
}

// ServeHTTP handles all requests under the Admin prefix.
func (a *Admin) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	stripCORSHeaders(w.Header())
	w = &noCORSWriter{ResponseWriter: w}
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Content-Security-Policy", "frame-ancestors 'none'")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Referrer-Policy", "no-referrer")

	sub := strings.TrimPrefix(r.URL.Path, a.prefix)
	isAPI := strings.HasPrefix(sub, "/api/")

	// Always enforce Host allow-list (and loopback peer in unguarded dev-loopback mode)
	if errMsg := a.hostError(r); errMsg != "" {
		writeAdminJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": errMsg})
		return
	}
	if !a.configured() {
		// Nothing says who is an administrator, so any account the app knows could sign in. The Host
		// header is the client's own claim: only the peer address shows that this is a local request.
		if !isLocalClient(r) {
			writeAdminJSON(w, http.StatusForbidden, map[string]any{
				"ok":    false,
				"error": "Lyn Admin is restricted to localhost unless an Ability, Authenticate, or Guard is configured" + notLocalReason(r),
			})
			return
		}
	}

	// Built-in login page
	if sub == "/login" {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			writeAdminJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "Method Not Allowed"})
			return
		}
		if a.Guard == nil && a.signsInWithAccounts() {
			if err := a.accountsError(r.Context()); err != nil {
				a.writeClosed(w, r, false, err)
				return
			}
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write([]byte(a.renderLoginHTML(r)))
		}
		return
	}

	// Auth endpoints (accessible prior to admin session, still CSRF/Origin protected)
	if sub == "/api/login" || sub == "/api/logout" || sub == "/api/dev-login" {
		if msg := a.requireAdminCall(r); msg != "" {
			writeAdminJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": msg})
			return
		}
		switch sub {
		case "/api/login":
			a.apiLogin(w, r)
		case "/api/dev-login":
			a.apiDevLogin(w, r)
		default:
			a.apiLogout(w, r)
		}
		return
	}

	// Access control gate for Admin SPA & all protected APIs
	if a.writeAccessError(w, r, isAPI) {
		return
	}

	if sub == "" || sub == "/" {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			writeAdminJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "Method Not Allowed"})
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write([]byte(a.renderAdminHTML()))
		}
		return
	}

	if isAPI {
		if msg := a.requireAdminCall(r); msg != "" {
			writeAdminJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": msg})
			return
		}
		a.handleAPI(w, r, strings.TrimPrefix(sub, "/api/"))
		return
	}

	http.NotFound(w, r)
}

// -----------------------------------------------------------------------------
// Security Checks (Host, Origin, CSRF, Access Gate)

// inDevelopment reports whether the app this console belongs to is being developed.
func (a *Admin) inDevelopment() bool {
	return !isProductionEnv() && (a.AllowLoopbackDev || (a.App != nil && (a.App.Hot || a.App.Debug)))
}

func (a *Admin) hostError(r *http.Request) string {
	allowed := a.allowedHostNames()
	// With an access rule of its own, or a password on a server, the app may be reached by any name. While it is
	// developed, a password doesn't change what this check is for: another site's page reaching this machine
	// through DNS rebinding.
	ownRule := a.Guard != nil || a.Ability != "" || a.Authenticate != nil
	hasExplicitAuth := a.configured()
	if len(allowed) == 0 && (ownRule || (hasExplicitAuth && !a.inDevelopment())) {
		return ""
	}
	raw := strings.TrimSpace(r.Host)
	if raw == "" {
		return ""
	}
	name := bareHost(raw)
	for _, okHost := range allowed {
		if name == okHost {
			return ""
		}
	}
	if !hasExplicitAuth && isLoopbackName(name) {
		return ""
	}
	// (a name that is an IP address can't be rebound: a phone on the same network, with the password)
	if !ownRule && a.inDevelopment() && (isLoopbackName(name) || net.ParseIP(name) != nil) {
		return ""
	}
	shown := name
	if shown == "" {
		shown = strings.ToValidUTF8(raw, "\uFFFD")
	}
	return fmt.Sprintf("Lyn Admin does not answer to Host %q. Add %s=%s or pass AllowedHosts to dev.NewAdmin().", shown, EnvAdminHosts, shown)
}

func (a *Admin) allowedHostNames() []string {
	raw := append([]string(nil), a.AllowedHosts...)
	if env := strings.TrimSpace(os.Getenv(EnvAdminHosts)); env != "" {
		raw = append(raw, strings.Split(env, ",")...)
	}
	seen := make(map[string]bool)
	var out []string
	for _, h := range raw {
		name := bareHost(strings.TrimSpace(h))
		if name != "" && !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	return out
}

func (a *Admin) requireAdminCall(r *http.Request) string {
	if r.Header.Get(AdminHeader) != "1" {
		return "Missing " + AdminHeader + " header"
	}
	if !ownSite(r) {
		return "Cross-site requests to Lyn Admin are not allowed"
	}
	if !originAllowed(r) {
		return "Cross-origin requests to Lyn Admin are not allowed"
	}
	return ""
}

// shouldRequireLogin reports whether the console asks for a sign-in. The error says that it can't be told: the app may
// have accounts, and its database doesn't answer.
func (a *Admin) shouldRequireLogin(ctx context.Context) (bool, error) {
	if a.RequireLogin != nil {
		return *a.RequireLogin, nil
	}
	if a.Ability != "" || a.Authenticate != nil || HasAdminEnvCredentials() || a.Auth != nil && a.Auth.Provider != nil {
		return true, nil
	}
	return a.usersTable(ctx)
}

// signsInWithAccounts reports whether people sign in with the app's accounts, or could if it has any.
func (a *Admin) signsInWithAccounts() bool {
	return a.Authenticate == nil && !HasAdminEnvCredentials() && (a.RequireLogin == nil || *a.RequireLogin || a.Ability != "")
}

func (a *Admin) hasAuthBackend(ctx context.Context) bool {
	if a.Authenticate != nil || HasAdminEnvCredentials() || a.Auth != nil && a.Auth.Provider != nil {
		return true
	}
	there, _ := a.usersTable(ctx)
	return there
}

// registeredDBs lists the app's connections (a variable for tests).
var registeredDBs = db.Connections

// accountsTimeout is how long the console waits for a database that doesn't answer.
const accountsTimeout = 5 * time.Second

// usersTable reports whether the app's database has a table users. An error is not a "no": that would open the console.
func (a *Admin) usersTable(ctx context.Context) (bool, error) {
	conn := a.activeDB()
	if conn == nil {
		for _, c := range registeredDBs() {
			if c.Name == "default" { // registered, and not even its driver takes the address
				return false, errors.New("the default database connection can't be opened")
			}
		}
		return false, nil
	}
	ctx, cancel := context.WithTimeout(ctx, accountsTimeout)
	defer cancel()
	tables, err := conn.Tables(ctx)
	return slices.Contains(tables, "users"), err
}

// accountsError says why the app's accounts can't be read, or nil.
func (a *Admin) accountsError(ctx context.Context) error {
	there, err := a.usersTable(ctx)
	if err != nil || !there || a.Auth != nil && a.Auth.Provider != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, accountsTimeout)
	defer cancel()
	_, err = a.activeDB().Table("users").Limit(1).Get(ctx)
	return err
}

// writeClosed refuses everybody while the accounts can't be read.
func (a *Admin) writeClosed(w http.ResponseWriter, r *http.Request, isAPI bool, err error) {
	log.Printf("[lyn] the Admin Console stays closed: its accounts can't be read: %s", mask.Message(err.Error()))
	const reason = "The app's accounts can't be read right now, so the Admin Console stays closed. The terminal or log of the server says why."
	if isAPI || wantsJSON(r) {
		writeAdminJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": reason})
		return
	}
	a.writeForbiddenPage(w, reason)
}

func (a *Admin) writeForbiddenPage(w http.ResponseWriter, reason string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusForbidden)
	_, _ = w.Write([]byte(a.renderForbiddenHTML(reason)))
}

func wantsJSON(r *http.Request) bool {
	return strings.Contains(strings.ToLower(r.Header.Get("Accept")), "application/json")
}

// adminSessionUser returns the account signed in to the console. ended is true when r's session had
// signed in to the console but that no longer counts (the account is gone, its password changed or its
// sessions were revoked): the app sign-in in the same session then must not let it in either.
func (a *Admin) adminSessionUser(r *http.Request) (u *auth.User, ended bool) {
	if a.Auth == nil || a.Auth.Sessions == nil {
		return nil, false
	}
	sess := a.Auth.Sessions.Lookup(r)
	if sess == nil {
		return nil, false
	}
	if _, ok := sess.GetValue(adminSessionKey); !ok {
		return nil, false
	}
	s, ok := auth.SessionValue[adminSession](sess, adminSessionKey) // a stored session holds it as JSON
	if !ok || s.User == nil || a.Auth.Revoked(s.User.ID, s.At) {
		return nil, true
	}
	if s.Source != adminFromLogin {
		switch s.Via {
		case signedInByPassword:
		case signedInQuickly:
			// No password backs it, so it is good only where the quick sign-in itself is: at this computer, and
			// while nothing else says who may come in
			if !a.isLocalDevQuickLoginAllowed(r) {
				return nil, true
			}
		default: // from before sessions said how they began; a visitor of a tunnel may have made it
			return nil, true
		}
	}
	u = a.currentAdminUser(r.Context(), s)
	if u == nil || (s.Source != adminFromLogin && passwordMark(u) != s.PasswordMark) {
		return nil, true
	}
	return u, false
}

// How an account of the provider or the users table signed in to the console.
const (
	signedInByPassword = "password"
	signedInQuickly    = "quick"
)

// adminSession is what signing in to the console stores in the session.
type adminSession struct {
	User   *auth.User
	At     time.Time
	Source adminUserSource
	Via    string // signedInByPassword or signedInQuickly
	// PasswordMark is a digest of the account's password hash at sign-in, as currentAdminUser read it.
	PasswordMark string
}

func passwordMark(u *auth.User) string {
	sum := sha256.Sum256([]byte("lyn-admin-session:" + u.PasswordHash))
	return hex.EncodeToString(sum[:])
}

// adminUserSource says where a console account came from, and so where to look it up again.
type adminUserSource int

const (
	adminFromLogin    adminUserSource = iota // LYN_ADMIN_* or Authenticate: nothing to look up
	adminFromProvider                        // Auth.Provider
	adminFromDB                              // the users table
)

// currentAdminUser re-reads a console account from where it signed in from, so that a deletion or a
// demotion takes effect on the next request instead of when the session ends.
func (a *Admin) currentAdminUser(ctx context.Context, s adminSession) *auth.User {
	switch s.Source {
	case adminFromProvider:
		if a.Auth.Provider == nil {
			return nil
		}
		u, err := a.Auth.Provider.FindByID(s.User.ID)
		if err != nil {
			return nil
		}
		return u
	case adminFromDB:
		conn := a.activeDB()
		if conn == nil {
			return nil
		}
		// The id column may be a number or text, and some drivers refuse to compare the two.
		ids := []any{s.User.ID}
		if n, err := strconv.ParseInt(s.User.ID, 10, 64); err == nil {
			ids = []any{n, s.User.ID}
		}
		for _, id := range ids {
			if row, err := conn.Table("users").WhereEq("id", id).First(ctx); err == nil && row != nil {
				return userFromRow(row)
			}
		}
		return nil
	}
	return s.User
}

func rowPasswordHash(row map[string]any) string {
	for _, col := range []string{"password_hash", "password"} {
		if s, ok := row[col].(string); ok {
			return s
		}
	}
	return ""
}

// rowText is a column of row as text: "" when the table has no such column or it is NULL.
func rowText(row map[string]any, col string) string {
	if v := row[col]; v != nil {
		return fmt.Sprint(v)
	}
	return ""
}

func userFromRow(row map[string]any) *auth.User {
	return &auth.User{
		ID:           rowText(row, "id"),
		Name:         rowText(row, "name"),
		Email:        rowText(row, "email"),
		Role:         rowText(row, "role"),
		PasswordHash: rowPasswordHash(row),
	}
}

// enforcer is the App's policy enforcer or, when it has none, the console's own auth manager.
func (a *Admin) enforcer() lyn.PolicyEnforcer {
	if a.App != nil && a.App.Enforcer != nil {
		return a.App.Enforcer
	}
	if a.Auth != nil {
		return a.Auth
	}
	return nil
}

func (a *Admin) activeAdminUser(r *http.Request) *auth.User {
	if u, ended := a.adminSessionUser(r); u != nil || ended {
		return u
	}
	if a.Auth != nil {
		return a.Auth.User(r)
	}
	return nil
}

func (a *Admin) writeAccessError(w http.ResponseWriter, r *http.Request, isAPI bool) bool {
	if a.Guard != nil { // (the app's own rule: whether it needs the accounts is its business)
		if !a.Guard(r) {
			a.writeForbidden(w, isAPI, "Forbidden", "Your request was rejected by the configured admin guard.")
			return true
		}
		return false
	}

	needsLogin, err := a.shouldRequireLogin(r.Context())
	if err != nil {
		a.writeClosed(w, r, isAPI, err)
		return true
	}
	// closed answers instead of a refusal that may only come from accounts, or their roles, that can't be read
	closed := func(accounts bool) bool {
		if accounts {
			if err := a.accountsError(r.Context()); err != nil {
				a.writeClosed(w, r, isAPI, err)
				return true
			}
		}
		return false
	}
	adminSess, ended := a.adminSessionUser(r)
	var authUser *auth.User
	if a.Auth != nil && !ended {
		authUser = a.Auth.User(r)
	}

	if a.Ability != "" {
		active := adminSess
		if active == nil {
			active = authUser
		}
		if active == nil {
			if !closed(a.signsInWithAccounts()) {
				a.writeUnauthenticated(w, r, isAPI)
			}
			return true
		}
		if !a.userCan(active, a.Ability) {
			if !closed(true) {
				a.writeForbidden(w, isAPI, "Forbidden", fmt.Sprintf("Signed-in account lacks the required %q permission.", a.Ability))
			}
			return true
		}
		return false
	}

	if needsLogin {
		if adminSess == nil {
			if !closed(a.signsInWithAccounts()) {
				a.writeUnauthenticated(w, r, isAPI)
			}
			return true
		}
		if msg := a.notAdministrator(adminSess); msg != "" {
			if !closed(true) {
				a.writeForbidden(w, isAPI, msg, msg)
			}
			return true
		}
		return false
	}

	if a.AllowLoopbackDev {
		if !isLocalClient(r) {
			writeAdminJSON(w, http.StatusForbidden, map[string]any{
				"ok":    false,
				"error": "Lyn Admin is restricted to localhost in dev mode unless an Ability, Authenticate, or Guard is configured" + notLocalReason(r),
			})
			return true
		}
		return false
	}

	writeAdminJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "Forbidden"})
	return true
}

// writeForbidden refuses with 403: the API with message, a page with reason.
func (a *Admin) writeForbidden(w http.ResponseWriter, isAPI bool, message, reason string) {
	if isAPI {
		writeAdminJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": message})
		return
	}
	a.writeForbiddenPage(w, reason)
}

// notAdministrator returns why u may not enter a console that has no Ability, Guard, Authenticate or
// LYN_ADMIN_PASSWORD, or "". Every customer has an account and a password too.
func (a *Admin) notAdministrator(u *auth.User) string {
	if a.configured() {
		return ""
	}
	if _, full := a.heldBy(u); full {
		return ""
	}
	return "Only administrators may enter: accounts with the role admin or the permission *. Set Ability in dev.NewAdmin() to let others in."
}

func (a *Admin) writeUnauthenticated(w http.ResponseWriter, r *http.Request, isAPI bool) {
	if !isAPI && !wantsJSON(r) {
		if a.BuiltInLogin {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(a.renderLoginHTML(r)))
			return
		}
		http.Redirect(w, r, lyn.URL("/login"), http.StatusFound)
		return
	}
	writeAdminJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "Unauthenticated"})
}

// -----------------------------------------------------------------------------
// Login, Dev Quick Sign-In, Logout

func (a *Admin) apiLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		writeAdminJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "Method Not Allowed"})
		return
	}

	address := auth.ClientNetwork(r)
	if a.loginLimiter != nil {
		if err := a.loginLimiter.Hit(w, "lyn_admin_login:"+address, adminAddressAttempts, adminAddressWindow); err != nil {
			retry := w.Header().Get("Retry-After")
			writeAdminJSON(w, http.StatusTooManyRequests, map[string]any{
				"ok":    false,
				"error": "Too many login attempts. Try again in " + retry + "s.",
			})
			return
		}
	}

	var payload struct {
		Email    string `json:"email"`
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := decodeAdminBody(w, r, adminBodyLimit, &payload); err != nil {
		writeAdminBodyError(w, err)
		return
	}
	identity := strings.TrimSpace(payload.Email)
	if identity == "" {
		identity = strings.TrimSpace(payload.Username)
	}
	password := payload.Password
	if identity == "" || password == "" {
		writeAdminJSON(w, http.StatusUnprocessableEntity, map[string]any{
			"ok":    false,
			"error": "Email/username and password are required.",
		})
		return
	}

	// Per account too: the address limit alone lets many addresses guess one password between them. An
	// address that has signed in to the account isn't held up by the others, so they can't lock its owner out.
	accountSum := sha256.Sum256([]byte(strings.ToLower(identity)))
	account := hex.EncodeToString(accountSum[:])
	if a.accounts != nil {
		if retry, ok := a.accounts.attempt(account, address); !ok {
			w.Header().Set("Retry-After", strconv.Itoa(retry))
			writeAdminJSON(w, http.StatusTooManyRequests, map[string]any{
				"ok":    false,
				"error": fmt.Sprintf("Too many login attempts. Try again in %ds.", retry),
			})
			return
		}
	}

	var user *auth.User
	source := adminFromLogin
	if a.Authenticate != nil {
		if u, ok := a.Authenticate(identity, password, r); ok {
			if u != nil {
				user = u
			} else {
				user = &auth.User{ID: identity, Name: identity, Email: identity, Role: "admin"}
			}
		}
	} else if HasAdminEnvCredentials() {
		envUser := strings.TrimSpace(os.Getenv("LYN_ADMIN_EMAIL"))
		if envUser == "" {
			envUser = strings.TrimSpace(os.Getenv("LYN_ADMIN_USER"))
		}
		if envUser == "" {
			envUser = "admin"
		}
		envHash := strings.TrimSpace(os.Getenv("LYN_ADMIN_PASSWORD_HASH"))
		envPass := strings.TrimSpace(os.Getenv("LYN_ADMIN_PASSWORD"))
		userOk := subtle.ConstantTimeCompare([]byte(strings.ToLower(envUser)), []byte(strings.ToLower(identity))) == 1
		passOk := false
		if envHash != "" {
			passOk = auth.VerifyPassword(password, envHash)
		} else if envPass != "" {
			// Compare digests: ConstantTimeCompare returns at once for different lengths.
			want, got := sha256.Sum256([]byte(envPass)), sha256.Sum256([]byte(password))
			passOk = subtle.ConstantTimeCompare(want[:], got[:]) == 1
		}
		if userOk && passOk {
			user = &auth.User{ID: "env-admin", Name: envUser, Email: envUser, Role: "admin"}
		}
	} else if a.Auth != nil && a.Auth.Provider != nil {
		found, err := a.Auth.Provider.FindByEmail(identity)
		if err != nil { // (or there is no such account: how a provider says so is its own business)
			if err := a.accountsError(r.Context()); err != nil {
				a.writeClosed(w, r, true, err)
				return
			}
		}
		if err != nil || found == nil || found.PasswordHash == "" {
			_ = auth.VerifyPassword(password, a.getDummyHash())
		} else if auth.VerifyPassword(password, found.PasswordHash) {
			user, source = found, adminFromProvider
		}
	} else {
		there, err := a.usersTable(r.Context())
		var row map[string]any
		for _, email := range []string{strings.ToLower(identity), identity} {
			if there && err == nil && row == nil {
				row, err = a.activeDB().Table("users").WhereEq("email", email).First(r.Context())
			}
		}
		if err != nil {
			a.writeClosed(w, r, true, err)
			return
		}
		if !there {
			writeAdminJSON(w, http.StatusBadRequest, map[string]any{
				"ok":    false,
				"error": "No authentication backend configured. Set auth.Default.Provider, LYN_ADMIN_PASSWORD, or pass Authenticate to dev.NewAdmin().",
			})
			return
		}
		if hash := rowPasswordHash(row); hash == "" {
			_ = auth.VerifyPassword(password, a.getDummyHash())
		} else if auth.VerifyPassword(password, hash) {
			user, source = userFromRow(row), adminFromDB
		}
	}

	if user == nil {
		writeAdminJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "Invalid email/username or password."})
		return
	}
	refused := a.Ability != "" && !a.userCan(user, a.Ability)
	msg := a.notAdministrator(user)
	if refused || msg != "" { // unless that is because roles can't be read
		if err := a.accountsError(r.Context()); err != nil {
			a.writeClosed(w, r, true, err)
			return
		}
	}
	if refused {
		writeAdminJSON(w, http.StatusForbidden, map[string]any{
			"ok":    false,
			"error": fmt.Sprintf("Account does not have the required %q permission.", a.Ability),
		})
		return
	}

	if msg != "" {
		writeAdminJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": msg})
		return
	}

	a.establishAdminSession(w, r, user, source, signedInByPassword)
	if a.accounts != nil {
		// (the address's count stays: signing in to an account of your own must not buy more guesses at another)
		a.accounts.signedIn(account, address)
	}
	writeAdminJSON(w, http.StatusOK, map[string]any{"ok": true, "user": normalizeUserMap(user)})
}

func (a *Admin) apiDevLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		writeAdminJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "Method Not Allowed"})
		return
	}
	if !a.isLocalDevQuickLoginAllowed(r) {
		writeAdminJSON(w, http.StatusForbidden, map[string]any{
			"ok":    false,
			"error": "Quick admin picker is only available on localhost in development",
		})
		return
	}
	var payload struct {
		ID jsonID `json:"id"`
	}
	if err := decodeAdminBody(w, r, adminBodyLimit, &payload); err != nil {
		writeAdminBodyError(w, err)
		return
	}
	targetID := string(payload.ID)
	if targetID == "" {
		writeAdminJSON(w, http.StatusUnprocessableEntity, map[string]any{"ok": false, "error": "Specify an admin account id"})
		return
	}

	if err := a.accountsError(r.Context()); err != nil {
		a.writeClosed(w, r, true, err)
		return
	}
	var picked *auth.User
	for _, acc := range a.devAdminAccounts(r) {
		if acc.ID == targetID {
			picked = acc
			break
		}
	}
	if picked == nil {
		writeAdminJSON(w, http.StatusForbidden, map[string]any{
			"ok":    false,
			"error": "Admin account not found or does not have an admin role",
		})
		return
	}

	source := adminFromDB
	if a.Auth != nil && a.Auth.Provider != nil {
		if u, err := a.Auth.Provider.FindByID(picked.ID); err == nil && u != nil {
			source = adminFromProvider
		}
	}
	a.establishAdminSession(w, r, picked, source, signedInQuickly)
	writeAdminJSON(w, http.StatusOK, map[string]any{"ok": true, "user": normalizeUserMap(picked)})
}

func (a *Admin) apiLogout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		writeAdminJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "Method Not Allowed"})
		return
	}
	if a.Auth != nil {
		if a.Auth.Sessions != nil {
			if sess := a.Auth.Sessions.Lookup(r); sess != nil {
				sess.Delete(adminSessionKey)
			}
		}
		a.Auth.Logout(w, r)
	}
	writeAdminJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *Admin) establishAdminSession(w http.ResponseWriter, r *http.Request, u *auth.User, source adminUserSource, via string) {
	if a.Auth == nil || a.Auth.Sessions == nil {
		return
	}
	a.Auth.Login(w, r, u)
	// Store admin session marker on the rotated session
	// Login wrote Set-Cookie; read the same session via a tiny helper or direct lookup on r's cookie?
	// Wait: after Login rotates sess.ID, r still carries the old cookie! Let's look up via Set-Cookie or store directly!
	if sid := extractSetCookieVal(w.Header(), a.Auth.Sessions.CookieName); sid != "" {
		req2 := r.Clone(r.Context())
		req2.Header = r.Header.Clone()
		req2.Header.Del("Cookie")
		req2.AddCookie(&http.Cookie{Name: a.Auth.Sessions.CookieName, Value: sid})
		if sess := a.Auth.Sessions.Lookup(req2); sess != nil {
			s := adminSession{User: u, At: time.Now(), Source: source, Via: via}
			if cur := a.currentAdminUser(r.Context(), s); cur != nil {
				s.PasswordMark = passwordMark(cur)
			}
			sess.Set(adminSessionKey, s)
		}
	}
}

func extractSetCookieVal(h http.Header, name string) string {
	var found string
	prefix := name + "="
	for _, sc := range h.Values("Set-Cookie") {
		if strings.HasPrefix(sc, prefix) {
			rest := strings.TrimPrefix(sc, prefix)
			if semi := strings.IndexByte(rest, ';'); semi >= 0 {
				rest = rest[:semi]
			}
			found = rest
		}
	}
	return found
}

// isLocalDevQuickLoginAllowed reports whether r may sign in without a password: only the developer, on the machine
// the app runs on (isLocalClient: a tunnel or proxy on this machine connects from 127.0.0.1 too, for visitors from
// anywhere), and only while nothing else says who may come in. The Host must be this machine's as well: a name that is
// merely allowed may be the tunnel's own.
func (a *Admin) isLocalDevQuickLoginAllowed(r *http.Request) bool {
	if !a.AllowLoopbackDev || a.configured() || isProductionEnv() {
		return false
	}
	return isLoopbackName(bareHost(r.Host)) && isLocalClient(r)
}

func (a *Admin) devAdminAccounts(r *http.Request) []*auth.User {
	if !a.isLocalDevQuickLoginAllowed(r) {
		return nil
	}
	all := a.allUsers(r.Context())
	if a.Auth == nil || a.Auth.Provider == nil { // the first 200 of the table: the administrators may come after them
		if rows, err := a.usersWithRole(r.Context()); err == nil {
			all = append(all, rows...)
		}
	}
	seen := map[string]bool{}
	var admins []*auth.User
	for _, u := range all {
		if isAdminRoleName(u.Role) && !seen[u.ID] {
			seen[u.ID] = true
			cp := *u
			cp.PasswordHash = ""
			admins = append(admins, &cp)
		}
	}
	return admins
}

// usersWithRole reads the administrators in the table users, at most 200.
func (a *Admin) usersWithRole(ctx context.Context) ([]*auth.User, error) {
	if there, err := a.usersTable(ctx); !there {
		return nil, err
	}
	var names []any
	for _, name := range adminRoleNames {
		names = append(names, name, strings.ToUpper(name), strings.ToUpper(name[:1])+name[1:])
	}
	return usersOf(ctx, a.activeDB().Table("users").WhereIn("role", names))
}

// usersOf returns the first 200 accounts of a query of the table users.
func usersOf(ctx context.Context, q *db.Query) ([]*auth.User, error) {
	rows, err := q.OrderBy("id", "asc").Limit(200).Get(ctx)
	out := make([]*auth.User, 0, len(rows))
	for _, row := range rows {
		out = append(out, userFromRow(row))
	}
	return out, err
}

func (a *Admin) allUsers(ctx context.Context) []*auth.User {
	if a.Auth != nil && a.Auth.Provider != nil {
		if list, err := a.Auth.Provider.ListUsers(); err == nil && len(list) > 0 {
			return list
		}
	}
	if there, _ := a.usersTable(ctx); there {
		if out, err := usersOf(ctx, a.activeDB().Table("users")); err == nil {
			return out
		}
	}
	return nil
}

// -----------------------------------------------------------------------------
// API Router (schema, invoke, rbac*)

func (a *Admin) handleAPI(w http.ResponseWriter, r *http.Request, action string) {
	if (action == "rbac" || strings.HasPrefix(action, "rbac/")) && !a.mayManageRbac(r) {
		writeAdminJSON(w, http.StatusForbidden, map[string]any{
			"ok":    false,
			"error": fmt.Sprintf("Managing access control needs an admin role or the %q permission.", adminRbacAbility),
		})
		return
	}
	switch action {
	case "schema":
		a.apiSchema(w, r)
	case "docs":
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET")
			writeAdminJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "Method Not Allowed"})
			return
		}
		out := map[string]any{"ok": true}
		for k, v := range adminDocs() {
			out[k] = v
		}
		writeAdminJSON(w, http.StatusOK, out)
	case "invoke":
		a.apiInvoke(w, r)
	case "rbac":
		a.apiRbacState(w, r)
	case "rbac/permissions":
		a.apiRbacPermissions(w, r)
	case "rbac/roles":
		a.apiRbacRoles(w, r)
	case "rbac/groups":
		a.apiRbacGroups(w, r)
	case "rbac/inspect":
		a.apiRbacInspect(w, r)
	default:
		writeAdminJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "Unknown admin API endpoint"})
	}
}

func (a *Admin) apiSchema(w http.ResponseWriter, r *http.Request) {
	filterByUser := a.Ability != "" || a.Guard != nil
	disc := a.Discover(r, filterByUser)

	byType := map[string]int{}
	endpointsCount, rpcsCount, adminRpcsCount := 0, 0, 0
	for _, it := range disc.Items {
		byType[it.Type]++
		switch it.Kind {
		case "endpoint":
			endpointsCount++
		case "rpc":
			rpcsCount++
		default:
			adminRpcsCount++
		}
	}

	user := a.activeAdminUser(r)
	var userMap map[string]any
	if user != nil {
		userMap = normalizeUserMap(user)
	}

	pm := a.perms()
	permObjects := pm.DiscoverInDir(r.Context(), a.RootDir)
	roles, _ := pm.ListRoles(r.Context())
	groups, _ := pm.ListUserGroups(r.Context())

	mode := "dev-loopback"
	if a.Guard != nil || a.Ability != "" || a.Authenticate != nil || HasAdminEnvCredentials() {
		mode = "guarded"
	}

	writeAdminJSON(w, http.StatusOK, map[string]any{
		"ok":             true,
		"title":          a.Title,
		"prefix":         lyn.URL(a.prefix),
		"framework":      portFramework(configOf(a.App)),
		"features":       AdminFeatures,
		"text":           adminText(),
		"rpcPath":        lyn.URL(a.RPCPath),
		"studioUrl":      lyn.URL(a.StudioURL),
		"mode":           mode,
		"loggedIn":       user != nil,
		"loginAvailable": a.hasAuthBackend(r.Context()),
		"user":           userMap,
		"rbacSummary": map[string]int{
			"permissions": len(permObjects),
			"roles":       len(roles),
			"groups":      len(groups),
		},
		"counts": map[string]any{
			"total":     len(disc.Items),
			"groups":    len(disc.Groups),
			"endpoints": endpointsCount,
			"rpcs":      rpcsCount,
			"adminRpcs": adminRpcsCount,
			"byType":    byType,
		},
		"groups": disc.Groups,
		"items":  disc.Items,
	})
}

func (a *Admin) apiInvoke(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		writeAdminJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "Method Not Allowed"})
		return
	}
	var payload struct {
		ID   string         `json:"id"`
		Args map[string]any `json:"args"`
	}
	if err := decodeAdminBody(w, r, adminInvokeBodyLimit, &payload); err != nil {
		writeAdminBodyError(w, err)
		return
	}
	if strings.TrimSpace(payload.ID) == "" {
		writeAdminJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "Specify an admin item id"})
		return
	}
	id := strings.TrimSpace(payload.ID)
	if payload.Args == nil {
		payload.Args = map[string]any{}
	}

	disc := a.Discover(r, false)
	target, ok := disc.Handlers[id]
	if !ok {
		writeAdminJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": fmt.Sprintf("Unknown admin action %q", id)})
		return
	}
	if !a.canUserAccessItem(r, target.Item) {
		writeAdminJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "Forbidden"})
		return
	}

	ctx := lyn.WithHTTP(r.Context(), w, r)
	t0 := time.Now()
	result, err := target.Invoke(ctx, w, r, payload.Args)
	ms := float64(time.Since(t0).Microseconds()) / 1000.0

	if err != nil {
		var rpcErr *lyn.RpcError
		if errors.As(err, &rpcErr) {
			status := rpcErr.Status
			if status == 0 {
				status = http.StatusBadRequest
			}
			body := map[string]any{
				"ok":         false,
				"status":     status,
				"error":      mask.Message(rpcErr.Message),
				"durationMs": ms,
			}
			if rpcErr.Data != nil {
				body["data"] = rpcErr.Data
				if m, ok := rpcErr.Data.(map[string]any); ok {
					if errs, has := m["errors"]; has {
						body["errors"] = errs
					}
				}
			}
			writeAdminJSON(w, status, body)
			return
		}
		msg := "Internal Server Error"
		log.Printf("[lyn] admin action %s failed: %s", strconv.Quote(id), mask.Secrets(err.Error()))
		if a.inDevelopment() && IsLocalDevRequest(r) {
			msg = mask.Message(err.Error())
		}
		writeAdminJSON(w, http.StatusInternalServerError, map[string]any{
			"ok":         false,
			"status":     http.StatusInternalServerError,
			"error":      msg,
			"durationMs": ms,
		})
		return
	}

	if resp, ok := result.(*lyn.Response); ok && resp != nil {
		var decoded any
		if json.Unmarshal(resp.Body, &decoded) != nil {
			decoded = string(resp.Body)
		}
		status := resp.Status
		if status == 0 {
			status = http.StatusOK
		}
		httpCode := http.StatusOK
		if status >= 400 {
			httpCode = status
		}
		writeAdminJSON(w, httpCode, map[string]any{
			"ok":         status < 400,
			"status":     status,
			"result":     decoded,
			"durationMs": ms,
		})
		return
	}

	writeAdminJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"status":     http.StatusOK,
		"result":     result,
		"durationMs": ms,
	})
}

// -----------------------------------------------------------------------------
// RBAC API Endpoints (`/_lyn/admin/api/rbac*`)

func (a *Admin) apiRbacState(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		writeAdminJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "Method Not Allowed"})
		return
	}
	pm := a.perms() // (its tables are made by the first change, not by looking)
	roles, err := pm.ListRoles(r.Context())
	if err != nil {
		writeAdminError(w, http.StatusInternalServerError, err)
		return
	}
	groups, err := pm.ListUserGroups(r.Context())
	if err != nil {
		writeAdminError(w, http.StatusInternalServerError, err)
		return
	}
	perms := pm.DiscoverInDir(r.Context(), a.RootDir)
	rawUsers := a.allUsers(r.Context())
	users := make([]map[string]any, 0, len(rawUsers))
	for _, u := range rawUsers {
		users = append(users, normalizeUserMap(u))
	}
	if perms == nil {
		perms = []auth.PermissionObject{}
	}

	writeAdminJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"dbAvailable": true, // Both SQL DB and thread-safe in-memory fallback support full CRUD
		"storageMode": pm.StorageMode(),
		"permissions": perms,
		"roles":       roles,
		"groups":      groups,
		"users":       users,
	})
}

func (a *Admin) apiRbacPermissions(w http.ResponseWriter, r *http.Request) {
	pm := a.perms()
	switch r.Method {
	case http.MethodPost:
		var body struct {
			Key         string `json:"key"`
			Label       string `json:"label"`
			Category    string `json:"category"`
			Description string `json:"description"`
		}
		if err := decodeAdminBody(w, r, adminBodyLimit, &body); err != nil {
			writeAdminBodyError(w, err)
			return
		}
		if denied := a.rbacActor(r).lacks([]string{body.Key}); denied != "" {
			writeRbacDenied(w, denied)
			return
		}
		saved, err := pm.SaveCustomPermission(r.Context(), body.Key, body.Label, body.Category, body.Description)
		if err != nil {
			writeAdminError(w, http.StatusUnprocessableEntity, err)
			return
		}
		writeAdminJSON(w, http.StatusOK, map[string]any{"ok": true, "permission": saved})

	case http.MethodDelete:
		var body struct {
			Key string `json:"key"`
		}
		_ = decodeAdminBody(w, r, adminBodyLimit, &body)
		if body.Key == "" {
			body.Key = r.URL.Query().Get("key")
		}
		if strings.TrimSpace(body.Key) == "" {
			writeAdminJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "Permission key is required"})
			return
		}
		if denied := a.rbacActor(r).lacks([]string{body.Key}); denied != "" {
			writeRbacDenied(w, denied)
			return
		}
		deleted, err := pm.DeleteCustomPermission(r.Context(), body.Key)
		if err != nil {
			writeAdminError(w, http.StatusUnprocessableEntity, err)
			return
		}
		writeAdminJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted": deleted})

	default:
		w.Header().Set("Allow", "POST, DELETE")
		writeAdminJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "Method Not Allowed"})
	}
}

func (a *Admin) apiRbacRoles(w http.ResponseWriter, r *http.Request) {
	pm := a.perms()
	switch r.Method {
	case http.MethodPost:
		var body struct {
			ID          int64    `json:"id"`
			Name        string   `json:"name"`
			Slug        string   `json:"slug"`
			Description string   `json:"description"`
			Permissions []string `json:"permissions"`
		}
		if err := decodeAdminBody(w, r, adminBodyLimit, &body); err != nil {
			writeAdminBodyError(w, err)
			return
		}
		if body.Permissions == nil {
			body.Permissions = []string{}
		}
		actor := a.rbacActor(r)
		denied := actor.lacks(body.Permissions)
		if denied == "" && body.ID > 0 {
			denied = actor.lacksRoles(r.Context(), pm, []int64{body.ID})
		}
		if denied != "" {
			writeRbacDenied(w, denied)
			return
		}
		var role *auth.Role
		var err error
		if body.ID > 0 {
			role, err = pm.UpdateRole(r.Context(), body.ID, body.Name, body.Description, body.Permissions, body.Slug)
		} else {
			role, err = pm.CreateRole(r.Context(), body.Name, body.Slug, body.Description, body.Permissions)
		}
		if err != nil {
			writeAdminError(w, http.StatusUnprocessableEntity, err)
			return
		}
		writeAdminJSON(w, http.StatusOK, map[string]any{"ok": true, "role": role})

	case http.MethodDelete:
		var body struct {
			ID int64 `json:"id"`
		}
		_ = decodeAdminBody(w, r, adminBodyLimit, &body)
		if body.ID <= 0 {
			body.ID, _ = strconv.ParseInt(r.URL.Query().Get("id"), 10, 64)
		}
		if body.ID <= 0 {
			writeAdminJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "Role id is required"})
			return
		}
		if denied := a.rbacActor(r).lacksRoles(r.Context(), pm, []int64{body.ID}); denied != "" {
			writeRbacDenied(w, denied)
			return
		}
		deleted, err := pm.DeleteRole(r.Context(), body.ID)
		if err != nil {
			writeAdminError(w, http.StatusUnprocessableEntity, err)
			return
		}
		writeAdminJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted": deleted})

	default:
		w.Header().Set("Allow", "POST, DELETE")
		writeAdminJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "Method Not Allowed"})
	}
}

func (a *Admin) apiRbacGroups(w http.ResponseWriter, r *http.Request) {
	pm := a.perms()
	switch r.Method {
	case http.MethodPost:
		var body struct {
			ID          int64    `json:"id"`
			Name        string   `json:"name"`
			Slug        string   `json:"slug"`
			Description string   `json:"description"`
			RoleIDs     []int64  `json:"roleIds"`
			MemberIDs   []string `json:"memberIds"`
		}
		if err := decodeAdminBody(w, r, adminBodyLimit, &body); err != nil {
			writeAdminBodyError(w, err)
			return
		}
		if body.RoleIDs == nil {
			body.RoleIDs = []int64{}
		}
		if body.MemberIDs == nil {
			body.MemberIDs = []string{}
		}
		actor := a.rbacActor(r)
		denied := actor.lacksRoles(r.Context(), pm, body.RoleIDs)
		if denied == "" && body.ID > 0 {
			denied = actor.lacksGroup(r.Context(), pm, body.ID)
		}
		if denied != "" {
			writeRbacDenied(w, denied)
			return
		}
		var group *auth.UserGroup
		var err error
		if body.ID > 0 {
			group, err = pm.UpdateUserGroup(r.Context(), body.ID, body.Name, body.Description, body.RoleIDs, body.MemberIDs, body.Slug)
		} else {
			group, err = pm.CreateUserGroup(r.Context(), body.Name, body.Slug, body.Description, body.RoleIDs, body.MemberIDs)
		}
		if err != nil {
			writeAdminError(w, http.StatusUnprocessableEntity, err)
			return
		}
		writeAdminJSON(w, http.StatusOK, map[string]any{"ok": true, "group": group})

	case http.MethodDelete:
		var body struct {
			ID int64 `json:"id"`
		}
		_ = decodeAdminBody(w, r, adminBodyLimit, &body)
		if body.ID <= 0 {
			body.ID, _ = strconv.ParseInt(r.URL.Query().Get("id"), 10, 64)
		}
		if body.ID <= 0 {
			writeAdminJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "User group id is required"})
			return
		}
		if denied := a.rbacActor(r).lacksGroup(r.Context(), pm, body.ID); denied != "" {
			writeRbacDenied(w, denied)
			return
		}
		deleted, err := pm.DeleteUserGroup(r.Context(), body.ID)
		if err != nil {
			writeAdminError(w, http.StatusUnprocessableEntity, err)
			return
		}
		writeAdminJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted": deleted})

	default:
		w.Header().Set("Allow", "POST, DELETE")
		writeAdminJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "Method Not Allowed"})
	}
}

func (a *Admin) apiRbacInspect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		writeAdminJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "Method Not Allowed"})
		return
	}
	uid := strings.TrimSpace(r.URL.Query().Get("userId"))
	if uid == "" {
		writeAdminJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "Specify userId"})
		return
	}
	pm := a.perms()
	info, err := pm.InspectUser(r.Context(), uid)
	if err != nil {
		writeAdminError(w, http.StatusInternalServerError, err)
		return
	}
	if !info.Known {
		writeAdminJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": fmt.Sprintf("No account has the id %q", uid)})
		return
	}
	// Only what the users list shows: the row may hold more than its password that is nobody's business here
	// (two-factor secrets, reset tokens)
	user := map[string]any{}
	for _, k := range []string{"id", "name", "email", "role"} {
		if v, ok := info.User[k]; ok {
			user[k] = v
		}
	}
	resp := map[string]any{
		"ok":                   true,
		"user":                 user,
		"groups":               info.Groups,
		"roles":                info.Roles,
		"permissions":          info.Permissions,
		"effectivePermissions": info.Permissions,
	}
	if checkKey := strings.TrimSpace(r.URL.Query().Get("check")); checkKey != "" {
		resp["check"] = map[string]any{
			"key":     checkKey,
			"allowed": lyn.MatchPermissionList(info.Permissions, checkKey),
		}
	}
	writeAdminJSON(w, http.StatusOK, resp)
}

// -----------------------------------------------------------------------------
// Discovery Engine (Endpoints, Public RPCs, Admin-Only Funcs, Registered Go Callables)

// AdminParamSchema describes one parameter rendered as a form/filter input in `/_lyn/admin`.
type AdminParamSchema struct {
	Name        string            `json:"name"`
	Label       string            `json:"label"`
	GoType      string            `json:"goType"`
	ValueType   string            `json:"valueType"` // int float bool string array mixed: how the page converts the value
	Input       string            `json:"input"`
	Source      string            `json:"source"`
	Required    bool              `json:"required"`
	Nullable    bool              `json:"nullable"`
	Default     any               `json:"default"`
	Placeholder string            `json:"placeholder"`
	Help        string            `json:"help"`
	Options     []lyn.AdminOption `json:"options"`
	Min         any               `json:"min"`
	Max         any               `json:"max"`
	Step        any               `json:"step"`
	Rows        int               `json:"rows"`
}

// AdminItemSchema describes one discovered endpoint, RPC, or registered Go admin action.
type AdminItemSchema struct {
	ID           string             `json:"id"`
	Kind         string             `json:"kind"` // "endpoint", "rpc", "admin_rpc"
	Group        string             `json:"group"`
	GroupSlug    string             `json:"groupSlug"`
	GroupOrder   *int               `json:"groupOrder"`
	Type         string             `json:"type"`
	Title        string             `json:"title"`
	Description  string             `json:"description"`
	Icon         string             `json:"icon"`
	Order        int                `json:"order"`
	Ability      string             `json:"ability"`
	Method       string             `json:"method"`
	Path         string             `json:"path"`
	Fn           string             `json:"fn"`
	Placeholders []string           `json:"placeholders"`
	HasUpload    bool               `json:"hasUpload"`
	Params       []AdminParamSchema `json:"params"`
	Columns      []string           `json:"columns"`
	Attributes   []string           `json:"attributes"` // the directives, as display strings (//lyn:auth admin)
	Source       string             `json:"source"`
	Confirm      string             `json:"confirm"`
	Danger       bool               `json:"danger"`
	AutoLoad     bool               `json:"autoLoad"`
	SubmitLabel  string             `json:"submitLabel"`
	Discovery    string             `json:"discovery"` // "attribute" (//lyn:admin), "registered", "convention", "all"
}

// MarshalJSON sends null, not an empty text, for an ability, a path or a question that the item doesn't have.
func (i AdminItemSchema) MarshalJSON() ([]byte, error) {
	type fields AdminItemSchema
	return json.Marshal(struct {
		fields
		Ability any `json:"ability"`
		Path    any `json:"path"`
		Confirm any `json:"confirm"`
	}{fields(i), nullIfEmpty(i.Ability), nullIfEmpty(i.Path), nullIfEmpty(i.Confirm)})
}

// AdminGroupSchema describes an aggregated top-level tab in `/_lyn/admin`.
type AdminGroupSchema struct {
	Name        string         `json:"name"`
	Slug        string         `json:"slug"`
	Icon        string         `json:"icon"`
	Order       int            `json:"order"`
	Description string         `json:"description"`
	Count       int            `json:"count"`
	Types       map[string]int `json:"types"`
}

type adminHandlerEntry struct {
	Item   AdminItemSchema
	Invoke func(ctx context.Context, w http.ResponseWriter, r *http.Request, args map[string]any) (any, error)
}

// AdminDiscoveryResult holds all discovered groups, items, and invokable handlers.
type AdminDiscoveryResult struct {
	Groups   []AdminGroupSchema
	Items    []AdminItemSchema
	Handlers map[string]adminHandlerEntry
}

// Discover inspects the App's endpoints, public RPCs, admin-only `.lyng` functions, and
// programmatic `lyn.AdminRegister(...)` handlers to produce the typed admin schema.
func (a *Admin) Discover(r *http.Request, filterByUser bool) AdminDiscoveryResult {
	items := []AdminItemSchema{}
	handlers := make(map[string]adminHandlerEntry)
	seenFn := make(map[string]bool)

	// 1. HTTP Endpoints (`//lyn:route`)
	if a.App != nil && a.App.Routes != nil {
		for _, ep := range a.App.Routes.Endpoints() {
			seenFn[strings.ToLower(ep.Name)] = true
			item, ok := a.inspectEndpoint(ep)
			if !ok {
				continue
			}
			if filterByUser && !a.canUserAccessItem(r, item) {
				continue
			}
			items = append(items, item)
		}
	}

	// 2. Public Server Functions (RPCs exposed on `/_lyn/rpc`)
	adminOnly := lyn.AllAdminFuncs()
	if a.App != nil && a.App.Server != nil {
		for _, fn := range a.App.Server.All() {
			if fn.ServiceOnly { // not on /_lyn/rpc for a browser: the console runs it itself, if it has //lyn:admin
				adminOnly = append(adminOnly, fn)
				continue
			}
			if seenFn[strings.ToLower(fn.Name)] {
				continue
			}
			seenFn[strings.ToLower(fn.Name)] = true
			item, ok := a.inspectServerFunc(fn, "rpc")
			if !ok {
				continue
			}
			if filterByUser && !a.canUserAccessItem(r, item) {
				continue
			}
			items = append(items, item)
		}
	}

	// 3. Admin-Only `.lyng` Functions (`//lyn:admin` without `//lyn:route` and not on `/_lyn/rpc`)
	for _, fn := range adminOnly {
		if seenFn[strings.ToLower(fn.Name)] {
			continue
		}
		seenFn[strings.ToLower(fn.Name)] = true
		item, ok := a.inspectServerFunc(fn, "admin_rpc")
		if !ok {
			continue
		}
		if filterByUser && !a.canUserAccessItem(r, item) {
			continue
		}
		fnCopy := fn
		items = append(items, item)
		handlers[item.ID] = adminHandlerEntry{
			Item: item,
			Invoke: func(ctx context.Context, w http.ResponseWriter, req *http.Request, args map[string]any) (any, error) {
				if err := lyn.EnforcePolicy(a.enforcer(), w, req, fnCopy.Name, fnCopy.Auth, fnCopy.RateLimit, fnCopy.Middleware); err != nil {
					return nil, err
				}
				if len(fnCopy.Permissions) > 0 {
					if err := lyn.EnforcePermissions(w, req, fnCopy.Name, fnCopy.Permissions); err != nil {
						return nil, err
					}
				}
				named := make(map[string]json.RawMessage, len(args))
				for k, v := range args {
					b, _ := json.Marshal(v)
					named[k] = b
				}
				return fnCopy.Call(ctx, nil, named)
			},
		}
	}

	// 4. Programmatically Registered Go Callables (`lyn.AdminRegister(...)`)
	for _, reg := range lyn.AdminRegistered() {
		item := a.buildRegisteredItem(reg)
		if filterByUser && !a.canUserAccessItem(r, item) {
			continue
		}
		regCopy := reg
		items = append(items, item)
		handlers[item.ID] = adminHandlerEntry{
			Item: item,
			Invoke: func(ctx context.Context, _ http.ResponseWriter, req *http.Request, args map[string]any) (any, error) {
				return invokeRegisteredHandler(ctx, req, regCopy, args)
			},
		}
	}

	// Sort items within groups
	sort.Slice(items, func(i, j int) bool {
		if items[i].Order != items[j].Order {
			return items[i].Order < items[j].Order
		}
		ti, tj := strings.ToLower(items[i].Title), strings.ToLower(items[j].Title)
		if ti != tj {
			return ti < tj
		}
		return items[i].ID < items[j].ID
	})

	// Aggregate groups with metadata from lyn.AdminGroup()
	regGroups := lyn.AdminGroups()
	groupMap := make(map[string]*AdminGroupSchema)
	slugs := map[string]bool{}
	for i, it := range items {
		key := strings.ToLower(it.Group)
		g, exists := groupMap[key]
		reg, hasReg := regGroups[key]
		if !exists {
			name := it.Group
			icon := ""
			order := it.Order
			if it.GroupOrder != nil {
				order = *it.GroupOrder
			}
			desc := ""
			if hasReg {
				name = reg.Name
				icon = reg.Icon
				order = reg.Order
				desc = reg.Description
			}
			// The page tells groups apart by their slug, and names without a Latin letter or digit all have the same
			slug := adminSlugify(name)
			for n := 2; slugs[slug]; n++ {
				slug = fmt.Sprintf("%s-%d", adminSlugify(name), n)
			}
			slugs[slug] = true
			g = &AdminGroupSchema{
				Name:        name,
				Slug:        slug,
				Icon:        icon,
				Order:       order,
				Description: desc,
				Types:       make(map[string]int),
			}
			groupMap[key] = g
		} else if !hasReg && it.GroupOrder != nil && *it.GroupOrder < g.Order {
			g.Order = *it.GroupOrder
		}
		items[i].GroupSlug = g.Slug
		g.Count++
		g.Types[it.Type]++
	}

	groups := make([]AdminGroupSchema, 0, len(groupMap))
	for _, g := range groupMap {
		groups = append(groups, *g)
	}
	sort.Slice(groups, func(i, j int) bool {
		if groups[i].Order != groups[j].Order {
			return groups[i].Order < groups[j].Order
		}
		return strings.ToLower(groups[i].Name) < strings.ToLower(groups[j].Name)
	})

	return AdminDiscoveryResult{
		Groups:   groups,
		Items:    items,
		Handlers: handlers,
	}
}

func (a *Admin) canUserAccessItem(r *http.Request, item AdminItemSchema) bool {
	if item.Ability == "" {
		return true
	}
	user := a.activeAdminUser(r)
	if a.Ability != "" || a.Guard != nil || user != nil {
		if a.Auth == nil || user == nil {
			return false
		}
		return a.userCan(user, item.Ability)
	}
	return a.AllowLoopbackDev
}

func (a *Admin) inspectEndpoint(ep lyn.EndpointRoute) (AdminItemSchema, bool) {
	id := fmt.Sprintf("endpoint:%s:%s", ep.Method, ep.Pattern)
	if ep.Admin != nil {
		if ep.Admin.Hidden {
			return AdminItemSchema{}, false
		}
		meta, err := ep.Admin.Normalize()
		if err != nil {
			meta = *ep.Admin
			meta.Type = lyn.AdminAction
		}
		item := a.buildItem(id, "endpoint", ep.Name, ep.Description, ep.SourceFile, ep.Method, ep.Pattern, ep.Params, ep.Auth, ep.Permissions, meta, "attribute")
		item.Attributes = DirectiveBadges(ep.Auth, ep.RateLimit, ep.Middleware, ep.Admin, ep.Permissions)
		return item, true
	}
	mode := a.discoveryMode(ep.Name, ep.Pattern, ep.Auth)
	if mode == "" {
		return AdminItemSchema{}, false
	}
	inferred := inferAdminMeta(ep.Name, ep.Method, ep.Pattern, ep.Params)
	item := a.buildItem(id, "endpoint", ep.Name, ep.Description, ep.SourceFile, ep.Method, ep.Pattern, ep.Params, ep.Auth, ep.Permissions, inferred, mode)
	item.Attributes = DirectiveBadges(ep.Auth, ep.RateLimit, ep.Middleware, nil, ep.Permissions)
	return item, true
}

func (a *Admin) inspectServerFunc(fn lyn.ServerFuncMeta, kind string) (AdminItemSchema, bool) {
	id := kind + ":" + fn.Name
	if fn.Admin != nil {
		if fn.Admin.Hidden {
			return AdminItemSchema{}, false
		}
		meta, err := fn.Admin.Normalize()
		if err != nil {
			meta = *fn.Admin
			meta.Type = lyn.AdminAction
		}
		item := a.buildItem(id, kind, fn.Name, fn.Description, fn.SourceFile, http.MethodPost, "", fn.Params, fn.Auth, fn.Permissions, meta, "attribute")
		item.Attributes = DirectiveBadges(fn.Auth, fn.RateLimit, fn.Middleware, fn.Admin, fn.Permissions)
		return item, true
	}
	if kind == "admin_rpc" {
		return AdminItemSchema{}, false
	}
	mode := a.discoveryMode(fn.Name, "", fn.Auth)
	if mode == "" {
		return AdminItemSchema{}, false
	}
	inferred := inferAdminMeta(fn.Name, http.MethodPost, "", fn.Params)
	item := a.buildItem(id, kind, fn.Name, fn.Description, fn.SourceFile, http.MethodPost, "", fn.Params, fn.Auth, fn.Permissions, inferred, mode)
	item.Attributes = DirectiveBadges(fn.Auth, fn.RateLimit, fn.Middleware, nil, fn.Permissions)
	return item, true
}

func (a *Admin) buildRegisteredItem(reg lyn.AdminRegisteredItem) AdminItemSchema {
	params := extractRegisteredParams(reg)
	return a.buildItem(
		"registered:"+reg.ID,
		"admin_rpc",
		reg.ID,
		reg.Meta.Description,
		reg.Source,
		http.MethodPost,
		"",
		params,
		nil,
		nil,
		reg.Meta,
		"registered",
	)
}

func (a *Admin) buildItem(
	id, kind, fnName, docDesc, source, method, pattern string,
	params []lyn.ParamMeta,
	authMeta *lyn.AuthMeta,
	perms []lyn.PermissionMeta,
	meta lyn.AdminMeta,
	discovery string,
) AdminItemSchema {
	short := shortFuncName(fnName)
	title := strings.TrimSpace(meta.Title)
	if title == "" {
		title = adminHumanize(short)
	}
	desc := strings.TrimSpace(meta.Description)
	if desc == "" {
		desc = strings.TrimSpace(docDesc)
	}
	if meta.Group == "" {
		meta.Group = "General"
	}
	if meta.Type == "" {
		meta.Type = lyn.AdminAction
	}
	if meta.Order == 0 {
		meta.Order = 100
	}

	placeholders := extractPathPlaceholders(pattern)
	phSet := make(map[string]bool, len(placeholders))
	for _, ph := range placeholders {
		phSet[ph] = true
	}

	isBodyMethod := method == http.MethodPost || method == http.MethodPut || method == http.MethodPatch
	paramSchemas := make([]AdminParamSchema, 0, len(params))
	hasUpload := false
	hasRequired := false

	for _, pm := range params {
		if pm.Type == "context.Context" || pm.Type == "*http.Request" {
			continue
		}
		isUpload := strings.Contains(pm.Type, "UploadedFile")
		if isUpload {
			hasUpload = true
		}
		override, hasOv := meta.Fields[pm.Name]
		input := inferAdminInputType(pm.Name, pm.Type, isUpload)
		if hasOv && strings.TrimSpace(override.Type) != "" {
			input = strings.ToLower(strings.TrimSpace(override.Type))
		} else if hasOv && len(override.Options) > 0 {
			input = "select"
		}

		src := "arg"
		if kind == "endpoint" {
			if phSet[pm.Name] {
				src = "path"
			} else if isUpload {
				src = "file"
			} else if isBodyMethod {
				src = "body"
			} else {
				src = "query"
			}
		}

		required := !pm.Optional && !isQueryReadOptional(kind, method, pm.Name, phSet, pm.Type)
		if hasOv && override.Required != nil {
			required = *override.Required
		}
		var defVal any
		if hasOv && override.HasDefault {
			defVal = override.Default
		} else if input == "checkbox" {
			defVal = false
		}
		if required && (defVal == nil || defVal == "") {
			hasRequired = true
		}

		lbl := adminHumanize(pm.Name)
		if hasOv && strings.TrimSpace(override.Label) != "" {
			lbl = override.Label
		}
		step := any(nil)
		if hasOv && override.Step != nil {
			step = override.Step
		} else if isGoIntType(pm.Type) {
			step = "1"
		} else if isGoFloatType(pm.Type) {
			step = "any"
		}
		rows := 3
		if hasOv && override.Rows > 0 {
			rows = override.Rows
		}
		opts := override.Options
		if opts == nil {
			opts = []lyn.AdminOption{}
		}

		paramSchemas = append(paramSchemas, AdminParamSchema{
			Name:        pm.Name,
			Label:       lbl,
			GoType:      pm.Type,
			ValueType:   adminValueType(pm.Type, isUpload),
			Input:       input,
			Source:      src,
			Required:    required,
			Nullable:    strings.HasPrefix(pm.Type, "*"),
			Default:     defVal,
			Placeholder: override.Placeholder,
			Help:        override.Help,
			Options:     opts,
			Min:         override.Min,
			Max:         override.Max,
			Step:        step,
			Rows:        rows,
		})
	}

	// Only what is read: the console's Refresh runs these again, and a form or action that did would be sent twice
	reads := lyn.AdminDefaultAutoLoad(meta.Type)
	autoLoad := reads && !hasRequired
	if meta.AutoLoad != nil {
		autoLoad = reads && *meta.AutoLoad
	}

	ability := strings.TrimSpace(meta.Ability)
	if ability == "" && authMeta != nil && authMeta.Ability != "" {
		ability = authMeta.Ability
	}
	if ability == "" {
		for _, p := range perms {
			if p.Enforce && p.Key != "" {
				ability = p.Key
				break
			}
		}
	}

	submitLabel := strings.TrimSpace(meta.SubmitLabel)
	if submitLabel == "" {
		switch meta.Type {
		case lyn.AdminTable, lyn.AdminLog:
			submitLabel = "Load"
		case lyn.AdminStats, lyn.AdminChart, lyn.AdminDetail:
			submitLabel = "Fetch"
		case lyn.AdminForm:
			submitLabel = "Submit"
		case lyn.AdminAction:
			submitLabel = "Run Action"
		case lyn.AdminImport:
			submitLabel = "Import CSV"
		default:
			submitLabel = "Execute"
		}
	}

	cols := meta.Columns
	if cols == nil {
		cols = []string{}
	}
	if placeholders == nil {
		placeholders = []string{}
	}

	return AdminItemSchema{
		ID:           id,
		Kind:         kind,
		Group:        meta.Group,
		GroupSlug:    adminSlugify(meta.Group),
		GroupOrder:   meta.GroupOrder,
		Type:         meta.Type,
		Title:        title,
		Description:  desc,
		Icon:         meta.Icon,
		Order:        meta.Order,
		Ability:      ability,
		Method:       method,
		Path:         pattern,
		Fn:           fnName,
		Placeholders: placeholders,
		HasUpload:    hasUpload,
		Params:       paramSchemas,
		Columns:      cols,
		Attributes:   []string{},
		Source:       source,
		Confirm:      meta.Confirm,
		Danger:       meta.Danger,
		AutoLoad:     autoLoad,
		SubmitLabel:  submitLabel,
		Discovery:    discovery,
	}
}

func isQueryReadOptional(kind, method, name string, pathSet map[string]bool, goType string) bool {
	if kind == "endpoint" && (method == http.MethodGet || method == http.MethodHead) && !pathSet[name] {
		return true
	}
	if goType == "bool" {
		return true
	}
	return false
}

var (
	reInferImport = regexp.MustCompile(`(?i)(import|csv|bulk)`)
	reInferImpPre = regexp.MustCompile(`(?i)^(import_|csv_import|bulk_import|import)`)
	reInferStats  = regexp.MustCompile(`(?i)(stats|metrics|kpi|summary|overview|counts)`)
	reInferLog    = regexp.MustCompile(`(?i)(audit|log|logs|activity|activities|events|feed|history)`)
	reInferChart  = regexp.MustCompile(`(?i)(chart|breakdown|series|trend|distribution)`)
	reInferDetail = regexp.MustCompile(`(?i)(health|status|info|config|detail|inspect|get_|show_)`)
	reInferTable  = regexp.MustCompile(`(?i)^(list|all|search|find|browse|fetch)`)
	reInferAction = regexp.MustCompile(`(?i)^(delete|remove|purge|prune|clear|reset|flush|run|trigger|dispatch|revoke|suspend|ban)`)
	reInferDanger = regexp.MustCompile(`(?i)(delete|remove|purge|prune|flush|revoke|reset|drop|destroy|ban|suspend)`)
)

// discoveryMode is why a function without //lyn:admin is in the console: the app asked for everything (all), or its
// name or path looks like it (convention). "" when it isn't.
func (a *Admin) discoveryMode(fnName, pattern string, authMeta *lyn.AuthMeta) string {
	switch {
	case a.IncludeAll:
		return "all"
	case a.AutoDiscover && matchesAdminConvention(fnName, pattern, authMeta):
		return "convention"
	}
	return ""
}

func matchesAdminConvention(fnName, pattern string, authMeta *lyn.AuthMeta) bool {
	if pattern != "" {
		p := strings.ToLower(pattern)
		if p == "/admin" || strings.HasPrefix(p, "/admin/") || p == "/api/admin" || strings.HasPrefix(p, "/api/admin/") || strings.Contains(p, "/admin/") {
			return true
		}
	}
	short := shortFuncName(fnName)
	lowShort := strings.ToLower(short)
	lowFQN := strings.ToLower(fnName)
	if strings.HasPrefix(lowShort, "admin_") || strings.Contains(lowFQN, "/admin.") || strings.Contains(lowFQN, ".admin_") {
		return true
	}
	if strings.HasPrefix(short, "Admin") && len(short) > 5 && unicode.IsUpper(rune(short[5])) {
		return true
	}
	if authMeta != nil && strings.Contains(strings.ToLower(authMeta.Ability), "admin") {
		return true
	}
	return false
}

func inferAdminMeta(fnName, method, pattern string, params []lyn.ParamMeta) lyn.AdminMeta {
	short := shortFuncName(fnName)
	group := "General"
	if pattern != "" {
		var segs []string
		for _, s := range strings.Split(strings.Trim(pattern, "/"), "/") {
			if s != "" && !strings.HasPrefix(s, "{") {
				segs = append(segs, s)
			}
		}
		for len(segs) > 0 && (strings.EqualFold(segs[0], "api") || strings.EqualFold(segs[0], "admin")) {
			segs = segs[1:]
		}
		if len(segs) > 0 {
			group = adminHumanize(segs[0])
		}
	} else if idx := strings.LastIndex(fnName, "."); idx > 0 {
		pkg := fnName[:idx]
		if slash := strings.LastIndex(pkg, "/"); slash >= 0 {
			pkg = pkg[slash+1:]
		}
		switch strings.ToLower(pkg) {
		case "", "ui", "api", "actions", "admin", "main":
		default:
			group = adminHumanize(pkg)
		}
	}

	hasParams := false
	hasUpload := false
	for _, p := range params {
		if strings.Contains(p.Type, "UploadedFile") {
			hasUpload = true
		}
		if p.Type != "context.Context" && p.Type != "*http.Request" {
			hasParams = true
		}
	}

	typ := lyn.AdminAction
	switch {
	case (hasUpload && reInferImport.MatchString(short+" "+pattern)) || reInferImpPre.MatchString(short):
		typ = lyn.AdminImport
	case reInferStats.MatchString(short):
		typ = lyn.AdminStats
	case reInferLog.MatchString(short):
		typ = lyn.AdminLog
	case reInferChart.MatchString(short):
		typ = lyn.AdminChart
	case reInferDetail.MatchString(short):
		typ = lyn.AdminDetail
	case method == http.MethodGet || reInferTable.MatchString(short):
		typ = lyn.AdminTable
	case method == http.MethodDelete || reInferAction.MatchString(short):
		typ = lyn.AdminAction
	case hasParams:
		typ = lyn.AdminForm
	default:
		typ = lyn.AdminAction
	}

	danger := method == http.MethodDelete || reInferDanger.MatchString(short)
	confirm := ""
	if danger {
		confirm = "Are you sure you want to run " + adminHumanize(short) + "?"
	}

	return lyn.AdminMeta{
		Group:   group,
		Type:    typ,
		Title:   adminHumanize(short),
		Order:   100,
		Danger:  danger,
		Confirm: confirm,
	}
}

// -----------------------------------------------------------------------------
// Reflection Parameter Extraction & Invocation for `lyn.AdminRegister`

var (
	ctxType = reflect.TypeOf((*context.Context)(nil)).Elem()
	reqType = reflect.TypeOf((*http.Request)(nil))
	errType = reflect.TypeOf((*error)(nil)).Elem()
	mapType = reflect.TypeOf(map[string]any(nil))
)

func extractRegisteredParams(reg lyn.AdminRegisteredItem) []lyn.ParamMeta {
	rv := reflect.ValueOf(reg.Handler)
	if !rv.IsValid() || rv.Kind() != reflect.Func {
		return nil
	}
	ft := rv.Type()
	// Check if signature is `func([ctx,] args map[string]any) ...`
	nonCtxTypes := []reflect.Type{}
	for i := 0; i < ft.NumIn(); i++ {
		pt := ft.In(i)
		if pt.Implements(ctxType) || pt == reqType {
			continue
		}
		nonCtxTypes = append(nonCtxTypes, pt)
	}
	if len(nonCtxTypes) == 1 && nonCtxTypes[0] == mapType {
		// Derive params from Meta.Fields (or ParamNames) in deterministic order
		var names []string
		seen := map[string]bool{}
		for _, n := range reg.ParamNames {
			if n != "" && !seen[n] {
				seen[n] = true
				names = append(names, n)
			}
		}
		var fieldKeys []string
		for k := range reg.Meta.Fields {
			if !seen[k] {
				fieldKeys = append(fieldKeys, k)
			}
		}
		sort.Strings(fieldKeys)
		names = append(names, fieldKeys...)
		out := make([]lyn.ParamMeta, 0, len(names))
		for _, n := range names {
			f := reg.Meta.Fields[n]
			goType := "string"
			switch f.Type {
			case "checkbox":
				goType = "bool"
			case "number":
				goType = "int"
			case "json":
				goType = "map[string]any"
			}
			out = append(out, lyn.ParamMeta{Name: n, Type: goType, Optional: f.Required == nil || !*f.Required})
		}
		return out
	}

	// Positional Go function parameters
	out := make([]lyn.ParamMeta, 0, len(nonCtxTypes))
	for i, pt := range nonCtxTypes {
		name := fmt.Sprintf("arg%d", i+1)
		if i < len(reg.ParamNames) && strings.TrimSpace(reg.ParamNames[i]) != "" {
			name = strings.TrimSpace(reg.ParamNames[i])
		}
		out = append(out, lyn.ParamMeta{
			Name:     name,
			Type:     pt.String(),
			Optional: true,
		})
	}
	return out
}

func invokeRegisteredHandler(ctx context.Context, r *http.Request, reg lyn.AdminRegisteredItem, args map[string]any) (any, error) {
	rv := reflect.ValueOf(reg.Handler)
	if !rv.IsValid() || rv.Kind() != reflect.Func {
		return nil, errors.New("registered admin handler is not a function")
	}
	ft := rv.Type()
	in := make([]reflect.Value, ft.NumIn())
	posIdx := 0
	for i := 0; i < ft.NumIn(); i++ {
		pt := ft.In(i)
		if pt.Implements(ctxType) {
			in[i] = reflect.ValueOf(ctx)
			continue
		}
		if pt == reqType {
			in[i] = reflect.ValueOf(r)
			continue
		}
		if pt == mapType && countNonCtxParams(ft) == 1 {
			in[i] = reflect.ValueOf(args)
			continue
		}
		name := fmt.Sprintf("arg%d", posIdx+1)
		if posIdx < len(reg.ParamNames) && strings.TrimSpace(reg.ParamNames[posIdx]) != "" {
			name = strings.TrimSpace(reg.ParamNames[posIdx])
		}
		posIdx++
		raw, exists := args[name]
		if !exists {
			if f, ok := reg.Meta.Fields[name]; ok && f.HasDefault {
				raw = f.Default
				exists = true
			}
		}
		if !exists || raw == nil {
			in[i] = reflect.Zero(pt)
			continue
		}
		val, err := coerceReflectArg(raw, pt)
		if err != nil {
			return nil, lyn.NewRpcError(fmt.Sprintf("Invalid value for %q: %v", name, err), http.StatusUnprocessableEntity, map[string]any{
				"errors": map[string][]string{name: {err.Error()}},
			})
		}
		in[i] = val
	}

	outs := rv.Call(in)
	switch len(outs) {
	case 0:
		return map[string]any{"ok": true}, nil
	case 1:
		if ft.Out(0).Implements(errType) {
			if !outs[0].IsNil() {
				return nil, outs[0].Interface().(error)
			}
			return map[string]any{"ok": true}, nil
		}
		return outs[0].Interface(), nil
	default:
		if ft.Out(len(outs)-1).Implements(errType) && !outs[len(outs)-1].IsNil() {
			return nil, outs[len(outs)-1].Interface().(error)
		}
		return outs[0].Interface(), nil
	}
}

func countNonCtxParams(ft reflect.Type) int {
	n := 0
	for i := 0; i < ft.NumIn(); i++ {
		pt := ft.In(i)
		if pt.Implements(ctxType) || pt == reqType {
			continue
		}
		n++
	}
	return n
}

func coerceReflectArg(raw any, target reflect.Type) (reflect.Value, error) {
	b, err := json.Marshal(raw)
	if err != nil {
		return reflect.Zero(target), err
	}
	ptr := reflect.New(target)
	if err := json.Unmarshal(b, ptr.Interface()); err != nil {
		// Try string-to-primitive fallback (e.g. "42" -> int, "true" -> bool)
		if s, ok := raw.(string); ok {
			switch target.Kind() {
			case reflect.Int, reflect.Int64, reflect.Int32:
				if n, perr := strconv.ParseInt(strings.TrimSpace(s), 10, 64); perr == nil {
					ptr.Elem().SetInt(n)
					return ptr.Elem(), nil
				}
			case reflect.Float64, reflect.Float32:
				if f, perr := strconv.ParseFloat(strings.TrimSpace(s), 64); perr == nil {
					ptr.Elem().SetFloat(f)
					return ptr.Elem(), nil
				}
			case reflect.Bool:
				if bv, perr := strconv.ParseBool(strings.TrimSpace(s)); perr == nil {
					ptr.Elem().SetBool(bv)
					return ptr.Elem(), nil
				}
			}
		}
		return reflect.Zero(target), err
	}
	return ptr.Elem(), nil
}

// -----------------------------------------------------------------------------
// Misc Helpers

func inferAdminInputType(name, goType string, isUpload bool) string {
	if isUpload {
		return "file"
	}
	if goType == "bool" {
		return "checkbox"
	}
	if isGoIntType(goType) || isGoFloatType(goType) {
		return "number"
	}
	if strings.HasPrefix(goType, "[]") || strings.HasPrefix(goType, "map[") {
		return "json"
	}
	low := strings.ToLower(name)
	switch {
	case strings.Contains(low, "password") || strings.Contains(low, "passwd") || strings.Contains(low, "secret") || strings.Contains(low, "token"):
		return "password"
	case strings.Contains(low, "email"):
		return "email"
	case low == "date" || strings.HasSuffix(low, "_date") || strings.HasSuffix(low, "date"):
		return "date"
	case low == "url" || strings.HasSuffix(low, "_url") || strings.Contains(low, "website") || strings.Contains(low, "webhook"):
		return "url"
	case strings.Contains(low, "body") || strings.Contains(low, "content") || strings.Contains(low, "description") ||
		strings.Contains(low, "notes") || strings.Contains(low, "message") || strings.Contains(low, "reason") ||
		strings.Contains(low, "sql") || strings.Contains(low, "json") || strings.Contains(low, "payload") ||
		strings.Contains(low, "markdown") || strings.Contains(low, "html") || low == "csv":
		return "textarea"
	}
	return "text"
}

func isGoIntType(t string) bool {
	switch t {
	case "int", "int8", "int16", "int32", "int64", "uint", "uint8", "uint16", "uint32", "uint64":
		return true
	}
	return false
}

func isGoFloatType(t string) bool {
	return t == "float32" || t == "float64"
}

func shortFuncName(fqn string) string {
	if idx := strings.LastIndexByte(fqn, '.'); idx >= 0 {
		return fqn[idx+1:]
	}
	if idx := strings.LastIndexByte(fqn, '/'); idx >= 0 {
		return fqn[idx+1:]
	}
	return fqn
}

func extractPathPlaceholders(pattern string) []string {
	var out []string
	for _, seg := range strings.Split(strings.Trim(pattern, "/"), "/") {
		if strings.HasPrefix(seg, "{") && strings.HasSuffix(seg, "}") {
			out = append(out, seg[1:len(seg)-1])
		}
	}
	return out
}

func adminHumanize(text string) string {
	var b strings.Builder
	for i, r := range text {
		if i > 0 && unicode.IsUpper(r) && unicode.IsLower(rune(text[i-1])) {
			b.WriteByte(' ')
		}
		if r == '_' || r == '-' || r == '.' {
			b.WriteByte(' ')
		} else {
			b.WriteRune(r)
		}
	}
	words := strings.Fields(strings.ToLower(b.String()))
	for i, w := range words {
		if len(w) > 0 {
			words[i] = strings.ToUpper(w[:1]) + w[1:]
		}
	}
	return strings.Join(words, " ")
}

func adminSlugify(text string) string {
	var b strings.Builder
	lastDash := true
	for _, r := range strings.ToLower(strings.TrimSpace(text)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			lastDash = false
		} else if !lastDash {
			b.WriteByte('-')
			lastDash = true
		}
	}
	s := strings.Trim(b.String(), "-")
	if s == "" {
		return "general"
	}
	return s
}

func normalizeUserMap(u *auth.User) map[string]any {
	if u == nil {
		return nil
	}
	name := u.Name
	if name == "" {
		name = u.Email
	}
	if name == "" {
		name = "#" + u.ID
	}
	return map[string]any{
		"id":    u.ID,
		"name":  name,
		"email": u.Email,
		"role":  u.Role,
	}
}

func writeAdminJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	b, err := jsonBody(payload)
	if err != nil { // an action returned a function, a channel, ...
		status, b = http.StatusInternalServerError, []byte(`{"ok":false,"error":"The answer can't be written as JSON"}`+"\n")
	}
	w.WriteHeader(status)
	_, _ = w.Write(b)
}

// adminValueType is how the Admin page converts a form value for a Go parameter type: int, float, bool,
// string, array (slices and maps) or mixed (docs/studio-api.md).
func adminValueType(goType string, isUpload bool) string {
	t := strings.TrimPrefix(strings.TrimSpace(goType), "*")
	switch {
	case isUpload:
		return "mixed"
	case isGoIntType(t):
		return "int"
	case isGoFloatType(t):
		return "float"
	case t == "bool":
		return "bool"
	case t == "string":
		return "string"
	case strings.HasPrefix(t, "[]") || strings.HasPrefix(t, "map["):
		return "array"
	}
	return "mixed"
}

// DirectiveBadges describes a page's, endpoint's or server function's directives as display strings, in the
// way they are written in a .lyng file: "//lyn:auth admin", "//lyn:ratelimit 10 60", "//lyn:permission key".
func DirectiveBadges(authMeta *lyn.AuthMeta, rl *lyn.RateLimitMeta, middleware []string, adm *lyn.AdminMeta, perms []lyn.PermissionMeta) []string {
	out := []string{}
	if authMeta != nil && (authMeta.Required || authMeta.Ability != "") {
		if authMeta.Ability != "" {
			out = append(out, "//lyn:auth "+authMeta.Ability)
		} else {
			out = append(out, "//lyn:auth")
		}
	}
	if rl != nil && rl.Max > 0 {
		out = append(out, fmt.Sprintf("//lyn:ratelimit %d %d", rl.Max, rl.DecaySeconds))
	}
	for _, mw := range middleware {
		out = append(out, "//lyn:middleware "+mw)
	}
	if adm != nil && !adm.Hidden {
		group, typ := adm.Group, adm.Type
		if group == "" {
			group = "General"
		}
		if typ == "" {
			typ = lyn.AdminAction
		}
		out = append(out, fmt.Sprintf("//lyn:admin %s:%s", group, typ))
	}
	for _, p := range perms {
		if p.Key != "" {
			out = append(out, "//lyn:permission "+p.Key)
		}
	}
	return out
}

// adminAccountLimiter limits sign-in attempts per account (adminAccountAttempts per adminAccountWindow) from
// addresses that haven't signed in to it in the last adminKnownAddress seconds.
type adminAccountLimiter struct {
	mu      sync.Mutex
	windows map[string]*adminWindow // account -> attempts
	known   map[string]time.Time    // account + "|" + address -> until
}

type adminWindow struct {
	count   int
	resetAt time.Time
}

func newAdminAccountLimiter() *adminAccountLimiter {
	return &adminAccountLimiter{windows: map[string]*adminWindow{}, known: map[string]time.Time{}}
}

// attempt counts one attempt at account from address; it returns the seconds to wait and false when the
// account has had too many.
func (l *adminAccountLimiter) attempt(account, address string) (int, bool) {
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if until, ok := l.known[account+"|"+address]; ok && now.Before(until) {
		return 0, true
	}
	if len(l.windows) > 100_000 || len(l.known) > 100_000 {
		l.sweep(now)
	}
	win := l.windows[account]
	if win == nil || now.After(win.resetAt) {
		win = &adminWindow{resetAt: now.Add(adminAccountWindow * time.Second)}
		l.windows[account] = win
	}
	win.count++
	if win.count > adminAccountAttempts {
		retry := int(time.Until(win.resetAt).Seconds()) + 1
		if retry < 1 {
			retry = 1
		}
		return retry, false
	}
	return 0, true
}

// signedIn clears account's count and remembers that address signed in to it.
func (l *adminAccountLimiter) signedIn(account, address string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.windows, account)
	l.known[account+"|"+address] = time.Now().Add(adminKnownAddress * time.Second)
}

func (l *adminAccountLimiter) sweep(now time.Time) {
	for k, w := range l.windows {
		if now.After(w.resetAt) {
			delete(l.windows, k)
		}
	}
	for k, until := range l.known {
		if now.After(until) {
			delete(l.known, k)
		}
	}
}
