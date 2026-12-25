package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
)

// subtreeHome is lineageHome with the stored descendants `client-kb -> sub-kb`.
func subtreeHome(t *testing.T) (home, ws string) {
	t.Helper()
	home, ws = lineageHome(t)
	cfg, err := clientconfig.Load(home)
	if err != nil {
		t.Fatal(err)
	}
	cfg.KnownKBs = []string{"client-kb", "core-kb", "sub-kb"}
	if err := clientconfig.Save(home, cfg); err != nil {
		t.Fatal(err)
	}
	state := clientconfig.LoadDerived(home)
	state.Subtree = map[string][]string{"client-kb": {"sub-kb"}}
	if err := clientconfig.SaveDerived(home, state); err != nil {
		t.Fatal(err)
	}
	return home, ws
}

// AC-kb-reach-7: --subtree stores the key, a rebind without it removes it, and
// the printed rebind command repeats it.
func TestWorkspaceBindSubtreeFlag(t *testing.T) {
	home, ws := subtreeHome(t)
	var code int
	out := withStdout(t, func() { code = cmdWorkspaceBind([]string{"codex", ws, "--kb", "client-kb", "--subtree"}) })
	if code != 0 {
		t.Fatalf("code = %d", code)
	}
	_, w := loadBinding(t, home, ws)
	if !w.Subtree || !slices.Equal(w.SubtreeKBs, []string{"sub-kb"}) {
		t.Fatalf("binding = %+v", w)
	}
	if !strings.Contains(out, "(and 1 KBs by subtree, read-only: sub-kb)") {
		t.Errorf("bind line = %q", out)
	}
	if cmd := bindCommand("codex", w.Path, w); !strings.HasSuffix(cmd, "--kb client-kb --subtree") {
		t.Errorf("printed rebind = %q", cmd)
	}
	withStdout(t, func() { cmdWorkspaceBind([]string{"codex", ws, "--kb", "client-kb"}) })
	if _, w := loadBinding(t, home, ws); w.Subtree || len(w.SubtreeKBs) != 0 {
		t.Errorf("a rebind without the flag kept the subtree: %+v", w)
	}
}

func TestWorkspaceBindSubtreeWithNoKBIsAUsageError(t *testing.T) {
	_, ws := subtreeHome(t)
	var code int
	errOut := withStderr(t, func() { code = cmdWorkspaceBind([]string{"codex", ws, "--no-kb", "--subtree"}) })
	if code != 2 || !strings.Contains(errOut, "--subtree needs --kb") {
		t.Errorf("code=%d err=%q", code, errOut)
	}
}

// AC-kb-reach-8: the bridge scope names the descendant, and no projection
// carries it in KBs (so no artifact and no instruction).
func TestSubtreeKBReachesNoProjection(t *testing.T) {
	home, ws := subtreeHome(t)
	withStdout(t, func() { cmdWorkspaceBind([]string{"codex", ws, "--kb", "client-kb", "--subtree"}) })
	cfg, w := loadBinding(t, home, ws)
	ps, err := projectionsFor(cfg, "codex", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	seen := false
	for _, p := range ps {
		if slices.Contains(p.KBs, "sub-kb") || slices.Contains(p.DeclaredTradeKBs, "sub-kb") || slices.Contains(p.OverrideKBs, "sub-kb") {
			t.Errorf("projection %+v carries the subtree KB", p)
		}
		if p.Workspace == w.Path {
			seen = true
		}
	}
	if !seen {
		t.Fatal("setup: the folder has no projection")
	}
	if got := renderWorkspaceResolve(cfg, w.Path, []string{"codex"}); !strings.Contains(got, "sub-kb read-only (subtree") {
		t.Errorf("resolve does not name the subtree KB:\n%s", got)
	}
	if got := subtreeLabel(cfg, w); got != "  + sub-kb (subtree of client-kb)" {
		t.Errorf("list label = %q", got)
	}
}

// A binding with both options prints a rebind that repeats both and the subtree.
func TestBindCommandRepeatsNoLineageExcludeAndSubtree(t *testing.T) {
	w := clientconfig.WorkspaceBinding{Path: "p", KBs: []string{"client-kb"}, NoLineage: true, Exclude: []string{"team-kb"}, Subtree: true, Instructions: "local"}
	cmd := bindCommand("codex", "p", w)
	if !strings.HasSuffix(cmd, "--kb client-kb --no-lineage --exclude team-kb --subtree") {
		t.Errorf("rebind = %q", cmd)
	}
}
