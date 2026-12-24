package auth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/lynjsx/lyn-go/internal/mask"
	"github.com/lynjsx/lyn-go/internal/source"
	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/db"
)

// RBAC database table names (auto-created idempotently via EnsureTables).
const (
	TablePermissionObjects = "lyn_permission_objects"
	TableRoles             = "lyn_roles"
	TableRolePermissions   = "lyn_role_permissions"
	TableUserGroups        = "lyn_user_groups"
	TableUserGroupMembers  = "lyn_user_group_members"
	TableGroupRoles        = "lyn_group_roles"
	TableUserRoles         = "lyn_user_roles"
)

var rbacTables = []string{TablePermissionObjects, TableRoles, TableRolePermissions, TableUserGroups, TableUserGroupMembers, TableGroupRoles, TableUserRoles}

// PermissionSource records where a Permission Object was discovered in the codebase.
type PermissionSource struct {
	Kind      string `json:"kind"`
	Component string `json:"component,omitempty"`
	Tag       string `json:"tag,omitempty"`
	File      string `json:"file,omitempty"`
	Line      int    `json:"line,omitempty"`
}

// PermissionObject describes a single named granular Permission Object.
type PermissionObject struct {
	Key         string             `json:"key"`
	Label       string             `json:"label"`
	Category    string             `json:"category"`
	Description string             `json:"description"`
	IsCustom    bool               `json:"isCustom"`
	Sources     []PermissionSource `json:"sources"`
}

// Role describes an admin-configurable RBAC role with granular Permission Objects.
type Role struct {
	ID              int64    `json:"id"`
	Slug            string   `json:"slug"`
	Name            string   `json:"name"`
	Description     string   `json:"description"`
	IsSystem        bool     `json:"isSystem"`
	Permissions     []string `json:"permissions"`
	PermissionCount int      `json:"permissionCount"`
	GroupIDs        []int64  `json:"groupIds"`
	GroupCount      int      `json:"groupCount"`
}

// RoleSummary is a compact role reference embedded inside UserGroup responses.
type RoleSummary struct {
	ID              int64  `json:"id"`
	Slug            string `json:"slug"`
	Name            string `json:"name"`
	PermissionCount int    `json:"permissionCount"`
}

// UserGroup describes a group of users with one or more assigned Roles.
type UserGroup struct {
	ID                   int64         `json:"id"`
	Slug                 string        `json:"slug"`
	Name                 string        `json:"name"`
	Description          string        `json:"description"`
	RoleIDs              []int64       `json:"roleIds"`
	Roles                []RoleSummary `json:"roles"`
	MemberIDs            []string      `json:"memberIds"`
	MemberCount          int           `json:"memberCount"`
	EffectivePermissions []string      `json:"effectivePermissions"`
}

// GroupSummary is a compact group reference embedded inside UserInspection responses.
type GroupSummary struct {
	ID   int64  `json:"id"`
	Slug string `json:"slug"`
	Name string `json:"name"`
}

// EffectiveRole describes a role inherited by a user and how it was granted.
type EffectiveRole struct {
	ID          int64    `json:"id"`
	Slug        string   `json:"slug"`
	Name        string   `json:"name"`
	Sources     []string `json:"sources"`
	Permissions []string `json:"permissions"`
}

// UserInspection holds the complete RBAC breakdown for a single user.
type UserInspection struct {
	User        map[string]any  `json:"user"`
	Groups      []GroupSummary  `json:"groups"`
	Roles       []EffectiveRole `json:"roles"`
	Permissions []string        `json:"permissions"`
	// Known reports whether there is such an account, or roles or groups were given to its id (an app whose
	// accounts live elsewhere has nothing to look one up in).
	Known bool `json:"-"`
}

type memRole struct {
	ID          int64
	Slug        string
	Name        string
	Description string
	IsSystem    bool
}

type memGroup struct {
	ID          int64
	Slug        string
	Name        string
	Description string
}

// PermissionManager implements Lyn's granular RBAC & Permission Objects engine.
// When a *db.Connection is attached (directly or via db.Default()), Roles, User Groups,
// and custom Permission Objects persist to the 7 `lyn_*` SQL tables. When no database is
// connected, all operations seamlessly fall back to a thread-safe in-memory store.
type PermissionManager struct {
	mu               sync.RWMutex
	Auth             *Manager
	DB               *db.Connection
	defined          map[string]PermissionObject
	resolver         func(*User) []string
	grantedOverride  []string
	hasGrantOverride bool
	scanMu           sync.Mutex
	scanned          map[string][]namedPermission // by folder, in production
	unreadable       error                        // why the roles couldn't be read, until unreadableUntil (asking)
	unreadableUntil  time.Time
	warnedUnreadable time.Time

	// Thread-safe in-memory fallback store (used when no DB connection is attached)
	memNextRoleID   int64
	memRoles        map[int64]*memRole
	memRolePerms    map[int64][]string
	memNextGroupID  int64
	memGroups       map[int64]*memGroup
	memGroupRoles   map[int64][]int64
	memGroupMembers map[int64][]string
	memUserRoles    map[string][]int64
	memCustomPerms  map[string]PermissionObject
}

// DefaultPermissions is the package-level RBAC PermissionManager wired to auth.Default and lyn.
var DefaultPermissions = NewPermissionManager(Default)

func init() {
	lyn.SetPermissionEvaluator(DefaultPermissions)
	lyn.SetPermissionEnforcer(DefaultPermissions)
}

// NewPermissionManager creates a new PermissionManager backed by authMgr.
func NewPermissionManager(authMgr *Manager) *PermissionManager {
	if authMgr == nil {
		authMgr = Default
	}
	return &PermissionManager{
		Auth:            authMgr,
		defined:         make(map[string]PermissionObject),
		memRoles:        make(map[int64]*memRole),
		memRolePerms:    make(map[int64][]string),
		memGroups:       make(map[int64]*memGroup),
		memGroupRoles:   make(map[int64][]int64),
		memGroupMembers: make(map[int64][]string),
		memUserRoles:    make(map[string][]int64),
		memCustomPerms:  make(map[string]PermissionObject),
	}
}

// SetDB attaches an explicit database connection to pm (pass nil to use db.Default() / memory fallback).
func (pm *PermissionManager) SetDB(conn *db.Connection) {
	pm.mu.Lock()
	pm.DB = conn
	pm.unreadable = nil
	pm.mu.Unlock()
}

// ActiveDB returns the attached DB connection or db.Default() if connected, else nil.
func (pm *PermissionManager) ActiveDB() *db.Connection {
	pm.mu.RLock()
	conn := pm.DB
	pm.mu.RUnlock()
	if conn != nil {
		return conn
	}
	return db.Default()
}

// StorageMode reports "database" when a SQL connection is active or "memory" otherwise.
func (pm *PermissionManager) StorageMode() string {
	if pm.ActiveDB() != nil {
		return "database"
	}
	return "memory"
}

// Reset clears all static and in-memory RBAC state (intended for unit tests).
func (pm *PermissionManager) Reset() {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	pm.DB = nil
	pm.defined = make(map[string]PermissionObject)
	pm.resolver = nil
	pm.grantedOverride = nil
	pm.hasGrantOverride = false
	pm.unreadable = nil
	pm.warnedUnreadable = time.Time{}
	pm.memNextRoleID = 0
	pm.memRoles = make(map[int64]*memRole)
	pm.memRolePerms = make(map[int64][]string)
	pm.memNextGroupID = 0
	pm.memGroups = make(map[int64]*memGroup)
	pm.memGroupRoles = make(map[int64][]int64)
	pm.memGroupMembers = make(map[int64][]string)
	pm.memUserRoles = make(map[string][]int64)
	pm.memCustomPerms = make(map[string]PermissionObject)
}

// DefinePermission programmatically registers a named Permission Object for discovery in `/_lyn/admin`.
func (pm *PermissionManager) DefinePermission(key, label, category, description string) error {
	clean := lyn.NormalizePermissionKey(key)
	if clean == "" {
		return errors.New("permission key cannot be empty")
	}
	if strings.TrimSpace(label) == "" {
		label = HumanizePermissionKey(clean)
	}
	if strings.TrimSpace(category) == "" {
		category = PermissionCategoryOf(clean)
	}
	pm.mu.Lock()
	pm.defined[clean] = PermissionObject{
		Key:         clean,
		Label:       strings.TrimSpace(label),
		Category:    strings.TrimSpace(category),
		Description: strings.TrimSpace(description),
		Sources:     []PermissionSource{{Kind: "defined", Tag: "auth.DefinePermission()"}},
	}
	pm.mu.Unlock()
	return nil
}

// DefinedPermissions returns all programmatically defined Permission Objects.
func (pm *PermissionManager) DefinedPermissions() []PermissionObject {
	pm.mu.RLock()
	defer pm.mu.RUnlock()
	out := make([]PermissionObject, 0, len(pm.defined))
	for _, p := range pm.defined {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

// SetResolver installs a custom effective-permission resolver `func(*User) []string` (pass nil to clear).
func (pm *PermissionManager) SetResolver(fn func(*User) []string) {
	pm.mu.Lock()
	pm.resolver = fn
	pm.mu.Unlock()
}

// Grant sets an explicit in-memory permission override (useful for unit tests or scripts).
// Pass nil (or call ClearGrant) to restore normal DB/in-memory RBAC evaluation.
func (pm *PermissionManager) Grant(perms []string) {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	if perms == nil {
		pm.grantedOverride = nil
		pm.hasGrantOverride = false
		return
	}
	pm.grantedOverride = lyn.NormalizePermissionList(perms)
	pm.hasGrantOverride = true
}

// ClearGrant removes any active Grant override.
func (pm *PermissionManager) ClearGrant() {
	pm.Grant(nil)
}

// IsActive implements lyn.PermissionEvaluator.
func (pm *PermissionManager) IsActive() bool {
	pm.mu.RLock()
	active := pm.resolver != nil || pm.hasGrantOverride || len(pm.defined) > 0 || len(pm.memRoles) > 0 || len(pm.memCustomPerms) > 0
	pm.mu.RUnlock()
	if active || len(lyn.RegisteredPermissions()) > 0 {
		return true
	}
	if pm.ActiveDB() == nil {
		return false
	}
	there := false
	err := pm.asking(context.Background(), func(ctx context.Context) (err error) {
		there, err = pm.findTables(ctx)
		return err
	})
	if err != nil {
		pm.warnUnreadable(err)
	}
	return there
}

// IsAllowed implements lyn.PermissionEvaluator by evaluating key against the user in ctx.
func (pm *PermissionManager) IsAllowed(ctx context.Context, key string) bool {
	var u *User
	if r := lyn.Request(ctx); r != nil && pm.Auth != nil {
		u = pm.Auth.User(r)
	} else if pm.Auth != nil {
		u = pm.Auth.ImpersonatedUser()
	}
	return pm.Allowed(key, u)
}

// EffectivePermissions implements lyn.PermissionEvaluator for the user bound to ctx.
func (pm *PermissionManager) EffectivePermissions(ctx context.Context) []string {
	var u *User
	if r := lyn.Request(ctx); r != nil && pm.Auth != nil {
		u = pm.Auth.User(r)
	} else if pm.Auth != nil {
		u = pm.Auth.ImpersonatedUser()
	}
	return pm.EffectivePermissionsForUser(u)
}

// EnforcePermissions implements lyn.PermissionEnforcer for pages, endpoints, and RPC calls.
func (pm *PermissionManager) EnforcePermissions(_ http.ResponseWriter, r *http.Request, _ string, perms []lyn.PermissionMeta) error {
	var enforced []lyn.PermissionMeta
	for _, p := range perms {
		if p.Enforce && strings.TrimSpace(p.Key) != "" {
			enforced = append(enforced, p)
		}
	}
	if len(enforced) == 0 {
		return nil
	}
	pm.mu.RLock()
	hasOverride := pm.hasGrantOverride
	hasResolver := pm.resolver != nil
	pm.mu.RUnlock()

	var u *User
	if pm.Auth != nil {
		u = pm.Auth.User(r)
	}
	if u == nil && !hasOverride && !hasResolver {
		return lyn.NewRpcError("Authentication required", http.StatusUnauthorized)
	}
	held, err := pm.PermissionsOf(u)
	if err != nil {
		pm.warnUnreadable(err)
	}
	for _, p := range enforced {
		if !lyn.MatchPermissionList(held, p.Key) {
			if err != nil {
				return lyn.NewRpcError("Your permissions can't be read right now", http.StatusServiceUnavailable)
			}
			return lyn.NewRpcError(fmt.Sprintf("Forbidden: missing permission %q", p.Key), http.StatusForbidden)
		}
	}
	return nil
}

// Allowed reports whether user holds permission expr (supports OR `a|b` and wildcards `*`, `prefix.*`, `prefix:*`).
func (pm *PermissionManager) Allowed(expr string, user *User) bool {
	wanted := lyn.SplitPermissionKeys(expr)
	if len(wanted) == 0 {
		return false
	}
	effective := pm.EffectivePermissionsForUser(user)
	if len(effective) == 0 {
		return false
	}
	return lyn.MatchPermissionList(effective, expr)
}

// AllowedAll reports whether user holds ALL specified permission expressions.
func (pm *PermissionManager) AllowedAll(exprs []string, user *User) bool {
	if len(exprs) == 0 {
		return false
	}
	for _, e := range exprs {
		if !pm.Allowed(e, user) {
			return false
		}
	}
	return true
}

// EffectivePermissionsForUser computes the sorted list of effective permission keys granted to user. While the database
// can't be read they are only those that the account itself carries; once a minute the log says so.
func (pm *PermissionManager) EffectivePermissionsForUser(user *User) []string {
	perms, err := pm.PermissionsOf(user)
	if err != nil {
		pm.warnUnreadable(err)
	}
	return perms
}

// PermissionsOf is EffectivePermissionsForUser that says when the roles in the database can't be read: "no permissions"
// and "nobody knows" are two answers.
func (pm *PermissionManager) PermissionsOf(user *User) ([]string, error) {
	pm.mu.RLock()
	hasOverride := pm.hasGrantOverride
	override := append([]string(nil), pm.grantedOverride...)
	resolver := pm.resolver
	pm.mu.RUnlock()

	if hasOverride && user == nil {
		return override, nil
	}
	if resolver != nil {
		return lyn.NormalizePermissionList(resolver(user)), nil
	}
	if hasOverride {
		return override, nil
	}
	if user == nil {
		return nil, nil
	}

	var perms []string
	// User.Abilities and User.Extra["permissions"]
	for _, a := range user.Abilities {
		if k := lyn.NormalizePermissionKey(a); k != "" {
			perms = append(perms, k)
		}
	}
	if user.Extra != nil {
		if raw, ok := user.Extra["permissions"]; ok {
			switch v := raw.(type) {
			case []string:
				perms = append(perms, v...)
			case []any:
				for _, elem := range v {
					if s, ok := elem.(string); ok {
						perms = append(perms, s)
					}
				}
			}
		}
	}

	if conn := pm.ActiveDB(); conn != nil {
		held, err := pm.permissionsInDB(conn, user)
		return lyn.NormalizePermissionList(append(perms, held...)), err
	}
	pm.mu.RLock()
	for _, rid := range pm.userRoleIDsMemLocked(user) {
		perms = append(perms, pm.memRolePerms[rid]...)
	}
	pm.mu.RUnlock()
	return lyn.NormalizePermissionList(perms), nil
}

const (
	// unreadableAfter is how long a question about permissions may take: every page waits for it.
	unreadableAfter = 5 * time.Second
	// After a question that took longer than slowAnswer and failed, the next ones fail at once for retryAfter. A
	// database that refuses the connection says so at once, and is asked again by the next request.
	slowAnswer = 500 * time.Millisecond
	retryAfter = 5 * time.Second
	warnEvery  = time.Minute
)

// asking runs ask, a question to the database about permissions, within unreadableAfter.
func (pm *PermissionManager) asking(ctx context.Context, ask func(ctx context.Context) error) error {
	pm.mu.RLock()
	err, until := pm.unreadable, pm.unreadableUntil
	pm.mu.RUnlock()
	if err != nil && time.Now().Before(until) {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, unreadableAfter)
	defer cancel()
	start := time.Now()
	if err = ask(ctx); err != nil && time.Since(start) > slowAnswer {
		pm.mu.Lock()
		pm.unreadable, pm.unreadableUntil = err, time.Now().Add(retryAfter)
		pm.mu.Unlock()
	}
	return err
}

// warnUnreadable says in the log, once a minute, that visitors go without the permissions of their roles.
func (pm *PermissionManager) warnUnreadable(err error) {
	pm.mu.Lock()
	due := time.Since(pm.warnedUnreadable) >= warnEvery
	if due {
		pm.warnedUnreadable = time.Now()
	}
	pm.mu.Unlock()
	if due {
		log.Printf("lyn: the roles in the database can't be read, so visitors go without their permissions: %s", mask.Message(err.Error()))
	}
}

// permissionsInDB lists what the roles of user, its own and those of its groups, permit.
func (pm *PermissionManager) permissionsInDB(conn *db.Connection, user *User) (held []string, err error) {
	err = pm.asking(context.Background(), func(ctx context.Context) error {
		there, err := pm.findTables(ctx)
		if err != nil || !there {
			return err
		}
		roleIDs, err := pm.userRoleIDsDB(ctx, conn, user)
		if err != nil || len(roleIDs) == 0 {
			return err
		}
		vals := make([]any, len(roleIDs))
		for i, rid := range roleIDs {
			vals[i] = rid
		}
		rows, err := rbacRows(ctx, conn, TableRolePermissions, func(q *db.Query) *db.Query { return q.WhereIn("role_id", vals) })
		for _, row := range rows {
			held = append(held, fmt.Sprint(row["permission_key"]))
		}
		return err
	})
	return held, err
}

func (pm *PermissionManager) userRoleIDsMemLocked(user *User) []int64 {
	if user == nil {
		return nil
	}
	seen := make(map[int64]bool)
	var out []int64
	add := func(rid int64) {
		if rid > 0 && !seen[rid] {
			seen[rid] = true
			out = append(out, rid)
		}
	}
	uid := strings.TrimSpace(user.ID)
	if uid != "" {
		for gid, members := range pm.memGroupMembers {
			for _, m := range members {
				if m == uid {
					for _, rid := range pm.memGroupRoles[gid] {
						add(rid)
					}
					break
				}
			}
		}
		for _, rid := range pm.memUserRoles[uid] {
			add(rid)
		}
	}
	slug := strings.ToLower(strings.TrimSpace(user.Role))
	if slug != "" {
		for _, r := range pm.memRoles {
			if strings.EqualFold(r.Slug, slug) {
				add(r.ID)
			}
		}
	}
	return out
}

func (pm *PermissionManager) userRoleIDsDB(ctx context.Context, conn *db.Connection, user *User) ([]int64, error) {
	if user == nil {
		return nil, nil
	}
	var linked []any
	if uid := strings.TrimSpace(user.ID); uid != "" {
		members, err := rbacRows(ctx, conn, TableUserGroupMembers, func(q *db.Query) *db.Query { return q.WhereEq("user_id", uid) })
		if err != nil {
			return nil, err
		}
		groups, err := existingRbac(ctx, conn, TableUserGroups, columnIDs(members, "group_id"))
		if err != nil {
			return nil, err
		}
		if len(groups) > 0 {
			roles, err := rbacRows(ctx, conn, TableGroupRoles, func(q *db.Query) *db.Query { return q.WhereIn("group_id", groups) })
			if err != nil {
				return nil, err
			}
			linked = columnIDs(roles, "role_id")
		}
		own, err := rbacRows(ctx, conn, TableUserRoles, func(q *db.Query) *db.Query { return q.WhereEq("user_id", uid) })
		if err != nil {
			return nil, err
		}
		linked = append(linked, columnIDs(own, "role_id")...)
	}
	existing, err := existingRbac(ctx, conn, TableRoles, linked)
	if err != nil {
		return nil, err
	}
	var out []int64
	for _, rid := range existing {
		out = append(out, rid.(int64))
	}
	if slug := strings.ToLower(strings.TrimSpace(user.Role)); slug != "" {
		rows, err := rbacRows(ctx, conn, TableRoles, func(q *db.Query) *db.Query { return q.WhereEq("slug", slug).Limit(1) })
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			out = append(out, toInt64(row["id"]))
		}
	}
	return uniqueInt64s(out), nil
}

// columnIDs is the ids above 0 that column has in rows.
func columnIDs(rows []map[string]any, column string) []any {
	var out []any
	for _, row := range rows {
		if id := toInt64(row[column]); id > 0 {
			out = append(out, id)
		}
	}
	return out
}

// rbacLinks is every row of one of the RBAC tables: none when only that table is missing (an app may have made just the
// roles and their permissions).
func rbacLinks(ctx context.Context, conn *db.Connection, table string) ([]map[string]any, error) {
	return rbacRows(ctx, conn, table, func(q *db.Query) *db.Query { return q })
}

// rbacRows is rbacLinks for the rows that where asks for.
func rbacRows(ctx context.Context, conn *db.Connection, table string, where func(*db.Query) *db.Query) ([]map[string]any, error) {
	rows, err := where(conn.Table(table)).Get(ctx)
	if err == nil {
		return rows, nil
	}
	if tables, listErr := conn.Tables(ctx); listErr != nil || slices.Contains(tables, table) {
		return nil, err
	}
	return nil, nil
}

// existingRbac is those of ids that table, the roles or the groups, has: a row that points to one that doesn't exist
// (left by a version that stored any id, or by somebody's SQL) gives nobody a permission.
func existingRbac(ctx context.Context, conn *db.Connection, table string, ids []any) ([]any, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := rbacRows(ctx, conn, table, func(q *db.Query) *db.Query { return q.WhereIn("id", ids) })
	return columnIDs(rows, "id"), err
}

// -----------------------------------------------------------------------------
// Database Schema Management (7 RBAC Tables)

// HasTables reports whether the core RBAC tables exist on the active database connection.
func (pm *PermissionManager) HasTables(ctx context.Context) bool {
	there, _ := pm.findTables(ctx)
	return there
}

// findTables is HasTables that says when the database didn't answer.
func (pm *PermissionManager) findTables(ctx context.Context) (bool, error) {
	conn := pm.ActiveDB()
	if conn == nil {
		return false, nil
	}
	tables, err := conn.Tables(ctx)
	if err != nil {
		return false, err
	}
	hasRoles, hasRolePerms := false, false
	for _, t := range tables {
		if t == TableRoles {
			hasRoles = true
		} else if t == TableRolePermissions {
			hasRolePerms = true
		}
	}
	return hasRoles && hasRolePerms, nil
}

// rbacBool is v as conn's boolean columns take it: PostgreSQL has a type of its own, for the others it is a number.
func rbacBool(conn *db.Connection, v bool) any {
	switch {
	case conn.Dialect == db.DialectPostgres:
		return v
	case v:
		return 1
	}
	return 0
}

// EnsureTables creates all 7 RBAC database tables idempotently when a DB is attached.
// When no DB is attached, it is a no-op because the in-memory store is ready immediately.
func (pm *PermissionManager) EnsureTables(ctx context.Context) error {
	conn := pm.ActiveDB()
	if conn == nil {
		return nil
	}
	// Looked for each time: the file of the database may have been replaced. And CREATE TABLE IF NOT EXISTS is refused to a
	// database user without that right even when the table is there.
	have, err := conn.Tables(ctx)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(rbacTables, func(table string) bool { return !slices.Contains(have, table) }) {
		return nil
	}

	if err := conn.CreateTable(ctx, TablePermissionObjects, func(t *db.TableBlueprint) {
		t.ID()
		t.String("perm_key", 190).SetUnique()
		t.String("label", 190).SetDefault("''")
		t.String("category", 120).SetDefault("'General'")
		t.Text("description").SetNullable()
		t.Boolean("is_custom").SetDefault(fmt.Sprint(rbacBool(conn, true)))
		t.Timestamps()
	}); err != nil {
		return err
	}

	if err := conn.CreateTable(ctx, TableRoles, func(t *db.TableBlueprint) {
		t.ID()
		t.String("slug", 120).SetUnique()
		t.String("name", 160)
		t.Text("description").SetNullable()
		t.Boolean("is_system").SetDefault(fmt.Sprint(rbacBool(conn, false)))
		t.Timestamps()
	}); err != nil {
		return err
	}

	if err := conn.CreateTable(ctx, TableRolePermissions, func(t *db.TableBlueprint) {
		t.ID()
		t.BigInteger("role_id")
		t.String("permission_key", 190)
		t.Index("role_id", "permission_key")
	}); err != nil {
		return err
	}

	if err := conn.CreateTable(ctx, TableUserGroups, func(t *db.TableBlueprint) {
		t.ID()
		t.String("slug", 120).SetUnique()
		t.String("name", 160)
		t.Text("description").SetNullable()
		t.Timestamps()
	}); err != nil {
		return err
	}

	if err := conn.CreateTable(ctx, TableUserGroupMembers, func(t *db.TableBlueprint) {
		t.ID()
		t.BigInteger("group_id")
		t.String("user_id", 120)
		t.Index("group_id", "user_id")
	}); err != nil {
		return err
	}

	if err := conn.CreateTable(ctx, TableGroupRoles, func(t *db.TableBlueprint) {
		t.ID()
		t.BigInteger("group_id")
		t.BigInteger("role_id")
		t.Index("group_id", "role_id")
	}); err != nil {
		return err
	}

	if err := conn.CreateTable(ctx, TableUserRoles, func(t *db.TableBlueprint) {
		t.ID()
		t.String("user_id", 120)
		t.BigInteger("role_id")
		t.Index("user_id", "role_id")
	}); err != nil {
		return err
	}
	return nil
}

// -----------------------------------------------------------------------------
// Static Discovery of Permission Objects Across `.lyng` and `.go` Project Files

var (
	reValidPermKey    = regexp.MustCompile(`^[a-z0-9][a-z0-9._:*-]{0,188}$`)
	reJsxPermAttr     = regexp.MustCompile(`<([A-Za-z][A-Za-z0-9_.:-]*)\b[^>]*?\bpermission\s*=\s*(?:"([^"]+)"|'([^']+)')`)
	reIsAllowedCall   = regexp.MustCompile(`(?:\b(?:isAllowed|is_allowed)|(?:lyn|auth)\.(?:IsAllowed|PermissionsAllowed)|Permissions\.Allowed)\s*\(\s*(?:"([^"]+)"|'([^']+)')`)
	reLynPermDir      = regexp.MustCompile(`(?m)^\s*//\s*lyn:permission\s+(.+)$`)
	reDefinePermCall  = regexp.MustCompile(`\bDefinePermission\s*\(\s*"([^"]+)"(?:\s*,\s*"([^"]*)")?(?:\s*,\s*"([^"]*)")?(?:\s*,\s*"([^"]*)")?`)
	reGoFuncDeclLine  = regexp.MustCompile(`(?m)^func\s+(?:\([^)]*\)\s*)?([A-Za-z_][A-Za-z0-9_]*)\s*\(`)
	reJsxReturnMarker = regexp.MustCompile(`return\s*\(?\s*<`)
)

// namedPermission is a permission that a source file names.
type namedPermission struct {
	key                          string
	src                          PermissionSource
	label, category, description string
}

// namedIn lists the permissions in the source files below absRoot. In production, where they don't change while the app
// runs, it reads them once and not for every request of the Admin Console.
func (pm *PermissionManager) namedIn(absRoot string) []namedPermission {
	if !lyn.IsProduction() {
		return scanPermissions(absRoot)
	}
	pm.scanMu.Lock()
	defer pm.scanMu.Unlock()
	found, ok := pm.scanned[absRoot]
	if !ok {
		if pm.scanned == nil {
			pm.scanned = map[string][]namedPermission{}
		}
		found = scanPermissions(absRoot)
		pm.scanned[absRoot] = found
	}
	return found
}

func scanPermissions(absRoot string) (found []namedPermission) {
	add := func(key string, src PermissionSource, label, category, description string) {
		found = append(found, namedPermission{key, src, label, category, description})
	}
	_ = filepath.WalkDir(absRoot, func(p string, entry fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if entry.IsDir() {
			name := entry.Name()
			if p != absRoot && (strings.HasPrefix(name, ".") || name == "node_modules" || name == "vendor" || name == "dist" || name == "testdata") {
				return filepath.SkipDir
			}
			return nil
		}
		name := entry.Name()
		isLyng := source.Is(name)
		isGo := strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go") && !source.IsGenerated(name)
		if !isLyng && !isGo {
			return nil
		}
		rawBytes, rerr := os.ReadFile(p)
		if rerr != nil || len(rawBytes) == 0 {
			return nil
		}
		code := string(rawBytes)
		rel, _ := filepath.Rel(absRoot, p)
		rel = filepath.ToSlash(rel)
		fnMap := mapGoFuncLines(code)

		// 1a. JSX element / component tag: <div permission="key"> or <Comp permission="key" />
		if isLyng {
			for _, loc := range reJsxPermAttr.FindAllStringSubmatchIndex(code, -1) {
				offset := loc[0]
				line := 1 + strings.Count(code[:offset], "\n")
				tag := code[loc[2]:loc[3]]
				val := ""
				if loc[4] >= 0 {
					val = code[loc[4]:loc[5]]
				} else if loc[6] >= 0 {
					val = code[loc[6]:loc[7]]
				}
				isComp := len(tag) > 0 && (unicode.IsUpper(rune(tag[0])) || strings.Contains(tag, "."))
				kind := "jsx_tag"
				if isComp {
					kind = "jsx_component"
				}
				add(val, PermissionSource{
					Kind:      kind,
					Tag:       "<" + tag + " permission>",
					Component: enclosingFuncAtLine(fnMap, line),
					File:      rel,
					Line:      line,
				}, "", "", "")
			}
		}

		// 1b. isAllowed("key") / is_allowed("key") / lyn.IsAllowed("key") / auth.IsAllowed("key")
		for _, loc := range reIsAllowedCall.FindAllStringSubmatchIndex(code, -1) {
			offset := loc[0]
			full := code[loc[0]:loc[1]]
			line := 1 + strings.Count(code[:offset], "\n")
			val := ""
			if loc[2] >= 0 {
				val = code[loc[2]:loc[3]]
			} else if loc[4] >= 0 {
				val = code[loc[4]:loc[5]]
			}
			kind := "component_body"
			if isLyng && isInsideJSXReturn(code, offset) {
				kind = "jsx_flow"
			}
			tag := "isAllowed()"
			switch {
			case strings.Contains(full, "is_allowed"):
				tag = "is_allowed()"
			case strings.Contains(full, "lyn.IsAllowed"):
				tag = "lyn.IsAllowed()"
			case strings.Contains(full, "auth.IsAllowed"):
				tag = "auth.IsAllowed()"
			case strings.Contains(full, "PermissionsAllowed"):
				tag = "auth.PermissionsAllowed()"
			}
			add(val, PermissionSource{
				Kind:      kind,
				Tag:       tag,
				Component: enclosingFuncAtLine(fnMap, line),
				File:      rel,
				Line:      line,
			}, "", "", "")
		}

		// 1c. //lyn:permission key [label="..." group="..." description="..."]
		for _, loc := range reLynPermDir.FindAllStringSubmatchIndex(code, -1) {
			offset := loc[0]
			line := 1 + strings.Count(code[:offset], "\n")
			rest := strings.TrimSpace(code[loc[2]:loc[3]])
			meta := parsePermissionDirectiveLine(rest)
			if meta.Key == "" {
				continue
			}
			nextFn := nextFuncAfterLine(fnMap, line)
			kind := "function_attr"
			if len(nextFn) > 0 && unicode.IsUpper(rune(nextFn[0])) {
				kind = "component_attr"
			}
			add(meta.Key, PermissionSource{
				Kind:      kind,
				Tag:       "//lyn:permission",
				Component: nextFn,
				File:      rel,
				Line:      line,
			}, meta.Label, meta.Group, meta.Description)
		}

		// 1d. Static DefinePermission("key", "label", "category", "desc") calls
		for _, loc := range reDefinePermCall.FindAllStringSubmatchIndex(code, -1) {
			offset := loc[0]
			line := 1 + strings.Count(code[:offset], "\n")
			key := code[loc[2]:loc[3]]
			lbl, cat, desc := "", "", ""
			if loc[4] >= 0 {
				lbl = code[loc[4]:loc[5]]
			}
			if loc[6] >= 0 {
				cat = code[loc[6]:loc[7]]
			}
			if loc[8] >= 0 {
				desc = code[loc[8]:loc[9]]
			}
			add(key, PermissionSource{
				Kind: "defined",
				Tag:  "DefinePermission()",
				File: rel,
				Line: line,
			}, lbl, cat, desc)
		}
		return nil
	})
	return found
}

// DiscoverInDir scans all `.lyng` and `.go` source files under rootDir, plus compiled
// `//lyn:permission` registrations, `DefinePermission()` calls, and DB/in-memory custom permissions.
func (pm *PermissionManager) DiscoverInDir(ctx context.Context, rootDir string) []PermissionObject {
	catalog := make(map[string]*PermissionObject)

	add := func(key string, src PermissionSource, label, category, description string, isCustom bool) {
		for _, single := range lyn.SplitPermissionKeys(key) {
			entry, exists := catalog[single]
			if !exists {
				lbl := strings.TrimSpace(label)
				if lbl == "" {
					lbl = HumanizePermissionKey(single)
				}
				cat := strings.TrimSpace(category)
				if cat == "" {
					cat = PermissionCategoryOf(single)
				}
				entry = &PermissionObject{
					Key:         single,
					Label:       lbl,
					Category:    cat,
					Description: strings.TrimSpace(description),
					IsCustom:    isCustom,
					Sources:     []PermissionSource{},
				}
				catalog[single] = entry
			} else {
				if strings.TrimSpace(label) != "" && entry.Label == HumanizePermissionKey(single) {
					entry.Label = strings.TrimSpace(label)
				}
				if strings.TrimSpace(category) != "" && entry.Category == PermissionCategoryOf(single) {
					entry.Category = strings.TrimSpace(category)
				}
				if strings.TrimSpace(description) != "" && entry.Description == "" {
					entry.Description = strings.TrimSpace(description)
				}
				if isCustom {
					entry.IsCustom = true
				}
			}
			sig, _ := json.Marshal(src)
			dup := false
			for _, ex := range entry.Sources {
				exSig, _ := json.Marshal(ex)
				if string(exSig) == string(sig) {
					dup = true
					break
				}
			}
			if !dup {
				entry.Sources = append(entry.Sources, src)
			}
		}
	}

	// 1. Static source scan of `.lyng` and `.go` files in rootDir
	if strings.TrimSpace(rootDir) != "" {
		if absRoot, err := filepath.Abs(rootDir); err == nil {
			for _, p := range pm.namedIn(absRoot) {
				add(p.key, p.src, p.label, p.category, p.description, false)
			}
		}
	}

	// 2. Compiled `//lyn:permission` registrations from init()
	for _, meta := range lyn.RegisteredPermissions() {
		kind := meta.Kind
		if kind == "" {
			kind = "component_attr"
		}
		add(meta.Key, PermissionSource{
			Kind:      kind,
			Tag:       "//lyn:permission",
			Component: meta.Component,
			File:      meta.SourceFile,
		}, meta.Label, meta.Group, meta.Description, false)
	}

	// 3. Programmatic DefinePermission() calls
	pm.mu.RLock()
	for _, def := range pm.defined {
		add(def.Key, PermissionSource{Kind: "defined", Tag: "auth.DefinePermission()"}, def.Label, def.Category, def.Description, false)
	}
	pm.mu.RUnlock()

	// 4. Custom permissions from DB or in-memory store
	if customList, err := pm.ListCustomPermissions(ctx); err == nil {
		for _, cp := range customList {
			add(cp.Key, PermissionSource{Kind: "custom", Tag: "Admin Custom"}, cp.Label, cp.Category, cp.Description, true)
		}
	}

	out := make([]PermissionObject, 0, len(catalog))
	for _, item := range catalog {
		out = append(out, *item)
	}
	sort.Slice(out, func(i, j int) bool {
		ci, cj := strings.ToLower(out[i].Category), strings.ToLower(out[j].Category)
		if ci != cj {
			return ci < cj
		}
		return strings.ToLower(out[i].Key) < strings.ToLower(out[j].Key)
	})
	return out
}

// -----------------------------------------------------------------------------
// CRUD: Custom Permission Objects, Roles, User Groups, User Roles, Inspector

// SaveCustomPermission creates or updates a custom Permission Object.
func (pm *PermissionManager) SaveCustomPermission(ctx context.Context, key, label, category, description string) (*PermissionObject, error) {
	clean := lyn.NormalizePermissionKey(key)
	if clean == "" || !reValidPermKey.MatchString(clean) {
		return nil, fmt.Errorf("invalid permission key %q: use lowercase letters, numbers, dots, colons, underscores, or hyphens (e.g. 'tasks.delete')", key)
	}
	finalLabel := strings.TrimSpace(label)
	if finalLabel == "" {
		finalLabel = HumanizePermissionKey(clean)
	}
	finalCat := strings.TrimSpace(category)
	if finalCat == "" {
		finalCat = PermissionCategoryOf(clean)
	}
	finalDesc := strings.TrimSpace(description)

	obj := PermissionObject{
		Key:         clean,
		Label:       finalLabel,
		Category:    finalCat,
		Description: finalDesc,
		IsCustom:    true,
		Sources:     []PermissionSource{{Kind: "custom", Tag: "Admin Custom"}},
	}

	if conn := pm.ActiveDB(); conn != nil {
		if err := pm.EnsureTables(ctx); err != nil {
			return nil, err
		}
		now := time.Now().UTC().Format("2006-01-02 15:04:05")
		existing, err := conn.Table(TablePermissionObjects).WhereEq("perm_key", clean).First(ctx)
		if err != nil {
			return nil, err
		}
		if existing != nil {
			_, err = conn.Table(TablePermissionObjects).WhereEq("id", toInt64(existing["id"])).Update(ctx, map[string]any{
				"label":       finalLabel,
				"category":    finalCat,
				"description": finalDesc,
				"updated_at":  now,
			})
		} else {
			_, err = conn.Table(TablePermissionObjects).Insert(ctx, map[string]any{
				"perm_key":    clean,
				"label":       finalLabel,
				"category":    finalCat,
				"description": finalDesc,
				"is_custom":   rbacBool(conn, true),
				"created_at":  now,
			})
		}
		if err != nil {
			return nil, err
		}
		return &obj, nil
	}

	pm.mu.Lock()
	pm.memCustomPerms[clean] = obj
	pm.mu.Unlock()
	return &obj, nil
}

// DeleteCustomPermission removes a custom Permission Object and detaches it from roles.
func (pm *PermissionManager) DeleteCustomPermission(ctx context.Context, key string) (bool, error) {
	clean := lyn.NormalizePermissionKey(key)
	if clean == "" {
		return false, nil
	}
	if conn := pm.ActiveDB(); conn != nil {
		if err := pm.EnsureTables(ctx); err != nil {
			return false, err
		}
		res, err := conn.Table(TablePermissionObjects).WhereEq("perm_key", clean).Delete(ctx)
		if err != nil {
			return false, err
		}
		_, _ = conn.Table(TableRolePermissions).WhereEq("permission_key", clean).Delete(ctx)
		n, _ := res.RowsAffected()
		return n > 0, nil
	}

	pm.mu.Lock()
	defer pm.mu.Unlock()
	_, existed := pm.memCustomPerms[clean]
	delete(pm.memCustomPerms, clean)
	for rid, plist := range pm.memRolePerms {
		kept := plist[:0]
		for _, p := range plist {
			if p != clean {
				kept = append(kept, p)
			}
		}
		pm.memRolePerms[rid] = kept
	}
	return existed, nil
}

// ListCustomPermissions lists all custom Permission Objects from DB or memory.
func (pm *PermissionManager) ListCustomPermissions(ctx context.Context) ([]PermissionObject, error) {
	if conn := pm.ActiveDB(); conn != nil {
		if there, err := pm.findTables(ctx); !there {
			return nil, err
		}
		rows, err := conn.Table(TablePermissionObjects).OrderBy("perm_key", "asc").Get(ctx)
		if err != nil {
			return nil, err
		}
		out := make([]PermissionObject, 0, len(rows))
		for _, row := range rows {
			k := lyn.NormalizePermissionKey(strField(row["perm_key"]))
			if k == "" {
				continue
			}
			out = append(out, PermissionObject{
				Key:         k,
				Label:       strField(row["label"]),
				Category:    strField(row["category"]),
				Description: strField(row["description"]),
				IsCustom:    toBool(row["is_custom"], true),
				Sources:     []PermissionSource{{Kind: "custom", Tag: "Admin Custom"}},
			})
		}
		return out, nil
	}

	pm.mu.RLock()
	defer pm.mu.RUnlock()
	out := make([]PermissionObject, 0, len(pm.memCustomPerms))
	for _, obj := range pm.memCustomPerms {
		out = append(out, obj)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}

// ListRoles returns all Roles along with their granular permissions and assigned group counts.
func (pm *PermissionManager) ListRoles(ctx context.Context) ([]Role, error) {
	if conn := pm.ActiveDB(); conn != nil {
		if there, err := pm.findTables(ctx); !there {
			return []Role{}, err
		}
		roles, err := conn.Table(TableRoles).OrderBy("name", "asc").Get(ctx)
		if err != nil {
			return nil, err
		}
		// Without one of these the lists would look complete, and saving what they show would take the rest away
		rpRows, err := rbacLinks(ctx, conn, TableRolePermissions)
		if err != nil {
			return nil, err
		}
		grRows, err := rbacLinks(ctx, conn, TableGroupRoles)
		if err != nil {
			return nil, err
		}
		groupRows, err := rbacLinks(ctx, conn, TableUserGroups)
		if err != nil {
			return nil, err
		}
		groups := make(map[int64]bool, len(groupRows))
		for _, g := range groupRows {
			groups[toInt64(g["id"])] = true
		}

		permsByRole := make(map[int64][]string)
		for _, rp := range rpRows {
			rid := toInt64(rp["role_id"])
			permsByRole[rid] = append(permsByRole[rid], strField(rp["permission_key"]))
		}
		groupsByRole := make(map[int64][]int64)
		for _, gr := range grRows {
			rid := toInt64(gr["role_id"])
			if gid := toInt64(gr["group_id"]); groups[gid] {
				groupsByRole[rid] = append(groupsByRole[rid], gid)
			}
		}

		out := make([]Role, 0, len(roles))
		for _, r := range roles {
			rid := toInt64(r["id"])
			perms := lyn.NormalizePermissionList(permsByRole[rid])
			gids := uniqueInt64s(groupsByRole[rid])
			out = append(out, Role{
				ID:              rid,
				Slug:            strField(r["slug"]),
				Name:            strField(r["name"]),
				Description:     strField(r["description"]),
				IsSystem:        toBool(r["is_system"], false),
				Permissions:     perms,
				PermissionCount: len(perms),
				GroupIDs:        gids,
				GroupCount:      len(gids),
			})
		}
		return out, nil
	}

	pm.mu.RLock()
	defer pm.mu.RUnlock()
	groupsByRole := make(map[int64][]int64)
	for gid, rids := range pm.memGroupRoles {
		for _, rid := range rids {
			groupsByRole[rid] = append(groupsByRole[rid], gid)
		}
	}
	out := make([]Role, 0, len(pm.memRoles))
	for _, r := range pm.memRoles {
		perms := lyn.NormalizePermissionList(pm.memRolePerms[r.ID])
		gids := uniqueInt64s(groupsByRole[r.ID])
		out = append(out, Role{
			ID:              r.ID,
			Slug:            r.Slug,
			Name:            r.Name,
			Description:     r.Description,
			IsSystem:        r.IsSystem,
			Permissions:     perms,
			PermissionCount: len(perms),
			GroupIDs:        gids,
			GroupCount:      len(gids),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out, nil
}

// GetRole returns a single Role by ID, or nil if not found.
func (pm *PermissionManager) GetRole(ctx context.Context, id int64) (*Role, error) {
	roles, err := pm.ListRoles(ctx)
	if err != nil {
		return nil, err
	}
	for i := range roles {
		if roles[i].ID == id {
			r := roles[i]
			return &r, nil
		}
	}
	return nil, nil
}

// CreateRole creates a new Role with optional granular Permission Object keys.
func (pm *PermissionManager) CreateRole(ctx context.Context, name, slug, description string, permissions []string, isSystem ...bool) (*Role, error) {
	cleanName := strings.TrimSpace(name)
	if cleanName == "" {
		return nil, errors.New("role name is required")
	}
	cleanSlug := slugifyPerm(slug)
	if strings.TrimSpace(slug) == "" {
		cleanSlug = slugifyPerm(cleanName)
	}
	sys := len(isSystem) > 0 && isSystem[0]
	normPerms := lyn.NormalizePermissionList(permissions)

	if conn := pm.ActiveDB(); conn != nil {
		if err := pm.EnsureTables(ctx); err != nil {
			return nil, err
		}
		var id int64
		err := rbacChange(ctx, conn, func(ctx context.Context) error {
			if existing, _ := conn.Table(TableRoles).WhereEq("slug", cleanSlug).First(ctx); existing != nil {
				return fmt.Errorf("role slug %q already exists", cleanSlug)
			}
			res, err := conn.Table(TableRoles).Insert(ctx, map[string]any{
				"slug":        cleanSlug,
				"name":        cleanName,
				"description": strings.TrimSpace(description),
				"is_system":   rbacBool(conn, sys),
				"created_at":  time.Now().UTC().Format("2006-01-02 15:04:05"),
			})
			if err != nil {
				return err
			}
			if id, _ = res.LastInsertId(); id <= 0 {
				if row, _ := conn.Table(TableRoles).WhereEq("slug", cleanSlug).First(ctx); row != nil {
					id = toInt64(row["id"])
				}
			}
			if id <= 0 {
				return errors.New("the new role has no id")
			}
			// What is left from before under this id was never decided for this role
			for _, links := range []string{TableGroupRoles, TableUserRoles} {
				if _, err := conn.Table(links).WhereEq("role_id", id).Delete(ctx); err != nil {
					return err
				}
			}
			return replaceRbacLinks(ctx, conn, TableRolePermissions, "role_id", id, "permission_key", normPerms)
		})
		if err != nil {
			return nil, err
		}
		if r, err := pm.GetRole(ctx, id); err == nil && r != nil {
			return r, nil
		}
		return &Role{
			ID: id, Slug: cleanSlug, Name: cleanName, Description: strings.TrimSpace(description),
			IsSystem: sys, Permissions: normPerms, PermissionCount: len(normPerms), GroupIDs: []int64{},
		}, nil
	}

	pm.mu.Lock()
	for _, r := range pm.memRoles {
		if strings.EqualFold(r.Slug, cleanSlug) {
			pm.mu.Unlock()
			return nil, fmt.Errorf("role slug %q already exists", cleanSlug)
		}
	}
	pm.memNextRoleID++
	id := pm.memNextRoleID
	pm.memRoles[id] = &memRole{
		ID:          id,
		Slug:        cleanSlug,
		Name:        cleanName,
		Description: strings.TrimSpace(description),
		IsSystem:    sys,
	}
	pm.memRolePerms[id] = normPerms
	pm.mu.Unlock()
	return pm.GetRole(ctx, id)
}

// UpdateRole updates a Role's metadata and (when permissions != nil) replaces its permission keys.
func (pm *PermissionManager) UpdateRole(ctx context.Context, id int64, name, description string, permissions []string, slug string) (*Role, error) {
	cleanName := strings.TrimSpace(name)
	if cleanName == "" {
		return nil, errors.New("role name is required")
	}

	if conn := pm.ActiveDB(); conn != nil {
		if err := pm.EnsureTables(ctx); err != nil {
			return nil, err
		}
		err := rbacChange(ctx, conn, func(ctx context.Context) error {
			if err := findRbac(ctx, conn, TableRoles, id); err != nil {
				return err
			}
			upd := map[string]any{
				"name":        cleanName,
				"description": strings.TrimSpace(description),
				"updated_at":  time.Now().UTC().Format("2006-01-02 15:04:05"),
			}
			if strings.TrimSpace(slug) != "" {
				cleanSlug := slugifyPerm(slug)
				if clash, _ := conn.Table(TableRoles).WhereEq("slug", cleanSlug).First(ctx); clash != nil && toInt64(clash["id"]) != id {
					return fmt.Errorf("role slug %q is already in use", cleanSlug)
				}
				upd["slug"] = cleanSlug
			}
			if _, err := conn.Table(TableRoles).WhereEq("id", id).Update(ctx, upd); err != nil {
				return err
			}
			if permissions == nil {
				return nil
			}
			return replaceRbacLinks(ctx, conn, TableRolePermissions, "role_id", id, "permission_key", lyn.NormalizePermissionList(permissions))
		})
		if err != nil {
			return nil, err
		}
		return pm.GetRole(ctx, id)
	}

	pm.mu.Lock()
	r, ok := pm.memRoles[id]
	if !ok {
		pm.mu.Unlock()
		return nil, rbacNotFound(TableRoles, id)
	}
	if strings.TrimSpace(slug) != "" {
		cleanSlug := slugifyPerm(slug)
		for otherID, other := range pm.memRoles {
			if otherID != id && strings.EqualFold(other.Slug, cleanSlug) {
				pm.mu.Unlock()
				return nil, fmt.Errorf("role slug %q is already in use", cleanSlug)
			}
		}
		r.Slug = cleanSlug
	}
	r.Name = cleanName
	r.Description = strings.TrimSpace(description)
	if permissions != nil {
		pm.memRolePerms[id] = lyn.NormalizePermissionList(permissions)
	}
	pm.mu.Unlock()
	return pm.GetRole(ctx, id)
}

// SetRolePermissions replaces all permission keys assigned to a Role.
func (pm *PermissionManager) SetRolePermissions(ctx context.Context, roleID int64, permissionKeys []string) ([]string, error) {
	clean := lyn.NormalizePermissionList(permissionKeys)
	if conn := pm.ActiveDB(); conn != nil {
		if err := pm.EnsureTables(ctx); err != nil {
			return nil, err
		}
		err := rbacChange(ctx, conn, func(ctx context.Context) error {
			if err := findRbac(ctx, conn, TableRoles, roleID); err != nil {
				return err
			}
			return replaceRbacLinks(ctx, conn, TableRolePermissions, "role_id", roleID, "permission_key", clean)
		})
		if err != nil {
			return nil, err
		}
		return clean, nil
	}

	pm.mu.Lock()
	defer pm.mu.Unlock()
	if pm.memRoles[roleID] == nil {
		return nil, rbacNotFound(TableRoles, roleID)
	}
	pm.memRolePerms[roleID] = clean
	return clean, nil
}

// DeleteRole removes a Role and cleans up its role-permission, group-role, and user-role assignments.
func (pm *PermissionManager) DeleteRole(ctx context.Context, id int64) (bool, error) {
	if conn := pm.ActiveDB(); conn != nil {
		if err := pm.EnsureTables(ctx); err != nil {
			return false, err
		}
		return deleteRbac(ctx, conn, TableRoles, id, [][2]string{{TableRolePermissions, "role_id"}, {TableGroupRoles, "role_id"}, {TableUserRoles, "role_id"}})
	}

	pm.mu.Lock()
	defer pm.mu.Unlock()
	_, existed := pm.memRoles[id]
	delete(pm.memRoles, id)
	delete(pm.memRolePerms, id)
	for gid, rids := range pm.memGroupRoles {
		pm.memGroupRoles[gid] = removeInt64(rids, id)
	}
	for uid, rids := range pm.memUserRoles {
		pm.memUserRoles[uid] = removeInt64(rids, id)
	}
	return existed, nil
}

// -----------------------------------------------------------------------------
// Changes of roles, groups and who has them. An id that doesn't exist is refused and never stored: the role that gets
// that id later would go to the group or user without anybody having decided it. Rows of before that rule aren't listed,
// count for nothing, and go when a new role or group gets their id.

// rbacChange runs one change, with what it checks first, in one transaction.
func rbacChange(ctx context.Context, conn *db.Connection, fn func(ctx context.Context) error) error {
	return conn.TransactionWithOptions(ctx, db.TxOptions{Immediate: true}, fn)
}

func rbacNotFound(table string, id int64) error {
	if table == TableRoles {
		return fmt.Errorf("Role #%d not found.", id) //nolint:staticcheck // the text every Lyn port answers
	}
	return fmt.Errorf("User group #%d not found.", id) //nolint:staticcheck
}

// findRbac refuses ids that table, the roles or the groups, doesn't have, and keeps the others from being deleted
// until the transaction ends.
func findRbac(ctx context.Context, conn *db.Connection, table string, ids ...int64) error {
	ids = slices.Clone(ids)
	slices.Sort(ids) // (two changes that lock the same rows in another order would wait for each other)
	for _, id := range ids {
		row, err := conn.Table(table).WhereEq("id", id).LockForUpdate().First(ctx)
		if err != nil {
			return err
		}
		if row == nil {
			return rbacNotFound(table, id)
		}
	}
	return nil
}

// replaceRbacLinks makes values the only ones that table has for owner.
func replaceRbacLinks[O, V int64 | string](ctx context.Context, conn *db.Connection, table, ownerColumn string, owner O, column string, values []V) error {
	if _, err := conn.Table(table).WhereEq(ownerColumn, owner).Delete(ctx); err != nil {
		return err
	}
	for _, v := range values {
		if _, err := conn.Table(table).Insert(ctx, map[string]any{ownerColumn: owner, column: v}); err != nil {
			return err
		}
	}
	return nil
}

// deleteRbac deletes a role or group and what points to it (links: table and column), and reports whether it was there.
func deleteRbac(ctx context.Context, conn *db.Connection, table string, id int64, links [][2]string) (deleted bool, err error) {
	err = rbacChange(ctx, conn, func(ctx context.Context) error {
		res, err := conn.Table(table).WhereEq("id", id).Delete(ctx)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		deleted = n > 0
		for _, link := range links {
			if _, err := conn.Table(link[0]).WhereEq(link[1], id).Delete(ctx); err != nil {
				return err
			}
		}
		return nil
	})
	return deleted && err == nil, err
}

// memRolesExistLocked is findRbac for the roles kept in memory.
func (pm *PermissionManager) memRolesExistLocked(ids []int64) error {
	for _, id := range ids {
		if pm.memRoles[id] == nil {
			return rbacNotFound(TableRoles, id)
		}
	}
	return nil
}

// ListUserGroups returns all User Groups along with assigned Roles, Members, and Effective Permissions.
func (pm *PermissionManager) ListUserGroups(ctx context.Context) ([]UserGroup, error) {
	roles, err := pm.ListRoles(ctx)
	if err != nil {
		return nil, err
	}
	rolesByID := make(map[int64]Role, len(roles))
	for _, r := range roles {
		rolesByID[r.ID] = r
	}

	buildGroup := func(id int64, slug, name, desc string, rids []int64, mids []string) UserGroup {
		uRids := uniqueInt64s(rids)
		uMids := uniqueStrings(mids)
		roleObjs := make([]RoleSummary, 0, len(uRids))
		var effPerms []string
		for _, rid := range uRids {
			if r, ok := rolesByID[rid]; ok {
				roleObjs = append(roleObjs, RoleSummary{
					ID:              r.ID,
					Slug:            r.Slug,
					Name:            r.Name,
					PermissionCount: r.PermissionCount,
				})
				effPerms = append(effPerms, r.Permissions...)
			}
		}
		return UserGroup{
			ID:                   id,
			Slug:                 slug,
			Name:                 name,
			Description:          desc,
			RoleIDs:              uRids,
			Roles:                roleObjs,
			MemberIDs:            uMids,
			MemberCount:          len(uMids),
			EffectivePermissions: lyn.NormalizePermissionList(effPerms),
		}
	}

	if conn := pm.ActiveDB(); conn != nil {
		if there, err := pm.findTables(ctx); !there {
			return []UserGroup{}, err
		}
		groups, err := conn.Table(TableUserGroups).OrderBy("name", "asc").Get(ctx)
		if err != nil {
			return nil, err
		}
		grRows, err := rbacLinks(ctx, conn, TableGroupRoles)
		if err != nil {
			return nil, err
		}
		gmRows, err := rbacLinks(ctx, conn, TableUserGroupMembers)
		if err != nil {
			return nil, err
		}

		ridsByGroup := make(map[int64][]int64)
		for _, gr := range grRows {
			gid, rid := toInt64(gr["group_id"]), toInt64(gr["role_id"])
			if _, there := rolesByID[rid]; there {
				ridsByGroup[gid] = append(ridsByGroup[gid], rid)
			}
		}
		midsByGroup := make(map[int64][]string)
		for _, gm := range gmRows {
			gid := toInt64(gm["group_id"])
			midsByGroup[gid] = append(midsByGroup[gid], strField(gm["user_id"]))
		}

		out := make([]UserGroup, 0, len(groups))
		for _, g := range groups {
			gid := toInt64(g["id"])
			out = append(out, buildGroup(gid, strField(g["slug"]), strField(g["name"]), strField(g["description"]), ridsByGroup[gid], midsByGroup[gid]))
		}
		return out, nil
	}

	pm.mu.RLock()
	defer pm.mu.RUnlock()
	out := make([]UserGroup, 0, len(pm.memGroups))
	for _, g := range pm.memGroups {
		out = append(out, buildGroup(g.ID, g.Slug, g.Name, g.Description, pm.memGroupRoles[g.ID], pm.memGroupMembers[g.ID]))
	}
	sort.Slice(out, func(i, j int) bool {
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out, nil
}

// GetUserGroup returns a single UserGroup by ID, or nil if not found.
func (pm *PermissionManager) GetUserGroup(ctx context.Context, id int64) (*UserGroup, error) {
	groups, err := pm.ListUserGroups(ctx)
	if err != nil {
		return nil, err
	}
	for i := range groups {
		if groups[i].ID == id {
			g := groups[i]
			return &g, nil
		}
	}
	return nil, nil
}

// CreateUserGroup creates a User Group and optionally assigns initial Roles and Member user IDs.
func (pm *PermissionManager) CreateUserGroup(ctx context.Context, name, slug, description string, roleIDs []int64, memberIDs []string) (*UserGroup, error) {
	cleanName := strings.TrimSpace(name)
	if cleanName == "" {
		return nil, errors.New("user group name is required")
	}
	cleanSlug := slugifyPerm(slug)
	if strings.TrimSpace(slug) == "" {
		cleanSlug = slugifyPerm(cleanName)
	}

	roles, members := uniqueInt64s(roleIDs), uniqueStrings(memberIDs)

	if conn := pm.ActiveDB(); conn != nil {
		if err := pm.EnsureTables(ctx); err != nil {
			return nil, err
		}
		var id int64
		err := rbacChange(ctx, conn, func(ctx context.Context) error {
			if existing, _ := conn.Table(TableUserGroups).WhereEq("slug", cleanSlug).First(ctx); existing != nil {
				return fmt.Errorf("user group slug %q already exists", cleanSlug)
			}
			if err := findRbac(ctx, conn, TableRoles, roles...); err != nil {
				return err
			}
			res, err := conn.Table(TableUserGroups).Insert(ctx, map[string]any{
				"slug":        cleanSlug,
				"name":        cleanName,
				"description": strings.TrimSpace(description),
				"created_at":  time.Now().UTC().Format("2006-01-02 15:04:05"),
			})
			if err != nil {
				return err
			}
			if id, _ = res.LastInsertId(); id <= 0 {
				if row, _ := conn.Table(TableUserGroups).WhereEq("slug", cleanSlug).First(ctx); row != nil {
					id = toInt64(row["id"])
				}
			}
			if id <= 0 {
				return errors.New("the new user group has no id")
			}
			if err := replaceRbacLinks(ctx, conn, TableGroupRoles, "group_id", id, "role_id", roles); err != nil {
				return err
			}
			return replaceRbacLinks(ctx, conn, TableUserGroupMembers, "group_id", id, "user_id", members)
		})
		if err != nil {
			return nil, err
		}
		return pm.GetUserGroup(ctx, id)
	}

	pm.mu.Lock()
	for _, g := range pm.memGroups {
		if strings.EqualFold(g.Slug, cleanSlug) {
			pm.mu.Unlock()
			return nil, fmt.Errorf("user group slug %q already exists", cleanSlug)
		}
	}
	if err := pm.memRolesExistLocked(roles); err != nil {
		pm.mu.Unlock()
		return nil, err
	}
	pm.memNextGroupID++
	id := pm.memNextGroupID
	pm.memGroups[id] = &memGroup{
		ID:          id,
		Slug:        cleanSlug,
		Name:        cleanName,
		Description: strings.TrimSpace(description),
	}
	pm.memGroupRoles[id] = roles
	pm.memGroupMembers[id] = members
	pm.mu.Unlock()
	return pm.GetUserGroup(ctx, id)
}

// UpdateUserGroup updates a User Group's metadata, assigned Roles (when roleIDs != nil), and Members (when memberIDs != nil).
func (pm *PermissionManager) UpdateUserGroup(ctx context.Context, id int64, name, description string, roleIDs []int64, memberIDs []string, slug string) (*UserGroup, error) {
	cleanName := strings.TrimSpace(name)
	if cleanName == "" {
		return nil, errors.New("user group name is required")
	}

	roles, members := uniqueInt64s(roleIDs), uniqueStrings(memberIDs)

	if conn := pm.ActiveDB(); conn != nil {
		if err := pm.EnsureTables(ctx); err != nil {
			return nil, err
		}
		err := rbacChange(ctx, conn, func(ctx context.Context) error {
			if err := findRbac(ctx, conn, TableUserGroups, id); err != nil {
				return err
			}
			if err := findRbac(ctx, conn, TableRoles, roles...); err != nil {
				return err
			}
			upd := map[string]any{
				"name":        cleanName,
				"description": strings.TrimSpace(description),
				"updated_at":  time.Now().UTC().Format("2006-01-02 15:04:05"),
			}
			if strings.TrimSpace(slug) != "" {
				cleanSlug := slugifyPerm(slug)
				if clash, _ := conn.Table(TableUserGroups).WhereEq("slug", cleanSlug).First(ctx); clash != nil && toInt64(clash["id"]) != id {
					return fmt.Errorf("user group slug %q is already in use", cleanSlug)
				}
				upd["slug"] = cleanSlug
			}
			if _, err := conn.Table(TableUserGroups).WhereEq("id", id).Update(ctx, upd); err != nil {
				return err
			}
			if roleIDs != nil {
				if err := replaceRbacLinks(ctx, conn, TableGroupRoles, "group_id", id, "role_id", roles); err != nil {
					return err
				}
			}
			if memberIDs == nil {
				return nil
			}
			return replaceRbacLinks(ctx, conn, TableUserGroupMembers, "group_id", id, "user_id", members)
		})
		if err != nil {
			return nil, err
		}
		return pm.GetUserGroup(ctx, id)
	}

	pm.mu.Lock()
	g, ok := pm.memGroups[id]
	if !ok {
		pm.mu.Unlock()
		return nil, rbacNotFound(TableUserGroups, id)
	}
	if err := pm.memRolesExistLocked(roles); err != nil {
		pm.mu.Unlock()
		return nil, err
	}
	if strings.TrimSpace(slug) != "" {
		cleanSlug := slugifyPerm(slug)
		for otherID, other := range pm.memGroups {
			if otherID != id && strings.EqualFold(other.Slug, cleanSlug) {
				pm.mu.Unlock()
				return nil, fmt.Errorf("user group slug %q is already in use", cleanSlug)
			}
		}
		g.Slug = cleanSlug
	}
	g.Name = cleanName
	g.Description = strings.TrimSpace(description)
	if roleIDs != nil {
		pm.memGroupRoles[id] = roles
	}
	if memberIDs != nil {
		pm.memGroupMembers[id] = members
	}
	pm.mu.Unlock()
	return pm.GetUserGroup(ctx, id)
}

// SetGroupRoles replaces all Role assignments for groupID.
func (pm *PermissionManager) SetGroupRoles(ctx context.Context, groupID int64, roleIDs []int64) ([]int64, error) {
	clean := uniqueInt64s(roleIDs)
	if conn := pm.ActiveDB(); conn != nil {
		if err := pm.EnsureTables(ctx); err != nil {
			return nil, err
		}
		err := rbacChange(ctx, conn, func(ctx context.Context) error {
			if err := findRbac(ctx, conn, TableUserGroups, groupID); err != nil {
				return err
			}
			if err := findRbac(ctx, conn, TableRoles, clean...); err != nil {
				return err
			}
			return replaceRbacLinks(ctx, conn, TableGroupRoles, "group_id", groupID, "role_id", clean)
		})
		if err != nil {
			return nil, err
		}
		return clean, nil
	}

	pm.mu.Lock()
	defer pm.mu.Unlock()
	if pm.memGroups[groupID] == nil {
		return nil, rbacNotFound(TableUserGroups, groupID)
	}
	if err := pm.memRolesExistLocked(clean); err != nil {
		return nil, err
	}
	pm.memGroupRoles[groupID] = clean
	return clean, nil
}

// SetGroupMembers replaces all user memberships for groupID.
func (pm *PermissionManager) SetGroupMembers(ctx context.Context, groupID int64, memberIDs []string) ([]string, error) {
	clean := uniqueStrings(memberIDs)
	if conn := pm.ActiveDB(); conn != nil {
		if err := pm.EnsureTables(ctx); err != nil {
			return nil, err
		}
		err := rbacChange(ctx, conn, func(ctx context.Context) error {
			if err := findRbac(ctx, conn, TableUserGroups, groupID); err != nil {
				return err
			}
			return replaceRbacLinks(ctx, conn, TableUserGroupMembers, "group_id", groupID, "user_id", clean)
		})
		if err != nil {
			return nil, err
		}
		return clean, nil
	}

	pm.mu.Lock()
	defer pm.mu.Unlock()
	if pm.memGroups[groupID] == nil {
		return nil, rbacNotFound(TableUserGroups, groupID)
	}
	pm.memGroupMembers[groupID] = clean
	return clean, nil
}

// DeleteUserGroup deletes a User Group and removes its role and member links.
func (pm *PermissionManager) DeleteUserGroup(ctx context.Context, id int64) (bool, error) {
	if conn := pm.ActiveDB(); conn != nil {
		if err := pm.EnsureTables(ctx); err != nil {
			return false, err
		}
		return deleteRbac(ctx, conn, TableUserGroups, id, [][2]string{{TableGroupRoles, "group_id"}, {TableUserGroupMembers, "group_id"}})
	}

	pm.mu.Lock()
	defer pm.mu.Unlock()
	_, existed := pm.memGroups[id]
	delete(pm.memGroups, id)
	delete(pm.memGroupRoles, id)
	delete(pm.memGroupMembers, id)
	return existed, nil
}

// SetUserRoles directly assigns Role IDs to userID (outside of User Groups).
func (pm *PermissionManager) SetUserRoles(ctx context.Context, userID string, roleIDs []int64) ([]int64, error) {
	uid := strings.TrimSpace(userID)
	clean := uniqueInt64s(roleIDs)
	if uid == "" {
		return nil, errors.New("user id is required")
	}
	if conn := pm.ActiveDB(); conn != nil {
		if err := pm.EnsureTables(ctx); err != nil {
			return nil, err
		}
		err := rbacChange(ctx, conn, func(ctx context.Context) error {
			if err := findRbac(ctx, conn, TableRoles, clean...); err != nil {
				return err
			}
			return replaceRbacLinks(ctx, conn, TableUserRoles, "user_id", uid, "role_id", clean)
		})
		if err != nil {
			return nil, err
		}
		return clean, nil
	}

	pm.mu.Lock()
	defer pm.mu.Unlock()
	if err := pm.memRolesExistLocked(clean); err != nil {
		return nil, err
	}
	pm.memUserRoles[uid] = clean
	return clean, nil
}

// InspectUser computes a user's User Groups, effective Roles (with sources), and Effective Permissions.
func (pm *PermissionManager) InspectUser(ctx context.Context, userID string) (*UserInspection, error) {
	uid := strings.TrimSpace(userID)
	var user *User
	if pm.Auth != nil && pm.Auth.Provider != nil {
		if u, err := pm.Auth.Provider.FindByID(uid); err == nil && u != nil {
			user = u
		}
	}
	if user == nil {
		if conn := pm.ActiveDB(); conn != nil {
			if row, err := conn.Table("users").WhereEq("id", uid).First(ctx); err == nil && row != nil {
				user = &User{
					ID:    strField(row["id"]),
					Name:  strField(row["name"]),
					Email: strField(row["email"]),
					Role:  strField(row["role"]),
				}
			}
		}
	}
	known := user != nil
	if user == nil {
		user = &User{ID: uid}
	}

	roles, err := pm.ListRoles(ctx)
	if err != nil {
		return nil, err
	}
	rolesByID := make(map[int64]Role, len(roles))
	for _, r := range roles {
		rolesByID[r.ID] = r
	}

	groups, err := pm.ListUserGroups(ctx)
	if err != nil {
		return nil, err
	}

	var memberGroups []GroupSummary
	roleSources := make(map[int64][]string)
	for _, g := range groups {
		for _, mid := range g.MemberIDs {
			if mid == uid {
				memberGroups = append(memberGroups, GroupSummary{ID: g.ID, Slug: g.Slug, Name: g.Name})
				for _, rid := range g.RoleIDs {
					roleSources[rid] = append(roleSources[rid], "group: "+g.Name)
				}
				break
			}
		}
	}

	// Direct user_roles rows
	if conn := pm.ActiveDB(); conn != nil {
		if pm.HasTables(ctx) {
			if urRows, err := conn.Table(TableUserRoles).WhereEq("user_id", uid).Get(ctx); err == nil {
				for _, ur := range urRows {
					rid := toInt64(ur["role_id"])
					roleSources[rid] = append(roleSources[rid], "direct assignment")
				}
			}
		}
	} else {
		pm.mu.RLock()
		for _, rid := range pm.memUserRoles[uid] {
			roleSources[rid] = append(roleSources[rid], "direct assignment")
		}
		pm.mu.RUnlock()
	}

	// Match user.Role slug to lyn_roles.slug
	directSlug := strings.ToLower(strings.TrimSpace(user.Role))
	if directSlug != "" {
		for _, r := range roles {
			if strings.EqualFold(r.Slug, directSlug) {
				roleSources[r.ID] = append(roleSources[r.ID], "user.role ("+directSlug+")")
			}
		}
	}

	var effRoles []EffectiveRole
	for rid, srcs := range roleSources {
		if r, ok := rolesByID[rid]; ok {
			effRoles = append(effRoles, EffectiveRole{
				ID:          r.ID,
				Slug:        r.Slug,
				Name:        r.Name,
				Sources:     uniqueStrings(srcs),
				Permissions: r.Permissions,
			})
		}
	}
	sort.Slice(effRoles, func(i, j int) bool { return effRoles[i].Name < effRoles[j].Name })

	if memberGroups == nil {
		memberGroups = []GroupSummary{}
	}
	if effRoles == nil {
		effRoles = []EffectiveRole{}
	}
	effPerms := pm.EffectivePermissionsForUser(user)
	if effPerms == nil {
		effPerms = []string{}
	}

	return &UserInspection{
		User: map[string]any{
			"id":    user.ID,
			"name":  user.Name,
			"email": user.Email,
			"role":  user.Role,
		},
		Groups:      memberGroups,
		Roles:       effRoles,
		Permissions: effPerms,
		Known:       known || len(memberGroups) > 0 || len(effRoles) > 0,
	}, nil
}

// -----------------------------------------------------------------------------
// Package-level Convenience Functions (backed by DefaultPermissions)

func DefinePermission(key, label, category, description string) error {
	return DefaultPermissions.DefinePermission(key, label, category, description)
}

func IsAllowed(key string) bool {
	return DefaultPermissions.IsAllowed(context.Background(), key)
}

func PermissionsAllowed(key string, user *User) bool {
	return DefaultPermissions.Allowed(key, user)
}

func PermissionsAllowedAll(keys []string, user *User) bool {
	return DefaultPermissions.AllowedAll(keys, user)
}

func GrantPermissions(perms []string) {
	DefaultPermissions.Grant(perms)
}

func ClearPermissionGrants() {
	DefaultPermissions.ClearGrant()
}

func SetPermissionResolver(fn func(*User) []string) {
	DefaultPermissions.SetResolver(fn)
}

func EnsurePermissionTables(ctx context.Context) error {
	return DefaultPermissions.EnsureTables(ctx)
}

func SaveCustomPermission(ctx context.Context, key, label, category, description string) (*PermissionObject, error) {
	return DefaultPermissions.SaveCustomPermission(ctx, key, label, category, description)
}

func DeleteCustomPermission(ctx context.Context, key string) (bool, error) {
	return DefaultPermissions.DeleteCustomPermission(ctx, key)
}

func ListRoles(ctx context.Context) ([]Role, error) {
	return DefaultPermissions.ListRoles(ctx)
}

func GetRole(ctx context.Context, id int64) (*Role, error) {
	return DefaultPermissions.GetRole(ctx, id)
}

func CreateRole(ctx context.Context, name, slug, description string, permissions []string, isSystem ...bool) (*Role, error) {
	return DefaultPermissions.CreateRole(ctx, name, slug, description, permissions, isSystem...)
}

func UpdateRole(ctx context.Context, id int64, name, description string, permissions []string, slug string) (*Role, error) {
	return DefaultPermissions.UpdateRole(ctx, id, name, description, permissions, slug)
}

func SetRolePermissions(ctx context.Context, roleID int64, permissionKeys []string) ([]string, error) {
	return DefaultPermissions.SetRolePermissions(ctx, roleID, permissionKeys)
}

func DeleteRole(ctx context.Context, id int64) (bool, error) {
	return DefaultPermissions.DeleteRole(ctx, id)
}

func ListUserGroups(ctx context.Context) ([]UserGroup, error) {
	return DefaultPermissions.ListUserGroups(ctx)
}

func GetUserGroup(ctx context.Context, id int64) (*UserGroup, error) {
	return DefaultPermissions.GetUserGroup(ctx, id)
}

func CreateUserGroup(ctx context.Context, name, slug, description string, roleIDs []int64, memberIDs []string) (*UserGroup, error) {
	return DefaultPermissions.CreateUserGroup(ctx, name, slug, description, roleIDs, memberIDs)
}

func UpdateUserGroup(ctx context.Context, id int64, name, description string, roleIDs []int64, memberIDs []string, slug string) (*UserGroup, error) {
	return DefaultPermissions.UpdateUserGroup(ctx, id, name, description, roleIDs, memberIDs, slug)
}

func SetGroupRoles(ctx context.Context, groupID int64, roleIDs []int64) ([]int64, error) {
	return DefaultPermissions.SetGroupRoles(ctx, groupID, roleIDs)
}

func SetGroupMembers(ctx context.Context, groupID int64, memberIDs []string) ([]string, error) {
	return DefaultPermissions.SetGroupMembers(ctx, groupID, memberIDs)
}

func DeleteUserGroup(ctx context.Context, id int64) (bool, error) {
	return DefaultPermissions.DeleteUserGroup(ctx, id)
}

func SetUserRoles(ctx context.Context, userID string, roleIDs []int64) ([]int64, error) {
	return DefaultPermissions.SetUserRoles(ctx, userID, roleIDs)
}

func InspectUser(ctx context.Context, userID string) (*UserInspection, error) {
	return DefaultPermissions.InspectUser(ctx, userID)
}

func EffectivePermissions(user *User) []string {
	return DefaultPermissions.EffectivePermissionsForUser(user)
}

func DiscoverPermissionsInDir(ctx context.Context, rootDir string) []PermissionObject {
	return DefaultPermissions.DiscoverInDir(ctx, rootDir)
}

func ResetPermissions() {
	DefaultPermissions.Reset()
	lyn.ResetRegisteredPermissions()
}

// -----------------------------------------------------------------------------
// In-Memory UserProvider (convenience for examples, tests, and quick setups)

// MemoryUserProvider is a thread-safe in-memory implementation of UserProvider.
type MemoryUserProvider struct {
	mu    sync.RWMutex
	users []*User
}

// NewMemoryUserProvider creates a MemoryUserProvider seeded with users.
func NewMemoryUserProvider(users ...*User) *MemoryUserProvider {
	p := &MemoryUserProvider{}
	for _, u := range users {
		if u != nil {
			cp := *u
			p.users = append(p.users, &cp)
		}
	}
	return p
}

// Add inserts or replaces a user by ID.
func (p *MemoryUserProvider) Add(u *User) {
	if u == nil {
		return
	}
	cp := *u
	p.mu.Lock()
	defer p.mu.Unlock()
	for i, existing := range p.users {
		if existing.ID == cp.ID {
			p.users[i] = &cp
			return
		}
	}
	p.users = append(p.users, &cp)
}

// FindByEmail finds a user by email address or, when no address matches, by name.
func (p *MemoryUserProvider) FindByEmail(email string) (*User, error) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	// Every email comes before any name: people choose their own names, so a name equal to somebody
	// else's email must not shadow that account.
	for _, u := range p.users {
		if strings.EqualFold(u.Email, email) {
			cp := *u
			return &cp, nil
		}
	}
	for _, u := range p.users {
		if strings.EqualFold(u.Name, email) {
			cp := *u
			return &cp, nil
		}
	}
	return nil, nil
}

func (p *MemoryUserProvider) FindByID(id string) (*User, error) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	for _, u := range p.users {
		if u.ID == id {
			cp := *u
			return &cp, nil
		}
	}
	return nil, nil
}

func (p *MemoryUserProvider) ListUsers() ([]*User, error) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	out := make([]*User, len(p.users))
	for i, u := range p.users {
		cp := *u
		out[i] = &cp
	}
	return out, nil
}

// -----------------------------------------------------------------------------
// Helpers

// PermissionCategoryOf derives a display category from a permission key prefix (e.g. "tasks.delete" -> "Tasks").
func PermissionCategoryOf(key string) string {
	if key == "*" {
		return "System"
	}
	for _, sep := range []string{".", ":"} {
		if idx := strings.Index(key, sep); idx > 0 {
			return humanizePermWord(key[:idx])
		}
	}
	return "General"
}

// HumanizePermissionKey formats a permission key as a human-readable label.
func HumanizePermissionKey(key string) string {
	if key == "*" {
		return "Full Access (All Permissions)"
	}
	parts := strings.FieldsFunc(key, func(r rune) bool { return r == '.' || r == ':' })
	if len(parts) == 0 {
		return key
	}
	out := make([]string, len(parts))
	for i, p := range parts {
		out[i] = humanizePermWord(p)
	}
	return strings.Join(out, " — ")
}

func humanizePermWord(w string) string {
	var b strings.Builder
	for i, r := range w {
		if i > 0 && unicode.IsUpper(r) && unicode.IsLower(rune(w[i-1])) {
			b.WriteByte(' ')
		}
		if r == '_' || r == '-' {
			b.WriteByte(' ')
		} else {
			b.WriteRune(r)
		}
	}
	words := strings.Fields(strings.ToLower(b.String()))
	for i, word := range words {
		if len(word) > 0 {
			words[i] = strings.ToUpper(word[:1]) + word[1:]
		}
	}
	return strings.Join(words, " ")
}

// slugifyPerm makes a slug of a role's or group's name. A name without a Latin letter or digit gets one made from
// all of it: the second such role would otherwise be refused, its slug being taken.
func slugifyPerm(text string) string {
	var b strings.Builder
	lastUnderscore := true
	for _, r := range strings.ToLower(strings.TrimSpace(text)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			lastUnderscore = false
		} else if !lastUnderscore {
			b.WriteByte('_')
			lastUnderscore = true
		}
	}
	s := strings.Trim(b.String(), "_")
	if s == "" {
		if name := strings.TrimSpace(text); strings.ContainsFunc(name, unicode.IsLetter) {
			sum := sha256.Sum256([]byte(name))
			return "custom_" + hex.EncodeToString(sum[:4])
		}
		return "custom"
	}
	return s
}

func parsePermissionDirectiveLine(rest string) lyn.PermissionMeta {
	tokens := splitQuotedTokens(rest)
	var meta lyn.PermissionMeta
	meta.Enforce = true
	for _, tok := range tokens {
		k, v, hasEq := strings.Cut(tok, "=")
		if !hasEq {
			if meta.Key == "" {
				meta.Key = lyn.NormalizePermissionKey(strings.Trim(tok, `"'`))
			}
			continue
		}
		v = strings.Trim(v, `"'`)
		switch strings.ToLower(k) {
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
			meta.Enforce = v != "false" && v != "0"
		}
	}
	return meta
}

func splitQuotedTokens(s string) []string {
	var out []string
	var cur strings.Builder
	var quote byte
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if quote != 0 {
			if ch == '\\' && i+1 < len(s) {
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

type fnLine struct {
	name string
	line int
}

func mapGoFuncLines(code string) []fnLine {
	var out []fnLine
	for _, loc := range reGoFuncDeclLine.FindAllStringSubmatchIndex(code, -1) {
		out = append(out, fnLine{
			name: code[loc[2]:loc[3]],
			line: 1 + strings.Count(code[:loc[0]], "\n"),
		})
	}
	return out
}

func enclosingFuncAtLine(fnMap []fnLine, line int) string {
	cur := ""
	for _, fn := range fnMap {
		if fn.line <= line {
			cur = fn.name
		} else {
			break
		}
	}
	return cur
}

func nextFuncAfterLine(fnMap []fnLine, line int) string {
	for _, fn := range fnMap {
		if fn.line >= line && fn.line <= line+8 {
			return fn.name
		}
	}
	return ""
}

func isInsideJSXReturn(code string, offset int) bool {
	if offset > len(code) {
		offset = len(code)
	}
	prefix := code[:offset]
	idx := strings.LastIndex(prefix, "return")
	if idx < 0 {
		return false
	}
	return reJsxReturnMarker.MatchString(prefix[idx:])
}

func toInt64(v any) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case int:
		return int64(x)
	case int32:
		return int64(x)
	case uint64:
		return int64(x)
	case float64:
		return int64(x)
	case string:
		n, _ := strconv.ParseInt(strings.TrimSpace(x), 10, 64)
		return n
	case []byte:
		n, _ := strconv.ParseInt(strings.TrimSpace(string(x)), 10, 64)
		return n
	}
	return 0
}

func toBool(v any, def bool) bool {
	if v == nil {
		return def
	}
	switch x := v.(type) {
	case bool:
		return x
	case int64:
		return x != 0
	case int:
		return x != 0
	case string:
		low := strings.ToLower(strings.TrimSpace(x))
		return low == "1" || low == "true" || low == "yes"
	}
	return def
}

func strField(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	if b, ok := v.([]byte); ok {
		return string(b)
	}
	return fmt.Sprint(v)
}

func uniqueInt64s(in []int64) []int64 {
	seen := make(map[int64]bool, len(in))
	out := make([]int64, 0, len(in))
	for _, v := range in {
		if v > 0 && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func uniqueStrings(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, raw := range in {
		s := strings.TrimSpace(raw)
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func removeInt64(in []int64, target int64) []int64 {
	out := make([]int64, 0, len(in))
	for _, v := range in {
		if v != target {
			out = append(out, v)
		}
	}
	return out
}
