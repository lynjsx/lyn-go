package events_test

import (
	"context"
	"errors"
	"log"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lyn-framework/lyn-go/src/events"
)

type orderPlaced struct {
	ID     string
	Amount int
}

type userRegistered struct {
	Email string
}

func TestBusListenOnDispatchAndErrorPropagation(t *testing.T) {
	ctx := context.Background()
	bus := events.NewBus()

	// Dispatch with no listeners should succeed.
	if err := bus.Dispatch(ctx, orderPlaced{ID: "none"}); err != nil {
		t.Fatalf("expected nil error with no listeners, got %v", err)
	}

	var calls []string
	events.ListenOn(bus, func(_ context.Context, ev orderPlaced) error {
		calls = append(calls, "first:"+ev.ID)
		return nil
	})
	events.ListenOn(bus, func(_ context.Context, ev orderPlaced) error {
		calls = append(calls, "second:"+ev.ID)
		return nil
	})
	events.ListenOn(bus, func(_ context.Context, ev userRegistered) error {
		calls = append(calls, "user:"+ev.Email)
		return nil
	})

	if err := bus.Dispatch(ctx, orderPlaced{ID: "ord-1", Amount: 42}); err != nil {
		t.Fatalf("unexpected dispatch error: %v", err)
	}
	if len(calls) != 2 || calls[0] != "first:ord-1" || calls[1] != "second:ord-1" {
		t.Fatalf("unexpected listener calls: %v", calls)
	}

	// Error propagation: second listener errors and third must not run.
	errBoom := errors.New("listener failed")
	bus2 := events.NewBus()
	thirdCalled := false
	events.ListenOn(bus2, func(_ context.Context, ev orderPlaced) error {
		return nil
	})
	events.ListenOn(bus2, func(_ context.Context, ev orderPlaced) error {
		return errBoom
	})
	events.ListenOn(bus2, func(_ context.Context, ev orderPlaced) error {
		thirdCalled = true
		return nil
	})

	err := bus2.Dispatch(ctx, orderPlaced{ID: "ord-2"})
	if !errors.Is(err, errBoom) {
		t.Fatalf("expected errBoom, got %v", err)
	}
	if thirdCalled {
		t.Fatal("subsequent listener must not be invoked after error")
	}
}

func TestBusDispatchAsync(t *testing.T) {
	ctx := context.Background()
	bus := events.NewBus()

	var wg sync.WaitGroup
	var count atomic.Int32
	wg.Add(2)

	events.ListenOn(bus, func(_ context.Context, ev orderPlaced) error {
		defer wg.Done()
		count.Add(int32(ev.Amount))
		return nil
	})
	events.ListenOn(bus, func(_ context.Context, ev orderPlaced) error {
		defer wg.Done()
		count.Add(int32(ev.Amount * 2))
		return errors.New("ignored async error")
	})

	bus.DispatchAsync(ctx, orderPlaced{ID: "async-1", Amount: 10})

	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for async listeners")
	}
	if got := count.Load(); got != 30 {
		t.Fatalf("expected combined async count 30, got %d", got)
	}
}

func TestBusFakeDispatchedOfAndReset(t *testing.T) {
	ctx := context.Background()
	bus := events.NewBus()

	listenerRan := false
	events.ListenOn(bus, func(_ context.Context, ev orderPlaced) error {
		listenerRan = true
		return nil
	})

	bus.EnableFake()
	if err := bus.Dispatch(ctx, orderPlaced{ID: "f1", Amount: 100}); err != nil {
		t.Fatalf("unexpected error in fake Dispatch: %v", err)
	}
	bus.DispatchAsync(ctx, orderPlaced{ID: "f2", Amount: 200})
	if err := bus.Dispatch(ctx, userRegistered{Email: "ada@lyn.dev"}); err != nil {
		t.Fatalf("unexpected error in fake Dispatch: %v", err)
	}

	if listenerRan {
		t.Fatal("listener should not run while in fake mode")
	}

	orders := events.DispatchedOf[orderPlaced](bus)
	if len(orders) != 2 || orders[0].ID != "f1" || orders[1].ID != "f2" {
		t.Fatalf("unexpected DispatchedOf[orderPlaced]: %+v", orders)
	}
	users := events.DispatchedOf[userRegistered](bus)
	if len(users) != 1 || users[0].Email != "ada@lyn.dev" {
		t.Fatalf("unexpected DispatchedOf[userRegistered]: %+v", users)
	}

	// Reset clears fake mode, dispatched history, and listeners.
	bus.Reset()
	if got := events.DispatchedOf[orderPlaced](bus); len(got) != 0 {
		t.Fatalf("expected empty dispatched list after Reset, got %+v", got)
	}

	ranAfterReset := false
	events.ListenOn(bus, func(_ context.Context, ev orderPlaced) error {
		ranAfterReset = true
		return nil
	})
	if err := bus.Dispatch(ctx, orderPlaced{ID: "live"}); err != nil {
		t.Fatalf("unexpected error after Reset: %v", err)
	}
	if !ranAfterReset || listenerRan {
		t.Fatalf("expected only post-reset listener to run: ranAfterReset=%v oldRan=%v", ranAfterReset, listenerRan)
	}
}

func TestDefaultPackageHelpers(t *testing.T) {
	ctx := context.Background()
	events.Default.Reset()
	defer events.Default.Reset()

	got := ""
	events.Listen(func(_ context.Context, ev userRegistered) error {
		got = ev.Email
		return nil
	})
	if err := events.Dispatch(ctx, userRegistered{Email: "grace@lyn.dev"}); err != nil {
		t.Fatalf("unexpected package Dispatch error: %v", err)
	}
	if got != "grace@lyn.dev" {
		t.Fatalf("expected grace@lyn.dev, got %q", got)
	}

	fakeBus := events.Fake()
	if fakeBus != events.Default {
		t.Fatal("Fake() should return events.Default")
	}
	if err := events.Dispatch(ctx, userRegistered{Email: "fake@lyn.dev"}); err != nil {
		t.Fatalf("unexpected error in Default fake mode: %v", err)
	}
	if got != "grace@lyn.dev" {
		t.Fatalf("listener should not have run in Default fake mode, got %q", got)
	}
	recorded := events.DispatchedOf[userRegistered](fakeBus)
	if len(recorded) != 1 || recorded[0].Email != "fake@lyn.dev" {
		t.Fatalf("unexpected recorded Default events: %+v", recorded)
	}
}

// Regression: a panicking async listener used to crash the whole process.
func TestDispatchAsyncRecoversPanicsAndReportsErrors(t *testing.T) {
	ctx := context.Background()
	bus := events.NewBus()
	got := make(chan error, 4)
	bus.OnAsyncError(func(_ context.Context, ev any, err error) {
		if _, ok := ev.(orderPlaced); !ok {
			t.Errorf("unexpected event %T", ev)
		}
		got <- err
	})
	events.ListenOn(bus, func(context.Context, orderPlaced) error { panic("listener bug") })
	events.ListenOn(bus, func(context.Context, orderPlaced) error { return errors.New("listener failed") })
	events.ListenOn(bus, func(context.Context, orderPlaced) error { return nil })
	bus.DispatchAsync(ctx, orderPlaced{ID: "p"})

	var msgs []string
	for i := 0; i < 2; i++ {
		select {
		case err := <-got:
			msgs = append(msgs, err.Error())
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for async errors, got %v", msgs)
		}
	}
	joined := strings.Join(msgs, "|")
	if !strings.Contains(joined, "panicked: listener bug") || !strings.Contains(joined, "listener failed") {
		t.Fatalf("unexpected async errors: %v", msgs)
	}

	// Default handler (nil) logs instead of crashing.
	var buf syncBuffer
	log.SetOutput(&buf)
	defer log.SetOutput(os.Stderr)
	bus.OnAsyncError(nil)
	bus.DispatchAsync(ctx, orderPlaced{ID: "q"})
	deadline := time.Now().Add(2 * time.Second)
	for {
		s := buf.String()
		if strings.Contains(s, "panicked: listener bug") && strings.Contains(s, "listener failed") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected default logging of async failures, got %q", s)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

type syncBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}
