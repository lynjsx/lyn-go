package dev

import (
	"slices"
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
		{`SELECT * FROM (VALUES ROW(?, 1), ROW(2, ?)) AS v (a, secret)`, `a secret`},
		// Comparisons
		{`SELECT * FROM t WHERE a = 1 AND "t"."secret" = ? OR b <> ? LIMIT ? OFFSET ?`, `secret b  `},
		{`SELECT * FROM t WHERE secret IN (?, ?) AND b NOT IN (?) AND c NOT LIKE ? AND ? < d`, `secret secret b c d`},
		{`SELECT * FROM t WHERE secret BETWEEN ? AND ? AND ? = b`, `secret secret b`},
		{`UPDATE t SET a = a + ?, secret = COALESCE(?, secret), b = CASE WHEN c = ? THEN ? ELSE b END WHERE LOWER(d) = ?`, `a secret b+c b d`},
		{`UPDATE t SET a = REPLACE(a, ?, ?), b = INSERT(b, 1, 2, ?), secret = ?`, `a a b secret`},
		{`SELECT * FROM t WHERE LOWER(?) = secret`, `secret`},
		{`UPDATE t SET secret = LOWER(TRIM(?)), b = NOW() + ?`, `secret b`},
		{`INSERT INTO t (a, b) VALUES (1, 2) ON DUPLICATE KEY UPDATE secret = VALUES(b) + ?, c = ?`, `secret c`},
		{`SELECT * FROM t WHERE a IN (VALUES (?), (?)`, `a+? a+?`},
		// A column that is called as what closes a CASE, and brackets of another kind
		{`UPDATE t SET secret = COALESCE(end, ?), b = CASE a WHEN 1 THEN 2 ELSE ? END`, `secret b`},
		{`INSERT INTO t (a, secret) VALUES (? END], ?)`, `a secret`},
		{`UPDATE t SET tags[LOWER(a]) = 1, secret = ARRAY[COALESCE(b, ?)]`, `secret`},
		{`SELECT * FROM t WHERE CAST(? AS TEXT) = secret`, `TEXT+secret`},
		{`SELECT ?, secret FROM t WHERE x->>'a' = ? AND data ?? 'k' AND e = ?`, ` x e`},
		// Texts and comments with question marks in them
		{"SELECT '?', \"a?\", `b?` FROM t WHERE a = $$ ? $$ AND b = $x$ ? $$ $x$ AND c = ? /* ? */ -- ?", `c`},
		// Named ones
		{`INSERT INTO t (a, secret) VALUES (1, :v) ON CONFLICT DO UPDATE SET n = :n::int`, `:v=secret :n=n`},
		{`)) ] END , ? (`, ``},
		// Numbered ones
		{`INSERT INTO t (a, secret, b) VALUES ($2, $1, $2) RETURNING id`, `a secret b`},
		{`INSERT INTO t (a, secret) VALUES (@p1, @P2)`, `a secret`},
		{`UPDATE t SET secret = ?2 WHERE id = ?1 AND b = $tag$ ? $1 $tag$`, `secret id`},
		{`SELECT @secret := ?, @@version, :n, 'open`, `:secret= secret :n=`},
		{`SELECT a ! b, $x, "open`, ``},
		{`SELECT 1 /* ? `, ``},
		{"SELECT `a` -- ?", ``},
	} {
		found, ok := readPlaceholders(c[0], false)
		var got []string
		for _, p := range found {
			text := strings.Join(p.columns, "+")
			if p.index < 0 {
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
