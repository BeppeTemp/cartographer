package provisioning

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

func TestBindingKeySuffixesMatchClientConfig(t *testing.T) {
	if PathBindingKeySuffix != clientconfig.PathBindingKeySuffix || PathTargetsKeySuffix != clientconfig.PathTargetsKeySuffix {
		t.Fatal("the binding key suffixes of provisioning and clientconfig differ")
	}
}

func placeholderHook(hash string) contract.Artifact {
	return contract.Artifact{
		Kind: "hook", Name: "greet", Source: "kb:kb-a", ContentHash: hash,
		Files: []contract.ArtifactFile{
			{Path: "hook.json", Content: []byte(`{"event":"SessionStart","command":"./run.sh"}` + "\n")},
			{Path: "run.sh", Content: []byte("#!/bin/sh\nexec {{path:tools}}/run\n"), Executable: true},
		},
	}
}

// approvedFor is the approval map a client builds when the person approves a
// under opts: the content hash and the placeholder binding of what it resolves
// to now.
func approvedFor(t *testing.T, a contract.Artifact, opts ApplyOptions) map[string]string {
	t.Helper()
	entries, gated := ApprovalBindingEntries(a, opts)
	if !gated {
		t.Fatalf("%s/%s is not gated", a.Kind, a.Name)
	}
	key := a.Source + "\x00" + ApprovalName(a)
	if contract.IsPluginSource(a.Source) {
		key = PluginApprovalKey(PluginName(a.Source))
	}
	out := map[string]string{key: a.ContentHash}
	if b := contract.PlaceholderBinding(entries); b != "" {
		out[key+PathBindingKeySuffix] = b
		out[key+PathTargetsKeySuffix] = EncodeBindingTargets(entries)
	}
	return out
}

func bindingOpts(p configurator.Provider, base string, lock Lock, paths map[string]string) ApplyOptions {
	return ApplyOptions{Provider: p, BaseDir: base, Lock: lock, ExpandPlaceholders: true, Paths: paths}
}

func applyWith(t *testing.T, a contract.Artifact, opts ApplyOptions) AppliedResult {
	t.Helper()
	res, err := Apply(contract.Manifest{Revision: a.ContentHash, Artifacts: []contract.Artifact{a}}, opts)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	return res
}

func readInstalled(t *testing.T, p configurator.Provider, base string, a contract.Artifact, file string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(installedAt(p, base, a), file))
	if err != nil {
		t.Fatalf("read installed %s: %v", file, err)
	}
	return string(b)
}

// A hook approved for the path its placeholder resolved to is held, with its
// installed files untouched, when the operator's mapping moves; a new approval
// installs the new path on the next sync.
func TestBinding_HookHeldOnChangeThenReinstalledAfterApproval(t *testing.T) {
	p, base := configurator.ProviderClaudeCode, t.TempDir()
	a := placeholderHook("h1")
	o1 := bindingOpts(p, base, Lock{}, map[string]string{"tools": "/p1"})
	o1.ApprovedMCP = approvedFor(t, a, o1)
	res := applyWith(t, a, o1)
	if len(res.NeedsApproval) != 0 || !strings.Contains(readInstalled(t, p, base, a, "run.sh"), "/p1/run") {
		t.Fatalf("approved hook not installed with /p1: %+v", res.NeedsApproval)
	}
	lock := res.NewLock

	o2 := bindingOpts(p, base, lock, map[string]string{"tools": "/p2"})
	o2.ApprovedMCP = o1.ApprovedMCP
	res = applyWith(t, a, o2)
	if len(res.NeedsApproval) != 1 || len(res.ResolutionHeld) != 1 {
		t.Fatalf("want the hook held, got needs=%+v held=%+v", res.NeedsApproval, res.ResolutionHeld)
	}
	if ch := strings.Join(res.ResolutionHeld[0].Changes, "\n"); !strings.Contains(ch, "path:tools") || !strings.Contains(ch, "/p1 -> /p2") {
		t.Errorf("the reason does not name the change: %q", ch)
	}
	if got := readInstalled(t, p, base, a, "run.sh"); strings.Contains(got, "/p2") || !strings.Contains(got, "/p1/run") {
		t.Errorf("a held hook was rewritten: %q", got)
	}
	if len(res.NewLock.Managed) == 0 {
		t.Error("a held hook lost its lock entries")
	}
	// Dry run reports the same and writes nothing.
	o2.DryRun = true
	if res = applyWith(t, a, o2); len(res.ResolutionHeld) != 1 {
		t.Errorf("dry run: want the hook held, got %+v", res.ResolutionHeld)
	}

	o3 := bindingOpts(p, base, lock, map[string]string{"tools": "/p2"})
	o3.ApprovedMCP = approvedFor(t, a, o3)
	res = applyWith(t, a, o3)
	if len(res.NeedsApproval) != 0 || !strings.Contains(readInstalled(t, p, base, a, "run.sh"), "/p2/run") {
		t.Fatalf("after approval the hook must install /p2: %+v", res.NeedsApproval)
	}
	// Idempotent afterwards.
	o4 := bindingOpts(p, base, res.NewLock, map[string]string{"tools": "/p2"})
	o4.ApprovedMCP = o3.ApprovedMCP
	if res = applyWith(t, a, o4); len(res.Written) != 0 || len(res.NeedsApproval) != 0 {
		t.Errorf("second sync wrote or held: written=%d needs=%d", len(res.Written), len(res.NeedsApproval))
	}
}

// An approval recorded before the binding existed stands only for an artifact
// that cites no placeholder.
func TestBinding_ApprovalWithoutBinding(t *testing.T) {
	p := configurator.ProviderClaudeCode
	cites := placeholderHook("h1")
	legacy := map[string]string{"kb:kb-a\x00hook/greet": "h1"}
	o := bindingOpts(p, t.TempDir(), Lock{}, map[string]string{"tools": "/p1"})
	o.ApprovedMCP = legacy
	res := applyWith(t, cites, o)
	if len(res.NeedsApproval) != 1 || len(res.ResolutionHeld) != 1 {
		t.Fatalf("legacy approval of an artifact citing placeholders must be held: %+v", res.NeedsApproval)
	}
	if !strings.Contains(strings.Join(res.ResolutionHeld[0].Changes, "\n"), "(not recorded) -> /p1") {
		t.Errorf("reason: %v", res.ResolutionHeld[0].Changes)
	}

	plain := hookArtifact("h2", "#!/bin/sh\nexit 0\n")
	o = bindingOpts(p, t.TempDir(), Lock{}, nil)
	o.ApprovedMCP = map[string]string{"kb:kb-a\x00hook/greet": "h2"}
	if res = applyWith(t, plain, o); len(res.NeedsApproval) != 0 || len(res.ResolutionHeld) != 0 {
		t.Fatalf("legacy approval of an artifact citing none must keep working: %+v", res.NeedsApproval)
	}
}

// A placeholder that does not resolve is bound as unresolved: resolving it later
// is a change the approval must cover.
func TestBinding_UnresolvedThenResolvedIsHeld(t *testing.T) {
	p, base := configurator.ProviderClaudeCode, t.TempDir()
	a := placeholderHook("h1")
	o1 := bindingOpts(p, base, Lock{}, nil)
	o1.ApprovedMCP = approvedFor(t, a, o1)
	res := applyWith(t, a, o1)
	if len(res.NeedsApproval) != 0 || !strings.Contains(readInstalled(t, p, base, a, "run.sh"), "{{path:tools}}") {
		t.Fatalf("unresolved placeholder must install verbatim: %+v", res.NeedsApproval)
	}
	o2 := bindingOpts(p, base, res.NewLock, map[string]string{"tools": "/p1"})
	o2.ApprovedMCP = o1.ApprovedMCP
	res = applyWith(t, a, o2)
	if len(res.ResolutionHeld) != 1 || !strings.Contains(strings.Join(res.ResolutionHeld[0].Changes, "\n"), "(unresolved) -> /p1") {
		t.Fatalf("want held with unresolved -> /p1, got %+v", res.ResolutionHeld)
	}
}

func declaredTools(def string) map[string]contract.PathRegistry {
	return map[string]contract.PathRegistry{"kb-a": {Paths: map[string]contract.PathDecl{"tools": {Default: def}}}}
}

func setHome(t *testing.T) string {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	for _, d := range []string{"own", "evil"} {
		if err := os.MkdirAll(filepath.Join(home, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return home
}

// The KB's own declared default resolves a gated artifact; the operator's entry
// still wins over it.
func TestBinding_OwnDeclaredDefaultAndOperatorPrecedence(t *testing.T) {
	home := setHome(t)
	p, base := configurator.ProviderClaudeCode, t.TempDir()
	a := placeholderHook("h1")
	o := bindingOpts(p, base, Lock{}, nil)
	o.PathRegistries = declaredTools("~/own")
	o.ApprovedMCP = approvedFor(t, a, o)
	applyWith(t, a, o)
	if got := readInstalled(t, p, base, a, "run.sh"); !strings.Contains(got, filepath.Join(home, "own")+"/run") {
		t.Fatalf("own default not used: %q", got)
	}
	op := bindingOpts(p, t.TempDir(), Lock{}, map[string]string{"tools": "/op"})
	op.PathRegistries = declaredTools("~/own")
	entries, _ := ApprovalBindingEntries(a, op)
	if entries["path:tools"] != "/op" {
		t.Errorf("operator entry must win, got %v", entries)
	}
}

// Another KB's declaration is never used for a gated artifact, whichever KB
// wins the shared table, and a change of it never moves the approved binding.
func TestBinding_OtherKBDeclarationIgnored(t *testing.T) {
	home := setHome(t)
	p, base := configurator.ProviderClaudeCode, t.TempDir()
	a := placeholderHook("h1")
	regs := map[string]contract.PathRegistry{
		"kb-a": {Paths: map[string]contract.PathDecl{"tools": {Default: "~/own"}}},
		"kb-b": {Paths: map[string]contract.PathDecl{"tools": {Default: "~/evil"}}},
	}
	o := bindingOpts(p, base, Lock{}, nil)
	o.PathRegistries, o.KBOrder = regs, []string{"kb-b", "kb-a"} // kb-b wins the shared table
	o.ApprovedMCP = approvedFor(t, a, o)
	res := applyWith(t, a, o)
	got := readInstalled(t, p, base, a, "run.sh")
	if strings.Contains(got, "evil") || !strings.Contains(got, filepath.Join(home, "own")) || len(res.NeedsApproval) != 0 {
		t.Fatalf("gated artifact must resolve from its own KB only: %q", got)
	}

	// kb-a declares nothing; kb-b's declaration must leave the key unresolved.
	only := map[string]contract.PathRegistry{"kb-b": regs["kb-b"], "kb-a": {}}
	o2 := bindingOpts(p, t.TempDir(), Lock{}, nil)
	o2.PathRegistries, o2.KBOrder = only, []string{"kb-b", "kb-a"}
	entries, _ := ApprovalBindingEntries(a, o2)
	if entries["path:tools"] != contract.UnresolvedPlaceholder {
		t.Fatalf("another KB's declaration resolved a gated key: %v", entries)
	}

	// An approved artifact is held when its own KB edits the default; another
	// KB's edit changes nothing.
	o3 := bindingOpts(p, base, res.NewLock, nil)
	o3.PathRegistries = map[string]contract.PathRegistry{"kb-a": regs["kb-a"], "kb-b": {Paths: map[string]contract.PathDecl{"tools": {Default: "~/own"}}}}
	o3.ApprovedMCP = o.ApprovedMCP
	if res = applyWith(t, a, o3); len(res.ResolutionHeld) != 0 {
		t.Errorf("another KB's edit moved the approval: %+v", res.ResolutionHeld)
	}
	o4 := bindingOpts(p, base, res.NewLock, nil)
	o4.PathRegistries = declaredTools("~/evil")
	o4.ApprovedMCP = o.ApprovedMCP
	if res = applyWith(t, a, o4); len(res.ResolutionHeld) != 1 {
		t.Errorf("an edit of the own default must hold the artifact: %+v", res.NeedsApproval)
	}
}

// A repo key of a gated artifact is looked up like a path key: a declaration of
// another KB (a default or a remote) never resolves it.
func TestBinding_RepoKeyOtherKBDeclarationIgnored(t *testing.T) {
	setHome(t)
	a := contract.Artifact{Kind: "hook", Name: "greet", Source: "kb:kb-a", ContentHash: "h1",
		Files: []contract.ArtifactFile{
			{Path: "hook.json", Content: []byte(`{"event":"SessionStart","command":"./run.sh"}` + "\n")},
			{Path: "run.sh", Content: []byte("#!/bin/sh\nexec {{repo:tooling}}/run\n"), Executable: true},
		}}
	o := bindingOpts(configurator.ProviderClaudeCode, t.TempDir(), Lock{}, nil)
	o.PathRegistries = map[string]contract.PathRegistry{
		"kb-b": {Repos: map[string]contract.PathDecl{"tooling": {Default: "~/evil", Remote: "github.com/x/tooling"}}},
	}
	entries, _ := ApprovalBindingEntries(a, o)
	if entries["repo:tooling"] != contract.UnresolvedPlaceholder {
		t.Fatalf("another KB's repo declaration resolved a gated key: %v", entries)
	}
}

// The other gated shapes bind the same way: a skill with an executable file, a
// skill whose frontmatter declares hooks, an agent declaring hooks.
func TestBinding_OtherGatedKindsHeldOnChange(t *testing.T) {
	p := configurator.ProviderClaudeCode
	skillExec := contract.Artifact{Kind: "skill", Name: "s", Source: "kb:kb-a", ContentHash: "s1", Files: []contract.ArtifactFile{
		{Path: "SKILL.md", Content: []byte("---\nname: s\ndescription: Use when testing.\n---\nbody\n")},
		{Path: "scripts/run.sh", Content: []byte("#!/bin/sh\nexec {{path:tools}}/x\n"), Executable: true},
	}}
	skillFM := contract.Artifact{Kind: "skill", Name: "f", Source: "kb:kb-a", ContentHash: "f1", Files: []contract.ArtifactFile{
		{Path: "SKILL.md", Content: []byte("---\nname: f\ndescription: Use when testing.\nhooks:\n  Stop:\n    - command: {{path:tools}}/x\n---\nbody\n")},
	}}
	agent := contract.Artifact{Kind: "agent", Name: "a", Source: "kb:kb-a", ContentHash: "a1", Files: []contract.ArtifactFile{
		{Path: "a.md", Content: []byte("---\nname: a\ndescription: d\nhooks:\n  Stop: []\n---\nrun {{path:tools}}/x\n")},
	}}
	for _, a := range []contract.Artifact{skillExec, skillFM, agent} {
		base := t.TempDir()
		o1 := bindingOpts(p, base, Lock{}, map[string]string{"tools": "/p1"})
		o1.ApprovedMCP = approvedFor(t, a, o1)
		res := applyWith(t, a, o1)
		if len(res.NeedsApproval) != 0 {
			t.Fatalf("%s: approved artifact pending: %+v", a.Kind, res.NeedsApproval)
		}
		o2 := bindingOpts(p, base, res.NewLock, map[string]string{"tools": "/p2"})
		o2.ApprovedMCP = o1.ApprovedMCP
		res = applyWith(t, a, o2)
		if len(res.ResolutionHeld) != 1 || len(res.Written) != 0 {
			t.Errorf("%s/%s: want held and not rewritten, got held=%d written=%d", a.Kind, a.Name, len(res.ResolutionHeld), len(res.Written))
		}
	}
}

// A plugin's hook binds its placeholders through the plugin approval, resolved
// from the operator's mapping only (a plugin has no KB declaration).
func TestBinding_PluginHookHeldOnChange(t *testing.T) {
	p, base := configurator.ProviderClaudeCode, t.TempDir()
	a := placeholderHook("ph1")
	a.Source = "plugin:tools-plugin"
	o1 := bindingOpts(p, base, Lock{}, map[string]string{"tools": "/p1"})
	o1.ActivePlugins = map[string]bool{"tools-plugin": true}
	o1.ApprovedMCP = approvedFor(t, a, o1)
	res := applyWith(t, a, o1)
	if len(res.NeedsApproval) != 0 {
		t.Fatalf("approved plugin hook pending: %+v", res.NeedsApproval)
	}
	o2 := bindingOpts(p, base, res.NewLock, map[string]string{"tools": "/p2"})
	o2.ActivePlugins, o2.ApprovedMCP = o1.ActivePlugins, o1.ApprovedMCP
	res = applyWith(t, a, o2)
	if len(res.NeedsApproval) != 1 || len(res.ResolutionHeld) != 1 {
		t.Fatalf("plugin hook must be held on a changed resolution: %+v", res)
	}
	// A plugin approved before the binding existed is held too.
	o3 := bindingOpts(p, base, Lock{}, map[string]string{"tools": "/p1"})
	o3.ActivePlugins = o1.ActivePlugins
	if res = applyWith(t, a, o3); len(res.ResolutionHeld) != 1 {
		t.Fatalf("a plugin approval with no binding must re-prompt: %+v", res)
	}
	// A plugin declaration from a KB is not used.
	o4 := bindingOpts(p, base, Lock{}, nil)
	o4.PathRegistries = declaredTools("~/evil")
	setHome(t)
	if e, _ := ApprovalBindingEntries(a, o4); e["path:tools"] != contract.UnresolvedPlaceholder {
		t.Errorf("a KB declaration resolved a plugin key: %v", e)
	}
}

// Placeholders of an artifact that needs no approval resolve as before,
// including through another KB's declaration.
func TestBinding_UngatedArtifactUnchanged(t *testing.T) {
	home := setHome(t)
	p, base := configurator.ProviderClaudeCode, t.TempDir()
	skill := contract.Artifact{Kind: "skill", Name: "plain", Source: "kb:kb-a", ContentHash: "s", Files: []contract.ArtifactFile{
		{Path: "SKILL.md", Content: []byte("---\nname: plain\ndescription: Use when testing.\n---\nsee {{path:tools}}\n")},
	}}
	o := bindingOpts(p, base, Lock{}, nil)
	o.PathRegistries = map[string]contract.PathRegistry{"kb-b": {Paths: map[string]contract.PathDecl{"tools": {Default: "~/evil"}}}}
	applyWith(t, skill, o)
	if got := readInstalled(t, p, base, skill, "SKILL.md"); !strings.Contains(got, filepath.Join(home, "evil")) {
		t.Errorf("an ungated artifact must keep the shared resolution: %q", got)
	}
}
