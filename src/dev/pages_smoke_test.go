package dev

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
	"github.com/lynjsx/lyn-go/src/cache"
	"github.com/lynjsx/lyn-go/src/live"
	"github.com/lynjsx/lyn-go/src/queue"
	"github.com/lynjsx/lyn-go/src/trace"
	"github.com/lynjsx/lyn-go/src/workflow"
)

// pageAnswers are what Studio and the Admin Console answered, by the action as their pages ask for it.
type pageAnswers struct {
	Studio map[string]json.RawMessage `json:"studio"`
	Admin  map[string]json.RawMessage `json:"admin"`
}

func newPageAnswers() *pageAnswers {
	return &pageAnswers{Studio: map[string]json.RawMessage{}, Admin: map[string]json.RawMessage{}}
}

// keep notes the first answer to a read.
func (p *pageAnswers) keep(side map[string]json.RawMessage, method, address string, w *httptest.ResponseRecorder) {
	if _, there := side[address]; method == http.MethodGet && !there {
		side[address] = json.RawMessage(bytes.Clone(w.Body.Bytes()))
	}
}

// openEveryView opens every view of the two shared pages over these answers (testdata/js/smoke.js is lyn-php's, unchanged:
// it says which script fails, which answer is missing, and where a person would read `undefined`, `null` or `NaN`).
func openEveryView(t *testing.T, answers *pageAnswers) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("CI has Node to open the pages with")
		}
		t.Skip("no Node")
	}
	file := filepath.Join(t.TempDir(), "answers.json")
	if err := os.WriteFile(file, mustJSON(t, answers), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(node, "testdata/js/smoke.js", file, "ui").CombinedOutput()
	if err != nil || !strings.Contains(string(out), " views, nothing wrong") {
		t.Errorf("%v\n%s", err, out)
	}
	t.Log(strings.TrimSpace(string(out)))
}

// The pages of an app that has nothing: no database, no job, no mail, no page.
func TestEveryViewOfAnAppWithNothing(t *testing.T) {
	origStore, origDriver := cache.Default(), queue.Default.Driver()
	t.Cleanup(func() { cache.Use(origStore); queue.UseDriver(origDriver) })
	cache.Use(cache.NewMemoryStore())
	queue.UseDriver(queue.NewMemoryDriver())
	useSchedule(t)
	useWorkflows(t, workflow.NewMemoryJournal())
	live.Default.Reset()
	trace.ClearRecent()
	app := lyn.NewApp()
	app.SetHot(true)
	app.Routes, app.Server = lyn.NewRouteTable(), lyn.NewServerRegistry()
	s := NewStudio(t.TempDir(), app)
	s.DB, s.Auth = nil, auth.NewManager(auth.NewMemoryUserProvider())
	answers := newPageAnswers()
	for action, guard := range studioActions {
		if guard != guardRead || strings.HasPrefix(action, "ui/remote") {
			continue
		}
		code, _, w := callStudio(t, s, "GET", action, "", nil)
		if code == http.StatusOK {
			answers.keep(answers.Studio, "GET", action, w)
		}
	}
	answers.Studio["ui/remote"] = json.RawMessage(`{"repo":"a/b","branch":"main","commit":null,"source":"github","empty":true,"cached":false,"categories":[],"tags":[],"items":[],"componentsDir":"ui/components","componentsNamespace":"components"}`)
	a := openConsole(t, AdminOptions{}, app)
	for _, action := range []string{"schema", "docs", "rbac"} {
		_, _, w := adminCall(t, a, "GET", action, nil)
		answers.keep(answers.Admin, "GET", action, w)
	}
	openEveryView(t, answers)
}
