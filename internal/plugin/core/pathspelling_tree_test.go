package core

import (
	"strings"
	"testing"
)

// AC-plugin-path-spellings-5
func TestPluginFilesDifferingByAnOddLetterAreDuplicates(t *testing.T) {
	for odd, plain := range map[string]string{
		"\u00df": "ss", "\u1e9e": "ss", "\u017f": "s", "\u212a": "k", "\ufb00": "ff", "\ufb01": "fi",
		"\ufb02": "fl", "\ufb03": "ffi", "\ufb04": "ffl", "\ufb05": "st", "\ufb06": "st",
	} {
		_, problems := ReadTree([]TreeFile{{Path: "a/" + plain}, {Path: "a/" + odd}}, Options{})
		if !strings.Contains(strings.Join(problems, "\n"), "duplicate path") {
			t.Errorf("%q: problems = %q", odd, problems)
		}
	}
}
