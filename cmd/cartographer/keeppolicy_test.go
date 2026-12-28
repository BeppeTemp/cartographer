package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
)

// AC-client-respects-project-22, AC-client-respects-project-23
func TestSync_APersonsEntryKeysAreKeptAndQuiet(t *testing.T) {
	for _, tc := range []struct {
		agent, path string
		set         func(string) string
		kept        []string
	}{
		{"kiro", ".kiro/settings/mcp.json", func(s string) string {
			return strings.Replace(s, `"autoApprove": []`, `"disabledTools": ["write"], "autoApprove": ["search"]`, 1)
		}, []string{`"search"`, `"disabledTools"`}},
		{"codex", ".codex/config.toml", func(s string) string {
			return strings.Replace(s, "url = ", "default_tools_approval_mode = \"prompt\"\nurl = ", 1) +
				"\n[mcp_servers.cartographer.tools.search]\napproval_mode = \"approve\"\n"
		}, []string{"default_tools_approval_mode", `approval_mode = "approve"`}},
	} {
		t.Run(tc.agent, func(t *testing.T) {
			srv := prefixAwareMCPServer(t, map[string]string{"one": ""}, "sync_pull", func(kb string) string {
				return syncPullPayload(t, kb, "solo")
			})
			defer srv.Close()
			dir := t.TempDir()
			cfg := &clientconfig.Config{
				ServerURL: srv.URL + "/mcp", ServerName: "cartographer",
				Agents: []string{tc.agent}, KnownKBs: []string{"one"},
			}
			if err := clientconfig.Save(dir, cfg); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, filepath.FromSlash(tc.path))
			sync := func() (string, string) {
				out := withStdout(t, func() {
					if _, err := runSync(dir, cfg, syncOptions{}); err != nil {
						t.Fatalf("sync: %v", err)
					}
				})
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				return out, string(data)
			}
			_, first := sync()
			if err := os.WriteFile(path, []byte(tc.set(first)), 0o644); err != nil {
				t.Fatal(err)
			}
			_, got := sync()
			for _, want := range tc.kept {
				if !strings.Contains(got, want) {
					t.Errorf("%s is gone:\n%s", want, got)
				}
			}
			out, again := sync()
			if again != got || strings.Contains(out, "wrote MCP entry") {
				t.Errorf("an idle sync changed or reported the entry:\n%s\n%s", out, again)
			}
		})
	}
}

// AC-client-respects-project-23: retiring one entry of the shared Codex block
// does not lift the limits on the others.
func TestSync_AStaleCodexEntryKeepsTheOthersApprovals(t *testing.T) {
	dir := t.TempDir()
	entry := func(name string) mcpEntry { return mcpEntry{Name: name, URL: "https://example.com/mcp/" + name} }
	kbs := []string{"a", "b"}
	both := map[string][]mcpEntry{"codex": {entry("cartographer-a"), entry("cartographer-b")}}
	one := map[string][]mcpEntry{"codex": {entry("cartographer-a")}}
	write := func(entries map[string][]mcpEntry) {
		if _, _, _, _, _, err := applyMCPEntriesRefusals(entries, []string{"codex"}, dir, nil, false, "", false); err != nil {
			t.Fatal(err)
		}
	}
	write(both)
	path := filepath.Join(dir, ".codex", "config.toml")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// A key of the server's own table sits inside the block.
	set := strings.Replace(string(data), "[mcp_servers.cartographer-a]\n", "[mcp_servers.cartographer-a]\ndefault_tools_approval_mode = \"prompt\"\n", 1)
	if err := os.WriteFile(path, []byte(set), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := removeMCPEntries("cartographer", kbs, []string{"codex"}, dir, nil, false, "", false, one); err != nil {
		t.Fatal(err)
	}
	write(one)
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), `default_tools_approval_mode = "prompt"`) || strings.Contains(string(got), "cartographer-b") {
		t.Errorf("want a's approval kept and b gone:\n%s", got)
	}
}

// AC-codex-key-once-1
func TestSync_AKeyBelowTheCodexBlockIsWrittenOnce(t *testing.T) {
	srv := prefixAwareMCPServer(t, map[string]string{"one": ""}, "sync_pull", func(kb string) string {
		return syncPullPayload(t, kb, "solo")
	})
	defer srv.Close()
	dir := t.TempDir()
	cfg := &clientconfig.Config{
		ServerURL: srv.URL + "/mcp", ServerName: "cartographer",
		Agents: []string{"codex"}, KnownKBs: []string{"one"},
	}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, ".codex", "config.toml")
	sync := func() (string, string) {
		out := withStdout(t, func() {
			if _, err := runSync(dir, cfg, syncOptions{}); err != nil {
				t.Fatalf("sync: %v", err)
			}
		})
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return out, string(data)
	}
	_, first := sync()
	if err := os.WriteFile(path, []byte(first+"my_key = \"x\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, got := sync()
	if above, _, _ := strings.Cut(got, "# cartographer:mcp:end"); strings.Count(got, "my_key") != 1 || !strings.Contains(above, "my_key") {
		t.Errorf("want the key once, in the block:\n%s", got)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	out, again := sync()
	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if again != got || !os.SameFile(info, after) || strings.Contains(out, "wrote MCP entry") {
		t.Errorf("the second sync wrote the file:\n%s\n%s", out, again)
	}
}
