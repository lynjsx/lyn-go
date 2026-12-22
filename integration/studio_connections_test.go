package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/src/auth"
	"github.com/lynjsx/lyn-go/src/db"
	"github.com/lynjsx/lyn-go/src/live"
	"github.com/lynjsx/lyn-go/src/workflow"
)

// in is the same server as e with another database, and another user when that is given.
func (e engine) in(database, user string) engine {
	switch e.name {
	case "postgres":
		scheme, rest, _ := strings.Cut(e.dsn, "://")
		_, address, _ := strings.Cut(rest, "@")
		if user == "" {
			user, _, _ = strings.Cut(rest, "@")
		}
		host, options, _ := strings.Cut(address, "?")
		host, _, _ = strings.Cut(host, "/")
		e.dsn = scheme + "://" + user + "@" + host + "/" + database + "?" + options
	case "mysql":
		at := strings.LastIndex(e.dsn, "@")
		if user == "" {
			user = e.dsn[:at]
		}
		address, options, _ := strings.Cut(e.dsn[at+1:], "?")
		address, _, _ = strings.Cut(address, "/")
		e.dsn = user + "@" + address + "/" + database + "?" + options
	}
	return e
}

// schemaOf is everything the database has, to compare.
func schemaOf(t *testing.T, conn *db.Connection) string {
	t.Helper()
	ctx := ctxT(t, time.Minute)
	names, err := conn.Tables(ctx)
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(names)
	var out []string
	for _, n := range names {
		columns, err := conn.Columns(ctx, n)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(columns)
		out = append(out, fmt.Sprint(n, " ", countRows(t, conn, n), " ", string(b)))
	}
	return strings.Join(out, "\n")
}

// Studio on a second database of the app: its own tables and rows, nothing written to it, the migrations of the one
// chosen, and no table made in either by looking.
func TestStudioReadsASecondDatabase(t *testing.T) {
	forEachEngine(t, func(t *testing.T, e engine) {
		first := e.open(t)
		ctx := ctxT(t, time.Minute)
		exec := func(conn *db.Connection, q string) {
			t.Helper()
			if _, err := conn.DB.ExecContext(ctx, q); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
		}
		exec(first, "DROP DATABASE IF EXISTS lyn_it_second")
		exec(first, "CREATE DATABASE lyn_it_second")
		second := e.in("lyn_it_second", "").open(t)
		t.Cleanup(func() {
			_ = second.DB.Close()
			_, _ = first.DB.ExecContext(context.Background(), "DROP DATABASE IF EXISTS lyn_it_second")
		})
		reset(t, first, "it_orders", "it_second_m", "_lyn_live_events")
		t.Cleanup(func() { reset(t, first, "it_orders", "it_second_m") })
		exec(first, "CREATE TABLE it_orders (id INT PRIMARY KEY)")
		exec(first, "INSERT INTO it_orders VALUES (1)")
		exec(second, "CREATE TABLE it_orders (id INT PRIMARY KEY, only_here INT)")
		exec(second, "INSERT INTO it_orders VALUES (7, 1), (8, 2)")
		call := studioOn(t, first)
		here := "connection=" + second.Name

		// Listings make no tables, on either
		oldDefault := workflow.Default
		workflow.Default = workflow.NewEngine(workflow.NewDatabaseJournal(first))
		t.Cleanup(func() { workflow.Default = oldDefault })
		before := [2]string{schemaOf(t, first), schemaOf(t, second)}
		for _, action := range []string{"db/connections", "db/tables", "db/tables?" + here, "db/rows?table=it_orders", "db/rows?table=it_orders&" + here, "migrations", "migrations?" + here,
			"workflows", "live", "queue", "cache", "mail", "schedules", "traces", "overview"} {
			if code, m := call(action, ""); code != 200 {
				t.Errorf("%s: %d %v", action, code, m)
			}
		}
		if _, _, err := live.NewDatabaseTransport(first).RecentEvents(ctx, 10); err != nil {
			t.Errorf("live events: %v", err)
		}
		if after := [2]string{schemaOf(t, first), schemaOf(t, second)}; after != before {
			t.Errorf("looking changed\n%s\nto\n%s", before, after)
		}

		// Its own rows, uncounted in the list
		_, m := call("db/tables?"+here, "")
		tables := m["tables"].([]any)
		if len(tables) != 1 || tables[0].(map[string]any)["rows"] != nil || len(tables[0].(map[string]any)["columns"].([]any)) != 2 {
			t.Errorf("tables: %v", tables)
		}
		_, m = call("db/rows?table=it_orders&"+here, "")
		if items, _ := m["items"].([]any); len(items) != 2 || items[0].(map[string]any)["only_here"] == nil {
			t.Errorf("rows: %v", m)
		}
		// Writes are refused; what a function does in a SELECT is too, where the server has read-only transactions
		if code, m := call("db/query", `{"sql":"DELETE FROM it_orders","connection":"`+second.Name+`"}`); code != 403 {
			t.Errorf("a write: %d %v", code, m)
		}
		if n := countRows(t, second, "it_orders"); n != 2 {
			t.Errorf("%d rows are left", n)
		}

		// Migrations of the second one leave the first as it is
		old := db.MigrationsDir
		t.Cleanup(func() { db.MigrationsDir = old })
		db.MigrationsDir = t.TempDir()
		if err := os.WriteFile(filepath.Join(db.MigrationsDir, "001_second.sql"), []byte("-- up\nCREATE TABLE it_second_m (id INT);\n-- down\nDROP TABLE it_second_m;\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if code, m := call("migrations/run", `{"connection":"`+second.Name+`"}`); code != 200 {
			t.Fatalf("run: %d %v", code, m)
		}
		if names, _ := second.Tables(ctx); !slices.Contains(names, "it_second_m") {
			t.Errorf("the second has %v", names)
		}
		if after := schemaOf(t, first); after != before[0] {
			t.Errorf("the default database changed to\n%s", after)
		}
		if code, m := call("migrations/run", `{}`); code != 200 {
			t.Fatalf("run on the default: %d %v", code, m)
		}
		withBoth := schemaOf(t, first)
		if code, m := call("migrations/rollback", `{"connection":"`+second.Name+`"}`); code != 200 {
			t.Fatalf("rollback: %d %v", code, m)
		}
		if names, _ := second.Tables(ctx); slices.Contains(names, "it_second_m") {
			t.Errorf("rolled back, the second has %v", names)
		}
		if after := schemaOf(t, first); after != withBoth {
			t.Errorf("a rollback of the second changed the default to\n%s", after)
		}
	})
}

// The primary key is marked for a user who may only read, each column of a composite one, and no unique column.
func TestColumnsForAUserWhoMayOnlyRead(t *testing.T) {
	forEachEngine(t, func(t *testing.T, e engine) {
		conn := e.open(t)
		ctx := ctxT(t, time.Minute)
		reset(t, conn, "it_read_keys", "it_read_unique")
		database, user, host := "lyn_it", "lyn_it_reader", ""
		statements := []string{"CREATE TABLE it_read_keys (a INT NOT NULL, b INT NOT NULL, c INT NOT NULL UNIQUE, d INT, PRIMARY KEY (b, a))", "CREATE TABLE it_read_unique (a INT NOT NULL UNIQUE)"}
		drop := "DROP USER IF EXISTS lyn_it_reader"
		if e.name == "mysql" {
			host = "@'%'"
			drop += host
			_ = conn.DB.QueryRowContext(ctx, "SELECT DATABASE()").Scan(&database)
			statements = append(statements, "CREATE USER "+user+host+" IDENTIFIED BY 'reader'", "GRANT SELECT ON it_read_keys TO "+user+host, "GRANT SELECT ON it_read_unique TO "+user+host)
		} else {
			_ = conn.DB.QueryRowContext(ctx, "SELECT current_database()").Scan(&database)
			_, _ = conn.DB.ExecContext(ctx, "DROP OWNED BY "+user)
			statements = append(statements, "CREATE USER "+user+" PASSWORD 'reader'", "GRANT SELECT ON it_read_keys, it_read_unique TO "+user)
		}
		statements = append([]string{drop}, statements...)
		for _, q := range statements {
			if _, err := conn.DB.ExecContext(ctx, q); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
		}
		reader := e.in(database, user+":reader").open(t)
		t.Cleanup(func() {
			_ = reader.DB.Close()
			reset(t, conn, "it_read_keys", "it_read_unique")
			_, _ = conn.DB.ExecContext(context.Background(), drop)
		})
		for who, c := range map[string]*db.Connection{"the owner": conn, "a reader": reader} {
			var keys []string
			for _, table := range []string{"it_read_keys", "it_read_unique"} {
				columns, err := c.Columns(ctx, table)
				if err != nil {
					t.Fatal(who, err)
				}
				for _, col := range columns {
					keys = append(keys, fmt.Sprint(col.Name, " ", col.PrimaryKey))
				}
			}
			if got := strings.Join(keys, ", "); got != "a true, b true, c false, d false, a false" {
				t.Errorf("%s sees %s", who, got)
			}
		}
	})
}

// A role that doesn't exist is stored nowhere, not even when it is deleted at that moment, and a refused change leaves
// nothing behind.
func TestRolesThatAreGone(t *testing.T) {
	forEachEngine(t, func(t *testing.T, e engine) {
		conn := e.open(t)
		ctx := ctxT(t, 2*time.Minute)
		tables := []string{auth.TablePermissionObjects, auth.TableRoles, auth.TableRolePermissions, auth.TableUserGroups, auth.TableGroupRoles, auth.TableUserGroupMembers, auth.TableUserRoles}
		reset(t, conn, tables...)
		t.Cleanup(func() { reset(t, conn, tables...) })
		pm, other := auth.NewPermissionManager(nil), auth.NewPermissionManager(nil)
		pm.SetDB(conn)
		other.SetDB(e.open(t))
		if _, err := pm.SaveCustomPermission(ctx, "orders.view", "", "", ""); err != nil {
			t.Fatal(err)
		}
		if list, err := pm.ListCustomPermissions(ctx); err != nil || len(list) != 1 || !list[0].IsCustom {
			t.Errorf("permissions: %+v %v", list, err)
		}
		if system, err := pm.CreateRole(ctx, "System", "", "", nil, true); err != nil || !system.IsSystem {
			t.Errorf("a system role: %+v %v", system, err)
		}
		role, err := pm.CreateRole(ctx, "Viewer", "", "", []string{"orders.view"})
		if err != nil {
			t.Fatal(err)
		}
		group, err := pm.CreateUserGroup(ctx, "Staff", "", "", []int64{role.ID}, []string{"7"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pm.UpdateUserGroup(ctx, group.ID, "Renamed", "", []int64{role.ID, 999}, nil, ""); err == nil || err.Error() != "Role #999 not found." {
			t.Errorf("an unknown role: %v", err)
		}
		if _, err := pm.CreateUserGroup(ctx, "Half", "", "", []int64{999}, []string{"7"}); err == nil {
			t.Error("a group with an unknown role was made")
		}
		if groups, err := pm.ListUserGroups(ctx); err != nil || len(groups) != 1 || groups[0].Name != "Staff" || len(groups[0].RoleIDs) != 1 {
			t.Errorf("groups: %+v %v", groups, err)
		}
		for i := range 20 {
			gone, err := pm.CreateRole(ctx, fmt.Sprintf("Gone %d", i), "", "", nil)
			if err != nil {
				t.Fatal(err)
			}
			var wg sync.WaitGroup
			for _, change := range []func() error{
				func() error { _, err := other.DeleteRole(ctx, gone.ID); return err },
				func() error { _, err := pm.SetGroupRoles(ctx, group.ID, []int64{gone.ID, role.ID}); return err },
				func() error { _, err := other.SetUserRoles(ctx, "7", []int64{role.ID, gone.ID}); return err },
			} {
				wg.Add(1)
				go func() {
					defer wg.Done()
					if err := change(); err != nil && !strings.HasSuffix(err.Error(), "not found.") {
						t.Error(err)
					}
				}()
			}
			wg.Wait()
			for _, table := range []string{auth.TableGroupRoles, auth.TableUserRoles} {
				if n, err := conn.Table(table).WhereEq("role_id", gone.ID).Count(ctx); err != nil || n != 0 {
					t.Fatalf("a deleted role is still in %s: %d %v", table, n, err)
				}
			}
		}
	})
}
