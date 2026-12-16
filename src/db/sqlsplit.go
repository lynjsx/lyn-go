package db

import "strings"

// SplitSQL splits a multi-statement SQL script into individual statements on top-level `;`.
//
// Unlike a naive strings.Split it never splits inside:
//   - string literals ('a;b', doubled quotes as escapes; backslash escapes on MySQL and Postgres E'...' strings),
//   - quoted identifiers ("...", `...` on MySQL, [...] on SQL Server),
//   - comments (-- line, # line on MySQL, /* block */ with Postgres-style nesting),
//   - Postgres dollar-quoted bodies ($$...$$, $tag$...$tag$),
//   - BEGIN ... END bodies of CREATE TRIGGER / PROCEDURE / FUNCTION / EVENT statements
//     (CASE ... END and MySQL END IF / END LOOP / END WHILE / END REPEAT are understood).
//
// Fragments that contain only whitespace or comments are dropped. Client-side directives such as
// MySQL DELIMITER or SQL Server GO are not supported.
func SplitSQL(script string, d Dialect) []string {
	sp := sqlSplitter{src: script, d: d}
	return sp.split()
}

type sqlSplitter struct {
	src string
	d   Dialect

	out     []string
	start   int
	hasCode bool
	words   int
	first   string
	routine bool
	depth   int
}

func isIdentByte(b byte) bool {
	return b == '_' || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b >= 0x80
}

func (s *sqlSplitter) flush(end int) {
	if s.hasCode {
		if stmt := strings.TrimSpace(s.src[s.start:end]); stmt != "" {
			s.out = append(s.out, stmt)
		}
	}
	s.start = end + 1
	s.hasCode = false
	s.words = 0
	s.first = ""
	s.routine = false
	s.depth = 0
}

func (s *sqlSplitter) split() []string {
	src := s.src
	n := len(src)
	i := 0
	for i < n {
		ch := src[i]
		switch {
		case ch == '-' && i+1 < n && src[i+1] == '-', ch == '#' && s.d == DialectMySQL:
			i = s.skipLine(i)
		case ch == '/' && i+1 < n && src[i+1] == '*':
			i = s.skipBlockComment(i)
		case ch == '\'':
			s.hasCode = true
			backslash := s.d == DialectMySQL ||
				(i > 0 && (src[i-1] == 'E' || src[i-1] == 'e') && (i < 2 || !isIdentByte(src[i-2])))
			i = s.skipQuoted(i, '\'', backslash)
		case ch == '"':
			s.hasCode = true
			i = s.skipQuoted(i, '"', s.d == DialectMySQL)
		case ch == '`' && s.d == DialectMySQL:
			s.hasCode = true
			i = s.skipQuoted(i, '`', false)
		case ch == '[' && s.d == DialectSQLServer:
			s.hasCode = true
			i = s.skipQuoted(i, ']', false)
		case ch == '$' && (i == 0 || !isIdentByte(src[i-1])):
			s.hasCode = true
			i = s.skipDollar(i)
		case ch == ';':
			if s.depth <= 0 {
				s.flush(i)
			}
			i++
		case isIdentByte(ch):
			s.hasCode = true
			j := i
			for j < n && isIdentByte(src[j]) {
				j++
			}
			i = s.word(strings.ToUpper(src[i:j]), j)
		default:
			if ch != ' ' && ch != '\t' && ch != '\n' && ch != '\r' && ch != '\f' && ch != '\v' {
				s.hasCode = true
			}
			i++
		}
	}
	s.flush(n)
	return s.out
}

// word tracks routine-body nesting; it returns the index to continue scanning from.
func (s *sqlSplitter) word(w string, next int) int {
	s.words++
	if s.words == 1 {
		s.first = w
	}
	if !s.routine {
		if s.first == "CREATE" && s.words <= 8 {
			switch w {
			case "TRIGGER", "PROCEDURE", "FUNCTION", "EVENT":
				s.routine = true
			}
		}
		return next
	}
	switch w {
	case "BEGIN", "CASE":
		s.depth++
	case "END":
		nw, after := s.peekWord(next)
		switch nw {
		case "IF", "LOOP", "WHILE", "REPEAT":
			return after
		case "CASE":
			s.depth--
			return after
		}
		s.depth--
	}
	return next
}

// peekWord returns the next identifier-like word after whitespace (uppercased) and the index after it.
func (s *sqlSplitter) peekWord(i int) (string, int) {
	n := len(s.src)
	for i < n && (s.src[i] == ' ' || s.src[i] == '\t' || s.src[i] == '\n' || s.src[i] == '\r') {
		i++
	}
	j := i
	for j < n && isIdentByte(s.src[j]) {
		j++
	}
	return strings.ToUpper(s.src[i:j]), j
}

func (s *sqlSplitter) skipLine(i int) int {
	if nl := strings.IndexByte(s.src[i:], '\n'); nl >= 0 {
		return i + nl + 1
	}
	return len(s.src)
}

func (s *sqlSplitter) skipBlockComment(i int) int {
	n := len(s.src)
	depth := 0
	for i < n {
		switch {
		case s.src[i] == '/' && i+1 < n && s.src[i+1] == '*':
			depth++
			i += 2
			if s.d != DialectPostgres && depth > 1 {
				depth = 1
			}
		case s.src[i] == '*' && i+1 < n && s.src[i+1] == '/':
			depth--
			i += 2
			if depth == 0 {
				return i
			}
		default:
			i++
		}
	}
	return n
}

// skipQuoted skips a quoted run that opened at src[i] and closes with `closer` (doubled closers are
// escapes); with backslash, `\x` escapes are honoured too. Unterminated quotes run to the end.
func (s *sqlSplitter) skipQuoted(i int, closer byte, backslash bool) int {
	n := len(s.src)
	i++
	for i < n {
		c := s.src[i]
		switch {
		case backslash && c == '\\':
			i += 2
		case c == closer:
			if i+1 < n && s.src[i+1] == closer {
				i += 2
				continue
			}
			return i + 1
		default:
			i++
		}
	}
	return n
}

// skipDollar skips a Postgres dollar-quoted string ($$...$$ or $tag$...$tag$) starting at src[i].
// A `$` that does not open a valid tag (e.g. a $1 placeholder) is consumed as a single byte.
func (s *sqlSplitter) skipDollar(i int) int {
	n := len(s.src)
	j := i + 1
	for j < n && s.src[j] != '$' {
		c := s.src[j]
		if !(c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c >= 0x80 || (j > i+1 && c >= '0' && c <= '9')) {
			return i + 1
		}
		j++
	}
	if j >= n {
		return i + 1
	}
	tag := s.src[i : j+1]
	if end := strings.Index(s.src[j+1:], tag); end >= 0 {
		return j + 1 + end + len(tag)
	}
	return n
}
