package queue

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	mrand "math/rand/v2"
	"reflect"
	"runtime/debug"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/cache"
)

// Envelope is the wire representation of a queued background job.
type Envelope struct {
	ID          string          `json:"id"`
	Name        string          `json:"name"`
	Queue       string          `json:"queue"`
	Payload     json.RawMessage `json:"payload"`
	OverflowKey string          `json:"overflowKey,omitempty"`
	Priority    int             `json:"priority,omitempty"`
	UniqueKey   string          `json:"uniqueKey,omitempty"`
	Attempts    int             `json:"attempts"`
	MaxTries    int             `json:"maxTries"`
	AvailableAt time.Time       `json:"availableAt"`
	CreatedAt   time.Time       `json:"createdAt"`
	// ReservedBy is the reservation token set by a ReservingDriver (e.g. DatabaseDriver) when the job is
	// claimed by a worker; empty for jobs that are waiting to run.
	ReservedBy string `json:"reservedBy,omitempty"`
	// ReservedAt is when the current reservation was taken or last extended.
	ReservedAt time.Time `json:"reservedAt,omitzero"`
}

var (
	// ErrJobPanicked wraps a panic recovered from a job handler; the job is retried or dead-lettered like
	// any other failure.
	ErrJobPanicked = errors.New("queue: job panicked")
	// ErrMaxAttemptsExceeded is recorded when a reserved job is reclaimed after its worker crashed or its
	// reservation expired and it has already used all of its MaxTries.
	ErrMaxAttemptsExceeded = errors.New("queue: job exceeded max attempts")
	// ErrReservationLost is returned by ReservingDriver methods when the job's reservation expired and was
	// taken over by another worker (or the job row no longer exists).
	ErrReservationLost = errors.New("queue: job reservation lost")
)

// ProgressInfo tracks opt-in live execution progress for a job.
type ProgressInfo struct {
	JobID     string    `json:"jobId"`
	Status    string    `json:"status"`
	Progress  int       `json:"progress"`
	Message   string    `json:"message,omitempty"`
	Result    any       `json:"result,omitempty"`
	Error     string    `json:"error,omitempty"`
	UpdatedAt time.Time `json:"updatedAt"`
	// PublicError is what a visitor may read of Error: "The job failed", or the message of a lyn.NewRpcError.
	PublicError string `json:"publicError,omitempty"`

	// The job's name and queue, for tools such as Lyn Studio: not part of the JSON a browser may be sent.
	// Empty when progress was reported from outside a job, or read from a ProgressStore.
	Name  string `json:"-"`
	Queue string `json:"-"`
}

// publicJobError is what a browser gets of a job's error.
const publicJobError = "The job failed"

// publicError is what a visitor may read of err: the message of an error made for visitors (lyn.NewRpcError), else that the
// job failed.
func publicError(err error) string {
	var forVisitors *lyn.RpcError
	if errors.As(err, &forVisitors) && forVisitors.Message != "" {
		return forVisitors.Message
	}
	return publicJobError
}

// MarshalJSON writes the progress as the browser gets it: Error becomes PublicError, in development too, where a visitor
// can come through a tunnel. The real one can name hosts, files or SQL. Go code, Studio and the failed jobs have it.
func (p ProgressInfo) MarshalJSON() ([]byte, error) {
	type plain ProgressInfo
	if p.Error != "" {
		if p.Error = p.PublicError; p.Error == "" {
			p.Error = publicJobError
		}
	}
	p.PublicError = ""
	return json.Marshal(plain(p))
}

// QueueStats summarizes current queue depth, delayed jobs, dead-lettered jobs, and tracked progress count.
type QueueStats struct {
	Pending         int `json:"pending"`
	Reserved        int `json:"reserved"` // claimed by a worker and currently running (ReservingDriver only)
	Delayed         int `json:"delayed"`
	Failed          int `json:"failed"`
	TrackedProgress int `json:"trackedProgress"`
}

type (
	jobIDCtxKey       struct{}
	progressMgrCtxKey struct{}
	progressJobCtxKey struct{} // an Envelope with the running job's ID, Name and Queue
)

// WithJobID attaches a job ID to ctx for progress reporting.
func WithJobID(ctx context.Context, id string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, jobIDCtxKey{}, id)
}

// JobIDFromContext extracts the active job ID from ctx, or "" if none.
func JobIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	id, _ := ctx.Value(jobIDCtxKey{}).(string)
	return id
}

// FailedJob records a dead-letter job that exhausted MaxTries.
type FailedJob struct {
	Envelope
	Error    string    `json:"error"`
	FailedAt time.Time `json:"failedAt"`
}

// Driver abstracts queue storage (Sync, Memory, Database).
type Driver interface {
	Push(ctx context.Context, env Envelope) error
	Pop(ctx context.Context, queueName string) (*Envelope, error)
	Fail(ctx context.Context, env Envelope, jobErr error) error
	Pending(ctx context.Context) ([]Envelope, error)
	Failed(ctx context.Context) ([]FailedJob, error)
	RetryFailed(ctx context.Context, id string) error
}

type uniquePusher interface {
	PushUnique(ctx context.Context, env Envelope) (string, error)
}

// ReservingDriver is implemented by drivers that provide at-least-once delivery: Pop claims (reserves) a job
// instead of deleting it, and the job stays stored until the Manager acknowledges success (Ack), schedules a
// retry (Release) or dead-letters it (Fail). A reservation that is not extended within ReservationTimeout
// becomes claimable again, so a job whose worker crashed is re-run by another worker.
type ReservingDriver interface {
	Driver
	// Ack removes a successfully processed job.
	Ack(ctx context.Context, env Envelope) error
	// Release clears the reservation and stores env.Attempts / env.AvailableAt for a retry.
	Release(ctx context.Context, env Envelope) error
	// Extend renews the reservation while a long job is still running (heartbeat).
	Extend(ctx context.Context, env Envelope) error
	// ReservationTimeout is the visibility timeout after which an un-extended reservation expires.
	ReservationTimeout() time.Duration
}

// DispatchOption customizes how a job is enqueued.
type DispatchOption func(*Envelope)

func OnQueue(name string) DispatchOption { return func(e *Envelope) { e.Queue = name } }
func WithDelay(d time.Duration) DispatchOption {
	return func(e *Envelope) { e.AvailableAt = time.Now().Add(d) }
}
func WithMaxTries(n int) DispatchOption     { return func(e *Envelope) { e.MaxTries = n } }
func WithPriority(n int) DispatchOption     { return func(e *Envelope) { e.Priority = n } }
func WithUniqueKey(k string) DispatchOption { return func(e *Envelope) { e.UniqueKey = k } }

type handlerFunc func(ctx context.Context, payload json.RawMessage) error

// JobHook observes job execution for OpenTelemetry tracing & Lyn Studio.
type JobHook func(ctx context.Context, env Envelope, dur time.Duration, err error)

// Manager holds registered job handlers, active driver, payload overflow cache, progress state, and test fake state.
type Manager struct {
	mu                sync.RWMutex
	driver            Driver
	handlers          map[string]handlerFunc
	typeNames         map[reflect.Type]string
	OverflowCache     cache.Store
	OverflowThreshold int // bytes; 0 disables overflow (default 64 KiB)
	OnExecute         JobHook
	OnProgress        func(info ProgressInfo)
	// OnError receives infrastructure errors that cannot be returned to a caller (failed re-enqueue,
	// dead-letter or ack writes, recovered worker panics, driver errors seen by Worker). Defaults to log.Printf.
	OnError func(err error)
	// BaseBackoff is the first retry delay (default 1s); retry n waits about BaseBackoff·2^(n-1), with jitter.
	BaseBackoff time.Duration
	// MaxBackoff caps the retry delay (default 1h).
	MaxBackoff time.Duration
	// ProgressRetention is how long completed/failed progress entries are kept (default 1h; negative keeps
	// them until MaxTrackedProgress evicts them). Running/pending entries are kept at least 24h.
	ProgressRetention time.Duration
	// MaxTrackedProgress caps the number of progress entries kept in memory (default 10000; oldest evicted).
	MaxTrackedProgress int
	// ProgressStore shares progress between processes: the worker writes it there, and Progress in the web
	// process finds it. Give both the same cache.DatabaseStore, RedisStore or FileStore. nil keeps progress in
	// the memory of the process that runs the job.
	ProgressStore     cache.Store
	progress          map[string]ProgressInfo
	lastProgressPrune time.Time
	fakeMode          bool
	fakeDispatched    []Envelope
}

// Default is the global queue Manager (defaults to MemoryDriver).
var Default = NewManager(NewMemoryDriver())

// NewManager creates a new queue Manager.
func NewManager(driver Driver) *Manager {
	if driver == nil {
		driver = NewMemoryDriver()
	}
	return &Manager{
		driver:            driver,
		handlers:          make(map[string]handlerFunc),
		typeNames:         make(map[reflect.Type]string),
		OverflowThreshold: 64 * 1024,
	}
}

// UseDriver switches Default's queue driver.
func UseDriver(d Driver) { Default.UseDriver(d) }

func (m *Manager) UseDriver(d Driver) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.driver = d
	m.fakeMode = false
}

// Register binds a typed Go struct job T to its handler function on Default.
func Register[T any](name string, fn func(ctx context.Context, job T) error) {
	RegisterOn(Default, name, fn)
}

// RegisterOn binds a typed Go struct job T to its handler on a specific Manager.
func RegisterOn[T any](m *Manager, name string, fn func(ctx context.Context, job T) error) {
	var zero T
	rt := reflect.TypeOf(zero)
	if rt != nil && rt.Kind() == reflect.Pointer {
		rt = rt.Elem()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	nothing := rt == nil || slices.Contains([]reflect.Kind{reflect.Map, reflect.Slice, reflect.Interface}, rt.Kind())
	m.handlers[name] = func(ctx context.Context, raw json.RawMessage) error {
		var job T
		// (a job that lost its data must not run with the zero values)
		if text := bytes.TrimSpace(raw); !nothing && (len(text) == 0 || string(text) == "null") {
			return fmt.Errorf("decode job %s: it has no data", name)
		}
		if err := json.Unmarshal(raw, &job); err != nil {
			return fmt.Errorf("decode job %s: %w", name, err)
		}
		return fn(ctx, job)
	}
	if rt != nil {
		m.typeNames[rt] = name
	}
}

// Dispatch enqueues job on Default.
func Dispatch(ctx context.Context, job any, opts ...DispatchOption) (string, error) {
	return Default.Dispatch(ctx, job, opts...)
}

// Dispatch serializes job (offloading to OverflowCache if oversized) and pushes it to the driver.
func (m *Manager) Dispatch(ctx context.Context, job any, opts ...DispatchOption) (string, error) {
	name := m.resolveName(job)
	if name == "" {
		return "", fmt.Errorf("queue: unregistered job type %T (call queue.Register first)", job)
	}
	raw, err := json.Marshal(job)
	if err != nil {
		return "", err
	}

	env := Envelope{
		ID:          newJobID(),
		Name:        name,
		Queue:       "default",
		Payload:     raw,
		MaxTries:    3,
		AvailableAt: time.Now(),
		CreatedAt:   time.Now(),
	}
	for _, opt := range opts {
		opt(&env)
	}

	m.mu.RLock()
	fake := m.fakeMode
	drv := m.driver
	ovCache := m.OverflowCache
	ovThresh := m.OverflowThreshold
	m.mu.RUnlock()

	if fake {
		m.mu.Lock()
		m.fakeDispatched = append(m.fakeDispatched, env)
		m.mu.Unlock()
		return env.ID, nil
	}

	// Laravel Go-style payload overflow offloading to Cache store
	if ovCache != nil && ovThresh > 0 && len(env.Payload) > ovThresh {
		ovKey := "lyn:queue:overflow:" + env.ID
		if err := ovCache.Put(ctx, ovKey, env.Payload, m.overflowTTL(env)); err != nil {
			return "", fmt.Errorf("queue overflow cache put: %w", err)
		}
		env.OverflowKey = ovKey
		env.Payload = json.RawMessage(`null`)
	}

	if _, isSync := drv.(*SyncDriver); isSync {
		err := m.ExecuteEnvelope(ctx, env)
		if err == nil {
			m.finalizeProgress(env.ID, "completed", nil)
		} else {
			m.finalizeProgress(env.ID, "failed", err)
		}
		return env.ID, err
	}
	var id string
	if up, ok := drv.(uniquePusher); ok {
		id, err = up.PushUnique(ctx, env)
	} else {
		id, err = env.ID, drv.Push(ctx, env)
	}
	if env.OverflowKey != "" && (err != nil || id != env.ID) {
		// Not stored (error) or deduplicated onto an existing job: the offloaded payload is orphaned.
		_ = ovCache.Delete(ctx, env.OverflowKey)
	}
	if err != nil {
		return "", err
	}
	return id, nil
}

// overflowTTL keeps an offloaded payload alive for the whole lifetime of the job: its delay, every retry
// at the maximum backoff, plus a week of grace for slow or stopped workers. Payloads are deleted as soon
// as the job succeeds, and inlined into the dead-letter record when it finally fails.
func (m *Manager) overflowTTL(env Envelope) time.Duration {
	ttl := 7 * 24 * time.Hour
	if d := time.Until(env.AvailableAt); d > 0 {
		ttl += d
	}
	tries := env.MaxTries
	if tries < 1 {
		tries = 1
	}
	if tries > 1000 {
		tries = 1000
	}
	return ttl + time.Duration(tries)*m.maxBackoff()
}

func (m *Manager) maxBackoff() time.Duration {
	m.mu.RLock()
	maxB := m.MaxBackoff
	m.mu.RUnlock()
	if maxB <= 0 {
		maxB = time.Hour
	}
	return maxB
}

// backoff returns the overflow-safe retry delay after attempt (1-based) failed attempts:
// min(BaseBackoff·2^(attempt-1), MaxBackoff), with "equal jitter" (a random value in [d/2, d]).
func (m *Manager) backoff(attempt int) time.Duration {
	m.mu.RLock()
	base := m.BaseBackoff
	m.mu.RUnlock()
	maxB := m.maxBackoff()
	if base <= 0 {
		base = time.Second
	}
	if base > maxB {
		base = maxB
	}
	d := base
	for i := 1; i < attempt && d < maxB; i++ {
		if d > maxB/2 {
			d = maxB
			break
		}
		d *= 2
	}
	if half := d / 2; half > 0 {
		d = half + time.Duration(mrand.Int64N(int64(d-half)+1))
	}
	return d
}

func (m *Manager) reportError(err error) {
	m.mu.RLock()
	fn := m.OnError
	m.mu.RUnlock()
	if fn != nil {
		fn(err)
		return
	}
	log.Printf("lyn/queue: %v", err)
}

// ExecuteEnvelope resolves any overflowed payload and runs the registered job handler.
func (m *Manager) ExecuteEnvelope(ctx context.Context, env Envelope) error {
	m.mu.RLock()
	h, ok := m.handlers[env.Name]
	ovCache := m.OverflowCache
	hook := m.OnExecute
	m.mu.RUnlock()
	if !ok {
		return fmt.Errorf("queue: no handler registered for %q", env.Name)
	}

	payload := env.Payload
	if env.OverflowKey != "" {
		if ovCache == nil {
			return errors.New("queue: job uses overflow payload but OverflowCache is nil")
		}
		b, err := ovCache.Get(ctx, env.OverflowKey)
		if err != nil {
			return fmt.Errorf("queue overflow cache get %s: %w", env.OverflowKey, err)
		}
		payload = json.RawMessage(b)
	}

	if env.ID != "" {
		ctx = WithJobID(ctx, env.ID)
	}
	ctx = context.WithValue(ctx, progressMgrCtxKey{}, m)
	ctx = context.WithValue(ctx, progressJobCtxKey{}, Envelope{ID: env.ID, Name: env.Name, Queue: env.Queue})

	start := time.Now()
	err := runHandler(ctx, h, env.Name, payload)
	if err == nil && env.OverflowKey != "" && ovCache != nil {
		_ = ovCache.Delete(ctx, env.OverflowKey)
	}
	if hook != nil {
		hook(ctx, env, time.Since(start), err)
	}
	return err
}

// runHandler invokes h, converting a panic into an ErrJobPanicked error (with stack) so a buggy handler
// neither crashes the worker process nor loses the job.
func runHandler(ctx context.Context, h handlerFunc, name string, payload json.RawMessage) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%w: %s: %v\n%s", ErrJobPanicked, name, r, debug.Stack())
		}
	}()
	return h(ctx, payload)
}

// ProcessNext pops and runs one due job from queueName. Returns (true, err) if a job was processed.
//
// With a ReservingDriver (DatabaseDriver) delivery is at-least-once: the job stays stored while it runs
// and is deleted only after the handler succeeds. Handlers should therefore be idempotent.
func (m *Manager) ProcessNext(ctx context.Context, queueName string) (bool, error) {
	if queueName == "" {
		queueName = "default"
	}
	m.mu.RLock()
	drv := m.driver
	m.mu.RUnlock()

	env, err := drv.Pop(ctx, queueName)
	if err != nil || env == nil {
		return false, err
	}
	rd, reserving := drv.(ReservingDriver)
	prior := env.Attempts
	env.Attempts++
	maxTries := env.MaxTries
	if maxTries < 1 {
		maxTries = 1
	}

	var runErr error
	if prior >= maxTries {
		// Only reachable when a reservation was reclaimed after the worker died mid-job.
		runErr = fmt.Errorf("%w: job %s (%s) was reclaimed after %d attempts (worker crashed or reservation expired)",
			ErrMaxAttemptsExceeded, env.ID, env.Name, prior)
	} else {
		execCtx := WithJobID(ctx, env.ID)
		execCtx = context.WithValue(execCtx, progressMgrCtxKey{}, m)
		stop := func() {}
		if reserving {
			stop = m.startHeartbeat(ctx, rd, *env)
		}
		runErr = m.ExecuteEnvelope(execCtx, *env)
		stop()
	}

	if runErr == nil {
		m.finalizeProgress(env.ID, "completed", nil)
		if reserving {
			if err := keepTrying(ctx, func() error { return rd.Ack(ctx, *env) }); err != nil {
				err = fmt.Errorf("queue: ack job %s: %w", env.ID, err)
				m.reportError(err)
				return true, err
			}
		}
		return true, nil
	}

	if env.Attempts < env.MaxTries && !errors.Is(runErr, ErrMaxAttemptsExceeded) {
		env.AvailableAt = time.Now().Add(m.backoff(env.Attempts))
		var perr error
		if reserving {
			perr = keepTrying(ctx, func() error { return rd.Release(ctx, *env) })
		} else {
			perr = drv.Push(ctx, *env)
		}
		m.finalizeProgress(env.ID, "pending", runErr)
		if perr != nil {
			perr = fmt.Errorf("queue: re-enqueue job %s: %w", env.ID, perr)
			m.reportError(perr)
			return true, errors.Join(runErr, perr)
		}
		return true, runErr
	}

	failEnv := m.inlineOverflow(ctx, *env)
	ferr := keepTrying(ctx, func() error { return drv.Fail(ctx, failEnv, runErr) })
	m.finalizeProgress(env.ID, "failed", runErr)
	if ferr != nil {
		ferr = fmt.Errorf("queue: dead-letter job %s: %w", env.ID, ferr)
		m.reportError(ferr)
		return true, errors.Join(runErr, ferr)
	}
	if env.OverflowKey != "" && failEnv.OverflowKey == "" {
		m.mu.RLock()
		ovCache := m.OverflowCache
		m.mu.RUnlock()
		_ = ovCache.Delete(ctx, env.OverflowKey)
	}
	return true, runErr
}

// inlineOverflow copies an offloaded payload back into the envelope before dead-lettering, so the failed
// job can be retried long after the overflow cache entry would have expired.
func (m *Manager) inlineOverflow(ctx context.Context, env Envelope) Envelope {
	if env.OverflowKey == "" {
		return env
	}
	m.mu.RLock()
	ovCache := m.OverflowCache
	m.mu.RUnlock()
	if ovCache == nil {
		return env
	}
	b, err := ovCache.Get(ctx, env.OverflowKey)
	if err != nil {
		return env
	}
	env.Payload = json.RawMessage(b)
	env.OverflowKey = ""
	return env
}

// startHeartbeat periodically extends the job's reservation (every third of the visibility timeout) so
// long-running jobs are not reclaimed by other workers. The returned func stops it and waits.
func (m *Manager) startHeartbeat(ctx context.Context, rd ReservingDriver, env Envelope) func() {
	timeout := rd.ReservationTimeout()
	if timeout <= 0 {
		return func() {}
	}
	interval := timeout / 3
	if interval < 10*time.Millisecond {
		interval = 10 * time.Millisecond
	}
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-t.C:
				if err := rd.Extend(ctx, env); err != nil {
					m.reportError(fmt.Errorf("queue: extend reservation of job %s: %w", env.ID, err))
				}
			}
		}
	}()
	return func() {
		close(done)
		wg.Wait()
	}
}

// ReportProgress records opt-in progress (0-100) for the active job in ctx.
func ReportProgress(ctx context.Context, percent int, message string, result ...any) {
	jobID := JobIDFromContext(ctx)
	if jobID == "" {
		return
	}
	mgr := Default
	if ctx != nil {
		if m, ok := ctx.Value(progressMgrCtxKey{}).(*Manager); ok && m != nil {
			mgr = m
		}
	}
	env, _ := ctx.Value(progressJobCtxKey{}).(Envelope)
	mgr.reportProgress(env, jobID, percent, message, result...)
}

// ReportProgress records opt-in progress (0-100) for jobID and notifies OnProgress if configured.
func (m *Manager) ReportProgress(jobID string, percent int, message string, result ...any) {
	m.reportProgress(Envelope{}, jobID, percent, message, result...)
}

// reportProgress is ReportProgress for the job env (zero when it is unknown).
func (m *Manager) reportProgress(env Envelope, jobID string, percent int, message string, result ...any) {
	if jobID == "" {
		return
	}
	if percent < 0 {
		percent = 0
	} else if percent > 100 {
		percent = 100
	}

	m.mu.Lock()
	if m.progress == nil {
		m.progress = make(map[string]ProgressInfo)
	}
	info := m.progress[jobID]
	info.JobID = jobID
	info.Status = "running"
	info.Progress = percent
	info.Message = message
	info.Error, info.PublicError = "", ""
	if env.ID == jobID && env.Name != "" {
		info.Name, info.Queue = env.Name, env.Queue
	}
	if len(result) > 0 {
		info.Result = result[0]
	}
	info.UpdatedAt = time.Now().UTC()
	m.progress[jobID] = info
	m.pruneProgressLocked(info.UpdatedAt, jobID)
	cb := m.OnProgress
	m.mu.Unlock()

	m.shareProgress(info)
	if cb != nil {
		cb(info)
	}
}

// pruneProgressLocked drops expired progress entries (at most once a minute, or whenever the map grows
// past MaxTrackedProgress) and evicts the oldest entries beyond the cap. m.mu must be held.
//
// keep, the entry just written, is never evicted by the cap: entries written within one clock tick share
// an UpdatedAt, so "oldest" alone could pick it (seen with the coarser clocks of macOS and Windows).
func (m *Manager) pruneProgressLocked(now time.Time, keep string) {
	limit := m.MaxTrackedProgress
	if limit <= 0 {
		limit = 10000
	}
	if len(m.progress) <= limit && now.Sub(m.lastProgressPrune) < time.Minute {
		return
	}
	m.lastProgressPrune = now
	retention := m.ProgressRetention
	if retention == 0 {
		retention = time.Hour
	}
	if retention > 0 {
		activeRetention := retention
		if activeRetention < 24*time.Hour {
			activeRetention = 24 * time.Hour
		}
		for id, info := range m.progress {
			age := now.Sub(info.UpdatedAt)
			terminal := info.Status == "completed" || info.Status == "failed"
			if (terminal && age > retention) || age > activeRetention {
				delete(m.progress, id)
			}
		}
	}
	if over := len(m.progress) - limit; over > 0 {
		all := make([]ProgressInfo, 0, len(m.progress))
		for id, info := range m.progress {
			if id != keep {
				all = append(all, info)
			}
		}
		sort.Slice(all, func(i, j int) bool { return all[i].UpdatedAt.Before(all[j].UpdatedAt) })
		for _, info := range all[:over] {
			delete(m.progress, info.JobID)
		}
	}
}

func (m *Manager) finalizeProgress(jobID, status string, jobErr error) {
	if jobID == "" {
		return
	}
	m.mu.Lock()
	info, ok := m.progress[jobID]
	if !ok {
		m.mu.Unlock()
		return
	}
	info.Status = status
	if status == "completed" {
		info.Progress = 100
		info.Error, info.PublicError = "", ""
	} else if jobErr != nil {
		info.Error, info.PublicError = jobErr.Error(), publicError(jobErr)
	}
	info.UpdatedAt = time.Now().UTC()
	m.progress[jobID] = info
	m.pruneProgressLocked(info.UpdatedAt, jobID)
	cb := m.OnProgress
	m.mu.Unlock()

	m.shareProgress(info)
	if cb != nil {
		cb(info)
	}
}

// Progress returns the recorded ProgressInfo for jobID, if any.
func (m *Manager) Progress(jobID string) (ProgressInfo, bool) {
	m.mu.RLock()
	info, ok := m.progress[jobID]
	m.mu.RUnlock()
	// Another process may have run the job, or run it again since
	if shared, found := m.sharedProgress(jobID); found && (!ok || shared.UpdatedAt.After(info.UpdatedAt)) {
		return shared, true
	}
	return info, ok
}

// progressStoreTimeout bounds one read or write of the ProgressStore.
const progressStoreTimeout = 5 * time.Second

func progressKey(jobID string) string { return "lyn:job-progress:" + jobID }

// shareProgress writes info to the ProgressStore, if there is one. A store that fails doesn't fail the job.
func (m *Manager) shareProgress(info ProgressInfo) {
	if m.ProgressStore == nil {
		return
	}
	ttl := 24 * time.Hour
	if info.Status == "completed" || info.Status == "failed" {
		ttl = time.Hour
		if m.ProgressRetention > 0 {
			ttl = m.ProgressRetention
		}
	}
	type plain ProgressInfo // the whole error text: MarshalJSON hides it from browsers
	data, err := json.Marshal(plain(info))
	if err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), progressStoreTimeout)
		defer cancel()
		err = m.ProgressStore.Put(ctx, progressKey(info.JobID), data, ttl)
	}
	if err != nil {
		m.reportError(fmt.Errorf("queue: progress of job %s is not shared: %w", info.JobID, err))
	}
}

func (m *Manager) sharedProgress(jobID string) (ProgressInfo, bool) {
	if m.ProgressStore == nil || jobID == "" {
		return ProgressInfo{}, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), progressStoreTimeout)
	defer cancel()
	data, err := m.ProgressStore.Get(ctx, progressKey(jobID))
	if errors.Is(err, cache.ErrMiss) {
		return ProgressInfo{}, false
	}
	if err != nil {
		m.reportError(fmt.Errorf("queue: read the progress of job %s: %w", jobID, err))
		return ProgressInfo{}, false
	}
	var info ProgressInfo
	if len(data) == 0 || json.Unmarshal(data, &info) != nil || info.JobID != jobID {
		return ProgressInfo{}, false
	}
	return info, true
}

// JobProgress returns the recorded ProgressInfo for jobID on Default.
func JobProgress(jobID string) (ProgressInfo, bool) {
	return Default.Progress(jobID)
}

// AllProgress returns all tracked job progress snapshots sorted most-recently-updated first.
func (m *Manager) AllProgress() []ProgressInfo {
	m.mu.RLock()
	out := make([]ProgressInfo, 0, len(m.progress))
	for _, info := range m.progress {
		out = append(out, info)
	}
	m.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool {
		if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].UpdatedAt.After(out[j].UpdatedAt)
		}
		return out[i].JobID < out[j].JobID
	})
	return out
}

// Stats returns aggregate counts of pending (ready), delayed, failed, and progress-tracked jobs.
func (m *Manager) Stats(ctx context.Context) QueueStats {
	m.mu.RLock()
	drv := m.driver
	tracked := len(m.progress)
	m.mu.RUnlock()

	stats := QueueStats{TrackedProgress: tracked}
	now := time.Now()
	if pending, err := drv.Pending(ctx); err == nil {
		for _, env := range pending {
			if env.ReservedBy != "" {
				stats.Reserved++
			} else if env.AvailableAt.After(now) {
				stats.Delayed++
			} else {
				stats.Pending++
			}
		}
	}
	if failed, err := drv.Failed(ctx); err == nil {
		stats.Failed = len(failed)
	}
	return stats
}

// Driver returns the active Driver.
func (m *Manager) Driver() Driver {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.driver
}

// Fake enables test fake mode on Default (recording dispatched jobs without running them).
func Fake() *Manager {
	Default.EnableFake()
	return Default
}

func (m *Manager) EnableFake() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.fakeMode = true
	m.fakeDispatched = nil
}

// Dispatched returns envelopes recorded while in Fake mode.
func (m *Manager) Dispatched() []Envelope {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]Envelope, len(m.fakeDispatched))
	copy(out, m.fakeDispatched)
	return out
}

// PushedCount returns how many jobs of name (or all if name=="") were recorded in Fake mode.
func (m *Manager) PushedCount(name string) int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if name == "" {
		return len(m.fakeDispatched)
	}
	n := 0
	for _, e := range m.fakeDispatched {
		if e.Name == name {
			n++
		}
	}
	return n
}

func (m *Manager) resolveName(job any) string {
	rt := reflect.TypeOf(job)
	if rt == nil {
		return ""
	}
	if rt.Kind() == reflect.Pointer {
		rt = rt.Elem()
	}
	m.mu.RLock()
	name := m.typeNames[rt]
	m.mu.RUnlock()
	if name != "" {
		return name
	}
	// Check if registered directly by struct type name
	m.mu.RLock()
	_, exists := m.handlers[rt.Name()]
	m.mu.RUnlock()
	if exists {
		return rt.Name()
	}
	return ""
}

func newJobID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "job_" + hex.EncodeToString(b[:])
}

// -----------------------------------------------------------------------------
// Worker Pool (concurrent goroutines polling one or more queues)

type Worker struct {
	Manager      *Manager
	Queues       []string
	Concurrency  int
	PollInterval time.Duration
}

// Start runs concurrent worker goroutines until ctx is canceled.
//
// In a process started for a console command (lyn.InConsole) it only waits for ctx: a worker that main
// starts next to the web server must not take jobs while `queue:status` or `migrate` runs.
func (w *Worker) Start(ctx context.Context) {
	if lyn.InConsole() {
		log.Printf("lyn/queue: worker not started: this process runs %s", lyn.ConsoleArgs()[0])
		<-ctx.Done()
		return
	}
	w.run(ctx)
}

func (w *Worker) run(ctx context.Context) {
	mgr := w.Manager
	if mgr == nil {
		mgr = Default
	}
	queues := w.Queues
	if len(queues) == 0 {
		queues = []string{"default"}
	}
	conc := w.Concurrency
	if conc <= 0 {
		conc = 4
	}
	interval := w.PollInterval
	if interval <= 0 {
		interval = 100 * time.Millisecond
	}

	ctx = context.WithValue(ctx, workerCtxKey{}, true)
	var wg sync.WaitGroup
	for i := 0; i < conc; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			away := time.Duration(0) // how long to wait after an error of the queue itself: longer each time
			for ctx.Err() == nil {
				didWork, failed := false, false
				for _, q := range queues {
					didWork, failed = mgr.workOnce(ctx, q)
					if didWork || failed {
						break
					}
				}
				wait := interval
				if failed {
					away = min(max(2*away, interval), maxAway)
					wait = max(away, interval)
				} else {
					away = 0
				}
				if didWork {
					continue
				}
				select {
				case <-ctx.Done():
				case <-time.After(wait):
				}
			}
		}()
	}
	wg.Wait()
}

// maxAway is the longest pause between two questions to a queue that doesn't answer.
const maxAway = 5 * time.Second

type workerCtxKey struct{}

// storeAway is how long a worker waits for a database that is away when it notes how a job ended. A job whose end isn't
// noted runs again.
const storeAway = 30 * time.Second

// keepTrying runs store until it succeeds: in a worker for as long as storeAway, elsewhere (a request waits) once.
func keepTrying(ctx context.Context, store func() error) error {
	err := store()
	if ctx.Value(workerCtxKey{}) == nil {
		return err
	}
	end := time.Now().Add(storeAway)
	for wait := 50 * time.Millisecond; err != nil && !errors.Is(err, ErrReservationLost) && time.Now().Add(wait).Before(end); wait = min(2*wait, 2*time.Second) {
		select {
		case <-ctx.Done():
			return err
		case <-time.After(wait):
		}
		err = store()
	}
	return err
}

// workOnce processes one job for a Worker, reporting driver errors and recovering panics (e.g. from a
// driver or an OnExecute hook) so one bad job cannot take down the worker goroutine or the process.
// failed is true when the queue itself couldn't be read.
func (m *Manager) workOnce(ctx context.Context, q string) (didWork, failed bool) {
	defer func() {
		if r := recover(); r != nil {
			m.reportError(fmt.Errorf("queue: worker panic on queue %q: %v\n%s", q, r, debug.Stack()))
			didWork, failed = false, true
		}
	}()
	ok, err := m.ProcessNext(ctx, q)
	if failed = err != nil && !ok; failed && ctx.Err() == nil {
		m.reportError(fmt.Errorf("queue: pop from %q: %w", q, err))
	}
	return ok, failed
}

// -----------------------------------------------------------------------------
// SyncDriver & MemoryDriver

type SyncDriver struct{}

func NewSyncDriver() *SyncDriver                                   { return &SyncDriver{} }
func (*SyncDriver) Push(context.Context, Envelope) error           { return nil }
func (*SyncDriver) Pop(context.Context, string) (*Envelope, error) { return nil, nil }
func (*SyncDriver) Fail(context.Context, Envelope, error) error    { return nil }
func (*SyncDriver) Pending(context.Context) ([]Envelope, error)    { return nil, nil }
func (*SyncDriver) Failed(context.Context) ([]FailedJob, error)    { return nil, nil }
func (*SyncDriver) RetryFailed(context.Context, string) error      { return nil }

type MemoryDriver struct {
	mu      sync.Mutex
	pending []Envelope
	failed  []FailedJob
}

func NewMemoryDriver() *MemoryDriver { return &MemoryDriver{} }

func (d *MemoryDriver) PushUnique(_ context.Context, env Envelope) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if env.UniqueKey != "" {
		for _, existing := range d.pending {
			if existing.Queue == env.Queue && existing.UniqueKey == env.UniqueKey {
				return existing.ID, nil
			}
		}
	}
	d.pending = append(d.pending, env)
	return env.ID, nil
}

func (d *MemoryDriver) Push(ctx context.Context, env Envelope) error {
	_, err := d.PushUnique(ctx, env)
	return err
}

func (d *MemoryDriver) Pop(_ context.Context, queueName string) (*Envelope, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	now := time.Now()
	bestIdx := -1
	for i, env := range d.pending {
		if env.Queue != queueName || env.AvailableAt.After(now) {
			continue
		}
		if bestIdx == -1 ||
			env.Priority > d.pending[bestIdx].Priority ||
			(env.Priority == d.pending[bestIdx].Priority && env.AvailableAt.Before(d.pending[bestIdx].AvailableAt)) {
			bestIdx = i
		}
	}
	if bestIdx == -1 {
		return nil, nil
	}
	cp := d.pending[bestIdx]
	d.pending = append(d.pending[:bestIdx], d.pending[bestIdx+1:]...)
	return &cp, nil
}

func (d *MemoryDriver) Fail(_ context.Context, env Envelope, jobErr error) error {
	d.mu.Lock()
	d.failed = append(d.failed, FailedJob{
		Envelope: env,
		Error:    jobErr.Error(),
		FailedAt: time.Now(),
	})
	d.mu.Unlock()
	return nil
}

func (d *MemoryDriver) Pending(_ context.Context) ([]Envelope, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]Envelope, len(d.pending))
	copy(out, d.pending)
	return out, nil
}

func (d *MemoryDriver) Failed(_ context.Context) ([]FailedJob, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]FailedJob, len(d.failed))
	copy(out, d.failed)
	return out, nil
}

func (d *MemoryDriver) RetryFailed(_ context.Context, id string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	for i, fj := range d.failed {
		if fj.ID == id {
			env := fj.Envelope
			env.Attempts = 0
			env.AvailableAt = time.Now()
			d.failed = append(d.failed[:i], d.failed[i+1:]...)
			d.pending = append(d.pending, env)
			return nil
		}
	}
	return fmt.Errorf("failed job %q not found", id)
}

// FailedForgetter is implemented by drivers that can delete dead-lettered jobs (Memory and Database).
type FailedForgetter interface {
	// ForgetFailed deletes one failed job and reports whether it was there.
	ForgetFailed(ctx context.Context, id string) (bool, error)
	// FlushFailed deletes every failed job and returns how many there were.
	FlushFailed(ctx context.Context) (int, error)
}

// ForgetFailed deletes the failed job id from the driver's dead-letter list.
func (m *Manager) ForgetFailed(ctx context.Context, id string) (bool, error) {
	if f, ok := m.Driver().(FailedForgetter); ok {
		return f.ForgetFailed(ctx, id)
	}
	return false, errors.New("queue: this driver can't delete failed jobs")
}

// FlushFailed deletes every failed job of the driver and returns how many it deleted.
func (m *Manager) FlushFailed(ctx context.Context) (int, error) {
	if f, ok := m.Driver().(FailedForgetter); ok {
		return f.FlushFailed(ctx)
	}
	return 0, errors.New("queue: this driver can't delete failed jobs")
}

func (d *MemoryDriver) ForgetFailed(_ context.Context, id string) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for i, fj := range d.failed {
		if fj.ID == id {
			d.failed = append(d.failed[:i], d.failed[i+1:]...)
			return true, nil
		}
	}
	return false, nil
}

func (d *MemoryDriver) FlushFailed(context.Context) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := len(d.failed)
	d.failed = nil
	return n, nil
}
