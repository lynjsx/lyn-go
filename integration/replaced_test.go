package integration

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/src/auth"
	"github.com/lynjsx/lyn-go/src/cache"
	"github.com/lynjsx/lyn-go/src/live"
	"github.com/lynjsx/lyn-go/src/notify"
	"github.com/lynjsx/lyn-go/src/queue"
	"github.com/lynjsx/lyn-go/src/workflow"
)

// A database put in the place of the app's while a server and a worker run has none of Lyn's own tables: they are made
// there, and everything goes on.
func TestLynsTablesInAReplacedDatabase(t *testing.T) {
	ctx := ctxT(t, time.Minute)
	dir := t.TempDir()
	file := filepath.Join(dir, "app.sqlite")
	noteFile(t, file, "first")
	const options = "?_pragma=busy_timeout(5000)"
	server, other := openFile(t, file, options), openFile(t, file, options)

	store := cache.NewDatabaseStore(server)
	hub := live.NewDatabaseTransport(server)
	sender := &notify.Dispatcher{DB: server}
	journal := workflow.NewDatabaseJournal(server)
	engine := workflow.NewEngine(journal)
	workflow.RegisterOn(engine, "ship", func(*workflow.Run, int) error { return nil })
	auth.DefaultPermissions.SetDB(server)
	t.Cleanup(func() { auth.DefaultPermissions.SetDB(nil) })
	jobs := queue.NewManager(queue.NewDatabaseDriver(server))

	worker := queue.NewManager(queue.NewDatabaseDriver(other))
	worker.OnError = func(err error) { t.Logf("worker: %v", err) }
	ran := make(chan int, 10)
	queue.RegisterOn(worker, "it.job", func(_ context.Context, j itJob) error { ran <- j.N; return nil })
	queue.RegisterOn(jobs, "it.job", func(context.Context, itJob) error { return nil })
	stop, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		(&queue.Worker{Manager: worker, Queues: []string{"default"}, PollInterval: 20 * time.Millisecond}).Start(stop)
	}()
	defer func() { cancel(); <-done }()

	last := int64(0)
	for round := range 3 {
		if round > 0 { // the first copy has the app's own table, the second one is an empty file
			next := filepath.Join(dir, fmt.Sprint("next", round))
			if round == 1 {
				noteFile(t, next, "copy")
			} else if err := os.WriteFile(next, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(next, file); err != nil {
				t.Fatal(err)
			}
		}
		check := func(what string, err error) {
			t.Helper()
			if err != nil {
				t.Errorf("round %d, %s: %v", round, what, err)
			}
		}
		check("cache", store.Put(ctx, "k", []byte("v"), 0))
		v, err := store.Get(ctx, "k")
		check("cache", err)
		if string(v) != "v" {
			t.Errorf("round %d: cache %q", round, v)
		}
		id, err := hub.Publish(ctx, "orders", "change", round)
		check("live events", err)
		if id <= last {
			t.Errorf("round %d: event %d after %d", round, id, last)
		}
		last = id
		check("notifications", sender.Send(ctx, notify.Recipient{UserID: "1"}, notify.Notification{Title: "Hi", Channels: []string{"database"}}))
		_, err = engine.Start(ctx, "ship", round)
		check("workflow", err)
		_, err = auth.CreateRole(ctx, "Editor", "editor", "", []string{"posts.write"})
		check("roles", err)
		if roles, err := auth.ListRoles(ctx); err != nil || len(roles) != 1 {
			t.Errorf("round %d: roles %v %v", round, roles, err)
		}
		_, err = jobs.Dispatch(ctx, itJob{N: round})
		check("dispatch", err)
		select {
		case n := <-ran:
			if n != round {
				t.Errorf("round %d: job %d ran", round, n)
			}
		case <-time.After(20 * time.Second):
			t.Fatalf("round %d: the worker didn't run the job", round)
		}
	}
}
