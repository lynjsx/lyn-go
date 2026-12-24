package lyn

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"sync"
)

// PermissionMeta describes a granular Permission Object declared via `//lyn:permission`
// on a component, page, JSON endpoint, or RPC server function.
type PermissionMeta struct {
	Key         string `json:"key"`
	Label       string `json:"label,omitempty"`
	Group       string `json:"group,omitempty"`
	Description string `json:"description,omitempty"`
	Fallback    string `json:"fallback,omitempty"`
	Enforce     bool   `json:"enforce"`
	SourceFile  string `json:"sourceFile,omitempty"`
	Component   string `json:"component,omitempty"`
	Kind        string `json:"kind,omitempty"`
}

// PermissionEvaluator evaluates granular Permission Objects for an active request context.
// Installed automatically by src/auth on package init.
type PermissionEvaluator interface {
	IsAllowed(ctx context.Context, key string) bool
	EffectivePermissions(ctx context.Context) []string
	IsActive() bool
}

// PermissionEnforcer enforces `//lyn:permission` directives on pages, endpoints, and RPC calls.
// Installed automatically by src/auth on package init.
type PermissionEnforcer interface {
	EnforcePermissions(w http.ResponseWriter, r *http.Request, name string, perms []PermissionMeta) error
}

var (
	permHookMu       sync.RWMutex
	permEvaluator    PermissionEvaluator
	permEnforcer     PermissionEnforcer
	registeredPerms  []PermissionMeta
	registeredPermMu sync.RWMutex
)

// SetPermissionEvaluator installs the process-wide PermissionEvaluator used by lyn.IsAllowed
// and `<meta name="lyn-permissions">` hydration. Pass nil to clear.
func SetPermissionEvaluator(e PermissionEvaluator) {
	permHookMu.Lock()
	permEvaluator = e
	permHookMu.Unlock()
}

// SetPermissionEnforcer installs the process-wide PermissionEnforcer used by App, RouteTable,
// and ServerRegistry to enforce `//lyn:permission` directives. Pass nil to clear.
func SetPermissionEnforcer(e PermissionEnforcer) {
	permHookMu.Lock()
	permEnforcer = e
	permHookMu.Unlock()
}

// IsAllowed checks whether the current context holds permission key (supports OR `a|b` and
// wildcards `*`, `prefix.*`, `prefix:*`). Inside `.lyng` components the compiler automatically
// rewrites `isAllowed(...)`, `is_allowed(...)`, and `lyn.IsAllowed(...)` to `__lyn.IsAllowed(...)`
// so the active HTTP request's authenticated user is evaluated.
func IsAllowed(key string) bool {
	return IsAllowedContext(context.Background(), key)
}

// IsAllowedContext checks whether the user associated with ctx holds permission key.
func IsAllowedContext(ctx context.Context, key string) bool {
	permHookMu.RLock()
	ev := permEvaluator
	permHookMu.RUnlock()
	if ev == nil {
		return false
	}
	return ev.IsAllowed(ctx, key)
}

// EffectivePermissions returns the sorted list of effective permission keys for ctx.
func EffectivePermissions(ctx context.Context) []string {
	permHookMu.RLock()
	ev := permEvaluator
	permHookMu.RUnlock()
	if ev == nil {
		return nil
	}
	return ev.EffectivePermissions(ctx)
}

// PermissionsActive reports whether a PermissionEvaluator is installed and active.
func PermissionsActive() bool {
	permHookMu.RLock()
	ev := permEvaluator
	permHookMu.RUnlock()
	if ev == nil {
		return false
	}
	return ev.IsActive()
}

func hasPermissionEvaluator() bool {
	permHookMu.RLock()
	defer permHookMu.RUnlock()
	return permEvaluator != nil
}

// EnforcePermissions runs the installed PermissionEnforcer for all enforced PermissionMeta items.
func EnforcePermissions(w http.ResponseWriter, r *http.Request, name string, perms []PermissionMeta) error {
	if len(perms) == 0 {
		return nil
	}
	hasEnforced := false
	for _, p := range perms {
		if p.Enforce && strings.TrimSpace(p.Key) != "" {
			hasEnforced = true
			break
		}
	}
	if !hasEnforced {
		return nil
	}
	permHookMu.RLock()
	enf := permEnforcer
	permHookMu.RUnlock()
	if enf == nil {
		return NewRpcError("Authentication required", http.StatusUnauthorized)
	}
	return enf.EnforcePermissions(w, r, name, perms)
}

// RegisterPermission records a PermissionMeta discovered during `.lyng` compilation so
// `/_lyn/admin` can list it in compiled single-binary builds as well as dev mode.
func RegisterPermission(meta PermissionMeta) {
	meta.Key = NormalizePermissionKey(meta.Key)
	if meta.Key == "" {
		return
	}
	registeredPermMu.Lock()
	defer registeredPermMu.Unlock()
	registeredPerms = append(registeredPerms, meta)
}

// RegisteredPermissions returns a copy of all compiled/programmatically registered PermissionMeta entries.
func RegisteredPermissions() []PermissionMeta {
	registeredPermMu.RLock()
	defer registeredPermMu.RUnlock()
	out := make([]PermissionMeta, len(registeredPerms))
	copy(out, registeredPerms)
	return out
}

// ResetRegisteredPermissions clears registered compiled permissions (for tests).
func ResetRegisteredPermissions() {
	registeredPermMu.Lock()
	registeredPerms = nil
	registeredPermMu.Unlock()
}

// NormalizePermissionKey trims and lowercases a permission object key.
func NormalizePermissionKey(key string) string {
	return strings.ToLower(strings.TrimSpace(key))
}

// SplitPermissionKeys splits an OR expression (`a|b` or `a,b`) into deduplicated normalized keys.
func SplitPermissionKeys(raw string) []string {
	parts := strings.FieldsFunc(raw, func(r rune) bool {
		return r == '|' || r == ','
	})
	seen := make(map[string]bool, len(parts))
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		k := NormalizePermissionKey(p)
		if k != "" && !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	return out
}

// MatchPermission reports whether granted covers needed (exact, `*`, `prefix.*`, `prefix:*`, or OR `a|b`).
func MatchPermission(granted, needed string) bool {
	g := NormalizePermissionKey(granted)
	if g == "" {
		return false
	}
	parts := SplitPermissionKeys(needed)
	if len(parts) == 0 {
		return false
	}
	for _, n := range parts {
		if g == "*" || g == n {
			return true
		}
		if strings.HasSuffix(g, ".*") {
			prefix := g[:len(g)-1] // includes trailing '.'
			if strings.HasPrefix(n, prefix) {
				return true
			}
		}
		if strings.HasSuffix(g, ":*") {
			prefix := g[:len(g)-1] // includes trailing ':'
			if strings.HasPrefix(n, prefix) {
				return true
			}
		}
	}
	return false
}

// MatchPermissionList reports whether any key in grants satisfies any OR-branch in expr.
func MatchPermissionList(grants []string, expr string) bool {
	wanted := SplitPermissionKeys(expr)
	if len(wanted) == 0 || len(grants) == 0 {
		return false
	}
	for _, needle := range wanted {
		for _, g := range grants {
			if MatchPermission(g, needle) {
				return true
			}
		}
	}
	return false
}

// NormalizePermissionList deduplicates, normalizes, and sorts a slice of permission keys.
func NormalizePermissionList(keys []string) []string {
	seen := make(map[string]bool, len(keys))
	out := make([]string, 0, len(keys))
	for _, raw := range keys {
		k := NormalizePermissionKey(raw)
		if k != "" && !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}
