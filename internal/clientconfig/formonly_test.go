package clientconfig

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/settingschema"
)

// The old form of a key whose value moves to another key, against what Save
// itself would write for it.
func TestSameSettings_RetiredKeysThatMove(t *testing.T) {
	for _, old := range []string{
		"server:\n  url: https://example.com/mcp\ntoken_env: FOO\n",
		"server:\n  url: https://example.com/mcp\nupdate:\n  check: false\n",
		"server:\n  url: https://example.com/mcp\nupdate:\n  check: true\n",
		"server:\n  url: https://example.com/mcp\nupdate:\n  policy: auto-patch\n",
		"server:\n  url: https://example.com/mcp\nupdate_check: true\n",
		"server:\n  url: https://example.com/mcp\nsearch_roots: [" + strings.Join(DefaultSearchRoots, ", ") + "]\n",
		"server:\n  url: http://localhost:39273\n",
		"servers:\n  - {name: one, url: \"http://localhost:39273\"}\n",
	} {
		dir := t.TempDir()
		if err := os.WriteFile(Path(dir), []byte(old), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		doc, err := yamlDocument(dir, cfg)
		if err != nil {
			t.Fatal(err)
		}
		next, err := settingschema.Encode(doc)
		if err != nil {
			t.Fatal(err)
		}
		if !sameSettings(dir, next) {
			t.Errorf("a change of form only is read as a change of settings:\n%s---\n%s", old, next)
		}
	}
	dir := t.TempDir()
	if err := os.WriteFile(Path(dir), []byte("update:\n  check: false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if sameSettings(dir, []byte("{}\n")) {
		t.Error("a lost update check opt-out reads as the same settings")
	}
}

// Revoking the last approval with no machine file writes none: the YAML that
// could not be rewritten would still grant it.
func TestStillReadFromYAML(t *testing.T) {
	dir := t.TempDir()
	old := []byte("mcp_approvals:\n  work-kb:\n    tool: {hash: abc}\n")
	if !stillReadFromYAML(dir, old) {
		t.Error("approvals with no machine file: want true")
	}
	if err := os.WriteFile(MachinePath(dir), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if stillReadFromYAML(dir, old) {
		t.Error("the machine file holds the approvals: want false")
	}
}

// A server renamed by hand in a file that cannot be rewritten: a change of form
// only still moves its token file, since the state forgets the old name.
func TestSave_FormOnlyFailureStillMovesTokenFiles(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a folder the test cannot write")
	}
	dir, locked := t.TempDir(), t.TempDir()
	target := filepath.Join(locked, "client.yaml")
	if err := os.Symlink(target, Path(dir)); err != nil {
		t.Fatal(err)
	}
	write := func(second string) {
		list := "servers:\n" +
			"  - {name: one, url: \"https://one.example.com/mcp\"}\n" +
			"  - {name: " + second + ", url: \"https://two.example.com/mcp\", auth: true}\n"
		if err := os.WriteFile(target, []byte(list), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("two")
	cfg, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	// The state file records the server names.
	cfg.KnownKBs = []string{"kb-a"}
	if err := writeState(dir, cfg); err != nil {
		t.Fatal(err)
	}
	if err := WriteServerToken(dir, "two", "second-token"); err != nil {
		t.Fatal(err)
	}
	write("three")
	if err := os.Chmod(locked, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
	if cfg, err = Load(dir); err != nil {
		t.Fatal(err)
	}
	var unwritable *UnwritableError
	if err := Save(dir, cfg); !errors.As(err, &unwritable) || !unwritable.FormOnly {
		t.Fatalf("Save = %v, want a change of form only", err)
	}
	if got, err := ReadServerToken(dir, "three"); err != nil || got != "second-token" {
		t.Errorf("token of the renamed server = %q, %v", got, err)
	}
}
