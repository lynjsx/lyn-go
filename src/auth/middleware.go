package auth

import (
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/lyn-framework/lyn-go/lyn"
)

// CORSOptions configures the CORS middleware.
//
// AllowOrigins lists exact origins (case-insensitive). "*" allows any origin WITHOUT credentials:
// a wildcard is never combined with Access-Control-Allow-Credentials and arbitrary origins are
// never reflected. To allow credentialed requests from a dynamic set of origins, list them
// explicitly or provide AllowOriginFunc (an explicit, audited opt-in).
type CORSOptions struct {
	AllowOrigins     []string
	AllowOriginFunc  func(origin string) bool
	AllowMethods     []string
	AllowHeaders     []string
	AllowCredentials bool
	MaxAge           int // preflight cache seconds (0 = header omitted)
}

// CORS returns a zero-dependency CORS middleware.
func CORS(opts CORSOptions) lyn.Middleware {
	if len(opts.AllowOrigins) == 0 && opts.AllowOriginFunc == nil {
		opts.AllowOrigins = []string{"*"}
	}
	if len(opts.AllowMethods) == 0 {
		opts.AllowMethods = []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"}
	}
	if len(opts.AllowHeaders) == 0 {
		opts.AllowHeaders = []string{"Content-Type", "Authorization", "X-Lyn-Rpc", "X-CSRF-TOKEN"}
	}
	methods := strings.Join(opts.AllowMethods, ", ")
	headers := strings.Join(opts.AllowHeaders, ", ")
	wildcard := false
	for _, o := range opts.AllowOrigins {
		if o == "*" {
			wildcard = true
		}
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h := w.Header()
			// Responses differ per Origin, so caches must key on it.
			h.Add("Vary", "Origin")
			origin := r.Header.Get("Origin")
			preflight := r.Method == http.MethodOptions && origin != "" && r.Header.Get("Access-Control-Request-Method") != ""
			if origin != "" {
				allowed := ""
				credentials := false
				for _, o := range opts.AllowOrigins {
					if o != "*" && strings.EqualFold(o, origin) {
						allowed, credentials = origin, opts.AllowCredentials
						break
					}
				}
				if allowed == "" && opts.AllowOriginFunc != nil && opts.AllowOriginFunc(origin) {
					allowed, credentials = origin, opts.AllowCredentials
				}
				if allowed == "" && wildcard {
					allowed = "*" // never with credentials
				}
				if allowed != "" {
					h.Set("Access-Control-Allow-Origin", allowed)
					if credentials {
						h.Set("Access-Control-Allow-Credentials", "true")
					}
					if preflight {
						h.Set("Access-Control-Allow-Methods", methods)
						h.Set("Access-Control-Allow-Headers", headers)
						if opts.MaxAge > 0 {
							h.Set("Access-Control-Max-Age", strconv.Itoa(opts.MaxAge))
						}
					}
				}
			}
			if preflight {
				h.Add("Vary", "Access-Control-Request-Method")
				h.Add("Vary", "Access-Control-Request-Headers")
				w.WriteHeader(http.StatusNoContent)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// DefaultCSP is the baseline Content-Security-Policy set by SecurityHeaders. It blocks plugins,
// <base> hijacking and cross-origin framing without restricting scripts or styles.
const DefaultCSP = "base-uri 'self'; object-src 'none'; frame-ancestors 'self'"

// DefaultHSTS is the Strict-Transport-Security value sent on HTTPS responses.
const DefaultHSTS = "max-age=31536000"

// SecurityOptions customises SecurityHeaders.
type SecurityOptions struct {
	CSP         string // overrides DefaultCSP
	DisableCSP  bool
	HSTS        string // overrides DefaultHSTS (e.g. add "; includeSubDomains; preload")
	DisableHSTS bool
}

// SecurityHeaders adds sensible default HTTP security headers: nosniff, SAMEORIGIN framing,
// a strict referrer policy, a baseline CSP (DefaultCSP) and, on HTTPS requests only, HSTS.
// Handlers can still override any header by setting it themselves.
func SecurityHeaders(opts ...SecurityOptions) lyn.Middleware {
	var o SecurityOptions
	if len(opts) > 0 {
		o = opts[0]
	}
	csp := o.CSP
	if csp == "" {
		csp = DefaultCSP
	}
	hsts := o.HSTS
	if hsts == "" {
		hsts = DefaultHSTS
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h := w.Header()
			h.Set("X-Content-Type-Options", "nosniff")
			h.Set("X-Frame-Options", "SAMEORIGIN")
			h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
			if !o.DisableCSP {
				h.Set("Content-Security-Policy", csp)
			}
			if !o.DisableHSTS && isHTTPS(r) {
				h.Set("Strict-Transport-Security", hsts)
			}
			next.ServeHTTP(w, r)
		})
	}
}

// RouteMiddleware is a named route/RPC middleware function referenced via `//lyn:middleware Name`.
type RouteMiddleware func(w http.ResponseWriter, r *http.Request) error

var (
	mwMu             sync.RWMutex
	namedMiddlewares = map[string]RouteMiddleware{}
)

// RegisterMiddleware registers a named middleware usable via `//lyn:middleware <name>`.
func RegisterMiddleware(name string, fn RouteMiddleware) {
	mwMu.Lock()
	defer mwMu.Unlock()
	namedMiddlewares[name] = fn
}

// NamedMiddlewares returns all registered named middleware names (for Lyn Studio).
func NamedMiddlewares() []string {
	mwMu.RLock()
	defer mwMu.RUnlock()
	out := make([]string, 0, len(namedMiddlewares))
	for k := range namedMiddlewares {
		out = append(out, k)
	}
	return out
}
