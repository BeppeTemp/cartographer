package mcpserver

import (
	"context"
	"slices"
	"sort"
	"time"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/componentproto"
)

// How each Surveyor task ended last, per (KB, perimeter, task kind): replicas of
// one perimeter share the entry. Held by runHistory, under its mutex, and stored
// in its file. No error text, run id, replica or principal; every time is the
// server's receipt time.
//
// Whole marks an entry last written by a principal that writes the whole KB
// (writesWholeKB), those who can read it in /health: one narrowed to part of the
// KB may report, but cannot change, drop or push out such an entry.
const (
	maxOutcomesPerKB     = 32
	outcomeFailures      = 3
	outcomeFailingAfter  = 24 * time.Hour
	outcomeShownFor      = 14 * 24 * time.Hour
	surveyorStateFailing = "failing"
)

type outcomeKey struct{ kb, perimeter, task string }

// historyOutcome is one entry. Failures > 0 is an open series.
type historyOutcome struct {
	KB         string    `json:"kb"`
	Perimeter  string    `json:"perimeter"`
	Task       string    `json:"task"`
	Failures   int       `json:"failures,omitempty"`
	Code       string    `json:"code,omitempty"`
	Since      time.Time `json:"since,omitzero"`
	LastFailed time.Time `json:"last_failed,omitzero"`
	LastOK     time.Time `json:"last_ok,omitzero"`
	LastRun    time.Time `json:"last_run"`
	Whole      bool      `json:"whole,omitempty"`
}

// noteOutcomeLocked applies one run, received at now, to its entry. skipped and
// budget_exhausted say nothing.
func (h *runHistory) noteOutcomeLocked(perimeter string, r surveyorRun, now time.Time) {
	if r.Outcome != componentproto.OutcomeOK && r.Outcome != componentproto.OutcomeFailed {
		return
	}
	k := outcomeKey{r.KB, perimeter, r.Task}
	o := h.outcomes[k]
	if o == nil {
		o = &historyOutcome{KB: r.KB, Perimeter: perimeter, Task: r.Task}
		h.outcomes[k] = o
	}
	if o.Whole && !r.wholeKB {
		return
	}
	o.Whole = r.wholeKB
	o.LastRun = now
	answered := r.ModelAnswered != nil && *r.ModelAnswered
	if r.Outcome == componentproto.OutcomeFailed {
		if o.Failures == 0 {
			o.Since = now
		}
		o.Failures++
		o.LastFailed = now
		if o.Code != componentproto.AlarmAuthRefused || answered {
			o.Code = r.Code
		}
	} else {
		// A code about the model ends only with a run in which the model
		// answered (a poll of an unchanged feed says nothing about the key). Such
		// a run does not move LastOK either, or a frequent one would keep the
		// series from ever reaching outcomeFailingAfter.
		aboutModel := o.Code == componentproto.AlarmAuthRefused || o.Code == componentproto.AlarmModelUnreachable
		if !aboutModel || r.ModelAnswered == nil || answered {
			o.Failures, o.Code, o.Since, o.LastFailed = 0, "", time.Time{}, time.Time{}
			o.LastOK = now
		}
	}
	h.capOutcomesLocked(r.KB)
}

// capOutcomesLocked keeps maxOutcomesPerKB entries of kb, dropping first those
// that are not Whole and then the least recent: perimeter and task are free text, and the cap is per KB so that the writer of
// one cannot push out another's.
func (h *runHistory) capOutcomesLocked(kb string) {
	var keys []outcomeKey
	for k := range h.outcomes {
		if k.kb == kb {
			keys = append(keys, k)
		}
	}
	if len(keys) <= maxOutcomesPerKB {
		return
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := h.outcomes[keys[i]], h.outcomes[keys[j]]
		if a.Whole != b.Whole {
			return b.Whole
		}
		return a.LastRun.Before(b.LastRun)
	})
	for _, k := range keys[:len(keys)-maxOutcomesPerKB] {
		delete(h.outcomes, k)
	}
}

// loadOutcomesLocked keeps the valid entries: a hand edit drops its own alone.
func (h *runHistory) loadOutcomesLocked(list []historyOutcome) {
	kbs := map[string]bool{}
	for _, o := range list {
		if !validHistoryRow(historyRow{KB: o.KB, Perimeter: o.Perimeter, Task: o.Task, Outcome: componentproto.OutcomeOK}) ||
			o.LastRun.IsZero() || o.Failures < 0 || (o.Code != "" && !validReportedAlarm(o.Code)) ||
			(o.Failures > 0 && (o.Since.IsZero() || o.LastFailed.IsZero())) {
			continue
		}
		h.outcomes[outcomeKey{o.KB, o.Perimeter, o.Task}] = &o
		kbs[o.KB] = true
	}
	for kb := range kbs {
		h.capOutcomesLocked(kb)
	}
}

// outcomesLocked is the list of the file, in a stable order.
func (h *runHistory) outcomesLocked() []historyOutcome {
	var out []historyOutcome
	for _, o := range h.outcomes {
		out = append(out, *o)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		return a.KB+"\x00"+a.Perimeter+"\x00"+a.Task < b.KB+"\x00"+b.Perimeter+"\x00"+b.Task
	})
	return out
}

// failing is the rule of what is worth a person's attention at now. The 24 hours
// are measured at the last failed run, never at now: quick failures that stop do
// not become a warning by waiting.
func (o *historyOutcome) failing(now time.Time) bool {
	if o.Failures == 0 {
		return false
	}
	if o.Code == componentproto.AlarmAuthRefused {
		return true
	}
	good := o.LastOK
	if good.IsZero() {
		good = o.Since
	}
	return o.Failures >= outcomeFailures && o.LastFailed.Sub(good) >= outcomeFailingAfter && now.Sub(o.LastRun) < outcomeShownFor
}

// KBSurveyor is the failing Surveyor of one KB in /health.
type KBSurveyor struct {
	State string `json:"state"`
	Code  string `json:"code,omitempty"`
	Since string `json:"since"`
}

// health is the oldest failing entry of kb, nil when none. Memory only (D2595).
func (h *runHistory) health(kb string, now time.Time) *KBSurveyor {
	h.mu.Lock()
	defer h.mu.Unlock()
	var oldest *historyOutcome
	for k, o := range h.outcomes {
		if k.kb != kb || !o.failing(now) {
			continue
		}
		if oldest == nil || o.Since.Before(oldest.Since) ||
			(o.Since.Equal(oldest.Since) && o.Perimeter+"/"+o.Task < oldest.Perimeter+"/"+oldest.Task) {
			oldest = o
		}
	}
	if oldest == nil {
		return nil
	}
	return &KBSurveyor{State: surveyorStateFailing, Code: oldest.Code, Since: oldest.Since.UTC().Format(time.RFC3339)}
}

// surveyorHealthVisible admits who can act on a failing Surveyor: an identified
// principal that is admin or writes the whole KB.
func surveyorHealthVisible(ctx context.Context, name string) bool {
	return writesWholeKB(auth.PrincipalFromContext(ctx), name)
}

// writesWholeKB is an identified principal that is admin or writes all of kb.
func writesWholeKB(p auth.Principal, kb string) bool {
	return p.ID != "" && (p.Policy.Admin || p.Policy.AllowsWholeKB(kb, true))
}

// dropUndeclared removes the entries of perimeter that a beat no longer
// declares: a task kind missing from a non-empty tasks, or a KB missing from
// declared (the kbs as sent, so an unmounted KB keeps its entries). Only where
// writes admits the caller for the KB and the entry.
func (h *runHistory) dropUndeclared(perimeter string, declared []string, tasks []surveyorTask, writes func(kb string, whole bool) bool) {
	h.mu.Lock()
	dropped := false
	for k, o := range h.outcomes {
		if k.perimeter != perimeter || !writes(k.kb, o.Whole) {
			continue
		}
		gone := !slices.Contains(declared, k.kb) ||
			(len(tasks) > 0 && !slices.ContainsFunc(tasks, func(t surveyorTask) bool { return t.Kind == k.task }))
		if gone {
			delete(h.outcomes, k)
			dropped = true
		}
	}
	if dropped {
		h.gen++
	}
	h.mu.Unlock()
	if dropped {
		h.flush()
	}
}

// failingTasks names, per KB of kbs, the task kinds of perimeter whose last run
// failed; nil when there is none.
func (h *runHistory) failingTasks(perimeter string, kbs []string) map[string][]string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out map[string][]string
	for k, o := range h.outcomes {
		if k.perimeter != perimeter || o.Failures == 0 || !slices.Contains(kbs, k.kb) {
			continue
		}
		if out == nil {
			out = map[string][]string{}
		}
		out[k.kb] = append(out[k.kb], k.task)
	}
	for _, tasks := range out {
		sort.Strings(tasks)
	}
	return out
}
