# `src/auth`: sign-in, permissions and request protection

```go
import "github.com/lynjsx/lyn-go/src/auth"
```

`src/auth` answers two questions on every request: **who is this?** (authentication) and **may they do
this?** (authorization). It gives you password sign-up and sign-in with browser
[sessions](glossary.md#session), API tokens for scripts and mobile apps, "Sign in with GitHub/Google"
([OAuth](glossary.md#oauth)), role, gate, and **Granular RBAC Permission Objects** (Roles & User Groups)
checks, [rate limits](glossary.md#rate-limit) against password guessing, plus CORS and security headers.

Use it for any app where people have accounts. You don't need it for a fully public site with no
sign-in. If your company already has a single sign-on gateway that puts the user in a trusted header,
use `auth.SetIdentitySource` (see [Reference](#reference)) instead of passwords.

**Contents:** [Words you'll meet](#words-youll-meet) ·
[How a request is checked](#how-a-request-is-checked) · [Quick start](#quick-start) ·
[Use cases](#use-cases) · [Common mistakes](#common-mistakes) · [FAQ](#faq) · [Reference](#reference)

## Words you'll meet

| Word | Plain meaning |
|---|---|
| **Cookie** | A small value the browser stores and sends back with every request to your site. |
| **[Session](glossary.md#session)** | Server-side memory about one browser. The browser only holds a random session ID in a cookie (`lyn_session`). After sign-in, the session remembers the user's ID. |
| **Bearer token** | A signed string a script or mobile app sends in the `Authorization: Bearer <token>` header instead of a cookie. Whoever has the token can use it, like a cinema ticket. |
| **Password hash** | A one-way scramble of a password. You store the hash, never the password. At sign-in you hash what the user typed and compare. `src/auth` uses PBKDF2-SHA256 with a random salt and 600 000 rounds, so guessing is slow even if your database leaks. |
| **[CSRF](glossary.md#csrf)** | Cross-site request forgery: a page on another site makes the user's browser send a request to *your* site, with the user's cookies. Lyn blocks this for you (see the [FAQ](#do-i-need-csrf-tokens)). |
| **[OAuth](glossary.md#oauth)** | "Sign in with GitHub": GitHub tells your app who the user is, so the user needs no password with you. |
| **PKCE** | An extra one-time secret in the OAuth flow. Even if someone steals the code GitHub sends back, they can't use it without this secret. |
| **Gate / ability** | A named permission such as `"admin"` or `"edit-posts"`, and the rule that decides it. |
| **[Rate limit](glossary.md#rate-limit)** | "At most N requests per M seconds", to slow down attackers. |

## How a request is checked

1. You set `app.Enforcer = auth.Default` once in `main.go`. If you forget, Lyn falls back to
   `auth.Default` whenever the `auth` package is linked in, and if no enforcer exists at all,
   pages, RPCs and endpoints that carry `//lyn:auth`, `//lyn:ratelimit` or `//lyn:middleware`
   are refused with a 500 instead of running unprotected.
2. For every page, [server function (RPC)](glossary.md#server-function-rpc) and `//lyn:route`
   [endpoint](glossary.md#endpoint) that has directives, Lyn runs, in this order:
   rate limit → sign-in and ability check → named middleware. The first failure stops the request.
3. `auth.Default.User(r)` finds the user. It tries a bearer token first, then the session cookie.
   With a `Provider` set, it reloads the user by ID every time, so a deleted or demoted user loses
   access on their next request.

| Directive | Guest | Signed in, missing the ability |
|---|---|---|
| `//lyn:auth` | 401 | – |
| `//lyn:auth admin` | 401 | 403 |
| `//lyn:auth redirect=/login` (pages) | 302 to `/login` | – |
| `//lyn:auth admin redirect=/login` (pages) | 302 to `/login` | 403 page (no redirect) |

## Quick start

A complete app with sign-up, sign-in, sign-out and a page only signed-in users can see. Create a project
with `lyn new app --minimal` and add these files. (Without `--minimal`, `lyn new` writes a sign-in for you: `app/users/users.go` and
`ui/pages/account.lyng`, with the accounts in the database.) If you pick another name, change `app/` in the imports to the
module name in your `go.mod`.

**File: `users/users.go`** stores users. It's plain Go, kept in memory so the example runs anywhere.
In a real app, read and write your database here (see [db.md](db.md)).

```go
// Package users is a small in-memory user store for the examples.
// In a real app, keep users in your database (see docs/db.md).
package users

import (
	"errors"
	"strconv"
	"strings"
	"sync"

	"github.com/lynjsx/lyn-go/src/auth"
)

// Store keeps users in memory. It implements auth.UserProvider.
type Store struct {
	mu      sync.RWMutex
	byID    map[string]*auth.User
	byEmail map[string]*auth.User
	nextID  int
}

// Default is the store the app uses.
var Default = &Store{byID: map[string]*auth.User{}, byEmail: map[string]*auth.User{}}

// ErrEmailTaken is returned by Create when the email is already registered.
var ErrEmailTaken = errors.New("that email is already registered")

func normalize(email string) string { return strings.ToLower(strings.TrimSpace(email)) }

// Create hashes the password and stores a new user.
func (s *Store) Create(email, name, password string) (*auth.User, error) {
	email = normalize(email)
	if email == "" || !strings.Contains(email, "@") {
		return nil, errors.New("enter a valid email address")
	}
	if len(password) < 8 {
		return nil, errors.New("the password must have at least 8 characters")
	}
	// Never store the password itself: store a slow, salted hash of it.
	hash, err := auth.HashPassword(password)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, taken := s.byEmail[email]; taken {
		return nil, ErrEmailTaken
	}
	s.nextID++
	u := &auth.User{
		ID:           strconv.Itoa(s.nextID),
		Email:        email,
		Name:         strings.TrimSpace(name),
		Role:         "member",
		PasswordHash: hash,
	}
	s.byID[u.ID] = u
	s.byEmail[email] = u
	return u, nil
}

// FindByEmail returns (nil, nil) when nobody has that email.
func (s *Store) FindByEmail(email string) (*auth.User, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.byEmail[normalize(email)], nil
}

// FindByID returns (nil, nil) for an unknown ID, as auth.UserProvider requires.
func (s *Store) FindByID(id string) (*auth.User, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.byID[id], nil
}

// ListUsers lists every user (Lyn Studio uses it for impersonation in development).
func (s *Store) ListUsers() ([]*auth.User, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]*auth.User, 0, len(s.byID))
	for _, u := range s.byID {
		out = append(out, u)
	}
	return out, nil
}
```

**File: `main.go`** connects auth to the app.

```go
package main

import (
	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
	"github.com/lynjsx/lyn-go/src/config"
	"github.com/lynjsx/lyn-go/src/dev"

	"app/users"
)

func main() {
	_ = config.LoadEnv(".env")

	// Tell auth where users live. Attempt() looks users up here, and User() reloads
	// the signed-in user on every request, so a deleted user is logged out at once.
	auth.Default.Provider = users.Default

	app := lyn.FromConfig("lyn.json")
	// This checks //lyn:auth, //lyn:ratelimit and //lyn:middleware.
	app.Enforcer = auth.Default
	app.Use(auth.SecurityHeaders())

	if app.Hot {
		dev.NewStudio(".", app)
	}
	app.MustRun()
}
```

**File: `ui/lib/account.lyng`** holds the server functions the forms call. They run only on the
server. Lyn turns each one into an RPC because a form handler calls it.

```go
package lib

import (
	"context"
	"net/http"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"

	"app/users"
)

// SignUp creates an account and signs the new user in.
// At most 5 sign-ups per minute from one IP address.
//
//lyn:ratelimit 5 60
func SignUp(ctx context.Context, name string, email string, password string) (string, error) {
	u, err := users.Default.Create(email, name, password)
	if err != nil {
		return "", lyn.NewRpcError(err.Error(), http.StatusUnprocessableEntity)
	}
	// Login stores the user in the session and sends a new session cookie.
	auth.Default.Login(lyn.ResponseWriter(ctx), lyn.Request(ctx), u)
	return u.Name, nil
}

// SignIn checks the email and password and starts a session.
// At most 10 tries per minute from one IP address, to slow down password guessing.
//
//lyn:ratelimit 10 60
func SignIn(ctx context.Context, email string, password string) (string, error) {
	u, err := auth.Default.Attempt(lyn.ResponseWriter(ctx), lyn.Request(ctx), email, password)
	if err != nil {
		// A 401 "Invalid credentials" error. It never says whether the email
		// or the password was wrong, so attackers can't learn who has an account.
		return "", err
	}
	return u.Name, nil
}

// SignOut ends the session and clears the cookie.
func SignOut(ctx context.Context) bool {
	auth.Default.Logout(lyn.ResponseWriter(ctx), lyn.Request(ctx))
	return true
}
```

**File: `ui/pages/Signup.lyng`** (URL `/signup`)

```go
package pages

import (
	"github.com/lynjsx/lyn-go/lyn"

	"app/ui/lib"
)

func Signup() lyn.Node {
	lyn.PageTitle("Create an account")
	name := lyn.State("")
	email := lyn.State("")
	password := lyn.State("")
	msg := lyn.State("")

	return (
		<main>
			<h1>Create an account</h1>
			<form onSubmit={(e) => {
				e.preventDefault()
				_, err := lib.SignUp(name, email, password)
				if err != nil {
					msg = err.Error()
					return
				}
				lyn.Navigate("/dashboard")
			}}>
				<input value={name} onInput={(e) => name = e.target.value} placeholder="Your name" />
				<input type="email" autocomplete="email" value={email} onInput={(e) => email = e.target.value} placeholder="Email" />
				<input type="password" autocomplete="new-password" value={password} onInput={(e) => password = e.target.value} placeholder="Password (8+ characters)" />
				<button type="submit">Sign up</button>
			</form>
			{msg != "" ? <p role="alert">{msg}</p> : nil}
			<p>Already have an account? <a href="/login">Sign in</a></p>
		</main>
	)
}
```

**File: `ui/pages/Login.lyng`** (URL `/login`)

```go
package pages

import (
	"github.com/lynjsx/lyn-go/lyn"

	"app/ui/lib"
)

func Login() lyn.Node {
	lyn.PageTitle("Sign in")
	email := lyn.State("")
	password := lyn.State("")
	msg := lyn.State("")

	return (
		<main>
			<h1>Sign in</h1>
			<form onSubmit={(e) => {
				e.preventDefault()
				_, err := lib.SignIn(email, password)
				if err != nil {
					msg = err.Error() // "Invalid credentials" or "Too many requests..."
					return
				}
				lyn.Navigate("/dashboard")
			}}>
				<input type="email" autocomplete="email" value={email} onInput={(e) => email = e.target.value} placeholder="Email" />
				<input type="password" autocomplete="current-password" value={password} onInput={(e) => password = e.target.value} placeholder="Password" />
				<button type="submit">Sign in</button>
			</form>
			{msg != "" ? <p role="alert">{msg}</p> : nil}
			<p>New here? <a href="/signup">Create an account</a></p>
		</main>
	)
}
```

**File: `ui/pages/Dashboard.lyng`** (URL `/dashboard`, signed-in users only)

```go
package pages

import (
	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"

	"app/ui/lib"
)

// Guests who open /dashboard are sent to /login.
//
//lyn:auth redirect=/login
func Dashboard() lyn.Node {
	lyn.PageTitle("Dashboard")
	u := auth.Default.User(lyn.PageRequest())
	if u == nil {
		// //lyn:auth already sent guests away. This check is a second safety net,
		// for example if app.Enforcer was forgotten in main.go.
		lyn.PageRedirect("/login")
		return nil
	}

	return (
		<main>
			<h1>Welcome, {u.Name}!</h1>
			<p>You are signed in as {u.Email}.</p>
			<button onClick={() => {
				lib.SignOut()
				lyn.Navigate("/login")
			}}>Sign out</button>
		</main>
	)
}
```

Run it with `lyn serve`, open `/dashboard` (you land on `/login`), create an account, and you are on
the dashboard. What happened:

- `SignUp` hashed the password, and `Login` put the user ID in a new session. The response set an
  `HttpOnly; SameSite=Lax` cookie (plus `Secure` on HTTPS). JavaScript can't read it, and other sites
  can't use it.
- `//lyn:auth redirect=/login` on `Dashboard` checked the session before the page rendered.
- The 11th sign-in attempt within a minute from the same IP gets `429 Too many requests`.

> Sessions live in the server's memory unless you [choose another place](#keep-sessions-in-a-database-redis-or-the-cookie).
> Restarting the server then signs everyone out, and two server processes don't share sessions.

## Use cases

Each use case builds on the Quick start files.

### Protect a server function and show different content to guests

Use this when a page is public but some actions need an account.

**File: `ui/pages/Index.lyng`** (URL `/`)

```go
package pages

import (
	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
)

// The home page is public. It greets signed-in users and invites guests to sign in.
func Index() lyn.Node {
	u := auth.Default.User(lyn.PageRequest()) // nil for guests

	if u == nil {
		return (
			<main>
				<h1>Welcome!</h1>
				<p><a href="/login">Sign in</a> or <a href="/signup">create an account</a>.</p>
			</main>
		)
	}
	return (
		<main>
			<h1>Welcome back, {u.Name}!</h1>
			<p><a href="/dashboard">Go to your dashboard</a></p>
		</main>
	)
}
```

**File: `ui/lib/notes.lyng`**

```go
package lib

import (
	"context"
	"net/http"
	"strings"
	"sync"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
)

var (
	notesMu sync.Mutex
	notes   = map[string][]string{} // user ID -> notes
)

// SaveNote stores a note for the signed-in user.
// //lyn:auth rejects guests with 401 before this code runs.
//
//lyn:auth
func SaveNote(ctx context.Context, text string) ([]string, error) {
	// Take the user from the session, never from a parameter. Anyone can call
	// this function with any arguments, so a "userID" argument could be faked.
	u := auth.Default.User(lyn.Request(ctx))

	text = strings.TrimSpace(text)
	if text == "" {
		return nil, lyn.NewRpcError("Write something first", http.StatusUnprocessableEntity)
	}
	notesMu.Lock()
	defer notesMu.Unlock()
	notes[u.ID] = append(notes[u.ID], text)
	return append([]string(nil), notes[u.ID]...), nil
}
```

**File: `ui/pages/Notes.lyng`** (URL `/notes`)

```go
package pages

import (
	"github.com/lynjsx/lyn-go/lyn"

	"app/ui/lib"
)

//lyn:auth redirect=/login
func Notes() lyn.Node {
	list := lyn.State([]string{})
	draft := lyn.State("")
	msg := lyn.State("")

	return (
		<main>
			<input value={draft} onInput={(e) => draft = e.target.value} />
			<button onClick={() => {
				saved, err := lib.SaveNote(draft)
				if err != nil {
					msg = err.Error()
					return
				}
				list = saved
				draft = ""
				msg = ""
			}}>Save</button>
			{msg != "" ? <p role="alert">{msg}</p> : nil}
			<ul>
				{lyn.MapIndexed(list, func(i int, n string) lyn.Node {
					return <li key={i}>{n}</li>
				})}
			</ul>
		</main>
	)
}
```

Protect the page **and** the function. The page directive only guards the HTML. The RPC is a separate
URL (`POST /_lyn/rpc`) that anyone can call, so it needs its own `//lyn:auth`.

### Protect a whole section of pages

**In `main.go`, before `app.MustRun()`:**

```go
app.Use(section("/admin", "admin"))
```

**File: `section.go`**

```go
package main

import (
	"net/http"
	"strings"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
)

// section lets only users with the ability open prefix and every address below it.
func section(prefix, ability string) lyn.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == prefix || strings.HasPrefix(r.URL.Path, prefix+"/") {
				user := auth.Default.User(r)
				if user == nil {
					http.Redirect(w, r, lyn.URL("/login"), http.StatusSeeOther)
					return
				}
				if !auth.Default.Can(user, ability) {
					http.Error(w, "Forbidden", http.StatusForbidden)
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}
```

This covers pages, endpoints and `public/` files in the section; a `//lyn:auth` on a layout is a compile error. Server
functions answer at `/_lyn/rpc`, not below `/admin`, so each one still needs its own `//lyn:auth`.

### Only admins can delete

Use gates when some actions are for certain roles, and ownership checks when people may only change
their own data.

**In `main.go`, after setting the provider:**

```go
// A gate is a named yes/no rule. //lyn:auth admin and auth.Default.Can(u, "admin") use it.
auth.Default.DefineGate("admin", func(u *auth.User) bool {
	return u.Role == "admin"
})
// Gates can combine roles and abilities.
auth.Default.DefineGate("moderate", func(u *auth.User) bool {
	return u.Role == "admin" || u.Role == "moderator"
})
```

If no gate has that name, `Can(u, ability)` checks `u.Role == ability`, then `u.Abilities` (exact match or `"*"`),
and finally delegates to `auth.DefaultPermissions.Allowed(ability, u)` (Granular RBAC Roles & User Groups, supporting
wildcards like `catalog.*` and OR expressions like `catalog.edit|catalog.admin`). A gate is the clearer choice for
custom Go logic across roles; for fine-grained UI and endpoint permissions manageable at runtime, use Granular RBAC
below.

**File: `users/delete.go`**

```go
package users

// Delete removes a user. Because auth.Default.Provider is set, the deleted user
// is signed out on their next request: User() reloads users by ID and finds nobody.
func (s *Store) Delete(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if u, ok := s.byID[id]; ok {
		delete(s.byEmail, u.Email)
		delete(s.byID, id)
	}
}
```

**File: `ui/lib/posts.lyng`**

```go
package lib

import (
	"context"
	"net/http"
	"sync"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"

	"app/users"
)

type Post struct {
	ID      int    `json:"id"`
	OwnerID string `json:"ownerId"`
	Title   string `json:"title"`
}

var (
	postsMu sync.Mutex
	posts   = map[int]Post{}
)

// DeletePost lets the author of a post, or an admin, delete it.
//
//lyn:auth
func DeletePost(ctx context.Context, id int) (bool, error) {
	u := auth.Default.User(lyn.Request(ctx))

	postsMu.Lock()
	defer postsMu.Unlock()
	p, ok := posts[id]
	if !ok {
		return false, lyn.NewRpcError("Post not found", http.StatusNotFound)
	}
	// Check ownership on the server. Hiding the button in the page is not enough:
	// anyone can call this function directly with any post ID.
	if p.OwnerID != u.ID && !auth.Default.Can(u, "admin") {
		return false, lyn.NewRpcError("You can only delete your own posts", http.StatusForbidden)
	}
	delete(posts, id)
	return true, nil
}

// DeleteUser is for admins only: //lyn:auth admin answers 401 to guests
// and 403 to signed-in users who fail the "admin" gate.
//
//lyn:auth admin
func DeleteUser(ctx context.Context, userID string) (bool, error) {
	me := auth.Default.User(lyn.Request(ctx))
	if userID == me.ID {
		return false, lyn.NewRpcError("You can't delete your own account here", http.StatusUnprocessableEntity)
	}
	users.Default.Delete(userID)
	return true, nil
}
```

**File: `ui/pages/admin/Users.lyng`** (URL `/admin/users`)

```go
package admin

import (
	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"

	"app/ui/lib"
	"app/users"
)

// Only users who pass the "admin" gate can open /admin/users.
// Signed-in non-admins get a 403 page; guests go to /login.
//
//lyn:auth admin redirect=/login
func Users() lyn.Node {
	all, _ := users.Default.ListUsers()
	rows := lyn.State(all)
	msg := lyn.State("")

	return (
		<main>
			<h1>Users</h1>
			{msg != "" ? <p role="alert">{msg}</p> : nil}
			<ul>
				{lyn.Map(rows, func(u *auth.User) lyn.Node {
					return (
						<li key={u.ID}>
							{u.Email}
							<button onClick={() => {
								_, err := lib.DeleteUser(u.ID)
								if err != nil {
									msg = err.Error()
									return
								}
								rows = lyn.Filter(rows, func(x *auth.User) bool { return x.ID != u.ID })
							}}>Delete</button>
						</li>
					)
				})}
			</ul>
		</main>
	)
}
```

To show a button only to people who may use it, compute a flag on the server, for example
`canDelete := u != nil && auth.Default.Can(u, "admin")`, and render the button when it's true — or use a
Granular RBAC permission attribute (`<button permission="posts.delete">`). That only changes the looks; the
check inside `DeletePost` (or `//lyn:permission`) is what protects the data.

### Granular RBAC: Permission Objects, Roles & User Groups

When flat roles are too coarse, use `auth.DefaultPermissions` (`*auth.PermissionManager`) to declare fine-grained
**Permission Objects**, group them into **Roles**, assign Roles to **User Groups** (or directly to users), and
manage everything interactively in the [Application Admin Console (`/_lyn/admin#rbac/roles`)](admin.md#granular-rbac--permission-objects).

**1. Enforce permissions on endpoints, RPCs, components, and JSX in `.lyng`:**

```go
// Enforces HTTP 401 (guest) / 403 (forbidden) on endpoints and server RPCs:
//lyn:permission catalog.manage
//lyn:route POST /api/admin/products
func AdminCreateProduct(...) ...

// Hides a component (or renders fallback HTML) when denied:
//lyn:permission billing.view fallback="<p>Upgrade plan</p>"
func BillingCard() lyn.Node { ... }

// Gate individual HTML tags, components, or inline JSX (stripped from DOM HTML):
func Toolbar() lyn.Node {
	return (
		<section>
			<div permission="catalog.manage"><a href="/_lyn/admin#catalog">Manage</a></div>
			{isAllowed("catalog.export|catalog.admin") && <a href="/api/catalog">Export JSON</a>}
		</section>
	)
}
```

**2. Define Permission Objects, Roles, and User Groups in Go:**

When a database is attached (`db.Connect(driver, dsn)` or `auth.DefaultPermissions.SetDB(conn)`), `src/auth`
auto-creates and persists to 7 SQL tables (`lyn_permission_objects`, `lyn_roles`, `lyn_role_permissions`,
`lyn_user_groups`, `lyn_user_group_members`, `lyn_group_roles`, `lyn_user_roles`). Without a database, it
uses a thread-safe in-memory store automatically.

```go
ctx := context.Background()
_ = auth.DefinePermission("catalog.manage", "Manage Catalog", "Catalog", "Create or edit products")

role, _ := auth.CreateRole(ctx, "Catalog Manager", "catalog_manager", "Catalog access", []string{"catalog.*"})
_, _ = auth.CreateUserGroup(ctx, "Merchandising", "merchandising", "Merch team", []int64{role.ID}, []string{"2"})

allowed := auth.PermissionsAllowed("catalog.manage", user) // true (matched by catalog.*)
allOK := auth.PermissionsAllowedAll([]string{"catalog.view", "catalog.manage"}, user)
report, _ := auth.InspectUser(ctx, "2") // Groups, Roles, and effective Permissions
```

- **Wildcards & OR expressions**: `*` matches everything; `catalog.*` and `billing:*` match prefixes; `a|b` allows either key.
- **`Manager.Can` delegation**: `auth.Default.Can(u, ability)` checks explicit `DefineGate` rules, `u.Role`, and `u.Abilities` first, then delegates to `auth.DefaultPermissions.Allowed(ability, u)`. Both `//lyn:auth <ability>` and `//lyn:permission <key>` therefore work seamlessly with RBAC Roles and User Groups.
- **Ids that don't exist**: `CreateUserGroup`, `UpdateUserGroup`, `SetUserRoles` and the like return an error such as `Role #9 not found.` and change nothing. Each change is one transaction, also when two administrators work at once.
- **Testing overrides**: use `auth.GrantPermissions([]string{"catalog.*"})` / `auth.ClearPermissionGrants()`, or `auth.SetPermissionResolver(fn)` for custom permission sources.

See [admin.md](admin.md) for the full `/_lyn/admin` Access Control UI and discovery guide.

### Sign in with GitHub

Use this so people can sign in with an account they already have. Google, Discord and Microsoft work the
same way: change `"github"` to `"google"`, `"discord"` or `"microsoft"`.

First, register an "OAuth App" in your GitHub settings with the callback URL
`http://127.0.0.1:3000/auth/github/callback`, and put the values in `.env` (never in code):

```bash
GITHUB_CLIENT_ID=your-client-id
GITHUB_CLIENT_SECRET=your-client-secret
APP_URL=http://127.0.0.1:3000
APP_KEY=paste-the-output-of-openssl-rand-hex-32
```

The flow: your app sends the browser to GitHub → the user clicks "Authorize" → GitHub sends the browser
back to your callback with a one-time `code` → your server swaps the code for the user's profile.

**File: `users/oauth.go`** finds or creates the local user for a GitHub account.

```go
package users

import (
	"strconv"

	"github.com/lynjsx/lyn-go/src/auth"
)

// externalKeys maps "github:12345" style keys to local user IDs (guarded by Store.mu).
var externalKeys = map[string]string{}

// FindOrCreateFromOAuth returns the local user for a social login and creates
// one on the first visit.
func (s *Store) FindOrCreateFromOAuth(p *auth.OAuthUser) (*auth.User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	// 1. Seen this account before? Look it up by Key() ("github:12345"), never by
	//    the bare ID: two providers can both have a user "12345".
	if id, ok := externalKeys[p.Key()]; ok {
		if u := s.byID[id]; u != nil {
			return u, nil
		}
	}
	email := normalize(p.Email)
	// 2. Link to an existing account by email ONLY when the provider verified the
	//    email. Otherwise anyone could add your address to their GitHub account
	//    and take over your account here.
	if p.EmailVerified && email != "" {
		if u := s.byEmail[email]; u != nil {
			externalKeys[p.Key()] = u.ID
			return u, nil
		}
	}
	// 3. Create a new account. It has no password hash, so nobody can sign in
	//    to it with a password (VerifyPassword rejects an empty hash).
	s.nextID++
	u := &auth.User{ID: strconv.Itoa(s.nextID), Name: p.Name, Role: "member"}
	if p.EmailVerified && email != "" {
		u.Email = email
		s.byEmail[email] = u
	}
	s.byID[u.ID] = u
	externalKeys[p.Key()] = u.ID
	return u, nil
}
```

**File: `oauth.go`** (package `main`) has the two browser handlers.

```go
package main

import (
	"log"
	"net/http"

	"github.com/lynjsx/lyn-go/src/auth"

	"app/users"
)

// githubStart sends the browser to GitHub's "Authorize this app?" page.
// It also sets a short-lived signed cookie that holds the random state and
// the PKCE secret, so the callback can check that this browser started the login.
func githubStart(w http.ResponseWriter, r *http.Request) {
	if err := auth.OAuthRedirect(w, r, "github", nil, nil); err != nil {
		log.Printf("github login: %v", err)
		http.Error(w, "GitHub sign-in is not available", http.StatusInternalServerError)
	}
}

// githubCallback is where GitHub sends the browser back, with ?code=...&state=...
func githubCallback(w http.ResponseWriter, r *http.Request) {
	// HandleOAuthCallback checks the state cookie, swaps the code for an access
	// token (with the PKCE verifier) and loads the GitHub profile.
	profile, err := auth.HandleOAuthCallback(r.Context(), w, r, "github")
	if err != nil {
		// The user pressed "Cancel", the link expired (10 minutes), the state did
		// not match (a forged link), or GitHub was unreachable.
		log.Printf("github callback: %v", err)
		http.Redirect(w, r, "/login?error=github", http.StatusFound)
		return
	}
	u, err := users.Default.FindOrCreateFromOAuth(profile)
	if err != nil {
		http.Error(w, "could not sign you in", http.StatusInternalServerError)
		return
	}
	auth.Default.Login(w, r, u) // same session as a password login
	http.Redirect(w, r, "/dashboard", http.StatusFound)
}
```

**File: `main.go`** configures GitHub and mounts the handlers next to the app.

```go
package main

import (
	"log"
	"net/http"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
	"github.com/lynjsx/lyn-go/src/config"
	"github.com/lynjsx/lyn-go/src/dev"

	"app/users"
)

func main() {
	_ = config.LoadEnv(".env")
	auth.Default.Provider = users.Default

	// Values come from the GitHub "OAuth App" settings page. Keep them in .env,
	// never in the code.
	err := auth.ConfigureOAuth(auth.OAuthConfig{
		Provider:     "github",
		ClientID:     config.Env("GITHUB_CLIENT_ID"),
		ClientSecret: config.Env("GITHUB_CLIENT_SECRET"),
		// Must match the "Authorization callback URL" registered at GitHub exactly.
		RedirectURI: config.Env("APP_URL", "http://127.0.0.1:3000") + "/auth/github/callback",
		PKCE:        true,
	})
	if err != nil {
		log.Fatal(err)
	}

	app := lyn.FromConfig("lyn.json")
	app.Enforcer = auth.Default
	app.Use(auth.SecurityHeaders())
	if app.Hot {
		dev.NewStudio(".", app)
	}

	// OAuth needs plain browser redirects, so mount two ordinary handlers
	// next to the Lyn app.
	mux := http.NewServeMux()
	mux.HandleFunc("GET /auth/github", githubStart)
	mux.HandleFunc("GET /auth/github/callback", githubCallback)
	mux.Handle("/", app)

	addr := config.Env("LYN_ADDR", "127.0.0.1:3000")
	log.Printf("listening on http://%s", addr)
	srv := lyn.HardenServer(&http.Server{Addr: addr, Handler: mux}) // the limits app.ListenAndServe uses
	log.Fatal(srv.ListenAndServe())
}
```

Add a link on the Login page: `<a href="/auth/github">Sign in with GitHub</a>`. It must be a normal
link (a full page load), not an RPC, because the browser has to visit GitHub.

The state cookie is signed with `APP_KEY` from the environment when it is set (or the key you pass to
`auth.DefaultOAuth.SetStateSecret`). Set `APP_KEY` so every server process uses the same key.

### Give a mobile app or script an API token

Use bearer tokens when the caller is not a browser, for example a phone app, a CLI or another server.

**In `main.go`, before the app starts** (add `"log"` to the imports):

```go
// Tokens are signed with this key. Without it, auth uses a random key that
// changes on every restart, so all tokens stop working after a deploy.
appKey := config.Env("APP_KEY")
if len(appKey) < 32 {
	log.Fatal("APP_KEY must be a random string of at least 32 characters (try: openssl rand -hex 32)")
}
auth.Default.TokenSecret = []byte(appKey)
```

**File: `ui/api/tokens.lyng`**

```go
package api

import (
	"context"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
)

// CreateToken trades an email and password for a token that lasts 30 days.
// POST /api/v1/tokens  {"email": "...", "password": "..."}
//
//lyn:route POST /api/v1/tokens
//lyn:ratelimit 10 60
func CreateToken(ctx context.Context, email string, password string) (map[string]any, error) {
	u, err := auth.Default.Attempt(lyn.ResponseWriter(ctx), lyn.Request(ctx), email, password)
	if err != nil {
		return nil, err // 401 Invalid credentials
	}
	ttl := 30 * 24 * time.Hour
	token, err := auth.Default.IssueToken(u, ttl)
	if err != nil {
		return nil, err
	}
	return map[string]any{"token": token, "expiresIn": int(ttl.Seconds())}, nil
}

// Me returns the caller's profile. //lyn:auth accepts a session cookie or an
// "Authorization: Bearer <token>" header.
//
//lyn:route GET /api/v1/me
//lyn:auth
func Me(ctx context.Context) map[string]any {
	u := auth.Default.User(lyn.Request(ctx))
	return map[string]any{"id": u.ID, "email": u.Email, "name": u.Name}
}
```

Try it:

```bash
curl -X POST http://127.0.0.1:3000/api/v1/tokens \
  -H "Content-Type: application/json" \
  -d '{"email":"ada@example.com","password":"correct horse"}'
# {"expiresIn":2592000,"token":"eyJ0eXAi...."}

curl http://127.0.0.1:3000/api/v1/me -H "Authorization: Bearer eyJ0eXAi...."
# {"email":"ada@example.com","id":"1","name":"Ada"}
```

Tokens are signed, not stored: the server can check one without a database lookup, and you can't
"delete" a single token. To cancel tokens early, call `auth.Default.RevokeUserTokens(userID)` (next
use case). Treat a token like a password: send it only over HTTPS and don't log it.

### Change a password and sign out every other device

Use this for "Change password" and "Sign out everywhere" buttons, and after a suspected account theft.

**File: `users/password.go`**

```go
package users

import (
	"errors"

	"github.com/lynjsx/lyn-go/src/auth"
)

// SetPassword replaces a user's password hash.
func (s *Store) SetPassword(id, password string) error {
	if len(password) < 8 {
		return errors.New("the password must have at least 8 characters")
	}
	hash, err := auth.HashPassword(password)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.byID[id]
	if !ok {
		return errors.New("user not found")
	}
	u.PasswordHash = hash
	return nil
}
```

**File: `ui/lib/password.lyng`**

```go
package lib

import (
	"context"
	"net/http"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"

	"app/users"
)

// ChangePassword sets a new password and signs out every other browser and
// every API token of this user.
//
//lyn:auth
//lyn:ratelimit 5 60
func ChangePassword(ctx context.Context, current string, next string) (bool, error) {
	w, r := lyn.ResponseWriter(ctx), lyn.Request(ctx)
	u := auth.Default.User(r)

	// Ask for the current password, so someone who finds an unlocked laptop
	// can't lock the owner out.
	if !auth.VerifyPassword(current, u.PasswordHash) {
		return false, lyn.NewRpcError("Your current password is not correct", http.StatusUnprocessableEntity)
	}
	if err := users.Default.SetPassword(u.ID, next); err != nil {
		return false, lyn.NewRpcError(err.Error(), http.StatusUnprocessableEntity)
	}
	// Reject every session and token issued before now, on every device.
	if err := auth.Default.RevokeUserTokens(u.ID); err != nil {
		return false, err
	}
	// That includes this browser's session, so start a fresh one here.
	auth.Default.Login(w, r, u)
	return true, nil
}
```

**File: `ui/pages/Settings.lyng`** (URL `/settings`)

```go
package pages

import (
	"github.com/lynjsx/lyn-go/lyn"

	"app/ui/lib"
)

//lyn:auth redirect=/login
func Settings() lyn.Node {
	current := lyn.State("")
	next := lyn.State("")
	msg := lyn.State("")

	return (
		<form onSubmit={(e) => {
			e.preventDefault()
			_, err := lib.ChangePassword(current, next)
			if err != nil {
				msg = err.Error()
				return
			}
			current = ""
			next = ""
			msg = "Password changed. Your other devices are signed out."
		}}>
			<input type="password" autocomplete="current-password" value={current} onInput={(e) => current = e.target.value} placeholder="Current password" />
			<input type="password" autocomplete="new-password" value={next} onInput={(e) => next = e.target.value} placeholder="New password" />
			<button type="submit">Change password</button>
			{msg != "" ? <p role="status">{msg}</p> : nil}
		</form>
	)
}
```

The default revocation store is in memory. With several server processes, share it:

```go
auth.Default.Revocations = auth.SharedRevocations(cache.NewDatabaseStore(conn, "_lyn_revocations"))
```

### Keep sessions in a database, Redis or the cookie

**In `main.go`, before `app.MustRun()`**, one of:

```go
// In the database: creates the _lyn_sessions table on first use.
auth.DefaultSessions.Backend = cache.NewDatabaseStore(conn, "_lyn_sessions")

// In Redis.
auth.DefaultSessions.Backend = cache.NewRedisStore("127.0.0.1:6379", config.Env("REDIS_PASSWORD"), 0, "myapp:")

// In files, for one server without a database.
auth.DefaultSessions.Backend = cache.NewFileStore("storage/sessions")

// In the visitor's cookie, encrypted: nothing to store, at most 4 KB.
if err := auth.DefaultSessions.UseCookies([]byte(config.Env("APP_KEY"))); err != nil {
	log.Fatal(err)
}
```

Sign-ins then survive a restart and work on every server process. A cookie session can't be taken back: a copy made
before `Logout` works until it expires, so keep `TTL` short or use a store.

```go
sess := auth.DefaultSessions.Get(lyn.ResponseWriter(ctx), lyn.Request(ctx))
sess.Set("cart", Cart{Items: []int{4, 8}})
cart, ok := auth.SessionValue[Cart](sess, "cart")
```

Stored values are JSON, so read numbers and structs with `SessionValue`. Change a session with `Set`, `Delete` and
`Flash`: writing to its `Values` map directly isn't saved.

### Tokens for another purpose or another API

```go
// A link that downloads one report for ten minutes. It doesn't sign anybody in.
token, err := auth.Default.IssueTokenFor(u, 10*time.Minute, "download", "report:42")
claims, err := auth.Default.VerifyTokenFor(token, "download", "report:42")

// Two APIs that share APP_KEY: each refuses the other's bearer tokens.
auth.Default.TokenAudience = "billing-api"
```

`VerifyTokenFor` only accepts the same type and audience. Tokens are accepted 30 seconds past their end
(`auth.TokenLeeway`), because the clocks of two servers differ.

### Slow down password guessing (also behind a load balancer)

Use this on any public sign-in form.

**Replace `SignIn` in `ui/lib/account.lyng` with this version** (and add `"strings"` to its imports):

```go
// SignIn checks the email and password, with two extra protections.
//
//lyn:ratelimit 10 60
func SignIn(ctx context.Context, email string, password string) (string, error) {
	w, r := lyn.ResponseWriter(ctx), lyn.Request(ctx)

	// //lyn:ratelimit counts per IP address. Attackers can use many addresses,
	// so also allow at most 5 tries per account every 15 minutes.
	key := "signin:" + strings.ToLower(strings.TrimSpace(email))
	if err := auth.Default.RateLimiter.Hit(w, key, 5, 15*60); err != nil {
		return "", err // 429 with a Retry-After header
	}

	u, err := auth.Default.Attempt(w, r, email, password)
	if err != nil {
		return "", err
	}
	// Hashes made by older versions use fewer PBKDF2 rounds. The password is
	// known to be right at this moment, so store a fresh, stronger hash.
	if auth.NeedsRehash(u.PasswordHash) {
		_ = users.Default.SetPassword(u.ID, password)
	}
	return u.Name, nil
}
```

The per-account limit has a cost: someone who knows an email can lock that person out for 15 minutes.
Keep the window short.

**Behind a load balancer or reverse proxy**, add this to `main.go` (with `"log"` imported):

```go
// Behind a load balancer every request comes from the balancer's IP, so all
// users would share one rate-limit bucket. Trust X-Forwarded-For only from
// the balancer's addresses (never from everyone: clients can fake it).
if err := auth.SetTrustedProxies("10.0.0.0/8"); err != nil {
	log.Fatal(err)
}
```

Use your balancer's real address range. `auth.ClientIP(r)` then returns the visitor's address.

### Let a front-end on another domain call your API

Use CORS when JavaScript on `https://admin.example.com` calls your app on `https://api.example.com`.
Browsers block such calls unless your server allows them.

**In `main.go`, after `lyn.FromConfig`:**

```go
app.Use(auth.CORS(auth.CORSOptions{
	// List exact origins. With "*" the browser never sends cookies.
	AllowOrigins:     []string{"https://admin.example.com"},
	AllowCredentials: true, // let that site send the session cookie
	MaxAge:           600,  // browsers may cache the preflight answer for 10 minutes
}))
// //lyn:route POST/PUT/PATCH/DELETE endpoints also block other origins
// unless they are trusted here (or send an Authorization header).
app.TrustedOrigins = []string{"https://admin.example.com"}
```

`AllowOrigins: []string{"*"}` is fine for a public, read-only API that uses bearer tokens. Never
combine credentials with "any origin"; `auth.CORS` refuses to do that even if you ask.

Server functions (RPCs) only accept calls from your own site, whatever the CORS settings. A front-end on
another domain should call `//lyn:route` endpoints instead.

### Test pages that need a signed-in user

Use `lyntest` so every protected page has a test. Run it with `lyn test ./...`.

**File: `app_test.go`**

```go
package main

import (
	"testing"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
	"github.com/lynjsx/lyn-go/src/lyntest"

	"app/users"
)

func TestDashboardNeedsSignIn(t *testing.T) {
	auth.Default.Provider = users.Default
	app := lyn.FromConfig("lyn.json")
	app.Enforcer = auth.Default

	// Guests are sent to /login.
	lyntest.New(t, app).Get("/dashboard").AssertRedirect("/login")

	// ActingAs signs each request with a bearer token for this user. The user
	// must exist in the provider, because User() reloads users by ID.
	ada, err := users.Default.Create("ada.test@example.com", "Ada", "correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	asAda := lyntest.New(t, app).ActingAs(ada)
	asAda.Get("/dashboard").AssertOK().AssertSee("Welcome, Ada!")

	// Ada is not an admin: the admin page and admin-only function answer 403.
	asAda.Get("/admin/users").AssertForbidden()
	asAda.RPC("app/ui/lib.DeleteUser", []any{"42"}).AssertForbidden()
}
```

The RPC name is `<module path>/<package dir>.<Function>`. Run `lyn list` to see the exact names.

## Common mistakes

| Symptom | Cause | Fix |
|---|---|---|
| A `//lyn:auth` page answers 500 "Access policy is not configured", or crashes with a nil pointer | No `PolicyEnforcer` is set and the `auth` package is not linked in | Add `app.Enforcer = auth.Default` in `main.go`. Also check `u == nil` in pages that use the user. |
| `lyn check` says a directive would be ignored | A typo, a blank line between the comment and `func`, a directive on something that isn't a page or function, or a value Lyn can't read | Put `//lyn:...` (no space after `//`) in the comment block directly above `func`, with the options listed under [Directives](#directives). |
| Sign-in always says "Invalid credentials" | Passwords were saved in plain text, or with another hash format | Save `auth.HashPassword(pw)` in `PasswordHash`. `VerifyPassword` only accepts `pbkdf2$sha256$...` hashes. |
| `Attempt` returns "auth provider not configured" | `auth.Default.Provider` is nil | Set `auth.Default.Provider` to your user store before the app starts. |
| Everyone is signed out after a restart or deploy | Sessions are kept in memory | [Keep them in a store](#keep-sessions-in-a-database-redis-or-the-cookie). |
| API tokens stop working after a restart, or work on one server but not the other | `TokenSecret` is the random default | Set `auth.Default.TokenSecret = []byte(config.Env("APP_KEY"))` with the same key everywhere. |
| A signed-in user is suddenly a guest, or a test with `ActingAs` gets 401/302 | `Provider.FindByID` returned an error or `nil` for that ID | Return `(user, nil)` for known IDs and `(nil, nil)` for unknown ones. Create the test user in the provider. |
| Everyone gets `429 Too many requests` at once | The app is behind a proxy, so all requests share the proxy's IP | Call `auth.SetTrustedProxies("<proxy range>")`. |
| `//lyn:ratelimit 5 60 key=login` blocks all users after 5 sign-ins | `key=` makes one shared bucket for everybody | Remove `key=` (the default key is function name + client IP), or build your own key with `RateLimiter.Hit`. |
| The other site's `fetch(..., {credentials: "include"})` fails | `AllowOrigins` is `"*"`, which never allows cookies | List the exact origin and set `AllowCredentials: true`. |
| A user's old tokens still work after "Sign out" | `Logout` only ends the current browser session | Call `auth.Default.RevokeUserTokens(u.ID)`. |
| Someone signed in to another person's account through "Sign in with Microsoft" | Accounts were linked by an unverified email | Look users up by `profile.Key()`. Link by email only if `profile.EmailVerified` is true (never for Microsoft). |
| Every visitor acts as the same user in development | `auth.Default.Impersonate(u)` (global, ignored in production) was left on | Use `ImpersonateSession`, which only affects one browser. |
| `Unknown server function` for a function you wrote | No event handler calls it, so Lyn never exposed it | Call it from an `onClick`/`onSubmit` handler, or make it a `//lyn:route` endpoint. |

## FAQ

### Sessions or tokens: which one do I use?

Use **sessions** for people in a browser. The cookie is `HttpOnly`, so JavaScript (and injected scripts)
can't read it, and Lyn handles it for you. Use **bearer tokens** for scripts, mobile apps and other
servers that can't keep cookies. One app can use both: `//lyn:auth` accepts either.

### Do I need CSRF tokens?

Not for RPCs and `//lyn:route` endpoints. Lyn already blocks cross-site requests to them. RPCs need an
`X-Lyn-Rpc: 1` header and a JSON body, which a plain HTML form on another site can't send, and they
reject requests whose `Origin`/`Sec-Fetch-Site` shows another site. Endpoints reject
`POST`/`PUT`/`PATCH`/`DELETE` from other origins unless the origin is in `app.TrustedOrigins` or the
request has an `Authorization` header. The session cookie is also `SameSite=Lax`.

You need a CSRF token only in a hand-written `http.Handler` that accepts a classic HTML form:

```go
// newsletterForm is a hand-written handler with a classic HTML form.
// RPCs and //lyn:route endpoints don't need this: Lyn checks them for you.
func newsletterForm(w http.ResponseWriter, r *http.Request) {
	sess := auth.DefaultSessions.Get(w, r) // creates a session (and cookie) if needed
	if r.Method == http.MethodPost {
		// A page on another site can make the browser POST here, with your
		// cookies. It can't read the token below, so it can't send it back.
		if !sess.VerifyCSRF(r.FormValue("_csrf")) {
			http.Error(w, "This form expired. Reload the page and try again.", http.StatusForbidden)
			return
		}
		// ... save r.FormValue("email") ...
		http.Redirect(w, r, "/thanks", http.StatusSeeOther)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprintf(w, `<form method="post">
  <input type="hidden" name="_csrf" value="%s">
  <input type="email" name="email">
  <button>Subscribe</button>
</form>`, html.EscapeString(sess.CSRF))
}
```

### Do sessions survive a restart?

Not by default: they are in the server's memory. Keep them
[in a database, Redis, files or the cookie](#keep-sessions-in-a-database-redis-or-the-cookie) to survive restarts and to
run several server processes.

### How long does a session last?

`SessionStore.TTL`, 24 hours by default, counted from sign-in. Reading the user does not extend it. To
change it, set `auth.DefaultSessions.TTL = 8 * time.Hour` before the app starts.

### Why does sign-in say "Invalid credentials" and not "No such user"?

So attackers can't use your sign-in form to find out who has an account. `Attempt` also takes the same
time for unknown emails (it checks a dummy hash) for the same reason. The Quick start sign-up form still
reveals that an email is taken; if that matters, send a "you already have an account" email instead.

### Where do I store roles?

In your user table. Fill `auth.User.Role` (one role) or `auth.User.Abilities` (a list) in `FindByID`.
Because `User()` reloads the user on every request, a role change applies on the next request.

### Can I see the app as another user while developing?

Yes. Lyn Studio (`/_lyn/studio`, development only) lists your users through `Provider.ListUsers` and
uses `ImpersonateSession`, which only affects your own browser.

## Reference

### Key types and globals

```go
var Default = NewManager(nil)               // uses DefaultSessions and DefaultRateLimiter
var DefaultRateLimiter = NewRateLimiter()
var DefaultSessions = NewSessionStore()     // cookie "lyn_session", TTL 24h
var DefaultOAuth = NewOAuthManager()        // GitHub, Google, Discord, Microsoft presets

const OAuthStateCookie = "_lyn_oauth_state"
const TokenTypeAccess = "access"            // `typ` claim of IssueToken tokens
const PBKDF2Iterations = 600_000            // rounds for new hashes
const MaxPBKDF2Iterations = 10_000_000      // VerifyPassword rejects more (CPU denial-of-service guard)
const DefaultCSP = "base-uri 'self'; object-src 'none'; frame-ancestors 'self'"
const DefaultHSTS = "max-age=31536000"
const DefaultRateLimiterMaxKeys = 100_000

type User struct {
    ID           string         `json:"id"`
    Email        string         `json:"email"`
    Name         string         `json:"name"`
    Role         string         `json:"role,omitempty"`
    PasswordHash string         `json:"-"`        // never sent to the browser
    Abilities    []string       `json:"abilities,omitempty"`
    Extra        map[string]any `json:"extra,omitempty"`
}

// FindByID must return (nil, nil) for an unknown ID; any error means "not signed in" (fail closed).
type UserProvider interface {
    FindByEmail(email string) (*User, error)
    FindByID(id string) (*User, error)
    ListUsers() ([]*User, error)
}

type Manager struct {
    Provider       UserProvider
    Sessions       *SessionStore
    RateLimiter    *RateLimiter
    TokenSecret    []byte          // random per process by default: set it from APP_KEY
    TokenAudience  string          // "aud" of IssueToken's tokens; VerifyToken refuses others
    Revocations    RevocationStore // NewMemoryRevocationStore() by default
    IdentitySource IdentitySource  // overrides SetIdentitySource for this Manager
}

type TokenClaims struct {
    Typ       string   `json:"typ"`
    Aud       string   `json:"aud,omitempty"`
    Sub       string   `json:"sub"`
    Email     string   `json:"email,omitempty"`
    Role      string   `json:"role,omitempty"`
    Abilities []string `json:"abilities,omitempty"`
    IssuedAt  int64    `json:"iat"` // Unix milliseconds
    Exp       int64    `json:"exp"` // Unix seconds
}

type Session struct {
    ID        string
    Values    map[string]any
    FlashNext map[string]any
    FlashNow  map[string]any
    CSRF      string
    ExpiresAt time.Time
}

type SessionStore struct {
    CookieName string           // "lyn_session"
    TTL        time.Duration    // 24h
    Secure     bool             // force the Secure cookie flag
    SecureMode CookieSecureMode // SecureAuto (default), SecureAlways, SecureNever
    Backend    cache.Store      // where sessions are kept; nil = in memory
}

type RateLimiter struct {
    MaxKeys int // default DefaultRateLimiterMaxKeys
}

type GateFunc func(u *User) bool
type RouteMiddleware func(w http.ResponseWriter, r *http.Request) error

type CORSOptions struct {
    AllowOrigins     []string                 // exact origins; "*" = any origin WITHOUT credentials
    AllowOriginFunc  func(origin string) bool // explicit opt-in for dynamic (credentialed) origins
    AllowMethods     []string                 // default GET, POST, PUT, PATCH, DELETE, OPTIONS
    AllowHeaders     []string                 // default Content-Type, Authorization, X-Lyn-Rpc, X-CSRF-TOKEN
    AllowCredentials bool
    MaxAge           int // preflight cache seconds (0 = header omitted)
}

type SecurityOptions struct {
    CSP         string // default DefaultCSP
    DisableCSP  bool
    HSTS        string // default DefaultHSTS (HTTPS requests only)
    DisableHSTS bool
}

type IdentitySource func(r *http.Request) (u *User, ok bool)

type RevocationStore interface {
    RevokeUser(userID string, at time.Time) error
    RevokedAt(userID string) (time.Time, error)
}
```

With no `AllowOrigins` and no `AllowOriginFunc`, `CORS` allows `"*"` (without credentials).

### API

```go
// Passwords & middleware
func HashPassword(plain string) (string, error) // PBKDF2-SHA256, 600k iterations, 16-byte random salt
func VerifyPassword(plain, encoded string) bool // constant time; rejects < 1000 or > 10M iterations
func NeedsRehash(encoded string) bool           // true for legacy (e.g. 210k) or malformed hashes
func RegisterMiddleware(name string, fn RouteMiddleware)
func NamedMiddlewares() []string
func CORS(opts CORSOptions) lyn.Middleware
func SecurityHeaders(opts ...SecurityOptions) lyn.Middleware
func ClientIP(r *http.Request) string
func SetTrustedProxies(cidrs ...string) error  // opt-in X-Forwarded-For support; no args clears the list
func SetIdentitySource(src IdentitySource)     // process-wide trusted upstream identity (split workers)
func NewMemoryRevocationStore() *MemoryRevocationStore

// Manager (implements lyn.PolicyEnforcer)
func NewManager(provider UserProvider) *Manager
func (m *Manager) Attempt(w http.ResponseWriter, r *http.Request, email, password string) (*User, error)
func (m *Manager) Login(w http.ResponseWriter, r *http.Request, u *User)
func (m *Manager) Logout(w http.ResponseWriter, r *http.Request)
func (m *Manager) User(r *http.Request) *User
func (m *Manager) IssueToken(u *User, ttl time.Duration) (string, error) // ttl <= 0 means 24h
func (m *Manager) VerifyToken(token string) (*TokenClaims, error)
func (m *Manager) IssueTokenFor(u *User, ttl time.Duration, typ, aud string) (string, error) // aud "" for none
func (m *Manager) VerifyTokenFor(token, typ, aud string) (*TokenClaims, error) // the same typ and aud, or an error
func SharedRevocations(store cache.Store) RevocationStore // cut-offs all processes see
func (m *Manager) RevokeUserTokens(userID string) error // kill tokens + sessions issued before now
func (m *Manager) Revoked(userID string, issuedAt time.Time) bool
func (m *Manager) DefineGate(ability string, fn GateFunc)
func (m *Manager) Can(u *User, ability string) bool
func (m *Manager) Impersonate(u *User)     // Deprecated: global; ignored in production
func (m *Manager) StopImpersonating()
func (m *Manager) ImpersonatedUser() *User
func (m *Manager) ImpersonateSession(w http.ResponseWriter, r *http.Request, u *User)
func (m *Manager) StopImpersonatingSession(w http.ResponseWriter, r *http.Request)
func (m *Manager) Enforce(w http.ResponseWriter, r *http.Request, name string, authMeta *lyn.AuthMeta, rl *lyn.RateLimitMeta, mw []string) error

// Sessions & Rate Limiter
func NewSessionStore() *SessionStore
func (s *SessionStore) UseCookies(secret []byte) error // sessions in the cookie, encrypted (AES-256-GCM)
func SessionValue[T any](sess *Session, key string) (T, bool) // also after a round trip through JSON
func (s *SessionStore) Lookup(r *http.Request) *Session // read-only; returns nil without allocating
func (s *SessionStore) Get(w http.ResponseWriter, r *http.Request) *Session // creates one if needed, extends the TTL
func (s *SessionStore) Regenerate(w http.ResponseWriter, sess *Session)
func (s *SessionStore) Destroy(w http.ResponseWriter, sess *Session)
func (s *SessionStore) PruneExpired() int
func (sess *Session) Set(k string, v any)
func (sess *Session) GetValue(k string) (any, bool)
func (sess *Session) Delete(k string)
func (sess *Session) Flash(key string, val any)
func (sess *Session) PullFlash(key string) (any, bool)
func (sess *Session) VerifyCSRF(token string) bool
func NewRateLimiter() *RateLimiter
func (rl *RateLimiter) Hit(w http.ResponseWriter, key string, max int, decaySeconds int) error // 429 *lyn.RpcError when over
func (rl *RateLimiter) Len() int
```

Behaviour worth knowing:

- `Attempt` returns a `401` `*lyn.RpcError` "Invalid credentials" for an unknown email or a wrong
  password, and runs a dummy hash check for unknown emails so both cases take the same time. On success
  it calls `Login`.
- `Login` rotates the session ID and sends a single `Set-Cookie`. This stops "session fixation", where an
  attacker plants a known session ID in your browser before you sign in. Values stored before sign-in (a
  cart, for example) are kept, but signing in as a *different* user than the session had clears them, and
  every `Login` ends impersonation.
- `User(r)` resolution order: development global impersonation (ignored when the request carries a
  bearer token) → trusted `IdentitySource` → valid bearer token → per-session impersonation → session
  user. An invalid bearer token falls through to the session.
- Without a `Provider`, a token's user comes from the token claims (role and abilities as they were when
  the token was issued). With a `Provider`, the user is reloaded by ID.
- `Can(nil, x)` is false; `Can(u, "")` is true. A gate defined with `DefineGate` wins; otherwise `u.Role == ability`,
  `u.Abilities` (exact match or `"*"`), or `auth.DefaultPermissions.Allowed(ability, u)` (Granular RBAC Roles &
  User Groups) must match.
- `Enforce` order: rate limit (key `name + ":" + ClientIP(r)` unless `key=` is given) → auth → named
  middleware. An unknown middleware name is a 500. Return a `*lyn.RpcError` from a middleware to choose
  the status code.
- `SecurityHeaders()` sets `X-Content-Type-Options: nosniff`, `X-Frame-Options: SAMEORIGIN`,
  `Referrer-Policy: strict-origin-when-cross-origin`, the baseline CSP and, on HTTPS only, HSTS.
  Handlers can still override any header.

### Directives

| Directive | Meaning |
|---|---|
| `//lyn:auth` | Must be signed in (401 otherwise). |
| `//lyn:auth <ability>` | Must be signed in and `Can(u, ability)` (403 otherwise). |
| `//lyn:auth [ability] redirect=/login` | On pages: send guests (401) to `/login` with a 302. A 403 is not redirected. |
| `//lyn:permission <key> [label=...] [group=...] [fallback=...]` | Granular RBAC check: enforces 401/403 on endpoints & RPCs, or hides/replaces a `.lyng` component with `fallback` when denied (see [admin.md](admin.md#granular-rbac--permission-objects)). |
| `//lyn:ratelimit <max> <window>` | At most `max` calls per window per client IP. Window: seconds (`60`, `60s`) or `5m`, `1h`. Defaults: `60 60`. |
| `//lyn:ratelimit <max> <window> key=<name>` | One shared bucket called `<name>` for **all** clients. |
| `//lyn:middleware A,B` | Run named middlewares registered with `auth.RegisterMiddleware`. |

A directive that would not guard anything is a compile error: a misspelled name, one separated from its
`func` by a blank line, a guard on a layout or on a component that isn't a page, a value or an option that can't be read,
the same guard twice, another sign where the colon belongs (`//lyn.auth`), or a `permission` attribute without a value.

```go
// Register a named middleware once in main.go, then use //lyn:middleware AuditLog.
auth.RegisterMiddleware("AuditLog", func(w http.ResponseWriter, r *http.Request) error {
	log.Printf("AUDIT %s %s", r.Method, r.URL.Path)
	return nil // return an error (e.g. lyn.NewRpcError("...", 403)) to stop the request
})
```

### Security model

- **Bearer tokens** are `base64url(claims).HMAC-SHA256(key, "lyn-auth-token.v1." + payload)` with a
  `typ: "access"` claim, a non-empty `sub`, `iat` (Unix ms) and `exp`. Every HMAC in Lyn is
  domain-separated, so an OAuth state cookie, service token or signed URL signed with the same
  `APP_KEY` can never be replayed as a login token.
- **Provider re-checks.** With `Manager.Provider` set, `User(r)` re-loads the session or token user by
  ID on every request: deleted users are logged out and role changes apply immediately. A valid
  token whose user no longer exists authenticates nobody. Provider errors fail closed.
- **Revocation.** `RevokeUserTokens(id)` records a cut-off in `Manager.Revocations` (in-memory by
  default; `SharedRevocations(store)` keeps them in a database or Redis for multi-process apps). Tokens and
  session logins older than the cut-off are rejected. `Logout` only destroys the current session:
  call `RevokeUserTokens` on password change or "log out everywhere".
- **Impersonation.** `Impersonate` / `StopImpersonating` are a deprecated global override. It has no effect
  in production and is ignored for any request carrying a bearer token. Use `ImpersonateSession`: it ends
  when the impersonating user's own account is deleted.
- **Session cookie** is `HttpOnly; SameSite=Lax` and `Secure` automatically when the request is HTTPS
  (`r.TLS` or `X-Forwarded-Proto: https`). Force it with `SessionStore.Secure = true` /
  `SecureMode = auth.SecureAlways`, or opt out with `SecureMode = auth.SecureNever`.
- **Sessions are in memory**, per process, unless `SessionStore.Backend` (a `cache.Store`) or `UseCookies` says
  otherwise. A store holds them under a hash of the cookie, so reading it doesn't let anybody sign in. While the
  store is down nobody is signed in, and browsers keep their cookie. They expire `TTL` after sign-in; `Get` extends the expiry,
  `Lookup` (used by `User`) does not. However often a session is used, it ends `MaxLifetime` after sign-in
  (30 days by default, 0 for no limit).
- **CORS** never reflects arbitrary origins with credentials: `"*"` is sent without
  `Access-Control-Allow-Credentials`. Always sends `Vary: Origin`; only real preflights
  (`OPTIONS` + `Access-Control-Request-Method`) are short-circuited with 204.
- **Rate limiter** uses a fixed window per key. It sweeps expired windows (amortised) and caps tracked
  keys (`MaxKeys`, default 100 000). Responses carry `X-RateLimit-Limit`, `X-RateLimit-Remaining` and,
  when over the limit, `Retry-After`. `ClientIP` ignores `X-Forwarded-For` unless the peer is in
  `SetTrustedProxies(...)`; then it returns the right-most hop that is not a trusted proxy. IPv6 clients
  are counted per /64 network (`ClientNetwork`), because one subscriber controls all its addresses.
- **Split-service workers**: `service.BootFromEnv` installs `service.ForwardedUserFromRequest` as the
  identity source, so `//lyn:auth` works on workers with the end user forwarded by the gateway.

> **Concurrency & Session Safety:** session pruning is amortised (only when the store doubled or a minute passed). `SessionStore.Lookup(r)` inspects existing sessions without allocating memory for anonymous requests, `Login` rotates the session ID in a single `Set-Cookie`, `Session.Set` / `GetValue` / `Delete` are mutex-protected, and `ImpersonateSession` / `StopImpersonatingSession` isolate impersonation per HTTP session (whereas `Impersonate` / `StopImpersonating` are global dev-only overrides for Lyn Studio).

### OAuth 2.0 PKCE (S256)

Zero-dependency OAuth 2.0 / OIDC login using cryptographic CSRF `state`, PKCE S256 (`code_verifier` +
`code_challenge`), and an `HttpOnly` `SameSite=Lax` HMAC-SHA256 signed state cookie
(`_lyn_oauth_state`, valid 10 minutes, cleared by the callback).

Built-in provider presets and their default scopes:

| Provider | Default scopes | Notes |
|---|---|---|
| `"github"` | `read:user`, `user:email` | Email from `/user/emails` (primary and verified only) |
| `"google"` | `openid`, `email`, `profile` | Adds `access_type=offline`, `prompt=select_account` |
| `"discord"` | `identify`, `email` | |
| `"microsoft"` | `openid`, `profile`, `email`, `User.Read` | `common` tenant |

```go
type OAuthProviderDef struct {
    AuthorizeURL         string // required
    TokenURL             string // required
    UserURL              string // required
    EmailsURL            string
    DefaultScopes        []string
    ExtraAuthorizeParams map[string]string
}

type OAuthConfig struct {
    Provider     string
    ClientID     string   // required
    ClientSecret string
    RedirectURI  string   // required; must match the provider's registered callback URL
    Scopes       []string // empty = the provider's DefaultScopes
    PKCE         bool
}

type OAuthUser struct {
    Provider      string         `json:"provider"`
    ID            string         `json:"id"`              // unique per provider only
    Email         string         `json:"email,omitempty"`
    EmailVerified bool           `json:"emailVerified"`
    TenantID      string         `json:"tenantId,omitempty"` // Microsoft tid
    OID           string         `json:"oid,omitempty"`      // Microsoft oid
    Name          string         `json:"name,omitempty"`
    AvatarURL     string         `json:"avatarUrl,omitempty"`
    AccessToken   string         `json:"-"`
    RefreshToken  string         `json:"-"`
    Raw           map[string]any `json:"raw,omitempty"`
    IDTokenClaims map[string]any `json:"-"` // id_token payload; signature NOT verified
}
func (u *OAuthUser) Key() string // "github:123"

type OAuthAuthResult struct {
    URL          string
    State        string
    CodeVerifier string
    CookieToken  string
}

// Package-level helpers (delegate to DefaultOAuth)
func NewOAuthManager() *OAuthManager
func RegisterOAuthProvider(name string, def OAuthProviderDef) error
func ConfigureOAuth(cfg OAuthConfig) error
func OAuthAuthorization(provider string, scopes []string, extra map[string]string) (*OAuthAuthResult, error)
func OAuthRedirect(w http.ResponseWriter, r *http.Request, provider string, scopes []string, extra map[string]string) error
func HandleOAuthCallback(ctx context.Context, w http.ResponseWriter, r *http.Request, provider string) (*OAuthUser, error)

// OAuthManager methods
func (m *OAuthManager) RegisterProvider(name string, def OAuthProviderDef) error
func (m *OAuthManager) Configure(cfg OAuthConfig) error
func (m *OAuthManager) SetStateSecret(secret []byte)
func (m *OAuthManager) SetHTTPClient(c *http.Client) // nil restores the default (10s timeout)
func (m *OAuthManager) Authorization(provider string, scopes []string, extra map[string]string) (*OAuthAuthResult, error)
func (m *OAuthManager) Redirect(w http.ResponseWriter, r *http.Request, provider string, scopes []string, extra map[string]string) error
func (m *OAuthManager) HandleCallback(ctx context.Context, w http.ResponseWriter, r *http.Request, provider string) (*OAuthUser, error)
```

- The state cookie key is, in order: `SetStateSecret(...)`, the `APP_KEY` environment variable, a hash of
  the provider's `ClientSecret`, or a random per-process key.
- `HandleCallback` fails on a provider `?error=` (for example the user pressed Cancel), a missing
  `code`/`state`, a missing, expired or forged state cookie, a state mismatch, a non-2xx token or
  profile response, or a profile without an ID.
- `IDTokenClaims` come straight from the token endpoint over TLS, but their signature is not checked.
  Don't base security decisions on them alone.

#### Linking OAuth logins to accounts

Provider user IDs are only unique **within** a provider: always store and look up the external
account by the provider-prefixed key `oauthUser.Key()` (e.g. `"github:123"`, `"google:1098…"`), never by
the bare `ID`. Only use the email to find or link an existing local account when
`oauthUser.EmailVerified` is true:

| Provider  | `Email` / `EmailVerified`                                                          |
|-----------|-------------------------------------------------------------------------------------|
| Google    | `email`, verified iff `email_verified` is true                                      |
| GitHub    | only the primary **and** verified address from `/user/emails` (otherwise empty)    |
| Discord   | `email`, verified iff `verified` is true                                            |
| Microsoft | `mail` / `userPrincipalName`, **never** verified (tenant-controlled); use `TenantID` + `OID` |
| Custom    | `email`, verified iff `email_verified` is true (or primary+verified from `EmailsURL`) |

See [Sign in with GitHub](#sign-in-with-github) for a complete example.

### Upgrade notes (feedback #3 security fixes)

- Bearer tokens issued before this release no longer verify (new domain-separated MAC + `typ`).
  Users must log in again / clients must fetch new tokens. OAuth state cookies in flight (10 min) are
  invalidated too.
- `Impersonate` (global) no longer applies to bearer-token requests.
- With a Provider, session users are re-loaded on every request (one `FindByID` per request).
- The session cookie now gets `Secure` automatically on HTTPS.
- New hashes use 600k PBKDF2 iterations; old hashes still verify. Re-hash on login:
  `if auth.NeedsRehash(u.PasswordHash) { h, _ := auth.HashPassword(pw); save(h) }`.
- `SecurityHeaders()` now adds a baseline CSP and (on HTTPS) HSTS; override via `SecurityOptions`.
- `CORS` with `"*"` + `AllowCredentials` no longer reflects the origin; list origins or use `AllowOriginFunc`.
- GitHub/Microsoft OAuth emails: GitHub returns an empty email unless primary+verified; check `EmailVerified`.
