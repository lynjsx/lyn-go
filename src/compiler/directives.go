package compiler

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/lynjsx/lyn-go/lyn"
)

// Directives holds `//lyn:*` annotations extracted from a function's doc comment.
type Directives struct {
	Route       string
	Method      string // HTTP method for JSON endpoints (GET/POST/PUT/PATCH/DELETE)
	Service     string // microservice group from `//lyn:service <name>`
	Auth        *lyn.AuthMeta
	Permissions []lyn.PermissionMeta
	Admin       *lyn.AdminMeta
	RateLimit   *lyn.RateLimitMeta
	Middleware  []string
	Optional    []string // component props that may be omitted (`//lyn:optional a b`); they get Go's zero value
	Description string   // first non-directive doc comment summary line
	// Problems says what could not be understood. They are compile errors: a guard that is silently
	// left out because of a typing mistake leaves its target open.
	Problems []string
}

func (d *Directives) problem(format string, args ...any) {
	d.Problems = append(d.Problems, fmt.Sprintf(format, args...))
}

// guardsRequests reports whether d holds a directive that only takes effect on a target with its own
// requests (a page, endpoint, RPC or admin function).
func (d *Directives) guardsRequests() string {
	switch {
	case d.Auth != nil:
		return "//lyn:auth"
	case d.RateLimit != nil:
		return "//lyn:ratelimit"
	case len(d.Middleware) > 0:
		return "//lyn:middleware"
	}
	return ""
}

// looksLikeDirective reports whether a comment line is meant as a //lyn: directive, so that text which
// merely mentions one ("// lyn: the framework") is left alone.
func looksLikeDirective(text string) bool {
	rest, ok := strings.CutPrefix(text, "//")
	if !ok || len(rest) < 5 || !strings.EqualFold(rest[:4], "lyn:") {
		return false
	}
	c := rest[4]
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// reNearlyDirective finds a guard with another sign, or none, where the colon belongs: //lyn.auth, //lyn auth. A
// directive has no space after its //, so what a comment says ("// lyn auth is explained in ...") is left alone.
var reNearlyDirective = regexp.MustCompile(`(?i)^//@?lyn[ \t]*[-.: \t_=/][ \t]*(route|auth|permission|ratelimit|middleware|admin|service)\b`)

// strayDirective reports whether a comment that belongs to no function is a directive all the same. With a space after
// the slashes, or in /* */, it has to read like one to the end: "// lyn:auth is explained in the guide" is text.
func strayDirective(c *ast.Comment) bool {
	if looksLikeDirective(c.Text) || reNearlyDirective.MatchString(c.Text) {
		return true
	}
	text := strings.TrimSpace(strings.TrimSuffix(strings.TrimLeft(c.Text, "/*"), "*/"))
	if !strings.HasPrefix(text, "lyn:") {
		return false
	}
	d := ParseDirectives(&ast.CommentGroup{List: []*ast.Comment{{Text: "//" + text}}})
	return len(d.Problems) == 0 && !d.empty()
}

// empty reports whether d says nothing about its function.
func (d *Directives) empty() bool {
	return d.guardsRequests() == "" && len(d.Permissions) == 0 && d.Route == "" && d.Admin == nil && d.Service == "" && len(d.Optional) == 0
}

// ParseDirectives extracts `//lyn:route`, `//lyn:service`, `//lyn:auth`, `//lyn:permission`,
// `//lyn:admin`, `//lyn:ratelimit`, `//lyn:middleware` and `//lyn:optional` directives from a Go
// function's ast.CommentGroup.
func ParseDirectives(doc *ast.CommentGroup) Directives {
	var d Directives
	if doc == nil {
		return d
	}
	seen := map[string]bool{}
	for _, c := range doc.List {
		raw := strings.TrimSpace(strings.TrimPrefix(c.Text, "//"))
		if strings.HasPrefix(c.Text, "/*") {
			raw = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(c.Text, "/*"), "*/"))
		}
		if looksLikeDirective(c.Text) && !strings.HasPrefix(raw, "lyn:") {
			d.problem("directives are written in lower case: %q must start with //lyn:", c.Text)
			continue
		}
		if !strings.HasPrefix(raw, "lyn:") && reNearlyDirective.MatchString(c.Text) {
			d.problem("a directive starts with //lyn: and its name, not as in %q", c.Text)
			continue
		}
		if strings.HasPrefix(c.Text, "/*") && strings.HasPrefix(raw, "lyn:") && strings.Contains(raw, "\n") {
			d.problem("write each //lyn: directive on its own // line, not in a /* */ comment")
			continue
		}
		if !strings.HasPrefix(raw, "lyn:") {
			if d.Description == "" && raw != "" && !strings.HasPrefix(raw, "go:") {
				d.Description = raw
			}
			continue
		}
		rest := strings.TrimSpace(strings.TrimPrefix(raw, "lyn:"))
		fields := splitDirectiveTokens(rest)
		if len(fields) == 0 {
			continue
		}
		cmd := strings.ToLower(fields[0])
		args := fields[1:]
		switch cmd {
		case "route", "service", "auth", "admin", "ratelimit": // the later one would replace the first, or be mixed with it
			if seen[cmd] {
				d.problem("//lyn:%s stands here twice: one of them would be ignored", cmd)
			}
			seen[cmd] = true
		}

		switch cmd {
		case "route":
			if len(args) == 0 {
				d.problem("//lyn:route needs a path, such as //lyn:route /orders/{id}")
			} else if len(args) == 1 {
				d.Route = args[0]
			} else if len(args) >= 2 {
				upper := strings.ToUpper(args[0])
				switch upper {
				case "GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS":
					d.Method = upper
					d.Route = args[1]
					args = args[1:]
				default:
					d.Route = args[0]
				}
				for _, tok := range args[1:] {
					if k, v, ok := strings.Cut(tok, "="); ok && strings.EqualFold(strings.TrimSpace(k), "method") {
						m := strings.ToUpper(strings.TrimSpace(v))
						switch m {
						case "GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS":
							d.Method = m
							continue
						}
					}
					d.problem("//lyn:route %s: unexpected %q (write //lyn:route METHOD /path)", d.Route, tok)
				}
			}
			if d.Route != "" && !strings.HasPrefix(d.Route, "/") {
				d.problem("//lyn:route: path %q must start with / (write //lyn:route METHOD /path)", d.Route)
			}
		case "service":
			if len(args) == 1 {
				d.Service = args[0]
			} else {
				d.problem("//lyn:service needs one name, such as //lyn:service billing")
			}
		case "auth":
			meta := &lyn.AuthMeta{Required: true}
			for _, a := range args {
				if strings.HasPrefix(a, "redirect=") {
					meta.Redirect = strings.TrimPrefix(a, "redirect=")
				} else if meta.Ability == "" && !strings.Contains(a, "=") {
					meta.Ability = a
				} else {
					d.problem("//lyn:auth: unexpected %q (write //lyn:auth [ability] [redirect=/login]; one ability only)", a)
				}
			}
			d.Auth = meta
		case "permission":
			meta, unknown := parsePermissionArgs(args)
			for _, u := range unknown {
				d.problem("//lyn:permission: unexpected %q (use one //lyn:permission line per key)", u)
			}
			if meta.Key != "" {
				d.Permissions = append(d.Permissions, meta)
			} else {
				d.problem("//lyn:permission needs a key, such as //lyn:permission orders.edit")
			}
		case "admin":
			if d.Admin == nil {
				d.Admin = &lyn.AdminMeta{}
			}
			for _, u := range applyAdminArgs(d.Admin, args) {
				d.problem("//lyn:admin: can't read %q (write key=value without spaces around the =, and one group)", u)
			}
		case "ratelimit":
			rl := &lyn.RateLimitMeta{Max: 60, DecaySeconds: 60}
			pos := 0
			for _, a := range args {
				if strings.HasPrefix(a, "key=") {
					rl.Key = strings.TrimPrefix(a, "key=")
					continue
				}
				ok := false
				switch pos {
				case 0:
					if n, err := strconv.Atoi(a); err == nil && n > 0 {
						rl.Max, ok = n, true
					}
				case 1:
					if n, valid := parseDecay(a); valid {
						rl.DecaySeconds, ok = n, true
					}
				}
				pos++
				if !ok {
					d.problem("//lyn:ratelimit: can't read %q (write //lyn:ratelimit 5 60, or 5 10m, or 5 1h)", a)
				}
			}
			d.RateLimit = rl
		case "optional":
			for _, a := range args {
				for _, part := range strings.Split(a, ",") {
					if p := strings.TrimSpace(part); p != "" {
						d.Optional = append(d.Optional, p)
					}
				}
			}
		case "middleware":
			before := len(d.Middleware)
			for _, a := range args {
				for _, part := range strings.Split(a, ",") {
					p := strings.TrimSpace(part)
					if p != "" {
						d.Middleware = append(d.Middleware, p)
					}
				}
			}
			if len(d.Middleware) == before {
				d.problem("//lyn:middleware needs the name of a middleware")
			}
		default:
			if looksLikeDirective(c.Text) {
				d.problem("unknown directive //lyn:%s (there are route, auth, permission, ratelimit, middleware, admin, service and optional)", fields[0])
			}
		}
	}
	return d
}

// parsePermissionArgs also returns the arguments it does not know.
func parsePermissionArgs(args []string) (lyn.PermissionMeta, []string) {
	var unknown []string
	meta := lyn.PermissionMeta{Enforce: true}
	for _, tok := range args {
		k, v, hasEq := strings.Cut(tok, "=")
		if !hasEq {
			if meta.Key == "" {
				meta.Key = lyn.NormalizePermissionKey(tok)
			} else {
				unknown = append(unknown, tok)
			}
			continue
		}
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "key":
			meta.Key = lyn.NormalizePermissionKey(v)
		case "label":
			meta.Label = v
		case "group", "category":
			meta.Group = v
		case "description", "desc":
			meta.Description = v
		case "fallback":
			meta.Fallback = v
		case "enforce":
			low := strings.ToLower(strings.TrimSpace(v))
			meta.Enforce = low != "false" && low != "0" && low != "no"
		default:
			unknown = append(unknown, k)
		}
	}
	return meta, unknown
}

// applyAdminArgs returns the options it does not know.
func applyAdminArgs(m *lyn.AdminMeta, args []string) []string {
	var unknown []string
	for _, tok := range args {
		k, v, hasEq := strings.Cut(tok, "=")
		if !hasEq {
			low := strings.ToLower(strings.TrimSpace(tok))
			switch low {
			case "danger":
				m.Danger = true
			case "hidden":
				m.Hidden = true
			case "autoload":
				b := true
				m.AutoLoad = &b
			default:
				if lyn.ValidAdminType(low) && m.Type == "" {
					m.Type = low
				} else if m.Group == "" {
					m.Group = tok
				} else {
					unknown = append(unknown, tok)
				}
			}
			continue
		}
		key := strings.ToLower(strings.TrimSpace(k))
		switch key {
		case "group":
			m.Group = v
		case "type":
			if m.Type = strings.ToLower(strings.TrimSpace(v)); !lyn.ValidAdminType(m.Type) {
				unknown = append(unknown, tok)
			}
		case "title":
			m.Title = v
		case "description", "desc":
			m.Description = v
		case "icon":
			m.Icon = v
		case "order":
			if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
				m.Order = n
			} else {
				unknown = append(unknown, tok)
			}
		case "grouporder", "group_order":
			if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
				m.GroupOrder = &n
			} else {
				unknown = append(unknown, tok)
			}
		case "ability", "permission":
			m.Ability = v
		case "columns", "cols":
			var cols []string
			for _, part := range strings.Split(v, ",") {
				if p := strings.TrimSpace(part); p != "" {
					cols = append(cols, p)
				}
			}
			m.Columns = cols
		case "confirm":
			m.Confirm = v
		case "danger":
			m.Danger = parseBoolDirective(v)
		case "autoload", "auto_load":
			b := parseBoolDirective(v)
			m.AutoLoad = &b
		case "submitlabel", "submit_label", "submit":
			m.SubmitLabel = v
		case "hidden":
			m.Hidden = parseBoolDirective(v)
		case "fields":
			if !parseAdminFieldsJSON(m, v) {
				unknown = append(unknown, tok)
			}
		default:
			unknown = append(unknown, k)
		}
	}
	return unknown
}

// quoteWords puts the bare words of a JSON-like text between quotes: {role:{options:[a,b]}} is
// {"role":{"options":["a","b"]}}. The console's own guide showed fields= that way. Numbers, true, false and null stay.
func quoteWords(raw string) string {
	var out strings.Builder
	for len(raw) > 0 {
		if raw[0] == '"' {
			end := 1
			for end < len(raw) && raw[end] != '"' {
				if raw[end] == '\\' {
					end++
				}
				end++
			}
			end = min(end+1, len(raw))
			out.WriteString(raw[:end])
			raw = raw[end:]
			continue
		}
		end := strings.IndexAny(raw, `{}[]:,"`)
		if end < 0 {
			end = len(raw)
		}
		if word := strings.TrimSpace(raw[:end]); word != "" && !json.Valid([]byte(word)) {
			quoted, _ := json.Marshal(word)
			out.Write(quoted)
		} else {
			out.WriteString(word)
		}
		if end < len(raw) && raw[end] != '"' {
			out.WriteByte(raw[end])
			end++
		}
		raw = raw[end:]
	}
	return out.String()
}

// parseAdminFieldsJSON returns false when raw isn't an object of objects.
func parseAdminFieldsJSON(m *lyn.AdminMeta, raw string) bool {
	var parsed map[string]map[string]any
	if json.Unmarshal([]byte(raw), &parsed) != nil && json.Unmarshal([]byte(quoteWords(raw)), &parsed) != nil {
		return false
	}
	if m.Fields == nil {
		m.Fields = make(map[string]lyn.AdminField, len(parsed))
	}
	for name, spec := range parsed {
		f := lyn.AdminField{}
		if s, ok := spec["type"].(string); ok {
			f.Type = s
		}
		if s, ok := spec["label"].(string); ok {
			f.Label = s
		}
		if s, ok := spec["placeholder"].(string); ok {
			f.Placeholder = s
		}
		if s, ok := spec["help"].(string); ok {
			f.Help = s
		}
		if def, ok := spec["default"]; ok {
			f.Default = def
			f.HasDefault = true
		}
		if req, ok := spec["required"].(bool); ok {
			f.Required = &req
		}
		if mn, ok := spec["min"]; ok {
			f.Min = mn
		}
		if mx, ok := spec["max"]; ok {
			f.Max = mx
		}
		if st, ok := spec["step"]; ok {
			f.Step = st
		}
		if r, ok := spec["rows"].(float64); ok {
			f.Rows = int(r)
		}
		if optsRaw, ok := spec["options"]; ok {
			switch opts := optsRaw.(type) {
			case []any:
				for _, item := range opts {
					switch it := item.(type) {
					case string:
						f.Options = append(f.Options, lyn.AdminOption{Value: it, Label: it})
					case map[string]any:
						val, _ := it["value"].(string)
						lbl, _ := it["label"].(string)
						if lbl == "" {
							lbl = val
						}
						f.Options = append(f.Options, lyn.AdminOption{Value: val, Label: lbl})
					}
				}
			case map[string]any:
				for ov, ol := range opts {
					lbl, _ := ol.(string)
					if lbl == "" {
						lbl = ov
					}
					f.Options = append(f.Options, lyn.AdminOption{Value: ov, Label: lbl})
				}
			}
		}
		m.Fields[name] = f
	}
	return true
}

func parseBoolDirective(v string) bool {
	low := strings.ToLower(strings.TrimSpace(v))
	return low == "true" || low == "1" || low == "yes" || low == "on"
}

// splitDirectiveTokens splits a directive argument string by whitespace while respecting
// quoted segments like `title="All Users"` or `fields='{"role":{"options":["admin","member"]}}'`.
func splitDirectiveTokens(s string) []string {
	var out []string
	var cur strings.Builder
	var quote byte
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if quote != 0 {
			if ch == '\\' && i+1 < len(s) && (s[i+1] == quote || s[i+1] == '\\') {
				i++
				cur.WriteByte(s[i])
				continue
			}
			if ch == quote {
				quote = 0
				continue
			}
			cur.WriteByte(ch)
			continue
		}
		if ch == '"' || ch == '\'' {
			quote = ch
			continue
		}
		if ch == ' ' || ch == '\t' {
			if cur.Len() > 0 {
				out = append(out, cur.String())
				cur.Reset()
			}
			continue
		}
		cur.WriteByte(ch)
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

func parseDecaySeconds(s string) int {
	if n, ok := parseDecay(s); ok {
		return n
	}
	return 60
}

// parseDecay reads a window: seconds ("60", "60s"), minutes ("5m") or hours ("1h").
func parseDecay(s string) (int, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	if strings.HasSuffix(s, "m") {
		if n, err := strconv.Atoi(strings.TrimSuffix(s, "m")); err == nil && n > 0 {
			return n * 60, true
		}
	}
	if strings.HasSuffix(s, "h") {
		if n, err := strconv.Atoi(strings.TrimSuffix(s, "h")); err == nil && n > 0 {
			return n * 3600, true
		}
	}
	s = strings.TrimSuffix(s, "s")
	if n, err := strconv.Atoi(s); err == nil && n > 0 {
		return n, true
	}
	return 0, false
}

// checkGuardAttributes reports markup whose permission attribute would guard nothing: one without a value, and one with a
// typing mistake on an HTML element, which would be an attribute of the page that everybody sees. (A component's own props
// aren't looked at, and a custom element may have permissions of its own.)
func (u *SourceUnit) checkGuardAttributes() {
	seen := map[*JsxElementNode]bool{}
	var check func(el *JsxElementNode)
	check = func(el *JsxElementNode) {
		if el == nil || seen[el] {
			return
		}
		seen[el] = true
		for _, a := range el.Attrs {
			switch {
			case a.Name == "permission" && a.Kind == JsxAttrBool:
				u.Errors = append(u.Errors, NewError(u.File, u.Original, a.Offset, "permission needs a key, such as permission=\"orders.edit\": without one everybody sees this element"))
			case a.Name == "permissions" && strings.Contains(el.Tag, "-"):
			case a.Name != "permission" && !el.IsComponent && nearly(strings.ToLower(a.Name), "permission", 2):
				u.Errors = append(u.Errors, NewError(u.File, u.Original, a.Offset, fmt.Sprintf("<%s %s=...> guards nothing: the attribute is called permission", el.Tag, a.Name)))
			}
		}
		for _, ch := range el.Children {
			check(ch.Element)
		}
	}
	for _, id := range slices.Sorted(maps.Keys(u.Extracted.Trees)) {
		check(u.Extracted.Trees[id])
	}
}

// nearly reports whether at most limit letters have to be added, taken out or changed to make b of a.
func nearly(a, b string, limit int) bool {
	if len(a)-len(b) > limit || len(b)-len(a) > limit {
		return false
	}
	row := make([]int, len(b)+1)
	for j := range row {
		row[j] = j
	}
	for i := range len(a) {
		diagonal := row[0]
		row[0] = i + 1
		for j := range len(b) {
			cost := diagonal
			if a[i] != b[j] {
				cost++
			}
			diagonal = row[j+1]
			row[j+1] = min(cost, row[j]+1, row[j+1]+1)
		}
	}
	return row[len(b)] <= limit
}
