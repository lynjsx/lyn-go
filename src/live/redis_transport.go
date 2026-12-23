package live

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lynjsx/lyn-go/src/jsonx"
)

// RedisTransport is a zero-dependency pure-Go RESP2 Redis transport for live.Manager.
//
// Wire layout (all written atomically by one EVAL Lua script per publish):
//   - Monotonic cursor: INCR <prefix>:seq, or the clock's milliseconds when those are more (a Redis that lost its data)
//   - Rolling per-channel sorted-set buffer: ZADD + ZREMRANGEBYRANK + EXPIRE on <prefix>:ch:<channel>
//   - Instant Pub/Sub broadcast: PUBLISH <prefix>:pubsub:<channel> <json>
type RedisTransport struct {
	mu        sync.Mutex
	addr      string
	password  string
	dbNum     int
	prefix    string
	maxEvents int
	ttl       time.Duration
	timeout   time.Duration

	conn net.Conn
	br   *bufio.Reader

	hubURL    string
	hubSecret string
	now       func() time.Time
}

// NewRedisTransport constructs a pure-Go RESP2 Redis transport.
func NewRedisTransport(addr, password string, dbNum int, prefix string, maxEvents int, ttl time.Duration) *RedisTransport {
	if strings.TrimSpace(addr) == "" {
		addr = "127.0.0.1:6379"
	}
	if strings.TrimSpace(prefix) == "" {
		prefix = "lyn:live"
	}
	if maxEvents < 1 {
		maxEvents = 500
	}
	if ttl < 0 {
		ttl = 0
	}
	return &RedisTransport{
		addr:      strings.TrimSpace(addr),
		password:  password,
		dbNum:     dbNum,
		prefix:    strings.TrimSpace(prefix),
		maxEvents: maxEvents,
		ttl:       ttl,
		timeout:   2 * time.Second,
		now:       time.Now,
	}
}

// WithHub attaches an optional external SSE/WebSocket push hub that subscribes to Redis Pub/Sub.
func (r *RedisTransport) WithHub(hubURL, secret string) *RedisTransport {
	r.mu.Lock()
	defer r.mu.Unlock()
	clean := strings.TrimRight(strings.TrimSpace(hubURL), "/")
	if isHTTPURL(clean) {
		r.hubURL = clean
		r.hubSecret = secret
	} else {
		r.hubURL = ""
		r.hubSecret = ""
	}
	return r
}

// redisPublishScript allocates the id and appends the event in ONE atomic server-side step.
// Doing INCR and ZADD as separate round-trips let a concurrent publisher with a higher id
// become visible first, so a poller advancing its cursor past it silently lost the lower id.
//
// KEYS[1]=seq key, KEYS[2]=channel zset, KEYS[3]=pubsub channel
// ARGV[1]=event JSON without id (must start with '{'), ARGV[2]=maxEvents, ARGV[3]=ttl seconds (0=none), ARGV[4]=clock in ms
const redisPublishScript = `local id = redis.call('INCR', KEYS[1])
if id < tonumber(ARGV[4]) then
  id = tonumber(ARGV[4])
  redis.call('SET', KEYS[1], ARGV[4])
end
local member = '{"id":' .. string.format('%.0f', id) .. ',' .. string.sub(ARGV[1], 2)
redis.call('ZADD', KEYS[2], id, member)
redis.call('ZREMRANGEBYRANK', KEYS[2], 0, -(tonumber(ARGV[2]) + 1))
if tonumber(ARGV[3]) > 0 then redis.call('EXPIRE', KEYS[2], ARGV[3]) end
redis.call('PUBLISH', KEYS[3], member)
return id`

func (r *RedisTransport) Publish(ctx context.Context, channel, event string, payload any) (int64, error) {
	raw, err := jsonx.Marshal(struct {
		Channel   string `json:"channel"`
		Event     string `json:"event"`
		Payload   any    `json:"payload,omitempty"`
		CreatedAt int64  `json:"createdAt"`
	}{channel, event, payload, r.now().Unix()})
	if err != nil {
		return 0, err
	}
	var ttlSecs int64
	if r.ttl > 0 {
		ttlSecs = int64(r.ttl.Seconds())
		if ttlSecs < 1 {
			ttlSecs = 1
		}
	}
	idVal, err := r.cmd(ctx, "EVAL", redisPublishScript, "3",
		r.prefix+":seq", r.prefix+":ch:"+channel, r.prefix+":pubsub:"+channel,
		string(raw), strconv.Itoa(r.maxEvents), strconv.FormatInt(ttlSecs, 10),
		strconv.FormatInt(r.now().UnixMilli(), 10))
	if err != nil {
		return 0, err
	}
	return toInt64(idVal), nil
}

func (r *RedisTransport) EventsSince(ctx context.Context, channels []string, since int64) ([]Event, int64, error) {
	if since < 0 {
		since = 0
	}
	if len(channels) == 0 {
		return nil, since, nil
	}

	minScore := "(" + strconv.FormatInt(since, 10)
	limitStr := strconv.Itoa(defaultSinceLimit)

	// The newest number first, and nothing above it: an event published while the channels are read one after the other
	// would else move the page past an earlier one, on a channel that was read before that one came.
	newest, err := r.LatestCursor(ctx)
	if err != nil {
		return nil, since, err
	}
	newest = max(newest, since)

	var events []Event
	cut := false
	for _, ch := range channels {
		res, err := r.cmd(ctx, "ZRANGEBYSCORE", r.prefix+":ch:"+ch, minScore, strconv.FormatInt(newest, 10), "LIMIT", "0", limitStr)
		if err != nil {
			return nil, since, err
		}
		arr, ok := res.([]any)
		if !ok {
			continue
		}
		cut = cut || len(arr) >= defaultSinceLimit
		for _, item := range arr {
			s, ok := item.(string)
			if !ok {
				continue
			}
			var ev Event
			if err := json.Unmarshal([]byte(s), &ev); err == nil && ev.ID > 0 && ev.Channel != "" {
				events = append(events, ev)
			}
		}
	}

	sort.Slice(events, func(i, j int) bool { return events[i].ID < events[j].ID })
	if len(events) > defaultSinceLimit {
		events, cut = events[:defaultSinceLimit], true
	}
	if cut && len(events) > 0 {
		return events, events[len(events)-1].ID, nil
	}
	return events, newest, nil
}

func (r *RedisTransport) Prune(_ context.Context, _ time.Duration) (int64, error) {
	// Redis sorted sets self-expire via EXPIRE and ZREMRANGEBYRANK cap.
	return 0, nil
}

func (r *RedisTransport) HubConnectionFor(channels []string, ttl time.Duration) *HubConnection {
	r.mu.Lock()
	hubURL := r.hubURL
	secret := r.hubSecret
	nowFn := r.now
	r.mu.Unlock()

	if hubURL == "" || secret == "" {
		return nil
	}
	tok, err := signHubToken(channels, ttl, secret, nowFn())
	if err != nil {
		return nil
	}
	return &HubConnection{
		Hub:   hubURL,
		Token: tok,
	}
}

// LatestCursor reads the current monotonic sequence counter from Redis.
func (r *RedisTransport) LatestCursor(ctx context.Context) (int64, error) {
	val, err := r.cmd(ctx, "GET", r.prefix+":seq")
	if err != nil {
		return 0, err
	}
	return toInt64(val), nil
}

// Close closes the underlying TCP connection if open.
func (r *RedisTransport) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.closeLocked()
}

func (r *RedisTransport) closeLocked() error {
	if r.conn != nil {
		err := r.conn.Close()
		r.conn = nil
		r.br = nil
		return err
	}
	return nil
}

func (r *RedisTransport) cmd(ctx context.Context, args ...string) (any, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if err := r.connectLocked(ctx); err != nil {
		return nil, err
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = r.conn.SetDeadline(dl)
	} else {
		_ = r.conn.SetDeadline(time.Now().Add(r.timeout))
	}

	if _, err := r.conn.Write(EncodeRESP(args...)); err != nil {
		_ = r.closeLocked()
		return nil, err
	}
	val, err := readRESP(r.br)
	if err != nil {
		var redisErr *redisReplyError
		if !errors.As(err, &redisErr) {
			_ = r.closeLocked()
		}
		return nil, err
	}
	return val, nil
}

func (r *RedisTransport) connectLocked(ctx context.Context) error {
	if r.conn != nil {
		return nil
	}
	dialer := net.Dialer{Timeout: r.timeout}
	c, err := dialer.DialContext(ctx, "tcp", r.addr)
	if err != nil {
		return fmt.Errorf("redis connect %s: %w", r.addr, err)
	}
	r.conn = c
	r.br = bufio.NewReader(c)

	if r.password != "" {
		if err := r.execInitLocked("AUTH", r.password); err != nil {
			_ = r.closeLocked()
			return err
		}
	}
	if r.dbNum > 0 {
		if err := r.execInitLocked("SELECT", strconv.Itoa(r.dbNum)); err != nil {
			_ = r.closeLocked()
			return err
		}
	}
	return nil
}

func (r *RedisTransport) execInitLocked(args ...string) error {
	_ = r.conn.SetDeadline(time.Now().Add(r.timeout))
	if _, err := r.conn.Write(EncodeRESP(args...)); err != nil {
		return err
	}
	_, err := readRESP(r.br)
	return err
}

// EncodeRESP encodes a Redis command as a RESP2 array of bulk strings.
func EncodeRESP(args ...string) []byte {
	var buf bytes.Buffer
	buf.WriteString("*" + strconv.Itoa(len(args)) + "\r\n")
	for _, arg := range args {
		buf.WriteString("$" + strconv.Itoa(len(arg)) + "\r\n")
		buf.WriteString(arg)
		buf.WriteString("\r\n")
	}
	return buf.Bytes()
}

type redisReplyError struct {
	msg string
}

func (e *redisReplyError) Error() string { return "redis error: " + e.msg }

// A reply can't be larger than Redis itself allows (512 MiB per string, as the default
// proto-max-bulk-len), and none of the commands used here nests deeper than a few arrays.
const (
	maxRESPBulk  = 512 << 20
	maxRESPDepth = 16
)

func readRESP(br *bufio.Reader) (any, error) { return readRESPDepth(br, 0) }

func readRESPDepth(br *bufio.Reader, depth int) (any, error) {
	if depth > maxRESPDepth {
		return nil, errors.New("redis: reply is nested too deeply")
	}
	line, err := br.ReadString('\n')
	if err != nil {
		return nil, err
	}
	if len(line) < 2 {
		return nil, errors.New("redis: malformed RESP line")
	}
	prefix := line[0]
	body := strings.TrimRight(line[1:], "\r\n")

	switch prefix {
	case '+':
		return body, nil
	case '-':
		return nil, &redisReplyError{msg: body}
	case ':':
		return strconv.ParseInt(body, 10, 64)
	case '$':
		n, err := strconv.Atoi(body)
		if err != nil {
			return nil, err
		}
		if n < 0 {
			return nil, nil
		}
		if n > maxRESPBulk {
			return nil, fmt.Errorf("redis: reply of %d bytes is too large", n)
		}
		// Read through a growing buffer: memory follows the data, not the announced size.
		var buf bytes.Buffer
		if _, err := io.CopyN(&buf, br, int64(n)+2); err != nil {
			return nil, err
		}
		return string(buf.Bytes()[:n]), nil
	case '*':
		n, err := strconv.Atoi(body)
		if err != nil {
			return nil, err
		}
		if n < 0 {
			return nil, nil
		}
		arr := make([]any, 0, min(n, 1024))
		for i := 0; i < n; i++ {
			item, err := readRESPDepth(br, depth+1)
			if err != nil {
				return nil, err
			}
			arr = append(arr, item)
		}
		return arr, nil
	default:
		return nil, fmt.Errorf("redis: invalid RESP prefix %q", prefix)
	}
}
