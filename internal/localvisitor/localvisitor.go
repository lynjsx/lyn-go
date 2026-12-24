// Package localvisitor tells whether a request comes from this computer, for what only the developer may use: Lyn
// Studio, hot reload, the Admin Console without a sign-in and its quick sign-in, error pages with source code, source
// maps.
//
// A connection from 127.0.0.1 isn't enough: a tunnel (ngrok, cloudflared) or a reverse proxy runs on this computer
// too, and connects from 127.0.0.1 for a visitor anywhere. Most say who they connect for in a header, so every
// address in such a header has to be this computer's as well. The headers can only make a visitor less local: one who
// connects from elsewhere and sends `X-Forwarded-For: 127.0.0.1` stays remote.
//
// What passes on no address can't be told from a local browser: raw TCP (`ssh -R`, `ngrok tcp`), and a proxy that
// isn't set to send X-Forwarded-For, such as nginx with only `proxy_pass`. docs/dev.md says so.
package localvisitor

import (
	"crypto/subtle"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/lynjsx/lyn-go/src/broadcast"
)

const (
	// HeaderDevClient names the visitor to the app that `lyn serve` proxies to. HeaderDevSecret, the per-process secret
	// in $LYN_DEV_PROXY_SECRET, shows that `lyn serve` said it.
	HeaderDevClient   = "X-Lyn-Dev-Client"
	HeaderDevSecret   = "X-Lyn-Dev-Secret"
	EnvDevProxySecret = "LYN_DEV_PROXY_SECRET"
	// EnvStudioHosts is a comma-separated list of extra Host names the developer uses.
	EnvStudioHosts = "LYN_STUDIO_HOSTS"
)

// addressHeaders are where proxies name the visitor's address, the ones they are likeliest to write themselves first
// (lyn-php reads the same ones).
var addressHeaders = []string{"x-forwarded-for", "x-real-ip", "cf-connecting-ip", "true-client-ip", "x-client-ip",
	"x-cluster-client-ip", "fly-client-ip"}

// addressHeaderEnds are the ends of the names of such headers: X-Original-Forwarded-For, Fastly-Client-IP.
var addressHeaderEnds = []string{"forwarded-for", "real-ip", "connecting-ip", "client-ip"}

// reForwardedPair is one name=value of a Forwarded header (RFC 7239), or what is between two of them, up to the next
// separator.
var reForwardedPair = regexp.MustCompile("^[ \\t;,]*(?:([\\w!#$%&'*+.^`|~-]+)[ \\t]*=[ \\t]*(\"(?:[^\"\\\\]|\\\\.)*\"|[^\\s;,\"\\\\]+)[ \\t]*(?:[;,]|$)|$)")

// forwarded reads the for= and host= values of a Forwarded header. ok is false when it isn't one from end to end: a
// visitor sends its first part and the proxy adds the rest, so text after a value (`for=127.0.0.1 x`), a quote left
// open or for= after a space could hide what the proxy wrote.
func forwarded(value string) (addresses, hosts []string, ok bool) {
	for value != "" {
		m := reForwardedPair.FindStringSubmatch(value)
		if m == nil {
			return nil, nil, false
		}
		value = value[len(m[0]):]
		given := m[2]
		if strings.HasPrefix(given, `"`) {
			given = reEscaped.ReplaceAllString(given[1:len(given)-1], "$1")
		}
		switch strings.ToLower(m[1]) {
		case "for":
			addresses = append(addresses, given)
		case "host":
			hosts = append(hosts, given)
		}
	}
	return addresses, hosts, true
}

var reEscaped = regexp.MustCompile(`\\(.)`)

// unquoted is value without the spaces around it and one pair of quotes. A quote without another stays: that is no
// address and no name.
func unquoted(value string) string {
	value = strings.Trim(value, " \t")
	if len(value) > 1 && value[0] == '"' && value[len(value)-1] == '"' {
		value = strings.Trim(value[1:len(value)-1], " \t")
	}
	return value
}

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
	order := slices.Clone(addressHeaders)
	for _, name := range slices.Sorted(maps.Keys(sent)) {
		if endsWithAddressHeader(name) && !slices.Contains(addressHeaders, name) {
			order = append(order, name)
		}
	}
	for _, name := range order {
		for _, value := range slices.Backward(sent[name]) {
			if strings.Trim(value, " \t") == "" {
				continue
			}
			if v := remoteHop(strings.Split(value, ",")); v != "" {
				return found(name, value, v)
			}
		}
	}
	for _, value := range slices.Backward(sent["forwarded"]) {
		hops, _, ok := forwarded(value)
		if !ok {
			return found("forwarded", value, visitorUnknown)
		}
		if v := remoteHop(hops); v != "" {
			return found("forwarded", value, v)
		}
	}
	// A tunnel that asks for localhost tells here which name the visitor used
	host := BareHost(r.Host)
	for _, value := range sent["x-forwarded-host"] {
		if namesOtherHost(strings.Split(value, ","), host) {
			return found("x-forwarded-host", value, visitorUnknown)
		}
	}
	for _, value := range sent["forwarded"] {
		_, names, _ := forwarded(value)
		if namesOtherHost(names, host) {
			return found("forwarded", value, visitorUnknown)
		}
	}
	return "", ""
}

// namesOtherHost reports whether one of these Host values is neither this computer's name nor host, the one that was
// asked for (as BareHost gives it). What can't be read as a name is another one.
func namesOtherHost(names []string, host string) bool {
	return slices.ContainsFunc(names, func(value string) bool {
		if value = unquoted(value); value == "" {
			return false
		}
		name := BareHost(value)
		return name == "" || !IsLoopbackName(name) && name != host
	})
}

// remoteHop is the last of these addresses that isn't this computer's, "unknown" when that is no address, or "".
// Each has to be one address, maybe with a port, and nothing else: a quote the visitor left open can swallow what the
// proxy added after it.
func remoteHop(hops []string) string {
	for _, hop := range slices.Backward(hops) {
		hop = unquoted(hop)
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
		if err != nil || ip.Zone() != "" {
			return visitorUnknown
		}
		if !ip.IsLoopback() {
			return ip.String()
		}
	}
	return ""
}

// reHostName is a name or an IPv4 address with maybe a port, reHostIPv6 an IPv6 address in brackets, or without
// brackets and port.
var (
	reHostName = regexp.MustCompile(`^([\w\-\x{80}-\x{10FFFF}][\w.\-\x{80}-\x{10FFFF}]*)(?::\d*)?$`)
	reHostIPv6 = regexp.MustCompile(`^(?:\[([^\[\]]*)\](?::\d*)?|([^\[\]]*:[^\[\]]*:[^\[\]]*))$`)
)

// BareHost is the host name of a Host header: in lower case, without port, brackets or the root's dot. All of the
// header is read, so that `localhost:80@evil.example` and `[::1].evil.example`, which name another host to other
// programs, are no names: "".
func BareHost(hostHeader string) string {
	h := strings.ToLower(strings.Trim(hostHeader, " \t"))
	if !utf8.ValidString(h) {
		return ""
	}
	if m := reHostIPv6.FindStringSubmatch(h); m != nil {
		if ip, err := netip.ParseAddr(m[1] + m[2]); err != nil || !ip.Is6() || ip.Zone() != "" {
			return ""
		}
		return m[1] + m[2]
	}
	if m := reHostName.FindStringSubmatch(h); m != nil {
		return strings.TrimSuffix(m[1], ".")
	}
	return ""
}

// TellsVisitor reports whether remoteHeader reads the header called name, or X-Forwarded-Proto and the like, which
// belong to it.
func TellsVisitor(name string) bool {
	name = headerName(name)
	return name == "forwarded" || strings.HasPrefix(name, "x-forwarded-") || endsWithAddressHeader(name)
}

func endsWithAddressHeader(name string) bool {
	return slices.ContainsFunc(addressHeaderEnds, func(end string) bool { return strings.HasSuffix(name, end) })
}

// Visitor is the address `lyn serve` tells the app it proxies to that r comes from: the one that connected, or when
// that is this computer, the one a header says it connects for ("unknown" when it hides that).
func Visitor(r *http.Request) string {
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

// Reason says, for a refusal, which header told that r comes from elsewhere. "" when none did.
func Reason(r *http.Request) string {
	header, _ := remoteHeader(r)
	if header == "" {
		return ""
	}
	return ". This request is from another computer, or came through a proxy or tunnel (" + header +
		"): open it at localhost, on the port `lyn serve` shows"
}

// IsLoopbackName reports whether host (no port) is a loopback name or IP literal.
func IsLoopbackName(host string) bool {
	h := strings.TrimSuffix(strings.ToLower(strings.Trim(strings.TrimSpace(host), "[]")), ".")
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// HostAllowed implements the DNS-rebinding defence: the Host header must name a loopback
// host (localhost, *.localhost, 127.0.0.0/8, ::1) or one of extra / $LYN_STUDIO_HOSTS.
func HostAllowed(hostHeader string, extra []string) bool {
	h := BareHost(hostHeader)
	if h == "" {
		return false
	}
	if IsLoopbackName(h) {
		return true
	}
	all := append([]string(nil), extra...)
	all = append(all, strings.Split(os.Getenv(EnvStudioHosts), ",")...)
	for _, e := range all {
		e = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(e)), ".")
		if e != "" && e == h {
			return true
		}
	}
	return false
}

// OriginAllowed requires every Origin header to be exactly the request's own (already
// allow-listed) Host. "null" and malformed origins are refused.
func OriginAllowed(r *http.Request) bool {
	for _, origin := range r.Header.Values("Origin") {
		origin = strings.TrimSpace(origin)
		if origin == "" {
			continue
		}
		u, err := url.Parse(origin)
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || !strings.EqualFold(u.Host, r.Host) {
			return false
		}
	}
	return true
}

// FetchSite is what the browser says in Sec-Fetch-Site about the page that made r: "same-origin", "same-site",
// "none", or "" when it doesn't send the header. Anything else, two answers included, counts as "cross-site".
func FetchSite(r *http.Request) string {
	site := ""
	for _, v := range r.Header.Values("Sec-Fetch-Site") {
		switch v = strings.ToLower(strings.TrimSpace(v)); {
		case v == site || v == "":
		case site == "" && (v == "same-origin" || v == "same-site" || v == "none"):
			site = v
		default:
			return "cross-site"
		}
	}
	return site
}

// devClientIP returns the effective client IP. When the request arrives from loopback and
// carries the DevServer attribution headers with the correct per-process secret, the
// forwarded client address is used. A client header with a missing or wrong secret yields nil.
func devClientIP(r *http.Request) net.IP {
	remote := broadcast.ClientIP(r)
	ip := net.ParseIP(remote)
	if strings.EqualFold(remote, "localhost") {
		ip = net.IPv4(127, 0, 0, 1)
	}
	if ip == nil || !ip.IsLoopback() {
		return ip
	}
	fwd := strings.TrimSpace(r.Header.Get(HeaderDevClient))
	if fwd == "" && r.Header.Get(HeaderDevSecret) == "" { // not through `lyn serve`, which always says who it is
		return ip
	}
	secret := os.Getenv(EnvDevProxySecret)
	got := r.Header.Get(HeaderDevSecret)
	if secret == "" || subtle.ConstantTimeCompare([]byte(secret), []byte(got)) != 1 {
		return nil
	}
	return net.ParseIP(strings.Trim(fwd, "[]"))
}

// IsLocal reports whether the visitor is at this computer: the connection comes from it, and no header says that
// it was made for someone elsewhere.
func IsLocal(r *http.Request) bool {
	ip := devClientIP(r)
	if ip == nil || !ip.IsLoopback() {
		return false
	}
	header, _ := remoteHeader(r)
	return header == ""
}

// IsDeveloper reports whether r may see developer-only output (Studio, detailed
// panic and compile-error pages): a loopback client (through `lyn serve` too), a loopback
// or allow-listed Host header (DNS-rebinding defence) and, if present, a same-host Origin.
func IsDeveloper(r *http.Request) bool {
	return r != nil && HostAllowed(r.Host, nil) && OriginAllowed(r) && IsLocal(r)
}
