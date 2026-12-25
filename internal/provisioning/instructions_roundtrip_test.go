package provisioning

import (
	"os"
	"path/filepath"
	"testing"
)

// Writing the block and removing it gives the file back. The append trims the
// trailing newlines, so a file that ended with none or with two cannot be told
// from one that ended with one: all three come back ending with one.
func TestInstructionsBlockRoundTrip(t *testing.T) {
	for _, before := range []string{"# c\nteam", "# c\nteam\n", "# c\nteam\n\n"} {
		dir := t.TempDir()
		path := filepath.Join(dir, "CLAUDE.md")
		if err := os.WriteFile(path, []byte(before), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := writeInstructionsBlock(dir, path, "body"); err != nil {
			t.Fatal(err)
		}
		if err := removeInstructionsBlock(dir, path); err != nil {
			t.Fatal(err)
		}
		if got, err := os.ReadFile(path); err != nil || string(got) != "# c\nteam\n" {
			t.Errorf("%q came back as %q (%v)", before, got, err)
		}
	}
}
