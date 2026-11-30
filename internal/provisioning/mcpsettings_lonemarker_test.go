package provisioning

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/blocktext"
	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// writeCodexTOML writes content as base/.codex/config.toml and returns its path.
func writeCodexTOML(t *testing.T, base, content string) string {
	t.Helper()
	path := filepath.Join(base, ".codex", "config.toml")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// #2453: Codex's rewrite left the per-name end marker alone below a
// [projects."…"] table and the server's table at the end without comments.
// registerMCPServer drops the lone line, adopts the table (D99) and writes the
// block fresh; a second run is a no-op.
func TestRegisterMCPServer_CodexRepairsALoneMarker(t *testing.T) {
	base := t.TempDir()
	path := writeCodexTOML(t, base, `[projects."/home/user/a"]
trust_level = "trusted"
# cartographer:mcp:wiki:end

[projects."/home/user/b"]
trust_level = "trusted"

[mcp_servers.wiki]
url = "https://mcp.example.test/mcp"
`)
	spec := configurator.ServerSpec{Type: "http", URL: "https://mcp.example.test/mcp"}
	_, warnings, err := registerMCPServer(base, "wiki", spec, configurator.ProviderCodex, contract.ScopeGlobal, 0)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	got := string(b)
	begin, end := mcpServerMarkers("wiki")
	if _, _, o := blocktext.BlockRange(got, begin, end); o != blocktext.Found {
		t.Fatalf("block not sound (%v):\n%s", o, got)
	}
	if n := strings.Count(got, "[mcp_servers.wiki]"); n != 1 {
		t.Errorf("want one [mcp_servers.wiki], got %d:\n%s", n, got)
	}
	if !strings.Contains(got, "[projects.\"/home/user/a\"]\ntrust_level = \"trusted\"\n\n[projects.\"/home/user/b\"]") {
		t.Errorf("projects tables not preserved:\n%s", got)
	}
	joined := strings.Join(warnings, "\n")
	if !strings.Contains(joined, "lone marker line of the cartographer:mcp:wiki block") || !strings.Contains(joined, "[mcp_servers.wiki]") {
		t.Errorf("warnings = %v, want the repair and the adoption named", warnings)
	}

	if _, warnings, err = registerMCPServer(base, "wiki", spec, configurator.ProviderCodex, contract.ScopeGlobal, 0); err != nil {
		t.Fatal(err)
	}
	if again, _ := os.ReadFile(path); string(again) != got || len(warnings) != 0 {
		t.Errorf("second register changed the file or warned (%v):\n%s", warnings, again)
	}
}

// A table of that name with no marker at all is adopted (D99) instead of
// becoming a duplicate key.
func TestRegisterMCPServer_CodexAdoptsAStrayTable(t *testing.T) {
	base := t.TempDir()
	path := writeCodexTOML(t, base, "[mcp_servers.wiki]\nurl = \"https://old.example.test/mcp\"\n")
	spec := configurator.ServerSpec{Type: "http", URL: "https://mcp.example.test/mcp"}
	if _, _, err := registerMCPServer(base, "wiki", spec, configurator.ProviderCodex, contract.ScopeGlobal, 0); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	if n := strings.Count(string(b), "[mcp_servers.wiki]"); n != 1 || strings.Contains(string(b), "old.example.test") {
		t.Errorf("stray table not adopted:\n%s", b)
	}
}

// Any shape other than a lone marker is still refused, byte for byte.
func TestRegisterMCPServer_CodexOtherCorruptionIsRefused(t *testing.T) {
	base := t.TempDir()
	content := "[a]\n# cartographer:mcp:wiki:end\n[mcp_servers.wiki]\nurl = \"x\"\n# cartographer:mcp:wiki:end\n"
	path := writeCodexTOML(t, base, content)
	spec := configurator.ServerSpec{Type: "http", URL: "https://mcp.example.test/mcp"}
	if _, _, err := registerMCPServer(base, "wiki", spec, configurator.ProviderCodex, contract.ScopeGlobal, 0); !errors.Is(err, blocktext.ErrCorruptedBlock) {
		t.Fatalf("err = %v, want ErrCorruptedBlock", err)
	}
	if b, _ := os.ReadFile(path); string(b) != content {
		t.Errorf("file changed:\n%s", b)
	}
}

// A server sync no longer registers (approval revoked, KB unmounted) is pruned:
// a lone marker of its block must not make prune refuse, or sync exits 3 and
// doctor's "run sync" would loop. The line and the server's table go.
func TestRemoveMCPServer_CodexRepairsALoneMarker(t *testing.T) {
	base := t.TempDir()
	path := writeCodexTOML(t, base, `[projects."/home/user/a"]
trust_level = "trusted"
# cartographer:mcp:wiki:end

[projects."/home/user/b"]
trust_level = "trusted"

[mcp_servers.wiki]
url = "https://mcp.example.test/mcp"

[mcp_servers.other]
url = "x"
`)
	if err := removeMCPServer(base, "wiki", configurator.ProviderCodex, ".codex/config.toml", nil); err != nil {
		t.Fatalf("prune refused: %v", err)
	}
	b, _ := os.ReadFile(path)
	got := string(b)
	if strings.Contains(got, "cartographer:mcp:wiki") || strings.Contains(got, "[mcp_servers.wiki]") {
		t.Errorf("marker or table left:\n%s", got)
	}
	if !strings.Contains(got, "[projects.\"/home/user/b\"]") || !strings.Contains(got, "[mcp_servers.other]\nurl = \"x\"") {
		t.Errorf("user content lost:\n%s", got)
	}
	// Any other shape is still refused.
	bad := "# cartographer:mcp:wiki:end\n# cartographer:mcp:wiki:end\n"
	writeCodexTOML(t, base, bad)
	if err := removeMCPServer(base, "wiki", configurator.ProviderCodex, ".codex/config.toml", nil); !errors.Is(err, blocktext.ErrCorruptedBlock) {
		t.Errorf("err = %v, want ErrCorruptedBlock", err)
	}
}

func TestCorruptedCodexMCPServerBlocks(t *testing.T) {
	base := t.TempDir()
	path := writeCodexTOML(t, base, `# cartographer:mcp:good:begin
[mcp_servers.good]
url = "x"
# cartographer:mcp:good:end
[a]
# cartographer:mcp:lone:end
# cartographer:mcp:twice:end
# cartographer:mcp:twice:end
# cartographer:mcp:end
`)
	got, err := CorruptedCodexMCPServerBlocks(path)
	if err != nil {
		t.Fatal(err)
	}
	want := []CorruptedMCPBlock{{Name: "lone", Lone: true}, {Name: "twice"}}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("got %+v, want %+v", got, want)
	}
	if got, err := CorruptedCodexMCPServerBlocks(filepath.Join(base, "none.toml")); err != nil || got != nil {
		t.Errorf("absent file: %v, %v", got, err)
	}
}
