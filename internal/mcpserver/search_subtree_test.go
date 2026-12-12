package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/kbtest"
)

// stTopology says how kb-b relates to the tree of a subtree rig. The full tree
// is kb-a contains {kb-b, kb-c} and kb-b contains kb-d.
type stTopology int

const (
	stTree        stTopology = iota // the full tree, all mounted
	stNotMounted                    // kb-a declares kb-b, which is not mounted
	stNotDeclared                   // kb-a declares kb-c only
	stFlat                          // nothing declares anything
)

type stRigOpts struct {
	topo  stTopology
	pages map[string][]lsPage
}

// newSTRig mounts the KBs of the topology with the pages of each, by KB name;
// a page of a KB that is not mounted is dropped.
func newSTRig(t *testing.T, mk func(*testing.T) Deps, o stRigOpts) *relFixture {
	t.Helper()
	names := []string{"kb-a", "kb-b", "kb-c", "kb-d"}
	contains := map[string][]string{"kb-a": {"kb-b", "kb-c"}, "kb-b": {"kb-d"}}
	switch o.topo {
	case stNotMounted:
		names = []string{"kb-a", "kb-c", "kb-d"}
	case stNotDeclared:
		contains = map[string][]string{"kb-a": {"kb-c"}}
	case stFlat:
		contains = nil
	}
	f := newTreeFixtureWith(t, func() Deps { return mk(t) }, names, contains, nil)
	fillPages(t, f, o.pages)
	return f
}

func fillPages(t testing.TB, f *relFixture, pages map[string][]lsPage) {
	t.Helper()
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
}

func stSearch(t *testing.T, f *relFixture, ctx context.Context, args string) ToolResult {
	t.Helper()
	return f.srv["kb-a"].callTool(ctx, "search", json.RawMessage(args))
}

var stCommon = map[string][]lsPage{
	"kb-a": {{"ops/a-one", "quokka wombat notes"}, {"ops/a-two", "quokka only here"}},
	"kb-c": {{"ops/c-one", "quokka wombat marsupial"}, {"ops/c-two", "marsupial quokka quokka"}},
	"kb-d": {{"ops/d-one", "quokka wombat deep"}},
}

func stWith(extra map[string][]lsPage) map[string][]lsPage {
	out := map[string][]lsPage{}
	for k, v := range stCommon {
		out[k] = append([]lsPage{}, v...)
	}
	for k, v := range extra {
		out[k] = append(out[k], v...)
	}
	return out
}

var stQueries = []string{
	`{"query":"quokka","subtree":true}`,
	`{"query":"quokka wombat","subtree":true}`,
	`{"query":"quokka wombat","subtree":true,"limit":2}`,
	`{"query":"onlyinbeta","subtree":true}`,
	`{"query":"onlyinbeta","subtree":true,"limit":1}`,
}

type stAnswer struct {
	lsAnswer
	Subtree []string `json:"subtree"`
}

func stDecode(t *testing.T, text string) stAnswer {
	t.Helper()
	var a stAnswer
	if err := json.Unmarshal([]byte(text), &a.lsAnswer); err != nil {
		t.Fatal(err)
	}
	var raw struct {
		Lineage struct {
			Subtree []string `json:"subtree"`
		} `json:"lineage"`
	}
	if err := json.Unmarshal([]byte(text), &raw); err != nil {
		t.Fatal(err)
	}
	a.Subtree = raw.Lineage.Subtree
	return a
}

// AC-subtree-search-11
func TestSearchWithoutSubtreeUnchanged(t *testing.T) {
	lsBackends(t, func(t *testing.T, mk func(*testing.T) Deps) {
		f := newSTRig(t, mk, stRigOpts{pages: stWith(nil)})
		admin := lineageAdmin()
		plain := lsText(t, stSearch(t, f, admin, `{"query":"quokka"}`))
		if off := lsText(t, stSearch(t, f, admin, `{"query":"quokka","subtree":false}`)); off != plain {
			t.Fatalf("subtree:false differs:\n%s\n%s", off, plain)
		}
		for _, w := range []string{`"kb"`, `"lineage"`, `"subtree"`} {
			if strings.Contains(plain, w) {
				t.Fatalf("a search without subtree carries %s: %s", w, plain)
			}
		}
		if a := lsDecode(t, plain); a.Count != 2 {
			t.Fatalf("kb-a alone has 2 hits, got %d: %s", a.Count, plain)
		}
		// lineage alone does not gain the field (its golden is TestSearchLineageGolden's).
		if only := lsText(t, stSearch(t, f, admin, `{"query":"quokka","lineage":true}`)); strings.Contains(only, `"subtree"`) {
			t.Fatalf("a lineage-only answer names a subtree: %s", only)
		}
	})
}

// AC-subtree-search-12
func TestSearchSubtreeMergeOrder(t *testing.T) {
	lsBackends(t, func(t *testing.T, mk func(*testing.T) Deps) {
		f := newSTRig(t, mk, stRigOpts{pages: stWith(map[string][]lsPage{"kb-b": {{"ops/b-one", "quokka wombat beta"}}})})
		a := stDecode(t, lsText(t, stSearch(t, f, lineageAdmin(), `{"query":"quokka wombat","subtree":true}`)))
		if want := []string{"kb-a", "kb-b", "kb-c", "kb-d"}; !reflect.DeepEqual(a.Lineage.Searched, want) {
			t.Fatalf("searched = %v", a.Lineage.Searched)
		}
		if want := []string{"kb-b", "kb-c", "kb-d"}; !reflect.DeepEqual(a.Subtree, want) {
			t.Fatalf("subtree = %v", a.Subtree)
		}
		if a.Count != len(a.Results) || a.Count != 6 {
			t.Fatalf("count %d, results %d", a.Count, len(a.Results))
		}
		// Full matches first: the first of each KB, nearest KB first.
		var got []string
		for _, h := range a.Results[:4] {
			got = append(got, h.KB)
		}
		if want := []string{"kb-a", "kb-b", "kb-c", "kb-d"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("order = %v: %+v", got, a.Results)
		}
		for _, h := range a.Results {
			own := strings.TrimPrefix(h.KB, "kb-")
			if !strings.HasPrefix(strings.TrimPrefix(h.ID, "ops/"), own+"-") {
				t.Fatalf("hit %s attributed to %s", h.ID, h.KB)
			}
			if _, err := os.Stat(filepath.Join(f.byName[h.KB].DataRoot(), filepath.FromSlash(h.ID)+".md")); err != nil {
				t.Fatalf("hit %s is not in %s: %v", h.ID, h.KB, err)
			}
		}
		two := stDecode(t, lsText(t, stSearch(t, f, lineageAdmin(), `{"query":"quokka wombat","subtree":true,"limit":2}`)))
		if two.Count != 2 || len(two.Results) != 2 {
			t.Fatalf("limit 2: %+v", two)
		}
		// A KB that groups nothing: the named KB's own hits and an empty list.
		leaf := lsText(t, f.srv["kb-d"].callTool(lineageAdmin(), "search", json.RawMessage(`{"query":"quokka","subtree":true}`)))
		if d := stDecode(t, leaf); !reflect.DeepEqual(d.Lineage.Searched, []string{"kb-d"}) || d.Subtree == nil || len(d.Subtree) != 0 || !strings.Contains(leaf, `"subtree":[]`) {
			t.Fatalf("a KB that groups nothing: %s", leaf)
		}
	})
}

// AC-subtree-search-13
func TestSearchSubtreeUnreadableChildEqualsAbsent(t *testing.T) {
	lsBackends(t, func(t *testing.T, mk func(*testing.T) Deps) {
		caller := principal(rd("kb-a"), rd("kb-c"), rd("kb-d")) // no grant on kb-b
		beta := stWith(map[string][]lsPage{"kb-b": {{"ops/b-one", "quokka wombat onlyinbeta"}, {"ops/b-two", "quokka onlyinbeta onlyinbeta"}}})
		answers := map[string][]string{}
		for name, topo := range map[string]stTopology{"mounted": stTree, "not-mounted": stNotMounted, "not-declared": stNotDeclared} {
			f := newSTRig(t, mk, stRigOpts{topo: topo, pages: beta})
			for _, q := range stQueries {
				answers[q] = append(answers[q], name+"\x00"+lsText(t, stSearch(t, f, caller, q)))
			}
		}
		for q, got := range answers {
			base := strings.SplitN(got[0], "\x00", 2)[1]
			for _, g := range got[1:] {
				if body := strings.SplitN(g, "\x00", 2)[1]; body != base {
					t.Fatalf("%s: %s differs from %s:\n%s\n%s", q, strings.SplitN(g, "\x00", 2)[0], strings.SplitN(got[0], "\x00", 2)[0], body, base)
				}
			}
			// The grandchild is reachable only through kb-b.
			if strings.Contains(base, "kb-d") || strings.Contains(base, "kb-b") {
				t.Fatalf("%s: names an unreachable KB: %s", q, base)
			}
		}
	})
}

// AC-subtree-search-14
func TestSearchSubtreeHiddenPageEqualsAbsent(t *testing.T) {
	lsBackends(t, func(t *testing.T, mk func(*testing.T) Deps) {
		caller := principal(rd("kb-a"), rd("kb-c"), rd("kb-d"), auth.Permission{KB: "kb-b", Maps: []string{"ops"}})
		visible := []lsPage{{"ops/b-open", "quokka wombat open"}}
		hidden := lsPage{"secret/b-best", "quokka wombat quokka wombat quokka wombat onlyinbeta"}
		with := newSTRig(t, mk, stRigOpts{pages: stWith(map[string][]lsPage{"kb-b": append([]lsPage{hidden}, visible...)})})
		without := newSTRig(t, mk, stRigOpts{pages: stWith(map[string][]lsPage{"kb-b": visible})})
		for _, q := range append(stQueries, `{"query":"quokka wombat","subtree":true,"limit":1}`, `{"query":"quokka","subtree":true,"limit":3}`) {
			a, b := lsText(t, stSearch(t, with, caller, q)), lsText(t, stSearch(t, without, caller, q))
			if a != b {
				t.Fatalf("%s: a hidden page changes the answer:\n%s\n%s", q, a, b)
			}
			if strings.Contains(a, "secret/") {
				t.Fatalf("%s: a hidden page is shown: %s", q, a)
			}
		}
		one := stDecode(t, lsText(t, stSearch(t, with, caller, `{"query":"onlyinbeta quokka","subtree":true,"limit":1}`)))
		if one.Count != 1 {
			t.Fatalf("limit 1 gave %d hits", one.Count)
		}
	})
}

// AC-subtree-search-15
func TestSearchSubtreePartialReader(t *testing.T) {
	lsBackends(t, func(t *testing.T, mk func(*testing.T) Deps) {
		pages := stWith(map[string][]lsPage{"kb-b": {{"ops/b-one", "quokka wombat beta"}}})
		caller := principal(oneMap("kb-a"), rd("kb-b"), rd("kb-c"), rd("kb-d"))
		declares := newSTRig(t, mk, stRigOpts{topo: stTree, pages: pages})
		nothing := newSTRig(t, mk, stRigOpts{topo: stFlat, pages: pages})
		for _, q := range stQueries {
			a, b := lsText(t, stSearch(t, declares, caller, q)), lsText(t, stSearch(t, nothing, caller, q))
			if a != b {
				t.Fatalf("%s: a partial reader sees the grouping:\n%s\n%s", q, a, b)
			}
			if got := stDecode(t, a); !reflect.DeepEqual(got.Lineage.Searched, []string{"kb-a"}) || len(got.Subtree) != 0 {
				t.Fatalf("%s: searched = %v", q, got.Lineage.Searched)
			}
			for _, h := range stDecode(t, a).Results {
				if h.Score != 0 {
					t.Fatalf("%s: a partial reader gets a score: %s", q, a)
				}
			}
		}
		// A child read by one map is searched; its own children are not.
		mid := principal(rd("kb-a"), oneMap("kb-b"), rd("kb-c"), rd("kb-d"))
		text := lsText(t, stSearch(t, declares, mid, `{"query":"quokka","subtree":true}`))
		a := stDecode(t, text)
		if want := []string{"kb-a", "kb-b", "kb-c"}; !reflect.DeepEqual(a.Lineage.Searched, want) {
			t.Fatalf("searched = %v", a.Lineage.Searched)
		}
		if strings.Contains(text, "kb-d") {
			t.Fatalf("the children of a partially read KB are named: %s", text)
		}
		var raw struct {
			Results []map[string]json.RawMessage `json:"results"`
		}
		_ = json.Unmarshal([]byte(text), &raw)
		for _, r := range raw.Results {
			var name string
			_ = json.Unmarshal(r["kb"], &name)
			if _, has := r["score"]; has == (name == "kb-b") {
				t.Fatalf("hit of %s: score present = %v: %s", name, has, text)
			}
		}
	})
}

// AC-subtree-search-16
func TestSearchSubtreeOutOfScope(t *testing.T) {
	lsBackends(t, func(t *testing.T, mk func(*testing.T) Deps) {
		pages := stWith(map[string][]lsPage{"kb-b": {{"ops/b-one", "quokka wombat beta"}}})
		f := newSTRig(t, mk, stRigOpts{pages: pages})
		routed := func(ctx context.Context) context.Context { return withRoutedSet(ctx, []string{"kb-a", "kb-b", "kb-c"}) }
		a := lsDecode(t, lsText(t, stSearch(t, f, routed(lineageAdmin()), `{"query":"quokka","subtree":true}`)))
		if len(a.Lineage.Searched) != 3 || len(a.Lineage.OutOfScope) != 1 || a.Lineage.OutOfScope[0].KB != "kb-d" {
			t.Fatalf("lineage = %+v", a.Lineage)
		}
		for _, h := range a.Results {
			if h.KB == "kb-d" {
				t.Fatalf("kb-d searched outside the routed set: %+v", a.Results)
			}
		}
		generic := a.Lineage.OutOfScope[0].Hint
		if generic == "" || strings.Contains(generic, "`cartographer") {
			t.Fatalf("generic hint = %q", generic)
		}
		op := lsDecode(t, lsText(t, stSearch(t, f, withOperator(routed(lineageAdmin())), `{"query":"quokka","subtree":true}`)))
		if h := op.Lineage.OutOfScope[0].Hint; !strings.Contains(h, "cartographer client bind") {
			t.Fatalf("operator hint = %q", h)
		}
		// No grant on kb-d: the bytes of a tree that never had it.
		noD := principal(rd("kb-a"), rd("kb-b"), rd("kb-c"))
		with := lsText(t, stSearch(t, f, routed(noD), `{"query":"quokka","subtree":true}`))
		bare := newSTRig(t, mk, stRigOpts{pages: pages})
		if err := os.Remove(filepath.Join(bare.byName["kb-d"].DataRoot(), "ops", "d-one.md")); err != nil {
			t.Fatal(err)
		}
		without := lsText(t, stSearch(t, bare, routed(noD), `{"query":"quokka","subtree":true}`))
		if with != without {
			t.Fatalf("a KB with no grant shows:\n%s\n%s", with, without)
		}
		if strings.Contains(with, "kb-d") {
			t.Fatalf("kb-d named to a caller with no grant: %s", with)
		}
	})
}

// AC-subtree-search-17
func TestSearchSubtreeSideEffects(t *testing.T) {
	lsBackends(t, func(t *testing.T, mk func(*testing.T) Deps) {
		f := newSTRig(t, mk, stRigOpts{pages: stWith(map[string][]lsPage{"kb-b": {{"ops/b-one", "quokka wombat beta"}}})})
		a, b, c, d := f.byName["kb-a"], f.byName["kb-b"], f.byName["kb-c"], f.byName["kb-d"]
		missed := func(k *kb.KB) bool { _, err := os.Stat(searchStateFor(k).misses.path); return err == nil }
		surfaced := func(k *kb.KB, id string) bool { _, ok := searchStateFor(k).reads.lastSurfacedTime(id); return ok }
		due := d.SyncInDue()

		tr := stSearch(t, f, lineageAdmin(), `{"query":"quokka wombat","subtree":true,"limit":1}`)
		res := lsDecode(t, lsText(t, tr))
		if res.Count != 1 || res.Results[0].KB != "kb-a" {
			t.Fatalf("results = %+v", res.Results)
		}
		if !surfaced(a, res.Results[0].ID) || surfaced(b, "ops/b-one") || surfaced(c, "ops/c-one") || surfaced(d, "ops/d-one") {
			t.Error("surfaced stamps are not those of the kept hit alone")
		}
		got := tr.AuditResources["lineage"]
		for _, n := range []string{"kb-b", "kb-c", "kb-d"} {
			if !strings.Contains(got, n) {
				t.Errorf("audit resources = %v lack %s", tr.AuditResources, n)
			}
		}
		if strings.Contains(got, "kb-a") {
			t.Errorf("audit resources name the named KB: %v", tr.AuditResources)
		}
		waitReadRefresh(d)
		if due && d.SyncInDue() && !d.ReadFetchBackingOff() {
			t.Error("a descendant that was due started no read refresh")
		}

		// A hit in a descendant is stamped in that descendant.
		stSearch(t, f, lineageAdmin(), `{"query":"marsupial","subtree":true}`)
		if !surfaced(c, "ops/c-one") && !surfaced(c, "ops/c-two") {
			t.Error("a descendant's kept hit is not stamped in its own KB")
		}

		// A miss: the named KB only.
		stSearch(t, f, lineageAdmin(), `{"query":"nothing-matches-xyzzy","subtree":true}`)
		if !missed(a) || missed(b) || missed(c) || missed(d) {
			t.Errorf("misses: a=%v b=%v c=%v d=%v", missed(a), missed(b), missed(c), missed(d))
		}
	})
	// A caller who reads a descendant in part records none: empty may mean hidden.
	lsBackends(t, func(t *testing.T, mk func(*testing.T) Deps) {
		f := newSTRig(t, mk, stRigOpts{pages: stCommon})
		caller := principal(rd("kb-a"), rd("kb-b"), oneMap("kb-c"), rd("kb-d"))
		stSearch(t, f, caller, `{"query":"nothing-matches-xyzzy","subtree":true}`)
		if _, err := os.Stat(searchStateFor(f.byName["kb-a"]).misses.path); err == nil {
			t.Error("a miss was recorded over a partially read descendant")
		}
	})
	// A partial reader of the named KB records none.
	lsBackends(t, func(t *testing.T, mk func(*testing.T) Deps) {
		f := newSTRig(t, mk, stRigOpts{pages: stCommon})
		stSearch(t, f, principal(oneMap("kb-a")), `{"query":"nothing-matches-xyzzy","subtree":true}`)
		if _, err := os.Stat(searchStateFor(f.byName["kb-a"]).misses.path); err == nil {
			t.Error("a partial reader recorded a miss")
		}
	})
}

// AC-subtree-search-18
func TestSearchSubtreeCombinedWithLineage(t *testing.T) {
	// kb-a contains kb-b and kb-c and depends on kb-c, so kb-c is both an
	// ancestor and a descendant; kb-a also depends on kb-z and contains kb-y.
	pages := map[string][]lsPage{
		"kb-a": {{"ops/a-one", "quokka wombat notes"}},
		"kb-b": {{"ops/b-one", "quokka wombat beta"}},
		"kb-c": {{"ops/c-one", "quokka wombat gamma"}},
		"kb-y": {{"ops/y-one", "quokka wombat onlyiny"}, {"ops/y-two", "quokka onlyiny onlyiny"}},
		"kb-z": {{"ops/z-one", "quokka wombat onlyinz"}, {"ops/z-two", "quokka onlyinz onlyinz"}},
	}
	lsBackends(t, func(t *testing.T, mk func(*testing.T) Deps) {
		build := func(names []string, contains, deps map[string][]string) *relFixture {
			f := newTreeFixtureWith(t, func() Deps { return mk(t) }, names, contains, deps)
			fillPages(t, f, pages)
			return f
		}
		full := build([]string{"kb-a", "kb-b", "kb-c", "kb-y", "kb-z"},
			map[string][]string{"kb-a": {"kb-b", "kb-c", "kb-y"}}, map[string][]string{"kb-a": {"kb-c", "kb-z"}})
		bare := build([]string{"kb-a", "kb-b", "kb-c"},
			map[string][]string{"kb-a": {"kb-b", "kb-c"}}, map[string][]string{"kb-a": {"kb-c"}})
		both := `{"query":"quokka wombat","lineage":true,"subtree":true}`
		// The caller has no grant on kb-y and kb-z: one an unreadable ancestor, one an unreadable child.
		caller := principal(rd("kb-a"), rd("kb-b"), rd("kb-c"))
		x, y := lsText(t, stSearch(t, full, caller, both)), lsText(t, stSearch(t, bare, caller, both))
		if x != y {
			t.Fatalf("an unreadable KB changes the answer:\n%s\n%s", x, y)
		}
		a := stDecode(t, x)
		if want := []string{"kb-a", "kb-c", "kb-b"}; !reflect.DeepEqual(a.Lineage.Searched, want) {
			t.Fatalf("searched = %v", a.Lineage.Searched)
		}
		n := 0
		for _, h := range a.Results {
			if h.KB == "kb-c" {
				n++
			}
		}
		if n != 1 || a.Count != 3 {
			t.Fatalf("kb-c searched more than once: %s", x)
		}
		if want := []string{"kb-c", "kb-b"}; !reflect.DeepEqual(a.Subtree, want) {
			t.Fatalf("subtree = %v: a KB that is also an ancestor is still a descendant", a.Subtree)
		}
		// Admin sees all five: the ancestors (kb-c, kb-z) before the children at distance 1.
		adm := stDecode(t, lsText(t, stSearch(t, full, lineageAdmin(), both)))
		if want := []string{"kb-a", "kb-c", "kb-z", "kb-b", "kb-y"}; !reflect.DeepEqual(adm.Lineage.Searched, want) {
			t.Fatalf("admin searched = %v", adm.Lineage.Searched)
		}
		if want := []string{"kb-c", "kb-b", "kb-y"}; !reflect.DeepEqual(adm.Subtree, want) {
			t.Fatalf("admin subtree = %v", adm.Subtree)
		}
	})
}

// AC-subtree-search-19
func TestSearchSubtreeCapAndTruncation(t *testing.T) {
	const kids = lineageSearchMaxKBs + 4
	names := []string{"kb-a"}
	var children []string
	pages := map[string][]lsPage{"kb-a": {{"ops/a-one", "quokka wombat"}}}
	for i := 0; i < kids; i++ {
		n := fmt.Sprintf("kb-c%02d", i)
		names = append(names, n)
		children = append(children, n)
		pages[n] = []lsPage{{"ops/" + n + "-one", "quokka wombat"}}
	}
	mk := func() Deps { return Deps{} }
	build := func(names []string, declared []string) *relFixture {
		f := newTreeFixtureWith(t, mk, names, map[string][]string{"kb-a": declared}, nil)
		fillPages(t, f, pages)
		return f
	}
	f := build(names, children)
	a := stDecode(t, lsText(t, stSearch(t, f, lineageAdmin(), `{"query":"quokka","subtree":true,"limit":50}`)))
	if want := append([]string{"kb-a"}, children[:lineageSearchMaxKBs-1]...); !reflect.DeepEqual(a.Lineage.Searched, want) || !a.Lineage.Truncated {
		t.Fatalf("searched = %v truncated = %v", a.Lineage.Searched, a.Lineage.Truncated)
	}
	if !strings.Contains(a.Note, "farthest") {
		t.Fatalf("note = %q", a.Note)
	}
	// A caller who reads only some children: nothing tells that others exist.
	some := children[:5]
	grants := []auth.Permission{rd("kb-a")}
	for _, n := range some {
		grants = append(grants, rd(n))
	}
	caller := principal(grants...)
	seen := lsText(t, stSearch(t, f, caller, `{"query":"quokka","subtree":true,"limit":50}`))
	alone := lsText(t, stSearch(t, build(append([]string{"kb-a"}, some...), some), caller, `{"query":"quokka","subtree":true,"limit":50}`))
	if seen != alone {
		t.Fatalf("the cap reveals unreadable KBs:\n%s\n%s", seen, alone)
	}
	if got := stDecode(t, seen); got.Lineage.Truncated || got.Count != 6 {
		t.Fatalf("answer = %s", seen)
	}
}

// AC-subtree-search-20
func TestSearchSubtreeUnavailableAndRefusals(t *testing.T) {
	lsBackends(t, func(t *testing.T, mk func(*testing.T) Deps) {
		f := newSTRig(t, mk, stRigOpts{pages: stCommon})
		relGit(t, f.byName["kb-a"], "update-ref", "-d", "refs/remotes/origin/HEAD")
		a := stDecode(t, lsText(t, stSearch(t, f, lineageAdmin(), `{"query":"quokka","subtree":true}`)))
		if !a.Lineage.Unavailable || a.Count == 0 || !strings.Contains(a.Note, "could not be read") || len(a.Lineage.Searched) != 1 || a.Subtree == nil {
			t.Fatalf("unreadable declaration: %+v", a)
		}
		g := newSTRig(t, mk, stRigOpts{pages: stCommon})
		tr := stSearch(t, g, lineageAdmin(), `{"query":"quokka","subtree":true,"scope":"ops"}`)
		if !tr.IsError || !strings.Contains(tr.Content[0].Text, "scope") || !strings.Contains(tr.Content[0].Text, "subtree") {
			t.Fatalf("scope with subtree: %+v", tr)
		}
		k := kbtest.New(t)
		k.AuthName = "solo"
		s := New("test")
		RegisterKBTools(s, k, mk(t))
		writeKBFile(t, k, "ops/solo.md", "---\ntype: Note\n---\nquokka\n")
		text := lsText(t, s.callTool(lineageAdmin(), "search", json.RawMessage(`{"query":"quokka","subtree":true}`)))
		solo := stDecode(t, text)
		if len(solo.Lineage.Searched) != 1 || solo.Lineage.Searched[0] != "solo" || solo.Lineage.Unavailable || !strings.Contains(text, `"subtree":[]`) {
			t.Fatalf("no mounts: %s", text)
		}
	})
}

// AC-subtree-search-21
func TestSearchSubtreeCancelled(t *testing.T) {
	f := newSTRig(t, func(*testing.T) Deps { return Deps{} }, stRigOpts{pages: stCommon})
	ctx, cancel := context.WithCancel(lineageAdmin())
	defer cancel()
	plan, err := subtreeFor(ctx, f.byName["kb-a"])
	if err != nil || len(plan.Searched) != 4 {
		t.Fatalf("plan = %+v, %v", plan, err)
	}
	var passes []string
	onPass := func(name string) {
		passes = append(passes, name)
		cancel() // cancelled while the first pass runs
	}
	if _, err := searchLineage(ctx, f.byName["kb-a"], plan, searchQuery{Query: "quokka", Limit: 20, Subtree: true, onPass: onPass}); err == nil {
		t.Fatal("a cancelled subtree search answered")
	}
	if !reflect.DeepEqual(passes, []string{"kb-a"}) {
		t.Fatalf("passes started = %v", passes)
	}
}

// AC-subtree-search-22
func TestSearchSubtreeAnswerBudget(t *testing.T) {
	f := newTreeFixture(t, []string{"kb-a", "kb-b", "kb-c"}, map[string][]string{"kb-a": {"kb-b"}, "kb-b": {"kb-c"}}, nil)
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
	total := 0
	queries := []string{"runbook", "incident", "backup", "service platform", "nightly job fails", "alerts owner", "maintenance window", "certificate checklist", "edge-proxy"}
	for _, q := range queries {
		b, _ := json.Marshal(map[string]any{"query": q, "subtree": true})
		text := lsText(t, stSearch(t, f, lineageAdmin(), string(b)))
		if a := lsDecode(t, text); a.Count > searchDefaultLimit {
			t.Errorf("%s: %d hits over the default limit", q, a.Count)
		}
		total += len(text)
	}
	if avg := total / len(queries); avg > searchMergedBudgetBytes {
		t.Errorf("a default subtree answer of 3 KBs averages %d bytes, budget %d", avg, searchMergedBudgetBytes)
	} else {
		t.Logf("default subtree answer: %d bytes on average (budget %d)", avg, searchMergedBudgetBytes)
	}
}

// The wire shape of a subtree answer, byte for byte.
func TestSearchSubtreeGolden(t *testing.T) {
	f := newSTRig(t, func(*testing.T) Deps { return Deps{} }, stRigOpts{pages: stWith(map[string][]lsPage{"kb-b": {{"ops/b-one", "quokka wombat beta"}}})})
	dir := filepath.Join("testdata", "results")
	root := f.byName["kb-a"].DataRoot()
	checkGolden(t, dir, "search-subtree", stSearch(t, f, lineageAdmin(), `{"query":"quokka wombat","subtree":true,"limit":5,"related":0}`), root)
	scoped := withRoutedSet(lineageAdmin(), []string{"kb-a", "kb-b", "kb-c"})
	checkGolden(t, dir, "search-subtree-out-of-scope", stSearch(t, f, scoped, `{"query":"quokka wombat","subtree":true,"limit":5,"related":0}`), root)
}

// BenchmarkSubtreeSearch records the cost of one subtree search over a tree of
// one to five levels with a node of many children (a manual measure, not a
// pass/fail criterion).
func BenchmarkSubtreeSearch(b *testing.B) {
	for levels := 1; levels <= 5; levels++ {
		b.Run(strconv.Itoa(levels), func(b *testing.B) {
			names := []string{"kb-0"}
			contains := map[string][]string{}
			parents := []string{"kb-0"}
			for l := 1; l <= levels; l++ {
				var next []string
				for _, p := range parents {
					for c := 0; c < 3; c++ {
						n := fmt.Sprintf("kb-%d-%s-%d", l, strings.TrimPrefix(p, "kb-"), c)
						contains[p] = append(contains[p], n)
						names = append(names, n)
						next = append(next, n)
					}
				}
				parents = next[:min(len(next), 3)] // a node with many children per level, a bounded tree
			}
			f := newTreeFixtureWith(b, func() Deps { return Deps{} }, names, contains, nil)
			for _, n := range names {
				writeKBFile(b, f.byName[n], "ops/p.md", "---\ntype: Note\n---\nquokka wombat "+n+"\n")
			}
			ctx := lineageAdmin()
			args := json.RawMessage(`{"query":"quokka","subtree":true}`)
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if tr := f.srv["kb-0"].callTool(ctx, "search", args); tr.IsError {
					b.Fatalf("%+v", tr.Content)
				}
			}
		})
	}
}
