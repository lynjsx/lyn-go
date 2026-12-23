package queue

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// H-40: progress is published to browsers (docs/queue.md). The error text of a failed job, with whatever host, path or
// SQL it names, stays on the server: in development too, where a visitor can come through a tunnel. An error made for
// visitors keeps its message.
func TestH40JobErrorsStayOnTheServer(t *testing.T) {
	for _, env := range []string{"", "production"} {
		t.Setenv("APP_ENV", env)
		info := ProgressInfo{JobID: "7", Status: "failed", Progress: 40, Error: "dial tcp 10.1.2.3:5432: connection refused"}
		b, err := json.Marshal(info)
		if want := `{"jobId":"7","status":"failed","progress":40,"error":"The job failed","updatedAt":"0001-01-01T00:00:00Z"}`; err != nil || string(b) != want {
			t.Errorf("APP_ENV=%q: %s %v", env, b, err)
		}
		info.PublicError = "The file is too large"
		if b, err = json.Marshal(info); err != nil || !strings.Contains(string(b), `"error":"The file is too large"`) || strings.Contains(string(b), "publicError") {
			t.Errorf("APP_ENV=%q: %s %v", env, b, err)
		}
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
