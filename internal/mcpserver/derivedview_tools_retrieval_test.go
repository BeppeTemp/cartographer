package mcpserver

import (
	"strings"
	"testing"
)

// The read tools an agent uses to find and read. Each row is a tool name and
// its JSON arguments; "{hidden}" is the id the reader cannot read and
// "{hiddenrev}" the newest commit that touched it (forty zeros in the world
// without it; no row uses it yet). The hit-list tools (search, graph_context, link_suggest) are
// hitSet rows: the contract in derivedview_harness_test.go. Pagination is
// covered by a limit smaller than the number of matches, which the hidden
// pages would raise. A failing row is a defect of that tool: report it.
var derivedToolRows = []derivedViewRow{
	{name: "search", request: `{"query":"zeppelin"}`, compare: cmpHitSet},
	{name: "search", request: `{"query":"zeppelin","limit":1}`, compare: cmpHitSet},
	{name: "search", request: `{"query":"zeppelin","related":3}`, compare: cmpHitSet},
	{name: "search", request: `{"query":"zeppelin","lineage":true}`, compare: cmpHitSet},
	{name: "graph_context", request: `{"query":"zeppelin"}`, compare: cmpHitSet},
	{name: "graph_context", request: `{"ids":["visible/alpha"],"limit":1}`, compare: cmpHitSet},
	{name: "link_suggest", request: `{"id":"visible/gamma"}`, compare: cmpHitSet},
	{name: "graph_neighbors", request: `{"id":"visible/alpha","depth":2}`},
	{name: "graph_neighbors", request: `{"id":"{hidden}"}`},
	// A link to a page the reader cannot read is a link to an absent one.
	{name: "graph_neighbors", request: `{"id":"visible/probe","depth":3,"direction":"both"}`},
	{name: "graph_neighbors", request: `{"id":"visible/alpha","depth":3,"direction":"both"}`},
	{name: "graph_path", request: `{"source":"visible/alpha","target":"visible/beta"}`},
	{name: "graph_path", request: `{"source":"visible/alpha","target":"{hidden}"}`},
	// AC-graph-edges-4, AC-graph-edges-8
	{name: "graph_edges", request: `{"ids":["visible/alpha","visible/beta","visible/probe","{hidden}"]}`},
	{name: "graph_edges", request: `{"ids":["{hidden}"]}`},
	{name: "graph_edges", request: `{"ids":["visible/alpha","visible/nope"]}`},
	{name: "concept_read", request: `{"id":"visible/alpha"}`},
	{name: "concept_read", request: `{"id":"visible/alpha","outline":true}`},
	{name: "concept_read", request: `{"id":"{hidden}"}`},
	{name: "concept_list", request: `{}`},
	{name: "concept_list", request: `{"limit":1}`},
	{name: "concept_history", request: `{"id":"visible/alpha"}`},
	{name: "concept_history", request: `{"id":"{hidden}"}`},
	{name: "changes_since", request: `{"since":"30d"}`},
	{name: "changes_since", request: `{"since":"30d","limit":1}`},
	{name: "changes_since", request: `{"since":"30d","links":true}`},
	// The window holds only a commit the reader cannot observe: no head, no note of it.
	{name: "changes_since", request: `{"since":"{tail}"}`},
	{name: "map_list", request: `{}`},
	// index_get and log_tail are whole-KB tools: policy.go:159 refuses a partial reader.
	{name: "index_get", request: `{}`, refused: true},
	{name: "atlas_overview", request: `{}`},
	{name: "atlas_overview", request: `{"structure":true}`},
	{name: "log_tail", request: `{}`, refused: true},
	{name: "asset_read", request: `{"concept_id":"{hidden}","path":"pic.png"}`},
	{name: "asset_list", request: `{"concept_id":"visible/alpha"}`},
	{name: "asset_list", request: `{"concept_id":"{hidden}"}`},
}

func toolArgs(row derivedViewRow, reader confidentialityReader, rev string) string {
	a := strings.ReplaceAll(row.request, "{tail}", tailSince())
	a = strings.ReplaceAll(a, "{hiddensvc}", reader.hiddenSvc)
	a = strings.ReplaceAll(a, "{hidden}", reader.hidden)
	return strings.ReplaceAll(a, "{hiddenrev}", rev)
}

// AC-derived-view-confidentiality-7: each listed tool answers a map-narrowed
// and a type-narrowed reader with bytes identical to the world without the
// hidden pages (the three hit-list tools: the contract of the harness), limited
// calls included.
func TestDerivedViews_RetrievalToolsLeaveNoTrace(t *testing.T) {
	t.Parallel()
	for _, reader := range confidentialityReaders {
		for _, sql := range []bool{false, true} {
			reader, sql := reader, sql
			backend := "memory"
			if sql {
				backend = "fts5"
			}
			t.Run(reader.name+"/"+backend, func(t *testing.T) {
				t.Parallel()
				with := buildConfidentialityWorld(t, reader, true, sql)
				without := buildConfidentialityWorld(t, reader, false, sql)
				revA, revB := with.revOf(t, reader.hidden), without.revOf(t, reader.hidden)
				for _, row := range derivedToolRows {
					if sql && row.compare != cmpHitSet {
						continue
					}
					codeA, bodyA := with.callTool(t, row.name, toolArgs(row, reader, revA))
					codeB, bodyB := without.callTool(t, row.name, toolArgs(row, reader, revB))
					// A revision the reader cannot reach is named in the answer
					// (as asked); mask it, the two worlds ask with different ones.
					bodyA = strings.ReplaceAll(bodyA, revA, "<rev>")
					bodyB = strings.ReplaceAll(bodyB, revB, "<rev>")
					if msg := compareViews(row.compare, sql, codeA, bodyA, codeB, bodyB); msg != "" {
						t.Errorf("%s %s: a trace of a hidden page\n%s", row.name, row.request, msg)
					}
				}
			})
		}
	}
}
