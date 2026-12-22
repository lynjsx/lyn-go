package dev

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/internal/activity"
	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
	"github.com/lynjsx/lyn-go/src/cache"
	"github.com/lynjsx/lyn-go/src/config"
	"github.com/lynjsx/lyn-go/src/db"
	"github.com/lynjsx/lyn-go/src/live"
	"github.com/lynjsx/lyn-go/src/mail"
	"github.com/lynjsx/lyn-go/src/queue"
	"github.com/lynjsx/lyn-go/src/service"
	"github.com/lynjsx/lyn-go/src/trace"
	"github.com/lynjsx/lyn-go/src/ui"
	"github.com/lynjsx/lyn-go/src/workflow"
)

// testdata/studio-api.shapes holds the `shapes` blocks of lyn-php's docs/studio-api.md, the contract of every Lyn
// port: what each Studio and Admin action answers, names and types. callStudio and adminCall compare every 200 answer
// of every test with it. When lyn-php changes the document, copy its blocks again.
//
// `name: type`; `name?` may be missing; `A|B` is one of both; `[T]` is a list; `{<name>: T}` is an object with any
// names; `"text"` is that text.

// What lyn-go's answers have beyond the contract.
var beyondTheContract = []string{
	"overview.goVersion", "overview.live", "overview.timestamp",
	"db/rows.from", "db/rows.to",
	"queue.driver", "queue.failed[].jobId",
	"profiler.entries[].kind", "profiler.entries[].queries[].error",
	"impersonation.available",
	"ui/crud.migration", "ui/crud.created", "ui/crud.leftOut", "ui/crud.message",
	"schema.items[].params[].goType",
	"rbac.storageMode", "rbac/inspect.effectivePermissions",
}

// shape is one type of a union: a word ("string", `"text"`), a list or an object.
type shape struct {
	word   string
	list   []shape
	fields map[string][]shape
}

func parseShapes(text string) (map[string][]shape, error) {
	out := map[string][]shape{}
	starts := regexp.MustCompile(`(?m)^[a-z][\w/-]* = `).FindAllStringIndex(text, -1)
	for i, at := range starts {
		end := len(text)
		if i+1 < len(starts) {
			end = starts[i+1][0]
		}
		action := strings.TrimSuffix(text[at[0]:at[1]], " = ")
		p := &shapeParser{tokens: regexp.MustCompile(`"[^"]*"|<\w+>|\w+\??|[{}\[\]|:,]|\S`).FindAllString(text[at[1]:end], -1)}
		u, err := p.union()
		if err == nil && len(p.tokens) > 0 {
			err = fmt.Errorf("left over: %v", p.tokens[0])
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", action, err)
		}
		if out[action] != nil {
			return nil, fmt.Errorf("%s is there twice", action)
		}
		out[action] = u
	}
	return out, nil
}

type shapeParser struct{ tokens []string }

func (p *shapeParser) next() string {
	if len(p.tokens) == 0 {
		return "the end"
	}
	t := p.tokens[0]
	p.tokens = p.tokens[1:]
	return t
}

func (p *shapeParser) peek() string {
	if len(p.tokens) == 0 {
		return "the end"
	}
	return p.tokens[0]
}

func (p *shapeParser) want(token string) error {
	if got := p.next(); got != token {
		return fmt.Errorf("%s where %s should be", got, token)
	}
	return nil
}

func (p *shapeParser) union() ([]shape, error) {
	var out []shape
	for {
		switch t := p.next(); {
		case t == "[":
			of, err := p.union()
			if err != nil {
				return nil, err
			}
			if err := p.want("]"); err != nil {
				return nil, err
			}
			out = append(out, shape{list: of})
		case t == "{":
			fields := map[string][]shape{}
			for p.peek() != "}" {
				name := p.next()
				if fields[name] != nil || !regexp.MustCompile(`^(<\w+>|\w+\??)$`).MatchString(name) {
					return nil, fmt.Errorf("%s isn't a field's name, or is there twice", name)
				}
				if err := p.want(":"); err != nil {
					return nil, err
				}
				of, err := p.union()
				if err != nil {
					return nil, err
				}
				fields[name] = of
				if p.peek() != "}" {
					if err := p.want(","); err != nil {
						return nil, err
					}
				}
			}
			p.next()
			out = append(out, shape{fields: fields})
		case t[0] == '"' || slices.Contains([]string{"string", "number", "bool", "null", "any", "true"}, t):
			out = append(out, shape{word: t})
		default:
			return nil, fmt.Errorf("%s isn't a type", t)
		}
		if p.peek() != "|" {
			return out, nil
		}
		p.next()
	}
}

// misfits says what is wrong with a value that should have one of the shapes: nothing when it has. seen collects
// the documented fields that were there.
func misfits(union []shape, value any, path string, seen map[string]bool) []string {
	var least []string
	for i, s := range union {
		here := map[string]bool{}
		bad := s.misfits(value, path, here)
		if len(bad) == 0 {
			maps.Copy(seen, here)
			return nil
		}
		// The one that says most: about a field inside, rather than "isn't null"
		if i == 0 || len(strings.SplitN(bad[0], " ", 2)[0]) > len(strings.SplitN(least[0], " ", 2)[0]) {
			least = bad
		}
	}
	return least
}

func (s shape) misfits(value any, path string, seen map[string]bool) []string {
	shown, _ := json.Marshal(value)
	is := path + " is " + string(shown[:min(len(shown), 80)])
	switch {
	case s.word != "":
		ok := s.word == "any"
		switch v := value.(type) {
		case nil:
			ok = ok || s.word == "null"
		case string:
			ok = ok || s.word == "string" || s.word == `"`+v+`"`
		case float64:
			ok = ok || s.word == "number"
		case bool:
			ok = ok || s.word == "bool" || s.word == "true" && v
		}
		if !ok {
			return []string{is + ", not " + s.word}
		}
	case s.list != nil:
		list, ok := value.([]any)
		if !ok {
			return []string{is + ", not a list"}
		}
		var bad []string
		for _, item := range list {
			bad = append(bad, misfits(s.list, item, path+"[]", seen)...)
		}
		slices.Sort(bad)
		return slices.Compact(bad)
	default:
		object, ok := value.(map[string]any)
		if !ok {
			return []string{is + ", not an object"}
		}
		var bad []string
		var others []shape
		for name, of := range s.fields {
			if name[0] == '<' {
				others = of
				continue
			}
			plain := strings.TrimSuffix(name, "?")
			if v, there := object[plain]; there {
				seen[path+"."+plain] = true
				bad = append(bad, misfits(of, v, path+"."+plain, seen)...)
			} else if plain == name {
				bad = append(bad, path+"."+plain+" is missing")
			}
		}
		for name, v := range object {
			switch {
			case s.fields[name] != nil || s.fields[name+"?"] != nil:
			case others != nil:
				bad = append(bad, misfits(others, v, path+".<>", seen)...)
			case !slices.Contains(beyondTheContract, path+"."+name):
				bad = append(bad, path+"."+name+" isn't in the contract")
			}
		}
		slices.Sort(bad)
		return bad
	}
	return nil
}

// fieldsOf lists every documented field, by its path.
func fieldsOf(union []shape, path string) (out []string) {
	for _, s := range union {
		if s.list != nil {
			out = append(out, fieldsOf(s.list, path+"[]")...)
		}
		for name, of := range s.fields {
			if name[0] != '<' {
				plain := path + "." + strings.TrimSuffix(name, "?")
				out = append(append(out, plain), fieldsOf(of, plain)...)
			}
		}
	}
	return out
}

func contractShapes(t *testing.T) map[string][]shape {
	t.Helper()
	text, err := os.ReadFile("testdata/studio-api.shapes")
	if err != nil {
		t.Fatal(err)
	}
	shapes, err := parseShapes(string(text))
	if err != nil {
		t.Fatal(err)
	}
	return shapes
}

// checkShape compares a 200 answer with the contract; an action that isn't in it (lyn-go's own) is let through.
func checkShape(t *testing.T, address string, w *httptest.ResponseRecorder, seen map[string]bool) {
	t.Helper()
	action, _, _ := strings.Cut(address, "?")
	of := contractShapes(t)[action]
	if of == nil || w.Code != http.StatusOK {
		return
	}
	var value any
	if err := json.Unmarshal(w.Body.Bytes(), &value); err != nil {
		t.Errorf("%s: %v: %s", action, err, w.Body.String())
		return
	}
	if seen == nil {
		seen = map[string]bool{}
	}
	for _, bad := range misfits(of, value, action, seen) {
		t.Errorf("%s", bad)
	}
}

func TestShapesAreReadStrictly(t *testing.T) {
	for wrong, why := range map[string]string{
		`{a: string`: "the end where ,", `{a string}`: "string where :", `{a: text}`: "text isn't a type", `[string`: "the end where ]",
		`{a: string} b`: "left over: b", `{a: string, a: bool}`: "there twice", `{1-2: string}`: "- where :", ``: "the end isn't a type", `{[: string}`: "[ isn't a field's name",
	} {
		if _, err := parseShapes("x = " + wrong + "\n"); err == nil || !strings.Contains(err.Error(), why) {
			t.Errorf("%s: %v, not %s", wrong, err, why)
		}
	}
	if _, err := parseShapes("x = bool\nx = bool\n"); err == nil {
		t.Error("an action that is there twice")
	}
	shapes, err := parseShapes("x = {id: number|string, kind: \"a\"|\"b\", tags?: [{n: number}],\n  map: {<name>: bool}, ok: true}\ny = any\n")
	if err != nil || len(shapes) != 2 {
		t.Fatal(shapes, err)
	}
	for answer, want := range map[string]string{
		`{"id":1,"kind":"a","map":{"any":true},"ok":true}`:             "",
		`{"id":"1","kind":"b","tags":[],"map":{},"ok":true}`:           "",
		`{"id":"1","kind":"c","map":{},"ok":true}`:                     `x.kind is "c"`,
		`{"id":null,"kind":"a","map":{},"ok":true}`:                    "x.id is null",
		`{"id":1,"kind":"a","map":{},"ok":false}`:                      "x.ok is false, not true",
		`{"id":1,"kind":"a","map":{"a":1},"ok":true}`:                  "x.map.<> is 1, not bool",
		`{"id":1,"kind":"a","map":{},"ok":true,"more":1}`:              "x.more isn't in the contract",
		`{"id":1,"kind":"a","map":{}}`:                                 "x.ok is missing",
		`{"id":1,"kind":"a","map":{},"ok":true,"tags":[{"n":"5"}]}`:    `x.tags[].n is "5", not number`,
		`{"id":1,"kind":"a","map":{},"ok":true,"tags":{"n":5}}`:        "not a list",
		`{"id":1,"kind":"a","map":null,"ok":true}`:                     "x.map is null, not an object",
		`{"id":1,"kind":"a","map":[],"ok":true}`:                       "x.map is [], not an object",
		`{"id":1,"kind":"a","map":{},"ok":true,"tags":[{"n":5},null]}`: "x.tags[] is null",
	} {
		var v any
		if err := json.Unmarshal([]byte(answer), &v); err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(misfits(shapes["x"], v, "x", map[string]bool{}), "; "); (want == "") != (got == "") || !strings.Contains(got, want) {
			t.Errorf("%s: %q, want %q", answer, got, want)
		}
	}
}

// Documented fields that lyn-go never sends, each with the reason.
var neverInLynGo = map[string]string{
	"overview.phpVersion":                  "lyn-php's own; lyn-go sends goVersion",
	"schema.phpVersion":                    "lyn-php's own",
	"schema.items[].params[].phpType":      "lyn-php's own; lyn-go sends goType",
	"routes.endpoints[].params[].byRef":    "Go has no parameters by reference",
	"routes.endpoints[].params[].nullable": "a Go type says it itself: *string",
	"routes.endpoints[].params[].variadic": "an endpoint's parameters come from the request by name",
}

// Every action of the contract is asked, and every field it documents is in an answer: names and types.
func TestEveryAnswerHasTheContractsShape(t *testing.T) {
	seen, asked, pages := map[string]bool{}, map[string]bool{}, newPageAnswers()
	s := contractStudio(t)
	ctx := context.Background()
	write := func(rel, text string) {
		t.Helper()
		p := filepath.Join(s.RootDir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var cookies []*http.Cookie
	ask := func(method, address string, body any) map[string]any {
		t.Helper()
		text := ""
		if body != nil {
			text = string(mustJSON(t, body))
		}
		code, m, w := callStudio(t, s, method, address, text, func(r *http.Request) {
			for _, c := range cookies {
				r.AddCookie(c)
			}
		})
		if code != http.StatusOK {
			t.Fatalf("%s = %d %s", address, code, w.Body.String())
		}
		checkShape(t, address, w, seen)
		pages.keep(pages.Studio, method, address, w)
		action, _, _ := strings.Cut(address, "?")
		asked[action] = true
		if strings.HasPrefix(action, "impersonation/") {
			cookies = w.Result().Cookies()
		}
		return m
	}

	// An app with everything Studio shows
	head := "package %s\n\nimport \"github.com/lynjsx/lyn-go/lyn\"\n\n"
	write("ui/components/badge.lyng", fmt.Sprintf(head, "components")+"func Badge(label string) lyn.Node {\n\treturn (<b>{label}</b>)\n}\n")
	write("ui/components/card.lyng", fmt.Sprintf(head, "components")+`func Card(title string, wide bool) lyn.Node {
	theme := lyn.Context("theme", "light")
	return (<div class={theme}><Badge label={title} /></div>)
}
`)
	write("ui/pages/cards/layout.lyng", fmt.Sprintf(head, "cards")+"func Layout(children lyn.Node) lyn.Node {\n\treturn (<main>{children}</main>)\n}\n")
	write("ui/pages/cards/index.lyng", fmt.Sprintf(head, "cards")+"func Index() lyn.Node {\n\treturn (<section>hi</section>)\n}\n")
	write(".env", "LYN_SHAPES_NAME=Shop\n")
	t.Setenv("LYN_SHAPES_NAME", "") // (LoadEnv sets it in the process: put back afterwards)
	_ = os.Unsetenv("LYN_SHAPES_NAME")
	if err := config.LoadEnv(filepath.Join(s.RootDir, ".env")); err != nil {
		t.Fatal(err)
	}
	oldMesh := service.Default
	t.Cleanup(func() { service.Default = oldMesh })
	service.Default = service.NewMesh("shop")
	if err := service.Register(service.Config{Name: "billing", URL: "http://127.0.0.1:9001", Prefixes: []string{"billing/"}}); err != nil {
		t.Fatal(err)
	}
	s.App.Use(func(next http.Handler) http.Handler { return next })
	s.App.Routes.RegisterPage(lyn.PageRoute{Component: "cards.Index", Pattern: "/cards", Layouts: []string{"cards.Layout"}})
	s.App.Routes.RegisterEndpoint(lyn.EndpointRoute{Name: "api.Cards", Method: "GET", Pattern: "/api/cards/{id}", Params: []lyn.ParamMeta{{Name: "id", Type: "int"}, {Name: "q", Type: "string", Optional: true}},
		Handle: func(ctx context.Context, _ map[string]string, _ url.Values, _ []byte) (any, error) {
			_, err := s.DB.QueryRows(ctx, "SELECT * FROM big LIMIT 2")
			return []int{1}, err
		}})
	conn, err := db.Connect("devcontractstub", "x", "shapes")
	if err != nil {
		t.Fatal(err)
	}
	s.DB = conn
	s.Migrator = db.NewMigrator(migrationsDB(t), "", db.Migration{Name: "001_a", UpSQL: "CREATE TABLE a (id INT)", DownSQL: "DROP TABLE a"})
	origStore := cache.Default()
	t.Cleanup(func() { cache.Use(origStore) })
	store := cache.NewMemoryStore()
	cache.Use(store)
	_ = store.Put(ctx, "cards", []byte("[1]"), time.Minute)
	origDriver := queue.Default.Driver()
	t.Cleanup(func() { queue.UseDriver(origDriver) })
	jobs := queue.NewMemoryDriver()
	queue.UseDriver(jobs)
	queue.Register("shape_counts", func(ctx context.Context, _ map[string]any) error {
		queue.ReportProgress(ctx, 50, "Half", map[string]any{"rows": 5})
		return nil
	})
	_ = jobs.Push(ctx, queue.Envelope{ID: "count", Queue: "default", Name: "shape_counts", Payload: json.RawMessage(`{"n":1}`), MaxTries: 1})

	ask("POST", "queue/work", map[string]any{})
	_ = jobs.Push(ctx, queue.Envelope{ID: "later", Queue: "default", Name: "shape_counts", Payload: json.RawMessage(`{"n":2}`), AvailableAt: time.Now().Add(time.Hour), UniqueKey: "k"})
	for _, id := range []string{"f1", "f2", "f3"} {
		_ = jobs.Fail(ctx, queue.Envelope{ID: id, Name: "shape_counts", Queue: "mail"}, errors.New("No paper"))
	}
	ask("GET", "queue", nil)
	ask("POST", "queue/retry", map[string]any{"id": "f1"})
	ask("POST", "queue/forget", map[string]any{"id": "f2"})
	ask("POST", "queue/retry", map[string]any{"all": true})
	ask("POST", "queue/forget", map[string]any{"all": true})
	ask("GET", "cache", nil)
	ask("POST", "cache/forget", map[string]any{"key": "cards"})
	ask("POST", "cache/flush", nil)
	ask("GET", "impersonation", nil)
	ask("POST", "impersonation/start", map[string]any{"id": "7"})
	ask("GET", "impersonation", nil)
	ask("POST", "impersonation/stop", nil)
	ask("POST", "env/reveal", map[string]any{"key": "LYN_SHAPES_NAME"})
	ask("GET", "db/tables", nil)
	s.DB = fnDB(t, "fnpostgres", func(q string, _ []driver.NamedValue) ([]string, [][]driver.Value, error) {
		if isTableList(q) {
			return []string{"name"}, [][]driver.Value{{"secret"}}, nil
		}
		return nil, nil, errors.New("permission denied for table secret")
	})
	ask("GET", "db/tables", nil)
	s.DB = conn
	ask("GET", "db/rows?table=big", nil)
	ask("POST", "db/query", map[string]any{"sql": "SELECT * FROM big"})
	ask("POST", "db/query", map[string]any{"sql": "DELETE FROM big", "allowWrite": true})
	ask("GET", "migrations", nil)
	ask("POST", "migrations/run", nil)
	ask("GET", "migrations", nil)
	ask("POST", "migrations/rollback", nil)
	ask("GET", "routes", nil)
	ask("GET", "services", nil)
	ask("GET", "middlewares", nil)
	write("ui/components/broken.lyng", fmt.Sprintf(head, "components")+"func Broken() lyn.Node {\n\treturn (<div>)\n}\n")
	ask("GET", "graph", nil)
	ask("GET", "diagnostics", nil)
	if err := os.Remove(filepath.Join(s.RootDir, "ui/components/broken.lyng")); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"/api/cards/5?q=1", "/nowhere"} {
		r := httptest.NewRequest("GET", target, nil)
		r.RemoteAddr = "127.0.0.1:5555"
		s.App.ServeHTTP(httptest.NewRecorder(), r)
	}
	ask("GET", "overview", nil)
	ask("GET", "profiler", nil)
	ask("POST", "profiler/clear", nil)
	ask("GET", "ui/catalog", nil)
	ask("POST", "ui/add", map[string]any{"name": "Modal"})
	ask("POST", "ui/crud", map[string]any{"model": "Task", "fields": "name:string"})
	bundle := ask("POST", "ui/export", map[string]any{"file": "ui/components/card.lyng"})["bundle"].(map[string]any)
	if got := string(mustJSON(t, []any{bundle["name"], bundle["license"], bundle["tags"], bundle["components"], bundle["requires"]})); got != `["Card","MIT",["lyn-ui"],["Card"],["Badge"]]` {
		t.Errorf("the bundle says %s", got)
	}
	bundle["name"] = "BigCard"
	ask("POST", "ui/install", map[string]any{"bundle": string(mustJSON(t, bundle))})

	const sha = "0123456789abcdef0123456789abcdef01234567"
	ui.RemoteFetcher = func(u string) (int, []byte, error) {
		switch {
		case strings.HasPrefix(u, "https://api.github.com/"):
			return 200, []byte(`{"sha":"` + sha + `"}`), nil
		case strings.HasSuffix(u, "/registry.json"):
			return 200, []byte(`{"components":[{"name":"Pill","version":"1.1.0","category":"Display","author":"Ada","website":"https://ada.example","contributedAt":"2026-12-10","description":"A pill","tags":["pill"],"file":"c/Pill.lyng","demo":"c/Demo.lyng","docs":"c/README.md","faq":"c/FAQ.md","image":"c/pill.png"}]}`), nil
		case strings.HasSuffix(u, "/c/Pill.lyng"):
			return 200, []byte("package x\n\nimport \"github.com/lynjsx/lyn-go/lyn\"\n\nfunc Pill() lyn.Node {\n\treturn (<i>pill</i>)\n}\n"), nil
		case strings.HasSuffix(u, "/c/card.lyn-ui.json"):
			return 200, mustJSON(t, bundle), nil
		}
		return 404, nil, nil
	}
	ui.ResetRemote()
	t.Cleanup(func() { ui.RemoteFetcher = nil; ui.ResetRemote() })
	ask("GET", "ui/remote?repo=acme/kit&branch=main", nil)
	ask("GET", "ui/remote/preview?repo=acme/kit&file=c/Pill.lyng", nil)
	ask("GET", "ui/remote/preview?repo=acme/kit&file=c/card.lyn-ui.json", nil)
	ask("POST", "ui/remote/install", map[string]any{"repo": "acme/kit", "file": "c/Pill.lyng", "commit": sha})

	// Activity
	registerTestTasks(useSchedule(t))
	t.Setenv("LYN_TEST_NOTES", t.TempDir())
	t.Cleanup(activity.ForTest(s.cacheDir()))
	live.Default.Reset()
	t.Cleanup(live.Default.Reset)
	live.Channel("orders:{id}", func(*http.Request, map[string]string) bool { return true })
	ask("POST", "live/send", map[string]any{"channel": "orders:7", "payload": `{"n":1}`})
	ask("GET", "live", nil)
	live.UseTransport(live.NewDatabaseTransport(nil)) // (no database)
	ask("GET", "live", nil)
	for _, id := range []string{"0:notes", "1:fails"} {
		ask("POST", "schedules/run", map[string]any{"id": id})
	}
	ask("GET", "schedules", nil)
	oldMailer := mail.Default()
	t.Cleanup(func() { mail.Use(oldMailer) })
	mail.Use(mail.NewMemoryMailer())
	message := mail.New().AddTo("ann@example.com")
	message.From, message.ReplyTo, message.Text, message.HTML, message.Headers = "shop@example.com", "desk@example.com", "Hi", "<p>Hi</p>", map[string]string{"X-Order": "7"}
	message.CC, message.BCC = []string{"bob@example.com"}, []string{"cy@example.com"}
	message.AttachData("a.txt", "text/plain", []byte("x"))
	if err := message.Send(ctx); err != nil {
		t.Fatal(err)
	}
	mails := ask("GET", "mail", nil)["messages"].([]any)
	ask("GET", "mail/message?id="+mails[0].(map[string]any)["id"].(string), nil)
	ask("POST", "mail/clear", nil)
	flows := useWorkflows(t, workflow.NewMemoryJournal())
	workflow.RegisterOn(flows, "onboarding", func(run *workflow.Run, _ any) error { return run.Sleep("a day", 24*time.Hour) })
	if _, err := flows.Start(ctx, "onboarding", map[string]any{"user": 7}); err != nil {
		t.Fatal(err)
	}
	runs := ask("GET", "workflows", nil)["runs"].([]any)
	ask("GET", "workflows/run?id="+runs[0].(map[string]any)["id"].(string), nil)
	trace.ClearRecent()
	parent, root := trace.Start(ctx, "GET /cards", trace.Attr("http.status", 200))
	_, child := trace.Start(parent, "SELECT")
	child.RecordError(errors.New("locked"))
	child.End()
	root.End()
	traces := ask("GET", "traces", nil)["traces"].([]any)
	ask("GET", "traces/trace?id="+traces[0].(map[string]any)["id"].(string), nil)
	ask("POST", "traces/clear", nil)
	ask("GET", "db/connections", nil)

	// The Admin Console
	app := lyn.NewApp()
	app.Routes, app.Server = lyn.NewRouteTable(), lyn.NewServerRegistry()
	app.Routes.RegisterEndpoint(lyn.EndpointRoute{Name: "api.Orders", Method: http.MethodGet, Pattern: "/api/orders/{shop}", Params: []lyn.ParamMeta{{Name: "shop", Type: "string"}, {Name: "status", Type: "string"}},
		Admin: &lyn.AdminMeta{Group: "Orders", Type: lyn.AdminTable, Fields: map[string]lyn.AdminField{"status": {Options: []lyn.AdminOption{{Value: "open", Label: "Open"}}}}}})
	mgr := auth.NewManager(auth.NewMemoryUserProvider(&auth.User{ID: "7", Name: "Ada", Email: "ada@example.com", Role: "admin"}))
	mgr.Sessions = auth.NewSessionStore()
	a := openConsole(t, AdminOptions{Auth: mgr}, app)
	lyn.AdminRegister("rebuild", func() string { return "" }, lyn.AdminMeta{Group: "Orders", Confirm: "Sure?", Danger: true})
	lyn.AdminGroup("Orders", "cart", 3, "What was sold")
	console := func(method, address string, body any) map[string]any {
		t.Helper()
		code, m, w := adminCall(t, a, method, address, body)
		if code != http.StatusOK {
			t.Fatalf("%s = %d %s", address, code, w.Body.String())
		}
		checkShape(t, address, w, seen)
		pages.keep(pages.Admin, method, address, w)
		action, _, _ := strings.Cut(address, "?")
		asked[action] = true
		return m
	}
	console("GET", "schema", nil)
	console("GET", "docs", nil)
	signedIn, _ := r2Console(t, AdminOptions{}, &auth.User{ID: "1", Name: "Ada", Email: "ada@example.com", Role: "admin"})
	w := r2Do(signedIn, mkAdminReq(http.MethodGet, signedIn.Prefix()+"/api/schema", nil, true), r2Login(t, signedIn, "ada@example.com"))
	if w.Code != http.StatusOK {
		t.Fatalf("schema = %d %s", w.Code, w.Body.String())
	}
	checkShape(t, "schema", w, seen)
	if err := os.WriteFile(filepath.Join(a.RootDir, "guarded.lyng"), []byte(fmt.Sprintf(head, "guarded")+"func Guarded() lyn.Node {\n\treturn (<p permission=\"orders.view\">hi</p>)\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	console("POST", "rbac/permissions", map[string]any{"key": "orders.print", "label": "Print"})
	role := console("POST", "rbac/roles", map[string]any{"name": "Editors", "permissions": []string{"orders.print"}})["role"].(map[string]any)["id"]
	group := console("POST", "rbac/groups", map[string]any{"name": "Desk", "roleIds": []any{role}, "memberIds": []string{"7"}})["group"].(map[string]any)["id"]
	console("GET", "rbac", nil)
	console("GET", "rbac/inspect?userId=7&check=orders.print", nil)
	console("DELETE", "rbac/groups", map[string]any{"id": group})
	console("DELETE", "rbac/roles", map[string]any{"id": role})
	console("DELETE", "rbac/permissions", map[string]any{"key": "orders.print"})

	t.Run("every view of the pages opens", func(t *testing.T) { openEveryView(t, pages) })

	for action, of := range contractShapes(t) {
		if !asked[action] {
			t.Errorf("%s was never asked", action)
			continue
		}
		for _, field := range fieldsOf(of, action) {
			if why := neverInLynGo[field]; seen[field] == (why != "") {
				t.Errorf("%s is documented; in an answer: %v %s", field, seen[field], why)
			}
		}
	}
}

// The statuses the contract gives what can't be done, each with a reason that names the field where one is wrong.
func TestDocumentedErrors(t *testing.T) {
	s := contractStudio(t)
	conn, err := db.Connect("devcontractstub", "x", "errors")
	if err != nil {
		t.Fatal(err)
	}
	s.DB = conn
	orig := queue.Default.Driver()
	queue.UseDriver(queue.NewMemoryDriver())
	t.Cleanup(func() { queue.UseDriver(orig) })
	for _, c := range []struct {
		action, body string
		status       int
		says         string
	}{
		{"impersonation/start", `{}`, 400, ""}, {"impersonation/start", `{"id":999}`, 404, "not found"}, {"impersonation/start", `{"id":[]}`, 422, `"id" must be a number or text, not array`},
		{"env/reveal", `{"key":"NOT_THERE"}`, 404, ""}, {"env/reveal", `{"key":["a"]}`, 422, `"key" must be text, not array`},
		{"db/rows?table=nope", "", 404, ""}, {"db/query", `{"sql":" "}`, 400, ""}, {"db/query", `{"sql":"DELETE FROM users"}`, 403, "Not run, because"},
		{"db/query", `{"sql":"DELETE FROM users","allowWrite":"yes"}`, 422, `"allowWrite" must be true or false, not string`},
		{"queue/retry", `{}`, 400, ""}, {"queue/retry", `{"id":99999}`, 404, ""}, {"queue/retry", `{"id":{}}`, 422, "id"}, {"queue/forget", `{}`, 400, ""}, {"queue/forget", `{"id":99999}`, 404, "99999"},
		{"queue/work", `{"maxJobs":"many"}`, 422, `"maxJobs" must be a number, not string`}, {"cache/forget", `{}`, 422, ""}, {"ui/remote/preview", "", 400, ""},
		{"ui/remote/install", `{}`, 400, ""}, {"ui/remote/install", `{"file":"x.lyng","commit":"main"}`, 422, "commit"}, {"ui/add", `{}`, 400, ""}, {"ui/crud", `{}`, 400, ""},
		{"ui/export", `{"file":"../x.lyng"}`, 400, ""}, {"ui/export", `{"file":"ui/none.lyng"}`, 404, ""}, {"ui/install", `{}`, 400, ""}, {"nothing", "", 404, ""},
		{"ui/add", `[]`, 400, "Send a JSON object"}, {"ui/add", `null`, 400, "Send a JSON object"}, {"ui/add", `{"name":`, 400, "Send a JSON object"}, {"ui/add", ` "x"`, 400, "Send a JSON object"},
	} {
		method := "POST"
		if c.body == "" {
			method = "GET"
		}
		code, m, _ := callStudio(t, s, method, c.action, c.body, nil)
		if msg, _ := m["error"].(string); code != c.status || msg == "" || !strings.Contains(msg, c.says) {
			t.Errorf("%s %s = %d %v, want %d %s", c.action, c.body, code, m, c.status, c.says)
		}
	}
	s.DB = nil
	for action, body := range map[string]string{"db/rows?table=users": "", "db/query": `{"sql":"SELECT 1"}`, "migrations/run": "{}", "migrations/rollback": "{}"} {
		if code, m, _ := callStudio(t, s, "POST", action, body, nil); code != 400 {
			t.Errorf("%s without a database = %d %v", action, code, m)
		}
	}

	a := openConsole(t, AdminOptions{}, nil)
	for _, c := range []struct {
		method, action string
		body           any
		status         int
	}{
		{"POST", "rbac/permissions", map[string]any{}, 422}, {"DELETE", "rbac/permissions", map[string]any{}, 400}, {"POST", "rbac/roles", map[string]any{"name": "x", "permissions": "all"}, 422},
		{"DELETE", "rbac/roles", map[string]any{}, 400}, {"POST", "rbac/roles", map[string]any{"id": 12345, "name": "x"}, 422}, {"DELETE", "rbac/groups", map[string]any{}, 400},
		{"POST", "rbac/groups", map[string]any{"name": ""}, 422}, {"POST", "rbac/groups", []int{1}, 400}, {"GET", "rbac/inspect", nil, 400}, {"GET", "rbac/inspect?userId=999", nil, 404},
		{"POST", "rbac/roles", nil, 422}, {"POST", "login", map[string]any{}, 422}, {"POST", "login", []int{1}, 400}, {"POST", "login", map[string]any{"email": 7}, 422}, {"POST", "dev-login", map[string]any{}, 422},
		{"POST", "dev-login", map[string]any{"id": true}, 422}, {"POST", "invoke", map[string]any{"id": "x", "args": 5}, 422}, {"POST", "invoke", map[string]any{"id": " "}, 400}, {"POST", "invoke", map[string]any{"id": "nope"}, 404}, {"POST", "nothing", map[string]any{}, 404},
	} {
		code, m, _ := adminCall(t, a, c.method, c.action, c.body)
		if msg, _ := m["error"].(string); code != c.status || m["ok"] != false || msg == "" {
			t.Errorf("%s %s %v = %d %v, want %d", c.method, c.action, c.body, code, m, c.status)
		}
	}
}
