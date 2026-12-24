package mcpserver

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/okf"
)

// toolGraphEdges answers the links among a set of concepts and each one's
// degree, so a caller drawing a graph validates the link graph once instead of
// once per page. It reads kb.Links, not kb.LinkGraph: the work is the degrees of
// the given ids, and LinkGraph drops the links to missing targets.
//
// The policy gate reads no ids array of a collection tool: this handler is the
// only place that hides an id (D249). A hidden page is neither a node, an edge
// end nor a counted neighbour, and reads as an absent one.
func toolGraphEdges(k *kb.KB) Tool {
	return Tool{
		Name:        "graph_edges",
		ReadOnly:    true,
		Description: "Links among up to 500 concepts and each one's in and out degree over all visible pages; same-KB links only; ids it cannot show are not_found.",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"required": ["ids"],
			"properties": {
				"ids": {"type": "array", "items": {"type": "string"}, "minItems": 1, "maxItems": 500}
			}
		}`),
		Handler: func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
			var params struct {
				IDs []string `json:"ids"`
			}
			if err := json.Unmarshal(args, &params); err != nil {
				return errorResult("invalid params: " + err.Error()), nil
			}
			if len(params.IDs) == 0 {
				return errorResult("'ids' is required"), nil
			}
			if err := checkGraphEdgesIDs(len(params.IDs)); err != nil {
				return errorResult(err.Error()), nil
			}
			slices.Sort(params.IDs)
			ids := slices.Compact(params.IDs)

			links, err := k.Links()
			if err != nil {
				return errorResult(fmt.Sprintf("graph_edges: %v", relPathErr(err, k.Root))), nil
			}
			visible := visiblePredicate(ctx, k)
			if WholeVisible(ctx, k, false) {
				// Visible reads each page's facets for a token that is not an
				// admin, even one that reads everything.
				visible = func(string) bool { return true }
			}
			// counted reports whether other is a neighbour of id that the
			// degrees count: another concept, existing and visible.
			counted := func(id, other okf.ConceptID) bool {
				_, exists := links.Exists[other]
				return other != id && exists && visible(string(other))
			}
			degree := func(id okf.ConceptID, set map[okf.ConceptID]struct{}) int {
				n := 0
				for other := range set {
					if counted(id, other) {
						n++
					}
				}
				return n
			}

			type node struct {
				ID      string `json:"id"`
				In      int    `json:"in"`
				Out     int    `json:"out"`
				Missing bool   `json:"missing,omitempty"`
			}
			type edge struct {
				From string `json:"from"`
				To   string `json:"to"`
			}
			nodes, edges, notFoundIDs := []node{}, []edge{}, []string{}
			isNode := map[okf.ConceptID]bool{}
			for _, raw := range ids {
				id := okf.ConceptID(raw)
				n := node{ID: raw}
				if okf.ValidateID(raw) == nil {
					if _, exists := links.Exists[id]; exists {
						if visible(raw) {
							n.In, n.Out = degree(id, links.In[id]), degree(id, links.Out[id])
							isNode[id] = true
						}
					} else if in := degree(id, links.In[id]); in > 0 && visible(raw) {
						// Visibility of a missing id is asked only once a
						// visible page links to it: linked from hidden pages
						// alone, it must answer as an id nobody links to.
						n.In, n.Missing = in, true
						isNode[id] = true
					}
				}
				if isNode[id] {
					nodes = append(nodes, n)
				} else {
					notFoundIDs = append(notFoundIDs, raw)
				}
			}
			// Nodes are in id order, so the edges are by from, then to.
			for _, n := range nodes {
				if n.Missing {
					continue
				}
				from := okf.ConceptID(n.ID)
				start := len(edges)
				for to := range links.Out[from] {
					if to != from && isNode[to] {
						edges = append(edges, edge{From: n.ID, To: string(to)})
					}
				}
				slices.SortFunc(edges[start:], func(a, b edge) int { return strings.Compare(a.To, b.To) })
			}
			return jsonResult(map[string]any{"nodes": nodes, "edges": edges, "not_found": notFoundIDs}), nil
		},
	}
}
