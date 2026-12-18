package compiler

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// What answers at /_lyn/rpc: the functions that browser code calls (a handler, lyn.Call, lyn.Live), and, for other
// services only, those of a //lyn:service. lyn.App answers 404 for a name that isn't registered.
func TestOnlyFunctionsTheBrowserCallsAreRegistered(t *testing.T) {
	dir := t.TempDir()
	for name, content := range map[string]string{
		"go.mod":   "module shop\n\ngo 1.24\n",
		"lyn.json": `{"sources":{"ui":""}}`,
		// Two functions with one name: one asks for a sign-in, one is open
		"ui/pages/orders/index.lyng": `package orders

import (
	"context"

	"github.com/lynjsx/lyn-go/lyn"
)

//lyn:auth admin
func Save(ctx context.Context, id int) (bool, error) { return true, nil }

func Total(ids []int) int { return len(ids) }
func Recent() []string { return []string{"a"} }
func Uncalled() string { return unexported() }
func OnlyOnTheServer() string { return "rendered" }
func unexported() string { return "secret" }

//lyn:service billing
func Charge(id int) (bool, error) { return true, nil }

//lyn:service billing
func Ping() (bool, error) { return true, nil }

//lyn:admin group=Orders
func Purge() (bool, error) { return true, nil }

//lyn:route GET /api/orders
func API() ([]string, error) { return nil, nil }

func Index() lyn.Node {
	n := lyn.State(0)
	recent := lyn.Live(Recent())
	total, _, _, _, run := lyn.Call[int](func(ids []int) int { return Total(ids) })
	return <main>
		<button onClick={() => { ok, err := Save(n); if ok && err == nil { n++ } }}>{n}</button>
		<button onClick={() => run([]int{1})}>{total}</button>
		<ul>{lyn.Map(recent, func(r string) lyn.Node { return <li>{r}</li> })}</ul>
		<p>{OnlyOnTheServer()}</p>
	</main>
}
`,
		"ui/pages/notes/index.lyng": `package notes

import (
	"shop/ui/pages/orders"

	"github.com/lynjsx/lyn-go/lyn"
)

func Save(text string) (bool, error) { return true, nil }

func Index() lyn.Node {
	done := lyn.State(false)
	return <button onClick={() => { ok, err := Save("x"); done = ok && err == nil }} onFocus={() => { ok, _ := orders.Ping(); done = ok }}>{done ? "saved" : "save"}</button>
}
`,
	} {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	res, err := CompileProject(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	registered := map[string]string{} // name -> its registration
	re := regexp.MustCompile(`(?s)lyn\.RegisterServerFunc\("([^"]+)", (.*?)\n\t\}\)`)
	browser := ""
	for _, f := range res.Compiled {
		for _, m := range re.FindAllStringSubmatch(f.GoCode, -1) {
			registered[m[1]] = m[2]
		}
		for _, js := range f.ComponentJS {
			browser += js
		}
	}
	var names []string
	for name := range registered {
		names = append(names, name)
	}
	slices.Sort(names)
	want := []string{"shop/ui/pages/notes.Save", "shop/ui/pages/orders.Charge", "shop/ui/pages/orders.Ping", "shop/ui/pages/orders.Recent", "shop/ui/pages/orders.Save", "shop/ui/pages/orders.Total"}
	if !slices.Equal(names, want) {
		t.Errorf("registered for the browser:\n got %q\nwant %q", names, want)
	}
	// Only other services reach Charge; the page in notes calls Ping
	for name, reg := range registered {
		if only := strings.Contains(reg, "ServiceOnly: true"); only != strings.HasSuffix(name, ".Charge") {
			t.Errorf("%s: ServiceOnly = %v", name, only)
		}
	}
	// The guard stays with its own function, and each button calls its own
	if reg := registered["shop/ui/pages/orders.Save"]; !strings.Contains(reg, `Ability: "admin"`) {
		t.Errorf("orders.Save lost its guard:\n%s", reg)
	}
	if reg := registered["shop/ui/pages/notes.Save"]; strings.Contains(reg, "AuthMeta") {
		t.Errorf("notes.Save got the guard of orders.Save:\n%s", reg)
	}
	for _, name := range []string{"shop/ui/pages/orders.Save", "shop/ui/pages/notes.Save"} {
		if strings.Count(browser, `callServer("`+name+`"`) != 1 {
			t.Errorf("%s is not called by its own page", name)
		}
	}
}
