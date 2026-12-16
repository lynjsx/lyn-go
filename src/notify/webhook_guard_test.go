package notify_test

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lyn-framework/lyn-go/src/notify"
)

func webhookNotif() notify.Notification {
	return notify.Notification{Title: "t", Body: "b", Channels: []string{"webhook"}}
}

// Regression: webhooks to loopback/internal hosts were delivered (SSRF), via the default client,
// via a caller-supplied client and via hostnames that resolve to loopback.
func TestWebhookBlocksLoopbackSSRF(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
	}))
	defer srv.Close()
	ctx := context.Background()
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))

	cases := []struct {
		name string
		d    *notify.Dispatcher
		url  string
	}{
		{"default-client-ip", &notify.Dispatcher{}, srv.URL + "/admin/reset"},
		{"default-client-hostname", &notify.Dispatcher{}, "http://localhost:" + port + "/x"},
		{"custom-client-ip", &notify.Dispatcher{HTTPClient: srv.Client()}, srv.URL},
		{"custom-client-hostname", &notify.Dispatcher{HTTPClient: &http.Client{}}, "http://localhost:" + port},
	}
	for _, tc := range cases {
		err := tc.d.Send(ctx, notify.Recipient{WebhookURL: tc.url}, webhookNotif())
		if !errors.Is(err, notify.ErrBlockedWebhookAddress) {
			t.Fatalf("%s: expected ErrBlockedWebhookAddress, got %v", tc.name, err)
		}
	}
	if err := notify.Send(ctx, notify.Recipient{WebhookURL: srv.URL}, webhookNotif()); !errors.Is(err, notify.ErrBlockedWebhookAddress) {
		t.Fatalf("package Default must block loopback, got %v", err)
	}
	if n := atomic.LoadInt32(&hits); n != 0 {
		t.Fatalf("internal server was reached %d times", n)
	}

	// Opt-out for local development keeps working.
	ok := &notify.Dispatcher{AllowPrivateWebhooks: true}
	if err := ok.Send(ctx, notify.Recipient{WebhookURL: srv.URL}, webhookNotif()); err != nil {
		t.Fatalf("AllowPrivateWebhooks should permit loopback: %v", err)
	}
}

func TestWebhookRejectsNonHTTPSchemes(t *testing.T) {
	for _, u := range []string{"file:///etc/passwd", "gopher://127.0.0.1:70/x", "ftp://example.com/"} {
		d := &notify.Dispatcher{AllowPrivateWebhooks: true}
		err := d.Send(context.Background(), notify.Recipient{WebhookURL: u}, webhookNotif())
		if err == nil || !strings.Contains(err.Error(), "unsupported URL scheme") {
			t.Fatalf("%s: expected scheme error, got %v", u, err)
		}
	}
}

// Regression: a caller-supplied client without Timeout (or HTTPClient == nil on a custom Dispatcher)
// could hang forever on a slow webhook.
func TestWebhookAlwaysBoundedByTimeout(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(release)

	for _, d := range []*notify.Dispatcher{
		{HTTPClient: &http.Client{}, AllowPrivateWebhooks: true, WebhookTimeout: 100 * time.Millisecond},
		{AllowPrivateWebhooks: true, WebhookTimeout: 100 * time.Millisecond},
	} {
		start := time.Now()
		err := d.Send(context.Background(), notify.Recipient{WebhookURL: srv.URL}, webhookNotif())
		if err == nil || time.Since(start) > 3*time.Second {
			t.Fatalf("expected timeout error promptly, got %v after %v", err, time.Since(start))
		}
	}
}

func TestSafeHTTPClientDefaults(t *testing.T) {
	if c := notify.SafeHTTPClient(0); c.Timeout != notify.DefaultWebhookTimeout || c.CheckRedirect == nil {
		t.Fatalf("unexpected safe client: %+v", c)
	}
	if c := notify.SafeHTTPClient(time.Second); c.Timeout != time.Second {
		t.Fatalf("custom timeout not applied: %v", c.Timeout)
	}
}

func TestIsPublicIP(t *testing.T) {
	blocked := []string{
		"127.0.0.1", "::1", "10.1.2.3", "172.16.0.1", "192.168.1.1", "169.254.169.254", "fe80::1",
		"fc00::1", "fd12::1", "0.0.0.0", "::", "224.0.0.1", "ff02::1", "100.64.0.1", "100.127.255.254",
		"255.255.255.255", "::ffff:127.0.0.1", "::ffff:10.0.0.1", "64:ff9b::7f00:1", "64:ff9b::a9fe:a9fe",
		"198.18.0.1", "192.0.0.1", "2001:db8::1",
	}
	for _, s := range blocked {
		if notify.IsPublicIP(net.ParseIP(s)) {
			t.Fatalf("%s should be blocked", s)
		}
	}
	for _, s := range []string{"8.8.8.8", "1.1.1.1", "100.128.0.1", "2606:4700:4700::1111", "64:ff9b::808:808"} {
		if !notify.IsPublicIP(net.ParseIP(s)) {
			t.Fatalf("%s should be public", s)
		}
	}
	if notify.IsPublicIP(nil) {
		t.Fatal("nil IP must not be public")
	}
}
