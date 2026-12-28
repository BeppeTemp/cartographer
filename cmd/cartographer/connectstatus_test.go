package main

import (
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
)

// symlinkedOpenCodeDir makes dir/.config/opencode a link to a real directory
// elsewhere: the whole OpenCode destination is behind a symlink (D148).
func symlinkedOpenCodeDir(t *testing.T, dir string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("symlink semantics differ on Windows")
	}
	real := filepath.Join(t.TempDir(), "dotfiles", "opencode")
	if err := os.MkdirAll(real, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, ".config"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(dir, ".config", "opencode")); err != nil {
		t.Fatal(err)
	}
}

// A provider whose destination is a symlink is "not connected", names what was
// refused, announces no MCP entry, and earns exit 3 (#1693).
func TestCmdConnect_ASymlinkedProviderIsNotConnectedAndExitsThree(t *testing.T) {
	srv := multiKBServer(t, `{"status":"ok","kbs":[{"name":"alpha"}]}`)
	defer srv.Close()
	dir := t.TempDir()
	setHome(t, dir)
	symlinkedOpenCodeDir(t, dir)
	var code int
	out := withStdout(t, func() {
		withStderr(t, func() {
			code = cmdConnect([]string{"opencode", "--no-input", "--server-url", srv.URL + "/mcp"})
		})
	})
	if code != exitPartiallyConnected {
		t.Errorf("exit = %d, want %d", code, exitPartiallyConnected)
	}
	if !strings.Contains(out, "not connected: opencode (MCP entry") || !strings.Contains(out, "skipped: destination is a symlink)") {
		t.Errorf("output = %q, want the not connected line naming the MCP entry", out)
	}
	if strings.Contains(out, "connected: opencode") && !strings.Contains(out, "not connected: opencode") {
		t.Errorf("output = %q, announces a connection", out)
	}
	if strings.Contains(out, "wrote MCP entry") {
		t.Errorf("output = %q, announces an MCP entry that was refused", out)
	}
}

// Only the MCP entry refused is "not connected"; only a hook refused is
// "partially connected": the agent still reaches Cartographer.
func TestPrintConnectResult_StatesByWhatWasRefused(t *testing.T) {
	cases := []struct {
		name    string
		skipped map[string][]string
		want    string
		code    int
	}{
		{"clean", nil, "connected: claude\n", 0},
		{"partial", map[string][]string{"claude": {"bootstrap hook", "skills"}}, "partially connected: claude (skipped: bootstrap hook, skills: destination is a symlink)", exitPartiallyConnected},
		{"mcp refused", map[string][]string{"claude": {"MCP entry", "skills"}}, "not connected: claude (MCP entry, skills skipped: destination is a symlink)", exitPartiallyConnected},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var code int
			claude := []string{"claude"}
			skill := []contract.Artifact{{Kind: "skill", Name: "s"}}
			applied := map[string]provisioning.AppliedResult{"claude": {Refused: skill, RefusedLink: skill}}
			out := withStdout(t, func() {
				code = printConnectResult(t.TempDir(), claude, connectOptions{}, connectResult{Providers: claude, Skipped: c.skipped, Applied: applied})
			})
			if code != c.code || !strings.Contains(out, c.want) {
				t.Errorf("code %d, output %q; want code %d containing %q", code, out, c.code, c.want)
			}
		})
	}
}

// A refused hook alone (Claude's settings.json is a link) is partial, in a real
// connect: the MCP entry is written and announced, the hook is not.
func TestDoConnect_ARefusedHookAloneIsPartial(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink semantics differ on Windows")
	}
	srv := multiKBServer(t, `{"status":"ok","kbs":[{"name":"alpha"}]}`)
	defer srv.Close()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(target, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, ".claude", "settings.json")); err != nil {
		t.Fatal(err)
	}
	res, err := doConnect(connectOptions{Providers: []string{"claude"}, Dir: dir, ServerURL: srv.URL + "/mcp", Name: "cartographer"})
	if err != nil {
		t.Fatal(err)
	}
	skipped := res.Skipped["claude"]
	if len(skipped) == 0 || skipped[0] == partMCPEntry {
		t.Fatalf("skipped = %v, want the hook but not the MCP entry", skipped)
	}
	if len(res.MCPEntries) == 0 {
		t.Errorf("MCPEntries empty: the written entry must still be announced")
	}
	line, ok := providerStatusLine("claude", skipped, provisioning.AppliedResult{}, false, "")
	if ok || !strings.HasPrefix(line, "partially connected: claude") {
		t.Errorf("status = %q (%v), want partially connected", line, ok)
	}
}

// A refused MCP config in a real doConnect: not announced, named as skipped.
// One provider only: opencode and claude share the entry name, so a second
// provider's write would announce it and hide a regression of the filter.
func TestDoConnect_ARefusedMCPEntryIsNotAnnounced(t *testing.T) {
	srv := multiKBServer(t, `{"status":"ok","kbs":[{"name":"alpha"}]}`)
	defer srv.Close()
	dir := t.TempDir()
	symlinkedOpenCodeDir(t, dir)
	res, err := doConnect(connectOptions{Providers: []string{"opencode"}, Dir: dir, ServerURL: srv.URL + "/mcp", Name: "cartographer"})
	if err != nil {
		t.Fatal(err)
	}
	if got := res.Skipped["opencode"]; len(got) == 0 || got[0] != partMCPEntry {
		t.Errorf("opencode skipped = %v, want the MCP entry first", got)
	}
	if len(res.MCPEntries) != 0 {
		t.Errorf("MCPEntries = %v, want none: the only entry was refused", res.MCPEntries)
	}
}

// A refused removal (a prune behind a link) is a warning, not an unwired part:
// the provider stays connected (#1693).
func TestSkippedParts_ARefusedRemovalIsNotASkippedPart(t *testing.T) {
	applied := map[string]provisioning.AppliedResult{"claude": {
		RefusedRemovals: []contract.Artifact{{Kind: "skill", Name: "old"}},
	}}
	skipped := skippedParts(nil, nil, applied)
	if len(skipped["claude"]) != 0 {
		t.Fatalf("skipped = %v, want none", skipped["claude"])
	}
	if line, ok := providerStatusLine("claude", skipped["claude"], provisioning.AppliedResult{}, false, ""); !ok || line != "connected: claude" {
		t.Errorf("status = %q (%v), want connected", line, ok)
	}
	// A refused write of the same kind still counts.
	applied["claude"] = provisioning.AppliedResult{Refused: []contract.Artifact{{Kind: "skill", Name: "new"}}}
	if got := skippedParts(nil, nil, applied)["claude"]; len(got) != 1 || got[0] != "skills" {
		t.Errorf("skipped = %v, want [skills]", got)
	}
}

// Each cause of a refusal in one run keeps its own words.
func TestConnectStatus_EachCauseHasItsOwnWords(t *testing.T) {
	art := func(kind, name string) contract.Artifact { return contract.Artifact{Kind: kind, Name: name} }
	changed, link, invalid, config := art("hook", "c"), art("skill", "l"), art("hook", "i"), art("mcp", "u")
	const (
		changedWords = "changed by another process"
		linkWords    = "destination is a symlink"
		invalidWords = "refused artifact"
		configWords  = "not valid JSON or TOML"
	)
	for name, tc := range map[string]struct {
		applied provisioning.AppliedResult
		want    []string
	}{
		"changed alone": {provisioning.AppliedResult{
			Refused: []contract.Artifact{changed}, RefusedChanged: []contract.Artifact{changed}, ChangedFile: "f",
		}, []string{changedWords}},
		"changed and symlink": {provisioning.AppliedResult{
			Refused: []contract.Artifact{changed, link}, RefusedChanged: []contract.Artifact{changed}, ChangedFile: "f",
			RefusedLink: []contract.Artifact{link},
		}, []string{changedWords, linkWords}},
		"changed and invalid of the same kind": {provisioning.AppliedResult{
			Refused: []contract.Artifact{changed, invalid}, RefusedChanged: []contract.Artifact{changed},
			RefusedInvalid: []contract.Artifact{invalid}, ChangedFile: "f",
		}, []string{changedWords, invalidWords}},
		"changed and unreadable config": {provisioning.AppliedResult{
			Refused: []contract.Artifact{changed, config}, RefusedChanged: []contract.Artifact{changed, config},
			ChangedFile: "f", InvalidFile: "g",
		}, []string{changedWords, configWords}},
		"refused removal alone": {provisioning.AppliedResult{
			RefusedRemovals: []contract.Artifact{link}, ChangedFile: "f",
		}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			applied := map[string]provisioning.AppliedResult{"claude": tc.applied}
			skipped := skippedParts(nil, nil, applied)
			line, ok := providerStatusLine("claude", skipped["claude"], tc.applied, false, "")
			if tc.want == nil {
				if !ok || line != "connected: claude" {
					t.Errorf("line = %q, connected = %v", line, ok)
				}
				return
			}
			for _, words := range []string{changedWords, linkWords, invalidWords, configWords} {
				if got := strings.Contains(line, words); ok || got != slices.Contains(tc.want, words) {
					t.Errorf("%q in line = %v, connected = %v: %q", words, got, ok, line)
				}
			}
			if strings.Contains(line, partChangedFile) {
				t.Errorf("the changed file is listed as a part: %q", line)
			}
		})
	}
}

// A bootstrap hook refused over an invalid config.toml names that file, and no
// symlink: registering a Codex hook reads it.
func TestConnectStatus_AHookOverAnInvalidConfigTomlIsNotASymlink(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".codex", "config.toml")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	old := "[[hooks.SessionStart]]\n[[hooks.SessionStart.hooks]]\ncommand = \".codex/hooks/cartographer-bootstrap/run.sh\"\n[broken\n"
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	_, refused, err := ensureBootstrapRefusals([]string{"codex"}, dir, false)
	if err != nil {
		t.Fatal(err)
	}
	line, ok := providerStatusLine("codex", refused["codex"], provisioning.AppliedResult{}, false, "")
	if ok || !strings.Contains(line, "not valid JSON or TOML") || strings.Contains(line, "symlink") {
		t.Errorf("parts = %v, line = %q (%v)", refused["codex"], line, ok)
	}
}

// sync shares printMCPEntryLines: a refused provider's entry is not announced.
func TestCmdSync_ARefusedEntryIsNotAnnounced(t *testing.T) {
	srv := multiKBServer(t, `{"status":"ok","version":"9","kbs":[{"name":"alpha"}]}`)
	defer srv.Close()
	dir := t.TempDir()
	setHome(t, dir)
	cfg := &clientconfig.Config{ServerURL: srv.URL + "/mcp", ServerName: "wiki", Token: "${TOKEN}", Agents: []string{"opencode"}, KnownKBs: []string{"alpha"}}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	symlinkedOpenCodeDir(t, dir)
	out := withStdout(t, func() { withStderr(t, func() { cmdSync(nil) }) })
	if strings.Contains(out, "wrote MCP entry") {
		t.Errorf("output = %q, announces a refused entry", out)
	}
}

// Doctor must not send the operator to `cartographer reconnect` when the config
// is behind a link reconnect refuses too (#1693).
func TestRunDoctor_MCPEntryFixNamesTheSymlink(t *testing.T) {
	doctorStubs(t, []string{"opencode"}, false)
	dir := doctorFixture(t, "opencode")
	// Replace the written config's directory with a link to a copy lacking the entry.
	cfgDir := filepath.Join(dir, ".config", "opencode")
	real := filepath.Join(t.TempDir(), "real")
	if err := os.MkdirAll(real, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(cfgDir); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, cfgDir); err != nil {
		t.Fatal(err)
	}
	f := findingsFor(runDoctor(dir, ""), "mcp-entries")
	if len(f) == 0 {
		t.Fatal("no mcp-entries finding for a missing entry")
	}
	if strings.Contains(f[0].Fix, "cartographer reconnect") && !strings.Contains(f[0].Fix, "symlink") {
		t.Errorf("fix = %q, want it to name the symlink", f[0].Fix)
	}
	if !strings.Contains(f[0].Fix, cfgDir) {
		t.Errorf("fix = %q, want the link %s named", f[0].Fix, cfgDir)
	}
	if !strings.Contains(f[0].Fix, "cartographer client symlinks opencode --add") {
		t.Errorf("fix = %q, want the allow_symlinks alternative", f[0].Fix)
	}
}

// A kind the server chose reaches the connect status line: it is escaped, so a
// control character in it cannot drive the terminal (#1693).
func TestSkippedParts_AServerChosenKindIsEscaped(t *testing.T) {
	applied := map[string]provisioning.AppliedResult{
		"claude": {Refused: []contract.Artifact{{Kind: "sk\x1b[2Jill", Name: "x"}}},
	}
	for _, parts := range skippedParts(nil, nil, applied) {
		for _, part := range parts {
			if strings.ContainsRune(part, '\x1b') {
				t.Errorf("skipped part %q carries a raw ESC", part)
			}
		}
	}
}

// A refused instructions block names "instructions", not "instructionss": the
// kind is plural already (#2134).
func TestSkippedParts_InstructionsIsNotPluralizedTwice(t *testing.T) {
	applied := map[string]provisioning.AppliedResult{"claude": {
		Refused: []contract.Artifact{{Kind: "instructions", Name: "kb-a"}, {Kind: "skill", Name: "x"}},
	}}
	got := skippedParts(nil, nil, applied)["claude"]
	if want := []string{"instructions", "skills"}; !slices.Equal(got, want) {
		t.Fatalf("skipped = %v, want %v", got, want)
	}
	var b strings.Builder
	syncRefusedExit(&b, syncResult{Refused: map[string][]string{"claude": got}})
	if strings.Contains(b.String(), "instructionss") || !strings.Contains(b.String(), "claude (instructions, skills skipped)") {
		t.Errorf("refusal line = %q", b.String())
	}
}

func TestProviderStatusLine_AConfigFileRefusalKeepsTheOtherCauses(t *testing.T) {
	for _, config := range []string{partChangedConfig, partUnusableConfig} {
		line, _ := providerStatusLine("claude", []string{config, "skills", "agents"}, provisioning.AppliedResult{
			Refused:        []contract.Artifact{{Kind: "skill", Name: "s"}, {Kind: "agent", Name: "a"}},
			RefusedInvalid: []contract.Artifact{{Kind: "skill", Name: "s"}},
			RefusedLink:    []contract.Artifact{{Kind: "agent", Name: "a"}},
		}, false, "")
		for _, want := range []string{"skills: refused artifact", "agents skipped: destination is a symlink (replace the link"} {
			if !strings.Contains(line, want) {
				t.Errorf("%s: line %q lacks %q", config, line, want)
			}
		}
	}
}

// #3048 in connect: a copy that could not be made has its own words, in the
// status line and in setup's closing advice, and no word on links.
func TestConnectStatus_ACopyThatCouldNotBeMadeIsNotALink(t *testing.T) {
	a := contract.Artifact{Kind: "skill", Name: "s", Source: "kb:kb-a"}
	applied := map[string]provisioning.AppliedResult{"claude": {Refused: []contract.Artifact{a}, RefusedCopy: []contract.Artifact{a}}}
	resetConnectRefusals(t)
	copies := filepath.Join(t.TempDir(), "copies")
	var out strings.Builder
	code := printProviderStatuses(&out, []string{"claude"}, skippedParts(nil, nil, applied), applied, nil, copies)
	want := "partially connected: claude (skipped: skills: the edited files could not be copied: close the program that holds them, or check space and write access in " + copies + ", then run sync again)\n"
	if code != exitPartiallyConnected || out.String() != want {
		t.Errorf("exit %d, line %q, want %q", code, out.String(), want)
	}
	if fix := setupRefusalFix(); !strings.Contains(fix, "could not be copied") || strings.Contains(fix, "link") {
		t.Errorf("setup advice = %q", fix)
	}
}

// An unknown cause gets no advice.
func TestConnectStatus_AnUnknownCauseGetsNoAdvice(t *testing.T) {
	a := contract.Artifact{Kind: "skill", Name: "s", Source: "kb:kb-a"}
	applied := map[string]provisioning.AppliedResult{"claude": {Refused: []contract.Artifact{a}}}
	resetConnectRefusals(t)
	var out strings.Builder
	printProviderStatuses(&out, []string{"claude"}, skippedParts(nil, nil, applied), applied, nil, t.TempDir())
	if want := "partially connected: claude (skipped: skills)\n"; out.String() != want {
		t.Errorf("line %q, want %q", out.String(), want)
	}
	if fix := setupRefusalFix(); fix != "" {
		t.Errorf("setup advice = %q, want none", fix)
	}
}

// An MCP entry refused for a corrupted marker block is no link, in the status
// line of connect and in setup's closing advice.
func TestCmdConnect_ACorruptedMarkerBlockIsNotALink(t *testing.T) {
	srv := multiKBServer(t, `{"status":"ok","kbs":[{"name":"alpha"}]}`)
	defer srv.Close()
	dir := t.TempDir()
	setHome(t, dir)
	resetConnectRefusals(t)
	path := filepath.Join(dir, ".codex", "config.toml")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	begin := configurator.CodexMCPBlockBegin + "\n"
	if err := os.WriteFile(path, []byte(begin+begin+configurator.CodexMCPBlockEnd+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var code int
	var errOut string
	out := withStdout(t, func() {
		errOut = withStderr(t, func() {
			code = cmdConnect([]string{"codex", "--no-input", "--server-url", srv.URL + "/mcp"})
		})
	})
	if code != exitPartiallyConnected || !strings.Contains(out, "not connected: codex (MCP entry skipped: its marker block is corrupted: fix the markers by hand") {
		t.Fatalf("exit %d, output %q, stderr %q", code, out, errOut)
	}
	if strings.Contains(out, "symlink") {
		t.Errorf("output = %q, calls a corrupted block a link", out)
	}
	if fix := setupRefusalFix(); !strings.Contains(fix, "fix the markers by hand") || strings.Contains(fix, "link") {
		t.Errorf("setup advice = %q", fix)
	}
}

// resetConnectRefusals clears what connect remembers for setup's closing line,
// now and after the test.
func resetConnectRefusals(t *testing.T) {
	t.Helper()
	reset := func() {
		connectNotWired = nil
		connectLinkRefused, connectCopyFailed, connectInvalidRefused, connectMarkersCorrupt = false, false, false, false
		connectUnusableConfig, connectChangedConfig = false, false
	}
	reset()
	t.Cleanup(reset)
}
