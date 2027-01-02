package provisioning_test

// Round-trip test for the complete prune (D63, WP7): connect (MCP config + bootstrap
// hook + skill/agent/hook/instructions from the KB manifest, for every provider) →
// disconnect (configurator.Remove + provisioning.PruneManaged on the whole
// lockfile) must bring targetDir back exactly to its initial state, with only two
// documented exceptions:
//
//   - provisioning's own root directories (.claude, .codex, .copilot and the
//     others listed in configurator.RootDirs in
//     provisioning.go) are never removed even if they end up empty: they are
//     deliberate boundaries, not a residue of this feature (they could hold
//     other content, not managed by Cartographer, in a real system);
//   - .claude.json is NEVER deleted (it's Claude Code's shared state):
//     it stays on disk, but reduced to "{}" once just the "cartographer"
//     entry is removed — it wasn't there at the start, so it too is a residue
//     accepted by construction (see the absolute rule in configurator.Remove).
//
// Every other file/directory created by connect must disappear: skill/agent/hook/
// instructions materialized for claude/codex/kiro/opencode, the entries in
// settings.json/config.toml, the OpenCode plugins, the kiro/opencode MCP configs.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// walkAll returns every path under root (files and directories, root excluded),
// relative to root, sorted — used to snapshot a directory tree before/after the
// connect→disconnect round trip.
func walkAll(t *testing.T, root string) []string {
	t.Helper()
	var paths []string
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if path == root {
			return nil
		}
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return relErr
		}
		paths = append(paths, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	sort.Strings(paths)
	return paths
}

func TestRoundTrip_ConnectDisconnect_NessunResiduo(t *testing.T) {
	targetDir := t.TempDir()

	// --- Initial state: pre-existing user files, untouched by Cartographer ---
	claudeSettingsPath := filepath.Join(targetDir, ".claude", "settings.json")
	if err := os.MkdirAll(filepath.Dir(claudeSettingsPath), 0o755); err != nil {
		t.Fatal(err)
	}
	userSettings := `{"model":"opus","permissions":{"allow":["Bash(ls:*)"]}}`
	if err := os.WriteFile(claudeSettingsPath, []byte(userSettings), 0o644); err != nil {
		t.Fatal(err)
	}

	codexConfigPath := filepath.Join(targetDir, ".codex", "config.toml")
	if err := os.MkdirAll(filepath.Dir(codexConfigPath), 0o755); err != nil {
		t.Fatal(err)
	}
	userCodexConfig := "# my config\nmodel = \"gpt-5.3-codex\"\n"
	if err := os.WriteFile(codexConfigPath, []byte(userCodexConfig), 0o644); err != nil {
		t.Fatal(err)
	}

	initialSnapshot := walkAll(t, targetDir)

	// --- KB with skill + agent + hook ---
	kbRoot := t.TempDir()
	skillDir := filepath.Join(kbRoot, "skills", "roundtrip-skill")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"),
		[]byte("---\nname: roundtrip-skill\ndescription: Round-trip test skill\n---\nBody.\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	agentsDir := filepath.Join(kbRoot, "agents")
	if err := os.MkdirAll(agentsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agentsDir, "roundtrip-agent.md"),
		[]byte("---\ndescription: Round-trip test agent\n---\nBody agent.\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	hookDir := filepath.Join(kbRoot, "hooks", "roundtrip-hook")
	if err := os.MkdirAll(hookDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hookDir, "hook.json"),
		[]byte(`{"event":"PostToolUse","command":"./notify.sh"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hookDir, "notify.sh"), []byte("#!/bin/sh\necho ok\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	mcpDir := filepath.Join(kbRoot, "mcp")
	if err := os.MkdirAll(mcpDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mcpDir, "roundtrip-mcp.json"),
		[]byte(`{"type":"http","url":"https://roundtrip.example.com/mcp","headers":{"Authorization":"Bearer ${ROUNDTRIP_TOKEN}"}}`), 0o644); err != nil {
		t.Fatal(err)
	}

	m, err := contract.BuildManifest(nil, map[string]string{"kb": kbRoot}, contract.BuildOptions{})
	if err != nil {
		t.Fatalf("BuildManifest: %v", err)
	}
	// The "mcp" kind is never signed by BuildManifest, regardless of autoTrust
	// (D69 WP5, a stricter policy than the other kinds) — simulate here the
	// operator's explicit approval to exercise the materialization/prune path
	// in the round trip.
	for i := range m.Artifacts {
		if m.Artifacts[i].Kind == "mcp" && m.Artifacts[i].Name == "roundtrip-mcp" {
			m.Artifacts[i].Signed = true
		}
	}

	providers := []configurator.Provider{
		configurator.ProviderClaudeCode,
		configurator.ProviderCodex,
		configurator.ProviderKiro,
		configurator.ProviderOpenCode,
		configurator.ProviderAntigravity,
	}
	scfg := &configurator.ServerConfig{Name: "cartographer", URL: "https://mcp.example.test/mcp"}

	// --- Connect: MCP config + bootstrap hook + manifest, same order as doConnect ---
	lockPath := filepath.Join(targetDir, provisioning.LockFileName)
	lf := provisioning.LockFile{Providers: map[string]provisioning.Lock{}}

	for _, p := range providers {
		r, err := configurator.Emit(scfg, p)
		if err != nil {
			t.Fatalf("Emit %s: %v", p, err)
		}
		if _, err := configurator.Apply([]*configurator.EmitResult{r}, targetDir, false); err != nil {
			t.Fatalf("configurator.Apply %s: %v", p, err)
		}

		lock, err := provisioning.EnsureBootstrapHook(targetDir, p, lf.ForProvider(string(p)), false)
		if err != nil {
			t.Fatalf("EnsureBootstrapHook %s: %v", p, err)
		}
		lf.SetProvider(string(p), lock)

		res, err := provisioning.Apply(m, provisioning.ApplyOptions{
			KBRoots:       map[string]string{"kb": kbRoot},
			Provider:      p,
			BaseDir:       targetDir,
			Lock:          lf.ForProvider(string(p)),
			SkipLockWrite: true,
		})
		if err != nil {
			t.Fatalf("provisioning.Apply %s: %v", p, err)
		}
		lf.SetProvider(string(p), res.NewLock)
	}
	if err := provisioning.WriteLockFile(lockPath, lf); err != nil {
		t.Fatalf("WriteLockFile: %v", err)
	}

	// Sanity check: something must have actually been materialized,
	// otherwise the round trip would be true for the wrong reason (nothing to
	// disconnect).
	afterConnect := walkAll(t, targetDir)
	if len(afterConnect) <= len(initialSnapshot) {
		t.Fatalf("connect: expected new files/dirs to be created, snapshot unchanged: %v", afterConnect)
	}

	// --- Disconnect: same path as doDisconnect (configurator.Remove + PruneManaged) ---
	lockFile, err := provisioning.ReadLockFile(lockPath)
	if err != nil {
		t.Fatalf("ReadLockFile: %v", err)
	}
	for _, p := range providers {
		if _, err := configurator.Remove(scfg, p, targetDir, false); err != nil {
			t.Fatalf("configurator.Remove %s: %v", p, err)
		}
		lock := lockFile.ForProvider(string(p))
		if _, err := provisioning.PruneManaged(lock.Managed, targetDir, false); err != nil {
			t.Fatalf("PruneManaged %s: %v", p, err)
		}
		delete(lockFile.Providers, string(p))
	}
	if len(lockFile.Providers) == 0 {
		if err := os.Remove(lockPath); err != nil && !os.IsNotExist(err) {
			t.Fatalf("remove lockfile: %v", err)
		}
	} else if err := provisioning.WriteLockFile(lockPath, lockFile); err != nil {
		t.Fatalf("WriteLockFile (residue): %v", err)
	}

	// --- Verify: targetDir returns to its initial state, except for the two documented exceptions ---
	finalSnapshot := walkAll(t, targetDir)

	allowedExtra := map[string]bool{
		// .claude.json: never deleted by construction (absolute rule), even
		// if reduced to "{}" once just the cartographer entry is removed.
		".claude.json": true,
	}

	initialSet := make(map[string]bool, len(initialSnapshot))
	for _, p := range initialSnapshot {
		initialSet[p] = true
	}

	var unexpected []string
	for _, p := range finalSnapshot {
		if initialSet[p] || allowedExtra[p] {
			continue
		}
		unexpected = append(unexpected, p)
	}
	if len(unexpected) > 0 {
		t.Errorf("round-trip: unexpected residue after disconnect: %v\nfull final snapshot: %v", unexpected, finalSnapshot)
	}

	// The allowed exceptions must be genuinely empty (no files inside
	// them), otherwise the prune failed to clean up something it should have.
	for _, dir := range []string{".kiro", ".opencode", ".config/opencode", ".gemini"} {
		full := filepath.Join(targetDir, dir)
		entries, err := os.ReadDir(full)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			t.Fatalf("ReadDir %s: %v", dir, err)
		}
		if len(entries) != 0 {
			t.Errorf("round-trip: %s expected empty, contains %v", dir, entries)
		}
	}

	// Every pre-existing user file survives, Cartographer content excluded.
	// .claude/settings.json: structural comparison (not byte-exact — JSON
	// re-serialization doesn't guarantee the same key order), but the
	// user keys must be intact and "hooks" (added then removed)
	// must not remain.
	gotSettings, err := os.ReadFile(claudeSettingsPath)
	if err != nil {
		t.Fatalf("settings.json disappeared: %v", err)
	}
	var gotMap, wantMap map[string]any
	if err := json.Unmarshal(gotSettings, &gotMap); err != nil {
		t.Fatalf("settings.json is not valid JSON: %v\n%s", err, gotSettings)
	}
	if err := json.Unmarshal([]byte(userSettings), &wantMap); err != nil {
		t.Fatal(err)
	}
	if _, ok := gotMap["hooks"]; ok {
		t.Errorf("settings.json: residual hooks key: %s", gotSettings)
	}
	delete(gotMap, "hooks")
	if !jsonEqual(gotMap, wantMap) {
		t.Errorf("settings.json: user content altered: got %v, want %v", gotMap, wantMap)
	}

	// .codex/config.toml: the managed blocks (mcp + hook) must be gone;
	// the user content remains (except for residual blank lines accumulated by
	// successive append/remove on blocktext, hence not byte-exact here).
	gotCodex, err := os.ReadFile(codexConfigPath)
	if err != nil {
		t.Fatalf("config.toml disappeared: %v", err)
	}
	if strings.Contains(string(gotCodex), "cartographer") {
		t.Errorf("config.toml: residual cartographer block: %s", gotCodex)
	}
	if strings.TrimSpace(string(gotCodex)) != strings.TrimSpace(userCodexConfig) {
		t.Errorf("config.toml: user content altered: got %q, want (trimmed) %q", gotCodex, userCodexConfig)
	}

	// .claude.json held only our entry: it is gone, not left as "{}" (#1269).
	claudeJSONPath := filepath.Join(targetDir, ".claude.json")
	if _, err := os.Stat(claudeJSONPath); !os.IsNotExist(err) {
		t.Errorf(".claude.json: expected removed once empty, stat err: %v", err)
	}
}

// roundTripWrittenFiles are the files the connect writes into, in the scope the
// round trips below use: the instructions file of each provider, Codex's
// config.toml (the MCP block) and its hooks.json (the bootstrap hook).
var roundTripWrittenFiles = []string{
	".claude/CLAUDE.md",
	".codex/AGENTS.md",
	".codex/config.toml",
	".codex/hooks.json",
}

// roundTripHookOn connects Claude Code and Codex into base over a KB that
// carries a hook, and disconnects them again the way doConnect and doDisconnect
// do. The hook is what makes both register in their own hooks file, the MCP
// block what fills Codex's config.toml. Between the two it checks the files
// really hold our content: a round trip over a file nothing was written into
// would prove nothing.
func roundTripHookOn(t *testing.T, base string) {
	t.Helper()
	kbRoot := t.TempDir()
	hookDir := filepath.Join(kbRoot, "hooks", "rt-hook")
	if err := os.MkdirAll(hookDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hookDir, "hook.json"),
		[]byte(`{"event":"PostToolUse","command":"./notify.sh"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hookDir, "notify.sh"), []byte("#!/bin/sh\necho ok\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	m, err := contract.BuildManifest(nil, map[string]string{"kb": kbRoot}, contract.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	providers := []configurator.Provider{configurator.ProviderClaudeCode, configurator.ProviderCodex}
	scfg := &configurator.ServerConfig{Name: "cartographer", URL: "https://mcp.example.test/mcp"}
	lf := provisioning.LockFile{Providers: map[string]provisioning.Lock{}}
	for _, p := range providers {
		r, err := configurator.Emit(scfg, p)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := configurator.Apply([]*configurator.EmitResult{r}, base, false); err != nil {
			t.Fatal(err)
		}
		lock, err := provisioning.EnsureBootstrapHook(base, p, lf.ForProvider(string(p)), false)
		if err != nil {
			t.Fatal(err)
		}
		lf.SetProvider(string(p), lock)
		res, err := provisioning.Apply(m, provisioning.ApplyOptions{KBRoots: map[string]string{"kb": kbRoot}, Provider: p, BaseDir: base, Lock: lf.ForProvider(string(p)), SkipLockWrite: true})
		if err != nil {
			t.Fatal(err)
		}
		lf.SetProvider(string(p), res.NewLock)
	}
	for _, rel := range roundTripWrittenFiles {
		data, err := os.ReadFile(filepath.Join(base, filepath.FromSlash(rel)))
		if err != nil || strings.TrimSpace(string(data)) == "" {
			t.Fatalf("connect: %s holds nothing (%v): the round trip would prove nothing", rel, err)
		}
	}
	for _, p := range providers {
		if _, err := configurator.Remove(scfg, p, base, false); err != nil {
			t.Fatal(err)
		}
		if _, err := provisioning.PruneManaged(lf.Providers[string(p)].Managed, base, false); err != nil {
			t.Fatal(err)
		}
	}
}

// AC-no-lost-data-7: a blank CLAUDE.md, AGENTS.md and config.toml, and a
// hooks.json with `{}`, were the person's files: they are still there after the
// connect and the disconnect, still hold nothing, and the ledger is gone with
// its last entry.
func TestRoundTrip_ConnectDisconnect_BlankFilesKept(t *testing.T) {
	base := t.TempDir()
	for _, rel := range roundTripWrittenFiles {
		content := ""
		if filepath.Base(rel) == "hooks.json" {
			content = "{}\n" // a hooks.json holds `{}`, never nothing at all
		}
		if err := os.MkdirAll(filepath.Join(base, filepath.Dir(rel)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(base, filepath.FromSlash(rel)), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	roundTripHookOn(t, base)
	for _, rel := range roundTripWrittenFiles {
		data, err := os.ReadFile(filepath.Join(base, filepath.FromSlash(rel)))
		if err != nil {
			t.Errorf("%s: the file that was there and empty is gone: %v", rel, err)
			continue
		}
		if filepath.Base(rel) == "hooks.json" {
			var obj map[string]any
			if err := json.Unmarshal(data, &obj); err != nil || len(obj) != 0 {
				t.Errorf("%s: expected an empty JSON object, got %q (%v)", rel, data, err)
			}
			continue
		}
		if strings.TrimSpace(string(data)) != "" {
			t.Errorf("%s: holds more than it did before the connect: %q", rel, data)
		}
	}
	if _, err := os.Stat(filepath.Join(base, configurator.CreatedLedgerName)); err == nil {
		t.Error("the ledger survived with its last entry gone")
	}
}

// AC-no-lost-data-8: with none of those files before, the same round trip leaves
// none of them: a file Cartographer created is its own and goes (D63).
func TestRoundTrip_ConnectDisconnect_CreatedFilesGone(t *testing.T) {
	base := t.TempDir()
	roundTripHookOn(t, base)
	for _, rel := range roundTripWrittenFiles {
		if _, err := os.Stat(filepath.Join(base, filepath.FromSlash(rel))); err == nil {
			t.Errorf("%s: created by the connect and left behind", rel)
		}
	}
	if _, err := os.Stat(filepath.Join(base, configurator.CreatedLedgerName)); err == nil {
		t.Error("the ledger survived with its last entry gone")
	}
}

// jsonEqual compares two JSON-decoded values for structural equality
// (via re-marshaling: normalizes map key order, irrelevant for the
// intended comparison).
func jsonEqual(a, b any) bool {
	ja, err := json.Marshal(a)
	if err != nil {
		return false
	}
	jb, err := json.Marshal(b)
	if err != nil {
		return false
	}
	return string(ja) == string(jb)
}

// roundTripOn connects the providers into base (MCP config, bootstrap hook, one
// skill) and disconnects them again, the way doConnect and doDisconnect do.
func roundTripOn(t *testing.T, base string, providers []configurator.Provider) {
	t.Helper()
	kbRoot := t.TempDir()
	skillDir := filepath.Join(kbRoot, "skills", "rt-skill")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: rt-skill\ndescription: d\n---\nBody.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m, err := contract.BuildManifest(nil, map[string]string{"kb": kbRoot}, contract.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	scfg := &configurator.ServerConfig{Name: "cartographer", URL: "https://mcp.example.test/mcp"}
	lf := provisioning.LockFile{Providers: map[string]provisioning.Lock{}}
	for _, p := range providers {
		r, err := configurator.Emit(scfg, p)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := configurator.Apply([]*configurator.EmitResult{r}, base, false); err != nil {
			t.Fatal(err)
		}
		lock, err := provisioning.EnsureBootstrapHook(base, p, lf.ForProvider(string(p)), false)
		if err != nil {
			t.Fatal(err)
		}
		lf.SetProvider(string(p), lock)
		res, err := provisioning.Apply(m, provisioning.ApplyOptions{KBRoots: map[string]string{"kb": kbRoot}, Provider: p, BaseDir: base, Lock: lf.ForProvider(string(p)), SkipLockWrite: true})
		if err != nil {
			t.Fatal(err)
		}
		lf.SetProvider(string(p), res.NewLock)
	}
	for _, p := range providers {
		if _, err := configurator.Remove(scfg, p, base, false); err != nil {
			t.Fatal(err)
		}
		if _, err := provisioning.PruneManaged(lf.Providers[string(p)].Managed, base, false); err != nil {
			t.Fatal(err)
		}
	}
}

var roundTripProviders = []configurator.Provider{
	configurator.ProviderClaudeCode, configurator.ProviderKiro, configurator.ProviderOpenCode, configurator.ProviderAntigravity,
}

// AC-sdc-9: on an empty home, connect then disconnect leaves no provider root
// Cartographer made and no ledger.
func TestRoundTrip_ConnectDisconnect_NoRootLeft(t *testing.T) {
	base := t.TempDir()
	roundTripOn(t, base, roundTripProviders)
	left := walkAll(t, base)
	for _, p := range left {
		if p != ".claude.json" {
			t.Errorf("residue after disconnect: %s (all: %v)", p, left)
		}
	}
}

// AC-sdc-10: a root that existed before the connect is still there after the
// disconnect, and the ledger holds no entry for it.
func TestRoundTrip_PreExistingRootKept(t *testing.T) {
	base := t.TempDir()
	for _, d := range []string{".claude", ".kiro"} {
		if err := os.Mkdir(filepath.Join(base, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	roundTripOn(t, base, roundTripProviders)
	for _, d := range []string{".claude", ".kiro"} {
		if fi, err := os.Stat(filepath.Join(base, d)); err != nil || !fi.IsDir() {
			t.Errorf("pre-existing %s was removed: %v", d, err)
		}
		if configurator.WasDirCreated(base, d) {
			t.Errorf("the ledger holds an entry for the pre-existing %s", d)
		}
	}
	for _, d := range []string{".opencode", ".config", ".gemini"} {
		if _, err := os.Stat(filepath.Join(base, d)); err == nil {
			t.Errorf("%s created by the connect survived", d)
		}
	}
	if _, err := os.Stat(filepath.Join(base, configurator.CreatedLedgerName)); err == nil {
		t.Error("the ledger survived with its last entry gone")
	}
}
