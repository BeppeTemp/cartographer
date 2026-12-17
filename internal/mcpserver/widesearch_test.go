package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/kb"
)

// wideRig mounts names with the tree `contains` and `deps` and one page per KB
// that holds "quokka wombat" and the KB's own name; extra pages by KB name.
func wideRig(t *testing.T, mk func(*testing.T) Deps, names []string, contains, deps map[string][]string, extra map[string][]lsPage) *relFixture {
	t.Helper()
	f := newTreeFixtureWith(t, func() Deps { return mk(t) }, names, contains, deps)
	pages := map[string][]lsPage{}
	for _, n := range names {
		pages[n] = []lsPage{{"ops/" + n + "-one", "quokka wombat " + strings.ReplaceAll(n, "-", "")}}
	}
	for n, ps := range extra {
		pages[n] = append(pages[n], ps...)
	}
	fillPages(t, f, pages)
	return f
}

func inSet(ctx context.Context, set ...string) context.Context { return withRoutedSet(ctx, set) }

func wideNames(prefix string, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("%s%02d", prefix, i)
	}
	return out
}

var wideTree = map[string][]string{"kb-a": {"kb-b", "kb-c"}, "kb-b": {"kb-d"}}

var wideNoMk = func(*testing.T) Deps { return Deps{} }

// AC-session-search-1
func TestWideForOrder(t *testing.T) {
	names := []string{"kb-a", "kb-b", "kb-c", "kb-d", "kb-e", "kb-f"}
	f := wideRig(t, wideNoMk, names, wideTree, nil, nil)
	// The set is given out of order: the unrelated ones come last, by name.
	ctx := inSet(lineageAdmin(), "kb-f", "kb-e", "kb-d", "kb-c", "kb-b", "kb-a")
	plan, err := wideFor(ctx, f.byName["kb-a"])
	if err != nil {
		t.Fatal(err)
	}
	if want := names; !reflect.DeepEqual(plan.Searched, want) {
		t.Fatalf("searched = %v", plan.Searched)
	}
	if want := []string{"kb-b", "kb-c", "kb-d"}; !reflect.DeepEqual(plan.Descendants, want) {
		t.Fatalf("descendants = %v", plan.Descendants)
	}
	if plan.Truncated || plan.Unavailable || len(plan.LeftOut) != 0 || plan.LeftOutMore != 0 {
		t.Fatalf("plan = %+v", plan)
	}

	// An ancestor before a descendant at one distance, then the rest by name:
	// kb-a depends on kb-z and contains kb-b; kb-m and kb-n are unrelated.
	g := wideRig(t, wideNoMk, []string{"kb-a", "kb-b", "kb-m", "kb-n", "kb-z"},
		map[string][]string{"kb-a": {"kb-b"}}, map[string][]string{"kb-a": {"kb-z"}}, nil)
	plan, err = wideFor(inSet(lineageAdmin(), "kb-n", "kb-m", "kb-b", "kb-a", "kb-z"), g.byName["kb-a"])
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"kb-a", "kb-z", "kb-b", "kb-m", "kb-n"}; !reflect.DeepEqual(plan.Searched, want) {
		t.Fatalf("searched = %v", plan.Searched)
	}

	// A set of one KB is the named KB alone; a related KB outside the set is only named.
	plan, err = wideFor(inSet(lineageAdmin(), "kb-a"), f.byName["kb-a"])
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(plan.Searched, []string{"kb-a"}) || !reflect.DeepEqual(plan.OutOfScope, []string{"kb-b", "kb-c", "kb-d"}) {
		t.Fatalf("plan = %+v", plan)
	}
}

// AC-session-search-2
func TestWideForWithoutRoutedSet(t *testing.T) {
	f := wideRig(t, wideNoMk, []string{"kb-a", "kb-b", "kb-c", "kb-d", "kb-e"}, wideTree, nil, nil)
	for name, ctx := range map[string]context.Context{
		"admin":  lineageAdmin(),
		"reader": principal(rd("kb-a"), rd("kb-b"), rd("kb-c"), rd("kb-d"), rd("kb-e")),
	} {
		got, err := wideFor(ctx, f.byName["kb-a"])
		if err != nil {
			t.Fatal(err)
		}
		want, err := reachFor(ctx, f.byName["kb-a"], true, true)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: wide = %+v, combined = %+v", name, got, want)
		}
		if containsString(got.Searched, "kb-e") || len(got.Searched) != 4 {
			t.Fatalf("%s: an unrelated mounted KB is read: %v", name, got.Searched)
		}
	}
}

// AC-session-search-3
func TestWideUnreadableSetKBEqualsAbsent(t *testing.T) {
	lsBackends(t, func(t *testing.T, mk func(*testing.T) Deps) {
		caller := principal(rd("kb-a"), rd("kb-b"), rd("kb-c"), rd("kb-d"), rd("kb-e"))
		full := wideRig(t, mk, []string{"kb-a", "kb-b", "kb-c", "kb-d", "kb-e", "kb-f"}, wideTree, nil, nil)
		bare := wideRig(t, mk, []string{"kb-a", "kb-b", "kb-c", "kb-d", "kb-e"}, wideTree, nil, nil)
		q := `{"query":"quokka wombat","wide":true,"related":0}`
		with := lsText(t, stSearch(t, full, inSet(caller, "kb-a", "kb-b", "kb-c", "kb-d", "kb-e", "kb-f"), q))
		without := lsText(t, stSearch(t, bare, inSet(caller, "kb-a", "kb-b", "kb-c", "kb-d", "kb-e"), q))
		if with != without {
			t.Fatalf("a set KB with no grant shows:\n%s\n%s", with, without)
		}
		if strings.Contains(with, "kb-f") || strings.Contains(with, "kbf") {
			t.Fatalf("kb-f is named: %s", with)
		}
	})
}

// AC-session-search-4
func TestWideForCap(t *testing.T) {
	build := func(n int) (*relFixture, []string) {
		other := wideNames("kb-n", n-1)
		set := append([]string{"kb-a"}, other...)
		return wideRig(t, wideNoMk, set, nil, nil, nil), set
	}
	f, set := build(20)
	plan, err := wideFor(inSet(lineageAdmin(), set...), f.byName["kb-a"])
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Searched) != lineageSearchMaxKBs || !plan.Truncated || plan.Searched[0] != "kb-a" || plan.Searched[15] != "kb-n14" {
		t.Fatalf("searched = %v truncated = %v", plan.Searched, plan.Truncated)
	}
	if want := []string{"kb-n15", "kb-n16", "kb-n17", "kb-n18"}; !reflect.DeepEqual(plan.LeftOut, want) || plan.LeftOutMore != 0 {
		t.Fatalf("left out = %v more = %d", plan.LeftOut, plan.LeftOutMore)
	}

	f, set = build(60)
	// The caller reads all but kb-n20 and kb-n21, which are in neither list.
	grants := []auth.Permission{}
	for _, n := range set {
		if n != "kb-n20" && n != "kb-n21" {
			grants = append(grants, rd(n))
		}
	}
	plan, err = wideFor(inSet(principal(grants...), set...), f.byName["kb-a"])
	if err != nil {
		t.Fatal(err)
	}
	// 60 KBs, 2 unreadable: 58 readable, 16 searched, 42 left out.
	if len(plan.Searched) != 16 || len(plan.LeftOut) != wideLeftOutMax || plan.LeftOutMore != 42-wideLeftOutMax {
		t.Fatalf("searched %d, left out %d, more %d", len(plan.Searched), len(plan.LeftOut), plan.LeftOutMore)
	}
	for _, n := range append(append([]string{}, plan.Searched...), plan.LeftOut...) {
		if n == "kb-n20" || n == "kb-n21" {
			t.Fatalf("an unreadable KB is named: %s", n)
		}
	}
	// A KB of the set that is not mounted here is in neither list either.
	plan, err = wideFor(inSet(lineageAdmin(), append(set, "kb-ghost")...), f.byName["kb-a"])
	if err != nil {
		t.Fatal(err)
	}
	if containsString(plan.LeftOut, "kb-ghost") || plan.LeftOutMore != 44-wideLeftOutMax {
		t.Fatalf("left out = %v more = %d", plan.LeftOut, plan.LeftOutMore)
	}
}

type wideAnswer struct {
	lsAnswer
	Subtree []string `json:"-"`
	LeftOut []string `json:"-"`
	More    int      `json:"-"`
}

func wideDecode(t *testing.T, text string) wideAnswer {
	t.Helper()
	a := wideAnswer{lsAnswer: lsDecode(t, text)}
	var raw struct {
		Lineage struct {
			Subtree []string `json:"subtree"`
			LeftOut []string `json:"left_out"`
			More    int      `json:"left_out_more"`
		} `json:"lineage"`
	}
	if err := json.Unmarshal([]byte(text), &raw); err != nil {
		t.Fatal(err)
	}
	a.Subtree, a.LeftOut, a.More = raw.Lineage.Subtree, raw.Lineage.LeftOut, raw.Lineage.More
	return a
}

var wideAll = []string{"kb-a", "kb-b", "kb-c", "kb-d", "kb-e", "kb-f"}

// AC-session-search-5, as amended by D-new-search-names-kb-on-multi-kb: a call
// without wide has no lineage block, and names the KB on each hit on a connection
// that serves several (D2778 said byte for byte).
func TestSearchWithoutWideUnchanged(t *testing.T) {
	lsBackends(t, func(t *testing.T, mk func(*testing.T) Deps) {
		f := wideRig(t, mk, wideAll, wideTree, nil, nil)
		ctx := inSet(lineageAdmin(), wideAll...)
		plain := lsText(t, stSearch(t, f, ctx, `{"query":"quokka"}`))
		if off := lsText(t, stSearch(t, f, ctx, `{"query":"quokka","wide":false}`)); off != plain {
			t.Fatalf("wide:false differs:\n%s\n%s", off, plain)
		}
		// #2823: each hit names its KB on a connection that serves several, the
		// only field a plain search gained; the lineage block stays wide-only.
		for _, w := range []string{`"lineage"`, `"left_out"`} {
			if strings.Contains(plain, w) {
				t.Fatalf("a search without wide carries %s: %s", w, plain)
			}
		}
		if a := lsDecode(t, plain); a.Count != 1 || len(a.Results) != 1 || a.Results[0].KB != "kb-a" {
			t.Fatalf("answer = %s", plain)
		}
	})
}

// AC-session-search-6
func TestSearchWideMerge(t *testing.T) {
	lsBackends(t, func(t *testing.T, mk func(*testing.T) Deps) {
		extra := map[string][]lsPage{"kb-e": {{"ops/e-two", "quokka quokka quokka"}}, "kb-f": {{"ops/f-two", "quokka wombat wombat"}}}
		f := wideRig(t, mk, wideAll, wideTree, nil, extra)
		ctx := inSet(lineageAdmin(), wideAll...)
		text := lsText(t, stSearch(t, f, ctx, `{"query":"quokka wombat","wide":true,"limit":50}`))
		a := wideDecode(t, text)
		if !reflect.DeepEqual(a.Lineage.Searched, wideAll) || a.Lineage.Truncated {
			t.Fatalf("lineage = %+v", a.Lineage)
		}
		if want := []string{"kb-b", "kb-c", "kb-d"}; !reflect.DeepEqual(a.Subtree, want) {
			t.Fatalf("subtree = %v", a.Subtree)
		}
		seen := map[string]bool{}
		for _, h := range a.Results {
			if h.KB == "" {
				t.Fatalf("a hit without kb: %s", text)
			}
			seen[h.KB] = true
		}
		if !seen["kb-e"] || !seen["kb-f"] || !seen["kb-a"] {
			t.Fatalf("hits come from %v", seen)
		}
		// The first hits are the first-ranked of each KB, interleaved by KB position.
		if a.Results[0].KB != "kb-a" || a.Results[1].KB != "kb-b" {
			t.Fatalf("order = %+v", a.Results)
		}
		// limit is the total.
		two := wideDecode(t, lsText(t, stSearch(t, f, ctx, `{"query":"quokka wombat","wide":true,"limit":2}`)))
		if two.Count != 2 || len(two.Results) != 2 {
			t.Fatalf("limit 2: %+v", two)
		}
		// Past the cap: truncated, with the note.
		many := wideNames("kb-n", 19)
		g := wideRig(t, mk, append([]string{"kb-a"}, many...), nil, nil, nil)
		set := append([]string{"kb-a"}, many...)
		b := wideDecode(t, lsText(t, stSearch(t, g, inSet(lineageAdmin(), set...), `{"query":"quokka","wide":true}`)))
		if !b.Lineage.Truncated || !reflect.DeepEqual(b.LeftOut, []string{"kb-n15", "kb-n16", "kb-n17", "kb-n18"}) || b.More != 0 ||
			!strings.Contains(b.Note, "this connection has more KBs than one search reads") || !strings.Contains(b.Note, "left_out") {
			t.Fatalf("truncated answer: %+v", b)
		}
	})
}

// AC-session-search-10
func TestSearchWidePartialReader(t *testing.T) {
	lsBackends(t, func(t *testing.T, mk func(*testing.T) Deps) {
		f := wideRig(t, mk, wideAll, wideTree, nil, nil)
		caller := principal(rd("kb-a"), rd("kb-b"), rd("kb-c"), rd("kb-d"), oneMap("kb-e"), rd("kb-f"))
		text := lsText(t, stSearch(t, f, inSet(caller, wideAll...), `{"query":"quokka","wide":true}`))
		var raw struct {
			Results []map[string]json.RawMessage `json:"results"`
		}
		if err := json.Unmarshal([]byte(text), &raw); err != nil {
			t.Fatal(err)
		}
		hits := 0
		for _, r := range raw.Results {
			var name string
			_ = json.Unmarshal(r["kb"], &name)
			if _, has := r["score"]; has == (name == "kb-e") {
				t.Fatalf("hit of %s: score present = %v: %s", name, has, text)
			}
			hits++
		}
		if hits == 0 {
			t.Fatalf("no hits: %s", text)
		}
		// Its glossary is not used: query narrowed per KB (searchLineage), checked by the plan
		// still holding the KB, so only its hits lose the glossary.
		plan, _ := wideFor(inSet(caller, wideAll...), f.byName["kb-a"])
		if !containsString(plan.Searched, "kb-e") {
			t.Fatalf("a KB read in part is searched: %v", plan.Searched)
		}
	})
}

// AC-session-search-7
func TestSearchWideWithLineageSubtreeAndScope(t *testing.T) {
	lsBackends(t, func(t *testing.T, mk func(*testing.T) Deps) {
		f := wideRig(t, mk, wideAll, wideTree, nil, nil)
		ctx := inSet(lineageAdmin(), wideAll...)
		alone := lsText(t, stSearch(t, f, ctx, `{"query":"quokka","wide":true}`))
		for _, extra := range []string{`"lineage":true`, `"subtree":true`, `"lineage":true,"subtree":true`} {
			if got := lsText(t, stSearch(t, f, ctx, `{"query":"quokka","wide":true,`+extra+`}`)); got != alone {
				t.Fatalf("wide with %s differs:\n%s\n%s", extra, got, alone)
			}
		}
		for _, args := range []string{`{"query":"quokka","wide":true,"scope":"ops"}`, `{"query":"quokka","wide":true,"subtree":true,"lineage":true,"scope":"ops"}`} {
			r := stSearch(t, f, ctx, args)
			if !r.IsError || r.Content[0].Text != "'scope' cannot be combined with 'wide': a scope is an id prefix of one KB" {
				t.Fatalf("%s: %+v", args, r)
			}
		}
		r := stSearch(t, f, ctx, `{"query":"quokka","lineage":true,"scope":"ops"}`)
		if !strings.Contains(r.Content[0].Text, "'lineage'") {
			t.Fatalf("lineage refusal: %+v", r)
		}
	})
}

// AC-session-search-8
func TestSearchWideOutOfScope(t *testing.T) {
	lsBackends(t, func(t *testing.T, mk func(*testing.T) Deps) {
		f := wideRig(t, mk, wideAll, wideTree, nil, nil)
		// kb-d is related (a child of kb-b) but outside the set; kb-e is mounted and outside the set.
		set := []string{"kb-a", "kb-b", "kb-c", "kb-f"}
		a := wideDecode(t, lsText(t, stSearch(t, f, inSet(lineageAdmin(), set...), `{"query":"quokka","wide":true}`)))
		if want := []string{"kb-a", "kb-b", "kb-c", "kb-f"}; !reflect.DeepEqual(a.Lineage.Searched, want) {
			t.Fatalf("searched = %v", a.Lineage.Searched)
		}
		if len(a.Lineage.OutOfScope) != 1 || a.Lineage.OutOfScope[0].KB != "kb-d" || a.Lineage.OutOfScope[0].Hint == "" {
			t.Fatalf("out of scope = %+v", a.Lineage.OutOfScope)
		}
		for _, h := range a.Results {
			if h.KB == "kb-d" || h.KB == "kb-e" {
				t.Fatalf("%s searched outside the routed set", h.KB)
			}
		}
		// No grant on kb-d: the bytes of a connection that never had it.
		noD := principal(rd("kb-a"), rd("kb-b"), rd("kb-c"), rd("kb-e"), rd("kb-f"))
		text := lsText(t, stSearch(t, f, inSet(noD, set...), `{"query":"quokka","wide":true}`))
		if strings.Contains(text, "kb-d") {
			t.Fatalf("kb-d named to a caller with no grant: %s", text)
		}
	})
}

// AC-session-search-8: an isolated session keeps its set and names nothing outside it.
func TestSearchWideIsolated(t *testing.T) {
	f := wideRig(t, wideNoMk, wideAll, wideTree, nil, nil)
	ctx := withIsolated(inSet(lineageAdmin(), "kb-a", "kb-e"))
	text := lsText(t, stSearch(t, f, ctx, `{"query":"quokka","wide":true}`))
	a := wideDecode(t, text)
	if want := []string{"kb-a", "kb-e"}; !reflect.DeepEqual(a.Lineage.Searched, want) || len(a.Lineage.OutOfScope) != 0 {
		t.Fatalf("lineage = %+v", a.Lineage)
	}
	if strings.Contains(text, "kb-b") || strings.Contains(text, "kb-f") {
		t.Fatalf("an isolated session names a KB outside its set: %s", text)
	}
}

// AC-session-search-9
func TestSearchWideSideEffects(t *testing.T) {
	lsBackends(t, func(t *testing.T, mk func(*testing.T) Deps) {
		extra := map[string][]lsPage{"kb-e": {{"ops/e-two", "marsupial quokka"}}}
		f := wideRig(t, mk, wideAll, wideTree, nil, extra)
		ctx := inSet(lineageAdmin(), wideAll...)
		missed := func(k *kb.KB) bool { _, err := os.Stat(searchStateFor(k).misses.path); return err == nil }
		surfaced := func(k *kb.KB, id string) bool { _, ok := searchStateFor(k).reads.lastSurfacedTime(id); return ok }

		tr := stSearch(t, f, ctx, `{"query":"quokka wombat","wide":true,"limit":1}`)
		res := lsDecode(t, lsText(t, tr))
		if res.Count != 1 || res.Results[0].KB != "kb-a" {
			t.Fatalf("results = %+v", res.Results)
		}
		if !surfaced(f.byName["kb-a"], res.Results[0].ID) || surfaced(f.byName["kb-e"], "ops/kb-e-one") || surfaced(f.byName["kb-f"], "ops/kb-f-one") {
			t.Error("surfaced stamps are not those of the kept hit alone")
		}
		if got := tr.AuditResources["lineage"]; !strings.Contains(got, "kb-e") || !strings.Contains(got, "kb-f") || strings.Contains(got, "kb-a") {
			t.Errorf("audit resources = %v", tr.AuditResources)
		}
		// A kept hit in an unrelated KB is stamped in that KB.
		stSearch(t, f, ctx, `{"query":"marsupial","wide":true}`)
		if !surfaced(f.byName["kb-e"], "ops/e-two") {
			t.Error("a kept hit of an unrelated KB is not stamped in its own KB")
		}
		// A miss: the named KB only.
		stSearch(t, f, ctx, `{"query":"nothing-matches-xyzzy","wide":true}`)
		for n, k := range f.byName {
			if missed(k) != (n == "kb-a") {
				t.Errorf("miss recorded in %s = %v", n, missed(k))
			}
		}
		// Related is seeded by the named KB's hits.
		rel := stSearch(t, f, ctx, `{"query":"quokka","wide":true}`)
		if !json.Valid([]byte(lsText(t, rel))) {
			t.Fatal("invalid answer")
		}
	})
	// A caller who reads one searched KB in part records no miss.
	lsBackends(t, func(t *testing.T, mk func(*testing.T) Deps) {
		f := wideRig(t, mk, wideAll, wideTree, nil, nil)
		caller := principal(rd("kb-a"), rd("kb-b"), rd("kb-c"), rd("kb-d"), oneMap("kb-e"), rd("kb-f"))
		stSearch(t, f, inSet(caller, wideAll...), `{"query":"nothing-matches-xyzzy","wide":true}`)
		if _, err := os.Stat(searchStateFor(f.byName["kb-a"]).misses.path); err == nil {
			t.Error("a miss was recorded over a partially read KB")
		}
	})
	// The archived fallback is decided once for the whole list.
	lsBackends(t, func(t *testing.T, mk func(*testing.T) Deps) {
		f := wideRig(t, mk, wideAll, wideTree, nil, nil)
		writeKBFile(t, f.byName["kb-f"], "old/gone.md", "---\ntype: Note\nstatus: archived\n---\nokapi history\n")
		ctx := inSet(lineageAdmin(), wideAll...)
		a := lsDecode(t, lsText(t, stSearch(t, f, ctx, `{"query":"okapi","wide":true}`)))
		if a.Count != 1 || a.Results[0].KB != "kb-f" {
			t.Fatalf("archived fallback: %+v", a)
		}
		writeKBFile(t, f.byName["kb-e"], "ops/live.md", "---\ntype: Note\n---\nokapi live\n")
		b := lsDecode(t, lsText(t, stSearch(t, f, ctx, `{"query":"okapi","wide":true}`)))
		if b.Count != 1 || b.Results[0].KB != "kb-e" {
			t.Fatalf("a live hit keeps the archived ones out: %+v", b)
		}
	})
}

func TestSearchWideCancelled(t *testing.T) {
	f := wideRig(t, wideNoMk, wideAll, wideTree, nil, nil)
	ctx, cancel := context.WithCancel(inSet(lineageAdmin(), wideAll...))
	defer cancel()
	plan, err := wideFor(ctx, f.byName["kb-a"])
	if err != nil || len(plan.Searched) != 6 {
		t.Fatalf("plan = %+v, %v", plan, err)
	}
	var passes []string
	onPass := func(name string) {
		passes = append(passes, name)
		cancel()
	}
	if _, err := searchLineage(ctx, f.byName["kb-a"], plan, searchQuery{Query: "quokka", Limit: 20, Subtree: true, Wide: true, onPass: onPass}); err == nil {
		t.Fatal("a cancelled wide search answered")
	}
	if !reflect.DeepEqual(passes, []string{"kb-a"}) {
		t.Fatalf("passes started = %v", passes)
	}
}

func TestSearchWideAnswerBudget(t *testing.T) {
	f := newTreeFixture(t, []string{"kb-a", "kb-b", "kb-c"}, map[string][]string{"kb-a": {"kb-b"}}, nil)
	files := searchBudgetKB()
	rels := make([]string, 0, len(files))
	for rel := range files {
		rels = append(rels, rel)
	}
	sort.Strings(rels)
	names := []string{"kb-a", "kb-b", "kb-c"}
	for i, rel := range rels {
		body := files[rel]
		if !strings.HasPrefix(body, "---\n") {
			body = "---\ntype: Note\n---\n" + body
		}
		writeKBFile(t, f.byName[names[i%3]], filepath.FromSlash(rel), body)
	}
	ctx := inSet(lineageAdmin(), names...)
	total := 0
	queries := []string{"runbook", "incident", "backup", "service platform", "nightly job fails", "alerts owner", "maintenance window", "certificate checklist", "edge-proxy"}
	for _, q := range queries {
		b, _ := json.Marshal(map[string]any{"query": q, "wide": true})
		text := lsText(t, stSearch(t, f, ctx, string(b)))
		if a := lsDecode(t, text); a.Count > searchDefaultLimit {
			t.Errorf("%s: %d hits over the default limit", q, a.Count)
		}
		total += len(text)
	}
	if avg := total / len(queries); avg > searchMergedBudgetBytes {
		t.Errorf("a default wide answer of 3 KBs averages %d bytes, budget %d", avg, searchMergedBudgetBytes)
	}
}

// The wire shape of a wide answer, byte for byte.
func TestSearchWideGolden(t *testing.T) {
	f := wideRig(t, wideNoMk, wideAll, wideTree, nil, nil)
	root := f.byName["kb-a"].DataRoot()
	ctx := inSet(lineageAdmin(), wideAll...)
	checkGolden(t, filepath.Join("testdata", "results"), "search-wide", stSearch(t, f, ctx, `{"query":"quokka wombat","wide":true,"limit":8,"related":0}`), root)
}
