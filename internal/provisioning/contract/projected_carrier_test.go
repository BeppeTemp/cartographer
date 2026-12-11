package contract

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A projected ancestor's instructions are the same bytes whichever KB carries
// them: the client refuses one ancestor reached through two carriers with two
// content hashes ("conflicting signatures"). The cmd tests use a scripted
// server, so this pins the server's rendering where it is built.
func TestProjectedInstructionsIgnoreTheCarrier(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "instructions.md"), []byte("<!-- cartographer: rules: locked -->\nAlways be kind.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	build := func() Artifact {
		m, err := BuildManifest(nil, map[string]string{"kb-root": root}, BuildOptions{Projected: true})
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range m.Artifacts {
			if a.Kind == "instructions" {
				return a
			}
		}
		t.Fatal("no instructions artifact")
		return Artifact{}
	}
	a, b := build(), build()
	if a.ContentHash != b.ContentHash {
		t.Fatalf("hash differs between builds: %s %s", a.ContentHash, b.ContentHash)
	}
	text := string(a.Files[0].Content)
	if strings.Contains(text, "ancestor of the") || strings.Contains(text, "through \"") {
		t.Fatalf("the projected text names a carrier:\n%s", text)
	}
	if !strings.Contains(text, `The "kb-root" KB is an ancestor KB`) {
		t.Fatalf("the projected text: %s", text)
	}
}
