# UI Kit: ready-made components (`lyn ui:*`)

Lyn-Go ships five ready-made components: **DataTable**, **Pagination**, **Modal**, **VirtualList** and **CrudPanel**. Each one is a single `.lyng` file. `lyn ui:add` copies it into your project's `ui/components/` folder, and from then on the file is **yours**: restyle it, add props, change what a button does. Lyn never updates your copy behind your back, and your changes never affect other projects.

Use the kit when you want a working table, pager, dialog or list in a few minutes and are happy to start from someone else's markup. For your own components in general (props, state, children), see [components.md](components.md). The Go API behind the commands is in [ui.md](ui.md#shareable-ui-kit--remote-registry).

> **Privacy: island data is sent to the browser.** DataTable, VirtualList, CrudPanel and Modal are [islands](glossary.md#island): they keep working in the browser after the page loads. To do that, Lyn sends the island's props (the data you pass in) to the browser inside the page. Anyone can read them with "View source", **including map keys and struct fields you don't show in a column**. Put only what the visitor may see into `rows` or `initial`: select the columns you show, never pass a whole `users` table with password hashes or private notes.

**Contents:** [The `lyn ui:*` commands](#the-lyn-ui-commands) · [Using a kit component on a page](#using-a-kit-component-on-a-page) · [Which component should I use?](#which-component-should-i-use) · [The example database](#the-example-database) · [DataTable](#datatable) · [Pagination](#pagination) · [Modal](#modal) · [VirtualList](#virtuallist) · [CrudPanel](#crudpanel) · [Sharing your own components (`.lyn-ui.json`)](#sharing-your-own-components-lyn-uijson) · [Common mistakes](#common-mistakes)

## The `lyn ui:*` commands

Run these in your project root, the folder that holds `lyn.json` and `go.mod`:

```bash
lyn ui:list                          # show the catalog
lyn ui:add DataTable                 # copy it to ui/components/data_table.lyng
lyn ui:add VirtualList ../other-app  # copy into another project folder
lyn ui:add Modal --force             # replace your copy with the kit's version
lyn ui:export ui/components/status_badge.lyng ../status_badge.lyn-ui.json   # package your own component
lyn ui:install ../status_badge.lyn-ui.json                                  # install a package (also takes a dir and --force)
```

- The component name is case-insensitive (`lyn ui:add virtuallist` works). The file name is the snake_case form: `VirtualList` becomes `ui/components/virtual_list.lyng`.
- Every command compiles the component first and refuses to write a file that doesn't compile.
- `ui:add` and `ui:install` **never overwrite** an existing file, because it may hold your edits. They stop with `already exists (use --force to overwrite it)`. Commit or save your changes, then add `--force` to take the kit's version.
- `[dir]` is the project folder and defaults to `.`. If you run the command in the wrong folder, it creates a new `ui/components/` there.

## Using a kit component on a page

After `lyn ui:add`, the component lives in the Go package `components` (folder `ui/components/`). Any page uses it by its name, as in its own package. Lyn finds the package and imports it:

```go
<DataTable columns={columns} rows={rows} pageSize={10} />
```

- Types that come with a component are Go types of the package `components`, so for them the page imports it and writes the package name: `components.TableColumn`, `components.VirtualColumn`, `components.CrudRecord`.
- **The import path starts with your module name**, the first line of `go.mod`. `lyn new app` gives `module app`, so the path is `"app/ui/components"`. If your `go.mod` says `module my-shop`, write `"my-shop/ui/components"`. Every example below uses `app`.
- When two packages of the app have a component of the same name, `lyn check` asks which one you mean. Write it with the package name: `<components.DataTable ... />`.
- Props are written like HTML attributes. Wrap Go values in `{ }`; a plain string can use quotes: `<Modal title="Edit" triggerLabel={label}>`. Prop names are the Go parameter names (camelCase: `pageSize`, `rowHeight`).
- A prop is required unless the component lists it in a `//lyn:optional` comment. Leaving out a required prop is an error from `lyn check` (`<DataTable> is missing required prop "pageSize"`). Optional props you leave out get Go's zero value (`0`, `""`), and the component replaces that zero with its default.

## Which component should I use?

| You want to ... | Use | Why |
|---|---|---|
| Show up to a few thousand rows with instant search and paging | `DataTable` | Searches and pages in the browser, no server round trips |
| Page through a big or growing table (posts, orders) | `Pagination` with `baseURL` + your own query | The database returns one page at a time; the bar renders `?page=` links |
| Show thousands of rows in one scrolling list (logs, events) | `VirtualList` | Draws only the ~20 rows on screen, so scrolling stays smooth |
| Show a form or details on top of the page | `Modal` | Opens and closes in the browser; your form goes inside as children |
| Add, edit and delete rows in a prototype | `CrudPanel` | Works immediately, in browser memory |
| Add, edit and delete rows of a real table | `CrudPanel` copied and wired to server functions ([below](#save-crudpanel-changes-to-the-database)) | Keeps the data in your database |
| A whole page to edit a table, behind sign-in | `lyn make:crud Task` ([db.md](db.md#make-a-page-to-edit-a-table-lyn-makecrud)) | Writes the page, its server functions and the migration |

| Component | Version | Kind | What it does |
|---|---|---|---|
| `DataTable` | 1.1.0 | [Island](glossary.md#island) | Search box (matches any shown column), per-page selector (10, 25, 50 and your `pageSize`), Prev/Next paging |
| `Pagination` | 1.1.0 | Island | "Showing 21–40 of 235" summary and First/Prev/Next/Last. With `baseURL` they are links (`/posts?page=3`); without it they are buttons that only change the bar |
| `Modal` | 1.1.0 | Island | A button that opens an accessible dialog (`role="dialog"`) over the page, with any markup inside. Stacks correctly with [`lyn.ZIndexNext`](ui.md#open-a-dialog-on-top-of-another-dialog) |
| `VirtualList` | 1.0.0 | Island | Scrolling list that renders only the rows in view plus a few extra; filter box; click to highlight a row |
| `CrudPanel` | 1.0.1 | Island | Search, an inline Add/Edit form and Delete buttons, kept in browser memory |

All five are first rendered on the server ([SSR](glossary.md#ssr)), so the page shows content before any JavaScript runs. The browser then [hydrates](glossary.md#hydration) them: it attaches the [event handlers](glossary.md#event-handler) and [state](glossary.md#reactive-state).

## The example database

The DataTable, Pagination and CrudPanel examples read SQLite tables. This `main.go` creates them and adds sample rows the first time the app starts. It follows [db.md](db.md); install the driver first with `go get modernc.org/sqlite`. The other examples need no database.

**File: `main.go`**

```go
package main

import (
	"context"
	"fmt"
	"log"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/config"
	"github.com/lynjsx/lyn-go/src/db"
	"github.com/lynjsx/lyn-go/src/dev"
	_ "modernc.org/sqlite" // registers the "sqlite" driver
)

func main() {
	_ = config.LoadEnv(".env")
	if err := openDatabase("file:app.db?_pragma=busy_timeout(5000)"); err != nil {
		log.Fatal(err)
	}

	app := lyn.FromConfig("lyn.json")
	if app.Hot {
		dev.NewStudio(".", app)
	}
	app.MustRun()
}

// openDatabase connects to SQLite, creates the example tables once and fills them with sample rows.
func openDatabase(dsn string) error {
	ctx := context.Background()
	conn, err := db.Connect("sqlite", dsn)
	if err != nil {
		return err
	}

	// Create the example tables once.
	migrator := db.NewMigrator(conn, "", db.Migration{
		Name: "001_create_example_tables",
		Up: func(ctx context.Context, c *db.Connection) error {
			if err := c.CreateTable(ctx, "orders", func(t *db.TableBlueprint) {
				t.ID()
				t.String("customer")
				t.Float("total")
				t.String("status")
			}); err != nil {
				return err
			}
			if err := c.CreateTable(ctx, "posts", func(t *db.TableBlueprint) {
				t.ID()
				t.String("title")
			}); err != nil {
				return err
			}
			return c.CreateTable(ctx, "contacts", func(t *db.TableBlueprint) {
				t.ID()
				t.String("name")
				t.String("note")
			})
		},
	})
	if _, err := migrator.Migrate(ctx); err != nil {
		return err
	}

	// Add sample rows the first time the app starts.
	if n, _ := db.Table("orders").Count(ctx); n == 0 {
		customers := []string{"Ana Cruz", "Ben Ito", "Chloe Ng", "Dev Patel"}
		statuses := []string{"paid", "pending", "cancelled"}
		for i := 1; i <= 60; i++ {
			_, err := db.Table("orders").Insert(ctx, map[string]any{
				"customer": customers[i%len(customers)],
				"total":    float64(i*7%200) + 0.99,
				"status":   statuses[i%len(statuses)],
			})
			if err != nil {
				return err
			}
		}
		for i := 1; i <= 235; i++ {
			if _, err := db.Table("posts").Insert(ctx, map[string]any{"title": fmt.Sprintf("Post number %d", i)}); err != nil {
				return err
			}
		}
	}
	return nil
}
```

`openDatabase` is a separate function so a test can call it with a temporary database file (`openDatabase("file:" + filepath.Join(t.TempDir(), "test.db"))`) before it requests the pages. See [lyntest.md](lyntest.md).

## DataTable

A table that searches and pages **in the browser**. You give it all the rows once; typing in the search box or clicking Next updates the table instantly, without asking the server. Use it for lists of up to a few thousand rows. For more, page on the server with [Pagination](#pagination).

### Quick start: rows from a slice

```bash
lyn ui:add DataTable
```

**File: `ui/pages/customers.lyng`** (the page at `/customers`)

```go
package pages

import (
	"github.com/lynjsx/lyn-go/lyn"

	"app/ui/components"
)

func Customers() lyn.Node {
	lyn.PageTitle("Customers")

	// Each column's Key picks the matching entry from every row map.
	columns := []components.TableColumn{
		{Key: "name", Label: "Name"},
		{Key: "email", Label: "Email"},
		{Key: "plan", Label: "Plan"},
	}
	rows := []map[string]string{
		{"name": "Ana Cruz", "email": "ana@example.com", "plan": "Pro"},
		{"name": "Ben Ito", "email": "ben@example.com", "plan": "Free"},
		{"name": "Chloe Ng", "email": "chloe@example.com", "plan": "Team"},
		{"name": "Dev Patel", "email": "dev@example.com", "plan": "Pro"},
		{"name": "Elena Santos", "email": "elena@example.com", "plan": "Free"},
		{"name": "Femi Ade", "email": "femi@example.com", "plan": "Team"},
	}

	return (
		<main>
			<h1>Customers</h1>
			<DataTable columns={columns} rows={rows} pageSize={5} />
		</main>
	)
}
```

Run `lyn serve` and open `/customers`. The table shows "Page 1 of 2 (6 rows)". Typing `pro` in the search box finds Ana and Dev (it searches every listed column, ignoring case) and jumps back to page 1. The selector offers 5, 10, 25 and 50 rows per page.

### Use case: rows from a database query

The database returns each row as `map[string]any`. DataTable wants `map[string]string`, so convert each row, and format numbers the way people should read them. Uses [the example database](#the-example-database).

**File: `ui/pages/orders.lyng`** (the page at `/orders`)

```go
package pages

import (
	"fmt"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/db"

	"app/ui/components"
)

// loadOrders reads the orders and turns each database row (map[string]any)
// into the map[string]string that DataTable expects.
func loadOrders() []map[string]string {
	ctx := lyn.PageContext()
	// Select only the columns the table shows: island props are sent to the browser.
	found, err := db.Table("orders").
		Select("id", "customer", "total", "status").
		Where("status", "!=", "cancelled").
		OrderBy("id", "DESC").
		Limit(2000). // a sensible cap for a table that searches in the browser
		Get(ctx)
	if err != nil {
		return []map[string]string{}
	}
	rows := make([]map[string]string, 0, len(found))
	for _, o := range found {
		rows = append(rows, map[string]string{
			"id":       lyn.Str(o["id"]),
			"customer": lyn.Str(o["customer"]),
			"total":    fmt.Sprintf("$%.2f", lyn.Float(o["total"])),
			"status":   lyn.Str(o["status"]),
		})
	}
	return rows
}

func Orders() lyn.Node {
	lyn.PageTitle("Open orders")
	columns := []components.TableColumn{
		{Key: "id", Label: "#"},
		{Key: "customer", Label: "Customer"},
		{Key: "total", Label: "Total"},
		{Key: "status", Label: "Status"},
	}

	return (
		<main>
			<h1>Open orders</h1>
			<DataTable columns={columns} rows={loadOrders()} pageSize={10} />
		</main>
	)
}
```

The page shows the 40 orders that aren't cancelled, 10 per page. The filter is in SQL (`Where("status", "!=", "cancelled")`), so cancelled orders never reach the browser at all.

### Props

`func DataTable(columns []TableColumn, rows []map[string]string, pageSize int) lyn.Node`

| Prop | Go type | Required / default | Meaning |
|---|---|---|---|
| `columns` | `[]components.TableColumn` | required | The columns to show, in order. `TableColumn{Key: "email", Label: "Email"}`: `Key` is the map key in each row, `Label` the heading |
| `rows` | `[]map[string]string` | required | The data. Keys not listed in `columns` are not shown but **are** sent to the browser |
| `pageSize` | `int` | required; `0` or less means 10 | Rows per page at first. Always offered in the per-page selector |

### Customize it

After `lyn ui:add DataTable`, edit `ui/components/data_table.lyng`:

**Other per-page choices.** Change the list in `dataTablePageSizes`:

```go
	sizes := []int{20, 50, 100}
```

**An optional "nothing found" text.** Add a parameter, list it in `//lyn:optional`, give it a default, and use it in the empty state. Existing pages keep working, because the prop is optional:

```go
// DataTable renders a searchable, paginated data table with zero external dependencies.
//
//lyn:optional emptyText
func DataTable(columns []TableColumn, rows []map[string]string, pageSize int, emptyText string) lyn.Node {
	if pageSize <= 0 {
		pageSize = 10
	}
	if emptyText == "" {
		emptyText = "No matching rows."
	}
	// ... unchanged ...
				<div class="empty-state">{emptyText}</div>
```

Pages can now write `<DataTable ... emptyText="No invoices yet." />`.

**A colored badge in one column.** Find the cell (`return <td key={c.Key}>{r[c.Key]}</td>`) and decide per column:

```go
									{lyn.Map(columns, func(c TableColumn) lyn.Node {
										if c.Key == "status" {
											color := "#fef9c3" // yellow for anything else
											if r["status"] == "paid" {
												color = "#dcfce7" // green
											}
											return <td key={c.Key}><span style={"padding:2px 8px; border-radius:9999px; background:" + color}>{r[c.Key]}</span></td>
										}
										return <td key={c.Key}>{r[c.Key]}</td>
									})}
```

**Styling from CSS.** The outer element has `class="lyn-datatable"`, so `public/site.css` can style it: `.lyn-datatable table { width: 100%; }`.

## Pagination

A page bar: "Showing 21–40 of 235", "Page 2 / 12" and First/Prev/Next/Last. It has two modes:

- **Link mode** (pass `baseURL`): First/Prev/Next/Last are links to `baseURL` + page number, such as `/posts?page=3`. The server reads `?page=` and loads only that page of rows. This is what you want for real data. With [SPA navigation](glossary.md#spa-navigation) (on by default) the links swap the page without a full reload, and the browser's Back button works.
- **Button mode** (no `baseURL`): the buttons only change the number shown in the bar. The page around it is not told which page was picked, so this mode can't load other rows by itself.

### Quick start: server-side paging from `?page=`

```bash
lyn ui:add Pagination
```

Uses the `posts` table from [the example database](#the-example-database).

**File: `ui/pages/posts.lyng`** (the page at `/posts`, `/posts?page=2`, ...)

```go
package pages

import (
	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/db"

)

const postsPerPage = 20

type PostRow struct {
	ID    int
	Title string
}

// Posts is the page at /posts, /posts?page=2, ...
func Posts() lyn.Node {
	lyn.PageTitle("Posts")
	ctx := lyn.PageContext()

	page := lyn.QueryInt("page", 1) // ?page=3 → 3; missing or not a number → 1
	total, err := db.Table("posts").Count(ctx)
	if err != nil {
		total = 0
	}
	lastPage := max(1, (int(total)+postsPerPage-1)/postsPerPage)
	page = min(max(1, page), lastPage) // ?page=999 shows the last page

	found, err := db.Table("posts").
		OrderBy("id", "ASC").
		Limit(postsPerPage).
		Offset((page - 1) * postsPerPage).
		Get(ctx)
	if err != nil {
		found = nil
	}
	posts := make([]PostRow, 0, len(found))
	for _, p := range found {
		posts = append(posts, PostRow{ID: lyn.Int(p["id"]), Title: lyn.Str(p["title"])})
	}

	return (
		<main>
			<h1>Posts</h1>
			<ul>
				{lyn.Map(posts, func(p PostRow) lyn.Node {
					return <li key={p.ID}>{p.Title}</li>
				})}
			</ul>
			<Pagination totalItems={int(total)} perPage={postsPerPage} initialPage={page} baseURL="/posts?page=" />
		</main>
	)
}
```

How the numbers work, with 235 posts and 20 per page:

| Value | Formula | Result |
|---|---|---|
| `lastPage` | `(235 + 20 - 1) / 20` (integer division) | `12`: rounds up, so the last 15 posts get their own page |
| `Offset` on page 5 | `(5 - 1) * 20` | `80`: skip 80 rows, show rows 81–100 |
| Summary on page 5 | | `Showing 81–100 of 235` |

On page 1 there is no First or Prev link (they are shown as plain text), and on the last page no Next or Last link. `?page=abc` gives page 1, because `lyn.QueryInt` falls back to the default for anything that isn't a number.

### Use case: keep a search term while paging

Put the search term into `baseURL`, escaped with `url.QueryEscape`, so every page link keeps it. This example filters a slice; with a database, use the same `Where` for the count and for the page of rows.

**File: `ui/pages/fruits.lyng`** (the page at `/fruits?q=ap&page=2`)

```go
package pages

import (
	"net/url"
	"strings"

	"github.com/lynjsx/lyn-go/lyn"

)

var allFruits = []string{"apple", "apricot", "avocado", "banana", "blackberry", "blueberry", "cherry", "coconut", "cranberry", "date", "fig", "grape", "grapefruit", "guava", "kiwi", "lemon", "lime", "mango", "melon", "orange", "papaya", "peach", "pear", "pineapple", "plum", "raspberry", "strawberry"}

// Fruits is the page at /fruits?q=ap&page=2.
func Fruits() lyn.Node {
	q := strings.TrimSpace(lyn.Query("q"))
	perPage := 5

	matches := []string{}
	for _, f := range allFruits {
		if strings.Contains(f, strings.ToLower(q)) {
			matches = append(matches, f)
		}
	}
	lastPage := max(1, (len(matches)+perPage-1)/perPage)
	page := min(max(1, lyn.QueryInt("page", 1)), lastPage)
	shown := matches[(page-1)*perPage : min(len(matches), page*perPage)]

	return (
		<main>
			<form method="get" action="/fruits">
				<input type="search" name="q" value={q} placeholder="Search fruits" />
				<button type="submit">Search</button>
			</form>
			<ul>
				{lyn.Map(shown, func(f string) lyn.Node {
					return <li key={f}>{f}</li>
				})}
			</ul>
			<Pagination totalItems={len(matches)} perPage={perPage} initialPage={page} baseURL={"/fruits?q=" + url.QueryEscape(q) + "&page="} />
		</main>
	)
}
```

Searching `ap` finds 6 fruits; "Next" goes to `/fruits?q=ap&page=2`.

### Props

`func Pagination(totalItems int, perPage int, initialPage int, baseURL string) lyn.Node` (`//lyn:optional baseURL`)

| Prop | Go type | Required / default | Meaning |
|---|---|---|---|
| `totalItems` | `int` | required | Number of matching records (for "of 235" and the page count) |
| `perPage` | `int` | required; `0` or less means 10 | Records per page |
| `initialPage` | `int` | required; `0` or less means 1 | The current page. In link mode, pass the page you read from the URL; it is clamped to the last page |
| `baseURL` | `string` | optional; `""` = button mode | Link prefix; the page number is appended (`"/posts?page="` gives `/posts?page=3`) |

### Customize it

After `lyn ui:add Pagination`, edit `ui/components/pagination.lyng`. The link-mode markup is the first branch of `{baseURL != "" ? (...) : (...)}`:

- **Other labels:** change the link text, for example `<a href={baseURL + lyn.Str(safePage-1)} rel="prev">‹ Previous</a>`.
- **No First/Last:** delete the two lines whose links point to `baseURL + "1"` and `baseURL + lyn.Str(totalPages)`.
- **Style disabled items:** they are `<span aria-disabled="true">`, so CSS can grey them out: `nav[aria-label="Pagination"] [aria-disabled] { opacity: .4; }`.

## Modal

A button that opens a dialog over the page. Whatever you put between `<Modal ...>` and `</Modal>` (the **children**) appears inside the dialog, including forms with their own handlers. The dark backdrop uses the `overlay` z-index layer and the dialog takes the next number in the `modal` layer, so dialogs opened from dialogs stack correctly (see [ui.md](ui.md#open-a-dialog-on-top-of-another-dialog)).

### Quick start: a form inside a dialog

```bash
lyn ui:add Modal
```

**File: `ui/pages/contact.lyng`** (the page at `/contact`)

```go
package pages

import (
	"context"
	"net/http"
	"strings"

	"github.com/lynjsx/lyn-go/lyn"

)

// SendFeedback runs on the server; the form's submit handler calls it as an RPC.
func SendFeedback(ctx context.Context, email string, message string) (string, error) {
	if !strings.Contains(email, "@") {
		return "", lyn.NewRpcError("Please enter a valid email address", http.StatusUnprocessableEntity)
	}
	if strings.TrimSpace(message) == "" {
		return "", lyn.NewRpcError("Please write a message", http.StatusUnprocessableEntity)
	}
	// In a real app: save it, or send it with src/mail.
	return "Thanks! We will reply to " + email + ".", nil
}

func Contact() lyn.Node {
	lyn.PageTitle("Contact")
	email := lyn.State("")
	message := lyn.State("")
	status := lyn.State("")

	return (
		<main>
			<h1>Contact us</h1>
			<Modal triggerLabel="Send feedback" title="Send feedback" bodyText="We usually answer within a day.">
				<form onSubmit={(e) => {
					e.preventDefault()
					reply, err := SendFeedback(email, message)
					if err != nil {
						status = err.Error()
						return
					}
					status = reply
					email = ""
					message = ""
				}}>
					<p><input type="email" value={email} placeholder="you@example.com" onInput={(e) => email = e.target.value} /></p>
					<p><textarea value={message} rows="4" placeholder="Your message" onInput={(e) => message = e.target.value}></textarea></p>
					<button type="submit">Send</button>
					{status != "" ? <p role="status">{status}</p> : nil}
				</form>
			</Modal>
		</main>
	)
}
```

What happens:

1. The page shows a **Send feedback** button. Clicking it opens the dialog; **Close** hides it.
2. The form's state (`email`, `message`, `status`) and its `onSubmit` handler belong to the `Contact` page, not to the Modal. The Modal only shows and hides them.
3. **Send** calls `SendFeedback` on the server as a [server function (RPC)](glossary.md#server-function-rpc). An error such as "Please write a message" appears inside the dialog; on success the fields are cleared and the thank-you text appears.
4. `type="email"` lets the browser reject `nope` before anything is sent. The server checks again, because anyone can call the RPC without your form.

The dialog is rendered once on the server and then shown or hidden, so what you type stays in the fields when you close and reopen it.

### Props

`func Modal(triggerLabel string, title string, bodyText string, children lyn.Node) lyn.Node` (`//lyn:optional bodyText`)

| Prop | Go type | Required / default | Meaning |
|---|---|---|---|
| `triggerLabel` | `string` | required | Text of the button that opens the dialog |
| `title` | `string` | required | Dialog heading, also its `aria-label` for screen readers |
| `bodyText` | `string` | optional; `""` = none | A plain-text paragraph above the children |
| `children` | `lyn.Node` | optional | The markup between the opening and closing tags |

### Customize it

After `lyn ui:add Modal`, edit `ui/components/modal.lyng`:

**A wider dialog.** Change `max-width:480px` in the inner `<div class="card" ...>`, for example to `max-width:720px`.

**Close with the Escape key.** Add an `onKeyDown` handler to the `<div role="dialog" ...>` element. Key presses inside the dialog (for example in an input) reach it:

```go
			<div
				role="dialog"
				onKeyDown={(e) => {
					if e.key == "Escape" && modalZ > 0 {
						lyn.ZIndexRelease("modal", modalZ)
						modalZ = 0
					}
				}}
				aria-modal="true"
```

**Close it from your form.** The open/closed state (`modalZ`) lives inside the Modal, so a page can't close it. To close it after a successful submit, keep the dialog markup in your page instead of using the Modal: copy the two `<div>`s and the `modalZ` state into your component, and set `modalZ = 0` (after `lyn.ZIndexRelease("modal", modalZ)`) in your submit handler.

## VirtualList

A scrolling list for **thousands of rows**. Drawing 10,000 table rows makes a browser slow; VirtualList draws only the rows you can see plus a few extra, and swaps them as you scroll. It has a filter box (matches any column, ignoring case) and highlights the row you click.

### How it works

- Every row has the same fixed height, `rowHeight` (default 40px). The visible area is `height` pixels tall (default 460px), so `ceil(460 / 40) = 12` rows fit in view.
- Inside the scroll area is an empty box `rows × rowHeight` pixels tall (10,000 × 40 = 400,000px). It gives the scrollbar the right size.
- When you scroll, the `onScroll` handler reads the browser's `scrollTop` (how many pixels are scrolled away at the top) and works out the first visible row: `top = scrollTop / rowHeight`.
- From `top` it computes the window: `first = top - overscan` and `last = top + 12 + overscan + 1`. Only the rows `first` to `last` are in the page, moved down to their place with `transform: translateY(first × rowHeight px)`. `overscan` (default 6) adds a few rows above and below, so fast scrolling doesn't show blank space.
- The header shows the window, for example "Window 4995–5019 of 10,000". With 10,000 rows there are never more than about 25 row elements in the page.

In headless Chrome, with 10,000 rows, each scroll step was drawn within one frame and filtering all rows took about 5 ms.

### Quick start: 10,000 rows

```bash
lyn ui:add VirtualList
```

**File: `ui/pages/events.lyng`** (the page at `/events`)

```go
package pages

import (
	"fmt"

	"github.com/lynjsx/lyn-go/lyn"

	"app/ui/components"
)

// eventRows builds 10,000 sample rows. In a real app, load them from your database.
func eventRows() []map[string]string {
	levels := []string{"info", "warn", "error"}
	services := []string{"api", "billing", "mailer", "search"}
	rows := make([]map[string]string, 0, 10000)
	for i := 1; i <= 10000; i++ {
		rows = append(rows, map[string]string{
			"id":      fmt.Sprint(i),
			"service": services[i%len(services)],
			"level":   levels[i%len(levels)],
			"message": fmt.Sprintf("Request %d finished in %d ms", i, 20+i%480),
		})
	}
	return rows
}

func Events() lyn.Node {
	lyn.PageTitle("Events")
	columns := []components.VirtualColumn{
		{Key: "id", Label: "#"},
		{Key: "service", Label: "Service"},
		{Key: "level", Label: "Level"},
		{Key: "message", Label: "Message"},
	}

	return (
		<main>
			<h1>Events</h1>
			<VirtualList rows={eventRows()} columns={columns} rowHeight={36} height={400} />
		</main>
	)
}
```

Open `/events`: the header says "Window 1–19 of 10,000". Scroll to the middle and it says "Window 4995–5019 of 10,000"; type `Request 777` in the filter and it shows the 11 matching rows; click a row to highlight it (the row needs an `"id"` key for that).

**All 10,000 rows are sent to the browser** once, as island props: this page is about 1 MB of HTML. That is fine for logs or events that are safe to show, but above roughly 50,000 rows, or for data that changes all the time, page on the server with [Pagination](#pagination) instead.

### Props

`func VirtualList(rows []map[string]string, columns []VirtualColumn, rowHeight int, height int, overscan int, searchPlaceholder string) lyn.Node` (`//lyn:optional rowHeight, height, overscan, searchPlaceholder`)

| Prop | Go type | Required / default | Meaning |
|---|---|---|---|
| `rows` | `[]map[string]string` | required | The data. An `"id"` key enables click-to-highlight |
| `columns` | `[]components.VirtualColumn` | required | `VirtualColumn{Key: "level", Label: "Level"}`, like DataTable's `TableColumn` (but its own type) |
| `rowHeight` | `int` | optional; 40 | Height of every row in pixels |
| `height` | `int` | optional; 460 | Height of the scroll area in pixels |
| `overscan` | `int` | optional; 6 | Extra rows rendered above and below the visible ones. `0` also means 6 |
| `searchPlaceholder` | `string` | optional; `"Filter rows..."` | Placeholder of the filter box |

Every row must be **exactly** `rowHeight` pixels tall, or the scroll position and the drawn rows drift apart. Long text is cut off with "…" instead of wrapping; if your rows look clipped, increase `rowHeight`.

### Customize it

After `lyn ui:add VirtualList`, edit `ui/components/virtual_list.lyng`:

**Another highlight color.** Replace `"#ecfdf5"` (light green) in the row's `style`, for example with `"#e0e7ff"` (light indigo).

**Make one column stand out.** The cell is `{r[c.Key]}` inside `lyn.Map(columns, ...)`. Show error levels in bold red:

```go
									{lyn.Map(columns, func(c VirtualColumn) lyn.Node {
										return <div key={c.Key} style="flex:1; min-width:0; overflow:hidden; text-overflow:ellipsis; white-space:nowrap; padding-right:8px;">{c.Key == "level" && r["level"] == "error" ? <strong style="color:#b91c1c;">{r[c.Key]}</strong> : <span>{r[c.Key]}</span>}</div>
									})}
```

**Other defaults.** Change the numbers in the `if rowHeight <= 0 { rowHeight = 40 }` lines at the top of the function.

**Styling from CSS.** The parts have classes: `lyn-virtual-list` (the whole list), `lyn-virtual-list-viewport` (the scroll area), `lyn-virtual-list-row` and `lyn-virtual-list-range` (the "Window ..." text).

## CrudPanel

A small Add / Edit / Delete screen: a filter box, a form with Name and Note, and a table with Edit and Delete buttons. Out of the box it keeps changes **in the browser only**: reload the page and they are gone. That is useful for prototypes, demos and design reviews. For real data, [save it to the database](#save-crudpanel-changes-to-the-database).

### Quick start

```bash
lyn ui:add CrudPanel
```

**File: `ui/pages/contacts.lyng`** (the page at `/contacts`)

```go
package pages

import (
	"github.com/lynjsx/lyn-go/lyn"

	"app/ui/components"
)

func Contacts() lyn.Node {
	lyn.PageTitle("Contacts")
	// IDs can be anything unique; new rows get the largest ID + 1.
	people := []components.CrudRecord{
		{ID: 3, Name: "Ana Cruz", Note: "Prefers email"},
		{ID: 7, Name: "Ben Ito", Note: "Call after 5 pm"},
		{ID: 12, Name: "Chloe Ng", Note: "VIP customer"},
	}

	return (
		<main>
			<CrudPanel title="Contacts" initial={people} />
		</main>
	)
}
```

The heading shows "Contacts (3)". **Add** puts a new row at the end (ID 13), **Edit** fills the form and turns Add into **Update**, **Delete** removes the row, and typing `vip` in the filter leaves only Chloe.

### Props

`func CrudPanel(title string, initial []CrudRecord) lyn.Node`

| Prop | Go type | Required / default | Meaning |
|---|---|---|---|
| `title` | `string` | required | Heading; the number of shown rows is added in brackets |
| `initial` | `[]components.CrudRecord` | required | Starting rows. `CrudRecord{ID int, Name string, Note string}`; IDs must be unique |

The filter matches Name and Note, ignoring case. The Name field is required (the browser won't submit it empty).

### Save CrudPanel changes to the database

To keep the changes, make a copy of the panel and point its form and Delete button at [server functions](glossary.md#server-function-rpc). This walk-through uses the `contacts` table from [the example database](#the-example-database).

**1. Copy and rename.** All files in `ui/components/` are one Go package, so the copy needs new names for the component, its record type and its helper:

```bash
lyn ui:add CrudPanel
sed -e 's/CrudPanel/ContactsPanel/g' -e 's/CrudRecord/Contact/g' -e 's/crudNextID/contactNextID/g' -e 's/lyn-crud-panel/lyn-contacts-panel/g' \
    ui/components/crud_panel.lyng > ui/components/contacts_panel.lyng
```

**2. Add server functions** to `ui/components/contacts_panel.lyng`, in place of the `contactNextID` function (the database now picks IDs, so delete that function). Extend the imports too:

```go
import (
	"context"
	"net/http"
	"strings"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/db"
)
```

```go
// ListContacts reads every contact, oldest first.
func ListContacts(ctx context.Context) ([]Contact, error) {
	rows, err := db.Table("contacts").Select("id", "name", "note").OrderBy("id", "ASC").Get(ctx)
	if err != nil {
		return nil, err
	}
	list := make([]Contact, 0, len(rows))
	for _, r := range rows {
		list = append(list, Contact{ID: lyn.Int(r["id"]), Name: lyn.Str(r["name"]), Note: lyn.Str(r["note"])})
	}
	return list, nil
}

// SaveContact inserts c (ID 0) or updates it, then returns the fresh list.
// It runs on the server; the form's handler calls it as an RPC.
func SaveContact(ctx context.Context, c Contact) ([]Contact, error) {
	name := strings.TrimSpace(c.Name)
	if name == "" || len(name) > 100 {
		return nil, lyn.NewRpcError("Name is required (at most 100 characters)", http.StatusUnprocessableEntity)
	}
	values := map[string]any{"name": name, "note": strings.TrimSpace(c.Note)}
	var err error
	if c.ID > 0 {
		_, err = db.Table("contacts").WhereEq("id", c.ID).Update(ctx, values)
	} else {
		_, err = db.Table("contacts").Insert(ctx, values)
	}
	if err != nil {
		return nil, err
	}
	return ListContacts(ctx)
}

// DeleteContact deletes one contact and returns the fresh list.
func DeleteContact(ctx context.Context, id int) ([]Contact, error) {
	if _, err := db.Table("contacts").WhereEq("id", id).Delete(ctx); err != nil {
		return nil, err
	}
	return ListContacts(ctx)
}
```

Each function returns the whole list, so the panel can simply replace its rows.

**3. Replace the `nextID` state with a message.** In `ContactsPanel`, change

```go
	nextID := lyn.State(contactNextID(initial))
```

to

```go
	message := lyn.State("")
```

**4. Save through the server.** Replace the body of the form's `onSubmit` handler, and show the message under the form:

```go
			<form style="display:flex; gap:8px; margin-bottom:14px;" onSubmit={(e) => {
				e.preventDefault()
				list, err := SaveContact(Contact{ID: editID, Name: name, Note: note})
				if err != nil {
					message = err.Error()
					return
				}
				items = list
				editID = 0
				name = ""
				note = ""
				message = ""
			}}>
				...
			</form>
			{message != "" ? <p role="alert">{message}</p> : nil}
```

**5. Delete through the server.** Replace the Delete button:

```go
										<button type="button" onClick={() => {
											list, err := DeleteContact(r.ID)
											if err != nil {
												message = err.Error()
												return
											}
											items = list
										}}>Delete</button>
```

**6. Use it on a page** that loads the rows on the server:

**File: `ui/pages/address_book.lyng`** (the page at `/address-book`)

```go
package pages

import (
	"github.com/lynjsx/lyn-go/lyn"

	"app/ui/components"
)

func AddressBook() lyn.Node {
	lyn.PageTitle("Contacts")
	initial, err := components.ListContacts(lyn.PageContext())
	if err != nil {
		initial = []components.Contact{}
	}

	return (
		<main>
			<ContactsPanel title="Contacts" initial={initial} />
		</main>
	)
}
```

What happens when you click **Add**:

1. The browser calls `SaveContact(...)`. Lyn sends it to the server as an RPC request; you don't write `fetch` or JSON.
2. On the server the name is checked. A name of only spaces passes the browser's `required` check, but the server answers "Name is required (at most 100 characters)", and the panel shows it.
3. If the data is valid, the row is saved and the fresh list comes back into `items`; the table redraws. Reload the page and the rows are still there.

`SaveContact` and `DeleteContact` are now URLs anyone could call. Before real users see this page, protect them as shown in [auth.md](auth.md#protect-a-server-function-and-show-different-content-to-guests).

## Sharing your own components (`.lyn-ui.json`)

Any component file can be packaged as a portable bundle and installed in another project, for example to share a `StatusBadge` between your team's apps.

**File: `ui/components/status_badge.lyng`**

```go
package components

import "github.com/lynjsx/lyn-go/lyn"

// StatusBadge shows a colored pill: green for "paid", yellow for anything else.
func StatusBadge(status string) lyn.Node {
	color := "#fef9c3"
	if status == "paid" {
		color = "#dcfce7"
	}
	return <span class="status-badge" style={"padding:2px 8px; border-radius:9999px; background:" + color}>{status}</span>
}
```

```bash
# In the project that has the component:
lyn ui:export ui/components/status_badge.lyng ../status_badge.lyn-ui.json

# In the other project:
lyn ui:install ../status_badge.lyn-ui.json           # writes ui/components/status_badge.lyng
lyn ui:install ../status_badge.lyn-ui.json --force   # replace an existing copy
```

The bundle is a small JSON file with the whole source in `"source"`, so you can read it before you install it:

```json
{
  "schema": "lyn-ui/v1",
  "name": "status_badge",
  "version": "1.0.0",
  "description": "Shareable Lyn UI component (status_badge)",
  "author": "",
  "license": "MIT",
  "tags": ["lyn-ui"],
  "components": ["StatusBadge"],
  "source": "package components\n\nimport \"github.com/lynjsx/lyn-go/lyn\"\n..."
}
```

- The name is the file name without `.lyng`. The version is always `1.0.0`; Studio's export form lets you choose the name, version, author and description.
- When the component uses other components of your project, the bundle names them in `"requires"`, and `ui:install` says which of them the other project doesn't have yet. Install those first.
- Both commands compile the source and refuse it on errors. `ui:install` also refuses other schemas and empty sources.
- Keep `package components` in the file, because `ui:install` writes it to `ui/components/`.
- A bundle is code that becomes part of your app. **Read it before you install it**, like any dependency.

### Installing from a GitHub registry

A registry is a GitHub repository with a `registry.json` at its root that lists components (`{"items": [{"name": "...", "version": "...", "category": "...", "description": "...", "file": "path/in/repo.lyng"}]}`). The default is `lynjsx/go-components`, branch `main`. There is no CLI command for it yet; call `ui.ListRemote` and `ui.InstallRemote` from a small Go program. [ui.md has a complete one](ui.md#install-a-component-from-a-github-registry):

```go
items, err := ui.ListRemote(ctx, "", "")                   // "" = lynjsx/go-components, main
path, err := ui.InstallRemote(ctx, "", "", "DataTable", ".") // downloads, compiles, writes ui/components/data_table.lyng
```

`InstallRemote` checks that the repository and branch names are safe, only downloads over HTTPS from `raw.githubusercontent.com`, refuses redirects to another host and file paths outside the repository, fails on files larger than 2 MiB, compiles the component, and never overwrites an existing file unless you pass `ui.InstallOptions{Force: true}`. Remote code still becomes part of your app: read it before you deploy it.

## Common mistakes

**`lyn build` fails with `package app/ui/components is not in std`.**
Cause: the import path doesn't start with your module name. `lyn check` doesn't catch this; `lyn build` does.
Fix: use the first line of `go.mod`: `module my-shop` means `import "my-shop/ui/components"`.

**`lyn check` says `<DataTable> is missing required prop "pageSize"`.**
Cause: `pageSize` (DataTable), `perPage` and `initialPage` (Pagination), `title` and `triggerLabel` (Modal) and `title`/`initial` (CrudPanel) are required props.
Fix: pass them. `pageSize={0}` means "use the default of 10".

**`lyn build` says `cannot use cols (variable of type []components.TableColumn) as []components.VirtualColumn value`.**
Cause: DataTable and VirtualList each have their own column type, so every component file works on its own.
Fix: build VirtualList columns with `components.VirtualColumn{Key: ..., Label: ...}`.

**`lyn ui:add` fails with "already exists (use --force to overwrite it)".**
Cause: the component is already in `ui/components/`, maybe with your changes.
Fix: keep your version, or commit your changes and run `lyn ui:add <Name> --force`.

**Clicking Next in Pagination changes "Page 2 / 12", but the list stays the same.**
Cause: without `baseURL` the buttons only change the bar itself.
Fix: pass `baseURL="/your-page?page="` and load the rows for `lyn.QueryInt("page", 1)` on the server, as in [the Pagination quick start](#quick-start-server-side-paging-from-page).

**Private fields show up in the page source.**
Cause: island props are sent to the browser, including map keys and struct fields that no column shows.
Fix: build rows with only the fields the visitor may see, and `Select(...)` only those columns in SQL.

**The page is slow or several MB big.**
Cause: DataTable, VirtualList and CrudPanel send all their rows with the page (10,000 short rows are about 1 MB).
Fix: cap the query (`Limit(2000)` for a DataTable), or page on the server with Pagination.

**VirtualList rows look cut off, or the list jumps while scrolling.**
Cause: a row is taller than `rowHeight` (bigger font, padding, wrapped text), so the drawn rows no longer match the scroll position.
Fix: increase `rowHeight`, and keep every row on one line.

**Clicking a VirtualList row doesn't highlight it.**
Cause: the rows have no `"id"` key; the highlight remembers the clicked row's id.
Fix: add a unique `"id"` to each row map.

**CrudPanel changes disappear on reload.**
Cause: the kit's CrudPanel keeps rows in browser memory on purpose.
Fix: [save it to the database](#save-crudpanel-changes-to-the-database).

**Two files define `CrudPanel` (or `CrudRecord`, `crudNextID`).**
Cause: you copied a kit file under a new name but kept the Go names. All files in `ui/components/` are one Go package.
Fix: rename the function, the types and the helpers in the copy, as in [step 1](#save-crudpanel-changes-to-the-database).
