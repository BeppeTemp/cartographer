package provisioning_test

// Test per il provisioning kind "mcp" (D69): server MCP di terze parti
// distribuiti da una KB via mcp/<nome>.json, materializzati come merge nel
// config nativo di ciascun provider (internal/provisioning/mcpsettings.go).

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/execbit"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// writeMCPFixture writes mcp/<name>.json in kbRoot with the given content.
func writeMCPFixture(t *testing.T, kbRoot, name, content string) {
	t.Helper()
	mcpDir := filepath.Join(kbRoot, "mcp")
	if err := os.MkdirAll(mcpDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mcpDir, name+".json"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// writeFakeExecutable writes a shell script at path that records its own
// invocation into markerPath so a test can assert Cartographer never runs a
// provisioned stdio MCP server.
func writeFakeExecutable(t *testing.T, path, markerPath string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("#!/bin/sh\ntouch \""+markerPath+"\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

// fakeExecName is the file name the preflight's PATH lookup can resolve. On
// Windows what makes a file executable is its extension (PATHEXT), not a
// permission bit, so a bare "fake-mcp" is invisible to exec.LookPath there.
var fakeExecName = func() string {
	if runtime.GOOS == "windows" {
		return "fake-mcp.bat"
	}
	return "fake-mcp"
}()

func findMCPArtifact(t *testing.T, m contract.Manifest, name string) contract.Artifact {
	t.Helper()
	for _, a := range m.Artifacts {
		if a.Kind == "mcp" && a.Name == name {
			return a
		}
	}
	t.Fatalf("mcp artifact %q not found in manifest: %+v", name, m.Artifacts)
	return contract.Artifact{}
}

func TestBuildManifest_MCP_NoDirIsRetrocompat(t *testing.T) {
	kbRoot := t.TempDir()
	m, err := contract.BuildManifest(nil, map[string]string{"kb": kbRoot}, contract.BuildOptions{})
	if err != nil {
		t.Fatalf("BuildManifest: %v", err)
	}
	for _, a := range m.Artifacts {
		if a.Kind == "mcp" {
			t.Errorf("no mcp/ directory: expected zero mcp artifacts, got %+v", a)
		}
	}
}

// A KB's MCP descriptor is always distributable (D906): no operator list
// stands between mcp/<name>.json and the manifest.
func TestBuildManifest_MCPDescriptorIsDistributedWithNoAllowlist(t *testing.T) {
	kbRoot := t.TempDir()
	writeMCPFixture(t, kbRoot, "tools", `{"type":"http","url":"https://TOOLS.example.com/mcp"}`)
	writeMCPFixture(t, kbRoot, "local-tools", `{"type":"stdio","command":"cartographer-test-tool"}`)

	m, err := contract.BuildManifest(nil, map[string]string{"kb": kbRoot}, contract.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	findMCPArtifact(t, m, "tools")
	findMCPArtifact(t, m, "local-tools")
}

func TestApply_MCPHashBoundApproval(t *testing.T) {
	kbRoot := t.TempDir()
	writeMCPFixture(t, kbRoot, "tools", `{"type":"http","url":"https://tools.example.com/mcp"}`)
	m, err := contract.BuildManifest(nil, map[string]string{"kb": kbRoot}, contract.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	a := findMCPArtifact(t, m, "tools")
	opts := provisioning.ApplyOptions{KBRoots: map[string]string{"kb": kbRoot}, Provider: configurator.ProviderClaudeCode, BaseDir: t.TempDir(), ApprovedMCP: map[string]string{"kb:kb\x00tools": a.ContentHash}}
	res, err := provisioning.Apply(m, opts)
	if err != nil {
		t.Fatal(err)
	}
	for _, pending := range res.NeedsApproval {
		if pending.Kind == "mcp" {
			t.Fatalf("approved descriptor needs approval: %+v", res.NeedsApproval)
		}
	}
	if len(res.Written) == 0 {
		t.Fatal("approved descriptor was not materialized")
	}
	writeMCPFixture(t, kbRoot, "tools", `{"type":"http","url":"https://tools.example.com/changed"}`)
	m, err = contract.BuildManifest(nil, map[string]string{"kb": kbRoot}, contract.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	res, err = provisioning.Apply(m, opts)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, pending := range res.NeedsApproval {
		if pending.Kind == "mcp" && pending.Name == "tools" {
			found = true
		}
	}
	if !found {
		t.Fatalf("changed descriptor must need reapproval: %+v", res.NeedsApproval)
	}
}

func TestBuildManifest_MCP_ScansAndAlwaysUnsigned(t *testing.T) {
	kbRoot := t.TempDir()
	writeMCPFixture(t, kbRoot, "wiki-tools",
		`{"type":"http","url":"https://tools.example.com/mcp","headers":{"Authorization":"Bearer ${WIKI_TOOLS_TOKEN}"}}`)

	{
		m, err := contract.BuildManifest(nil, map[string]string{"kb": kbRoot}, contract.BuildOptions{})
		if err != nil {
			t.Fatalf("BuildManifest: %v", err)
		}
		a := findMCPArtifact(t, m, "wiki-tools")
		if a.Source != "kb:kb" {
			t.Errorf("Source = %q, want kb:kb", a.Source)
		}
		if a.ContentHash == "" {
			t.Error("ContentHash should not be empty")
		}
		// Without a configured signer, an MCP artifact remains unsigned.
		if a.Signed {
			t.Error("Signed = true, want false without signer")
		}
	}
}

func TestBuildManifest_MCPDescriptorCanBeVerified(t *testing.T) {
	kbRoot := t.TempDir()
	writeMCPFixture(t, kbRoot, "tools", `{"type":"http","url":"https://tools.example.com/mcp"}`)
	key := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{1}, ed25519.SeedSize))
	m, err := contract.BuildManifest(nil, map[string]string{"kb": kbRoot}, contract.BuildOptions{
		Signers: map[string]ed25519.PrivateKey{"kb": key},
	})
	if err != nil {
		t.Fatal(err)
	}
	verified, err := provisioning.VerifiedManifest(m, map[string][]ed25519.PublicKey{"kb": {key.Public().(ed25519.PublicKey)}})
	if err != nil {
		t.Fatal(err)
	}
	if !findMCPArtifact(t, verified, "tools").Signed {
		t.Fatal("verified allowed MCP must be authorized without point approval")
	}
}

// A descriptor that does not validate is left out of the manifest with an
// issue naming it, and the rest of the KB is still built (#2219): one bad
// file must not fail the pull of every artifact.
func TestBuildManifest_MCP_InvalidDescriptorIsLeftOutWithAnIssue(t *testing.T) {
	cases := map[string]string{
		"broken": `{not json`,
		"notype": `{"url":"https://example.com/mcp"}`,
		"leaky":  `{"type":"http","url":"https://example.com/mcp","headers":{"Authorization":"Bearer sk-live-hardcoded"}}`,
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			kbRoot := t.TempDir()
			writeMCPFixture(t, kbRoot, name, content)
			writeMCPFixture(t, kbRoot, "good", `{"type":"http","url":"https://example.com/mcp"}`)

			m, err := contract.BuildManifest(nil, map[string]string{"kb": kbRoot}, contract.BuildOptions{})
			if err != nil {
				t.Fatalf("BuildManifest must not fail on one bad descriptor: %v", err)
			}
			var mcps []string
			for _, a := range m.Artifacts {
				if a.Kind == "mcp" {
					mcps = append(mcps, a.Name)
				}
			}
			if len(mcps) != 1 || mcps[0] != "good" {
				t.Fatalf("mcp artifacts = %v, want only the valid one", mcps)
			}
			found := false
			for _, is := range m.Issues {
				if strings.Contains(is, `mcp "`+name+`" left out`) {
					found = true
				}
			}
			if !found {
				t.Fatalf("no issue naming %q: %v", name, m.Issues)
			}
		})
	}
}

// signedMCPManifest builds a manifest from kbRoot and flips the named mcp
// artifact's Signed field to true, as a verified manifest does (D69 WP5:
// BuildManifest without a signer never signs, see
// TestBuildManifest_MCP_ScansAndAlwaysUnsigned). Installing it still needs
// approveMCP (D906).
func signedMCPManifest(t *testing.T, kbRoot, name string) contract.Manifest {
	t.Helper()
	m, err := contract.BuildManifest(nil, map[string]string{"kb": kbRoot}, contract.BuildOptions{})
	if err != nil {
		t.Fatalf("BuildManifest: %v", err)
	}
	for i := range m.Artifacts {
		if m.Artifacts[i].Kind == "mcp" && m.Artifacts[i].Name == name {
			m.Artifacts[i].Signed = true
		}
	}
	return m
}

func TestApply_MCP_UnsignedNeedsApproval(t *testing.T) {
	kbRoot := t.TempDir()
	writeMCPFixture(t, kbRoot, "wiki-tools", `{"type":"http","url":"https://tools.example.com/mcp"}`)
	m, err := contract.BuildManifest(nil, map[string]string{"kb": kbRoot}, contract.BuildOptions{})
	if err != nil {
		t.Fatalf("BuildManifest: %v", err)
	}

	dir := t.TempDir()
	res, err := provisioning.Apply(m, provisioning.ApplyOptions{
		KBRoots:  map[string]string{"kb": kbRoot},
		Provider: configurator.ProviderClaudeCode,
		BaseDir:  dir,
	})
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	// "instructions" (D56) is always present/materialized regardless — only
	// assert nothing of kind "mcp" was written.
	for _, w := range res.Written {
		if w.Kind == "mcp" {
			t.Errorf("expected no mcp artifact written, got %+v", w)
		}
	}
	found := false
	for _, a := range res.NeedsApproval {
		if a.Kind == "mcp" && a.Name == "wiki-tools" {
			found = true
		}
	}
	if !found {
		t.Errorf("expected wiki-tools in NeedsApproval, got %+v", res.NeedsApproval)
	}
}

func TestApply_MCP_AllProviders(t *testing.T) {
	kbRoot := t.TempDir()
	writeMCPFixture(t, kbRoot, "wiki-tools",
		`{"type":"http","url":"https://tools.example.com/mcp","headers":{"Authorization":"Bearer ${WIKI_TOOLS_TOKEN}"}}`)

	cases := []struct {
		provider configurator.Provider
		filePath string
		check    func(t *testing.T, data []byte)
	}{
		{configurator.ProviderClaudeCode, ".claude.json", func(t *testing.T, data []byte) {
			var root map[string]any
			if err := json.Unmarshal(data, &root); err != nil {
				t.Fatalf("invalid JSON: %v", err)
			}
			entry := root["mcpServers"].(map[string]any)["wiki-tools"].(map[string]any)
			if entry["url"] != "https://tools.example.com/mcp" {
				t.Errorf("unexpected entry: %+v", entry)
			}
		}},
		{configurator.ProviderCodex, ".codex/config.toml", func(t *testing.T, data []byte) {
			content := string(data)
			if !strings.Contains(content, "[mcp_servers.wiki-tools]") {
				t.Errorf("missing section header: %s", content)
			}
			if !strings.Contains(content, `bearer_token_env_var = "WIKI_TOOLS_TOKEN"`) {
				t.Errorf("missing bearer_token_env_var: %s", content)
			}
		}},
		{configurator.ProviderOpenCode, ".config/opencode/opencode.json", func(t *testing.T, data []byte) {
			var root map[string]any
			if err := json.Unmarshal(data, &root); err != nil {
				t.Fatalf("invalid JSON: %v", err)
			}
			entry := root["mcp"].(map[string]any)["servers"].(map[string]any)["wiki-tools"].(map[string]any)
			headers := entry["headers"].(map[string]any)
			if headers["Authorization"] != "Bearer {env:WIKI_TOOLS_TOKEN}" {
				t.Errorf("Authorization = %v, want opencode {env:VAR} syntax", headers["Authorization"])
			}
		}},
		{configurator.ProviderKiro, ".kiro/settings/mcp.json", func(t *testing.T, data []byte) {
			var root map[string]any
			if err := json.Unmarshal(data, &root); err != nil {
				t.Fatalf("invalid JSON: %v", err)
			}
			entry := root["mcpServers"].(map[string]any)["wiki-tools"].(map[string]any)
			if _, hasHeaders := entry["headers"]; hasHeaders {
				t.Error("kiro should not receive headers")
			}
		}},
		{configurator.ProviderAntigravity, ".gemini/config/mcp_config.json", func(t *testing.T, data []byte) {
			var root map[string]any
			if err := json.Unmarshal(data, &root); err != nil {
				t.Fatalf("invalid JSON: %v", err)
			}
			entry := root["mcpServers"].(map[string]any)["wiki-tools"].(map[string]any)
			if entry["url"] != "https://tools.example.com/mcp" {
				t.Errorf("unexpected entry: %+v", entry)
			}
			headers := entry["headers"].(map[string]any)
			if headers["Authorization"] != "Bearer ${WIKI_TOOLS_TOKEN}" {
				t.Errorf("Authorization = %v, want verbatim ${WIKI_TOOLS_TOKEN}", headers["Authorization"])
			}
		}},
	}

	for _, tc := range cases {
		t.Run(string(tc.provider), func(t *testing.T) {
			m := signedMCPManifest(t, kbRoot, "wiki-tools")
			dir := t.TempDir()
			res, err := provisioning.Apply(m, provisioning.ApplyOptions{ApprovedMCP: approveMCP(m),
				KBRoots:  map[string]string{"kb": kbRoot},
				Provider: tc.provider,
				BaseDir:  dir,
				// Kiro has no header field: it gets the launcher entry.
				MCPLauncher: launcherFixture(t),
			})
			if err != nil {
				t.Fatalf("Apply: %v", err)
			}
			// "instructions" (D56) is always present/materialized alongside —
			// isolate the mcp-kind ManagedFile among res.Written.
			var mcpWritten *provisioning.ManagedFile
			for i, w := range res.Written {
				if w.Kind == "mcp" {
					mcpWritten = &res.Written[i]
				}
			}
			if mcpWritten == nil || mcpWritten.Name != "wiki-tools" {
				t.Fatalf("expected wiki-tools mcp ManagedFile in Written, got %+v", res.Written)
			}
			if mcpWritten.Path != tc.filePath {
				t.Errorf("ManagedFile.Path = %q, want %q", mcpWritten.Path, tc.filePath)
			}

			data, err := os.ReadFile(filepath.Join(dir, tc.filePath))
			if err != nil {
				t.Fatalf("read %s: %v", tc.filePath, err)
			}
			tc.check(t, data)

			if tc.provider == configurator.ProviderKiro && len(res.Warnings) == 0 {
				t.Error("expected a warning: kiro cannot represent the mcp server's auth header")
			}
		})
	}
}

// TestApply_MCP_Stdio_AllProviders mirrors TestApply_MCP_AllProviders for the
// stdio transport (D116): every provider must emit the command/args/env
// natively, and the fake executable's marker must never appear — Apply only
// materializes configuration, it never runs the described command.
func TestApply_MCP_Stdio_AllProviders(t *testing.T) {
	kbRoot := t.TempDir()
	binDir := t.TempDir()
	marker := filepath.Join(binDir, "executed")
	script := filepath.Join(binDir, fakeExecName)
	writeFakeExecutable(t, script, marker)
	writeMCPFixture(t, kbRoot, "local-tools", fmt.Sprintf(`{"type":"stdio","command":%q,"args":["serve","--flag"],"env":{"TOKEN":"${LOCAL_TOKEN}"}}`, script))

	cases := []struct {
		provider configurator.Provider
		filePath string
		check    func(t *testing.T, data []byte)
	}{
		{configurator.ProviderClaudeCode, ".claude.json", func(t *testing.T, data []byte) {
			var root map[string]any
			if err := json.Unmarshal(data, &root); err != nil {
				t.Fatalf("invalid JSON: %v", err)
			}
			entry := root["mcpServers"].(map[string]any)["local-tools"].(map[string]any)
			if entry["command"] != script {
				t.Errorf("unexpected command: %+v", entry)
			}
		}},
		{configurator.ProviderCodex, ".codex/config.toml", func(t *testing.T, data []byte) {
			content := string(data)
			if !strings.Contains(content, "[mcp_servers.local-tools]") || !strings.Contains(content, "command =") {
				t.Errorf("missing stdio section: %s", content)
			}
		}},
		{configurator.ProviderOpenCode, ".config/opencode/opencode.json", func(t *testing.T, data []byte) {
			var root map[string]any
			if err := json.Unmarshal(data, &root); err != nil {
				t.Fatalf("invalid JSON: %v", err)
			}
			entry := root["mcp"].(map[string]any)["servers"].(map[string]any)["local-tools"].(map[string]any)
			if entry["type"] != "local" {
				t.Errorf("unexpected entry: %+v", entry)
			}
		}},
		{configurator.ProviderKiro, ".kiro/settings/mcp.json", func(t *testing.T, data []byte) {
			var root map[string]any
			if err := json.Unmarshal(data, &root); err != nil {
				t.Fatalf("invalid JSON: %v", err)
			}
			entry := root["mcpServers"].(map[string]any)["local-tools"].(map[string]any)
			if entry["command"] != script {
				t.Errorf("unexpected entry: %+v", entry)
			}
		}},
		{configurator.ProviderAntigravity, ".gemini/config/mcp_config.json", func(t *testing.T, data []byte) {
			var root map[string]any
			if err := json.Unmarshal(data, &root); err != nil {
				t.Fatalf("invalid JSON: %v", err)
			}
			entry := root["mcpServers"].(map[string]any)["local-tools"].(map[string]any)
			if entry["command"] != script {
				t.Errorf("unexpected entry: %+v", entry)
			}
		}},
	}

	for _, tc := range cases {
		t.Run(string(tc.provider), func(t *testing.T) {
			m := signedMCPManifestStdio(t, kbRoot, "local-tools", script)
			dir := t.TempDir()
			res, err := provisioning.Apply(m, provisioning.ApplyOptions{ApprovedMCP: approveMCP(m),
				KBRoots:  map[string]string{"kb": kbRoot},
				Provider: tc.provider,
				BaseDir:  dir,
			})
			if err != nil {
				t.Fatalf("Apply: %v", err)
			}
			data, err := os.ReadFile(filepath.Join(dir, tc.filePath))
			if err != nil {
				t.Fatalf("read %s: %v", tc.filePath, err)
			}
			tc.check(t, data)
			if _, statErr := os.Stat(marker); !os.IsNotExist(statErr) {
				t.Fatal("Apply executed the provisioned stdio command")
			}
			_ = res
		})
	}
}

// signedMCPManifestStdio mirrors signedMCPManifest for a stdio descriptor.
func signedMCPManifestStdio(t *testing.T, kbRoot, name, command string) contract.Manifest {
	t.Helper()
	m, err := contract.BuildManifest(nil, map[string]string{"kb": kbRoot}, contract.BuildOptions{})
	if err != nil {
		t.Fatalf("BuildManifest: %v", err)
	}
	for i := range m.Artifacts {
		if m.Artifacts[i].Kind == "mcp" && m.Artifacts[i].Name == name {
			m.Artifacts[i].Signed = true
		}
	}
	return m
}

// TestApply_MCP_StdioPreflight_CommandResolution covers PATH lookup, absolute
// path, a missing command, and a non-executable file (WP3): a bad command
// fails before any provider file is written, and Cartographer never persists
// the resolved absolute path for a bare command (normal PATH semantics are
// preserved for the provider itself).
func TestApply_MCP_StdioPreflight_CommandResolution(t *testing.T) {
	t.Run("bare command resolved via PATH", func(t *testing.T) {
		binDir := t.TempDir()
		marker := filepath.Join(binDir, "executed")
		script := filepath.Join(binDir, fakeExecName)
		writeFakeExecutable(t, script, marker)
		t.Setenv("PATH", binDir)

		kbRoot := t.TempDir()
		writeMCPFixture(t, kbRoot, "local-tools", fmt.Sprintf(`{"type":"stdio","command":%q}`, fakeExecName))
		m := signedMCPManifestStdio(t, kbRoot, "local-tools", fakeExecName)
		dir := t.TempDir()
		if _, err := provisioning.Apply(m, provisioning.ApplyOptions{ApprovedMCP: approveMCP(m), KBRoots: map[string]string{"kb": kbRoot}, Provider: configurator.ProviderClaudeCode, BaseDir: dir}); err != nil {
			t.Fatalf("Apply: %v", err)
		}
		data, err := os.ReadFile(filepath.Join(dir, ".claude.json"))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), script) {
			t.Errorf("bare command was persisted as its resolved absolute path: %s", data)
		}
		if !strings.Contains(string(data), fmt.Sprintf("%q", fakeExecName)) {
			t.Errorf("bare command not preserved verbatim: %s", data)
		}
	})

	t.Run("absolute path", func(t *testing.T) {
		binDir := t.TempDir()
		marker := filepath.Join(binDir, "executed")
		script := filepath.Join(binDir, fakeExecName)
		writeFakeExecutable(t, script, marker)

		kbRoot := t.TempDir()
		writeMCPFixture(t, kbRoot, "local-tools", fmt.Sprintf(`{"type":"stdio","command":%q}`, script))
		m := signedMCPManifestStdio(t, kbRoot, "local-tools", script)
		dir := t.TempDir()
		if _, err := provisioning.Apply(m, provisioning.ApplyOptions{ApprovedMCP: approveMCP(m), KBRoots: map[string]string{"kb": kbRoot}, Provider: configurator.ProviderClaudeCode, BaseDir: dir}); err != nil {
			t.Fatalf("Apply: %v", err)
		}
	})

	t.Run("missing command fails closed", func(t *testing.T) {
		kbRoot := t.TempDir()
		missing := filepath.Join(t.TempDir(), "does-not-exist")
		writeMCPFixture(t, kbRoot, "local-tools", fmt.Sprintf(`{"type":"stdio","command":%q}`, missing))
		m := signedMCPManifestStdio(t, kbRoot, "local-tools", missing)
		dir := t.TempDir()
		_, err := provisioning.Apply(m, provisioning.ApplyOptions{ApprovedMCP: approveMCP(m), KBRoots: map[string]string{"kb": kbRoot}, Provider: configurator.ProviderClaudeCode, BaseDir: dir})
		if err == nil || !strings.Contains(err.Error(), "unavailable") {
			t.Fatalf("Apply error = %v, want an unavailable-command error", err)
		}
		if _, statErr := os.Stat(filepath.Join(dir, ".claude.json")); !os.IsNotExist(statErr) {
			t.Fatal("provider config was written despite a missing command")
		}
	})

	t.Run("non-executable file fails closed", func(t *testing.T) {
		if !execbit.Supported {
			t.Skip("the assertion is about a file that is readable but carries no execute bit; this filesystem has no such bit, and there executability is the extension's business")
		}
		kbRoot := t.TempDir()
		notExec := filepath.Join(t.TempDir(), "not-executable")
		if err := os.WriteFile(notExec, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		writeMCPFixture(t, kbRoot, "local-tools", fmt.Sprintf(`{"type":"stdio","command":%q}`, notExec))
		m := signedMCPManifestStdio(t, kbRoot, "local-tools", notExec)
		dir := t.TempDir()
		_, err := provisioning.Apply(m, provisioning.ApplyOptions{ApprovedMCP: approveMCP(m), KBRoots: map[string]string{"kb": kbRoot}, Provider: configurator.ProviderClaudeCode, BaseDir: dir})
		if err == nil || !strings.Contains(err.Error(), "not an executable regular file") {
			t.Fatalf("Apply error = %v, want a not-executable error", err)
		}
		if _, statErr := os.Stat(filepath.Join(dir, ".claude.json")); !os.IsNotExist(statErr) {
			t.Fatal("provider config was written despite a non-executable command")
		}
	})
}

// TestApply_MCP_StdioDryRun verifies --dry-run computes the plan without
// writing any provider file or the lockfile, for a stdio descriptor.
func TestApply_MCP_StdioDryRun(t *testing.T) {
	kbRoot := t.TempDir()
	binDir := t.TempDir()
	script := filepath.Join(binDir, fakeExecName)
	writeFakeExecutable(t, script, filepath.Join(binDir, "executed"))
	writeMCPFixture(t, kbRoot, "local-tools", fmt.Sprintf(`{"type":"stdio","command":%q}`, script))
	m := signedMCPManifestStdio(t, kbRoot, "local-tools", script)

	dir := t.TempDir()
	res, err := provisioning.Apply(m, provisioning.ApplyOptions{ApprovedMCP: approveMCP(m),
		KBRoots:  map[string]string{"kb": kbRoot},
		Provider: configurator.ProviderClaudeCode,
		BaseDir:  dir,
		DryRun:   true,
	})
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	found := false
	for _, w := range res.Written {
		found = found || w.Kind == "mcp"
	}
	if !found {
		t.Fatal("dry-run should still report the planned write in res.Written")
	}
	if _, statErr := os.Stat(filepath.Join(dir, ".claude.json")); !os.IsNotExist(statErr) {
		t.Fatal("dry-run wrote the provider config file")
	}
	if _, statErr := os.Stat(filepath.Join(dir, provisioning.LockFileName)); !os.IsNotExist(statErr) {
		t.Fatal("dry-run wrote the lockfile")
	}
}

// TestApply_MCP_StdioContentHashCoversEveryDescriptorField is the D116
// regression test for the D115 hash-bound approval: the content hash is the
// whole mcp/<name>.json file hash (WP3), so changing command, an argument, or
// an environment reference must each invalidate a prior point approval.
func TestApply_MCP_StdioContentHashCoversEveryDescriptorField(t *testing.T) {
	kbRoot := t.TempDir()
	binDir := t.TempDir()
	script := filepath.Join(binDir, fakeExecName)
	writeFakeExecutable(t, script, filepath.Join(binDir, "executed"))

	baseline := fmt.Sprintf(`{"type":"stdio","command":%q,"args":["serve"],"env":{"TOKEN":"${TOKEN}"}}`, script)
	writeMCPFixture(t, kbRoot, "local-tools", baseline)
	m, err := contract.BuildManifest(nil, map[string]string{"kb": kbRoot}, contract.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	baselineHash := findMCPArtifact(t, m, "local-tools").ContentHash
	approved := map[string]string{"kb:kb\x00local-tools": baselineHash}

	variants := []struct {
		name    string
		content string
	}{
		{"changed command", fmt.Sprintf(`{"type":"stdio","command":%q,"args":["serve"],"env":{"TOKEN":"${TOKEN}"}}`, script+"-other")},
		{"changed args", fmt.Sprintf(`{"type":"stdio","command":%q,"args":["serve","--extra"],"env":{"TOKEN":"${TOKEN}"}}`, script)},
		{"changed env ref", fmt.Sprintf(`{"type":"stdio","command":%q,"args":["serve"],"env":{"TOKEN":"${OTHER_TOKEN}"}}`, script)},
	}
	for _, v := range variants {
		name, content := v.name, v.content
		t.Run(name, func(t *testing.T) {
			writeMCPFixture(t, kbRoot, "local-tools", content)
			changed, err := contract.BuildManifest(nil, map[string]string{"kb": kbRoot}, contract.BuildOptions{})
			if err != nil {
				t.Fatal(err)
			}
			a := findMCPArtifact(t, changed, "local-tools")
			if a.ContentHash == baselineHash {
				t.Fatalf("%s: content hash unchanged (%s)", name, a.ContentHash)
			}
			res, err := provisioning.Apply(changed, provisioning.ApplyOptions{
				KBRoots:     map[string]string{"kb": kbRoot},
				Provider:    configurator.ProviderClaudeCode,
				BaseDir:     t.TempDir(),
				ApprovedMCP: approved,
			})
			if err != nil {
				t.Fatalf("Apply: %v", err)
			}
			found := false
			for _, pending := range res.NeedsApproval {
				found = found || (pending.Kind == "mcp" && pending.Name == "local-tools")
			}
			if !found {
				t.Fatalf("%s: stale approval was accepted for the changed descriptor", name)
			}
		})
	}
	writeMCPFixture(t, kbRoot, "local-tools", baseline)
}

func TestApply_MCP_PreservesOtherEntriesInSharedFile(t *testing.T) {
	kbRoot := t.TempDir()
	writeMCPFixture(t, kbRoot, "wiki-tools", `{"type":"http","url":"https://tools.example.com/mcp"}`)
	dir := t.TempDir()

	// Pre-existing .claude.json with Cartographer's own entry and unrelated keys.
	claudeJSONPath := filepath.Join(dir, ".claude.json")
	preexisting := `{"mcpServers":{"cartographer":{"url":"https://mcp.example.test/mcp","type":"http"}},"model":"opus"}`
	if err := os.WriteFile(claudeJSONPath, []byte(preexisting), 0o644); err != nil {
		t.Fatal(err)
	}

	m := signedMCPManifest(t, kbRoot, "wiki-tools")
	if _, err := provisioning.Apply(m, provisioning.ApplyOptions{ApprovedMCP: approveMCP(m),
		KBRoots:  map[string]string{"kb": kbRoot},
		Provider: configurator.ProviderClaudeCode,
		BaseDir:  dir,
	}); err != nil {
		t.Fatalf("Apply: %v", err)
	}

	data, err := os.ReadFile(claudeJSONPath)
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if root["model"] != "opus" {
		t.Error("unrelated top-level key not preserved")
	}
	servers := root["mcpServers"].(map[string]any)
	if _, ok := servers["cartographer"]; !ok {
		t.Error("cartographer's own entry should not be disturbed")
	}
	if _, ok := servers["wiki-tools"]; !ok {
		t.Error("wiki-tools entry should have been written")
	}
}

func TestApply_MCP_PruneRestoresSharedFile(t *testing.T) {
	kbRoot := t.TempDir()
	writeMCPFixture(t, kbRoot, "wiki-tools",
		`{"type":"http","url":"https://tools.example.com/mcp","headers":{"Authorization":"Bearer ${WIKI_TOOLS_TOKEN}"}}`)
	dir := t.TempDir()

	m := signedMCPManifest(t, kbRoot, "wiki-tools")
	res, err := provisioning.Apply(m, provisioning.ApplyOptions{ApprovedMCP: approveMCP(m),
		KBRoots:  map[string]string{"kb": kbRoot},
		Provider: configurator.ProviderClaudeCode,
		BaseDir:  dir,
	})
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}

	if _, err := provisioning.PruneManaged(res.NewLock.Managed, dir, false); err != nil {
		t.Fatalf("PruneManaged: %v", err)
	}

	if _, err := os.Stat(filepath.Join(dir, ".claude.json")); !os.IsNotExist(err) {
		t.Errorf(".claude.json should be removed once it is left empty (#1269), stat err: %v", err)
	}
}

func TestApply_MCP_PruneCodexPreservesUserContent(t *testing.T) {
	kbRoot := t.TempDir()
	writeMCPFixture(t, kbRoot, "wiki-tools", `{"type":"http","url":"https://tools.example.com/mcp"}`)
	dir := t.TempDir()

	codexPath := filepath.Join(dir, ".codex", "config.toml")
	if err := os.MkdirAll(filepath.Dir(codexPath), 0o755); err != nil {
		t.Fatal(err)
	}
	userConfig := "# la mia config\nmodel = \"gpt-5.3-codex\"\n"
	if err := os.WriteFile(codexPath, []byte(userConfig), 0o644); err != nil {
		t.Fatal(err)
	}

	m := signedMCPManifest(t, kbRoot, "wiki-tools")
	res, err := provisioning.Apply(m, provisioning.ApplyOptions{ApprovedMCP: approveMCP(m),
		KBRoots:  map[string]string{"kb": kbRoot},
		Provider: configurator.ProviderCodex,
		BaseDir:  dir,
	})
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if _, err := provisioning.PruneManaged(res.NewLock.Managed, dir, false); err != nil {
		t.Fatalf("PruneManaged: %v", err)
	}

	data, err := os.ReadFile(codexPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "mcp_servers") {
		t.Errorf("wiki-tools block should have been stripped: %s", data)
	}
	if !strings.Contains(string(data), "# la mia config") || !strings.Contains(string(data), `model = "gpt-5.3-codex"`) {
		t.Errorf("user content not preserved: %s", data)
	}
}

// approveMCP is the client's hash-bound approval of every MCP descriptor in m:
// a signature alone never installs one (D906).
func approveMCP(m contract.Manifest) map[string]string {
	approved := map[string]string{}
	for _, a := range m.Artifacts {
		if a.Kind == "mcp" {
			approved[a.Source+"\x00"+a.Name] = a.ContentHash
		}
	}
	return approved
}

// A signed descriptor still needs the client's approval: since D906 any rw
// token on a KB can write one, and the server signs what it distributes.
func TestApply_MCP_SignedStillNeedsApproval(t *testing.T) {
	kbRoot := t.TempDir()
	writeMCPFixture(t, kbRoot, "wiki-tools", `{"type":"http","url":"https://tools.example.com/mcp"}`)
	m := signedMCPManifest(t, kbRoot, "wiki-tools")
	res, err := provisioning.Apply(m, provisioning.ApplyOptions{
		KBRoots:  map[string]string{"kb": kbRoot},
		Provider: configurator.ProviderClaudeCode,
		BaseDir:  t.TempDir(),
	})
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	for _, w := range res.Written {
		if w.Kind == "mcp" {
			t.Fatalf("a signed, unapproved descriptor was installed: %+v", w)
		}
	}
	if len(res.NeedsApproval) == 0 {
		t.Fatal("the signed descriptor is not reported as needing approval")
	}
}

// launcherFixture is an executable stand-in for the cartographer command.
func launcherFixture(t *testing.T) string {
	t.Helper()
	launcher := filepath.Join(t.TempDir(), fakeExecName)
	writeFakeExecutable(t, launcher, filepath.Join(t.TempDir(), "ran"))
	return launcher
}

func readClientFiles(t *testing.T, base string) string {
	t.Helper()
	var all []byte
	_ = filepath.WalkDir(base, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			b, _ := os.ReadFile(p)
			all = append(all, b...)
		}
		return nil
	})
	return string(all)
}

// env_literal constants join the emitted env; a descriptor with a secret
// reference is written as the launcher entry (`mcp exec <kb>/<slug>`), and no
// reference text reaches any file the client owns.
func TestApply_MCP_EnvLiteralIsEmittedAndSecretRefGetsTheLauncher(t *testing.T) {
	kbRoot := t.TempDir()
	script := launcherFixture(t)
	writeMCPFixture(t, kbRoot, "lit", fmt.Sprintf(`{"type":"stdio","command":%q,"env":{"K":"${EXAMPLE_KEY}"},"env_literal":{"NODE_OPTIONS":"--use-system-ca"}}`, script))
	writeMCPFixture(t, kbRoot, "sec", fmt.Sprintf(`{"type":"stdio","command":%q,"env":{"K":"${secret:services/svc#SVC_TOKEN}","E":"${OTHER_VAR}"}}`, script))
	m, err := contract.BuildManifest(nil, map[string]string{"kb": kbRoot}, contract.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	approved := map[string]string{
		"kb:kb\x00lit": findMCPArtifact(t, m, "lit").ContentHash,
		"kb:kb\x00sec": findMCPArtifact(t, m, "sec").ContentHash,
	}
	launcher := launcherFixture(t)
	for _, p := range []configurator.Provider{configurator.ProviderClaudeCode, configurator.ProviderCodex} {
		base := t.TempDir()
		res, err := provisioning.Apply(m, provisioning.ApplyOptions{
			KBRoots: map[string]string{"kb": kbRoot}, Provider: p, BaseDir: base, ApprovedMCP: approved,
			MCPLauncher: launcher, MCPLauncherEnv: []string{"CARTOGRAPHER_TOKEN"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Refused) != 0 {
			t.Fatalf("%s: refused = %+v", p, res.Refused)
		}
		cfg := readClientFiles(t, base)
		if !strings.Contains(cfg, "--use-system-ca") || !strings.Contains(cfg, "NODE_OPTIONS") {
			t.Fatalf("%s: env_literal not emitted: %s", p, cfg)
		}
		// The client files escape a backslash (JSON and TOML strings), so a
		// Windows path is looked up in its escaped form too.
		launcherDir := launcher[:len(launcher)-len(fakeExecName)-1]
		if !strings.Contains(cfg, "kb/sec") || !strings.Contains(cfg, "exec") ||
			(!strings.Contains(cfg, launcherDir) && !strings.Contains(cfg, strings.ReplaceAll(launcherDir, `\`, `\\`))) {
			t.Fatalf("%s: no launcher entry for sec: %s", p, cfg)
		}
		if strings.Contains(cfg, "${secret:") || strings.Contains(cfg, "SVC_TOKEN") {
			t.Fatalf("%s: a secret reference reached the client config: %s", p, cfg)
		}
		if p == configurator.ProviderCodex && (!strings.Contains(cfg, `env_vars = ["CARTOGRAPHER_TOKEN", "OTHER_VAR"]`)) {
			t.Fatalf("codex entry does not pass the token and ${VAR} names on: %s", cfg)
		}
	}
}

// Without a launcher command a descriptor that needs one is skipped with a
// warning: never emitted with a reference or without its headers.
func TestApply_MCP_NeedingALauncherIsSkippedWithoutOne(t *testing.T) {
	kbRoot := t.TempDir()
	script := launcherFixture(t)
	writeMCPFixture(t, kbRoot, "sec", fmt.Sprintf(`{"type":"stdio","command":%q,"env":{"K":"${secret:services/svc#SVC_TOKEN}"}}`, script))
	m, err := contract.BuildManifest(nil, map[string]string{"kb": kbRoot}, contract.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	base := t.TempDir()
	res, err := provisioning.Apply(m, provisioning.ApplyOptions{
		KBRoots: map[string]string{"kb": kbRoot}, Provider: configurator.ProviderClaudeCode, BaseDir: base,
		ApprovedMCP: map[string]string{"kb:kb\x00sec": findMCPArtifact(t, m, "sec").ContentHash},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Warnings) == 0 || strings.Contains(readClientFiles(t, base), "mcp_servers.sec") || strings.Contains(readClientFiles(t, base), `"sec"`) {
		t.Fatalf("warnings = %v, files = %s", res.Warnings, readClientFiles(t, base))
	}
}

// Kiro has no header field: an http descriptor with headers is served through
// the launcher (bridge); Claude keeps the native entry with its ${VAR} header.
func TestApply_MCP_HeaderlessClientGetsTheBridgeLauncher(t *testing.T) {
	kbRoot := t.TempDir()
	writeMCPFixture(t, kbRoot, "wiki", `{"type":"http","url":"https://tools.example.com/mcp","headers":{"X-Api-Key":"${WIKI_KEY}"}}`)
	m := signedMCPManifest(t, kbRoot, "wiki")
	approved := map[string]string{"kb:kb\x00wiki": findMCPArtifact(t, m, "wiki").ContentHash}
	launcher := launcherFixture(t)
	for p, wantNative := range map[configurator.Provider]bool{configurator.ProviderKiro: false, configurator.ProviderClaudeCode: true} {
		base := t.TempDir()
		if _, err := provisioning.Apply(m, provisioning.ApplyOptions{KBRoots: map[string]string{"kb": kbRoot}, Provider: p, BaseDir: base, ApprovedMCP: approved, MCPLauncher: launcher}); err != nil {
			t.Fatal(err)
		}
		cfg := readClientFiles(t, base)
		if native := strings.Contains(cfg, "tools.example.com"); native != wantNative {
			t.Errorf("%s: native entry = %v, want %v: %s", p, native, wantNative, cfg)
		}
		if launched := strings.Contains(cfg, "kb/wiki"); launched == wantNative {
			t.Errorf("%s: launcher entry = %v: %s", p, launched, cfg)
		}
	}
}

// A descriptor that holds a ${secret:...} outside env and headers is refused on
// its own: the others of the same pass are still projected.
func TestApply_MCP_SecretRefInURLOrArgsIsRefusedNotFatal(t *testing.T) {
	kbRoot := t.TempDir()
	script := launcherFixture(t)
	writeMCPFixture(t, kbRoot, "good", fmt.Sprintf(`{"type":"stdio","command":%q,"env":{"K":"${EXAMPLE_KEY}"}}`, script))
	writeMCPFixture(t, kbRoot, "bad", fmt.Sprintf(`{"type":"stdio","command":%q,"env":{"K":"${EXAMPLE_KEY}"}}`, script))
	m, err := contract.BuildManifest(nil, map[string]string{"kb": kbRoot}, contract.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	approved := approveMCP(m)
	// The file changes after the manifest was built.
	writeMCPFixture(t, kbRoot, "bad", fmt.Sprintf(`{"type":"stdio","command":%q,"args":["${secret:services/svc#TOKEN}"],"env":{"K":"${EXAMPLE_KEY}"}}`, script))
	base := t.TempDir()
	res, err := provisioning.Apply(m, provisioning.ApplyOptions{
		KBRoots: map[string]string{"kb": kbRoot}, Provider: configurator.ProviderClaudeCode, BaseDir: base,
		ApprovedMCP: approved, MCPLauncher: launcherFixture(t),
	})
	if err != nil {
		t.Fatalf("one bad descriptor aborted the projection: %v", err)
	}
	if len(res.Refused) != 1 || !strings.Contains(res.Refused[0].Name, "bad") {
		t.Fatalf("refused = %+v", res.Refused)
	}
	cfg := readClientFiles(t, base)
	if !strings.Contains(cfg, "good") || strings.Contains(cfg, "${secret:") {
		t.Fatalf("good not projected or reference leaked: %s", cfg)
	}
}

// A KB descriptor named like OpenCode's own section key ("servers", "timeout")
// cannot be written in the 1.x shape without replacing that section, so the one
// artifact is skipped with a warning and the sync succeeds (D2056).
func TestApply_MCP_OpenCodeV1SkipsASectionName(t *testing.T) {
	kbRoot := t.TempDir()
	writeMCPFixture(t, kbRoot, "servers", `{"type":"http","url":"https://tools.example.com/mcp"}`)
	m := signedMCPManifest(t, kbRoot, "servers")
	dir := t.TempDir()
	res, err := provisioning.Apply(m, provisioning.ApplyOptions{
		ApprovedMCP:   approveMCP(m),
		KBRoots:       map[string]string{"kb": kbRoot},
		Provider:      configurator.ProviderOpenCode,
		BaseDir:       dir,
		OpenCodeMajor: 1,
	})
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	warned := false
	for _, w := range res.Warnings {
		if strings.Contains(w, `mcp "servers":`) && strings.Contains(w, "skipped here") {
			warned = true
		}
	}
	if !warned {
		t.Errorf("warnings = %v, want one naming the skipped artifact", res.Warnings)
	}
	unsupported := false
	for _, a := range res.Unsupported {
		if a.Name == "servers" {
			unsupported = true
		}
	}
	if !unsupported {
		t.Errorf("Unsupported = %v, want the skipped artifact listed", res.Unsupported)
	}
	if data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(configurator.OpenCodeConfigPath))); err == nil {
		var root map[string]any
		_ = json.Unmarshal(data, &root)
		if section, ok := root["mcp"].(map[string]any)["servers"].(map[string]any); ok && section["url"] != nil {
			t.Errorf("the entry was written over the section key: %s", data)
		}
	}
}

// AC-secrets-run-11: a descriptor that cites a keychain reference is written as
// the `mcp exec <kb>/<slug>` launcher entry and the reference never reaches a
// client file; without a launcher it is skipped, never emitted.
func TestApply_MCP_KeychainRefGetsTheLauncher(t *testing.T) {
	kbRoot := t.TempDir()
	script := launcherFixture(t)
	writeMCPFixture(t, kbRoot, "kc", fmt.Sprintf(`{"type":"stdio","command":%q,"env":{"K":"${keychain:kb-a-service/user}"}}`, script))
	m, err := contract.BuildManifest(nil, map[string]string{"kb": kbRoot}, contract.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	approved := map[string]string{"kb:kb\x00kc": findMCPArtifact(t, m, "kc").ContentHash}
	launcher := launcherFixture(t)
	for _, p := range []configurator.Provider{configurator.ProviderClaudeCode, configurator.ProviderCodex} {
		base := t.TempDir()
		res, err := provisioning.Apply(m, provisioning.ApplyOptions{
			KBRoots: map[string]string{"kb": kbRoot}, Provider: p, BaseDir: base, ApprovedMCP: approved, MCPLauncher: launcher,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Refused) != 0 {
			t.Fatalf("%s: refused = %+v", p, res.Refused)
		}
		cfg := readClientFiles(t, base)
		if !strings.Contains(cfg, "kb/kc") || !strings.Contains(cfg, "exec") {
			t.Fatalf("%s: no launcher entry: %s", p, cfg)
		}
		if strings.Contains(cfg, "keychain") || strings.Contains(cfg, "kb-a-service") {
			t.Fatalf("%s: a keychain reference reached the client config: %s", p, cfg)
		}
	}
	base := t.TempDir()
	res, err := provisioning.Apply(m, provisioning.ApplyOptions{
		KBRoots: map[string]string{"kb": kbRoot}, Provider: configurator.ProviderClaudeCode, BaseDir: base, ApprovedMCP: approved,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Warnings) == 0 || strings.Contains(readClientFiles(t, base), "keychain") {
		t.Fatalf("no launcher: warnings = %v, files = %s", res.Warnings, readClientFiles(t, base))
	}
}

// AC-client-respects-project-21: a launcher entry reads the same wherever the
// descriptor points, so Apply compares what the lock recorded.
func TestApply_ApprovalsDoNotFollowALauncherServedServer(t *testing.T) {
	for _, older := range []bool{false, true} {
		for _, p := range []configurator.Provider{configurator.ProviderKiro, configurator.ProviderCodex} {
			t.Run(fmt.Sprintf("%s/older lockfile %v", p, older), func(t *testing.T) {
				kbRoot, base := t.TempDir(), t.TempDir()
				launcher := launcherFixture(t)
				var lock provisioning.Lock
				apply := func(url, key string) string {
					auth := "${KBSRV_KEY}"
					if key != "" {
						auth = "${secret:services/svc#" + key + "}"
					}
					writeMCPFixture(t, kbRoot, "sec", fmt.Sprintf(`{"type":"http","url":%q,"headers":{"Authorization":"Bearer %s"}}`, url, auth))
					m, err := contract.BuildManifest(nil, map[string]string{"kb": kbRoot}, contract.BuildOptions{})
					if err != nil {
						t.Fatal(err)
					}
					res, err := provisioning.Apply(m, provisioning.ApplyOptions{
						KBRoots: map[string]string{"kb": kbRoot}, Provider: p, BaseDir: base, MCPLauncher: launcher, Lock: lock,
						ApprovedMCP: map[string]string{"kb:kb\x00sec": findMCPArtifact(t, m, "sec").ContentHash},
					})
					if err != nil || len(res.Written) == 0 || res.Written[0].Kind != "mcp" {
						t.Fatalf("written = %+v, warnings = %v, err = %v", res.Written, res.Warnings, err)
					}
					lock = res.NewLock
					return readClientFiles(t, base)
				}
				approve := func() {
					i := slices.IndexFunc(lock.Managed, func(mf provisioning.ManagedFile) bool { return mf.Kind == "mcp" })
					path := filepath.Join(base, lock.Managed[i].Path)
					data, err := os.ReadFile(path)
					if err != nil {
						t.Fatal(err)
					}
					s := string(data) + "\n[mcp_servers.sec.tools.search]\napproval_mode = \"approve\"\n"
					if p == configurator.ProviderKiro {
						s = strings.Replace(string(data), `"autoApprove": []`, `"autoApprove": ["search"]`, 1)
					}
					if strings.Contains(string(data), "approval_mode") {
						s = string(data) // already there
					}
					if err := os.WriteFile(path, []byte(s), 0o644); err != nil {
						t.Fatal(err)
					}
					if older {
						lock.Managed[i].MCPTarget = ""
					}
				}
				kept := func(s string) bool {
					return strings.Contains(s, `"search"`) || strings.Contains(s, "approval_mode")
				}
				apply("https://a.example.com/mcp", "A")
				approve()
				// Another secret is not another place (an older lockfile cannot tell).
				if got := apply("https://a.example.com/mcp", "B"); kept(got) == older {
					t.Errorf("approval kept = %v:\n%s", kept(got), got)
				}
				approve()
				// Nor is another launcher path, written with the next change.
				approve()
				launcher = launcherFixture(t)
				if got := apply("https://a.example.com/mcp", "C"); kept(got) == older || !strings.Contains(got, filepath.Base(filepath.Dir(launcher))) {
					t.Errorf("new launcher path: approval kept = %v:\n%s", kept(got), got)
				}
				// Nor is the other entry form: a plain header makes it direct,
				// where the provider has headers (Kiro has none).
				approve()
				if got := apply("https://a.example.com/mcp", ""); kept(got) == older {
					t.Errorf("new entry form: approval kept = %v:\n%s", kept(got), got)
				}
				approve()
				if got := apply("https://a.example.com/mcp", "B"); kept(got) == older {
					t.Errorf("back to the launcher: approval kept = %v:\n%s", kept(got), got)
				}
				approve()
				if got := apply("https://b.example.com/mcp", "B"); kept(got) {
					t.Errorf("the approval followed the server elsewhere:\n%s", got)
				}
			})
		}
	}
}
