package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// instrEnv is one repository hand-bound to kb-a for one provider, synced
// through the real materialisation path.
type instrEnv struct {
	t                      *testing.T
	provider, repo, target string
	cfg                    *clientconfig.Config
	also                   []string // other providers bound to repo
	held                   []string // KBs the server could not mount
	extra                  []contract.Artifact
	noKB                   bool // no instructions reach the folder
}

func newInstrEnv(t *testing.T, provider, mode, repo string) *instrEnv {
	t.Helper()
	e := &instrEnv{t: t, provider: provider, repo: repo, target: t.TempDir(), cfg: workspaceScoped(provider, "kb-a")}
	e.bind(mode)
	return e
}

func (e *instrEnv) bind(mode string) {
	e.t.Helper()
	if err := e.cfg.BindWorkspaceWith(e.provider, e.repo, []string{"kb-a"}, clientconfig.BindOptions{Instructions: mode}); err != nil {
		e.t.Fatal(err)
	}
}

// sync applies the current bindings and returns what it printed.
func (e *instrEnv) sync() string {
	e.t.Helper()
	projections, err := allProjections(e.cfg, append([]string{e.provider}, e.also...), e.target)
	if err != nil {
		e.t.Fatal(err)
	}
	manifests := map[string]contract.Manifest{}
	for _, p := range projections {
		if p.BundleOnly {
			manifests[projectionKey(p)] = contract.Manifest{}
		} else {
			m := instructionsManifest("kb-a", "Rules of kb-a.\n")
			if len(e.held) > 0 || e.noKB {
				m.Artifacts = nil
			}
			m.Artifacts = append(m.Artifacts, e.extra...)
			manifests[projectionKey(p)] = m
		}
	}
	var out strings.Builder
	if _, err := materializeForProviders(manifests, projections, e.target, "", false, false, portabilityOptions{HeldFolders: e.held, Streams: syncStreams{Out: &out, Err: &out}}, nil); err != nil {
		e.t.Fatalf("materialize: %v", err)
	}
	if len(e.held) == 0 {
		e.assertNoDrift(projections, manifests)
	}
	return out.String()
}

// assertNoDrift checks status judges what sync just wrote.
func (e *instrEnv) assertNoDrift(projections []syncProjection, manifests map[string]contract.Manifest) {
	e.t.Helper()
	lock, err := provisioning.ReadLockFile(lockFilePath(e.target))
	if err != nil {
		e.t.Fatal(err)
	}
	resolved := resolveProjectionSet(projections, manifests, contract.ProjectOptions{Machine: provisioning.LocalMachine()})
	_, diff, diverged, reasons := workspaceProviderDiff(e.cfg, projections, manifests, resolved, lock, e.target)
	if !diff.InSync || len(diverged) > 0 {
		e.t.Errorf("status drifts after sync: %+v %+v %v", diff, diverged, reasons)
	}
}

func (e *instrEnv) read(rel string) string {
	e.t.Helper()
	b, err := os.ReadFile(filepath.Join(e.repo, filepath.FromSlash(rel)))
	if err != nil && !os.IsNotExist(err) {
		e.t.Fatal(err)
	}
	return string(b)
}

func (e *instrEnv) hasBlock(rel string) bool {
	return strings.Contains(e.read(rel), "Rules of kb-a.")
}

const teamRules = "# team rules\n" // what cloneOf writes into a tracked file

// AC-client-respects-project-10
func TestSync_LocalInstructions_Claude(t *testing.T) {
	e := newInstrEnv(t, "claude", clientconfig.InstructionsLocal, cloneOf(t, "example.com/owner/r", "CLAUDE.md"))
	e.sync()
	if e.read("CLAUDE.md") != teamRules {
		t.Errorf("tracked CLAUDE.md edited: %q", e.read("CLAUDE.md"))
	}
	if !e.hasBlock("CLAUDE.local.md") {
		t.Errorf("no block in CLAUDE.local.md: %q", e.read("CLAUDE.local.md"))
	}
	if !strings.Contains(e.read(".git/info/exclude"), "CLAUDE.local.md") {
		t.Error("CLAUDE.local.md is not excluded")
	}
	assertCleanTree(t, e.repo)
}

// AC-client-respects-project-11
func TestSync_LocalInstructions_AgentsOnlyKeepsImport(t *testing.T) {
	e := newInstrEnv(t, "claude", clientconfig.InstructionsLocal, cloneOf(t, "example.com/owner/r", "AGENTS.md"))
	e.sync()
	if !strings.Contains(e.read("CLAUDE.local.md"), "@AGENTS.md") || e.read("CLAUDE.md") != "" {
		t.Errorf("CLAUDE.local.md = %q, CLAUDE.md = %q", e.read("CLAUDE.local.md"), e.read("CLAUDE.md"))
	}
	if strings.Contains(e.read(".git/info/exclude"), "\n/CLAUDE.md\n") || strings.Contains(e.read(".git/info/exclude"), "\nCLAUDE.md\n") {
		t.Errorf("a CLAUDE.md Cartographer does not write is excluded:\n%s", e.read(".git/info/exclude"))
	}
}

// AC-client-respects-project-12
func TestSync_LocalInstructions_NoLocalVariant(t *testing.T) {
	t.Run("tracked", func(t *testing.T) {
		e := newInstrEnv(t, "codex", clientconfig.InstructionsLocal, cloneOf(t, "example.com/owner/r", "AGENTS.md"))
		out := e.sync()
		if e.read("AGENTS.md") != teamRules {
			t.Errorf("tracked AGENTS.md edited: %q", e.read("AGENTS.md"))
		}
		if n := strings.Count(out, "instructions not written: AGENTS.md is tracked by git"); n != 1 || !strings.Contains(out, "--instructions tracked") {
			t.Errorf("want one line naming the file and the flag, got:\n%s", out)
		}
		assertCleanTree(t, e.repo)
	})
	t.Run("untracked", func(t *testing.T) {
		e := newInstrEnv(t, "codex", clientconfig.InstructionsLocal, cloneOf(t, "example.com/owner/r"))
		e.sync()
		if !e.hasBlock("AGENTS.md") {
			t.Errorf("AGENTS.md = %q", e.read("AGENTS.md"))
		}
		assertCleanTree(t, e.repo)
	})
}

// AC-client-respects-project-9
func TestSync_LegacyBindingWritesTheStandardFile(t *testing.T) {
	e := newInstrEnv(t, "claude", "", cloneOf(t, "example.com/owner/r", "CLAUDE.md"))
	e.sync()
	if !e.hasBlock("CLAUDE.md") || e.read("CLAUDE.local.md") != "" {
		t.Errorf("CLAUDE.md = %q", e.read("CLAUDE.md"))
	}
	if strings.Contains(e.read("CLAUDE.md"), e.repo) {
		t.Error("a path of this machine in a tracked block")
	}
}

// AC-client-respects-project-13, AC-client-respects-project-14
func TestSync_RebindMovesTheBlock(t *testing.T) {
	e := newInstrEnv(t, "claude", "", cloneOf(t, "example.com/owner/r", "CLAUDE.md"))
	e.sync()
	for _, step := range []struct {
		mode        string
		std, local  bool
		description string
	}{
		{clientconfig.InstructionsLocal, false, true, "tracked to local"},
		{clientconfig.InstructionsTracked, true, false, "local to tracked"},
		{clientconfig.InstructionsNone, false, false, "tracked to none"},
		{clientconfig.InstructionsLocal, false, true, "none to local"},
		{clientconfig.InstructionsNone, false, false, "local to none"},
	} {
		e.bind(step.mode)
		e.sync()
		if e.hasBlock("CLAUDE.md") != step.std || e.hasBlock("CLAUDE.local.md") != step.local {
			t.Errorf("%s: CLAUDE.md %q, CLAUDE.local.md %q", step.description, e.read("CLAUDE.md"), e.read("CLAUDE.local.md"))
		}
		if !step.std && strings.TrimSpace(e.read("CLAUDE.md")) != strings.TrimSpace(teamRules) {
			t.Errorf("%s: CLAUDE.md not restored: %q", step.description, e.read("CLAUDE.md"))
		}
		if !step.local {
			if _, err := os.Stat(filepath.Join(e.repo, "CLAUDE.local.md")); !os.IsNotExist(err) {
				t.Errorf("%s: an empty CLAUDE.local.md stays", step.description)
			}
		}
	}
}

// AC-client-respects-project-13
func TestSync_InstructionsNone(t *testing.T) {
	e := newInstrEnv(t, "claude", clientconfig.InstructionsNone, cloneOf(t, "example.com/owner/r"))
	e.sync()
	if e.read("CLAUDE.md") != "" || e.read("CLAUDE.local.md") != "" {
		t.Errorf("written under none: %q %q", e.read("CLAUDE.md"), e.read("CLAUDE.local.md"))
	}
	assertCleanTree(t, e.repo)
}

// AC-client-respects-project-15
func TestUnbind_LeavesNothingOfInstructions(t *testing.T) {
	for name, own := range map[string]string{"user file": "my own notes\n", "created file": ""} {
		t.Run(name, func(t *testing.T) { unbindLeavesNothing(t, own) })
	}
}

// unbindLeavesNothing: own is what CLAUDE.local.md held before the bind, "" for
// no file.
func unbindLeavesNothing(t *testing.T, own string) {
	e := newInstrEnv(t, "claude", clientconfig.InstructionsLocal, cloneOf(t, "example.com/owner/r", "CLAUDE.md"))
	if own != "" {
		if err := os.WriteFile(filepath.Join(e.repo, "CLAUDE.local.md"), []byte(own), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	e.sync()
	if !e.hasBlock("CLAUDE.local.md") {
		t.Fatal("no block written")
	}
	if err := e.cfg.UnbindWorkspace("claude", e.repo); err != nil {
		t.Fatal(err)
	}
	e.sync()
	if got := e.read("CLAUDE.local.md"); strings.TrimSpace(got) != strings.TrimSpace(own) {
		t.Errorf("CLAUDE.local.md = %q", got)
	}
	if _, err := os.Stat(filepath.Join(e.repo, "CLAUDE.local.md")); own == "" && !os.IsNotExist(err) {
		t.Errorf("the CLAUDE.local.md Cartographer created stays: %v", err)
	}
	if e.read("CLAUDE.md") != teamRules {
		t.Errorf("CLAUDE.md = %q", e.read("CLAUDE.md"))
	}
	if strings.Contains(e.read(".git/info/exclude"), "CLAUDE") {
		t.Errorf("exclude block stays:\n%s", e.read(".git/info/exclude"))
	}
}

// A linked worktree of a `--worktrees` binding gets its binding's destination.
func TestSync_LocalInstructions_Worktree(t *testing.T) {
	repo := cloneOf(t, "example.com/owner/r", "CLAUDE.md")
	wt := filepath.Join(t.TempDir(), "wt")
	gitIn(t, repo, "worktree", "add", "-q", wt)
	cfg := workspaceScoped("claude", "kb-a")
	if err := cfg.BindWorkspaceWith("claude", repo, []string{"kb-a"}, clientconfig.BindOptions{Worktrees: true, Instructions: clientconfig.InstructionsLocal}); err != nil {
		t.Fatal(err)
	}
	projections, err := allProjections(cfg, []string{"claude"}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, p := range projections {
		if p.Scope == contract.ScopeProject {
			n++
			if p.InstructionsRel != provisioning.ClaudeLocalInstructions {
				t.Errorf("%s: InstructionsRel = %q", p.Workspace, p.InstructionsRel)
			}
		}
	}
	if n != 2 {
		t.Errorf("%d workspace projections, want 2", n)
	}
}

// AC-client-respects-project-8
func TestWorkspaceBind_InstructionsFlag(t *testing.T) {
	home, ws := trustHome(t)
	stored := func() string {
		t.Helper()
		cfg, err := clientconfig.Load(home)
		if err != nil {
			t.Fatal(err)
		}
		w, _ := cfg.StoredWorkspace("codex", ws)
		return w.Instructions
	}
	bind := func(extra ...string) (code int, errOut string) {
		t.Helper()
		errOut = withStderr(t, func() {
			withStdout(t, func() { code = cmdWorkspaceBind(append([]string{"codex", ws, "--kb", "kb-a"}, extra...)) })
		})
		return code, errOut
	}
	if code, errOut := bind("--instructions", "bogus"); code != 2 || !strings.Contains(errOut, "local, tracked or none") {
		t.Errorf("unknown value: %d %q", code, errOut)
	}
	if code, _ := bind("--instructions"); code != 2 {
		t.Errorf("missing value: %d", code)
	}
	if cfg, _ := clientconfig.Load(home); len(cfg.Workspaces["codex"]) != 0 {
		t.Error("a refused bind wrote a binding")
	}
	for _, c := range []struct {
		args []string
		want string
	}{
		{nil, "local"},
		{[]string{"--instructions", "tracked"}, "tracked"},
		{[]string{"--instructions=none"}, "none"},
		{[]string{"--instructions", "local"}, "local"},
	} {
		if code, errOut := bind(c.args...); code != 0 || stored() != c.want {
			t.Errorf("%v: exit %d %q, stored %q, want %q", c.args, code, errOut, stored(), c.want)
		}
	}
}

// AC-client-respects-project-14: the bind output names the old and new mode.
func TestInstructionsBindLines(t *testing.T) {
	repo := cloneOf(t, "example.com/owner/r", "CLAUDE.md")
	got := strings.Join(instructionsBindLines("claude", repo, "local", clientconfig.WorkspaceBinding{}, true), "\n")
	for _, want := range []string{"instructions: local (CLAUDE.local.md)", "from tracked to local", "leaves CLAUDE.md"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %q", want, got)
		}
	}
}

func TestBindCommandCarriesInstructions(t *testing.T) {
	for mode, want := range map[string]string{"": " --instructions tracked", "tracked": " --instructions tracked", "none": " --instructions none", "local": ""} {
		for _, w := range []clientconfig.WorkspaceBinding{{Instructions: mode}, {Instructions: mode, KBs: []string{"kb-a"}, Isolated: true}} {
			got := bindCommand("claude", "/r", w)
			if (want == "" && strings.Contains(got, "--instructions")) || !strings.HasSuffix(got, want) {
				t.Errorf("mode %q: %q", mode, got)
			}
		}
	}
}

// A first bind that writes no block leaves a teammate's committed one alone,
// even when an agent artifact rewrites the block.
func TestSync_NoBlockKeepsForeignTrackedBlock(t *testing.T) {
	for _, mode := range []string{clientconfig.InstructionsNone, clientconfig.InstructionsLocal} {
		provider, file := "claude", "CLAUDE.md"
		if mode == clientconfig.InstructionsLocal {
			provider, file = "codex", "AGENTS.md" // no local variant
		}
		repo := cloneOf(t, "example.com/owner/r", file)
		foreign := teamRules + "<!-- cartographer:instructions:begin -->\nteammate\n<!-- cartographer:instructions:end -->\n"
		if err := os.WriteFile(filepath.Join(repo, file), []byte(foreign), 0o644); err != nil {
			t.Fatal(err)
		}
		e := newInstrEnv(t, provider, mode, repo)
		files := []contract.ArtifactFile{{Path: "scout.md", Content: []byte("---\nname: scout\ndescription: d\n---\nbody\n")}}
		e.extra = []contract.Artifact{{Kind: "agent", Name: "scout", Source: "kb:kb-a", Signed: true, ContentHash: provisioning.ContentHashFiles(files), Files: files}}
		e.sync()
		if got := e.read(file); got != foreign {
			t.Errorf("%s: %s changed:\n%s", mode, file, got)
		}
	}
}

// A block that moves while its KB is held moves with its region, and its lock
// entry follows it.
func TestSync_RebindWhileHeldMovesTheBlock(t *testing.T) {
	e := newInstrEnv(t, "claude", clientconfig.InstructionsTracked, cloneOf(t, "example.com/owner/r", "CLAUDE.md"))
	e.sync()
	e.bind(clientconfig.InstructionsLocal)
	e.held = []string{"kb-a"}
	for range 2 {
		e.sync()
		if got := e.read("CLAUDE.md"); strings.TrimSpace(got) != strings.TrimSpace(teamRules) {
			t.Fatalf("CLAUDE.md:\n%s", got)
		}
		if !e.hasBlock(provisioning.ClaudeLocalInstructions) {
			t.Fatalf("region lost: %q", e.read(provisioning.ClaudeLocalInstructions))
		}
	}
	lock, err := provisioning.ReadLockFile(lockFilePath(e.target))
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, pl := range lock.Workspaces {
		for _, mf := range pl.Providers["claude"].Managed {
			if mf.Kind == "instructions" {
				paths = append(paths, mf.Path)
			}
		}
	}
	if len(paths) != 1 || paths[0] != provisioning.ClaudeLocalInstructions {
		t.Errorf("lock entries: %v", paths)
	}
}

// The command printed for a derived binding stores tracked, or following it
// would write no block.
func TestInstructionsSkippedNoteDerived(t *testing.T) {
	w := clientconfig.WorkspaceBinding{Path: "r", KBs: []string{"kb-a"}, Derived: true}
	got := instructionsSkippedNote("codex", w, "AGENTS.md")
	if !strings.Contains(got, "--kb kb-a --instructions tracked`") {
		t.Errorf("%q", got)
	}
}

// A derived binding keeps the block of a file that came to be tracked.
func TestSync_DerivedKeepsTrackedBlock(t *testing.T) {
	repo := cloneOf(t, "example.com/owner/r")
	e := &instrEnv{t: t, provider: "codex", repo: repo, target: t.TempDir(), cfg: workspaceScoped("codex", "kb-a")}
	e.cfg.SetDerived(clientconfig.DerivedState{Bindings: map[string][]clientconfig.DerivedBinding{"codex": {{Path: repo, KBs: []string{"kb-a"}}}}})
	e.cfg.AcceptAllPending()
	e.sync()
	if !e.hasBlock("AGENTS.md") {
		t.Fatalf("no block: %q", e.read("AGENTS.md"))
	}
	gitIn(t, repo, "add", "-f", "AGENTS.md")
	before := e.read("AGENTS.md")
	e.sync()
	if got := e.read("AGENTS.md"); got != before {
		t.Errorf("tracked AGENTS.md edited: %q", got)
	}
}

// A block that is the override line alone has no lock entry: it still moves,
// and a teammate's block in the standard file stays.
func TestSync_RebindMovesOverrideOnlyBlock(t *testing.T) {
	repo := cloneOf(t, "example.com/owner/r", "CLAUDE.md")
	e := newInstrEnv(t, "claude", clientconfig.InstructionsTracked, repo)
	e.noKB = true
	bind := func(mode string) {
		if err := e.cfg.BindWorkspaceWith("claude", repo, []string{"kb-a"}, clientconfig.BindOptions{Isolated: true, Instructions: mode}); err != nil {
			t.Fatal(err)
		}
		e.sync()
	}
	const marker = "cartographer:instructions:begin"
	has := func(rel string) bool { return strings.Contains(e.read(rel), marker) }
	bind(clientconfig.InstructionsTracked)
	if !has("CLAUDE.md") {
		t.Fatalf("no override block: %q", e.read("CLAUDE.md"))
	}
	bind(clientconfig.InstructionsLocal)
	if has("CLAUDE.md") || !has("CLAUDE.local.md") {
		t.Fatalf("not moved: %q %q", e.read("CLAUDE.md"), e.read("CLAUDE.local.md"))
	}
	foreign := teamRules + "<!-- cartographer:instructions:begin -->\nteammate\n<!-- cartographer:instructions:end -->\n"
	if err := os.WriteFile(filepath.Join(repo, "CLAUDE.md"), []byte(foreign), 0o644); err != nil {
		t.Fatal(err)
	}
	bind(clientconfig.InstructionsNone)
	if e.read("CLAUDE.md") != foreign || has("CLAUDE.local.md") {
		t.Errorf("none: %q %q", e.read("CLAUDE.md"), e.read("CLAUDE.local.md"))
	}
}

// A held region rendered for an untracked file never enters a tracked one.
func TestSync_HeldRegionNotCopiedIntoTrackedFile(t *testing.T) {
	e := newInstrEnv(t, "claude", clientconfig.InstructionsLocal, cloneOf(t, "example.com/owner/r", "CLAUDE.md"))
	e.sync()
	e.bind(clientconfig.InstructionsTracked)
	e.held = []string{"kb-a"}
	e.sync()
	if got := e.read("CLAUDE.md"); got != teamRules {
		t.Errorf("CLAUDE.md:\n%s", got)
	}
	e.held = nil
	e.sync()
	if !e.hasBlock("CLAUDE.md") {
		t.Errorf("block not back once the KB mounts: %q", e.read("CLAUDE.md"))
	}
}

// A held KB's block stays when nothing is written instead.
func TestSync_HeldBlockStaysUnderNone(t *testing.T) {
	e := newInstrEnv(t, "claude", clientconfig.InstructionsTracked, cloneOf(t, "example.com/owner/r", "CLAUDE.md"))
	e.sync()
	e.bind(clientconfig.InstructionsNone)
	e.held = []string{"kb-a"}
	for range 2 {
		e.sync()
		if !e.hasBlock("CLAUDE.md") {
			t.Fatalf("held block removed: %q", e.read("CLAUDE.md"))
		}
	}
	e.held = nil
	e.sync()
	if e.hasBlock("CLAUDE.md") {
		t.Errorf("block stays once the KB mounts: %q", e.read("CLAUDE.md"))
	}
}

// A block kept for a held KB is still one written under `tracked`: it leaves
// once the KB mounts again.
func TestSync_RebindToLocalWhileHeldThenMounted(t *testing.T) {
	e := newInstrEnv(t, "codex", clientconfig.InstructionsTracked, cloneOf(t, "example.com/owner/r", "AGENTS.md"))
	e.sync()
	e.bind(clientconfig.InstructionsLocal)
	e.held = []string{"kb-a"}
	for range 2 {
		e.sync()
		if !e.hasBlock("AGENTS.md") {
			t.Fatalf("held region lost: %q", e.read("AGENTS.md"))
		}
	}
	e.held = nil
	e.sync()
	if got := e.read("AGENTS.md"); got != teamRules {
		t.Errorf("AGENTS.md = %q", got)
	}
}
