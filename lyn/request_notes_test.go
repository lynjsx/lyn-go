package lyn_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/lyn"
)

// A loop over thousands of rows doesn't fill the memory: the first statements are kept, all are counted.
func TestRequestNotesAreBounded(t *testing.T) {
	app := lyn.NewApp()
	app.Routes = lyn.NewRouteTable()
	app.Routes.RegisterEndpoint(lyn.EndpointRoute{Method: http.MethodPost, Pattern: "/many", Name: "many",
		Handle: func(ctx context.Context, _ map[string]string, _ url.Values, _ []byte) (any, error) {
			if !lyn.NotingQueries(ctx) {
				t.Error("the request isn't profiled")
			}
			for range 1000 {
				lyn.NoteQuery(ctx, lyn.QueryNote{SQL: "SELECT 1", DurationMs: 0.5})
			}
			return "ok", nil
		}})
	var rec lyn.RequestRecord
	app.OnRequest = func(r lyn.RequestRecord) { rec = r }
	r := httptest.NewRequest(http.MethodPost, "/many", strings.NewReader(`{"a":"`+strings.Repeat("x", 2*lyn.ProfiledBodyBytes)+`"}`))
	r.Header.Set("Content-Type", "application/json")
	app.ServeHTTP(httptest.NewRecorder(), r)
	if len(rec.Queries) != 200 || rec.QueryCount != 1000 || rec.TotalSQLMs != 500 {
		t.Errorf("%d queries kept, %d counted, %v ms", len(rec.Queries), rec.QueryCount, rec.TotalSQLMs)
	}
	if len(rec.Body) != 0 && len(rec.Body) != lyn.ProfiledBodyBytes {
		t.Errorf("%d bytes of the body kept", len(rec.Body))
	}
	// Outside a request, or without a profiler, nothing happens
	lyn.NoteQuery(context.Background(), lyn.QueryNote{SQL: "SELECT 1"})
	if lyn.NotingQueries(context.Background()) || lyn.NotingQueries(nil) { //nolint:staticcheck // nil is what a careless caller passes
		t.Error("a query outside a request is noted")
	}
	app.OnRequest = nil
	app.Routes.RegisterEndpoint(lyn.EndpointRoute{Method: http.MethodGet, Pattern: "/quiet", Name: "quiet",
		Handle: func(ctx context.Context, _ map[string]string, _ url.Values, _ []byte) (any, error) {
			return lyn.NotingQueries(ctx), nil
		}})
	w := httptest.NewRecorder()
	app.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/quiet", nil))
	var noting bool
	if err := json.Unmarshal(w.Body.Bytes(), &noting); err != nil || noting {
		t.Errorf("without a profiler: %s %v", w.Body.String(), err)
	}
}

func namedMiddleware(next http.Handler) http.Handler { return next }

func TestMiddlewareNames(t *testing.T) {
	app := lyn.NewApp()
	if got := app.MiddlewareNames(); got == nil || len(got) != 0 {
		t.Errorf("none = %#v", got)
	}
	app.Use(namedMiddleware, func(next http.Handler) http.Handler { return next })
	got := app.MiddlewareNames()
	if len(got) != 2 || !strings.HasSuffix(got[0], "lyn_test.namedMiddleware") || !strings.Contains(got[1], "TestMiddlewareNames") {
		t.Errorf("names %q", got)
	}
}
