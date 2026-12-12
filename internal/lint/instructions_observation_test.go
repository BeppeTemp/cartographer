package lint

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/kb"
)

func instrBody(n int) string { return "# Rules\n\n" + strings.Repeat("a", n-len("# Rules\n\n")) + "\n" }

func instrItems(t *testing.T, k *kb.KB) []ReviewItem {
	t.Helper()
	var out []ReviewItem
	for _, it := range itemsOf(review(t, k), ReviewObservation) {
		if it.Check == "instructions_binding_on_demand" {
			out = append(out, it)
		}
	}
	return out
}

func instrKB(t *testing.T, content string) *kb.KB {
	t.Helper()
	k := tempKB(t)
	writeFile(t, k.Root, "instructions.md", content)
	return k
}

// AC-rules-on-demand-1
func TestInstructionsOnDemandThreshold(t *testing.T) {
	t.Parallel()
	over := instrBody(1025)
	cases := []struct {
		name, content string
		want          int
	}{
		{"over", over, 1},
		{"at threshold", instrBody(1024), 0},
		{"block full", "<!-- cartographer: block: full -->\n" + over, 0},
		{"rules locked", "<!-- cartographer: rules: locked -->\n" + over, 0},
		{"preamble none alone", "<!-- cartographer: preamble: none -->\n" + over, 1},
		{"directive after prose is text", over + "<!-- cartographer: block: full -->\n", 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := instrItems(t, instrKB(t, c.content))
			if len(got) != c.want {
				t.Fatalf("items = %+v, want %d", got, c.want)
			}
			if c.want == 1 && (got[0].Artifact != "instructions.md" || len(got[0].Concepts) != 0) {
				t.Fatalf("item = %+v", got[0])
			}
		})
	}
}

// AC-rules-on-demand-2: the evidence holds the size and both settings, and the
// answer does not depend on the words of the text.
func TestInstructionsOnDemandEvidenceAndNoKeywords(t *testing.T) {
	t.Parallel()
	got := instrItems(t, instrKB(t, strings.Repeat("a", 2048)))
	if len(got) != 1 {
		t.Fatalf("items = %+v", got)
	}
	for _, want := range []string{"2048 bytes", "<!-- cartographer: block: full -->", "<!-- cartographer: rules: locked -->"} {
		if !strings.Contains(got[0].Evidence, want) {
			t.Errorf("evidence lacks %q: %s", want, got[0].Evidence)
		}
	}
	if n := len(instrItems(t, instrKB(t, strings.Repeat("7", 2048)))); n != 1 {
		t.Fatalf("a body of digits gave %d items, want 1", n)
	}
}

// AC-rules-on-demand-3: the scaffold of kb create is quiet, and neither lint
// nor gate-check findings carry the check.
func TestInstructionsOnDemandScaffoldIsQuiet(t *testing.T) {
	t.Parallel()
	k := tempKB(t)
	data, err := os.ReadFile(filepath.Join(k.Root, "instructions.md"))
	if err != nil {
		t.Fatal(err)
	}
	if len(data) == 0 || len(data) > instructionsOnDemandThreshold {
		t.Fatalf("scaffold is %d bytes, the threshold is %d", len(data), instructionsOnDemandThreshold)
	}
	if got := instrItems(t, k); len(got) != 0 {
		t.Fatalf("the scaffold raised %+v", got)
	}
	over := instrKB(t, instrBody(2000))
	findings, err := Run(over, "", false)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range findings {
		if f.Check == "instructions_binding_on_demand" {
			t.Fatalf("lint returned the observation: %+v", f)
		}
	}
}

func TestInstructionsOnDemandSymlinkIsQuiet(t *testing.T) {
	t.Parallel()
	k := tempKB(t)
	target := filepath.Join(t.TempDir(), "outside.md")
	if err := os.WriteFile(target, []byte(instrBody(2000)), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(k.Root, "instructions.md")
	_ = os.Remove(link)
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if got := instrItems(t, k); len(got) != 0 {
		t.Fatalf("a symlinked file raised %+v", got)
	}
}

// AC-rules-on-demand-4: writing the directive closes the item (page state).
func TestInstructionsOnDemandClosesOnBlockFull(t *testing.T) {
	t.Parallel()
	k := instrKB(t, instrBody(2000))
	if len(instrItems(t, k)) != 1 {
		t.Fatal("no item before the directive")
	}
	writeFile(t, k.Root, "instructions.md", "<!-- cartographer: block: full -->\n"+instrBody(2000))
	if got := instrItems(t, k); len(got) != 0 {
		t.Fatalf("still listed: %+v", got)
	}
}
