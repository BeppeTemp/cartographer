package core

import (
	"strings"
	"testing"
)

// AC-plugin-path-spellings-2
func TestOddSpellingsAreRefused(t *testing.T) {
	for r, plain := range map[string]string{
		"\u017f": "s", "\u212a": "k", "\ufb00": "ff", "\ufb01": "fi", "\ufb02": "fl", "\ufb03": "ffi", "\ufb04": "ffl", "\ufb05": "st", "\ufb06": "st",
	} {
		esc := map[string]string{"\u017f": `\u017f`, "\u212a": `\u212a`, "\ufb00": `\ufb00`, "\ufb01": `\ufb01`, "\ufb02": `\ufb02`, "\ufb03": `\ufb03`, "\ufb04": `\ufb04`, "\ufb05": `\ufb05`, "\ufb06": `\ufb06`}[r]
		want := "has " + esc + ` in a segment: a file system may read it as "` + plain + `", so write "` + plain + `"`
		for _, g := range []string{"{home}/a" + r + "/x/*", "{home}/a[" + r + "]/x", "{home}/a" + r + "*"} {
			if got := GlobProblem(g); got != want {
				t.Errorf("GlobProblem(%q) = %q, want %q", g, got, want)
			}
		}
		for _, c := range []struct {
			path    string
			project bool
		}{{"{home}/.x/a" + r, false}, {".x/a" + r, true}, {"{home}/.x/a" + r + "*/y", false}} {
			_, err := parsePathTpl(c.path, c.project, shDir, false)
			if err == nil || !strings.HasSuffix(err.Error(), `" `+want) || !strings.Contains(err.Error(), esc+`*`) && strings.Contains(c.path, "*") {
				t.Errorf("parsePathTpl(%q) = %v, want %q", c.path, err, want)
			}
		}
	}
	for _, g := range []string{"{home}/.con?g/x", "{home}/Stra\u00dfen/*"} {
		if why := GlobProblem(g); strings.Contains(why, "in a segment: a file system") {
			t.Errorf("GlobProblem(%q) = %q", g, why)
		}
	}
}
