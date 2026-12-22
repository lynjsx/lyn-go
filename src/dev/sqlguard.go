package dev

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/lynjsx/lyn-go/src/db"
)

// Studio's SQL runner is defence in depth: a lexical allow-list (single statement, read-only
// leading keyword, no write/DDL/side-effect keywords, read-only PRAGMAs only) AND execution
// inside a read-only transaction that is always rolled back (plus `PRAGMA query_only` on SQLite).

type sqlTokKind int

const (
	tokWord sqlTokKind = iota
	tokString
	tokIdent // quoted identifier
	tokPunct
)

type sqlTok struct {
	kind sqlTokKind
	text string
	pos  int
}

// lexSQL splits q the way the server for dialect d does. Comments and quotes differ per database, and
// a write is hidden wherever this lexer and the server disagree about where one ends, so spellings
// that are ambiguous are refused instead of guessed.
func lexSQL(d db.Dialect, q string) ([]sqlTok, error) {
	if strings.IndexByte(q, 0) >= 0 {
		return nil, errors.New("NUL bytes are not allowed")
	}
	brackets := d != db.DialectPostgres && d != db.DialectMySQL // [name] is a quoted identifier
	var toks []sqlTok
	i, n := 0, len(q)
	for i < n {
		c := q[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v':
			i++
		case c == '-' && i+1 < n && q[i+1] == '-':
			if d == db.DialectMySQL && i+2 < n && !strings.ContainsRune(" \t\r\n", rune(q[i+2])) {
				return nil, errors.New("a -- comment needs a space after the dashes (MySQL reads --1 as arithmetic)")
			}
			for i < n && q[i] != '\n' {
				// PostgreSQL also ends the comment at a lone carriage return.
				if q[i] == '\r' && i+1 < n && q[i+1] != '\n' {
					return nil, errors.New("a carriage return inside a comment is not allowed")
				}
				i++
			}
		case c == '#' && d == db.DialectMySQL:
			return nil, errors.New("# comments are not allowed; use -- instead")
		case c == '$' && d == db.DialectPostgres && startsDollarQuote(q[i:]):
			return nil, errors.New("dollar-quoted strings are not allowed")
		case c == '`' && (d == db.DialectPostgres || d == db.DialectSQLServer):
			return nil, errors.New("backticks do not quote names in this database")
		case c == '/' && i+1 < n && q[i+1] == '*':
			if i+2 < n && (q[i+2] == '!' || q[i+2] == '+') || strings.HasPrefix(q[i+2:], "M!") {
				return nil, errors.New("executable/hint comments (/*! */, /*M! */, /*+ */) are not allowed")
			}
			end := strings.Index(q[i+2:], "*/")
			if end < 0 {
				return nil, errors.New("unterminated comment")
			}
			if strings.Contains(q[i+2:i+2+end+1], "/*") { // PostgreSQL and SQL Server nest comments, others do not
				return nil, errors.New("nested comments are not allowed")
			}
			i += 2 + end + 2
		case c == '\'' || c == '"' || c == '`' || (c == '[' && brackets):
			closer := c
			if c == '[' {
				closer = ']'
			}
			j := i + 1
			for {
				k := strings.IndexByte(q[j:], closer)
				if k < 0 {
					return nil, errors.New("unterminated quoted literal")
				}
				j += k + 1
				if (closer != ']' || d == db.DialectSQLServer) && j < n && q[j] == closer { // doubled quote escape
					j++
					continue
				}
				break
			}
			lit := q[i:j]
			kind := tokIdent
			if c == '\'' {
				kind = tokString
			}
			if (c == '\'' || c == '"') && strings.ContainsRune(lit, '\\') {
				// Backslash escapes differ per dialect (MySQL, also in "...", and Postgres E''), which
				// could make this lexer and the database disagree on where the literal ends.
				return nil, errors.New("backslashes inside string literals are not allowed")
			}
			toks = append(toks, sqlTok{kind: kind, text: lit, pos: i})
			i = j
		case isWordStart(c):
			j := i + 1
			for j < n && isWordPart(q[j]) {
				j++
			}
			word := q[i:j]
			if strings.ContainsFunc(word, func(r rune) bool { return r >= utf8.RuneSelf && unicode.IsSpace(r) }) {
				return nil, errors.New("non-ASCII spaces are not allowed outside quotes")
			}
			if d == db.DialectPostgres && c >= '0' && c <= '9' && strings.Contains(word, "$") {
				return nil, errors.New("dollar-quoted strings are not allowed")
			}
			toks = append(toks, sqlTok{kind: tokWord, text: word, pos: i})
			i = j
		default:
			toks = append(toks, sqlTok{kind: tokPunct, text: string(c), pos: i})
			i++
		}
	}
	return toks, nil
}

// startsDollarQuote reports whether s, which begins with "$", opens a PostgreSQL $$ or $tag$ string.
// $1 is a placeholder.
func startsDollarQuote(s string) bool {
	for i := 1; i < len(s); i++ {
		if s[i] == '$' {
			return true
		}
		if !isWordStart(s[i]) || (i == 1 && s[i] >= '0' && s[i] <= '9') {
			return false
		}
	}
	return false
}

func isWordStart(c byte) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c >= 0x80
}

func isWordPart(c byte) bool { return isWordStart(c) || c == '$' }

// deniedSQLWords are statement keywords and side-effecting functions refused anywhere in a
// Studio query (outside string literals and quoted identifiers).
var deniedSQLWords = map[string]bool{
	"INSERT": true, "UPDATE": true, "DELETE": true, "MERGE": true, "UPSERT": true,
	"CREATE": true, "DROP": true, "ALTER": true, "TRUNCATE": true, "RENAME": true,
	"ATTACH": true, "DETACH": true, "VACUUM": true, "REINDEX": true, "ANALYZE": true,
	"GRANT": true, "REVOKE": true, "INTO": true, "COPY": true, "CALL": true, "EXEC": true,
	"EXECUTE": true, "DO": true, "LOCK": true, "UNLOCK": true, "SET": true, "RESET": true,
	"LOAD": true, "HANDLER": true, "PREPARE": true, "DEALLOCATE": true, "LISTEN": true,
	"NOTIFY": true, "CHECKPOINT": true, "CLUSTER": true, "BEGIN": true, "COMMIT": true,
	"ROLLBACK": true, "SAVEPOINT": true, "RELEASE": true, "OUTFILE": true, "DUMPFILE": true,
	"LOAD_EXTENSION": true, "LOAD_FILE": true, "WRITEFILE": true, "READFILE": true, "EDIT": true,
	"FTS3_TOKENIZER": true, "LO_IMPORT": true, "LO_EXPORT": true, "LO_UNLINK": true,
	"LO_FROM_BYTEA": true, "PG_READ_FILE": true, "PG_READ_BINARY_FILE": true, "PG_LS_DIR": true,
	"PG_TERMINATE_BACKEND": true, "PG_CANCEL_BACKEND": true, "PG_RELOAD_CONF": true,
	"PG_ROTATE_LOGFILE": true, "SET_CONFIG": true, "DBLINK": true, "DBLINK_EXEC": true,
	"NEXTVAL": true, "SETVAL": true, "XP_CMDSHELL": true, "OPENROWSET": true,
	"OPENQUERY": true, "OPENDATASOURCE": true, "SLEEP": true, "PG_SLEEP": true, "BENCHMARK": true,
	"UESCAPE": true, // U&"..." UESCAPE '!' spells any name
}

// deniedSQLServerWords start another statement in SQL Server, which needs no ";" between statements.
var deniedSQLServerWords = map[string]bool{
	"SHUTDOWN": true, "KILL": true, "DBCC": true, "BACKUP": true, "RESTORE": true, "DENY": true,
	"RECONFIGURE": true, "WAITFOR": true, "WRITETEXT": true, "UPDATETEXT": true, "BULK": true,
}

// deniedSQLFuncs and deniedSQLFuncPrefixes are refused when called, quoted or not: they read server
// files, take locks that outlive the query, act outside the transaction or run SQL given as text.
var (
	deniedSQLFuncs = map[string]bool{
		"LOWRITE": true, "LOREAD": true, "QUERY_TO_XML": true, "QUERY_TO_XMLSCHEMA": true,
		"QUERY_TO_XML_AND_XMLSCHEMA": true, "PG_STAT_FILE": true, "PG_SWITCH_WAL": true, "PG_PROMOTE": true,
		"PG_NOTIFY": true, "PG_START_BACKUP": true, "PG_STOP_BACKUP": true, "PG_EXPORT_SNAPSHOT": true,
		"GET_LOCK": true, "RELEASE_LOCK": true, "RELEASE_ALL_LOCKS": true, "MASTER_POS_WAIT": true,
		"MASTER_GTID_WAIT": true, "SYS_EXEC": true, "SYS_EVAL": true, "LASTVAL": true,
	}
	deniedSQLFuncPrefixes = []string{
		"LO_", "DBLINK", "PG_READ_", "PG_LS_", "PG_FILE_", "PG_SLEEP", "PG_ADVISORY_", "PG_TRY_ADVISORY_",
		"PG_LOGICAL_", "PG_REPLICATION_", "PG_CREATE_", "PG_DROP_", "PG_COPY_", "PG_BACKUP_", "PG_STAT_RESET",
		"PG_WAL_REPLAY_", "PG_LOG_",
	}
)

func deniedSQLCall(name string) bool {
	if deniedSQLWords[name] || deniedSQLFuncs[name] {
		return true
	}
	for _, p := range deniedSQLFuncPrefixes {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

// deniedSQLWord returns the refused keyword that word is, or ends with when it starts with a digit:
// servers read 1.0INTO as 1.0 INTO.
func deniedSQLWord(d db.Dialect, word string) string {
	up := strings.ToUpper(word)
	denied := func(w string) bool { return deniedSQLWords[w] || d == db.DialectSQLServer && deniedSQLServerWords[w] }
	if denied(up) {
		return up
	}
	if up[0] >= '0' && up[0] <= '9' {
		for i := 1; i < len(up); i++ {
			if denied(up[i:]) {
				return up[i:]
			}
		}
	}
	return ""
}

// readOnlyPragmas may be queried without arguments; argPragmas additionally accept one
// parenthesised argument (a table/index name). Setter forms (`= value`) are always refused.
var (
	readOnlyPragmas = map[string]bool{
		"database_list": true, "collation_list": true, "compile_options": true,
		"function_list": true, "module_list": true, "pragma_list": true, "table_list": true,
		"user_version": true, "schema_version": true, "application_id": true,
		"page_count": true, "page_size": true, "freelist_count": true, "encoding": true,
		"journal_mode": true, "foreign_keys": true, "data_version": true, "auto_vacuum": true,
		"cache_size": true, "synchronous": true, "busy_timeout": true, "query_only": true,
		"integrity_check": true, "quick_check": true, "foreign_key_check": true,
		"table_info": true, "table_xinfo": true, "index_list": true, "index_info": true,
		"index_xinfo": true, "foreign_key_list": true,
	}
	argPragmas = map[string]bool{
		"table_info": true, "table_xinfo": true, "index_list": true, "index_info": true,
		"index_xinfo": true, "foreign_key_list": true, "foreign_key_check": true,
		"integrity_check": true, "quick_check": true, "table_list": true,
	}
)

// checkReadOnlySQL validates q and returns the single statement to execute (without a
// trailing semicolon). d is the database that will run it.
func checkReadOnlySQL(d db.Dialect, q string) (string, error) {
	toks, err := lexSQL(d, q)
	if err != nil {
		return "", err
	}
	end := len(q)
	for i, t := range toks {
		if t.kind == tokPunct && t.text == ";" {
			for _, rest := range toks[i+1:] {
				if !(rest.kind == tokPunct && rest.text == ";") {
					return "", errors.New("only a single SQL statement is allowed")
				}
			}
			end = t.pos
			toks = toks[:i]
			break
		}
	}
	if len(toks) == 0 {
		return "", errors.New("empty SQL statement")
	}
	if toks[0].kind != tokWord {
		return "", errors.New("statement must start with SELECT, WITH, VALUES or PRAGMA")
	}
	first := strings.ToUpper(toks[0].text)
	switch first {
	case "SELECT", "WITH", "VALUES":
	case "PRAGMA":
		if err := checkPragma(toks[1:]); err != nil {
			return "", err
		}
	default:
		return "", fmt.Errorf("%s statements are not allowed; only read-only SELECT / WITH / VALUES / PRAGMA", first)
	}
	for i, t := range toks {
		if t.kind == tokWord && i > 0 {
			if w := deniedSQLWord(d, t.text); w != "" {
				return "", fmt.Errorf("keyword %s is not allowed in the read-only SQL runner", w)
			}
		}
		if (t.kind == tokWord || t.kind == tokIdent) && i+1 < len(toks) && toks[i+1].text == "(" {
			name := t.text
			if t.kind == tokIdent {
				name = name[1 : len(name)-1]
			}
			if name = strings.ToUpper(strings.TrimSpace(name)); deniedSQLCall(name) {
				return "", fmt.Errorf("function %s is not allowed in the read-only SQL runner", name)
			}
		}
	}
	return strings.TrimSpace(q[:end]), nil
}

func checkPragma(toks []sqlTok) error {
	// PRAGMA [schema .] name [ ( arg ) ]
	if len(toks) >= 2 && toks[1].kind == tokPunct && toks[1].text == "." {
		toks = toks[2:]
	}
	if len(toks) == 0 || toks[0].kind != tokWord {
		return errors.New("PRAGMA name required")
	}
	name := strings.ToLower(toks[0].text)
	if !readOnlyPragmas[name] {
		return fmt.Errorf("PRAGMA %s is not in the read-only allow-list", name)
	}
	rest := toks[1:]
	switch {
	case len(rest) == 0:
		return nil
	case len(rest) == 3 && argPragmas[name] && rest[0].text == "(" && rest[2].text == ")" && rest[1].kind != tokPunct:
		return nil
	default:
		return fmt.Errorf("PRAGMA %s may not set values", name)
	}
}

// runReadOnlyQuery executes a pre-validated statement inside a read-only transaction that is
// always rolled back. Drivers without read-only transaction support fall back to a plain
// transaction (still rolled back); on SQLite `PRAGMA query_only` is enabled for its duration. It returns the first
// maxSQLRows rows and how many there were.
func runReadOnlyQuery(ctx context.Context, conn *db.Connection, q string) (out []map[string]any, count int, err error) {
	// One connection for all of it: when the browser goes away during a slow query, the transaction ends by
	// itself, and the app would get the connection back with query_only still on.
	c, err := conn.DB.Conn(ctx)
	if err != nil {
		return nil, 0, err
	}
	defer c.Close()
	if conn.Dialect == db.DialectSQLite {
		defer func() {
			off, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			if _, err := c.ExecContext(off, "PRAGMA query_only = OFF"); err != nil {
				_ = c.Raw(func(any) error { return driver.ErrBadConn }) // don't give it back to the app
			}
		}()
		if _, err := c.ExecContext(ctx, "PRAGMA query_only = ON"); err != nil {
			return nil, 0, err
		}
	}
	tx, err := c.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		if tx, err = c.BeginTx(ctx, nil); err != nil {
			return nil, 0, err
		}
	}
	defer func() { _ = tx.Rollback() }()
	rows, err := tx.QueryContext(ctx, q)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, 0, err
	}
	for rows.Next() {
		if count++; count > maxSQLRows {
			continue // only counted
		}
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, 0, err
		}
		row := make(map[string]any, len(cols))
		for i, col := range cols {
			if b, ok := vals[i].([]byte); ok {
				row[col] = string(b)
			} else {
				row[col] = vals[i]
			}
		}
		out = append(out, row)
	}
	return out, count, rows.Err()
}
