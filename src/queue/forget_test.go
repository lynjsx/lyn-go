package queue_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/src/cache"
	"github.com/lynjsx/lyn-go/src/queue"
)

// failThree leaves three failed jobs on m, and one that waits.
func failThree(t *testing.T, m *queue.Manager) []string {
	t.Helper()
	ctx := context.Background()
	queue.RegisterOn(m, "doomed", func(_ context.Context, j relJob) error { return fmt.Errorf("no %d", j.N) })
	var ids []string
	for i := range 3 {
		id, err := m.Dispatch(ctx, relJob{N: i}, queue.WithMaxTries(1))
		if err != nil {
			t.Fatal(err)
		}
		if ok, _ := m.ProcessNext(ctx, "default"); !ok {
			t.Fatal("nothing processed")
		}
		ids = append(ids, id)
	}
	if _, err := m.Dispatch(ctx, relJob{N: 9}, queue.WithDelay(time.Hour)); err != nil {
		t.Fatal(err)
	}
	return ids
}

func failedIDs(t *testing.T, m *queue.Manager) string {
	t.Helper()
	list, err := m.Driver().Failed(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, f := range list {
		ids = append(ids, f.ID)
	}
	return strings.Join(ids, " ")
}

// ForgetFailed and FlushFailed do the same in memory and in the database, and leave waiting jobs alone.
func TestForgetAndFlushFailedJobs(t *testing.T) {
	ctx := context.Background()
	dbm, _, _ := newDBManager(t, "forget")
	for name, m := range map[string]*queue.Manager{"memory": queue.NewManager(queue.NewMemoryDriver()), "database": dbm} {
		t.Run(name, func(t *testing.T) {
			ids := failThree(t, m)
			if gone, err := m.ForgetFailed(ctx, ids[1]); err != nil || !gone {
				t.Fatalf("forget: %v %v", gone, err)
			}
			for _, id := range []string{ids[1], "", "nobody", "x' OR '1'='1"} {
				if gone, err := m.ForgetFailed(ctx, id); err != nil || gone {
					t.Errorf("forgot %q, which isn't there: %v %v", id, gone, err)
				}
			}
			if left := failedIDs(t, m); !strings.Contains(left, ids[0]) || !strings.Contains(left, ids[2]) || strings.Contains(left, ids[1]) {
				t.Errorf("left: %s", left)
			}
			if n, err := m.FlushFailed(ctx); err != nil || n != 2 {
				t.Errorf("flushed %d %v", n, err)
			}
			if n, err := m.FlushFailed(ctx); err != nil || n != 0 {
				t.Errorf("flushed again %d %v", n, err)
			}
			if left := failedIDs(t, m); left != "" {
				t.Errorf("left after the flush: %s", left)
			}
			if waiting, err := m.Driver().Pending(ctx); err != nil || len(waiting) != 1 {
				t.Errorf("waiting: %d %v", len(waiting), err)
			}
		})
	}
}

func TestForgetAndFlushFailedJobsErrors(t *testing.T) {
	ctx := context.Background()
	m, _, stub := newDBManager(t, "forget_errs")
	failThree(t, m)
	stub.deleteErr = errors.New("disk full")
	if gone, err := m.ForgetFailed(ctx, "x"); gone || err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Errorf("forget: %v %v", gone, err)
	}
	if n, err := m.FlushFailed(ctx); n != 0 || err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Errorf("flush: %d %v", n, err)
	}

	broken, _, brokenStub := newDBManager(t, "forget_schema")
	brokenStub.createErrFor = "_lyn_failed_jobs"
	if _, err := broken.ForgetFailed(ctx, "x"); err == nil {
		t.Error("forget without its table")
	}
	if _, err := broken.FlushFailed(ctx); err == nil {
		t.Error("flush without its table")
	}

	// A driver of the app's own that can't delete says so
	plain := queue.NewManager(struct{ queue.Driver }{queue.NewMemoryDriver()})
	if _, err := plain.ForgetFailed(ctx, "x"); err == nil || !strings.Contains(err.Error(), "can't delete failed jobs") {
		t.Errorf("forget: %v", err)
	}
	if _, err := plain.FlushFailed(ctx); err == nil || !strings.Contains(err.Error(), "can't delete failed jobs") {
		t.Errorf("flush: %v", err)
	}
}

// ProgressRetention is how long the others can read a finished job's progress.
func TestProgressRetention(t *testing.T) {
	ctx := context.Background()
	store := &ttlStore{Store: cache.NewMemoryStore(), ttl: map[string]time.Duration{}}
	m := queue.NewManager(queue.NewMemoryDriver())
	m.ProgressStore, m.ProgressRetention = store, 5*time.Minute
	queue.RegisterOn(m, "short", func(ctx context.Context, _ relJob) error { queue.ReportProgress(ctx, 50, "half"); return nil })
	id, err := m.Dispatch(ctx, relJob{})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := m.ProcessNext(ctx, "default"); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if got := store.ttl["lyn:job-progress:"+id]; got != 5*time.Minute {
		t.Errorf("kept for %v", got)
	}
	// Another process reads it from the store; an answer about another job, or junk, counts as nothing
	other := queue.NewManager(queue.NewMemoryDriver())
	other.ProgressStore = store
	if info, ok := other.Progress(id); !ok || info.Status != "completed" {
		t.Errorf("progress: %+v %v", info, ok)
	}
	for _, junk := range []string{"", "nope", `{"job_id":"someone-else"}`, "null"} {
		_ = store.Put(ctx, "lyn:job-progress:odd", []byte(junk), time.Minute)
		if info, ok := other.Progress("odd"); ok {
			t.Errorf("%q counted as progress: %+v", junk, info)
		}
	}
}

type ttlStore struct {
	cache.Store
	ttl map[string]time.Duration
}

func (s *ttlStore) Put(ctx context.Context, key string, v []byte, ttl time.Duration) error {
	s.ttl[key] = ttl
	return s.Store.Put(ctx, key, v, ttl)
}
