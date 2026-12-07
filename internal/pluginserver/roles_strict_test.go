package pluginserver

import (
	"strings"
	"testing"
)

// A role file is one strict YAML document: an alias or a second document is
// refused, as in the atlas and branding declarations.
func TestParseRoleIsStrictYAML(t *testing.T) {
	const base = "description: reader\nrules:\n  - access: r\n"
	if _, err := parseRole([]byte(base)); err != nil {
		t.Fatalf("a plain role is refused: %v", err)
	}
	for name, doc := range map[string]string{
		"alias":       "description: &d reader\nrules:\n  - access: r\nalias: *d\n",
		"alias value": "x: &a [read]\ndescription: *a\nrules:\n  - access: r\n",
		"second doc":  base + "---\ndescription: other\n",
		"unknown key": base + "bogus: 1\n",
	} {
		_, err := parseRole([]byte(doc))
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		if name == "alias" || name == "second doc" {
			if !strings.Contains(err.Error(), "alias") && !strings.Contains(err.Error(), "second") {
				t.Errorf("%s: unexpected error %v", name, err)
			}
		}
	}
}
