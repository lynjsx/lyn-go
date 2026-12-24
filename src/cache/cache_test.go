package cache_test

import (
	"bufio"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/src/cache"
	"github.com/lynjsx/lyn-go/src/db"
)

// -----------------------------------------------------------------------------
// Failing Store stub for testing Store error paths in cache helpers

type errStore struct {
	getErr error
	putErr error
	delErr error
}

func (e errStore) Get(context.Context, string) ([]byte, error)              { return nil, e.getErr }
func (e errStore) Put(context.Context, string, []byte, time.Duration) error { return e.putErr }
func (e errStore) Delete(context.Context, string) error                     { return e.delErr }
func (e errStore) Increment(context.Context, string, int64) (int64, error)  { return 0, e.putErr }
func (e errStore) Flush(context.Context) error                              { return e.delErr }

func TestMemoryStoreAndTypedHelpers(t *testing.T) {
	ctx := context.Background()
	origDefault := cache.Default()
	t.Cleanup(func() {
		cache.Use(origDefault)
		cache.SetOpHook(nil)
	})

	ms := cache.Fake()
	if cache.Default() != ms {
		t.Fatal("expected Fake to install default store")
	}

	// Named stores + fallback
	secondary := cache.NewMemoryStore()
	cache.Use(secondary, "secondary")
	if cache.StoreByName("secondary") != secondary {
		t.Fatal("expected StoreByName(secondary)")
	}
	if cache.StoreByName("missing") != ms {
		t.Fatal("expected fallback to default store")
	}

	// OpHook tracing
	var ops []string
	var opsMu sync.Mutex
	cache.SetOpHook(func(_ context.Context, op, key string, hit bool, _ time.Duration) {
		opsMu.Lock()
		ops = append(ops, fmt.Sprintf("%s:%s:%v", op, key, hit))
		opsMu.Unlock()
	})

	// PutValue & GetValue
	if err := cache.PutValue(ctx, "greeting", "hello", time.Minute); err != nil {
		t.Fatal(err)
	}
	if v, ok, err := cache.GetValue[string](ctx, "greeting"); err != nil || !ok || v != "hello" {
		t.Fatalf("unexpected GetValue: %q %v %v", v, ok, err)
	}
	// Miss
	if _, ok, err := cache.GetValue[string](ctx, "no-such-key"); err != nil || ok {
		t.Fatalf("expected miss, got ok=%v err=%v", ok, err)
	}
	// PutOn JSON marshal error
	if err := cache.PutOn(ctx, ms, "bad-json", make(chan int), time.Minute); err == nil {
		t.Fatal("expected JSON marshal error")
	}
	// GetOn JSON unmarshal error (stored string read as int)
	if _, _, err := cache.GetOn[int](ctx, ms, "greeting"); err == nil {
		t.Fatal("expected JSON unmarshal error")
	}
	// GetOn non-ErrMiss error
	boom := errors.New("backend down")
	if _, ok, err := cache.GetOn[string](ctx, errStore{getErr: boom}, "k"); !errors.Is(err, boom) || ok {
		t.Fatalf("expected backend error, got ok=%v err=%v", ok, err)
	}
	// PutOn backend error
	if err := cache.PutOn(ctx, errStore{putErr: boom}, "k", "v", 0); !errors.Is(err, boom) {
		t.Fatalf("expected put error, got %v", err)
	}

	// Remember & RememberOn (hit, miss+ok, miss+error)
	calls := 0
	val, err := cache.Remember(ctx, "user:1", time.Minute, func(context.Context) (string, error) {
		calls++
		return "Ada", nil
	})
	if err != nil || val != "Ada" || calls != 1 {
		t.Fatalf("unexpected first remember: %v %q calls=%d", err, val, calls)
	}
	val2, err := cache.Remember(ctx, "user:1", time.Minute, func(context.Context) (string, error) {
		calls++
		return "Other", nil
	})
	if err != nil || val2 != "Ada" || calls != 1 {
		t.Fatalf("expected cached hit, got %q calls=%d", val2, calls)
	}
	if _, err := cache.RememberOn(ctx, secondary, "fail-key", time.Minute, func(context.Context) (string, error) {
		return "", boom
	}); !errors.Is(err, boom) {
		t.Fatalf("expected RememberOn fn error, got %v", err)
	}

	// Forget
	if err := cache.Forget(ctx, "greeting"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := cache.GetValue[string](ctx, "greeting"); ok {
		t.Fatal("expected greeting deleted by Forget")
	}

	// Increment (new, existing, non-numeric)
	n, err := cache.Increment(ctx, "hits", 5)
	if err != nil || n != 5 {
		t.Fatalf("expected 5, got %d %v", n, err)
	}
	n, _ = cache.Increment(ctx, "hits", 3)
	if n != 8 {
		t.Fatalf("expected 8, got %d", n)
	}
	_ = ms.Put(ctx, "nonnum", []byte("abc"), 0)
	if n, _ := ms.Increment(ctx, "nonnum", 2); n != 2 {
		t.Fatalf("expected non-numeric increment to start from 0 -> 2, got %d", n)
	}

	// Tags + FlushTag
	_ = ms.PutTagged(ctx, "p:1", []byte(`"a"`), time.Minute, "products", "featured")
	_ = ms.PutTagged(ctx, "p:2", []byte(`"b"`), time.Minute, "products")
	ms.FlushTag("products")
	if _, ok, _ := cache.GetValue[string](ctx, "p:1"); ok {
		t.Fatal("expected tagged key p:1 to be flushed")
	}

	// TTL expiry & Keys()
	_ = ms.Put(ctx, "ephemeral", []byte("bye"), 5*time.Millisecond)
	_ = ms.Put(ctx, "permanent", []byte("stay"), 0)
	time.Sleep(15 * time.Millisecond)

	keys := ms.Keys()
	for _, k := range keys {
		if k == "ephemeral" {
			t.Fatal("expected expired key excluded from Keys()")
		}
	}
	if _, err := ms.Get(ctx, "ephemeral"); !errors.Is(err, cache.ErrMiss) {
		t.Fatalf("expected ErrMiss for expired key, got %v", err)
	}

	// Flush
	if err := ms.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if len(ms.Keys()) != 0 {
		t.Fatalf("expected empty store after Flush, got %v", ms.Keys())
	}

	opsMu.Lock()
	if len(ops) == 0 {
		t.Fatal("expected OpHook to record operations")
	}
	opsMu.Unlock()
}

// -----------------------------------------------------------------------------
// Pure-Go in-memory stub database/sql/driver for testing DatabaseStore

type cacheStubRow struct {
	key       string
	value     string
	expiresAt any // int64, float64, string, etc.
}

type cacheStubDB struct {
	mu       sync.Mutex
	rows     map[string]cacheStubRow
	execErr  error
	queryErr error
	queries  []string
	// txLock emulates SQLite's database write lock: held from BEGIN IMMEDIATE to COMMIT/ROLLBACK.
	txLock sync.Mutex
}

func (st *cacheStubDB) recorded() []string {
	st.mu.Lock()
	defer st.mu.Unlock()
	return append([]string(nil), st.queries...)
}

func (st *cacheStubDB) resetRecorded() {
	st.mu.Lock()
	st.queries = nil
	st.mu.Unlock()
}

var (
	cacheStubRegOnce sync.Once
	cacheStubMapMu   sync.Mutex
	cacheStubMap     = map[string]*cacheStubDB{}
)

func openCacheStubConn(t *testing.T, name string) (*db.Connection, *cacheStubDB) {
	t.Helper()
	return openCacheStubConnDriver(t, "cachestub", name)
}

// openCacheStubConnDriver opens the stub under a driver name whose suffix selects the
// dialect (cachestub, cachestub_postgres, cachestub_mysql, cachestub_sqlsrv).
func openCacheStubConnDriver(t *testing.T, driverName, name string) (*db.Connection, *cacheStubDB) {
	t.Helper()
	cacheStubRegOnce.Do(func() {
		for _, n := range []string{"cachestub", "cachestub_postgres", "cachestub_mysql", "cachestub_sqlsrv"} {
			sql.Register(n, &cacheStubDriver{})
		}
	})
	st := &cacheStubDB{rows: map[string]cacheStubRow{}}
	cacheStubMapMu.Lock()
	cacheStubMap[name] = st
	cacheStubMapMu.Unlock()
	t.Cleanup(func() {
		cacheStubMapMu.Lock()
		delete(cacheStubMap, name)
		cacheStubMapMu.Unlock()
	})
	conn, err := db.Connect(driverName, name, "cache_test_"+name)
	if err != nil {
		t.Fatal(err)
	}
	return conn, st
}

type cacheStubDriver struct{}

func (d *cacheStubDriver) Open(dsn string) (driver.Conn, error) {
	cacheStubMapMu.Lock()
	st := cacheStubMap[dsn]
	cacheStubMapMu.Unlock()
	if st == nil {
		return nil, fmt.Errorf("unknown stub dsn %q", dsn)
	}
	return &cacheStubConn{st: st}, nil
}

type cacheStubConn struct {
	st     *cacheStubDB
	locked bool
}

func (c *cacheStubConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (c *cacheStubConn) Close() error                        { return nil }
func (c *cacheStubConn) Begin() (driver.Tx, error)           { return cacheStubTx{}, nil }

type cacheStubTx struct{}

func (cacheStubTx) Commit() error   { return nil }
func (cacheStubTx) Rollback() error { return nil }

func (c *cacheStubConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if query == "BEGIN IMMEDIATE" {
		c.st.mu.Lock()
		err := c.st.execErr
		c.st.mu.Unlock()
		if err != nil {
			return nil, err
		}
		c.st.txLock.Lock()
		c.locked = true
		return driver.RowsAffected(0), nil
	}
	if query == "COMMIT" || query == "ROLLBACK" {
		if c.locked {
			c.locked = false
			c.st.txLock.Unlock()
		}
		return driver.RowsAffected(0), nil
	}
	c.st.mu.Lock()
	defer c.st.mu.Unlock()
	if strings.HasPrefix(query, "PRAGMA") || strings.HasPrefix(query, "CREATE TABLE") {
		return driver.RowsAffected(0), nil
	}
	c.st.queries = append(c.st.queries, query)
	if c.st.execErr != nil {
		return nil, c.st.execErr
	}
	switch {
	case strings.HasPrefix(query, "DELETE FROM"):
		if strings.Contains(query, " > ") && strings.Contains(query, " < ") && len(args) == 2 {
			// what has expired: expires_at > ? AND expires_at < ?
			n := len(c.st.rows)
			maps.DeleteFunc(c.st.rows, func(_ string, r cacheStubRow) bool {
				at, _ := r.expiresAt.(int64)
				return at > args[0].Value.(int64) && at < args[1].Value.(int64)
			})
			return driver.RowsAffected(n - len(c.st.rows)), nil
		}
		if strings.Contains(query, "WHERE") && len(args) == 2 {
			// conditional delete: cache_key = ? AND expires_at = ?
			k := fmt.Sprint(args[0].Value)
			if r, ok := c.st.rows[k]; ok && fmt.Sprint(r.expiresAt) == fmt.Sprint(args[1].Value) {
				delete(c.st.rows, k)
				return driver.RowsAffected(1), nil
			}
			return driver.RowsAffected(0), nil
		}
		if strings.Contains(query, "WHERE") && len(args) == 1 {
			delete(c.st.rows, fmt.Sprint(args[0].Value))
		} else {
			c.st.rows = map[string]cacheStubRow{}
		}
		return driver.RowsAffected(1), nil
	case strings.HasPrefix(query, "INSERT INTO"), strings.HasPrefix(query, "MERGE INTO"):
		// Raw statements bind cache_key, value, expires_at.
		key := fmt.Sprint(args[0].Value)
		upsert := strings.Contains(query, "ON CONFLICT") || strings.Contains(query, "ON DUPLICATE KEY") || strings.HasPrefix(query, "MERGE")
		if _, exists := c.st.rows[key]; exists && !upsert {
			return nil, errors.New("UNIQUE constraint failed: cache_key")
		}
		c.st.rows[key] = cacheStubRow{key: key, value: fmt.Sprint(args[1].Value), expiresAt: args[2].Value}
		return driver.RowsAffected(1), nil
	case strings.HasPrefix(query, "UPDATE"):
		// UPDATE t SET value = ?, expires_at = ? WHERE cache_key = ?
		key := fmt.Sprint(args[2].Value)
		if _, ok := c.st.rows[key]; !ok {
			return driver.RowsAffected(0), nil
		}
		c.st.rows[key] = cacheStubRow{key: key, value: fmt.Sprint(args[0].Value), expiresAt: args[1].Value}
		return driver.RowsAffected(1), nil
	}
	return driver.RowsAffected(0), nil
}

func (c *cacheStubConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	c.st.mu.Lock()
	defer c.st.mu.Unlock()
	c.st.queries = append(c.st.queries, query)
	if c.st.queryErr != nil {
		return nil, c.st.queryErr
	}
	var out []cacheStubRow
	if strings.Contains(query, "WHERE") && len(args) == 1 {
		if r, ok := c.st.rows[fmt.Sprint(args[0].Value)]; ok {
			out = append(out, r)
		}
	} else {
		for _, r := range c.st.rows {
			out = append(out, r)
		}
	}
	return &cacheStubRows{rows: out}, nil
}

type cacheStubRows struct {
	rows []cacheStubRow
	idx  int
}

func (r *cacheStubRows) Columns() []string { return []string{"cache_key", "value", "expires_at"} }
func (r *cacheStubRows) Close() error      { return nil }
func (r *cacheStubRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	row := r.rows[r.idx]
	r.idx++
	dest[0] = row.key
	dest[1] = row.value
	dest[2] = row.expiresAt
	return nil
}

func TestDatabaseStoreFullLifecycle(t *testing.T) {
	ctx := context.Background()
	conn, stub := openCacheStubConn(t, "db_lifecycle")

	// Default table name & custom table name
	defStore := cache.NewDatabaseStore(conn)
	if defStore.Table != "_lyn_cache" {
		t.Fatalf("expected _lyn_cache, got %q", defStore.Table)
	}
	ds := cache.NewDatabaseStore(conn, "app_cache")
	if ds.Table != "app_cache" {
		t.Fatalf("expected app_cache, got %q", ds.Table)
	}

	// Miss on empty
	if _, err := ds.Get(ctx, "missing"); !errors.Is(err, cache.ErrMiss) {
		t.Fatalf("expected ErrMiss, got %v", err)
	}

	// Put (no TTL) & Get
	if err := ds.Put(ctx, "k1", []byte("hello-db"), 0); err != nil {
		t.Fatal(err)
	}
	got, err := ds.Get(ctx, "k1")
	if err != nil || string(got) != "hello-db" {
		t.Fatalf("expected hello-db, got %q %v", string(got), err)
	}

	// Put with TTL (not expired)
	if err := ds.Put(ctx, "k2", []byte("future"), time.Minute); err != nil {
		t.Fatal(err)
	}
	got, err = ds.Get(ctx, "k2")
	if err != nil || string(got) != "future" {
		t.Fatalf("expected future, got %q %v", string(got), err)
	}

	// Expired row (also exercises float64 & string parsing in toInt64)
	stub.mu.Lock()
	stub.rows["expired"] = cacheStubRow{key: "expired", value: "aGk=", expiresAt: float64(time.Now().Unix() - 10)}
	stub.rows["raw_non_b64"] = cacheStubRow{key: "raw_non_b64", value: "!!!not-base64!!!", expiresAt: "0"}
	stub.mu.Unlock()

	if _, err := ds.Get(ctx, "expired"); !errors.Is(err, cache.ErrMiss) {
		t.Fatalf("expected ErrMiss for expired row, got %v", err)
	}
	// Non-base64 stored string falls back to raw bytes
	got, err = ds.Get(ctx, "raw_non_b64")
	if err != nil || string(got) != "!!!not-base64!!!" {
		t.Fatalf("expected raw fallback, got %q %v", string(got), err)
	}

	// Increment (missing, existing numeric, existing non-numeric)
	n, err := ds.Increment(ctx, "cnt", 4)
	if err != nil || n != 4 {
		t.Fatalf("expected 4, got %d %v", n, err)
	}
	n, err = ds.Increment(ctx, "cnt", 6)
	if err != nil || n != 10 {
		t.Fatalf("expected 10, got %d %v", n, err)
	}

	// Delete & Flush
	if err := ds.Delete(ctx, "k1"); err != nil {
		t.Fatal(err)
	}
	if _, err := ds.Get(ctx, "k1"); !errors.Is(err, cache.ErrMiss) {
		t.Fatalf("expected ErrMiss after Delete, got %v", err)
	}
	if err := ds.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := ds.Get(ctx, "k2"); !errors.Is(err, cache.ErrMiss) {
		t.Fatalf("expected ErrMiss after Flush, got %v", err)
	}

	// Error paths (query error & exec error)
	stub.mu.Lock()
	stub.queryErr = errors.New("query boom")
	stub.mu.Unlock()
	if _, err := ds.Get(ctx, "k2"); err == nil {
		t.Fatal("expected Get query error")
	}

	stub.mu.Lock()
	stub.queryErr = nil
	stub.execErr = errors.New("exec boom")
	stub.mu.Unlock()
	if err := ds.Put(ctx, "k3", []byte("x"), 0); err == nil {
		t.Fatal("expected Put exec error")
	}
	if _, err := ds.Increment(ctx, "cnt", 1); err == nil {
		t.Fatal("expected Increment Put error")
	}
}

// -----------------------------------------------------------------------------
// Full RESP2 mock TCP server for testing RedisStore

func readRESPCommand(rd *bufio.Reader) ([]string, error) {
	line, err := rd.ReadString('\n')
	if err != nil {
		return nil, err
	}
	line = strings.TrimRight(line, "\r\n")
	if !strings.HasPrefix(line, "*") {
		return nil, fmt.Errorf("expected array, got %q", line)
	}
	n, err := strconv.Atoi(line[1:])
	if err != nil {
		return nil, err
	}
	args := make([]string, n)
	for i := 0; i < n; i++ {
		lenLine, err := rd.ReadString('\n')
		if err != nil {
			return nil, err
		}
		lenLine = strings.TrimRight(lenLine, "\r\n")
		sz, err := strconv.Atoi(strings.TrimPrefix(lenLine, "$"))
		if err != nil {
			return nil, err
		}
		buf := make([]byte, sz+2)
		if _, err := io.ReadFull(rd, buf); err != nil {
			return nil, err
		}
		args[i] = string(buf[:sz])
	}
	return args, nil
}

func startMockRESPServer(t *testing.T, handler func(conn net.Conn, args []string) bool) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				rd := bufio.NewReader(conn)
				for {
					args, err := readRESPCommand(rd)
					if err != nil {
						return
					}
					if !handler(conn, args) {
						return
					}
				}
			}(c)
		}
	}()
	return ln.Addr().String()
}

func TestRedisStoreComprehensive(t *testing.T) {
	ctx := context.Background()

	// Default addr when empty
	defRedis := cache.NewRedisStore("", "", 0, "")
	if defRedis.Addr != "127.0.0.1:6379" {
		t.Fatalf("expected default addr 127.0.0.1:6379, got %q", defRedis.Addr)
	}

	var mu sync.Mutex
	kv := map[string]string{}
	var seenCmds []string

	addr := startMockRESPServer(t, func(conn net.Conn, args []string) bool {
		mu.Lock()
		seenCmds = append(seenCmds, strings.Join(args, " "))
		mu.Unlock()

		cmd := strings.ToUpper(args[0])
		switch cmd {
		case "AUTH":
			if args[1] != "s3cr3t" {
				_, _ = io.WriteString(conn, "-ERR invalid password\r\n")
				return false
			}
			_, _ = io.WriteString(conn, "+OK\r\n")
		case "SELECT":
			if args[1] == "99" {
				_, _ = io.WriteString(conn, "-ERR DB index out of range\r\n")
				return false
			}
			_, _ = io.WriteString(conn, "+OK\r\n")
		case "SET":
			mu.Lock()
			kv[args[1]] = args[2]
			mu.Unlock()
			_, _ = io.WriteString(conn, "+OK\r\n")
		case "GET":
			mu.Lock()
			v, ok := kv[args[1]]
			mu.Unlock()
			if !ok {
				_, _ = io.WriteString(conn, "$-1\r\n")
			} else {
				_, _ = fmt.Fprintf(conn, "$%d\r\n%s\r\n", len(v), v)
			}
		case "DEL":
			mu.Lock()
			for _, k := range args[1:] {
				delete(kv, k)
			}
			mu.Unlock()
			_, _ = fmt.Fprintf(conn, ":%d\r\n", len(args)-1)
		case "SCAN":
			// Single-page SCAN honouring a trailing-* MATCH pattern.
			prefix := strings.TrimSuffix(args[3], "*")
			mu.Lock()
			var keys []string
			for k := range kv {
				if strings.HasPrefix(k, prefix) {
					keys = append(keys, k)
				}
			}
			mu.Unlock()
			_, _ = fmt.Fprintf(conn, "*2\r\n$1\r\n0\r\n*%d\r\n", len(keys))
			for _, k := range keys {
				_, _ = fmt.Fprintf(conn, "$%d\r\n%s\r\n", len(k), k)
			}
		case "INCRBY":
			delta, _ := strconv.ParseInt(args[2], 10, 64)
			mu.Lock()
			cur, _ := strconv.ParseInt(kv[args[1]], 10, 64)
			cur += delta
			kv[args[1]] = strconv.FormatInt(cur, 10)
			mu.Unlock()
			_, _ = fmt.Fprintf(conn, ":%d\r\n", cur)
		case "FLUSHDB":
			mu.Lock()
			kv = map[string]string{}
			mu.Unlock()
			_, _ = io.WriteString(conn, "+OK\r\n")
		}
		return true
	})

	rs := cache.NewRedisStore(addr, "s3cr3t", 2, "app:")
	rs.Timeout = 0 // exercise default timeout fallback

	// Put with TTL >= 1s, TTL < 1s (clamped to 1), and TTL == 0
	if err := rs.Put(ctx, "k1", []byte("hello"), 10*time.Second); err != nil {
		t.Fatal(err)
	}
	if err := rs.Put(ctx, "k2", []byte("short"), 100*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if err := rs.Put(ctx, "k3", []byte("forever"), 0); err != nil {
		t.Fatal(err)
	}

	// Get hit & miss
	b, err := rs.Get(ctx, "k1")
	if err != nil || string(b) != "hello" {
		t.Fatalf("expected hello, got %q %v", string(b), err)
	}
	if _, err := rs.Get(ctx, "nope"); !errors.Is(err, cache.ErrMiss) {
		t.Fatalf("expected ErrMiss, got %v", err)
	}

	// Increment
	n, err := rs.Increment(ctx, "cnt", 5)
	if err != nil || n != 5 {
		t.Fatalf("expected 5, got %d %v", n, err)
	}

	// Delete & Flush
	if err := rs.Delete(ctx, "k1"); err != nil {
		t.Fatal(err)
	}
	if _, err := rs.Get(ctx, "k1"); !errors.Is(err, cache.ErrMiss) {
		t.Fatalf("expected ErrMiss after DEL, got %v", err)
	}
	if err := rs.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := rs.Get(ctx, "k3"); !errors.Is(err, cache.ErrMiss) {
		t.Fatalf("expected ErrMiss after prefixed Flush, got %v", err)
	}

	// Verify AUTH, SELECT, EX 10, EX 1 were sent
	mu.Lock()
	allCmds := strings.Join(seenCmds, "\n")
	mu.Unlock()
	for _, want := range []string{"AUTH s3cr3t", "SELECT 2", "SET app:k1 hello EX 10", "SET app:k2 short EX 1", "SET app:k3 forever", "SCAN 0 MATCH app:* COUNT 500"} {
		if !strings.Contains(allCmds, want) {
			t.Fatalf("expected command %q in:\n%s", want, allCmds)
		}
	}

	// AUTH failure
	badAuth := cache.NewRedisStore(addr, "wrong", 0, "")
	if _, err := badAuth.Get(ctx, "k"); err == nil || !strings.Contains(err.Error(), "invalid password") {
		t.Fatalf("expected AUTH error, got %v", err)
	}

	// SELECT failure
	badDB := cache.NewRedisStore(addr, "s3cr3t", 99, "")
	if _, err := badDB.Get(ctx, "k"); err == nil || !strings.Contains(err.Error(), "DB index") {
		t.Fatalf("expected SELECT error, got %v", err)
	}
}

func TestRedisStoreProtocolAndConnectionErrors(t *testing.T) {
	ctx := context.Background()

	// Raw reply server for edge RESP2 frames
	var replyMu sync.Mutex
	var nextReply string
	rawAddr := startMockRESPServer(t, func(conn net.Conn, _ []string) bool {
		replyMu.Lock()
		rep := nextReply
		replyMu.Unlock()
		if rep != "" {
			_, _ = io.WriteString(conn, rep)
		}
		return false // close immediately
	})

	rs := cache.NewRedisStore(rawAddr, "", 0, "")

	cases := []struct {
		name    string
		reply   string
		wantErr bool
		wantVal string
	}{
		{"immediate EOF", "", true, ""},
		{"empty reply", "\r\n", true, ""},
		{"redis error", "-ERR boom\r\n", true, ""},
		{"invalid bulk len", "$notanint\r\n", true, ""},
		{"truncated bulk body", "$10\r\nabc", true, ""},
		{"array fallback default", "*0\r\n", false, "*0"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			replyMu.Lock()
			nextReply = tc.reply
			replyMu.Unlock()
			got, err := rs.Get(ctx, "x")
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error for %s, got %q", tc.name, string(got))
				}
			} else {
				if err != nil || string(got) != tc.wantVal {
					t.Fatalf("expected %q, got %q err=%v", tc.wantVal, string(got), err)
				}
			}
		})
	}

	// Increment error propagation
	replyMu.Lock()
	nextReply = "-ERR not an integer\r\n"
	replyMu.Unlock()
	if _, err := rs.Increment(ctx, "x", 1); err == nil {
		t.Fatal("expected Increment error")
	}

	// Dial failure against closed port
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	closedAddr := ln.Addr().String()
	_ = ln.Close()
	dead := cache.NewRedisStore(closedAddr, "", 0, "")
	dead.Timeout = 200 * time.Millisecond
	if _, err := dead.Get(ctx, "k"); err == nil {
		t.Fatal("expected dial error on closed addr")
	}

	// Sort check to keep sort import used (verify Keys order deterministically)
	ms := cache.NewMemoryStore()
	_ = ms.Put(ctx, "b", []byte("1"), 0)
	_ = ms.Put(ctx, "a", []byte("2"), 0)
	ks := ms.Keys()
	sort.Strings(ks)
	if len(ks) != 2 || ks[0] != "a" || ks[1] != "b" {
		t.Fatalf("unexpected keys: %v", ks)
	}
}
