package cache

import (
	"context"
	"database/sql"
	"encoding/base64"
	"fmt"
	"strconv"
	"time"

	"github.com/lynjsx/lyn-go/internal/owntable"
	"github.com/lynjsx/lyn-go/src/db"
)

// DatabaseStore stores cache entries inside a SQL `_lyn_cache` table via db.Connection.
type DatabaseStore struct {
	Conn  *db.Connection
	Table string
	own   owntable.Table
}

// NewDatabaseStore creates a SQL-backed cache Store.
func NewDatabaseStore(conn *db.Connection, table ...string) *DatabaseStore {
	tbl := "_lyn_cache"
	if len(table) > 0 && table[0] != "" {
		tbl = table[0]
	}
	return &DatabaseStore{Conn: conn, Table: tbl}
}

// use runs do, which needs the table: it is made before that where it isn't there.
func (d *DatabaseStore) use(ctx context.Context, do func() error) error {
	return d.own.Use(ctx, d.Conn, d.Table, func(missing bool) error {
		if !missing {
			return nil
		}
		return d.Conn.CreateTable(ctx, d.Table, func(t *db.TableBlueprint) {
			t.String("cache_key").SetUnique()
			t.Text("value")
			t.Integer("expires_at")
		})
	}, do)
}

func (d *DatabaseStore) Get(ctx context.Context, key string) ([]byte, error) {
	var row map[string]any
	err := d.use(ctx, func() (err error) {
		row, err = d.Conn.Table(d.Table).WhereEq("cache_key", key).First(ctx)
		return err
	})
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, ErrMiss
	}
	exp := toInt64(row["expires_at"])
	if exp > 0 && time.Now().Unix() > exp {
		// Only delete the row we saw expire: a concurrent Put with a new expiry survives.
		_, _ = d.Conn.Table(d.Table).WhereEq("cache_key", key).WhereEq("expires_at", exp).Delete(ctx)
		return nil, ErrMiss
	}
	return decodeValue(row["value"]), nil
}

func decodeValue(v any) []byte {
	rawStr := fmt.Sprint(v)
	b, err := base64.StdEncoding.DecodeString(rawStr)
	if err != nil {
		return []byte(rawStr)
	}
	return b
}

// sqlNames returns the quoted table and column identifiers used by the raw statements.
func (d *DatabaseStore) sqlNames() (tbl, key, val, exp string, err error) {
	if tbl, err = d.Conn.QuoteIdent(d.Table); err != nil {
		return
	}
	key, _ = d.Conn.QuoteIdent("cache_key")
	val, _ = d.Conn.QuoteIdent("value")
	exp, _ = d.Conn.QuoteIdent("expires_at")
	return
}

func (d *DatabaseStore) ph(i int) string {
	switch d.Conn.Dialect {
	case db.DialectPostgres:
		return "$" + strconv.Itoa(i)
	case db.DialectSQLServer:
		return "@p" + strconv.Itoa(i)
	default:
		return "?"
	}
}

// Put atomically inserts or replaces key with a single dialect-specific upsert
// (ON CONFLICT on SQLite/Postgres, ON DUPLICATE KEY on MySQL, MERGE on SQL Server),
// so concurrent readers never observe a missing key and concurrent writers never
// collide on the unique cache_key index.
func (d *DatabaseStore) Put(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	var exp int64
	if ttl > 0 {
		exp = time.Now().Add(ttl).Unix()
	}
	return d.use(ctx, func() error { return d.upsert(ctx, key, base64.StdEncoding.EncodeToString(value), exp) })
}

func (d *DatabaseStore) upsert(ctx context.Context, key, encoded string, exp int64) error {
	tbl, k, v, e, err := d.sqlNames()
	if err != nil {
		return err
	}
	var q string
	switch d.Conn.Dialect {
	case db.DialectMySQL:
		q = fmt.Sprintf("INSERT INTO %s (%s, %s, %s) VALUES (?, ?, ?) ON DUPLICATE KEY UPDATE %s = VALUES(%s), %s = VALUES(%s)",
			tbl, k, v, e, v, v, e, e)
	case db.DialectSQLServer:
		q = fmt.Sprintf("MERGE INTO %s WITH (HOLDLOCK) AS tgt USING (SELECT @p1 AS cache_key, @p2 AS value, @p3 AS expires_at) AS src "+
			"ON tgt.%s = src.cache_key WHEN MATCHED THEN UPDATE SET tgt.%s = src.value, tgt.%s = src.expires_at "+
			"WHEN NOT MATCHED THEN INSERT (%s, %s, %s) VALUES (src.cache_key, src.value, src.expires_at);",
			tbl, k, v, e, k, v, e)
	default: // SQLite (3.24+) and Postgres
		q = fmt.Sprintf("INSERT INTO %s (%s, %s, %s) VALUES (%s, %s, %s) ON CONFLICT (%s) DO UPDATE SET %s = excluded.%s, %s = excluded.%s",
			tbl, k, v, e, d.ph(1), d.ph(2), d.ph(3), k, v, v, e, e)
	}
	_, err = d.Conn.Exec(ctx, q, key, encoded, exp)
	return err
}

func (d *DatabaseStore) Delete(ctx context.Context, key string) error {
	return d.use(ctx, func() error {
		_, err := d.Conn.Table(d.Table).WhereEq("cache_key", key).Delete(ctx)
		return err
	})
}

// incrementAttempts bounds the retries of an Increment transaction that lost an
// insert race (unique violation) or a deadlock.
const incrementAttempts = 5

// Increment atomically adds delta to the integer stored at key inside one
// transaction: the row is read under a write lock (BEGIN IMMEDIATE on SQLite,
// SELECT ... FOR UPDATE on Postgres/MySQL, UPDLOCK/HOLDLOCK on SQL Server), then
// updated in place so a live key keeps its expiry; a missing or expired key starts
// from 0 and never expires. Lost insert races are retried.
func (d *DatabaseStore) Increment(ctx context.Context, key string, delta int64) (next int64, err error) {
	err = d.use(ctx, func() (err error) {
		next, err = d.increment(ctx, key, delta)
		return err
	})
	return next, err
}

func (d *DatabaseStore) increment(ctx context.Context, key string, delta int64) (int64, error) {
	tbl, k, v, e, err := d.sqlNames()
	if err != nil {
		return 0, err
	}
	sel := fmt.Sprintf("SELECT %s, %s FROM %s WHERE %s = %s", v, e, tbl, k, d.ph(1))
	switch d.Conn.Dialect {
	case db.DialectPostgres, db.DialectMySQL:
		sel += " FOR UPDATE"
	case db.DialectSQLServer:
		sel = fmt.Sprintf("SELECT %s, %s FROM %s WITH (UPDLOCK, HOLDLOCK) WHERE %s = %s", v, e, tbl, k, d.ph(1))
	}
	upd := fmt.Sprintf("UPDATE %s SET %s = %s, %s = %s WHERE %s = %s", tbl, v, d.ph(1), e, d.ph(2), k, d.ph(3))
	ins := fmt.Sprintf("INSERT INTO %s (%s, %s, %s) VALUES (%s, %s, %s)", tbl, k, v, e, d.ph(1), d.ph(2), d.ph(3))

	var next int64
	for attempt := 0; attempt < incrementAttempts; attempt++ {
		err = d.Conn.TransactionWithOptions(ctx, db.TxOptions{Immediate: true}, func(tx context.Context) error {
			rows, err := d.Conn.QueryRows(tx, sel, key)
			if err != nil {
				return err
			}
			now := time.Now().Unix()
			if len(rows) == 0 {
				next = delta
				_, err = d.Conn.Exec(tx, ins, key, encodeInt(next), int64(0))
				return err
			}
			exp := toInt64(rows[0]["expires_at"])
			var cur int64
			if exp > 0 && now > exp {
				exp = 0 // expired: behaves like a new, non-expiring counter
			} else if n, perr := strconv.ParseInt(string(decodeValue(rows[0]["value"])), 10, 64); perr == nil {
				cur = n
			}
			next = cur + delta
			_, err = d.Conn.Exec(tx, upd, encodeInt(next), exp, key)
			return err
		})
		if err == nil || ctx.Err() != nil {
			break
		}
	}
	if err != nil {
		return 0, err
	}
	return next, nil
}

func encodeInt(n int64) string {
	return base64.StdEncoding.EncodeToString([]byte(strconv.FormatInt(n, 10)))
}

func (d *DatabaseStore) Flush(ctx context.Context) error {
	return d.use(ctx, func() error {
		_, err := d.Conn.Table(d.Table).Delete(ctx)
		return err
	})
}

// PruneExpired deletes the entries that have expired and returns how many. Reading an expired entry deletes it
// too; this is for those nobody reads any more.
func (d *DatabaseStore) PruneExpired(ctx context.Context) (int, error) {
	var res sql.Result
	err := d.use(ctx, func() (err error) {
		res, err = d.Conn.Table(d.Table).Where("expires_at", ">", 0).Where("expires_at", "<", time.Now().Unix()).Delete(ctx)
		return err
	})
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

func toInt64(v any) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case int:
		return int64(x)
	case float64:
		return int64(x)
	default:
		n, _ := strconv.ParseInt(fmt.Sprint(v), 10, 64)
		return n
	}
}
