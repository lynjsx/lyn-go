package db

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
)

// Migration defines a single schema migration (either Go functions or SQL strings).
type Migration struct {
	Name    string
	Up      func(ctx context.Context, c *Connection) error
	Down    func(ctx context.Context, c *Connection) error
	UpSQL   string
	DownSQL string
}

// MigrationStatus reports the applied status of a migration.
type MigrationStatus struct {
	Name    string `json:"name"`
	Applied bool   `json:"applied"`
	Batch   int    `json:"batch,omitempty"`
	RanAt   string `json:"ranAt,omitempty"` // when it was applied, as the database stored it
}

// Migrator tracks and runs schema migrations in `_lyn_migrations`.
//
// Migrate and Rollback hold a cross-process lock (a row in `_lyn_migration_lock` with an owner
// and an expiry) so concurrent deploys never apply the same migrations twice: a second migrator
// waits up to LockWait for the lock and then fails with ErrMigrationLocked. The lock is renewed
// while migrations run and a crashed holder's lock expires after LockTTL.
type Migrator struct {
	Conn       *Connection
	Dir        string
	Migrations []Migration

	// LockWait is how long Migrate/Rollback wait for another migrator's lock (default 60s;
	// negative = fail immediately).
	LockWait time.Duration
	// LockTTL is the lock lease, renewed every LockTTL/3 while migrating (default 10m).
	LockTTL time.Duration
	// DisableLock skips the migration lock (single-instance tools and tests only).
	DisableLock bool
}

// ErrMigrationLocked is returned when another migrator holds the migration lock past LockWait.
var ErrMigrationLocked = errors.New("db: migrations are locked by another process")

const migrationLockTable = "_lyn_migration_lock"

// lockPoll is the retry interval while waiting for the migration lock (a variable for tests).
var lockPoll = 250 * time.Millisecond

func (m *Migrator) lockTTL() time.Duration {
	if m.LockTTL > 0 {
		return m.LockTTL
	}
	return 10 * time.Minute
}

func (m *Migrator) lockWait() time.Duration {
	switch {
	case m.LockWait < 0:
		return 0
	case m.LockWait == 0:
		return 60 * time.Second
	}
	return m.LockWait
}

func newLockOwner() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	host, _ := os.Hostname()
	return fmt.Sprintf("%.40s:%d:%s", host, os.Getpid(), hex.EncodeToString(b[:]))
}

// tryLock attempts to take (or take over an expired) migration lock once.
func (m *Migrator) tryLock(ctx context.Context, owner string) (bool, error) {
	now := time.Now().UnixMilli()
	exp := now + m.lockTTL().Milliseconds()
	if _, err := m.Conn.Table(migrationLockTable).Insert(ctx, map[string]any{
		"lock_key": "migrate", "owner": owner, "expires_at": exp,
	}); err == nil {
		return true, nil
	}
	// The row exists (unique lock_key): take it over only when it has expired.
	res, err := m.Conn.Table(migrationLockTable).WhereEq("lock_key", "migrate").Where("expires_at", "<", now).
		Update(ctx, map[string]any{"owner": owner, "expires_at": exp})
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return err == nil && n == 1, err
}

// acquireLock takes the migration lock and returns a release func that also stops the heartbeat.
func (m *Migrator) acquireLock(ctx context.Context) (func(), error) {
	if m.DisableLock {
		return func() {}, nil
	}
	// Lock bookkeeping never joins a caller's transaction.
	lctx := context.WithValue(ctx, txCtxKey{}, (*txState)(nil))
	if err := m.Conn.CreateTable(lctx, migrationLockTable, func(t *TableBlueprint) {
		t.ID()
		t.String("lock_key", 64).SetUnique()
		t.String("owner", 128)
		t.BigInteger("expires_at")
	}); err != nil {
		return nil, err
	}
	owner := newLockOwner()
	deadline := time.Now().Add(m.lockWait())
	for {
		ok, err := m.tryLock(lctx, owner)
		if err != nil {
			return nil, err
		}
		if ok {
			break
		}
		if !time.Now().Before(deadline) {
			return nil, ErrMigrationLocked
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(lockPoll):
		}
	}

	stop := make(chan struct{})
	done := make(chan struct{})
	bg := context.WithoutCancel(lctx)
	go func() {
		defer close(done)
		tick := time.NewTicker(m.lockTTL() / 3)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
				_, _ = m.Conn.Table(migrationLockTable).WhereEq("lock_key", "migrate").WhereEq("owner", owner).
					Update(bg, map[string]any{"expires_at": time.Now().Add(m.lockTTL()).UnixMilli()})
			}
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() {
			close(stop)
			<-done
			_, _ = m.Conn.Table(migrationLockTable).WhereEq("lock_key", "migrate").WhereEq("owner", owner).Delete(bg)
		})
	}, nil
}

// NewMigrator creates a Migrator over conn and an optional directory of `.sql` migrations.
func NewMigrator(conn *Connection, dir string, codeMigrations ...Migration) *Migrator {
	return &Migrator{
		Conn:       conn,
		Dir:        dir,
		Migrations: codeMigrations,
	}
}

func (m *Migrator) ensureTable(ctx context.Context) error {
	return m.Conn.CreateTable(ctx, "_lyn_migrations", func(t *TableBlueprint) {
		t.ID()
		t.String("name").SetUnique()
		t.Integer("batch")
		t.Timestamp("ran_at")
	})
}

func (m *Migrator) allMigrations() ([]Migration, error) {
	list := append([]Migration(nil), m.Migrations...)
	if m.Dir != "" {
		files := os.DirFS(m.Dir)
		if built, ok := lyn.EmbeddedDir(m.Dir); ok {
			files = built
		}
		entries, err := fs.ReadDir(files, ".")
		if err != nil && !os.IsNotExist(err) {
			return nil, err
		}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
				continue
			}
			b, err := fs.ReadFile(files, e.Name())
			if err != nil {
				return nil, err
			}
			upSQL, downSQL := splitSQLMigration(string(b))
			list = append(list, Migration{
				Name:    strings.TrimSuffix(e.Name(), ".sql"),
				UpSQL:   upSQL,
				DownSQL: downSQL,
			})
		}
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	return list, nil
}

func splitSQLMigration(content string) (string, string) {
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	var up, down []string
	inDown := false
	for _, line := range lines {
		if strings.EqualFold(strings.TrimSpace(line), "-- down") {
			inDown = true
			continue
		}
		if strings.EqualFold(strings.TrimSpace(line), "-- up") {
			inDown = false
			continue
		}
		if inDown {
			down = append(down, line)
		} else {
			up = append(up, line)
		}
	}
	return strings.TrimSpace(strings.Join(up, "\n")), strings.TrimSpace(strings.Join(down, "\n"))
}

// Migrate applies all pending migrations as a single batch and returns their names.
func (m *Migrator) Migrate(ctx context.Context) ([]string, error) {
	if err := m.ensureTable(ctx); err != nil {
		return nil, err
	}
	release, err := m.acquireLock(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	applied, maxBatch, err := m.appliedMap(ctx)
	if err != nil {
		return nil, err
	}
	all, err := m.allMigrations()
	if err != nil {
		return nil, err
	}
	batch := maxBatch + 1
	var ran []string
	for _, mig := range all {
		if _, done := applied[mig.Name]; done {
			continue
		}
		err := m.Conn.Transaction(ctx, func(txCtx context.Context) error {
			if mig.Up != nil {
				if err := mig.Up(txCtx, m.Conn); err != nil {
					return err
				}
			} else if mig.UpSQL != "" {
				if err := execStatements(txCtx, m.Conn, mig.UpSQL); err != nil {
					return err
				}
			}
			_, err := m.Conn.Table("_lyn_migrations").Insert(txCtx, map[string]any{
				"name":   mig.Name,
				"batch":  batch,
				"ran_at": m.Conn.ranAtValue(time.Now()),
			})
			return err
		})
		if err != nil {
			return ran, fmt.Errorf("migration %s failed: %w", mig.Name, err)
		}
		ran = append(ran, mig.Name)
	}
	return ran, nil
}

// Rollback reverts the last `steps` migration batches (default 1).
func (m *Migrator) Rollback(ctx context.Context, steps int) ([]string, error) {
	if steps <= 0 {
		steps = 1
	}
	if err := m.ensureTable(ctx); err != nil {
		return nil, err
	}
	release, err := m.acquireLock(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	all, err := m.allMigrations()
	if err != nil {
		return nil, err
	}
	byName := make(map[string]Migration, len(all))
	for _, mig := range all {
		byName[mig.Name] = mig
	}

	var rolled []string
	for s := 0; s < steps; s++ {
		rows, err := m.Conn.Table("_lyn_migrations").OrderBy("batch", "DESC").OrderBy("name", "DESC").Get(ctx)
		if err != nil || len(rows) == 0 {
			return rolled, err
		}
		targetBatch := rows[0]["batch"]
		for _, r := range rows {
			if r["batch"] != targetBatch {
				break
			}
			name := fmt.Sprint(r["name"])
			mig, ok := byName[name]
			if !ok {
				continue
			}
			err := m.Conn.Transaction(ctx, func(txCtx context.Context) error {
				if mig.Down != nil {
					if err := mig.Down(txCtx, m.Conn); err != nil {
						return err
					}
				} else if mig.DownSQL != "" {
					if err := execStatements(txCtx, m.Conn, mig.DownSQL); err != nil {
						return err
					}
				}
				_, err := m.Conn.Table("_lyn_migrations").WhereEq("name", name).Delete(txCtx)
				return err
			})
			if err != nil {
				return rolled, fmt.Errorf("rollback %s failed: %w", name, err)
			}
			rolled = append(rolled, name)
		}
	}
	return rolled, nil
}

// Status reports all migrations and whether they have been applied. It changes nothing: in a database that no
// migration ran on yet all of them are pending.
func (m *Migrator) Status(ctx context.Context) ([]MigrationStatus, error) {
	applied, _, err := m.appliedMap(ctx)
	if err != nil {
		if missing, lerr := m.Conn.lacksTable(ctx, "_lyn_migrations"); lerr != nil || !missing {
			return nil, err
		}
	}
	ranAt := map[string]string{}
	if len(applied) == 0 {
		// nothing ran
	} else if rows, err := m.Conn.Table("_lyn_migrations").Get(ctx); err == nil {
		for _, r := range rows {
			if v := r["ran_at"]; v != nil {
				if t, ok := v.(time.Time); ok {
					ranAt[fmt.Sprint(r["name"])] = t.UTC().Format(time.RFC3339)
				} else {
					ranAt[fmt.Sprint(r["name"])] = fmt.Sprint(v)
				}
			}
		}
	}
	all, err := m.allMigrations()
	if err != nil {
		return nil, err
	}
	out := make([]MigrationStatus, len(all))
	for i, mig := range all {
		batch, ok := applied[mig.Name]
		out[i] = MigrationStatus{Name: mig.Name, Applied: ok, Batch: batch, RanAt: ranAt[mig.Name]}
	}
	return out, nil
}

// TimeValue formats a moment for a Timestamp column, in UTC: RFC 3339 on SQLite (a TEXT column) and PostgreSQL
// (whose TIMESTAMPTZ columns need the zone), and "YYYY-MM-DD HH:MM:SS" on MySQL/MariaDB and SQL Server (MariaDB's
// strict mode rejects RFC 3339's "T...Z").
func (c *Connection) TimeValue(t time.Time) string {
	if c.Dialect == DialectPostgres {
		return t.UTC().Format(time.RFC3339)
	}
	return c.ranAtValue(t)
}

// ranAtValue is TimeValue for _lyn_migrations.ran_at, which PostgreSQL has always had without a zone.
func (c *Connection) ranAtValue(t time.Time) string {
	if c.Dialect == DialectSQLite {
		return t.UTC().Format(time.RFC3339)
	}
	return t.UTC().Format(time.DateTime)
}

func (m *Migrator) appliedMap(ctx context.Context) (map[string]int, int, error) {
	rows, err := m.Conn.Table("_lyn_migrations").Get(ctx)
	if err != nil {
		return nil, 0, err
	}
	out := make(map[string]int, len(rows))
	maxBatch := 0
	for _, r := range rows {
		name := fmt.Sprint(r["name"])
		batch := 0
		switch b := r["batch"].(type) {
		case int64:
			batch = int(b)
		case int:
			batch = b
		}
		out[name] = batch
		if batch > maxBatch {
			maxBatch = batch
		}
	}
	return out, maxBatch, nil
}

func execStatements(ctx context.Context, c *Connection, sqlBlock string) error {
	for _, stmt := range SplitSQL(sqlBlock, c.Dialect) {
		if _, err := c.Exec(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}
