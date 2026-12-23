package dev

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/lynjsx/lyn-go/internal/activity"
	"github.com/lynjsx/lyn-go/internal/mask"
	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/broadcast"
	"github.com/lynjsx/lyn-go/src/jsonx"
	"github.com/lynjsx/lyn-go/src/live"
	"github.com/lynjsx/lyn-go/src/schedule"
	"github.com/lynjsx/lyn-go/src/trace"
	"github.com/lynjsx/lyn-go/src/workflow"
)

// Studio's Activity tab: the Live Hub, scheduled tasks with Run now, sent mail, workflows and traces (docs/studio-api.md,
// "Activity"). Reading any of it makes and changes nothing of the app's.

const (
	liveEvents     = 50
	livePayload    = 64 << 10
	shownJSON      = 8 << 10
	workflowRuns   = 50
	workflowSteps  = 200
	shownTraces    = 50
	shownSpans     = 200
	shownAttrs     = 50
	attrCharacters = 1000
	// How long a store may take to answer Studio.
	storeTimeout = 5 * time.Second
)

func scopeOf(shared bool) string {
	if shared {
		return "shared"
	}
	return "process"
}

// jsonText is a value's JSON text as Studio shows it: the first 8 KiB, valid UTF-8, with the <, > and & that Go writes as
// \u003c, \u003e and \u0026.
func jsonText(raw string) string {
	text, _ := mask.Start(raw, shownJSON)
	if !strings.Contains(text, `\u00`) {
		return text
	}
	return reJSONEscape.ReplaceAllStringFunc(text, func(escape string) string {
		if plain, ok := plainJSON[escape]; ok {
			return plain
		}
		return escape
	})
}

var (
	reJSONEscape = regexp.MustCompile(`\\(?:u[0-9a-fA-F]{4}|.)`)
	plainJSON    = map[string]string{`\u003c`: "<", `\u003e`: ">", `\u0026`: "&"}
)

// ------------------------------------------------------------------------------------------------------- Live Hub

func (s *Studio) apiLive(ctx context.Context) any {
	ctx, cancel := context.WithTimeout(ctx, storeTimeout)
	defer cancel()
	hub, err := live.Default.Overview(ctx, liveEvents, broadcast.Default.Stats())
	channels := []map[string]any{}
	for _, c := range hub.Channels {
		channels = append(channels, map[string]any{"name": mask.UTF8(c.Name), "pattern": c.Pattern, "subscribers": c.Subscribers})
	}
	out := map[string]any{
		"transport": hub.Transport, "scope": scopeOf(hub.Shared), "history": "all", "payloads": true, "error": nil,
		"channels": channels, "events": nil,
	}
	if err != nil {
		out["error"] = mask.Message(err.Error())
		return out
	}
	events := []map[string]any{}
	for _, ev := range hub.Events {
		var at any
		if ev.CreatedAt > 0 {
			at = ev.CreatedAt
		}
		events = append(events, map[string]any{
			"id": ev.ID, "channel": mask.UTF8(ev.Channel), "event": nullIfEmpty(ev.Event), "payload": jsonText(ev.Payload), "createdAt": at,
		})
	}
	out["events"] = events
	return out
}

func (s *Studio) apiLiveSend(r *http.Request) (any, error) {
	var req struct {
		Channel string `json:"channel"`
		Payload string `json:"payload"`
	}
	if err := readJSON(r, &req, 1<<20); err != nil {
		return nil, err
	}
	channel := strings.TrimSpace(req.Channel)
	if channel == "" {
		return nil, errStatus(http.StatusBadRequest, "A channel is required")
	}
	if live.IsPattern(channel) {
		return nil, errStatus(http.StatusUnprocessableEntity, fmt.Sprintf(`"%s" stands for many channels: write the name of one`, mask.Cut(channel, 100)))
	}
	if err := live.CheckChannel(channel); err != nil {
		return nil, errStatus(http.StatusUnprocessableEntity, err.Error())
	}
	var payload any
	if len(req.Payload) > livePayload {
		return nil, errStatus(http.StatusUnprocessableEntity, `"payload" is longer than 64 KiB`)
	}
	if text := strings.Trim(req.Payload, " \t\r\n"); text != "" && text != "null" {
		if !sendableJSON(text) {
			return nil, errStatus(http.StatusUnprocessableEntity, `"payload" isn't valid JSON`)
		}
		payload = json.RawMessage(text)
	}
	if _, err := live.Default.Publish(context.WithoutCancel(r.Context()), channel, payload); err != nil {
		return nil, err // (the 500's message is masked)
	}
	return map[string]any{"ok": true, "registered": live.Default.HasChannel(channel)}, nil
}

// maxPayloadDepth is far below the 10,000 levels encoding/json reads: an event has levels of its own.
const maxPayloadDepth = 1000

// sendableJSON reports whether text is JSON that can be sent on: JSON can be written that no number type holds (1e400).
func sendableJSON(text string) bool {
	if !json.Valid([]byte(text)) {
		return false
	}
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	depth := 0
	for {
		token, err := dec.Token()
		if err != nil {
			return true // the end: the text is valid
		}
		switch t := token.(type) {
		case json.Delim:
			if t == '{' || t == '[' {
				depth++
			} else {
				depth--
			}
			if depth > maxPayloadDepth {
				return false
			}
		case json.Number:
			if f, err := t.Float64(); err != nil || math.IsInf(f, 0) {
				return false
			}
		}
	}
}

// ------------------------------------------------------------------------------------------------------ Schedules

func (s *Studio) apiSchedules() any {
	store := activity.Keeping()
	var kept map[string]activity.TaskState
	if store != nil {
		kept = store.Runs()
	}
	scheduled := schedule.Default.Tasks()
	names := make([]string, len(scheduled))
	for i, t := range scheduled {
		names[i] = t.Name
	}
	keys := activity.TaskKeys(names)
	tasks := []map[string]any{}
	for i, t := range scheduled {
		state := t.State()
		if known, ok := kept[keys[i]]; ok {
			state.Running = state.Running || known.Running
			if state.Last == nil || known.Last != nil && known.Last.StartedAt >= state.Last.StartedAt {
				state.Last = known.Last
			}
		}
		var problem, next any
		if err := t.Err(); err != nil {
			problem = mask.Message(err.Error())
		} else if at, ok := t.NextRun(time.Now()); ok {
			next = at.Unix()
		}
		zone := any(nil) // the computer's local time has no name in Go
		if t.Location != nil && t.Location != time.Local {
			zone = nullIfEmpty(t.Location.String())
		}
		tasks = append(tasks, map[string]any{
			"id": activity.TaskID(i, t.Name), "name": mask.UTF8(t.Name), "description": nullIfEmpty(mask.UTF8(t.Description)),
			"expression": mask.UTF8(t.Expr), "timezone": zone, "problem": problem, "nextRun": next, "running": state.Running,
			"lastRun": state.Last,
		})
	}
	return map[string]any{"scope": scopeOf(store != nil), "tasks": tasks}
}

// How long schedules/run waits for the end of a task, and how long an app may take to reach its console (variables for
// tests).
var (
	runNowWait  = 30 * time.Second
	runNowReady = 20 * time.Second
	// The program that Run now starts: the app itself.
	runNowProgram = os.Executable
)

func (s *Studio) apiSchedulesRun(r *http.Request) (any, error) {
	var req struct {
		ID jsonID `json:"id"`
	}
	if err := readJSON(r, &req, 64<<10); err != nil {
		return nil, err
	}
	id := string(req.ID)
	if id == "" {
		return nil, errStatus(http.StatusBadRequest, "An id is required")
	}
	for i, t := range schedule.Default.Tasks() {
		if activity.TaskID(i, t.Name) == id {
			return s.runNow(t, id), nil
		}
	}
	return nil, errStatus(http.StatusNotFound, "No task has this id")
}

type runResult struct {
	OK         bool     `json:"ok"`
	Status     string   `json:"status"`
	DurationMs *float64 `json:"durationMs"`
	Error      *string  `json:"error"`
}

func runRefused(status, why string) runResult { return runResult{Status: status, Error: &why} }

// runNow runs a task as `schedule:run` does, in a process of its own: it has no request and nobody is signed in, one that
// calls os.Exit or crashes doesn't take the server along, and a long one goes on when Studio has stopped waiting.
func (s *Studio) runNow(task *schedule.Task, id string) runResult {
	if _, busy := s.runningNow.LoadOrStore(id, true); busy {
		return runRefused("skipped", activity.StillRunning)
	}
	program, err := runNowProgram()
	var dir string
	if err == nil {
		dropLeftRuns(os.TempDir(), time.Now())
		dir, err = os.MkdirTemp("", fmt.Sprintf("%s%d-", runNowFolder, os.Getpid())) // only this user can open it
	}
	if err != nil {
		s.runningNow.Delete(id)
		return runRefused("failed", mask.Message(err.Error()))
	}
	file, ready := filepath.Join(dir, "run.json"), filepath.Join(dir, "ready")
	outcome := func() (res schedule.NowResult) {
		raw, _ := os.ReadFile(file)
		_ = json.Unmarshal(raw, &res)
		return res
	}
	done := func() {
		if res := outcome(); res.Locked && res.Status == "" {
			ctx, cancel := context.WithTimeout(context.Background(), storeTimeout)
			defer cancel()
			_ = task.GiveBackLock(ctx) // (else it ends by itself after Task.OverlapTTL)
		}
		_ = os.RemoveAll(dir)
		s.runningNow.Delete(id)
	}
	request, _ := json.Marshal(schedule.NowRequest{ID: id, Cache: s.cacheDir()})
	command, _ := json.Marshal([]string{"schedule:run", "--studio=" + file})
	cmd := exec.Command(program)
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); name != "LYN_DEV_PARENT" {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(cmd.Env, lyn.EnvConsole+"="+string(command), lyn.EnvConsoleReady+"="+ready)
	// What the task prints is for the server's log. `lyn serve` reads the app's standard error through a pipe: a task
	// that goes on after the app was built anew must not hold that open, nor lose it.
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if os.Getenv(EnvDevProxySecret) != "" {
		cmd.Stderr = os.Stdout
	}
	if err = os.WriteFile(file, request, 0o600); err == nil {
		err = cmd.Start()
	}
	if err != nil {
		done()
		return runRefused("failed", mask.Message(err.Error()))
	}
	ended := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(ended)
	}()

	wait := time.NewTimer(runNowWait)
	defer wait.Stop()
	unready := time.NewTimer(runNowReady)
	defer unready.Stop()
	for {
		select {
		case <-ended:
			defer done()
			if res := outcome(); res.Status != "" {
				return runResult{OK: res.Status == "ran", Status: res.Status, DurationMs: res.DurationMs, Error: res.Error}
			}
			how := fmt.Sprintf("exit code %d", cmd.ProcessState.ExitCode())
			if cmd.ProcessState.ExitCode() < 0 {
				how = cmd.ProcessState.String() // "signal: killed"
			}
			if !fileExists(ready) {
				return runRefused("failed", "The app ended before it ran the task ("+how+"): its main must reach app.MustRun() or lyn.RunConsole()")
			}
			return runRefused("failed", "The task ended its process ("+how+")")
		case <-unready.C:
			if !fileExists(ready) {
				_ = cmd.Process.Kill() // it doesn't know what it was started for, and may be a second web server
				<-ended
				done()
				return runRefused("failed", "The app didn't run the task: its main must reach app.MustRun(), or call lyn.RunConsole() before it starts its own http.Server")
			}
		case <-wait.C:
			go func() {
				<-ended
				done()
			}()
			return runResult{OK: true, Status: "running"}
		}
	}
}

// runNowFolder begins the name of the folder with a run's request and answer. The process that made it comes next.
const runNowFolder = "lyn-run-now-"

// dropLeftRuns removes the folders that servers which died left in dir: older than a day (a server in another container
// that shares the folder isn't seen here), and of a process that is gone.
func dropLeftRuns(dir string, now time.Time) {
	folders, _ := filepath.Glob(filepath.Join(dir, runNowFolder+"*"))
	for _, folder := range folders {
		info, err := os.Lstat(folder)
		if err != nil || !info.IsDir() || now.Sub(info.ModTime()) < 24*time.Hour {
			continue
		}
		pid, _, named := strings.Cut(strings.TrimPrefix(filepath.Base(folder), runNowFolder), "-")
		if n, err := strconv.Atoi(pid); named && err == nil && processLives(n) {
			continue
		}
		_ = os.RemoveAll(folder)
	}
}

// processLives reports whether a process with this number runs on this computer, also another user's.
func processLives(pid int) bool {
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	err = p.Signal(syscall.Signal(0))
	return err == nil || errors.Is(err, os.ErrPermission)
}

// ------------------------------------------------------------------------------------------------------ Sent Mail

// activityStore is where this project's mails and runs are kept.
func (s *Studio) activityStore() *activity.Store { return activity.New(s.cacheDir()) }

func (s *Studio) apiMail() any {
	messages := []map[string]any{}
	for _, m := range s.activityStore().Mails() {
		messages = append(messages, map[string]any{
			"id": m.ID, "sentAt": m.SentAt, "to": m.To, "recipients": m.Recipients, "subject": m.Subject,
			"transport": m.Transport, "status": m.Status, "error": m.Error,
		})
	}
	return map[string]any{"scope": "shared", "messages": messages}
}

func (s *Studio) apiMailMessage(r *http.Request) (any, error) {
	id := r.URL.Query().Get("id")
	if id == "" {
		return nil, errStatus(http.StatusBadRequest, "An id is required")
	}
	for _, m := range s.activityStore().Mails() {
		if m.ID == id {
			return m, nil
		}
	}
	return nil, errStatus(http.StatusNotFound, "This mail is no longer kept")
}

// ------------------------------------------------------------------------------------------------------ Workflows

func (s *Studio) apiWorkflows(ctx context.Context) (any, error) {
	ctx, cancel := context.WithTimeout(ctx, storeTimeout)
	defer cancel()
	runs, err := workflow.Default.RecentRuns(ctx, workflowRuns)
	if err != nil {
		return nil, err
	}
	out := []map[string]any{}
	for _, run := range runs {
		out = append(out, shownRun(run))
	}
	_, shared := workflow.Default.Store.(*workflow.DatabaseJournal)
	return map[string]any{"scope": scopeOf(shared), "runs": out}, nil
}

func (s *Studio) apiWorkflowsRun(r *http.Request) (any, error) {
	id := r.URL.Query().Get("id")
	if id == "" {
		return nil, errStatus(http.StatusBadRequest, "An id is required")
	}
	ctx, cancel := context.WithTimeout(r.Context(), storeTimeout)
	defer cancel()
	run, err := workflow.Default.FindRun(ctx, id)
	if err != nil {
		return nil, err
	}
	if run == nil {
		return nil, errStatus(http.StatusNotFound, "No workflow run has this id")
	}
	out := shownRun(*run)
	var input any
	if len(run.Input) > 0 {
		input = jsonText(string(run.Input))
	}
	out["input"], out["ordered"] = input, false // the journal doesn't know the order
	out["steps"], out["cut"] = shownSteps(*run)
	return out, nil
}

const sleepKey = "sleep:"

func shownRun(run workflow.RunState) map[string]any {
	status, step, wakeAt := string(run.Status), any(nil), any(nil)
	switch run.Status {
	case workflow.StatusWaitingEvent:
		status, step = "waiting", nullIfEmpty(mask.UTF8(run.WaitingEvent))
	case workflow.StatusSleeping:
		step = nullIfEmpty(mask.UTF8(strings.TrimPrefix(sleepingAt(run), sleepKey)))
		if run.WakeAt != nil {
			wakeAt = run.WakeAt.Unix()
		}
	}
	var failed any
	if run.Error != "" {
		failed = mask.Message(run.Error)
	}
	return map[string]any{
		"id": run.ID, "name": mask.UTF8(run.Name), "status": status, "step": step, "wakeAt": wakeAt, "attempts": nil, "error": failed,
		"createdAt": unixOrNil(run.CreatedAt), "updatedAt": unixOrNil(run.UpdatedAt),
	}
}

// sleepingAt is the journal's entry of the sleep that a sleeping run is in: the one that ends when the run goes on.
func sleepingAt(run workflow.RunState) string {
	if run.Status != workflow.StatusSleeping || run.WakeAt == nil {
		return ""
	}
	for _, name := range slices.Sorted(maps.Keys(run.Journal)) {
		if at, ok := sleepEnd(name, run.Journal[name]); ok && at.Equal(*run.WakeAt) {
			return name
		}
	}
	return ""
}

func sleepEnd(name string, result json.RawMessage) (at time.Time, ok bool) {
	return at, strings.HasPrefix(name, sleepKey) && json.Unmarshal(result, &at) == nil
}

// shownSteps are the steps in a run's journal, by name, with the one the run is at.
func shownSteps(run workflow.RunState) (steps []map[string]any, cut bool) {
	steps = []map[string]any{}
	add := func(name, kind, status string, result any) {
		steps = append(steps, map[string]any{
			"name": mask.UTF8(name), "kind": kind, "status": status, "attempts": nil, "durationMs": nil, "result": result, "error": nil,
		})
	}
	current := sleepingAt(run)
	for name, result := range run.Journal {
		if _, sleep := sleepEnd(name, result); !sleep {
			add(name, "step", "completed", jsonText(string(result)))
		} else if name == current {
			add(name[len(sleepKey):], "sleep", "waiting", nil)
		} else {
			add(name[len(sleepKey):], "sleep", "completed", nil)
		}
	}
	for name, payload := range run.Events {
		add(name, "event", "completed", jsonText(string(payload)))
	}
	if run.Status == workflow.StatusWaitingEvent {
		if _, came := run.Events[run.WaitingEvent]; !came {
			add(run.WaitingEvent, "event", "waiting", nil)
		}
	}
	sort.Slice(steps, func(i, j int) bool {
		a, b := steps[i], steps[j]
		if a["name"] != b["name"] {
			return a["name"].(string) < b["name"].(string)
		}
		return a["kind"].(string) < b["kind"].(string)
	})
	if len(steps) <= workflowSteps {
		return steps, false
	}
	// The one the run is at stays in the list
	for _, step := range steps[workflowSteps:] {
		if step["status"] == "waiting" {
			steps[workflowSteps-1] = step
		}
	}
	return steps[:workflowSteps], true
}

// --------------------------------------------------------------------------------------------------------- Traces

// keptTrace is all kept spans of one trace.
type keptTrace struct {
	id         string
	spans      []trace.SpanData // by start
	start, end time.Time
	partial    bool
	depth      map[string]int
}

// keptTraces groups the kept spans by trace, the newest start first.
func keptTraces() []*keptTrace {
	spans, full := trace.Kept()
	byID := map[string]*keptTrace{}
	var all []*keptTrace
	for _, sp := range spans {
		t := byID[sp.TraceID]
		if t == nil {
			t = &keptTrace{id: sp.TraceID, start: sp.StartTime, end: sp.EndTime}
			byID[sp.TraceID] = t
			all = append(all, t)
		}
		t.spans = append(t.spans, sp)
		if sp.StartTime.Before(t.start) {
			t.start = sp.StartTime
		}
		if sp.EndTime.After(t.end) {
			t.end = sp.EndTime
		}
	}
	for _, t := range all {
		t.arrange()
		// Spans of it may have been dropped: it began before the oldest kept one ended
		t.partial = t.partial || full && t.start.Before(spans[0].EndTime)
	}
	newestFirst(all)
	return all
}

// newestFirst sorts traces in the order they came by their start; of those of the same moment the last to come is first.
func newestFirst(all []*keptTrace) {
	slices.Reverse(all)
	sort.SliceStable(all, func(i, j int) bool { return all[i].start.After(all[j].start) })
}

// arrange puts each span's parent before it, children by start. A span whose parent isn't there, or is reached only
// through itself, has depth 0.
func (t *keptTrace) arrange() {
	sort.SliceStable(t.spans, func(i, j int) bool { return t.spans[i].StartTime.Before(t.spans[j].StartTime) })
	have := map[string]bool{}
	for _, sp := range t.spans {
		have[sp.SpanID] = true
	}
	children := map[string][]int{}
	var roots []int
	for i, sp := range t.spans {
		switch {
		case sp.ParentSpanID == "":
			roots = append(roots, i)
		case !have[sp.ParentSpanID] || sp.ParentSpanID == sp.SpanID:
			t.partial = true
			roots = append(roots, i)
		default:
			children[sp.ParentSpanID] = append(children[sp.ParentSpanID], i)
		}
	}
	t.depth = map[string]int{}
	sorted := make([]trace.SpanData, 0, len(t.spans))
	placed := make([]bool, len(t.spans))
	place := func(root int) {
		type at struct{ span, depth int }
		for stack := []at{{root, 0}}; len(stack) > 0; {
			next := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if placed[next.span] {
				continue
			}
			placed[next.span] = true
			sp := t.spans[next.span]
			t.depth[sp.SpanID] = next.depth
			sorted = append(sorted, sp)
			below := children[sp.SpanID]
			for i := len(below) - 1; i >= 0; i-- {
				stack = append(stack, at{below[i], next.depth + 1})
			}
		}
	}
	for _, i := range roots {
		place(i)
	}
	for i := range t.spans {
		if !placed[i] { // in a circle of parents
			t.partial = true
			place(i)
		}
	}
	t.spans = sorted
}

// name is the root's name, or without a root the name of the earliest span.
func (t *keptTrace) name() string {
	first := t.spans[0]
	for _, sp := range t.spans {
		if sp.ParentSpanID == "" {
			return sp.Name
		}
		if sp.StartTime.Before(first.StartTime) {
			first = sp
		}
	}
	return first.Name
}

func (s *Studio) apiTraces() any {
	out := []map[string]any{}
	for _, t := range keptTraces() {
		if len(out) == shownTraces {
			break
		}
		failed := 0
		for _, sp := range t.spans {
			if sp.Status == "error" {
				failed++
			}
		}
		out = append(out, map[string]any{
			"id": t.id, "name": s.spanMask(t)(t.name()), "startedAt": t.start.Unix(), "durationMs": activity.Milliseconds(t.end.Sub(t.start)),
			"spans": len(t.spans), "errors": failed, "partial": t.partial,
		})
	}
	return map[string]any{"scope": "process", "traces": out}
}

func (s *Studio) apiTrace(r *http.Request) (any, error) {
	id := r.URL.Query().Get("id")
	if id == "" {
		return nil, errStatus(http.StatusBadRequest, "An id is required")
	}
	for _, t := range keptTraces() {
		if t.id == id {
			return s.shownTrace(t), nil
		}
	}
	return nil, errStatus(http.StatusNotFound, "This trace is no longer kept")
}

func (s *Studio) shownTrace(t *keptTrace) any {
	hide := s.spanMask(t)
	spans := []map[string]any{}
	for _, sp := range t.spans[:min(len(t.spans), shownSpans)] {
		status, failed := "ok", any(nil)
		if sp.Status == "error" {
			status = "error"
			if failed = mask.Cut(hide(mask.Message(sp.Error)), attrCharacters); failed == "" {
				failed = "The span failed"
			}
		}
		spans = append(spans, map[string]any{
			"id": sp.SpanID, "parentId": nullIfEmpty(sp.ParentSpanID), "depth": t.depth[sp.SpanID], "name": hide(sp.Name), "kind": sp.Kind,
			"offsetMs": activity.Milliseconds(sp.StartTime.Sub(t.start)), "durationMs": activity.Milliseconds(sp.EndTime.Sub(sp.StartTime)),
			"status": status, "error": failed, "attributes": shownAttributes(sp.Attributes, hide),
		})
	}
	return map[string]any{
		"id": t.id, "name": hide(t.name()), "startedAt": t.start.Unix(), "durationMs": activity.Milliseconds(t.end.Sub(t.start)),
		"partial": t.partial, "cut": len(t.spans) > shownSpans, "spans": spans,
	}
}

// spanMask takes secrets out of the texts of a trace as the profiler does out of a request's: those in the parameters of
// a URL, a token in the path of a page (/reset/{token}) wherever else it is, passwords in addresses.
func (s *Studio) spanMask(t *keptTrace) func(string) string {
	found := secrets{}
	for _, sp := range t.spans {
		path, _ := sp.Attributes["http.route"].(string)
		if _, rest, ok := strings.Cut(sp.Name, " /"); path == "" && ok {
			path = "/" + rest
		}
		if path != "" && s.Profiler != nil && s.Profiler.PathParams != nil {
			for name, v := range s.Profiler.PathParams((&url.URL{Path: path}).EscapedPath()) {
				found.find(name, v)
			}
		}
	}
	hide := found.mask()
	return func(text string) string {
		text = mask.Secrets(mask.Cut(text, 2*attrCharacters))
		words := strings.Split(text, " ")
		for i, word := range words {
			if strings.Contains(word, "=") && strings.ContainsAny(word, "?#") {
				words[i] = RedactURL(word)
			}
		}
		return mask.Cut(hide(strings.Join(words, " ")), attrCharacters)
	}
}

func shownAttributes(attrs map[string]any, hide func(string) string) map[string]any {
	out := map[string]any{}
	for _, name := range slices.Sorted(maps.Keys(attrs)) {
		if len(out) == shownAttrs {
			break
		}
		var shown any
		switch v := attrs[name].(type) {
		case nil, bool, float32, float64:
			shown = v
		case string:
			shown = hide(v)
		case error:
			shown = hide(mask.Message(v.Error()))
		default:
			b, err := jsonx.MarshalNoEscape(v)
			if err != nil {
				b = []byte(fmt.Sprintf("%T", v))
			}
			shown = hide(string(b))
			if n, err := strconv.ParseInt(string(b), 10, 64); err == nil && n >= -jsonx.MaxSafeInteger && n <= jsonx.MaxSafeInteger {
				shown = n // (a whole number past that stays a text)
			}
		}
		if sensitiveKey(name) && !harmlessAttrs[name] && shown != nil {
			shown = redacted
		}
		out[mask.UTF8(name)] = shown
	}
	return out
}

// harmlessAttrs are attributes that src/trace itself sets, whose names only look like a secret's.
var harmlessAttrs = map[string]bool{"cache.key": true}
