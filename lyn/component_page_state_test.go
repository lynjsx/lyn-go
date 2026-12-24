package lyn_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/lyn"
)

func TestComponentRegistryAndRenderContext(t *testing.T) {
	origComps := lyn.DefaultComponents
	lyn.DefaultComponents = lyn.NewComponentRegistry()
	t.Cleanup(func() { lyn.DefaultComponents = origComps })

	lyn.RegisterComponent("A", "jsA", "dbgA")
	lyn.RegisterComponent("B", "jsB", "")
	lyn.RegisterComponent("A", "jsA2", "dbgA2") // overwrite preserves order

	if all := lyn.DefaultComponents.All(); !reflect.DeepEqual(all, []string{"A", "B"}) {
		t.Fatalf("All() = %v, want [A B]", all)
	}
	sc, ok := lyn.DefaultComponents.Get("A")
	if !ok || sc.JS != "jsA2" || sc.DebugJS != "dbgA2" {
		t.Fatalf("unexpected Get(A): %+v ok=%v", sc, ok)
	}

	// NewRenderSession with nil ctx/comps/contexts/r falls back to defaults
	sess := lyn.NewRenderSession(nil, nil, nil, nil, nil)
	if sess.Ctx == nil || sess.Components != lyn.DefaultComponents || sess.Page.Path != "/" {
		t.Fatalf("NewRenderSession defaults failed: %+v", sess)
	}
	sess.MarkUsed("X")
	sess.MarkUsed("X")
	if !reflect.DeepEqual(sess.UsedComponents(), []string{"X"}) {
		t.Fatalf("MarkUsed dedup failed: %v", sess.UsedComponents())
	}

	// BeginIsland on nil RenderContext creates a fresh session
	var nilRC *lyn.RenderContext
	islFromNil := nilRC.BeginIsland("Solo")
	if !islFromNil.IsIsland || islFromNil.ComponentName != "Solo" {
		t.Fatalf("BeginIsland on nil failed")
	}

	// Non-island Child, Capture, Handler, RecordCall, FinishIsland
	rootRC := lyn.NewRenderContext(context.Background())
	childRC := rootRC.Child("ChildComp")
	if childRC.IsIsland || childRC.ComponentName != "ChildComp" || childRC.Session != rootRC.Session {
		t.Fatalf("Child() failed")
	}
	childRC.Capture(map[string]any{"ignored": 1})
	if got := lyn.RenderState(childRC, "s", 9); got != 9 {
		t.Fatalf("RenderState on non-island = %d", got)
	}
	if h := nilRC.Handler(1); !h.IsZero() {
		t.Fatalf("Handler on nil RC should be zero")
	}
	if out := lyn.Render(childRC.FinishIsland(lyn.Element("p", nil, lyn.Text("plain")))); out != "<p>plain</p>" {
		t.Fatalf("FinishIsland on non-island = %q", out)
	}

	// Island: RenderContextVar (matching type & mismatched type), Handler, ReactiveBlock, RecordCall, Remember
	ctxReg := lyn.NewContextRegistry()
	ctxReg.Define("theme", func(context.Context) any { return "dark" })
	ctxReg.Define("wrongType", func(context.Context) any { return 12345 })
	req := httptest.NewRequest(http.MethodGet, "/products?q=shoe&empty=&page=3&badint=abc&ok=true&badbool=nope", nil)
	req.AddCookie(&http.Cookie{Name: "sid", Value: "cookie-from-req"})
	rt := lyn.NewRouteTable()
	rt.RegisterPage(lyn.PageRoute{Component: "pages.Product", Pattern: "/products/{id}"})

	s2 := lyn.NewRenderSession(context.Background(), req, rt, ctxReg, lyn.NewComponentRegistry())
	rc2 := &lyn.RenderContext{Session: s2}
	isl := rc2.BeginIsland("pages.Product")

	if theme := lyn.RenderContextVar(isl, "theme", "theme", "light"); theme != "dark" || isl.State["theme"] != "dark" {
		t.Fatalf("RenderContextVar matching failed: %q state=%v", theme, isl.State)
	}
	if wrong := lyn.RenderContextVar(isl, "wt", "wrongType", "fallback"); wrong != "fallback" || isl.State["wt"] != "fallback" {
		t.Fatalf("RenderContextVar type mismatch should keep initial: %q", wrong)
	}
	if h := isl.Handler(7); h.IslandID != isl.IslandID || h.HandlerID != 7 {
		t.Fatalf("Handler() = %+v", h)
	}
	rb := lyn.Render(isl.ReactiveBlock(2, lyn.Element("span", nil, lyn.Text("blk"))))
	if rb != "<!--pe:b:2--><span>blk</span><!--/pe:b:2-->" {
		t.Fatalf("ReactiveBlock = %q", rb)
	}
	if res := lyn.Remember(isl, "api.Load", []any{1, "a"}, "loaded"); res != "loaded" {
		t.Fatalf("Remember = %q", res)
	}
	if isl.Calls[`api.Load:[1,"a"]`] != "loaded" {
		t.Fatalf("RecordCall missing entry: %v", isl.Calls)
	}
	// Unmarshalable args in RecordCall should still return result without panicking
	if res := isl.RecordCall("api.Bad", []any{func() {}}, "ok"); res != "ok" {
		t.Fatalf("RecordCall unmarshalable args failed")
	}

	// FinishIsland safely encodes </script> in JSON state (json.Marshal escapes < and >)
	lyn.RenderState(isl, "xss", "</script><script>alert(1)</script>")
	// RenderLive registers state + live metadata on island root (data-pe-live) and JSON payload
	liveItems := lyn.RenderLive(isl, "orders", []string{" orders ", "", "orders:42"}, "api.ListOrders", []any{42}, 7, []string{"o1"})
	if len(liveItems) != 1 || liveItems[0] != "o1" || !s2.HasLive() {
		t.Fatalf("RenderLive failed: items=%v hasLive=%v", liveItems, s2.HasLive())
	}
	// RenderLive with empty channels records state only without live binding; non-island returns initial
	_ = lyn.RenderLive(isl, "noopLive", []string{"  "}, "", nil, 0, "ok")
	if _, exists := isl.Live["noopLive"]; exists {
		t.Fatal("empty channels should not register LiveBinding")
	}
	if got := lyn.RenderLive(childRC, "nonIsl", []string{"ch"}, "", nil, 0, 99); got != 99 {
		t.Fatalf("RenderLive on non-island = %d", got)
	}

	fin := lyn.Render(isl.FinishIsland(lyn.Element("section", nil, lyn.Text("hi"))))
	if strings.Contains(fin, `</script><script>`) || !strings.Contains(fin, `\u003c/script\u003e`) {
		t.Fatalf("FinishIsland failed to escape </script> in JSON:\n%s", fin)
	}
	if !strings.Contains(fin, `data-pe-live="`) || !strings.Contains(fin, `"rpc":"api.ListOrders"`) || !strings.Contains(fin, `"cursor":7`) {
		t.Fatalf("FinishIsland missing live metadata:\n%s", fin)
	}

	// Page helpers on rc2 & nilRC
	rc2.PageHead(`<meta name="a" content="1">`)
	rc2.PageHead(`<meta name="a" content="1">`) // deduplicated
	rc2.PageHead(`<meta name="b" content="2">`)
	if len(s2.Page.Head) != 2 {
		t.Fatalf("PageHead dedup failed: %v", s2.Page.Head)
	}
	rc2.PageStatus(http.StatusCreated)
	if s2.Page.Status != http.StatusCreated {
		t.Fatalf("PageStatus = %d", s2.Page.Status)
	}
	if got := rc2.PagePath(); got != "/products" {
		t.Errorf("PagePath = %q", got)
	}
	if got := nilRC.PagePath(); got != "/" {
		t.Errorf("nilRC.PagePath = %q", got)
	}
	if rc2.PageContext() != s2.Ctx {
		t.Errorf("PageContext mismatch")
	}
	if nilRC.PageContext() == nil {
		t.Errorf("nilRC.PageContext returned nil")
	}
	if got := rc2.PageCookie("sid"); got != "cookie-from-req" {
		t.Errorf("PageCookie = %q", got)
	}
	// PageCookie fallback to httpctx Cookie when Page.Request is nil
	httpReq := httptest.NewRequest(http.MethodGet, "/", nil)
	httpReq.AddCookie(&http.Cookie{Name: "ctx_c", Value: "from-ctx"})
	sCtxCookie := lyn.NewRenderSession(lyn.WithHTTP(context.Background(), nil, httpReq), nil, rt, ctxReg, lyn.NewComponentRegistry())
	rcCtxCookie := &lyn.RenderContext{Session: sCtxCookie}
	if got := rcCtxCookie.PageCookie("ctx_c"); got != "from-ctx" {
		t.Errorf("PageCookie ctx fallback = %q", got)
	}
	if got := nilRC.PageCookie("sid"); got != "" {
		t.Errorf("nilRC.PageCookie = %q", got)
	}
	if rc2.PageRequest() == nil || rc2.PageRequest() != s2.Page.Request {
		t.Errorf("PageRequest should be the page's request")
	}
	if rcCtxCookie.PageRequest() != httpReq {
		t.Errorf("PageRequest ctx fallback = %v", rcCtxCookie.PageRequest())
	}
	if nilRC.PageRequest() != nil {
		t.Errorf("nilRC.PageRequest should be nil")
	}
	if lyn.PageRequest() != nil {
		t.Errorf("PageRequest() stub should be nil")
	}
	if got := rc2.PageURL("Product", map[string]any{"id": 99}); got != "/products/99" {
		t.Errorf("PageURL = %q", got)
	}
	if got := nilRC.PageURL("Unknown"); got != "/" {
		t.Errorf("nilRC.PageURL = %q", got)
	}
	if got := rc2.Query("q", "def"); got != "shoe" {
		t.Errorf("Query(q) = %q", got)
	}
	if got := rc2.Query("empty", "def"); got != "" {
		t.Errorf("Query(empty) = %q, want empty string", got)
	}
	if got := rc2.Query("missing", "def"); got != "def" {
		t.Errorf("Query(missing) = %q", got)
	}
	if got := nilRC.Query("q"); got != "" {
		t.Errorf("nilRC.Query = %q", got)
	}
	if got := rc2.QueryInt("page", 1); got != 3 {
		t.Errorf("QueryInt(page) = %d", got)
	}
	if got := rc2.QueryInt("badint", 7); got != 7 {
		t.Errorf("QueryInt(badint) = %d", got)
	}
	if got := rc2.QueryInt("missing", 9); got != 9 {
		t.Errorf("QueryInt(missing) = %d", got)
	}
	if got := rc2.QueryBool("ok", false); !got {
		t.Errorf("QueryBool(ok) = %v", got)
	}
	if got := rc2.QueryBool("badbool", true); !got {
		t.Errorf("QueryBool(badbool) = %v", got)
	}
	if got := rc2.QueryBool("missing", true); !got {
		t.Errorf("QueryBool(missing) = %v", got)
	}
	if rc2.Request() != req {
		t.Errorf("Request() mismatch")
	}
	if nilRC.Request() != nil {
		t.Errorf("nilRC.Request() should be nil")
	}

	// PageRedirect with custom status (301)
	func() {
		defer func() {
			r := recover()
			re, ok := r.(lyn.RedirectErr)
			if !ok || re.Status != http.StatusMovedPermanently || re.URL != "/moved" {
				t.Fatalf("unexpected PageRedirect panic: %#v", r)
			}
		}()
		rc2.PageRedirect("/moved", http.StatusMovedPermanently)
	}()
}

func TestSingleRootInjectionEdgeCases(t *testing.T) {
	rc := lyn.NewRenderContext(context.Background())

	cases := []struct {
		name     string
		html     string
		wantWrap bool // true => wrapped in <div ... style="display:contents">
	}{
		{"simple element", `<div class="a">hi</div>`, false},
		{"void element", `<input type="text">`, false},
		{"self-closing svg with space", `<svg />`, false},
		{"self-closing svg without space", `<svg/>`, true},
		{"comment inside root", `<div><!-- ok --><span>x</span></div>`, false},
		{"double-quoted gt in attr", `<div title="a>b">ok</div>`, false},
		{"single-quoted gt in attr", `<div title='a>b'>ok</div>`, false},
		{"empty", ``, true},
		{"plain text", `hello`, true},
		{"leading comment", `<!-- hi --><div></div>`, true},
		{"closing tag start", `</div>`, true},
		{"trailing text after root", `<div>ok</div>trailing`, true},
		{"unclosed comment inside", `<div><!-- unclosed`, true},
		{"trailing comment at depth 0", `<div>ok</div><!-- after -->`, true},
		{"unclosed open tag", `<div class="x"`, true},
		{"extra closing tag", `<div>ok</div></div>`, true},
		{"two root elements", `<div>a</div><span>b</span>`, true},
		{"unclosed root element", `<div><span>a</span>`, true},
		{"nested island direct root", `<div data-pe-id="pe-inner" data-pe-comp="Inner">x</div>`, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			isl := rc.BeginIsland("TestComp")
			out := lyn.Render(isl.FinishIsland(lyn.RawHTML(tc.html)))
			wrapped := strings.Contains(out, `style="display:contents"`)
			if wrapped != tc.wantWrap {
				t.Errorf("html=%q: wrapped=%v, want %v\nout=%s", tc.html, wrapped, tc.wantWrap, out)
			}
		})
	}
}

func TestPageStubsAndStateAndHTTPCtx(t *testing.T) {
	// Error string methods
	if got := (lyn.RedirectErr{URL: "/a", Status: 302}).Error(); got != "redirect to /a" {
		t.Errorf("RedirectErr.Error() = %q", got)
	}
	if got := (lyn.NotFoundErr{}).Error(); got != "not found" {
		t.Errorf("NotFoundErr.Error() = %q", got)
	}

	// Package-level page stubs
	lyn.PageTitle("ignored")
	lyn.PageHead("<meta>")
	lyn.PageStatus(200)
	if lyn.PagePath() != "/" {
		t.Errorf("PagePath() stub")
	}
	if lyn.PageContext() == nil {
		t.Errorf("PageContext() stub")
	}
	if lyn.PageCookie("a") != "" {
		t.Errorf("PageCookie() stub")
	}
	if lyn.PageURL("NonExistent") != "/" {
		t.Errorf("PageURL() stub")
	}
	if lyn.PageURL("NonExistent", map[string]any{"k": "v"}) != "/" {
		t.Errorf("PageURL(params) stub")
	}
	if lyn.Query("a") != "" || lyn.Query("a", "def") != "def" {
		t.Errorf("Query() stub")
	}
	if lyn.QueryInt("a", 5) != 5 {
		t.Errorf("QueryInt() stub")
	}
	if !lyn.QueryBool("a", true) {
		t.Errorf("QueryBool() stub")
	}
	func() {
		defer func() {
			if _, ok := recover().(lyn.RedirectErr); !ok {
				t.Fatal("PageRedirect stub did not panic RedirectErr")
			}
		}()
		lyn.PageRedirect("/x")
	}()
	func() {
		defer func() {
			if _, ok := recover().(lyn.NotFoundErr); !ok {
				t.Fatal("PageNotFound stub did not panic NotFoundErr")
			}
		}()
		lyn.PageNotFound()
	}()

	// state.go
	if lyn.State(42) != 42 {
		t.Errorf("State() failed")
	}
	if lyn.Context("k", "v") != "v" {
		t.Errorf("Context() failed")
	}
	if lyn.Live("init") != "init" {
		t.Errorf("Live() failed")
	}
	if lyn.LiveChannel("orders", 123) != 123 {
		t.Errorf("LiveChannel() failed")
	}
	// TrackLiveReads without and with LiveTracker hook
	origTracker := lyn.LiveTracker
	t.Cleanup(func() { lyn.LiveTracker = origTracker })
	lyn.LiveTracker = nil
	ran := false
	bg := context.Background()
	resEmpty := lyn.TrackLiveReads(bg, func(ctx context.Context) { ran = ctx == bg })
	if !ran || len(resEmpty.Channels) != 0 || resEmpty.Cursor != 0 {
		t.Fatalf("TrackLiveReads default failed: ran=%v res=%+v", ran, resEmpty)
	}
	_ = lyn.TrackLiveReads(context.Background(), nil)
	lyn.LiveTracker = func(ctx context.Context, fn func(context.Context)) lyn.LiveTrackResult {
		if fn != nil {
			fn(ctx)
		}
		return lyn.LiveTrackResult{Channels: []string{"orders"}, Cursor: 9}
	}
	ran = false
	resHook := lyn.TrackLiveReads(context.Background(), func(context.Context) { ran = true })
	if !ran || len(resHook.Channels) != 1 || resHook.Channels[0] != "orders" || resHook.Cursor != 9 {
		t.Fatalf("TrackLiveReads with hook failed: ran=%v res=%+v", ran, resHook)
	}

	// Call & CallOptions
	cData, cStatus, cErr, cLoad, cRun, cProg := lyn.Call[string](
		"/api/items",
		lyn.CallMethod("POST"),
		lyn.CallLazy(true),
		lyn.CallBody(map[string]any{"x": 1}),
		lyn.CallHeaders(map[string]string{"X-Test": "1"}),
		lyn.CallCredentials("include"),
	)
	if cData != "" || cStatus != "idle" || cErr != "" || cLoad || cRun == nil || cProg != 0 {
		t.Fatalf("Call() unexpected placeholder result: %q %q %q %v %v %d", cData, cStatus, cErr, cLoad, cRun != nil, cProg)
	}
	cRun("extra")

	lyn.Navigate("/home", lyn.WithReload(), lyn.WithReplace(), lyn.WithShallow(), lyn.WithTitle("Home"))

	var zeroH lyn.Handler
	if !zeroH.IsZero() {
		t.Errorf("zero handler IsZero should be true")
	}
	if a := zeroH.Attr("click"); a.Name != "" || a.Value != nil {
		t.Errorf("zero handler Attr = %+v", a)
	}
	if s := lyn.HandlerAttrString(zeroH, "click"); s != "" {
		t.Errorf("zero HandlerAttrString = %q", s)
	}
	h := lyn.Handler{IslandID: "pe-1", HandlerID: 3}
	if h.IsZero() {
		t.Errorf("non-zero handler IsZero should be false")
	}
	if a := h.Attr("click"); a.Name != "data-pe-h" || a.Value != "pe-1:3:click" {
		t.Errorf("handler Attr = %+v", a)
	}
	if s := lyn.HandlerAttrString(h, "click"); s != ` data-pe-h="pe-1:3:click"` {
		t.Errorf("HandlerAttrString = %q", s)
	}

	// httpctx.go
	if lyn.Request(nil) != nil || lyn.ResponseWriter(nil) != nil {
		t.Errorf("nil ctx should return nil req/res")
	}
	if lyn.Cookie(nil, "a") != "" {
		t.Errorf("nil ctx Cookie should be empty")
	}
	lyn.SetCookie(nil, &http.Cookie{Name: "a", Value: "1"})

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(&http.Cookie{Name: "token", Value: "xyz"})
	rec := httptest.NewRecorder()
	ctx := lyn.WithHTTP(nil, rec, req)
	if lyn.Request(ctx) != req || lyn.ResponseWriter(ctx) != rec {
		t.Fatalf("WithHTTP failed to attach req/res")
	}
	if got := lyn.Cookie(ctx, "token"); got != "xyz" {
		t.Errorf("Cookie(token) = %q", got)
	}
	if got := lyn.Cookie(ctx, "missing"); got != "" {
		t.Errorf("Cookie(missing) = %q", got)
	}
	lyn.SetCookie(ctx, nil) // no-op
	lyn.SetCookie(ctx, &http.Cookie{Name: "session", Value: "s1"})
	if !strings.Contains(rec.Header().Get("Set-Cookie"), "session=s1") {
		t.Errorf("SetCookie header missing: %q", rec.Header().Get("Set-Cookie"))
	}
}

func TestContextRegistryPoliciesAndMatching(t *testing.T) {
	origCtxs := lyn.DefaultContexts
	lyn.DefaultContexts = lyn.NewContextRegistry()
	t.Cleanup(func() { lyn.DefaultContexts = origCtxs })

	lyn.DefineContext("user", func(context.Context) any { return "alice" }, lyn.ContextPolicy{Readonly: true})
	lyn.SetContextStrict(true)
	pols, strict := lyn.DefaultContexts.Policies()
	if !strict || !pols["user"].Readonly {
		t.Fatalf("Policies() = %+v strict=%v", pols, strict)
	}

	// NewContextStore with nil registry uses DefaultContexts
	defStore := lyn.NewContextStore(context.Background(), nil)
	if got := defStore.Use("user", "guest", "Page"); got != "alice" {
		t.Fatalf("default store Use(user) = %v", got)
	}

	// Full policy matrix
	reg := lyn.NewContextRegistry()
	reg.SetStrict(true)
	calls := 0
	reg.Define("cached", func(context.Context) any {
		calls++
		return "val"
	})
	reg.Define("nilResolver", nil)
	reg.Define("serverOnly", func(context.Context) any { return "srv" }, lyn.ContextPolicy{ServerOnly: true})
	reg.Define("exactAllow", func(context.Context) any { return 1 }, lyn.ContextPolicy{Allow: []string{"ExactComp"}})
	reg.Define("starAllow", func(context.Context) any { return 2 }, lyn.ContextPolicy{Allow: []string{"*"}})
	reg.Define("prefixAllow", func(context.Context) any { return 3 }, lyn.ContextPolicy{Allow: []string{"app/admin/*"}})
	reg.Define("guarded", func(context.Context) any { return 4 }, lyn.ContextPolicy{
		Guard: func(_ context.Context, comp string) bool { return comp == "Allowed" },
	})

	store := lyn.NewContextStore(context.Background(), reg)

	// Explicitly Set unknown key is allowed even in strict mode
	store.Set("manual", "ok")
	if got := store.Use("manual", "def", "Any"); got != "ok" {
		t.Fatalf("Set key Use = %v", got)
	}

	// Caching: resolver only runs once
	if store.Use("cached", "", "Comp") != "val" || store.Use("cached", "", "Comp") != "val" || calls != 1 {
		t.Fatalf("expected resolver called once, got calls=%d", calls)
	}

	// Nil resolver falls back to initial and caches it
	if got := store.Use("nilResolver", "initVal", "Comp"); got != "initVal" {
		t.Fatalf("nilResolver = %v", got)
	}

	// ServerOnly allowed when component == ""
	if got := store.Use("serverOnly", "", ""); got != "srv" {
		t.Fatalf("serverOnly with empty component = %v", got)
	}

	// Allow patterns: exact, *, deep prefix wildcard (fails path.Match due to extra '/', hits HasSuffix "*")
	if store.Use("exactAllow", 0, "ExactComp") != 1 {
		t.Fatal("exactAllow failed")
	}
	if store.Use("starAllow", 0, "Anything") != 2 {
		t.Fatal("starAllow failed")
	}
	if store.Use("prefixAllow", 0, "app/admin/deep/Page") != 3 {
		t.Fatal("prefixAllow deep wildcard failed")
	}

	// Allow denied panics 403
	func() {
		defer func() {
			r := recover()
			if err, ok := r.(*lyn.RpcError); !ok || err.Status != http.StatusForbidden {
				t.Fatalf("expected 403 for disallowed component, got %v", r)
			}
		}()
		store.Use("exactAllow", 0, "OtherComp")
	}()

	// Guard allow & deny
	if store.Use("guarded", 0, "Allowed") != 4 {
		t.Fatal("guarded allow failed")
	}
	func() {
		defer func() {
			r := recover()
			if err, ok := r.(*lyn.RpcError); !ok || err.Status != http.StatusForbidden {
				t.Fatalf("expected 403 for Guard deny, got %v", r)
			}
		}()
		store.Use("guarded", 0, "Blocked")
	}()

	// ClosestMatch short target (len <= 3), empty string edge cases
	if got := lyn.ClosestMatch("ab", []string{"", "xyz", "ab"}); got != "ab" {
		t.Errorf("ClosestMatch short = %q", got)
	}
	if got := lyn.ClosestMatch("", []string{"abc"}); got != "" {
		t.Errorf("ClosestMatch empty = %q", got)
	}
	if got := lyn.ClosestMatch("zzzzzzzz", []string{"alpha", "beta"}); got != "" {
		t.Errorf("ClosestMatch no match = %q", got)
	}
}

func TestZIndexAdditionalEdgeCases(t *testing.T) {
	lyn.ZIndexReset()
	t.Cleanup(lyn.ZIndexReset)

	// Empty layer name resolves to "base" (0)
	if got := lyn.ZIndex(""); got != 0 {
		t.Fatalf("ZIndex('') = %d, want 0", got)
	}

	// ZIndexNext / ZIndexCurrent with no args default to "modal"
	if got := lyn.ZIndexCurrent(); got != 500 {
		t.Fatalf("ZIndexCurrent() = %d, want 500", got)
	}
	if got := lyn.ZIndexNext(); got != 501 {
		t.Fatalf("ZIndexNext() = %d, want 501", got)
	}

	// Unknown layer panics with sorted known layer list
	func() {
		defer func() {
			r := recover()
			msg, ok := r.(string)
			if !ok || !strings.Contains(msg, "unknown z-index layer") || !strings.Contains(msg, "modal") {
				t.Fatalf("unexpected panic for unknown layer: %v", r)
			}
		}()
		lyn.ZIndex("doesnotexist")
	}()

	// ZIndexCSSVars with custom selector and equal-value tie-breaker sorting
	if err := lyn.ZIndexConfigure(map[string]int{"zeta": 250, "alpha": 250}); err != nil {
		t.Fatal(err)
	}
	css := lyn.ZIndexCSSVars(".app-root")
	if !strings.HasPrefix(css, ".app-root{") {
		t.Fatalf("custom selector missing: %s", css)
	}
	idxAlpha := strings.Index(css, "--z-alpha:250")
	idxZeta := strings.Index(css, "--z-zeta:250")
	if idxAlpha < 0 || idxZeta < 0 || idxAlpha >= idxZeta {
		t.Fatalf("expected alpha before zeta in tie-breaker sort: %s", css)
	}
}

// A component body that calls ZIndexNext does it once for each page view, and nothing on the server gives the number back.
func TestZIndexNextOnTheServerDoesNotGrowForever(t *testing.T) {
	lyn.ZIndexReset()
	t.Cleanup(lyn.ZIndexReset)
	for i := 0; i < 1000; i++ {
		if got, want := lyn.ZIndexNext("modal"), 501+i%99; got != want {
			t.Fatalf("call %d: %d, want %d", i+1, got, want)
		}
		if got := lyn.ZIndexCurrent("modal"); got >= lyn.ZIndex("popover") {
			t.Fatalf("call %d: a dialog at %d is above the popovers", i+1, got)
		}
	}
	if n := len(lyn.ZIndexStack("modal")); n > 99 {
		t.Fatalf("%d numbers are kept", n)
	}
	// Those that are given back make room as before, whatever their order
	lyn.ZIndexReset()
	for i := 0; i < 1000; i++ {
		a, b := lyn.ZIndexNext("modal"), lyn.ZIndexNext("modal")
		if a != 501 || b != 502 || !lyn.ZIndexRelease("modal", a) || !lyn.ZIndexRelease("modal", b) {
			t.Fatalf("round %d: %d and %d", i, a, b)
		}
	}
	// One that stays open while others come and go: the numbers stay below the next layer
	lyn.ZIndexNext("modal")
	for i := 0; i < 1000; i++ {
		z := lyn.ZIndexNext("modal")
		w := lyn.ZIndexNext("modal")
		lyn.ZIndexRelease("modal", z)
		if w >= 600 {
			t.Fatalf("round %d: %d", i, w)
		}
	}
}
