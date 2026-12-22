package kb

import (
	"os"
	"path/filepath"
	"testing"
)

// #2936: names are judged as listed, so the answers hold on every file system.
func TestNamesListed(t *testing.T) {
	t.Parallel()
	k := &KB{Root: t.TempDir()}
	for _, f := range []string{
		filepath.Join(k.DataRoot(), "Services", "foo.md"),
		filepath.Join(k.DataRoot(), "ops", "AGENTS.md"),
		filepath.Join(k.Root, "services", "foo.md"),
		filepath.Join(k.Root, "services", "bar.md"),
	} {
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		rel     string
		exact   bool
		variant string
	}{
		{"Services/foo", true, ""},
		{"services/foo", true, ""},
		{"SERVICES/foo", false, "Services/foo"},
		{"Services/bar", false, "services/bar"},
		{"ops/agents", false, ""},
		{"ops/AGENTS", true, ""},
		{"ops/Agents", false, "ops/AGENTS"},
	} {
		if exact, variant := k.Names().Listed(tc.rel); exact != tc.exact || variant != tc.variant {
			t.Errorf("%s: %v %q, want %v %q", tc.rel, exact, variant, tc.exact, tc.variant)
		}
	}
}
