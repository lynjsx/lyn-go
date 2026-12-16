package queue_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/src/cache"
	"github.com/lynjsx/lyn-go/src/db"
	"github.com/lynjsx/lyn-go/src/queue"
)

type relJob struct {
	N int `json:"n"`
}

func newDBManager(t *testing.T, name string) (*queue.Manager, *queue.DatabaseDriver, *queueStubDB) {
	t.Helper()
	conn, stub := openQueueStubConn(t, name)
	drv := queue.NewDatabaseDriver(conn)
	m := queue.NewManager(drv)
	var errs []error
	var mu sync.Mutex
	m.OnError = func(err error) { mu.Lock(); errs = append(errs, err); mu.Unlock() }
	return m, drv, stub
}

func (st *queueStubDB) jobRow(id string) map[string]any {
	st.mu.Lock()
	defer st.mu.Unlock()
	for _, r := range st.jobs {
		if fmt.Sprint(r["id"]) == id {
			return r
		}
	}
	return nil
}

// Finding 3: a panicking handler must not crash the worker nor lose the job (it is retried / dead-lettered).
func TestDBQueueHandlerPanicIsRecoveredAndJobKept(t *testing.T) {
	ctx := context.Background()
	m, drv, _ := newDBManager(t, "panic_kept")
	m.BaseBackoff = 10 * time.Second
	queue.RegisterOn(m, "boom", func(context.Context, relJob) error { panic("handler bug") })

	id, err := m.Dispatch(ctx, relJob{N: 1}, queue.WithMaxTries(2))
	if err != nil {
		t.Fatal(err)
	}
	ok, err := m.ProcessNext(ctx, "default")
	if !ok || !errors.Is(err, queue.ErrJobPanicked) || !strings.Contains(err.Error(), "handler bug") {
		t.Fatalf("expected recovered panic error, ok=%v err=%v", ok, err)
	}
	pending, _ := drv.Pending(ctx)
	if len(pending) != 1 || pending[0].ID != id || pending[0].Attempts != 1 || pending[0].ReservedBy != "" ||
		!pending[0].AvailableAt.After(time.Now()) {
		t.Fatalf("expected job released for retry with backoff, got %+v", pending)
	}

	// Final attempt: dead-lettered with the panic message, not lost.
	dead, _ := m.Dispatch(ctx, relJob{N: 2}, queue.WithMaxTries(1), queue.OnQueue("q2"))
	if ok, err := m.ProcessNext(ctx, "q2"); !ok || !errors.Is(err, queue.ErrJobPanicked) {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	failed, _ := drv.Failed(ctx)
	if len(failed) != 1 || failed[0].ID != dead || !strings.Contains(failed[0].Error, "panicked") {
		t.Fatalf("expected dead-lettered panicking job, got %+v", failed)
	}
}

// Finding 3: the job row survives while the handler runs and is only deleted on success.
func TestDBQueueJobDeletedOnlyAfterSuccess(t *testing.T) {
	ctx := context.Background()
	m, drv, _ := newDBManager(t, "ack_after_success")
	started := make(chan struct{})
	release := make(chan struct{})
	queue.RegisterOn(m, "slow", func(context.Context, relJob) error {
		close(started)
		<-release
		return nil
	})
	id, _ := m.Dispatch(ctx, relJob{N: 1})
	done := make(chan error, 1)
	go func() { _, err := m.ProcessNext(ctx, "default"); done <- err }()
	<-started

	pending, _ := drv.Pending(ctx)
	if len(pending) != 1 || pending[0].ID != id || pending[0].ReservedBy == "" || pending[0].ReservedAt.IsZero() {
		t.Fatalf("running job must stay stored and reserved, got %+v", pending)
	}
	if st := m.Stats(ctx); st.Reserved != 1 || st.Pending != 0 {
		t.Fatalf("unexpected stats while running: %+v", st)
	}
	if env, err := drv.Pop(ctx, "default"); env != nil || err != nil {
		t.Fatalf("reserved job must not be claimable by another worker: %+v %v", env, err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if pending, _ := drv.Pending(ctx); len(pending) != 0 {
		t.Fatalf("expected job deleted after success, got %+v", pending)
	}
}

// Finding 3: a job whose worker died is reclaimed after the visibility timeout; crashed attempts count.
func TestDBQueueExpiredReservationIsReclaimed(t *testing.T) {
	ctx := context.Background()
	m, drv, stub := newDBManager(t, "reclaim")
	var runs atomic.Int32
	queue.RegisterOn(m, "j", func(context.Context, relJob) error { runs.Add(1); return nil })
	id, _ := m.Dispatch(ctx, relJob{N: 1}, queue.WithMaxTries(2))

	crash := func() {
		env, err := drv.Pop(ctx, "default") // worker claims, then "crashes" (never acks)
		if err != nil || env == nil {
			t.Fatalf("claim failed: %v %v", env, err)
		}
		if env, _ := drv.Pop(ctx, "default"); env != nil {
			t.Fatal("fresh reservation must not be reclaimable")
		}
		stub.mu.Lock()
		stub.jobRow2(id)["reserved_at"] = time.Now().Add(-time.Hour).Unix()
		stub.mu.Unlock()
	}
	crash()
	if ok, err := m.ProcessNext(ctx, "default"); !ok || err != nil || runs.Load() != 1 {
		t.Fatalf("expected reclaimed job to run: ok=%v err=%v runs=%d", ok, err, runs.Load())
	}

	// A job that crashed its worker on every try is dead-lettered instead of running forever.
	id, _ = m.Dispatch(ctx, relJob{N: 2}, queue.WithMaxTries(2))
	crash()
	crash()
	ok, err := m.ProcessNext(ctx, "default")
	if !ok || !errors.Is(err, queue.ErrMaxAttemptsExceeded) || runs.Load() != 1 {
		t.Fatalf("expected max-attempts dead-letter without running: ok=%v err=%v runs=%d", ok, err, runs.Load())
	}
	failed, _ := drv.Failed(ctx)
	if len(failed) != 1 || failed[0].ID != id {
		t.Fatalf("unexpected failed: %+v", failed)
	}
}

func (st *queueStubDB) jobRow2(id string) map[string]any {
	for _, r := range st.jobs {
		if fmt.Sprint(r["id"]) == id {
			return r
		}
	}
	return nil
}

// Finding 4: if another worker wins the race between SELECT and UPDATE, Pop must not return that job.
func TestDBQueueClaimIsAtomic(t *testing.T) {
	ctx := context.Background()
	conn, stub := openQueueStubConn(t, "claim_atomic")
	drv := queue.NewDatabaseDriver(conn)
	now := time.Now()
	for i, id := range []string{"a", "b"} {
		_ = drv.Push(ctx, queue.Envelope{ID: id, Name: "j", Queue: "default", Payload: json.RawMessage(`{}`), MaxTries: 3,
			AvailableAt: now.Add(time.Duration(i-5) * time.Second), CreatedAt: now})
	}
	stolen := false
	stub.onClaim = func(st *queueStubDB) {
		if !stolen {
			stolen = true
			r := st.jobRow2("a")
			r["reserved_at"], r["reserved_by"] = time.Now().Unix(), "other-worker"
		}
	}
	env, err := drv.Pop(ctx, "default")
	if err != nil || env == nil || env.ID != "b" {
		t.Fatalf("expected to skip the job claimed by another worker and get b, got %+v %v", env, err)
	}
	if r := stub.jobRow("a"); r["reserved_by"] != "other-worker" {
		t.Fatalf("other worker's reservation was overwritten: %+v", r)
	}

	// A candidate whose attempts changed (released for a backoff retry meanwhile) is not claimed either;
	// when every candidate is lost in every round, Pop reports an empty queue.
	_ = drv.Push(ctx, queue.Envelope{ID: "c", Name: "j", Queue: "default", Payload: json.RawMessage(`{}`), MaxTries: 3,
		AvailableAt: now.Add(-time.Second), CreatedAt: now})
	stub.onClaim = func(st *queueStubDB) {
		r := st.jobRow2("c")
		n, _ := r["attempts"].(int64)
		r["attempts"] = n + 1
	}
	if env, err := drv.Pop(ctx, "default"); env != nil || err != nil {
		t.Fatalf("expected no claim, got %+v %v", env, err)
	}
	stub.onClaim = nil

	// RowsAffected error is surfaced.
	stub.rowsAffErr = true
	if _, err := drv.Pop(ctx, "default"); err == nil {
		t.Fatal("expected RowsAffected error")
	}
	stub.rowsAffErr = false
}

// Finding 4: many concurrent workers never run the same job twice.
func TestDBQueueConcurrentWorkersClaimEachJobOnce(t *testing.T) {
	ctx := context.Background()
	m, _, _ := newDBManager(t, "concurrent_claim")
	var mu sync.Mutex
	seen := map[int]int{}
	queue.RegisterOn(m, "j", func(_ context.Context, j relJob) error {
		mu.Lock()
		seen[j.N]++
		mu.Unlock()
		return nil
	})
	const jobs = 60
	for i := 0; i < jobs; i++ {
		if _, err := m.Dispatch(ctx, relJob{N: i}); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	for w := 0; w < 8; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			idle := 0
			for idle < 3 {
				if ok, _ := m.ProcessNext(ctx, "default"); !ok {
					idle++
				}
			}
		}()
	}
	wg.Wait()
	if len(seen) != jobs {
		t.Fatalf("expected %d jobs processed, got %d", jobs, len(seen))
	}
	for n, c := range seen {
		if c != 1 {
			t.Fatalf("job %d ran %d times", n, c)
		}
	}
}

// Finding 20: DB PushUnique is race-free (unique index) and RetryFailed keeps MaxTries/Priority/UniqueKey.
func TestDBQueueUniqueIndexAndRetryFailedKeepsFields(t *testing.T) {
	ctx := context.Background()
	conn, stub := openQueueStubConn(t, "unique_retry")
	drv := queue.NewDatabaseDriver(conn)
	base := queue.Envelope{Name: "j", Queue: "default", Payload: json.RawMessage(`{}`), MaxTries: 5, Priority: 7,
		UniqueKey: "inv:1", AvailableAt: time.Now(), CreatedAt: time.Now()}

	var wg sync.WaitGroup
	ids := make([]string, 12)
	for i := range ids {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			e := base
			e.ID = fmt.Sprintf("u%d", i)
			ids[i], _ = drv.PushUnique(ctx, e)
		}(i)
	}
	wg.Wait()
	for _, id := range ids {
		if id != ids[0] || id == "" {
			t.Fatalf("concurrent PushUnique returned different IDs: %v", ids)
		}
	}
	if p, _ := drv.Pending(ctx); len(p) != 1 {
		t.Fatalf("expected exactly one stored job, got %d", len(p))
	}
	if !stub.uniqueIdx {
		t.Fatal("expected unique index on (queue, unique_key)")
	}
	// Jobs without a unique key are stored with NULL (not "") so they never collide.
	for i := 0; i < 2; i++ {
		if err := drv.Push(ctx, queue.Envelope{ID: fmt.Sprintf("plain%d", i), Name: "j", Queue: "default", AvailableAt: time.Now(), CreatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	if r := stub.jobRow("plain0"); r["unique_key"] != nil {
		t.Fatalf("expected NULL unique_key, got %#v", r["unique_key"])
	}

	env, _ := drv.Pop(ctx, "default")
	if env == nil || env.ID != ids[0] {
		t.Fatalf("expected unique job popped first (priority 7), got %+v", env)
	}
	env.Attempts = 5
	if err := drv.Fail(ctx, *env, errors.New("gave up")); err != nil {
		t.Fatal(err)
	}
	if err := drv.RetryFailed(ctx, env.ID); err != nil {
		t.Fatal(err)
	}
	p, _ := drv.Pending(ctx)
	var got *queue.Envelope
	for i := range p {
		if p[i].ID == env.ID {
			got = &p[i]
		}
	}
	if got == nil || got.MaxTries != 5 || got.Priority != 7 || got.UniqueKey != "inv:1" || got.Attempts != 0 || got.ReservedBy != "" {
		t.Fatalf("RetryFailed must keep MaxTries/Priority/UniqueKey, got %+v", got)
	}

	// Retrying a failed job whose unique key is already queued just drops the failed record.
	dup := base
	dup.ID = "dup-failed"
	if err := drv.Fail(ctx, dup, errors.New("x")); err != nil {
		t.Fatal(err)
	}
	if err := drv.RetryFailed(ctx, "dup-failed"); err != nil {
		t.Fatal(err)
	}
	if f, _ := drv.Failed(ctx); len(f) != 0 {
		t.Fatalf("expected failed record removed, got %+v", f)
	}
	if p, _ := drv.Pending(ctx); len(p) != 3 {
		t.Fatalf("expected no duplicate job, got %d", len(p))
	}

	// Legacy failed rows (no max_tries recorded) get MaxTries 3.
	stub.mu.Lock()
	stub.failed = append(stub.failed, map[string]any{"id": "legacy", "name": "j", "queue": "default", "payload": "{}", "error": "e", "failed_at": int64(1)})
	stub.mu.Unlock()
	if err := drv.RetryFailed(ctx, "legacy"); err != nil {
		t.Fatal(err)
	}
	if r := stub.jobRow("legacy"); r == nil || r["max_tries"] != int64(3) {
		t.Fatalf("expected legacy retry with max_tries 3, got %+v", r)
	}
}

// Finding 20 (+ unique race): the insert loses against a concurrent insert -> existing ID returned.
func TestDBQueuePushUniqueInsertRace(t *testing.T) {
	ctx := context.Background()
	conn, stub := openQueueStubConn(t, "unique_race")
	drv := queue.NewDatabaseDriver(conn)
	if _, err := drv.Pending(ctx); err != nil { // run schema setup
		t.Fatal(err)
	}
	env := queue.Envelope{ID: "mine", Name: "j", Queue: "default", UniqueKey: "k", AvailableAt: time.Now(), CreatedAt: time.Now()}
	// Insert fails and no competing row exists: the insert error is returned.
	stub.mu.Lock()
	stub.insertErr = errors.New("disk full")
	stub.mu.Unlock()
	if _, err := drv.PushUnique(ctx, env); err == nil {
		t.Fatal("expected insert error when no competing row exists")
	}
	if err := drv.Push(ctx, queue.Envelope{ID: "nokey"}); err == nil {
		t.Fatal("expected insert error for a job without unique key")
	}
	stub.mu.Lock()
	stub.insertErr = nil
	stub.mu.Unlock()
	// A concurrent dispatcher inserts the same key between our lookup and our insert: the unique index
	// rejects our row and the winner's ID is returned.
	raced := false
	stub.onInsert = func(st *queueStubDB) {
		if !raced {
			raced = true
			st.jobs = append(st.jobs, map[string]any{"id": "winner", "queue": "default", "unique_key": "k"})
		}
	}
	if id, err := drv.PushUnique(ctx, env); err != nil || id != "winner" {
		t.Fatalf("expected the concurrent winner's ID, got %q %v", id, err)
	}
}

// Finding 9: retry backoff never overflows into a negative/hot-loop delay.
func TestRetryBackoffIsCappedForHighAttempts(t *testing.T) {
	ctx := context.Background()
	mem := queue.NewMemoryDriver()
	m := queue.NewManager(mem)
	queue.RegisterOn(m, "j", func(context.Context, relJob) error { return errors.New("always") })
	for _, attempts := range []int{34, 35, 64, 1 << 20} {
		raw, _ := json.Marshal(relJob{})
		_ = mem.Push(ctx, queue.Envelope{ID: fmt.Sprint("b", attempts), Name: "j", Queue: "default", Payload: raw,
			Attempts: attempts, MaxTries: attempts + 10, AvailableAt: time.Now().Add(-time.Second)})
		before := time.Now()
		if ok, _ := m.ProcessNext(ctx, "default"); !ok {
			t.Fatal("expected job processed")
		}
		p, _ := mem.Pending(ctx)
		delay := p[len(p)-1].AvailableAt.Sub(before)
		if delay < 29*time.Minute || delay > time.Hour+time.Second {
			t.Fatalf("attempt %d: backoff %v outside [30m, 1h]", attempts+1, delay)
		}
		_, _ = mem.Pop(ctx, "default")
	}
}

// Finding 20: overflow payloads live as long as the job and are inlined into the dead-letter record.
func TestOverflowPayloadLifetime(t *testing.T) {
	ctx := context.Background()
	rec := &ttlRecorder{Store: cache.NewMemoryStore()}
	m := queue.NewManager(queue.NewMemoryDriver())
	m.OverflowCache = rec
	m.OverflowThreshold = 8
	fail := true
	queue.RegisterOn(m, "big", func(_ context.Context, j bigJob) error {
		if fail {
			return errors.New("nope")
		}
		if len(j.Body) != 100 {
			return errors.New("payload lost")
		}
		return nil
	})
	body := strings.Repeat("x", 100)
	if _, err := m.Dispatch(ctx, bigJob{Body: body}, queue.WithDelay(72*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if rec.last < 72*time.Hour+7*24*time.Hour {
		t.Fatalf("overflow TTL %v shorter than the job's lifetime", rec.last)
	}

	id, _ := m.Dispatch(ctx, bigJob{Body: body}, queue.WithMaxTries(1), queue.OnQueue("dl"))
	if ok, _ := m.ProcessNext(ctx, "dl"); !ok {
		t.Fatal("expected processed")
	}
	failed, _ := m.Driver().Failed(ctx)
	if len(failed) != 1 || failed[0].OverflowKey != "" || !strings.Contains(string(failed[0].Payload), body) {
		t.Fatalf("expected dead-letter payload inlined, got %+v", failed)
	}
	if _, err := rec.Get(ctx, "lyn:queue:overflow:"+id); err == nil {
		t.Fatal("expected overflow entry removed after inlining")
	}
	_ = rec.Flush(ctx) // even if the cache is wiped, the retried job still has its payload
	fail = false
	if err := m.Driver().RetryFailed(ctx, id); err != nil {
		t.Fatal(err)
	}
	if ok, err := m.ProcessNext(ctx, "dl"); !ok || err != nil {
		t.Fatalf("retried job failed: %v", err)
	}

	// Deduplicated or failed dispatches do not leave orphaned overflow entries.
	m2 := queue.NewManager(queue.NewMemoryDriver())
	m2.OverflowCache, m2.OverflowThreshold = rec, 8
	queue.RegisterOn(m2, "big", func(context.Context, bigJob) error { return nil })
	first, _ := m2.Dispatch(ctx, bigJob{Body: body}, queue.WithUniqueKey("u"))
	second, _ := m2.Dispatch(ctx, bigJob{Body: body}, queue.WithUniqueKey("u"))
	if first != second {
		t.Fatal("expected dedupe")
	}
	if _, err := rec.Get(ctx, "lyn:queue:overflow:"+first); err != nil {
		t.Fatal("original overflow entry must remain")
	}
	if rec.deletes == 0 {
		t.Fatal("expected orphaned overflow entry deleted")
	}
	m3 := queue.NewManager(&errDriver{pushErr: errors.New("db down")})
	m3.OverflowCache, m3.OverflowThreshold = rec, 8
	queue.RegisterOn(m3, "big", func(context.Context, bigJob) error { return nil })
	before := rec.deletes
	if _, err := m3.Dispatch(ctx, bigJob{Body: body}); err == nil || rec.deletes != before+1 {
		t.Fatalf("expected push error and overflow cleanup, err=%v", err)
	}
}

type bigJob struct {
	Body string `json:"body"`
}

type ttlRecorder struct {
	cache.Store
	last    time.Duration
	deletes int
}

func (r *ttlRecorder) Put(ctx context.Context, k string, v []byte, ttl time.Duration) error {
	r.last = ttl
	return r.Store.Put(ctx, k, v, ttl)
}

func (r *ttlRecorder) Delete(ctx context.Context, k string) error {
	r.deletes++
	return r.Store.Delete(ctx, k)
}

// errDriver is a Driver whose writes fail, for the Manager's error-reporting paths.
type errDriver struct {
	queue.MemoryDriver
	pushErr error
	failErr error
}

func (d *errDriver) Push(ctx context.Context, env queue.Envelope) error {
	if d.pushErr != nil {
		return d.pushErr
	}
	return d.MemoryDriver.Push(ctx, env)
}

func (d *errDriver) PushUnique(ctx context.Context, env queue.Envelope) (string, error) {
	return env.ID, d.Push(ctx, env)
}

func (d *errDriver) Fail(ctx context.Context, env queue.Envelope, err error) error {
	if d.failErr != nil {
		return d.failErr
	}
	return d.MemoryDriver.Fail(ctx, env, err)
}

// Push / Fail errors during ProcessNext are returned and reported instead of discarded.
func TestProcessNextReportsRequeueAndDeadLetterErrors(t *testing.T) {
	ctx := context.Background()
	drv := &errDriver{failErr: errors.New("fail down")}
	m := queue.NewManager(drv)
	var reported []error
	m.OnError = func(err error) { reported = append(reported, err) }
	queue.RegisterOn(m, "j", func(context.Context, relJob) error { return errors.New("job err") })

	_, _ = m.Dispatch(ctx, relJob{}, queue.WithMaxTries(3))
	drv.pushErr = errors.New("push down")
	ok, err := m.ProcessNext(ctx, "default")
	if !ok || err == nil || !strings.Contains(err.Error(), "push down") || !strings.Contains(err.Error(), "job err") {
		t.Fatalf("expected joined re-enqueue error, got %v", err)
	}
	drv.pushErr = nil
	_ = drv.MemoryDriver.Push(ctx, queue.Envelope{ID: "x", Name: "j", Queue: "default", Payload: json.RawMessage(`{}`), MaxTries: 1})
	ok, err = m.ProcessNext(ctx, "default")
	if !ok || err == nil || !strings.Contains(err.Error(), "fail down") {
		t.Fatalf("expected joined dead-letter error, got %v", err)
	}
	if len(reported) != 2 {
		t.Fatalf("expected 2 reported errors, got %v", reported)
	}
}

// fakeReserving is a scriptable ReservingDriver for Manager paths.
type fakeReserving struct {
	queue.MemoryDriver
	timeout              time.Duration
	ackErr, releaseErr   error
	extendErr            error
	extends, releases    atomic.Int32
	acks                 atomic.Int32
	lastReleaseAvailable time.Time
}

func (f *fakeReserving) Ack(context.Context, queue.Envelope) error { f.acks.Add(1); return f.ackErr }
func (f *fakeReserving) Release(_ context.Context, env queue.Envelope) error {
	f.releases.Add(1)
	f.lastReleaseAvailable = env.AvailableAt
	return f.releaseErr
}
func (f *fakeReserving) Extend(context.Context, queue.Envelope) error {
	f.extends.Add(1)
	return f.extendErr
}
func (f *fakeReserving) ReservationTimeout() time.Duration { return f.timeout }

func TestManagerWithReservingDriverHeartbeatAckRelease(t *testing.T) {
	ctx := context.Background()
	f := &fakeReserving{timeout: 15 * time.Millisecond, extendErr: errors.New("lost")}
	m := queue.NewManager(f)
	var reported atomic.Int32
	m.OnError = func(error) { reported.Add(1) }
	fail := false
	queue.RegisterOn(m, "j", func(context.Context, relJob) error {
		time.Sleep(60 * time.Millisecond)
		if fail {
			return errors.New("job err")
		}
		return nil
	})
	_, _ = m.Dispatch(ctx, relJob{})
	if ok, err := m.ProcessNext(ctx, "default"); !ok || err != nil {
		t.Fatal(err)
	}
	if f.extends.Load() == 0 || f.acks.Load() != 1 || reported.Load() == 0 {
		t.Fatalf("expected heartbeat extends, ack and reported extend error: ext=%d acks=%d rep=%d", f.extends.Load(), f.acks.Load(), reported.Load())
	}

	// Ack error is returned.
	f.ackErr, f.timeout = errors.New("ack down"), 0
	_, _ = m.Dispatch(ctx, relJob{})
	if _, err := m.ProcessNext(ctx, "default"); err == nil || !strings.Contains(err.Error(), "ack down") {
		t.Fatalf("expected ack error, got %v", err)
	}
	// Retry goes through Release (not Push); release error is joined.
	f.ackErr, fail = nil, true
	f.releaseErr = errors.New("release down")
	_, _ = m.Dispatch(ctx, relJob{}, queue.WithMaxTries(3))
	if _, err := m.ProcessNext(ctx, "default"); err == nil || !strings.Contains(err.Error(), "release down") {
		t.Fatalf("expected release error, got %v", err)
	}
	if f.releases.Load() != 1 || !f.lastReleaseAvailable.After(time.Now()) {
		t.Fatalf("expected one Release with backoff, got %d", f.releases.Load())
	}

	// Heartbeat stops when ctx is cancelled.
	f.releaseErr, fail = nil, false
	f.timeout = 30 * time.Millisecond
	cctx, cancel := context.WithCancel(ctx)
	queue.RegisterOn(m, "cancel", func(context.Context, relJob) error { cancel(); time.Sleep(30 * time.Millisecond); return nil })
	_, _ = m.Dispatch(ctx, relJob{}, queue.OnQueue("c"))
	_, _ = m.ProcessNext(cctx, "c")
}

type panicDriver struct{ queue.MemoryDriver }

func (*panicDriver) Pop(context.Context, string) (*queue.Envelope, error) { panic("driver bug") }

type popErrDriver struct{ queue.MemoryDriver }

func (*popErrDriver) Pop(context.Context, string) (*queue.Envelope, error) {
	return nil, errors.New("pop down")
}

// Finding 22-style: a Worker survives panics outside handlers and reports driver errors.
func TestWorkerRecoversPanicsAndReportsPopErrors(t *testing.T) {
	for _, drv := range []queue.Driver{&panicDriver{}, &popErrDriver{}} {
		m := queue.NewManager(drv)
		got := make(chan error, 10)
		m.OnError = func(err error) {
			select {
			case got <- err:
			default:
			}
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			(&queue.Worker{Manager: m, Concurrency: 1, PollInterval: time.Millisecond}).Start(ctx)
			close(done)
		}()
		select {
		case err := <-got:
			if !strings.Contains(err.Error(), "driver bug") && !strings.Contains(err.Error(), "pop down") {
				t.Fatalf("unexpected error %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("expected reported error")
		}
		cancel()
		<-done
	}
	// Default OnError logs (must not panic).
	m := queue.NewManager(&popErrDriver{})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Millisecond)
	defer cancel()
	(&queue.Worker{Manager: m, Concurrency: 1, PollInterval: time.Millisecond}).Start(ctx)
}

// Schema upgrade: tables created by older versions get the new columns on every dialect.
func TestDBQueueSchemaUpgradeAllDialects(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		dialect db.Dialect
		alter   string
		index   string
	}{
		{db.DialectSQLite, `ALTER TABLE "_lyn_jobs" ADD COLUMN "reserved_at" INTEGER NULL`, `CREATE UNIQUE INDEX IF NOT EXISTS`},
		{db.DialectPostgres, `ALTER TABLE "_lyn_jobs" ADD COLUMN IF NOT EXISTS "reserved_by" VARCHAR(255) NULL`, `WHERE "unique_key" IS NOT NULL`},
		{db.DialectMySQL, "ALTER TABLE `_lyn_failed_jobs` ADD COLUMN `max_tries` BIGINT NULL", "CREATE UNIQUE INDEX `_lyn_jobs_queue_unique_key`"},
		{db.DialectSQLServer, `ALTER TABLE [_lyn_jobs] ADD [reserved_by] NVARCHAR(255) NULL`, `IF NOT EXISTS (SELECT 1 FROM sys.indexes`},
	}
	for _, tc := range cases {
		t.Run(string(tc.dialect), func(t *testing.T) {
			conn, stub := openQueueStubConn(t, "upgrade_"+string(tc.dialect))
			conn.Dialect = tc.dialect
			for _, c := range []string{"_lyn_jobs.reserved_at", "_lyn_jobs.reserved_by", "_lyn_failed_jobs.priority",
				"_lyn_failed_jobs.unique_key", "_lyn_failed_jobs.attempts", "_lyn_failed_jobs.max_tries"} {
				stub.missingCols[c] = true
			}
			stub.jobs = []map[string]any{{"id": "old", "name": "j", "queue": "default", "payload": "{}", "unique_key": "",
				"attempts": int64(0), "max_tries": int64(3), "available_at": int64(1), "created_at": int64(1), "priority": int64(0)}}
			drv := queue.NewDatabaseDriver(conn)
			env, err := drv.Pop(ctx, "default")
			if err != nil || env == nil || env.ID != "old" {
				t.Fatalf("expected legacy job claimable after upgrade, got %+v %v", env, err)
			}
			if len(stub.missingCols) != 0 {
				t.Fatalf("columns not added: %v", stub.missingCols)
			}
			all := strings.Join(stub.statements(), "\n")
			if !strings.Contains(all, tc.alter) || !strings.Contains(all, tc.index) {
				t.Fatalf("missing expected DDL %q / %q in:\n%s", tc.alter, tc.index, all)
			}
			if r := stub.jobRow("old"); r["unique_key"] != nil {
				t.Fatalf("legacy empty unique_key not normalised to NULL: %#v", r["unique_key"])
			}
			if err := drv.Ack(ctx, *env); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestDBQueueSchemaErrorBranches(t *testing.T) {
	ctx := context.Background()
	env := queue.Envelope{ID: "e", Name: "j", Queue: "default", ReservedBy: "tok"}
	calls := map[string]func(d *queue.DatabaseDriver) error{
		"push":    func(d *queue.DatabaseDriver) error { return d.Push(ctx, queue.Envelope{ID: "x"}) },
		"pop":     func(d *queue.DatabaseDriver) error { _, err := d.Pop(ctx, "default"); return err },
		"ack":     func(d *queue.DatabaseDriver) error { return d.Ack(ctx, env) },
		"release": func(d *queue.DatabaseDriver) error { return d.Release(ctx, env) },
		"extend":  func(d *queue.DatabaseDriver) error { return d.Extend(ctx, env) },
		"fail":    func(d *queue.DatabaseDriver) error { return d.Fail(ctx, env, errors.New("x")) },
		"pending": func(d *queue.DatabaseDriver) error { _, err := d.Pending(ctx); return err },
		"failed":  func(d *queue.DatabaseDriver) error { _, err := d.Failed(ctx); return err },
		"retry":   func(d *queue.DatabaseDriver) error { return d.RetryFailed(ctx, "x") },
	}
	for _, tbl := range []string{"_lyn_jobs", "_lyn_failed_jobs"} {
		for name, call := range calls {
			conn, stub := openQueueStubConn(t, "schemaerr_"+tbl+name)
			stub.createErrFor = tbl
			if err := call(queue.NewDatabaseDriver(conn)); err == nil {
				t.Fatalf("%s/%s: expected schema error", tbl, name)
			}
		}
	}

	// ALTER fails and column still missing -> error; ALTER fails but a concurrent migrator added it -> ok.
	conn, stub := openQueueStubConn(t, "alter_err")
	stub.missingCols["_lyn_jobs.reserved_at"] = true
	stub.alterErr = errors.New("alter denied")
	if _, err := queue.NewDatabaseDriver(conn).Pending(ctx); err == nil || !strings.Contains(err.Error(), "alter denied") {
		t.Fatalf("expected alter error, got %v", err)
	}
	stub.alterRaced = true
	if _, err := queue.NewDatabaseDriver(conn).Pending(ctx); err != nil {
		t.Fatalf("expected concurrent ALTER to be tolerated, got %v", err)
	}
	// PRAGMA table_info failure counts as "missing" and the ALTER is attempted.
	conn, stub = openQueueStubConn(t, "pragma_err")
	stub.pragmaErr = errors.New("pragma denied")
	if _, err := queue.NewDatabaseDriver(conn).Pending(ctx); err != nil || !strings.Contains(strings.Join(stub.statements(), "\n"), "ALTER TABLE") {
		t.Fatalf("expected ALTER after PRAGMA failure, err=%v", err)
	}

	// Unique index problems are non-fatal (logged): normalise UPDATE error, index error, MySQL info error / existing.
	for i, mutate := range []func(*queueStubDB, *db.Connection){
		func(st *queueStubDB, _ *db.Connection) { st.updateErr = errors.New("update denied") },
		func(st *queueStubDB, _ *db.Connection) { st.indexErr = errors.New("duplicate keys") },
		func(st *queueStubDB, c *db.Connection) {
			c.Dialect = db.DialectMySQL
			st.infoErr = errors.New("no info schema")
		},
		func(st *queueStubDB, c *db.Connection) { c.Dialect = db.DialectMySQL; st.mysqlIdxCount = 1 },
	} {
		conn, stub := openQueueStubConn(t, fmt.Sprint("idx_err_", i))
		mutate(stub, conn)
		if _, err := queue.NewDatabaseDriver(conn).Pending(ctx); err != nil {
			t.Fatalf("case %d: unique index failure must not be fatal: %v", i, err)
		}
		if stub.uniqueIdx {
			t.Fatalf("case %d: index should not have been created", i)
		}
	}
}

func TestDBQueueReservationErrorBranches(t *testing.T) {
	ctx := context.Background()
	conn, stub := openQueueStubConn(t, "reservation_errs")
	drv := queue.NewDatabaseDriver(conn)
	drv.VisibilityTimeout = time.Minute
	if drv.ReservationTimeout() != time.Minute || queue.NewDatabaseDriver(conn).ReservationTimeout() != 5*time.Minute {
		t.Fatal("unexpected ReservationTimeout")
	}
	_ = drv.Push(ctx, queue.Envelope{ID: "r1", Name: "j", Queue: "default", MaxTries: 3, AvailableAt: time.Now().Add(-time.Second), CreatedAt: time.Now()})
	env, err := drv.Pop(ctx, "default")
	if err != nil || env == nil {
		t.Fatal(err)
	}
	if err := drv.Extend(ctx, *env); err != nil {
		t.Fatal(err)
	}
	stale := *env
	stale.ReservedBy = "someone-else"
	for name, err := range map[string]error{
		"extend":  drv.Extend(ctx, stale),
		"release": drv.Release(ctx, stale),
		"fail":    drv.Fail(ctx, stale, errors.New("x")),
	} {
		if !errors.Is(err, queue.ErrReservationLost) {
			t.Fatalf("%s: expected ErrReservationLost, got %v", name, err)
		}
	}
	stub.updateErr = errors.New("update down")
	if err := drv.Release(ctx, *env); err == nil {
		t.Fatal("expected update error")
	}
	stub.updateErr = nil
	stub.rowsAffErr = true
	if err := drv.Extend(ctx, *env); err == nil {
		t.Fatal("expected RowsAffected error")
	}
	if err := drv.RetryFailed(ctx, "nope"); err == nil {
		t.Fatal("expected not found")
	}
	stub.rowsAffErr = false
	// Release of an unreserved envelope pushes it as a new job.
	if err := drv.Release(ctx, queue.Envelope{ID: "fresh", Name: "j", Queue: "default", AvailableAt: time.Now(), CreatedAt: time.Now()}); err != nil || stub.jobRow("fresh") == nil {
		t.Fatalf("expected push, err=%v", err)
	}
	// Fail without a reservation: delete error surfaces.
	stub.failNextDel = true
	if err := drv.Fail(ctx, queue.Envelope{ID: "fresh"}, errors.New("x")); err == nil {
		t.Fatal("expected delete error")
	}
	// Release with a valid reservation clears it.
	env.Attempts, env.AvailableAt = 1, time.Now().Add(time.Hour)
	if err := drv.Release(ctx, *env); err != nil {
		t.Fatal(err)
	}
	if r := stub.jobRow("r1"); r["reserved_by"] != nil || r["reserved_at"] != nil || r["attempts"] != int64(1) {
		t.Fatalf("release did not clear reservation: %+v", r)
	}

	// RetryFailed branches inside the transaction.
	_ = drv.Fail(ctx, queue.Envelope{ID: "f1", Name: "j", Queue: "default", UniqueKey: "uk"}, errors.New("x"))
	stub.failedDelNoop = true
	if err := drv.RetryFailed(ctx, "f1"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("expected concurrent-retry not found, got %v", err)
	}
	stub.failedDelNoop = false
	stub.deleteErr = errors.New("del down")
	if err := drv.RetryFailed(ctx, "f1"); err == nil {
		t.Fatal("expected delete error")
	}
	stub.deleteErr = nil
	stub.rowsAffErr = true
	if err := drv.RetryFailed(ctx, "f1"); err == nil {
		t.Fatal("expected RowsAffected error")
	}
	stub.rowsAffErr = false
	_ = drv.Fail(ctx, queue.Envelope{ID: "f1", Name: "j", Queue: "default", UniqueKey: "uk"}, errors.New("x"))
	stub.mu.Lock()
	stub.queryErrAfterN, stub.queryErrLater = 1, errors.New("lookup down") // First() succeeds, unique lookup in tx fails
	stub.mu.Unlock()
	if err := drv.RetryFailed(ctx, "f1"); err == nil || !strings.Contains(err.Error(), "lookup down") {
		t.Fatalf("expected unique lookup error, got %v", err)
	}
}

// F2-65 (found on a real MariaDB): MySQL reports changed rows, so a heartbeat in the same second as the claim
// matched the row but "affected" 0 rows and was misreported as ErrReservationLost.
func TestDBQueueExtendWithChangedRowsSemantics(t *testing.T) {
	ctx := context.Background()
	conn, stub := openQueueStubConn(t, "extend_changed_rows")
	conn.Dialect = db.DialectMySQL
	drv := queue.NewDatabaseDriver(conn)
	now := time.Now().Add(-time.Second)
	if err := drv.Push(ctx, queue.Envelope{ID: "hb", Name: "j", Queue: "default", MaxTries: 3, AvailableAt: now, CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	env, err := drv.Pop(ctx, "default")
	if err != nil || env == nil {
		t.Fatalf("pop = %v, %v", env, err)
	}
	stub.mu.Lock()
	stub.unchanged = true // the heartbeat lands in the claim's second: matched, 0 rows "affected"
	stub.mu.Unlock()
	if err := drv.Extend(ctx, *env); err != nil { // ...but the job is still ours
		t.Fatalf("same-second heartbeat: %v", err)
	}
	stale := *env
	stale.ReservedBy = "other"
	if err := drv.Extend(ctx, stale); !errors.Is(err, queue.ErrReservationLost) {
		t.Fatalf("stale heartbeat = %v, want ErrReservationLost", err)
	}
	stub.mu.Lock()
	stub.queryErrAfterN, stub.queryErrLater = 0, errors.New("lookup down")
	stub.mu.Unlock()
	if err := drv.Extend(ctx, *env); err == nil || !strings.Contains(err.Error(), "lookup down") {
		t.Fatalf("expected ownership lookup error, got %v", err)
	}
	stub.updateErr = errors.New("update down")
	if err := drv.Extend(ctx, *env); err == nil {
		t.Fatal("expected update error from Extend")
	}
	stub.updateErr = nil
	stub.rowsAffErr = true
	if err := drv.Release(ctx, *env); err == nil {
		t.Fatal("expected RowsAffected error from Release")
	}
}

// Concurrent first use: the unique index appears between our existence check and our CREATE; the retry
// finds it instead of logging a spurious warning.
func TestDBQueueUniqueIndexCreationRace(t *testing.T) {
	conn, stub := openQueueStubConn(t, "index_race")
	conn.Dialect = db.DialectMySQL
	stub.indexErrOnce = errors.New("Error 1061: Duplicate key name '_lyn_jobs_queue_unique_key'")
	var logged strings.Builder
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	if _, err := queue.NewDatabaseDriver(conn).Pending(context.Background()); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(logged.String(), "could not create unique index") {
		t.Fatalf("index race logged a warning: %s", logged.String())
	}
	if n := strings.Count(strings.Join(stub.statements(), "\n"), "information_schema.statistics"); n != 2 {
		t.Fatalf("expected the index check to run twice, ran %d times", n)
	}
}
