package lyntest_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
	"github.com/lynjsx/lyn-go/src/db"
	"github.com/lynjsx/lyn-go/src/live"
	"github.com/lynjsx/lyn-go/src/lyntest"
	"github.com/lynjsx/lyn-go/src/mail"
	"github.com/lynjsx/lyn-go/src/notify"
	"github.com/lynjsx/lyn-go/src/validate"
)

type mockFatal struct{}

type mockTB struct {
	testing.TB
	failed   bool
	message  string
	cleanups []func()
}

func (m *mockTB) Helper() {}
func (m *mockTB) Fatalf(format string, args ...any) {
	m.failed = true
	m.message = fmt.Sprintf(format, args...)
	panic(mockFatal{})
}
func (m *mockTB) Cleanup(fn func()) {
	m.cleanups = append(m.cleanups, fn)
}
func (m *mockTB) runCleanups() {
	for i := len(m.cleanups) - 1; i >= 0; i-- {
		m.cleanups[i]()
	}
}

func expectFatal(t *testing.T, name string, fn func(tb *mockTB)) {
	t.Helper()
	tb := &mockTB{}
	func() {
		defer func() {
			r := recover()
			if r == nil {
				t.Fatalf("%s: expected Fatalf, but did not fail", name)
			}
			if _, ok := r.(mockFatal); !ok {
				panic(r)
			}
		}()
		fn(tb)
	}()
	if !tb.failed {
		t.Fatalf("%s: expected tb.failed=true", name)
	}
}

func TestFeatureTestingClientActingAsAndFakes(t *testing.T) {
	fakes := lyntest.FakeAll(t)

	app := lyn.NewApp()
	app.Routes = lyn.NewRouteTable()
	app.Server = lyn.NewServerRegistry()
	app.Enforcer = auth.Default
	app.Server.Enforcer = auth.Default

	type CreatePostReq struct {
		Title string `json:"title" validate:"required,min=3"`
		Email string `json:"email" validate:"required,email"`
	}

	app.Server.Register("posts.Create", lyn.ServerFuncMeta{
		Auth: &lyn.AuthMeta{Required: true, Ability: "editor"},
		Call: func(ctx context.Context, pos []json.RawMessage, named map[string]json.RawMessage) (any, error) {
			var req CreatePostReq
			if err := lyn.DecodeArg(pos, named, 0, "req", &req); err != nil {
				return nil, err
			}
			if err := validate.Struct(&req); err != nil {
				return nil, err
			}
			_ = notify.Send(ctx, notify.Recipient{Email: req.Email}, notify.Notification{
				Title:    "Post created: " + req.Title,
				Body:     "Published!",
				Channels: []string{"mail"},
			})
			return req.Title, nil
		},
	})

	client := lyntest.New(t, app)

	// Unauthenticated RPC -> 401
	client.RPC("posts.Create", []any{map[string]any{"title": "Hi", "email": "bad"}}).
		AssertStatus(http.StatusUnauthorized)

	// Authenticated with invalid struct fields -> 422 validation errors
	editor := &auth.User{ID: "u1", Email: "ada@lyn.dev", Role: "editor"}
	client.ActingAs(editor)
	client.RPC("posts.Create", []any{map[string]any{"title": "Hi", "email": "not-an-email"}}).
		AssertValidationError("title").
		AssertValidationError("email")

	// Valid request -> 200 + notification email captured in fake mailer
	client.RPC("posts.Create", []any{map[string]any{"title": "Hello Lyn-Go", "email": "ada@lyn.dev"}}).
		AssertRPCResult("Hello Lyn-Go")

	if len(fakes.Mail.Sent()) != 1 || fakes.Mail.Sent()[0].Subject != "Post created: Hello Lyn-Go" {
		t.Fatalf("expected 1 captured notification email in fake mailer, got %+v", fakes.Mail.Sent())
	}
	_ = mail.Default()
}

func TestHTTPMethodsHeadersAndAllAssertions(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/echo", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("X-Method", r.Method)
		w.Header().Set("X-Custom", r.Header.Get("X-Custom"))
		w.Header().Set("X-Auth-Present", fmt.Sprint(strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ")))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(fmt.Sprintf(`{"method":%q,"body":%q}`, r.Method, string(body))))
	})
	mux.HandleFunc("/html", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("<h1>Welcome Home</h1>"))
	})
	mux.HandleFunc("/not-found", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte("missing"))
	})
	mux.HandleFunc("/forbidden", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte("denied"))
	})
	mux.HandleFunc("/redirect", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/dashboard", http.StatusFound)
	})
	mux.HandleFunc("/bad422", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = w.Write([]byte("not-json"))
	})
	mux.HandleFunc("/err422", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = w.Write([]byte(`{"data":{"errors":{"email":["invalid"]}}}`))
	})

	customMgr := auth.NewManager(nil)
	c := lyntest.New(t, mux).
		WithAuthManager(customMgr).
		WithHeader("X-Custom", "val1").
		ActingAs(&auth.User{ID: "42", Email: "u@example.com", Role: "admin"})

	// Get, PostJSON, PutJSON, Delete + passing assertions
	c.Get("/echo").
		AssertOK().
		AssertHeader("X-Method", http.MethodGet).
		AssertHeader("X-Custom", "val1").
		AssertHeader("X-Auth-Present", "true").
		AssertJSON("method", http.MethodGet)

	c.PostJSON("/echo", map[string]any{"k": "v"}).
		AssertOK().
		AssertHeader("X-Method", http.MethodPost).
		AssertSee(`\"k\":\"v\"`)

	c.PutJSON("/echo", map[string]any{"u": 1}).
		AssertOK().
		AssertHeader("X-Method", http.MethodPut).
		AssertSee(`\"u\":1`)

	c.Delete("/echo").
		AssertOK().
		AssertHeader("X-Method", http.MethodDelete)

	c.Get("/html").
		AssertOK().
		AssertSee("Welcome Home").
		AssertDontSee("Secret")

	c.Get("/not-found").AssertNotFound()
	c.Get("/forbidden").AssertForbidden()
	c.Get("/redirect").AssertRedirect("/dashboard").AssertRedirect("")

	// Failing branches via mockTB
	expectFatal(t, "PostJSON marshal", func(tb *mockTB) {
		lyntest.New(tb, mux).PostJSON("/echo", make(chan int))
	})
	expectFatal(t, "PutJSON marshal", func(tb *mockTB) {
		lyntest.New(tb, mux).PutJSON("/echo", make(chan int))
	})
	expectFatal(t, "RPC marshal", func(tb *mockTB) {
		lyntest.New(tb, mux).RPC("fn", make(chan int))
	})
	expectFatal(t, "AssertStatus fail", func(tb *mockTB) {
		lyntest.New(tb, mux).Get("/html").AssertStatus(http.StatusTeapot)
	})
	expectFatal(t, "AssertRedirect non-3xx", func(tb *mockTB) {
		lyntest.New(tb, mux).Get("/html").AssertRedirect("/dashboard")
	})
	expectFatal(t, "AssertRedirect wrong location", func(tb *mockTB) {
		lyntest.New(tb, mux).Get("/redirect").AssertRedirect("/other")
	})
	expectFatal(t, "AssertSee fail", func(tb *mockTB) {
		lyntest.New(tb, mux).Get("/html").AssertSee("MissingText")
	})
	expectFatal(t, "AssertDontSee fail", func(tb *mockTB) {
		lyntest.New(tb, mux).Get("/html").AssertDontSee("Welcome")
	})
	expectFatal(t, "AssertHeader fail", func(tb *mockTB) {
		lyntest.New(tb, mux).Get("/echo").AssertHeader("X-Method", "POST")
	})
	expectFatal(t, "AssertJSON bad json", func(tb *mockTB) {
		lyntest.New(tb, mux).Get("/html").AssertJSON("k", "v")
	})
	expectFatal(t, "AssertJSON mismatch", func(tb *mockTB) {
		lyntest.New(tb, mux).Get("/echo").AssertJSON("method", "WRONG")
	})
	expectFatal(t, "AssertValidationError bad json", func(tb *mockTB) {
		lyntest.New(tb, mux).Get("/bad422").AssertValidationError("email")
	})
	expectFatal(t, "AssertValidationError missing field", func(tb *mockTB) {
		lyntest.New(tb, mux).Get("/err422").AssertValidationError("password")
	})
}

// Minimal pure-stdlib stub SQL driver for testing RefreshDatabase without external DB drivers.
var (
	stubDriverOnce sync.Once
	stubDriverName = "lyntest_stub_sql"
)

type stubDriver struct{}

func (stubDriver) Open(string) (driver.Conn, error) { return &stubConn{}, nil }

type stubConn struct{}

func (*stubConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("not used") }
func (*stubConn) Close() error                        { return nil }
func (*stubConn) Begin() (driver.Tx, error)           { return &stubTx{}, nil }
func (*stubConn) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) {
	return &stubTx{}, nil
}
func (*stubConn) ExecContext(context.Context, string, []driver.NamedValue) (driver.Result, error) {
	return driver.RowsAffected(1), nil
}
func (*stubConn) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	return &emptyRows{}, nil
}

type stubTx struct{}

func (*stubTx) Commit() error   { return nil }
func (*stubTx) Rollback() error { return nil }

type emptyRows struct{}

func (*emptyRows) Columns() []string         { return []string{"name", "batch"} }
func (*emptyRows) Close() error              { return nil }
func (*emptyRows) Next([]driver.Value) error { return io.EOF }

func TestRefreshDatabase(t *testing.T) {
	stubDriverOnce.Do(func() {
		sql.Register(stubDriverName, stubDriver{})
	})

	sqlDB, err := sql.Open(stubDriverName, "")
	if err != nil {
		t.Fatalf("sql.Open failed: %v", err)
	}
	defer sqlDB.Close()

	conn := &db.Connection{DB: sqlDB, Dialect: db.DialectSQLite, Name: "lyntest"}

	// Success case: runs migration and registers cleanup that executes Rollback
	var upRan bool
	migOK := db.NewMigrator(conn, "", db.Migration{
		Name: "001_init",
		Up: func(ctx context.Context, c *db.Connection) error {
			upRan = true
			return nil
		},
		Down: func(ctx context.Context, c *db.Connection) error {
			return nil
		},
	})
	tb := &mockTB{}
	lyntest.RefreshDatabase(tb, migOK)
	if !upRan {
		t.Fatal("expected migration Up to run")
	}
	if len(tb.cleanups) != 1 {
		t.Fatalf("expected 1 cleanup registered, got %d", len(tb.cleanups))
	}
	tb.runCleanups()

	// Failure case: migration error triggers t.Fatalf
	migFail := db.NewMigrator(conn, "", db.Migration{
		Name: "002_fail",
		Up: func(ctx context.Context, c *db.Connection) error {
			return errors.New("boom")
		},
	})
	expectFatal(t, "RefreshDatabase migrate error", func(tb *mockTB) {
		lyntest.RefreshDatabase(tb, migFail)
	})
}

func TestPostMultipartLiveCookiesAndNewAssertions(t *testing.T) {
	app := lyn.NewApp()
	app.Routes = lyn.NewRouteTable()
	app.Server = lyn.NewServerRegistry()
	app.Enforcer = auth.Default
	app.Server.Enforcer = auth.Default

	liveMgr := live.NewManager()
	liveMgr.Channel("shifts", func(r *http.Request, _ map[string]string) bool {
		return true
	})
	liveMgr.Channel("private", func(r *http.Request, _ map[string]string) bool {
		return auth.Default.User(r) != nil
	})
	app.Live = liveMgr

	app.Routes.RegisterEndpoint(lyn.EndpointRoute{
		Name:    "POST /api/upload",
		Method:  http.MethodPost,
		Pattern: "/api/upload",
		Handle: func(ctx context.Context, _ map[string]string, _ url.Values, _ []byte) (any, error) {
			req := lyn.Request(ctx)
			avatar, ok := lyn.UploadedFileFromContext(ctx, "avatar")
			if !ok {
				return nil, lyn.NewRpcError("missing avatar", http.StatusBadRequest)
			}
			extra, hasExtra := lyn.UploadedFileFromContext(ctx, "extra")
			extraName := ""
			extraMIME := ""
			if hasExtra {
				extraName = extra.Name
				extraMIME = extra.MIME
			}
			sessCookie := lyn.Cookie(ctx, "session_id")
			userEmail := ""
			if u := auth.Default.User(req); u != nil {
				userEmail = u.Email
			}
			return map[string]any{
				"filename":   avatar.Name,
				"mime":       avatar.MIME,
				"size":       avatar.Size,
				"caption":    req.FormValue("caption"),
				"tag":        req.FormValue("tag"),
				"cookie":     sessCookie,
				"user":       userEmail,
				"extraName":  extraName,
				"extraMIME":  extraMIME,
				"customHead": req.Header.Get("X-Client"),
			}, nil
		},
	})

	app.Server.Register("roster.Publish", lyn.ServerFuncMeta{
		Call: func(ctx context.Context, pos []json.RawMessage, named map[string]json.RawMessage) (any, error) {
			var week string
			if err := lyn.DecodeArg(pos, named, 0, "week", &week); err != nil {
				return nil, err
			}
			return map[string]any{"published": week}, nil
		},
	})

	c := lyntest.New(t, app).
		WithHeader("X-Client", "lyn-e2e").
		WithCookie(&http.Cookie{Name: "session_id", Value: "sess-99"}).
		WithCookie(nil).
		ActingAs(&auth.User{ID: "u1", Email: "elena@shiftgrid.dev", Role: "manager"})

	// PostMultipart with real PNG bytes + default empty name/MIME file + nil file skipped + multiple fields
	pngBytes := []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A}
	c.PostMultipart("/api/upload", map[string]*lyn.UploadedFile{
		"avatar": lyn.FakeUploadedFile("avatar.png", pngBytes, "image/png"),
		"extra":  {Data: []byte("plain")},
		"nil":    nil,
		// A file without content (Open fails) is sent as an empty part.
		"nocontent": {Name: "none.txt"},
	}, map[string]string{
		"caption": "Profile Photo",
		"tag":     "team",
	}).
		AssertOK().
		AssertHeaderContains("Content-Type", "application/json").
		AssertJSON("filename", "avatar.png").
		AssertJSON("mime", "image/png").
		AssertJSON("caption", "Profile Photo").
		AssertJSON("tag", "team").
		AssertJSON("cookie", "sess-99").
		AssertJSON("user", "elena@shiftgrid.dev").
		AssertJSON("extraName", "upload.bin").
		AssertJSON("customHead", "lyn-e2e")

	// AssertRPCOk passing
	c.RPC("roster.Publish", []any{"2026-12-14"}).
		AssertRPCOk().
		AssertSee("2026-12-14")

	// Live() JSON cursor poll & SSE stream mode (must NOT hang!)
	if _, err := liveMgr.Publish(context.Background(), "shifts", map[string]any{"shift": "ER-1"}); err != nil {
		t.Fatalf("live.Publish failed: %v", err)
	}
	c.Live([]string{"shifts"}, 0, false).
		AssertOK().
		AssertHeaderContains("Content-Type", "application/json").
		AssertSee("ER-1")

	c.Live([]string{"shifts", "private"}, 0, true).
		AssertOK().
		AssertHeaderContains("Content-Type", "text/event-stream").
		AssertSee("retry: 1500").
		AssertSee("ER-1")

	// Guest() clears Bearer token -> private live channel returns 403
	c.Guest().
		Live([]string{"private"}, 0, false).
		AssertForbidden()

	// Failing branches for new assertions
	expectFatal(t, "AssertHeaderContains fail", func(tb *mockTB) {
		lyntest.New(tb, app).Live([]string{"shifts"}, 0, false).
			AssertHeaderContains("Content-Type", "text/event-stream")
	})
	expectFatal(t, "AssertRPCOk fail on error response", func(tb *mockTB) {
		lyntest.New(tb, app).RPC("roster.Publish", []any{}).AssertRPCOk()
	})
}
