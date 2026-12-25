package mcpserver

import (
	"encoding/json"
	"fmt"
	"math"
	"path"
	"sort"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/graphalgo"
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/okf"
)

// The graph retrieval tools (D242). Each runs on kb.LinkGraph(visible): the
// subgraph induced by the concepts this caller may see. Hidden concepts are
// removed *before* anything is computed, never filtered out of a result
// afterwards — a score, a distance or a path computed on the whole graph would
// carry them — so a narrowed principal gets exactly the answer an admin gets
// on a KB in which the hidden concepts do not exist.

const (
	// graphContextAlpha is the restart probability of graph_context's
	// personalized PageRank. With the mean undirected degree of real KBs at
	// 6–9 it lets 2–3-hop context score while staying local.
	graphContextAlpha = 0.25
	// graphContextEps is the forward-push residual threshold per unit of
	// degree: the approximation's cost is O(1/(alpha·eps)).
	graphContextEps = 1e-4
	// graphContextSeedHits is how many search hits seed graph_context.
	graphContextSeedHits = 5
	// linkSuggestMinCommon: a single shared neighbour is too weak to act on.
	linkSuggestMinCommon = 2
)

// visibleGraph is the one way these tools obtain a graph.
func visibleGraph(ctx requestContext, k *kb.KB) (*kb.LinkGraph, error) {
	return k.LinkGraph(visiblePredicate(ctx, k))
}

// notFound is the one error for a missing and for a hidden concept: two texts
// would make the tool an existence oracle for a narrowed token.
func notFound(id string) ToolResult {
	return errorResult("not found: " + id)
}

func round4(x float64) float64 { return math.Round(x*1e4) / 1e4 }

func clampInt(v, def, lo, hi int) int {
	if v == 0 {
		v = def
	}
	return max(lo, min(hi, v))
}

// --- graph_context ---

// neighbour is one concept a seeded walk reached: its personalized PageRank
// score (rounded as it is reported), its hop distance from the nearest seed
// and the node it was first discovered from (-1 when the BFS did not reach it).
type neighbour struct {
	node  int
	score float64
	hops  int
	via   int
}

// rankNeighbours is the one definition of "the concepts around these seeds"
// that graph_context and search's related block share (D242, D781): the
// personalized PageRank of seeds on lg, the seeds themselves and every node
// skip accepts left out, ordered by score, then hops, then id. A node whose
// rounded score is 0 is not a neighbour. It does not cut the list.
//
// via is the node a neighbour was discovered from. When viaOK is not nil and
// rejects that node, via becomes another node on a shortest path that viaOK
// accepts, else the nearest earlier node of the discovery path it accepts, else
// -1: a node viaOK rejects is still a step of the walk, but never the answer.
func rankNeighbours(lg *kb.LinkGraph, seeds map[int]float64, skip, viaOK func(node int) bool) []neighbour {
	sources := make([]int, 0, len(seeds))
	for i := range seeds {
		sources = append(sources, i)
	}
	scores := graphalgo.PersonalizedPageRank(lg.Graph, seeds, graphContextAlpha, graphContextEps)
	dist, pred := graphalgo.BFS(lg.Graph, sources, graphalgo.Both, 0)
	out := []neighbour{}
	for i, p := range scores {
		if _, seed := seeds[i]; seed || round4(p) <= 0 || (skip != nil && skip(i)) {
			continue
		}
		via := pred[i]
		if viaOK != nil && via >= 0 && !viaOK(via) {
			via = acceptedVia(lg, dist, pred, i, viaOK)
		}
		out = append(out, neighbour{node: i, score: round4(p), hops: dist[i], via: via})
	}
	sort.Slice(out, func(a, b int) bool {
		if out[a].score != out[b].score {
			return out[a].score > out[b].score
		}
		if out[a].hops != out[b].hops {
			return out[a].hops < out[b].hops
		}
		return lg.IDs[out[a].node] < lg.IDs[out[b].node]
	})
	return out
}

// acceptedVia replaces a via ok rejected: the lowest-numbered neighbour of
// node one hop closer to the seeds that ok accepts, else the nearest node ok
// accepts on the path BFS discovered node by, else -1.
func acceptedVia(lg *kb.LinkGraph, dist, pred []int, node int, ok func(int) bool) int {
	best := -1
	for _, adj := range [][]int{lg.Graph.Out[node], lg.Graph.In[node]} {
		for _, u := range adj {
			if dist[u] == dist[node]-1 && ok(u) && (best < 0 || u < best) {
				best = u
			}
		}
	}
	if best >= 0 {
		return best
	}
	v := pred[pred[node]]
	for v >= 0 && !ok(v) {
		v = pred[v]
	}
	return v
}

func toolGraphContext(k *kb.KB, rec *searchReconciler, deps Deps) Tool {
	return Tool{
		Name:        "graph_context",
		AlwaysLoad:  true,
		ReadOnly:    true,
		Description: "The concepts around a question or given concepts, ranked over links both ways: replaces chaining search, concept_read, graph_neighbors.",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"query": {"type": "string"},
				"ids": {"type": "array", "items": {"type": "string"}, "maxItems": 10},
				"limit": {"type": "integer"}
			}
		}`),
		Handler: func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
			var params struct {
				Query string   `json:"query"`
				IDs   []string `json:"ids"`
				Limit int      `json:"limit"`
			}
			if err := json.Unmarshal(args, &params); err != nil {
				return errorResult("invalid params: " + err.Error()), nil
			}
			if params.Query == "" && len(params.IDs) == 0 {
				return errorResult("'query' or 'ids' is required"), nil
			}
			if len(params.IDs) > 10 {
				return errorResult("'ids' takes at most 10 concepts"), nil
			}
			if err := checkQuerySize("graph_context", params.Query); err != nil {
				return errorResult(err.Error()), nil
			}
			limit := clampInt(params.Limit, 10, 1, 30)

			// Hidden concepts removed before computing: see the file comment.
			lg, err := visibleGraph(ctx, k)
			if err != nil {
				return errorResult(fmt.Sprintf("graph_context: %v", relPathErr(err, k.Root))), nil
			}
			seeds := map[int]float64{}
			for _, id := range params.IDs {
				i, ok := lg.Index[okf.ConceptID(id)]
				if !ok {
					return notFound(id), nil
				}
				seeds[i] += 1
			}
			if params.Query != "" {
				// Reciprocal rank, not the raw score: FTS5 and the in-memory
				// index score on different scales.
				// Through the glossary (D276), so a seed query and a search
				// agree on what an alias matches.
				hits, _, _ := expandedKeywordHits(ctx, k, rec, deps, params.Query, "", graphContextSeedHits, false)
				for r, h := range hits {
					if i, ok := lg.Index[okf.ConceptID(h.ID)]; ok {
						seeds[i] += 1 / float64(1+r)
					}
				}
			}

			type seedOut struct {
				ID     string  `json:"id"`
				Title  string  `json:"title,omitempty"`
				Weight float64 `json:"weight"`
			}
			type resultOut struct {
				ID      string  `json:"id"`
				Title   string  `json:"title,omitempty"`
				Score   float64 `json:"score"`
				Hops    int     `json:"hops"`
				Bytes   int64   `json:"bytes"`
				Via     string  `json:"via,omitempty"`
				Snippet string  `json:"snippet,omitempty"`
			}
			result := map[string]interface{}{}
			if params.Query != "" {
				result["query"] = params.Query
			}
			if len(params.IDs) > 0 {
				result["ids"] = params.IDs
			}
			seedList := make([]seedOut, 0, len(seeds))
			for i, w := range seeds {
				seedList = append(seedList, seedOut{ID: string(lg.IDs[i]), Title: lg.Facets[i].Title, Weight: round4(w)})
			}
			sort.Slice(seedList, func(a, b int) bool {
				if seedList[a].Weight != seedList[b].Weight {
					return seedList[a].Weight > seedList[b].Weight
				}
				return seedList[a].ID < seedList[b].ID
			})
			result["seeds"] = seedList
			if len(seeds) == 0 {
				result["results"] = []resultOut{}
				result["count"] = 0
				result["note"] = "no seed matched the query"
				return jsonResult(result), nil
			}

			results := []resultOut{}
			for _, n := range rankNeighbours(lg, seeds, nil, nil) {
				r := resultOut{ID: string(lg.IDs[n.node]), Title: lg.Facets[n.node].Title, Score: n.score, Hops: n.hops, Bytes: lg.Facets[n.node].Bytes}
				if n.via >= 0 {
					r.Via = string(lg.IDs[n.via])
				}
				results = append(results, r)
			}
			if total := len(results); total > limit {
				result["truncated"], result["total"] = true, total
				results = results[:limit]
			}
			if params.Query != "" {
				for i := range results {
					results[i].Snippet = rec.live.snippet(results[i].ID, params.Query, 160)
				}
			}
			result["results"] = results
			result["count"] = len(results)
			return jsonResult(result), nil
		},
	}
}

// --- link_suggest ---

func toolLinkSuggest(k *kb.KB, rec *searchReconciler, deps Deps) Tool {
	return Tool{
		Name:        "link_suggest",
		ReadOnly:    true,
		Description: "Existing concepts this one probably should link to: at least two shared neighbours, not yet linked, hub evidence discounted; for an unlinked concept, title matches.",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"required": ["id"],
			"properties": {
				"id": {"type": "string"},
				"limit": {"type": "integer"}
			}
		}`),
		Handler: func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
			var params struct {
				ID    string `json:"id"`
				Limit int    `json:"limit"`
			}
			if err := json.Unmarshal(args, &params); err != nil {
				return errorResult("invalid params: " + err.Error()), nil
			}
			if params.ID == "" {
				return errorResult("'id' is required"), nil
			}
			limit := clampInt(params.Limit, 5, 1, 20)

			// Hidden concepts removed before computing: see the file comment.
			lg, err := visibleGraph(ctx, k)
			if err != nil {
				return errorResult(fmt.Sprintf("link_suggest: %v", relPathErr(err, k.Root))), nil
			}
			u, ok := lg.Index[okf.ConceptID(params.ID)]
			if !ok {
				return notFound(params.ID), nil
			}
			type candidateOut struct {
				ID     string   `json:"id"`
				Title  string   `json:"title,omitempty"`
				Score  float64  `json:"score"`
				Common []string `json:"common"`
			}
			candidates := []candidateOut{}
			total := 0 // eligible candidates, those past the limit included
			for _, c := range graphalgo.ResourceAllocation(lg.Graph, u, linkSuggestMinCommon) {
				if status := lg.Facets[c.Node].Status; kb.IsRetired(status) {
					continue
				}
				total++
				if len(candidates) == limit {
					continue
				}
				common := make([]string, 0, 5)
				for _, z := range c.Common {
					if len(common) == 5 {
						break
					}
					common = append(common, string(lg.IDs[z]))
				}
				candidates = append(candidates, candidateOut{
					ID: string(lg.IDs[c.Node]), Title: lg.Facets[c.Node].Title, Score: round4(c.Score), Common: common,
				})
			}
			truncated := total > limit
			method := "resource_allocation"
			if len(candidates) == 0 && len(lg.Graph.Undirected()[u]) == 0 {
				// An orphan has no neighbour to share (D317): fall back to the
				// concepts the search ranks for its title. score 0 and no
				// common neighbours say the evidence is text, not the graph.
				method = "text_similarity"
				ids, cut := titleMatches(ctx, k, rec, deps, lg, u, limit)
				truncated = cut
				for _, id := range ids {
					candidates = append(candidates, candidateOut{ID: string(lg.IDs[id]), Title: lg.Facets[id].Title, Common: []string{}})
				}
			}
			result := map[string]interface{}{
				"id":         params.ID,
				"method":     method,
				"candidates": candidates,
				"count":      len(candidates),
			}
			if truncated {
				result["truncated"] = true
				// Text matches are only a floor, and this tool prints no floor.
				if method == "resource_allocation" {
					result["total"] = total
				}
			}
			out, _ := json.Marshal(result)
			return textResult(string(out)), nil
		},
	}
}

// titleTermSearches bounds the searches link_suggest's orphan fallback runs on
// single terms of a title (titleMatches), each a full search.
const titleTermSearches = 8

// titleMatches returns up to limit visible concepts the keyword search ranks
// for u's title (its id's last segment when untitled), u itself and retired
// concepts excluded: link_suggest's fallback for an orphan (D317). cut says
// that more than limit were found.
//
// Trap: search requires every term first and widens to any term only when
// nothing matches all of them — and u's own title always matches all of them,
// so a multi-word title would return u alone. When the whole title finds
// nothing else, each term is searched on its own and the hits merged.
func titleMatches(ctx requestContext, k *kb.KB, rec *searchReconciler, deps Deps, lg *kb.LinkGraph, u, limit int) (ids []int, cut bool) {
	query := lg.Facets[u].Title
	if query == "" {
		query = path.Base(string(lg.IDs[u]))
		query = strings.NewReplacer("-", " ", "_", " ").Replace(query)
	}
	// Advice from stored text: a title above the query caps is shortened to its
	// first terms, and nothing is searched when no word fits.
	if query = boundedQuery(query); query == "" {
		return nil, false
	}
	best := map[int]float64{}
	// One pass for the whole advice: the candidates a narrowed caller's
	// searches read are one budget, not one per term or glossary variant.
	pass := &searchPass{planned: (1 + titleTermSearches) * (1 + glossaryMaxVariants)}
	// limit+2 hits: u matches its own title and takes a slot, and one match
	// past the limit must still be seen.
	collect := func(q string) {
		hits, _, _ := expandedKeywordHitsPass(ctx, k, rec, deps, pass, q, "", limit+2, false)
		for _, h := range hits {
			i, ok := lg.Index[okf.ConceptID(h.ID)]
			if !ok || i == u {
				continue
			}
			if status := lg.Facets[i].Status; kb.IsRetired(status) {
				continue
			}
			if cur, seen := best[i]; !seen || h.Score > cur {
				best[i] = h.Score
			}
		}
	}
	collect(query)
	if terms := strings.Fields(query); len(best) == 0 && len(terms) > 1 {
		// Each term is a full search: only the first titleTermSearches distinct
		// ones run.
		searched := map[string]bool{}
		for _, term := range terms {
			if len(searched) == titleTermSearches {
				break
			}
			if key := strings.ToLower(term); !searched[key] {
				searched[key] = true
				collect(term)
			}
		}
	}
	ids = make([]int, 0, len(best))
	for i := range best {
		ids = append(ids, i)
	}
	sort.Slice(ids, func(a, b int) bool {
		if best[ids[a]] != best[ids[b]] {
			return best[ids[a]] > best[ids[b]]
		}
		return ids[a] < ids[b]
	})
	if len(ids) > limit {
		return ids[:limit], true
	}
	return ids, false
}

// --- graph_path ---

func toolGraphPath(k *kb.KB) Tool {
	return Tool{
		Name:        "graph_path",
		ReadOnly:    true,
		Description: "Shortest chain of links from one concept to another, following links in both directions unless direction is out.",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"required": ["source", "target"],
			"properties": {
				"source": {"type": "string", "description": "ConceptID to start from"},
				"target": {"type": "string", "description": "ConceptID to reach"},
				"direction": {"type": "string", "enum": ["out", "both"], "description": "out follows links as written; both (default) either way"},
				"max_hops": {"type": "integer", "description": "Longest path considered (default 6, 1–12)"}
			}
		}`),
		Handler: func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
			var params struct {
				Source    string `json:"source"`
				Target    string `json:"target"`
				Direction string `json:"direction"`
				MaxHops   int    `json:"max_hops"`
			}
			if err := json.Unmarshal(args, &params); err != nil {
				return errorResult("invalid params: " + err.Error()), nil
			}
			if params.Source == "" || params.Target == "" {
				return errorResult("'source' and 'target' are required"), nil
			}
			direction := graphalgo.Both
			switch params.Direction {
			case "", "both":
			case "out":
				direction = graphalgo.Out
			default:
				return errorResult(fmt.Sprintf("invalid direction %q: expected out or both", params.Direction)), nil
			}
			maxHops := clampInt(params.MaxHops, 6, 1, 12)

			// Hidden concepts removed before computing: see the file comment.
			lg, err := visibleGraph(ctx, k)
			if err != nil {
				return errorResult(fmt.Sprintf("graph_path: %v", relPathErr(err, k.Root))), nil
			}
			s, ok := lg.Index[okf.ConceptID(params.Source)]
			if !ok {
				return notFound(params.Source), nil
			}
			t, ok := lg.Index[okf.ConceptID(params.Target)]
			if !ok {
				return notFound(params.Target), nil
			}
			type stepOut struct {
				ID    string `json:"id"`
				Title string `json:"title,omitempty"`
			}
			path := []stepOut{}
			for _, i := range graphalgo.ShortestPath(lg.Graph, s, t, direction, maxHops) {
				path = append(path, stepOut{ID: string(lg.IDs[i]), Title: lg.Facets[i].Title})
			}
			result := map[string]interface{}{
				"source": params.Source,
				"target": params.Target,
				"path":   path,
				"hops":   max(len(path)-1, 0),
			}
			if len(path) == 0 {
				result["note"] = fmt.Sprintf("no path within %d hops", maxHops)
			}
			return jsonResult(result), nil
		},
	}
}
