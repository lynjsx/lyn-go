package compiler

import (
	"fmt"
	"go/scanner"
	"go/token"
	"html"
	"strings"
	"unicode"
)

// ExtractJSX scans a Go+JSX `.lyn` source file, parses every JSX element/fragment into an AST,
// and substitutes each top-level JSX tree with a `__lyn_jsx(id)` placeholder for `go/parser`. The
// placeholder is shorter than the tree, so diagnostics map GoSource offsets back with MapOffset.
func ExtractJSX(file, src string) (*ExtractedSource, error) {
	for _, own := range []string{"__lyn_jsx(", "\x0e"} {
		if at := strings.Index(src, own); at >= 0 {
			return nil, NewError(file, src, at, fmt.Sprintf("%q is a mark of the compiler, which a source can't have, also not in a text or a comment", own),
				`Write a text with it in two parts, or with an escape (\x5f for the first _).`)
		}
	}
	p := &jsxScanner{
		file:  file,
		src:   src,
		trees: make(map[int]*JsxElementNode),
		spans: make(map[int][2]int),
	}
	goSrc, err := p.scanGoSegment(0, len(src), false)
	if err != nil {
		return nil, err
	}
	return &ExtractedSource{
		Original: src,
		GoSource: goSrc,
		Trees:    p.trees,
		Spans:    p.spans,
		Segments: p.segments,
	}, nil
}

type jsxScanner struct {
	file     string
	src      string
	nextID   int
	trees    map[int]*JsxElementNode
	spans    map[int][2]int
	segments []OffsetSegment
}

func (p *jsxScanner) allocID() int {
	id := p.nextID
	p.nextID++
	return id
}

// scanGoSegment scans Go code from start..end, replacing JSX trees with __lyn_jsx(id).
// If stopAtClosingBrace is true, stops when brace depth drops below 0 (returning the scanned expr & end offset).
func (p *jsxScanner) scanGoSegment(start, end int, stopAtClosingBrace bool) (string, error) {
	out, _, err := p.scanGoExpr(start, end, stopAtClosingBrace)
	return out, err
}

func (p *jsxScanner) scanGoExpr(start, end int, stopAtClosingBrace bool) (string, int, error) {
	var out strings.Builder
	i := start
	braceDepth := 0
	canStartJSX := true

	for i < end {
		ch := p.src[i]

		// Line comment
		if ch == '/' && i+1 < end && p.src[i+1] == '/' {
			nl := strings.IndexByte(p.src[i:end], '\n')
			if nl < 0 {
				out.WriteString(p.src[i:end])
				i = end
			} else {
				out.WriteString(p.src[i : i+nl+1])
				i += nl + 1
			}
			continue
		}

		// Block comment
		if ch == '/' && i+1 < end && p.src[i+1] == '*' {
			closeIdx := strings.Index(p.src[i+2:end], "*/")
			if closeIdx < 0 {
				return "", i, NewError(p.file, p.src, i, "unterminated block comment")
			}
			out.WriteString(p.src[i : i+2+closeIdx+2])
			i += 2 + closeIdx + 2
			continue
		}

		// Double-quoted or single-quoted string/rune literal
		if ch == '"' || ch == '\'' {
			j := i + 1
			for j < end {
				if p.src[j] == '\\' && j+1 < end {
					j += 2
					continue
				}
				if p.src[j] == ch {
					j++
					break
				}
				j++
			}
			out.WriteString(p.src[i:j])
			i = j
			canStartJSX = false
			continue
		}

		// Raw backtick string
		if ch == '`' {
			closeIdx := strings.IndexByte(p.src[i+1:end], '`')
			if closeIdx < 0 {
				return "", i, NewError(p.file, p.src, i, "unterminated raw string literal")
			}
			out.WriteString(p.src[i : i+1+closeIdx+1])
			i += 1 + closeIdx + 1
			canStartJSX = false
			continue
		}

		// Whitespace preserves canStartJSX
		if ch == ' ' || ch == '\t' || ch == '\r' || ch == '\n' {
			out.WriteByte(ch)
			i++
			continue
		}

		// Brace tracking when scanning inside a JSX `{...}` expression
		if ch == '{' {
			braceDepth++
			out.WriteByte(ch)
			i++
			canStartJSX = true
			continue
		}
		if ch == '}' {
			if stopAtClosingBrace && braceDepth == 0 {
				return out.String(), i, nil
			}
			braceDepth--
			out.WriteByte(ch)
			i++
			canStartJSX = false
			continue
		}

		// Parenthesized JSX expression `(\n <Tag>...</Tag> \n)` -> unwrap parens cleanly to avoid Go ASI errors
		if ch == '(' && canStartJSX {
			inner := p.skipWS(i+1, end)
			if inner < end && p.src[inner] == '<' && p.looksLikeJSXStart(inner, end) {
				elem, afterJSX, err := p.parseElement(inner, end)
				if err != nil {
					return "", inner, err
				}
				afterWS := p.skipWS(afterJSX, end)
				if afterWS < end && p.src[afterWS] == ')' {
					p.trees[elem.ID] = elem
					p.spans[elem.ID] = [2]int{inner, afterJSX}
					goStart := out.Len()
					rep := fmt.Sprintf("__lyn_jsx(%d)", elem.ID)
					out.WriteString(rep)
					if !stopAtClosingBrace {
						p.segments = append(p.segments, OffsetSegment{
							GoStart: goStart, GoEnd: out.Len(),
							OrigStart: i, OrigEnd: afterWS + 1,
						})
					}
					i = afterWS + 1
					canStartJSX = false
					continue
				}
				// Wasn't just a single parenthesized JSX; keep '(' and emit JSX
				out.WriteByte('(')
				p.trees[elem.ID] = elem
				p.spans[elem.ID] = [2]int{inner, afterJSX}
				goStart := out.Len()
				out.WriteString(fmt.Sprintf("__lyn_jsx(%d)", elem.ID))
				if !stopAtClosingBrace {
					p.segments = append(p.segments, OffsetSegment{
						GoStart: goStart, GoEnd: out.Len(),
						OrigStart: inner, OrigEnd: afterJSX,
					})
				}
				i = afterJSX
				canStartJSX = false
				continue
			}
		}

		// Possible JSX start!
		if ch == '<' && canStartJSX && p.looksLikeJSXStart(i, end) {
			elem, nextPos, err := p.parseElement(i, end)
			if err != nil {
				return "", i, err
			}
			p.trees[elem.ID] = elem
			p.spans[elem.ID] = [2]int{i, nextPos}
			goStart := out.Len()
			out.WriteString(fmt.Sprintf("__lyn_jsx(%d)", elem.ID))
			if !stopAtClosingBrace {
				p.segments = append(p.segments, OffsetSegment{
					GoStart: goStart, GoEnd: out.Len(),
					OrigStart: i, OrigEnd: nextPos,
				})
			}
			i = nextPos
			canStartJSX = false
			continue
		}

		// Identifiers & keywords
		if isIdentStart(ch) {
			j := i + 1
			for j < end && isIdentPart(p.src[j]) {
				j++
			}
			word := p.src[i:j]
			out.WriteString(word)
			i = j
			switch word {
			case "return", "case", "else":
				canStartJSX = true
			default:
				canStartJSX = false
			}
			continue
		}

		// Numbers
		if ch >= '0' && ch <= '9' {
			j := i + 1
			for j < end && (isIdentPart(p.src[j]) || p.src[j] == '.') {
				j++
			}
			out.WriteString(p.src[i:j])
			i = j
			canStartJSX = false
			continue
		}

		// Two-char operators that allow JSX right after them
		if i+1 < end {
			two := p.src[i : i+2]
			switch two {
			case "=>", ":=", "&&", "||", "==", "!=", "<=", ">=":
				out.WriteString(two)
				i += 2
				canStartJSX = true
				continue
			case "<-":
				out.WriteString(two)
				i += 2
				canStartJSX = false
				continue
			}
		}

		// Single-char punctuation
		out.WriteByte(ch)
		i++
		switch ch {
		case '(', '[', ',', ';', '=', '?', ':', '!':
			canStartJSX = true
		default:
			canStartJSX = false
		}
	}

	if stopAtClosingBrace {
		return "", start, NewError(p.file, p.src, start, "unterminated JSX expression '{'")
	}
	return out.String(), i, nil
}

func (p *jsxScanner) looksLikeJSXStart(pos, end int) bool {
	if pos+1 >= end {
		return false
	}
	next := p.src[pos+1]
	// Fragment `<>`
	if next == '>' {
		return true
	}
	// Element `<tag` or `<Component` or `<pkg.Component`
	if !((next >= 'a' && next <= 'z') || (next >= 'A' && next <= 'Z')) {
		return false
	}
	// Advance past tag name and check next char is valid tag boundary (space, /, >, newline, tab)
	j := pos + 2
	for j < end && isTagNameChar(p.src[j]) {
		j++
	}
	if j >= end {
		return false
	}
	c := p.src[j]
	return c == '>' || c == '/' || c == ' ' || c == '\t' || c == '\n' || c == '\r'
}

func (p *jsxScanner) parseElement(start, end int) (*JsxElementNode, int, error) {
	id := p.allocID()
	i := start + 1 // skip '<'

	// Fragment <>...</>
	if i < end && p.src[i] == '>' {
		i++
		children, nextPos, err := p.parseChildren(i, end, "")
		if err != nil {
			return nil, start, err
		}
		return &JsxElementNode{
			ID:          id,
			IsFragment:  true,
			Children:    children,
			StartOffset: start,
			EndOffset:   nextPos,
		}, nextPos, nil
	}

	// Read tag name (e.g. div, ProductCard, ui.ProductCard, lyn-slot)
	tagStart := i
	for i < end && isTagNameChar(p.src[i]) {
		i++
	}
	tag := p.src[tagStart:i]
	if tag == "" {
		return nil, start, NewError(p.file, p.src, start, "expected JSX tag name after '<'")
	}

	isComp := isComponentTag(tag)
	seenAttrs := make(map[string]bool)
	var attrs []*JsxAttributeNode
	hasRawHTMLAttr := false

	// Parse attributes
	for i < end {
		i = p.skipWS(i, end)
		if i >= end {
			return nil, start, NewError(p.file, p.src, start, fmt.Sprintf("unterminated opening tag <%s>", tag))
		}
		if p.src[i] == '>' {
			i++
			break
		}
		if p.src[i] == '/' && i+1 < end && p.src[i+1] == '>' {
			i += 2
			return &JsxElementNode{
				ID:          id,
				Tag:         tag,
				IsComponent: isComp,
				Attrs:       attrs,
				StartOffset: start,
				EndOffset:   i,
			}, i, nil
		}
		if p.src[i] == '{' {
			return nil, i, NewError(p.file, p.src, i, "spread attributes ({...}) are not supported in Lyn JSX; pass props explicitly")
		}

		attrStart := i
		for i < end && isAttrNameChar(p.src[i]) {
			i++
		}
		attrName := p.src[attrStart:i]
		if attrName == "" {
			return nil, attrStart, NewError(p.file, p.src, attrStart, fmt.Sprintf("unexpected character %q in <%s> tag", p.src[attrStart], tag))
		}
		if seenAttrs[attrName] {
			return nil, attrStart, NewError(p.file, p.src, attrStart, fmt.Sprintf("duplicate attribute %q on <%s>", attrName, tag))
		}
		seenAttrs[attrName] = true
		if attrName == "html" {
			hasRawHTMLAttr = true
		}

		i = p.skipWS(i, end)
		if i >= end || p.src[i] != '=' {
			// Boolean shorthand attribute e.g. `disabled`
			attrs = append(attrs, &JsxAttributeNode{
				Name:   attrName,
				Kind:   JsxAttrBool,
				Offset: attrStart,
			})
			continue
		}
		i++ // skip '='
		i = p.skipWS(i, end)
		if i >= end {
			return nil, attrStart, NewError(p.file, p.src, attrStart, fmt.Sprintf("expected attribute value for %q", attrName))
		}

		switch p.src[i] {
		case '"', '\'':
			q := p.src[i]
			valStart := i + 1
			j := valStart
			for j < end && p.src[j] != q {
				j++
			}
			if j >= end {
				return nil, i, NewError(p.file, p.src, i, fmt.Sprintf("unterminated string attribute %q", attrName))
			}
			val := html.UnescapeString(p.src[valStart:j])
			attrs = append(attrs, &JsxAttributeNode{
				Name:   attrName,
				Kind:   JsxAttrString,
				Value:  val,
				Offset: attrStart,
			})
			i = j + 1
		case '{':
			exprStart := i + 1
			exprStr, closeBrace, err := p.scanGoExpr(exprStart, end, true)
			if err != nil {
				return nil, exprStart, err
			}
			trimmed := withoutLastComments(exprStr)
			if trimmed == "" {
				return nil, exprStart, NewError(p.file, p.src, exprStart, fmt.Sprintf("empty expression for attribute %q", attrName))
			}
			attrs = append(attrs, &JsxAttributeNode{
				Name:       attrName,
				Kind:       JsxAttrExpr,
				Value:      trimmed,
				Offset:     attrStart,
				ExprOffset: exprStart,
			})
			i = closeBrace + 1
		default:
			return nil, i, NewError(p.file, p.src, i, fmt.Sprintf("attribute %q value must be quoted or wrapped in {...}", attrName))
		}
	}

	// Parse children until </tag>
	children, nextPos, err := p.parseChildren(i, end, tag)
	if err != nil {
		return nil, start, err
	}

	if hasRawHTMLAttr && len(children) > 0 {
		return nil, start, NewError(p.file, p.src, start, fmt.Sprintf("<%s html={...}> cannot also have children", tag))
	}

	return &JsxElementNode{
		ID:          id,
		Tag:         tag,
		IsComponent: isComp,
		Attrs:       attrs,
		Children:    children,
		StartOffset: start,
		EndOffset:   nextPos,
	}, nextPos, nil
}

func (p *jsxScanner) parseChildren(start, end int, openTag string) ([]*JsxChildNode, int, error) {
	var children []*JsxChildNode
	i := start
	textStart := i

	flushText := func(upTo int) {
		if upTo <= textStart {
			return
		}
		raw := p.src[textStart:upTo]
		norm := normalizeJSXText(raw)
		if norm != "" {
			children = append(children, &JsxChildNode{
				Kind:   JsxChildText,
				Text:   html.UnescapeString(norm),
				Offset: textStart,
			})
		}
	}

	for i < end {
		ch := p.src[i]

		// Closing tag `</...>`
		if ch == '<' && i+1 < end && p.src[i+1] == '/' {
			flushText(i)
			closeStart := i
			i += 2
			nameStart := i
			for i < end && isTagNameChar(p.src[i]) {
				i++
			}
			closeTag := p.src[nameStart:i]
			i = p.skipWS(i, end)
			if i >= end || p.src[i] != '>' {
				return nil, closeStart, NewError(p.file, p.src, closeStart, fmt.Sprintf("expected '>' to close </%s>", closeTag))
			}
			i++ // skip '>'
			if closeTag != openTag {
				expected := "</" + openTag + ">"
				if openTag == "" {
					expected = "</>"
				}
				return nil, closeStart, NewError(p.file, p.src, closeStart, fmt.Sprintf("mismatched closing tag </%s>; expected %s", closeTag, expected))
			}
			return children, i, nil
		}

		// Nested JSX element or fragment
		if ch == '<' && p.looksLikeJSXStart(i, end) {
			flushText(i)
			childElem, nextPos, err := p.parseElement(i, end)
			if err != nil {
				return nil, i, err
			}
			children = append(children, &JsxChildNode{
				Kind:    JsxChildElement,
				Element: childElem,
				Offset:  i,
			})
			i = nextPos
			textStart = i
			continue
		}

		// JSX expression child `{...}`
		if ch == '{' {
			flushText(i)
			exprStart := i + 1
			exprStr, closeBrace, err := p.scanGoExpr(exprStart, end, true)
			if err != nil {
				return nil, i, err
			}
			trimmed := withoutLastComments(exprStr)
			if trimmed != "" {
				children = append(children, &JsxChildNode{
					Kind:   JsxChildExpr,
					Expr:   trimmed,
					Offset: exprStart,
				})
			}
			i = closeBrace + 1
			textStart = i
			continue
		}

		i++
	}

	expected := "</" + openTag + ">"
	if openTag == "" {
		expected = "</>"
	}
	return nil, start, NewError(p.file, p.src, start, fmt.Sprintf("unclosed JSX element; expected %s", expected))
}

func (p *jsxScanner) skipWS(i, end int) int {
	for i < end && (p.src[i] == ' ' || p.src[i] == '\t' || p.src[i] == '\n' || p.src[i] == '\r') {
		i++
	}
	return i
}

// normalizeJSXText follows JSX/phpeir whitespace collapsing rules:
// lines containing newlines trim leading/trailing blank lines and join remaining lines with a single space.
func normalizeJSXText(raw string) string {
	if !strings.ContainsAny(raw, "\n\r") {
		return raw
	}
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	var kept []string
	for idx, line := range lines {
		if idx > 0 {
			line = strings.TrimLeft(line, " \t")
		}
		if idx < len(lines)-1 {
			line = strings.TrimRight(line, " \t")
		}
		if line != "" {
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, " ")
}

// withoutLastComments is an expression of markup without the spaces around it and the comments behind it: more Go
// follows on the same line, which a // comment would swallow. Only comments are no expression at all.
func withoutLastComments(expr string) string {
	expr = strings.TrimSpace(expr)
	if !strings.Contains(expr, "//") && !strings.Contains(expr, "/*") {
		return expr
	}
	var s scanner.Scanner
	file := token.NewFileSet().AddFile("", -1, len(expr))
	s.Init(file, []byte(expr), nil, scanner.ScanComments)
	comments := -1 // where the comments behind the last token start
	for {
		pos, tok, lit := s.Scan()
		switch {
		case tok == token.EOF:
			if comments >= 0 {
				expr = strings.TrimSpace(expr[:comments])
			}
			return expr
		case tok == token.COMMENT:
			if comments < 0 {
				comments = file.Offset(pos)
			}
		case tok != token.SEMICOLON || lit == ";": // (or the end of a line)
			comments = -1
		}
	}
}

func isComponentTag(tag string) bool {
	if tag == "" {
		return false
	}
	// Either `ProductCard` (starts uppercase) or `ui.ProductCard` (segment after dot starts uppercase)
	if dot := strings.LastIndexByte(tag, '.'); dot >= 0 && dot+1 < len(tag) {
		return unicode.IsUpper(rune(tag[dot+1]))
	}
	return unicode.IsUpper(rune(tag[0]))
}

func isIdentStart(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
}

func isIdentPart(c byte) bool {
	return isIdentStart(c) || (c >= '0' && c <= '9')
}

func isTagNameChar(c byte) bool {
	return isIdentPart(c) || c == '-' || c == ':' || c == '.'
}

func isAttrNameChar(c byte) bool {
	return isIdentPart(c) || c == '-' || c == ':'
}
