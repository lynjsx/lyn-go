package auth_test

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
	"github.com/lynjsx/lyn-go/src/db"
)

// goneDriver opens connections to a server that isn't there; "slow" makes it take its time to say so.
type goneDriver struct{}

var goneAsked atomic.Int64

func (goneDriver) Open(dsn string) (driver.Conn, error) {
	goneAsked.Add(1)
	if dsn == "slow" {
		time.Sleep(600 * time.Millisecond)
	}
	return nil, errors.New("connection refused by app:S3cret-pw@10.1.2.3")
}

func init() { sql.Register("lyngone", goneDriver{}) }

func goneManager(t *testing.T, dsn string) *auth.PermissionManager {
	t.Helper()
	conn, err := db.Connect("lyngone", dsn, t.Name())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.DB.Close() })
	pm := auth.NewPermissionManager(auth.NewManager(nil))
	pm.SetDB(conn)
	return pm
}

// "Nobody has a permission" and "nobody can tell" are two answers.
func TestPermissionsWhileTheDatabaseIsDown(t *testing.T) {
	var out bytes.Buffer
	old := log.Writer()
	log.SetOutput(&out)
	t.Cleanup(func() { log.SetOutput(old) })
	pm := goneManager(t, "fast")
	ann := &auth.User{ID: "1", Role: "editor", Abilities: []string{"posts.read"}}
	held, err := pm.PermissionsOf(ann)
	if err == nil || len(held) != 1 || held[0] != "posts.read" {
		t.Fatalf("%v, %v", held, err)
	}

	// a page is told what is known, and the log says once a minute what is missing
	for range 3 {
		if got := pm.EffectivePermissionsForUser(ann); len(got) != 1 {
			t.Fatalf("%v", got)
		}
	}
	if n := strings.Count(out.String(), "roles in the database can't be read"); n != 1 || strings.Contains(out.String(), "S3cret-pw") {
		t.Fatalf("%d warnings: %s", n, &out)
	}

	// what the account itself carries counts; for the rest it is 503, not "you may not"
	pm.Auth.IdentitySource = func(*http.Request) (*auth.User, bool) { return ann, true }
	enforce := func(key string) error {
		return pm.EnforcePermissions(nil, httptest.NewRequest("GET", "/", nil), "p", []lyn.PermissionMeta{{Key: key, Enforce: true}})
	}
	if err := enforce("posts.read"); err != nil {
		t.Errorf("posts.read: %v", err)
	}
	var refused *lyn.RpcError
	if err := enforce("posts.delete"); !errors.As(err, &refused) || refused.Status != http.StatusServiceUnavailable || strings.Contains(refused.Message, "refused") {
		t.Errorf("posts.delete: %v", err)
	}
	if pm.Allowed("posts.delete", ann) {
		t.Error("allowed without knowing")
	}
}

// A server that takes long to say no is asked once, not by every element of every page.
func TestPermissionsOfASlowDatabaseAreAskedOnce(t *testing.T) {
	pm := goneManager(t, "slow")
	goneAsked.Store(0)
	start := time.Now()
	for range 20 {
		if pm.IsAllowed(context.Background(), "posts.read"); pm.Allowed("x", &auth.User{ID: "1"}) || pm.IsActive() {
			t.Fatal("allowed, or active")
		}
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Fatalf("20 checks took %v, with %d connections", took, goneAsked.Load())
	}
}

// Each table that can't be read is an error; one that isn't there is nothing.
func TestPermissionsWithUnreadableTables(t *testing.T) {
	ctx := context.Background()
	mock, conn := newRbacConn(t)
	pm := auth.NewPermissionManager(auth.NewManager(nil))
	pm.SetDB(conn)
	role, err := pm.CreateRole(ctx, "Editor", "editor", "", []string{"posts.edit"})
	if err != nil {
		t.Fatal(err)
	}
	group, err := pm.CreateUserGroup(ctx, "Staff", "", "", []int64{role.ID}, []string{"1"})
	if err != nil || group.ID == 0 {
		t.Fatal(err)
	}
	ann := &auth.User{ID: "1", Role: "editor"}
	if held, err := pm.PermissionsOf(ann); err != nil || len(held) != 1 {
		t.Fatalf("%v, %v", held, err)
	}
	for _, table := range []string{auth.TableRoles, auth.TableRolePermissions, auth.TableUserGroups, auth.TableUserGroupMembers, auth.TableGroupRoles, auth.TableUserRoles} {
		mock.mu.Lock()
		mock.failQuerySubstr = `"` + table + `"`
		mock.mu.Unlock()
		if held, err := pm.PermissionsOf(ann); err == nil {
			t.Errorf("%s can't be read: %v without an error", table, held)
		}
	}
}
