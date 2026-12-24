package live

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lynjsx/lyn-go/internal/commitbatch"
	"github.com/lynjsx/lyn-go/internal/mask"
	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/broadcast"
	"github.com/lynjsx/lyn-go/src/db"
	"github.com/lynjsx/lyn-go/src/jsonx"
)

// ChannelGuard authorizes whether an HTTP request may subscribe to a matched channel.
type ChannelGuard func(r *http.Request, params map[string]string) bool

// TableMapper maps a database WriteEvent on a watched table to zero or more live channel names.
type TableMapper func(ev db.WriteEvent) []string

type channelRule struct {
	pattern    string
	regex      *regexp.Regexp
	paramNames []string
	guard      ChannelGuard
}

type sseSubscriber struct {
	channels map[string]bool
	ch       chan Event
	// overflow is signalled (non-blocking, cap 1) when an event could not be queued because
	// ch was full; the SSE loop then refetches from the transport instead of skipping ids.
	overflow chan struct{}
}

type readTracker struct {
	ctx   context.Context
	req   *http.Request
	reads []db.ReadEvent
}

// trackerCtxKey scopes a readTracker stored via context.WithValue to one Manager.
type trackerCtxKey struct{ m *Manager }

// Manager coordinates deny-by-default channel authorization, opt-in DB table watching,
// pluggable transports, in-process SSE fan-out, and optional external push hubs.
type Manager struct {
	mu            sync.RWMutex
	transport     Transport
	channels      []channelRule
	watched       map[string]TableMapper
	hubURL        string
	hubSecret     string
	hubClient     *http.Client
	retention     time.Duration
	lastAutoPrune time.Time

	subMu        sync.RWMutex
	subs         map[uint64]*sseSubscriber
	subSeq       uint64
	sseKeepalive time.Duration

	trackMu  sync.Mutex
	trackers []*readTracker

	allowedOrigins []string
	maxConns       int
	maxConnsPerIP  int
	connLimiter    broadcast.ConnLimiter
	reauthEvery    time.Duration

	publishedCount atomic.Int64
	lastCursor     atomic.Int64
	complained     atomic.Int64 // when the log last heard of an error, in seconds
	now            func() time.Time
}

// Default is the package-level live Manager used by top-level helper functions.
var Default = NewManager()

func init() {
	lyn.LiveCursor = func(ctx context.Context) int64 { return Default.LatestCursor(ctx) }
	lyn.LiveTracker = func(ctx context.Context, fn func(ctx context.Context)) lyn.LiveTrackResult {
		if fn == nil {
			fn = func(context.Context) {}
		}
		chs, cur := Default.TrackReadsContext(ctx, fn)
		return lyn.LiveTrackResult{Channels: chs, Cursor: cur}
	}
}

var (
	paramPlaceholderRe = regexp.MustCompile(`\{([A-Za-z_][A-Za-z0-9_]*)\}`)
	plainTableRe       = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	rowTableRe         = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*):\{[A-Za-z_][A-Za-z0-9_]*\}$`)
)

// NewManager creates an isolated Manager backed by MemoryTransport.
func NewManager() *Manager {
	return &Manager{
		transport:    NewMemoryTransport(),
		watched:      make(map[string]TableMapper),
		hubClient:    &http.Client{Timeout: 500 * time.Millisecond},
		retention:    time.Hour,
		subs:         make(map[uint64]*sseSubscriber),
		sseKeepalive: 25 * time.Second,
		now:          time.Now,
	}
}

// Reset restores the Manager to a clean default state (primarily for tests).
func (m *Manager) Reset() {
	m.mu.Lock()
	m.transport = NewMemoryTransport()
	m.channels = nil
	m.watched = make(map[string]TableMapper)
	m.hubURL = ""
	m.hubSecret = ""
	m.retention = time.Hour
	m.lastAutoPrune = time.Time{}
	m.allowedOrigins = nil
	m.maxConns = 0
	m.maxConnsPerIP = 0
	m.mu.Unlock()

	m.subMu.Lock()
	m.subs = make(map[uint64]*sseSubscriber)
	m.subSeq = 0
	m.subMu.Unlock()

	m.trackMu.Lock()
	m.trackers = nil
	m.trackMu.Unlock()

	m.publishedCount.Store(0)
	m.lastCursor.Store(0)
}

// Channel registers an authorization guard for an exact channel or `{param}` pattern
// (e.g. "orders", "orders:{id}", "job:{id}"). Unregistered channels are denied by default.
// When autoWatch is omitted or true, table-shaped patterns automatically call Watch(table).
func (m *Manager) Channel(pattern string, guard ChannelGuard, autoWatch ...bool) {
	clean := strings.TrimSpace(pattern)
	if clean == "" {
		return
	}
	re, names := compileChannelPattern(clean)
	rule := channelRule{
		pattern:    clean,
		regex:      re,
		paramNames: names,
		guard:      guard,
	}

	watch := true
	if len(autoWatch) > 0 {
		watch = autoWatch[0]
	}

	var autoTable string
	m.mu.Lock()
	updated := false
	for i := range m.channels {
		if m.channels[i].pattern == clean {
			m.channels[i] = rule
			updated = true
			break
		}
	}
	if !updated {
		m.channels = append(m.channels, rule)
	}
	if watch {
		if plainTableRe.MatchString(clean) {
			if _, exists := m.watched[clean]; !exists {
				autoTable = clean
			}
		} else if sub := rowTableRe.FindStringSubmatch(clean); len(sub) == 2 && sub[1] != "job" {
			if _, exists := m.watched[sub[1]]; !exists {
				autoTable = sub[1]
			}
		}
	}
	m.mu.Unlock()

	if autoTable != "" {
		m.Watch(autoTable)
	}
}

// Watch opts a database table into automatic live notifications via db.SetWriteHook.
func (m *Manager) Watch(table string, mapper ...TableMapper) {
	clean := strings.TrimSpace(table)
	if clean == "" {
		return
	}
	var mp TableMapper
	if len(mapper) > 0 {
		mp = mapper[0]
	}
	m.mu.Lock()
	m.watched[clean] = mp
	m.mu.Unlock()

	db.SetWriteHook(m.handleWrite)
}

func (m *Manager) handleWrite(ctx context.Context, ev db.WriteEvent) {
	if ev.Table == "" || ev.Table == EventsTable {
		return
	}
	m.mu.RLock()
	mapper, ok := m.watched[ev.Table]
	m.mu.RUnlock()
	if !ok {
		return
	}

	var targets []string
	if mapper != nil {
		targets = mapper(ev)
	} else {
		targets = []string{ev.Table}
		if isScalarID(ev.ID) {
			rowCh := fmt.Sprintf("%s:%v", ev.Table, ev.ID)
			if m.hasChannelMatching(rowCh) {
				targets = append(targets, rowCh)
			}
		}
	}
	if len(targets) == 0 {
		return
	}

	payload := map[string]any{
		"table":  ev.Table,
		"action": ev.Action,
	}
	if ev.ID != nil {
		payload["id"] = ev.ID
	}

	publish := func(ctx context.Context) {
		ctx, done := stored(ctx)
		defer done()
		for _, ch := range targets {
			if ch = strings.TrimSpace(ch); ch == "" {
				continue
			}
			each, once := commitbatch.Take(ctx, ch)
			var told any = payload
			if once { // (null: anything on the channel may have changed)
				told = nil
			} else if !each {
				continue
			}
			if _, err := m.Publish(ctx, ch, told, ev.Action); err != nil {
				m.complain("telling pages about a change failed", err)
			}
		}
	}
	// The write is committed. When the events are kept in another database, in which a transaction is open, they
	// aren't part of that one: they go in after it, even if it is rolled back.
	if c := m.database(); c != nil {
		c.AfterTransaction(ctx, publish)
		return
	}
	publish(ctx)
}

// tellTime is how long telling the other pages of a stored change may take.
const tellTime = 10 * time.Second

// stored returns a context for telling of a change that is stored: also when the visitor who made it is gone by now, for
// a limited time.
func stored(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), tellTime)
}

// database returns the connection that the events are kept in, or nil when they aren't kept in one.
func (m *Manager) database() *db.Connection {
	m.mu.RLock()
	d, ok := m.transport.(*DatabaseTransport)
	m.mu.RUnlock()
	if !ok {
		return nil
	}
	c, _ := d.resolveConn()
	return c
}

// complain writes an error to the log, at most once a minute: a store that is down would fill it with each page.
func (m *Manager) complain(what string, err error) {
	now := m.now().Unix()
	last := m.complained.Load()
	if now-last < 60 || !m.complained.CompareAndSwap(last, now) {
		return
	}
	log.Printf("lyn/live: %s: %s", what, mask.Message(err.Error()))
}

// Publish emits an event onto channel through the active transport, notifies in-process SSE
// subscribers, and pushes to an optional external hub. It returns the event's number.
//
// Events that are kept in a database (UseDatabase) belong to the transaction of that database which ctx carries: they are
// stored after its COMMIT and dropped by its ROLLBACK. Publish returns 0 then, and an error comes to the log.
func (m *Manager) Publish(ctx context.Context, channel string, payload any, event ...string) (int64, error) {
	clean, err := validateChannelName(channel)
	if err != nil {
		return 0, err
	}
	evName := "change"
	if len(event) > 0 && strings.TrimSpace(event[0]) != "" {
		evName = strings.TrimSpace(event[0])
	}

	if c := m.database(); c != nil && c.InTransaction(ctx) {
		c.AfterCommit(ctx, func(ctx context.Context) {
			ctx, done := stored(ctx)
			defer done()
			if _, err := m.Publish(ctx, clean, payload, evName); err != nil {
				m.complain("publishing after the transaction failed", err)
			}
		})
		return 0, nil
	}

	m.mu.RLock()
	tr := m.transport
	hubURL := m.hubURL
	hubSecret := m.hubSecret
	hubClient := m.hubClient
	retention := m.retention
	m.mu.RUnlock()

	id, err := tr.Publish(ctx, clean, evName, payload)
	if err != nil {
		return 0, err
	}

	m.publishedCount.Add(1)
	m.recordCursor(id)

	ev := Event{
		ID:        id,
		Channel:   clean,
		Event:     evName,
		Payload:   payload,
		CreatedAt: m.now().Unix(),
	}
	m.notifySubscribers(ev)

	if retention > 0 {
		now := m.now()
		shouldPrune := false
		m.mu.Lock()
		if m.lastAutoPrune.IsZero() || now.Sub(m.lastAutoPrune) >= time.Minute {
			m.lastAutoPrune = now
			shouldPrune = true
		}
		m.mu.Unlock()
		if shouldPrune {
			if _, err := tr.Prune(ctx, retention); err != nil { // (the event is stored: this never fails the caller)
				m.complain("removing old events failed", err)
			}
		}
	}

	if hubURL != "" {
		m.notifyHub(ctx, hubClient, hubURL, hubSecret, ev)
	}

	return id, nil
}

func (m *Manager) recordCursor(id int64) {
	for {
		cur := m.lastCursor.Load()
		if id <= cur {
			return
		}
		if m.lastCursor.CompareAndSwap(cur, id) {
			return
		}
	}
}

func (m *Manager) notifyHub(ctx context.Context, client *http.Client, hubURL, secret string, ev Event) {
	body, err := jsonx.Marshal(ev)
	if err != nil {
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, hubURL+"/publish", bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	if secret != "" {
		req.Header.Set("X-Lyn-Live-Secret", secret)
	}
	resp, err := client.Do(req)
	if err == nil {
		_ = resp.Body.Close()
	}
}

// UseTransport replaces the active transport (nil resets to MemoryTransport). The cached cursor belongs
// to the old transport's event store, so it is dropped: a client must not be told to resume after an
// event ID the new store may not reach for a while.
func (m *Manager) UseTransport(t Transport) {
	if t == nil {
		t = NewMemoryTransport()
	}
	m.mu.Lock()
	if m.transport != t {
		m.transport = t
		m.lastCursor.Store(0)
	}
	m.mu.Unlock()
}

// UseMemory switches the manager to a fresh MemoryTransport.
func (m *Manager) UseMemory() {
	m.UseTransport(NewMemoryTransport())
}

// UseDatabase switches the manager to DatabaseTransport backed by conn.
func (m *Manager) UseDatabase(conn *db.Connection) {
	m.UseTransport(NewDatabaseTransport(conn))
}

// UseHub configures (or clears when hubURL is empty) an external push hub and HMAC signing secret.
func (m *Manager) UseHub(hubURL, secret string) error {
	clean := strings.TrimRight(strings.TrimSpace(hubURL), "/")
	if clean == "" {
		m.mu.Lock()
		m.hubURL = ""
		m.hubSecret = ""
		m.mu.Unlock()
		return nil
	}
	if !isHTTPURL(clean) {
		return errors.New("live: hub URL must use http:// or https:// scheme")
	}
	m.mu.Lock()
	m.hubURL = clean
	m.hubSecret = secret
	m.mu.Unlock()
	return nil
}

// UseRedis configures and installs a pure-Go RESP2 RedisTransport.
func (m *Manager) UseRedis(addr, password string, dbNum int, prefix string, maxEvents int, ttl time.Duration) *RedisTransport {
	t := NewRedisTransport(addr, password, dbNum, prefix, maxEvents, ttl)
	m.UseTransport(t)
	return t
}

// UseMercure configures and installs a pure-Go MercureTransport.
func (m *Manager) UseMercure(hubURL, pubKey, subKey, topicPrefix string, private bool) *MercureTransport {
	t := NewMercureTransport(hubURL, pubKey, subKey, topicPrefix, private)
	m.UseTransport(t)
	return t
}

// SetRetention configures event retention duration (0 disables automatic pruning).
func (m *Manager) SetRetention(d time.Duration) {
	if d < 0 {
		d = 0
	}
	m.mu.Lock()
	m.retention = d
	m.mu.Unlock()
}

// Prune deletes events older than retention through the active transport.
func (m *Manager) Prune(ctx context.Context, retention time.Duration) (int64, error) {
	m.mu.RLock()
	tr := m.transport
	defRet := m.retention
	m.mu.RUnlock()
	if retention == 0 {
		retention = defRet
	}
	return tr.Prune(ctx, retention)
}

// SignToken signs a stateless HMAC-SHA256 subscription token for channels using the configured hub secret.
func (m *Manager) SignToken(channels []string, ttl time.Duration) (string, error) {
	m.mu.RLock()
	secret := m.hubSecret
	nowFn := m.now
	m.mu.RUnlock()
	return signHubToken(channels, ttl, secret, nowFn())
}

// VerifyToken validates a signed hub token and returns its authorized channel list.
func (m *Manager) VerifyToken(token string) ([]string, error) {
	m.mu.RLock()
	secret := m.hubSecret
	nowFn := m.now
	m.mu.RUnlock()
	return verifyHubToken(token, secret, nowFn())
}

// HubConnectionFor resolves push hub upgrade metadata from the active transport or Manager hub config.
func (m *Manager) HubConnectionFor(channels []string, ttl time.Duration) *HubConnection {
	m.mu.RLock()
	tr := m.transport
	hubURL := m.hubURL
	secret := m.hubSecret
	nowFn := m.now
	m.mu.RUnlock()

	if hc := tr.HubConnectionFor(channels, ttl); hc != nil {
		return hc
	}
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

// Authorize checks whether r is permitted to subscribe to channel (deny-by-default).
func (m *Manager) Authorize(r *http.Request, channel string) bool {
	clean, err := validateChannelName(channel)
	if err != nil {
		return false
	}

	m.mu.RLock()
	var matchedGuard ChannelGuard
	var params map[string]string
	for _, rule := range m.channels {
		if sub := rule.regex.FindStringSubmatch(clean); sub != nil {
			matchedGuard = rule.guard
			params = make(map[string]string, len(rule.paramNames))
			for i, name := range rule.paramNames {
				params[name] = sub[i+1]
			}
			break
		}
	}
	m.mu.RUnlock()

	if matchedGuard == nil {
		return false
	}
	return matchedGuard(r, params)
}

func (m *Manager) hasChannelMatching(channel string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.hasChannelMatchingLocked(channel)
}

func (m *Manager) hasChannelMatchingLocked(channel string) bool {
	for _, rule := range m.channels {
		if rule.regex.MatchString(channel) {
			return true
		}
	}
	return false
}

// LatestCursor returns the highest known cursor from the active transport.
func (m *Manager) LatestCursor(ctx context.Context) int64 {
	m.mu.RLock()
	tr := m.transport
	m.mu.RUnlock()

	if cp, ok := tr.(cursorProvider); ok {
		cur, err := cp.LatestCursor(ctx)
		if err == nil {
			if cur > m.lastCursor.Load() {
				m.recordCursor(cur)
			}
			return cur
		}
		// (a page still renders: an older number is always right)
		m.complain("reading the newest event's number failed", err)
	}
	return m.lastCursor.Load()
}

// TrackReads executes fn while tracking DB reads via db.SetReadHook and returns
// deduplicated watched table & table:<id> channels along with the current cursor.
//
// Because fn receives no context, reads are attributed to this call only when they use ctx
// itself, a context derived from the tracking context, or a context carrying the same
// *http.Request (lyn.WithHTTP) as ctx. Prefer TrackReadsContext, which hands fn a context
// that carries the tracker so derived contexts (transactions, timeouts) are attributed exactly.
func (m *Manager) TrackReads(ctx context.Context, fn func()) (channels []string, cursor int64) {
	return m.TrackReadsContext(ctx, func(context.Context) { fn() })
}

// TrackReadsContext executes fn with a context carrying a per-call read tracker (stored via
// context.WithValue). Every DB read issued with that context or any context derived from it is
// attributed to this call only, so concurrent requests never see each other's reads.
func (m *Manager) TrackReadsContext(ctx context.Context, fn func(ctx context.Context)) (channels []string, cursor int64) {
	if ctx == nil {
		ctx = context.Background()
	}
	tr := &readTracker{ctx: ctx, req: lyn.Request(ctx)}
	m.trackMu.Lock()
	m.trackers = append(m.trackers, tr)
	m.trackMu.Unlock()

	db.SetReadHook(m.handleRead)

	defer func() {
		m.trackMu.Lock()
		for i := len(m.trackers) - 1; i >= 0; i-- {
			if m.trackers[i] == tr {
				m.trackers = append(m.trackers[:i], m.trackers[i+1:]...)
				break
			}
		}
		m.trackMu.Unlock()
	}()

	// The number from before the values are read: a change made in between would never be heard of otherwise
	cursor, taken := lyn.LiveFrom(ctx)
	if !taken {
		cursor = m.LatestCursor(ctx)
	}
	fn(context.WithValue(ctx, trackerCtxKey{m}, tr))

	m.trackMu.Lock()
	reads := append([]db.ReadEvent(nil), tr.reads...)
	m.trackMu.Unlock()

	seen := make(map[string]bool)
	m.mu.RLock()
	for _, rd := range reads {
		if rd.Table == "" || rd.Table == EventsTable {
			continue
		}
		if _, watched := m.watched[rd.Table]; !watched {
			continue
		}
		ch := rd.Table
		if rd.Where != nil && isScalarID(rd.Where["id"]) {
			candidate := fmt.Sprintf("%s:%v", rd.Table, rd.Where["id"])
			if m.hasChannelMatchingLocked(candidate) {
				ch = candidate
			}
		}
		if !seen[ch] {
			seen[ch] = true
			channels = append(channels, ch)
		}
	}
	m.mu.RUnlock()

	return channels, cursor
}

func (m *Manager) handleRead(rctx context.Context, ev db.ReadEvent) {
	if ev.Table == "" || ev.Table == EventsTable || rctx == nil {
		return
	}
	m.trackMu.Lock()
	defer m.trackMu.Unlock()
	if len(m.trackers) == 0 {
		return
	}
	// 1. Exact: the tracker travels inside the context (TrackReadsContext and derived contexts).
	if tr, ok := rctx.Value(trackerCtxKey{m}).(*readTracker); ok && tr != nil && m.isActiveTrackerLocked(tr) {
		tr.reads = append(tr.reads, ev)
		return
	}
	// 2. Legacy TrackReads callers query with the very context they passed in.
	for i := len(m.trackers) - 1; i >= 0; i-- {
		if sameContext(m.trackers[i].ctx, rctx) {
			m.trackers[i].reads = append(m.trackers[i].reads, ev)
			return
		}
	}
	// 3. Contexts derived from a request context (e.g. db.Transaction txCtx) still carry the
	// same *http.Request, which identifies the request unambiguously.
	if req := lyn.Request(rctx); req != nil {
		for i := len(m.trackers) - 1; i >= 0; i-- {
			if m.trackers[i].req == req {
				m.trackers[i].reads = append(m.trackers[i].reads, ev)
				return
			}
		}
	}
	// No global fallback: an unattributable read is dropped rather than leaked into
	// another concurrent request's channel list.
}

func (m *Manager) isActiveTrackerLocked(tr *readTracker) bool {
	for _, t := range m.trackers {
		if t == tr {
			return true
		}
	}
	return false
}

func sameContext(a, b context.Context) bool {
	if a == nil || b == nil {
		return a == b
	}
	ta, tb := reflect.TypeOf(a), reflect.TypeOf(b)
	if !ta.Comparable() || !tb.Comparable() {
		return false
	}
	return a == b
}

// SetAllowedOrigins configures extra browser origins allowed to call /_lyn/live in addition to
// same-origin requests ("*" disables the Origin check).
func (m *Manager) SetAllowedOrigins(origins ...string) {
	m.mu.Lock()
	m.allowedOrigins = append([]string(nil), origins...)
	m.mu.Unlock()
}

// SetReauthorizeEvery sets how often an open SSE stream's channel guards are asked again, so that a
// sign-out or a lost permission ends the stream (0 = broadcast.DefaultReauthorizeEvery, <0 = only when
// subscribing, which guards that accept a single-use ticket need).
func (m *Manager) SetReauthorizeEvery(d time.Duration) {
	m.mu.Lock()
	m.reauthEvery = d
	m.mu.Unlock()
}

// sseWriteTimeout is how long a write to a stream may take before its client counts as gone.
var sseWriteTimeout = broadcast.DefaultWriteTimeout

// SetConnectionLimits caps concurrent SSE streams in total and per client IP
// (0 = broadcast.DefaultMaxConnections / DefaultMaxConnectionsPerIP, <0 = unlimited).
func (m *Manager) SetConnectionLimits(total, perIP int) {
	m.mu.Lock()
	m.maxConns = total
	m.maxConnsPerIP = perIP
	m.mu.Unlock()
}

// ServeHTTP handles GET /_lyn/live in both JSON cursor-poll (with ETag/304) and native SSE modes.
func (m *Manager) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method Not Allowed"})
		return
	}
	m.mu.RLock()
	origins := m.allowedOrigins
	maxConns, maxPerIP := m.maxConns, m.maxConnsPerIP
	m.mu.RUnlock()
	// Channel guards usually authorize by cookie, so refuse cross-site browser requests
	// before running them (cross-site WebSocket/SSE hijacking).
	if !broadcast.OriginAllowed(r, origins) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Origin not allowed"})
		return
	}

	raw := r.URL.Query().Get("channels")
	var channels []string
	seen := make(map[string]bool)
	for _, part := range strings.Split(raw, ",") {
		ch := strings.TrimSpace(part)
		if ch != "" && !seen[ch] {
			seen[ch] = true
			channels = append(channels, ch)
		}
	}
	if len(channels) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Specify at least one channel"})
		return
	}
	if len(channels) > 32 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Too many channels (max 32)"})
		return
	}

	for _, ch := range channels {
		if !m.Authorize(r, ch) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "Forbidden channel: " + ch})
			return
		}
	}

	var since int64
	if rawSince := strings.TrimSpace(r.URL.Query().Get("since")); rawSince != "" {
		if n, err := strconv.ParseInt(rawSince, 10, 64); err == nil && n > 0 {
			since = n
		}
	}
	// An EventSource that connects again keeps its address, with the since of its beginning: this is how far it came
	if n, err := strconv.ParseInt(strings.TrimSpace(r.Header.Get("Last-Event-ID")), 10, 64); err == nil && n > since {
		since = n
	}

	wantsSSE := r.URL.Query().Get("stream") == "1" ||
		strings.Contains(strings.ToLower(r.Header.Get("Accept")), "text/event-stream")

	m.mu.RLock()
	tr := m.transport
	keepaliveDur := m.sseKeepalive
	reauthEvery := m.reauthEvery
	m.mu.RUnlock()

	if wantsSSE {
		release, status := m.connLimiter.Acquire(broadcast.ClientIP(r), maxConns, maxPerIP)
		if status != 0 {
			w.Header().Set("Retry-After", "5")
			writeJSON(w, status, map[string]string{"error": http.StatusText(status)})
			return
		}
		defer release()
		m.serveSSE(w, r, tr, channels, since, keepaliveDur, reauthEvery)
		return
	}

	events, cursor, err := tr.EventsSince(r.Context(), channels, since)
	if err != nil {
		log.Printf("lyn/live: reading events: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Live updates are unavailable"})
		return
	}
	if events == nil {
		events = []Event{}
	}

	hub := m.HubConnectionFor(channels, 5*time.Minute)
	etag := computeETag(cursor, channels)

	if hub == nil && len(events) == 0 && r.Header.Get("If-None-Match") == etag {
		w.Header().Set("ETag", etag)
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusNotModified)
		return
	}

	resp := struct {
		Cursor int64   `json:"cursor"`
		Events []Event `json:"events"`
		Hub    string  `json:"hub,omitempty"`
		Token  string  `json:"token,omitempty"`
		HubURL string  `json:"hubUrl,omitempty"`
	}{
		Cursor: cursor,
		Events: events,
	}
	if hub != nil {
		resp.Hub = hub.Hub
		resp.Token = hub.Token
		resp.HubURL = hub.HubURL
	}

	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, resp)
}

// sseResyncWindow is how far behind the cursor an overflow refetch starts; ids already
// delivered are skipped through the per-stream dedup set.
const sseResyncWindow = 256

// sentIDs is a bounded set of recently delivered event ids for one SSE stream.
type sentIDs struct {
	seen  map[sentID]struct{}
	order []sentID
	limit int
}

// One number may stand for a change on several channels (events that are no longer kept).
type sentID struct {
	id      int64
	channel string
}

func newSentIDs(limit int) *sentIDs {
	return &sentIDs{seen: make(map[sentID]struct{}, limit), limit: limit}
}

// add records the event and reports whether it was new.
func (s *sentIDs) add(ev Event) bool {
	id := sentID{ev.ID, ev.Channel}
	if _, ok := s.seen[id]; ok {
		return false
	}
	s.seen[id] = struct{}{}
	s.order = append(s.order, id)
	if len(s.order) > s.limit {
		delete(s.seen, s.order[0])
		s.order = s.order[1:]
	}
	return true
}

func (m *Manager) serveSSE(w http.ResponseWriter, r *http.Request, tr Transport, channels []string, since int64, keepaliveDur, reauthEvery time.Duration) {
	subID, sub := m.subscribe(channels)
	defer m.unsubscribe(subID)

	events, cursor, err := m.missed(r.Context(), tr, channels, since)
	if err != nil {
		log.Printf("lyn/live: reading events: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Live updates are unavailable"})
		return
	}

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	out := broadcast.NewStreamWriter(w, sseWriteTimeout)
	sent := newSentIDs(4 * sseResyncWindow)
	deliver := func(ev Event) {
		if !sent.add(ev) {
			return
		}
		writeSSEEvent(out, ev)
		if ev.ID > cursor {
			cursor = ev.ID
		}
	}

	_, _ = io.WriteString(out, "retry: 1500\n")
	if len(events) == 0 {
		_, _ = fmt.Fprintf(out, ": cursor %d\n\n", cursor)
	} else {
		for _, ev := range events {
			deliver(ev)
		}
	}
	if out.Flush() != nil {
		return
	}

	if keepaliveDur <= 0 {
		keepaliveDur = 25 * time.Second
	}
	ticker := time.NewTicker(keepaliveDur)
	defer ticker.Stop()
	if reauthEvery == 0 {
		reauthEvery = broadcast.DefaultReauthorizeEvery
	}
	lastAuth := time.Now()

	for {
		select {
		case <-r.Context().Done():
			return
		case ev := <-sub.ch:
			deliver(ev)
		case <-sub.overflow:
			// The in-process buffer filled and at least one event was dropped: refetch from
			// the transport (slightly behind the cursor, deduplicated) instead of skipping ids.
			from := cursor - sseResyncWindow
			if from < since {
				from = since
			}
			for {
				evs, next, err := tr.EventsSince(r.Context(), channels, from)
				if err != nil {
					_, _ = io.WriteString(out, "event: resync\ndata: {}\n\n")
					break
				}
				for _, ev := range evs {
					deliver(ev)
				}
				if len(evs) < defaultSinceLimit || next <= from {
					break
				}
				from = next
			}
		case <-ticker.C:
			if reauthEvery > 0 && time.Since(lastAuth) >= reauthEvery {
				lastAuth = time.Now()
				for _, ch := range channels {
					if !m.Authorize(r, ch) {
						return
					}
				}
			}
			_, _ = io.WriteString(out, ": keepalive\n\n")
		}
		if out.Flush() != nil {
			return
		}
	}
}

// maxMissed is how many events a stream begins with, about: the visitor chooses since.
const maxMissed = 1000

// missed lists what a stream that begins after since has missed. When that is more than maxMissed, the rest is one event
// without a payload for each channel: the page loads its values anew.
func (m *Manager) missed(ctx context.Context, tr Transport, channels []string, since int64) ([]Event, int64, error) {
	var all []Event
	for from := since; ; {
		events, cursor, err := tr.EventsSince(ctx, channels, from)
		if err != nil {
			return nil, since, err
		}
		all = append(all, events...)
		if len(events) < defaultSinceLimit || cursor <= from {
			return all, cursor, nil
		}
		from = cursor
		if len(all) >= maxMissed {
			newest := max(cursor, m.LatestCursor(ctx))
			for _, ch := range channels {
				all = append(all, Event{ID: newest, Channel: ch, Event: "change", CreatedAt: m.now().Unix()})
			}
			return all, newest, nil
		}
	}
}

func writeSSEEvent(w io.Writer, ev Event) {
	b, err := jsonx.Marshal(ev) // (NaN and ±Inf in a payload as null: see jsonx)
	if err != nil {
		return
	}
	_, _ = fmt.Fprintf(w, "id: %d\ndata: %s\n\n", ev.ID, b)
}

func (m *Manager) subscribe(channels []string) (uint64, *sseSubscriber) {
	chSet := make(map[string]bool, len(channels))
	for _, ch := range channels {
		chSet[ch] = true
	}
	sub := &sseSubscriber{
		channels: chSet,
		ch:       make(chan Event, 64),
		overflow: make(chan struct{}, 1),
	}
	m.subMu.Lock()
	m.subSeq++
	id := m.subSeq
	m.subs[id] = sub
	m.subMu.Unlock()
	return id, sub
}

func (m *Manager) unsubscribe(id uint64) {
	m.subMu.Lock()
	delete(m.subs, id)
	m.subMu.Unlock()
}

func (m *Manager) notifySubscribers(ev Event) {
	m.subMu.RLock()
	for _, sub := range m.subs {
		if sub.channels[ev.Channel] {
			select {
			case sub.ch <- ev:
			default:
				select {
				case sub.overflow <- struct{}{}:
				default:
				}
			}
		}
	}
	m.subMu.RUnlock()
}

// Stats returns live diagnostics for Lyn Studio.
func (m *Manager) Stats() map[string]any {
	m.mu.RLock()
	patterns := make([]string, len(m.channels))
	for i, c := range m.channels {
		patterns[i] = c.pattern
	}
	watched := make([]string, 0, len(m.watched))
	for tbl := range m.watched {
		watched = append(watched, tbl)
	}
	sort.Strings(watched)
	trName := transportName(m.transport)
	hubURL := m.hubURL
	retSec := int64(m.retention.Seconds())
	m.mu.RUnlock()

	m.subMu.RLock()
	subCount := len(m.subs)
	m.subMu.RUnlock()

	return map[string]any{
		"transport":        trName,
		"channels":         patterns,
		"watchedTables":    watched,
		"subscribers":      subCount,
		"published":        m.publishedCount.Load(),
		"cursor":           m.lastCursor.Load(),
		"hubUrl":           hubURL,
		"retentionSeconds": retSec,
	}
}

func transportName(t Transport) string {
	switch t.(type) {
	case *MemoryTransport:
		return "memory"
	case *DatabaseTransport:
		return "database"
	case *RedisTransport:
		return "redis"
	case *MercureTransport:
		return "mercure"
	default:
		return fmt.Sprintf("%T", t)
	}
}

// -----------------------------------------------------------------------------
// Package-level wrappers delegating to Default

func Channel(pattern string, guard ChannelGuard, autoWatch ...bool) {
	Default.Channel(pattern, guard, autoWatch...)
}

func Watch(table string, mapper ...TableMapper) {
	Default.Watch(table, mapper...)
}

func Publish(ctx context.Context, channel string, payload any, event ...string) (int64, error) {
	return Default.Publish(ctx, channel, payload, event...)
}

func UseTransport(t Transport) { Default.UseTransport(t) }
func UseMemory()               { Default.UseMemory() }
func UseDatabase(conn *db.Connection) {
	Default.UseDatabase(conn)
}
func UseHub(hubURL, secret string) error { return Default.UseHub(hubURL, secret) }

func UseRedis(addr, password string, dbNum int, prefix string, maxEvents int, ttl time.Duration) *RedisTransport {
	return Default.UseRedis(addr, password, dbNum, prefix, maxEvents, ttl)
}

func UseMercure(hubURL, pubKey, subKey, topicPrefix string, private bool) *MercureTransport {
	return Default.UseMercure(hubURL, pubKey, subKey, topicPrefix, private)
}

func SignToken(channels []string, ttl time.Duration) (string, error) {
	return Default.SignToken(channels, ttl)
}

func VerifyToken(token string) ([]string, error) {
	return Default.VerifyToken(token)
}

func Prune(ctx context.Context, retention time.Duration) (int64, error) {
	return Default.Prune(ctx, retention)
}

func SetRetention(d time.Duration) { Default.SetRetention(d) }

func Authorize(r *http.Request, channel string) bool { return Default.Authorize(r, channel) }

func TrackReads(ctx context.Context, fn func()) ([]string, int64) {
	return Default.TrackReads(ctx, fn)
}

func ServeHTTP(w http.ResponseWriter, r *http.Request) { Default.ServeHTTP(w, r) }

func Stats() map[string]any { return Default.Stats() }

func Reset() { Default.Reset() }

// -----------------------------------------------------------------------------
// Shared internal helpers

func compileChannelPattern(pattern string) (*regexp.Regexp, []string) {
	matches := paramPlaceholderRe.FindAllStringSubmatchIndex(pattern, -1)
	var b strings.Builder
	var names []string
	b.WriteString("^")
	last := 0
	for _, idx := range matches {
		b.WriteString(regexp.QuoteMeta(pattern[last:idx[0]]))
		b.WriteString(`([^/:]+)`)
		names = append(names, pattern[idx[2]:idx[3]])
		last = idx[1]
	}
	b.WriteString(regexp.QuoteMeta(pattern[last:]))
	b.WriteString("$")
	return regexp.MustCompile(b.String()), names
}

func validateChannelName(channel string) (string, error) {
	clean := strings.TrimSpace(channel)
	if clean == "" || len(clean) > 191 {
		return "", errors.New("live: channel must be 1..191 non-empty characters")
	}
	for i := 0; i < len(clean); i++ {
		c := clean[i]
		if c < 0x20 || c == 0x7f {
			return "", errors.New("live: channel contains invalid control character")
		}
	}
	return clean, nil
}

func isHTTPURL(u string) bool {
	low := strings.ToLower(u)
	return strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://")
}

func isScalarID(v any) bool {
	switch x := v.(type) {
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
		return true
	case string:
		return x != ""
	default:
		return false
	}
}

// Hub tokens share the generic `b64(JSON).b64(HMAC)` shape with auth bearer tokens and
// OAuth state, so the MAC input is domain-separated and the payload carries a typ claim:
// a token minted for another purpose can never verify as a live hub token (or vice versa).
const (
	hubTokenType      = "lyn-live-hub"
	hubTokenMACDomain = "lyn-live-hub.v1."
)

type hubTokenClaims struct {
	Typ      string   `json:"typ"`
	Channels []string `json:"channels"`
	Exp      int64    `json:"exp"`
}

func hubTokenMAC(b64Payload, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(hubTokenMACDomain))
	mac.Write([]byte(b64Payload))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func signHubToken(channels []string, ttl time.Duration, secret string, now time.Time) (string, error) {
	if secret == "" {
		return "", errors.New("live: hub secret is required to sign tokens")
	}
	if ttl == 0 {
		ttl = 5 * time.Minute
	}
	uniq := make([]string, 0, len(channels))
	seen := make(map[string]bool, len(channels))
	for _, ch := range channels {
		if !seen[ch] {
			seen[ch] = true
			uniq = append(uniq, ch)
		}
	}
	payload, err := json.Marshal(hubTokenClaims{
		Typ:      hubTokenType,
		Channels: uniq,
		Exp:      now.Add(ttl).Unix(),
	})
	if err != nil {
		return "", err
	}
	b64 := base64.RawURLEncoding.EncodeToString(payload)
	return b64 + "." + hubTokenMAC(b64, secret), nil
}

func verifyHubToken(token, secret string, now time.Time) ([]string, error) {
	if secret == "" {
		return nil, errors.New("live: hub secret is not configured")
	}
	parts := strings.SplitN(token, ".", 2)
	if len(parts) != 2 {
		return nil, errors.New("live: malformed token")
	}
	expected := hubTokenMAC(parts[0], secret)
	if !hmac.Equal([]byte(expected), []byte(parts[1])) {
		return nil, errors.New("live: invalid token signature")
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, errors.New("live: invalid token encoding")
	}
	var payload hubTokenClaims
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, errors.New("live: invalid token payload")
	}
	if payload.Typ != hubTokenType {
		return nil, errors.New("live: wrong token type")
	}
	if payload.Exp < now.Unix() {
		return nil, errors.New("live: token expired")
	}
	return payload.Channels, nil
}

func computeETag(cursor int64, channels []string) string {
	sorted := append([]string(nil), channels...)
	sort.Strings(sorted)
	sum := sha256.Sum256([]byte(strings.Join(sorted, "\x00")))
	return fmt.Sprintf(`W/"%d-%s"`, cursor, hex.EncodeToString(sum[:4]))
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	b, err := jsonx.Marshal(v)
	if err != nil {
		b = []byte(`{"error":"the response can't be encoded as JSON"}`)
	}
	_, _ = w.Write(append(b, '\n'))
}
