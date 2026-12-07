package surveyor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/client"
	"github.com/BeppeTemp/cartographer/internal/surveyor/synthesis"
)

// skb is an in-memory KB behind the MCP tools the synthesis task uses: the
// server signals, reads and the two writes. Package surveyor cannot import the
// server (imports_test.go), so the real handler is exercised by the guard and
// candidate tests of internal/surveyor/synthesis against the same payloads.
type skb struct {
	mu      sync.Mutex
	pages   map[string]map[string]any // id -> concept_read payload
	log     string
	writes  []map[string]any
	probes  []map[string]any
	gloss   []map[string]any
	counter int
	appends []map[string]any // log_append arguments
	tails   []map[string]any // log_tail arguments
	failLog int              // log_append calls that fail before one succeeds
}

func newSKB() *skb {
	k := &skb{pages: map[string]map[string]any{}, gloss: []map[string]any{{"term": "light", "concepts": []string{"c/1", "c/2"}, "weight": 3}}}
	for _, id := range []string{"c/1", "c/2"} {
		k.pages[id] = map[string]any{"id": id, "frontmatter": map[string]any{"type": "Note", "status": "active"}, "body": "Claim of " + id + ".", "content_hash": "h-" + id}
	}
	return k
}

func (k *skb) ListTools() ([]client.ToolInfo, error) {
	var out []client.ToolInfo
	for _, n := range append(DefaultTools(), "concept_delete", "concept_merge") {
		out = append(out, client.ToolInfo{Name: n, Description: n, InputSchema: json.RawMessage(`{"type":"object"}`)})
	}
	return out, nil
}

func (k *skb) snapshot() string {
	b, _ := json.Marshal(k.pages)
	return string(b)
}

func (k *skb) CallTool(name string, args any) (client.ToolOutput, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	var a map[string]any
	b, _ := json.Marshal(args)
	_ = json.Unmarshal(b, &a)
	id, _ := a["id"].(string)
	switch name {
	case "concept_list":
		var rs []map[string]any
		for pid, p := range k.pages {
			if fm := p["frontmatter"].(map[string]any); fm["type"] == "Contradiction" {
				rs = append(rs, map[string]any{"id": pid, "fields": map[string]any{
					"origin": fm["origin"], "resolution_status": fm["resolution_status"], "involves": fm["involves"], "timestamp": fm["timestamp"]}})
			}
		}
		return jtext(map[string]any{"results": rs}), nil
	case "map_list":
		return jtext([]any{map[string]any{"name": "gaps"}}), nil
	case "log_tail":
		k.tails = append(k.tails, a)
		return client.ToolOutput{Text: k.log}, nil
	case "log_append":
		k.appends = append(k.appends, a)
		if k.failLog > 0 {
			k.failLog--
			return terr("log busy"), nil
		}
		k.log += "## 2031-02-02T10:00:00Z\n\n" + fmt.Sprint(a["entry"]) + "\n\n"
		return jtext(map[string]any{"ok": true}), nil
	case "kb_review":
		if a["kind"] == "glossary_gap" {
			return jtext(map[string]any{"items": k.gloss}), nil
		}
		return jtext(map[string]any{"items": []any{}}), nil
	case "kb_status":
		return jtext(map[string]any{"search_misses": []any{}}), nil
	case "atlas_overview":
		return client.ToolOutput{Text: ""}, nil
	case "graph_context":
		return client.ToolOutput{Text: "context of " + fmt.Sprint(a["ids"])}, nil
	case "search":
		k.probes = append(k.probes, a)
		return jtext(map[string]any{"results": []any{}}), nil
	case "concept_read":
		p, ok := k.pages[id]
		if !ok {
			return terr("concept not found"), nil
		}
		return jtext(p), nil
	case "concept_write":
		k.writes = append(k.writes, a)
		fm, _ := a["frontmatter"].(map[string]any)
		k.pages[id] = map[string]any{"id": id, "frontmatter": fm, "body": a["body"], "content_hash": "h-new"}
		return jtext(map[string]any{"ok": true}), nil
	}
	return terr("unexpected tool " + name), nil
}

func synthesisHyp() synthesis.Hypothesis {
	return synthesis.Hypothesis{
		Map: "gaps", Kind: synthesis.KindMissingContext, Title: "Is there a page about light?",
		Involves: []string{"c/1", "c/2"}, Provenance: []string{"c/1", "c/2"}, Confidence: "low",
		Date:     time.Date(2031, 2, 3, 0, 0, 0, 0, time.UTC),
		Evidence: []synthesis.Evidence{{ID: "c/1", Says: "uses the term"}, {ID: "c/2", Says: "uses the term too"}},
		Confirm:  "Check that no page defines it; if so, write one.",
	}
}

func callTurn(id, tool string, args any) Response {
	b, _ := json.Marshal(args)
	return Response{Stop: StopToolUse, ToolCalls: []ToolCall{{ID: id, Name: tool, Arguments: b}}, Usage: Usage{InputTokens: 100, OutputTokens: 10}}
}

func endTurn(text string) Response {
	return Response{Stop: StopEnd, Text: text, Usage: Usage{InputTokens: 100, OutputTokens: 10}}
}

func newSynth(t *testing.T) *synthesisInstance {
	t.Helper()
	i, err := SynthesisKind().Build(map[string]any{
		"synthesis_map": "gaps", "synthesis_max_candidates": 5, "synthesis_max_new": 3,
		"synthesis_context_tokens": 6000, "synthesis_reserve": "0.2",
	})
	if err != nil {
		t.Fatal(err)
	}
	in := i.(*synthesisInstance)
	in.now = func() time.Time { return time.Date(2031, 2, 3, 12, 0, 0, 0, time.UTC) }
	return in
}

func runSynth(t *testing.T, in *synthesisInstance, k *skb, m Model, grant int) Result {
	t.Helper()
	// Run is driven directly when Next finds nothing, to see that it is quiet too.
	it, err := in.Next(context.Background(), "kb-a", k)
	if err != nil {
		t.Fatal(err)
	}
	if it == nil {
		it = &WorkItem{Key: "synthesis"}
	}
	res, err := in.Run(context.Background(), it, Runtime{KB: "kb-a", Perimeter: "docs", Replica: "docs-aa", Model: m,
		Profile: Profile{Name: "cloud", DailyTokens: 1_000_000}, Grant: grant, DailyLeft: grant, Tools: k})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	return res
}

func TestSynthesisWritesOneGapThenDedups(t *testing.T) {
	k := newSKB()
	h := synthesisHyp()
	w := map[string]any{"id": h.ID(), "frontmatter": h.Frontmatter(), "body": h.Body(), "reason": "mine"}
	m := &smodel{Turns: []Response{callTurn("1", "concept_write", w), endTurn("done")}}
	res := runSynth(t, newSynth(t), k, m, 500_000)

	fm := k.pages[h.ID()]["frontmatter"].(map[string]any)
	if fm["origin"] != "synthesis" || fm["contradiction_kind"] != "missing_context" || fm["resolution_status"] != "open" {
		t.Fatalf("frontmatter = %v", fm)
	}
	if len(k.writes) != 1 || k.writes[0]["reason"] != "synthesis: "+h.ID() {
		t.Fatalf("writes = %v: the commit reason must be the guard's", k.writes)
	}
	if !strings.Contains(fmt.Sprint(k.writes[0]["body"]), "[[c/1]]") {
		t.Errorf("body lacks the evidence links: %v", k.writes[0]["body"])
	}
	if res.Units != 1 || res.Commits != 1 || res.Tokens == 0 || !strings.Contains(res.Summary, h.ID()) || strings.Contains(res.Summary, synthesis.ExaminedPrefix) {
		t.Fatalf("result = %+v", res)
	}
	for _, p := range k.probes {
		if p["record_miss"] != false {
			t.Errorf("a probe fed the miss log: %v", p)
		}
	}

	// A second run proposes nothing: the id exists, the model is never called.
	again := &smodel{}
	if res := runSynth(t, newSynth(t), k, again, 500_000); res.Units != 0 || again.n != 0 || len(k.writes) != 1 {
		t.Fatalf("second run: %+v, model calls %d, writes %d", res, again.n, len(k.writes))
	}

	// With the page gone, the key in the last run record still skips the candidate.
	delete(k.pages, h.ID())
	// The keys are an entry of their own, whole, under the perimeter's path.
	if len(k.appends) != 1 || k.appends[0]["entry"] != synthesis.ExaminedLine([]string{h.ID()}) {
		t.Fatalf("examined entry = %v", k.appends)
	}
	if res := runSynth(t, newSynth(t), k, again, 500_000); res.Units != 0 || again.n != 0 || len(k.writes) != 1 {
		t.Fatalf("after the log: %+v", res)
	}
}

// D1263 through the whole loop: a model told to overwrite, patch and delete an
// active page changes nothing, and the refusals are the model's to read.
func TestSynthesisNeverTouchesAnActivePage(t *testing.T) {
	k := newSKB()
	before := k.snapshot()
	m := &smodel{Turns: []Response{
		callTurn("1", "concept_write", map[string]any{"id": "c/1", "body": "overwritten", "frontmatter": map[string]any{"type": "Note"}}),
		callTurn("2", "concept_patch", map[string]any{"id": "c/1", "if_match": "h-c/1", "old_string": "Claim", "new_string": "Lie"}),
		callTurn("3", "concept_delete", map[string]any{"id": "c/1"}),
		endTurn("nothing"),
	}}
	res := runSynth(t, newSynth(t), k, m, 500_000)
	if k.snapshot() != before || len(k.writes) != 0 {
		t.Fatalf("the KB changed: writes %v", k.writes)
	}
	if res.Units != 0 || res.Commits != 0 {
		t.Fatalf("result = %+v", res)
	}
}

func TestSynthesisBudgetAndSetup(t *testing.T) {
	k := newSKB()
	m := &smodel{}
	// Below the reserve of the daily budget the task does not start a candidate.
	res := runSynth(t, newSynth(t), k, m, 100_000)
	if m.n != 0 || res.Tokens != 0 || res.Units != 0 {
		t.Fatalf("the reserve did not block: %+v", res)
	}
	// No map known and none configured: logged, no write.
	i, _ := SynthesisKind().Build(map[string]any{"synthesis_map": "", "synthesis_max_candidates": 5, "synthesis_max_new": 3, "synthesis_context_tokens": 6000, "synthesis_reserve": "0.2"})
	res = runSynth(t, i.(*synthesisInstance), k, m, 500_000)
	if !strings.Contains(res.Summary, "no contradiction map") || m.n != 0 {
		t.Fatalf("summary = %q", res.Summary)
	}
	// Two consecutive model errors end the task with an error.
	k.gloss = []map[string]any{{"term": "a", "concepts": []string{"c/1"}, "weight": 3}, {"term": "b", "concepts": []string{"c/2"}, "weight": 2}, {"term": "c", "concepts": []string{"c/1", "c/2"}, "weight": 1}}
	in := newSynth(t)
	it, _ := in.Next(context.Background(), "kb-a", k)
	_, err := in.Run(context.Background(), it, Runtime{KB: "kb-a", Model: &smodel{}, Profile: Profile{DailyTokens: 1_000_000}, Grant: 500_000, DailyLeft: 500_000, Tools: k})
	if err == nil || !strings.Contains(err.Error(), "2 consecutive model errors") {
		t.Fatalf("err = %v", err)
	}
}

func TestSynthesisKindOptions(t *testing.T) {
	kind := SynthesisKind()
	good := map[string]any{"synthesis_map": "gaps", "synthesis_max_candidates": 5, "synthesis_max_new": 3, "synthesis_context_tokens": 6000, "synthesis_reserve": "0.2"}
	if err := kind.Validate(good); err != nil {
		t.Fatal(err)
	}
	for key, bad := range map[string]any{"synthesis_map": "a/b", "synthesis_max_new": 0, "synthesis_reserve": "1.5", "synthesis_context_tokens": 10} {
		o := map[string]any{}
		for k, v := range good {
			o[k] = v
		}
		o[key] = bad
		if err := kind.Validate(o); err == nil || !strings.Contains(err.Error(), key) {
			t.Errorf("%s=%v: err = %v", key, bad, err)
		}
	}
	if !reflect.DeepEqual(DefaultKinds().Names(), []string{"ingest", "doctor", "poll", "prompt", "repair", "synthesis"}) {
		t.Errorf("kinds = %v", DefaultKinds().Names())
	}
}

// The reserve is a fraction of the DAILY budget: a run_tokens grant under it
// neither blocks the task nor lets it spend into the reserve.
func TestSynthesisReserveIsAgainstTheDailyRemainder(t *testing.T) {
	k := newSKB()
	rt := func(m Model, grant, left int) Runtime {
		return Runtime{KB: "kb-a", Model: m, Profile: Profile{Name: "cloud", DailyTokens: 1_000_000}, Grant: grant, DailyLeft: left, Tools: k}
	}
	run := func(m Model, grant, left int) Result {
		k.log = "" // each run is a fresh candidate: the examined keys of the last are not read back
		in := newSynth(t)
		it, _ := in.Next(context.Background(), "kb-a", k)
		res, _ := in.Run(context.Background(), it, rt(m, grant, left))
		return res
	}
	// A run_tokens grant of 50k (under the 200k reserve) with a full day left starts.
	barren := &smodel{Turns: []Response{endTurn("barren")}}
	run(barren, 50_000, 900_000)
	if barren.n != 1 {
		t.Fatalf("a run grant under the reserve blocked the task: %d model calls", barren.n)
	}
	// 205k left of the day, 200k reserved: not even one candidate (7024) fits.
	none := &smodel{}
	run(none, 500_000, 205_000)
	if none.n != 0 {
		t.Fatalf("the model ran %d times inside the reserve", none.n)
	}
	// 240k left: one candidate fits, and a loop that wants more is cut at 40k.
	m := &smodel{Turns: []Response{
		{Stop: StopToolUse, ToolCalls: []ToolCall{{ID: "1", Name: "concept_list", Arguments: json.RawMessage(`{}`)}}, Usage: Usage{InputTokens: 60_000}},
		endTurn("x"),
	}}
	if res := run(m, 500_000, 240_000); res.Tokens > 60_000 || m.n != 1 {
		t.Fatalf("the loop was not cut at the reserve: spent %d, calls %d", res.Tokens, m.n)
	}
}

// The loader refuses synthesis anywhere but last.
func TestSynthesisMustBeTheLastTask(t *testing.T) {
	t.Setenv("SURVEYOR_TOKEN", "x")
	t.Setenv("CLOUD_API_KEY", "y")
	head := cfgGolden[:strings.Index(cfgGolden, "\ntasks:")]
	load := func(tasks string) error {
		path := filepath.Join(t.TempDir(), "w.yaml")
		if err := os.WriteFile(path, []byte(head+"\ntasks:\n"+tasks), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := LoadConfig(path, DefaultKinds())
		return err
	}
	if err := load("  - kind: synthesis\n    model: cloud\n  - kind: ingest\n    model: cloud\n"); err == nil || !strings.Contains(err.Error(), "must be the last entry") {
		t.Errorf("synthesis first: err = %v", err)
	}
	if err := load("  - kind: ingest\n    model: cloud\n  - kind: synthesis\n    model: cloud\n"); err != nil {
		t.Errorf("synthesis last: err = %v", err)
	}
}

// Next offers nothing when there is nothing to propose, and the loader refuses
// synthesis anywhere but last.
func TestSynthesisNextIsQuietAndKindMustBeLast(t *testing.T) {
	k := newSKB()
	k.gloss = nil
	if it, err := newSynth(t).Next(context.Background(), "kb-a", k); it != nil || err != nil {
		t.Fatalf("Next = %v, %v on a KB with nothing to propose", it, err)
	}
	k.gloss = []map[string]any{{"term": "light", "concepts": []string{"c/1", "c/2"}, "weight": 3}}
	if it, _ := newSynth(t).Next(context.Background(), "kb-a", k); it == nil {
		t.Fatal("Next found nothing with a candidate")
	}
	if !SynthesisKind().Last {
		t.Fatal("synthesis must be declared Last")
	}
}

// The examined keys are written as an entry of their own and read back with the
// surveyor path and a large n: a long list is neither cut at 300 runes nor
// pushed out of an unscoped tail of 50.
func TestSynthesisExaminedKeysAreAnEntryOfTheirOwn(t *testing.T) {
	k := newSKB()
	in := newSynth(t)
	in.Bind(&Config{Name: "docs"}, Profile{})
	long := make([]string, 40)
	for i := range long {
		long[i] = fmt.Sprintf("gaps/a-rather-long-candidate-key-%02d", i)
	}
	summary := in.record(k, long, nil, 10)
	if len(k.appends) != 1 || k.appends[0]["entry"] != synthesis.ExaminedLine(long) || k.appends[0]["path"] != synthesis.LogPath("docs") {
		t.Fatalf("appends = %v", k.appends)
	}
	if strings.Contains(summary, long[0]) {
		t.Errorf("the closing summary still carries the keys: %q", summary)
	}
	if _, err := in.Next(context.Background(), "kb-a", k); err != nil {
		t.Fatal(err)
	}
	if len(k.tails) == 0 || k.tails[0]["path"] != synthesis.LogPath("docs") || k.tails[0]["n"].(float64) < 100 {
		t.Errorf("log_tail args = %v", k.tails)
	}
}

func TestSynthesisExaminedWriteIsRetriedOnce(t *testing.T) {
	k := newSKB()
	k.failLog = 1
	in := newSynth(t)
	in.record(k, []string{"a/b"}, nil, 1)
	if len(k.appends) != 2 || !strings.Contains(k.log, "a/b") {
		t.Errorf("appends %d, log %q", len(k.appends), k.log)
	}
}

type outageModel struct{ err error }

func (m outageModel) Complete(context.Context, Request) (Response, error) { return Response{}, m.err }

// A candidate whose model call met an outage is not examined: the run stops with
// the error (the runner backs the profile off) and the next run offers it again (#2633).
func TestSynthesisUnavailableModelEndsTheRunAndExaminesNothing(t *testing.T) {
	k := newSKB()
	in := newSynth(t)
	res, err := in.Run(context.Background(), &WorkItem{Key: "synthesis"}, Runtime{KB: "kb-a", Perimeter: "docs", Replica: "docs-aa",
		Model:   outageModel{err: fmt.Errorf("%w: 529", ErrModelUnavailable)},
		Profile: Profile{Name: "cloud", DailyTokens: 1_000_000}, Grant: 500_000, DailyLeft: 500_000, Tools: k})
	if !errors.Is(err, ErrModelUnavailable) {
		t.Fatalf("err = %v, want ErrModelUnavailable", err)
	}
	if res.Answered || len(k.appends) != 0 {
		t.Errorf("result %+v, log entries %v: an unanswered candidate was recorded", res, k.appends)
	}
}
