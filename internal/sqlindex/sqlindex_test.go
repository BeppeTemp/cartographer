package sqlindex

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/search"
)

func TestOpenClose(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	ix, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := ix.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func TestUpsertAndSearchFTS(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	ix, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer ix.Close()

	if err := ix.Upsert("archive/container", "hash1", "homelab kubernetes setup", ""); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	if err := ix.Upsert("archive/networking", "hash2", "network config vlan", ""); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	if err := ix.Upsert("services/keycloak", "hash3", "keycloak sso setup", ""); err != nil {
		t.Fatalf("Upsert: %v", err)
	}

	// Search for a trigram substring.
	hits, err := ix.SearchFTS("kuber", "", 10)
	if err != nil {
		t.Fatalf("SearchFTS: %v", err)
	}
	if len(hits) != 1 {
		t.Fatalf("expected 1 hit for 'kuber', got %d", len(hits))
	}
	if hits[0].ID != "archive/container" {
		t.Fatalf("expected 'archive/container', got %q", hits[0].ID)
	}

	// Search with scope filter.
	hits, err = ix.SearchFTS("setup", "services/", 10)
	if err != nil {
		t.Fatalf("SearchFTS scoped: %v", err)
	}
	if len(hits) != 1 {
		t.Fatalf("expected 1 scoped hit, got %d", len(hits))
	}
	if hits[0].ID != "services/keycloak" {
		t.Fatalf("expected 'services/keycloak', got %q", hits[0].ID)
	}

	// Search with no match.
	hits, err = ix.SearchFTS("zzznotfound", "", 10)
	if err != nil {
		t.Fatalf("SearchFTS no match: %v", err)
	}
	if len(hits) != 0 {
		t.Fatalf("expected 0 hits, got %d", len(hits))
	}

	// Count.
	n, err := ix.Count()
	if err != nil {
		t.Fatalf("Count: %v", err)
	}
	if n != 3 {
		t.Fatalf("expected count=3, got %d", n)
	}
}

func TestSearchFTS_MultiTermFallback(t *testing.T) {
	ix, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer ix.Close()
	if err := ix.Upsert("both", "h1", "karpenter handles cluster downscaler work", ""); err != nil {
		t.Fatalf("Upsert both: %v", err)
	}
	if err := ix.Upsert("first", "h2", "karpenter provisions nodes", ""); err != nil {
		t.Fatalf("Upsert first: %v", err)
	}
	if err := ix.Upsert("second", "h3", "downscaler schedules maintenance", ""); err != nil {
		t.Fatalf("Upsert second: %v", err)
	}

	hits, err := ix.SearchFTS("karpenter downscaler", "", 10)
	if err != nil {
		t.Fatalf("SearchFTS AND: %v", err)
	}
	if len(hits) != 3 || hits[0].ID != "both" || hits[0].Partial || !hits[1].Partial || !hits[2].Partial {
		t.Fatalf("AND search got %+v, want both first, then partial hits", hits)
	}

	hits, err = ix.SearchFTS("provisions maintenance", "", 10)
	if err != nil {
		t.Fatalf("SearchFTS OR fallback: %v", err)
	}
	if len(hits) != 2 {
		t.Fatalf("OR fallback got %+v, want 2 hits", hits)
	}
}

func TestSearchFTSFilteredFillsLimitAcrossHiddenPages(t *testing.T) {
	ix, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	for i := 0; i < ftsSearchBatch+1; i++ {
		if err := ix.Upsert(fmt.Sprintf("hidden/%03d", i), fmt.Sprintf("h%d", i), "needle needle", ""); err != nil {
			t.Fatal(err)
		}
	}
	if err := ix.Upsert("visible", "visible", "needle", ""); err != nil {
		t.Fatal(err)
	}
	hits, err := ix.SearchFTSFiltered("needle", "", 1, func(id string) bool { return !strings.HasPrefix(id, "hidden/") })
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0].ID != "visible" {
		t.Fatalf("filtered FTS hits = %+v, want visible", hits)
	}
}

func TestSearchFTS_ShortTokensAndSingleTerm(t *testing.T) {
	ix, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer ix.Close()
	if err := ix.Upsert("c", "h", "api gateway kubernetes", ""); err != nil {
		t.Fatalf("Upsert: %v", err)
	}

	hits, err := ix.SearchFTS("an kubernetes", "", 10)
	if err != nil {
		t.Fatalf("SearchFTS short token: %v", err)
	}
	if len(hits) != 1 || hits[0].ID != "c" {
		t.Fatalf("short-token search got %+v, want c", hits)
	}
	hits, err = ix.SearchFTS("api", "", 10)
	if err != nil {
		t.Fatalf("SearchFTS single term: %v", err)
	}
	if len(hits) != 1 || hits[0].ID != "c" {
		t.Fatalf("single-term search got %+v, want c", hits)
	}
}

func TestUpsertUpdate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	ix, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer ix.Close()

	if err := ix.Upsert("concept/a", "hash-v1", "old content", ""); err != nil {
		t.Fatalf("Upsert v1: %v", err)
	}
	if err := ix.Upsert("concept/a", "hash-v2", "new content rewritten", ""); err != nil {
		t.Fatalf("Upsert v2: %v", err)
	}

	hits, err := ix.SearchFTS("rewritten", "", 10)
	if err != nil {
		t.Fatalf("SearchFTS after update: %v", err)
	}
	if len(hits) != 1 {
		t.Fatalf("expected 1 hit for 'rewritten', got %d", len(hits))
	}
	if hits[0].ID != "concept/a" {
		t.Fatalf("expected 'concept/a', got %q", hits[0].ID)
	}

	// Old content should not appear.
	hits, err = ix.SearchFTS("old", "", 10)
	if err != nil {
		t.Fatalf("SearchFTS old: %v", err)
	}
	if len(hits) != 0 {
		t.Fatalf("expected 0 hits for 'old', got %d", len(hits))
	}
}

func TestAllHashes(t *testing.T) {
	ix, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	if err := ix.Upsert("a", "hash-a", "alpha", ""); err != nil {
		t.Fatal(err)
	}
	if err := ix.Upsert("b", "hash-b", "beta", ""); err != nil {
		t.Fatal(err)
	}
	hashes, err := ix.AllHashes()
	if err != nil {
		t.Fatal(err)
	}
	if len(hashes) != 2 || hashes["a"] != "hash-a" || hashes["b"] != "hash-b" {
		t.Fatalf("AllHashes = %#v", hashes)
	}
}

func TestEmptySearch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	ix, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer ix.Close()

	// Empty query should return nil, no error.
	hits, err := ix.SearchFTS("", "", 10)
	if err != nil {
		t.Fatalf("SearchFTS empty: %v", err)
	}
	if hits != nil {
		t.Fatal("expected nil for empty query")
	}

	hits, err = ix.SearchFTS("   ", "", 10)
	if err != nil {
		t.Fatalf("SearchFTS whitespace: %v", err)
	}
	if hits != nil {
		t.Fatal("expected nil for whitespace query")
	}
}

func TestSearchQuotesSanitization(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	ix, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer ix.Close()

	if err := ix.Upsert("c", "h", `text with "quotes" inside`, ""); err != nil {
		t.Fatalf("Upsert: %v", err)
	}

	// Search with quotes in query should be sanitized and still match.
	hits, err := ix.SearchFTS(`"quotes"`, "", 10)
	if err != nil {
		t.Fatalf("SearchFTS with quotes: %v", err)
	}
	if len(hits) != 1 {
		t.Fatalf("expected 1 hit, got %d", len(hits))
	}
}

// TestSearchFTS_Snippet verifies that SearchFTS (D70) returns a non-empty
// excerpt around the match, produced by FTS5's native snippet() function.
func TestSearchFTS_Snippet(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	ix, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer ix.Close()

	body := "Filler text before the term, then kubernetes shows up right here in the middle, and then more filler text after it, so that the body of the concept runs well past the two hundred characters the snippet budget allows."
	if err := ix.Upsert("archive/container", "hash1", body, ""); err != nil {
		t.Fatalf("Upsert: %v", err)
	}

	hits, err := ix.SearchFTS("kubernetes", "", 10)
	if err != nil {
		t.Fatalf("SearchFTS: %v", err)
	}
	if len(hits) != 1 {
		t.Fatalf("expected 1 hit, got %d", len(hits))
	}
	if hits[0].Snippet == "" {
		t.Fatal("expected non-empty snippet")
	}
	if !strings.Contains(hits[0].Snippet, "kubernetes") {
		t.Errorf("expected snippet to contain the match, got %q", hits[0].Snippet)
	}
	if len(hits[0].Snippet) >= len(body) {
		t.Errorf("expected snippet shorter than full body (%d chars), got %d: %q", len(body), len(hits[0].Snippet), hits[0].Snippet)
	}
}

// D135 invariant 3: a database created before the removal still carries an
// embeddings table. Opening it must not be an error, and ordinary keyword
// indexing and search must keep working against it — no operator migration.
func TestOpenDatabaseWithLegacyEmbeddingsTable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")

	ix, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	// Recreate the pre-D135 table with a row in it, as an old server left it.
	if _, err := ix.db.Exec(`CREATE TABLE IF NOT EXISTS embeddings (
		id TEXT PRIMARY KEY, content_hash TEXT NOT NULL, model TEXT NOT NULL, vec BLOB NOT NULL)`); err != nil {
		t.Fatalf("create legacy embeddings table: %v", err)
	}
	if _, err := ix.db.Exec(`INSERT INTO embeddings(id, content_hash, model, vec) VALUES(?,?,?,?)`,
		"notes/legacy", "hash-legacy", "nomic-embed-text", []byte{1, 2, 3, 4, 5, 6, 7, 8}); err != nil {
		t.Fatalf("insert legacy embedding: %v", err)
	}
	if err := ix.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	reopened, err := Open(path)
	if err != nil {
		t.Fatalf("reopen a database with an embeddings table: %v", err)
	}
	defer reopened.Close()

	if err := reopened.Upsert("notes/legacy", "hash-legacy", "the legacy concept body", ""); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	hits, err := reopened.SearchFTS("legacy", "", 10)
	if err != nil {
		t.Fatalf("SearchFTS: %v", err)
	}
	if len(hits) != 1 || hits[0].ID != "notes/legacy" {
		t.Fatalf("SearchFTS = %+v, want the single legacy concept", hits)
	}
	if err := reopened.Delete("notes/legacy"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
}

// TestSearchFTSScopeTreatsLikeMetacharactersLiterally pins the SQL backend to
// the same prefix semantics the in-memory index documents ("only concepts
// whose id starts with scope"). Concept IDs are file paths, so "_" is ordinary
// and "%" is legal; before likePrefixPattern both were LIKE wildcards, so a
// scope like "maps_a/" also matched "mapsXa/" and those stray rows ate the
// caller's LIMIT.
func TestSearchFTSScopeTreatsLikeMetacharactersLiterally(t *testing.T) {
	cases := []struct {
		name    string
		scope   string
		inScope string
		outside string
	}{
		{"underscore", "maps_a/", "maps_a/one", "mapsXa/two"},
		{"percent", "maps%b/", "maps%b/one", "mapsZZb/two"},
		{"backslash", `maps\c/`, `maps\c/one`, "mapsQc/two"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ix, err := Open(filepath.Join(t.TempDir(), "index.db"))
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			defer ix.Close()
			if err := ix.Upsert(tc.inScope, "h1", "alpha bravo charlie", ""); err != nil {
				t.Fatalf("Upsert: %v", err)
			}
			if err := ix.Upsert(tc.outside, "h2", "alpha bravo charlie", ""); err != nil {
				t.Fatalf("Upsert: %v", err)
			}

			hits, err := ix.SearchFTS("alpha", tc.scope, 10)
			if err != nil {
				t.Fatalf("SearchFTS: %v", err)
			}
			if len(hits) != 1 || hits[0].ID != tc.inScope {
				t.Fatalf("scope %q: want exactly [%s], got %v", tc.scope, tc.inScope, hits)
			}
		})
	}
}

func TestSearchFTS_OrFloor(t *testing.T) {
	ix, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer ix.Close()
	for id, body := range map[string]string{
		"full": "alphaterm betaterm gammaterm",
		"p1":   "alphaterm alphaterm alphaterm alphaterm",
		"p2":   "betaterm betaterm betaterm betaterm",
	} {
		if err := ix.Upsert(id, "h-"+id, body, ""); err != nil {
			t.Fatal(err)
		}
	}
	hits, err := ix.SearchFTS("alphaterm betaterm", "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 3 || hits[0].ID != "full" || hits[0].Partial || !hits[1].Partial || !hits[2].Partial {
		t.Fatalf("one AND hit: got %+v", hits)
	}
	// A limit under the floor still runs the pass and cuts at the end.
	hits, err = ix.SearchFTS("alphaterm betaterm", "", 1)
	if err != nil || len(hits) != 1 || hits[0].ID != "full" || hits[0].Partial {
		t.Fatalf("limit 1: got %+v, %v", hits, err)
	}
	for _, id := range []string{"full2", "full3"} {
		if err := ix.Upsert(id, "h-"+id, "alphaterm betaterm "+id, ""); err != nil {
			t.Fatal(err)
		}
	}
	hits, err = ix.SearchFTS("alphaterm betaterm", "", 10)
	if err != nil || len(hits) != 3 {
		t.Fatalf("three AND hits: got %+v, %v", hits, err)
	}
	for _, h := range hits {
		if h.Partial {
			t.Fatalf("partial with 3 AND hits: %+v", hits)
		}
	}
}

// The same fixtures on both backends: same ids in the same classes.
//
// AC-search-stopwords-9
// AC-search-stopwords-10
// AC-search-stopwords-11
// AC-search-stopwords-12
func TestOrPassStopwordsParity(t *testing.T) {
	t.Parallel()
	ix, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer ix.Close()
	mem := search.New()
	for id, body := range map[string]string{
		"rotate": "rotate the certificates of the gateway",
		"other":  "other things gather there",
		"noise":  "how come we do the thing per day",
		"env":    "dev",
	} {
		if err := ix.Upsert(id, id, body, ""); err != nil {
			t.Fatal(err)
		}
		mem.Add(id, body)
	}
	for _, c := range []struct {
		query, lang string
		want        []string
	}{
		{"how rotate the certificates", "", []string{"rotate:true"}},
		{"rotate gateway nowhere", "", []string{"rotate:true"}},
		// All stopwords: unchanged. No page holds either as a mere substring.
		{"how should", "", []string{"noise:true"}},
		{"the certificates", "", []string{"rotate:false"}},
		{"come per certificates", "it", []string{"rotate:true"}},
		{"come per certificates", "", []string{"noise:true", "rotate:true"}},
		{"come the certificates", "de", []string{"noise:true", "rotate:true"}},
		// "dev" is a content word, not the elided Italian one.
		{"dev nowhere", "it", []string{"env:true"}},
	} {
		view := ix.WithLanguage(c.lang).WithContext(t.Context())
		ranked, err := view.SearchFTS(c.query, "", 10)
		if err != nil {
			t.Fatal(err)
		}
		readable, err := view.SearchFTSReadable(c.query, "", 10, nil)
		if err != nil {
			t.Fatal(err)
		}
		var inMemory []string
		for _, h := range mem.WithLanguage(c.lang).Search(c.query, "", 10) {
			inMemory = append(inMemory, fmt.Sprintf("%s:%v", h.ID, h.Partial))
		}
		slices.Sort(inMemory)
		for name, got := range map[string][]string{"ranked": hitClasses(ranked), "readable": hitClasses(readable), "memory": inMemory} {
			if !slices.Equal(got, c.want) {
				t.Errorf("%s %q lang %q = %v, want %v", name, c.query, c.lang, got, c.want)
			}
		}
	}
	// Outside the table, the backends differ: "the" is a substring of "other"
	// for the trigram tokenizer only.
	hits, err := ix.SearchFTS("how the", "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := hitClasses(hits), []string{"noise:false", "other:true", "rotate:true"}; !slices.Equal(got, want) {
		t.Errorf("substring case = %v, want %v", got, want)
	}
}

func hitClasses(hits []Hit) []string {
	var out []string
	for _, h := range hits {
		out = append(out, fmt.Sprintf("%s:%v", h.ID, h.Partial))
	}
	slices.Sort(out)
	return out
}

const sectionsDoc = "---\ntype: Runbook\ntitle: Gateway\n---\nIntro.\n\n## Install\nrun the installer and wait\n\n## Rollback\nrestore the snapshot, then restart the rollback worker\n"

func TestBestSection(t *testing.T) {
	ix, err := Open(filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	if err := ix.Upsert("ops/gw", "h1", sectionsDoc, ""); err != nil {
		t.Fatal(err)
	}
	h, snip, ok, err := ix.BestSection("ops/gw", "snapshot rollback")
	if err != nil || !ok || h != "## Rollback" {
		t.Fatalf("BestSection = %q %q %v %v, want ## Rollback", h, snip, ok, err)
	}
	if !strings.Contains(snip, "snapshot") || strings.ContainsAny(snip, "\x01\x02") {
		t.Errorf("snippet = %q, want the section excerpt without match marks", snip)
	}
	// A title-only match (frontmatter title, not a section) names nothing.
	if _, _, ok, _ := ix.BestSection("ops/gw", "gateway"); ok {
		t.Error("a title-only match must not name a section")
	}
	// Terms under three characters match nothing; another id has no sections.
	if _, _, ok, _ := ix.BestSection("ops/gw", "to"); ok {
		t.Error("short terms must match nothing")
	}
	if _, _, ok, _ := ix.BestSection("ops/other", "snapshot"); ok {
		t.Error("an unindexed id has no section")
	}

	// Re-upsert replaces the sections; Delete removes them.
	if err := ix.Upsert("ops/gw", "h2", "---\ntitle: Gateway\n---\n## Fresh\nsnapshot of a new kind\n", ""); err != nil {
		t.Fatal(err)
	}
	if h, _, ok, _ := ix.BestSection("ops/gw", "snapshot"); !ok || h != "## Fresh" {
		t.Errorf("after re-upsert got %q %v, want ## Fresh", h, ok)
	}
	if _, _, ok, _ := ix.BestSection("ops/gw", "installer"); ok {
		t.Error("a replaced section must be gone")
	}
	if err := ix.Delete("ops/gw"); err != nil {
		t.Fatal(err)
	}
	if _, _, ok, _ := ix.BestSection("ops/gw", "snapshot"); ok {
		t.Error("Delete must remove the sections")
	}
}

// A version-3 database has no sections_fts: opening it migrates to the current
// version, empties concepts so the reconciliation reindexes, and a reopen
// changes nothing.
func TestMigrateFromVersion3(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v3.db")
	ix, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := ix.Upsert("ops/gw", "h1", sectionsDoc, ""); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`DROP TABLE sections_fts`, `PRAGMA user_version = 3`} {
		if _, err := ix.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	ix.Close()

	ix, err = Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	var v int
	if err := ix.db.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil || v != schemaVersion {
		t.Fatalf("user_version = %d %v, want %d", v, err, schemaVersion)
	}
	if n, _ := ix.Count(); n != 0 {
		t.Fatalf("Count = %d, want 0 after migration", n)
	}
	if _, _, ok, err := ix.BestSection("ops/gw", "snapshot"); ok || err != nil {
		t.Fatalf("BestSection = %v %v, want none and no error", ok, err)
	}
	if err := ix.Upsert("ops/gw", "h1", sectionsDoc, ""); err != nil {
		t.Fatal(err)
	}
	ix.Close()

	// A reopen at the current version is idempotent: it keeps the reindexed data.
	ix, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	if n, _ := ix.Count(); n != 1 {
		t.Fatalf("a reopen at the current version emptied the index: %d", n)
	}
	if h, _, ok, _ := ix.BestSection("ops/gw", "snapshot"); !ok || h != "## Rollback" {
		t.Fatalf("after reopen got %q %v", h, ok)
	}
}

// The FTS and the in-memory backends must name the same section for ordinary
// queries (D1207): search.BestSection is the fallback of BestSection.
func TestBestSectionParityWithInMemory(t *testing.T) {
	ix, err := Open(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	doc := "---\ntitle: Parity\n---\nIntro.\n\n## Install\nrun the installer, then verify the installer log\n\n## Rollback\nrestore the snapshot and restart the worker\n\n## Contacts\nask the platform team about escalation\n"
	if err := ix.Upsert("ops/p", "h", doc, ""); err != nil {
		t.Fatal(err)
	}
	body := search.SplitFields(doc).Body
	for _, q := range []string{"installer", "snapshot worker", "escalation team", "rollback", "platform"} {
		h, _, ok, err := ix.BestSection("ops/p", q)
		mem, memOK := search.BestSection(body, q)
		if err != nil || ok != memOK || h != mem.Heading {
			t.Errorf("query %q: fts %q/%v, memory %q/%v (err %v)", q, h, ok, mem.Heading, memOK, err)
		}
	}
}

// #1276: the write-time lookup asks for ids only; the same hits come back in
// the same order, with no excerpt computed.
func TestSearchFTSIDsMatchesSearchWithoutSnippets(t *testing.T) {
	ix := openTest(t)
	mustUpsert(t, ix, "notes/a", "---\ntype: Note\ntitle: A\n---\nThe nightly job copies the data to the backup host.\n")
	mustUpsert(t, ix, "notes/b", "---\ntype: Note\ntitle: B\n---\nThe nightly job copies the data to the backup host, twice.\n")
	full, err := ix.SearchFTS("nightly job copies", "", 10)
	if err != nil || len(full) != 2 {
		t.Fatalf("SearchFTS = %+v, %v", full, err)
	}
	ids, err := ix.SearchFTSIDs("nightly job copies", "", 10, nil)
	if err != nil || len(ids) != len(full) {
		t.Fatalf("SearchFTSIDs = %+v, %v", ids, err)
	}
	for i := range ids {
		if ids[i].ID != full[i].ID || ids[i].Snippet != "" || full[i].Snippet == "" {
			t.Fatalf("hit %d: ids=%+v full=%+v", i, ids[i], full[i])
		}
	}
	scoped, err := ix.SearchFTSIDs("nightly job copies", "notes/a", 10, nil)
	if err != nil || len(scoped) != 1 || scoped[0].ID != "notes/a" {
		t.Fatalf("scoped = %+v, %v", scoped, err)
	}
}

// A caller who reads part of a KB takes the readable matches in one unranked
// pass: no ranked OFFSET page is read however many concepts match, the hits
// come in id order, the limit keeps the first readable ones by id, and a
// concept the caller cannot read changes nothing of what is kept.
func TestSearchFTSReadableReadsNoRankedPage(t *testing.T) {
	ix := openTest(t)
	for i := range 300 {
		mustUpsert(t, ix, fmt.Sprintf("ops/r%03d", i), "---\ntype: Note\ntitle: R\n---\nnightly job copies the data\n")
		mustUpsert(t, ix, fmt.Sprintf("secret/s%03d", i), "---\ntype: Note\ntitle: S\n---\nnightly job copies the data\n")
	}
	allow := func(id string) bool { return strings.HasPrefix(id, "ops/") }
	before := ftsRankedPages.Load()
	hits, err := ix.SearchFTSReadable("nightly job copies", "", 100, allow)
	if err != nil || len(hits) != 100 {
		t.Fatalf("SearchFTSReadable = %d hits, %v", len(hits), err)
	}
	if n := ftsRankedPages.Load() - before; n != 0 {
		t.Errorf("read %d ranked pages, want none", n)
	}
	for i, h := range hits {
		if want := fmt.Sprintf("ops/r%03d", i); h.ID != want {
			t.Fatalf("hit %d = %s, want %s", i, h.ID, want)
		}
	}
	scoped, err := ix.SearchFTSReadable("nightly job copies", "ops/r00", 100, allow)
	if err != nil || len(scoped) != 10 || scoped[0].ID != "ops/r000" {
		t.Fatalf("scoped = %+v, %v", scoped, err)
	}
	if _, err := ix.SearchFTSIDs("nightly job copies", "", 600, allow); err != nil {
		t.Fatal(err)
	}
	if ftsRankedPages.Load()-before == 0 {
		t.Error("control: the ranked path reads pages")
	}
}

func TestOpenPathWithURICharacters(t *testing.T) {
	name := "kb #1 100%? x"
	if runtime.GOOS == "windows" {
		name = "kb #1 100% x" // ? is not a valid file name character on Windows
	}
	dir := filepath.Join(t.TempDir(), name)
	ix, err := Open(filepath.Join(dir, "index.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer ix.Close()
	if err := ix.Upsert("a", "h", "alpha beta gamma", ""); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "index.db")); err != nil {
		t.Fatalf("index.db not created where asked: %v", err)
	}
}

func TestBatchCommitsInGroupsAndReplacesSections(t *testing.T) {
	ix, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()

	b := ix.Batch()
	for i := 0; i < batchSize+5; i++ {
		body := fmt.Sprintf("# C%d\n\n## Install\n\nzebrafish setup %d\n\n## Rollback\n\nundo everything\n", i, i)
		if err := b.Upsert(fmt.Sprintf("c/%d", i), "h", body, ""); err != nil {
			t.Fatal(err)
		}
	}
	if err := b.Commit(); err != nil {
		t.Fatal(err)
	}
	hashes, _ := ix.AllHashes()
	if len(hashes) != batchSize+5 {
		t.Fatalf("indexed %d concepts, want %d", len(hashes), batchSize+5)
	}

	// Re-upserting an indexed concept replaces its sections, it does not add.
	if err := ix.Upsert("c/0", "h2", "# C0\n\n## Install\n\nzebrafish only\n", ""); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := ix.db.QueryRow(`SELECT COUNT(*) FROM sections_fts WHERE id = 'c/0'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("sections of c/0 = %d (err %v), want 1", n, err)
	}
	if h, _, ok, err := ix.BestSection("c/0", "zebrafish"); err != nil || !ok || h != "## Install" {
		t.Fatalf("BestSection = %q %v %v", h, ok, err)
	}

	// A batch that rolls back leaves no trace of its open group.
	b = ix.Batch()
	if err := b.Upsert("c/new", "h", "# N\n\n## S\n\nquokka\n", ""); err != nil {
		t.Fatal(err)
	}
	b.Rollback()
	if hs, _ := ix.AllHashes(); hs["c/new"] != "" {
		t.Fatal("rolled back concept is indexed")
	}
	if err := ix.Delete("c/1"); err != nil {
		t.Fatal(err)
	}
	if hs, _ := ix.AllHashes(); hs["c/1"] != "" {
		t.Fatal("deleted concept still indexed")
	}
}

func TestBatchFailureLosesOnlyTheFailingConcept(t *testing.T) {
	ix, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	if _, err := ix.db.Exec(`CREATE TRIGGER refuse BEFORE INSERT ON concepts WHEN NEW.id = 'bad'
		BEGIN SELECT RAISE(ABORT, 'refused'); END`); err != nil {
		t.Fatal(err)
	}

	b := ix.Batch()
	var failed int
	for _, id := range []string{"a", "b", "bad", "c", "d"} {
		if err := b.Upsert(id, "h", "# T\n\n## S\n\nbody text "+id+"\n", ""); err != nil {
			failed++
			if id != "bad" {
				t.Fatalf("upsert %s: %v", id, err)
			}
		}
	}
	if err := b.Commit(); err != nil {
		t.Fatal(err)
	}
	if failed != 1 {
		t.Fatalf("failed = %d, want 1", failed)
	}
	hs, _ := ix.AllHashes()
	if len(hs) != 4 || hs["bad"] != "" || hs["a"] == "" || hs["b"] == "" || hs["c"] == "" || hs["d"] == "" {
		t.Fatalf("indexed %v, want a b c d", hs)
	}
	if b.Written() != 4 {
		t.Fatalf("Written = %d, want 4", b.Written())
	}
	if hits, err := ix.SearchFTS("body text a", "", 5); err != nil || len(hits) == 0 {
		t.Fatalf("replayed concept not searchable: %v %v", hits, err)
	}
}

func TestBatchFailedDeleteIsCounted(t *testing.T) {
	ix, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	if err := ix.Upsert("keep", "h", "# T\n\nalpha", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := ix.db.Exec(`CREATE TRIGGER nodel BEFORE DELETE ON concepts WHEN OLD.id = 'keep'
		BEGIN SELECT RAISE(ABORT, 'refused'); END`); err != nil {
		t.Fatal(err)
	}
	b := ix.Batch()
	if err := b.Upsert("x", "h", "# T\n\nbeta", ""); err != nil {
		t.Fatal(err)
	}
	// The delete fails inside the group: it is reported, the upsert survives.
	if err := b.Delete("keep"); err == nil {
		t.Fatal("expected the delete to fail")
	}
	if err := b.Commit(); err != nil {
		t.Fatal(err)
	}
	if hs, _ := ix.AllHashes(); hs["x"] == "" || hs["keep"] == "" {
		t.Fatalf("hashes %v", hs)
	}
}

func TestIDsContaining(t *testing.T) {
	t.Parallel()
	ix := openTest(t)
	for id, body := range map[string]string{
		"a": "see ops/net here",
		"b": "nothing",
		"c": "OPS/NET shouted, and dev/ops/net-old",
		"d": "ops/network",
	} {
		if err := ix.Upsert(id, "h"+id, body, ""); err != nil {
			t.Fatal(err)
		}
	}
	got, err := ix.IDsContaining([]string{"ops/net", ""})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"a": true, "c": true, "d": true} // substring, case-sensitive
	if len(got) != len(want) {
		t.Fatalf("ids = %v, want %v", got, want)
	}
	for id := range want {
		if !got[id] {
			t.Fatalf("ids = %v, want %v", got, want)
		}
	}
	if err := ix.Delete("a"); err != nil {
		t.Fatal(err)
	}
	if got, _ := ix.IDsContaining([]string{"ops/net"}); got["a"] {
		t.Error("a deleted concept is still a candidate")
	}
}

func TestOpen_RefusesLinkedStateDirAndSidecars(t *testing.T) {
	outside := t.TempDir()
	root := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, ".cartographer")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if ix, err := Open(filepath.Join(root, ".cartographer", "index.db")); err == nil {
		ix.Close()
		t.Fatal("Open through a linked directory must fail")
	}
	if ents, _ := os.ReadDir(outside); len(ents) != 0 {
		t.Fatalf("index files created outside: %v", ents)
	}

	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		dir := filepath.Join(t.TempDir(), ".cartographer")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(t.TempDir(), "victim")
		if err := os.Symlink(target, filepath.Join(dir, "index.db"+suffix)); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		if ix, err := Open(filepath.Join(dir, "index.db")); err == nil {
			ix.Close()
			t.Fatalf("Open with index.db%s as a link must fail", suffix)
		}
		if _, err := os.Lstat(target); err == nil {
			t.Fatalf("index.db%s: the link target was created", suffix)
		}
	}
}

// A question's trailing punctuation is no part of the term: "certs?" finds
// certs, as the in-memory backend does.
func TestSearchFTS_PunctuationAtTermEdgesIsTrimmed(t *testing.T) {
	ix, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer ix.Close()
	if err := ix.Upsert("runbook", "h1", "renew certs before expiry", ""); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	if err := ix.Upsert("other", "h2", "show the dashboard", ""); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	hits, err := ix.SearchFTS("how do I renew certs?", "", 10)
	if err != nil {
		t.Fatalf("SearchFTS: %v", err)
	}
	if len(hits) == 0 || hits[0].ID != "runbook" {
		t.Fatalf("got %+v, want runbook first", hits)
	}
	if got := ftsTokens(`(certs?), "x" ...`); len(got) != 1 || got[0] != "certs" {
		t.Fatalf("ftsTokens = %v", got)
	}
	// Edges only: inner punctuation stays, unlike the in-memory tokenizer.
	if got := ftsTokens("foo-bar"); len(got) != 1 || got[0] != "foo-bar" {
		t.Fatalf("ftsTokens(foo-bar) = %v", got)
	}
}
