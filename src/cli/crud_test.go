package cli

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/src/db"
	"github.com/lynjsx/lyn-go/src/scaffold"
)

// Pages for every kind of column build, and refuse a visitor who isn't signed in: the page and each of its functions.
func TestMakeCrudPagesBuildAndAskForSignIn(t *testing.T) {
	dir := t.TempDir()
	if err := ScaffoldApp(dir, "minimal"); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	crud := func(args ...string) {
		t.Helper()
		if code := Run(append([]string{"make:crud"}, args...), &out, &errOut); code != 0 {
			t.Fatalf("make:crud %v: %s", args, errOut.String())
		}
	}
	crud("BlogPost", dir, "--fields=title:string,body:text:nullable,price:float:nullable,qty:integer,email:email:nullable,due_on:date:nullable,starts_at:datetime,status:enum(open|in progress),mood:enum(a|b):nullable,done:boolean")
	crud("Flag", dir, "--fields=on:boolean", "--ability=manage-flags")
	crud("Reading", dir, "--fields=degrees:float", "--public")
	if _, err := scaffold.Crud(dir, "Note", scaffold.CrudOptions{Columns: []db.ColumnInfo{
		{Name: "id", Type: "bigint"}, {Name: "subject", Type: "varchar(80)", Required: true}, {Name: "ready", Type: "tinyint(1)"},
		{Name: "remind_at", Type: "TEXT"}, {Name: "deleted_at", Type: "datetime"},
	}}); err != nil {
		t.Fatal(err)
	}
	if _, err := scaffold.Crud(dir, "Coupon", scaffold.CrudOptions{Columns: []db.ColumnInfo{ // ids of text
		{Name: "id", Type: "uuid"}, {Name: "code", Type: "varchar(80)", Required: true}, {Name: "created_at", Type: "datetime"},
	}}); err != nil {
		t.Fatal(err)
	}

	module := sanitizeModName(filepath.Base(dir))
	main := `package main

import (
	"fmt"
	"net/http/httptest"
	"strings"

	"github.com/lynjsx/lyn-go/lyn"
)

func main() {
	app := lyn.FromConfig("lyn.json")
	for _, page := range []string{"/blog-posts", "/coupons", "/flags", "/notes", "/readings"} {
		w := httptest.NewRecorder()
		app.ServeHTTP(w, httptest.NewRequest("GET", "http://example.test"+page, nil))
		fmt.Println(page, w.Code)
	}
	for _, pkg := range []string{"blogposts", "coupons", "flags", "notes", "readings"} {
		for _, fn := range []string{"List", "Save", "Delete"} {
			r := httptest.NewRequest("POST", "http://example.test/_lyn/rpc", strings.NewReader(` + "`" + `{"fn":"` + module + `/ui/pages/` + "`+pkg+`.`+fn+`" + `","args":[]}` + "`" + `))
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("X-Lyn-Rpc", "1")
			r.Header.Set("Sec-Fetch-Site", "same-origin")
			w := httptest.NewRecorder()
			app.ServeHTTP(w, r)
			fmt.Println(pkg+"."+fn, w.Code)
		}
	}
}
`
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(main), 0o644); err != nil {
		t.Fatal(err)
	}
	work, bin, _ := buildForConsole(context.Background(), dir, &errOut)
	if bin == "" {
		t.Fatalf("the pages don't build: %s", errOut.String())
	}
	defer os.RemoveAll(work)
	c := exec.Command(bin)
	c.Dir = dir
	b, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, b)
	}
	got := string(b)
	for _, want := range []string{
		"/blog-posts 401", "blogposts.List 401", "blogposts.Save 401", "blogposts.Delete 401",
		"/coupons 401", "coupons.List 401", "coupons.Save 401", "coupons.Delete 401",
		"/flags 401", "flags.List 401", "flags.Save 401", "flags.Delete 401",
		"/notes 401", "notes.List 401", "notes.Save 401", "notes.Delete 401",
		"/readings 200",
	} {
		if !strings.Contains(got, want+"\n") {
			t.Errorf("want %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "readings.List 401") {
		t.Errorf("--public still asks for sign-in:\n%s", got)
	}
}

func TestMakeCrudSafety(t *testing.T) {
	dir := t.TempDir()
	if err := ScaffoldApp(dir, "minimal"); err != nil {
		t.Fatal(err)
	}
	title := scaffold.CrudOptions{Fields: []scaffold.CrudField{{Name: "title", Type: "string"}}}
	res, err := scaffold.Crud(dir, "Task", title)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := scaffold.Crud(dir, "Task", title); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("an existing page was overwritten: %v", err)
	}
	os.Remove(res.Page)
	if _, err := scaffold.Crud(dir, "Task", title); err == nil || !strings.Contains(err.Error(), "creates the table already") {
		t.Errorf("a second migration for the table: %v", err)
	}
	if _, err := os.Stat(res.Page); err == nil {
		t.Error("the refused run left a page behind")
	}

	// From a table: secrets and rights stay out, and are named
	res, err = scaffold.Crud(dir, "User", scaffold.CrudOptions{Columns: []db.ColumnInfo{
		{Name: "id", Type: "INTEGER"}, {Name: "name", Type: "TEXT"}, {Name: "password_hash", Type: "TEXT"}, {Name: "api_key", Type: "TEXT"},
		{Name: "role", Type: "TEXT"}, {Name: "is_admin", Type: "INTEGER"}, {Name: "x`y", Type: "TEXT"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(res.LeftOut, " "); got != "password_hash api_key role is_admin x`y" {
		t.Errorf("left out: %s", got)
	}
	page, _ := os.ReadFile(res.Page)
	for _, word := range []string{"password", "api_key", "role\"", "is_admin"} {
		if strings.Contains(string(page), word) {
			t.Errorf("%s is in the page", word)
		}
	}
	// With a login page, guests are sent there
	if err := os.WriteFile(filepath.Join(dir, "ui", "pages", "login.lyng"), []byte("package pages\n\nimport \"github.com/lynjsx/lyn-go/lyn\"\n\nfunc Login() lyn.Node { return <p>Sign in</p> }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err = scaffold.Crud(dir, "Item", title)
	if err != nil {
		t.Fatal(err)
	}
	if page, _ := os.ReadFile(res.Page); !strings.Contains(string(page), "//lyn:route /items\n//lyn:auth redirect=/login\n") {
		t.Error("the page doesn't send guests to /login")
	}
	// A route that is taken
	if err := os.WriteFile(filepath.Join(dir, "ui", "pages", "things.lyng"), []byte("package pages\n\nimport \"github.com/lynjsx/lyn-go/lyn\"\n\nfunc Things() lyn.Node { return <p>Things</p> }\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	for want, try := range map[string]struct {
		model string
		opt   scaffold.CrudOptions
	}{
		"already":                  {"Thing", title},
		"CamelCase":                {"../Evil", title},
		"one word":                 {"Ok", scaffold.CrudOptions{Fields: title.Fields, Ability: "a\n//lyn:route /x"}},
		"exclude each other":       {"Ok", scaffold.CrudOptions{Fields: title.Fields, Ability: "a", Public: true}},
		"there is no table":        {"Ok", scaffold.CrudOptions{}},
		"no id column of whole":    {"Ok", scaffold.CrudOptions{Columns: []db.ColumnInfo{{Name: "id", Type: "blob"}, {Name: "a", Type: "text"}}}},
		"has no columns to show":   {"Ok", scaffold.CrudOptions{Columns: []db.ColumnInfo{{Name: "id", Type: "int"}}}},
		"reads the same as anothe": {"Ok", scaffold.CrudOptions{Columns: []db.ColumnInfo{{Name: "id", Type: "int"}, {Name: "i_d", Type: "int"}}}},
	} {
		if _, err := scaffold.Crud(dir, try.model, try.opt); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want %q, got %v", want, err)
		}
	}
	var out, errOut bytes.Buffer
	for _, args := range [][]string{{}, {"Task", "--publik"}, {"task"}, {"Task", dir, "--fields="}, {"A", "b", "c"}} {
		if code := Run(append([]string{"make:crud"}, args...), &out, &errOut); code != 1 {
			t.Errorf("%v: code %d", args, code)
		}
	}
}

// Without --fields the page is made for the table the app's own database has, read by the app itself.
func TestMakeCrudFromTheAppsOwnTable(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "my shop")
	if err := ScaffoldApp(dir, "minimal"); err != nil {
		t.Fatal(err)
	}
	// (a driver as small as can be: it knows one table)
	main := `package main

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/db"
)

type tiny struct{}

func (tiny) Open(string) (driver.Conn, error)       { return tiny{}, nil }
func (tiny) Prepare(string) (driver.Stmt, error)    { return nil, errors.New("not here") }
func (tiny) Close() error                           { return nil }
func (tiny) Begin() (driver.Tx, error)              { return nil, errors.New("not here") }
func (tiny) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	if strings.Contains(q, "locked_things") {
		return nil, errors.New("database is locked")
	}
	if !strings.Contains(q, "blog_posts") {
		return &rows{}, nil
	}
	return &rows{list: [][]driver.Value{
		{int64(0), "id", "INTEGER", int64(0), nil, int64(1)},
		{int64(1), "title", "TEXT", int64(1), nil, int64(0)},
		{int64(2), "api_token", "TEXT", int64(0), nil, int64(0)},
		{int64(3), "starts_at", "datetime", int64(0), nil, int64(0)},
	}}, nil
}

type rows struct{ list [][]driver.Value }

func (r *rows) Columns() []string { return []string{"cid", "name", "type", "notnull", "dflt_value", "pk"} }
func (r *rows) Close() error      { return nil }
func (r *rows) Next(out []driver.Value) error {
	if len(r.list) == 0 {
		return io.EOF
	}
	copy(out, r.list[0])
	r.list = r.list[1:]
	return nil
}

func main() {
	sql.Register("tinysqlite", tiny{})
	if _, err := db.Connect("tinysqlite", "x", "default"); err != nil {
		panic(err)
	}
	lyn.FromConfig("lyn.json").MustRun()
}
`
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(main), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	run := func(args ...string) int {
		out.Reset()
		errOut.Reset()
		return Run(append([]string{"make:crud"}, args...), &out, &errOut)
	}
	if code := run("BlogPost", dir); code != 0 {
		t.Fatalf("%d %s", code, errOut.String())
	}
	for _, want := range []string{"Created page: ", "Left out: api_token (", "Then open http://127.0.0.1:8080/blog-posts\n", "Visitors have to be signed in, and this app has no page /login"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in %s", want, out.String())
		}
	}
	page, err := os.ReadFile(filepath.Join(dir, "ui", "pages", "blogposts", "index.lyng"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(page), "Title") || !strings.Contains(string(page), "StartsAt") || strings.Contains(string(page), "api_token") {
		t.Errorf("page:\n%s", page)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "database", "migrations", "*.go")); len(left) != 0 {
		t.Errorf("a migration for a table that exists: %v", left)
	}

	// A second run refuses without --force
	if code := run("BlogPost", dir); code != 1 || !strings.Contains(errOut.String(), "already exists") {
		t.Errorf("again: %d %s", code, errOut.String())
	}
	if code := run("BlogPost", dir, "--force"); code != 0 {
		t.Errorf("--force: %d %s", code, errOut.String())
	}
	if code := run("NoSuchTable", dir); code != 1 || !strings.Contains(errOut.String(), "no_such_tables") {
		t.Errorf("a table that isn't there: %d %s", code, errOut.String())
	}
	if code := run("LockedThing", dir); code != 1 || !strings.Contains(errOut.String(), "database is locked") {
		t.Errorf("a database that fails: %d %s", code, errOut.String())
	}
	if code := run("Thing", t.TempDir()); code != 1 || !strings.Contains(errOut.String(), "There is no lyn.json in ") {
		t.Errorf("outside an app: %d %s", code, errOut.String())
	}
}
