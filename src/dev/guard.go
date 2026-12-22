package dev

import (
	"net/http"
	"os"
	"strings"

	"github.com/lynjsx/lyn-go/internal/localvisitor"
)

// Dev-proxy client attribution. `lyn serve` reverse-proxies to the app on 127.0.0.1, so the
// app always sees RemoteAddr=127.0.0.1. DevServer therefore strips these headers from every
// incoming request, sets HeaderDevClient to the real client IP and authenticates it with a
// per-process secret handed to the child in EnvDevProxySecret.
const (
	HeaderDevClient   = localvisitor.HeaderDevClient
	HeaderDevSecret   = localvisitor.HeaderDevSecret
	EnvDevProxySecret = localvisitor.EnvDevProxySecret
	// EnvStudio forces Lyn Studio on ("1"/"true") or off ("0"/"false"); otherwise Studio is
	// enabled only when the App runs in Hot or Debug mode.
	EnvStudio = "LYN_STUDIO"
	// EnvStudioHosts is a comma-separated list of extra Host names accepted by Studio.
	EnvStudioHosts = localvisitor.EnvStudioHosts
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

// The rule for who is at this computer, which the lyn package follows too (internal/localvisitor).
var (
	isLoopbackName = localvisitor.IsLoopbackName
	hostAllowed    = localvisitor.HostAllowed
	originAllowed  = localvisitor.OriginAllowed
	fetchSite      = localvisitor.FetchSite
	isLocalClient  = localvisitor.IsLocal
	notLocalReason = localvisitor.Reason
	bareHost       = localvisitor.BareHost
	visitor        = localvisitor.Visitor
)

// IsLoopbackListenHost reports whether a listen host such as "127.0.0.1", "localhost" or
// "::1" only accepts local connections ("" and "0.0.0.0" do not).
func IsLoopbackListenHost(host string) bool {
	return host != "" && isLoopbackName(host)
}

// ownSite reports whether r was made by a page of its own origin, by the developer (an address typed in), or by
// something that isn't a browser.
func ownSite(r *http.Request) bool {
	site := fetchSite(r)
	return site == "" || site == "same-origin" || site == "none"
}

// IsLocalDevRequest reports whether r may see developer-only output (Studio, detailed
// panic and compile-error pages): a loopback client (through `lyn serve` too), a loopback
// or allow-listed Host header (DNS-rebinding defence) and, if present, a same-host Origin.
func IsLocalDevRequest(r *http.Request) bool {
	return localvisitor.IsDeveloper(r)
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
