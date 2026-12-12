package lint

import (
	"strings"
	"testing"
)

// R178: a secret_refs finding names the entry's position, never what the
// writer typed for the NAME, the file or the pointer.
func TestLint_SecretRefsFindingsEchoNothingTyped(t *testing.T) {
	t.Parallel()
	const sentinel = "SENTINEL-4c1d"
	const bare = "SENTINELfile4c1d"
	for _, entry := range []string{
		sentinel,
		"NAME=" + sentinel,
		sentinel + "=secrets/f.sops.yaml#/k",
		"A=secrets/" + bare + ".sops.yaml#/" + bare,
		"A=secrets/" + bare + "/../x.sops.yaml#/k",
		"A=secrets/f.sops.yaml#" + bare,
	} {
		k := tempKB(t)
		writeFile(t, k.Root, "data/ops/refs.md", "---\ntype: Service\ntitle: R\nsecret_refs:\n  - \""+entry+"\"\n---\n# R\n")
		findings, err := Run(k, "", false)
		if err != nil {
			t.Fatal(err)
		}
		got := findingsOf(findings, "secret_ref_broken")
		if len(got) == 0 {
			t.Fatalf("%q: no finding", entry)
		}
		for _, f := range got {
			if strings.Contains(f.Message, sentinel) || strings.Contains(f.Message, bare) {
				t.Errorf("%q: the finding repeats what was typed: %q", entry, f.Message)
			}
		}
	}
}
