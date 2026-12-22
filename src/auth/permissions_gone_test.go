package auth_test

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/lynjsx/lyn-go/src/auth"
	"github.com/lynjsx/lyn-go/src/db"
)

// rbacTestDB is a manager with its own database that has no tables yet.
func rbacTestDB(t *testing.T) (*auth.PermissionManager, *rbacMockDB) {
	t.Helper()
	rbacSQLOnce.Do(func() { sql.Register("lynrbac_sqlite", &rbacSQLDriver{}) })
	dsn, mock := fmt.Sprintf("rbac_dsn_%d", atomic.AddInt64(&rbacSQLSeq, 1)), newRbacMockDB()
	rbacSQLMu.Lock()
	rbacSQLReg[dsn] = mock
	rbacSQLMu.Unlock()
	conn, err := db.Connect("lynrbac_sqlite", dsn, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = conn.DB.Close()
		rbacSQLMu.Lock()
		delete(rbacSQLReg, dsn)
		rbacSQLMu.Unlock()
	})
	pm := auth.NewPermissionManager(auth.NewManager(auth.NewMemoryUserProvider(&auth.User{ID: "7", Name: "Ada"})))
	pm.SetDB(conn)
	return pm, mock
}

// Rows of before ids were checked, or of somebody's SQL: a role or group that isn't there is in no list, gives nobody
// a permission, and doesn't pass its members, roles or permissions on to the one that gets its id.
func TestRowsOfRolesAndGroupsThatAreGone(t *testing.T) {
	ctx := context.Background()
	pm, mock := rbacTestDB(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	viewer, err := pm.CreateRole(ctx, "Viewer", "", "", []string{"orders.view"})
	must(err)
	editor, err := pm.CreateRole(ctx, "Editor", "", "", []string{"orders.edit"})
	must(err)
	staff, err := pm.CreateUserGroup(ctx, "Staff", "", "", []int64{viewer.ID}, []string{"7"})
	must(err)
	mock.mu.Lock()
	for table, rows := range map[string][]map[string]any{
		auth.TableRolePermissions:  {{"role_id": int64(3), "permission_key": "users.delete"}},
		auth.TableGroupRoles:       {{"group_id": staff.ID, "role_id": int64(3)}, {"group_id": int64(2), "role_id": editor.ID}},
		auth.TableUserGroupMembers: {{"group_id": int64(2), "user_id": "7"}},
		auth.TableUserRoles:        {{"user_id": "7", "role_id": int64(3)}},
	} {
		mock.rows[table] = append(mock.rows[table], rows...)
	}
	mock.mu.Unlock()

	ada := &auth.User{ID: "7", Name: "Ada"}
	check := func(when, permissions string) {
		t.Helper()
		if got := strings.Join(pm.EffectivePermissionsForUser(ada), " "); got != permissions {
			t.Errorf("%s: Ada may %q, not %q", when, got, permissions)
		}
		inspected, err := pm.InspectUser(ctx, "7")
		must(err)
		var held []string
		for _, r := range inspected.Roles {
			held = append(held, r.Permissions...)
		}
		slices.Sort(held)
		if strings.Join(held, " ") != permissions {
			t.Errorf("%s: her roles have %q", when, held)
		}
	}
	check("before", "orders.view")
	groups, err := pm.ListUserGroups(ctx)
	must(err)
	if len(groups) != 1 || !slices.Equal(groups[0].RoleIDs, []int64{viewer.ID}) {
		t.Errorf("groups %+v", groups)
	}
	if r, err := pm.GetRole(ctx, editor.ID); err != nil || r.GroupCount != 0 || len(r.GroupIDs) != 0 {
		t.Errorf("editor %+v %v", r, err)
	}
	if r, err := pm.GetRole(ctx, viewer.ID); err != nil || r.GroupCount != 1 || !slices.Equal(r.GroupIDs, []int64{staff.ID}) {
		t.Errorf("viewer %+v %v", r, err)
	}
	// What the page shows of the group can be saved
	if _, err := pm.UpdateUserGroup(ctx, staff.ID, "Staff", "", groups[0].RoleIDs, groups[0].MemberIDs, ""); err != nil {
		t.Error(err)
	}

	third, err := pm.CreateRole(ctx, "Third", "", "", nil)
	must(err)
	if third.ID != 3 || len(third.Permissions) != 0 || len(third.GroupIDs) != 0 {
		t.Errorf("a new role with an old id %+v", third)
	}
	second, err := pm.CreateUserGroup(ctx, "Second", "", "", nil, nil)
	must(err)
	if second.ID != 2 || len(second.RoleIDs) != 0 || len(second.MemberIDs) != 0 {
		t.Errorf("a new group with an old id %+v", second)
	}
	_, err = pm.SetRolePermissions(ctx, third.ID, []string{"users.delete"})
	must(err)
	_, err = pm.SetGroupRoles(ctx, second.ID, []int64{editor.ID})
	must(err)
	check("after", "orders.view")
}

// Looking makes no table: the first change does. A database that doesn't answer isn't an empty one.
func TestReadingRolesMakesNoTables(t *testing.T) {
	ctx := context.Background()
	pm, mock := rbacTestDB(t)
	read := func() (count int, errs []error) {
		roles, err1 := pm.ListRoles(ctx)
		groups, err2 := pm.ListUserGroups(ctx)
		custom, err3 := pm.ListCustomPermissions(ctx)
		_, err4 := pm.InspectUser(ctx, "7")
		pm.DiscoverInDir(ctx, "")
		pm.EffectivePermissionsForUser(&auth.User{ID: "7", Role: "admin"})
		return len(roles) + len(groups) + len(custom), []error{err1, err2, err3, err4}
	}
	if count, errs := read(); count != 0 || errs[0] != nil || errs[1] != nil || errs[2] != nil || errs[3] != nil || len(mock.created) != 0 {
		t.Fatalf("%d %v, made %v", count, errs, mock.created)
	}
	fail := func(part string) {
		mock.mu.Lock()
		mock.failQuerySubstr = part
		mock.mu.Unlock()
	}
	fail("sqlite_master")
	if _, errs := read(); errs[0] == nil || errs[1] == nil || errs[2] == nil || errs[3] == nil {
		t.Errorf("no answer about the tables: %v", errs)
	}
	fail("")
	if _, err := pm.CreateRole(ctx, "Viewer", "", "", []string{"orders.view"}); err != nil || len(mock.created) != 7 {
		t.Fatalf("%v, made %v", err, mock.created)
	}
	for _, table := range []string{auth.TableRolePermissions, auth.TableGroupRoles, auth.TableUserGroups} {
		fail(`"` + table + `"`)
		if _, err := pm.ListRoles(ctx); err == nil {
			t.Errorf("roles without %s", table)
		}
	}
	for _, table := range []string{auth.TableGroupRoles, auth.TableUserGroupMembers} {
		fail(`"` + table + `"`)
		if _, err := pm.ListUserGroups(ctx); err == nil {
			t.Errorf("groups without %s", table)
		}
		// An app that made only the roles and their permissions
		mock.mu.Lock()
		mock.tables[table] = false
		mock.mu.Unlock()
		if groups, err := pm.ListUserGroups(ctx); err != nil || len(groups) != 0 {
			t.Errorf("an app without %s: %v %v", table, groups, err)
		}
		mock.mu.Lock()
		mock.tables[table] = true
		mock.mu.Unlock()
	}
	fail(`"` + auth.TableRoles + `" WHERE "id" IN`)
	if _, err := pm.SetUserRoles(ctx, "7", []int64{1}); err != nil {
		t.Fatal(err)
	}
	if got := pm.EffectivePermissionsForUser(&auth.User{ID: "7"}); len(got) != 0 {
		t.Errorf("roles that can't be checked give %v", got)
	}
	fail("")
	if got := pm.EffectivePermissionsForUser(&auth.User{ID: "7"}); len(got) != 1 {
		t.Errorf("a role of the user's own gives %v", got)
	}
}
