package dev

import (
	"crypto/subtle"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"

	"github.com/lynjsx/lyn-go/src/broadcast"
)

// Dev-proxy client attribution. `lyn serve` reverse-proxies to the app on 127.0.0.1, so the
// app always sees RemoteAddr=127.0.0.1. DevServer therefore strips these headers from every
// incoming request, sets HeaderDevClient to the real client IP and authenticates it with a
// per-process secret handed to the child in EnvDevProxySecret.
const (
	HeaderDevClient   = "X-Lyn-Dev-Client"
	HeaderDevSecret   = "X-Lyn-Dev-Secret"
	EnvDevProxySecret = "LYN_DEV_PROXY_SECRET"
	// EnvStudio forces Lyn Studio on ("1"/"true") or off ("0"/"false"); otherwise Studio is
	// enabled only when the App runs in Hot or Debug mode.
	EnvStudio = "LYN_STUDIO"
	// EnvStudioHosts is a comma-separated list of extra Host names accepted by Studio.
	EnvStudioHosts = "LYN_STUDIO_HOSTS"
)

// studioEnvSetting returns +1 (forced on), -1 (forced off) or 0 (unset/unknown).
func studioEnvSetting() int {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(EnvStudio))) {
	case "1", "true", "on", "yes":
		return 1
	case "0", "false", "off", "no":
		return -1
	}
	return 0
}

// isLoopbackName reports whether host (no port) is a loopback name or IP literal.
func isLoopbackName(host string) bool {
	h := strings.TrimSuffix(strings.ToLower(strings.Trim(strings.TrimSpace(host), "[]")), ".")
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// IsLoopbackListenHost reports whether a listen host such as "127.0.0.1", "localhost" or
// "::1" only accepts local connections ("" and "0.0.0.0" do not).
func IsLoopbackListenHost(host string) bool {
	return host != "" && isLoopbackName(host)
}

// hostAllowed implements the DNS-rebinding defence: the Host header must name a loopback
// host (localhost, *.localhost, 127.0.0.0/8, ::1) or one of extra / $LYN_STUDIO_HOSTS.
func hostAllowed(hostHeader string, extra []string) bool {
	h := bareHost(hostHeader)
	if isLoopbackName(h) {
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

// originAllowed requires every Origin header to be exactly the request's own (already
// allow-listed) Host. "null" and malformed origins are refused.
func originAllowed(r *http.Request) bool {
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

// fetchSite is what the browser says in Sec-Fetch-Site about the page that made r: "same-origin", "same-site",
// "none", or "" when it doesn't send the header. Anything else, two answers included, counts as "cross-site".
func fetchSite(r *http.Request) string {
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

// ownSite reports whether r was made by a page of its own origin, by the developer (an address typed in), or by
// something that isn't a browser.
func ownSite(r *http.Request) bool {
	site := fetchSite(r)
	return site == "" || site == "same-origin" || site == "none"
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
	if fwd == "" {
		return ip
	}
	if !fromDevProxy(r) {
		return nil
	}
	return net.ParseIP(strings.Trim(fwd, "[]"))
}

// reForwarding matches what proxies, CDNs and tunnels add to the requests they pass on (lyn-php has the same list).
var reForwarding = regexp.MustCompile(`^(?:forwarded.*|via|x-forwarded.*|x-original-.+|cf-.+|cdn-loop|client-ip|true-client-ip` +
	`|(?:fly|fastly)-client-ip|do-connecting-ip|x-(?:real|client|cluster-client|remote|azure-client|envoy-external)-(?:ip|addr|address)` +
	`|x-(?:azure|appengine|vercel|envoy)-.+)$`)

// forwardingHeader returns a header that shows a proxy or tunnel passed r on (Forwarded, X-Forwarded-*, X-Real-IP,
// CF-Connecting-IP, ...), or "". For checks that ask whether the visitor sits at this machine: a tunnel running here
// connects from 127.0.0.1 for visitors from anywhere. Absence proves nothing; combine it with other checks.
//
// `lyn serve` is such a proxy itself: the client address it adds to X-Forwarded-For (and vouches for in
// HeaderDevClient) doesn't count, what the request already had does.
func forwardingHeader(r *http.Request) string {
	for name, values := range r.Header {
		key := headerName(name)
		if !reForwarding.MatchString(key) {
			continue
		}
		if key == "x-forwarded-for" && len(values) == 1 && fromDevProxy(r) && strings.TrimSpace(values[0]) == r.Header.Get(HeaderDevClient) {
			continue
		}
		return name
	}
	return ""
}

// fromDevProxy reports whether r came through this app's own `lyn serve`.
func fromDevProxy(r *http.Request) bool {
	secret := os.Getenv(EnvDevProxySecret)
	return secret != "" && subtle.ConstantTimeCompare([]byte(secret), []byte(r.Header.Get(HeaderDevSecret))) == 1
}

// isLocalClient reports whether the visitor is at this computer: the connection comes from it, and no header says that
// it was made for someone elsewhere (see visitor.go).
func isLocalClient(r *http.Request) bool {
	ip := devClientIP(r)
	if ip == nil || !ip.IsLoopback() {
		return false
	}
	header, _ := remoteHeader(r)
	return header == ""
}

// IsLocalDevRequest reports whether r may see developer-only output (Studio, detailed
// panic and compile-error pages): a loopback client (through `lyn serve` too), a loopback
// or allow-listed Host header (DNS-rebinding defence) and, if present, a same-host Origin.
func IsLocalDevRequest(r *http.Request) bool {
	return r != nil && hostAllowed(r.Host, nil) && originAllowed(r) && isLocalClient(r)
}

// stripCORSHeaders removes Access-Control-* response headers set by outer middleware.
func stripCORSHeaders(h http.Header) {
	for k := range h {
		if strings.HasPrefix(k, "Access-Control-") {
			delete(h, k)
		}
	}
}

// noCORSWriter guarantees that no Access-Control-* header leaves a Studio response, even
// when app-wide CORS middleware (e.g. AllowOrigins: "*") ran before Studio.
type noCORSWriter struct {
	http.ResponseWriter
	wroteHeader bool
}

func (w *noCORSWriter) WriteHeader(code int) {
	if !w.wroteHeader {
		w.wroteHeader = true
		stripCORSHeaders(w.Header())
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *noCORSWriter) Write(b []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(b)
}

func (w *noCORSWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
