package integration

import (
	"fmt"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/src/cache"
	"github.com/lynjsx/lyn-go/src/live"
)

// redisAddr is a real Redis: the root module's tests have a stand-in, which doesn't run the Lua script.
func redisAddr(t *testing.T) string {
	addr := os.Getenv("LYN_TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("LYN_TEST_REDIS_ADDR isn't set")
	}
	return addr
}

// Several processes publish to Redis at once: each event has a number of its own that isn't below the clock's, a page
// gets every one, and a Redis that lost its data goes on behind the numbers it gave.
func TestLiveEventsInRedis(t *testing.T) {
	addr := redisAddr(t)
	ctx := ctxT(t, time.Minute)
	prefix := fmt.Sprintf("lyn_it:%d", time.Now().UnixNano())
	open := func(prefix string, most int) *live.RedisTransport {
		tr := live.NewRedisTransport(addr, "", 0, prefix, most, time.Minute)
		t.Cleanup(func() { _ = tr.Close() })
		return tr
	}
	start := time.Now().UnixMilli()
	const processes, each = 6, 20
	var mu sync.Mutex
	var numbers []int64
	var wg sync.WaitGroup
	for p := range processes {
		tr := open(prefix, 1000)
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range each {
				id, err := tr.Publish(ctx, []string{"orders", "items"}[p%2], "change", map[string]any{"n": i, "text": `a "quoted" é`})
				if err != nil {
					t.Errorf("publish: %v", err)
					return
				}
				mu.Lock()
				numbers = append(numbers, id)
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	slices.Sort(numbers)
	if len(slices.Compact(slices.Clone(numbers))) != processes*each || numbers[0] < start {
		t.Fatalf("the numbers, from %d on: %v", start, numbers)
	}
	reader, newest := open(prefix, 1000), numbers[len(numbers)-1]
	events, cursor, err := reader.EventsSince(ctx, []string{"orders", "items"}, start-1)
	if err != nil || len(events) != processes*each || cursor != newest {
		t.Fatalf("%d events up to %d (%v), want %d up to %d", len(events), cursor, err, processes*each, newest)
	}
	if fmt.Sprint(events[0].Payload) != `map[n:0 text:a "quoted" é]` {
		t.Errorf("the first event: %+v", events[0])
	}
	if n, err := reader.LatestCursor(ctx); err != nil || n != newest {
		t.Fatalf("the newest number is %d (%v), want %d", n, err, newest)
	}
	// Another prefix is what a Redis without its data is: the next number isn't below the clock's
	time.Sleep(2 * time.Millisecond)
	if id, err := open(prefix+":new", 1000).Publish(ctx, "orders", "change", nil); err != nil || id < start {
		t.Fatalf("after losing the data: %d (%v), the last was %d", id, err, newest)
	}
	// Only so many events are kept for each channel
	short := open(prefix+":short", 3)
	for i := range 5 {
		if _, err := short.Publish(ctx, "orders", "change", i); err != nil {
			t.Fatal(err)
		}
	}
	if events, _, err := short.EventsSince(ctx, []string{"orders"}, 0); err != nil || len(events) != 3 || fmt.Sprint(events[2].Payload) != "4" {
		t.Fatalf("the kept events: %+v (%v)", events, err)
	}
}

func TestCacheInRedis(t *testing.T) {
	store := cache.NewRedisStore(redisAddr(t), "", 0, fmt.Sprintf("lyn_it:%d:", time.Now().UnixNano()))
	ctx := ctxT(t, time.Minute)
	if v, err := store.Get(ctx, "a"); v != nil {
		t.Fatalf("nothing is there yet: %q %v", v, err)
	}
	if err := store.Put(ctx, "a", []byte("é\r\n\x00b"), time.Minute); err != nil {
		t.Fatal(err)
	}
	if v, err := store.Get(ctx, "a"); err != nil || string(v) != "é\r\n\x00b" {
		t.Fatalf("got %q %v", v, err)
	}
	for want := int64(2); want < 7; want += 2 {
		if n, err := store.Increment(ctx, "n", 2); err != nil || n != want {
			t.Fatalf("counted to %d (%v), want %d", n, err, want)
		}
	}
	if err := store.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if v, _ := store.Get(ctx, "a"); v != nil {
		t.Fatalf("after the flush: %q", v)
	}
}
