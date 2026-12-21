package lyn

import (
	"context"
	"math"
	"net/http"
	"net/url"
)

// RedirectErr is panicked by PageRedirect and recovered by the page renderer.
type RedirectErr struct {
	URL    string
	Status int
}

func (e RedirectErr) Error() string { return "redirect to " + e.URL }

// NotFoundErr is panicked by PageNotFound and recovered by the page renderer.
type NotFoundErr struct{}

func (NotFoundErr) Error() string { return "not found" }

// PageState tracks document-level metadata accumulated while rendering a page and its layouts.
type PageState struct {
	Title      string
	TitleLayer int
	Layer      int
	Status     int
	Head       []string
	Path       string
	Query      url.Values
	Request    *http.Request
	Routes     *RouteTable
}

func newPageState(path string, query url.Values, r *http.Request, routes *RouteTable) *PageState {
	return &PageState{
		TitleLayer: math.MaxInt,
		Status:     http.StatusOK,
		Path:       path,
		Query:      query,
		Request:    r,
		Routes:     routes,
	}
}

// SetTitle sets the document title if the current render layer has higher precedence
// (lower layer number: page is layer 0, innermost layout is 1, outermost is N).
func (p *PageState) SetTitle(title string) {
	if p.Layer <= p.TitleLayer {
		p.Title = title
		p.TitleLayer = p.Layer
	}
}

// AddHead appends a raw HTML tag to <head> (deduplicated).
func (p *PageState) AddHead(fragment string) {
	for _, h := range p.Head {
		if h == fragment {
			return
		}
	}
	p.Head = append(p.Head, fragment)
}

// -----------------------------------------------------------------------------
// Package-level stubs for `.lyn` files (compiler rewrites calls inside components
// to `__lyn.PageTitle(...)`, `__lyn.Query(...)`, etc.)

func PageTitle(title string)   {}
func PageHead(fragment string) {}
func PageStatus(code int)      {}
func PageRedirect(target string, status ...int) {
	panic(RedirectErr{URL: target, Status: http.StatusFound})
}
func PageNotFound()                { panic(NotFoundErr{}) }
func PagePath() string             { return "/" }
func PageContext() context.Context { return context.Background() }

// PageRequest is the request of the page being rendered: the compiler gives it to a component's body.
func PageRequest() *http.Request    { return nil }
func PageCookie(name string) string { return "" }
func PageURL(component string, params ...map[string]any) string {
	var p map[string]any
	if len(params) > 0 {
		p = params[0]
	}
	return addBase(DefaultRoutes.URL(component, p))
}
func Query(name string, defaultVal ...string) string {
	if len(defaultVal) > 0 {
		return defaultVal[0]
	}
	return ""
}
func QueryInt(name string, defaultVal int) int    { return defaultVal }
func QueryBool(name string, defaultVal bool) bool { return defaultVal }
