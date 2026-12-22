package integration

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/src/db"
	"github.com/lynjsx/lyn-go/src/queue"
)

type itJob struct {
	N int `json:"n"`
}

const workers = 8

func newWorkerManager(conn *db.Connection, vis time.Duration, handle func(ctx context.Context, j itJob) error) (*queue.Manager, *queue.DatabaseDriver) {
	drv := queue.NewDatabaseDriver(conn)
	drv.VisibilityTimeout = vis
	m := queue.NewManager(drv)
	m.BaseBackoff = time.Millisecond
	m.MaxBackoff = time.Millisecond
	m.OnError = func(error) {}
	queue.RegisterOn(m, "it.job", handle)
	return m, drv
}

// TestQueueConcurrentPopClaimsEachJobOnce races 8 separate pools on Pop (fresh tables, so the 8 drivers
// also race on CREATE TABLE / ALTER / CREATE INDEX) and checks no job is claimed twice and none is lost.
func TestQueueConcurrentPopClaimsEachJobOnce(t *testing.T) {
	forEachEngine(t, func(t *testing.T, e engine) {
		conns := e.openN(t, workers)
		reset(t, conns[0])
		ctx := ctxT(t, 2*time.Minute)
		const jobs = 300

		drivers := make([]*queue.DatabaseDriver, workers)
		for i := range drivers {
			drivers[i] = queue.NewDatabaseDriver(conns[i])
		}
		// Concurrent first use: every driver creates/upgrades the schema at the same time.
		var wg sync.WaitGroup
		errs := make(chan error, workers)
		for i := range drivers {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				_, err := drivers[i].Pending(ctx)
				errs <- err
			}(i)
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatalf("concurrent ensureTables: %v", err)
			}
		}

		now := time.Now().Add(-time.Second)
		for i := 0; i < jobs; i++ {
			if err := drivers[i%workers].Push(ctx, queue.Envelope{
				ID: fmt.Sprintf("job-%04d", i), Name: "it.job", Queue: "default", Payload: []byte(`{}`),
				MaxTries: 3, Priority: i % 3, AvailableAt: now, CreatedAt: now,
			}); err != nil {
				t.Fatalf("push: %v", err)
			}
		}

		var mu sync.Mutex
		claimed := map[string]int{}
		var popErrs atomic.Int64
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func(d *queue.DatabaseDriver) {
				defer wg.Done()
				misses := 0
				for misses < 20 {
					env, err := d.Pop(ctx, "default")
					if err != nil {
						popErrs.Add(1)
						t.Errorf("pop: %v", err)
						return
					}
					if env == nil {
						misses++ // lost every claim race this round, or the queue is drained
						time.Sleep(5 * time.Millisecond)
						continue
					}
					misses = 0
					if env.ReservedBy == "" || env.Attempts != 0 {
						t.Errorf("claimed %s with ReservedBy=%q Attempts=%d", env.ID, env.ReservedBy, env.Attempts)
					}
					mu.Lock()
					claimed[env.ID]++
					mu.Unlock()
				}
			}(drivers[w])
		}
		wg.Wait()
		if popErrs.Load() > 0 {
			t.FailNow()
		}
		if len(claimed) != jobs {
			t.Fatalf("claimed %d distinct jobs, want %d (jobs lost)", len(claimed), jobs)
		}
		for id, n := range claimed {
			if n != 1 {
				t.Errorf("job %s claimed %d times", id, n)
			}
		}
		pending, err := drivers[0].Pending(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range pending {
			if p.ReservedBy == "" || p.Attempts != 1 {
				t.Errorf("job %s after claim: ReservedBy=%q Attempts=%d", p.ID, p.ReservedBy, p.Attempts)
			}
		}
		if len(pending) != jobs {
			t.Fatalf("pending = %d, want %d reserved rows", len(pending), jobs)
		}
	})
}

// TestQueueWorkersProcessEachJobExactlyOnce runs 8 Managers (one pool each, 2 goroutines per Worker) while
// jobs are still being dispatched; with succeeding handlers every job runs exactly once and the tables end empty.
func TestQueueWorkersProcessEachJobExactlyOnce(t *testing.T) {
	forEachEngine(t, func(t *testing.T, e engine) {
		conns := e.openN(t, workers)
		reset(t, conns[0])
		ctx := ctxT(t, 2*time.Minute)
		const jobs = 400

		var mu sync.Mutex
		runs := map[int]int{}
		var processed atomic.Int64
		handle := func(_ context.Context, j itJob) error {
			mu.Lock()
			runs[j.N]++
			mu.Unlock()
			processed.Add(1)
			return nil
		}
		managers := make([]*queue.Manager, workers)
		for i := range managers {
			managers[i], _ = newWorkerManager(conns[i], time.Minute, handle)
		}
		// Dispatch half before the workers start, half while they run.
		for i := 0; i < jobs/2; i++ {
			if _, err := managers[i%workers].Dispatch(ctx, itJob{N: i}, queue.WithPriority(i%4)); err != nil {
				t.Fatalf("dispatch: %v", err)
			}
		}
		wctx, stop := context.WithCancel(ctx)
		var wg sync.WaitGroup
		for _, m := range managers {
			wg.Add(1)
			go func(m *queue.Manager) {
				defer wg.Done()
				(&queue.Worker{Manager: m, Concurrency: 2, PollInterval: 10 * time.Millisecond}).Start(wctx)
			}(m)
		}
		var dwg sync.WaitGroup
		for w := 0; w < 4; w++ {
			dwg.Add(1)
			go func(w int) {
				defer dwg.Done()
				for i := jobs/2 + w; i < jobs; i += 4 {
					if _, err := managers[w].Dispatch(ctx, itJob{N: i}); err != nil {
						t.Errorf("dispatch: %v", err)
					}
				}
			}(w)
		}
		dwg.Wait()
		waitFor(t, 90*time.Second, "all jobs processed", func() bool { return processed.Load() >= jobs })
		time.Sleep(300 * time.Millisecond) // let a hypothetical duplicate delivery surface
		stop()
		wg.Wait()

		if len(runs) != jobs {
			t.Fatalf("%d distinct jobs ran, want %d", len(runs), jobs)
		}
		for n, c := range runs {
			if c != 1 {
				t.Errorf("job %d ran %d times", n, c)
			}
		}
		if got := countRows(t, conns[0], "_lyn_jobs"); got != 0 {
			t.Errorf("_lyn_jobs has %d rows left, want 0", got)
		}
		if got := countRows(t, conns[0], "_lyn_failed_jobs"); got != 0 {
			t.Errorf("_lyn_failed_jobs has %d rows, want 0", got)
		}
	})
}

// TestQueueExpiredReservationIsRedelivered simulates a worker that dies after Pop: once the reservation
// is older than VisibilityTimeout another worker reclaims it; the dead worker's token is fenced off.
func TestQueueExpiredReservationIsRedelivered(t *testing.T) {
	forEachEngine(t, func(t *testing.T, e engine) {
		connA, connB := e.open(t), e.open(t)
		reset(t, connA)
		ctx := ctxT(t, time.Minute)
		const vis = 2 * time.Second
		a, b := queue.NewDatabaseDriver(connA), queue.NewDatabaseDriver(connB)
		a.VisibilityTimeout, b.VisibilityTimeout = vis, vis

		now := time.Now().Add(-time.Second)
		if err := a.Push(ctx, queue.Envelope{ID: "crashy", Name: "it.job", Queue: "default", Payload: []byte(`{"n":1}`),
			MaxTries: 5, AvailableAt: now, CreatedAt: now}); err != nil {
			t.Fatal(err)
		}
		first, err := a.Pop(ctx, "default")
		if err != nil || first == nil {
			t.Fatalf("first pop = %v, %v", first, err)
		}
		// Heartbeat in the same second as the claim must succeed (MySQL reports 0 changed rows there).
		if err := a.Extend(ctx, *first); err != nil {
			t.Fatalf("extend right after claim: %v", err)
		}
		if again, err := b.Pop(ctx, "default"); err != nil || again != nil {
			t.Fatalf("pop while reserved = %v, %v; want nothing", again, err)
		}

		var second *queue.Envelope
		waitFor(t, 3*vis, "reservation to expire", func() bool {
			second, err = b.Pop(ctx, "default")
			if err != nil {
				t.Fatal(err)
			}
			return second != nil
		})
		if second.ID != "crashy" || second.Attempts != 1 || second.ReservedBy == first.ReservedBy {
			t.Fatalf("redelivered %+v (first token %s)", second, first.ReservedBy)
		}
		// The crashed worker's token no longer owns the job.
		for name, call := range map[string]func() error{
			"extend":  func() error { return a.Extend(ctx, *first) },
			"release": func() error { return a.Release(ctx, *first) },
			"fail":    func() error { return a.Fail(ctx, *first, errors.New("late")) },
		} {
			if err := call(); !errors.Is(err, queue.ErrReservationLost) {
				t.Errorf("stale %s = %v, want ErrReservationLost", name, err)
			}
		}
		if err := b.Extend(ctx, *second); err != nil {
			t.Fatalf("owner extend: %v", err)
		}
		if err := b.Ack(ctx, *second); err != nil {
			t.Fatal(err)
		}
		if got := countRows(t, connA, "_lyn_jobs"); got != 0 {
			t.Fatalf("_lyn_jobs rows = %d after ack", got)
		}
		if got := countRows(t, connA, "_lyn_failed_jobs"); got != 0 {
			t.Fatalf("stale Fail dead-lettered the job: %d failed rows", got)
		}
	})
}

// TestQueueHeartbeatKeepsLongJobReserved runs a job longer than VisibilityTimeout: the Manager's heartbeat
// keeps it reserved, so a competing worker never gets it and it runs once without heartbeat errors.
func TestQueueHeartbeatKeepsLongJobReserved(t *testing.T) {
	forEachEngine(t, func(t *testing.T, e engine) {
		conns := e.openN(t, 3)
		reset(t, conns[0])
		ctx := ctxT(t, time.Minute)
		const vis = 2 * time.Second
		var runs atomic.Int64
		var hbErrs sync.Map
		wctx, stop := context.WithCancel(ctx)
		defer stop()
		managers := make([]*queue.Manager, len(conns))
		for i := range managers {
			managers[i], _ = newWorkerManager(conns[i], vis, func(ctx context.Context, j itJob) error {
				runs.Add(1)
				select {
				case <-time.After(5 * time.Second):
				case <-ctx.Done():
				}
				return nil
			})
			managers[i].OnError = func(err error) {
				// (the row can be gone, and the workers stopped, before the server's answer to the Ack is here)
				if wctx.Err() == nil || !errors.Is(err, context.Canceled) {
					hbErrs.Store(err.Error(), true)
				}
			}
		}
		if _, err := managers[0].Dispatch(ctx, itJob{N: 1}); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		for _, m := range managers {
			wg.Add(1)
			go func(m *queue.Manager) {
				defer wg.Done()
				(&queue.Worker{Manager: m, Concurrency: 1, PollInterval: 50 * time.Millisecond}).Start(wctx)
			}(m)
		}
		waitFor(t, 30*time.Second, "long job acked", func() bool {
			return runs.Load() >= 1 && countRows(t, conns[0], "_lyn_jobs") == 0
		})
		stop()
		wg.Wait()
		if n := runs.Load(); n != 1 {
			t.Errorf("long job ran %d times, want 1", n)
		}
		hbErrs.Range(func(k, _ any) bool {
			t.Errorf("worker error: %v", k)
			return true
		})
	})
}

// TestQueueRetryAndDeadLetter covers backoff retries, dead-lettering after MaxTries, a reclaimed job that
// already used its tries, RetryFailed (also raced by 6 pools) and concurrent PushUnique deduplication.
func TestQueueRetryAndDeadLetter(t *testing.T) {
	forEachEngine(t, func(t *testing.T, e engine) {
		conns := e.openN(t, 6)
		reset(t, conns[0])
		ctx := ctxT(t, time.Minute)

		var attempts sync.Map // n -> *atomic.Int64
		handle := func(_ context.Context, j itJob) error {
			v, _ := attempts.LoadOrStore(j.N, new(atomic.Int64))
			n := v.(*atomic.Int64).Add(1)
			switch j.N {
			case 1: // flaky: fails once, then succeeds
				if n == 1 {
					return errors.New("transient")
				}
				return nil
			case 2: // always fails
				return fmt.Errorf("boom %d", n)
			}
			return nil
		}
		m, drv := newWorkerManager(conns[0], time.Minute, handle)
		if _, err := m.Dispatch(ctx, itJob{N: 1}, queue.WithMaxTries(3)); err != nil {
			t.Fatal(err)
		}
		poisonID, err := m.Dispatch(ctx, itJob{N: 2}, queue.WithMaxTries(2), queue.WithPriority(7), queue.WithUniqueKey("poison"))
		if err != nil {
			t.Fatal(err)
		}
		waitFor(t, 20*time.Second, "queue drained", func() bool {
			_, _ = m.ProcessNext(ctx, "default")
			return countRows(t, conns[0], "_lyn_jobs") == 0
		})
		if n := loadAttempts(&attempts, 1); n != 2 {
			t.Errorf("flaky job ran %d times, want 2", n)
		}
		if n := loadAttempts(&attempts, 2); n != 2 {
			t.Errorf("poison job ran %d times, want 2", n)
		}
		failed, err := drv.Failed(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(failed) != 1 || failed[0].ID != poisonID || failed[0].Attempts != 2 || failed[0].MaxTries != 2 ||
			failed[0].Priority != 7 || failed[0].UniqueKey != "poison" || failed[0].Error != "boom 2" {
			t.Fatalf("failed jobs = %+v", failed)
		}

		// Six pools retry the same dead letter at once: exactly one wins, exactly one job is re-queued.
		var wins atomic.Int64
		var wg sync.WaitGroup
		for _, c := range conns {
			wg.Add(1)
			go func(c *db.Connection) {
				defer wg.Done()
				if err := queue.NewDatabaseDriver(c).RetryFailed(ctx, poisonID); err == nil {
					wins.Add(1)
				}
			}(c)
		}
		wg.Wait()
		if wins.Load() != 1 {
			t.Errorf("concurrent RetryFailed succeeded %d times, want 1", wins.Load())
		}
		pending, err := drv.Pending(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(pending) != 1 || pending[0].ID != poisonID || pending[0].Attempts != 0 || pending[0].MaxTries != 2 ||
			pending[0].UniqueKey != "poison" || pending[0].Priority != 7 {
			t.Fatalf("requeued = %+v", pending)
		}
		if got := countRows(t, conns[0], "_lyn_failed_jobs"); got != 0 {
			t.Fatalf("failed rows after retry = %d", got)
		}

		// A reclaimed job that already used MaxTries is dead-lettered with ErrMaxAttemptsExceeded unrun.
		if _, err := conns[0].Table("_lyn_jobs").WhereEq("id", poisonID).Update(ctx, map[string]any{
			"attempts": 2, "reserved_at": time.Now().Add(-time.Hour).Unix(), "reserved_by": "dead-worker",
		}); err != nil {
			t.Fatal(err)
		}
		before := loadAttempts(&attempts, 2)
		if ok, err := m.ProcessNext(ctx, "default"); !ok || !errors.Is(err, queue.ErrMaxAttemptsExceeded) {
			t.Fatalf("ProcessNext on exhausted reclaimed job = %v, %v", ok, err)
		}
		if loadAttempts(&attempts, 2) != before {
			t.Error("exhausted job was executed again")
		}
		if failed, _ := drv.Failed(ctx); len(failed) != 1 || failed[0].Attempts != 3 {
			t.Fatalf("failed after reclaim = %+v", failed)
		}

		// Eight dispatchers push the same unique key at once: one row, one ID.
		ids := make([]string, len(conns))
		for i, c := range conns {
			wg.Add(1)
			go func(i int, c *db.Connection) {
				defer wg.Done()
				dm, _ := newWorkerManager(c, time.Minute, handle)
				id, err := dm.Dispatch(ctx, itJob{N: 9}, queue.WithUniqueKey("only-once"))
				if err != nil {
					t.Errorf("unique dispatch: %v", err)
				}
				ids[i] = id
			}(i, c)
		}
		wg.Wait()
		for _, id := range ids[1:] {
			if id != ids[0] {
				t.Fatalf("PushUnique returned different ids %v", ids)
			}
		}
		n, err := conns[0].Table("_lyn_jobs").WhereEq("unique_key", "only-once").Count(ctx)
		if err != nil || n != 1 {
			t.Fatalf("unique rows = %d, %v", n, err)
		}
	})
}

func loadAttempts(m *sync.Map, n int) int64 {
	v, ok := m.Load(n)
	if !ok {
		return 0
	}
	return v.(*atomic.Int64).Load()
}
