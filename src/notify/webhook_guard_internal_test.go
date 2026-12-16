package notify

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func portOf(t *testing.T, rawURL string) string {
	t.Helper()
	_, p, err := net.SplitHostPort(strings.TrimPrefix(rawURL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// allowOnlyPort swaps the address guard so only the given port counts as "public".
func allowOnlyPort(t *testing.T, port string) {
	t.Helper()
	orig := addressGuard
	addressGuard = func(address string) error {
		if _, p, _ := net.SplitHostPort(address); p == port {
			return nil
		}
		return orig(address)
	}
	t.Cleanup(func() { addressGuard = orig })
}

// Regression: a public webhook that redirects to an internal address was followed.
func TestWebhookRedirectToInternalBlocked(t *testing.T) {
	var internalHits int32
	internal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&internalHits, 1)
	}))
	defer internal.Close()
	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, internal.URL+"/latest/meta-data/iam", http.StatusTemporaryRedirect)
	}))
	defer redir.Close()
	allowOnlyPort(t, portOf(t, redir.URL))

	var userCheckCalls int32
	custom := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		atomic.AddInt32(&userCheckCalls, 1)
		return nil
	}}
	for _, d := range []*Dispatcher{{}, {HTTPClient: custom}, {HTTPClient: &http.Client{}}} {
		err := d.postWebhook(context.Background(), redir.URL, []byte(`{}`))
		if !errors.Is(err, ErrBlockedWebhookAddress) {
			t.Fatalf("expected redirect to internal host to be blocked, got %v", err)
		}
	}
	if n := atomic.LoadInt32(&internalHits); n != 0 {
		t.Fatalf("internal server reached %d times via redirect", n)
	}
	if custom.CheckRedirect == nil || atomic.LoadInt32(&userCheckCalls) != 0 {
		t.Fatal("caller's client must not be mutated and its CheckRedirect only runs after the guard")
	}
}

func TestWebhookRedirectChainsAndUserCheck(t *testing.T) {
	var final int32
	srv := httptest.NewServer(nil)
	defer srv.Close()
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/loop":
			http.Redirect(w, r, srv.URL+"/loop", http.StatusTemporaryRedirect)
		case "/ftp":
			http.Redirect(w, r, "ftp://example.com/x", http.StatusTemporaryRedirect)
		case "/once":
			http.Redirect(w, r, srv.URL+"/final", http.StatusTemporaryRedirect)
		default:
			atomic.AddInt32(&final, 1)
		}
	})
	allowOnlyPort(t, portOf(t, srv.URL))
	ctx := context.Background()

	for _, d := range []*Dispatcher{{}, {HTTPClient: &http.Client{}}} {
		if err := d.postWebhook(ctx, srv.URL+"/loop", nil); err == nil || !strings.Contains(err.Error(), "stopped after 5 redirects") {
			t.Fatalf("expected redirect cap, got %v", err)
		}
		if err := d.postWebhook(ctx, srv.URL+"/ftp", nil); err == nil || !strings.Contains(err.Error(), "unsupported URL scheme") {
			t.Fatalf("expected scheme error on redirect, got %v", err)
		}
		if err := d.postWebhook(ctx, srv.URL+"/once", nil); err != nil {
			t.Fatalf("allowed redirect failed: %v", err)
		}
	}
	userErr := errors.New("user says no")
	d := &Dispatcher{HTTPClient: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return userErr }}}
	if err := d.postWebhook(ctx, srv.URL+"/once", nil); !errors.Is(err, userErr) {
		t.Fatalf("expected caller CheckRedirect error, got %v", err)
	}
	if atomic.LoadInt32(&final) != 2 {
		t.Fatalf("expected 2 final deliveries, got %d", final)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestPreflightHostnameResolution(t *testing.T) {
	origLookup := lookupIPAddr
	defer func() { lookupIPAddr = origLookup }()
	lookupIPAddr = func(_ context.Context, host string) ([]net.IPAddr, error) {
		switch host {
		case "public.test":
			return []net.IPAddr{{IP: net.ParseIP("93.184.216.34")}}, nil
		case "mixed.test":
			return []net.IPAddr{{IP: net.ParseIP("93.184.216.34")}, {IP: net.ParseIP("10.0.0.5")}}, nil
		}
		return nil, errors.New("no such host")
	}
	var seen int32
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		atomic.AddInt32(&seen, 1)
		return &http.Response{StatusCode: 204, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
	})}
	d := &Dispatcher{HTTPClient: client}
	ctx := context.Background()
	if err := d.postWebhook(ctx, "https://public.test/hook", nil); err != nil {
		t.Fatalf("public host should pass: %v", err)
	}
	if err := d.postWebhook(ctx, "https://mixed.test/hook", nil); !errors.Is(err, ErrBlockedWebhookAddress) {
		t.Fatalf("any private address must block, got %v", err)
	}
	if err := d.postWebhook(ctx, "http://missing.test/hook", nil); err == nil || !strings.Contains(err.Error(), "resolve") {
		t.Fatalf("expected resolve error, got %v", err)
	}
	if atomic.LoadInt32(&seen) != 1 {
		t.Fatalf("expected exactly one delivery, got %d", seen)
	}
}

func TestAddressGuardMalformed(t *testing.T) {
	if err := addressGuard("no-port"); !errors.Is(err, ErrBlockedWebhookAddress) {
		t.Fatalf("expected malformed address to be blocked, got %v", err)
	}
	if err := addressGuard("[2606:4700:4700::1111]:443"); err != nil {
		t.Fatalf("public v6 should pass: %v", err)
	}
}
