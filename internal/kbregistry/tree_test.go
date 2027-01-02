package kbregistry

import (
	"slices"
	"strings"
	"testing"
)

const treeTeam = "https://git.example.com/team/"

// AC-kb-tree-clone-2
func TestTreeGroup(t *testing.T) {
	t.Parallel()
	for _, address := range []string{treeTeam + "root-kb", "ssh://git@git.example.com/team/root-kb", "git@git.example.com:team/root-kb.git"} {
		r, err := NewTreeRoot(address)
		if err != nil {
			t.Fatal(err)
		}
		for remote, in := range map[string]bool{
			"git.example.com/team/kb-a":                   true,
			"ssh://git@git.example.com:22/team/kb-a":      true,
			treeTeam + "sub/deep/kb-a":                    true,
			"https://git.example.com/other/kb-a":          false,
			"https://git.example.com/team-x/kb-a":         false,
			"https://git.example.com/Team/kb-a":           false,
			"https://git.example.com/kb-a":                false,
			"https://git.example.com:8443/team/kb-a":      false,
			"https://other.example.com/team/kb-a":         false,
			"https://git.example.com/team/../other/kb-a":  false,
			"https://user:secret@git.example.com/team/kb": false,
		} {
			c := r.Child(remote)
			if got := len(c.Tries) > 0; got != in {
				t.Errorf("%s in the group of %s = %v", remote, address, got)
			}
			if strings.Contains(c.Address+c.Key+strings.Join(c.Tries, " "), "secret") {
				t.Errorf("%s: the password is kept in %+v", remote, c)
			}
		}
	}
	for _, address := range []string{"https://git.example.com/root-kb", "file:///srv/team/root-kb", "/srv/team/root-kb"} {
		r, err := NewTreeRoot(address)
		if err != nil {
			t.Fatal(err)
		}
		if c := r.Child("git.example.com/srv/team/kb-a"); len(c.Tries) != 0 {
			t.Errorf("%s has a group: %v", address, c.Tries)
		}
	}
}

// AC-kb-tree-clone-6: what is handed to git for a child.
func TestTreeChildAddresses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		root, child string
		tries       []string
	}{
		{treeTeam + "root-kb", "http://tok@git.example.com/team/kb-a", []string{treeTeam + "kb-a"}},
		{treeTeam + "root-kb", "git://git.example.com/team/kb-a", []string{treeTeam + "kb-a"}},
		{treeTeam + "root-kb", "https://tok@git.example.com/team/kb-a", []string{treeTeam + "kb-a"}},
		{treeTeam + "root-kb", "ssh://git@git.example.com/team/kb-a", []string{treeTeam + "kb-a", "ssh://git@git.example.com/team/kb-a"}},
		{"git@git.example.com:team/root-kb", "git.example.com/team/kb-a", []string{"git@git.example.com:team/kb-a"}},
		{"http://git.example.com/team/root-kb", "http://git.example.com/team/kb-a", []string{"http://git.example.com/team/kb-a"}},
	} {
		r, err := NewTreeRoot(tc.root)
		if err != nil {
			t.Fatal(err)
		}
		if got := r.Child(tc.child).Tries; !slices.Equal(got, tc.tries) {
			t.Errorf("%s under %s: tries %v, want %v", tc.child, tc.root, got, tc.tries)
		}
	}
}
