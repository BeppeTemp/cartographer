package mcpserver

import (
	"strings"
	"testing"
)

// The HTTP views that serve pages and their relations: content, search,
// graph, history. The contract and the worlds are in derivedview_harness_test.go.
// A failing row is a defect of that view: report it, never exempt it.

const farPast = "2000-01-01T00:00:00Z"

var derivedRouteRows = []derivedViewRow{
	{name: "/kbs/{kb}/overview", request: "/kbs/{kb}/overview"},
	{name: "/kbs/{kb}/concept", request: "/kbs/{kb}/concept?id=visible/alpha"},
	{name: "/kbs/{kb}/concept", request: "/kbs/{kb}/concept?id={hidden}"},
	{name: "/kbs/{kb}/search", request: "/kbs/{kb}/search?q=zeppelin", compare: cmpHitSet},
	{name: "/kbs/{kb}/search", request: "/kbs/{kb}/search?q=zeppelin&limit=1", compare: cmpHitSet},
	{name: "/kbs/{kb}/changes", request: "/kbs/{kb}/changes?since=30d"},
	{name: "/kbs/{kb}/changes", request: "/kbs/{kb}/changes?since=30d&limit=1"},
	{name: "/kbs/{kb}/graph", request: "/kbs/{kb}/graph"},
	{name: "/kbs/{kb}/graph", request: "/kbs/{kb}/graph?scope=visible&limit=1"},
	{name: "/kbs/{kb}/graph/external", request: "/kbs/{kb}/graph/external"},
	{name: "/kbs/{kb}/graph/clusters", request: "/kbs/{kb}/graph/clusters"},
	{name: "/kbs/{kb}/graph/clusters", request: "/kbs/{kb}/graph/clusters?focus=visible/alpha"},
	{name: "/kbs/{kb}/maps", request: "/kbs/{kb}/maps"},
	{name: "/kbs/{kb}/retired", request: "/kbs/{kb}/retired"},
	{name: "/kbs/{kb}/assets", request: "/kbs/{kb}/assets?id=visible/alpha"},
	{name: "/kbs/{kb}/assets", request: "/kbs/{kb}/assets?id={hidden}"},
	{name: "/kbs/{kb}/asset", request: "/kbs/{kb}/asset?id={hidden}&path=pic.png"},
	{name: "/kbs/{kb}/births", request: "/kbs/{kb}/births"},
	{name: "/kbs/{kb}/history", request: "/kbs/{kb}/history?id=visible/alpha"},
	{name: "/kbs/{kb}/history", request: "/kbs/{kb}/history?id={hidden}"},
	{name: "/kbs/{kb}/diff", request: "/kbs/{kb}/diff?id=visible/alpha&from=" + farPast},
	{name: "/kbs/{kb}/diff", request: "/kbs/{kb}/diff?id={hidden}&from=" + farPast},
	{name: "/kbs/{kb}/lint", request: "/kbs/{kb}/lint"},
	{name: "/kbs/{kb}/lint", request: "/kbs/{kb}/lint?limit=1"},
	{name: "/kbs/{kb}/checks", request: "/kbs/{kb}/checks"},
}

// The stream is pinned by TestAPIEvents_NarrowedCursorAdvances (a hidden
// commit never reaches a narrowed reader's frames), over the API mount that
// serves it, which these rows do not mount.
var derivedRouteExempt = map[string]string{
	"/kbs/{kb}/events": "stream: pinned by TestAPIEvents_NarrowedCursorAdvances",
}

// The routes of the other changes of the chain.
func init() {
	for _, p := range []string{
		"/kbs", "/kb-map", "/whoami", "/settings", "/extensions", "/branding", "/branding/logo-light",
		"/branding/logo-dark", "/releases", "/feedback/candidates", "/feedback/candidates/draft",
		"/kbs/{kb}/work", "/kbs/{kb}/sources", "/kbs/{kb}/services", "/kbs/{kb}/conflicts",
		"/kbs/{kb}/feeds", "/kbs/{kb}/journal", "/kbs/{kb}/status", "/kbs/{kb}/revision",
		"/kbs/{kb}/dashboards", "/kbs/{kb}/dashboards/{name}", "/kbs/{kb}/maintenance/review",
		"/kbs/{kb}/maintenance/summary", "/kbs/{kb}/components", "/kbs/{kb}/surveyor-history",
		"/kbs/{kb}/artifacts", "/kbs/{kb}/artifact", "/kbs/{kb}/placeholders", "/kbs/{kb}/secrets",
		"/kbs/{kb}/audit",
	} {
		classifiedLater[p] = "derived-view-http-rest"
	}
	for _, n := range []string{"search", "graph_context", "link_suggest", "graph_neighbors", "graph_path",
		"concept_read", "concept_list", "concept_history", "changes_since", "map_list", "index_get",
		"atlas_overview", "log_tail", "asset_read", "asset_list"} {
		classifiedLater[n] = "derived-view-tools-retrieval"
	}
	for _, n := range []string{"lint", "validate", "gate_check", "kb_status", "kb_review", "work_list",
		"dashboard_list", "dashboard_get", "conflicts_list", "source_list", "skill_list", "service_get",
		"service_list", "artifact_list", "artifact_read", "template_list", "preset_list", "sync_status",
		"sync_check", "sync_pull", "kb_guide"} {
		classifiedLater[n] = "derived-view-tools-rest"
	}
}

// No tool row in this change.
var (
	derivedToolRows   []derivedViewRow
	derivedToolExempt = map[string]string{}
)

// AC-derived-view-confidentiality-4: a map-narrowed and a type-narrowed reader
// get status and bytes identical to the same request on the KB without the
// hidden pages (search: the contract of the harness header).
func TestDerivedViews_HTTPContentLeavesNoTrace(t *testing.T) {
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
				for _, row := range derivedRouteRows {
					if sql && row.compare != cmpHitSet {
						continue
					}
					path := row.path(reader)
					codeA, bodyA := with.answer(t, path)
					codeB, bodyB := without.answer(t, path)
					if msg := compareViews(row.compare, sql, codeA, bodyA, codeB, bodyB); msg != "" {
						t.Errorf("%s (%s): a trace of a hidden page\n%s", row.name, path, msg)
					}
				}
			})
		}
	}
}

// AC-derived-view-confidentiality-5: the id of the hidden page answers like an
// id that does not exist, in the same world (the id itself is masked: an error
// may echo the id asked for).
func TestDerivedViews_HiddenIdAnswersLikeAMissingOne(t *testing.T) {
	t.Parallel()
	const missing = "visible/never-written"
	for _, reader := range confidentialityReaders {
		reader := reader
		t.Run(reader.name, func(t *testing.T) {
			t.Parallel()
			w := buildConfidentialityWorld(t, reader, true, false)
			for _, row := range derivedRouteRows {
				if !strings.Contains(row.request, "{hidden}") {
					continue
				}
				mask := func(id string) (int, string) {
					path := UIAPIPrefix + strings.ReplaceAll(strings.ReplaceAll(row.request, "{hidden}", id), "{kb}", "docs")
					code, body := w.answer(t, path)
					return code, strings.ReplaceAll(body, id, "<id>")
				}
				codeH, bodyH := mask(reader.hidden)
				codeM, bodyM := mask(missing)
				if codeH != codeM || bodyH != bodyM {
					t.Errorf("%s: the hidden id answers %d %s, a missing one %d %s", row.request, codeH, bodyH, codeM, bodyM)
				}
			}
		})
	}
}
