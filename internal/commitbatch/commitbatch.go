// Package commitbatch limits what the writes of one transaction tell after its COMMIT: with thousands of them, one
// event for each channel says the same as one for each row.
package commitbatch

import (
	"context"
	"sync"
)

// limit is how many events of a transaction are told one by one.
const limit = 1000

type key struct{}

type batch struct {
	mu    sync.Mutex
	count int
	told  map[string]bool
}

// With returns ctx for the callbacks of one transaction.
func With(ctx context.Context) context.Context { return context.WithValue(ctx, key{}, &batch{}) }

// Take reports how the next event on channel is told: one by one, once for all that are left on the channel, or, as
// that was done already, not at all. Outside such a callback each event is told.
func Take(ctx context.Context, channel string) (each, once bool) {
	b, _ := ctx.Value(key{}).(*batch)
	if b == nil {
		return true, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.count < limit {
		b.count++
		return true, false
	}
	if b.told[channel] {
		return false, false
	}
	if b.told == nil {
		b.told = map[string]bool{}
	}
	b.told[channel] = true
	return false, true
}
