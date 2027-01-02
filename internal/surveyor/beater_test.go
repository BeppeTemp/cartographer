package surveyor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/client"
	"github.com/BeppeTemp/cartographer/internal/componentproto"
	"github.com/BeppeTemp/cartographer/internal/surveyor/recipe"
	"github.com/BeppeTemp/cartographer/internal/surveyorconfig"
)

type stubAPI struct {
	mu       sync.Mutex
	beats    []map[string]any
	posts    int
	answer   *client.HeartbeatAnswer
	beatErr  error
	postErr  error
	settings any
	runPosts []map[string]any
	runsErr  error
	onRuns   func()
}

func (s *stubAPI) ReportRuns(report any, _ time.Duration) (*client.RunsAnswer, error) {
	raw, _ := json.Marshal(report)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.onRuns != nil {
		s.onRuns()
	}
	if s.runsErr != nil {
		return nil, s.runsErr
	}
	s.runPosts = append(s.runPosts, m)
	return &client.RunsAnswer{Received: len(m["runs"].([]any))}, nil
}

func (s *stubAPI) runCounts() (out []int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range s.runPosts {
		out = append(out, len(p["runs"].([]any)))
	}
	return out
}

func (s *stubAPI) Heartbeat(report any, _ time.Duration) (*client.HeartbeatAnswer, error) {
	raw, _ := json.Marshal(report)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.beats = append(s.beats, m)
	if s.beatErr != nil {
		return nil, s.beatErr
	}
	a := *s.answer
	return &a, nil
}

func (s *stubAPI) ReportSurveyorSettings(report any, _ time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.posts++
	s.settings = report
	return s.postErr
}

func (s *stubAPI) counts() (int, int) { s.mu.Lock(); defer s.mu.Unlock(); return len(s.beats), s.posts }

func newBeater(api *stubAPI, now *time.Time) *Beater {
	return &Beater{API: api, Surveyor: "docs-night-ab12cd", Perimeter: "docs-night", Version: "1.0", KBs: []string{"kb-a"},
		Tiers: map[string]string{"small-a": "small", "big-a": "large"}, Settings: &surveyorconfig.Report{Perimeter: "docs-night"},
		Now: func() time.Time { return *now }}
}

func TestBeaterBodyShapeAndOneBudgetRowPerProfile(t *testing.T) {
	now := time.Date(2026, 1, 10, 12, 0, 0, 0, time.UTC)
	api := &stubAPI{answer: &client.HeartbeatAnswer{}}
	b := newBeater(api, &now)
	b.Beat(context.Background(), State{Run: StateWaiting, NextWindowStart: now.Add(time.Hour), LastRun: LastRun{At: now.Add(-time.Hour), Units: 3, Commits: 2},
		Budgets: []ProfileBudget{{Profile: "small-a", SpentToday: 10, Daily: 100}, {Profile: "big-a", SpentToday: 1, Daily: 50}}})
	got := api.beats[0]
	if got["surveyor"] != "docs-night-ab12cd" || got["perimeter"] != "docs-night" || got["state"] != "waiting" || got["interval_seconds"] != float64(60) {
		t.Fatalf("body = %v", got)
	}
	rows := got["budgets"].([]any)
	if len(rows) != 2 || rows[0].(map[string]any)["tier"] != "small" || rows[1].(map[string]any)["tier"] != "large" || rows[0].(map[string]any)["limit"] != float64(100) {
		t.Fatalf("budgets = %v", rows)
	}
	if lr := got["last_run"].(map[string]any); lr["units_done"] != float64(3) || lr["commits"] != float64(2) {
		t.Fatalf("last_run = %v", lr)
	}
	if got["next_window_at"] == nil {
		t.Fatal("next_window_at missing")
	}
}

func TestBeaterStoppedIsSentAndCarriesNoSettings(t *testing.T) {
	now := time.Now()
	api := &stubAPI{answer: &client.HeartbeatAnswer{}}
	b := newBeater(api, &now)
	b.Beat(context.Background(), State{Run: StateWaiting})
	b.Beat(context.Background(), State{Run: StateWaiting}) // kept, not sent: the goroutine sends
	b.Beat(context.Background(), State{Run: StateStopped})
	n, posts := api.counts()
	if n != 2 || api.beats[1]["state"] != "stopped" {
		t.Fatalf("beats = %d %v, want first and stopped", n, api.beats)
	}
	if posts != 1 {
		t.Fatalf("settings posted %d times, want once (at start)", posts)
	}
}

// orderAPI records the order of the requests and takes delay for each, honouring
// the timeout it is given; delay < 0 never answers.
type orderAPI struct {
	stubAPI
	delay time.Duration
	order []string
}

func (a *orderAPI) wait(what string, timeout time.Duration) error {
	a.mu.Lock()
	a.order = append(a.order, what)
	a.mu.Unlock()
	if a.delay < 0 || a.delay > timeout {
		time.Sleep(timeout)
		return errors.New("timeout")
	}
	time.Sleep(a.delay)
	return nil
}

func (a *orderAPI) Heartbeat(report any, timeout time.Duration) (*client.HeartbeatAnswer, error) {
	raw, _ := json.Marshal(report)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	if err := a.wait("beat "+m["state"].(string), timeout); err != nil {
		return nil, err
	}
	return a.stubAPI.Heartbeat(report, timeout)
}

func (a *orderAPI) ReportRuns(report any, timeout time.Duration) (*client.RunsAnswer, error) {
	if err := a.wait("runs", timeout); err != nil {
		return nil, err
	}
	return a.stubAPI.ReportRuns(report, timeout)
}

// AC-surveyor-tray-warning-1
func TestBeaterOnceDeliversTheFailedRunBeforeItStops(t *testing.T) {
	api := &orderAPI{stubAPI: stubAPI{answer: &client.HeartbeatAnswer{}}}
	b := &Beater{API: api, Surveyor: "s", Perimeter: "docs-night", KBs: []string{"kb-a"}}
	k := &noopKind{items: []string{"a"}, cost: 5, runErr: fmt.Errorf("%w: 401", ErrModelAuth), unanswered: true}
	f := newFixture(t, []string{"local"}, []*noopKind{k}, func(_ *Config, o *RunnerOptions) { o.Heartbeat = b })
	if code := f.r.Run(context.Background(), true); code != ExitOK {
		t.Fatalf("exit %d", code)
	}
	if got := strings.Join(api.order, ","); got != "beat waiting,runs,beat stopped" {
		t.Fatalf("order = %s", got)
	}
	run := api.runPosts[0]["runs"].([]any)[0].(map[string]any)
	if run["outcome"] != "failed" || run["code"] != "auth_refused" || run["model_answered"] != false {
		t.Fatalf("run = %v", run)
	}
	if last := f.logs[len(f.logs)-1]; !strings.Contains(last, "stopped=done") {
		t.Fatalf("last line = %s", last)
	}
}

// AC-surveyor-tray-warning-2
func TestBeaterClosingShareOneTimeout(t *testing.T) {
	for name, delay := range map[string]time.Duration{"at once": 0, "slow": 3 * time.Second, "hung": -1} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			api := &orderAPI{stubAPI: stubAPI{answer: &client.HeartbeatAnswer{}}, delay: delay}
			b := &Beater{API: api, KBs: []string{"kb-a"}}
			b.Finished(Run{ID: "r1", KB: "kb-a", Task: "prompt", Outcome: "failed"})
			b.beaten = true
			start := time.Now()
			b.Beat(context.Background(), State{Run: StateStopped})
			if d := time.Since(start); d > beatCallTimeout+500*time.Millisecond {
				t.Fatalf("closing took %s", d)
			}
		})
	}
}

// AC-surveyor-tray-warning-3
func TestBeaterClosingWithNothingPendingSendsTheBeatAlone(t *testing.T) {
	api := &orderAPI{stubAPI: stubAPI{answer: &client.HeartbeatAnswer{}}}
	b := &Beater{API: api, KBs: []string{"kb-a"}}
	b.beaten = true
	b.Beat(context.Background(), State{Run: StateStopped})
	if got := strings.Join(api.order, ","); got != "beat stopped" {
		t.Fatalf("order = %s", got)
	}
}

// AC-surveyor-tray-warning-5
func TestBeaterFullQueueKeepsTheNewestOfEachPair(t *testing.T) {
	b := &Beater{}
	b.Finished(Run{ID: "bad", KB: "kb-a", Task: "prompt", Outcome: "failed"})
	for i := range maxRunHistory {
		b.Finished(Run{ID: fmt.Sprint(i), KB: "kb-b", Task: "prompt", Outcome: "ok"})
	}
	if len(b.runs) != maxRunHistory || b.runs[0].ID != "bad" {
		t.Fatalf("runs = %d, first %q", len(b.runs), b.runs[0].ID)
	}
}

func TestBeaterSettingsWantedPostsAgain(t *testing.T) {
	now := time.Now()
	api := &stubAPI{answer: &client.HeartbeatAnswer{}}
	b := newBeater(api, &now)
	b.Beat(context.Background(), State{Run: StateIdle})
	api.mu.Lock()
	api.answer.SettingsWanted = true
	api.mu.Unlock()
	b.send()
	if _, posts := api.counts(); posts != 2 {
		t.Fatalf("posts = %d, want 2 (start and settings_wanted)", posts)
	}
	api.mu.Lock()
	api.answer.SettingsWanted = false
	api.mu.Unlock()
	b.send()
	if _, posts := api.counts(); posts != 2 {
		t.Fatalf("posts = %d, want still 2", posts)
	}
}

func TestBeaterFailuresAreIgnored(t *testing.T) {
	now := time.Now()
	api := &stubAPI{answer: &client.HeartbeatAnswer{}, beatErr: &client.RemoteError{HTTPStatus: 404, Code: client.CodeHTTPFailed}}
	var logs []string
	b := newBeater(api, &now)
	b.Logf = func(f string, a ...any) { logs = append(logs, f) }
	b.Beat(context.Background(), State{Run: StateIdle}) // must not panic or block
	if d, known, err := b.IdleFor(context.Background(), "kb-a"); known || err != nil || d != 0 {
		t.Fatalf("idle after a 404 = %v %v %v, want unknown", d, known, err)
	}
	if _, posts := api.counts(); posts != 0 || len(logs) == 0 {
		t.Fatalf("posts %d logs %v: a failed beat posts no settings and is logged", posts, logs)
	}
}

func TestBeaterIdleFromTheAnswer(t *testing.T) {
	now := time.Date(2026, 1, 10, 12, 0, 0, 0, time.UTC)
	last := now.Add(-10 * time.Minute)
	api := &stubAPI{answer: &client.HeartbeatAnswer{ActivityKnown: true, Now: now, ServerStartedAt: now.Add(-time.Hour)}}
	api.answer.KBs = map[string]struct {
		LastActivityAt *time.Time `json:"last_activity_at"`
	}{"kb-a": {LastActivityAt: &last}, "kb-n": {}}
	b := newBeater(api, &now)
	b.Beat(context.Background(), State{Run: StateWaiting})
	ctx := context.Background()
	if d, known, _ := b.IdleFor(ctx, "kb-a"); !known || d != 10*time.Minute {
		t.Fatalf("idle = %v %v, want 10m", d, known)
	}
	now = now.Add(2 * time.Minute) // local time since the answer is added
	if d, _, _ := b.IdleFor(ctx, "kb-a"); d != 12*time.Minute {
		t.Fatalf("idle = %v, want 12m", d)
	}
	if d, known, _ := b.IdleFor(ctx, "kb-n"); !known || d != 62*time.Minute {
		t.Fatalf("null activity = %v %v, want idle since the server started (62m)", d, known)
	}
	if _, known, _ := b.IdleFor(ctx, "kb-x"); known {
		t.Fatal("a KB the answer omits must be unknown")
	}
	now = now.Add(4 * time.Minute) // 6m old... then past three intervals
	now = now.Add(3 * time.Minute)
	if _, known, _ := b.IdleFor(ctx, "kb-a"); known {
		t.Fatal("an answer older than three intervals must be unknown")
	}
	api.answer.ActivityKnown = false
	b.send()
	if _, known, _ := b.IdleFor(ctx, "kb-a"); known {
		t.Fatal("activity_known false must be unknown")
	}
}

func TestBeaterNeverLogsAToken(t *testing.T) {
	now := time.Now()
	api := &stubAPI{answer: &client.HeartbeatAnswer{}}
	b := newBeater(api, &now)
	b.Beat(context.Background(), State{Run: StateIdle})
	raw, _ := json.Marshal(api.beats)
	if strings.Contains(strings.ToLower(string(raw)), "token") {
		t.Fatalf("beat carries a token field: %s", raw)
	}
}

// A 4xx on the settings report (an older server, a protocol skew, a restart,
// no writable KB) may pass: the post backs off for runsBackoffBeats beats, is
// tried again, and one 200 puts the report where it belongs. The refusal is
// logged once per status.
func TestBeaterRefusedSettingsBackOffThenRepost(t *testing.T) {
	now := time.Now()
	api := &stubAPI{answer: &client.HeartbeatAnswer{SettingsWanted: true}, postErr: &client.RemoteError{HTTPStatus: 404, Code: client.CodeHTTPFailed}}
	var logs []string
	b := newBeater(api, &now)
	b.Logf = func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) }
	b.Beat(context.Background(), State{Run: StateIdle}) // refused
	for i := 0; i < runsBackoffBeats; i++ {
		b.send()
	}
	if _, posts := api.counts(); posts != 1 {
		t.Fatalf("posts = %d during the back-off, want 1", posts)
	}
	b.send() // back-off over: refused again, same status, not logged again
	if _, posts := api.counts(); posts != 2 {
		t.Fatalf("posts = %d, want a retry after the back-off", posts)
	}
	api.mu.Lock()
	api.postErr = nil // the server was upgraded or restarted
	api.mu.Unlock()
	for i := 0; i < runsBackoffBeats; i++ {
		b.send()
	}
	b.send() // accepted
	if _, posts := api.counts(); posts != 3 {
		t.Fatalf("posts = %d, want the report reposted once the route answers", posts)
	}
	n := 0
	for _, l := range logs {
		if strings.Contains(l, "settings report refused") {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("refusal logged %d times, want once: %v", n, logs)
	}
	// Accepted, and nothing wanted: no further post, and the back-off is clear.
	api.mu.Lock()
	api.answer = &client.HeartbeatAnswer{}
	api.mu.Unlock()
	b.send()
	if _, posts := api.counts(); posts != 3 {
		t.Fatalf("posts = %d after an accepted report, want still 3", posts)
	}
}

func TestBeaterSendsItsProtocol(t *testing.T) {
	now := time.Now()
	api := &stubAPI{answer: &client.HeartbeatAnswer{Protocol: 1, MinProtocol: 1}}
	b := newBeater(api, &now)
	b.Beat(context.Background(), State{Run: StateIdle})
	if api.beats[0]["protocol"] != float64(componentproto.Protocol) {
		t.Fatalf("body = %v", api.beats[0])
	}
}

// A 404 is an older server and a 426 a server that refuses this protocol: both
// leave the activity unknown, neither stops the beat, and the 426 line is
// logged once per distinct (protocol, min_protocol) pair.
func TestBeater404And426(t *testing.T) {
	now := time.Now()
	api := &stubAPI{answer: &client.HeartbeatAnswer{ActivityKnown: true, KBs: map[string]struct {
		LastActivityAt *time.Time `json:"last_activity_at"`
	}{"kb-a": {}}, ServerStartedAt: now, Now: now}}
	var logs []string
	b := newBeater(api, &now)
	b.Logf = func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) }
	b.Beat(context.Background(), State{Run: StateIdle})
	if _, known, _ := b.IdleFor(context.Background(), "kb-a"); !known {
		t.Fatal("idle unknown after a good answer")
	}
	api.mu.Lock()
	api.beatErr = &client.RemoteError{HTTPStatus: 404}
	api.mu.Unlock()
	b.send()
	if _, known, _ := b.IdleFor(context.Background(), "kb-a"); known {
		t.Fatal("idle known after a 404")
	}
	api.mu.Lock()
	api.beatErr = &client.RemoteError{HTTPStatus: 426, ServerProtocol: 4, ServerMinProtocol: 3}
	api.mu.Unlock()
	refusals := func() (n int) {
		for _, l := range logs {
			if strings.Contains(l, "refuses component protocol") {
				n++
			}
		}
		return n
	}
	b.send()
	b.send()
	if n := refusals(); n != 1 {
		t.Fatalf("426 logged %d lines for the same pair, want 1: %v", n, logs)
	}
	api.mu.Lock()
	api.beatErr = &client.RemoteError{HTTPStatus: 426, ServerProtocol: 5, ServerMinProtocol: 4}
	api.mu.Unlock()
	b.send()
	if refusals() != 2 {
		t.Fatal("a different pair must be logged again")
	}
	if n, _ := api.counts(); n < 5 {
		t.Fatalf("the beat stopped: %d", n)
	}
}

// An answer more than one protocol below ours is treated as an older server.
func TestBeaterAnswerFarBelowIsAnOlderServer(t *testing.T) {
	now := time.Now()
	api := &stubAPI{answer: &client.HeartbeatAnswer{ActivityKnown: true, Protocol: componentproto.Protocol - 5, ServerStartedAt: now, Now: now}}
	b := newBeater(api, &now)
	b.Beat(context.Background(), State{Run: StateIdle})
	if _, known, _ := b.IdleFor(context.Background(), "kb-a"); known {
		t.Fatal("idle known against a server two protocols below")
	}
}

// The heartbeat's task names are the closed set of componentproto.
func TestDefaultKindsAreTheComponentTaskKinds(t *testing.T) {
	var names []string
	for _, k := range DefaultKinds().list {
		names = append(names, k.Name)
	}
	sort.Strings(names)
	if !slices.Equal(names, componentproto.TaskKinds()) {
		t.Fatalf("kinds %v, componentproto %v", names, componentproto.TaskKinds())
	}
}

func finishedRun(i int, outcome string) Run {
	return Run{ID: fmt.Sprintf("r-%d", i), Task: "poll", KB: "kb-a", Started: time.Date(2026, 1, 10, 12, 0, i, 0, time.UTC),
		Duration: time.Second, Outcome: outcome, Tokens: 10}
}

func TestBeaterRunsAreBatchedAckedAndRefilled(t *testing.T) {
	now := time.Now()
	api := &stubAPI{answer: &client.HeartbeatAnswer{}}
	b := newBeater(api, &now)
	b.Beat(context.Background(), State{Run: StateIdle})
	if got := api.runCounts(); len(got) != 0 {
		t.Fatalf("nothing finished yet, posts %v", got)
	}
	for i := 0; i < 25; i++ {
		b.Finished(finishedRun(i, componentproto.OutcomeOK))
	}
	b.send()
	if got := api.runCounts(); len(got) != 1 || got[0] != 20 {
		t.Fatalf("posts %v, want one of the newest 20", got)
	}
	b.send() // acknowledged: nothing to send
	if got := api.runCounts(); len(got) != 1 {
		t.Fatalf("an acknowledged run was sent again: %v", got)
	}
	b.Finished(finishedRun(25, componentproto.OutcomeOK))
	b.send()
	if got := api.runCounts(); len(got) != 2 || got[1] != 1 {
		t.Fatalf("posts %v, want the one new run", got)
	}
	api.mu.Lock()
	api.answer.RunsWanted = true
	api.mu.Unlock()
	b.send()
	if got := api.runCounts(); len(got) != 3 || got[2] != 20 {
		t.Fatalf("posts %v, want the whole history after runs_wanted", got)
	}
}

func TestBeaterFailedRunsPostKeepsTheQueueAndDoesNotFailTheBeat(t *testing.T) {
	now := time.Now()
	api := &stubAPI{answer: &client.HeartbeatAnswer{}, runsErr: fmt.Errorf("boom")}
	b := newBeater(api, &now)
	b.Beat(context.Background(), State{Run: StateIdle})
	b.Finished(finishedRun(1, componentproto.OutcomeOK))
	b.send()
	api.mu.Lock()
	api.runsErr = nil
	api.mu.Unlock()
	b.send()
	if got := api.runCounts(); len(got) != 1 || got[0] != 1 {
		t.Fatalf("posts %v, want the run kept and sent once the route answers", got)
	}
}

func TestBeaterAlarmsOpenAndClearWithTheRunsOutcome(t *testing.T) {
	now := time.Now()
	api := &stubAPI{answer: &client.HeartbeatAnswer{}}
	b := newBeater(api, &now)
	b.Beat(context.Background(), State{Run: StateIdle})
	bad := finishedRun(1, componentproto.OutcomeFailed)
	bad.Alarm = componentproto.AlarmFeedFailing
	b.Finished(bad)
	b.send()
	if al := api.runPosts[0]["alarms"].([]any); len(al) != 1 || al[0].(map[string]any)["code"] != "feed_failing" || al[0].(map[string]any)["source"] != "poll" {
		t.Fatalf("alarms = %v", api.runPosts[0]["alarms"])
	}
	b.Finished(finishedRun(2, componentproto.OutcomeOK))
	b.send()
	if al := api.runPosts[1]["alarms"].([]any); len(al) != 0 {
		t.Fatalf("alarm not cleared by an ok run: %v", al)
	}
}

func TestBeaterBeatCarriesTokensSpent(t *testing.T) {
	now := time.Now()
	api := &stubAPI{answer: &client.HeartbeatAnswer{}}
	b := newBeater(api, &now)
	b.Beat(context.Background(), State{Run: StateIdle, LastRun: LastRun{At: now, Units: 1, Tokens: 456}})
	if lr := api.beats[0]["last_run"].(map[string]any); lr["tokens_spent"] != float64(456) {
		t.Fatalf("last_run = %v", lr)
	}
}

func TestBeaterRefusedRunsRouteBacksOffThenResumes(t *testing.T) {
	now := time.Now()
	api := &stubAPI{answer: &client.HeartbeatAnswer{}, runsErr: &client.RemoteError{HTTPStatus: 404}}
	b := newBeater(api, &now)
	var logs []string
	b.Logf = func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) }
	b.Beat(context.Background(), State{Run: StateIdle})
	b.Finished(finishedRun(1, componentproto.OutcomeOK))
	calls := 0
	api.mu.Lock()
	api.onRuns = func() { calls++ }
	api.mu.Unlock()
	b.send() // refused
	for i := 0; i < runsBackoffBeats; i++ {
		b.send()
	}
	if calls != 1 {
		t.Fatalf("runs route called %d times during the back-off, want 1", calls)
	}
	b.send() // back-off over: refused again, same status, not logged again
	if calls != 2 {
		t.Fatalf("calls = %d, want a retry after the back-off", calls)
	}
	api.mu.Lock()
	api.runsErr = nil
	api.mu.Unlock()
	for i := 0; i < runsBackoffBeats; i++ {
		b.send()
	}
	b.send() // success: the history resumes
	if got := api.runCounts(); len(got) != 1 || got[0] != 1 {
		t.Fatalf("posts %v, want the queued run sent once the route answers", got)
	}
	n := 0
	for _, l := range logs {
		if strings.Contains(l, "runs report") {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("logged %d times, want once: %v", n, logs)
	}
}

// The sources change with the last check of a recipe: a new check posts the
// report again, the age of an old one does not, and each post carries the
// sources as they are then.
func TestBeaterPostsAgainWhenAChecksGenerationChanges(t *testing.T) {
	now := time.Now()
	api := &stubAPI{answer: &client.HeartbeatAnswer{}}
	b := newBeater(api, &now)
	cfg := &Config{Checks: NewCheckLog(), ExecRecipes: []recipe.ExecConfig{{Name: "wiki-lister"}}}
	b.Sources = func() ([]surveyorconfig.Source, uint64) {
		gen := cfg.Checks.Generation()
		return cfg.Sources(now), gen
	}
	b.Beat(context.Background(), State{Run: StateIdle})
	if _, posts := api.counts(); posts != 1 {
		t.Fatalf("posts = %d, want 1 (start)", posts)
	}
	now = now.Add(time.Hour) // an hour older, no new check
	b.send()
	if _, posts := api.counts(); posts != 1 {
		t.Fatalf("posts = %d: the age of a check is no change", posts)
	}
	cfg.Checks.Record("wiki-lister", nil, now)
	b.send()
	if _, posts := api.counts(); posts != 2 {
		t.Fatalf("posts = %d, want 2 (a check ran)", posts)
	}
	b.send()
	if _, posts := api.counts(); posts != 2 {
		t.Fatalf("posts = %d, want still 2", posts)
	}
	api.mu.Lock()
	rep := api.settings.(*surveyorconfig.Report)
	api.mu.Unlock()
	var got string
	for _, s := range rep.Sources {
		if s.Name == "wiki-lister" {
			got = s.Check.Outcome
		}
	}
	if got != surveyorconfig.CheckOK {
		t.Errorf("the second report carries %q for wiki-lister, want ok: %+v", got, rep.Sources)
	}
	if b.Settings.Sources != nil && len(b.Settings.Sources) != 0 {
		t.Error("the beater wrote into the caller's report instead of a copy")
	}
}

// The refusal log names the server's reason next to the status (#2382).
func TestBeaterRefusedSettingsLogNamesTheServerMessage(t *testing.T) {
	now := time.Now()
	api := &stubAPI{answer: &client.HeartbeatAnswer{SettingsWanted: true},
		postErr: &client.RemoteError{HTTPStatus: 400, Code: client.CodeHTTPFailed, Message: "http://example.com returned HTTP 400", ServerMessage: "the report contains the bearer token of the request"}}
	var logs []string
	b := newBeater(api, &now)
	b.Logf = func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) }
	b.Beat(context.Background(), State{Run: StateIdle})
	for _, l := range logs {
		if strings.Contains(l, "settings report refused") && strings.Contains(l, "the report contains the bearer token of the request") {
			return
		}
	}
	t.Fatalf("no refusal line with the server message: %v", logs)
}

func TestBeaterRunsPostCapsAlarmsAtSixteen(t *testing.T) {
	now := time.Now()
	api := &stubAPI{answer: &client.HeartbeatAnswer{}}
	b := newBeater(api, &now)
	b.Beat(context.Background(), State{Run: StateIdle})
	for i := 0; i < 20; i++ {
		r := finishedRun(i, componentproto.OutcomeFailed)
		r.KB = fmt.Sprintf("kb-%02d", i)
		r.Alarm = componentproto.AlarmFeedFailing
		b.Finished(r)
	}
	b.send()
	al := api.runPosts[0]["alarms"].([]any)
	if len(al) != 16 || al[0].(map[string]any)["kb"] != "kb-00" || al[15].(map[string]any)["kb"] != "kb-15" {
		t.Fatalf("alarms = %d, want the first 16 sorted", len(al))
	}
}

func TestBeaterAlarmChangedDuringThePostStaysDirty(t *testing.T) {
	now := time.Now()
	api := &stubAPI{answer: &client.HeartbeatAnswer{}}
	b := newBeater(api, &now)
	b.Beat(context.Background(), State{Run: StateIdle})
	bad := finishedRun(1, componentproto.OutcomeFailed)
	bad.Alarm = componentproto.AlarmFeedFailing
	b.Finished(bad)
	api.onRuns = func() { // a run ends while the post is in flight; the stub holds no Beater lock
		api.onRuns = nil
		b.Finished(finishedRun(2, componentproto.OutcomeOK))
	}
	b.send()
	b.mu.Lock()
	dirty := b.alarmsDirty
	b.mu.Unlock()
	if !dirty {
		t.Fatal("the post cleared a change made while it was in flight")
	}
	b.send()
	if len(api.runPosts) != 2 {
		t.Fatalf("posts = %d, want a second one carrying the cleared alarm", len(api.runPosts))
	}
	if al := api.runPosts[1]["alarms"].([]any); len(al) != 0 {
		t.Fatalf("alarms = %v", al)
	}
}

// A heartbeat refused with 403 logs the server's reason once, not a bare status
// on every beat; the runs report names the reason too.
func TestBeaterForbiddenHeartbeatLogsTheServerMessageOnce(t *testing.T) {
	now := time.Now()
	api := &stubAPI{answer: &client.HeartbeatAnswer{}, beatErr: &client.RemoteError{HTTPStatus: 403, Code: client.CodeHTTPFailed,
		Message: "http://example.com returned HTTP 403", ServerMessage: "wrong_token_kind: this route takes a surveyor token"}}
	var logs []string
	b := newBeater(api, &now)
	b.Logf = func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) }
	for i := 0; i < 3; i++ {
		b.send()
	}
	n := 0
	for _, l := range logs {
		if strings.Contains(l, "heartbeat") {
			n++
			if !strings.Contains(l, "wrong_token_kind: this route takes a surveyor token") {
				t.Errorf("the line lacks the server message: %q", l)
			}
		}
	}
	if n != 1 {
		t.Fatalf("%d heartbeat lines in 3 beats, want 1: %v", n, logs)
	}
	api.beatErr = nil // the token was fixed: a later refusal is logged again
	b.send()
	api.beatErr = &client.RemoteError{HTTPStatus: 403, Code: client.CodeHTTPFailed, ServerMessage: "again"}
	b.send()
	if len(logs) != 2 {
		t.Fatalf("a refusal after a good beat is not logged: %v", logs)
	}
}
