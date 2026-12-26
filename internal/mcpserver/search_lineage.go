package mcpserver

import (
	"slices"
	"sort"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/kb"
)

// searchQuery is what a lineage search is asked: the query, the total number
// of hits and D322's include_archived, where nil is absent.
type searchQuery struct {
	Query           string
	Limit           int
	IncludeArchived *bool
	// Subtree is set when the call asked for `subtree`: the block then names
	// the descendants and the notes speak of both directions.
	Subtree bool
	// Wide is set when the call asked for `wide`: only the truncation note
	// differs from a subtree call.
	Wide bool
	// WithHash fills each kept hit's content_hash.
	WithHash bool

	// onPass, set by a test, is called before each pass with the name of the
	// KB it is about to read.
	onPass func(name string)
}

// lineageOutOfScope is an ancestor the caller reads but the connection is not
// bound to, with how to bind it (bindHint, by connection kind).
type lineageOutOfScope struct {
	KB   string `json:"kb"`
	Hint string `json:"hint"`
}

// lineageBlock is the `lineage` field of the answer. Lists are [] when empty
// (D1327); the booleans appear only when true.
type lineageBlock struct {
	Searched   []string            `json:"searched"`
	OutOfScope []lineageOutOfScope `json:"out_of_scope"`
	Truncated  bool                `json:"truncated,omitempty"`
	// LeftOut and LeftOutMore are set by a wide search past the cap.
	LeftOut     []string `json:"left_out,omitempty"`
	LeftOutMore int      `json:"left_out_more,omitempty"`
	Unavailable bool     `json:"unavailable,omitempty"`
	// Subtree is the names of Searched that are descendants: present only for
	// a call with `subtree`, [] when none (D1327).
	Subtree *[]string `json:"subtree,omitempty"`
}

// lineageAnswer is the merge of the passes of one lineage search, before any
// side effect: whoever calls searchLineage records misses and stamps.
type lineageAnswer struct {
	Hits       []searchHit
	Mode       string
	ExpandedTo []string
	Lineage    lineageBlock
	// Cut: a KB's list or the merged one was cut to the limit. Held is the sum
	// of what each searched KB held, a floor of the matches. Lineage.Truncated
	// is another fact: KBs not searched.
	Cut  bool
	Held int
	// Skipped: a KB of the plan could not be read, and Lineage does not name it.
	Skipped bool
	// ArchivedFallback: nothing live matched in the whole lineage, these are
	// archived entries (D322), decided once for the lineage.
	ArchivedFallback bool
	// RelatedSeeds are the named KB's kept hits: the related block follows the
	// named KB's graph only.
	RelatedSeeds []searchHit
	// Notes say why the lineage is not the whole of what was asked.
	Notes []string
	// Kept lists, per KB name, the ids of its hits the merge kept (the ones a
	// caller stamps as surfaced).
	Kept map[string][]string
}

// searchLineage runs one searchKB per KB of plan, nearest first, and merges
// them by rank interleave (no raw score is compared across KBs, D135): full
// matches before partial ones, then the rank inside the hit's own KB, then
// the KB's place in the lineage, then the id. At most q.Limit hits. It
// records nothing: no miss, no surfaced stamp, no audit, no refresh.
func searchLineage(ctx requestContext, k *kb.KB, plan lineagePlan, q searchQuery) (lineageAnswer, error) {
	ans := lineageAnswer{Kept: map[string][]string{}}
	ans.Lineage = lineageBlock{Searched: append([]string{}, plan.Searched...), OutOfScope: []lineageOutOfScope{}, Truncated: plan.Truncated, LeftOut: plan.LeftOut, LeftOutMore: plan.LeftOutMore, Unavailable: plan.Unavailable}
	for _, n := range plan.OutOfScope {
		ans.Lineage.OutOfScope = append(ans.Lineage.OutOfScope, lineageOutOfScope{KB: n, Hint: bindHint(ctx, n)})
	}
	unavailableNote := "the dependencies of this KB could not be read: only this KB was searched"
	truncatedNote := "the lineage has more KBs than one search reads: the farthest were not searched"
	if q.Subtree {
		d := append([]string{}, plan.Descendants...)
		ans.Lineage.Subtree = &d
		unavailableNote = "the KBs this one depends on or groups could not be read: the answer may leave some out"
		truncatedNote = "this KB reaches more KBs than one search reads: the farthest were not searched"
		if q.Wide {
			truncatedNote = "this connection has more KBs than one search reads: the rest were not searched (see left_out)"
		}
	}
	if plan.Unavailable {
		ans.Notes = append(ans.Notes, unavailableNote)
	}
	if plan.Truncated {
		ans.Notes = append(ans.Notes, truncatedNote)
	}

	type source struct {
		name string
		st   *kbSearchState
		pass *searchPass // one per KB for the whole request, never shared across KBs
	}
	var sources []source
	skipped := map[string]bool{}
	for i, n := range plan.Searched {
		var st *kbSearchState
		if i == 0 {
			st = searchStateFor(k)
		} else if m := k.Mounts(); m != nil {
			if t, ok := m.Lookup(n); ok {
				st = searchStateSeenBy(ctx, t)
			}
		}
		if st == nil {
			skipped[n] = i > 0 // the named KB stays
			continue
		}
		if i > 0 {
			done, ok := st.k.Use() // its index stays open until the search ends
			if !ok {
				skipped[n] = true
				continue
			}
			defer done()
		}
		sources = append(sources, source{name: n, st: st, pass: &searchPass{}})
	}
	// Only what was read is told as searched, to the caller and to the audit.
	unread := func(n string) bool { return skipped[n] }
	ans.Lineage.Searched = slices.DeleteFunc(ans.Lineage.Searched, unread)
	if ans.Lineage.Subtree != nil {
		*ans.Lineage.Subtree = slices.DeleteFunc(*ans.Lineage.Subtree, unread)
	}
	ans.Skipped = len(ans.Lineage.Searched) < len(plan.Searched)

	round := func(skipArchived bool) ([]rankedHit, error) {
		var all []rankedHit
		ans.Cut, ans.Held = false, 0 // the counts of the round that is kept
		for pos, src := range sources {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if q.onPass != nil {
				q.onPass(src.name)
			}
			// An ancestor the caller reads only in part does not expand the
			// query with its glossary: the variants are unattributed in the
			// merged list, so they would tell what that glossary holds.
			narrowed := pos > 0 && !WholeVisible(ctx, src.st.k, false)
			res, err := searchKB(ctx, src.st, src.pass, q.Query, kbSearchOpts{Limit: q.Limit, SkipArchived: skipArchived, NoGlossary: narrowed})
			if err != nil {
				return nil, err
			}
			ans.Held += res.Held
			ans.Cut = ans.Cut || res.Held > q.Limit
			if pos == 0 {
				ans.Mode = res.Mode
			}
			ans.ExpandedTo = unionStrings(ans.ExpandedTo, res.ExpandedTo)
			full, partial := 0, 0
			for _, h := range res.Hits {
				h.KB = src.name
				rank := &full
				if h.Partial {
					rank = &partial
				}
				all = append(all, rankedHit{hit: h, rank: *rank, pos: pos})
				*rank++
			}
		}
		return all, nil
	}

	skipArchived := q.IncludeArchived == nil || !*q.IncludeArchived
	all, err := round(skipArchived)
	if err != nil {
		return lineageAnswer{}, err
	}
	// Archived fallback (D322), decided for the lineage: only when no KB of it
	// has a live match.
	if len(all) == 0 && q.IncludeArchived == nil {
		liveVariants := ans.ExpandedTo
		ans.ExpandedTo = nil
		afterwards, err := round(false)
		if err != nil {
			return lineageAnswer{}, err
		}
		if len(afterwards) > 0 {
			all, ans.ArchivedFallback = afterwards, true
		} else {
			ans.ExpandedTo = liveVariants
		}
	}
	sort.SliceStable(all, func(i, j int) bool { return rankedLess(all[i], all[j]) })
	if q.Limit > 0 && len(all) > q.Limit {
		all = all[:q.Limit]
		ans.Cut = true
	}
	ans.Hits = make([]searchHit, 0, len(all)) // [] when empty, never null (D1327)
	for _, r := range all {
		ans.Hits = append(ans.Hits, r.hit)
		ans.Kept[r.hit.KB] = append(ans.Kept[r.hit.KB], r.hit.ID)
		if len(plan.Searched) > 0 && r.hit.KB == plan.Searched[0] {
			ans.RelatedSeeds = append(ans.RelatedSeeds, r.hit)
		}
	}
	if q.WithHash {
		// The hash is of the page in the hit's own KB, never of the named
		// KB's page with the same id: each kept hit is read through the KB
		// that holds it, and only the hits the cut kept are read.
		byKB := map[string]*kb.KB{}
		for _, src := range sources {
			byKB[src.name] = src.st.k
		}
		for i := range ans.Hits {
			if i >= searchHashMaxHits {
				break // the rest carry no hash; handleSearch says so
			}
			t := byKB[ans.Hits[i].KB]
			if t == nil {
				continue
			}
			one := []searchHit{ans.Hits[i]}
			if err := fillContentHashes(ctx, t, one); err != nil {
				return lineageAnswer{}, err
			}
			ans.Hits[i].ContentHash = one[0].ContentHash
		}
	}
	return ans, nil
}

// rankedHit is a hit with its rank inside its own KB's full or partial group
// and the KB's place in the lineage.
type rankedHit struct {
	hit  searchHit
	rank int
	pos  int
}

func rankedLess(a, b rankedHit) bool {
	if a.hit.Partial != b.hit.Partial {
		return !a.hit.Partial
	}
	if a.rank != b.rank {
		return a.rank < b.rank
	}
	if a.pos != b.pos {
		return a.pos < b.pos
	}
	return strings.Compare(a.hit.ID, b.hit.ID) < 0
}

// unionStrings appends to dst the entries of src it does not hold yet.
func unionStrings(dst, src []string) []string {
	for _, s := range src {
		found := false
		for _, d := range dst {
			if d == s {
				found = true
				break
			}
		}
		if !found {
			dst = append(dst, s)
		}
	}
	return dst
}
