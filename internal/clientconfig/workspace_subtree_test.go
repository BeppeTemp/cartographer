package clientconfig

import (
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// subtreeCfg is lineageCfg with stored descendants, keyed by seed KB.
func subtreeCfg(t *testing.T, subtree map[string][]string, derived ...DerivedBinding) *Config {
	t.Helper()
	cfg := lineageCfg(t, map[string][]string{"team-kb": {"core-kb"}}, derived...)
	st := cfg.Derived()
	st.Subtree = subtree
	cfg.SetDerived(st)
	return cfg
}

func resolveSubtree(t *testing.T, cfg *Config, dir string) WorkspaceBinding {
	t.Helper()
	w, bound, err := cfg.ResolveWorkspace("claude", dir)
	if err != nil || !bound {
		t.Fatalf("resolve = %+v %v %v", w, bound, err)
	}
	return w
}

// AC-kb-reach-7: the key is stored with the flag and a rebind without it
// removes it.
func TestSubtreeKeyRoundTripAndRebind(t *testing.T) {
	repo := canonDir(t, t.TempDir(), "repo")
	withFakeRemote(t, nil)
	cfg := subtreeCfg(t, nil)
	if err := cfg.BindWorkspaceWith("claude", repo, []string{"team-kb"}, BindOptions{Subtree: true}); err != nil {
		t.Fatal(err)
	}
	data, err := yaml.Marshal(cfg.Workspaces["claude"][0])
	if err != nil || !strings.Contains(string(data), "subtree: true") {
		t.Fatalf("stored binding = %q %v", data, err)
	}
	var back WorkspaceBinding
	if err := yaml.Unmarshal(data, &back); err != nil || !back.Subtree {
		t.Fatalf("round trip = %+v %v", back, err)
	}
	if err := cfg.BindWorkspaceWith("claude", repo, []string{"team-kb"}, BindOptions{}); err != nil {
		t.Fatal(err)
	}
	data, _ = yaml.Marshal(cfg.Workspaces["claude"][0])
	if strings.Contains(string(data), "subtree") {
		t.Errorf("a rebind without the flag kept the key: %q", data)
	}
}

// AC-kb-reach-8 (overlay half): the stored descendants land in SubtreeKBs and
// never in KBs.
func TestSubtreeOverlayAddsDescendantsOutsideKBs(t *testing.T) {
	repo := canonDir(t, t.TempDir(), "repo")
	withFakeRemote(t, nil)
	cfg := subtreeCfg(t, map[string][]string{"team-kb": {"client-kb", "other-kb"}})
	if err := cfg.BindWorkspaceWith("claude", repo, []string{"team-kb"}, BindOptions{Subtree: true}); err != nil {
		t.Fatal(err)
	}
	w := resolveSubtree(t, cfg, repo)
	if !reflect.DeepEqual(w.SubtreeKBs, []string{"client-kb", "other-kb"}) || !reflect.DeepEqual(w.KBs, []string{"team-kb", "core-kb"}) {
		t.Errorf("SubtreeKBs = %v, KBs = %v", w.SubtreeKBs, w.KBs)
	}
	if got := cfg.SubtreeSeeds(w, "client-kb"); !reflect.DeepEqual(got, []string{"team-kb"}) {
		t.Errorf("seeds = %v", got)
	}
	// Without the opt-in nothing is added.
	if err := cfg.BindWorkspaceWith("claude", repo, []string{"team-kb"}, BindOptions{}); err != nil {
		t.Fatal(err)
	}
	if w := resolveSubtree(t, cfg, repo); len(w.SubtreeKBs) != 0 {
		t.Errorf("no opt-in, SubtreeKBs = %v", w.SubtreeKBs)
	}
}

// AC-kb-reach-9: a hand-bound or lineage KB keeps its status, an excluded one
// is absent.
func TestSubtreeOverlayStatusAndExclude(t *testing.T) {
	repo := canonDir(t, t.TempDir(), "repo")
	withFakeRemote(t, nil)
	cfg := subtreeCfg(t, map[string][]string{"team-kb": {"client-kb", "bound-kb", "core-kb", "drop-kb"}})
	if err := cfg.BindWorkspaceWith("claude", repo, []string{"team-kb", "bound-kb"}, BindOptions{Subtree: true, Exclude: []string{"drop-kb"}}); err != nil {
		t.Fatal(err)
	}
	w := resolveSubtree(t, cfg, repo)
	if !reflect.DeepEqual(w.SubtreeKBs, []string{"client-kb"}) {
		t.Errorf("SubtreeKBs = %v, want only client-kb", w.SubtreeKBs)
	}
	if !reflect.DeepEqual(w.OwnKBs(), []string{"team-kb", "bound-kb"}) {
		t.Errorf("own KBs = %v", w.OwnKBs())
	}
	if m := cfg.ExcludeMatches("claude", w); !reflect.DeepEqual(m, []bool{true}) {
		t.Errorf("an exclude of a stored subtree KB reads as unmatched: %v", m)
	}
}

// AC-kb-reach-10 (derived half): a derived binding gets no subtree KB.
func TestSubtreeNotForDerivedBinding(t *testing.T) {
	repo := canonDir(t, t.TempDir(), "repo")
	withFakeRemote(t, map[string]string{repo: "example.com/owner/repo"})
	cfg := subtreeCfg(t, map[string][]string{"team-kb": {"client-kb"}}, DerivedBinding{Path: repo, Remote: "example.com/owner/repo", KBs: []string{"team-kb"}})
	w := resolveSubtree(t, cfg, repo)
	if !w.Derived || len(w.SubtreeKBs) != 0 {
		t.Errorf("derived binding = %+v", w)
	}
}

// The stored subtree is cleaned on load and `subtree` is a valid last-change
// via.
func TestLoadDerivedCleansSubtree(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	dir := t.TempDir()
	good := &DerivedChange{At: "2026-01-02T03:04:05Z", Added: []DerivedChangeItem{{KB: "client-kb", Path: "/r", Via: "subtree", From: "team-kb"}}}
	s := DerivedState{
		Subtree: map[string][]string{
			"team-kb": {"client-kb", "", "bad\x1bname", "team-kb", "client-kb", "other-kb"},
			" bad":    {"client-kb"},
		},
		LastChange: good,
	}
	if err := SaveDerived(dir, s); err != nil {
		t.Fatal(err)
	}
	got := LoadDerived(dir)
	if !reflect.DeepEqual(got.Subtree["team-kb"], []string{"client-kb", "other-kb"}) || len(got.Subtree) != 1 {
		t.Errorf("subtree = %+v", got.Subtree)
	}
	if got.LastChange == nil {
		t.Error("a last_change with via subtree was dropped")
	}
}

// A rename or an unmount rewrites the stored subtree, leaving no dead name.
func TestRenameDerivedKBRewritesSubtree(t *testing.T) {
	cfg := subtreeCfg(t, map[string][]string{"team-kb": {"client-kb", "other-kb"}, "kb-b": {"client-kb"}})
	if !cfg.RenameDerivedKB("client-kb", "kb-z") {
		t.Fatal("rename reported no change")
	}
	if st := cfg.Derived().Subtree; !reflect.DeepEqual(st["team-kb"], []string{"kb-z", "other-kb"}) || !reflect.DeepEqual(st["kb-b"], []string{"kb-z"}) {
		t.Errorf("after rename: %+v", st)
	}
	if !cfg.RenameDerivedKB("team-kb", "") {
		t.Fatal("remove reported no change")
	}
	if _, ok := cfg.Derived().Subtree["team-kb"]; ok {
		t.Errorf("the removed seed kept its subtree: %+v", cfg.Derived().Subtree)
	}
}
