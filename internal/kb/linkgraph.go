package kb

import (
	"sort"
	"strings"
	"sync"

	"github.com/BeppeTemp/cartographer/internal/graphalgo"
	"github.com/BeppeTemp/cartographer/internal/okf"
)

// NodeFacets are the facts about a concept the graph tools report beside it.
type NodeFacets struct {
	Title        string
	Type         string
	Status       string
	SupersededBy string
	Collection   string
	// Placeholders are the concept's cited placeholder keys
	// (ConceptFacets.Placeholders, D262). Shared with the cache: read-only.
	Placeholders []string
	// Provenance are the concept's `provenance` entries
	// (ConceptFacets.Provenance). Shared with the cache: read-only.
	Provenance []string
	// Bytes is the concept file's size (D301), from its stat signature.
	Bytes int64
}

// IsRetired is the status vocabulary's "no longer current" (docs/data-plane.md):
// deprecated, superseded (what supersede writes) or archived (D322: closed,
// harvested, kept for reading). disputed is not retired. The one predicate lint
// and the graph tools share, so a new terminal state cannot be missed in one.
func IsRetired(status string) bool {
	return status == "deprecated" || status == "superseded" || status == StatusArchived
}

// StatusArchived is the reserved status of a closed journal entry whose
// durable facts have been harvested into live pages (D322).
const StatusArchived = "archived"

// LinkGraph is the int-indexed projection of the link graph that the
// algorithms in internal/graphalgo run on (D242): only existing concepts a
// caller's include predicate accepts, links to anything else dropped, no
// self-links, no duplicates.
type LinkGraph struct {
	// IDs are the nodes in ascending order; a node's index is its position.
	IDs    []okf.ConceptID
	Index  map[okf.ConceptID]int
	Facets []NodeFacets
	Graph  *graphalgo.Graph
	// weights is EdgeWeights, computed on its first call: only the community
	// detection of the Atlas reads it, and a search's related block or a
	// graph tool would pay for it on every call otherwise.
	weights     [][]float64
	weightsOnce sync.Once
	view        *graphView
	// Links is the unprojected graph of the same view — every concept, links
	// to missing targets and self-links kept — so a caller needing both reads
	// the files once.
	Links Links
}

// EdgeWeights is parallel to Graph.Out: EdgeWeights()[u][k] weighs the edge
// u → Graph.Out[u][k] (D317). An edge written by a line that at least
// boilerplateThreshold of the projected concepts carry — a template's
// boilerplate — weighs 1/N; every other edge weighs 1.
func (lg *LinkGraph) EdgeWeights() [][]float64 {
	lg.weightsOnce.Do(func() {
		view, ids, g := lg.view, lg.IDs, lg.Graph
		// Counted over the projected concepts only: a count that included hidden
		// ones would disclose them through the communities (D226).
		counts := linkLineCounts(ids, func(id okf.ConceptID) map[okf.ConceptID][]string { return view.linkLines[id] })
		lg.weights = make([][]float64, len(ids))
		for i, id := range ids {
			lg.weights[i] = make([]float64, len(g.Out[i]))
			for k, j := range g.Out[i] {
				lg.weights[i][k] = linkEdgeWeight(view.linkLines[id][ids[j]], counts)
			}
		}
	})
	return lg.weights
}

// LinkGraph projects the current cached view (D241) onto the concepts include
// accepts (nil accepts all), in O(V+E). include is called at most once per
// concept.
//
// The projection is what makes the graph tools safe for a narrowed principal:
// hidden concepts are removed before anything is computed, so the answer is
// the one the same algorithm gives on a KB in which they do not exist.
// Filtering a result computed on the whole graph instead would leak them
// through scores, distances and paths.
func (kb *KB) LinkGraph(include func(id string) bool) (*LinkGraph, error) {
	view, err := kb.graphView()
	if err != nil {
		return nil, err
	}
	return linkGraphOf(view, include), nil
}

// LinkGraphOfLastView is LinkGraph over the view the most recent validation
// published, without validating again, and false when there is none to offer:
// nothing has validated yet, or the most recent validation failed, which leaves
// an older snapshot that can name concepts that are gone. Validating walks and
// stats every concept file, so it is the dominant cost of a graph read; a
// caller that has just paid it for the same request (search's centrality prior,
// D251) reads the snapshot it ranked on instead of paying twice. A caller that
// has not must use LinkGraph, which sees a change made since.
func (kb *KB) LinkGraphOfLastView(include func(id string) bool) (*LinkGraph, bool) {
	kb.graphMu.Lock()
	var view *graphView
	if kb.graph != nil && !kb.graph.stale {
		view = kb.graph.view
	}
	kb.graphMu.Unlock()
	if view == nil {
		return nil, false
	}
	return linkGraphOf(view, include), true
}

// linkGraphOf is LinkGraph over a view the caller already holds. The view is
// immutable, so the projection of the whole of it (include nil, what every
// admin and whole-KB caller asks for) is built once per view and shared:
// callers only read a LinkGraph.
func linkGraphOf(view *graphView, include func(id string) bool) *LinkGraph {
	if include != nil {
		return projectLinkGraph(view, include)
	}
	view.wholeOnce.Do(func() { view.whole = projectLinkGraph(view, nil) })
	return view.whole
}

func projectLinkGraph(view *graphView, include func(id string) bool) *LinkGraph {
	ids := make([]okf.ConceptID, 0, len(view.exists))
	for id := range view.exists {
		if include == nil || include(string(id)) {
			ids = append(ids, id)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	lg := &LinkGraph{
		IDs:    ids,
		Index:  make(map[okf.ConceptID]int, len(ids)),
		Facets: make([]NodeFacets, len(ids)),
		view:   view,
		Links:  Links{Out: view.adj.out, In: view.adj.in, Exists: view.exists, Bytes: view.bytes},
	}
	for i, id := range ids {
		lg.Index[id] = i
		f := view.facets[id]
		lg.Facets[i] = NodeFacets{Title: f.Title, Type: f.Type, Status: f.Status, SupersededBy: f.SupersededBy, Collection: conceptCollection(id), Placeholders: f.Placeholders, Provenance: f.Provenance, Bytes: view.bytes[id]}
	}
	g := &graphalgo.Graph{N: len(ids), Out: make([][]int, len(ids)), In: make([][]int, len(ids))}
	for i, id := range ids {
		for target := range view.adj.out[id] {
			j, ok := lg.Index[target]
			if !ok || j == i {
				continue
			}
			g.Out[i] = append(g.Out[i], j)
			g.In[j] = append(g.In[j], i)
		}
	}
	for i := range ids {
		sort.Ints(g.Out[i])
		sort.Ints(g.In[i])
	}
	lg.Graph = g
	return lg
}

// boilerplateThreshold is how many concepts must carry the same link line
// before the edges it writes are discounted (D317): five pages saying the
// same thing is a template, not five authors agreeing.
const boilerplateThreshold = 5

// linkLinesOf returns, per concept ID body links to, the distinct normalised
// lines that link it: code masked as ExtractLinks masks it, whitespace runs
// collapsed, as lint's factLines normalises. A link whose text spans lines
// has no line and so is never discounted.
func linkLinesOf(body, basePath string, isAsset func(string) bool) map[okf.ConceptID][]string {
	var out map[okf.ConceptID][]string
	for _, line := range strings.Split(MaskCodeSpans(body), "\n") {
		if !strings.Contains(line, "](") && !strings.Contains(line, "[[") {
			continue
		}
		norm := strings.Join(strings.Fields(line), " ")
		for _, target := range ExtractLinks(line, basePath, isAsset) {
			if out == nil {
				out = map[okf.ConceptID][]string{}
			}
			lines := out[target]
			if len(lines) == 0 || lines[len(lines)-1] != norm {
				out[target] = append(lines, norm)
			}
		}
	}
	return out
}

// linkLineCounts counts, per normalised link line, how many of ids carry it.
func linkLineCounts(ids []okf.ConceptID, linesOf func(okf.ConceptID) map[okf.ConceptID][]string) map[string]int {
	counts := map[string]int{}
	for _, id := range ids {
		seen := map[string]bool{}
		for _, lines := range linesOf(id) {
			for _, l := range lines {
				if !seen[l] {
					seen[l] = true
					counts[l]++
				}
			}
		}
	}
	return counts
}

// linkEdgeWeight weighs an edge written by lines: by its most specific line
// (the one the fewest concepts carry), 1/N once N reaches
// boilerplateThreshold, otherwise 1.
func linkEdgeWeight(lines []string, counts map[string]int) float64 {
	n := 0
	for _, l := range lines {
		if c := counts[l]; n == 0 || c < n {
			n = c
		}
	}
	if n >= boilerplateThreshold {
		return 1 / float64(n)
	}
	return 1
}

type pageRankPercentiles struct {
	generation uint64
	pct        map[okf.ConceptID]float64
}

// PageRankPercentiles returns, for every concept include accepts (nil accepts
// all), its PageRank percentile on the graph of those concepts (D251): the
// share of the other N−1 concepts with a strictly lower PageRank, so every
// concept at the minimum — any concept nothing links to — gets exactly 0, and
// a single concept gets 0. Percentiles are scale-free: they mean the same on a
// KB of ten concepts and of five thousand.
//
// The whole-KB result (include == nil) is cached per graph view generation
// (D241); any other include is computed fresh, since it belongs to one
// principal.
func (kb *KB) PageRankPercentiles(include func(id string) bool) (map[okf.ConceptID]float64, error) {
	view, err := kb.graphView()
	if err != nil {
		return nil, err
	}
	return kb.pageRankPercentilesOf(view, include), nil
}

// PageRankPercentilesOfLastView is PageRankPercentiles over the view the most
// recent validation published, without validating again (see
// LinkGraphOfLastView for when that is allowed), and false when there is none:
// a request that has just reconciled its index ranks every query variant on
// the one view instead of paying a validation per pass.
func (kb *KB) PageRankPercentilesOfLastView(include func(id string) bool) (map[okf.ConceptID]float64, bool) {
	view := kb.lastView()
	if view == nil {
		return nil, false
	}
	return kb.pageRankPercentilesOf(view, include), true
}

// ArchivedOfLastView returns the set of archived concept ids of the view the
// most recent validation published, without validating again, and false when
// there is none: one lookup table per request instead of a ConceptFacets
// (Lstat plus the graph lock) per candidate.
func (kb *KB) ArchivedOfLastView() (map[okf.ConceptID]struct{}, bool) {
	view := kb.lastView()
	if view == nil {
		return nil, false
	}
	out := map[okf.ConceptID]struct{}{}
	for id, f := range view.facets {
		if f.Status == StatusArchived {
			out[id] = struct{}{}
		}
	}
	return out, true
}

// lastView is the published view, nil when nothing has validated yet or the
// last validation failed (the snapshot left is then older than the files).
func (kb *KB) lastView() *graphView {
	kb.graphMu.Lock()
	defer kb.graphMu.Unlock()
	if kb.graph != nil && !kb.graph.stale {
		return kb.graph.view
	}
	return nil
}

func (kb *KB) pageRankPercentilesOf(view *graphView, include func(id string) bool) map[okf.ConceptID]float64 {
	if include == nil {
		kb.prMu.Lock()
		defer kb.prMu.Unlock()
		if c := kb.prCache; c != nil && c.generation == view.generation {
			return c.pct
		}
	}
	lg := linkGraphOf(view, include)
	pr := graphalgo.PageRank(lg.Graph, 0.85, 1e-9, 100)
	sorted := append([]float64(nil), pr...)
	sort.Float64s(sorted)
	pct := make(map[okf.ConceptID]float64, len(pr))
	for i, id := range lg.IDs {
		if len(pr) > 1 {
			pct[id] = float64(sort.SearchFloat64s(sorted, pr[i])) / float64(len(pr)-1)
		} else {
			pct[id] = 0
		}
	}
	if include == nil {
		kb.prCache = &pageRankPercentiles{generation: view.generation, pct: pct}
	}
	return pct
}
