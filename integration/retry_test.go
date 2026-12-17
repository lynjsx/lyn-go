package integration

import (
	"context"
	"errors"
	"testing"

	"github.com/lynjsx/lyn-go/src/queue"
)

type r2Job struct {
	ID string `json:"id"`
}

// Retrying is only for jobs that failed: a finished job, or one that was already put back, must not run
// a second time.
func TestRetryNeverRepeatsAFinishedJob(t *testing.T) {
	forEachEngine(t, func(t *testing.T, e engine) {
		testRetryOnce(t, queue.NewManager(queue.NewDatabaseDriver(e.open(t))), "r2_retry")
	})
}

func testRetryOnce(t *testing.T, m *queue.Manager, q string) {
	ctx := context.Background()
	runs, fail := 0, true
	queue.RegisterOn(m, "R2Job", func(context.Context, r2Job) error {
		runs++
		if fail {
			return errors.New("boom")
		}
		return nil
	})
	id, err := m.Dispatch(ctx, r2Job{}, queue.WithMaxTries(1), queue.OnQueue(q))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = m.ProcessNext(ctx, q)
	if err := m.Driver().RetryFailed(ctx, id); err != nil || runs != 1 {
		t.Fatalf("retry of the failed job: %v after %d runs", err, runs)
	}
	if err := m.Driver().RetryFailed(ctx, id); err == nil {
		t.Error("a job that is already queued again was retried")
	}
	fail = false
	_, _ = m.ProcessNext(ctx, q)
	if err := m.Driver().RetryFailed(ctx, id); err == nil {
		t.Error("a finished job was retried")
	}
	if ok, _ := m.ProcessNext(ctx, q); ok || runs != 2 {
		t.Errorf("ran %d times, want 2", runs)
	}
}
