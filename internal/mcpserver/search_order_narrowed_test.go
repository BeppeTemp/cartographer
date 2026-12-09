package mcpserver

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/sqlindex"
)

// What a caller who reads part of a KB is shown, in what order and in which
// seeds, is a function of the concepts it reads: a concept it cannot read, added
// in bulk, changes neither the order of the hits nor the seeds a graph walk
// starts from. The fixture makes the terms' rarity flip when the unreadable
// concepts are counted, which flips the whole-index ranking of the two pages.

func pad(n int) string { return strings.Repeat("pad ", n) }

// The unreadable concepts repeat the term whose rarity moves the order on the
// given backend: the in-memory index flips on alpha, FTS5's bm25 on beta.
func orderFixture(hidden int, sql bool) map[string]string {
	term := "alpha alpha "
	if sql {
		term = "beta beta "
	}
	files := map[string]string{
		"ops/v1.md": "alpha alpha alpha beta " + pad(30) + "\n",
		"ops/v2.md": "beta beta beta alpha " + pad(30) + "\n",
		"ops/v3.md": "beta " + pad(33) + "\n",
	}
	for i := range hidden {
		files[fmt.Sprintf("hidden/h%d.md", i)] = term + pad(30) + "\n"
	}
	return files
}

// orderProbe runs the narrowed reader's calls on a KB with the given number of
// unreadable concepts and returns what it was shown.
func orderProbe(t *testing.T, hidden int, sql bool, tool, args string) string {
	t.Helper()
	s, k := graphToolKBWithKB(t, orderFixture(hidden, sql))
	if sql {
		ix, err := sqlindex.Open(filepath.Join(t.TempDir(), "search.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ix.Close() })
		if w, _ := rebuildSQLIndex(k, ix); w == 0 {
			t.Fatal("fixture: nothing indexed")
		}
		s = New("test")
		RegisterKBTools(s, k, Deps{SQLIndex: ix})
	}
	text, isErr := callJSON(t, s, restrictedContext(narrowedPolicy), tool, args)
	if isErr {
		t.Fatalf("%s: %s", tool, text)
	}
	return text
}

func hitIDs(t *testing.T, text string) []string {
	t.Helper()
	var ids []string
	for _, r := range scoreResults(t, text, "results") {
		var h struct{ ID string }
		if err := json.Unmarshal(r, &h); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, h.ID)
	}
	return ids
}

func TestSearchNarrowedOrderIgnoresHiddenConcepts(t *testing.T) {
	t.Parallel()
	for _, sql := range []bool{false, true} {
		for _, args := range []string{
			`{"query":"alpha beta"}`,
			`{"query":"alpha beta","limit":1}`,
		} {
			name := fmt.Sprintf("sql=%v/%s", sql, args)
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				want := hitIDs(t, orderProbe(t, 0, sql, "search", args))
				got := hitIDs(t, orderProbe(t, 60, sql, "search", args))
				if len(want) == 0 || fmt.Sprint(want) != fmt.Sprint(got) {
					t.Errorf("hits move with concepts the caller cannot read: %v then %v", want, got)
				}
			})
		}
	}
}

func TestGraphContextNarrowedSeedsIgnoreHiddenConcepts(t *testing.T) {
	t.Parallel()
	for _, sql := range []bool{false, true} {
		t.Run(fmt.Sprintf("sql=%v", sql), func(t *testing.T) {
			t.Parallel()
			args := `{"query":"alpha beta"}`
			want := orderProbe(t, 0, sql, "graph_context", args)
			got := orderProbe(t, 60, sql, "graph_context", args)
			if want != got {
				t.Errorf("graph_context moves with concepts the caller cannot read:\n%s\n%s", want, got)
			}
		})
	}
}

// A term that matches more readable concepts than narrowedCandidateCap is read
// in one bounded pass, and which of them are candidates is decided by the
// readable concepts alone: concepts the caller cannot read, added in bulk,
// leave the page where it was.
func TestSearchNarrowedPastCandidateCapIgnoresHiddenConcepts(t *testing.T) {
	t.Parallel()
	for _, sql := range []bool{false, true} {
		t.Run(fmt.Sprintf("sql=%v", sql), func(t *testing.T) {
			t.Parallel()
			probe := func(hidden int) []string {
				files := map[string]string{}
				for i := range narrowedCandidateCap + 100 {
					files[fmt.Sprintf("ops/m%05d.md", i)] = strings.Repeat("alpha ", 1+i%7) + pad(20) + "\n"
				}
				for i := range hidden {
					files[fmt.Sprintf("hidden/h%d.md", i)] = strings.Repeat("alpha ", 9) + pad(20) + "\n"
				}
				s, k := graphToolKBWithKB(t, files)
				if sql {
					ix, err := sqlindex.Open(filepath.Join(t.TempDir(), "search.db"))
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { ix.Close() })
					if w, _ := rebuildSQLIndex(k, ix); w == 0 {
						t.Fatal("fixture: nothing indexed")
					}
					s = New("test")
					RegisterKBTools(s, k, Deps{SQLIndex: ix})
				}
				text, isErr := callJSON(t, s, restrictedContext(narrowedPolicy), "search", `{"query":"alpha","limit":50}`)
				if isErr {
					t.Fatalf("search: %s", text)
				}
				return hitIDs(t, text)
			}
			want, got := probe(0), probe(300)
			if len(want) != 50 || fmt.Sprint(want) != fmt.Sprint(got) {
				t.Errorf("page moves with concepts the caller cannot read: %v then %v", want, got)
			}
		})
	}
}

func narrowedSearchOver(t *testing.T, files map[string]string, sql bool, args string) []string {
	t.Helper()
	s, k := graphToolKBWithKB(t, files)
	if sql {
		ix, err := sqlindex.Open(filepath.Join(t.TempDir(), "search.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ix.Close() })
		if w, _ := rebuildSQLIndex(k, ix); w == 0 {
			t.Fatal("fixture: nothing indexed")
		}
		s = New("test")
		RegisterKBTools(s, k, Deps{SQLIndex: ix})
	}
	text, isErr := callJSON(t, s, restrictedContext(narrowedPolicy), "search", args)
	if isErr {
		t.Fatalf("search: %s", text)
	}
	return hitIDs(t, text)
}

// The OR pass runs on the readable full matches alone: unreadable concepts
// that match every term do not switch it off.
func TestSearchNarrowedOrFallbackIgnoresHiddenConcepts(t *testing.T) {
	t.Parallel()
	for _, sql := range []bool{false, true} {
		t.Run(fmt.Sprintf("sql=%v", sql), func(t *testing.T) {
			t.Parallel()
			probe := func(hidden int) []string {
				files := map[string]string{
					"ops/both.md":  "gamma delta " + pad(10) + "\n",
					"ops/gamma.md": "gamma " + pad(10) + "\n",
					"ops/delta.md": "delta " + pad(10) + "\n",
					"ops/unrel.md": "other " + pad(10) + "\n",
					"hidden/x0.md": "gamma delta " + pad(10) + "\n",
				}
				for i := range hidden {
					files[fmt.Sprintf("hidden/h%d.md", i)] = "gamma delta " + pad(10) + "\n"
				}
				return narrowedSearchOver(t, files, sql, `{"query":"gamma delta"}`)
			}
			want, got := probe(0), probe(30)
			if len(want) != 3 || fmt.Sprint(want) != fmt.Sprint(got) {
				t.Errorf("partial hits move with unreadable concepts: %v then %v", want, got)
			}
		})
	}
}

// A hit the FTS5 backend finds by substring that no query token matches scores
// 0 and follows the scored ones, by id.
func TestSearchNarrowedSubstringHit(t *testing.T) {
	t.Parallel()
	files := map[string]string{
		"ops/a-token.md": "alpha " + pad(10) + "\n",
		"ops/z-sub.md":   "alphabet " + pad(10) + "\n",
		"ops/b-sub.md":   "alphabetical " + pad(10) + "\n",
		"ops/a-two.md":   "alpha " + pad(10) + "\n",
	}
	got := narrowedSearchOver(t, files, true, `{"query":"alpha"}`)
	want := []string{"ops/a-token", "ops/a-two", "ops/b-sub", "ops/z-sub"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("sql hits = %v, want %v", got, want)
	}
}

// The candidates of one request are one budget: a request that runs many
// queries (glossary variants, title terms) shares narrowedCandidateCap between
// them, with at least one page per query.
func TestSearchPassNarrowedWindowIsOneBudget(t *testing.T) {
	t.Parallel()
	p := &searchPass{}
	p.plan(9)
	p.plan(81) // the first plan wins
	total := 0
	for range 81 {
		w := p.narrowedWindow(20)
		if w > narrowedCandidateCap/9 && w != 20 {
			t.Fatalf("window %d above its share", w)
		}
		total += w
		p.spent += w
	}
	if limit := narrowedCandidateCap + 81*20; total > limit {
		t.Errorf("request read %d candidates, bound %d", total, limit)
	}
	if got := (&searchPass{candidateCap: factNarrowedCap}).narrowedWindow(20); got != factNarrowedCap {
		t.Errorf("a lookup window = %d, want %d", got, factNarrowedCap)
	}
}
