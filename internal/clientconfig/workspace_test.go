package clientconfig

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func withFakeRemote(t *testing.T, remotes map[string]string) {
	t.Helper()
	prev := gitRemoteFn
	gitRemoteFn = func(dir string) string { return remotes[dir] }
	t.Cleanup(func() { gitRemoteFn = prev })
}

// TestWorkspaceScope_DefaultsToProvider is D193's migration promise: a
// configuration written before workspaces existed keeps the global catalogue it
// has. A new scope that switched under an existing installation would move every
// artifact on the next sync.
func TestWorkspaceScope_DefaultsToProvider(t *testing.T) {
	cfg := &Config{}
	if got := cfg.WorkspaceScope("claude"); got != ScopeProvider {
		t.Errorf("default scope = %q, want %q", got, ScopeProvider)
	}
	if err := cfg.SetWorkspaceScope("claude", ScopeWorkspace); err != nil {
		t.Fatal(err)
	}
	if got := cfg.WorkspaceScope("claude"); got != ScopeWorkspace {
		t.Errorf("scope = %q, want %q", got, ScopeWorkspace)
	}
	// Other providers are unaffected: the scope is per provider.
	if got := cfg.WorkspaceScope("codex"); got != ScopeProvider {
		t.Errorf("codex scope = %q, want %q", got, ScopeProvider)
	}
	// Setting it back removes the key rather than restating the default.
	if err := cfg.SetWorkspaceScope("claude", ScopeProvider); err != nil {
		t.Fatal(err)
	}
	if _, present := cfg.Scopes["claude"]; present {
		t.Error("setting the default scope left a key behind")
	}
	if err := cfg.SetWorkspaceScope("claude", "sideways"); err == nil {
		t.Error("an unknown scope was accepted")
	}
}

// TestBindWorkspace_CanonicalizesAndGuards: the path is resolved once, at bind
// time, and the remote is recorded as a guard beside it.
func TestBindWorkspace_CanonicalizesAndGuards(t *testing.T) {
	root := t.TempDir()
	ws := filepath.Join(root, "repo")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	canonical, err := CanonicalWorkspacePath(ws)
	if err != nil {
		t.Fatal(err)
	}
	withFakeRemote(t, map[string]string{canonical: "git.example.com/team/repo"})

	cfg := &Config{}
	if err := cfg.BindWorkspace("claude", ws, []string{"homelab-kb"}); err != nil {
		t.Fatal(err)
	}
	bindings := cfg.WorkspaceBindings("claude")
	if len(bindings) != 1 {
		t.Fatalf("bindings = %+v, want 1", bindings)
	}
	if bindings[0].Path != canonical {
		t.Errorf("path = %q, want the canonical %q", bindings[0].Path, canonical)
	}
	if bindings[0].Remote != "git.example.com/team/repo" {
		t.Errorf("remote guard = %q", bindings[0].Remote)
	}

	// Re-binding the same path replaces rather than duplicating.
	if err := cfg.BindWorkspace("claude", ws, []string{"other-kb"}); err != nil {
		t.Fatal(err)
	}
	if bindings := cfg.WorkspaceBindings("claude"); len(bindings) != 1 || bindings[0].KBs[0] != "other-kb" {
		t.Errorf("rebind produced %+v", bindings)
	}

	// A path that does not exist cannot be bound: the guard would be
	// uncheckable from the moment it was written.
	if err := cfg.BindWorkspace("claude", filepath.Join(root, "nope"), nil); err == nil {
		t.Error("a non-existent directory was bound")
	}
}

// TestBindWorkspace_EmptyKBsIsADeclaration: decision 8 — zero KBs and several
// KBs are distinct explicit states, and neither is "every KB".
func TestBindWorkspace_EmptyKBsIsADeclaration(t *testing.T) {
	ws := t.TempDir()
	withFakeRemote(t, nil)
	cfg := &Config{KnownKBs: []string{"a", "b", "c"}}
	if err := cfg.BindWorkspace("claude", ws, nil); err != nil {
		t.Fatal(err)
	}
	got, ok, err := cfg.ResolveWorkspace("claude", ws)
	if err != nil || !ok {
		t.Fatalf("resolve: ok=%v err=%v", ok, err)
	}
	if len(got.KBs) != 0 {
		t.Errorf("a workspace bound to no KBs resolved to %v — an empty binding must never mean 'every KB'", got.KBs)
	}
}

// TestResolveWorkspace_LongestMatchWins: a repository bound inside another
// bound directory is its own perimeter, not the outer one's.
func TestResolveWorkspace_LongestMatchWins(t *testing.T) {
	root := t.TempDir()
	outer := filepath.Join(root, "work")
	inner := filepath.Join(outer, "work")
	if err := os.MkdirAll(inner, 0o755); err != nil {
		t.Fatal(err)
	}
	withFakeRemote(t, nil)
	cfg := &Config{}
	if err := cfg.BindWorkspace("claude", outer, []string{"general-kb"}); err != nil {
		t.Fatal(err)
	}
	if err := cfg.BindWorkspace("claude", inner, []string{"work-kb"}); err != nil {
		t.Fatal(err)
	}

	got, ok, err := cfg.ResolveWorkspace("claude", inner)
	if err != nil || !ok {
		t.Fatalf("resolve inner: ok=%v err=%v", ok, err)
	}
	if len(got.KBs) != 1 || got.KBs[0] != "work-kb" {
		t.Errorf("inner workspace resolved to %v, want the inner binding", got.KBs)
	}

	got, ok, err = cfg.ResolveWorkspace("claude", outer)
	if err != nil || !ok {
		t.Fatalf("resolve outer: ok=%v err=%v", ok, err)
	}
	if got.KBs[0] != "general-kb" {
		t.Errorf("outer workspace resolved to %v", got.KBs)
	}
}

// TestResolveWorkspace_UnboundIsNotAnError: an unbound directory is a legal,
// fail-closed state — it receives only the transversal bundle.
func TestResolveWorkspace_UnboundIsNotAnError(t *testing.T) {
	root := t.TempDir()
	bound := filepath.Join(root, "bound")
	elsewhere := filepath.Join(root, "elsewhere")
	for _, d := range []string{bound, elsewhere} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	withFakeRemote(t, nil)
	cfg := &Config{}
	if err := cfg.BindWorkspace("claude", bound, []string{"kb"}); err != nil {
		t.Fatal(err)
	}
	_, ok, err := cfg.ResolveWorkspace("claude", elsewhere)
	if err != nil {
		t.Fatalf("an unbound workspace is not an error: %v", err)
	}
	if ok {
		t.Error("an unbound directory resolved to a binding")
	}
}

// TestResolveWorkspace_RemoteGuardRefuses: the remote is a guard against
// accidental reuse of a path, and a mismatch is an error — never a fallback.
func TestResolveWorkspace_RemoteGuardRefuses(t *testing.T) {
	ws := t.TempDir()
	canonical, err := CanonicalWorkspacePath(ws)
	if err != nil {
		t.Fatal(err)
	}
	remotes := map[string]string{canonical: "git.example.com/team/work"}
	withFakeRemote(t, remotes)

	cfg := &Config{}
	if err := cfg.BindWorkspace("claude", ws, []string{"work-kb"}); err != nil {
		t.Fatal(err)
	}
	// The directory is now a different repository.
	remotes[canonical] = "git.example.com/team/homelab"

	_, ok, err := cfg.ResolveWorkspace("claude", ws)
	if err == nil {
		t.Fatal("a changed remote resolved successfully")
	}
	if ok {
		t.Error("ok was true alongside an error")
	}
	var lookupErr *WorkspaceLookupError
	if !asWorkspaceLookupError(err, &lookupErr) {
		t.Fatalf("error is not a WorkspaceLookupError: %T", err)
	}
}

func asWorkspaceLookupError(err error, target **WorkspaceLookupError) bool {
	if e, ok := err.(*WorkspaceLookupError); ok {
		*target = e
		return true
	}
	return false
}

// TestResolveWorkspace_GoneDirectoryRefuses: a binding whose directory is no
// longer there describes something that does not exist.
func TestResolveWorkspace_GoneDirectoryRefuses(t *testing.T) {
	root := t.TempDir()
	ws := filepath.Join(root, "repo")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	withFakeRemote(t, nil)
	cfg := &Config{}
	if err := cfg.BindWorkspace("claude", ws, []string{"kb"}); err != nil {
		t.Fatal(err)
	}
	// Resolving from a path that still exists, for a binding that does not.
	canonical := cfg.WorkspaceBindings("claude")[0].Path
	if err := os.RemoveAll(ws); err != nil {
		t.Fatal(err)
	}
	cfg.Workspaces["claude"][0].Path = canonical
	if _, _, err := cfg.ResolveWorkspace("claude", canonical); err == nil {
		t.Error("a binding whose directory is gone resolved successfully")
	}
}

func TestUnbindWorkspace(t *testing.T) {
	root := t.TempDir()
	a := filepath.Join(root, "a")
	b := filepath.Join(root, "b")
	for _, d := range []string{a, b} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	withFakeRemote(t, nil)
	cfg := &Config{}
	if err := cfg.BindWorkspace("claude", a, []string{"ka"}); err != nil {
		t.Fatal(err)
	}
	if err := cfg.BindWorkspace("claude", b, []string{"kb"}); err != nil {
		t.Fatal(err)
	}
	if err := cfg.UnbindWorkspace("claude", a); err != nil {
		t.Fatal(err)
	}
	if got := cfg.WorkspaceBindings("claude"); len(got) != 1 || got[0].KBs[0] != "kb" {
		t.Errorf("after unbind: %+v", got)
	}
	// Unbinding what is not bound is a silent no-op.
	if err := cfg.UnbindWorkspace("claude", a); err != nil {
		t.Errorf("unbinding an unbound path errored: %v", err)
	}
	// The last one removes the provider entry entirely.
	if err := cfg.UnbindWorkspace("claude", b); err != nil {
		t.Fatal(err)
	}
	if _, present := cfg.Workspaces["claude"]; present {
		t.Error("the provider entry survived its last binding")
	}
}

func TestNormalizeRemote(t *testing.T) {
	same := []string{
		"git@git.example.com:team/repo.git",
		"https://git.example.com/team/repo",
		"https://git.example.com/team/repo.git/",
		"ssh://git@git.example.com/team/repo.git",
		"  HTTPS://Git.Example.com/Team/Repo.git  ",
	}
	want := NormalizeRemote(same[0])
	if want == "" {
		t.Fatal("normalization produced an empty guard")
	}
	for _, raw := range same[1:] {
		if got := NormalizeRemote(raw); got != want {
			t.Errorf("NormalizeRemote(%q) = %q, want %q — the same repository reached two ways must not read as a move", raw, got, want)
		}
	}
	if NormalizeRemote("") != "" {
		t.Error("an empty remote must normalize to empty, not to a guard")
	}
}

// TestWorkspacesRoundTrip: the bindings survive a Save/Load cycle, which is
// what makes them usable by a later `sync` in a different process.
func TestWorkspaceInstructions(t *testing.T) {
	dir := t.TempDir()
	ws := t.TempDir()
	withFakeRemote(t, nil)
	cfg := Default()
	if err := cfg.BindWorkspaceWith("claude", ws, nil, BindOptions{Instructions: "bogus"}); err == nil || !strings.Contains(err.Error(), "local, tracked or none") {
		t.Errorf("invalid value: %v", err)
	}
	if err := cfg.BindWorkspace("claude", ws, []string{"kb-a"}); err != nil {
		t.Fatal(err)
	}
	if err := Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(filepath.Join(dir, FileName))
	if err != nil {
		t.Fatal(err)
	}
	reloaded, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if w, _ := reloaded.StoredWorkspace("claude", ws); w.InstructionsMode() != InstructionsTracked {
		t.Errorf("absent key reads %q", w.InstructionsMode())
	}
	if err := Save(dir, reloaded); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(filepath.Join(dir, FileName))
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) || strings.Contains(string(after), " instructions:") {
		t.Errorf("a rewrite changed the file:\n%s", after)
	}
	if err := reloaded.BindWorkspaceWith("claude", ws, []string{"kb-a"}, BindOptions{Instructions: InstructionsNone}); err != nil {
		t.Fatal(err)
	}
	if err := Save(dir, reloaded); err != nil {
		t.Fatal(err)
	}
	again, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if w, _ := again.StoredWorkspace("claude", ws); w.InstructionsMode() != InstructionsNone {
		t.Errorf("round trip reads %q", w.InstructionsMode())
	}
}

func TestWorkspacesRoundTrip(t *testing.T) {
	dir := t.TempDir()
	ws := filepath.Join(dir, "repo")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	canonical, _ := CanonicalWorkspacePath(ws)
	withFakeRemote(t, map[string]string{canonical: "git.example.com/team/repo"})

	cfg := Default()
	if err := cfg.SetWorkspaceScope("claude", ScopeWorkspace); err != nil {
		t.Fatal(err)
	}
	if err := cfg.BindWorkspace("claude", ws, []string{"homelab-kb"}); err != nil {
		t.Fatal(err)
	}
	if err := Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	reloaded, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.WorkspaceScope("claude") != ScopeWorkspace {
		t.Error("the scope did not survive a round trip")
	}
	got := reloaded.WorkspaceBindings("claude")
	if len(got) != 1 || got[0].Path != canonical || got[0].Remote != "git.example.com/team/repo" || got[0].KBs[0] != "homelab-kb" {
		t.Errorf("bindings did not survive a round trip: %+v", got)
	}
}

// #1356: the unbound_access resolution matrix.
func TestUnboundAccess(t *testing.T) {
	cases := []struct {
		name       string
		m          map[string]string
		provider   string
		mode, orig string
	}{
		{"unset", nil, "claude", "read", "default"},
		{"default write", map[string]string{"default": "write"}, "claude", "write", "defaults.unbound_access"},
		{"default write, kiro read", map[string]string{"default": "write", "kiro": "read"}, "kiro", "read", "providers.kiro.unbound_access"},
		{"default write, kiro read, other", map[string]string{"default": "write", "kiro": "read"}, "claude", "write", "defaults.unbound_access"},
		{"default read, kiro write", map[string]string{"default": "read", "kiro": "write"}, "kiro", "write", "providers.kiro.unbound_access"},
		{"default read, kiro write, other", map[string]string{"default": "read", "kiro": "write"}, "claude", "read", "defaults.unbound_access"},
		{"unknown value", map[string]string{"default": "yes"}, "claude", "read", "defaults.unbound_access"},
		{"unknown provider key", map[string]string{"nobody": "write"}, "claude", "read", "default"},
	}
	for _, c := range cases {
		cfg := &Config{UnboundModes: c.m}
		if mode, orig := cfg.UnboundAccess(c.provider); mode != c.mode || orig != c.orig {
			t.Errorf("%s: got %s/%s, want %s/%s", c.name, mode, orig, c.mode, c.orig)
		}
	}
}

// TRAP (#1356): unbound_access changes the session's tools, never what is
// projected. Artifacts stay tied to a binding (D193), so the projection code
// must not read the setting: sync output is then identical with it on or off.
func TestProjectionDoesNotReadUnboundAccess(t *testing.T) {
	err := filepath.WalkDir("../provisioning", func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Ext(p) != ".go" {
			return err
		}
		b, rerr := os.ReadFile(p)
		if rerr != nil {
			return rerr
		}
		for _, id := range []string{"UnboundAccess", "UnboundModes", "unbound_access"} {
			if strings.Contains(string(b), id) {
				t.Errorf("%s reads %s: the projection must not depend on the unbound access mode", p, id)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// The bind guard reads the workspace's own remote even when a git hook left
// GIT_DIR pointing at another repository.
func TestGitRemoteOrigin_IgnoresInheritedRepoPins(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	mk := func(remote string) string {
		dir := t.TempDir()
		for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", remote}} {
			if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
				t.Skipf("git %v: %v %s", args, err, out)
			}
		}
		return dir
	}
	ws := mk("https://example.com/user/ws.git")
	other := mk("https://example.com/user/other.git")
	t.Setenv("GIT_DIR", filepath.Join(other, ".git"))
	if got := gitRemoteOrigin(ws); got != "example.com/user/ws" {
		t.Errorf("gitRemoteOrigin = %q, want the workspace's own remote", got)
	}
}

// A global insteadOf rule must not change what the origin reads as (#2821):
// the raw configured URL is the one compared, and a binding stored under the
// rewritten form still passes the remote guard.
func TestGitRemoteOrigin_InsteadOf(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	gcfg := filepath.Join(t.TempDir(), "gitconfig")
	rule := "[url \"ssh://git@example.com/\"]\n\tinsteadOf = https://example.com/\n"
	if err := os.WriteFile(gcfg, []byte(rule), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", gcfg)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	dir := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", "https://example.com/user/ws.git"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Skipf("git %v: %v %s", args, err, out)
		}
	}
	if got := gitRemoteOrigin(dir); got != "example.com/user/ws" {
		t.Errorf("gitRemoteOrigin = %q, want the configured (unrewritten) origin", got)
	}
	if err := CheckWorkspaceRemote(WorkspaceBinding{Path: dir, Remote: "example.com/user/ws"}); err != nil {
		t.Errorf("raw binding: %v", err)
	}
	// A rewrite that changes the host, so the two forms differ once normalized.
	rule = "[url \"https://mirror.example.com/\"]\n\tinsteadOf = https://example.com/\n"
	if err := os.WriteFile(gcfg, []byte(rule), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := gitRemoteOrigin(dir); got != "example.com/user/ws" {
		t.Errorf("gitRemoteOrigin with host rewrite = %q", got)
	}
	if err := CheckWorkspaceRemote(WorkspaceBinding{Path: dir, Remote: "mirror.example.com/user/ws"}); err != nil {
		t.Errorf("binding stored under the rewrite: %v", err)
	}
	if err := CheckWorkspaceRemote(WorkspaceBinding{Path: dir, Remote: "example.com/user/other"}); err == nil {
		t.Error("another remote passed the guard")
	}
}

// TestWorktreesOption: the opt-in is stored, omitted from the YAML when off,
// and a rebind without it turns it off (the binding is replaced whole).
func TestWorktreesOption(t *testing.T) {
	dir := t.TempDir()
	ws := filepath.Join(dir, "repo")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	withFakeRemote(t, map[string]string{})
	cfg := Default()
	if err := cfg.BindWorkspaceWith("claude", ws, []string{"kb-a"}, BindOptions{Worktrees: true}); err != nil {
		t.Fatal(err)
	}
	if err := Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, FileName))
	if !strings.Contains(string(raw), "worktrees: true") {
		t.Fatalf("worktrees: true not written:\n%s", raw)
	}
	reloaded, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if b := reloaded.WorkspaceBindings("claude"); len(b) != 1 || !b[0].Worktrees {
		t.Fatalf("flag lost on reload: %+v", b)
	}
	if err := reloaded.BindWorkspace("claude", ws, []string{"kb-a"}); err != nil {
		t.Fatal(err)
	}
	if b := reloaded.WorkspaceBindings("claude"); len(b) != 1 || b[0].Worktrees {
		t.Fatalf("rebind without the flag kept it: %+v", b)
	}
	if err := Save(dir, reloaded); err != nil {
		t.Fatal(err)
	}
	raw, _ = os.ReadFile(filepath.Join(dir, FileName))
	if strings.Contains(string(raw), "worktrees") {
		t.Fatalf("key written while off:\n%s", raw)
	}
}

// #2105: a bound directory that cannot be read (macOS TCC over SSH) is
// reported as unreadable, not as a changed remote with `found ""`.
func TestCheckWorkspaceRemote_UnreadableIsNotAChangedRemote(t *testing.T) {
	dir := t.TempDir()
	withFakeRemote(t, map[string]string{dir: ""})
	prev := dirReadErrFn
	dirReadErrFn = func(string) error { return os.ErrPermission }
	t.Cleanup(func() { dirReadErrFn = prev })

	err := CheckWorkspaceRemote(WorkspaceBinding{Path: dir, Remote: "example.com/org/repo"})
	if err == nil || !strings.Contains(err.Error(), "cannot be read") || strings.Contains(err.Error(), "remote changed") {
		t.Fatalf("err = %v", err)
	}

	// A readable directory whose remote is gone is still a changed remote.
	dirReadErrFn = prev
	err = CheckWorkspaceRemote(WorkspaceBinding{Path: dir, Remote: "example.com/org/repo"})
	if err == nil || !strings.Contains(err.Error(), "remote changed") {
		t.Fatalf("readable: err = %v", err)
	}
}

// #2105: a declared repository whose clone cannot be read says so instead of
// "no origin or another remote".
func TestDeriveBindings_UnreadableCloneIsNotAnotherRemote(t *testing.T) {
	dir := t.TempDir()
	withFakeRemote(t, map[string]string{dir: ""})
	prev := dirReadErrFn
	dirReadErrFn = func(string) error { return os.ErrPermission }
	t.Cleanup(func() { dirReadErrFn = prev })

	decl := DeclaredRepo{KB: "kb-a", Key: "repo-x", Remote: "example.com/org/repo"}
	_, bad := DeriveBindings([]DeclaredRepo{decl}, func(DeclaredRepo) (string, error) { return dir, nil })
	if len(bad) != 1 || !strings.Contains(bad[0].Reason, "cannot be read") || strings.Contains(bad[0].Reason, "another remote") {
		t.Fatalf("bad = %+v", bad)
	}
}

// lineageCfg is a workspace-scope configuration whose stored lineage is the
// given closures, keyed by seed KB.
func lineageCfg(t *testing.T, closures map[string][]string, derived ...DerivedBinding) *Config {
	t.Helper()
	cfg := workspaceCfg(t, derived...)
	st := cfg.Derived()
	st.Lineage = map[string]DerivedLineage{}
	for k, c := range closures {
		st.Lineage[k] = DerivedLineage{Closure: c}
	}
	cfg.SetDerived(st)
	cfg.AcceptAllPending() // records the dependencies just stored
	return cfg
}

// AC-lineage-1: a derived binding under an explicit one keeps the lineage KB.
func TestLineageOverlay(t *testing.T) {
	root := t.TempDir()
	outer := canonDir(t, root, "folder")
	inner := canonDir(t, root, "folder", "repo")
	withFakeRemote(t, map[string]string{inner: "example.com/owner/repo"})
	derived := DerivedBinding{Path: inner, Remote: "example.com/owner/repo", KBs: []string{"client-kb"}}

	cfg := lineageCfg(t, map[string][]string{"client-kb": {"core-kb"}}, derived)
	if err := cfg.BindWorkspace("claude", outer, []string{"client-kb", "core-kb"}); err != nil {
		t.Fatal(err)
	}
	w, bound, err := cfg.ResolveWorkspace("claude", inner)
	if err != nil || !bound || !w.Derived || !reflect.DeepEqual(w.KBs, []string{"client-kb", "core-kb"}) {
		t.Fatalf("derived binding = %+v %v %v, want [client-kb core-kb]", w, bound, err)
	}
	if !reflect.DeepEqual(w.OwnKBs(), []string{"client-kb"}) {
		t.Errorf("own KBs = %v", w.OwnKBs())
	}

	cfg = lineageCfg(t, map[string][]string{"client-kb": nil}, derived)
	if err := cfg.BindWorkspace("claude", outer, []string{"client-kb", "core-kb"}); err != nil {
		t.Fatal(err)
	}
	if w, _, _ = cfg.ResolveWorkspace("claude", inner); !reflect.DeepEqual(w.KBs, []string{"client-kb"}) {
		t.Errorf("with an empty closure the derived set narrows: %v", w.KBs)
	}
}

// AC-lineage-2: the sets of ancestor bindings are never merged in.
func TestLineageNoAncestorMerge(t *testing.T) {
	root := t.TempDir()
	outer := canonDir(t, root, "folder")
	inner := canonDir(t, root, "folder", "repo")
	withFakeRemote(t, nil)
	cfg := lineageCfg(t, map[string][]string{"client-kb": {"core-kb"}})
	if err := cfg.BindWorkspace("claude", outer, []string{"core-kb"}); err != nil {
		t.Fatal(err)
	}
	if err := cfg.BindWorkspace("claude", inner, []string{"kb-x"}); err != nil {
		t.Fatal(err)
	}
	w, _, err := cfg.ResolveWorkspace("claude", inner)
	if err != nil || !reflect.DeepEqual(w.KBs, []string{"kb-x"}) {
		t.Errorf("nested binding = %v %v, want [kb-x]", w.KBs, err)
	}
}

// AC-lineage-3: no_lineage and exclude remove lineage KBs, never an own KB.
func TestLineageOptOut(t *testing.T) {
	root := t.TempDir()
	repo := canonDir(t, root, "repo")
	withFakeRemote(t, nil)
	closures := map[string][]string{"client-kb": {"core-kb", "base-kb"}}
	resolve := func(opts BindOptions, kbs ...string) []string {
		t.Helper()
		cfg := lineageCfg(t, closures)
		if err := cfg.BindWorkspaceWith("claude", repo, kbs, opts); err != nil {
			t.Fatal(err)
		}
		w, _, err := cfg.ResolveWorkspace("claude", repo)
		if err != nil {
			t.Fatal(err)
		}
		return w.KBs
	}
	if got := resolve(BindOptions{}, "client-kb"); !reflect.DeepEqual(got, []string{"client-kb", "core-kb", "base-kb"}) {
		t.Errorf("no opt-out = %v", got)
	}
	if got := resolve(BindOptions{NoLineage: true}, "client-kb"); !reflect.DeepEqual(got, []string{"client-kb"}) {
		t.Errorf("no_lineage = %v", got)
	}
	// The closure is flat: excluding core-kb leaves base-kb.
	if got := resolve(BindOptions{Exclude: []string{"core-kb"}}, "client-kb"); !reflect.DeepEqual(got, []string{"client-kb", "base-kb"}) {
		t.Errorf("exclude = %v", got)
	}
	if got := resolve(BindOptions{}); len(got) != 0 {
		t.Errorf("a binding with no KB got lineage: %v", got)
	}

	cfg := lineageCfg(t, closures)
	if err := cfg.BindWorkspaceWith("claude", repo, []string{"client-kb"}, BindOptions{Exclude: []string{"client-kb"}}); err == nil || !strings.Contains(err.Error(), "client-kb") {
		t.Errorf("a KB both bound and excluded: err = %v", err)
	}
	if err := cfg.BindWorkspaceWith("claude", repo, nil, BindOptions{Exclude: []string{" x"}}); err == nil {
		t.Error("an invalid excluded name was accepted")
	}
	// A rebind replaces the binding whole: the options not repeated are off.
	if err := cfg.BindWorkspaceWith("claude", repo, []string{"client-kb"}, BindOptions{NoLineage: true, Exclude: []string{"a", "a"}}); err != nil {
		t.Fatal(err)
	}
	if b := cfg.Workspaces["claude"][0]; !b.NoLineage || !reflect.DeepEqual(b.Exclude, []string{"a"}) {
		t.Errorf("binding = %+v", b)
	}
	if err := cfg.BindWorkspace("claude", repo, []string{"client-kb"}); err != nil {
		t.Fatal(err)
	}
	if b := cfg.Workspaces["claude"][0]; b.NoLineage || b.Exclude != nil {
		t.Errorf("a rebind kept the options: %+v", b)
	}
}

// AC-lineage-4: an explicit binding replaces the derived one, and only its own
// set seeds the lineage.
func TestLineageExplicitReplacesDerived(t *testing.T) {
	root := t.TempDir()
	repo := canonDir(t, root, "repo")
	withFakeRemote(t, nil)
	cfg := lineageCfg(t, map[string][]string{"client-kb": {"core-kb"}, "kb-y": {"other-kb"}},
		DerivedBinding{Path: repo, KBs: []string{"client-kb"}})
	if err := cfg.BindWorkspace("claude", repo, []string{"kb-y"}); err != nil {
		t.Fatal(err)
	}
	got := cfg.WorkspaceBindings("claude")
	if len(got) != 1 || got[0].Derived || !reflect.DeepEqual(got[0].KBs, []string{"kb-y", "other-kb"}) {
		t.Errorf("bindings = %+v, want the explicit set and its own lineage only", got)
	}
}

// AC-lineage-5: OwnKBs leaves out the KBs brought by lineage, and the stored
// YAML round trip of the new keys never carries the lineage.
func TestOwnKBsExcludesLineage(t *testing.T) {
	w := WorkspaceBinding{KBs: []string{"a", "core-kb", "b"}, Lineage: map[string][]string{"core-kb": {"a"}}}
	if got := w.OwnKBs(); !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Errorf("OwnKBs = %v", got)
	}
	in := WorkspaceBinding{Path: "/p", KBs: []string{"a"}, NoLineage: true, Exclude: []string{"x"}, Lineage: map[string][]string{"x": nil}}
	data, err := yaml.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "x: ") || !strings.Contains(string(data), "no_lineage: true") || !strings.Contains(string(data), "exclude:") {
		t.Errorf("yaml = %s", data)
	}
	var out WorkspaceBinding
	if err := yaml.Unmarshal(data, &out); err != nil || !out.NoLineage || !reflect.DeepEqual(out.Exclude, []string{"x"}) || out.Lineage != nil {
		t.Errorf("round trip = %+v %v", out, err)
	}
}

// A folder bound to no KB is reported as "kbs": [], never null: the Atlas
// reads the list without a guard.
func TestWorkspaceBindings_EmptyKBsReportAsAnEmptyList(t *testing.T) {
	ws := t.TempDir()
	withFakeRemote(t, nil)
	cfg := &Config{}
	if err := cfg.BindWorkspace("claude", ws, nil); err != nil {
		t.Fatal(err)
	}
	bindings := cfg.WorkspaceBindings("claude")
	if len(bindings) != 1 {
		t.Fatalf("bindings = %+v", bindings)
	}
	b := bindings[0]
	out, err := json.Marshal(ReportWorkspace{Path: b.Path, Remote: b.Remote, KBs: b.KBs})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), `"kbs":[]`) {
		t.Errorf("report JSON = %s, want \"kbs\":[]", out)
	}
}

func TestBind_QualifiedAndMalformedNames(t *testing.T) {
	cfg, dir := &Config{}, t.TempDir()
	if err := cfg.Bind("claude", "s1/kb-a"); err != nil {
		t.Fatalf("Bind of a qualified name: %v", err)
	}
	if err := cfg.BindWorkspace("claude", dir, []string{"s1/kb-a", "kb-b"}); err != nil {
		t.Fatalf("BindWorkspace of a qualified name: %v", err)
	}
	if kbs, _ := cfg.BoundKBs("claude"); !slices.Equal(kbs, []string{"s1/kb-a"}) {
		t.Errorf("BoundKBs = %v, want the name as typed", kbs)
	}
	for _, bad := range []string{"/kb-a", "s1/", "s1/kb/a", "s 1/kb-a", "s1/..", `s1/a\b`} {
		if err := cfg.Bind("claude", bad); err == nil {
			t.Errorf("Bind accepted %q", bad)
		}
		if err := cfg.BindWorkspace("claude", dir, []string{bad}); err == nil {
			t.Errorf("BindWorkspace accepted %q", bad)
		}
	}
	if err := cfg.Unbind("claude", "s1/kb-a"); err != nil {
		t.Fatalf("Unbind: %v", err)
	}
	if kbs, _ := cfg.BoundKBs("claude"); len(kbs) != 0 {
		t.Errorf("after Unbind: %v", kbs)
	}
}
