package configurator_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/client"
	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/defaults"
	"github.com/BeppeTemp/cartographer/internal/safewrite"
)

func TestDefaultConfig(t *testing.T) {
	cfg := configurator.DefaultConfig()
	if cfg.Name == "" {
		t.Error("Name should have a default value")
	}
	if cfg.URL != defaults.DefaultMCPURL {
		t.Errorf("URL = %q, want %q", cfg.URL, defaults.DefaultMCPURL)
	}
	if cfg.AuthEnabled {
		t.Error("AuthEnabled should default to false")
	}
	if cfg.TokenEnv == "" {
		t.Error("TokenEnv should have a default value")
	}
}

func TestEmitClaudeCode(t *testing.T) {
	cfg := &configurator.ServerConfig{
		Name:        "wiki",
		URL:         "https://mcp.example.test/mcp",
		AuthEnabled: true,
		TokenEnv:    "CARTOGRAPHER_TOKENS",
	}
	r, err := configurator.Emit(cfg, configurator.ProviderClaudeCode)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if r.Provider != configurator.ProviderClaudeCode {
		t.Errorf("Provider = %q, want %q", r.Provider, configurator.ProviderClaudeCode)
	}
	if r.FilePath != ".claude.json" {
		t.Errorf("FilePath = %q, want .claude.json", r.FilePath)
	}

	var root map[string]any
	if err := json.Unmarshal(r.Content, &root); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	servers, ok := root["mcpServers"].(map[string]any)
	if !ok {
		t.Fatalf("missing or wrong type for mcpServers")
	}
	entry, ok := servers["wiki"].(map[string]any)
	if !ok {
		t.Fatalf("missing wiki entry in mcpServers")
	}
	if entry["type"] != "http" {
		t.Errorf("type = %v, want http", entry["type"])
	}
	if _, ok := entry["url"]; !ok {
		t.Error("missing url field in entry")
	}
	if _, ok := entry["headers"]; !ok {
		t.Error("missing headers field when auth enabled")
	}
}

func TestEmitAll(t *testing.T) {
	cfg := &configurator.ServerConfig{
		Name: "wiki",
		URL:  "https://mcp.example.test/mcp",
	}
	results, err := configurator.EmitAll(cfg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(results) != 9 {
		t.Fatalf("expected 9 results, got %d", len(results))
	}
	seen := map[string]bool{}
	for _, r := range results {
		if seen[r.FilePath] {
			t.Errorf("duplicate FilePath: %s", r.FilePath)
		}
		seen[r.FilePath] = true
		if r.Provider == configurator.ProviderCodex {
			// Codex's Content is a TOML block body, not JSON (D58) — see
			// TestEmitCodex_TOML for the format assertion.
			continue
		}
		// Every other provider's result must produce valid JSON.
		var parsed map[string]any
		if err := json.Unmarshal(r.Content, &parsed); err != nil {
			t.Errorf("provider %s: invalid JSON: %v", r.Provider, err)
		}
	}
}

func TestEmitOpenCode_HTTP_NoAuth(t *testing.T) {
	cfg := &configurator.ServerConfig{
		Name:        "wiki",
		URL:         "https://mcp.example.test/mcp",
		AuthEnabled: false,
		TokenEnv:    "CARTOGRAPHER_TOKENS",
	}
	r, err := configurator.Emit(cfg, configurator.ProviderOpenCode)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if r.FilePath != ".config/opencode/opencode.json" {
		t.Errorf("FilePath = %q, want .config/opencode/opencode.json", r.FilePath)
	}

	var root map[string]any
	if err := json.Unmarshal(r.Content, &root); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if root["$schema"] != "https://opencode.ai/config.json" {
		t.Errorf("$schema = %v, want https://opencode.ai/config.json", root["$schema"])
	}
	mcp, ok := root["mcp"].(map[string]any)
	if !ok {
		t.Fatalf("missing or wrong type for mcp")
	}
	servers, ok := mcp["servers"].(map[string]any)
	if !ok {
		t.Fatalf("missing or wrong type for mcp.servers (the native V2 shape)")
	}
	entry, ok := servers["wiki"].(map[string]any)
	if !ok {
		t.Fatalf("missing wiki entry in mcp.servers")
	}
	if entry["type"] != "remote" {
		t.Errorf("type = %v, want remote", entry["type"])
	}
	if entry["url"] != "https://mcp.example.test/mcp" {
		t.Errorf("url = %v, want https://mcp.example.test/mcp", entry["url"])
	}
	if _, has := entry["enabled"]; has {
		t.Error("2.x uses the inverse disabled; an enabled entry is the default")
	}
	if _, hasHeaders := entry["headers"]; hasHeaders {
		t.Error("headers should not be present when auth is disabled")
	}
	if _, hasOAuth := entry["oauth"]; hasOAuth {
		t.Error("oauth: false is for a header credential, not for an anonymous entry")
	}
}

func TestEmitOpenCode_HTTP_Auth(t *testing.T) {
	cfg := &configurator.ServerConfig{
		Name:        "wiki",
		URL:         "https://mcp.example.test/mcp",
		AuthEnabled: true,
		TokenEnv:    "CARTOGRAPHER_TOKENS",
	}
	r, err := configurator.Emit(cfg, configurator.ProviderOpenCode)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var root map[string]any
	if err := json.Unmarshal(r.Content, &root); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	mcp := root["mcp"].(map[string]any)
	entry := mcp["servers"].(map[string]any)["wiki"].(map[string]any)
	headers, ok := entry["headers"].(map[string]any)
	if !ok {
		t.Fatalf("headers missing or wrong type when auth enabled")
	}
	authHeader, _ := headers["Authorization"].(string)
	// OpenCode usa {env:VAR} — non ${VAR}.
	if authHeader != "Bearer {env:CARTOGRAPHER_TOKENS}" {
		t.Errorf("Authorization header = %q, want Bearer {env:CARTOGRAPHER_TOKENS}", authHeader)
	}
	// A header credential, not OAuth: the client must not start a flow the
	// server cannot serve.
	if entry["oauth"] != false {
		t.Errorf("oauth = %v, want false beside a header credential", entry["oauth"])
	}
}

func TestEmitAntigravity_HTTP_NoAuth(t *testing.T) {
	cfg := &configurator.ServerConfig{
		Name:        "wiki",
		URL:         "https://mcp.example.test/mcp",
		AuthEnabled: false,
		TokenEnv:    "CARTOGRAPHER_TOKENS",
	}
	r, err := configurator.Emit(cfg, configurator.ProviderAntigravity)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	wantPath := ".gemini/config/mcp_config.json"
	if r.FilePath != wantPath {
		t.Errorf("FilePath = %q, want %q", r.FilePath, wantPath)
	}

	var root map[string]any
	if err := json.Unmarshal(r.Content, &root); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	servers, ok := root["mcpServers"].(map[string]any)
	if !ok {
		t.Fatalf("missing or wrong type for mcpServers")
	}
	entry, ok := servers["wiki"].(map[string]any)
	if !ok {
		t.Fatalf("missing wiki entry in mcpServers")
	}
	if entry["url"] != "https://mcp.example.test/mcp" {
		t.Errorf("url = %v, want https://mcp.example.test/mcp", entry["url"])
	}
	if _, hasHeaders := entry["headers"]; hasHeaders {
		t.Error("headers should not be present when auth is disabled")
	}
}

func TestEmitAntigravity_HTTP_Auth(t *testing.T) {
	cfg := &configurator.ServerConfig{
		Name:        "wiki",
		URL:         "https://mcp.example.test/mcp",
		AuthEnabled: true,
		TokenEnv:    "CARTOGRAPHER_TOKENS",
	}
	r, err := configurator.Emit(cfg, configurator.ProviderAntigravity)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var root map[string]any
	if err := json.Unmarshal(r.Content, &root); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	servers := root["mcpServers"].(map[string]any)
	entry := servers["wiki"].(map[string]any)
	headers, ok := entry["headers"].(map[string]any)
	if !ok {
		t.Fatalf("headers missing or wrong type when auth enabled")
	}
	authHeader, _ := headers["Authorization"].(string)
	if authHeader != "Bearer ${CARTOGRAPHER_TOKENS}" {
		t.Errorf("Authorization header = %q, want Bearer ${CARTOGRAPHER_TOKENS}", authHeader)
	}
}

func TestApplyDryRun(t *testing.T) {
	cfg := &configurator.ServerConfig{
		Name: "wiki",
		URL:  "https://mcp.example.test/mcp",
	}
	results, err := configurator.EmitAll(cfg)
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	if _, err := configurator.Apply(results, dir, true); err != nil {
		t.Fatalf("Apply dry-run failed: %v", err)
	}

	// No files should have been written.
	for _, r := range results {
		fullPath := filepath.Join(dir, r.FilePath)
		if _, err := os.Stat(fullPath); !os.IsNotExist(err) {
			t.Errorf("file %s should not exist after dry-run", r.FilePath)
		}
	}
}

func TestApplyAndRemoveAntigravityPreservesForeignServers(t *testing.T) {
	baseDir := t.TempDir()
	path := filepath.Join(baseDir, ".gemini", "config", "mcp_config.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	existing := `{
  "mcpServers": {
    "foreign": {"serverUrl": "https://foreign.example/mcp"}
  }
}`
	if err := os.WriteFile(path, []byte(existing), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &configurator.ServerConfig{Name: "cartographer", URL: "https://cartographer.example/mcp"}
	r, err := configurator.Emit(cfg, configurator.ProviderAntigravity)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := configurator.Apply([]*configurator.EmitResult{r}, baseDir, false); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		t.Fatalf("rewritten config must be valid JSON: %v", err)
	}
	servers := root["mcpServers"].(map[string]any)
	if servers["foreign"] == nil || servers["cartographer"] == nil {
		t.Fatalf("semantic merge lost a server: %#v", servers)
	}
	removed, err := configurator.Remove(cfg, configurator.ProviderAntigravity, baseDir, false)
	if err != nil || !removed {
		t.Fatalf("Remove: removed=%v err=%v", removed, err)
	}
	data, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &root); err != nil {
		t.Fatal(err)
	}
	servers = root["mcpServers"].(map[string]any)
	if servers["foreign"] == nil || servers["cartographer"] != nil {
		t.Fatalf("Remove changed the wrong server: %#v", servers)
	}
}

// A config carrying comments or trailing commas is not silently normalized: it
// is refused, and the file on disk is left byte-for-byte as the user wrote it.
// Rewriting it as plain JSON would drop the comments without asking (D194).
// An entry written before D1030 carries "serverUrl": the upgrade leaves "url"
// alone in our entry, and a foreign server's "serverUrl" untouched.
func TestApplyAntigravityDropsSupersededServerURL(t *testing.T) {
	baseDir := t.TempDir()
	path := filepath.Join(baseDir, ".gemini", "config", "mcp_config.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	existing := `{
  "mcpServers": {
    "cartographer": {"serverUrl": "https://old.example/mcp"},
    "foreign": {"serverUrl": "https://foreign.example/mcp"}
  }
}`
	if err := os.WriteFile(path, []byte(existing), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &configurator.ServerConfig{Name: "cartographer", URL: "https://cartographer.example/mcp"}
	r, err := configurator.Emit(cfg, configurator.ProviderAntigravity)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := configurator.Apply([]*configurator.EmitResult{r}, baseDir, false); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		t.Fatal(err)
	}
	servers := root["mcpServers"].(map[string]any)
	own := servers["cartographer"].(map[string]any)
	if own["url"] != "https://cartographer.example/mcp" {
		t.Errorf("url = %v", own["url"])
	}
	if _, stale := own["serverUrl"]; stale {
		t.Errorf("stale serverUrl kept beside url: %#v", own)
	}
	if servers["foreign"].(map[string]any)["serverUrl"] != "https://foreign.example/mcp" {
		t.Errorf("foreign server changed: %#v", servers["foreign"])
	}
}

func TestApplyAntigravityRefusesNonJSONConfig(t *testing.T) {
	baseDir := t.TempDir()
	path := filepath.Join(baseDir, ".gemini", "config", "mcp_config.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	existing := `{
  // User-managed server.
  "mcpServers": {
    "foreign": {"serverUrl": "https://foreign.example/mcp"},
  },
}`
	if err := os.WriteFile(path, []byte(existing), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &configurator.ServerConfig{Name: "cartographer", URL: "https://cartographer.example/mcp"}
	r, err := configurator.Emit(cfg, configurator.ProviderAntigravity)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := configurator.Apply([]*configurator.EmitResult{r}, baseDir, false); err == nil {
		t.Fatal("Apply must refuse a config it cannot parse")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != existing {
		t.Fatalf("refused config was rewritten:\n%s", data)
	}
}

func TestApply_ReturnsAbsolutePaths(t *testing.T) {
	r, err := configurator.Emit(&configurator.ServerConfig{Name: "wiki", URL: "https://mcp.example.test/mcp"}, configurator.ProviderClaudeCode)
	if err != nil {
		t.Fatal(err)
	}
	baseDir := t.TempDir()
	written, err := configurator.Apply([]*configurator.EmitResult{r}, baseDir, true)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	want := filepath.Join(baseDir, r.FilePath)
	if r.AbsolutePath != want {
		t.Errorf("AbsolutePath = %q, want %q", r.AbsolutePath, want)
	}
	if len(written) != 1 || written[0] != want || !filepath.IsAbs(written[0]) {
		t.Errorf("written = %v, want [%q]", written, want)
	}
}

func TestRemove_NonDestructiveMerge(t *testing.T) {
	cfg := &configurator.ServerConfig{Name: "wiki", URL: "https://mcp.example.test/mcp"}
	r, err := configurator.Emit(cfg, configurator.ProviderClaudeCode)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if _, err := configurator.Apply([]*configurator.EmitResult{r}, dir, false); err != nil {
		t.Fatal(err)
	}

	// Simulate a second, unrelated MCP server + an unrelated top-level key
	// already present in the file, as a real .claude.json would have.
	fullPath := filepath.Join(dir, r.FilePath)
	data, err := os.ReadFile(fullPath)
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		t.Fatal(err)
	}
	servers := root["mcpServers"].(map[string]any)
	servers["other-server"] = map[string]any{"url": "http://example.com/mcp", "type": "http"}
	root["someOtherTopLevelKey"] = "keep-me"
	out, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fullPath, out, 0o644); err != nil {
		t.Fatal(err)
	}

	removed, err := configurator.Remove(cfg, configurator.ProviderClaudeCode, dir, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !removed {
		t.Fatal("expected removed = true")
	}

	data, err = os.ReadFile(fullPath)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("file is not valid JSON after Remove: %v", err)
	}
	gotServers, ok := got["mcpServers"].(map[string]any)
	if !ok {
		t.Fatalf("mcpServers missing or wrong type after Remove")
	}
	if _, ok := gotServers["wiki"]; ok {
		t.Error("wiki entry should have been removed")
	}
	if _, ok := gotServers["other-server"]; !ok {
		t.Error("other-server entry should be untouched")
	}
	if got["someOtherTopLevelKey"] != "keep-me" {
		t.Error("unrelated top-level key should be untouched")
	}
}

func TestRemove_NoFileIsNoop(t *testing.T) {
	cfg := &configurator.ServerConfig{Name: "wiki", URL: "https://mcp.example.test/mcp"}
	dir := t.TempDir()

	removed, err := configurator.Remove(cfg, configurator.ProviderClaudeCode, dir, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if removed {
		t.Error("removed should be false when the file does not exist")
	}
}

func TestRemove_MissingKeyIsNoop(t *testing.T) {
	cfg := &configurator.ServerConfig{Name: "wiki", URL: "https://mcp.example.test/mcp"}
	r, err := configurator.Emit(cfg, configurator.ProviderClaudeCode)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if _, err := configurator.Apply([]*configurator.EmitResult{r}, dir, false); err != nil {
		t.Fatal(err)
	}

	otherCfg := &configurator.ServerConfig{Name: "other", URL: "https://mcp.example.test/mcp"}
	removed, err := configurator.Remove(otherCfg, configurator.ProviderClaudeCode, dir, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if removed {
		t.Error("removed should be false when the key is not present")
	}

	// Idempotent: removing twice for a key that was actually there also
	// reports removed=false the second time.
	if removed, err := configurator.Remove(cfg, configurator.ProviderClaudeCode, dir, false); err != nil || !removed {
		t.Fatalf("first Remove: removed=%v err=%v, want true/nil", removed, err)
	}
	if removed, err := configurator.Remove(cfg, configurator.ProviderClaudeCode, dir, false); err != nil || removed {
		t.Fatalf("second Remove: removed=%v err=%v, want false/nil", removed, err)
	}
}

func TestRemove_DryRunDoesNotWrite(t *testing.T) {
	cfg := &configurator.ServerConfig{Name: "wiki", URL: "https://mcp.example.test/mcp"}
	r, err := configurator.Emit(cfg, configurator.ProviderClaudeCode)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if _, err := configurator.Apply([]*configurator.EmitResult{r}, dir, false); err != nil {
		t.Fatal(err)
	}
	fullPath := filepath.Join(dir, r.FilePath)
	before, err := os.ReadFile(fullPath)
	if err != nil {
		t.Fatal(err)
	}

	removed, err := configurator.Remove(cfg, configurator.ProviderClaudeCode, dir, true)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !removed {
		t.Error("dry-run should still report removed = true (what would happen)")
	}

	after, err := os.ReadFile(fullPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Error("dry-run must not modify the file")
	}
}

func TestApplyWrite(t *testing.T) {
	cfg := &configurator.ServerConfig{
		Name: "wiki",
		URL:  "https://mcp.example.test/mcp",
	}
	results, err := configurator.EmitAll(cfg)
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	if _, err := configurator.Apply(results, dir, false); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	for _, r := range results {
		fullPath := filepath.Join(dir, r.FilePath)
		data, err := os.ReadFile(fullPath)
		if err != nil {
			t.Errorf("file %s not written: %v", r.FilePath, err)
			continue
		}
		if r.Provider == configurator.ProviderCodex {
			// codex writes TOML, not JSON (D58) — see TestEmitCodex_TOML.
			continue
		}
		var parsed map[string]any
		if err := json.Unmarshal(data, &parsed); err != nil {
			t.Errorf("file %s is not valid JSON: %v", r.FilePath, err)
		}
	}
}

// --- instructions precedence (D189) ---

// Only providers with a documented shadowing rule declare a chain. An invented
// one produces a false "not active" finding, which is the same class of defect
// the check exists to remove.
func TestInstructionsPrecedence_DeclaredOnlyWhereDocumented(t *testing.T) {
	want := map[configurator.Provider]bool{configurator.ProviderCodex: true, configurator.ProviderPi: true}
	for _, d := range configurator.Providers() {
		declared := len(d.InstructionsPrecedence) > 0
		if declared != want[d.Provider] {
			t.Errorf("%s: declares a precedence chain = %v; want %v", d.Provider, declared, want[d.Provider])
		}
	}
}

func TestShadowedInstructions(t *testing.T) {
	for _, tc := range []struct {
		name          string
		provider      configurator.Provider
		files         []string
		wantShadowing string
	}{
		{"override present shadows the managed file", configurator.ProviderCodex,
			[]string{".codex/AGENTS.override.md", ".codex/AGENTS.md"}, ".codex/AGENTS.override.md"},
		{"override present, managed file absent", configurator.ProviderCodex,
			[]string{".codex/AGENTS.override.md"}, ".codex/AGENTS.override.md"},
		{"only the managed file", configurator.ProviderCodex,
			[]string{".codex/AGENTS.md"}, ""},
		{"nothing on disk", configurator.ProviderCodex, nil, ""},
		{"pi override shadows the managed file", configurator.ProviderPi,
			[]string{".pi/agent/AGENTS.override.md", ".pi/agent/AGENTS.md"}, ".pi/agent/AGENTS.override.md"},
		{"provider without a chain", configurator.ProviderClaudeCode,
			[]string{".claude/CLAUDE.override.md", ".claude/CLAUDE.md"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for _, rel := range tc.files {
				path := filepath.Join(dir, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte("x\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			shadowing, shadowed, ok := configurator.ShadowedInstructions(tc.provider, dir)
			if tc.wantShadowing == "" {
				if ok {
					t.Fatalf("expected no shadowing, got %q over %q", shadowing, shadowed)
				}
				return
			}
			if !ok {
				t.Fatal("expected shadowing")
			}
			if shadowing != filepath.FromSlash(tc.wantShadowing) {
				t.Errorf("shadowing = %q; want %q", shadowing, tc.wantShadowing)
			}
			if shadowed == "" {
				t.Error("the shadowed file must be named too: the finding has to state both")
			}
		})
	}
}

// The writer identity rides in every entry whose client takes a header, next to
// the token reference and in the form no client config expands (D904); an
// entry without one sends no author at all.
func TestEmit_AuthorHeader(t *testing.T) {
	const author = "Zoë $(id) <zoe@example.test>"
	want := client.EncodeAuthor(author)
	jsonProviders := []configurator.Provider{
		configurator.ProviderClaudeCode,
		configurator.ProviderCopilot,
		configurator.ProviderOpenCode,
		configurator.ProviderAntigravity,
		configurator.ProviderCrush,
		configurator.ProviderPi,
	}
	for _, withAuthor := range []bool{true, false} {
		cfg := &configurator.ServerConfig{
			Name:        "wiki",
			URL:         "https://mcp.example.test/mcp",
			AuthEnabled: true,
			TokenEnv:    "CARTOGRAPHER_TOKENS",
		}
		if withAuthor {
			cfg.Author = author
		}
		for _, p := range jsonProviders {
			r, err := configurator.Emit(cfg, p)
			if err != nil {
				t.Fatalf("%s: %v", p, err)
			}
			headers, _ := serverEntry(t, r.Content, "wiki")["headers"].(map[string]any)
			got, sent := headers[client.AuthorHeader]
			if withAuthor && got != want || !withAuthor && sent {
				t.Errorf("%s (author %v): %s = %v, %v", p, withAuthor, client.AuthorHeader, got, sent)
			}
			if _, ok := headers["Authorization"]; !ok {
				t.Errorf("%s: no Authorization header next to the author", p)
			}
			if len(r.Warnings) != 0 {
				t.Errorf("%s: unexpected warnings %v", p, r.Warnings)
			}
		}

		r, err := configurator.Emit(cfg, configurator.ProviderCodex)
		if err != nil {
			t.Fatalf("codex: %v", err)
		}
		content := string(r.Content)
		line := `http_headers = { "` + client.AuthorHeader + `" = "` + want + `" }`
		if strings.Contains(content, line) != withAuthor || !withAuthor && strings.Contains(content, "http_headers") {
			t.Errorf("codex (author %v): want %q present = %v in:\n%s", withAuthor, line, withAuthor, content)
		}
		if !strings.Contains(content, `bearer_token_env_var = "CARTOGRAPHER_TOKENS"`) || len(r.Warnings) != 0 {
			t.Errorf("codex: token or warnings changed: %v\n%s", r.Warnings, content)
		}
	}
}

// serverEntry returns the entry named name under whichever root key the
// provider keeps its servers in ("mcpServers", "mcp", ...).
func serverEntry(t *testing.T, content []byte, name string) map[string]any {
	t.Helper()
	var root map[string]any
	if err := json.Unmarshal(content, &root); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	// The entry sits one or two objects down (OpenCode's native shape nests it
	// under "mcp"."servers"); any provider's config is a tree of maps.
	var find func(m map[string]any) map[string]any
	find = func(m map[string]any) map[string]any {
		if entry, ok := m[name].(map[string]any); ok {
			return entry
		}
		for _, v := range m {
			if child, ok := v.(map[string]any); ok {
				if entry := find(child); entry != nil {
					return entry
				}
			}
		}
		return nil
	}
	if entry := find(root); entry != nil {
		return entry
	}
	t.Fatalf("no entry %q in %s", name, content)
	return nil
}

// #1172: connect writes OpenCode's entry to its global config and takes the
// same entry out of $HOME/opencode.json, where earlier versions put it;
// another server there stays. A dry run reports the move and writes nothing.
func TestApply_OpenCodeMovesTheEntryOutOfTheLegacyFile(t *testing.T) {
	home := t.TempDir()
	legacy := filepath.Join(home, "opencode.json")
	const before = `{"$schema":"https://opencode.ai/config.json","mcp":{"wiki":{"type":"remote","url":"https://old.example.com/mcp"},"mine":{"type":"remote","url":"https://example.com/mcp"}}}`
	if err := os.WriteFile(legacy, []byte(before), 0o644); err != nil {
		t.Fatal(err)
	}
	r, err := configurator.Emit(&configurator.ServerConfig{Name: "wiki", URL: "https://mcp.example.test/mcp"}, configurator.ProviderOpenCode)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := configurator.Apply([]*configurator.EmitResult{r}, home, true); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(legacy); string(got) != before {
		t.Errorf("dry run changed opencode.json: %s", got)
	}
	if len(r.Warnings) != 1 || !strings.Contains(r.Warnings[0], `"wiki"`) {
		t.Errorf("dry-run warnings = %v, want one naming the moved entry", r.Warnings)
	}

	r.Warnings = nil
	if _, err := configurator.Apply([]*configurator.EmitResult{r}, home, false); err != nil {
		t.Fatal(err)
	}
	global := readServers(t, filepath.Join(home, filepath.FromSlash(configurator.OpenCodeConfigPath)))
	if global["wiki"] == nil {
		t.Errorf("global config has no wiki entry: %v", global)
	}
	old := readServers(t, legacy)
	if old["wiki"] != nil || old["mine"] == nil {
		t.Errorf("opencode.json servers = %v, want only the user's entry left", old)
	}
	if len(r.Warnings) != 1 {
		t.Errorf("warnings = %v, want one naming the moved entry", r.Warnings)
	}
}

// A legacy file that held nothing but our entry and the "$schema" hint is
// deleted, and disconnect removes the entry from whichever file holds it.
func TestRemove_OpenCodeClearsTheLegacyFile(t *testing.T) {
	home := t.TempDir()
	legacy := filepath.Join(home, "opencode.json")
	if err := os.WriteFile(legacy, []byte(`{"$schema":"https://opencode.ai/config.json","mcp":{"wiki":{"type":"remote"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	removed, err := configurator.Remove(&configurator.ServerConfig{Name: "wiki"}, configurator.ProviderOpenCode, home, false)
	if err != nil {
		t.Fatal(err)
	}
	if !removed {
		t.Error("removed = false, want the legacy entry reported")
	}
	if _, err := os.Stat(legacy); !os.IsNotExist(err) {
		t.Errorf("opencode.json still exists (err=%v), want it deleted", err)
	}
}

func readServers(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		t.Fatal(err)
	}
	servers := map[string]any{}
	for _, name := range configurator.MCPServerNames(root, configurator.ProviderOpenCode) {
		servers[name], _ = configurator.MCPServerEntry(root, configurator.ProviderOpenCode, name)
	}
	return servers
}

// #1269: removing our entry from a .claude.json that holds other state keeps it.
func TestRemove_ClaudeJSONKeepsOtherKeys(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".claude.json")
	if err := os.WriteFile(path, []byte(`{"theme":"dark"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &configurator.ServerConfig{Name: "wiki", URL: "http://localhost:8080/mcp"}
	r, err := configurator.Emit(cfg, configurator.ProviderClaudeCode)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := configurator.Apply([]*configurator.EmitResult{r}, dir, false); err != nil {
		t.Fatal(err)
	}
	if ok, err := configurator.Remove(cfg, configurator.ProviderClaudeCode, dir, false); err != nil || !ok {
		t.Fatalf("Remove = %v, %v", ok, err)
	}
	data, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(data), "theme") {
		t.Fatalf("file with another key must stay: %v %s", err, data)
	}

	// Only our entry in it: the file goes.
	only := t.TempDir()
	if _, err := configurator.Apply([]*configurator.EmitResult{r}, only, false); err != nil {
		t.Fatal(err)
	}
	if _, err := configurator.Remove(cfg, configurator.ProviderClaudeCode, only, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(only, ".claude.json")); !os.IsNotExist(err) {
		t.Errorf("an emptied .claude.json must be removed: %v", err)
	}
}

// #1269: a .claude.json the user already had, even `{}`, is reduced and kept;
// only one Cartographer created goes (TestRemove_ClaudeJSONKeepsOtherKeys).
func TestRemove_ClaudeJSONUserOwnEmptyObjectStays(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".claude.json")
	if err := os.WriteFile(path, []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &configurator.ServerConfig{Name: "wiki", URL: "http://localhost:8080/mcp"}
	r, err := configurator.Emit(cfg, configurator.ProviderClaudeCode)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := configurator.Apply([]*configurator.EmitResult{r}, dir, false); err != nil {
		t.Fatal(err)
	}
	if ok, err := configurator.Remove(cfg, configurator.ProviderClaudeCode, dir, false); err != nil || !ok {
		t.Fatalf("Remove = %v, %v", ok, err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("the user's own .claude.json must stay: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, configurator.CreatedLedgerName)); !os.IsNotExist(err) {
		t.Errorf("no ledger expected for a file we did not create: %v", err)
	}
}

// The created file goes and takes its ledger with it; a dry run reports the same.
func TestRemove_ClaudeJSONCreatedByUsLeavesNoLedger(t *testing.T) {
	dir := t.TempDir()
	cfg := &configurator.ServerConfig{Name: "wiki", URL: "http://localhost:8080/mcp"}
	r, err := configurator.Emit(cfg, configurator.ProviderClaudeCode)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := configurator.Apply([]*configurator.EmitResult{r}, dir, false); err != nil {
		t.Fatal(err)
	}
	dry, err := configurator.Remove(cfg, configurator.ProviderClaudeCode, dir, true)
	if err != nil || !dry {
		t.Fatalf("dry Remove = %v, %v", dry, err)
	}
	if ok, err := configurator.Remove(cfg, configurator.ProviderClaudeCode, dir, false); err != nil || !ok {
		t.Fatalf("Remove = %v, %v", ok, err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 0 {
		t.Errorf("residue after round trip: %v", entries)
	}
}

func applyClaude(t *testing.T, dir, name string) *configurator.ServerConfig {
	t.Helper()
	cfg := &configurator.ServerConfig{Name: name, URL: "http://localhost:8080/mcp"}
	r, err := configurator.Emit(cfg, configurator.ProviderClaudeCode)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := configurator.Apply([]*configurator.EmitResult{r}, dir, false); err != nil {
		t.Fatal(err)
	}
	return cfg
}

// A created file with two of our entries goes only with the last one.
func TestRemove_ClaudeJSONTwoOwnEntriesGoWithTheLast(t *testing.T) {
	dir := t.TempDir()
	a := applyClaude(t, dir, "wiki-a")
	b := applyClaude(t, dir, "wiki-b")
	path := filepath.Join(dir, ".claude.json")
	if _, err := configurator.Remove(a, configurator.ProviderClaudeCode, dir, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("one entry left, the file must stay: %v", err)
	}
	if _, err := configurator.Remove(b, configurator.ProviderClaudeCode, dir, false); err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("residue: %v", entries)
	}
}

// Provenance ends with the last entry of ours: a file we created, kept because
// Claude Code added a key, then deleted and recreated as the user's own `{}`,
// is not ours to delete.
func TestRemove_ClaudeJSONStaleProvenanceDoesNotDeleteUsersFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".claude.json")
	cfg := applyClaude(t, dir, "wiki")
	if err := os.WriteFile(path, []byte(`{"theme":"dark","mcpServers":{"wiki":{"url":"http://localhost:8080/mcp"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := configurator.Remove(cfg, configurator.ProviderClaudeCode, dir, false); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	applyClaude(t, dir, "wiki")
	if _, err := configurator.Remove(cfg, configurator.ProviderClaudeCode, dir, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("the user's own file must stay: %v", err)
	}
}

// The same when the stale entry survives because the file was removed without
// our disconnect (nothing of ours left in it when connect finds it).
func TestApply_ClaudeJSONStaleLedgerEntryIsDroppedOnReconnect(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".claude.json")
	cfg := applyClaude(t, dir, "wiki")
	if err := os.WriteFile(path, []byte(`{"mcpServers":{}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	applyClaude(t, dir, "wiki-2")
	if _, err := configurator.Remove(&configurator.ServerConfig{Name: "wiki-2", URL: cfg.URL}, configurator.ProviderClaudeCode, dir, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("the user's own file must stay: %v", err)
	}
}

// #1502: a client config that exists but cannot be read must not be replaced by
// the sole Cartographer entry: $HOME/.claude.json holds the client's whole state.
func TestApplyUnreadableConfigIsNotOverwritten(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs POSIX permissions and a non-root user")
	}
	dir := t.TempDir()
	cfg := filepath.Join(dir, ".claude.json")
	orig := `{"projects":{"p":{}},"mcpServers":{"other":{"type":"http","url":"https://example.com"}}}`
	if err := os.WriteFile(cfg, []byte(orig), 0o200); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(cfg, 0o644) })
	r, err := configurator.Emit(&configurator.ServerConfig{Name: "wiki", URL: "http://localhost:8080/mcp"}, configurator.ProviderClaudeCode)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := configurator.Apply([]*configurator.EmitResult{r}, dir, false); err == nil {
		t.Fatal("Apply must return the read error")
	}
	_ = os.Chmod(cfg, 0o644)
	if got, _ := os.ReadFile(cfg); string(got) != orig {
		t.Errorf("file changed: %s", got)
	}
}

// #1502: connect then disconnect leaves a client config the user keeps in its own
// layout byte for byte: key order, tab indent, CRLF, a big integer, `&&` and the
// final newline. The merge and the removal used to round-trip through a sorted
// map and MarshalIndent.
func TestApplyThenRemoveKeepsTheUsersLayout(t *testing.T) {
	for name, tc := range map[string]struct {
		provider configurator.Provider
		file     string
	}{
		"claude": {configurator.ProviderClaudeCode, ".claude.json"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			cfg := filepath.Join(dir, tc.file)
			if err := os.MkdirAll(filepath.Dir(cfg), 0o755); err != nil {
				t.Fatal(err)
			}
			orig := "{\r\n\t\"zeta\": 12345678901234567890,\r\n\t\"alpha\": {\r\n\t\t\"cmd\": \"a && b > c\"\r\n\t}\r\n}\r\n"
			if err := os.WriteFile(cfg, []byte(orig), 0o644); err != nil {
				t.Fatal(err)
			}
			sc := &configurator.ServerConfig{Name: "wiki", URL: "http://localhost:8080/mcp"}
			r, err := configurator.Emit(sc, tc.provider)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := configurator.Apply([]*configurator.EmitResult{r}, dir, false); err != nil {
				t.Fatal(err)
			}
			merged, _ := os.ReadFile(cfg)
			if !strings.Contains(string(merged), "wiki") || !strings.Contains(string(merged), "12345678901234567890") || !strings.Contains(string(merged), "a && b > c") || strings.Contains(strings.ReplaceAll(string(merged), "\r\n", ""), "\n") {
				t.Fatalf("the merge damaged the layout:\n%q", merged)
			}
			if strings.Index(string(merged), "zeta") > strings.Index(string(merged), "alpha") {
				t.Errorf("key order changed:\n%q", merged)
			}
			if _, err := configurator.Remove(sc, tc.provider, dir, false); err != nil {
				t.Fatal(err)
			}
			if got, _ := os.ReadFile(cfg); string(got) != orig {
				t.Errorf("after connect and disconnect:\n%q\nwant\n%q", got, orig)
			}
		})
	}
}

// The owned keys of an entry are replaced whole: a header removed from the spec
// and the old args do not survive an Apply over the previous entry.
func TestApplyReplacesTheWholeServerEntry(t *testing.T) {
	baseDir := t.TempDir()
	path := filepath.Join(baseDir, ".claude.json")
	existing := `{"mcpServers": {
  "mine": {"type": "stdio", "command": "old", "args": ["a", "b"], "headers": {"Cartographer-Author": "x"}},
  "foreign": {"command": "keep", "args": ["z"]}
}, "other": {"k": 1}}`
	if err := os.WriteFile(path, []byte(existing), 0o644); err != nil {
		t.Fatal(err)
	}
	r, err := configurator.EmitServer("mine", configurator.ServerSpec{Type: "stdio", Command: "new", Args: []string{"c"}}, configurator.ProviderClaudeCode)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := configurator.Apply([]*configurator.EmitResult{r}, baseDir, false); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(filepath.Join(baseDir, r.FilePath))
	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		t.Fatal(err)
	}
	servers := root["mcpServers"].(map[string]any)
	got, _ := json.Marshal(servers["mine"])
	if string(got) != `{"args":["c"],"command":"new"}` {
		t.Errorf("entry = %s, want exactly the new one", got)
	}
	if f, _ := json.Marshal(servers["foreign"]); string(f) != `{"args":["z"],"command":"keep"}` {
		t.Errorf("foreign entry changed: %s", f)
	}
	if root["other"] == nil {
		t.Error("an unrelated top-level key was dropped")
	}
}

func TestEmitServer_RejectsANameThatBreaksTheEntry(t *testing.T) {
	spec := configurator.ServerSpec{Type: "http", URL: "https://kb.example.com/mcp"}
	for _, name := range []string{"my server", `a"b`, "a.b", ""} {
		for _, p := range []configurator.Provider{configurator.ProviderCodex, configurator.ProviderClaudeCode} {
			if _, err := configurator.EmitServer(name, spec, p); err == nil {
				t.Errorf("EmitServer(%q, %s) accepted the name", name, p)
			}
		}
	}
	if _, err := configurator.EmitServer("kb-server_2", spec, configurator.ProviderCodex); err != nil {
		t.Errorf("a plain name was refused: %v", err)
	}
}

func TestEmitServer_Crush_BracesStayWhenANameCharFollows(t *testing.T) {
	spec := configurator.ServerSpec{Type: "http", URL: "https://kb.example.com/mcp",
		Headers: map[string]string{"X-A": "${PREFIX}_v2", "X-B": "Bearer ${TOK}", "X-C": "${TOK}-x"}}
	r, err := configurator.EmitServer("kb", spec, configurator.ProviderCrush)
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]any
	_ = json.Unmarshal(r.Content, &root)
	h := root["mcp"].(map[string]any)["kb"].(map[string]any)["headers"].(map[string]any)
	want := map[string]string{"X-A": "${PREFIX}_v2", "X-B": "Bearer $TOK", "X-C": "$TOK-x"}
	for k, v := range want {
		if h[k] != v {
			t.Errorf("%s = %v, want %q", k, h[k], v)
		}
	}
}

// The empty parent directory of a deleted MCP file is a directory the user may
// list as a link (kiro's .kiro/settings): it must survive the cleanup.
func TestRemove_ListedParentDirectoryLinkSurvivesTheEmptyShellCleanup(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	dir := t.TempDir()
	cfg := &configurator.ServerConfig{Name: "wiki", URL: "http://localhost:8080/mcp"}
	r, err := configurator.Emit(cfg, configurator.ProviderKiro)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := configurator.Apply([]*configurator.EmitResult{r}, dir, false); err != nil {
		t.Fatal(err)
	}
	parent := filepath.Dir(filepath.Join(dir, r.FilePath))
	real := filepath.Join(t.TempDir(), "settings")
	if err := os.Rename(parent, real); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, parent); err != nil {
		t.Fatal(err)
	}
	safewrite.SetAllowedLinks([]string{parent})
	t.Cleanup(safewrite.ResetAllowedLinks)

	if ok, err := configurator.Remove(cfg, configurator.ProviderKiro, dir, false); err != nil || !ok {
		t.Fatalf("Remove = %v, %v", ok, err)
	}
	if fi, err := os.Lstat(parent); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the listed directory link was unlinked: %v", err)
	}
}

// A listed leaf link is never removed, even when the file would be deleted as an
// empty shell: the entry leaves and the emptied object is written through it.
func TestRemove_ListedLeafLinkIsKeptWhenTheFileWouldBeDeleted(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	dir := t.TempDir()
	cfg := &configurator.ServerConfig{Name: "wiki", URL: "http://localhost:8080/mcp"}
	r, err := configurator.Emit(cfg, configurator.ProviderClaudeCode)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := configurator.Apply([]*configurator.EmitResult{r}, dir, false); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, ".claude.json")
	target := filepath.Join(t.TempDir(), "claude.json")
	if err := os.Rename(link, target); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	safewrite.SetAllowedLinks([]string{link})
	t.Cleanup(safewrite.ResetAllowedLinks)

	if ok, err := configurator.Remove(cfg, configurator.ProviderClaudeCode, dir, false); err != nil || !ok {
		t.Fatalf("Remove = %v, %v", ok, err)
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the link was removed: %v", err)
	}
	if b, err := os.ReadFile(target); err != nil || strings.Contains(string(b), "wiki") {
		t.Errorf("target = %q, %v", b, err)
	}
}

// #2200: a client config that is not JSON (an empty or blank file included) is
// refused with one sentence that says what to do, not "not valid JSON: not valid JSON".
func TestRemove_UnusableJSONSaysWhatToDo(t *testing.T) {
	cfg := &configurator.ServerConfig{Name: "wiki", URL: "https://mcp.example.test/mcp"}
	dir := t.TempDir()
	r, err := configurator.Emit(cfg, configurator.ProviderKiro)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, r.FilePath)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = configurator.Remove(cfg, configurator.ProviderKiro, dir, false)
	if err == nil || strings.Count(err.Error(), "not valid JSON") != 1 || !strings.Contains(err.Error(), "move it aside") {
		t.Errorf("err = %v", err)
	}
}
