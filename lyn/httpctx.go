package lyn

import (
	"context"
	"net/http"
)

type httpCtxKey int

const (
	ctxKeyReq httpCtxKey = iota + 1
	ctxKeyRes
)

// WithHTTP attaches the active http.ResponseWriter and *http.Request to ctx
// so RPC functions, endpoints, and pages can inspect cookies or set response headers/cookies.
func WithHTTP(ctx context.Context, w http.ResponseWriter, r *http.Request) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if w != nil {
		ctx = context.WithValue(ctx, ctxKeyRes, w)
	}
	if r != nil {
		ctx = context.WithValue(ctx, ctxKeyReq, r)
	}
	return ctx
}

// Request returns the *http.Request bound to ctx, or nil if unavailable.
func Request(ctx context.Context) *http.Request {
	if ctx == nil {
		return nil
	}
	r, _ := ctx.Value(ctxKeyReq).(*http.Request)
	return r
}

// ResponseWriter returns the http.ResponseWriter bound to ctx, or nil if unavailable.
func ResponseWriter(ctx context.Context) http.ResponseWriter {
	if ctx == nil {
		return nil
	}
	w, _ := ctx.Value(ctxKeyRes).(http.ResponseWriter)
	return w
}

// Cookie reads the named HTTP cookie from the request bound to ctx, returning "" if absent.
func Cookie(ctx context.Context, name string) string {
	r := Request(ctx)
	if r == nil {
		return ""
	}
	c, err := r.Cookie(name)
	if err != nil {
		return ""
	}
	return c.Value
}

// SetCookie writes an HTTP Set-Cookie header onto the ResponseWriter bound to ctx.
func SetCookie(ctx context.Context, c *http.Cookie) {
	if w := ResponseWriter(ctx); w != nil && c != nil {
		http.SetCookie(w, c)
	}
}
