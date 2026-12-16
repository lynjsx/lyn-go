# `src/config`

```go
import "github.com/lyn-framework/lyn-go/src/config"
```

Zero-dependency `.env` loader and dot-notation runtime configuration store.

## API

```go
func LoadEnv(paths ...string) error
func ParseEnv(src string) map[string]string
func MaskedEnv() map[string]string            // for Lyn Studio: secrets redacted
func MaskCredentials(v string) string         // "postgres://u:••••••••@db/x"

func Env(key string, defaultVal ...string) string
func EnvInt(key string, defaultVal int) int
func EnvBool(key string, defaultVal bool) bool

func Set(path string, val any)
func Get(path string, defaultVal ...any) any
func String(path string, defaultVal ...string) string
```

## `.env` syntax

- `KEY=value # comment`, `export KEY=value`, `KEY="double \n escapes, ${VAR} expansion, may span lines"`.
- `KEY='single'` values are literal: no escapes and no `${VAR}` expansion.
- An unterminated quote (or one whose value would run into a following `KEY=` line) is kept as the
  literal text of its own line; later assignments are never swallowed.
- `${VAR}` / `${VAR:-default}` prefer a non-empty real OS environment value (the one `LoadEnv` keeps),
  then the value in the file, then the default.

## Masking

`MaskedEnv` redacts values whose key contains `secret`, `pass` (`DB_PASS`, `PASSWORD`, `PASSWD`), `pwd`,
`token`, `key`, `salt`, `private`, `dsn`, `credential`, `cert`, `auth`, `signature`, `cookie`, `session`,
or an `SK`/`PAT` segment (`STRIPE_SK`, `SK_LIVE`, `GITHUB_PAT`). Other values have URL userinfo
passwords (`DATABASE_URL=postgres://app:••••••••@db/main`) and `user:pass@` DSN passwords masked.

## Example

```go
_ = config.LoadEnv(".env", ".env.local")
config.Set("app.name", config.Env("APP_NAME", "Lyn App"))
port := config.EnvInt("PORT", 8080)
debug := config.EnvBool("APP_DEBUG", false)
```
