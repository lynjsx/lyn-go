package notify

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"syscall"
	"time"
)

// DefaultWebhookTimeout bounds every webhook delivery when Dispatcher.WebhookTimeout is zero.
const DefaultWebhookTimeout = 10 * time.Second

// maxWebhookRedirects caps the redirect chain followed by webhook deliveries.
const maxWebhookRedirects = 5

// ErrBlockedWebhookAddress is returned (wrapped) when a webhook URL resolves to a loopback, private,
// link-local, CGNAT, multicast or otherwise non-public address and AllowPrivateWebhooks is false.
var ErrBlockedWebhookAddress = errors.New("notify webhook: destination address is not public")

var blockedNets = func() []*net.IPNet {
	var out []*net.IPNet
	for _, cidr := range []string{
		"0.0.0.0/8",      // "this" network
		"100.64.0.0/10",  // CGNAT (RFC 6598)
		"192.0.0.0/24",   // IETF protocol assignments
		"198.18.0.0/15",  // benchmarking
		"240.0.0.0/4",    // reserved + limited broadcast
		"64:ff9b:1::/48", // local-use NAT64
		"2001:db8::/32",  // documentation
		"100::/64",       // discard-only
		"2001::/32",      // Teredo: carries an IPv4 destination
		"2002::/16",      // 6to4: carries an IPv4 destination
		"::/96",          // IPv4-compatible (deprecated)
		"fec0::/10",      // site-local (deprecated)
	} {
		_, n, _ := net.ParseCIDR(cidr)
		out = append(out, n)
	}
	return out
}()

var nat64 = func() *net.IPNet { _, n, _ := net.ParseCIDR("64:ff9b::/96"); return n }()

// IsPublicIP reports whether ip is a globally routable unicast address that webhooks may reach.
// Loopback, RFC 1918/ULA private, link-local, unspecified, multicast, CGNAT (100.64/10) and other
// reserved ranges are rejected; NAT64 (64:ff9b::/96) addresses are judged by their embedded IPv4.
func IsPublicIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	} else if nat64.Contains(ip) {
		return IsPublicIP(net.IP(ip[12:16]))
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsUnspecified() || ip.IsMulticast() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsInterfaceLocalMulticast() {
		return false
	}
	for _, n := range blockedNets {
		if n.Contains(ip) {
			return false
		}
	}
	return true
}

// addressGuard validates a resolved "ip:port" dial address (overridable in internal tests).
var addressGuard = func(address string) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrBlockedWebhookAddress, err)
	}
	ip := net.ParseIP(strings.TrimSuffix(strings.TrimPrefix(host, "["), "]"))
	if !IsPublicIP(ip) {
		return fmt.Errorf("%w (%s)", ErrBlockedWebhookAddress, host)
	}
	return nil
}

// lookupIPAddr resolves hostnames for pre-flight checks of caller-supplied HTTP clients.
var lookupIPAddr = net.DefaultResolver.LookupIPAddr

// SafeHTTPClient returns an *http.Client for delivering requests to user-supplied URLs: every dial is
// checked after DNS resolution (so DNS rebinding and redirects to internal hosts are rejected), proxies
// from the environment are ignored (a proxy would resolve the target on our behalf), redirects are
// capped and restricted to http/https, and the client always has a timeout (DefaultWebhookTimeout when
// timeout <= 0). Wrap its Transport (e.g. with trace.HTTPClient) to keep the protection.
func SafeHTTPClient(timeout time.Duration) *http.Client {
	if timeout <= 0 {
		timeout = DefaultWebhookTimeout
	}
	dialer := &net.Dialer{
		Timeout: timeout,
		Control: func(_, address string, _ syscall.RawConn) error {
			return addressGuard(address)
		},
	}
	tr := &http.Transport{
		Proxy:                 nil,
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          32,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   timeout,
		ResponseHeaderTimeout: timeout,
	}
	return &http.Client{Timeout: timeout, Transport: tr, CheckRedirect: checkRedirect(false)}
}

// checkRedirect caps redirects, restricts schemes and (for caller-supplied clients, whose dialer
// we do not control) re-validates every redirect target's resolved addresses.
func checkRedirect(preflight bool) func(req *http.Request, via []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		if len(via) >= maxWebhookRedirects {
			return fmt.Errorf("notify webhook: stopped after %d redirects", maxWebhookRedirects)
		}
		if err := checkScheme(req.URL); err != nil {
			return err
		}
		if preflight {
			return preflightHost(req.Context(), req.URL)
		}
		return nil
	}
}

// withoutURL drops the URL that net/http puts in its errors: a webhook URL usually contains its secret,
// and these errors reach logs and failed-job records.
func withoutURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

func checkScheme(u *url.URL) error {
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("notify webhook: unsupported URL scheme %q", u.Scheme)
	}
	return nil
}

// preflightHost resolves u's host and rejects it when any address is not public.
func preflightHost(ctx context.Context, u *url.URL) error {
	host, port := u.Hostname(), u.Port()
	if port == "" {
		port = "80"
		if u.Scheme == "https" {
			port = "443"
		}
	}
	if ip := net.ParseIP(host); ip != nil {
		return addressGuard(net.JoinHostPort(ip.String(), port))
	}
	addrs, err := lookupIPAddr(ctx, host)
	if err != nil {
		return fmt.Errorf("notify webhook: resolve %q: %w", host, err)
	}
	for _, a := range addrs {
		if err := addressGuard(net.JoinHostPort(a.IP.String(), port)); err != nil {
			return err
		}
	}
	return nil
}
