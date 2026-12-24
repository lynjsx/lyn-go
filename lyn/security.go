package lyn

import (
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"github.com/lynjsx/lyn-go/src/config"
)

// IsProduction reports whether the process runs in production. LYN_ENV and APP_ENV say so, in any case of the letters:
// "development", "dev", "local", "test" and "testing" are development, every other name is production, and one of the
// two is enough. A misspelled name must not open Lyn Studio on a server, so a name that isn't "production" or "prod" gets a
// warning in the log. Without either variable it is development, unless `lyn build` made this binary or there is a .env file that
// config.LoadEnv couldn't read.
//
// In production Lyn never sends debug output (panic pages, error details, Studio), refuses to sign with missing or
// short secrets, and ignores LYN_HOT / LYN_STUDIO.
func IsProduction() bool {
	named := false
	for _, k := range []string{"LYN_ENV", "APP_ENV"} {
		name := strings.TrimSpace(config.Env(k))
		switch strings.ToLower(name) {
		case "":
			continue
		case "development", "dev", "local", "test", "testing":
			named = true
			continue
		case "production", "prod":
		default:
			if _, warned := unknownEnvironments.LoadOrStore(k+"="+name, true); !warned {
				log.Printf("lyn: %s=%s counts as production. For development, write development, local or test", k, logText(name))
			}
		}
		return true
	}
	return !named && (builtFor == "production" || config.EnvUnreadable())
}

// unknownEnvironments has the names that IsProduction has warned of.
var unknownEnvironments sync.Map

// MinSecretBytes is the minimum length of signing secrets accepted in production.
const MinSecretBytes = 32

// DefaultSecurityHeaders are added to every App response that does not already set them.
// Override or remove single headers with App.SecurityHeaders (an empty value removes one).
var DefaultSecurityHeaders = map[string]string{
	"X-Content-Type-Options":     "nosniff",
	"X-Frame-Options":            "SAMEORIGIN",
	"Referrer-Policy":            "strict-origin-when-cross-origin",
	"Cross-Origin-Opener-Policy": "same-origin",
}

// applySecurityHeaders sets the default security headers (merged with overrides) on h
// unless h already carries them.
func applySecurityHeaders(h http.Header, overrides map[string]string) {
	for k, v := range DefaultSecurityHeaders {
		if o, ok := overrides[k]; ok {
			v = o
		}
		if v != "" && h.Get(k) == "" {
			h.Set(k, v)
		}
	}
	for k, v := range overrides {
		if _, def := DefaultSecurityHeaders[k]; def || v == "" {
			continue
		}
		if h.Get(k) == "" {
			h.Set(k, v)
		}
	}
}

// EncodeLocation is address as a Location header can carry it: every byte outside ASCII, and every space and control
// character, is percent-encoded ("/č" is "/%C4%8D"). A program on the way that reads a header as Latin-1, or keeps only
// the low byte of a character, would else see another address: U+012F becomes a slash, U+010A a line break.
func EncodeLocation(address string) string {
	plain := true
	for i := 0; i < len(address); i++ {
		plain = plain && address[i] > ' ' && address[i] < 0x7f
	}
	if plain {
		return address
	}
	var b strings.Builder
	for i := 0; i < len(address); i++ {
		switch c := address[i]; {
		case c == '\r' || c == '\n' || c == 0: // (they have no place in an address: see sanitizeHeaders)
		case c <= ' ' || c >= 0x7f:
			fmt.Fprintf(&b, "%%%02X", c)
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// sanitizeHeaders removes CR, LF and NUL from every response header value (net/http only
// replaces CR/LF), so data copied into Location, Set-Cookie or custom headers can never
// split or smuggle a header. An address goes out percent-encoded, whoever set it (see EncodeLocation).
func sanitizeHeaders(h http.Header) {
	for i, v := range h["Location"] {
		h["Location"][i] = EncodeLocation(v)
	}
	for k, vals := range h {
		for i, v := range vals {
			if strings.ContainsAny(v, "\r\n\x00") {
				vals[i] = strings.Map(func(r rune) rune {
					if r == '\r' || r == '\n' || r == 0 {
						return -1
					}
					return r
				}, v)
			}
		}
		h[k] = vals
	}
}

// errUnsafeRedirect is the message used when a page redirect target leaves the site.
const errUnsafeRedirect = "Unsafe redirect target"

// SafeRedirectTarget reports whether target may be used as a redirect from a request to
// host: relative paths ("/x", "x", "?q") are allowed, while scheme-relative ("//evil"),
// backslash ("/\evil") and absolute URLs are allowed only when their host equals host or
// is listed in allowedHosts. Script-capable schemes are always refused.
func SafeRedirectTarget(target, host string, allowedHosts []string) bool {
	t := stripURLSpace(target)
	if t == "" {
		return true
	}
	if !urlIsSafe(t, false) {
		return false
	}
	norm := strings.ReplaceAll(t, `\`, "/")
	u, err := url.Parse(norm)
	if err != nil {
		return false
	}
	if u.Scheme == "" && u.Host == "" && !strings.HasPrefix(norm, "//") {
		return true
	}
	if u.Scheme != "" && u.Scheme != "http" && u.Scheme != "https" {
		return false
	}
	if u.Host == "" {
		return false
	}
	if strings.EqualFold(u.Host, host) {
		return true
	}
	for _, h := range allowedHosts {
		if h = strings.TrimSpace(h); h != "" && (strings.EqualFold(h, u.Host) || strings.EqualFold(h, u.Hostname())) {
			return true
		}
	}
	return false
}

// -----------------------------------------------------------------------------
// Policy enforcer fallback: directives never silently pass without an enforcer.

var (
	defaultPolicyMu       sync.RWMutex
	defaultPolicyEnforcer PolicyEnforcer
	missingEnforcerOnce   sync.Once
)

// SetDefaultPolicyEnforcer installs the process-wide PolicyEnforcer used when an App or
// ServerRegistry has none. The auth package installs auth.Default on import.
func SetDefaultPolicyEnforcer(e PolicyEnforcer) {
	defaultPolicyMu.Lock()
	defaultPolicyEnforcer = e
	defaultPolicyMu.Unlock()
}

func resolvePolicyEnforcer(e PolicyEnforcer) PolicyEnforcer {
	if e != nil {
		return e
	}
	defaultPolicyMu.RLock()
	defer defaultPolicyMu.RUnlock()
	return defaultPolicyEnforcer
}

func needsPolicy(authMeta *AuthMeta, rl *RateLimitMeta, mw []string) bool {
	return (authMeta != nil && authMeta.Required) || rl != nil || len(mw) > 0
}

// EnforcePolicy applies a target's //lyn:auth, //lyn:ratelimit and //lyn:middleware with e, or with
// the default enforcer when e is nil. It fails closed when the target declares any of them and there
// is no enforcer at all. Anything that runs a compiled function outside the App's own pages, endpoints
// and RPCs must call it first.
func EnforcePolicy(e PolicyEnforcer, w http.ResponseWriter, r *http.Request, name string, authMeta *AuthMeta, rl *RateLimitMeta, mw []string) error {
	return enforcePolicy(e, w, r, name, authMeta, rl, mw)
}

// enforcePolicy runs e (or the default enforcer). When neither exists and the target
// declares //lyn:auth, //lyn:ratelimit or //lyn:middleware, it fails closed.
func enforcePolicy(e PolicyEnforcer, w http.ResponseWriter, r *http.Request, name string, authMeta *AuthMeta, rl *RateLimitMeta, mw []string) error {
	e = resolvePolicyEnforcer(e)
	if e == nil {
		if needsPolicy(authMeta, rl, mw) {
			missingEnforcerOnce.Do(func() {
				log.Printf("lyn: %s declares //lyn:auth, //lyn:ratelimit or //lyn:middleware but no PolicyEnforcer is configured; denying (set app.Enforcer = auth.Default)", name)
			})
			return NewRpcError("Access policy is not configured", http.StatusInternalServerError)
		}
		return nil
	}
	return e.Enforce(w, r, name, authMeta, rl, mw)
}
