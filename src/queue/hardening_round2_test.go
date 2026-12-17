package queue

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// H-40: progress is published to browsers (docs/queue.md). In production the error text of a failed job,
// with whatever host, path or SQL it names, must stay on the server.
func TestH40JobErrorsStayOnTheServerInProduction(t *testing.T) {
	info := ProgressInfo{JobID: "7", Status: "failed", Progress: 40, Error: "dial tcp 10.1.2.3:5432: connection refused"}
	b, err := json.Marshal(info)
	if err != nil || !strings.Contains(string(b), "10.1.2.3") {
		t.Fatalf("development: %s %v", b, err)
	}
	t.Setenv("APP_ENV", "production")
	b, err = json.Marshal(info)
	if err != nil || strings.Contains(string(b), "10.1.2.3") || !strings.Contains(string(b), `"status":"failed"`) || !strings.Contains(string(b), `"progress":40`) {
		t.Fatalf("production: %s %v", b, err)
	}
	if !strings.Contains(string(b), `"error":"`) {
		t.Fatalf("the page can't tell that the job failed: %s", b)
	}
}

type r2Job struct {
	ID string `json:"id"`
}

// Retrying is only for jobs that failed: a finished job, or one that was already put back, must not run
// a second time.
func TestRetryNeverRepeatsAFinishedJob(t *testing.T) {
	m, q := NewManager(NewMemoryDriver()), "default"
	ctx := context.Background()
	runs, fail := 0, true
	RegisterOn(m, "R2Job", func(context.Context, r2Job) error {
		runs++
		if fail {
			return errors.New("boom")
		}
		return nil
	})
	id, err := m.Dispatch(ctx, r2Job{}, WithMaxTries(1), OnQueue(q))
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
