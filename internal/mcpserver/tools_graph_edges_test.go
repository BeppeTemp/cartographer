package mcpserver

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/client"
)

// AC-graph-edges-1, AC-graph-edges-2, AC-graph-edges-3
func TestGraphEdgesByHand(t *testing.T) {
	t.Parallel()
	s, _ := graphToolKBWithKB(t, map[string]string{
		// a → b → c, b ⇄ d, a self-link, a link to a missing page, a wiki-link,
		// and z outside the asked set.
		"ops/a.md":    "[a](a.md) [b](b.md) [ghost](ghost.md) [[ops/c]].\n",
		"ops/b.md":    "[c](c.md) [d](d.md).\n",
		"ops/c.md":    "End.\n",
		"ops/d.md":    "[b](b.md).\n",
		"ops/z.md":    "[a](a.md) [ghost](ghost.md).\n",
		"hidden/h.md": "[only](../ops/only.md).\n",
	})
	want := `{"edges":[` +
		`{"from":"ops/a","to":"ops/b"},{"from":"ops/a","to":"ops/c"},{"from":"ops/a","to":"ops/ghost"},` +
		`{"from":"ops/b","to":"ops/c"},{"from":"ops/b","to":"ops/d"},{"from":"ops/d","to":"ops/b"}],` +
		`"nodes":[{"id":"ops/a","in":1,"out":2},{"id":"ops/b","in":2,"out":2},{"id":"ops/c","in":2,"out":0},` +
		`{"id":"ops/d","in":1,"out":1},{"id":"ops/ghost","in":2,"out":0,"missing":true}],` +
		`"not_found":["a/../b","ops/nope","ops/only"]}`
	for _, args := range []string{
		`{"ids":["ops/a","ops/b","ops/c","ops/d","ops/ghost","ops/only","ops/nope","a/../b"]}`,
		`{"ids":["a/../b","ops/nope","ops/only","ops/ghost","ops/d","ops/c","ops/b","ops/a","ops/a","ops/ghost"]}`,
	} {
		// The narrowed caller cannot see hidden/h, the only page linking ops/only.
		got, isErr := callJSON(t, s, narrowCtx, "graph_edges", args)
		if isErr || got != want {
			t.Errorf("%s:\ngot  %s\nwant %s", args, got, want)
		}
	}
	// A hidden page reads as an unknown one.
	got, _ := callJSON(t, s, narrowCtx, "graph_edges", `{"ids":["hidden/h"]}`)
	if want := `{"edges":[],"nodes":[],"not_found":["hidden/h"]}`; got != want {
		t.Errorf("hidden page: %s", got)
	}
	// AC-graph-edges-5
	for _, args := range []string{`{"ids":[]}`, `{}`} {
		if got, isErr := callJSON(t, s, adminCtx, "graph_edges", args); !isErr || !strings.Contains(got, "'ids' is required") {
			t.Errorf("%s: %s", args, got)
		}
	}
}

// AC-graph-edges-4
func TestGraphEdgesNarrowedEquivalence(t *testing.T) {
	t.Parallel()
	visible := map[string]string{
		"ops/a.md": "[b](b.md).\n",
		"ops/b.md": "End.\n",
	}
	withHidden := map[string]string{
		"hidden/h.md": "[a](../ops/a.md) [b](../ops/b.md) [ghost](../ops/ghost.md).\n",
		"ops/a.md":    visible["ops/a.md"],
		"ops/b.md":    visible["ops/b.md"],
	}
	args := `{"ids":["ops/a","ops/b","ops/ghost","hidden/h"]}`
	full := graphToolKB(t, withHidden)
	got, _ := callJSON(t, full, narrowCtx, "graph_edges", args)
	want, _ := callJSON(t, graphToolKB(t, visible), adminCtx, "graph_edges", args)
	if got != want {
		t.Errorf("narrowed %s\nstripped %s", got, want)
	}
	if admin, _ := callJSON(t, full, adminCtx, "graph_edges", args); admin == want {
		t.Fatalf("the hidden page changes nothing for an admin: %s", admin)
	}
}

// AC-graph-edges-6
func TestReadPathCost_GraphEdgesValidatesOnce(t *testing.T) {
	t.Parallel()
	files := map[string]string{}
	var ids []string
	for i := 0; i < 24; i++ {
		files[fmt.Sprintf("ops/p%02d.md", i)] = fmt.Sprintf("[next](p%02d.md).\n", (i+1)%24)
		ids = append(ids, fmt.Sprintf("ops/p%02d", i))
	}
	s, k := graphToolKBWithKB(t, files)
	args := `{"ids":` + jsonStrings(t, ids) + `}`
	wholeCtx := restrictedContext(auth.Policy{Permissions: []auth.Permission{{KB: "docs"}}})
	for _, c := range []struct {
		name   string
		ctx    context.Context
		facets int // the type rules of a narrowed caller read each page once
	}{{"admin", adminCtx, 0}, {"whole KB", wholeCtx, 0}, {"narrowed", narrowCtx, len(files)}} {
		callJSON(t, s, c.ctx, "graph_edges", args) // warm
		validations, facets, reads := k.GraphValidations(), k.GraphFacetLookups(), k.ArchiveMetaReads()
		callJSON(t, s, c.ctx, "graph_edges", args)
		if got := k.GraphValidations() - validations; got > 1 {
			t.Errorf("%s: %d graph validations, want at most 1", c.name, got)
		}
		if got := k.GraphFacetLookups() - facets; got > c.facets {
			t.Errorf("%s: %d facet lookups, want at most %d", c.name, got, c.facets)
		}
		if got, limit := k.ArchiveMetaReads()-reads, len(files)+2; got > limit { // +2: the maps
			t.Errorf("%s: %d map descriptor reads, want at most %d", c.name, got, limit)
		}
	}
}

// AC-graph-edges-7, AC-graph-edges-9
// AC-graph-edges-11 is held by the registry-wide docs tests (TestToolTableMatchesRegistry,
// TestToolTableParametersMatchSchemas, TestDocsToolNamesExist).
func TestGraphEdgesClassificationAndScriptRoute(t *testing.T) {
	t.Parallel()
	s, k := graphToolKBWithKB(t, map[string]string{"ops/a.md": "A.\n"})
	s.SetKBName("docs")
	s.SetToolsProfile("agent")
	tool, ok := s.tools["graph_edges"]
	if !ok || !tool.ReadOnly || !client.ReadOnlyToolNames["graph_edges"] {
		t.Error("graph_edges is not registered read-only")
	}
	if !advancedToolNames["graph_edges"] || resourceClassForTool("graph_edges") != resourceCollection || slices.Contains(readMinTools, "graph_edges") {
		t.Error("graph_edges is not an advanced collection tool outside read-min")
	}
	a := pluginKB{s: s, name: kbName(k)}
	out, err := a.Call(ptCtx(botPrincipal), "graph_edges", map[string]any{"ids": []any{"ops/a"}})
	if err != nil || !strings.Contains(fmt.Sprint(out), "ops/a") {
		t.Errorf("kb.call: %v %v", out, err)
	}
	if ro, err := a.ReadOnly(ptCtx(botPrincipal), "graph_edges"); !ro || err != nil {
		t.Errorf("ReadOnly: %v %v", ro, err)
	}
}
