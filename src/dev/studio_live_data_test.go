package dev

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
	"github.com/lynjsx/lyn-go/src/db"
	"github.com/lynjsx/lyn-go/src/queue"
	"github.com/lynjsx/lyn-go/src/ui"
)

// What Studio's pages do with the answers, beyond the keys the contract test checks: numbers where the page
// calculates, names the runtime uses, no secrets, and generated files that build.

// An app that calls db.UseProject has an absolute db.MigrationsDir. The migration still goes into the project,
// and the page imports it by its package path.
func TestStudioCrudInAnAppThatUsesTheProjectsDatabase(t *testing.T) {
	oldDir := db.MigrationsDir
	t.Cleanup(func() { db.MigrationsDir = oldDir })
	for name, c := range map[string]struct{ config, pages, migrations string }{
		"standard":       {`{"sources":{"ui":""}}`, "ui/pages", "database/migrations"},
		"custom folders": {`{"sources":{"ui":""},"pages":"ui/screens","migrations":"db/changes"}`, "ui/screens", "db/changes"},
	} {
		t.Run(name, func(t *testing.T) {
			s := contractStudio(t)
			if err := os.WriteFile(filepath.Join(s.RootDir, "lyn.json"), []byte(c.config), 0o644); err != nil {
				t.Fatal(err)
			}
			db.MigrationsDir = filepath.Join(s.RootDir, filepath.FromSlash(c.migrations))
			code, m, _ := callStudio(t, s, "POST", "ui/crud", `{"model":"Task","fields":"title:string"}`, nil)
			if code != 200 || m["path"] != c.pages+"/tasks/index.lyng" || m["component"] != "contractapp/"+c.pages+"/tasks.Index" {
				t.Fatalf("crud = %d %v", code, m)
			}
			mig, _ := m["migration"].(string)
			if !strings.HasPrefix(mig, c.migrations+"/") {
				t.Errorf("migration %q isn't in %s", mig, c.migrations)
			}
			if _, err := os.Stat(filepath.Join(s.RootDir, filepath.FromSlash(mig))); err != nil {
				t.Error(err)
			}
			page, _ := os.ReadFile(filepath.Join(s.RootDir, filepath.FromSlash(c.pages), "tasks", "index.lyng"))
			if !strings.Contains(string(page), `_ "contractapp/`+c.migrations+`"`) {
				t.Errorf("the page doesn't import its migration:\n%.900s", page)
			}
		})
	}
}

// The form's list offers the database's tables: each one works by its own name, whatever its plural is.
func TestStudioCrudTakesTableNames(t *testing.T) {
	s := contractStudio(t)
	conn, err := db.Connect("devcontractstub", "x", "contract") // one table: big (id, name)
	if err != nil {
		t.Fatal(err)
	}
	s.DB = conn
	code, m, _ := callStudio(t, s, "POST", "ui/crud", `{"model":"big","virtual":true}`, nil)
	if code != 200 || m["table"] != "big" || m["route"] != "/big" || m["migration"] != nil || !strings.Contains(m["mode"].(string), "no VirtualList") {
		t.Fatalf("an existing table = %d %v", code, m)
	}
	// Fields of an existing table choose its columns, and write no migration for it
	code, m, _ = callStudio(t, s, "POST", "ui/crud", `{"model":"big","fields":"name:string","force":true}`, nil)
	if code != 200 || m["table"] != "big" || m["migration"] != nil {
		t.Errorf("fields of an existing table = %d %v", code, m)
	}
	code, m, _ = callStudio(t, s, "POST", "ui/crud", `{"model":"big","fields":"colour:string","force":true}`, nil)
	if msg, _ := m["error"].(string); code != 422 || !strings.Contains(msg, "no column colour") {
		t.Errorf("a column it doesn't have = %d %v", code, m)
	}
	s.DB = nil
	for name, table := range map[string]string{"store_products": "store_products", "invoice": "invoices", "Order": "orders"} {
		code, m, _ := callStudio(t, s, "POST", "ui/crud", `{"model":"`+name+`","fields":"title:string"}`, nil)
		if code != 200 || m["table"] != table {
			t.Errorf("%s = %d %v, want the table %s", name, code, m, table)
		}
	}
}

// The routes tab knows where a server function is declared and who calls it, by the name it has on /_lyn/rpc.
func TestStudioRoutesFindServerFunctions(t *testing.T) {
	s := contractStudio(t)
	src := "package pages\n\nimport \"github.com/lynjsx/lyn-go/lyn\"\n\nfunc Save(name string) string { return name }\n\nfunc Index() lyn.Node {\n\treturn (<button onClick={() => Save(\"x\")}>Save</button>)\n}\n"
	if err := os.WriteFile(filepath.Join(s.RootDir, "ui", "pages", "index.lyng"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	s.App.Server = lyn.NewServerRegistry()
	s.App.Server.Register("contractapp/ui/pages.Save", lyn.ServerFuncMeta{SourceFile: "ui/pages/index.lyng"})
	_, m, _ := callStudio(t, s, "GET", "routes", "", nil)
	fn := m["serverFunctions"].([]any)[0].(map[string]any)
	if callers := fn["callers"].([]any); fn["line"] != 5.0 || len(callers) != 1 || callers[0] != "ui/pages/index.lyng" {
		t.Errorf("function %v", fn)
	}
	if text := studioText()["rpcPlaceholder"]; !strings.Contains(text, "/ui/pages.") {
		t.Errorf("the RPC example isn't a full name: %s", text)
	}
}

// The queue tab calculates with times in seconds, sends a failed job's id back as a number, prints its payload
// as text, and shows whose progress it is after the job has gone.
func TestStudioQueueTabValues(t *testing.T) {
	s := contractStudio(t)
	mem := queue.NewMemoryDriver()
	orig := queue.Default.Driver()
	queue.UseDriver(mem)
	t.Cleanup(func() { queue.UseDriver(orig) })
	ctx := context.Background()
	queue.Register("studio_values_job", func(ctx context.Context, _ map[string]any) error {
		queue.ReportProgress(ctx, 50, "half")
		return nil
	})
	later := time.Now().Add(time.Hour)
	_ = mem.Push(ctx, queue.Envelope{ID: "job_later", Name: "studio_values_job", Queue: "default", AvailableAt: later, MaxTries: 1, CreatedAt: time.Now()})
	_ = mem.Push(ctx, queue.Envelope{ID: "job_now", Name: "studio_values_job", Queue: "default", Payload: json.RawMessage(`{}`), MaxTries: 1, CreatedAt: time.Now()})
	for _, id := range []string{"job_aa", "job_bb"} {
		_ = mem.Fail(ctx, queue.Envelope{ID: id, Name: "studio_values_job", Queue: "mail", Payload: json.RawMessage(`{"to":"x"}`)}, errors.New("boom"))
	}
	if code, m, _ := callStudio(t, s, "POST", "queue/work", `{}`, nil); code != 200 || m["processed"] != 1.0 {
		t.Fatalf("work = %d %v", code, m)
	}

	_, m, _ := callStudio(t, s, "GET", "queue", "", nil)
	job := m["jobs"].([]any)[0].(map[string]any)
	if job["availableAt"] != float64(later.Unix()) {
		t.Errorf("availableAt = %v, want seconds since the epoch", job["availableAt"])
	}
	ids := map[string]float64{}
	for _, f := range m["failed"].([]any) {
		f := f.(map[string]any)
		id, ok := f["id"].(float64)
		if !ok || id != float64(int64(id)) || id <= 0 || id >= 1<<53 {
			t.Fatalf("failed id = %v, want a whole number JavaScript keeps", f["id"])
		}
		if p, _ := f["payload"].(string); p != `{"to":"x"}` {
			t.Errorf("failed payload = %v, want the text", f["payload"])
		}
		ids[f["jobId"].(string)] = id
	}
	var prog map[string]any
	for _, p := range m["progress"].([]any) {
		if p := p.(map[string]any); p["jobId"] == "job_now" {
			prog = p
		}
	}
	if prog == nil || prog["name"] != "studio_values_job" || prog["queue"] != "default" || prog["status"] != "completed" {
		t.Errorf("progress of the finished job = %v", prog)
	}
	if _, ok := prog["updatedAt"].(float64); !ok {
		t.Errorf("updatedAt = %v, want a number", prog["updatedAt"])
	}

	number := func(id string) string { b, _ := json.Marshal(map[string]any{"id": ids[id]}); return string(b) }
	if code, m, _ := callStudio(t, s, "POST", "queue/retry", number("job_aa"), nil); code != 200 || m["jobId"] != "job_aa" {
		t.Errorf("retry by number = %d %v", code, m)
	}
	if code, m, _ := callStudio(t, s, "POST", "queue/forget", number("job_bb"), nil); code != 200 || m["removed"] != 1.0 {
		t.Errorf("forget by number = %d %v", code, m)
	}
	if code, _, _ := callStudio(t, s, "POST", "queue/retry", `{"id":12345}`, nil); code != 404 {
		t.Errorf("retry of an unknown number = %d", code)
	}
}

// Stopping shows who was impersonating; with nobody impersonated the same button signs the browser out.
func TestStudioImpersonatorAndSignOut(t *testing.T) {
	s := contractStudio(t)
	w := httptest.NewRecorder()
	s.Auth.Login(w, httptest.NewRequest("GET", "/", nil), &auth.User{ID: "7", Email: "ada@example.com", Name: "Ada", Role: "admin"})
	cookies := w.Result().Cookies()
	as := func(r *http.Request) {
		for _, c := range cookies {
			r.AddCookie(c)
		}
	}
	_, m, _ := callStudio(t, s, "POST", "impersonation/start", `{"id":"7"}`, as)
	if m["impersonatorId"] != "7" || m["isImpersonating"] != true {
		t.Errorf("start = %v", m)
	}
	_, m, _ = callStudio(t, s, "GET", "impersonation", "", as)
	if m["impersonatorId"] != "7" || m["isImpersonating"] != true {
		t.Errorf("impersonation = %v", m)
	}
	_, m, _ = callStudio(t, s, "POST", "impersonation/stop", "", as)
	if m["isImpersonating"] != false || m["impersonatorId"] != nil || m["currentUser"] == nil {
		t.Errorf("stop = %v, want the account that was signed in before", m)
	}
	_, m, _ = callStudio(t, s, "POST", "impersonation/stop", "", as)
	if m["currentUser"] != nil {
		t.Errorf("a second stop doesn't sign out: %v", m)
	}
	if _, m, _ = callStudio(t, s, "GET", "impersonation", "", as); m["currentUser"] != nil {
		t.Errorf("still signed in: %v", m["currentUser"])
	}
}

// A browser sends a server function's arguments by position: the profiler masks them by the parameters' names,
// in batches too, and never shows JSON it can't look into.
func TestStudioProfilerMasksSecretsWithoutKeys(t *testing.T) {
	s := contractStudio(t)
	app := s.App
	app.Server.Register("app/ui/pages.SignIn", lyn.ServerFuncMeta{
		Params: []lyn.ParamMeta{{Name: "email", Type: "string"}, {Name: "password", Type: "string"}},
		Call: func(context.Context, []json.RawMessage, map[string]json.RawMessage) (any, error) {
			return map[string]any{"token": "tok-secret-1", "list": strings.Repeat("x", 9000)}, nil
		}})
	app.Routes.RegisterEndpoint(lyn.EndpointRoute{Name: "api.Login", Method: "POST", Pattern: "/api/login",
		Handle: func(_ context.Context, _ map[string]string, _ url.Values, body []byte) (any, error) {
			return map[string]any{"n": len(body)}, nil
		}})
	app.Routes.RegisterEndpoint(lyn.EndpointRoute{Name: "api.Long", Method: "GET", Pattern: "/api/long",
		Handle: func(context.Context, map[string]string, url.Values, []byte) (any, error) {
			return map[string]any{"a": strings.Repeat("y", lyn.ProfiledBodyBytes), "api_key": "key-secret-7"}, nil
		}})
	send := func(method, path, contentType, body string) (map[string]any, string) {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.RemoteAddr = "127.0.0.1:5555"
		if body != "" {
			r.Header.Set("Content-Type", contentType)
		}
		r.Header.Set("X-Lyn-Rpc", "1")
		app.ServeHTTP(httptest.NewRecorder(), r)
		_, m, w := callStudio(t, s, "GET", "profiler", "", nil)
		return m["entries"].([]any)[0].(map[string]any), w.Body.String()
	}
	params := func(e map[string]any) map[string]any { return e["params"].(map[string]any) }

	e, _ := send("POST", "/_lyn/rpc", "application/json", `{"fn":"app/ui/pages.SignIn","args":["ada@example.com","hunter2-secret"]}`)
	rpc, _ := params(e)["rpc"].(map[string]any)
	if rpc["fn"] != "app/ui/pages.SignIn" || rpc["args"].([]any)[0] != "ada@example.com" || rpc["args"].([]any)[1] != redacted {
		t.Errorf("rpc = %v", rpc)
	}
	if e["route"].(map[string]any)["handler"] != "app/ui/pages.SignIn" {
		t.Errorf("handler = %v", e["route"])
	}
	e, _ = send("POST", "/_lyn/rpc", "application/json", `{"batch":[{"fn":"app/ui/pages.SignIn","args":["a","batch-secret-2"]},{"fn":"nobody.Knows","args":["unknown-secret-3",5]}]}`)
	batch, _ := params(e)["rpc"].(map[string]any)["batch"].([]any)
	if len(batch) != 2 || batch[1].(map[string]any)["args"].([]any)[1] != 5.0 {
		t.Errorf("batch = %v", params(e)["rpc"])
	}
	e, _ = send("POST", "/api/login", "application/json", `{"user":"ada","password":"body-secret-4","nested":{"pin":"9911-secret"}}`)
	if body, _ := params(e)["body"].(map[string]any); body["user"] != "ada" || body["password"] != redacted {
		t.Errorf("body = %v", params(e)["body"])
	}
	form, _ := redactedBody("user=ada&password=form-secret-5", "application/x-www-form-urlencoded; charset=utf-8").(map[string]any)
	if form["user"] != "ada" || form["password"] != redacted {
		t.Errorf("form = %v", form)
	}
	e, _ = send("POST", "/api/login", "application/json", `{"password":"cut-secret-6", "a":"`+strings.Repeat("z", lyn.ProfiledBodyBytes)+`"}`)
	if body, _ := params(e)["body"].(string); !strings.Contains(body, "not shown") {
		t.Errorf("a long body = %.80v", params(e)["body"])
	}
	e, all := send("GET", "/api/long", "", "")
	if p, _ := e["response"].(map[string]any)["preview"].(string); !strings.Contains(p, "not shown") {
		t.Errorf("a long answer = %.80v", e["response"])
	}
	if i := strings.Index(all, "-secret"); i >= 0 {
		t.Errorf("the profiler shows a secret: ...%s...", all[max(0, i-60):i+20])
	}
	if strings.Contains(all, "tok-secret") {
		t.Error("the profiler shows an answer's token")
	}
}

// A remote component's demo is somebody else's code: it is built and run without the app's environment, in a
// temporary folder of its own, shows its page also when the project is behind a symlink, in a folder with a space in
// its name and with a relative lyn-go, and leaves only that page. A failing demo isn't kept.
func TestStudioRemoteDemoRunsApart(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a Go program")
	}
	s := contractStudio(t)
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(repo, filepath.Join(s.RootDir, "lyn go")); err != nil {
		t.Skip(err)
	}
	mod := "module contractapp\n\ngo 1.24\n\nrequire github.com/lynjsx/lyn-go v0.0.0\n\nreplace (\n\tgithub.com/lynjsx/lyn-go => \"./lyn go\" // next to the app\n)\n"
	if err := os.WriteFile(filepath.Join(s.RootDir, "go.mod"), []byte(mod), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "my project")
	if err := os.Symlink(s.RootDir, link); err != nil {
		t.Skip(err)
	}
	s.RootDir = link
	t.Setenv("STRIPE_SECRET", "sk_live_from_env")
	t.Setenv("GOOGLE_API_KEY", "google_from_env")
	t.Setenv("APP_KEY", "app_key_from_env")
	temp := t.TempDir()
	t.Setenv("TMPDIR", temp)
	t.Setenv("TMP", temp)

	const sha = "0123456789abcdef0123456789abcdef01234567"
	files := map[string]string{
		"Badge.lyng":  "package whatever\n\nimport (\n\t\"fmt\"\n\t\"strings\"\n\n\t. \"github.com/lynjsx/lyn-go/lyn\"\n)\n\nfunc init() { fmt.Println(\"printed by the demo\") }\n\nfunc Badge(label string) Node {\n\tfmt.Println(\"printed by the demo\")\n\treturn (<b title={strings.ToUpper(\"a badge\")}>{label}</b>)\n}\n",
		"Demo.lyng":   "package whatever\n\nimport \"github.com/lynjsx/lyn-go/lyn\"\n\nfunc Demo() lyn.Node {\n\tcount := lyn.State(0)\n\treturn (<div><Badge label=\"shown by the demo\" /><button onClick={() => count++}>{count}</button></div>)\n}\n",
		"Files.lyng":  "package whatever\n\nimport (\n\t\"os\"\n\n\t\"github.com/lynjsx/lyn-go/lyn\"\n)\n\nfunc Demo() lyn.Node {\n\treturn (<div>{os.TempDir()}</div>)\n}\n",
		"Greedy.lyng": "package whatever\n\nimport \"github.com/lynjsx/lyn-go/lyn\"\n\nvar kept [][]byte\n\nfunc Demo() lyn.Node {\n\tfor {\n\t\tkept = append(kept, make([]byte, 64<<20))\n\t}\n\treturn (<div></div>)\n}\n",
		"README.md":   "# Demo",
		"Broken.lyng": "package whatever\n\nimport \"github.com/lynjsx/lyn-go/lyn\"\n\nfunc Demo() lyn.Node {\n\treturn (<div>\n}\n",
		"Panic.lyng":  "package whatever\n\nimport \"github.com/lynjsx/lyn-go/lyn\"\n\nfunc Demo() lyn.Node {\n\tpanic(\"no demo today\")\n\treturn (<div></div>)\n}\n",
	}
	ui.RemoteFetcher = func(u string) (int, []byte, error) {
		if u == "https://api.github.com/repos/acme/kit/commits/main" {
			return 200, []byte(`{"sha":"` + sha + `"}`), nil
		}
		if src, ok := files[strings.TrimPrefix(u, "https://raw.githubusercontent.com/acme/kit/"+sha+"/a/")]; ok {
			return 200, []byte(src), nil
		}
		return 404, nil, nil
	}
	ui.ResetRemote()
	t.Cleanup(func() { ui.RemoteFetcher = nil; ui.ResetRemote() })
	frame := func(r *http.Request) {
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		r.Header.Del("X-Lyn-Studio")
	}

	code, _, w := callStudio(t, s, "GET", "ui/remote/demo?repo=acme/kit&file=a/Badge.lyng&demo=a/Demo.lyng", "", frame)
	page := w.Body.String()
	if code != 200 || !strings.Contains(page, "shown by the demo") {
		t.Fatalf("demo = %d %.1500s", code, page)
	}
	// An origin of its own wherever it is opened, in no other site's frame, with all its scripts in it
	if csp := w.Header().Get("Content-Security-Policy"); csp != "sandbox allow-scripts; frame-ancestors 'self'; form-action 'none'; base-uri 'none'" || w.Header().Get("Referrer-Policy") != "no-referrer" || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Header().Get("X-Frame-Options") != "SAMEORIGIN" {
		t.Errorf("the demo's page isn't sandboxed: %v", w.Header())
	}
	if strings.Contains(page, ` src="`) || !strings.Contains(page, "<script data-lyn-runtime>") || !strings.Contains(page, "<script data-lyn-components>") {
		t.Errorf("the demo's page loads the app's scripts: %.300s", page)
	}
	// Only the page: not what the demo prints
	if !strings.HasPrefix(page, "<!") || !strings.Contains(page, "A BADGE") || strings.Contains(page, "\nprinted by the demo") {
		t.Errorf("the page starts with %.200q", page)
	}
	code, _, w = callStudio(t, s, "GET", "ui/remote/demo?repo=acme/kit&file=a/Badge.lyng&demo=a/Files.lyng", "", frame)
	if code != 500 || w.Body.String() != `the demo wasn't run: a demo may not import "os"` {
		t.Errorf("a demo that could use files = %d %.300s", code, w.Body.String())
	}
	code, _, w = callStudio(t, s, "GET", "ui/remote/demo?repo=acme/kit&file=a/Badge.lyng&demo=a/Greedy.lyng", "", frame)
	if code != 500 || !strings.Contains(w.Body.String(), "didn't run") || !strings.Contains(w.Body.String(), "memory") {
		t.Errorf("a demo that takes all memory = %d %.300s", code, w.Body.String())
	}
	code, _, w = callStudio(t, s, "GET", "ui/remote/demo?repo=acme/kit&file=a/Badge.lyng&demo=a/Panic.lyng", "", frame)
	if code != 500 || !strings.Contains(w.Body.String(), "didn't run") {
		t.Errorf("a failing demo = %d %.300s", code, w.Body.String())
	}
	// Why it failed must show in Studio's frame too
	if w.Header().Get("X-Frame-Options") != "SAMEORIGIN" || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/plain") || !strings.HasPrefix(w.Header().Get("Content-Security-Policy"), "sandbox") {
		t.Errorf("a failing demo's headers: %v", w.Header())
	}
	code, _, w = callStudio(t, s, "GET", "ui/remote/demo?repo=acme/kit&file=a/Badge.lyng&demo=a/Broken.lyng", "", frame)
	if code != 500 || !strings.Contains(w.Body.String(), "doesn't build") || !strings.Contains(w.Body.String(), "demo.lyng") {
		t.Errorf("a demo with a mistake = %d %.600s", code, w.Body.String())
	}
	code, _, w = callStudio(t, s, "GET", "ui/remote/demo?repo=acme/kit&file=a/Badge.lyng&demo=a/README.md", "", frame)
	if code != 500 || !strings.Contains(w.Body.String(), "needs a component") {
		t.Errorf("a demo in Markdown = %d %.300s", code, w.Body.String())
	}
	left, _ := os.ReadDir(filepath.Join(s.RootDir, ".lyn-cache", "studio-demos"))
	if len(left) != 1 || !strings.HasSuffix(left[0].Name(), ".html") {
		t.Errorf("left behind: %v", left)
	}
	if left, _ := os.ReadDir(temp); slices.ContainsFunc(left, func(e os.DirEntry) bool { return strings.HasPrefix(e.Name(), "lyn-studio-demo-") }) {
		t.Errorf("left behind in the temporary folder: %v", left)
	}
	// Shown again from the page that was kept, without building
	t.Setenv("PATH", "")
	if code, _, w = callStudio(t, s, "GET", "ui/remote/demo?repo=acme/kit&file=a/Badge.lyng&demo=a/Demo.lyng", "", frame); code != 200 || w.Body.String() != page {
		t.Errorf("the second time = %d %.300s", code, w.Body.String())
	}
}

// The demo app's go.mod: the project's, with local folders absolute and quoted where go.mod needs it.
func TestDemoGoMod(t *testing.T) {
	root := filepath.Join(t.TempDir(), "my apps", "shop")
	if err := os.MkdirAll(filepath.Join(root, "web"), 0o755); err != nil {
		t.Fatal(err)
	}
	s := &Studio{RootDir: filepath.Join(root, "web")}
	if _, err := s.demoGoMod(); err == nil || !strings.Contains(err.Error(), "no go.mod") {
		t.Errorf("without go.mod: %v", err)
	}
	write := func(text string) string {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		got, err := s.demoGoMod()
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	up := strconv.Quote(filepath.Join(filepath.Dir(root), "lyn-go"))
	for in, want := range map[string]string{
		"replace github.com/lynjsx/lyn-go => ../lyn-go":                 "replace github.com/lynjsx/lyn-go => " + up,
		"replace github.com/lynjsx/lyn-go => ../lyn-go // here":         "replace github.com/lynjsx/lyn-go => " + up + " // here",
		"replace github.com/lynjsx/lyn-go v1.0.0 => \"../lyn-go\"":      "replace github.com/lynjsx/lyn-go v1.0.0 => " + up,
		"replace (\n\tgithub.com/lynjsx/lyn-go => ../lyn-go\n)":         "replace (\n\tgithub.com/lynjsx/lyn-go => " + up + "\n)",
		"replace (\n\t// github.com/x => ../y\n)":                       "replace (\n\t// github.com/x => ../y\n)",
		"replace github.com/lynjsx/lyn-go => /opt/lyn-go":               "replace github.com/lynjsx/lyn-go => /opt/lyn-go",
		"replace github.com/lynjsx/lyn-go => github.com/me/fork v1.2.3": "replace github.com/lynjsx/lyn-go => github.com/me/fork v1.2.3",
	} {
		head := "\n\ngo 1.24\n\nrequire github.com/lynjsx/lyn-go v0.0.0\n\n"
		if got := write("module shop" + head + in + "\n"); got != "module lynstudiodemo"+head+want+"\n" {
			t.Errorf("%s\n became\n%s", in, got)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module shop\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := s.demoGoMod(); err == nil || !strings.Contains(err.Error(), "doesn't require") {
		t.Errorf("a project without lyn-go: %v", err)
	}
}

// A demo that never ends is stopped, with what it started.
func TestDemoStepsAreBounded(t *testing.T) {
	sleep, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	_, err = runDemoStep(context.Background(), 300*time.Millisecond, t.TempDir(), pickEnv(demoEnvNames, "LYN_TEST_DEMO=sleep"), sleep, "-test.run=TestDemoChild")
	if err == nil || !strings.Contains(err.Error(), "longer than") || time.Since(start) > 10*time.Second {
		t.Errorf("a hanging demo: %v after %s", err, time.Since(start))
	}
	_, err = runDemoStep(context.Background(), time.Minute, t.TempDir(), pickEnv(demoEnvNames, "LYN_TEST_DEMO=flood"), sleep, "-test.run=TestDemoChild")
	if err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Errorf("a demo that writes without end: %v", err)
	}
}

// TestDemoChild is the process TestDemoStepsAreBounded starts.
func TestDemoChild(t *testing.T) {
	switch os.Getenv("LYN_TEST_DEMO") {
	case "sleep":
		time.Sleep(time.Minute)
	case "leave": // ends at once and leaves a process running
		startSleeper()
	case "parent":
		startSleeper()
		time.Sleep(time.Minute)
	case "flood":
		for { // until its output is closed
			if _, err := os.Stdout.WriteString(strings.Repeat("x", 1<<20)); err != nil {
				os.Exit(3)
			}
		}
	}
}

// startSleeper starts another copy of this test that sleeps, and writes its process id where the test looks.
func startSleeper() {
	cmd := exec.Command(os.Args[0], "-test.run=TestDemoChild")
	cmd.Env = append(os.Environ(), "LYN_TEST_DEMO=sleep")
	if err := cmd.Start(); err != nil {
		os.Exit(4)
	}
	if err := os.WriteFile("pid.tmp", []byte(strconv.Itoa(cmd.Process.Pid)), 0o644); err != nil || os.Rename("pid.tmp", "pid") != nil {
		os.Exit(5)
	}
}
