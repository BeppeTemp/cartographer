package clientconfig

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
)

// workspaceCfg is a configuration with claude in workspace scope and the given
// derived bindings.
func workspaceCfg(t *testing.T, derived ...DerivedBinding) *Config {
	t.Helper()
	cfg := &Config{}
	if err := cfg.SetWorkspaceScope("claude", ScopeWorkspace); err != nil {
		t.Fatal(err)
	}
	cfg.SetDerived(DerivedState{Bindings: map[string][]DerivedBinding{"claude": derived}})
	cfg.AcceptAllPending()
	return cfg
}

func canonDir(t *testing.T, parts ...string) string {
	t.Helper()
	dir := filepath.Join(parts...)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	c, err := CanonicalWorkspacePath(dir)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestDeriveBindings_MergesByPathAndGuardsByRemote(t *testing.T) {
	root := t.TempDir()
	shared := canonDir(t, root, "shared")
	other := canonDir(t, root, "other")
	moved := canonDir(t, root, "moved")
	withFakeRemote(t, map[string]string{
		shared: "example.com/owner/shared",
		other:  "example.com/owner/other",
		moved:  "example.com/owner/somewhere-else",
	})
	paths := map[string]string{"a-key": shared, "b-key": shared, "other": other, "moved": moved, "gone": filepath.Join(root, "nowhere")}
	got, bad := DeriveBindings([]DeclaredRepo{
		{KB: "kb-a", Key: "a-key", Remote: "example.com/owner/shared"},
		{KB: "kb-b", Key: "b-key", Remote: "example.com/owner/shared"},
		{KB: "kb-a", Key: "other", Remote: "example.com:22/Owner/other"},
		{KB: "kb-a", Key: "moved", Remote: "example.com/owner/moved"},
		{KB: "kb-a", Key: "gone", Remote: "example.com/owner/gone"},
	}, func(d DeclaredRepo) (string, error) { return paths[d.Key], nil })

	if len(got) != 2 {
		t.Fatalf("bindings = %+v, want shared (two KBs) and other", got)
	}
	var union DerivedBinding
	for _, b := range got {
		if b.Path == shared {
			union = b
		}
	}
	if !reflect.DeepEqual(union.KBs, []string{"kb-a", "kb-b"}) || len(union.Sources) != 2 {
		t.Errorf("one repository declared by two KBs binds to both: %+v", union)
	}
	if union.Remote != "example.com/owner/shared" {
		t.Errorf("the guard is the remote found at the path, got %q", union.Remote)
	}
	if len(bad) != 2 {
		t.Fatalf("unresolved = %+v, want the moved clone and the missing one", bad)
	}
}

func TestDeriveBindings_ResolverErrorLeavesItUnbound(t *testing.T) {
	got, bad := DeriveBindings([]DeclaredRepo{{KB: "kb-a", Key: "x", Remote: "example.com/o/x"}},
		func(DeclaredRepo) (string, error) { return "", errors.New("no clone") })
	if len(got) != 0 || len(bad) != 1 || bad[0].Reason != "declared, no local clone" {
		t.Errorf("got %+v / %+v", got, bad)
	}
}

func TestWorkspaceBindings_DerivedOnlyInWorkspaceScope(t *testing.T) {
	root := t.TempDir()
	repo := canonDir(t, root, "repo")
	d := DerivedBinding{Path: repo, KBs: []string{"kb-a"}, Sources: []DerivedSource{{KB: "kb-a", Key: "r"}}}

	cfg := workspaceCfg(t, d)
	got := cfg.WorkspaceBindings("claude")
	if len(got) != 1 || !got[0].Derived || got[0].Sources[0] != "kb-a" {
		t.Fatalf("bindings = %+v", got)
	}
	if !cfg.UsesBridge("claude", "/routed") {
		t.Error("a provider whose only bindings are derived uses the bridge")
	}

	// A provider in provider scope is unchanged: no existing installation moves.
	cfg.SetDerived(DerivedState{Bindings: map[string][]DerivedBinding{"codex": {d}}})
	if n := len(cfg.WorkspaceBindings("codex")); n != 0 {
		t.Errorf("a provider-scope provider got %d derived bindings", n)
	}
	if cfg.UsesBridge("codex", "/routed") {
		t.Error("a provider-scope provider must not switch to the bridge")
	}
}

func TestWorkspaceBindings_ExplicitReplacesDerivedOnItsPath(t *testing.T) {
	root := t.TempDir()
	repo := canonDir(t, root, "repo")
	withFakeRemote(t, nil)
	cfg := workspaceCfg(t, DerivedBinding{Path: repo, KBs: []string{"kb-a"}})
	// `--no-kb` is the local opt-out: it replaces the derived binding entirely.
	if err := cfg.BindWorkspace("claude", repo, nil); err != nil {
		t.Fatal(err)
	}
	got := cfg.WorkspaceBindings("claude")
	if len(got) != 1 || got[0].Derived || len(got[0].KBs) != 0 {
		t.Fatalf("bindings = %+v, want the explicit no-KB binding alone", got)
	}
	w, bound, err := cfg.ResolveWorkspace("claude", repo)
	if err != nil || !bound || len(w.KBs) != 0 {
		t.Errorf("resolve = %+v %v %v", w, bound, err)
	}
}

func TestResolveWorkspace_DeepestWinsAcrossExplicitAndDerived(t *testing.T) {
	root := t.TempDir()
	outer := canonDir(t, root, "folder")
	inner := canonDir(t, root, "folder", "repo")
	withFakeRemote(t, map[string]string{inner: "example.com/owner/repo"})
	cfg := workspaceCfg(t, DerivedBinding{Path: inner, Remote: "example.com/owner/repo", KBs: []string{"kb-a"}})
	if err := cfg.BindWorkspace("claude", outer, []string{"kb-b"}); err != nil {
		t.Fatal(err)
	}
	w, bound, err := cfg.ResolveWorkspace("claude", inner)
	if err != nil || !bound || !w.Derived || w.KBs[0] != "kb-a" {
		t.Fatalf("a declared repository inside a bound folder gets its own set: %+v %v %v", w, bound, err)
	}
	w, _, _ = cfg.ResolveWorkspace("claude", outer)
	if w.Derived || w.KBs[0] != "kb-b" {
		t.Errorf("the folder keeps its explicit binding: %+v", w)
	}
}

func TestResolveWorkspace_DerivedKeepsTheRemoteGuard(t *testing.T) {
	root := t.TempDir()
	repo := canonDir(t, root, "repo")
	withFakeRemote(t, map[string]string{repo: "example.com/owner/someone-else"})
	cfg := workspaceCfg(t, DerivedBinding{Path: repo, Remote: "example.com/owner/repo", KBs: []string{"kb-a"}})
	if _, _, err := cfg.ResolveWorkspace("claude", repo); err == nil {
		t.Error("a clone whose remote changed since it was derived must be refused")
	}
}

func TestDerivedState_RoundTripIsPerConfigDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	dir := t.TempDir()
	s := DerivedState{Bindings: map[string][]DerivedBinding{"claude": {{Path: "/r", KBs: []string{"kb-a"}}}}}
	if err := SaveDerived(dir, s); err != nil {
		t.Fatal(err)
	}
	if got := LoadDerived(dir); len(got.Bindings["claude"]) != 1 {
		t.Errorf("round trip lost the bindings: %+v", got)
	}
	// Derived for another configuration directory is not this one's.
	if got := LoadDerived(t.TempDir()); len(got.Bindings) != 0 {
		t.Errorf("a foreign config dir read %+v", got)
	}
}

// paths.yaml is unsigned KB content: the declared remote, matched by the
// clone's origin, is what makes binding a clone safe.
func TestDeriveBindings_RemoteIsRequiredAndMustMatch(t *testing.T) {
	root := t.TempDir()
	repo := canonDir(t, root, "repo")
	noOrigin := canonDir(t, root, "no-origin")
	withFakeRemote(t, map[string]string{repo: "example.com/owner/repo"})
	paths := map[string]string{"no-remote": repo, "no-origin": noOrigin}
	got, bad := DeriveBindings([]DeclaredRepo{
		{KB: "kb-a", Key: "no-remote"},
		{KB: "kb-a", Key: "no-origin", Remote: "example.com/owner/repo"},
	}, func(d DeclaredRepo) (string, error) { return paths[d.Key], nil })
	if len(got) != 0 || len(bad) != 2 {
		t.Fatalf("bound %+v, unresolved %+v: want both left unbound", got, bad)
	}
	if bad[0].Reason != "declared without a remote: not bound (the remote is the guard)" {
		t.Errorf("reason = %q", bad[0].Reason)
	}
}

func TestRenameDerivedKB(t *testing.T) {
	cfg := workspaceCfg(t,
		DerivedBinding{Path: "/a", KBs: []string{"kb-a"}, Sources: []DerivedSource{{KB: "kb-a", Key: "r"}}},
		DerivedBinding{Path: "/b", KBs: []string{"kb-a", "kb-b"}, Sources: []DerivedSource{{KB: "kb-a", Key: "r"}, {KB: "kb-b", Key: "r"}}})
	cfg.derived.Unresolved = map[string][]DerivedUnresolved{"claude": {{KB: "kb-a", Key: "x"}}}

	if !cfg.RenameDerivedKB("kb-a", "kb-z") {
		t.Fatal("rename reported no change")
	}
	got := cfg.derived.Bindings["claude"]
	if got[0].KBs[0] != "kb-z" || got[0].Sources[0].KB != "kb-z" || got[1].KBs[0] != "kb-z" || cfg.derived.Unresolved["claude"][0].KB != "kb-z" {
		t.Errorf("rename incomplete: %+v %+v", got, cfg.derived.Unresolved)
	}

	cfg.RenameDerivedKB("kb-z", "")
	got = cfg.derived.Bindings["claude"]
	if len(got) != 1 || got[0].Path != "/b" || len(got[0].KBs) != 1 || got[0].KBs[0] != "kb-b" || len(got[0].Sources) != 1 {
		t.Errorf("removal must drop the KB, and a binding left with none: %+v", got)
	}
	if len(cfg.derived.Unresolved) != 0 {
		t.Errorf("unresolved kept: %+v", cfg.derived.Unresolved)
	}
}

// #1268: a dry run asks whether the file would change, and writes nothing.
func TestDerivedWouldChange_NamesCreateAndUpdateOnly(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	dir := t.TempDir()
	s := DerivedState{Bindings: map[string][]DerivedBinding{"claude": {{Path: "/r", KBs: []string{"kb-a"}}}}}

	path, changed, err := DerivedWouldChange(dir, s)
	if err != nil || !changed {
		t.Fatalf("fresh: changed=%v err=%v, want a creation", changed, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("the preview wrote the file")
	}
	if err := SaveDerived(dir, s); err != nil {
		t.Fatal(err)
	}
	if _, changed, _ := DerivedWouldChange(dir, s); changed {
		t.Error("identical state reported as a change")
	}
	s.Bindings["claude"][0].KBs = []string{"kb-b"}
	if _, changed, _ := DerivedWouldChange(dir, s); !changed {
		t.Error("a different state was not reported")
	}
}

func TestSaveWouldRewrite_OnlyWhenBytesChange(t *testing.T) {
	dir := t.TempDir()
	cfg := &Config{ServerURL: "http://localhost:8080/mcp", ServerName: "wiki"}
	if changed, err := SaveWouldRewrite(dir, cfg); err != nil || !changed {
		t.Fatalf("no file yet: changed=%v err=%v", changed, err)
	}
	if _, err := os.Stat(Path(dir)); !os.IsNotExist(err) {
		t.Fatal("the preview wrote the file")
	}
	if err := Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	if changed, err := SaveWouldRewrite(dir, cfg); err != nil || changed {
		t.Errorf("after Save: changed=%v err=%v, want none", changed, err)
	}
	cfg.ServerName = "other"
	if changed, _ := SaveWouldRewrite(dir, cfg); !changed {
		t.Error("a changed setting was not reported")
	}
}

func TestRemoveSigningKeys(t *testing.T) {
	c := &Config{SigningKeys: map[string][]string{"kb-a": {"k"}}}
	if c.RemoveSigningKeys("kb-b") {
		t.Error("an unpinned KB reported as removed")
	}
	if !c.RemoveSigningKeys("kb-a") || len(c.SigningKeys) != 0 {
		t.Errorf("kb-a not removed: %v", c.SigningKeys)
	}
}

// AC-lineage-6: stored lineage is cleaned on load: the name rules and the cap
// apply (never the mounted test), and a malformed last_change is dropped.
func TestLoadDerivedCleansLineage(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	dir := t.TempDir()
	long := make([]string, 0, 80)
	for i := 0; i < 80; i++ {
		long = append(long, fmt.Sprintf("kb-%d", i))
	}
	good := &DerivedChange{At: "2026-01-02T03:04:05Z", Added: []DerivedChangeItem{{KB: "core-kb", Path: "/r", Via: "lineage", From: "client-kb"}}}
	s := DerivedState{
		Lineage: map[string]DerivedLineage{
			"client-kb": {
				Closure:    []string{"core-kb", "", " pad", "bad\x1bname", "client-kb", "core-kb", "not-mounted-kb"},
				Unresolved: []LineageUnresolved{{Name: "gone-kb", Reason: "not_mounted"}, {Name: "bad\nname", Reason: "cycle"}, {Name: "gone-kb", Reason: "cycle"}, {Name: "evil-kb", Reason: "x\x1b[0m"}},
			},
			"big-kb": {Closure: long},
			" bad":   {Closure: []string{"core-kb"}},
		},
		LastChange: good,
	}
	if err := SaveDerived(dir, s); err != nil {
		t.Fatal(err)
	}
	got := LoadDerived(dir)
	if c := got.Lineage["client-kb"]; !reflect.DeepEqual(c.Closure, []string{"core-kb", "not-mounted-kb"}) ||
		!reflect.DeepEqual(c.Unresolved, []LineageUnresolved{{Name: "gone-kb", Reason: "not_mounted"}}) {
		t.Errorf("client-kb = %+v", c)
	}
	if n := len(got.Lineage["big-kb"].Closure); n != MaxLineageClosure {
		t.Errorf("closure length = %d, want %d", n, MaxLineageClosure)
	}
	if _, ok := got.Lineage[" bad"]; ok {
		t.Error("an entry with an invalid seed name was kept")
	}
	if got.LastChange == nil || len(got.LastChange.Added) != 1 {
		t.Errorf("a well formed last_change was dropped: %+v", got.LastChange)
	}
	for _, bad := range []*DerivedChange{
		{At: "yesterday"},
		{At: good.At, Added: []DerivedChangeItem{{KB: "", Via: "lineage"}}},
		{At: good.At, Added: []DerivedChangeItem{{KB: "core-kb", Via: "magic"}}},
	} {
		s.LastChange = bad
		if err := SaveDerived(dir, s); err != nil {
			t.Fatal(err)
		}
		if got := LoadDerived(dir); got.LastChange != nil {
			t.Errorf("malformed last_change %+v kept", bad)
		}
	}
}

func TestRenameDerivedKBRewritesLineage(t *testing.T) {
	cfg := lineageCfg(t, nil)
	st := cfg.Derived()
	st.Lineage = map[string]DerivedLineage{
		"kb-a": {Closure: []string{"core-kb"}, Unresolved: []LineageUnresolved{{Name: "core-kb", Reason: "cycle"}}},
		"kb-b": {Closure: []string{"kb-a", "core-kb"}},
	}
	cfg.SetDerived(st)
	if !cfg.RenameDerivedKB("kb-a", "kb-z") {
		t.Fatal("rename reported no change")
	}
	l := cfg.Derived().Lineage
	if _, ok := l["kb-a"]; ok || !reflect.DeepEqual(l["kb-z"].Closure, []string{"core-kb"}) || !reflect.DeepEqual(l["kb-b"].Closure, []string{"kb-z", "core-kb"}) {
		t.Errorf("after rename: %+v", l)
	}
	if !cfg.RenameDerivedKB("core-kb", "") {
		t.Fatal("remove reported no change")
	}
	l = cfg.Derived().Lineage
	if len(l["kb-z"].Closure) != 0 || len(l["kb-z"].Unresolved) != 0 || !reflect.DeepEqual(l["kb-b"].Closure, []string{"kb-z"}) {
		t.Errorf("after remove: %+v", l)
	}
}

// With several servers paths are cleaned: an explicit binding typed uncleanly
// still replaces the derived one, never leaves two bindings on one path.
func TestWorkspaceBindings_UncleanExplicitPathReplacesDerived(t *testing.T) {
	repo := canonDir(t, t.TempDir(), "repo")
	withFakeRemote(t, nil)
	cfg := workspaceCfg(t, DerivedBinding{Path: repo, KBs: []string{"kb-a"}})
	cfg.Servers = []Server{{Name: "s1"}, {Name: "s2"}}
	cfg.Workspaces = map[string][]WorkspaceBinding{"claude": {{Path: repo + string(filepath.Separator)}}}
	got := cfg.WorkspaceBindings("claude")
	if len(got) != 1 || got[0].Derived || got[0].Path != repo || len(got[0].KBs) != 0 {
		t.Fatalf("bindings = %+v, want the explicit no-KB binding alone", got)
	}
}

// With several servers a folder has one binding per clean path, with the KBs of
// every explicit one there, and the derived one there is not awaiting consent.
func TestWorkspaceBindings_UncleanExplicitDuplicates(t *testing.T) {
	repo := canonDir(t, t.TempDir(), "repo")
	withFakeRemote(t, nil)
	cfg := workspaceCfg(t, DerivedBinding{Path: repo, KBs: []string{"kb-a"}})
	cfg.Servers = []Server{{Name: "s1"}, {Name: "s2"}}
	cfg.Workspaces = map[string][]WorkspaceBinding{"claude": {
		{Path: repo + string(filepath.Separator), KBs: []string{"kb-b"}},
		{Path: repo, KBs: []string{"kb-c"}},
	}}
	got := cfg.WorkspaceBindings("claude")
	if len(got) != 1 || !slices.Equal(got[0].KBs, []string{"kb-b", "kb-c"}) {
		t.Fatalf("bindings = %+v, want one binding with the KBs of both", got)
	}
	if w := cfg.Workspaces["claude"]; len(w) != 2 || w[0].Path != repo+string(filepath.Separator) {
		t.Fatalf("stored bindings = %+v, want them as typed", w)
	}
	// Another repo, never accepted: not pending under the explicit binding.
	other := canonDir(t, t.TempDir(), "other")
	cfg.SetDerived(DerivedState{Bindings: map[string][]DerivedBinding{"claude": {{Path: other, KBs: []string{"kb-a"}}}}})
	cfg.Workspaces["claude"] = []WorkspaceBinding{{Path: other + string(filepath.Separator)}}
	if p := cfg.PendingDerived(); len(p) != 0 {
		t.Fatalf("pending = %+v, want none under an explicit binding", p)
	}
}

// A server that hands down a KB qualifies the closure of another server's KB:
// the consent, recorded under the bare name, still covers it.
func TestWorkspaceBindings_ConsentFollowsQualifiedAncestor(t *testing.T) {
	repo := canonDir(t, t.TempDir(), "repo")
	const remote = "example.com/owner/repo"
	withFakeRemote(t, map[string]string{repo: remote})
	cfg := workspaceCfg(t)
	cfg.SetDerived(DerivedState{
		Bindings: map[string][]DerivedBinding{"claude": {{Path: repo, Remote: remote, KBs: []string{"notes"}}}},
		Lineage:  map[string]DerivedLineage{"notes": {Closure: []string{"base"}}},
	})
	cfg.AcceptAllPending()

	cfg.Servers = []Server{{Name: "s1"}, {Name: "s2"}}
	cfg.ServerName = "s1"
	cfg.KnownKBs = []string{"notes", "base"}
	cfg.caches = map[string]serverState{"s2": {Ancestors: []string{"base"}}}
	cfg.MergeServers(nil, []string{"notes", "s1/base"}, nil)

	got := cfg.WorkspaceBindings("claude")
	if len(got) != 1 || !slices.Equal(got[0].KBs, []string{"notes", "s1/base"}) {
		t.Fatalf("bindings = %+v, want notes and s1/base", got)
	}
	if p := cfg.PendingDerived(); len(p) != 0 {
		t.Fatalf("pending = %+v, want none: base was accepted", p)
	}
}

// A server that hands down an ancestor named like another server's declaring KB
// qualifies it: the consent, recorded under the bare name, still covers it.
func TestWorkspaceBindings_ConsentFollowsQualifiedDeclaringKB(t *testing.T) {
	repo := canonDir(t, t.TempDir(), "repo")
	const remote = "example.com/owner/repo"
	withFakeRemote(t, map[string]string{repo: remote})
	cfg := workspaceCfg(t)
	bind := func(kb string) {
		cfg.SetDerived(DerivedState{
			Bindings: map[string][]DerivedBinding{"claude": {{Path: repo, Remote: remote, KBs: []string{kb}}}},
		})
	}
	bind("notes")
	cfg.AcceptAllPending()

	cfg.Servers = []Server{{Name: "s1"}, {Name: "s2"}}
	cfg.ServerName = "s1"
	cfg.KnownKBs = []string{"notes"}
	cfg.caches = map[string]serverState{"s2": {Ancestors: []string{"notes"}}}
	cfg.MergeServers(nil, []string{"s1/notes"}, nil)
	bind("s1/notes")

	got := cfg.WorkspaceBindings("claude")
	if len(got) != 1 || !slices.Equal(got[0].KBs, []string{"s1/notes"}) {
		t.Fatalf("bindings = %+v, want s1/notes", got)
	}
	if p := cfg.PendingDerived(); len(p) != 0 {
		t.Fatalf("pending = %+v, want none: notes was accepted", p)
	}
	cfg.record(PendingDerived{Path: repo, Remote: remote}, "s1/notes", nil)
	if c := cfg.Consent(); len(c) != 1 {
		t.Fatalf("consent = %+v, want the old spelling replaced", c)
	}
}

// Two bindings of one folder are one when only their KB lists differ, a binding
// with no list adding nothing; any other difference is a Conflict.
func TestWorkspaceBindings_DuplicateOptions(t *testing.T) {
	repo := canonDir(t, t.TempDir(), "repo")
	withFakeRemote(t, nil)
	for _, c := range []struct {
		name     string
		first    WorkspaceBinding
		conflict bool
	}{
		{"same", WorkspaceBinding{KBs: []string{"kb-b"}}, false},
		{"tracked is the default", WorkspaceBinding{KBs: []string{"kb-b"}, Instructions: InstructionsTracked}, false},
		{"remote", WorkspaceBinding{KBs: []string{"kb-b"}, Remote: "example.com/owner/other"}, true},
		{"isolated", WorkspaceBinding{KBs: []string{"kb-b"}, Isolated: true}, true},
		{"exclude", WorkspaceBinding{KBs: []string{"kb-b"}, Exclude: []string{"base"}}, true},
		{"no_lineage", WorkspaceBinding{KBs: []string{"kb-b"}, NoLineage: true}, true},
		{"instructions", WorkspaceBinding{KBs: []string{"kb-b"}, Instructions: InstructionsNone}, true},
		{"subtree", WorkspaceBinding{KBs: []string{"kb-b"}, Subtree: true}, true},
		{"worktrees", WorkspaceBinding{KBs: []string{"kb-b"}, Worktrees: true}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg := workspaceCfg(t)
			cfg.Servers = []Server{{Name: "s1"}, {Name: "s2"}}
			c.first.Path = repo + string(filepath.Separator)
			// The plain one first and then last: neither order hides it.
			for _, list := range [][]WorkspaceBinding{{c.first, {Path: repo}}, {{Path: repo}, c.first}} {
				cfg.Workspaces = map[string][]WorkspaceBinding{"claude": list}
				got := cfg.WorkspaceBindings("claude")
				if len(got) != 1 || got[0].Conflict != c.conflict || !slices.Equal(got[0].KBs, []string{"kb-b"}) {
					t.Fatalf("bindings = %+v, want one with kb-b, conflict %v", got, c.conflict)
				}
				if _, _, err := cfg.ResolveWorkspace("claude", repo); (err != nil) != c.conflict {
					t.Errorf("ResolveWorkspace = %v, want an error: %v", err, c.conflict)
				}
			}
		})
	}
}

// The bridge loads the servers unmerged: two spellings of one excluded KB are
// still the same options.
func TestWorkspaceBindings_DuplicateExcludeSpellings(t *testing.T) {
	repo := canonDir(t, t.TempDir(), "repo")
	withFakeRemote(t, nil)
	cfg := workspaceCfg(t)
	cfg.ServerName, cfg.Servers = "s1", []Server{{Name: "s1"}, {Name: "s2"}}
	cfg.KnownKBs = []string{"kb-b", "base"}
	cfg.Workspaces = map[string][]WorkspaceBinding{"claude": {
		{Path: repo + string(filepath.Separator), KBs: []string{"kb-b"}, Exclude: []string{"base"}},
		{Path: repo, Exclude: []string{"s1/base"}},
	}}
	got := cfg.WorkspaceBindings("claude")
	if len(got) != 1 || got[0].Conflict || !slices.Equal(got[0].Exclude, []string{"base"}) {
		t.Fatalf("bindings = %+v, want one excluding base", got)
	}
}

// bind replaces every entry that cleans to the folder and unbind removes them,
// with one server as with several.
func TestBindWorkspace_UncleanDuplicates(t *testing.T) {
	repo := canonDir(t, t.TempDir(), "repo")
	withFakeRemote(t, nil)
	slashed := repo + string(filepath.Separator)
	for _, servers := range [][]Server{nil, {{Name: "s1"}, {Name: "s2"}}} {
		cfg := workspaceCfg(t)
		cfg.Servers = servers
		two := func() {
			cfg.Workspaces = map[string][]WorkspaceBinding{"claude": {{Path: slashed, KBs: []string{"kb-a"}}, {Path: repo, KBs: []string{"kb-b"}}}}
		}
		two()
		if w, ok := cfg.StoredWorkspace("claude", repo); !ok || !slices.Equal(w.KBs, []string{"kb-b"}) {
			t.Errorf("StoredWorkspace = %+v, %v, want the one typed clean", w, ok)
		}
		if err := cfg.BindWorkspace("claude", repo, []string{"kb-c"}); err != nil {
			t.Fatal(err)
		}
		if w := cfg.Workspaces["claude"]; len(w) != 1 || w[0].Path != repo || !slices.Equal(w[0].KBs, []string{"kb-c"}) {
			t.Errorf("after bind = %+v, want the new binding alone", w)
		}
		for _, spelled := range []string{repo, slashed} {
			two()
			if err := cfg.UnbindWorkspace("claude", spelled); err != nil {
				t.Fatal(err)
			}
			if w := cfg.Workspaces["claude"]; len(w) != 0 {
				t.Errorf("after unbind %q = %+v, want none", spelled, w)
			}
		}
		cfg.Workspaces = map[string][]WorkspaceBinding{"claude": {{Path: slashed}}}
		if _, ok := cfg.StoredWorkspace("claude", repo); !ok {
			t.Error("StoredWorkspace misses the entry typed with a slash")
		}
	}
}
