package db

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// ColumnDef describes a table column in a Schema migration.
type ColumnDef struct {
	Name       string
	Kind       string // id, string, text, integer, bigint, float, decimal, boolean, date, timestamp, json, enum
	Length     int
	Scale      int      // decimal: digits after the point
	Values     []string // enum: the allowed values
	Nullable   bool
	Unique     bool
	PrimaryKey bool
	Default    string
	HasDefault bool
	First      int64 // id: the number of the first row, 1 when it isn't set
}

// TableBlueprint collects columns and indexes for CREATE TABLE.
type TableBlueprint struct {
	name    string
	dialect Dialect
	columns []*ColumnDef
	indexes [][]string
	foreign []*ForeignKey
}

// ForeignKey is a FOREIGN KEY constraint of a new table. See TableBlueprint.ForeignID and Foreign.
type ForeignKey struct {
	column, table, refColumn, onDelete string
}

// OnDelete says what happens to this table's rows when the row they point to is deleted: "cascade",
// "set null", "restrict" or "no action".
func (f *ForeignKey) OnDelete(action string) *ForeignKey {
	f.onDelete = strings.ToUpper(strings.TrimSpace(action))
	return f
}

func (t *TableBlueprint) ID(name ...string) *ColumnDef {
	n := "id"
	if len(name) > 0 && name[0] != "" {
		n = name[0]
	}
	c := &ColumnDef{Name: n, Kind: "id", PrimaryKey: true}
	t.columns = append(t.columns, c)
	return c
}

func (t *TableBlueprint) String(name string, length ...int) *ColumnDef {
	l := 255
	if len(length) > 0 && length[0] > 0 {
		l = length[0]
	}
	c := &ColumnDef{Name: name, Kind: "string", Length: l}
	t.columns = append(t.columns, c)
	return c
}

func (t *TableBlueprint) Text(name string) *ColumnDef {
	c := &ColumnDef{Name: name, Kind: "text"}
	t.columns = append(t.columns, c)
	return c
}

func (t *TableBlueprint) Integer(name string) *ColumnDef {
	c := &ColumnDef{Name: name, Kind: "integer"}
	t.columns = append(t.columns, c)
	return c
}

// BigInteger adds a 64-bit integer column (BIGINT; INTEGER on SQLite).
func (t *TableBlueprint) BigInteger(name string) *ColumnDef {
	c := &ColumnDef{Name: name, Kind: "bigint"}
	t.columns = append(t.columns, c)
	return c
}

func (t *TableBlueprint) Float(name string) *ColumnDef {
	c := &ColumnDef{Name: name, Kind: "float"}
	t.columns = append(t.columns, c)
	return c
}

func (t *TableBlueprint) Boolean(name string) *ColumnDef {
	c := &ColumnDef{Name: name, Kind: "boolean"}
	t.columns = append(t.columns, c)
	return c
}

func (t *TableBlueprint) Timestamp(name string) *ColumnDef {
	c := &ColumnDef{Name: name, Kind: "timestamp"}
	t.columns = append(t.columns, c)
	return c
}

// Decimal adds an exact number such as a price: Decimal("price", 10, 2). Drivers return it as text
// (SQLite has no exact decimals: there it is a NUMERIC column).
func (t *TableBlueprint) Decimal(name string, precision, scale int) *ColumnDef {
	c := &ColumnDef{Name: name, Kind: "decimal", Length: precision, Scale: scale}
	t.columns = append(t.columns, c)
	return c
}

// Date adds a calendar date without a time.
func (t *TableBlueprint) Date(name string) *ColumnDef {
	c := &ColumnDef{Name: name, Kind: "date"}
	t.columns = append(t.columns, c)
	return c
}

// JSON adds a column for JSON text: JSONB on PostgreSQL, JSON on MySQL, text elsewhere.
func (t *TableBlueprint) JSON(name string) *ColumnDef {
	c := &ColumnDef{Name: name, Kind: "json"}
	t.columns = append(t.columns, c)
	return c
}

// Enum adds a text column that only takes the given values (a CHECK constraint).
func (t *TableBlueprint) Enum(name string, values ...string) *ColumnDef {
	c := &ColumnDef{Name: name, Kind: "enum", Length: 255, Values: values}
	t.columns = append(t.columns, c)
	return c
}

// ForeignID adds a column that points to the id of a row in table: ForeignID("user_id", "users").
// Use BigInteger with Foreign for a nullable or differently named key.
func (t *TableBlueprint) ForeignID(name, table string) *ForeignKey {
	t.BigInteger(name)
	return t.Foreign(name, table, "id")
}

// Foreign adds a FOREIGN KEY constraint on column, which must be a column of this table.
func (t *TableBlueprint) Foreign(column, table, refColumn string) *ForeignKey {
	f := &ForeignKey{column: column, table: table, refColumn: refColumn}
	t.foreign = append(t.foreign, f)
	return f
}

func (t *TableBlueprint) Timestamps() {
	t.Timestamp("created_at").SetNullable()
	t.Timestamp("updated_at").SetNullable()
}

func (t *TableBlueprint) SoftDeletes() {
	t.Timestamp("deleted_at").SetNullable()
}

func (t *TableBlueprint) Index(cols ...string) {
	t.indexes = append(t.indexes, cols)
}

func (c *ColumnDef) SetNullable() *ColumnDef { c.Nullable = true; return c }
func (c *ColumnDef) SetUnique() *ColumnDef   { c.Unique = true; return c }

// SetFirst lets the numbers of an ID column begin at n in a new table, in the same step as the table is made: no other
// process finds the table with a counter that begins at 1. SQLite has no such setting and ignores it.
func (c *ColumnDef) SetFirst(n int64) *ColumnDef { c.First = n; return c }
func (c *ColumnDef) SetDefault(sqlExpr string) *ColumnDef {
	c.Default = sqlExpr
	c.HasDefault = true
	return c
}

// CreateTable creates a table from a TableBlueprint across SQLite, Postgres, MySQL, and SQL Server.
// It is idempotent (IF NOT EXISTS) and safe to call from several processes at once.
func (c *Connection) CreateTable(ctx context.Context, name string, build func(t *TableBlueprint)) error {
	bp := &TableBlueprint{name: name, dialect: c.Dialect}
	build(bp)
	tbl, err := c.QuoteIdent(name)
	if err != nil {
		return err
	}
	defs := make([]string, 0, len(bp.columns))
	for _, col := range bp.columns {
		qc, err := c.QuoteIdent(col.Name)
		if err != nil {
			return err
		}
		def := qc + " " + columnSQL(col, c.Dialect)
		if col.Kind == "enum" {
			list, err := enumList(col)
			if err != nil {
				return err
			}
			def += " CHECK (" + qc + " IN (" + list + "))"
		}
		defs = append(defs, def)
	}
	for _, f := range bp.foreign {
		def, err := c.foreignSQL(f)
		if err != nil {
			return err
		}
		defs = append(defs, def)
	}
	var sqlStr string
	if c.Dialect == DialectSQLServer {
		sqlStr = fmt.Sprintf("IF OBJECT_ID(N'%s', N'U') IS NULL CREATE TABLE %s (%s)", name, tbl, strings.Join(defs, ", "))
	} else {
		sqlStr = fmt.Sprintf("CREATE TABLE IF NOT EXISTS %s (%s)", tbl, strings.Join(defs, ", "))
		for _, col := range bp.columns {
			if c.Dialect == DialectMySQL && col.Kind == "id" && col.First > 0 { // an option of the table there
				sqlStr += fmt.Sprintf(" AUTO_INCREMENT = %d", col.First)
			}
		}
	}
	if err := c.execDDL(ctx, sqlStr); err != nil {
		return err
	}
	for _, idxCols := range bp.indexes {
		idxName := fmt.Sprintf("idx_%s_%s", name, strings.Join(idxCols, "_"))
		qi, err := c.QuoteIdent(idxName)
		if err != nil {
			return err
		}
		qcols := make([]string, len(idxCols))
		for i, ic := range idxCols {
			qc, err := c.QuoteIdent(ic)
			if err != nil {
				return err
			}
			qcols[i] = qc
		}
		if c.Dialect == DialectMySQL {
			// MySQL 8 has no CREATE INDEX IF NOT EXISTS (MariaDB does): check first, and treat a failed
			// CREATE as success when a concurrent process created the index meanwhile.
			if err := c.createMySQLIndex(ctx, name, idxName,
				fmt.Sprintf("CREATE INDEX %s ON %s (%s)", qi, tbl, strings.Join(qcols, ", "))); err != nil {
				return err
			}
			continue
		}
		var idxSQL string
		if c.Dialect == DialectSQLServer {
			idxSQL = fmt.Sprintf("IF NOT EXISTS (SELECT 1 FROM sys.indexes WHERE name = N'%s' AND object_id = OBJECT_ID(N'%s')) CREATE INDEX %s ON %s (%s)",
				idxName, name, qi, tbl, strings.Join(qcols, ", "))
		} else {
			idxSQL = fmt.Sprintf("CREATE INDEX IF NOT EXISTS %s ON %s (%s)", qi, tbl, strings.Join(qcols, ", "))
		}
		if err := c.execDDL(ctx, idxSQL); err != nil {
			return err
		}
	}
	return nil
}

// enumList quotes an enum's values for its CHECK constraint.
func enumList(col *ColumnDef) (string, error) {
	if len(col.Values) == 0 {
		return "", fmt.Errorf("db: enum column %q needs at least one value", col.Name)
	}
	quoted := make([]string, len(col.Values))
	for i, v := range col.Values {
		if strings.ContainsAny(v, "\\\x00") { // MySQL reads a backslash as an escape
			return "", fmt.Errorf("db: enum column %q: value %q has a backslash or a NUL", col.Name, v)
		}
		quoted[i] = "'" + strings.ReplaceAll(v, "'", "''") + "'"
	}
	return strings.Join(quoted, ", "), nil
}

func (c *Connection) foreignSQL(f *ForeignKey) (string, error) {
	var parts [3]string
	for i, ident := range []string{f.column, f.table, f.refColumn} {
		q, err := c.QuoteIdent(ident)
		if err != nil {
			return "", err
		}
		parts[i] = q
	}
	out := fmt.Sprintf("FOREIGN KEY (%s) REFERENCES %s (%s)", parts[0], parts[1], parts[2])
	switch f.onDelete {
	case "":
	case "RESTRICT":
		if c.Dialect != DialectSQLServer { // its NO ACTION, the default, does the same
			out += " ON DELETE RESTRICT"
		}
	case "CASCADE", "SET NULL", "NO ACTION":
		out += " ON DELETE " + f.onDelete
	default:
		return "", fmt.Errorf("db: foreign key %q: unknown OnDelete action %q", f.column, f.onDelete)
	}
	return out, nil
}

// createMySQLIndex runs stmt unless index idx already exists on table, and accepts its failure when
// the index exists afterwards (created by another process).
func (c *Connection) createMySQLIndex(ctx context.Context, table, idx, stmt string) error {
	exists := func() (bool, error) {
		rows, err := c.QueryRows(ctx, "SELECT COUNT(*) AS n FROM information_schema.statistics WHERE table_schema = DATABASE() AND table_name = ? AND index_name = ?", table, idx)
		if err != nil || len(rows) == 0 {
			return false, err
		}
		n, _ := strconv.Atoi(fmt.Sprint(rows[0]["n"]))
		return n > 0, nil
	}
	if ok, err := exists(); err != nil || ok {
		return err
	}
	_, err := c.Exec(ctx, stmt)
	if err != nil {
		if ok, _ := exists(); ok {
			return nil
		}
	}
	return err
}

// execDDL runs an idempotent "create if missing" statement, retrying it once when it fails. Concurrent
// CREATE TABLE/INDEX IF NOT EXISTS from several processes is not race-free on every engine: on Postgres
// the loser fails with a unique violation on pg_type/pg_class (SQLSTATE 23505), on SQL Server with
// "object already exists". The retry then sees the committed object and is a no-op. When the retry fails
// too, the first error is returned.
func (c *Connection) execDDL(ctx context.Context, stmt string) error {
	_, err := c.Exec(ctx, stmt)
	if err == nil {
		return nil
	}
	if _, retryErr := c.Exec(ctx, stmt); retryErr == nil {
		return nil
	}
	return err
}

// DropTableIfExists drops a table if present.
func (c *Connection) DropTableIfExists(ctx context.Context, name string) error {
	tbl, err := c.QuoteIdent(name)
	if err != nil {
		return err
	}
	_, err = c.Exec(ctx, "DROP TABLE IF EXISTS "+tbl)
	return err
}

// Tables returns all user table names for Lyn Studio's DB explorer.
func (c *Connection) Tables(ctx context.Context) ([]string, error) {
	var sqlStr string
	switch c.Dialect {
	case DialectPostgres:
		// (the first schema of the search_path, where CREATE TABLE puts one)
		sqlStr = `SELECT tablename AS name FROM pg_tables WHERE schemaname = current_schema() ORDER BY tablename`
	case DialectMySQL:
		sqlStr = `SHOW TABLES`
	case DialectSQLServer:
		sqlStr = `SELECT TABLE_NAME FROM INFORMATION_SCHEMA.TABLES WHERE TABLE_TYPE = 'BASE TABLE' ORDER BY TABLE_NAME`
	default:
		sqlStr = `SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name`
	}
	rows, err := c.QueryRows(ctx, sqlStr)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		for _, v := range r {
			out = append(out, fmt.Sprint(v))
			break
		}
	}
	return out, nil
}

// lacksTable reports whether the database has no such table.
func (c *Connection) lacksTable(ctx context.Context, table string) (bool, error) {
	names, err := c.Tables(ctx)
	return err == nil && !slices.Contains(names, table), err
}

// IsMissingTable reports whether err is a database's answer that there is no such table: SQLite's, PostgreSQL's, MySQL's
// or SQL Server's.
func IsMissingTable(err error, table string) bool {
	if err == nil {
		return false
	}
	text := strings.ToLower(err.Error())
	if !strings.Contains(text, strings.ToLower(table)) {
		return false
	}
	for _, words := range []string{"no such table", "42p01", "42s02", "error 1146", "invalid object name"} {
		if strings.Contains(text, words) {
			return true
		}
	}
	// (a driver without the code; "column "x" of relation "y" does not exist" is about the column)
	return strings.Contains(text, `relation "`) && strings.Contains(text, `" does not exist`) && !strings.Contains(text, "of relation")
}

// ReadTable runs read, which reads table, and forgives that there is no such table: ok is false then. It is for reading
// a table that Lyn makes itself when it first writes to it, without making it.
func (c *Connection) ReadTable(ctx context.Context, table string, read func() error) (ok bool, err error) {
	if err = read(); err == nil {
		return true, nil
	}
	missing, lerr := c.lacksTable(ctx, table)
	if lerr == nil && missing {
		return false, nil
	}
	if lerr == nil && IsMissingTable(err, table) && !c.InTransaction(ctx) { // somebody made it in the meantime
		if err = read(); err == nil {
			return true, nil
		}
	}
	return false, err
}

// ColumnInfo describes a column of an existing table.
type ColumnInfo struct {
	Name       string  `json:"name"`
	Type       string  `json:"type"`     // as the database writes it: "INTEGER", "character varying"
	Required   bool    `json:"required"` // NOT NULL without a default
	Nullable   bool    `json:"nullable"`
	Default    *string `json:"default"` // as the database writes it: "0", "CURRENT_TIMESTAMP"; nil without one
	PrimaryKey bool    `json:"primaryKey,omitempty"`
}

// Columns lists the columns of table (its exact name, with any characters) in their order; none when there is no
// such table.
func (c *Connection) Columns(ctx context.Context, table string) ([]ColumnInfo, error) {
	if table == "" || strings.ContainsRune(table, 0) {
		return nil, fmt.Errorf("invalid SQL identifier %q", table)
	}
	var out []ColumnInfo
	if c.Dialect == DialectSQLite {
		rows, err := c.QueryRows(ctx, "PRAGMA table_info("+c.QuoteName(table)+")")
		for _, r := range rows {
			out = append(out, ColumnInfo{
				Name: fmt.Sprint(r["name"]), Type: fmt.Sprint(r["type"]),
				Required: fmt.Sprint(r["notnull"]) == "1" && r["dflt_value"] == nil, PrimaryKey: fmt.Sprint(r["pk"]) != "0",
				Nullable: fmt.Sprint(r["notnull"]) == "0", Default: textOrNil(r["dflt_value"]),
			})
		}
		return out, err
	}
	schema := map[Dialect]string{DialectPostgres: "current_schema()", DialectMySQL: "DATABASE()", DialectSQLServer: "SCHEMA_NAME()"}[c.Dialect]
	kind := "data_type"
	if c.Dialect == DialectMySQL {
		kind = "column_type" // tells tinyint(1), a boolean, from other small numbers
	}
	rows, err := c.QueryRows(ctx, "SELECT column_name AS name, "+kind+" AS kind, is_nullable AS nullable, column_default AS def"+
		" FROM information_schema.columns WHERE table_schema = "+schema+" AND table_name = "+c.placeholder(1)+" ORDER BY ordinal_position", table)
	if err != nil {
		return nil, err
	}
	// The information schema tells the keys of a table to who may change it. PostgreSQL's own catalog and MySQL's
	// indexes tell them to who may only read it too.
	keySQL := "SELECT k.column_name AS name FROM information_schema.table_constraints t" +
		" JOIN information_schema.key_column_usage k ON k.constraint_schema = t.constraint_schema" +
		" AND k.constraint_name = t.constraint_name AND k.table_schema = t.table_schema AND k.table_name = t.table_name" +
		" WHERE t.constraint_type = 'PRIMARY KEY' AND t.table_schema = " + schema + " AND t.table_name = " + c.placeholder(1)
	switch c.Dialect {
	case DialectPostgres:
		keySQL = "SELECT a.attname AS name FROM pg_catalog.pg_constraint k" +
			" JOIN pg_catalog.pg_class t ON t.oid = k.conrelid JOIN pg_catalog.pg_namespace n ON n.oid = t.relnamespace" +
			" JOIN pg_catalog.pg_attribute a ON a.attrelid = t.oid AND a.attnum = ANY (k.conkey)" +
			" WHERE k.contype = 'p' AND n.nspname = " + schema + " AND t.relname = " + c.placeholder(1)
	case DialectMySQL:
		keySQL = "SELECT column_name AS name FROM information_schema.statistics" +
			" WHERE index_name = 'PRIMARY' AND table_schema = " + schema + " AND table_name = " + c.placeholder(1)
	}
	keys, err := c.QueryRows(ctx, keySQL, table)
	if err != nil {
		return nil, err
	}
	inKey := make(map[string]bool, len(keys))
	for _, k := range keys {
		inKey[fmt.Sprint(k["name"])] = true
	}
	for _, r := range rows {
		nullable, name := !strings.EqualFold(fmt.Sprint(r["nullable"]), "NO"), fmt.Sprint(r["name"])
		if c.Dialect == DialectMySQL && nullable && r["def"] == "NULL" {
			r["def"] = nil // MariaDB writes out that there is none (a default text would have quotes)
		}
		out = append(out, ColumnInfo{
			Name: name, Type: fmt.Sprint(r["kind"]), Required: !nullable && r["def"] == nil,
			Nullable: nullable, Default: textOrNil(r["def"]), PrimaryKey: inKey[name],
		})
	}
	return out, nil
}

func textOrNil(v any) *string {
	if v == nil {
		return nil
	}
	s := fmt.Sprint(v)
	return &s
}

func columnSQL(col *ColumnDef, d Dialect) string {
	var parts []string
	switch col.Kind {
	case "id":
		switch d {
		case DialectPostgres:
			if col.First > 0 {
				return fmt.Sprintf("BIGINT GENERATED BY DEFAULT AS IDENTITY (START WITH %d) PRIMARY KEY", col.First)
			}
			return "BIGSERIAL PRIMARY KEY"
		case DialectMySQL:
			return "BIGINT AUTO_INCREMENT PRIMARY KEY"
		case DialectSQLServer:
			return fmt.Sprintf("BIGINT IDENTITY(%d,1) PRIMARY KEY", max(col.First, 1))
		default:
			return "INTEGER PRIMARY KEY AUTOINCREMENT"
		}
	case "string", "enum":
		switch d {
		case DialectSQLite:
			parts = append(parts, "TEXT")
		case DialectSQLServer:
			parts = append(parts, fmt.Sprintf("NVARCHAR(%d)", col.Length))
		default:
			parts = append(parts, fmt.Sprintf("VARCHAR(%d)", col.Length))
		}
	case "text":
		if d == DialectSQLServer {
			parts = append(parts, "NVARCHAR(MAX)")
		} else {
			parts = append(parts, "TEXT")
		}
	case "integer":
		parts = append(parts, "INTEGER")
	case "bigint":
		if d == DialectSQLite {
			parts = append(parts, "INTEGER")
		} else {
			parts = append(parts, "BIGINT")
		}
	case "float":
		switch d {
		case DialectPostgres:
			parts = append(parts, "DOUBLE PRECISION")
		case DialectSQLServer:
			parts = append(parts, "FLOAT")
		default:
			parts = append(parts, "REAL")
		}
	case "boolean":
		switch d {
		case DialectSQLite:
			parts = append(parts, "INTEGER")
		case DialectSQLServer:
			parts = append(parts, "BIT")
		default:
			parts = append(parts, "BOOLEAN")
		}
	case "decimal":
		if d == DialectSQLite {
			parts = append(parts, "NUMERIC")
		} else {
			parts = append(parts, fmt.Sprintf("DECIMAL(%d, %d)", col.Length, col.Scale))
		}
	case "date":
		if d == DialectSQLite {
			parts = append(parts, "TEXT")
		} else {
			parts = append(parts, "DATE")
		}
	case "json":
		switch d {
		case DialectPostgres:
			parts = append(parts, "JSONB")
		case DialectMySQL:
			parts = append(parts, "JSON")
		case DialectSQLServer:
			parts = append(parts, "NVARCHAR(MAX)")
		default:
			parts = append(parts, "TEXT")
		}
	case "timestamp":
		switch d {
		case DialectSQLite:
			parts = append(parts, "TEXT")
		case DialectSQLServer:
			parts = append(parts, "DATETIME2")
		default:
			parts = append(parts, "TIMESTAMP")
		}
	default:
		if d == DialectSQLServer {
			parts = append(parts, "NVARCHAR(MAX)")
		} else {
			parts = append(parts, "TEXT")
		}
	}
	if !col.Nullable {
		parts = append(parts, "NOT NULL")
	}
	if col.Unique {
		parts = append(parts, "UNIQUE")
	}
	if col.HasDefault {
		parts = append(parts, "DEFAULT "+col.Default)
	}
	return strings.Join(parts, " ")
}
