package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/sqlindex"
)

// cutOut is what an answer says about a cut. A nil field is an absent key.
type cutOut struct {
	Count            int   `json:"count"`
	Truncated        *bool `json:"truncated"`
	Total            *int  `json:"total"`
	TotalAtLeast     *int  `json:"total_at_least"`
	ArchivedFallback bool  `json:"archived_fallback"`
	Lineage          *struct {
		Truncated    *bool `json:"truncated"`
		TotalAtLeast *int  `json:"total_at_least"`
	} `json:"lineage"`
}

func cutCall(t *testing.T, s *Server, ctx context.Context, tool, args string) cutOut {
	t.Helper()
	text, isErr := callJSON(t, s, ctx, tool, args)
	var out cutOut
	if isErr || json.Unmarshal([]byte(text), &out) != nil {
		t.Fatalf("%s %s: %s", tool, args, text)
	}
	return out
}

func wantCut(t *testing.T, what string, o cutOut, count, atLeast int) {
	t.Helper()
	if o.Count != count || o.Truncated == nil || !*o.Truncated || o.TotalAtLeast == nil || *o.TotalAtLeast != atLeast || o.Total != nil {
		b, _ := json.Marshal(o)
		t.Errorf("%s: want count %d, truncated, total_at_least %d; got %s", what, count, atLeast, b)
	}
}

func wantWhole(t *testing.T, what string, o cutOut) {
	t.Helper()
	if o.Truncated != nil || o.TotalAtLeast != nil || o.Total != nil {
		b, _ := json.Marshal(o)
		t.Errorf("%s: an answer that is not cut says it is: %s", what, b)
	}
}

// ledgerPages are n pages under dir that match "ledger".
func ledgerPages(dir string, n int, frontmatter string) map[string]string {
	files := map[string]string{}
	for i := range n {
		files[fmt.Sprintf("%s/p%03d.md", dir, i)] = fmt.Sprintf("---\ntype: Note\ntitle: P%d\n%s---\nledger entry\n", i, frontmatter)
	}
	return files
}

func TestSearchTruncated(t *testing.T) {
	t.Parallel()
	for _, backend := range []string{"memory", "fts5"} {
		t.Run(backend, func(t *testing.T) {
			s, k := graphToolKBWithKB(t, ledgerPages("ops", 120, ""))
			if backend == "fts5" {
				ix, err := sqlindex.Open(filepath.Join(t.TempDir(), "index.db"))
				if err != nil {
					t.Skipf("sqlindex.Open: %v", err)
				}
				t.Cleanup(func() { ix.Close() })
				s = New("test")
				rebuildSQLIndex(k, ix) // the first server consumed the graph cache's delta
				RegisterKBTools(s, k, Deps{SQLIndex: ix})
			}
			call := func(args string) cutOut { return cutCall(t, s, adminCtx, "search", args) }
			// AC-truncation-declared-1
			wantCut(t, "limit 1", call(`{"query":"ledger","limit":1}`), 1, 3)
			wantCut(t, "default limit", call(`{"query":"ledger"}`), 20, 60)
			// AC-truncation-declared-3: the window is limit+1.
			wantCut(t, "limit 100", call(`{"query":"ledger","limit":100}`), 100, 101)
			wantCut(t, "limit 110", call(`{"query":"ledger","limit":110}`), 110, 111)
			// AC-truncation-declared-2
			wantWhole(t, "exactly the matches", call(`{"query":"ledger","limit":120}`))
			wantWhole(t, "above the matches", call(`{"query":"ledger","limit":500}`))
			wantWhole(t, "no hit", call(`{"query":"nonexistentterm","limit":1}`))
		})
	}
}

// AC-truncation-declared-6
func TestSearchTruncatedGlossaryAndArchivedFallback(t *testing.T) {
	t.Parallel()
	files := map[string]string{}
	for i := range 3 {
		files[fmt.Sprintf("ops/a%d.md", i)] = "The ZCL restarts.\n"
		files[fmt.Sprintf("ops/b%d.md", i)] = "Run zephyrctl first.\n"
	}
	for p, c := range ledgerPages("ops", 5, "status: archived\n") {
		files[p] = c
	}
	s, k := graphToolKBWithKB(t, files)
	writeSearchGlossary(t, k)
	// Each variant holds 3, under the limit: the merge is what is cut.
	wantCut(t, "variants", cutCall(t, s, adminCtx, "search", `{"query":"ZCL","limit":4}`), 4, 6)
	// Each variant is cut: the floor is the largest one, not the union of the
	// cut lists, whose size depends on the ranking.
	wantCut(t, "cut variants", cutCall(t, s, adminCtx, "search", `{"query":"ZCL","limit":2}`), 2, 3)
	wantWhole(t, "variants not cut", cutCall(t, s, adminCtx, "search", `{"query":"ZCL","limit":6}`))

	o := cutCall(t, s, adminCtx, "search", `{"query":"ledger","limit":2}`)
	if !o.ArchivedFallback {
		t.Error("no archived fallback")
	}
	wantCut(t, "archived fallback", o, 2, 5)
	wantCut(t, "archived fallback, lineage", cutCall(t, s, adminCtx, "search", `{"query":"ledger","limit":2,"lineage":true}`), 2, 5)
}

// AC-truncation-declared-4
func TestSearchTruncatedAcrossKBs(t *testing.T) {
	t.Parallel()
	// kb-a contains kb-b and kb-c, and kb-c depends on nothing: the subtree of
	// kb-a, the lineage of kb-b and every connection each read three KBs.
	f := newTreeFixtureWith(t, func() Deps { return Deps{} }, []string{"kb-a", "kb-b", "kb-c"}, map[string][]string{"kb-a": {"kb-b", "kb-c"}}, nil)
	chain := lineageRig(t)
	write := func(k *kb.KB) {
		for p, c := range ledgerPages("ops", 4, "") {
			full := filepath.Join(k.DataRoot(), filepath.FromSlash(p))
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte(c), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, n := range []string{"kb-a", "kb-b", "kb-c"} {
		write(f.byName[n])
		write(chain.byName[n])
	}
	for _, tc := range []struct {
		srv  *Server
		flag string
	}{{chain.srv["kb-c"], "lineage"}, {f.srv["kb-a"], "subtree"}, {f.srv["kb-b"], "wide"}} {
		call := func(limit int) cutOut {
			o := cutCall(t, tc.srv, withRoutedSet(lineageAdmin(), []string{"kb-a", "kb-b", "kb-c"}), "search", fmt.Sprintf(`{"query":"ledger","limit":%d,%q:true}`, limit, tc.flag))
			if o.Lineage == nil || o.Lineage.Truncated != nil || o.Lineage.TotalAtLeast != nil {
				t.Errorf("%s: the lineage block speaks of KBs not searched only: %+v", tc.flag, o.Lineage)
			}
			return o
		}
		// No KB's list is cut at 5, the merge of the three is.
		wantCut(t, tc.flag+" merged cut", call(5), 5, 12)
		// Each KB's list is cut too: each holds priorWindow(1) = 3.
		wantCut(t, tc.flag+" per KB cut", call(1), 1, 9)
		wantWhole(t, tc.flag+" not cut", call(12))
	}
}

// AC-truncation-declared-5: 20 readable matches are more than the window of a
// whole-KB caller (15), and a narrowed caller reads them all.
func TestSearchTruncatedNarrowedCountsOnlyWhatItSees(t *testing.T) {
	t.Parallel()
	visible := ledgerPages("ops", 20, "")
	withHidden := ledgerPages("hidden", 20, "")
	for p, c := range visible {
		withHidden[p] = c
	}
	full, k := graphToolKBWithKB(t, withHidden)
	stripped := graphToolKB(t, visible)
	const args = `{"query":"ledger","limit":5}`
	check := func(what string) {
		wantCut(t, what+", narrowed", cutCall(t, full, narrowCtx, "search", args), 5, 15)
		wantCut(t, what+", stripped", cutCall(t, stripped, adminCtx, "search", args), 5, 15)
	}
	check("before")
	writeKBFile(t, k, "hidden/more.md", "---\ntype: Note\n---\nledger ledger\n")
	check("after a hidden page")

	few := ledgerPages("hidden", 20, "")
	few["ops/one.md"] = "ledger\n"
	wantWhole(t, "hidden matches only", cutCall(t, graphToolKB(t, few), narrowCtx, "search", args))
}

// AC-truncation-declared-7: the route's type holds every key of a cut answer.
func TestAPISearchResultHoldsTheCut(t *testing.T) {
	t.Parallel()
	s := graphToolKB(t, ledgerPages("ops", 3, ""))
	text, _ := callJSON(t, s, adminCtx, "search", `{"query":"ledger","limit":1,"related":0}`)
	dec := json.NewDecoder(strings.NewReader(text))
	dec.DisallowUnknownFields()
	var out apiSearchResult
	if err := dec.Decode(&out); err != nil || !out.Truncated || out.TotalAtLeast != 3 {
		t.Fatalf("%v: %s", err, text)
	}
}

// AC-truncation-declared-8, AC-truncation-declared-9
func TestGraphContextTruncated(t *testing.T) {
	t.Parallel()
	visible := map[string]string{
		"ops/hub.md": "[a](a.md) [b](b.md).\n",
		"ops/a.md":   "A.\n",
		"ops/b.md":   "B.\n",
	}
	withHidden := map[string]string{"hidden/h.md": "[hub](../ops/hub.md).\n"}
	for p, c := range visible {
		withHidden[p] = c
	}
	full, stripped := graphToolKB(t, withHidden), graphToolKB(t, visible)
	for _, tc := range []struct {
		s   *Server
		ctx context.Context
	}{{full, narrowCtx}, {stripped, adminCtx}} {
		o := cutCall(t, tc.s, tc.ctx, "graph_context", `{"ids":["ops/hub"],"limit":1}`)
		if o.Count != 1 || o.Truncated == nil || !*o.Truncated || o.Total == nil || *o.Total != 2 {
			t.Errorf("cut: %+v", o)
		}
		wantWhole(t, "exactly the neighbours", cutCall(t, tc.s, tc.ctx, "graph_context", `{"ids":["ops/hub"],"limit":2}`))
	}
}

// AC-truncation-declared-10, AC-truncation-declared-11
func TestLinkSuggestTruncated(t *testing.T) {
	t.Parallel()
	files := map[string]string{
		"ops/u.md": "[a](a.md) [b](b.md).\n",
		"ops/a.md": "[x](x.md) [y](y.md).\n",
		"ops/b.md": "[x](x.md) [y](y.md).\n",
		"ops/x.md": "X.\n",
		"ops/y.md": "Y.\n",
	}
	// An orphan and three pages its title matches: it matches itself too.
	for _, n := range []string{"orphan", "g1", "g2", "g3"} {
		files["ops/"+n+".md"] = "---\ntype: Note\ntitle: Gateway\n---\nText.\n"
	}
	s := graphToolKB(t, files)
	o := cutCall(t, s, adminCtx, "link_suggest", `{"id":"ops/u","limit":1}`)
	if o.Count != 1 || o.Truncated == nil || !*o.Truncated || o.Total == nil || *o.Total != 2 {
		t.Errorf("graph method: %+v", o)
	}
	wantWhole(t, "graph method not cut", cutCall(t, s, adminCtx, "link_suggest", `{"id":"ops/u","limit":2}`))

	o = cutCall(t, s, adminCtx, "link_suggest", `{"id":"ops/orphan","limit":2}`)
	if o.Count != 2 || o.Truncated == nil || !*o.Truncated || o.Total != nil {
		t.Errorf("text method: %+v", o)
	}
	wantWhole(t, "text method not cut", cutCall(t, s, adminCtx, "link_suggest", `{"id":"ops/orphan","limit":3}`))
}

// The bytes of a cut link_suggest; the three tools' uncut ones are in
// TestToolResultGolden.
func TestLinkSuggestTruncatedGolden(t *testing.T) {
	t.Parallel()
	s, k := graphToolKBWithKB(t, map[string]string{
		"ops/u.md": "[a](a.md) [b](b.md).\n",
		"ops/a.md": "[x](x.md) [y](y.md).\n",
		"ops/b.md": "[x](x.md) [y](y.md).\n",
		"ops/x.md": "X.\n",
		"ops/y.md": "Y.\n",
	})
	res := callTool(t, s, "link_suggest", `{"id":"ops/u","limit":1}`)
	checkGolden(t, filepath.Join("testdata", "results"), "link_suggest-truncated", res, k.DataRoot())
}
