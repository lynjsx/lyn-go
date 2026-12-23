# Application Admin Console (`/_lyn/admin`) & Granular RBAC

`lyn-go` includes a zero-dependency **Application Admin Console** mounted at `/_lyn/admin` alongside a **Granular RBAC & Permission Objects** system that works across `.lyng` SSR, compiled browser JavaScript, HTTP endpoints, RPCs, and SQL databases.

Unlike `/_lyn/studio` (which is strictly a dev-only profiler and database inspector), `/_lyn/admin` is designed for both development and production, with fail-closed production guards, built-in authentication, typed endpoint/RPC renderers, CSV import & export, live Role/User-Group access control, and built-in documentation.

---

## Quickstart

In development, `lyn serve` and `dev.NewStudio(".", app)` automatically mount `/_lyn/admin` on localhost (and add an `Admin` link in the Studio topbar).

For custom titles, explicit auth gates, or production deployments, call `dev.NewAdmin` or `dev.MustNewAdmin` in `main.go`:

```go
package main

import (
	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
	"github.com/lynjsx/lyn-go/src/dev"
)

func main() {
	lyn.AdminGroup("Dashboard", "dashboard", 10, "Store KPIs and charts")
	lyn.AdminGroup("Catalog", "database", 20, "Products and bulk CSV import")
	lyn.AdminGroup("Operations", "settings", 30, "Maintenance and diagnostics")

	app := lyn.FromConfig("lyn.json")
	app.Enforcer = auth.Default

	dev.MustNewAdmin(".", app, dev.AdminOptions{
		Title:        "Store Admin",
		Ability:      "admin.access", // required in production unless Guard/Authenticate/LYN_ADMIN_PASSWORD* is set
		AllowedHosts: []string{"admin.example.com"},
		StudioURL:    "/_lyn/studio",
	})

	app.MustRun()
}
```

---

## Discovering Admin Panels (`//lyn:admin` & Go API)

`/_lyn/admin` discovers panels from four sources:

1. **HTTP Endpoints (`//lyn:route`)**: Any `.lyng` endpoint annotated with `//lyn:admin`, or matching zero-config conventions (`/admin/*`, `/api/admin/*`, `Admin*`/`admin_*` function names, or `//lyn:auth admin*`).
2. **Public RPCs**: Client-invoked `.lyng` server functions annotated with `//lyn:admin` or matching conventions.
3. **Admin-Only `.lyng` Functions**: Any `.lyng` function annotated with `//lyn:admin` that has **no** `//lyn:route` and **no** client component callers. The compiler registers it via `lyn.RegisterAdminFunc(...)` instead of `lyn.RegisterServerFunc(...)`, so it is **never exposed** on `/_lyn/rpc` and can only be executed through `POST /_lyn/admin/api/invoke`.
4. **Programmatic Go Callables (`lyn.AdminRegister`)**: Any Go function registered directly in `main.go` or another package (also isolated to `/_lyn/admin/api/invoke`).

### `//lyn:admin` Directive Options

Place `//lyn:admin` directly above any function in a `.lyng` file:

```go
// Browse and search products in the Tea Shop catalog.
//lyn:admin group=Catalog type=table title="Products Catalog" order=10 columns=sku,name,price,about
//lyn:permission catalog.view
//lyn:route GET /api/admin/products
func AdminListProducts(search string) map[string]any {
	return map[string]any{"items": loadProducts(search)}
}
```

| Option | Example | Description |
|---|---|---|
| `group` | `group=Catalog` / `group="Team Ops"` | Topbar tab name (default `General`) |
| `type` | `type=table` | Renderer type (see all 9 types below) |
| `title` | `title="Products"` | Card heading (defaults to humanized function name) |
| `description` | `description="Filter catalog"` | Subtitle under the header (falls back to Go doc comment) |
| `icon` | `icon=database` | Built-in SVG icon key |
| `order` | `order=10` | Sort priority inside the group tab (default `100`) |
| `groupOrder` | `groupOrder=20` | Tab sort order when `lyn.AdminGroup()` is not set |
| `ability` | `ability=catalog.manage` | Per-item RBAC check (also inherited from `//lyn:auth` / `//lyn:permission`) |
| `columns` | `columns=sku,name,price` | Preferred table column order or CSV import template columns |
| `confirm` | `confirm="Clear all carts?"` | Inline confirmation bar before execution |
| `danger` | `danger=true` | Red button and danger card highlight |
| `autoLoad` | `autoLoad=false` | Whether the card loads when its tab opens. Only for the types that read (`stats`, `table`, `chart`, `log`, `detail`): the others change something, so they always wait for a click |
| `submitLabel` | `submitLabel="Save Product"` | Custom submit button text |
| `hidden` | `hidden=true` | Exclude a convention-matched route/RPC from `/_lyn/admin` |
| `fields` | `fields={"role":{"options":["admin","member"]}}` | JSON map of per-parameter form overrides |

### Programmatic Go Registration

```go
lyn.AdminGroup("Operations", "settings", 30, "Runtime telemetry and maintenance")

lyn.AdminRegister("ops.runtime_info", func() map[string]any {
	return map[string]any{
		"goVersion":  runtime.Version(),
		"goroutines": runtime.NumGoroutine(),
	}
}, lyn.AdminMeta{
	Group: "Operations",
	Type:  lyn.AdminDetail,
	Title: "Go Runtime Snapshot",
	Order: 20,
})
```

---

## All 9 Typed Renderers

| Type | Constant | Auto-Loads | Features |
|---|---|---|---|
| `stats` | `lyn.AdminStats` | Yes | KPI metric grid + nested mini-tables |
| `table` | `lyn.AdminTable` | Yes | Live search, column sorting, 25/page pagination, `Export CSV`, and paired `Import CSV` jump button when an `import` panel exists in the same group |
| `chart` | `lyn.AdminChart` | Yes | Horizontal bar chart with percentage shares |
| `log` | `lyn.AdminLog` | Yes | Filterable activity/audit table with status badges |
| `detail` | `lyn.AdminDetail` | Yes | Two-column key/value object inspector |
| `form` | `lyn.AdminForm` | No | Typed Go inputs, inline HTTP 422 validation errors (`validate.Validate`), automatic sibling panel refresh |
| `import` | `lyn.AdminImport` | No | Drag-and-drop `.csv` upload, Paste CSV toggle, RFC-4180 live preview, Download Template CSV, Dry Run |
| `action` | `lyn.AdminAction` | No | Operational command with optional `danger=true` and inline `confirm` bar |
| `custom` | `lyn.AdminCustom` | No | Smart table/detail/JSON fallback with Raw JSON toggle |

---

## CSV Import & Export

Declare a `POST` endpoint with `type=import`, `columns=...`, `*lyn.UploadedFile`, and an optional `dryRun bool`:

```go
//lyn:admin group=Catalog type=import title="Import Products CSV" columns=sku,name,price,about order=30
//lyn:permission catalog.import
//lyn:route POST /api/admin/products/import
func AdminImportProductsCSV(file *lyn.UploadedFile, dryRun bool) (map[string]any, error) {
	if file == nil || len(file.Data) == 0 {
		return nil, lyn.NewRpcError("Upload a .csv file", 422)
	}
	raw := bytes.TrimPrefix(file.Data, []byte{0xEF, 0xBB, 0xBF})
	rows, err := csv.NewReader(bytes.NewReader(raw)).ReadAll()
	if err != nil || len(rows) < 2 {
		return nil, lyn.NewRpcError("CSV must contain a header row and at least one data row", 422)
	}
	// Validate/insert rows when !dryRun...
	return map[string]any{"dryRun": dryRun, "imported": len(rows) - 1, "skipped": 0}, nil
}
```

When a group tab contains both a `table` panel and an `import` panel, the table toolbar automatically displays an **Import CSV** button next to **Export CSV**.

---

## Granular RBAC & Permission Objects

Define fine-grained permission keys directly in `.lyng` components, directives, and Go code.

### 1. JSX Elements & Components (`.lyng`)

Add `permission="key"` to any HTML element or component tag. The `.lyng` compiler guards rendering on both SSR and client JS and **strips the `permission` attribute** so it never leaks into the DOM:

```go
<div permission="catalog.manage" class="admin-tools">
	<a href="/_lyn/admin#catalog">Manage Catalog</a>
</div>

<PricingEditor permission="catalog.pricing" />
```

### 2. Programmatic Checks (`isAllowed` / `is_allowed`)

Use `isAllowed("key")` or `is_allowed("key")` in component bodies, JSX `{...}` expressions, and reactive browser updates. A page whose browser code asks for a permission also carries the visitor's list, `<meta name="lyn-permissions" content='[...]'>`, so that the browser decides as the server does. Other pages don't carry it, and don't ask the database for it:

```go
func ProductsPage() lyn.Node {
	canManage := isAllowed("catalog.manage")
	return (
		<section>
			{canManage ? <a href="/_lyn/admin#catalog">Edit</a> : nil}
			{is_allowed("catalog.export|catalog.admin") && <a href="/api/catalog">Export JSON</a>}
		</section>
	)
}
```

### 3. Component & Endpoint Directives (`//lyn:permission`)

```go
// Enforces HTTP 401 (unauthenticated) / 403 (forbidden) on endpoints and RPCs:
//lyn:permission catalog.manage
//lyn:route POST /api/admin/products
func AdminCreateProduct(...) ...

// Hides a component (or renders fallback HTML) when denied:
//lyn:permission billing.view fallback="<p>Upgrade plan</p>"
func BillingCard() lyn.Node { ... }
```

### 4. Wildcards, OR Matching & Go RBAC API

- **Wildcards**: `*` matches everything; `catalog.*` matches `catalog.view`, `catalog.manage`, etc.; `billing:*` matches `billing:export`.
- **OR expressions**: `catalog.export|catalog.admin` allows either permission.
- **Roles and groups that aren't there**: creating or changing a role, a group or a user's roles with an id that doesn't exist is an error (`Role #9 not found.`) and changes nothing: an unknown id kept for later would be granted when a role gets it. In the console that is a `422`, or a `404` for the role or group being changed.
- **Database & In-Memory Fallback**: When a SQL connection is configured (`db.Connect(driver, dsn)` or `auth.DefaultPermissions.SetDB(conn)`), Lyn auto-creates and persists to 7 tables:
  - `lyn_permission_objects`
  - `lyn_roles`
  - `lyn_role_permissions`
  - `lyn_user_groups`
  - `lyn_user_group_members`
  - `lyn_group_roles`
  - `lyn_user_roles`
  When no SQL database is attached, all RBAC operations seamlessly use a thread-safe in-memory store.

```go
ctx := context.Background()
_ = auth.DefinePermission("catalog.manage", "Manage Catalog", "Catalog", "Create or edit products")

role, _ := auth.CreateRole(ctx, "Catalog Manager", "catalog_manager", "Catalog access", []string{"catalog.*"})
_, _ = auth.CreateUserGroup(ctx, "Merchandising", "merchandising", "Merch team", []int64{role.ID}, []string{"2"})
```

Manage Roles, User Groups, discovered/custom Permission Objects, and live effective-access checks interactively under the **Access Control** tab (`/_lyn/admin#rbac/roles`).

---

## Security, Built-In Login & Production Mode

- **Fail-closed in production**: When `APP_ENV=production`, `dev.NewAdmin()` returns an error unless at least one of `Ability`, `Authenticate`, `Guard`, or `LYN_ADMIN_PASSWORD` / `LYN_ADMIN_PASSWORD_HASH` is configured.
- **No auth configured** (no `Ability`, `Guard`, `Authenticate` or `LYN_ADMIN_PASSWORD*`): The console then only answers visitors at the same computer, whatever `Host` they send, and only administrators can sign in: accounts with the role `admin`, `super`, `superadmin`, `super_admin` or `owner`, or the permission `*`.
- **Built-in Login (`/_lyn/admin/login`)**: Rate-limited (`10 attempts / 60s` per IP or IPv6 /64, and `30 attempts / 10 min` per account from any address), constant-time password verification, and session ID rotation.
- **Sessions follow the account**: The console re-reads the signed-in account on every request. A deleted account, a lost role or ability, a changed password and `RevokeUserTokens` take effect at once. Sessions from v0.10.0 and earlier don't say how they were made, so these accounts sign in once more. Logins through `LYN_ADMIN_PASSWORD` or `Authenticate` have no account to re-read and last until the session ends.
- **Plain addresses**: `Prefix` and `StudioURL` of `dev.AdminOptions` are paths on this server (`/_lyn/admin`, `/tools/admin`), or `NewAdmin` returns an error. `StudioURL` may also be a whole `http(s)://` address.
- **Function guards**: `//lyn:auth`, `//lyn:ratelimit` and `//lyn:middleware` on an admin function also apply when it is called from the console, even if `app.Enforcer` is not set.
- **Managing access**: The Access Control tab and its API need an administrator (as above) or the `admin.rbac` permission. With `admin.rbac` somebody can only create, change, assign or remove roles and groups whose permissions they hold themselves. Others get `403` there. A console behind a `Guard` function with no signed-in account has full access.
- **Request size**: Sign-in and Access Control requests are limited to 1 MiB, function calls (imports included) to 32 MiB.
- **CSV export**: Text that a spreadsheet would run as a formula (starting with `=`, `+`, `-`, `@`, tab or return) is prefixed with `'`. Plain numbers are not changed.
- **Closed while the accounts can't be read**: When the app's database doesn't answer, or its `users` table can't be read, the console lets nobody in, in development either: pages answer `403` with the reason, the API and the sign-in `503`. The server's log says what is wrong. Only an app without a `users` table counts as one without accounts. A `Guard`, an `Authenticate` of your own and `LYN_ADMIN_PASSWORD` don't need the accounts and go on working.
- **Localhost Dev Quick Admin Sign-In**: In local development, admin-role accounts appear as one-click sign-in buttons on `/_lyn/admin/login` (`POST /_lyn/admin/api/dev-login`). All of this must hold: no production mode; no `Ability`, `Guard`, `Authenticate` or `LYN_ADMIN_PASSWORD*` configured; a visitor at this computer (next point); and `localhost`, `*.localhost` or a loopback IP in the address bar (a name in `AllowedHosts` isn't enough). Non-admin roles are never listed. The session is marked as made without a password: it only works at this computer, and ends when one of those is configured.
- **Tunnels and proxies in development**: ngrok, cloudflared and reverse proxies on your computer connect from `127.0.0.1` for visitors anywhere. A console without an access rule or password reads who they connect for and answers `403` unless that is this computer too. **Raw TCP forwards (`ssh -R`, `ngrok tcp`) and proxies that don't pass the address on (nginx with only `proxy_pass`) can't be detected, and open it to everyone they let in**: see [Tunnels and proxies](dev.md#tunnels-and-proxies) for the headers and for what a proxy of your own must send. To show the console to someone, use an HTTP tunnel, set `LYN_ADMIN_PASSWORD` and put the tunnel's name in `LYN_ADMIN_HOSTS`.
- **Host check in development**: `localhost`, loopback addresses and `AllowedHosts` / `LYN_ADMIN_HOSTS` only, also when `LYN_ADMIN_PASSWORD*` is set (then any IP address too, for a phone on the same network). This keeps other websites from reaching the console through your browser. In production, and with an `Ability`, `Guard` or `Authenticate`, it answers to every name unless you list some.
- **CSRF & Origin Isolation**: Every `/_lyn/admin/api/*` endpoint requires `X-Lyn-Admin: 1`, same-origin `Origin`/`Sec-Fetch-Site`, an allow-listed `Host` (`AllowedHosts` / `LYN_ADMIN_HOSTS`), strips CORS headers, and sets `X-Frame-Options: DENY`, `Content-Security-Policy: frame-ancestors 'none'`, and `Cache-Control: no-store`.
