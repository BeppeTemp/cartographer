package mcpserver

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/kbtest"
	"github.com/BeppeTemp/cartographer/internal/sqlindex"
)

// lsTopology says how kb-b relates to kb-c in a lineage rig.
type lsTopology int

const (
	lsChain       lsTopology = iota // kb-c -> kb-b -> kb-a, all mounted
	lsNotMounted                    // kb-c declares kb-b, which is not mounted
	lsNotDeclared                   // kb-c declares nothing
)

// lsBackends runs body once on the in-memory index and once on FTS5.
func lsBackends(t *testing.T, body func(t *testing.T, mk func(*testing.T) Deps)) {
	t.Run("memory", func(t *testing.T) {
		body(t, func(*testing.T) Deps { return Deps{} })
	})
	t.Run("fts5", func(t *testing.T) {
		body(t, func(t *testing.T) Deps {
			idx, err := sqlindex.Open(filepath.Join(t.TempDir(), "index.db"))
			if err != nil {
				t.Skipf("sqlindex.Open: %v", err)
			}
			t.Cleanup(func() { idx.Close() })
			return Deps{SQLIndex: idx}
		})
	})
}

type lsPage struct{ id, body string }

// newLSRig mounts the KBs of topo with the pages of each, by KB name; a page
// of a KB that is not mounted is dropped.
func newLSRig(t *testing.T, mk func(*testing.T) Deps, topo lsTopology, pages map[string][]lsPage) *relFixture {
	t.Helper()
	names := []string{"kb-a", "kb-b", "kb-c"}
	deps := map[string][][2]string{"kb-c": {{"kb-b", "kb-b"}}, "kb-b": {{"kb-a", "kb-a"}}}
	switch topo {
	case lsNotMounted:
		names = []string{"kb-a", "kb-c"}
		deps = map[string][][2]string{"kb-c": {{"kb-b", "kb-b"}}}
	case lsNotDeclared:
		deps = nil
	}
	f := newRelFixtureWith(t, mk, names, deps)
	for n, ps := range pages {
		k, ok := f.byName[n]
		if !ok {
			continue
		}
		for _, m := range []string{"ops", "secret"} {
			if err := k.CreateMap(m, m, "map", nil); err != nil {
				t.Fatal(err)
			}
		}
		for _, p := range ps {
			writeKBFile(t, k, filepath.FromSlash(p.id)+".md", "---\ntype: Note\n---\n"+p.body+"\n")
		}
	}
	return f
}

func lsSearch(t *testing.T, f *relFixture, ctx context.Context, args string) ToolResult {
	t.Helper()
	return f.srv["kb-c"].callTool(ctx, "search", json.RawMessage(args))
}

func lsText(t *testing.T, tr ToolResult) string {
	t.Helper()
	if tr.IsError {
		t.Fatalf("search failed: %+v", tr.Content)
	}
	return tr.Content[0].Text
}

type lsAnswer struct {
	Count   int `json:"count"`
	Results []struct {
		ID, KB string
		Score  float64
	} `json:"results"`
	Lineage struct {
		Searched   []string `json:"searched"`
		OutOfScope []struct {
			KB   string `json:"kb"`
			Hint string `json:"hint"`
		} `json:"out_of_scope"`
		Truncated   bool `json:"truncated"`
		Unavailable bool `json:"unavailable"`
	} `json:"lineage"`
	Note string `json:"note"`
}

func lsDecode(t *testing.T, text string) lsAnswer {
	t.Helper()
	var a lsAnswer
	if err := json.Unmarshal([]byte(text), &a); err != nil {
		t.Fatal(err)
	}
	return a
}

var lsCommon = map[string][]lsPage{
	"kb-c": {{"ops/c-one", "quokka wombat notes"}, {"ops/c-two", "quokka only here"}},
	"kb-a": {{"ops/a-one", "quokka wombat marsupial"}, {"ops/a-two", "marsupial quokka quokka"}},
}

func lsWith(extra map[string][]lsPage) map[string][]lsPage {
	out := map[string][]lsPage{}
	for k, v := range lsCommon {
		out[k] = append([]lsPage{}, v...)
	}
	for k, v := range extra {
		out[k] = append(out[k], v...)
	}
	return out
}

var lsQueries = []string{
	`{"query":"quokka","lineage":true}`,
	`{"query":"quokka wombat","lineage":true}`,
	`{"query":"quokka wombat","lineage":true,"limit":2}`,
	`{"query":"onlyinbeta","lineage":true}`,
	`{"query":"onlyinbeta","lineage":true,"limit":1}`,
}

// AC-lineage-search-11
func TestSearchWithoutLineageUnchanged(t *testing.T) {
	lsBackends(t, func(t *testing.T, mk func(*testing.T) Deps) {
		f := newLSRig(t, mk, lsChain, lsWith(map[string][]lsPage{"kb-b": {{"ops/b-one", "quokka beta"}}}))
		admin := lineageAdmin()
		plain := lsText(t, lsSearch(t, f, admin, `{"query":"quokka"}`))
		if off := lsText(t, lsSearch(t, f, admin, `{"query":"quokka","lineage":false}`)); off != plain {
			t.Fatalf("lineage:false differs:\n%s\n%s", off, plain)
		}
		if strings.Contains(plain, `"kb"`) || strings.Contains(plain, `"lineage"`) {
			t.Fatalf("a search without lineage names a kb: %s", plain)
		}
		if a := lsDecode(t, plain); a.Count != 2 {
			t.Fatalf("kb-c alone has 2 hits, got %d: %s", a.Count, plain)
		}
	})
}

// AC-lineage-search-13
func TestSearchLineageUnreadableAncestorEqualsAbsent(t *testing.T) {
	lsBackends(t, func(t *testing.T, mk func(*testing.T) Deps) {
		caller := principal(auth.Permission{KB: "kb-a"}, auth.Permission{KB: "kb-c"}) // no grant on kb-b
		beta := lsWith(map[string][]lsPage{"kb-b": {{"ops/b-one", "quokka wombat onlyinbeta"}, {"ops/b-two", "quokka onlyinbeta onlyinbeta"}}})
		answers := map[string][]string{}
		for name, topo := range map[string]lsTopology{"mounted": lsChain, "not-mounted": lsNotMounted, "not-declared": lsNotDeclared} {
			f := newLSRig(t, mk, topo, beta)
			for _, q := range lsQueries {
				answers[q] = append(answers[q], name+"\x00"+lsText(t, lsSearch(t, f, caller, q)))
			}
		}
		for q, got := range answers {
			base := strings.SplitN(got[0], "\x00", 2)[1]
			for _, g := range got[1:] {
				if body := strings.SplitN(g, "\x00", 2)[1]; body != base {
					t.Fatalf("%s: %s differs from %s:\n%s\n%s", q, strings.SplitN(g, "\x00", 2)[0], strings.SplitN(got[0], "\x00", 2)[0], body, base)
				}
			}
		}
	})
}

// AC-lineage-search-14
func TestSearchLineageHiddenPageEqualsAbsent(t *testing.T) {
	lsBackends(t, func(t *testing.T, mk func(*testing.T) Deps) {
		caller := principal(auth.Permission{KB: "kb-a"}, auth.Permission{KB: "kb-c"}, auth.Permission{KB: "kb-b", Maps: []string{"ops"}})
		visible := []lsPage{{"ops/b-open", "quokka wombat open"}}
		hidden := lsPage{"secret/b-best", "quokka wombat quokka wombat quokka wombat onlyinbeta"}
		with := newLSRig(t, mk, lsChain, lsWith(map[string][]lsPage{"kb-b": append([]lsPage{hidden}, visible...)}))
		without := newLSRig(t, mk, lsChain, lsWith(map[string][]lsPage{"kb-b": visible}))
		for _, q := range append(lsQueries, `{"query":"quokka wombat","lineage":true,"limit":1}`, `{"query":"quokka","lineage":true,"limit":3}`) {
			a, b := lsText(t, lsSearch(t, with, caller, q)), lsText(t, lsSearch(t, without, caller, q))
			if a != b {
				t.Fatalf("%s: a hidden page changes the answer:\n%s\n%s", q, a, b)
			}
			if strings.Contains(a, "secret/") {
				t.Fatalf("%s: a hidden page is shown: %s", q, a)
			}
		}
		// limit 1 with the hidden page the best match: the next visible hit, never an empty answer.
		one := lsDecode(t, lsText(t, lsSearch(t, with, caller, `{"query":"quokka wombat","lineage":true,"limit":1}`)))
		if one.Count != 1 {
			t.Fatalf("limit 1 gave %d hits", one.Count)
		}
	})
}

// AC-lineage-search-15
func TestSearchLineagePartialReader(t *testing.T) {
	lsBackends(t, func(t *testing.T, mk func(*testing.T) Deps) {
		caller := principal(auth.Permission{KB: "kb-c", Maps: []string{"ops"}}, auth.Permission{KB: "kb-b"}, auth.Permission{KB: "kb-a"})
		pages := lsWith(map[string][]lsPage{"kb-b": {{"ops/b-one", "quokka wombat beta"}}})
		declares := newLSRig(t, mk, lsChain, pages)
		nothing := newLSRig(t, mk, lsNotDeclared, pages)
		for _, q := range lsQueries {
			a, b := lsText(t, lsSearch(t, declares, caller, q)), lsText(t, lsSearch(t, nothing, caller, q))
			if a != b {
				t.Fatalf("%s: a partial reader sees the lineage:\n%s\n%s", q, a, b)
			}
			if got := lsDecode(t, a).Lineage.Searched; len(got) != 1 || got[0] != "kb-c" {
				t.Fatalf("%s: searched = %v", q, got)
			}
		}
	})
}

// AC-lineage-search-16
func TestSearchLineageOutOfScope(t *testing.T) {
	lsBackends(t, func(t *testing.T, mk func(*testing.T) Deps) {
		pages := lsWith(map[string][]lsPage{"kb-b": {{"ops/b-one", "quokka wombat beta"}}})
		f := newLSRig(t, mk, lsChain, pages)
		routed := func(ctx context.Context) context.Context { return withRoutedSet(ctx, []string{"kb-c", "kb-b"}) }
		a := lsDecode(t, lsText(t, lsSearch(t, f, routed(lineageAdmin()), `{"query":"quokka","lineage":true}`)))
		if len(a.Lineage.Searched) != 2 || len(a.Lineage.OutOfScope) != 1 || a.Lineage.OutOfScope[0].KB != "kb-a" {
			t.Fatalf("lineage = %+v", a.Lineage)
		}
		for _, h := range a.Results {
			if h.KB == "kb-a" {
				t.Fatalf("kb-a searched outside the routed set: %+v", a.Results)
			}
		}
		generic := a.Lineage.OutOfScope[0].Hint
		if generic == "" || strings.Contains(generic, "`cartographer") {
			t.Fatalf("generic hint = %q", generic)
		}
		op := lsDecode(t, lsText(t, lsSearch(t, f, withOperator(routed(lineageAdmin())), `{"query":"quokka","lineage":true}`)))
		if h := op.Lineage.OutOfScope[0].Hint; !strings.Contains(h, "cartographer client bind") {
			t.Fatalf("operator hint = %q", h)
		}
		// No grant on kb-a: the bytes of a lineage that never had it.
		noA := principal(auth.Permission{KB: "kb-b"}, auth.Permission{KB: "kb-c"})
		with := lsText(t, lsSearch(t, f, routed(noA), `{"query":"quokka","lineage":true}`))
		bOnly := newLSRig(t, mk, lsChain, pages)
		if err := os.Remove(filepath.Join(bOnly.byName["kb-a"].DataRoot(), "ops", "a-one.md")); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filepath.Join(bOnly.byName["kb-a"].DataRoot(), "ops", "a-two.md")); err != nil {
			t.Fatal(err)
		}
		without := lsText(t, lsSearch(t, bOnly, routed(noA), `{"query":"quokka","lineage":true}`))
		if with != without {
			t.Fatalf("a KB with no grant shows:\n%s\n%s", with, without)
		}
		if strings.Contains(with, "kb-a") {
			t.Fatalf("kb-a named to a caller with no grant: %s", with)
		}
	})
}

// AC-lineage-search-17
func TestSearchLineageSideEffects(t *testing.T) {
	lsBackends(t, func(t *testing.T, mk func(*testing.T) Deps) {
		f := newLSRig(t, mk, lsChain, lsWith(map[string][]lsPage{"kb-b": {{"ops/b-one", "quokka wombat beta"}}}))
		a, b, c := f.byName["kb-a"], f.byName["kb-b"], f.byName["kb-c"]
		missed := func(k *kb.KB) bool { _, err := os.Stat(searchStateFor(k).misses.path); return err == nil }
		surfaced := func(k *kb.KB, id string) bool { _, ok := searchStateFor(k).reads.lastSurfacedTime(id); return ok }
		due := a.SyncInDue()

		// limit 1: the hit the merge cut gets no stamp; the audit names the ancestors.
		tr := lsSearch(t, f, lineageAdmin(), `{"query":"quokka wombat","lineage":true,"limit":1}`)
		res := lsDecode(t, lsText(t, tr))
		if res.Count != 1 || res.Results[0].KB != "kb-c" {
			t.Fatalf("results = %+v", res.Results)
		}
		if !surfaced(c, res.Results[0].ID) || surfaced(b, "ops/b-one") || surfaced(a, "ops/a-one") {
			t.Error("surfaced stamps are not those of the kept hit alone")
		}
		if got := tr.AuditResources["lineage"]; !strings.Contains(got, "kb-b") || !strings.Contains(got, "kb-a") || strings.Contains(got, "kb-c") {
			t.Errorf("audit resources = %v", tr.AuditResources)
		}
		waitReadRefresh(a)
		if due && a.SyncInDue() && !a.ReadFetchBackingOff() {
			t.Error("an ancestor that was due started no read refresh")
		}

		// A hit in an ancestor is stamped in that ancestor.
		lsSearch(t, f, lineageAdmin(), `{"query":"marsupial","lineage":true}`)
		if !surfaced(a, "ops/a-one") && !surfaced(a, "ops/a-two") {
			t.Error("an ancestor's kept hit is not stamped in its own KB")
		}

		// A miss: the named KB only, when the whole lineage is empty and the caller reads it whole.
		lsSearch(t, f, lineageAdmin(), `{"query":"nothing-matches-xyzzy","lineage":true}`)
		if !missed(c) || missed(b) || missed(a) {
			t.Errorf("misses: c=%v b=%v a=%v", missed(c), missed(b), missed(a))
		}
	})
	// A caller who reads an ancestor in part records none: empty may mean hidden.
	lsBackends(t, func(t *testing.T, mk func(*testing.T) Deps) {
		f := newLSRig(t, mk, lsChain, lsCommon)
		caller := principal(auth.Permission{KB: "kb-c"}, auth.Permission{KB: "kb-b"}, auth.Permission{KB: "kb-a", Maps: []string{"ops"}})
		lsSearch(t, f, caller, `{"query":"nothing-matches-xyzzy","lineage":true}`)
		if _, err := os.Stat(searchStateFor(f.byName["kb-c"]).misses.path); err == nil {
			t.Error("a miss was recorded over a partially read ancestor")
		}
	})
	// A partial reader of the named KB records none.
	lsBackends(t, func(t *testing.T, mk func(*testing.T) Deps) {
		f := newLSRig(t, mk, lsChain, lsCommon)
		caller := principal(auth.Permission{KB: "kb-c", Maps: []string{"ops"}})
		lsSearch(t, f, caller, `{"query":"nothing-matches-xyzzy","lineage":true}`)
		if _, err := os.Stat(searchStateFor(f.byName["kb-c"]).misses.path); err == nil {
			t.Error("a partial reader recorded a miss")
		}
	})
}

// AC-lineage-search-20
func TestSearchLineageUnavailableAndRefusals(t *testing.T) {
	lsBackends(t, func(t *testing.T, mk func(*testing.T) Deps) {
		f := newLSRig(t, mk, lsChain, lsCommon)
		relGit(t, f.byName["kb-c"], "update-ref", "-d", "refs/remotes/origin/HEAD")
		a := lsDecode(t, lsText(t, lsSearch(t, f, lineageAdmin(), `{"query":"quokka","lineage":true}`)))
		if !a.Lineage.Unavailable || a.Count == 0 || !strings.Contains(a.Note, "could not be read") || len(a.Lineage.Searched) != 1 {
			t.Fatalf("unreadable relations: %+v", a)
		}
		g := newLSRig(t, mk, lsChain, lsCommon)
		tr := lsSearch(t, g, lineageAdmin(), `{"query":"quokka","lineage":true,"scope":"ops"}`)
		if !tr.IsError || !strings.Contains(tr.Content[0].Text, "scope") {
			t.Fatalf("scope with lineage: %+v", tr)
		}
		// A server with no mounts.
		k := kbtest.New(t)
		k.AuthName = "solo"
		s := New("test")
		RegisterKBTools(s, k, mk(t))
		writeKBFile(t, k, "ops/solo.md", "---\ntype: Note\n---\nquokka\n")
		solo := lsDecode(t, lsText(t, s.callTool(lineageAdmin(), "search", json.RawMessage(`{"query":"quokka","lineage":true}`))))
		if len(solo.Lineage.Searched) != 1 || solo.Lineage.Searched[0] != "solo" || solo.Lineage.Unavailable {
			t.Fatalf("no mounts: %+v", solo.Lineage)
		}
	})
}

// AC-lineage-search-22
func TestSearchLineageAnswerBudget(t *testing.T) {
	f := newRelFixture(t, []string{"kb-a", "kb-b", "kb-c"}, map[string][][2]string{"kb-c": {{"kb-b", "kb-b"}}, "kb-b": {{"kb-a", "kb-a"}}})
	// The corpus of the single-KB budget test, spread over the three KBs, so
	// the lineage answers from as many pages as that test does.
	files := searchBudgetKB()
	rels := make([]string, 0, len(files))
	for rel := range files {
		rels = append(rels, rel)
	}
	sort.Strings(rels)
	names := []string{"kb-c", "kb-b", "kb-a"}
	for i, rel := range rels {
		body := files[rel]
		if !strings.HasPrefix(body, "---\n") {
			body = "---\ntype: Note\n---\n" + body
		}
		writeKBFile(t, f.byName[names[i%3]], filepath.FromSlash(rel), body)
	}
	total := 0
	queries := []string{"runbook", "incident", "backup", "service platform", "nightly job fails", "alerts owner", "maintenance window", "certificate checklist", "edge-proxy"}
	for _, q := range queries {
		b, _ := json.Marshal(map[string]any{"query": q, "lineage": true})
		text := lsText(t, lsSearch(t, f, lineageAdmin(), string(b)))
		if a := lsDecode(t, text); a.Count > searchDefaultLimit {
			t.Errorf("%s: %d hits over the default limit", q, a.Count)
		}
		total += len(text)
	}
	if avg := total / len(queries); avg > searchMergedBudgetBytes {
		t.Errorf("a default lineage answer of 3 KBs averages %d bytes, budget %d", avg, searchMergedBudgetBytes)
	} else {
		t.Logf("default lineage answer: %d bytes on average (budget %d)", avg, searchMergedBudgetBytes)
	}
}

// The wire shape of a lineage answer, byte for byte.
func TestSearchLineageGolden(t *testing.T) {
	f := newLSRig(t, func(*testing.T) Deps { return Deps{} }, lsChain, lsWith(map[string][]lsPage{"kb-b": {{"ops/b-one", "quokka wombat beta"}}}))
	dir := filepath.Join("testdata", "results")
	root := f.byName["kb-c"].DataRoot()
	checkGolden(t, dir, "search-lineage", lsSearch(t, f, lineageAdmin(), `{"query":"quokka wombat","lineage":true,"limit":5,"related":0}`), root)
	scoped := withRoutedSet(lineageAdmin(), []string{"kb-c", "kb-b"})
	checkGolden(t, dir, "search-lineage-out-of-scope", lsSearch(t, f, scoped, `{"query":"quokka wombat","lineage":true,"limit":5,"related":0}`), root)
}

// AC-lineage-search-14 (score): the hits of a KB the caller reads only in part
// carry no score, whichever KB of the lineage they come from; those of a KB
// read whole keep theirs.
func TestSearchLineagePartialAncestorHitsCarryNoScore(t *testing.T) {
	lsBackends(t, func(t *testing.T, mk func(*testing.T) Deps) {
		caller := principal(auth.Permission{KB: "kb-c"}, auth.Permission{KB: "kb-b"}, auth.Permission{KB: "kb-a", Maps: []string{"ops"}})
		f := newLSRig(t, mk, lsChain, lsWith(nil))
		raw := lsText(t, lsSearch(t, f, caller, `{"query":"quokka","lineage":true}`))
		var out struct {
			Results []map[string]json.RawMessage `json:"results"`
		}
		if err := json.Unmarshal([]byte(raw), &out); err != nil {
			t.Fatal(err)
		}
		seen := map[string]bool{}
		for _, r := range out.Results {
			var kbName string
			_ = json.Unmarshal(r["kb"], &kbName)
			_, has := r["score"]
			seen[kbName] = true
			if want := kbName != "kb-a"; has != want {
				t.Fatalf("hit of %s: score present = %v, want %v: %s", kbName, has, want, raw)
			}
		}
		if !seen["kb-a"] || !seen["kb-c"] {
			t.Fatalf("both a whole and a partial KB must answer: %s", raw)
		}
	})
}

// BenchmarkLineageSearch records the cost of one lineage search over one to
// five levels (a manual measure, not a pass/fail criterion).
func BenchmarkLineageSearch(b *testing.B) {
	for levels := 1; levels <= 5; levels++ {
		b.Run(strconv.Itoa(levels), func(b *testing.B) {
			names := []string{"kb-0"}
			deps := map[string][][2]string{}
			for i := 1; i <= levels; i++ {
				n := "kb-" + strconv.Itoa(i)
				deps[names[i-1]] = [][2]string{{n, n}}
				names = append(names, n)
			}
			f := newRelFixtureTB(b, func() Deps { return Deps{} }, names, deps)
			for _, n := range names {
				writeKBFile(b, f.byName[n], "ops/p.md", "---\ntype: Note\n---\nquokka wombat "+n+"\n")
			}
			ctx := lineageAdmin()
			args := json.RawMessage(`{"query":"quokka","lineage":true}`)
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if tr := f.srv["kb-0"].callTool(ctx, "search", args); tr.IsError {
					b.Fatalf("%+v", tr.Content)
				}
			}
		})
	}
}

// A row of the related block of a lineage search names its KB, as a hit does;
// a search of one KB leaves it out (#2708).
func TestSearchLineageRelatedRowsNameTheirKB(t *testing.T) {
	lsBackends(t, func(t *testing.T, mk func(*testing.T) Deps) {
		pages := lsWith(map[string][]lsPage{"kb-c": {{"ops/c-link", "see [one](c-one.md)"}}})
		f := newLSRig(t, mk, lsChain, pages)
		related := func(args string) []map[string]any {
			var out struct {
				Related []map[string]any `json:"related"`
			}
			if err := json.Unmarshal([]byte(lsText(t, lsSearch(t, f, lineageAdmin(), args))), &out); err != nil {
				t.Fatal(err)
			}
			return out.Related
		}
		rows := related(`{"query":"wombat","lineage":true,"limit":1}`)
		if len(rows) == 0 {
			t.Fatal("no related row: the fixture must produce one")
		}
		for _, r := range rows {
			if r["kb"] != "kb-c" {
				t.Fatalf("related row without its kb: %v", r)
			}
		}
		for _, r := range related(`{"query":"wombat","limit":1}`) {
			if _, has := r["kb"]; has {
				t.Fatalf("a single-KB search names a kb in related: %v", r)
			}
		}
	})
}

// #2823: on a connection that serves several KBs, a search of one KB (no
// lineage) names that KB on each hit, so an agent that runs one search per KB
// never pairs results by position; a single-KB connection carries no field.
func TestSearchOneKBNamesItOnAMultiKBConnection(t *testing.T) {
	lsBackends(t, func(t *testing.T, mk func(*testing.T) Deps) {
		pages := lsWith(map[string][]lsPage{"kb-c": {{"ops/c-one", "quokka wombat gamma"}}})
		f := newLSRig(t, mk, lsChain, pages)
		multi := withRoutedSet(lineageAdmin(), []string{"kb-c", "kb-b"})
		a := lsDecode(t, lsText(t, lsSearch(t, f, multi, `{"query":"quokka"}`)))
		if len(a.Results) == 0 {
			t.Fatal("no hit")
		}
		for _, h := range a.Results {
			if h.KB != "kb-c" {
				t.Errorf("hit %q carries kb %q, want kb-c", h.ID, h.KB)
			}
		}
		for _, ctx := range []context.Context{lineageAdmin(), withRoutedSet(lineageAdmin(), []string{"kb-c"}),
			// `?kbs=kb-c,gone`: a name nothing serves is no second KB.
			withRoutedSet(lineageAdmin(), []string{"kb-c", "gone"}),
			// a second KB the caller cannot read is none either.
			withRoutedSet(principal(auth.Permission{KB: "kb-c"}), []string{"kb-c", "kb-b"})} {
			for _, h := range lsDecode(t, lsText(t, lsSearch(t, f, ctx, `{"query":"quokka"}`))).Results {
				if h.KB != "" {
					t.Errorf("single-KB connection: hit %q carries kb %q", h.ID, h.KB)
				}
			}
		}
	})
}
