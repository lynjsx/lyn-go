package queue

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lynjsx/lyn-go/src/db"
)

const (
	jobsTable         = "_lyn_jobs"
	failedJobsTable   = "_lyn_failed_jobs"
	uniqueIndexName   = "_lyn_jobs_queue_unique_key"
	claimCandidates   = 8
	claimRounds       = 3
	defaultVisTimeout = 5 * time.Minute
)

// DatabaseDriver persists queued and failed jobs in `_lyn_jobs` and `_lyn_failed_jobs` SQL tables.
//
// Delivery is at-least-once: Pop atomically reserves a job (reserved_at / reserved_by) instead of deleting
// it, and the row is removed only after the handler succeeds (Ack). While a job runs, the Manager extends
// the reservation every VisibilityTimeout/3; a reservation older than VisibilityTimeout (worker crashed or
// was killed) becomes claimable again by any worker. Missing columns and the unique index are added to
// existing tables automatically on first use (SQLite, Postgres, MySQL, SQL Server).
type DatabaseDriver struct {
	Conn *db.Connection
	// VisibilityTimeout is how long a reservation stays valid without a heartbeat (default 5m).
	VisibilityTimeout time.Duration

	mu    sync.Mutex
	ready bool
}

func NewDatabaseDriver(conn *db.Connection) *DatabaseDriver {
	return &DatabaseDriver{Conn: conn}
}

// ReservationTimeout implements ReservingDriver.
func (d *DatabaseDriver) ReservationTimeout() time.Duration {
	if d.VisibilityTimeout > 0 {
		return d.VisibilityTimeout
	}
	return defaultVisTimeout
}

// queueUpgrades are the columns added after v0.8.0: tables created by older versions lack them.
var queueUpgrades = []struct{ table, col, kind string }{
	{jobsTable, "reserved_at", "int"},
	{jobsTable, "reserved_by", "string"},
	{failedJobsTable, "priority", "int"},
	{failedJobsTable, "unique_key", "string"},
	{failedJobsTable, "attempts", "int"},
	{failedJobsTable, "max_tries", "int"},
}

// complete reports whether both tables are there with every column and the unique index.
func (d *DatabaseDriver) complete(ctx context.Context) bool {
	tables, err := d.Conn.Tables(ctx)
	if err != nil || !slices.Contains(tables, jobsTable) || !slices.Contains(tables, failedJobsTable) {
		return false
	}
	columns := map[string][]string{}
	for _, table := range []string{jobsTable, failedJobsTable} {
		infos, err := d.Conn.Columns(ctx, table)
		if err != nil {
			return false
		}
		for _, info := range infos {
			columns[table] = append(columns[table], strings.ToLower(info.Name))
		}
	}
	for _, u := range queueUpgrades {
		if !slices.Contains(columns[u.table], u.col) {
			return false
		}
	}
	var find string
	switch d.Conn.Dialect {
	case db.DialectSQLite:
		find = "SELECT 1 AS n FROM sqlite_master WHERE type = 'index' AND name = '" + uniqueIndexName + "'"
	case db.DialectPostgres:
		find = "SELECT 1 AS n FROM pg_indexes WHERE schemaname = current_schema() AND indexname = '" + uniqueIndexName + "'"
	case db.DialectMySQL:
		find = "SELECT 1 AS n FROM information_schema.statistics WHERE table_schema = DATABASE() AND index_name = '" + uniqueIndexName + "'"
	default:
		find = "SELECT 1 AS n FROM sys.indexes WHERE name = N'" + uniqueIndexName + "'"
	}
	rows, err := d.Conn.QueryRows(ctx, find)
	return err == nil && len(rows) > 0
}

// again makes the tables anew when err came from their absence (the database's file was replaced while the server runs) and
// reports whether what failed can be tried again. Another process that uses the queue may have made them first.
func (d *DatabaseDriver) again(ctx context.Context, err error) bool {
	if err == nil || d.Conn.InTransaction(ctx) {
		return false
	}
	tables, lerr := d.Conn.Tables(ctx)
	if lerr != nil {
		return false
	}
	if slices.Contains(tables, jobsTable) && slices.Contains(tables, failedJobsTable) {
		return db.IsMissingTable(err, jobsTable) || db.IsMissingTable(err, failedJobsTable)
	}
	d.mu.Lock()
	d.ready = false
	d.mu.Unlock()
	return d.ensureTables(ctx) == nil
}

// ensureTables creates the tables and upgrades older schemas (idempotent; retried until it succeeds).
func (d *DatabaseDriver) ensureTables(ctx context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.ready {
		return nil
	}
	// Tables that are complete are left alone: making what is there already is refused to a database user without that
	// right, and PostgreSQL's CREATE INDEX IF NOT EXISTS waits for every transaction that is writing jobs.
	if d.complete(ctx) {
		d.ready = !d.Conn.InTransaction(ctx)
		return nil
	}
	if err := d.Conn.CreateTable(ctx, jobsTable, func(t *db.TableBlueprint) {
		t.String("id").SetUnique()
		t.String("name")
		t.String("queue")
		t.Text("payload")
		t.String("overflow_key").SetNullable()
		t.Integer("priority").SetDefault("0")
		t.String("unique_key").SetNullable()
		t.Integer("attempts")
		t.Integer("max_tries")
		t.Integer("available_at")
		t.Integer("created_at")
		t.Integer("reserved_at").SetNullable()
		t.String("reserved_by").SetNullable()
	}); err != nil {
		return fmt.Errorf("queue: create %s: %w", jobsTable, err)
	}
	if err := d.Conn.CreateTable(ctx, failedJobsTable, func(t *db.TableBlueprint) {
		t.String("id").SetUnique()
		t.String("name")
		t.String("queue")
		t.Text("payload")
		t.String("overflow_key").SetNullable()
		t.Integer("priority").SetNullable()
		t.String("unique_key").SetNullable()
		t.Integer("attempts").SetNullable()
		t.Integer("max_tries").SetNullable()
		t.Text("error")
		t.Integer("failed_at")
	}); err != nil {
		return fmt.Errorf("queue: create %s: %w", failedJobsTable, err)
	}
	for _, u := range queueUpgrades {
		if err := d.addColumnIfMissing(ctx, u.table, u.col, u.kind); err != nil {
			return err
		}
	}
	err := d.ensureUniqueIndex(ctx)
	if err != nil {
		// Another worker may have created the index between our existence check and our CREATE (MySQL:
		// "Duplicate key name"; Postgres: catalog unique violation): the second attempt then finds it.
		err = d.ensureUniqueIndex(ctx)
	}
	if err != nil {
		// Pre-existing duplicate unique keys (possible with the old racy PushUnique) block the index; the
		// queue still works, only PushUnique falls back to check-then-insert.
		log.Printf("lyn/queue: could not create unique index %s (PushUnique is not race-free until duplicate unique keys are removed): %v", uniqueIndexName, err)
	}
	// Inside a transaction the CREATEs can still be rolled back (SQLite and PostgreSQL DDL is
	// transactional), so they are only remembered once they can't be.
	if !d.Conn.InTransaction(ctx) {
		d.ready = true
	}
	return nil
}

func (d *DatabaseDriver) q(ident string) string {
	s, _ := d.Conn.QuoteIdent(ident) // identifiers here are package constants
	return s
}

func (d *DatabaseDriver) ph(i int) string {
	switch d.Conn.Dialect {
	case db.DialectPostgres:
		return "$" + strconv.Itoa(i)
	case db.DialectSQLServer:
		return "@p" + strconv.Itoa(i)
	default:
		return "?"
	}
}

// hasColumn reports whether table has col. SQLite needs PRAGMA table_info: it silently treats an unknown
// double-quoted identifier as a string literal, so a SELECT probe would always succeed there.
func (d *DatabaseDriver) hasColumn(ctx context.Context, table, col string) bool {
	if d.Conn.Dialect == db.DialectSQLite {
		rows, err := d.Conn.QueryRows(ctx, fmt.Sprintf("PRAGMA table_info(%s)", d.q(table)))
		if err != nil {
			return false
		}
		for _, r := range rows {
			if strings.EqualFold(toString(r["name"]), col) {
				return true
			}
		}
		return false
	}
	_, err := d.Conn.QueryRows(ctx, fmt.Sprintf("SELECT %s FROM %s WHERE 1 = 0", d.q(col), d.q(table)))
	return err == nil
}

func (d *DatabaseDriver) addColumnIfMissing(ctx context.Context, table, col, kind string) error {
	if d.hasColumn(ctx, table, col) {
		return nil
	}
	var typ string
	switch {
	case kind == "int" && d.Conn.Dialect == db.DialectSQLite:
		typ = "INTEGER"
	case kind == "int":
		typ = "BIGINT"
	case d.Conn.Dialect == db.DialectSQLite:
		typ = "TEXT"
	case d.Conn.Dialect == db.DialectSQLServer:
		typ = "NVARCHAR(255)"
	default:
		typ = "VARCHAR(255)"
	}
	var stmt string
	switch d.Conn.Dialect {
	case db.DialectSQLServer:
		stmt = fmt.Sprintf("ALTER TABLE %s ADD %s %s NULL", d.q(table), d.q(col), typ)
	case db.DialectPostgres:
		stmt = fmt.Sprintf("ALTER TABLE %s ADD COLUMN IF NOT EXISTS %s %s NULL", d.q(table), d.q(col), typ)
	default:
		stmt = fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s NULL", d.q(table), d.q(col), typ)
	}
	if _, err := d.Conn.Exec(ctx, stmt); err != nil {
		// Another process may have added it concurrently.
		if d.hasColumn(ctx, table, col) {
			return nil
		}
		return fmt.Errorf("queue: add column %s.%s: %w", table, col, err)
	}
	return nil
}

// ensureUniqueIndex makes (queue, unique_key) unique for non-NULL keys so concurrent PushUnique calls
// cannot enqueue duplicates.
func (d *DatabaseDriver) ensureUniqueIndex(ctx context.Context) error {
	// Older versions stored "" for "no unique key"; NULL is required so those rows don't collide.
	if _, err := d.Conn.Exec(ctx, fmt.Sprintf("UPDATE %s SET %s = NULL WHERE %s = %s",
		d.q(jobsTable), d.q("unique_key"), d.q("unique_key"), d.ph(1)), ""); err != nil {
		return err
	}
	idx, tbl, qc, uk := d.q(uniqueIndexName), d.q(jobsTable), d.q("queue"), d.q("unique_key")
	var stmt string
	switch d.Conn.Dialect {
	case db.DialectSQLServer:
		stmt = fmt.Sprintf("IF NOT EXISTS (SELECT 1 FROM sys.indexes WHERE name = N'%s' AND object_id = OBJECT_ID(N'%s')) CREATE UNIQUE INDEX %s ON %s (%s, %s) WHERE %s IS NOT NULL",
			uniqueIndexName, jobsTable, idx, tbl, qc, uk, uk)
	case db.DialectMySQL:
		rows, err := d.Conn.QueryRows(ctx, "SELECT COUNT(*) AS n FROM information_schema.statistics WHERE table_schema = DATABASE() AND table_name = ? AND index_name = ?",
			jobsTable, uniqueIndexName)
		if err != nil {
			return err
		}
		if len(rows) > 0 && toInt(rows[0]["n"]) > 0 {
			return nil
		}
		// MySQL unique indexes allow any number of NULLs, so no partial index is needed.
		stmt = fmt.Sprintf("CREATE UNIQUE INDEX %s ON %s (%s, %s)", idx, tbl, qc, uk)
	default:
		stmt = fmt.Sprintf("CREATE UNIQUE INDEX IF NOT EXISTS %s ON %s (%s, %s) WHERE %s IS NOT NULL", idx, tbl, qc, uk, uk)
	}
	_, err := d.Conn.Exec(ctx, stmt)
	return err
}

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func (d *DatabaseDriver) insertJob(ctx context.Context, env Envelope) error {
	_, err := d.Conn.Table(jobsTable).Insert(ctx, map[string]any{
		"id":           env.ID,
		"name":         env.Name,
		"queue":        env.Queue,
		"payload":      string(env.Payload),
		"overflow_key": nullIfEmpty(env.OverflowKey),
		"priority":     env.Priority,
		"unique_key":   nullIfEmpty(env.UniqueKey),
		"attempts":     env.Attempts,
		"max_tries":    env.MaxTries,
		"available_at": env.AvailableAt.Unix(),
		"created_at":   env.CreatedAt.Unix(),
	})
	return err
}

func (d *DatabaseDriver) findUnique(ctx context.Context, queueName, key string) (string, error) {
	row, err := d.Conn.Table(jobsTable).WhereEq("queue", queueName).WhereEq("unique_key", key).First(ctx)
	if err != nil || row == nil {
		return "", err
	}
	return toString(row["id"]), nil
}

// PushUnique enqueues env, or returns the ID of the job already stored (waiting or running) with the same
// queue and UniqueKey. A unique index makes this safe under concurrent dispatchers.
func (d *DatabaseDriver) PushUnique(ctx context.Context, env Envelope) (string, error) {
	id, err := d.pushUnique(ctx, env)
	if d.again(ctx, err) {
		id, err = d.pushUnique(ctx, env)
	}
	return id, err
}

func (d *DatabaseDriver) pushUnique(ctx context.Context, env Envelope) (string, error) {
	if err := d.ensureTables(ctx); err != nil {
		return "", err
	}
	if env.UniqueKey == "" {
		if err := d.insertJob(ctx, env); err != nil {
			return "", err
		}
		return env.ID, nil
	}
	if id, err := d.findUnique(ctx, env.Queue, env.UniqueKey); err != nil {
		return "", err
	} else if id != "" {
		return id, nil
	}
	if err := d.insertJob(ctx, env); err != nil {
		// Lost the race against a concurrent dispatcher: the unique index rejected our row.
		if id, ferr := d.findUnique(ctx, env.Queue, env.UniqueKey); ferr == nil && id != "" {
			return id, nil
		}
		return "", err
	}
	return env.ID, nil
}

func (d *DatabaseDriver) Push(ctx context.Context, env Envelope) error {
	_, err := d.PushUnique(ctx, env)
	return err
}

func newReservationToken() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// Pop atomically reserves the next due job on queueName (highest priority, then oldest). The row is kept
// until Ack/Release/Fail; a conditional UPDATE guarantees that only one worker wins each job.
func (d *DatabaseDriver) Pop(ctx context.Context, queueName string) (*Envelope, error) {
	env, err := d.pop(ctx, queueName)
	if d.again(ctx, err) {
		env, err = d.pop(ctx, queueName)
	}
	return env, err
}

func (d *DatabaseDriver) pop(ctx context.Context, queueName string) (*Envelope, error) {
	if err := d.ensureTables(ctx); err != nil {
		return nil, err
	}
	tbl := d.q(jobsTable)
	resAt, resBy := d.q("reserved_at"), d.q("reserved_by")
	top, limit := "", fmt.Sprintf(" LIMIT %d", claimCandidates)
	if d.Conn.Dialect == db.DialectSQLServer {
		top, limit = fmt.Sprintf("TOP %d ", claimCandidates), ""
	}
	selectSQL := fmt.Sprintf("SELECT %s* FROM %s WHERE %s = %s AND %s <= %s AND (%s IS NULL OR %s < %s) ORDER BY %s DESC, %s ASC, %s ASC%s",
		top, tbl, d.q("queue"), d.ph(1), d.q("available_at"), d.ph(2), resAt, resAt, d.ph(3),
		d.q("priority"), d.q("available_at"), d.q("created_at"), limit)
	// The attempts/available_at guards make a stale candidate (released for a backoff retry, or claimed and
	// re-reserved meanwhile) unclaimable, so the snapshot we return always matches the row we reserved.
	claimSQL := fmt.Sprintf("UPDATE %s SET %s = %s, %s = %s, %s = %s + 1 WHERE %s = %s AND %s = %s AND %s <= %s AND (%s IS NULL OR %s < %s)",
		tbl, resAt, d.ph(1), resBy, d.ph(2), d.q("attempts"), d.q("attempts"),
		d.q("id"), d.ph(3), d.q("attempts"), d.ph(4), d.q("available_at"), d.ph(5), resAt, resAt, d.ph(6))

	for round := 0; round < claimRounds; round++ {
		now := time.Now()
		expired := now.Add(-d.ReservationTimeout()).Unix()
		rows, err := d.Conn.QueryRows(ctx, selectSQL, queueName, now.Unix(), expired)
		if err != nil {
			return nil, err
		}
		if len(rows) == 0 {
			return nil, nil
		}
		for _, r := range rows {
			env := rowToEnvelope(r)
			token := newReservationToken()
			res, err := d.Conn.Exec(ctx, claimSQL, now.Unix(), token, env.ID, env.Attempts, now.Unix(), expired)
			if err != nil {
				return nil, err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return nil, err
			}
			if n == 1 {
				// env.Attempts is the count before this claim; the Manager increments it (the stored value
				// already counts this attempt, so crashed workers still consume MaxTries).
				env.ReservedBy = token
				env.ReservedAt = time.Unix(now.Unix(), 0)
				return &env, nil
			}
			// Another worker claimed it first: try the next candidate.
		}
	}
	return nil, nil
}

// Ack deletes a successfully processed job, unless another worker has taken it over since (ErrReservationLost).
func (d *DatabaseDriver) Ack(ctx context.Context, env Envelope) error {
	if err := d.ensureTables(ctx); err != nil {
		return err
	}
	job := d.Conn.Table(jobsTable).WhereEq("id", env.ID)
	own := job
	if env.ReservedBy != "" {
		own = job.WhereEq("reserved_by", env.ReservedBy)
	}
	res, err := own.Delete(ctx)
	if d.again(ctx, err) {
		return nil // another database: the job isn't in it
	}
	if env.ReservedBy == "" || !errors.Is(checkReserved(res, err, env), ErrReservationLost) {
		return err
	}
	if row, err := job.First(ctx); err != nil || row == nil {
		return err // it is gone: somebody took it off the queue, or an earlier try did
	}
	return fmt.Errorf("%w: job %s", ErrReservationLost, env.ID)
}

// Release stores env.Attempts / env.AvailableAt and clears the reservation so the job is retried later.
// An envelope that was never reserved is pushed as a new job.
func (d *DatabaseDriver) Release(ctx context.Context, env Envelope) error {
	if env.ReservedBy == "" {
		return d.Push(ctx, env)
	}
	if err := d.ensureTables(ctx); err != nil {
		return err
	}
	res, err := d.Conn.Table(jobsTable).WhereEq("id", env.ID).WhereEq("reserved_by", env.ReservedBy).Update(ctx, map[string]any{
		"attempts":     env.Attempts,
		"available_at": env.AvailableAt.Unix(),
		"reserved_at":  nil,
		"reserved_by":  nil,
	})
	return checkReserved(res, err, env)
}

// Extend renews the reservation of a running job (heartbeat).
func (d *DatabaseDriver) Extend(ctx context.Context, env Envelope) error {
	if err := d.ensureTables(ctx); err != nil {
		return err
	}
	owned := d.Conn.Table(jobsTable).WhereEq("id", env.ID).WhereEq("reserved_by", env.ReservedBy)
	res, err := owned.Update(ctx, map[string]any{"reserved_at": time.Now().Unix()})
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		// MySQL/MariaDB report *changed* rows: a heartbeat within the same second as the claim (or the
		// previous heartbeat) matches the row but changes nothing. Only a missing row means the lease is lost.
		row, err := owned.First(ctx)
		if err != nil {
			return err
		}
		if row == nil {
			return fmt.Errorf("%w: job %s", ErrReservationLost, env.ID)
		}
	}
	return nil
}

type rowsAffecter interface{ RowsAffected() (int64, error) }

func checkReserved(res rowsAffecter, err error, env Envelope) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("%w: job %s", ErrReservationLost, env.ID)
	}
	return nil
}

// Fail moves a job to `_lyn_failed_jobs` (and removes its reserved row) in one transaction.
func (d *DatabaseDriver) Fail(ctx context.Context, env Envelope, jobErr error) error {
	if err := d.ensureTables(ctx); err != nil {
		return err
	}
	return d.Conn.Transaction(ctx, func(tx context.Context) error {
		del := d.Conn.Table(jobsTable).WhereEq("id", env.ID)
		if env.ReservedBy != "" {
			del = del.WhereEq("reserved_by", env.ReservedBy)
		}
		res, err := del.Delete(tx)
		if env.ReservedBy != "" {
			err = checkReserved(res, err, env)
		}
		if err != nil {
			return err
		}
		_, err = d.Conn.Table(failedJobsTable).Insert(tx, map[string]any{
			"id":           env.ID,
			"name":         env.Name,
			"queue":        env.Queue,
			"payload":      string(env.Payload),
			"overflow_key": nullIfEmpty(env.OverflowKey),
			"priority":     env.Priority,
			"unique_key":   nullIfEmpty(env.UniqueKey),
			"attempts":     env.Attempts,
			"max_tries":    env.MaxTries,
			"error":        storableText(jobErr.Error()),
			"failed_at":    time.Now().Unix(),
		})
		return err
	})
}

// storableText is text every database takes: PostgreSQL refuses NUL, and with MariaDB bytes that aren't UTF-8. An
// error text that has them (a handler that quotes what it couldn't read) would keep the job from being put away.
func storableText(s string) string {
	return strings.ToValidUTF8(strings.ReplaceAll(s, "\x00", ""), "\uFFFD")
}

// read runs a query of table. It doesn't make the table: the first job does, not a look at the queue.
func (d *DatabaseDriver) read(ctx context.Context, table string, q *db.Query) (rows []map[string]any, err error) {
	if d.Conn.InTransaction(ctx) { // (which PostgreSQL ends when a table isn't there)
		if err := d.ensureTables(ctx); err != nil {
			return nil, err
		}
	}
	_, err = d.Conn.ReadTable(ctx, table, func() (err error) {
		rows, err = q.Get(ctx)
		return err
	})
	return rows, err
}

// Pending lists stored jobs: waiting, delayed and reserved (running; ReservedBy != "").
func (d *DatabaseDriver) Pending(ctx context.Context) ([]Envelope, error) {
	rows, err := d.read(ctx, jobsTable, d.Conn.Table(jobsTable).
		OrderBy("priority", "DESC").
		OrderBy("available_at", "ASC").
		OrderBy("created_at", "ASC"))
	if err != nil {
		return nil, err
	}
	out := make([]Envelope, len(rows))
	for i, r := range rows {
		out[i] = rowToEnvelope(r)
	}
	return out, nil
}

func (d *DatabaseDriver) Failed(ctx context.Context) ([]FailedJob, error) {
	rows, err := d.read(ctx, failedJobsTable, d.Conn.Table(failedJobsTable).OrderBy("failed_at", "DESC"))
	if err != nil {
		return nil, err
	}
	out := make([]FailedJob, len(rows))
	for i, r := range rows {
		out[i] = FailedJob{
			Envelope: rowToEnvelope(r),
			Error:    fmt.Sprint(r["error"]),
			FailedAt: time.Unix(toInt(r["failed_at"]), 0),
		}
	}
	return out, nil
}

// RetryFailed moves a dead-lettered job back onto its queue, keeping its MaxTries, Priority and UniqueKey
// (attempts reset). If a job with the same UniqueKey is already queued, the failed record is just removed.
func (d *DatabaseDriver) RetryFailed(ctx context.Context, id string) error {
	if err := d.ensureTables(ctx); err != nil {
		return err
	}
	row, err := d.Conn.Table(failedJobsTable).WhereEq("id", id).First(ctx)
	if err != nil {
		return err
	}
	if row == nil {
		return fmt.Errorf("failed job %q not found", id)
	}
	env := rowToEnvelope(row)
	if row["max_tries"] == nil {
		env.MaxTries = 3 // dead-lettered by a version that did not record max_tries
	}
	env.Attempts = 0
	env.AvailableAt = time.Now()
	return d.Conn.Transaction(ctx, func(tx context.Context) error {
		res, err := d.Conn.Table(failedJobsTable).WhereEq("id", id).Delete(tx)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return fmt.Errorf("failed job %q not found", id) // retried concurrently
		}
		if env.UniqueKey != "" {
			if existing, err := d.findUnique(tx, env.Queue, env.UniqueKey); err != nil {
				return err
			} else if existing != "" {
				return nil
			}
		}
		return d.insertJob(tx, env)
	})
}

func rowToEnvelope(r map[string]any) Envelope {
	env := Envelope{
		ID:          toString(r["id"]),
		Name:        toString(r["name"]),
		Queue:       toString(r["queue"]),
		Payload:     json.RawMessage(toString(r["payload"])),
		OverflowKey: toString(r["overflow_key"]),
		Priority:    int(toInt(r["priority"])),
		UniqueKey:   toString(r["unique_key"]),
		Attempts:    int(toInt(r["attempts"])),
		MaxTries:    int(toInt(r["max_tries"])),
		AvailableAt: time.Unix(toInt(r["available_at"]), 0),
		CreatedAt:   time.Unix(toInt(r["created_at"]), 0),
		ReservedBy:  toString(r["reserved_by"]),
	}
	if r["reserved_at"] != nil {
		env.ReservedAt = time.Unix(toInt(r["reserved_at"]), 0)
	}
	return env
}

func toString(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

func toInt(v any) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case int:
		return int64(x)
	case float64:
		return int64(x)
	case string:
		n, _ := strconv.ParseInt(strings.TrimSpace(x), 10, 64)
		return n
	default:
		return 0
	}
}

// ForgetFailed deletes one dead-lettered job.
func (d *DatabaseDriver) ForgetFailed(ctx context.Context, id string) (bool, error) {
	if err := d.ensureTables(ctx); err != nil {
		return false, err
	}
	res, err := d.Conn.Table(failedJobsTable).WhereEq("id", id).Delete(ctx)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// FlushFailed deletes every dead-lettered job.
func (d *DatabaseDriver) FlushFailed(ctx context.Context) (int, error) {
	if err := d.ensureTables(ctx); err != nil {
		return 0, err
	}
	res, err := d.Conn.Exec(ctx, "DELETE FROM "+d.Conn.QuoteName(failedJobsTable))
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}
