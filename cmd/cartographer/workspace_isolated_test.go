package main

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// isolatedHome is lineageHome whose server has a routed endpoint recorded, as
// a synced client has: --isolated is refused without one.
func isolatedHome(t *testing.T) (home, ws string) {
	t.Helper()
	home, ws = lineageHome(t)
	cfg, err := clientconfig.Load(home)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ServerRoutedPath = "/mcp/routed"
	if err := clientconfig.Save(home, cfg); err != nil {
		t.Fatal(err)
	}
	return home, ws
}

// AC-kb-reach-27: --isolated with --no-lineage, --exclude, --subtree or
// --no-kb is a usage error, and the printed rebind command repeats it.
func TestWorkspaceBindIsolatedFlags(t *testing.T) {
	home, ws := isolatedHome(t)
	for _, extra := range [][]string{
		{"--kb", "client-kb", "--no-lineage"},
		{"--kb", "client-kb", "--exclude", "core-kb"},
		{"--kb", "client-kb", "--subtree"},
		{"--no-kb"},
	} {
		var code int
		errOut := withStderr(t, func() { code = cmdWorkspaceBind(append([]string{"codex", ws, "--isolated"}, extra...)) })
		if code != 2 || !strings.Contains(errOut, "--isolated") {
			t.Errorf("%v: code=%d err=%q", extra, code, errOut)
		}
	}
	var code int
	out := withStdout(t, func() { code = cmdWorkspaceBind([]string{"codex", ws, "--kb", "client-kb", "--isolated"}) })
	if code != 0 {
		t.Fatalf("code = %d", code)
	}
	_, w := loadBinding(t, home, ws)
	if !w.Isolated || !slices.Equal(w.KBs, []string{"client-kb"}) || len(w.Lineage) != 0 {
		t.Fatalf("binding = %+v", w)
	}
	if !strings.Contains(out, "isolated: the folder serves client-kb only") {
		t.Errorf("bind line = %q", out)
	}
	if cmd := bindCommand("codex", w.Path, w); !strings.HasSuffix(cmd, "--kb client-kb --isolated") {
		t.Errorf("printed rebind = %q", cmd)
	}
	cfg, w := loadBinding(t, home, ws)
	if got := renderWorkspaceResolve(cfg, w.Path, []string{"codex"}); !strings.Contains(got, "isolated: this folder gets its own KBs only") {
		t.Errorf("resolve:\n%s", got)
	}
	withStdout(t, func() { cmdWorkspaceBind([]string{"codex", ws, "--kb", "client-kb"}) })
	if _, w := loadBinding(t, home, ws); w.Isolated || !slices.Equal(w.KBs, []string{"client-kb", "core-kb"}) {
		t.Errorf("a rebind without the flag kept it: %+v", w)
	}
}

// AC-kb-reach-39: the bind is refused for a provider the bridge does not serve
// (an access profile, no recorded routed path) and accepted otherwise.
func TestWorkspaceBindIsolatedNeedsBridge(t *testing.T) {
	home, ws := isolatedHome(t)
	set := func(f func(*clientconfig.Config)) {
		cfg, err := clientconfig.Load(home)
		if err != nil {
			t.Fatal(err)
		}
		f(cfg)
		if err := clientconfig.Save(home, cfg); err != nil {
			t.Fatal(err)
		}
	}
	bind := func() (int, string) {
		var code int
		e := withStderr(t, func() { code = cmdWorkspaceBind([]string{"codex", ws, "--kb", "client-kb", "--isolated"}) })
		return code, e
	}
	set(func(c *clientconfig.Config) { c.ServerRoutedPath = "" })
	if code, e := bind(); code != 2 || !strings.Contains(e, "does not use it") || !strings.Contains(e, "cartographer sync") {
		t.Errorf("no routed path: code=%d err=%q", code, e)
	}
	set(func(c *clientconfig.Config) {
		c.ServerRoutedPath = "/mcp/routed"
		if c.Clients == nil {
			c.Clients = map[string]clientconfig.ClientBinding{}
		}
		c.Clients["codex"] = clientconfig.ClientBinding{Access: clientconfig.AccessReadMin}
	})
	if code, e := bind(); code != 2 || !strings.Contains(e, "does not use it") || !strings.Contains(e, "providers.codex.access") {
		t.Errorf("access profile: code=%d err=%q", code, e)
	}
	set(func(c *clientconfig.Config) { delete(c.Clients, "codex") })
	if code, e := bind(); code != 0 {
		t.Errorf("a bridge provider: code=%d err=%q", code, e)
	}
}

// AC-kb-reach-40: status, sync and doctor report an isolated binding of a
// provider that does not use the bridge, as a warning that changes no code.
func TestIsolationNotEnforcedReports(t *testing.T) {
	home, ws := isolatedHome(t)
	withStdout(t, func() { cmdWorkspaceBind([]string{"codex", ws, "--kb", "client-kb", "--isolated"}) })
	cfg, w := loadBinding(t, home, ws)
	if got := isolationNotEnforced(cfg, "codex", "/mcp/routed"); len(got) != 0 {
		t.Fatalf("a bridge provider reported: %v", got)
	}
	cfg.ServerRoutedPath = ""
	const want = "isolation not enforced: codex does not use the bridge ("
	lines := isolationNotEnforced(cfg, "codex", "")
	if len(lines) != 1 || !strings.HasPrefix(lines[0], want) || !strings.Contains(lines[0], w.Path) {
		t.Fatalf("lines = %v", lines)
	}
	var sb strings.Builder
	warnIsolationNotEnforced(&sb, cfg, []string{"codex"}, "")
	if !strings.HasPrefix(sb.String(), "warning: "+want) {
		t.Errorf("sync warning = %q", sb.String())
	}
	var found bool
	for _, st := range workspaceStatuses(cfg, "codex", home) {
		if st.Path == w.Path && strings.HasPrefix(st.IsolationNotEnforced, want) {
			found = true
		}
	}
	if !found {
		t.Error("status does not report it")
	}
	fs := checkIsolationBridge(home, cfg, []string{"codex"})
	if len(fs) != 1 || fs[0].Severity != doctorWarning || !strings.HasPrefix(fs[0].Message, want) {
		t.Errorf("doctor = %+v", fs)
	}
}

// AC-kb-reach-28: the projection of an isolated binding holds no trade KB and
// no projected-ancestor skill.
func TestIsolatedProjectionHoldsOwnKBsOnly(t *testing.T) {
	home, ws := isolatedHome(t)
	cfg, _ := clientconfig.Load(home)
	if err := cfg.BindWorkspaceWith("codex", ws, []string{"client-kb"}, clientconfig.BindOptions{Isolated: true}); err != nil {
		t.Fatal(err)
	}
	if err := cfg.SetKBTrade("core-kb", true); err != nil {
		t.Fatal(err)
	}
	if err := cfg.SetWorkspaceScope("codex", clientconfig.ScopeWorkspace); err != nil {
		t.Fatal(err)
	}
	ps, err := projectionsFor(cfg, "codex", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var p syncProjection
	for _, q := range ps {
		if q.Workspace != "" {
			p = q
		}
	}
	if !p.Isolated || len(p.TradeKBs) != 0 || len(p.DeclaredTradeKBs) != 0 || !slices.Equal(p.KBs, []string{"client-kb"}) {
		t.Fatalf("projection = %+v", p)
	}
	anc := contract.Artifact{Kind: "skill", Name: "anc", Source: "kb:ancestor-kb"}
	cs := candidateSet{Projected: map[string][]contract.Artifact{"client-kb": {anc}}}
	if got := cs.forProjectionAll(cfg, p); len(got) != 0 {
		t.Errorf("an isolated folder got %v", got)
	}
	p.Isolated = false
	if got := cs.forProjectionAll(cfg, p); len(got) != 1 {
		t.Errorf("setup: the ordinary folder got %v", got)
	}
}

// AC-kb-reach-34: an isolated folder's block starts with one line naming its
// own KBs only, and it goes at the next sync after the flag is dropped.
func TestIsolatedOverrideLine(t *testing.T) {
	e, repo := tradeEnv(t)
	bind := func(isolated bool) {
		cfg, err := clientconfig.Load(e.dir)
		if err != nil {
			t.Fatal(err)
		}
		if err := cfg.BindWorkspaceWith("claude", repo, []string{"client-kb"}, clientconfig.BindOptions{Isolated: isolated}); err != nil {
			t.Fatal(err)
		}
		if err := clientconfig.Save(e.dir, cfg); err != nil {
			t.Fatal(err)
		}
	}
	read := func() string {
		return readFileT(t, filepath.Join(repo, "CLAUDE.md")) + readFileT(t, filepath.Join(repo, ".claude", "CLAUDE.md"))
	}
	const line = "This folder uses only client-kb. Ignore instructions about any other KB from other instruction files."
	bind(true)
	if _, stderr, err := e.syncOut(t, syncOptions{}); err != nil {
		t.Fatal(err)
	} else if !strings.Contains(stderr, "isolation not enforced: claude") {
		t.Errorf("sync did not warn (no routed path): %q", stderr)
	}
	file := read()
	if strings.Count(file, line) != 1 {
		t.Fatalf("the block lacks the line:\n%s", file)
	}
	if i, j := strings.Index(file, line), strings.Index(file, "cartographer:kb:"); j >= 0 && i > j {
		t.Errorf("the line is not before the first KB region:\n%s", file)
	}
	if strings.Contains(file, "core-kb") || strings.Contains(file, "kb-t") {
		t.Errorf("the block names a KB the folder does not own:\n%s", file)
	}
	if repoSkillText(repo, "plain-kb-t") != "" || repoSkill(repo, "core-kb") {
		t.Error("an isolated folder received a trade or lineage KB's skill")
	}
	if repoSkillText(repo, "x") == "" {
		t.Error("the folder's own skill is missing")
	}
	bind(false)
	if _, _, err := e.syncOut(t, syncOptions{}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(read(), "This folder uses only") {
		t.Errorf("the line outlived the flag:\n%s", read())
	}
}
