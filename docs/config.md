# `src/config`: settings and `.env` files

```go
import "github.com/lynjsx/lyn-go/src/config"
```

Your app needs settings that change between your laptop and production: the database address,
API keys, the debug switch. Putting them in code means editing code to deploy, and committing
passwords to git. Instead, programs read them from
[environment variables](glossary.md#environment-variable): named values such as
`DATABASE_URL=...` that the system starting the program provides. During development you list
them in a `.env` file, and `src/config` loads that file and reads the values with defaults and type
conversion (`EnvInt`, `EnvBool`). It also has a small in-memory settings store with dotted names
(`config.Set("app.name", ...)`, `config.String("app.name")`) and helpers that hide passwords when
you print settings. Use it for anything that differs per environment or is secret. Don't use it
for data users change at run time (store that in the database).

Words used on this page:

- **Environment variable**: a `NAME=value` pair given to a program by whatever starts it (your
  shell, Docker, systemd, a hosting platform). Read in Go with `os.Getenv`.
- **`.env` file**: a text file of `NAME=value` lines for local development. `config.LoadEnv` copies
  its values into the environment. Never commit a `.env` that holds real secrets.
- **Environment** (as in "production environment"): one place your app runs, such as `local`,
  `staging` or `production`, each with its own settings.

**Contents:** [Quick start](#quick-start) · [Use cases](#use-cases) ·
[Common mistakes](#common-mistakes) · [FAQ](#faq) · [Reference](#reference)

## Quick start

Read a few settings from `.env` and show one on a page.

**File: `.env`** (in the project folder, next to `lyn.json`)

```env
APP_NAME="Tea Shop"
APP_DEBUG=true
MAX_UPLOAD_MB=20
```

**File: `main.go`**

```go
package main

import (
	"log"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/config"
)

func main() {
	// Copy .env into the environment. A missing file is not an error, and a
	// variable that is already set (by your shell, Docker, ...) is never replaced.
	if err := config.LoadEnv(".env"); err != nil {
		log.Fatal(err)
	}

	name := config.Env("APP_NAME", "My Shop")       // string, with a default
	debug := config.EnvBool("APP_DEBUG", false)     // "true", "1", "yes", "on" → true
	maxUpload := config.EnvInt("MAX_UPLOAD_MB", 10) // not a number → the default

	// Make a value available to every package under a dotted name.
	config.Set("app.name", name)
	log.Printf("starting %s (debug=%v)", name, debug)

	app := lyn.FromConfig("lyn.json")
	app.MaxUploadBytes = int64(maxUpload) << 20
	app.MustRun()
}
```

**File: `ui/pages/about.lyng`** (the page at `/about`)

```go
package pages

import (
	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/config"
)

// About is the page at /about.
func About() lyn.Node {
	name := config.String("app.name", "My Shop") // set in main.go
	lyn.PageTitle("About " + name)
	return (
		<main>
			<h1>About {name}</h1>
		</main>
	)
}
```

Run `lyn serve` and open `/about`: it shows "About Tea Shop". Run `APP_NAME="Matcha Bar" lyn serve`
and it shows "About Matcha Bar", because a real environment variable beats the `.env` file.

## Use cases

### Load all settings once, into one struct, and fail fast

Use this in every app that has more than two or three settings. Reading everything in one place
means a typo or a missing secret stops the app at startup, not at 3 a.m. on the first request that
needs it.

**File: `settings/settings.go`**

```go
package settings

import (
	"fmt"
	"strings"
	"time"

	"github.com/lynjsx/lyn-go/src/config"
)

// Settings holds every setting the app needs, read once at startup.
// Other code receives a Settings value instead of reading variables itself.
type Settings struct {
	Env          string // "local", "staging" or "production"
	AppName      string
	Debug        bool
	DatabaseURL  string
	AppKey       string
	MaxUploadMB  int
	SessionHours time.Duration
}

// Load reads the .env files for the current environment, then builds Settings.
// It returns an error listing every missing required value at once.
func Load() (Settings, error) {
	env := config.Env("APP_ENV", "local")

	// The FIRST file that sets a key wins, so list the most specific file first.
	// Variables already set by the system (Docker, systemd, CI) beat every file.
	if err := config.LoadEnv(".env.local", ".env."+env, ".env"); err != nil {
		return Settings{}, err
	}

	s := Settings{
		Env:          env,
		AppName:      config.Env("APP_NAME", "My Shop"),
		Debug:        config.EnvBool("APP_DEBUG", env == "local"),
		DatabaseURL:  config.Env("DATABASE_URL", "file:app.db"),
		AppKey:       config.Env("APP_KEY"),
		MaxUploadMB:  config.EnvInt("MAX_UPLOAD_MB", 10),
		SessionHours: time.Duration(config.EnvInt("SESSION_HOURS", 12)) * time.Hour,
	}

	var missing []string
	if len(s.AppKey) < 32 {
		missing = append(missing, "APP_KEY (at least 32 characters)")
	}
	if env == "production" && strings.HasPrefix(s.DatabaseURL, "file:") {
		missing = append(missing, "DATABASE_URL (production needs a real database)")
	}
	if len(missing) > 0 {
		return s, fmt.Errorf("missing settings: %s", strings.Join(missing, ", "))
	}
	return s, nil
}
```

**File: `main.go`** (`app` is the module name in `go.mod`)

```go
package main

import (
	"log"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/config"

	"app/settings"
)

func main() {
	s, err := settings.Load()
	if err != nil {
		log.Fatal(err) // stop now, not at the first request that needs the value
	}

	// Values that pages and other packages read with config.String("app.name").
	config.Set("app.name", s.AppName)
	config.Set("app.env", s.Env)

	// Log the database URL without its password.
	log.Printf("env=%s db=%s", s.Env, config.MaskCredentials(s.DatabaseURL))

	app := lyn.FromConfig("lyn.json")
	app.MaxUploadBytes = int64(s.MaxUploadMB) << 20
	app.MustRun() // listens on LYN_ADDR (default 127.0.0.1:8080)
}
```

### Read settings per environment

Use this when local, staging and production need different values. With the `Load` function above,
`APP_ENV` picks the files:

```text
.env.local         your personal overrides on this machine; never committed
.env.staging       values for APP_ENV=staging
.env.production    values for APP_ENV=production (on servers, real variables are usually better)
.env               shared defaults for every environment
```

```bash
APP_ENV=staging ./myapp     # reads .env.local, then .env.staging, then .env (first one wins)
```

`APP_ENV` itself must come from the real environment: it is read before any file is loaded.

Lyn's own switch between development and production reads `APP_ENV` and `LYN_ENV`: `development`, `dev`, `local`, `test`
and `testing` are development (in any case), every other name is production, `staging` too. A name other than
`production` and `prod` gets a warning in the log, since it may be a typing mistake. With neither variable the app runs as in
development, but a binary that `lyn build` made runs in production.

On a server, prefer real environment variables over files: set them in your systemd unit, Docker
`environment:` section or hosting dashboard. `LoadEnv` skips missing files, so the same binary
works with or without them.

### Show something only outside production

Use the dotted store for values many packages need, such as the environment name.

**File: `ui/pages/about.lyng`**

```go
package pages

import (
	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/config"
)

// About is the page at /about.
func About() lyn.Node {
	name := config.String("app.name", "My Shop") // set in main.go
	env := config.String("app.env", "local")
	lyn.PageTitle("About " + name)
	return (
		<main>
			<h1>About {name}</h1>
			{env != "production" ? <p class="banner">You are on the {env} environment.</p> : nil}
		</main>
	)
}
```

`config.String` returns the default when the value is missing **or is not a string**. For other
types use `config.Get` with a checked type assertion:

```go
config.Set("shop.tax_rate", 0.12)

rate, ok := config.Get("shop.tax_rate").(float64)
if !ok {
	rate = 0 // missing, or set with another type
}
```

### Change the address and port

Use `LYN_ADDR`. `app.MustRun()` and `app.ListenAndServe("")` read it; the default is
`127.0.0.1:8080`, which only accepts connections from the same machine.

```env
# .env on a server or in a container: accept connections from other machines
LYN_ADDR=0.0.0.0:3000
```

Because `LoadEnv` never replaces a variable that is already set, this also works under
`lyn serve`, which sets `LYN_ADDR` (and `LYN_HOT=1`) for the app it starts. If your host gives you
a `PORT` variable instead, convert it in `main.go`:

```go
if port := config.EnvInt("PORT", 0); port > 0 {
	log.Fatal(app.ListenAndServe(fmt.Sprintf("0.0.0.0:%d", port)))
}
app.MustRun()
```

Both give every connection the same limits: 10 seconds and 64 KiB for the request headers, 120 seconds for an idle
connection, and at least 8 KiB/s for a request body after its first 30 seconds. Responses have no time limit. If you
start your own `http.Server`, wrap it: `lyn.HardenServer(&http.Server{Addr: addr, Handler: app})`. Limits you set
yourself are kept.

Pages and endpoints that are guarded, or requested with a cookie or an `Authorization` header, are sent with
`Cache-Control: private, no-cache`, so a CDN or proxy never shows one user's page to another. Set your own
`Cache-Control` in the handler to change that.

### Keep secrets out of git

Use this layout in every project.

**File: `.gitignore`**

```text
.env
.env.*
!.env.example
```

**File: `.env.example`** (committed: lists every variable, with fake values)

```env
APP_ENV=local
APP_NAME="Tea Shop"
APP_KEY=change-me-to-the-output-of-openssl-rand-hex-32
DATABASE_URL=postgres://app:change-me@127.0.0.1:5432/shop?sslmode=disable
```

A new teammate runs `cp .env.example .env` and fills in real values. Generate random secrets with
`openssl rand -hex 32`. If a real secret was ever committed, change it: deleting the file later
doesn't remove it from git history.

### Multi-line values and references to other variables

Use double quotes for values that span lines (PEM keys, certificates) and `${NAME:-default}` to
build one value from another.

```env
# Double quotes: \n escapes and ${...} expansion work, and the value may span lines.
PRIVATE_KEY="-----BEGIN KEY-----
abc
-----END KEY-----"

# ${API_HOST} if it is set and not empty, otherwise the text after :-
API_URL=${API_HOST:-https://api.example.com}/v1

# Single quotes: taken literally, no expansion
GREETING='Costs ${5} today'

export SHELL_STYLE=works   # "export " is allowed and ignored; text after " #" is a comment
```

`config.Env("API_URL")` returns `https://api.example.com/v1` when `API_HOST` is not set.

### Test code that reads settings

Use `t.Setenv` in tests: it sets a variable for one test and puts the old value back afterwards.

**File: `settings/settings_test.go`**

```go
package settings

import (
	"strings"
	"testing"
)

func TestLoad(t *testing.T) {
	// t.Setenv sets a variable for this test only and restores it afterwards.
	t.Setenv("APP_ENV", "production")
	t.Setenv("APP_KEY", "short")
	t.Setenv("DATABASE_URL", "")

	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "APP_KEY") || !strings.Contains(err.Error(), "DATABASE_URL") {
		t.Fatalf("want both missing settings, got %v", err)
	}

	t.Setenv("APP_KEY", strings.Repeat("k", 32))
	t.Setenv("DATABASE_URL", "postgres://app:change-me@db/shop")
	t.Setenv("SESSION_HOURS", "2")
	s, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if s.Debug || s.SessionHours.Hours() != 2 {
		t.Fatalf("unexpected settings: %+v", s)
	}
}
```

`t.Setenv` can't be combined with `t.Parallel()`, because environment variables are shared by the
whole process.

## Common mistakes

| Symptom | Cause | Fix |
|---|---|---|
| A value in `.env.local` is ignored after `LoadEnv(".env", ".env.local")` | The **first** file that sets a key wins (each file only fills variables that are still unset). | List the overriding file first: `config.LoadEnv(".env.local", ".env")`. |
| A value in `.env` is ignored | The variable is already set in your shell or by the platform, and real variables always win. | `echo $NAME` / `unset NAME`, or change it where it is set. |
| `config.Env("X")` is empty although `.env` has it | `LoadEnv` ran after the code that read `X` (for example in a package-level `var`), or it couldn't find the file because the program started in another folder. | Call `LoadEnv` first thing in `main()`, and start the app from the project folder (or pass an absolute path). |
| `EnvInt("PORT", 8080)` returns 8080 although `PORT` is set | The value isn't a whole number (`PORT=8O` with a letter O, `PORT=80.5`), and `EnvInt` returns the default without an error. | Check the value; when a setting must be valid, parse it yourself with `strconv.Atoi(config.Env("PORT"))` and handle the error. |
| `APP_DEBUG=True` turns debug off | `EnvBool` accepts `1/true/yes/on` and `0/false/no/off` in any case; anything else returns the default. `True` works; `enabled` doesn't. | Use one of the accepted words. |
| A value containing `#` is cut short | ` #` (space or tab, then `#`) starts a comment in unquoted values. | Quote the value: `PASSWORD="abc #123"`. |
| `${HOME}` shows up literally | Single-quoted values are not expanded. | Use double quotes or no quotes. |
| `config.String("limits.max")` returns the default | The value was set as a number (`config.Set("limits.max", 10)`). | Use `config.Get(...).(int)` with the two-value form, or store it as a string. |
| A secret appears in logs | The value was printed directly. | Print `config.MaskCredentials(v)` for URLs/DSNs, and never log values whose name contains `KEY`, `SECRET`, `TOKEN` or `PASSWORD`. |

## FAQ

**Does Lyn read `.env` by itself?** No. Your `main()` calls `config.LoadEnv` (the `lyn new`
template already does). Lyn itself reads only a few variables directly from the environment, such
as `LYN_ADDR`, `LYN_HOT` and `APP_KEY` (used by `src/auth` OAuth).

**Can I reload settings without restarting?** `LoadEnv` can be called again, but it never replaces
variables it already set, so changed values in the file are not picked up. Restart the app to apply
new settings.

**Should I use `config.Set`/`config.Get` or my own struct?** A struct (first use case) is typed and
checked by the compiler, so prefer it for most settings. `config.Set` is handy for a few values that
`.lyng` pages read and that you don't want to pass through every function.

**What does Lyn Studio show?** Studio's environment view uses `config.MaskedEnv()`: the values
loaded from `.env` files, with secrets replaced by `••••••••`. Variables that came only from the
real environment are not listed.

**Is there YAML, TOML or JSON config support?** No. Read such a file yourself (`encoding/json` from
the standard library works) and store the values with `config.Set`, or in your settings struct.

## Reference

### API

```go
func LoadEnv(paths ...string) error              // default path ".env"; missing files are skipped
func ParseEnv(src string) map[string]string      // parse .env text without touching the environment
func MaskedEnv() map[string]string               // loaded .env values, secrets redacted
func PartlyMaskedEnv() []EnvEntry                // for Lyn Studio: {Key, Value, Masked}, sorted; middle of secrets hidden
func MaskMiddle(v string) string                 // "sk_l••••••••3f9a"; under 8 characters "••••••••"
func LoadedEnv(key string) (string, bool)        // a value loaded from a .env file, not the process environment
func MaskCredentials(v string) string            // "postgres://u:••••••••@db/x"

func Env(key string, defaultVal ...string) string // OS value, then the last loaded .env value, then the default
func EnvInt(key string, defaultVal int) int       // default when missing or not an integer
func EnvBool(key string, defaultVal bool) bool    // 1/true/yes/on, 0/false/no/off (any case), else default

func Set(path string, val any)                 // dotted path, e.g. "app.name"
func Get(path string, defaultVal ...any) any   // nil (or the default) when missing
func String(path string, defaultVal ...string) string // default when missing or not a string
```

### Loading rules

- `LoadEnv` reads each file in order and sets a variable only when it is **not already set** in
  the process environment. So real environment variables beat every file, and among the files the
  **first** one that sets a key wins.
- `Env` treats an empty value as missing. When the OS value is empty or unset, it falls back to the
  value remembered from the files (if several files set the key, the one loaded last), then to the
  default. Because `LoadEnv` also copies values into the OS environment, the usual result is the
  first file's value; the fallback only matters when the OS value is set to `""`.
- `Set` and `Get` live in memory only; they never read or change environment variables. `Set` on a
  path that runs through a non-map value replaces that value with a map.

### `.env` syntax

- `KEY=value # comment`, `export KEY=value`, `KEY="double \n escapes, ${VAR} expansion, may span lines"`.
- `KEY='single'` values are literal: no escapes and no `${VAR}` expansion.
- Blank lines and lines starting with `#` are ignored. A comment after a value needs a space or a tab in front of its `#`.
- The file is UTF-8, with or without a byte order mark; one that isn't valid UTF-8 is read as Latin-1. A file that is
  there and can't be read (no permission, a folder, UTF-16) is an error of `LoadEnv`, which it also logs, and the app
  runs as in production until it can be read: the file may have said so.
- An unterminated quote (or one whose value would run into a following `KEY=` line) is kept as the
  literal text of its own line; later assignments are never swallowed.
- `${VAR}` / `${VAR:-default}` prefer a non-empty real OS environment value (the one `LoadEnv` keeps),
  then the value in the file, then the default.

### Masking

`MaskedEnv` redacts values whose key contains `secret`, `pass` (`DB_PASS`, `PASSWORD`, `PASSWD`), `pwd`,
`token`, `key`, `salt`, `private`, `dsn`, `credential`, `cert`, `auth`, `signature`, `cookie`, `session`,
or an `SK`/`PAT` segment (`STRIPE_SK`, `SK_LIVE`, `GITHUB_PAT`). Other values have URL userinfo
passwords (`DATABASE_URL=postgres://app:••••••••@db/main`) and `user:pass@` DSN passwords masked.

`PartlyMaskedEnv`, which Lyn Studio's `.env` view uses, uses the same key rule but keeps the ends of a
secret so two values can be told apart: `MaskMiddle` counts characters (not bytes) and hides a value under
8 characters whole, keeps 2 characters at each end of one of 8 to 15 (`ab••••••••yz`) and 4 at each end of a
longer one (`sk_l••••••••3f9a`). Other values have URL and DSN passwords hidden as above; `Masked` is true
whenever the value shown is not the full value. Studio fetches a full value only when you press **Unmask** or
**Copy** (`LoadedEnv`, through `POST /_lyn/studio/api/env/reveal`).

`MaskCredentials` alone masks only the password part of a URL (`postgres://app:••••••••@db:5432/shop`)
or of a `user:password@...` DSN (`app:••••••••@tcp(127.0.0.1:3306)/app`), and returns other text
unchanged.

### Short example

```go
_ = config.LoadEnv(".env.local", ".env") // the first file that sets a key wins
config.Set("app.name", config.Env("APP_NAME", "Lyn App"))
port := config.EnvInt("PORT", 8080)
debug := config.EnvBool("APP_DEBUG", false)
```
