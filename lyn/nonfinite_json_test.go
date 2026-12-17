package lyn_test

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/lyn"
)

// DC-10: NaN and ±Inf in island state are written as null (as JSON.stringify does), so the state script is
// never left empty and the island still hydrates.
func TestIslandStateWithNonFiniteFloats(t *testing.T) {
	rc := lyn.NewRenderContext(context.Background()).BeginIsland("demo.Stats")
	nan := lyn.RenderState(rc, "nan", math.NaN())
	inf := lyn.RenderState(rc, "inf", []float64{1.5, math.Inf(1), math.Inf(-1)})
	html := lyn.Render(rc.FinishIsland(lyn.Element("div", nil, rc.ReactiveText(0, nan), rc.ReactiveText(1, inf))))
	start := strings.Index(html, `<script type="application/json"`)
	if start < 0 {
		t.Fatalf("no state script: %s", html)
	}
	body := html[strings.Index(html[start:], ">")+start+1:]
	body = body[:strings.Index(body, "</script>")]
	var payload map[string]any
	if err := json.Unmarshal([]byte(body), &payload); err != nil {
		t.Fatalf("state script is not JSON (%v): %q", err, body)
	}
	if !strings.Contains(body, `"nan":null`) || !strings.Contains(body, `"inf":[1.5,null,null]`) {
		t.Fatalf("non-finite floats not written as null: %s", body)
	}
}

// DC-11: a server function or endpoint returning NaN/±Inf answers 200 with null in their place, and a result
// that can't be encoded at all answers a 500 with a JSON error, never a 200 with an empty body.
func TestRPCAndEndpointResultsWithNonFiniteFloats(t *testing.T) {
	srv := lyn.NewServerRegistry()
	srv.Register("m.Inf", lyn.ServerFuncMeta{
		Call: func(context.Context, []json.RawMessage, map[string]json.RawMessage) (any, error) {
			return map[string]any{"v": math.Inf(1), "w": []float64{math.NaN(), 2}}, nil
		},
	})
	srv.Register("m.Chan", lyn.ServerFuncMeta{
		Call: func(context.Context, []json.RawMessage, map[string]json.RawMessage) (any, error) {
			return make(chan int), nil
		},
	})
	post := func(body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "http://app.test/_lyn/rpc", strings.NewReader(body))
		r.Host = "app.test"
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Lyn-Rpc", "1")
		w := httptest.NewRecorder()
		srv.HandleHTTP(w, r)
		return w
	}
	if w := post(`{"fn":"m.Inf"}`); w.Code != 200 || !strings.Contains(w.Body.String(), `{"v":null,"w":[null,2]}`) {
		t.Fatalf("RPC +Inf: %d %q", w.Code, w.Body.String())
	}
	if w := post(`{"fn":"m.Chan"}`); w.Code != http.StatusInternalServerError || !json.Valid(w.Body.Bytes()) || !strings.Contains(w.Body.String(), `"ok":false`) {
		t.Fatalf("RPC unencodable result: %d %q", w.Code, w.Body.String())
	}

	endpoint := func(v any) *httptest.ResponseRecorder {
		ep := &lyn.EndpointRoute{
			Name: "api.Inf",
			Handle: func(context.Context, map[string]string, url.Values, []byte) (any, error) {
				return v, nil
			},
		}
		w := httptest.NewRecorder()
		lyn.ServeEndpoint(w, httptest.NewRequest(http.MethodGet, "/api/inf", nil), ep, nil, nil, false)
		return w
	}
	if w := endpoint(map[string]float64{"v": math.Inf(-1)}); w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"v":null}` {
		t.Fatalf("endpoint -Inf: %d %q", w.Code, w.Body.String())
	}
	if w := endpoint(func() {}); w.Code != http.StatusInternalServerError || !json.Valid(w.Body.Bytes()) {
		t.Fatalf("endpoint unencodable result: %d %q", w.Code, w.Body.String())
	}
	// A whole float beyond 2^53 stays a number for the browser (DC-03): exponent form, not digits it would
	// take for an exact integer
	if w := endpoint(map[string]float64{"v": 1e20}); strings.TrimSpace(w.Body.String()) != `{"v":1e+20}` {
		t.Fatalf("endpoint 1e20: %q", w.Body.String())
	}
}

// Strings from the browser: a cut character arrives as U+FFFD (JSON.stringify escapes the lone surrogate the
// browser holds it as), and a body that isn't valid UTF-8 is a 400, never quietly changed.
func TestRequestBodiesMustBeUTF8(t *testing.T) {
	srv := lyn.NewServerRegistry()
	var got string
	srv.Register("m.Echo", lyn.ServerFuncMeta{
		Call: func(_ context.Context, pos []json.RawMessage, _ map[string]json.RawMessage) (any, error) {
			return nil, json.Unmarshal(pos[0], &got)
		},
	})
	post := func(body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "http://app.test/_lyn/rpc", strings.NewReader(body))
		r.Host = "app.test"
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Lyn-Rpc", "1")
		w := httptest.NewRecorder()
		srv.HandleHTTP(w, r)
		return w
	}
	if w := post(`{"fn":"m.Echo","args":["a\udcc3b"]}`); w.Code != 200 || got != "a�b" {
		t.Fatalf("lone surrogate: %d %q %q", w.Code, w.Body.String(), got)
	}
	if w := post("{\"fn\":\"m.Echo\",\"args\":[\"a\xc3b\"]}"); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "not valid UTF-8") {
		t.Fatalf("invalid UTF-8 RPC body: %d %q", w.Code, w.Body.String())
	}

	ep := &lyn.EndpointRoute{
		Name: "api.Echo",
		Handle: func(_ context.Context, _ map[string]string, _ url.Values, body []byte) (any, error) {
			return string(body), nil
		},
	}
	r := httptest.NewRequest(http.MethodPost, "/api/echo", strings.NewReader("{\"s\":\"\xff\"}"))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	lyn.ServeEndpoint(w, r, ep, nil, nil, false)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "not valid UTF-8") {
		t.Fatalf("invalid UTF-8 endpoint body: %d %q", w.Code, w.Body.String())
	}
}
