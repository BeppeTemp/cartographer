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

// AC-no-lost-data-1: Codex's own rewrite of config.toml can land a table of
// another server, a [projects."…"] table and a [tui] table inside a KB's
// managed block. Rewriting that block moves them out, byte for byte, one
// warning each naming the table, whether the server's address is the same or
// new; the second sync is then a no-op.
func TestRegisterMCPServer_CodexKeepsTablesOfOthersInsideTheBlock(t *testing.T) {
	const (
		approval = "[mcp_servers.other.tools.search]\napproval_mode = \"approve\"\n"
		projects = "[projects.\"/home/user/a\"]\ntrust_level = \"trusted\"\n"
		tui      = "[tui]\ntheme = \"dark\"\n"
	)
	for _, tc := range []struct{ name, url string }{
		{"same address", "https://mcp.example.test/mcp"},
		{"new address", "https://b.example.test/mcp"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := t.TempDir()
			begin, end := mcpServerMarkers("wiki")
			path := writeCodexTOML(t, base,
				"[mcp_servers.other]\ncommand = \"other\"\n\n"+
					begin+"\n"+
					"[mcp_servers.wiki]\nurl = \"https://mcp.example.test/mcp\"\n\n"+
					approval+"\n"+projects+"\n"+tui+end+"\n")
			spec := configurator.ServerSpec{Type: "http", URL: tc.url}
			_, warnings, err := registerMCPServer(base, "wiki", spec, configurator.ProviderCodex, contract.ScopeGlobal, 0)
			if err != nil {
				t.Fatal(err)
			}
			b, _ := os.ReadFile(path)
			got := string(b)
			for _, keep := range []string{approval, projects, tui, "[mcp_servers.other]\ncommand = \"other\"\n"} {
				if !strings.Contains(got, keep) {
					t.Errorf("the file lost %q:\n%s", keep, got)
				}
			}
			start, stop, o := blocktext.BlockRange(got, begin, end)
			if o != blocktext.Found {
				t.Fatalf("block not sound (%v):\n%s", o, got)
			}
			if block := got[start:stop]; strings.Contains(block, approval) || strings.Contains(block, projects) || strings.Contains(block, tui) {
				t.Errorf("a table that is not the server's is still in the block:\n%s", got)
			}
			joined := strings.Join(warnings, "\n")
			for _, key := range []string{"mcp_servers.other.tools.search", "projects./home/user/a", "tui"} {
				if n := strings.Count(joined, "["+key+"]"); n != 1 {
					t.Errorf("warnings name [%s] %d times, want 1: %q", key, n, warnings)
				}
			}
			if err := configurator.CheckTOMLSyntax(got); err != nil {
				t.Errorf("the file is not valid TOML: %v\n%s", err, got)
			}

			if _, warnings, err = registerMCPServer(base, "wiki", spec, configurator.ProviderCodex, contract.ScopeGlobal, 0); err != nil {
				t.Fatal(err)
			}
			if again, _ := os.ReadFile(path); string(again) != got || len(warnings) != 0 {
				t.Errorf("the second sync changed the file or warned (%v):\n%s", warnings, again)
			}
		})
	}
}

// AC-no-lost-data-2: the address is new, so the server starts as new: the
// approval tables of that server are gone from the whole file, inside the block
// and outside it, and the tables of every other server stay.
func TestRegisterMCPServer_CodexDropsTheApprovalsOfAMovedServer(t *testing.T) {
	const approval = "[mcp_servers.wiki.tools.search]\napproval_mode = \"approve\"\n"
	base := t.TempDir()
	begin, end := mcpServerMarkers("wiki")
	path := writeCodexTOML(t, base,
		begin+"\n[mcp_servers.wiki]\nurl = \"https://a.example.test/mcp\"\n\n"+approval+end+"\n"+
			"[mcp_servers.wiki.tools.search]\napproval_mode = \"approve\"\n\n"+
			"[mcp_servers.other.tools.search]\napproval_mode = \"approve\"\n")
	spec := configurator.ServerSpec{Type: "http", URL: "https://b.example.test/mcp"}
	if _, _, err := registerMCPServer(base, "wiki", spec, configurator.ProviderCodex, contract.ScopeGlobal, 0); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	got := string(b)
	if strings.Contains(got, "approval_mode") && !strings.Contains(got, "[mcp_servers.other.tools.search]") {
		t.Errorf("an approval of another server is gone:\n%s", got)
	}
	if n := strings.Count(got, "approval_mode"); n != 1 {
		t.Errorf("the approvals of the moved server are gone from the whole file, got %d approval_mode lines:\n%s", n, got)
	}
	if !strings.Contains(got, "[mcp_servers.other.tools.search]\napproval_mode = \"approve\"\n") {
		t.Errorf("the approval of the other server is gone:\n%s", got)
	}
	if !strings.Contains(got, "b.example.test") {
		t.Errorf("the new address is not written:\n%s", got)
	}
	if err := configurator.CheckTOMLSyntax(got); err != nil {
		t.Errorf("the file is not valid TOML: %v\n%s", err, got)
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

// AC-no-lost-data-3: removing a KB's server keeps, byte for byte, the tables of
// other servers and of the person that were inside its block, and the file stays
// valid TOML with no table given twice.
func TestRemoveMCPServer_CodexKeepsTablesOfOthersInsideTheBlock(t *testing.T) {
	const (
		approval = "[mcp_servers.other.tools.search]\napproval_mode = \"approve\"\n"
		projects = "[projects.\"/home/user/a\"]\ntrust_level = \"trusted\"\n"
		tui      = "[tui]\ntheme = \"dark\"\n"
	)
	base := t.TempDir()
	begin, end := mcpServerMarkers("wiki")
	path := writeCodexTOML(t, base, tui+"\n"+
		begin+"\n[mcp_servers.wiki]\nurl = \"https://mcp.example.test/mcp\"\n\n"+
		approval+"\n"+projects+end+"\n")
	if err := removeMCPServer(base, "wiki", configurator.ProviderCodex, ".codex/config.toml", nil); err != nil {
		t.Fatalf("prune refused: %v", err)
	}
	b, _ := os.ReadFile(path)
	got := string(b)
	for _, keep := range []string{approval, projects, tui} {
		if !strings.Contains(got, keep) {
			t.Errorf("the file lost %q:\n%s", keep, got)
		}
		if n := strings.Count(got, keep[:strings.Index(keep, "\n")+1]); n != 1 {
			t.Errorf("the table header of %q is given %d times:\n%s", keep, n, got)
		}
	}
	if strings.Contains(got, "[mcp_servers.wiki]") || strings.Contains(got, "cartographer:mcp:wiki") {
		t.Errorf("the server or its markers are left:\n%s", got)
	}
	if err := configurator.CheckTOMLSyntax(got); err != nil {
		t.Errorf("the file is not valid TOML: %v\n%s", err, got)
	}
}

// AC-no-lost-data-5: a marker line inside a multi-line string is text a client
// wrote, not a block of ours. Both markers there, or one, the removal succeeds
// and the file is byte-identical: cutting by line would have taken the string
// with it, and blocktext alone calls a lone one corrupted.
func TestRemoveMCPServer_CodexQuotedMarkersAreText(t *testing.T) {
	begin, end := mcpServerMarkers("wiki")
	for _, tc := range []struct{ name, content string }{
		{"both markers", "note = \"\"\"\n" + begin + "\nsome text of the person\n" + end + "\n\"\"\"\n"},
		{"one marker", "note = \"\"\"\n" + begin + "\nsome text of the person\n\"\"\"\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := t.TempDir()
			path := writeCodexTOML(t, base, "model = \"gpt-5\"\n\n"+tc.content)
			if err := removeMCPServer(base, "wiki", configurator.ProviderCodex, ".codex/config.toml", nil); err != nil {
				t.Errorf("the removal refused: %v", err)
			}
			if b, _ := os.ReadFile(path); string(b) != "model = \"gpt-5\"\n\n"+tc.content {
				t.Errorf("the file changed:\n%s", b)
			}
		})
	}
}

// AC-no-lost-data-6: a real block and a quoted marker of the same block in the
// same file: the removal is refused with a reason naming the file, and the file
// is byte-identical.
func TestRemoveMCPServer_CodexRefusesAMarkerInsideAString(t *testing.T) {
	begin, end := mcpServerMarkers("wiki")
	content := begin + "\n[mcp_servers.wiki]\nurl = \"x\"\n" + end + "\nnote = \"\"\"\n" + begin + "\n" + end + "\n\"\"\"\n"
	base := t.TempDir()
	path := writeCodexTOML(t, base, content)
	err := removeMCPServer(base, "wiki", configurator.ProviderCodex, ".codex/config.toml", nil)
	if !errors.Is(err, configurator.ErrUnusableConfig) {
		t.Fatalf("err = %v, want ErrUnusableConfig", err)
	}
	if !strings.Contains(err.Error(), path) {
		t.Errorf("the reason does not name the file: %v", err)
	}
	if b, _ := os.ReadFile(path); string(b) != content {
		t.Errorf("the file changed:\n%s", b)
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
