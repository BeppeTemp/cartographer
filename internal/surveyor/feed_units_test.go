package surveyor

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/client"
)

// unitsOfDoc are the units of the document pg/a.md, by status.
func unitsOfDoc(e *pollEnv) map[string][]string {
	out := map[string][]string{}
	for _, id := range e.k.units() {
		if strings.HasPrefix(id, "ingest/pg-a-md-") {
			s := str(e.k.pages[id].fm, "status")
			out[s] = append(out[s], id)
		}
	}
	return out
}

func (e *pollEnv) change(text string) Result {
	e.t.Helper()
	e.repo.commit(map[string]string{"pg/a.md": text})
	return e.mustPoll()
}

// AC-surveyor-units-need-their-source-4
func TestPollARevertedDocumentGetsANewUnit(t *testing.T) {
	e := newPollEnv(t, Config{})
	e.mustPoll()
	e.change("B")
	e.change("a")
	if got := unitsOfDoc(e); len(got["open"]) != 1 || len(got["skipped"]) != 2 {
		t.Fatalf("units = %v", got)
	}
	// The same entries listed again give no further unit.
	delete(e.feed(), "feed_cursor")
	res := e.mustPoll()
	if got := unitsOfDoc(e); res.Units != 0 || len(got["open"])+len(got["skipped"]) != 3 {
		t.Fatalf("units = %v (%s)", got, res.Summary)
	}
	// And a second round trip gets its own units.
	e.change("B")
	e.change("a")
	if got := unitsOfDoc(e); len(got["open"]) != 1 || len(got["skipped"]) != 4 {
		t.Fatalf("units = %v", got)
	}
}

// AC-surveyor-units-need-their-source-5
func TestPollANewRevisionSupersedesTheOpenUnit(t *testing.T) {
	e := newPollEnv(t, Config{})
	e.mustPoll()
	old := unitsOfDoc(e)["open"][0]
	res := e.change("B")
	got := unitsOfDoc(e)
	if len(got["open"]) != 1 || len(got["skipped"]) != 1 || got["skipped"][0] != old ||
		e.k.pages[old].fm["superseded_by"] != got["open"][0] || !strings.Contains(res.Summary, "1 superseded") {
		t.Fatalf("units = %v (%s)", got, res.Summary)
	}
}

// AC-surveyor-units-need-their-source-5
func TestPollAReusedBriefCarriesNoRunNotes(t *testing.T) {
	e := newPollEnv(t, Config{})
	e.mustPoll()
	for _, text := range []string{"B", "C"} {
		id := unitsOfDoc(e)["open"][0]
		e.k.pages[id].body += "\n\n> Surveyor note (2031-02-03T12:00:00Z, r1): released: nothing was written. "
		e.change(text)
		body := e.k.pages[unitsOfDoc(e)["open"][0]].body
		if strings.Contains(body, "Surveyor note") || strings.Count(body, "of this document changed") != 1 || !strings.Contains(body, "Brief: take the facts.") {
			t.Fatalf("after %s: %q", text, body)
		}
	}
}

// lookupFault fails the lookup of a document's earlier units. With stale, the
// first unit write that supersedes is refused, and only the lookup after it fails.
type lookupFault struct {
	*pkb
	refuse, stale, refused bool
}

func (f *lookupFault) CallTool(name string, args any) (client.ToolOutput, error) {
	a, _ := args.(map[string]any)
	if ops, _ := a["operations"].([]map[string]any); f.stale && !f.refused && name == "concept_batch" && len(ops) > 1 {
		f.refused = true
		return terr("stale_write: the concept changed"), nil
	}
	if where, _ := a["where"].([]string); name == "concept_list" && a["scope"] != nil && len(where) == 2 && strings.HasPrefix(where[1], "source=") && f.stale == f.refused {
		if f.refuse {
			return terr("unavailable"), nil
		}
		return client.ToolOutput{}, errors.New("connection reset")
	}
	return f.pkb.CallTool(name, args)
}

func TestPollAFailedLookupOfEarlierUnitsIsTriedAgain(t *testing.T) {
	for name, f := range map[string]lookupFault{
		"first write, transport": {}, "first write, refused": {refuse: true},
		"retry, transport": {stale: true}, "retry, refused": {stale: true, refuse: true},
	} {
		t.Run(name, func(t *testing.T) {
			e := newPollEnv(t, Config{})
			e.mustPoll()
			cursor := e.feed()["feed_cursor"]
			e.repo.commit(map[string]string{"pg/a.md": "B"})
			e.clock = e.clock.Add(25 * time.Hour)
			it, err := e.in.Next(context.Background(), "kb-a", e.k)
			if err != nil || it == nil {
				t.Fatalf("next: %v, %v", it, err)
			}
			rt, fault := e.rt(), f
			fault.pkb = e.k
			rt.Tools = &fault
			_, err = e.in.Run(context.Background(), it, rt)
			why, _ := e.feed()["feed_error"].(string)
			if err != nil {
				why = err.Error()
			}
			reason := "connection reset"
			if f.refuse {
				reason = "unavailable"
			}
			if !strings.Contains(why, "pg/a.md") || !strings.Contains(why, reason) || fault.refused != f.stale {
				t.Fatalf("reason %q, refused %v", why, fault.refused)
			}
			if got := unitsOfDoc(e); len(got["open"]) != 1 || len(got) != 1 || e.feed()["feed_cursor"] != cursor {
				t.Fatalf("units = %v, feed = %v", got, e.feed())
			}
			e.mustPoll()
			if got := unitsOfDoc(e); len(got["open"]) != 1 || len(got["skipped"]) != 1 || e.feed()["feed_cursor"] == cursor {
				t.Fatalf("units = %v, feed = %v", got, e.feed())
			}
		})
	}
}

// AC-surveyor-units-need-their-source-6
func TestPollAnUpgradeIngestsNoKnownDocumentAgain(t *testing.T) {
	e := newPollEnv(t, Config{})
	e.mustPoll()
	for _, id := range e.k.units() {
		for _, key := range []string{"observed_group", "observed_revision", "observed_at"} {
			delete(e.k.pages[id].fm, key)
		}
	}
	delete(e.feed(), "feed_cursor")
	if res := e.mustPoll(); res.Units != 0 || len(e.k.units()) != 2 {
		t.Fatalf("units %v (%s)", e.k.units(), res.Summary)
	}
}

// AC-surveyor-units-need-their-source-1
func TestIngestAUnitWhoseSourceWasNotReadWritesNothing(t *testing.T) {
	k := newIKB()
	// A private address is refused before any network.
	k.src("s/a", map[string]any{"locator": "http://127.0.0.1/doc"})
	k.unit("u/1", "s/a", "open", "any", nil)
	fetch := Response{Stop: StopToolUse, ToolCalls: []ToolCall{{ID: "0", Name: sourceFetchTool, Arguments: json.RawMessage(`{}`)}}}
	m := &smodel{Turns: append([]Response{fetch}, writeTurns("pages/a")...)}
	in := newInst(t, "large")
	res, err := in.Run(context.Background(), next(t, in, k), rtFor(k, m, "docs-aa"))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := k.pages["pages/a"]; ok || res.Commits != 0 {
		t.Fatalf("a page was written: %+v", res)
	}
	if k.status("u/1") != "open" || !strings.Contains(k.pages["u/1"].body, "released: the source was not read") || !strings.Contains(k.pages["u/1"].body, "The model said: done") || k.pages["s/a"].fm["ingest_status"] != "pending" {
		t.Fatalf("unit %v %q, source %v", k.pages["u/1"].fm, k.pages["u/1"].body, k.pages["s/a"].fm)
	}
}

// AC-surveyor-units-need-their-source-2
func TestIngestAUnitThatKeepsFailingIsBlocked(t *testing.T) {
	k := newIKB()
	k.gate = `{"pass":false,"lint_findings":[{}]}`
	k.src("s/a", nil)
	k.unit("u/1", "s/a", "open", "any", nil)
	run := func(m Model) {
		t.Helper()
		in := newInst(t, "large") // a restart: nothing is remembered
		it := next(t, in, k)
		if it == nil {
			t.Fatalf("unit not offered: %q", k.pages["u/1"].body)
		}
		_, _ = in.Run(context.Background(), it, rtFor(k, m, "docs-aa"))
	}
	for i := 1; i <= failedReleaseLimit; i++ {
		if k.status("u/1") != "open" {
			t.Fatalf("status %s before run %d: %q", k.status("u/1"), i, k.pages["u/1"].body)
		}
		run(&smodel{Turns: writeTurns("pages/a")})
		if i == 4 {
			run(&smodel{}) // an error of the model is neither counted nor ends the count
			// Nor is a gate_check the KB cannot answer.
			gate := k.gate
			k.gate = "not json"
			run(&smodel{Turns: writeTurns("pages/a")})
			k.gate = gate
			k.gateErr = true
			run(&smodel{Turns: writeTurns("pages/a")})
			k.gateErr = false
		}
	}
	if k.status("u/1") != "blocked" || !strings.Contains(k.pages["u/1"].body, "blocked after 8 consecutive runs") {
		t.Fatalf("status %s: %q", k.status("u/1"), k.pages["u/1"].body)
	}
	if n := failedReleases(k.pages["u/1"].body); n != 0 {
		t.Fatalf("a reopened unit starts at %d", n)
	}
}

// AC-surveyor-units-need-their-source-3
func TestIngestAReleasedFeedUnitIsSupersededByTheNewerRevision(t *testing.T) {
	k := newIKB()
	k.src("s/a", nil)
	const group = "a!=b.md"
	k.unit("u/old", "s/a", "open", "any", map[string]any{"observed_group": group, "observed_at": "2031-02-01T00:00:00Z"})
	in := newInst(t, "large")
	it := next(t, in, k)
	k.unit("u/new", "s/a", "open", "any", map[string]any{"observed_group": group, "observed_at": "2031-02-02T00:00:00Z"})
	if _, err := in.Run(context.Background(), it, rtFor(k, &smodel{Turns: []Response{{Stop: StopEnd, Text: "no"}}}, "docs-aa")); err != nil {
		t.Fatal(err)
	}
	if k.status("u/old") != "skipped" || k.pages["u/old"].fm["superseded_by"] != "u/new" {
		t.Fatalf("old = %v", k.pages["u/old"].fm)
	}
}

func TestIngestReleasingASupersededUnitClosesTheSource(t *testing.T) {
	k := newIKB()
	k.src("s/a", nil)
	k.unit("u/old", "s/a", "open", "any", map[string]any{"observed_group": "a.md", "observed_at": "2031-02-01T00:00:00Z"})
	in := newInst(t, "large")
	it := next(t, in, k)
	k.unit("u/new", "s/a", "done", "any", map[string]any{"observed_group": "a.md", "observed_at": "2031-02-02T00:00:00Z"})
	if _, err := in.Run(context.Background(), it, rtFor(k, &smodel{Turns: []Response{{Stop: StopEnd, Text: "no"}}}, "docs-aa")); err != nil {
		t.Fatal(err)
	}
	if got := k.pages["s/a"].fm["ingest_status"]; k.status("u/old") != "skipped" || got != "ingested" {
		t.Fatalf("old = %v, source ingest_status = %v", k.pages["u/old"].fm, got)
	}
}

func TestIngestASupersededUnitIsSkippedNotBlocked(t *testing.T) {
	k := newIKB()
	k.src("s/a", nil)
	k.unit("u/old", "s/a", "open", "any", map[string]any{"observed_group": "a.md", "observed_at": "2031-02-01T00:00:00Z"})
	k.pages["u/old"].body += strings.Repeat("\n> Surveyor note (2031-02-01T00:00:00Z, r1): released: the run was cut by its budget.", failedReleaseLimit-1)
	in := newInst(t, "large")
	it := next(t, in, k)
	k.unit("u/new", "s/a", "open", "any", map[string]any{"observed_group": "a.md", "observed_at": "2031-02-02T00:00:00Z"})
	if _, err := in.Run(context.Background(), it, rtFor(k, &smodel{Turns: []Response{{Stop: StopEnd, Text: "no"}}}, "docs-aa")); err != nil {
		t.Fatal(err)
	}
	if k.status("u/old") != "skipped" || k.pages["u/old"].fm["superseded_by"] != "u/new" {
		t.Fatalf("old = %v %q", k.pages["u/old"].fm, k.pages["u/old"].body)
	}
}
