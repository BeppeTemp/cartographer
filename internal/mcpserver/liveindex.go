package mcpserver

import (
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/BeppeTemp/cartographer/internal/search"
)

// conceptMeta holds the cheap-to-derive per-concept data needed by search
// results (title, snippet) without requiring a ReadConcept call in the search
// handler (D70): the frontmatter title and the body (frontmatter stripped),
// kept in sync with the keyword index.
type conceptMeta struct {
	Title string
	Body  string
	// Assets is the text of the concept's assets (D277), kept for the snippet
	// of a hit that matched only there.
	Assets string
}

// liveIndex is a swappable, concurrency-safe handle to the in-memory keyword
// index. Multiple tool calls (concept_write, search, reindex) can run
// concurrently under the HTTP transport; liveIndex synchronizes access to the
// underlying *search.Index instead of relying on an unsynchronized **search.Index.
type liveIndex struct {
	mu   sync.RWMutex
	idx  *search.Index
	meta map[string]conceptMeta
}

// newLiveIndex wraps an already-built index and its parallel metadata map.
func newLiveIndex(idx *search.Index, meta map[string]conceptMeta) *liveIndex {
	if meta == nil {
		meta = make(map[string]conceptMeta)
	}
	return &liveIndex{idx: idx, meta: meta}
}

// searchFiltered runs a keyword search while holding the read lock for the
// whole query. The lock must span the search itself, not just the pointer
// load: search.Index is a pair of plain maps with no synchronization of its
// own, so returning the *search.Index and ranking outside the lock let a
// concurrent add/remove mutate those maps mid-query — a real data race under
// the HTTP transport, where search and concept_write run on different
// goroutines, whose usual symptom is a "concurrent map read and map write"
// panic rather than a stale result.
//
// allow is called while the read lock is held, so it must not call back into
// this liveIndex: a re-entrant RLock deadlocks whenever a writer is queued
// between the two acquisitions. The search tool passes Visible, which only
// touches the auth policy and the KB.
func (l *liveIndex) searchFiltered(query, scope string, limit int, allow func(id string) bool, lang string) []search.Hit {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.idx.WithLanguage(lang).SearchFiltered(query, scope, limit, allow)
}

// readableMatches is search.Index.ReadableMatches under the read lock; allow
// must not call back into this liveIndex (see searchFiltered).
func (l *liveIndex) readableMatches(query, scope string, limit int, allow func(id string) bool, lang string) ([]string, map[string]bool) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.idx.WithLanguage(lang).ReadableMatches(query, scope, limit, allow)
}

// scoreAmong is search.Index.ScoreAmong under the read lock; allow must not
// call back into this liveIndex (see searchFiltered).
func (l *liveIndex) scoreAmong(query string, ids []string, partial map[string]bool, allow func(id string) bool, lang string) map[string]float64 {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.idx.WithLanguage(lang).ScoreAmong(query, ids, partial, allow)
}

// title returns the frontmatter title for id, or "" if id is unknown or has
// no title.
func (l *liveIndex) title(id string) string {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.meta[id].Title
}

// body returns the body (frontmatter stripped) of id, or "" if id is unknown.
func (l *liveIndex) body(id string) string {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.meta[id].Body
}

// snippet returns an excerpt (~maxChars) of id's body around the first
// occurrence of any term in query, falling back to the first maxChars of the
// body if no term matches (or query is empty). Empty if id is unknown.
func (l *liveIndex) snippet(id, query string, maxChars int) string {
	l.mu.RLock()
	m := l.meta[id]
	l.mu.RUnlock()
	if m.Assets != "" && !containsTerm(m.Body, query) && containsTerm(m.Assets, query) {
		return extractSnippet(m.Assets, query, maxChars)
	}
	return extractSnippet(m.Body, query, maxChars)
}

// swap atomically replaces the index and metadata map (used by reindex full=true).
func (l *liveIndex) swap(idx *search.Index, meta map[string]conceptMeta) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.idx = idx
	l.meta = meta
}

// add incrementally indexes a single concept (used by concept_write).
// content is the raw file content (frontmatter + body).
func (l *liveIndex) add(id, content string) {
	l.addWithAssets(id, content, "")
}

// addWithAssets is add plus the text of the concept's assets (D277).
func (l *liveIndex) addWithAssets(id, content, assets string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.idx.AddWithAssets(id, content, assets)
	m := parseConceptMeta(content)
	m.Assets = assets
	l.meta[id] = m
}

// containsTerm reports whether any tokenized term of query occurs in text,
// folded the way the index folds it (D246).
func containsTerm(text, query string) bool {
	folded := search.Fold(text)
	for _, term := range search.Tokenize(query) {
		if strings.Contains(folded, term) {
			return true
		}
	}
	return false
}

// remove incrementally deindexes a single concept (used by concept_delete).
func (l *liveIndex) remove(id string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.idx.Remove(id)
	delete(l.meta, id)
}

// parseConceptMeta extracts the frontmatter title and body from a concept's
// raw content (frontmatter + body).
func parseConceptMeta(content string) conceptMeta {
	f := search.SplitFields(content)
	return conceptMeta{Title: f.Title, Body: f.Body}
}

// extractSnippet returns an excerpt (~maxChars runes) of body around the
// first occurrence of any tokenized term of query, or the first maxChars
// runes of body as a fallback (no term found, or empty query/body).
func extractSnippet(body, query string, maxChars int) string {
	body = strings.TrimSpace(search.CapExcerptText(body))
	if body == "" {
		return ""
	}
	if maxChars <= 0 {
		maxChars = 200
	}

	// Terms are folded (D246), so they are looked for in a folded copy of the
	// body. Folding is one rune for one rune, so a rune offset in the copy is
	// the same offset in body, and the excerpt keeps the accents as written.
	folded := search.Fold(body)
	bytePos := -1
	for _, term := range search.Tokenize(query) {
		if idx := strings.Index(folded, term); idx >= 0 && (bytePos < 0 || idx < bytePos) {
			bytePos = idx
		}
	}

	runes := []rune(body)
	if bytePos < 0 {
		if len(runes) <= maxChars {
			return string(runes)
		}
		return strings.TrimSpace(string(runes[:maxChars])) + "…"
	}

	pos := utf8.RuneCountInString(folded[:bytePos])
	start := pos - maxChars/2
	if start < 0 {
		start = 0
	}
	end := start + maxChars
	if end > len(runes) {
		end = len(runes)
		start = end - maxChars
		if start < 0 {
			start = 0
		}
	}

	snippet := string(runes[start:end])
	if start > 0 {
		snippet = "…" + snippet
	}
	if end < len(runes) {
		snippet = snippet + "…"
	}
	return strings.TrimSpace(snippet)
}
