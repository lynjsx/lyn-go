# `src/db`: SQL databases

```go
import "github.com/lynjsx/lyn-go/src/db"
```

`src/db` lets your Go code read and write a SQL database (SQLite, PostgreSQL, MySQL/MariaDB or
SQL Server). It sits on top of Go's standard `database/sql` package and adds a query builder (Go
methods such as `.Where(...).OrderBy(...)` that write the SQL for you), typed repositories,
[transactions](glossary.md#transaction), [migrations](glossary.md#migration) and seeders. Use it
for anything your app must remember after a restart: users, orders, posts. Don't use it for
throwaway values that are cheap to recompute (use [`src/cache`](cache.md)) or for file contents such
as images (use [`src/storage`](storage.md) and keep only the file key in the database).

Words used on this page:

- **Driver**: a Go package that knows how to talk to one kind of database. Lyn ships none, so your
  app adds the one it needs (see [Install a driver](#install-a-driver)).
- **DSN** (data source name): the connection string, such as `file:app.db` or
  `postgres://user:password@host/db`. See the [glossary](glossary.md#dsn).
- **Connection pool**: `database/sql` keeps several open connections and lends one to each query.
  A `*db.Connection` wraps one pool. You open it once at startup and share it everywhere.
- **Bound arguments (placeholders)**: values sent next to the SQL text instead of pasted into it
  (`WHERE email = ?`). The database never reads them as SQL, which blocks SQL injection.

**Contents:** [Install a driver](#install-a-driver) · [Quick start](#quick-start) ·
[Use cases](#use-cases) · [Common mistakes](#common-mistakes) · [FAQ](#faq) · [Reference](#reference)

## Install a driver

`lyn-go` has zero dependencies, so `src/db` uses whatever `database/sql` driver your app imports.
Pick one, `go get` it, and import it once (usually in `main.go`) with a blank `_` import. The blank
import runs the driver's `init()`, which registers its name with `database/sql`.

| Database | Install | Import | Driver name for `db.Connect` |
|---|---|---|---|
| SQLite (pure Go, no C compiler) | `go get modernc.org/sqlite` | `_ "modernc.org/sqlite"` | `"sqlite"` |
| PostgreSQL | `go get github.com/jackc/pgx/v5` | `_ "github.com/jackc/pgx/v5/stdlib"` | `"pgx"` |
| MySQL / MariaDB | `go get github.com/go-sql-driver/mysql` | `_ "github.com/go-sql-driver/mysql"` | `"mysql"` |
| SQL Server | `go get github.com/microsoft/go-mssqldb` | `_ "github.com/microsoft/go-mssqldb"` | `"sqlserver"` |

```go
// SQLite: busy_timeout waits for a lock instead of failing; foreign_keys enforces REFERENCES.
conn, err := db.Connect("sqlite", "file:app.db?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)")

// PostgreSQL: Register opens lazily, the first time db.Default() is called.
db.Register("pgx", os.Getenv("DATABASE_URL"))

// MySQL: parseTime=true returns DATETIME columns as time.Time.
conn, err := db.Connect("mysql", "app:change-me@tcp(127.0.0.1:3306)/app?parseTime=true")

// SQL Server
conn, err := db.Connect("sqlserver", "sqlserver://sa:change-me@127.0.0.1:1433?database=app")
```

Lyn picks the SQL dialect from the driver name: names containing `postgres` or `pgx` use
PostgreSQL, `mysql` uses MySQL, `sqlsrv`/`mssql`/`sqlserver` use SQL Server, and **every other name
uses SQLite**.

`db.Connect` does not dial the database yet (`database/sql` connects on the first query), so a
wrong password shows up on the first query, not at `Connect`. Call `conn.DB.PingContext(ctx)` at
startup if you want to fail fast.

For tests or tutorials that must not download anything, you can also register your own
`database/sql/driver` with `sql.Register(...)` and wrap it with `db.RegisterDB(...)`
(see `examples/bank/core/memdriver.go`).

## Quick start

A `/notes` page that lists notes from SQLite and adds new ones from a button. Start from
`lyn new my-app` (or any app with a `lyn.json`), then run `go get modernc.org/sqlite`.

**File: `main.go`** (opens the database, creates the table, starts the app)

```go
package main

import (
	"context"
	"log"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/db"
	_ "modernc.org/sqlite" // registers the "sqlite" driver with database/sql
)

func main() {
	ctx := context.Background()

	// 1. Open app.db (SQLite creates the file if it is missing).
	//    busy_timeout: wait up to 5 s for a lock instead of failing with "database is locked".
	//    foreign_keys(1): make SQLite enforce REFERENCES constraints on every connection.
	conn, err := db.Connect("sqlite", "file:app.db?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)")
	if err != nil {
		log.Fatal(err)
	}
	// WAL mode lets readers keep reading while one writer writes.
	if err := conn.EnableWAL(ctx); err != nil {
		log.Fatal(err)
	}

	// 2. Create the notes table once. The Migrator remembers what already ran.
	migrator := db.NewMigrator(conn, "", db.Migration{
		Name: "001_create_notes",
		Up: func(ctx context.Context, c *db.Connection) error {
			return c.CreateTable(ctx, "notes", func(t *db.TableBlueprint) {
				t.ID()            // id INTEGER PRIMARY KEY AUTOINCREMENT
				t.String("title") // title TEXT NOT NULL
				t.Timestamps()    // created_at, updated_at (nullable)
			})
		},
		Down: func(ctx context.Context, c *db.Connection) error {
			return c.DropTableIfExists(ctx, "notes")
		},
	})
	if _, err := migrator.Migrate(ctx); err != nil {
		log.Fatal(err)
	}

	// 3. Start the web app. Pages under ui/pages are registered automatically.
	app := lyn.FromConfig("lyn.json")
	app.MustRun()
}
```

`db.Connect` also makes this connection the **default** one, so any package can use `db.Table(...)`
or `db.Default()` without passing `conn` around.

**File: `ui/pages/notes.lyng`** (the page at `/notes`)

```go
package pages

import (
	"context"
	"net/http"
	"strings"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/db"
)

type Note struct {
	ID    int64  `json:"id"`
	Title string `json:"title"`
}

// ListNotes reads the 20 newest notes. Rows come back as map[string]any,
// so we copy them into a typed struct for the page.
func ListNotes(ctx context.Context) ([]Note, error) {
	rows, err := db.Table("notes").OrderBy("id", "DESC").Limit(20).Get(ctx)
	if err != nil {
		return nil, err
	}
	notes := make([]Note, 0, len(rows))
	for _, row := range rows {
		notes = append(notes, Note{
			ID:    int64(lyn.Int(row["id"])),
			Title: lyn.Str(row["title"]),
		})
	}
	return notes, nil
}

// AddNote runs on the server. The button below calls it, so Lyn turns it
// into an RPC endpoint. ctx is filled in by Lyn, the browser sends only title.
func AddNote(ctx context.Context, title string) ([]Note, error) {
	title = strings.TrimSpace(title)
	if title == "" {
		return nil, lyn.NewRpcError("Please type a title", http.StatusUnprocessableEntity)
	}
	// Insert uses bound parameters (?), so the title can never change the SQL.
	if _, err := db.Table("notes").Insert(ctx, map[string]any{"title": title}); err != nil {
		return nil, err
	}
	return ListNotes(ctx)
}

// Notes is the page at /notes.
func Notes() lyn.Node {
	lyn.PageTitle("Notes")
	initial, err := ListNotes(lyn.PageContext())
	if err != nil {
		initial = []Note{}
	}
	notes := lyn.State(initial)
	draft := lyn.State("")
	message := lyn.State("")

	return (
		<main>
			<h1>Notes</h1>
			<input value={draft} onInput={(e) => draft = e.target.value} placeholder="New note" />
			<button onClick={() => {
				list, err := AddNote(draft)
				if err != nil {
					message = err.Error()
					return
				}
				notes = list
				draft = ""
				message = ""
			}}>Add</button>
			{message != "" ? <p class="error">{message}</p> : nil}
			<ul>
				{lyn.Map(notes, func(n Note) lyn.Node {
					return <li key={n.ID}>{n.Title}</li>
				})}
			</ul>
		</main>
	)
}
```

Run `lyn serve` and open `http://127.0.0.1:8080/notes`. The first paint is server-rendered HTML
with the notes already in it. Clicking **Add** calls `AddNote` on the server through a
[server function (RPC)](glossary.md#server-function-rpc) and swaps in the new list without a reload.

## Use cases

### Paginate a product list

Use this when a table is too long for one page and you want `?page=2` links.

**File: `ui/pages/products.lyng`** (the page at `/products`)

```go
package pages

import (
	"fmt"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/db"
)

const perPage = 10

type ProductRow struct {
	ID    int64
	Name  string
	Price float64
}

// Products is the page at /products?page=N.
func Products() lyn.Node {
	lyn.PageTitle("Products")
	ctx := lyn.PageContext()

	page := lyn.QueryInt("page", 1) // ?page=3 → 3, missing or bad → 1
	if page < 1 {
		page = 1
	}

	// A Query is immutable: every method returns a copy. So we can build the
	// filter once and reuse it for both the count and the page of rows.
	active := db.Table("products").WhereEq("active", true)

	total, err := active.Count(ctx)
	if err != nil {
		return <p>Could not load products.</p>
	}
	rows, err := active.
		OrderBy("name", "ASC").
		Limit(perPage).
		Offset((page - 1) * perPage). // page 1 → skip 0, page 2 → skip 10, ...
		Get(ctx)
	if err != nil {
		return <p>Could not load products.</p>
	}

	items := make([]ProductRow, 0, len(rows))
	for _, r := range rows {
		items = append(items, ProductRow{
			ID:    int64(lyn.Int(r["id"])),
			Name:  lyn.Str(r["name"]),
			Price: lyn.Float(r["price"]),
		})
	}
	lastPage := int((total + perPage - 1) / perPage) // round up: 21 rows → 3 pages

	return (
		<main>
			<h1>Products ({total})</h1>
			<ul>
				{lyn.Map(items, func(p ProductRow) lyn.Node {
					return <li key={p.ID}>{p.Name}: {fmt.Sprintf("%.2f", p.Price)}</li>
				})}
			</ul>
			<nav>
				{page > 1 ? <a href={"/products?page=" + lyn.Str(page-1)}>Previous</a> : nil}
				<span> Page {page} of {max(lastPage, 1)} </span>
				{page < lastPage ? <a href={"/products?page=" + lyn.Str(page+1)}>Next</a> : nil}
			</nav>
		</main>
	)
}
```

Always add an `OrderBy` when you paginate. Without it the database may return rows in a different
order on each request, and items jump between pages.

### Build a JSON API with a typed `Repo[T]`

Use this when you want rows as Go structs instead of `map[string]any`, with safe create and update.

**File: `ui/api/products.lyng`**

```go
package api

import (
	"context"

	"github.com/lynjsx/lyn-go/src/db"
)

// Product mirrors one row of the products table. The json tags must match
// the column names: Repo[T] copies each row into T through encoding/json.
type Product struct {
	ID     int64   `json:"id"`
	Name   string  `json:"name"`
	Price  float64 `json:"price"`
	Active bool    `json:"active"`
}

// products returns a typed repository for the products table.
// A nil connection means "use db.Default()" at call time.
func products() *db.Repo[Product] {
	r := db.NewRepo[Product](nil, "products")
	r.Fillable = []string{"name", "price", "active"} // only these columns can be set from input
	r.Timestamps = false                             // this table has no created_at/updated_at
	return r
}

//lyn:route GET /api/products/{id}
func ShowProduct(ctx context.Context, id int64) (Product, error) {
	// FindOrFail returns a 404 error that Lyn turns into an HTTP 404 response.
	return products().FindOrFail(ctx, id)
}

//lyn:route POST /api/products
func CreateProduct(ctx context.Context, name string, price float64) (Product, error) {
	// "id" or any other column not in Fillable would be dropped here,
	// so a client can never choose its own id or flip hidden flags.
	id, err := products().Create(ctx, map[string]any{"name": name, "price": price, "active": true})
	if err != nil {
		return Product{}, err
	}
	return products().FindOrFail(ctx, id)
}

//lyn:route DELETE /api/products/{id}
func DeleteProduct(ctx context.Context, id int64) (map[string]any, error) {
	if err := products().Delete(ctx, id); err != nil {
		return nil, err
	}
	return map[string]any{"deleted": id}, nil
}
```

```bash
curl http://127.0.0.1:8080/api/products/2
# {"id":2,"name":"Tea 02","price":2.5,"active":true}
curl -X POST http://127.0.0.1:8080/api/products -H "Content-Type: application/json" \
  -d '{"name":"Matcha","price":9.5}'
```

Validate input before `Create` in real code; see [validate.md](validate.md).

### Move money between two accounts (transaction)

Use a [transaction](glossary.md#transaction) when several writes must all succeed or all fail.

**File: `bank/transfer.go`**

```go
package bank

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/lynjsx/lyn-go/src/db"
)

var ErrInsufficientFunds = errors.New("insufficient funds")

// Transfer moves cents from one account to another. Both updates happen,
// or neither does: any error returned inside the callback rolls back.
func Transfer(ctx context.Context, conn *db.Connection, fromID, toID, cents int64) error {
	if cents <= 0 {
		return errors.New("amount must be positive")
	}
	// Immediate: on SQLite, take the write lock at the start so two transfers
	// cannot both read the old balance. Other databases ignore this option and
	// use the row lock from LockForUpdate below instead.
	return conn.TransactionWithOptions(ctx, db.TxOptions{Immediate: true}, func(tx context.Context) error {
		// Use tx (not ctx) for every query inside the transaction.
		from, err := conn.Table("accounts").WhereEq("id", fromID).LockForUpdate().First(tx)
		if err != nil {
			return err
		}
		if from == nil {
			return fmt.Errorf("account %d not found", fromID)
		}
		balance := asInt64(from["balance"])
		if balance < cents {
			return ErrInsufficientFunds // nothing has changed yet, and the rollback is automatic
		}
		if _, err := conn.Table("accounts").WhereEq("id", fromID).
			Update(tx, map[string]any{"balance": balance - cents}); err != nil {
			return err
		}
		to, err := conn.Table("accounts").WhereEq("id", toID).LockForUpdate().First(tx)
		if err != nil {
			return err
		}
		if to == nil {
			return fmt.Errorf("account %d not found", toID) // also undoes the debit above
		}
		_, err = conn.Table("accounts").WhereEq("id", toID).
			Update(tx, map[string]any{"balance": asInt64(to["balance"]) + cents})
		return err // nil → COMMIT
	})
}

// asInt64 reads an integer column. Drivers return int64, but some return
// the number as text, so we parse its string form.
func asInt64(v any) int64 {
	n, _ := strconv.ParseInt(fmt.Sprint(v), 10, 64)
	return n
}
```

Calling `conn.Transaction` again inside the callback (with `tx`) opens a nested `SAVEPOINT`: an
error in the inner callback undoes only the inner work.

### Keep migrations in `.sql` files

Use this when you prefer writing plain SQL for schema changes.

```bash
lyn make:migration create_orders
# writes database/migrations/<timestamp>_create_orders.sql
```

**File: `database/migrations/2026_12_01_090000_create_orders.sql`**

```sql
-- up
CREATE TABLE IF NOT EXISTS orders (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    customer TEXT NOT NULL,
    created_at TEXT
);
CREATE TABLE IF NOT EXISTS order_items (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    order_id INTEGER NOT NULL REFERENCES orders(id),
    sku TEXT NOT NULL,
    qty INTEGER NOT NULL,
    price_cents INTEGER NOT NULL
);

-- down
DROP TABLE IF EXISTS order_items;
DROP TABLE IF EXISTS orders;
```

Everything above the `-- down` line runs on `Migrate`; everything below it runs on `Rollback`.
Files run in name order, which is why the generated names start with a timestamp.

```go
migrator := db.NewMigrator(conn, "database/migrations") // folder, relative to the working directory
ran, err := migrator.Migrate(ctx) // applies only files that have not run yet
// ran == []string{"2026_12_01_090000_create_orders"} the first time, empty afterwards

undone, err := migrator.Rollback(ctx, 1) // undoes the last batch (all files applied by one Migrate call)
status, err := migrator.Status(ctx)      // []db.MigrationStatus{{Name, Applied, Batch}, ...}
```

Or from a terminal, with your app's own connection:

```bash
lyn migrate                      # runs what has not run yet
lyn migrate:rollback --step=1    # undoes the last batch
lyn migrate:status --json
./app migrate                    # the same, with the built binary on the server
```

They run `database/migrations/*.sql` and the migrations your app registers, on the connection `main` opens before
`app.MustRun()`; `--database=<name>` picks another one.

### Write a migration in Go

**File: `database/migrations/2026_12_01_100000_create_invoices.go`**

```go
package migrations

import (
	"context"

	"github.com/lynjsx/lyn-go/src/db"
)

func init() {
	db.RegisterMigrations(db.Migration{
		Name: "2026_12_01_100000_create_invoices",
		Up: func(ctx context.Context, c *db.Connection) error {
			return c.CreateTable(ctx, "invoices", func(t *db.TableBlueprint) {
				t.ID()
				t.ForeignID("order_id", "orders").OnDelete("cascade")
				t.Decimal("total", 10, 2)
				t.Enum("status", "open", "paid")
				t.Date("due_on").SetNullable()
				t.Timestamps()
			})
		},
		Down: func(ctx context.Context, c *db.Connection) error {
			return c.DropTableIfExists(ctx, "invoices")
		},
	})
}
```

It runs the same on every database, and is part of the binary. Import the folder once, in `main.go`:
`_ "app/database/migrations"`.

### Make a page to edit a table: `lyn make:crud`

```bash
lyn make:crud Task --fields='title:string,notes:text:nullable,status:enum(open|closed),due_on:date:nullable,done:boolean'
lyn migrate
```

This writes `ui/pages/tasks/index.lyng` (search, sort, pages, create, edit and delete at `/tasks`) and the table's
migration. The code is yours to change.

```bash
lyn make:crud BlogPost                        # the table blog_posts exists: read its columns
lyn make:crud Task --ability=manage-tasks     # only users with this ability (//lyn:auth manage-tasks)
lyn make:crud Task --public                   # no sign-in: anyone can edit the rows
```

The command ends with who may open the page, and how to become one of them. A guest who opens the page is sent to `/login`, when the app has
that page. The page for the `users` table is for admins.

From an existing table the page takes every column but those that hold secrets by their names (`password_hash`,
`remember_token`, `api_key`, `card_number`...) and those that decide who may do what (`role`, `is_admin`,
`permissions`...); the command lists them. They are in no answer of the page's functions either. Name columns with
`--fields` to choose for yourself.

The page and its three server functions [ask for sign-in](auth.md) unless you pass `--public`. Field types are `string`, `text`, `integer`,
`float`, `boolean`, `email`, `date`, `datetime` and `enum(a|b)`.

A table you already have needs an `id` column of whole numbers or text. When the ids are text and the column has no
default, the page gives a new row a UUID. A column that is `NOT NULL` and has a default may stay empty in a new row: the
table fills it in. Saving or deleting a row that is gone meanwhile, or that a trigger refuses, shows an error.

[Lyn Studio](dev.md) has the same as a form: **UI & Generator → CRUD Generator**.

Each migration runs in its own transaction. SQLite and PostgreSQL can roll back `CREATE TABLE`;
MySQL commits DDL statements immediately, so a half-failed MySQL migration needs a manual fix.
Never edit a migration that already ran somewhere: add a new one instead.

### Ship migrations inside the binary

`lyn build` puts the `.sql` files of lyn.json's `migrations` folder into the binary: where there is no such folder beside it, `./app migrate`
and `NewMigrator(conn, "database/migrations")` take them from there. Use this for `.sql` files in another folder, or when you build with `go build`.

**File: `store/migrate.go`** (the `.sql` files sit in `store/migrations/`)

```go
package store

import (
	"context"
	"embed"
	"log"
	"strings"

	"github.com/lynjsx/lyn-go/src/db"
)

// The //go:embed line copies every .sql file into the compiled binary,
// so the binary does not need the migrations folder at run time.
//
//go:embed migrations/*.sql
var migrationFiles embed.FS

// EmbeddedMigrations turns each embedded file into a db.Migration.
// The file name (without .sql) is the migration name, and the text after
// a "-- down" line is the rollback script.
func EmbeddedMigrations() ([]db.Migration, error) {
	entries, err := migrationFiles.ReadDir("migrations")
	if err != nil {
		return nil, err
	}
	var list []db.Migration
	for _, e := range entries {
		body, err := migrationFiles.ReadFile("migrations/" + e.Name())
		if err != nil {
			return nil, err
		}
		up, down, _ := strings.Cut(string(body), "-- down")
		list = append(list, db.Migration{
			Name:    strings.TrimSuffix(e.Name(), ".sql"),
			UpSQL:   strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(up), "-- up")),
			DownSQL: strings.TrimSpace(down),
		})
	}
	return list, nil
}

// MigrateEmbedded applies every pending embedded migration.
func MigrateEmbedded(ctx context.Context, conn *db.Connection) error {
	list, err := EmbeddedMigrations()
	if err != nil {
		return err
	}
	ran, err := db.NewMigrator(conn, "", list...).Migrate(ctx)
	for _, name := range ran {
		log.Printf("migrated: %s", name)
	}
	return err
}
```

Call `store.MigrateEmbedded(ctx, conn)` in `main.go` right after `db.Connect`. It is safe when
several copies of the app start at once: the migration lock makes the others wait.

### Save a setting: insert or update (`Upsert`)

Use this when a row may or may not exist yet and you want "create it, or overwrite it" in one
atomic statement.

**File: `store/settings.go`** (needs a `settings` table whose `name` column is `UNIQUE`)

```go
package store

import (
	"context"
	"fmt"

	"github.com/lynjsx/lyn-go/src/db"
)

// SaveSetting inserts the setting, or updates its value when a row with
// the same name already exists. "name" must have a UNIQUE index.
func SaveSetting(ctx context.Context, name, value string) error {
	_, err := db.Table("settings").Upsert(ctx,
		map[string]any{"name": name, "value": value},
		[]string{"name"}, // the conflict column: which row "already exists"
		nil,              // nil = update every other column (here: value)
	)
	return err
}

// Setting reads one setting, or fallback when it is not saved yet.
func Setting(ctx context.Context, name, fallback string) (string, error) {
	row, err := db.Table("settings").Select("value").WhereEq("name", name).First(ctx)
	if err != nil {
		return "", err
	}
	if row == nil { // First returns (nil, nil) when no row matches
		return fallback, nil
	}
	return fmt.Sprint(row["value"]), nil
}
```

Pass `[]string{}` (empty, not `nil`) as the last argument to mean "insert if missing, otherwise do
nothing".

### Declare relations and load them with the records

**File: `store/relations.go`**

```go
package store

import (
	"context"

	"github.com/lynjsx/lyn-go/src/db"
)

type Author struct {
	ID    int64  `json:"id"`
	Name  string `json:"name"`
	Posts []Post `json:"posts,omitempty"`
}

type Comment struct {
	ID     int64   `json:"id"`
	Body   string  `json:"body"`
	Author *Author `json:"author"` // filled by With
}

type Post struct {
	ID       int64     `json:"id"`
	Title    string    `json:"title"`
	Live     bool      `json:"live"`
	Author   *Author   `json:"author"`
	Comments []Comment `json:"comments"`
	Tags     []Tag     `json:"tags"`
}

type Tag struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

var (
	Authors  = db.NewRepo[Author](nil, "authors")
	Tags     = db.NewRepo[Tag](nil, "tags")
	Comments = db.NewRepo[Comment](nil, "comments").BelongsTo("Author", Authors, "author_id")
	Posts    = db.NewRepo[Post](nil, "posts").
			BelongsTo("Author", Authors, "author_id").
			HasMany("Comments", Comments, "post_id").
			BelongsToMany("Tags", Tags, "post_tags", "post_id", "tag_id")
)

func LatestPosts(ctx context.Context) ([]Post, error) {
	return Posts.With("Author", "Tags", "Comments.Author").
		WhereEq("live", true).
		OrderBy("id", "desc").
		Limit(20).
		All(ctx)
}
```

Each relation costs one query (two through a pivot table), however many posts there are. A related repo's `Hidden` and
`SoftDeletes` apply, and a wrong field name or type panics at start-up.

Two repos that refer to each other can't both be in `var`; add one relation in `init()`:

```go
func init() { Authors.HasMany("Posts", Posts, "author_id") }
```

### Save only what changed

```go
post, err := Posts.Edit(ctx, id) // a 404 error when it isn't there
if err != nil {
	return err
}
post.Value.Title = title
post.Dirty()           // ["title"]
post.IsDirty("live")   // false
post.Original().Title  // the old title
return post.Save(ctx)  // UPDATE posts SET title = ..., updated_at = ...
```

`Save` writes nothing when nothing changed, and leaves what other requests changed in other columns. Changing a column
outside `Fillable` is an error, so set `Posts.Fillable` first.

### Load orders with their items without N+1 queries

Use an eager loader when you show a list of parents (orders) with their children (items). A loop
that queries the items once per order is the [N+1 query](glossary.md#n1-query) problem.

**File: `store/orders.go`**

```go
package store

import (
	"context"

	"github.com/lynjsx/lyn-go/src/db"
)

type Order struct {
	ID       int64       `json:"id"`
	Customer string      `json:"customer"`
	Items    []OrderItem `json:"-"` // filled by the loader below, not by a column
}

type OrderItem struct {
	ID         int64  `json:"id"`
	OrderID    int64  `json:"order_id"`
	SKU        string `json:"sku"`
	Qty        int    `json:"qty"`
	PriceCents int64  `json:"price_cents"`
}

// OrdersWithItems loads every order and all their items with 2 queries in
// total, instead of 1 query for the orders plus 1 more per order ("N+1").
func OrdersWithItems(ctx context.Context) ([]*Order, error) {
	all, err := db.NewRepo[Order](nil, "orders").All(ctx) // query 1
	if err != nil {
		return nil, err
	}
	orders := make([]*Order, len(all))
	for i := range all {
		orders[i] = &all[i] // the loader needs pointers so it can fill Items
	}
	// query 2: SELECT * FROM order_items WHERE order_id IN (1, 2, 3, ...)
	err = db.EagerLoadHasMany(ctx, nil, orders,
		// the key of each parent order
		func(o *Order) int64 { return o.ID },
		// child table, and the column in it that points at the parent
		"order_items", "order_id",
		// read that same column from a decoded child
		func(it OrderItem) int64 { return it.OrderID },
		// attach the children to their parent
		func(o *Order, items []OrderItem) { o.Items = items },
	)
	return orders, err
}
```

`EagerLoadHasOne`, `EagerLoadBelongsTo` (child to its owner, such as item to product) and
`EagerLoadBelongsToMany` (through a pivot table) work the same way; see the
[Reference](#typed-repot--eager-loaders).

### Count, sum and group

**File: `store/totals.go`**

```go
package store

import (
	"context"

	"github.com/lynjsx/lyn-go/src/db"
)

// BusySkus lists products sold more than min times: [{"sku": "A1", "units": 12}, ...]
func BusySkus(ctx context.Context, min int) ([]map[string]any, error) {
	return db.Table("order_items").
		Select("sku", "SUM(qty) AS units").
		GroupBy("sku").
		Having("units", ">", min).
		OrderBy("units", "desc").
		Get(ctx)
}

func Figures(ctx context.Context) (units float64, dearest any, skus []string, err error) {
	if units, err = db.Table("order_items").Sum(ctx, "qty"); err != nil {
		return
	}
	if dearest, err = db.Table("order_items").Max(ctx, "price_cents"); err != nil {
		return
	}
	skus, err = db.PluckAs[string](ctx, db.Table("order_items").OrderBy("sku", "asc"), "sku")
	return
}
```

`Count`, `Sum`, `Avg`, `Min` and `Max` use the query's conditions and joins. `Pluck` returns one column as a list.

### Run a hand-written SQL report

Use `QueryRows` and `Exec` when the query builder can't express what you need (arithmetic in an
aggregate, sub-queries).

**File: `store/report.go`**

```go
package store

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/lynjsx/lyn-go/src/db"
)

type SkuTotal struct {
	SKU   string
	Units int64
	Cents int64
}

// TopSellers runs hand-written SQL. Values go in as arguments, never by
// building the string with + or fmt.Sprintf, so user input cannot inject SQL.
// "?" is the SQLite/MySQL placeholder; Postgres uses $1, $2 and SQL Server @p1, @p2.
func TopSellers(ctx context.Context, since time.Time, limit int) ([]SkuTotal, error) {
	rows, err := db.Default().QueryRows(ctx, `
		SELECT i.sku AS sku, SUM(i.qty) AS units, SUM(i.qty * i.price_cents) AS cents
		FROM order_items i
		JOIN orders o ON o.id = i.order_id
		WHERE o.created_at >= ?
		GROUP BY i.sku
		ORDER BY cents DESC
		LIMIT ?`, since.UTC().Format(time.RFC3339), limit)
	if err != nil {
		return nil, err
	}
	out := make([]SkuTotal, 0, len(rows))
	for _, r := range rows {
		out = append(out, SkuTotal{
			SKU:   fmt.Sprint(r["sku"]),
			Units: asInt64(r["units"]),
			Cents: asInt64(r["cents"]),
		})
	}
	return out, nil
}

// asInt64 reads a whole number from a row. Drivers differ (int64, or text
// for some MySQL setups), so parse the printed form.
func asInt64(v any) int64 {
	n, _ := strconv.ParseInt(fmt.Sprint(v), 10, 64)
	return n
}
```

Give every computed column an alias (`AS units`): the alias becomes the map key.

### Test database code with a fresh database and seed data

Use this in `_test.go` files: every test gets its own empty SQLite file, so tests never see each
other's rows.

**File: `store/store_test.go`** (run with `lyn test ./...`)

```go
package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/src/db"
	_ "modernc.org/sqlite"
)

// openTestDB gives every test its own empty database file, deleted afterwards.
func openTestDB(t *testing.T) *db.Connection {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.db") // t.TempDir is removed when the test ends
	conn, err := db.Connect("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.DB.Close() })
	if err := MigrateEmbedded(context.Background(), conn); err != nil {
		t.Fatal(err)
	}
	return conn
}

func TestOrdersWithItems(t *testing.T) {
	ctx := context.Background()
	conn := openTestDB(t)

	// A seeder fills tables with known rows. Each seeder runs in its own transaction.
	err := conn.Seed(ctx, db.SeederFunc{
		SeederName: "demo orders",
		Fn: func(ctx context.Context, c *db.Connection) error {
			now := time.Now().UTC().Format(time.RFC3339)
			res, err := c.Table("orders").Insert(ctx, map[string]any{"customer": "Ada", "created_at": now})
			if err != nil {
				return err
			}
			orderID, _ := res.LastInsertId()
			_, err = c.Table("order_items").Insert(ctx, map[string]any{
				"order_id": orderID, "sku": "TEA-1", "qty": 2, "price_cents": 450,
			})
			return err
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	orders, err := OrdersWithItems(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(orders) != 1 || len(orders[0].Items) != 1 || orders[0].Items[0].SKU != "TEA-1" {
		t.Fatalf("unexpected orders: %+v", orders)
	}
}
```

`db.Connect` replaces the default connection, so tests that use `db.Default()` must not run in
parallel (`t.Parallel()`). To count queries, call `conn.ClearQueryLog()` before the code under test
and read `len(conn.QueryLog())` after it.

## Common mistakes

| Symptom | Cause | Fix |
|---|---|---|
| `sql: unknown driver "sqlite" (forgotten import?)` | No driver is imported. | `go get modernc.org/sqlite` and add `_ "modernc.org/sqlite"` to `main.go`. |
| `database connection is nil` | `db.Table(...)` / `db.Default()` ran before `db.Connect`, or you connected with a name (`db.Connect(d, dsn, "reports")`) and then used the default. | Connect in `main()` before the app starts; use `db.Get("reports").Table(...)` for named connections. |
| `Repo.Create` fails with `no such column: created_at` | `NewRepo` turns `Timestamps` on by default. | Add `t.Timestamps()` to the table, or set `repo.Timestamps = false`. |
| `ErrMassAssignment` from `Repo.Create`/`Update` | Mass assignment is deny-by-default. | Set `repo.Fillable` (columns users may set), or `repo.Guarded`, or `repo.Unguarded = true`. |
| A query inside `Transaction` is not rolled back | It used the outer `ctx`, or a different `Connection`. | Pass the callback's `tx` context to every query, on the same `conn`. |
| `database is locked` (SQLite) | One writer waited longer than 5 seconds for another, or read first and then wrote in one transaction. (The wait is Lyn's for connections that `db.Connect`, `db.Register` or lyn.json's `database` opens; a `*sql.DB` of your own needs it in its DSN.) | For a longer wait, put `_pragma=busy_timeout(15000)` in the DSN; call `EnableWAL`, and use `TxOptions{Immediate: true}` for read-then-write transactions. |
| "no such table" in tests that use `file::memory:` | Each pooled connection opens its **own** empty in-memory database. | Use a file in `t.TempDir()` (see the test use case), or call `conn.DB.SetMaxOpenConns(1)`. |
| Foreign keys are not enforced on SQLite | SQLite turns them on per connection. Lyn does so for every connection that `db.Connect`, `db.Register` or lyn.json's `database` opens, not for a `*sql.DB` of your own (`db.RegisterDB`). | With a `*sql.DB` of your own, put `_pragma=foreign_keys(1)` in the DSN. |
| Old data after a backup was put back (SQLite) | `cp` writes into the file that the app has open, and its log (`app.sqlite-wal`) wins. | Copy the backup next to the database first and `mv` it over: the running app and its workers read the new file from the next statement on. (With a write-ahead log, a small file `app.sqlite-lyn` says which file the log belongs to, so that it isn't played into the backup. It needs no backup itself.) Do it while no long write runs: one that still works in the old file for more than a moment can make a write to the new one fail (`disk I/O error`). |
| `db: the database file was replaced during the transaction` | What the transaction wrote is in the old file. | Run it again (`errors.Is(err, db.ErrDatabaseReplaced)`). |
| `Migrate` returns no names and the tables don't exist | The migrations folder path is wrong. A missing folder is not an error. | Use a path that is correct from the working directory, or embed the files (see [Ship migrations inside the binary](#ship-migrations-inside-the-binary)). |
| `WhereEq("a", 1).OrWhere("b", "=", 2).WhereEq("c", 3)` returns too many rows | The builder writes `a = ? OR b = ? AND c = ?` with no parentheses, and SQL evaluates `AND` before `OR`. | Use `WhereIn` for "one of these values", or write the condition in `QueryRows` with explicit parentheses. |
| `invalid SQL identifier "..."` | Table and column names must be letters, digits and `_` (one optional `table.` prefix). | Never pass user input as a column name (for example a "sort by" query value); map it through an allow-list such as `map[string]string{"name": "name", "price": "price"}` first. |
| Raw SQL with `$1` fails on SQLite, or `?` fails on Postgres | Placeholder style depends on the database. | The query builder handles this for you; in `QueryRows`/`Exec`, use `?` (SQLite/MySQL), `$1` (Postgres) or `@p1` (SQL Server). |
| `Update` or `Delete` changed every row | No `Where` was added. | Always start with `WhereEq("id", id)` (or another condition) before `Update`/`Delete`. |

## FAQ

**Do I have to use the query builder?** No. `conn.QueryRows` and `conn.Exec` take any SQL. You can
also use `conn.DB`, the plain `*sql.DB`, with any library that accepts one.

**Where do I open the connection?** Once, in `main()`, before `app.MustRun()`. Don't open a
connection per request: `*sql.DB` is already a pool and is safe to share between goroutines.

**How do I use two databases?** Give the second one a name: `db.Connect("pgx", dsn, "analytics")`,
then `db.Get("analytics").Table("events")`. Lyn Studio's **Database** tab can show either.

**How do I see the SQL that ran?** Under `lyn serve`, open [Lyn Studio](glossary.md#studio)
(`/_lyn/studio`): the profiler shows the queries of each request and their times. In code, `conn.QueryLog()` returns the
last 200 statements. Bound values are shown as `"<string>"` unless you set `conn.LogBindings = true`
(local debugging only; Studio still hides those of columns such as `password`). To run migrations from Studio, set `studio.Migrator = migrator` on the value
returned by `dev.NewStudio(".", app)`.

**Should I use SQLite in production?** SQLite works well for one server with moderate write
traffic. It is a file on one machine, so it does not work when several servers must share data;
use PostgreSQL or MySQL for that.

**Does `src/db` load relations or group conditions for me?** Yes: `Repo.With` loads
[declared relations](#declare-relations-and-load-them-with-the-records), and `WhereGroup` puts `(a OR b)` in
parentheses. Use `QueryRows` for anything more complex.

## Reference

### Dialects & key types

```go
type Dialect string

const (
    DialectSQLite    Dialect = "sqlite"
    DialectPostgres  Dialect = "postgres"
    DialectMySQL     Dialect = "mysql"
    DialectSQLServer Dialect = "sqlsrv"
)

type Connection struct {
    DB          *sql.DB // the underlying pool
    Dialect     Dialect
    Name        string
    LogBindings bool // keep plaintext bound args in the query log/hooks (default false)
    // unexported fields
}

type QueryLogEntry struct {
    SQL        string    `json:"sql"`
    Args       []any     `json:"args,omitempty"`
    DurationMs float64   `json:"durationMs"`
    Error      string    `json:"error,omitempty"`
    Timestamp  time.Time `json:"timestamp"`
}

type TxOptions struct {
    Immediate bool // SQLite: starts top-level tx with BEGIN IMMEDIATE on a pinned connection
}

type ReadEvent struct {
    Table string
    Where map[string]any
}

type WriteEvent struct {
    Table  string
    Action string // "insert", "upsert", "update" or "delete"
    ID     any
    Values map[string]any
}
```

### Connections, hooks & transactions

```go
func Connect(driver, dsn string, name ...string) (*Connection, error) // opens the pool & registers it (name defaults to "default")
func Register(driver, dsn string, name ...string) // lazy: opens on first Get/Default call
func IsConnected(name ...string) bool             // checks without triggering lazy open
func RegisterDB(driver string, sqlDB *sql.DB, name ...string) *Connection
func Default() *Connection        // nil when nothing is registered
func Connections() []ConnectionInfo // Name and Driver of every registered connection, the default one first; opens none
func Get(name string) *Connection // nil when not registered, or when a lazy sql.Open fails

// Global zero-allocation atomic read/write hooks (used by src/live)
func SetReadHook(fn func(ctx context.Context, ev ReadEvent))
func SetWriteHook(fn func(ctx context.Context, ev WriteEvent))

func (c *Connection) EnableWAL(ctx context.Context) error // SQLite WAL + synchronous=NORMAL; no-op elsewhere
func (c *Connection) Table(name string) *Query
func (c *Connection) Exec(ctx context.Context, query string, args ...any) (sql.Result, error)
func (c *Connection) QueryRows(ctx context.Context, query string, args ...any) ([]map[string]any, error) // []byte values become string
func (c *Connection) Transaction(ctx context.Context, fn func(ctx context.Context) error) error // supports nested SAVEPOINTs / SAVE TRANSACTION
func (c *Connection) TransactionWithOptions(ctx context.Context, opts TxOptions, fn func(ctx context.Context) error) error
func (c *Connection) CreateTable(ctx context.Context, name string, build func(t *TableBlueprint)) error
func (c *Connection) DropTableIfExists(ctx context.Context, name string) error
func (c *Connection) QuoteIdent(ident string) (string, error) // a plain identifier (table, or table.column), quoted; an error for anything else
func (c *Connection) QuoteName(name string) string            // the exact name of a table or column the database gave you, whatever characters it has
func (c *Connection) InTransaction(ctx context.Context) bool
func (c *Connection) AfterCommit(ctx context.Context, fn func(ctx context.Context)) // after the outermost COMMIT; dropped on rollback
func (c *Connection) OnQuery(fn func(QueryLogEntry))                      // single legacy slot
func (c *Connection) AddQueryHook(fn func(QueryLogEntry)) (remove func()) // additive, preferred
func (c *Connection) QueryLog() []QueryLogEntry
func (c *Connection) ClearQueryLog()
func (c *Connection) Tables(ctx context.Context) ([]string, error)
func (c *Connection) Columns(ctx context.Context, table string) ([]ColumnInfo, error) // none when there is no such table
func (c *Connection) ReadTable(ctx context.Context, table string, read func() error) (ok bool, err error) // runs read; ok is false, without an error, when there is no such table
func (c *Connection) TimeValue(t time.Time) string // a time as this database's timestamp columns want it, in UTC
func (c *Connection) Seed(ctx context.Context, seeders ...Seeder) error
func RedactArgs(args []any) []any
func SplitSQL(script string, d Dialect) []string
```

On SQLite, `Connect` and `Register` turn foreign keys on for every connection of a file. `RegisterDB` runs
`PRAGMA foreign_keys = ON` once, which reaches one pooled connection of your `*sql.DB`: put `_pragma=foreign_keys(1)`
in its DSN. `EnableWAL`'s `synchronous=NORMAL` reaches one connection too: put `_pragma=synchronous(NORMAL)` in the DSN if
you want it everywhere.

#### Transactions

- `fn` returning an error, panicking or calling `runtime.Goexit` rolls the transaction (or savepoint)
  back; panics are re-raised after the rollback. With `Immediate: true` a failed `COMMIT` is rolled
  back, and a pinned connection whose `ROLLBACK` fails is discarded instead of being returned to the pool.
- A transaction context belongs to the `Connection` that opened it (or another `Connection` wrapping
  the same `*sql.DB`). Passing it to an unrelated connection runs that query outside the transaction
  on that connection, and `other.Transaction(txCtx, ...)` opens a real transaction on `other`; both
  transactions stay reachable from the inner context.
- `conn.AfterCommit(ctx, fn)` holds `fn` until the outermost `COMMIT` of `conn`'s transaction in `ctx`
  (with `BEGIN`, `BEGIN IMMEDIATE` or savepoints), then runs it with the context the transaction began
  with. A rollback, or a rolled-back savepoint `fn` was registered in, drops it. Outside a transaction
  it runs at once. Query-builder writes reach the `SetWriteHook` hook (and so Live) the same way.

#### Query log & hooks

The in-memory query log (last 200 statements) and every hook receive **redacted** bound arguments by
default: each value becomes a type placeholder such as `"<string>"`, `"<int64>"` or `"<nil>"`, so
passwords, tokens and PII are never retained or forwarded to Studio/trace exporters. Set
`conn.LogBindings = true` (local debugging only, before concurrent use) to keep plaintext copies.

`OnQuery` is a single slot kept for compatibility; `AddQueryHook` registers any number of listeners
(Studio profiler, tracing, metrics) and returns a remover. `trace.InstrumentAll` uses `AddQueryHook`.

### Fluent query builder

```go
func Table(name string) *Query // uses Default()
func (q *Query) Select(cols ...string) *Query
func (q *Query) Where(col, op string, val any) *Query // op: = != <> < <= > >= LIKE, NOT LIKE, ILIKE
func (q *Query) WhereEq(col string, val any) *Query
func (q *Query) OrWhere(col, op string, val any) *Query
func (q *Query) WhereIn(col string, vals []any) *Query // empty vals → matches nothing (1 = 0)
func (q *Query) WhereNull(col string) *Query
func (q *Query) WhereNotNull(col string) *Query
func (q *Query) WhereGroup(fn func(q *Query) *Query) *Query // its conditions, in parentheses
func (q *Query) Join(table, left, right string) *Query // INNER JOIN table ON left = right
func (q *Query) LeftJoin(table, left, right string) *Query
func (q *Query) GroupBy(cols ...string) *Query
func (q *Query) Having(col, op string, val any) *Query // an aggregate, its alias, or a grouped column
func (q *Query) OrderBy(col, dir string) *Query // dir "DESC"; anything else = ASC
func (q *Query) Limit(n int) *Query
func (q *Query) Offset(n int) *Query
func (q *Query) LockForUpdate() *Query // FOR UPDATE (Postgres/MySQL) / WITH (UPDLOCK, ROWLOCK) (SQL Server); ignored on SQLite
func (q *Query) ToSelectSQL() (string, []any, error)
func (q *Query) Get(ctx context.Context) ([]map[string]any, error)
func (q *Query) First(ctx context.Context) (map[string]any, error) // (nil, nil) when no row matches
func (q *Query) Count(ctx context.Context) (int64, error)          // rows, with Join; groups, with GroupBy; ignores Limit
func (q *Query) Sum(ctx context.Context, col string) (float64, error) // 0 when nothing matches; also Avg
func (q *Query) Max(ctx context.Context, col string) (any, error)     // nil when nothing matches; also Min
func (q *Query) Pluck(ctx context.Context, col string) ([]any, error)
func PluckAs[T any](ctx context.Context, q *Query, col string) ([]T, error)
func (q *Query) Insert(ctx context.Context, values map[string]any) (sql.Result, error)
func (q *Query) Upsert(ctx context.Context, values map[string]any, conflictCols []string, updateCols []string) (sql.Result, error)
func (q *Query) Update(ctx context.Context, values map[string]any) (sql.Result, error)
func (q *Query) Delete(ctx context.Context) (sql.Result, error)
```

- Every method returns a new `*Query`; the original never changes, so a base query can be reused.
- Table and column names are validated (`[A-Za-z_][A-Za-z0-9_]*`, optionally `table.col`) and
  quoted; values are always bound arguments. An operator outside the list above is an error.
- Conditions are joined left to right with `AND`/`OR` and no parentheses; `WhereGroup` adds them.
- `Update` and `Delete` change every row that the conditions match. After `Join`, `GroupBy`, `Having`, `Limit` or
  `Offset` they return an error and change nothing: read the ids first, then `WhereIn("id", ids)`.
- `Select` also takes `COUNT(*) AS n` and `SUM|AVG|MIN|MAX|COUNT(col) AS alias`; other expressions are errors.
- `Update` and `Delete` with no `Where` affect **every row** of the table.
- `Upsert` emits `ON CONFLICT (...) DO UPDATE SET ...` (or `DO NOTHING` when `updateCols` is empty `[]string{}`) on SQLite/Postgres, `ON DUPLICATE KEY UPDATE` on MySQL, and `MERGE INTO ... WITH (HOLDLOCK)` on SQL Server. Passing `updateCols == nil` updates all non-conflict columns.
- `DialectSQLServer` (`sqlsrv` / `mssql` / `sqlserver`) uses `[ident]` quoting, `@p1` placeholders, `TOP N` / `OFFSET ... FETCH NEXT`, `WITH (UPDLOCK, ROWLOCK)`, and `SAVE TRANSACTION` / `ROLLBACK TRANSACTION`.

### Typed `Repo[T]` & eager loaders

```go
type Repo[T any] struct {
    Conn        *Connection // nil = Default() at call time
    TableName   string
    PrimaryKey  string   // NewRepo sets "id"
    Fillable    []string // only these columns are mass-assignable
    Guarded     []string // never assignable ("*" = none); everything else allowed when Fillable is empty
    Unguarded   bool     // explicit opt-out: allow every column except the primary key
    Hidden      []string // columns removed before decoding into T
    Timestamps  bool     // NewRepo sets true: Create fills created_at/updated_at, Update fills updated_at (conn.TimeValue)
    SoftDeletes bool     // Delete sets deleted_at; All/Find/Update skip rows whose deleted_at is set
}
var ErrMassAssignment error
func NewRepo[T any](conn *Connection, table string) *Repo[T]
func (r *Repo[T]) All(ctx context.Context) ([]T, error)
func (r *Repo[T]) Find(ctx context.Context, id any) (T, bool, error)
func (r *Repo[T]) FindOrFail(ctx context.Context, id any) (T, error) // HTTP 404 *lyn.RpcError
func (r *Repo[T]) Create(ctx context.Context, attrs map[string]any) (int64, error) // returns LastInsertId
func (r *Repo[T]) Update(ctx context.Context, id any, attrs map[string]any) error
func (r *Repo[T]) Delete(ctx context.Context, id any) error
func (r *Repo[T]) Restore(ctx context.Context, id any) error

// Relations: field is the field of T they fill; the keys are column names
func (r *Repo[T]) HasMany(field string, related Related, foreignKey string) *Repo[T]
func (r *Repo[T]) HasOne(field string, related Related, foreignKey string) *Repo[T]
func (r *Repo[T]) BelongsTo(field string, related Related, foreignKey string) *Repo[T]
func (r *Repo[T]) BelongsToMany(field string, related Related, pivot, foreignKey, relatedKey string) *Repo[T]

// Typed queries: With, Where, WhereEq, WhereIn, WhereGroup, OrderBy, Limit, Offset; then All, First, Find, Count
func (r *Repo[T]) Query() *RepoQuery[T]
func (r *Repo[T]) With(relations ...string) *RepoQuery[T] // "Comments", "Comments.Author"

// Dirty tracking: a *Tracked[T] has Value, Dirty, IsDirty, Original and Save
func (r *Repo[T]) Edit(ctx context.Context, id any) (*Tracked[T], error) // HTTP 404 *lyn.RpcError
```

- Mass assignment is deny-by-default: `Create`/`Update` return `ErrMassAssignment` when neither
  `Fillable` nor `Guarded` is set and `Unguarded` is false. The primary key is always stripped from
  `attrs`, and `Guarded` also applies on top of `Fillable`.
- Rows are decoded into `T` through its `json` tags, which must match the column names. Booleans stored as `0`/`1`,
  decimals and times a driver returns as text, and JSON columns fit `bool`, number, `time.Time` and struct fields.
  A `[]byte` field gets the bytes of a binary column (`BLOB`, `BYTEA`) as they are.
- `Create` returns the driver's `LastInsertId`. PostgreSQL drivers don't support it, so there the
  returned id is `0`; read the row back by another unique column.

Batch relation loaders (each runs one `WHERE key IN (...)` query; `conn == nil` uses `Default()`):

```go
func EagerLoadHasMany[P, C any, K comparable](ctx context.Context, conn *Connection,
    parents []*P, parentKey func(*P) K,
    childTable, foreignKey string, childFK func(C) K,
    assign func(*P, []C)) error

func EagerLoadHasOne[P, C any, K comparable](ctx context.Context, conn *Connection,
    parents []*P, parentKey func(*P) K,
    childTable, foreignKey string, childFK func(C) K,
    assign func(*P, *C)) error

func EagerLoadBelongsTo[C, O any, K comparable](ctx context.Context, conn *Connection,
    children []*C, foreignKey func(*C) K,
    ownerTable, ownerKeyCol string, ownerKey func(O) K,
    assign func(*C, *O)) error

func EagerLoadBelongsToMany[P, R any, PK, RK comparable](ctx context.Context, conn *Connection,
    parents []*P, parentKey func(*P) PK,
    pivotTable, pivotParentCol, pivotRelatedCol string,
    relatedTable, relatedKeyCol string, relatedKey func(R) RK,
    parsePK func(any) PK, parseRK func(any) RK, // convert raw pivot column values
    assign func(*P, []R)) error // two queries: the pivot table, then the related table
```

### Migrations & seeders

```go
type Migration struct {
    Name    string
    Up      func(ctx context.Context, c *Connection) error
    Down    func(ctx context.Context, c *Connection) error
    UpSQL   string // used when Up is nil
    DownSQL string // used when Down is nil
}
type MigrationStatus struct {
    Name    string `json:"name"`
    Applied bool   `json:"applied"`
    Batch   int    `json:"batch,omitempty"`
}
type Migrator struct {
    Conn        *Connection
    Dir         string // folder of *.sql files with "-- up" / "-- down" sections; a missing folder means no files
    Migrations  []Migration
    LockWait    time.Duration // wait for another migrator's lock (default 60s; <0 = fail fast)
    LockTTL     time.Duration // lock lease, renewed every TTL/3 while running (default 10m)
    DisableLock bool
}
var ErrMigrationLocked error
func NewMigrator(conn *Connection, dir string, codeMigrations ...Migration) *Migrator
func (m *Migrator) Migrate(ctx context.Context) ([]string, error)            // all pending ones, as one batch
func (m *Migrator) Rollback(ctx context.Context, steps int) ([]string, error) // the last `steps` batches (<= 0 means 1)
func (m *Migrator) Status(ctx context.Context) ([]MigrationStatus, error)
func RegisterMigrations(ms ...Migration)            // for lyn migrate and DefaultMigrator
func DefaultMigrator(conn *Connection) *Migrator    // what lyn migrate runs: MigrationsDir and the registered ones
var MigrationsDir = "database/migrations"

type Seeder interface {
    Name() string
    Run(ctx context.Context, conn *Connection) error
}
type SeederFunc struct {
    SeederName string
    Fn         func(ctx context.Context, conn *Connection) error
}
```

- Code migrations and `.sql` files are merged and run in **name order**; each runs in its own
  transaction and is recorded in `_lyn_migrations`.
- `conn.Seed(ctx, seeders...)` runs each seeder in its own transaction and stops at the first error
  (`seeder <name> failed: ...`).
- `UpSQL`/`DownSQL` scripts are split with `SplitSQL`, which ignores `;` inside string literals,
  quoted identifiers, comments, Postgres `$$`/`$tag$` bodies and `BEGIN ... END` bodies of
  `CREATE TRIGGER/PROCEDURE/FUNCTION/EVENT` (client directives such as MySQL `DELIMITER` or SQL
  Server `GO` are not supported).
- `Migrate` and `Rollback` take a cross-process lock (row `migrate` in `_lyn_migration_lock`, with an
  owner and an expiry) so concurrent deploys never run the same migration twice; a crashed holder's
  lock expires after `LockTTL`. Waiting longer than `LockWait` fails with `ErrMigrationLocked`.
- `CreateTable` (`CREATE TABLE/INDEX IF NOT EXISTS`) is safe to run from several processes at once: a
  statement that loses the race (Postgres reports a `pg_type`/`pg_class` unique violation, SQL Server
  "object already exists") is retried once, and the retry is a no-op. On MySQL/MariaDB, indexes are
  created with a plain `CREATE INDEX` after an `information_schema.statistics` check (MySQL 8 has no
  `CREATE INDEX IF NOT EXISTS`), and a failed create is accepted when the index exists afterwards.
- `_lyn_migrations.ran_at` is written as RFC 3339 text on SQLite and as a UTC `YYYY-MM-DD HH:MM:SS`
  literal on Postgres, MySQL/MariaDB and SQL Server (MariaDB strict mode rejects RFC 3339's `T`/`Z`).

The migration lock, `CreateTable`, `Upsert`, `LockForUpdate` and savepoints are exercised against real
PostgreSQL and MySQL/MariaDB servers by the integration suite in [`integration/`](../integration/README.md)
(a separate module, skipped unless `LYN_TEST_POSTGRES_DSN` / `LYN_TEST_MYSQL_DSN` are set).

### Schema builder (`TableBlueprint`)

| Helper | SQLite | PostgreSQL | MySQL | SQL Server |
|---|---|---|---|---|
| `ID(name...)` (default `id`) | `INTEGER PRIMARY KEY AUTOINCREMENT` | `BIGSERIAL PRIMARY KEY` | `BIGINT AUTO_INCREMENT PRIMARY KEY` | `BIGINT IDENTITY(1,1) PRIMARY KEY` |
| `String(name, length...)` (default 255) | `TEXT` | `VARCHAR(n)` | `VARCHAR(n)` | `NVARCHAR(n)` |
| `Text(name)` | `TEXT` | `TEXT` | `TEXT` | `NVARCHAR(MAX)` |
| `Integer(name)` | `INTEGER` | `INTEGER` | `INTEGER` | `INTEGER` |
| `BigInteger(name)` | `INTEGER` | `BIGINT` | `BIGINT` | `BIGINT` |
| `Float(name)` | `REAL` | `DOUBLE PRECISION` | `REAL` | `FLOAT` |
| `Boolean(name)` | `INTEGER` | `BOOLEAN` | `BOOLEAN` | `BIT` |
| `Decimal(name, p, s)` | `NUMERIC` | `DECIMAL(p, s)` | `DECIMAL(p, s)` | `DECIMAL(p, s)` |
| `Date(name)` | `TEXT` | `DATE` | `DATE` | `DATE` |
| `JSON(name)` | `TEXT` | `JSONB` | `JSON` | `NVARCHAR(MAX)` |
| `Enum(name, values...)` | `TEXT` + `CHECK` | `VARCHAR(255)` + `CHECK` | `VARCHAR(255)` + `CHECK` | `NVARCHAR(255)` + `CHECK` |
| `ForeignID(name, table)`, `Foreign(col, table, refCol)`; `.OnDelete(action)` | `FOREIGN KEY` | `FOREIGN KEY` | `FOREIGN KEY` | `FOREIGN KEY` |
| `Timestamp(name)` | `TEXT` | `TIMESTAMP` | `TIMESTAMP` | `DATETIME2` |

`Timestamps()` adds nullable `created_at` and `updated_at`; `SoftDeletes()` adds a nullable
`deleted_at`; `Index(cols...)` adds an index named `idx_<table>_<col1>_<col2>`.

Columns are `NOT NULL` unless you call `SetNullable()`. The other `ColumnDef` modifiers are
`SetUnique()` and `SetDefault(sqlExpr)`. The default is inserted as SQL text, so a string default
needs its own quotes: `SetDefault("0")`, `SetDefault("'draft'")`.
