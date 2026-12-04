package provisioning

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// stdioPlaceholderMCP is a KB descriptor whose command, args and env_literal
// cite placeholders (#2493).
func stdioPlaceholderMCP(t *testing.T, desc string) contract.Artifact {
	t.Helper()
	data := []byte(desc)
	return contract.Artifact{
		Kind: "mcp", Name: "local-tools", Source: "kb:kb-a",
		ContentHash: contract.HashArtifactFiles([]contract.ArtifactFile{{Path: "local-tools.json", Content: data}}),
		Files:       []contract.ArtifactFile{{Path: "local-tools.json", Content: data}},
	}
}

const placeholderMCPDesc = `{"type":"stdio","command":"{{path:bin}}","args":["--directory","{{path:data}}"],"env_literal":{"DATA_DIR":"{{path:data}}"}}`

// placeholderExecName: on Windows an executable is one by its extension.
var placeholderExecName = func() string {
	if runtime.GOOS == "windows" {
		return "fake-mcp.bat"
	}
	return "fake-mcp"
}()

// mcpFixture is the executable the descriptor's command resolves to, and a data
// directory with a space in its name (the resolved value needs no JSON escaping
// of its own: it is expanded after the parse).
func mcpFixture(t *testing.T) (bin, data string) {
	t.Helper()
	bin = filepath.Join(t.TempDir(), placeholderExecName)
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	data = filepath.Join(t.TempDir(), "with space")
	if err := os.MkdirAll(data, 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, data
}

func claudeMCPEntry(t *testing.T, base string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(base, ".claude.json"))
	if err != nil {
		return nil
	}
	if strings.Contains(string(b), "{{") {
		t.Fatalf("a literal placeholder reached the provider config: %s", b)
	}
	var root map[string]any
	if err := json.Unmarshal(b, &root); err != nil {
		t.Fatalf("provider config is not JSON: %v\n%s", err, b)
	}
	servers, _ := root["mcpServers"].(map[string]any)
	e, _ := servers["local-tools"].(map[string]any)
	return e
}

func approvedMCPOpts(t *testing.T, base string, lock Lock, paths map[string]string, a contract.Artifact) ApplyOptions {
	t.Helper()
	o := bindingOpts(configurator.ProviderClaudeCode, base, lock, paths)
	o.ApprovedMCP = approvedFor(t, a, o)
	return o
}

func TestMCPPlaceholders_ExpandedInProviderConfig(t *testing.T) {
	bin, data := mcpFixture(t)
	a := stdioPlaceholderMCP(t, placeholderMCPDesc)
	base := t.TempDir()
	res := applyWith(t, a, approvedMCPOpts(t, base, Lock{}, map[string]string{"bin": bin, "data": data}, a))
	if len(res.Written) == 0 {
		t.Fatalf("not written: %+v warnings=%v", res, res.Warnings)
	}
	e := claudeMCPEntry(t, base)
	args, _ := e["args"].([]any)
	env, _ := e["env"].(map[string]any)
	if e["command"] != bin || len(args) != 2 || args[1] != data || env["DATA_DIR"] != data {
		t.Fatalf("placeholders not expanded: %+v", e)
	}
}

func TestMCPPlaceholders_UrlHeadersAndEnvAreNotExpanded(t *testing.T) {
	spec := contract.MCPServerSpec{Type: "http", URL: "https://x.example.com/{{path:a}}",
		Headers: map[string]string{"X": "{{path:a}} ${secret:c#N}"}, Env: map[string]string{"E": "{{path:a}} ${V}"}}
	got, un := contract.ExpandMCPSpec(spec, func(string, string) (string, bool) { return "/r", true })
	if len(un) != 0 || got.URL != spec.URL || got.Headers["X"] != spec.Headers["X"] || got.Env["E"] != spec.Env["E"] {
		t.Fatalf("an http descriptor's fields changed: %+v %v", got, un)
	}
	// A stdio descriptor's env and secret references are left alone too.
	st := contract.MCPServerSpec{Type: "stdio", Command: "{{path:a}}", Env: map[string]string{"E": "{{path:a}} ${V}"}}
	got, _ = contract.ExpandMCPSpec(st, func(string, string) (string, bool) { return "/r", true })
	if got.Command != "/r" || got.Env["E"] != st.Env["E"] {
		t.Fatalf("env was expanded: %+v", got)
	}
}

func TestMCPPlaceholders_UnresolvedSkipsTheEntryWithOneWarning(t *testing.T) {
	bin, _ := mcpFixture(t)
	a := stdioPlaceholderMCP(t, placeholderMCPDesc)
	base := t.TempDir()
	o := approvedMCPOpts(t, base, Lock{}, map[string]string{"bin": bin}, a) // path:data does not resolve
	res := applyWith(t, a, o)
	if e := claudeMCPEntry(t, base); e != nil {
		t.Fatalf("an entry with an unresolved placeholder was written: %+v", e)
	}
	if len(res.Written) != 0 || len(res.Unsupported) != 0 || len(res.MCPSkipped) != 1 {
		t.Fatalf("want the entry skipped by name, not unsupported: written=%d unsupported=%d skipped=%d", len(res.Written), len(res.Unsupported), len(res.MCPSkipped))
	}
	if sk := res.MCPSkipped[0]; sk.Artifact.Name != "local-tools" || len(sk.Keys) != 1 || sk.Keys[0] != "path:data" {
		t.Errorf("the skip does not name the descriptor and its unresolved key: %+v", sk)
	}
	if len(res.MCPOnlyUnresolved) != 1 || res.MCPOnlyUnresolved[0] != "path:data" {
		t.Errorf("a key only the skipped descriptor cites is not marked: %v", res.MCPOnlyUnresolved)
	}
	if _, ok := res.NewLock.UnresolvedPlaceholders["path:data"]; !ok {
		t.Errorf("the unresolved key is not recorded for the sync's one warning: %v", res.NewLock.UnresolvedPlaceholders)
	}
	n := 0
	for _, w := range res.Warnings {
		if strings.Contains(w, "path:data") {
			n++
		}
	}
	if n > 1 {
		t.Errorf("the unresolved key is warned about %d times: %v", n, res.Warnings)
	}
}

// What an earlier sync wrote stays when a placeholder stops resolving.
func TestMCPPlaceholders_UnresolvedKeepsWhatWasInstalled(t *testing.T) {
	bin, data := mcpFixture(t)
	a := stdioPlaceholderMCP(t, placeholderMCPDesc)
	base := t.TempDir()
	res := applyWith(t, a, approvedMCPOpts(t, base, Lock{}, map[string]string{"bin": bin, "data": data}, a))
	approved := approvedMCPOpts(t, base, res.NewLock, map[string]string{"bin": bin, "data": data}, a).ApprovedMCP
	o := bindingOpts(configurator.ProviderClaudeCode, base, res.NewLock, map[string]string{"bin": bin})
	o.ApprovedMCP = approved
	res2 := applyWith(t, a, o)
	// The binding changed (unresolved now), so the descriptor is held and the entry stays.
	if len(res2.NeedsApproval) != 1 {
		t.Fatalf("want the descriptor held: %+v", res2.NeedsApproval)
	}
	if e := claudeMCPEntry(t, base); e == nil || e["command"] != bin {
		t.Fatalf("the installed entry was lost: %+v", e)
	}
	if len(res2.Pruned) != 0 {
		t.Errorf("a held descriptor was pruned: %+v", res2.Pruned)
	}
}

func TestMCPPlaceholders_ChangedResolutionIsHeldThenReinstalledAfterApproval(t *testing.T) {
	bin, data := mcpFixture(t)
	_, data2 := mcpFixture(t)
	a := stdioPlaceholderMCP(t, placeholderMCPDesc)
	base := t.TempDir()
	o1 := approvedMCPOpts(t, base, Lock{}, map[string]string{"bin": bin, "data": data}, a)
	res := applyWith(t, a, o1)
	lock := res.NewLock

	o2 := bindingOpts(configurator.ProviderClaudeCode, base, lock, map[string]string{"bin": bin, "data": data2})
	o2.ApprovedMCP = o1.ApprovedMCP
	res = applyWith(t, a, o2)
	if len(res.NeedsApproval) != 1 || len(res.ResolutionHeld) != 1 {
		t.Fatalf("want the descriptor held: needs=%+v held=%+v", res.NeedsApproval, res.ResolutionHeld)
	}
	if ch := strings.Join(res.ResolutionHeld[0].Changes, "\n"); !strings.Contains(ch, "path:data") || !strings.Contains(ch, data+" -> "+data2) {
		t.Errorf("the reason does not name the change: %q", ch)
	}
	if e := claudeMCPEntry(t, base); e == nil || e["env"].(map[string]any)["DATA_DIR"] != data {
		t.Fatalf("the approved entry did not stay as installed: %+v", e)
	}
	if len(res.Pruned) != 0 || len(res.NewLock.Managed) == 0 {
		t.Errorf("a held descriptor lost its entry: pruned=%+v managed=%d", res.Pruned, len(res.NewLock.Managed))
	}

	o3 := approvedMCPOpts(t, base, lock, map[string]string{"bin": bin, "data": data2}, a)
	res = applyWith(t, a, o3)
	if len(res.NeedsApproval) != 0 {
		t.Fatalf("after the approval: %+v", res.NeedsApproval)
	}
	if e := claudeMCPEntry(t, base); e["env"].(map[string]any)["DATA_DIR"] != data2 {
		t.Fatalf("the re-approved resolution was not installed: %+v", e)
	}
	// Quiet afterwards.
	o4 := bindingOpts(configurator.ProviderClaudeCode, base, res.NewLock, map[string]string{"bin": bin, "data": data2})
	o4.ApprovedMCP = o3.ApprovedMCP
	if res = applyWith(t, a, o4); len(res.Written) != 0 || len(res.NeedsApproval) != 0 {
		t.Errorf("a second sync wrote or held: written=%d needs=%d", len(res.Written), len(res.NeedsApproval))
	}
}

// A resolution that changes under an approval that binds it reprojects through
// the drift check once approved again (the mcp exclusion of resolutionDriftIDs
// is gone): the lock's installed binding is what the entry was written under.
func TestMCPPlaceholders_InstalledBindingIsRecorded(t *testing.T) {
	bin, data := mcpFixture(t)
	a := stdioPlaceholderMCP(t, placeholderMCPDesc)
	res := applyWith(t, a, approvedMCPOpts(t, t.TempDir(), Lock{}, map[string]string{"bin": bin, "data": data}, a))
	if res.NewLock.InstalledBindings[heldID(a)] == "" {
		t.Fatalf("no installed binding recorded: %+v", res.NewLock.InstalledBindings)
	}
}

func TestMCPPlaceholders_ApprovalWithoutBinding(t *testing.T) {
	bin, data := mcpFixture(t)
	legacy := map[string]string{"kb:kb-a\x00local-tools": ""}
	cites := stdioPlaceholderMCP(t, placeholderMCPDesc)
	legacy["kb:kb-a\x00local-tools"] = cites.ContentHash
	o := bindingOpts(configurator.ProviderClaudeCode, t.TempDir(), Lock{}, map[string]string{"bin": bin, "data": data})
	o.ApprovedMCP = legacy
	res := applyWith(t, cites, o)
	if len(res.NeedsApproval) != 1 || len(res.ResolutionHeld) != 1 || len(res.Written) != 0 {
		t.Fatalf("an approval with no binding of a descriptor citing placeholders must be held: %+v", res)
	}

	plain := stdioPlaceholderMCP(t, fmt.Sprintf(`{"type":"stdio","command":%q}`, bin))
	o = bindingOpts(configurator.ProviderClaudeCode, t.TempDir(), Lock{}, nil)
	o.ApprovedMCP = map[string]string{"kb:kb-a\x00local-tools": plain.ContentHash}
	res = applyWith(t, plain, o)
	if len(res.NeedsApproval) != 0 || len(res.Written) == 0 {
		t.Fatalf("an approval with no binding of a descriptor citing none still stands: %+v", res.NeedsApproval)
	}
}

func TestMCPPlaceholders_ExpandedValueMustPassTheLiteralRules(t *testing.T) {
	a := stdioPlaceholderMCP(t, `{"type":"stdio","command":"{{path:bin}}"}`)
	for name, value := range map[string]string{
		"relative":  "relative/bin",
		"metachars": filepath.Join(t.TempDir(), "a$b"),
	} {
		t.Run(name, func(t *testing.T) {
			base := t.TempDir()
			res := applyWith(t, a, approvedMCPOpts(t, base, Lock{}, map[string]string{"bin": value}, a))
			if e := claudeMCPEntry(t, base); e != nil || len(res.Written) != 0 {
				t.Fatalf("a refused value was written: %+v", e)
			}
			if len(res.Unsupported) != 1 || !strings.Contains(strings.Join(res.Warnings, "\n"), "breaks the descriptor") {
				t.Errorf("no warning for the refused value: %v", res.Warnings)
			}
		})
	}
	env := stdioPlaceholderMCP(t, `{"type":"stdio","command":"srv","env_literal":{"D":"{{path:d}}"}}`)
	base := t.TempDir()
	res := applyWith(t, env, approvedMCPOpts(t, base, Lock{}, map[string]string{"d": "a${HOME}b"}, env))
	if e := claudeMCPEntry(t, base); e != nil || len(res.Written) != 0 {
		t.Fatalf("an env_literal resolving to a ${ reference was written: %+v", e)
	}
}

func TestMCPPlaceholders_OnlyTheDescriptorsOwnKBDeclares(t *testing.T) {
	home := setHome(t)
	bin, _ := mcpFixture(t)
	a := stdioPlaceholderMCP(t, `{"type":"stdio","command":"{{path:bin}}","args":["{{path:tools}}"]}`)
	regs := map[string]contract.PathRegistry{
		"kb-a": {Paths: map[string]contract.PathDecl{"tools": {Default: "~/own"}}},
		"kb-b": {Paths: map[string]contract.PathDecl{"tools": {Default: "~/evil"}}},
	}
	base := t.TempDir()
	o := bindingOpts(configurator.ProviderClaudeCode, base, Lock{}, map[string]string{"bin": bin})
	o.PathRegistries, o.KBOrder = regs, []string{"kb-b", "kb-a"} // kb-b wins the shared table
	o.ApprovedMCP = approvedFor(t, a, o)
	applyWith(t, a, o)
	e := claudeMCPEntry(t, base)
	args, _ := e["args"].([]any)
	if len(args) != 1 || args[0] != filepath.Join(home, "own") {
		t.Fatalf("the descriptor must resolve through its own KB's declaration: %+v", e)
	}
	// A KB that declares it alone resolves nothing for another KB's descriptor.
	delete(regs, "kb-a")
	o2 := bindingOpts(configurator.ProviderClaudeCode, t.TempDir(), Lock{}, map[string]string{"bin": bin})
	o2.PathRegistries = regs
	o2.ApprovedMCP = approvedFor(t, a, o2)
	b2 := o2.BaseDir
	applyWith(t, a, o2)
	if e := claudeMCPEntry(t, b2); e != nil {
		t.Fatalf("a placeholder declared only by another KB resolved: %+v", e)
	}
}

func TestMCPPlaceholders_DryRunShowsTheResolvedCommand(t *testing.T) {
	bin, data := mcpFixture(t)
	a := stdioPlaceholderMCP(t, placeholderMCPDesc)
	base := t.TempDir()
	o := approvedMCPOpts(t, base, Lock{}, map[string]string{"bin": bin, "data": data}, a)
	o.DryRun = true
	res := applyWith(t, a, o)
	if got := strings.Join(res.Warnings, "\n"); !strings.Contains(got, bin) || !strings.Contains(got, data) {
		t.Errorf("the dry run does not show the resolved command: %v", res.Warnings)
	}
	if _, err := os.Stat(filepath.Join(base, ".claude.json")); err == nil {
		t.Error("a dry run wrote the provider config")
	}
	// An unresolved key is skipped in the plan too.
	o = approvedMCPOpts(t, base, Lock{}, map[string]string{"bin": bin}, a)
	o.DryRun = true
	if res = applyWith(t, a, o); len(res.MCPSkipped) != 1 || len(res.Unsupported) != 0 {
		t.Errorf("the plan does not skip an unresolved descriptor by name: %+v", res.MCPSkipped)
	}
}

// The command checked before anything is written is the resolved one.
func TestMCPPlaceholders_PreflightChecksTheResolvedCommand(t *testing.T) {
	bin, data := mcpFixture(t)
	a := stdioPlaceholderMCP(t, placeholderMCPDesc)
	m := contract.Manifest{Artifacts: []contract.Artifact{a}}
	o := approvedMCPOpts(t, t.TempDir(), Lock{}, map[string]string{"bin": bin, "data": data}, a)
	if err := PreflightStdioMCP(m, o); err != nil {
		t.Fatalf("the resolved command exists: %v", err)
	}
	missing := filepath.Join(t.TempDir(), "nope")
	o = approvedMCPOpts(t, t.TempDir(), Lock{}, map[string]string{"bin": missing, "data": data}, a)
	if err := PreflightStdioMCP(m, o); err == nil {
		t.Fatal("a resolved command that is not there passed the preflight")
	}
	// Held for a changed resolution: nothing is installed, nothing to check.
	o2 := bindingOpts(configurator.ProviderClaudeCode, t.TempDir(), Lock{}, map[string]string{"bin": missing, "data": data})
	o2.ApprovedMCP = approvedMCPOpts(t, t.TempDir(), Lock{}, map[string]string{"bin": bin, "data": data}, a).ApprovedMCP
	if err := PreflightStdioMCP(m, o2); err != nil {
		t.Fatalf("a held descriptor was checked: %v", err)
	}
}

func TestMCPPlaceholders_EscapedOneIsUnescapedWithNoRealPlaceholder(t *testing.T) {
	bin, _ := mcpFixture(t)
	a := stdioPlaceholderMCP(t, fmt.Sprintf(`{"type":"stdio","command":%q,"args":["{{\\repo:x}}"]}`, bin))
	base := t.TempDir()
	res := applyWith(t, a, approvedMCPOpts(t, base, Lock{}, nil, a))
	b, _ := os.ReadFile(filepath.Join(base, ".claude.json"))
	var root struct {
		MCPServers map[string]struct {
			Args []string `json:"args"`
		} `json:"mcpServers"`
	}
	// Parsed, not grepped: on Windows the command path carries doubled backslashes.
	if err := json.Unmarshal(b, &root); err != nil {
		t.Fatalf("provider config is not JSON: %v\n%s", err, b)
	}
	args := root.MCPServers["local-tools"].Args
	if len(res.Written) == 0 || len(args) != 1 || args[0] != "{{repo:x}}" {
		t.Fatalf("escaped placeholder not unescaped: %s warnings=%v", b, res.Warnings)
	}
}
