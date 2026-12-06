package mcpserver

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/kb"
)

// A caller that does not read the whole KB gets results with no score field;
// an admin still gets one. The tests run on the in-memory index, and also check
// that adding, editing and removing a concept the caller cannot read leaves
// the answer as it was there. That invariance is not asserted for the FTS5
// backend, whose ranking is not pinned here.

const scoreHiddenFile = "hidden/h1.md"

func scoreFixture() map[string]string {
	return map[string]string{
		"ops/a.md": "Zeppelin hangar and zeppelin dock.\n",
		"ops/b.md": "A zeppelin.\n",
		"ops/c.md": "Hangar only.\n",
	}
}

func hasKey(raw json.RawMessage, key string) bool {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		return false
	}
	_, ok := m[key]
	return ok
}

// scoreMutations runs probe before and after each change of the hidden page
// and fails when the answer moves (in-memory index).
func scoreMutations(t *testing.T, k *kb.KB, probe func() string) {
	t.Helper()
	want := probe()
	hidden := filepath.Join(k.DataRoot(), filepath.FromSlash(scoreHiddenFile))
	steps := []struct {
		name string
		do   func()
	}{
		{"add", func() {
			writeKBFile(t, k, scoreHiddenFile, "---\ntype: Note\ntitle: H1\n---\nZeppelin zeppelin zeppelin hangar zeppelin.\n")
		}},
		{"edit", func() {
			writeKBFile(t, k, scoreHiddenFile, "---\ntype: Note\ntitle: H1\n---\nHangar. A very long text without the term, repeated many times over.\n")
		}},
		{"remove", func() {
			if err := os.Remove(hidden); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, st := range steps {
		st.do()
		if got := probe(); got != want {
			t.Errorf("after %s of a concept the caller cannot read the answer changed:\n%s\n%s", st.name, want, got)
		}
	}
}

func scoreResults(t *testing.T, text, field string) []json.RawMessage {
	t.Helper()
	var out map[string]json.RawMessage
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatal(err)
	}
	var rs []json.RawMessage
	if err := json.Unmarshal(out[field], &rs); err != nil {
		t.Fatalf("%s: %v in %s", field, err, text)
	}
	return rs
}

func TestSearchNarrowedCallerGetsNoScoreWhateverIsHidden(t *testing.T) {
	t.Parallel()
	s, k := graphToolKBWithKB(t, scoreFixture())
	ctx := restrictedContext(narrowedPolicy)
	probe := func() string {
		text, isErr := callJSON(t, s, ctx, "search", `{"query":"zeppelin hangar","related":5}`)
		if isErr {
			t.Fatalf("search: %s", text)
		}
		return text
	}
	rs := scoreResults(t, probe(), "results")
	if len(rs) < 2 {
		t.Fatalf("fixture: want several hits, got %d", len(rs))
	}
	for _, r := range rs {
		if hasKey(r, "score") {
			t.Errorf("a narrowed caller got a score: %s", r)
		}
	}
	scoreMutations(t, k, probe)

	admin, _ := callJSON(t, s, adminCtx, "search", `{"query":"zeppelin hangar"}`)
	for _, r := range scoreResults(t, admin, "results") {
		if !hasKey(r, "score") {
			t.Errorf("a whole-KB caller lost the score: %s", r)
		}
	}
}

// The glossary's variants are merged by their best score: the merge must not
// bring a score back, nor an order that follows a hidden concept.
func TestSearchNarrowedGlossaryMergeGetsNoScore(t *testing.T) {
	t.Parallel()
	s, k := graphToolKBWithKB(t, scoreFixture())
	gloss := "terms:\n  - canonical: Zeppelin\n    aliases: [airship]\n"
	if err := os.WriteFile(filepath.Join(k.Root, kb.GlossaryFile), []byte(gloss), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx := restrictedContext(narrowedPolicy)
	probe := func() string {
		text, _ := callJSON(t, s, ctx, "search", `{"query":"airship"}`)
		return text
	}
	rs := scoreResults(t, probe(), "results")
	if len(rs) == 0 {
		t.Fatalf("fixture: the alias found nothing: %s", probe())
	}
	for _, r := range rs {
		if hasKey(r, "score") {
			t.Errorf("a narrowed caller got a score through the glossary merge: %s", r)
		}
	}
	scoreMutations(t, k, probe)
	admin, _ := callJSON(t, s, adminCtx, "search", `{"query":"airship"}`)
	for _, r := range scoreResults(t, admin, "results") {
		if !hasKey(r, "score") {
			t.Errorf("a whole-KB caller lost the score: %s", r)
		}
	}
}

// graph_context for a narrowed caller is unchanged by a change of concepts it
// cannot read (in-memory index): its walk runs on the caller's visible graph.
func TestGraphContextNarrowedQueryIsIndependentOfHiddenConcepts(t *testing.T) {
	t.Parallel()
	s, k := graphToolKBWithKB(t, scoreFixture())
	ctx := restrictedContext(narrowedPolicy)
	scoreMutations(t, k, func() string {
		text, _ := callJSON(t, s, ctx, "graph_context", `{"query":"zeppelin hangar"}`)
		return text
	})
}

// The advice a write returns for a near-duplicate title carries a score only
// for a caller who reads the whole KB.
func TestSimilarAdviceNarrowedCallerGetsNoScore(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	k.AuthName = "docs"
	for _, m := range []string{"ops", "hidden"} {
		if err := k.CreateMap(m, m, "map", nil); err != nil {
			t.Fatal(err)
		}
	}
	writeKBFile(t, k, "ops/hangar-zeppelin-plan.md", "---\ntype: Note\ntitle: Hangar zeppelin plan\n---\nZeppelin hangar plan text.\n")
	rec := newSearchReconciler(k, nil)
	sf := &similarFinder{k: k, rec: rec, deps: Deps{}}
	find := func(ctx requestContext) string {
		b, _ := json.Marshal(sf.find(ctx, "ops/zeppelin-hangar-plan", "Zeppelin hangar plan"))
		return string(b)
	}
	narrowed := restrictedContext(narrowedPolicy)
	probe := func() string { return find(narrowed) }
	got := probe()
	var hits []json.RawMessage
	if err := json.Unmarshal([]byte(got), &hits); err != nil || len(hits) == 0 {
		t.Fatalf("fixture: no advice: %s (%v)", got, err)
	}
	for _, h := range hits {
		if hasKey(h, "score") {
			t.Errorf("narrowed caller got a score in the advice: %s", h)
		}
	}
	scoreMutations(t, k, probe)
	if err := json.Unmarshal([]byte(find(adminCtx)), &hits); err != nil || len(hits) == 0 || !hasKey(hits[0], "score") {
		t.Errorf("a whole-KB caller lost the score in the advice: %v", hits)
	}
}
