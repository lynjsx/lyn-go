package service

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/lyn"
)

type r2Deny struct{ what string }

func (d r2Deny) Enforce(_ http.ResponseWriter, _ *http.Request, _ string, a *lyn.AuthMeta, rl *lyn.RateLimitMeta, mw []string) error {
	if (d.what == "auth" && a != nil) || (d.what == "ratelimit" && rl != nil) || (d.what == "middleware" && len(mw) > 0) {
		return lyn.NewRpcError("refused", http.StatusForbidden)
	}
	return nil
}

// A function placed on another service (//lyn:service) is signed with the mesh secret, so the gateway
// must finish its own checks before anything is sent.
func TestRemoteFunctionIsCheckedBeforeItIsSent(t *testing.T) {
	sent := 0
	m := NewMesh("gateway")
	m.Logf = func(string, ...any) {}
	_ = m.Register(Config{Name: "billing", URL: "http://billing.test/_lyn/rpc", Secret: strings.Repeat("s", 40), Prefixes: []string{"billing/"}})
	m.Client = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		sent++
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"ok":true,"result":1}`))}, nil
	})}
	call := func(enforcer lyn.PolicyEnforcer, meta lyn.ServerFuncMeta, guard func(*http.Request, string, any) bool) int {
		reg := lyn.NewServerRegistry()
		reg.Guard = guard
		reg.Enforcer = enforcer
		meta.Service = "billing"
		meta.Call = func(context.Context, []json.RawMessage, map[string]json.RawMessage) (any, error) { return nil, nil }
		reg.Register("billing/pay", meta)
		m.WrapRegistryForSplit(reg)
		m.AttachForwarder(reg)
		return rpcPost(reg, `{"fn":"billing/pay","args":[]}`, "").Code
	}
	meta := lyn.ServerFuncMeta{Auth: &lyn.AuthMeta{Required: true}, RateLimit: &lyn.RateLimitMeta{}, Middleware: []string{"m"}}
	for _, what := range []string{"auth", "ratelimit", "middleware"} {
		if code := call(r2Deny{what}, meta, nil); code != http.StatusForbidden || sent != 0 {
			t.Errorf("%s: %d with %d requests sent, want 403 and none", what, code, sent)
		}
	}
	// No session and no role: the permission check that src/auth installs refuses.
	perm := lyn.ServerFuncMeta{Permissions: []lyn.PermissionMeta{{Key: "billing.pay", Enforce: true}}}
	if code := call(r2Deny{}, perm, nil); code != http.StatusUnauthorized && code != http.StatusForbidden || sent != 0 {
		t.Errorf("permission: %d with %d requests sent", code, sent)
	}
	if code := call(r2Deny{}, meta, func(*http.Request, string, any) bool { return false }); code != http.StatusForbidden || sent != 0 {
		t.Errorf("guard: %d with %d requests sent", code, sent)
	}
	if code := call(r2Deny{}, meta, nil); code != 200 || sent != 1 {
		t.Errorf("an allowed call: %d with %d requests sent", code, sent)
	}
}
