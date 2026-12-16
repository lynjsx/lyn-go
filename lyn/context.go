package lyn

import (
	"context"
	"fmt"
	"net/http"
	"path"
	"strings"
	"sync"
)

// ContextPolicy governs access to a named Context key.
type ContextPolicy struct {
	Guard      func(ctx context.Context, component string) bool
	Allow      []string // Wildcard patterns e.g. "app/ui/admin.*"
	Readonly   bool
	ServerOnly bool
}

type contextDef struct {
	resolver func(ctx context.Context) any
	policy   ContextPolicy
}

// ContextRegistry stores app-wide lazy Context definitions and access policies.
type ContextRegistry struct {
	mu     sync.RWMutex
	defs   map[string]contextDef
	strict bool
}

// DefaultContexts is the global ContextRegistry used unless overridden on App.
var DefaultContexts = NewContextRegistry()

// NewContextRegistry creates a new ContextRegistry.
func NewContextRegistry() *ContextRegistry {
	return &ContextRegistry{defs: make(map[string]contextDef)}
}

// DefineContext registers a lazy resolver and optional policy on DefaultContexts.
func DefineContext(key string, resolver func(ctx context.Context) any, policy ...ContextPolicy) {
	DefaultContexts.Define(key, resolver, policy...)
}

// SetContextStrict enables strict mode on DefaultContexts (errors on unknown keys).
func SetContextStrict(strict bool) {
	DefaultContexts.SetStrict(strict)
}

// Define registers a lazy resolver and optional policy for key.
func (r *ContextRegistry) Define(key string, resolver func(ctx context.Context) any, policy ...ContextPolicy) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var p ContextPolicy
	if len(policy) > 0 {
		p = policy[0]
	}
	r.defs[key] = contextDef{resolver: resolver, policy: p}
}

// SetStrict enables/disables strict key checking.
func (r *ContextRegistry) SetStrict(strict bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.strict = strict
}

// Policies returns a snapshot of all registered context policies (used by lyn check & Studio).
func (r *ContextRegistry) Policies() (map[string]ContextPolicy, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make(map[string]ContextPolicy, len(r.defs))
	for k, d := range r.defs {
		out[k] = d.policy
	}
	return out, r.strict
}

// ContextStore holds per-request resolved context values.
type ContextStore struct {
	ctx      context.Context
	registry *ContextRegistry
	values   map[string]any
}

// NewContextStore creates a fresh per-request ContextStore.
func NewContextStore(ctx context.Context, reg *ContextRegistry) *ContextStore {
	if reg == nil {
		reg = DefaultContexts
	}
	return &ContextStore{
		ctx:      ctx,
		registry: reg,
		values:   make(map[string]any),
	}
}

// Set explicitly sets a request-scoped context value.
func (s *ContextStore) Set(key string, val any) {
	s.values[key] = val
}

// Use resolves key for component, enforcing policy checks, falling back to initial if undefined.
func (s *ContextStore) Use(key string, initial any, component string) any {
	s.registry.mu.RLock()
	def, hasDef := s.registry.defs[key]
	strict := s.registry.strict
	allKeys := make([]string, 0, len(s.registry.defs))
	for k := range s.registry.defs {
		allKeys = append(allKeys, k)
	}
	s.registry.mu.RUnlock()

	if !hasDef && strict {
		if _, set := s.values[key]; !set {
			msg := fmt.Sprintf("Unknown context key %q", key)
			if sug := ClosestMatch(key, allKeys); sug != "" {
				msg += fmt.Sprintf(". Did you mean %q?", sug)
			}
			panic(&RpcError{Message: msg, Status: http.StatusForbidden})
		}
	}

	if hasDef {
		if def.policy.ServerOnly && component != "" {
			panic(&RpcError{
				Message: fmt.Sprintf("Context %q is server-only and cannot be read in component %s", key, component),
				Status:  http.StatusForbidden,
			})
		}
		if len(def.policy.Allow) > 0 && component != "" && !matchesAnyWildcard(component, def.policy.Allow) {
			panic(&RpcError{
				Message: fmt.Sprintf("Component %s is not allowed to access context %q", component, key),
				Status:  http.StatusForbidden,
			})
		}
		if def.policy.Guard != nil && !def.policy.Guard(s.ctx, component) {
			panic(&RpcError{
				Message: fmt.Sprintf("Access denied to context %q", key),
				Status:  http.StatusForbidden,
			})
		}
	}

	if v, ok := s.values[key]; ok {
		return v
	}
	if hasDef && def.resolver != nil {
		v := def.resolver(s.ctx)
		s.values[key] = v
		return v
	}
	s.values[key] = initial
	return initial
}

func matchesAnyWildcard(name string, patterns []string) bool {
	for _, pat := range patterns {
		if pat == "*" || pat == name {
			return true
		}
		if ok, err := path.Match(pat, name); err == nil && ok {
			return true
		}
		if strings.HasSuffix(pat, "*") && strings.HasPrefix(name, strings.TrimSuffix(pat, "*")) {
			return true
		}
	}
	return false
}

// ClosestMatch returns the nearest candidate within edit distance <= 2 (or 3 for longer names).
func ClosestMatch(target string, candidates []string) string {
	best := ""
	bestDist := 3
	if len(target) <= 3 {
		bestDist = 1
	}
	tLow := strings.ToLower(target)
	for _, c := range candidates {
		d := levenshtein(tLow, strings.ToLower(c))
		if d < bestDist {
			bestDist = d
			best = c
		}
	}
	return best
}

func levenshtein(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	la, lb := len(ra), len(rb)
	if la == 0 {
		return lb
	}
	if lb == 0 {
		return la
	}
	prev := make([]int, lb+1)
	curr := make([]int, lb+1)
	for j := 0; j <= lb; j++ {
		prev[j] = j
	}
	for i := 1; i <= la; i++ {
		curr[0] = i
		for j := 1; j <= lb; j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			m := prev[j] + 1
			if curr[j-1]+1 < m {
				m = curr[j-1] + 1
			}
			if prev[j-1]+cost < m {
				m = prev[j-1] + cost
			}
			curr[j] = m
		}
		prev, curr = curr, prev
	}
	return prev[lb]
}
