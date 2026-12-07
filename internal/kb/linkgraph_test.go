package kb

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/okf"
)

func TestLinkGraphProjectsTheVisibleConcepts(t *testing.T) {
	t.Parallel()
	f := newGraphFixture(t)
	calls := map[string]int{}
	include := func(id string) bool {
		calls[id]++
		return !strings.HasPrefix(id, "notes/")
	}
	lg, err := f.k.LinkGraph(include)
	if err != nil {
		t.Fatal(err)
	}
	want := []okf.ConceptID{"infra/cluster", "infra/dns", "infra/gateway"}
	if !reflect.DeepEqual(lg.IDs, want) {
		t.Fatalf("ids = %v, want %v", lg.IDs, want)
	}
	for id, n := range calls {
		if n != 1 {
			t.Errorf("include(%s) called %d times", id, n)
		}
	}
	idx := func(id okf.ConceptID) int { return lg.Index[id] }
	// gateway → dns, cluster (missing.md dropped); dns → gateway (the
	// extensionless diagram is no concept); cluster → itself (dropped) and
	// notes/log-review (excluded).
	if got := lg.Graph.Out[idx("infra/gateway")]; !reflect.DeepEqual(got, []int{idx("infra/cluster"), idx("infra/dns")}) {
		t.Errorf("gateway out = %v", got)
	}
	if got := lg.Graph.Out[idx("infra/cluster")]; len(got) != 0 {
		t.Errorf("cluster out = %v, want none (self and excluded targets dropped)", got)
	}
	if got := lg.Graph.In[idx("infra/gateway")]; !reflect.DeepEqual(got, []int{idx("infra/dns")}) {
		t.Errorf("gateway in = %v", got)
	}
	fa := lg.Facets[idx("infra/gateway")]
	if fa.Bytes <= 0 {
		t.Errorf("facets bytes = %d, want the file size", fa.Bytes)
	}
	fa.Bytes = 0
	if !reflect.DeepEqual(fa, NodeFacets{Title: "Gateway", Type: "Service", Status: "active", Collection: "infra"}) {
		t.Errorf("facets = %+v", fa)
	}

	all, err := f.k.LinkGraph(nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(all.IDs) != 5 {
		t.Fatalf("nil include: %v", all.IDs)
	}
}

// The whole-KB percentiles are cached per view generation and follow the
// files (D251); a narrowed include is computed on its own graph.
func TestPageRankPercentiles(t *testing.T) {
	t.Parallel()
	k := snapshotKB(t)
	pct, err := k.PageRankPercentiles(nil)
	if err != nil {
		t.Fatal(err)
	}
	if pct["infra/orphan"] != 0 {
		t.Errorf("a concept nothing links to must be at 0, got %v", pct["infra/orphan"])
	}
	if pct["infra/a"] != 1 {
		t.Errorf("the top concept must be at 1, got %v", pct["infra/a"])
	}
	again, _ := k.PageRankPercentiles(nil)
	if fmt.Sprintf("%p", again) != fmt.Sprintf("%p", pct) {
		t.Error("the whole-KB result is not reused within one generation")
	}
	// Three pages now point at the orphan: it leaves the minimum.
	for _, n := range []string{"x", "y", "z"} {
		if err := os.WriteFile(filepath.Join(k.DataRoot(), "notes", n+".md"), []byte("---\ntype: Note\n---\n[o](../infra/orphan.md)\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	after, _ := k.PageRankPercentiles(nil)
	if after["infra/orphan"] == 0 {
		t.Error("percentiles did not follow the files")
	}
	narrowed, _ := k.PageRankPercentiles(func(id string) bool { return id != "infra/a" })
	if _, ok := narrowed["infra/a"]; ok {
		t.Error("a hidden concept has a percentile")
	}
}

// A link line six concepts share is a template's boilerplate: its edges weigh
// 1/6, a page's own links weigh 1, and a narrowed include counts only what it
// sees (D317).
func TestLinkGraphEdgeWeights(t *testing.T) {
	t.Parallel()
	f := &graphFixture{t: t, k: mustInitKB(t)}
	f.write("svc/_map.md", "---\ntype: Map\ntitle: Services\n---\n# Services\n")
	f.write("svc/monitoring.md", "---\ntype: Entity\ntitle: Monitoring\n---\nDashboards.\n")
	f.write("svc/peer.md", "---\ntype: Entity\ntitle: Peer\n---\nA peer.\n")
	for i := 0; i < 6; i++ {
		body := "See [monitoring](monitoring.md) for dashboards.\n"
		if i == 0 {
			body += "Talks to [peer](peer.md).\n"
		}
		f.write(fmt.Sprintf("svc/s%d.md", i), "---\ntype: Entity\n---\n"+body)
	}
	weight := func(lg *LinkGraph, from, to okf.ConceptID) float64 {
		t.Helper()
		u, v := lg.Index[from], lg.Index[to]
		for k, j := range lg.Graph.Out[u] {
			if j == v {
				return lg.EdgeWeights()[u][k]
			}
		}
		t.Fatalf("no edge %s → %s", from, to)
		return 0
	}
	lg, err := f.k.LinkGraph(nil)
	if err != nil {
		t.Fatal(err)
	}
	if w := weight(lg, "svc/s0", "svc/monitoring"); w != 1.0/6 {
		t.Errorf("boilerplate edge weight = %v, want 1/6", w)
	}
	if w := weight(lg, "svc/s0", "svc/peer"); w != 1 {
		t.Errorf("own edge weight = %v, want 1", w)
	}
	// Two of the six hidden: four carriers stay under the threshold.
	narrowed, err := f.k.LinkGraph(func(id string) bool { return id != "svc/s4" && id != "svc/s5" })
	if err != nil {
		t.Fatal(err)
	}
	if w := weight(narrowed, "svc/s0", "svc/monitoring"); w != 1 {
		t.Errorf("narrowed boilerplate weight = %v, want 1 (hidden carriers not counted)", w)
	}
}

func TestLinkGraphOfLastViewDoesNotValidateAgain(t *testing.T) {
	t.Parallel()
	f := newGraphFixture(t)
	if _, ok := f.k.LinkGraphOfLastView(nil); ok {
		t.Fatal("a view was offered before anything validated")
	}
	want, err := f.k.LinkGraph(nil)
	if err != nil {
		t.Fatal(err)
	}
	before, reads := f.k.GraphValidations(), f.k.GraphFileReads()
	got, ok := f.k.LinkGraphOfLastView(func(id string) bool { return !strings.HasPrefix(id, "notes/") })
	if !ok {
		t.Fatal("no view after a validation")
	}
	if f.k.GraphValidations() != before || f.k.GraphFileReads() != reads {
		t.Errorf("the last-view read validated: %d→%d validations", before, f.k.GraphValidations())
	}
	if !reflect.DeepEqual(got.IDs, []okf.ConceptID{"infra/cluster", "infra/dns", "infra/gateway"}) {
		t.Errorf("projection ignored include: %v", got.IDs)
	}
	all, _ := f.k.LinkGraphOfLastView(nil)
	if !reflect.DeepEqual(all.IDs, want.IDs) || !reflect.DeepEqual(all.Graph, want.Graph) {
		t.Error("the last view is not the graph LinkGraph returned")
	}
}

func TestLinkGraphOfLastViewIsNotOfferedAfterAFailedValidation(t *testing.T) {
	t.Parallel()
	f := newGraphFixture(t)
	if _, err := f.k.LinkGraph(nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.k.LinkGraphOfLastView(nil); !ok {
		t.Fatal("no view after a validation")
	}

	// The walk fails when the data root cannot be listed: the cache keeps its
	// older snapshot, which still names the concepts that vanished with it.
	moved := f.k.DataRoot() + ".moved"
	if err := os.Rename(f.k.DataRoot(), moved); err != nil {
		t.Fatal(err)
	}
	if _, err := f.k.LinkGraph(nil); err == nil {
		t.Fatal("a validation of a missing data root succeeded")
	}
	if lg, ok := f.k.LinkGraphOfLastView(nil); ok {
		t.Fatalf("the snapshot of a failed validation was offered: %v", lg.IDs)
	}

	if err := os.Rename(moved, f.k.DataRoot()); err != nil {
		t.Fatal(err)
	}
	if _, err := f.k.LinkGraph(nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.k.LinkGraphOfLastView(nil); !ok {
		t.Error("the view is not offered again once a validation succeeded")
	}
}

// The projection of the whole view is built once per view and shared, a
// narrowed one is built per call, and the edge weights are computed on demand.
func TestLinkGraphWholeProjectionIsMemoised(t *testing.T) {
	t.Parallel()
	f := &graphFixture{t: t, k: mustInitKB(t)}
	f.write("svc/a.md", "---\ntype: Entity\ntitle: A\n---\nSee [b](b.md).\n")
	f.write("svc/b.md", "---\ntype: Entity\ntitle: B\n---\nB.\n")
	one, err := f.k.LinkGraph(nil)
	if err != nil {
		t.Fatal(err)
	}
	two, err := f.k.LinkGraph(nil)
	if err != nil {
		t.Fatal(err)
	}
	if one != two {
		t.Error("two whole projections of one view were built twice")
	}
	narrow, err := f.k.LinkGraph(func(id string) bool { return id == "svc/a" })
	if err != nil {
		t.Fatal(err)
	}
	if narrow == one || len(narrow.IDs) != 1 {
		t.Errorf("a narrowed projection must be its own: %v", narrow.IDs)
	}
	f.write("svc/c.md", "---\ntype: Entity\ntitle: C\n---\nC.\n")
	three, err := f.k.LinkGraph(nil)
	if err != nil {
		t.Fatal(err)
	}
	if three == one || len(three.IDs) != 3 {
		t.Errorf("a changed KB must project anew: %v", three.IDs)
	}
	if w := three.EdgeWeights(); len(w) != 3 {
		t.Errorf("EdgeWeights rows = %d, want 3", len(w))
	}
}
