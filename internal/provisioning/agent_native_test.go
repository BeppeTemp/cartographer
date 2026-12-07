package provisioning_test

// `providers:` frontmatter on an agent (D291): the author's per-client native
// fields reach that client's agent file verbatim, and count as the restriction
// that keeps a strict agent from being skipped there.
//
// These tests prove the mechanism copies what the author wrote. They do NOT
// prove any client honours the keys used here: that was never run against the
// real clients (see agentnative.go).

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/okf"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

const nativeAgentSrc = `---
name: auditor
description: Reads only
tools: [Read, Grep]
strict_tools: true
providers:
  opencode:
    permission:
      edit: deny
      bash: deny
  codex: { sandbox_mode: read-only, approval_policy: "never" }
  kiro: { tools: ["read"], allowedTools: ["read"] }
  antigravity: { readonly: true }
---
Body.
`

func TestApply_ProvidersFieldsReachEachNativeFileVerbatim(t *testing.T) {
	m, kbRoot := restrictedAgentManifest(t, map[string]string{"auditor": nativeAgentSrc})
	cases := []struct {
		p    configurator.Provider
		file string
		want []string
	}{
		{configurator.ProviderOpenCode, ".config/opencode/agents/auditor.md", []string{"mode: subagent\npermission:\n  edit: deny\n  bash: deny\n---\n"}},
		{configurator.ProviderCodex, ".codex/agents/auditor.toml", []string{`sandbox_mode = "read-only"`, `approval_policy = "never"`}},
		{configurator.ProviderAntigravity, ".gemini/config/agents/auditor.md", []string{"subagent: true\nreadonly: true\n---\n"}},
	}
	for _, c := range cases {
		res, base := applyAgents(t, m, kbRoot, c.p, provisioning.Lock{})
		data, err := os.ReadFile(filepath.Join(base, filepath.FromSlash(c.file)))
		if err != nil {
			t.Fatalf("%s: strict agent with a providers entry must be installed: %v (unsupported: %+v)", c.p, err, res.Unsupported)
		}
		for _, w := range c.want {
			if !strings.Contains(string(data), w) {
				t.Errorf("%s: %q missing from\n%s", c.p, w, data)
			}
		}
		if strings.Contains(string(data), "Grep") {
			t.Errorf("%s: Claude's tools must still not be mapped:\n%s", c.p, data)
		}
		if w := warningsMentioning(res, `agent "auditor"`); len(w) != 0 {
			t.Errorf("%s: an agent with its own native restriction is not widened: %v", c.p, w)
		}
	}

	// Kiro: JSON, the author's fields after name/description/prompt.
	_, base := applyAgents(t, m, kbRoot, configurator.ProviderKiro, provisioning.Lock{})
	data, err := os.ReadFile(filepath.Join(base, ".kiro", "agents", "auditor.json"))
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("kiro file is not JSON: %v\n%s", err, data)
	}
	for _, k := range []string{"tools", "allowedTools"} {
		l, ok := got[k].([]any)
		if !ok || len(l) != 1 || l[0] != "read" {
			t.Errorf("kiro %s = %v, want [read]\n%s", k, got[k], data)
		}
	}
	if got["name"] != "auditor" || !strings.HasPrefix(got["prompt"].(string), "Body.") {
		t.Errorf("kiro base fields changed: %q", data)
	}
}

func TestApply_ProvidersEntryScopesStrictToTheOtherClients(t *testing.T) {
	// Only codex has an entry: codex installs it, the rest skip it.
	src := "---\nname: auditor\ndescription: d\ntools: Read\nstrict_tools: true\nproviders:\n  codex: { sandbox_mode: read-only }\n---\nBody.\n"
	m, kbRoot := restrictedAgentManifest(t, map[string]string{"auditor": src})
	res, _ := applyAgents(t, m, kbRoot, configurator.ProviderCodex, provisioning.Lock{})
	if got := writtenOfKind(res.Written, "agent"); len(got) != 1 {
		t.Fatalf("codex has a native restriction: %+v", got)
	}
	for _, p := range []configurator.Provider{configurator.ProviderOpenCode, configurator.ProviderKiro, configurator.ProviderAntigravity} {
		res, _ := applyAgents(t, m, kbRoot, p, provisioning.Lock{})
		if got := writtenOfKind(res.Written, "agent"); len(got) != 0 {
			t.Errorf("%s: no restriction, strict agent must be skipped: %+v", p, got)
		}
	}
}

func TestApply_ProvidersEntryStopsTheWidenedWarningOnlyThere(t *testing.T) {
	src := "---\nname: explorer\ndescription: d\ntools: Read\nproviders:\n  codex: { sandbox_mode: read-only }\n---\nBody.\n"
	m, kbRoot := restrictedAgentManifest(t, map[string]string{"explorer": src})
	if res, _ := applyAgents(t, m, kbRoot, configurator.ProviderCodex, provisioning.Lock{}); len(warningsMentioning(res, `"explorer"`)) != 0 {
		t.Errorf("codex: %v", res.Warnings)
	}
	res, _ := applyAgents(t, m, kbRoot, configurator.ProviderOpenCode, provisioning.Lock{})
	if w := warningsMentioning(res, "providers.opencode"); len(w) != 1 {
		t.Errorf("opencode must still warn, and point at providers.opencode: %v", res.Warnings)
	}
}

func TestApply_ProvidersReservedKeyOrUnknownClientFailsTheTranslation(t *testing.T) {
	for _, bad := range []string{
		"providers:\n  codex: { name: other }\n",
		"providers:\n  nope: { a: b }\n",
	} {
		src := "---\nname: x\ndescription: d\n" + bad + "---\nBody.\n"
		m, kbRoot := restrictedAgentManifest(t, map[string]string{"x": src})
		base := t.TempDir()
		_, err := provisioning.Apply(provisioning.FilterForProvider(m, configurator.ProviderCodex), provisioning.ApplyOptions{
			KBRoots: map[string]string{"kb-a": kbRoot}, Provider: configurator.ProviderCodex, BaseDir: base, ApprovedMCP: approveAll(m),
		})
		if err == nil || !strings.Contains(err.Error(), "providers") {
			t.Errorf("%q: want an error naming providers, got %v", bad, err)
		}
		if _, statErr := os.Stat(filepath.Join(base, ".codex", "agents", "x.toml")); statErr == nil {
			t.Errorf("%q: nothing may be written", bad)
		}
	}
}

func TestParseAgentRestriction_ListsNativeClients(t *testing.T) {
	r := contract.ParseAgentRestriction([]byte(nativeAgentSrc))
	if r == nil || !strings.EqualFold(strings.Join(r.Native, ","), "antigravity,codex,kiro,opencode") {
		t.Fatalf("got %+v", r)
	}
}

func TestFrontmatter_NestedBlockIsNotFlattenedIntoSiblingKeys(t *testing.T) {
	raw, _, _ := okf.SplitFrontmatter(nativeAgentSrc)
	fm, err := okf.ParseFrontmatter(raw)
	if err != nil {
		t.Fatal(err)
	}
	// Before D291 the indented `tools:` lines became top-level keys.
	if v, _ := fm.Get("tools"); v == nil {
		t.Fatal("tools lost")
	}
	if _, ok := fm.Get("permission"); ok {
		t.Error("a nested key leaked to the top level")
	}
	if !strings.Contains(fm.Serialize(), "permission:\n      edit: deny") {
		t.Errorf("nested block lost on serialize:\n%s", fm.Serialize())
	}
}

// D320: an `@<server>` the client has no MCP entry for is named at sync; the
// agent is still installed with the entry verbatim (D291).
func TestSyncWarnsAbsentMCPServer(t *testing.T) {
	src := "---\nname: operator\ndescription: d\nproviders:\n  kiro: { tools: [\"@builtin\", \"@homeassistant/call_service\"] }\n---\nBody.\n"
	m, kbRoot := restrictedAgentManifest(t, map[string]string{"operator": src})

	res, base := applyAgents(t, m, kbRoot, configurator.ProviderKiro, provisioning.Lock{})
	w := warningsMentioning(res, "@homeassistant")
	if len(w) != 1 || !strings.Contains(w[0], `agent "operator" on kiro`) {
		t.Fatalf("want one warning naming agent, client and server, got %v", res.Warnings)
	}
	if len(warningsMentioning(res, "@builtin")) != 0 {
		t.Errorf("@builtin is not a server: %v", res.Warnings)
	}
	if _, err := os.Stat(filepath.Join(base, ".kiro", "agents", "operator.json")); err != nil {
		t.Errorf("the warning is advisory, the agent must still be installed: %v", err)
	}

	// Same agent, the server configured on the client: no warning.
	base = t.TempDir()
	mcp := filepath.Join(base, ".kiro", "settings", "mcp.json")
	if err := os.MkdirAll(filepath.Dir(mcp), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mcp, []byte(`{"mcpServers":{"homeassistant":{"command":"x"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := provisioning.Apply(provisioning.FilterForProvider(m, configurator.ProviderKiro), provisioning.ApplyOptions{
		KBRoots: map[string]string{"kb-a": kbRoot}, Provider: configurator.ProviderKiro, BaseDir: base,
	})
	if err != nil {
		t.Fatal(err)
	}
	if w := warningsMentioning(res, "@homeassistant"); len(w) != 0 {
		t.Errorf("configured server must not warn: %v", w)
	}
}

// Kiro CLI 3.x ignores `toolsSettings` and changes what `allowedTools` means
// when it upgrades the agent (#1717): the V2-only keys are named, the V3
// `permissions` is not, and `permissions` reaches the file verbatim.
func TestKiroV2OnlyKeyWarnings(t *testing.T) {
	parse := func(providers string) *okf.Frontmatter {
		fmRaw, _, _ := okf.SplitFrontmatter("---\nname: a\ndescription: d\n" + providers + "---\nBody\n")
		fm, err := okf.ParseFrontmatter(fmRaw)
		if err != nil {
			t.Fatal(err)
		}
		return fm
	}
	w := contract.KiroV2OnlyKeyWarnings(parse("providers:\n  kiro:\n    tools: [read]\n    allowedTools: [read]\n    toolsSettings:\n      shell: {}\n"))
	if len(w) != 2 || !strings.Contains(w[0], "allowedTools") || !strings.Contains(w[1], "toolsSettings") || !strings.Contains(w[0], "permissions") {
		t.Errorf("V2 keys not named: %q", w)
	}
	for _, ok := range []string{
		"providers:\n  kiro:\n    permissions:\n      rules: []\n",
		"providers:\n  codex: { allowedTools: [x] }\n",
		"",
	} {
		if w := contract.KiroV2OnlyKeyWarnings(parse(ok)); len(w) != 0 {
			t.Errorf("warned for %q: %q", ok, w)
		}
	}
}

// Antigravity rejects or hangs on retired legacy tool names (`view_file`,
// `write_to_file`, `replace_file_content`) and Claude PascalCase tool names
// (`Read`, `Bash`, ...) in `providers.antigravity.tools`: each is named with
// its active Antigravity replacement, while valid names draw no warning.
func TestAntigravityToolWarnings(t *testing.T) {
	parse := func(providers string) *okf.Frontmatter {
		fmRaw, _, _ := okf.SplitFrontmatter("---\nname: a\ndescription: d\n" + providers + "---\nBody\n")
		fm, err := okf.ParseFrontmatter(fmRaw)
		if err != nil {
			t.Fatal(err)
		}
		return fm
	}
	w := contract.AntigravityToolWarnings(parse("providers:\n  antigravity:\n    tools:\n      - send_message\n      - \" view_file \"\n      - write_to_file\n      - replace_file_content\n      - Read\n      - Write\n      - Edit\n      - Bash\n      - Grep\n      - Glob\n      - view_file\n"))
	wantPairs := [][2]string{
		{"view_file", "read_file"},
		{"write_to_file", "write_file"},
		{"replace_file_content", "edit_file"},
		{"Read", "read_file"},
		{"Write", "write_file"},
		{"Edit", "edit_file"},
		{"Bash", "run_command"},
		{"Grep", "run_command"},
		{"Glob", "run_command"},
	}
	if len(w) != len(wantPairs) {
		t.Fatalf("got %d Antigravity tool warnings, want %d: %q", len(w), len(wantPairs), w)
	}
	for i, pair := range wantPairs {
		if !strings.Contains(w[i], `"`+pair[0]+`"`) || !strings.Contains(w[i], `"`+pair[1]+`"`) {
			t.Errorf("warning[%d] = %q, want %q -> %q", i, w[i], pair[0], pair[1])
		}
		// Only Grep and Glob map to run_command for lack of a read-only search
		// tool: their warning must say that it grants shell execution.
		shellNote := strings.Contains(w[i], "runs shell commands") && strings.Contains(w[i], "commandExecutionPolicy") && strings.Contains(w[i], "read-only")
		if wantNote := pair[0] == "Grep" || pair[0] == "Glob"; shellNote != wantNote {
			t.Errorf("warning[%d] = %q: shell-execution note present = %v, want %v", i, w[i], shellNote, wantNote)
		}
	}
	// Comma-separated scalar (pasted from Claude Code frontmatter) and single scalar.
	wScalar := contract.AntigravityToolWarnings(parse("providers:\n  antigravity:\n    tools: Read, Grep, read_file\n"))
	if len(wScalar) != 2 || !strings.Contains(wScalar[0], `"Read"`) || !strings.Contains(wScalar[1], `"Grep"`) {
		t.Errorf("comma-separated scalar warnings = %q", wScalar)
	}
	wSingle := contract.AntigravityToolWarnings(parse("providers:\n  antigravity:\n    tools: view_file\n"))
	if len(wSingle) != 1 || !strings.Contains(wSingle[0], `"view_file"`) {
		t.Errorf("single scalar warnings = %q", wSingle)
	}
	for _, ok := range []string{
		"providers:\n  antigravity:\n    model: flash\n    tools:\n      - send_message\n      - read_file\n      - run_command\n      - manage_task\n",
		"providers:\n  antigravity:\n    tools: []\n",
		"providers:\n  antigravity:\n    tools: {}\n",
		"providers:\n  antigravity:\n    tools: null\n",
		"providers:\n  antigravity:\n    commandExecutionPolicy: sandbox\n",
		"providers:\n  kiro:\n    tools: [view_file, Read]\n",
		"",
	} {
		if w := contract.AntigravityToolWarnings(parse(ok)); len(w) != 0 {
			t.Errorf("warned for %q: %q", ok, w)
		}
	}
}

// An agent whose only native content is a providers entry is written once it
// is approved and not before, whatever the YAML spelling of the value.
func TestApply_ProvidersOnlyAgentWaitsForApproval(t *testing.T) {
	for name, providers := range map[string]string{
		"map":          "providers:\n  codex:\n    model: x\n",
		"block scalar": "providers: |\n  codex: { model: x }\n",
		"quoted":       "providers: \"{codex: {model: x}}\"\n",
	} {
		src := "---\nname: x\ndescription: d\n" + providers + "---\nBody.\n"
		m, kbRoot := restrictedAgentManifest(t, map[string]string{"x": src})
		for _, approved := range []bool{false, true} {
			base := t.TempDir()
			opts := provisioning.ApplyOptions{KBRoots: map[string]string{"kb-a": kbRoot}, Provider: configurator.ProviderCodex, BaseDir: base}
			if approved {
				opts.ApprovedMCP = approveAll(m)
			}
			res, err := provisioning.Apply(provisioning.FilterForProvider(m, configurator.ProviderCodex), opts)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			_, statErr := os.Stat(filepath.Join(base, ".codex", "agents", "x.toml"))
			if approved != (statErr == nil) {
				t.Errorf("%s approved=%v: written=%v, needs approval %d", name, approved, statErr == nil, len(res.NeedsApproval))
			}
			if !approved && len(res.NeedsApproval) != 1 {
				t.Errorf("%s: want one needs_approval, got %d", name, len(res.NeedsApproval))
			}
		}
	}
}
