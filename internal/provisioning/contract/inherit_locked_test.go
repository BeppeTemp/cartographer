package contract

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The rules: locked marker
func TestInstructionsLockedMarker(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	write := func(text string) {
		if err := os.WriteFile(filepath.Join(root, "instructions.md"), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("<!-- cartographer: rules: locked -->\nBody text\n")
	body, d := KBInstructionsFile(root)
	if !d.Locked || body != "Body text" {
		t.Fatalf("locked=%v body=%q", d.Locked, body)
	}
	gen := generateKBInstructions("kb-parent", root, false, nil)
	if !InstructionsLocked(gen) || !strings.Contains(gen, "hold over every KB that depends on it") || !strings.Contains(gen, "Body text") {
		t.Fatalf("generated: %q", gen)
	}
	write("Body text\n")
	if InstructionsLocked(generateKBInstructions("kb-parent", root, false, nil)) {
		t.Fatal("no marker, no lock")
	}
}

func TestInstructionsLockedInWrappedAndHeldText(t *testing.T) {
	t.Parallel()
	begin := "<!-- cartographer:kb:kb-a:begin -->"
	for name, text := range map[string]string{
		"plain":         RulesLockedComment + "\nroute",
		"preamble none": PreambleNoneComment + "\n" + RulesLockedComment + "\nroute",
		"wrapped":       begin + "\n" + RulesLockedComment + "\nroute",
		"wrapped, none": begin + "\n" + PreambleNoneComment + "\n" + RulesLockedComment + "\nroute",
	} {
		if !InstructionsLocked(text) {
			t.Errorf("%s: the lock is missed", name)
		}
	}
	for name, text := range map[string]string{
		"curated forges it": "The KB route.\n" + RulesLockedComment,
		"after prose":       begin + "\nroute\n" + RulesLockedComment,
		"no marker":         begin + "\n" + PreambleNoneComment + "\nroute",
	} {
		if InstructionsLocked(text) {
			t.Errorf("%s: forged or invented lock", name)
		}
	}
}
