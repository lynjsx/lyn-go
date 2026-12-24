package auth_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/lynjsx/lyn-go/src/auth"
	"github.com/lynjsx/lyn-go/src/db"
)

// A role or group that doesn't exist is refused and nothing is changed, in memory and in a database: a stored id
// would give the group or user the role that gets that id later.
func TestUnknownRolesAndGroupsAreRefused(t *testing.T) {
	rbacSQLOnce.Do(func() { sql.Register("lynrbac_sqlite", &rbacSQLDriver{}) })
	dsn := fmt.Sprintf("rbac_dsn_%d", atomic.AddInt64(&rbacSQLSeq, 1))
	rbacSQLMu.Lock()
	mock := newRbacMockDB()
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
	for store, on := range map[string]*db.Connection{"memory": nil, "database": conn} {
		ctx := context.Background()
		pm := auth.NewPermissionManager(auth.NewManager(nil))
		pm.SetDB(on)
		viewer, err := pm.CreateRole(ctx, "Viewer", "", "", []string{"orders.view"})
		if err != nil {
			t.Fatal(store, err)
		}
		staff, err := pm.CreateUserGroup(ctx, "Staff", "", "before", []int64{viewer.ID}, []string{"7"})
		if err != nil {
			t.Fatal(store, err)
		}
		if _, err := pm.SetUserRoles(ctx, "7", []int64{viewer.ID}); err != nil {
			t.Fatal(store, err)
		}
		state := func() string {
			roles, err1 := pm.ListRoles(ctx)
			groups, err2 := pm.ListUserGroups(ctx)
			user, err3 := pm.InspectUser(ctx, "7")
			b, err4 := json.Marshal([]any{roles, groups, user.Roles})
			if err1 != nil || err2 != nil || err3 != nil || err4 != nil {
				t.Fatal(store, err1, err2, err3, err4)
			}
			return string(b)
		}
		before := state()
		noRole, noGroup := "Role #9 not found.", "User group #9 not found."
		// Changes that took the lock for writing before they read: on SQLite one that takes it after may fail
		locked := func() int { mock.mu.Lock(); defer mock.mu.Unlock(); return mock.immediate }
		refused := func(what, want string, change func() error) {
			t.Helper()
			had := locked()
			if err := change(); err == nil || err.Error() != want {
				t.Errorf("%s, %s: %v", store, what, err)
			}
			if on != nil && locked() != had+1 {
				t.Errorf("%s, %s: %d transactions with BEGIN IMMEDIATE", store, what, locked()-had)
			}
			if after := state(); after != before {
				t.Errorf("%s, %s changed\n%s\nto\n%s", store, what, before, after)
			}
		}
		refused("a role's name", noRole, func() error { _, err := pm.UpdateRole(ctx, 9, "Nine", "", []string{"*"}, ""); return err })
		refused("a role's permissions", noRole, func() error { _, err := pm.SetRolePermissions(ctx, 9, []string{"*"}); return err })
		refused("a group with a role", noRole, func() error {
			_, err := pm.CreateUserGroup(ctx, "Half", "", "", []int64{viewer.ID, 9}, []string{"8"})
			return err
		})
		refused("a group's name and roles", noRole, func() error {
			_, err := pm.UpdateUserGroup(ctx, staff.ID, "Renamed", "after", []int64{9, viewer.ID}, []string{"8"}, "")
			return err
		})
		refused("a group's roles", noRole, func() error { _, err := pm.SetGroupRoles(ctx, staff.ID, []int64{viewer.ID, 9}); return err })
		refused("a user's roles", noRole, func() error { _, err := pm.SetUserRoles(ctx, "7", []int64{9}); return err })
		refused("another group's name", noGroup, func() error { _, err := pm.UpdateUserGroup(ctx, 9, "Nine", "", nil, nil, ""); return err })
		refused("another group's roles", noGroup, func() error { _, err := pm.SetGroupRoles(ctx, 9, nil); return err })
		refused("another group's members", noGroup, func() error { _, err := pm.SetGroupMembers(ctx, 9, []string{"7"}); return err })
		for what, remove := range map[string]func(context.Context, int64) (bool, error){"role": pm.DeleteRole, "group": pm.DeleteUserGroup} {
			if deleted, err := remove(ctx, 9); deleted || err != nil || state() != before {
				t.Errorf("%s: deleting %s #9: %v %v", store, what, deleted, err)
			}
		}
		// A member needn't be known here
		if g, err := pm.UpdateUserGroup(ctx, staff.ID, "Staff", "", nil, []string{"someone"}, ""); err != nil || len(g.MemberIDs) != 1 || len(g.RoleIDs) != 1 {
			t.Errorf("%s: %+v %v", store, g, err)
		}
		if deleted, err := pm.DeleteRole(ctx, viewer.ID); !deleted || err != nil {
			t.Errorf("%s: %v %v", store, deleted, err)
		}
		if g, err := pm.GetUserGroup(ctx, staff.ID); err != nil || len(g.RoleIDs) != 0 {
			t.Errorf("%s: a deleted role is left in %+v %v", store, g, err)
		}
	}
}
