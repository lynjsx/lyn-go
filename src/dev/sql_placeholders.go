package dev

import (
	"slices"
	"strconv"
	"strings"
)

// Which columns the placeholders of a statement belong to: those a value is stored in or compared with. The profiler
// hides the values of sensitive ones. This reads the statement's words, not its grammar: where it can't tell, it says
// so (unknownColumn), and the value is treated as one that could be a secret. (lyn-php's SqlPlaceholders is the same,
// with the same tests.)

// unknownColumn stands for a column whose name the statement doesn't tell, as in INSERT INTO users VALUES (?, ?).
const unknownColumn = "?"

// longestStatement: longer ones aren't read, as a request must not wait for its profile.
const longestStatement = 200_000

// deepestStatement: nor are those with more brackets in one another.
const deepestStatement = 500

// longestBracketName is the longest [name] that is taken for one.
const longestBracketName = 512

// sqlPlaceholder is one placeholder of a statement. index is that of its value among the positional ones, or -1 for
// a named one (:token, @token).
type sqlPlaceholder struct {
	index   int
	name    string
	columns []string
}

// placeholderColumns returns the columns of each of count positional values, and those of the named ones. A
// statement that has another number of placeholders than values was misread, or is wrong: nothing is said about any then.
func placeholderColumns(sql string, count int) (positional [][]string, named map[string][]string) {
	// Whether \' ends a text depends on the server (it doesn't in MySQL)
	for _, backslash := range []bool{false, true} {
		found, ok := readPlaceholders(sql, backslash)
		if !ok {
			continue
		}
		highest := 0
		positional, named = make([][]string, count), map[string][]string{}
		for _, p := range found {
			if p.index < 0 {
				named[p.name] = append(named[p.name], p.columns...)
				continue
			}
			highest = max(highest, p.index+1)
			if p.index < count {
				positional[p.index] = append(positional[p.index], p.columns...)
			}
		}
		if highest == count {
			return positional, named
		}
	}
	positional = make([][]string, count)
	for i := range positional {
		positional[i] = []string{unknownColumn}
	}
	return positional, nil
}

type sqlTokenKind int

const (
	sqlText sqlTokenKind = iota // '...'
	sqlQuoted
	sqlWord
	sqlMark // ? or $1 or @p1 (at its index), or :name or @name
	sqlCompare
	sqlRest
)

type sqlToken struct {
	kind  sqlTokenKind
	text  string // of a name in quotes: without them
	index int    // of a mark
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

// sqlTokens splits a statement. backslash says that \ takes the next character of a text along.
func sqlTokens(sql string, backslash bool) []sqlToken {
	var tokens []sqlToken
	marks := 0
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
			if e := quoted(at, c, backslash); e > 0 {
				end = e
				add(sqlText, "")
			} else {
				add(sqlRest, rest[:1])
			}
		case c == '"' || c == '`':
			if e := quoted(at, c, false); e > 0 {
				end = e
				add(sqlQuoted, strings.ReplaceAll(sql[at+1:e-1], string([]byte{c, c}), string(c)))
			} else {
				add(sqlRest, rest[:1])
			}
		case c == '[' && isBracketName(rest):
			end = at + strings.IndexByte(rest, ']') + 1
			add(sqlQuoted, sql[at+1:end-1])
		case c == '$':
			if e := number(end); e > end { // $1
				n, _ := strconv.Atoi(sql[end:e])
				tokens = append(tokens, sqlToken{kind: sqlMark, index: n - 1})
				end = e
				break
			}
			tag := end
			for tag < len(sql) && sql[tag] != '$' && isSQLWordByte(sql[tag]) {
				tag++
			}
			if tag < len(sql) && sql[tag] == '$' {
				if close := strings.Index(sql[tag+1:], sql[at:tag+1]); close >= 0 { // $$ text $$
					end = tag + 1 + close + tag + 1 - at
					add(sqlText, "")
					break
				}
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
				tokens = append(tokens, sqlToken{kind: sqlMark, index: n - 1})
			} else {
				tokens = append(tokens, sqlToken{kind: sqlMark, text: name, index: -1, at: c == '@'})
			}
		case strings.HasPrefix(rest, "??"): // an operator of PostgreSQL
			end++
			add(sqlRest, "??")
		case c == '?':
			if e := number(end); e > end { // ?1
				n, _ := strconv.Atoi(sql[end:e])
				tokens = append(tokens, sqlToken{kind: sqlMark, index: n - 1})
				end = e
				break
			}
			tokens = append(tokens, sqlToken{kind: sqlMark, index: marks})
			marks++
		case strings.IndexByte("<>!:=", c) >= 0:
			for _, sign := range []string{"<=>", "<>", "!=", "<=", ">=", ":=", "=", "<", ">"} {
				if strings.HasPrefix(rest, sign) {
					end = at + len(sign)
					add(sqlCompare, sign)
					break
				}
			}
			if end == at+1 && (c == '!' || c == ':') {
				add(sqlRest, rest[:1])
			}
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
	return tokens
}

// sqlEnds end an expression, sqlCompares do as = does, sqlFillers are no columns either.
var (
	sqlEnds = strings.Fields(`AND OR WHERE SET ON HAVING SELECT FROM LIMIT OFFSET FETCH BY RETURNING UNION UPDATE USING
		VALUES WHEN THEN ELSE JOIN`)
	sqlCompares = strings.Fields("LIKE ILIKE IN BETWEEN IS REGEXP RLIKE GLOB MATCH SIMILAR")
	sqlFillers  = strings.Fields("NOT NULL ALL ANY SOME DISTINCT AS TO BINARY TRUE FALSE DEFAULT ESCAPE COLLATE")
	// between INSERT and the table
	sqlBeforeTable = strings.Fields("OR REPLACE IGNORE ROLLBACK ABORT FAIL LOW_PRIORITY HIGH_PRIORITY DELAYED INTO")
)

// sqlBracket is an open bracket. outer: the column that the whole bracket belongs to. column: the one its current
// expression does. last: the last name in it. waiting: placeholders of this expression that nothing is known of yet
// (? = token). list, in a row of values: the columns they go to. is: what opened it, "(", "[" or "CASE".
type sqlBracket struct {
	is                  string
	outer, column, last string
	waiting             []int
	between, row, query bool
	list                []string
	item                int
}

type sqlReader struct {
	tokens []sqlToken
	found  []sqlPlaceholder
	open   []sqlBracket
	// more brackets are open than deepestStatement
	tooDeep bool
	// the INSERT whose SELECT comes, and how many brackets are open there
	into *struct {
		depth   int
		columns []string
	}
}

func readPlaceholders(sql string, backslash bool) ([]sqlPlaceholder, bool) {
	if len(sql) > longestStatement {
		return nil, false
	}
	r := &sqlReader{tokens: sqlTokens(sql, backslash)}
	r.push("(", "")
	for i := 0; i < len(r.tokens) && !r.tooDeep; i++ {
		i = r.token(i)
	}
	return r.found, !r.tooDeep
}

func (r *sqlReader) top() *sqlBracket { return &r.open[len(r.open)-1] }

// is reports whether token i is this word or sign (not in quotes).
func (r *sqlReader) is(i int, words ...string) bool {
	if i >= len(r.tokens) || r.tokens[i].kind == sqlText || r.tokens[i].kind == sqlQuoted || r.tokens[i].kind == sqlMark {
		return false
	}
	return slices.ContainsFunc(words, func(word string) bool { return strings.EqualFold(r.tokens[i].text, word) })
}

func firstOf(names ...string) string {
	for _, name := range names {
		if name != "" {
			return name
		}
	}
	return ""
}

func columnAt(list []string, i int) string {
	if i < len(list) && list[i] != "" {
		return list[i]
	}
	return unknownColumn
}

// token reads token i and returns the last one that was read with it.
func (r *sqlReader) token(i int) int {
	top := r.top()
	switch t := r.tokens[i]; {
	case t.kind == sqlMark:
		r.placeholder(t)
	case t.kind == sqlCompare:
		top.column = firstOf(top.last, top.column)
	case r.is(i, "(", "["):
		r.push(t.text, firstOf(top.column, top.outer))
	case r.is(i, ")") || r.is(i, "]") && top.is == "[":
		r.pop()
	case r.is(i, ","):
		r.endOfExpression()
		if top.row {
			top.item++
			top.outer = columnAt(top.list, top.item)
		}
	case r.is(i, ";"):
		r.endOfExpression()
		r.into = nil
	case t.kind == sqlQuoted:
		r.name(i)
	case t.kind == sqlWord:
		return r.word(i)
	}
	return i
}

func (r *sqlReader) word(i int) int {
	top := r.top()
	switch {
	case r.is(i, "INSERT", "REPLACE"):
		return r.insert(i)
	case r.is(i, "VALUES") && r.is(i+1, "(", "ROW"):
		return r.values(i)
	case r.is(i, "SELECT") && r.into != nil && r.into.depth == len(r.open):
		return r.selected(i)
	case r.is(i, "CASE"):
		r.push("CASE", firstOf(top.column, top.outer))
	case r.is(i, "END") && top.is == "CASE":
		r.pop()
	case r.is(i, sqlCompares...):
		top.column = firstOf(top.last, top.column)
		top.between = r.is(i, "BETWEEN")
	case r.is(i, "AND") && top.between:
		top.between = false // BETWEEN ? AND ?
	case r.is(i, sqlEnds...):
		r.endOfExpression()
		top.query = top.query || r.is(i, "SELECT")
	case !r.is(i, sqlFillers...):
		r.name(i)
	}
	return i
}

func (r *sqlReader) name(i int) {
	if r.is(i+1, "(") {
		return // a function's
	}
	top := r.top()
	top.last = r.tokens[i].text
	for _, at := range top.waiting {
		r.found[at].columns = append(r.found[at].columns, top.last)
	}
}

func (r *sqlReader) placeholder(t sqlToken) {
	var columns []string
	for _, bracket := range r.open {
		for _, c := range []string{bracket.outer, bracket.column} {
			if c != "" && !slices.Contains(columns, c) {
				columns = append(columns, c)
			}
		}
	}
	r.found = append(r.found, sqlPlaceholder{index: t.index, name: t.text, columns: columns})
	if columns == nil {
		r.top().waiting = append(r.top().waiting, len(r.found)-1)
	}
	if t.at { // @token := ?
		r.top().last = t.text
	}
}

func (r *sqlReader) push(is, outer string) { r.add(sqlBracket{is: is, outer: outer}) }

func (r *sqlReader) add(bracket sqlBracket) {
	r.tooDeep = r.tooDeep || len(r.open) > deepestStatement
	r.open = append(r.open, bracket)
}

// pushRow opens a row of values that go to these columns.
func (r *sqlReader) pushRow(columns []string) {
	r.add(sqlBracket{is: "(", outer: columnAt(columns, 0), row: true, list: columns})
}

func (r *sqlReader) pop() {
	if len(r.open) == 1 {
		return
	}
	closed := *r.top()
	r.open = r.open[:len(r.open)-1]
	top := r.top()
	top.last = firstOf(closed.last, top.last) // LOWER(token) = ?
	if !closed.query {
		top.waiting = append(top.waiting, closed.waiting...)
	}
}

func (r *sqlReader) endOfExpression() {
	top := r.top()
	top.column, top.last, top.waiting, top.between = "", "", nil, false
}

// insert reads INSERT [OR ...|IGNORE] INTO table [AS alias] [(columns)], then VALUES (...), (...), or SELECT ...,
// or SET column = ...
func (r *sqlReader) insert(at int) int {
	i := at + 1
	if r.is(i, "(") {
		// Either MERGE's INSERT (columns) VALUES (...), or the function INSERT(...) or REPLACE(...)
		if columns, i := r.names(i); r.is(i, "VALUES") {
			end, _ := r.rows(i+1, columns)
			return end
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
	var columns []string
	if r.is(i, "(") && !r.is(i+1, "SELECT", "WITH") {
		columns, i = r.names(i)
	}
	r.endOfExpression()
	// What may come first: OUTPUT (SQL Server), OVERRIDING ... VALUE (PostgreSQL)
	for i < len(r.tokens) && !r.is(i, "VALUES", "SELECT", "SET", "WITH", "(") && !r.is(i+1, "(") {
		i++
	}
	if r.is(i, "VALUES", "VALUE") { // (MySQL has both)
		end, _ := r.rows(i+1, columns)
		return end
	}
	depth := len(r.open)
	if r.is(i, "(") {
		depth++
	}
	r.into = &struct {
		depth   int
		columns []string
	}{depth, columns}
	return i - 1
}

// selected reads the values of INSERT INTO table (columns) SELECT ..., ...
func (r *sqlReader) selected(i int) int {
	depth := len(r.open)
	r.pushRow(r.into.columns)
	for i++; i < len(r.tokens) && !r.tooDeep; i++ {
		if len(r.open) == depth+1 && r.is(i, "FROM", "WHERE", "UNION", "ON", ")") {
			break
		}
		i = r.token(i)
	}
	r.open = r.open[:depth]
	r.endOfExpression()
	return i - 1
}

// rows reads rows of values from token i on. It returns the last token, and which value of its row each placeholder
// is in.
func (r *sqlReader) rows(i int, columns []string) (last int, items [][2]int) {
	depth := len(r.open)
	for {
		if r.is(i, "ROW") {
			i++
		}
		if !r.is(i, "(") {
			return i - 1, items
		}
		r.pushRow(columns)
		for i++; i < len(r.tokens) && !r.tooDeep && !(r.is(i, ")") && len(r.open) == depth+1); i++ {
			before := len(r.found)
			i = r.token(i)
			for ; before < len(r.found); before++ {
				items = append(items, [2]int{before, r.open[depth].item})
			}
		}
		r.open = r.open[:depth]
		r.endOfExpression()
		if !r.is(i+1, ",") {
			return i, items
		}
		i += 2
	}
}

// values reads VALUES that aren't an INSERT's: (VALUES (?, ?)) AS source (id, token), and MySQL's VALUES(column).
func (r *sqlReader) values(i int) int {
	if r.is(i+3, ")") && r.tokens[i+2].kind != sqlMark {
		return i
	}
	end, items := r.rows(i+1, nil)
	at := end + 1
	if !r.is(at, ")") {
		return end
	}
	at += 2
	if r.is(at-1, "AS") {
		at++
	}
	if r.is(at, "(") {
		columns, _ := r.names(at)
		for _, item := range items {
			p := &r.found[item[0]]
			p.columns = append(slices.DeleteFunc(p.columns, func(c string) bool { return c == unknownColumn }), columnAt(columns, item[1]))
		}
	}
	return end
}

// names reads the names in the bracket at token i, and returns what comes after it.
func (r *sqlReader) names(i int) ([]string, int) {
	names := []string{""}
	for i++; i < len(r.tokens) && !r.is(i, ")"); i++ {
		if r.is(i, ",") {
			names = append(names, "")
		} else if kind := r.tokens[i].kind; kind == sqlWord || kind == sqlQuoted {
			names[len(names)-1] = r.tokens[i].text
		}
	}
	return names, i + 1
}
