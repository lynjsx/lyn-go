package live

import (
	"bufio"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/db"
)

// -----------------------------------------------------------------------------
// In-memory SQL driver for DatabaseTransport, Watch, and TrackReads tests

type liveSQLRow struct {
	id        int64
	channel   string
	event     string
	payload   any
	createdAt int64
}

type liveSQLState struct {
	mu       sync.Mutex
	nextID   int64
	rows     []liveSQLRow
	failExec func(q string) error
	failQry  func(q string) error
	made     bool // the table of the events
	raced    bool // another process makes it right after an event couldn't be stored
}

var (
	liveSQLMu   sync.Mutex
	liveSQLReg  = map[string]*liveSQLState{}
	liveSQLSeq  int64
	liveSQLOnce sync.Once
)

type liveSQLDriver struct{}

func newTestDB(t *testing.T) (*db.Connection, *liveSQLState) {
	t.Helper()
	liveSQLOnce.Do(func() {
		sql.Register("lynlive_mock_sqlite", &liveSQLDriver{})
	})
	dsn := fmt.Sprintf("live_dsn_%d", atomic.AddInt64(&liveSQLSeq, 1))
	st := &liveSQLState{}
	liveSQLMu.Lock()
	liveSQLReg[dsn] = st
	liveSQLMu.Unlock()

	conn, err := db.Connect("lynlive_mock_sqlite", dsn, "live_test_"+dsn)
	if err != nil {
		t.Fatalf("db.Connect failed: %v", err)
	}
	t.Cleanup(func() {
		_ = conn.DB.Close()
		liveSQLMu.Lock()
		delete(liveSQLReg, dsn)
		liveSQLMu.Unlock()
	})
	return conn, st
}

func (d *liveSQLDriver) Open(dsn string) (driver.Conn, error) {
	liveSQLMu.Lock()
	st := liveSQLReg[dsn]
	liveSQLMu.Unlock()
	if st == nil {
		return nil, fmt.Errorf("unknown dsn %q", dsn)
	}
	return &liveSQLConn{st: st}, nil
}

type liveSQLConn struct{ st *liveSQLState }

func (c *liveSQLConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (c *liveSQLConn) Close() error                        { return nil }
func (c *liveSQLConn) Begin() (driver.Tx, error)           { return &liveSQLTx{}, nil }

type liveSQLTx struct{}

func (t *liveSQLTx) Commit() error   { return nil }
func (t *liveSQLTx) Rollback() error { return nil }

type liveSQLRes struct {
	lastID   int64
	affected int64
}

func (r liveSQLRes) LastInsertId() (int64, error) { return r.lastID, nil }
func (r liveSQLRes) RowsAffected() (int64, error) { return r.affected, nil }

func (c *liveSQLConn) ExecContext(_ context.Context, query string, named []driver.NamedValue) (driver.Result, error) {
	c.st.mu.Lock()
	defer c.st.mu.Unlock()
	if c.st.failExec != nil {
		if err := c.st.failExec(query); err != nil {
			return nil, err
		}
	}
	args := make([]any, len(named))
	for i, nv := range named {
		args[i] = nv.Value
	}
	if strings.HasPrefix(query, `CREATE TABLE`) && strings.Contains(query, EventsTable) {
		c.st.made = true
	}
	if strings.HasPrefix(query, `INSERT INTO "_lyn_live_events"`) {
		if !c.st.made {
			c.st.made = c.st.raced
			return nil, errors.New("no such table: _lyn_live_events")
		}
		first := 0
		if strings.Contains(query, "sqlite_sequence") { // SQLite: the clock's number is the first value
			first = 1
			c.st.nextID = max(c.st.nextID, toInt64(args[0])-1)
		}
		c.st.nextID++
		c.st.rows = append(c.st.rows, liveSQLRow{
			id:        c.st.nextID,
			channel:   fmt.Sprint(args[first]),
			event:     fmt.Sprint(args[first+1]),
			payload:   args[first+2],
			createdAt: toInt64(args[first+3]),
		})
		return liveSQLRes{lastID: c.st.nextID, affected: 1}, nil
	}
	if strings.HasPrefix(query, `DELETE FROM "_lyn_live_events"`) && len(args) == 1 {
		cutoff := toInt64(args[0])
		kept := c.st.rows[:0]
		var removed int64
		for _, r := range c.st.rows {
			if r.createdAt <= cutoff {
				removed++
				continue
			}
			kept = append(kept, r)
		}
		c.st.rows = kept
		return liveSQLRes{affected: removed}, nil
	}
	if strings.HasPrefix(query, "INSERT") {
		c.st.nextID++
		return liveSQLRes{lastID: c.st.nextID, affected: 1}, nil
	}
	return liveSQLRes{lastID: 0, affected: 1}, nil
}

func (c *liveSQLConn) QueryContext(_ context.Context, query string, named []driver.NamedValue) (driver.Rows, error) {
	c.st.mu.Lock()
	defer c.st.mu.Unlock()
	if c.st.failQry != nil {
		if err := c.st.failQry(query); err != nil {
			return nil, err
		}
	}
	args := make([]any, len(named))
	for i, nv := range named {
		args[i] = nv.Value
	}
	if strings.Contains(query, `"_lyn_live_events"`) {
		if !c.st.made {
			return nil, errors.New("no such table: _lyn_live_events")
		}
		if m := reNewest.FindStringSubmatch(query); m != nil {
			most, _ := strconv.Atoi(m[2])
			var data [][]driver.Value
			for i := len(c.st.rows) - 1; i >= 0 && len(data) < most; i-- {
				if r := c.st.rows[i]; m[1] == `"channel"` {
					data = append(data, []driver.Value{r.channel})
				} else {
					payload := r.payload
					if text, ok := payload.(string); ok {
						payload = text[:min(len(text), recentPayload)]
					}
					data = append(data, []driver.Value{r.id, r.channel, r.event, r.createdAt, payload})
				}
			}
			cols := []string{"id", "channel", "event", "created_at", "payload"}
			if m[1] == `"channel"` {
				cols = cols[1:2]
			}
			return &liveSQLRows{cols: cols, data: data}, nil
		}
		if strings.Contains(query, `ORDER BY "id" DESC`) {
			if len(c.st.rows) == 0 {
				return &liveSQLRows{cols: []string{"id"}}, nil
			}
			maxID := c.st.rows[len(c.st.rows)-1].id
			return &liveSQLRows{
				cols: []string{"id"},
				data: [][]driver.Value{{maxID}},
			}, nil
		}
		// EventsSince query: WHERE "id" > ? AND "channel" IN (?, ...)
		var since int64
		chSet := map[string]bool{}
		if len(args) >= 1 {
			since = toInt64(args[0])
			for _, a := range args[1:] {
				chSet[fmt.Sprint(a)] = true
			}
		}
		var data [][]driver.Value
		for _, r := range c.st.rows {
			if r.id > since && chSet[r.channel] {
				data = append(data, []driver.Value{r.id, r.channel, r.event, r.payload, r.createdAt})
			}
		}
		return &liveSQLRows{
			cols: []string{"id", "channel", "event", "payload", "created_at"},
			data: data,
		}, nil
	}
	if strings.Contains(query, "sqlite_master") && !c.st.made {
		return &liveSQLRows{cols: []string{"name"}}, nil
	}
	if strings.Contains(query, "sqlite_master") {
		return &liveSQLRows{cols: []string{"name"}, data: [][]driver.Value{{EventsTable}}}, nil
	}
	return &liveSQLRows{
		cols: []string{"id", "cnt"},
		data: [][]driver.Value{{int64(1), int64(1)}},
	}, nil
}

// What RecentEvents asks: the newest events, and the channels of more of them.
var reNewest = regexp.MustCompile(`^SELECT ("channel"|"id", .*SUBSTR\("payload", 1, 8193\) AS "payload") FROM "_lyn_live_events" ORDER BY "id" DESC LIMIT (\d+)$`)

type liveSQLRows struct {
	cols []string
	data [][]driver.Value
	idx  int
}

func (r *liveSQLRows) Columns() []string { return r.cols }
func (r *liveSQLRows) Close() error      { return nil }
func (r *liveSQLRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.data) {
		return io.EOF
	}
	copy(dest, r.data[r.idx])
	r.idx++
	return nil
}

// -----------------------------------------------------------------------------
// Mock TCP RESP2 Redis server for RedisTransport tests

type mockRedisServer struct {
	ln          net.Listener
	mu          sync.Mutex
	password    string
	authed      bool
	selectedDB  int
	seq         int64
	zsets       map[string][]zsetItem
	published   []string
	commands    [][]string
	failCommand map[string]string
	dropOnce    bool
	rawReply    string
	bigScan     bool
	wg          sync.WaitGroup
}

type zsetItem struct {
	score  int64
	member string
}

func startMockRedis(t *testing.T, password string) *mockRedisServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen mock redis: %v", err)
	}
	s := &mockRedisServer{
		ln:          ln,
		password:    password,
		zsets:       make(map[string][]zsetItem),
		failCommand: make(map[string]string),
	}
	s.wg.Add(1)
	go s.acceptLoop()
	t.Cleanup(func() {
		_ = ln.Close()
		s.wg.Wait()
	})
	return s
}

func (s *mockRedisServer) addr() string { return s.ln.Addr().String() }

func (s *mockRedisServer) acceptLoop() {
	defer s.wg.Done()
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return
		}
		s.wg.Add(1)
		go s.handleConn(conn)
	}
}

func (s *mockRedisServer) handleConn(conn net.Conn) {
	defer s.wg.Done()
	defer conn.Close()
	br := bufio.NewReader(conn)
	for {
		val, err := readRESP(br)
		if err != nil {
			return
		}
		arr, ok := val.([]any)
		if !ok || len(arr) == 0 {
			return
		}
		cmdArgs := make([]string, len(arr))
		for i, a := range arr {
			cmdArgs[i] = fmt.Sprint(a)
		}
		verb := strings.ToUpper(cmdArgs[0])

		s.mu.Lock()
		if s.dropOnce {
			s.dropOnce = false
			s.mu.Unlock()
			return
		}
		if s.rawReply != "" && verb != "GET" { // (EventsSince asks for the newest number first)
			raw := s.rawReply
			s.rawReply = ""
			s.mu.Unlock()
			_, _ = conn.Write([]byte(raw))
			continue
		}
		s.commands = append(s.commands, cmdArgs)
		if errMsg, bad := s.failCommand[verb]; bad {
			s.mu.Unlock()
			_, _ = conn.Write([]byte("-" + errMsg + "\r\n"))
			continue
		}
		var reply string
		switch verb {
		case "AUTH":
			if len(cmdArgs) >= 2 && cmdArgs[1] == s.password {
				s.authed = true
				reply = "+OK\r\n"
			} else {
				reply = "-WRONGPASS invalid password\r\n"
			}
		case "SELECT":
			n, _ := strconv.Atoi(cmdArgs[1])
			s.selectedDB = n
			reply = "+OK\r\n"
		case "INCR":
			s.seq++
			reply = fmt.Sprintf(":%d\r\n", s.seq)
		case "SCAN": // two keys at a time, the first of each page twice
			var keys []string
			for key := range s.zsets {
				if ok, _ := path.Match(cmdArgs[3], key); ok {
					keys = append(keys, key)
				}
			}
			slices.Sort(keys)
			from, _ := strconv.Atoi(cmdArgs[1])
			to, next := min(from+2, len(keys)), "0"
			if s.bigScan {
				to = len(keys)
			}
			if to < len(keys) {
				next = strconv.Itoa(to)
			}
			page := keys[from:to]
			if len(page) > 0 {
				page = append(page[:len(page):len(page)], page[0])
			}
			reply = fmt.Sprintf("*2\r\n$%d\r\n%s\r\n*%d\r\n", len(next), next, len(page))
			for _, key := range page {
				reply += fmt.Sprintf("$%d\r\n%s\r\n", len(key), key)
			}
		case "EVAL":
			if cmdArgs[1] == redisNewestScript {
				n, _ := strconv.Atoi(cmdArgs[2])
				most, _ := strconv.Atoi(cmdArgs[3+n])
				var lines []string
				for i, key := range cmdArgs[3 : 3+n] {
					items := s.zsets[key]
					for j := len(items) - 1; j >= 0 && len(items)-j <= most; j-- {
						lines = append(lines, fmt.Sprintf("%d %d", i+1, items[j].score))
					}
				}
				reply = fmt.Sprintf("*%d\r\n", len(lines))
				for _, line := range lines {
					reply += fmt.Sprintf("$%d\r\n%s\r\n", len(line), line)
				}
				break
			}
			// Emulates redisPublishScript atomically (the mock handles one command at a time).
			chKey, pubKey, rawJSON := cmdArgs[4], cmdArgs[5], cmdArgs[6]
			maxEv, _ := strconv.Atoi(cmdArgs[7])
			clock, _ := strconv.ParseInt(cmdArgs[9], 10, 64)
			s.seq = max(s.seq+1, clock)
			member := fmt.Sprintf(`{"id":%d,`, s.seq) + rawJSON[1:]
			s.zsets[chKey] = append(s.zsets[chKey], zsetItem{score: s.seq, member: member})
			if items := s.zsets[chKey]; len(items) > maxEv {
				s.zsets[chKey] = items[len(items)-maxEv:]
			}
			s.published = append(s.published, pubKey+"="+member)
			reply = fmt.Sprintf(":%d\r\n", s.seq)
		case "GET":
			if s.seq == 0 {
				reply = "$-1\r\n"
			} else {
				str := strconv.FormatInt(s.seq, 10)
				reply = fmt.Sprintf("$%d\r\n%s\r\n", len(str), str)
			}
		case "ZADD":
			key := cmdArgs[1]
			sc, _ := strconv.ParseInt(cmdArgs[2], 10, 64)
			mem := cmdArgs[3]
			s.zsets[key] = append(s.zsets[key], zsetItem{score: sc, member: mem})
			reply = ":1\r\n"
		case "ZREMRANGEBYRANK":
			key := cmdArgs[1]
			stop, _ := strconv.Atoi(cmdArgs[3])
			items := s.zsets[key]
			// stop is negative index like -(maxEvents+1)
			end := len(items) + stop
			if end >= 0 && end < len(items) {
				s.zsets[key] = items[end+1:]
			}
			reply = ":0\r\n"
		case "EXPIRE":
			reply = ":1\r\n"
		case "PUBLISH":
			s.published = append(s.published, cmdArgs[1]+"="+cmdArgs[2])
			reply = ":1\r\n"
		case "ZRANGEBYSCORE":
			key := cmdArgs[1]
			minStr := strings.TrimPrefix(cmdArgs[2], "(")
			minScore, _ := strconv.ParseInt(minStr, 10, 64)
			maxScore, err := strconv.ParseInt(cmdArgs[3], 10, 64)
			if err != nil {
				maxScore = math.MaxInt64 // +inf
			}
			if minStr == cmdArgs[2] {
				minScore-- // not the open end "("
			}
			var matched []string
			for _, it := range s.zsets[key] {
				if it.score > minScore && it.score <= maxScore {
					matched = append(matched, it.member)
				}
			}
			var b strings.Builder
			b.WriteString(fmt.Sprintf("*%d\r\n", len(matched)))
			for _, m := range matched {
				b.WriteString(fmt.Sprintf("$%d\r\n%s\r\n", len(m), m))
			}
			reply = b.String()
		default:
			reply = "+OK\r\n"
		}
		s.mu.Unlock()
		if _, err := conn.Write([]byte(reply)); err != nil {
			return
		}
	}
}

// -----------------------------------------------------------------------------
// Tests

func TestMemoryTransportAndConcurrency(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1700000000, 0)
	mt := NewMemoryTransport(3)
	mt.now = func() time.Time { return now }
	const base = int64(1) << 50 // a number that the clock hasn't reached
	mt.seq, mt.floor = base, base

	if mt.HubConnectionFor([]string{"a"}, time.Minute) != nil {
		t.Fatal("MemoryTransport.HubConnectionFor must return nil")
	}
	if evs, cur, err := mt.EventsSince(ctx, nil, -5); err != nil || cur != 0 || len(evs) != 0 {
		t.Fatalf("empty channels EventsSince: %v %d %v", evs, cur, err)
	}
	if cur, err := mt.LatestCursor(ctx); err != nil || cur != base {
		t.Fatalf("expected cursor 0, got %d %v", cur, err)
	}

	// Publish 4 events with ring cap 3 -> event 1 evicted
	for i := 1; i <= 4; i++ {
		now = now.Add(10 * time.Second)
		id, err := mt.Publish(ctx, "orders", "change", map[string]any{"n": i})
		if err != nil || id != base+int64(i) {
			t.Fatalf("Publish %d: id=%d err=%v", i, id, err)
		}
	}
	if cur, _ := mt.LatestCursor(ctx); cur != base+4 {
		t.Fatalf("expected LatestCursor 4, got %d", cur)
	}

	// Fast O(1) skip when since >= channel cursor
	evs, cur, err := mt.EventsSince(ctx, []string{"orders"}, base+4)
	if err != nil || cur != base+4 || len(evs) != 0 {
		t.Fatalf("expected empty fast-path result, got %+v cur=%d err=%v", evs, cur, err)
	}

	// Fetch retained events (2, 3, 4)
	evs, cur, err = mt.EventsSince(ctx, []string{"orders", "other"}, 0)
	if err != nil || cur != base+4 || len(evs) != 3 || evs[0].ID != base+2 {
		t.Fatalf("unexpected retained events: %+v cur=%d err=%v", evs, cur, err)
	}

	// Prune events older than 15s (now = +40s, cutoff = +25s -> ev 2 (+20s) pruned, ev 3 (+30s) & 4 (+40s) kept)
	removed, err := mt.Prune(ctx, 15*time.Second)
	if err != nil || removed != 1 {
		t.Fatalf("expected 1 pruned event, got %d %v", removed, err)
	}
	// Negative retention clamps to 0 -> prunes remaining
	removed, err = mt.Prune(ctx, -time.Second)
	if err != nil || removed != 2 {
		t.Fatalf("expected 2 pruned events with negative retention, got %d %v", removed, err)
	}

	// Cap at defaultSinceLimit (200) + concurrent safety under -race
	mtBig := NewMemoryTransport()
	var wg sync.WaitGroup
	for i := 0; i < 210; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			_, _ = mtBig.Publish(ctx, "feed", "tick", n)
			_, _, _ = mtBig.EventsSince(ctx, []string{"feed"}, 0)
		}(i)
	}
	wg.Wait()
	evs, _, err = mtBig.EventsSince(ctx, []string{"feed"}, 0)
	if err != nil || len(evs) != defaultSinceLimit {
		t.Fatalf("expected EventsSince capped at %d, got %d err=%v", defaultSinceLimit, len(evs), err)
	}
}

func TestDatabaseTransportLifecycleAndErrors(t *testing.T) {
	ctx := context.Background()
	conn, st := newTestDB(t)
	now := time.Unix(1700001000, 0)
	dt := NewDatabaseTransport(conn)
	dt.now = func() time.Time { return now }

	if dt.HubConnectionFor([]string{"orders"}, time.Minute) != nil {
		t.Fatal("DatabaseTransport.HubConnectionFor must return nil")
	}
	if evs, cur, err := dt.EventsSince(ctx, nil, -1); err != nil || cur != 0 || len(evs) != 0 {
		t.Fatalf("unexpected empty EventsSince: %v %d %v", evs, cur, err)
	}
	if cur, err := dt.LatestCursor(ctx); err != nil || cur != 0 {
		t.Fatalf("expected initial cursor 0, got %d %v", cur, err)
	}

	const first = 1700001000 * 1000 // the clock's milliseconds
	id1, err := dt.Publish(ctx, "orders", "insert", map[string]any{"id": 10})
	if err != nil || id1 != first {
		t.Fatalf("Publish 1 failed: %d %v", id1, err)
	}
	now = now.Add(30 * time.Second)
	id2, err := dt.Publish(ctx, "orders", "update", nil)
	if err != nil || id2 != first+30_000 {
		t.Fatalf("Publish 2 failed: %d %v", id2, err)
	}

	id3, err := dt.Publish(ctx, "alerts", "ping", "hi") // in the same millisecond
	if err != nil || id3 != id2+1 {
		t.Fatalf("Publish 3 failed: %d %v", id3, err)
	}

	evs, cur, err := dt.EventsSince(ctx, []string{"orders"}, 0)
	if err != nil || cur != id2 || len(evs) != 2 || evs[0].Event != "insert" || evs[1].Payload != nil {
		t.Fatalf("unexpected DatabaseTransport EventsSince: %+v cur=%d err=%v", evs, cur, err)
	}

	// Whichever process stored the event
	dtFresh := NewDatabaseTransport(conn)
	if c, err := dtFresh.LatestCursor(ctx); err != nil || c != id3 {
		t.Fatalf("expected queried LatestCursor 3, got %d %v", c, err)
	}

	// Prune older than 10s (removes id1 at t+0, keeps id2 & id3 at t+30s)
	removed, err := dt.Prune(ctx, 10*time.Second)
	if err != nil || removed != 1 {
		t.Fatalf("expected 1 pruned DB row, got %d %v", removed, err)
	}
	// Negative retention clamps to 0
	if _, err := dt.Prune(ctx, -time.Second); err != nil {
		t.Fatalf("negative retention Prune failed: %v", err)
	}

	// Non-marshalable payload returns error
	if _, err := dt.Publish(ctx, "orders", "bad", make(chan int)); err == nil {
		t.Fatal("expected JSON marshal error")
	}

	// Error paths: ensureTable fail, insert fail, query fail, delete fail, nil conn
	dtErr := NewDatabaseTransport(conn)
	st.mu.Lock()
	st.failExec = func(q string) error { return errors.New("ddl boom") }
	st.mu.Unlock()
	if _, err := dtErr.Publish(ctx, "orders", "e", nil); err == nil {
		t.Fatal("expected ensureTable error on Publish")
	}
	if _, err := dtErr.Prune(ctx, time.Minute); err == nil {
		t.Fatal("expected an error on Prune")
	}
	if _, _, err := dtErr.EventsSince(ctx, []string{"orders"}, 0); err != nil {
		t.Fatalf("reading makes no table: %v", err)
	}

	// After table is ensured, fail DML/SELECT
	st.mu.Lock()
	st.failExec = func(q string) error {
		if strings.HasPrefix(q, "INSERT") || strings.HasPrefix(q, "DELETE") {
			return errors.New("dml boom")
		}
		return nil
	}
	st.failQry = func(string) error { return errors.New("select boom") }
	st.mu.Unlock()
	if _, err := dt.Publish(ctx, "orders", "e", nil); err == nil {
		t.Fatal("expected insert error")
	}
	if _, _, err := dt.EventsSince(ctx, []string{"orders"}, 0); err == nil {
		t.Fatal("expected select error")
	}
	if _, err := dt.Prune(ctx, time.Minute); err == nil {
		t.Fatal("expected delete error")
	}

	// Nil connection fallback when default is also nil
	prevDef := db.Default()
	db.Register("nonexistent_live_driver", "dsn")
	t.Cleanup(func() {
		if prevDef != nil {
			db.RegisterDB("lynlive_mock_sqlite", prevDef.DB)
		}
	})
	dtNil := NewDatabaseTransport(nil)
	if _, err := dtNil.Publish(ctx, "orders", "e", nil); err == nil {
		t.Fatal("expected nil conn error on Publish")
	}
	if _, _, err := dtNil.EventsSince(ctx, []string{"orders"}, 0); err == nil {
		t.Fatal("expected nil conn error on EventsSince")
	}
	if _, err := dtNil.Prune(ctx, time.Minute); err == nil {
		t.Fatal("expected nil conn error on Prune")
	}
	if _, err := dtNil.LatestCursor(ctx); err == nil {
		t.Fatal("expected nil conn error on LatestCursor")
	}

	// toInt64 helper coverage for int, float64, string, default
	if toInt64(int(5)) != 5 || toInt64(float64(7)) != 7 || toInt64("9") != 9 || toInt64(struct{}{}) != 0 {
		t.Fatal("unexpected toInt64 conversion")
	}
}

func TestChannelAuthWatchAndTrackReads(t *testing.T) {
	ctx := context.Background()
	conn, _ := newTestDB(t)
	t.Cleanup(func() {
		db.SetReadHook(nil)
		db.SetWriteHook(nil)
	})

	m := NewManager()

	// Empty pattern/table ignored safely
	m.Channel("   ", func(*http.Request, map[string]string) bool { return true })
	m.Watch("   ")

	// Deny-by-default & invalid channel names
	req := httptest.NewRequest(http.MethodGet, "/_lyn/live", nil)
	if m.Authorize(req, "orders") {
		t.Fatal("unregistered channel must be denied")
	}
	if m.Authorize(req, "") || m.Authorize(req, strings.Repeat("a", 200)) || m.Authorize(req, "bad\nchan") {
		t.Fatal("invalid channel names must be denied")
	}

	// Register channels (exact, parameterized, multi-param, overwrite, nil guard, job:{id}, autoWatch=false)
	m.Channel("orders", func(r *http.Request, _ map[string]string) bool {
		return r.Header.Get("X-User") != ""
	})
	// Overwrite orders guard
	m.Channel("orders", func(r *http.Request, _ map[string]string) bool {
		return r.Header.Get("X-Auth") == "ok"
	})
	m.Channel("orders:{id}", func(r *http.Request, params map[string]string) bool {
		return r.Header.Get("X-Auth") == "ok" && params["id"] != "forbidden"
	})
	m.Channel("comments:{id}", func(r *http.Request, params map[string]string) bool {
		return params["id"] != ""
	})
	m.Channel("job:{id}", func(_ *http.Request, params map[string]string) bool {
		return params["id"] != ""
	})
	m.Channel("org:{org}:room:{room}", func(_ *http.Request, params map[string]string) bool {
		return params["org"] == "acme" && params["room"] == "general"
	})
	m.Channel("nilguard", nil, false)
	m.Channel("unwatched_tbl", func(*http.Request, map[string]string) bool { return true }, false)

	// Guard evaluation
	authedReq := httptest.NewRequest(http.MethodGet, "/_lyn/live", nil)
	authedReq.Header.Set("X-Auth", "ok")
	if m.Authorize(req, "orders") {
		t.Fatal("unauthenticated request should be denied")
	}
	if !m.Authorize(authedReq, "orders") {
		t.Fatal("authenticated request should be allowed on orders")
	}
	if !m.Authorize(authedReq, "orders:42") || m.Authorize(authedReq, "orders:forbidden") {
		t.Fatal("unexpected orders:{id} auth result")
	}
	if !m.Authorize(authedReq, "org:acme:room:general") || m.Authorize(authedReq, "org:other:room:general") {
		t.Fatal("unexpected multi-param auth result")
	}
	if m.Authorize(authedReq, "nilguard") {
		t.Fatal("nil guard must deny")
	}

	// Auto-watch check: orders and comments watched, job & unwatched_tbl NOT watched
	stats := m.Stats()
	watched := stats["watchedTables"].([]string)
	if len(watched) != 2 || watched[0] != "comments" || watched[1] != "orders" {
		t.Fatalf("expected [comments orders] auto-watched, got %v", watched)
	}

	// String scalar ID & non-scalar ID coverage
	if !isScalarID("uuid-1") || isScalarID("") || isScalarID(struct{}{}) {
		t.Fatal("unexpected isScalarID results")
	}

	// Watch table with NO table:{id} pattern so hasChannelMatchingLocked returns false
	m.Watch("notes")
	if _, err := conn.Table("notes").Insert(ctx, map[string]any{"id": "note-1", "body": "hi"}); err != nil {
		t.Fatal(err)
	}
	noteChs, _ := m.TrackReads(ctx, func() {
		_, _ = conn.Table("notes").WhereEq("id", "note-1").Get(ctx)
	})
	if len(noteChs) != 1 || noteChs[0] != "notes" {
		t.Fatalf("expected fallback to table channel [notes], got %v", noteChs)
	}

	// DB writes on watched table publish to table and table:<id>
	if _, err := conn.Table("orders").Insert(ctx, map[string]any{"id": 42, "total": 100}); err != nil {
		t.Fatal(err)
	}
	evs, _, err := m.transport.EventsSince(ctx, []string{"orders", "orders:42"}, 0)
	if err != nil || len(evs) != 2 {
		t.Fatalf("expected 2 live events (orders + orders:42), got %+v err=%v", evs, err)
	}

	// Writes on unwatched table or _lyn_live_events produce nothing
	if err := NewDatabaseTransport(conn).ensureTable(ctx, conn); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Table("sessions").Insert(ctx, map[string]any{"sid": "x"}); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Table(EventsTable).Insert(ctx, map[string]any{"channel": "x", "event": "e", "payload": nil, "created_at": 1}); err != nil {
		t.Fatal(err)
	}

	// Custom TableMapper (returns custom channels & nil case)
	m.Watch("invoices", func(ev db.WriteEvent) []string {
		if ev.Action == "delete" {
			return nil
		}
		return []string{"billing", "  ", fmt.Sprintf("invoice:%v", ev.ID)}
	})
	if _, err := conn.Table("invoices").Insert(ctx, map[string]any{"id": 7}); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Table("invoices").WhereEq("id", 7).Delete(ctx); err != nil {
		t.Fatal(err)
	}
	evs, _, err = m.transport.EventsSince(ctx, []string{"billing", "invoice:7"}, 0)
	if err != nil || len(evs) != 2 {
		t.Fatalf("expected 2 mapped invoice events, got %+v err=%v", evs, err)
	}

	// TrackReads: dedupes watched table & table:<id>, ignores unwatched & _lyn_live_events, handles derived txCtx
	type ctxKey string
	ctxA := context.WithValue(ctx, ctxKey("req"), "A")
	ctxB := context.WithValue(ctx, ctxKey("req"), "B")

	var chsA, chsB []string
	var curA int64
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		chsA, curA = m.TrackReads(ctxA, func() {
			_, _ = conn.Table("orders").WhereEq("id", 42).Get(ctxA)
			_, _ = conn.Table("orders").WhereEq("id", 42).First(ctxA) // duplicate
			_, _ = conn.Table("orders").Count(ctxA)
			_, _ = conn.Table("sessions").Get(ctxA)  // unwatched -> ignored
			_, _ = conn.Table(EventsTable).Get(ctxA) // internal -> ignored
			_ = conn.Transaction(ctxA, func(txCtx context.Context) error {
				_, _ = conn.Table("invoices").Get(txCtx) // derived child ctx fallback
				return nil
			})
		})
	}()
	go func() {
		defer wg.Done()
		chsB, _ = m.TrackReads(ctxB, func() {
			_, _ = conn.Table("invoices").Get(ctxB)
		})
	}()
	wg.Wait()

	if curA < 4 {
		t.Fatalf("expected cursor >= 4, got %d", curA)
	}
	sort.Strings(chsA)
	if len(chsA) < 2 {
		t.Fatalf("expected tracked channels for ctxA, got %v", chsA)
	}
	hasOrderRow, hasOrders := false, false
	for _, c := range chsA {
		if c == "orders:42" {
			hasOrderRow = true
		}
		if c == "orders" {
			hasOrders = true
		}
	}
	if !hasOrderRow || !hasOrders {
		t.Fatalf("expected orders and orders:42 in chsA, got %v", chsA)
	}
	if len(chsB) != 1 || chsB[0] != "invoices" {
		t.Fatalf("expected [invoices] for ctxB, got %v", chsB)
	}

	// handleRead when no active trackers is a no-op
	m.handleRead(ctx, db.ReadEvent{Table: "orders"})
	// sameContext edge cases (nil & uncomparable dynamic context type)
	if !sameContext(nil, nil) || sameContext(nil, ctx) {
		t.Fatal("unexpected nil sameContext")
	}
	uncomp := uncomparableCtx{Context: ctx, s: []int{1}}
	if sameContext(uncomp, ctx) {
		t.Fatal("uncomparable ctx must return false without panicking")
	}
}

type uncomparableCtx struct {
	context.Context
	s []int
}

func TestHubTokensAndNotifyHub(t *testing.T) {
	ctx := context.Background()
	m := NewManager()
	now := time.Unix(1700002000, 0)
	m.now = func() time.Time { return now }

	// Invalid hub URL
	if err := m.UseHub("ftp://bad.host", "sec"); err == nil {
		t.Fatal("expected error for non-http hub URL")
	}
	// Sign/Verify without secret fails
	if _, err := m.SignToken([]string{"orders"}, time.Minute); err == nil {
		t.Fatal("expected error signing without secret")
	}
	if _, err := m.VerifyToken("a.b"); err == nil {
		t.Fatal("expected error verifying without secret")
	}

	var gotSecret string
	var gotEvent Event
	hubSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotSecret = r.Header.Get("X-Lyn-Live-Secret")
		_ = json.NewDecoder(r.Body).Decode(&gotEvent)
		w.WriteHeader(http.StatusOK)
	}))
	defer hubSrv.Close()

	if err := m.UseHub(hubSrv.URL+"/", "top-secret"); err != nil {
		t.Fatal(err)
	}

	// Sign & verify round-trip (with duplicate channels and default ttl=0)
	tok, err := m.SignToken([]string{"orders", "orders", "chat"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	chs, err := m.VerifyToken(tok)
	if err != nil || len(chs) != 2 || chs[0] != "orders" || chs[1] != "chat" {
		t.Fatalf("unexpected VerifyToken result: %v %v", chs, err)
	}

	// Expired token
	expTok, err := m.SignToken([]string{"orders"}, -10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.VerifyToken(expTok); err == nil {
		t.Fatal("expected expired token error")
	}

	// Malformed, tampered, bad base64, bad JSON tokens
	if _, err := m.VerifyToken("nodot"); err == nil {
		t.Fatal("expected malformed token error")
	}
	if _, err := m.VerifyToken(tok + "tamper"); err == nil {
		t.Fatal("expected invalid signature error")
	}
	// Valid signature over invalid base64
	badB64 := "!!!invalid!!!"
	if _, err := verifyHubToken(signRawForTest(badB64, "top-secret"), "top-secret", now); err == nil {
		t.Fatal("expected invalid base64 error")
	}
	// Valid signature over non-JSON
	notJSON := base64.RawURLEncoding.EncodeToString([]byte("{not-json"))
	if _, err := verifyHubToken(signRawForTest(notJSON, "top-secret"), "top-secret", now); err == nil {
		t.Fatal("expected invalid json payload error")
	}

	// Publish notifies external hub and triggers auto-prune
	m.SetRetention(time.Hour)
	m.SetRetention(-time.Second) // clamps to 0
	m.SetRetention(time.Hour)
	id, err := m.Publish(ctx, "orders", map[string]any{"k": "v"})
	if err != nil || id < 1_700_000_000_000 {
		t.Fatalf("Publish failed: %d %v", id, err)
	}
	if gotSecret != "top-secret" || gotEvent.Channel != "orders" || gotEvent.ID != id {
		t.Fatalf("hub did not receive expected push: secret=%q ev=%+v", gotSecret, gotEvent)
	}

	// Invalid channel name on Publish
	if _, err := m.Publish(ctx, "", nil); err == nil {
		t.Fatal("expected invalid channel error")
	}

	// HubConnectionFor returns hub+token
	hc := m.HubConnectionFor([]string{"orders"}, time.Minute)
	if hc == nil || hc.Hub != hubSrv.URL || hc.Token == "" {
		t.Fatalf("unexpected HubConnectionFor: %+v", hc)
	}

	// Clear hub with empty URL
	if err := m.UseHub("", ""); err != nil {
		t.Fatal(err)
	}
	if m.HubConnectionFor([]string{"orders"}, time.Minute) != nil {
		t.Fatal("expected nil HubConnectionFor after clearing hub")
	}
}

func signRawForTest(b64, secret string) string {
	return b64 + "." + hubTokenMAC(b64, secret)
}

func computeTestHMAC(data, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(data))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func TestServeHTTPJSONPollETagAndSSE(t *testing.T) {
	ctx := context.Background()
	m := NewManager()
	m.sseKeepalive = 25 * time.Millisecond
	m.Channel("orders", func(r *http.Request, _ map[string]string) bool {
		return r.Header.Get("X-Allow") == "1"
	})
	m.Channel("chat", func(r *http.Request, _ map[string]string) bool {
		return r.Header.Get("X-Allow") == "1"
	})

	// 405 Method Not Allowed
	rec := httptest.NewRecorder()
	m.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/_lyn/live?channels=orders", nil))
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != http.MethodGet {
		t.Fatalf("expected 405, got %d", rec.Code)
	}

	// 400 Empty channels
	rec = httptest.NewRecorder()
	m.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/_lyn/live?channels=,,,", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for empty channels, got %d", rec.Code)
	}

	// 400 Too many channels (> 32)
	many := make([]string, 33)
	for i := range many {
		many[i] = fmt.Sprintf("ch%d", i)
	}
	rec = httptest.NewRecorder()
	m.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/_lyn/live?channels="+strings.Join(many, ","), nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for >32 channels, got %d", rec.Code)
	}

	// 403 Forbidden if ANY channel is denied
	req := httptest.NewRequest(http.MethodGet, "/_lyn/live?channels=orders,secret", nil)
	req.Header.Set("X-Allow", "1")
	rec = httptest.NewRecorder()
	m.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d", rec.Code)
	}

	// JSON poll mode: empty initially -> 200 with ETag
	req = httptest.NewRequest(http.MethodGet, "/_lyn/live?channels=orders,chat&since=0", nil)
	req.Header.Set("X-Allow", "1")
	rec = httptest.NewRecorder()
	m.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	etag := rec.Header().Get("ETag")
	start := m.LatestCursor(context.Background())
	if !strings.HasPrefix(etag, fmt.Sprintf(`W/"%d-`, start)) {
		t.Fatalf("unexpected ETag: %q", etag)
	}

	// 304 Not Modified when If-None-Match matches and no new events
	req304 := httptest.NewRequest(http.MethodGet, "/_lyn/live?channels=orders,chat&since=0", nil)
	req304.Header.Set("X-Allow", "1")
	req304.Header.Set("If-None-Match", etag)
	rec = httptest.NewRecorder()
	m.ServeHTTP(rec, req304)
	if rec.Code != http.StatusNotModified {
		t.Fatalf("expected 304, got %d", rec.Code)
	}

	// Publish event -> 200 with events & new ETag; Last-Event-ID respected
	created, err := m.Publish(ctx, "orders", map[string]any{"total": 50}, "created")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Publish(ctx, "orders", map[string]any{"total": 75}, "updated"); err != nil {
		t.Fatal(err)
	}
	reqLastID := httptest.NewRequest(http.MethodGet, "/_lyn/live?channels=orders", nil)
	reqLastID.Header.Set("X-Allow", "1")
	reqLastID.Header.Set("Last-Event-ID", strconv.FormatInt(created, 10))
	rec = httptest.NewRecorder()
	m.ServeHTTP(rec, reqLastID)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	var pollBody struct {
		Cursor int64   `json:"cursor"`
		Events []Event `json:"events"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &pollBody); err != nil {
		t.Fatal(err)
	}
	if pollBody.Cursor <= created || len(pollBody.Events) != 1 || pollBody.Events[0].ID != pollBody.Cursor {
		t.Fatalf("unexpected Last-Event-ID poll response: %+v", pollBody)
	}

	// Hub metadata included in JSON poll response when hub configured
	_ = m.UseHub("https://hub.example.com", "secret-1")
	reqHub := httptest.NewRequest(http.MethodGet, "/_lyn/live?channels=orders&since=2", nil)
	reqHub.Header.Set("X-Allow", "1")
	rec = httptest.NewRecorder()
	m.ServeHTTP(rec, reqHub)
	var hubResp map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &hubResp)
	if hubResp["hub"] != "https://hub.example.com" || hubResp["token"] == "" {
		t.Fatalf("expected hub metadata in poll response: %+v", hubResp)
	}
	_ = m.UseHub("", "")

	// Transport-provided HubConnection (Mercure) takes precedence in Manager.HubConnectionFor
	prevTr := m.transport
	m.UseMercure("https://mercure.test/.well-known/mercure", "pub", "sub", "https://t/", true)
	if hc := m.HubConnectionFor([]string{"orders"}, time.Minute); hc == nil || hc.HubURL == "" {
		t.Fatalf("expected Mercure HubConnection from Manager.HubConnectionFor, got %+v", hc)
	}
	m.UseTransport(prevTr)

	// Direct publish to transport advances LatestCursor on Manager
	if _, err := prevTr.Publish(ctx, "chat", "direct", nil); err != nil {
		t.Fatal(err)
	}
	if cur := m.LatestCursor(ctx); cur < 3 {
		t.Fatalf("expected Manager.LatestCursor >= 3, got %d", cur)
	}

	// Native SSE mode with httptest.Server (live push + backlog + keepalive + clean cancel)
	srv := httptest.NewServer(m)
	defer srv.Close()

	// Test 1: SSE with backlog (since=1 -> gets event 2 immediately) + live event 3 + keepalive
	sseCtx, sseCancel := context.WithTimeout(ctx, 2*time.Second)
	defer sseCancel()
	sseReq, _ := http.NewRequestWithContext(sseCtx, http.MethodGet, srv.URL+"/_lyn/live?channels=orders&since="+strconv.FormatInt(created, 10)+"&stream=1", nil)
	sseReq.Header.Set("X-Allow", "1")
	resp, err := srv.Client().Do(sseReq)
	if err != nil {
		t.Fatalf("SSE connect failed: %v", err)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("unexpected SSE Content-Type: %q", ct)
	}

	scanner := bufio.NewScanner(resp.Body)
	linesCh := make(chan string, 64)
	go func() {
		defer close(linesCh)
		for scanner.Scan() {
			linesCh <- scanner.Text()
		}
	}()

	// Wait until backlog event 2 arrives, then push live event 3 and verify keepalive too
	sawBacklog := false
	sawLive := false
	sawKeepalive := false
	publishedLive := false
	for line := range linesCh {
		if strings.Contains(line, `"total":75`) {
			sawBacklog = true
			if !publishedLive {
				publishedLive = true
				go func() {
					// Send a stale event (ID <= cursor) directly to subscriber to cover dedup guard, then live event
					m.notifySubscribers(Event{ID: created + 1, Channel: "orders", Event: "dup"})
					_, _ = m.Publish(ctx, "orders", map[string]any{"live": true}, "pushed")
				}()
			}
		}
		if strings.Contains(line, `"live":true`) {
			sawLive = true
		}
		if line == ": keepalive" {
			sawKeepalive = true
		}
		if sawBacklog && sawLive && sawKeepalive {
			sseCancel()
			break
		}
	}
	_ = resp.Body.Close()
	if !sawBacklog || !sawLive || !sawKeepalive {
		t.Fatalf("SSE missing frames: backlog=%v live=%v keepalive=%v", sawBacklog, sawLive, sawKeepalive)
	}

	newest := m.LatestCursor(ctx)
	// Test 2: SSE via Accept: text/event-stream header with no backlog & default keepalive (<=0) -> emits `: cursor <newest>`
	m.sseKeepalive = 0
	sseCtx2, sseCancel2 := context.WithTimeout(ctx, 2*time.Second)
	defer sseCancel2()
	sseReq2, _ := http.NewRequestWithContext(sseCtx2, http.MethodGet, srv.URL+"/_lyn/live?channels=orders&since="+strconv.FormatInt(newest, 10), nil)
	sseReq2.Header.Set("X-Allow", "1")
	sseReq2.Header.Set("Accept", "text/event-stream")
	resp2, err := srv.Client().Do(sseReq2)
	if err != nil {
		t.Fatal(err)
	}
	sc2 := bufio.NewScanner(resp2.Body)
	sawCursorComment := false
	for sc2.Scan() {
		if sc2.Text() == fmt.Sprintf(": cursor %d", newest) {
			sawCursorComment = true
			sseCancel2()
			break
		}
	}
	_ = resp2.Body.Close()
	if !sawCursorComment {
		t.Fatal("expected `: cursor <newest>` comment on empty SSE backlog")
	}

	// Transport error -> 500 in both JSON and SSE modes
	m.UseTransport(&errTransport{})
	reqErr := httptest.NewRequest(http.MethodGet, "/_lyn/live?channels=orders", nil)
	reqErr.Header.Set("X-Allow", "1")
	rec = httptest.NewRecorder()
	m.ServeHTTP(rec, reqErr)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on JSON transport error, got %d", rec.Code)
	}
	reqErrSSE := httptest.NewRequest(http.MethodGet, "/_lyn/live?channels=orders&stream=1", nil)
	reqErrSSE.Header.Set("X-Allow", "1")
	rec = httptest.NewRecorder()
	m.ServeHTTP(rec, reqErrSSE)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on SSE transport error, got %d", rec.Code)
	}
	if _, err := m.Publish(ctx, "orders", "x"); err == nil {
		t.Fatal("expected Publish error from errTransport")
	}
	if name := m.Stats()["transport"]; name != "*live.errTransport" {
		t.Fatalf("unexpected custom transport name: %v", name)
	}
	// LatestCursor falls back to m.lastCursor on non-cursorProvider transport; the memory transport's
	// cursor (4) was dropped when the transport changed, and errTransport published nothing
	if cur := m.LatestCursor(ctx); cur != 0 {
		t.Fatalf("expected fallback cursor 0 after the transport change, got %d", cur)
	}
}

type errTransport struct{}

func (e *errTransport) Publish(context.Context, string, string, any) (int64, error) {
	return 0, errors.New("publish fail")
}
func (e *errTransport) EventsSince(context.Context, []string, int64) ([]Event, int64, error) {
	return nil, 0, errors.New("since fail")
}
func (e *errTransport) Prune(context.Context, time.Duration) (int64, error) { return 0, nil }
func (e *errTransport) HubConnectionFor([]string, time.Duration) *HubConnection {
	return nil
}

func TestRedisTransportWithMockRESP2Server(t *testing.T) {
	ctx := context.Background()
	srv := startMockRedis(t, "s3cr3t")

	// Defaults when empty args passed
	defRT := NewRedisTransport("", "", 0, "", 0, -time.Second)
	if defRT.addr != "127.0.0.1:6379" || defRT.prefix != "lyn:live" || defRT.maxEvents != 500 || defRT.ttl != 0 {
		t.Fatalf("unexpected RedisTransport defaults: %+v", defRT)
	}

	rt := NewRedisTransport(srv.addr(), "s3cr3t", 2, "app:live", 2, 500*time.Millisecond)
	rt.now = func() time.Time { return time.Unix(0, 0) } // the numbers begin at 1
	defer rt.Close()

	// Empty channels EventsSince
	if evs, cur, err := rt.EventsSince(ctx, nil, -1); err != nil || cur != 0 || len(evs) != 0 {
		t.Fatalf("empty channels Redis EventsSince: %v %d %v", evs, cur, err)
	}
	// Initial cursor when seq is nil ($-1)
	if cur, err := rt.LatestCursor(ctx); err != nil || cur != 0 {
		t.Fatalf("expected initial redis cursor 0, got %d %v", cur, err)
	}

	// Publish across two channels (also exercises ZREMRANGEBYRANK trimming with maxEvents=2)
	id1, err := rt.Publish(ctx, "orders", "created", map[string]any{"n": 1})
	if err != nil || id1 != 1 {
		t.Fatalf("redis Publish 1 failed: %d %v", id1, err)
	}
	id2, err := rt.Publish(ctx, "chat", "msg", "hello")
	if err != nil || id2 != 2 {
		t.Fatalf("redis Publish 2 failed: %d %v", id2, err)
	}
	id3, err := rt.Publish(ctx, "orders", "updated", map[string]any{"n": 3})
	if err != nil || id3 != 3 {
		t.Fatalf("redis Publish 3 failed: %d %v", id3, err)
	}

	// Verify AUTH, SELECT, INCR, ZADD, ZREMRANGEBYRANK, EXPIRE, PUBLISH were all executed
	srv.mu.Lock()
	authed := srv.authed
	selDB := srv.selectedDB
	pubCount := len(srv.published)
	srv.mu.Unlock()
	if !authed || selDB != 2 || pubCount != 3 {
		t.Fatalf("expected AUTH=true SELECT=2 PUBLISH=3, got authed=%v db=%d pub=%d", authed, selDB, pubCount)
	}

	// EventsSince merges and sorts across channels
	evs, cur, err := rt.EventsSince(ctx, []string{"chat", "orders"}, 0)
	if err != nil || cur != 3 || len(evs) != 3 || evs[0].ID != 1 || evs[1].ID != 2 || evs[2].ID != 3 {
		t.Fatalf("unexpected redis EventsSince: %+v cur=%d err=%v", evs, cur, err)
	}

	// LatestCursor returns 3
	if cur, err := rt.LatestCursor(ctx); err != nil || cur != 3 {
		t.Fatalf("expected redis LatestCursor 3, got %d %v", cur, err)
	}

	// Prune returns 0, nil
	if n, err := rt.Prune(ctx, time.Minute); err != nil || n != 0 {
		t.Fatalf("unexpected redis Prune: %d %v", n, err)
	}

	// WithHub & HubConnectionFor (valid and invalid URL)
	if rt.HubConnectionFor([]string{"orders"}, time.Minute) != nil {
		t.Fatal("expected nil HubConnectionFor before WithHub")
	}
	rt.WithHub("ftp://invalid", "sec")
	if rt.HubConnectionFor([]string{"orders"}, time.Minute) != nil {
		t.Fatal("expected nil HubConnectionFor for invalid hub URL")
	}
	rt.WithHub("https://sse.example.com/", "redis-hub-secret")
	hc := rt.HubConnectionFor([]string{"orders"}, time.Minute)
	if hc == nil || hc.Hub != "https://sse.example.com" || hc.Token == "" {
		t.Fatalf("unexpected Redis WithHub HubConnectionFor: %+v", hc)
	}

	// Reconnect after server drops connection once
	srv.mu.Lock()
	srv.dropOnce = true
	srv.mu.Unlock()
	if _, err := rt.LatestCursor(ctx); err == nil {
		t.Fatal("expected error when server dropped connection")
	}
	// Next call reconnects cleanly
	if cur, err := rt.LatestCursor(ctx); err != nil || cur != 3 {
		t.Fatalf("expected reconnect to succeed, got cur=%d err=%v", cur, err)
	}

	// Close when never opened is a safe no-op
	if err := defRT.Close(); err != nil {
		t.Fatalf("Close on unopened RedisTransport failed: %v", err)
	}

	// Context with deadline exercises SetDeadline(dl)
	dlCtx, dlCancel := context.WithTimeout(ctx, 2*time.Second)
	defer dlCancel()
	if cur, err := rt.LatestCursor(dlCtx); err != nil || cur != 3 {
		t.Fatalf("expected LatestCursor with deadline 3, got %d %v", cur, err)
	}

	// EventsSince handles non-array reply (*-1), non-string element (:42), and >200 cap across channels
	srv.mu.Lock()
	srv.rawReply = "*-1\r\n"
	srv.mu.Unlock()
	if evs, _, err := rt.EventsSince(ctx, []string{"nullch"}, 0); err != nil || len(evs) != 0 {
		t.Fatalf("expected empty on null array, got %v %v", evs, err)
	}
	srv.mu.Lock()
	srv.rawReply = "*1\r\n:42\r\n"
	srv.mu.Unlock()
	if evs, _, err := rt.EventsSince(ctx, []string{"intch"}, 0); err != nil || len(evs) != 0 {
		t.Fatalf("expected empty on non-string array element, got %v %v", evs, err)
	}
	// Populate >200 events across two channels to exercise defaultSinceLimit slice cap
	srv.mu.Lock()
	srv.seq = 409
	for i := 100; i < 210; i++ {
		raw1, _ := json.Marshal(Event{ID: int64(i), Channel: "capA", Event: "e"})
		raw2, _ := json.Marshal(Event{ID: int64(i + 200), Channel: "capB", Event: "e"})
		srv.zsets["app:live:ch:capA"] = append(srv.zsets["app:live:ch:capA"], zsetItem{score: int64(i), member: string(raw1)})
		srv.zsets["app:live:ch:capB"] = append(srv.zsets["app:live:ch:capB"], zsetItem{score: int64(i + 200), member: string(raw2)})
	}
	srv.mu.Unlock()
	if evs, _, err := rt.EventsSince(ctx, []string{"capA", "capB"}, 0); err != nil || len(evs) != defaultSinceLimit {
		t.Fatalf("expected capped %d redis events, got %d err=%v", defaultSinceLimit, len(evs), err)
	}

	// Redis -ERR reply errors for each Publish step and EventsSince (and inspect err.Error())
	for _, verb := range []string{"EVAL"} {
		srv.mu.Lock()
		srv.failCommand = map[string]string{verb: "ERR fail " + verb}
		srv.mu.Unlock()
		if _, err := rt.Publish(ctx, "orders", "e", nil); err == nil || !strings.Contains(err.Error(), "redis error:") {
			t.Fatalf("expected Publish redis error when %s fails, got %v", verb, err)
		}
	}
	srv.mu.Lock()
	srv.failCommand = map[string]string{"ZRANGEBYSCORE": "ERR fail range", "GET": "ERR fail get"}
	srv.mu.Unlock()
	if _, _, err := rt.EventsSince(ctx, []string{"orders"}, 0); err == nil {
		t.Fatal("expected EventsSince error on ZRANGEBYSCORE fail")
	}
	if _, err := rt.LatestCursor(ctx); err == nil {
		t.Fatal("expected LatestCursor error on GET fail")
	}
	srv.mu.Lock()
	srv.failCommand = map[string]string{}
	srv.mu.Unlock()

	// Non-marshalable payload error
	if _, err := rt.Publish(ctx, "orders", "bad", make(chan int)); err == nil {
		t.Fatal("expected json marshal error on Redis Publish")
	}

	// Wrong AUTH password & SELECT error & unreachable address
	badAuth := NewRedisTransport(srv.addr(), "wrongpass", 0, "p", 10, time.Second)
	if _, err := badAuth.LatestCursor(ctx); err == nil {
		t.Fatal("expected AUTH failure")
	}
	srv.mu.Lock()
	srv.failCommand = map[string]string{"SELECT": "ERR invalid DB"}
	srv.mu.Unlock()
	badSel := NewRedisTransport(srv.addr(), "s3cr3t", 9, "p", 10, time.Second)
	if _, err := badSel.LatestCursor(ctx); err == nil {
		t.Fatal("expected SELECT failure")
	}
	srv.mu.Lock()
	srv.failCommand = map[string]string{}
	srv.mu.Unlock()

	deadRT := NewRedisTransport("127.0.0.1:1", "", 0, "p", 10, time.Second)
	deadRT.timeout = 100 * time.Millisecond
	ctxShort, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	if _, err := deadRT.LatestCursor(ctxShort); err == nil {
		t.Fatal("expected connect error on closed port")
	}

	// RESP2 decoder edge cases (null array, invalid prefix, truncated bulk, bad length, short line)
	if v, err := readRESP(bufio.NewReader(strings.NewReader("*-1\r\n"))); err != nil || v != nil {
		t.Fatalf("expected nil for *-1, got %v %v", v, err)
	}
	for _, raw := range []string{"\n", "?unknown\r\n", "$abc\r\n", "$5\r\nhi", "*abc\r\n", "*1\r\n?bad\r\n"} {
		if _, err := readRESP(bufio.NewReader(strings.NewReader(raw))); err == nil {
			t.Fatalf("expected readRESP error for %q", raw)
		}
	}
}

func TestMercureTransportWithHTTPTestServer(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	var gotAuth string
	var gotForm url.Values
	forceStatus := http.StatusOK

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		gotAuth = r.Header.Get("Authorization")
		body, _ := io.ReadAll(r.Body)
		gotForm, _ = url.ParseQuery(string(body))
		w.WriteHeader(forceStatus)
		if forceStatus >= 400 {
			_, _ = w.Write([]byte("hub rejected"))
		}
	}))
	defer srv.Close()

	now := time.Unix(1700003000, 0)
	mt := NewMercureTransport(srv.URL+"/.well-known/mercure/", "pub-secret", "sub-secret", "https://app.test/live", true)
	mt.now = func() time.Time { return now }
	mt.HTTPClient = srv.Client()

	// Publish private event and verify HS256 publisher JWT + form fields
	id1, err := mt.Publish(ctx, "orders:42", "updated", map[string]any{"status": "shipped"})
	if err != nil || id1 != 1 {
		t.Fatalf("Mercure Publish failed: %d %v", id1, err)
	}
	mu.Lock()
	auth := gotAuth
	form := gotForm
	mu.Unlock()

	if !strings.HasPrefix(auth, "Bearer ") {
		t.Fatalf("expected Bearer auth header, got %q", auth)
	}
	// Verify JWT with pub-secret (note: VerifyJWT checks exp against time.Now, so test with real time too)
	mtReal := NewMercureTransport(srv.URL+"/.well-known/mercure", "pub-secret", "", "", false)
	if mtReal.subKey != "pub-secret" || mtReal.topicPrefix != "https://lyn.local/live/" {
		t.Fatalf("unexpected Mercure defaults: subKey=%q prefix=%q", mtReal.subKey, mtReal.topicPrefix)
	}
	if _, err := mtReal.Publish(ctx, "orders", "created", nil); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	realToken := strings.TrimPrefix(gotAuth, "Bearer ")
	pubForm := gotForm
	mu.Unlock()

	claims, err := VerifyJWT(realToken, "pub-secret")
	if err != nil {
		t.Fatalf("VerifyJWT publisher failed: %v", err)
	}
	mercClaims := claims["mercure"].(map[string]any)
	pubs := mercClaims["publish"].([]any)
	if len(pubs) != 1 || pubs[0] != "*" {
		t.Fatalf("expected publisher JWT publish=['*'], got %+v", mercClaims)
	}
	if pubForm.Get("private") != "" {
		t.Fatalf("expected no private field when private=false, got %q", pubForm.Get("private"))
	}
	if form.Get("private") != "on" || form.Get("topic") != "https://app.test/live/orders%3A42" || form.Get("id") != "1" {
		t.Fatalf("unexpected Mercure private form: %+v", form)
	}

	// HubConnectionFor returns signed subscriber JWT & hubUrl
	mtSub := NewMercureTransport(srv.URL+"/.well-known/mercure", "pub-secret", "sub-secret", "https://app.test/live/", true)
	hc := mtSub.HubConnectionFor([]string{"orders", "orders:42"}, 0)
	if hc == nil || hc.Hub != srv.URL+"/.well-known/mercure" || !strings.Contains(hc.HubURL, "authorization=") || !strings.Contains(hc.HubURL, "topic=") {
		t.Fatalf("unexpected Mercure HubConnectionFor: %+v", hc)
	}
	subClaims, err := VerifyJWT(hc.Token, "sub-secret")
	if err != nil {
		t.Fatalf("VerifyJWT subscriber failed: %v", err)
	}
	subs := subClaims["mercure"].(map[string]any)["subscribe"].([]any)
	if len(subs) != 2 || subs[0] != "https://app.test/live/orders" || subs[1] != "https://app.test/live/orders%3A42" {
		t.Fatalf("unexpected subscriber topics: %+v", subs)
	}

	// EventsSince, LatestCursor, Prune (with both old and fresh events), ring cap > 250
	if evs, cur, err := mt.EventsSince(ctx, nil, -1); err != nil || cur != 0 || len(evs) != 0 {
		t.Fatalf("empty Mercure EventsSince: %v %d %v", evs, cur, err)
	}
	now = now.Add(2 * time.Minute)
	if _, err := mt.Publish(ctx, "other", "ping", nil); err != nil {
		t.Fatal(err)
	}
	evs, cur, err := mt.EventsSince(ctx, []string{"orders:42"}, 0)
	if err != nil || cur != 1 || len(evs) != 1 {
		t.Fatalf("unexpected Mercure EventsSince: %+v cur=%d err=%v", evs, cur, err)
	}
	if c, err := mt.LatestCursor(ctx); err != nil || c != 2 {
		t.Fatalf("expected Mercure LatestCursor 2, got %d %v", c, err)
	}
	if removed, err := mt.Prune(ctx, time.Minute); err != nil || removed != 1 {
		t.Fatalf("expected 1 pruned Mercure event (keeping fresh event), got %d %v", removed, err)
	}
	if _, err := mt.Prune(ctx, -time.Second); err != nil {
		t.Fatal(err)
	}

	// Ring eviction (>250) + defaultSinceLimit cap (200)
	mt.HTTPClient = nil // exercises http.DefaultClient fallback
	for i := 0; i < 252; i++ {
		if _, err := mt.Publish(ctx, "bulk", "e", i); err != nil {
			t.Fatalf("bulk publish %d failed: %v", i, err)
		}
	}
	bulkEvs, _, err := mt.EventsSince(ctx, []string{"bulk"}, 0)
	if err != nil || len(bulkEvs) != defaultSinceLimit {
		t.Fatalf("expected %d bulk events, got %d err=%v", defaultSinceLimit, len(bulkEvs), err)
	}

	// Error cases
	mu.Lock()
	forceStatus = http.StatusUnauthorized
	mu.Unlock()
	if _, err := mt.Publish(ctx, "orders", "e", nil); err == nil || !strings.Contains(err.Error(), "HTTP 401") {
		t.Fatalf("expected HTTP 401 error, got %v", err)
	}
	if _, err := mt.Publish(ctx, "orders", "e", make(chan int)); err == nil {
		t.Fatal("expected marshal error")
	}

	badURL := NewMercureTransport("ftp://bad", "k", "", "", false)
	if _, err := badURL.Publish(ctx, "a", "e", nil); err == nil {
		t.Fatal("expected invalid hubURL error")
	}
	if badURL.HubConnectionFor([]string{"a"}, time.Minute) != nil {
		t.Fatal("expected nil HubConnectionFor on invalid hubURL")
	}
	noKey := NewMercureTransport(srv.URL, "", "", "", false)
	if _, err := noKey.Publish(ctx, "a", "e", nil); err == nil {
		t.Fatal("expected empty pubKey error")
	}
	badReqURL := NewMercureTransport("http://127.0.0.1\x7f", "k", "", "", false)
	if _, err := badReqURL.Publish(ctx, "a", "e", nil); err == nil {
		t.Fatal("expected NewRequest error")
	}
	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := mt.Publish(canceledCtx, "a", "e", nil); err == nil {
		t.Fatal("expected client.Do error on canceled ctx")
	}

	// JWT error paths
	if _, err := SignJWT(map[string]any{"a": 1}, ""); err == nil {
		t.Fatal("expected empty secret SignJWT error")
	}
	if _, err := SignJWT(map[string]any{"bad": make(chan int)}, "sec"); err == nil {
		t.Fatal("expected marshal SignJWT error")
	}
	if _, err := VerifyJWT("a.b.c", ""); err == nil {
		t.Fatal("expected empty secret VerifyJWT error")
	}
	if _, err := VerifyJWT("not-3-parts", "sec"); err == nil {
		t.Fatal("expected malformed VerifyJWT error")
	}
	if _, err := VerifyJWT(realToken+"x", "pub-secret"); err == nil {
		t.Fatal("expected invalid sig VerifyJWT error")
	}
	expiredJWT, _ := SignJWT(map[string]any{"exp": time.Now().Add(-time.Minute).Unix()}, "sec")
	if _, err := VerifyJWT(expiredJWT, "sec"); err == nil {
		t.Fatal("expected expired VerifyJWT error")
	}
	// Valid signature over bad base64 & bad JSON payload
	badPayloadJWT := "eyJhbGciOiJIUzI1NiJ9.!!!." + computeTestHMAC("eyJhbGciOiJIUzI1NiJ9.!!!", "sec")
	if _, err := VerifyJWT(badPayloadJWT, "sec"); err == nil {
		t.Fatal("expected bad base64 VerifyJWT error")
	}
	badJSONPart := base64.RawURLEncoding.EncodeToString([]byte("{bad"))
	badJSONJWT := "eyJhbGciOiJIUzI1NiJ9." + badJSONPart + "." + computeTestHMAC("eyJhbGciOiJIUzI1NiJ9."+badJSONPart, "sec")
	if _, err := VerifyJWT(badJSONJWT, "sec"); err == nil {
		t.Fatal("expected bad json VerifyJWT error")
	}
}

func TestPackageLevelWrappersAndStats(t *testing.T) {
	ctx := context.Background()
	conn, _ := newTestDB(t)
	Reset()
	t.Cleanup(func() {
		Reset()
		db.SetReadHook(nil)
		db.SetWriteHook(nil)
	})

	UseMemory()
	if Stats()["transport"] != "memory" {
		t.Fatalf("expected memory transport, got %v", Stats()["transport"])
	}
	UseTransport(nil) // resets to memory
	if Stats()["transport"] != "memory" {
		t.Fatalf("expected memory transport on nil, got %v", Stats()["transport"])
	}

	UseDatabase(conn)
	if Stats()["transport"] != "database" {
		t.Fatalf("expected database transport, got %v", Stats()["transport"])
	}

	rt := UseRedis("127.0.0.1:6379", "", 0, "p", 10, time.Minute)
	if rt == nil || Stats()["transport"] != "redis" {
		t.Fatalf("expected redis transport, got %v", Stats()["transport"])
	}
	mt := UseMercure("https://hub.test/.well-known/mercure", "pub", "sub", "https://t/", true)
	if mt == nil || Stats()["transport"] != "mercure" {
		t.Fatalf("expected mercure transport, got %v", Stats()["transport"])
	}

	UseMemory()
	SetRetention(2 * time.Hour)
	Channel("items", func(*http.Request, map[string]string) bool { return true })
	Watch("items")

	if err := UseHub("https://hub.example.com", "pkg-secret"); err != nil {
		t.Fatal(err)
	}
	tok, err := SignToken([]string{"items"}, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if chs, err := VerifyToken(tok); err != nil || len(chs) != 1 {
		t.Fatalf("VerifyToken failed: %v %v", chs, err)
	}
	_ = UseHub("", "")

	if id, err := Publish(ctx, "items", map[string]any{"x": 1}); err != nil || id < 1_700_000_000_000 {
		t.Fatalf("Publish failed: %d %v", id, err)
	}
	if _, err := Prune(ctx, 0); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/_lyn/live?channels=items", nil)
	if !Authorize(req, "items") {
		t.Fatal("expected Authorize true")
	}
	rec := httptest.NewRecorder()
	ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 from ServeHTTP wrapper, got %d", rec.Code)
	}

	chs, cur := TrackReads(ctx, func() {
		_, _ = conn.Table("items").Get(ctx)
	})
	if len(chs) != 1 || chs[0] != "items" || cur != Default.LatestCursor(ctx) {
		t.Fatalf("unexpected TrackReads wrapper result: chs=%v cur=%d", chs, cur)
	}
}

func TestLynLiveTrackerAutoWired(t *testing.T) {
	Default.Reset()
	defer Default.Reset()
	Channel("orders", func(r *http.Request, params map[string]string) bool { return true })
	res := lyn.TrackLiveReads(context.Background(), func(ctx context.Context) {
		Default.handleRead(ctx, db.ReadEvent{Table: "orders"})
	})
	if len(res.Channels) != 1 || res.Channels[0] != "orders" {
		t.Fatalf("expected auto-wired lyn.TrackLiveReads to return [orders], got %+v", res)
	}
}
