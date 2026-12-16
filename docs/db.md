# `src/db`

```go
import "github.com/lynjsx/lyn-go/src/db"
```

Multi-dialect (`sqlite`, `postgres`, `mysql`, `sqlsrv`) SQL connection wrapper, lazy connection registration, injection-hardened fluent query builder (`LockForUpdate`, `Upsert`), live read/write hooks, typed `Repo[T]` CRUD with fillable/hidden/timestamps/soft-deletes, batch eager loaders, schema migrations, and seeders.

## Dialects & Key Types

```go
type Dialect string

const (
    DialectSQLite    Dialect = "sqlite"
    DialectPostgres  Dialect = "postgres"
    DialectMySQL     Dialect = "mysql"
    DialectSQLServer Dialect = "sqlsrv"
)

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
    Action string
    ID     any
    Values map[string]any
}
```

## Connections, Hooks & Transactions

```go
func Connect(driver, dsn string, name ...string) (*Connection, error)
func Register(driver, dsn string, name ...string) // lazy: opens on first Get/Default call
func IsConnected(name ...string) bool             // checks without triggering lazy open
func RegisterDB(driver string, sqlDB *sql.DB, name ...string) *Connection
func Default() *Connection
func Get(name string) *Connection

// Global zero-allocation atomic read/write hooks (used by src/live)
func SetReadHook(fn func(ctx context.Context, ev ReadEvent))
func SetWriteHook(fn func(ctx context.Context, ev WriteEvent))

func (c *Connection) EnableWAL(ctx context.Context) error // SQLite WAL + synchronous=NORMAL
func (c *Connection) Table(name string) *Query
func (c *Connection) Exec(ctx context.Context, query string, args ...any) (sql.Result, error)
func (c *Connection) QueryRows(ctx context.Context, query string, args ...any) ([]map[string]any, error)
func (c *Connection) Transaction(ctx context.Context, fn func(ctx context.Context) error) error // supports nested SAVEPOINTs / SAVE TRANSACTION
func (c *Connection) TransactionWithOptions(ctx context.Context, opts TxOptions, fn func(ctx context.Context) error) error
func (c *Connection) CreateTable(ctx context.Context, name string, build func(t *TableBlueprint)) error
func (c *Connection) DropTableIfExists(ctx context.Context, name string) error
func (c *Connection) QuoteIdent(ident string) (string, error)
func (c *Connection) InTransaction(ctx context.Context) bool
func (c *Connection) OnQuery(fn func(QueryLogEntry))                 // single legacy slot
func (c *Connection) AddQueryHook(fn func(QueryLogEntry)) (remove func()) // additive, preferred
func (c *Connection) QueryLog() []QueryLogEntry
func (c *Connection) ClearQueryLog()
func (c *Connection) Tables(ctx context.Context) ([]string, error)
func (c *Connection) Seed(ctx context.Context, seeders ...Seeder) error
func RedactArgs(args []any) []any
func SplitSQL(script string, d Dialect) []string

// Connection.LogBindings bool — keep plaintext bound args in the query log/hooks (default false)
```

### Transactions

- `fn` returning an error, panicking or calling `runtime.Goexit` rolls the transaction (or savepoint)
  back; panics are re-raised after the rollback. With `Immediate: true` a failed `COMMIT` is rolled
  back, and a pinned connection whose `ROLLBACK` fails is discarded instead of being returned to the pool.
- A transaction context belongs to the `Connection` that opened it (or another `Connection` wrapping
  the same `*sql.DB`). Passing it to an unrelated connection runs that query outside the transaction
  on that connection, and `other.Transaction(txCtx, ...)` opens a real transaction on `other`; both
  transactions stay reachable from the inner context.

### Query log & hooks

The in-memory query log (last 200 statements) and every hook receive **redacted** bound arguments by
default: each value becomes a type placeholder such as `"<string>"`, `"<int64>"` or `"<nil>"`, so
passwords, tokens and PII are never retained or forwarded to Studio/trace exporters. Set
`conn.LogBindings = true` (local debugging only, before concurrent use) to keep plaintext copies.

`OnQuery` is a single slot kept for compatibility; `AddQueryHook` registers any number of listeners
(Studio profiler, tracing, metrics) and returns a remover. `trace.InstrumentAll` uses `AddQueryHook`.

## Fluent Query Builder

```go
func Table(name string) *Query // uses Default()
func (q *Query) Select(cols ...string) *Query
func (q *Query) Where(col, op string, val any) *Query
func (q *Query) WhereEq(col string, val any) *Query
func (q *Query) OrWhere(col, op string, val any) *Query
func (q *Query) WhereIn(col string, vals []any) *Query
func (q *Query) WhereNull(col string) *Query
func (q *Query) WhereNotNull(col string) *Query
func (q *Query) Join(table, left, right string) *Query
func (q *Query) LeftJoin(table, left, right string) *Query
func (q *Query) OrderBy(col, dir string) *Query
func (q *Query) Limit(n int) *Query
func (q *Query) Offset(n int) *Query
func (q *Query) LockForUpdate() *Query // FOR UPDATE (Postgres/MySQL) / WITH (UPDLOCK, ROWLOCK) (SQL Server)
func (q *Query) ToSelectSQL() (string, []any, error)
func (q *Query) Get(ctx context.Context) ([]map[string]any, error)
func (q *Query) First(ctx context.Context) (map[string]any, error)
func (q *Query) Count(ctx context.Context) (int64, error)
func (q *Query) Insert(ctx context.Context, values map[string]any) (sql.Result, error)
func (q *Query) Upsert(ctx context.Context, values map[string]any, conflictCols []string, updateCols []string) (sql.Result, error)
func (q *Query) Update(ctx context.Context, values map[string]any) (sql.Result, error)
func (q *Query) Delete(ctx context.Context) (sql.Result, error)
```

- `Upsert` emits `ON CONFLICT (...) DO UPDATE SET ...` (or `DO NOTHING` when `updateCols` is empty `[]string{}`) on SQLite/Postgres, `ON DUPLICATE KEY UPDATE` on MySQL, and `MERGE INTO ... WITH (HOLDLOCK)` on SQL Server. Passing `updateCols == nil` updates all non-conflict columns.
- `DialectSQLServer` (`sqlsrv` / `mssql` / `sqlserver`) uses `[ident]` quoting, `@p1` placeholders, `TOP N` / `OFFSET ... FETCH NEXT`, `WITH (UPDLOCK, ROWLOCK)`, and `SAVE TRANSACTION` / `ROLLBACK TRANSACTION`.

## Typed `Repo[T]` & Eager Loaders

```go
type Repo[T any] struct {
    Conn        *Connection
    TableName   string
    PrimaryKey  string
    Fillable    []string // only these columns are mass-assignable
    Guarded     []string // never assignable ("*" = none); everything else allowed when Fillable is empty
    Unguarded   bool     // explicit opt-out: allow every column except the primary key
    Hidden      []string
    Timestamps  bool
    SoftDeletes bool
}
var ErrMassAssignment error
func NewRepo[T any](conn *Connection, table string) *Repo[T]
func (r *Repo[T]) All(ctx context.Context) ([]T, error)
func (r *Repo[T]) Find(ctx context.Context, id any) (T, bool, error)
func (r *Repo[T]) FindOrFail(ctx context.Context, id any) (T, error) // HTTP 404 *lyn.RpcError
func (r *Repo[T]) Create(ctx context.Context, attrs map[string]any) (int64, error)
func (r *Repo[T]) Update(ctx context.Context, id any, attrs map[string]any) error
func (r *Repo[T]) Delete(ctx context.Context, id any) error
func (r *Repo[T]) Restore(ctx context.Context, id any) error

// Mass assignment is deny-by-default: Create/Update return ErrMassAssignment when neither Fillable
// nor Guarded is set and Unguarded is false. The primary key is always stripped from attrs.

// Batch relation loaders (prevents N+1 queries)
func EagerLoadHasMany[P, C any, K comparable](...) error
func EagerLoadHasOne[P, C any, K comparable](...) error
func EagerLoadBelongsTo[C, O any, K comparable](...) error
func EagerLoadBelongsToMany[P, R any, PK, RK comparable](...) error
```

## Migrations & Seeders

```go
type Migration struct {
    Name    string
    Up      func(ctx context.Context, c *Connection) error
    Down    func(ctx context.Context, c *Connection) error
    UpSQL   string
    DownSQL string
}
type Migrator struct {
    Conn        *Connection
    Dir         string
    Migrations  []Migration
    LockWait    time.Duration // wait for another migrator's lock (default 60s; <0 = fail fast)
    LockTTL     time.Duration // lock lease, renewed every TTL/3 while running (default 10m)
    DisableLock bool
}
var ErrMigrationLocked error
func NewMigrator(conn *Connection, dir string, codeMigrations ...Migration) *Migrator
func (m *Migrator) Migrate(ctx context.Context) ([]string, error)
func (m *Migrator) Rollback(ctx context.Context, steps int) ([]string, error)
func (m *Migrator) Status(ctx context.Context) ([]MigrationStatus, error)
```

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

`TableBlueprint` column helpers: `ID`, `String`, `Text`, `Integer`, `BigInteger`, `Float`, `Boolean`, `Timestamp`, `Timestamps`, `SoftDeletes`, `Index`. `ColumnDef` modifiers: `SetNullable()`, `SetUnique()`, `SetDefault(sqlExpr)`.

## Zero-Dependency `database/sql` Driver Setup

`lyn-go` itself has **zero external dependencies** — `src/db` works with Go's standard `database/sql` interface so your app imports only the SQL driver it actually uses:

```go
// SQLite (pure Go, no CGO): go get modernc.org/sqlite
import _ "modernc.org/sqlite"
conn, _ := db.Connect("sqlite", "file:app.db?_pragma=busy_timeout(5000)")
_ = conn.EnableWAL(ctx)

// PostgreSQL: go get github.com/jackc/pgx/v5
import _ "github.com/jackc/pgx/v5/stdlib"
db.Register("pgx", os.Getenv("DATABASE_URL")) // opens lazily on first db.Default()

// MySQL: go get github.com/go-sql-driver/mysql
import _ "github.com/go-sql-driver/mysql"
conn, _ := db.Connect("mysql", "user:pass@tcp(127.0.0.1:3306)/app?parseTime=true")

// SQL Server: go get github.com/microsoft/go-mssqldb
import _ "github.com/microsoft/go-mssqldb"
conn, _ := db.Connect("sqlserver", "sqlserver://sa:Pass@127.0.0.1:1433?database=app")
```

For zero-dependency local tutorials or unit tests without any third-party driver, you can also register an in-memory `database/sql/driver` via `sql.Register(...)` and wrap it with `db.RegisterDB(...)` (see `examples/bank/core/memdriver.go`).
