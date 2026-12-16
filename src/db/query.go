package db

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
)

var allowedOps = map[string]bool{
	"=": true, "!=": true, "<>": true, "<": true, "<=": true,
	">": true, ">=": true, "LIKE": true, "NOT LIKE": true, "ILIKE": true,
}

type whereClause struct {
	boolOp string // "AND" or "OR"
	col    string
	op     string
	val    any
	inVals []any
	isNull bool
	notNil bool
}

type joinClause struct {
	kind  string // INNER, LEFT, RIGHT
	table string
	left  string
	right string
}

type orderClause struct {
	col string
	dir string
}

// Query is an immutable, injection-hardened fluent SQL query builder.
type Query struct {
	conn          *Connection
	table         string
	columns       []string
	wheres        []whereClause
	joins         []joinClause
	orders        []orderClause
	limit         int
	offset        int
	hasLimit      bool
	hasOff        bool
	lockForUpdate bool
}

// Table starts a Query on this Connection.
func (c *Connection) Table(name string) *Query {
	return &Query{conn: c, table: name}
}

func (q *Query) clone() *Query {
	cp := *q
	cp.columns = append([]string(nil), q.columns...)
	cp.wheres = append([]whereClause(nil), q.wheres...)
	cp.joins = append([]joinClause(nil), q.joins...)
	cp.orders = append([]orderClause(nil), q.orders...)
	return &cp
}

func (q *Query) Select(cols ...string) *Query {
	cp := q.clone()
	cp.columns = append([]string(nil), cols...)
	return cp
}

func (q *Query) Where(col, op string, val any) *Query {
	cp := q.clone()
	cp.wheres = append(cp.wheres, whereClause{boolOp: "AND", col: col, op: strings.ToUpper(strings.TrimSpace(op)), val: val})
	return cp
}

func (q *Query) WhereEq(col string, val any) *Query {
	return q.Where(col, "=", val)
}

func (q *Query) OrWhere(col, op string, val any) *Query {
	cp := q.clone()
	cp.wheres = append(cp.wheres, whereClause{boolOp: "OR", col: col, op: strings.ToUpper(strings.TrimSpace(op)), val: val})
	return cp
}

func (q *Query) WhereIn(col string, vals []any) *Query {
	cp := q.clone()
	cp.wheres = append(cp.wheres, whereClause{boolOp: "AND", col: col, op: "IN", inVals: append([]any(nil), vals...)})
	return cp
}

func (q *Query) WhereNull(col string) *Query {
	cp := q.clone()
	cp.wheres = append(cp.wheres, whereClause{boolOp: "AND", col: col, isNull: true})
	return cp
}

func (q *Query) WhereNotNull(col string) *Query {
	cp := q.clone()
	cp.wheres = append(cp.wheres, whereClause{boolOp: "AND", col: col, notNil: true})
	return cp
}

func (q *Query) Join(table, left, right string) *Query {
	cp := q.clone()
	cp.joins = append(cp.joins, joinClause{kind: "INNER", table: table, left: left, right: right})
	return cp
}

func (q *Query) LeftJoin(table, left, right string) *Query {
	cp := q.clone()
	cp.joins = append(cp.joins, joinClause{kind: "LEFT", table: table, left: left, right: right})
	return cp
}

func (q *Query) OrderBy(col, dir string) *Query {
	cp := q.clone()
	d := strings.ToUpper(strings.TrimSpace(dir))
	if d != "DESC" {
		d = "ASC"
	}
	cp.orders = append(cp.orders, orderClause{col: col, dir: d})
	return cp
}

func (q *Query) Limit(n int) *Query {
	cp := q.clone()
	cp.limit = n
	cp.hasLimit = true
	return cp
}

func (q *Query) Offset(n int) *Query {
	cp := q.clone()
	cp.offset = n
	cp.hasOff = true
	return cp
}

// LockForUpdate requests a pessimistic row-level write lock (FOR UPDATE on Postgres/MySQL,
// WITH (UPDLOCK, ROWLOCK) on SQL Server, ignored on SQLite).
func (q *Query) LockForUpdate() *Query {
	cp := q.clone()
	cp.lockForUpdate = true
	return cp
}

// ToSelectSQL compiles the SELECT statement and parameter bindings.
func (q *Query) ToSelectSQL() (string, []any, error) {
	if q.conn == nil {
		return "", nil, fmt.Errorf("database connection is nil")
	}
	tbl, err := q.conn.QuoteIdent(q.table)
	if err != nil {
		return "", nil, err
	}

	cols := "*"
	if len(q.columns) > 0 {
		quoted := make([]string, len(q.columns))
		for i, c := range q.columns {
			qc, err := q.conn.QuoteIdent(c)
			if err != nil {
				return "", nil, err
			}
			quoted[i] = qc
		}
		cols = strings.Join(quoted, ", ")
	}

	useTop := q.conn.Dialect == DialectSQLServer && q.hasLimit && (!q.hasOff || q.offset == 0)

	var b strings.Builder
	b.WriteString("SELECT ")
	if useTop {
		b.WriteString(fmt.Sprintf("TOP %d ", q.limit))
	}
	b.WriteString(cols)
	b.WriteString(" FROM ")
	b.WriteString(tbl)
	if q.lockForUpdate && q.conn.Dialect == DialectSQLServer {
		b.WriteString(" WITH (UPDLOCK, ROWLOCK)")
	}

	for _, j := range q.joins {
		jt, err := q.conn.QuoteIdent(j.table)
		if err != nil {
			return "", nil, err
		}
		jl, err := q.conn.QuoteIdent(j.left)
		if err != nil {
			return "", nil, err
		}
		jr, err := q.conn.QuoteIdent(j.right)
		if err != nil {
			return "", nil, err
		}
		b.WriteString(fmt.Sprintf(" %s JOIN %s ON %s = %s", j.kind, jt, jl, jr))
	}

	var args []any
	whereSQL, whereArgs, err := q.buildWhere(1)
	if err != nil {
		return "", nil, err
	}
	if whereSQL != "" {
		b.WriteString(" WHERE ")
		b.WriteString(whereSQL)
		args = append(args, whereArgs...)
	}

	if len(q.orders) > 0 {
		b.WriteString(" ORDER BY ")
		for i, o := range q.orders {
			if i > 0 {
				b.WriteString(", ")
			}
			qc, err := q.conn.QuoteIdent(o.col)
			if err != nil {
				return "", nil, err
			}
			b.WriteString(qc + " " + o.dir)
		}
	}

	if q.conn.Dialect == DialectSQLServer {
		if !useTop && (q.hasLimit || q.hasOff) {
			if len(q.orders) == 0 {
				b.WriteString(" ORDER BY (SELECT NULL)")
			}
			b.WriteString(fmt.Sprintf(" OFFSET %d ROWS", q.offset))
			if q.hasLimit {
				b.WriteString(fmt.Sprintf(" FETCH NEXT %d ROWS ONLY", q.limit))
			}
		}
	} else {
		if q.hasLimit {
			b.WriteString(fmt.Sprintf(" LIMIT %d", q.limit))
		}
		if q.hasOff {
			b.WriteString(fmt.Sprintf(" OFFSET %d", q.offset))
		}
		if q.lockForUpdate && (q.conn.Dialect == DialectPostgres || q.conn.Dialect == DialectMySQL) {
			b.WriteString(" FOR UPDATE")
		}
	}
	return b.String(), args, nil
}

func (q *Query) buildWhere(startIdx int) (string, []any, error) {
	if len(q.wheres) == 0 {
		return "", nil, nil
	}
	var b strings.Builder
	var args []any
	idx := startIdx
	for i, w := range q.wheres {
		if i > 0 {
			b.WriteString(" " + w.boolOp + " ")
		}
		qc, err := q.conn.QuoteIdent(w.col)
		if err != nil {
			return "", nil, err
		}
		if w.isNull {
			b.WriteString(qc + " IS NULL")
			continue
		}
		if w.notNil {
			b.WriteString(qc + " IS NOT NULL")
			continue
		}
		if w.op == "IN" {
			if len(w.inVals) == 0 {
				b.WriteString("1 = 0")
				continue
			}
			phs := make([]string, len(w.inVals))
			for j, v := range w.inVals {
				phs[j] = q.conn.placeholder(idx)
				idx++
				args = append(args, v)
			}
			b.WriteString(fmt.Sprintf("%s IN (%s)", qc, strings.Join(phs, ", ")))
			continue
		}
		if !allowedOps[w.op] {
			return "", nil, fmt.Errorf("disallowed SQL operator %q", w.op)
		}
		b.WriteString(fmt.Sprintf("%s %s %s", qc, w.op, q.conn.placeholder(idx)))
		idx++
		args = append(args, w.val)
	}
	return b.String(), args, nil
}

func (q *Query) simpleWhereMap() map[string]any {
	var m map[string]any
	for _, w := range q.wheres {
		if w.boolOp == "AND" && w.op == "=" && !w.isNull && !w.notNil {
			if m == nil {
				m = make(map[string]any)
			}
			col := w.col
			if idx := strings.LastIndex(col, "."); idx >= 0 {
				col = col[idx+1:]
			}
			m[col] = w.val
		}
	}
	return m
}

func (q *Query) emitRead(ctx context.Context) {
	if fnPtr := readHook.Load(); fnPtr != nil {
		(*fnPtr)(ctx, ReadEvent{
			Table: q.table,
			Where: q.simpleWhereMap(),
		})
	}
}

// emitWrite reports a successful write to the write hook. A write inside a transaction is reported once
// the transaction has committed, and not at all if it (or the savepoint it ran in) rolls back: the hook's
// listeners (Live) must not announce rows other connections can't see yet, or never will.
func (q *Query) emitWrite(ctx context.Context, action string, id any, values map[string]any) {
	fnPtr := writeHook.Load()
	if fnPtr == nil {
		return
	}
	var cp map[string]any
	if values != nil {
		cp = make(map[string]any, len(values))
		for k, v := range values {
			cp[k] = v
		}
	}
	hook := *fnPtr
	ev := WriteEvent{
		Table:  q.table,
		Action: action,
		ID:     id,
		Values: cp,
	}
	q.conn.AfterCommit(ctx, func(ctx context.Context) { hook(ctx, ev) })
}

// Get executes the SELECT query and returns all matching rows.
func (q *Query) Get(ctx context.Context) ([]map[string]any, error) {
	sqlStr, args, err := q.ToSelectSQL()
	if err != nil {
		return nil, err
	}
	rows, err := q.conn.QueryRows(ctx, sqlStr, args...)
	if err != nil {
		return nil, err
	}
	q.emitRead(ctx)
	return rows, nil
}

// First executes the SELECT query with LIMIT 1 and returns the first row (or nil if none).
func (q *Query) First(ctx context.Context) (map[string]any, error) {
	rows, err := q.Limit(1).Get(ctx)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, nil
	}
	return rows[0], nil
}

// Count returns the number of rows matching the query's WHERE clauses.
func (q *Query) Count(ctx context.Context) (int64, error) {
	if q.conn == nil {
		return 0, fmt.Errorf("database connection is nil")
	}
	tbl, err := q.conn.QuoteIdent(q.table)
	if err != nil {
		return 0, err
	}
	var b strings.Builder
	b.WriteString("SELECT COUNT(*) AS cnt FROM ")
	b.WriteString(tbl)
	whereSQL, args, err := q.buildWhere(1)
	if err != nil {
		return 0, err
	}
	if whereSQL != "" {
		b.WriteString(" WHERE ")
		b.WriteString(whereSQL)
	}
	rows, err := q.conn.QueryRows(ctx, b.String(), args...)
	if err != nil {
		return 0, err
	}
	q.emitRead(ctx)
	if len(rows) == 0 {
		return 0, nil
	}
	switch v := rows[0]["cnt"].(type) {
	case int64:
		return v, nil
	case int:
		return int64(v), nil
	default:
		return 0, nil
	}
}

// Insert inserts a map of column->value into the table.
func (q *Query) Insert(ctx context.Context, values map[string]any) (sql.Result, error) {
	if q.conn == nil {
		return nil, fmt.Errorf("database connection is nil")
	}
	if len(values) == 0 {
		return nil, fmt.Errorf("insert requires at least one column")
	}
	tbl, err := q.conn.QuoteIdent(q.table)
	if err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	cols := make([]string, len(keys))
	phs := make([]string, len(keys))
	args := make([]any, len(keys))
	for i, k := range keys {
		qc, err := q.conn.QuoteIdent(k)
		if err != nil {
			return nil, err
		}
		cols[i] = qc
		phs[i] = q.conn.placeholder(i + 1)
		args[i] = values[k]
	}
	sqlStr := fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s)", tbl, strings.Join(cols, ", "), strings.Join(phs, ", "))
	res, err := q.conn.Exec(ctx, sqlStr, args...)
	if err != nil {
		return res, err
	}
	if writeHook.Load() != nil {
		id := values["id"]
		if id == nil && res != nil {
			if lid, lerr := res.LastInsertId(); lerr == nil && lid > 0 {
				id = lid
			}
		}
		q.emitWrite(ctx, "insert", id, values)
	}
	return res, nil
}

// Upsert performs a dialect-aware insert-or-update (ON CONFLICT for SQLite/Postgres,
// ON DUPLICATE KEY UPDATE for MySQL, MERGE for SQL Server).
func (q *Query) Upsert(ctx context.Context, values map[string]any, conflictCols []string, updateCols []string) (sql.Result, error) {
	if q.conn == nil {
		return nil, fmt.Errorf("database connection is nil")
	}
	if len(values) == 0 {
		return nil, fmt.Errorf("upsert requires at least one column")
	}
	if len(conflictCols) == 0 {
		return nil, fmt.Errorf("upsert requires at least one conflict column")
	}
	tbl, err := q.conn.QuoteIdent(q.table)
	if err != nil {
		return nil, err
	}

	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	qCols := make([]string, len(keys))
	phs := make([]string, len(keys))
	args := make([]any, len(keys))
	for i, k := range keys {
		qc, err := q.conn.QuoteIdent(k)
		if err != nil {
			return nil, err
		}
		qCols[i] = qc
		phs[i] = q.conn.placeholder(i + 1)
		args[i] = values[k]
	}

	conflictSet := make(map[string]bool, len(conflictCols))
	qConflict := make([]string, len(conflictCols))
	for i, c := range conflictCols {
		qc, err := q.conn.QuoteIdent(c)
		if err != nil {
			return nil, err
		}
		qConflict[i] = qc
		conflictSet[c] = true
	}

	var effUpdate []string
	if updateCols == nil {
		for _, k := range keys {
			if !conflictSet[k] {
				effUpdate = append(effUpdate, k)
			}
		}
	} else {
		effUpdate = updateCols
	}

	qUpdate := make([]string, len(effUpdate))
	for i, c := range effUpdate {
		qc, err := q.conn.QuoteIdent(c)
		if err != nil {
			return nil, err
		}
		qUpdate[i] = qc
	}

	var sqlStr string
	switch q.conn.Dialect {
	case DialectSQLServer:
		srcCols := make([]string, len(keys))
		srcVals := make([]string, len(keys))
		for i := range keys {
			srcCols[i] = fmt.Sprintf("%s AS %s", phs[i], qCols[i])
			srcVals[i] = "[s]." + qCols[i]
		}
		onParts := make([]string, len(qConflict))
		for i, qc := range qConflict {
			onParts[i] = fmt.Sprintf("[t].%s = [s].%s", qc, qc)
		}
		var b strings.Builder
		b.WriteString(fmt.Sprintf("MERGE INTO %s WITH (HOLDLOCK) AS [t] USING (SELECT %s) AS [s] ON (%s)",
			tbl, strings.Join(srcCols, ", "), strings.Join(onParts, " AND ")))
		if len(qUpdate) > 0 {
			setParts := make([]string, len(qUpdate))
			for i, qu := range qUpdate {
				setParts[i] = fmt.Sprintf("[t].%s = [s].%s", qu, qu)
			}
			b.WriteString(" WHEN MATCHED THEN UPDATE SET " + strings.Join(setParts, ", "))
		}
		b.WriteString(fmt.Sprintf(" WHEN NOT MATCHED THEN INSERT (%s) VALUES (%s);",
			strings.Join(qCols, ", "), strings.Join(srcVals, ", ")))
		sqlStr = b.String()

	case DialectMySQL:
		var upParts []string
		if len(qUpdate) == 0 {
			upParts = []string{fmt.Sprintf("%s = %s", qConflict[0], qConflict[0])}
		} else {
			upParts = make([]string, len(qUpdate))
			for i, qu := range qUpdate {
				upParts[i] = fmt.Sprintf("%s = VALUES(%s)", qu, qu)
			}
		}
		sqlStr = fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s) ON DUPLICATE KEY UPDATE %s",
			tbl, strings.Join(qCols, ", "), strings.Join(phs, ", "), strings.Join(upParts, ", "))

	default: // SQLite, Postgres
		if len(qUpdate) == 0 {
			sqlStr = fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s) ON CONFLICT (%s) DO NOTHING",
				tbl, strings.Join(qCols, ", "), strings.Join(phs, ", "), strings.Join(qConflict, ", "))
		} else {
			upParts := make([]string, len(qUpdate))
			for i, qu := range qUpdate {
				upParts[i] = fmt.Sprintf("%s = EXCLUDED.%s", qu, qu)
			}
			sqlStr = fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s) ON CONFLICT (%s) DO UPDATE SET %s",
				tbl, strings.Join(qCols, ", "), strings.Join(phs, ", "), strings.Join(qConflict, ", "), strings.Join(upParts, ", "))
		}
	}

	res, err := q.conn.Exec(ctx, sqlStr, args...)
	if err != nil {
		return res, err
	}
	if writeHook.Load() != nil {
		id := values["id"]
		if id == nil && res != nil {
			if lid, lerr := res.LastInsertId(); lerr == nil && lid > 0 {
				id = lid
			}
		}
		q.emitWrite(ctx, "upsert", id, values)
	}
	return res, nil
}

// Update updates columns matching the query's WHERE clauses.
func (q *Query) Update(ctx context.Context, values map[string]any) (sql.Result, error) {
	if q.conn == nil {
		return nil, fmt.Errorf("database connection is nil")
	}
	if len(values) == 0 {
		return nil, fmt.Errorf("update requires at least one column")
	}
	tbl, err := q.conn.QuoteIdent(q.table)
	if err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	sets := make([]string, len(keys))
	args := make([]any, len(keys))
	for i, k := range keys {
		qc, err := q.conn.QuoteIdent(k)
		if err != nil {
			return nil, err
		}
		sets[i] = fmt.Sprintf("%s = %s", qc, q.conn.placeholder(i+1))
		args[i] = values[k]
	}
	var b strings.Builder
	b.WriteString(fmt.Sprintf("UPDATE %s SET %s", tbl, strings.Join(sets, ", ")))
	whereSQL, whereArgs, err := q.buildWhere(len(keys) + 1)
	if err != nil {
		return nil, err
	}
	if whereSQL != "" {
		b.WriteString(" WHERE ")
		b.WriteString(whereSQL)
		args = append(args, whereArgs...)
	}
	res, err := q.conn.Exec(ctx, b.String(), args...)
	if err != nil {
		return res, err
	}
	if writeHook.Load() != nil {
		var id any
		if wm := q.simpleWhereMap(); wm != nil {
			id = wm["id"]
		}
		if id == nil {
			id = values["id"]
		}
		q.emitWrite(ctx, "update", id, values)
	}
	return res, nil
}

// Delete deletes rows matching the query's WHERE clauses.
func (q *Query) Delete(ctx context.Context) (sql.Result, error) {
	if q.conn == nil {
		return nil, fmt.Errorf("database connection is nil")
	}
	tbl, err := q.conn.QuoteIdent(q.table)
	if err != nil {
		return nil, err
	}
	var b strings.Builder
	b.WriteString("DELETE FROM ")
	b.WriteString(tbl)
	whereSQL, args, err := q.buildWhere(1)
	if err != nil {
		return nil, err
	}
	if whereSQL != "" {
		b.WriteString(" WHERE ")
		b.WriteString(whereSQL)
	}
	res, err := q.conn.Exec(ctx, b.String(), args...)
	if err != nil {
		return res, err
	}
	if writeHook.Load() != nil {
		var id any
		if wm := q.simpleWhereMap(); wm != nil {
			id = wm["id"]
		}
		q.emitWrite(ctx, "delete", id, nil)
	}
	return res, nil
}
