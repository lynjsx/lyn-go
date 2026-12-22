package dev

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
	"github.com/lynjsx/lyn-go/src/db"
	"github.com/lynjsx/lyn-go/src/trace"
	"github.com/lynjsx/lyn-go/src/workflow"
)

// Values that aren't there or can't be shown have an answer of their own.
func TestShownValuesAtTheirEdges(t *testing.T) {
	if got := shownResult(make(chan int)); !strings.HasPrefix(got.(string), "not shown: json: unsupported type") {
		t.Errorf("a result that is no JSON: %v", got)
	}
	s := &Studio{RootDir: t.TempDir(), DB: &db.Connection{Dialect: db.DialectSQLite}}
	if def, list := s.connections(); def == nil || *def != "default" || list[0].Name != "default" || list[0].Driver == "" {
		t.Errorf("a connection without a name: %v %v", def, list)
	}
	outside := filepath.Join(filepath.Dir(s.RootDir), "other.lyng")
	for file, want := range map[string]string{"": "", "ui/a.lyng": "ui/a.lyng", filepath.Join(s.RootDir, "b.lyng"): "b.lyng", outside: outside} {
		if got := s.relPath(file); got != want {
			t.Errorf("relPath(%q) = %q", file, got)
		}
	}
	s.App = lyn.NewApp()
	s.App.BaseDir, s.App.Config.Components = s.RootDir, "web/parts"
	if dir, pkg := s.componentsTarget(); dir != filepath.Join(s.RootDir, "web", "parts") || pkg != "parts" {
		t.Errorf("components go to %s, package %s", dir, pkg)
	}
	if got := withPackage("func A() {}", "components"); got != "package components\n\nfunc A() {}" {
		t.Errorf("code without a package line: %q", got)
	}
}

// A request that breaks off is the sender's mistake, not an empty body.
func TestAdminBodyThatBreaksOff(t *testing.T) {
	r := httptest.NewRequest("POST", "/", io.MultiReader(strings.NewReader(`{"id":`), iotest.ErrReader(errors.New("gone"))))
	var body map[string]any
	var status *studioError
	if err := decodeAdminBody(httptest.NewRecorder(), r, 100, &body); !errors.As(err, &status) || status.status != http.StatusBadRequest {
		t.Errorf("%v", err)
	}
}

// When the database can't say what a role or a group holds, nobody but a full administrator may change it.
func TestRbacGuardWithoutItsDatabase(t *testing.T) {
	pm := auth.NewPermissionManager(auth.NewManager(nil))
	pm.SetDB(fnDB(t, "fnsqlite", func(string, []driver.NamedValue) ([]string, [][]driver.Value, error) {
		return nil, nil, errors.New("down")
	}))
	ctx := context.Background()
	if got := (rbacActor{}).lacksRoles(ctx, pm, []int64{4}); got != "role #4" {
		t.Errorf("a role: %q", got)
	}
	if got := (rbacActor{}).lacksGroup(ctx, pm, 5); got != "user group #5" {
		t.Errorf("a group: %q", got)
	}
	full := rbacActor{full: true}
	if full.lacksRoles(ctx, pm, []int64{4}) != "" || full.lacksGroup(ctx, pm, 5) != "" {
		t.Error("a full administrator is refused")
	}
}

func TestStepsAndTracesInOrder(t *testing.T) {
	steps, _ := shownSteps(workflow.RunState{Status: workflow.StatusRunning,
		Journal: map[string]json.RawMessage{"pay": json.RawMessage(`1`), "a": json.RawMessage(`2`)}, Events: map[string]json.RawMessage{"pay": json.RawMessage(`3`)}})
	var got []string
	for _, step := range steps {
		got = append(got, step["name"].(string)+" "+step["kind"].(string))
	}
	if strings.Join(got, ", ") != "a step, pay event, pay step" {
		t.Errorf("steps of one name: %v", got)
	}

	// Without a root a trace has the name of its earliest span; a token in its path is hidden wherever it is repeated
	at := time.Unix(1_800_000_000, 0)
	k := &keptTrace{id: "t", start: at, end: at, spans: []trace.SpanData{
		{SpanID: "b", ParentSpanID: "x", Name: "db.query for tok-4711", StartTime: at.Add(time.Second), EndTime: at.Add(time.Second)},
		{SpanID: "a", ParentSpanID: "y", Name: "GET /reset/tok-4711", StartTime: at, EndTime: at},
	}}
	if k.name() != "GET /reset/tok-4711" {
		t.Errorf("name %q", k.name())
	}
	s := &Studio{Profiler: NewProfiler()}
	s.Profiler.PathParams = func(path string) map[string]string {
		token, ok := strings.CutPrefix(path, "/reset/")
		if !ok {
			return nil
		}
		return map[string]string{"token": token}
	}
	if shown := string(mustJSON(t, s.shownTrace(k))); strings.Contains(shown, "4711") || !strings.Contains(shown, "db.query for "+redacted) {
		t.Errorf("a trace with a token: %s", shown)
	}
}

// A trace lasts from its first span's start to its last one's end, in whatever order they ended.
func TestTraceLastsAsLongAsItsSpans(t *testing.T) {
	s := contractStudio(t)
	trace.ClearRecent()
	t.Cleanup(trace.ClearRecent)
	ctx, root := trace.Start(context.Background(), "request")
	time.Sleep(20 * time.Millisecond)
	_, first := trace.Start(ctx, "in time")
	first.End()
	_, late := trace.Start(ctx, "goes on")
	time.Sleep(5 * time.Millisecond)
	root.End()
	time.Sleep(20 * time.Millisecond)
	late.End()

	list := traceList(t, s)[0].(map[string]any)
	_, one, _ := callStudio(t, s, "GET", "traces/trace?id="+list["id"].(string), "", nil)
	spans := one["spans"].([]any)
	at := func(i int, what string) float64 { return spans[i].(map[string]any)[what].(float64) }
	if at(0, "offsetMs") != 0 || at(1, "offsetMs") < 20 || at(2, "offsetMs") < at(1, "offsetMs") {
		t.Errorf("the spans begin wrongly: %v", spans)
	}
	end := at(2, "offsetMs") + at(2, "durationMs")
	for what, m := range map[string]map[string]any{"the list": list, "the trace": one} {
		if took := m["durationMs"].(float64); took < 45 || took < end-0.1 || took > end+0.1 || took <= at(0, "durationMs") {
			t.Errorf("%s says %v ms, not %v", what, took, end)
		}
	}
}
