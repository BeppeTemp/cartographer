// Package search implements an in-memory inverted keyword index for KB concepts.
// The index is derived and regenerable from .md files (vault = truth, index = disposable).
package search

import (
	"math"
	"sort"
	"strings"
	"unicode"

	"github.com/BeppeTemp/cartographer/internal/okf"
)

// Index is an in-memory inverted keyword index.
type Index struct {
	inverted map[string]map[string]int // term → conceptID → weighted term frequency
	docLen   map[string]int            // conceptID → weighted token count
	// docTerms records each document's distinct terms, so removing one
	// touches only its own postings instead of scanning the vocabulary.
	docTerms map[string][]string
	lang     string // set on a WithLanguage view only
}

// Field weights (D246), matching the SQLite backend's bm25 weights: a title
// hit beats several body hits, a frontmatter hit (type, tags, status) is
// worth more than prose but less than the name.
const (
	titleWeight = 5
	metaWeight  = 2
	bodyWeight  = 1
)

// minScoredLen is the shortest document length a score divides by: the
// ranking prefers a page that is mostly about the term to one that mentions it
// among many words (the retrieval eval of the documentation KB depends on it),
// but a ten-word stub must not win on length alone.
const minScoredLen = 30

// Hit represents a single search result.
type Hit struct {
	ID    string  // concept ID
	Score float64 // relevance score (higher = better)
	// Partial marks a hit that matched only some of the query terms: it came
	// from the OR pass and always ranks after every full match (D343).
	Partial bool
}

// OrFallbackFloor is the number of allowed full-match (AND) hits below which a
// query of two or more terms also runs the OR pass (D343). Both backends
// reference this one constant so they cannot drift. The OR pass searches the
// terms OrTerms keeps; the floor and the two-term rule count the whole query.
const OrFallbackFloor = 3

// WithLanguage returns a view of idx whose OR pass also drops the stopwords of
// lang (OrTerms). The view shares the postings and is for reading only, for as
// long as the caller holds whatever lock guards idx.
func (idx *Index) WithLanguage(lang string) *Index {
	view := *idx
	view.lang = lang
	return &view
}

// New creates an empty Index.
func New() *Index {
	return &Index{
		inverted: make(map[string]map[string]int),
		docLen:   make(map[string]int),
		docTerms: make(map[string][]string),
	}
}

// Add indexes the content of a concept — its raw file, frontmatter and body.
// Title tokens count titleWeight times, frontmatter tokens metaWeight times,
// body tokens once (D246). Calling Add again with the same id replaces the
// previous entry.
func (idx *Index) Add(id string, content string) {
	idx.AddWithAssets(id, content, "")
}

// AddWithAssets is Add plus the text of the concept's assets (D277), whose
// tokens count bodyWeight: an asset is evidence the concept cites, not its
// name or its metadata.
func (idx *Index) AddWithAssets(id string, content string, assetsText string) {
	idx.remove(id)
	fields := SplitFields(content)
	fields.Assets = assetsText
	counts := make(map[string]int)
	total := 0
	for _, f := range []struct {
		text   string
		weight int
	}{{fields.Title, titleWeight}, {fields.Meta, metaWeight}, {fields.Body, bodyWeight}, {fields.Assets, bodyWeight}} {
		for _, tok := range Tokenize(f.text) {
			counts[tok] += f.weight
			total += f.weight
		}
	}
	idx.docLen[id] = total
	terms := make([]string, 0, len(counts))
	for tok, n := range counts {
		if _, ok := idx.inverted[tok]; !ok {
			idx.inverted[tok] = make(map[string]int)
		}
		idx.inverted[tok][id] = n
		terms = append(terms, tok)
	}
	idx.docTerms[id] = terms
}

// Remove deletes a concept from the index (used by concept_delete).
func (idx *Index) Remove(id string) {
	idx.remove(id)
}

// remove deletes a concept from the index.
func (idx *Index) remove(id string) {
	if _, ok := idx.docLen[id]; !ok {
		return
	}
	for _, term := range idx.docTerms[id] {
		postings := idx.inverted[term]
		delete(postings, id)
		if len(postings) == 0 {
			delete(idx.inverted, term)
		}
	}
	delete(idx.docLen, id)
	delete(idx.docTerms, id)
}

// Search returns hits matching the query, scored by the field-weighted share of the page each term takes, times its IDF.
// It first requires all query terms, then falls back to any term if needed.
// If scope is non-empty, only concepts whose ID starts with scope are returned.
func (idx *Index) Search(query string, scope string, limit int) []Hit {
	return idx.SearchFiltered(query, scope, limit, nil)
}

// SearchFiltered returns the highest-ranked hits accepted by allow. Filtering
// happens after ranking and before limit so inaccessible hits never consume a
// caller's page. A nil predicate permits every hit.
func (idx *Index) SearchFiltered(query string, scope string, limit int, allow func(id string) bool) []Hit {
	if limit <= 0 {
		limit = 20
	}
	terms := Tokenize(query)
	if len(terms) == 0 {
		return nil
	}

	candidates := idx.andCandidates(terms)
	// The floor counts allowed hits only: a hidden concept must not change
	// whether the OR pass runs.
	full := 0
	for id := range candidates {
		if scope != "" && !strings.HasPrefix(id, scope) {
			continue
		}
		if allow == nil || allow(id) {
			full++
		}
	}
	partial := map[string]bool{}
	orTerms := OrTerms(terms, idx.lang)
	if full < OrFallbackFloor && len(terms) >= 2 {
		for id := range idx.orCandidates(orTerms) {
			if _, ok := candidates[id]; !ok {
				if candidates == nil {
					candidates = map[string]int{}
				}
				candidates[id] = 1
				partial[id] = true
			}
		}
	}

	n := float64(len(idx.docLen))
	var hits []Hit
	for id := range candidates {
		if scope != "" && !strings.HasPrefix(id, scope) {
			continue
		}
		dl := max(idx.docLen[id], minScoredLen)
		score := 0.0
		// An OR-only hit gains nothing from the stopwords it repeats.
		scored := terms
		if partial[id] {
			scored = orTerms
		}
		for _, term := range scored {
			p := idx.inverted[term]
			tf := p[id]
			if tf == 0 {
				continue
			}
			// The share of the page the term takes, weighted by how rare the
			// term is: a rare term outweighs a common one, and a stub shorter
			// than minScoredLen does not gain from its brevity.
			idf := math.Log(1 + n/float64(len(p)))
			score += idf * float64(tf) / float64(dl)
		}
		hits = append(hits, Hit{ID: id, Score: score, Partial: partial[id]})
	}

	sort.Slice(hits, func(i, j int) bool {
		if hits[i].Partial != hits[j].Partial {
			return !hits[i].Partial
		}
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}
		return hits[i].ID < hits[j].ID
	})
	if allow == nil {
		if len(hits) > limit {
			return hits[:limit]
		}
		return hits
	}
	visible := make([]Hit, 0, min(limit, len(hits)))
	for _, hit := range hits {
		if !allow(hit.ID) {
			continue
		}
		visible = append(visible, hit)
		if len(visible) == limit {
			break
		}
	}
	return visible
}

// ReadableMatches returns the ids of the concepts allow accepts that match the
// query (every term, or, when fewer than OrFallbackFloor such concepts exist
// and the query has two terms or more, any term: those are marked partial), in
// id order, at most limit of them. No ranking happens here: one pass over the
// posting lists, then a sort of the readable ids, so the cost does not grow
// with the number of pages through the matches. Past limit the ids kept are the
// first by id, a choice that looks at readable concepts alone.
func (idx *Index) ReadableMatches(query, scope string, limit int, allow func(id string) bool) (ids []string, partial map[string]bool) {
	terms := Tokenize(query)
	if len(terms) == 0 || limit <= 0 {
		return nil, nil
	}
	readable := func(id string) bool {
		return (scope == "" || strings.HasPrefix(id, scope)) && (allow == nil || allow(id))
	}
	seen := map[string]bool{}
	for id := range idx.andCandidates(terms) {
		if readable(id) {
			seen[id] = true
		}
	}
	if len(seen) < OrFallbackFloor && len(terms) >= 2 {
		partial = map[string]bool{}
		for id := range idx.orCandidates(OrTerms(terms, idx.lang)) {
			if !seen[id] && readable(id) {
				seen[id] = true
				partial[id] = true
			}
		}
	}
	ids = make([]string, 0, len(seen))
	for id := range seen {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	if len(ids) > limit {
		ids = ids[:limit]
	}
	return ids, partial
}

// ScoreAmong scores the given concepts for the query with the statistics of
// the concepts allow accepts only: the document count and each term's document
// frequency count nothing else, so the result is a function of what the
// caller can read. A concept the index does not hold, or that holds no term of
// the query, scores 0. partial marks the ids that came from the OR pass, which
// are scored on its terms alone. It is the score SearchFiltered gives on a KB
// in which the rejected concepts do not exist.
func (idx *Index) ScoreAmong(query string, ids []string, partial map[string]bool, allow func(id string) bool) map[string]float64 {
	terms := Tokenize(query)
	out := make(map[string]float64, len(ids))
	if len(terms) == 0 {
		return out
	}
	n := 0.0
	for id := range idx.docLen {
		if allow(id) {
			n++
		}
	}
	df := make(map[string]int, len(terms))
	for _, term := range terms {
		if _, done := df[term]; done {
			continue
		}
		c := 0
		for id := range idx.inverted[term] {
			if allow(id) {
				c++
			}
		}
		df[term] = c
	}
	orTerms := OrTerms(terms, idx.lang)
	for _, id := range ids {
		dl := max(idx.docLen[id], minScoredLen)
		score := 0.0
		scored := terms
		if partial[id] {
			scored = orTerms
		}
		for _, term := range scored {
			tf := idx.inverted[term][id]
			if tf == 0 || df[term] == 0 {
				continue
			}
			score += math.Log(1+n/float64(df[term])) * float64(tf) / float64(dl)
		}
		out[id] = score
	}
	return out
}

func (idx *Index) andCandidates(terms []string) map[string]int {
	candidates := idx.posting(terms[0])
	if candidates == nil {
		return nil
	}
	for _, term := range terms[1:] {
		next := idx.posting(term)
		if next == nil {
			return nil
		}
		for id := range candidates {
			if _, ok := next[id]; !ok {
				delete(candidates, id)
			}
		}
		if len(candidates) == 0 {
			return nil
		}
	}
	return candidates
}

func (idx *Index) orCandidates(terms []string) map[string]int {
	candidates := make(map[string]int)
	for _, term := range terms {
		for id := range idx.posting(term) {
			candidates[id] = 1
		}
	}
	return candidates
}

// posting returns a copy of the posting list for a term.
func (idx *Index) posting(term string) map[string]int {
	p, ok := idx.inverted[term]
	if !ok {
		return nil
	}
	cp := make(map[string]int, len(p))
	for k, v := range p {
		cp[k] = v
	}
	return cp
}

// Count returns the number of indexed concepts.
func (idx *Index) Count() int {
	return len(idx.docLen)
}

// Tokenize splits text into lowercase, diacritic-folded word tokens suitable
// for indexing ("Attività" → "attivita", D246).
func Tokenize(text string) []string {
	var tokens []string
	var buf strings.Builder
	for _, r := range Fold(text) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			buf.WriteRune(r)
		} else {
			if buf.Len() > 0 {
				tokens = append(tokens, buf.String())
				buf.Reset()
			}
		}
	}
	if buf.Len() > 0 {
		tokens = append(tokens, buf.String())
	}
	return tokens
}

// Fields is a concept's content split the way both search backends weight it.
type Fields struct {
	Title string // the frontmatter title; empty when absent or unparseable
	Meta  string // the raw frontmatter
	Body  string // the body, frontmatter stripped
	// Assets is the searchable text of the concept's assets (D277). It is not
	// part of the concept file, so SplitFields leaves it empty: the caller sets it.
	Assets string
}

// SplitFields splits a concept's raw content into its weighted fields. An
// unparseable frontmatter keeps its raw text in Meta with an empty Title.
func SplitFields(content string) Fields {
	fmRaw, body, _ := okf.SplitFrontmatter(content)
	f := Fields{Meta: fmRaw, Body: body}
	if fm, err := okf.ParseFrontmatter(fmRaw); err == nil {
		if v, ok := fm.Get("title"); ok {
			f.Title, _ = v.(string)
		}
	}
	return f
}
