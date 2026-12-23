package scaffold

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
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
		if got := TableName(model); got != want {
			t.Errorf("%s: %s, want %s", model, got, want)
		}
	}
}

func TestModelName(t *testing.T) {
	for table, want := range map[string]string{
		"tasks": "Task", "blog_posts": "BlogPost", "categories": "Category", "boxes": "Box", "branches": "Branch", "addresses": "Address", "wishes": "Wish",
		"statuses": "Status", "houses": "House", "causes": "Cause", "news": "New", "status": "Status", "analysis": "Analysis", "class": "Class", "ties": "Tie",
		"order-items": "OrderItem", "order items": "OrderItem", "Users": "User", "s": "S", "_": "", "": "",
		"élèves": "Élève", "日本語": "日本語",
	} {
		if got := ModelName(table); got != want {
			t.Errorf("%q = %q, want %q", table, got, want)
		}
	}
}

func crudProject(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "my shop")
	all := map[string]string{"go.mod": "module shop\n\ngo 1.24\n", "lyn.json": `{"sources":{"ui":""}}`, "ui/pages/index.lyng": "package pages\n\nimport \"github.com/lynjsx/lyn-go/lyn\"\n\nfunc Index() lyn.Node {\n\treturn (<p>home</p>)\n}\n"}
	for f, c := range files {
		all[f] = c
	}
	for f, c := range all {
		if c == "" {
			continue
		}
		p := filepath.Join(dir, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func filesIn(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(dir, p)
			out = append(out, filepath.ToSlash(rel))
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// A page made from an existing table edits its columns by their kinds, and leaves out what isn't for a form.
func TestCrudFromAnExistingTable(t *testing.T) {
	dir := crudProject(t, nil)
	res, err := Crud(dir, "Order", CrudOptions{Table: "shop_orders", Columns: []db.ColumnInfo{
		{Name: "id", Type: "INTEGER", PrimaryKey: true}, {Name: "title", Type: "varchar(255)", Required: true}, {Name: "email", Type: "TEXT"},
		{Name: "description", Type: "TEXT"}, {Name: "paid", Type: "tinyint(1)", Required: true}, {Name: "price", Type: "numeric(8,2)"}, {Name: "amount", Type: "bigint"},
		{Name: "due_on", Type: "TEXT"}, {Name: "seen_at", Type: "TEXT"}, {Name: "sent_on", Type: "date"}, {Name: "sold_at", Type: "timestamp without time zone"},
		{Name: "spot", Type: "point"}, {Name: "took", Type: "interval"}, {Name: "flag", Type: "BIT"},
		{Name: "password_hash", Type: "TEXT"}, {Name: "role", Type: "TEXT"}, {Name: "api_key", Type: "TEXT"}, {Name: "Odd Name", Type: "TEXT"}, {Name: `x"); evil(`, Type: "TEXT"},
		{Name: "created_at", Type: "TEXT"}, {Name: "updated_at", Type: "TEXT"}, {Name: "deleted_at", Type: "TEXT"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"password_hash", "role", "api_key", "Odd Name", `x"); evil(`}; !slices.Equal(res.LeftOut, want) {
		t.Errorf("left out %q, want %q", res.LeftOut, want)
	}
	if res.Route != "/shop-orders" || res.Component != "shop/ui/pages/shoporders.Index" || res.Migration != "" || res.Table != "shop_orders" {
		t.Errorf("%+v", res)
	}
	b, err := os.ReadFile(res.Page)
	if err != nil {
		t.Fatal(err)
	}
	page := string(b)
	for _, want := range []string{
		`var columns = []string{"id", "title", "email", "description", "paid", "price", "amount", "due_on", "seen_at", "sent_on", "sold_at", "spot", "took", "flag"}`,
		`type="email"`, `<textarea`, `type="checkbox"`, `type="date"`, `type="datetime-local"`, `.WhereNull("deleted_at")`, `"updated_at"`, `"created_at"`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page has no %s", want)
		}
	}
	if strings.Contains(page, "evil") || strings.Contains(page, "password") {
		t.Error("a column that was left out is in the page")
	}
}

// A page made from a table leaves out what holds secrets and what decides who may do what. Where the table needs a value
// for such a column, the page says so. --fields takes the columns it names.
func TestCrudLeavesOutSecretsAndRights(t *testing.T) {
	secret := []string{"password", "password_hash", "passwd", "user_pwd", "passphrase", "remember_token", "api_key", "access_key", "private_key", "client_secret",
		"totp_secret", "otp", "salt", "signature", "credentials", "session_id", "cvc", "card_number", "credit_card", "pin", "ssn", "two_factor_enabled", "recovery_codes",
		"role", "roles", "user_role", "is_admin", "is_staff", "is_superuser", "admin", "permissions", "user_permissions"}
	kept := []string{"title", "author", "pinned", "roll", "keyboard", "admin_note", "passenger", "controller"}
	columns := []db.ColumnInfo{{Name: "id", Type: "INTEGER"}, {Name: "created_at", Type: "TEXT"}}
	for _, name := range slices.Concat(secret, kept) {
		columns = append(columns, db.ColumnInfo{Name: name, Type: "TEXT", Required: name == "password_hash" || name == "role"})
	}
	dir := crudProject(t, nil)
	res, err := Crud(dir, "Member", CrudOptions{Columns: columns})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(res.LeftOut, secret) {
		t.Errorf("left out %v", res.LeftOut)
	}
	b, _ := os.ReadFile(res.Page)
	page := string(b)
	if want := "// The table refuses a new row without a value for password_hash, role, which"; !strings.Contains(page, want) {
		t.Errorf("no note about the columns a new row needs:\n%s", page)
	}
	code := strings.ReplaceAll(page, "password_hash, role,", "")
	for _, name := range secret {
		if strings.Contains(code, `"`+name+`"`) {
			t.Errorf("%s is in the page", name)
		}
	}
	for _, name := range kept {
		if !strings.Contains(code, `"`+name+`"`) {
			t.Errorf("%s isn't in the page", name)
		}
	}
	res, err = Crud(dir, "Member", CrudOptions{Columns: columns, Force: true, Fields: []CrudField{{Name: "role", Type: "string"}}})
	if err != nil || len(res.LeftOut) != 0 {
		t.Fatal(res, err)
	}
	if b, _ = os.ReadFile(res.Page); !strings.Contains(string(b), `[]string{"id", "role"}`) || strings.Contains(string(b), "refuses a new row") {
		t.Errorf("the columns that --fields names:\n%s", b)
	}
}

// Ids of text (UUIDs, names) are passed on as text. A new row gets a UUID, unless the database gives it an id.
func TestCrudWithTextIDs(t *testing.T) {
	made := "gen_random_uuid()"
	for name, c := range map[string]struct {
		id      db.ColumnInfo
		text    bool
		pageIDs bool
	}{
		"text": {db.ColumnInfo{Type: "TEXT"}, true, true}, "uuid": {db.ColumnInfo{Type: "uuid"}, true, true}, "char(36)": {db.ColumnInfo{Type: "char(36)"}, true, true},
		"uuid of the database": {db.ColumnInfo{Type: "uuid", Default: &made}, true, false}, "short, of the database": {db.ColumnInfo{Type: "varchar(12)", Default: &made}, true, false},
		"number": {db.ColumnInfo{Type: "bigint unsigned"}, false, false}, "number with a default": {db.ColumnInfo{Type: "integer", Default: &made}, false, false},
	} {
		dir := crudProject(t, nil)
		c.id.Name = "id"
		res, err := Crud(dir, "Task", CrudOptions{Columns: []db.ColumnInfo{c.id, {Name: "title", Type: "TEXT", Required: true}}})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		b, _ := os.ReadFile(res.Page)
		page := string(b)
		for _, want := range []string{"ID    string `json:\"id\"`", "id string) (bool, error)", `row.ID != ""`, `ID:    lyn.Str(r["id"])`, `lyn.State("")    // the row whose`} {
			if strings.Contains(page, want) != c.text {
				t.Errorf("%s: has %q = %v", name, want, !c.text)
			}
		}
		if strings.Contains(page, `"id"] = newID()`) != c.pageIDs || strings.Contains(page, "func newID") != c.pageIDs || strings.Contains(page, `"crypto/rand"`) != c.pageIDs {
			t.Errorf("%s: the page gives new rows ids = %v", name, !c.pageIDs)
		}
		if strings.Contains(page, "__") || strings.Contains(page, "%!") {
			t.Errorf("%s: a placeholder is left:\n%s", name, page)
		}
	}
	// A new table keeps whole numbers of the database's own
	res, err := Crud(crudProject(t, nil), "Task", CrudOptions{Fields: []CrudField{{Name: "title", Type: "string"}}})
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(res.Page); strings.Contains(string(b), "newID") || !strings.Contains(string(b), "id int64) (bool, error)") {
		t.Errorf("a new table:\n%s", b)
	}
}

func TestCrudColumnKinds(t *testing.T) {
	for _, c := range [][3]string{
		{"a", "BOOLEAN", "boolean"}, {"a", "tinyint(1)", "boolean"}, {"a", "tinyint(4)", "integer"}, {"a", "bit", "boolean"}, {"a", "INTEGER", "integer"},
		{"a", "interval", "string"}, {"a", "point", "string"}, {"a", "double precision", "float"}, {"a", "MONEY", "float"}, {"a", "REAL", "float"},
		{"a", "datetime2", "datetime"}, {"a", "timestamptz", "datetime"}, {"a", "DATE", "date"}, {"email", "TEXT", "email"}, {"seen_at", "TEXT", "datetime"},
		{"due_on", "text", "date"}, {"birth_date", "TEXT", "date"}, {"notes", "TEXT", "text"}, {"notes", "varchar(20)", "string"}, {"name", "TEXT", "string"}, {"a", "", "string"},
	} {
		if got := crudType(c[0], c[1]); got != c[2] {
			t.Errorf("%s %s = %s, want %s", c[0], c[1], got, c[2])
		}
	}
}

func TestCrudRefuses(t *testing.T) {
	id := db.ColumnInfo{Name: "id", Type: "INTEGER"}
	title := []CrudField{{Name: "title", Type: "string", Required: true}}
	for name, c := range map[string]struct {
		files map[string]string
		model string
		opt   CrudOptions
		want  string
	}{
		"model with markup":   {nil, `<script>`, CrudOptions{Fields: title}, "must be CamelCase"},
		"model with a path":   {nil, "../Task", CrudOptions{Fields: title}, "must be CamelCase"},
		"ability with quotes": {nil, "Task", CrudOptions{Fields: title, Ability: `a" b`}, "must be one word"},
		"ability and public":  {nil, "Task", CrudOptions{Fields: title, Ability: "edit", Public: true}, "exclude each other"},
		"table with a quote":  {nil, "Task", CrudOptions{Fields: title, Table: `x"; DROP TABLE y`}, "must be letters, digits and _"},
		"no such table":       {nil, "Task", CrudOptions{}, "there is no table tasks"},
		"no id":               {nil, "Task", CrudOptions{Columns: []db.ColumnInfo{{Name: "title", Type: "TEXT"}}}, "has no id column of whole numbers or text"},
		"a binary id":         {nil, "Task", CrudOptions{Columns: []db.ColumnInfo{{Name: "id", Type: "binary(16)"}, {Name: "title", Type: "TEXT"}}}, "has no id column of whole numbers or text"},
		"an id of points":     {nil, "Task", CrudOptions{Columns: []db.ColumnInfo{{Name: "id", Type: "point"}, {Name: "title", Type: "TEXT"}}}, "has no id column of whole numbers or text"},
		"a short text id":     {nil, "Task", CrudOptions{Columns: []db.ColumnInfo{{Name: "id", Type: "varchar(26)"}, {Name: "title", Type: "TEXT"}}}, "holds only 26 characters"},
		"only an id":          {nil, "Task", CrudOptions{Columns: []db.ColumnInfo{id}}, "has no columns to show"},
		"unknown column":      {nil, "Task", CrudOptions{Fields: title, Columns: []db.ColumnInfo{id, {Name: "name", Type: "TEXT"}}}, "has no column title"},
		"the same in Go":      {nil, "Task", CrudOptions{Columns: []db.ColumnInfo{id, {Name: "a_1", Type: "TEXT"}, {Name: "a1", Type: "TEXT"}}}, "reads the same"},
		"page is there":       {map[string]string{"ui/pages/tasks/index.lyng": "package tasks\n"}, "Task", CrudOptions{Fields: title}, "exists"},
		"path is taken": {map[string]string{"ui/pages/tasks.lyng": "package pages\n\nimport \"github.com/lynjsx/lyn-go/lyn\"\n\nfunc Tasks() lyn.Node {\n\treturn (<p>x</p>)\n}\n"},
			"Task", CrudOptions{Fields: title}, "has a page at /tasks already"},
		"migration is there":   {map[string]string{"database/migrations/20260101_000000_create_tasks.go": "package migrations\n"}, "Task", CrudOptions{Fields: title}, "creates the table already"},
		"pages outside":        {map[string]string{"lyn.json": `{"pages":"../out"}`}, "Task", CrudOptions{Fields: title}, "outside the project"},
		"migrations outside":   {map[string]string{"lyn.json": `{"migrations":"/etc"}`}, "Task", CrudOptions{Fields: title}, "outside the project"},
		"a file for a folder":  {map[string]string{"ui/pages/tasks": "a file"}, "Task", CrudOptions{Fields: title}, ""},
		"migrations is a file": {map[string]string{"database": "a file"}, "Task", CrudOptions{Fields: title}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			dir := crudProject(t, c.files)
			before := filesIn(t, dir)
			res, err := Crud(dir, c.model, c.opt)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("%+v, error %v, want %q", res, err, c.want)
			}
			if after := filesIn(t, dir); !slices.Equal(after, before) {
				t.Errorf("wrote %q", after)
			}
		})
	}
}

// The folders are lyn.json's, else beside the project's own source folder; a page can be named as a Go keyword, and
// with force it is replaced.
func TestCrudFolders(t *testing.T) {
	fields, err := ParseCrudFields("title:string,kind:enum(open|closed):nullable,done:boolean,due_on:date:nullable,seen_at:datetime")
	if err != nil {
		t.Fatal(err)
	}
	dir := crudProject(t, map[string]string{"lyn.json": `{"sources":{"app/web":""}}`, "ui/pages/index.lyng": ""})
	res, err := Crud(dir, "Kind", CrudOptions{Table: "type", Fields: fields, Ability: "manage:types"})
	if err != nil {
		t.Fatal(err)
	}
	if rel, _ := filepath.Rel(dir, res.Page); filepath.ToSlash(rel) != "app/web/pages/typepage/index.lyng" || res.Component != "shop/app/web/pages/typepage.Index" || res.Route != "/type" {
		t.Errorf("%+v", res)
	}
	page, _ := os.ReadFile(res.Page)
	if !strings.Contains(string(page), "//lyn:auth manage:types\n") || !strings.Contains(string(page), `_ "shop/database/migrations"`) {
		t.Errorf("page:\n%.800s", page)
	}
	mig, _ := os.ReadFile(res.Migration)
	for _, want := range []string{`t.String("title", 255)`, `t.Enum("kind", "open", "closed").SetNullable()`, `t.Boolean("done").SetDefault("'0'")`, `t.Date("due_on").SetNullable()`, `t.Timestamp("seen_at")`} {
		if !strings.Contains(string(mig), want) {
			t.Errorf("the migration has no %s:\n%s", want, mig)
		}
	}

	// Through a link to the project (/tmp is one on macOS), and again with force
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Skip("no symlinks here:", err)
	}
	old := db.MigrationsDir
	defer func() { db.MigrationsDir = old }()
	db.MigrationsDir = filepath.Join(dir, "database", "migrations") // as db.UseProject sets it: the real path
	if err := os.WriteFile(filepath.Join(dir, "ui.txt"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	res, err = Crud(link, "Note", CrudOptions{Fields: fields, Public: true})
	if err != nil || !strings.HasSuffix(filepath.ToSlash(res.Migration), "_create_notes.go") {
		t.Fatalf("through a link: %+v %v", res, err)
	}
	columns := []db.ColumnInfo{{Name: "id", Type: "INTEGER"}, {Name: "title", Type: "TEXT", Required: true}}
	if _, err := Crud(link, "Note", CrudOptions{Columns: columns}); !errors.Is(err, ErrFileExists) {
		t.Errorf("over an existing page: %v", err)
	}
	if res, err = Crud(link, "Note", CrudOptions{Columns: columns, Force: true}); err != nil {
		t.Fatal(err)
	}
	if page, _ := os.ReadFile(res.Page); !strings.Contains(string(page), `var columns = []string{"id", "title"}`) {
		t.Error("force didn't replace the page")
	}
}

// With force the page takes the place of a link; what the link points to isn't written.
func TestCrudForceReplacesALink(t *testing.T) {
	precious := filepath.Join(t.TempDir(), "precious.lyng")
	if err := os.WriteFile(precious, []byte("package tasks // precious\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := crudProject(t, map[string]string{"ui/pages/tasks/keep.txt": "x"})
	page := filepath.Join(dir, "ui", "pages", "tasks", "index.lyng")
	if err := os.Symlink(precious, page); err != nil {
		t.Skip("no symlinks here:", err)
	}
	if _, err := Crud(dir, "Task", CrudOptions{Fields: []CrudField{{Name: "title", Type: "string"}}, Force: true}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(precious); string(b) != "package tasks // precious\n" {
		t.Errorf("wrote through the link: %.60s", b)
	}
	if fi, err := os.Lstat(page); err != nil || !fi.Mode().IsRegular() {
		t.Errorf("the page is %v %v", fi, err)
	}
}

func TestConfinedPath(t *testing.T) {
	root := t.TempDir()
	for _, rel := range [][]string{{".."}, {"..", "x"}, {"a", "..", "..", "b"}, {"../x"}} {
		if p, err := ConfinedPath(root, rel...); err == nil {
			t.Errorf("%q = %s", rel, p)
		}
	}
	if p, err := ConfinedPath(root, "a", "..b"); err != nil || p != filepath.Join(root, "a", "..b") {
		t.Errorf("a name with dots: %s %v", p, err)
	}
}

// A column with a default isn't a required field: a new row without a value for it gets the table's own one.
func TestCrudKeepsTheTablesDefaults(t *testing.T) {
	dir := crudProject(t, nil)
	is := func(text string) *string { return &text }
	res, err := Crud(dir, "Parcel", CrudOptions{Columns: []db.ColumnInfo{{Name: "id", Type: "INTEGER", PrimaryKey: true}, {Name: "title", Type: "TEXT", Required: true},
		{Name: "state", Type: "TEXT", Default: is("'new'")}, {Name: "size", Type: "INTEGER", Default: is("1")}, {Name: "active", Type: "boolean", Default: is("1")},
		{Name: "note", Type: "TEXT", Nullable: true, Default: is("'-'")}}})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(res.Page)
	if page := string(b); !strings.Contains(page, `[]string{"state", "size"} {`) || strings.Contains(page, `"state" validate:"required`) || strings.Count(page, `validate:"required`) != 1 {
		t.Errorf("the page:\n%s", page)
	}
}
