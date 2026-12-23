package integration

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/src/auth"
	"github.com/lynjsx/lyn-go/src/cache"
	"github.com/lynjsx/lyn-go/src/db"
	"github.com/lynjsx/lyn-go/src/live"
	"github.com/lynjsx/lyn-go/src/notify"
	"github.com/lynjsx/lyn-go/src/queue"
	"github.com/lynjsx/lyn-go/src/workflow"
)

type packJob struct {
	N int `json:"n"`
}

// The database of an app that ran with v0.10.1 (testdata/v0.10.1/main.go made it), with accounts, roles, a session, jobs,
// live events and the rest in it: everything goes on.
func TestDatabaseOfV0101(t *testing.T) {
	ctx := ctxT(t, time.Minute)
	script, err := os.ReadFile("testdata/v0.10.1/database.sql")
	if err != nil {
		t.Fatal(err)
	}
	conn, err := db.Connect("sqlite", filepath.Join(t.TempDir(), "app.sqlite")+"?_pragma=busy_timeout(5000)", "upgrade")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.DB.Close() })
	cookie := ""
	for _, line := range strings.Split(string(script), "\n") {
		if value, ok := strings.CutPrefix(line, "-- cookie lyn_session "); ok {
			cookie = value
		}
		if line != "" && !strings.HasPrefix(line, "--") {
			run(t, conn, line)
		}
	}

	// Accounts, roles and groups
	users := auth.NewMemoryUserProvider()
	rows, err := conn.QueryRows(ctx, "SELECT * FROM users ORDER BY id")
	if err != nil || len(rows) != 3 {
		t.Fatalf("%v %v", rows, err)
	}
	for _, r := range rows {
		users.Add(&auth.User{ID: fmt.Sprint(r["id"]), Name: fmt.Sprint(r["name"]), Email: fmt.Sprint(r["email"]), PasswordHash: fmt.Sprint(r["password_hash"]), Role: fmt.Sprint(r["role"])})
	}
	m := auth.NewManager(users)
	m.Sessions.Backend = cache.NewDatabaseStore(conn)
	auth.DefaultPermissions.SetDB(conn)
	t.Cleanup(func() { auth.DefaultPermissions.SetDB(nil) })
	roles, err := auth.ListRoles(ctx)
	if err != nil || len(roles) != 2 {
		t.Fatalf("roles: %+v %v", roles, err)
	}
	permissions := func() string {
		var all []string
		for id := 1; id <= 3; id++ {
			u, _ := users.FindByID(fmt.Sprint(id))
			for _, key := range []string{"posts.read", "posts.write"} {
				if m.Can(u, key) {
					all = append(all, u.Name+":"+key)
				}
			}
		}
		return strings.Join(all, " ")
	}
	if got := permissions(); got != "bob:posts.read bob:posts.write cid:posts.read" {
		t.Errorf("permissions: %s", got)
	}
	added, err := auth.CreateRole(ctx, "Auditor", "auditor", "", []string{"posts.write"})
	if err != nil || added.ID <= 2 {
		t.Fatalf("a new role: %+v %v", added, err)
	}
	if _, err := auth.SetUserRoles(ctx, "3", []int64{added.ID}); err != nil {
		t.Fatal(err)
	}
	// ... and what another process does counts at once
	run(t, conn, "DELETE FROM lyn_user_group_members WHERE user_id = '2'")
	if got := permissions(); got != "cid:posts.write" {
		t.Errorf("after the changes: %s", got)
	}

	// Somebody who signed in with the old release still is (the session is a day old at most, so it gets today's times)
	rows, err = conn.QueryRows(ctx, "SELECT cache_key, value FROM _lyn_cache WHERE cache_key LIKE 'session:%'")
	if err != nil || len(rows) != 1 {
		t.Fatalf("%v %v", rows, err)
	}
	key := fmt.Sprint(rows[0]["cache_key"])
	saved := map[string]any{}
	raw, _ := base64.StdEncoding.DecodeString(fmt.Sprint(rows[0]["value"]))
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	saved["iat"], saved["exp"] = now.UnixMilli(), now.Add(time.Hour).UnixMilli()
	saved["values"].(map[string]any)["auth_at"] = now.UnixMilli()
	raw, _ = json.Marshal(saved)
	run(t, conn, "UPDATE _lyn_cache SET value = ?, expires_at = ? WHERE cache_key = ?", base64.StdEncoding.EncodeToString(raw), now.Add(time.Hour).Unix(), key)
	r := httptest.NewRequest("GET", "http://shop.example/", nil)
	r.AddCookie(&http.Cookie{Name: "lyn_session", Value: cookie})
	if u := m.User(r); u == nil || u.Name != "bob" {
		t.Errorf("the session of the old release: %+v", u)
	}
	if u, err := m.Attempt(httptest.NewRecorder(), httptest.NewRequest("POST", "http://shop.example/", nil), "cid@shop.example", "cid-password"); err != nil || u.ID != "3" {
		t.Errorf("signing in: %+v %v", u, err)
	}
	if v, err := cache.NewDatabaseStore(conn).Get(ctx, "greeting"); err != nil || string(v) != "hello" {
		t.Errorf("the cache: %q %v", v, err)
	}

	// Jobs: the waiting ones run, a unique one isn't stored twice, the failed one can be tried again
	driver := queue.NewDatabaseDriver(conn)
	q := queue.NewManager(driver)
	var packed []int
	queue.RegisterOn(q, "shop.pack", func(_ context.Context, j packJob) error { packed = append(packed, j.N); return nil })
	if _, err := q.Dispatch(ctx, packJob{3}, queue.WithUniqueKey("pack-3")); err != nil {
		t.Fatal(err)
	}
	failed, err := driver.Failed(ctx)
	if err != nil || len(failed) != 1 {
		t.Fatalf("failed jobs: %+v %v", failed, err)
	}
	if err := driver.RetryFailed(ctx, failed[0].ID); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"default", "mail"} {
		for {
			did, err := q.ProcessNext(ctx, name)
			if err != nil {
				t.Fatal(err)
			}
			if !did {
				break
			}
		}
	}
	slices.Sort(packed)
	if fmt.Sprint(packed) != "[1 2 3 4]" {
		t.Errorf("jobs that ran: %v", packed)
	}

	// Live events: a page that has seen number 2 hears of 3 and of the next one
	tr := live.NewDatabaseTransport(conn)
	id, err := tr.Publish(ctx, "orders", "change", map[string]any{"n": 4})
	if err != nil {
		t.Fatal(err)
	}
	if events, cursor, err := tr.EventsSince(ctx, []string{"orders"}, 2); err != nil || len(events) != 2 || events[0].ID != 3 || cursor != id {
		t.Errorf("live events: %+v up to %d (%v)", events, cursor, err)
	}

	// Notifications, the run that sleeps, migrations
	if err := (&notify.Dispatcher{DB: conn}).Send(ctx, notify.Recipient{UserID: "2"}, notify.Notification{Title: "Hi again", Channels: []string{"database"}}); err != nil {
		t.Error(err)
	}
	if n := countRows(t, conn, "_lyn_notifications"); n != 2 {
		t.Errorf("%d notifications", n)
	}
	journal := workflow.NewDatabaseJournal(conn)
	e := workflow.NewEngine(journal)
	steps := ""
	workflow.RegisterOn(e, "shop.order", func(wf *workflow.Run, _ int) error {
		if _, err := workflow.Step(wf, "pay", func(context.Context) (string, error) { steps += "pay "; return "paid", nil }); err != nil {
			return err
		}
		if err := wf.Sleep("wait", 24*time.Hour); err != nil {
			return err
		}
		steps += "ship"
		return nil
	})
	runs, err := journal.ListRuns(ctx)
	if err != nil || len(runs) != 1 || runs[0].Status != workflow.StatusSleeping {
		t.Fatalf("runs: %+v %v", runs, err)
	}
	// (a day later)
	past := time.Now().Add(-time.Minute)
	runs[0].WakeAt = &past
	runs[0].Journal["sleep:wait"], _ = json.Marshal(past)
	if err := journal.SaveRun(ctx, runs[0]); err != nil {
		t.Fatal(err)
	}
	if n, err := e.Tick(ctx); err != nil || n != 1 || steps != "ship" {
		t.Errorf("the run that slept: %d %v, steps %q", n, err, steps)
	}
	dir := t.TempDir()
	for name, text := range map[string]string{"0001_notes.up.sql": "CREATE TABLE notes (id INTEGER PRIMARY KEY AUTOINCREMENT, text TEXT);", "0002_more.up.sql": "ALTER TABLE notes ADD COLUMN author TEXT;"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if done, err := db.NewMigrator(conn, dir).Migrate(ctx); err != nil || len(done) != 1 || !strings.Contains(done[0], "0002_more") {
		t.Errorf("migrations: %v %v", done, err)
	}
}
