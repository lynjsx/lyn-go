package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"go/format"
	"go/token"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/lynjsx/lyn-go/src/compiler"
	"github.com/lynjsx/lyn-go/src/db"
)

// `lyn make:crud Task` writes a page that lists, searches, sorts, pages, creates, edits and deletes the rows of a
// table, behind sign-in. Every name that goes into the code is checked to be a plain identifier and every label and
// option is written as a Go string literal, so neither a table nor a --fields list can put code in the page.

// CrudField is one column of the generated page.
type CrudField struct {
	Name     string
	Type     string // one of crudTypes
	Required bool
	Options  []string // enum
}

var (
	crudTypes   = []string{"string", "text", "integer", "float", "boolean", "email", "date", "datetime", "enum"}
	crudAliases = map[string]string{"int": "integer", "bool": "boolean", "number": "float", "decimal": "float"}

	reCrudModel  = regexp.MustCompile(`^[A-Z][A-Za-z0-9]*$`)
	reCrudName   = regexp.MustCompile(`^[a-z][a-z0-9]*(_[a-z0-9]+)*$`)
	reCrudEnum   = regexp.MustCompile(`^enum\((.*)\)$`)
	reCrudOption = regexp.MustCompile(`^[\p{L}\p{N} _.-]+$`)
	reCrudWord   = regexp.MustCompile(`([a-z0-9])([A-Z])`)
	reAbility    = regexp.MustCompile(`^[A-Za-z0-9_.:-]+$`)

	crudAutomatic = []string{"id", "created_at", "updated_at", "deleted_at"}
	// Left out of a page made from a table: secrets, and what decides who may do what. --fields can name them.
	crudSensitive = regexp.MustCompile(`password|passwd|secret|token|api_?key|salt|otp|^roles?$|^is_(admin|staff|superuser)$|^admin$|permissions?$`)
)

// ParseCrudFields reads "title:string,price:float:nullable,status:enum(open|closed)".
func ParseCrudFields(spec string) ([]CrudField, error) {
	var fields []CrudField
	for _, part := range strings.Split(spec, ",") {
		if part = strings.TrimSpace(part); part == "" {
			continue
		}
		bits := strings.Split(part, ":")
		for i := range bits {
			bits[i] = strings.TrimSpace(bits[i])
		}
		f := CrudField{Name: bits[0], Type: "string", Required: true}
		if len(bits) > 1 && bits[1] != "" {
			f.Type = bits[1]
		}
		if len(bits) > 3 {
			return nil, fmt.Errorf("field %q has too many parts: name:type or name:type:nullable", part)
		}
		if !reCrudName.MatchString(f.Name) {
			return nil, fmt.Errorf("field name %q must be lowercase letters, digits and _, e.g. due_on", f.Name)
		}
		if slices.Contains(crudAutomatic, f.Name) {
			return nil, fmt.Errorf("%q is set by Lyn: leave it out", f.Name)
		}
		if len(bits) == 3 {
			if bits[2] != "nullable" {
				return nil, fmt.Errorf("unknown option %q of %s: only nullable", bits[2], f.Name)
			}
			f.Required = false
		}
		if m := reCrudEnum.FindStringSubmatch(f.Type); m != nil {
			f.Type = "enum"
			for _, o := range strings.Split(m[1], "|") {
				if o = strings.TrimSpace(o); !reCrudOption.MatchString(o) {
					return nil, fmt.Errorf("enum options are letters, digits, spaces, _ . and -, separated by |: %s:enum(open|closed)", f.Name)
				}
				f.Options = append(f.Options, o)
			}
		} else if f.Type == "enum" {
			return nil, fmt.Errorf("%s needs its options: %s:enum(open|closed)", f.Name, f.Name)
		}
		if t, ok := crudAliases[f.Type]; ok {
			f.Type = t
		}
		if !slices.Contains(crudTypes, f.Type) {
			return nil, fmt.Errorf("unknown type %q of %s: %s", f.Type, f.Name, strings.Join(crudTypes, ", "))
		}
		if f.Type == "boolean" {
			f.Required = false // an unticked box is an answer
		}
		fields = append(fields, f)
	}
	seen := map[string]bool{"ID": true}
	for _, f := range fields {
		if seen[f.goName()] {
			return nil, fmt.Errorf("field %s is listed twice, or reads the same as another one in Go", f.Name)
		}
		seen[f.goName()] = true
	}
	return fields, nil
}

// CrudOptions says what make:crud writes.
type CrudOptions struct {
	// Fields of a new table, for which a migration is written too.
	Fields []CrudField
	// Columns of an existing table, read from the database. Used when Fields is empty.
	Columns []db.ColumnInfo
	// Ability the page and its functions ask for (//lyn:auth <ability>); empty: any signed-in user.
	Ability string
	// Public leaves the sign-in out.
	Public bool
	Force  bool
}

// CrudResult says what make:crud wrote.
type CrudResult struct {
	Page      string   // the .lyng file
	Migration string   // the migration, when Fields were given
	Route     string   // "/blog-posts"
	Table     string   // "blog_posts"
	LeftOut   []string // columns that look like secrets or rights
}

// ScaffoldCrud writes the page (and the migration) for model, e.g. "BlogPost".
func ScaffoldCrud(projectDir, model string, opt CrudOptions) (*CrudResult, error) {
	if !reCrudModel.MatchString(model) {
		return nil, fmt.Errorf("model name %q must be CamelCase letters and digits, e.g. Task or BlogPost", model)
	}
	if opt.Ability != "" && !reAbility.MatchString(opt.Ability) {
		return nil, fmt.Errorf("ability %q must be one word, e.g. manage-tasks", opt.Ability)
	}
	if opt.Ability != "" && opt.Public {
		return nil, errors.New("--ability and --public exclude each other")
	}
	c := &crudPage{model: model, table: tableName(model), opt: opt, fields: opt.Fields}
	c.noun = strings.ReplaceAll(snakeCase(model), "_", " ")
	c.title = strings.ReplaceAll(c.table, "_", " ")
	c.title = strings.ToUpper(c.title[:1]) + c.title[1:]
	c.created, c.updated = true, true
	res := &CrudResult{Table: c.table, Route: "/" + strings.ReplaceAll(c.table, "_", "-")}
	if len(c.fields) == 0 {
		if err := c.fromColumns(res); err != nil {
			return nil, err
		}
	}

	absDir, err := filepath.Abs(projectDir)
	if err != nil {
		return nil, err
	}
	pkg := strings.ReplaceAll(c.table, "_", "")
	if token.IsKeyword(pkg) {
		pkg += "page"
	}
	res.Page, err = confinedPath(absDir, "ui", "pages", pkg, "index.lyng")
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(res.Page); err == nil && !opt.Force {
		return nil, fmt.Errorf("%s: %w", res.Page, ErrFileExists)
	}

	project, err := safeCompileProject(absDir, false)
	if err != nil {
		return nil, err
	}
	login := false
	for _, p := range project.Pages {
		if p.Pattern == res.Route && !sameFile(p.Component.Unit.File, absDir, res.Page) {
			return nil, fmt.Errorf("the project has a page at %s already", res.Route)
		}
		login = login || p.Pattern == "/login"
	}

	migrations := ""
	var migration string
	if len(opt.Fields) > 0 {
		dir, err := confinedPath(absDir, filepath.FromSlash(db.MigrationsDir))
		if err != nil {
			return nil, err
		}
		if old, _ := filepath.Glob(filepath.Join(dir, "*_create_"+c.table+".*")); len(old) > 0 {
			return nil, fmt.Errorf("%s creates the table already: leave --fields out to make the page from it", old[0])
		}
		name := time.Now().UTC().Format("20060102_150405") + "_create_" + c.table
		res.Migration = filepath.Join(dir, name+".go")
		migration = c.migration(name)
		migrations = project.ModulePath + "/" + db.MigrationsDir
	}
	page := c.page(pkg, res.Route, login, migrations)

	// Check the page before writing anything: a mistake must not leave half of it behind.
	checked, err := compiler.CompileProjectWithOverrides(absDir, false, map[string]string{res.Page: page})
	if err == nil && checked != nil {
		for _, e := range checked.Errors {
			if sameFile(e.File, absDir, res.Page) {
				err = e
				break
			}
		}
	}
	if err != nil {
		return nil, fmt.Errorf("the generated page doesn't compile: %w", err)
	}

	write := func(file, content string, force bool) error {
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			return err
		}
		return writeNewFile(file, []byte(content), force)
	}
	if err := write(res.Page, page, opt.Force); err != nil {
		return nil, err
	}
	if res.Migration != "" {
		if err := write(res.Migration, migration, false); err != nil {
			return nil, err
		}
	}
	return res, nil
}

func sameFile(file, dir, want string) bool {
	if !filepath.IsAbs(file) {
		file = filepath.Join(dir, file)
	}
	return filepath.Clean(file) == want
}

// snakeCase turns "BlogPost" into "blog_post".
func snakeCase(model string) string {
	return strings.ToLower(reCrudWord.ReplaceAllString(model, "${1}_${2}"))
}

// tableName is the plural a model's table has: "blog_posts", "categories", "boxes".
func tableName(model string) string {
	s := snakeCase(model)
	switch {
	case len(s) > 1 && strings.HasSuffix(s, "y") && !strings.ContainsAny(s[len(s)-2:len(s)-1], "aeiou"):
		return s[:len(s)-1] + "ies"
	case strings.HasSuffix(s, "s"), strings.HasSuffix(s, "x"), strings.HasSuffix(s, "ch"), strings.HasSuffix(s, "sh"):
		return s + "es"
	}
	return s + "s"
}

func (f CrudField) goName() string {
	var b strings.Builder
	for _, part := range strings.Split(f.Name, "_") {
		b.WriteString(strings.ToUpper(part[:1]) + part[1:])
	}
	if b.String() == "Id" {
		return "ID"
	}
	return b.String()
}

func (f CrudField) label() string {
	s := strings.ReplaceAll(f.Name, "_", " ")
	return strings.ToUpper(s[:1]) + s[1:]
}

// crudPage builds the source of one page.
type crudPage struct {
	model, table, noun, title string
	fields                    []CrudField
	opt                       CrudOptions
	created, updated, deleted bool // the table has these columns
}

func (c *crudPage) fromColumns(res *CrudResult) error {
	c.created, c.updated = false, false
	hasID := false
	for _, col := range c.opt.Columns {
		name := strings.ToLower(col.Name)
		switch name {
		case "id":
			hasID = strings.Contains(strings.ToLower(col.Type), "int")
			continue
		case "created_at":
			c.created = true
			continue
		case "updated_at":
			c.updated = true
			continue
		case "deleted_at":
			c.deleted = true
			continue
		}
		if !reCrudName.MatchString(name) || name != col.Name || crudSensitive.MatchString(name) {
			res.LeftOut = append(res.LeftOut, col.Name)
			continue
		}
		f := CrudField{Name: name, Type: crudType(name, col.Type)}
		f.Required = col.Required && f.Type != "boolean"
		c.fields = append(c.fields, f)
	}
	switch {
	case len(c.opt.Columns) == 0:
		return fmt.Errorf("there is no table %s: run `lyn migrate`, or pass --fields=title:string,done:boolean to write its migration too", c.table)
	case !hasID:
		return fmt.Errorf("table %s has no whole-number id column, which the page needs", c.table)
	case len(c.fields) == 0:
		return fmt.Errorf("table %s has no columns to show", c.table)
	}
	seen := map[string]bool{"ID": true}
	for _, f := range c.fields {
		if seen[f.goName()] {
			return fmt.Errorf("column %s reads the same as another one in Go", f.Name)
		}
		seen[f.goName()] = true
	}
	return nil
}

func crudType(name, sqlType string) string {
	t := strings.ToLower(sqlType)
	has := func(words ...string) bool {
		return slices.ContainsFunc(words, func(w string) bool { return strings.Contains(t, w) })
	}
	switch {
	case has("bool", "tinyint(1)") || t == "bit":
		return "boolean"
	case has("int") && !has("interval", "point"):
		return "integer"
	case has("real", "floa", "doub", "dec", "numeric", "money"):
		return "float"
	case has("datetime", "timestamp"):
		return "datetime"
	case has("date"):
		return "date"
	case name == "email":
		return "email"
	case has("text") && strings.HasSuffix(name, "_at"): // SQLite keeps times and dates as text
		return "datetime"
	case has("text") && (strings.HasSuffix(name, "_on") || strings.HasSuffix(name, "_date")):
		return "date"
	case has("text", "clob") && slices.ContainsFunc([]string{"desc", "note", "body", "content", "bio", "summary", "comment", "message", "detail"},
		func(w string) bool { return strings.Contains(name, w) }):
		return "text"
	}
	return "string"
}

func (c *crudPage) migration(name string) string {
	var cols strings.Builder
	for _, f := range c.fields {
		var call string
		switch f.Type {
		case "email":
			call = fmt.Sprintf("String(%q, 255)", f.Name)
		case "string":
			call = fmt.Sprintf("String(%q, 255)", f.Name)
		case "datetime":
			call = fmt.Sprintf("Timestamp(%q)", f.Name)
		case "enum":
			call = fmt.Sprintf("Enum(%q", f.Name)
			for _, o := range f.Options {
				call += ", " + strconv.Quote(o)
			}
			call += ")"
		default:
			call = fmt.Sprintf("%s(%q)", strings.ToUpper(f.Type[:1])+f.Type[1:], f.Name)
		}
		if !f.Required && f.Type != "boolean" {
			call += ".SetNullable()"
		}
		if f.Type == "boolean" {
			call += ".SetDefault(\"'0'\")" // quoted, every database reads it as false
		}
		fmt.Fprintf(&cols, "\t\t\t\tt.%s\n", call)
	}
	return fmt.Sprintf(`package migrations

import (
	"context"

	"github.com/lynjsx/lyn-go/src/db"
)

func init() {
	db.RegisterMigrations(db.Migration{
		Name: %q,
		Up: func(ctx context.Context, c *db.Connection) error {
			return c.CreateTable(ctx, %q, func(t *db.TableBlueprint) {
				t.ID()
%s				t.Timestamps()
			})
		},
		Down: func(ctx context.Context, c *db.Connection) error {
			return c.DropTableIfExists(ctx, %q)
		},
	})
}
`, name, c.table, cols.String(), c.table)
}

func (c *crudPage) has(types ...string) bool {
	return slices.ContainsFunc(c.fields, func(f CrudField) bool { return slices.Contains(types, f.Type) })
}

// page writes the .lyng file.
func (c *crudPage) page(pkg, route string, login bool, migrations string) string {
	guard, pageGuard := "", ""
	if !c.opt.Public {
		guard = strings.TrimSpace("//lyn:auth "+c.opt.Ability) + "\n"
		pageGuard = guard
		if login {
			pageGuard = strings.TrimSpace(guard) + " redirect=/login\n"
		}
	}
	nullable := slices.ContainsFunc(c.fields, func(f CrudField) bool {
		return !f.Required && f.Type != "boolean" && f.Type != "integer" && f.Type != "float" && f.Type != "datetime"
	})

	var b strings.Builder
	w := func(format string, args ...any) { fmt.Fprintf(&b, format, args...) }
	w("const perPage = 15\n\nvar columns = []string{\"id\"")
	for _, f := range c.fields {
		w(", %q", f.Name)
	}
	w("}\n\n// Row is a row of the table as the page shows it and as the form sends it back.\ntype Row struct {\n\tID int64 `json:\"id\"`\n")
	for _, f := range c.fields {
		typ, rules := "string", crudRules(f)
		if f.Type == "boolean" {
			typ = "bool"
		}
		if rules != "" {
			rules = " validate:\"" + rules + "\""
		}
		w("\t%s %s `json:%q%s`\n", f.goName(), typ, f.Name, rules)
	}
	w("}\n\n// Page is one page of rows.\ntype Page struct {\n\tRows []Row `json:\"rows\"`\n\tTotal int `json:\"total\"`\n\tPage int `json:\"page\"`\n\tPages int `json:\"pages\"`\n}\n\n")

	// List
	live := ""
	if c.deleted {
		live = `.WhereNull("deleted_at")`
	}
	w("// List reads one page of rows. Its arguments come from the browser, so sort is checked against the columns.\n//\n%s", guard)
	w("func List(ctx context.Context, search, sort, dir string, page int) (Page, error) {\n\tconn := db.Default()\n")
	w("\tif conn == nil {\n\t\treturn Page{}, lyn.NewRpcError(\"No database is open: call db.Connect in main.\", http.StatusInternalServerError)\n\t}\n")
	w("\t// Only someone's own rows? Add .WhereEq(\"user_id\", auth.Default.User(lyn.Request(ctx)).ID) here and in the functions below.\n")
	w("\tq := conn.Table(%q)%s\n", c.table, live)
	var text []CrudField
	for _, f := range c.fields {
		if slices.Contains([]string{"string", "text", "email", "enum"}, f.Type) {
			text = append(text, f)
		}
	}
	if len(text) > 0 {
		w("\tif s := strings.TrimSpace(search); s != \"\" {\n\t\tlike := \"LIKE\"\n\t\tif conn.Dialect == db.DialectPostgres {\n\t\t\tlike = \"ILIKE\"\n\t\t}\n")
		w("\t\tq = q.WhereGroup(func(q *db.Query) *db.Query {\n\t\t\treturn q")
		for i, f := range text {
			w(".%s(%q, like, \"%%\"+s+\"%%\")", []string{"Where", "OrWhere"}[min(i, 1)], f.Name)
		}
		w("\n\t\t})\n\t}\n")
	}
	w(`	total, err := q.Count(ctx)
	if err != nil {
		log.Printf("%[1]s: %%v", err)
		return Page{}, lyn.NewRpcError("The %[1]s table can't be read. Did you run `+"`lyn migrate`"+`?", http.StatusInternalServerError)
	}
	pages := max(1, (int(total)+perPage-1)/perPage)
	page = min(max(1, page), pages)
	if !slices.Contains(columns, sort) {
		sort = "id"
	}
	if dir != "asc" {
		dir = "desc"
	}
	q = q.Select(columns...).OrderBy(sort, dir)
	if sort != "id" {
		q = q.OrderBy("id", "asc") // a fixed order for equal values, so no row is on two pages
	}
	found, err := q.Limit(perPage).Offset((page - 1) * perPage).Get(ctx)
	if err != nil {
		return Page{}, err
	}
	rows := make([]Row, 0, len(found))
	for _, r := range found {
		rows = append(rows, Row{
			ID: int64(lyn.Int(r["id"])),
`, c.table)
	for _, f := range c.fields {
		get := fmt.Sprintf("lyn.Str(r[%q])", f.Name)
		switch f.Type {
		case "boolean":
			get = fmt.Sprintf("yes(r[%q])", f.Name)
		case "date":
			get = fmt.Sprintf("when(r[%q], time.DateOnly)", f.Name)
		case "datetime":
			get = fmt.Sprintf("when(r[%q], \"2006-01-02T15:04\")", f.Name)
		}
		w("\t\t\t%s: %s,\n", f.goName(), get)
	}
	w("\t\t})\n\t}\n\treturn Page{Rows: rows, Total: int(total), Page: page, Pages: pages}, nil\n}\n\n")

	// Save
	limit := "//lyn:ratelimit 60 60\n"
	w("// Save checks the form, then inserts a row (ID 0) or updates one. It returns a message for each wrong field.\n// Only the columns named here are written.\n//\n%s%s", guard, limit)
	w(`func Save(ctx context.Context, row Row) (map[string]string, error) {
	var invalid *validate.ValidationError
	if err := validate.Struct(row); errors.As(err, &invalid) {
		problems := map[string]string{}
		for field, messages := range invalid.Errors {
			problems[field] = messages[0]
		}
		return problems, nil
	} else if err != nil {
		return nil, err
	}
	conn := db.Default()
	values := map[string]any{
`)
	for _, f := range c.fields {
		v := "row." + f.goName()
		switch {
		case f.Type == "boolean":
		case f.Type == "integer":
			v = "whole(" + v + ")"
		case f.Type == "float":
			v = "number(" + v + ")"
		case f.Type == "datetime":
			v = "moment(conn, " + v + ")"
		case f.Required:
			v = "strings.TrimSpace(" + v + ")"
		default:
			v = "text(" + v + ")"
		}
		w("\t\t%q: %s,\n", f.Name, v)
	}
	if c.updated {
		w("\t\t\"updated_at\": conn.TimeValue(time.Now()),\n")
	}
	w("\t}\n\tvar err error\n\tif row.ID > 0 {\n\t\t_, err = conn.Table(%q).WhereEq(\"id\", row.ID)%s.Update(ctx, values)\n\t} else {\n", c.table, live)
	if c.created {
		w("\t\tvalues[\"created_at\"] = conn.TimeValue(time.Now())\n")
	}
	w("\t\t_, err = conn.Table(%q).Insert(ctx, values)\n\t}\n\treturn map[string]string{}, err\n}\n\n", c.table)

	// Delete
	w("// Delete deletes one row.\n//\n%s%sfunc Delete(ctx context.Context, id int64) (bool, error) {\n", guard, limit)
	if c.deleted {
		w("\tconn := db.Default()\n\t_, err := conn.Table(%q).WhereEq(\"id\", id).Update(ctx, map[string]any{\"deleted_at\": conn.TimeValue(time.Now())})\n", c.table)
	} else {
		w("\t_, err := db.Default().Table(%q).WhereEq(\"id\", id).Delete(ctx)\n", c.table)
	}
	w("\treturn err == nil, err\n}\n\n")
	w("%s", c.helpers(nullable))

	// The part before the page itself is plain Go: give it its imports (only those it uses) and gofmt it.
	code := b.String()
	b.Reset()
	w("// %s: list, create, edit and delete the rows of the %s table.\n", c.title, c.table)
	w("// Written by `lyn make:crud %s`. It is your file now: change it as you like.\npackage %s\n\nimport (\n", c.model, pkg)
	for _, i := range []string{"context", "errors", "log", "net/http", "slices", "strconv", "strings", "time"} {
		if strings.Contains(code, path.Base(i)+".") {
			w("\t%q\n", i)
		}
	}
	w("\n\t\"github.com/lynjsx/lyn-go/lyn\"\n\t_ \"github.com/lynjsx/lyn-go/src/auth\" // enforces //lyn:auth and //lyn:ratelimit\n")
	w("\t\"github.com/lynjsx/lyn-go/src/db\"\n\t\"github.com/lynjsx/lyn-go/src/validate\"\n")
	if migrations != "" {
		w("\n\t_ %q // `lyn migrate` runs these\n", migrations)
	}
	w(")\n\n%s", code)
	if formatted, err := format.Source([]byte(b.String())); err == nil {
		b.Reset()
		b.Write(formatted)
		b.WriteString("\n")
	}

	// The page itself
	w("//lyn:route %s\n%sfunc Index() lyn.Node {\n", route, pageGuard)
	w("%s", strings.NewReplacer("__TITLE__", c.title, "__NOUN__", c.noun).Replace(crudBody))
	w("\treturn (\n\t\t<section class=\"crud\">\n\t\t\t<style>{styles}</style>\n\t\t\t<header>\n\t\t\t\t<h1>%s</h1>\n", c.title)
	if len(text) > 0 {
		w("\t\t\t\t<input type=\"search\" placeholder=\"Search\" aria-label=\"Search\" value={search} onInput={(e) => { search = e.target.value; load(1) }} />\n")
	}
	w("\t\t\t\t<button class=\"main\" onClick={() => { draft = %s; wrong = map[string]string{}; open = true }}>New %s</button>\n\t\t\t</header>\n", c.blank(), c.noun)
	w(`			{problem != "" ? <p class="problem" role="alert">{problem}</p> : nil}

			{open ? (
				<form onSubmit={(e) => {
					e.preventDefault()
					problems, err := Save(draft)
					if err != nil {
						problem = err.Error()
						return
					}
					wrong = problems
					if len(problems) == 0 {
						open = false
						load(found.Page)
					}
				}}>
					<strong>{draft.ID > 0 ? "Edit %s #" + lyn.Str(draft.ID) : "New %s"}</strong>
`, c.noun, c.noun)
	for _, f := range c.fields {
		star := ""
		if f.Required {
			star = " *"
		}
		w("\t\t\t\t\t<label>%s%s %s</label>\n", f.label(), star, crudInput(f))
		w("\t\t\t\t\t{wrong[%q] != \"\" ? <p class=\"problem\">{wrong[%q]}</p> : nil}\n", f.Name, f.Name)
	}
	w(`					<div>
						<button class="main" type="submit">Save</button>{" "}
						<button type="button" onClick={() => open = false}>Cancel</button>
					</div>
				</form>
			) : nil}

			<table>
				<thead>
					<tr>
`)
	for _, f := range c.fields {
		w("\t\t\t\t\t\t<th><button class=\"sort\" onClick={() => order(%q)}>%s{arrow(%q)}</button></th>\n", f.Name, f.label(), f.Name)
	}
	w("\t\t\t\t\t\t<th></th>\n\t\t\t\t\t</tr>\n\t\t\t\t</thead>\n\t\t\t\t<tbody>\n\t\t\t\t\t{lyn.Map(found.Rows, func(r Row) lyn.Node {\n\t\t\t\t\t\treturn (\n\t\t\t\t\t\t\t<tr key={r.ID}>\n")
	copied := "ID: r.ID"
	for _, f := range c.fields {
		if f.Type == "boolean" {
			w("\t\t\t\t\t\t\t\t<td>{r.%s ? \"Yes\" : \"No\"}</td>\n", f.goName())
		} else {
			w("\t\t\t\t\t\t\t\t<td>{r.%s}</td>\n", f.goName())
		}
		copied += fmt.Sprintf(", %s: r.%s", f.goName(), f.goName())
	}
	w(`								<td>
									<button onClick={() => { draft = Row{%s}; wrong = map[string]string{}; open = true }}>Edit</button>{" "}
									<button onClick={() => {
										if confirming != r.ID {
											confirming = r.ID
											return
										}
										confirming = 0
										_, err := Delete(r.ID)
										if err != nil {
											problem = err.Error()
											return
										}
										load(found.Page)
									}}>{confirming == r.ID ? "Really delete?" : "Delete"}</button>
								</td>
							</tr>
						)
					})}
				</tbody>
			</table>
			{found.Total == 0 ? <p>Nothing here yet.</p> : nil}
			<footer>
				<span>{found.Total} in all, page {found.Page} of {found.Pages}</span>
				<button disabled={found.Page <= 1} onClick={() => load(found.Page - 1)}>Previous</button>
				<button disabled={found.Page >= found.Pages} onClick={() => load(found.Page + 1)}>Next</button>
			</footer>
		</section>
	)
}

const styles = `+"`%s`\n", copied, crudStyles)
	return b.String()
}

// blank is the form of a new row: a required choice starts at its first option, which the browser shows.
func (c *crudPage) blank() string {
	var set []string
	for _, f := range c.fields {
		if f.Type == "enum" && f.Required {
			set = append(set, fmt.Sprintf("%s: %q", f.goName(), f.Options[0]))
		}
	}
	return "Row{" + strings.Join(set, ", ") + "}"
}

// helpers are the conversions between the form's text and the table's values that this page needs.
func (c *crudPage) helpers(nullable bool) string {
	var b strings.Builder
	if c.has("boolean") {
		b.WriteString(`// yes reads a boolean column, which some databases return as 1 or 0.
func yes(v any) bool {
	s := lyn.Str(v)
	return s == "true" || s == "1"
}

`)
	}
	if nullable {
		b.WriteString(`// text is NULL for an empty field.
func text(s string) any {
	if s = strings.TrimSpace(s); s == "" {
		return nil
	}
	return s
}

`)
	}
	if c.has("integer") {
		b.WriteString(`// whole is NULL for an empty field.
func whole(s string) any {
	if n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64); err == nil {
		return n
	}
	return nil
}

`)
	}
	if c.has("float") {
		b.WriteString(`// number is NULL for an empty field.
func number(s string) any {
	if n, err := strconv.ParseFloat(strings.TrimSpace(s), 64); err == nil {
		return n
	}
	return nil
}

`)
	}
	if c.has("date", "datetime") {
		b.WriteString(`// readTime reads a date as a form or a database writes it.
func readTime(s string) (time.Time, bool) {
	for _, layout := range []string{"2006-01-02T15:04", time.RFC3339, time.DateTime, time.DateOnly, "2006-01-02T15:04:05"} {
		if t, err := time.Parse(layout, strings.TrimSpace(s)); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// when writes a date column the way its input wants it.
func when(v any, layout string) string {
	if t, ok := v.(time.Time); ok {
		return t.Format(layout)
	}
	if t, ok := readTime(lyn.Str(v)); ok {
		return t.Format(layout)
	}
	return ""
}

`)
	}
	if c.has("datetime") {
		b.WriteString(`// moment is NULL for an empty field. Times are in UTC.
func moment(conn *db.Connection, s string) any {
	if t, ok := readTime(s); ok {
		return conn.TimeValue(t)
	}
	return nil
}

`)
	}
	return b.String()
}

func crudRules(f CrudField) string {
	var rules []string
	if f.Required {
		rules = append(rules, "required")
	} else if f.Type != "boolean" {
		rules = append(rules, "nullable")
	}
	switch f.Type {
	case "string":
		rules = append(rules, "max:255")
	case "email":
		rules = append(rules, "email", "max:255")
	case "text":
		rules = append(rules, "max:20000")
	case "integer":
		rules = append(rules, "integer")
	case "float":
		rules = append(rules, "numeric")
	case "date", "datetime":
		rules = append(rules, "date")
	case "enum":
		rules = append(rules, "in:"+strings.Join(f.Options, ","))
	}
	return strings.Join(rules, "|")
}

func crudInput(f CrudField) string {
	set := func(event, value string) string {
		return fmt.Sprintf("on%s={(e) => draft.%s = e.target.%s}", event, f.goName(), value)
	}
	value := "value={draft." + f.goName() + "}"
	switch f.Type {
	case "boolean":
		return fmt.Sprintf(`<input type="checkbox" name=%q checked={draft.%s} %s />`, f.Name, f.goName(), set("Change", "checked"))
	case "text":
		return fmt.Sprintf(`<textarea name=%q rows="4" %s %s></textarea>`, f.Name, value, set("Input", "value"))
	case "enum":
		options := ""
		if !f.Required {
			options = `<option value="">-</option>`
		}
		for _, o := range f.Options {
			options += fmt.Sprintf("<option value=%q>%s</option>", o, o)
		}
		return fmt.Sprintf(`<select name=%q %s %s>%s</select>`, f.Name, value, set("Change", "value"), options)
	}
	typ := map[string]string{"integer": "number", "float": "number", "email": "email", "date": "date", "datetime": "datetime-local"}[f.Type]
	if typ == "" {
		typ = "text"
	}
	if f.Type == "float" {
		typ += `" step="any`
	}
	return fmt.Sprintf(`<input type="%s" name=%q %s %s />`, typ, f.Name, value, set("Input", "value"))
}

const crudBody = `	lyn.PageTitle("__TITLE__")
	first, err := List(lyn.PageContext(), "", "id", "desc", 1)
	notice := ""
	if err != nil {
		notice = err.Error()
	}
	found := lyn.State(first)
	problem := lyn.State(notice)
	search := lyn.State("")
	sort := lyn.State("id")
	dir := lyn.State("desc")
	open := lyn.State(false)             // is the form open?
	draft := lyn.State(Row{})            // what is in it
	wrong := lyn.State(map[string]string{}) // a message for each wrong field
	confirming := lyn.State(int64(0))    // the row whose Delete was clicked once

	load := func(page int) {
		asked := search
		answer, err := List(asked, sort, dir, page)
		if err != nil {
			problem = err.Error()
			return
		}
		if asked == search { // not an answer to what was typed before
			found = answer
			problem = ""
		}
	}
	order := func(column string) {
		if sort == column && dir == "asc" {
			dir = "desc"
		} else {
			dir = "asc"
		}
		sort = column
		load(1)
	}
	arrow := func(column string) string {
		if sort != column {
			return ""
		}
		if dir == "asc" {
			return " ▲"
		}
		return " ▼"
	}

`

const crudStyles = `
.crud { max-width: 1040px; margin: 24px auto; padding: 20px; background: #fff; color: #0f172a; border: 1px solid #e2e8f0; border-radius: 10px; font: 14px/1.5 system-ui, sans-serif }
.crud header { display: flex; gap: 10px; align-items: center; background: none; border: 0; padding: 0; margin-bottom: 14px }
.crud h1 { margin: 0 auto 0 0; font-size: 20px }
.crud table { width: 100%; border-collapse: collapse }
.crud th, .crud td { padding: 8px 10px; text-align: left; border-bottom: 1px solid #e2e8f0 }
.crud button { font: inherit; padding: 6px 12px; border: 1px solid #cbd5e1; border-radius: 6px; background: #fff; color: #0f172a; cursor: pointer }
.crud button:disabled { opacity: .5; cursor: default }
.crud button.main { background: #059669; border-color: #059669; color: #fff }
.crud button.sort { border: 0; padding: 0; background: none; font-weight: 600 }
.crud input, .crud select, .crud textarea { font: inherit; padding: 6px 8px; border: 1px solid #cbd5e1; border-radius: 6px; background: #fff; color: #0f172a }
.crud form { display: grid; gap: 10px; padding: 14px; margin-bottom: 14px; background: #f8fafc; border-radius: 8px }
.crud label { display: grid; gap: 4px; justify-items: start }
.crud .problem { color: #b91c1c; margin: 0 }
.crud footer { display: flex; gap: 10px; align-items: center; margin-top: 12px }
`

const crudUsage = "Usage: lyn make:crud <Model> [dir] [--fields=title:string,price:float:nullable,status:enum(open|closed)] [--ability=<name> | --public] [--force]"

// runMakeCrud reads the arguments of `lyn make:crud`, and the table's columns when there are no --fields.
func runMakeCrud(args []string, stdout, stderr io.Writer) int {
	var names []string
	var opt CrudOptions
	fields, hasFields := "", false
	for i := 0; i < len(args); i++ {
		if v, next, ok := parseFlagValue(args, i, "--fields"); ok {
			fields, hasFields, i = v, true, next
		} else if v, next, ok := parseFlagValue(args, i, "--ability"); ok {
			opt.Ability, i = v, next
		} else if args[i] == "--public" {
			opt.Public = true
		} else if args[i] == "--force" {
			opt.Force = true
		} else if strings.HasPrefix(args[i], "-") {
			fmt.Fprintf(stderr, "Error: unknown option %s\n%s\n", args[i], crudUsage)
			return 1
		} else {
			names = append(names, args[i])
		}
	}
	if len(names) == 0 || len(names) > 2 {
		fmt.Fprintln(stderr, crudUsage)
		return 1
	}
	dir := firstPositional(names[1:], ".")
	fail := func(err error) int {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	if !reCrudModel.MatchString(names[0]) {
		return fail(fmt.Errorf("model name %q must be CamelCase letters and digits, e.g. Task or BlogPost", names[0]))
	}
	var err error
	if hasFields {
		if opt.Fields, err = ParseCrudFields(fields); err != nil {
			return fail(err)
		}
		if len(opt.Fields) == 0 {
			return fail(errors.New("--fields is empty: name at least one, e.g. --fields=title:string"))
		}
	} else {
		tmp, err := os.MkdirTemp("", "lyn-crud-")
		if err != nil {
			return fail(err)
		}
		defer os.RemoveAll(tmp)
		out := filepath.Join(tmp, "columns.json")
		if code := runInApp("db:columns", []string{"--out=" + out, "--app=" + dir, tableName(names[0])}, stdout, stderr); code != 0 {
			return code
		}
		b, err := os.ReadFile(out)
		if err == nil {
			err = json.Unmarshal(b, &opt.Columns)
		}
		if err != nil {
			return fail(err)
		}
	}
	res, err := ScaffoldCrud(dir, names[0], opt)
	if err != nil {
		return fail(err)
	}
	fmt.Fprintf(stdout, "Created page: %s\n", res.Page)
	if len(res.LeftOut) > 0 {
		fmt.Fprintf(stdout, "Left out: %s (secrets, rights, or names Go can't use)\n", strings.Join(res.LeftOut, ", "))
	}
	if res.Migration != "" {
		fmt.Fprintf(stdout, "Created migration: %s\nNext: run `lyn migrate`, then open %s\n", res.Migration, res.Route)
	} else {
		fmt.Fprintf(stdout, "Next: open %s\n", res.Route)
	}
	if opt.Public {
		fmt.Fprintln(stdout, "Careful: with --public anyone can read, change and delete these rows.")
	} else {
		fmt.Fprintln(stdout, "Visitors have to be signed in (docs/auth.md).")
	}
	return 0
}
