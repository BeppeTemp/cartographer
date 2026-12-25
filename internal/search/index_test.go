package search

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestTokenize(t *testing.T) {
	got := Tokenize("Hello, World! 123-test")
	want := []string{"hello", "world", "123", "test"}
	if len(got) != len(want) {
		t.Fatalf("Tokenize: got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("Tokenize[%d]: got %q, want %q", i, got[i], want[i])
		}
	}
}

func TestIndex_AddAndSearch(t *testing.T) {
	idx := New()
	idx.Add("arch/runbook", "How to rotate certificates in production")
	idx.Add("arch/overview", "Architecture overview of the production system")
	idx.Add("notes/meeting", "Meeting notes about the new design")

	hits := idx.Search("production", "", 10)
	if len(hits) != 2 {
		t.Fatalf("Search 'production': got %d hits, want 2", len(hits))
	}
	if hits[0].ID != "arch/overview" && hits[0].ID != "arch/runbook" {
		t.Errorf("Search 'production': unexpected top hit %q", hits[0].ID)
	}
}

func TestIndex_SearchMultiTerm(t *testing.T) {
	idx := New()
	idx.Add("a", "foo bar baz")
	idx.Add("b", "foo qux")
	idx.Add("c", "bar baz")

	hits := idx.Search("foo bar", "", 10)
	// One full match is under the OR floor: the OR-only pages follow, marked.
	if len(hits) != 3 || hits[1].Partial != true || hits[0].Partial {
		t.Fatalf("Search 'foo bar': got %+v, want a first, then two partial", hits)
	}
	if hits[0].ID != "a" {
		t.Errorf("Search 'foo bar': got %q, want 'a'", hits[0].ID)
	}
}

func TestIndex_SearchMultiTermORFallback(t *testing.T) {
	idx := New()
	idx.Add("both", "karpenter handles cluster downscaler work")
	idx.Add("first", "karpenter provisions nodes")
	idx.Add("second", "downscaler schedules maintenance")

	hits := idx.Search("karpenter downscaler", "", 10)
	if len(hits) != 3 || hits[0].ID != "both" || hits[0].Partial || !hits[1].Partial || !hits[2].Partial {
		t.Fatalf("AND search got %+v, want both first, then partial hits", hits)
	}
	hits = idx.Search("provisions maintenance", "", 10)
	if len(hits) != 2 {
		t.Fatalf("OR fallback got %+v, want 2 hits", hits)
	}
}

func TestIndex_SearchScope(t *testing.T) {
	idx := New()
	idx.Add("arch/runbook", "production deploy runbook")
	idx.Add("notes/deploy", "production deploy notes")

	hits := idx.Search("production", "arch/", 10)
	if len(hits) != 1 {
		t.Fatalf("Search with scope 'arch/': got %d hits, want 1", len(hits))
	}
	if hits[0].ID != "arch/runbook" {
		t.Errorf("unexpected hit: %q", hits[0].ID)
	}
}

func TestIndex_SearchNoResults(t *testing.T) {
	idx := New()
	idx.Add("a", "foo bar")

	hits := idx.Search("nonexistent", "", 10)
	if len(hits) != 0 {
		t.Fatalf("Search 'nonexistent': got %d hits, want 0", len(hits))
	}
}

func TestIndex_SearchEmptyQuery(t *testing.T) {
	idx := New()
	idx.Add("a", "foo bar")

	hits := idx.Search("", "", 10)
	if hits != nil {
		t.Fatalf("Search empty: got %v, want nil", hits)
	}
}

func TestIndex_Count(t *testing.T) {
	idx := New()
	if idx.Count() != 0 {
		t.Fatalf("Count empty: got %d", idx.Count())
	}
	idx.Add("a", "foo")
	idx.Add("b", "bar")
	if idx.Count() != 2 {
		t.Fatalf("Count: got %d, want 2", idx.Count())
	}
}

func TestIndex_AddReplace(t *testing.T) {
	idx := New()
	idx.Add("a", "old content here")
	idx.Add("a", "new content replaced")

	if idx.Count() != 1 {
		t.Fatalf("Count after replace: got %d, want 1", idx.Count())
	}

	hits := idx.Search("old", "", 10)
	if len(hits) != 0 {
		t.Fatalf("Search 'old' after replace: got %d hits, want 0", len(hits))
	}

	hits = idx.Search("replaced", "", 10)
	if len(hits) != 1 {
		t.Fatalf("Search 'replaced' after replace: got %d hits, want 1", len(hits))
	}
}

func TestIndex_SearchLimit(t *testing.T) {
	idx := New()
	for i := 0; i < 30; i++ {
		idx.Add("doc"+string(rune('a'+i)), "common keyword content")
	}

	hits := idx.Search("common", "", 5)
	if len(hits) != 5 {
		t.Fatalf("Search with limit 5: got %d hits, want 5", len(hits))
	}
}

func TestIndex_SearchFilteredFillsLimitAfterHiddenHits(t *testing.T) {
	idx := New()
	idx.Add("hidden", "needle needle needle")
	idx.Add("visible", "needle")
	hits := idx.SearchFiltered("needle", "", 1, func(id string) bool { return id != "hidden" })
	if len(hits) != 1 || hits[0].ID != "visible" {
		t.Fatalf("filtered hits = %+v, want visible", hits)
	}
}

// D246: folding is one rune for one rune, so offsets survive it.
func TestFold_PreservesRuneOffsets(t *testing.T) {
	for _, s := range []string{"Attività della Città", "Ærø İstanbul ſtraße Œuvre", "plain"} {
		f := Fold(s)
		if got, want := len([]rune(f)), len([]rune(s)); got != want {
			t.Errorf("Fold(%q) = %q: %d runes, want %d", s, f, got, want)
		}
	}
	if got := Fold("Attività ÉÈ ŁÓDŹ ß æ"); got != "attivita ee lodz ß æ" {
		t.Errorf("Fold = %q", got)
	}
}

func TestSearch_FoldsDiacritics(t *testing.T) {
	idx := New()
	idx.Add("a", "---\ntype: Note\n---\nLe attività della città.\n")
	for _, q := range []string{"attivita", "attività", "CITTÀ"} {
		if hits := idx.Search(q, "", 5); len(hits) != 1 {
			t.Errorf("%q: hits = %+v", q, hits)
		}
	}
}

// D246: a title hit outranks a body that mentions the term twice.
func TestSearch_TitleOutranksBody(t *testing.T) {
	idx := New()
	idx.Add("notes/prose", "---\ntype: Note\ntitle: Prose\n---\nThe gateway is here, and the gateway is there.\n")
	idx.Add("infra/gw", "---\ntype: Service\ntitle: Gateway\n---\nRoutes traffic.\n")
	hits := idx.Search("gateway", "", 5)
	if len(hits) != 2 || hits[0].ID != "infra/gw" {
		t.Fatalf("hits = %+v, want infra/gw first", hits)
	}
}

// Removal touches only the document's own postings, and leaves the index as
// if the document had never been added.
func TestIndex_RemoveLeavesNoTrace(t *testing.T) {
	idx := New()
	idx.Add("keep", "shared alpha")
	idx.Add("gone", "shared beta")
	idx.Remove("gone")
	if _, ok := idx.inverted["beta"]; ok {
		t.Error("beta posting survived the removal")
	}
	if hits := idx.Search("shared", "", 5); len(hits) != 1 || hits[0].ID != "keep" {
		t.Errorf("hits = %+v", hits)
	}
	if len(idx.docTerms) != 1 {
		t.Errorf("docTerms = %v", idx.docTerms)
	}
}

// BenchmarkIndexRemove: removal cost follows the document's own terms, not the
// vocabulary (D246 WP3). Each document carries 20 unique terms, so the
// vocabulary grows with the corpus while each removal stays constant.
func BenchmarkIndexRemove(b *testing.B) {
	idx := New()
	doc := func(i int) string {
		var sb strings.Builder
		for j := 0; j < 20; j++ {
			fmt.Fprintf(&sb, "t%dx%d ", i, j)
		}
		return sb.String()
	}
	for i := 0; i < 1000; i++ {
		idx.Add(fmt.Sprintf("d%d", i), doc(i))
	}
	b.ResetTimer()
	for n := 0; n < b.N; n++ {
		id := fmt.Sprintf("d%d", n%1000)
		idx.Remove(id)
		b.StopTimer()
		idx.Add(id, doc(n%1000))
		b.StartTimer()
	}
}

// D277: asset text is indexed into the owner's document at body weight, so a
// query that matches only there finds the owner, and a title hit still wins.
func TestAddWithAssets(t *testing.T) {
	idx := New()
	idx.AddWithAssets("dossier/inv", "---\ntitle: Inventory\n---\nDevices list.\n", "devices.csv\nmac,host\naa:bb:cc:dd:ee:ff,gw1\n")
	idx.Add("dossier/other", "---\ntitle: Other\n---\nnothing here\n")
	hits := idx.Search("gw1", "", 10)
	if len(hits) != 1 || hits[0].ID != "dossier/inv" {
		t.Fatalf("asset-only term: hits = %+v", hits)
	}
	if hits := idx.Search("devices.csv", "", 10); len(hits) != 1 {
		t.Fatalf("asset path is not searchable: %+v", hits)
	}
	idx.AddWithAssets("dossier/inv", "---\ntitle: Inventory\n---\nDevices list.\n", "")
	if hits := idx.Search("gw1", "", 10); len(hits) != 0 {
		t.Fatalf("stale asset text after re-add: %+v", hits)
	}
}

func TestIndex_SearchOrFloor(t *testing.T) {
	idx := New()
	idx.Add("full", "alpha beta gamma")
	idx.Add("p1", "alpha alpha alpha alpha")
	idx.Add("p2", "beta beta beta beta")
	hits := idx.Search("alpha beta", "", 10)
	if len(hits) != 3 || hits[0].ID != "full" || hits[0].Partial || !hits[1].Partial || !hits[2].Partial {
		t.Fatalf("one AND hit: got %+v, want full first then two partial", hits)
	}

	idx.Add("full2", "alpha beta two")
	idx.Add("full3", "alpha beta three")
	hits = idx.Search("alpha beta", "", 10)
	if len(hits) != 3 {
		t.Fatalf("three AND hits: got %+v, want no OR pass", hits)
	}
	for _, h := range hits {
		if h.Partial {
			t.Fatalf("partial hit with %d AND hits: %+v", OrFallbackFloor, hits)
		}
	}
}

// AC-search-stopwords-8
// AC-search-stopwords-10
// AC-search-stopwords-12
func TestIndex_OrPassDropsStopwords(t *testing.T) {
	t.Parallel()
	idx := New()
	idx.Add("rotate", "rotate the certificates of the gateway")
	idx.Add("noise1", "the the do do the other")
	idx.Add("noise2", "how we do the thing")

	ids := func(hits []Hit) (out []string) {
		for _, h := range hits {
			out = append(out, fmt.Sprintf("%s:%v", h.ID, h.Partial))
		}
		return out
	}
	q := "how do we rotate the certificates"
	if got, want := ids(idx.Search(q, "", 10)), []string{"rotate:true"}; !slices.Equal(got, want) {
		t.Errorf("fallback = %v, want %v", got, want)
	}
	found, partial := idx.ReadableMatches(q, "", 10, nil)
	if !slices.Equal(found, []string{"rotate"}) || !partial["rotate"] {
		t.Errorf("ReadableMatches = %v %v", found, partial)
	}
	scores := idx.ScoreAmong(q, found, partial, func(string) bool { return true })
	if want := idx.Search(q, "", 10)[0].Score; scores["rotate"] != want {
		t.Errorf("ScoreAmong = %v, want %v", scores["rotate"], want)
	}

	// Only stopwords: the any-term pass runs over all of them.
	if got := ids(idx.Search("how do the", "", 10)); len(got) != 3 || got[0] != "noise2:false" {
		t.Errorf("all-stopword = %v", got)
	}
	// The AND pass keeps the stopword, and stays ahead of the OR hits.
	got := ids(idx.Search("the certificates", "", 10))
	if !slices.Equal(got, []string{"rotate:false"}) {
		t.Errorf("full match = %v", got)
	}
}

func TestIndex_RareTermOutranksStopword(t *testing.T) {
	idx := New()
	for i := 0; i < 20; i++ {
		idx.Add(fmt.Sprintf("filler%d", i), "the cat sat on the mat and the dog")
	}
	// Same length: "stop" has more raw hits, but on the common term.
	idx.Add("stop", "the the the the the the quokka x y z")
	idx.Add("rare", "the quokka quokka quokka a b c d e f")
	hits := idx.Search("the quokka", "", 5)
	if len(hits) < 2 || hits[0].ID != "rare" {
		t.Fatalf("got %+v, want rare first", hits)
	}
}

func TestIndex_ShortStubDoesNotOutrankRealPage(t *testing.T) {
	idx := New()
	idx.Add("stub", "renew certs soon ok")
	body := "Renew certs runbook. " + strings.Repeat("certs are rotated by the operator with the issuer and the renewal job. ", 12)
	idx.Add("real", "---\ntitle: Renew certs\n---\n"+body)
	for i := 0; i < 10; i++ {
		idx.Add(fmt.Sprintf("n%d", i), strings.Repeat("unrelated words about something else entirely ", 8))
	}
	hits := idx.Search("renew certs", "", 5)
	if len(hits) < 2 || hits[0].ID != "real" {
		t.Fatalf("got %+v, want real first", hits)
	}
}

// ReadableMatches reads the readable matches once, in id order; past the limit
// it keeps the first readable ids, whatever concepts the caller cannot read.
func TestReadableMatchesIgnoresUnreadableConcepts(t *testing.T) {
	build := func(hidden int) *Index {
		idx := New()
		for i := range 50 {
			idx.Add(fmt.Sprintf("ops/r%03d", i), "nightly backup job")
		}
		for i := range hidden {
			idx.Add(fmt.Sprintf("a/h%03d", i), "nightly backup job")
		}
		return idx
	}
	allow := func(id string) bool { return strings.HasPrefix(id, "ops/") }
	want, wantPartial := build(0).ReadableMatches("nightly backup", "", 20, allow)
	got, gotPartial := build(500).ReadableMatches("nightly backup", "", 20, allow)
	if len(want) != 20 || fmt.Sprint(want) != fmt.Sprint(got) || len(wantPartial) != len(gotPartial) {
		t.Fatalf("moves with unreadable concepts: %v then %v", want, got)
	}
	if scoped, _ := build(500).ReadableMatches("nightly backup", "ops/r00", 20, allow); len(scoped) != 10 {
		t.Errorf("scope: %v", scoped)
	}
	if want[0] != "ops/r000" || want[19] != "ops/r019" {
		t.Errorf("not the first readable ids: %v", want)
	}
}
