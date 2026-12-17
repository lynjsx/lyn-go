// Package parse holds plain-Go parsers used by server functions and endpoints.
package parse

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"math"
	"math/big"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ---------- CSV (RFC 4180-ish, hand written) ----------

type CSVResult struct {
	Rows    [][]string `json:"rows"`
	NumRows int        `json:"numRows"`
	MaxCols int        `json:"maxCols"`
	Error   string     `json:"error,omitempty"`
}

func CSV(s string) (CSVResult, error) {
	var rows [][]string
	var row []string
	var field strings.Builder
	inQuotes := false
	atFieldStart := true
	line := 1
	i := 0
	for i < len(s) {
		c := s[i]
		if inQuotes {
			if c == '"' {
				if i+1 < len(s) && s[i+1] == '"' {
					field.WriteByte('"')
					i += 2
					continue
				}
				inQuotes = false
				i++
				if i < len(s) && s[i] != ',' && s[i] != '\n' && s[i] != '\r' {
					return CSVResult{}, fmt.Errorf("line %d: unexpected %q after closing quote", line, s[i])
				}
				continue
			}
			if c == '\n' {
				line++
			}
			field.WriteByte(c)
			i++
			continue
		}
		switch c {
		case '"':
			if !atFieldStart {
				return CSVResult{}, fmt.Errorf("line %d: bare quote in unquoted field", line)
			}
			inQuotes = true
			atFieldStart = false
			i++
		case ',':
			row = append(row, field.String())
			field.Reset()
			atFieldStart = true
			i++
		case '\r':
			i++
		case '\n':
			row = append(row, field.String())
			field.Reset()
			rows = append(rows, row)
			row = nil
			atFieldStart = true
			line++
			i++
		default:
			field.WriteByte(c)
			atFieldStart = false
			i++
		}
	}
	if inQuotes {
		return CSVResult{}, fmt.Errorf("line %d: unterminated quoted field", line)
	}
	if !atFieldStart || field.Len() > 0 || len(row) > 0 {
		row = append(row, field.String())
		rows = append(rows, row)
	}
	maxCols := 0
	for _, r := range rows {
		if len(r) > maxCols {
			maxCols = len(r)
		}
	}
	if rows == nil {
		rows = [][]string{}
	}
	return CSVResult{Rows: rows, NumRows: len(rows), MaxCols: maxCols}, nil
}

// ---------- Expressions: + - * / % ^ unary, parens, functions ----------

type exprParser struct {
	s     string
	pos   int
	depth int
}

var ErrExpr = errors.New("expression error")

func Eval(s string) (float64, error) {
	p := &exprParser{s: s}
	v, err := p.expr()
	if err != nil {
		return 0, err
	}
	p.ws()
	if p.pos != len(p.s) {
		return 0, fmt.Errorf("%w: unexpected %q at %d", ErrExpr, p.s[p.pos:p.pos+1], p.pos)
	}
	return v, nil
}

func (p *exprParser) ws() {
	for p.pos < len(p.s) && (p.s[p.pos] == ' ' || p.s[p.pos] == '\t' || p.s[p.pos] == '\n') {
		p.pos++
	}
}

func (p *exprParser) expr() (float64, error) {
	p.depth++
	defer func() { p.depth-- }()
	if p.depth > 500 {
		return 0, fmt.Errorf("%w: nesting too deep", ErrExpr)
	}
	l, err := p.term()
	if err != nil {
		return 0, err
	}
	for {
		p.ws()
		if p.pos >= len(p.s) {
			return l, nil
		}
		op := p.s[p.pos]
		if op != '+' && op != '-' {
			return l, nil
		}
		p.pos++
		r, err := p.term()
		if err != nil {
			return 0, err
		}
		if op == '+' {
			l += r
		} else {
			l -= r
		}
	}
}

func (p *exprParser) term() (float64, error) {
	l, err := p.unary()
	if err != nil {
		return 0, err
	}
	for {
		p.ws()
		if p.pos >= len(p.s) {
			return l, nil
		}
		op := p.s[p.pos]
		if op != '*' && op != '/' && op != '%' {
			return l, nil
		}
		p.pos++
		r, err := p.unary()
		if err != nil {
			return 0, err
		}
		switch op {
		case '*':
			l *= r
		case '/':
			if r == 0 {
				return 0, fmt.Errorf("%w: division by zero", ErrExpr)
			}
			l /= r
		case '%':
			if r == 0 {
				return 0, fmt.Errorf("%w: modulo by zero", ErrExpr)
			}
			l = math.Mod(l, r)
		}
	}
}

func (p *exprParser) unary() (float64, error) {
	p.ws()
	if p.pos < len(p.s) && (p.s[p.pos] == '-' || p.s[p.pos] == '+') {
		neg := p.s[p.pos] == '-'
		p.pos++
		p.depth++
		defer func() { p.depth-- }()
		if p.depth > 500 {
			return 0, fmt.Errorf("%w: nesting too deep", ErrExpr)
		}
		v, err := p.unary()
		if neg {
			v = -v
		}
		return v, err
	}
	return p.power()
}

// power is right-associative: 2^3^2 = 2^9.
func (p *exprParser) power() (float64, error) {
	b, err := p.primary()
	if err != nil {
		return 0, err
	}
	p.ws()
	if p.pos < len(p.s) && p.s[p.pos] == '^' {
		p.pos++
		e, err := p.unary()
		if err != nil {
			return 0, err
		}
		return math.Pow(b, e), nil
	}
	return b, nil
}

func (p *exprParser) primary() (float64, error) {
	p.ws()
	if p.pos >= len(p.s) {
		return 0, fmt.Errorf("%w: unexpected end", ErrExpr)
	}
	c := p.s[p.pos]
	if c == '(' {
		p.pos++
		v, err := p.expr()
		if err != nil {
			return 0, err
		}
		p.ws()
		if p.pos >= len(p.s) || p.s[p.pos] != ')' {
			return 0, fmt.Errorf("%w: missing )", ErrExpr)
		}
		p.pos++
		return v, nil
	}
	if c >= '0' && c <= '9' || c == '.' {
		start := p.pos
		for p.pos < len(p.s) && (p.s[p.pos] >= '0' && p.s[p.pos] <= '9' || p.s[p.pos] == '.' || p.s[p.pos] == 'e' || p.s[p.pos] == 'E') {
			p.pos++
		}
		return strconv.ParseFloat(p.s[start:p.pos], 64)
	}
	if unicode.IsLetter(rune(c)) {
		start := p.pos
		for p.pos < len(p.s) && unicode.IsLetter(rune(p.s[p.pos])) {
			p.pos++
		}
		name := p.s[start:p.pos]
		switch name {
		case "pi":
			return math.Pi, nil
		case "sqrt", "abs":
			p.ws()
			if p.pos >= len(p.s) || p.s[p.pos] != '(' {
				return 0, fmt.Errorf("%w: %s needs (", ErrExpr, name)
			}
			v, err := p.primary()
			if err != nil {
				return 0, err
			}
			if name == "sqrt" {
				return math.Sqrt(v), nil
			}
			return math.Abs(v), nil
		}
		return 0, fmt.Errorf("%w: unknown name %q", ErrExpr, name)
	}
	r, _ := utf8.DecodeRuneInString(p.s[p.pos:])
	return 0, fmt.Errorf("%w: unexpected %q at %d", ErrExpr, r, p.pos)
}

// ---------- JSON inspection ----------

type JSONInfo struct {
	Depth       int      `json:"depth"`
	Values      int      `json:"values"`
	Strings     int      `json:"strings"`
	Runes       int      `json:"runes"`
	Bytes       int      `json:"bytes"`
	UTF16       int      `json:"utf16"`
	BigNumbers  []string `json:"bigNumbers"`
	BigSum      string   `json:"bigSum"`
	FirstString string   `json:"firstString"`
	Keys        []string `json:"keys"`
}

func InspectJSON(s string) (JSONInfo, error) {
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return JSONInfo{}, err
	}
	if dec.More() {
		return JSONInfo{}, errors.New("trailing data after JSON value")
	}
	info := JSONInfo{BigNumbers: []string{}, Keys: []string{}}
	sum := new(big.Float).SetPrec(200)
	var walk func(v any, d int)
	walk = func(v any, d int) {
		info.Values++
		if d > info.Depth {
			info.Depth = d
		}
		switch t := v.(type) {
		case map[string]any:
			for k, x := range t {
				if d == 1 {
					info.Keys = append(info.Keys, k)
				}
				walk(x, d+1)
			}
		case []any:
			for _, x := range t {
				walk(x, d+1)
			}
		case string:
			info.Strings++
			info.Runes += utf8.RuneCountInString(t)
			info.Bytes += len(t)
			for _, r := range t {
				if r >= 0x10000 {
					info.UTF16 += 2
				} else {
					info.UTF16++
				}
			}
			if info.FirstString == "" {
				info.FirstString = t
			}
		case json.Number:
			if len(t.String()) > 15 {
				info.BigNumbers = append(info.BigNumbers, t.String())
			}
			f, _, err := big.ParseFloat(t.String(), 10, 200, big.ToNearestEven)
			if err == nil {
				sum.Add(sum, f)
			}
		}
	}
	walk(v, 1)
	info.BigSum = sum.Text('g', 40)
	sortStrings(info.Keys)
	return info, nil
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

// ---------- mini markdown ----------

func Markdown(src string) string {
	var out bytes.Buffer
	lines := strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n")
	inList := false
	inCode := false
	for _, ln := range lines {
		if strings.HasPrefix(ln, "```") {
			if inCode {
				out.WriteString("</code></pre>\n")
			} else {
				out.WriteString("<pre><code>")
			}
			inCode = !inCode
			continue
		}
		if inCode {
			out.WriteString(html.EscapeString(ln) + "\n")
			continue
		}
		if strings.HasPrefix(ln, "- ") || strings.HasPrefix(ln, "* ") {
			if !inList {
				out.WriteString("<ul>")
				inList = true
			}
			out.WriteString("<li>" + inline(ln[2:]) + "</li>")
			continue
		}
		if inList {
			out.WriteString("</ul>\n")
			inList = false
		}
		level := 0
		for level < len(ln) && level < 6 && ln[level] == '#' {
			level++
		}
		if level > 0 && level < len(ln) && ln[level] == ' ' {
			out.WriteString(fmt.Sprintf("<h%d>%s</h%d>\n", level, inline(ln[level+1:]), level))
			continue
		}
		if strings.TrimSpace(ln) == "" {
			continue
		}
		out.WriteString("<p>" + inline(ln) + "</p>\n")
	}
	if inList {
		out.WriteString("</ul>\n")
	}
	if inCode {
		out.WriteString("</code></pre>\n")
	}
	return out.String()
}

// inline handles **bold**, *em*, `code` and [text](url) recursively, escaping everything else.
func inline(s string) string {
	var out strings.Builder
	for i := 0; i < len(s); {
		switch {
		case strings.HasPrefix(s[i:], "**"):
			if j := strings.Index(s[i+2:], "**"); j >= 0 {
				out.WriteString("<strong>" + inline(s[i+2:i+2+j]) + "</strong>")
				i += j + 4
				continue
			}
		case s[i] == '*':
			if j := strings.IndexByte(s[i+1:], '*'); j > 0 {
				out.WriteString("<em>" + inline(s[i+1:i+1+j]) + "</em>")
				i += j + 2
				continue
			}
		case s[i] == '`':
			if j := strings.IndexByte(s[i+1:], '`'); j >= 0 {
				out.WriteString("<code>" + html.EscapeString(s[i+1:i+1+j]) + "</code>")
				i += j + 2
				continue
			}
		case s[i] == '[':
			if j := strings.Index(s[i:], "]("); j > 0 {
				if k := strings.IndexByte(s[i+j:], ')'); k > 0 {
					text := s[i+1 : i+j]
					url := s[i+j+2 : i+j+k]
					low := strings.ToLower(strings.TrimSpace(url))
					if strings.HasPrefix(low, "javascript:") || strings.HasPrefix(low, "data:") || strings.HasPrefix(low, "vbscript:") {
						url = "#unsafe"
					}
					out.WriteString(`<a href="` + html.EscapeString(url) + `">` + inline(text) + "</a>")
					i += j + k + 1
					continue
				}
			}
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		out.WriteString(html.EscapeString(string(r)))
		i += size
	}
	return out.String()
}
