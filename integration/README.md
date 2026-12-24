# Real-database integration tests

This separate Go module (`lyn-integration`) runs the at-least-once and locking guarantees of `src/queue`,
`src/workflow` and `src/db` against real **PostgreSQL** and **MySQL/MariaDB** servers. It lives outside the
root module so `github.com/lynjsx/lyn-go` keeps zero external dependencies; the drivers
(`github.com/jackc/pgx/v5`, `github.com/go-sql-driver/mysql`) are required only here, and
`replace github.com/lynjsx/lyn-go => ..` tests the working tree.

Those tests **skip** unless a DSN is set, so `go test ./...` is safe anywhere. The tests of SQLite (`modernc.org/sqlite`, in
temporary folders) always run:

| Variable                | Example                                                   |
| ----------------------- | --------------------------------------------------------- |
| `LYN_TEST_POSTGRES_DSN` | `postgres://postgres@127.0.0.1:5432/lyn_it?sslmode=disable` |
| `LYN_TEST_MYSQL_DSN`    | `root@tcp(127.0.0.1:3306)/lyn_it?parseTime=true`          |
| `LYN_TEST_REDIS_ADDR` | `127.0.0.1:6379` (live events and the cache; keys that begin with `lyn_it:`) |

Each test runs once per configured engine. Use an **empty, throwaway database**: the tests drop and recreate
`_lyn_jobs`, `_lyn_failed_jobs`, `_lyn_workflow_runs`, `_lyn_migrations`, `_lyn_migration_lock`, `_lyn_live_events`, `live_orders` and `it_*`, and make and drop the role `lyn_it_app` on PostgreSQL.

```bash
cd integration
LYN_TEST_POSTGRES_DSN='postgres://postgres@127.0.0.1:5432/lyn_it?sslmode=disable' \
LYN_TEST_MYSQL_DSN='root@tcp(127.0.0.1:3306)/lyn_it?parseTime=true' \
go test -race -count=1 -v ./...
```

## Throwaway servers (no Docker, no system services)

```bash
D=$(mktemp -d)
# PostgreSQL
initdb -D $D/pg -U postgres --auth=trust
pg_ctl -D $D/pg -o "-p 55432 -k $D -c listen_addresses=127.0.0.1" -l $D/pg.log start
psql -h $D -p 55432 -U postgres -c 'create database lyn_it'
# MariaDB / MySQL
mariadb-install-db --no-defaults --datadir=$D/my --auth-root-authentication-method=normal --skip-test-db
mariadbd --no-defaults --datadir=$D/my --port=53306 --bind-address=127.0.0.1 --socket=$D/my.sock --pid-file=$D/my.pid &
mariadb --no-defaults -S $D/my.sock -uroot -e 'create database lyn_it'
# ... run the tests with ports 55432 / 53306, then:
pg_ctl -D $D/pg stop; kill $(cat $D/my.pid)
```

## What is covered

| Test | Guarantee |
| ---- | --------- |
| `TestQueueConcurrentPopClaimsEachJobOnce` | 8 pools race `Pop` on 300 jobs (and on first-use `CREATE TABLE`/`ALTER`/unique index): no job claimed twice, none lost |
| `TestQueueWorkersProcessEachJobExactlyOnce` | 8 `Manager`s × 2 workers while dispatching concurrently: each of 400 jobs runs exactly once, tables end empty |
| `TestQueueExpiredReservationIsRedelivered` | a crashed worker's reservation expires and is redelivered; the stale token is fenced (`ErrReservationLost`); same-second heartbeat succeeds |
| `TestQueueHeartbeatKeepsLongJobReserved` | a job longer than `VisibilityTimeout` stays reserved via heartbeats and runs once |
| `TestQueueRetryAndDeadLetter` | backoff retry, dead-lettering, reclaimed-exhausted job, `RetryFailed` raced by 6 pools (one winner), concurrent `PushUnique` |
| `TestWorkflowLeaseSingleHolder` | 8 journals contend for one run lease: never two holders, renewals succeed |
| `TestWorkflowLeaseExpiryTakeover` | expired lease takeover; the old owner can neither renew nor release |
| `TestWorkflowConcurrentEnginesRunStepsOnce` | 8 engines `Tick` and `Signal` 16 runs concurrently: each step runs once, never concurrently |
| `TestMigrationLockConcurrentMigrators` | 8 migrators on a fresh database, twice: each migration applied once, correct batches, lock released, rollback |
| `TestMigrationLockHeldAndStale` | a live lock blocks (`ErrMigrationLocked`), an expired one is taken over |
| `TestDialectSchemaAndQueries` | `CreateTable` for every column kind, placeholders, the three `Upsert` forms, `LockForUpdate`, savepoints |
| `TestSchemaKindsColumnsAndAggregates` | decimal, date, JSON, enum and foreign-key columns, `Columns`, `GroupBy`/`Having` and the aggregates |
| `TestTheFirstLiveEventsOfSeveralProcesses` | the first live events of several processes that start together: the table and the number it begins with are made in one step |
| `TestLiveEventsInATableThatIsThere` | the events of an older version's table: the numbers go on |
| `TestCrudPageOf...` | generated CRUD pages on real tables: secrets, a table called `order`, large ids, writes that a trigger leaves out, defaults |
| `TestDatabaseOfV0101` | a database made with v0.10.1 goes on |
| `TestSQLite...` | a SQLite file that is replaced, deleted or damaged while the app runs; foreign keys on every connection |
| `TestDatabaseSessions` | sessions in the database: shared by two managers, changed and revoked in both, expired rows pruned |
| `TestRepoRelationsAndDirtyTracking` | the four relations with `With`, and `Edit`/`Save` writing only the changed columns |
| `TestConcurrentCreateTableWithIndex` | 8 pools run `CreateTable` with a secondary index at once (first deploy): all succeed |
| `TestStudioReadsASecondDatabase` | Studio on a second database: its own rows, no writes, its own migrations, and no table made by looking |
| `TestColumnsForAUserWhoMayOnlyRead` | the primary key is known to a user with only `SELECT`, every column of a composite one |
| `TestRolesThatAreGone` | roles and groups on both servers; an unknown or just deleted role is never stored |
| `TestQueueAndWorkflowSchemaUpgrade` | pre-v0.8 queue/workflow tables are upgraded in place; envelope fields round-trip |

Last verified with PostgreSQL 17.11 and MariaDB 12.3.3 (pgx v5.12.0, go-sql-driver/mysql v1.10.1).
Oracle MySQL 8.x has not been run yet. `CreateTable` no longer relies on `CREATE INDEX IF NOT EXISTS`
on MySQL (MariaDB-only syntax); it checks `information_schema.statistics` instead.
