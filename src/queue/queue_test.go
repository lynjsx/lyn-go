package queue_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lyn-framework/lyn-go/src/cache"
	"github.com/lyn-framework/lyn-go/src/queue"
)

// Failing cache store for overflow error tests
type failingCacheStore struct {
	putErr error
	getErr error
}

func (f failingCacheStore) Get(context.Context, string) ([]byte, error)              { return nil, f.getErr }
func (f failingCacheStore) Put(context.Context, string, []byte, time.Duration) error { return f.putErr }
func (f failingCacheStore) Delete(context.Context, string) error                     { return nil }
func (f failingCacheStore) Increment(context.Context, string, int64) (int64, error)  { return 0, nil }
func (f failingCacheStore) Flush(context.Context) error                              { return nil }

func TestQueueManagerOverflowRetriesHooksAndFake(t *testing.T) {
	ctx := context.Background()

	// NewManager(nil) defaults to MemoryDriver
	mgr := queue.NewManager(nil)
	if mgr.Driver() == nil {
		t.Fatal("expected default MemoryDriver when nil passed")
	}

	ovCache := cache.NewMemoryStore()
	mgr.OverflowCache = ovCache
	mgr.OverflowThreshold = 32

	var hookCalls atomic.Int32
	mgr.OnExecute = func(_ context.Context, _ queue.Envelope, _ time.Duration, _ error) {
		hookCalls.Add(1)
	}

	type BigJob struct {
		Body string `json:"body"`
	}
	var gotBody string
	queue.RegisterOn(mgr, "BigJob", func(_ context.Context, j BigJob) error {
		gotBody = j.Body
		return nil
	})

	bigPayload := strings.Repeat("A", 128)
	if _, err := mgr.Dispatch(ctx, BigJob{Body: bigPayload}); err != nil {
		t.Fatal(err)
	}
	pending, _ := mgr.Driver().Pending(ctx)
	if len(pending) != 1 || pending[0].OverflowKey == "" {
		t.Fatalf("expected oversized payload to offload to cache, got %+v", pending)
	}
	// Empty queueName defaults to "default"
	if ok, err := mgr.ProcessNext(ctx, ""); !ok || err != nil || gotBody != bigPayload {
		t.Fatalf("expected big job to decode from overflow cache: ok=%v err=%v len=%d", ok, err, len(gotBody))
	}
	// Empty queue returns (false, nil)
	if ok, err := mgr.ProcessNext(ctx, "default"); ok || err != nil {
		t.Fatalf("expected empty queue (false, nil), got ok=%v err=%v", ok, err)
	}

	// Overflow cache put error
	mgr.OverflowCache = failingCacheStore{putErr: errors.New("cache full")}
	if _, err := mgr.Dispatch(ctx, BigJob{Body: bigPayload}); err == nil {
		t.Fatal("expected overflow cache Put error")
	}

	// ExecuteEnvelope overflow errors: nil OverflowCache & Get error
	mgr.OverflowCache = nil
	if err := mgr.ExecuteEnvelope(ctx, queue.Envelope{Name: "BigJob", OverflowKey: "ov:1"}); err == nil {
		t.Fatal("expected error when OverflowCache is nil")
	}
	mgr.OverflowCache = failingCacheStore{getErr: errors.New("cache miss")}
	if err := mgr.ExecuteEnvelope(ctx, queue.Envelope{Name: "BigJob", OverflowKey: "ov:1"}); err == nil {
		t.Fatal("expected error when OverflowCache.Get fails")
	}
	mgr.OverflowCache = ovCache

	// ExecuteEnvelope errors: unknown handler & invalid JSON payload
	if err := mgr.ExecuteEnvelope(ctx, queue.Envelope{Name: "NoSuchJob"}); err == nil {
		t.Fatal("expected no handler error")
	}
	if err := mgr.ExecuteEnvelope(ctx, queue.Envelope{Name: "BigJob", Payload: json.RawMessage(`{bad`)}); err == nil {
		t.Fatal("expected decode error for malformed JSON payload")
	}

	// Retries with exponential backoff -> dead-letter Failed -> RetryFailed
	type FlakyJob struct {
		ID string `json:"id"`
	}
	var attempts atomic.Int32
	queue.RegisterOn(mgr, "FlakyJob", func(_ context.Context, _ FlakyJob) error {
		if attempts.Add(1) <= 2 {
			return errors.New("boom")
		}
		return nil
	})

	// MaxTries=2: attempt 1 re-enqueues with backoff; test MaxTries=1 goes straight to Failed
	id1, err := mgr.Dispatch(ctx, &FlakyJob{ID: "backoff"}, queue.OnQueue("emails"), queue.WithMaxTries(2))
	if err != nil || id1 == "" {
		t.Fatalf("dispatch failed: %v", err)
	}
	if ok, err := mgr.ProcessNext(ctx, "emails"); !ok || err == nil {
		t.Fatalf("expected attempt 1 error & re-enqueue, ok=%v err=%v", ok, err)
	}
	// Backoff pushed it with future AvailableAt so immediate Pop returns nil
	if ok, err := mgr.ProcessNext(ctx, "emails"); ok || err != nil {
		t.Fatalf("expected backoff job not yet available, ok=%v err=%v", ok, err)
	}

	// Now MaxTries=1 goes straight to Failed
	id2, err := mgr.Dispatch(ctx, FlakyJob{ID: "dead"}, queue.WithMaxTries(1))
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := mgr.ProcessNext(ctx, "default"); !ok || err == nil {
		t.Fatalf("expected dead-letter error, ok=%v err=%v", ok, err)
	}
	failed, _ := mgr.Driver().Failed(ctx)
	if len(failed) != 1 || failed[0].ID != id2 {
		t.Fatalf("expected 1 failed job, got %+v", failed)
	}
	// RetryFailed unknown ID returns error
	if err := mgr.Driver().RetryFailed(ctx, "no-such-id"); err == nil {
		t.Fatal("expected RetryFailed error for unknown id")
	}
	if err := mgr.Driver().RetryFailed(ctx, id2); err != nil {
		t.Fatal(err)
	}
	// Attempt 3 succeeds
	if ok, err := mgr.ProcessNext(ctx, "default"); !ok || err != nil {
		t.Fatalf("expected retried job to succeed: ok=%v err=%v", ok, err)
	}

	// Delayed job via WithDelay
	if _, err := mgr.Dispatch(ctx, BigJob{Body: "later"}, queue.WithDelay(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if ok, err := mgr.ProcessNext(ctx, "default"); ok || err != nil {
		t.Fatalf("expected delayed job not popped, ok=%v err=%v", ok, err)
	}

	// Pointer registration + direct struct-name resolution fallback + nil/unregistered/unmarshalable errors
	type PtrJob struct{ X int }
	var gotPtr int
	queue.RegisterOn(mgr, "PtrJob", func(_ context.Context, p *PtrJob) error {
		gotPtr = p.X
		return nil
	})
	if _, err := mgr.Dispatch(ctx, &PtrJob{X: 7}); err != nil {
		t.Fatal(err)
	}
	if ok, err := mgr.ProcessNext(ctx, "default"); !ok || err != nil || gotPtr != 7 {
		t.Fatalf("expected PtrJob handled, ok=%v err=%v gotPtr=%d", ok, err, gotPtr)
	}

	// Register[any] with name matching a struct's reflect.Type.Name() to hit resolveName fallback
	type NamedByStruct struct{ Msg string }
	var namedRan bool
	queue.RegisterOn[any](mgr, "NamedByStruct", func(_ context.Context, _ any) error {
		namedRan = true
		return nil
	})
	if _, err := mgr.Dispatch(ctx, NamedByStruct{Msg: "hi"}); err != nil {
		t.Fatal(err)
	}
	if ok, err := mgr.ProcessNext(ctx, "default"); !ok || err != nil || !namedRan {
		t.Fatalf("expected NamedByStruct fallback resolved, ok=%v err=%v", ok, err)
	}

	// Nil and unregistered job errors
	if _, err := mgr.Dispatch(ctx, nil); err == nil {
		t.Fatal("expected error dispatching nil")
	}
	type UnregisteredJob struct{}
	if _, err := mgr.Dispatch(ctx, UnregisteredJob{}); err == nil {
		t.Fatal("expected error dispatching unregistered job")
	}

	// JSON marshal error on Dispatch
	type BadJSONJob struct{ Ch chan int }
	queue.RegisterOn(mgr, "BadJSONJob", func(context.Context, BadJSONJob) error { return nil })
	if _, err := mgr.Dispatch(ctx, BadJSONJob{Ch: make(chan int)}); err == nil {
		t.Fatal("expected json.Marshal error on Dispatch")
	}

	if hookCalls.Load() == 0 {
		t.Fatal("expected OnExecute hook calls")
	}
}

func TestSyncDriverDefaultHelpersAndFakeMode(t *testing.T) {
	ctx := context.Background()
	origDriver := queue.Default.Driver()
	t.Cleanup(func() {
		queue.UseDriver(origDriver)
	})

	// SyncDriver direct interface methods
	sd := queue.NewSyncDriver()
	if err := sd.Push(ctx, queue.Envelope{}); err != nil {
		t.Fatal(err)
	}
	if env, err := sd.Pop(ctx, "default"); env != nil || err != nil {
		t.Fatalf("unexpected SyncDriver.Pop: %v %v", env, err)
	}
	if err := sd.Fail(ctx, queue.Envelope{}, errors.New("e")); err != nil {
		t.Fatal(err)
	}
	if p, err := sd.Pending(ctx); p != nil || err != nil {
		t.Fatalf("unexpected SyncDriver.Pending: %v %v", p, err)
	}
	if f, err := sd.Failed(ctx); f != nil || err != nil {
		t.Fatalf("unexpected SyncDriver.Failed: %v %v", f, err)
	}
	if err := sd.RetryFailed(ctx, "1"); err != nil {
		t.Fatal(err)
	}

	// Package-level UseDriver, Register, Dispatch with SyncDriver
	type SyncEmail struct {
		To string `json:"to"`
	}
	var sentTo string
	queue.UseDriver(sd)
	queue.Register("SyncEmail", func(_ context.Context, e SyncEmail) error {
		sentTo = e.To
		return nil
	})
	if _, err := queue.Dispatch(ctx, SyncEmail{To: "ada@example.com"}); err != nil {
		t.Fatal(err)
	}
	if sentTo != "ada@example.com" {
		t.Fatalf("expected SyncDriver to run immediately, got %q", sentTo)
	}

	// Fake mode: Fake(), Dispatched(), PushedCount(""), PushedCount("name")
	faked := queue.Fake()
	sentTo = ""
	if _, err := queue.Dispatch(ctx, SyncEmail{To: "fake@example.com"}); err != nil {
		t.Fatal(err)
	}
	if sentTo != "" {
		t.Fatal("job must not execute in Fake mode")
	}
	if got := faked.Dispatched(); len(got) != 1 || got[0].Name != "SyncEmail" {
		t.Fatalf("unexpected Dispatched: %+v", got)
	}
	if faked.PushedCount("") != 1 || faked.PushedCount("SyncEmail") != 1 || faked.PushedCount("Other") != 0 {
		t.Fatalf("unexpected PushedCount: all=%d sync=%d other=%d",
			faked.PushedCount(""), faked.PushedCount("SyncEmail"), faked.PushedCount("Other"))
	}
}

func TestWorkerStartAndCancellation(t *testing.T) {
	ctx := context.Background()

	// 1. Custom manager worker processes jobs, polls idle, then stops on cancel
	mgr := queue.NewManager(queue.NewMemoryDriver())
	type WorkItem struct{ N int }
	processed := make(chan int, 2)
	queue.RegisterOn(mgr, "WorkItem", func(_ context.Context, w WorkItem) error {
		processed <- w.N
		return nil
	})
	_, _ = mgr.Dispatch(ctx, WorkItem{N: 1}, queue.OnQueue("fast"))

	wCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	w := &queue.Worker{
		Manager:      mgr,
		Queues:       []string{"fast"},
		Concurrency:  2,
		PollInterval: 5 * time.Millisecond,
	}
	go func() {
		w.Start(wCtx)
		close(done)
	}()

	select {
	case v := <-processed:
		if v != 1 {
			t.Fatalf("expected 1, got %d", v)
		}
	case <-time.After(time.Second):
		t.Fatal("worker did not process job in time")
	}
	// Let worker hit the idle poll timer at least once
	time.Sleep(15 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("worker did not exit after cancel")
	}

	// 2. Default fields (nil Manager, empty Queues, Concurrency=0, PollInterval=0) with already-canceled ctx
	canceledCtx, cancel2 := context.WithCancel(ctx)
	cancel2()
	(&queue.Worker{}).Start(canceledCtx)
}

func TestDatabaseDriverFullLifecycleAndErrors(t *testing.T) {
	ctx := context.Background()
	conn, stub := openQueueStubConn(t, "db_driver")
	drv := queue.NewDatabaseDriver(conn)

	// Empty Pop returns (nil, nil)
	if env, err := drv.Pop(ctx, "default"); env != nil || err != nil {
		t.Fatalf("expected empty Pop (nil, nil), got %+v %v", env, err)
	}

	// Push two jobs: one due, one delayed
	now := time.Now()
	e1 := queue.Envelope{
		ID:          "job_1",
		Name:        "SendMail",
		Queue:       "default",
		Payload:     json.RawMessage(`{"to":"a@b.com"}`),
		Attempts:    0,
		MaxTries:    3,
		AvailableAt: now.Add(-time.Second),
		CreatedAt:   now.Add(-2 * time.Second),
	}
	e2 := queue.Envelope{
		ID:          "job_2",
		Name:        "SendMail",
		Queue:       "default",
		Payload:     json.RawMessage(`{"to":"later@b.com"}`),
		Attempts:    0,
		MaxTries:    3,
		AvailableAt: now.Add(time.Hour),
		CreatedAt:   now,
	}
	if err := drv.Push(ctx, e1); err != nil {
		t.Fatal(err)
	}
	if err := drv.Push(ctx, e2); err != nil {
		t.Fatal(err)
	}

	// Pending returns both
	pending, err := drv.Pending(ctx)
	if err != nil || len(pending) != 2 || pending[0].ID != "job_1" {
		t.Fatalf("unexpected Pending: %+v %v", pending, err)
	}

	// Pop returns only due job e1
	popped, err := drv.Pop(ctx, "default")
	if err != nil || popped == nil || popped.ID != "job_1" {
		t.Fatalf("expected job_1 popped, got %+v %v", popped, err)
	}

	// Fail & Failed & RetryFailed
	if err := drv.Fail(ctx, *popped, errors.New("smtp down")); err != nil {
		t.Fatal(err)
	}
	failed, err := drv.Failed(ctx)
	if err != nil || len(failed) != 1 || failed[0].ID != "job_1" || failed[0].Error != "smtp down" {
		t.Fatalf("unexpected Failed: %+v %v", failed, err)
	}

	// RetryFailed not found
	if err := drv.RetryFailed(ctx, "missing"); err == nil {
		t.Fatal("expected RetryFailed not found error")
	}

	// RetryFailed success moves job_1 back to pending
	if err := drv.RetryFailed(ctx, "job_1"); err != nil {
		t.Fatal(err)
	}
	failed, _ = drv.Failed(ctx)
	if len(failed) != 0 {
		t.Fatalf("expected 0 failed jobs after RetryFailed, got %d", len(failed))
	}

	// Pop claim (conditional UPDATE) error branch
	stub.mu.Lock()
	stub.claimErr = errors.New("claim failed")
	stub.mu.Unlock()
	if _, err := drv.Pop(ctx, "default"); err == nil {
		t.Fatal("expected Pop claim error")
	}
	stub.mu.Lock()
	stub.claimErr = nil
	stub.mu.Unlock()

	// Query error branches: Pop, Pending, Failed, RetryFailed
	stub.mu.Lock()
	stub.queryErr = errors.New("db read error")
	stub.mu.Unlock()
	if _, err := drv.Pop(ctx, "default"); err == nil {
		t.Fatal("expected Pop query error")
	}
	if _, err := drv.Pending(ctx); err == nil {
		t.Fatal("expected Pending query error")
	}
	if _, err := drv.Failed(ctx); err == nil {
		t.Fatal("expected Failed query error")
	}
	if err := drv.RetryFailed(ctx, "job_1"); err == nil {
		t.Fatal("expected RetryFailed query error")
	}

	// RetryFailed Push error branch
	stub.mu.Lock()
	stub.queryErr = nil
	stub.mu.Unlock()
	_ = drv.Fail(ctx, e1, errors.New("fail again"))
	stub.mu.Lock()
	stub.insertErr = errors.New("insert boom")
	stub.mu.Unlock()
	if err := drv.RetryFailed(ctx, "job_1"); err == nil {
		t.Fatal("expected RetryFailed Push error")
	}
}

type basicCustomDriver struct {
	pushed []queue.Envelope
}

func (b *basicCustomDriver) Push(_ context.Context, env queue.Envelope) error {
	b.pushed = append(b.pushed, env)
	return nil
}
func (b *basicCustomDriver) Pop(context.Context, string) (*queue.Envelope, error) { return nil, nil }
func (b *basicCustomDriver) Fail(context.Context, queue.Envelope, error) error    { return nil }
func (b *basicCustomDriver) Pending(context.Context) ([]queue.Envelope, error)    { return b.pushed, nil }
func (b *basicCustomDriver) Failed(context.Context) ([]queue.FailedJob, error)    { return nil, nil }
func (b *basicCustomDriver) RetryFailed(context.Context, string) error            { return nil }

func TestPriorityDeduplicationProgressAndStats(t *testing.T) {
	ctx := context.Background()

	// 1. MemoryDriver priority ordering (highest Priority first, then oldest AvailableAt) + UniqueKey dedup
	mem := queue.NewMemoryDriver()
	mgr := queue.NewManager(mem)

	type TaskJob struct {
		Tag string `json:"tag"`
	}
	var order []string
	queue.RegisterOn(mgr, "TaskJob", func(_ context.Context, j TaskJob) error {
		order = append(order, j.Tag)
		return nil
	})

	_, _ = mgr.Dispatch(ctx, TaskJob{Tag: "low"}, queue.WithPriority(1))
	_, _ = mgr.Dispatch(ctx, TaskJob{Tag: "high-later"}, queue.WithPriority(10), queue.WithDelay(-1*time.Second))
	_, _ = mgr.Dispatch(ctx, TaskJob{Tag: "high-earlier"}, queue.WithPriority(10), queue.WithDelay(-5*time.Second))
	_, _ = mgr.Dispatch(ctx, TaskJob{Tag: "delayed-top"}, queue.WithPriority(99), queue.WithDelay(time.Hour))

	// UniqueKey deduplication returns existing ID without pushing duplicate
	uID1, err := mgr.Dispatch(ctx, TaskJob{Tag: "unique-1"}, queue.WithPriority(5), queue.WithUniqueKey("invoice:42"))
	if err != nil {
		t.Fatal(err)
	}
	uID2, err := mgr.Dispatch(ctx, TaskJob{Tag: "unique-dup"}, queue.WithPriority(5), queue.WithUniqueKey("invoice:42"))
	if err != nil {
		t.Fatal(err)
	}
	if uID1 != uID2 {
		t.Fatalf("expected deduplicated job ID %q, got %q", uID1, uID2)
	}
	// Same UniqueKey on a different queue is allowed
	uIDOtherQ, err := mgr.Dispatch(ctx, TaskJob{Tag: "unique-other-q"}, queue.OnQueue("billing"), queue.WithUniqueKey("invoice:42"))
	if err != nil || uIDOtherQ == uID1 {
		t.Fatalf("expected distinct job on other queue, got %q err=%v", uIDOtherQ, err)
	}

	// Verify Stats before processing
	stats := mgr.Stats(ctx)
	if stats.Pending != 5 || stats.Delayed != 1 || stats.Failed != 0 || stats.TrackedProgress != 0 {
		t.Fatalf("unexpected pre-process stats: %+v", stats)
	}

	for i := 0; i < 4; i++ {
		if ok, err := mgr.ProcessNext(ctx, "default"); !ok || err != nil {
			t.Fatalf("ProcessNext %d failed: ok=%v err=%v", i, ok, err)
		}
	}
	wantOrder := []string{"high-earlier", "high-later", "unique-1", "low"}
	if strings.Join(order, ",") != strings.Join(wantOrder, ",") {
		t.Fatalf("expected priority/availableAt order %v, got %v", wantOrder, order)
	}

	// 2. DatabaseDriver priority ordering + UniqueKey deduplication + DB error branches
	conn, stub := openQueueStubConn(t, "priority_unique_db")
	dbDrv := queue.NewDatabaseDriver(conn)
	dbMgr := queue.NewManager(dbDrv)
	var dbOrder []string
	queue.RegisterOn(dbMgr, "TaskJob", func(_ context.Context, j TaskJob) error {
		dbOrder = append(dbOrder, j.Tag)
		return nil
	})

	idA, err := dbMgr.Dispatch(ctx, TaskJob{Tag: "db-low"}, queue.WithPriority(1), queue.WithUniqueKey("k-low"))
	if err != nil {
		t.Fatal(err)
	}
	idADup, err := dbMgr.Dispatch(ctx, TaskJob{Tag: "db-low-dup"}, queue.WithPriority(1), queue.WithUniqueKey("k-low"))
	if err != nil || idADup != idA {
		t.Fatalf("expected DB dedup ID %q, got %q err=%v", idA, idADup, err)
	}
	_, _ = dbMgr.Dispatch(ctx, TaskJob{Tag: "db-high-late"}, queue.WithPriority(10), queue.WithDelay(-1*time.Second))
	_, _ = dbMgr.Dispatch(ctx, TaskJob{Tag: "db-high-early"}, queue.WithPriority(10), queue.WithDelay(-10*time.Second))

	for i := 0; i < 3; i++ {
		if ok, err := dbMgr.ProcessNext(ctx, "default"); !ok || err != nil {
			t.Fatalf("db ProcessNext %d failed: ok=%v err=%v", i, ok, err)
		}
	}
	if strings.Join(dbOrder, ",") != "db-high-early,db-high-late,db-low" {
		t.Fatalf("unexpected DB priority order: %v", dbOrder)
	}
	// DB error during unique lookup
	stub.mu.Lock()
	stub.queryErr = errors.New("unique query failed")
	stub.mu.Unlock()
	if _, err := dbMgr.Dispatch(ctx, TaskJob{Tag: "err"}, queue.WithUniqueKey("k-err")); err == nil {
		t.Fatal("expected error during DB unique key lookup")
	}
	stub.mu.Lock()
	stub.queryErr = nil
	stub.mu.Unlock()

	// Custom driver without PushUnique falls back to Driver.Push
	customDrv := &basicCustomDriver{}
	customMgr := queue.NewManager(customDrv)
	queue.RegisterOn(customMgr, "TaskJob", func(context.Context, TaskJob) error { return nil })
	if _, err := customMgr.Dispatch(ctx, TaskJob{Tag: "custom"}); err != nil || len(customDrv.pushed) != 1 {
		t.Fatalf("expected custom driver fallback push, pushed=%d err=%v", len(customDrv.pushed), err)
	}

	// 3. Opt-in Job Progress Tracking + OnProgress + Auto-Complete / Retry / Fail + SyncDriver
	pMgr := queue.NewManager(queue.NewMemoryDriver())
	var events []queue.ProgressInfo
	pMgr.OnProgress = func(info queue.ProgressInfo) {
		events = append(events, info)
	}

	type ExportJob struct {
		FailUntil int  `json:"failUntil"`
		Report    bool `json:"report"`
	}
	var runCount int
	queue.RegisterOn(pMgr, "ExportJob", func(jCtx context.Context, j ExportJob) error {
		runCount++
		if !j.Report {
			return nil
		}
		if queue.JobIDFromContext(jCtx) == "" {
			t.Error("expected job ID attached in context")
		}
		queue.ReportProgress(jCtx, -10, "starting")
		queue.ReportProgress(jCtx, 50, "rendering", map[string]any{"rows": 100})
		queue.ReportProgress(jCtx, 150, "finalizing")
		if runCount <= j.FailUntil {
			return errors.New("transient export error")
		}
		return nil
	})

	// Untracked job -> zero progress overhead
	untrackedID, _ := pMgr.Dispatch(ctx, ExportJob{Report: false})
	_, _ = pMgr.ProcessNext(ctx, "default")
	if _, ok := pMgr.Progress(untrackedID); ok {
		t.Fatal("expected untracked job to have no progress entry")
	}

	// Tracked job succeeding -> auto-marked "completed" (100%), preserves Result
	okID, _ := pMgr.Dispatch(ctx, ExportJob{Report: true})
	if ok, err := pMgr.ProcessNext(ctx, "default"); !ok || err != nil {
		t.Fatalf("tracked job failed: ok=%v err=%v", ok, err)
	}
	info, ok := pMgr.Progress(okID)
	if !ok || info.Status != "completed" || info.Progress != 100 || info.Result == nil {
		t.Fatalf("unexpected completed progress: %+v ok=%v", info, ok)
	}
	if len(events) < 4 {
		t.Fatalf("expected >= 4 OnProgress events, got %d", len(events))
	}

	// Tracked job failing with retry (status="pending") then failing permanently (status="failed")
	runCount = 0
	retryID, _ := pMgr.Dispatch(ctx, ExportJob{Report: true, FailUntil: 5}, queue.WithMaxTries(2))
	_, _ = pMgr.ProcessNext(ctx, "default")
	retryInfo, ok := pMgr.Progress(retryID)
	if !ok || retryInfo.Status != "pending" || !strings.Contains(retryInfo.Error, "transient") {
		t.Fatalf("expected pending progress on retryable error, got %+v", retryInfo)
	}

	deadID, _ := pMgr.Dispatch(ctx, ExportJob{Report: true, FailUntil: 5}, queue.WithMaxTries(1))
	_, _ = pMgr.ProcessNext(ctx, "default")
	deadInfo, ok := pMgr.Progress(deadID)
	if !ok || deadInfo.Status != "failed" || !strings.Contains(deadInfo.Error, "transient") {
		t.Fatalf("expected failed progress on final error, got %+v", deadInfo)
	}

	// AllProgress returns newest-first and Stats reflects Failed + TrackedProgress
	all := pMgr.AllProgress()
	if len(all) != 3 {
		t.Fatalf("expected 3 tracked progress entries, got %d", len(all))
	}
	pStats := pMgr.Stats(ctx)
	if pStats.Failed != 1 || pStats.TrackedProgress != 3 {
		t.Fatalf("unexpected progress manager stats: %+v", pStats)
	}

	// SyncDriver progress auto-completion & auto-failure
	syncMgr := queue.NewManager(queue.NewSyncDriver())
	type SyncProgJob struct{ Fail bool }
	queue.RegisterOn(syncMgr, "SyncProgJob", func(jCtx context.Context, j SyncProgJob) error {
		queue.ReportProgress(jCtx, 25, "sync-step")
		if j.Fail {
			return errors.New("sync boom")
		}
		return nil
	})
	sOK, err := syncMgr.Dispatch(ctx, SyncProgJob{Fail: false})
	if err != nil {
		t.Fatal(err)
	}
	if si, ok := syncMgr.Progress(sOK); !ok || si.Status != "completed" || si.Progress != 100 {
		t.Fatalf("expected SyncDriver completed progress, got %+v", si)
	}
	sFail, err := syncMgr.Dispatch(ctx, SyncProgJob{Fail: true})
	if err == nil {
		t.Fatal("expected SyncDriver error")
	}
	if si, ok := syncMgr.Progress(sFail); !ok || si.Status != "failed" {
		t.Fatalf("expected SyncDriver failed progress, got %+v", si)
	}

	// Package-level WithJobID / JobIDFromContext / ReportProgress / JobProgress + nil/empty guards
	if queue.JobIDFromContext(nil) != "" {
		t.Fatal("expected empty job ID from nil ctx")
	}
	queue.ReportProgress(nil, 10, "ignored")
	pMgr.ReportProgress("", 10, "ignored")
	pkgCtx := queue.WithJobID(nil, "pkg_job_1")
	queue.ReportProgress(pkgCtx, 75, "pkg-working", "ok")
	if pi, ok := queue.JobProgress("pkg_job_1"); !ok || pi.Progress != 75 || pi.Message != "pkg-working" {
		t.Fatalf("unexpected package-level JobProgress: %+v ok=%v", pi, ok)
	}
}
