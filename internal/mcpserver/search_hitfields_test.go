package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/kbtest"
	"github.com/BeppeTemp/cartographer/internal/okf"
)

type hfHit struct {
	ID          string  `json:"id"`
	KB          string  `json:"kb"`
	Type        string  `json:"type"`
	Status      string  `json:"status"`
	Archived    bool    `json:"archived"`
	ContentHash string  `json:"content_hash"`
	Score       float64 `json:"score"`
}

func hfSearch(t *testing.T, s *Server, ctx context.Context, args string) ([]hfHit, string) {
	t.Helper()
	text, isErr := callJSON(t, s, ctx, "search", args)
	if isErr {
		t.Fatalf("search %s: %s", args, text)
	}
	var out struct {
		Results []hfHit `json:"results"`
	}
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatal(err)
	}
	return out.Results, text
}

func hfByID(hits []hfHit) map[string]hfHit {
	m := map[string]hfHit{}
	for _, h := range hits {
		m[h.ID] = h
	}
	return m
}

func hfFile(typ, status, body string) string {
	s := "---\ntype: " + typ + "\n"
	if status != "" {
		s += "status: " + status + "\n"
	}
	return s + "---\n" + body + "\n"
}

// hfSingleFiles is the pages of the single-KB tests: a decision with a status,
// a note without, an archived runbook, and a page whose frontmatter does not parse.
func hfSingleFiles() map[string]string {
	return map[string]string{
		"ops/dec.md":     hfFile("Decision", "active", "quokka decision"),
		"ops/note.md":    hfFile("Note", "", "quokka note"),
		"ops/old.md":     hfFile("Runbook", "archived", "quokka old runbook"),
		"ops/garbled.md": "---\ntype: [unclosed\nstatus: : :\n---\nquokka garbled page\n",
	}
}

// hfRig is a one-KB server on the backend mk gives, over files.
func hfRig(t *testing.T, mk func(*testing.T) Deps, files map[string]string) (*Server, *kb.KB) {
	t.Helper()
	k := kbtest.New(t)
	k.AuthName = "docs"
	for _, m := range []string{"ops", "hidden"} {
		if err := k.CreateMap(m, m, "map", nil); err != nil {
			t.Fatal(err)
		}
	}
	for rel, body := range files {
		writeKBFile(t, k, filepath.FromSlash(rel), body)
	}
	s := New("test")
	RegisterKBTools(s, k, mk(t))
	return s, k
}

// AC-search-hit-fields-1
// AC-search-hit-fields-3
func TestSearchHitFieldsSingleKB(t *testing.T) {
	lsBackends(t, func(t *testing.T, mk func(*testing.T) Deps) {
		s, _ := hfRig(t, mk, hfSingleFiles())
		hits, text := hfSearch(t, s, adminCtx, `{"query":"quokka","include_archived":true,"related":0}`)
		by := hfByID(hits)
		if d := by["ops/dec"]; d.Type != "Decision" || d.Status != "active" {
			t.Fatalf("decision hit = %+v", d)
		}
		if n := by["ops/note"]; n.Type != "Note" || n.Status != "" {
			t.Fatalf("note hit = %+v", n)
		}
		if o := by["ops/old"]; !o.Archived || o.Status != "archived" || o.Type != "Runbook" {
			t.Fatalf("archived hit = %+v", o)
		}
		var raw struct {
			Results []map[string]json.RawMessage `json:"results"`
		}
		if err := json.Unmarshal([]byte(text), &raw); err != nil {
			t.Fatal(err)
		}
		for _, r := range raw.Results {
			var id string
			_ = json.Unmarshal(r["id"], &id)
			if _, has := r["content_hash"]; has {
				t.Errorf("%s: content_hash without with_hash", id)
			}
			if _, has := r["status"]; has != (id == "ops/dec" || id == "ops/old") {
				t.Errorf("%s: status key present = %v", id, has)
			}
			if id == "ops/garbled" {
				if _, has := r["type"]; has {
					t.Errorf("an unparseable page has a type: %s", text)
				}
			}
		}
	})
}

// AC-search-hit-fields-8
func TestSearchWithoutWithHashHasNoHash(t *testing.T) {
	s, _ := graphToolKBWithKB(t, hfSingleFiles())
	for _, args := range []string{`{"query":"quokka"}`, `{"query":"quokka","with_hash":false}`} {
		hits, text := hfSearch(t, s, adminCtx, args)
		if len(hits) == 0 || strings.Contains(text, "content_hash") {
			t.Fatalf("%s: %s", args, text)
		}
	}
	a, _ := callJSON(t, s, adminCtx, "search", `{"query":"quokka"}`)
	b, _ := callJSON(t, s, adminCtx, "search", `{"query":"quokka","with_hash":false}`)
	if a != b {
		t.Fatalf("with_hash:false changes the answer:\n%s\n%s", a, b)
	}
}

// AC-search-hit-fields-9
func TestSearchWithHashIsConceptReadsHash(t *testing.T) {
	lsBackends(t, func(t *testing.T, mk func(*testing.T) Deps) {
		s, _ := hfRig(t, mk, hfSingleFiles())
		hits, _ := hfSearch(t, s, adminCtx, `{"query":"quokka","with_hash":true}`)
		if len(hits) == 0 {
			t.Fatal("no hits")
		}
		for _, h := range hits {
			text, isErr := callJSON(t, s, adminCtx, "concept_read", `{"id":"`+h.ID+`"}`)
			if isErr {
				t.Fatal(text)
			}
			want, _ := decodeJSON(t, text)["content_hash"].(string)
			if want == "" || h.ContentHash != want {
				t.Fatalf("%s: hash %q, concept_read %q", h.ID, h.ContentHash, want)
			}
		}
		by := hfByID(hits)
		h := by["ops/note"].ContentHash
		if text, isErr := callJSON(t, s, adminCtx, "concept_patch", `{"id":"ops/note","if_match":"stale","frontmatter":{"owner":"user"}}`); !isErr || !strings.Contains(text, "stale_write") {
			t.Fatalf("a stale if_match: %s", text)
		}
		if text, isErr := callJSON(t, s, adminCtx, "concept_patch", `{"id":"ops/note","if_match":"`+h+`","frontmatter":{"owner":"user"}}`); isErr {
			t.Fatalf("the search hash is refused as if_match: %s", text)
		}
	})
}

// AC-search-hit-fields-4
func TestSearchHitFieldsPartialReader(t *testing.T) {
	files := hfSingleFiles()
	files["hidden/secret.md"] = hfFile("Secret", "active", "quokka hidden")
	s, _ := graphToolKBWithKB(t, files)
	hits, text := hfSearch(t, s, narrowCtx, `{"query":"quokka","with_hash":true}`)
	by := hfByID(hits)
	if _, ok := by["hidden/secret"]; ok || strings.Contains(text, "hidden/secret") {
		t.Fatalf("a page the caller cannot read is in the answer: %s", text)
	}
	if d := by["ops/dec"]; d.Type != "Decision" || d.Status != "active" || d.ContentHash == "" || d.Score != 0 {
		t.Fatalf("decision hit for a partial reader = %+v", d)
	}
}

// AC-search-hit-fields-11
func TestFillContentHashesPageVanished(t *testing.T) {
	_, k := graphToolKBWithKB(t, hfSingleFiles())
	hits := []searchHit{{ID: "ops/gone"}, {ID: "ops/note"}}
	if err := fillContentHashes(context.Background(), k, hits); err != nil {
		t.Fatal(err)
	}
	c, err := k.ReadConcept(okf.ConceptID("ops/note"))
	if err != nil {
		t.Fatal(err)
	}
	if hits[0].ContentHash != "" || hits[1].ContentHash != c.ContentHash || c.ContentHash == "" {
		t.Fatalf("hits = %+v", hits)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := fillContentHashes(ctx, k, hits); err == nil {
		t.Fatal("a cancelled hash step answered")
	}
}

// AC-search-hit-fields-5: the hash step reads files, never the graph cache,
// and the type and status come from the lookup the hit already makes.
func TestSearchHitFieldsAddNoFacetLookups(t *testing.T) {
	s, k := graphToolKBWithKB(t, hfSingleFiles())
	count := func(args string) int {
		before := k.GraphFacetLookups()
		hfSearch(t, s, adminCtx, args)
		return k.GraphFacetLookups() - before
	}
	count(`{"query":"quokka"}`) // warm the caches
	plain, hashed := count(`{"query":"quokka"}`), count(`{"query":"quokka","with_hash":true}`)
	if plain != hashed {
		t.Fatalf("with_hash adds facet lookups: %d against %d", hashed, plain)
	}
}

// AC-search-hit-fields-15
func TestAPISearchHitIsSearchHitWithoutContentHash(t *testing.T) {
	fields := func(v interface{}) []string {
		var out []string
		rt := reflect.TypeOf(v)
		for i := 0; i < rt.NumField(); i++ {
			out = append(out, rt.Field(i).Name+" "+rt.Field(i).Type.String()+" "+rt.Field(i).Tag.Get("json"))
		}
		return out
	}
	var want []string
	for _, f := range fields(searchHit{}) {
		if !strings.Contains(f, "content_hash") {
			want = append(want, f)
		}
	}
	if got := fields(apiSearchHit{}); !reflect.DeepEqual(got, want) {
		t.Fatalf("apiSearchHit fields:\n%v\nsearchHit minus content_hash:\n%v", got, want)
	}
}

// AC-search-hit-fields-2
// AC-search-hit-fields-10
func TestSearchHitFieldsInOwnKB(t *testing.T) {
	lsBackends(t, func(t *testing.T, mk func(*testing.T) Deps) {
		f := newSTRig(t, mk, stRigOpts{topo: stTree})
		status := map[string]string{"kb-a": "active", "kb-b": "draft", "kb-c": ""}
		for n, st := range status {
			k := f.byName[n]
			_ = k.CreateMap("ops", "ops", "map", nil)
			writeKBFile(t, k, "ops/shared.md", hfFile("Note-"+n, st, "quokka shared page of "+n))
		}
		ctx := inSet(lineageAdmin(), "kb-a", "kb-b", "kb-c", "kb-d")
		for _, args := range []string{
			`{"query":"quokka","subtree":true,"with_hash":true}`,
			`{"query":"quokka","wide":true,"with_hash":true}`,
		} {
			hits, text := hfSearch(t, f.srv["kb-a"], ctx, args)
			seen := 0
			for _, h := range hits {
				if h.ID != "ops/shared" {
					continue
				}
				seen++
				if h.Type != "Note-"+h.KB || h.Status != status[h.KB] {
					t.Fatalf("%s: hit of %s = %+v", args, h.KB, h)
				}
				rd, isErr := callJSON(t, f.srv[h.KB], lineageAdmin(), "concept_read", `{"id":"ops/shared"}`)
				if isErr {
					t.Fatal(rd)
				}
				if want, _ := decodeJSON(t, rd)["content_hash"].(string); want == "" || want != h.ContentHash {
					t.Fatalf("%s: hash of %s = %q, its own page has %q", args, h.KB, h.ContentHash, want)
				}
			}
			if seen != 3 {
				t.Fatalf("%s: %d shared hits: %s", args, seen, text)
			}
		}
		// Only the kept hits are in the answer, and each carries its hash.
		hits, _ := hfSearch(t, f.srv["kb-a"], ctx, `{"query":"quokka","subtree":true,"with_hash":true,"limit":2}`)
		if len(hits) != 2 {
			t.Fatalf("limit 2 kept %d hits", len(hits))
		}
		for _, h := range hits {
			if h.ContentHash == "" {
				t.Fatalf("a kept hit has no hash: %+v", h)
			}
		}
		// lineage reaches its own kinds of KB through the same path.
		lin, _ := hfSearch(t, f.srv["kb-a"], ctx, `{"query":"quokka","lineage":true,"with_hash":true}`)
		for _, h := range lin {
			if h.ContentHash == "" || h.Type == "" {
				t.Fatalf("lineage hit = %+v", h)
			}
		}
	})
}

// hfCountHashReads counts the pages the hash step reads while fn runs.
func hfCountHashReads(t *testing.T, fn func()) int {
	t.Helper()
	n := 0
	onContentHashRead = func(string) { n++ }
	t.Cleanup(func() { onContentHashRead = nil })
	fn()
	onContentHashRead = nil
	return n
}

// AC-search-hit-fields-10: only the kept hits are read, on the single-KB path.
func TestSearchHashReadsOnlyKeptHitsSingleKB(t *testing.T) {
	files := map[string]string{}
	for i := 0; i < 8; i++ {
		files[fmt.Sprintf("ops/p%d.md", i)] = hfFile("Note", "", "quokka page")
	}
	s, _ := graphToolKBWithKB(t, files)
	if n := hfCountHashReads(t, func() {
		hits, _ := hfSearch(t, s, adminCtx, `{"query":"quokka","with_hash":true,"limit":3}`)
		if len(hits) != 3 {
			t.Fatalf("%d hits", len(hits))
		}
	}); n != 3 {
		t.Fatalf("limit 3 read %d pages", n)
	}
	if n := hfCountHashReads(t, func() { hfSearch(t, s, adminCtx, `{"query":"quokka","limit":3}`) }); n != 0 {
		t.Fatalf("a search without with_hash read %d pages", n)
	}
}

// with_hash reads at most searchHashMaxHits pages whatever the limit, and the
// answer says the rest carry no hash.
func TestSearchHashIsBoundedSingleKB(t *testing.T) {
	files := map[string]string{}
	total := searchHashMaxHits + 5
	for i := 0; i < total; i++ {
		files[fmt.Sprintf("ops/p%03d.md", i)] = hfFile("Note", "", "quokka page")
	}
	s, _ := graphToolKBWithKB(t, files)
	var hits []hfHit
	var text string
	n := hfCountHashReads(t, func() {
		hits, text = hfSearch(t, s, adminCtx, fmt.Sprintf(`{"query":"quokka","with_hash":true,"limit":%d,"related":0}`, total+50))
	})
	if len(hits) != total || n != searchHashMaxHits {
		t.Fatalf("%d hits, %d reads", len(hits), n)
	}
	hashed := 0
	for _, h := range hits {
		if h.ContentHash != "" {
			hashed++
		}
	}
	if hashed != searchHashMaxHits || !strings.Contains(text, "with_hash covers the first") {
		t.Fatalf("%d hashed, answer: %.300s", hashed, text)
	}
}

// type and status are capped, on a rune boundary.
func TestSearchHitFacetsAreCapped(t *testing.T) {
	long := strings.Repeat("é", 100) // 200 bytes, two per rune
	s, _ := graphToolKBWithKB(t, map[string]string{"ops/long.md": hfFile(long, long, "quokka long facets")})
	hits, _ := hfSearch(t, s, adminCtx, `{"query":"quokka","related":0}`)
	if len(hits) != 1 {
		t.Fatalf("%d hits", len(hits))
	}
	for _, v := range []string{hits[0].Type, hits[0].Status} {
		if len(v) != searchFacetMaxBytes || !strings.HasPrefix(long, v) {
			t.Fatalf("facet %q is %d bytes", v, len(v))
		}
	}
	if got := capFacet("a" + strings.Repeat("é", 40)); len(got) != 63 {
		t.Fatalf("cut inside a rune: %d bytes", len(got))
	}
}

// hfLineageRig is the tree of three KBs with one quokka page each, and a
// second one in kb-b that the vanished-page test removes.
func hfLineageRig(t *testing.T, mk func(*testing.T) Deps) (*relFixture, context.Context) {
	t.Helper()
	f := newSTRig(t, mk, stRigOpts{topo: stTree})
	for _, n := range []string{"kb-a", "kb-b", "kb-c"} {
		k := f.byName[n]
		_ = k.CreateMap("ops", "ops", "map", nil)
		writeKBFile(t, k, "ops/shared-"+n+".md", hfFile("Note", "", "quokka shared page of "+n))
	}
	writeKBFile(t, f.byName["kb-b"], "ops/vanish.md", hfFile("Note", "", "quokka vanishing page"))
	return f, inSet(lineageAdmin(), "kb-a", "kb-b", "kb-c", "kb-d")
}

// AC-search-hit-fields-10: only the kept hits are read, on the lineage path.
func TestSearchHashReadsOnlyKeptHitsLineage(t *testing.T) {
	lsBackends(t, func(t *testing.T, mk func(*testing.T) Deps) {
		f, ctx := hfLineageRig(t, mk)
		if n := hfCountHashReads(t, func() {
			hits, _ := hfSearch(t, f.srv["kb-a"], ctx, `{"query":"quokka","subtree":true,"with_hash":true,"limit":3}`)
			if len(hits) != 3 {
				t.Fatalf("%d hits", len(hits))
			}
		}); n != 3 {
			t.Fatalf("limit 3 read %d pages", n)
		}
	})
}

// AC-search-hit-fields-11, through search on the lineage path: a page removed
// between the ranking and the hash step keeps its hit without a hash.
func TestSearchHashPageVanishedLineage(t *testing.T) {
	lsBackends(t, func(t *testing.T, mk func(*testing.T) Deps) {
		f, ctx := hfLineageRig(t, mk)
		path := filepath.Join(f.byName["kb-b"].DataRoot(), "ops", "vanish.md")
		onContentHashRead = func(string) { _ = os.Remove(path) }
		t.Cleanup(func() { onContentHashRead = nil })
		hits, text := hfSearch(t, f.srv["kb-a"], ctx, `{"query":"quokka","subtree":true,"with_hash":true}`)
		seen := false
		for _, h := range hits {
			if h.ID == "ops/vanish" {
				seen = true
				if h.ContentHash != "" {
					t.Fatalf("a removed page has a hash: %+v", h)
				}
			} else if h.ContentHash == "" {
				t.Fatalf("hit without hash: %+v", h)
			}
		}
		if !seen {
			t.Fatalf("the hit of the removed page is gone: %s", text)
		}
	})
}

// AC-search-hit-fields-11, through search on the lineage path: a cancelled
// call answers the context error, not a partial list.
func TestSearchHashCancelledLineage(t *testing.T) {
	lsBackends(t, func(t *testing.T, mk func(*testing.T) Deps) {
		f, ctx := hfLineageRig(t, mk)
		cctx, cancel := context.WithCancel(ctx)
		defer cancel()
		onContentHashRead = func(string) { cancel() }
		t.Cleanup(func() { onContentHashRead = nil })
		text, isErr := callJSON(t, f.srv["kb-a"], cctx, "search", `{"query":"quokka","subtree":true,"with_hash":true}`)
		if !isErr || !strings.Contains(text, "context canceled") {
			t.Fatalf("a cancelled search answered (error %v): %.300s", isErr, text)
		}
	})
}
