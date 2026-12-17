package compiler

import (
	"strings"
	"testing"
)

// Compiler findings of the 2026-12-17 documentation challenge (feedback/doc-challenge-2026-12-17.md). Their
// browser behaviour is tested in src/runtime/doc_challenge_runtime_test.go and by the parity fixtures.

func dcCompile(t *testing.T, body string) (*CompiledFile, error) {
	t.Helper()
	src := "package demo\n\nimport (\n\t\"cmp\"\n\t\"context\"\n\t\"fmt\"\n\t\"os\"\n\t\"slices\"\n\t\"strings\"\n\t\"sync\"\n\n\t\"github.com/lynjsx/lyn-go/lyn\"\n)\n\n" + body
	return CompileSingleFile("demo.lyng", "demo", src)
}

func dcMustCompile(t *testing.T, body string) *CompiledFile {
	t.Helper()
	cf, err := dcCompile(t, body)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	return cf
}

func dcMustFail(t *testing.T, body string, want ...string) {
	t.Helper()
	_, err := dcCompile(t, body)
	if err == nil {
		t.Fatalf("expected a compile error containing %q", want)
	}
	for _, w := range want {
		if !strings.Contains(err.Error(), w) {
			t.Fatalf("error %q does not contain %q", err, w)
		}
	}
}

// DC-09 (security): an unexported function a handler calls is not a server function. It runs in the browser
// when it can, and is a compile error when it can't; it is never registered for /_lyn/rpc. Exported functions
// and functions with a guard stay server functions.
func TestDC09UnexportedHelpersAreNeverServerFunctions(t *testing.T) {
	cf := dcMustCompile(t, `
func slugify(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

func Save(s string) string { return s }

//lyn:auth
func audit(s string) string { return s }

func Form() lyn.Node {
	name := lyn.State("")
	return <div>
		<button class="slug" onClick={() => name = slugify(name)}>slug</button>
		<button class="save" onClick={() => name = Save(name)}>save</button>
		<button class="audit" onClick={() => name = audit(name)}>audit</button>
	</div>
}
`)
	if cf.ServerCalls["demo.slugify"] != nil || strings.Contains(cf.GoCode, `"demo.slugify"`) {
		t.Fatalf("unexported slugify became a server function:\n%s", cf.GoCode)
	}
	if cf.ServerCalls["demo.Save"] == nil || !strings.Contains(cf.GoCode, `lyn.RegisterServerFunc("demo.Save"`) {
		t.Fatalf("exported Save is not a server function:\n%s", cf.GoCode)
	}
	if cf.ServerCalls["demo.audit"] == nil {
		t.Fatal("audit, guarded by //lyn:auth, is not a server function")
	}
	js := cf.ComponentJS["demo.Form"]
	if strings.Contains(js, `callServer("demo.slugify"`) || !strings.Contains(js, "__pe.fn.demo_slugify(") {
		t.Fatalf("the handler doesn't run slugify in the browser:\n%s", js)
	}
	if !strings.Contains(js, `callServer("demo.Save"`) {
		t.Fatalf("the handler doesn't call Save on the server:\n%s", js)
	}

	// An unexported function the browser can't run is an error, not an open endpoint
	dcMustFail(t, `
func secret() string { return os.Getenv("SECRET") }

func Leak() lyn.Node {
	v := lyn.State("")
	return <button onClick={() => v = secret()}>{v}</button>
}
`, "demo.lyng:", "secret() is unexported, so it is not a server function")

	// The stock example in docs/components.md: markup reading server data needs an exported function
	stock := `
var (
	stockMu sync.Mutex
	stock   = map[int]int{7: 3}
)

// StockOf reads shared server data, so the browser can't run it: it is exported, which makes it a
// server function the browser calls.
func StockOf(productID int) int {
	stockMu.Lock()
	defer stockMu.Unlock()
	return stock[productID]
}

func Stock() lyn.Node {
	productID := 7
	qty := lyn.State(1)

	return (
		<div>
			<input type="number" value={qty} onInput={(e) => qty = lyn.Int(e.target.value)} />
			<p>{StockOf(productID) >= qty ? "In stock" : "Only " + lyn.Str(StockOf(productID)) + " left"}</p>
		</div>
	)
}
`
	cf = dcMustCompile(t, stock)
	if cf.ServerCalls["demo.StockOf"] == nil || !strings.Contains(cf.ComponentJS["demo.Stock"], `serverValue("demo.StockOf"`) {
		t.Fatalf("StockOf is not read from the server:\n%s", cf.ComponentJS["demo.Stock"])
	}
	dcMustFail(t, strings.ReplaceAll(stock, "StockOf", "stockOf"), "stockOf() is unexported, so it is not a server function")

	// The same for a function a live value refreshes with
	dcMustFail(t, `
func count() int { return 1 }

func Board() lyn.Node {
	n := lyn.Live(count())
	return <p>{n}</p>
}
`, "count() is unexported, so it is not a server function")
}

// DC-08: a helper used by markup and by a handler, and the helpers it calls, all get their browser copy.
func TestDC08HelpersCalledByHelpersRunInTheBrowser(t *testing.T) {
	cf := dcMustCompile(t, `
func clean(s string) string { return strings.TrimSpace(s) }

func label(s string) string { return "[" + clean(s) + "]" }

func Tag() lyn.Node {
	v := lyn.State(" a ")
	return <div><p>{label(v)}</p><button onClick={() => v = label(v)}>x</button></div>
}
`)
	js := cf.ComponentJS["demo.Tag"]
	for _, want := range []string{"demo_label", "demo_clean"} {
		if strings.Count(js, want) < 2 { // defined and called
			t.Fatalf("%s has no browser copy:\n%s", want, js)
		}
	}
}

// DC-05: `{cond && <el>}` renders the element when cond holds (not `true`, which shows nothing).
func TestDC05AndWithMarkup(t *testing.T) {
	cf := dcMustCompile(t, `
func Flag() lyn.Node {
	on := lyn.State(true)
	return <div>{on && <p>on</p>}<button onClick={() => on = !on}>t</button></div>
}
`)
	if js := cf.ComponentJS["demo.Flag"]; !strings.Contains(js, `(__pe.go.bool(__s.on)?(__pe.h("p",null,"on")):null)`) {
		t.Fatalf("&& with markup:\n%s", js)
	}
}

// DC-07: sized integer types wrap in the browser, and every conversion has a browser version.
func TestDC07SizedIntegerConversions(t *testing.T) {
	cf := dcMustCompile(t, `
func Wrap() lyn.Node {
	n := lyn.State(100)
	return <div><p>{int8(n) + 100}</p><p>{uint32(n) * 50000000}</p><button onClick={() => n++}>x</button></div>
}
`)
	js := cf.ComponentJS["demo.Wrap"]
	if !strings.Contains(js, `__pe.go.conv(`) || !strings.Contains(js, `"int8"`) || !strings.Contains(js, `"uint32"`) {
		t.Fatalf("sized integers don't wrap:\n%s", js)
	}
}

// DC-12: a function with no result used as a value is a compile error, not undefined in the browser.
func TestDC12NoResultCallsAsValues(t *testing.T) {
	dcMustFail(t, `
func Rev() lyn.Node {
	xs := lyn.State([]int{1, 2})
	return <button onClick={() => xs = slices.Reverse(xs)}>r</button>
}
`, "slices.Reverse() has no result")
	// As a statement it is fine
	dcMustCompile(t, `
func Rev() lyn.Node {
	xs := lyn.State([]int{1, 2})
	k := lyn.State(0)
	return <button onClick={() => { slices.Reverse(xs); k++ }}>{k}</button>
}
`)
}

// Calls without a browser version are compile errors with the file and line, not a ReferenceError later.
func TestDCCallsWithoutBrowserVersionAreErrors(t *testing.T) {
	dcMustFail(t, `
func Title() lyn.Node {
	s := lyn.State("a")
	return <button onClick={() => s = strings.Title(s)}>t</button>
}
`, "demo.lyng:", "strings.Title() has no browser version")
	dcMustFail(t, `
func Cap() lyn.Node {
	xs := lyn.State([]int{1})
	return <button onClick={() => xs = append(xs, cap(xs))}>t</button>
}
`, "cap")
}

// DC-15: a derived local read only by a handler is not "declared and not used" in the generated Go.
func TestDC15DerivedLocalUsedOnlyByHandler(t *testing.T) {
	cf := dcMustCompile(t, `
func Board() lyn.Node {
	draft := lyn.State("a")
	parsed := strings.ToUpper(draft)
	return <button onClick={() => draft = parsed}>x</button>
}
`)
	if !strings.Contains(cf.GoCode, "_ = parsed") {
		t.Fatalf("parsed is unused in the generated Go:\n%s", cf.GoCode)
	}
}

// DC-21: lyn.Query and the other page-only calls are an error outside a component's body, where they could
// only return their default.
func TestDC21PageOnlyCallsOutsideComponents(t *testing.T) {
	dcMustFail(t, `
//lyn:route GET /api/query
func GetQuery() string { return lyn.Query("tag", "none") }
`, "demo.lyng:", "lyn.Query only works in the body of a component", "lyn.Request(ctx)")
	dcMustFail(t, `
func page() int { return lyn.QueryInt("page", 1) }
`, "lyn.QueryInt only works")
	// In a component's body it reads the request
	cf := dcMustCompile(t, `
func List() lyn.Node {
	tag := lyn.Query("tag", "none")
	return <p>{tag}</p>
}
`)
	if !strings.Contains(cf.GoCode, `__lyn.Query("tag", "none")`) {
		t.Fatalf("lyn.Query in a component isn't given the request:\n%s", cf.GoCode)
	}
	// The endpoint example in USERGUIDE.md §4.3
	dcMustCompile(t, `
//lyn:route GET /api/search
func Search(ctx context.Context, q string, page int) map[string]any { // ?q=tea&page=2
	tags := lyn.Request(ctx).URL.Query()["tag"] // ?tag=a&tag=b gives [a b]
	return map[string]any{"q": q, "page": page, "tags": tags}
}
`)
}

// DC-25: the "Sorting a slice of structs" recipe in docs/browser-code.md compiles as written, and
// slices.SortStableFunc with cmp.Compare sorts in the browser as in Go (stable, several fields).
func TestDC25SortFuncRecipe(t *testing.T) {
	dcMustCompile(t, `
type Row struct {
	Name  string  `+"`json:\"name\"`"+`
	Price float64 `+"`json:\"price\"`"+`
}

func Table(rows []Row) lyn.Node {
	list := lyn.State(rows)
	byPrice := func() {
		sorted := slices.Clone(list)
		slices.SortStableFunc(sorted, func(a, b Row) int { return cmp.Compare(a.Price, b.Price) })
		list = sorted // assign the state, so the page updates
	}
	return <div>
		<button onClick={byPrice}>Sort by price</button>
		<ul>{lyn.Map(list, func(r Row) lyn.Node { return <li key={r.Name}>{r.Name}: {r.Price}</li> })}</ul>
	</div>
}
`)
	cf := dcMustCompile(t, `
type Row struct {
	Name  string  `+"`json:\"name\"`"+`
	Price float64 `+"`json:\"price\"`"+`
}

func byPrice(rows []Row) []Row {
	sorted := slices.Clone(rows)
	slices.SortStableFunc(sorted, func(a, b Row) int { return cmp.Compare(a.Price, b.Price) })
	return sorted
}

func byNameThenPrice(rows []Row) []Row {
	sorted := slices.Clone(rows)
	slices.SortFunc(sorted, func(a, b Row) int {
		if c := cmp.Compare(a.Name, b.Name); c != 0 {
			return c
		}
		return cmp.Compare(b.Price, a.Price)
	})
	return sorted
}

func Table(rows []Row) lyn.Node {
	list := lyn.State(rows)
	return <div>
		<p>{len(byPrice(list))}{len(byNameThenPrice(list))}</p>
		<button onClick={() => list = byPrice(list)}>p</button>
	</div>
}
`)
	runCompiledJS(t, cf.ComponentJS["demo.Table"], `
const rows = [{name: "b", price: 2}, {name: "a", price: 1}, {name: "c", price: 1}, {name: "a", price: 3}];
eq(__pe.fn.demo_byPrice(rows).map((r) => r.name + r.price), ["a1", "c1", "b2", "a3"], "stable by price");
eq(__pe.fn.demo_byNameThenPrice(rows).map((r) => r.name + r.price), ["a3", "a1", "b2", "c1"], "by name, then price descending");
eq(rows.map((r) => r.name + r.price), ["b2", "a1", "c1", "a3"], "the original is unchanged");`)
}

// DC-14, DC-16 (documented in docs/browser-code.md): several results from your own function only in
// handlers, and the two-value form of a server call needs a function returning (T, error).
func TestDC14DC16MultiValueCalls(t *testing.T) {
	dcMustFail(t, `
type Task struct {
	Title string `+"`json:\"title\"`"+`
}

func parseTask(s string) (Task, error) { return Task{Title: strings.TrimSpace(s)}, nil }

func Board() lyn.Node {
	draft := lyn.State("")
	parsed, perr := parseTask(draft)
	return <div><p>{parsed.Title}{perr != nil}</p><input onInput={(e) => draft = e.target.value} /></div>
}
`, "parseTask() returns 2 values; multi-value calls are only supported in event handlers")
	// In a handler, both forms work for a function returning (T, error)
	dcMustCompile(t, `
func Save(s string) (string, error) { return s, nil }

func Form() lyn.Node {
	v := lyn.State("")
	msg := lyn.State("")
	return <button onClick={() => {
		r, err := Save(v)
		if err != nil {
			msg = err.Error()
			return
		}
		v = r + Save(r)
	}}>{msg}</button>
}
`)
}
