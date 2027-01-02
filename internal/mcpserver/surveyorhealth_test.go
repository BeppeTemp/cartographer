package mcpserver

import (
	"encoding/json"
	"fmt"
	"github.com/BeppeTemp/cartographer/internal/componentproto"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/config"
)

var outcomeSeq int

// outcome adds one run of a new id for kb-a, perimeter per, at now.
func outcome(h *runHistory, per, task, result, code string, answered bool, at time.Time) {
	outcomeSeq++
	r := histRun(fmt.Sprintf("o-%d", outcomeSeq), task, result, 0, 0)
	r.Code, r.ModelAnswered = code, &answered
	h.add("p0", per, "rep", []surveyorRun{r}, at)
}

// AC-surveyor-tray-warning-8
func TestSurveyorOutcomeFailingRule(t *testing.T) {
	h := newRunHistory()
	at := func(d time.Duration) time.Time { return histNow.Add(d) }
	outcome(h, "key", "prompt", "failed", "auth_refused", false, at(0))
	if got := h.health("kb-a", at(0)); got == nil || got.Code != "auth_refused" {
		t.Fatalf("a refused key: %+v", got)
	}
	h = newRunHistory()
	for i := range 3 {
		outcome(h, "per", "prompt", "failed", "", false, at(time.Duration(i)*time.Hour))
	}
	if got := h.health("kb-a", at(100*time.Hour)); got != nil {
		t.Fatalf("three quick failures: %+v", got)
	}
	outcome(h, "per", "prompt", "failed", "", false, at(25*time.Hour))
	if got := h.health("kb-a", at(25*time.Hour)); got == nil || got.Since != histNow.Format(time.RFC3339) {
		t.Fatalf("after 25 hours: %+v", got)
	}
	if got := h.health("kb-a", at(25*time.Hour+outcomeShownFor)); got != nil {
		t.Fatalf("after 14 days: %+v", got)
	}
	outcome(h, "per", "prompt", "failed", "auth_refused", false, at(26*time.Hour))
	if h.health("kb-a", at(60*24*time.Hour)) == nil {
		t.Fatal("a refused key stopped being shown")
	}
}

// AC-surveyor-tray-warning-9, AC-surveyor-tray-warning-10
func TestSurveyorOutcomeSinceStaysAndRunsCountOnce(t *testing.T) {
	h, path, _ := newTestHistory(t, histNow)
	r := histRun("same", "prompt", "failed", 0, 0)
	h.add("p0", "per", "rep", []surveyorRun{r}, histNow)
	h.add("p0", "per", "rep", []surveyorRun{r}, histNow.Add(time.Hour))
	if o := h.outcomes[outcomeKey{"kb-a", "per", "prompt"}]; o.Failures != 1 {
		t.Fatalf("a re-post counted: %+v", o)
	}
	h2 := newRunHistory()
	h2.load(path, histNow)
	outcome(h2, "per", "prompt", "failed", "model_unreachable", false, histNow.Add(25*time.Hour))
	outcome(h2, "per", "prompt", "failed", "auth_refused", false, histNow.Add(26*time.Hour))
	if got := h2.health("kb-a", histNow.Add(26*time.Hour)); got == nil || got.Since != histNow.Format(time.RFC3339) {
		t.Fatalf("since moved: %+v", got)
	}
}

// AC-surveyor-tray-warning-11
func TestSurveyorOutcomeOnlyAnAnswerEndsAKeySeries(t *testing.T) {
	h := newRunHistory()
	outcome(h, "per", "poll", "failed", "auth_refused", false, histNow)
	outcome(h, "per", "poll", "failed", "", false, histNow) // the code stays
	outcome(h, "per", "poll", "ok", "", false, histNow)
	if got := h.health("kb-a", histNow); got == nil || got.Code != "auth_refused" {
		t.Fatalf("ended by a run without an answer: %+v", got)
	}
	outcome(h, "per", "poll", "ok", "", true, histNow)
	if got := h.health("kb-a", histNow); got != nil {
		t.Fatalf("not ended: %+v", got)
	}
	outcome(h, "per", "poll", "failed", "auth_refused", false, histNow)
	old := histRun("older-surveyor", "poll", "ok", 0, 0)
	h.add("p0", "per", "rep", []surveyorRun{old}, histNow)
	if got := h.health("kb-a", histNow); got != nil {
		t.Fatalf("an older Surveyor's good run: %+v", got)
	}
}

// AC-surveyor-tray-warning-12
func TestSurveyorOutcomesKeepTheFileAtVersionOne(t *testing.T) {
	h, path, _ := newTestHistory(t, histNow)
	outcome(h, "per", "prompt", "failed", "auth_refused", false, histNow)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var previous struct {
		Version int                         `json:"version"`
		Days    map[string][]historyRow     `json:"days"`
		Seen    map[string]historySeenEntry `json:"seen"`
	}
	if err := json.Unmarshal(data, &previous); err != nil || previous.Version != 1 || len(previous.Days) != 1 {
		t.Fatalf("%v %+v", err, previous)
	}
	old, _ := json.Marshal(previous)
	if err := os.WriteFile(path, old, 0o600); err != nil {
		t.Fatal(err)
	}
	h2 := newRunHistory()
	h2.load(path, histNow)
	if runs, _ := histTotal(h2, "kb-a"); runs != 1 || len(h2.outcomes) != 0 {
		t.Fatalf("runs %d outcomes %d", runs, len(h2.outcomes))
	}
}

// AC-surveyor-tray-warning-13, AC-surveyor-tray-warning-15
func TestSurveyorOutcomesPerPerimeterAndCap(t *testing.T) {
	h := newRunHistory()
	outcome(h, "first", "prompt", "failed", "auth_refused", false, histNow)
	outcome(h, "second", "prompt", "failed", "auth_refused", false, histNow.Add(time.Hour))
	if got := h.health("kb-a", histNow.Add(time.Hour)); got.Since != histNow.Format(time.RFC3339) {
		t.Fatalf("not the older: %+v", got)
	}
	outcome(h, "first", "prompt", "ok", "", true, histNow.Add(2*time.Hour))
	if got := h.health("kb-a", histNow.Add(2*time.Hour)); got == nil || got.Since != histNow.Add(time.Hour).Format(time.RFC3339) {
		t.Fatalf("not the other: %+v", got)
	}
	for i := range maxOutcomesPerKB + 1 {
		r := histRun(fmt.Sprintf("b-%d", i), "prompt", "failed", 0, 0)
		r.KB = "kb-b"
		h.add("p0", fmt.Sprintf("p-%d", i), "rep", []surveyorRun{r}, histNow.Add(3*time.Hour))
	}
	if len(h.outcomes) != 2+maxOutcomesPerKB {
		t.Fatalf("entries = %d", len(h.outcomes))
	}
}

// failingRun posts one failed run of kb-a by the token, refused key by default.
func failingRun(t *testing.T, f *surveyorFixture, id, task, errText string) {
	t.Helper()
	r := runOf(f, 1, "kb-a")
	r["run_id"], r["task"], r["outcome"], r["code"], r["model_answered"], r["error"] = id, task, "failed", "auth_refused", false, errText
	if rr := f.postRuns("surv", runsBodyOf([]map[string]any{r})); rr.Code != 200 {
		t.Fatalf("%d %s", rr.Code, rr.Body)
	}
}

func getPath(f *surveyorFixture, token, path string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rr := httptest.NewRecorder()
	f.h.ServeHTTP(rr, req)
	return rr
}

// AC-surveyor-tray-warning-14
func TestSurveyorOutcomesDroppedWhenNoLongerDeclared(t *testing.T) {
	t.Parallel()
	f := historyFixture(t, t.TempDir())
	failingRun(t, f, "r-1", "prompt", "")
	has := func() bool { return f.multi.runHistory.health("kb-a", f.clock.now()) != nil }
	rr := f.post(t, "surv", beat(map[string]any{"tasks": []map[string]any{{"kind": "prompt"}}}))
	if !strings.Contains(rr.Body.String(), `"failing":{"kb-a":["prompt"]}`) || !has() {
		t.Fatalf("answer = %s", rr.Body)
	}
	// A principal that cannot write kb-a removes nothing.
	f.multi.runHistory.dropUndeclared("team-a", []string{"kb-b"}, nil, func(string, bool) bool { return false })
	if !has() {
		t.Fatal("removed")
	}
	f.beatOK(t, "surv", beat(map[string]any{"tasks": []map[string]any{{"kind": "repair"}}}))
	if has() {
		t.Fatal("an undeclared task is kept")
	}
	failingRun(t, f, "r-2", "prompt", "")
	f.multi.runHistory.dropUndeclared("team-a", []string{"kb-b"}, nil, func(string, bool) bool { return true })
	if has() {
		t.Fatal("an undeclared KB is kept")
	}
}

// AC-surveyor-tray-warning-16, AC-surveyor-tray-warning-17, AC-surveyor-tray-warning-18, AC-surveyor-tray-warning-19
func TestHealthSurveyorFieldAndVisibility(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	f := historyFixture(t, dir)
	const marker = "zzmarkerzz"
	rule := func(p auth.Permission) auth.Policy { return auth.Policy{Permissions: []auth.Permission{p}} }
	ts := auth.NewScopedTokenStore([]auth.ScopedToken{
		{Token: "surv", Principal: "surv", Kind: auth.KindSurveyor, Policy: rule(auth.Permission{KB: "kb-a", Write: true})},
		{Token: "admin", Principal: "admin", Policy: auth.Policy{Admin: true}},
		{Token: "reader", Principal: "reader", Policy: rule(auth.Permission{KB: "kb-a"})},
		{Token: "map", Principal: "map", Policy: rule(auth.Permission{KB: "kb-a", Write: true, Maps: []string{"one"}})},
		{Token: "drafts", Principal: "drafts", Policy: rule(auth.Permission{KB: "kb-a", Write: true, DraftsOnly: true})},
		{Token: "other", Principal: "other", Policy: rule(auth.Permission{KB: "kb-b", Write: true})},
	})
	f.h = ts.Middleware(f.multi.Handler())
	ready := func() string {
		var h map[string]any
		_ = json.Unmarshal(getPath(f, "admin", "/health").Body.Bytes(), &h)
		return fmt.Sprint(h["status"], h["ready"], getPath(f, "", "/ready").Code, getPath(f, "", "/ready").Body)
	}
	before := ready()
	failingRun(t, f, "r-1", "prompt", marker)
	if after := ready(); after != before {
		t.Fatalf("readiness changed: %s -> %s", before, after)
	}
	for _, token := range []string{"admin", "surv", "reader", "map", "drafts", "other", ""} {
		body := getPath(f, token, "/health").Body.String()
		want := token == "admin" || token == "surv"
		if got := strings.Contains(body, `"surveyor":{"state":"failing","code":"auth_refused","since":"2026-01-10T12:00:00Z"}`); got != want {
			t.Errorf("%q: field = %v: %s", token, got, body)
		}
		if !want && strings.Contains(body, "surveyor\"") {
			t.Errorf("%q: the field is named: %s", token, body)
		}
		if strings.Contains(body, marker) {
			t.Errorf("%q: error text in /health", token)
		}
	}
	data, err := os.ReadFile(config.SurveyorHistoryPath(dir))
	if err != nil || strings.Contains(string(data), marker) || !strings.Contains(string(data), `"outcomes"`) {
		t.Fatalf("file: %v %s", err, data)
	}
	shown := func() bool { return strings.Contains(getPath(f, "admin", "/health").Body.String(), `"surveyor":`) }
	srv := f.multi.set().servers["kb-a"]
	k, ok := f.multi.UnmountKB("kb-a")
	if !ok || shown() {
		t.Fatalf("unmounted KB still shown (%v)", ok)
	}
	if err := f.multi.MountKBLive("kb-a", func(s *Server) { RegisterKBTools(s, k, Deps{}); s.now = srv.now }); err != nil {
		t.Fatal(err)
	}
	if !shown() {
		t.Fatal("mounted again, not shown")
	}
}

// A principal that does not write the whole KB cannot end, rewrite or push out
// the entry of one that does.
func TestSurveyorOutcomesNarrowWriterCannotErase(t *testing.T) {
	h := &runHistory{outcomes: map[outcomeKey]*historyOutcome{}}
	now := time.Now()
	h.noteOutcomeLocked("team-a", surveyorRun{KB: "kb-a", Task: "ingest", Outcome: componentproto.OutcomeFailed,
		Code: componentproto.AlarmAuthRefused, wholeKB: true}, now)
	h.noteOutcomeLocked("team-a", surveyorRun{KB: "kb-a", Task: "ingest", Outcome: componentproto.OutcomeOK}, now)
	for i := range 2 * maxOutcomesPerKB {
		h.noteOutcomeLocked("team-a", surveyorRun{KB: "kb-a", Task: fmt.Sprintf("t%d", i),
			Outcome: componentproto.OutcomeOK}, now.Add(time.Duration(i+1)*time.Second))
	}
	if got := h.health("kb-a", now); got == nil || got.Code != componentproto.AlarmAuthRefused {
		t.Fatalf("health = %+v, want the failure of the whole-KB writer", got)
	}
	if len(h.outcomes) != maxOutcomesPerKB {
		t.Fatalf("entries = %d", len(h.outcomes))
	}
}
