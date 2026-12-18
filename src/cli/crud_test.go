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
)

func TestParseCrudFields(t *testing.T) {
	fields, err := ParseCrudFields("title, price:number:nullable ,status:enum(open|in progress),done:bool")
	if err != nil || len(fields) != 4 {
		t.Fatalf("%v %v", fields, err)
	}
	if f := fields[0]; f.Type != "string" || !f.Required {
		t.Errorf("a name alone is a required string: %+v", f)
	}
	if f := fields[1]; f.Type != "float" || f.Required {
		t.Errorf("%+v", f)
	}
	if f := fields[2]; f.Type != "enum" || len(f.Options) != 2 || f.Options[1] != "in progress" {
		t.Errorf("%+v", f)
	}
	for spec, want := range map[string]string{
		"Title:string":              "must be lowercase",
		"a`+evil()+`:string":        "must be lowercase",
		"a:string:nullable:x":       "too many parts",
		"a:strng":                   "unknown type",
		"a:string:optional":         "only nullable",
		"id:integer":                "set by Lyn",
		"created_at:datetime":       "set by Lyn",
		"a:enum":                    "needs its options",
		"a:enum()":                  "enum options are",
		"a:enum(x|\"}<script>)":     "enum options are",
		"a:string,a:text":           "listed twice",
		"due_on:date,title,due_on":  "listed twice",
		"a:enum(one`|two)":          "enum options are",
		"a:enum(one{lyn.Str(1)}|b)": "enum options are",
	} {
		if _, err := ParseCrudFields(spec); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %q", spec, err, want)
		}
	}
}

func TestTableName(t *testing.T) {
	for model, want := range map[string]string{
		"Task": "tasks", "BlogPost": "blog_posts", "Category": "categories", "Day": "days", "Box": "boxes", "Branch": "branches", "Address": "addresses",
	} {
		if got := tableName(model); got != want {
			t.Errorf("%s: %s, want %s", model, got, want)
		}
	}
}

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
	if _, err := ScaffoldCrud(dir, "Note", CrudOptions{Columns: []db.ColumnInfo{
		{Name: "id", Type: "bigint"}, {Name: "subject", Type: "varchar(80)", Required: true}, {Name: "ready", Type: "tinyint(1)"},
		{Name: "remind_at", Type: "TEXT"}, {Name: "deleted_at", Type: "datetime"},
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
	for _, page := range []string{"/blog-posts", "/flags", "/notes", "/readings"} {
		w := httptest.NewRecorder()
		app.ServeHTTP(w, httptest.NewRequest("GET", "http://example.test"+page, nil))
		fmt.Println(page, w.Code)
	}
	for _, pkg := range []string{"blogposts", "flags", "notes", "readings"} {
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
	title := CrudOptions{Fields: []CrudField{{Name: "title", Type: "string"}}}
	res, err := ScaffoldCrud(dir, "Task", title)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ScaffoldCrud(dir, "Task", title); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("an existing page was overwritten: %v", err)
	}
	os.Remove(res.Page)
	if _, err := ScaffoldCrud(dir, "Task", title); err == nil || !strings.Contains(err.Error(), "creates the table already") {
		t.Errorf("a second migration for the table: %v", err)
	}
	if _, err := os.Stat(res.Page); err == nil {
		t.Error("the refused run left a page behind")
	}

	// From a table: secrets and rights stay out, and are named
	res, err = ScaffoldCrud(dir, "User", CrudOptions{Columns: []db.ColumnInfo{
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
	res, err = ScaffoldCrud(dir, "Item", title)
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
		opt   CrudOptions
	}{
		"already":                  {"Thing", title},
		"CamelCase":                {"../Evil", title},
		"one word":                 {"Ok", CrudOptions{Fields: title.Fields, Ability: "a\n//lyn:route /x"}},
		"exclude each other":       {"Ok", CrudOptions{Fields: title.Fields, Ability: "a", Public: true}},
		"there is no table":        {"Ok", CrudOptions{}},
		"no whole-number id":       {"Ok", CrudOptions{Columns: []db.ColumnInfo{{Name: "id", Type: "uuid"}, {Name: "a", Type: "text"}}}},
		"has no columns to show":   {"Ok", CrudOptions{Columns: []db.ColumnInfo{{Name: "id", Type: "int"}}}},
		"reads the same as anothe": {"Ok", CrudOptions{Columns: []db.ColumnInfo{{Name: "id", Type: "int"}, {Name: "i_d", Type: "int"}}}},
	} {
		if _, err := ScaffoldCrud(dir, try.model, try.opt); err == nil || !strings.Contains(err.Error(), want) {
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
