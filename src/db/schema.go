package db

import (
	"context"
	"fmt"
	"strconv"
	"strings"
)

// ColumnDef describes a table column in a Schema migration.
type ColumnDef struct {
	Name       string
	Kind       string // id, string, text, integer, bigint, float, boolean, timestamp
	Length     int
	Nullable   bool
	Unique     bool
	PrimaryKey bool
	Default    string
	HasDefault bool
}

// TableBlueprint collects columns and indexes for CREATE TABLE.
type TableBlueprint struct {
	name    string
	dialect Dialect
	columns []*ColumnDef
	indexes [][]string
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
		defs = append(defs, qc+" "+columnSQL(col, c.Dialect))
	}
	var sqlStr string
	if c.Dialect == DialectSQLServer {
		sqlStr = fmt.Sprintf("IF OBJECT_ID(N'%s', N'U') IS NULL CREATE TABLE %s (%s)", name, tbl, strings.Join(defs, ", "))
	} else {
		sqlStr = fmt.Sprintf("CREATE TABLE IF NOT EXISTS %s (%s)", tbl, strings.Join(defs, ", "))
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
		sqlStr = `SELECT tablename AS name FROM pg_tables WHERE schemaname = 'public' ORDER BY tablename`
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

func columnSQL(col *ColumnDef, d Dialect) string {
	var parts []string
	switch col.Kind {
	case "id":
		switch d {
		case DialectPostgres:
			return "BIGSERIAL PRIMARY KEY"
		case DialectMySQL:
			return "BIGINT AUTO_INCREMENT PRIMARY KEY"
		case DialectSQLServer:
			return "BIGINT IDENTITY(1,1) PRIMARY KEY"
		default:
			return "INTEGER PRIMARY KEY AUTOINCREMENT"
		}
	case "string":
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
