package dev

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/lynjsx/lyn-go/internal/mask"
	"github.com/lynjsx/lyn-go/src/auth"
)

// decodeAdminBody decodes a JSON request body of at most limit bytes into v.
func decodeAdminBody(w http.ResponseWriter, r *http.Request, limit int64, v any) error {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		return errStatus(http.StatusRequestEntityTooLarge, "Request body is too large")
	} else if err != nil {
		return errStatus(http.StatusBadRequest, "Failed to read the request")
	}
	return decodeObject(body, v)
}

// writeAdminBodyError answers a request whose body decodeAdminBody refused.
func writeAdminBodyError(w http.ResponseWriter, err error) {
	status := http.StatusBadRequest
	var known *studioError
	if errors.As(err, &known) {
		status = known.status
	}
	writeAdminError(w, status, err)
}

// writeAdminError answers with what went wrong, without the secrets a driver's message can repeat.
func writeAdminError(w http.ResponseWriter, status int, err error) {
	writeAdminJSON(w, status, map[string]any{"ok": false, "error": mask.Message(err.Error())})
}

// isAdminRoleName reports whether role is one of the names the console takes for a full administrator.
func isAdminRoleName(role string) bool {
	return slices.Contains(adminRoleNames, strings.ToLower(strings.TrimSpace(role)))
}

var adminRoleNames = []string{"admin", "super", "superadmin", "super_admin", "owner"}

// adminRbacAbility lets somebody who isn't a full administrator manage roles, groups and permissions,
// within what they hold themselves. The other Lyn ports use the same name.
const adminRbacAbility = "admin.rbac"

// configured reports whether the app said who may enter the console.
func (a *Admin) configured() bool {
	return a.Guard != nil || a.Ability != "" || a.Authenticate != nil || HasAdminEnvCredentials()
}

// heldBy returns u's own and effective permission keys, lower-cased, and whether u is a full administrator.
func (a *Admin) heldBy(u *auth.User) (held []string, full bool) {
	if isAdminRoleName(u.Role) {
		return nil, true
	}
	held = append(held, u.Abilities...)
	if pm := a.perms(); pm != nil {
		held = append(held, pm.EffectivePermissionsForUser(u)...)
	}
	for i, k := range held {
		held[i] = strings.ToLower(strings.TrimSpace(k))
		if held[i] == "*" {
			return nil, true
		}
	}
	return held, false
}

// rbacActor is the person changing roles, groups and permissions. Being allowed into the console is
// not being allowed everything: somebody who is not a full administrator can only hand out, change or
// take away what they hold themselves, or the RBAC screens would be a way to become one.
type rbacActor struct {
	full bool
	held []string
}

func (a *Admin) rbacActor(r *http.Request) rbacActor {
	u := a.activeAdminUser(r)
	if _, ended := a.adminSessionUser(r); ended {
		return rbacActor{}
	}
	if u == nil {
		// Only a Guard function or the localhost-only development mode lets a request without an
		// account get here, and both stand for the administrator.
		return rbacActor{full: true}
	}
	held, full := a.heldBy(u)
	return rbacActor{full: full, held: held}
}

// mayManageRbac reports whether r may use the Access Control endpoints at all.
func (a *Admin) mayManageRbac(r *http.Request) bool {
	if a.rbacActor(r).full {
		return true
	}
	return a.userCan(a.activeAdminUser(r), adminRbacAbility)
}

// lacks returns the first of keys the actor does not hold, or "".
func (p rbacActor) lacks(keys []string) string {
	if p.full {
		return ""
	}
	for _, key := range keys {
		k := strings.ToLower(strings.TrimSpace(key))
		if k != "" && !p.holds(k) {
			return fmt.Sprintf("permission %q", k)
		}
	}
	return ""
}

// holds reports whether one held key covers k, itself possibly a wildcard ("orders.*" covers
// "orders.view" and "orders.items.*", but not "*").
func (p rbacActor) holds(k string) bool {
	for _, h := range p.held {
		if h == k {
			return true
		}
		if prefix, ok := strings.CutSuffix(h, "*"); ok && len(prefix) > 1 && strings.ContainsAny(prefix[len(prefix)-1:], ".:") && strings.HasPrefix(k, prefix) {
			return true
		}
	}
	return false
}

// lacksRoles returns why the actor may not touch or assign one of the roles, or "".
func (p rbacActor) lacksRoles(ctx context.Context, pm *auth.PermissionManager, ids []int64) string {
	if p.full {
		return ""
	}
	for _, id := range ids {
		role, err := pm.GetRole(ctx, id)
		if err != nil {
			return fmt.Sprintf("role #%d", id)
		}
		if role == nil {
			continue // nothing to protect; the change itself reports an unknown role
		}
		if denied := p.lacks(role.Permissions); denied != "" {
			return denied
		}
	}
	return ""
}

// lacksGroup returns why the actor may not change the user group, or "".
func (p rbacActor) lacksGroup(ctx context.Context, pm *auth.PermissionManager, id int64) string {
	if p.full {
		return ""
	}
	group, err := pm.GetUserGroup(ctx, id)
	if err != nil {
		return fmt.Sprintf("user group #%d", id)
	}
	if group == nil {
		return ""
	}
	return p.lacks(group.EffectivePermissions)
}

func writeRbacDenied(w http.ResponseWriter, denied string) {
	writeAdminJSON(w, http.StatusForbidden, map[string]any{
		"ok":    false,
		"error": "Your account does not hold " + denied + ", so it can't grant, change or remove it.",
	})
}
