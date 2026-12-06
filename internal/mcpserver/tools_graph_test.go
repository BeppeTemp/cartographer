package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/kb"
)

// graphToolKB builds a KB from files (data-root-relative path → body) with a
// Note frontmatter unless the body brings its own, mounted under "docs".
func graphToolKB(t testing.TB, files map[string]string) *Server {
	t.Helper()
	s, _ := graphToolKBWithKB(t, files)
	return s
}

// graphToolKBWithKB is graphToolKB that also hands back the KB, for a test that
// reads the cache's counters.
func graphToolKBWithKB(t testing.TB, files map[string]string) (*Server, *kb.KB) {
	t.Helper()
	k := setupTestKB(t)
	k.AuthName = "docs"
	for _, m := range []string{"ops", "hidden"} {
		if err := k.CreateMap(m, m, "map", nil); err != nil {
			t.Fatal(err)
		}
	}
	for rel, body := range files {
		if !strings.HasPrefix(body, "---\n") {
			title := strings.TrimSuffix(filepath.Base(rel), ".md")
			body = fmt.Sprintf("---\ntype: Note\ntitle: %s\n---\n%s", strings.ToUpper(title[:1])+title[1:], body)
		}
		p := filepath.Join(k.DataRoot(), filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	s := New("test")
	RegisterKBTools(s, k, Deps{})
	return s, k
}

var (
	adminCtx  = auth.ContextWithPrincipal(context.Background(), auth.Principal{ID: "admin", Policy: auth.Policy{Admin: true}})
	narrowCtx = restrictedContext(auth.Policy{Permissions: []auth.Permission{{KB: "docs", Maps: []string{"ops", "manutenzione"}}}})
)

// callJSON runs a tool and returns its text, failing on a tool error unless
// wantErr is set.
func callJSON(t *testing.T, s *Server, ctx context.Context, tool, args string) (string, bool) {
	t.Helper()
	res := s.callTool(ctx, tool, json.RawMessage(args))
	if len(res.Content) == 0 {
		t.Fatalf("%s: empty result", tool)
	}
	return res.Content[0].Text, res.IsError
}

func decodeJSON(t *testing.T, text string) map[string]interface{} {
	t.Helper()
	var out map[string]interface{}
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("not JSON: %s", text)
	}
	return out
}

func resultIDs(v interface{}) []string {
	var ids []string
	for _, raw := range v.([]interface{}) {
		ids = append(ids, raw.(map[string]interface{})["id"].(string))
	}
	return ids
}

// hubKB: alpha links beta and a hub; beta links gamma; twenty leaves link to
// the hub. gamma is reached through a specific path, the leaves through a hub.
func hubKB() map[string]string {
	files := map[string]string{
		"ops/alpha.md": "[beta](beta.md) and [hub](hub.md).\n",
		"ops/beta.md":  "[gamma](gamma.md).\n",
		"ops/gamma.md": "End of the chain.\n",
		"ops/hub.md":   "Everything links here.\n",
	}
	for i := 0; i < 20; i++ {
		files[fmt.Sprintf("ops/leaf%02d.md", i)] = "[hub](hub.md).\n"
	}
	return files
}

func TestGraphContextRanksAlongSpecificPathsAboveHubs(t *testing.T) {
	t.Parallel()
	s := graphToolKB(t, hubKB())
	text, isErr := callJSON(t, s, adminCtx, "graph_context", `{"ids":["ops/alpha"],"limit":30}`)
	if isErr {
		t.Fatal(text)
	}
	out := decodeJSON(t, text)
	scores := map[string]float64{}
	var gamma map[string]interface{}
	for _, raw := range out["results"].([]interface{}) {
		r := raw.(map[string]interface{})
		scores[r["id"].(string)] = r["score"].(float64)
		if r["id"] == "ops/alpha" {
			t.Fatal("a seed is listed among its own results")
		}
		if r["id"] == "ops/gamma" {
			gamma = r
		}
	}
	if scores["ops/gamma"] <= scores["ops/leaf00"] {
		t.Fatalf("gamma %v should outrank a hub leaf %v: %s", scores["ops/gamma"], scores["ops/leaf00"], text)
	}
	if gamma["hops"].(float64) != 2 || gamma["via"] != "ops/beta" {
		t.Fatalf("gamma explanation = %v", gamma)
	}
	seeds := out["seeds"].([]interface{})
	if len(seeds) != 1 || seeds[0].(map[string]interface{})["id"] != "ops/alpha" {
		t.Fatalf("seeds = %v", seeds)
	}

	again, _ := callJSON(t, s, adminCtx, "graph_context", `{"ids":["ops/alpha"],"limit":30}`)
	if again != text {
		t.Fatal("graph_context is not deterministic")
	}
	one := decodeJSON(t, mustText(t, s, "graph_context", `{"ids":["ops/alpha"],"limit":1}`))
	if len(one["results"].([]interface{})) != 1 {
		t.Fatalf("limit 1: %v", one["results"])
	}
	def := decodeJSON(t, mustText(t, s, "graph_context", `{"ids":["ops/alpha"]}`))
	if len(def["results"].([]interface{})) != 10 {
		t.Fatalf("default limit: %d results", len(def["results"].([]interface{})))
	}
	big := decodeJSON(t, mustText(t, s, "graph_context", `{"ids":["ops/alpha"],"limit":500}`))
	if n := len(big["results"].([]interface{})); n > 30 {
		t.Fatalf("limit not clamped: %d", n)
	}
}

func mustText(t *testing.T, s *Server, tool, args string) string {
	t.Helper()
	text, isErr := callJSON(t, s, adminCtx, tool, args)
	if isErr {
		t.Fatalf("%s %s: %s", tool, args, text)
	}
	return text
}

func TestGraphContextSeedsFromSearch(t *testing.T) {
	t.Parallel()
	files := hubKB()
	files["ops/gamma.md"] = "The zeppelin hangar.\n"
	s := graphToolKB(t, files)
	out := decodeJSON(t, mustText(t, s, "graph_context", `{"query":"zeppelin"}`))
	if ids := resultIDs(out["seeds"]); len(ids) != 1 || ids[0] != "ops/gamma" {
		t.Fatalf("seeds = %v", out["seeds"])
	}
	if ids := resultIDs(out["results"]); len(ids) == 0 || ids[0] != "ops/beta" {
		t.Fatalf("results = %v", ids)
	}
	none := decodeJSON(t, mustText(t, s, "graph_context", `{"query":"nothingmatchesthis"}`))
	if none["note"] != "no seed matched the query" || len(none["results"].([]interface{})) != 0 {
		t.Fatalf("no hits = %v", none)
	}
	if text, isErr := callJSON(t, s, adminCtx, "graph_context", `{}`); !isErr || !strings.Contains(text, "'query' or 'ids' is required") {
		t.Fatalf("no arguments: %s", text)
	}
}

// A missing id and a hidden one fail with the same text: no existence oracle.
func TestGraphToolsHideAndMissAlike(t *testing.T) {
	t.Parallel()
	files := hubKB()
	files["hidden/secret.md"] = "[alpha](../ops/alpha.md).\n"
	s := graphToolKB(t, files)
	for _, tc := range []struct{ tool, argsFmt string }{
		{"graph_context", `{"ids":["%s"]}`},
		{"link_suggest", `{"id":"%s"}`},
		{"graph_path", `{"source":"%s","target":"ops/alpha"}`},
		{"graph_path", `{"source":"ops/alpha","target":"%s"}`},
		{"graph_neighbors", `{"id":"%s","depth":2,"direction":"in"}`},
	} {
		hidden, hErr := callJSON(t, s, narrowCtx, tc.tool, fmt.Sprintf(tc.argsFmt, "hidden/secret"))
		missing, mErr := callJSON(t, s, narrowCtx, tc.tool, fmt.Sprintf(tc.argsFmt, "hidden/nope"))
		if !hErr || !mErr {
			t.Fatalf("%s: hidden %v %s / missing %v %s", tc.tool, hErr, hidden, mErr, missing)
		}
		if strings.Replace(hidden, "hidden/secret", "X", 1) != strings.Replace(missing, "hidden/nope", "X", 1) {
			t.Fatalf("%s: %q vs %q", tc.tool, hidden, missing)
		}
	}
}

// A narrowed principal gets exactly what an admin gets on the KB without the
// concepts it cannot see: hidden concepts are removed before computing.
func TestGraphToolsNarrowedEquivalence(t *testing.T) {
	t.Parallel()
	visible := map[string]string{
		"ops/s.md":   "[a](a.md) [b](b.md) [t](t.md).\n",
		"ops/a.md":   "[x](x.md) [y](y.md).\n",
		"ops/b.md":   "[x](x.md) [y](y.md) [c](c.md).\n",
		"ops/x.md":   "Shared.\n",
		"ops/y.md":   "Shared too.\n",
		"ops/c.md":   "[t](t.md) [ghost](ghost.md).\n",
		"ops/t.md":   "Target.\n",
		"ops/far.md": "Isolated from ops except through hidden.\n",
	}
	withHidden := map[string]string{
		"hidden/h1.md": "[s](../ops/s.md) [far](../ops/far.md) [x](../ops/x.md).\n",
		"hidden/h2.md": "[a](../ops/a.md) [far](../ops/far.md).\n",
	}
	for k, v := range visible {
		withHidden[k] = v
	}
	full := graphToolKB(t, withHidden)
	stripped := graphToolKB(t, visible)
	for _, tc := range []struct{ tool, args string }{
		{"graph_context", `{"ids":["ops/s"],"limit":30}`},
		{"graph_context", `{"ids":["ops/far"]}`},
		{"link_suggest", `{"id":"ops/s"}`},
		{"link_suggest", `{"id":"ops/far"}`},
		{"graph_path", `{"source":"ops/s","target":"ops/far"}`},
		{"graph_path", `{"source":"ops/s","target":"ops/t","direction":"out"}`},
		// graph_neighbors walks the same visible-induced graph (D249).
		{"graph_neighbors", `{"id":"ops/s","depth":3}`},
		{"graph_neighbors", `{"id":"ops/x","depth":3,"direction":"in"}`},
		{"graph_neighbors", `{"id":"ops/far","depth":3,"direction":"both"}`},
	} {
		got, _ := callJSON(t, full, narrowCtx, tc.tool, tc.args)
		want, _ := callJSON(t, stripped, adminCtx, tc.tool, tc.args)
		if got != want {
			t.Errorf("%s %s:\nnarrowed %s\nstripped %s", tc.tool, tc.args, got, want)
		}
	}
	// And the hidden concepts do change the admin's answer, or the test above
	// would prove nothing.
	adminFull, _ := callJSON(t, full, adminCtx, "graph_path", `{"source":"ops/s","target":"ops/far"}`)
	if !strings.Contains(adminFull, "hidden/h1") {
		t.Fatalf("admin path should cross the hidden map: %s", adminFull)
	}
}

func TestLinkSuggestByHand(t *testing.T) {
	t.Parallel()
	s := graphToolKB(t, map[string]string{
		// u links a and b; x shares both, y only a, z both but is retired,
		// w shares both but is already linked to u (w → u).
		"ops/u.md": "[a](a.md) [b](b.md).\n",
		"ops/a.md": "[x](x.md) [y](y.md) [z](z.md) [w](w.md).\n",
		"ops/b.md": "[x](x.md) [z](z.md) [w](w.md).\n",
		"ops/x.md": "X.\n",
		"ops/y.md": "Y.\n",
		"ops/z.md": "---\ntype: Note\nstatus: deprecated\n---\nZ.\n",
		"ops/w.md": "[u](u.md).\n",
	})
	out := decodeJSON(t, mustText(t, s, "link_suggest", `{"id":"ops/u"}`))
	cands := out["candidates"].([]interface{})
	if len(cands) != 1 {
		t.Fatalf("candidates = %v", cands)
	}
	c := cands[0].(map[string]interface{})
	// deg(a) = |{u,x,y,z,w}| = 5, deg(b) = |{u,x,z,w}| = 4.
	if c["id"] != "ops/x" || c["score"].(float64) != round4(1.0/5+1.0/4) {
		t.Fatalf("candidate = %v", c)
	}
	if common := c["common"].([]interface{}); len(common) != 2 || common[0] != "ops/a" || common[1] != "ops/b" {
		t.Fatalf("common = %v", common)
	}
}

func TestGraphPathByHand(t *testing.T) {
	t.Parallel()
	s := graphToolKB(t, map[string]string{
		// A one-way chain p1 → p2 → p3, and two equal routes s → m1|m2 → t.
		"ops/p1.md": "[p2](p2.md).\n",
		"ops/p2.md": "[p3](p3.md).\n",
		"ops/p3.md": "End.\n",
		"ops/s.md":  "[m2](m2.md) [m1](m1.md).\n",
		"ops/m1.md": "[t](t.md).\n",
		"ops/m2.md": "[t](t.md).\n",
		"ops/t.md":  "T.\n",
	})
	out := decodeJSON(t, mustText(t, s, "graph_path", `{"source":"ops/p3","target":"ops/p1","direction":"out"}`))
	if len(out["path"].([]interface{})) != 0 || out["note"] != "no path within 6 hops" {
		t.Fatalf("against the links: %v", out)
	}
	out = decodeJSON(t, mustText(t, s, "graph_path", `{"source":"ops/p3","target":"ops/p1"}`))
	if got := strings.Join(resultIDs(out["path"]), ","); got != "ops/p3,ops/p2,ops/p1" || out["hops"].(float64) != 2 {
		t.Fatalf("undirected: %v", out)
	}
	out = decodeJSON(t, mustText(t, s, "graph_path", `{"source":"ops/s","target":"ops/t"}`))
	if got := strings.Join(resultIDs(out["path"]), ","); got != "ops/s,ops/m1,ops/t" {
		t.Fatalf("smallest of equal paths: %v", got)
	}
	out = decodeJSON(t, mustText(t, s, "graph_path", `{"source":"ops/s","target":"ops/s"}`))
	if got := strings.Join(resultIDs(out["path"]), ","); got != "ops/s" || out["hops"].(float64) != 0 {
		t.Fatalf("source == target: %v", out)
	}
	if text, isErr := callJSON(t, s, adminCtx, "graph_path", `{"source":"ops/s","target":"ops/t","direction":"in"}`); !isErr || !strings.Contains(text, "expected out or both") {
		t.Fatalf("bad direction: %s", text)
	}
}

// A narrowed token may ask graph_neighbors for any depth (D249): the walk never
// crosses a hidden concept, never reports one — not even as a broken link —
// and still reports a real broken link as missing.
func TestGraphNeighborsNarrowedDepth(t *testing.T) {
	t.Parallel()
	s := graphToolKB(t, map[string]string{
		"ops/a.md":    "[h](../hidden/h.md) [ghost](ghost.md).\n",
		"ops/b.md":    "End.\n",
		"hidden/h.md": "[b](../ops/b.md).\n",
	})
	text, isErr := callJSON(t, s, narrowCtx, "graph_neighbors", `{"id":"ops/a","depth":3}`)
	if isErr {
		t.Fatalf("depth 3 refused to a narrowed token: %s", text)
	}
	if strings.Contains(text, "hidden/") || strings.Contains(text, "ops/b") {
		t.Fatalf("walked through the hidden concept: %s", text)
	}
	out := decodeJSON(t, text)
	list := out["neighbors"].([]interface{})
	if len(list) != 1 {
		t.Fatalf("neighbors = %v", list)
	}
	if n := list[0].(map[string]interface{}); n["id"] != "ops/ghost" || n["missing"] != true {
		t.Fatalf("broken link = %v", n)
	}
	// The admin sees the route the narrowed token must not take.
	admin, _ := callJSON(t, s, adminCtx, "graph_neighbors", `{"id":"ops/a","depth":3}`)
	if !strings.Contains(admin, "ops/b") {
		t.Fatalf("admin should reach ops/b through hidden/h: %s", admin)
	}
}

func TestAtlasOverviewStructure(t *testing.T) {
	t.Parallel()
	visible := map[string]string{
		"ops/hub.md":  "---\ntype: Note\ntitle: The hub\n---\nHub.\n",
		"ops/a.md":    "[h](hub.md) [b](b.md) [c](c.md).\n",
		"ops/b.md":    "[h](hub.md) [a](a.md) [c](c.md).\n",
		"ops/c.md":    "[h](hub.md) [a](a.md) [b](b.md).\n",
		"ops/lone.md": "Nothing.\n",
	}
	withHidden := map[string]string{
		"hidden/x.md": "[h](../ops/lone.md) [y](y.md) [z](z.md).\n",
		"hidden/y.md": "[x](x.md) [z](z.md) [l](../ops/lone.md).\n",
		"hidden/z.md": "[x](x.md) [y](y.md) [l](../ops/lone.md).\n",
	}
	for k, v := range visible {
		withHidden[k] = v
	}
	full := graphToolKB(t, withHidden)
	stripped := graphToolKB(t, visible)

	plain := mustText(t, full, "atlas_overview", `{}`)
	if strings.Contains(plain, "## Structure") {
		t.Fatalf("structure without asking: %s", plain)
	}
	if again := mustText(t, full, "atlas_overview", `{"structure":false}`); again != plain {
		t.Fatal("structure:false changed the default output")
	}
	withStructure := mustText(t, full, "atlas_overview", `{"structure":true}`)
	if !strings.HasPrefix(withStructure, plain) {
		t.Fatal("structure must only append to the default output")
	}
	section := withStructure[len(plain):]
	if !strings.Contains(section, "### Most central\n\n- The hub (ops/hub)\n") ||
		!strings.Contains(section, "- A — 4 concepts, mostly in ops (100%)") {
		t.Fatalf("structure = %s", section)
	}
	if again := mustText(t, full, "atlas_overview", `{"structure":true}`); again != withStructure {
		t.Fatal("structure is not deterministic")
	}

	// A narrowed token gets the structure of the KB without what it cannot see.
	structureOf := func(s string) string { return s[strings.Index(s, "\n## Structure"):] }
	got, _ := callJSON(t, full, narrowCtx, "atlas_overview", `{"structure":true}`)
	want, _ := callJSON(t, stripped, adminCtx, "atlas_overview", `{"structure":true}`)
	if structureOf(got) != structureOf(want) {
		t.Fatalf("narrowed:\n%s\nstripped:\n%s", structureOf(got), structureOf(want))
	}
	if strings.Contains(got, "hidden/") {
		t.Fatalf("hidden concept disclosed: %s", got)
	}
}

// searchScores runs search and returns id → score, in result order.
func searchScores(t *testing.T, s *Server, ctx context.Context, args string) ([]string, map[string]float64) {
	t.Helper()
	text, isErr := callJSON(t, s, ctx, "search", args)
	if isErr {
		t.Fatalf("search %s: %s", args, text)
	}
	var out struct {
		Results []searchHit `json:"results"`
	}
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, len(out.Results))
	scores := map[string]float64{}
	for _, h := range out.Results {
		ids = append(ids, h.ID)
		scores[h.ID] = h.Score
	}
	return ids, scores
}

// centralityKB: ops/aa and ops/bb match "zeppelin" equally; three linkers
// point at bb when linked is set, and at nothing otherwise.
func centralityKB(t *testing.T, linked bool, extra map[string]string) *Server {
	files := map[string]string{
		"ops/aa.md": "Zeppelin hangar.\n",
		"ops/bb.md": "Zeppelin hangar.\n",
	}
	for _, l := range []string{"l1", "l2", "l3"} {
		files["ops/"+l+".md"] = "Nothing to see.\n"
		if linked {
			files["ops/"+l+".md"] = "[bb](bb.md).\n"
		}
	}
	for k, v := range extra {
		files[k] = v
	}
	return graphToolKB(t, files)
}

func TestSearchCentralityPrior(t *testing.T) {
	t.Parallel()
	flat := centralityKB(t, false, nil)
	linked := centralityKB(t, true, nil)

	ids, flatScores := searchScores(t, flat, adminCtx, `{"query":"zeppelin"}`)
	if strings.Join(ids, ",") != "ops/aa,ops/bb" || flatScores["ops/aa"] != flatScores["ops/bb"] {
		t.Fatalf("fixture: equal text scores expected, got %v %v", ids, flatScores)
	}
	// Equal text, bb is the one the KB links to: it goes first.
	ids, scores := searchScores(t, linked, adminCtx, `{"query":"zeppelin"}`)
	if strings.Join(ids, ",") != "ops/bb,ops/aa" {
		t.Fatalf("centrality did not break the tie: %v", ids)
	}
	// aa has no inbound link: p = 0, exact text score. bb is the only concept
	// above the minimum: p = 1, the full +20%.
	if scores["ops/aa"] != flatScores["ops/aa"] {
		t.Errorf("unlinked concept score changed: %v vs %v", scores["ops/aa"], flatScores["ops/aa"])
	}
	if got, want := scores["ops/bb"], flatScores["ops/bb"]*1.2; math.Abs(got-want) > 1e-9 {
		t.Errorf("bb score = %v, want %v", got, want)
	}

	// The window: with limit 1 the backend's first hit by text is aa, yet bb
	// must win the page.
	if ids, _ := searchScores(t, linked, adminCtx, `{"query":"zeppelin","limit":1}`); strings.Join(ids, ",") != "ops/bb" {
		t.Fatalf("candidate window: %v", ids)
	}

	// A strong text match beats a weak but central one.
	strong := centralityKB(t, true, map[string]string{
		"ops/aa.md": "Zeppelin zeppelin zeppelin: the zeppelin hangar.\n",
		"ops/bb.md": "Zeppelin. " + strings.Repeat("Other words about the hangar and the field. ", 20) + "\n",
	})
	if ids, _ := searchScores(t, strong, adminCtx, `{"query":"zeppelin"}`); ids[0] != "ops/aa" {
		t.Fatalf("a weak central match beat a strong one: %v", ids)
	}
}

// A hidden hub does not move a narrowed principal's order: it equals the
// order on the KB without the hidden concepts.
func TestSearchCentralityPriorNarrowed(t *testing.T) {
	t.Parallel()
	hidden := map[string]string{
		"hidden/h1.md": "[bb](../ops/bb.md).\n",
		"hidden/h2.md": "[bb](../ops/bb.md).\n",
	}
	full := centralityKB(t, false, hidden)
	stripped := centralityKB(t, false, nil)
	if ids, _ := searchScores(t, full, adminCtx, `{"query":"zeppelin"}`); ids[0] != "ops/bb" {
		t.Fatalf("admin should see the hidden linkers lift bb: %v", ids)
	}
	// A narrowed answer carries no score: the order is what is compared.
	gotIDs, got := searchScores(t, full, narrowCtx, `{"query":"zeppelin"}`)
	wantIDs, want := searchScores(t, stripped, adminCtx, `{"query":"zeppelin"}`)
	if strings.Join(gotIDs, ",") != strings.Join(wantIDs, ",") {
		t.Fatalf("narrowed %v %v, stripped %v %v", gotIDs, got, wantIDs, want)
	}
}

// An orphan has no neighbour to share, so link_suggest falls back to the
// concepts the search ranks for its title (D317). "Lonely gateway" matches
// only itself on every term: the per-term pass is what finds the others.
func TestLinkSuggestOrphanFallback(t *testing.T) {
	t.Parallel()
	s := graphToolKB(t, map[string]string{
		"ops/lonely.md":    "---\ntype: Note\ntitle: Lonely gateway\n---\nNo links here.\n",
		"ops/gw.md":        "---\ntype: Note\ntitle: Gateway routing\n---\nRoutes traffic. [edge](edge.md)\n",
		"ops/edge.md":      "---\ntype: Note\ntitle: Edge proxy\n---\nIn front of the gateway.\n",
		"ops/old.md":       "---\ntype: Note\ntitle: Gateway legacy\nstatus: deprecated\n---\nRetired gateway.\n",
		"ops/unrelated.md": "---\ntype: Note\ntitle: Backups\n---\nNightly.\n",
	})
	out := decodeJSON(t, mustText(t, s, "link_suggest", `{"id":"ops/lonely"}`))
	if out["method"] != "text_similarity" {
		t.Fatalf("method = %v", out["method"])
	}
	cands := out["candidates"].([]interface{})
	if out["count"].(float64) == 0 || len(cands) == 0 {
		t.Fatalf("no suggestion for an orphan: %v", out)
	}
	ids := map[string]bool{}
	for _, c := range cands {
		m := c.(map[string]interface{})
		ids[m["id"].(string)] = true
		if m["score"].(float64) != 0 || len(m["common"].([]interface{})) != 0 {
			t.Fatalf("a text suggestion carries graph evidence: %v", m)
		}
	}
	if !ids["ops/gw"] || ids["ops/lonely"] || ids["ops/old"] || ids["ops/unrelated"] {
		t.Fatalf("candidates = %v", ids)
	}
}

// A concept with links never falls back, even when resource allocation finds
// nothing: its neighbours are the evidence, and there is none to add.
func TestLinkSuggestConnectedNodeNoFallback(t *testing.T) {
	t.Parallel()
	s := graphToolKB(t, map[string]string{
		"ops/u.md": "[a](a.md) [b](b.md).\n",
		"ops/a.md": "[x](x.md).\n",
		"ops/b.md": "[x](x.md).\n",
		"ops/x.md": "X.\n",
		"ops/p.md": "---\ntype: Note\ntitle: Pair\n---\n[q](q.md)\n",
		"ops/q.md": "---\ntype: Note\ntitle: Pair partner\n---\nQ.\n",
	})
	out := decodeJSON(t, mustText(t, s, "link_suggest", `{"id":"ops/u"}`))
	if out["method"] != "resource_allocation" || out["count"].(float64) != 1 {
		t.Fatalf("connected node: %v", out)
	}
	out = decodeJSON(t, mustText(t, s, "link_suggest", `{"id":"ops/p"}`))
	if out["method"] != "resource_allocation" || out["count"].(float64) != 0 {
		t.Fatalf("linked node with no candidate fell back: %v", out)
	}
}

// A template line linking every page to one monitoring page must not name
// the largest community after it (D317).
func TestAtlasOverviewStructureWithBoilerplate(t *testing.T) {
	t.Parallel()
	files := map[string]string{"ops/monitoring.md": "Dashboards.\n"}
	for _, g := range []string{"a", "b"} {
		for i := 1; i <= 5; i++ {
			body := "Monitoring: see [monitoring](monitoring.md).\n"
			if i < 5 {
				body += fmt.Sprintf("Next: [%s%d](%s%d.md).\n", g, i+1, g, i+1)
			}
			files[fmt.Sprintf("ops/%s%d.md", g, i)] = body
		}
	}
	for _, g := range []string{"c", "d"} {
		for i := 1; i <= 5; i++ {
			body := "Plain page.\n"
			if i < 5 {
				body = fmt.Sprintf("Next: [%s%d](%s%d.md).\n", g, i+1, g, i+1)
			}
			files[fmt.Sprintf("ops/%s%d.md", g, i)] = body
		}
	}
	s := graphToolKB(t, files)
	text := mustText(t, s, "atlas_overview", `{"structure":true}`)
	section := text[strings.Index(text, "### Communities"):]
	if strings.Contains(section, "- Monitoring —") {
		t.Fatalf("the boilerplate hub names a community:\n%s", section)
	}
}

// A community whose plurality sits at the KB root has no collection name: it
// must read "the KB root", not "mostly in  (100%)".
func TestAtlasStructureRootCommunityLabel(t *testing.T) {
	t.Parallel()
	s := graphToolKB(t, map[string]string{
		"ra.md": "[b](rb.md) [c](rc.md).\n",
		"rb.md": "[a](ra.md) [c](rc.md).\n",
		"rc.md": "[a](ra.md) [b](rb.md).\n",
	})
	out := mustText(t, s, "atlas_overview", `{"structure":true}`)
	if !strings.Contains(out, "3 concepts, mostly in the KB root (100%)") {
		t.Fatalf("structure = %s", out[strings.Index(out, "## Structure"):])
	}
}
