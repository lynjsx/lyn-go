package integration

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/src/workflow"
)

func seedRun(t *testing.T, j *workflow.DatabaseJournal, id string) {
	t.Helper()
	now := time.Now()
	if err := j.SaveRun(context.Background(), workflow.RunState{ID: id, Name: "it.lease", Status: workflow.StatusSleeping,
		CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatalf("seed run: %v", err)
	}
}

// TestWorkflowLeaseSingleHolder has 8 journals (separate pools) contend for one run's lease for 2s: the
// holder renews it (a same-millisecond renewal changes nothing on MySQL) and nobody else ever holds it at
// the same time.
func TestWorkflowLeaseSingleHolder(t *testing.T) {
	forEachEngine(t, func(t *testing.T, e engine) {
		conns := e.openN(t, workers)
		reset(t, conns[0])
		ctx := ctxT(t, time.Minute)
		journals := make([]*workflow.DatabaseJournal, workers)
		for i := range journals {
			journals[i] = workflow.NewDatabaseJournal(conns[i])
		}
		seedRun(t, journals[0], "wf_lease")

		var holder atomic.Value
		holder.Store("")
		var acquisitions, overlaps atomic.Int64
		deadline := time.Now().Add(2 * time.Second)
		var wg sync.WaitGroup
		for i, j := range journals {
			wg.Add(1)
			go func(i int, j *workflow.DatabaseJournal) {
				defer wg.Done()
				owner := fmt.Sprintf("owner-%d", i)
				for time.Now().Before(deadline) {
					got, err := j.AcquireRun(ctx, "wf_lease", owner, 5*time.Second)
					if err != nil {
						t.Errorf("acquire: %v", err)
						return
					}
					if !got {
						time.Sleep(time.Millisecond)
						continue
					}
					acquisitions.Add(1)
					if !holder.CompareAndSwap("", owner) {
						overlaps.Add(1)
						t.Errorf("%s acquired the lease while %v held it", owner, holder.Load())
						return
					}
					for k := 0; k < 3; k++ { // immediate renewals by the holder must keep succeeding
						if ok, err := j.AcquireRun(ctx, "wf_lease", owner, 5*time.Second); !ok || err != nil {
							t.Errorf("%s renewal = %v, %v", owner, ok, err)
						}
					}
					time.Sleep(5 * time.Millisecond)
					holder.Store("")
					if err := j.ReleaseRun(ctx, "wf_lease", owner); err != nil {
						t.Errorf("release: %v", err)
					}
				}
			}(i, j)
		}
		wg.Wait()
		if overlaps.Load() != 0 {
			t.Fatalf("%d overlapping leases", overlaps.Load())
		}
		if acquisitions.Load() < 10 {
			t.Fatalf("only %d acquisitions in 2s: lease handoff is not working", acquisitions.Load())
		}
		t.Logf("%d exclusive lease acquisitions across %d pools", acquisitions.Load(), workers)
	})
}

// TestWorkflowLeaseExpiryTakeover checks that an expired lease can be taken over and that the previous
// owner then can neither renew nor release the new owner's lease.
func TestWorkflowLeaseExpiryTakeover(t *testing.T) {
	forEachEngine(t, func(t *testing.T, e engine) {
		a, b := workflow.NewDatabaseJournal(e.open(t)), workflow.NewDatabaseJournal(e.open(t))
		reset(t, a.Conn)
		ctx := ctxT(t, time.Minute)
		seedRun(t, a, "wf_exp")
		if ok, err := a.AcquireRun(ctx, "wf_exp", "A", 300*time.Millisecond); !ok || err != nil {
			t.Fatalf("A acquire = %v, %v", ok, err)
		}
		if ok, err := b.AcquireRun(ctx, "wf_exp", "B", time.Minute); ok || err != nil {
			t.Fatalf("B acquire while A holds = %v, %v", ok, err)
		}
		time.Sleep(400 * time.Millisecond)
		if ok, err := b.AcquireRun(ctx, "wf_exp", "B", time.Minute); !ok || err != nil {
			t.Fatalf("B takeover = %v, %v", ok, err)
		}
		if ok, err := a.AcquireRun(ctx, "wf_exp", "A", time.Minute); ok || err != nil {
			t.Fatalf("A renewal after takeover = %v, %v", ok, err)
		}
		if err := a.ReleaseRun(ctx, "wf_exp", "A"); err != nil {
			t.Fatal(err)
		}
		if ok, _ := a.AcquireRun(ctx, "wf_exp", "C", time.Minute); ok {
			t.Fatal("stale owner's ReleaseRun cleared the new owner's lease")
		}
		if _, err := a.AcquireRun(ctx, "wf_missing", "A", time.Minute); err == nil {
			t.Fatal("AcquireRun on a missing run should fail")
		}
	})
}

// TestWorkflowConcurrentEnginesRunStepsOnce starts 16 sleeping runs, then 8 engines (separate pools) Tick
// concurrently, then all 8 Signal every run at once: each step body runs exactly once per run and never
// on two executors at the same time.
func TestWorkflowConcurrentEnginesRunStepsOnce(t *testing.T) {
	forEachEngine(t, func(t *testing.T, e engine) {
		conns := e.openN(t, workers)
		reset(t, conns[0])
		ctx := ctxT(t, 2*time.Minute)
		const runs = 16

		var mu sync.Mutex
		counts := map[string]int{} // runID/step -> executions
		active := map[string]int{} // runID -> concurrently executing steps
		var overlap atomic.Int64
		step := func(wf *workflow.Run, name string) error {
			_, err := workflow.Step(wf, name, func(context.Context) (int, error) {
				mu.Lock()
				counts[wf.ID+"/"+name]++
				active[wf.ID]++
				if active[wf.ID] > 1 {
					overlap.Add(1)
				}
				mu.Unlock()
				time.Sleep(15 * time.Millisecond)
				mu.Lock()
				active[wf.ID]--
				mu.Unlock()
				return 1, nil
			})
			return err
		}
		body := func(wf *workflow.Run, _ struct{}) error {
			if err := step(wf, "before"); err != nil {
				return err
			}
			if err := wf.Sleep("nap", time.Hour); err != nil {
				return err
			}
			if err := step(wf, "after"); err != nil {
				return err
			}
			if _, err := workflow.AwaitEvent[string](wf, "go"); err != nil {
				return err
			}
			return step(wf, "final")
		}
		later := func() time.Time { return time.Now().Add(2 * time.Hour) }
		engines := make([]*workflow.Engine, workers)
		for i := range engines {
			engines[i] = workflow.NewEngine(workflow.NewDatabaseJournal(conns[i]))
			engines[i].LeaseTTL = 10 * time.Second
			if i > 0 {
				engines[i].NowFunc = later // the sleep is over for every engine but the starter
			}
			workflow.RegisterOn(engines[i], "it.wf", body)
		}
		ids := make([]string, runs)
		for i := range ids {
			st, err := engines[0].Start(ctx, "it.wf", struct{}{})
			if err != nil || st.Status != workflow.StatusSleeping {
				t.Fatalf("start = %+v, %v", st, err)
			}
			ids[i] = st.ID
		}

		var wg sync.WaitGroup
		for _, eng := range engines[1:] {
			wg.Add(1)
			go func(eng *workflow.Engine) {
				defer wg.Done()
				for k := 0; k < 30; k++ {
					if _, err := eng.Tick(ctx); err != nil {
						t.Errorf("tick: %v", err)
						return
					}
				}
			}(eng)
		}
		wg.Wait()
		for _, id := range ids {
			st, err := engines[0].Store.LoadRun(ctx, id)
			if err != nil || st.Status != workflow.StatusWaitingEvent {
				t.Fatalf("run %s after ticks = %+v, %v", id, st, err)
			}
		}

		var delivered, refused atomic.Int64
		for _, eng := range engines[1:] {
			for _, id := range ids {
				wg.Add(1)
				go func(eng *workflow.Engine, id string) {
					defer wg.Done()
					_, err := eng.Signal(ctx, id, "go", "payload")
					switch {
					case err == nil:
						delivered.Add(1)
					case errors.Is(err, workflow.ErrNotWaiting):
						refused.Add(1)
					default:
						t.Errorf("signal %s: %v", id, err)
					}
				}(eng, id)
			}
		}
		wg.Wait()
		if delivered.Load() != runs || refused.Load() != runs*(workers-2) {
			t.Errorf("signals delivered=%d refused=%d, want %d and %d", delivered.Load(), refused.Load(), runs, runs*(workers-2))
		}
		for _, id := range ids {
			st, err := engines[0].Store.LoadRun(ctx, id)
			if err != nil || st.Status != workflow.StatusCompleted {
				t.Errorf("run %s = %+v, %v; want completed", id, st, err)
			}
			for _, s := range []string{"before", "after", "final"} {
				if n := counts[id+"/"+s]; n != 1 {
					t.Errorf("run %s step %s ran %d times", id, s, n)
				}
			}
		}
		if overlap.Load() != 0 {
			t.Errorf("%d steps ran concurrently on the same run", overlap.Load())
		}
		leased, err := conns[0].Table("_lyn_workflow_runs").Where("locked_by", "<>", "").Count(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if leased != 0 {
			t.Errorf("%d runs still leased after all executors finished", leased)
		}
	})
}
