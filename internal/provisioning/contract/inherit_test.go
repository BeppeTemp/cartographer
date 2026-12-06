package contract

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInheritMark(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for name, tc := range map[string]struct {
		body string
		want bool
	}{
		"yes":    {"---\nname: yes\ndescription: d\ninherit: true\n---\nx\n", true},
		"no":     {"---\nname: no\ndescription: d\ninherit: false\n---\nx\n", false},
		"absent": {"---\nname: absent\ndescription: d\n---\nx\n", false},
		"word":   {"---\nname: word\ndescription: d\ninherit: yes please\n---\nx\n", false},
		"nofm":   {"inherit: true\n", false},
	} {
		p := filepath.Join(dir, name+".md")
		if err := os.WriteFile(p, []byte(tc.body), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := skillMarkedInherit(p); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
	if skillMarkedInherit(filepath.Join(dir, "missing.md")) {
		t.Error("a missing file is not marked")
	}
}

func TestRevisionWithoutProjectionIsUnchanged(t *testing.T) {
	t.Parallel()
	m := MergeArtifacts([]Artifact{{Kind: "skill", Name: "a", Source: "kb:x", ContentHash: "h"}})
	if RevisionWith(m, nil) != m.Revision {
		t.Fatal("no projection must keep the revision")
	}
	if got := RevisionWith(m, []Artifact{{Kind: "skill", Name: "b", Source: "kb:y", ContentHash: "h2"}}); got == m.Revision || strings.TrimSpace(got) == "" {
		t.Fatalf("a projection must move it: %s", got)
	}
}
