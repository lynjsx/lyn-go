package core

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// memDriver is a zero-dependency in-memory database/sql/driver ("meridian_mem")
// that supports the SQL subset emitted by github.com/lyn-framework/lyn-go/src/db
// (CREATE TABLE, DROP TABLE, INSERT, SELECT with WHERE/ORDER BY/LIMIT/COUNT, DELETE,
// and sqlite_master table listing). This lets src/db, src/notify ("database" channel),
// src/db.Migrator, and Lyn Studio's DB/Migrations explorer run cleanly with zero external deps.
var (
	memDriverOnce sync.Once
	memStoresMu   sync.Mutex
	memStores     = map[string]*memSQLStore{}
)

func registerMemSQLDriver() {
	memDriverOnce.Do(func() {
		sql.Register("meridian_mem", &memSQLDriver{})
	})
}

func getOrCreateMemStore(dsn string) *memSQLStore {
	memStoresMu.Lock()
	defer memStoresMu.Unlock()
	st, ok := memStores[dsn]
	if !ok {
		st = &memSQLStore{tables: map[string]*memTable{}}
		memStores[dsn] = st
	}
	return st
}

func resetMemStore(dsn string) {
	memStoresMu.Lock()
	delete(memStores, dsn)
	memStoresMu.Unlock()
}

type memTable struct {
	name    string
	columns []string
	rows    []map[string]any
	nextID  int64
}

type memSQLStore struct {
	mu     sync.RWMutex
	tables map[string]*memTable
}

type memSQLDriver struct{}

func (d *memSQLDriver) Open(dsn string) (driver.Conn, error) {
	return &memConn{store: getOrCreateMemStore(dsn)}, nil
}

type memConn struct {
	store *memSQLStore
}

func (c *memConn) Prepare(query string) (driver.Stmt, error) { return &memStmt{conn: c, query: query}, nil }
func (c *memConn) Close() error                              { return nil }
func (c *memConn) Begin() (driver.Tx, error)                 { return &memTx{}, nil }
func (c *memConn) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) {
	return &memTx{}, nil
}

func (c *memConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	return c.exec(query, namedToAny(args))
}

func (c *memConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	return c.query(query, namedToAny(args))
}

type memTx struct{}

func (t *memTx) Commit() error   { return nil }
func (t *memTx) Rollback() error { return nil }

type memStmt struct {
	conn  *memConn
	query string
}

func (s *memStmt) Close() error  { return nil }
func (s *memStmt) NumInput() int { return -1 }
func (s *memStmt) Exec(args []driver.Value) (driver.Result, error) {
	vals := make([]any, len(args))
	for i, v := range args {
		vals[i] = v
	}
	return s.conn.exec(s.query, vals)
}
func (s *memStmt) Query(args []driver.Value) (driver.Rows, error) {
	vals := make([]any, len(args))
	for i, v := range args {
		vals[i] = v
	}
	return s.conn.query(s.query, vals)
}

func namedToAny(args []driver.NamedValue) []any {
	out := make([]any, len(args))
	for i, a := range args {
		out[i] = a.Value
	}
	return out
}

var (
	reCreateTable = regexp.MustCompile(`(?is)^\s*CREATE\s+TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?["` + "`" + `]?([a-zA-Z0-9_]+)["` + "`" + `]?\s*\((.*)\)\s*;?\s*$`)
	reDropTable   = regexp.MustCompile(`(?is)^\s*DROP\s+TABLE\s+(?:IF\s+EXISTS\s+)?["` + "`" + `]?([a-zA-Z0-9_]+)["` + "`" + `]?\s*;?\s*$`)
	reInsert      = regexp.MustCompile(`(?is)^\s*INSERT\s+INTO\s+["` + "`" + `]?([a-zA-Z0-9_]+)["` + "`" + `]?\s*\(([^)]+)\)\s*VALUES\s*\(([^)]+)\)\s*;?\s*$`)
	reDelete      = regexp.MustCompile(`(?is)^\s*DELETE\s+FROM\s+["` + "`" + `]?([a-zA-Z0-9_]+)["` + "`" + `]?(?:\s+WHERE\s+(.*))?\s*;?\s*$`)
	reSelect      = regexp.MustCompile(`(?is)^\s*SELECT\s+(.*?)\s+FROM\s+["` + "`" + `]?([a-zA-Z0-9_]+)["` + "`" + `]?(?:\s+WHERE\s+(.*?))?(?:\s+ORDER\s+BY\s+(.*?))?(?:\s+LIMIT\s+(\d+))?(?:\s+OFFSET\s+(\d+))?\s*;?\s*$`)
	reWhereEq     = regexp.MustCompile(`(?i)["` + "`" + `]?([a-zA-Z0-9_]+)["` + "`" + `]?\s*(=|!=|>|<|>=|<=)\s*\?`)
)

func unquoteSQLIdent(s string) string {
	return strings.Trim(strings.TrimSpace(s), "\"`'")
}

func (c *memConn) exec(query string, args []any) (driver.Result, error) {
	q := strings.TrimSpace(query)
	upper := strings.ToUpper(q)
	if strings.HasPrefix(upper, "CREATE INDEX") || strings.HasPrefix(upper, "SAVEPOINT") ||
		strings.HasPrefix(upper, "RELEASE SAVEPOINT") || strings.HasPrefix(upper, "ROLLBACK TO") {
		return driver.RowsAffected(0), nil
	}

	c.store.mu.Lock()
	defer c.store.mu.Unlock()

	if m := reCreateTable.FindStringSubmatch(q); m != nil {
		tblName := m[1]
		if _, exists := c.store.tables[tblName]; !exists {
			parts := strings.Split(m[2], ",")
			cols := make([]string, 0, len(parts))
			for _, p := range parts {
				f := strings.Fields(strings.TrimSpace(p))
				if len(f) > 0 {
					cols = append(cols, unquoteSQLIdent(f[0]))
				}
			}
			c.store.tables[tblName] = &memTable{name: tblName, columns: cols}
		}
		return driver.RowsAffected(0), nil
	}

	if m := reDropTable.FindStringSubmatch(q); m != nil {
		delete(c.store.tables, m[1])
		return driver.RowsAffected(0), nil
	}

	if m := reInsert.FindStringSubmatch(q); m != nil {
		tblName := m[1]
		tbl, ok := c.store.tables[tblName]
		if !ok {
			tbl = &memTable{name: tblName}
			c.store.tables[tblName] = tbl
		}
		colParts := strings.Split(m[2], ",")
		row := make(map[string]any, len(colParts)+1)
		tbl.nextID++
		row["id"] = tbl.nextID
		for i, cp := range colParts {
			col := unquoteSQLIdent(cp)
			if i < len(args) {
				row[col] = args[i]
			}
			if !containsString(tbl.columns, col) {
				tbl.columns = append(tbl.columns, col)
			}
		}
		if !containsString(tbl.columns, "id") {
			tbl.columns = append([]string{"id"}, tbl.columns...)
		}
		tbl.rows = append(tbl.rows, row)
		return memResult{lastID: tbl.nextID, affected: 1}, nil
	}

	if m := reDelete.FindStringSubmatch(q); m != nil {
		tbl, ok := c.store.tables[m[1]]
		if !ok {
			return driver.RowsAffected(0), nil
		}
		whereClause := strings.TrimSpace(m[2])
		if whereClause == "" {
			n := int64(len(tbl.rows))
			tbl.rows = nil
			return driver.RowsAffected(n), nil
		}
		kept := make([]map[string]any, 0, len(tbl.rows))
		var deleted int64
		for _, r := range tbl.rows {
			if matchMemWhere(r, whereClause, args) {
				deleted++
			} else {
				kept = append(kept, r)
			}
		}
		tbl.rows = kept
		return driver.RowsAffected(deleted), nil
	}

	return nil, fmt.Errorf("meridian_mem: unsupported exec SQL: %s", q)
}

func (c *memConn) query(query string, args []any) (driver.Rows, error) {
	q := strings.TrimSpace(query)
	c.store.mu.RLock()
	defer c.store.mu.RUnlock()

	if strings.Contains(strings.ToLower(q), "sqlite_master") {
		names := make([]string, 0, len(c.store.tables))
		for name := range c.store.tables {
			names = append(names, name)
		}
		sort.Strings(names)
		data := make([][]driver.Value, 0, len(names))
		for _, n := range names {
			data = append(data, []driver.Value{n})
		}
		return &memRows{cols: []string{"name"}, data: data}, nil
	}

	m := reSelect.FindStringSubmatch(q)
	if m == nil {
		return nil, fmt.Errorf("meridian_mem: unsupported query SQL: %s", q)
	}
	selectExpr := strings.TrimSpace(m[1])
	tblName := m[2]
	whereClause := strings.TrimSpace(m[3])
	orderClause := strings.TrimSpace(m[4])
	limitStr := strings.TrimSpace(m[5])
	offsetStr := strings.TrimSpace(m[6])

	tbl, ok := c.store.tables[tblName]
	if !ok {
		return &memRows{cols: []string{"id"}}, nil
	}

	matched := make([]map[string]any, 0, len(tbl.rows))
	for _, r := range tbl.rows {
		if whereClause == "" || matchMemWhere(r, whereClause, args) {
			matched = append(matched, r)
		}
	}

	if strings.HasPrefix(strings.ToUpper(selectExpr), "COUNT(") {
		return &memRows{
			cols: []string{"count"},
			data: [][]driver.Value{{int64(len(matched))}},
		}, nil
	}

	if orderClause != "" {
		fields := strings.Fields(orderClause)
		orderCol := unquoteSQLIdent(fields[0])
		desc := len(fields) > 1 && strings.EqualFold(fields[1], "DESC")
		sort.SliceStable(matched, func(i, j int) bool {
			a := fmt.Sprint(matched[i][orderCol])
			b := fmt.Sprint(matched[j][orderCol])
			if ai, errA := strconv.ParseInt(a, 10, 64); errA == nil {
				if bi, errB := strconv.ParseInt(b, 10, 64); errB == nil {
					if desc {
						return ai > bi
					}
					return ai < bi
				}
			}
			if desc {
				return a > b
			}
			return a < b
		})
	}

	if offsetStr != "" {
		if off, err := strconv.Atoi(offsetStr); err == nil && off > 0 {
			if off >= len(matched) {
				matched = nil
			} else {
				matched = matched[off:]
			}
		}
	}
	if limitStr != "" {
		if lim, err := strconv.Atoi(limitStr); err == nil && lim >= 0 && lim < len(matched) {
			matched = matched[:lim]
		}
	}

	var cols []string
	if selectExpr == "*" {
		cols = append(cols, tbl.columns...)
	} else {
		for _, part := range strings.Split(selectExpr, ",") {
			cols = append(cols, unquoteSQLIdent(part))
		}
	}

	data := make([][]driver.Value, 0, len(matched))
	for _, r := range matched {
		rowVals := make([]driver.Value, len(cols))
		for i, col := range cols {
			rowVals[i] = toDriverValue(r[col])
		}
		data = append(data, rowVals)
	}
	return &memRows{cols: cols, data: data}, nil
}

func matchMemWhere(row map[string]any, clause string, args []any) bool {
	matches := reWhereEq.FindAllStringSubmatch(clause, -1)
	if len(matches) == 0 {
		return true
	}
	for i, m := range matches {
		if i >= len(args) {
			return false
		}
		col := m[1]
		op := m[2]
		got := fmt.Sprint(row[col])
		want := fmt.Sprint(args[i])
		switch op {
		case "=":
			if got != want {
				return false
			}
		case "!=":
			if got == want {
				return false
			}
		}
	}
	return true
}

func toDriverValue(v any) driver.Value {
	switch x := v.(type) {
	case nil:
		return nil
	case int64, float64, bool, []byte, string:
		return x
	case int:
		return int64(x)
	default:
		return fmt.Sprint(x)
	}
}

func containsString(list []string, target string) bool {
	for _, item := range list {
		if item == target {
			return true
		}
	}
	return false
}

type memResult struct {
	lastID   int64
	affected int64
}

func (r memResult) LastInsertId() (int64, error) { return r.lastID, nil }
func (r memResult) RowsAffected() (int64, error) { return r.affected, nil }

type memRows struct {
	cols []string
	data [][]driver.Value
	idx  int
}

func (r *memRows) Columns() []string { return r.cols }
func (r *memRows) Close() error      { return nil }
func (r *memRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.data) {
		return io.EOF
	}
	copy(dest, r.data[r.idx])
	r.idx++
	return nil
}
