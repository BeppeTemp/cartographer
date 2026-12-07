package configurator

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A legacy file saved with a UTF-8 BOM is read, and written back with it.
func TestRemoveLegacyJSON_KeepsTheBOM(t *testing.T) {
	const bom = "\xEF\xBB\xBF"
	t.Run("codex", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, ".codex", "config.json")
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(bom+`{"mcpServers":{"wiki":{},"other":{}},"x":1}`), 0o644); err != nil {
			t.Fatal(err)
		}
		if ok, err := removeLegacyCodexJSON("wiki", dir, false); err != nil || !ok {
			t.Fatalf("removed=%v err=%v", ok, err)
		}
		got, _ := os.ReadFile(path)
		if !strings.HasPrefix(string(got), bom) || strings.Contains(string(got), "wiki") || !strings.Contains(string(got), "other") {
			t.Errorf("got %q", got)
		}
	})
	t.Run("opencode", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, filepath.FromSlash(openCodeLegacyConfigPath))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(bom+`{"mcp":{"wiki":{"type":"remote"},"other":{"type":"remote"}}}`), 0o644); err != nil {
			t.Fatal(err)
		}
		if ok, err := removeLegacyOpenCodeEntry("wiki", dir, false); err != nil || !ok {
			t.Fatalf("removed=%v err=%v", ok, err)
		}
		got, _ := os.ReadFile(path)
		if !strings.HasPrefix(string(got), bom) || strings.Contains(string(got), "wiki") || !strings.Contains(string(got), "other") {
			t.Errorf("got %q", got)
		}
	})
}
