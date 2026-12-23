package schedule

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os/exec"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lynjsx/lyn-go/internal/activity"
	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/queue"
)

// Locker is a minimal distributed lock used by Task.OnOneServer and by
// WithoutOverlapping across instances. TryLock must atomically acquire key for
// ttl and report whether it was acquired (an add-if-absent with expiry, e.g.
// Redis SET NX PX); Unlock releases it.
type Locker interface {
	TryLock(ctx context.Context, key string, ttl time.Duration) (bool, error)
	Unlock(ctx context.Context, key string) error
}

// Logf receives scheduler diagnostics (invalid schedules, recovered task panics,
// lock failures). It defaults to log.Printf; set it to nil to silence output.
var Logf = log.Printf

func logf(format string, args ...any) {
	if fn := Logf; fn != nil {
		fn(format, args...)
	}
}

// Task represents a single scheduled recurring task.
type Task struct {
	Name        string
	Description string
	Expr        string                          // 5-field cron: min hour dom month dow
	Fn          func(ctx context.Context) error `json:"-"`
	NoOverlap   bool
	Location    *time.Location
	LastRun     time.Time
	LastError   string

	// OverlapTTL bounds the cross-instance WithoutOverlapping lock when a Locker
	// is configured with OnOneServer (default 24h), so a crashed instance
	// cannot hold it forever.
	OverlapTTL time.Duration `json:"-"`

	locker  Locker
	cfgErr  error
	running atomic.Bool
	mu      sync.Mutex // guards LastRun, LastError and last

	sched *Scheduler
	going atomic.Int32 // runs in this process
	last  *activity.LastRun
}

// Fluent schedule helpers matching Laravel's task scheduler.
func (t *Task) Describe(desc string) *Task        { t.Description = desc; return t }
func (t *Task) EveryMinute() *Task                { return t.setExpr("* * * * *") }
func (t *Task) EveryFiveMinutes() *Task           { return t.setExpr("*/5 * * * *") }
func (t *Task) EveryTenMinutes() *Task            { return t.setExpr("*/10 * * * *") }
func (t *Task) EveryFifteenMinutes() *Task        { return t.setExpr("*/15 * * * *") }
func (t *Task) Hourly() *Task                     { return t.setExpr("0 * * * *") }
func (t *Task) Daily() *Task                      { return t.setExpr("0 0 * * *") }
func (t *Task) Weekly() *Task                     { return t.setExpr("0 0 * * 0") }
func (t *Task) Cron(expr string) *Task            { return t.setExpr(expr) }
func (t *Task) WithoutOverlapping() *Task         { t.NoOverlap = true; return t }
func (t *Task) Timezone(loc *time.Location) *Task { t.Location = loc; return t }

// OnOneServer makes the task run on only one instance per scheduled minute:
// before running, the scheduler acquires a per-minute lock from l and skips the
// run when another instance already holds it. When combined with
// WithoutOverlapping, l is also used for a cross-instance overlap lock.
func (t *Task) OnOneServer(l Locker) *Task { t.locker = l; return t }

func (t *Task) setExpr(expr string) *Task {
	t.Expr = expr
	t.cfgErr = nil
	return t
}

func (t *Task) fail(err error) *Task {
	t.cfgErr = err
	logf("schedule: task %q: %v (task will not run)", t.Name, err)
	return t
}

// Err reports why the task's schedule is invalid (a malformed DailyAt/WeeklyOn
// time or cron expression), or nil. A task with a non-nil Err never runs.
func (t *Task) Err() error {
	if t.cfgErr != nil {
		return t.cfgErr
	}
	if err := ValidateCron(t.Expr); err != nil {
		return fmt.Errorf("schedule: task %q: %w", t.Name, err)
	}
	return nil
}

// parseHHMM strictly parses a 24-hour "HH:MM" (or "H:MM") time.
func parseHHMM(hhmm string) (int, int, error) {
	h, m, ok := strings.Cut(strings.TrimSpace(hhmm), ":")
	if !ok || len(h) < 1 || len(h) > 2 || len(m) != 2 || !isDigits(h) || !isDigits(m) {
		return 0, 0, fmt.Errorf("schedule: invalid time %q (want 24-hour HH:MM)", hhmm)
	}
	hi, _ := strconv.Atoi(h)
	mi, _ := strconv.Atoi(m)
	if hi > 23 || mi > 59 {
		return 0, 0, fmt.Errorf("schedule: invalid time %q (out of range)", hhmm)
	}
	return hi, mi, nil
}

func isDigits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return s != ""
}

// DailyAt schedules the task every day at "HH:MM" (24-hour). An invalid time is
// recorded on the task (see Err) and the task never runs.
func (t *Task) DailyAt(hhmm string) *Task {
	hi, mi, err := parseHHMM(hhmm)
	if err != nil {
		return t.fail(err)
	}
	return t.setExpr(fmt.Sprintf("%d %d * * *", mi, hi))
}

// WeeklyOn schedules the task every week on dow (0=Sunday..6=Saturday, 7=Sunday)
// at "HH:MM" (24-hour; "" means 00:00). Invalid input is recorded (see Err).
func (t *Task) WeeklyOn(dow int, hhmm string) *Task {
	if dow < 0 || dow > 7 {
		return t.fail(fmt.Errorf("schedule: invalid day of week %d (want 0-7)", dow))
	}
	if hhmm == "" {
		return t.setExpr(fmt.Sprintf("0 0 * * %d", dow))
	}
	hi, mi, err := parseHHMM(hhmm)
	if err != nil {
		return t.fail(err)
	}
	return t.setExpr(fmt.Sprintf("%d %d * * %d", mi, hi, dow))
}

// Weekdays restricts the task's day-of-week cron field to Monday-Friday (1-5).
func (t *Task) Weekdays() *Task { return t.spliceField(4, "1-5") }

// Weekends restricts the task's day-of-week cron field to Sunday and Saturday (0,6).
func (t *Task) Weekends() *Task { return t.spliceField(4, "0,6") }

func (t *Task) spliceField(idx int, val string) *Task {
	fields := strings.Fields(t.Expr)
	if len(fields) != 5 {
		fields = []string{"*", "*", "*", "*", "*"}
	}
	fields[idx] = val
	t.Expr = strings.Join(fields, " ")
	return t
}

// IsDue reports whether the task should run at the wall-clock minute of at (in
// the task's Location). A task with an invalid schedule (Err != nil) is never due.
//
// Daylight-saving semantics follow Vixie cron: for tasks with a fixed hour
// (hour field not starting with "*"), a local time repeated by a fall-back
// transition runs only at its first occurrence, and local times skipped by a
// spring-forward transition run once at the first minute after the gap.
// Interval tasks (hour field "*" or "*/n") simply follow the wall clock.
func (t *Task) IsDue(at time.Time) bool {
	if t.Err() != nil {
		return false
	}
	if t.Location != nil {
		at = at.In(t.Location)
	}
	at = at.Truncate(time.Minute)
	fields := strings.Fields(t.Expr)
	fixedHour := !strings.HasPrefix(fields[1], "*")
	if MatchCron(t.Expr, at) {
		return !(fixedHour && isRepeatedWallTime(at))
	}
	if !fixedHour {
		return false
	}
	// Spring-forward: run tasks whose local time was skipped by the gap.
	prev := at.Add(-time.Minute)
	gapStart := wallUTC(prev).Add(time.Minute)
	gapEnd := wallUTC(at)
	for w := gapStart; w.Before(gapEnd); w = w.Add(time.Minute) {
		if MatchCron(t.Expr, w) {
			return true
		}
	}
	return false
}

// wallUTC returns t's local wall-clock fields re-expressed as a UTC instant, so
// consecutive wall-clock minutes can be enumerated without DST effects.
func wallUTC(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), 0, 0, time.UTC)
}

// isRepeatedWallTime reports whether at's local wall-clock time already occurred
// earlier with a larger UTC offset (the second pass through a fall-back hour).
func isRepeatedWallTime(at time.Time) bool {
	_, offNow := at.Zone()
	_, offBefore := at.Add(-3 * time.Hour).Zone()
	d := offBefore - offNow
	if d <= 0 {
		return false
	}
	earlier := at.Add(-time.Duration(d) * time.Second)
	_, offEarlier := earlier.Zone()
	return offEarlier == offBefore && wallUTC(earlier).Equal(wallUTC(at))
}

// Scheduler manages registered recurring tasks.
type Scheduler struct {
	// MaxCatchUp bounds how many missed minutes Tick replays after a stall
	// (default 60). Older missed minutes are dropped.
	MaxCatchUp int

	mu       sync.RWMutex
	tasks    []*Task
	lastTick time.Time // last absolute minute processed by Tick
	wg       sync.WaitGroup
}

// Default is the global Scheduler.
var Default = New()

func New() *Scheduler { return &Scheduler{} }

// Call registers a named scheduled task.
func (s *Scheduler) Call(name string, fn func(ctx context.Context) error) *Task {
	t := &Task{Name: name, Expr: "* * * * *", Fn: fn, sched: s}
	s.mu.Lock()
	s.tasks = append(s.tasks, t)
	s.mu.Unlock()
	return t
}

// Job registers a scheduled task that dispatches a queue job onto queue.Default.
func (s *Scheduler) Job(name string, job any, opts ...queue.DispatchOption) *Task {
	optCopy := append([]queue.DispatchOption(nil), opts...)
	t := s.Call(name, func(ctx context.Context) error {
		_, err := queue.Dispatch(ctx, job, optCopy...)
		return err
	})
	t.Description = fmt.Sprintf("Dispatch queue job %T", job)
	return t
}

// Command registers a scheduled task that executes a shell/OS command via exec.CommandContext.
func (s *Scheduler) Command(name string, bin string, args ...string) *Task {
	argCopy := append([]string(nil), args...)
	t := s.Call(name, func(ctx context.Context) error {
		cmd := exec.CommandContext(ctx, bin, argCopy...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			msg := strings.TrimSpace(string(out))
			if msg != "" {
				return fmt.Errorf("schedule command %q failed: %w: %s", bin, err, msg)
			}
			return fmt.Errorf("schedule command %q failed: %w", bin, err)
		}
		return nil
	})
	t.Description = strings.TrimSpace(bin + " " + strings.Join(argCopy, " "))
	return t
}

// Tasks returns all registered scheduled tasks.
func (s *Scheduler) Tasks() []*Task {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]*Task, len(s.tasks))
	copy(out, s.tasks)
	return out
}

// Errors returns the configuration errors of all tasks with an invalid schedule,
// keyed by task name. Such tasks never run.
func (s *Scheduler) Errors() map[string]error {
	out := map[string]error{}
	for _, t := range s.Tasks() {
		if err := t.Err(); err != nil {
			out[t.Name] = err
		}
	}
	return out
}

// Err joins the configuration errors of all tasks (nil when every schedule is valid).
func (s *Scheduler) Err() error {
	var errs []error
	for _, t := range s.Tasks() {
		if err := t.Err(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// run executes t for the scheduled minute now, honouring overlap and
// one-server locks and converting panics into errors. ran is false when the run
// was skipped. A lock that can't be asked for is a run that failed.
func (t *Task) run(ctx context.Context, now time.Time) (ran bool, err error) {
	release, ok := t.lockInProcess()
	if !ok {
		return false, nil
	}
	if t.locker != nil {
		key := "lyn:schedule:" + t.Name + ":" + now.UTC().Format("200601021504")
		ok, err := t.locker.TryLock(ctx, key, time.Hour)
		if err != nil || !ok {
			release()
			return err != nil, t.notLocked(now, "lock", err)
		}
	}
	unlock, ok, err := t.lockEverywhere(ctx)
	if err != nil || !ok {
		release()
		return err != nil, t.notLocked(now, "overlap lock", err)
	}
	return true, t.call(ctx, now, unlock, release)
}

// notLocked notes a run that failed because its lock couldn't be asked for. Without an error somebody else has the lock.
func (t *Task) notLocked(now time.Time, what string, err error) error {
	if err == nil {
		return nil
	}
	err = fmt.Errorf("schedule: %s: %w", what, err)
	last := activity.NewLastRun(time.Now(), err)
	t.mu.Lock()
	t.last = &last
	t.mu.Unlock()
	t.setResult(now, err)
	return err
}

// RunNow runs t once, whatever its schedule says, as Lyn Studio's Run now does. It takes the lock against overlapping
// (WithoutOverlapping) as the scheduler does; ran is false when that is taken. It doesn't count as the run of this
// minute: the scheduler still runs the task when it is due.
func (t *Task) RunNow(ctx context.Context) (ran bool, err error) {
	return t.runNow(ctx, func() {})
}

// runNow is RunNow that calls locked when it holds the lock across instances.
func (t *Task) runNow(ctx context.Context, locked func()) (ran bool, err error) {
	release, ok := t.lockInProcess()
	if !ok {
		return false, nil
	}
	unlock, ok, err := t.lockEverywhere(ctx)
	if err != nil {
		release()
		return false, fmt.Errorf("schedule: overlap lock: %w", err)
	}
	if !ok {
		release()
		return false, nil
	}
	if t.NoOverlap && t.locker != nil {
		locked()
	}
	return true, t.call(ctx, time.Now(), unlock, release)
}

// lockInProcess is WithoutOverlapping's lock within this process.
func (t *Task) lockInProcess() (release func(), ok bool) {
	if !t.NoOverlap {
		return func() {}, true
	}
	if !t.running.CompareAndSwap(false, true) {
		return nil, false
	}
	return func() { t.running.Store(false) }, true
}

func (t *Task) overlapKey() string { return "lyn:schedule:" + t.Name + ":overlap" }

// GiveBackLock ends the lock against overlapping across instances of a run whose process ended without doing that (it
// called os.Exit or crashed): the task would count as running for OverlapTTL. Lyn Studio calls it after a Run now. A run of
// this process keeps its lock.
func (t *Task) GiveBackLock(ctx context.Context) error {
	if !t.NoOverlap || t.locker == nil {
		return nil
	}
	release, ok := t.lockInProcess()
	if !ok {
		return nil
	}
	defer release()
	return t.locker.Unlock(ctx, t.overlapKey())
}

// lockEverywhere is WithoutOverlapping's lock across instances, when a Locker is configured.
func (t *Task) lockEverywhere(ctx context.Context) (unlock func(), ok bool, err error) {
	if !t.NoOverlap || t.locker == nil {
		return func() {}, true, nil
	}
	key := t.overlapKey()
	ttl := t.OverlapTTL
	if ttl <= 0 {
		ttl = 24 * time.Hour
	}
	if ok, err = t.locker.TryLock(ctx, key, ttl); err != nil || !ok {
		return nil, false, err
	}
	return func() {
		if uerr := t.locker.Unlock(context.WithoutCancel(ctx), key); uerr != nil {
			logf("schedule: task %q: unlock: %v", t.Name, uerr)
		}
	}, true, nil
}

// call runs the task's function and notes how that went, for Studio too. It gives the locks back before the run shows as
// ended: who sees that may start the next one.
func (t *Task) call(ctx context.Context, now time.Time, giveBack ...func()) (err error) {
	started := time.Now()
	t.going.Add(1)
	var run *activity.Run
	keys, own := t.keys()
	if store := activity.Keeping(); store != nil && own != "" {
		run = store.RunStarted(own)
	}
	ended := false
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("schedule: task %q panicked: %v", t.Name, r)
			logf("%v\n%s", err, debug.Stack())
		} else if !ended {
			err = fmt.Errorf("schedule: task %q ended its goroutine", t.Name) // runtime.Goexit: nobody gets err
		}
		last := activity.NewLastRun(started, err)
		for _, unlock := range giveBack {
			unlock()
		}
		run.Ended(last, keys)
		t.mu.Lock()
		t.last = &last
		t.mu.Unlock()
		t.setResult(now, err)
		t.going.Add(-1)
	}()
	err = t.Fn(ctx)
	ended = true
	return err
}

// keys are the keys of all tasks of t's scheduler in Studio's store, and t's own.
func (t *Task) keys() (all []string, own string) {
	if t.sched == nil {
		return nil, ""
	}
	tasks := t.sched.Tasks()
	names := make([]string, len(tasks))
	for i, task := range tasks {
		names[i] = task.Name
	}
	all = activity.TaskKeys(names)
	for i, task := range tasks {
		if task == t {
			own = all[i]
		}
	}
	return all, own
}

func (t *Task) setResult(now time.Time, err error) {
	t.mu.Lock()
	t.LastRun = now
	if err != nil {
		t.LastError = err.Error()
	} else {
		t.LastError = ""
	}
	t.mu.Unlock()
}

// Last is the time and the error of the last run in this process, as LastRun and LastError hold them. Unlike those it
// may be read while the task runs.
func (t *Task) Last() (at time.Time, failed string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.LastRun, t.LastError
}

// NextRun is the first minute after from in which the task is due (IsDue). ok is false when there is none within four
// years, or the schedule is invalid.
func (t *Task) NextRun(from time.Time) (at time.Time, ok bool) {
	if t.Err() != nil {
		return time.Time{}, false
	}
	loc := from.Location()
	if t.Location != nil {
		loc = t.Location
	}
	fields := strings.Fields(t.Expr)
	day := "* * " + strings.Join(fields[2:], " ")
	at = from.In(loc).Truncate(time.Minute).Add(time.Minute)
	for last := at.AddDate(4, 0, 1); at.Before(last); {
		// Six hours at a time: none of their minutes is due when none of their days can match
		until, possible := at.Add(6*time.Hour), false
		for d := wallUTC(at.Add(-time.Minute)); !d.After(wallUTC(until)); d = d.Add(6 * time.Hour) {
			possible = possible || MatchCron(day, d)
		}
		if possible = possible || MatchCron(day, wallUTC(until)); !possible {
			at = until
			continue
		}
		for ; at.Before(until); at = at.Add(time.Minute) {
			if t.IsDue(at) {
				return at, true
			}
		}
	}
	return time.Time{}, false
}

// State is what Lyn Studio shows of the task's runs in this process.
func (t *Task) State() activity.TaskState {
	t.mu.Lock()
	defer t.mu.Unlock()
	return activity.TaskState{Running: t.going.Load() > 0, Last: t.last}
}

// RunDue synchronously executes all tasks due at now and waits for them,
// returning any errors keyed by task name (used by `lyn schedule:run`).
// Task panics are recovered and reported as errors.
func (s *Scheduler) RunDue(ctx context.Context, now time.Time) map[string]error {
	var (
		mu   sync.Mutex
		errs = map[string]error{}
		wg   sync.WaitGroup
	)
	for _, task := range s.Tasks() {
		if !task.IsDue(now) {
			continue
		}
		wg.Add(1)
		go func(t *Task) {
			defer wg.Done()
			if ran, err := t.run(ctx, now); ran && err != nil {
				mu.Lock()
				errs[t.Name] = err
				mu.Unlock()
			}
		}(task)
	}
	wg.Wait()
	return errs
}

// Tick processes every absolute minute since the previous Tick up to now
// (bounded by MaxCatchUp), launching due tasks detached so a slow task never
// delays later minutes. Each absolute minute is processed at most once per
// Scheduler, so repeated or late ticks never run a task twice for the same
// minute. The first Tick processes only now's minute. Use Wait to wait for the
// launched tasks.
func (s *Scheduler) Tick(ctx context.Context, now time.Time) {
	cur := now.Truncate(time.Minute)
	s.mu.Lock()
	from := cur
	if !s.lastTick.IsZero() {
		from = s.lastTick.Add(time.Minute)
	}
	if !cur.After(s.lastTick) {
		s.mu.Unlock()
		return
	}
	max := s.MaxCatchUp
	if max <= 0 {
		max = 60
	}
	if earliest := cur.Add(-time.Duration(max-1) * time.Minute); from.Before(earliest) {
		logf("schedule: dropping %d missed minute(s) before %s", int(earliest.Sub(from)/time.Minute), earliest.Format(time.RFC3339))
		from = earliest
	}
	s.lastTick = cur
	s.mu.Unlock()

	tasks := s.Tasks()
	for m := from; !m.After(cur); m = m.Add(time.Minute) {
		for _, task := range tasks {
			if !task.IsDue(m) {
				continue
			}
			s.wg.Add(1)
			go func(t *Task, at time.Time) {
				defer s.wg.Done()
				if ran, err := t.run(ctx, at); ran && err != nil {
					logf("schedule: task %q failed: %v", t.Name, err)
				}
			}(task, m)
		}
	}
}

// Wait blocks until all tasks launched by Tick/Start have finished.
func (s *Scheduler) Wait() { s.wg.Wait() }

// tickDelay returns the wait until the next minute boundary (overridable in tests).
var tickDelay = func(now time.Time) time.Duration {
	return now.Truncate(time.Minute).Add(time.Minute).Sub(now)
}

// Start ticks at each minute boundary until ctx is canceled, executing due
// tasks detached (see Tick) and catching up minutes missed while the process
// was stalled. It logs tasks with invalid schedules once, and on cancellation
// waits for running tasks (which observe the canceled ctx) before returning.
//
// In a process started for a console command (lyn.InConsole) it only waits for ctx: a scheduler that main
// starts next to the web server must not run tasks a second time while `schedule:work` runs.
func (s *Scheduler) Start(ctx context.Context) {
	if lyn.InConsole() {
		logf("schedule: not started: this process runs %s", lyn.ConsoleArgs()[0])
		<-ctx.Done()
		return
	}
	s.run(ctx)
}

func (s *Scheduler) run(ctx context.Context) {
	for name, err := range s.Errors() {
		logf("schedule: task %q disabled: %v", name, err)
	}
	defer s.Wait()
	for {
		timer := time.NewTimer(tickDelay(time.Now()))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case at := <-timer.C:
			s.Tick(ctx, at)
		}
	}
}

// ValidateCron reports whether expr is a valid 5-field cron expression
// (minute 0-59, hour 0-23, day-of-month 1-31, month 1-12, day-of-week 0-7 with
// 7 = Sunday), supporting "*", lists, ranges and "/step".
func ValidateCron(expr string) error {
	fields := strings.Fields(expr)
	if len(fields) != 5 {
		return fmt.Errorf("invalid cron expression %q: want 5 fields", expr)
	}
	bounds := [5][2]int{{0, 59}, {0, 23}, {1, 31}, {1, 12}, {0, 7}}
	for i, f := range fields {
		for _, part := range strings.Split(f, ",") {
			if err := validatePart(part, bounds[i][0], bounds[i][1]); err != nil {
				return fmt.Errorf("invalid cron expression %q: field %d %q: %w", expr, i+1, part, err)
			}
		}
	}
	return nil
}

func validatePart(part string, minV, maxV int) error {
	if base, stepStr, ok := strings.Cut(part, "/"); ok {
		if !isDigits(stepStr) || stepStr[0] == '0' {
			return errors.New("invalid step")
		}
		part = base
	}
	if part == "*" {
		return nil
	}
	lo, hi, isRange := strings.Cut(part, "-")
	if !isRange {
		hi = lo
	}
	if !isDigits(lo) || !isDigits(hi) {
		return errors.New("not a number")
	}
	l, _ := strconv.Atoi(lo)
	h, _ := strconv.Atoi(hi)
	if l < minV || h > maxV || l > h {
		return fmt.Errorf("out of range %d-%d", minV, maxV)
	}
	return nil
}

// MatchCron evaluates a standard 5-field cron expression (minute hour dom month dow) against t.
// As in Vixie cron, when both day-of-month and day-of-week are restricted (neither
// starts with "*") a day matches if EITHER matches; day-of-week 7 means Sunday.
func MatchCron(expr string, t time.Time) bool {
	fields := strings.Fields(expr)
	if len(fields) != 5 {
		return false
	}
	if !matchField(fields[0], t.Minute(), 0, 59) ||
		!matchField(fields[1], t.Hour(), 0, 23) ||
		!matchField(fields[3], int(t.Month()), 1, 12) {
		return false
	}
	domOK := matchField(fields[2], t.Day(), 1, 31)
	dowOK := matchDow(fields[4], int(t.Weekday()))
	if !strings.HasPrefix(fields[2], "*") && !strings.HasPrefix(fields[4], "*") {
		return domOK || dowOK
	}
	return domOK && dowOK
}

func matchDow(spec string, wd int) bool {
	for _, part := range strings.Split(spec, ",") {
		part = strings.TrimSpace(part)
		if matchPart(part, wd, 0, 7) {
			return true
		}
		if wd == 0 && !strings.HasPrefix(part, "*") && matchPart(part, 7, 0, 7) {
			return true
		}
	}
	return false
}

func matchField(spec string, val, minV, maxV int) bool {
	for _, part := range strings.Split(spec, ",") {
		if matchPart(strings.TrimSpace(part), val, minV, maxV) {
			return true
		}
	}
	return false
}

func matchPart(part string, val, minV, maxV int) bool {
	if part == "*" {
		return true
	}
	step := 1
	if base, stepStr, ok := strings.Cut(part, "/"); ok {
		s, err := strconv.Atoi(stepStr)
		if err != nil || s <= 0 {
			return false
		}
		step = s
		part = base
	}
	if part == "*" {
		return (val-minV)%step == 0
	}
	if loStr, hiStr, ok := strings.Cut(part, "-"); ok {
		lo, err1 := strconv.Atoi(loStr)
		hi, err2 := strconv.Atoi(hiStr)
		if err1 != nil || err2 != nil || lo < minV || hi > maxV {
			return false
		}
		return val >= lo && val <= hi && (val-lo)%step == 0
	}
	n, err := strconv.Atoi(part)
	if err != nil {
		return false
	}
	return val == n
}
