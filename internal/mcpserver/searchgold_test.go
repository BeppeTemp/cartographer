package mcpserver

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/sqlindex"
)

// The search gold: a generated KB (searchgold_corpus_test.go) asked through the
// real `search` and `graph_context` tools, on the in-memory index and on the
// SQLite backend, scored by recall@10 and MRR per phrasing type. The floors are
// a contract: a case that fails is a ranking regression to look at, never
// removed or given an exception, and a floor changes only by an edit of
// goldFloors in review (docs/search-gold.md).

const (
	goldSearchK = 10 // first search hits
	goldGraphK  = 5  // first ranked graph_context results, after the seeds
)

type goldFloor struct{ Recall, MRR float64 }

// AC-search-stopwords-13: the natural keys are floors like the other types'.
//
// goldFloors is keyed "<tool>/<backend>/<type>". Each is the measured value of a
// report-mode run (SEARCHGOLD_REPORT=1, three identical runs, every key 1.00)
// less the margin 0.02 (recall) and 0.03 (MRR), confirmed in review.
var goldFloors = map[string]goldFloor{
	"graph_context/memory/title":   {Recall: 0.98, MRR: 0.97},
	"graph_context/memory/body":    {Recall: 0.98, MRR: 0.97},
	"graph_context/memory/alias":   {Recall: 0.98, MRR: 0.97},
	"graph_context/memory/fold":    {Recall: 0.98, MRR: 0.97},
	"graph_context/memory/partial": {Recall: 0.98, MRR: 0.97},
	"graph_context/memory/natural": {Recall: 0.98, MRR: 0.97},
	"graph_context/sqlite/title":   {Recall: 0.98, MRR: 0.97},
	"graph_context/sqlite/body":    {Recall: 0.98, MRR: 0.97},
	"graph_context/sqlite/alias":   {Recall: 0.98, MRR: 0.97},
	"graph_context/sqlite/fold":    {Recall: 0.98, MRR: 0.97},
	"graph_context/sqlite/partial": {Recall: 0.98, MRR: 0.97},
	"graph_context/sqlite/natural": {Recall: 0.98, MRR: 0.97},
	"search/memory/title":          {Recall: 0.98, MRR: 0.97},
	"search/memory/body":           {Recall: 0.98, MRR: 0.97},
	"search/memory/alias":          {Recall: 0.98, MRR: 0.97},
	"search/memory/fold":           {Recall: 0.98, MRR: 0.97},
	"search/memory/partial":        {Recall: 0.98, MRR: 0.97},
	"search/memory/natural":        {Recall: 0.98, MRR: 0.97},
	"search/sqlite/title":          {Recall: 0.98, MRR: 0.97},
	"search/sqlite/body":           {Recall: 0.98, MRR: 0.97},
	"search/sqlite/alias":          {Recall: 0.98, MRR: 0.97},
	"search/sqlite/fold":           {Recall: 0.98, MRR: 0.97},
	"search/sqlite/partial":        {Recall: 0.98, MRR: 0.97},
	"search/sqlite/natural":        {Recall: 0.98, MRR: 0.97},
	"search/memory/ancestor":       {Recall: 0.98, MRR: 0.97},
	"search/memory/subtree":        {Recall: 0.98, MRR: 0.97},
	"search/sqlite/ancestor":       {Recall: 0.98, MRR: 0.97},
	"search/sqlite/subtree":        {Recall: 0.98, MRR: 0.97},
}

// goldRank scores one ranking against the wanted ids within the first k: the
// 1-based rank of the first wanted id, 0 when absent.
func goldRank(hits, want []string, k int) int {
	for i, h := range hits {
		if i >= k {
			break
		}
		for _, w := range want {
			if h == w {
				return i + 1
			}
		}
	}
	return 0
}

// goldScore is the recall@k and MRR of a set of ranks (0 = absent).
func goldScore(ranks []int) (recall, mrr float64) {
	if len(ranks) == 0 {
		return 0, 0
	}
	for _, r := range ranks {
		if r > 0 {
			recall++
			mrr += 1 / float64(r)
		}
	}
	n := float64(len(ranks))
	return recall / n, mrr / n
}

// AC-search-gold-ci-2: the arithmetic of recall and MRR.
func TestSearchGold_MetricsMath(t *testing.T) {
	t.Parallel()
	want := []string{"a"}
	cases := []struct {
		hits []string
		rank int
	}{
		{nil, 0},
		{[]string{"a"}, 1},
		{[]string{"x", "y", "a"}, 3},
		{[]string{"x", "x", "x", "x", "x", "x", "x", "x", "x", "a"}, 10},
		{[]string{"x", "x", "x", "x", "x", "x", "x", "x", "x", "x", "a"}, 0}, // eleventh: outside k
		{[]string{"x", "y"}, 0},
	}
	var ranks []int
	for _, c := range cases {
		if got := goldRank(c.hits, want, 10); got != c.rank {
			t.Fatalf("goldRank(%v) = %d, want %d", c.hits, got, c.rank)
		}
		ranks = append(ranks, c.rank)
	}
	recall, mrr := goldScore(ranks)
	wantMRR := (1 + 1.0/3 + 0.1) / 6
	if math.Abs(recall-0.5) > 1e-9 || math.Abs(mrr-wantMRR) > 1e-9 {
		t.Fatalf("recall %v mrr %v, want 0.5 and %v", recall, mrr, wantMRR)
	}
	if r, m := goldScore(nil); r != 0 || m != 0 {
		t.Fatalf("empty: %v %v", r, m)
	}
}

type goldResult struct {
	c    goldCase
	hits []string
	rank int
}

// goldAsk runs one case against one tool and returns the ids the agent sees.
func goldAsk(t *testing.T, s *Server, tool, query string) []string {
	t.Helper()
	switch tool {
	case "search":
		args, _ := json.Marshal(map[string]any{"query": query, "limit": goldSearchK})
		text, isErr := callJSON(t, s, adminCtx, "search", string(args))
		if isErr {
			t.Fatalf("search %q: %s", query, text)
		}
		var out struct {
			Results []struct{ ID string } `json:"results"`
		}
		if err := json.Unmarshal([]byte(text), &out); err != nil {
			t.Fatalf("search %q: %v", query, err)
		}
		var ids []string
		for _, r := range out.Results {
			ids = append(ids, r.ID)
		}
		return ids
	default: // graph_context: the seeds, then the ranked neighbours
		args, _ := json.Marshal(map[string]any{"query": query, "limit": goldGraphK})
		text, isErr := callJSON(t, s, adminCtx, "graph_context", string(args))
		if isErr {
			t.Fatalf("graph_context %q: %s", query, text)
		}
		var out struct {
			Seeds   []struct{ ID string } `json:"seeds"`
			Results []struct{ ID string } `json:"results"`
		}
		if err := json.Unmarshal([]byte(text), &out); err != nil {
			t.Fatalf("graph_context %q: %v", query, err)
		}
		var ids []string
		for _, r := range out.Seeds {
			ids = append(ids, r.ID)
		}
		for i, r := range out.Results {
			if i >= goldGraphK {
				break
			}
			ids = append(ids, r.ID)
		}
		return ids
	}
}

// goldK is the depth a tool is scored at: the seeds and the ranked results.
func goldK(tool string) int {
	if tool == "search" {
		return goldSearchK
	}
	return 1<<30 - 1 // goldAsk already cut graph_context to what the agent sees
}

// AC-search-gold-ci-2, AC-search-gold-ci-3: a measured value under its floor
// fails, naming the key and the cases that did not rank first.
// AC-search-gold-ci-5: the floors are goldFloors; the test needs no flag.
func TestSearchGold(t *testing.T) {
	files, cases := goldCorpus()
	memSrv, k := graphToolKBWithKB(t, files)
	ix, err := sqlindex.Open(filepath.Join(t.TempDir(), "search.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ix.Close() })
	if _, failed := rebuildSQLIndex(k, ix); failed != 0 {
		t.Fatalf("SQLite index: %d failures", failed)
	}
	sqlSrv := New("test")
	RegisterKBTools(sqlSrv, k, Deps{SQLIndex: ix})
	backends := []struct {
		name string
		s    *Server
	}{{"memory", memSrv}, {"sqlite", sqlSrv}}

	measured := map[string]goldFloor{}
	failing := map[string][]goldResult{}
	for _, b := range backends {
		for _, tool := range []string{"search", "graph_context"} {
			byType := map[string][]goldResult{}
			for _, c := range cases {
				hits := goldAsk(t, b.s, tool, c.Q)
				byType[c.Type] = append(byType[c.Type], goldResult{c: c, hits: hits, rank: goldRank(hits, c.Want, goldK(tool))})
			}
			for _, ty := range goldTypes {
				var ranks []int
				key := tool + "/" + b.name + "/" + ty
				for _, r := range byType[ty] {
					ranks = append(ranks, r.rank)
					if r.rank != 1 { // absent or ranked below the first place
						failing[key] = append(failing[key], r)
					}
				}
				recall, mrr := goldScore(ranks)
				measured[key] = goldFloor{recall, mrr}
			}
		}
	}

	goldJudge(t, measured, failing)
}

// goldJudge prints the measured table in report mode, else holds each key to
// its floor in goldFloors.
func goldJudge(t *testing.T, measured map[string]goldFloor, failing map[string][]goldResult) {
	t.Helper()
	report := os.Getenv("SEARCHGOLD_REPORT") == "1"
	keys := make([]string, 0, len(measured))
	for key := range measured {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	if report {
		for _, key := range keys {
			m := measured[key]
			t.Logf("GOLD %-34s recall=%.4f mrr=%.4f", key, m.Recall, m.MRR)
		}
		return
	}
	for _, key := range keys {
		m := measured[key]
		floor, ok := goldFloors[key]
		if !ok {
			t.Errorf("%s: no floor in goldFloors (measured recall %.4f mrr %.4f)", key, m.Recall, m.MRR)
			continue
		}
		if m.Recall >= floor.Recall && m.MRR >= floor.MRR {
			continue
		}
		var sb strings.Builder
		for i, r := range failing[key] {
			if i == 5 {
				break
			}
			fmt.Fprintf(&sb, "\n  %q want %v got %v", r.c.Q, r.c.Want, r.hits)
		}
		t.Errorf("%s: recall %.4f (floor %.2f) mrr %.4f (floor %.2f)%s", key, m.Recall, floor.Recall, m.MRR, floor.MRR, sb.String())
	}
}
