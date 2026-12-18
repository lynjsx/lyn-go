package service_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/service"
)

const meshSecret = "0123456789abcdef0123456789abcdef"

// billingApp has Refund, which only other services may call, and Pay, which a page calls too.
func billingApp(t *testing.T) *lyn.App {
	t.Helper()
	a := lyn.NewApp()
	a.Server, a.Routes = lyn.NewServerRegistry(), lyn.NewRouteTable()
	for _, name := range []string{"Refund", "Pay"} {
		a.Server.Register("app/billing."+name, lyn.ServerFuncMeta{Service: "billing", ServiceOnly: name == "Refund", Call: func(context.Context, []json.RawMessage, map[string]json.RawMessage) (any, error) {
			return name + " done", nil
		}})
	}
	return a
}

func browserRPC(t *testing.T, h http.Handler, fn, bearer string) (int, string) {
	t.Helper()
	r := httptest.NewRequest("POST", "http://shop.test/_lyn/rpc", strings.NewReader(`{"fn":"`+fn+`","args":[]}`))
	for k, v := range map[string]string{"Content-Type": "application/json", "X-Lyn-Rpc": "1", "Sec-Fetch-Site": "same-origin", "Origin": "http://shop.test"} {
		r.Header.Set(k, v)
	}
	if bearer != "" {
		r.Header.Set("Authorization", "Bearer "+bearer)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	body, _ := io.ReadAll(w.Body)
	return w.Code, string(body)
}

func TestServiceOnlyFunctionsAre404ForBrowsers(t *testing.T) {
	a := billingApp(t)
	if code, body := browserRPC(t, a, "app/billing.Refund", ""); code != 404 || !strings.Contains(body, "Unknown server function") {
		t.Errorf("Refund = %d %s, want 404", code, body)
	}
	// A token nobody verified is no token
	claims := service.Claims{Service: "shop"}
	tok, err := service.SignClaims(claims, "another secret, not the one of billing", 0)
	if err != nil {
		t.Fatal(err)
	}
	if code, body := browserRPC(t, a, "app/billing.Refund", tok); code != 404 {
		t.Errorf("Refund with an unverified token = %d %s, want 404", code, body)
	}
	if code, body := browserRPC(t, a, "app/billing.Pay", ""); code != 200 || !strings.Contains(body, "Pay done") {
		t.Errorf("Pay = %d %s", code, body)
	}
}

func TestServiceOnlyFunctionsAnswerServices(t *testing.T) {
	receiver := billingApp(t)
	receiver.Use(service.Middleware(meshSecret, "shop"))
	var reached atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached.Add(1)
		receiver.ServeHTTP(w, r)
	}))
	defer srv.Close()

	shop := service.NewMesh("shop")
	if err := shop.Register(service.Config{Name: "billing", Prefixes: []string{"billing."}, URLs: []string{srv.URL + "/_lyn/rpc"}, Secret: meshSecret}); err != nil {
		t.Fatal(err)
	}
	if raw, err := shop.CallRaw(t.Context(), "billing", "app/billing.Refund", nil); err != nil || string(raw) != `"Refund done"` {
		t.Errorf("a service's call = %s, %v", raw, err)
	}

	// An app that doesn't have billing's functions passes a browser's call on, but not to those for services only
	gateway := lyn.NewApp()
	gateway.Server, gateway.Routes = lyn.NewServerRegistry(), lyn.NewRouteTable()
	shop.AttachForwarder(gateway.Server)
	for fn, want := range map[string]int{"billing.Refund": 404, "billing.Pay": 200} {
		receiver.Server.Register(fn, lyn.ServerFuncMeta{Service: "billing", ServiceOnly: want == 404, Call: func(context.Context, []json.RawMessage, map[string]json.RawMessage) (any, error) {
			return "done", nil
		}})
		before := reached.Load()
		if code, body := browserRPC(t, gateway, fn, ""); code != want {
			t.Errorf("%s through the gateway = %d %s, want %d", fn, code, body, want)
		}
		if reached.Load() != before+1 {
			t.Errorf("%s was not passed on", fn)
		}
	}
	if _, err := shop.CallRaw(t.Context(), "billing", "billing.Refund", nil); err != nil {
		t.Errorf("the gateway's own call: %v", err)
	}
}

func TestServiceOnlyFunctionsOnAGuardedWorker(t *testing.T) {
	worker := billingApp(t)
	mesh := service.NewMesh("billing")
	mesh.GuardRegistry(worker.Server, meshSecret)
	srv := httptest.NewServer(worker)
	defer srv.Close()

	shop := service.NewMesh("shop")
	if err := shop.Register(service.Config{Name: "billing", URLs: []string{srv.URL + "/_lyn/rpc"}, Secret: meshSecret}); err != nil {
		t.Fatal(err)
	}
	if raw, err := shop.CallRaw(t.Context(), "billing", "app/billing.Refund", nil); err != nil || string(raw) != `"Refund done"` {
		t.Errorf("a service's call = %s, %v", raw, err)
	}
	if code, body := browserRPC(t, worker, "app/billing.Refund", ""); code == 200 {
		t.Errorf("a browser's call = %d %s", code, body)
	}
}
