package queue

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// A job whose end isn't stored runs again once its reservation is over. So a worker keeps the end of a job until the queue
// has it: it waits for a database that is away, goes on with other jobs when that takes long, and stores the end as soon
// as it can, for as long as it runs. Only when another worker has taken the job over is the end no longer this one's to
// tell (ErrReservationLost).

const (
	storeAway = 30 * time.Second // how long a worker waits for the queue before it goes on with other jobs
	storeTime = 30 * time.Second // the longest that one try takes
	stopTime  = 5 * time.Second  // ... and once the worker was asked to stop
)

// workerCtxKey holds the *sync.WaitGroup that a Worker waits for before it returns.
type workerCtxKey struct{}

// ending is how a job ended that the queue doesn't know yet.
type ending struct {
	env   Envelope
	what  string
	store func(ctx context.Context, env Envelope) error
	taken int // how often the queue has given the job away
}

// storing runs store, which isn't given up when ctx is canceled: a worker that is asked to stop, or a request whose
// visitor went away, still notes what it has done.
func storing(ctx context.Context, store func(ctx context.Context) error) error {
	on, cancel := context.WithTimeout(context.WithoutCancel(ctx), storeTime)
	defer cancel()
	defer context.AfterFunc(ctx, func() {
		select {
		case <-on.Done():
		case <-time.After(stopTime):
			cancel()
		}
	})()
	return store(on)
}

func (e *ending) try(ctx context.Context) error {
	return storing(ctx, func(ctx context.Context) error { return e.store(ctx, e.env) })
}

// noteEnd stores how a job ended. Outside a worker (a request waits) it tries once.
func (m *Manager) noteEnd(ctx context.Context, env Envelope, what string, store func(ctx context.Context, env Envelope) error) error {
	return m.note(ctx, &ending{env: env, what: what, store: store, taken: env.Attempts})
}

func (m *Manager) note(ctx context.Context, e *ending) error {
	err := e.try(ctx)
	if err == nil {
		return nil
	}
	end := time.Now().Add(storeAway)
	wg, _ := ctx.Value(workerCtxKey{}).(*sync.WaitGroup)
	for wait := 50 * time.Millisecond; wg != nil && !errors.Is(err, ErrReservationLost) && ctx.Err() == nil && time.Now().Before(end); wait = min(2*wait, 2*time.Second) {
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
		if err = e.try(ctx); err == nil {
			return nil
		}
	}
	err = fmt.Errorf("queue: %s job %s: %w", e.what, e.env.ID, err)
	if wg == nil || errors.Is(err, ErrReservationLost) || ctx.Err() != nil {
		return err
	}
	m.mu.Lock()
	if m.endings == nil {
		m.endings = map[string]*ending{}
	}
	m.endings[e.env.ID] = e
	m.mu.Unlock()
	wg.Add(1)
	go func() {
		defer wg.Done()
		m.storeLater(ctx, e)
	}()
	return fmt.Errorf("%w (the worker goes on trying)", err)
}

// storeLater tries to store e until that succeeds, the job is another worker's, or this one stops.
func (m *Manager) storeLater(ctx context.Context, e *ending) {
	for {
		select {
		case <-ctx.Done():
		case <-time.After(maxAway):
		}
		m.mu.RLock()
		mine := m.endings[e.env.ID] == e
		m.mu.RUnlock()
		if !mine {
			return // this worker got the job again: see ProcessNext
		}
		err := e.try(ctx)
		if err != nil && !errors.Is(err, ErrReservationLost) && ctx.Err() == nil {
			continue
		}
		m.mu.Lock()
		if m.endings[e.env.ID] == e {
			delete(m.endings, e.env.ID)
		} else {
			err = nil
		}
		m.mu.Unlock()
		if err != nil {
			m.reportError(fmt.Errorf("queue: %s job %s: %w", e.what, e.env.ID, err))
		}
		return
	}
}

// takeEnding is how env ended when it ran in this process before and the queue wasn't told; nil otherwise, also when
// somebody else has had the job since: each time it is taken counts as an attempt.
func (m *Manager) takeEnding(env *Envelope) *ending {
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.endings[env.ID]
	if e == nil || e.taken != env.Attempts {
		return nil
	}
	delete(m.endings, env.ID)
	again := *e // (storeLater may be reading e)
	again.env.ReservedBy, again.env.ReservedAt, again.taken = env.ReservedBy, env.ReservedAt, env.Attempts+1
	return &again
}
