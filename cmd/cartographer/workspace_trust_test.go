package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
)

// trustHome sets up a home with a client config and a workspace folder, the
// way `connect` would have left them. Returns home and the canonical folder.
func trustHome(t *testing.T) (home, ws string) {
	t.Helper()
	h, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", h)
	t.Setenv("USERPROFILE", h)
	cfg := clientconfig.Default()
	cfg.ServerURL = deadServerURL(t) // bind asks the server which KBs it mounts
	cfg.KnownKBs = []string{"kb-a"}
	cfg.Agents = []string{"codex"} // bind refuses a provider that is not connected (#1304)
	if err := clientconfig.Save(h, cfg); err != nil {
		t.Fatal(err)
	}
	w, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return h, w
}

func trustStatus(t *testing.T, home string) []workspaceStatus {
	t.Helper()
	cfg, err := clientconfig.Load(home)
	if err != nil {
		t.Fatal(err)
	}
	return workspaceStatuses(cfg, "codex", home)
}

func TestWorkspaceBindCodexTrust(t *testing.T) {
	home, ws := trustHome(t)
	cfgPath := provisioning.CodexConfigPath(home)
	var code int
	out := withStdout(t, func() { code = cmdWorkspaceBind([]string{"codex", ws, "--kb", "kb-a", "--trust"}) })
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	if !provisioning.CodexProjectTrusted(cfgPath, ws) {
		t.Fatal("the folder is not trusted after --trust")
	}
	if st := trustStatus(t, home); len(st) != 1 || st[0].State != "ok" {
		t.Errorf("status after --trust: %+v", st)
	}
	// Twice: one table.
	before, _ := os.ReadFile(cfgPath)
	out = withStdout(t, func() { code = cmdWorkspaceBind([]string{"codex", ws, "--kb", "kb-a", "--trust"}) })
	after, _ := os.ReadFile(cfgPath)
	if code != 0 || string(before) != string(after) || !strings.Contains(out, "already trusted") {
		t.Errorf("second --trust: code=%d out=%q changed=%v", code, out, string(before) != string(after))
	}
	if n := strings.Count(string(after), "[projects."); n != 1 {
		t.Errorf("%d project tables", n)
	}
	// Unbind leaves the table alone and does not mention trust.
	out = withStdout(t, func() { code = cmdWorkspaceUnbind([]string{"codex", ws}) })
	if code != 0 || strings.Contains(out, "trusted") {
		t.Errorf("unbind: code=%d out=%q", code, out)
	}
	if now, _ := os.ReadFile(cfgPath); string(now) != string(after) {
		t.Error("unbind changed the Codex config")
	}
}

func TestWorkspaceBindCodexWithoutTrustPrintsTheLine(t *testing.T) {
	home, ws := trustHome(t)
	cfgPath := provisioning.CodexConfigPath(home)
	orig := "model = \"o3\"\n"
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, []byte(orig), 0o600); err != nil {
		t.Fatal(err)
	}
	var code int
	out := withStdout(t, func() { code = cmdWorkspaceBind([]string{"codex", ws, "--kb", "kb-a"}) })
	if code != 0 || !strings.Contains(out, provisioning.ManualLine(ws)) {
		t.Errorf("code=%d out=%q", code, out)
	}
	if b, _ := os.ReadFile(cfgPath); string(b) != orig {
		t.Error("bind without the flag wrote to the Codex config")
	}
	st := trustStatus(t, home)
	if len(st) != 1 || st[0].State != "inactive" || !strings.Contains(st[0].Detail, "--trust") {
		t.Errorf("status: %+v", st)
	}
	// Once trusted, the hint is gone.
	if _, err := provisioning.TrustCodexProject(cfgPath, ws); err != nil {
		t.Fatal(err)
	}
	out = withStdout(t, func() { cmdWorkspaceBind([]string{"codex", ws, "--kb", "kb-a"}) })
	if strings.Contains(out, "trust_level") {
		t.Errorf("hint printed for a trusted folder: %q", out)
	}
}

func TestWorkspaceBindTrustOnAnotherProviderIsAUsageError(t *testing.T) {
	home, ws := trustHome(t)
	var code int
	errOut := withStderr(t, func() { code = cmdWorkspaceBind([]string{"claude", ws, "--kb", "kb-a", "--trust"}) })
	if code != 2 || !strings.Contains(errOut, "claude") {
		t.Errorf("code=%d err=%q", code, errOut)
	}
	cfg, _ := clientconfig.Load(home)
	if len(cfg.WorkspaceBindings("claude")) != 0 {
		t.Error("the workspace was bound despite the usage error")
	}
}

func TestWorkspaceBindTrustRefusalKeepsTheBinding(t *testing.T) {
	home, ws := trustHome(t)
	cfgPath := provisioning.CodexConfigPath(home)
	orig := "[projects.\"" + ws + "\"]\ntrust_level = \"untrusted\"\n"
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, []byte(orig), 0o600); err != nil {
		t.Fatal(err)
	}
	var code int
	errOut := withStderr(t, func() { code = cmdWorkspaceBind([]string{"codex", ws, "--kb", "kb-a", "--trust"}) })
	if code == 0 || !strings.Contains(errOut, "binding was saved") || !strings.Contains(errOut, "trust_level = \"trusted\"") {
		t.Errorf("code=%d err=%q", code, errOut)
	}
	if b, _ := os.ReadFile(cfgPath); string(b) != orig {
		t.Error("an explicit untrusted was overridden")
	}
	cfg, _ := clientconfig.Load(home)
	if len(cfg.WorkspaceBindings("codex")) != 1 {
		t.Error("the binding was not saved")
	}
}

func TestDerivedBindingIsInactiveWithTheLine(t *testing.T) {
	home, ws := trustHome(t)
	cfg := workspaceScoped("codex", "kb-a")
	cfg.SetDerived(clientconfig.DerivedState{Bindings: map[string][]clientconfig.DerivedBinding{"codex": {{Path: ws, KBs: []string{"kb-a"}}}}})
	cfg.AcceptAllPending()
	st := workspaceStatuses(cfg, "codex", home)
	if len(st) != 1 || st[0].State != "inactive" || !strings.Contains(st[0].Detail, "trust_level = \"trusted\"") {
		t.Errorf("status: %+v", st)
	}
	if _, err := os.Stat(provisioning.CodexConfigPath(home)); err == nil {
		t.Error("a derived binding wrote the Codex config")
	}
}

func TestUntrustedCodexTextMatchesTheBinding(t *testing.T) {
	home, ws := trustHome(t)
	cmdLine := "cartographer workspace bind codex " + ws

	// --no-kb: the command offered is --no-kb, never an empty --kb.
	withStdout(t, func() { cmdWorkspaceBind([]string{"codex", ws, "--no-kb"}) })
	st := trustStatus(t, home)
	if len(st) != 1 || !strings.Contains(st[0].Detail, cmdLine+" --no-kb --trust") || strings.Contains(st[0].Detail, "--kb ") {
		t.Errorf("no-kb detail: %+v", st)
	}

	// doctor says the same, with the fix pointing at the prompt or the table.
	cfg, err := clientconfig.Load(home)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, f := range checkWorkspaceProjections(home, cfg, []string{"codex"}) {
		if f.Path == ws {
			found = true
			if !strings.Contains(f.Message, cmdLine+" --no-kb --trust") || !strings.Contains(f.Fix, "prompt") {
				t.Errorf("doctor finding: %+v", f)
			}
		}
	}
	if !found {
		t.Error("doctor reported nothing for the untrusted codex workspace")
	}

	// A derived binding is never offered `workspace bind`.
	dcfg := workspaceScoped("codex", "kb-a")
	dcfg.SetDerived(clientconfig.DerivedState{Bindings: map[string][]clientconfig.DerivedBinding{"codex": {{Path: ws, KBs: []string{"kb-a"}}}}})
	dcfg.AcceptAllPending()
	ds := workspaceStatuses(dcfg, "codex", home)
	if len(ds) != 1 || strings.Contains(ds[0].Detail, "workspace bind") || !strings.Contains(ds[0].Detail, "trust_level") {
		t.Errorf("derived detail: %+v", ds)
	}
	for _, f := range checkWorkspaceProjections(home, dcfg, []string{"codex"}) {
		if strings.Contains(f.Message, "workspace bind") || strings.Contains(f.Fix, "workspace bind") {
			t.Errorf("doctor suggests bind for a derived binding: %+v", f)
		}
	}
}

// The argument errors of `workspace` name what is wrong (exit 2), and the
// unbind of a derived binding changes and claims nothing.
func TestWorkspaceArgumentErrorsAndDerivedUnbind(t *testing.T) {
	home, ws := trustHome(t)
	var code int
	errOut := withStderr(t, func() { code = cmdWorkspaceBind([]string{"codex", ws, "--kb"}) })
	if code != 2 || !strings.Contains(errOut, "--kb needs a value") {
		t.Errorf("bind --kb last: code=%d err=%q", code, errOut)
	}
	errOut = withStderr(t, func() { code = cmdWorkspaceList([]string{"typo"}) })
	if code != 2 || !strings.Contains(errOut, `unknown provider "typo"`) {
		t.Errorf("list typo: code=%d err=%q", code, errOut)
	}
	errOut = withStderr(t, func() { code = cmdWorkspaceResolve([]string{"--provider", "typo", ws}) })
	if code != 2 || !strings.Contains(errOut, `unknown provider "typo"`) {
		t.Errorf("resolve typo: code=%d err=%q", code, errOut)
	}

	cfg, err := clientconfig.Load(home)
	if err != nil {
		t.Fatal(err)
	}
	state := clientconfig.DerivedState{Bindings: map[string][]clientconfig.DerivedBinding{"codex": {{Path: ws, Remote: "example.com/owner/r", KBs: []string{"kb-a"}}}}}
	if err := clientconfig.SaveDerived(home, state); err != nil {
		t.Fatal(err)
	}
	if err := clientconfig.SaveConsent(home, []clientconfig.DerivedConsent{{KB: "kb-a", Path: ws, Remote: "example.com/owner/r"}}); err != nil {
		t.Fatal(err)
	}
	if err := cfg.SetWorkspaceScope("codex", clientconfig.ScopeWorkspace); err != nil {
		t.Fatal(err)
	}
	if err := clientconfig.Save(home, cfg); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(clientconfig.Path(home))
	var out string
	errOut = withStderr(t, func() { out = withStdout(t, func() { code = cmdWorkspaceUnbind([]string{"codex", ws}) }) })
	after, _ := os.ReadFile(clientconfig.Path(home))
	if code == 0 || out != "" || !strings.Contains(errOut, "nothing to unbind") || string(before) != string(after) {
		t.Errorf("derived unbind: code=%d out=%q err=%q changed=%v", code, out, errOut, string(before) != string(after))
	}
}

// A workspace projection directory that is a symlink is refused by apply
// (D148): doctor names it, as it does for the global roots.
func TestDoctorFlagsSymlinkedWorkspaceProjectionRoot(t *testing.T) {
	home := t.TempDir()
	ws := t.TempDir()
	elsewhere := t.TempDir()
	if err := os.MkdirAll(filepath.Join(ws, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(ws, ".claude", "skills")
	if err := os.Symlink(elsewhere, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	cfg := workspaceScoped("claude", "kb-a")
	cfg.SetDerived(clientconfig.DerivedState{Bindings: map[string][]clientconfig.DerivedBinding{"claude": {{Path: ws, KBs: []string{"kb-a"}}}}})
	cfg.AcceptAllPending()
	var found bool
	for _, f := range checkWorkspaceProjections(home, cfg, []string{"claude"}) {
		if f.Check == "symlink" && f.Path == link {
			found = true
		}
	}
	if !found {
		t.Errorf("no symlink finding naming %s", link)
	}
}

func TestWorkspaceBindWorktreesFlagIsStoredAndListed(t *testing.T) {
	home, ws := trustHome(t)
	var code int
	out := withStdout(t, func() { code = cmdWorkspaceBind([]string{"codex", ws, "--kb", "kb-a", "--worktrees"}) })
	if code != 0 || !strings.Contains(out, "(and its linked worktrees)") {
		t.Fatalf("code=%d out=%q", code, out)
	}
	cfg, _ := clientconfig.Load(home)
	if b := cfg.WorkspaceBindings("codex"); len(b) != 1 || !b[0].Worktrees {
		t.Fatalf("binding: %+v", b)
	}
	out = withStdout(t, func() { cmdWorkspaceList([]string{"codex"}) })
	if !strings.Contains(out, "[worktrees]") {
		t.Errorf("list does not show the flag: %q", out)
	}
	out = withStdout(t, func() { code = cmdWorkspaceBind([]string{"codex", ws, "--kb", "kb-a"}) })
	cfg, _ = clientconfig.Load(home)
	if b := cfg.WorkspaceBindings("codex"); len(b) != 1 || b[0].Worktrees || strings.Contains(out, "worktrees") {
		t.Fatalf("rebind without the flag: %+v out=%q", b, out)
	}
}
