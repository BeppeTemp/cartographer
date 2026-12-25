package mcpserver

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/okf"
)

func TestIndexGet_WithHashReturnsContentOverGuard(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	writeBigIndex(t, k)
	s := New("1.0.0")
	RegisterKBTools(s, k, Deps{})
	var out map[string]interface{}
	if err := json.Unmarshal([]byte(callOK(t, s, "index_get", `{"with_hash":true}`)), &out); err != nil {
		t.Fatal(err)
	}
	c, _ := out["content"].(string)
	if len(c) <= conceptReadSizeGuard || out["content_hash"] == "" || out["outline"] != nil {
		t.Fatalf("with_hash must return the whole content: keys=%v", out)
	}
}

func TestConceptMove_CuratedEntryHasNoMovedFromSuffix(t *testing.T) {
	t.Parallel()
	k, s := archiveFixture(t, "", "- [mover](mover.md)\n")
	if res := callTool(t, s, "concept_move", `{"source_id":"src/mover","target_id":"archive/mover"}`); res.IsError {
		t.Fatalf("concept_move: %+v", res.Content)
	}
	idx, _ := k.ReadIndex("archive")
	if !strings.Contains(idx, "## Moved here") || !strings.Contains(idx, "- [Mover](mover.md)\n") || strings.Contains(idx, "moved from") {
		t.Fatalf("unexpected curated entry:\n%s", idx)
	}
}

func TestSourceRegisterDuplicateLocatorMismatch(t *testing.T) {
	t.Parallel()
	_, s := sourceFixture(t, true)
	registerSource(t, s, `{"title":"A","source_kind":"document","sha256":"`+shaA+`","locator":"https://example.com/a","timestamp":"2026-01-01"}`)
	out := registerSource(t, s, `{"title":"B","source_kind":"document","sha256":"`+shaA+`","locator":"https://example.com/b"}`)
	if out["duplicate"] != true || out["locator_mismatch"] != true || out["existing_locator"] != "https://example.com/a" {
		t.Fatalf("got %v", out)
	}
	out = registerSource(t, s, `{"title":"B","source_kind":"document","sha256":"`+shaA+`","locator":"https://example.com/a"}`)
	if _, ok := out["locator_mismatch"]; ok {
		t.Fatalf("same locator must not flag: %v", out)
	}
}

func TestSourceListCitedByIDs(t *testing.T) {
	t.Parallel()
	k, s := sourceFixture(t, true)
	registerSource(t, s, `{"title":"Done","source_kind":"web","timestamp":"2026-03-01"}`)
	for _, id := range []string{"area/z", "area/b"} {
		fm, _ := okf.ParseFrontmatter("type: Note\ntitle: N\nprovenance: [sources/2026-03-01-done]")
		if _, err := k.WriteConcept(okf.ConceptID(id), fm, "# N\n", ""); err != nil {
			t.Fatal(err)
		}
	}
	var out []struct {
		CitedBy    int      `json:"cited_by"`
		CitedByIDs []string `json:"cited_by_ids"`
	}
	if err := json.Unmarshal([]byte(callOK(t, s, "source_list", `{}`)), &out); err != nil {
		t.Fatal(err)
	}
	if len(out) != 1 || out[0].CitedBy != 2 || strings.Join(out[0].CitedByIDs, ",") != "area/b,area/z" {
		t.Fatalf("got %+v", out)
	}
}

// The pages citing one Source are found with concept_list on provenance
// (exact); source_list's scope is a prefix.
func TestCitingPagesOfOneSource(t *testing.T) {
	t.Parallel()
	k, s := sourceFixture(t, true)
	for _, m := range []string{"notes", "secret"} {
		if err := k.CreateMap(m, m, "", nil); err != nil {
			t.Fatal(err)
		}
	}
	const alpha, alphaTwo = "sources/2026-12-24-alpha", "sources/2026-12-24-alpha-two"
	reg := registerSource(t, s, `{"title":"Alpha","source_kind":"web","timestamp":"2026-12-24"}`)
	registerSource(t, s, `{"title":"Alpha two","source_kind":"web","timestamp":"2026-12-24"}`)
	callOK(t, s, "concept_patch", `{"id":"`+alpha+`","if_match":"`+reg["content_hash"].(string)+`","frontmatter":{"ingest_status":"ingested"}}`)
	for id, prov := range map[string]string{
		"notes/p1":  "[" + alpha + "]",
		"notes/p2":  alpha,
		"notes/p3":  "[" + alphaTwo + "]",
		"secret/p4": "[" + alpha + "]",
	} {
		fm, _ := okf.ParseFrontmatter("type: Note\ntitle: N\nprovenance: " + prov)
		if _, err := k.WriteConcept(okf.ConceptID(id), fm, "# N\n", ""); err != nil {
			t.Fatal(err)
		}
	}

	call := func(ctx context.Context, name, args string, out any) {
		t.Helper()
		res := s.callTool(ctx, name, json.RawMessage(args))
		if res.IsError {
			t.Fatalf("%s %s: %+v", name, args, res.Content)
		}
		if err := json.Unmarshal([]byte(res.Content[0].Text), out); err != nil {
			t.Fatal(err)
		}
	}
	citing := func(ctx context.Context) string {
		t.Helper()
		var out struct {
			Results []struct {
				ID string `json:"id"`
			} `json:"results"`
		}
		call(ctx, "concept_list", `{"where":["provenance=`+alpha+`"]}`, &out)
		var ids []string
		for _, r := range out.Results {
			ids = append(ids, r.ID)
		}
		return strings.Join(ids, ",")
	}
	type source struct {
		ID         string   `json:"id"`
		CitedByIDs []string `json:"cited_by_ids"`
	}
	sources := func(ctx context.Context, args string) map[string]string {
		t.Helper()
		var out []source
		call(ctx, "source_list", args, &out)
		got := map[string]string{}
		for _, src := range out {
			slices.Sort(src.CitedByIDs)
			got[src.ID] = strings.Join(src.CitedByIDs, ",")
		}
		return got
	}
	all := authLocalContext()
	narrow := restrictedContext(auth.Policy{Permissions: []auth.Permission{
		{KB: "docs", Maps: []string{"notes"}},
		{KB: "docs", Journals: []string{"sources"}},
	}})
	byScope := `{"status":"*","scope":"` + alpha + `"}`

	// AC-source-by-id-1
	if got := citing(all); got != "notes/p1,notes/p2,secret/p4" {
		t.Errorf("concept_list = %s", got)
	}
	// AC-source-by-id-2
	if got := citing(narrow); got != "notes/p1,notes/p2" {
		t.Errorf("narrowed concept_list = %s", got)
	}
	if got := sources(narrow, `{"status":"*","scope":"sources"}`)[alpha]; got != "notes/p1,notes/p2" {
		t.Errorf("narrowed cited_by_ids = %s", got)
	}
	// A narrowed token may pass only a map or journal name as scope.
	if res := s.callTool(narrow, "source_list", json.RawMessage(byScope)); !res.IsError || !strings.Contains(res.Content[0].Text, "outside_scope") {
		t.Errorf("narrowed source_list with a full-ID scope = %+v", res.Content)
	}
	// AC-source-by-id-3
	if got := sources(all, byScope); len(got) != 2 || got[alphaTwo] != "notes/p3" {
		t.Errorf("scope is a prefix, got %v", got)
	}
	// The default status hides the ingested Source.
	got := sources(all, `{}`)
	if _, ok := got[alpha]; ok || len(got) != 1 {
		t.Errorf("source_list {} = %v", got)
	}
}
