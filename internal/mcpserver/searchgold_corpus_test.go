package mcpserver

import (
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/search"
)

// The search gold's corpus: a KB generated in code from a fixed seed, with the
// questions and the pages they expect generated alongside it, so there is no
// file to maintain and no copy of any real KB. The words are invented from
// syllables: no real name can appear in them.

const (
	goldSeed      = 20260101
	goldPages     = 60
	goldClusterSz = 5
)

// goldCase is one question and the pages that answer it.
type goldCase struct {
	Q    string
	Type string // one of goldTypes
	Want []string
}

// goldTypes are the phrasing types of the cases, all lexical: search is
// keyword-only.
//
//	title   the words of the page title
//	body    two words found only in that page's body
//	alias   a word that is only an `aliases` entry
//	fold    a title word with its diacritics and case changed
//	partial one title word plus a word no page has (the OR fallback, D343)
//	natural the partial words inside a question made of function words that
//	        every page body holds (the stopwords of the OR fallback)
//
// natural is the last of a page's cases: the tree gold takes the first two of
// each group as title and body.
var goldTypes = []string{"title", "body", "alias", "fold", "partial", "natural"}

// goldRNG is a small seeded LCG (the kind of rng in internal/testkbs, copied
// so the corpus does not move when that fixture does).
type goldRNG struct{ s uint32 }

func (r *goldRNG) next() uint32 { r.s = r.s*1664525 + 1013904223; return r.s }
func (r *goldRNG) n(k int) int  { return int((uint64(r.next()>>8) * uint64(k)) >> 24) }

var (
	goldCons   = []string{"b", "d", "f", "g", "k", "l", "m", "n", "p", "r", "s", "t", "v", "z"}
	goldVowels = []string{"a", "e", "i", "o", "u"}
)

// goldWords hands out words no earlier call returned.
type goldWords struct {
	r    *goldRNG
	used map[string]bool
}

func (g *goldWords) word() string {
	for {
		var b strings.Builder
		for i := 0; i < 3; i++ {
			b.WriteString(goldCons[g.r.n(len(goldCons))])
			b.WriteString(goldVowels[g.r.n(len(goldVowels))])
		}
		if w := b.String(); !g.used[w] {
			g.used[w] = true
			return w
		}
	}
}

// goldAccent puts a diacritic on every vowel of w.
func goldAccent(w string) string {
	return strings.NewReplacer("a", "á", "e", "é", "i", "í", "o", "ó", "u", "ú").Replace(w)
}

// goldMissing is the word no page has: its letters are outside the syllables.
const goldMissing = "qxyw"

// goldCorpus returns the files of the KB (path to body) and its cases, a pure
// function of the seed.
func goldCorpus() (map[string]string, []goldCase) {
	g := &goldWords{r: &goldRNG{s: goldSeed}, used: map[string]bool{goldMissing: true}}
	type page struct {
		id, t1, t2, b1, b2, alias string
		accented                  bool // the title stores t2 with diacritics
	}
	pages := make([]page, goldPages)
	for i := range pages {
		p := page{t1: g.word(), t2: g.word(), b1: g.word(), b2: g.word(), alias: g.word(), accented: i%2 == 0}
		p.id = "ops/" + p.t1 + "-" + p.t2
		pages[i] = p
	}
	shared := map[int][]string{}
	for c := 0; c < goldPages/goldClusterSz; c++ {
		shared[c] = []string{g.word(), g.word(), g.word()}
	}

	files := map[string]string{}
	var cases []goldCase
	for i, p := range pages {
		c := i / goldClusterSz
		first := c * goldClusterSz
		next := func(k int) page { return pages[first+(i-first+k)%goldClusterSz] }
		n1, n2 := next(1), next(2)
		t2 := p.t2
		if p.accented {
			t2 = goldAccent(p.t2)
		}
		title := strings.ToUpper(p.t1[:1]) + p.t1[1:] + " " + t2
		var b strings.Builder
		fmt.Fprintf(&b, "---\ntype: Note\ntitle: %s\naliases: [%s]\n---\n", title, p.alias)
		fmt.Fprintf(&b, "# Schema\n%s and %s are what this page keeps.\n", p.b1, p.b2)
		fmt.Fprintf(&b, "Its cluster talks about %s.\n", strings.Join(shared[c], " "))
		// A neighbour's title word in the body: a query for it also reaches this
		// page, which must rank below the page the title names.
		fmt.Fprintf(&b, "See [%s](%s.md) and [%s](%s.md); %s is near.\n", n1.t1, n1.t1+"-"+n1.t2, n2.t1, n2.t1+"-"+n2.t2, n1.t1)
		files[p.id+".md"] = b.String()

		want := []string{p.id}
		fold := goldAccent(p.t2)
		if p.accented {
			fold = p.t2
		}
		cases = append(cases,
			goldCase{Q: p.t1 + " " + p.t2, Type: "title", Want: want},
			goldCase{Q: p.b1 + " " + p.b2, Type: "body", Want: want},
			goldCase{Q: p.alias, Type: "alias", Want: want},
			goldCase{Q: strings.ToUpper(fold), Type: "fold", Want: want},
			goldCase{Q: p.t1 + " " + goldMissing, Type: "partial", Want: want},
			// AC-search-stopwords-13
			goldCase{Q: "what is this about " + p.t1 + " and its " + goldMissing, Type: "natural", Want: want},
		)
	}
	return files, cases
}

// goldSortedIDs lists the page ids of a corpus, for the tests that compare two.
func goldSortedIDs(files map[string]string) []string {
	var ids []string
	for rel := range files {
		ids = append(ids, strings.TrimSuffix(rel, ".md"))
	}
	sort.Strings(ids)
	return ids
}

// AC-search-gold-ci-1: the corpus and the cases are a pure function of the seed.
func TestSearchGold_CorpusIsDeterministic(t *testing.T) {
	f1, c1 := goldCorpus()
	f2, c2 := goldCorpus()
	if fmt.Sprint(f1) != fmt.Sprint(f2) { // fmt prints a map sorted by key
		t.Fatal("two runs of the generator gave different files")
	}
	if fmt.Sprint(c1) != fmt.Sprint(c2) {
		t.Fatal("two runs of the generator gave different cases")
	}
	if len(f1) != goldPages || len(c1) != goldPages*len(goldTypes) {
		t.Fatalf("corpus has %d pages and %d cases", len(f1), len(c1))
	}
}

// AC-search-gold-ci-1: every case names a page that exists, and no two cases
// are alike.
func TestSearchGold_CasesAreWellFormed(t *testing.T) {
	files, cases := goldCorpus()
	known := map[string]bool{}
	for _, id := range goldSortedIDs(files) {
		known[id] = true
	}
	types := map[string]bool{}
	for _, ty := range goldTypes {
		types[ty] = true
	}
	seen := map[string]bool{}
	for _, c := range cases {
		if strings.TrimSpace(c.Q) == "" || len(c.Want) == 0 || !types[c.Type] {
			t.Fatalf("malformed case %+v", c)
		}
		for _, w := range c.Want {
			if !known[w] {
				t.Fatalf("case %+v wants %q, not a generated page", c, w)
			}
		}
		// AC-search-stopwords-13: a question of at least four stopwords, which
		// the OR fallback reduces to the title word and the missing one.
		if c.Type == "natural" {
			words := strings.Fields(c.Q)
			kept := search.OrTerms(words, "en")
			if len(kept) != 2 || kept[1] != goldMissing || len(words)-len(kept) < 4 {
				t.Fatalf("natural case %+v keeps %v", c, kept)
			}
		}
		key := c.Type + "\x00" + c.Q
		if seen[key] {
			t.Fatalf("duplicate case %+v", c)
		}
		seen[key] = true
	}
}
