package queue_test

// Pure-Go in-memory stub database/sql/driver for testing DatabaseDriver: a tiny SQL interpreter for the
// statement shapes the driver and the db query builder emit (all four dialects are normalised first).

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"maps"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/lynjsx/lyn-go/src/db"
)

type queueStubDB struct {
	mu          sync.Mutex
	jobs        []map[string]any
	failed      []map[string]any
	execErr     error
	deleteErr   error
	insertErr   error
	queryErr    error
	updateErr   error
	failNextDel bool

	createErrFor  string          // CREATE TABLE of this table fails
	missingCols   map[string]bool // "table.col" absent (simulates a pre-upgrade schema)
	alterErr      error
	alterRaced    bool // ALTER fails but the column exists afterwards (concurrent migration)
	indexErr      error
	uniqueIdx     bool
	mysqlIdxCount int64
	infoErr       error
	pragmaErr     error
	rowsAffErr    bool
	claimErr      error
	failedDelNoop bool               // DELETE on _lyn_failed_jobs affects 0 rows
	unchanged     bool               // UPDATE matches but reports 0 rows (MySQL/MariaDB: values already equal)
	indexErrOnce  error              // CREATE UNIQUE INDEX fails once while a concurrent worker creates it
	onClaim       func(*queueStubDB) // runs (locked) just before a claim UPDATE is applied
	onInsert      func(*queueStubDB) // runs (locked) just before an INSERT is applied
	// queryErrLater is returned by every query after queryErrAfterN more successful ones.
	queryErrAfterN int
	queryErrLater  error
	stmts          []string

	made   map[string]bool // the tables that were created
	saved  map[string]bool // those of before the transaction
	strict bool            // a query of a table that wasn't created fails
	raced  bool            // another process makes the tables right after such a query
}

var (
	qStubOnce  sync.Once
	qStubMapMu sync.Mutex
	qStubMap   = map[string]*queueStubDB{}
)

func openQueueStubConn(t *testing.T, name string) (*db.Connection, *queueStubDB) {
	t.Helper()
	qStubOnce.Do(func() {
		sql.Register("queuestub", &qStubDriver{})
	})
	st := &queueStubDB{missingCols: map[string]bool{}, made: map[string]bool{}}
	qStubMapMu.Lock()
	qStubMap[name] = st
	qStubMapMu.Unlock()
	t.Cleanup(func() {
		qStubMapMu.Lock()
		delete(qStubMap, name)
		qStubMapMu.Unlock()
	})
	conn, err := db.Connect("queuestub", name, "queue_test_"+name)
	if err != nil {
		t.Fatal(err)
	}
	return conn, st
}

func (st *queueStubDB) statements() []string {
	st.mu.Lock()
	defer st.mu.Unlock()
	return append([]string(nil), st.stmts...)
}

type qStubDriver struct{}

func (d *qStubDriver) Open(dsn string) (driver.Conn, error) {
	qStubMapMu.Lock()
	st := qStubMap[dsn]
	qStubMapMu.Unlock()
	if st == nil {
		return nil, fmt.Errorf("unknown queue stub dsn %q", dsn)
	}
	return &qStubConn{st: st}, nil
}

type qStubConn struct{ st *queueStubDB }

func (c *qStubConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (c *qStubConn) Close() error                        { return nil }
func (c *qStubConn) Begin() (driver.Tx, error) {
	c.st.mu.Lock()
	defer c.st.mu.Unlock()
	c.st.saved = maps.Clone(c.st.made)
	return qStubTx{c.st}, nil
}

type qStubTx struct{ st *queueStubDB }

func (qStubTx) Commit() error { return nil }

// Rollback takes back the tables made since Begin.
func (tx qStubTx) Rollback() error {
	tx.st.mu.Lock()
	defer tx.st.mu.Unlock()
	tx.st.made = tx.st.saved
	return nil
}

type qStubResult struct {
	n   int64
	err bool
}

func (r qStubResult) LastInsertId() (int64, error) { return 0, nil }
func (r qStubResult) RowsAffected() (int64, error) {
	if r.err {
		return 0, errors.New("rows affected unsupported")
	}
	return r.n, nil
}

var (
	reDollar   = regexp.MustCompile(`\$\d+`)
	reAtP      = regexp.MustCompile(`@p\d+`)
	reTop      = regexp.MustCompile(`SELECT TOP (\d+) `)
	reLimit    = regexp.MustCompile(` LIMIT (\d+)`)
	reTable    = regexp.MustCompile(`(?:FROM|INTO|UPDATE|TABLE) "(\w+)"`)
	reAlter    = regexp.MustCompile(`^ALTER TABLE "(\w+)" ADD (?:COLUMN )?(?:IF NOT EXISTS )?"(\w+)"`)
	rePragma   = regexp.MustCompile(`^PRAGMA table_info\("(\w+)"\)$`)
	reProbe    = regexp.MustCompile(`^SELECT "(\w+)" FROM "(\w+)" WHERE 1 = 0$`)
	reInsCols  = regexp.MustCompile(`\(([^)]*)\) VALUES`)
	reCond     = regexp.MustCompile(`^"(\w+)" (=|<=|>=|<|>|!=) \?$`)
	reSetParam = regexp.MustCompile(`^"(\w+)" = \?$`)
	reSetNull  = regexp.MustCompile(`^"(\w+)" = NULL$`)
	reSetIncr  = regexp.MustCompile(`^"(\w+)" = "(\w+)" \+ 1$`)
)

func normalizeSQL(q string) (string, int) {
	q = reDollar.ReplaceAllString(q, "?")
	q = reAtP.ReplaceAllString(q, "?")
	q = strings.NewReplacer("`", `"`, "[", `"`, "]", `"`).Replace(q)
	limit := -1
	if m := reTop.FindStringSubmatch(q); m != nil {
		limit, _ = strconv.Atoi(m[1])
		q = reTop.ReplaceAllString(q, "SELECT ")
	}
	if m := reLimit.FindStringSubmatch(q); m != nil {
		limit, _ = strconv.Atoi(m[1])
		q = reLimit.ReplaceAllString(q, "")
	}
	return q, limit
}

func (st *queueStubDB) tableRows(name string) *[]map[string]any {
	if name == "_lyn_failed_jobs" {
		return &st.failed
	}
	return &st.jobs
}

func asInt(v any) (int64, bool) {
	switch x := v.(type) {
	case int64:
		return x, true
	case int:
		return int64(x), true
	}
	return 0, false
}

func cmpVals(a, b any) int {
	ai, aok := asInt(a)
	bi, bok := asInt(b)
	if aok && bok {
		switch {
		case ai < bi:
			return -1
		case ai > bi:
			return 1
		}
		return 0
	}
	return strings.Compare(fmt.Sprint(a), fmt.Sprint(b))
}

// compileWhere turns `"a" = ? AND ("b" IS NULL OR "b" < ?)` into a predicate bound to args[start:].
func compileWhere(where string, args []driver.NamedValue, start int) (func(map[string]any) bool, int, error) {
	idx := start
	var compileCond func(c string) (func(map[string]any) bool, error)
	compileCond = func(c string) (func(map[string]any) bool, error) {
		c = strings.TrimSpace(c)
		switch {
		case c == "1 = 0":
			return func(map[string]any) bool { return false }, nil
		case strings.HasPrefix(c, "(") && strings.HasSuffix(c, ")"):
			var parts []func(map[string]any) bool
			for _, p := range strings.Split(c[1:len(c)-1], " OR ") {
				f, err := compileCond(p)
				if err != nil {
					return nil, err
				}
				parts = append(parts, f)
			}
			return func(r map[string]any) bool {
				for _, f := range parts {
					if f(r) {
						return true
					}
				}
				return false
			}, nil
		case strings.HasSuffix(c, " IS NOT NULL"):
			col := strings.Trim(strings.TrimSuffix(c, " IS NOT NULL"), `"`)
			return func(r map[string]any) bool { return r[col] != nil }, nil
		case strings.HasSuffix(c, " IS NULL"):
			col := strings.Trim(strings.TrimSuffix(c, " IS NULL"), `"`)
			return func(r map[string]any) bool { return r[col] == nil }, nil
		}
		m := reCond.FindStringSubmatch(c)
		if m == nil {
			return nil, fmt.Errorf("stub: unsupported condition %q", c)
		}
		col, op, val := m[1], m[2], args[idx].Value
		idx++
		return func(r map[string]any) bool {
			if r[col] == nil || val == nil {
				return false
			}
			x := cmpVals(r[col], val)
			switch op {
			case "=":
				return x == 0
			case "<=":
				return x <= 0
			case ">=":
				return x >= 0
			case "<":
				return x < 0
			case ">":
				return x > 0
			}
			return x != 0
		}, nil
	}
	if where == "" {
		return func(map[string]any) bool { return true }, idx, nil
	}
	var conds []func(map[string]any) bool
	for _, c := range strings.Split(where, " AND ") {
		f, err := compileCond(c)
		if err != nil {
			return nil, 0, err
		}
		conds = append(conds, f)
	}
	return func(r map[string]any) bool {
		for _, f := range conds {
			if !f(r) {
				return false
			}
		}
		return true
	}, idx, nil
}

func whereOf(q string) string {
	i := strings.Index(q, " WHERE ")
	if i < 0 {
		return ""
	}
	w := q[i+len(" WHERE "):]
	if j := strings.Index(w, " ORDER BY "); j >= 0 {
		w = w[:j]
	}
	return w
}

func (c *qStubConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	st := c.st
	st.mu.Lock()
	defer st.mu.Unlock()
	q, _ := normalizeSQL(query)
	st.stmts = append(st.stmts, query)
	switch {
	case strings.HasPrefix(q, "BEGIN"):
		st.saved = maps.Clone(st.made)
	case q == "ROLLBACK":
		st.made = st.saved
	}
	if strings.HasPrefix(q, "PRAGMA") || strings.Contains(q, "CREATE TABLE") {
		if st.createErrFor != "" && strings.Contains(q, `"`+st.createErrFor+`" (`) {
			return nil, errors.New("create table failed")
		}
		if m := reTable.FindStringSubmatch(strings.ReplaceAll(q, "TABLE IF NOT EXISTS", "TABLE")); m != nil {
			st.made[m[1]] = true
		}
		return driver.RowsAffected(0), nil
	}
	if st.execErr != nil {
		return nil, st.execErr
	}
	if err := st.absent(q); err != nil {
		return nil, err
	}
	switch {
	case strings.Contains(q, "CREATE UNIQUE INDEX"):
		if err := st.indexErrOnce; err != nil {
			st.indexErrOnce, st.mysqlIdxCount = nil, 1 // the other worker's index is now visible
			return nil, err
		}
		if st.indexErr != nil {
			return nil, st.indexErr
		}
		st.uniqueIdx = true
		return driver.RowsAffected(0), nil

	case strings.HasPrefix(q, "ALTER TABLE"):
		m := reAlter.FindStringSubmatch(q)
		if m == nil {
			return nil, fmt.Errorf("stub: bad ALTER %q", q)
		}
		if st.alterErr != nil {
			if st.alterRaced {
				delete(st.missingCols, m[1]+"."+m[2])
			}
			return nil, st.alterErr
		}
		delete(st.missingCols, m[1]+"."+m[2])
		return driver.RowsAffected(0), nil

	case strings.HasPrefix(q, "INSERT INTO"):
		if st.insertErr != nil {
			return nil, st.insertErr
		}
		if st.onInsert != nil {
			st.onInsert(st)
		}
		table := reTable.FindStringSubmatch(q)[1]
		cols := strings.Split(reInsCols.FindStringSubmatch(q)[1], ", ")
		row := map[string]any{}
		for i, col := range cols {
			row[strings.Trim(col, `"`)] = args[i].Value
		}
		rows := st.tableRows(table)
		for _, r := range *rows {
			if fmt.Sprint(r["id"]) == fmt.Sprint(row["id"]) {
				return nil, errors.New("UNIQUE constraint failed: id")
			}
			if table == "_lyn_jobs" && st.uniqueIdx && row["unique_key"] != nil &&
				r["queue"] == row["queue"] && r["unique_key"] == row["unique_key"] {
				return nil, errors.New("UNIQUE constraint failed: queue, unique_key")
			}
		}
		*rows = append(*rows, row)
		return qStubResult{n: 1, err: st.rowsAffErr}, nil

	case strings.HasPrefix(q, "UPDATE"):
		if st.updateErr != nil {
			return nil, st.updateErr
		}
		isClaim := strings.Contains(q, `+ 1`)
		if isClaim && st.claimErr != nil {
			return nil, st.claimErr
		}
		if isClaim && st.onClaim != nil {
			st.onClaim(st)
		}
		table := reTable.FindStringSubmatch(q)[1]
		setPart := q[strings.Index(q, " SET ")+5:]
		if i := strings.Index(setPart, " WHERE "); i >= 0 {
			setPart = setPart[:i]
		}
		idx := 0
		type assign func(map[string]any)
		var assigns []assign
		for _, a := range strings.Split(setPart, ", ") {
			switch {
			case reSetParam.MatchString(a):
				col, val := reSetParam.FindStringSubmatch(a)[1], args[idx].Value
				idx++
				assigns = append(assigns, func(r map[string]any) { r[col] = val })
			case reSetNull.MatchString(a):
				col := reSetNull.FindStringSubmatch(a)[1]
				assigns = append(assigns, func(r map[string]any) { r[col] = nil })
			case reSetIncr.MatchString(a):
				col := reSetIncr.FindStringSubmatch(a)[1]
				assigns = append(assigns, func(r map[string]any) { n, _ := asInt(r[col]); r[col] = n + 1 })
			default:
				return nil, fmt.Errorf("stub: bad SET %q", a)
			}
		}
		pred, _, err := compileWhere(whereOf(q), args, idx)
		if err != nil {
			return nil, err
		}
		var n int64
		for _, r := range *st.tableRows(table) {
			if pred(r) {
				for _, f := range assigns {
					f(r)
				}
				if !st.unchanged {
					n++
				}
			}
		}
		return qStubResult{n: n, err: st.rowsAffErr}, nil

	case strings.HasPrefix(q, "DELETE FROM"):
		table := reTable.FindStringSubmatch(q)[1]
		if st.deleteErr != nil {
			return nil, st.deleteErr
		}
		if table == "_lyn_jobs" && st.failNextDel {
			st.failNextDel = false
			return nil, errors.New("delete job failed")
		}
		if table == "_lyn_failed_jobs" && st.failedDelNoop {
			return qStubResult{n: 0, err: st.rowsAffErr}, nil
		}
		pred, _, err := compileWhere(whereOf(q), args, 0)
		if err != nil {
			return nil, err
		}
		rows := st.tableRows(table)
		kept := (*rows)[:0]
		var n int64
		for _, r := range *rows {
			if pred(r) {
				n++
				continue
			}
			kept = append(kept, r)
		}
		*rows = kept
		return qStubResult{n: n, err: st.rowsAffErr}, nil
	}
	return driver.RowsAffected(0), nil
}

var (
	jobCols    = []string{"id", "name", "queue", "payload", "overflow_key", "priority", "unique_key", "attempts", "max_tries", "available_at", "created_at", "reserved_at", "reserved_by"}
	failedCols = []string{"id", "name", "queue", "payload", "overflow_key", "priority", "unique_key", "attempts", "max_tries", "error", "failed_at"}
)

func (c *qStubConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	st := c.st
	st.mu.Lock()
	defer st.mu.Unlock()
	q, limit := normalizeSQL(query)
	st.stmts = append(st.stmts, query)
	if st.queryErr != nil {
		return nil, st.queryErr
	}
	if st.queryErrLater != nil {
		if st.queryErrAfterN <= 0 {
			err := st.queryErrLater
			st.queryErrLater = nil
			return nil, err
		}
		st.queryErrAfterN--
	}
	if strings.HasPrefix(q, "SELECT 1 AS n FROM ") { // is the unique index there?
		rows := []map[string]any{{"n": int64(1)}}
		if !st.uniqueIdx {
			rows = nil
		}
		return &qStubRows{cols: []string{"n"}, rows: rows}, nil
	}
	if strings.Contains(q, "sqlite_master") || strings.Contains(q, "pg_tables") || strings.Contains(q, "INFORMATION_SCHEMA.TABLES") || strings.HasPrefix(q, "SHOW ") {
		var rows []map[string]any
		for name := range st.made {
			rows = append(rows, map[string]any{"name": name})
		}
		return &qStubRows{cols: []string{"name"}, rows: rows}, nil
	}
	if strings.Contains(q, "INFORMATION_SCHEMA.TABLE_CONSTRAINTS") || strings.Contains(q, "information_schema.table_constraints") || strings.Contains(q, "pg_constraint") || strings.Contains(q, "SELECT column_name AS name FROM information_schema.statistics") {
		return &qStubRows{cols: []string{"name"}}, nil // (the primary keys, which nobody asks for here)
	}
	if strings.Contains(strings.ToLower(q), "information_schema.columns where") {
		q = `PRAGMA table_info("` + fmt.Sprint(args[0].Value) + `")`
	}
	if m := rePragma.FindStringSubmatch(q); m != nil {
		if st.pragmaErr != nil {
			return nil, st.pragmaErr
		}
		cols := jobCols
		if m[1] == "_lyn_failed_jobs" {
			cols = failedCols
		}
		var rows []map[string]any
		for _, c := range cols {
			if !st.missingCols[m[1]+"."+c] {
				rows = append(rows, map[string]any{"name": c})
			}
		}
		return &qStubRows{cols: []string{"name"}, rows: rows}, nil
	}
	if m := reProbe.FindStringSubmatch(q); m != nil {
		if st.missingCols[m[2]+"."+m[1]] {
			return nil, fmt.Errorf("no such column: %s", m[1])
		}
		return &qStubRows{cols: []string{m[1]}}, nil
	}
	if strings.Contains(q, "information_schema") {
		if st.infoErr != nil {
			return nil, st.infoErr
		}
		return &qStubRows{cols: []string{"n"}, rows: []map[string]any{{"n": st.mysqlIdxCount}}}, nil
	}
	if err := st.absent(q); err != nil {
		return nil, err
	}
	table := reTable.FindStringSubmatch(q)[1]
	pred, _, err := compileWhere(whereOf(q), args, 0)
	if err != nil {
		return nil, err
	}
	var matched []map[string]any
	for _, r := range *st.tableRows(table) {
		if pred(r) {
			cp := make(map[string]any, len(r))
			for k, v := range r {
				cp[k] = v
			}
			matched = append(matched, cp)
		}
	}
	cols := jobCols
	if table == "_lyn_failed_jobs" {
		cols = failedCols
		sort.SliceStable(matched, func(i, j int) bool { return cmpVals(matched[i]["failed_at"], matched[j]["failed_at"]) > 0 })
	} else {
		sort.SliceStable(matched, func(i, j int) bool {
			if x := cmpVals(matched[i]["priority"], matched[j]["priority"]); x != 0 {
				return x > 0
			}
			if x := cmpVals(matched[i]["available_at"], matched[j]["available_at"]); x != 0 {
				return x < 0
			}
			return cmpVals(matched[i]["created_at"], matched[j]["created_at"]) < 0
		})
	}
	if limit >= 0 && len(matched) > limit {
		matched = matched[:limit]
	}
	return &qStubRows{cols: cols, rows: matched}, nil
}

// absent is the error of a statement about a table that isn't there.
func (st *queueStubDB) absent(q string) error {
	if m := reTable.FindStringSubmatch(q); st.strict && m != nil && !st.made[m[1]] {
		if st.raced {
			st.made["_lyn_jobs"], st.made["_lyn_failed_jobs"], st.uniqueIdx = true, true, true
		}
		return fmt.Errorf("no such table: %s", m[1])
	}
	return nil
}

type qStubRows struct {
	cols []string
	rows []map[string]any
	idx  int
}

func (r *qStubRows) Columns() []string { return r.cols }
func (r *qStubRows) Close() error      { return nil }
func (r *qStubRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	row := r.rows[r.idx]
	r.idx++
	for i, c := range r.cols {
		dest[i] = row[c]
	}
	return nil
}
