package integration

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
	"github.com/lynjsx/lyn-go/src/cache"
	"github.com/lynjsx/lyn-go/src/db"
	"github.com/lynjsx/lyn-go/src/dev"
	"github.com/lynjsx/lyn-go/src/live"
	"github.com/lynjsx/lyn-go/src/queue"
)

// countedSQLite is SQLite that counts what is asked of it.
type countedSQLite struct{ real driver.Driver }

var opened, asked atomic.Int64

func (d countedSQLite) Open(dsn string) (driver.Conn, error) {
	opened.Add(1)
	conn, err := d.real.Open(dsn)
	return countedConn{conn}, err
}

type countedConn struct{ driver.Conn } // without the faster ways: every statement goes through Prepare

func (c countedConn) Prepare(query string) (driver.Stmt, error) {
	asked.Add(1)
	return c.Conn.Prepare(query)
}

func init() {
	plain, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		panic(err)
	}
	sql.Register("countedsqlite", countedSQLite{plain.Driver()})
	_ = plain.Close()
}

// countedSessions keeps sessions and counts the reads and writes.
type countedSessions struct {
	cache.Store
	reads, writes atomic.Int64
}

func (c *countedSessions) Get(ctx context.Context, key string) ([]byte, error) {
	c.reads.Add(1)
	return c.Store.Get(ctx, key)
}

func (c *countedSessions) Put(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	c.writes.Add(1)
	return c.Store.Put(ctx, key, value, ttl)
}

// A request in production asks the database and the sessions only for what its answer needs.
func TestARequestDoesNoWorkItDoesNotNeed(t *testing.T) {
	t.Setenv("LYN_ENV", "production")
	conn, err := db.Connect("countedsqlite", filepath.Join(t.TempDir(), "app.sqlite"), "work_"+t.Name())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.DB.Close() })

	sessions := &countedSessions{Store: cache.NewMemoryStore()}
	accounts := auth.NewManager(nil)
	accounts.Sessions.Backend = sessions
	perms := auth.NewPermissionManager(accounts)
	perms.SetDB(conn)
	if err := perms.EnsureTables(context.Background()); err != nil {
		t.Fatal(err)
	}
	role, err := perms.CreateRole(context.Background(), "Editor", "editor", "", []string{"notes.edit"})
	if err != nil {
		t.Fatal(err)
	}
	lyn.SetPermissionEvaluator(perms)
	t.Cleanup(func() { lyn.SetPermissionEvaluator(auth.DefaultPermissions) })
	queue.Default.UseDriver(queue.NewDatabaseDriver(conn))
	t.Cleanup(func() { queue.Default.UseDriver(queue.NewMemoryDriver()) })
	live.Default.UseDatabase(conn)
	t.Cleanup(func() { live.Default.UseDatabase(nil) })

	app := lyn.NewApp()
	app.Hot, app.Routes, app.Components, app.Server = false, lyn.NewRouteTable(), lyn.NewComponentRegistry(), lyn.NewServerRegistry()
	app.Enforcer = accounts
	app.Components.Register("Counter", "__pe.def('Counter',()=>1)", "")
	app.Components.Register("Edit", `__pe.def('Edit',()=>__pe.go.is_allowed("notes.edit"))`, "")
	page := func(pattern, component string) {
		app.Routes.RegisterPage(lyn.PageRoute{Pattern: pattern, Component: "Page" + pattern, Render: func(rc *lyn.RenderContext, _ map[string]string) lyn.Node {
			if component != "" {
				rc.BeginIsland(component)
			}
			return lyn.Element("p", nil, lyn.Text("hello"))
		}})
	}
	page("/plain", "")
	page("/counter", "Counter")
	page("/edit", "Edit")
	app.Routes.RegisterEndpoint(lyn.EndpointRoute{Method: "GET", Pattern: "/api/hello", Name: "Hello",
		Handle: func(context.Context, map[string]string, url.Values, []byte) (any, error) { return "hello", nil }})
	app.Server.Register("Add", lyn.ServerFuncMeta{
		Call: func(context.Context, []json.RawMessage, map[string]json.RawMessage) (any, error) { return 3, nil }})
	if _, err := dev.NewAdmin(t.TempDir(), app, dev.AdminOptions{Ability: "admin.access", Auth: accounts}); err != nil {
		t.Fatal(err)
	}

	signedIn := httptest.NewRecorder()
	accounts.Login(signedIn, httptest.NewRequest("GET", "/", nil), &auth.User{ID: "7", Role: role.Slug})
	cookie := signedIn.Result().Cookies()[0]

	ask := func(name, path string, visitor *http.Cookie) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", path, nil)
		if path == "/_lyn/rpc" {
			r = httptest.NewRequest("POST", path, strings.NewReader(`{"fn":"Add","args":[1,2]}`))
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("X-Lyn-Rpc", "1")
		}
		if visitor != nil {
			r.AddCookie(visitor)
		}
		w := httptest.NewRecorder()
		app.ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body)
		}
		return w
	}
	const list = `<meta name="lyn-permissions"`
	for _, visitor := range []*http.Cookie{nil, cookie, {Name: cookie.Name, Value: "made-up"}} {
		for name, path := range map[string]string{"plain page": "/plain", "interactive page": "/counter", "endpoint": "/api/hello", "server function": "/_lyn/rpc"} {
			ask(name, path, visitor)
			conn.DB.SetMaxIdleConns(0) // a later question has to open a connection
			opened.Store(0)
			asked.Store(0)
			sessions.reads.Store(0)
			sessions.writes.Store(0)
			w := ask(name, path, visitor)
			t.Logf("%-16s signed in %-5t connections %d, statements %d, session reads %d, writes %d", name, visitor == cookie, opened.Load(), asked.Load(), sessions.reads.Load(), sessions.writes.Load())
			if n := opened.Load() + asked.Load() + sessions.reads.Load() + sessions.writes.Load(); n != 0 {
				t.Errorf("%s did work that its answer doesn't need", name)
			}
			if strings.Contains(w.Body.String(), list) || w.Header().Get("Set-Cookie") != "" {
				t.Errorf("%s: %v %s", name, w.Header(), w.Body)
			}
		}
	}

	// Browser code that asks what the visitor may do gets the list
	if body := ask("edit", "/edit", nil).Body.String(); !strings.Contains(body, list+` content="[]">`) {
		t.Error(body)
	}
	asked.Store(0)
	sessions.reads.Store(0)
	if body := ask("edit", "/edit", cookie).Body.String(); !strings.Contains(body, list+` content="[&#34;notes.edit&#34;]">`) {
		t.Error(body)
	}
	t.Logf("a page that asks, signed in: statements %d, session reads %d", asked.Load(), sessions.reads.Load())
}
