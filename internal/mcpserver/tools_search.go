package mcpserver

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/okf"
	"github.com/BeppeTemp/cartographer/internal/search"
	"github.com/BeppeTemp/cartographer/internal/sqlindex"
)

// --- search ---

// searchInputSchema is the single input schema of the search tool. Keyword
// search is the only mode (D135): the removed `mode`/`use_semantic` arguments
// are deliberately absent from it and rejected by the handler.
var searchInputSchema = json.RawMessage(`{
	"type": "object",
	"required": ["query"],
	"properties": {
		"query": {"type": "string"},
		"scope": {"type": "string"},
		"limit": {"type": "integer"},
		"record_miss": {"type": "boolean"},
		"include_archived": {"type": "boolean"},
		"related": {"type": "integer"},
		"lineage": {"type": "boolean"},
		"subtree": {"type": "boolean"},
		"wide": {"type": "boolean"},
		"with_hash": {"type": "boolean"}
	}
}`)

// snippetMaxChars bounds the excerpt size returned alongside each search hit
// (D70): with the default limit and this budget, a search response stays well
// under the average TestSearchDefaultAnswerBudget enforces.
const snippetMaxChars = 200

// searchDefaultLimit is the number of hits when the caller passes no limit
// (D70; D1185 had lowered it to 8, D1354 restored it: an agent that sees 8 hits
// instead of 20 misses the page that holds the answer). An explicit limit is
// honoured as it is.
const searchDefaultLimit = 20

// searchHashMaxHits bounds the hits `with_hash` reads: an explicit limit is
// honoured as it is, but each hash is a file read, so a huge limit must not
// read every matching page in one call. The hits past it are returned
// without a hash and the answer's note says so.
const searchHashMaxHits = 100

// searchFacetMaxBytes caps the type and status copied into a hit: they are
// free frontmatter strings, and every hit would carry them whole.
const searchFacetMaxBytes = 64

// capFacet cuts s to searchFacetMaxBytes on a rune boundary.
func capFacet(s string) string {
	if len(s) <= searchFacetMaxBytes {
		return s
	}
	n := searchFacetMaxBytes
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// onContentHashRead is a test seam: called with each id fillContentHashes is
// about to read. Nil in production.
var onContentHashRead func(id string)

// searchCentralityBeta caps the centrality prior at +20% (D251): enough to
// reorder near-ties, too little to lift a weak match over a strong one.
// maxPriorWindow caps the candidates the prior re-ranks.
const (
	searchCentralityBeta = 0.2
	maxPriorWindow       = 100
	// narrowedCandidateCap bounds the candidates of a caller who reads part of
	// the KB for a whole request (the query, its glossary variants, the title
	// terms of an orphan's advice): every readable match is read in one
	// unranked pass and scored once, up to this many, shared between the
	// request's queries (searchPass.narrowedWindow). Past it the candidates are
	// the first readable matches by id, so the answer still does not depend on
	// what the caller cannot read. The work of a request is linear in the
	// matches plus this many scored hits, with one page of `limit` hits of
	// slack per sub-query once the budget is spent.
	narrowedCandidateCap = 2000
)

type searchHit struct {
	ID string `json:"id"`
	// KB names the KB that holds the hit: set only by a lineage search, whose
	// hits come from several KBs; a search of one KB leaves it empty.
	KB      string  `json:"kb,omitempty"`
	Score   float64 `json:"score"`
	Title   string  `json:"title,omitempty"`
	Snippet string  `json:"snippet,omitempty"`
	// Archived marks a hit that is an archived concept (D322): only the
	// archived fallback and include_archived return those.
	Archived bool `json:"archived,omitempty"`
	// Type and Status are the page's frontmatter type and status, from the
	// same facets as Bytes; absent when empty.
	Type   string `json:"type,omitempty"`
	Status string `json:"status,omitempty"`
	// Partial marks a hit that matched only some query terms (D343): it comes
	// from the OR pass and ranks after every full match.
	Partial bool `json:"partial,omitempty"`
	// Read is "whole" for a page that must be read whole: a journal entry, or a
	// type its map lists in read_whole (D1207). A hit names no section (D1354):
	// the snippet may be the best section's excerpt, but the hit does not steer
	// the agent to read that section alone.
	Read string `json:"read,omitempty"`
	// Bytes is the concept file's size (D301, D779): what reading it whole
	// costs, so an agent can choose outline or section before paying it.
	Bytes int64 `json:"bytes"`
	// ContentHash is the page's content_hash as concept_read gives it (the
	// if_match of a write), set only by with_hash and only for a returned hit.
	ContentHash string `json:"content_hash,omitempty"`
}

// unscoredHit is a hit as a caller who does not read the whole KB gets it:
// results in ranking order, with no score. The embedded hit's Score is
// shadowed by the shallower, nil and omitted one, so the field is absent, not
// zero.
type unscoredHit struct {
	searchHit
	Score *float64 `json:"score,omitempty"`
}

// reportedHits is the hits a caller is shown: as they are for a caller who
// reads the whole KB, without the score for a narrowed one.
func reportedHits(ctx requestContext, k *kb.KB, hits []searchHit) interface{} {
	if WholeVisible(ctx, k, false) {
		return hits
	}
	out := make([]unscoredHit, len(hits))
	for i, h := range hits {
		out[i] = unscoredHit{searchHit: h}
	}
	return out
}

// searchHitLess orders hits: full matches before partial ones whatever the
// score (D343), then score, then id.
func searchHitLess(a, b searchHit) bool {
	if a.Partial != b.Partial {
		return !a.Partial
	}
	if a.Score != b.Score {
		return a.Score > b.Score
	}
	return a.ID < b.ID
}

// toolSearch returns the keyword search tool (D135: keyword is the only mode).
// Two paths, chosen by deps:
//
//   - deps.SQLIndex != nil: SQLite FTS5, falling back to the in-memory index
//     when FTS5 fails. Modes reported: keyword_fts5 / keyword on fallback.
//   - otherwise: the in-memory keyword index. Mode reported: keyword.
func toolSearch(k *kb.KB, rec *searchReconciler, misses *searchMissLog, reads *readAccessLog, deps Deps) Tool {
	description := "Keyword search over concepts; returns IDs, best first (all terms preferred, then OR fallback)."
	if deps.SQLIndex != nil {
		description = "Keyword search over concepts (SQLite FTS5, substring matching); returns IDs, best first."
	}
	description += " read: \"whole\" = read it whole. Glossary aliases match (expanded_to). scope is a map name or id prefix, never a KB name. lineage: true adds the KBs this one depends on; subtree: true those it groups; wide: true searches every KB of this connection you can read. with_hash: true adds each hit's content_hash."

	return Tool{
		Name:        "search",
		AlwaysLoad:  true,
		ReadOnly:    true,
		Description: description,
		InputSchema: searchInputSchema,
		// Removed arguments (D135), accepted only to answer them with their own message.
		HiddenArguments: []string{"mode", "use_semantic"},
		Handler: func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
			return handleSearch(ctx, k, rec, misses, reads, deps, args)
		},
	}
}

// handleSearch is the only search handler. It keeps both keyword paths
// verbatim: the plain in-memory one, and the FTS5 one with its native
// snippet() excerpts (D70) and in-memory fallback.
func handleSearch(ctx requestContext, k *kb.KB, rec *searchReconciler, misses *searchMissLog, reads *readAccessLog, deps Deps, args json.RawMessage) (ToolResult, error) {
	var params struct {
		Query string `json:"query"`
		Scope string `json:"scope"`
		Limit int    `json:"limit"`
		// RecordMiss false keeps a verification probe out of the miss log
		// (D319); absent means true.
		RecordMiss *bool `json:"record_miss"`
		// IncludeArchived (D322): absent hides archived concepts unless
		// nothing live matches, true returns both, false never falls back.
		IncludeArchived *bool `json:"include_archived"`
		// Related sizes the related block (D781): absent is the default, 0
		// turns it off.
		Related *int `json:"related"`
		// Lineage also searches the ancestors of the KB, merged in one answer;
		// absent or false is the search of this KB alone.
		Lineage bool `json:"lineage"`
		// Subtree also searches the KBs this one groups (its `contains`,
		// transitively), merged in the same answer, alone or with Lineage.
		Subtree bool `json:"subtree"`
		// Wide searches every KB of the connection the caller reads, after
		// the related ones; lineage and subtree add nothing to it.
		Wide bool `json:"wide"`
		// WithHash adds each returned hit's content_hash.
		WithHash bool `json:"with_hash"`
		// Mode and UseSemantic are declared only to reject them: semantic and
		// hybrid search are gone (D135), and a stale caller must fail loudly
		// instead of silently receiving keyword results it did not ask for.
		Mode        string `json:"mode"`
		UseSemantic bool   `json:"use_semantic"`
	}
	if err := json.Unmarshal(args, &params); err != nil {
		return errorResult("invalid params: " + err.Error()), nil
	}
	if params.Mode != "" || params.UseSemantic {
		return errorResult("semantic and hybrid search have been removed: keyword search is the only mode, so 'mode' and 'use_semantic' are no longer accepted arguments"), nil
	}
	if params.Query == "" {
		return errorResult("'query' is required"), nil
	}
	if err := checkQuerySize("search", params.Query); err != nil {
		return errorResult(err.Error()), nil
	}

	// A scope is an id prefix of one KB: it has no meaning across several.
	if (params.Lineage || params.Subtree || params.Wide) && params.Scope != "" {
		arg := "lineage"
		if params.Wide {
			arg = "wide"
		} else if params.Subtree {
			arg = "subtree"
		}
		return errorResult("'scope' cannot be combined with '" + arg + "': a scope is an id prefix of one KB"), nil
	}

	limit := params.Limit
	if limit <= 0 {
		limit = searchDefaultLimit
	}

	skipArchived := params.IncludeArchived == nil || !*params.IncludeArchived
	// A narrowed principal's visibility is decided concept by concept (a map
	// descriptor and a stat each): the ranking's centrality prior decides it
	// for the whole graph, and the related block reads that answer back.
	if !WholeVisible(ctx, k, false) {
		ctx = withVisibilityMemo(ctx, k)
	}
	var lin *lineageAnswer
	var hits []searchHit
	var mode string
	var expandedTo []string
	archivedFallback := false
	cut, held := false, 0 // the limit cut the hits; at least held pages match
	if params.Lineage || params.Subtree || params.Wide {
		var plan lineagePlan
		var err error
		if params.Wide {
			plan, err = wideFor(ctx, k)
		} else {
			plan, err = reachFor(ctx, k, params.Lineage, params.Subtree)
		}
		if err != nil {
			return ToolResult{}, err
		}
		ans, err := searchLineage(ctx, k, plan, searchQuery{Query: params.Query, Limit: limit, IncludeArchived: params.IncludeArchived, Subtree: params.Subtree || params.Wide, Wide: params.Wide, WithHash: params.WithHash})
		if err != nil {
			return ToolResult{}, err
		}
		lin = &ans
		hits, mode, expandedTo, archivedFallback = ans.Hits, ans.Mode, ans.ExpandedTo, ans.ArchivedFallback
		cut, held = ans.Cut, ans.Held
	} else {
		st := &kbSearchState{k: k, rec: rec, deps: deps, misses: misses, reads: reads}
		pass := &searchPass{} // one reconcile, one ranking view, one archived set for the whole request
		res, err := searchKB(ctx, st, pass, params.Query, kbSearchOpts{Scope: params.Scope, Limit: limit, SkipArchived: skipArchived})
		if err != nil {
			return ToolResult{}, err
		}
		// Archived fallback (D322): when nothing live matches and the caller did
		// not say include_archived, search again with archived concepts in, so
		// "the KB knows nothing" is never concluded from pages that are only
		// archived. An explicit false disables it (verification searches).
		if len(res.Hits) == 0 && params.IncludeArchived == nil {
			ares, err := searchKB(ctx, st, pass, params.Query, kbSearchOpts{Scope: params.Scope, Limit: limit})
			if err != nil {
				return ToolResult{}, err
			}
			if len(ares.Hits) > 0 {
				res, archivedFallback = ares, true
			}
		}
		hits, mode, expandedTo = res.Hits, res.Mode, res.ExpandedTo
		cut, held = res.Held > limit, res.Held
		if params.WithHash {
			if err := fillContentHashes(ctx, k, hits[:min(len(hits), searchHashMaxHits)]); err != nil {
				return ToolResult{}, err
			}
		}
	}
	// A scope no visible concept starts with is a wrong argument, not an empty
	// answer (D779): refused before the miss log, which would record a gap the
	// KB does not have.
	if len(hits) == 0 && params.Scope != "" {
		if msg := unmatchedScope(ctx, k, params.Scope); msg != "" {
			return errorResult(msg), nil
		}
	}
	// A miss is recorded only when every glossary variant came back empty
	// (D276), and only for a principal who sees the whole KB (D247).
	// For a narrowed token zero hits may only mean "hidden from you" — not a
	// gap — and recording it would show that user's queries to every
	// whole-KB reader of kb_status.
	// record_miss: false is a caller's probe, not a gap (D319).
	// A search that did not look at the whole KB (a scope, or archived pages
	// excluded by include_archived: false) found no gap of the KB, and the
	// re-check, which has neither filter, could not reproduce it.
	wholeKB := params.Scope == "" && (params.IncludeArchived == nil || *params.IncludeArchived)
	if len(hits) == 0 && wholeKB && (params.RecordMiss == nil || *params.RecordMiss) && WholeVisible(ctx, k, false) && (lin == nil || (!lin.Skipped && lineageAllWhole(ctx, k, lin.Lineage.Searched))) {
		misses.record(params.Query)
	}
	// A hit is surfaced, not read (D778): most hits are never opened, so only
	// concept_read stamps a read.
	// A lineage search stamps, in each KB, only the hits the merge kept (D778).
	if lin != nil {
		stampLineageSurfaced(ctx, k, reads, lin)
	} else if len(hits) > 0 {
		ids := make([]string, len(hits))
		for i, h := range hits {
			ids[i] = h.ID
		}
		reads.recordSurfaced(ids...)
	}
	if hits == nil {
		hits = []searchHit{} // a list is [] when empty, never null (D1327)
	}
	// A connection that serves several KBs: each hit of a search of one KB names
	// it, so an agent that runs one search per KB never pairs results by
	// position (#2823). A single-KB connection pays no bytes for it.
	if lin == nil && k.AuthName != "" && mountedReadableInSet(ctx, k) >= 2 {
		named := make([]searchHit, len(hits))
		for i, h := range hits {
			h.KB = k.AuthName
			named[i] = h
		}
		hits = named
	}
	result := map[string]interface{}{
		"query":   params.Query,
		"mode":    mode,
		"count":   len(hits),
		"results": reportedHits(ctx, k, hits),
	}
	if lin != nil {
		result["results"] = lineageReportedHits(ctx, k, lin.Lineage.Searched, hits)
	}
	if cut && len(hits) > 0 {
		result["truncated"] = true
		result["total_at_least"] = held
	}
	if len(expandedTo) > 0 {
		result["expanded_to"] = expandedTo
	}
	if err := ctx.Err(); err != nil {
		return ToolResult{}, err
	}
	seeds := hits
	if lin != nil {
		seeds = lin.RelatedSeeds // the named KB's graph only
	}
	if !archivedFallback {
		if block := relatedBlock(ctx, k, seeds, relatedLimit(params.Related)); len(block) > 0 {
			if lin != nil && len(lin.Lineage.Searched) > 0 {
				// The block follows the named KB's graph (the first searched).
				for i := range block {
					block[i].KB = lin.Lineage.Searched[0]
				}
			}
			result["related"] = block
		}
	}
	var notes []string
	if lin != nil {
		result["lineage"] = lin.Lineage
		notes = append(notes, lin.Notes...)
	}
	if archivedFallback {
		result["archived_fallback"] = true
		notes = append(notes, "no live concept matches; these are archived entries")
	}
	for _, h := range hits {
		if h.Partial {
			result["or_fallback"] = true
			notes = append(notes, "some terms matched only partially")
			break
		}
	}
	if params.WithHash && len(hits) > searchHashMaxHits {
		notes = append(notes, fmt.Sprintf("with_hash covers the first %d hits: the others carry no content_hash; read them with concept_read or search again with a narrower query", searchHashMaxHits))
	}
	if len(hits) == 0 && queryTooShort(params.Query) {
		notes = append(notes, "no term of the query has 3 characters: the index matches terms of at least 3 characters, so a shorter query may find nothing; use a longer term")
	}
	if len(notes) > 0 {
		result["note"] = strings.Join(notes, " ")
	}
	res := jsonResult(result)
	if lin != nil {
		// One audit record for the call, naming the other KBs it read.
		if names := joinAuditList(lin.Lineage.Searched[min(1, len(lin.Lineage.Searched)):]); names != "" {
			res.AuditResources = map[string]string{"lineage": names}
		}
	}
	return res, nil
}

// stampLineageSurfaced stamps as surfaced, in each KB, the ids of its hits the
// merge kept, and starts the background refresh of an ancestor whose sync is
// due, as readSyncWrap does for the KB a read lands on. The named KB's own
// refresh is the wrapper's. A KB the request sees as unmounted gets none.
func stampLineageSurfaced(ctx requestContext, k *kb.KB, namedReads *readAccessLog, lin *lineageAnswer) {
	m := k.Mounts()
	for i, name := range lin.Lineage.Searched {
		if i == 0 {
			namedReads.recordSurfaced(lin.Kept[name]...)
			continue
		}
		t, ok := m.Lookup(name)
		if !ok {
			continue
		}
		if st := searchStateFor(t); st != nil && namedReads != nil {
			// A nil log (the UI path) records nothing, for ancestors too.
			st.reads.recordSurfaced(lin.Kept[name]...)
		}
		if !unmountedSeenBy(ctx, t) && t.SyncInDue() && !t.ReadFetchBackingOff() {
			startReadRefresh(t, "search")
		}
	}
}

// lineageAllWhole reports whether the caller reads every searched KB whole: an
// empty lineage answer over a KB read in part may mean "hidden", not a gap, so
// it records no miss (D247).
func lineageAllWhole(ctx requestContext, k *kb.KB, searched []string) bool {
	m := k.Mounts()
	for i, name := range searched {
		t := k
		if i > 0 {
			var ok bool
			if t, ok = m.Lookup(name); !ok || !WholeVisible(ctx, t, false) {
				return false
			}
		}
	}
	return true
}

// lineageReportedHits is reportedHits for a merged list: a hit from a KB the
// caller reads only in part carries no score, whichever KB of the lineage it
// comes from (the score is KB-local and the series rule hides it for a
// partial reader).
func lineageReportedHits(ctx requestContext, k *kb.KB, searched []string, hits []searchHit) interface{} {
	whole := map[string]bool{}
	m := k.Mounts()
	for i, name := range searched {
		t := k
		if i > 0 {
			var ok bool
			if t, ok = m.Lookup(name); !ok {
				continue
			}
		}
		whole[name] = WholeVisible(ctx, t, false)
	}
	out := make([]interface{}, len(hits))
	for i, h := range hits {
		if whole[h.KB] {
			out[i] = h
		} else {
			out[i] = unscoredHit{searchHit: h}
		}
	}
	return out
}

// kbSearchOpts is what one pass of searchKB is asked.
type kbSearchOpts struct {
	Scope        string
	Limit        int
	SkipArchived bool
	// NoGlossary leaves the KB's glossary out of the pass: no variant is run
	// and none is reported.
	NoGlossary bool
}

// kbSearchResult is one KB's pass: its hits, annotated from that KB, the
// ranking mode and the glossary variants that matched.
type kbSearchResult struct {
	Hits       []searchHit
	Mode       string
	ExpandedTo []string
	// Held is the candidates the pass held before its cut to the limit: a
	// floor of the matches, never their total. Above the limit, the hits are cut.
	Held int
}

// searchKB runs the keyword search of one KB for the caller of ctx and
// annotates each hit from that same KB (bytes, archived, read). It has no
// side effect: no miss, no surfaced stamp, no refresh, so a handler of
// another KB can call it with that KB's state.
//
// The visibility memo holds one KB per context (visibility_memo.go): a pass
// over a KB other than the one the call named installs its own on a derived
// context, or it would shadow the named KB's, and every caller of the named
// KB keeps the context it had. pass is shared by the passes of one KB within
// one request (reconcile, ranking view, archived set), never across KBs.
func searchKB(ctx requestContext, st *kbSearchState, pass *searchPass, query string, o kbSearchOpts) (kbSearchResult, error) {
	k := st.k
	if !WholeVisible(ctx, k, false) {
		ctx = withVisibilityMemo(ctx, k)
	}
	hits, mode, expandedTo := expandedKeywordHitsPassG(ctx, k, st.rec, st.deps, pass, query, o.Scope, o.Limit, o.SkipArchived, o.NoGlossary)
	if err := ctx.Err(); err != nil {
		return kbSearchResult{}, err
	}
	sections := newSectionResolver(ctx, k, st.rec, st.deps, mode, query, expandedTo)
	for i := range hits {
		if err := ctx.Err(); err != nil {
			return kbSearchResult{}, err
		}
		f := k.ConceptFacets(okf.ConceptID(hits[i].ID))
		hits[i].Archived = f.Status == kb.StatusArchived
		hits[i].Bytes = f.Bytes
		hits[i].Type = capFacet(f.Type)
		hits[i].Status = capFacet(f.Status)
		sections.annotate(&hits[i], f.Type)
	}
	return kbSearchResult{Hits: hits, Mode: mode, ExpandedTo: expandedTo, Held: pass.held}, nil
}

// fillContentHashes sets each hit's ContentHash to the hash concept_read gives
// for the page (the same ReadConcept, so it is the page's if_match). It reads
// the file, never the graph cache or the SQLite index, whose hashes can lag a
// write. A page that vanished since the ranking leaves its hit without the
// field. The hits are the ones the answer returns, already readable by the
// caller. The caller bounds them (searchHashMaxHits).
func fillContentHashes(ctx requestContext, k *kb.KB, hits []searchHit) error {
	for i := range hits {
		if err := ctx.Err(); err != nil {
			return err
		}
		if onContentHashRead != nil {
			onContentHashRead(hits[i].ID)
		}
		if c, err := k.ReadConcept(okf.ConceptID(hits[i].ID)); err == nil {
			hits[i].ContentHash = c.ContentHash
		}
	}
	return nil
}

// queryTooShort reports whether no term of query reaches the index's
// three-character minimum, the reason an empty answer carries a note.
func queryTooShort(query string) bool {
	for _, t := range strings.Fields(query) {
		if utf8.RuneCountInString(strings.Trim(t, `"*()`)) >= 3 {
			return false
		}
	}
	return true
}

// Thresholds under which the best section's excerpt is not used (D1207): a body
// this small is as well excerpted from the page, and so is one the best section
// nearly fills.
const (
	sectionMinBodyBytes = 2048
	sectionMaxBodyPct   = 80
)

// sectionResolver flags, for the hits of one search response, the pages that
// must be read whole, and excerpts the snippet of a large page from the
// section that matched best. It never names that section (D1354): the hit
// steers the agent to the page, not to a piece of it. It runs after the
// ranking and only for the ids handleSearch returns, so graph_context's
// seeding and the write-time lookups (which call keywordHits) never pay for
// it, and a hidden concept, already filtered out of the hits, is never looked
// up (D1207).
type sectionResolver struct {
	ctx   requestContext
	k     *kb.KB
	rec   *searchReconciler
	deps  Deps
	fts   bool
	query string // the original query plus the glossary variants, OR-ed
	whole map[string]readWholeSpec
}

// readWholeSpec is one map's answer to "which pages are read whole".
type readWholeSpec struct {
	journal bool
	types   map[string]bool
}

func newSectionResolver(ctx requestContext, k *kb.KB, rec *searchReconciler, deps Deps, mode, query string, expandedTo []string) *sectionResolver {
	return &sectionResolver{
		ctx: ctx, k: k, rec: rec, deps: deps,
		fts:   mode == "keyword_fts5" && deps.SQLIndex != nil,
		query: strings.Join(append([]string{query}, expandedTo...), " "),
		whole: map[string]readWholeSpec{},
	}
}

// readsWhole reports whether the concept must be read whole: it lives in a
// journal, or its type is listed in its map's read_whole (D1207). An id with no
// map, or a map whose descriptor cannot be read, answers false. Each map's
// contract is read once per response.
func (r *sectionResolver) readsWhole(id, typ string) bool {
	mapName, _, nested := strings.Cut(id, "/")
	if !nested {
		return false
	}
	spec, ok := r.whole[mapName]
	if !ok {
		if c, err := r.k.ReadMapContract(mapName); err == nil {
			spec.journal = c.Kind == "journal"
			spec.types = map[string]bool{}
			for _, t := range c.ReadWhole {
				spec.types[t] = true
			}
		}
		r.whole[mapName] = spec
	}
	return spec.journal || (typ != "" && spec.types[typ])
}

// annotate sets h.Read, or replaces h.Snippet with the best section's excerpt.
func (r *sectionResolver) annotate(h *searchHit, typ string) {
	if r.readsWhole(h.ID, typ) {
		h.Read = "whole"
		return
	}
	body := r.rec.live.body(h.ID)
	if len(body) < sectionMinBodyBytes {
		return
	}
	var heading, snippet string
	found := false
	if r.fts {
		var err error
		heading, snippet, found, err = r.deps.SQLIndex.WithContext(r.ctx).BestSection(h.ID, r.query)
		if err != nil {
			fmt.Fprintf(os.Stderr, "cartographer: search section: %v\n", err)
			found = false
		} else if !found {
			return
		}
	}
	if !found {
		sec, ok := search.BestSection(body, r.query)
		if !ok {
			return
		}
		heading, snippet, found = sec.Heading, "", true
	}
	// The excerpt is cut from the section's own text, so the heading must
	// resolve in the body.
	text, ok := okf.ExtractSection(body, heading)
	if !ok || len(text)*100 >= sectionMaxBodyPct*len(body) {
		return
	}
	if snippet == "" {
		snippet = extractSnippet(text, r.query, snippetMaxChars)
	}
	h.Snippet = snippet
}

// scopePrefixesShown caps the maps and journals an unmatched-scope error
// lists.
const scopePrefixesShown = 30

// unmatchedScope returns the error for a scope that no concept the caller can
// see starts with, and "" when one does. Only visible concepts are compared and
// listed, so the answer says nothing about hidden ones. It costs a walk of the
// concept ids, paid only by a search that already came back empty.
func unmatchedScope(ctx requestContext, k *kb.KB, scope string) string {
	links, err := k.Links()
	if err != nil {
		return ""
	}
	whole := WholeVisible(ctx, k, false)
	visible := visiblePredicate(ctx, k)
	ids := make([]string, 0, len(links.Exists))
	for id := range links.Exists {
		ids = append(ids, string(id))
	}
	sort.Strings(ids)
	prefixes := []string{}
	seen := map[string]bool{}
	for _, id := range ids {
		if !whole && !visible(id) {
			continue
		}
		if strings.HasPrefix(id, scope) {
			return ""
		}
		// Trap: listed bare, without the slash. A narrowed token's scope is
		// authorized as a map name (policy.go), so "ops/" would be refused
		// where "ops" is allowed; the bare name is a prefix that works for all.
		top, _, nested := strings.Cut(id, "/")
		if !nested || seen[top] {
			continue
		}
		seen[top] = true
		prefixes = append(prefixes, top)
	}
	list := "none"
	if len(prefixes) > scopePrefixesShown {
		list = strings.Join(prefixes[:scopePrefixesShown], ", ") + ", …"
	} else if len(prefixes) > 0 {
		list = strings.Join(prefixes, ", ")
	}
	return fmt.Sprintf("scope %q matches no concept you can see in this KB: scope is a literal id prefix, usually a map name, not a KB name (the kb argument selects the KB). Maps and journals here: %s. Omit scope to search the whole KB.", scope, list)
}

// glossaryMaxVariants caps the queries one search runs through the glossary
// (D276), the original included: each variant is a full keywordHits pass.
const glossaryMaxVariants = 8

// expandedKeywordHits is keywordHits through the KB's glossary (D276): the
// query, then each variant the glossary derives from it, run with the same
// scope and limit and merged by concept ID keeping the best score. It returns
// the merged hits, the mode of the original query's pass, and the variants
// other than the original (nil when the glossary did not expand the query).
// A missing, unreadable or unparseable glossary expands nothing, so a KB
// without one searches exactly as before.
//
// Trap: on the FTS5 backend a term shorter than three characters matches
// nothing on its own (the trigram tokenizer, sqlindex.ftsTokens), so a query
// that is only a two-letter alias finds pages through its longer variants
// but never pages that use only the two-letter form.
func expandedKeywordHits(ctx requestContext, k *kb.KB, rec *searchReconciler, deps Deps, query, scope string, limit int, skipArchived bool) ([]searchHit, string, []string) {
	return expandedKeywordHitsPass(ctx, k, rec, deps, &searchPass{}, query, scope, limit, skipArchived)
}

// searchPass is the work one request shares between its passes (the original
// query, each glossary variant, the archived fallback): the reconcile with the
// files (D245), the PageRank percentiles of the view it validated, and the set
// of archived ids. Each used to be paid per pass, a graph validation among
// them. A pass is not safe for concurrent use: it belongs to one request.
type searchPass struct {
	reconciled   bool
	pctDone      bool
	pct          map[okf.ConceptID]float64
	archivedDone bool
	archived     map[okf.ConceptID]struct{} // nil when no view could be read

	// The candidates a narrowed caller's queries read (narrowedWindow): the
	// budget of the request (0 means narrowedCandidateCap), how many queries
	// it shares it between (0 means 1) and what they have read so far.
	candidateCap int
	planned      int
	spent        int

	// held is what the last expandedKeywordHitsPassG had before its cut to the
	// limit (keywordHitsPass sets it for one query), at most priorWindow.
	held int
}

// priorWindow is how many candidates a whole-KB query fetches for a page of
// limit hits (D251).
//
// Trap: it is at least limit+1, or a cut at limit >= maxPriorWindow could not
// be seen. It also caps the held count: a narrowed caller reads more
// candidates, and reporting them would make its count differ from the one of a
// whole-KB caller on a KB without the hidden pages (D249).
func priorWindow(limit int) int {
	window := max(min(3*limit, maxPriorWindow), limit)
	return max(window, limit+1) // limit+1 overflows only where window already holds
}

// narrowedWindow is how many candidates the next query of a narrowed caller
// may read: its share of what the request has left, and at least limit so a
// page can still be filled. A function of the request's own readable reads.
func (p *searchPass) narrowedWindow(limit int) int {
	budget := p.candidateCap
	if budget <= 0 {
		budget = narrowedCandidateCap
	}
	share := budget / max(p.planned, 1)
	return max(limit, min(share, budget-p.spent))
}

// plan records how many queries the request will run, once: the first caller
// to know wins.
func (p *searchPass) plan(queries int) {
	if p.planned == 0 {
		p.planned = queries
	}
}

// reconcile brings the indexes in line with the files, once per request.
func (p *searchPass) reconcile(rec *searchReconciler) {
	if p.reconciled {
		return
	}
	p.reconciled = true
	if _, err := rec.reconcile(); err != nil {
		fmt.Fprintf(os.Stderr, "cartographer: search: %v\n", err)
	}
}

// percentiles are the centrality prior's input (D251), computed on the view
// the request's reconcile validated, and once whatever the number of passes.
func (p *searchPass) percentiles(k *kb.KB, include func(string) bool) map[okf.ConceptID]float64 {
	if p.pctDone {
		return p.pct
	}
	p.pctDone = true
	if pct, ok := k.PageRankPercentilesOfLastView(include); ok {
		p.pct = pct
		return pct
	}
	pct, err := k.PageRankPercentiles(include)
	if err != nil {
		fmt.Fprintf(os.Stderr, "cartographer: search centrality: %v\n", err)
		return nil
	}
	p.pct = pct
	return pct
}

// archivedSet is the archived ids of the same view, nil when there is none.
func (p *searchPass) archivedSet(k *kb.KB) map[okf.ConceptID]struct{} {
	if !p.archivedDone {
		p.archivedDone = true
		p.archived, _ = k.ArchivedOfLastView()
	}
	return p.archived
}

// expandedKeywordHitsPass is expandedKeywordHits on a request's shared pass:
// it reconciles once, then runs every variant through keywordHitsPass.
func expandedKeywordHitsPass(ctx requestContext, k *kb.KB, rec *searchReconciler, deps Deps, pass *searchPass, query, scope string, limit int, skipArchived bool) ([]searchHit, string, []string) {
	return expandedKeywordHitsPassG(ctx, k, rec, deps, pass, query, scope, limit, skipArchived, false)
}

// expandedKeywordHitsPassG is expandedKeywordHitsPass that can leave the KB's
// glossary out: a lineage search does not expand with the glossary of an
// ancestor the caller reads only in part.
func expandedKeywordHitsPassG(ctx requestContext, k *kb.KB, rec *searchReconciler, deps Deps, pass *searchPass, query, scope string, limit int, skipArchived, noGlossary bool) ([]searchHit, string, []string) {
	pass.reconcile(rec)
	pass.held = 0 // of this call, not of an earlier one on the same pass
	// The one entry point of the keyword searches the server runs for a text
	// it did not receive as a tool argument (a stored title): a query above the
	// caps of argcaps.go is shortened here, and one with no word inside them
	// finds nothing. A tool's own query is refused above the caps before it
	// gets here, so for it this is the identity.
	if bounded := boundedQuery(query); bounded != query {
		if strings.TrimSpace(bounded) == "" {
			return nil, "keyword", nil
		}
		query = bounded
	}
	var variants []string
	if noGlossary {
		// no variants
	} else if st, err := k.ReadGlossary(); err == nil {
		variants = st.Glossary.Variants(search.Fold(query), glossaryMaxVariants)
	}
	pass.plan(max(len(variants), 1))
	if len(variants) <= 1 {
		hits, mode := keywordHitsPass(ctx, k, rec, deps, pass, query, scope, limit, skipArchived, true)
		return hits, mode, nil
	}
	// variants[0] is the folded query: run the query as typed instead, so the
	// original pass is byte-for-byte today's search.
	hits, mode := keywordHitsPass(ctx, k, rec, deps, pass, query, scope, limit, skipArchived, true)
	best := map[string]searchHit{}
	for _, h := range hits {
		best[h.ID] = h
	}
	held := pass.held
	for _, v := range variants[1:] {
		// A glossary alias can make a variant longer than the query it comes from.
		bv := boundedQuery(v)
		if strings.TrimSpace(bv) == "" {
			continue
		}
		vh, _ := keywordHitsPass(ctx, k, rec, deps, pass, bv, scope, limit, skipArchived, true)
		held = max(held, pass.held)
		for _, h := range vh {
			if cur, ok := best[h.ID]; !ok || (cur.Partial && !h.Partial) || (cur.Partial == h.Partial && h.Score > cur.Score) {
				best[h.ID] = h
			}
		}
	}
	merged := make([]searchHit, 0, len(best))
	for _, h := range best {
		merged = append(merged, h)
	}
	sort.Slice(merged, func(i, j int) bool { return searchHitLess(merged[i], merged[j]) })
	// The size of a union of cut lists depends on each ranking, which differs
	// for a narrowed caller: it counts only when no variant was cut.
	if held <= limit {
		held = len(merged)
	}
	pass.held = min(held, priorWindow(limit))
	if len(merged) > limit {
		merged = merged[:limit]
	}
	return merged, mode, variants[1:]
}

// keywordHitsReconciled is search's ranking, shared with graph_context's
// seeding (D242) so the two cannot disagree about which concepts match a
// query: the backend choice, FTS5 with its in-memory fallback, visibility
// filtering, merge and sort. It returns the hits and the mode search reports.
//
// The caller has reconciled the indexes with the files (D245) — the only
// freshness mechanism, no write path updates an index directly — and runs
// several queries in a row (the write-time repeated_fact lookups, D351), so
// that walk is paid once per call. snippets false skips the excerpts (#1276):
// the caller reads only the ids. candidateCap bounds what a narrowed caller's
// lookup reads (0: narrowedCandidateCap).
func keywordHitsReconciled(ctx requestContext, k *kb.KB, rec *searchReconciler, deps Deps, query, scope string, limit int, skipArchived, snippets bool, candidateCap int) ([]searchHit, string) {
	return keywordHitsPass(ctx, k, rec, deps, &searchPass{reconciled: true, candidateCap: candidateCap}, query, scope, limit, skipArchived, snippets)
}

func keywordHitsPass(ctx requestContext, k *kb.KB, rec *searchReconciler, deps Deps, pass *searchPass, query, scope string, limit int, skipArchived, snippets bool) ([]searchHit, string) {
	if rec.onSearch != nil {
		rec.onSearch(query)
	}
	live := rec.live
	visible := visiblePredicate(ctx, k)
	// skipArchived (D322) drops archived concepts inside the backend's own
	// filter, before its cut to the window, so the page is still full of live
	// hits (a post-filter would need an over-fetch and still be short). The
	// centrality prior below keeps the visibility-only predicate: an archived
	// concept still links, it just is not offered.
	pick := visible
	if skipArchived {
		archived := pass.archivedSet(k)
		pick = func(id string) bool {
			if !visible(id) {
				return false
			}
			if archived != nil {
				_, gone := archived[okf.ConceptID(id)]
				return !gone
			}
			return k.ConceptFacets(okf.ConceptID(id)).Status != kb.StatusArchived
		}
	}

	// Trap: fetch a window larger than the page (D251). The centrality prior
	// re-ranks after the backend's cut, so with only `limit` candidates it
	// could reorder the page but never let a central concept just below it in.
	// priorWindow also says why it is never less than limit+1.
	window := priorWindow(limit)
	// A caller who reads part of the KB is ranked on that part alone (below),
	// so the backend's cut, made on statistics of the whole index, must not
	// decide which hits are candidates: every readable match is.
	narrowed := !WholeVisible(ctx, k, false)
	if narrowed {
		window = pass.narrowedWindow(limit)
		window = max(window, limit+1)
	}

	// Read once per search: the OR pass and the re-scoring must agree, and the
	// setting can change under a long-lived index.
	lang := k.Language()

	var kwHits []searchHit
	mode := "keyword"
	useMem := deps.SQLIndex == nil
	if !useMem {
		// Prefer SQLite FTS5, fall back to the in-memory index when FTS5 fails.
		// The view stops with the request: a client that went away takes the
		// work with it (#2189).
		ix := deps.SQLIndex.WithContext(ctx).WithLanguage(lang)
		find := ix.SearchFTSFiltered
		// A narrowed caller's candidates are the readable matches, read in
		// one unranked pass (no OFFSET paging): their excerpts are cut for
		// the final page only (live.snippet below).
		if !snippets {
			find = ix.SearchFTSIDs
		}
		if narrowed {
			find = ix.SearchFTSReadable
		}
		sqlHits, err := find(query, scope, window, pick)
		if ctx.Err() != nil {
			return nil, mode // cancelled: no fallback to the in-memory index
		}
		if err != nil {
			useMem = true
		} else {
			mode = "keyword_fts5"
			for _, h := range sqlHits {
				if scope == "" || strings.HasPrefix(h.ID, scope) {
					kwHits = append(kwHits, searchHit{ID: h.ID, Score: h.Score, Snippet: h.Snippet, Partial: h.Partial})
				}
			}
		}
	}
	if useMem && ctx.Err() == nil {
		if narrowed {
			ids, partial := live.readableMatches(query, scope, window, pick, lang)
			for _, id := range ids {
				kwHits = append(kwHits, searchHit{ID: id, Partial: partial[id]})
			}
		} else {
			for _, h := range live.searchFiltered(query, scope, window, pick, lang) {
				kwHits = append(kwHits, searchHit{ID: h.ID, Score: h.Score, Partial: h.Partial})
			}
		}
	}

	// A narrowed caller's order is a function of what it reads: the backend's
	// score counts the document frequencies and lengths of every concept, and
	// those move with a page the caller cannot read. The candidates are
	// re-scored with the statistics of the readable concepts only.
	pass.spent += len(kwHits)
	if narrowed && len(kwHits) > 0 {
		ids := make([]string, len(kwHits))
		partial := map[string]bool{}
		for i, h := range kwHits {
			ids[i] = h.ID
			partial[h.ID] = h.Partial
		}
		scores := live.scoreAmong(query, ids, partial, visible, lang)
		for i := range kwHits {
			kwHits[i].Score = scores[kwHits[i].ID]
		}
	}

	// Centrality prior (D251): final = text × (1 + β·p), p the PageRank
	// percentile on the caller's visible graph, so a hidden hub cannot move
	// the order. A concept nothing links to has p = 0 and keeps its score.
	var include func(string) bool
	if !WholeVisible(ctx, k, false) {
		include = visible
	}
	if pct := pass.percentiles(k, include); pct != nil {
		for i := range kwHits {
			kwHits[i].Score *= 1 + searchCentralityBeta*pct[okf.ConceptID(kwHits[i].ID)]
		}
	}

	// Trap: the partial-last order must be applied after the prior, which
	// multiplies scores and could otherwise lift an OR-only hit over a full one.
	sort.Slice(kwHits, func(i, j int) bool { return searchHitLess(kwHits[i], kwHits[j]) })
	pass.held = min(len(kwHits), priorWindow(limit))
	if len(kwHits) > limit {
		kwHits = kwHits[:limit]
	}
	for i := range kwHits {
		if ctx.Err() != nil {
			break
		}
		kwHits[i].Title = live.title(kwHits[i].ID)
		if kwHits[i].Snippet == "" {
			kwHits[i].Snippet = live.snippet(kwHits[i].ID, query, snippetMaxChars)
		}
	}
	return kwHits, mode
}

// rebuildSQLIndex walks all KB concepts and upserts them into ix's FTS5
// table: `reindex(full: true)`, run by searchReconciler.rebuild. It returns
// the number of concepts actually committed and the number of failures (a
// failed Upsert, a failed Commit): with any, the index misses rows.
func rebuildSQLIndex(k *kb.KB, ix *sqlindex.Index) (written, failed int) {
	w := ix.Batch()
	defer w.Rollback()

	walkErr := k.WalkConcepts(func(id okf.ConceptID, content string) error {
		conceptID := string(id)
		contentHash := okf.ContentHash(content)

		assets, sig, _ := k.IndexableAssetText(id)                                                       // no assets (or not expanded): empty
		if err := w.Upsert(conceptID, assetContentHash(contentHash, sig), content, assets); err != nil { // skipped; Written counts the rest
			failed++
		}
		return nil
	})
	// A full rebuild reports no removal (the reported hashes are reset), so a
	// concept deleted since the last reconciliation is dropped here: every
	// persisted id whose file is gone. An id whose file is still there but
	// unreadable keeps its row, and a failed walk deletes nothing: both leave
	// the index stale instead of emptying it.
	onDisk, diskErr := k.ConceptIDsOnDisk()
	switch {
	case walkErr != nil || diskErr != nil:
		fmt.Fprintf(os.Stderr, "cartographer: search index: walk concepts: %v %v\n", walkErr, diskErr)
		failed++
	default:
		if persisted, err := ix.AllHashes(); err != nil {
			fmt.Fprintf(os.Stderr, "cartographer: search index: read SQLite hashes: %v\n", err)
			failed++
		} else {
			for id := range persisted {
				if !onDisk[okf.ConceptID(id)] {
					if err := w.Delete(id); err != nil {
						failed++
					}
				}
			}
		}
	}
	if err := w.Commit(); err != nil {
		fmt.Fprintf(os.Stderr, "cartographer: search index: SQLite commit: %v\n", err)
		failed++
	}

	return w.Written(), failed
}

// EnsureSQLIndexFresh reconciles SQLite FTS5 with the KB files at startup.
func EnsureSQLIndexFresh(k *kb.KB, ix *sqlindex.Index) (ReconcileStats, error) {
	return ReconcileIndex(k, nil, ix)
}

// mountedReadableInSet counts the KBs of the connection's routed set that are
// mounted here and that the caller reads: a name the set lists but nothing
// serves (`?kbs=a,gone`) makes no multi-KB connection (#2823).
func mountedReadableInSet(ctx requestContext, k *kb.KB) int {
	m := k.Mounts()
	n := 0
	for _, name := range routedSetFrom(ctx) {
		if !auth.PrincipalFromContext(ctx).Policy.HasKBAccess(name, false) {
			continue
		}
		if name != k.AuthName {
			if m == nil {
				continue
			}
			if _, ok := m.Lookup(name); !ok {
				continue
			}
		}
		n++
	}
	return n
}
