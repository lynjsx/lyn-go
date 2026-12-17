package notify

import (
	"context"
	"net"
	"strings"
	"testing"
)

// H-40: a webhook URL is a credential (Slack, Discord, ...), so a failed delivery must not repeat it in
// an error that ends up in logs and failed-job records.
func TestH40WebhookErrorsDoNotContainTheURL(t *testing.T) {
	for _, u := range []string{"https://127.0.0.1:1/services/SECRET-TOKEN", "https://example.invalid:bad/services/SECRET-TOKEN"} {
		err := (&Dispatcher{}).postWebhook(context.Background(), u, []byte(`{}`))
		if err == nil {
			t.Fatalf("%s: delivered", u)
		}
		if strings.Contains(err.Error(), "SECRET-TOKEN") {
			t.Errorf("error repeats the webhook's secret URL: %v", err)
		}
	}
}

// Addresses that wrap or tunnel to an internal IPv4 address are not public.
func TestPublicIPRejectsTunnelledAddresses(t *testing.T) {
	for _, ip := range []string{"2002:7f00:1::", "2002:a9fe:a9fe::1", "::127.0.0.1", "::a9fe:a9fe", "2001:0:4136:e378:8000:63bf:3fff:fdd2", "fec0::1"} {
		if IsPublicIP(net.ParseIP(ip)) {
			t.Errorf("%s counts as public", ip)
		}
	}
	for _, ip := range []string{"8.8.8.8", "2001:4860:4860::8888", "2606:4700:4700::1111"} {
		if !IsPublicIP(net.ParseIP(ip)) {
			t.Errorf("%s counts as private", ip)
		}
	}
}
