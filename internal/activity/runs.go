package activity

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/lynjsx/lyn-go/internal/mask"
)

// The texts of docs/studio-api.md, the same in every Lyn port.
const (
	StillRunning = "Not run: it is still running"
	taskFailed   = "The task failed"
	taskDied     = "The task's process ended before it finished"
)

// LastRun is how a task's last run that ended went.
type LastRun struct {
	StartedAt  int64    `json:"startedAt"`
	Status     string   `json:"status"` // ran or failed
	DurationMs *float64 `json:"durationMs"`
	Error      *string  `json:"error"`
}

// NewLastRun describes a run that ended just now.
func NewLastRun(started time.Time, err error) LastRun {
	ms := Milliseconds(time.Since(started))
	run := LastRun{StartedAt: started.Unix(), Status: "ran", DurationMs: &ms}
	if err != nil {
		reason := Reason(err)
		run.Status, run.Error = "failed", &reason
	}
	return run
}

// Milliseconds is d with at most two decimals, as Studio's page shows it.
func Milliseconds(d time.Duration) float64 {
	return math.Round(float64(d)/float64(time.Millisecond)*100) / 100
}

// Reason is why a task failed, for Studio: its message without secrets, or that it has none.
func Reason(err error) string {
	if text := mask.Message(err.Error()); text != "" {
		return text
	}
	return taskFailed
}

// TaskState is what is known of a task's runs.
type TaskState struct {
	Running bool
	Last    *LastRun
}

// TaskID is what schedules/run takes: the task's position and name, so that the id of a task that was moved or renamed
// since finds nothing rather than another one.
func TaskID(index int, name string) string { return strconv.Itoa(index) + ":" + mask.UTF8(name) }

// TaskKeys is a key for each task that stays the same when another one is added or moved: its name, and which one of
// that name.
func TaskKeys(names []string) []string {
	seen := map[string]int{}
	keys := make([]string, len(names))
	for i, name := range names {
		seen[name]++
		sum := sha1.Sum([]byte(name + "\n" + strconv.Itoa(seen[name])))
		keys[i] = hex.EncodeToString(sum[:])
	}
	return keys
}

// Run is a run that goes on. It holds a lock that the system gives back when this process dies, so a run that never
// ends isn't taken for one that goes on.
type Run struct {
	store          *Store
	lock           *os.File
	file, task, at string
}

type keptRun struct {
	At         string   `json:"at"`
	Status     string   `json:"status"`
	DurationMs *float64 `json:"durationMs"`
	Error      *string  `json:"error"`
}

// RunStarted notes that the task with this key starts; nil when that can't be kept.
func (s *Store) RunStarted(task string) *Run {
	dir := s.folder("runs")
	if dir == "" {
		return nil
	}
	at := stamp(now())
	file := filepath.Join(dir, at+"-"+task+".run")
	lock, err := createLocked(file)
	if err != nil {
		return nil
	}
	_, _ = lock.WriteString("1") // empty: not locked yet
	return &Run{store: s, lock: lock, file: file, task: task, at: at}
}

// Ended notes how the run ended. tasks are the keys of all tasks there are: others are forgotten.
//
// The end goes into the run's own file first, which nobody else writes. When the list of all tasks can't be had soon (many
// runs end in the same moment, or somebody holds it), it stays there, and whoever writes the list next takes it over.
func (r *Run) Ended(last LastRun, tasks []string) {
	if r == nil {
		return
	}
	run := keptRun{At: r.at, Status: last.Status, DurationMs: last.DurationMs, Error: last.Error}
	if b, err := json.Marshal(run); err == nil {
		_, _ = r.lock.WriteAt(b, 0) // over the "1"
	}
	noted := r.store.remember(map[string]keptRun{r.task: run}, tasks)
	_ = r.lock.Close()
	if noted {
		_ = os.Remove(r.file)
		return
	}
	// One file for each task is enough, however long that goes on
	_, _, over := r.store.marks()
	for _, file := range over {
		if name := filepath.Base(file); strings.HasSuffix(name, "-"+r.task+".run") && name < filepath.Base(r.file) {
			_ = os.Remove(file)
		}
	}
}

// Runs is what is known of each task's runs, by key.
func (s *Store) Runs() map[string]TaskState {
	going, over, _ := s.marks()
	out := map[string]TaskState{}
	for task, run := range newest(s.lastRuns(), over) {
		micro, _ := strconv.ParseInt(run.At[:16], 10, 64)
		out[task] = TaskState{Last: &LastRun{StartedAt: micro / 1e6, Status: run.Status, DurationMs: run.DurationMs, Error: run.Error}}
	}
	for _, task := range going {
		out[task] = TaskState{Running: true, Last: out[task].Last}
	}
	return out
}

// Once takes the lock of Run now for the task with this key: ok is false while another process has it. Without a
// folder for locks there is none to wait for.
func Once(cacheDir, task string) (release func(), ok bool) {
	dir := New(cacheDir).folder("runs")
	if dir == "" {
		return func() {}, true
	}
	lock, err := openLocked(filepath.Join(dir, task+".lock"))
	if err != nil {
		return func() {}, false
	}
	return func() { _ = lock.Close() }, true
}

// lockWait is how long the end of a run waits for the list: enough on a busy computer.
const lockWait = 500 * time.Millisecond

// remember adds runs to the list of the last ones; false when that can't be done now.
func (s *Store) remember(runs map[string]keptRun, tasks []string) bool {
	var lock *os.File
	var err error
	for begun := time.Now(); ; {
		if lock, err = openLocked(filepath.Join(s.dir, "schedule.lock")); err == nil {
			break
		}
		if time.Since(begun) >= lockWait {
			return false // the task isn't held up for longer
		}
		time.Sleep(5 * time.Millisecond)
	}
	defer lock.Close()
	_, over, gone := s.marks()
	all := newest(newest(s.lastRuns(), over), runs)
	for task := range all {
		if !slices.Contains(tasks, task) {
			delete(all, task)
		}
	}
	if !write(filepath.Join(s.dir, "schedule.json"), all) {
		return false
	}
	for _, file := range gone {
		_ = os.Remove(file)
	}
	return true
}

var reAt = regexp.MustCompile(`^\d{16}-`)

// lastRuns is what schedule.json says; what can't be read isn't there.
func (s *Store) lastRuns() map[string]keptRun {
	all := map[string]keptRun{}
	if !readJSON(filepath.Join(s.dir, "schedule.json"), &all) || all == nil {
		return map[string]keptRun{}
	}
	for task, run := range all {
		if !run.valid() {
			delete(all, task)
		}
	}
	return all
}

func (r keptRun) valid() bool {
	return reAt.MatchString(r.At) && (r.Status == "ran" && r.Error == nil || r.Status == "failed" && r.Error != nil)
}

var reMark = regexp.MustCompile(`^(\d{16}-[0-9a-f]{8})-([0-9a-f]{40})\.run$`)

// marks reads the files of runs that aren't in the list yet: the tasks whose process still holds one, the last run of the
// others (its end is in the file, or its process died before it), and the files of those.
func (s *Store) marks() (going []string, over map[string]keptRun, gone []string) {
	over = map[string]keptRun{}
	for _, file := range files(filepath.Join(s.dir, "runs"), ".run") {
		m := reMark.FindStringSubmatch(filepath.Base(file))
		if m == nil {
			continue
		}
		switch held, text, err := lockHeld(file); {
		case err != nil: // it ended just now
		case held:
			going = append(going, m[2])
		case len(text) > 0: // (not one that is about to be locked)
			var run keptRun
			if json.Unmarshal(text, &run) != nil || run.At != m[1] || !run.valid() {
				reason := taskDied
				run = keptRun{At: m[1], Status: "failed", Error: &reason}
			}
			over[m[2]] = run // (the files are in the order of their times)
			gone = append(gone, file)
		}
	}
	return going, over, gone
}

// newest is of each task the run that started last.
func newest(runs, others map[string]keptRun) map[string]keptRun {
	for task, run := range others {
		if run.At > runs[task].At {
			runs[task] = run
		}
	}
	return runs
}
