package main

import (
	"os"
	"path/filepath"
	"testing"
)

// The bridge's entry has no url: it is ours by its arguments.
func TestEntryOwner_RecognisesTheBridgeEntry(t *testing.T) {
	for provider, file := range map[string]struct{ name, body string }{
		"claude": {".claude.json", `{"mcpServers":{"s1":{"type":"stdio","command":"cartographer","args":["mcp","--provider","claude"]}}}`},
		"codex":  {filepath.Join(".codex", "config.toml"), "[mcp_servers.s1]\ncommand = \"cartographer\"\nargs = [\"mcp\", \"--provider\", \"codex\"]\n"},
	} {
		dir := t.TempDir()
		path := filepath.Join(dir, file.name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(file.body), 0o600); err != nil {
			t.Fatal(err)
		}
		if present, ours := entryOwner(provider, "s1", dir, "https://example.com/mcp"); !present || !ours {
			t.Errorf("%s: present=%v ours=%v", provider, present, ours)
		}
	}
}
