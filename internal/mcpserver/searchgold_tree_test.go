package mcpserver

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/sqlindex"
)

// The search gold of a tree of KBs: the pages of the flat corpus spread over
// three KBs, asked from one end with `lineage` (the ancestors) or `subtree`
// (the descendants). A case wants a page that lives in another KB of the tree,
// named as "<kb>/<page id>": a page of the right id in the wrong KB is a miss.

var goldTreeKBs = []string{"kb-a", "kb-b", "kb-c"}

// goldTreeTypes are the types of the tree cases, with the argument that asks
// them and the KB it is asked from.
//
//	ancestor kb-c depends on kb-b depends on kb-a; asked from kb-c with lineage
//	subtree  kb-a contains kb-b contains kb-c; asked from kb-a with subtree
var goldTreeTypes = []struct{ Type, Arg, From string }{
	{"ancestor", "lineage", "kb-c"},
	{"subtree", "subtree", "kb-a"},
}

// goldTree returns the files of each KB (path to body) and the tree cases, a
// pure function of the flat corpus: a cluster of pages lives in one KB (cluster
// c in KB c mod 3), and the title and body cases of every page that is not in
// the KB the question is asked from are kept. A cluster is never split: its
// neighbours name each other's words in their bodies, and a neighbour in a
// nearer KB that matches in full would tie the wanted page at rank 1 of its own
// KB and win the interleave (D135 compares no score across KBs), which is the
// merge's rule and not a ranking drift this gold is there to notice.
func goldTree() (map[string]map[string]string, []goldCase) {
	files, cases := goldCorpus()
	perKB := map[string]map[string]string{}
	for _, n := range goldTreeKBs {
		perKB[n] = map[string]string{}
	}
	var out []goldCase
	for i := 0; i < len(cases); i += len(goldTypes) {
		home := goldTreeKBs[(i/len(goldTypes)/goldClusterSz)%len(goldTreeKBs)]
		id := cases[i].Want[0]
		perKB[home][id+".md"] = files[id+".md"]
		for _, tt := range goldTreeTypes {
			if home == tt.From {
				continue
			}
			for _, c := range cases[i : i+2] { // title and body
				out = append(out, goldCase{Q: c.Q, Type: tt.Type, Want: []string{home + "/" + id}})
			}
		}
	}
	return perKB, out
}

// AC-search-gold-ci-7: the tree corpus is a pure function of the seed, and a
// case never wants a page of the KB it is asked from.
func TestSearchGold_TreeIsDeterministic(t *testing.T) {
	f1, c1 := goldTree()
	f2, c2 := goldTree()
	if fmt.Sprint(f1) != fmt.Sprint(f2) || fmt.Sprint(c1) != fmt.Sprint(c2) {
		t.Fatal("two runs of the tree generator differ")
	}
	from := map[string]string{}
	for _, tt := range goldTreeTypes {
		from[tt.Type] = tt.From
	}
	if len(c1) == 0 {
		t.Fatal("no tree case")
	}
	for _, c := range c1 {
		kbName, page, _ := strings.Cut(c.Want[0], "/")
		if _, ok := f1[kbName][page+".md"]; !ok || kbName == from[c.Type] {
			t.Fatalf("case %+v wants %q: not a page of another KB of the tree", c, c.Want[0])
		}
	}
}

// goldTreeRig mounts the three KBs, fills each with its pages and gives each
// KB of the fixture a backend ("memory" or "sqlite").
func goldTreeRig(t *testing.T, tt string, perKB map[string]map[string]string, sqlite bool) *relFixture {
	t.Helper()
	mk := func() Deps { return Deps{} }
	if sqlite {
		mk = func() Deps {
			ix, err := sqlindex.Open(filepath.Join(t.TempDir(), "search.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { ix.Close() })
			return Deps{SQLIndex: ix}
		}
	}
	contains, deps := map[string][]string(nil), map[string][]string(nil)
	if tt == "ancestor" {
		deps = map[string][]string{"kb-c": {"kb-b"}, "kb-b": {"kb-a"}}
	} else {
		contains = map[string][]string{"kb-a": {"kb-b"}, "kb-b": {"kb-c"}}
	}
	f := newTreeFixtureWith(t, mk, goldTreeKBs, contains, deps)
	for n, files := range perKB {
		k := f.byName[n]
		if err := k.CreateMap("ops", "ops", "map", nil); err != nil {
			t.Fatal(err)
		}
		for rel, body := range files {
			writeKBFile(t, k, filepath.FromSlash(rel), body)
		}
	}
	return f
}

// AC-search-gold-ci-7: recall@10 and MRR of `search` with lineage and with
// subtree, per backend, against the floors of goldFloors.
func TestSearchGold_Tree(t *testing.T) {
	perKB, cases := goldTree()
	measured := map[string]goldFloor{}
	failing := map[string][]goldResult{}
	for _, backend := range []string{"memory", "sqlite"} {
		for _, tt := range goldTreeTypes {
			f := goldTreeRig(t, tt.Type, perKB, backend == "sqlite")
			s := f.srv[tt.From]
			var ranks []int
			key := "search/" + backend + "/" + tt.Type
			for _, c := range cases {
				if c.Type != tt.Type {
					continue
				}
				args, _ := json.Marshal(map[string]any{"query": c.Q, "limit": goldSearchK, tt.Arg: true})
				text, isErr := callJSON(t, s, lineageAdmin(), "search", string(args))
				if isErr {
					t.Fatalf("%s %q: %s", key, c.Q, text)
				}
				var out struct {
					Results []struct{ ID, KB string } `json:"results"`
				}
				if err := json.Unmarshal([]byte(text), &out); err != nil {
					t.Fatalf("%s %q: %v", key, c.Q, err)
				}
				var hits []string
				for _, r := range out.Results {
					hits = append(hits, r.KB+"/"+r.ID)
				}
				r := goldResult{c: c, hits: hits, rank: goldRank(hits, c.Want, goldSearchK)}
				ranks = append(ranks, r.rank)
				if r.rank != 1 {
					failing[key] = append(failing[key], r)
				}
			}
			recall, mrr := goldScore(ranks)
			measured[key] = goldFloor{recall, mrr}
		}
	}
	goldJudge(t, measured, failing)
}
