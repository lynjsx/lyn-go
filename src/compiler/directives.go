package compiler

import (
	"go/ast"
	"strconv"
	"strings"

	"github.com/lyn-framework/lyn-go/lyn"
)

// Directives holds `//lyn:*` annotations extracted from a function's doc comment.
type Directives struct {
	Route      string
	Method     string // HTTP method for JSON endpoints (GET/POST/PUT/PATCH/DELETE)
	Service    string // microservice group from `//lyn:service <name>`
	Auth       *lyn.AuthMeta
	RateLimit  *lyn.RateLimitMeta
	Middleware []string
	Optional   []string // component props that may be omitted (`//lyn:optional a b`); they get Go's zero value
}

// ParseDirectives extracts `//lyn:route`, `//lyn:service`, `//lyn:auth`, `//lyn:ratelimit`,
// `//lyn:middleware` and `//lyn:optional` directives from a Go function's ast.CommentGroup.
func ParseDirectives(doc *ast.CommentGroup) Directives {
	var d Directives
	if doc == nil {
		return d
	}
	for _, c := range doc.List {
		text := strings.TrimSpace(strings.TrimPrefix(c.Text, "//"))
		if !strings.HasPrefix(text, "lyn:") {
			continue
		}
		rest := strings.TrimSpace(strings.TrimPrefix(text, "lyn:"))
		fields := strings.Fields(rest)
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
