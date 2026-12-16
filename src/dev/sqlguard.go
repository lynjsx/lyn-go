package dev

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/lyn-framework/lyn-go/src/db"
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

func lexSQL(q string) ([]sqlTok, error) {
	var toks []sqlTok
	i, n := 0, len(q)
	for i < n {
		c := q[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v':
			i++
		case c == '-' && i+1 < n && q[i+1] == '-':
			for i < n && q[i] != '\n' {
				i++
			}
		case c == '/' && i+1 < n && q[i+1] == '*':
			if i+2 < n && (q[i+2] == '!' || q[i+2] == '+') {
				return nil, errors.New("executable/hint comments (/*! */, /*+ */) are not allowed")
			}
			end := strings.Index(q[i+2:], "*/")
			if end < 0 {
				return nil, errors.New("unterminated comment")
			}
			i += 2 + end + 2
		case c == '\'' || c == '"' || c == '`' || c == '[':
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
				if closer != ']' && j < n && q[j] == closer { // doubled quote escape
					j++
					continue
				}
				break
			}
			lit := q[i:j]
			kind := tokIdent
			if c == '\'' {
				kind = tokString
				if strings.ContainsRune(lit, '\\') {
					// Backslash escapes differ per dialect (MySQL, Postgres E''), which could make
					// this lexer and the database disagree on where the literal ends.
					return nil, errors.New("backslashes inside string literals are not allowed")
				}
			}
			toks = append(toks, sqlTok{kind: kind, text: lit, pos: i})
			i = j
		case isWordStart(c):
			j := i + 1
			for j < n && isWordPart(q[j]) {
				j++
			}
			toks = append(toks, sqlTok{kind: tokWord, text: q[i:j], pos: i})
			i = j
		default:
			toks = append(toks, sqlTok{kind: tokPunct, text: string(c), pos: i})
			i++
		}
	}
	return toks, nil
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
// trailing semicolon).
func checkReadOnlySQL(q string) (string, error) {
	toks, err := lexSQL(q)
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
	for _, t := range toks[1:] {
		if t.kind == tokWord && deniedSQLWords[strings.ToUpper(t.text)] {
			return "", fmt.Errorf("keyword %s is not allowed in the read-only SQL runner", strings.ToUpper(t.text))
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
// transaction (still rolled back); on SQLite `PRAGMA query_only` is enabled for its duration.
func runReadOnlyQuery(ctx context.Context, conn *db.Connection, q string) ([]map[string]any, error) {
	tx, err := conn.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		if tx, err = conn.DB.BeginTx(ctx, nil); err != nil {
			return nil, err
		}
	}
	defer func() { _ = tx.Rollback() }()
	if conn.Dialect == db.DialectSQLite {
		if _, err := tx.ExecContext(ctx, "PRAGMA query_only = ON"); err != nil {
			return nil, err
		}
		defer func() { _, _ = tx.ExecContext(context.Background(), "PRAGMA query_only = OFF") }()
	}
	rows, err := tx.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	out := []map[string]any{}
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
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
	return out, rows.Err()
}
