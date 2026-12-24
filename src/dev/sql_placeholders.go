package dev

import (
	"slices"
	"strconv"
	"strings"
)

// Which columns the placeholders of a statement belong to: those a value is stored in or compared with. The profiler
// hides the values of sensitive ones. This reads the statement's words, not its grammar: a value belongs to every column
// of its expression, on both sides of the = (COALESCE(token, '') = ?), and to all those of a comparison of several
// ((token, id) = (?, ?)). Where it can't tell, it says so (unknownColumn), and the value is treated as one that could be
// a secret. (lyn-php's SqlPlaceholders is the same, with the same tests.)

// unknownColumn stands for a column whose name the statement doesn't tell, as in INSERT INTO users VALUES (?, ?).
const unknownColumn = "?"

// longestStatement: longer ones aren't read, as a request must not wait for its profile.
const longestStatement = 200_000

// deepestStatement: nor are those with more brackets in one another.
const deepestStatement = 500

// mostColumns: an expression with more columns than this has unknownColumn for the rest.
const mostColumns = 50

// longestNameText: a longer text isn't looked at for the name of a secret.
const longestNameText = 200

// longestBracketName is the longest [name] that is taken for one.
const longestBracketName = 512

// sqlPlaceholder is a value that the statement takes: a named one, or the next of the positional ones.
type sqlPlaceholder struct {
	name    string // "" for a positional one
	columns []string
}

// placeholderColumns returns the columns of each of count positional values, and those of the named ones. A
// statement that has another number of placeholders than values was misread, or is wrong: nothing is said about any then.
func placeholderColumns(sql string, count int) (positional [][]string, named map[string][]string) {
	// Whether \' ends a text depends on the server (it doesn't in MySQL): where both can be, each says something
	for _, backslash := range []bool{false, true} {
		if backslash && !strings.Contains(sql, `\'`) {
			break
		}
		found, ok := readPlaceholders(sql, backslash)
		if !ok {
			continue
		}
		var marks [][]string
		names := map[string][]string{}
		for _, p := range found {
			if p.name != "" {
				names[p.name] = append(names[p.name], p.columns...)
			} else {
				marks = append(marks, p.columns)
			}
		}
		if len(marks) != count {
			continue
		}
		if named == nil {
			positional, named = marks, names
			continue
		}
		for i := range marks {
			positional[i] = append(slices.Clip(positional[i]), marks[i]...)
		}
		for name, columns := range names {
			named[name] = append(named[name], columns...)
		}
	}
	if named == nil {
		positional = make([][]string, count)
		for i := range positional {
			positional[i] = []string{unknownColumn}
		}
	}
	return positional, named
}

type sqlTokenKind int

const (
	sqlText sqlTokenKind = iota // '...'
	sqlQuoted
	sqlWord
	sqlMark // ? or $1 or @p1 (at its index), or :name or @name
	sqlRest
)

type sqlToken struct {
	kind  sqlTokenKind
	text  string // of a name in quotes: without them
	index int    // of a mark with a number: from 1; 0 for a plain ?, -1 for a named one
	at    bool   // @name, which can be a variable of MySQL too
}

func isSQLWordStart(b byte) bool {
	return b == '_' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= 0x80
}

func isSQLWordByte(b byte) bool {
	return isSQLWordStart(b) || b >= '0' && b <= '9' || b == '$' || b == '#'
}

// isBracketName reports whether a text starts with a name of SQL Server's, [name], and not with an index or a list.
func isBracketName(rest string) bool {
	rest = rest[:min(len(rest), longestBracketName+2)]
	end := strings.IndexAny(rest, "]?:',")
	return end > 1 && rest[end] == ']'
}

// sqlTokens splits a statement. backslash says that \ takes the next character of a text along. It is false when a
// text has no end: then it began somewhere else than it looks.
func sqlTokens(sql string, backslash bool) ([]sqlToken, bool) {
	var tokens []sqlToken
	dollars := false // $1 and @p1: a ? is an operator then
	word := func(at int) int {
		for at < len(sql) && isSQLWordByte(sql[at]) {
			at++
		}
		return at
	}
	number := func(at int) int {
		for at < len(sql) && sql[at] >= '0' && sql[at] <= '9' {
			at++
		}
		return at
	}
	add := func(kind sqlTokenKind, text string) { tokens = append(tokens, sqlToken{kind: kind, text: text}) }
	// quoted is the end of what a quote opened at at, or -1 when nothing closes it
	quoted := func(at int, quote byte, backslash bool) int {
		for i := at + 1; i < len(sql); i++ {
			switch {
			case backslash && sql[i] == '\\':
				i++
			case sql[i] == quote && i+1 < len(sql) && sql[i+1] == quote:
				i++
			case sql[i] == quote:
				return i + 1
			}
		}
		return -1
	}
	for at := 0; at < len(sql); {
		c, rest := sql[at], sql[at:]
		end := at + 1
		switch {
		case c == ' ' || c >= '\t' && c <= '\r':
		case strings.HasPrefix(rest, "--"):
			if end = len(sql); strings.IndexByte(rest, '\n') >= 0 {
				end = at + strings.IndexByte(rest, '\n')
			}
		case strings.HasPrefix(rest, "/*"):
			if end = len(sql); strings.Contains(rest[2:], "*/") {
				end = at + 4 + strings.Index(rest[2:], "*/")
			}
		case c == '\'':
			if end = quoted(at, c, backslash); end < 0 {
				return nil, false
			}
			add(sqlText, sql[at:end])
		case c == '"' || c == '`':
			if end = quoted(at, c, false); end < 0 {
				return nil, false
			}
			add(sqlQuoted, strings.ReplaceAll(sql[at+1:end-1], string([]byte{c, c}), string(c)))
		case c == '[' && isBracketName(rest):
			end = at + strings.IndexByte(rest, ']') + 1
			add(sqlQuoted, sql[at+1:end-1])
		case c == '$':
			if e := number(end); e > end { // $1
				n, _ := strconv.Atoi(sql[end:e])
				tokens = append(tokens, sqlToken{kind: sqlMark, index: max(n, 1)})
				end, dollars = e, true
				break
			}
			tag := end
			for tag < len(sql) && sql[tag] != '$' && isSQLWordByte(sql[tag]) {
				tag++
			}
			if tag < len(sql) && sql[tag] == '$' {
				close := strings.Index(sql[tag+1:], sql[at:tag+1]) // $$ text $$
				if close < 0 {
					return nil, false
				}
				end = tag + 1 + close + tag + 1 - at
				add(sqlText, sql[at:end])
				break
			}
			add(sqlRest, "$")
		case isSQLWordStart(c):
			end = word(at)
			add(sqlWord, sql[at:end])
		case strings.HasPrefix(rest, "::") || strings.HasPrefix(rest, "@@"):
			end++
			add(sqlRest, rest[:2])
		case (c == ':' || c == '@') && end < len(sql) && isSQLWordStart(sql[end]):
			end = word(end)
			name := sql[at+1 : end]
			if n, err := strconv.Atoi(strings.TrimLeft(name, "pP")); err == nil && c == '@' && len(name) > 1 && strings.EqualFold(name[:1], "p") { // @p1
				tokens = append(tokens, sqlToken{kind: sqlMark, index: max(n, 1)})
				dollars = true
			} else {
				tokens = append(tokens, sqlToken{kind: sqlMark, text: name, index: -1, at: c == '@'})
			}
		case strings.HasPrefix(rest, "??"): // an operator of PostgreSQL
			end++
			add(sqlRest, "??")
		case c == '?':
			if e := number(end); e > end { // ?1
				n, _ := strconv.Atoi(sql[end:e])
				tokens = append(tokens, sqlToken{kind: sqlMark, index: max(n, 1)})
				end = e
				break
			}
			tokens = append(tokens, sqlToken{kind: sqlMark})
		case c >= '0' && c <= '9':
			for end < len(sql) && (isSQLWordByte(sql[end]) || sql[end] == '.') {
				end++
			}
			add(sqlRest, sql[at:end])
		default:
			add(sqlRest, rest[:1])
		}
		at = end
	}
	if dollars {
		for i, t := range tokens {
			if t.kind == sqlMark && t.index == 0 {
				tokens[i] = sqlToken{kind: sqlRest, text: "?"}
			}
		}
	}
	return tokens, true
}

// sqlDoes is what a word that is no column does. Those with an end begin another expression.
type sqlDoes int

const (
	sqlColumn sqlDoes = iota // no such word
	sqlFills
	sqlEnds       // anywhere
	sqlEndsQuery  // only as a part of a query, not in EXTRACT(YEAR FROM token)
	sqlEndsTables // as sqlEndsQuery, and what follows is where the rows come from
)

var sqlWords = func() map[string]sqlDoes {
	words := map[string]sqlDoes{}
	for does, list := range map[sqlDoes]string{
		sqlEnds: `AND OR WHERE ON HAVING SELECT LIMIT OFFSET FETCH ORDER GROUP PARTITION RETURNING UNION INTERSECT EXCEPT MINUS
			UPDATE DELETE VALUES WHEN THEN ELSE`,
		sqlEndsQuery:  `SET WINDOW`,
		sqlEndsTables: `FROM JOIN USING WITH`,
		sqlFills: `LIKE ILIKE IN BETWEEN IS REGEXP RLIKE GLOB MATCH SIMILAR NOT NULL ALL ANY SOME DISTINCT AS TO BINARY TRUE FALSE
			DEFAULT ESCAPE COLLATE BY FOR ASC DESC ARRAY ROW RECURSIVE END`,
	} {
		for _, word := range strings.Fields(list) {
			words[word] = does
		}
	}
	return words
}()

// sqlBeforeTable are the words between INSERT and the table.
var sqlBeforeTable = strings.Fields("OR REPLACE IGNORE ROLLBACK ABORT FAIL LOW_PRIORITY HIGH_PRIORITY DELAYED INTO")

// sqlName is a column, or the item-th of a row whose columns are told after it (row is its place in later, from 1).
type sqlName struct {
	text      string
	row, item int
}

// sqlFrom is a column of an expression, and which bracket in it that is from (0: none, it is its own; -1: several).
type sqlFrom struct {
	sqlName
	bracket int
}

type sqlNames []sqlFrom

func (n *sqlNames) add(name sqlName, bracket int) {
	at := slices.IndexFunc(*n, func(f sqlFrom) bool { return f.sqlName == name })
	if at < 0 && len(*n) >= mostColumns {
		name = sqlName{text: unknownColumn}
		at = slices.IndexFunc(*n, func(f sqlFrom) bool { return f.sqlName == name })
	}
	if at < 0 {
		*n = append(*n, sqlFrom{name, bracket})
	} else if (*n)[at].bracket != bracket {
		(*n)[at].bracket = -1
	}
}

// before returns the names behind name.
func (n sqlNames) behind(name sqlName) sqlNames {
	rest := slices.DeleteFunc(slices.Clone(n), func(f sqlFrom) bool { return f.sqlName == name })
	return append(sqlNames{{name, 0}}, rest...)
}

// sqlExpression is one that holds a placeholder or a bracket. in: the expression its bracket is a part of, or -1.
// bracket: that bracket's number. others: it takes over only the columns that come from other brackets.
type sqlExpression struct {
	names       sqlNames
	in, bracket int
	others      bool
}

// sqlPart is the expression that is read now. at: its number, or -1 as long as it has none.
type sqlPart struct {
	names  sqlNames
	places []int
	at     int
}

// sqlColumns are the columns of a row's values: a list ("" for one without a name), or the place where they will be told.
type sqlColumns struct {
	list []string
	row  int
}

// sqlBracket is an open bracket, or the statement itself.
type sqlBracket struct {
	is     string      // what opened it: "(", "[", "CASE", "VALUES", or "" for the statement
	number int         // from 1
	in     int         // the expression it is a part of, or -1
	source string      // when it is one of a query's tables: the word before them
	query  bool        // it is a query: its commas end an expression
	given  sqlNames    // the columns whose values it stands for
	into   *sqlColumns // the columns that the SELECT in it is stored in
	list   *sqlColumns // the columns of a row's values
	item   int         // the value of the row that comes now
	keeps  bool        // CASE a WHEN: a, in kept, is compared with each WHEN
	kept   *sqlPart

	sqlPart        // what is read now
	between bool   // the next AND is BETWEEN's
	gives   bool   // its columns are among given
	tables  string // as source
	fresh   bool   // a SELECT can follow
}

type sqlReader struct {
	tokens []sqlToken
	// Of each placeholder: its name, the number of its value (from 1; 0 for a named one) and the expression it is in
	names           []string
	numbers, places []int
	highest, opened int
	expressions     []sqlExpression
	alike           map[string]int // a statement may have 65,535 placeholders
	open            []sqlBracket
	broken          bool       // something is where it can't be
	tooDeep         bool       // more brackets are open than deepestStatement
	later           [][]string // the columns that are told after the rows: (VALUES (?, ?)) AS source (id, token)
	aliases         map[string]*sqlNames
}

func readPlaceholders(sql string, backslash bool) ([]sqlPlaceholder, bool) {
	if len(sql) > longestStatement {
		return nil, false
	}
	tokens, ok := sqlTokens(sql, backslash)
	if !ok {
		return nil, false
	}
	r := &sqlReader{tokens: tokens, alike: map[string]int{}, aliases: map[string]*sqlNames{}}
	r.push("", nil)
	for i := 0; i < len(r.tokens) && !r.tooDeep; i++ {
		i = r.token(i)
	}
	if r.broken || r.tooDeep || len(r.open) > 1 || r.highest > longestStatement {
		return nil, false
	}
	r.endOfExpression()
	return r.result(), true
}

func (r *sqlReader) top() *sqlBracket { return &r.open[len(r.open)-1] }

// is reports whether token i is one of these words or signs (not in quotes).
func (r *sqlReader) is(i int, words ...string) bool {
	if i < 0 || i >= len(r.tokens) || r.tokens[i].kind != sqlWord && r.tokens[i].kind != sqlRest {
		return false
	}
	return slices.ContainsFunc(words, func(word string) bool { return strings.EqualFold(r.tokens[i].text, word) })
}

// token reads token i and returns the last one that was read with it.
func (r *sqlReader) token(i int) int {
	top := r.top()
	switch t := r.tokens[i]; {
	case t.kind == sqlMark:
		top.places = append(top.places, len(r.names))
		number := 0
		if t.index >= 0 {
			if number = t.index; number == 0 {
				number = r.highest + 1
			}
			r.highest = max(r.highest, number)
		}
		r.names, r.numbers, r.places = append(r.names, t.text), append(r.numbers, number), append(r.places, -1)
		if t.at { // @token := ?
			top.names.add(sqlName{text: t.text}, 0)
		}
	case t.kind == sqlQuoted || t.kind == sqlWord:
		return r.word(i, strings.ToUpper(t.text), t.kind == sqlQuoted)
	case t.kind == sqlText:
		// The key of a secret in JSON: data->>'token' = ?, json_set(data, '$.token', ?)
		if len(t.text) <= longestNameText && sensitiveKey(strings.Trim(t.text, "$'.")) {
			top.names.add(sqlName{text: t.text}, 0)
		}
	case r.is(i, "(", "["):
		r.push(t.text, nil)
	case r.is(i, ")") || r.is(i, "]") && top.is == "[":
		r.broken = r.broken || len(r.open) == 1
		r.pop()
	case r.is(i, ",") && top.query:
		r.endOfExpression()
		top.item++
	case r.is(i, ";"):
		r.broken = r.broken || len(r.open) > 1
		r.clause("")
		top.into = nil
	case r.is(i, "*") && r.is(i-1, ".", ",", "SELECT", "DISTINCT", "ALL"):
		top.names.add(sqlName{text: unknownColumn}, 0) // (SELECT * FROM t) = ?
		if top.list != nil {
			top.list = &sqlColumns{} // SELECT u.*, ?: how many columns come before it isn't known
		}
	}
	return i
}

func (r *sqlReader) word(i int, word string, quoted bool) int {
	top := r.top()
	does := sqlColumn
	if !quoted {
		does = sqlWords[word]
		if word == "INSERT" || word == "REPLACE" {
			return r.insert(i)
		}
		if word == "VALUES" && r.is(i+1, "(", "ROW") {
			return r.values(i)
		}
	}
	switch {
	case !quoted && word == "CASE":
		r.push("CASE", nil)
		// CASE a WHEN …: what a is compared with is one expression with it
		r.top().keeps = !r.is(i+1, "WHEN")
	case !quoted && word == "END" && top.is == "CASE":
		r.pop()
	case does == sqlFills:
		top.between = top.between || word == "BETWEEN"
	case does == sqlColumn:
		r.column(i, word, quoted)
	case word == "AND" && top.between:
		top.between = false // BETWEEN ? AND ?
	case top.is == "CASE" && (word == "WHEN" || word == "THEN" || word == "ELSE"):
		r.when(word)
	case word == "AND" || word == "OR":
		r.endOfExpression()
	case word == "WITH" && top.fresh,
		(does == sqlEnds || top.query) && !((word == "FROM" || word == "ON") && r.is(i-1, "DISTINCT")) && (word != "WITH" || len(top.sqlPart.names) == 0 && len(top.places) == 0):
		r.clause(word)
	}
	return i
}

// column reads a word that isn't one of SQL's: a column, or the name of a function, a table or a type.
func (r *sqlReader) column(i int, word string, quoted bool) {
	top := r.top()
	if word == "TABLE" && !quoted && r.is(i-1, "(") {
		top.names.add(sqlName{text: unknownColumn}, 0) // (TABLE t) = ?
	}
	name := sqlName{text: r.tokens[i].text}
	switch {
	case r.is(i+1, "("):
		if sensitiveKey(name.text) { // set_password(?, ?)
			top.names.add(name, 0)
		}
	case !r.is(i+1, ".") && !r.is(i-1, "::"):
		if top.query && top.tables == "" && len(top.names) > 0 && r.is(i-1, "AS") { // SELECT token AS t
			if r.aliases[word] == nil {
				r.aliases[word] = &sqlNames{}
			}
			for _, n := range top.names {
				r.aliases[word].add(n.sqlName, 0)
			}
		}
		top.names.add(name, 0)
		top.fresh = false
	}
}

// clause is what begins with one of a query's words.
func (r *sqlReader) clause(word string) {
	r.endOfExpression()
	top := r.top()
	r.broken = r.broken || top.is == "CASE"
	top.query = top.query || slices.Contains([]string{"SELECT", "WITH", "UPDATE", "DELETE", "VALUES"}, word)
	top.gives = word == "SELECT" || word == "VALUES" || !top.query
	top.list, top.item, top.tables = nil, 0, ""
	if word == "SELECT" {
		top.list = top.into
	}
	if sqlWords[word] == sqlEndsTables {
		top.tables = word
	}
	top.fresh = slices.Contains([]string{"UNION", "INTERSECT", "EXCEPT", "MINUS"}, word)
}

// when reads CASE [a] WHEN … THEN … ELSE …: its value is one after THEN or ELSE, the others are only looked at.
func (r *sqlReader) when(word string) {
	top := r.top()
	switch {
	case !top.keeps || word == "WHEN" && top.kept != nil:
		r.endOfExpression()
		if top.keeps {
			top.sqlPart, top.kept = *top.kept, nil
		}
	case word != "WHEN" && !top.gives:
		kept := top.sqlPart
		top.kept, top.sqlPart = &kept, sqlPart{at: -1}
	case word != "WHEN":
		r.endOfExpression()
	}
	top.gives = word != "WHEN"
}

func (r *sqlReader) push(is string, list *sqlColumns) {
	if len(r.open) > deepestStatement {
		r.tooDeep = true
		return
	}
	r.opened++
	bracket := sqlBracket{is: is, number: r.opened, in: -1, query: is == "" || list != nil, list: list,
		sqlPart: sqlPart{at: -1}, gives: is == "(" || is == "[", fresh: is == "("}
	if len(r.open) > 0 {
		top := r.top()
		if top.at < 0 {
			top.at = len(r.expressions)
			r.expressions = append(r.expressions, sqlExpression{in: -1})
		}
		bracket.in = top.at
		if bracket.source = top.tables; bracket.source == "" && !(top.query && list == nil) {
			bracket.source = top.source
		}
		if is == "(" && top.fresh {
			bracket.into = top.into
		}
	}
	r.open = append(r.open, bracket)
}

func (r *sqlReader) pop() {
	if len(r.open) == 1 {
		return
	}
	r.endOfExpression()
	if closed := r.top(); closed.kept != nil {
		closed.sqlPart, closed.gives = *closed.kept, false
		r.endOfExpression()
	}
	closed := *r.top()
	r.open = r.open[:len(r.open)-1]
	for _, n := range closed.given { // LOWER(token) = ?
		r.top().names.add(n.sqlName, closed.number)
	}
	r.top().fresh = false
}

func (r *sqlReader) endOfExpression() {
	top := r.top()
	if top.gives {
		for _, n := range top.names {
			top.given.add(n.sqlName, 0)
		}
	}
	if len(top.places) > 0 || top.at >= 0 {
		names, unknown := top.names, sqlName{text: unknownColumn}
		if top.tables != "" && top.at >= 0 {
			names = append(names.behind(unknown)[1:], sqlFrom{unknown, 0}) // FROM unnest(?, ?) AS new (id, t)
		}
		// A value of a query that is one of the tables of another: where that puts it isn't followed. MERGE's USING calls its
		// values what the table does
		value := top.source != "" && top.query && (top.list != nil || top.gives)
		if value && (top.source != "USING" || len(names) == 0 && top.list == nil) {
			names = names.behind(unknown)
		}
		if top.list != nil {
			column := sqlName{row: top.list.row, item: top.item}
			if column.row == 0 {
				column = unknown
				if top.item < len(top.list.list) && top.list.list[top.item] != "" {
					column = sqlName{text: top.list.list[top.item]}
				}
			}
			names = names.behind(column)
		}
		e := sqlExpression{names: names, in: top.in, others: value}
		if top.source != "" && top.query && !value {
			e.in = -1
		}
		if len(top.given) > 0 || top.is == "CASE" {
			e.bracket = top.number
		}
		if top.at >= 0 {
			r.expressions[top.at] = e
		} else {
			key := e.key()
			at, ok := r.alike[key]
			if !ok {
				at = len(r.expressions)
				r.expressions, r.alike[key] = append(r.expressions, e), at
			}
			top.at = at
		}
		for _, place := range top.places {
			r.places[place] = top.at
		}
	}
	top.sqlPart = sqlPart{at: -1}
	top.between, top.fresh = false, false
}

func (e *sqlExpression) key() string {
	b := strconv.AppendInt(nil, int64(e.in), 10)
	b = strconv.AppendInt(append(b, ' '), int64(e.bracket), 10)
	b = strconv.AppendBool(append(b, ' '), e.others)
	for _, n := range e.names {
		b = append(append(b, 0), n.text...)
		if n.row > 0 {
			b = strconv.AppendInt(append(b, 1), int64(n.row), 10)
			b = strconv.AppendInt(append(b, ' '), int64(n.item), 10)
		}
	}
	return string(b)
}

// result returns the named placeholders, then the positional ones: one for each number, which can stand in many places.
func (r *sqlReader) result() []sqlPlaceholder {
	type view struct {
		in, bracket int
		others      bool
	}
	around, columns := make([]sqlNames, len(r.expressions)), make([][]string, len(r.expressions))
	alike := map[view]sqlNames{}
	for at, e := range r.expressions {
		if e.in >= 0 { // (what a bracket is in has a lower number, so it is known by now)
			outer := r.expressions[e.in].names
			v := view{e.in, 0, e.others}
			if slices.ContainsFunc(outer, func(n sqlFrom) bool { return n.bracket == e.bracket }) {
				v.bracket = e.bracket
			}
			all, ok := alike[v]
			if !ok {
				all = aroundOf(around[e.in], outer, v.bracket, v.others)
				alike[v] = all
			}
			around[at] = all
		}
		columns[at] = r.told(around[at], e.names)
	}
	var out []sqlPlaceholder
	numbered := make([][]string, r.highest)
	for place, number := range r.numbers {
		if number == 0 {
			out = append(out, sqlPlaceholder{r.names[place], columns[r.places[place]]})
			continue
		}
		if numbered[number-1] == nil {
			numbered[number-1] = slices.Clip(columns[r.places[place]])
			if numbered[number-1] == nil {
				numbered[number-1] = []string{}
			}
			continue
		}
		for _, column := range columns[r.places[place]] { // (a number may stand in thousands of places)
			if !slices.Contains(numbered[number-1], column) {
				numbered[number-1] = append(numbered[number-1], column)
			}
		}
	}
	for _, all := range numbered {
		if all == nil { // (SQLite's ?3 without a ?2)
			all = []string{unknownColumn}
		}
		out = append(out, sqlPlaceholder{columns: all})
	}
	return out
}

// aroundOf is the columns that an expression has from those around it: without what they have from its own bracket. In
// (a = ? OR token = ?) the first value isn't the token.
func aroundOf(around, names sqlNames, bracket int, others bool) sqlNames {
	all := slices.Clone(around)
	for _, n := range names {
		if (bracket == 0 || n.bracket != bracket) && (!others || n.bracket != 0) {
			all.add(n.sqlName, 0)
		}
	}
	return all
}

// told returns the names as texts, with those that came after the rows in their place, and what other names stand for.
func (r *sqlReader) told(around, names sqlNames) []string {
	var told []string
	add := func(name string) {
		if !slices.Contains(told, name) {
			told = append(told, name)
		}
	}
	for _, list := range []sqlNames{around, names} {
		for _, n := range list {
			if n.row == 0 {
				add(n.text)
			} else if columns := r.later[n.row-1]; n.item < len(columns) && columns[n.item] != "" {
				add(columns[n.item])
			} else {
				add(unknownColumn)
			}
		}
	}
	if len(r.aliases) == 0 {
		return told
	}
	for i := 0; i < len(told); i++ {
		alias := r.aliases[strings.ToUpper(told[i])]
		if alias == nil {
			continue
		}
		for _, n := range *alias {
			if len(told) < mostColumns {
				add(n.text)
			} else if add(unknownColumn); true { // (full: any more would say the same)
				return told
			}
		}
	}
	return told
}

// insert reads INSERT [OR …|IGNORE] INTO table [AS alias] [(columns)], then VALUES (…), (…), or SELECT …, or SET
// column = …
func (r *sqlReader) insert(at int) int {
	i := at + 1
	if r.is(i, "(") {
		// Either MERGE's INSERT (columns) VALUES (…), or the function INSERT(…) or REPLACE(…)
		if columns, next, ok := r.columns(i); ok && r.is(next, "VALUES") {
			return r.rows(next+1, &sqlColumns{list: columns})
		}
		return at
	}
	for r.is(i, sqlBeforeTable...) {
		i++
	}
	for i++; r.is(i, "."); i += 2 { // schema.table
	}
	if r.is(i, "AS") {
		i += 2
	}
	columns, next, ok := r.columns(i)
	if ok {
		i = next
	}
	top := r.top()
	top.query, top.source, top.in = true, "", -1 // (WITH x AS (INSERT …): the values are stored, whatever x is used for)
	// What may come first: OUTPUT (SQL Server), OVERRIDING … VALUE (PostgreSQL)
	for i < len(r.tokens) && !r.is(i, "VALUES", "SELECT", "SET", "WITH", "(") && !r.is(i+1, "(") {
		i++
	}
	if r.is(i, "VALUES", "VALUE") { // (MySQL has both)
		return r.rows(i+1, &sqlColumns{list: columns})
	}
	r.clause("")
	top.fresh, top.into = true, &sqlColumns{list: columns}
	return i - 1
}

// rows reads rows of values from token i on, and returns the last token.
func (r *sqlReader) rows(i int, columns *sqlColumns) int {
	r.clause("VALUES")
	depth := len(r.open)
	for {
		if r.is(i, "ROW") {
			i++
		}
		if !r.is(i, "(") {
			return i - 1
		}
		if r.push("VALUES", columns); r.tooDeep {
			return i
		}
		for i++; i < len(r.tokens) && !r.tooDeep && !(r.is(i, ")") && len(r.open) == depth+1); i++ {
			i = r.token(i)
		}
		r.broken = r.broken || i >= len(r.tokens)
		r.pop()
		if !r.is(i+1, ",") {
			return i
		}
		i += 2
	}
}

// values reads VALUES that aren't an INSERT's: (VALUES (?, ?)) AS source (id, token), and MySQL's VALUES(column).
func (r *sqlReader) values(i int) int {
	if r.is(i+3, ")") && r.tokens[i+2].kind != sqlMark {
		return i
	}
	if into := r.top().into; into != nil {
		return r.rows(i+1, into)
	}
	r.later = append(r.later, nil)
	row := len(r.later)
	end := r.rows(i+1, &sqlColumns{row: row})
	at := end + 1
	if !r.is(at, ")") {
		return end
	}
	at += 2
	if r.is(at-1, "AS") {
		at++
	}
	columns, next, ok := r.columns(at)
	if !ok {
		return end
	}
	r.later[row-1] = columns
	r.pop()
	return next - 1
}

// columns reads the names in the bracket at token i, and returns what comes after it. ok is false when it isn't a list
// of names.
func (r *sqlReader) columns(i int) (names []string, next int, ok bool) {
	if !r.is(i, "(") {
		return nil, i, false
	}
	names = []string{""}
	for i++; i < len(r.tokens) && !r.is(i, ")"); i++ {
		kind := r.tokens[i].kind
		switch {
		case (kind == sqlWord || kind == sqlQuoted) && names[len(names)-1] == "":
			names[len(names)-1] = r.tokens[i].text
		case r.is(i, ","):
			names = append(names, "")
		default:
			return nil, i, false
		}
	}
	return names, i + 1, true
}
