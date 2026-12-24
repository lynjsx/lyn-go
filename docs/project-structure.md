# Project structure and lyn.json

Every Lyn port (PHP, Go, Python, Ruby, and the rest) uses the same project layout and the same `lyn.json`
keys, so a Lyn app looks the same whatever language runs it. This page is the same in every port; only the
code-entry file and the package syntax change. In lyn-go the code entry is `main.go` at the project root,
which calls the bootstrap `app/boot.go`, and the source folders have no namespace (Go takes each file's
package from its `package` line).

## The layout

`lyn new my-app` creates:

```
my-app/
├── lyn.json              the project's settings (below)
├── .env                  APP_NAME, APP_ENV, APP_KEY (random), DB settings; never committed
├── .gitignore            .env, the cache, databases (*.sqlite), dist/
├── ui/
│   ├── pages/            pages: ui/pages/index.lyng is /, ui/pages/layout.lyng wraps them
│   └── components/       components the pages use
├── public/               static files (images, CSS, favicon), served as they are
├── database/
│   ├── app.sqlite        the default SQLite database (created on first use, gitignored)
│   └── migrations/       migrations, run in file-name order
├── app/                  server code in Go, with the bootstrap (lyn-go: app/boot.go, package app)
├── main.go               the program: app.Boot(), Studio in development, app.MustRun()
└── tests/                optional
```

lyn-go also writes `go.mod` (with `go.sum`, so the app builds at once), the `dev` and `dev.cmd` scripts that
start the app with the lyn-go version in `go.mod`, and `.vscode/` launch settings.

Other folders under `ui/` are yours: `ui/api/` for JSON endpoints, `ui/billing/` for a team's feature. Every
`.lyng` or `.lgo` file under a source folder belongs to the project. Go code that isn't UI lives in ordinary Go
packages (`app/`, `models/`, `jobs/`, a `store/` of your own) and is imported by its module path
(`my-app/app`).

## File extensions

A source file ends in `.lyng` or in `.lgo`: `card.lyng` and `card.lgo` are the same kind of file. Use the one you
like, or both in one project; components, pages, layouts and hot reloading work across them. To switch, rename the
files: nothing in them changes, and addresses stay the same. The endings are exact: `card.LGO` and `card.lgo.txt` are
no sources.

`"extension"` in lyn.json says which one the generators write (`lyn make`, `lyn make:crud`, `lyn ui:add`, Studio's
UI kit). `lyn new my-app --ext=lgo` starts an app with it. A component can't be in two files, so having both
`card.lyng` and `card.lgo` declare `Card` is an error that names both files; the generators replace or refuse the
file that is there, whichever ending it has.

Every Lyn port has two endings: its own `.lyn…` one, and `l` with the language's (`.lphp`, `.lpy`, `.lrs`).

## lyn.json

```json
{
    "name": "My app",
    "sources": { "ui": "" },
    "pages": "ui/pages",
    "components": "ui/components",
    "extension": "lyng",
    "public": "public",
    "cache": ".lyn-cache",
    "navigation": "spa",
    "bootstrap": "app/boot.go",
    "database": "database/app.sqlite",
    "migrations": "database/migrations",
    "port": 8080
}
```

Every key may be left out; the default is used then. `lyn new` writes them all so they are easy to find and
change. Paths are relative to the folder lyn.json is in (absolute paths work too).

| Key | Meaning | Default |
| --- | --- | --- |
| `name` | The app's name: the Admin Console's title (`<name> Admin`) | none (`Lyn Admin`) |
| `sources` | The source folders. lyn-go reads the `.lyng` and `.lgo` files under each one; the value of each folder is unused (Go files say their package themselves), so `{"ui": ""}` and the list `["ui"]` mean the same | `{"ui": ""}` |
| `pages` | The pages folder: a component in it is a page at the URL its name gives (`PriceCalc` is `/price-calc`). `false` for none: only `//lyn:route` makes a page or an endpoint | `pages` (or `Pages`) in each source folder |
| `components` | The components folder: where `lyn make`, `lyn ui:add`, Studio's UI kit and the generators put components | `ui/components` |
| `extension` | What the files that the generators write end in: `lyng` or `lgo` ([above](#file-extensions)). Both are always read | `lyng` |
| `public` | Static files, served as they are (never dotfiles) | `public` |
| `cache` | Compiled files (`.lyn-cache/gen`, the build overlay). Give it a folder of its own: `lyn clear` deletes nothing when it holds something of the app (`.`, `ui`, `public`), and only Lyn's files when it isn't named `.lyn-cache` | `.lyn-cache` |
| `navigation` | `"spa"`: links load the next page in the background and keep shared layouts alive; `"mpa"`: every link loads a whole page | `"spa"` |
| `bootstrap` | The file with the code every entry point runs first: `.env`, the database, auth. In Go it is `main.go` that calls it ([below](#the-code-entry-maingo-and-appbootgo)): naming another file here doesn't run that one. A file that isn't there is named in the terminal | none (`lyn new` writes `app/boot.go`) |
| `database` | The default SQLite database: used when the bootstrap connects no database. Opened on the first query | none |
| `migrations` | The migrations folder: `lyn migrate`, `lyn make:migration`, Studio's Migrations tab | `database/migrations` |
| `port` | The port `lyn serve` (and `app.MustRun()` without `LYN_ADDR`) listens on unless `--port` is given | `8080` |

lyn-go also reads `basePath` (serve the app below a path, see [host-app.md](host-app.md)).

### The database in lyn-go

lyn-go has no dependencies of its own, so it brings no SQLite driver. `app/boot.go` calls
`db.UseProject(app)`, which sets the migrations folder and, when nothing connected a database before it,
registers `database` as the default connection, opened on the first query. That needs a SQLite
`database/sql` driver in the app. Two commands add it, in a file of its own; `lyn new`, and `lyn migrate` without a driver, print them:

```bash
printf 'package app\n\nimport _ "modernc.org/sqlite"\n' > app/sqlite.go
go get modernc.org/sqlite
```

(`github.com/mattn/go-sqlite3`, driver name `sqlite3`, works too.) Without a driver `database` is ignored.
`.env`'s `DB_DRIVER` and `DB_DSN` (read by the bootstrap `lyn new` writes) can point at another database,
such as PostgreSQL or MySQL; `database` is the SQLite fallback.

## The code entry: main.go and app/boot.go

Go has two rules that decide where the code entry goes:

- The program is `package main`, and lyn's generated registration file (`lyn_app_gen.go`, which registers
  every page, endpoint and server function) is `package main` at the module root. `lyn build`, `lyn serve`,
  `lyn debug` and the VS Code settings build that folder. So `main.go` stays at the project root.
- A Go folder is one package. The bootstrap is a package of its own, `app` in `app/`, that `main.go`, tests
  and any other program (a worker, a one-off command) import:

```go
// main.go
package main

import (
	"github.com/lynjsx/lyn-go/src/dev"

	"my-app/app"
)

func main() {
	a := app.Boot()
	if a.Hot {
		dev.NewStudio(".", a)
	}
	a.MustRun()
}
```

```go
// app/boot.go
package app

import (
	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/config"
	"github.com/lynjsx/lyn-go/src/db"
)

func Boot() *lyn.App {
	_ = config.LoadEnv(".env")
	app := lyn.FromConfig("lyn.json")
	if driver, dsn := config.Env("DB_DRIVER"), config.Env("DB_DSN"); driver != "" && dsn != "" {
		db.Register(driver, dsn)
	}
	db.UseProject(app)
	return app
}
```

## Folder names and case

The standard folders are lowercase: `ui/pages`, `ui/components`. A port may keep another case only where its
language has a hard rule that requires it.

**lyn-go has no rule against lowercase; Go prefers it.** A folder is a Go package, and Go package names are
lowercase by convention: `ui/pages/*.lyng` say `package pages`, `ui/components/*.lyng` say
`package components`, `app/boot.go` says `package app`. File names don't decide anything: a page's URL
comes from its function's name (`func About()` is `/about`), so lyn-go writes files in lowercase
snake_case (`index.lyng`, `not_found.lyng`, `counter.lyng`), and `Index.lyng` works as well. Components are
used by their function's name (`<Counter />`) from any package.

## Compatibility

Projects made before this layout keep working unchanged:

- lyn-go: every key lyn-go read before (`sources`, `cache`, `pages`, `navigation`, `public`, `basePath`)
  means what it meant. Components anywhere under a source folder are found as before; `components` only
  says where new ones go. The one old spelling, `"navigation": "ssr"`, still works and prints one line:
  `lyn.json: "navigation": "ssr" is now "mpa" (both work)`.
- `lyn clear` (after 0.11.0) clears the app in the folder you name. It leaves `node_modules`, `vendor` and folders with a
  `lyn.json` of their own alone, and deletes `*_lyn.go` files only when Lyn generated them.
- Other ports read their old keys and folders too (for example COBOL's `src/`, Lua's `sourceDir`, Java's and
  OCaml's `title`, `data/`, `storage/`) and print one line naming the new key or folder, such as
  `lyn.json: "title" is now "name"`.

`lyn new` only writes the standard layout.

## What `lyn new` writes

Every preset (`--minimal`, `--api`, `--saas`, and the default) writes the same base: `lyn.json` with every key
above, `.env` with a random `APP_KEY`, `.gitignore`, `go.mod`, `main.go`, `app/boot.go`, `public/site.css`,
`ui/pages/` (layout, index, not_found), `ui/components/counter.lyng`, `database/migrations/` (an empty
folder gets a `.gitkeep`), `dev`, `dev.cmd` and `.vscode/`. The presets differ in what is in them:

| Preset | ui/pages | ui/components | Other |
| --- | --- | --- | --- |
| default | Layout, Index, NotFound, Login and Register (`account.lyng`), Dashboard | Counter | the accounts in `app/users/users.go`, users migration, auth (the accounts, sessions in the database, `APP_KEY`, an `admin` gate) in the bootstrap |
| `--minimal` | Layout, Index, NotFound | Counter | no auth, no migrations (`database` still works) |
| `--api` | Layout, Index, NotFound | Counter | `ui/api/items.lyng` (`GET`/`POST /api/items`), items migration |
| `--saas` | default + Projects, Settings (each person's own) | Counter | as default, and the projects migration |

The app's name comes from its folder: `lyn new my-shop` names it "My Shop" in `lyn.json` and `.env`.

## Upgrading an existing project

Nothing has to change. To use the standard layout:

1. Move the code from `main.go` that sets the app up (`config.LoadEnv`, `lyn.FromConfig`, database, auth)
   into `func Boot() *lyn.App` in `app/boot.go` (`package app`), and call `app.Boot()` from `main.go`.
   Add `db.UseProject(app)` there to use the `migrations` and `database` keys.
2. Put components in `ui/components` (any folder under `ui/` still works) and set `"components"` if you
   keep them elsewhere.
3. Add the keys you want: `name`, `pages`, `components`, `public`, `bootstrap`, `database`, `migrations`,
   `port`.
4. `"navigation": "ssr"` may become `"mpa"`; both work.

Of the newest release:

- `lyn build` puts `lyn.json`, `public/` and the `.sql` migrations into the binary. A folder beside it still counts first. Such
  a binary runs **in production** when neither `APP_ENV` nor `LYN_ENV` is set (it was development): give it an `APP_KEY`.
- `lyn check` also lets Go check the types, so it finds what only `lyn build` found before, and needs the `go` command for it.
- An option that a command doesn't have is an error, and so is a port that isn't a number. `lyn new` refuses a folder with files
  in it (`--force` writes the app there).
- Commands in a folder without an app say so and write nothing; below an app's folder they work on that app.
- `lyn make:crud User` writes a page for admins (`//lyn:auth admin`): it lists everybody's accounts. `--ability` and `--public` choose otherwise.
- New migrations are called `2026_12_24_153000_create_posts`, in UTC, and always come after those that are there. Older names stay as they are.

A few things that were let through before are errors now:

- `dev.NewAdmin` refuses a `Prefix` or `StudioURL` that isn't a plain address, such as a `StudioURL` of `//other.example`.
- `auth.CreateUserGroup`, `UpdateUserGroup`, `SetUserRoles`, `SetRolePermissions` and the like refuse roles, groups and ids
  that don't exist (`Role #9 not found.`). Rows that an older version stored for such an id are no longer listed, give nobody
  a permission, and go when a new role or group gets that id.
- `auth.ListRoles` and `ListUserGroups` return the database's error instead of an empty or incomplete list.
- `autoLoad` no longer starts an admin card that changes something (`form`, `action`, `import`, `custom`).
- `lyn check` and `lyn build` of a folder that doesn't exist fail instead of finding nothing wrong.
- A value of the wrong type in `lyn.json` is logged and skipped; the other keys count (before, one such value put the whole
  file aside). An unknown `navigation` is logged too.
- A guard that Lyn can't read is an error, never a weaker guard: the same one twice (`//lyn:auth`, `//lyn:ratelimit`), an option that
  can't be read, spaces around its `=`, another sign where the colon belongs (`//lyn.auth`), a `permission` attribute without
  a value or with a typing mistake in its name.
- A source that has `__lyn_jsx(` in it, a mark of the compiler, also in a text or a comment.
- One component in two files (`card.lyng` and `card.lgo`) is an error that names both.
- `db.ErrDatabaseReplaced`: the SQLite file was replaced while a transaction wrote to the old one.
- SQLite checks foreign keys on every connection Lyn opens. Before, only on the first one, so a wrong id was
  sometimes stored.
- An OAuth profile whose id is neither a text nor a number is refused. A number above 2^53 keeps all its digits; before it was
  rounded, so an account stored under such an id has to sign in as a new one, or gets its id corrected.
- `schedule:run` reports a task whose lock can't be asked for (`OnOneServer`, `WithoutOverlapping`) as failed. Before it said OK.

And these work differently:

- An `APP_ENV` or `LYN_ENV` that isn't `development`, `dev`, `local`, `test` or `testing` counts as production, `staging` too, with
  a warning in the log. Before, only `production` and `prod` did. The same goes for an app whose `.env` can't be read.
  See [config.md](config.md#read-settings-per-environment).
- `.env`: a comment may follow a tab, a byte order mark is skipped, and a file that isn't UTF-8 is read as Latin-1.
- In development, only a browser on your computer sees what an error says: the panic page, a compile error, the text of an
  error of a server function, an API endpoint or an admin card. Everybody else gets a plain `500` (a compile error was a `503`). The
  terminal has all of it, now also for server functions and endpoints. The messages of `lyn.NewRpcError` still go to everybody.
- The browser gets "The job failed" for a job's own error, in development too, unless it is a `lyn.NewRpcError`.
- The Admin Console stays closed while the app's accounts can't be read ([admin.md](admin.md)).
- Make CRUD pages from an older version again (`lyn make:crud --force`; it writes the page anew, so carry your changes over). An old
  page says "saved" and "deleted" also when the database wrote nothing, such as for a row that somebody else deleted meanwhile. New
  ones say so, keep the blanks around a text and all digits of a decimal, leave a column's default to the table, and leave
  out more names of secrets (`cookie`, `csrf`, columns that end in `_key` or `_hash`).
- `<meta name="lyn-permissions">` is only in pages whose browser code asks for a permission (`isAllowed()` or `permission=""` in markup that
  changes). It was in every page of an app with roles, which asked the database for it each time. A script of your own that reads it
  needs such a component on the page.
- `lyn.Int` keeps all the digits of a whole number. Before, one above 2^53 was rounded, also in `int64(lyn.Int(row["id"]))` and in the pages of
  `lyn make:crud`: with such ids, **Delete** and **Save** changed the row beside the one that was clicked. New CRUD pages also send
  such an id to the browser as text, since older browsers (Safari before 18.4, Firefox before 135) round it: make yours again if you have
  such ids.
- A server function takes `int64` numbers above 2^53 inside a struct, a list or a map too: the browser sends them as text. Before,
  that was an error.
- A queue worker that can't store how a job ended (the database is away) keeps it and tries again for as long as it runs; before, the
  job ran again. It also stores the end of a job that finished while the worker was being stopped. `Ack` of the database driver returns
  `queue.ErrReservationLost` when another worker has the job by now. `lyn queue:retry --all` goes on after a job that can't
  go back, and ends with an error then.
- Live events: a number is at least the clock in milliseconds, so pages that stay open hear of changes after a restart.
  `Publish` inside a transaction of the events' own database stores the event after the COMMIT and returns 0; a
  ROLLBACK drops it. A transaction with more than 1,000 writes tells each channel once for the rest. In a `Transport` of your
  own, let the numbers start at the clock in milliseconds too: pages ask only for higher ones than they have seen.
  A change is told also when the visitor who made it has closed the page by then.
- A redirect's address is written in ASCII: `/č` goes out as `/%C4%8D`.
- A SQLite file that is replaced (`mv`) or deleted while the app runs is opened again, and Lyn makes its own tables in it.
  Next to a database with a write-ahead log there is a small file `app.sqlite-lyn`, which says whose log that is.
- A database user without the right to create tables can use Lyn's tables that are there.
- An `<input>` or `<textarea>` keeps what was typed before the page's JavaScript ran, and `<input value={true}>` has the text `true`.
- Studio's SQL Runner stops a statement after 10 seconds (a minute with **Allow write queries**), and answers a failed
  statement with `500`, not `400`.
- In production the source files are searched for permissions once, not for each request.

- `lyn.json`'s `port` is used by `lyn serve` (without `--port`), `MustRun` and `ListenAndServe("")` (without
  `LYN_ADDR`); `name` is the Admin Console's title. Both were ignored before.
- Looking makes no tables: `Migrator.Status`, a database queue's `Pending` and `Failed`, a database cache's `Entries`, and
  Access Control in the Admin Console. The first migration, job, cached value or change of a role does.
- While `lyn serve` runs, sent mails and the runs of scheduled tasks are kept for Studio in `.lyn-cache/studio/`, for
  24 hours, on your computer only (see [mail.md](mail.md#how-do-i-see-emails-while-developing)). Never in production or in
  tests. Keep `.lyn-cache` out of your repository, as `lyn new` does.
- `trace.RecentSpans` has the last 1,000 spans (200 before) without those of Studio's and `live()`'s own requests, and a
  query's span is a child of the request's.
- A `[]byte` field of a `db.Repo` model gets the column's bytes as they are.
- On PostgreSQL `Connection.Tables` lists the first schema of the `search_path`, where `CREATE TABLE` puts tables, and not
  always `public`.
- Errors in the Admin Console and in Studio don't show passwords of addresses and secret settings of `.env`.
- `ProjectConfig.Sources` has the type `lyn.SourceDirs` (a `map[string]string`).
- A script that called Studio's old JSON actions: `live/notify` is now `live/send`, `traces` lists traces instead of spans
  (`traces/trace?id=` has a trace's spans), and `live` has the channels and events
  (see [dev.md](dev.md#lyn-studio-endpoints-_lynstudio))
