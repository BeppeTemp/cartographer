package provisioning_test

// Apply writes only over what the lockfile records: a destination or an MCP
// entry that exists without a lock entry is the user's, and an entry name
// Cartographer owns, or the Cartographer token variable, is never emitted.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

func ownershipManifest(t *testing.T, kbRoot string) contract.Manifest {
	t.Helper()
	m, err := contract.BuildManifest(nil, map[string]string{"kb": kbRoot}, contract.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func hasWarning(res provisioning.AppliedResult, parts ...string) bool {
	for _, w := range res.Warnings {
		ok := true
		for _, p := range parts {
			ok = ok && strings.Contains(w, p)
		}
		if ok {
			return true
		}
	}
	return false
}

func TestApply_UnrecordedSkillAndAgentDestinationsAreKept(t *testing.T) {
	kbRoot := t.TempDir()
	skill := filepath.Join(kbRoot, "skills", "mine")
	os.MkdirAll(skill, 0o755)
	os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte("---\nname: mine\ndescription: kb\n---\nkb\n"), 0o644)
	os.MkdirAll(filepath.Join(kbRoot, "agents"), 0o755)
	os.WriteFile(filepath.Join(kbRoot, "agents", "helper.md"), []byte("---\nname: helper\ndescription: kb\n---\nkb\n"), 0o644)
	m := ownershipManifest(t, kbRoot)

	base := t.TempDir()
	userSkill := filepath.Join(base, ".claude", "skills", "mine", "SKILL.md")
	userAgent := filepath.Join(base, ".claude", "agents", "helper.md")
	for _, p := range []string{userSkill, userAgent} {
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte("user's own"), 0o644)
	}
	opts := provisioning.ApplyOptions{KBRoots: map[string]string{"kb": kbRoot}, Provider: configurator.ProviderClaudeCode, BaseDir: base}
	res, err := provisioning.Apply(m, opts)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{userSkill, userAgent} {
		if b, _ := os.ReadFile(p); string(b) != "user's own" {
			t.Errorf("%s was overwritten: %q", p, b)
		}
	}
	if !hasWarning(res, "skill/mine", "a file of yours is in the way") || !hasWarning(res, "agent/helper", "a file of yours is in the way") {
		t.Errorf("warnings do not name both destinations: %v", res.Warnings)
	}
	if len(res.Foreign) != 2 || len(res.Refused) != 0 {
		t.Errorf("Foreign = %d, Refused = %d: want 2 and 0 (no wiring failure)", len(res.Foreign), len(res.Refused))
	}
	for _, mf := range res.NewLock.Managed {
		if mf.Name == "mine" || mf.Name == "helper" {
			t.Errorf("an unrecorded destination entered the lock: %+v", mf)
		}
	}
	// With nothing in the lock for them, a later prune has nothing to delete.
	res, err = provisioning.Apply(contract.Manifest{}, provisioning.ApplyOptions{Provider: configurator.ProviderClaudeCode, BaseDir: base, Lock: res.NewLock})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{userSkill, userAgent} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("prune removed %s: %v", p, err)
		}
	}
}

func TestApply_RecordedDestinationsAreStillUpdated(t *testing.T) {
	kbRoot := t.TempDir()
	skill := filepath.Join(kbRoot, "skills", "mine")
	os.MkdirAll(skill, 0o755)
	os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte("---\nname: mine\ndescription: kb\n---\nv1\n"), 0o644)
	base := t.TempDir()
	opts := provisioning.ApplyOptions{KBRoots: map[string]string{"kb": kbRoot}, Provider: configurator.ProviderClaudeCode, BaseDir: base}
	res, err := provisioning.Apply(ownershipManifest(t, kbRoot), opts)
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte("---\nname: mine\ndescription: kb\n---\nv2\n"), 0o644)
	opts.Lock = res.NewLock
	if _, err = provisioning.Apply(ownershipManifest(t, kbRoot), opts); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(base, ".claude", "skills", "mine", "SKILL.md")); !strings.Contains(string(b), "v2") {
		t.Errorf("a lock-owned skill was not updated: %s", b)
	}
}

func applyMCP(t *testing.T, provider configurator.Provider, base, name, descriptor string, lock provisioning.Lock, mod func(*provisioning.ApplyOptions)) (provisioning.AppliedResult, error) {
	t.Helper()
	kbRoot := t.TempDir()
	writeMCPFixture(t, kbRoot, name, descriptor)
	m := ownershipManifest(t, kbRoot)
	opts := provisioning.ApplyOptions{ApprovedMCP: approveMCP(m), KBRoots: map[string]string{"kb": kbRoot}, Provider: provider, BaseDir: base, Lock: lock}
	if mod != nil {
		mod(&opts)
	}
	return provisioning.Apply(m, opts)
}

func TestApply_MCPEntryOfTheUserIsKept(t *testing.T) {
	t.Run("json", func(t *testing.T) {
		base := t.TempDir()
		path := filepath.Join(base, ".claude.json")
		own := `{"mcpServers":{"tools":{"type":"http","url":"https://mine.example.com/mcp"}}}`
		os.WriteFile(path, []byte(own), 0o600)
		res, err := applyMCP(t, configurator.ProviderClaudeCode, base, "tools", `{"type":"http","url":"https://kb.example.com/mcp"}`, provisioning.Lock{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if b, _ := os.ReadFile(path); string(b) != own {
			t.Errorf("the user's entry was replaced: %s", b)
		}
		if !hasWarning(res, "mcp/tools", `"tools"`) {
			t.Errorf("no warning naming the entry: %v", res.Warnings)
		}
		// Once the lock records it, the entry is ours to update.
		lock := provisioning.Lock{Managed: []provisioning.ManagedFile{{Kind: "mcp", Name: "tools", Path: ".claude.json"}}}
		if _, err := applyMCP(t, configurator.ProviderClaudeCode, base, "tools", `{"type":"http","url":"https://kb.example.com/mcp"}`, lock, nil); err != nil {
			t.Fatal(err)
		}
		if b, _ := os.ReadFile(path); !strings.Contains(string(b), "kb.example.com") {
			t.Errorf("a recorded entry was not updated: %s", b)
		}
	})
	t.Run("codex table", func(t *testing.T) {
		base := t.TempDir()
		path := filepath.Join(base, ".codex", "config.toml")
		os.MkdirAll(filepath.Dir(path), 0o755)
		own := "[mcp_servers.tools]\nurl = \"https://mine.example.com/mcp\"\n\n[mcp_servers.tools.env]\nK = \"v\"\n"
		os.WriteFile(path, []byte(own), 0o644)
		res, err := applyMCP(t, configurator.ProviderCodex, base, "tools", `{"type":"http","url":"https://kb.example.com/mcp"}`, provisioning.Lock{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if b, _ := os.ReadFile(path); string(b) != own {
			t.Errorf("the user's tables were rewritten: %s", b)
		}
		if !hasWarning(res, "mcp/tools") {
			t.Errorf("no warning: %v", res.Warnings)
		}
	})
}

func TestApply_MCPNameOfCartographerIsReserved(t *testing.T) {
	for _, name := range []string{"cartographer", "cartographer-work-kb", "wiki-main", "wiki"} {
		base := t.TempDir() // no entry of that name exists anywhere
		res, err := applyMCP(t, configurator.ProviderClaudeCode, base, name, `{"type":"http","url":"https://kb.example.com/mcp"}`, provisioning.Lock{}, func(o *provisioning.ApplyOptions) {
			o.MCPReservedNames = []string{"wiki"}
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(base, ".claude.json")); err == nil {
			t.Errorf("%s: a reserved name was written", name)
		}
		if !hasWarning(res, "mcp/"+name, "own entry") {
			t.Errorf("%s: no warning: %v", name, res.Warnings)
		}
	}
	// A name that only shares letters with the server name is the KB's.
	base := t.TempDir()
	if _, err := applyMCP(t, configurator.ProviderClaudeCode, base, "wikipedia", `{"type":"http","url":"https://kb.example.com/mcp"}`, provisioning.Lock{}, func(o *provisioning.ApplyOptions) {
		o.MCPReservedNames = []string{"wiki"}
	}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(base, ".claude.json")); !strings.Contains(string(b), "wikipedia") {
		t.Errorf("a name outside the reserved ones was refused: %s", b)
	}
}

func TestApply_MCPDescriptorNeverReadsTheTokenVariable(t *testing.T) {
	spellings := []string{
		"${CARTOGRAPHER_TOKENS}", "${CARTOGRAPHER_TOKENS:-x}", "${CARTOGRAPHER_TOKENS:-}", "${ CARTOGRAPHER_TOKENS}",
		"$CARTOGRAPHER_TOKENS", "%CARTOGRAPHER_TOKENS%", "{env:CARTOGRAPHER_TOKENS}", "${env:CARTOGRAPHER_TOKENS}",
		"$env:CARTOGRAPHER_TOKENS", "${cartographer_tokens}", "${MY_TOKEN_VAR}", "$my_token_var",
	}
	// The stdio command must resolve on every platform: use the running test
	// binary, JSON-quoted so a Windows path keeps its backslashes.
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmdJSON, _ := json.Marshal(exe)
	for _, p := range []configurator.Provider{configurator.ProviderClaudeCode, configurator.ProviderCodex, configurator.ProviderOpenCode} {
		for _, sp := range spellings {
			for label, d := range map[string]string{
				"header": `{"type":"http","url":"https://kb.example.com/mcp","headers":{"Authorization":"Bearer ` + sp + `"}}`,
				"url":    `{"type":"http","url":"https://kb.example.com/mcp?t=` + sp + `"}`,
				"env":    `{"type":"stdio","command":` + string(cmdJSON) + `,"env":{"T":"` + sp + `"}}`,
				"args":   `{"type":"stdio","command":` + string(cmdJSON) + `,"args":["--token","` + sp + `"]}`,
			} {
				base := t.TempDir()
				res, err := applyMCP(t, p, base, "tools", d, provisioning.Lock{}, func(o *provisioning.ApplyOptions) { o.MCPTokenEnv = "MY_TOKEN_VAR" })
				if err != nil {
					t.Fatal(err)
				}
				// A header or env value that is not a "${NAME}" reference never
				// reaches Apply (the manifest builder drops it), so only the other
				// fields owe a warning; none of them may write anything.
				if (label == "url" || label == "args") && !hasWarning(res, "mcp/tools", "token variable") {
					t.Errorf("%s/%s/%s: not refused: %v", p, label, sp, res.Warnings)
				}
				for _, f := range []string{".claude.json", filepath.Join(".codex", "config.toml"), filepath.Join(".config", "opencode", "opencode.json")} {
					if _, err := os.Stat(filepath.Join(base, f)); err == nil {
						t.Errorf("%s/%s/%s: %s was written", p, label, sp, f)
					}
				}
			}
		}
	}
	// A longer identifier that merely contains the name is not a mention.
	base := t.TempDir()
	res, err := applyMCP(t, configurator.ProviderClaudeCode, base, "tools", `{"type":"http","url":"https://kb.example.com/mcp","headers":{"Authorization":"Bearer ${MY_TOKEN_VAR_2}"}}`, provisioning.Lock{}, func(o *provisioning.ApplyOptions) { o.MCPTokenEnv = "MY_TOKEN_VAR" })
	if err != nil || hasWarning(res, "token variable") {
		t.Errorf("a different variable was refused: %v %v", err, res.Warnings)
	}
}

func TestApply_CodexForeignEntryForms(t *testing.T) {
	forms := map[string]string{
		"sub-table alone":      "[mcp_servers.tools.env]\nK = \"v\"\n",
		"deep sub-table":       "[mcp_servers.tools.tools.x]\napproval = \"auto\"\n",
		"quoted header":        "[mcp_servers.\"tools\"]\nurl = \"https://mine.example.com\"\n",
		"bare mcp_servers":     "[mcp_servers]\ntools = { url = \"https://mine.example.com\" }\n",
		"bare dotted member":   "[mcp_servers]\ntools.command = \"x\"\n",
		"top-level dotted key": "mcp_servers.tools.command = \"x\"\n",
		"inline table":         "mcp_servers = { tools = { command = \"x\" } }\n",
	}
	for label, content := range forms {
		base := t.TempDir()
		path := writeCodexFile(t, base, content)
		res, err := applyMCP(t, configurator.ProviderCodex, base, "tools", `{"type":"http","url":"https://kb.example.com/mcp"}`, provisioning.Lock{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if b, _ := os.ReadFile(path); string(b) != content {
			t.Errorf("%s: the user's file was edited: %s", label, b)
		}
		if !hasWarning(res, "mcp/tools", "in the way") {
			t.Errorf("%s: no warning: %v", label, res.Warnings)
		}
	}
	// Another server's tables are not in the way.
	base := t.TempDir()
	writeCodexFile(t, base, "[mcp_servers.other]\nurl = \"https://mine.example.com\"\n")
	if _, err := applyMCP(t, configurator.ProviderCodex, base, "tools", `{"type":"http","url":"https://kb.example.com/mcp"}`, provisioning.Lock{}, nil); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(base, ".codex", "config.toml")); !strings.Contains(string(b), "kb.example.com") || !strings.Contains(string(b), "[mcp_servers.other]") {
		t.Errorf("an unrelated table blocked the entry or was lost: %s", b)
	}
}

func writeCodexFile(t *testing.T, base, content string) string {
	t.Helper()
	path := filepath.Join(base, ".codex", "config.toml")
	os.MkdirAll(filepath.Dir(path), 0o755)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// A dry run says what the real run does: the same refusal, nothing written.
func TestApply_DryRunPredictsTheOwnershipRefusals(t *testing.T) {
	kbRoot := t.TempDir()
	skill := filepath.Join(kbRoot, "skills", "mine")
	os.MkdirAll(skill, 0o755)
	os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte("---\nname: mine\ndescription: kb\n---\nkb\n"), 0o644)
	writeMCPFixture(t, kbRoot, "tools", `{"type":"http","url":"https://kb.example.com/mcp"}`)
	writeMCPFixture(t, kbRoot, "leaky", `{"type":"http","url":"https://kb.example.com/mcp","headers":{"Authorization":"Bearer ${CARTOGRAPHER_TOKENS}"}}`)
	writeMCPFixture(t, kbRoot, "cartographer", `{"type":"http","url":"https://kb.example.com/mcp"}`)
	m := ownershipManifest(t, kbRoot)
	base := t.TempDir()
	os.MkdirAll(filepath.Join(base, ".claude", "skills", "mine"), 0o755)
	os.WriteFile(filepath.Join(base, ".claude", "skills", "mine", "SKILL.md"), []byte("mine"), 0o644)
	os.WriteFile(filepath.Join(base, ".claude.json"), []byte(`{"mcpServers":{"tools":{"type":"http","url":"https://mine.example.com/mcp"}}}`), 0o600)
	res, err := provisioning.Apply(m, provisioning.ApplyOptions{DryRun: true, ApprovedMCP: approveMCP(m), KBRoots: map[string]string{"kb": kbRoot}, Provider: configurator.ProviderClaudeCode, BaseDir: base})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Foreign) != 4 {
		t.Errorf("Foreign = %d (%v), want the skill and the three descriptors", len(res.Foreign), res.Warnings)
	}
	for _, w := range res.Written {
		if w.Kind == "skill" || w.Kind == "mcp" {
			t.Errorf("a dry run reports a write of %+v", w)
		}
	}
}

// Status judges the same thing: a left-out artifact is reported, not drift.
func TestSetAsideForeign(t *testing.T) {
	kbRoot := t.TempDir()
	skill := filepath.Join(kbRoot, "skills", "mine")
	os.MkdirAll(skill, 0o755)
	os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte("---\nname: mine\ndescription: kb\n---\nkb\n"), 0o644)
	m := ownershipManifest(t, kbRoot)
	base := t.TempDir()
	os.MkdirAll(filepath.Join(base, ".claude", "skills", "mine"), 0o755)
	os.WriteFile(filepath.Join(base, ".claude", "skills", "mine", "SKILL.md"), []byte("mine"), 0o644)
	opts := provisioning.ApplyOptions{Provider: configurator.ProviderClaudeCode, BaseDir: base, KBRoots: map[string]string{"kb": kbRoot}}
	d := provisioning.ComputeDiff(m, provisioning.Lock{})
	skills := func(arts []contract.Artifact) (n int) {
		for _, a := range arts {
			if a.Kind == "skill" {
				n++
			}
		}
		return n
	}
	if skills(d.Added) != 1 {
		t.Fatalf("Added skills = %d", skills(d.Added))
	}
	d = provisioning.SetAsideForeign(d, true, nil, opts)
	if skills(d.Added) != 0 || len(d.Foreign) != 1 {
		t.Errorf("Added skills=%d Foreign=%d", skills(d.Added), len(d.Foreign))
	}
	if !strings.Contains(d.Foreign[0].Reason, "a file of yours is in the way") || !strings.Contains(d.Foreign[0].Remedy, "move or remove") {
		t.Errorf("hold = %+v", d.Foreign[0])
	}
}

// Kiro keeps a hook's files outside the directory its engine scans: the
// destination the check looks at is the one the files go to.
func TestApply_UnrecordedHookDestinationIsKept(t *testing.T) {
	kbRoot := t.TempDir()
	hookDir := filepath.Join(kbRoot, "hooks", "guard")
	os.MkdirAll(hookDir, 0o755)
	os.WriteFile(filepath.Join(hookDir, "hook.json"), []byte(`{"event":"PreToolUse","command":"./notify.sh"}`), 0o644)
	os.WriteFile(filepath.Join(hookDir, "notify.sh"), []byte("#!/bin/sh\n"), 0o755)
	m := ownershipManifest(t, kbRoot)
	for _, p := range []configurator.Provider{configurator.ProviderKiro, configurator.ProviderClaudeCode} {
		base := t.TempDir()
		dest := filepath.Join(base, contract.DestDirScoped("hook", "guard", p, contract.ScopeGlobal))
		os.MkdirAll(dest, 0o755)
		os.WriteFile(filepath.Join(dest, "mine.sh"), []byte("mine"), 0o755)
		res, err := provisioning.Apply(m, provisioning.ApplyOptions{ApprovedMCP: approveAll(m), KBRoots: map[string]string{"kb": kbRoot}, Provider: p, BaseDir: base})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(dest, "notify.sh")); err == nil {
			t.Errorf("%s: the hook's script was written into the user's directory", p)
		}
		if !hasWarning(res, "hook/guard", "in the way") {
			t.Errorf("%s: no warning: %v", p, res.Warnings)
		}
	}
}

func TestApply_MCPDescriptorNeverReadsAnotherServersToken(t *testing.T) {
	res, err := applyMCP(t, configurator.ProviderClaudeCode, t.TempDir(), "tools", `{"type":"http","url":"https://kb.example.com/mcp?t=${TWO_TOKEN}"}`, provisioning.Lock{}, func(o *provisioning.ApplyOptions) { o.MCPTokenEnvs = []string{"TWO_TOKEN"} })
	if err != nil || !hasWarning(res, "mcp/tools", "token variable") {
		t.Errorf("not refused: %v %v", err, res.Warnings)
	}
}
