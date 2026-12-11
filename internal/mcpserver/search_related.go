package mcpserver

import (
	"fmt"
	"os"

	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/okf"
)

// search's related block (D781): the few concepts the links around the hits
// reach, offered with the hits so an agent sees the pages beside its answer
// without having to know graph_context exists. It never touches the hits.
const (
	// searchRelatedDefault is the block's size when the caller does not say
	// (D781; D1185 had turned it off, D1354 restored it). Flipping it to 0
	// turns the block off by default and keeps the parameter.
	searchRelatedDefault = 5
	// searchRelatedMax bounds what a caller can ask for: ~150 bytes an entry.
	searchRelatedMax = 10
)

// relatedHit is one entry of the block: where it is, what it costs to read,
// and the concept it was reached through. No snippet and no score — the block
// says "look here next", the ranking is search's.
type relatedHit struct {
	ID    string `json:"id"`
	Title string `json:"title,omitempty"`
	Via   string `json:"via,omitempty"`
	Bytes int64  `json:"bytes"`
	// KB names the KB the row belongs to: set only by a lineage or subtree
	// search, as a hit's kb is, so the same id in two KBs is told apart.
	KB string `json:"kb,omitempty"`
}

// relatedLimit is the block size a `related` argument asks for: absent is the
// default, 0 turns the block off, anything above the maximum is the maximum.
func relatedLimit(arg *int) int {
	if arg == nil {
		return searchRelatedDefault
	}
	return max(0, min(*arg, searchRelatedMax))
}

// relatedBlock returns up to limit concepts around hits, nil when there is
// nothing to add.
//
// Seeds are the leading full-match hits of the response, weighted 1/(1+rank)
// like graph_context's, and the ranking is the same rankNeighbours call; the
// seed set is not the same. graph_context seeds from its own pool of the top
// graphContextSeedHits hits of the query, with no scope and with partial and
// archived hits in it. The block seeds from the hits search returned (after
// scope, limit and the archived filter), so the seeds are what the reader sees,
// and a partial (OR-fallback) hit or an archived one never seeds: a weak or
// closed match must not pull its neighbours into the answer. Every returned hit
// is left out of the block, not only the seeds, and so is every retired concept.
//
// Trap: the graph is projected through the caller's visibility, which removes
// the concepts the caller cannot see before the ranking runs. Filtering a block
// computed on the whole graph would still let a hidden hub decide what is shown.
// The projection costs a visibility decision per concept, so a caller that sees
// the whole KB passes no filter (as the ranking's centrality prior does), and a
// narrowed one reads the decisions the ranking already made (handleSearch
// installs them in ctx).
func relatedBlock(ctx requestContext, k *kb.KB, hits []searchHit, limit int) []relatedHit {
	if limit <= 0 || len(hits) == 0 {
		return nil
	}
	var include func(id string) bool
	if !WholeVisible(ctx, k, false) {
		include = visiblePredicate(ctx, k)
	}
	// The ranking above has just validated the graph: project that snapshot
	// instead of walking every file a second time. When that validation failed
	// the last view is an older snapshot that can name a concept deleted since,
	// so it is not offered: LinkGraph validates again, and if that fails too
	// there is no block.
	lg, ok := k.LinkGraphOfLastView(include)
	if !ok {
		var err error
		if lg, err = k.LinkGraph(include); err != nil {
			fmt.Fprintf(os.Stderr, "cartographer: search related: %v\n", err)
			return nil
		}
	}
	shown := make(map[int]bool, len(hits))
	seeds := map[int]float64{}
	for r, h := range hits {
		i, ok := lg.Index[okf.ConceptID(h.ID)]
		if !ok {
			continue
		}
		shown[i] = true
		if r < graphContextSeedHits && !h.Partial && !h.Archived {
			seeds[i] += 1 / float64(1+r)
		}
	}
	if len(seeds) == 0 {
		return nil
	}
	retired := func(i int) bool { return kb.IsRetired(lg.Facets[i].Status) }
	skip := func(i int) bool { return shown[i] || retired(i) }
	live := func(i int) bool { return !retired(i) }
	var block []relatedHit
	for _, n := range rankNeighbours(lg, seeds, skip, live) {
		e := relatedHit{ID: string(lg.IDs[n.node]), Title: lg.Facets[n.node].Title, Bytes: lg.Facets[n.node].Bytes}
		if n.via >= 0 {
			e.Via = string(lg.IDs[n.via])
		}
		block = append(block, e)
		if len(block) == limit {
			break
		}
	}
	return block
}
