package dev

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/internal/activity"
	"github.com/lynjsx/lyn-go/src/cache"
	"github.com/lynjsx/lyn-go/src/db"
	"github.com/lynjsx/lyn-go/src/live"
	"github.com/lynjsx/lyn-go/src/mail"
	"github.com/lynjsx/lyn-go/src/queue"
	"github.com/lynjsx/lyn-go/src/trace"
	"github.com/lynjsx/lyn-go/src/workflow"
)

func liveStudio(t *testing.T) *Studio {
	t.Helper()
	live.Default.Reset()
	t.Cleanup(live.Default.Reset)
	return contractStudio(t)
}

func sendEvent(t *testing.T, s *Studio, channel, payload string) (int, map[string]any) {
	t.Helper()
	code, m, _ := callStudio(t, s, "POST", "live/send", string(mustJSON(t, map[string]any{"channel": channel, "payload": payload})), nil)
	return code, m
}

func newestEvent(t *testing.T, s *Studio) map[string]any {
	t.Helper()
	_, m, _ := callStudio(t, s, "GET", "live", "", nil)
	return m["events"].([]any)[0].(map[string]any)
}

func anybody(*http.Request, map[string]string) bool { return true }

func TestStudioLiveChannelsAndEvents(t *testing.T) {
	s := liveStudio(t)
	live.Channel("orders", anybody)
	live.Channel("orders:{id}", anybody)
	for i := 1; i <= 60; i++ {
		name, event := "orders", "change"
		if i%2 == 0 {
			name = fmt.Sprintf("job:%d", i%4)
		}
		if i == 60 {
			event = "finished"
		}
		if _, err := live.Publish(context.Background(), name, map[string]any{"n": i}, event); err != nil {
			t.Fatal(err)
		}
	}
	_, m, _ := callStudio(t, s, "GET", "live", "", nil)
	if m["transport"] != "memory" || m["scope"] != "process" || m["history"] != "all" || m["payloads"] != true || m["error"] != nil {
		t.Errorf("live = %v", m)
	}
	if got := string(mustJSON(t, m["channels"])); got != `[{"name":"orders","pattern":false,"subscribers":0},{"name":"orders:{id}","pattern":true,"subscribers":0},{"name":"job:0","pattern":false,"subscribers":0},{"name":"job:2","pattern":false,"subscribers":0}]` {
		t.Errorf("channels %s", got)
	}
	events := m["events"].([]any)
	first, last := events[0].(map[string]any), events[len(events)-1].(map[string]any)
	if len(events) != 50 || first["channel"] != "job:0" || first["event"] != "finished" || first["payload"] != `{"n":60}` || last["payload"] != `{"n":11}` {
		t.Errorf("%d events, %v to %v", len(events), first, last)
	}
	if at := first["createdAt"].(float64); math.Abs(at-float64(time.Now().Unix())) > 60 {
		t.Errorf("createdAt %v isn't in seconds", at)
	}
}

func TestStudioShowsPayloadsAsTheyWereSent(t *testing.T) {
	s := liveStudio(t)
	for _, payload := range []string{`{"n":9007199254740993}`, `"</script><img src=x>"`, `"a\u0000b"`, `{"b":1,"a":2,"10":3}`, `{}`, `[]`, `"😀 ünï"`, `"line\nbreak"`, `null`, `false`, `0`, `1.50`, `{"a":{}}`, `"&"`} {
		if code, m := sendEvent(t, s, "any", payload); code != 200 {
			t.Fatalf("%s = %d %v", payload, code, m)
		}
		if got := newestEvent(t, s)["payload"]; got != payload {
			t.Errorf("%s came back as %v", payload, got)
		}
	}
	// Stores that keep it with Go's escapes for HTML
	for raw, want := range map[string]string{`"\u003cb\u003e \u0026"`: `"<b> &"`, `"\\u003c"`: `"\\u003c"`, `"\\\u003c"`: `"\\<"`, `"\u0000"`: `"\u0000"`} {
		if got := jsonText(raw); got != want {
			t.Errorf("%s is shown as %s, not %s", raw, got, want)
		}
	}
	for _, none := range []string{"", "  ", "\n"} {
		if code, _ := sendEvent(t, s, "any", none); code != 200 || newestEvent(t, s)["payload"] != "null" {
			t.Errorf("without a payload (%q): %d %v", none, code, newestEvent(t, s))
		}
	}
	// A character on the border of the first 8 KiB isn't cut in half
	_, _ = live.Publish(context.Background(), "any", strings.Repeat("x", 8190)+"😀"+strings.Repeat("y", 1000))
	if got := newestEvent(t, s)["payload"]; got != `"`+strings.Repeat("x", 8190)+"…" {
		t.Errorf("9 KiB: %d bytes ending in %q", len(got.(string)), got.(string)[8180:])
	}
	_, _ = live.Publish(context.Background(), "any", strings.Repeat("x", 8190))
	if got := newestEvent(t, s)["payload"].(string); len(got) != 8192 {
		t.Errorf("exactly 8 KiB: %d bytes", len(got))
	}
}

func TestStudioSendsEvents(t *testing.T) {
	s := liveStudio(t)
	live.Channel("orders", func(*http.Request, map[string]string) bool { return false })
	live.Channel("orders:{id}", anybody)
	for channel, registered := range map[string]bool{"orders": true, " orders:7 ": true, "ordrs": false} {
		if code, m := sendEvent(t, s, channel, `{"id":1}`); code != 200 || m["ok"] != true || m["registered"] != registered {
			t.Errorf("%s = %d %v", channel, code, m)
		}
	}
	kept := live.NewMemoryTransport()
	live.UseTransport(kept)
	sendEvent(t, s, "orders", "")
	before, _, _ := kept.RecentEvents(context.Background(), 100)
	refused := func(channel, payload, why string, status int) {
		t.Helper()
		if code, m := sendEvent(t, s, channel, payload); code != status || m["error"] != why {
			t.Errorf("%.40q with %.40q = %d %v, not %d %s", channel, payload, code, m, status, why)
		}
	}
	refused("", `1`, "A channel is required", 400)
	refused("  ", `1`, "A channel is required", 400)
	refused("orders:{id}", ``, `"orders:{id}" stands for many channels: write the name of one`, 422)
	for _, bad := range []string{`{oops`, `{"a":1`, `'a'`, `undefined`, `{"a":1}x`, "\x00", " \x00 ", `1e400`, `{"a":[-1e999]}`, "\u00a0", strings.Repeat("[", 1001) + strings.Repeat("]", 1001)} {
		refused("orders", bad, `"payload" isn't valid JSON`, 422)
	}
	for _, name := range []string{"a\x00b", "a\nb", strings.Repeat("c", 5000)} {
		if code, m := sendEvent(t, s, name, ``); code != 422 || m["error"] == "" {
			t.Errorf("%.40q = %d %v", name, code, m)
		}
	}
	for _, body := range []string{`{"channel":["a"]}`, `{"channel":{}}`, `{"channel":true}`, `{"channel":"orders","payload":{"a":1}}`, `{"channel":"orders","payload":[1]}`} {
		if code, m, _ := callStudio(t, s, "POST", "live/send", body, nil); code != 422 || !strings.Contains(fmt.Sprint(m["error"]), "must be text") {
			t.Errorf("%s = %d %v", body, code, m)
		}
	}
	// 64 KiB, and one byte more: also when the longer one isn't JSON (it isn't even read then)
	most := `"` + strings.Repeat("x", 65534) + `"`
	refused("orders", most+" ", `"payload" is longer than 64 KiB`, 422)
	refused("orders", strings.Repeat("{", 65537), `"payload" is longer than 64 KiB`, 422)
	after, _, _ := kept.RecentEvents(context.Background(), 100)
	if len(after) != len(before) {
		t.Errorf("%d events, after %d: a refused one was sent", len(after), len(before))
	}
	if code, m := sendEvent(t, s, "orders", most); code != 200 || m["registered"] != true {
		t.Errorf("64 KiB = %d %v", code, m)
	}
	if code, m := sendEvent(t, s, "orders", strings.Repeat("[", 1000)+strings.Repeat("]", 1000)); code != 200 {
		t.Errorf("1,000 levels = %d %v", code, m)
	}
}

// failingTransport can't list its events, and says why it fails with the address it was given.
type failingTransport struct{ *live.MemoryTransport }

func (failingTransport) Publish(context.Context, string, string, any) (int64, error) {
	return 0, errors.New("redis://app:" + theSecret + "@cache.internal said no")
}

func noSecret(t *testing.T, what, text string) {
	t.Helper()
	for _, part := range []string{"S3cr", "et@1", "et%40", "%2Fet"} {
		if strings.Contains(text, part) {
			t.Errorf("%s: a part of the password is in %s", what, text)
		}
	}
}

func TestStudioLiveWithAStoreThatIsDown(t *testing.T) {
	s := liveStudio(t)
	live.Channel("orders", anybody)
	for _, addr := range []string{"redis://app:" + theSecret + "@127.0.0.1:1/0", "app:" + theSecret + "@127.0.0.1:1", "redis://app:" + url.QueryEscape(theSecret) + "@127.0.0.1:1"} {
		live.UseTransport(live.NewRedisTransport(addr, theSecret, 0, "", 0, 0))
		code, m, w := callStudio(t, s, "GET", "live", "", nil)
		if msg, _ := m["error"].(string); code != 200 || m["events"] != nil || msg == "" || m["transport"] != "redis" || m["scope"] != "shared" {
			t.Errorf("live = %d %s", code, w.Body.String())
		}
		if ch := m["channels"].([]any); len(ch) != 1 || ch[0].(map[string]any)["name"] != "orders" {
			t.Errorf("the registered channels are there all the same: %v", ch)
		}
		sent, _, sw := callStudio(t, s, "POST", "live/send", `{"channel":"orders"}`, nil)
		if sent != 500 {
			t.Errorf("sent = %d %s", sent, sw.Body.String())
		}
		noSecret(t, "live", w.Body.String()+sw.Body.String())
	}
	live.UseTransport(failingTransport{live.NewMemoryTransport()})
	if code, m := sendEvent(t, s, "orders", ""); code != 500 || m["error"] != "redis://••••••••@cache.internal said no" {
		t.Errorf("a transport that fails = %d %v", code, m)
	}
	if _, m, _ := callStudio(t, s, "GET", "live", "", nil); m["transport"] != "failingTransport" || m["scope"] != "process" {
		t.Errorf("the app's own transport: %v", m)
	}
}

// ------------------------------------------------------------------------------------------------------ Sent Mail

func mailStudio(t *testing.T) *Studio {
	t.Helper()
	s := contractStudio(t)
	t.Cleanup(activity.ForTest(s.cacheDir()))
	activity.New(s.cacheDir()).Renew()
	old := mail.Default()
	t.Cleanup(func() { mail.Use(old) })
	mail.Use(mail.NewMemoryMailer())
	return s
}

type mailerFunc func(context.Context, mail.Message) error

func (f mailerFunc) Send(ctx context.Context, m mail.Message) error { return f(ctx, m) }

func TestStudioSentMail(t *testing.T) {
	s := mailStudio(t)
	m := mail.New().AddTo("ann@example.com", "bob@example.com")
	m.From, m.CC, m.BCC, m.ReplyTo = "Shop <shop@example.com>", []string{"cy@example.com"}, []string{"di@example.com"}, "desk@example.com"
	m.Subject, m.Text, m.HTML = "Your </script> order", "On its way", `<h1>Hi</h1>`+strings.Repeat("ö", 150<<10)
	m.Headers = map[string]string{"X-Order": "7"}
	m.AttachData("invoice.pdf", "application/pdf", []byte("%PDF secret content"))
	if err := m.Send(context.Background()); err != nil {
		t.Fatal(err)
	}
	mail.Use(mailerFunc(func(context.Context, mail.Message) error {
		return errors.New("smtp://app:" + theSecret + "@mail.example.com doesn't answer")
	}))
	if err := mail.New().AddTo("eve@example.com").Send(context.Background()); err == nil {
		t.Fatal("the app doesn't hear that it failed")
	}
	_, list, w := callStudio(t, s, "GET", "mail", "", nil)
	noSecret(t, "mail", w.Body.String())
	messages := list["messages"].([]any)
	if list["scope"] != "shared" || len(messages) != 2 {
		t.Fatalf("mail = %s", w.Body.String())
	}
	failed, logged := messages[0].(map[string]any), messages[1].(map[string]any)
	if failed["status"] != "failed" || failed["error"] != "smtp://••••••••@mail.example.com doesn't answer" || failed["transport"] != "mailerFunc" || failed["subject"] != "" {
		t.Errorf("the one that failed: %v", failed)
	}
	if logged["status"] != "logged" || logged["error"] != nil || logged["transport"] != "memory" || logged["recipients"] != 4.0 || len(logged["to"].([]any)) != 2 {
		t.Errorf("the first: %v", logged)
	}
	if _, there := logged["html"]; there {
		t.Error("the list has the whole mails")
	}
	_, one, w := callStudio(t, s, "GET", "mail/message?id="+url.QueryEscape(logged["id"].(string)), "", nil)
	if html := one["html"].(string); one["cut"] != true || !strings.HasPrefix(html, "<h1>Hi</h1>ö") || len(html) > 256<<10+3 || one["text"] != "On its way" || one["from"] != "Shop <shop@example.com>" {
		t.Errorf("the mail: %.300s", w.Body.String())
	}
	if got := string(mustJSON(t, []any{one["headers"], one["attachments"], one["replyTo"], one["bcc"]})); got != `[[{"name":"X-Order","value":"7"}],[{"bytes":19,"name":"invoice.pdf","type":"application/pdf"}],"desk@example.com",["di@example.com"]]` {
		t.Errorf("the rest of it: %s", got)
	}
	if strings.Contains(w.Body.String(), "secret content") {
		t.Error("an attachment's content is shown")
	}
	for id, want := range map[string]int{"": 400, "x": 404, "../../.env": 404, "../studio/on": 404, url.QueryEscape("\x00"): 404} {
		if code, m, _ := callStudio(t, s, "GET", "mail/message?id="+id, "", nil); code != want || m["error"] == "" {
			t.Errorf("id %q = %d %v", id, code, m)
		}
	}
	// Another server of the project, or this one started again, has them too
	again := NewStudio(s.RootDir, s.App)
	if _, m, _ := callStudio(t, again, "GET", "mail", "", nil); len(m["messages"].([]any)) != 2 {
		t.Errorf("after a restart: %v", m)
	}
	if code, m, _ := callStudio(t, s, "POST", "mail/clear", "", nil); code != 200 || m["ok"] != true {
		t.Errorf("clear = %d %v", code, m)
	}
	if _, m, _ := callStudio(t, s, "GET", "mail", "", nil); len(m["messages"].([]any)) != 0 {
		t.Errorf("after clearing: %v", m)
	}
	if code, m, _ := callStudio(t, s, "GET", "mail/message?id="+logged["id"].(string), "", nil); code != 404 || m["error"] != "This mail is no longer kept" {
		t.Errorf("a mail that is gone = %d %v", code, m)
	}
}

func TestStudioHasNoMailInProduction(t *testing.T) {
	s := mailStudio(t)
	s.Guard = func(*http.Request) bool { return true }
	t.Setenv("LYN_ENV", "production")
	if err := mail.New().AddTo("ann@example.com").Send(context.Background()); err != nil {
		t.Fatal(err)
	}
	for method, action := range map[string]string{"GET": "mail", "POST": "mail/clear"} {
		if code, _, _ := callStudio(t, s, method, action, "", nil); code != 404 {
			t.Errorf("%s = %d", action, code)
		}
	}
	_, m, _ := callStudio(t, s, "GET", "overview", "", nil)
	if f := fmt.Sprint(m["features"]); strings.Contains(f, "activity.mail") || !strings.Contains(f, "activity.live") {
		t.Errorf("features %s", f)
	}
	t.Setenv("LYN_ENV", "")
	if _, m, _ := callStudio(t, s, "GET", "mail", "", nil); len(m["messages"].([]any)) != 0 {
		t.Errorf("a mail of production was kept: %v", m)
	}
}

// ------------------------------------------------------------------------------------------------------ Workflows

func useWorkflows(t *testing.T, store workflow.JournalStore) *workflow.Engine {
	t.Helper()
	old := workflow.Default
	t.Cleanup(func() { workflow.Default = old })
	workflow.Default = workflow.NewEngine(store)
	return workflow.Default
}

func TestStudioWorkflows(t *testing.T) {
	s := contractStudio(t)
	e := useWorkflows(t, workflow.NewMemoryJournal())
	ctx := context.Background()
	step := func(run *workflow.Run, name string, v any) error {
		_, err := workflow.Step(run, name, func(context.Context) (any, error) { return v, nil })
		return err
	}
	workflow.RegisterOn(e, "onboarding", func(run *workflow.Run, _ any) error {
		if err := step(run, "greet", map[string]any{"sent": true}); err != nil {
			return err
		}
		return run.Sleep("two-days", 48*time.Hour)
	})
	workflow.RegisterOn(e, "shipping", func(run *workflow.Run, _ any) error {
		_, err := workflow.AwaitEvent[string](run, "parcel.sent")
		return err
	})
	workflow.RegisterOn(e, "invoice", func(*workflow.Run, any) error {
		return errors.New("postgres://app:" + theSecret + "@db.internal said no")
	})
	workflow.RegisterOn(e, "long", func(run *workflow.Run, _ any) error {
		for i := range 250 {
			if err := step(run, fmt.Sprintf("s%03d", i), i); err != nil {
				return err
			}
		}
		_, err := workflow.AwaitEvent[string](run, "zz.last")
		return err
	})
	ids := map[string]string{}
	for _, name := range []string{"onboarding", "shipping", "invoice", "long"} {
		st, _ := e.Start(ctx, name, json.RawMessage(`{"user":9007199254740993}`))
		if st == nil {
			t.Fatalf("%s didn't start", name)
		}
		ids[name] = st.ID
	}
	_, m, w := callStudio(t, s, "GET", "workflows", "", nil)
	noSecret(t, "workflows", w.Body.String())
	runs := map[string]map[string]any{}
	for _, r := range m["runs"].([]any) {
		runs[r.(map[string]any)["name"].(string)] = r.(map[string]any)
	}
	if m["scope"] != "process" || len(runs) != 4 {
		t.Fatalf("workflows = %s", w.Body.String())
	}
	if r := runs["onboarding"]; r["status"] != "sleeping" || r["step"] != "two-days" || math.Abs(r["wakeAt"].(float64)-float64(time.Now().Add(48*time.Hour).Unix())) > 60 || r["attempts"] != nil {
		t.Errorf("a sleeping run: %v", r)
	}
	if r := runs["shipping"]; r["status"] != "waiting" || r["step"] != "parcel.sent" || r["wakeAt"] != nil {
		t.Errorf("a waiting run: %v", r)
	}
	if r := runs["invoice"]; r["status"] != "failed" || r["error"] != "postgres://••••••••@db.internal said no" || r["createdAt"] == nil {
		t.Errorf("a failed run: %v", r)
	}
	_, one, w := callStudio(t, s, "GET", "workflows/run?id="+ids["onboarding"], "", nil)
	if one["input"] != `{"user":9007199254740993}` || one["ordered"] != false || one["cut"] != false {
		t.Errorf("a run: %s", w.Body.String())
	}
	if got := string(mustJSON(t, one["steps"])); got != `[{"attempts":null,"durationMs":null,"error":null,"kind":"step","name":"greet","result":"{\"sent\":true}","status":"completed"},{"attempts":null,"durationMs":null,"error":null,"kind":"sleep","name":"two-days","result":null,"status":"waiting"}]` {
		t.Errorf("its steps: %s", got)
	}
	_, one, _ = callStudio(t, s, "GET", "workflows/run?id="+ids["long"], "", nil)
	steps := one["steps"].([]any)
	if last := steps[len(steps)-1].(map[string]any); len(steps) != 200 || one["cut"] != true || last["name"] != "zz.last" || last["kind"] != "event" || last["status"] != "waiting" {
		t.Errorf("%d steps, cut %v, the last %v", len(steps), one["cut"], last)
	}
	// The event that came, and the sleep that is over
	if _, err := e.Signal(ctx, ids["shipping"], "parcel.sent", "DHL"); err != nil {
		t.Fatal(err)
	}
	_, one, _ = callStudio(t, s, "GET", "workflows/run?id="+ids["shipping"], "", nil)
	if first := one["steps"].([]any)[0].(map[string]any); one["status"] != "completed" || first["status"] != "completed" || first["result"] != `"DHL"` {
		t.Errorf("after the event: %v", one)
	}
	for id, want := range map[string]int{"": 400, "x": 404, "%00": 404, "../../.env": 404} {
		if code, m, _ := callStudio(t, s, "GET", "workflows/run?id="+id, "", nil); code != want || want == 404 && m["error"] != "No workflow run has this id" {
			t.Errorf("id %q = %d %v", id, code, m)
		}
	}
}

func TestStudioSleepsThatAreOver(t *testing.T) {
	past := time.Now().Add(-time.Hour).UTC()
	at, _ := json.Marshal(past)
	steps, cut := shownSteps(workflow.RunState{Status: workflow.StatusCompleted, Journal: map[string]json.RawMessage{"sleep:nap": at, "sleep:not a time": json.RawMessage(`"x"`)}})
	if cut || len(steps) != 2 || steps[0]["name"] != "nap" || steps[0]["status"] != "completed" || steps[0]["kind"] != "sleep" || steps[1]["kind"] != "step" {
		t.Errorf("steps %v", steps)
	}
	if got := sleepingAt(workflow.RunState{Status: workflow.StatusSleeping, WakeAt: &past}); got != "" {
		t.Errorf("a sleep that isn't in the journal: %q", got)
	}
}

// readsOnly: a SELECT, or what every connection to SQLite starts with.
func readsOnly(q string) bool {
	return strings.HasPrefix(strings.TrimSpace(q), "SELECT") || strings.HasPrefix(q, "PRAGMA ")
}

func TestStudioWorkflowsInADatabase(t *testing.T) {
	s := contractStudio(t)
	var asked []string
	fails := false
	conn := fnDB(t, "fnsqlite", func(q string, _ []driver.NamedValue) ([]string, [][]driver.Value, error) {
		asked = append(asked, q)
		if isTableList(q) {
			return []string{"name"}, nil, nil
		}
		if fails {
			return nil, nil, errors.New("sqlite: password=" + theSecret + " is wrong")
		}
		return nil, nil, errors.New("no such table: _lyn_workflow_runs")
	})
	useWorkflows(t, workflow.NewDatabaseJournal(conn))
	if _, m, w := callStudio(t, s, "GET", "workflows", "", nil); m["scope"] != "shared" || len(m["runs"].([]any)) != 0 {
		t.Errorf("no table yet = %s", w.Body.String())
	}
	if code, m, _ := callStudio(t, s, "GET", "workflows/run?id=1", "", nil); code != 404 {
		t.Errorf("a run without a table = %d %v", code, m)
	}
	for _, q := range asked {
		if !readsOnly(q) {
			t.Errorf("looking wrote: %s", q)
		}
	}
	broken := fnDB(t, "fnpostgres", func(string, []driver.NamedValue) ([]string, [][]driver.Value, error) {
		return nil, nil, errors.New("password=" + theSecret + " is wrong")
	})
	useWorkflows(t, workflow.NewDatabaseJournal(broken))
	for _, action := range []string{"workflows", "workflows/run?id=1"} {
		if code, m, _ := callStudio(t, s, "GET", action, "", nil); code != 500 || m["error"] != "password=•••••••• is wrong" {
			t.Errorf("%s on a database that is down = %d %v", action, code, m)
		}
	}
}

// --------------------------------------------------------------------------------------------------------- Traces

func traceList(t *testing.T, s *Studio) []any {
	t.Helper()
	_, m, _ := callStudio(t, s, "GET", "traces", "", nil)
	if m["scope"] != "process" {
		t.Errorf("scope %v", m["scope"])
	}
	return m["traces"].([]any)
}

func TestStudioTraces(t *testing.T) {
	s := contractStudio(t)
	trace.ClearRecent()
	t.Cleanup(trace.ClearRecent)
	ctx, root := trace.Start(context.Background(), "GET /orders?token=abcdef", trace.Attr("http.route", "/orders"), trace.Attr("http.status", 500), trace.Attr("big", int64(9007199254740993)),
		trace.Attr("api_key", theSecret), trace.Attr("cache.key", "cards"), trace.Attr("list", []any{1, "a"}), trace.Attr("why", errors.New("password="+theSecret)), trace.Attr("odd", func() {}),
		trace.Attr("none", nil), trace.Attr("dsn", "redis://app:"+theSecret+"@cache"), trace.Attr("least", int64(math.MinInt64)), trace.Attr("ratio", math.NaN()))
	_, child := trace.Start(ctx, "SELECT")
	child.SetKind("client")
	child.RecordError(errors.New("locked"))
	child.End()
	_, quiet := trace.Start(trace.Quiet(ctx, true), "of a tool")
	quiet.End()
	root.End()
	other, alone := trace.Start(context.Background(), "job:mail")
	_, inner := trace.Start(other, "inner")
	inner.End() // its parent never ends
	_ = alone

	list := traceList(t, s)
	if len(list) != 2 {
		t.Fatalf("traces %v", list)
	}
	newest, first := list[0].(map[string]any), list[1].(map[string]any)
	if newest["name"] != "inner" || newest["partial"] != true || newest["spans"] != 1.0 {
		t.Errorf("a trace whose first span hasn't ended: %v", newest)
	}
	if first["spans"] != 2.0 || first["errors"] != 1.0 || first["partial"] != false || strings.Contains(first["name"].(string), "abcdef") || !strings.HasPrefix(first["name"].(string), "GET /orders?token=") {
		t.Errorf("a whole trace: %v", first)
	}
	_, one, w := callStudio(t, s, "GET", "traces/trace?id="+first["id"].(string), "", nil)
	noSecret(t, "trace", w.Body.String())
	spans := one["spans"].([]any)
	a, b := spans[0].(map[string]any), spans[1].(map[string]any)
	if len(spans) != 2 || a["depth"] != 0.0 || a["parentId"] != nil || a["offsetMs"] != 0.0 || b["depth"] != 1.0 || b["parentId"] != a["id"] || b["status"] != "error" || b["error"] != "locked" || b["kind"] != "client" || one["cut"] != false {
		t.Errorf("its spans: %s", w.Body.String())
	}
	attrs := a["attributes"].(map[string]any)
	if attrs["http.status"] != 500.0 || attrs["big"] != "9007199254740993" || attrs["api_key"] == theSecret || attrs["cache.key"] != "cards" || attrs["list"] != `[1,"a"]` || attrs["none"] != nil || attrs["least"] != "-9223372036854775808" || attrs["ratio"] != nil || attrs["dsn"] != "redis://••••••••@cache" || attrs["odd"] != "func()" {
		t.Errorf("attributes %v", attrs)
	}
	for id, want := range map[string]int{"": 400, "x": 404, "%00": 404} {
		if code, m, _ := callStudio(t, s, "GET", "traces/trace?id="+id, "", nil); code != want || want == 404 && m["error"] != "This trace is no longer kept" {
			t.Errorf("id %q = %d %v", id, code, m)
		}
	}
	if code, m, _ := callStudio(t, s, "POST", "traces/clear", "", nil); code != 200 || m["ok"] != true || len(traceList(t, s)) != 0 {
		t.Errorf("clear = %d %v", code, m)
	}
}

func TestStudioTracesAreLimited(t *testing.T) {
	s := contractStudio(t)
	trace.ClearRecent()
	t.Cleanup(trace.ClearRecent)
	for i := range 60 {
		_, sp := trace.Start(context.Background(), fmt.Sprintf("t%d", i))
		sp.End()
	}
	if list := traceList(t, s); len(list) != 50 || list[0].(map[string]any)["name"] != "t59" {
		t.Errorf("%d traces, first %v", len(list), list[0])
	}
	ctx, root := trace.Start(context.Background(), "big")
	for i := range 250 {
		_, sp := trace.Start(ctx, fmt.Sprintf("s%d", i))
		for n := range 60 {
			sp.SetAttr(fmt.Sprintf("a%02d", n), n)
		}
		sp.SetAttr("a00", strings.Repeat("ö", 2000))
		sp.End()
	}
	root.RecordError(errors.New(""))
	root.End()
	id := traceList(t, s)[0].(map[string]any)["id"].(string)
	_, one, _ := callStudio(t, s, "GET", "traces/trace?id="+id, "", nil)
	spans := one["spans"].([]any)
	attrs := spans[1].(map[string]any)["attributes"].(map[string]any)
	if len(spans) != 200 || one["cut"] != true || len(attrs) != 50 || attrs["a00"] != strings.Repeat("ö", 1000)+"…" || spans[0].(map[string]any)["error"] != "The span failed" {
		t.Errorf("%d spans, cut %v, %d attributes, %v", len(spans), one["cut"], len(attrs), spans[0])
	}
	// The buffer was full: older spans of a trace in it may be gone
	for range 2000 {
		_, sp := trace.Start(ctx, "more")
		sp.End()
	}
	if first := traceList(t, s)[0].(map[string]any); first["partial"] != true {
		t.Errorf("a trace that lost spans: %v", first)
	}
}

// Spans may come in any order, and from services that say something impossible.
func TestTracesAreArranged(t *testing.T) {
	at := func(ms int) time.Time { return time.Unix(1000, int64(ms)*1e6) }
	span := func(id, parent string, start int) trace.SpanData {
		return trace.SpanData{TraceID: "t", SpanID: id, ParentSpanID: parent, Name: id, StartTime: at(start), EndTime: at(start + 1)}
	}
	for name, c := range map[string]struct {
		spans   []trace.SpanData
		want    string
		partial bool
		called  string
	}{
		"a tree":           {[]trace.SpanData{span("c", "a", 9), span("b", "a", 5), span("a", "", 1), span("d", "b", 6)}, "a0 b1 d2 c1", false, "a"},
		"a missing one":    {[]trace.SpanData{span("b", "gone", 5), span("c", "b", 6)}, "b0 c1", true, "b"},
		"its own parent":   {[]trace.SpanData{span("a", "a", 1)}, "a0", true, "a"},
		"a circle":         {[]trace.SpanData{span("a", "b", 1), span("b", "a", 2), span("r", "", 3)}, "r0 a0 b1", true, "r"},
		"only circles":     {[]trace.SpanData{span("a", "b", 2), span("b", "a", 1)}, "b0 a1", true, "b"},
		"a child is first": {[]trace.SpanData{span("a", "gone", 5), span("b", "gone", 4)}, "b0 a0", true, "b"},
	} {
		tr := &keptTrace{id: "t", spans: c.spans}
		tr.arrange()
		var got []string
		for _, sp := range tr.spans {
			got = append(got, fmt.Sprint(sp.SpanID, tr.depth[sp.SpanID]))
		}
		if strings.Join(got, " ") != c.want || tr.partial != c.partial || tr.name() != c.called {
			t.Errorf("%s: %v, partial %v, called %s; not %s", name, got, tr.partial, tr.name(), c.want)
		}
	}
}

// Traces may begin at the same moment: the last to come is first then, however often one asks.
func TestTracesOfTheSameMoment(t *testing.T) {
	var all []*keptTrace
	for i, second := range []int64{5, 9, 9, 9, 7, 5} {
		all = append(all, &keptTrace{id: fmt.Sprint(i), start: time.Unix(second, 0)})
	}
	newestFirst(all)
	order := ""
	for _, tr := range all {
		order += tr.id
	}
	if order != "321450" {
		t.Errorf("order %s", order)
	}
}

// Studio's own requests, and the queries they make, aren't traces of the app.
func TestStudioIsNotTraced(t *testing.T) {
	s := contractStudio(t)
	trace.ClearRecent()
	t.Cleanup(trace.ClearRecent)
	h := trace.Middleware()(s)
	h.ServeHTTP(httptest.NewRecorder(), studioReq("GET", "/_lyn/studio/api/overview", "", false))
	if spans := trace.RecentSpans(); len(spans) != 0 {
		t.Errorf("spans %v", spans)
	}
	// Also when the app traces its database and not its requests
	conn := fnDB(t, "fnsqlite", func(string, []driver.NamedValue) ([]string, [][]driver.Value, error) {
		return []string{"name"}, [][]driver.Value{{"orders"}}, nil
	})
	t.Cleanup(conn.AddQueryHook(func(q db.QueryLogEntry) { // (what trace.InstrumentAll does for the default connection)
		_, sp := trace.Start(q.Ctx, "db.query")
		sp.End()
	}))
	s.DB = conn
	for _, action := range []string{"db/tables", "db/rows?table=orders", "queue"} {
		if code, _, w := callStudio(t, s, "GET", action, "", nil); code != 200 {
			t.Fatalf("%s = %d %s", action, code, w.Body.String())
		}
	}
	if spans := trace.RecentSpans(); len(spans) != 0 {
		t.Errorf("Studio's own query is kept: %v", spans)
	}
	if _, err := conn.QueryRows(context.Background(), "SELECT name FROM t"); err != nil || len(trace.RecentSpans()) != 1 {
		t.Errorf("the app's own isn't: %v %v", err, trace.RecentSpans())
	}
}

// --------------------------------------------------------------------------------------- Several connections

func TestStudioSecondConnection(t *testing.T) {
	s := contractStudio(t)
	asked := map[string][]string{}
	answers := func(name string) fnAnswer {
		return func(q string, _ []driver.NamedValue) ([]string, [][]driver.Value, error) {
			asked[name] = append(asked[name], q)
			switch {
			case isTableList(q):
				return []string{"name"}, [][]driver.Value{{"orders"}}, nil
			case strings.Contains(q, "PRAGMA"):
				return []string{"cid", "name", "type", "notnull", "dflt_value", "pk"}, [][]driver.Value{{int64(0), "id", "INTEGER", int64(1), nil, int64(1)}}, nil
			case strings.Contains(strings.ToUpper(q), "COUNT("):
				return []string{"cnt"}, [][]driver.Value{{int64(7)}}, nil
			case strings.Contains(q, "_lyn_migrations"):
				return []string{"name", "batch", "ran_at"}, nil, nil
			}
			return []string{"from"}, [][]driver.Value{{name}}, nil
		}
	}
	s.DB = fnDB(t, "fnsqlite", answers("default"))
	reports := fnDB(t, "fnpostgres", answers("reports"))
	name := url.QueryEscape(reports.Name)
	_, m, w := callStudio(t, s, "GET", "db/connections", "", nil)
	var names []string
	for _, c := range m["connections"].([]any) {
		names = append(names, c.(map[string]any)["name"].(string))
	}
	if m["default"] != s.DB.Name || names[0] != s.DB.Name || !slices.Contains(names, reports.Name) {
		t.Fatalf("connections = %s", w.Body.String())
	}
	clear(asked)
	_, m, w = callStudio(t, s, "GET", "db/tables?connection="+name, "", nil)
	if table := m["tables"].([]any)[0].(map[string]any); table["rows"] != nil {
		t.Errorf("tables = %s", w.Body.String())
	}
	if strings.Contains(strings.ToUpper(strings.Join(asked["reports"], "\n")), "COUNT(") || len(asked["default"]) != 0 {
		t.Errorf("asked %v", asked)
	}
	_, m, _ = callStudio(t, s, "GET", "db/tables", "", nil)
	if table := m["tables"].([]any)[0].(map[string]any); table["rows"] != 7.0 {
		t.Errorf("the default's tables are counted: %v", m)
	}
	for address, body := range map[string]string{"db/rows?table=orders&connection=" + name: "", "db/query": `{"sql":"SELECT 1","connection":"` + reports.Name + `"}`} {
		method := "GET"
		if body != "" {
			method = "POST"
		}
		if code, _, w := callStudio(t, s, method, address, body, nil); code != 200 || !strings.Contains(w.Body.String(), `"reports"`) {
			t.Errorf("%s = %d %s", address, code, w.Body.String())
		}
	}
	for _, same := range []string{``, `,"connection":null`, `,"connection":""`, `,"connection":"` + s.DB.Name + `"`} {
		if code, _, w := callStudio(t, s, "POST", "db/query", `{"sql":"SELECT 1"`+same+`}`, nil); code != 200 || !strings.Contains(w.Body.String(), `"default"`) {
			t.Errorf("%s = %d %s", same, code, w.Body.String())
		}
	}
	if code, m, _ := callStudio(t, s, "POST", "db/query", `{"sql":"DELETE FROM orders","connection":"`+reports.Name+`"}`, nil); code != 403 || !strings.HasPrefix(m["error"].(string), "Not run, because ") {
		t.Errorf("a write = %d %v", code, m)
	}

	// Migrations written in Go use the default connection by themselves: they don't run on another one
	s.Migrator = db.NewMigrator(s.DB, "", db.Migration{Name: "001_a", Up: func(context.Context, *db.Connection) error { t.Error("it ran"); return nil }})
	clear(asked)
	_, m, w = callStudio(t, s, "GET", "migrations?connection="+name, "", nil)
	if m["runnable"] != false || !strings.Contains(w.Body.String(), "001_a") || len(asked["default"]) != 0 {
		t.Errorf("migrations = %s, asked %v", w.Body.String(), asked)
	}
	for _, action := range []string{"migrations/run", "migrations/rollback"} {
		if code, m, _ := callStudio(t, s, "POST", action, `{"connection":"`+reports.Name+`"}`, nil); code != 422 || m["error"] != "This app's migrations run on the default connection only" {
			t.Errorf("%s = %d %v", action, code, m)
		}
	}
	// Those in SQL do, and only there
	s.Migrator = db.NewMigrator(s.DB, "", db.Migration{Name: "001_a", UpSQL: "CREATE TABLE a (id INT)"})
	clear(asked)
	_, m, _ = callStudio(t, s, "GET", "migrations?connection="+name, "", nil)
	if m["runnable"] != true {
		t.Errorf("migrations in SQL: %v", m)
	}
	for _, q := range asked["reports"] {
		if !readsOnly(q) {
			t.Errorf("looking wrote: %s", q)
		}
	}
	if len(asked["default"]) != 0 {
		t.Errorf("asked the default: %v", asked["default"])
	}

	unknown := `No connection is called "reports2"`
	for address, body := range map[string]string{
		"db/tables?connection=reports2": "", "db/rows?table=orders&connection=reports2": "", "migrations?connection=reports2": "",
		"db/query": `{"sql":"SELECT 1","connection":"reports2"}`, "migrations/run": `{"connection":"reports2"}`, "migrations/rollback": `{"connection":"reports2"}`,
	} {
		method, wrong := "GET", ""
		if body != "" {
			method, wrong = "POST", strings.Replace(body, `"reports2"`, `["reports2"]`, 1)
			if code, m, _ := callStudio(t, s, method, address, wrong, nil); code != 422 || !strings.Contains(m["error"].(string), `"connection"`) {
				t.Errorf("%s with %s = %d %v", address, wrong, code, m)
			}
		}
		if code, m, _ := callStudio(t, s, method, address, body, nil); code != 404 || m["error"] != unknown {
			t.Errorf("%s %s = %d %v", address, body, code, m)
		}
	}
}

func TestStudioConnectionThatCannotBeOpened(t *testing.T) {
	s := contractStudio(t)
	s.DB = fnDB(t, "fnsqlite", func(string, []driver.NamedValue) ([]string, [][]driver.Value, error) { return nil, nil, nil })
	db.Register("a driver nobody linked", "app:"+theSecret+"@db.internal", t.Name())
	_, m, w := callStudio(t, s, "GET", "db/connections", "", nil)
	if !strings.Contains(w.Body.String(), t.Name()) || strings.Contains(w.Body.String(), "db.internal") {
		t.Errorf("connections = %v", m)
	}
	code, _, w := callStudio(t, s, "GET", "db/tables?connection="+t.Name(), "", nil)
	if code != 500 || !strings.Contains(w.Body.String(), "is its driver linked into the app?") {
		t.Errorf("tables = %d %s", code, w.Body.String())
	}
	noSecret(t, "tables", w.Body.String())

	gone := fnDB(t, "fnpostgres", func(string, []driver.NamedValue) ([]string, [][]driver.Value, error) { return nil, nil, nil })
	_ = gone.DB.Close()
	code, m, _ = callStudio(t, s, "GET", "db/tables?connection="+url.QueryEscape(gone.Name), "", nil)
	if code != 500 || !strings.HasSuffix(m["error"].(string), "can't be opened: sql: database is closed") {
		t.Errorf("a connection that is gone = %d %v", code, m)
	}
}

// ------------------------------------------------------------------------------------------- Messages of errors

type brokenCache struct{ cache.Store }

func (brokenCache) err() error {
	return errors.New("redis://app:" + theSecret + "@cache.internal is down")
}
func (b brokenCache) Entries(context.Context, int) ([]cache.Entry, error) { return nil, b.err() }
func (b brokenCache) Flush(context.Context) error                         { return b.err() }

// Whatever fails says why without the password in it: on every page of Studio.
func TestStudioMessagesHaveNoSecrets(t *testing.T) {
	s := liveStudio(t)
	oldCache, oldDriver := cache.Default(), queue.Default.Driver()
	t.Cleanup(func() { cache.Use(oldCache); queue.UseDriver(oldDriver) })
	cache.Use(brokenCache{cache.NewMemoryStore()})
	jobs := queue.NewMemoryDriver()
	queue.UseDriver(jobs)
	if err := jobs.Fail(context.Background(), queue.Envelope{ID: "f1", Name: "x", Queue: "default"}, errors.New("redis://app:"+theSecret+"@queue.internal is down")); err != nil {
		t.Fatal(err)
	}
	down := func(string, []driver.NamedValue) ([]string, [][]driver.Value, error) {
		return nil, nil, errors.New("dial postgres://app:" + theSecret + "@db.internal: refused")
	}
	s.DB = fnDB(t, "fnpostgres", down)
	for _, c := range []struct{ method, action, body, says string }{
		{"GET", "cache", "", "cache.internal"}, {"POST", "cache/flush", "", ""},
		{"GET", "queue", "", "queue.internal"}, {"GET", "queues", "", ""},
		{"GET", "db/tables", "", "db.internal"}, {"GET", "db/rows?table=a", "", "db.internal"}, {"POST", "db/query", `{"sql":"SELECT 1"}`, "db.internal"},
		{"GET", "migrations", "", "db.internal"}, {"POST", "migrations/run", "", "db.internal"}, {"GET", "overview", "", ""},
	} {
		_, _, w := callStudio(t, s, c.method, c.action, c.body, nil)
		noSecret(t, c.action, w.Body.String())
		if !strings.Contains(w.Body.String(), c.says) {
			t.Errorf("%s doesn't say what failed: %s", c.action, w.Body.String())
		}
	}
}

// The diagnostics say which files were looked at, and which of the problems only warn.
func TestStudioDiagnosticsListsTheFiles(t *testing.T) {
	s := contractStudio(t)
	if err := os.WriteFile(filepath.Join(s.RootDir, "ui", "pages", "broken.lyng"), []byte("package pages\n\nfunc Broken( {\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, m, w := callStudio(t, s, "GET", "diagnostics", "", nil)
	files := fmt.Sprint(m["checked"])
	if !strings.Contains(files, "ui/pages/index.lyng") || !strings.Contains(files, "ui/pages/broken.lyng") || strings.Contains(files, s.RootDir) {
		t.Errorf("diagnostics = %s", w.Body.String())
	}
}
