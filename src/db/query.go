package db

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"
	"sort"
	"strconv"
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
	group  []whereClause // conditions in parentheses (WhereGroup)
}

type havingClause struct {
	expr string // a grouped column, a selected alias or an aggregate such as COUNT(*)
	op   string
	val  any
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
	groups        []string
	havings       []havingClause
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
	cp.groups = append([]string(nil), q.groups...)
	cp.havings = append([]havingClause(nil), q.havings...)
	cp.joins = append([]joinClause(nil), q.joins...)
	cp.orders = append([]orderClause(nil), q.orders...)
	return &cp
}

// Select names the columns to read (default: all). Besides columns it takes aggregates, with an alias:
// Select("status", "COUNT(*) AS orders", "SUM(total) AS revenue").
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

// WhereGroup adds the conditions fn puts on its query in parentheses, so an OR can't widen the rest:
//
//	q.WhereEq("user_id", id).WhereGroup(func(q *db.Query) *db.Query {
//		return q.Where("title", "LIKE", s).OrWhere("body", "LIKE", s)
//	}) // user_id = ? AND (title LIKE ? OR body LIKE ?)
func (q *Query) WhereGroup(fn func(q *Query) *Query) *Query {
	inner := fn(&Query{conn: q.conn, table: q.table})
	if inner == nil || len(inner.wheres) == 0 {
		return q
	}
	cp := q.clone()
	cp.wheres = append(cp.wheres, whereClause{boolOp: "AND", group: inner.wheres})
	return cp
}

// GroupBy groups the rows by cols; select the cols and aggregates over each group.
func (q *Query) GroupBy(cols ...string) *Query {
	cp := q.clone()
	cp.groups = append(cp.groups, cols...)
	return cp
}

// Having filters groups. expr is an aggregate ("COUNT(*)"), an alias given in Select, or a grouped column.
func (q *Query) Having(expr, op string, val any) *Query {
	cp := q.clone()
	cp.havings = append(cp.havings, havingClause{expr: expr, op: strings.ToUpper(strings.TrimSpace(op)), val: val})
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
	cols := "*"
	if len(q.columns) > 0 {
		quoted := make([]string, len(q.columns))
		for i, c := range q.columns {
			qc, err := q.conn.selectExpr(c)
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
	from, args, err := q.fromSQL()
	if err != nil {
		return "", nil, err
	}
	b.WriteString(from)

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

// fromSQL compiles everything from FROM to HAVING, which Get, Count and the aggregates share.
func (q *Query) fromSQL() (string, []any, error) {
	tbl, err := q.conn.QuoteIdent(q.table)
	if err != nil {
		return "", nil, err
	}
	var b strings.Builder
	b.WriteString(" FROM " + tbl)
	if q.lockForUpdate && q.conn.Dialect == DialectSQLServer {
		b.WriteString(" WITH (UPDLOCK, ROWLOCK)")
	}
	for _, j := range q.joins {
		var parts [3]string
		for i, ident := range []string{j.table, j.left, j.right} {
			if parts[i], err = q.conn.QuoteIdent(ident); err != nil {
				return "", nil, err
			}
		}
		b.WriteString(fmt.Sprintf(" %s JOIN %s ON %s = %s", j.kind, parts[0], parts[1], parts[2]))
	}
	whereSQL, args, err := q.buildWhere(1)
	if err != nil {
		return "", nil, err
	}
	if whereSQL != "" {
		b.WriteString(" WHERE " + whereSQL)
	}
	for i, g := range q.groups {
		qc, err := q.conn.QuoteIdent(g)
		if err != nil {
			return "", nil, err
		}
		if i == 0 {
			b.WriteString(" GROUP BY " + qc)
		} else {
			b.WriteString(", " + qc)
		}
	}
	for i, h := range q.havings {
		expr, err := q.havingExpr(h.expr)
		if err != nil {
			return "", nil, err
		}
		if !allowedOps[h.op] {
			return "", nil, fmt.Errorf("disallowed SQL operator %q", h.op)
		}
		args = append(args, h.val)
		if i == 0 {
			b.WriteString(" HAVING ")
		} else {
			b.WriteString(" AND ")
		}
		b.WriteString(expr + " " + h.op + " " + q.conn.placeholder(len(args)))
	}
	return b.String(), args, nil
}

var (
	reAggregate = regexp.MustCompile(`(?i)^\s*(COUNT|SUM|AVG|MIN|MAX)\(\s*(DISTINCT\s+)?([A-Za-z0-9_.*]+)\s*\)\s*$`)
	reAlias     = regexp.MustCompile(`(?i)^(.*\S)\s+AS\s+([A-Za-z_][A-Za-z0-9_]*)\s*$`)
)

// aggregateExpr compiles "SUM(total)"; ok is false when expr isn't an aggregate call.
func (c *Connection) aggregateExpr(expr string) (sql string, ok bool, err error) {
	m := reAggregate.FindStringSubmatch(expr)
	if m == nil {
		return "", false, nil
	}
	fn := strings.ToUpper(m[1])
	arg, err := c.QuoteIdent(m[3])
	if err != nil {
		return "", false, err
	}
	if strings.HasSuffix(arg, "*") && (fn != "COUNT" || m[2] != "") {
		return "", false, fmt.Errorf("%s needs a column, not *", strings.TrimSpace(expr))
	}
	if fn == "AVG" && c.Dialect == DialectSQLServer {
		arg = "CAST(" + arg + " AS FLOAT)" // the average of integers is an integer there
	}
	if m[2] != "" {
		arg = "DISTINCT " + arg
	}
	return fn + "(" + arg + ")", true, nil
}

// selectExpr compiles one Select entry: a column or an aggregate, with an optional alias.
func (c *Connection) selectExpr(entry string) (string, error) {
	expr, alias := entry, ""
	if m := reAlias.FindStringSubmatch(entry); m != nil {
		expr, alias = m[1], m[2]
	}
	out, ok, err := c.aggregateExpr(expr)
	if err != nil {
		return "", err
	}
	if !ok {
		if out, err = c.QuoteIdent(expr); err != nil {
			return "", err
		}
	}
	if alias == "" {
		return out, nil
	}
	qa, err := c.QuoteIdent(alias)
	return out + " AS " + qa, err
}

// havingExpr compiles a Having expression. An alias is replaced by what it names: PostgreSQL and SQL
// Server don't know aliases in HAVING.
func (q *Query) havingExpr(expr string) (string, error) {
	for _, entry := range q.columns {
		if m := reAlias.FindStringSubmatch(entry); m != nil && m[2] == strings.TrimSpace(expr) {
			expr = m[1]
			break
		}
	}
	if out, ok, err := q.conn.aggregateExpr(expr); ok || err != nil {
		return out, err
	}
	return q.conn.QuoteIdent(strings.TrimSpace(expr))
}

func (q *Query) buildWhere(startIdx int) (string, []any, error) {
	return q.conditions(q.wheres, startIdx)
}

func (q *Query) conditions(wheres []whereClause, startIdx int) (string, []any, error) {
	if len(wheres) == 0 {
		return "", nil, nil
	}
	var b strings.Builder
	var args []any
	idx := startIdx
	for i, w := range wheres {
		if i > 0 {
			b.WriteString(" " + w.boolOp + " ")
		}
		if w.group != nil {
			inner, innerArgs, err := q.conditions(w.group, idx)
			if err != nil {
				return "", nil, err
			}
			b.WriteString("(" + inner + ")")
			args = append(args, innerArgs...)
			idx += len(innerArgs)
			continue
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

// Count returns the number of matching rows, or of groups after GroupBy. Limit and Offset don't apply.
func (q *Query) Count(ctx context.Context) (int64, error) {
	if q.conn == nil {
		return 0, fmt.Errorf("database connection is nil")
	}
	from, args, err := q.fromSQL()
	if err != nil {
		return 0, err
	}
	stmt := "SELECT COUNT(*) AS cnt" + from
	if len(q.groups) > 0 {
		stmt = "SELECT COUNT(*) AS cnt FROM (SELECT 1 AS x" + from + ") lyn_groups"
	}
	rows, err := q.conn.QueryRows(ctx, stmt, args...)
	if err != nil {
		return 0, err
	}
	q.emitRead(ctx)
	if len(rows) == 0 {
		return 0, nil
	}
	n, _ := toFloat(rows[0]["cnt"])
	return int64(n), nil
}

// Sum adds up col over the matching rows (0 when there are none).
func (q *Query) Sum(ctx context.Context, col string) (float64, error) {
	return q.number(ctx, "SUM", col)
}

// Avg returns the average of col over the matching rows (0 when there are none).
func (q *Query) Avg(ctx context.Context, col string) (float64, error) {
	return q.number(ctx, "AVG", col)
}

// Max returns the largest value of col as the database gives it, or nil when no row matches.
func (q *Query) Max(ctx context.Context, col string) (any, error) {
	return q.aggregate(ctx, "MAX", col)
}

// Min returns the smallest value of col as the database gives it, or nil when no row matches.
func (q *Query) Min(ctx context.Context, col string) (any, error) {
	return q.aggregate(ctx, "MIN", col)
}

func (q *Query) number(ctx context.Context, fn, col string) (float64, error) {
	v, err := q.aggregate(ctx, fn, col)
	if err != nil || v == nil {
		return 0, err
	}
	return toFloat(v)
}

func (q *Query) aggregate(ctx context.Context, fn, col string) (any, error) {
	if q.conn == nil {
		return nil, fmt.Errorf("database connection is nil")
	}
	if len(q.groups) > 0 {
		return nil, fmt.Errorf("%s after GroupBy has one value per group: use Select(\"%s(%s) AS value\").Get", fn, fn, col)
	}
	expr, ok, err := q.conn.aggregateExpr(fn + "(" + col + ")")
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("invalid SQL identifier %q", col)
	}
	from, args, err := q.fromSQL()
	if err != nil {
		return nil, err
	}
	rows, err := q.conn.QueryRows(ctx, "SELECT "+expr+" AS agg"+from, args...)
	if err != nil {
		return nil, err
	}
	q.emitRead(ctx)
	if len(rows) == 0 {
		return nil, nil
	}
	return rows[0]["agg"], nil
}

// toFloat reads a number as drivers return it: an integer, a float, or text for DECIMAL columns.
func toFloat(v any) (float64, error) {
	switch n := v.(type) {
	case int64:
		return float64(n), nil
	case int:
		return float64(n), nil
	case float64:
		return n, nil
	case float32:
		return float64(n), nil
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(fmt.Sprint(v)), 64)
	if err != nil {
		return 0, fmt.Errorf("db: %v (%T) is not a number", v, v)
	}
	return f, nil
}

// Pluck returns one column of every matching row, in the query's order.
func (q *Query) Pluck(ctx context.Context, col string) ([]any, error) {
	rows, err := q.Select(col).Get(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]any, 0, len(rows))
	for _, row := range rows {
		for _, v := range row { // one column, whatever the driver calls it
			out = append(out, v)
		}
	}
	return out, nil
}

// PluckAs is Pluck with values of type T: PluckAs[string](ctx, db.Table("notes"), "title"). NULL becomes
// T's zero value, and integers convert between sizes.
func PluckAs[T any](ctx context.Context, q *Query, col string) ([]T, error) {
	vals, err := q.Pluck(ctx, col)
	if err != nil {
		return nil, err
	}
	out := make([]T, len(vals))
	for i, v := range vals {
		if v == nil {
			continue
		}
		if t, ok := v.(T); ok {
			out[i] = t
			continue
		}
		if err := decodeRowGeneric(map[string]any{"v": v}, &struct{ V *T }{&out[i]}); err != nil {
			return nil, fmt.Errorf("db: %s: %w", col, err)
		}
	}
	return out, nil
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

// onlyWheres refuses what an UPDATE or DELETE would leave out of its SQL: it would then change every row that
// the conditions match, not only the ones the query describes.
func (q *Query) onlyWheres(what string) error {
	for _, part := range []struct {
		name string
		used bool
	}{
		{"Join", len(q.joins) > 0}, {"GroupBy", len(q.groups) > 0}, {"Having", len(q.havings) > 0},
		{"Limit", q.hasLimit}, {"Offset", q.hasOff},
	} {
		if part.used {
			return fmt.Errorf("%s can't follow %s, which it would ignore: read the ids of the rows first, then use WhereIn(\"id\", ids)", what, part.name)
		}
	}
	return nil
}

// Update updates columns matching the query's WHERE clauses. A Join, GroupBy, Having, Limit or Offset is an error.
func (q *Query) Update(ctx context.Context, values map[string]any) (sql.Result, error) {
	if q.conn == nil {
		return nil, fmt.Errorf("database connection is nil")
	}
	if err := q.onlyWheres("Update"); err != nil {
		return nil, err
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

// Delete deletes rows matching the query's WHERE clauses. A Join, GroupBy, Having, Limit or Offset is an error.
func (q *Query) Delete(ctx context.Context) (sql.Result, error) {
	if q.conn == nil {
		return nil, fmt.Errorf("database connection is nil")
	}
	if err := q.onlyWheres("Delete"); err != nil {
		return nil, err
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
