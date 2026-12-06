package mcpserver

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/auth"
)

func lineageHitKBs(a lineageAnswer) []string {
	out := []string{}
	for _, h := range a.Hits {
		out = append(out, h.KB)
	}
	return out
}

func lineageHitIDs(a lineageAnswer) []string {
	out := []string{}
	for _, h := range a.Hits {
		out = append(out, h.ID)
	}
	return out
}

func lineagePlanOf(t *testing.T, f *relFixture, ctx context.Context) lineagePlan {
	t.Helper()
	p, err := lineageFor(ctx, f.byName["kb-c"])
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Searched) != 3 {
		t.Fatalf("plan = %+v", p)
	}
	return p
}

const noteHead = "---\ntype: Note\n---\n"

// AC-lineage-search-12
func TestSearchLineageMergeOrder(t *testing.T) {
	f := lineageRig(t)
	put := func(kbName, id, body string) { writeKBFile(t, f.byName[kbName], id+".md", noteHead+body+"\n") }
	put("kb-c", "c/full", "quokka wombat")
	put("kb-c", "c/part", "quokka only")
	put("kb-b", "b/full1", "quokka wombat quokka wombat quokka wombat")
	put("kb-b", "b/full2", "quokka wombat")
	put("kb-b", "b/part", "quokka only again")
	put("kb-a", "a/full", "quokka wombat")
	ctx := lineageAdmin()
	plan := lineagePlanOf(t, f, ctx)
	ans, err := searchLineage(ctx, f.byName["kb-c"], plan, searchQuery{Query: "quokka wombat", Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	// Rank interleave: the full matches by rank then lineage place, then the partial ones.
	if want := []string{"kb-c", "kb-b", "kb-a", "kb-b", "kb-c", "kb-b"}; !reflect.DeepEqual(lineageHitKBs(ans), want) {
		t.Fatalf("order = %v (%v), want %v", lineageHitKBs(ans), lineageHitIDs(ans), want)
	}
	for _, h := range ans.Hits {
		if !strings.HasPrefix(h.ID, string(h.KB[len(h.KB)-1])+"/") {
			t.Errorf("hit %s says it is from %s", h.ID, h.KB)
		}
	}
	if got := lineageHitIDs(ans)[:3]; !reflect.DeepEqual(got, []string{"c/full", "b/full1", "a/full"}) {
		t.Errorf("rank 0 = %v", got)
	}
	// limit is the total.
	cut, err := searchLineage(ctx, f.byName["kb-c"], plan, searchQuery{Query: "quokka wombat", Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(cut.Hits) != 2 || cut.Hits[0].ID != "c/full" || cut.Hits[1].ID != "b/full1" {
		t.Fatalf("limit 2 = %v", lineageHitIDs(cut))
	}
	// A lineage block names what was searched; lists are [] when empty.
	if !reflect.DeepEqual(ans.Lineage.Searched, []string{"kb-c", "kb-b", "kb-a"}) || ans.Lineage.OutOfScope == nil {
		t.Fatalf("lineage = %+v", ans.Lineage)
	}
}

// AC-lineage-search-18
func TestSearchLineageAnnotatesFromOwnKB(t *testing.T) {
	f := lineageRig(t)
	writeKBFile(t, f.byName["kb-c"], "shared/page.md", noteHead+"quokka\n")
	writeKBFile(t, f.byName["kb-a"], "shared/page.md", "---\ntype: Note\nstatus: archived\n---\nquokka "+strings.Repeat("padding ", 400)+"\n")
	ctx := lineageAdmin()
	ans, err := searchLineage(ctx, f.byName["kb-c"], lineagePlanOf(t, f, ctx), searchQuery{Query: "quokka", Limit: 20, IncludeArchived: boolPtr(true)})
	if err != nil {
		t.Fatal(err)
	}
	var own, anc *searchHit
	for i := range ans.Hits {
		switch ans.Hits[i].KB {
		case "kb-c":
			own = &ans.Hits[i]
		case "kb-a":
			anc = &ans.Hits[i]
		}
	}
	if own == nil || anc == nil {
		t.Fatalf("hits = %v", ans.Hits)
	}
	if own.Archived || !anc.Archived || anc.Bytes <= own.Bytes || own.Bytes == 0 {
		t.Fatalf("annotated from the wrong KB: own=%+v ancestor=%+v", *own, *anc)
	}
	st, _ := os.Stat(filepath.Join(f.byName["kb-a"].DataRoot(), "shared", "page.md"))
	if anc.Bytes != st.Size() {
		t.Errorf("ancestor bytes = %d, file is %d", anc.Bytes, st.Size())
	}
}

func boolPtr(b bool) *bool { return &b }

// AC-lineage-search-19
func TestSearchLineageArchivedAndRelated(t *testing.T) {
	f := lineageRig(t)
	writeKBFile(t, f.byName["kb-a"], "old/gone.md", "---\ntype: Note\nstatus: archived\n---\nokapi history\n")
	ctx := lineageAdmin()
	plan := lineagePlanOf(t, f, ctx)
	c := f.byName["kb-c"]
	ans, err := searchLineage(ctx, c, plan, searchQuery{Query: "okapi", Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	if !ans.ArchivedFallback || len(ans.Hits) != 1 || ans.Hits[0].KB != "kb-a" || !ans.Hits[0].Archived {
		t.Fatalf("no live hit anywhere: %+v", ans)
	}
	// A live hit in any KB of the lineage keeps the archived page of another out.
	writeKBFile(t, f.byName["kb-b"], "b/live.md", noteHead+"okapi alive\n")
	writeKBFile(t, c, "c/live.md", noteHead+"okapi alive here\n")
	ans, err = searchLineage(ctx, c, plan, searchQuery{Query: "okapi", Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	if ans.ArchivedFallback || !reflect.DeepEqual(lineageHitIDs(ans), []string{"c/live", "b/live"}) {
		t.Fatalf("live hits = %v fallback=%v", lineageHitIDs(ans), ans.ArchivedFallback)
	}
	if len(ans.RelatedSeeds) != 1 || ans.RelatedSeeds[0].ID != "c/live" || ans.RelatedSeeds[0].KB != "kb-c" {
		t.Fatalf("related seeds = %+v", ans.RelatedSeeds)
	}
	// include_archived false never falls back.
	ans, err = searchLineage(ctx, c, plan, searchQuery{Query: "gone okapi history", Limit: 1, IncludeArchived: boolPtr(false)})
	if err != nil || ans.ArchivedFallback {
		t.Fatalf("explicit false: %+v %v", ans, err)
	}
}

// AC-lineage-search-21
func TestSearchLineageCancelled(t *testing.T) {
	f := lineageRig(t)
	writeKBFile(t, f.byName["kb-a"], "a/x.md", noteHead+"quokka\n")
	ctx, cancel := context.WithCancel(lineageAdmin())
	defer cancel()
	plan := lineagePlanOf(t, f, ctx)
	var passes []string
	onPass := func(name string) {
		passes = append(passes, name)
		cancel() // cancelled while the first pass runs
	}
	if _, err := searchLineage(ctx, f.byName["kb-c"], plan, searchQuery{Query: "quokka", Limit: 20, onPass: onPass}); err == nil {
		t.Fatal("a cancelled lineage search answered")
	}
	if !reflect.DeepEqual(passes, []string{"kb-c"}) {
		t.Fatalf("passes started = %v", passes)
	}
}

// AC-lineage-search-23
func TestSearchLineageRecordsNothing(t *testing.T) {
	f := lineageRig(t)
	ids := map[string][]string{"kb-c": {"c/x"}, "kb-b": {"b/x"}, "kb-a": {"a/x"}}
	for n, l := range ids {
		writeKBFile(t, f.byName[n], l[0]+".md", noteHead+"quokka\n")
	}
	ctx := lineageAdmin()
	plan := lineagePlanOf(t, f, ctx)
	for _, q := range []string{"quokka", "nothing-matches-this-xyzzy"} {
		if _, err := searchLineage(ctx, f.byName["kb-c"], plan, searchQuery{Query: q, Limit: 20}); err != nil {
			t.Fatal(err)
		}
	}
	for n, l := range ids {
		st := searchStateFor(f.byName[n])
		if _, ok := st.reads.lastSurfacedTime(l[0]); ok {
			t.Errorf("%s: %s stamped as surfaced", n, l[0])
		}
		if _, ok := st.reads.lastReadTime(l[0]); ok {
			t.Errorf("%s: %s stamped as read", n, l[0])
		}
		if _, err := os.Stat(st.misses.path); err == nil {
			t.Errorf("%s: a miss was recorded", n)
		}
	}
}

// An ancestor the caller reads only in part does not expand the query with its
// glossary, and none of its variants is reported: they are unattributed in the
// merged list.
func TestSearchLineagePartialAncestorGlossary(t *testing.T) {
	f := lineageRig(t)
	writeSearchGlossary(t, f.byName["kb-a"])
	if err := f.byName["kb-a"].CreateMap("ops", "ops", "map", nil); err != nil {
		t.Fatal(err)
	}
	writeKBFile(t, f.byName["kb-a"], "ops/ctl.md", noteHead+"how zephyrctl is run\n")
	run := func(ctx context.Context) lineageAnswer {
		plan, err := lineageFor(ctx, f.byName["kb-c"])
		if err != nil {
			t.Fatal(err)
		}
		if len(plan.Searched) != 3 {
			t.Fatalf("plan = %+v", plan)
		}
		ans, err := searchLineage(ctx, f.byName["kb-c"], plan, searchQuery{Query: "Zephyr Controller", Limit: 20})
		if err != nil {
			t.Fatal(err)
		}
		return ans
	}
	whole := run(lineageAdmin())
	if len(whole.ExpandedTo) == 0 || len(whole.Hits) != 1 || whole.Hits[0].ID != "ops/ctl" {
		t.Fatalf("a whole reader of the ancestor: hits=%v expanded=%v", whole.Hits, whole.ExpandedTo)
	}
	partial := run(principal(auth.Permission{KB: "kb-c"}, auth.Permission{KB: "kb-b"}, auth.Permission{KB: "kb-a", Maps: []string{"ops"}}))
	if len(partial.ExpandedTo) != 0 || len(partial.Hits) != 0 {
		t.Fatalf("a partial reader of the ancestor gets its glossary: hits=%v expanded=%v", partial.Hits, partial.ExpandedTo)
	}
}
