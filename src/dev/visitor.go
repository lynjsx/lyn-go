package dev

import (
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"slices"
	"strings"

	"github.com/lynjsx/lyn-go/src/broadcast"
)

// Whether a request comes from this computer, for what only the developer may use: Lyn Studio, the Admin Console
// without a password, error pages with source code.
//
// A connection from 127.0.0.1 isn't enough: a tunnel (ngrok, cloudflared) or a reverse proxy runs on this computer
// too, and connects from 127.0.0.1 for a visitor anywhere. Most say who they connect for in a header, so every
// address in such a header has to be this computer's as well. The headers can only make a visitor less local: one who
// connects from elsewhere and sends `X-Forwarded-For: 127.0.0.1` stays remote.
//
// What passes on no address can't be told from a local browser: raw TCP (`ssh -R`, `ngrok tcp`), and a proxy that
// isn't set to send X-Forwarded-For, such as nginx with only `proxy_pass`. docs/dev.md says so.

// addressHeaders are where proxies name the visitor's address, the ones they are likeliest to write themselves first
// (lyn-php reads the same ones).
var addressHeaders = []string{"x-forwarded-for", "x-real-ip", "cf-connecting-ip", "true-client-ip", "x-client-ip",
	"x-cluster-client-ip", "fly-client-ip"}

var reForwardedFor = regexp.MustCompile(`(?i)(?:^|[;,])\s*for\s*=\s*("[^"]*"|[^;,\s]*)`)

// visitorUnknown stands for the address of a visitor who comes through a proxy that hides it.
const visitorUnknown = "unknown"

// headerName is name as programs behind other servers see it: X_Forwarded_For and X.Forwarded.For are X-Forwarded-For
// to them, so a proxy may write either.
func headerName(name string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			return r
		}
		return '-'
	}, strings.ToLower(name))
}

// remoteHeader returns the first header that says r was made for someone who isn't at this computer, and the address
// it gives ("unknown" when it hides that, or names another host). Both are "" when no header does. Headers are read in
// a fixed order, so that a visitor who adds one doesn't look different from one request to the next.
func remoteHeader(r *http.Request) (header, address string) {
	names := make([]string, 0, len(r.Header))
	for name := range r.Header {
		names = append(names, name)
	}
	slices.SortFunc(names, func(a, b string) int {
		// the last one is read first: the plain spelling, which a proxy writes, before X_Forwarded_For
		if pa, pb := headerName(a) == strings.ToLower(a), headerName(b) == strings.ToLower(b); pa != pb {
			if pa {
				return 1
			}
			return -1
		}
		return strings.Compare(a, b)
	})
	sent := map[string][]string{}
	for _, name := range names {
		sent[headerName(name)] = append(sent[headerName(name)], r.Header[name]...)
	}
	found := func(name, value, address string) (string, string) {
		if len(value) > 100 {
			value = value[:100]
		}
		return http.CanonicalHeaderKey(name) + ": " + value, address
	}
	for _, name := range addressHeaders {
		for _, value := range slices.Backward(sent[name]) {
			if v := remoteHop(strings.Split(value, ",")); v != "" {
				return found(name, value, v)
			}
		}
	}
	for _, value := range slices.Backward(sent["forwarded"]) {
		var hops []string
		for _, m := range reForwardedFor.FindAllStringSubmatch(value, -1) {
			hops = append(hops, m[1])
		}
		if v := remoteHop(hops); v != "" {
			return found("forwarded", value, v)
		}
	}
	// A tunnel that asks for localhost tells here which name the visitor used
	host := bareHost(r.Host)
	for _, value := range sent["x-forwarded-host"] {
		for _, name := range strings.Split(value, ",") {
			if name = bareHost(strings.Trim(name, " \t\"")); name != "" && !isLoopbackName(name) && name != host {
				return found("x-forwarded-host", value, visitorUnknown)
			}
		}
	}
	return "", ""
}

// remoteHop is the last of these addresses that isn't this computer's, "unknown" when that is no address, or "".
// Each has to be one address, maybe with a port, and nothing else: a quote the visitor left open can swallow what the
// proxy added after it.
func remoteHop(hops []string) string {
	for _, hop := range slices.Backward(hops) {
		hop = strings.Trim(hop, " \t\"")
		bare := hop
		if strings.HasPrefix(hop, "[") && strings.HasSuffix(hop, "]") {
			bare = hop[1 : len(hop)-1]
		}
		ip, err := netip.ParseAddr(bare)
		if err != nil {
			var withPort netip.AddrPort
			withPort, err = netip.ParseAddrPort(hop)
			ip = withPort.Addr()
		}
		if err != nil {
			return visitorUnknown
		}
		if !ip.IsLoopback() {
			return ip.String()
		}
	}
	return ""
}

// bareHost is the host name of a Host header: in lower case, without port, brackets or the root's dot.
func bareHost(hostHeader string) string {
	h, _ := broadcast.SplitHostPortLoose(hostHeader)
	return strings.TrimSuffix(h, ".")
}

// visitor is the address `lyn serve` tells the app it proxies to that r comes from: the one that connected, or when
// that is this computer, the one a header says it connects for ("unknown" when it hides that).
func visitor(r *http.Request) string {
	peer, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		peer = r.RemoteAddr
	}
	if ip, _ := netip.ParseAddr(peer); !ip.IsLoopback() {
		return peer
	}
	if _, address := remoteHeader(r); address != "" {
		return address
	}
	return peer
}

// notLocalReason says, for a refusal, which header told that r comes from elsewhere. "" when none did.
func notLocalReason(r *http.Request) string {
	header, _ := remoteHeader(r)
	if header == "" {
		return ""
	}
	return ". This request is from another computer, or came through a proxy or tunnel (" + header +
		"): open it at localhost, on the port `lyn serve` shows"
}
