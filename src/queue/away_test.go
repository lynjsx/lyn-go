package queue_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/cache"
	"github.com/lynjsx/lyn-go/src/db"
	"github.com/lynjsx/lyn-go/src/queue"
)

// Tables that are complete are only looked at: making them again is refused to a database user without that right, and on
// PostgreSQL the index waits for every transaction that is writing jobs.
func TestCompleteTablesAreNotMadeAgain(t *testing.T) {
	ctx := t.Context()
	conn, st := openQueueStubConn(t, "complete")
	if err := queue.NewDatabaseDriver(conn).Push(ctx, queue.Envelope{ID: "a", Name: "j", Queue: "default"}); err != nil {
		t.Fatal(err)
	}
	before := len(st.statements())
	if err := queue.NewDatabaseDriver(conn).Push(ctx, queue.Envelope{ID: "b", Name: "j", Queue: "default"}); err != nil {
		t.Fatal(err)
	}
	for _, s := range st.statements()[before:] {
		if strings.Contains(s, "CREATE") || strings.Contains(s, "ALTER") {
			t.Errorf("a second process ran %s", s)
		}
	}
	// Anything missing is made
	for name, take := range map[string]func(){
		"column": func() { st.missingCols["_lyn_failed_jobs.max_tries"] = true },
		"index":  func() { st.uniqueIdx = false },
		"table":  func() { delete(st.made, "_lyn_failed_jobs") },
	} {
		st.mu.Lock()
		take()
		st.mu.Unlock()
		if err := queue.NewDatabaseDriver(conn).Push(ctx, queue.Envelope{ID: name, Name: "j", Queue: "default"}); err != nil {
			t.Fatal(err)
		}
		if st.missingCols["_lyn_failed_jobs.max_tries"] || !st.uniqueIdx || !st.made["_lyn_failed_jobs"] {
			t.Errorf("the missing %s wasn't made", name)
		}
	}
}

// The database's file was put back or replaced while the program runs: its tables are made there too.
func TestTablesAreMadeAgainInAnotherDatabase(t *testing.T) {
	ctx := t.Context()
	conn, st := openQueueStubConn(t, "replaced")
	st.strict = true
	drv := queue.NewDatabaseDriver(conn)
	env := func(id string) queue.Envelope {
		return queue.Envelope{ID: id, Name: "j", Queue: "default", UniqueKey: id}
	}
	if err := drv.Push(ctx, env("a")); err != nil {
		t.Fatal(err)
	}
	replace := func() {
		st.mu.Lock()
		defer st.mu.Unlock()
		st.made, st.jobs, st.failed, st.uniqueIdx = map[string]bool{}, nil, nil, false
	}
	job, err := drv.Pop(ctx, "default")
	if err != nil || job == nil {
		t.Fatal(job, err)
	}
	replace()
	if err := drv.Ack(ctx, *job); err != nil {
		t.Errorf("the job's end: %v", err)
	}
	replace()
	if job, err := drv.Pop(ctx, "default"); err != nil || job != nil {
		t.Errorf("a look for jobs: %v %v", job, err)
	}
	replace()
	if err := drv.Push(ctx, env("b")); err != nil || len(st.jobs) != 1 {
		t.Errorf("a new job: %v, %d kept", err, len(st.jobs))
	}
	// Another process makes the tables between the failure and the look for them: nothing is lost either
	st.raced = true
	replace()
	if err := drv.Push(ctx, env("c")); err != nil || len(st.jobs) != 1 {
		t.Errorf("a new job beside another process: %v, %d kept", err, len(st.jobs))
	}
	replace()
	if job, err := drv.Pop(ctx, "default"); err != nil || job != nil {
		t.Errorf("a look for jobs beside another process: %v %v", job, err)
	}
	st.raced = false
	// Another error with the tables in their place isn't tried again
	st.insertErr = errors.New("disk full")
	if err := drv.Push(ctx, env("d")); err == nil {
		t.Error("a full disk went unnoticed")
	}
	st.insertErr = nil
	// Inside the app's transaction the error is the app's to handle
	replace()
	_ = conn.TransactionWithOptions(ctx, db.TxOptions{}, func(tx context.Context) error {
		if _, err := drv.Pop(tx, "default"); err == nil || len(st.made) != 0 {
			t.Errorf("in a transaction: %v, tables %v", err, st.made)
		}
		return nil
	})
}

// The end of a job is stored by the worker that has it, and by no other; a job that is gone needs no end.
func TestOnlyTheWorkerThatHasAJobEndsIt(t *testing.T) {
	ctx := t.Context()
	conn, st := openQueueStubConn(t, "whose")
	drv := queue.NewDatabaseDriver(conn)
	if err := drv.Push(ctx, queue.Envelope{ID: "a", Name: "j", Queue: "default"}); err != nil {
		t.Fatal(err)
	}
	job, err := drv.Pop(ctx, "default")
	if err != nil || job == nil {
		t.Fatal(job, err)
	}
	st.mu.Lock()
	st.jobs[0]["reserved_by"] = "another"
	st.mu.Unlock()
	if err := drv.Ack(ctx, *job); !errors.Is(err, queue.ErrReservationLost) || len(st.jobs) != 1 {
		t.Errorf("another worker's job: %v, %d left", err, len(st.jobs))
	}
	job.ReservedBy = "another"
	for range 2 {
		if err := drv.Ack(ctx, *job); err != nil || len(st.jobs) != 0 {
			t.Errorf("its own job: %v, %d left", err, len(st.jobs))
		}
	}
}

type parcel struct {
	To string `json:"to"`
}

// A job whose data is gone fails; it doesn't run with an empty address.
func TestAJobWithoutItsDataFails(t *testing.T) {
	for _, payload := range []string{"", "null", " null "} {
		m := queue.NewManager(queue.NewMemoryDriver())
		ran := false
		queue.RegisterOn(m, "parcel", func(context.Context, parcel) error { ran = true; return nil })
		if err := m.Driver().Push(t.Context(), queue.Envelope{ID: "1", Name: "parcel", Queue: "default", Payload: []byte(payload), MaxTries: 1}); err != nil {
			t.Fatal(err)
		}
		_, _ = m.ProcessNext(t.Context(), "default")
		failed, _ := m.Driver().Failed(t.Context())
		if ran || len(failed) != 1 || !strings.Contains(failed[0].Error, "it has no data") {
			t.Errorf("payload %q: ran %v, failed %+v", payload, ran, failed)
		}
	}
	// Jobs that may be nothing still run with it
	m := queue.NewManager(queue.NewMemoryDriver())
	ran := 0
	queue.RegisterOn(m, "list", func(_ context.Context, l []string) error { ran++; return nil })
	_ = m.Driver().Push(t.Context(), queue.Envelope{ID: "1", Name: "list", Queue: "default", Payload: []byte("null"), MaxTries: 1})
	if _, err := m.ProcessNext(t.Context(), "default"); err != nil || ran != 1 {
		t.Errorf("a list: ran %d, %v", ran, err)
	}
}

// An error made for visitors keeps its message for the browser, also from the worker's process.
func TestThePublicPartOfAJobsError(t *testing.T) {
	store := cache.NewMemoryStore()
	worker, web := queue.NewManager(nil), queue.NewManager(nil)
	worker.ProgressStore, web.ProgressStore = store, store
	queue.RegisterOn(worker, "slow", func(ctx context.Context, _ slowJob) error {
		queue.ReportProgress(ctx, 10, "started")
		return lyn.NewRpcError("The file has no rows", 422)
	})
	id, err := worker.Dispatch(t.Context(), slowJob{}, queue.WithMaxTries(1))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = worker.ProcessNext(t.Context(), "default")
	for name, m := range map[string]*queue.Manager{"worker": worker, "web": web} {
		info, _ := m.Progress(id)
		if b, err := info.MarshalJSON(); err != nil || !strings.Contains(string(b), `"error":"The file has no rows"`) {
			t.Errorf("%s: %s %v", name, b, err)
		}
	}
}
