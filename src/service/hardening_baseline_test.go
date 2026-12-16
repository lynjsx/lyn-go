package service

// Regression tests for the cross-port hardening baseline (reports/hardening-baseline.md).

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
)

// H-18: worker tokens are single-use and bound to the exact request body.
func TestBaselineWorkerRejectsReplayAndBodySwap(t *testing.T) {
	t.Cleanup(func() { auth.SetIdentitySource(nil) })
	t.Setenv("LYN_SERVICE", "billing")
	t.Setenv("INTERNAL_SERVICE_KEY", "k")
	t.Setenv("LYN_SPLIT_SERVICES", "")
	reg := lyn.NewServerRegistry()
	var calls atomic.Int32
	reg.Register("billing/refund", lyn.ServerFuncMeta{Service: "billing",
		Call: func(context.Context, []json.RawMessage, map[string]json.RawMessage) (any, error) {
			calls.Add(1)
			return "ok", nil
		}})
	if err := NewMesh("app").BootFromEnv(reg); err != nil {
		t.Fatal(err)
	}
	body := `{"fn":"billing/refund","args":[10]}`
	tok, err := SignClaims(Claims{Service: "gateway", Audience: "billing", Fn: "billing/refund", Hops: 1, BodySHA256: BodyHash([]byte(body))}, "k", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if rec := rpcPost(reg, body, tok); rec.Code != http.StatusOK {
		t.Fatalf("first use rejected: %d %s", rec.Code, rec.Body.String())
	}
	if rec := rpcPost(reg, body, tok); rec.Code == http.StatusOK {
		t.Fatal("replayed token accepted")
	}
	tok2, _ := SignClaims(Claims{Service: "gateway", Audience: "billing", Fn: "billing/refund", Hops: 1, BodySHA256: BodyHash([]byte(body))}, "k", time.Minute)
	if rec := rpcPost(reg, `{"fn":"billing/refund","args":[1000000]}`, tok2); rec.Code == http.StatusOK {
		t.Fatal("token accepted for a different body")
	}
	noHash, _ := SignClaims(Claims{Service: "gateway", Audience: "billing", Fn: "billing/refund", Hops: 1}, "k", time.Minute)
	if rec := rpcPost(reg, body, noHash); rec.Code == http.StatusOK {
		t.Fatal("token without body hash accepted by worker")
	}
	if calls.Load() != 1 {
		t.Fatalf("handler ran %d times, want 1", calls.Load())
	}
}

// H-18: the mesh client signs each call with a fresh, body-bound token that workers accept.
func TestBaselineMeshCallsAreBodyBoundAndFresh(t *testing.T) {
	t.Cleanup(func() { auth.SetIdentitySource(nil) })
	t.Setenv("LYN_SERVICE", "billing")
	t.Setenv("INTERNAL_SERVICE_KEY", "k")
	t.Setenv("LYN_SPLIT_SERVICES", "")
	worker := lyn.NewServerRegistry()
	worker.Register("billing/charge", lyn.ServerFuncMeta{Service: "billing",
		Call: func(context.Context, []json.RawMessage, map[string]json.RawMessage) (any, error) {
			return "charged", nil
		}})
	if err := NewMesh("app").BootFromEnv(worker); err != nil {
		t.Fatal(err)
	}
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Header.Get("Authorization"))
		worker.HandleHTTP(w, r)
	}))
	defer srv.Close()
	gw := NewMesh("gateway")
	if err := gw.Register(Config{Name: "billing", URL: srv.URL, Secret: "k"}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, err := gw.CallRaw(context.Background(), "billing", "billing/charge", []any{5}); err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
	}
	if len(seen) != 2 || seen[0] == seen[1] {
		t.Fatalf("tokens must differ per call: %v", seen)
	}
}

// H-18: tokens issued in the future are refused; H-03: short keys are refused in production.
func TestBaselineServiceTokenWindowAndKeyLength(t *testing.T) {
	tok, _ := SignClaims(Claims{Service: "a"}, "k", time.Hour)
	c := Claims{Service: "a"}
	future, err := SignClaims(c, "k", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyToken(future, "k"); err != nil {
		t.Fatalf("fresh token rejected: %v", err)
	}
	if _, err := verifyAt(t, "k", time.Now().Add(10*time.Minute)); err == nil {
		t.Fatal("token issued in the future accepted")
	}

	t.Setenv("LYN_ENV", "production")
	if _, err := SignToken("a", "short-key", time.Minute); !errors.Is(err, ErrWeakServiceKey) {
		t.Fatalf("short key accepted in production: %v", err)
	}
	if _, err := VerifyToken(tok, "short-key"); !errors.Is(err, ErrWeakServiceKey) {
		t.Fatalf("short key accepted for verification in production: %v", err)
	}
	if _, err := SignToken("a", strings.Repeat("k", 32), time.Minute); err != nil {
		t.Fatalf("32-byte key refused: %v", err)
	}
}

// verifyAt signs a token whose iat is at, then verifies it now.
func verifyAt(t *testing.T, secret string, at time.Time) (*Claims, error) {
	t.Helper()
	tok, err := signClaimsAt(Claims{Service: "a"}, secret, time.Hour, at)
	if err != nil {
		t.Fatal(err)
	}
	return VerifyToken(tok, secret)
}
