package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
)

func rpcPost(reg *lyn.ServerRegistry, payload, bearer string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "http://worker.test/_lyn/rpc", strings.NewReader(payload))
	req.Host = "worker.test"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Lyn-Rpc", "1")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	reg.HandleHTTP(rec, req)
	return rec
}

// Finding 2: an isolated split worker must verify service tokens on every RPC.
func TestIsolatedWorkerRejectsUnsignedAndMisaddressedRPCs(t *testing.T) {
	t.Cleanup(func() { auth.SetIdentitySource(nil) })
	var forwardedHits atomic.Int32
	reportsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		forwardedHits.Add(1)
		_, _ = w.Write([]byte(`{"ok":true,"result":"leaked"}`))
	}))
	defer reportsSrv.Close()

	t.Setenv("LYN_SERVICE", "billing")
	t.Setenv("INTERNAL_SERVICE_KEY", "k")
	t.Setenv("LYN_SPLIT_SERVICES", `{"billing":["http://127.0.0.1:1/_lyn/rpc"],"reports":["`+reportsSrv.URL+`"]}`)

	reg := lyn.NewServerRegistry()
	var refunds atomic.Int32
	reg.Register("billing/refundAll", lyn.ServerFuncMeta{
		Service: "billing",
		Call: func(ctx context.Context, _ []json.RawMessage, _ map[string]json.RawMessage) (any, error) {
			refunds.Add(1)
			return "refunded", nil
		},
	})
	var appGuardCalls atomic.Int32
	reg.Guard = func(r *http.Request, fn string, args any) bool { appGuardCalls.Add(1); return true }
	m := NewMesh("app")
	if err := m.BootFromEnv(reg); err != nil {
		t.Fatal(err)
	}
	_ = m.Register(Config{Name: "reports", URL: reportsSrv.URL, Secret: "k", Prefixes: []string{"reports/"}})

	// The exploit from the report: unsigned call -> must not run.
	if rec := rpcPost(reg, `{"fn":"billing/refundAll"}`, ""); rec.Code == http.StatusOK || refunds.Load() != 0 {
		t.Fatalf("unsigned RPC executed on isolated worker: %d %s", rec.Code, rec.Body.String())
	}
	// Unsigned call for another service must not be re-signed and forwarded by the worker.
	if rec := rpcPost(reg, `{"fn":"reports/export"}`, ""); rec.Code == http.StatusOK || forwardedHits.Load() != 0 {
		t.Fatalf("unsigned fallback call forwarded: %d %s hits=%d", rec.Code, rec.Body.String(), forwardedHits.Load())
	}
	// The Fallback itself verifies too (independent of whether lyn runs Guard before Fallback).
	if _, rpcErr := reg.Fallback(context.Background(), httptest.NewRequest(http.MethodPost, "/", nil), "reports/export", nil); rpcErr == nil || rpcErr.Status != http.StatusUnauthorized || forwardedHits.Load() != 0 {
		t.Fatalf("unsigned Fallback call forwarded: %+v", rpcErr)
	}

	sign := func(c Claims) string {
		tok, err := SignClaims(c, "k", time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}
	good := sign(Claims{Service: "gateway", Audience: "billing", Fn: "billing/refundAll", Hops: 1, BodySHA256: BodyHash([]byte(`{"fn":"billing/refundAll"}`))})
	if rec := rpcPost(reg, `{"fn":"billing/refundAll"}`, good); rec.Code != http.StatusOK || refunds.Load() != 1 || appGuardCalls.Load() != 1 {
		t.Fatalf("signed RPC rejected: %d %s", rec.Code, rec.Body.String())
	}
	for name, tok := range map[string]string{
		"wrong audience": sign(Claims{Service: "gateway", Audience: "reports", Fn: "billing/refundAll"}),
		"no audience":    sign(Claims{Service: "gateway", Fn: "billing/refundAll"}),
		"other fn":       sign(Claims{Service: "gateway", Audience: "billing", Fn: "billing/charge"}),
		"hop overflow":   sign(Claims{Service: "gateway", Audience: "billing", Hops: DefaultMaxHops + 1}),
		"wrong key": func() string {
			tk, _ := SignClaims(Claims{Service: "gateway", Audience: "billing"}, "other", time.Minute)
			return tk
		}(),
	} {
		if rec := rpcPost(reg, `{"fn":"billing/refundAll"}`, tok); rec.Code == http.StatusOK {
			t.Fatalf("%s: token accepted", name)
		}
	}
	if refunds.Load() != 1 {
		t.Fatalf("expected exactly one refund, got %d", refunds.Load())
	}
	// Signed fallback call addressed to this worker is forwarded.
	fwd := sign(Claims{Service: "gateway", Audience: "billing", Fn: "reports/export", Hops: 1, BodySHA256: BodyHash([]byte(`{"fn":"reports/export"}`))})
	if rec := rpcPost(reg, `{"fn":"reports/export"}`, fwd); rec.Code != http.StatusOK || forwardedHits.Load() != 1 {
		t.Fatalf("signed fallback call not forwarded: %d %s", rec.Code, rec.Body.String())
	}
}

func TestIsolatedWorkerFailsClosedWithoutKey(t *testing.T) {
	t.Cleanup(func() { auth.SetIdentitySource(nil) })
	t.Setenv("LYN_SERVICE", "billing")
	t.Setenv("INTERNAL_SERVICE_KEY", "")
	t.Setenv("LYN_SPLIT_SERVICES", "")
	reg := lyn.NewServerRegistry()
	reg.Register("billing/refundAll", lyn.ServerFuncMeta{
		Service: "billing",
		Call: func(context.Context, []json.RawMessage, map[string]json.RawMessage) (any, error) {
			return "refunded", nil
		},
	})
	m := NewMesh("app")
	if err := m.BootFromEnv(reg); err == nil || !strings.Contains(err.Error(), "INTERNAL_SERVICE_KEY") {
		t.Fatalf("expected boot error without INTERNAL_SERVICE_KEY, got %v", err)
	}
	tok, _ := SignClaims(Claims{Service: "gateway", Audience: "billing"}, "guessed", time.Minute)
	for _, bearer := range []string{"", tok} {
		if rec := rpcPost(reg, `{"fn":"billing/refundAll"}`, bearer); rec.Code == http.StatusOK {
			t.Fatalf("worker without key accepted RPC: %s", rec.Body.String())
		}
	}
	if rec := rpcPost(reg, `{"fn":"reports/x"}`, tok); rec.Code == http.StatusOK {
		t.Fatalf("fail-closed worker forwarded: %d %s", rec.Code, rec.Body.String())
	}
	fr := httptest.NewRequest(http.MethodPost, "/", nil)
	fr.Header.Set("Authorization", "Bearer "+tok)
	if _, rpcErr := reg.Fallback(context.Background(), fr, "reports/x", nil); rpcErr == nil || rpcErr.Status != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 from fail-closed fallback, got %+v", rpcErr)
	}
	// BootFromEnv(nil) on an isolated worker still reports the misconfiguration.
	if err := NewMesh("app").BootFromEnv(nil); err == nil {
		t.Fatal("expected error")
	}
}

// Finding 2: the gateway forwards the end user as a signed claim; workers' auth trusts it.
func TestForwardedUserIdentityReachesWorkerAuth(t *testing.T) {
	t.Cleanup(func() { auth.SetIdentitySource(nil) })
	t.Setenv("LYN_SERVICE", "billing")
	t.Setenv("INTERNAL_SERVICE_KEY", "fw-key")
	t.Setenv("LYN_SPLIT_SERVICES", "")

	workerAuth := auth.NewManager(nil)
	workerAuth.Sessions = auth.NewSessionStore()
	workerAuth.RateLimiter = auth.NewRateLimiter()
	workerReg := lyn.NewServerRegistry()
	workerReg.Enforcer = workerAuth
	workerReg.Register("billing/me", lyn.ServerFuncMeta{
		Service: "billing",
		Auth:    &lyn.AuthMeta{Required: true, Ability: "admin"},
		Call: func(ctx context.Context, _ []json.RawMessage, _ map[string]json.RawMessage) (any, error) {
			return workerAuth.User(lyn.Request(ctx)).ID, nil
		},
	})
	workerMesh := NewMesh("app")
	if err := workerMesh.BootFromEnv(workerReg); err != nil {
		t.Fatal(err)
	}
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = r.WithContext(lyn.WithHTTP(r.Context(), w, r))
		workerReg.HandleHTTP(w, r)
	}))
	defer worker.Close()

	gw := NewMesh("gateway")
	if err := gw.Register(Config{Name: "billing", URL: worker.URL, Secret: "fw-key"}); err != nil {
		t.Fatal(err)
	}
	var fwd *auth.User
	gw.ForwardUser = func(context.Context) *auth.User { return fwd }

	fwd = &auth.User{ID: "u42", Role: "admin"}
	if got, err := CallOn[string](context.Background(), gw, "billing", "billing/me"); err != nil || got != "u42" {
		t.Fatalf("expected forwarded admin u42, got %q %v", got, err)
	}
	fwd = &auth.User{ID: "u43", Role: "member"}
	if _, err := CallOn[string](context.Background(), gw, "billing", "billing/me"); err == nil || !strings.Contains(err.Error(), "admin") {
		t.Fatalf("expected 403 for non-admin forwarded user, got %v", err)
	}
	fwd = nil
	var rpcErr *lyn.RpcError
	if _, err := CallOn[string](context.Background(), gw, "billing", "billing/me"); !errors.As(err, &rpcErr) || rpcErr.Status != http.StatusUnauthorized {
		t.Fatalf("expected 401 for anonymous forwarded call, got %v", err)
	}

	// Default ForwardUser: auth.Default.User(lyn.Request(ctx)) on the gateway.
	prev := auth.Default
	auth.Default = auth.NewManager(nil)
	auth.Default.Sessions = auth.NewSessionStore()
	t.Cleanup(func() { auth.Default = prev })
	tok, _ := auth.Default.IssueToken(&auth.User{ID: "u7", Role: "admin"}, time.Minute)
	browserReq := httptest.NewRequest(http.MethodPost, "/_lyn/rpc", nil)
	browserReq.Header.Set("Authorization", "Bearer "+tok)
	gw.ForwardUser = nil
	ctx := lyn.WithHTTP(context.Background(), nil, browserReq)
	if got, err := CallOn[string](ctx, gw, "billing", "billing/me"); err != nil || got != "u7" {
		t.Fatalf("expected default-forwarded u7, got %q %v", got, err)
	}
}

func TestForwardedUserHelpersAndVerifyOptions(t *testing.T) {
	if ForwardUserOf(nil) != nil || ForwardUserOf(&auth.User{}) != nil {
		t.Fatal("ForwardUserOf must drop nil/ID-less users")
	}
	var nilFU *ForwardedUser
	if nilFU.AuthUser() != nil {
		t.Fatal("nil AuthUser")
	}
	fu := ForwardUserOf(&auth.User{ID: "1", Email: "e", Name: "n", Role: "r", Abilities: []string{"a"}})
	if u := fu.AuthUser(); u.ID != "1" || u.Role != "r" || u.Abilities[0] != "a" {
		t.Fatalf("round trip failed: %+v", u)
	}
	if u, ok := ForwardedUserFromRequest(httptest.NewRequest(http.MethodGet, "/", nil)); ok || u != nil {
		t.Fatal("no claims -> no assertion")
	}
	if _, err := VerifyRequestWith(nil, "k", VerifyOptions{}); err == nil {
		t.Fatal("nil request must fail")
	}

	// Signed hop count wins over a forged header.
	tok, _ := SignClaims(Claims{Service: "gw", Hops: 5}, "k", time.Minute)
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	r.Header.Set("Authorization", "Bearer "+tok)
	r.Header.Set(HeaderLynHops, "0")
	if err := RouteMiddleware("k")(nil, r); err != nil {
		t.Fatal(err)
	}
	if got := HopsFromRequest(r); got != 5 {
		t.Fatalf("expected signed hop 5, got %d", got)
	}
	ClearRequestClaims(r)

	// verifyIncoming is a no-op for unguarded meshes.
	if NewMesh("x").verifyIncoming(r, "fn") != nil {
		t.Fatal("unguarded mesh must not verify")
	}
	// GuardRegistry(nil) only flips the mesh into guarded mode.
	gm := NewMesh("svc")
	gm.GuardRegistry(nil, "k")
	if gm.verifyIncoming(httptest.NewRequest(http.MethodPost, "/", nil), "fn") == nil {
		t.Fatal("guarded mesh must reject unsigned requests")
	}
	// Non-RpcError verification failures (none today) and forwarded generic errors.
	if e := gm.upstreamRPCError("svc", errors.New("dial tcp 10.0.0.11:8081: refused")); strings.Contains(e.Message, "10.0.0.11") || e.Status != http.StatusBadGateway {
		t.Fatalf("leaked transport detail: %+v", e)
	}
}

// Finding 2: transport errors from the mesh forwarder never reach the browser verbatim.
func TestMeshForwarderHidesTransportErrors(t *testing.T) {
	t.Setenv("INTERNAL_SERVICE_KEY", "")
	var logged []string
	m := NewMesh("gateway")
	m.Logf = func(f string, a ...any) { logged = append(logged, fmt.Sprintf(f, a...)) }
	_ = m.Register(Config{Name: "billing", URL: "http://10.255.255.1:8081/_lyn/rpc", Secret: "s", Prefixes: []string{"billing/"}, Timeout: 50 * time.Millisecond})
	m.Client = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("dial tcp 10.255.255.1:8081: connect: connection refused")
	})}
	reg := lyn.NewServerRegistry()
	m.AttachForwarder(reg)
	rec := rpcPost(reg, `{"fn":"billing/x"}`, "")
	if rec.Code != http.StatusBadGateway || strings.Contains(rec.Body.String(), "10.255") || strings.Contains(rec.Body.String(), "dial") {
		t.Fatalf("transport detail leaked to browser: %d %s", rec.Code, rec.Body.String())
	}
	if len(logged) == 0 || !strings.Contains(logged[0], "10.255.255.1") {
		t.Fatalf("expected detail in server log, got %v", logged)
	}

	// Missing secret surfaces as a generic 502 too (no config details).
	noKey := NewMesh("gateway")
	noKey.Logf = func(string, ...any) {}
	_ = noKey.Register(Config{Name: "billing", URL: "http://x", Prefixes: []string{"billing/"}})
	reg2 := lyn.NewServerRegistry()
	reg2.Register("billing/y", lyn.ServerFuncMeta{Service: "billing", Call: func(context.Context, []json.RawMessage, map[string]json.RawMessage) (any, error) { return nil, nil }})
	noKey.WrapRegistryForSplit(reg2)
	noKey.AttachForwarder(reg2)
	for _, fn := range []string{"billing/y", "billing/z"} {
		rec := rpcPost(reg2, `{"fn":"`+fn+`"}`, "")
		if rec.Code != http.StatusBadGateway || strings.Contains(rec.Body.String(), "INTERNAL_SERVICE_KEY") {
			t.Fatalf("%s: unexpected %d %s", fn, rec.Code, rec.Body.String())
		}
	}

	// A cancelled context returns ctx.Err() instead of retrying.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	m.Client = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return nil, r.Context().Err()
	})}
	if _, err := m.CallRaw(ctx, "billing", "billing/x", nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}
