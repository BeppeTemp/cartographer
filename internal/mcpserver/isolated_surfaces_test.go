package mcpserver

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/kb"
)

// The surfaces of an isolated routed session: every server-generated name of a
// KB is inside the session set (D-new-isolated-session).

// isoWorld is root-kb containing team-kb containing client-kb, client-kb
// depending on core-kb, and a page of client-kb linking team-kb.
func isoWorld(t *testing.T) *relFixture {
	t.Helper()
	f := newRelFixture(t, []string{"root-kb", "team-kb", "client-kb", "core-kb"}, map[string][][2]string{
		"client-kb": {{"core-kb", "core-kb"}},
	})
	f.commitContains(t, "root-kb", "team-kb")
	f.commitContains(t, "team-kb", "client-kb")
	body := "---\ntype: Note\ntitle: Linker\n---\nLinker page.\n\n" + strings.Repeat("filler words. ", 60) + "\n\nSee [[kb:team-kb/ops/x]] and [[kb:core-kb/ops/y]].\n"
	p := filepath.Join(f.byName["client-kb"].DataRoot(), "linker.md")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return f
}

func isoCtx(set ...string) context.Context {
	return withRoutedSet(withIsolated(adminCtx), set)
}

var isoOutside = []string{"root-kb", "team-kb", "core-kb"}

func assertNames(t *testing.T, what, text string, names []string, want bool) {
	t.Helper()
	for _, n := range names {
		if strings.Contains(text, n) != want {
			t.Errorf("%s: contains %q = %v, want %v\n%s", what, n, !want, want, text)
		}
	}
}

// AC-kb-reach-20, AC-kb-reach-21: the sweep. Nothing an isolated session is
// told names a KB outside its set; the same calls without isolated still do.
func TestIsolated_SweepNamesNoKBOutsideTheSet(t *testing.T) {
	t.Parallel()
	f := isoWorld(t)
	s := f.srv["client-kb"]
	calls := []struct{ tool, args string }{
		{"kb_status", `{}`},
		{"kb_guide", `{}`},
		{"search", `{"query":"Linker","lineage":true,"subtree":true}`},
		{"lint", `{}`},
		{"graph_neighbors", `{"id":"linker"}`},
		{"concept_history", `{"id":"linker"}`},
	}
	for _, c := range calls {
		text, _ := callJSON(t, s, isoCtx("client-kb"), c.tool, c.args)
		assertNames(t, c.tool+" isolated", text, isoOutside, false)
	}
	// Without isolated the KBs outside the set are named: the sweep has teeth.
	open := withRoutedSet(adminCtx, []string{"client-kb"})
	st, _ := callJSON(t, s, open, "kb_status", `{}`)
	assertNames(t, "kb_status", st, []string{"team-kb", "core-kb"}, true)
	se, _ := callJSON(t, s, open, "search", `{"query":"Linker","lineage":true}`)
	if !strings.Contains(se, "out_of_scope") || !strings.Contains(se, "core-kb") || !strings.Contains(se, "not part of this connection") {
		t.Errorf("search without isolated lost its out_of_scope and bind hint: %s", se)
	}
	ed, _ := callJSON(t, s, open, "graph_neighbors", `{"id":"linker"}`)
	if !strings.Contains(ed, "out_of_scope") || !strings.Contains(ed, "team-kb") {
		t.Errorf("edges without isolated lost out_of_scope: %s", ed)
	}
	// A wrong kb argument on a routed call names only what the client sent and the set.
	f2 := newViewFixture(t, nil, "kb-a", "kb-b")
	res := f2.call(t, tokAdmin, RoutedMountPath+"?isolated=1&kbs=kb-a", "concept_list", map[string]any{"kb": "kb-b"})
	if !res.IsError || strings.Contains(res.Content[0].Text, "mounted on this server") {
		t.Errorf("wrong kb = %+v", res)
	}
}

// AC-kb-reach-22: a relation to a KB outside the set shows no relations line;
// a relation inside the set still does.
func TestIsolated_GuideRelationsLine(t *testing.T) {
	t.Parallel()
	f := newRelFixture(t, []string{"client-kb", "core-kb"}, map[string][][2]string{"client-kb": {{"core-kb", "core-kb"}}})
	s := f.srv["client-kb"]
	guide := func(ctx context.Context) string { text, _ := callJSON(t, s, ctx, "kb_guide", `{}`); return text }
	if !strings.Contains(guide(withRoutedSet(adminCtx, []string{"client-kb"})), "relations") {
		t.Fatal("without isolated the guide has no relations line: the test checks nothing")
	}
	if g := guide(isoCtx("client-kb")); strings.Contains(g, "relations") {
		t.Errorf("a relation outside the set shows a line: %s", g)
	}
	if g := guide(isoCtx("client-kb", "core-kb")); !strings.Contains(g, "relations") {
		t.Errorf("a relation inside the set shows no line: %s", g)
	}
}

// AC-kb-reach-24: the follow-up call of a cross-link rewrite keeps the
// isolation and names nothing outside the set.
func TestIsolated_CrossRewriteFollowUpKeepsTheSet(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var seen []context.Context
	rig := newMoveRig(t, moveRigOpts{withC: true, callKB: func(call MultiCall) MultiCall {
		return func(ctx context.Context, name, tool string, args json.RawMessage) ToolResult {
			if tool == "cross_link_rewrite" {
				mu.Lock()
				seen = append(seen, ctx)
				mu.Unlock()
			}
			return call(ctx, name, tool, args)
		}
	}})
	ctx := withRoutedSet(withIsolated(perms(map[string]bool{"kb-a": true, "kb-b": true, "kb-c": true})), []string{"kb-a", "kb-b"})
	res := rig.move(ctx, "")
	if res.IsError {
		t.Fatal(resultText(res))
	}
	if len(seen) != 1 {
		t.Fatalf("follow-up calls = %d, want 1 (kb-b only)", len(seen))
	}
	if !isIsolated(seen[0]) || len(routedSetFrom(seen[0])) != 2 {
		t.Errorf("the nested call lost the isolation: isolated=%v set=%v", isIsolated(seen[0]), routedSetFrom(seen[0]))
	}
	if text := resultText(res); strings.Contains(text, "kb-c") {
		t.Errorf("the move names a KB outside the set: %s", text)
	}
	_ = kb.SettingsFile
}
