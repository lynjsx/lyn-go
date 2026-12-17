package cache

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"time"
)

// RedisStore is a zero-dependency pure-Go RESP2 Redis cache client implementing Store.
type RedisStore struct {
	Addr     string // e.g. "127.0.0.1:6379"
	Password string
	DB       int
	Prefix   string
	Timeout  time.Duration
}

// NewRedisStore creates a RedisStore targeting addr (default "127.0.0.1:6379").
func NewRedisStore(addr, password string, dbNum int, prefix string) *RedisStore {
	if addr == "" {
		addr = "127.0.0.1:6379"
	}
	return &RedisStore{
		Addr:     addr,
		Password: password,
		DB:       dbNum,
		Prefix:   prefix,
		Timeout:  3 * time.Second,
	}
}

func (r *RedisStore) k(key string) string { return r.Prefix + key }

func (r *RedisStore) Get(ctx context.Context, key string) ([]byte, error) {
	val, isNil, err := r.do(ctx, "GET", r.k(key))
	if err != nil {
		return nil, err
	}
	if isNil {
		return nil, ErrMiss
	}
	return val, nil
}

func (r *RedisStore) Put(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	if ttl > 0 {
		secs := int64(ttl.Seconds())
		if secs < 1 {
			secs = 1
		}
		_, _, err := r.do(ctx, "SET", r.k(key), string(value), "EX", strconv.FormatInt(secs, 10))
		return err
	}
	_, _, err := r.do(ctx, "SET", r.k(key), string(value))
	return err
}

func (r *RedisStore) Delete(ctx context.Context, key string) error {
	_, _, err := r.do(ctx, "DEL", r.k(key))
	return err
}

func (r *RedisStore) Increment(ctx context.Context, key string, delta int64) (int64, error) {
	val, _, err := r.do(ctx, "INCRBY", r.k(key), strconv.FormatInt(delta, 10))
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(string(val), 10, 64)
}

// flushScanCount is the SCAN COUNT hint (and maximum DEL batch size) used by Flush.
const flushScanCount = 500

// Flush removes every key owned by this store. With a non-empty Prefix it only deletes
// keys matching Prefix* (iterating with SCAN and deleting in batches with DEL), leaving
// other applications' keys in the same Redis database untouched. Only when Prefix is
// empty does it issue FLUSHDB, which wipes the whole selected database.
func (r *RedisStore) Flush(ctx context.Context) error {
	if r.Prefix == "" {
		_, _, err := r.do(ctx, "FLUSHDB")
		return err
	}
	return r.withConn(ctx, func(conn net.Conn, rd *bufio.Reader) error {
		return r.flushPrefix(ctx, conn, rd)
	})
}

// flushPrefix runs the SCAN MATCH Prefix* / DEL loop on an open connection.
func (r *RedisStore) flushPrefix(ctx context.Context, conn net.Conn, rd *bufio.Reader) error {
	pattern := escapeGlob(r.Prefix) + "*"
	cursor := "0"
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		_ = conn.SetDeadline(time.Now().Add(r.timeout())) // per-batch deadline for large keyspaces
		if err := writeRESP(conn, "SCAN", cursor, "MATCH", pattern, "COUNT", strconv.Itoa(flushScanCount)); err != nil {
			return err
		}
		next, keys, err := readScanReply(rd)
		if err != nil {
			return err
		}
		for len(keys) > 0 {
			n := len(keys)
			if n > flushScanCount {
				n = flushScanCount
			}
			if _, _, err := execRESP(conn, rd, append([]string{"DEL"}, keys[:n]...)...); err != nil {
				return err
			}
			keys = keys[n:]
		}
		if next == "0" {
			return nil
		}
		cursor = next
	}
}

// escapeGlob backslash-escapes Redis glob metacharacters so a prefix matches literally.
func escapeGlob(s string) string {
	var b strings.Builder
	for _, c := range s {
		switch c {
		case '*', '?', '[', ']', '\\':
			b.WriteByte('\\')
		}
		b.WriteRune(c)
	}
	return b.String()
}

// readScanReply parses a SCAN reply: a 2-element array of [cursor, [keys...]].
func readScanReply(rd *bufio.Reader) (string, []string, error) {
	v, err := readRESPValue(rd)
	if err != nil {
		return "", nil, err
	}
	arr, ok := v.([]any)
	if !ok || len(arr) != 2 {
		return "", nil, fmt.Errorf("redis: unexpected SCAN reply %v", v)
	}
	cur, ok1 := arr[0].([]byte)
	items, ok2 := arr[1].([]any)
	if !ok1 || !ok2 {
		return "", nil, fmt.Errorf("redis: unexpected SCAN reply %v", v)
	}
	keys := make([]string, 0, len(items))
	for _, it := range items {
		if b, ok := it.([]byte); ok {
			keys = append(keys, string(b))
		}
	}
	return string(cur), keys, nil
}

// readRESPValue reads one RESP2 value: []byte for simple/bulk strings and integers,
// nil for null bulk strings, []any for arrays.
func readRESPValue(rd *bufio.Reader) (any, error) { return readRESPValueDepth(rd, 0) }

// A reply can't be larger than Redis itself allows (512 MiB per string, as the default
// proto-max-bulk-len), and none of the commands used here nests deeper than a few arrays.
const (
	maxRESPBulk  = 512 << 20
	maxRESPDepth = 16
)

// readBulk reads an n-byte bulk string and its line end. It reads through a growing buffer, so that
// memory follows the data received, not the announced size.
func readBulk(rd *bufio.Reader, n int) ([]byte, error) {
	if n > maxRESPBulk {
		return nil, fmt.Errorf("redis: reply of %d bytes is too large", n)
	}
	var buf bytes.Buffer
	if _, err := io.CopyN(&buf, rd, int64(n)+2); err != nil {
		return nil, err
	}
	return buf.Bytes()[:n], nil
}

func readRESPValueDepth(rd *bufio.Reader, depth int) (any, error) {
	if depth > maxRESPDepth {
		return nil, errors.New("redis: reply is nested too deeply")
	}
	line, err := rd.ReadString('\n')
	if err != nil {
		return nil, err
	}
	line = strings.TrimRight(line, "\r\n")
	if len(line) == 0 {
		return nil, errors.New("empty redis reply")
	}
	switch line[0] {
	case '+', ':':
		return []byte(line[1:]), nil
	case '-':
		return nil, errors.New("redis: " + line[1:])
	case '$':
		n, err := strconv.Atoi(line[1:])
		if err != nil {
			return nil, err
		}
		if n < 0 {
			return nil, nil
		}
		return readBulk(rd, n)
	case '*':
		n, err := strconv.Atoi(line[1:])
		if err != nil {
			return nil, err
		}
		if n < 0 {
			return nil, nil
		}
		out := make([]any, 0, min(n, 1024))
		for i := 0; i < n; i++ {
			v, err := readRESPValueDepth(rd, depth+1)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	default:
		return nil, fmt.Errorf("redis: unknown reply %q", line)
	}
}

func (r *RedisStore) do(ctx context.Context, args ...string) (val []byte, isNil bool, err error) {
	err = r.withConn(ctx, func(conn net.Conn, rd *bufio.Reader) error {
		var e error
		val, isNil, e = execRESP(conn, rd, args...)
		return e
	})
	return val, isNil, err
}

func (r *RedisStore) timeout() time.Duration {
	if r.Timeout <= 0 {
		return 3 * time.Second
	}
	return r.Timeout
}

// withConn dials, authenticates and selects the database, then runs fn on the connection.
func (r *RedisStore) withConn(ctx context.Context, fn func(conn net.Conn, rd *bufio.Reader) error) error {
	timeout := r.timeout()
	dialer := net.Dialer{Timeout: timeout}
	conn, err := dialer.DialContext(ctx, "tcp", r.Addr)
	if err != nil {
		return err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(timeout))

	rd := bufio.NewReader(conn)
	if r.Password != "" {
		if _, _, err := execRESP(conn, rd, "AUTH", r.Password); err != nil {
			return err
		}
	}
	if r.DB > 0 {
		if _, _, err := execRESP(conn, rd, "SELECT", strconv.Itoa(r.DB)); err != nil {
			return err
		}
	}
	return fn(conn, rd)
}

func execRESP(w io.Writer, rd *bufio.Reader, args ...string) ([]byte, bool, error) {
	if err := writeRESP(w, args...); err != nil {
		return nil, false, err
	}
	return readRESPReply(rd)
}

func writeRESP(w io.Writer, args ...string) error {
	var b strings.Builder
	b.WriteString(fmt.Sprintf("*%d\r\n", len(args)))
	for _, a := range args {
		b.WriteString(fmt.Sprintf("$%d\r\n%s\r\n", len(a), a))
	}
	_, err := io.WriteString(w, b.String())
	return err
}

func readRESPReply(rd *bufio.Reader) ([]byte, bool, error) {
	line, err := rd.ReadString('\n')
	if err != nil {
		return nil, false, err
	}
	line = strings.TrimRight(line, "\r\n")
	if len(line) == 0 {
		return nil, false, errors.New("empty redis reply")
	}
	switch line[0] {
	case '+', ':':
		return []byte(line[1:]), false, nil
	case '-':
		return nil, false, errors.New("redis: " + line[1:])
	case '$':
		n, err := strconv.Atoi(line[1:])
		if err != nil {
			return nil, false, err
		}
		if n < 0 {
			return nil, true, nil
		}
		buf, err := readBulk(rd, n)
		return buf, false, err
	default:
		return []byte(line), false, nil
	}
}
