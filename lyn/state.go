package lyn

import (
	"context"
	"fmt"
)

// State declares reactive component state inside a `.lyn` component.
// The compiler rewrites `x := lyn.State(init)` into island state tracking on the server
// and reactive proxy bindings (`s.x`) in the browser.
func State[T any](initial T) T {
	return initial
}

// Context declares shared reactive page context inside a `.lyn` component.
// The compiler rewrites `x := lyn.Context(key, init)` into shared context lookup on the server
// and cross-island context binding in the browser.
func Context[T any](key string, initial T) T {
	return initial
}

// Live declares reactive component state backed by automatic live subscription tracking.
// On the server it returns initial; the compiler rewrites calls inside `.lyng` components
// into lyn.RenderLive(...) with automatic DB read-tracking and browser live.js bindings.
func Live[T any](initial T) T {
	return initial
}

// LiveChannel declares reactive component state subscribed to an explicit live channel.
// On the server it returns initial; the compiler rewrites calls inside `.lyng` components
// into lyn.RenderLive(...) bound to channel.
func LiveChannel[T any](channel string, initial T) T {
	return initial
}

// LiveTrackResult holds the channels and latest cursor recorded during TrackLiveReads.
type LiveTrackResult struct {
	Channels []string
	Cursor   int64
}

// LiveTracker is an optional hook installed by `src/live` to track DB table reads during SSR
// without creating circular package imports. The tracker calls fn with a context derived from
// ctx that carries the per-call read tracker; reads must use that context to be attributed.
var LiveTracker func(ctx context.Context, fn func(ctx context.Context)) LiveTrackResult

// LiveCursor is an optional hook installed by `src/live`: the number of the newest live event.
var LiveCursor func(ctx context.Context) int64

type liveFromKey struct{}

// LiveFrom returns the number that a page being rendered took before it read its live values (RenderContext.BeginLive).
// ok is false when it has none.
func LiveFrom(ctx context.Context) (from int64, ok bool) {
	from, ok = ctx.Value(liveFromKey{}).(int64)
	return from, ok
}

// TrackLiveReads executes fn while tracking live channel reads via LiveTracker when installed.
// fn receives the context that DB reads must use (ctx itself when no tracker is installed).
func TrackLiveReads(ctx context.Context, fn func(ctx context.Context)) LiveTrackResult {
	if tracker := LiveTracker; tracker != nil {
		return tracker(ctx, fn)
	}
	if fn != nil {
		fn(ctx)
	}
	return LiveTrackResult{}
}

// CallOption configures a reactive browser Call().
type CallOption func(*callConfig)

type callConfig struct {
	Method      string
	Lazy        bool
	Body        any
	Headers     map[string]string
	Credentials string
}

// CallMethod sets the HTTP method (e.g. "POST", "PUT", "DELETE") for a Call().
func CallMethod(m string) CallOption { return func(c *callConfig) { c.Method = m } }

// CallLazy controls whether a Call() waits for manual invocation instead of running on mount.
func CallLazy(lazy bool) CallOption { return func(c *callConfig) { c.Lazy = lazy } }

// CallBody sets the request body (JSON value, string, File/Blob, or FormData) for a Call().
func CallBody(b any) CallOption { return func(c *callConfig) { c.Body = b } }

// CallHeaders sets extra HTTP headers for a Call().
func CallHeaders(h map[string]string) CallOption { return func(c *callConfig) { c.Headers = h } }

// CallCredentials sets the fetch/XHR credentials mode (e.g. "include", "same-origin") for a Call().
func CallCredentials(c string) CallOption { return func(cfg *callConfig) { cfg.Credentials = c } }

// Call declares a reactive browser fetch/upload/RPC call inside a `.lyng` component.
// External calls never execute during SSR; on the server it returns zero data, "idle", "", false,
// a no-op trigger function, and 0 progress. The compiler transforms it into browser call.js specs.
func Call[T any](target any, opts ...CallOption) (data T, status string, errMsg string, loading bool, run func(...any), progress int) {
	var cfg callConfig
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	return data, "idle", "", false, func(...any) {}, 0
}

// NavOption configures browser navigation via Navigate().
type NavOption func(*navConfig)

type navConfig struct {
	Reload  bool
	Replace bool
	Shallow bool
	Title   string
}

// WithReload forces a full page load instead of an in-place SPA swap.
func WithReload() NavOption { return func(c *navConfig) { c.Reload = true } }

// WithReplace replaces the current history entry instead of pushing a new one.
func WithReplace() NavOption { return func(c *navConfig) { c.Replace = true } }

// WithShallow updates the browser URL via History API without fetching or swapping the page.
func WithShallow() NavOption { return func(c *navConfig) { c.Shallow = true } }

// WithTitle sets the document title during a shallow navigation.
func WithTitle(title string) NavOption { return func(c *navConfig) { c.Title = title } }

// Navigate navigates to url from an event handler (compiled to window.__lyn.navigate in JS).
func Navigate(url string, opts ...NavOption) {
	var cfg navConfig
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
}

// EventTarget models a DOM event target for typed Go event handlers.
type EventTarget struct {
	Value   string
	Checked bool
	Name    string
	ID      string
}

// Event models a browser DOM event for typed Go event handlers (`onInput`, `onClick`, etc.).
type Event struct {
	Target          EventTarget
	CurrentTarget   EventTarget
	Key             string
	Code            string
	ShiftKey        bool
	CtrlKey         bool
	MetaKey         bool
	AltKey          bool
	PreventDefault  func()
	StopPropagation func()
}

// Handler represents an event handler forwarded from an island parent to a child component prop.
type Handler struct {
	IslandID  string
	HandlerID int
}

// IsZero reports whether the handler is unset.
func (h Handler) IsZero() bool { return h.IslandID == "" }

// Attr returns the `data-pe-h` attribute attaching this forwarded handler to domEvent.
func (h Handler) Attr(domEvent string) Attr {
	if h.IslandID == "" || h.HandlerID < 0 {
		return Attr{}
	}
	return Attr{
		Name:  "data-pe-h",
		Value: fmt.Sprintf("%s:%d:%s", h.IslandID, h.HandlerID, domEvent),
	}
}

// HandlerAttrString formats the `data-pe-h` HTML attribute string for a forwarded handler prop.
func HandlerAttrString(h Handler, domEvent string) string {
	if h.IslandID == "" || h.HandlerID < 0 {
		return ""
	}
	return fmt.Sprintf(` data-pe-h="%s:%d:%s"`, EscapeAttr(h.IslandID), h.HandlerID, EscapeAttr(domEvent))
}
