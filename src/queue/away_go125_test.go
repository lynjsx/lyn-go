//go:build go1.25

package queue_test

import (
	"context"
	"errors"
	"slices"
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
