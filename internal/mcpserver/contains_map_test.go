package mcpserver

import (
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// kbMapContainsFixture is kbMapFixture with the `contains` of each KB of
// groups committed on its default branch.
func kbMapContainsFixture(t *testing.T, names []string, groups map[string][]string) (http.Handler, *relFixture) {
	t.Helper()
	h, f := kbMapFixture(t, names, kbMapDeps)
	for name, to := range groups {
		f.commitContains(t, name, to...)
	}
	kbMapPages(t, f)
	return h, f
}

var kbMapGroups = map[string][]string{
	"kb-a": {"kb-b", "core-kb", "kb-hidden", "not-mounted-kb"},
	"kb-b": {"core-kb"},
}

// AC-kb-contains-9
func TestKBMapContainsPairs(t *testing.T) {
	t.Parallel()
	h, _ := kbMapContainsFixture(t, []string{"kb-a", "kb-b", "core-kb", "kb-hidden"}, kbMapGroups)
	m, _ := kbMapGet(t, h, "noHidden")
	want := []uiKBMapContains{{"kb-a", "core-kb"}, {"kb-a", "kb-b"}, {"kb-b", "core-kb"}}
	if !slices.Equal(m.Contains, want) {
		t.Errorf("contains = %v, want %v (a KB under two parents has two edges; never the unreadable or unmounted ones)", m.Contains, want)
	}
	// The dependency edges and layers are what they were.
	wantRel := []uiKBMapRelation{{"kb-a", "core-kb"}, {"kb-b", "core-kb"}, {"kb-b", "kb-a"}}
	if !slices.Equal(m.Relations, wantRel) {
		t.Errorf("relations = %v, want %v", m.Relations, wantRel)
	}
	for _, n := range m.Nodes {
		if want := map[string]int{"core-kb": 0, "kb-a": 1, "kb-b": 2}[n.Name]; n.Layer != want {
			t.Errorf("%s: layer %d, want %d", n.Name, n.Layer, want)
		}
	}
	admin, _ := kbMapGet(t, h, "admin")
	if !slices.Contains(admin.Contains, uiKBMapContains{"kb-a", "kb-hidden"}) {
		t.Errorf("the admin does not see the pair to kb-hidden: %v", admin.Contains)
	}
	// Never null, with or without a declaration.
	h0, _ := kbMapFixture(t, []string{"kb-a", "kb-b", "core-kb"}, kbMapDeps)
	if _, raw := kbMapGet(t, h0, "admin"); !strings.Contains(raw, `"contains":[]`) {
		t.Errorf("no contains must be an empty array: %s", raw)
	}
}

// A cycle is no business of the map: it appears as edges.
func TestKBMapContainsCycleAppearsAsEdges(t *testing.T) {
	t.Parallel()
	h, _ := kbMapContainsFixture(t, []string{"kb-a", "kb-b", "core-kb"}, map[string][]string{"kb-a": {"kb-b"}, "kb-b": {"kb-a"}})
	m, _ := kbMapGet(t, h, "noHidden")
	if want := []uiKBMapContains{{"kb-a", "kb-b"}, {"kb-b", "kb-a"}}; !slices.Equal(m.Contains, want) {
		t.Errorf("contains = %v, want %v", m.Contains, want)
	}
}

// AC-kb-contains-10: the /kb-map and the parent's /kbs row are byte-identical
// whether the unreadable contained KB is mounted or not.
func TestKBMapContainsUnreadableEqualsAbsent(t *testing.T) {
	t.Parallel()
	with, fw := kbMapContainsFixture(t, []string{"kb-a", "kb-b", "core-kb", "kb-hidden"}, kbMapGroups)
	without, fo := kbMapContainsFixture(t, []string{"kb-a", "kb-b", "core-kb"}, kbMapGroups)
	for _, tok := range []string{"noHidden", "bScoped", "aScoped", "aOnly", "nobody"} {
		_, x := kbMapGet(t, with, tok)
		_, y := kbMapGet(t, without, tok)
		if x != y {
			t.Errorf("%s: kb-hidden mounted changes the /kb-map answer", tok)
		}
	}
	// The same for the parent's /kbs row, for a caller who reads kb-a whole
	// but not kb-hidden.
	ctx := readsOnly("kb-a", "kb-b", "core-kb")
	x, y := fw.kbListRows(t, ctx)["kb-a"], fo.kbListRows(t, ctx)["kb-a"]
	if len(x) == 0 || string(x) != string(y) {
		t.Errorf("kb-hidden mounted changes the /kbs row of its parent:\n%s\n%s", x, y)
	}
	if v, ok := rowField(t, x, "contains"); !ok || !strings.Contains(string(v), `"reason":"not_mounted"`) {
		t.Errorf("the row carries no contains view with the not_mounted reason: %s", v)
	}
}

// AC-kb-contains-10: a caller who reads kb-b only in part gets no edge from it
// and no flag, the same bytes as when kb-b contains nothing.
func TestKBMapContainsPartialReaderSeesNoEdge(t *testing.T) {
	t.Parallel()
	h, _ := kbMapContainsFixture(t, []string{"kb-a", "kb-b", "core-kb", "kb-hidden"}, kbMapGroups)
	h2, _ := kbMapContainsFixture(t, []string{"kb-a", "kb-b", "core-kb", "kb-hidden"}, map[string][]string{"kb-a": kbMapGroups["kb-a"]})
	m, partial := kbMapGet(t, h, "bScoped")
	_, none := kbMapGet(t, h2, "bScoped")
	if partial != none {
		t.Errorf("a partial reader sees kb-b's declarations:\n%s\n%s", partial, none)
	}
	for _, p := range m.Contains {
		if p.From == "kb-b" {
			t.Errorf("contains edge from a partially read KB: %v", p)
		}
	}
	for _, n := range m.Nodes {
		if n.RelationsUnavailable {
			t.Errorf("flag on %s", n.Name)
		}
	}
}

// AC-kb-contains-11: a failed read is the flag and the reason, on the map and on
// the /kbs row, never an empty list.
func TestContainsUnavailableOnMapAndRow(t *testing.T) {
	t.Parallel()
	h, f := kbMapContainsFixture(t, []string{"kb-a", "kb-b", "core-kb"}, map[string][]string{"kb-b": {"core-kb"}})
	f.byName["core-kb"].NormalizedOrigin()
	if err := os.RemoveAll(filepath.Join(f.byName["core-kb"].Root, ".git")); err != nil {
		t.Fatal(err)
	}
	m, _ := kbMapGet(t, h, "noHidden")
	if len(m.Contains) != 0 {
		t.Errorf("contains = %v, want none", m.Contains)
	}
	for _, n := range m.Nodes {
		if n.Name == "kb-b" && (!n.RelationsUnavailable || n.RelationsUnavailableReason != relationsReasonReadFailed) {
			t.Errorf("kb-b: flag %v reason %q", n.RelationsUnavailable, n.RelationsUnavailableReason)
		}
	}
	rows := f.kbListRows(t, adminCtx)
	if v, ok := rowField(t, rows["kb-b"], "relations_unavailable"); !ok || string(v) != "true" {
		t.Errorf("kb-b row flag = %s (present %v)", v, ok)
	}
	if v, ok := rowField(t, rows["kb-b"], "contains"); ok {
		t.Errorf("kb-b row carries contains = %s after a failed read", v)
	}
}

// AC-kb-contains-12
func TestKBListContains(t *testing.T) {
	t.Parallel()
	f := newRelFixture(t, []string{"client-kb-1", "core-kb", "lone-kb"}, nil)
	f.commitContains(t, "client-kb-1", "core-kb", "gone-kb")
	rows := f.kbListRows(t, adminCtx)
	v, ok := rowField(t, rows["client-kb-1"], "contains")
	if !ok || !strings.Contains(string(v), `"resolved":["core-kb"]`) || !strings.Contains(string(v), `"reason":"not_mounted"`) || !strings.Contains(string(v), `"declared":[`) {
		t.Errorf("client-kb-1 contains = %s (present %v)", v, ok)
	}
	for _, n := range []string{"core-kb", "lone-kb"} {
		if v, ok := rowField(t, rows[n], "contains"); ok {
			t.Errorf("%s carries contains = %s although it declares none", n, v)
		}
	}
	// A caller who reads the KB in part gets no view.
	partial := f.kbListRows(t, readsOnly("lone-kb"))
	if _, ok := partial["client-kb-1"]; ok {
		if _, has := rowField(t, partial["client-kb-1"], "contains"); has {
			t.Error("a caller without the KB gets its contains")
		}
	}
}
