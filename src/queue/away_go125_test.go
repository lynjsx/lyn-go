//go:build go1.25

package queue_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/lynjsx/lyn-go/src/queue"
)

// awayDriver is a queue in a database that can be away.
type awayDriver struct {
	*queue.MemoryDriver
	pops []time.Time
	acks int
	away func() error
}

func (d *awayDriver) Pop(ctx context.Context, q string) (*queue.Envelope, error) {
	d.pops = append(d.pops, time.Now())
	if err := d.away(); err != nil {
		return nil, err
	}
	return d.MemoryDriver.Pop(ctx, q)
}
func (d *awayDriver) Ack(context.Context, queue.Envelope) error     { d.acks++; return d.away() }
func (d *awayDriver) Release(context.Context, queue.Envelope) error { return d.away() }
func (d *awayDriver) Extend(context.Context, queue.Envelope) error  { return nil }
func (d *awayDriver) ReservationTimeout() time.Duration             { return time.Minute }

// While the database is away a worker asks less and less often, and at the usual pace again once it answers.
func TestAWorkerWaitsLongerForAQueueThatIsAway(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		drv := &awayDriver{MemoryDriver: queue.NewMemoryDriver()}
		drv.away = func() error {
			if time.Since(start) < time.Minute {
				return errors.New("connection refused")
			}
			return nil
		}
		m := queue.NewManager(drv)
		m.OnError = func(error) {}
		w := &queue.Worker{Manager: m, Concurrency: 1, PollInterval: 100 * time.Millisecond}
		ctx, stop := context.WithTimeout(t.Context(), 70*time.Second)
		defer stop()
		w.Start(ctx)
		<-ctx.Done()
		synctest.Wait()
		away := slices.IndexFunc(drv.pops, func(at time.Time) bool { return at.Sub(start) >= time.Minute })
		if away < 5 || away > 25 {
			t.Errorf("asked %d times in the minute it was away", away)
		}
		if gap := drv.pops[away].Sub(drv.pops[away-1]); gap > 5*time.Second {
			t.Errorf("the longest wait was %s", gap)
		}
		if again := len(drv.pops) - away; again < 45 {
			t.Errorf("asked %d times after it came back", again)
		}
	})
}

// A job that was done while its database is away for a moment doesn't run a second time.
func TestAWorkerNotesTheEndOfAJobLater(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		drv := &awayDriver{MemoryDriver: queue.NewMemoryDriver()}
		drv.away = func() error {
			if s := time.Since(start); s >= 2*time.Second && s < 8*time.Second {
				return errors.New("connection refused")
			}
			return nil
		}
		m := queue.NewManager(drv)
		var reported []error
		m.OnError = func(err error) { reported = append(reported, err) }
		queue.RegisterOn(m, "slow", func(context.Context, slowJob) error { time.Sleep(3 * time.Second); return nil })
		if _, err := m.Dispatch(t.Context(), slowJob{}); err != nil {
			t.Fatal(err)
		}
		ctx, stop := context.WithTimeout(t.Context(), 20*time.Second)
		defer stop()
		(&queue.Worker{Manager: m, Concurrency: 1}).Start(ctx)
		<-ctx.Done()
		synctest.Wait()
		if len(reported) != 0 || drv.acks < 3 {
			t.Errorf("reported %v after %d tries", reported, drv.acks)
		}
	})
}

// tableDriver is a queue whose jobs stay stored while they run, for as long as their reservation.
type tableDriver struct {
	mu         sync.Mutex
	jobs       map[string]*queue.Envelope
	failed     []string
	token      int
	pops, ends int
	away       func(what string) error
}

func (d *tableDriver) do(ctx context.Context, what string, fn func() error) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err := d.away(what); err != nil {
		return err
	}
	return fn()
}

func (d *tableDriver) Push(ctx context.Context, env queue.Envelope) error {
	return d.do(ctx, "push", func() error { d.jobs[env.ID] = &env; return nil })
}

func (d *tableDriver) Pop(ctx context.Context, q string) (job *queue.Envelope, err error) {
	err = d.do(ctx, "pop", func() error {
		for _, env := range d.jobs {
			if time.Since(env.ReservedAt) >= d.ReservationTimeout() && !env.AvailableAt.After(time.Now()) {
				d.token++
				d.pops++
				env.ReservedBy, env.ReservedAt = fmt.Sprint(d.token), time.Now()
				got := *env
				env.Attempts++
				job = &got
				return nil
			}
		}
		return nil
	})
	return job, err
}

// end runs fn for a job that env still has.
func (d *tableDriver) end(ctx context.Context, what string, env queue.Envelope, fn func(*queue.Envelope)) error {
	return d.do(ctx, what, func() error {
		d.ends++
		job := d.jobs[env.ID]
		if job == nil || job.ReservedBy != env.ReservedBy {
			return queue.ErrReservationLost
		}
		fn(job)
		return nil
	})
}

func (d *tableDriver) Ack(ctx context.Context, env queue.Envelope) error {
	return d.end(ctx, "ack", env, func(*queue.Envelope) { delete(d.jobs, env.ID) })
}

func (d *tableDriver) Release(ctx context.Context, env queue.Envelope) error {
	return d.end(ctx, "release", env, func(job *queue.Envelope) {
		*job = env
		job.ReservedBy, job.ReservedAt = "", time.Time{}
	})
}

func (d *tableDriver) Fail(ctx context.Context, env queue.Envelope, _ error) error {
	return d.end(ctx, "fail", env, func(*queue.Envelope) { delete(d.jobs, env.ID); d.failed = append(d.failed, env.ID) })
}

func (d *tableDriver) Extend(ctx context.Context, env queue.Envelope) error {
	return d.do(ctx, "extend", func() error { d.jobs[env.ID].ReservedAt = time.Now(); return nil })
}
func (d *tableDriver) ReservationTimeout() time.Duration                 { return 5 * time.Minute }
func (d *tableDriver) Pending(context.Context) ([]queue.Envelope, error) { return nil, nil }
func (d *tableDriver) Failed(context.Context) ([]queue.FailedJob, error) { return nil, nil }
func (d *tableDriver) RetryFailed(context.Context, string) error         { return nil }

type outcome struct {
	ran      int
	reported []error
	drv      *tableDriver
}

// work lets a worker run one job, which ends with jobErr after three seconds, for as long as forTime. away tells what
// the queue answers to a question at that time.
func work(t *testing.T, forTime time.Duration, tries int, jobErr error, away func(what string, at time.Duration) error, during func(d *tableDriver)) outcome {
	t.Helper()
	start := time.Now()
	out := outcome{drv: &tableDriver{jobs: map[string]*queue.Envelope{}}}
	out.drv.away = func(what string) error { return away(what, time.Since(start)) }
	m := queue.NewManager(out.drv)
	var mu sync.Mutex
	m.OnError = func(err error) { mu.Lock(); out.reported = append(out.reported, err); mu.Unlock() }
	queue.RegisterOn(m, "slow", func(context.Context, slowJob) error {
		mu.Lock()
		out.ran++
		mu.Unlock()
		time.Sleep(3 * time.Second)
		return jobErr
	})
	if _, err := m.Dispatch(t.Context(), slowJob{}, queue.WithMaxTries(tries)); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithTimeout(t.Context(), forTime)
	defer stop()
	if during != nil {
		go during(out.drv)
	}
	(&queue.Worker{Manager: m, Concurrency: 2}).Start(ctx) // returns when every end is stored or given up
	return out
}

var errAway = errors.New("connection refused")

// The database is away for longer than a worker waits, and longer than the job's reservation: the worker goes on with
// other jobs meanwhile, and the job doesn't run again when the database is back. The same for each way a job can end.
func TestTheEndOfAJobIsKeptWhileTheWorkerLives(t *testing.T) {
	for name, c := range map[string]struct {
		tries     int
		err       error
		what      string
		ran, left int
		failed    int
	}{
		"done":        {1, nil, "ack", 1, 0, 0},
		"failed":      {1, errors.New("no paper"), "fail", 1, 0, 1},
		"tried again": {2, errors.New("no paper"), "release", 2, 0, 1},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				down := func(_ string, at time.Duration) error { // everything is away for 20 minutes
					if at > 2*time.Second && at < 20*time.Minute {
						return errAway
					}
					return nil
				}
				got := work(t, 40*time.Minute, c.tries, c.err, down, nil)
				if got.ran != c.ran || len(got.drv.jobs) != c.left || len(got.drv.failed) != c.failed {
					t.Errorf("the database was away: ran %d times, left %v, failed %v", got.ran, got.drv.jobs, got.drv.failed)
				}
				// Only the end can't be stored: the same worker gets the job again and knows how it ended
				refused := func(what string, at time.Duration) error {
					if what == c.what && at < 20*time.Minute {
						return errAway
					}
					return nil
				}
				got = work(t, 40*time.Minute, c.tries, c.err, refused, nil)
				if got.ran != c.ran || len(got.drv.jobs) != c.left || len(got.drv.failed) != c.failed || got.drv.pops <= c.ran {
					t.Errorf("the end was refused: ran %d times, taken %d times, left %v, failed %v", got.ran, got.drv.pops, got.drv.jobs, got.drv.failed)
				}
				// The worker isn't given the job again: it stores the end all the same
				if c.what == "release" {
					return
				}
				busy := func(what string, at time.Duration) error {
					if what == c.what && at < 20*time.Minute || what == "pop" && at > time.Second {
						return errAway
					}
					return nil
				}
				got = work(t, 40*time.Minute, c.tries, c.err, busy, nil)
				if got.ran != 1 || len(got.drv.jobs) != 0 || len(got.drv.failed) != c.failed {
					t.Errorf("no job is given away: ran %d times, left %v, failed %v", got.ran, got.drv.jobs, got.drv.failed)
				}
			})
		})
	}
}

// Storing the end would be wrong once another worker has the job: it isn't told, and tried no more.
func TestTheEndOfAJobThatAnotherWorkerHas(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		got := work(t, time.Hour, 1, nil, func(what string, at time.Duration) error {
			if what == "ack" && at < 10*time.Minute || what == "pop" && at > time.Second {
				return errAway
			}
			return nil
		}, func(d *tableDriver) {
			time.Sleep(6 * time.Minute)
			d.mu.Lock()
			defer d.mu.Unlock()
			for _, env := range d.jobs {
				env.ReservedBy, env.Attempts = "another", env.Attempts+1
			}
		})
		lost := 0
		for _, err := range got.reported {
			if errors.Is(err, queue.ErrReservationLost) {
				lost++
			}
		}
		if len(got.drv.jobs) != 1 || lost != 1 {
			t.Errorf("left %v, reported %v", got.drv.jobs, got.reported)
		}
		if got.drv.ends != 1 {
			t.Errorf("it asked %d times after the queue was back", got.drv.ends)
		}
		// The other one had it and died: how it ended here isn't the end of that try
		got = work(t, time.Hour, 3, nil, func(what string, at time.Duration) error {
			if what == "ack" && at < 20*time.Minute || what == "pop" && at > time.Second && at < 18*time.Minute {
				return errAway
			}
			return nil
		}, func(d *tableDriver) {
			time.Sleep(6 * time.Minute)
			d.mu.Lock()
			defer d.mu.Unlock()
			for _, env := range d.jobs {
				env.ReservedBy, env.ReservedAt, env.Attempts = "another", time.Now(), env.Attempts+1
			}
		})
		if got.ran != 2 || len(got.drv.jobs) != 0 {
			t.Errorf("ran %d times, left %v", got.ran, got.drv.jobs)
		}
	})
}

// A worker that is asked to stop still stores how its job ended; with the database away it tries once more and goes.
func TestAWorkerThatStopsStoresTheEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		got := work(t, 2*time.Second, 1, nil, func(string, time.Duration) error { return nil }, nil)
		if got.ran != 1 || len(got.drv.jobs) != 0 || len(got.reported) != 0 {
			t.Errorf("ran %d, left %v, reported %v", got.ran, got.drv.jobs, got.reported)
		}
		start := time.Now()
		got = work(t, time.Minute, 1, nil, func(what string, _ time.Duration) error {
			if what == "ack" {
				return errAway
			}
			return nil
		}, nil)
		if took := time.Since(start); len(got.drv.jobs) != 1 || took > time.Minute+10*time.Second || !errors.Is(got.reported[len(got.reported)-1], errAway) {
			t.Errorf("after %s: left %v, reported %v", took, got.drv.jobs, got.reported)
		}
	})
}
