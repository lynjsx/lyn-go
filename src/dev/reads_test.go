package dev

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
	"github.com/lynjsx/lyn-go/src/cache"
	"github.com/lynjsx/lyn-go/src/db"
	"github.com/lynjsx/lyn-go/src/live"
	"github.com/lynjsx/lyn-go/src/queue"
	"github.com/lynjsx/lyn-go/src/ui"
	"github.com/lynjsx/lyn-go/src/workflow"
)

// Everything the app keeps is in a database that has no tables yet. Looking at any page of Studio or the Admin Console
// makes none: not of the queue, the cache, events, workflows, migrations or roles.
func TestReadsCreateNothing(t *testing.T) {
	var mu sync.Mutex
	var wrote []string
	conn := fnDB(t, "fnsqlite", func(q string, _ []driver.NamedValue) ([]string, [][]driver.Value, error) {
		switch word, _, _ := strings.Cut(strings.TrimSpace(q), " "); {
		case isTableList(q):
			return []string{"name"}, nil, nil
		case word == "SELECT":
			return nil, nil, errors.New("no such table")
		case word != "PRAGMA" || strings.Contains(q, "=") && q != "PRAGMA foreign_keys = ON" && q != "PRAGMA busy_timeout = 5000": // (what db.Connect sets)
			mu.Lock()
			wrote = append(wrote, q)
			mu.Unlock()
		}
		return nil, nil, nil
	})
	s := contractStudio(t)
	s.DB = conn
	s.Migrator = db.NewMigrator(conn, "", db.Migration{Name: "001_a", UpSQL: "CREATE TABLE a (id INT)"})
	oldStore, oldDriver := cache.Default(), queue.Default.Driver()
	t.Cleanup(func() {
		cache.Use(oldStore)
		queue.UseDriver(oldDriver)
		live.Default.Reset()
	})
	cache.Use(cache.NewDatabaseStore(conn))
	queue.UseDriver(queue.NewDatabaseDriver(conn))
	live.UseTransport(live.NewDatabaseTransport(conn))
	useWorkflows(t, workflow.NewDatabaseJournal(conn))
	for action, guard := range studioActions {
		if guard != guardRead || strings.HasPrefix(action, "ui/remote") {
			continue
		}
		want := http.StatusOK
		switch address := action; address {
		case "db/rows":
			action, want = "db/rows?table=users", http.StatusNotFound
		case "mail/message", "workflows/run", "traces/trace":
			action, want = address+"?id=1", http.StatusNotFound
		}
		code, m, w := callStudio(t, s, "GET", action, "", nil)
		if code != want || code == http.StatusOK && m["error"] != nil {
			t.Errorf("%s = %d %s", action, code, w.Body.String())
		}
	}
	mgr := auth.NewManager(auth.NewMemoryUserProvider(&auth.User{ID: "1", Name: "Ada"}))
	mgr.Sessions = auth.NewSessionStore()
	perms := auth.NewPermissionManager(mgr)
	perms.SetDB(conn)
	a := openConsole(t, AdminOptions{Auth: mgr, Permissions: perms}, lyn.NewApp())
	for _, action := range []string{"schema", "docs", "rbac", "rbac/inspect?userId=1&check=a.b"} {
		if code, _, w := adminCall(t, a, "GET", action, nil); code != http.StatusOK {
			t.Errorf("%s = %d %s", action, code, w.Body.String())
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(wrote) != 0 {
		t.Errorf("reading wrote %q", wrote)
	}
}

// What a driver's message repeats of its address isn't shown, in failures and refusals, in Studio and the console.
func TestErrorsOfActionsHideSecrets(t *testing.T) {
	const address = "app:S3cr/et@1@db.internal"
	conn := fnDB(t, "fnsqlite", func(string, []driver.NamedValue) ([]string, [][]driver.Value, error) {
		return nil, nil, errors.New("dial " + address + ": refused")
	})
	hidden := func(what string, code, want int, body string) {
		t.Helper()
		if code != want || strings.Contains(body, "S3cr") || !strings.Contains(body, "••••••••@") {
			t.Errorf("%s = %d %s", what, code, body)
		}
	}
	app := lyn.NewApp()
	app.Routes, app.Server = lyn.NewRouteTable(), lyn.NewServerRegistry()
	mgr := auth.NewManager(nil)
	mgr.Sessions = auth.NewSessionStore()
	perms := auth.NewPermissionManager(mgr)
	perms.SetDB(conn)
	a := openConsole(t, AdminOptions{Auth: mgr, Permissions: perms}, app)
	lyn.AdminRegister("fails", func() error { return errors.New("no answer from redis://" + address) }, lyn.AdminMeta{Group: "Ops"})
	lyn.AdminRegister("refuses", func() error { return lyn.NewRpcError("not with "+address, http.StatusConflict) }, lyn.AdminMeta{Group: "Ops"})
	for _, c := range []struct {
		method, action string
		body           any
		status         int
	}{
		{"GET", "rbac", nil, 500}, {"GET", "rbac/inspect?userId=1", nil, 500},
		{"POST", "rbac/permissions", map[string]any{"key": "a.b"}, 422}, {"DELETE", "rbac/permissions", map[string]any{"key": "a.b"}, 422},
		{"POST", "rbac/roles", map[string]any{"name": "R"}, 422}, {"POST", "rbac/roles", map[string]any{"id": 1, "name": "R"}, 422}, {"DELETE", "rbac/roles", map[string]any{"id": 1}, 422},
		{"POST", "rbac/groups", map[string]any{"name": "G"}, 422}, {"DELETE", "rbac/groups", map[string]any{"id": 1}, 422},
		{"POST", "invoke", map[string]any{"id": "registered:fails"}, 500}, {"POST", "invoke", map[string]any{"id": "registered:refuses"}, 409},
	} {
		code, _, w := adminCall(t, a, c.method, c.action, c.body)
		hidden(c.method+" "+c.action, code, c.status, w.Body.String())
	}

	s := contractStudio(t)
	old := queue.Default.Driver()
	t.Cleanup(func() { queue.UseDriver(old) })
	queue.UseDriver(queue.NewDatabaseDriver(conn))
	for _, action := range []string{"queue/work", "queue/retry", "queue/forget"} {
		code, _, w := callStudio(t, s, "POST", action, `{"id":"job_1"}`, nil)
		hidden(action, code, 500, w.Body.String())
	}
	ui.RemoteFetcher = func(string) (int, []byte, error) { return 0, nil, errors.New("proxy http://" + address + " refused") }
	ui.ResetRemote()
	t.Cleanup(func() { ui.RemoteFetcher = nil; ui.ResetRemote() })
	for action, want := range map[string]int{"ui/remote?repo=a/b": 502, "ui/remote/preview?repo=a/b&file=c.lyng": 502, "ui/remote/demo?repo=a/b&file=c.lyng&demo=d.lyng": 500} {
		w := httptest.NewRecorder()
		r := studioReq("GET", "/_lyn/studio/api/"+action, "", true)
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		r.Header.Set("Sec-Fetch-Dest", "iframe")
		s.ServeHTTP(w, r)
		hidden(action, w.Code, want, w.Body.String())
	}
}

// The failed jobs are the newest 50, newest first, whatever order the driver lists them in; and one that isn't there is
// not a database that doesn't answer.
func TestTheNewestFailedJobs(t *testing.T) {
	s := contractStudio(t)
	old := queue.Default.Driver()
	t.Cleanup(func() { queue.UseDriver(old) })
	for name, newestFirst := range map[string]bool{"as in memory": false, "as in a database": true} {
		d := &listedFailures{MemoryDriver: queue.NewMemoryDriver()}
		for i := range 60 {
			at := i
			if newestFirst {
				at = 59 - i
			}
			d.failed = append(d.failed, queue.FailedJob{Envelope: queue.Envelope{ID: fmt.Sprint("job_", at), Name: "j"}, FailedAt: time.Unix(int64(1000+at), 0)})
		}
		queue.UseDriver(d)
		_, m, _ := callStudio(t, s, "GET", "queue", "", nil)
		list := m["failed"].([]any)
		if len(list) != 50 || list[0].(map[string]any)["jobId"] != "job_59" || list[49].(map[string]any)["jobId"] != "job_10" {
			t.Errorf("%s: %d, from %v to %v", name, len(list), list[0], list[len(list)-1])
		}
		if d.failed[0].ID != map[bool]string{false: "job_0", true: "job_59"}[newestFirst] {
			t.Errorf("%s: the driver's own list was sorted", name)
		}
		if code, _, _ := callStudio(t, s, "POST", "queue/retry", `{"id":"job_7"}`, nil); code != 500 {
			t.Errorf("%s: a job that is there and can't be retried = %d", name, code)
		}
		if code, _, _ := callStudio(t, s, "POST", "queue/retry", `{"id":"job_70"}`, nil); code != 404 {
			t.Errorf("%s: no such job = %d", name, code)
		}
	}
}

type listedFailures struct {
	*queue.MemoryDriver
	failed []queue.FailedJob
}

func (d *listedFailures) Failed(context.Context) ([]queue.FailedJob, error) { return d.failed, nil }

func (d *listedFailures) RetryFailed(context.Context, string) error { return errors.New("can't") }
