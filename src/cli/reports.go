package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/lyn-framework/lyn-go/src/compiler"
)

// PrintCheck formats diagnostics in text, github, or json format and returns exit code (0 or 1).
func PrintCheck(w io.Writer, res *compiler.ProjectResult, format string) int {
	errs := res.Errors
	switch format {
	case "json":
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":     len(errs) == 0,
			"errors": errs,
		})
	case "github":
		for _, e := range errs {
			fmt.Fprintln(w, e.FormatGitHub())
		}
	default:
		if len(errs) == 0 {
			fmt.Fprintf(w, "OK: %d file(s), %d page(s), %d endpoint(s), %d RPC(s) — 0 problems.\n",
				len(res.Units), len(res.Pages), len(res.Endpoints), len(res.RPCFuncs))
			return 0
		}
		for _, e := range errs {
			fmt.Fprintln(w, e.Error())
		}
		fmt.Fprintf(w, "\nFound %d problem(s).\n", len(errs))
	}
	if len(errs) > 0 {
		return 1
	}
	return 0
}

// PrintList displays pages, JSON endpoints, components, and server RPC functions.
func PrintList(w io.Writer, res *compiler.ProjectResult, asJSON bool) {
	if asJSON {
		type listOut struct {
			Pages     []map[string]any `json:"pages"`
			Endpoints []map[string]any `json:"endpoints"`
			RPCs      []map[string]any `json:"rpcs"`
		}
		out := listOut{}
		for _, p := range res.Pages {
			out.Pages = append(out.Pages, map[string]any{
				"pattern":   p.Pattern,
				"component": p.Component.FQN,
				"file":      p.Component.File,
			})
		}
		for _, e := range res.Endpoints {
			out.Endpoints = append(out.Endpoints, map[string]any{
				"method":  e.Method,
				"pattern": e.Pattern,
				"func":    e.Func.FQN,
				"file":    e.Func.File,
			})
		}
		for _, r := range res.RPCFuncs {
			svc := rpcServiceName(r)
			entry := map[string]any{
				"func": r.FQN,
				"file": r.File,
			}
			if svc != "" {
				entry["service"] = svc
			}
			out.RPCs = append(out.RPCs, entry)
		}
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		_ = enc.Encode(out)
		return
	}

	fmt.Fprintln(w, "Pages:")
	if len(res.Pages) == 0 {
		fmt.Fprintln(w, "  (none)")
	}
	for _, p := range res.Pages {
		fmt.Fprintf(w, "  %-28s %s (%s)\n", p.Pattern, p.Component.FQN, p.Component.File)
	}

	fmt.Fprintln(w, "\nJSON Endpoints:")
	if len(res.Endpoints) == 0 {
		fmt.Fprintln(w, "  (none)")
	}
	for _, e := range res.Endpoints {
		fmt.Fprintf(w, "  %-6s %-22s %s (%s)\n", e.Method, e.Pattern, e.Func.FQN, e.Func.File)
	}

	fmt.Fprintln(w, "\nComponents:")
	for _, u := range res.Units {
		for _, c := range u.Components {
			props := make([]string, len(c.Params))
			for i, pm := range c.Params {
				props[i] = pm.Name + ": " + pm.Type
			}
			fmt.Fprintf(w, "  %-32s (%s)\n", c.FQN, strings.Join(props, ", "))
		}
	}

	fmt.Fprintln(w, "\nServer RPC Functions:")
	if len(res.RPCFuncs) == 0 {
		fmt.Fprintln(w, "  (none)")
	}
	for _, r := range res.RPCFuncs {
		props := make([]string, 0, len(r.Params))
		for _, pm := range r.Params {
			if !pm.IsContext {
				props = append(props, pm.Name+": "+pm.Type)
			}
		}
		svcTag := ""
		if svc := rpcServiceName(r); svc != "" {
			svcTag = " [service: " + svc + "]"
		}
		fmt.Fprintf(w, "  %s(%s)%s\n", r.FQN, strings.Join(props, ", "), svcTag)
	}
}

func rpcServiceName(r *compiler.FuncInfo) string {
	if r.Service != "" {
		return r.Service
	}
	return r.Directives.Service
}
