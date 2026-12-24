package dev

import (
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Which column each placeholder belongs to ("?" where the statement doesn't tell). The cases are lyn-php's.
func TestColumnsOfPlaceholders(t *testing.T) {
	for _, c := range [][2]string{
		// A row's values are counted, not its placeholders
		{`INSERT INTO t (a, secret, b) VALUES (1, ?, ?)`, `secret b`},
		{`INSERT INTO t (a, secret, b) VALUES ('x, (?', ?, NULL), (?, 'it''s', ?)`, `secret a b`},
		{`INSERT INTO t (a, secret, b) VALUES (COALESCE(?, 1, 2), LOWER(?), ?)`, `a secret b`},
		{`INSERT INTO t (a, b, secret) VALUES (?, -1.5e3, ?),(?,?,?)`, `a secret a b secret`},
		{"INSERT INTO t (a, secret) VALUES (/* , ? */ 1, -- , ?\n ?)", `secret`},
		{`INSERT INTO t (a, tags, secret) VALUES (1, ARRAY[?, ?], ?)`, `tags tags secret`},
		{`INSERT INTO t (a, secret) VALUES (CASE WHEN ? THEN 1 ELSE 2 END, ?)`, `a secret`},
		{`INSERT INTO t (a, owner) VALUES (?, (SELECT id FROM u WHERE token = ?))`, `a owner+token`},
		// Names in quotes, with a schema, with signs in them
		{`INSERT INTO "my db"."my (t)" ("a, b", "secret"" (x)") VALUES (1, ?)`, `secret" (x)`},
		{"INSERT INTO `s`.`t` (`a`, `VALUES`, `secret`) VALUES (1, 2, ?)", `secret`},
		{`INSERT INTO [dbo].[my t] ([a], [secret (x)]) OUTPUT inserted.id VALUES (1, ?)`, `secret (x)`},
		{"insert\n into\tt(a,secret)values(1,?)", `secret`},
		{`INSERT INTO t ("ключ", пароль) VALUES (1, ?)`, `пароль`},
		// Every way to begin and to go on
		{`INSERT OR REPLACE INTO t (a, secret) VALUES (1, ?)`, `secret`},
		{`INSERT IGNORE INTO t (a, secret) VALUE (1, ?)`, `secret`},
		{`REPLACE INTO t (a, secret) VALUES (1, ?)`, `secret`},
		{`INSERT INTO t AS x (a, secret) OVERRIDING SYSTEM VALUE VALUES (1, ?)`, `secret`},
		{`INSERT INTO t (a, secret) VALUES (1, ?) ON CONFLICT (a) DO UPDATE SET b = ?, secret = excluded.secret, c = ? RETURNING id`, `secret b c`},
		{`INSERT INTO t (a, secret) VALUES (1, ?) ON DUPLICATE KEY UPDATE a = VALUES(a), secret = ?, b = ?`, `secret secret b`},
		{`INSERT INTO t SET a = ?, secret = ?`, `a secret`},
		{`INSERT INTO t (a, secret, b) SELECT 1, ?, ? FROM u WHERE id = ? UNION ALL SELECT ?, ?, 3`, `secret b id a secret`},
		{`INSERT INTO t (a, secret) (SELECT 1, ? FROM u WHERE id = ?)`, `secret id`},
		{`WITH u AS (SELECT id FROM v WHERE n = ?) INSERT INTO t (a, secret) SELECT id, ? FROM u`, `n secret`},
		{`INSERT INTO t (a, secret) WITH u AS (SELECT 1 WHERE n = ?) SELECT 1, ? FROM u`, `n secret`},
		{`INSERT INTO a (x, y) VALUES (?, ?); UPDATE b SET z = ?`, `x y z`},
		{`INSERT INTO t DEFAULT VALUES`, ``},
		// The columns aren't told
		{`INSERT INTO t VALUES (1, ?, ?)`, `? ?`},
		{`INSERT INTO t SELECT ?, ? FROM u WHERE id = ?`, `? ? id`},
		{`INSERT INTO t (a) VALUES (?, ?)`, `a ?`},
		{`INSERT INTO t`, ``},
		{`INSERT`, ``},
		// Values that aren't an INSERT's
		{`MERGE INTO t USING (SELECT ? AS [a], ? AS [secret]) AS [s] ON (t.a = s.a) WHEN NOT MATCHED THEN INSERT ([a], [secret]) VALUES ([s].[a], ?);`, `a secret secret`},
		{`MERGE INTO t USING (VALUES (1, ?, ?), (?, ?, ?)) AS s (a, secret, b) ON t.a = s.a`, `secret b a secret b`},
		{`SELECT * FROM (VALUES (?, ?)) v`, `? ?`},
		{`SELECT * FROM (VALUES ROW(?, 1), ROW(2, ?)) AS v (a, secret)`, `a+? secret+?`},
		// Comparisons
		{`SELECT * FROM t WHERE a = 1 AND "t"."secret" = ? OR b <> ? LIMIT ? OFFSET ?`, `secret b  `},
		{`SELECT * FROM t WHERE secret IN (?, ?) AND b NOT IN (?) AND c NOT LIKE ? AND ? < d`, `secret secret b c d`},
		{`SELECT * FROM t WHERE secret BETWEEN ? AND ? AND ? = b`, `secret secret b`},
		{`UPDATE t SET a = a + ?, secret = COALESCE(?, secret), b = CASE WHEN c = ? THEN ? ELSE b END WHERE LOWER(d) = ?`, `a secret b+c b d`},
		{`UPDATE t SET a = REPLACE(a, ?, ?), b = INSERT(b, 1, 2, ?), secret = ?`, `a a b secret`},
		{`SELECT * FROM t WHERE LOWER(?) = secret`, `secret`},
		{`UPDATE t SET secret = LOWER(TRIM(?)), b = NOW() + ?`, `secret b`},
		{`INSERT INTO t (a, b) VALUES (1, 2) ON DUPLICATE KEY UPDATE secret = VALUES(b) + ?, c = ?`, `secret+b c`},
		// A column that is called as what closes a CASE, and brackets of another kind
		{`UPDATE t SET secret = COALESCE(end, ?), b = CASE a WHEN 1 THEN 2 ELSE ? END`, `secret b`},
		{`INSERT INTO t (a, secret) VALUES (? END], ?)`, `a secret`},
		{`SELECT * FROM t WHERE CAST(? AS TEXT) = secret`, `secret+TEXT`},
		{`SELECT ?, secret FROM t WHERE x->>'a' = ? AND data ?? 'k' AND e = ?`, ` x e`},
		// All columns of the expression, on both sides; tables made on the spot; the keys of JSON; other names; queries of all columns
		{`SELECT * FROM t WHERE (secret, a) = (?, ?) AND b = ?`, `secret+a secret+a b`},
		{`SELECT * FROM t WHERE (a, secret) IN ((?, ?), (?, ?))`, `a+secret a+secret a+secret a+secret`},
		{`UPDATE t SET (secret, a) = ROW(?, ?), b = ?`, `secret+a secret+a b`},
		{`SELECT * FROM t WHERE COALESCE(secret, '') = ? AND ? = COALESCE(b, secret, 'x')`, `secret b+secret`},
		{`SELECT * FROM t WHERE ? = LOWER(t.secret) OR ? = b`, `secret b`},
		{`SELECT * FROM t WHERE secret || a = ? AND ? IN (b, secret)`, `secret+a b+secret`},
		{`SELECT * FROM t WHERE (a = ? OR secret = ?) AND NOT (secret = 1 AND a = 2) AND b = ?`, `a secret b`},
		{`SELECT * FROM t WHERE secret IS NOT DISTINCT FROM ? AND SUBSTRING(secret FROM ? FOR 2) = b`, `secret b+secret`},
		{`SELECT * FROM t WHERE ? = (SELECT secret FROM u WHERE id = ? LIMIT 1) AND a = ?::text`, `secret id a`},
		{`SELECT ARRAY[?], b FROM t WHERE secret && ARRAY[?] AND ARRAY[?, 1] = a AND secret = ANY(ARRAY[?])`, ` secret a secret`},
		{`UPDATE t SET a = ARRAY[?], secret = ARRAY[b, ?]`, `a secret+b`},
		{`SELECT * FROM t WHERE CASE secret WHEN ? THEN 1 WHEN ? THEN ? ELSE ? END = b`, `b+secret b+secret b b`},
		{`SELECT * FROM t WHERE CASE ? WHEN 1 THEN 2 WHEN secret THEN a END = b`, `b+secret`},
		{`SELECT CASE WHEN secret = ? AND c = ? THEN b WHEN c = ? THEN ? END, CASE a WHEN 1 THEN 2 WHEN ? END FROM t`, `secret c c  a`},
		{`INSERT INTO t (a, secret) SELECT ?, ? UNION SELECT ?, ? INTERSECT SELECT ?, ?`, `a secret a secret a secret`},
		{`INSERT INTO t (a, secret) (SELECT ?, ?) UNION ALL ((SELECT ?, ?)) ORDER BY 1 LIMIT ?`, `a secret a secret `},
		{`INSERT INTO t (a, secret) SELECT u.*, ? FROM u`, `?`},
		{`INSERT INTO t (a, secret) SELECT 1, 2 * ? FROM u ON CONFLICT (a) DO UPDATE SET b = ?`, `secret b`},
		{`INSERT INTO t (a, secret) (VALUES (?, ?))`, `a secret`},
		{`INSERT INTO t (a, secret) WITH u AS (SELECT ? AS x, ? AS y WHERE n = ?), v AS (SELECT 1) SELECT x, ? FROM u`, `?+x ?+y n secret`},
		{`INSERT INTO t (a, secret) WITH u (x, secret) AS (VALUES (?, 1)) VALUES (?, ?)`, `x+secret+? a secret`},
		{`UPDATE t SET secret = v.x FROM (SELECT ? AS x FROM w WHERE n = ?) v WHERE t.id = ?`, `?+x n id`},
		{`SELECT COUNT(*) FROM (SELECT * FROM t WHERE a = ? AND secret = ?) AS s JOIN unnest(?) AS token ON b = ?`, `a secret token+? b`},
		{`WITH secrets AS (INSERT INTO t (a, secret) VALUES (?, ?) RETURNING id), d AS (UPDATE t SET a = ?, secret = ? WHERE b = ?) SELECT 1`, `a secret a secret b`},
		{`MERGE INTO t USING (SELECT 1 AS b, ?) AS s ON (t.a = s.a) WHEN MATCHED THEN UPDATE SET c = ?`, `? c`},
		{`SELECT * FROM t WHERE data->>'secret' = ? AND data->>'a' = ? AND b = 'secret'`, `data+'secret' data`},
		{`UPDATE t SET data = json_set(data, '$.secret', ?), b = ? WHERE kind = 'secret' AND c = ?`, `data+'$.secret' b c`},
		{`SELECT set_secret(?, ?), LOWER(?)`, `set_secret set_secret `},
		{`WITH u AS (SELECT LOWER(secret) AS s, b AS c FROM t AS b) SELECT * FROM u WHERE s = ? AND C = ?`, `s+secret C+b`},
		{`SELECT x AS y, CAST(b AS y) FROM (SELECT secret AS X FROM t) AS u WHERE y = ? AND b = ?`, `y+x+secret b`},
		{`SELECT 1 FROM t WHERE (SELECT * FROM u) = ? AND a = ?`, `? a`},
		{`SELECT 1 FROM t WHERE ? IN (SELECT u.* FROM u) AND ? = (SELECT COUNT(*) FROM u)`, `? `},
		{`SELECT 1 FROM t WHERE ? IN (SELECT a, * FROM u) OR ? IN (SELECT DISTINCT * FROM u) OR ? IN (TABLE u) OR 2 * ? = b`, `a+? ? ?+TABLE+u b`},
		{`INSERT INTO t (a, secret, b, c) VALUES (?3, ?1, ?, ?1)`, `secret+c ? a b`},
		{`SELECT 1 WHERE a = ?3`, `? ? a`},
		{`UPDATE t SET secret = u.s FROM unnest(?, ?) AS u (id, s) WHERE t.id = u.id AND b = ?`, `id+s+? id+s+? b`},
		{`SELECT * FROM login(?, LOWER(?)) WHERE a = ?`, `? ? a`},
		// Texts and comments with question marks in them
		{"SELECT '?', \"a?\", `b?` FROM t WHERE a = $$ ? $$ AND b = $x$ ? $$ $x$ AND c = ? /* ? */ -- ?", `c`},
		// Named ones
		{`INSERT INTO t (a, secret) VALUES (1, :v) ON CONFLICT DO UPDATE SET n = :n::int`, `:v=secret :n=n`},
		// Numbered ones
		{`INSERT INTO t (a, secret, b) VALUES ($2, $1, $2) RETURNING id`, `secret a+b`},
		{`INSERT INTO t (a, secret) VALUES (@p1, @P2)`, `a secret`},
		{`UPDATE t SET secret = ?2 WHERE id = ?1 AND b = $tag$ ? $1 $tag$`, `id secret`},
		{`SELECT @secret := ?, @@version, :n`, `:secret=secret :n= secret`},
		// (a ? beside $1 is an operator of PostgreSQL)
		{`SELECT * FROM t WHERE secret = $1 AND data ? 'k' AND data ?| $2`, `secret data`},
		{`SELECT a ! b, $x`, ``},
		{`SELECT 1 /* ? `, ``},
		{"SELECT `a` -- ?", ``},
	} {
		found, ok := readPlaceholders(c[0], false)
		var got []string
		for _, p := range found {
			text := strings.Join(p.columns, "+")
			if p.name != "" {
				text = ":" + p.name + "=" + text
			}
			got = append(got, text)
		}
		if !ok || strings.Join(got, " ") != c[1] {
			t.Errorf("%s\n got %q\nwant %q", c[0], strings.Join(got, " "), c[1])
		}
	}

	columns := func(sql string, count int) string {
		positional, _ := placeholderColumns(sql, count)
		var out []string
		for _, c := range positional {
			out = append(out, strings.Join(c, "+"))
		}
		return strings.Join(out, " ")
	}
	for _, c := range []struct {
		sql   string
		count int
		want  string
	}{
		// In MySQL \' doesn't end a text, elsewhere it does: the number of values tells which it is
		{`INSERT INTO t (a, b) VALUES ('x\', ?)`, 1, "b"},
		{`INSERT INTO t (a, b, secret) VALUES ('x\'?', 2, ?)`, 1, "secret"},
		// Another number of values than placeholders: nothing is said
		{`SELECT 1 WHERE a = ?`, 3, "? ? ?"},
		{`SELECT 1 WHERE a = $3`, 2, "? ?"},
		{`SELECT 1`, 0, ""},
		// The values of $1 and $2, whatever their order, and one that is used twice
		{`UPDATE t SET secret = $2, b = $1 WHERE a = $1`, 2, "b+a secret"},
		{`UPDATE t SET secret = ?2, b = ?1`, 2, "b secret"},
		{"UPDATE t SET a = '" + strings.Repeat("it''s ", 30_000) + "', secret = ?", 1, "secret"},
		{"UPDATE t SET a = '" + strings.Repeat("x", 200_000) + "', secret = ?", 1, "?"},
		{"INSERT INTO t (a, b, secret) VALUES ('x\\'?', 2, ?)", 1, "secret"},
		// Both can be: a value has the columns of either
		{`INSERT INTO t (a, secret, b) VALUES ('x\',\'', ?, 1) ON CONFLICT DO UPDATE SET c = ?`, 2, "b+secret c+c"},
		// Words and brackets where they can't be: the statement is wrong, or was misread
		{`SELECT CASE a ? THEN 1 SELECT ? ; ELSE 3 END`, 2, "? ?"},
		{`CASE 0 ? ELSE UPDATE THEN USING (THEN`, 1, "?"},
		{`SELECT CASE a WHEN 1 THEN ? SELECT ? END`, 2, "? ?"},
		{`SELECT CASE a WHEN ? THEN 1 FROM t`, 1, "?"},
		{`CASE [ ? ] THEN INSERT INSERT t (a) THEN`, 1, "?"},
		{`SELECT 1 WHERE a = ?) OR b = ?`, 2, "? ?"},
		{`SELECT 1 WHERE a = (? ; b = ?`, 2, "? ?"},
		{`SELECT * FROM t WHERE a IN (VALUES (?), (?)`, 2, "? ?"},
		{`INSERT INTO t (a, b) VALUES (?, ?`, 2, "? ?"},
		{`INSERT INTO t (a, b) VALUES (? ; ?)`, 2, "? ?"},
		{`SELECT (CASE WHEN a = ?) FROM t`, 1, "?"},
		{`)) ] END , ? (`, 1, "?"},
		{`UPDATE t SET tags[LOWER(a]) = 1, b = ?`, 1, "?"},
		{`SELECT 1 WHERE a = ?300000000`, 1, "?"},
		{`SELECT 1 WHERE a = ?3`, 3, "? ? a"},
		// A text that doesn't end: it began somewhere else than it looks
		{"SELECT 1 # it's\n WHERE a = ?", 1, "?"},
		{`SELECT 1 WHERE $x$ = $y$ AND a = ?`, 1, "?"},
		{`UPDATE t SET b = "x, a = ?`, 1, "?"},
		{"UPDATE t SET `b = 1, a = ?", 1, "?"},
	} {
		if got := columns(c.sql, c.count); got != c.want {
			t.Errorf("%.200s\n got %q\nwant %q", c.sql, got, c.want)
		}
	}
	// Brackets that nobody closes: nothing is known then, and it takes no time
	for start, part := range map[string]string{"(": "(", "VALUES (": "(", "CASE ": "CASE ", "x": "[x", "INSERT INTO t VALUES (": "INSERT INTO t VALUES (", "INSERT INTO t SELECT ": "(SELECT "} {
		since := time.Now()
		if got := columns(start+strings.Repeat(part, 190_000/len(part))+" ?", 1); got != "?" {
			t.Errorf("%s: %q", part, got)
		}
		if took := time.Since(since); took > 5*time.Second {
			t.Errorf("%s takes %s", part, took)
		}
	}
	if got := columns("SELECT "+strings.Repeat("(", 499)+"secret = ?"+strings.Repeat(")", 499), 1); got != "secret" {
		t.Errorf("499 brackets: %q", got)
	}
	if got := columns("UPDATE t SET ["+strings.Repeat("x", 512)+"] = ?", 1); len(got) != 512 {
		t.Errorf("a long name in brackets: %q", got)
	}
	many, _ := placeholderColumns("INSERT INTO t (a, secret) VALUES "+strings.Repeat("(?, ?), ", 4_999)+"(?, ?) -- '"+strings.Repeat("x", 50_000), 10_000)
	if len(many) != 10_000 || !slices.Equal(many[9_998], []string{"a"}) || !slices.Equal(many[9_999], []string{"secret"}) {
		t.Error("many values are misread")
	}
}

// Long statements don't hold the request: a value of an expression with more columns than are kept has unknownColumn too.
func TestLongStatementsAreReadSoon(t *testing.T) {
	list := func(n int, format, sep string) string {
		parts := make([]string, n)
		for i := range parts {
			parts[i] = strings.ReplaceAll(format, "#", strconv.Itoa(i+1))
		}
		return strings.Join(parts, sep)
	}
	found, ok := readPlaceholders("SELECT 1 WHERE "+list(60, "c#", " || ")+" = ?", false)
	if !ok || len(found[0].columns) != mostColumns+1 || found[0].columns[mostColumns] != unknownColumn {
		t.Errorf("60 columns: %v", found)
	}
	found, ok = readPlaceholders("SELECT "+list(60, "c# AS k", ", ")+" WHERE k = ?", false)
	if !ok || found[0].columns[0] != "k" || !slices.Contains(found[0].columns, unknownColumn) {
		t.Errorf("60 columns with one name: %v", found)
	}
	soon := func(sql string) {
		t.Helper()
		since := time.Now()
		placeholderColumns(sql, strings.Count(sql, "?"))
		if took := time.Since(since); took > 5*time.Second {
			t.Errorf("%.60s… takes %v", sql, took)
		}
	}
	// Fifty names that stand for fifty others each, in thousands of brackets
	var names []string
	for k := range 50 {
		names = append(names, list(50, "c"+strconv.Itoa(k)+"x#", "+")+" AS k"+strconv.Itoa(k+1))
	}
	sql := "SELECT " + strings.Join(names, ", ") + " WHERE " + list(50, "k#", "+") + " = " + list(3000, "(b# = ?)", "+")
	soon(sql)
	if columns, _ := placeholderColumns(sql, 3000); !slices.Contains(columns[2999], unknownColumn) {
		t.Error("more names than are kept: not all are known")
	}
	const length = 190_000
	for part, start := range map[string]string{
		"(": "", "CASE ": "", "[x": "", "? ": "", "? a ": "", ":a": "", "INSERT(": "", "INSERT(a ": "", "REPLACE(a,": "", "INSERT INTO t OUTPUT a ": "", "$a ": "", "(?)": "",
		"a=?1 OR ": "", "VALUES (?),": "", "(VALUES (?)) AS s (a) ": "", "CASE a WHEN ? END ": "", "UNION SELECT ?, ? ": "INSERT INTO t (a, b) SELECT 1, 2 ",
		"?,": strings.Repeat("a = (", 490), "b": strings.Repeat("? ", 40_000),
	} {
		soon(start + strings.Repeat(part, length/len(part)))
	}
	soon(list(490, "a# = (", "") + list(20_000, "b#=?", ","))
	soon(list(20_000, "$a#$", " "))
	soon("INSERT INTO t (a, secret) VALUES " + strings.TrimSuffix(strings.Repeat("(?,?),", 16_383), ","))
}
