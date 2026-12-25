package kbregistry

import (
	"path/filepath"
	"strings"
	"testing"
)

// AC-kb-registry-40
func TestRemotesAllows(t *testing.T) {
	dir := t.TempDir()
	rs, err := ParseRemotes([]string{"https://git.example.com/projects", "git@forge.example.com:team/one", "http://plain.example.com/g", dir})
	if err != nil {
		t.Fatal(err)
	}
	for remote, want := range map[string]bool{
		"https://git.example.com/projects":                true,
		"https://git.example.com/projects/kb-p1":          true,
		"https://git.example.com/projects/kb-p1.git":      true,
		"https://GIT.example.com:443/projects/kb-p1":      true,
		"git@git.example.com:projects/kb-p1.git":          true,
		"ssh://git@git.example.com:22/projects/kb-p1":     true,
		"https://git.example.com/projects-old/kb-p1":      false,
		"https://git.example.com/Projects/kb-p1":          false,
		"https://git.example.com/projects/../other":       false,
		"https://git.example.com/projects/%2e%2e/other":   false,
		"https://git.example.com/projects/./kb-p1":        false,
		"https://git.example.com/projects//kb-p1":         false,
		"git@git.example.com:projects/%2E%2E/other":       false,
		"https://git.example.com:8443/projects/kb-p1":     false,
		"http://git.example.com/projects/kb-p1":           false,
		"git://git.example.com/projects/kb-p1":            false,
		"https://git.example.com/projects/kb-p1?x=1":      false,
		"https://git.example.com/projects/kb-p1#x":        false,
		"https://u:secret@git.example.com/projects/kb-p1": false,
		"ext::git.example.com/projects":                   false,
		// Lowering U+0130 would give the allowed host.
		"https://g\u0130t.example.com/projects/kb-p1": false,
		"https://g%C4%B0t.example.com/projects/kb-p1": false,
		"git@g\u0130t.example.com:projects/kb-p1":     false,
		"git.example.com::projects/kb-p1":             false,
		// git would connect to evil.example, or read another path.
		"git@git.example.com:projects/kb@[evil.example]:repo":                        false,
		"ssh://git.example.com/projects/x@[evil.example]/repo":                       false,
		"ssh://git.example.com/projects/x%40%5Bevil.example%5D/repo":                 false,
		"https://git.example.com/projects/x@[evil.example]/repo":                     false,
		"ssh://evil.example%2Fx@git.example.com/projects/kb":                         false,
		"[evil.example]@git.example.com:projects/kb":                                 false,
		"file://" + filepath.ToSlash(dir) + "/kb@[x]/other/repo":                     false,
		"https://forge.example.com/team/one":                                         true,
		"https://forge.example.com/team/two":                                         false,
		"http://plain.example.com/g/kb":                                              true,
		"https://plain.example.com/g/kb":                                             true,
		filepath.Join(dir, "kb.git"):                                                 true,
		"file://" + "/" + strings.TrimPrefix(filepath.ToSlash(dir), "/") + "/kb.git": true,
		dir + "-old":                         false,
		filepath.ToSlash(dir) + "/../kb.git": false,
	} {
		if got := rs.Allows(remote); got != want {
			t.Errorf("Allows(%q) = %v, want %v", remote, got, want)
		}
	}
	for _, bad := range []string{"https://git.example.com", "git.example.com", "https://u:p@git.example.com/g", "https://git.example.com/g?x", "https://git.example.com/g#f", "relative/path", "/"} {
		if _, err := ParseRemotes([]string{bad}); err == nil || !strings.HasPrefix(err.Error(), "registry.remotes[0]: want a git URL") {
			t.Errorf("ParseRemotes(%q): %v", bad, err)
		}
	}
}
