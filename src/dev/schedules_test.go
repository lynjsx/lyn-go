package dev

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/internal/activity"
	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/schedule"
)

// Run now starts the app itself once more for one task: here that is this test program, whose TestMain is the app's
// main then. LYN_TEST_NOTES is the folder that the tasks write to and are told to go on in.
func TestMain(m *testing.M) {
	if lyn.InConsole() {
		if os.Getenv("LYN_TEST_APP") == "no console" {
			time.Sleep(time.Minute) // a main that starts its own server and never looks
		}
		if os.Getenv("LYN_TEST_APP") == "ends" {
			os.Exit(3)
		}
		if os.Getenv("LYN_TEST_APP") != "no tasks" {
			registerTestTasks(schedule.Default)
		}
		activity.ForTest("") // (a test program keeps nothing by itself)
		lyn.RunConsole()
	}
	os.Exit(m.Run())
}

const theSecret = "S3cr/et@1"

func note(file, text string) {
	f, err := os.OpenFile(filepath.Join(os.Getenv("LYN_TEST_NOTES"), file), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err == nil {
		_, _ = f.WriteString(text + "\n")
		_ = f.Close()
	}
}

func noted(file string) string {
	b, _ := os.ReadFile(filepath.Join(os.Getenv("LYN_TEST_NOTES"), file))
	return strings.TrimSpace(string(b))
}

// waitForGo lasts as long as the test wants, and not longer than its folder is there.
func waitForGo() {
	for dir := os.Getenv("LYN_TEST_NOTES"); ; {
		if _, err := os.Stat(dir); err != nil || fileExists(filepath.Join(dir, "go")) {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func registerTestTasks(s *schedule.Scheduler) {
	does := func(f func()) func(context.Context) error {
		return func(context.Context) error { f(); return nil }
	}
	const never = "0 0 31 2 *" // (the scheduler runs in this process)
	tokyo, _ := time.LoadLocation("Asia/Tokyo")
	s.Call("notes", does(func() { note("ran", "x"); fmt.Println("</script>printed"); fmt.Fprintln(os.Stderr, "said by a task") })).DailyAt("03:00").Describe("Old <files> go").Timezone(tokyo)
	s.Call("fails", func(context.Context) error { return errors.New("redis://app:" + theSecret + "@cache.internal said no") })
	s.Call("says nothing", func(context.Context) error { return errors.New("") })
	s.Call("panics", does(func() { panic("password=" + theSecret + " was wrong") }))
	s.Call("exits", does(func() { os.Exit(1) })).Cron(never)
	s.Call("exits well", does(func() { os.Exit(0) })).Cron(never)
	s.Call("waits", does(func() { note("waits", "started"); waitForGo(); note("waits", "ended") }))
	s.Call("twin", does(func() { note("twins", "first") }))
	s.Call("twin", does(func() { note("twins", "second") }))
	s.Call("alone", does(func() { note("alone", "started"); waitForGo() })).WithoutOverlapping()
	s.Call("who", func(ctx context.Context) error {
		note("who", fmt.Sprint(lyn.Request(ctx) == nil, " ", os.Getenv("LYN_DEV_PARENT")))
		return nil
	})
	s.Call(`名前 </script> "é"`, does(func() {})).Cron("0 0 31 2 *")
	s.Call("odd", does(func() {})).Cron("not a cron")
	s.Call("locked exit", does(func() { os.Exit(3) })).Cron(never).OnOneServer(noteLock{}).WithoutOverlapping()
	s.Call("killed", func(context.Context) error {
		self, err := os.FindProcess(os.Getpid())
		if err == nil {
			err = self.Kill()
		}
		time.Sleep(10 * time.Second)
		return err
	}).Cron(never)
}

// noteLock is a lock that several processes share: a file among the notes.
type noteLock struct{}

func (noteLock) file(key string) string {
	return filepath.Join(os.Getenv("LYN_TEST_NOTES"), "lock-"+strings.ReplaceAll(key, ":", "-"))
}

func (l noteLock) TryLock(_ context.Context, key string, _ time.Duration) (bool, error) {
	f, err := os.OpenFile(l.file(key), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return false, nil
	}
	return true, f.Close()
}

func (l noteLock) Unlock(_ context.Context, key string) error { return os.Remove(l.file(key)) }

// A task that ends its process doesn't keep the lock that the scheduler on every server asks for.
func TestRunNowGivesTheLockBack(t *testing.T) {
	s := taskStudio(t)
	for range 2 {
		if got := runNow(t, s, "13:locked exit"); got["status"] != "failed" || got["error"] != "The task ended its process (exit code 3)" {
			t.Errorf("a task that ends its process: %v", got)
		}
		if fileExists(noteLock{}.file("lyn:schedule:locked exit:overlap")) {
			t.Fatal("it is locked still")
		}
	}
	// Another server's run keeps its lock
	if ok, _ := (noteLock{}).TryLock(context.Background(), "lyn:schedule:locked exit:overlap", 0); !ok {
		t.Fatal("no lock")
	}
	if got := runNow(t, s, "13:locked exit"); got["status"] != "skipped" || !fileExists(noteLock{}.file("lyn:schedule:locked exit:overlap")) {
		t.Errorf("next to another server's: %v", got)
	}
	// Studio has stopped waiting when the process ends
	_ = noteLock{}.Unlock(context.Background(), "lyn:schedule:locked exit:overlap")
	old := runNowWait
	t.Cleanup(func() { runNowWait = old })
	runNowWait = time.Nanosecond
	if got := runNow(t, s, "13:locked exit"); got["status"] == "skipped" {
		t.Errorf("a long one: %v", got)
	}
	until(t, "its lock is given back", func() bool {
		_, going := s.runningNow.Load("13:locked exit")
		return !going
	})
	if fileExists(noteLock{}.file("lyn:schedule:locked exit:overlap")) {
		t.Error("it is locked still when nobody waited")
	}
}

func useSchedule(t *testing.T) *schedule.Scheduler {
	t.Helper()
	old := schedule.Default
	t.Cleanup(func() { schedule.Default = old })
	schedule.Default = schedule.New()
	return schedule.Default
}

// taskStudio is a Studio whose app has the tasks above.
func taskStudio(t *testing.T) *Studio {
	t.Helper()
	s := contractStudio(t)
	t.Setenv("LYN_TEST_NOTES", t.TempDir())
	registerTestTasks(useSchedule(t))
	t.Cleanup(activity.ForTest(s.cacheDir()))
	activity.New(s.cacheDir()).Renew()
	return s
}

func runNow(t *testing.T, s *Studio, id string) map[string]any {
	t.Helper()
	code, m, w := callStudio(t, s, "POST", "schedules/run", string(mustJSON(t, map[string]any{"id": id})), nil)
	if code != 200 {
		t.Fatalf("Run now of %s = %d %s", id, code, w.Body.String())
	}
	return m
}

func taskNamed(t *testing.T, s *Studio, id string) map[string]any {
	t.Helper()
	_, m, w := callStudio(t, s, "GET", "schedules", "", nil)
	for _, task := range m["tasks"].([]any) {
		if task := task.(map[string]any); task["id"] == id {
			return task
		}
	}
	t.Fatalf("no task %s in %s", id, w.Body.String())
	return nil
}

func until(t *testing.T, what string, that func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); !that(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("%s: not within 20 s", what)
		}
	}
}

// lyn serve reads the app's standard error to the end before it starts the next build: a task that goes on longer than
// the app must not hold it open.
func TestRunNowLeavesTheErrorPipeAlone(t *testing.T) {
	s := taskStudio(t)
	stdout, stderr := os.Stdout, os.Stderr
	t.Cleanup(func() { os.Stdout, os.Stderr = stdout, stderr })
	for secret, wants := range map[string]bool{"": true, "a secret": false} {
		t.Setenv(EnvDevProxySecret, secret)
		dir := t.TempDir()
		for name, to := range map[string]**os.File{"out": &os.Stdout, "err": &os.Stderr} {
			f, err := os.Create(filepath.Join(dir, name))
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			*to = f
		}
		m := runNow(t, s, "0:notes")
		os.Stdout, os.Stderr = stdout, stderr
		said := map[string]bool{}
		for _, name := range []string{"out", "err"} {
			b, _ := os.ReadFile(filepath.Join(dir, name))
			said[name] = strings.Contains(string(b), "said by a task")
		}
		if m["ok"] != true || said["err"] != wants || said["out"] == wants {
			t.Errorf("secret %q: %v, said in %v", secret, m, said)
		}
	}
}

func TestStudioListsTasks(t *testing.T) {
	s := taskStudio(t)
	task := taskNamed(t, s, "0:notes")
	tokyo, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		t.Skip(err)
	}
	now := time.Now().In(tokyo)
	next := time.Date(now.Year(), now.Month(), now.Day(), 3, 0, 0, 0, tokyo)
	if !next.After(now) {
		next = next.AddDate(0, 0, 1)
	}
	if got := string(mustJSON(t, task)); got != fmt.Sprintf(`{"description":"Old \u003cfiles\u003e go","expression":"0 3 * * *","id":"0:notes","lastRun":null,"name":"notes","nextRun":%d,"problem":null,"running":false,"timezone":"Asia/Tokyo"}`, next.Unix()) {
		t.Errorf("a task is %s", got)
	}
	never := taskNamed(t, s, `11:名前 </script> "é"`)
	if never["nextRun"] != nil || never["problem"] != nil || never["description"] != nil || never["timezone"] != nil {
		t.Errorf("31 February: never, and that is no problem: %v", never)
	}
	if odd := taskNamed(t, s, "12:odd"); odd["nextRun"] != nil || !strings.Contains(fmt.Sprint(odd["problem"]), "not a cron") {
		t.Errorf("a bad expression: %v", odd)
	}
	if _, m, _ := callStudio(t, s, "GET", "schedules", "", nil); m["scope"] != "shared" {
		t.Errorf("scope %v", m["scope"])
	}
	schedule.Default = schedule.New()
	if _, m, w := callStudio(t, s, "GET", "schedules", "", nil); len(m["tasks"].([]any)) != 0 {
		t.Errorf("no tasks: %s", w.Body.String())
	}
}

func TestRunNow(t *testing.T) {
	s := taskStudio(t)
	t.Setenv("LYN_DEV_PARENT", "1")
	if got := runNow(t, s, "0:notes"); got["ok"] != true || got["status"] != "ran" || got["error"] != nil || got["durationMs"] == nil || noted("ran") != "x" {
		t.Errorf("a task that works: %v, it wrote %q", got, noted("ran"))
	}
	last := taskNamed(t, s, "0:notes")["lastRun"].(map[string]any)
	if at := last["startedAt"].(float64); last["status"] != "ran" || last["error"] != nil || last["durationMs"] == nil || time.Now().Unix()-int64(at) > 60 {
		t.Errorf("its last run: %v", last)
	}
	died := "The task ended its process (exit code %d)"
	for id, want := range map[string]string{
		"1:fails": "redis://••••••••@cache.internal said no", "2:says nothing": "The task failed",
		"3:panics": `schedule: task "panics" panicked: password=•••••••• was wrong`,
		"4:exits":  fmt.Sprintf(died, 1), "5:exits well": fmt.Sprintf(died, 0),
	} {
		if got := runNow(t, s, id); got["ok"] != false || got["status"] != "failed" || got["error"] != want {
			t.Errorf("%s: %v, not %s", id, got, want)
		}
		if strings.HasPrefix(want, "The task ended") {
			want = "The task's process ended before it finished"
		}
		if last := taskNamed(t, s, id)["lastRun"].(map[string]any); last["status"] != "failed" || last["error"] != want {
			t.Errorf("%s: its last run is %v", id, last)
		}
	}
	if runtime.GOOS != "windows" { // (which knows no signals)
		if got := runNow(t, s, "14:killed"); got["status"] != "failed" || got["error"] != "The task ended its process (signal: killed)" {
			t.Errorf("a task that is killed: %v", got)
		}
	}
	runNow(t, s, "10:who")
	if noted("who") != "true" {
		t.Errorf("a task has no request, and isn't the dev server's child: %q", noted("who"))
	}
	// Two of one name are two tasks
	runNow(t, s, "8:twin")
	if noted("twins") != "second" || taskNamed(t, s, "7:twin")["lastRun"] != nil || taskNamed(t, s, "8:twin")["lastRun"] == nil {
		t.Errorf("the second twin: %q", noted("twins"))
	}
	// A bad expression or one that is never due doesn't keep a task from being run by hand
	for _, id := range []string{`11:名前 </script> "é"`, "12:odd"} {
		if got := runNow(t, s, id); got["status"] != "ran" {
			t.Errorf("%s: %v", id, got)
		}
	}
	// Nothing of the runs is left behind
	if left, _ := filepath.Glob(filepath.Join(s.cacheDir(), "studio", "runs", "*.run")); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}

func TestRunNowTwiceAtOnce(t *testing.T) {
	s := taskStudio(t)
	other := NewStudio(s.RootDir, s.App) // another server of the same project
	results := make(chan map[string]any, 3)
	var wg sync.WaitGroup
	for i, at := range []*Studio{s, s, other} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if i > 0 {
				until(t, "the first run", func() bool { return noted("waits") != "" })
			}
			results <- runNow(t, at, "6:waits")
		}()
	}
	until(t, "the second and the third", func() bool { return len(results) == 2 })
	for range 2 {
		if got := <-results; got["ok"] != false || got["status"] != "skipped" || got["error"] != "Not run: it is still running" || got["durationMs"] != nil {
			t.Errorf("a second run now: %v", got)
		}
	}
	if task := taskNamed(t, s, "6:waits"); task["running"] != true || task["lastRun"] != nil {
		t.Errorf("while it runs: %v", task)
	}
	// Another task isn't held up
	if got := runNow(t, s, "0:notes"); got["status"] != "ran" {
		t.Errorf("another task: %v", got)
	}
	note("go", "")
	wg.Wait()
	if got := <-results; got["status"] != "ran" || noted("waits") != "started\nended" {
		t.Errorf("the first: %v, %q", got, noted("waits"))
	}
	if task := taskNamed(t, s, "6:waits"); task["running"] != false || task["lastRun"] == nil {
		t.Errorf("afterwards: %v", task)
	}
}

func TestRunNowOfATaskThatTakesLong(t *testing.T) {
	s := taskStudio(t)
	old := runNowWait
	t.Cleanup(func() { runNowWait = old })
	runNowWait = 10 * time.Millisecond
	giveUp := time.AfterFunc(20*time.Second, func() { note("go", "") })
	t.Cleanup(func() { giveUp.Stop() }) // (it would write in another test's folder, or in this one)
	got := runNow(t, s, "6:waits")
	if got["ok"] != true || got["status"] != "running" || got["error"] != nil || got["durationMs"] != nil {
		t.Errorf("a long one: %v", got)
	}
	until(t, "it started", func() bool { return noted("waits") == "started" })
	if got := runNow(t, s, "6:waits"); got["status"] != "skipped" {
		t.Errorf("once more: %v", got)
	}
	note("go", "")
	until(t, "it is known that it ended", func() bool { return taskNamed(t, s, "6:waits")["lastRun"] != nil })
	if noted("waits") != "started\nended" {
		t.Errorf("it didn't go on: %q", noted("waits"))
	}
	runNowWait = old
	until(t, "it can be run again", func() bool { return runNow(t, s, "6:waits")["status"] == "ran" })
}

// WithoutOverlapping keeps Run now and the scheduler apart where they share a lock.
func TestRunNowNextToTheScheduler(t *testing.T) {
	s := taskStudio(t)
	alone := schedule.Default.Tasks()[9]
	ended := make(chan struct{})
	go func() { defer close(ended); _ = schedule.Default.RunDue(context.Background(), time.Now()) }()
	until(t, "the scheduler runs it", func() bool { return noted("alone") == "started" })
	if ran, err := alone.RunNow(context.Background()); ran || err != nil {
		t.Errorf("it ran next to the scheduler's: %v %v", ran, err)
	}
	if task := taskNamed(t, s, "9:alone"); task["running"] != true {
		t.Errorf("the scheduler's run is shown: %v", task)
	}
	note("go", "")
	<-ended
	// In the same minute by hand, too: that is what the button is for
	if got := runNow(t, s, "9:alone"); got["status"] != "ran" || noted("alone") != "started\nstarted" {
		t.Errorf("in the same minute: %v %q", got, noted("alone"))
	}
}

func TestRunNowWithoutTheAppsHelp(t *testing.T) {
	s := taskStudio(t)
	oldReady, oldProgram := runNowReady, runNowProgram
	t.Cleanup(func() { runNowReady, runNowProgram = oldReady, oldProgram })
	for app, want := range map[string]string{
		"ends":     "The app ended before it ran the task (exit code 3)",
		"no tasks": "doesn't know this task",
	} {
		t.Setenv("LYN_TEST_APP", app)
		if got := runNow(t, s, "0:notes"); got["status"] != "failed" || !strings.Contains(fmt.Sprint(got["error"]), want) {
			t.Errorf("an app that %s: %v", app, got)
		}
	}
	t.Setenv("LYN_TEST_APP", "no console")
	runNowReady = 50 * time.Millisecond
	if got := runNow(t, s, "0:notes"); got["status"] != "failed" || !strings.Contains(fmt.Sprint(got["error"]), "lyn.RunConsole()") {
		t.Errorf("an app that never looks: %v", got)
	}
	runNowReady = oldReady
	runNowProgram = func() (string, error) { return filepath.Join(s.RootDir, "gone"), nil }
	if got := runNow(t, s, "0:notes"); got["status"] != "failed" || got["error"] == nil {
		t.Errorf("a program that isn't there any more: %v", got)
	}
	runNowProgram = func() (string, error) { return "", errors.New("no such program") }
	if got := runNow(t, s, "0:notes"); got["status"] != "failed" || got["error"] != "no such program" {
		t.Errorf("no program: %v", got)
	}
	runNowProgram = oldProgram
	t.Setenv("LYN_TEST_APP", "")
	if got := runNow(t, s, "0:notes"); got["status"] != "ran" || noted("ran") != "x" {
		t.Errorf("afterwards: %v %q", got, noted("ran"))
	}
	if runtime.GOOS != "windows" {
		if left, _ := filepath.Glob(filepath.Join(os.TempDir(), "lyn-run-now-*")); len(left) > 0 {
			t.Logf("folders of runs: %v", left) // (another test program's, maybe)
		}
	}
}

func TestRunNowTakesOnlyItsOwnIDs(t *testing.T) {
	s := taskStudio(t)
	for _, body := range []string{`{}`, `{"id":null}`, `{"id":""}`} {
		if code, m, _ := callStudio(t, s, "POST", "schedules/run", body, nil); code != 400 || m["error"] != "An id is required" {
			t.Errorf("%s = %d %v", body, code, m)
		}
	}
	for _, body := range []string{`{"id":0}`, `{"id":-1}`, `{"id":"0"}`, `{"id":"1:notes"}`, `{"id":"0:notes\u0000"}`, `{"id":9007199254740993}`, `{"id":"../../.env"}`} {
		if code, m, _ := callStudio(t, s, "POST", "schedules/run", body, nil); code != 404 || m["error"] != "No task has this id" {
			t.Errorf("%s = %d %v", body, code, m)
		}
	}
	for _, body := range []string{`{"id":[]}`, `{"id":["0:notes"]}`, `{"id":{}}`, `{"id":true}`} {
		if code, m, _ := callStudio(t, s, "POST", "schedules/run", body, nil); code != 422 || !strings.Contains(fmt.Sprint(m["error"]), `"id"`) {
			t.Errorf("%s = %d %v", body, code, m)
		}
	}
	if noted("ran") != "" {
		t.Error("something ran")
	}
}

// `lyn serve` with a real app: a task run by hand in its own process sends a mail, Studio shows both; and a task that
// goes on while the app is built anew neither holds that up nor ends.
func TestActivityOfARealApp(t *testing.T) {
	dir := makeMinimalBuildableApp(t)
	t.Setenv("TMPDIR", t.TempDir()) // (a server that a build replaces leaves the folder of its last run)
	main := `package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/dev"
	"github.com/lynjsx/lyn-go/src/mail"
	"github.com/lynjsx/lyn-go/src/schedule"
)

func note(text string) { _ = os.WriteFile(text, nil, 0o644) }

func main() {
	schedule.Default.Call("report", func(ctx context.Context) error {
		fmt.Println("printed by a task")
		return mail.New().AddTo("ann@example.com").SetSubject("The report").Send(ctx)
	}).DailyAt("03:00")
	schedule.Default.Call("slow", func(context.Context) error {
		note("started")
		for i := 0; i < 6000; i++ {
			if _, err := os.Stat("go"); err == nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		fmt.Fprintln(os.Stderr, "a slow task ends")
		note("ended")
		return nil
	}).DailyAt("04:00")
	app := lyn.FromConfig("lyn.json")
	dev.NewStudio(".", app)
	app.MustRun()
}
`
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(main), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(activity.ForTest(filepath.Join(dir, ".lyn-cache"))) // (lyn serve isn't a test run)
	ln, port := listenLocal(t)
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- Serve(ctx, ServeOptions{Target: dir, Listener: ln, Hot: true}) }()
	defer func() { cancel(); <-served }()
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	api := func(action, body string) map[string]any {
		t.Helper()
		method := "GET"
		if body != "" {
			method = "POST"
		}
		r, _ := http.NewRequest(method, base+"/_lyn/studio/api/"+action, strings.NewReader(body))
		r.Header.Set("X-Lyn-Studio", "1")
		res, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var m map[string]any
		_ = json.NewDecoder(res.Body).Decode(&m)
		return m
	}
	if !waitHTTP(t, base+"/", nil, func(c int, b string) bool { return c == 200 && strings.Contains(b, "DevServer V1") }, 60*time.Second) {
		t.Fatal("the app doesn't start")
	}
	if got := api("schedules/run", `{"id":"0:report"}`); got["status"] != "ran" {
		t.Fatalf("report: %v", got)
	}
	if mails := api("mail", "")["messages"].([]any); len(mails) != 1 || mails[0].(map[string]any)["subject"] != "The report" {
		t.Errorf("mails %v", mails)
	}
	if task := api("schedules", "")["tasks"].([]any)[0].(map[string]any); task["lastRun"] == nil {
		t.Errorf("the run isn't known: %v", task)
	}
	slow := make(chan struct{})
	go func() {
		defer close(slow)
		if res, err := http.DefaultClient.Do(func() *http.Request {
			r, _ := http.NewRequest("POST", base+"/_lyn/studio/api/schedules/run", strings.NewReader(`{"id":"1:slow"}`))
			r.Header.Set("X-Lyn-Studio", "1")
			return r
		}()); err == nil {
			_ = res.Body.Close()
		}
	}()
	until(t, "the slow task", func() bool { return fileExists(filepath.Join(dir, "started")) })
	page := "package pages\n\nimport \"github.com/lynjsx/lyn-go/lyn\"\n\nfunc Index() lyn.Node {\n\treturn (<h1>DevServer V2</h1>)\n}\n"
	if err := os.WriteFile(filepath.Join(dir, "ui", "pages", "index.lyng"), []byte(page), 0o644); err != nil {
		t.Fatal(err)
	}
	if !waitHTTP(t, base+"/", nil, func(c int, b string) bool { return c == 200 && strings.Contains(b, "DevServer V2") }, 60*time.Second) {
		t.Error("a task that goes on holds up the build")
	}
	<-slow // (its server is gone)
	if tasks := api("schedules", "")["tasks"].([]any); tasks[1].(map[string]any)["running"] != true {
		t.Errorf("the new server doesn't see that it runs: %v", tasks[1])
	}
	if got := api("schedules/run", `{"id":"1:slow"}`); got["status"] != "skipped" {
		t.Errorf("once more: %v", got)
	}
	if err := os.WriteFile(filepath.Join(dir, "go"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	until(t, "the slow task ends", func() bool {
		last := api("schedules", "")["tasks"].([]any)[1].(map[string]any)["lastRun"]
		return last != nil && last.(map[string]any)["status"] == "ran"
	})
	if !fileExists(filepath.Join(dir, "ended")) {
		t.Error("it didn't end")
	}
}

// What a server that died left of its runs goes with a later run; a run of today, or of a server that lives, stays.
func TestFoldersOfDeadServersAreRemoved(t *testing.T) {
	dir, now := t.TempDir(), time.Now()
	const gone = 1<<31 - 1 // no process has this number
	for name, old := range map[string]time.Duration{
		fmt.Sprintf("%s%d-old", runNowFolder, gone): 25 * time.Hour, fmt.Sprintf("%s%d-new", runNowFolder, gone): time.Hour,
		fmt.Sprintf("%s%d-mine", runNowFolder, os.Getpid()): 48 * time.Hour, runNowFolder + "older": 48 * time.Hour, "other": 48 * time.Hour,
	} {
		folder := filepath.Join(dir, name)
		if err := errors.Join(os.Mkdir(folder, 0o700), os.WriteFile(filepath.Join(folder, "run.json"), nil, 0o600), os.Chtimes(folder, now.Add(-old), now.Add(-old))); err != nil {
			t.Fatal(err)
		}
	}
	dropLeftRuns(dir, now)
	left, _ := os.ReadDir(dir)
	var names []string
	for _, e := range left {
		names = append(names, strings.TrimPrefix(e.Name(), runNowFolder))
	}
	if got, want := strings.Join(names, " "), fmt.Sprintf("%d-new %d-mine other", gone, os.Getpid()); got != want && got != fmt.Sprintf("%d-mine %d-new other", os.Getpid(), gone) {
		t.Errorf("left: %s", got)
	}
}
