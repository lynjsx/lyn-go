package cache_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lyn-framework/lyn-go/src/cache"
)

// Finding 10: MemoryStore.Increment must keep the key's existing expiry (rate limiters).
func TestMemoryIncrementKeepsTTL(t *testing.T) {
	ctx := context.Background()
	ms := cache.NewMemoryStore()
	_ = ms.Put(ctx, "rl", []byte("0"), 40*time.Millisecond)
	if n, _ := ms.Increment(ctx, "rl", 1); n != 1 {
		t.Fatalf("expected 1, got %d", n)
	}
	time.Sleep(80 * time.Millisecond)
	if b, err := ms.Get(ctx, "rl"); !errors.Is(err, cache.ErrMiss) {
		t.Fatalf("Increment dropped the TTL: still got %q err=%v", b, err)
	}
	// Increment on the expired key starts a fresh non-expiring counter.
	if n, _ := ms.Increment(ctx, "rl", 3); n != 3 {
		t.Fatalf("expected fresh counter 3, got %d", n)
	}
	time.Sleep(10 * time.Millisecond)
	if b, err := ms.Get(ctx, "rl"); err != nil || string(b) != "3" {
		t.Fatalf("expected non-expiring 3, got %q %v", b, err)
	}
}

// Finding 12: tag sets are pruned on Delete, expiry and overwrite of expired keys.
func TestMemoryTagSetsPruned(t *testing.T) {
	ctx := context.Background()
	ms := cache.NewMemoryStore()
	_ = ms.PutTagged(ctx, "a", []byte("1"), 0, "t1", "t2")
	_ = ms.PutTagged(ctx, "b", []byte("1"), 0, "t1")
	_ = ms.Delete(ctx, "a")
	if ms.TagCount("t1") != 1 || ms.TagCount("t2") != 0 {
		t.Fatalf("Delete did not prune tags: t1=%d t2=%d", ms.TagCount("t1"), ms.TagCount("t2"))
	}
	_ = ms.PutTagged(ctx, "e", []byte("1"), time.Millisecond, "t3")
	time.Sleep(5 * time.Millisecond)
	if _, err := ms.Get(ctx, "e"); !errors.Is(err, cache.ErrMiss) {
		t.Fatal("expected expired")
	}
	if ms.TagCount("t3") != 0 {
		t.Fatal("expiry did not prune tag set")
	}
	// Overwriting an expired tagged key drops its stale tags, so FlushTag keeps the new value.
	_ = ms.PutTagged(ctx, "o", []byte("1"), time.Millisecond, "t4")
	time.Sleep(5 * time.Millisecond)
	_ = ms.Put(ctx, "o", []byte("new"), 0)
	ms.FlushTag("t4")
	if b, err := ms.Get(ctx, "o"); err != nil || string(b) != "new" {
		t.Fatalf("stale tag flushed a fresh value: %q %v", b, err)
	}
	// FlushTag prunes the flushed keys from their other tags.
	_ = ms.PutTagged(ctx, "x", []byte("1"), 0, "t5", "t6")
	ms.FlushTag("t5")
	if ms.TagCount("t6") != 0 {
		t.Fatal("FlushTag left key in sibling tag")
	}
}

// Finding 12: expired entries are swept without being read (amortised sweep).
func TestMemoryAmortisedSweep(t *testing.T) {
	ctx := context.Background()
	ms := cache.NewMemoryStore()
	for i := 0; i < 1500; i++ {
		_ = ms.Put(ctx, fmt.Sprintf("dead:%d", i), []byte("x"), time.Millisecond)
	}
	time.Sleep(5 * time.Millisecond)
	for i := 0; i < 1600; i++ {
		_ = ms.Put(ctx, "live", []byte("x"), 0)
	}
	if n := ms.Len(); n != 1 {
		t.Fatalf("expired entries were not swept: len=%d", n)
	}
}

// Finding 12: optional MaxEntries bound with sampled-LRU eviction.
func TestMemoryMaxEntries(t *testing.T) {
	ctx := context.Background()
	ms := cache.NewMemoryStore().SetMaxEntries(3)
	for _, k := range []string{"a", "b", "c"} {
		_ = ms.Put(ctx, k, []byte(k), 0)
		time.Sleep(2 * time.Millisecond)
	}
	_, _ = ms.Get(ctx, "a") // a becomes most recently used
	time.Sleep(2 * time.Millisecond)
	_ = ms.Put(ctx, "d", []byte("d"), 0)
	if ms.Len() != 3 || ms.Evictions() != 1 {
		t.Fatalf("len=%d evictions=%d", ms.Len(), ms.Evictions())
	}
	if _, err := ms.Get(ctx, "b"); !errors.Is(err, cache.ErrMiss) {
		t.Fatal("expected LRU key b evicted")
	}
	if _, err := ms.Get(ctx, "a"); err != nil {
		t.Fatal("recently used key a was evicted")
	}
	// Overwriting an existing key never evicts.
	_ = ms.Put(ctx, "a", []byte("a2"), 0)
	if ms.Evictions() != 1 {
		t.Fatal("overwrite evicted")
	}
	// Expired entries are reclaimed before live ones are evicted.
	_ = ms.Delete(ctx, "c")
	_ = ms.Put(ctx, "tmp", []byte("x"), time.Millisecond)
	time.Sleep(5 * time.Millisecond)
	_ = ms.Put(ctx, "e", []byte("e"), 0)
	if ms.Evictions() != 1 || ms.Len() != 3 {
		t.Fatalf("expected expired entry reclaimed first: len=%d evictions=%d", ms.Len(), ms.Evictions())
	}
	// Increment of a new key respects the bound too.
	_, _ = ms.Increment(ctx, "ctr", 1)
	if ms.Len() != 3 || ms.Evictions() != 2 {
		t.Fatalf("Increment ignored MaxEntries: len=%d evictions=%d", ms.Len(), ms.Evictions())
	}
	// Shrinking evicts immediately; negative means unbounded.
	ms.SetMaxEntries(1)
	if ms.Len() != 1 {
		t.Fatalf("shrink: len=%d", ms.Len())
	}
	ms.SetMaxEntries(-5)
	for i := 0; i < 10; i++ {
		_ = ms.Put(ctx, fmt.Sprint(i), []byte("x"), 0)
	}
	if ms.Len() != 11 {
		t.Fatalf("unbounded: len=%d", ms.Len())
	}
	_ = ms.Flush(ctx)
	if ms.Len() != 0 {
		t.Fatal("flush")
	}
}

// Finding 12: concurrent use of a bounded store under -race.
func TestMemoryBoundedConcurrent(t *testing.T) {
	ctx := context.Background()
	ms := cache.NewMemoryStore().SetMaxEntries(50)
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 500; i++ {
				k := fmt.Sprintf("%d:%d", g, i%97)
				_ = ms.PutTagged(ctx, k, []byte("v"), time.Millisecond*time.Duration(i%3), "tag")
				_, _ = ms.Get(ctx, k)
				_, _ = ms.Increment(ctx, "ctr", 1)
			}
		}(g)
	}
	wg.Wait()
	if ms.Len() > 50 {
		t.Fatalf("bound exceeded: %d", ms.Len())
	}
}

// Finding 10: database counters are atomic under concurrency (stub emulates SQLite's write lock).
func TestDatabaseStoreIncrementConcurrentAtomic(t *testing.T) {
	ctx := context.Background()
	conn, _ := openCacheStubConn(t, "db_incr_race")
	ds := cache.NewDatabaseStore(conn)
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := ds.Increment(ctx, "ctr", 1); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	b, err := ds.Get(ctx, "ctr")
	if err != nil || string(b) != "20" {
		t.Fatalf("20 concurrent Increment(+1) -> %q err=%v (lost updates)", b, err)
	}
}

// Finding 10: database Increment keeps the existing expiry; expired counters restart.
func TestDatabaseStoreIncrementKeepsTTL(t *testing.T) {
	ctx := context.Background()
	conn, stub := openCacheStubConn(t, "db_incr_ttl")
	ds := cache.NewDatabaseStore(conn)
	if err := ds.Put(ctx, "rl", []byte("5"), time.Hour); err != nil {
		t.Fatal(err)
	}
	stub.mu.Lock()
	before := stub.rows["rl"].expiresAt
	stub.mu.Unlock()
	if n, err := ds.Increment(ctx, "rl", 2); err != nil || n != 7 {
		t.Fatalf("expected 7, got %d %v", n, err)
	}
	stub.mu.Lock()
	after := stub.rows["rl"].expiresAt
	stub.mu.Unlock()
	if fmt.Sprint(before) != fmt.Sprint(after) || fmt.Sprint(after) == "0" {
		t.Fatalf("Increment reset expiry: before=%v after=%v", before, after)
	}
	// Expired counter restarts from 0 with no expiry.
	stub.mu.Lock()
	stub.rows["old"] = cacheStubRow{key: "old", value: "OTk=", expiresAt: time.Now().Unix() - 5}
	stub.mu.Unlock()
	if n, err := ds.Increment(ctx, "old", 1); err != nil || n != 1 {
		t.Fatalf("expected expired counter restart at 1, got %d %v", n, err)
	}
	stub.mu.Lock()
	exp := stub.rows["old"].expiresAt
	stub.mu.Unlock()
	if fmt.Sprint(exp) != "0" {
		t.Fatalf("expected no expiry after restart, got %v", exp)
	}
	// Non-numeric value counts as 0.
	_ = ds.Put(ctx, "word", []byte("abc"), 0)
	if n, _ := ds.Increment(ctx, "word", 4); n != 4 {
		t.Fatalf("expected 4, got %d", n)
	}
}

// Finding 10: Put is one atomic upsert statement (no Delete+Insert window).
func TestDatabaseStorePutIsAtomicUpsert(t *testing.T) {
	ctx := context.Background()
	conn, stub := openCacheStubConn(t, "db_put_upsert")
	ds := cache.NewDatabaseStore(conn)
	_ = ds.Put(ctx, "k", []byte("v1"), 0)
	stub.resetRecorded()
	if err := ds.Put(ctx, "k", []byte("v2"), 0); err != nil {
		t.Fatal(err)
	}
	q := stub.recorded()
	if len(q) != 1 || !strings.Contains(q[0], "ON CONFLICT") {
		t.Fatalf("expected a single upsert statement, got %q", q)
	}
	if b, _ := ds.Get(ctx, "k"); string(b) != "v2" {
		t.Fatalf("got %q", b)
	}
}

// Expired-row cleanup in Get only deletes the exact expired row (never a fresh concurrent Put).
func TestDatabaseStoreGetExpiredConditionalDelete(t *testing.T) {
	ctx := context.Background()
	conn, stub := openCacheStubConn(t, "db_get_expired")
	ds := cache.NewDatabaseStore(conn)
	exp := time.Now().Unix() - 5
	stub.mu.Lock()
	stub.rows["k"] = cacheStubRow{key: "k", value: "aGk=", expiresAt: exp}
	stub.mu.Unlock()
	stub.resetRecorded()
	if _, err := ds.Get(ctx, "k"); !errors.Is(err, cache.ErrMiss) {
		t.Fatal("expected miss")
	}
	var del string
	for _, q := range stub.recorded() {
		if strings.HasPrefix(q, "DELETE") {
			del = q
		}
	}
	if !strings.Contains(del, "expires_at") {
		t.Fatalf("expected conditional delete on expires_at, got %q", del)
	}
	stub.mu.Lock()
	_, still := stub.rows["k"]
	stub.mu.Unlock()
	if still {
		t.Fatal("expired row not removed")
	}
}

// Dialect-specific SQL for the atomic Put / Increment statements.
func TestDatabaseStoreDialectSQL(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		dialect string
		put     string
		sel     string
	}{
		{"postgres", `ON CONFLICT ("cache_key") DO UPDATE`, "FOR UPDATE"},
		{"mysql", "ON DUPLICATE KEY UPDATE `value` = VALUES(`value`)", "FOR UPDATE"},
		{"sqlsrv", "MERGE INTO [_lyn_cache] WITH (HOLDLOCK)", "WITH (UPDLOCK, HOLDLOCK)"},
	}
	for _, tc := range cases {
		t.Run(tc.dialect, func(t *testing.T) {
			conn, stub := openCacheStubConnDriver(t, "cachestub_"+tc.dialect, "dialect_"+tc.dialect)
			ds := cache.NewDatabaseStore(conn)
			stub.resetRecorded()
			if err := ds.Put(ctx, "k", []byte("1"), 0); err != nil {
				t.Fatal(err)
			}
			if n, err := ds.Increment(ctx, "k", 2); err != nil || n != 3 {
				t.Fatalf("got %d %v", n, err)
			}
			all := strings.Join(stub.recorded(), "\n")
			if !strings.Contains(all, tc.put) || !strings.Contains(all, tc.sel) {
				t.Fatalf("missing %q / %q in:\n%s", tc.put, tc.sel, all)
			}
		})
	}
}

// Error paths of the raw-SQL DB store operations.
func TestDatabaseStoreErrors(t *testing.T) {
	ctx := context.Background()
	conn, stub := openCacheStubConn(t, "db_errors")
	bad := cache.NewDatabaseStore(conn, "bad-name")
	if err := bad.Put(ctx, "k", []byte("v"), 0); err == nil {
		t.Fatal("expected invalid table error on Put")
	}
	if _, err := bad.Increment(ctx, "k", 1); err == nil {
		t.Fatal("expected invalid table error on Increment")
	}
	ds := cache.NewDatabaseStore(conn)
	stub.mu.Lock()
	stub.queryErr = errors.New("query boom")
	stub.mu.Unlock()
	if _, err := ds.Increment(ctx, "k", 1); err == nil || !strings.Contains(err.Error(), "query boom") {
		t.Fatalf("expected select error, got %v", err)
	}
	stub.mu.Lock()
	stub.queryErr = nil
	stub.mu.Unlock()
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := ds.Increment(cctx, "k", 1); err == nil {
		t.Fatal("expected canceled context error")
	}
}

// Finding 23: an expired Get must not delete a value Put concurrently between its locks.
func TestMemoryGetExpiredDoesNotDeleteFreshPut(t *testing.T) {
	ctx := context.Background()
	ms := cache.NewMemoryStore()
	_ = ms.Put(ctx, "k", []byte("old"), time.Millisecond)
	time.Sleep(5 * time.Millisecond)
	cache.SetMemExpiredHookForTest(func() { _ = ms.Put(ctx, "k", []byte("fresh"), 0) })
	defer cache.SetMemExpiredHookForTest(nil)
	if _, err := ms.Get(ctx, "k"); !errors.Is(err, cache.ErrMiss) {
		t.Fatalf("expected miss for the expired read, got %v", err)
	}
	cache.SetMemExpiredHookForTest(nil)
	if b, err := ms.Get(ctx, "k"); err != nil || string(b) != "fresh" {
		t.Fatalf("expired Get deleted a concurrent fresh Put: %q %v", b, err)
	}
}

// Finding 11: Flush with a Prefix deletes only prefixed keys (SCAN+DEL), never FLUSHDB.
func TestRedisFlushHonoursPrefix(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	kv := map[string]string{"app:a": "1", "app:b": "2", "app:c": "3", "other:x": "keep", "app*:lit": "keep2"}
	var cmds []string
	addr := startMockRESPServer(t, func(conn net.Conn, args []string) bool {
		mu.Lock()
		defer mu.Unlock()
		cmds = append(cmds, strings.Join(args, " "))
		switch strings.ToUpper(args[0]) {
		case "SCAN":
			// Paginate one key per page to exercise the cursor loop.
			prefix := strings.ReplaceAll(strings.TrimSuffix(args[3], "*"), `\`, "")
			var keys []string
			for k := range kv {
				if strings.HasPrefix(k, prefix) {
					keys = append(keys, k)
				}
			}
			next := "0"
			if len(keys) > 1 {
				keys, next = keys[:1], "7"
			}
			_, _ = fmt.Fprintf(conn, "*2\r\n$%d\r\n%s\r\n*%d\r\n", len(next), next, len(keys))
			for _, k := range keys {
				_, _ = fmt.Fprintf(conn, "$%d\r\n%s\r\n", len(k), k)
			}
		case "DEL":
			for _, k := range args[1:] {
				delete(kv, k)
			}
			_, _ = fmt.Fprintf(conn, ":%d\r\n", len(args)-1)
		case "FLUSHDB":
			kv = map[string]string{}
			_, _ = io.WriteString(conn, "+OK\r\n")
		}
		return true
	})
	rs := cache.NewRedisStore(addr, "", 0, "app:")
	if err := rs.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if len(kv) != 2 || kv["other:x"] != "keep" || kv["app*:lit"] != "keep2" {
		t.Fatalf("prefixed Flush touched foreign keys: %v", kv)
	}
	for _, c := range cmds {
		if strings.HasPrefix(c, "FLUSHDB") {
			t.Fatal("prefixed Flush issued FLUSHDB")
		}
	}
	mu.Unlock()

	// Glob metacharacters in the prefix are escaped.
	mu.Lock()
	cmds = nil
	mu.Unlock()
	if err := cache.NewRedisStore(addr, "", 0, `app*?[x]\`).Flush(ctx); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if !strings.Contains(strings.Join(cmds, "\n"), `SCAN 0 MATCH app\*\?\[x\]\\* COUNT 500`) {
		t.Fatalf("prefix not glob-escaped: %v", cmds)
	}
	mu.Unlock()

	// Empty prefix: FLUSHDB (documented whole-database wipe).
	if err := cache.NewRedisStore(addr, "", 0, "").Flush(ctx); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if len(kv) != 0 {
		t.Fatalf("expected FLUSHDB to clear db: %v", kv)
	}
	mu.Unlock()

	// Canceled context stops the scan loop.
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if err := rs.Flush(cctx); err == nil {
		t.Fatal("expected context error")
	}
}

// Error handling of the prefixed Flush SCAN/DEL loop and the RESP value parser.
func TestRedisFlushProtocolErrors(t *testing.T) {
	ctx := context.Background()
	var replyMu sync.Mutex
	var replies []string
	addr := startMockRESPServer(t, func(conn net.Conn, _ []string) bool {
		replyMu.Lock()
		defer replyMu.Unlock()
		if len(replies) == 0 {
			return false
		}
		_, _ = io.WriteString(conn, replies[0])
		replies = replies[1:]
		return true
	})
	cases := []struct {
		name    string
		replies []string
	}{
		{"eof", nil},
		{"empty", []string{"\r\n"}},
		{"error reply", []string{"-ERR nope\r\n"}},
		{"bad bulk len", []string{"*2\r\n$x\r\n"}},
		{"truncated bulk", []string{"*2\r\n$5\r\nab"}},
		{"bad array len", []string{"*z\r\n"}},
		{"nested error", []string{"*2\r\n$1\r\n0\r\n*1\r\n-ERR inner\r\n"}},
		{"unknown type", []string{"?what\r\n"}},
		{"not array", []string{"+OK\r\n"}},
		{"null array", []string{"*-1\r\n"}},
		{"wrong arity", []string{"*1\r\n$1\r\n0\r\n"}},
		{"bad element types", []string{"*2\r\n*0\r\n$1\r\n0\r\n"}},
		{"del error", []string{"*2\r\n$1\r\n0\r\n*1\r\n$5\r\napp:a\r\n", "-ERR del\r\n"}},
	}
	rs := cache.NewRedisStore(addr, "", 0, "app:")
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			replyMu.Lock()
			replies = append([]string(nil), tc.replies...)
			replyMu.Unlock()
			if err := rs.Flush(ctx); err == nil {
				t.Fatal("expected error")
			}
		})
	}
	// Null bulk keys inside the array are skipped; >500 keys are deleted in batches.
	var big strings.Builder
	big.WriteString("*2\r\n$1\r\n0\r\n*602\r\n$-1\r\n")
	for i := 0; i < 601; i++ {
		k := fmt.Sprintf("app:%d", i)
		fmt.Fprintf(&big, "$%d\r\n%s\r\n", len(k), k)
	}
	replyMu.Lock()
	replies = []string{big.String(), ":500\r\n", ":101\r\n"}
	replyMu.Unlock()
	if err := rs.Flush(ctx); err != nil {
		t.Fatalf("batched flush: %v", err)
	}
	// Dial failure.
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	dead := ln.Addr().String()
	_ = ln.Close()
	if err := cache.NewRedisStore(dead, "", 0, "p:").Flush(ctx); err == nil {
		t.Fatal("expected dial error")
	}
}
