package surveyor

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/BeppeTemp/cartographer/internal/client"
	"github.com/BeppeTemp/cartographer/internal/componentproto"
)

// IdleSource says how long a KB has been without human activity. known=false or
// an error means the idle trigger does not hold, never a guess: a surveyor against
// a server that does not report the signal is exactly window-only.
type IdleSource interface {
	IdleFor(ctx context.Context, kb string) (d time.Duration, known bool, err error)
}

// Heartbeat receives the runner's state.
type Heartbeat interface {
	Beat(ctx context.Context, s State)
}

// Run states a heartbeat reports.
const (
	StateIdle            = "idle"
	StateRunning         = "running"
	StateWaiting         = "waiting"
	StateBudgetExhausted = "budget_exhausted"
	StateStopped         = "stopped"
)

// State is what Beat carries.
type State struct {
	Run             string
	LastRun         LastRun
	NextWindowStart time.Time // zero without a window
	Budgets         []ProfileBudget
}

// LastRun summarises the newest finished run of this process.
type LastRun struct {
	At                     time.Time
	Units, Commits, Tokens int
}

// Run is one finished task, handed to a Heartbeat that also implements
// RunReporter. Alarm is componentproto's code for a failure worth raising
// ("" for none); a later ok run of the same KB and Task clears it.
type Run struct {
	ID       string
	Task, KB string
	Started  time.Time
	Duration time.Duration
	Outcome  string // one of componentproto.Outcomes
	Error    string
	Tokens   int
	Alarm    string
	Answered bool // the model answered at least one call (Result.Answered)
}

// RunReporter is the optional half of a Heartbeat that wants each finished
// task (the Beater queues it for the runs route).
type RunReporter interface{ Finished(Run) }

// failingReporter is the optional half of a Heartbeat that knows which tasks
// the server holds as failing.
type failingReporter interface{ Failing(kb, task string) bool }

// nextReportEvery bounds the failed runs reported for errors of Next, which is
// asked at every poll, per KB and task kind.
const nextReportEvery = time.Hour

// ProfileBudget is one profile's spending today against its daily limit.
type ProfileBudget struct {
	Profile    string
	SpentToday int
	Daily      int
}

// NoIdle is the only IdleSource until the server reports activity.
type NoIdle struct{}

// IdleFor never knows.
func (NoIdle) IdleFor(context.Context, string) (time.Duration, bool, error) { return 0, false, nil }

// NoHeartbeat is the only Heartbeat until the server has an endpoint for it.
type NoHeartbeat struct{}

// Beat does nothing.
func (NoHeartbeat) Beat(context.Context, State) {}

// maxConsecutiveErrors on one KB skip that KB until the next poll; it is also
// how a read-only grant shows up.
const maxConsecutiveErrors = 3

// A model that is unavailable (ErrModelUnavailable) switches its profile off for
// the run and for a backoff that doubles with each failed run: modelBackoffMin
// the first time, never more than modelBackoffMax. It is in memory (a restart
// tries once), and a task of the profile that the model answered clears it
// (tokens do not: a timed-out attempt is charged an estimate).
const (
	modelBackoffMin = 5 * time.Minute
	modelBackoffMax = time.Hour
)

// modelDown is a profile's backoff: it is off until `until`, and `failures`
// consecutive failed runs have set it.
type modelDown struct {
	until    time.Time
	failures int
}

// RunnerOptions are the parts of a Runner that tests and the command inject.
type RunnerOptions struct {
	// Callers returns the MCP caller scoped to a KB.
	Callers KBCaller
	// CloseCallers is the same with a short HTTP timeout, used to write the
	// closing entries: client calls take no context, so shutdown must not wait
	// the 30 s of a normal client.
	CloseCallers KBCaller
	// RunCallers returns the caller scoped to a KB for the writes of one run,
	// whose id exists before the run starts and is the one reported. When nil,
	// Callers serves the run.
	RunCallers func(kb, runID string) ToolCaller
	Models     map[string]Model // by profile name
	Idle       IdleSource       // NoIdle when nil
	Heartbeat  Heartbeat        // NoHeartbeat when nil
	Now        func() time.Time // time.Now when nil
	// Sleep waits d or until ctx ends (false). A timer when nil.
	Sleep func(ctx context.Context, d time.Duration) bool
	Logf  func(format string, args ...any)
}

// Runner is the stateless loop: it decides when to work, hands the work to the
// kinds and keeps the budget. It knows no task. Nothing is written to local disk.
type Runner struct {
	cfg       *Config
	opt       RunnerOptions
	instances []Instance // by cfg.Tasks index
	noModel   []bool     // by cfg.Tasks index: a NoModel kind has no profile, grant or model
	budget    *Budget
	replica   string
	last      LastRun
	runSeq    int
	started   map[int]map[string]bool // entry -> kb -> its Start ran in this process
	down      map[string]modelDown    // profile -> its backoff after an unavailable model
	// nextReported is when an error of Next was last reported, per kb + "\x00" + kind.
	nextReported map[string]time.Time
}

// modelBackoff switches the profile off until the backoff of its failures ends.
func (r *Runner) modelBackoff(profile string) time.Duration {
	if r.down == nil {
		r.down = map[string]modelDown{}
	}
	d := r.down[profile]
	d.failures++
	wait := modelBackoffMin
	for i := 1; i < d.failures && wait < modelBackoffMax; i++ {
		wait *= 2
	}
	wait = min(wait, modelBackoffMax)
	d.until = r.opt.Now().Add(wait)
	r.down[profile] = d
	return wait
}

// NewRunner builds the runner of a loaded config: one Instance per tasks entry.
func NewRunner(cfg *Config, kinds *Kinds, opt RunnerOptions) (*Runner, error) {
	if opt.Idle == nil {
		opt.Idle = NoIdle{}
	}
	if opt.Heartbeat == nil {
		opt.Heartbeat = NoHeartbeat{}
	}
	if opt.Now == nil {
		opt.Now = time.Now
	}
	if opt.Sleep == nil {
		opt.Sleep = timerSleep
	}
	if opt.Logf == nil {
		opt.Logf = log.Printf
	}
	if opt.CloseCallers == nil {
		opt.CloseCallers = opt.Callers
	}
	id := make([]byte, 6)
	if _, err := rand.Read(id); err != nil {
		return nil, err
	}
	r := &Runner{cfg: cfg, opt: opt, replica: cfg.Name + "-" + hex.EncodeToString(id)}
	for i, t := range cfg.Tasks {
		k, ok := kinds.Lookup(t.Kind)
		if !ok || k.Build == nil {
			return nil, fmt.Errorf("tasks[%d]: kind %q has no execution half in this binary", i, t.Kind)
		}
		inst, err := k.Build(t.Options)
		if err != nil {
			return nil, fmt.Errorf("tasks[%d] (kind %q, line %d): %w", i, t.Kind, t.Line, err)
		}
		if b, ok := inst.(Binder); ok {
			prof, _ := cfg.Profile(t.Profile)
			b.Bind(cfg, prof)
		}
		if _, ok := opt.Models[t.Profile]; !ok && !k.NoModel {
			return nil, fmt.Errorf("tasks[%d]: no model built for profile %q", i, t.Profile)
		}
		r.instances = append(r.instances, inst)
		r.noModel = append(r.noModel, k.NoModel)
	}
	var loc *time.Location
	if cfg.Window != nil {
		loc = cfg.Window.Location
	}
	r.budget = NewBudget(cfg.Name, cfg.Models, loc, opt.Callers)
	r.budget.CloseCallers = opt.CloseCallers
	r.budget.Logf = opt.Logf
	return r, nil
}

// Replica is the identity of this process: the perimeter name plus a random id
// made at start and never persisted. A restarted replica is a new claimant and
// its old leases lapse by themselves.
func (r *Runner) Replica() string { return r.replica }

func timerSleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// Exit codes of Run, as the command returns them.
const (
	ExitOK      = 0
	ExitRuntime = 1
)

// Run polls until ctx ends (graceful: 0) or, with once, evaluates the triggers a
// single time. A revoked token or a refused host returns ExitRuntime.
func (r *Runner) Run(ctx context.Context, once bool) int {
	poll := time.Duration(r.cfg.PollSeconds) * time.Second
	// The first beat comes before the triggers are read: its answer is the idle signal.
	r.beat(StateWaiting)
	for {
		if ctx.Err() != nil {
			r.beat(StateStopped)
			return ExitOK
		}
		if code := r.tick(ctx); code != ExitOK {
			r.beat(StateStopped)
			return code
		}
		if once || ctx.Err() != nil {
			r.beat(StateStopped)
			return ExitOK
		}
		if !r.opt.Sleep(ctx, poll) {
			r.beat(StateStopped)
			return ExitOK
		}
	}
}

func (r *Runner) beat(state string) {
	s := State{Run: state, LastRun: r.last}
	now := r.opt.Now()
	if w := r.cfg.Window; w != nil {
		s.NextWindowStart = nextWindowStart(*w, now)
	}
	for _, p := range r.cfg.Models {
		s.Budgets = append(s.Budgets, ProfileBudget{Profile: p.Name, SpentToday: r.budget.SpentToday(p.Name), Daily: p.DailyTokens})
	}
	// The beat is not part of the run: a context that ended must not skip the last one.
	r.opt.Heartbeat.Beat(context.WithoutCancel(context.Background()), s)
}

// nextWindowStart is the first start of w strictly after now.
func nextWindowStart(w Window, now time.Time) time.Time {
	l := now.In(w.Location)
	for d := 0; d <= 2; d++ {
		c := time.Date(l.Year(), l.Month(), l.Day()+d, w.Start/60, w.Start%60, 0, 0, w.Location)
		if c.After(now) {
			return c
		}
	}
	return time.Time{}
}

// triggers returns, per KB, why it may be worked now ("window", "idle") or "".
func (r *Runner) trigger(ctx context.Context, kb string, now time.Time) string {
	if w := r.cfg.Window; w != nil && w.Contains(now) {
		return StoppedWindow
	}
	if r.cfg.IdleMinutes > 0 {
		d, known, err := r.opt.Idle.IdleFor(ctx, kb)
		if err == nil && known && d >= time.Duration(r.cfg.IdleMinutes)*time.Minute {
			return StoppedIdle
		}
	}
	return ""
}

// tick evaluates the triggers once and runs if one holds.
func (r *Runner) tick(ctx context.Context) int {
	now := r.opt.Now()
	var due []string
	for _, kb := range r.cfg.KBs {
		if r.trigger(ctx, kb, now) != "" {
			due = append(due, kb)
		}
	}
	if len(due) == 0 {
		r.beat(StateWaiting)
		return ExitOK
	}
	// Begin reads the ledger of every KB, and every poll where a trigger holds
	// pays that read even when the run then finds no grant or nothing to do: the
	// grants are only known from the ledger, so reading first is the cost of
	// failing closed (about one log_tail per KB per poll_seconds, only while a
	// window or idle trigger holds).
	if err := r.budget.Begin(r.cfg.KBs, now); err != nil {
		r.opt.Logf("surveyor: run skipped: %v", err)
		r.beat(StateWaiting)
		return ExitOK
	}
	runnable := false
	for i, t := range r.cfg.Tasks {
		if r.noModel[i] || r.budget.Grant(t.Profile) > 0 {
			runnable = true
		}
	}
	if !runnable {
		r.beat(StateBudgetExhausted)
		return ExitOK
	}
	r.beat(StateRunning)
	return r.work(ctx, due)
}

// work is one run over the due KBs, in kbs order, then its closing entries.
func (r *Runner) work(ctx context.Context, due []string) int {
	var (
		stopped  = StoppedDone
		cutBy    string // window or idle ended on some KB
		budget   bool   // a task was skipped or refused for want of grant
		tasks    int    // tasks run
		errored  bool
		fatal    error
		disabled = map[string]bool{}                         // profiles whose credential the model API refused
		tried    = make([]map[string]bool, len(r.instances)) // per entry: kb + "\x00" + key
	)
	for i := range tried {
		tried[i] = map[string]bool{}
	}
	for p, d := range r.down {
		if r.opt.Now().Before(d.until) {
			disabled[p] = true
		}
	}

kbs:
	for _, kb := range due {
		consecutive := 0
		broken := map[int]bool{} // entries whose Next failed on this KB
		r.startKB(kb)
		for {
			if ctx.Err() != nil {
				break kbs
			}
			if consecutive >= maxConsecutiveErrors {
				r.opt.Logf("surveyor: %d consecutive errors on %s: skipped until the next poll", consecutive, kb)
				break
			}
			if r.trigger(ctx, kb, r.opt.Now()) == "" {
				// Finish the current task (done above), start no other.
				cutBy = StoppedIdle
				if r.cfg.Window != nil {
					cutBy = StoppedWindow
				}
				break
			}
			idx, item := -1, (*WorkItem)(nil)
			for i, t := range r.cfg.Tasks {
				if disabled[t.Profile] || broken[i] {
					continue
				}
				if !r.noModel[i] && r.budget.Grant(t.Profile) <= 0 { // a NoModel task spends no tokens
					budget = true
					continue
				}
				it, err := r.instances[i].Next(ctx, kb, r.opt.Callers(kb))
				if err != nil {
					if ctx.Err() != nil {
						break kbs
					}
					r.nextFailed(ctx, t, kb, err, r.noModel[i])
					if fatalErr(err) {
						fatal = err
						break kbs
					}
					r.opt.Logf("surveyor: %s task %d (%s) on %s: %v", r.cfg.Name, i, t.Kind, kb, err)
					broken[i] = true
					consecutive++
					errored = true
					continue
				}
				if it == nil || tried[i][kb+"\x00"+it.Key] {
					continue
				}
				idx, item = i, it
				break
			}
			if item == nil {
				break
			}
			t := r.cfg.Tasks[idx]
			tried[idx][kb+"\x00"+item.Key] = true
			if !r.noModel[idx] {
				r.budget.Touch(kb)
			}
			prof, _ := r.cfg.Profile(t.Profile)
			started := r.opt.Now()
			// The id is allocated before the run: the run's writes carry it and
			// the heartbeat reports the same string. The sequence advances even
			// for a task that reports nothing, so an id is never reused.
			runID := r.newRunID(started)
			var tools ToolCaller
			if r.opt.RunCallers != nil {
				tools = r.opt.RunCallers(kb, runID)
			} else {
				tools = r.opt.Callers(kb)
			}
			res, err := r.instances[idx].Run(ctx, item, Runtime{
				KB: kb, Perimeter: r.cfg.Name, Replica: r.replica, Profile: prof,
				Model: r.opt.Models[t.Profile], Grant: r.budget.Grant(t.Profile), DailyLeft: r.budget.DailyLeft(t.Profile), Tools: tools,
			})
			tasks++
			if res.Budget {
				budget = true
			}
			r.opt.Logf("%s", taskMetric(r.cfg.Name, r.replica, kb, t, prof.Model, item.Key, runID, r.opt.Now().Sub(started), res, err))
			r.budget.Charge(kb, t.Profile, res.Tokens)
			r.finished(ctx, t, kb, runID, started, res, err, r.noModel[idx])
			// A NoModel task that did nothing (a repair with nothing to fix) leaves no
			// closing entry: it would be a commit in a KB nothing else changed, every
			// interval. Note touches the KB, so it is skipped too.
			if !r.noModel[idx] || res.Units > 0 || res.Commits > 0 || err != nil {
				r.budget.Note(kb, res.Units, res.Commits)
				r.budget.Summarize(kb, res.Summary)
			}
			switch {
			case err == nil:
				consecutive = 0
				if res.Answered {
					delete(r.down, t.Profile) // the model answered: its backoff and failure count are over
				}
			case ctx.Err() != nil:
				break kbs // abandoned on shutdown: its claim lapses by lease, nothing is rolled back
			case fatalErr(err):
				fatal = err
				break kbs
			case errors.Is(err, ErrModelAuth):
				disabled[t.Profile] = true
				r.opt.Logf("surveyor: profile %q: the model API rejected the credential; its tasks are off until the next run", t.Profile)
			case errors.Is(err, ErrModelUnavailable):
				// An outage would otherwise claim, fail and release up to three
				// units per tick, two commits and a note each.
				disabled[t.Profile] = true
				errored = true
				wait := r.modelBackoff(t.Profile)
				r.opt.Logf("surveyor: profile %q: the model API is unavailable (%v); its tasks are off for %s", t.Profile, err, wait)
			default:
				consecutive++
				errored = true
				r.opt.Logf("surveyor: %s task %d (%s) on %s: %v", r.cfg.Name, idx, t.Kind, kb, err)
			}
		}
	}

	switch {
	case ctx.Err() != nil:
		stopped = StoppedShutdown
	case fatal != nil:
		stopped = StoppedError
	case budget:
		stopped = StoppedBudget
	case cutBy != "":
		stopped = cutBy
	case errored:
		stopped = StoppedError
	}
	// The fatal line names no KB's content, so every KB's entry may carry it.
	tail := ""
	if fatal != nil {
		tail = "stopped: " + oneLine(fatal.Error())
	}
	r.budget.Close(stopped, tail)
	r.opt.Logf("surveyor: run ended stopped=%s tasks=%d", stopped, tasks)
	r.last = LastRun{At: r.opt.Now(), Units: r.budget.totalUnits(), Commits: r.budget.totalCommits(), Tokens: r.budget.totalTokens()}
	if fatal != nil {
		r.opt.Logf("surveyor: ending the run: %v", fatal)
		return ExitRuntime
	}
	return ExitOK
}

// startKB gives each instance that wants it its once-per-process start on kb.
func (r *Runner) startKB(kb string) {
	for i, inst := range r.instances {
		st, ok := inst.(Starter)
		if !ok || r.started[i][kb] {
			continue
		}
		if r.started == nil {
			r.started = map[int]map[string]bool{}
		}
		if r.started[i] == nil {
			r.started[i] = map[string]bool{}
		}
		r.started[i][kb] = true
		t := r.cfg.Tasks[i]
		prof, _ := r.cfg.Profile(t.Profile)
		st.Start(Runtime{KB: kb, Perimeter: r.cfg.Name, Replica: r.replica, Profile: prof, Tools: r.opt.Callers(kb)})
	}
}

// fatalErr is an error that must end the process: a bad or revoked token (401)
// or a refused host (403). Looping on it would only hammer the server.
func fatalErr(err error) bool {
	var re *client.RemoteError
	return errors.As(err, &re) && (re.Code == client.CodeUnauthorized || re.HTTPStatus == 403)
}

// newRunID allocates the id of a run: unique across restarts of the process
// (replica, start time, sequence).
func (r *Runner) newRunID(started time.Time) string {
	r.runSeq++
	return fmt.Sprintf("%s-%d-%d", r.replica, started.Unix(), r.runSeq)
}

// nextFailed reports an error while looking for work as a failed run of its
// own, at most once per nextReportEvery for the KB and task kind.
func (r *Runner) nextFailed(ctx context.Context, t TaskSpec, kb string, err error, noModel bool) {
	now := r.opt.Now()
	key := kb + "\x00" + t.Kind
	if at, ok := r.nextReported[key]; ok && now.Sub(at) < nextReportEvery {
		return
	}
	if r.nextReported == nil {
		r.nextReported = map[string]time.Time{}
	}
	r.nextReported[key] = now
	r.finished(ctx, t, kb, r.newRunID(now), now, Result{}, err, noModel)
}

// finished hands one finished task to the heartbeat when it reports runs.
func (r *Runner) finished(ctx context.Context, t TaskSpec, kb, runID string, started time.Time, res Result, err error, noModel bool) {
	rep, ok := r.opt.Heartbeat.(RunReporter)
	// A task abandoned on shutdown is not a failure, and a NoModel task that
	// did nothing is not a run (the same filter as the closing entry's Note),
	// unless the server holds it as failing: the good run is what ends that.
	if !ok || ctx.Err() != nil {
		return
	}
	if noModel && err == nil && res.Units == 0 && res.Commits == 0 {
		if f, is := r.opt.Heartbeat.(failingReporter); !is || !f.Failing(kb, t.Kind) {
			return
		}
	}
	run := Run{
		ID:   runID,
		Task: t.Kind, KB: kb, Started: started, Duration: r.opt.Now().Sub(started),
		Outcome: componentproto.OutcomeOK, Tokens: res.Tokens, Answered: res.Answered,
	}
	// A task that did no work says nothing about whether it works: reported as
	// ok it would end a series of failures.
	switch {
	case err != nil:
	case res.Budget:
		run.Outcome = componentproto.OutcomeBudgetExhausted
	case res.Idle:
		run.Outcome = componentproto.OutcomeSkipped
	}
	if err != nil {
		run.Outcome, run.Error = componentproto.OutcomeFailed, oneLine(err.Error())
		switch {
		case errors.Is(err, ErrModelAuth):
			run.Alarm = componentproto.AlarmAuthRefused
		case t.Kind == pollKindName:
			run.Alarm = componentproto.AlarmFeedFailing
		case errors.Is(err, ErrModelUnavailable):
			run.Alarm = componentproto.AlarmModelUnreachable
		}
	}
	rep.Finished(run)
}
