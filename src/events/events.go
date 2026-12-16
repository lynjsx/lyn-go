package events

import (
	"context"
	"fmt"
	"log"
	"reflect"
	"runtime/debug"
	"sync"
)

type listenerFunc func(ctx context.Context, event any) error

// Bus is a type-safe in-process domain event bus supporting sync, async, and test fake modes.
type Bus struct {
	mu         sync.RWMutex
	listeners  map[reflect.Type][]listenerFunc
	fakeMode   bool
	dispatched []any
	onAsyncErr func(ctx context.Context, event any, err error)
}

// OnAsyncError sets the handler that receives errors returned by (or panics
// recovered from) listeners run via DispatchAsync. When unset, they are logged
// with log.Printf. Passing nil restores the default.
func (b *Bus) OnAsyncError(fn func(ctx context.Context, event any, err error)) {
	b.mu.Lock()
	b.onAsyncErr = fn
	b.mu.Unlock()
}

// Default is the global domain Event Bus.
var Default = NewBus()

func NewBus() *Bus {
	return &Bus{listeners: make(map[reflect.Type][]listenerFunc)}
}

// Listen registers a typed event listener for event struct E on Default.
func Listen[E any](fn func(ctx context.Context, event E) error) {
	ListenOn(Default, fn)
}

// ListenOn registers a typed event listener on a specific Bus.
func ListenOn[E any](b *Bus, fn func(ctx context.Context, event E) error) {
	var zero E
	t := reflect.TypeOf(zero)
	b.mu.Lock()
	defer b.mu.Unlock()
	b.listeners[t] = append(b.listeners[t], func(ctx context.Context, ev any) error {
		return fn(ctx, ev.(E))
	})
}

// Dispatch fires event synchronously to all registered listeners on Default.
func Dispatch(ctx context.Context, event any) error {
	return Default.Dispatch(ctx, event)
}

func (b *Bus) Dispatch(ctx context.Context, event any) error {
	b.mu.RLock()
	if b.fakeMode {
		b.mu.RUnlock()
		b.mu.Lock()
		b.dispatched = append(b.dispatched, event)
		b.mu.Unlock()
		return nil
	}
	list := append([]listenerFunc(nil), b.listeners[reflect.TypeOf(event)]...)
	b.mu.RUnlock()

	for _, fn := range list {
		if err := fn(ctx, event); err != nil {
			return err
		}
	}
	return nil
}

// DispatchAsync invokes all registered listeners concurrently in goroutines.
// A listener panic is recovered (it never crashes the process); panics and
// returned errors are passed to the OnAsyncError handler (default: logged).
func (b *Bus) DispatchAsync(ctx context.Context, event any) {
	b.mu.RLock()
	if b.fakeMode {
		b.mu.RUnlock()
		b.mu.Lock()
		b.dispatched = append(b.dispatched, event)
		b.mu.Unlock()
		return
	}
	list := append([]listenerFunc(nil), b.listeners[reflect.TypeOf(event)]...)
	onErr := b.onAsyncErr
	b.mu.RUnlock()

	for _, fn := range list {
		go func(h listenerFunc) {
			var err error
			defer func() {
				if r := recover(); r != nil {
					err = fmt.Errorf("events: async listener for %T panicked: %v\n%s", event, r, debug.Stack())
				}
				if err == nil {
					return
				}
				if onErr != nil {
					onErr(ctx, event, err)
					return
				}
				log.Printf("events: async listener for %T failed: %v", event, err)
			}()
			err = h(ctx, event)
		}(fn)
	}
}

// Fake enables test fake mode on Default (recording events without invoking listeners).
func Fake() *Bus {
	Default.EnableFake()
	return Default
}

func (b *Bus) EnableFake() {
	b.mu.Lock()
	b.fakeMode = true
	b.dispatched = nil
	b.mu.Unlock()
}

func (b *Bus) Reset() {
	b.mu.Lock()
	b.fakeMode = false
	b.dispatched = nil
	b.listeners = make(map[reflect.Type][]listenerFunc)
	b.mu.Unlock()
}

// DispatchedOf returns all recorded events of type E captured while in Fake mode.
func DispatchedOf[E any](b *Bus) []E {
	b.mu.RLock()
	defer b.mu.RUnlock()
	var out []E
	for _, ev := range b.dispatched {
		if typed, ok := ev.(E); ok {
			out = append(out, typed)
		}
	}
	return out
}
