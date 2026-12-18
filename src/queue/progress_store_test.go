package queue_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/src/cache"
	"github.com/lynjsx/lyn-go/src/queue"
)

type slowJob struct{}

// Two managers stand for two processes: the worker's and the web server's.
func TestProgressIsSharedThroughAStore(t *testing.T) {
	store := cache.NewFileStore(t.TempDir())
	worker, web := queue.NewManager(nil), queue.NewManager(nil)
	worker.ProgressStore, web.ProgressStore = store, store

	worker.ReportProgress("j1", 40, "Wrote page 2 of 5", map[string]string{"file": "a.csv"})
	info, ok := web.Progress("j1")
	if !ok || info.Progress != 40 || info.Message != "Wrote page 2 of 5" || info.Status != "running" {
		t.Fatalf("Progress in the other process = %+v, %v", info, ok)
	}
	if res, _ := info.Result.(map[string]any); res["file"] != "a.csv" {
		t.Errorf("result = %v", info.Result)
	}
	// The newer of what this process and the others wrote
	time.Sleep(2 * time.Millisecond)
	web.ReportProgress("j1", 60, "again")
	if info, _ := worker.Progress("j1"); info.Progress != 60 {
		t.Errorf("progress = %d, want the newer 60", info.Progress)
	}
	if _, ok := web.Progress("nobody"); ok {
		t.Error("progress of an unknown job")
	}
	if _, ok := queue.NewManager(nil).Progress("j1"); ok {
		t.Error("without a store, another manager's progress")
	}
}

// In production the JSON of a ProgressInfo hides the error from browsers; Go code in the other process must get it.
func TestSharedProgressOfAFailedJob(t *testing.T) {
	t.Setenv("APP_ENV", "production")
	store := cache.NewMemoryStore()
	worker, web := queue.NewManager(nil), queue.NewManager(nil)
	worker.ProgressStore, web.ProgressStore = store, store
	worker.OnError = func(err error) { t.Error(err) }
	web.OnError = worker.OnError
	queue.RegisterOn(worker, "slow", func(ctx context.Context, _ slowJob) error {
		queue.ReportProgress(ctx, 10, "started")
		return errors.New("disk full at /srv/x")
	})
	id, err := worker.Dispatch(t.Context(), slowJob{}, queue.WithMaxTries(1))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := web.Progress(id); ok {
		t.Error("progress before the job ran")
	}
	if ran, _ := worker.ProcessNext(t.Context(), "default"); !ran {
		t.Fatal("no job ran")
	}
	if info, _ := web.Progress(id); info.Status != "failed" || !strings.Contains(info.Error, "disk full") {
		t.Errorf("progress = %+v", info)
	}
}

type brokenStore struct{ cache.Store }

func (brokenStore) Get(context.Context, string) ([]byte, error) { return nil, errors.New("store down") }
func (brokenStore) Put(context.Context, string, []byte, time.Duration) error {
	return errors.New("store down")
}

func TestABrokenProgressStoreDoesNotFailTheJob(t *testing.T) {
	m := queue.NewManager(nil)
	m.ProgressStore = brokenStore{}
	var reported []string
	m.OnError = func(err error) { reported = append(reported, err.Error()) }
	m.ReportProgress("j3", 50, "half")
	if info, ok := m.Progress("j3"); !ok || info.Progress != 50 {
		t.Errorf("progress = %+v, %v", info, ok)
	}
	if len(reported) != 2 || !strings.Contains(reported[0], "store down") {
		t.Errorf("reported = %q", reported)
	}
}
