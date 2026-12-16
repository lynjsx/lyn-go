package service

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lyn-framework/lyn-go/lyn"
	"github.com/lyn-framework/lyn-go/src/auth"
)

func signRawPayload(enc, key string) string {
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte("lyn-svc." + enc))
	return enc + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func TestServiceTokenAndMiddleware(t *testing.T) {
	secret := "super-secret-internal-key"
	tok, err := SignToken("gateway", secret, 30*time.Second)
	if err != nil {
		t.Fatalf("SignToken failed: %v", err)
	}
	claims, err := VerifyToken(tok, secret)
	if err != nil || claims.Service != "gateway" {
		t.Fatalf("VerifyToken failed: claims=%+v err=%v", claims, err)
	}
	if _, err := VerifyToken(tok, "wrong-secret"); err == nil {
		t.Fatalf("expected signature verification failure")
	}

	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, ok := ClaimsFromContext(r.Context())
		if !ok || c.Service != "gateway" {
			t.Errorf("expected claims in context, got %+v ok=%v", c, ok)
		}
		w.WriteHeader(http.StatusOK)
	})

	// Allowed caller passes
	h := Middleware(secret, "gateway")(inner)
	req := httptest.NewRequest(http.MethodPost, "/_lyn/rpc", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}

	// Disallowed caller gets 403
	hDenied := Middleware(secret, "billing")(inner)
	rec2 := httptest.NewRecorder()
	hDenied.ServeHTTP(rec2, req)
	if rec2.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for disallowed service, got %d", rec2.Code)
	}

	// Missing Authorization header gets 401
	rec3 := httptest.NewRecorder()
	h.ServeHTTP(rec3, httptest.NewRequest(http.MethodPost, "/_lyn/rpc", nil))
	if rec3.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for missing header, got %d", rec3.Code)
	}

	// Invalid token gets 401
	reqBad := httptest.NewRequest(http.MethodPost, "/_lyn/rpc", nil)
	reqBad.Header.Set("Authorization", "Bearer bad.token")
	rec4 := httptest.NewRecorder()
	h.ServeHTTP(rec4, reqBad)
	if rec4.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for invalid token, got %d", rec4.Code)
	}
}

func TestAuthEdgeCases(t *testing.T) {
	// Missing secret when env is empty
	t.Setenv("INTERNAL_SERVICE_KEY", "")
	if _, err := SignToken("svc", "", time.Minute); err == nil {
		t.Fatal("expected error when secret and env are empty")
	}
	if _, err := VerifyToken("a.b", ""); err == nil {
		t.Fatal("expected error in VerifyToken when secret and env are empty")
	}

	// Secret resolved from INTERNAL_SERVICE_KEY, empty serviceName defaults to "app", ttl <= 0 defaults to 60s, extra included
	t.Setenv("INTERNAL_SERVICE_KEY", "  env-secret  ")
	tok, err := SignToken("  ", "", 0, map[string]any{"role": "sync"})
	if err != nil {
		t.Fatalf("SignToken with env secret failed: %v", err)
	}
	claims, err := VerifyToken(tok, "")
	if err != nil {
		t.Fatalf("VerifyToken with env secret failed: %v", err)
	}
	if claims.Service != "app" || claims.Extra["role"] != "sync" {
		t.Fatalf("unexpected claims: %+v", claims)
	}
	if claims.ExpiresAt-claims.IssuedAt != 60 {
		t.Fatalf("expected default 60s ttl, got %d", claims.ExpiresAt-claims.IssuedAt)
	}

	// Unmarshalable extra causes SignToken error
	if _, err := SignToken("svc", "sec", time.Minute, map[string]any{"ch": make(chan int)}); err == nil {
		t.Fatal("expected marshal error for unmarshalable extra")
	}

	// Malformed tokens
	for _, bad := range []string{"", "nodot", ".sig", "enc."} {
		if _, err := VerifyToken(bad, "sec"); err == nil {
			t.Fatalf("expected malformed error for %q", bad)
		}
	}

	// Valid signature over invalid base64
	badB64Tok := signRawPayload("!!!not-base64!!!", "sec")
	if _, err := VerifyToken(badB64Tok, "sec"); err == nil || !strings.Contains(err.Error(), "payload") {
		t.Fatalf("expected invalid payload error, got %v", err)
	}

	// Valid signature over invalid JSON
	badJSONEnc := base64.RawURLEncoding.EncodeToString([]byte("{not-json"))
	if _, err := VerifyToken(signRawPayload(badJSONEnc, "sec"), "sec"); err == nil || !strings.Contains(err.Error(), "JSON") {
		t.Fatalf("expected invalid JSON error, got %v", err)
	}

	// Valid signature over expired token
	expiredBytes, _ := json.Marshal(Claims{
		Service:   "svc",
		IssuedAt:  time.Now().Unix() - 120,
		ExpiresAt: time.Now().Unix() - 10,
	})
	expiredEnc := base64.RawURLEncoding.EncodeToString(expiredBytes)
	if _, err := VerifyToken(signRawPayload(expiredEnc, "sec"), "sec"); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Fatalf("expected expired error, got %v", err)
	}

	// Valid signature over missing svc
	noSvcBytes, _ := json.Marshal(Claims{
		Service:   "",
		IssuedAt:  time.Now().Unix(),
		ExpiresAt: time.Now().Unix() + 60,
	})
	noSvcEnc := base64.RawURLEncoding.EncodeToString(noSvcBytes)
	if _, err := VerifyToken(signRawPayload(noSvcEnc, "sec"), "sec"); err == nil {
		t.Fatal("expected error for missing svc")
	}

	// ClaimsFromContext nil and empty context
	if c, ok := ClaimsFromContext(nil); ok || c != nil {
		t.Fatalf("expected nil, false for nil ctx, got %+v %v", c, ok)
	}
	if c, ok := ClaimsFromContext(context.Background()); ok || c != nil {
		t.Fatalf("expected nil, false for empty ctx, got %+v %v", c, ok)
	}

	// RouteMiddleware
	rm := RouteMiddleware("sec", "orders")
	req := httptest.NewRequest(http.MethodGet, "/test", nil)
	if err := rm(httptest.NewRecorder(), req); err == nil {
		t.Fatal("expected RouteMiddleware error on missing bearer")
	}
	ordersTok, _ := SignToken("orders", "sec", time.Minute)
	req.Header.Set("Authorization", "Bearer "+ordersTok)
	if err := rm(httptest.NewRecorder(), req); err != nil {
		t.Fatalf("expected RouteMiddleware success, got %v", err)
	}
	otherTok, _ := SignToken("billing", "sec", time.Minute)
	req.Header.Set("Authorization", "Bearer "+otherTok)
	if err := rm(httptest.NewRecorder(), req); err == nil {
		t.Fatal("expected RouteMiddleware forbidden error")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("read boom") }
func (errReader) Close() error             { return nil }

func TestMeshCallRetryAndTransparentForwarding(t *testing.T) {
	secret := "mesh-shared-key"
	var hits atomic.Int32

	// Remote "billing" microservice
	billingReg := lyn.NewServerRegistry()
	billingReg.Register("billing.Charge", lyn.ServerFuncMeta{
		Call: func(ctx context.Context, pos []json.RawMessage, named map[string]json.RawMessage) (any, error) {
			var amount float64
			if err := lyn.DecodeArg(pos, named, 0, "amount", &amount); err != nil {
				return nil, err
			}
			c, _ := ClaimsFromContext(ctx)
			return map[string]any{"charged": amount, "caller": c.Service}, nil
		},
	})

	billingSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		Middleware(secret, "gateway")(http.HandlerFunc(billingReg.HandleHTTP)).ServeHTTP(w, r)
	}))
	defer billingSrv.Close()

	mesh := NewMesh("gateway")
	if err := mesh.Register(Config{
		Name:     "billing",
		URL:      billingSrv.URL + "/_lyn/rpc",
		Secret:   secret,
		Prefixes: []string{"billing."},
		Retries:  1,
	}); err != nil {
		t.Fatalf("Register failed: %v", err)
	}

	// Direct mesh call with retry on first 503
	res, err := CallOn[map[string]any](context.Background(), mesh, "billing", "billing.Charge", 99.5)
	if err != nil {
		t.Fatalf("CallOn failed: %v", err)
	}
	if res["charged"] != 99.5 || res["caller"] != "gateway" {
		t.Fatalf("unexpected mesh response: %+v", res)
	}

	// Transparent forwarding via gateway ServerRegistry
	gwReg := lyn.NewServerRegistry()
	mesh.AttachForwarder(gwReg)

	body, _ := json.Marshal(map[string]any{"fn": "billing.Charge", "args": []any{42.0}})
	req := httptest.NewRequest(http.MethodPost, "/_lyn/rpc", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Lyn-Rpc", "1")
	rec := httptest.NewRecorder()
	gwReg.HandleHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 forwarded RPC, got %d: %s", rec.Code, rec.Body.String())
	}
	var env map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil || env["ok"] != true {
		t.Fatalf("unexpected gateway RPC envelope: %s", rec.Body.String())
	}
}

func TestMeshEdgeCasesAndDefaultHelpers(t *testing.T) {
	// Default mesh & NewMesh empty name
	emptyMesh := NewMesh("   ")
	if emptyMesh.SelfName() != "app" {
		t.Fatalf("expected default selfName app, got %q", emptyMesh.SelfName())
	}
	emptyMesh.Identify("  ")
	if emptyMesh.SelfName() != "app" {
		t.Fatalf("blank Identify should be ignored, got %q", emptyMesh.SelfName())
	}
	emptyMesh.Identify("  payments  ")
	if emptyMesh.SelfName() != "payments" {
		t.Fatalf("expected payments, got %q", emptyMesh.SelfName())
	}

	// Register validation and negative Retries clamping
	if err := emptyMesh.Register(Config{Name: "", URL: "http://x"}); err == nil {
		t.Fatal("expected error for empty Name")
	}
	if err := emptyMesh.Register(Config{Name: "x", URL: ""}); err == nil {
		t.Fatal("expected error for empty URL")
	}
	if err := emptyMesh.Register(Config{Name: "x", URL: "http://x", Retries: -3}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, ok := emptyMesh.ResolvePrefix("nope.Fn"); ok {
		t.Fatal("expected ResolvePrefix false for unmatched prefix")
	}

	// Global package helpers (Default)
	prevDefault := Default
	Default = NewMesh("initial")
	t.Cleanup(func() { Default = prevDefault })

	Identify("global-gw")
	if SelfName() != "global-gw" {
		t.Fatalf("expected global-gw, got %q", SelfName())
	}
	nullSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"result":null}`))
	}))
	defer nullSrv.Close()
	if err := Register(Config{Name: "nullsvc", URL: nullSrv.URL, Secret: "s"}); err != nil {
		t.Fatalf("Register on Default failed: %v", err)
	}
	gotStr, err := Call[string](context.Background(), "nullsvc", "NullFn")
	if err != nil || gotStr != "" {
		t.Fatalf("expected empty string and nil err for null result, got %q err=%v", gotStr, err)
	}

	// CallOn decode error & CallRaw error propagation
	if _, err := CallOn[int](context.Background(), Default, "missing", "Fn"); err == nil {
		t.Fatal("expected unknown service error")
	}
	strSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true,"result":"not-an-int"}`))
	}))
	defer strSrv.Close()
	_ = Default.Register(Config{Name: "strsvc", URL: strSrv.URL, Secret: "s"})
	if _, err := CallOn[int](context.Background(), Default, "strsvc", "StrFn"); err == nil || !strings.Contains(err.Error(), "decode result") {
		t.Fatalf("expected decode error, got %v", err)
	}
}

func TestMeshCallRawAndForwarderErrors(t *testing.T) {
	t.Setenv("INTERNAL_SERVICE_KEY", "")

	m := NewMesh("caller")
	// Args nil, unmarshalable args, missing secret, bad URL
	_ = m.Register(Config{Name: "nosecret", URL: "http://127.0.0.1:1"})
	if _, err := m.CallRaw(context.Background(), "nosecret", "Fn", make(chan int)); err == nil {
		t.Fatal("expected json.Marshal error")
	}
	if _, err := m.CallRaw(context.Background(), "nosecret", "Fn", nil); err == nil {
		t.Fatal("expected SignToken error when secret missing")
	}
	_ = m.Register(Config{Name: "badurl", URL: "://invalid-url", Secret: "s"})
	if _, err := m.CallRaw(context.Background(), "badurl", "Fn", nil); err == nil {
		t.Fatal("expected NewRequestWithContext error for bad URL")
	}

	// Transport error, body read error, 500 error, invalid JSON, !OK with 200 and !OK with 422
	var mode atomic.Int32
	m.Client = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch mode.Load() {
			case 1:
				return nil, errors.New("dial failed")
			case 2:
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       errReader{},
					Header:     make(http.Header),
				}, nil
			case 3:
				return &http.Response{
					StatusCode: http.StatusInternalServerError,
					Body:       io.NopCloser(strings.NewReader("oops")),
					Header:     make(http.Header),
				}, nil
			case 4:
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader("not-json")),
					Header:     make(http.Header),
				}, nil
			case 5:
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(`{"ok":false,"error":"bad input","data":{"field":"x"}}`)),
					Header:     make(http.Header),
				}, nil
			case 6:
				return &http.Response{
					StatusCode: http.StatusUnprocessableEntity,
					Body:       io.NopCloser(strings.NewReader(`{"ok":false,"error":"validation failed"}`)),
					Header:     make(http.Header),
				}, nil
			default:
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(`{"ok":true,"result":{"ok":1}}`)),
					Header:     make(http.Header),
				}, nil
			}
		}),
	}
	_ = m.Register(Config{Name: "stub", URL: "http://stub/_lyn/rpc", Secret: "s", Prefixes: []string{"stub."}, Retries: 1})

	// 1: transport error -> generic 502 for the browser, detail only in the log
	var logged []string
	var logMu sync.Mutex
	m.Logf = func(format string, args ...any) {
		logMu.Lock()
		logged = append(logged, fmt.Sprintf(format, args...))
		logMu.Unlock()
	}
	mode.Store(1)
	if _, err := m.CallRaw(context.Background(), "stub", "stub.Fn", nil); err == nil || strings.Contains(err.Error(), "dial failed") || !strings.Contains(err.Error(), "unavailable") {
		t.Fatalf("expected generic transport error, got %v", err)
	}
	logMu.Lock()
	if len(logged) == 0 || !strings.Contains(logged[0], "dial failed") {
		t.Fatalf("expected transport detail logged, got %v", logged)
	}
	logMu.Unlock()

	// 2: body read error
	mode.Store(2)
	if _, err := m.CallRaw(context.Background(), "stub", "stub.Fn", nil); err == nil || strings.Contains(err.Error(), "read boom") {
		t.Fatalf("expected generic read error, got %v", err)
	}

	// 3: upstream 500 exhausts retries
	mode.Store(3)
	if _, err := m.CallRaw(context.Background(), "stub", "stub.Fn", nil); err == nil {
		t.Fatal("expected upstream 500 error")
	} else {
		var rpcErr *lyn.RpcError
		if !errors.As(err, &rpcErr) || rpcErr.Status != http.StatusInternalServerError {
			t.Fatalf("expected 500 RpcError, got %v", err)
		}
	}

	// 3b: ctx canceled during retry wait
	ctx, cancel := context.WithCancel(context.Background())
	var attempts atomic.Int32
	mCancel := NewMesh("caller")
	mCancel.Client = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if attempts.Add(1) == 1 {
				cancel()
			}
			return &http.Response{
				StatusCode: http.StatusBadGateway,
				Body:       io.NopCloser(strings.NewReader("")),
				Header:     make(http.Header),
			}, nil
		}),
	}
	_ = mCancel.Register(Config{Name: "slow", URL: "http://slow/_lyn/rpc", Secret: "s", Retries: 2})
	if _, err := mCancel.CallRaw(ctx, "slow", "Fn", nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled on retry wait, got %v", err)
	}

	// 4: invalid JSON
	mode.Store(4)
	if _, err := m.CallRaw(context.Background(), "stub", "stub.Fn", nil); err == nil || !strings.Contains(err.Error(), "Invalid JSON") {
		t.Fatalf("expected invalid JSON error, got %v", err)
	}

	// 5: !env.OK with HTTP 200 -> 400
	mode.Store(5)
	if _, err := m.CallRaw(context.Background(), "stub", "stub.Fn", nil); err == nil {
		t.Fatal("expected RpcError for !ok 200")
	} else {
		var rpcErr *lyn.RpcError
		if !errors.As(err, &rpcErr) || rpcErr.Status != http.StatusBadRequest {
			t.Fatalf("expected 400 RpcError, got %+v", err)
		}
	}

	// 6: !env.OK with HTTP 422 -> 422
	mode.Store(6)
	if _, err := m.CallRaw(context.Background(), "stub", "stub.Fn", nil); err == nil {
		t.Fatal("expected RpcError for 422")
	} else {
		var rpcErr *lyn.RpcError
		if !errors.As(err, &rpcErr) || rpcErr.Status != http.StatusUnprocessableEntity {
			t.Fatalf("expected 422 RpcError, got %+v", err)
		}
	}

	// AttachForwarder error paths
	reg := lyn.NewServerRegistry()
	m.AttachForwarder(reg)

	// Unknown prefix -> 404
	if _, rpcErr := reg.Fallback(context.Background(), nil, "unknown.Fn", nil); rpcErr == nil || rpcErr.Status != http.StatusNotFound {
		t.Fatalf("expected 404 RpcError for unknown prefix, got %+v", rpcErr)
	}

	// Upstream RpcError -> forwarded as-is
	mode.Store(6)
	if _, rpcErr := reg.Fallback(context.Background(), nil, "stub.Fn", json.RawMessage(`null`)); rpcErr == nil || rpcErr.Status != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 RpcError forwarded, got %+v", rpcErr)
	}

	// Upstream non-RpcError (transport error) -> 502 RpcError
	mode.Store(1)
	if _, rpcErr := reg.Fallback(context.Background(), nil, "stub.Fn", json.RawMessage(`[1,2]`)); rpcErr == nil || rpcErr.Status != http.StatusBadGateway {
		t.Fatalf("expected 502 RpcError for transport error, got %+v", rpcErr)
	}
}

func TestRouteMiddlewareClaimsPropagationF1_10(t *testing.T) {
	secret := "f1-10-shared-secret"
	mwName := "test_f1_10_service_auth"
	auth.RegisterMiddleware(mwName, RouteMiddleware(secret, "gateway"))

	app := lyn.NewApp()
	app.Routes = lyn.NewRouteTable()
	app.Server = lyn.NewServerRegistry()
	app.Enforcer = auth.Default
	app.Server.Enforcer = auth.Default

	// 1. RPC handler guarded by //lyn:middleware
	app.Server.Register("ledger.WhoAmI", lyn.ServerFuncMeta{
		Middleware: []string{mwName},
		Call: func(ctx context.Context, _ []json.RawMessage, _ map[string]json.RawMessage) (any, error) {
			c, ok := ClaimsFromContext(ctx)
			if !ok || c == nil {
				return nil, lyn.NewRpcError("missing claims in rpc ctx", http.StatusInternalServerError)
			}
			return map[string]any{"service": c.Service, "extra": c.Extra["trace"]}, nil
		},
	})

	// 2. GET endpoint guarded by //lyn:middleware
	app.Routes.RegisterEndpoint(lyn.EndpointRoute{
		Name:       "GET /api/whoami",
		Method:     http.MethodGet,
		Pattern:    "/api/whoami",
		Middleware: []string{mwName},
		Handle: func(ctx context.Context, _ map[string]string, _ url.Values, _ []byte) (any, error) {
			c, ok := ClaimsFromContext(ctx)
			if !ok {
				return nil, lyn.NewRpcError("missing claims in get ctx", http.StatusInternalServerError)
			}
			return map[string]any{"service": c.Service}, nil
		},
	})

	// 3. POST JSON endpoint guarded by //lyn:middleware
	app.Routes.RegisterEndpoint(lyn.EndpointRoute{
		Name:       "POST /api/json",
		Method:     http.MethodPost,
		Pattern:    "/api/json",
		Middleware: []string{mwName},
		Handle: func(ctx context.Context, _ map[string]string, _ url.Values, _ []byte) (any, error) {
			c, ok := ClaimsFromContext(ctx)
			if !ok {
				return nil, lyn.NewRpcError("missing claims in post json ctx", http.StatusInternalServerError)
			}
			return map[string]any{"service": c.Service}, nil
		},
	})

	// 4. POST multipart endpoint guarded by //lyn:middleware (ServeEndpoint replaces r via WithUploadedFiles)
	app.Routes.RegisterEndpoint(lyn.EndpointRoute{
		Name:       "POST /api/upload",
		Method:     http.MethodPost,
		Pattern:    "/api/upload",
		Middleware: []string{mwName},
		Handle: func(ctx context.Context, _ map[string]string, _ url.Values, _ []byte) (any, error) {
			c, ok := ClaimsFromContext(ctx)
			if !ok {
				return nil, lyn.NewRpcError("missing claims in multipart ctx", http.StatusInternalServerError)
			}
			f, hasFile := lyn.UploadedFileFromContext(ctx, "doc")
			if !hasFile || f.Name != "note.txt" {
				return nil, lyn.NewRpcError("missing uploaded file", http.StatusBadRequest)
			}
			return map[string]any{"service": c.Service, "file": f.Name}, nil
		},
	})

	tok, err := SignToken("gateway", secret, time.Minute, map[string]any{"trace": "t-123"})
	if err != nil {
		t.Fatalf("SignToken failed: %v", err)
	}

	// Verify RPC
	rpcBody := bytes.NewReader([]byte(`{"fn":"ledger.WhoAmI","args":[]}`))
	rpcReq := httptest.NewRequest(http.MethodPost, "http://example.test/_lyn/rpc", rpcBody)
	rpcReq.Host = "example.test"
	rpcReq.Header.Set("Content-Type", "application/json")
	rpcReq.Header.Set("X-Lyn-Rpc", "1")
	rpcReq.Header.Set("Authorization", "Bearer "+tok)
	rpcRec := httptest.NewRecorder()
	app.ServeHTTP(rpcRec, rpcReq)
	if rpcRec.Code != http.StatusOK || !strings.Contains(rpcRec.Body.String(), `"service":"gateway"`) || !strings.Contains(rpcRec.Body.String(), `"extra":"t-123"`) {
		t.Fatalf("expected RPC claims propagation, got %d: %s", rpcRec.Code, rpcRec.Body.String())
	}

	// Verify GET endpoint
	getReq := httptest.NewRequest(http.MethodGet, "http://example.test/api/whoami", nil)
	getReq.Header.Set("Authorization", "Bearer "+tok)
	getRec := httptest.NewRecorder()
	app.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK || !strings.Contains(getRec.Body.String(), `"service":"gateway"`) {
		t.Fatalf("expected GET endpoint claims propagation, got %d: %s", getRec.Code, getRec.Body.String())
	}

	// Verify POST JSON endpoint
	postReq := httptest.NewRequest(http.MethodPost, "http://example.test/api/json", strings.NewReader(`{"a":1}`))
	postReq.Header.Set("Content-Type", "application/json")
	postReq.Header.Set("Authorization", "Bearer "+tok)
	postRec := httptest.NewRecorder()
	app.ServeHTTP(postRec, postReq)
	if postRec.Code != http.StatusOK || !strings.Contains(postRec.Body.String(), `"service":"gateway"`) {
		t.Fatalf("expected POST JSON claims propagation, got %d: %s", postRec.Code, postRec.Body.String())
	}

	// Verify POST multipart endpoint
	var mpBuf bytes.Buffer
	mpw := multipart.NewWriter(&mpBuf)
	part, err := mpw.CreateFormFile("doc", "note.txt")
	if err != nil {
		t.Fatalf("CreateFormFile: %v", err)
	}
	_, _ = part.Write([]byte("hello"))
	_ = mpw.Close()
	mpReq := httptest.NewRequest(http.MethodPost, "http://example.test/api/upload", &mpBuf)
	mpReq.Header.Set("Content-Type", mpw.FormDataContentType())
	mpReq.Header.Set("Authorization", "Bearer "+tok)
	mpRec := httptest.NewRecorder()
	app.ServeHTTP(mpRec, mpReq)
	if mpRec.Code != http.StatusOK || !strings.Contains(mpRec.Body.String(), `"service":"gateway"`) {
		t.Fatalf("expected POST multipart claims propagation, got %d: %s", mpRec.Code, mpRec.Body.String())
	}

	// Verify ClaimsFromRequest works with global Middleware too, and ClearRequestClaims + nil edge cases
	if c, ok := ClaimsFromRequest(nil); ok || c != nil {
		t.Fatalf("expected nil, false for ClaimsFromRequest(nil)")
	}
	ClearRequestClaims(nil)
	mwReq := httptest.NewRequest(http.MethodGet, "/mw", nil)
	mwReq.Header.Set("Authorization", "Bearer "+tok)
	mwRec := httptest.NewRecorder()
	Middleware(secret, "gateway")(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, ok := ClaimsFromRequest(r)
		if !ok || c.Service != "gateway" {
			t.Errorf("expected ClaimsFromRequest under Middleware, got %+v %v", c, ok)
		}
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(mwRec, mwReq)
	if mwRec.Code != http.StatusOK {
		t.Fatalf("expected 200 under Middleware, got %d", mwRec.Code)
	}

	// Verify RouteMiddleware clears stale claims on failure and ClearRequestClaims works explicitly
	directReq := httptest.NewRequest(http.MethodGet, "/direct", nil)
	directReq = directReq.WithContext(lyn.WithHTTP(directReq.Context(), httptest.NewRecorder(), directReq))
	directReq.Header.Set("Authorization", "Bearer "+tok)
	rm := RouteMiddleware(secret, "gateway")
	if err := rm(httptest.NewRecorder(), directReq); err != nil {
		t.Fatalf("expected RouteMiddleware success: %v", err)
	}
	if c, ok := ClaimsFromRequest(directReq); !ok || c.Service != "gateway" {
		t.Fatalf("expected ClaimsFromRequest after RouteMiddleware, got %+v %v", c, ok)
	}
	ClearRequestClaims(directReq)
	if c, ok := ClaimsFromRequest(directReq); ok || c != nil {
		t.Fatalf("expected cleared claims, got %+v %v", c, ok)
	}

	// Bounded requestClaimsStore ring eviction & edge cases
	defStore := newRequestClaimsStore(0)
	if defStore.limit != 2048 {
		t.Fatalf("expected default limit 2048, got %d", defStore.limit)
	}
	small := newRequestClaimsStore(2)
	small.put(nil, nil)
	small.clear(nil)
	if c, ok := small.get(nil); ok || c != nil {
		t.Fatalf("expected nil get from store")
	}
	c1 := &Claims{Service: "s1", ExpiresAt: time.Now().Unix() + 60}
	r1 := httptest.NewRequest(http.MethodGet, "/1", nil)
	r1.Header.Set("Authorization", "Bearer t1")
	r2 := httptest.NewRequest(http.MethodGet, "/2", nil)
	r2.Header.Set("Authorization", "Bearer t2")
	small.put(r1, c1)
	small.put(r2, &Claims{Service: "s2", ExpiresAt: time.Now().Unix() + 60})
	// r1's keys (2 keys) were evicted when r2 inserted 2 keys into limit=2 ring
	if _, ok := small.get(r1); ok {
		t.Fatalf("expected r1 evicted from bounded ring")
	}
	if got, ok := small.get(r2); !ok || got.Service != "s2" {
		t.Fatalf("expected r2 present in ring, got %+v %v", got, ok)
	}
	// Clear removes orig request too when different from r
	origReq := httptest.NewRequest(http.MethodGet, "/orig", nil)
	origReq.Header.Set("Authorization", "Bearer t3")
	wrappedReq := origReq.WithContext(lyn.WithHTTP(origReq.Context(), httptest.NewRecorder(), origReq))
	small.put(wrappedReq, c1)
	small.clear(wrappedReq)
	if _, ok := small.get(origReq); ok {
		t.Fatalf("expected origReq cleared")
	}

	// Concurrent safety under -race
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodGet, "http://example.test/api/whoami", nil)
			req.Header.Set("Authorization", "Bearer "+tok)
			rec := httptest.NewRecorder()
			app.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Errorf("concurrent request failed: %d %s", rec.Code, rec.Body.String())
			}
		}()
	}
	wg.Wait()
}

func TestMeshMultiReplicaRoundRobinAndFailover(t *testing.T) {
	secret := "rr-secret"
	var hits [3]atomic.Int32
	var failFirst atomic.Bool

	makeServer := func(idx int) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits[idx].Add(1)
			if idx == 0 && failFirst.Load() {
				w.WriteHeader(http.StatusBadGateway)
				_, _ = w.Write([]byte("down"))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":     true,
				"result": map[string]any{"replica": idx, "hop": r.Header.Get(HeaderLynHops), "caller": r.Header.Get("X-Lyn-Service")},
			})
		}))
	}

	s0 := makeServer(0)
	defer s0.Close()
	s1 := makeServer(1)
	defer s1.Close()
	s2 := makeServer(2)
	defer s2.Close()

	// Test zero-value &Mesh{} initialization + URL + URLs dedup normalization
	var m Mesh
	m.Identify("gw")
	if err := m.Register(Config{
		Name:   "billing",
		URL:    "  " + s0.URL + "/_lyn/rpc  ",
		URLs:   []string{s0.URL + "/_lyn/rpc", "", s1.URL + "/_lyn/rpc", s2.URL + "/_lyn/rpc", s1.URL + "/_lyn/rpc"},
		Secret: secret,
	}); err != nil {
		t.Fatalf("Register multi-URL failed: %v", err)
	}

	cfg, ok := m.ResolveService("billing")
	if !ok || len(cfg.URLs) != 3 || cfg.URL != s0.URL+"/_lyn/rpc" {
		t.Fatalf("unexpected normalized config: ok=%v cfg=%+v", ok, cfg)
	}
	if !m.Has("billing") || m.Has("unknown") {
		t.Fatalf("Has() mismatch")
	}

	// 6 consecutive calls should hit replicas 0, 1, 2, 0, 1, 2 (2 each)
	seenReplicas := make([]int, 0, 6)
	for i := 0; i < 6; i++ {
		res, err := CallOn[map[string]any](context.Background(), &m, "billing", "billing.Ping")
		if err != nil {
			t.Fatalf("call %d failed: %v", i, err)
		}
		if res["hop"] != "1" || res["caller"] != "gw" {
			t.Fatalf("expected hop=1 caller=gw, got %+v", res)
		}
		seenReplicas = append(seenReplicas, int(res["replica"].(float64)))
	}
	wantOrder := []int{0, 1, 2, 0, 1, 2}
	if !reflect.DeepEqual(seenReplicas, wantOrder) {
		t.Fatalf("round-robin order mismatch: got %v want %v", seenReplicas, wantOrder)
	}

	// Failover: replica 0 returns 502 with Retries=0 -> automatically fails over to replica 1!
	failFirst.Store(true)
	res, err := CallOn[map[string]any](context.Background(), &m, "billing", "billing.Ping")
	if err != nil {
		t.Fatalf("expected automatic failover to replica 1, got err: %v", err)
	}
	if int(res["replica"].(float64)) != 1 {
		t.Fatalf("expected failover to replica 1, got %+v", res)
	}

	// Failover on transport error (dead replica URL -> live replica URL)
	mFailover := NewMesh("gw")
	if err := mFailover.Register(Config{
		Name:   "reports",
		URLs:   []string{"http://127.0.0.1:1/_lyn/rpc", s2.URL + "/_lyn/rpc"},
		Secret: secret,
	}); err != nil {
		t.Fatalf("Register reports failed: %v", err)
	}
	res2, err := CallOn[map[string]any](context.Background(), mFailover, "reports", "reports.Run")
	if err != nil || int(res2["replica"].(float64)) != 2 {
		t.Fatalf("expected transport failover to replica 2, got %+v err=%v", res2, err)
	}
}

func TestMeshHopLimitLoopProtection(t *testing.T) {
	secret := "hop-secret"

	// Helper unit checks
	if HopsFromRequest(nil) != 0 {
		t.Fatal("expected 0 for nil request")
	}
	if HopsFromContext(nil) != 0 {
		t.Fatal("expected 0 for nil context")
	}
	if HopsFromContext(WithHops(nil, -3)) != 0 {
		t.Fatal("expected negative hops clamped to 0")
	}
	rLegacy := httptest.NewRequest(http.MethodPost, "/_lyn/rpc", nil)
	rLegacy.Header.Set("X-Lyn-Hop", "3")
	if got := HopsFromRequest(rLegacy); got != 3 {
		t.Fatalf("expected X-Lyn-Hop fallback 3, got %d", got)
	}
	rBad := httptest.NewRequest(http.MethodPost, "/_lyn/rpc", nil)
	rBad.Header.Set(HeaderLynHops, "invalid")
	if got := HopsFromRequest(rBad); got != 0 {
		t.Fatalf("expected 0 for invalid hop header, got %d", got)
	}
	rNeg := httptest.NewRequest(http.MethodPost, "/_lyn/rpc", nil)
	rNeg.Header.Set(HeaderLynHops, "-2")
	if got := HopsFromRequest(rNeg); got != 0 {
		t.Fatalf("expected 0 for negative hop header, got %d", got)
	}

	// HopMiddleware & CheckHops
	mGuard := NewMesh("worker")
	mGuard.MaxHops = 3
	if mGuard.CheckHops(rLegacy) != nil {
		t.Fatalf("hop 3 should be allowed at maxHops=3")
	}
	mw := mGuard.HopMiddleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	recOK := httptest.NewRecorder()
	mw.ServeHTTP(recOK, rLegacy)
	if recOK.Code != http.StatusOK {
		t.Fatalf("expected 200 for hop 3, got %d", recOK.Code)
	}
	rOver := httptest.NewRequest(http.MethodPost, "/_lyn/rpc", nil)
	rOver.Header.Set(HeaderLynHops, "4")
	recLoop := httptest.NewRecorder()
	mw.ServeHTTP(recLoop, rOver)
	if recLoop.Code != http.StatusLoopDetected {
		t.Fatalf("expected 508 Loop Detected, got %d: %s", recLoop.Code, recLoop.Body.String())
	}

	// CallRaw increments X-Lyn-Hops from ctx/request and rejects at MaxHops
	var observedHop atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		observedHop.Store(r.Header.Get(HeaderLynHops))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"result":"ok"}`))
	}))
	defer srv.Close()

	m := NewMesh("relay")
	m.MaxHops = 3
	_ = m.Register(Config{Name: "next", URL: srv.URL + "/_lyn/rpc", Secret: secret, Prefixes: []string{"next."}})

	// Incoming request at hop 2 -> outgoing hop 3
	inReq := httptest.NewRequest(http.MethodPost, "/_lyn/rpc", nil)
	inReq.Header.Set(HeaderLynHops, "2")
	ctx2 := lyn.WithHTTP(context.Background(), httptest.NewRecorder(), inReq)
	if _, err := m.CallRaw(ctx2, "next", "next.Do", nil); err != nil {
		t.Fatalf("hop 2 -> 3 should succeed, got %v", err)
	}
	if observedHop.Load() != "3" {
		t.Fatalf("expected outgoing X-Lyn-Hops=3, got %v", observedHop.Load())
	}

	// At hop 3 (== MaxHops=3), forwarding must fail with 508 Loop Detected
	_, err := m.CallRaw(WithHops(context.Background(), 3), "next", "next.Do", nil)
	var rpcErr *lyn.RpcError
	if !errors.As(err, &rpcErr) || rpcErr.Status != http.StatusLoopDetected {
		t.Fatalf("expected 508 Loop Detected from CallRaw, got %v", err)
	}

	// AttachForwarder rejects incoming hop >= MaxHops and propagates hops < MaxHops
	reg := lyn.NewServerRegistry()
	m.AttachForwarder(reg)

	reqAtLimit := httptest.NewRequest(http.MethodPost, "/_lyn/rpc", nil)
	reqAtLimit.Header.Set(HeaderLynHops, "3")
	if _, fErr := reg.Fallback(context.Background(), reqAtLimit, "next.Do", nil); fErr == nil || fErr.Status != http.StatusLoopDetected {
		t.Fatalf("expected 508 from AttachForwarder, got %+v", fErr)
	}
	// Context hop higher than request hop
	if _, fErr := reg.Fallback(WithHops(context.Background(), 3), nil, "next.Do", nil); fErr == nil || fErr.Status != http.StatusLoopDetected {
		t.Fatalf("expected 508 from AttachForwarder via ctx hops, got %+v", fErr)
	}
	// Propagates hop 1 -> 2 via AttachForwarder
	reqHop1 := httptest.NewRequest(http.MethodPost, "/_lyn/rpc", nil)
	reqHop1.Header.Set(HeaderLynHops, "1")
	if _, fErr := reg.Fallback(context.Background(), reqHop1, "next.Do", nil); fErr != nil {
		t.Fatalf("expected hop 1 -> 2 forward success, got %+v", fErr)
	}
	if observedHop.Load() != "2" {
		t.Fatalf("expected outgoing X-Lyn-Hops=2 via AttachForwarder, got %v", observedHop.Load())
	}

	// Upstream returns HTTP 508 -> immediate 508 without retrying
	var loopHits atomic.Int32
	loopSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := loopHits.Add(1)
		w.WriteHeader(http.StatusLoopDetected)
		if n == 1 {
			_, _ = w.Write([]byte(`{"ok":false,"error":"custom loop detected"}`))
		} else {
			_, _ = w.Write([]byte("plain loop"))
		}
	}))
	defer loopSrv.Close()
	m508 := NewMesh("gw")
	_ = m508.Register(Config{Name: "loop", URL: loopSrv.URL, Secret: secret, Retries: 3})
	_, err508 := m508.CallRaw(context.Background(), "loop", "loop.Fn", nil)
	if !errors.As(err508, &rpcErr) || rpcErr.Status != http.StatusLoopDetected || rpcErr.Message != "custom loop detected" {
		t.Fatalf("expected 508 with custom message, got %v", err508)
	}
	if loopHits.Load() != 1 {
		t.Fatalf("expected 508 not to retry, got %d hits", loopHits.Load())
	}
	_, err508Plain := m508.CallRaw(context.Background(), "loop", "loop.Fn", nil)
	if !errors.As(err508Plain, &rpcErr) || rpcErr.Status != http.StatusLoopDetected {
		t.Fatalf("expected 508 fallback message, got %v", err508Plain)
	}
}

func TestParseSplitServicesBootFromEnvAndSplitForwarding(t *testing.T) {
	// ParseSplitServices empty, JSON (array + string + blank key), compact, and errors
	empty, err := ParseSplitServices("   ")
	if err != nil || len(empty) != 0 {
		t.Fatalf("expected empty map, got %v err=%v", empty, err)
	}

	jsonMap, err := ParseSplitServices(`{"billing":["http://10.0.0.11:8081/_lyn/rpc","http://10.0.0.12:8081/_lyn/rpc"],"reports":"http://10.0.0.13:8082/_lyn/rpc","  ":["http://skip"]}`)
	if err != nil {
		t.Fatalf("ParseSplitServices JSON failed: %v", err)
	}
	if len(jsonMap["billing"]) != 2 || len(jsonMap["reports"]) != 1 || len(jsonMap) != 2 {
		t.Fatalf("unexpected JSON split map: %+v", jsonMap)
	}

	compactMap, err := ParseSplitServices(`billing=http://127.0.0.1:8081/_lyn/rpc, http://127.0.0.1:8082/_lyn/rpc; ; reports=http://127.0.0.1:8083/_lyn/rpc;`)
	if err != nil {
		t.Fatalf("ParseSplitServices compact failed: %v", err)
	}
	if len(compactMap["billing"]) != 2 || len(compactMap["reports"]) != 1 {
		t.Fatalf("unexpected compact split map: %+v", compactMap)
	}

	for _, bad := range []string{
		`{not-json`,
		`{"billing":123}`,
		`billing-without-equals`,
		`=http://127.0.0.1:8081/_lyn/rpc`,
	} {
		if _, err := ParseSplitServices(bad); err == nil {
			t.Fatalf("expected ParseSplitServices error for %q", bad)
		}
	}

	// BootFromEnv no-op when unset
	t.Setenv("LYN_SERVICE", "")
	t.Setenv("LYN_SPLIT_SERVICES", "")
	t.Setenv("INTERNAL_SERVICE_KEY", "")
	noopMesh := NewMesh("app")
	if err := noopMesh.BootFromEnv(nil); err != nil {
		t.Fatalf("noop BootFromEnv failed: %v", err)
	}
	noopMesh.WrapRegistryForSplit(nil)

	// Isolated worker boot: LYN_SERVICE=billing sets ActiveService and IsIsolated
	t.Cleanup(func() { auth.SetIdentitySource(nil) })
	t.Setenv("LYN_SERVICE", "billing")
	t.Setenv("INTERNAL_SERVICE_KEY", "split-key")
	workerReg := lyn.NewServerRegistry()
	workerReg.Register("billing.Charge", lyn.ServerFuncMeta{
		Service: "billing",
		Call: func(ctx context.Context, pos []json.RawMessage, named map[string]json.RawMessage) (any, error) {
			var amt float64
			if err := lyn.DecodeArg(pos, named, 0, "amount", &amt); err != nil {
				return nil, err
			}
			if amt < 0 {
				return nil, lyn.NewRpcError("negative amount", http.StatusUnprocessableEntity)
			}
			if amt == 0 {
				return nil, nil
			}
			c, _ := ClaimsFromContext(ctx)
			caller := ""
			if c != nil {
				caller = c.Service
			}
			return map[string]any{"charged": amt, "worker": "billing", "caller": caller}, nil
		},
	})
	workerReg.Register("reports.Export", lyn.ServerFuncMeta{
		Service: "reports",
		Call: func(ctx context.Context, _ []json.RawMessage, _ map[string]json.RawMessage) (any, error) {
			return "local-report", nil
		},
	})
	workerMesh := NewMesh("app")
	if err := workerMesh.BootFromEnv(workerReg); err != nil {
		t.Fatalf("worker BootFromEnv failed: %v", err)
	}
	if workerMesh.SelfName() != "billing" || !workerMesh.IsIsolated() || workerReg.ActiveService != "billing" {
		t.Fatalf("unexpected worker boot state: self=%s iso=%v active=%s", workerMesh.SelfName(), workerMesh.IsIsolated(), workerReg.ActiveService)
	}

	// Host the billing worker over HTTP
	billingSrv := httptest.NewServer(Middleware("split-key", "gateway")(http.HandlerFunc(workerReg.HandleHTTP)))
	defer billingSrv.Close()

	// Gateway boot using JSON LYN_SPLIT_SERVICES + package-level Default helpers
	prevDefault := Default
	Default = NewMesh("app")
	t.Cleanup(func() { Default = prevDefault })

	t.Setenv("LYN_SERVICE", "gateway")
	t.Setenv("LYN_SPLIT_SERVICES", `{"gateway":["http://127.0.0.1:8080/_lyn/rpc"],"billing":["`+billingSrv.URL+`/_lyn/rpc"],"dead":["http://127.0.0.1:1/_lyn/rpc"]}`)
	t.Setenv("INTERNAL_SERVICE_KEY", "split-key")

	gwReg := lyn.NewServerRegistry()
	gwReg.ActiveService = "stale"
	gwReg.Register("billing.Charge", lyn.ServerFuncMeta{
		Service: "billing",
		Call: func(ctx context.Context, _ []json.RawMessage, _ map[string]json.RawMessage) (any, error) {
			return nil, errors.New("should not execute locally on gateway")
		},
	})
	gwReg.Register("dead.Ping", lyn.ServerFuncMeta{
		Service: "dead",
		Call: func(ctx context.Context, _ []json.RawMessage, _ map[string]json.RawMessage) (any, error) {
			return "local", nil
		},
	})
	gwReg.Register("unsplit.Run", lyn.ServerFuncMeta{
		Service: "unsplit",
		Call: func(ctx context.Context, _ []json.RawMessage, _ map[string]json.RawMessage) (any, error) {
			return "local-unsplit", nil
		},
	})
	gwReg.Register("app.Hello", lyn.ServerFuncMeta{
		Call: func(ctx context.Context, _ []json.RawMessage, _ map[string]json.RawMessage) (any, error) {
			return "hello-gateway", nil
		},
	})

	if err := BootFromEnv(gwReg); err != nil {
		t.Fatalf("gateway BootFromEnv failed: %v", err)
	}
	if SelfName() != "gateway" || IsIsolated() || gwReg.ActiveService != "" {
		t.Fatalf("unexpected gateway state: self=%s iso=%v active=%q", SelfName(), IsIsolated(), gwReg.ActiveService)
	}
	if Has("gateway") || !Has("billing") {
		t.Fatalf("expected gateway skipped and billing registered")
	}
	if _, ok := ResolveService("billing"); !ok {
		t.Fatal("expected ResolveService(billing) true")
	}
	svcs := Services()
	if len(svcs) != 2 || svcs[0].Name != "billing" || !svcs[0].Signed || svcs[0].Replicas != 1 {
		t.Fatalf("unexpected Services(): %+v", svcs)
	}

	callRPC := func(payload string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "http://example.test/_lyn/rpc", strings.NewReader(payload))
		req.Host = "example.test"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Lyn-Rpc", "1")
		rec := httptest.NewRecorder()
		gwReg.HandleHTTP(rec, req)
		return rec
	}

	// 1. Positional args forwarded to remote billing worker!
	recPos := callRPC(`{"fn":"billing.Charge","args":[75.25]}`)
	if recPos.Code != http.StatusOK || !strings.Contains(recPos.Body.String(), `"worker":"billing"`) || !strings.Contains(recPos.Body.String(), `"caller":"gateway"`) {
		t.Fatalf("expected forwarded positional RPC, got %d: %s", recPos.Code, recPos.Body.String())
	}
	// 2. Named args forwarded to remote billing worker!
	recNamed := callRPC(`{"fn":"billing.Charge","args":{"amount":19.5}}`)
	if recNamed.Code != http.StatusOK || !strings.Contains(recNamed.Body.String(), `19.5`) {
		t.Fatalf("expected forwarded named RPC, got %d: %s", recNamed.Code, recNamed.Body.String())
	}
	// 3. Null result forwarded cleanly!
	recNull := callRPC(`{"fn":"billing.Charge","args":[0]}`)
	if recNull.Code != http.StatusOK || !strings.Contains(recNull.Body.String(), `"result":null`) {
		t.Fatalf("expected null result RPC, got %d: %s", recNull.Code, recNull.Body.String())
	}
	// 4. Upstream *lyn.RpcError (422) preserved!
	rec422 := callRPC(`{"fn":"billing.Charge","args":[-5]}`)
	if rec422.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 from remote worker, got %d: %s", rec422.Code, rec422.Body.String())
	}
	// 5. Transport error on unreachable split service -> 502!
	recDead := callRPC(`{"fn":"dead.Ping","args":[]}`)
	if recDead.Code != http.StatusBadGateway || strings.Contains(recDead.Body.String(), "127.0.0.1") || strings.Contains(recDead.Body.String(), "dial") {
		t.Fatalf("expected 502 for unreachable split service, got %d: %s", recDead.Code, recDead.Body.String())
	}
	// 6. Local & unsplit functions execute locally!
	recLocal := callRPC(`{"fn":"app.Hello","args":[]}`)
	if recLocal.Code != http.StatusOK || !strings.Contains(recLocal.Body.String(), `"hello-gateway"`) {
		t.Fatalf("expected local execution for app.Hello, got %d: %s", recLocal.Code, recLocal.Body.String())
	}
	recUnsplit := callRPC(`{"fn":"unsplit.Run","args":[]}`)
	if recUnsplit.Code != http.StatusOK || !strings.Contains(recUnsplit.Body.String(), `"local-unsplit"`) {
		t.Fatalf("expected local execution for unsplit.Run, got %d: %s", recUnsplit.Code, recUnsplit.Body.String())
	}

	// BootFromEnv returns error on malformed LYN_SPLIT_SERVICES
	t.Setenv("LYN_SPLIT_SERVICES", `{bad-json`)
	if err := NewMesh("app").BootFromEnv(nil); err == nil {
		t.Fatal("expected BootFromEnv error on bad JSON")
	}

	// DiscoverServices
	if len(DiscoverServices(nil)) != 0 {
		t.Fatal("expected empty DiscoverServices(nil)")
	}
	disc := DiscoverServices(gwReg)
	if !reflect.DeepEqual(disc["billing"], []string{"billing.Charge"}) || !reflect.DeepEqual(disc["dead"], []string{"dead.Ping"}) || len(disc) != 3 {
		t.Fatalf("unexpected DiscoverServices: %+v", disc)
	}
}

func TestSplitPlanDeterministic(t *testing.T) {
	plan := SplitPlan([]string{"reports", "billing", " ", "billing"}, 2, 8080)
	if plan.BasePort != 8080 || plan.Replicas != 2 {
		t.Fatalf("unexpected plan header: %+v", plan)
	}
	if !reflect.DeepEqual(plan.Services, []string{"billing", "reports"}) {
		t.Fatalf("expected sorted deduplicated services, got %v", plan.Services)
	}
	wantCmds := []string{
		"LYN_SERVICE=billing LYN_ADDR=127.0.0.1:8081",
		"LYN_SERVICE=billing LYN_ADDR=127.0.0.1:8082",
		"LYN_SERVICE=reports LYN_ADDR=127.0.0.1:8083",
		"LYN_SERVICE=reports LYN_ADDR=127.0.0.1:8084",
	}
	if !reflect.DeepEqual(plan.WorkerCommands, wantCmds) {
		t.Fatalf("unexpected worker commands:\ngot:  %v\nwant: %v", plan.WorkerCommands, wantCmds)
	}
	if len(plan.Workers) != 4 || plan.Workers[0].Port != 8081 || plan.Workers[3].Port != 8084 {
		t.Fatalf("unexpected workers: %+v", plan.Workers)
	}
	parsed, err := ParseSplitServices(plan.SplitServicesJSON)
	if err != nil {
		t.Fatalf("SplitServicesJSON should parse cleanly: %v", err)
	}
	if !reflect.DeepEqual(parsed, plan.ReplicaURLs) {
		t.Fatalf("parsed JSON %+v != ReplicaURLs %+v", parsed, plan.ReplicaURLs)
	}
	if plan.GatewayEnv["LYN_SERVICE"] != "gateway" || plan.GatewayEnv["LYN_ADDR"] != "127.0.0.1:8080" || plan.GatewayEnv["LYN_SPLIT_SERVICES"] != plan.SplitServicesJSON {
		t.Fatalf("unexpected GatewayEnv: %+v", plan.GatewayEnv)
	}

	// Default clamping for replicas <= 0 and basePort <= 0
	defPlan := SplitPlan([]string{"ai"}, 0, 0)
	if defPlan.BasePort != 8080 || defPlan.Replicas != 1 || len(defPlan.Workers) != 1 || defPlan.Workers[0].Port != 8081 {
		t.Fatalf("unexpected default clamped plan: %+v", defPlan)
	}
}
