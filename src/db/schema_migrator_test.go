package db_test

import (
	"context"
	"database/sql/driver"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/lynjsx/lyn-go/src/db"
)

func TestSchemaCreateDropAndTablesAllDialects(t *testing.T) {
	ctx := context.Background()

	dialects := []struct {
		driverName   string
		wantID       string
		wantStr      string
		wantFloat    string
		wantBool     string
		wantTime     string
		wantTblQuery string
	}{
		{
			driverName:   "lynmock_sqlite",
			wantID:       `"custom_id" INTEGER PRIMARY KEY AUTOINCREMENT`,
			wantStr:      `"code" TEXT NOT NULL UNIQUE DEFAULT 'abc'`,
			wantFloat:    `"score" REAL NOT NULL`,
			wantBool:     `"active" INTEGER NOT NULL`,
			wantTime:     `"verified_at" TEXT`,
			wantTblQuery: "sqlite_master",
		},
		{
			driverName:   "lynmock_postgres",
			wantID:       `"custom_id" BIGSERIAL PRIMARY KEY`,
			wantStr:      `"code" VARCHAR(32) NOT NULL UNIQUE DEFAULT 'abc'`,
			wantFloat:    `"score" DOUBLE PRECISION NOT NULL`,
			wantBool:     `"active" BOOLEAN NOT NULL`,
			wantTime:     `"verified_at" TIMESTAMP`,
			wantTblQuery: "current_schema()",
		},
		{
			driverName:   "lynmock_mysql",
			wantID:       "`custom_id` BIGINT AUTO_INCREMENT PRIMARY KEY",
			wantStr:      "`code` VARCHAR(32) NOT NULL UNIQUE DEFAULT 'abc'",
			wantFloat:    "`score` REAL NOT NULL",
			wantBool:     "`active` BOOLEAN NOT NULL",
			wantTime:     "`verified_at` TIMESTAMP",
			wantTblQuery: "SHOW TABLES",
		},
	}

	for _, tc := range dialects {
		t.Run(tc.driverName, func(t *testing.T) {
			conn, mock := newMockConn(t, tc.driverName, "schema_"+tc.driverName)
			mock.reset()

			err := conn.CreateTable(ctx, "accounts", func(tb *db.TableBlueprint) {
				tb.ID("custom_id")
				tb.String("code", 32).SetUnique().SetDefault("'abc'")
				tb.String("name")
				tb.Text("bio").SetNullable()
				tb.Integer("age")
				tb.Float("score")
				tb.Boolean("active")
				tb.Timestamp("verified_at").SetNullable()
				tb.Timestamps()
				tb.SoftDeletes()
				tb.Index("code", "name")
			})
			if err != nil {
				t.Fatalf("CreateTable failed: %v", err)
			}

			rec := mock.recorded()
			if tc.driverName == "lynmock_mysql" {
				// MySQL 8 has no CREATE INDEX IF NOT EXISTS: an information_schema lookup, then a plain CREATE INDEX
				if len(rec) != 3 || !strings.Contains(rec[1].Query, "information_schema.statistics") || !strings.HasPrefix(rec[2].Query, "CREATE INDEX `idx_accounts_code_name`") {
					t.Fatalf("unexpected MySQL DDL: %+v", rec)
				}
				rec = append(rec[:1], rec[2])
				rec[1].Query = strings.Replace(rec[1].Query, "CREATE INDEX", "CREATE INDEX IF NOT EXISTS", 1)
			}
			if len(rec) != 2 {
				t.Fatalf("expected 2 DDL statements (table + index), got %d: %+v", len(rec), rec)
			}
			ddl := rec[0].Query
			for _, sub := range []string{tc.wantID, tc.wantStr, tc.wantFloat, tc.wantBool, tc.wantTime} {
				if !strings.Contains(ddl, sub) {
					t.Errorf("DDL missing %q:\n%s", sub, ddl)
				}
			}
			if !strings.Contains(rec[1].Query, "CREATE INDEX IF NOT EXISTS") {
				t.Errorf("expected CREATE INDEX, got %q", rec[1].Query)
			}

			// DropTableIfExists
			if err := conn.DropTableIfExists(ctx, "accounts"); err != nil {
				t.Fatalf("DropTableIfExists failed: %v", err)
			}

			// Tables()
			mock.reset()
			mock.onQuery = func(string, []any) (driver.Rows, error) {
				return newMockRows([]string{"name"}, [][]driver.Value{{"accounts"}, {"posts"}}, nil), nil
			}
			tables, err := conn.Tables(ctx)
			if err != nil {
				t.Fatalf("Tables failed: %v", err)
			}
			if len(tables) != 2 || tables[0] != "accounts" || tables[1] != "posts" {
				t.Fatalf("unexpected tables: %+v", tables)
			}
			if rec := mock.recorded(); len(rec) != 1 || !strings.Contains(rec[0].Query, tc.wantTblQuery) {
				t.Fatalf("expected Tables query containing %q, got %+v", tc.wantTblQuery, rec)
			}
		})
	}
}

func TestSchemaErrorPaths(t *testing.T) {
	conn, mock := newMockConn(t, "lynmock_sqlite", "schema_err")
	ctx := context.Background()

	// Invalid table name in CreateTable
	if err := conn.CreateTable(ctx, "bad table", func(tb *db.TableBlueprint) { tb.ID() }); err == nil {
		t.Fatal("expected bad table name error")
	}
	// Invalid column name
	if err := conn.CreateTable(ctx, "users", func(tb *db.TableBlueprint) { tb.String("bad col") }); err == nil {
		t.Fatal("expected bad column name error")
	}
	// CREATE TABLE Exec error
	mock.onExec = func(q string, _ []any) (driver.Result, error) {
		if strings.HasPrefix(q, "CREATE TABLE") {
			return nil, errors.New("create table boom")
		}
		return mockResult{}, nil
	}
	if err := conn.CreateTable(ctx, "users", func(tb *db.TableBlueprint) { tb.ID() }); err == nil {
		t.Fatal("expected create table exec error")
	}
	mock.onExec = nil

	// Invalid index name (idx_users_bad;col fails QuoteIdent)
	if err := conn.CreateTable(ctx, "users", func(tb *db.TableBlueprint) {
		tb.ID()
		tb.Index("bad;col")
	}); err == nil {
		t.Fatal("expected bad index name error")
	}
	// Valid index name (idx_users_1bad) but invalid index column ("1bad")
	if err := conn.CreateTable(ctx, "users", func(tb *db.TableBlueprint) {
		tb.ID()
		tb.Index("1bad")
	}); err == nil {
		t.Fatal("expected bad index column error")
	}
	// CREATE INDEX Exec error
	mock.onExec = func(q string, _ []any) (driver.Result, error) {
		if strings.HasPrefix(q, "CREATE INDEX") {
			return nil, errors.New("create index boom")
		}
		return mockResult{}, nil
	}
	if err := conn.CreateTable(ctx, "users", func(tb *db.TableBlueprint) {
		tb.ID()
		tb.Index("id")
	}); err == nil {
		t.Fatal("expected create index exec error")
	}
	mock.onExec = nil

	// DropTableIfExists invalid table name
	if err := conn.DropTableIfExists(ctx, "bad;table"); err == nil {
		t.Fatal("expected DropTableIfExists invalid ident error")
	}

	// Tables query error
	mock.onQuery = func(string, []any) (driver.Rows, error) {
		return nil, errors.New("tables query boom")
	}
	if _, err := conn.Tables(ctx); err == nil {
		t.Fatal("expected Tables query error")
	}
}

type migRow struct {
	name  string
	batch int64
	ranAt string
}

type migStore struct {
	mu          sync.Mutex
	rows        []migRow
	execFilter  func(q string, args []any) error
	queryFilter func(q string, args []any) error
}

func (s *migStore) attach(mock *mockInstance) {
	mock.onExec = func(q string, args []any) (driver.Result, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.execFilter != nil {
			if err := s.execFilter(q, args); err != nil {
				return nil, err
			}
		}
		if strings.HasPrefix(q, `INSERT INTO "_lyn_migrations"`) && len(args) == 3 {
			// Sorted columns: batch, name, ran_at
			batch, _ := args[0].(int64)
			name, _ := args[1].(string)
			ranAt, _ := args[2].(string)
			s.rows = append(s.rows, migRow{name: name, batch: batch, ranAt: ranAt})
		} else if strings.HasPrefix(q, `DELETE FROM "_lyn_migrations"`) && len(args) == 1 {
			target, _ := args[0].(string)
			filtered := s.rows[:0]
			for _, r := range s.rows {
				if r.name != target {
					filtered = append(filtered, r)
				}
			}
			s.rows = filtered
		}
		return mockResult{lastID: 1, rowsAffected: 1}, nil
	}
	mock.onQuery = func(q string, args []any) (driver.Rows, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.queryFilter != nil {
			if err := s.queryFilter(q, args); err != nil {
				return nil, err
			}
		}
		cp := append([]migRow(nil), s.rows...)
		if strings.Contains(q, "ORDER BY") {
			sort.Slice(cp, func(i, j int) bool {
				if cp[i].batch != cp[j].batch {
					return cp[i].batch > cp[j].batch
				}
				return cp[i].name > cp[j].name
			})
		}
		data := make([][]driver.Value, len(cp))
		for i, r := range cp {
			data[i] = []driver.Value{r.name, r.batch, r.ranAt}
		}
		return newMockRows([]string{"name", "batch", "ran_at"}, data, nil), nil
	}
}

func TestMigratorLifecycleSQLAndCodeMigrations(t *testing.T) {
	conn, mock := newMockConn(t, "lynmock_sqlite", "mig_life")
	store := &migStore{}
	store.attach(mock)

	dir := t.TempDir()
	// Subdir and non-.sql file must be ignored by allMigrations
	if err := os.Mkdir(filepath.Join(dir, "subdir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "README.txt"), []byte("ignore me"), 0o600); err != nil {
		t.Fatal(err)
	}
	sqlMig := "-- up\r\nCREATE TABLE notes (id INTEGER); ;\r\nCREATE INDEX idx_notes ON notes (id);\r\n-- down\r\nDROP TABLE notes;\r\n"
	if err := os.WriteFile(filepath.Join(dir, "002_create_notes.sql"), []byte(sqlMig), 0o600); err != nil {
		t.Fatal(err)
	}

	var upRan, downRan bool
	codeMig := db.Migration{
		Name: "001_create_users",
		Up: func(ctx context.Context, c *db.Connection) error {
			upRan = true
			return c.CreateTable(ctx, "users", func(tb *db.TableBlueprint) { tb.ID() })
		},
		Down: func(ctx context.Context, c *db.Connection) error {
			downRan = true
			return c.DropTableIfExists(ctx, "users")
		},
	}

	m := db.NewMigrator(conn, dir, codeMig)
	ctx := context.Background()

	// Status before migrating: both pending
	statuses, err := m.Status(ctx)
	if err != nil || len(statuses) != 2 || statuses[0].Applied || statuses[1].Applied {
		t.Fatalf("unexpected initial status: %+v err=%v", statuses, err)
	}

	// Migrate batch 1
	ran, err := m.Migrate(ctx)
	if err != nil {
		t.Fatalf("Migrate batch 1 failed: %v", err)
	}
	if !upRan || len(ran) != 2 || ran[0] != "001_create_users" || ran[1] != "002_create_notes" {
		t.Fatalf("unexpected batch 1 ran: %+v upRan=%v", ran, upRan)
	}

	// Second Migrate skips already-applied migrations
	ranAgain, err := m.Migrate(ctx)
	if err != nil || len(ranAgain) != 0 {
		t.Fatalf("expected 0 migrations on re-run, got %+v err=%v", ranAgain, err)
	}

	// Add a 3rd migration and migrate batch 2
	m.Migrations = append(m.Migrations, db.Migration{
		Name:    "003_add_tags",
		UpSQL:   "CREATE TABLE tags (id INTEGER);",
		DownSQL: "DROP TABLE tags;",
	})
	ran2, err := m.Migrate(ctx)
	if err != nil || len(ran2) != 1 || ran2[0] != "003_add_tags" {
		t.Fatalf("unexpected batch 2 ran: %+v err=%v", ran2, err)
	}

	// Status shows batch 1 and batch 2 applied
	statuses, err = m.Status(ctx)
	if err != nil || len(statuses) != 3 || !statuses[2].Applied || statuses[2].Batch != 2 {
		t.Fatalf("unexpected post-migrate status: %+v err=%v", statuses, err)
	}

	// Add an orphan migration row in batch 2 (not present in byName) to cover skip branch
	store.mu.Lock()
	store.rows = append(store.rows, migRow{name: "999_orphan_removed_file", batch: 2, ranAt: "2026-01-01T00:00:00Z"})
	store.mu.Unlock()

	// Rollback with steps <= 0 defaults to 1 (reverts batch 2, stops before batch 1!)
	rolled, err := m.Rollback(ctx, 0)
	if err != nil {
		t.Fatalf("Rollback batch 2 failed: %v", err)
	}
	if len(rolled) != 1 || rolled[0] != "003_add_tags" {
		t.Fatalf("expected only 003_add_tags rolled back, got %+v", rolled)
	}

	// Remove orphan row so batch 1 can be rolled back cleanly
	store.mu.Lock()
	store.rows = store.rows[:2]
	store.mu.Unlock()

	// Rollback with steps=2 rolls back batch 1 and exits cleanly when empty on step 2
	rolled2, err := m.Rollback(ctx, 2)
	if err != nil {
		t.Fatalf("Rollback batch 1 failed: %v", err)
	}
	if !downRan || len(rolled2) != 2 || rolled2[0] != "002_create_notes" || rolled2[1] != "001_create_users" {
		t.Fatalf("unexpected rollback batch 1: %+v downRan=%v", rolled2, downRan)
	}

	// Missing directory is ignored gracefully (os.IsNotExist)
	mMissingDir := db.NewMigrator(conn, filepath.Join(dir, "does_not_exist"))
	if _, err := mMissingDir.Status(ctx); err != nil {
		t.Fatalf("expected missing migration dir to be ignored, got %v", err)
	}
}

func TestMigratorErrorPaths(t *testing.T) {
	conn, mock := newMockConn(t, "lynmock_sqlite", "mig_err")
	store := &migStore{}
	store.attach(mock)
	ctx := context.Background()

	// 1. ensureTable error across Migrate and Rollback; Status makes no table
	store.execFilter = func(q string, _ []any) error {
		if strings.Contains(q, "_lyn_migrations") {
			return errors.New("ensure table fail")
		}
		return nil
	}
	m := db.NewMigrator(conn, "")
	if _, err := m.Migrate(ctx); err == nil {
		t.Fatal("expected Migrate ensureTable error")
	}
	if _, err := m.Rollback(ctx, 1); err == nil {
		t.Fatal("expected Rollback ensureTable error")
	}
	if _, err := m.Status(ctx); err != nil {
		t.Fatalf("Status writes to the database: %v", err)
	}
	store.execFilter = nil

	// 2. appliedMap / query error across Migrate, Status, Rollback
	store.queryFilter = func(string, []any) error { return errors.New("query migrations fail") }
	if _, err := m.Migrate(ctx); err == nil {
		t.Fatal("expected Migrate appliedMap error")
	}
	if _, err := m.Status(ctx); err == nil {
		t.Fatal("expected Status appliedMap error")
	}
	if _, err := m.Rollback(ctx, 1); err == nil {
		t.Fatal("expected Rollback query error")
	}
	store.queryFilter = nil

	// 3. allMigrations ReadDir error (Dir is a regular file, not a dir)
	regularFile := filepath.Join(t.TempDir(), "not_a_dir")
	if err := os.WriteFile(regularFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	mBadDir := db.NewMigrator(conn, regularFile)
	if _, err := mBadDir.Migrate(ctx); err == nil {
		t.Fatal("expected Migrate ReadDir error")
	}
	if _, err := mBadDir.Rollback(ctx, 1); err == nil {
		t.Fatal("expected Rollback ReadDir error")
	}
	if _, err := mBadDir.Status(ctx); err == nil {
		t.Fatal("expected Status ReadDir error")
	}

	// 4. allMigrations ReadFile error (unreadable .sql file when non-root)
	if os.Geteuid() != 0 {
		unreadableDir := t.TempDir()
		badSQL := filepath.Join(unreadableDir, "001_bad.sql")
		if err := os.WriteFile(badSQL, []byte("SELECT 1;"), 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(badSQL, 0o600) })
		mUnreadable := db.NewMigrator(conn, unreadableDir)
		if _, err := mUnreadable.Status(ctx); err == nil {
			t.Fatal("expected ReadFile error for unreadable sql file")
		}
	}

	// 5. Up function fails
	mUpFail := db.NewMigrator(conn, "", db.Migration{
		Name: "001_fail_up",
		Up:   func(context.Context, *db.Connection) error { return errors.New("up func boom") },
	})
	if _, err := mUpFail.Migrate(ctx); err == nil || !strings.Contains(err.Error(), "up func boom") {
		t.Fatalf("expected Up func error, got %v", err)
	}

	// 6. UpSQL exec fails
	store.execFilter = func(q string, _ []any) error {
		if strings.Contains(q, "BAD_UP_SQL") {
			return errors.New("up sql boom")
		}
		return nil
	}
	mUpSQLFail := db.NewMigrator(conn, "", db.Migration{
		Name:  "002_fail_upsql",
		UpSQL: "BAD_UP_SQL;",
	})
	if _, err := mUpSQLFail.Migrate(ctx); err == nil || !strings.Contains(err.Error(), "up sql boom") {
		t.Fatalf("expected UpSQL error, got %v", err)
	}
	store.execFilter = nil

	// 7. Down function fails & DownSQL fails
	store.mu.Lock()
	store.rows = []migRow{{name: "001_down_fn", batch: 1}}
	store.mu.Unlock()
	mDownFail := db.NewMigrator(conn, "", db.Migration{
		Name: "001_down_fn",
		Down: func(context.Context, *db.Connection) error { return errors.New("down func boom") },
	})
	if _, err := mDownFail.Rollback(ctx, 1); err == nil || !strings.Contains(err.Error(), "down func boom") {
		t.Fatalf("expected Down func error, got %v", err)
	}

	store.mu.Lock()
	store.rows = []migRow{{name: "002_down_sql", batch: 1}}
	store.mu.Unlock()
	store.execFilter = func(q string, _ []any) error {
		if strings.Contains(q, "BAD_DOWN_SQL") {
			return errors.New("down sql boom")
		}
		return nil
	}
	mDownSQLFail := db.NewMigrator(conn, "", db.Migration{
		Name:    "002_down_sql",
		DownSQL: "BAD_DOWN_SQL;",
	})
	if _, err := mDownSQLFail.Rollback(ctx, 1); err == nil || !strings.Contains(err.Error(), "down sql boom") {
		t.Fatalf("expected DownSQL error, got %v", err)
	}
}

// F2-65 (found on a real Postgres): concurrent CREATE TABLE/INDEX IF NOT EXISTS lets the losing session
// fail with a pg_type/pg_class unique violation; CreateTable retries once and the retry is a no-op.
func TestCreateTableRetriesConcurrentDDLRace(t *testing.T) {
	conn, mock := newMockConn(t, "lynmock_postgres", "schema_ddl_race")
	ctx := context.Background()
	failed := map[string]bool{}
	var mu sync.Mutex
	mock.onExec = func(q string, _ []any) (driver.Result, error) {
		mu.Lock()
		defer mu.Unlock()
		kind := strings.Fields(q)[1] // TABLE / INDEX
		if !failed[kind] {
			failed[kind] = true
			return nil, errors.New(`ERROR: duplicate key value violates unique constraint "pg_type_typname_nsp_index" (SQLSTATE 23505)`)
		}
		return mockResult{}, nil
	}
	if err := conn.CreateTable(ctx, "jobs", func(tb *db.TableBlueprint) {
		tb.ID()
		tb.String("queue")
		tb.Index("queue")
	}); err != nil {
		t.Fatalf("CreateTable after a lost DDL race: %v", err)
	}
	if n := len(mock.recorded()); n != 4 {
		t.Fatalf("expected CREATE TABLE and CREATE INDEX twice each, got %d statements", n)
	}

	// A persistent failure is reported with the first error.
	calls := 0
	mock.onExec = func(string, []any) (driver.Result, error) {
		calls++
		return nil, errors.New("boom " + strings.Repeat("!", calls))
	}
	if err := conn.CreateTable(ctx, "jobs", func(tb *db.TableBlueprint) { tb.ID() }); err == nil || err.Error() != "boom !" {
		t.Fatalf("expected first error, got %v", err)
	}
}

// F2-65 (found on a real MariaDB): strict mode rejects RFC 3339 ("2026-01-02T03:04:05Z") in a TIMESTAMP
// column, so migrations failed on MySQL/MariaDB; non-SQLite dialects now get "2006-01-02 15:04:05" (UTC).
func TestMigratorRanAtFormatPerDialect(t *testing.T) {
	for _, tc := range []struct {
		driver string
		want   string
	}{
		{"lynmock_sqlite", `^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ$`},
		{"lynmock_mysql", `^\d{4}-\d\d-\d\d \d\d:\d\d:\d\d$`},
		{"lynmock_postgres", `^\d{4}-\d\d-\d\d \d\d:\d\d:\d\d$`},
	} {
		conn, mock := newMockConn(t, tc.driver, "ranat_"+tc.driver)
		var ranAt string
		mock.onExec = func(q string, args []any) (driver.Result, error) {
			if strings.Contains(q, "INSERT INTO") && strings.Contains(q, "_lyn_migrations") && len(args) == 3 {
				ranAt, _ = args[2].(string)
			}
			return mockResult{rowsAffected: 1}, nil
		}
		m := db.NewMigrator(conn, "", db.Migration{Name: "m1", UpSQL: "SELECT 1"})
		m.DisableLock = true
		if _, err := m.Migrate(context.Background()); err != nil {
			t.Fatalf("%s: %v", tc.driver, err)
		}
		if !regexp.MustCompile(tc.want).MatchString(ranAt) {
			t.Fatalf("%s: ran_at = %q, want %s", tc.driver, ranAt, tc.want)
		}
	}
}

// MySQL 8 has no CREATE INDEX IF NOT EXISTS: CreateTable checks information_schema first and accepts a
// failed CREATE when another process created the index meanwhile.
func TestCreateTableMySQLIndexWithoutIfNotExists(t *testing.T) {
	conn, mock := newMockConn(t, "lynmock_mysql", "schema_mysql_index")
	ctx := context.Background()
	var mu sync.Mutex
	exists := []int64{0} // answers to successive information_schema lookups
	var execs []string
	createErr := error(nil)
	mock.onQuery = func(q string, args []any) (driver.Rows, error) {
		mu.Lock()
		defer mu.Unlock()
		if !strings.Contains(q, "information_schema.statistics") || len(args) != 2 {
			return nil, errors.New("unexpected query " + q)
		}
		n := exists[0]
		if len(exists) > 1 {
			exists = exists[1:]
		}
		return newMockRows([]string{"n"}, [][]driver.Value{{n}}, nil), nil
	}
	mock.onExec = func(q string, _ []any) (driver.Result, error) {
		mu.Lock()
		defer mu.Unlock()
		execs = append(execs, q)
		if strings.HasPrefix(q, "CREATE INDEX") {
			return nil, createErr
		}
		return mockResult{}, nil
	}
	create := func() error {
		return conn.CreateTable(ctx, "jobs", func(tb *db.TableBlueprint) {
			tb.ID()
			tb.String("queue")
			tb.Index("queue")
		})
	}
	reset := func(answers ...int64) {
		mu.Lock()
		exists, execs = answers, nil
		mu.Unlock()
	}

	// missing: plain CREATE INDEX (no IF NOT EXISTS)
	if err := create(); err != nil {
		t.Fatal(err)
	}
	if len(execs) != 2 || execs[1] != "CREATE INDEX `idx_jobs_queue` ON `jobs` (`queue`)" {
		t.Fatalf("unexpected statements: %q", execs)
	}
	// already there: no CREATE INDEX
	reset(1)
	if err := create(); err != nil || len(execs) != 1 {
		t.Fatalf("expected only CREATE TABLE, got %q, %v", execs, err)
	}
	// lost a race: the CREATE fails but the index exists now
	reset(0, 1)
	createErr = errors.New("Error 1061: Duplicate key name 'idx_jobs_queue'")
	if err := create(); err != nil {
		t.Fatalf("a concurrently created index must be accepted: %v", err)
	}
	// a real failure is reported
	reset(0, 0)
	if err := create(); err == nil || !strings.Contains(err.Error(), "1061") {
		t.Fatalf("expected the CREATE INDEX error, got %v", err)
	}
	// the lookup failing is reported
	mock.onQuery = func(string, []any) (driver.Rows, error) { return nil, errors.New("no information_schema") }
	if err := create(); err == nil || !strings.Contains(err.Error(), "information_schema") {
		t.Fatalf("expected the lookup error, got %v", err)
	}
	// an empty lookup result counts as missing
	mock.onQuery = func(string, []any) (driver.Rows, error) { return newMockRows([]string{"n"}, nil, nil), nil }
	createErr = nil
	if err := create(); err != nil {
		t.Fatal(err)
	}
}
