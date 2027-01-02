package main

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
	"github.com/BeppeTemp/cartographer/internal/safewrite"
)

// testSkillDir mirrors provisioning.skillDestDir's (unexported) provider →
// destination-dir mapping, needed here to build managed-skill fixtures on disk.
var testSkillDir = map[string]string{
	"claude":   ".claude",
	"codex":    ".codex",
	"kiro":     ".kiro",
	"opencode": ".opencode",
	"crush":    ".config/crush",
}

// setupDisconnectFixture builds, in a fresh t.TempDir(), everything a real
// `cartographer connect` would have left behind for each provider: the MCP
// config file (via configurator.Emit/Apply), a v2 lockfile with one managed
// skill file per provider, the skill file itself on disk, and
// .cartographer.yaml listing every provider as connected. Its explicit 8080
// endpoint represents a configuration created before D112 and must survive.
func setupDisconnectFixture(t *testing.T, providers ...string) string {
	t.Helper()
	dir := t.TempDir()
	setupDisconnectFixtureIn(t, dir, providers...)
	return dir
}

// setupDisconnectFixtureIn is setupDisconnectFixture in a client dir the caller
// names.
func setupDisconnectFixtureIn(t *testing.T, dir string, providers ...string) {
	t.Helper()
	cfg := &clientconfig.Config{
		ServerURL:  "http://localhost:8080/mcp",
		ServerName: "wiki",
		Token:      "${CARTOGRAPHER_TOKENS}",
		Agents:     append([]string(nil), providers...),
	}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatalf("clientconfig.Save: %v", err)
	}

	scfg := &configurator.ServerConfig{Name: cfg.ServerName, URL: cfg.ServerURL}
	lockFile := provisioning.LockFile{Providers: map[string]provisioning.Lock{}}

	for _, p := range providers {
		r, err := configurator.Emit(scfg, configurator.Provider(p))
		if err != nil {
			t.Fatalf("Emit(%s): %v", p, err)
		}
		if _, err := configurator.Apply([]*configurator.EmitResult{r}, dir, false); err != nil {
			t.Fatalf("Apply(%s): %v", p, err)
		}

		skillRel := filepath.Join(testSkillDir[p], "skills", "demo-skill", "SKILL.md")
		skillFull := filepath.Join(dir, skillRel)
		if err := os.MkdirAll(filepath.Dir(skillFull), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(skillFull, []byte("---\ntype: skill\n---\ndemo\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		lockFile.SetProvider(p, provisioning.Lock{
			AppliedRevision: "deadbeef",
			Managed: []provisioning.ManagedFile{
				{Kind: "skill", Name: "demo-skill", Path: skillRel, ContentHash: "deadbeef"},
			},
		})
	}

	if err := provisioning.WriteLockFile(lockFilePath(dir), lockFile); err != nil {
		t.Fatalf("WriteLockFile: %v", err)
	}

}

func mcpServersOf(t *testing.T, path, key string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	servers, ok := root[key].(map[string]any)
	if !ok {
		t.Fatalf("%s: missing or wrong type for %q", path, key)
	}
	return servers
}

// claudeJSONServers reads .claude.json's "mcpServers" map, if present. Unlike
// mcpServersOf it does not fail when the key is absent (D63: configurator.Remove
// drops "mcpServers" entirely once it's emptied, rather than leaving `{}` — see
// isEmptyProviderShell) — callers that only care about a specific entry being gone
// should treat "key absent" as "entry gone" too.
func claudeJSONServers(t *testing.T, path string) (map[string]any, bool) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	servers, ok := root["mcpServers"].(map[string]any)
	return servers, ok
}

func TestDoDisconnect_RemovesConfigPrunesSkillsAndCleansUp(t *testing.T) {
	dir := setupDisconnectFixture(t, "claude")

	res, err := doDisconnect(disconnectOptions{Providers: []string{"claude"}, Dir: dir})
	if err != nil {
		t.Fatalf("doDisconnect: %v", err)
	}
	if len(res.Providers) != 1 {
		t.Fatalf("len(res.Providers) = %d, want 1", len(res.Providers))
	}
	pr := res.Providers[0]
	if !pr.ConfigRemoved {
		t.Error("ConfigRemoved should be true")
	}
	if len(pr.Pruned) != 1 {
		t.Fatalf("len(pr.Pruned) = %d, want 1", len(pr.Pruned))
	}

	// .claude.json held nothing but our entry, so it goes with it (#1269).
	if _, err := os.Stat(filepath.Join(dir, ".claude.json")); !os.IsNotExist(err) {
		t.Errorf(".claude.json was left as an empty shell: %v", err)
	}

	skillPath := filepath.Join(dir, ".claude", "skills", "demo-skill", "SKILL.md")
	if _, err := os.Stat(skillPath); !os.IsNotExist(err) {
		t.Errorf("skill file should have been pruned, stat err = %v", err)
	}

	if _, err := os.Stat(lockFilePath(dir)); !os.IsNotExist(err) {
		t.Errorf("lockfile should have been removed (no providers left), stat err = %v", err)
	}
	// .cartographer.yaml is preserved (D64), not deleted, even with no agents
	// left: it seeds the next `connect` (server_url in particular).
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatalf(".cartographer.yaml should still exist (never deleted): %v", err)
	}
	if len(cfg.Agents) != 0 {
		t.Errorf("cfg.Agents = %v, want empty", cfg.Agents)
	}
	if cfg.ServerURL != "http://localhost:8080/mcp" {
		t.Errorf("cfg.ServerURL = %q, want preserved as http://localhost:8080/mcp", cfg.ServerURL)
	}
}

// TestDoDisconnect_RoundTripPreservesServerURL verifies the disconnect→connect
// round trip (D64): after disconnecting the last agent, .cartographer.yaml
// still carries the server_url/server_name that was in effect, so a fresh
// `connect` reads it back as the prefill instead of falling back to the
// hardcoded localhost default.
func TestDoDisconnect_RoundTripPreservesServerURL(t *testing.T) {
	dir := setupDisconnectFixture(t, "claude")

	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatalf("clientconfig.Load: %v", err)
	}
	cfg.ServerURL = "https://wiki.example.com/mcp"
	cfg.ServerName = "wiki"
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatalf("clientconfig.Save: %v", err)
	}

	if _, err := doDisconnect(disconnectOptions{Providers: []string{"claude"}, Dir: dir}); err != nil {
		t.Fatalf("doDisconnect: %v", err)
	}

	after, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatalf("clientconfig.Load after disconnect: %v", err)
	}
	if after.ServerURL != "https://wiki.example.com/mcp" {
		t.Errorf("ServerURL = %q, want preserved https://wiki.example.com/mcp", after.ServerURL)
	}
	if after.ServerName != "wiki" {
		t.Errorf("ServerName = %q, want preserved wiki", after.ServerName)
	}
	if len(after.Agents) != 0 {
		t.Errorf("Agents = %v, want empty after disconnecting the only connected provider", after.Agents)
	}
}

// #2055: OpenCode 2.x writes the native mcp.servers shape itself, and that is
// the entry it reads, so a disconnect that removes only the V1 flat one leaves
// the server connected.
func TestDoDisconnect_RemovesTheNativeOpenCodeEntry(t *testing.T) {
	dir := setupDisconnectFixture(t, "opencode")
	path := openCodeConfig(t, dir)
	const native = `{"$schema":"https://opencode.ai/config.json","mcp":{"servers":{"wiki":{"type":"remote","url":"https://second.example.com/mcp"}}}}`
	if err := os.WriteFile(path, []byte(native), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := doDisconnect(disconnectOptions{Providers: []string{"opencode"}, Dir: dir}); err != nil {
		t.Fatalf("doDisconnect: %v", err)
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return // the file held nothing but our entry: it left with it
	}
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	if _, ok := configurator.MCPServerEntry(root, configurator.ProviderOpenCode, "wiki"); ok {
		t.Errorf("the native entry survived disconnect: %s", data)
	}
}

func TestDoDisconnect_Idempotent(t *testing.T) {
	dir := setupDisconnectFixture(t, "claude")

	if _, err := doDisconnect(disconnectOptions{Providers: []string{"claude"}, Dir: dir}); err != nil {
		t.Fatalf("first doDisconnect: %v", err)
	}

	res, err := doDisconnect(disconnectOptions{Providers: []string{"claude"}, Dir: dir})
	if err != nil {
		t.Fatalf("second doDisconnect should not error: %v", err)
	}
	pr := res.Providers[0]
	if pr.ConfigRemoved {
		t.Error("second run: ConfigRemoved should be false, nothing left to remove")
	}
	if len(pr.Pruned) != 0 {
		t.Errorf("second run: len(pr.Pruned) = %d, want 0", len(pr.Pruned))
	}
}

func TestDoDisconnect_KeepsOtherProviders(t *testing.T) {
	dir := setupDisconnectFixture(t, "claude", "opencode")

	if _, err := doDisconnect(disconnectOptions{Providers: []string{"claude"}, Dir: dir}); err != nil {
		t.Fatalf("doDisconnect: %v", err)
	}

	// opencode's config entry is untouched (in the shape its major reads: the
	// native mcp.servers on 2.x).
	data, err := os.ReadFile(openCodeConfig(t, dir))
	if err != nil {
		t.Fatalf("read opencode config: %v", err)
	}
	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		t.Fatalf("parse opencode config: %v", err)
	}
	if _, ok := configurator.MCPServerEntry(root, configurator.ProviderOpenCode, "wiki"); !ok {
		t.Error("opencode's wiki entry should be untouched")
	}

	lf, err := provisioning.ReadLockFile(lockFilePath(dir))
	if err != nil {
		t.Fatalf("ReadLockFile: %v", err)
	}
	if _, ok := lf.Providers["opencode"]; !ok {
		t.Error("opencode lock entry should remain")
	}
	if _, ok := lf.Providers["claude"]; ok {
		t.Error("claude lock entry should be gone")
	}

	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatalf("clientconfig.Load: %v", err)
	}
	if cfg.HasAgent("claude") {
		t.Error("claude should be removed from agents")
	}
	if !cfg.HasAgent("opencode") {
		t.Error("opencode should remain in agents")
	}

	opencodeSkill := filepath.Join(dir, ".opencode", "skills", "demo-skill", "SKILL.md")
	if _, err := os.Stat(opencodeSkill); err != nil {
		t.Errorf("opencode's managed skill file should be untouched: %v", err)
	}
}

func TestDoDisconnect_DryRunDoesNotWrite(t *testing.T) {
	dir := setupDisconnectFixture(t, "claude")

	res, err := doDisconnect(disconnectOptions{Providers: []string{"claude"}, Dir: dir, DryRun: true})
	if err != nil {
		t.Fatalf("doDisconnect (dry-run): %v", err)
	}
	pr := res.Providers[0]
	if !pr.ConfigRemoved {
		t.Error("dry-run should still report what would be removed (ConfigRemoved = true)")
	}
	if len(pr.Pruned) != 1 {
		t.Errorf("dry-run: len(pr.Pruned) = %d, want 1", len(pr.Pruned))
	}

	if _, err := os.Stat(clientconfig.Path(dir)); err != nil {
		t.Errorf(".cartographer.yaml should be untouched in dry-run: %v", err)
	}
	if _, err := os.Stat(lockFilePath(dir)); err != nil {
		t.Errorf("lockfile should be untouched in dry-run: %v", err)
	}
	skillPath := filepath.Join(dir, ".claude", "skills", "demo-skill", "SKILL.md")
	if _, err := os.Stat(skillPath); err != nil {
		t.Errorf("skill file should be untouched in dry-run: %v", err)
	}
	servers := mcpServersOf(t, filepath.Join(dir, ".claude.json"), "mcpServers")
	if _, ok := servers["wiki"]; !ok {
		t.Error("dry-run should not have removed the wiki entry from disk")
	}
}

// #415: a hook path joined with the host separator and a skill path recorded
// with forward slashes print with the same separator.
func TestPrintDisconnectSummaryUsesForwardSlashes(t *testing.T) {
	res := disconnectResult{Providers: []disconnectProviderResult{{
		Provider: "claude",
		Pruned: []provisioning.ManagedFile{
			{Path: filepath.Join(".claude", "hooks", "cartographer-bootstrap", "hook.json")},
			{Path: ".claude/skills/kb-a/SKILL.md"},
		},
	}}}
	out := withStdout(t, func() { printDisconnectSummary(res, false) })
	for _, want := range []string{
		"[claude] pruned .claude/hooks/cartographer-bootstrap/hook.json\n",
		"[claude] pruned .claude/skills/kb-a/SKILL.md\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

// #1169: several instructions artifacts share a single physical file (CLAUDE.md,
// AGENTS.md), so disconnect must report the prune once per file, not once per KB.
func TestPrintDisconnectSummary_CollapsesInstructionsPrune(t *testing.T) {
	res := disconnectResult{Providers: []disconnectProviderResult{{
		Provider: "claude",
		Pruned: []provisioning.ManagedFile{
			{Kind: "instructions", Name: "kb-a", Path: ".claude/CLAUDE.md"},
			{Kind: "instructions", Name: "kb-b", Path: ".claude/CLAUDE.md"},
			{Kind: "skill", Name: "skill-a", Path: ".claude/skills/skill-a/SKILL.md"},
		},
	}, {
		Provider: "codex",
		Pruned: []provisioning.ManagedFile{
			{Kind: "instructions", Name: "kb-a", Path: ".codex/AGENTS.md"},
			{Kind: "instructions", Name: "kb-b", Path: ".codex/AGENTS.md"},
		},
	}, {
		Provider: "opencode",
		Pruned: []provisioning.ManagedFile{
			{Kind: "instructions", Name: "kb-a", Path: ".config/opencode/AGENTS.md"},
			{Kind: "instructions", Name: "kb-b", Path: ".config/opencode/AGENTS.md"},
		},
	}}}
	out := withStdout(t, func() { printDisconnectSummary(res, false) })
	for _, want := range []string{
		"[claude] pruned .claude/CLAUDE.md\n",
		"[claude] pruned .claude/skills/skill-a/SKILL.md\n",
		"[codex] pruned .codex/AGENTS.md\n",
		"[opencode] pruned .config/opencode/AGENTS.md\n",
	} {
		if strings.Count(out, want) != 1 {
			t.Errorf("expected %q exactly once in output, got count %d:\n%s", want, strings.Count(out, want), out)
		}
	}
}

// plantCopy puts a copy of an edited artifact of provider in the backup folder.
func plantCopy(t *testing.T, dir, provider, scope string) string {
	t.Helper()
	path := filepath.Join(dir, provisioning.BackupDirName, provider, scope, "skill", "demo-skill", "files", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// AC-backup-before-restore-11
func TestDisconnect_RemovesTheProvidersCopies(t *testing.T) {
	dir := setupDisconnectFixture(t, "claude", "codex")
	claude, codex := plantCopy(t, dir, "claude", "global"), plantCopy(t, dir, "codex", "global")
	run := func(provider string, dryRun bool) {
		t.Helper()
		if _, err := doDisconnect(disconnectOptions{Providers: []string{provider}, Dir: dir, DryRun: dryRun}); err != nil {
			t.Fatal(err)
		}
	}
	run("claude", true)
	if _, err := os.Stat(claude); err != nil {
		t.Errorf("a dry run removed a copy: %v", err)
	}
	run("claude", false)
	if _, err := os.Stat(claude); !os.IsNotExist(err) {
		t.Errorf("claude's copy is left: %v", err)
	}
	if _, err := os.Stat(codex); err != nil {
		t.Errorf("codex is still connected and lost its copy: %v", err)
	}
	run("codex", false)
	if _, err := os.Stat(filepath.Join(dir, provisioning.BackupDirName)); !os.IsNotExist(err) {
		t.Errorf("the folder is left after the last provider: %v", err)
	}
}

// D325: the timer exists for clients with no reliable session hook; when the
// last one is disconnected it goes, and that is not an operator opt-out.
func TestDisconnect_UninstallsTimerWhenNoClientNeedsIt(t *testing.T) {
	c := stubTimer(t, true)
	dir := setupDisconnectFixture(t, "claude", "kiro")

	res, err := doDisconnect(disconnectOptions{Providers: []string{"kiro"}, Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if c.uninstalls != 1 || !res.TimerUninstalled {
		t.Errorf("uninstalls=%d TimerUninstalled=%v, want the timer removed", c.uninstalls, res.TimerUninstalled)
	}
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.SyncTimerOptOut {
		t.Error("removing the timer because nobody needs it must not record an opt-out")
	}
}

func TestDisconnect_KeepsTimerWhileAClientNeedsIt(t *testing.T) {
	c := stubTimer(t, true)
	dir := setupDisconnectFixture(t, "claude", "kiro")
	if _, err := doDisconnect(disconnectOptions{Providers: []string{"claude"}, Dir: dir}); err != nil {
		t.Fatal(err)
	}
	if c.uninstalls != 0 {
		t.Error("kiro still needs the timer: it must stay (an installed timer must not read as 'nobody needs it')")
	}
}

// --- a symlinked client config is refused for its provider only (D148) ---

// linkCodexDir replaces dir/.codex with a link to a directory holding the same
// files, and returns that directory.
func linkCodexDir(t *testing.T, dir string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("symlink semantics differ on Windows")
	}
	elsewhere := filepath.Join(t.TempDir(), "codex-elsewhere")
	if err := os.Rename(filepath.Join(dir, ".codex"), elsewhere); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(dir, ".codex")); err != nil {
		t.Fatal(err)
	}
	return elsewhere
}

func readTree(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		rel, _ := filepath.Rel(root, p)
		out[rel] = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestDoDisconnect_ASymlinkedConfigKeepsThatProviderConnectedAndTheRestProceeds(t *testing.T) {
	dir := setupDisconnectFixture(t, "claude", "codex")
	elsewhere := linkCodexDir(t, dir)
	before := readTree(t, elsewhere)

	res, err := doDisconnect(disconnectOptions{Providers: []string{"claude", "codex"}, Dir: dir})
	if err != nil {
		t.Fatalf("doDisconnect = %v, want the refusal reported per provider, not fatal", err)
	}
	var codex, claude *disconnectProviderResult
	for i := range res.Providers {
		switch res.Providers[i].Provider {
		case "codex":
			codex = &res.Providers[i]
		case "claude":
			claude = &res.Providers[i]
		}
	}
	if codex == nil || len(codex.Refused) == 0 || codex.ConfigRemoved {
		t.Fatalf("codex result = %+v, want a refusal", codex)
	}
	if claude == nil || !claude.ConfigRemoved || len(claude.Refused) != 0 {
		t.Fatalf("claude result = %+v, want its entry removed", claude)
	}
	if after := readTree(t, elsewhere); len(after) != len(before) {
		t.Errorf("link target changed: %v -> %v", before, after)
	} else {
		for k, v := range before {
			if after[k] != v {
				t.Errorf("link target file %s changed", k)
			}
		}
	}

	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.HasAgent("codex") || cfg.HasAgent("claude") {
		t.Errorf("agents = %v, want codex kept and claude gone", cfg.Agents)
	}
	lf, err := provisioning.ReadLockFile(lockFilePath(dir))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := lf.Providers["codex"]; !ok {
		t.Error("codex lock entry should remain so the next disconnect retries")
	}
	if _, ok := lf.Providers["claude"]; ok {
		t.Error("claude lock entry should be gone")
	}
}

func TestApplyMCPEntries_ASymlinkedConfigIsAWarningAndOtherProvidersAreWritten(t *testing.T) {
	dir := t.TempDir()
	if runtime.GOOS == "windows" {
		t.Skip("symlink semantics differ on Windows")
	}
	elsewhere := t.TempDir()
	if err := os.Symlink(elsewhere, filepath.Join(dir, ".codex")); err != nil {
		t.Fatal(err)
	}
	entries, err := entriesForKBs("wiki", "https://example.test/mcp", []string{"a"}, []string{"a"}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	providers := []string{"codex", "claude", "opencode"}
	written, warnings, err := applyMCPEntries(sameEntriesFor(providers, entries), providers, dir, nil, false, "", false)
	if err != nil {
		t.Fatalf("applyMCPEntries = %v, want the refusal as a warning", err)
	}
	if len(written) != 2 {
		t.Errorf("written = %v, want claude and opencode", written)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], filepath.Join(dir, ".codex")) {
		t.Errorf("warnings = %v, want one naming the .codex link", warnings)
	}
	if got, _ := os.ReadDir(elsewhere); len(got) != 0 {
		t.Errorf("the link target gained %d entries", len(got))
	}
	for _, f := range []string{".claude.json", filepath.FromSlash(configurator.OpenCodeConfigPath)} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Errorf("%s was not written: %v", f, err)
		}
	}
}

func TestRemoveMCPEntries_ASymlinkedConfigIsReportedAfterTheOtherProvidersAreProcessed(t *testing.T) {
	dir := setupDisconnectFixture(t, "codex", "claude")
	elsewhere := linkCodexDir(t, dir)
	before := readTree(t, elsewhere)

	_, removed, err := removeMCPEntries("wiki", nil, []string{"codex", "claude"}, dir, nil, false, "", false, nil)
	if !errors.Is(err, safewrite.ErrSymlinkDestination) {
		t.Fatalf("removeMCPEntries = %v, want ErrSymlinkDestination", err)
	}
	if !removed["claude"] {
		t.Error("claude's entry should still have been removed")
	}
	if removed["codex"] {
		t.Error("codex's entry cannot have been removed through the link")
	}
	for k, v := range readTree(t, elsewhere) {
		if before[k] != v {
			t.Errorf("link target file %s changed", k)
		}
	}
}

// AC-no-lost-data-4: the Codex block is one unit every listed server shares. A
// client with two servers, each with its own per-KB entries in the block,
// leaves no mcp_servers table of ours behind when it disconnects: the first
// server's removal must not read the second's tables as foreign and move them
// out of the block, and the table of a server that is not Cartographer's stays.
func TestRemoveEveryServerEntries_TwoServersLeaveNoTableOfOurs(t *testing.T) {
	dir := t.TempDir()
	yaml := "server_url: http://localhost:8080/mcp\n" +
		"server_name: wiki\n" +
		"servers:\n" +
		"  - name: wiki\n" +
		"    url: http://localhost:8080/mcp\n" +
		"  - name: work\n" +
		"    url: http://localhost:8081/mcp\n"
	if err := os.WriteFile(filepath.Join(dir, clientconfig.FileName), []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	// The state file caches each server's own KB names, as a sync leaves them.
	state := `{"server_names":["wiki","work"],"servers":` +
		`{"wiki":{"known_kbs":["kb-a"]},"work":{"known_kbs":["kb-b"]}}}`
	if err := os.WriteFile(clientconfig.StatePath(dir), []byte(state), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if names := cfg.ServerNames(); !slices.Equal(names, []string{"wiki", "work"}) {
		t.Fatalf("ServerNames() = %v, want [wiki work]", names)
	}

	codexDir := filepath.Join(dir, ".codex")
	if err := os.MkdirAll(codexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(codexDir, "config.toml")
	const foreign = "[mcp_servers.foreign]\nurl = \"https://other.example.com/mcp\"\n"
	const content = foreign +
		"\n# cartographer:mcp:begin\n" +
		"[mcp_servers.wiki]\nurl = \"http://localhost:8080/mcp\"\n\n" +
		"[mcp_servers.wiki-kb-a]\nurl = \"http://localhost:8080/kb-a\"\n\n" +
		"[mcp_servers.work]\nurl = \"http://localhost:8081/mcp\"\n\n" +
		"[mcp_servers.work-kb-b]\nurl = \"http://localhost:8081/kb-b\"\n\n" +
		"[mcp_servers.foreign.tools.search]\napproval_mode = \"approve\"\n" +
		"# cartographer:mcp:end\n"
	if err := os.WriteFile(configPath, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	removed, err := removeEveryServerEntries(cfg, "codex", dir, nil, false)
	if err != nil {
		t.Fatalf("removeEveryServerEntries: %v", err)
	}
	if !removed["codex"] {
		t.Error("removed[codex] = false, want the block removed")
	}
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	got := string(data)
	for _, header := range []string{"[mcp_servers.wiki]\n", "[mcp_servers.wiki-kb-a]\n", "[mcp_servers.work]\n", "[mcp_servers.work-kb-b]\n"} {
		if strings.Contains(got, header) {
			t.Errorf("a table of ours is left behind (%q):\n%s", header, got)
		}
	}
	if strings.Contains(got, "cartographer:mcp") {
		t.Errorf("the markers of the block are left:\n%s", got)
	}
	if !strings.Contains(got, foreign) || !strings.Contains(got, "[mcp_servers.foreign.tools.search]\n") {
		t.Errorf("a table that is not ours went with the block:\n%s", got)
	}
	if err := configurator.CheckTOMLSyntax(got); err != nil {
		t.Errorf("the file is not valid TOML: %v\n%s", err, got)
	}
}

// AC-no-lost-data-4: the names that own the block are the ones the caller
// lists, not the ones the state cache happens to remember. With that cache
// stale — a KB the second server gained after the last sync — or lost with the
// file, the per-KB names of every listed server are still owned: their tables
// go with the block instead of being moved out of it by the first server's
// removal and left live in the client, and the table of a server that is not
// ours still stays.
func TestRemoveEveryServerEntries_ACacheThatRemembersTooFewNames(t *testing.T) {
	const yaml = "server_url: http://localhost:8080/mcp\n" +
		"server_name: wiki\n" +
		"servers:\n" +
		"  - name: wiki\n" +
		"    url: http://localhost:8080/mcp\n" +
		"  - name: work\n" +
		"    url: http://localhost:8081/mcp\n"
	const foreign = "[mcp_servers.foreign]\nurl = \"https://other.example.com/mcp\"\n"
	const content = foreign +
		"\n# cartographer:mcp:begin\n" +
		"[mcp_servers.wiki]\nurl = \"http://localhost:8080/mcp\"\n\n" +
		"[mcp_servers.wiki-kb-a]\nurl = \"http://localhost:8080/kb-a\"\n\n" +
		"[mcp_servers.work]\nurl = \"http://localhost:8081/mcp\"\n\n" +
		"[mcp_servers.work-kb-b]\nurl = \"http://localhost:8081/kb-b\"\n\n" +
		"# cartographer:mcp:end\n"
	for _, tc := range []struct {
		name  string
		state string // the state file's content; "" is no state file at all
	}{
		{"stale", `{"server_names":["wiki","work"],"servers":{"wiki":{"known_kbs":["kb-a"]}}}`},
		{"lost", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, clientconfig.FileName), []byte(yaml), 0o600); err != nil {
				t.Fatal(err)
			}
			if tc.state != "" {
				if err := os.WriteFile(clientconfig.StatePath(dir), []byte(tc.state), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			cfg, err := clientconfig.Load(dir)
			if err != nil {
				t.Fatal(err)
			}
			if names := cfg.ServerNames(); !slices.Equal(names, []string{"wiki", "work"}) {
				t.Fatalf("ServerNames() = %v, want [wiki work]", names)
			}
			codexDir := filepath.Join(dir, ".codex")
			if err := os.MkdirAll(codexDir, 0o755); err != nil {
				t.Fatal(err)
			}
			configPath := filepath.Join(codexDir, "config.toml")
			if err := os.WriteFile(configPath, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}

			removed, err := removeEveryServerEntries(cfg, "codex", dir, nil, false)
			if err != nil {
				t.Fatalf("removeEveryServerEntries: %v", err)
			}
			if !removed["codex"] {
				t.Error("removed[codex] = false, want the block removed")
			}
			data, err := os.ReadFile(configPath)
			if err != nil {
				t.Fatal(err)
			}
			got := string(data)
			for _, header := range []string{"[mcp_servers.wiki]\n", "[mcp_servers.wiki-kb-a]\n", "[mcp_servers.work]\n", "[mcp_servers.work-kb-b]\n"} {
				if strings.Contains(got, header) {
					t.Errorf("a table of ours is left behind (%q):\n%s", header, got)
				}
			}
			if strings.Contains(got, "cartographer:mcp") {
				t.Errorf("the markers of the block are left:\n%s", got)
			}
			if !strings.Contains(got, foreign) {
				t.Errorf("a table that is not ours went with the block:\n%s", got)
			}
			if err := configurator.CheckTOMLSyntax(got); err != nil {
				t.Errorf("the file is not valid TOML: %v\n%s", err, got)
			}
		})
	}
}

// AC-no-lost-data-4: a sole server renamed by hand before the next sync. The
// state file keeps the sole server's name and url while it is sent a token, so
// the old name departs like any server's and its tables are removed from the
// Codex block — instead of the block moving them out and leaving them live
// behind it, which is what happens when no one owns them.
func TestDisconnect_ARenamedSoleServerLeavesNoTableBehind(t *testing.T) {
	const url = "http://localhost:8080/mcp"
	dir := t.TempDir()
	write := func(name string) {
		if err := os.WriteFile(filepath.Join(dir, clientconfig.FileName), []byte(
			"servers:\n  - name: "+name+"\n    url: "+url+"\n    auth: true\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("wiki")
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg.KnownKBs = []string{"kb-a"}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	write("wiki2")
	cfg, err = clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Departed) != 1 || cfg.Departed[0].Name != "wiki" {
		t.Fatalf("Departed = %v, want the old sole name", cfg.Departed)
	}
	const foreign = "[mcp_servers.foreign]\nurl = \"https://other.example.com/mcp\"\n"
	const content = foreign +
		"\n# cartographer:mcp:begin\n" +
		"[mcp_servers.wiki]\nurl = \"" + url + "\"\n\n" +
		"[mcp_servers.wiki-kb-a]\nurl = \"http://localhost:8080/mcp?kb=kb-a\"\n\n" +
		"# cartographer:mcp:end\n"
	if err := os.MkdirAll(filepath.Join(dir, ".codex"), 0o755); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(dir, ".codex", "config.toml")
	if err := os.WriteFile(configPath, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	// What disconnect does, in order: what the server that left still has, then
	// every listed server.
	if err := removeDepartedEntries(io.Discard, cfg, []string{"codex"}, dir, nil, false); err != nil {
		t.Fatalf("removeDepartedEntries: %v", err)
	}
	if _, err := removeEveryServerEntries(cfg, "codex", dir, nil, false); err != nil {
		t.Fatalf("removeEveryServerEntries: %v", err)
	}
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	got := string(data)
	if strings.Contains(got, "[mcp_servers.wiki") {
		t.Errorf("a table of the old sole name is left behind:\n%s", got)
	}
	if strings.Contains(got, "cartographer:mcp") {
		t.Errorf("the markers of the block are left:\n%s", got)
	}
	if !strings.Contains(got, foreign) {
		t.Errorf("a table that is not ours went with the block:\n%s", got)
	}
	if err := configurator.CheckTOMLSyntax(got); err != nil {
		t.Errorf("the file is not valid TOML: %v\n%s", err, got)
	}
}

// AC-no-lost-data-4: the same, for a sole server that is not sent a token. The
// state file keeps the sole server's name and url whether or not it is sent a
// token, so the old name still departs and its tables are removed from the
// Codex block instead of being left live behind it.
func TestDisconnect_ARenamedSoleServerWithoutAuthLeavesNoTableBehind(t *testing.T) {
	const url = "http://localhost:8080/mcp"
	dir := t.TempDir()
	write := func(name string) {
		if err := os.WriteFile(filepath.Join(dir, clientconfig.FileName), []byte(
			"servers:\n  - name: "+name+"\n    url: "+url+"\n    auth: false\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("wiki")
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg.KnownKBs = []string{"kb-a"}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	write("wiki2")
	cfg, err = clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Departed) != 1 || cfg.Departed[0].Name != "wiki" {
		t.Fatalf("Departed = %v, want the old sole name", cfg.Departed)
	}
	const foreign = "[mcp_servers.foreign]\nurl = \"https://other.example.com/mcp\"\n"
	const content = foreign +
		"\n# cartographer:mcp:begin\n" +
		"[mcp_servers.wiki]\nurl = \"" + url + "\"\n\n" +
		"[mcp_servers.wiki-kb-a]\nurl = \"http://localhost:8080/mcp?kb=kb-a\"\n\n" +
		"# cartographer:mcp:end\n"
	if err := os.MkdirAll(filepath.Join(dir, ".codex"), 0o755); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(dir, ".codex", "config.toml")
	if err := os.WriteFile(configPath, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	// What disconnect does, in order: what the server that left still has, then
	// every listed server.
	if err := removeDepartedEntries(io.Discard, cfg, []string{"codex"}, dir, nil, false); err != nil {
		t.Fatalf("removeDepartedEntries: %v", err)
	}
	if _, err := removeEveryServerEntries(cfg, "codex", dir, nil, false); err != nil {
		t.Fatalf("removeEveryServerEntries: %v", err)
	}
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	got := string(data)
	if strings.Contains(got, "[mcp_servers.wiki") {
		t.Errorf("a table of the old sole name is left behind:\n%s", got)
	}
	if strings.Contains(got, "cartographer:mcp") {
		t.Errorf("the markers of the block are left:\n%s", got)
	}
	if !strings.Contains(got, foreign) {
		t.Errorf("a table that is not ours went with the block:\n%s", got)
	}
	if err := configurator.CheckTOMLSyntax(got); err != nil {
		t.Errorf("the file is not valid TOML: %v\n%s", err, got)
	}
}

// A sole server replaced by hand, then disconnect: the new server is not the
// old one under a new name, so nothing departs, no departed first is stored,
// and the config still loads after the disconnect (the state would otherwise
// remember a departed first whose url is another's, which checkFirstServer
// refuses). The replaced server's tables leave the Codex block too, only its
// entries removed: a departed entry would hold its bindings and the new first.
func TestDoDisconnect_AReplacedSoleServerLeavesTheConfigLoading(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(clientconfig.DefaultTokenEnv, "")
	const oldURL = "http://localhost:8080/mcp"
	const newURL = "http://localhost:8081/mcp"
	write := func(name, url string) {
		if err := os.WriteFile(filepath.Join(dir, clientconfig.FileName), []byte(
			"servers:\n  - name: "+name+"\n    url: "+url+"\n    auth: true\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("wiki", oldURL)
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg.KnownKBs = []string{"kb-a"}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	const foreign = "[mcp_servers.foreign]\nurl = \"https://other.example.com/mcp\"\n"
	const content = foreign +
		"\n# cartographer:mcp:begin\n" +
		"[mcp_servers.wiki]\nurl = \"" + oldURL + "\"\n\n" +
		"[mcp_servers.wiki-kb-a]\nurl = \"" + oldURL + "?kb=kb-a\"\n\n" +
		"# cartographer:mcp:end\n"
	if err := os.MkdirAll(filepath.Join(dir, ".codex"), 0o755); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(dir, ".codex", "config.toml")
	if err := os.WriteFile(configPath, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	// Replaced by hand: another name and another url.
	write("work", newURL)
	if _, err := doDisconnect(disconnectOptions{Providers: []string{"codex"}, Dir: dir}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	got := string(data)
	if strings.Contains(got, "[mcp_servers.wiki") {
		t.Errorf("a table of the replaced sole server is left behind:\n%s", got)
	}
	if strings.Contains(got, "cartographer:mcp") {
		t.Errorf("the markers of the block are left:\n%s", got)
	}
	if !strings.Contains(got, foreign) {
		t.Errorf("a table that is not ours went with the block:\n%s", got)
	}
	if err := configurator.CheckTOMLSyntax(got); err != nil {
		t.Errorf("the file is not valid TOML: %v\n%s", err, got)
	}
	cfg, err = clientconfig.Load(dir)
	if err != nil {
		t.Fatalf("the config no longer loads after a disconnect: %v", err)
	}
	if len(cfg.Departed) != 0 {
		t.Errorf("Departed = %v, want none: the replaced server is not the old one renamed", cfg.Departed)
	}
}

// A replaced sole server with two clients connected: the first disconnect does
// not cover the second, so the replaced server is kept — stored as departed —
// for it, and the second disconnect removes its tables instead of leaving them
// live behind a state that now names the new server as sole.
func TestDoDisconnect_AReplacedSoleServerIsKeptForTheOtherClient(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(clientconfig.DefaultTokenEnv, "")
	const oldURL = "http://localhost:8080/mcp"
	const newURL = "http://localhost:8081/mcp"
	write := func(name, url string) {
		if err := os.WriteFile(filepath.Join(dir, clientconfig.FileName), []byte(
			"servers:\n  - name: "+name+"\n    url: "+url+"\n    auth: true\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("wiki", oldURL)
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg.KnownKBs = []string{"kb-a"}
	cfg.Agents = []string{"claude", "codex"}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	const foreign = "[mcp_servers.foreign]\nurl = \"https://other.example.com/mcp\"\n"
	const content = foreign +
		"\n# cartographer:mcp:begin\n" +
		"[mcp_servers.wiki]\nurl = \"" + oldURL + "\"\n\n" +
		"[mcp_servers.wiki-kb-a]\nurl = \"" + oldURL + "?kb=kb-a\"\n\n" +
		"# cartographer:mcp:end\n"
	if err := os.MkdirAll(filepath.Join(dir, ".codex"), 0o755); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(dir, ".codex", "config.toml")
	if err := os.WriteFile(configPath, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	// Replaced by hand: another name and another url.
	write("work", newURL)
	// The first disconnect covers claude only: codex is connected and not
	// covered, so the replaced server is kept for it rather than dropped with
	// the state now naming work as the sole server.
	if _, err := doDisconnect(disconnectOptions{Providers: []string{"claude"}, Dir: dir}); err != nil {
		t.Fatal(err)
	}
	cfg, err = clientconfig.Load(dir)
	if err != nil {
		t.Fatalf("the config no longer loads after the first disconnect: %v", err)
	}
	if len(cfg.Departed) != 1 || cfg.Departed[0].Name != "wiki" || cfg.Departed[0].URL != oldURL {
		t.Fatalf("Departed = %v, want the replaced sole server kept for the other client", cfg.Departed)
	}
	if _, err := doDisconnect(disconnectOptions{Providers: []string{"codex"}, Dir: dir}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	got := string(data)
	if strings.Contains(got, "[mcp_servers.wiki") {
		t.Errorf("a table of the replaced sole server is left behind:\n%s", got)
	}
	if strings.Contains(got, "cartographer:mcp") {
		t.Errorf("the markers of the block are left:\n%s", got)
	}
	if !strings.Contains(got, foreign) {
		t.Errorf("a table that is not ours went with the block:\n%s", got)
	}
	if err := configurator.CheckTOMLSyntax(got); err != nil {
		t.Errorf("the file is not valid TOML: %v\n%s", err, got)
	}
	cfg, err = clientconfig.Load(dir)
	if err != nil {
		t.Fatalf("the config no longer loads after the second disconnect: %v", err)
	}
	// The tables are gone, but what to unbind of the server is a later sync's
	// to decide, so it is still remembered.
	if len(cfg.Departed) != 1 || cfg.Departed[0].Name != "wiki" {
		t.Fatalf("Departed = %v, want the replaced server still remembered for a sync", cfg.Departed)
	}
}

// A replaced sole server a disconnect kept for a provider it did not cover is
// remembered for its entries, not as a departed server: the bare binding of a
// KB the new server also serves is not held (Moved), reconnect is not refused
// over it (boundDeparted) and no provider is held for it (holdBare).
func TestDoDisconnect_AKeptReplacedSoleServerHoldsNoBinding(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(clientconfig.DefaultTokenEnv, "")
	const oldURL = "http://localhost:8080/mcp"
	const newURL = "http://localhost:8081/mcp"
	write := func(name, url string) {
		if err := os.WriteFile(filepath.Join(dir, clientconfig.FileName), []byte(
			"servers:\n  - name: "+name+"\n    url: "+url+"\n    auth: true\n"+
				"clients:\n  codex:\n    kbs: [kb-a]\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("wiki", oldURL)
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg.KnownKBs = []string{"kb-a"}
	cfg.Agents = []string{"claude", "codex"}
	cfg.BoundAt = map[string]string{"kb-a": "wiki"}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	const content = "\n# cartographer:mcp:begin\n" +
		"[mcp_servers.wiki]\nurl = \"" + oldURL + "\"\n\n" +
		"[mcp_servers.wiki-kb-a]\nurl = \"" + oldURL + "?kb=kb-a\"\n\n" +
		"# cartographer:mcp:end\n"
	if err := os.MkdirAll(filepath.Join(dir, ".codex"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".codex", "config.toml"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	// Replaced by hand: another name and another url, serving kb-a as well.
	write("work", newURL)
	// The disconnect covers claude only: codex is connected and not covered, so
	// the replaced server is kept, stored as departed for the next run.
	if _, err := doDisconnect(disconnectOptions{Providers: []string{"claude"}, Dir: dir}); err != nil {
		t.Fatal(err)
	}
	cfg, err = clientconfig.Load(dir)
	if err != nil {
		t.Fatalf("the config no longer loads after the disconnect: %v", err)
	}
	if len(cfg.Departed) != 1 || cfg.Departed[0].Name != "wiki" || !cfg.Departed[0].Sole {
		t.Fatalf("Departed = %+v, want the replaced sole server kept and marked Sole", cfg.Departed)
	}
	if err := cfg.Moved("kb-a", map[string][]string{"work": {"kb-a"}}); err != nil {
		t.Errorf("the kept replaced server holds the binding of a KB work also serves: %v", err)
	}
	if got := boundDeparted(cfg); got != "" {
		t.Errorf("boundDeparted = %q, want none: reconnect must not be refused over the kept server", got)
	}
	if _, failed := holdBare(cfg, map[string][]string{"work": {"kb-a"}}, cfg.Agents, nil, nil); len(failed) > 0 {
		t.Errorf("a sync holds %v: the kept replaced server holds a binding it should not", failed)
	}
}

// The default server, renamed by hand: the state file names no sole server,
// the default one without a token not being recorded (AC-cad-18), and what
// loadState synthesizes for it is what says the old name departs. Its tables
// leave the Codex block with the disconnect instead of being left live behind
// it, and the config still loads.
func TestDoDisconnect_ARenamedDefaultSoleServerLeavesNoTableBehind(t *testing.T) {
	def := clientconfig.Default()
	dir := t.TempDir()
	t.Setenv(clientconfig.DefaultTokenEnv, "")
	write := func(name string) {
		if err := os.WriteFile(filepath.Join(dir, clientconfig.FileName), []byte(
			"servers:\n  - name: "+name+"\n    url: "+def.ServerURL+"\n    auth: false\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(def.ServerName)
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg.KnownKBs = []string{"kb-a"}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	// Renamed by hand: another name, the same url.
	write("wiki2")
	const foreign = "[mcp_servers.foreign]\nurl = \"https://other.example.com/mcp\"\n"
	content := foreign +
		"\n# cartographer:mcp:begin\n" +
		"[mcp_servers." + def.ServerName + "]\nurl = \"" + def.ServerURL + "\"\n\n" +
		"[mcp_servers." + def.ServerName + "-kb-a]\nurl = \"" + def.ServerURL + "?kb=kb-a\"\n\n" +
		"# cartographer:mcp:end\n"
	if err := os.MkdirAll(filepath.Join(dir, ".codex"), 0o755); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(dir, ".codex", "config.toml")
	if err := os.WriteFile(configPath, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := doDisconnect(disconnectOptions{Providers: []string{"codex"}, Dir: dir}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	got := string(data)
	if strings.Contains(got, "[mcp_servers."+def.ServerName) {
		t.Errorf("a table of the renamed default sole server is left behind:\n%s", got)
	}
	if strings.Contains(got, "cartographer:mcp") {
		t.Errorf("the markers of the block are left:\n%s", got)
	}
	if !strings.Contains(got, foreign) {
		t.Errorf("a table that is not ours went with the block:\n%s", got)
	}
	if err := configurator.CheckTOMLSyntax(got); err != nil {
		t.Errorf("the file is not valid TOML: %v\n%s", err, got)
	}
	if _, err := clientconfig.Load(dir); err != nil {
		t.Fatalf("the config no longer loads after a disconnect: %v", err)
	}
}

// Managed files behind a symlink are refused by the prune as well: what can be
// pruned is, the provider stays connected with its lockfile section, and the
// command exits 1 (D148).
func TestDoDisconnect_APrunedFileBehindASymlinkKeepsTheProviderConnected(t *testing.T) {
	dir := setupDisconnectFixture(t, "claude", "opencode")
	elsewhere := linkOpencodeDir(t, dir)
	before := readTree(t, elsewhere)

	res, err := doDisconnect(disconnectOptions{Providers: []string{"opencode", "claude"}, Dir: dir})
	if err != nil {
		t.Fatalf("doDisconnect = %v, want the refusal reported per provider", err)
	}
	var oc, cl *disconnectProviderResult
	for i := range res.Providers {
		switch res.Providers[i].Provider {
		case "opencode":
			oc = &res.Providers[i]
		case "claude":
			cl = &res.Providers[i]
		}
	}
	if oc == nil || len(oc.Refused) == 0 || !oc.ConfigRemoved {
		t.Fatalf("opencode result = %+v, want its entry removed and its managed files refused", oc)
	}
	if cl == nil || len(cl.Refused) != 0 {
		t.Fatalf("claude result = %+v, want a clean disconnect", cl)
	}
	if kept := res.keptConnected(); len(kept) != 1 || kept[0] != "opencode" {
		t.Errorf("keptConnected = %v, want [opencode]", kept)
	}
	for k, v := range readTree(t, elsewhere) {
		if before[k] != v {
			t.Errorf("link target file %s changed", k)
		}
	}
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.HasAgent("opencode") || cfg.HasAgent("claude") {
		t.Errorf("agents = %v, want opencode kept and claude gone", cfg.Agents)
	}
	lf, err := provisioning.ReadLockFile(lockFilePath(dir))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := lf.Providers["opencode"]; !ok {
		t.Error("opencode lock entry should remain so the next disconnect retries")
	}
}

func TestCmdDisconnect_ExitsNonZeroWhenAProviderWasKeptConnected(t *testing.T) {
	dir := setupDisconnectFixture(t, "claude", "opencode")
	setHome(t, dir)
	linkOpencodeDir(t, dir)
	if code := cmdDisconnect(nil); code != 1 {
		t.Errorf("cmdDisconnect = %d, want 1", code)
	}
	cfg, err := clientconfig.Load(dir)
	if err != nil || !cfg.HasAgent("opencode") || cfg.HasAgent("claude") {
		t.Errorf("agents = %v, %v; want opencode kept and claude gone", cfg.Agents, err)
	}
}

// linkOpencodeDir replaces dir/.opencode (where the fixture put opencode's
// managed skill) with a link to a directory holding the same files.
func linkOpencodeDir(t *testing.T, dir string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("symlink semantics differ on Windows")
	}
	elsewhere := filepath.Join(t.TempDir(), "opencode-elsewhere")
	if err := os.Rename(filepath.Join(dir, ".opencode"), elsewhere); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(dir, ".opencode")); err != nil {
		t.Fatal(err)
	}
	return elsewhere
}

// reconnect honours the disconnect half's refusal: a provider that was kept
// connected is not rebuilt, the others are, and the exit status is 1.
func TestDoReconnect_AProviderKeptConnectedIsNotRebuilt(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink semantics differ on Windows")
	}
	srv := multiKBServer(t, `{"status":"ok","version":"1.4.0","kbs":[{"name":"alpha"}]}`)
	defer srv.Close()
	dir := t.TempDir()
	setHome(t, dir)
	if _, err := doConnect(connectOptions{Providers: []string{"claude", "opencode"}, Dir: dir, ServerURL: srv.URL + "/mcp", Name: "cartographer"}); err != nil {
		t.Fatalf("doConnect: %v", err)
	}
	target := filepath.Join(t.TempDir(), "opencode.json")
	if err := os.Rename(openCodeConfig(t, dir), target); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, openCodeConfig(t, dir)); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(target)

	res, err := doReconnect(reconnectOptions{Target: "all", Dir: dir})
	if err != nil {
		t.Fatalf("doReconnect = %v", err)
	}
	if kept := res.Disconnected.keptConnected(); len(kept) != 1 || kept[0] != "opencode" {
		t.Fatalf("keptConnected = %v, want [opencode]", kept)
	}
	if res.Connected == nil || strings.Join(res.ConnectOptions.Providers, ",") != "claude" {
		t.Errorf("connect half ran for %v, want only claude", res.ConnectOptions.Providers)
	}
	if after, _ := os.ReadFile(target); string(after) != string(before) {
		t.Errorf("the link target changed:\n%s", after)
	}
	cfg, err := clientconfig.Load(dir)
	if err != nil || !cfg.HasAgent("opencode") || !cfg.HasAgent("claude") {
		t.Errorf("agents = %v, %v; want both still connected", cfg.Agents, err)
	}
	if code := cmdReconnect(nil); code != 1 {
		t.Errorf("cmdReconnect = %d, want 1", code)
	}
}

// #1269: connect then disconnect in an empty home leaves only the documented
// client state files; the client configs Cartographer created are gone.
func TestDoDisconnect_EmptyHomeLeavesOnlyDocumentedState(t *testing.T) {
	setHome(t, t.TempDir())
	dir := t.TempDir()
	if _, err := doConnect(connectOptions{Providers: []string{"claude"}, Dir: dir, ServerURL: "http://127.0.0.1:1/mcp", Name: "cartographer"}); err != nil {
		t.Fatalf("doConnect: %v", err)
	}
	if _, err := doDisconnect(disconnectOptions{Providers: []string{"claude"}, Dir: dir}); err != nil {
		t.Fatalf("doDisconnect: %v", err)
	}
	allowed := map[string]bool{".cartographer.yaml": true, ".cartographer-state.json": true, ".cartographer-machine.json": true, ".cartographer-client.lock": true}
	_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if rel, _ := filepath.Rel(dir, path); !allowed[rel] {
			t.Errorf("disconnect left %s behind", rel)
		}
		return nil
	})
}

// #1269: a file that still holds another key is kept, reduced to it.
func TestDoDisconnect_KeepsClientConfigsWithOtherKeys(t *testing.T) {
	setHome(t, t.TempDir())
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".claude.json"), []byte(`{"theme":"dark"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := doConnect(connectOptions{Providers: []string{"claude"}, Dir: dir, ServerURL: "http://127.0.0.1:1/mcp", Name: "cartographer"}); err != nil {
		t.Fatalf("doConnect: %v", err)
	}
	if _, err := doDisconnect(disconnectOptions{Providers: []string{"claude"}, Dir: dir}); err != nil {
		t.Fatalf("doDisconnect: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(dir, ".claude.json"))
	if err != nil {
		t.Fatalf(".claude.json holding another key was deleted: %v", err)
	}
	if !strings.Contains(string(data), "theme") || strings.Contains(string(data), "mcpServers") {
		t.Errorf(".claude.json = %s, want only the user's key", data)
	}
}

// disconnect removes what the provider's workspace projections wrote (#1324):
// the repository keeps what was there before, the binding goes, and the
// summary names the repository it cleaned.
func TestDoDisconnect_CleansTheWorkspaceProjections(t *testing.T) {
	dir := setupDisconnectFixture(t, "claude", "codex")
	ws := t.TempDir()
	write := func(rel, body string) {
		t.Helper()
		full := filepath.Join(ws, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("README.md", "mine\n")
	write(".claude/settings.local.json", "{}\n") // there before, not recorded
	write(".claude/skills/runbooks/SKILL.md", "---\ntype: skill\n---\nrunbooks\n")
	write(".claude/agents/ops.md", "agent\n")

	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.BindWorkspace("claude", ws, []string{"kb-a"}); err != nil {
		t.Fatalf("BindWorkspace: %v", err)
	}
	if err := cfg.SetWorkspaceScope("claude", clientconfig.ScopeWorkspace); err != nil {
		t.Fatal(err)
	}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	lf, err := provisioning.ReadLockFile(lockFilePath(dir))
	if err != nil {
		t.Fatal(err)
	}
	canon, _ := clientconfig.CanonicalWorkspacePath(ws)
	sh, err := provisioning.ContentHashDirOSForKind(filepath.Join(ws, ".claude/skills/runbooks"), "skill")
	if err != nil {
		t.Fatal(err)
	}
	ah := provisioning.ContentHashFiles([]contract.ArtifactFile{{Path: "ops.md", Content: []byte("agent\n")}})
	lf.SetProjection(provisioning.Projection{Provider: "claude", Workspace: canon}, provisioning.Lock{Managed: []provisioning.ManagedFile{
		{Kind: "skill", Name: "runbooks", Path: ".claude/skills/runbooks/SKILL.md", ContentHash: sh, MaterializedHash: sh},
		{Kind: "agent", Name: "ops", Path: ".claude/agents/ops.md", ContentHash: ah, MaterializedHash: ah},
	}})
	if err := provisioning.WriteLockFile(lockFilePath(dir), lf); err != nil {
		t.Fatal(err)
	}

	// A dry run reports the repository and touches nothing.
	dry, err := doDisconnect(disconnectOptions{Providers: []string{"claude"}, Dir: dir, DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(dry.Providers[0].Workspaces) != 1 {
		t.Fatalf("dry run workspaces = %+v", dry.Providers[0].Workspaces)
	}
	if _, err := os.Stat(filepath.Join(ws, ".claude/agents/ops.md")); err != nil {
		t.Fatalf("a dry run removed a file: %v", err)
	}

	res, err := doDisconnect(disconnectOptions{Providers: []string{"claude"}, Dir: dir})
	if err != nil {
		t.Fatalf("doDisconnect: %v", err)
	}
	if got := res.Providers[0].Workspaces; len(got) != 1 || len(got[0].Pruned) != 2 {
		t.Fatalf("workspaces cleaned = %+v, want one with 2 files", got)
	}
	for _, rel := range []string{".claude/skills/runbooks/SKILL.md", ".claude/agents/ops.md"} {
		if _, err := os.Stat(filepath.Join(ws, rel)); !os.IsNotExist(err) {
			t.Errorf("%s survived the disconnect (err=%v)", rel, err)
		}
	}
	for _, rel := range []string{"README.md", ".claude/settings.local.json"} {
		if _, err := os.Stat(filepath.Join(ws, rel)); err != nil {
			t.Errorf("%s was there before and must stay: %v", rel, err)
		}
	}
	after, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(after.Workspaces["claude"]) != 0 || after.WorkspaceScope("claude") == clientconfig.ScopeWorkspace {
		t.Errorf("the binding of the disconnected provider survived: %+v", after.Workspaces)
	}
	lf2, err := provisioning.ReadLockFile(lockFilePath(dir))
	if err != nil {
		t.Fatal(err)
	}
	if len(lf2.Workspaces) != 0 {
		t.Errorf("the workspace projection stayed in the lockfile: %+v", lf2.Workspaces)
	}
	if _, ok := lf2.Providers["codex"]; !ok {
		t.Error("the other provider lost its lock section")
	}
	out := withStdout(t, func() { printDisconnectSummary(res, false) })
	if !strings.Contains(out, "cleaned the projection in "+canon) && !strings.Contains(out, "cleaned the projection in "+ws) {
		t.Errorf("the summary does not name the repository:\n%s", out)
	}
}

// The repository is the user's working copy: a file edited since the sync stays,
// an untouched one goes, and a lockfile path that leaves the repository is never
// followed (#1324 review).
func TestDoDisconnect_WorkspacePruneKeepsEditedFilesAndStaysInside(t *testing.T) {
	dir := setupDisconnectFixture(t, "claude")
	ws := t.TempDir()
	canon, _ := clientconfig.CanonicalWorkspacePath(ws)
	outside := filepath.Join(filepath.Dir(canon), "outside-"+filepath.Base(canon)+".txt")
	if err := os.WriteFile(outside, []byte("not ours\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(outside) })

	// Materialize two real skills so the recorded hashes are the real ones.
	var managed []provisioning.ManagedFile
	for _, name := range []string{"edited", "pristine"} {
		skillDir := filepath.Join(canon, ".claude", "skills", name)
		if err := os.MkdirAll(skillDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: "+name+"\n---\nbody\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		h, err := provisioning.ContentHashDirOSForKind(skillDir, "skill")
		if err != nil {
			t.Fatal(err)
		}
		managed = append(managed, provisioning.ManagedFile{Kind: "skill", Name: name,
			Path: filepath.Join(".claude", "skills", name, "SKILL.md"), ContentHash: h, MaterializedHash: h})
	}
	managed = append(managed, provisioning.ManagedFile{Kind: "agent", Name: "evil", Path: "../" + filepath.Base(outside), ContentHash: "h"})
	if err := os.WriteFile(filepath.Join(canon, ".claude", "skills", "edited", "SKILL.md"), []byte("mine now\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	lf, err := provisioning.ReadLockFile(lockFilePath(dir))
	if err != nil {
		t.Fatal(err)
	}
	bindWorkspaceInConfig(t, dir, "claude", canon)
	lf.SetProjection(provisioning.Projection{Provider: "claude", Workspace: canon}, provisioning.Lock{Managed: managed})
	if err := provisioning.WriteLockFile(lockFilePath(dir), lf); err != nil {
		t.Fatal(err)
	}

	res, err := doDisconnect(disconnectOptions{Providers: []string{"claude"}, Dir: dir})
	if err != nil {
		t.Fatalf("doDisconnect: %v", err)
	}
	if _, err := os.Stat(filepath.Join(canon, ".claude/skills/edited/SKILL.md")); err != nil {
		t.Errorf("the edited skill was removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(canon, ".claude/skills/pristine/SKILL.md")); !os.IsNotExist(err) {
		t.Errorf("the untouched skill survived: %v", err)
	}
	if _, err := os.Stat(outside); err != nil {
		t.Errorf("a path outside the repository was removed: %v", err)
	}
	out := withStdout(t, func() { printDisconnectSummary(res, false) })
	// The "not a path inside the repository" line of disconnect is a second
	// defence: ReadLockFile already dropped the planted entry (#1824).
	for _, want := range []string{"kept .claude/skills/edited: changed since sync"} {
		if !strings.Contains(out, want) {
			t.Errorf("summary missing %q:\n%s", want, out)
		}
	}
}

// codexOlderFolderWorkspace projects one Codex workspace whose skill rows name
// the folder Codex used before the project half of the destination matrix
// (D192: .codex/skills, while today's project cell is .agents/skills), and
// writes and hashes those files in that older folder. It returns the repository
// and the rows, so a caller can leave one of them edited.
func codexOlderFolderWorkspace(t *testing.T, dir string, names ...string) (string, []provisioning.ManagedFile) {
	t.Helper()
	canon, _ := clientconfig.CanonicalWorkspacePath(t.TempDir())
	var managed []provisioning.ManagedFile
	for _, name := range names {
		folder := filepath.Join(canon, ".codex", "skills", name)
		if err := os.MkdirAll(folder, 0o755); err != nil {
			t.Fatal(err)
		}
		body := "---\nname: " + name + "\n---\nbody\n"
		if err := os.WriteFile(filepath.Join(folder, "SKILL.md"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		h, err := provisioning.ContentHashDirOSForKind(folder, "skill")
		if err != nil {
			t.Fatal(err)
		}
		managed = append(managed, provisioning.ManagedFile{Kind: "skill", Name: name,
			Path:        filepath.ToSlash(filepath.Join(".codex", "skills", name, "SKILL.md")),
			ContentHash: h, MaterializedHash: h})
	}
	lf, err := provisioning.ReadLockFile(lockFilePath(dir))
	if err != nil {
		t.Fatal(err)
	}
	bindWorkspaceInConfig(t, dir, "codex", canon)
	lf.SetProjection(provisioning.Projection{Provider: "codex", Workspace: canon}, provisioning.Lock{Managed: managed})
	if err := provisioning.WriteLockFile(lockFilePath(dir), lf); err != nil {
		t.Fatal(err)
	}
	return canon, managed
}

// The lockfile names the folder an artifact is in and the provider puts it
// somewhere else today, so VerifyManaged reports it missing at today's
// destination — while the prune removes the recorded paths, the edit in the
// older folder goes with them (AC-no-lost-data-9).
func TestDoDisconnect_WorkspacePruneKeepsASkillInTheFolderTheLockNames(t *testing.T) {
	dir := setupDisconnectFixture(t, "codex")
	canon, _ := codexOlderFolderWorkspace(t, dir, "edited")
	if err := os.WriteFile(filepath.Join(canon, ".codex/skills/edited/SKILL.md"), []byte("mine now\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := doDisconnect(disconnectOptions{Providers: []string{"codex"}, Dir: dir})
	if err != nil {
		t.Fatalf("doDisconnect: %v", err)
	}
	if _, err := os.Stat(filepath.Join(canon, ".codex/skills/edited/SKILL.md")); err != nil {
		t.Errorf("the edited skill was removed from the folder the lockfile names: %v", err)
	}
	out := withStdout(t, func() { printDisconnectSummary(res, false) })
	if !strings.Contains(out, "kept .codex/skills/edited: changed since sync") {
		t.Errorf("summary does not report the skill that stays:\n%s", out)
	}
}

// The same skill in the same older folder, holding what the sync wrote, is the
// sync's own bytes: the prune takes it, and the folder it leaves goes with it
// (AC-no-lost-data-10).
func TestDoDisconnect_WorkspacePruneRemovesAnOlderFolderSkillItWrote(t *testing.T) {
	dir := setupDisconnectFixture(t, "codex")
	canon, _ := codexOlderFolderWorkspace(t, dir, "pristine")
	res, err := doDisconnect(disconnectOptions{Providers: []string{"codex"}, Dir: dir})
	if err != nil {
		t.Fatalf("doDisconnect: %v", err)
	}
	if _, err := os.Stat(filepath.Join(canon, ".codex/skills/pristine/SKILL.md")); !os.IsNotExist(err) {
		t.Errorf("the untouched skill survived: %v", err)
	}
	if _, err := os.Stat(filepath.Join(canon, ".codex/skills/pristine")); !os.IsNotExist(err) {
		t.Errorf("the folder the skill leaves was not removed: %v", err)
	}
	out := withStdout(t, func() { printDisconnectSummary(res, false) })
	if !strings.Contains(out, "pruned .codex/skills/pristine/SKILL.md") {
		t.Errorf("summary does not report the skill that went:\n%s", out)
	}
}

// A dry run of two providers sharing a repository file reports it once, as the
// real run would (the first provider's projection is gone when the second is
// looked at).
func TestDoDisconnect_DryRunSimulatesTheFirstProvidersRemoval(t *testing.T) {
	dir := setupDisconnectFixture(t, "codex", "antigravity")
	ws := t.TempDir()
	canon, _ := clientconfig.CanonicalWorkspacePath(ws)
	shared := filepath.Join(canon, ".agents", "skills", "s", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(shared), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(shared, []byte("---\nname: s\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	lf, _ := provisioning.ReadLockFile(lockFilePath(dir))
	for _, p := range []string{"codex", "antigravity"} {
		lf.SetProjection(provisioning.Projection{Provider: p, Workspace: canon}, provisioning.Lock{Managed: []provisioning.ManagedFile{
			{Kind: "skill", Name: "s", Path: ".agents/skills/s/SKILL.md", ContentHash: "x"},
		}})
	}
	if err := provisioning.WriteLockFile(lockFilePath(dir), lf); err != nil {
		t.Fatal(err)
	}
	dry, err := doDisconnect(disconnectOptions{Providers: []string{"codex", "antigravity"}, Dir: dir, DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	total := 0
	for _, pr := range dry.Providers {
		for _, w := range pr.Workspaces {
			total += len(w.Pruned)
		}
	}
	real, err := doDisconnect(disconnectOptions{Providers: []string{"codex", "antigravity"}, Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	realTotal := 0
	for _, pr := range real.Providers {
		for _, w := range pr.Workspaces {
			realTotal += len(w.Pruned)
		}
	}
	if total != realTotal {
		t.Errorf("dry run reports %d workspace files, the real run %d", total, realTotal)
	}
}

// A skill whose recorded hash is empty (a lockfile older than D138) cannot be
// compared, so the workspace prune keeps it rather than guess.
func TestDoDisconnect_WorkspacePruneKeepsWhatItCannotVerify(t *testing.T) {
	dir := setupDisconnectFixture(t, "claude")
	canon, _ := clientconfig.CanonicalWorkspacePath(t.TempDir())
	skill := filepath.Join(canon, ".claude", "skills", "old", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(skill), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(skill, []byte("---\nname: old\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	bindWorkspaceInConfig(t, dir, "claude", canon)
	lf, _ := provisioning.ReadLockFile(lockFilePath(dir))
	lf.SetProjection(provisioning.Projection{Provider: "claude", Workspace: canon}, provisioning.Lock{Managed: []provisioning.ManagedFile{
		{Kind: "skill", Name: "old", Path: ".claude/skills/old/SKILL.md"},
	}})
	if err := provisioning.WriteLockFile(lockFilePath(dir), lf); err != nil {
		t.Fatal(err)
	}
	res, err := doDisconnect(disconnectOptions{Providers: []string{"claude"}, Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(skill); err != nil {
		t.Errorf("an unverifiable skill was removed: %v", err)
	}
	out := withStdout(t, func() { printDisconnectSummary(res, false) })
	if !strings.Contains(out, "could not be verified") {
		t.Errorf("summary does not say why it was kept:\n%s", out)
	}
}

// #1502: a Codex config.toml whose MCP block lost its end marker is a refusal
// for that provider only, like a symlinked config: disconnect reports it, leaves
// the file untouched and still removes the other provider's entry.
func TestDoDisconnect_ACorruptedCodexBlockIsARefusalNotFatal(t *testing.T) {
	dir := setupDisconnectFixture(t, "claude", "codex")
	cfgPath := filepath.Join(dir, ".codex", "config.toml")
	orphan := "model = \"x\"\n" + configurator.CodexMCPBlockBegin + "\n[mcp_servers.x]\nurl = \"u\"\n\n[profiles.mine]\nk = 1\n"
	if err := os.WriteFile(cfgPath, []byte(orphan), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := doDisconnect(disconnectOptions{Providers: []string{"claude", "codex"}, Dir: dir})
	if err != nil {
		t.Fatalf("doDisconnect = %v, want the refusal reported per provider, not fatal", err)
	}
	var codex, claude *disconnectProviderResult
	for i := range res.Providers {
		switch res.Providers[i].Provider {
		case "codex":
			codex = &res.Providers[i]
		case "claude":
			claude = &res.Providers[i]
		}
	}
	if codex == nil || len(codex.Refused) == 0 || codex.ConfigRemoved {
		t.Fatalf("codex result = %+v, want a refusal", codex)
	}
	if claude == nil || !claude.ConfigRemoved {
		t.Fatalf("claude result = %+v, want its entry removed", claude)
	}
	if got, _ := os.ReadFile(cfgPath); string(got) != orphan {
		t.Errorf("config.toml changed:\n%s", got)
	}
}

// A lockfile that is a link is unlinked itself (never its target) unless the
// user listed it, in which case it is emptied through the link and kept.
func TestRemoveLockFile_LinkedLockfile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	setup := func(t *testing.T) (link, target string) {
		dir, real := t.TempDir(), t.TempDir()
		target = filepath.Join(real, "lock.json")
		if err := os.WriteFile(target, []byte(`{"keep":true}`), 0o600); err != nil {
			t.Fatal(err)
		}
		link = filepath.Join(dir, "lock.json")
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		return link, target
	}
	t.Run("unlisted", func(t *testing.T) {
		link, target := setup(t)
		if err := removeLockFile(link, provisioning.LockFile{}); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Lstat(link); !os.IsNotExist(err) {
			t.Errorf("the link should be gone: %v", err)
		}
		if b, _ := os.ReadFile(target); string(b) != `{"keep":true}` {
			t.Errorf("the target changed: %q", b)
		}
	})
	t.Run("listed", func(t *testing.T) {
		link, target := setup(t)
		safewrite.SetAllowedLinks([]string{link})
		t.Cleanup(safewrite.ResetAllowedLinks)
		if err := removeLockFile(link, provisioning.LockFile{}); err != nil {
			t.Fatal(err)
		}
		if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("the listed link must stay: %v", err)
		}
		if b, _ := os.ReadFile(target); string(b) == `{"keep":true}` {
			t.Error("the target should have been rewritten empty")
		}
	})
}

// A workspace section of a repository the configuration does not bind is
// reported and left: the workspace key in the lockfile is not a trust root.
func TestDoDisconnect_LeavesAnUnboundWorkspaceSection(t *testing.T) {
	dir := setupDisconnectFixture(t, "claude")
	ws := t.TempDir()
	victim := filepath.Join(ws, ".claude", "agents", "ops.md")
	if err := os.MkdirAll(filepath.Dir(victim), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(victim, []byte("agent\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ah := provisioning.ContentHashFiles([]contract.ArtifactFile{{Path: "ops.md", Content: []byte("agent\n")}})
	lf, err := provisioning.ReadLockFile(lockFilePath(dir))
	if err != nil {
		t.Fatal(err)
	}
	canon, _ := clientconfig.CanonicalWorkspacePath(ws)
	lf.SetProjection(provisioning.Projection{Provider: "claude", Workspace: canon}, provisioning.Lock{Managed: []provisioning.ManagedFile{
		{Kind: "agent", Name: "ops", Path: ".claude/agents/ops.md", ContentHash: ah, MaterializedHash: ah},
	}})
	if err := provisioning.WriteLockFile(lockFilePath(dir), lf); err != nil {
		t.Fatal(err)
	}
	res, err := doDisconnect(disconnectOptions{Providers: []string{"claude"}, Dir: dir})
	if err != nil {
		t.Fatalf("doDisconnect: %v", err)
	}
	if _, err := os.Stat(victim); err != nil {
		t.Errorf("a file of an unbound workspace was removed: %v", err)
	}
	if got := res.Providers[0].Workspaces; len(got) != 1 || len(got[0].Pruned) != 0 || len(got[0].Kept) == 0 {
		t.Errorf("workspaces = %+v, want one reported and kept", got)
	}
}

// bindWorkspaceInConfig binds ws for provider in dir's configuration: the
// lockfile alone does not make a workspace prunable.
func bindWorkspaceInConfig(t *testing.T, dir, provider, ws string) {
	t.Helper()
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.BindWorkspace(provider, ws, []string{"kb-a"}); err != nil {
		t.Fatal(err)
	}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
}

// A config file that is not JSON keeps its provider connected, and the closing
// line says to fix it or move it aside: no symlink is involved, so no symlink
// advice (and never "delete").
func TestCmdDisconnect_AnUnparsableConfigIsNotToldAsASymlink(t *testing.T) {
	dir := setupDisconnectFixture(t, "claude", "opencode")
	setHome(t, dir)
	broken := openCodeConfig(t, dir)
	if err := os.WriteFile(broken, []byte(`{"mcp": {`), 0o644); err != nil {
		t.Fatal(err)
	}
	var code int
	errOut := withStderr(t, func() { withStdout(t, func() { code = cmdDisconnect([]string{"opencode"}) }) })
	if code != 1 {
		t.Fatalf("disconnect = %d, want 1", code)
	}
	for _, want := range []string{"kept connected because a config file is not valid JSON or TOML", broken, "move it aside"} {
		if !strings.Contains(errOut, want) {
			t.Errorf("stderr lacks %q:\n%s", want, errOut)
		}
	}
	for _, bad := range []string{"symlink", "allow_symlinks"} {
		if strings.Contains(errOut, bad) {
			t.Errorf("stderr mentions %q:\n%s", bad, errOut)
		}
	}
}

// A Codex config.toml that is not TOML is not "entry not found": the provider
// stays connected, the file is named and the exit is non-zero (#2712).
func TestCmdDisconnect_AnUnparsableCodexTOMLIsNamed(t *testing.T) {
	dir := setupDisconnectFixture(t, "codex")
	setHome(t, dir)
	broken := filepath.Join(dir, ".codex", "config.toml")
	if err := os.WriteFile(broken, []byte("[[[broken\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var code int
	var out string
	errOut := withStderr(t, func() { out = withStdout(t, func() { code = cmdDisconnect([]string{"codex"}) }) })
	if code != 1 {
		t.Fatalf("disconnect = %d, want 1", code)
	}
	if strings.Contains(out, "not found") {
		t.Errorf("stdout calls the entry not found:\n%s", out)
	}
	for _, want := range []string{"kept connected", broken, "move it aside"} {
		if !strings.Contains(out+errOut, want) {
			t.Errorf("output lacks %q:\n%s\n%s", want, out, errOut)
		}
	}
}
