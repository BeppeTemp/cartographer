package lint

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/kb"
)

// containsNode makes a KB named name whose default-branch settings.yaml
// contains the KBs of names (each name is also its repo).
func containsNode(t *testing.T, name string, names ...string) *kb.KB {
	t.Helper()
	k := tempKB(t)
	k.AuthName = name
	relGitIn(t, k, "remote", "add", "origin", "https://git.example.com/org/"+name+".git")
	if len(names) > 0 {
		text := "contains:\n"
		for _, n := range names {
			text += "  - {name: " + n + ", remote: git.example.com/org/" + n + "}\n"
		}
		if err := os.WriteFile(filepath.Join(k.Root, kb.SettingsFile), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		relGitIn(t, k, "add", kb.SettingsFile)
		relGitIn(t, k, "commit", "-q", "-m", "contains")
	}
	relGitIn(t, k, "update-ref", "refs/remotes/origin/main", "HEAD")
	relGitIn(t, k, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	return k
}

// AC-kb-contains-7
func TestContainsFindings(t *testing.T) {
	t.Parallel()
	a := containsNode(t, "a-kb", "b-kb", "gone-kb")
	b := containsNode(t, "b-kb", "c-kb")
	c := containsNode(t, "c-kb", "a-kb")
	mountAll(map[string]*kb.KB{"a-kb": a, "b-kb": b, "c-kb": c}, []string{"a-kb", "b-kb", "c-kb"}, nil)
	fs, err := ContainsFindings(a, a.Mounts())
	if err != nil || len(fs) != 1 || fs[0].Check != "kb_contains_cycle" {
		t.Fatalf("%+v, %v", fs, err)
	}
	if !reflect.DeepEqual(fs[0].OtherKBs, []string{"b-kb", "c-kb"}) {
		t.Errorf("OtherKBs = %v, want the path b-kb, c-kb", fs[0].OtherKBs)
	}

	if m := fs[0].Message; !strings.Contains(m, `remove the entry "b-kb" from `+"`contains`"+` in the settings.yaml of a-kb`) {
		t.Errorf("the cycle message does not name the entry and the KB that holds it: %q", m)
	}

	self := containsNode(t, "s-kb", "s-kb")
	mountAll(map[string]*kb.KB{"s-kb": self}, []string{"s-kb"}, nil)
	if fs, err := ContainsFindings(self, self.Mounts()); err != nil || len(fs) != 1 || fs[0].Check != "kb_contains_cycle" || len(fs[0].OtherKBs) != 0 {
		t.Errorf("self: %+v, %v", fs, err)
	}

	// Two parents of one KB, and a contained KB nobody mounts: no finding.
	p := containsNode(t, "p-kb", "x-kb", "y-kb", "missing-kb")
	x := containsNode(t, "x-kb", "z-kb")
	y := containsNode(t, "y-kb", "z-kb")
	z := containsNode(t, "z-kb")
	mountAll(map[string]*kb.KB{"p-kb": p, "x-kb": x, "y-kb": y, "z-kb": z}, []string{"p-kb", "x-kb", "y-kb", "z-kb"}, nil)
	if fs, err := ContainsFindings(p, p.Mounts()); err != nil || len(fs) != 0 {
		t.Errorf("diamond + missing: %+v, %v", fs, err)
	}

	// Another remote is the same finding as a missing KB.
	q := containsNode(t, "q-kb", "r-kb")
	r := containsNode(t, "other-kb")
	mountAll(map[string]*kb.KB{"q-kb": q, "r-kb": r}, []string{"q-kb", "r-kb"}, nil)
	if fs, err := ContainsFindings(q, q.Mounts()); err != nil || len(fs) != 1 || fs[0].Check != "kb_contains_unresolved" {
		t.Errorf("remote_mismatch: %+v, %v", fs, err)
	}
}

// AC-kb-contains-7: the check is a KB-level one no write gate or repair sees.
func TestContainsCycleNeverBlocksAWrite(t *testing.T) {
	t.Parallel()
	s, ok := Spec("kb_contains_cycle")
	if !ok {
		t.Fatal("kb_contains_cycle is not registered")
	}
	if s.OnWrite || s.AvoidableAtWrite || len(s.FixKinds) > 0 || s.Level != LevelKB || s.Category != CategoryKB || !s.Panel {
		t.Errorf("%+v must be a KB-level panel check no write gate or repair sees", s)
	}
}

// #2754: the too_deep text says what to do, and an unreadable item says so.
func TestContainsTooDeepNamesARemedy(t *testing.T) {
	t.Parallel()
	const n = 70
	nodes := map[string]*kb.KB{}
	names := make([]string, 0, n)
	for i := 0; i < n; i++ {
		name := fmt.Sprintf("c%02d-kb", i)
		names = append(names, name)
		if i+1 < n {
			nodes[name] = containsNode(t, name, fmt.Sprintf("c%02d-kb", i+1))
		} else {
			nodes[name] = containsNode(t, name)
		}
	}
	mountAll(nodes, names, nil)
	fs, err := ContainsFindings(nodes[names[0]], nodes[names[0]].Mounts())
	if err != nil || len(fs) != 1 || !strings.Contains(fs[0].Message, "shorten the chain or split the tree") {
		t.Fatalf("%+v, %v", fs, err)
	}
}
