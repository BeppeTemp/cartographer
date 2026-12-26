package kbregistry

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/kb"
)

const base = "https://git.example.com/projects/"

func registry(t *testing.T, pages map[string]string) *kb.KB {
	t.Helper()
	root := t.TempDir()
	pages["index"] = "# kb-a\n"
	for id, content := range pages {
		p := filepath.Join(root, "data", filepath.FromSlash(id)+".md")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	k, err := kb.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func page(lines ...string) string {
	return "---\ntype: kb-entry\n" + strings.Join(lines, "\n") + "\n---\nBody.\n"
}

func read(t *testing.T, pages map[string]string) ([]Entry, []string) {
	t.Helper()
	rs, err := ParseRemotes([]string{base})
	if err != nil {
		t.Fatal(err)
	}
	entries, findings, err := Read(registry(t, pages), "kb-a", rs, func(role string) bool { return role == "app" })
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range findings {
		got = append(got, f.String())
	}
	return entries, got
}

func TestReadEntryWithBothPageForms(t *testing.T) {
	p := page("remote: " + base + "kb-p1")
	entries, findings := read(t, map[string]string{"kbs/kb-p1": p, "kbs/kb-p1/index": p})
	if len(entries) != 1 || len(findings) != 0 {
		t.Errorf("entries = %+v, findings = %v", entries, findings)
	}
}

// AC-kb-registry-4
func TestReadEntries(t *testing.T) {
	entries, _ := read(t, map[string]string{
		"kbs/kb-p2": page("lifecycle: archived"),
		"kbs/kb-p1": page("remote: "+base+"kb-p1", "branch: work", "owner: user", "parent: kb-p2",
			"visibility: internal", "project: R25", `grants: ["app:rw"]`),
		"kbs/kb-p3": page("remote: " + base + "kb-p3"),
	})
	want := []Entry{
		{Name: "kb-p1", Remote: base + "kb-p1", Branch: "work", Owner: "user", Parent: "kb-p2", Visibility: "internal",
			Project: "R25", Lifecycle: "active", Grants: []Grant{{Role: "app", Access: "rw"}}, DeclaredGrants: []string{"app:rw"}},
		{Name: "kb-p2", Visibility: "private", Lifecycle: "archived"},
		{Name: "kb-p3", Remote: base + "kb-p3", Visibility: "private", Lifecycle: "active"},
	}
	if !reflect.DeepEqual(entries, want) {
		t.Errorf("entries = %+v", entries)
	}

	ok := "remote: " + base + "x"
	for _, c := range []struct {
		name, content, want string
		used                bool
	}{
		{"my.kb", page(ok), `bad_name: invalid KB name "my.kb": only letters, digits, '-', and '_' are allowed`, false},
		{"x", page(), "missing_field: remote is required for an active entry", false},
		{"x", page("remote: https://git.example.com/other/x"), "remote_not_allowed: the remote is not under any prefix of registry.remotes in the server's configuration", false},
		{"x", page(ok, "lifecycle: gone"), `bad_lifecycle: "gone" is not active, archived or revoked`, false},
		{"x", page(ok, "visibility: all"), `bad_visibility: "all" is not private, internal or public`, false},
		{"x", page(ok, `grants: ["app:w"]`), `bad_grant: "app:w" is not <role>:<r|rw>`, false},
		{"x", page(ok, "grants: app:r"), `bad_grant: "app:r" is not <role>:<r|rw>`, false},
		{"x", page(ok, "project: "+strings.Repeat("a", 201)), "bad_project: at most 200 characters, no control character", false},
		{"x", page(ok, "owner: "+strings.Repeat("a", 201)), "bad_owner: at most 200 characters, no control character", false},
		{"x", page(ok, "branch: -x"), "bad_branch: ", false},
		{"x", "---\ntype: kb-entry\ngrants: [a\n---\n", "bad_frontmatter: ", false},
		{"x", "---\ntype: kb-entry\n", "bad_frontmatter: the frontmatter is not closed", false},
		{"x", page(ok, "parent: nobody"), `unknown_parent: no entry "nobody"`, true},
		{"x", page(ok, `grants: ["ghost:r"]`), `unknown_role: no role "ghost" in auth.roles; the grant is not applied`, true},
	} {
		entries, got := read(t, map[string]string{"kbs/" + c.name: c.content})
		prefix := `registry entry "` + c.name + `": ` + c.want
		if len(got) != 1 || !strings.HasPrefix(got[0], prefix) {
			t.Errorf("%q: findings %q, want %q", c.content, got, prefix)
		}
		if (len(entries) == 1) != c.used || (c.used && len(entries[0].Grants) != 0) {
			t.Errorf("%q: entries %+v", c.content, entries)
		}
	}
}

// AC-kb-registry-5
func TestReservedAndDuplicate(t *testing.T) {
	entries, got := read(t, map[string]string{
		"kbs/kb-p1":  page("remote: " + base + "one"),
		"kbs/kb-p2":  page("remote: git@git.example.com:projects/one.git"),
		"kbs/routed": page("remote: " + base + "two"),
		"kbs/kb-a":   page("remote: " + base + "three"),
	})
	want := []string{
		`registry entry "kb-a": reserved_name: the registry KB cannot have an entry of its own`,
		`registry entry "kb-p2": duplicate_remote: "kb-p1" already serves that remote`,
		`registry entry "routed": reserved_name: "routed" is the routed endpoint's path`,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("findings = %q", got)
	}
	if len(entries) != 1 || entries[0].Name != "kb-p1" {
		t.Errorf("entries = %+v", entries)
	}
}

func TestUnreadablePageIsAFinding(t *testing.T) {
	k := registry(t, map[string]string{
		"kbs/kb-p1": page("remote: " + base + "one"),
		"kbs/kb-p2": page("remote: " + base + "two"),
	})
	// ReadConcept refuses a concept whose expanded form goes through a link.
	if err := os.Symlink(t.TempDir(), filepath.Join(k.DataRoot(), "kbs", "kb-p2")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	rs, err := ParseRemotes([]string{base})
	if err != nil {
		t.Fatal(err)
	}
	entries, findings, err := Read(k, "kb-a", rs, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name != "kb-p1" {
		t.Errorf("entries = %+v", entries)
	}
	want := `registry entry "kb-p2": unreadable: the page cannot be read`
	if len(findings) != 1 || findings[0].String() != want {
		t.Errorf("findings = %v", findings)
	}
}

func TestIgnoresOtherTypes(t *testing.T) {
	entries, got := read(t, map[string]string{
		"kbs/note":   "---\ntype: Note\n---\n",
		"kbs/plain":  "no frontmatter\n",
		"notes/kb-x": page("remote: " + base + "x"),
	})
	if len(entries) != 0 || len(got) != 0 {
		t.Errorf("entries %+v, findings %q", entries, got)
	}
}

// Finding.Other is what hides another KB's name from who cannot read it.
func TestFindingsNameTheOtherEntry(t *testing.T) {
	rs, err := ParseRemotes([]string{base})
	if err != nil {
		t.Fatal(err)
	}
	_, findings, err := Read(registry(t, map[string]string{
		"kbs/kb-p1": page("remote: "+base+"one", "parent: nobody"),
		"kbs/kb-p2": page("remote: " + base + "one"),
	}), "kb-a", rs, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, f := range findings {
		got[f.Code] = f.Other
	}
	want := map[string]string{"unknown_parent": "nobody", "duplicate_remote": "kb-p1"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("other = %v", got)
	}
}
