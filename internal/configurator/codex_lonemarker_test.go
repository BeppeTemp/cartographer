package configurator_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/blocktext"
	"github.com/BeppeTemp/cartographer/internal/configurator"
)

// codexRewroteShape is what `codex mcp add` leaves (#2453): the begin marker
// above the table dropped, the table moved to the end, the end marker alone
// below an unrelated [projects."…"] table.
const codexRewroteShape = `model = "gpt-5.6"

[projects."/home/user/a"]
trust_level = "trusted"
# cartographer:mcp:end

[projects."/home/user/b"]
trust_level = "trusted"

[mcp_servers.cartographer]
url = "https://mcp.example.test/mcp"

[mcp_servers.other]
url = "https://example.com/mcp"
`

func TestApplyCodex_RepairsALoneMarkerLeftByCodex(t *testing.T) {
	dir := t.TempDir()
	writeCodexConfig(t, dir, codexRewroteShape)

	got, warnings := applyCodexEntry(t, dir)

	if n := strings.Count(got, "[mcp_servers.cartographer]"); n != 1 {
		t.Errorf("want one [mcp_servers.cartographer], got %d:\n%s", n, got)
	}
	if _, _, o := blocktext.BlockRange(got, configurator.CodexMCPBlockBegin, configurator.CodexMCPBlockEnd); o != blocktext.Found {
		t.Errorf("block not sound after the repair (%v):\n%s", o, got)
	}
	for _, keep := range []string{
		"[projects.\"/home/user/a\"]\ntrust_level = \"trusted\"\n\n[projects.\"/home/user/b\"]",
		"[mcp_servers.other]\nurl = \"https://example.com/mcp\"",
		`model = "gpt-5.6"`,
	} {
		if !strings.Contains(got, keep) {
			t.Errorf("user content %q not preserved:\n%s", keep, got)
		}
	}
	if !strings.Contains(strings.Join(warnings, "\n"), "lone Cartographer MCP marker") {
		t.Errorf("warnings = %v, want the repair named", warnings)
	}

	// A second sync is a no-op.
	again, warnings := applyCodexEntry(t, dir)
	if again != got || len(warnings) != 0 {
		t.Errorf("second apply changed the file or warned (%v):\n%s", warnings, again)
	}
}

// Only a lone marker is repaired: two end lines, or an end before a begin,
// still leave the file byte-identical (D1550).
func TestApplyCodex_AnyOtherCorruptedShapeIsStillRefused(t *testing.T) {
	for name, content := range map[string]string{
		"two ends":       "[a]\n# cartographer:mcp:end\n[b]\n# cartographer:mcp:end\n",
		"end then begin": "# cartographer:mcp:end\n[a]\n" + configurator.CodexMCPBlockBegin + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := writeCodexConfig(t, dir, content)
			cfg := &configurator.ServerConfig{Name: "cartographer", URL: "https://mcp.example.test/mcp"}
			r, err := configurator.Emit(cfg, configurator.ProviderCodex)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := configurator.Apply([]*configurator.EmitResult{r}, dir, false); !errors.Is(err, blocktext.ErrCorruptedBlock) {
				t.Fatalf("Apply = %v, want ErrCorruptedBlock", err)
			}
			if b, _ := os.ReadFile(path); string(b) != content {
				t.Errorf("file changed:\n%s", b)
			}
		})
	}
}

// A per-name block whose server is named "beginner" is not Cartographer's own
// block: its begin line shares the prefix "# cartographer:mcp:begin" and must
// neither be removed as a lone own marker nor make the own block corrupted.
func TestApplyCodex_APerNameBlockNamedBeginnerIsNotOurs(t *testing.T) {
	dir := t.TempDir()
	beginner := "# cartographer:mcp:beginner:begin\n[mcp_servers.beginner]\nurl = \"https://example.com/mcp\"\n# cartographer:mcp:beginner:end\n"
	path := writeCodexConfig(t, dir, beginner)
	if repaired, err := configurator.RepairCodexLoneMarker(dir, path, configurator.CodexMCPBlockBegin, configurator.CodexMCPBlockEnd); err != nil || repaired {
		t.Fatalf("repaired=%v err=%v, want nothing to repair", repaired, err)
	}
	got, _ := applyCodexEntry(t, dir)
	if !strings.HasPrefix(got, beginner) {
		t.Errorf("the beginner block was touched:\n%s", got)
	}
	if _, _, o := blocktext.BlockRange(got, configurator.CodexMCPBlockBegin, configurator.CodexMCPBlockEnd); o != blocktext.Found {
		t.Errorf("own block %v:\n%s", o, got)
	}
}

func TestRepairCodexLoneMarker_RemovesOnlyThatLine(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(path, []byte("[a]\nk = 1\n# cartographer:mcp:x:end\n[b]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	repaired, err := configurator.RepairCodexLoneMarker(dir, path, "# cartographer:mcp:x:begin", "# cartographer:mcp:x:end")
	if err != nil || !repaired {
		t.Fatalf("repaired=%v err=%v", repaired, err)
	}
	if b, _ := os.ReadFile(path); string(b) != "[a]\nk = 1\n[b]\n" {
		t.Errorf("file = %q", b)
	}
	// Absent file: no-op.
	if repaired, err := configurator.RepairCodexLoneMarker(dir, filepath.Join(dir, "none.toml"), "# a:begin", "# a:end"); err != nil || repaired {
		t.Errorf("absent file: repaired=%v err=%v", repaired, err)
	}
}
