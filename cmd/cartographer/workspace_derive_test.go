package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
	"github.com/BeppeTemp/cartographer/internal/repoindex"
)

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.email=u@example.com", "-c", "user.name=user", "-c", "commit.gpgsign=false"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

// cloneOf makes a git repository at a canonical path whose origin is remote
// and which tracks the given files.
func cloneOf(t *testing.T, remote string, tracked ...string) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "init", "-q")
	gitIn(t, dir, "remote", "add", "origin", "https://"+remote+".git")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# repo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, f := range tracked {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, f)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, f), []byte("# team rules\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	gitIn(t, dir, "add", "-A")
	gitIn(t, dir, "commit", "-q", "-m", "initial")
	return dir
}

func workspaceScoped(provider string, kbs ...string) *clientconfig.Config {
	cfg := clientconfig.Default()
	cfg.KnownKBs = kbs
	_ = cfg.SetWorkspaceScope(provider, clientconfig.ScopeWorkspace)
	return cfg
}

func prefetchOf(regs map[string]contract.PathRegistry, failed ...string) *prefetched {
	pre := &prefetched{
		cs:  candidateSet{Named: map[string][]contract.Artifact{}, PathRegistries: regs},
		kbs: map[string]bool{},
	}
	for kb := range regs {
		pre.kbs[kb] = true
	}
	for _, kb := range failed {
		pre.kbs[kb] = true
		pre.failed = append(pre.failed, kbPullFailure{KB: kb, Err: os.ErrInvalid})
	}
	return pre
}

func derive(cfg *clientconfig.Config, pre *prefetched) clientconfig.DerivedState {
	providers, _ := derivationScope(cfg, []string{"claude"})
	r := repoindex.NewResolver(cfg.Paths, nil, repoindex.DefaultDepth)
	next := computeDerived(cfg, []string{"claude"}, providers, pre, r)
	cfg.SetDerived(next)
	return next
}

func boolPtr(b bool) *bool { return &b }

func TestComputeDerived_DeclaredReposAreBound(t *testing.T) {
	worked := cloneOf(t, "example.com/owner/worked-on")
	cited := cloneOf(t, "example.com/owner/cited")
	cfg := workspaceScoped("claude", "kb-a")
	cfg.Paths = map[string]string{"worked-on": worked, "cited": cited}
	pre := prefetchOf(map[string]contract.PathRegistry{"kb-a": {Repos: map[string]contract.PathDecl{
		"worked-on": {Description: "d", Remote: "example.com/owner/worked-on"},
		"cited":     {Description: "d", Remote: "example.com/owner/cited", Bind: boolPtr(false)},
		"missing":   {Description: "d", Remote: "example.com/owner/missing"},
	}}})

	st := derive(cfg, pre)
	got := st.Bindings["claude"]
	if len(got) != 1 || got[0].Path != worked || got[0].KBs[0] != "kb-a" {
		t.Fatalf("bindings = %+v, want only the worked-on repository (bind: false is cited, not bound)", got)
	}
	if un := st.Unresolved["claude"]; len(un) != 1 || un[0].Key != "missing" {
		t.Errorf("unresolved = %+v, want the key with no clone", un)
	}
	cfg.AcceptAllPending()
	if ws := workspaceStatuses(cfg, "claude", t.TempDir()); len(ws) != 2 || ws[1].State != "unresolved" || !strings.Contains(ws[1].Detail, "no local clone") {
		t.Errorf("status = %+v, want the binding then `declared, no local clone`", ws)
	}
}

func TestComputeDerived_TwoKBsOnOneRepositoryUnion(t *testing.T) {
	repo := cloneOf(t, "example.com/owner/shared")
	cfg := workspaceScoped("claude", "kb-a", "kb-b")
	cfg.Paths = map[string]string{"shared": repo}
	decl := contract.PathRegistry{Repos: map[string]contract.PathDecl{"shared": {Description: "d", Remote: "example.com/owner/shared"}}}
	st := derive(cfg, prefetchOf(map[string]contract.PathRegistry{"kb-a": decl, "kb-b": decl}))
	got := st.Bindings["claude"]
	if len(got) != 1 || strings.Join(got[0].KBs, ",") != "kb-a,kb-b" {
		t.Fatalf("bindings = %+v, want one binding to both KBs", got)
	}
}

func TestComputeDerived_AnotherCloneOfTheRemoteIsNotBound(t *testing.T) {
	bound := cloneOf(t, "example.com/owner/shared")
	cloneOf(t, "example.com/owner/shared") // a second clone, never named by any path
	cfg := workspaceScoped("claude", "kb-a")
	cfg.Paths = map[string]string{"shared": bound}
	decl := contract.PathRegistry{Repos: map[string]contract.PathDecl{"shared": {Description: "d", Remote: "example.com/owner/shared"}}}
	got := derive(cfg, prefetchOf(map[string]contract.PathRegistry{"kb-a": decl})).Bindings["claude"]
	if len(got) != 1 || got[0].Path != bound {
		t.Errorf("bindings = %+v, want exactly the clone the placeholder resolves to", got)
	}
}

func TestComputeDerived_RemovedDeclarationIsDroppedAndAFailedPullKeepsTheList(t *testing.T) {
	repo := cloneOf(t, "example.com/owner/worked-on")
	cfg := workspaceScoped("claude", "kb-a")
	cfg.Paths = map[string]string{"worked-on": repo}
	decl := contract.PathRegistry{Repos: map[string]contract.PathDecl{"worked-on": {Description: "d", Remote: "example.com/owner/worked-on"}}}
	if n := len(derive(cfg, prefetchOf(map[string]contract.PathRegistry{"kb-a": decl})).Bindings["claude"]); n != 1 {
		t.Fatalf("setup: %d bindings", n)
	}

	// kb-a could not be pulled: not a declaration that the repository went away.
	if n := len(derive(cfg, prefetchOf(nil, "kb-a")).Bindings["claude"]); n != 1 {
		t.Errorf("a failed pull dropped the derived list (%d bindings)", n)
	}
	// kb-a answers, and no longer declares it: the binding goes.
	if st := derive(cfg, prefetchOf(map[string]contract.PathRegistry{"kb-a": {}})); len(st.Bindings) != 0 {
		t.Errorf("bindings = %+v, want none once the declaration is gone", st.Bindings)
	}
	// bind: false added: same.
	off := contract.PathRegistry{Repos: map[string]contract.PathDecl{"worked-on": {Description: "d", Remote: "example.com/owner/worked-on", Bind: boolPtr(false)}}}
	derive(cfg, prefetchOf(map[string]contract.PathRegistry{"kb-a": decl}))
	if st := derive(cfg, prefetchOf(map[string]contract.PathRegistry{"kb-a": off})); len(st.Bindings) != 0 {
		t.Errorf("bindings = %+v, want none after bind: false", st.Bindings)
	}
}

func TestComputeDerived_ProviderScopeAndUntouchedProviders(t *testing.T) {
	repo := cloneOf(t, "example.com/owner/worked-on")
	cfg := clientconfig.Default()
	cfg.KnownKBs = []string{"kb-a"}
	cfg.Paths = map[string]string{"worked-on": repo}
	decl := contract.PathRegistry{Repos: map[string]contract.PathDecl{"worked-on": {Description: "d", Remote: "example.com/owner/worked-on"}}}
	if st := derive(cfg, prefetchOf(map[string]contract.PathRegistry{"kb-a": decl})); len(st.Bindings) != 0 {
		t.Errorf("a provider in provider scope must not derive: %+v", st.Bindings)
	}
	// `sync --client codex` leaves claude's derived list as it was.
	cfg.SetDerived(clientconfig.DerivedState{Bindings: map[string][]clientconfig.DerivedBinding{"claude": {{Path: repo, KBs: []string{"kb-a"}}}}})
	next := computeDerived(cfg, []string{"codex"}, nil, nil, nil)
	if len(next.Bindings["claude"]) != 1 {
		t.Errorf("an untouched provider lost its derived bindings: %+v", next.Bindings)
	}
}

func TestDerivedInstructions(t *testing.T) {
	cases := []struct {
		name, provider string
		tracked        []string
		override, skip string
	}{
		{"tracked AGENTS.md is skipped", "codex", []string{"AGENTS.md"}, "", "AGENTS.md"},
		{"tracked CLAUDE.md goes to CLAUDE.local.md", "claude", []string{"CLAUDE.md"}, "CLAUDE.local.md", ""},
		{"tracked CLAUDE.local.md too means none", "claude", []string{"CLAUDE.md", "CLAUDE.local.md"}, "", "CLAUDE.md"},
		{"nothing tracked behaves as an explicit bind", "claude", nil, "", ""},
		{"an untracked AGENTS.md is the explicit bind's", "codex", nil, "", ""},
	}
	for _, c := range cases {
		dir := cloneOf(t, "example.com/owner/r", c.tracked...)
		override, skipped := localInstructions(c.provider, dir, clientconfig.InstructionsLocal, true)
		if override != c.override || skipped != c.skip {
			t.Errorf("%s: got (%q, %q), want (%q, %q)", c.name, override, skipped, c.override, c.skip)
		}
	}
}

// materializeDerived syncs one derived projection of provider into a clone and
// returns the clone.
func materializeDerived(t *testing.T, provider string, tracked ...string) string {
	t.Helper()
	repo := cloneOf(t, "example.com/owner/worked-on", tracked...)
	cfg := workspaceScoped(provider, "kb-a")
	cfg.SetDerived(clientconfig.DerivedState{Bindings: map[string][]clientconfig.DerivedBinding{
		provider: {{Path: repo, Remote: "example.com/owner/worked-on", KBs: []string{"kb-a"}, Sources: []clientconfig.DerivedSource{{KB: "kb-a", Key: "worked-on"}}}},
	}})
	cfg.AcceptAllPending()
	target := t.TempDir()
	projections, err := allProjections(cfg, []string{provider}, target)
	if err != nil {
		t.Fatal(err)
	}
	manifests := map[string]contract.Manifest{}
	for _, p := range projections {
		if !p.BundleOnly {
			manifests[projectionKey(p)] = instructionsManifest("kb-a", "Rules of kb-a.\n")
		} else {
			manifests[projectionKey(p)] = contract.Manifest{}
		}
	}
	if _, err := materializeForProviders(manifests, projections, target, "", false, false, portabilityOptions{}, nil); err != nil {
		t.Fatalf("materialize: %v", err)
	}
	return repo
}

func assertCleanTree(t *testing.T, repo string) {
	t.Helper()
	if out := gitIn(t, repo, "status", "--porcelain"); strings.TrimSpace(out) != "" {
		t.Errorf("the derived projection dirtied the repository:\n%s", out)
	}
}

func TestDerivedProjection_NeverEditsATrackedFile(t *testing.T) {
	t.Run("tracked CLAUDE.md gets its block in CLAUDE.local.md, excluded", func(t *testing.T) {
		repo := materializeDerived(t, "claude", "CLAUDE.md")
		local, err := os.ReadFile(filepath.Join(repo, "CLAUDE.local.md"))
		if err != nil || !strings.Contains(string(local), "cartographer:instructions:begin") || !strings.Contains(string(local), "Rules of kb-a.") {
			t.Fatalf("CLAUDE.local.md = %q, %v", local, err)
		}
		if tracked, _ := os.ReadFile(filepath.Join(repo, "CLAUDE.md")); string(tracked) != "# team rules\n" {
			t.Errorf("the tracked CLAUDE.md was edited: %q", tracked)
		}
		assertCleanTree(t, repo)
	})
	t.Run("tracked AGENTS.md gets no instructions", func(t *testing.T) {
		repo := materializeDerived(t, "codex", "AGENTS.md")
		if tracked, _ := os.ReadFile(filepath.Join(repo, "AGENTS.md")); string(tracked) != "# team rules\n" {
			t.Errorf("the tracked AGENTS.md was edited: %q", tracked)
		}
		assertCleanTree(t, repo)
		cfg := workspaceScoped("codex", "kb-a")
		cfg.SetDerived(clientconfig.DerivedState{Bindings: map[string][]clientconfig.DerivedBinding{"codex": {{Path: repo, KBs: []string{"kb-a"}}}}})
		cfg.AcceptAllPending()
		ws := workspaceStatuses(cfg, "codex", t.TempDir())
		if len(ws) == 0 || !strings.Contains(ws[0].Detail, "AGENTS.md is tracked by git") || !strings.Contains(ws[0].Detail, "workspace bind") {
			t.Errorf("status must name the tracked file and the explicit-bind alternative: %+v", ws)
		}
		// The Codex project is not trusted either: the instructions note is added
		// to the reason it is inactive, not written over it.
		if ws[0].State != "inactive" || !strings.Contains(ws[0].Detail, "trust_level") {
			t.Errorf("the untrusted reason was lost: %+v", ws[0])
		}
	})
	t.Run("nothing tracked behaves as an explicit bind", func(t *testing.T) {
		repo := materializeDerived(t, "claude")
		if b, err := os.ReadFile(filepath.Join(repo, "CLAUDE.md")); err != nil || !strings.Contains(string(b), "Rules of kb-a.") {
			t.Fatalf("CLAUDE.md = %q, %v", b, err)
		}
		if _, err := os.Stat(filepath.Join(repo, "CLAUDE.local.md")); err == nil {
			t.Error("CLAUDE.local.md written although CLAUDE.md is not tracked")
		}
		assertCleanTree(t, repo)
	})
}

// A rename or an unmount must not leave the old KB name in the derived list
// until the next sync.
func TestRenameAndUnmountRewriteTheDerivedList(t *testing.T) {
	home := t.TempDir()
	setHome(t, home)
	cfg := workspaceScoped("claude", "kb-a")
	if err := clientconfig.Save(home, cfg); err != nil {
		t.Fatal(err)
	}
	state := clientconfig.DerivedState{Bindings: map[string][]clientconfig.DerivedBinding{
		"claude": {{Path: "/r", KBs: []string{"kb-a"}, Sources: []clientconfig.DerivedSource{{KB: "kb-a", Key: "r"}}}},
	}}
	if err := clientconfig.SaveDerived(home, state); err != nil {
		t.Fatal(err)
	}
	if err := rewriteBindings("kb-a", "kb-z"); err != nil {
		t.Fatal(err)
	}
	if got := clientconfig.LoadDerived(home).Bindings["claude"]; len(got) != 1 || got[0].KBs[0] != "kb-z" {
		t.Fatalf("after rename: %+v", got)
	}
	if err := removeBindings("kb-z"); err != nil {
		t.Fatal(err)
	}
	if got := clientconfig.LoadDerived(home).Bindings; len(got) != 0 {
		t.Errorf("after unmount: %+v", got)
	}
}

// #1502: a derived binding whose repository git cannot read (a corrupt index
// here; dubious ownership or a lock in the field) is skipped with a warning
// naming the repository. It used to stop every projection of the run, the
// global ones included, for a binding nobody asked for on this machine.
func TestDerivedGitErrorSkipsOnlyThatBinding(t *testing.T) {
	repo := cloneOf(t, "example.com/owner/worked-on", "CLAUDE.md")
	if err := os.WriteFile(filepath.Join(repo, ".git", "index"), []byte("not an index"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := workspaceScoped("claude", "kb-a")
	cfg.SetDerived(clientconfig.DerivedState{Bindings: map[string][]clientconfig.DerivedBinding{
		"claude": {{Path: repo, Remote: "example.com/owner/worked-on", KBs: []string{"kb-a"}, Sources: []clientconfig.DerivedSource{{KB: "kb-a", Key: "worked-on"}}}},
	}})
	cfg.AcceptAllPending()
	target := t.TempDir()
	projections, err := allProjections(cfg, []string{"claude"}, target)
	if err != nil {
		t.Fatal(err)
	}
	manifests := map[string]contract.Manifest{}
	for _, p := range projections {
		if p.BundleOnly {
			manifests[projectionKey(p)] = contract.Manifest{}
		} else {
			manifests[projectionKey(p)] = instructionsManifest("kb-a", "Rules of kb-a.\n")
		}
	}
	var res map[string]provisioning.AppliedResult
	stderr := withStderr(t, func() {
		res, err = materializeForProviders(manifests, projections, target, "", false, false, portabilityOptions{}, nil)
	})
	if err != nil {
		t.Fatalf("a derived git error must not stop the sync: %v", err)
	}
	if !strings.Contains(stderr, "projection skipped") || !strings.Contains(stderr, repo) {
		t.Errorf("the warning must name the repository:\n%s", stderr)
	}
	if len(res) == 0 {
		t.Error("the healthy global projection was not applied")
	}
	if _, statErr := os.Stat(filepath.Join(repo, ".claude")); statErr == nil {
		t.Error("the unreadable repository was written into")
	}
}

// #1804: a cli provider derives bindings at the default scope, so they narrow
// the bridge `call` runs; an MCP provider at that scope still does not.
func TestDerivationScope_CLIProviderDerivesAtProviderScope(t *testing.T) {
	registerTestProviders(t, configurator.PluginSpec{Name: "fork-cli", Base: string(configurator.ProviderCrush), MCPMode: configurator.MCPModeCLI, Active: true})
	cfg := &clientconfig.Config{}
	providers, _ := derivationScope(cfg, []string{"claude", "fork-cli"})
	if len(providers) != 1 || providers[0] != "fork-cli" {
		t.Fatalf("providers = %v, want only fork-cli", providers)
	}
}

func TestDerivedProjection_AntigravityLocalRulesFallback(t *testing.T) {
	repo := cloneOf(t, "example.com/owner/worked-on", "AGENTS.md")
	override, skipped := localInstructions("antigravity", repo, clientconfig.InstructionsLocal, true)
	if override != provisioning.AntigravityLocalInstructions || skipped != "" {
		t.Fatalf("localInstructions = (%q, %q), want (%q, \"\")", override, skipped, provisioning.AntigravityLocalInstructions)
	}

	cfg := workspaceScoped("antigravity", "kb-a")
	cfg.SetDerived(clientconfig.DerivedState{Bindings: map[string][]clientconfig.DerivedBinding{
		"antigravity": {{Path: repo, Remote: "example.com/owner/worked-on", KBs: []string{"kb-a"}, Sources: []clientconfig.DerivedSource{{KB: "kb-a", Key: "worked-on"}}}},
	}})
	cfg.AcceptAllPending()
	target := t.TempDir()
	projections, err := allProjections(cfg, []string{"antigravity"}, target)
	if err != nil {
		t.Fatal(err)
	}
	manifests := map[string]contract.Manifest{}
	for _, p := range projections {
		if p.BundleOnly {
			manifests[projectionKey(p)] = contract.Manifest{}
		} else {
			manifests[projectionKey(p)] = instructionsManifest("kb-a", "Antigravity KB rules.\n")
		}
	}
	res, err := materializeForProviders(manifests, projections, target, "", false, false, portabilityOptions{}, nil)
	if err != nil {
		t.Fatal(err)
	}

	rulesPath := filepath.Join(repo, ".agents", "rules", "cartographer.md")
	data, err := os.ReadFile(rulesPath)
	if err != nil {
		t.Fatalf("read .agents/rules/cartographer.md: %v", err)
	}
	content := string(data)
	if !strings.HasPrefix(content, "---\ntrigger: always_on\n---\n\n") || !strings.Contains(content, "Antigravity KB rules.") {
		t.Errorf("unexpected rules file content:\n%s", content)
	}
	agentsData, err := os.ReadFile(filepath.Join(repo, "AGENTS.md"))
	if err != nil || string(agentsData) != "# team rules\n" {
		t.Errorf("tracked AGENTS.md was modified: %q, err=%v", agentsData, err)
	}
	if owned := provisioning.OwnedLocalInstructions(repo, configurator.ProviderAntigravity); len(owned) != 1 || owned[0] != provisioning.AntigravityLocalInstructions {
		t.Errorf("OwnedLocalInstructions = %v", owned)
	}

	// Second run is a no-op (frontmatter does not cause spurious rewrite).
	res2, err := materializeForProviders(manifests, projections, target, "", false, false, portabilityOptions{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range res2 {
		if len(r.Written) != 0 {
			t.Errorf("expected no rewrite on second sync, got %+v", r.Written)
		}
	}

	// Pruning the instructions removes the dedicated frontmatter-only file and empty dirs.
	var managed []provisioning.ManagedFile
	for _, r := range res {
		managed = append(managed, r.NewLock.Managed...)
	}
	if _, err := provisioning.PruneManaged(managed, repo, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(rulesPath); !os.IsNotExist(err) {
		t.Errorf(".agents/rules/cartographer.md should be removed on prune, err=%v", err)
	}
}

// AC-lineage-9: a lineage KB is never a seed of derivation: its paths.yaml
// derives no binding, though the provider's BoundKBs includes it.
func TestDerivationSeedsAreOwnKBs(t *testing.T) {
	repo := cloneOf(t, "example.com/owner/core-tools")
	cfg := workspaceScoped("claude", "kb-a", "core-kb")
	cfg.Paths = map[string]string{"core-tools": repo}
	if err := cfg.Bind("claude", "kb-a"); err != nil {
		t.Fatal(err)
	}
	cfg.SetDerived(clientconfig.DerivedState{Lineage: map[string]clientconfig.DerivedLineage{"kb-a": {Closure: []string{"core-kb"}}}})
	if bound, _ := cfg.BoundKBs("claude"); !containsString(bound, "core-kb") {
		t.Fatalf("BoundKBs = %v, want the lineage KB", bound)
	}
	if _, cands := derivationScope(cfg, []string{"claude"}); containsString(cands, "core-kb") {
		t.Errorf("a lineage KB is a derivation candidate: %v", cands)
	}
	decl := contract.PathRegistry{Repos: map[string]contract.PathDecl{"core-tools": {Description: "d", Remote: "example.com/owner/core-tools"}}}
	st := derive(cfg, prefetchOf(map[string]contract.PathRegistry{"core-kb": decl}))
	if len(st.Bindings["claude"]) != 0 {
		t.Errorf("a lineage KB derived a binding: %+v", st.Bindings)
	}
}

// A hand-edited exclude that names a KB the same binding binds is a doctor
// warning, and the KB stays bound.
func TestCheckLineageExclude(t *testing.T) {
	cfg := clientconfig.Default()
	cfg.Clients = map[string]clientconfig.ClientBinding{
		"claude": {KBs: []string{"kb-a"}, KBsSet: true, Exclude: []string{"kb-a", "kb-c"}},
		"codex":  {KBs: []string{"kb-a"}, KBsSet: true, Exclude: []string{"kb-c"}},
	}
	got := checkLineageExclude(t.TempDir(), cfg)
	if len(got) != 1 || got[0].Check != "lineage-exclude" || !strings.Contains(got[0].Message, "providers.claude") || !strings.Contains(got[0].Message, "kb-a") {
		t.Errorf("findings = %+v", got)
	}
	if kbs, _ := cfg.BoundKBs("claude"); len(kbs) != 1 || kbs[0] != "kb-a" {
		t.Errorf("the KB must stay bound: %v", kbs)
	}
}
