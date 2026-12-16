package compiler

import (
	"encoding/json"
	"go/ast"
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
}

// ParseDirectives extracts `//lyn:route`, `//lyn:service`, `//lyn:auth`, `//lyn:permission`,
// `//lyn:admin`, `//lyn:ratelimit`, `//lyn:middleware` and `//lyn:optional` directives from a Go
// function's ast.CommentGroup.
func ParseDirectives(doc *ast.CommentGroup) Directives {
	var d Directives
	if doc == nil {
		return d
	}
	for _, c := range doc.List {
		raw := strings.TrimSpace(strings.TrimPrefix(c.Text, "//"))
		if strings.HasPrefix(c.Text, "/*") {
			raw = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(c.Text, "/*"), "*/"))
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
		case "route":
			if len(args) == 1 {
				d.Route = args[0]
			} else if len(args) >= 2 {
				upper := strings.ToUpper(args[0])
				switch upper {
				case "GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS":
					d.Method = upper
					d.Route = args[1]
				default:
					d.Route = args[0]
				}
				for _, tok := range args[1:] {
					if k, v, ok := strings.Cut(tok, "="); ok && strings.EqualFold(strings.TrimSpace(k), "method") {
						m := strings.ToUpper(strings.TrimSpace(v))
						switch m {
						case "GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS":
							d.Method = m
						}
					}
				}
			}
		case "service":
			if len(args) >= 1 {
				d.Service = args[0]
			}
		case "auth":
			meta := &lyn.AuthMeta{Required: true}
			for _, a := range args {
				if strings.HasPrefix(a, "redirect=") {
					meta.Redirect = strings.TrimPrefix(a, "redirect=")
				} else if meta.Ability == "" {
					meta.Ability = a
				}
			}
			d.Auth = meta
		case "permission":
			meta := parsePermissionArgs(args)
			if meta.Key != "" {
				d.Permissions = append(d.Permissions, meta)
			}
		case "admin":
			if d.Admin == nil {
				d.Admin = &lyn.AdminMeta{}
			}
			applyAdminArgs(d.Admin, args)
		case "ratelimit":
			rl := &lyn.RateLimitMeta{Max: 60, DecaySeconds: 60}
			for idx, a := range args {
				if strings.HasPrefix(a, "key=") {
					rl.Key = strings.TrimPrefix(a, "key=")
					continue
				}
				if idx == 0 {
					if n, err := strconv.Atoi(a); err == nil && n > 0 {
						rl.Max = n
					}
				} else if idx == 1 {
					rl.DecaySeconds = parseDecaySeconds(a)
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
			for _, a := range args {
				for _, part := range strings.Split(a, ",") {
					p := strings.TrimSpace(part)
					if p != "" {
						d.Middleware = append(d.Middleware, p)
					}
				}
			}
		}
	}
	return d
}

func parsePermissionArgs(args []string) lyn.PermissionMeta {
	meta := lyn.PermissionMeta{Enforce: true}
	for _, tok := range args {
		k, v, hasEq := strings.Cut(tok, "=")
		if !hasEq {
			if meta.Key == "" {
				meta.Key = lyn.NormalizePermissionKey(tok)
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
		}
	}
	return meta
}

func applyAdminArgs(m *lyn.AdminMeta, args []string) {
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
				}
			}
			continue
		}
		key := strings.ToLower(strings.TrimSpace(k))
		switch key {
		case "group":
			m.Group = v
		case "type":
			m.Type = strings.ToLower(strings.TrimSpace(v))
		case "title":
			m.Title = v
		case "description", "desc":
			m.Description = v
		case "icon":
			m.Icon = v
		case "order":
			if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
				m.Order = n
			}
		case "grouporder", "group_order":
			if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
				m.GroupOrder = &n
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
			parseAdminFieldsJSON(m, v)
		}
	}
}

func parseAdminFieldsJSON(m *lyn.AdminMeta, raw string) {
	var parsed map[string]map[string]any
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return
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
	s = strings.ToLower(strings.TrimSpace(s))
	if strings.HasSuffix(s, "m") {
		if n, err := strconv.Atoi(strings.TrimSuffix(s, "m")); err == nil && n > 0 {
			return n * 60
		}
	}
	if strings.HasSuffix(s, "h") {
		if n, err := strconv.Atoi(strings.TrimSuffix(s, "h")); err == nil && n > 0 {
			return n * 3600
		}
	}
	s = strings.TrimSuffix(s, "s")
	if n, err := strconv.Atoi(s); err == nil && n > 0 {
		return n
	}
	return 60
}
