package compiler

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	lynrt "github.com/lyn-framework/lyn-go/src/runtime"
)

func writeFile(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestServiceDirectiveAndProjectDiscovery(t *testing.T) {
	// 1. ParseDirectives unit test
	src := `package svc

import (
	"context"
	"github.com/lyn-framework/lyn-go/lyn"
)

//lyn:service billing
//lyn:auth admin
//lyn:ratelimit 30 1m
//lyn:middleware audit
func ChargeCard(ctx context.Context, amount int) (string, error) {
	return "ok", nil
}

//lyn:service
func IgnoredEmptyService() {}

func Dashboard() lyn.Node {
	return <button onClick={() => ChargeCard(100)}>Pay</button>
}
`
	cf, err := CompileSingleFile("svc.lyng", "demo/svc", src)
	if err != nil {
		t.Fatalf("CompileSingleFile failed: %v", err)
	}
	if !strings.Contains(cf.GoCode, `Service:`) || !strings.Contains(cf.GoCode, `"billing"`) {
		t.Errorf("expected Service: \"billing\" in RegisterServerFunc:\n%s", cf.GoCode)
	}
	if len(cf.Unit.Functions) < 2 || cf.Unit.Functions[0].Service != "billing" || cf.Unit.Functions[0].Directives.Service != "billing" {
		t.Errorf("expected FuncInfo.Service == billing, got %+v", cf.Unit.Functions)
	}
	if cf.Unit.Functions[1].Service != "" {
		t.Errorf("expected empty service for bare //lyn:service, got %q", cf.Unit.Functions[1].Service)
	}

	// 2. Project-wide service discovery (including standalone //lyn:service without handler caller)
	dir := t.TempDir()
	writeFile(t, dir, "go.mod", "module demo\n\ngo 1.24\n")
	writeFile(t, dir, "ui/billing/rpc.lyng", `package billing

import "context"

//lyn:service billing
func Charge(ctx context.Context, cents int) (bool, error) {
	return true, nil
}

//lyn:service billing
func Refund(ctx context.Context, id string) error {
	return nil
}
`)
	writeFile(t, dir, "ui/fraud/rpc.lyng", `package fraud

//lyn:service fraud
func Score(amount int) int {
	return amount / 10
}
`)
	writeFile(t, dir, "ui/pages/index.lyng", `package pages

import (
	"demo/ui/fraud"
	"github.com/lyn-framework/lyn-go/lyn"
)

func Index() lyn.Node {
	s := lyn.State(0)
	return <button onClick={() => s = fraud.Score(100)}>{s}</button>
}
`)

	res, err := CompileProject(dir, true)
	if err != nil {
		t.Fatalf("CompileProject failed: %v", err)
	}
	if len(res.Services["billing"]) != 2 || res.Services["billing"][0] != "demo/ui/billing.Charge" || res.Services["billing"][1] != "demo/ui/billing.Refund" {
		t.Errorf("unexpected billing service entries: %+v", res.Services["billing"])
	}
	if len(res.Services["fraud"]) != 1 || res.Services["fraud"][0] != "demo/ui/fraud.Score" {
		t.Errorf("unexpected fraud service entries: %+v", res.Services["fraud"])
	}
	foundBillingEntry := false
	for _, e := range res.ServerFuncs {
		if e.FQN == "demo/ui/billing.Charge" && e.Service == "billing" && e.Func != nil {
			foundBillingEntry = true
		}
	}
	if !foundBillingEntry {
		t.Errorf("expected ServerFuncEntry for billing.Charge, got %+v", res.ServerFuncs)
	}
}

func TestLiveAndLiveChannelCompilation(t *testing.T) {
	src := `package pages

import (
	"context"
	"github.com/lyn-framework/lyn-go/lyn"
)

func ListOrders() []string {
	return []string{"A"}
}

func GetOrder(ctx context.Context, id string) string {
	return id
}

func Orders(id string) lyn.Node {
	orders := lyn.Live(ListOrders())
	detail := lyn.Live(GetOrder(lyn.PageContext(), id))
	explicit := lyn.Live[[]int]([]int{1, 2})
	made := lyn.Live(make(map[string]int))
	num := lyn.Live(42)
	flt := lyn.Live(3.14)
	str := lyn.Live("ok")
	flag := lyn.Live(true)
	unknown := lyn.Live(id)
	feed := lyn.LiveChannel("orders:"+id, ListOrders())
	typedFeed := lyn.LiveChannel[[]string]("typed", nil)
	short1 := live(ListOrders())
	short2 := live("alerts", []string{"hi"})
	total := len(orders)
	return (
		<div>
			<span>{total}</span>
			<span>{detail}</span>
			<span>{len(explicit)}</span>
			<span>{made["a"]}</span>
			<span>{num}</span>
			<span>{flt}</span>
			<span>{str}</span>
			<span>{flag ? "y" : "n"}</span>
			<span>{unknown}</span>
			<span>{len(feed)}</span>
			<span>{len(typedFeed)}</span>
			<span>{len(short1)}</span>
			<span>{len(short2)}</span>
		</div>
	)
}
`
	cf, err := CompileSingleFile("orders.lyng", "demo/pages", src)
	if err != nil {
		t.Fatalf("CompileSingleFile failed: %v\nGo:\n%s", err, cf.GoCode)
	}

	// Verify 1-arg TrackLiveReads + RenderLive + auto RPC + context skipping
	for _, want := range []string{
		`var __liveVal_orders []string`,
		`__liveTrack_orders := lyn.TrackLiveReads(__lyn.PageContext(), func(__liveCtx context.Context)`,
		`orders := lyn.RenderLive(__lyn, "orders", __liveTrack_orders.Channels, "demo/pages.ListOrders", nil, __liveTrack_orders.Cursor, __liveVal_orders)`,
		`detail := lyn.RenderLive(__lyn, "detail", __liveTrack_detail.Channels, "demo/pages.GetOrder", []any{id}, __liveTrack_detail.Cursor, __liveVal_detail)`,
		`__liveVal_detail = GetOrder(__liveCtx, id)`,
		`var __liveVal_explicit []int`,
		`var __liveVal_made map[string]int`,
		`var __liveVal_num int`,
		`var __liveVal_flt float64`,
		`var __liveVal_str string`,
		`var __liveVal_flag bool`,
		`var __liveVal_unknown any`,
		`feed := lyn.RenderLive(__lyn, "feed", []string{"orders:" + id}, "demo/pages.ListOrders", nil, 0, ListOrders())`,
		`typedFeed := lyn.RenderLive[[]string](__lyn, "typedFeed", []string{"typed"}, "", nil, 0, nil)`,
		`lyn.RegisterServerFunc("demo/pages.ListOrders"`,
		`lyn.RegisterServerFunc("demo/pages.GetOrder"`,
	} {
		if !strings.Contains(cf.GoCode, want) {
			t.Errorf("expected GoCode to contain %q\n--- GoCode ---\n%s", want, cf.GoCode)
		}
	}

	js := cf.ComponentJS["demo/pages.Orders"]
	if !strings.Contains(js, "live:true") {
		t.Errorf("expected live:true in JS, got: %s", js)
	}
	if !strings.Contains(js, "__pe.go.len(__s.orders)") {
		t.Errorf("expected reactive derived expr referencing live var orders, got: %s", js)
	}
	prelude := lynrt.InlinePrelude(js)
	if !strings.Contains(prelude, "live") {
		t.Errorf("expected runtime InlinePrelude to include live.js for JS %q", js)
	}
}

func TestLiveCrossPackageAndPlainGoTypeInference(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "go.mod", "module demo\n\ngo 1.24\n")
	writeFile(t, dir, "core/orders.go", `package core

type Order struct {
	ID string `+"`json:\"id\"`"+`
}

func FetchOrders() []Order { return nil }
func FetchFixed() [2]Order { return [2]Order{} }
func FetchMap() map[string]*Order { return nil }
`)
	writeFile(t, dir, "ui/lib/rpc.lyng", `package lib

import "demo/core"

func ListFromRPC() []core.Order { return nil }
func LocalStructList() []Item { return nil }

type Item struct {
	Name string
}
`)
	writeFile(t, dir, "ui/pages/index.lyng", `package pages

import (
	"demo/core"
	"demo/ui/lib"
	"github.com/lyn-framework/lyn-go/lyn"
)

func Index() lyn.Node {
	a := lyn.Live(core.FetchOrders())
	b := lyn.Live(core.FetchFixed())
	c := lyn.Live(core.FetchMap())
	d := lyn.Live(lib.ListFromRPC())
	e := lyn.Live(lib.LocalStructList())
	return <div>{len(a)} {len(b)} {len(c)} {len(d)} {len(e)}</div>
}
`)
	res, err := CompileProject(dir, true)
	if err != nil {
		t.Fatalf("CompileProject failed: %v", err)
	}
	var indexGo string
	for _, cf := range res.Compiled {
		if strings.HasSuffix(cf.SourceFile, "index.lyng") {
			indexGo = cf.GoCode
		}
	}
	for _, want := range []string{
		`var __liveVal_a []core.Order`,
		`var __liveVal_b [2]core.Order`,
		`var __liveVal_c map[string]*core.Order`,
		`var __liveVal_d []core.Order`,
		`var __liveVal_e []lib.Item`,
		`"demo/ui/lib.ListFromRPC"`,
		`"demo/ui/lib.LocalStructList"`,
	} {
		if !strings.Contains(indexGo, want) {
			t.Errorf("expected %q in index GoCode:\n%s", want, indexGo)
		}
	}
}

func TestLiveErrors(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want string
	}{
		{
			name: "nested live",
			src:  "package p\nimport \"github.com/lyn-framework/lyn-go/lyn\"\nfunc C(ok bool) lyn.Node { if ok { x := lyn.Live(1); _ = x }; return <div/> }",
			want: "top level",
		},
		{
			name: "nested live channel",
			src:  "package p\nimport \"github.com/lyn-framework/lyn-go/lyn\"\nfunc C(ok bool) lyn.Node { if ok { x := lyn.LiveChannel(\"ch\", 1); _ = x }; return <div/> }",
			want: "top level",
		},
		{
			name: "mutate live state",
			src:  "package p\nimport \"github.com/lyn-framework/lyn-go/lyn\"\nfunc C() lyn.Node { x := lyn.Live(1); x = 2; return <div>{x}</div> }",
			want: "only be modified inside an event handler",
		},
		{
			name: "live collides with call trigger",
			src:  "package p\nimport \"github.com/lyn-framework/lyn-go/lyn\"\nfunc C() lyn.Node { _, _, _, _, goRun := lyn.Call(\"/a\"); goRun := lyn.Live(1); return <div>{goRun}</div> }",
			want: "collides with call trigger",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := CompileSingleFile("err.lyng", "p", tc.src)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("expected error containing %q, got %v", tc.want, err)
			}
		})
	}
}

func TestCallCompilationAndRuntimeAlignment(t *testing.T) {
	src := `package pages

import "github.com/lyn-framework/lyn-go/lyn"

func LoadUser(id string) string {
	return "user:" + id
}

func ApiDemo(tok string, dynMethod string, isLazy bool) lyn.Node {
	q := lyn.State("hello")
	items, status, errMsg, loading, run := lyn.Call("/api/items?q=" + q)
	res, upStatus, upErr, upLoad, upload, progress := lyn.Call[string](
		"/api/upload",
		lyn.CallMethod("POST"),
		lyn.CallBody(map[string]any{"q": q}),
		lyn.CallHeaders(map[string]string{"X-Tok": tok}),
		lyn.CallCredentials("include"),
	)
	ping, _, _, _, doPing := lyn.Call("/api/ping", lyn.CallMethod("HEAD"), lyn.CallLazy(isLazy))
	dynData, _, _, _, doDyn := lyn.Call("/api/dyn", lyn.CallMethod(dynMethod))
	cbData, _, _, _, runCb := lyn.Call(func(id string, _ int) any {
		return LoadUser(id)
	})
	autoData, _, _, _, _ := call(func() any {
		return fetch("/api/auto")
	}, CallLazy(false))

	return (
		<div>
			<p>{status} {errMsg} {loading ? "busy" : "idle"} {items}</p>
			<p>{upStatus} {upErr} {upLoad ? "u" : ""} {res} {progress}%</p>
			<p>{ping} {dynData} {cbData} {autoData}</p>
			<button onClick={run}>Refetch</button>
			<button onClick={() => upload("/api/upload", q)}>Upload</button>
			<button onClick={() => doPing()}>Ping</button>
			<button onClick={() => doDyn()}>Dyn</button>
			<button onClick={() => runCb("42", 1)}>Load</button>
			{loading ? <button onClick={run}>RetryInBlock</button> : nil}
		</div>
	)
}
`
	cf, err := CompileSingleFile("call.lyng", "demo/pages", src)
	if err != nil {
		t.Fatalf("CompileSingleFile failed: %v\nGo:\n%s", err, cf.GoCode)
	}

	// Verify generated Go has SSR RenderState initializers and typed zero var
	for _, want := range []string{
		`items := lyn.RenderState[any](__lyn, "items", nil)`,
		`status := lyn.RenderState(__lyn, "status", "idle")`,
		`errMsg := lyn.RenderState(__lyn, "errMsg", "")`,
		`loading := lyn.RenderState(__lyn, "loading", false)`,
		`run := func(...any) {}`,
		`var __callZero1 string`,
		`res := lyn.RenderState(__lyn, "res", __callZero1)`,
		`progress := lyn.RenderState(__lyn, "progress", 0)`,
		`lyn.RegisterServerFunc("demo/pages.LoadUser"`,
	} {
		if !strings.Contains(cf.GoCode, want) {
			t.Errorf("expected GoCode to contain %q\n--- GoCode ---\n%s", want, cf.GoCode)
		}
	}

	js := cf.ComponentJS["demo/pages.ApiDemo"]
	for _, want := range []string{
		`calls:[`,
		`vars:{data:"items",status:"status",error:"errMsg",loading:"loading"}`,
		`url:(__s,__p)=>(__pe.go.add("/api/items?q=",__s.q))`,
		`vars:{data:"res",status:"upStatus",error:"upErr",loading:"upLoad",progress:"progress"}`,
		`method:(__s,__p)=>("POST")`,
		`body:(__s,__p)=>({"q":__s.q})`,
		`headers:(__s,__p)=>({"X-Tok":__p.tok})`,
		`credentials:(__s,__p)=>("include")`,
		`lazy:true`,
		`lazy:false`,
		`lazy:(__s,__p)=>(__p.isLazy)`,
		`!["GET","HEAD"].includes(__pe.go.strval(__p.dynMethod).toUpperCase())`,
		`fn:async(__s,__p,id,_arg1)=>{return(await window.__lyn.callServer("demo/pages.LoadUser",[id]));}`,
		`__s.__call(0)`,
		`__s.__call(1,"/api/upload",__s.q)`,
		`__s.__call(4,"42",1)`,
	} {
		if !strings.Contains(js, want) {
			t.Errorf("expected JS to contain %q\n--- JS ---\n%s", want, js)
		}
	}

	// Verify runtime embed InlinePrelude triggers call.js bundling!
	prelude := lynrt.InlinePrelude(js)
	if !strings.Contains(prelude, "bindCalls") && !strings.Contains(prelude, "__call") {
		t.Errorf("expected runtime InlinePrelude to include call.js for JS %q", js)
	}
}

func TestCallErrors(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want string
	}{
		{
			name: "nested call",
			src:  "package p\nimport \"github.com/lyn-framework/lyn-go/lyn\"\nfunc C(ok bool) lyn.Node { if ok { a, b := lyn.Call(\"/x\"); _, _ = a, b }; return <div/> }",
			want: "top level",
		},
		{
			name: "too few lhs",
			src:  "package p\nimport \"github.com/lyn-framework/lyn-go/lyn\"\nfunc C() lyn.Node { a := lyn.Call(\"/x\"); return <div>{a}</div> }",
			want: "2 to 6",
		},
		{
			name: "too many lhs",
			src:  "package p\nimport \"github.com/lyn-framework/lyn-go/lyn\"\nfunc C() lyn.Node { a, b, c, d, e, f, g := lyn.Call(\"/x\"); _, _, _, _, _, _, _ = a, b, c, d, e, f, g; return <div/> }",
			want: "2 to 6",
		},
		{
			name: "no args",
			src:  "package p\nimport \"github.com/lyn-framework/lyn-go/lyn\"\nfunc C() lyn.Node { a, b := lyn.Call(); _, _ = a, b; return <div/> }",
			want: "first argument",
		},
		{
			name: "non-ident lhs",
			src:  "package p\nimport \"github.com/lyn-framework/lyn-go/lyn\"\nfunc C(arr []any) lyn.Node { arr[0], b := lyn.Call(\"/x\"); _ = b; return <div/> }",
			want: "identifiers",
		},
		{
			name: "all blank lhs",
			src:  "package p\nimport \"github.com/lyn-framework/lyn-go/lyn\"\nfunc C() lyn.Node { _, _ = lyn.Call(\"/x\"); return <div/> }",
			want: "at least one non-blank",
		},
		{
			name: "param collision",
			src:  "package p\nimport \"github.com/lyn-framework/lyn-go/lyn\"\nfunc C(data string) lyn.Node { data, status := lyn.Call(\"/x\"); _, _ = data, status; return <div/> }",
			want: "collides with component parameter",
		},
		{
			name: "duplicate lhs var",
			src:  "package p\nimport \"github.com/lyn-framework/lyn-go/lyn\"\nfunc C() lyn.Node { a, a := lyn.Call(\"/x\"); _ = a; return <div/> }",
			want: "duplicate call variable",
		},
		{
			name: "non-call option",
			src:  "package p\nimport \"github.com/lyn-framework/lyn-go/lyn\"\nfunc C() lyn.Node { a, b := lyn.Call(\"/x\", 123); _, _ = a, b; return <div/> }",
			want: "options must be",
		},
		{
			name: "unknown option",
			src:  "package p\nimport \"github.com/lyn-framework/lyn-go/lyn\"\nfunc C() lyn.Node { a, b := lyn.Call(\"/x\", UnknownOpt(1)); _, _ = a, b; return <div/> }",
			want: "unsupported option",
		},
		{
			name: "http opt on callback",
			src:  "package p\nimport \"github.com/lyn-framework/lyn-go/lyn\"\nfunc C() lyn.Node { a, b := lyn.Call(func() any { return nil }, lyn.CallMethod(\"POST\")); _, _ = a, b; return <div/> }",
			want: "not a callback",
		},
		{
			name: "reassign trigger top-level",
			src:  "package p\nimport \"github.com/lyn-framework/lyn-go/lyn\"\nfunc C() lyn.Node { _, _, _, _, run := lyn.Call(\"/x\"); run = func(...any) {}; return <div/> }",
			want: "cannot be reassigned",
		},
		{
			name: "reassign trigger in block",
			src:  "package p\nimport \"github.com/lyn-framework/lyn-go/lyn\"\nfunc C(ok bool) lyn.Node { _, _, _, _, run := lyn.Call(\"/x\"); if ok { run = func(...any) {} }; return <div/> }",
			want: "cannot be reassigned",
		},
		{
			name: "call trigger in render expr",
			src:  "package p\nimport \"github.com/lyn-framework/lyn-go/lyn\"\nfunc C() lyn.Node { a, _, _, _, run := lyn.Call(\"/x\"); return <div>{a} {run()}</div> }",
			want: "only be called inside an event handler",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := CompileSingleFile("err.lyng", "p", tc.src)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("expected error containing %q, got %v", tc.want, err)
			}
		})
	}

	// Direct EmitCallCallback edge cases (expression-bodied arrow + non-func + syntax error + local handler inside callback)
	unit, _ := ParseUnit("cb.lyng", "p", "package p\nimport \"github.com/lyn-framework/lyn-go/lyn\"\nfunc C() lyn.Node { x := lyn.State(0); bump := func() { x++ }; return <div/> }")
	ctx := &ClientCompileContext{
		Unit:           unit,
		Comp:           unit.Components[0],
		CapturedLocals: make(map[string]bool),
		ServerCalls:    make(map[string]*FuncInfo),
		HelperFuncs:    make(map[string]*FuncInfo),
		BrowserComps:   make(map[string]*ComponentInfo),
	}
	if js, err := ctx.EmitCallCallback("(v) => v + 1", 0); err != nil || !strings.Contains(js, "return __pe.go.add(v,1);") {
		t.Errorf("expected expression-bodied arrow callback, got %q err=%v", js, err)
	}
	if js, err := ctx.EmitCallCallback("func() { bump() }", 0); err != nil || !strings.Contains(js, "const bump") {
		t.Errorf("expected local handler inside call callback, got %q err=%v", js, err)
	}
	if _, err := ctx.EmitCallCallback("123", 0); err == nil {
		t.Error("expected error for non-func callback")
	}
	if _, err := ctx.EmitCallCallback("(((", 0); err == nil {
		t.Error("expected syntax error for invalid callback")
	}
}

func TestReactivePageEffectsAndShallowNavigate(t *testing.T) {
	// 1. Reactive PageTitle (branched), PageHead (guarded), PageRedirect, PagePath, and shallow Navigate
	src := `package pages

import "github.com/lyn-framework/lyn-go/lyn"

func Demo(site string) lyn.Node {
	tab := lyn.State("home")
	loggedIn := lyn.State(true)
	seen := lyn.State("")
	isDocs := lyn.PagePath() == "/docs"

	{
		if tab == "home" {
			lyn.PageTitle(site + " - Home")
			lyn.PageHead("<meta name=\"robots\" content=\"index\">")
		} else if tab == "docs" {
			lyn.PageTitle(site + " - Docs")
			lyn.PageHead("<meta name=\"robots\" content=\"follow\">")
		} else {
			lyn.PageHead("<meta name=\"robots\" content=\"noindex\">")
		}
	}
	lyn.PageHead("<meta name=\"theme\" content=\"" + tab + "\">")
	if !loggedIn {
		lyn.PageRedirect("/login", 302)
	}

	return (
		<div>
			<span>{lyn.PagePath()}</span>
			<span>{isDocs ? "docs" : "other"}</span>
			<span>{seen}</span>
			<button onClick={() => {
				tab = "docs"
				lyn.Navigate("/docs", lyn.WithShallow(), lyn.WithReplace(), lyn.WithReload(), lyn.WithTitle("Docs " + tab))
			}}>Go</button>
			<button onClick={() => {
				lyn.PageHead("<meta name=\"dyn\" content=\"1\">")
				lyn.PageTitle("Manual " + tab)
				lyn.PageRedirect("/bye")
				seen = lyn.PagePath()
				navigate("/bare", WithShallow())
			}}>Ops</button>
		</div>
	)
}
`
	cf, err := CompileSingleFile("page.lyng", "demo/pages", src)
	if err != nil {
		t.Fatalf("CompileSingleFile failed: %v", err)
	}
	js := cf.ComponentJS["demo/pages.Demo"]
	for _, want := range []string{
		`page:[`,
		`{kind:"title",fn:(__s,__p)=>`,
		`{kind:"head",fn:(__s,__p)=>`,
		`{kind:"redirect",fn:(__s,__p)=>`,
		`nav:true`,
		`window.location.pathname`,
		`window.__lyn.head("\u003cmeta name=\"dyn\" content=\"1\"\u003e")`,
		`(document.title=__pe.go.strval(__pe.go.add("Manual ",__s.tab)))`,
		`window.__lyn.navigate("/bye",{replace:true})`,
		`window.__lyn.navigate("/docs",{shallow:true,replace:true,reload:true,title:__pe.go.add("Docs ",__s.tab)})`,
		`window.__lyn.navigate("/bare",{shallow:true})`,
	} {
		if !strings.Contains(js, want) {
			t.Errorf("expected JS to contain %q\n--- JS ---\n%s", want, js)
		}
	}
	// Ensure `site` was captured for reactive PageTitle!
	if !strings.Contains(cf.GoCode, `"site": site`) {
		t.Errorf("expected server local `site` to be captured for reactive PageTitle:\n%s", cf.GoCode)
	}

	// 2. Pure static page with PageTitle/PageHead/PagePath ships ZERO JS
	staticSrc := `package pages
import "github.com/lyn-framework/lyn-go/lyn"
func StaticPage() lyn.Node {
	lyn.PageTitle("Static")
	lyn.PageHead("<meta name=\"x\" content=\"1\">")
	if false {
		lyn.PageRedirect("/never")
	}
	return <p>{lyn.PagePath()}</p>
}
`
	scf, err := CompileSingleFile("static.lyng", "demo/pages", staticSrc)
	if err != nil {
		t.Fatalf("static compile failed: %v", err)
	}
	if scf.ComponentJS["demo/pages.StaticPage"] != "" {
		t.Errorf("expected static page to emit zero JS, got: %s", scf.ComponentJS["demo/pages.StaticPage"])
	}

	// 3. Page API misuse diagnostics in browser expressions
	errCases := []struct {
		src  string
		want string
	}{
		{"package p\nimport \"github.com/lyn-framework/lyn-go/lyn\"\nfunc C() lyn.Node { x := lyn.State(0); return <p>{x} {lyn.PagePath(1)}</p> }", "takes no arguments"},
		{"package p\nimport \"github.com/lyn-framework/lyn-go/lyn\"\nfunc C() lyn.Node { x := lyn.State(0); return <p>{x} {lyn.PageHead(x)}</p> }", "component body or an event handler"},
		{"package p\nimport \"github.com/lyn-framework/lyn-go/lyn\"\nfunc C() lyn.Node { return <button onClick={() => lyn.PageHead()}>x</button> }", "takes 1 argument"},
		{"package p\nimport \"github.com/lyn-framework/lyn-go/lyn\"\nfunc C() lyn.Node { x := lyn.State(0); return <p>{x} {lyn.PageTitle(x)}</p> }", "component body or an event handler"},
		{"package p\nimport \"github.com/lyn-framework/lyn-go/lyn\"\nfunc C() lyn.Node { return <button onClick={() => lyn.PageTitle()}>x</button> }", "takes 1 argument"},
		{"package p\nimport \"github.com/lyn-framework/lyn-go/lyn\"\nfunc C() lyn.Node { x := lyn.State(0); return <p>{x} {lyn.PageRedirect(x)}</p> }", "component body or an event handler"},
		{"package p\nimport \"github.com/lyn-framework/lyn-go/lyn\"\nfunc C() lyn.Node { return <button onClick={() => lyn.PageRedirect()}>x</button> }", "takes a URL"},
	}
	for _, tc := range errCases {
		if _, err := CompileSingleFile("pe.lyng", "p", tc.src); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("expected error containing %q for %s, got %v", tc.want, tc.src, err)
		}
	}

	// Direct EmitPageEffectTree nil & empty check
	ctx := &ClientCompileContext{}
	if out, err := ctx.EmitPageEffectTree(nil); err != nil || out != "null" {
		t.Errorf("expected null for nil tree, got %q %v", out, err)
	}
	if out, err := ctx.EmitPageEffectTree(&PageEffectTree{Expr: "nil"}); err != nil || out != "null" {
		t.Errorf("expected null for nil expr, got %q %v", out, err)
	}
	if out, err := ctx.emitNavigateCall(nil); err != nil || out != "undefined" {
		t.Errorf("expected undefined for 0-arg navigate, got %q %v", out, err)
	}
}

func TestTransitiveLocalHandlersAndCycles(t *testing.T) {
	src := `package pages

import "github.com/lyn-framework/lyn-go/lyn"

func SaveCount(n int) int { return n }

func Counter() lyn.Node {
	count := lyn.State(0)
	step := func(n int) { count += n }
	inc := func() { step(1) }
	incTwice := func() { inc(); inc() }

	syncServer := func() { SaveCount(count) }
	incAndSync := func() { inc(); syncServer() }

	// Mutual recursion (cycle-safe!)
	var a func()
	b := func() { a() }
	a = func() {
		if count < 3 {
			count++
			b()
		}
	}

	// Mutual recursion with async server RPC
	var ma func()
	mb := func() { SaveCount(count); ma() }
	ma = func() {
		if count < 1 {
			mb()
		}
	}

	return (
		<div>
			<span>{count}</span>
			<button onClick={incTwice}>+2</button>
			<button onClick={() => { inc(); step(5) }}>+6</button>
			<button onClick={incAndSync}>Sync</button>
			<button onClick={a}>Cycle</button>
			<button onClick={ma}>AsyncCycle</button>
			{count >= 0 ? <button onClick={incTwice}>Block+2</button> : nil}
		</div>
	)
}
`
	cf, err := CompileSingleFile("handlers.lyng", "demo/pages", src)
	if err != nil {
		t.Fatalf("CompileSingleFile failed: %v", err)
	}
	js := cf.ComponentJS["demo/pages.Counter"]
	for _, want := range []string{
		`const step=(n)=>{__s.count=__pe.go.add(__s.count,n);}`,
		`const inc=()=>{step(1);}`,
		`inc();inc();`,
		`const syncServer=async()=>{`,
		`(await syncServer())`,
		`const a=()=>{if(__pe.go.bool((__s.count<3))){__s.count++;b();}}`,
		`const b=()=>{a();}`,
		`const ma=async()=>{if(__pe.go.bool((__s.count<1))){(await mb());}}`,
		`const mb=async()=>{`,
	} {
		if !strings.Contains(js, want) {
			t.Errorf("expected JS to contain %q\n--- JS ---\n%s", want, js)
		}
	}
	if _, ok := cf.ServerCalls["demo/pages.SaveCount"]; !ok {
		t.Errorf("expected SaveCount to be registered as RPC call from transitive local handler")
	}
}

func TestFeedback1F102CrossFileReactiveChildModal(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "go.mod", "module bank\n\ngo 1.24\n")
	writeFile(t, dir, "ui/components/modal.lyng", `package components

import "github.com/lyn-framework/lyn-go/lyn"

func Modal(triggerLabel string, title string, bodyText string) lyn.Node {
	open := lyn.State(false)
	return (
		<div class="modal-root">
			<button onClick={() => open = true}>{triggerLabel}</button>
			{open ? (
				<div class="modal-dialog">
					<h3>{title}</h3>
					<p>{bodyText}</p>
				</div>
			) : nil}
		</div>
	)
}
`)
	// Make caller file intentionally longer and different at byte offsets 0..300 so wrong-buffer slicing would corrupt!
	writeFile(t, dir, "ui/pages/portal.lyng", `package pages

import (
	"bank/ui/components"
	"github.com/lyn-framework/lyn-go/lyn"
)

func PreviewTransferRiskRPC(amount int) int {
	return amount * 2
}

func Portal() lyn.Node {
	limit := lyn.State(5000)
	return (
		<section>
			<button onClick={() => limit = PreviewTransferRiskRPC(limit)}>Recalc</button>
			<components.Modal
				triggerLabel="Policy"
				title="Wire Policy"
				bodyText={"Limit $" + lyn.Str(limit)}
			/>
		</section>
	)
}
`)
	res, err := CompileProject(dir, true)
	if err != nil {
		t.Fatalf("CompileProject failed: %v", err)
	}
	var portalJS string
	for _, cf := range res.Compiled {
		if strings.HasSuffix(cf.SourceFile, "portal.lyng") {
			portalJS = cf.ComponentJS["bank/ui/pages.Portal"]
		}
	}
	if !strings.Contains(portalJS, `window.__pe.fn.bank_ui_components_Modal={name:"bank/ui/components.Modal"`) {
		t.Fatalf("expected Modal browser def in portal JS:\n%s", portalJS)
	}
	if !strings.Contains(portalJS, `modal-root`) || !strings.Contains(portalJS, `modal-dialog`) {
		t.Errorf("F1-02 regression: Modal browser def corrupted or missing actual modal.lyng markup:\n%s", portalJS)
	}
	if strings.Contains(portalJS, `render:(__s,__p)=>(PreviewTran`) {
		t.Errorf("F1-02 regression: sliced caller buffer instead of callee Unit:\n%s", portalJS)
	}
}

func TestFeedback1F103PlainGoStructJSONTags(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "go.mod", "module bank\n\ngo 1.24\n")
	writeFile(t, dir, "core/types.go", `package core

type BankUser struct {
	ID   string `+"`json:\"user_id\"`"+`
	Role string `+"`json:\"role\"`"+`
}
`)
	// Ensure _test.go and broken .go files are skipped gracefully
	writeFile(t, dir, "core/types_test.go", `package core
type BankUser struct { Role string `+"`json:\"wrong_from_test\"`"+` }
`)
	writeFile(t, dir, "core/broken_ignore.go", `package core; func ( broken syntax`)
	writeFile(t, dir, "ui/pages/index.lyng", `package pages

import (
	"bank/core"
	"github.com/lyn-framework/lyn-go/lyn"
)

func Index(initial core.BankUser) lyn.Node {
	u := lyn.State(initial)
	return (
		<div>
			<span>{u.Role == "manager" ? "Admin" : u.Role}</span>
			<span>{u.ID}</span>
		</div>
	)
}
`)
	// Also test plain .go override support via CompileProjectWithOverrides
	extraGo := filepath.Join(dir, "core", "override_extra.go")
	res, err := CompileProjectWithOverrides(dir, false, map[string]string{
		extraGo: "package core\ntype Extra struct { Code string `json:\"extra_code\"` }\n",
	})
	if err != nil {
		t.Fatalf("CompileProjectWithOverrides failed: %v", err)
	}
	var js string
	for _, cf := range res.Compiled {
		if strings.HasSuffix(cf.SourceFile, "index.lyng") {
			js = cf.ComponentJS["bank/ui/pages.Index"]
		}
	}
	if !strings.Contains(js, `__s.u.role`) || !strings.Contains(js, `__s.u.user_id`) {
		t.Errorf("F1-03 regression: expected plain .go json tags .role and .user_id in JS:\n%s", js)
	}
	if strings.Contains(js, `__s.u.Role`) {
		t.Errorf("F1-03 regression: emitted raw Go field .Role instead of JSON tag .role:\n%s", js)
	}
}

func TestFeedback1F104StaticMapLoopVarCapture(t *testing.T) {
	// 1. Static lyn.Map capturing loop variable in element onClick -> CompileError!
	bad1 := `package pages
import "github.com/lyn-framework/lyn-go/lyn"
type User struct { Email string }
func SignIn(email string) {}
func Login(users []User) lyn.Node {
	return (
		<div>
			{lyn.Map(users, func(u User) lyn.Node {
				return <button onClick={() => SignIn(u.Email)}>{u.Email}</button>
			})}
		</div>
	)
}
`
	// Since the feedback #3 audit a static lyn.Map whose items capture loop variables in handlers is
	// rendered as a reactive block (the slice ships as a prop) instead of being rejected.
	expectBlock := func(name, src, wantJS string) {
		t.Helper()
		cf, err := CompileSingleFile(name, "demo/pages", src)
		if err != nil {
			t.Fatalf("%s: expected static lyn.Map capturing loop vars to compile as a block, got: %v", name, err)
		}
		if !strings.Contains(cf.GoCode, "__lyn.ReactiveBlock(0, ") {
			t.Errorf("%s: expected a reactive block:\n%s", name, cf.GoCode)
		}
		js := strings.Join(mapValues(cf.ComponentJS), "\n")
		if !strings.Contains(js, "blocks:") || !strings.Contains(js, wantJS) {
			t.Errorf("%s: expected block JS containing %q:\n%s", name, wantJS, js)
		}
	}
	expectBlock("login.lyng", bad1, "__p.users")

	// 2. Static lyn.MapIndexed capturing index variable -> CompileError!
	bad2 := `package pages
import "github.com/lyn-framework/lyn-go/lyn"
func Pick(i int) {}
func List(items []string) lyn.Node {
	return (
		<ul>
			{lyn.MapIndexed(items, func(idx int, item string) lyn.Node {
				return <li onClick={() => Pick(idx)}>{item}</li>
			})}
		</ul>
	)
}
`
	expectBlock("list.lyng", bad2, "__p.items")

	// 3. Static lyn.Map at top-level component return -> CompileError!
	bad3 := `package pages
import "github.com/lyn-framework/lyn-go/lyn"
func Pick(s string) {}
func TopMap(items []string) lyn.Node {
	return lyn.Map(items, func(item string) lyn.Node {
		return <button onClick={() => Pick(item)}>{item}</button>
	})
}
`
	if _, err := CompileSingleFile("topmap.lyng", "demo/pages", bad3); err == nil || !strings.Contains(err.Error(), `loop variable "item"`) {
		t.Errorf("F1-04: expected CompileError for top-level static lyn.Map, got: %v", err)
	}

	// 4. Static lyn.Map passing handler prop to child component -> CompileError!
	bad4 := `package pages
import "github.com/lyn-framework/lyn-go/lyn"
func Pick(s string) {}
func Btn(onClick lyn.Handler) lyn.Node { return <button onClick={onClick}>Go</button> }
func Parent(items []string) lyn.Node {
	return (
		<div>
			{lyn.Map(items, func(item string) lyn.Node {
				return <Btn onClick={() => Pick(item)} />
			})}
		</div>
	)
}
`
	expectBlock("prop.lyng", bad4, "__p.items")

	// 5. Reactive lyn.State list with lyn.Map -> succeeds cleanly!
	goodReactive := `package pages
import "github.com/lyn-framework/lyn-go/lyn"
type User struct { Email string }
func SignIn(email string) {}
func Login(users []User) lyn.Node {
	allUsers := lyn.State(users)
	return (
		<div>
			{lyn.Map(allUsers, func(u User) lyn.Node {
				return <button onClick={() => SignIn(u.Email)}>{u.Email}</button>
			})}
		</div>
	)
}
`
	if _, err := CompileSingleFile("good.lyng", "demo/pages", goodReactive); err != nil {
		t.Errorf("expected reactive lyn.Map to compile cleanly, got: %v", err)
	}

	// 6. Static lyn.Map where handler shadows loop var or does not capture it -> succeeds!
	goodNoCapture := `package pages
import "github.com/lyn-framework/lyn-go/lyn"
func Ping() {}
func List(items []string) lyn.Node {
	return (
		<div>
			{lyn.Map(items, func(item string) lyn.Node {
				return (
					<div>
						<button onClick={() => Ping()}>{item}</button>
						<button onClick={(item) => console.log(item)}>ShadowParam</button>
						<button onClick={() => { item := "x"; console.log(item) }}>ShadowAssign</button>
						<button onClick={() => { for _, item := range []string{"a"} { console.log(item) } }}>ShadowRange</button>
					</div>
				)
			})}
		</div>
	)
}
`
	if _, err := CompileSingleFile("good2.lyng", "demo/pages", goodNoCapture); err != nil {
		t.Errorf("expected non-capturing/shadowed static lyn.Map handler to compile cleanly, got: %v", err)
	}
}

func TestFeedback1F105F106EndpointImportsUploadAndFlatStruct(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "go.mod", "module bank\n\ngo 1.24\n")
	writeFile(t, dir, "core/types.go", `package core

type TransferInput struct {
	FromAccount string  `+"`json:\"fromAccount\"`"+`
	Amount      float64 `+"`json:\"amount\"`"+`
}
`)
	writeFile(t, dir, "ui/api/endpoints.lyng", `package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"time"

	"bank/core"
	"github.com/lyn-framework/lyn-go/lyn"
)

type LocalReq struct {
	Note string `+"`json:\"note\"`"+`
}

//lyn:route POST /api/v1/transfers
func CreateTransfer(ctx context.Context, body core.TransferInput) (any, error) {
	return body, nil
}

//lyn:route POST /api/v1/upload
func UploadKYC(ctx context.Context, file *lyn.UploadedFile) (any, error) {
	return file.Name, nil
}

//lyn:route PUT /api/v1/notes/{id}
func UpdateNote(ctx context.Context, id string, req LocalReq) (any, error) {
	return req, nil
}

//lyn:route PATCH /api/v1/batch
func BatchOp(ctx context.Context, items []core.TransferInput, at time.Time, raw json.RawMessage, h http.Header, q url.Values) error {
	return nil
}

//lyn:route POST /api/v1/echo
func EchoScalar(ctx context.Context, text string) string {
	return text
}
`)
	res, err := CompileProject(dir, true)
	if err != nil {
		t.Fatalf("CompileProject failed: %v", err)
	}
	if len(res.Endpoints) != 5 {
		t.Fatalf("expected 5 endpoints, got %d", len(res.Endpoints))
	}
	appGenBytes, err := os.ReadFile(filepath.Join(dir, ".lyn-cache", "gen", "lyn_app_gen.go"))
	if err != nil {
		t.Fatalf("failed to read lyn_app_gen.go: %v", err)
	}
	appGen := string(appGenBytes)

	// Verify lyn_app_gen.go parses as valid Go!
	fset := token.NewFileSet()
	if _, err := parser.ParseFile(fset, "lyn_app_gen.go", appGen, parser.AllErrors); err != nil {
		t.Fatalf("lyn_app_gen.go has Go syntax error: %v\n%s", err, appGen)
	}

	// Verify all expected generated code fragments
	for _, want := range []string{
		`"bank/core"`,
		`"time"`,
		`lynpkg1.TransferInput`,
		`json.Unmarshal(body, &a1)`,
		`if raw, ok := bodyMap["body"]; ok && len(bodyMap) == 1`,
		`lyn.UploadedFileFromContext(ctx, "file")`,
		`Missing uploaded file \"file\"`,
		`var a2 lynpkg0.LocalReq`,
		`[]lynpkg1.TransferInput`,
		`lynpkg2.Time`,
		`json.RawMessage`,
		`http.Header`,
		`url.Values`,
		// Single scalar POST still uses bodyMap["text"] (not flat struct)
		`if raw, ok := bodyMap["text"]; ok`,
	} {
		if !strings.Contains(appGen, want) {
			t.Errorf("expected lyn_app_gen.go to contain %q\n--- lyn_app_gen.go ---\n%s", want, appGen)
		}
	}
}

func TestWave2AEdgeCasesAndErrorPaths(t *testing.T) {
	// 1. cNodeChildren & nodeCallsAsync across all AST node shapes + cross-package async RPC
	dir := t.TempDir()
	writeFile(t, dir, "go.mod", "module demo\n\ngo 1.24\n")
	writeFile(t, dir, "ui/lib/api.lyng", `package lib
func RemoteSave(n int) int { return n }
`)
	writeFile(t, dir, "ui/pages/complex.lyng", `package pages

import (
	"demo/ui/lib"
	"github.com/lyn-framework/lyn-go/lyn"
)

func Complex(items []int) lyn.Node {
	n := lyn.State(0)
	hComplex := func() {
		a := items[0]
		b := items[0:1]
		c := []int{a, len(b)}
		m := map[string]int{"k": a}
		v := lyn.If(a > 0, m["k"], 0)
		for i := 0; i < 1; i++ {
			v += c[0]
		}
		for _, x := range items {
			v += x
		}
		n = lib.RemoteSave(v)
	}
	return <button onClick={() => hComplex()}>{n}</button>
}
`)
	res, err := CompileProject(dir, false)
	if err != nil {
		t.Fatalf("CompileProject complex local handler failed: %v", err)
	}
	var compJS string
	for _, cf := range res.Compiled {
		if strings.HasSuffix(cf.SourceFile, "complex.lyng") {
			compJS = cf.ComponentJS["demo/ui/pages.Complex"]
		}
	}
	if !strings.Contains(compJS, "const hComplex=async()=>{") || !strings.Contains(compJS, "(await hComplex())") {
		t.Errorf("expected async local handler hComplex with cross-pkg RPC, got:\n%s", compJS)
	}

	// 2. resolveLocalHandler + localHandlerCallsAsync + EmitPageEffectTree + EmitCallCallback + emitNavigateCall edge cases
	unit, _ := ParseUnit("edge.lyng", "p", `package p
import "github.com/lyn-framework/lyn-go/lyn"
func C() lyn.Node {
	x := lyn.State(0)
	return <div/>
}
`)
	comp := unit.Components[0]
	comp.LocalHandlers["arrowExpr"] = "() => (x > 0 ? x++ : 0)"
	comp.LocalHandlers["awaitFn"] = "async () => await fetch(\"/x\")"
	comp.LocalHandlers["badSyntax"] = "func() { ((("
	comp.LocalHandlers["notAFunc"] = "123"
	comp.LocalHandlers["badBody"] = "() => @@@"
	comp.LocalHandlers["badStmt"] = "func() { x = @@@ }"

	mkCtx := func() *ClientCompileContext {
		return &ClientCompileContext{
			Unit:           unit,
			Comp:           comp,
			Mode:           ModeHandler,
			CapturedLocals: make(map[string]bool),
			ServerCalls:    make(map[string]*FuncInfo),
			HelperFuncs:    make(map[string]*FuncInfo),
			BrowserComps:   make(map[string]*ComponentInfo),
			handlerDeps:    &localHandlerState{compiled: make(map[string]*compiledLocalHandler)},
		}
	}

	c := mkCtx()
	if e, err := c.resolveLocalHandler("arrowExpr", comp.LocalHandlers["arrowExpr"], 0); err != nil || e.BodyJS == "" {
		t.Errorf("arrowExpr resolve failed: %+v %v", e, err)
	}
	if e, err := c.resolveLocalHandler("awaitFn", comp.LocalHandlers["awaitFn"], 0); err != nil || !e.Async {
		t.Errorf("awaitFn should be async: %+v %v", e, err)
	}
	if _, err := mkCtx().resolveLocalHandler("badSyntax", comp.LocalHandlers["badSyntax"], 0); err == nil {
		t.Error("expected syntax error for badSyntax")
	}
	if _, err := mkCtx().resolveLocalHandler("notAFunc", comp.LocalHandlers["notAFunc"], 0); err == nil {
		t.Error("expected non-func error for notAFunc")
	}
	if _, err := mkCtx().resolveLocalHandler("badBody", "() => x + bad", 0); err != nil {
		t.Errorf("unexpected error for valid expr: %v", err)
	}
	if mkCtx().localHandlerCallsAsync("nonexistent", map[string]bool{}) {
		t.Error("nonexistent local handler should not be async")
	}
	if mkCtx().localHandlerCallsAsync("badSyntax", map[string]bool{}) {
		t.Error("unparseable local handler should return false")
	}
	if formatLocalHandlerDecls(&localHandlerState{compiled: map[string]*compiledLocalHandler{}, order: []string{"missing"}}) != "" {
		t.Error("expected empty decl for missing entry")
	}

	// EmitPageEffectTree error propagation in Cond / Then / Else
	if _, err := mkCtx().EmitPageEffectTree(&PageEffectTree{Cond: "(((", Then: &PageEffectTree{Expr: "1"}, Else: &PageEffectTree{Expr: "2"}}); err == nil {
		t.Error("expected error for invalid Cond")
	}
	if _, err := mkCtx().EmitPageEffectTree(&PageEffectTree{Cond: "true", Then: &PageEffectTree{Expr: "((("}, Else: &PageEffectTree{Expr: "2"}}); err == nil {
		t.Error("expected error for invalid Then")
	}
	if _, err := mkCtx().EmitPageEffectTree(&PageEffectTree{Cond: "true", Then: &PageEffectTree{Expr: "1"}, Else: &PageEffectTree{Expr: "((("}}); err == nil {
		t.Error("expected error for invalid Else")
	}

	// EmitCallCallback error in body & expr
	comp.Dependents["depVar"] = true
	if _, err := mkCtx().EmitCallCallback("() => depVar", 0); err == nil {
		t.Error("expected error for dependent var in callback expr")
	}
	if _, err := mkCtx().EmitCallCallback("func() { return depVar }", 0); err == nil {
		t.Error("expected error for dependent var in callback body")
	}

	// emitNavigateCall error in url and WithTitle
	if _, err := mkCtx().emitNavigateCall([]cNode{&cIdent{Name: "depVar"}}); err == nil {
		t.Error("expected error for dependent var in navigate URL")
	}
	if _, err := mkCtx().emitNavigateCall([]cNode{
		&cLit{Kind: "str", Raw: `"/a"`},
		&cIdent{Name: "ignored"},
		&cCall{Callee: &cIdent{Name: "WithTitle"}, Args: []cNode{&cIdent{Name: "depVar"}}},
	}); err == nil {
		t.Error("expected error for dependent var in WithTitle")
	}

	// 3. buildCallBinding error paths
	em := &goFileEmitter{unit: unit, res: &CompiledFile{ServerCalls: make(map[string]*FuncInfo)}}
	st := &compEmitState{comp: comp, client: mkCtx()}
	badCalls := []*CallDecl{
		{Vars: map[string]string{"data": "a"}, IsCallback: true, TargetSrc: "((("},
		{Vars: map[string]string{"data": "a"}, TargetSrc: "((("},
		{Vars: map[string]string{"data": "a"}, TargetSrc: `"/u"`, MethodSrc: "((("},
		{Vars: map[string]string{"data": "a"}, TargetSrc: `"/u"`, BodySrc: "((("},
		{Vars: map[string]string{"data": "a"}, TargetSrc: `"/u"`, HeadersSrc: "((("},
		{Vars: map[string]string{"data": "a"}, TargetSrc: `"/u"`, CredentialsSrc: "((("},
		{Vars: map[string]string{"data": "a"}, TargetSrc: `"/u"`, LazySrc: "((("},
	}
	for i, cd := range badCalls {
		if _, err := em.buildCallBinding(cd, st); err == nil {
			t.Errorf("badCalls[%d]: expected error", i)
		}
	}

	// 4. qualifyTypeWithPkg, exprStringFallback, isStructBodyParam, ResolvePlainGoFunc, emitBrowserComponentDef nil/fallback
	if got := qualifyTypeWithPkg("bad type (((", "pkg"); got != "bad type (((" {
		t.Errorf("expected fallback on invalid type, got %q", got)
	}
	if got := qualifyTypeWithPkg("interface{}", "pkg"); got != "interface{}" {
		t.Errorf("expected interface{}, got %q", got)
	}
	if got := qualifyTypeWithPkg("[N]Item", "pkg"); got != "[pkg.N]pkg.Item" {
		t.Errorf("expected [pkg.N]pkg.Item for constant array len, got %q", got)
	}
	for in, want := range map[string]string{
		"Page[Item]":             "pkg.Page[pkg.Item]",
		"Pair[string, *Item]":    "pkg.Pair[string, *pkg.Item]",
		"map[string]interface{}": "map[string]interface{}",
		"[]other.Thing":          "[]other.Thing",
		"(Item)":                 "(pkg.Item)",
	} {
		if got := qualifyTypeWithPkg(in, "pkg"); got != want {
			t.Errorf("qualifyTypeWithPkg(%q) = %q, want %q", in, got, want)
		}
	}
	if isStructBodyParam("[]string") || isStructBodyParam("map[string]any") || isStructBodyParam("int") || isStructBodyParam("interface{}") || !isStructBodyParam("*core.Req") {
		t.Error("isStructBodyParam classification mismatch")
	}

	pst := newProjectSymbolTable()
	if pst.ResolvePlainGoFunc(nil, "", "Foo") != nil {
		t.Error("expected nil for nil unit")
	}
	if pst.ResolvePlainGoFunc(unit, "missingAlias", "Foo") != nil {
		t.Error("expected nil for unknown alias")
	}
	if pst.ResolvePlainGoFunc(unit, "", "Missing") != nil {
		t.Error("expected nil for missing func")
	}

	if _, err := em.emitBrowserComponentDef(nil, nil); err == nil {
		t.Error("expected error for nil comp")
	}
	compNoUnit := *comp
	compNoUnit.Unit = nil
	if got, _ := em.emitBrowserComponentDef(&compNoUnit, nil); !strings.Contains(got, `"p.C"`) {
		t.Errorf("expected fallback to e.unit when comp.Unit == nil, got %q", got)
	}
	if _, err := (&goFileEmitter{}).emitBrowserComponentDef(&compNoUnit, nil); err == nil {
		t.Error("expected error without any unit")
	}

	// 5. F1-04 edge cases: invalid expr in extractStaticMapLoopParams / findCapturedLoopVar, AST nil body, loop inside handler
	if extractStaticMapLoopParams("(((") != nil {
		t.Error("expected nil on parse error")
	}
	if extractStaticMapLoopParamsFromAST(nil, nil) != nil {
		t.Error("expected nil for nil AST body")
	}
	if findCapturedLoopVar("(((", map[string]bool{"u": true}) != "" {
		t.Error("expected empty on parse error")
	}
	if got := findCapturedLoopVar("() => { for _, x := range u { console.log(x) } }", map[string]bool{"u": true}); got != "u" {
		t.Errorf("expected u captured in for-range iter, got %q", got)
	}
	if got := findCapturedLoopVar("() => { for _, x := range items { Pick(u) } }", map[string]bool{"u": true}); got != "u" {
		t.Errorf("expected u captured in for-range body, got %q", got)
	}
	if got := findCapturedLoopVar("() => { x := u; console.log(x) }", map[string]bool{"u": true}); got != "u" {
		t.Errorf("expected u captured in := RHS, got %q", got)
	}
	if got := mergeLoopVars(map[string]bool{"a": true}, []string{"b", "_"}); !got["a"] || !got["b"] || got["_"] {
		t.Errorf("unexpected mergeLoopVars result: %+v", got)
	}

	// 6. generateAppWiring type rewriter edge cases (fixed array, map, pointer, unknown pkg, interface{}, context)
	epDir := t.TempDir()
	writeFile(t, epDir, "go.mod", "module epdemo\n\ngo 1.24\n")
	writeFile(t, epDir, "core/m.go", "package core\ntype M struct { X int }\n")
	writeFile(t, epDir, "ui/api/ep.lyng", `package api
import (
	"context"
	"epdemo/core"
)
//lyn:route POST /api/edge
func Edge(ctx context.Context, fixed [2]core.M, mp map[string]*core.M, anyVal interface{}) error {
	return nil
}
`)
	if _, err := CompileProject(epDir, true); err != nil {
		t.Fatalf("CompileProject epDir failed: %v", err)
	}
}

func mapValues(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, len(keys))
	for i, k := range keys {
		out[i] = m[k]
	}
	return out
}
