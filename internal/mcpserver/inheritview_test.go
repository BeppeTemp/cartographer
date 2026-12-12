package mcpserver

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/kb"
)

// chainFor reads the caller's readability from its principal, and the admin eye
// sees every KB as full.
func TestChainForFollowsThePrincipal(t *testing.T) {
	t.Parallel()
	f := newRelFixture(t, []string{"kb-self", "kb-b", "kb-a"}, map[string][][2]string{
		"kb-self": {{"kb-b", "kb-b"}},
		"kb-b":    {{"kb-a", "kb-a"}},
	})
	a := f.byName["kb-a"]
	if err := os.WriteFile(filepath.Join(a.Root, kb.SettingsFile), []byte("descent: projected\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	relGit(t, a, "add", kb.SettingsFile)
	relGit(t, a, "commit", "-q", "-m", "descent")
	relGit(t, a, "update-ref", "refs/remotes/origin/main", "HEAD")
	rereadRelations(t, a)

	modes := func(c kb.Chain) map[string]kb.Mode {
		out := map[string]kb.Mode{}
		for _, e := range c.Ancestors {
			out[e.Name] = e.Mode
		}
		return out
	}
	c, err := chainFor(readsOnly("kb-self", "kb-b"), f.byName["kb-self"])
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]kb.Mode{"kb-b": kb.ModeFull, "kb-a": kb.ModeProjected}; !reflect.DeepEqual(modes(c), want) {
		t.Fatalf("reader of the child: %v", modes(c))
	}
	adm, err := adminChainFor(f.byName["kb-self"])
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]kb.Mode{"kb-b": kb.ModeFull, "kb-a": kb.ModeFull}; !reflect.DeepEqual(modes(adm), want) {
		t.Fatalf("admin eye: %v", modes(adm))
	}
}
