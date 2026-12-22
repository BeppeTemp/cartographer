package mcpserver

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/lint"
)

const (
	gateIndexMap     = "---\ntype: Map\ntitle: Ops\nrequired_fields: [timestamp]\n---\n"
	gateIndexPage    = "---\ntype: Note\ntitle: Page\ntimestamp: 2026-01-01\n---\nx\n"
	gateIndexRetired = "---\ntype: Note\ntitle: Old\nstatus: deprecated\ntimestamp: 2026-01-01\n---\nx\n"
)

// gateIndexKB writes files verbatim over a KB whose Map "ops" requires a
// timestamp of its pages.
func gateIndexKB(t *testing.T, files map[string]string) (*Server, *kb.KB) {
	t.Helper()
	s, k := graphToolKBWithKB(t, nil)
	all := map[string]string{"ops/_map.md": gateIndexMap}
	for rel, content := range files {
		all[rel] = content
	}
	for rel, content := range all {
		p := filepath.Join(k.DataRoot(), filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return s, k
}

func gateResult(t *testing.T, s *Server, ids ...string) (map[string]interface{}, []string) {
	t.Helper()
	args, err := json.Marshal(map[string]interface{}{"changed_ids": ids})
	if err != nil {
		t.Fatal(err)
	}
	out := decodeJSON(t, mustText(t, s, "gate_check", string(args)))
	var found []string
	for _, f := range out["lint_findings"].([]interface{}) {
		m := f.(map[string]interface{})
		found = append(found, m["check"].(string)+" "+m["path"].(string)+" "+m["message"].(string))
	}
	sort.Strings(found)
	return out, found
}

func lintOn(t *testing.T, k *kb.KB, path string) []string {
	t.Helper()
	all, err := lint.Run(k, "", false)
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, f := range all {
		if f.Path == path {
			found = append(found, f.Check+" "+f.Path+" "+f.Message)
		}
	}
	sort.Strings(found)
	return found
}

// #2898.
// AC-gate-index-rules-1: the gate on a Map's index says what lint says on it.
// AC-gate-index-rules-2: it never gets a page rule, in either spelling.
// AC-gate-index-rules-4: other reserved files warn, absent ones stay unknown.
func TestGateCheckJudgesAMapIndexLikeLint(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		files map[string]string
		want  []string // checks lint has on the index
	}{
		{"clean", map[string]string{"ops/index.md": "# Ops\n- [[ops/page]]\n"}, nil},
		{"dead link", map[string]string{"ops/index.md": "# Ops\n- [[ops/page]]\n- [[ops/missing]]\n"}, []string{"broken_link"}},
		{"missing entry", map[string]string{"ops/index.md": "# Ops\n"}, []string{"index_incomplete"}},
		{"stale generated", map[string]string{
			"ops/_map.md":  "---\ntype: Map\ntitle: Ops\nindex: generated\nrequired_fields: [timestamp]\n---\n",
			"ops/index.md": "# Ops\n" + kb.IndexBlockBegin + "\n" + kb.IndexBlockEnd + "\n",
		}, []string{"index_stale"}},
		{"retired entry", map[string]string{
			"ops/index.md": "# Ops\n- [[ops/page]]\n- [[ops/old]]\n- [[ops/other]]\n",
			"ops/old.md":   gateIndexRetired,
			"ops/other.md": gateIndexPage,
		}, []string{"index_lists_retired"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.files["ops/page.md"] = gateIndexPage
			s, k := gateIndexKB(t, tc.files)
			want := lintOn(t, k, "ops/index.md")
			var checks []string
			for _, f := range want {
				checks = append(checks, strings.Fields(f)[0])
			}
			if !slices.Equal(checks, tc.want) {
				t.Fatalf("lint on the index = %q, want checks %v", want, tc.want)
			}
			// #2929: the bare name of the Map is its index.
			for _, id := range []string{"ops/index", "ops/index.md", "ops"} {
				out, got := gateResult(t, s, id)
				if !slices.Equal(got, want) {
					t.Errorf("%s: findings = %q, lint has %q", id, got, want)
				}
				if out["pass"] != (len(want) == 0) {
					t.Errorf("%s: pass = %v with %d finding(s): %v", id, out["pass"], len(want), out)
				}
				if w, ok := out["warnings"]; ok {
					t.Errorf("%s: warnings %v", id, w)
				}
			}
			// Both spellings, a written page whose entry is the one at stake
			// and a deleted page the index still links: on the index, still
			// what lint says.
			_, got := gateResult(t, s, "ops/index", "ops/index.md", "ops/page", "ops/missing")
			got = slices.DeleteFunc(got, func(f string) bool { return !strings.Contains(f, " ops/index.md ") })
			if !slices.Equal(got, want) {
				t.Errorf("index with its pages: findings = %q, lint has %q", got, want)
			}
		})
	}

	s, _ := gateIndexKB(t, map[string]string{
		"index.md":     "# Root\n",
		"ops/index.md": "# Ops\n",
		"ops/log.md":   "# Log\n",
	})
	for _, id := range []string{"ops/log", "ops/_map", "ops/_map.md", "index"} {
		out, got := gateResult(t, s, id)
		w := gateWarnings(t, s, `{"changed_ids":["`+id+`"]}`)
		if out["pass"] != true || len(got) != 0 || len(w) != 1 ||
			!strings.Contains(w[0], `"`+id+`"`) || !strings.Contains(w[0], "not a concept") {
			t.Errorf("%s: pass %v, findings %q, warnings %q", id, out["pass"], got, w)
		}
	}
	for _, id := range []string{"nope/index", "ops/_archive"} {
		w := gateWarnings(t, s, `{"changed_ids":["`+id+`"]}`)
		if len(w) != 1 || !strings.Contains(w[0], "nothing was checked for it") {
			t.Errorf("%s: warnings %q", id, w)
		}
	}
}

// #2898.
// AC-gate-index-rules-3: an expanded concept named by its index id is judged as
// the concept.
func TestGateCheckJudgesAnExpandedConceptAsAConcept(t *testing.T) {
	t.Parallel()
	s, _ := gateIndexKB(t, map[string]string{
		"ops/index.md":      "# Ops\n- [[ops/page]]\n",
		"ops/page/index.md": "---\ntype: Note\ntitle: Page\n---\nx\n",
	})
	_, want := gateResult(t, s, "ops/page")
	if !slices.ContainsFunc(want, func(f string) bool { return strings.HasPrefix(f, "missing_required_field ") }) {
		t.Fatalf("ops/page: findings = %q", want)
	}
	for _, id := range []string{"ops/page/index", "ops/page/index.md"} {
		out, got := gateResult(t, s, id)
		if out["pass"] != false || !slices.Equal(got, want) {
			t.Errorf("%s: pass %v, findings %q, want %q", id, out["pass"], got, want)
		}
	}
}

// #2929: a concept with the id of a Map is still checked as that concept.
func TestGateCheckBareMapNameThatIsAConcept(t *testing.T) {
	t.Parallel()
	s, _ := gateIndexKB(t, map[string]string{
		"ops.md":       "---\ntype: Note\ntitle: Ops\n---\nx\n",
		"ops/page.md":  gateIndexPage,
		"ops/index.md": "# Ops\n", // index_incomplete, not to be reported
	})
	_, got := gateResult(t, s, "ops")
	if slices.ContainsFunc(got, func(f string) bool { return strings.Contains(f, " ops/index.md ") }) {
		t.Fatalf("findings = %q, want those of the concept ops.md only", got)
	}
}

// #2929: a folder that is no Map or Journal has no index to stand for.
func TestGateCheckBareFolderNameIsNotAMap(t *testing.T) {
	t.Parallel()
	s, _ := gateIndexKB(t, map[string]string{
		"nomap/page.md": gateIndexPage,
		"assets/a.txt":  "x\n",
	})
	for _, id := range []string{"nomap", "assets"} {
		w := gateWarnings(t, s, `{"changed_ids":["`+id+`"]}`)
		if len(w) != 1 || !strings.Contains(w[0], "nothing was checked for it") {
			t.Errorf("%s: warnings %q", id, w)
		}
	}
}
